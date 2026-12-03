package server

// 購買の口（2026-09-25 の持ち主の指示）。
//
// **払う操作はしない。**銀行への振込も口座引落しもここからは行わない。
// 支払は「払った」という記録を残すだけ。
//
// 承認は既存の仕組み（approval）を通す。発注の承認が有効な会社では、
// 承認が終わるまで発注書を出せない（purchase パッケージ側でも同じ決まりが働く）。

import (
	"database/sql"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"gyomu/app/internal/approval"
	"gyomu/app/internal/biz"
	"gyomu/app/internal/bizlink"
	"gyomu/app/internal/httpx"
	"gyomu/app/internal/purchase"
	"gyomu/app/internal/rbac"
	"gyomu/app/internal/store"
)

// newPurchaseService は購買の業務を作り、承認の仕組みを差し込む。
//
// 承認は既存の approval を使う。approval_target_type の 'purchase_order' が
// 有効な会社では、承認が終わるまで発注書を出せない。
func newPurchaseService(db *store.DB, engine *approval.Engine) *purchase.Service {
	svc := purchase.NewService(db)
	svc.SetApproval(engine)
	return svc
}

// notFoundOr は「無い」を 404 にし、それ以外はそのまま返す。
func notFoundOr(err error, what string) error {
	if errors.Is(err, sql.ErrNoRows) || errors.Is(err, store.ErrNotFound) {
		return httpx.NotFound(what)
	}
	return err
}

// --- 仕入先 ------------------------------------------------------------------

func (s *Server) handleListSuppliers(w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	list, err := s.purchase.ListSuppliers(r.Context(), q.Get("q"), q.Get("active") == "1")
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": list})
	return nil
}

func (s *Server) handleGetSupplier(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	sp, err := s.purchase.GetSupplier(r.Context(), id)
	if err != nil {
		return notFoundOr(err, "仕入先")
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"supplier": sp})
	return nil
}

func (s *Server) handleSaveSupplier(w http.ResponseWriter, r *http.Request) error {
	var in purchase.SupplierInput
	if err := httpx.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	var id int64
	var err error
	if r.Method == http.MethodPut {
		if id, err = pathID(r, "id"); err != nil {
			return err
		}
	}
	newID, err := s.purchase.SaveSupplier(r.Context(), id, in, bizActor(r))
	if err != nil {
		return err
	}
	sp, err := s.purchase.GetSupplier(r.Context(), newID)
	if err != nil {
		return err
	}
	status := http.StatusOK
	if id == 0 {
		status = http.StatusCreated
	}
	httpx.WriteJSON(w, status, map[string]any{"supplier": sp})
	return nil
}

func (s *Server) handleDeleteSupplier(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	if err := s.purchase.DeleteSupplier(r.Context(), id, bizActor(r)); err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
	return nil
}

// --- 発注 --------------------------------------------------------------------

func orderFilter(r *http.Request) purchase.OrderFilter {
	q := r.URL.Query()
	supplierID, _ := strconv.ParseInt(q.Get("supplier_id"), 10, 64)
	limit, _ := strconv.Atoi(q.Get("limit"))
	offset, _ := strconv.Atoi(q.Get("offset"))
	return purchase.OrderFilter{
		Status:     strings.TrimSpace(q.Get("status")),
		SupplierID: supplierID,
		From:       strings.TrimSpace(q.Get("from")),
		To:         strings.TrimSpace(q.Get("to")),
		Keyword:    strings.TrimSpace(q.Get("q")),
		OpenOnly:   q.Get("open") == "1",
		Limit:      limit,
		Offset:     offset,
	}
}

func (s *Server) handleListPurchaseOrders(w http.ResponseWriter, r *http.Request) error {
	list, err := s.purchase.ListOrders(r.Context(), orderFilter(r))
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": list})
	return nil
}

func (s *Server) handleGetPurchaseOrder(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	o, err := s.purchase.GetOrder(r.Context(), id)
	if err != nil {
		return notFoundOr(err, "発注")
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"order": o})
	return nil
}

func (s *Server) handleSavePurchaseOrder(w http.ResponseWriter, r *http.Request) error {
	var in purchase.OrderInput
	if err := httpx.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	var id int64
	var err error
	if r.Method == http.MethodPut {
		if id, err = pathID(r, "id"); err != nil {
			return err
		}
	}
	// 連携を使わない会社では、案件と原価の区分を落とす（画面に無くても、口から入れさせない）
	if !s.integrationUse(r, bizlink.PurchaseCost) {
		purchase.ClearOrderProjects(in.Lines)
	}
	// 受注との結びは、受注の画面からの専用の口でだけ作る（ふつうの保存では動かさない）
	in.SourceOrderID = nil
	for i := range in.Lines {
		in.Lines[i].SourceOrderLineID = nil
	}
	newID, err := s.purchase.SaveOrder(r.Context(), id, in, bizActor(r))
	if err != nil {
		return err
	}
	o, err := s.purchase.GetOrder(r.Context(), newID)
	if err != nil {
		return err
	}
	status := http.StatusOK
	if id == 0 {
		status = http.StatusCreated
	}
	httpx.WriteJSON(w, status, map[string]any{"order": o})
	return nil
}

func (s *Server) handleDeletePurchaseOrder(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	if err := s.purchase.DeleteOrder(r.Context(), id, bizActor(r)); err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
	return nil
}

// handlePurchaseOrderAction は発注の状態を動かす（申請・承認済み・発注書を出す・取消・完了）。
func (s *Server) handlePurchaseOrderAction(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	var body struct {
		Action  string `json:"action"`
		Reason  string `json:"reason"`
		Comment string `json:"comment"`
	}
	if err := httpx.DecodeJSON(w, r, &body); err != nil {
		return err
	}
	actor := bizActor(r)
	p := principalFrom(r.Context())
	need := func(perm, what string) error {
		if p == nil {
			return httpx.Unauthorized()
		}
		if _, ok := p.Can(perm); !ok {
			return httpx.Forbidden(what + "権限が要ります。管理者にお問い合わせください。")
		}
		return nil
	}
	switch body.Action {
	case "submit":
		if err := need(rbac.PermPurchaseOrderCreate, "発注を作る"); err != nil {
			return err
		}
		err = s.purchase.SubmitOrder(r.Context(), id, body.Comment, actor)
	case "approve":
		if err := need(rbac.PermPurchaseOrderIssue, "発注書を出す"); err != nil {
			return err
		}
		err = s.purchase.ApproveOrderWithoutApproval(r.Context(), id, actor)
	case "issue":
		if err := need(rbac.PermPurchaseOrderIssue, "発注書を出す"); err != nil {
			return err
		}
		err = s.purchase.IssueOrder(r.Context(), id, actor)
	case "cancel":
		if err := need(rbac.PermPurchaseOrderCancel, "発注を取り消す"); err != nil {
			return err
		}
		err = s.purchase.CancelOrder(r.Context(), id, body.Reason, actor)
	case "close":
		if err := need(rbac.PermPurchaseOrderIssue, "発注を完了にする"); err != nil {
			return err
		}
		err = s.purchase.CloseOrder(r.Context(), id, body.Reason, actor)
	default:
		return biz.InvalidField("action", "その操作は使えません。")
	}
	if err != nil {
		return err
	}
	o, err := s.purchase.GetOrder(r.Context(), id)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"order": o})
	return nil
}

// --- 入荷・検収 ---------------------------------------------------------------

func (s *Server) handleListGoodsReceipts(w http.ResponseWriter, r *http.Request) error {
	list, err := s.purchase.ListReceipts(r.Context(), orderFilter(r))
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": list})
	return nil
}

func (s *Server) handleGetGoodsReceipt(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	g, err := s.purchase.GetReceipt(r.Context(), id)
	if err != nil {
		return notFoundOr(err, "入荷")
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"receipt": g})
	return nil
}

func (s *Server) handleSaveGoodsReceipt(w http.ResponseWriter, r *http.Request) error {
	var in purchase.ReceiptInput
	if err := httpx.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	var id int64
	var err error
	if r.Method == http.MethodPut {
		if id, err = pathID(r, "id"); err != nil {
			return err
		}
	}
	newID, err := s.purchase.SaveReceipt(r.Context(), id, in, bizActor(r))
	if err != nil {
		return err
	}
	g, err := s.purchase.GetReceipt(r.Context(), newID)
	if err != nil {
		return err
	}
	status := http.StatusOK
	if id == 0 {
		status = http.StatusCreated
	}
	httpx.WriteJSON(w, status, map[string]any{"receipt": g})
	return nil
}

// handleGoodsReceiptAction は検収する・検収を取り消す。
func (s *Server) handleGoodsReceiptAction(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	var body struct {
		Action string `json:"action"`
		Reason string `json:"reason"`
	}
	if err := httpx.DecodeJSON(w, r, &body); err != nil {
		return err
	}
	p := principalFrom(r.Context())
	switch body.Action {
	case "confirm":
		err = s.purchase.ConfirmReceipt(r.Context(), id, bizActor(r))
	case "cancel":
		if p == nil {
			return httpx.Unauthorized()
		}
		if _, ok := p.Can(rbac.PermGoodsReceiptCancel); !ok {
			return httpx.Forbidden("入荷・検収を取り消す権限が要ります。管理者にお問い合わせください。")
		}
		err = s.purchase.CancelReceipt(r.Context(), id, body.Reason, bizActor(r))
	default:
		return biz.InvalidField("action", "その操作は使えません。")
	}
	if err != nil {
		return err
	}
	g, err := s.purchase.GetReceipt(r.Context(), id)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"receipt": g})
	return nil
}

// --- 仕入 --------------------------------------------------------------------

func (s *Server) handleListPurchases(w http.ResponseWriter, r *http.Request) error {
	list, err := s.purchase.ListPurchases(r.Context(), orderFilter(r), r.URL.Query().Get("kind"))
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": list})
	return nil
}

func (s *Server) handleGetPurchase(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	p, err := s.purchase.GetPurchase(r.Context(), id)
	if err != nil {
		return notFoundOr(err, "仕入")
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"purchase": p})
	return nil
}

// handlePrepurchase は、検収した入荷から仕入の下書きの中身を作って返す（保存はしない）。
func (s *Server) handlePreparePurchase(w http.ResponseWriter, r *http.Request) error {
	receiptID, err := strconv.ParseInt(r.URL.Query().Get("goods_receipt_id"), 10, 64)
	if err != nil || receiptID <= 0 {
		return biz.InvalidField("goods_receipt_id", "どの入荷から起こすかを指定してください。")
	}
	in, err := s.purchase.PrepareFromReceipt(r.Context(), receiptID)
	if err != nil {
		return notFoundOr(err, "入荷")
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"draft": in})
	return nil
}

func (s *Server) handleSavePurchase(w http.ResponseWriter, r *http.Request) error {
	var in purchase.PurchaseInput
	if err := httpx.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	var id int64
	var err error
	if r.Method == http.MethodPut {
		if id, err = pathID(r, "id"); err != nil {
			return err
		}
		// 連携を使わない会社では、案件と原価の区分を落とす
		if !s.integrationUse(r, bizlink.PurchaseCost) {
			purchase.ClearPurchaseProjects(in.Lines)
		}
	}
	newID, err := s.purchase.SavePurchase(r.Context(), id, in, bizActor(r))
	if err != nil {
		return err
	}
	p, err := s.purchase.GetPurchase(r.Context(), newID)
	if err != nil {
		return err
	}
	status := http.StatusOK
	if id == 0 {
		status = http.StatusCreated
	}
	httpx.WriteJSON(w, status, map[string]any{"purchase": p})
	return nil
}

func (s *Server) handleDeletePurchase(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	if err := s.purchase.DeletePurchase(r.Context(), id, bizActor(r)); err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
	return nil
}

// handlePurchaseAction は仕入を計上する・取り消す。
func (s *Server) handlePurchaseAction(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	var body struct {
		Action string `json:"action"`
		Reason string `json:"reason"`
	}
	if err := httpx.DecodeJSON(w, r, &body); err != nil {
		return err
	}
	p := principalFrom(r.Context())
	if p == nil {
		return httpx.Unauthorized()
	}
	switch body.Action {
	case "confirm":
		if _, ok := p.Can(rbac.PermPurchaseConfirm); !ok {
			return httpx.Forbidden("仕入を計上する権限が要ります。管理者にお問い合わせください。")
		}
		err = s.purchase.ConfirmPurchase(r.Context(), id, bizActor(r))
	case "cancel":
		if _, ok := p.Can(rbac.PermPurchaseCancel); !ok {
			return httpx.Forbidden("仕入を取り消す権限が要ります。管理者にお問い合わせください。")
		}
		err = s.purchase.CancelPurchase(r.Context(), id, body.Reason, bizActor(r))
	default:
		return biz.InvalidField("action", "その操作は使えません。")
	}
	if err != nil {
		return err
	}
	out, err := s.purchase.GetPurchase(r.Context(), id)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"purchase": out})
	return nil
}

// --- 買掛・支払 ---------------------------------------------------------------

func payableFilter(r *http.Request) purchase.PayableFilter {
	q := r.URL.Query()
	supplierID, _ := strconv.ParseInt(q.Get("supplier_id"), 10, 64)
	limit, _ := strconv.Atoi(q.Get("limit"))
	offset, _ := strconv.Atoi(q.Get("offset"))
	return purchase.PayableFilter{
		SupplierID: supplierID,
		Status:     strings.TrimSpace(q.Get("status")),
		DueFrom:    strings.TrimSpace(q.Get("from")),
		DueTo:      strings.TrimSpace(q.Get("to")),
		UnpaidOnly: q.Get("unpaid") == "1",
		Limit:      limit,
		Offset:     offset,
	}
}

func (s *Server) handleListPayables(w http.ResponseWriter, r *http.Request) error {
	list, sum, err := s.purchase.ListPayables(r.Context(), payableFilter(r))
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": list, "summary": sum})
	return nil
}

func (s *Server) handleGetPayable(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	p, err := s.purchase.GetPayable(r.Context(), id)
	if err != nil {
		return notFoundOr(err, "買掛")
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"payable": p})
	return nil
}

func (s *Server) handleListSupplierPayments(w http.ResponseWriter, r *http.Request) error {
	list, err := s.purchase.ListPayments(r.Context(), payableFilter(r))
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": list})
	return nil
}

func (s *Server) handleGetSupplierPayment(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	p, err := s.purchase.GetPayment(r.Context(), id)
	if err != nil {
		return notFoundOr(err, "支払")
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"payment": p})
	return nil
}

// handleSaveSupplierPayment は支払を記録する（**振込は行わない**）。
func (s *Server) handleSaveSupplierPayment(w http.ResponseWriter, r *http.Request) error {
	var in purchase.PaymentInput
	if err := httpx.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	var id int64
	var err error
	if r.Method == http.MethodPut {
		if id, err = pathID(r, "id"); err != nil {
			return err
		}
	}
	newID, err := s.purchase.SavePayment(r.Context(), id, in, bizActor(r))
	if err != nil {
		return err
	}
	p, err := s.purchase.GetPayment(r.Context(), newID)
	if err != nil {
		return err
	}
	status := http.StatusOK
	if id == 0 {
		status = http.StatusCreated
	}
	httpx.WriteJSON(w, status, map[string]any{"payment": p})
	return nil
}

func (s *Server) handleCancelSupplierPayment(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	var body struct {
		Reason string `json:"reason"`
	}
	if err := httpx.DecodeJSON(w, r, &body); err != nil {
		return err
	}
	if err := s.purchase.CancelPayment(r.Context(), id, body.Reason, bizActor(r)); err != nil {
		return err
	}
	p, err := s.purchase.GetPayment(r.Context(), id)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"payment": p})
	return nil
}

// handleOpenPayables は、その仕入先の残りのある買掛（支払の画面で選ぶためのもの）。
func (s *Server) handleOpenPayables(w http.ResponseWriter, r *http.Request) error {
	supplierID, _ := strconv.ParseInt(r.URL.Query().Get("supplier_id"), 10, 64)
	if supplierID <= 0 {
		return biz.InvalidField("supplier_id", "仕入先を選んでください。")
	}
	list, err := s.purchase.OpenPayables(r.Context(), supplierID, strings.TrimSpace(r.URL.Query().Get("to")))
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": list})
	return nil
}
