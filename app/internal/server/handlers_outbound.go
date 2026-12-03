package server

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"gyomu/app/internal/httpx"
	"gyomu/app/internal/modules"
	"gyomu/app/internal/outbound"
	"gyomu/app/internal/rbac"
	"gyomu/app/internal/sales"
	"gyomu/app/internal/salesscope"
)

// 帳票の社外送信と社外通知の API（利用者の依頼 §16・§17）。
//
//   - 送れるのは、その帳票を見られる範囲の人だけ（範囲の外は「見つかりません」。R-25）
//   - 送るのは、発行した時点で固定した写しから作った PDF だけ。送った版（写しの SHA-256）を記録に残す
//   - 1 通の宛先は 1 件。送信の前にプレビューを出し、そのプレビューと同じ帳票・宛先でしか送れない
//   - 社外通知は既定で無効。有効にできるのは、社外通知の権限を持つ会社管理者だけ

// outboundDocSpec は、送れる帳票の種類ごとの決まり（見る権限・見える範囲・表と列）。
type outboundDocSpec struct {
	label   string
	kind    salesscope.Kind
	read    string
	module  string
	table   string
	noCol   string
	dateCol string
	// parentInvoice は、見える範囲を元の請求書で決める帳票（返還請求書）
	parentInvoice bool
}

func outboundDocSpecs() map[string]outboundDocSpec {
	return map[string]outboundDocSpec{
		sales.DocQuote: {label: "見積書", kind: salesscope.Quote, read: rbac.PermQuoteRead, module: modules.Quote,
			table: "quote", noCol: "quote_no", dateCol: "quoted_on"},
		sales.DocDelivery: {label: "納品書", kind: salesscope.Delivery, read: rbac.PermDeliveryRead, module: modules.Delivery,
			table: "delivery", noCol: "delivery_no", dateCol: "delivered_on"},
		sales.DocInvoice: {label: "請求書", kind: salesscope.Invoice, read: rbac.PermInvoiceRead, module: modules.Invoice,
			table: "invoice", noCol: "invoice_no", dateCol: "invoiced_on"},
		sales.DocCreditNote: {label: "返還請求書", kind: salesscope.Invoice, read: rbac.PermInvoiceRead, module: modules.Invoice,
			table: "credit_note", noCol: "credit_no", dateCol: "credited_on", parentInvoice: true},
	}
}

// requireOutboundDoc は、その帳票を見られるかを確かめる（範囲の外は 404）。
func (s *Server) requireOutboundDoc(ctx context.Context, docType string, docID int64) error {
	spec, ok := outboundDocSpecs()[docType]
	if !ok {
		return httpx.BadRequest("送れる帳票は、見積書・納品書・請求書・返還請求書です。", "一覧から選び直してください。")
	}
	on, err := modules.IsEnabled(ctx, s.db.Read(), spec.module)
	if err != nil {
		return err
	}
	if !on {
		return httpx.NotFound(spec.label)
	}
	id := docID
	if spec.parentInvoice {
		v, err := s.lookupID(ctx, `SELECT invoice_id FROM credit_note WHERE id = ?`, docID)
		if err != nil || v == 0 {
			return httpx.NotFound(spec.label)
		}
		id = v
	}
	return s.requireSalesRecord(ctx, spec.kind, id, spec.read)
}

// outboundCan は、この人ができることを返す。
func (s *Server) outboundCan(r *http.Request) map[string]bool {
	p := principalFrom(r.Context())
	has := func(perm string) bool { return p != nil && p.Has(perm) }
	return map[string]bool{
		"send":    has(rbac.PermOutboundSend),
		"history": has(rbac.PermOutboundHistory),
		"manage":  has(rbac.PermOutboundManage),
		"notice":  has(rbac.PermOutboundNotice),
	}
}

// handleOutboundMeta は、画面に要るもの（設定の要点・種類・できること）を返す。
func (s *Server) handleOutboundMeta(w http.ResponseWriter, r *http.Request) error {
	st, err := s.outbound.Settings(r.Context())
	if err != nil {
		return err
	}
	ns, err := s.outbound.NoticeSettings(r.Context())
	if err != nil {
		return err
	}
	types := []map[string]string{}
	for _, code := range []string{sales.DocQuote, sales.DocDelivery, sales.DocInvoice, sales.DocCreditNote} {
		spec := outboundDocSpecs()[code]
		on, err := modules.IsEnabled(r.Context(), s.db.Read(), spec.module)
		if err != nil {
			return err
		}
		if on {
			types = append(types, map[string]string{"code": code, "label": spec.label})
		}
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"settings": outboundSettingsView(st), "notice": ns, "doc_types": types,
		"notice_categories": outbound.NoticeCategories(), "suppress_reasons": outbound.SuppressReasons(),
		"can":                  s.outboundCan(r),
		"max_attachment_bytes": int64(outbound.MaxAttachmentBytes),
		// 画面にそのまま出す運用の注意
		"operations_note": outboundOperationsNote,
	})
	return nil
}

// outboundOperationsNote は、社外送信を始める前に決めることの要点（画面に出す）。
const outboundOperationsNote = "社外へメールを送るには、送信元のドメインの設定（SPF・DKIM・DMARC）を整えてください。" +
	"整えないと、届かない・迷惑メールに入ることがあります。宛先不明で戻ってきた宛先・迷惑メールとして申告された宛先は" +
	"「送らない宛先」に入れ、困ったときは「送信の停止」でいったん全部止められます。"

// outboundSettingsView は、画面へ返す設定（合言葉そのものは返さない）。
func outboundSettingsView(st outbound.Settings) map[string]any {
	return map[string]any{
		"mode": st.Mode, "host": st.Host, "port": st.Port, "security": st.Security, "username": st.Username,
		"has_password": st.HasPassword, "from_address": st.FromAddress, "from_name": st.FromName,
		"reply_to": st.ReplyTo, "stopped": st.Stopped, "stopped_reason": st.StoppedReason,
		"per_user_hourly": st.PerUserHourly, "per_company_hourly": st.PerCompanyHour,
		"per_customer_daily": st.PerCustomerDay, "verified": st.Verified,
		"last_checked_at": st.LastCheckedAt, "last_error": st.LastError,
		"sender_domain": st.SenderDomain(), "can_send": st.CanSend(), "updated_at": st.UpdatedAt,
	}
}

// handleOutboundSettings は、社外送信の設定を返す。
func (s *Server) handleOutboundSettings(w http.ResponseWriter, r *http.Request) error {
	st, err := s.outbound.Settings(r.Context())
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, outboundSettingsView(st))
	return nil
}

// handleSaveOutboundSettings は、社外送信の設定を保存する。
func (s *Server) handleSaveOutboundSettings(w http.ResponseWriter, r *http.Request) error {
	var in outbound.SettingsInput
	if err := httpx.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	st, err := s.outbound.SaveSettings(r.Context(), in, bizActor(r))
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, outboundSettingsView(st))
	return nil
}

// handleOutboundCheck は、設定した送り方で自社の差出人あてに 1 通送ってみる（取引先へは送らない）。
func (s *Server) handleOutboundCheck(w http.ResponseWriter, r *http.Request) error {
	item, err := s.outbound.CheckSettings(r.Context(), s.cfg.Brand.DisplayName, bizActor(r))
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, item)
	return nil
}

// ---------------------------------------------------------------------------
// 送れる帳票の一覧・プレビュー・送信
// ---------------------------------------------------------------------------

// handleOutboundDocuments は、社外へ送れる（発行した時点の内容を固定した）帳票を返す。
func (s *Server) handleOutboundDocuments(w http.ResponseWriter, r *http.Request) error {
	docType := r.URL.Query().Get("doc_type")
	if docType == "" {
		docType = sales.DocInvoice
	}
	spec, ok := outboundDocSpecs()[docType]
	if !ok {
		return httpx.BadRequest("帳票の種類が正しくありません。", "一覧から選び直してください。")
	}
	on, err := modules.IsEnabled(r.Context(), s.db.Read(), spec.module)
	if err != nil {
		return err
	}
	if !on {
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": []any{}, "doc_type": docType})
		return nil
	}
	a, err := s.salesAccess(r.Context(), spec.read)
	if err != nil {
		return err
	}
	alias := "d"
	join := ""
	if spec.parentInvoice {
		alias, join = "i", " JOIN invoice i ON i.id = d.invoice_id"
	}
	clause, args := a.Clause(spec.kind, alias)
	query := `
        SELECT d.id, d.` + spec.noCol + `, d.` + spec.dateCol + `, d.customer_id, COALESCE(c.name, ''),
               d.total, COALESCE(c.email, ''),
               (SELECT COUNT(*) FROM outbound_message m
                 WHERE m.doc_type = ? AND m.doc_id = d.id AND m.status = 'sent'),
               COALESCE((SELECT MAX(m.sent_at) FROM outbound_message m
                 WHERE m.doc_type = ? AND m.doc_id = d.id AND m.status = 'sent'), '')
        FROM sales_document_snapshot s
        JOIN ` + spec.table + ` d ON d.id = s.doc_id` + join + `
        LEFT JOIN customer c ON c.id = d.customer_id
        WHERE s.doc_type = ? AND ` + clause
	if spec.table != "quote" {
		query += ` AND d.status <> 'cancelled'`
	}
	// お試し用データの取り除きで論理削除した伝票は出さない（ふだんの画面には、伝票を消す道は無い）
	query += ` AND d.deleted_at IS NULL`
	query += ` ORDER BY d.id DESC LIMIT ? OFFSET ?`
	page := readPage(r)
	rows, err := s.db.Read().QueryContext(r.Context(),
		query, append([]any{docType, docType, docType}, append(args, page.perPage, (page.page-1)*page.perPage)...)...)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	items := []map[string]any{}
	for rows.Next() {
		var (
			id, customerID, total           int64
			no, date, name, email, lastSent string
			sentCount                       int
		)
		if err := rows.Scan(&id, &no, &date, &customerID, &name, &total, &email, &sentCount, &lastSent); err != nil {
			return err
		}
		items = append(items, map[string]any{
			"doc_type": docType, "doc_id": id, "doc_no": no, "date": date, "label": spec.label,
			"customer_id": customerID, "customer_name": name, "customer_email": strings.ToLower(email),
			"total": total, "sent_count": sentCount, "last_sent_at": lastSent,
		})
	}
	if err := rows.Err(); err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": items, "doc_type": docType,
		"page": page.page, "per_page": page.perPage})
	return nil
}

// handleOutboundPreview は、送る前の確かめ（宛先・件名・本文・添付する版）を返す。
func (s *Server) handleOutboundPreview(w http.ResponseWriter, r *http.Request) error {
	var in outbound.PreviewInput
	if err := httpx.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	if err := s.requireOutboundDoc(r.Context(), in.DocType, in.DocID); err != nil {
		return err
	}
	p, err := s.outbound.Preview(r.Context(), in, bizActor(r))
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, p)
	return nil
}

type outboundSendReq struct {
	outbound.SendInput
	RequestKey string `json:"request_key"`
}

// handleOutboundSend は、確定した帳票を 1 件の宛先へ送る。
func (s *Server) handleOutboundSend(w http.ResponseWriter, r *http.Request) error {
	var req outboundSendReq
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	if err := s.requireOutboundDoc(r.Context(), req.DocType, req.DocID); err != nil {
		return err
	}
	var item *outbound.HistoryItem
	if _, err := s.actionOnce(r, req.RequestKey, "outbound_send", req.DocID, func() error {
		v, err := s.outbound.Send(r.Context(), req.SendInput, bizActor(r))
		item = v
		return err
	}); err != nil {
		return err
	}
	if item == nil {
		// 押し直し（同じ送信の識別子）のときは、その帳票の最後の記録を返す
		list, err := s.outbound.History(r.Context(), outbound.HistoryFilter{
			DocType: req.DocType, DocID: req.DocID, Limit: 1})
		if err != nil {
			return err
		}
		if len(list) > 0 {
			item = &list[0]
		}
	}
	httpx.WriteJSON(w, http.StatusOK, item)
	return nil
}

type outboundResendReq struct {
	To             string `json:"to"`
	ConfirmAddress string `json:"confirm_address"`
	Reason         string `json:"reason"`
	RequestKey     string `json:"request_key"`
}

// handleOutboundResend は、前に送った帳票をもう一度送る（宛先を変えられる。履歴に残る）。
func (s *Server) handleOutboundResend(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	var req outboundResendReq
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	prev, err := s.outbound.Message(r.Context(), id)
	if err != nil {
		return err
	}
	if err := s.requireOutboundDoc(r.Context(), prev.DocType, prev.DocID); err != nil {
		return err
	}
	var item *outbound.HistoryItem
	if _, err := s.actionOnce(r, req.RequestKey, "outbound_resend", id, func() error {
		v, err := s.outbound.Resend(r.Context(), id, req.To, req.Reason, req.ConfirmAddress, bizActor(r))
		item = v
		return err
	}); err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, item)
	return nil
}

// handleOutboundHistory は、送信履歴を返す（見られる帳票の分だけ）。
func (s *Server) handleOutboundHistory(w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	page := readPage(r)
	list, err := s.outbound.History(r.Context(), outbound.HistoryFilter{
		Purpose: q.Get("purpose"), DocType: q.Get("doc_type"), DocID: int64(queryInt(r, "doc_id", 0)),
		Customer: int64(queryInt(r, "customer_id", 0)), Status: q.Get("status"), Address: q.Get("address"),
		Limit: page.perPage, Offset: (page.page - 1) * page.perPage,
	})
	if err != nil {
		return err
	}
	visible, err := s.filterOutboundHistory(r, list)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"items": visible, "page": page.page, "per_page": page.perPage, "has_more": len(list) == page.perPage})
	return nil
}

// filterOutboundHistory は、見られない帳票の記録を外す（範囲の外の取引先・帳票を見せない）。
func (s *Server) filterOutboundHistory(r *http.Request, list []outbound.HistoryItem) ([]outbound.HistoryItem, error) {
	ctx := r.Context()
	cache := map[string]bool{}
	out := []outbound.HistoryItem{}
	for _, h := range list {
		if h.DocType == "" || h.DocID == 0 {
			// 帳票に結び付かない記録（社外通知・試験送信）は、設定を見られる人にだけ出す
			if p := principalFrom(ctx); p != nil && (p.Has(rbac.PermOutboundManage) || p.Has(rbac.PermOutboundNotice)) {
				out = append(out, h)
			}
			continue
		}
		key := fmt.Sprintf("%s:%d", h.DocType, h.DocID)
		ok, seen := cache[key]
		if !seen {
			ok = s.requireOutboundDoc(ctx, h.DocType, h.DocID) == nil
			cache[key] = ok
		}
		if ok {
			out = append(out, h)
		}
	}
	return out, nil
}

// handleOutboundAddressChanges は、宛先変更履歴を返す。
func (s *Server) handleOutboundAddressChanges(w http.ResponseWriter, r *http.Request) error {
	list, err := s.outbound.AddressChanges(r.Context(), int64(queryInt(r, "customer_id", 0)), queryInt(r, "limit", 50))
	if err != nil {
		return err
	}
	out := []outbound.AddressChange{}
	for _, c := range list {
		if c.DocType != "" && c.DocID != 0 && s.requireOutboundDoc(r.Context(), c.DocType, c.DocID) != nil {
			continue
		}
		out = append(out, c)
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": out})
	return nil
}

// ---------------------------------------------------------------------------
// 送らない宛先
// ---------------------------------------------------------------------------

func (s *Server) handleOutboundSuppressions(w http.ResponseWriter, r *http.Request) error {
	list, err := s.outbound.ListSuppressions(r.Context(), r.URL.Query().Get("include_released") == "1")
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": list, "reasons": outbound.SuppressReasons()})
	return nil
}

func (s *Server) handleOutboundSuppress(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		Address string `json:"address"`
		Reason  string `json:"reason"`
		Note    string `json:"note"`
	}
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	if err := s.outbound.Suppress(r.Context(), req.Address, req.Reason, req.Note, bizActor(r)); err != nil {
		return err
	}
	return s.handleOutboundSuppressions(w, r)
}

func (s *Server) handleOutboundSuppressRelease(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	if err := s.outbound.ReleaseSuppression(r.Context(), id, bizActor(r)); err != nil {
		return err
	}
	return s.handleOutboundSuppressions(w, r)
}

// ---------------------------------------------------------------------------
// 社外通知（既定で無効）
// ---------------------------------------------------------------------------

// handleOutboundNotices は、社外通知の設定・宛先・候補・記録を返す。
func (s *Server) handleOutboundNotices(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	ns, err := s.outbound.NoticeSettings(ctx)
	if err != nil {
		return err
	}
	recipients, err := s.outbound.NoticeRecipients(ctx)
	if err != nil {
		return err
	}
	candidates, err := s.outbound.NoticeCandidates(ctx)
	if err != nil {
		return err
	}
	logs, err := s.outbound.NoticeLogs(ctx, 50)
	if err != nil {
		return err
	}
	st, err := s.outbound.Settings(ctx)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"settings": ns, "recipients": recipients, "candidates": candidates, "logs": logs,
		"categories": outbound.NoticeCategories(), "can_send": st.CanSend(), "transport": outboundSettingsView(st),
	})
	return nil
}

func (s *Server) handleSaveOutboundNotices(w http.ResponseWriter, r *http.Request) error {
	var in outbound.NoticeInput
	if err := httpx.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	if _, err := s.outbound.SaveNoticeSettings(r.Context(), in, bizActor(r)); err != nil {
		return err
	}
	return s.handleOutboundNotices(w, r)
}

// handleStopOutboundNotices は、社外通知をすぐに止める（1 つの止め方）。
func (s *Server) handleStopOutboundNotices(w http.ResponseWriter, r *http.Request) error {
	if _, err := s.outbound.StopNotices(r.Context(), bizActor(r)); err != nil {
		return err
	}
	return s.handleOutboundNotices(w, r)
}

func (s *Server) handleAddOutboundNoticeRecipient(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		UserID int64 `json:"user_id"`
	}
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	if _, err := s.outbound.AddNoticeRecipient(r.Context(), req.UserID, bizActor(r)); err != nil {
		return err
	}
	return s.handleOutboundNotices(w, r)
}

func (s *Server) handleConfirmOutboundNoticeRecipient(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	var req struct {
		ConfirmAddress string `json:"confirm_address"`
	}
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	if _, err := s.outbound.ConfirmNoticeRecipient(r.Context(), id, req.ConfirmAddress, bizActor(r)); err != nil {
		return err
	}
	return s.handleOutboundNotices(w, r)
}

func (s *Server) handleStopOutboundNoticeRecipient(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	if _, err := s.outbound.StopNoticeRecipient(r.Context(), id, bizActor(r)); err != nil {
		return err
	}
	return s.handleOutboundNotices(w, r)
}

// handleTestOutboundNotice は、宛先の確かめのための試験送信を 1 通だけ送る。
func (s *Server) handleTestOutboundNotice(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	item, err := s.outbound.TestNotice(r.Context(), id, s.cfg.Brand.DisplayName, bizActor(r))
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, item)
	return nil
}
