package server

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"gyomu/app/internal/audit"
	"gyomu/app/internal/etrans"
	"gyomu/app/internal/filescan"
	"gyomu/app/internal/filestore"
	"gyomu/app/internal/httpx"
	"gyomu/app/internal/rbac"
	"gyomu/app/internal/salesscope"
	"gyomu/app/internal/trash"
)

// 電子取引データの保存の API（電子帳簿保存法 7 条）。
//
//   - 見られる記録は etrans.Access（記録の担当部署と役割の範囲）で決め、範囲の外は 404（有るかどうかも見せない）
//   - 元ファイルは 1 つずつ受け取りながら確かめ（上限・空き容量・形式・マルウェア検査）、
//     DB に登録できたものだけを残す（検査を通っていないファイルは、DB の trigger でも断る）
//   - 関連づける帳票は、販売の見える範囲（salesscope）でも確かめる（見られない伝票には結び付けない）

func (s *Server) etransAccess(r *http.Request) (etrans.Access, error) {
	return etrans.ResolveAccess(r.Context(), s.db.Read(), principalFrom(r.Context()))
}

// etransFileError は、元ファイルの受け取りの失敗を、画面に出せる応答にする。
func etransFileError(r *http.Request, err error, name string) error {
	label := etrans.CleanFileName(name)
	var mbe *http.MaxBytesError
	switch {
	case errors.As(err, &mbe):
		e := httpx.UnprocessableEntity("送られてきたファイルが大きすぎます。")
		e.Code = "etrans_file_rejected"
		return e.WithField("file", "ファイルを小さくしてください。")
	case filescan.IsRejection(err):
		e := httpx.UnprocessableEntity(fmt.Sprintf("「%s」を登録できません。%s", label, err.Error()))
		e.Code = "etrans_file_rejected"
		return e.WithField("file", err.Error())
	}
	if e := fileIntakeError(r, err, name, "file"); e != nil {
		return e
	}
	return err
}

// readEtransUpload は、multipart の送信から「meta」（JSON）と元ファイルを 1 つ読み、
// 受け取りの共通の口（filescan）で確かめてから置く。
func (s *Server) readEtransUpload(w http.ResponseWriter, r *http.Request, meta any) (etrans.Stored, error) {
	files := s.etrans.Files()
	r.Body = http.MaxBytesReader(w, r.Body, files.MaxBytes()+(1<<20))
	mr, err := r.MultipartReader()
	if err != nil {
		return etrans.Stored{}, httpx.BadRequest("ファイルを受け取れませんでした（送り方が正しくありません）。", "画面から操作し直してください。")
	}
	if err := files.CheckSpace(r.ContentLength); err != nil {
		return etrans.Stored{}, etransFileError(r, err, "")
	}
	var stored etrans.Stored
	fail := func(err error) (etrans.Stored, error) {
		if stored.StoredName != "" {
			files.Discard(stored)
		}
		return etrans.Stored{}, err
	}
	for {
		part, err := mr.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			var mbe *http.MaxBytesError
			if errors.As(err, &mbe) {
				return fail(etransFileError(r, err, ""))
			}
			return fail(etransFileError(r, etrans.ErrInterrupted, ""))
		}
		switch part.FormName() {
		case "meta":
			err := json.NewDecoder(io.LimitReader(part, 64<<10)).Decode(meta)
			_ = part.Close()
			if err != nil {
				return fail(httpx.BadRequest("入力した内容を読めませんでした。", "画面から操作し直してください。"))
			}
		case "file", "files":
			name := part.FileName()
			if name == "" {
				_ = part.Close()
				continue
			}
			if stored.StoredName != "" {
				_ = part.Close()
				return fail(httpx.UnprocessableEntity("元ファイルは 1 つだけ選んでください。").
					WithField("file", "1 件につき 1 つのファイルを登録します（複数あるときは、まとめた PDF にするか、別の記録として登録してください）。"))
			}
			st, err := s.etrans.Files().Put(r.Context(), etrans.Upload{Name: name, Body: part, Actor: fileActor(r)})
			_ = part.Close()
			if err != nil {
				return fail(etransFileError(r, err, name))
			}
			stored = st
		default:
			_ = part.Close()
		}
	}
	return stored, nil
}

// ---------------------------------------------------------------------------
// 画面に要るもの
// ---------------------------------------------------------------------------

func (s *Server) handleEtransMeta(w http.ResponseWriter, r *http.Request) error {
	a, err := s.etransAccess(r)
	if err != nil {
		return err
	}
	set, err := s.etrans.Settings(r.Context())
	if err != nil {
		return err
	}
	depts, err := s.departmentRefs(r)
	if err != nil {
		return err
	}
	all, own := a.AssignableDepartments()
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"doc_types": etrans.DocTypes, "directions": etrans.Directions, "link_types": etrans.LinkTypes,
		"formats": etrans.Formats, "allowed_text": etrans.AllowedText, "max_bytes": s.etrans.Files().MaxBytes(),
		"departments": depts, "selectable_department_ids": selectable(all, own, depts),
		"retention_years":   set.RetentionYears,
		"retention_options": []int{etrans.RetentionDefaultYears, etrans.RetentionLongYears},
		"can": map[string]bool{
			"create": a.CanCreate, "correct": a.CanCorrect, "delete": a.CanDelete,
			"export": a.CanExport, "setting": a.CanSetting, "target_all": a.All,
		},
		// 画面にそのまま出す「この機能で扱わないこと」（優良電子帳簿・スキャナ保存・帳簿の電子化）
		"scope_notice": etrans.ScopeNotice,
	})
	return nil
}

// ---------------------------------------------------------------------------
// 構造化検索・詳細
// ---------------------------------------------------------------------------

// etransFilter は、問い合わせの文字列から検索の条件を組み立てる。
func etransFilter(r *http.Request) etrans.SearchFilter {
	q := r.URL.Query()
	f := etrans.SearchFilter{
		DateFrom: q.Get("date_from"), DateTo: q.Get("date_to"),
		Counterparty: q.Get("counterparty"), CustomerID: int64(queryInt(r, "customer_id", 0)),
		DocType: etrans.DocType(q.Get("doc_type")), Direction: etrans.Direction(q.Get("direction")),
		DocNo: q.Get("doc_no"), Title: q.Get("title"),
		LinkType: etrans.LinkType(q.Get("link_type")), LinkID: int64(queryInt(r, "link_id", 0)),
		IncludeDeleted: q.Get("include_deleted") == "1",
		Page:           queryInt(r, "page", 1), PerPage: queryInt(r, "per_page", 50),
		Sort: q.Get("sort"), Desc: q.Get("desc") == "1",
	}
	if v := strings.TrimSpace(q.Get("amount_from")); v != "" {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil {
			f.AmountFrom = &n
		}
	}
	if v := strings.TrimSpace(q.Get("amount_to")); v != "" {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil {
			f.AmountTo = &n
		}
	}
	return f
}

func (s *Server) handleListEtrans(w http.ResponseWriter, r *http.Request) error {
	a, err := s.etransAccess(r)
	if err != nil {
		return err
	}
	f := etransFilter(r)
	list, total, err := s.etrans.List(r.Context(), a, f)
	if err != nil {
		return err
	}
	f.Normalize()
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"items": list, "total": total, "page": f.Page, "per_page": f.PerPage})
	return nil
}

func (s *Server) handleGetEtrans(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	a, err := s.etransAccess(r)
	if err != nil {
		return err
	}
	rec, err := s.etrans.Get(r.Context(), a, id)
	if err != nil {
		return err
	}
	if err := s.fillEtransLinks(r, rec); err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, rec)
	return nil
}

// fillEtransLinks は、関連づけた帳票について、その人が見られるか（販売の範囲）と画面の場所を埋める。
// 見られない帳票は、番号だけ出してリンクを出さない（中身は漏らさない）。
func (s *Server) fillEtransLinks(r *http.Request, rec *etrans.Record) error {
	ctx := r.Context()
	for i, l := range rec.Links {
		kind, perm, path := etransLinkTarget(l.DocType)
		if kind == "" {
			continue
		}
		id := l.DocID
		if l.DocType == etrans.LinkCreditNote {
			// 返還請求書は、元の請求書と同じ範囲で見る
			v, err := s.lookupID(ctx, `SELECT invoice_id FROM credit_note WHERE id = ?`, l.DocID)
			if err != nil || v == 0 {
				continue
			}
			id = v
		}
		a, err := s.salesAccess(ctx, perm)
		if err != nil {
			return err
		}
		ok, err := salesscope.CanSee(ctx, s.db.Read(), kind, id, a)
		if err != nil {
			return err
		}
		rec.Links[i].Visible = ok
		if ok {
			rec.Links[i].Path = fmt.Sprintf(path, l.DocID)
		}
	}
	return nil
}

// etransLinkTarget は、関連の種類から、販売の範囲の種類・見る権限・画面の場所を返す。
func etransLinkTarget(t etrans.LinkType) (salesscope.Kind, string, string) {
	switch t {
	case etrans.LinkCustomer:
		return salesscope.Customer, rbac.PermCustomerRead, "/customers/%d"
	case etrans.LinkQuote:
		return salesscope.Quote, rbac.PermQuoteRead, "/quotes/%d"
	case etrans.LinkOrder:
		return salesscope.Order, rbac.PermOrderRead, "/orders/%d"
	case etrans.LinkDelivery:
		return salesscope.Delivery, rbac.PermDeliveryRead, "/deliveries/%d"
	case etrans.LinkInvoice:
		return salesscope.Invoice, rbac.PermInvoiceRead, "/invoices/%d"
	case etrans.LinkCreditNote:
		return salesscope.Invoice, rbac.PermInvoiceRead, "/credit-notes/%d"
	case etrans.LinkPayment:
		return salesscope.Payment, rbac.PermPaymentRead, "/payments"
	}
	return "", "", ""
}

// ---------------------------------------------------------------------------
// 登録・訂正・差し替え・関連づけ・削除
// ---------------------------------------------------------------------------

type etransCreateReq struct {
	etrans.Meta
	Links []etrans.LinkInput `json:"links"`
}

func (s *Server) handleCreateEtrans(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	a, err := s.etransAccess(r)
	if err != nil {
		return err
	}
	if !a.CanCreate {
		return httpx.Forbidden("")
	}
	var req etransCreateReq
	stored, err := s.readEtransUpload(w, r, &req)
	if err != nil {
		return err
	}
	discard := func(e error) error {
		if stored.StoredName != "" {
			s.etrans.Files().Discard(stored)
		}
		return e
	}
	if stored.StoredName == "" {
		return httpx.UnprocessableEntity("元ファイルを選んでください。").WithField("file", "ファイルを選んでください。")
	}
	for i := range req.Links {
		if err := s.checkEtransLink(r, &req.Links[i]); err != nil {
			return discard(err)
		}
	}
	id, err := s.etrans.Create(ctx, a, bizActor(r), etrans.CreateInput{Meta: req.Meta, Links: req.Links}, stored)
	if err != nil {
		if e := fileStorageError(r, err); e != nil {
			return discard(e)
		}
		return discard(err)
	}
	httpx.WriteJSON(w, http.StatusCreated, createdBody(ctx, map[string]any{"id": id}))
	return nil
}

// checkEtransLink は、結び付ける帳票が、その人の販売の見える範囲にあるかを確かめる（範囲の外は 404）。
func (s *Server) checkEtransLink(r *http.Request, l *etrans.LinkInput) error {
	kind, perm, _ := etransLinkTarget(l.DocType)
	if kind == "" {
		return httpx.UnprocessableEntity("関連づける帳票を選び直してください。").WithField("links", "帳票の種類が正しくありません。")
	}
	// 番号だけを入れたときは、番号から帳票を引く（画面では番号を入れてもらう）
	if l.DocID <= 0 {
		if err := s.resolveEtransLink(r, l); err != nil {
			return err
		}
	}
	if l.DocID <= 0 {
		return httpx.UnprocessableEntity("関連づける帳票を選び直してください。").WithField("links", "帳票を選んでください。")
	}
	id := l.DocID
	if l.DocType == etrans.LinkCreditNote {
		v, err := s.lookupID(r.Context(), `SELECT invoice_id FROM credit_note WHERE id = ?`, l.DocID)
		if err != nil {
			return err
		}
		if v == 0 {
			return httpx.NotFound(etrans.LinkLabel(l.DocType))
		}
		id = v
	}
	return s.requireSalesRecord(r.Context(), kind, id, perm)
}

// etransLinkLookup は、関連の種類ごとの「番号から帳票を引く」問い合わせ（番号は完全一致。表と列はリテラル）。
var etransLinkLookup = map[etrans.LinkType]string{
	etrans.LinkCustomer:   `SELECT id FROM customer WHERE code = ? AND deleted_at IS NULL ORDER BY id LIMIT 1`,
	etrans.LinkQuote:      `SELECT id FROM quote WHERE quote_no = ? AND deleted_at IS NULL ORDER BY id LIMIT 1`,
	etrans.LinkOrder:      `SELECT id FROM sales_order WHERE order_no = ? AND deleted_at IS NULL ORDER BY id LIMIT 1`,
	etrans.LinkDelivery:   `SELECT id FROM delivery WHERE delivery_no = ? AND deleted_at IS NULL ORDER BY id LIMIT 1`,
	etrans.LinkInvoice:    `SELECT id FROM invoice WHERE invoice_no = ? AND deleted_at IS NULL ORDER BY id LIMIT 1`,
	etrans.LinkCreditNote: `SELECT id FROM credit_note WHERE credit_no = ? AND deleted_at IS NULL ORDER BY id LIMIT 1`,
}

// resolveEtransLink は、入れてもらった番号から帳票の ID を引く（見られるかどうかは、このあと販売の範囲で確かめる）。
// 番号の無い種類（入金）は、番号からは引けない。
func (s *Server) resolveEtransLink(r *http.Request, l *etrans.LinkInput) error {
	no := strings.TrimSpace(l.DocNo)
	query, ok := etransLinkLookup[l.DocType]
	if no == "" || !ok {
		return httpx.UnprocessableEntity(
			fmt.Sprintf("%sは、番号からは選べません。", etrans.LinkLabel(l.DocType))).
			WithField("doc_no", "番号を入れてください（入金は、この画面からは結び付けられません）。")
	}
	var id int64
	err := s.db.Read().QueryRowContext(r.Context(), query, no).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		// 見つからない番号と、見られない範囲の番号は、同じ答えにする（有るかどうかを漏らさない）
		return httpx.NotFound(etrans.LinkLabel(l.DocType))
	}
	if err != nil {
		return err
	}
	l.DocID, l.DocNo = id, no
	return nil
}

type etransCorrectReq struct {
	etrans.Meta
	Reason string `json:"reason"`
}

func (s *Server) handleCorrectEtrans(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	var req etransCorrectReq
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	a, err := s.etransAccess(r)
	if err != nil {
		return err
	}
	if err := s.etrans.Correct(r.Context(), a, bizActor(r), id, req.Meta, req.Reason); err != nil {
		return err
	}
	rec, err := s.etrans.Get(r.Context(), a, id)
	if err != nil {
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "visible": false})
		return nil
	}
	if err := s.fillEtransLinks(r, rec); err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, rec)
	return nil
}

type etransReplaceReq struct {
	Reason string `json:"reason"`
}

// handleReplaceEtransFile は、元ファイルを新しい版に差し替える（理由が要る。前の版は残る）。
func (s *Server) handleReplaceEtransFile(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	a, err := s.etransAccess(r)
	if err != nil {
		return err
	}
	// 見られない記録には、ファイルを受け取る前に断る（中身を置かない）
	if _, err := s.etrans.Get(r.Context(), a, id); err != nil {
		return err
	}
	var req etransReplaceReq
	stored, err := s.readEtransUpload(w, r, &req)
	if err != nil {
		return err
	}
	discard := func(e error) error {
		if stored.StoredName != "" {
			s.etrans.Files().Discard(stored)
		}
		return e
	}
	if stored.StoredName == "" {
		return httpx.UnprocessableEntity("差し替えるファイルを選んでください。").WithField("file", "ファイルを選んでください。")
	}
	no, err := s.etrans.ReplaceFile(r.Context(), a, bizActor(r), id, req.Reason, stored)
	if err != nil {
		if e := fileStorageError(r, err); e != nil {
			return discard(e)
		}
		return discard(err)
	}
	httpx.WriteJSON(w, http.StatusCreated, map[string]any{"id": id, "version_no": no})
	return nil
}

func (s *Server) handleAddEtransLink(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	var req etrans.LinkInput
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	a, err := s.etransAccess(r)
	if err != nil {
		return err
	}
	if err := s.checkEtransLink(r, &req); err != nil {
		return err
	}
	if err := s.etrans.AddLink(r.Context(), a, bizActor(r), id, req); err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
	return nil
}

func (s *Server) handleRemoveEtransLink(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	linkID, err := pathID(r, "lid")
	if err != nil {
		return err
	}
	a, err := s.etransAccess(r)
	if err != nil {
		return err
	}
	if err := s.etrans.RemoveLink(r.Context(), a, bizActor(r), id, linkID); err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
	return nil
}

// handleDeleteEtrans は、記録をごみ箱へ入れる（理由が要る。ふつうの削除の口と同じく、二度目は 409）。
func (s *Server) handleDeleteEtrans(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	// ほかの種類の削除と同じく、本文が無くても読み取れるようにする（すでにごみ箱にある記録には 409 を返したい。
	// httpx.DecodeJSON は本文が空だと 400 になるため、ごみ箱共通の readTrashReason を使う）
	reason, err := readTrashReason(r)
	if err != nil {
		return err
	}
	a, err := s.etransAccess(r)
	if err != nil {
		return err
	}
	if it, err := trash.OpenFor(ctx, s.db.Read(), trash.KindElectronicTransaction, id); err != nil {
		return err
	} else if it != nil {
		return alreadyTrashed()
	}
	if err := s.etrans.Delete(ctx, a, bizActor(r), id, reason); err != nil {
		return err
	}
	out := map[string]any{"ok": true, "message": "電子取引データをごみ箱へ入れました。"}
	if it, err := trash.OpenFor(ctx, s.db.Read(), trash.KindElectronicTransaction, id); err == nil && it != nil {
		days, _ := trash.RetentionDays(ctx, s.db.Read())
		out["trash"] = map[string]any{"id": it.ID, "restore_until": it.RestoreUntil, "retention_days": days,
			"note": fmt.Sprintf("ごみ箱に入れました。%d 日のあいだ戻せます（保存期間が過ぎるまでは、完全には削除できません）。", days)}
	}
	httpx.WriteJSON(w, http.StatusOK, out)
	return nil
}

// ---------------------------------------------------------------------------
// 元ファイルの表示・取り出し
// ---------------------------------------------------------------------------

// handleEtransFile は、元ファイルを渡す（?version= でその版。既定はいまの版。?inline=1 で画面の中に出す）。
func (s *Server) handleEtransFile(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	a, err := s.etransAccess(r)
	if err != nil {
		return err
	}
	rec, err := s.etrans.Get(ctx, a, id)
	if err != nil {
		return err
	}
	want := queryInt(r, "version", rec.CurrentVer)
	var v *etrans.FileVersion
	for i := range rec.Files {
		if rec.Files[i].VersionNo == want {
			v = &rec.Files[i]
		}
	}
	if v == nil {
		return httpx.NotFound("元ファイル")
	}
	inline := r.URL.Query().Get("inline") == "1" && canInline(v.ContentType)
	disp := "attachment"
	if inline {
		disp = "inline"
	}
	opts := filestore.ServeOptions{
		ContentType: v.ContentType,
		Disposition: mime.FormatMediaType(disp, map[string]string{"filename": fallbackName(v.OriginalName)}) +
			"; filename*=UTF-8''" + url.PathEscape(v.OriginalName),
		Size: v.SizeBytes,
	}
	if inline {
		// 画面の中に出すときは、そのファイルから何も読み込ませない
		opts.CSP = "default-src 'none'; object-src 'none'; img-src 'self' data:; style-src 'unsafe-inline'; sandbox"
	}
	audit.Record(ctx, s.db.Write(), bizActor(r).Entry(audit.ActionEtransView, etrans.TrashKind, id,
		fmt.Sprintf("電子取引データ（%s・%s）の元ファイル（第 %d 版）を取り出しました", rec.Counterparty, rec.TransactedOn, v.VersionNo),
		map[string]any{"version": v.VersionNo, "sha256": v.SHA256, "inline": inline}))
	if err := s.etrans.Files().Serve(w, r, v.StoredName(), opts); err != nil {
		return fileStorageReadError(err)
	}
	return nil
}

// canInline は、画面の中に出してよい形式か（PDF と画像だけ）。
func canInline(contentType string) bool {
	switch {
	case contentType == "application/pdf":
		return true
	case strings.HasPrefix(contentType, "image/"):
		return true
	}
	return false
}

// fallbackName は、古いブラウザ向けの ASCII のファイル名。
func fallbackName(name string) string {
	var b strings.Builder
	for _, r := range name {
		if r < 0x20 || r > 0x7e || r == '"' || r == '\\' {
			b.WriteByte('_')
			continue
		}
		b.WriteRune(r)
	}
	out := strings.TrimSpace(b.String())
	if out == "" || strings.Trim(out, "_.") == "" {
		return "file"
	}
	return out
}

// ---------------------------------------------------------------------------
// 税務調査用の一括出力
// ---------------------------------------------------------------------------

func (s *Server) handleExportEtrans(w http.ResponseWriter, r *http.Request) error {
	a, err := s.etransAccess(r)
	if err != nil {
		return err
	}
	if !a.CanExport {
		return httpx.Forbidden("")
	}
	f := etransFilter(r)
	f.IncludeDeleted = r.URL.Query().Get("include_deleted") == "1"
	o := etrans.ExportOptions{
		Filter:      f,
		AllVersions: r.URL.Query().Get("all_versions") == "1",
		WithFiles:   r.URL.Query().Get("files") != "0",
	}
	// 大きい出力は時間がかかる（書き出しながら送るため、見出しを書く前に確かめる）
	name := etrans.ExportFileName(f)
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("Content-Disposition",
		`attachment; filename="etrans-export.zip"; filename*=UTF-8''`+url.PathEscape(name))
	buf := &countingWriter{w: w}
	if _, err := s.etrans.Export(r.Context(), a, bizActor(r), o, buf); err != nil {
		if buf.n > 0 {
			// すでに送り始めていれば、途中で止める（壊れた ZIP と分かるように）
			return nil
		}
		w.Header().Del("Content-Disposition")
		w.Header().Del("Content-Type")
		return err
	}
	return nil
}

// countingWriter は、送り始めたかどうかを数える。
type countingWriter struct {
	w io.Writer
	n int64
}

func (c *countingWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += int64(n)
	return n, err
}

// ---------------------------------------------------------------------------
// 会社の設定（保存期間）
// ---------------------------------------------------------------------------

func (s *Server) handleEtransSettings(w http.ResponseWriter, r *http.Request) error {
	set, err := s.etrans.Settings(r.Context())
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"retention_years": set.RetentionYears, "updated_at": set.UpdatedAt,
		"options": []int{etrans.RetentionDefaultYears, etrans.RetentionLongYears},
		"note":    etrans.RetentionNotice,
	})
	return nil
}

func (s *Server) handleSaveEtransSettings(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		RetentionYears int `json:"retention_years"`
	}
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	if err := s.etrans.SaveSettings(r.Context(), bizActor(r), req.RetentionYears); err != nil {
		return err
	}
	return s.handleEtransSettings(w, r)
}

// ---------------------------------------------------------------------------
// 備え付ける書類（システム概要書・操作説明書・事務処理規程のひな型）
// ---------------------------------------------------------------------------

func (s *Server) handleEtransDocuments(w http.ResponseWriter, r *http.Request) error {
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": etrans.Documents()})
	return nil
}

// handleEtransDocument は、備え付ける書類 1 つを、画面用の本文か、ダウンロードできる文字のファイルで返す。
func (s *Server) handleEtransDocument(w http.ResponseWriter, r *http.Request) error {
	key := r.PathValue("key")
	doc, ok := etrans.Document(key)
	if !ok {
		return httpx.NotFound("書類")
	}
	company, err := s.lookupText(r.Context(), `SELECT name FROM company WHERE id = ?`, 1)
	if err != nil {
		company = ""
	}
	body := doc.Render(company)
	if r.URL.Query().Get("download") == "1" {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", "private, no-store")
		w.Header().Set("Content-Disposition",
			`attachment; filename="`+doc.Key+`.txt"; filename*=UTF-8''`+url.PathEscape(doc.Title+".txt"))
		_, _ = io.WriteString(w, body)
		return nil
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"key": doc.Key, "title": doc.Title, "summary": doc.Summary, "body": body})
	return nil
}
