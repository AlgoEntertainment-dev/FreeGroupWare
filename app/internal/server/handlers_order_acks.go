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
// 受注書・注文請書
//
// 見てよい範囲は、元の受注と同じ（internal/salesscope）。無い受注書と、範囲の外の受注書は
// 同じ「見つかりません」（404）にし、あることも知らせない。
// ---------------------------------------------------------------------------

// orderAckRules は受注書の「次にできる操作」を出す条件。
var orderAckRules = map[string]actionRule{
	"pdf":        rule("", rbac.PermOrderRead),
	"excel":      rule("", rbac.PermOrderRead),
	"cancel":     rule("", rbac.PermOrderCancel),
	"open_order": rule("", rbac.PermOrderRead),
}

func orderAckNotFound() error { return httpx.NotFound("受注書") }

// requireOrderAck は、受注書を扱ってよいかを、元の受注の範囲で確かめる。
func (s *Server) requireOrderAck(ctx context.Context, id int64, ops ...string) error {
	orderID, err := s.sales.OrderAckOrderID(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return orderAckNotFound()
	}
	if err != nil {
		return err
	}
	if err := s.requireSalesRecord(ctx, salesscope.Order, orderID, rbac.PermOrderRead, ops...); err != nil {
		var apiErr *httpx.APIError
		if errors.As(err, &apiErr) && apiErr.Status == http.StatusNotFound {
			return orderAckNotFound()
		}
		return err
	}
	return nil
}

type orderAckReq struct {
	RequestKey    string `json:"request_key"`
	Kind          string `json:"kind"`
	IssuedOn      string `json:"issued_on"`
	Subject       string `json:"subject"`
	CustomerPONo  string `json:"customer_po_no"`
	CustomerPOOn  string `json:"customer_po_on"`
	DeliveryTerms string `json:"delivery_terms"`
	PaymentTerms  string `json:"payment_terms"`
	Note          string `json:"note"`
}

// handleIssueOrderAck は、受注に対する受注書・注文請書を発行する。
func (s *Server) handleIssueOrderAck(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	var req orderAckReq
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	// 受注を更新できる権限（とその範囲）で出せる。範囲の外の受注は「見つかりません」
	if err := s.requireSalesRecord(r.Context(), salesscope.Order, id, rbac.PermOrderRead, rbac.PermOrderUpdate); err != nil {
		return err
	}
	in := sales.OrderAckInput{
		RequestKey: req.RequestKey, OrderID: id, Kind: req.Kind, IssuedOn: req.IssuedOn, Subject: req.Subject,
		CustomerPONo: req.CustomerPONo, CustomerPOOn: req.CustomerPOOn,
		DeliveryTerms: req.DeliveryTerms, PaymentTerms: req.PaymentTerms, Note: req.Note,
	}
	actor, err := s.salesActorWith(r, rbac.PermOrderUpdate, rbac.PermOrderRead)
	if err != nil {
		return err
	}
	newID, replay, err := s.sales.IssueOrderAck(r.Context(), in, actor)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusCreated, map[string]any{"id": newID, "replay": replay})
	return nil
}

func (s *Server) orderAckView(ctx context.Context, id int64) (*sales.OrderAck, error) {
	a, err := s.sales.GetOrderAck(ctx, id)
	if err != nil {
		return nil, err
	}
	links, err := s.salesLinks(ctx)
	if err != nil {
		return nil, err
	}
	if err := sales.RedactFrozen(ctx, s.db.Read(), a.Frozen, links); err != nil {
		return nil, err
	}
	a.Actions = s.filterActions(ctx, a.Actions, orderAckRules)
	return a, nil
}

func (s *Server) handleGetOrderAck(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	if err := s.requireOrderAck(r.Context(), id); err != nil {
		return err
	}
	a, err := s.orderAckView(r.Context(), id)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, a)
	return nil
}

func (s *Server) handleOrderAckDocument(format string) handlerFunc {
	return func(w http.ResponseWriter, r *http.Request) error {
		id, err := pathID(r, "id")
		if err != nil {
			return err
		}
		if err := s.requireOrderAck(r.Context(), id); err != nil {
			return err
		}
		doc, err := s.sales.OrderAckDocument(r.Context(), id)
		if err != nil {
			return err
		}
		return s.writeDocument(w, r, doc, format, "order_ack", id)
	}
}

// handleCancelOrderAck は受注書を取り消す（記録と、発行した時点の内容は残る）。
func (s *Server) handleCancelOrderAck(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	var req reasonReq
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	if err := s.requireOrderAck(r.Context(), id, rbac.PermOrderCancel); err != nil {
		return err
	}
	if err := requireVersion(req.Version); err != nil {
		return err
	}
	if _, err := s.actionOnce(r, req.RequestKey, "order_ack_cancel", id, func() error {
		return s.sales.CancelOrderAck(r.Context(), id, req.Reason, req.Version, salesActor(r))
	}); err != nil {
		return err
	}
	a, err := s.orderAckView(r.Context(), id)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, a)
	return nil
}
