package server

import (
	"context"
	"errors"
	"net/http"

	"gyomu/app/internal/httpx"
	"gyomu/app/internal/rbac"
	"gyomu/app/internal/sales"
	"gyomu/app/internal/salesscope"
	"gyomu/app/internal/store"
)

// ---------------------------------------------------------------------------
// 領収書
//
// 見てよい範囲は、元の入金と同じ（internal/salesscope）。無い領収書と、範囲の外の領収書は
// 同じ「見つかりません」（404）にする。
// ---------------------------------------------------------------------------

// receiptRules は領収書の「次にできる操作」を出す条件。
var receiptRules = map[string]actionRule{
	"pdf":    rule("", rbac.PermPaymentRead),
	"excel":  rule("", rbac.PermPaymentRead),
	"cancel": rule("", rbac.PermPaymentDelete),
}

func receiptNotFound() error { return httpx.NotFound("領収書") }

// requireReceipt は、領収書を扱ってよいかを、元の入金の範囲で確かめる。
func (s *Server) requireReceipt(ctx context.Context, id int64, ops ...string) error {
	paymentID, err := s.sales.ReceiptPaymentID(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return receiptNotFound()
	}
	if err != nil {
		return err
	}
	if err := s.requireSalesRecord(ctx, salesscope.Payment, paymentID, rbac.PermPaymentRead, ops...); err != nil {
		var apiErr *httpx.APIError
		if errors.As(err, &apiErr) && apiErr.Status == http.StatusNotFound {
			return receiptNotFound()
		}
		return err
	}
	return nil
}

type receiptReq struct {
	RequestKey  string `json:"request_key"`
	IssuedOn    string `json:"issued_on"`
	AddressedTo string `json:"addressed_to"`
	Purpose     string `json:"purpose"`
	Note        string `json:"note"`
}

// handleIssueReceipt は、入金に対する領収書を発行する。
func (s *Server) handleIssueReceipt(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	var req receiptReq
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	// 入金を登録できる権限（とその範囲）で出せる。範囲の外の入金は「見つかりません」
	if err := s.requireSalesRecord(r.Context(), salesscope.Payment, id, rbac.PermPaymentRead, rbac.PermPaymentCreate); err != nil {
		return err
	}
	actor, err := s.salesActorWith(r, rbac.PermPaymentCreate, rbac.PermPaymentRead)
	if err != nil {
		return err
	}
	newID, replay, err := s.sales.IssueReceipt(r.Context(), sales.ReceiptInput{
		RequestKey: req.RequestKey, PaymentID: id, IssuedOn: req.IssuedOn,
		AddressedTo: req.AddressedTo, Purpose: req.Purpose, Note: req.Note,
	}, actor)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusCreated, map[string]any{"id": newID, "replay": replay})
	return nil
}

// handlePaymentReceipts は、入金に対して発行した領収書（取り消したものを含む）を返す。
func (s *Server) handlePaymentReceipts(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	if err := s.requireSalesRecord(r.Context(), salesscope.Payment, id, rbac.PermPaymentRead); err != nil {
		return err
	}
	list, err := sales.ReceiptsOfPayment(r.Context(), s.db.Read(), id)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"receipts": list, "stamp_notice": sales.ReceiptStampNotice,
		"stamp_from": sales.ReceiptStampFrom, "not_invoice_notice": sales.ReceiptNotInvoiceNotice})
	return nil
}

func (s *Server) receiptView(ctx context.Context, id int64) (*sales.Receipt, error) {
	rc, err := s.sales.GetReceipt(ctx, id)
	if err != nil {
		return nil, err
	}
	links, err := s.salesLinks(ctx)
	if err != nil {
		return nil, err
	}
	if err := sales.RedactFrozen(ctx, s.db.Read(), rc.Frozen, links); err != nil {
		return nil, err
	}
	rc.Actions = s.filterActions(ctx, rc.Actions, receiptRules)
	return rc, nil
}

func (s *Server) handleGetReceipt(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	if err := s.requireReceipt(r.Context(), id); err != nil {
		return err
	}
	rc, err := s.receiptView(r.Context(), id)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, rc)
	return nil
}

func (s *Server) handleReceiptDocument(format string) handlerFunc {
	return func(w http.ResponseWriter, r *http.Request) error {
		id, err := pathID(r, "id")
		if err != nil {
			return err
		}
		if err := s.requireReceipt(r.Context(), id); err != nil {
			return err
		}
		doc, err := s.sales.ReceiptDocument(r.Context(), id)
		if err != nil {
			return err
		}
		return s.writeDocument(w, r, doc, format, "receipt", id)
	}
}

// handleCancelReceipt は領収書を取り消す（記録と、発行した時点の内容は残る）。取り消すと、同じ入金で出し直せる。
func (s *Server) handleCancelReceipt(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	var req reasonReq
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	if err := s.requireReceipt(r.Context(), id, rbac.PermPaymentDelete); err != nil {
		return err
	}
	if err := requireVersion(req.Version); err != nil {
		return err
	}
	if _, err := s.actionOnce(r, req.RequestKey, "receipt_cancel", id, func() error {
		return s.sales.CancelReceipt(r.Context(), id, req.Reason, req.Version, salesActor(r))
	}); err != nil {
		return err
	}
	rc, err := s.receiptView(r.Context(), id)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, rc)
	return nil
}
