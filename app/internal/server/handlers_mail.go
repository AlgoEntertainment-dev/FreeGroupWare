package server

import (
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"strconv"
	"strings"

	"gyomu/app/internal/filescan"
	"gyomu/app/internal/filestore"
	"gyomu/app/internal/httpx"
	"gyomu/app/internal/mail"
	"gyomu/app/internal/rbac"
)

// ---------------------------------------------------------------------------
// 社内メール
//
// 見られるのは、自分の箱の行（消していない）があるメールと、自分の下書きだけ（ほかは 404。ID を推し量っても取れない）。
// 既読の状況はそのメールの差出人だけ（管理者でも 403）。他人のメールは、監査の権限を持つ人が理由を入れたときだけ（見るたびに操作履歴）。
// 機能・権限の確かめは経路（routes.go）で行い、全員宛て送信の権限などはここで確かめて業務（internal/mail）へ渡す。
// ---------------------------------------------------------------------------

// mailActor は、操作した人（操作履歴に残す）。
func mailActor(r *http.Request) mail.Actor {
	e := auditEntryBase(r)
	a := mail.Actor{LoginID: e.ActorLoginID, IP: e.IP, UserAgent: e.UserAgent, RequestID: e.RequestID}
	if p := principalFrom(r.Context()); p != nil {
		a.UserID, a.Name = p.UserID, p.DisplayName
	}
	return a
}

// mailError は、社内メールの業務の誤りを、利用者への応答に直す（当てはまらないものは、共通の変換に任せる）。
func mailError(err error) error {
	var re *mail.RecipientsError
	var ce *mail.CountChangedError
	var le *mail.LimitError
	switch {
	case errors.As(err, &re):
		ids := make([]string, 0, len(re.Invalid))
		for _, p := range re.Invalid {
			ids = append(ids, strconv.FormatInt(p.ID, 10))
		}
		e := &httpx.APIError{
			Status: http.StatusUnprocessableEntity, Code: "invalid_recipients",
			Message: "送れない宛先があります: " + strings.Join(re.Names(), "、") + "。",
			Remedy:  "無効になった人・削除された人・社内メールを使えない人は、宛先から外してください。",
		}
		return e.WithField("recipients", strings.Join(re.Names(), "、")).WithField("recipient_ids", strings.Join(ids, ","))
	case errors.As(err, &ce):
		e := &httpx.APIError{
			Status: http.StatusConflict, Code: "recipient_count_changed",
			Message: fmt.Sprintf("全員宛ての人数が、確かめたときと変わりました（いま %d 人）。", ce.Count),
			Remedy:  "人数を確かめてから、もう一度送ってください。",
		}
		return e.WithField("count", strconv.Itoa(ce.Count))
	case errors.As(err, &le):
		e := &httpx.APIError{Status: http.StatusForbidden, Code: "mail_limit", Message: le.Message, Remedy: le.Remedy}
		if le.Limit > 0 {
			// 画面が「○／100 人」を出し直せるように、いまの実人数と上限を添える
			return e.WithField("count", strconv.Itoa(le.Count)).WithField("limit", strconv.Itoa(le.Limit))
		}
		return e
	case errors.Is(err, mail.ErrNotSender):
		return &httpx.APIError{
			Status: http.StatusForbidden, Code: "not_sender", Message: mail.ErrNotSender.Error() + "。",
			Remedy: "既読の状況は、送信済みの自分のメールを開いて確かめてください。",
		}
	}
	return err
}

func (s *Server) handleMailMeta(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	p := principalFrom(ctx)
	set, err := mail.LoadSettings(ctx, s.db.Read())
	if err != nil {
		return err
	}
	counts, err := s.mail.Counts(ctx, p.UserID)
	if err != nil {
		return err
	}
	files := s.mail.Files()
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"limits": map[string]any{
			"max_recipients": set.MaxRecipients, "max_files": set.MaxFiles, "max_total_mb": set.MaxTotalMB,
			"max_total_bytes": set.MaxTotalBytes(), "max_file_bytes": files.MaxBytes(), "allowed_ext": nonNilStrings(files.AllowedExt()),
		},
		"counts": counts,
		"can": map[string]bool{
			"create": p.Has(rbac.PermMailCreate), "send_all": p.Has(rbac.PermMailSendAll), "manage": p.Has(rbac.PermMailManage),
			"retention": p.Has(rbac.PermMailRetention), "stats": p.Has(rbac.PermMailStats), "audit": p.Has(rbac.PermMailAudit),
			"purge": p.Has(rbac.PermMailPurge),
		},
		"self_id": p.UserID,
	})
	return nil
}

// handleMailRecipients は、宛先の候補（氏名・部署・ログイン ID で探す。自分は出さない）。
//   - all=1 は「全員を選択」の前の人数の確かめ（全員宛て送信の権限を持つ人だけ）
//   - departments=1 は、宛先に選べる部署の一覧（ID・名前・親・送れる人の数）
//   - department=（部署の ID）は、その部署に「いま送れる人」（children=1 で、配下の部署の人も含める）
func (s *Server) handleMailRecipients(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	p := principalFrom(ctx)
	q := r.URL.Query()
	if q.Get("all") == "1" {
		if !p.Has(rbac.PermMailSendAll) {
			return httpx.Forbidden("全員宛て送信の権限がありません。宛先を選んでください。")
		}
		n, err := s.mail.CountEligible(ctx, p.UserID)
		if err != nil {
			return err
		}
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"count": n})
		return nil
	}
	if q.Get("departments") == "1" {
		list, err := s.mail.ListDepartments(ctx, p.UserID)
		if err != nil {
			return err
		}
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": list})
		return nil
	}
	if id := queryInt64(r, "department"); id > 0 {
		list, err := s.mail.DepartmentMembers(ctx, p.UserID, id, q.Get("children") == "1")
		if err != nil {
			return mailError(err)
		}
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": list})
		return nil
	}
	list, err := s.mail.SearchRecipients(ctx, p.UserID, q.Get("q"), queryInt(r, "limit", 50))
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": list})
	return nil
}

// handleMailRecipientCount は、選んでいる最中の宛先が、いま何人になるかを返す（画面の「○／100 人」）。
// 下書きに保存する前の宛先（1 人ずつ選んだ人と、部署）を受け取り、送るときと同じ数え方（重複と自分と送れない人を除く）で数える。
func (s *Server) handleMailRecipientCount(w http.ResponseWriter, r *http.Request) error {
	var in mail.PreviewInput
	if err := httpx.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	p := principalFrom(r.Context())
	pv, err := s.mail.PreviewRecipients(r.Context(), p.UserID, in, p.Has(rbac.PermMailSendAll))
	if err != nil {
		return mailError(err)
	}
	httpx.WriteJSON(w, http.StatusOK, pv)
	return nil
}

func (s *Server) handleMailList(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	p := principalFrom(ctx)
	q := r.URL.Query()
	folder := q.Get("folder")
	if folder == "" {
		folder = mail.FolderInbox
	}
	unread := q.Get("unread") == "1" || q.Get("unread") == "true"
	page := clampInt(queryInt(r, "page", 1), 1, 100000)
	perPage := clampInt(queryInt(r, "per_page", 30), 1, 200)
	items, total, err := s.mail.List(ctx, p.UserID, folder, unread, page, perPage)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": items, "total": total, "page": page, "per_page": perPage})
	return nil
}

func (s *Server) handleMailCounts(w http.ResponseWriter, r *http.Request) error {
	c, err := s.mail.Counts(r.Context(), principalFrom(r.Context()).UserID)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, c)
	return nil
}

// handleMailGet は、メールの詳細を返す（宛先の人が開くと、その人の行だけを既読にする）。
func (s *Server) handleMailGet(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	m, err := s.mail.Open(r.Context(), principalFrom(r.Context()).UserID, id)
	if err != nil {
		return mailError(err)
	}
	httpx.WriteJSON(w, http.StatusOK, m)
	return nil
}

// handleMailReceipts は、既読の状況（差出人だけ。管理者でも、ほかの人のメールは 403）。
func (s *Server) handleMailReceipts(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	rc, err := s.mail.Receipts(r.Context(), principalFrom(r.Context()).UserID, id)
	if err != nil {
		return mailError(err)
	}
	httpx.WriteJSON(w, http.StatusOK, rc)
	return nil
}

func (s *Server) handleMailReply(w http.ResponseWriter, r *http.Request) error {
	return s.mailReply(w, r, false)
}

func (s *Server) handleMailReplyAll(w http.ResponseWriter, r *http.Request) error {
	return s.mailReply(w, r, true)
}

// mailReply は、返信・全員に返信の下書きを作る（宛先はサーバーで作り、除いた人の名前を返す）。
func (s *Server) mailReply(w http.ResponseWriter, r *http.Request, all bool) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	d, err := s.mail.Reply(r.Context(), mailActor(r), id, all)
	if err != nil {
		return mailError(err)
	}
	httpx.WriteJSON(w, http.StatusCreated, d)
	return nil
}

// handleMailForward は、転送の下書きを作る（件名に「Fw: 」・本文に元のメールの引用・宛先は空。元の添付は写す）。
// 元のメールを見られない人には「無い」と同じに返す（404）。
func (s *Server) handleMailForward(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	d, err := s.mail.Forward(r.Context(), mailActor(r), id, fileActor(r))
	if err != nil {
		return mailError(err)
	}
	httpx.WriteJSON(w, http.StatusCreated, d)
	return nil
}

func (s *Server) handleMailBulk(w http.ResponseWriter, r *http.Request) error {
	var in mail.BulkInput
	if err := httpx.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	res, err := s.mail.Bulk(r.Context(), mailActor(r), in)
	if err != nil {
		return mailError(err)
	}
	httpx.WriteJSON(w, http.StatusOK, res)
	return nil
}

func (s *Server) handleMailDrafts(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	page := clampInt(queryInt(r, "page", 1), 1, 100000)
	perPage := clampInt(queryInt(r, "per_page", 30), 1, 200)
	items, total, err := s.mail.Drafts(ctx, principalFrom(ctx).UserID, page, perPage)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": items, "total": total, "page": page, "per_page": perPage})
	return nil
}

func (s *Server) handleMailCreateDraft(w http.ResponseWriter, r *http.Request) error {
	var in mail.DraftInput
	if err := httpx.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	p := principalFrom(r.Context())
	d, err := s.mail.CreateDraft(r.Context(), mailActor(r), in, p.Has(rbac.PermMailSendAll))
	if err != nil {
		return mailError(err)
	}
	httpx.WriteJSON(w, http.StatusCreated, d)
	return nil
}

func (s *Server) handleMailGetDraft(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	d, err := s.mail.GetDraft(r.Context(), principalFrom(r.Context()).UserID, id)
	if err != nil {
		return mailError(err)
	}
	httpx.WriteJSON(w, http.StatusOK, d)
	return nil
}

func (s *Server) handleMailUpdateDraft(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	var in mail.DraftInput
	if err := httpx.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	p := principalFrom(r.Context())
	d, err := s.mail.UpdateDraft(r.Context(), mailActor(r), id, in, p.Has(rbac.PermMailSendAll))
	if err != nil {
		return mailError(err)
	}
	httpx.WriteJSON(w, http.StatusOK, d)
	return nil
}

func (s *Server) handleMailDeleteDraft(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	if err := s.mail.DeleteDraft(r.Context(), mailActor(r), id); err != nil {
		return mailError(err)
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
	return nil
}

// handleMailSend は下書きを送る（版と、全員宛てなら確かめた人数）。
func (s *Server) handleMailSend(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	var in mail.SendInput
	if err := httpx.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	p := principalFrom(r.Context())
	res, err := s.mail.Send(r.Context(), mailActor(r), id, in, p.Has(rbac.PermMailSendAll))
	if err != nil {
		return mailError(err)
	}
	httpx.WriteJSON(w, http.StatusOK, res)
	return nil
}

// handleMailUploadAttachment は、下書きに添付を 1 つ足す（1 回に 1 ファイル。受け取りの共通の口で検査する）。
// どのファイルを受け付けなかったかは、名前を添えて返す（一般の利用者には、検査器の内部の場所・命令を出さない）。
func (s *Server) handleMailUploadAttachment(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	max := s.mail.Files().MaxBytes()
	r.Body = http.MaxBytesReader(w, r.Body, max+1<<20)
	tooLarge := func(name string) error {
		msg := fmt.Sprintf("ファイルを受け取れませんでした。1 つのファイルは %s までです。", byteLabel(max))
		if name != "" {
			msg = fmt.Sprintf("「%s」: %s", filescan.DisplayName(name), msg)
		}
		return httpx.BadRequest(msg, "ファイルの大きさをご確認ください。")
	}
	mr, err := r.MultipartReader()
	if err != nil {
		return httpx.BadRequest("ファイルを受け取れませんでした（送り方が正しくありません）。", "画面から操作し直してください。")
	}
	var file *multipart.Part
	for file == nil {
		part, err := mr.NextPart()
		var mbe *http.MaxBytesError
		switch {
		case errors.Is(err, io.EOF):
			return httpx.BadRequest("ファイルが選ばれていません。", "「ファイルを選ぶ」からファイルを指定してください。")
		case errors.As(err, &mbe):
			return tooLarge("")
		case err != nil:
			return fileIntakeError(r, filescan.ErrInterrupted, "", "file")
		}
		if part.FormName() == "file" && part.FileName() != "" {
			file = part
			continue
		}
		_ = part.Close()
	}
	defer func() { _ = file.Close() }()
	name := file.FileName()
	att, err := s.mail.AddAttachment(ctx, mail.UploadInput{DraftID: id, Name: name, Body: file, Actor: mailActor(r), Scan: fileActor(r)})
	if err != nil {
		var mbe *http.MaxBytesError
		switch {
		case filescan.IsRejection(err):
			// 名前・大きさ・形式で断った（利用者が直せる理由。だれに見せてもよい）
			return httpx.UnprocessableEntity(fmt.Sprintf("「%s」: %s", filescan.DisplayName(name), err.Error())).
				WithField("file", "別のファイルをお試しください。")
		case errors.As(err, &mbe):
			return tooLarge(name)
		}
		// 置き場を使えない（置き場が決まっていない）・容量の上限に達した:
		// どのファイルかを名前で示す（置き場を使えない理由は、管理者にだけ見せる）
		if e := fileStorageError(r, err); e != nil {
			return withFileName(e, name, "file")
		}
		// ウイルスの検査で受け付けなかった（検査器を使えないときも受け付けない）・空き容量・通信の切れ
		if e := fileIntakeError(r, err, name, "file"); e != nil {
			return e
		}
		return mailError(err)
	}
	httpx.WriteJSON(w, http.StatusCreated, att)
	return nil
}

// withFileName は、ファイル 1 つを受け付けなかった応答に、どのファイルかを添える（「名前」: 理由。画面の項目 field にも理由を入れる）。
func withFileName(e *httpx.APIError, name, field string) *httpx.APIError {
	reason := e.Message
	if label := filescan.DisplayName(name); label != "" {
		e.Message = fmt.Sprintf("「%s」: %s", label, e.Message)
	}
	return e.WithField(field, reason)
}

func (s *Server) handleMailDeleteAttachment(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	aid, err := pathID(r, "aid")
	if err != nil {
		return err
	}
	if err := s.mail.DeleteAttachment(r.Context(), mailActor(r), id, aid); err != nil {
		return mailError(err)
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
	return nil
}

func (s *Server) handleMailAttachments(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	page := clampInt(queryInt(r, "page", 1), 1, 100000)
	perPage := clampInt(queryInt(r, "per_page", 30), 1, 200)
	items, total, err := s.mail.Attachments(ctx, principalFrom(ctx).UserID, page, perPage)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": items, "total": total, "page": page, "per_page": perPage})
	return nil
}

// handleMailDownload は添付を返す（そのメールの箱の行〈消していない〉を持つ人か、下書きの本人だけ。ほかは 404）。
func (s *Server) handleMailDownload(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	att, err := s.mail.OpenAttachment(r.Context(), principalFrom(r.Context()).UserID, id)
	if err != nil {
		return mailError(err)
	}
	return s.serveMailFile(w, r, att)
}

// serveMailFile は添付を返す。必ず「添付」として保存させ、ブラウザの中で開かせない（HTML・SVG などを動かさない）。
// 形式はサーバーで決め（送られてきた形式は使わない）、Range にも応える。置き場の記録が、いまの会社のものかを確かめてから、
// フォルダから中継して渡す（CSP を付けるため、署名つきの URL へは移さない）。
func (s *Server) serveMailFile(w http.ResponseWriter, r *http.Request, att *mail.Attachment) error {
	// 大きなファイルを遅い回線（VPN など）で取り出しても、途中で切らない（longresponse.go）
	allowLongResponse(w, fileDownloadWriteLimit)
	err := s.mail.Files().Serve(w, r, att, filestore.ServeOptions{
		ContentType: mail.ContentTypeFor(att.Ext), Disposition: contentDisposition(att.Name),
		CSP: "default-src 'none'; sandbox", Size: att.SizeBytes,
	})
	switch {
	case errors.Is(err, filestore.ErrNotFound):
		return httpx.NotFound("添付ファイルの実体")
	case err != nil:
		return fileStorageReadError(err)
	}
	return nil
}

// handleMailSettings は、会社の社内メールの設定と、選べる範囲を返す（上限は画面の案内にも使う）。
func (s *Server) handleMailSettings(w http.ResponseWriter, r *http.Request) error {
	set, err := mail.LoadSettings(r.Context(), s.db.Read())
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"settings": set, "ranges": mail.Ranges()})
	return nil
}

func (s *Server) handleMailSaveSettings(w http.ResponseWriter, r *http.Request) error {
	var in mail.LimitsInput
	if err := httpx.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	set, err := s.mail.SaveLimits(r.Context(), mailActor(r), in)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"settings": set, "ranges": mail.Ranges()})
	return nil
}

func (s *Server) handleMailSaveRetention(w http.ResponseWriter, r *http.Request) error {
	var in mail.RetentionInput
	if err := httpx.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	set, err := s.mail.SaveRetention(r.Context(), mailActor(r), in)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"settings": set, "ranges": mail.Ranges()})
	return nil
}

// handleMailStats は、会社全体の統計（件数と容量だけ。件名・本文・名前は出さない）。
func (s *Server) handleMailStats(w http.ResponseWriter, r *http.Request) error {
	st, err := s.mail.Stats(r.Context())
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, st)
	return nil
}

// handleMailAuditSearch は、監査の一覧（理由が要る。見るたびに操作履歴に残す）。
func (s *Server) handleMailAuditSearch(w http.ResponseWriter, r *http.Request) error {
	var in mail.AuditQuery
	if err := httpx.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	if in.Page <= 0 {
		in.Page = 1
	}
	items, total, err := s.mail.AuditList(r.Context(), mailActor(r), in)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": items, "total": total, "page": in.Page})
	return nil
}

type mailReasonRequest struct {
	Reason string `json:"reason"`
}

// handleMailAuditMessage は、監査の詳細（理由が要る。見るたびに操作履歴に残す。既読にはしない）。
func (s *Server) handleMailAuditMessage(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	var in mailReasonRequest
	if err := httpx.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	m, err := s.mail.AuditMessage(r.Context(), mailActor(r), in.Reason, id)
	if err != nil {
		return mailError(err)
	}
	httpx.WriteJSON(w, http.StatusOK, m)
	return nil
}

// handleMailAuditAttachment は、監査で添付を開く（理由が要る。開くたびに操作履歴に残す）。
func (s *Server) handleMailAuditAttachment(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	var in mailReasonRequest
	if err := httpx.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	att, err := s.mail.AuditAttachment(r.Context(), mailActor(r), in.Reason, id)
	if err != nil {
		// 置き場から読めない（フォルダが読めない など）ときは、見たことを残さずに断る
		return mailError(fileStorageReadError(err))
	}
	return s.serveMailFile(w, r, att)
}

type mailPurgeRequest struct {
	MessageID int64  `json:"message_id"`
	Reason    string `json:"reason"`
}

// handleMailPurge は、会社全体からの完全削除（専用の権限・5 分以内の再認証・理由。保持の日数より優先して、すぐ実体を消す）。
func (s *Server) handleMailPurge(w http.ResponseWriter, r *http.Request) error {
	if err := s.requireFreshAuth(r); err != nil {
		return err
	}
	var in mailPurgeRequest
	if err := httpx.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	if in.MessageID <= 0 {
		return httpx.BadRequest("消すメールが指定されていません。", "監査の画面で、消すメールを開いてから操作してください。")
	}
	res, err := s.mail.PurgeCompanyWide(r.Context(), mailActor(r), in.MessageID, in.Reason)
	if err != nil {
		return mailError(err)
	}
	httpx.WriteJSON(w, http.StatusOK, res)
	return nil
}
