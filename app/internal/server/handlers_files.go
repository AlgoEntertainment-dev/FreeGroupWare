package server

import (
	"database/sql"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"gyomu/app/internal/approval"
	"gyomu/app/internal/attach"
	"gyomu/app/internal/audit"
	"gyomu/app/internal/biz"
	"gyomu/app/internal/export"
	"gyomu/app/internal/filescan"
	"gyomu/app/internal/filestore"
	"gyomu/app/internal/httpx"
	"gyomu/app/internal/modules"
	"gyomu/app/internal/rbac"
	"gyomu/app/internal/seed"
	"gyomu/app/internal/timeutil"
	"gyomu/app/internal/trash"
)

// ---------------------------------------------------------------------------
// 添付ファイル
// ---------------------------------------------------------------------------

// checkAttachmentAccess は添付先に対する権限を確認する。
//
// 添付ファイル経由で本体データの権限を回避できないよう、
// 「添付ファイルの権限」と「添付先の権限」の両方を要求する。
func (s *Server) checkAttachmentAccess(r *http.Request, ownerType string, write bool) error {
	p := principalFrom(r.Context())

	kind, ok := attach.Kind(ownerType)
	if !ok {
		return httpx.BadRequest(
			"添付できる場所ではありません。",
			"画面から操作し直してください。")
	}

	// モジュールが無効なら添付も使えない
	if kind.Module != "" {
		enabled, err := modules.IsEnabled(r.Context(), s.db.Read(), kind.Module)
		if err != nil {
			return err
		}
		if !enabled {
			return httpx.NotFound(kind.Label)
		}
	}

	need := kind.ReadPermission
	attachNeed := rbac.PermAttachmentRead
	if write {
		need = kind.WritePermission
		attachNeed = rbac.PermAttachmentCreate
	}

	if _, err := p.Require(attachNeed); err != nil {
		return httpx.Forbidden("添付ファイルを扱う権限がありません。")
	}
	if _, err := p.Require(need); err != nil {
		return httpx.Forbidden(fmt.Sprintf("%sを扱う権限がありません。", kind.Label))
	}
	// 見られる範囲が記録ごとに決まる添付先（経費の領収書など）は、その記録を見られる人かも確かめる
	if check, ok := s.attachmentOwnerChecks()[ownerType]; ok {
		return check(r, write)
	}
	return nil
}

func (s *Server) handleListAttachments(w http.ResponseWriter, r *http.Request) error {
	ownerType := r.URL.Query().Get("owner_type")
	ownerID, err := strconv.ParseInt(r.URL.Query().Get("owner_id"), 10, 64)
	if err != nil || ownerID <= 0 {
		return httpx.BadRequest("添付先が指定されていません。", "画面から操作し直してください。")
	}
	if err := s.checkAttachmentAccess(r, ownerType, false); err != nil {
		return err
	}

	list, err := s.attach.List(r.Context(), ownerType, ownerID)
	if err != nil {
		return err
	}
	// 見る人が外せるファイルか（画面は、記録を直せるときに、外せるファイルにだけ「削除」を出す）
	type listItem struct {
		attach.Attachment
		CanDelete bool `json:"can_delete"`
	}
	p := principalFrom(r.Context())
	// 販売の伝票を直せない状態のときは、付けた本人にも「外せる」と言わない（削除の権限のある管理者は外せる）
	locked, err := s.salesAttachmentLocked(r.Context(), ownerType, ownerID)
	if err != nil {
		return err
	}
	items := make([]listItem, 0, len(list))
	for _, a := range list {
		can := canDeleteAttachment(p, &a) && (p.Has(rbac.PermAttachmentDelete) || !locked)
		items = append(items, listItem{Attachment: a, CanDelete: can})
	}

	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"items": items,
		"total": len(items),
		"limits": map[string]any{
			"max_bytes":   s.attach.MaxBytes(),
			"max_label":   fmt.Sprintf("%d MB", s.attach.MaxBytes()/1024/1024),
			"allowed_ext": s.attach.AllowedExt(),
		},
	})
	return nil
}

// handleUploadAttachment はファイルを受け取る。
//
// multipart の送信を先頭から順に読む。ファイルの中身は、受け取りの共通の口（filescan）が隔離の場所へ直接書く
// （ParseMultipartForm のように、大きなファイルを OS の一時フォルダへ先に置くことはしない）。
// 添付先（owner_type・owner_id）と送信の識別子（request_key）は、ファイルより前に送る（画面はこの順で送る）。
func (s *Server) handleUploadAttachment(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	p := principalFrom(ctx)

	// 上限より少し大きい値で頭打ちにし、極端に大きい送信でメモリやディスクを使い切らないようにする
	maxRequest := s.attach.MaxBytes() + 1<<20
	r.Body = http.MaxBytesReader(w, r.Body, maxRequest)
	tooLarge := httpx.BadRequest(
		fmt.Sprintf("ファイルを受け取れませんでした。%s までのファイルを登録できます。", byteLabel(s.attach.MaxBytes())),
		"ファイルの大きさをご確認ください。")

	mr, err := r.MultipartReader()
	if err != nil {
		return httpx.BadRequest("ファイルを受け取れませんでした（送り方が正しくありません）。", "画面から操作し直してください。")
	}
	// ファイルより前の項目（添付先・送信の識別子）を読む。添付先ごとの確かめ（r.FormValue）がこの値を読むよう、r.Form に入れる
	// （r.Form があれば、本文を読み直さない）
	form := url.Values{}
	var file *multipart.Part
	for file == nil {
		part, err := mr.NextPart()
		var mbe *http.MaxBytesError
		switch {
		case errors.Is(err, io.EOF):
			return httpx.BadRequest("ファイルが選ばれていません。", "「ファイルを選ぶ」からファイルを指定してください。")
		case errors.As(err, &mbe):
			return tooLarge
		case err != nil:
			return fileIntakeError(r, filescan.ErrInterrupted, "", "file")
		}
		if part.FormName() == "file" {
			if part.FileName() == "" {
				_ = part.Close()
				return httpx.BadRequest("ファイルが選ばれていません。", "「ファイルを選ぶ」からファイルを指定してください。")
			}
			file = part
			continue
		}
		v, err := io.ReadAll(io.LimitReader(part, 4<<10+1))
		_ = part.Close()
		if err != nil || len(v) > 4<<10 {
			return httpx.BadRequest("送られてきた項目を読めませんでした。", "画面から操作し直してください。")
		}
		form.Add(part.FormName(), string(v))
	}
	defer func() { _ = file.Close() }()
	r.PostForm = form
	r.Form = url.Values{}
	for _, vs := range []url.Values{form, r.URL.Query()} {
		for k, v := range vs {
			r.Form[k] = append(r.Form[k], v...)
		}
	}

	ownerType := r.FormValue("owner_type")
	ownerID, err := strconv.ParseInt(r.FormValue("owner_id"), 10, 64)
	if err != nil || ownerID <= 0 {
		return httpx.BadRequest("添付先が指定されていません。", "画面から操作し直してください（添付先は、ファイルより前に送ってください）。")
	}
	if err := s.checkAttachmentAccess(r, ownerType, true); err != nil {
		return err
	}

	att, err := s.attach.Save(ctx, attach.SaveInput{
		OwnerType:    ownerType,
		OwnerID:      ownerID,
		OriginalName: file.FileName(),
		Reader:       file,
		UploadedBy:   p.UserID,
		// 押し直し（時間切れのあとなど）で同じファイルを二重に登録しない
		RequestKey: r.FormValue("request_key"),
		// 検査の記録に残す、送った人
		Actor: fileActor(r),
	})
	if err != nil {
		var mbe *http.MaxBytesError
		switch {
		case filescan.IsRejection(err):
			// 名前・大きさ・形式で断った（利用者が直せる理由。だれに見せてもよい）
			return httpx.UnprocessableEntity(err.Error()).
				WithField("file", "別のファイルをお試しください。")
		case errors.As(err, &mbe):
			return tooLarge
		case errors.Is(err, attach.ErrUnknownOwner):
			return httpx.BadRequest(err.Error(), "画面から操作し直してください。")
		case errors.Is(err, attach.ErrDuplicate):
			return &httpx.APIError{Status: http.StatusConflict, Code: "attachment_duplicate", Message: err.Error(),
				Remedy: "一覧をご確認ください（二重に登録しないため、同じ名前・同じ中身のファイルは 1 つだけ登録できます）。"}
		}
		// ウイルスの検査で受け付けなかった（一般の利用者には理由の詳しいことを出さない）・空き容量・通信の切れ
		if e := fileIntakeError(r, err, file.FileName(), "file"); e != nil {
			return e
		}
		return err
	}

	// 押し直しで前に登録したものを返したときは、操作履歴を二重に残さない（応答には X-Gyomu-Replay が付く）
	if !biz.Replayed(ctx) {
		e := auditEntryBase(r)
		e.Action = audit.ActionCreate
		e.TargetType = "attachment"
		e.TargetID = &att.ID
		e.Summary = fmt.Sprintf("添付ファイル「%s」を登録しました", att.OriginalName)
		e.Detail = map[string]any{"owner_type": ownerType, "owner_id": ownerID, "size_bytes": att.SizeBytes,
			"format": att.Format, "sha256": att.SHA256}
		audit.Record(ctx, s.db.Write(), e)
	}

	httpx.WriteJSON(w, http.StatusCreated, att)
	return nil
}

// handleDownloadAttachment はファイルを返す。
//
// 必ず「添付」として返し、ブラウザの画面内で開かせない。
// HTML や SVG が画面内で実行されるのを防ぐため。
func (s *Server) handleDownloadAttachment(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}

	att, err := s.attach.Get(r.Context(), id)
	if err != nil {
		return err
	}
	if err := s.checkAttachmentAccess(r, att.OwnerType, false); err != nil {
		return err
	}

	// 大きなファイルを遅い回線（VPN など）で取り出しても、途中で切らない（longresponse.go）
	allowLongResponse(w, fileDownloadWriteLimit)
	// 置き場の記録が、いまの会社のものかを確かめてから、アプリが中継して渡す（Range に応える。署名つきの URL へは移さない。
	// 見出し: Content-Type・nosniff・no-store・Content-Disposition）
	if err := s.attach.Serve(w, r, att, contentDisposition(att.OriginalName)); err != nil {
		if errors.Is(err, filestore.ErrNotFound) {
			return httpx.NotFound("添付ファイルの実体")
		}
		return fileStorageReadError(err)
	}

	e := auditEntryBase(r)
	e.Action = audit.ActionExport
	e.TargetType = "attachment"
	e.TargetID = &att.ID
	e.Summary = fmt.Sprintf("添付ファイル「%s」をダウンロードしました", att.OriginalName)
	audit.Record(r.Context(), s.db.Write(), e)
	return nil
}

// handleDeleteAttachment は添付ファイルを外す（ごみ箱へ。ファイルの実体は、完全に削除するまで残す）。
func (s *Server) handleDeleteAttachment(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	return s.trashDelete(w, r, trash.KindAttachment, id)
}

// deleteAttachment は添付ファイルを論理削除し、ごみ箱に入れる（付けた記録を直せるあいだだけ。削除の権限が無い人は、自分で付けたものだけ）。
func (s *Server) deleteAttachment(r *http.Request, id int64) error {
	ctx := r.Context()
	att, err := s.attach.Get(ctx, id)
	if err != nil {
		return err
	}

	p := principalFrom(ctx)
	if !canDeleteAttachment(p, att) {
		return httpx.Forbidden("添付ファイルを削除する権限がありません（自分で付けたファイルだけを外せます）。")
	}
	// 付けた記録を直せるか（経費なら、申請した本人が直せるとき＝下書き・差戻し・取下げだけ）
	if err := s.checkAttachmentAccess(r, att.OwnerType, true); err != nil {
		return err
	}
	// 削除の権限（管理者）が無く、付けた本人として外すときは、販売の伝票を直せるあいだだけ（確定・発行した伝票から証拠を黙って外さない）
	if !p.Has(rbac.PermAttachmentDelete) {
		locked, err := s.salesAttachmentLocked(ctx, att.OwnerType, att.OwnerID)
		if err != nil {
			return err
		}
		if locked {
			return &httpx.APIError{
				Status: http.StatusConflict, Code: "attachment_locked",
				Message: "この伝票は、申請中・確定・発行済みなどのため、付けたファイルを外せません。",
				Remedy:  "外す必要があるときは、伝票を直せる状態に戻す（申請の取り下げ・取り消しなど）か、管理者に依頼してください。",
			}
		}
	}

	return s.db.Tx(ctx, func(tx *sql.Tx) error {
		if err := s.attach.SoftDelete(ctx, tx, id); err != nil {
			return err
		}
		origin := "添付ファイル"
		if k, ok := attach.Kind(att.OwnerType); ok {
			origin = k.Label + "の添付ファイル"
		}
		if err := trash.Record(ctx, tx, trash.Entry{Kind: trash.KindAttachment, RecordID: id, Label: att.OriginalName,
			Origin: origin, Actor: bizActor(r)}); err != nil {
			return err
		}
		e := auditEntryBase(r)
		e.Action = audit.ActionDelete
		e.TargetType = "attachment"
		e.TargetID = &id
		e.Summary = fmt.Sprintf("添付ファイル「%s」を削除しました（ごみ箱へ）", att.OriginalName)
		return audit.Write(ctx, tx, e)
	})
}

// canDeleteAttachment は、添付ファイルを外してよい人か（付けた記録を直せるかは、別に checkAttachmentAccess で確かめる）。
// 添付を削除する権限（管理者の既定）がある人は、だれが付けたファイルでも外せる。無い人は、自分で付けたファイルだけ
// （経費の領収書の付け直しなど。画面の案内「付け外しできるのは、申請した本人が直せるとき」と同じ）。
func canDeleteAttachment(p *rbac.Principal, att *attach.Attachment) bool {
	if p == nil || att == nil {
		return false
	}
	if p.Has(rbac.PermAttachmentDelete) {
		return true
	}
	return p.Has(rbac.PermAttachmentCreate) && att.UploadedBy != nil && *att.UploadedBy == p.UserID
}

// contentDisposition は日本語のファイル名でも正しく保存できるヘッダを作る。
func contentDisposition(name string) string {
	// 古いブラウザ向けの ASCII 名と、RFC 5987 の UTF-8 名を併記する
	ascii := strings.Map(func(r rune) rune {
		if r > 126 || r < 32 || r == '"' || r == '\\' {
			return '_'
		}
		return r
	}, name)
	if strings.TrimSpace(strings.ReplaceAll(ascii, "_", "")) == "" {
		ascii = "download"
	}
	return fmt.Sprintf(`attachment; filename="%s"; filename*=UTF-8''%s`,
		ascii, url.PathEscape(name))
}

// ---------------------------------------------------------------------------
// CSV / Excel 出力
// ---------------------------------------------------------------------------

// writeTableDownload は表を CSV または Excel として返す。
func (s *Server) writeTableDownload(w http.ResponseWriter, r *http.Request, baseName string, table export.Table) error {
	format := export.NormalizeFormat(r.URL.Query().Get("format"))

	ext := ".csv"
	if format == "xlsx" {
		ext = ".xlsx"
	}
	fileName := export.FileName(baseName, ext)

	h := w.Header()
	h.Set("Content-Type", export.ContentType(format))
	h.Set("Cache-Control", "private, no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Disposition", contentDisposition(fileName))

	var err error
	if format == "xlsx" {
		err = export.WriteExcel(w, []export.Table{table})
	} else {
		err = export.WriteCSV(w, table)
	}
	if err != nil {
		// ヘッダ送信済みのため、ここでは記録のみ
		return err
	}

	e := auditEntryBase(r)
	e.Action = audit.ActionExport
	e.TargetType = table.Name
	e.Summary = fmt.Sprintf("%s を %s で出力しました（%d 件）", baseName, strings.ToUpper(format), len(table.Rows))
	audit.Record(r.Context(), s.db.Write(), e)
	return nil
}

// handleExportEmployees は社員名簿を出力する。
//
// 一覧と同じ絞り込み・同じ部署スコープを適用する。
// 画面で見えないデータが出力で漏れないようにするため。
func (s *Server) handleExportEmployees(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	p := principalFrom(ctx)

	scope, err := p.Require(rbac.PermEmployeeRead)
	if err != nil {
		return err
	}
	vis, err := p.Resolve(ctx, s.db.Read(), scope)
	if err != nil {
		return err
	}
	scopeClause, scopeArgs := vis.DepartmentFilter("e.department_id", "e.id")

	where := []string{"e.deleted_at IS NULL", scopeClause}
	args := append([]any{}, scopeArgs...)

	if q := strings.TrimSpace(r.URL.Query().Get("q")); q != "" {
		where = append(where, `(e.last_name LIKE ? OR e.first_name LIKE ?
            OR e.last_name_kana LIKE ? OR e.first_name_kana LIKE ?
            OR e.employee_no LIKE ? OR e.email LIKE ?)`)
		like := "%" + q + "%"
		args = append(args, like, like, like, like, like, like)
	}
	if dept := r.URL.Query().Get("department_id"); dept != "" {
		where = append(where, "e.department_id = ?")
		args = append(args, dept)
	}
	if status := r.URL.Query().Get("status"); status != "" {
		where = append(where, "e.status = ?")
		args = append(args, status)
	}

	showConfidential := p.Has(rbac.PermEmployeeConfidential)

	// 一覧と同じ並び順（並べ替えの指定があればそれ。許可リストに無い項目は 422）
	spec, err := listSort(r, employeeSort)
	if err != nil {
		return err
	}

	rows, err := s.db.Read().QueryContext(ctx, `
        SELECT e.employee_no, e.last_name, e.first_name, e.last_name_kana, e.first_name_kana,
               COALESCE(d.name,''), e.position, e.employment_type, e.status,
               COALESCE(e.hired_on,''), COALESCE(e.retired_on,''),
               e.phone, e.mobile, e.email,
               COALESCE(e.birth_date,''), e.emergency_contact_name,
               e.emergency_contact_relation, e.emergency_contact_phone
        FROM employee e
        LEFT JOIN department d ON d.id = e.department_id
        WHERE `+strings.Join(where, " AND ")+`
        ORDER BY `+employeeSort.OrderBy(spec), args...)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()

	table := export.Table{
		Name:  "社員名簿",
		Title: "社員名簿",
		Headers: []string{
			"社員番号", "姓", "名", "姓（カナ）", "名（カナ）", "部署", "役職",
			"雇用区分", "在籍状態", "入社日", "退職日", "電話番号", "携帯番号", "メールアドレス",
		},
		Rows: [][]string{},
	}
	if showConfidential {
		table.Headers = append(table.Headers, "生年月日", "緊急連絡先（氏名）", "続柄", "緊急連絡先（電話）")
	}

	for rows.Next() {
		var (
			no, last, first, lastKana, firstKana, dept, position string
			empType, status, hired, retired                      string
			phone, mobile, email                                 string
			birth, ecName, ecRel, ecPhone                        string
		)
		if err := rows.Scan(&no, &last, &first, &lastKana, &firstKana, &dept, &position,
			&empType, &status, &hired, &retired, &phone, &mobile, &email,
			&birth, &ecName, &ecRel, &ecPhone); err != nil {
			return err
		}

		record := []string{
			no, last, first, lastKana, firstKana, dept, position,
			employmentTypeLabel(empType), employeeStatusLabel(status),
			formatDateForExport(hired), formatDateForExport(retired),
			phone, mobile, email,
		}
		if showConfidential {
			record = append(record, formatDateForExport(birth), ecName, ecRel, ecPhone)
		}
		table.Rows = append(table.Rows, record)
	}
	if err := rows.Err(); err != nil {
		return err
	}

	return s.writeTableDownload(w, r, "社員名簿", table)
}

// handleExportDepartments は部署一覧を出力する。
func (s *Server) handleExportDepartments(w http.ResponseWriter, r *http.Request) error {
	rows, err := s.db.Read().QueryContext(r.Context(), `
        SELECT d.code, d.name, COALESCE(pd.name, ''),
               (SELECT COUNT(*) FROM employee e WHERE e.department_id = d.id AND e.deleted_at IS NULL)
        FROM department d
        LEFT JOIN department pd ON pd.id = d.parent_id
        WHERE d.deleted_at IS NULL
        ORDER BY d.sort_order, d.code`)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()

	table := export.Table{
		Name: "部署一覧", Title: "部署一覧",
		Headers: []string{"部署コード", "部署名", "上位部署", "所属人数"},
		Rows:    [][]string{},
	}
	for rows.Next() {
		var code, name, parent string
		var count int
		if err := rows.Scan(&code, &name, &parent, &count); err != nil {
			return err
		}
		if parent == "" {
			parent = "（最上位）"
		}
		table.Rows = append(table.Rows, []string{code, name, parent, strconv.Itoa(count)})
	}
	if err := rows.Err(); err != nil {
		return err
	}
	return s.writeTableDownload(w, r, "部署一覧", table)
}

// handleExportAuditLogs は操作履歴を出力する。
func (s *Server) handleExportAuditLogs(w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	// 一覧と同じ並び順（並べ替えの指定があればそれ。許可リストに無い項目は 422）
	spec, err := listSort(r, audit.ListSort)
	if err != nil {
		return err
	}

	list, _, err := audit.List(r.Context(), s.db.Read(), audit.Query{
		Action:  q.Get("action"),
		Actor:   q.Get("actor"),
		Target:  q.Get("target_type"),
		From:    q.Get("from"),
		To:      q.Get("to"),
		Keyword: q.Get("q"),
		Limit:   500,
		Sort:    spec,
	})
	if err != nil {
		return err
	}

	table := export.Table{
		Name: "操作履歴", Title: "操作履歴",
		Headers: []string{"日時", "利用者", "操作", "内容", "対象", "接続元"},
		Rows:    [][]string{},
	}
	for _, log := range list {
		table.Rows = append(table.Rows, []string{
			formatDateTimeForExport(log.OccurredAt),
			log.ActorLoginID, log.ActionLabel, log.Summary, log.TargetType, log.IP,
		})
	}
	return s.writeTableDownload(w, r, "操作履歴", table)
}

// handleExportApprovals は申請一覧を出力する。
func (s *Server) handleExportApprovals(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	p := principalFrom(ctx)

	scope, err := p.Require(rbac.PermApprovalRead)
	if err != nil {
		return err
	}
	vis, err := p.Resolve(ctx, s.db.Read(), scope)
	if err != nil {
		return err
	}

	f := approvalListFilterFor(r, p, vis)
	f.Limit = 500
	f.Offset = 0
	// 一覧と同じ並び順（並べ替えの指定があればそれ。許可リストに無い項目は 422）。見られる範囲の条件（f）は変えない
	if f.Sort, err = listSort(r, approval.ListSort); err != nil {
		return err
	}
	// 一覧と同じ決まりで、見てよい申請だけを出す
	viewer, err := s.approvalViewer(ctx, p)
	if err != nil {
		return err
	}
	f.Viewer = &viewer

	list, _, err := s.approval.List(ctx, f)
	if err != nil {
		return err
	}

	table := export.Table{
		Name: "申請一覧", Title: "申請一覧",
		Headers: []string{"状態", "種別", "件名", "申請者", "金額", "申請日時", "決定日時"},
		Rows:    [][]string{},
	}
	for _, req := range list {
		amount := ""
		if req.Amount != 0 {
			amount = strconv.FormatInt(req.Amount, 10)
		}
		table.Rows = append(table.Rows, []string{
			req.StatusLabel, req.TargetTypeName, req.Title, req.RequesterName, amount,
			formatDateTimeForExport(req.RequestedAt),
			formatDateTimeForExport(req.DecidedAt),
		})
	}
	return s.writeTableDownload(w, r, "申請一覧", table)
}

// ---------------------------------------------------------------------------
// 全データエクスポート
// ---------------------------------------------------------------------------

// handleExportAll はすべてのデータを zip で返す。
func (s *Server) handleExportAll(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	// 添付・共有資料が多くても、遅い回線（VPN など）で途中で切らない（longresponse.go）
	allowLongResponse(w, exportAllWriteLimit)

	fileName := export.FileName("全データ", ".zip")

	h := w.Header()
	h.Set("Content-Type", "application/zip")
	h.Set("Cache-Control", "private, no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Disposition", contentDisposition(fileName))

	// 社内メール（表・添付・お知らせ）は、社内メールの監査の権限を持つ人の書き出しにだけ入れる（私信になりうるため）
	includeMail := principalFrom(ctx).Has(rbac.PermMailAudit)
	o := export.Options{
		AttachmentDir: s.cfg.AttachmentDir(), SharedDocDir: s.cfg.SharedDocumentDir(), MailAttachmentDir: s.cfg.MailAttachmentDir(),
		AppVersion: s.version, IncludeMail: includeMail,
	}
	summary, err := export.ExportAllWith(ctx, s.db, o, w)
	if err != nil {
		return err
	}

	e := auditEntryBase(r)
	e.Action = audit.ActionExport
	e.TargetType = "all_data"
	e.Summary = fmt.Sprintf("すべてのデータを書き出しました（添付 %d 件・共有資料 %d 件）", summary.AttachmentCount, summary.SharedDocumentCount)
	if !includeMail {
		e.Summary += "。" + export.MailExcludedNote
	}
	e.Detail = map[string]any{"tables": len(summary.TableRowCounts), "attachments": summary.AttachmentCount,
		"shared_documents": summary.SharedDocumentCount, "mail_included": includeMail}
	audit.Record(ctx, s.db.Write(), e)
	if includeMail {
		// 社内メールを入れたことは、監査での閲覧としても残す（件数と大きさだけ）
		m := auditEntryBase(r)
		m.Action = audit.ActionMailAuditView
		m.TargetType = "all_data"
		m.Summary = fmt.Sprintf("全データの書き出しに社内メールを含めました（メール %d 通・添付 %d 件）",
			summary.TableRowCounts["mail_message"], summary.MailAttachmentCount)
		m.Detail = map[string]any{"view": "export_all", "messages": summary.TableRowCounts["mail_message"],
			"mail_attachments": summary.MailAttachmentCount, "mail_attachment_bytes": summary.MailAttachmentBytes}
		audit.Record(ctx, s.db.Write(), m)
	}
	return nil
}

// ---------------------------------------------------------------------------
// デモデータ
// ---------------------------------------------------------------------------

func (s *Server) handleDemoStatus(w http.ResponseWriter, r *http.Request) error {
	seeded, err := seed.IsSeeded(r.Context(), s.db.Read())
	if err != nil {
		return err
	}
	// 発行した帳票（確定した見積・納品書・請求書）は、あとから消せない。
	// 入れる前の注意と、いま残っているものを画面に出す
	kept, err := seed.Retained(r.Context(), s.db.Read())
	if err != nil {
		return err
	}
	out := map[string]any{"seeded": seeded, "retained": kept, "retained_notice": seed.RetainedNotice}
	out["password"] = seed.DemoPassword
	httpx.WriteJSON(w, http.StatusOK, out)
	return nil
}

func (s *Server) handleInstallDemo(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()

	res, err := seed.InstallWith(ctx, s.db, demoActor(r), seed.Options{})
	if err != nil {
		// 前に消したときに残した発行済みの帳票があるときは、入れ直せない理由をそのまま伝える
		var re *seed.RetainedError
		if errors.As(err, &re) {
			return httpx.UnprocessableEntity(re.Error()).
				WithField("demo", "発行した帳票は消せないため、同じお客様・同じ番号で入れ直せません。")
		}
		if errors.Is(err, seed.ErrAlreadySeeded) {
			return httpx.UnprocessableEntity("お試し用データはすでに入っています。").
				WithField("demo", "二重に入れないようにしています。削除してから入れ直してください。")
		}
		// 途中で失敗したとき（途中まで入れたものは取り除いてある）は、理由と結果をそのまま伝える
		var ie *seed.InstallError
		if errors.As(err, &ie) {
			return httpx.UnprocessableEntity(ie.Error())
		}
		return err
	}

	e := auditEntryBase(r)
	e.Action = audit.ActionCreate
	e.TargetType = "demo_data"
	e.Summary = "お試し用データを追加しました"
	e.Detail = map[string]any{"employees": res.Employees, "departments": res.Departments, "customers": res.Customers,
		"quotes": res.Quotes, "orders": res.Orders, "invoices": res.Invoices, "projects": res.Projects, "items": res.Items,
		"enabled_modules": res.EnabledModules}
	audit.Record(ctx, s.db.Write(), e)

	httpx.WriteJSON(w, http.StatusCreated, res)
	return nil
}

func (s *Server) handleRemoveDemo(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()

	res, err := seed.RemoveAs(ctx, s.db, demoActor(r))
	if err != nil {
		return err
	}

	e := auditEntryBase(r)
	e.Action = audit.ActionDelete
	e.TargetType = "demo_data"
	e.Summary = "お試し用データを削除しました"
	e.Detail = map[string]any{"customers": res.Customers, "quotes": res.Quotes, "orders": res.Orders,
		"invoices": res.Invoices, "payments": res.Payments, "projects": res.Projects, "items": res.Items,
		"users": res.Users, "withdrawn": res.Withdrawn, "retained_documents": res.Retained.Documents()}
	if res.Retained.Documents() > 0 {
		e.Summary = "お試し用データを削除しました（発行した帳票 " + res.Retained.Note() + " は残しました）"
	}
	audit.Record(ctx, s.db.Write(), e)

	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "message": res.Message, "removed": res})
	return nil
}

// demoActor は、お試し用データを入れる・消す人（操作履歴に残す接続元などを含む）。
func demoActor(r *http.Request) seed.Actor {
	e := auditEntryBase(r)
	a := seed.Actor{LoginID: e.ActorLoginID, IP: e.IP, UserAgent: e.UserAgent, RequestID: e.RequestID}
	if e.ActorUserID != nil {
		a.UserID = *e.ActorUserID
	}
	return a
}

// ---------------------------------------------------------------------------
// 補助
// ---------------------------------------------------------------------------

func employmentTypeLabel(v string) string {
	switch v {
	case "fulltime":
		return "正社員"
	case "contract":
		return "契約社員"
	case "parttime":
		return "パート・アルバイト"
	case "temporary":
		return "派遣"
	case "officer":
		return "役員"
	default:
		return v
	}
}

func employeeStatusLabel(v string) string {
	switch v {
	case "active":
		return "在籍"
	case "leave":
		return "休職"
	case "retired":
		return "退職"
	default:
		return v
	}
}

// formatDateForExport は YYYY-MM-DD を日本形式へ直す。
func formatDateForExport(s string) string {
	if s == "" {
		return ""
	}
	return strings.ReplaceAll(s, "-", "/")
}

// formatDateTimeForExport は UTC の日時を日本時間の表示へ直す。
func formatDateTimeForExport(s string) string {
	if s == "" {
		return ""
	}
	t, err := timeutil.Parse(s)
	if err != nil {
		return s
	}
	return t.In(timeutil.JST).Format("2006/01/02 15:04")
}

func byteLabel(n int64) string {
	if n >= 1024*1024 {
		return fmt.Sprintf("%d MB", n/1024/1024)
	}
	return fmt.Sprintf("%d KB", n/1024)
}
