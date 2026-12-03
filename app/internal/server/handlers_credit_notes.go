package server

import (
	"context"
	"errors"
	"fmt"
	"gyomu/app/internal/bizlink"
	"net/http"
	"strings"

	"gyomu/app/internal/httpx"
	"gyomu/app/internal/rbac"
	"gyomu/app/internal/sales"
	"gyomu/app/internal/salesscope"
	"gyomu/app/internal/store"
)

// ---------------------------------------------------------------------------
// 返還請求書（適格返還請求書。返品・値引き・割戻し）と、請求書の訂正版（修正インボイス）
//
// 見てよい範囲は、元の請求書と同じ（internal/salesscope）。無い返還請求書と、範囲の外の返還請求書は
// 同じ「見つかりません」（404）にし、あることも知らせない。
// ---------------------------------------------------------------------------

// creditNoteRules は返還請求書の「次にできる操作」を出す条件。
var creditNoteRules = map[string]actionRule{
	"pdf":    rule("", rbac.PermInvoiceRead),
	"excel":  rule("", rbac.PermInvoiceRead),
	"cancel": rule("", rbac.PermInvoiceCancel),
}

func creditNoteNotFound() error { return httpx.NotFound("返還請求書") }

// requireCreditNote は、返還請求書を扱ってよいかを、元の請求書の範囲で確かめる。
// 無いものと範囲の外のものは、同じ答え（404）にする。
func (s *Server) requireCreditNote(ctx context.Context, id int64, ops ...string) error {
	invoiceID, err := s.sales.CreditNoteInvoiceID(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return creditNoteNotFound()
	}
	if err != nil {
		return err
	}
	if err := s.requireSalesRecord(ctx, salesscope.Invoice, invoiceID, rbac.PermInvoiceRead, ops...); err != nil {
		var apiErr *httpx.APIError
		if errors.As(err, &apiErr) && apiErr.Status == http.StatusNotFound {
			return creditNoteNotFound()
		}
		return err
	}
	return nil
}

type creditNoteLineReq struct {
	InvoiceLineID int64  `json:"invoice_line_id"`
	Quantity      string `json:"quantity"`
	Amount        string `json:"amount"`
	Note          string `json:"note"`
}

type creditNoteReq struct {
	RequestKey string              `json:"request_key"`
	Kind       string              `json:"kind"`
	CreditedOn string              `json:"credited_on"`
	Reason     string              `json:"reason"`
	Note       string              `json:"note"`
	Lines      []creditNoteLineReq `json:"lines"`
	// ClaimID は、クレームの画面から出すときの元のクレーム（連携。使わない会社では落とす）
	ClaimID *int64 `json:"claim_id"`
	// Preview が true なら、保存せずに金額（税率ごとの消費税）だけを返す
	Preview bool `json:"preview"`
}

// input は画面から届いた入力を、数量・金額をサーバーで解釈して業務の入力にする。
func (req creditNoteReq) input(invoiceID int64) (sales.CreditNoteInput, error) {
	in := sales.CreditNoteInput{
		RequestKey: req.RequestKey, InvoiceID: invoiceID, Kind: req.Kind,
		CreditedOn: req.CreditedOn, Reason: req.Reason, Note: req.Note, ClaimID: req.ClaimID,
	}
	errs := map[string]string{}
	for i, l := range req.Lines {
		key := fmt.Sprintf("lines[%d]", i)
		li := sales.CreditNoteLineInput{InvoiceLineID: l.InvoiceLineID, Note: strings.TrimSpace(l.Note)}
		if v := strings.TrimSpace(l.Quantity); v != "" {
			q, err := sales.ParseQuantity(v)
			if err != nil {
				errs[key] = fmt.Sprintf("%d 行目: 返品する数量を数字で入力してください（例: 1、2.5）。", i+1)
			}
			li.QuantityMilli = q
		}
		if v := strings.TrimSpace(l.Amount); v != "" {
			a, err := sales.ParseMoney(v)
			if err != nil {
				errs[key] = fmt.Sprintf("%d 行目: 金額（税抜）を数字で入力してください（例: 1000）。", i+1)
			}
			li.Amount = a
		}
		in.Lines = append(in.Lines, li)
	}
	if err := validation(errs); err != nil {
		return in, err
	}
	return in, nil
}

// handleCreateCreditNote は、請求書に対する返還請求書を作って発行する（preview なら保存せずに金額だけを返す）。
func (s *Server) handleCreateCreditNote(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	var req creditNoteReq
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	// 発行の権限（とその範囲）が要る。範囲の外の請求書は「見つかりません」
	if err := s.requireSalesRecord(r.Context(), salesscope.Invoice, id, rbac.PermInvoiceRead, rbac.PermInvoiceIssue); err != nil {
		return err
	}
	// 連携を使わない会社では、クレームとの結びを落とす（画面に無くても、口から入れさせない）
	if !s.integrationUse(r, bizlink.ClaimCredit) {
		req.ClaimID = nil
	}
	in, err := req.input(id)
	if err != nil {
		return err
	}
	if req.Preview {
		p, err := s.sales.PreviewCreditNote(r.Context(), in)
		if err != nil {
			return err
		}
		httpx.WriteJSON(w, http.StatusOK, p)
		return nil
	}
	actor, err := s.salesActorWith(r, rbac.PermInvoiceIssue, rbac.PermInvoiceRead)
	if err != nil {
		return err
	}
	newID, replay, err := s.sales.CreateCreditNote(r.Context(), in, actor)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusCreated, map[string]any{"id": newID, "replay": replay})
	return nil
}

// handleSubmitCreditNoteRequest は、返還請求書の発行について承認を申請する（承認が要る設定のとき）。
func (s *Server) handleSubmitCreditNoteRequest(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	var req struct {
		creditNoteReq
		Comment string `json:"comment"`
	}
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	if err := s.requireSalesRecord(r.Context(), salesscope.Invoice, id, rbac.PermInvoiceRead, rbac.PermInvoiceIssue); err != nil {
		return err
	}
	// 連携を使わない会社では、クレームとの結びを落とす
	if !s.integrationUse(r, bizlink.ClaimCredit) {
		req.ClaimID = nil
	}
	in, err := req.creditNoteReq.input(id)
	if err != nil {
		return err
	}
	actor, err := s.salesActorWith(r, rbac.PermInvoiceIssue, rbac.PermInvoiceRead)
	if err != nil {
		return err
	}
	newID, err := s.sales.SubmitCreditNoteRequest(r.Context(), in, req.Comment, actor)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusCreated, map[string]any{"id": newID})
	return nil
}

// handleGetCreditRequest は、返還請求書の申請を返す（見てよい範囲は元の請求書と同じ）。
func (s *Server) handleGetCreditRequest(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	invoiceID, err := s.sales.CreditRequestInvoiceID(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		return httpx.NotFound("返還請求書の申請")
	}
	if err != nil {
		return err
	}
	if err := s.requireSalesRecord(r.Context(), salesscope.Invoice, invoiceID, rbac.PermInvoiceRead); err != nil {
		return err
	}
	out, err := s.sales.GetCreditRequest(r.Context(), id)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, out)
	return nil
}

// ---------------------------------------------------------------------------
// 返品のあとの品物の扱い
// ---------------------------------------------------------------------------

// handleCreditStockPlan は、返品の明細ごとの「品物をどうするか」の画面の中身を返す。
func (s *Server) handleCreditStockPlan(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	if err := s.requireCreditNote(r.Context(), id); err != nil {
		return err
	}
	plan, err := s.sales.CreditStockPlanFor(r.Context(), id)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, plan)
	return nil
}

type creditStockReq struct {
	CreditNoteLineID int64  `json:"credit_note_line_id"`
	Disposition      string `json:"disposition"`
	ReasonKind       string `json:"reason_kind"`
	ItemID           int64  `json:"item_id"`
	Quantity         string `json:"quantity"`
	Location         string `json:"location"`
	LotNo            string `json:"lot_no"`
	MovedOn          string `json:"moved_on"`
	Note             string `json:"note"`
	ProcessKey       string `json:"process_key"`
}

// handleApplyCreditStock は、返品の品物の扱いを決めて記録する（良品として戻すときだけ在庫が増える）。
func (s *Server) handleApplyCreditStock(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	var req creditStockReq
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	// 在庫を動かすため、返還請求書を扱える範囲に加えて、在庫を登録する権限が要る
	if err := s.requireCreditNote(r.Context(), id); err != nil {
		return err
	}
	if err := requirePerm(r, rbac.PermStockMove); err != nil {
		return err
	}
	in := sales.CreditStockInput{
		CreditNoteID: id, CreditNoteLineID: req.CreditNoteLineID, Disposition: req.Disposition,
		ReasonKind: req.ReasonKind, ItemID: req.ItemID, Location: req.Location, LotNo: req.LotNo,
		MovedOn: req.MovedOn, Note: req.Note, ProcessKey: req.ProcessKey,
	}
	if v := strings.TrimSpace(req.Quantity); v != "" {
		q, qerr := sales.ParseQuantity(v)
		if qerr != nil {
			return validation(map[string]string{"quantity": "数量を数字で入力してください（例: 1、2.5）。"})
		}
		in.QuantityMilli = q
	}
	newID, replay, err := s.sales.ApplyCreditStock(r.Context(), in, salesActor(r))
	if err != nil {
		return err
	}
	plan, err := s.sales.CreditStockPlanFor(r.Context(), id)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusCreated, map[string]any{"id": newID, "replay": replay, "plan": plan})
	return nil
}

// handleCreditableLines は、請求書の明細ごとの「返品・値引きできる残り」を返す（返還請求書を作る画面で使う）。
func (s *Server) handleCreditableLines(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	if err := s.requireSalesRecord(r.Context(), salesscope.Invoice, id, rbac.PermInvoiceRead, rbac.PermInvoiceIssue); err != nil {
		return err
	}
	out, err := s.sales.CreditableLines(r.Context(), id)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, out)
	return nil
}

func (s *Server) creditNoteView(ctx context.Context, id int64) (*sales.CreditNote, error) {
	cn, err := s.sales.GetCreditNote(ctx, id)
	if err != nil {
		return nil, err
	}
	links, err := s.salesLinks(ctx)
	if err != nil {
		return nil, err
	}
	if err := sales.RedactFrozen(ctx, s.db.Read(), cn.Frozen, links); err != nil {
		return nil, err
	}
	cn.Actions = s.filterActions(ctx, cn.Actions, creditNoteRules)
	return cn, nil
}

func (s *Server) handleGetCreditNote(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	if err := s.requireCreditNote(r.Context(), id); err != nil {
		return err
	}
	cn, err := s.creditNoteView(r.Context(), id)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, cn)
	return nil
}

func (s *Server) handleCreditNoteDocument(format string) handlerFunc {
	return func(w http.ResponseWriter, r *http.Request) error {
		id, err := pathID(r, "id")
		if err != nil {
			return err
		}
		if err := s.requireCreditNote(r.Context(), id); err != nil {
			return err
		}
		doc, err := s.sales.CreditNoteDocument(r.Context(), id)
		if err != nil {
			return err
		}
		return s.writeDocument(w, r, doc, format, "credit_note", id)
	}
}

// handleCancelCreditNote は返還請求書を取り消す（記録と発行した時点の内容は残り、請求書の残高が戻る）。
func (s *Server) handleCancelCreditNote(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	var req reasonReq
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	if err := s.requireCreditNote(r.Context(), id, rbac.PermInvoiceCancel); err != nil {
		return err
	}
	if err := requireVersion(req.Version); err != nil {
		return err
	}
	if _, err := s.actionOnce(r, req.RequestKey, "credit_note_cancel", id, func() error {
		return s.sales.CancelCreditNote(r.Context(), id, req.Reason, req.Version, salesActor(r))
	}); err != nil {
		return err
	}
	cn, err := s.creditNoteView(r.Context(), id)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, cn)
	return nil
}

// redactInvoiceCorrections は、訂正の関係にある請求書のうち、見る人が見られないもの（範囲の外）を返さない。
func (s *Server) redactInvoiceCorrections(ctx context.Context, inv *sales.Invoice) error {
	ids := []int64{}
	if inv.Corrects != nil {
		ids = append(ids, inv.Corrects.ID)
	}
	for _, r := range inv.CorrectedBy {
		ids = append(ids, r.ID)
	}
	if len(ids) == 0 {
		return nil
	}
	access, err := s.salesAccess(ctx, rbac.PermInvoiceRead)
	if err != nil {
		return err
	}
	visible, err := salesscope.VisibleIDs(ctx, s.db.Read(), salesscope.Invoice, ids, access)
	if err != nil {
		return err
	}
	if inv.Corrects != nil && !visible[inv.Corrects.ID] {
		inv.Corrects = nil
	}
	kept := make([]sales.InvoiceRef, 0, len(inv.CorrectedBy))
	for _, r := range inv.CorrectedBy {
		if visible[r.ID] {
			kept = append(kept, r)
		}
	}
	inv.CorrectedBy = kept
	return nil
}

// ---------------------------------------------------------------------------
// 訂正版（修正インボイス）
// ---------------------------------------------------------------------------

type correctReq struct {
	RequestKey   string  `json:"request_key"`
	Reason       string  `json:"reason"`
	Version      int     `json:"version"`
	InvoicedOn   string  `json:"invoiced_on"`
	PaymentDueOn string  `json:"payment_due_on"`
	Note         *string `json:"note"`
	Discount     *string `json:"discount"`
}

// handleCorrectInvoice は、請求書の訂正版（修正インボイス）を作成中で作る。
//
// 発行済みの請求書は、この操作で取り消してから作るため、取消の権限（とその範囲）も要る。
func (s *Server) handleCorrectInvoice(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	var req correctReq
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	ctx := r.Context()
	if err := s.requireSalesRecord(ctx, salesscope.Invoice, id, rbac.PermInvoiceRead, rbac.PermInvoiceCreate); err != nil {
		return err
	}
	status, err := s.sales.InvoiceStatus(ctx, id)
	if err != nil {
		return err
	}
	if status == sales.InvoiceIssued {
		if err := requirePerm(r, rbac.PermInvoiceCancel); err != nil {
			return err
		}
		if err := s.requireSalesRecord(ctx, salesscope.Invoice, id, rbac.PermInvoiceRead, rbac.PermInvoiceCancel); err != nil {
			return err
		}
		if err := requireVersion(req.Version); err != nil {
			return err
		}
	}
	in := sales.CorrectionInput{
		RequestKey: req.RequestKey, Reason: req.Reason, Version: req.Version,
		InvoicedOn: req.InvoicedOn, PaymentDueOn: req.PaymentDueOn, Note: req.Note,
	}
	if req.Discount != nil {
		errs := map[string]string{}
		v := parseMoneyField(*req.Discount, "discount", "値引き", errs)
		if err := validation(errs); err != nil {
			return err
		}
		in.Discount = &v
	}
	actor, err := s.salesActorWith(r, rbac.PermInvoiceCreate, rbac.PermDeliveryRead)
	if err != nil {
		return err
	}
	newID, replay, err := s.sales.CorrectInvoice(ctx, id, in, actor)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusCreated, map[string]any{"id": newID, "replay": replay})
	return nil
}
