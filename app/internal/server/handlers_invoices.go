package server

import (
	"context"
	"errors"
	"net/http"
	"strconv"

	"gyomu/app/internal/export"
	"gyomu/app/internal/httpx"
	"gyomu/app/internal/modules"
	"gyomu/app/internal/rbac"
	"gyomu/app/internal/sales"
	"gyomu/app/internal/salesscope"
	"gyomu/app/internal/timeutil"
)

// ---------------------------------------------------------------------------
// 請求書
//
// 見てよい範囲（担当部署）は internal/salesscope で決める。範囲の外の請求書は、
// ID を直接指定しても「見つかりません」とし、帳票・添付・発行・取消・入金の充当も受け付けない。
// ただし、その請求書の発行・取消の承認を頼まれている人は、承認の判断のために見られる。
// ---------------------------------------------------------------------------

type invoiceReq struct {
	RequestKey      string     `json:"request_key"`
	CustomerID      int64      `json:"customer_id"`
	InvoicedOn      string     `json:"invoiced_on"`
	PeriodFrom      string     `json:"period_from"`
	PeriodTo        string     `json:"period_to"`
	PaymentDueOn    string     `json:"payment_due_on"`
	DeliveryLineIDs []int64    `json:"delivery_line_ids"`
	Discount        string     `json:"discount"`
	Note            string     `json:"note"`
	DepartmentID    optionalID `json:"department_id"`
	// CorrectsInvoiceID は、この請求書で訂正する前の請求書（発行したあとに取り消したもの。修正インボイス）
	CorrectsInvoiceID int64  `json:"corrects_invoice_id"`
	CorrectionReason  string `json:"correction_reason"`
}

// invoiceRules は請求書の「次にできる操作」を出す条件。
// 作成中の請求書を取りやめるのは作成者の権限、発行済みの取消は取消の権限で行う。
func invoiceRules(status string) map[string]actionRule {
	cancelPerm := rbac.PermInvoiceCancel
	if status == sales.InvoiceDraft {
		cancelPerm = rbac.PermInvoiceCreate
	}
	return map[string]actionRule{
		"submit_issue":  rule("", rbac.PermInvoiceCreate, rbac.PermApprovalSubmit),
		"issue":         rule("", rbac.PermInvoiceIssue),
		"pdf":           rule("", rbac.PermInvoiceRead),
		"excel":         rule("", rbac.PermInvoiceRead),
		"cancel":        rule("", cancelPerm),
		"submit_cancel": rule("", rbac.PermInvoiceCancel, rbac.PermApprovalSubmit),
		"open_approval": rule("", rbac.PermApprovalRead),
		"add_payment":   rule("", rbac.PermPaymentCreate),
		"reissue":       rule("", rbac.PermInvoiceIssue),
		"credit_note":   rule("", rbac.PermInvoiceIssue),
		"correct":       correctRule(status),
	}
}

// correctRule は「訂正版を作る（修正インボイス）」に要る権限。
// 発行済みの請求書は、この操作で取り消してから作るため、取消の権限も要る。
func correctRule(status string) actionRule {
	if status == sales.InvoiceIssued {
		return rule("", rbac.PermInvoiceCreate, rbac.PermInvoiceCancel)
	}
	return rule("", rbac.PermInvoiceCreate)
}

// invoiceApprovalTargets は、請求書を承認の判断のために見られる承認の種類。
var invoiceApprovalTargets = []string{sales.TargetInvoiceIssue, sales.TargetInvoiceCancel}

func (s *Server) invoiceView(ctx context.Context, id int64) (*sales.Invoice, error) {
	inv, err := s.sales.GetInvoice(ctx, id)
	if err != nil {
		return nil, err
	}
	// 請求書の内容の「関連する帳票」は、見る人が見られるものだけ。移行時点の固定は管理者だけに出す
	links, err := s.salesLinks(ctx)
	if err != nil {
		return nil, err
	}
	if err := sales.RedactFrozen(ctx, s.db.Read(), inv.Frozen, links); err != nil {
		return nil, err
	}
	if err := s.redactInvoiceCorrections(ctx, inv); err != nil {
		return nil, err
	}
	s.limitFreeze(ctx, inv.Frozen, salesscope.Invoice, id, rbac.PermInvoiceRead, rbac.PermInvoiceIssue)
	inv.Actions = s.filterActions(ctx, inv.Actions, invoiceRules(inv.Status))
	// 発行の承認の申請を開けない人には、「承認の状況を見る」を押せる形で出さない（開くと「見つかりません」と断られるため）
	if inv.IssueApproval != nil && !s.canOpenApproval(ctx, principalFrom(ctx), inv.IssueApproval.RequestID) {
		inv.Actions = sales.HideApprovalLink(inv.Actions, sales.InvoiceApprovalAfter)
	}
	return inv, nil
}

func (s *Server) writeInvoice(w http.ResponseWriter, r *http.Request, id int64, status int) error {
	inv, err := s.invoiceView(r.Context(), id)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, status, inv)
	return nil
}

// invoiceFilter は、一覧と出力で同じ条件・同じ範囲を使うための絞り込み条件を作る。
func (s *Server) invoiceFilter(r *http.Request) (sales.InvoiceFilter, error) {
	q := r.URL.Query()
	f := sales.InvoiceFilter{
		Status: q.Get("status"), PaymentState: q.Get("payment"), Keyword: q.Get("q"),
		CustomerID: queryID(r, "customer_id"), DepartmentID: deptFilter(r), From: dateParam(r, "from"), To: dateParam(r, "to"),
		Overdue: q.Get("overdue") == "1",
	}
	var err error
	if f.Sort, err = listSort(r, sales.InvoiceSort); err != nil {
		return f, err
	}
	f.Access, err = s.salesAccess(r.Context(), rbac.PermInvoiceRead)
	return f, err
}

func (s *Server) handleListInvoices(w http.ResponseWriter, r *http.Request) error {
	pq := readPage(r)
	f, err := s.invoiceFilter(r)
	if err != nil {
		return err
	}
	f.Limit, f.Offset = pq.limit(), pq.offset()
	list, total, err := s.sales.ListInvoices(r.Context(), f)
	if err != nil {
		return err
	}
	writePage(w, list, total, pq)
	return nil
}

func (s *Server) handleGetInvoice(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	if err := s.requireSalesReadable(r.Context(), salesscope.Invoice, id, rbac.PermInvoiceRead, invoiceApprovalTargets...); err != nil {
		return err
	}
	return s.writeInvoice(w, r, id, http.StatusOK)
}

// handleInvoiceCandidates はまだ請求していない納品を返す（合算請求の候補。見られる納品だけ）。
// あわせて、お客様の締日・支払条件から求めた入金予定日の目安を返す。
func (s *Server) handleInvoiceCandidates(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	customerID := queryID(r, "customer_id")
	if customerID == 0 {
		return httpx.UnprocessableEntity("お客様を選んでください。").WithField("customer_id", "お客様を選んでください。")
	}
	if err := s.requireSalesRecord(ctx, salesscope.Customer, customerID, rbac.PermCustomerRead); err != nil {
		return err
	}
	c, err := s.sales.Customer(ctx, customerID)
	if err != nil {
		return err
	}
	access, err := s.salesAccess(ctx, rbac.PermDeliveryRead)
	if err != nil {
		return err
	}
	list, err := s.sales.InvoiceCandidates(ctx, customerID, dateParam(r, "from"), dateParam(r, "to"), access)
	if err != nil {
		return err
	}
	invoicedOn := dateParam(r, "invoiced_on")
	if invoicedOn == "" {
		invoicedOn = timeutil.Today(timeutil.JST)
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"items": list,
		"customer": map[string]any{
			"id": c.ID, "name": c.Name, "closing_day": c.ClosingDay,
			"payment_month_offset": c.PaymentMonthOffset, "payment_day": c.PaymentDay,
			"terms_label":   dayLabel(c.ClosingDay) + "締め・" + paymentTermLabel(c.PaymentMonthOffset, c.PaymentDay) + "払い",
			"department_id": c.DepartmentID, "department_name": c.DepartmentName,
		},
		"suggested": map[string]any{
			"invoiced_on":    invoicedOn,
			"payment_due_on": sales.DueDate(invoicedOn, c.ClosingDay, c.PaymentMonthOffset, c.PaymentDay),
		},
	})
	return nil
}

func (s *Server) handleCreateInvoice(w http.ResponseWriter, r *http.Request) error {
	var req invoiceReq
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	errs := map[string]string{}
	discount := parseMoneyField(req.Discount, "discount", "値引き", errs)
	if err := validation(errs); err != nil {
		return err
	}
	if req.CorrectsInvoiceID > 0 {
		// 訂正する請求書も、見られる範囲の中でなければならない（範囲の外は、無い請求書と同じ答えにする）
		if err := s.requireSalesRecord(r.Context(), salesscope.Invoice, req.CorrectsInvoiceID, rbac.PermInvoiceRead); err != nil {
			var apiErr *httpx.APIError
			if errors.As(err, &apiErr) && apiErr.Status == http.StatusNotFound {
				return validation(map[string]string{"corrects_invoice_id": "訂正する請求書が見つかりません。"})
			}
			return err
		}
	}
	actor, err := s.salesActorWith(r, rbac.PermInvoiceCreate, rbac.PermDeliveryRead)
	if err != nil {
		return err
	}
	id, replay, err := s.sales.CreateInvoice(r.Context(), sales.InvoiceInput{
		RequestKey: req.RequestKey, CustomerID: req.CustomerID, InvoicedOn: req.InvoicedOn,
		PeriodFrom: req.PeriodFrom, PeriodTo: req.PeriodTo, PaymentDueOn: req.PaymentDueOn,
		DeliveryLineIDs: req.DeliveryLineIDs, Discount: discount, Note: req.Note,
		DepartmentID: req.DepartmentID.Value, DepartmentSet: req.DepartmentID.Set,
		CorrectsInvoiceID: req.CorrectsInvoiceID, CorrectionReason: req.CorrectionReason,
	}, actor)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusCreated, map[string]any{"id": id, "replay": replay})
	return nil
}

func (s *Server) handleIssueInvoice(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	var req versionReq
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	if err := s.requireSalesRecord(r.Context(), salesscope.Invoice, id, rbac.PermInvoiceRead, rbac.PermInvoiceIssue); err != nil {
		return err
	}
	if err := requireVersion(req.Version); err != nil {
		return err
	}
	if _, err := s.actionOnce(r, req.RequestKey, "invoice_issue", id, func() error {
		return s.sales.IssueInvoice(r.Context(), id, req.Version, salesActor(r))
	}); err != nil {
		return err
	}
	return s.writeInvoice(w, r, id, http.StatusOK)
}

func (s *Server) handleSubmitInvoiceIssue(w http.ResponseWriter, r *http.Request) error {
	if err := requirePerm(r, rbac.PermApprovalSubmit); err != nil {
		return err
	}
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	var req commentReq
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	if err := s.requireSalesRecord(r.Context(), salesscope.Invoice, id, rbac.PermInvoiceRead, rbac.PermInvoiceCreate); err != nil {
		return err
	}
	if _, err := s.actionOnce(r, req.RequestKey, "invoice_submit_issue", id, func() error {
		_, err := s.sales.SubmitInvoiceIssue(r.Context(), id, req.Comment, salesActor(r))
		return err
	}); err != nil {
		return err
	}
	return s.writeInvoice(w, r, id, http.StatusOK)
}

// handleReissueInvoice は請求書を再発行する（回数を 1 つ増やす）。
// 押し直しで 2 回数えないよう、送信の識別子を再発行と同じトランザクションで控え、読み込んだときの版も確かめる。
func (s *Server) handleReissueInvoice(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	var req reasonReq
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	if err := s.requireSalesRecord(r.Context(), salesscope.Invoice, id, rbac.PermInvoiceRead, rbac.PermInvoiceIssue); err != nil {
		return err
	}
	if err := requireVersion(req.Version); err != nil {
		return err
	}
	if err := s.sales.ReissueInvoice(r.Context(), id, req.Reason, req.Version, req.RequestKey, salesActor(r)); err != nil {
		return err
	}
	return s.writeInvoice(w, r, id, http.StatusOK)
}

// handleDiscardInvoice は作成中の請求書を取りやめる（発行前なので作成者の権限で行える）。
func (s *Server) handleDiscardInvoice(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	var req reasonReq
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	if err := s.requireSalesRecord(r.Context(), salesscope.Invoice, id, rbac.PermInvoiceRead, rbac.PermInvoiceCreate); err != nil {
		return err
	}
	if err := requireVersion(req.Version); err != nil {
		return err
	}
	// 状態の確かめも「1 回だけ」の中で行う（押し直しでは、取りやめ済みでも成功として返す）
	if _, err := s.actionOnce(r, req.RequestKey, "invoice_discard", id, func() error {
		inv, err := s.sales.GetInvoice(r.Context(), id)
		if err != nil {
			return err
		}
		if inv.Status != sales.InvoiceDraft {
			return &httpx.APIError{
				Status: http.StatusConflict, Code: "invalid_state",
				Message: "作成中の請求書だけ取りやめられます（現在: " + inv.StatusLabel + "）。",
				Remedy:  "発行済みの請求書は「請求書を取り消す」から、取消の権限を持つ方が行ってください。",
			}
		}
		return s.sales.CancelInvoice(r.Context(), id, req.Reason, req.Version, salesActor(r))
	}); err != nil {
		return err
	}
	return s.writeInvoice(w, r, id, http.StatusOK)
}

func (s *Server) handleCancelInvoice(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	var req reasonReq
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	if err := s.requireSalesRecord(r.Context(), salesscope.Invoice, id, rbac.PermInvoiceRead, rbac.PermInvoiceCancel); err != nil {
		return err
	}
	if err := requireVersion(req.Version); err != nil {
		return err
	}
	if _, err := s.actionOnce(r, req.RequestKey, "invoice_cancel", id, func() error {
		return s.sales.CancelInvoice(r.Context(), id, req.Reason, req.Version, salesActor(r))
	}); err != nil {
		return err
	}
	return s.writeInvoice(w, r, id, http.StatusOK)
}

func (s *Server) handleSubmitInvoiceCancel(w http.ResponseWriter, r *http.Request) error {
	if err := requirePerm(r, rbac.PermApprovalSubmit); err != nil {
		return err
	}
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	var req reasonReq
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	if err := s.requireSalesRecord(r.Context(), salesscope.Invoice, id, rbac.PermInvoiceRead, rbac.PermInvoiceCancel); err != nil {
		return err
	}
	if _, err := s.actionOnce(r, req.RequestKey, "invoice_submit_cancel", id, func() error {
		_, err := s.sales.SubmitInvoiceCancel(r.Context(), id, req.Reason, salesActor(r))
		return err
	}); err != nil {
		return err
	}
	return s.writeInvoice(w, r, id, http.StatusOK)
}

func (s *Server) handleInvoiceDocument(format string) handlerFunc {
	return func(w http.ResponseWriter, r *http.Request) error {
		id, err := pathID(r, "id")
		if err != nil {
			return err
		}
		if err := s.requireSalesReadable(r.Context(), salesscope.Invoice, id, rbac.PermInvoiceRead, invoiceApprovalTargets...); err != nil {
			return err
		}
		doc, err := s.sales.InvoiceDocument(r.Context(), id)
		if err != nil {
			return err
		}
		return s.writeDocument(w, r, doc, format, "invoice", id)
	}
}

// handleExportInvoices は請求書の一覧を出力する（一覧と同じ条件・同じ範囲）。
func (s *Server) handleExportInvoices(w http.ResponseWriter, r *http.Request) error {
	f, err := s.invoiceFilter(r)
	if err != nil {
		return err
	}
	var rows [][]string
	for off := 0; off < maxExportRows; off += 500 {
		f.Limit, f.Offset = 500, off
		list, _, err := s.sales.ListInvoices(r.Context(), f)
		if err != nil {
			return err
		}
		for _, inv := range list {
			rows = append(rows, []string{
				inv.InvoiceNo, formatDateForExport(inv.InvoicedOn), inv.CustomerName, inv.StatusLabel, inv.PaymentState,
				yenCell(inv.Subtotal), yenCell(inv.Discount), yenCell(inv.TaxTotal), yenCell(inv.Total),
				yenCell(inv.PaidAmount), yenCell(inv.Outstanding), formatDateForExport(inv.PaymentDueOn), deptLabel(inv.DepartmentName),
			})
		}
		if len(list) < 500 {
			break
		}
	}
	return s.writeTableDownload(w, r, "請求一覧", export.Table{
		Name: "請求一覧", Title: "請求一覧",
		Headers: []string{"請求番号", "請求日", "お客様", "状態", "入金状況", "小計（税抜）", "値引き", "消費税", "合計（税込）",
			"入金済み", "残高", "入金予定日", "担当部署"},
		Rows:    rows,
		Numeric: []bool{false, false, false, false, false, true, true, true, true, true, true},
	})
}

// ---------------------------------------------------------------------------
// 入金
// ---------------------------------------------------------------------------

type allocationReq struct {
	InvoiceID int64  `json:"invoice_id"`
	Amount    string `json:"amount"`
}

type paymentReq struct {
	RequestKey   string          `json:"request_key"`
	CustomerID   int64           `json:"customer_id"`
	PaidOn       string          `json:"paid_on"`
	Amount       string          `json:"amount"`
	Method       string          `json:"method"`
	Note         string          `json:"note"`
	Allocations  []allocationReq `json:"allocations"`
	AutoAllocate bool            `json:"auto_allocate"`
	DepartmentID optionalID      `json:"department_id"`
}

// paymentFilter は、一覧と出力で同じ条件・同じ範囲を使うための絞り込み条件を作る。
// 充当先の請求書は、見られるものだけ番号を出す（見られないものは額の合計だけ）。
func (s *Server) paymentFilter(r *http.Request) (sales.PaymentFilter, error) {
	f := sales.PaymentFilter{
		CustomerID: queryID(r, "customer_id"), DepartmentID: deptFilter(r), From: dateParam(r, "from"), To: dateParam(r, "to"),
		IncludeCancelled: r.URL.Query().Get("include_cancelled") == "1",
	}
	var err error
	if f.Sort, err = listSort(r, sales.PaymentSort); err != nil {
		return f, err
	}
	if f.Access, err = s.salesAccess(r.Context(), rbac.PermPaymentRead); err != nil {
		return f, err
	}
	f.InvoiceAccess, err = s.salesAccess(r.Context(), rbac.PermInvoiceRead)
	return f, err
}

func (s *Server) handleListPayments(w http.ResponseWriter, r *http.Request) error {
	pq := readPage(r)
	f, err := s.paymentFilter(r)
	if err != nil {
		return err
	}
	f.Limit, f.Offset = pq.limit(), pq.offset()
	list, total, err := s.sales.ListPayments(r.Context(), f)
	if err != nil {
		return err
	}
	writePage(w, list, total, pq)
	return nil
}

func (s *Server) handleOutstandingInvoices(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	customerID := queryID(r, "customer_id")
	if customerID == 0 {
		return httpx.UnprocessableEntity("お客様を選んでください。").WithField("customer_id", "お客様を選んでください。")
	}
	if err := s.requireSalesRecord(ctx, salesscope.Customer, customerID, rbac.PermCustomerRead); err != nil {
		return err
	}
	access, err := s.salesAccess(ctx, rbac.PermInvoiceRead)
	if err != nil {
		return err
	}
	list, err := s.sales.OutstandingInvoices(ctx, customerID, access)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": list})
	return nil
}

func (s *Server) handleCreatePayment(w http.ResponseWriter, r *http.Request) error {
	var req paymentReq
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	errs := map[string]string{}
	amount := parseMoneyField(req.Amount, "amount", "入金額", errs)
	allocs := make([]sales.AllocationInput, 0, len(req.Allocations))
	for _, a := range req.Allocations {
		v, err := sales.ParseMoney(a.Amount)
		if err != nil {
			errs["allocations"] = "充当額を数字で入力してください。"
			continue
		}
		allocs = append(allocs, sales.AllocationInput{InvoiceID: a.InvoiceID, Amount: v})
	}
	if err := validation(errs); err != nil {
		return err
	}
	actor, err := s.salesActorWith(r, rbac.PermPaymentCreate, rbac.PermInvoiceRead)
	if err != nil {
		return err
	}
	id, replay, err := s.sales.CreatePayment(r.Context(), sales.PaymentInput{
		RequestKey: req.RequestKey, CustomerID: req.CustomerID, PaidOn: req.PaidOn, Amount: amount,
		Method: req.Method, Note: req.Note, Allocations: allocs, AutoAllocate: req.AutoAllocate,
		DepartmentID: req.DepartmentID.Value, DepartmentSet: req.DepartmentID.Set,
	}, actor)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusCreated, map[string]any{"id": id, "replay": replay})
	return nil
}

func (s *Server) handleCancelPayment(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	var req reasonReq
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	if err := s.requireSalesRecord(r.Context(), salesscope.Payment, id, rbac.PermPaymentRead, rbac.PermPaymentDelete); err != nil {
		return err
	}
	if _, err := s.actionOnce(r, req.RequestKey, "payment_cancel", id, func() error {
		return s.sales.CancelPayment(r.Context(), id, req.Reason, salesActor(r))
	}); err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
	return nil
}

// handleExportPayments は入金の一覧を出力する（一覧と同じ条件・同じ範囲）。
func (s *Server) handleExportPayments(w http.ResponseWriter, r *http.Request) error {
	f, err := s.paymentFilter(r)
	if err != nil {
		return err
	}
	var rows [][]string
	for off := 0; off < maxExportRows; off += 500 {
		f.Limit, f.Offset = 500, off
		list, _, err := s.sales.ListPayments(r.Context(), f)
		if err != nil {
			return err
		}
		for _, p := range list {
			state := "有効"
			if p.Cancelled {
				state = "取消（" + p.CancelReason + "）"
			}
			invoices := ""
			for i, a := range p.Allocations {
				if i > 0 {
					invoices += "、"
				}
				invoices += a.InvoiceNo + " " + strconv.FormatInt(a.Amount, 10) + "円"
			}
			if p.HiddenAllocated > 0 {
				if invoices != "" {
					invoices += "、"
				}
				invoices += "見る権限のない請求書 " + strconv.FormatInt(p.HiddenAllocated, 10) + "円"
			}
			rows = append(rows, []string{
				formatDateForExport(p.PaidOn), p.CustomerName, yenCell(p.Amount), p.MethodLabel,
				yenCell(p.Allocated), yenCell(p.Unallocated), invoices, state, deptLabel(p.DepartmentName), p.Note,
			})
		}
		if len(list) < 500 {
			break
		}
	}
	return s.writeTableDownload(w, r, "入金一覧", export.Table{
		Name: "入金一覧", Title: "入金一覧",
		Headers: []string{"入金日", "お客様", "入金額", "方法", "充当済み", "未充当", "充当先", "状態", "担当部署", "メモ"},
		Rows:    rows,
		Numeric: []bool{false, false, true, false, true, true},
	})
}

// ---------------------------------------------------------------------------
// 売上集計（3 基準）
//
// 集計に数えるのは、見る権限の範囲（担当部署）の伝票だけ。ほかの部署の金額が合計に入らないようにする。
// ---------------------------------------------------------------------------

func reportFilterFrom(r *http.Request) sales.ReportFilter {
	q := r.URL.Query()
	return sales.ReportFilter{
		Basis: q.Get("basis"), From: dateParam(r, "from"), To: dateParam(r, "to"), GroupBy: q.Get("group_by"),
	}
}

func (s *Server) handleSalesReport(w http.ResponseWriter, r *http.Request) error {
	f := reportFilterFrom(r)
	scope, err := s.salesReportScope(r.Context())
	if err != nil {
		return err
	}
	f.Scope = scope
	rep, err := s.sales.SalesReport(r.Context(), f)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, rep)
	return nil
}

// handleSalesComparison は 3 つの基準の月別の売上を並べて返す。
func (s *Server) handleSalesComparison(w http.ResponseWriter, r *http.Request) error {
	from, to := dateParam(r, "from"), dateParam(r, "to")
	if from == "" || to == "" {
		df, dt := s.sales.DefaultPeriod(r.Context())
		if from == "" {
			from = df
		}
		if to == "" {
			to = dt
		}
	}
	scope, err := s.salesReportScope(r.Context())
	if err != nil {
		return err
	}
	rows, err := s.sales.SalesComparison(r.Context(), from, to, scope)
	if err != nil {
		return err
	}
	var order, delivery, payment int64
	for _, row := range rows {
		order += row.Order
		delivery += row.Delivery
		payment += row.Payment
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"from": from, "to": to, "rows": rows, "limited": scope.Limited,
		"totals": map[string]int64{"order": order, "delivery": delivery, "payment": payment},
	})
	return nil
}

func (s *Server) handleExportSalesReport(w http.ResponseWriter, r *http.Request) error {
	f := reportFilterFrom(r)
	scope, err := s.salesReportScope(r.Context())
	if err != nil {
		return err
	}
	f.Scope = scope
	rep, err := s.sales.SalesReport(r.Context(), f)
	if err != nil {
		return err
	}
	// 当初売上・返品・値引き・純売上・取消を混ぜずに書き出す
	rows := make([][]string, 0, len(rep.Rows)+3)
	var sumReturns, sumDiscounts, sumNet, sumCancelled int64
	for _, row := range rep.Rows {
		net := ""
		if rep.NetAvailable {
			net = yenCell(row.Net)
		}
		rows = append(rows, []string{row.Label, yenCell(row.Amount), net, yenCell(row.Returns), yenCell(row.Discounts),
			yenCell(row.NetAmount), yenCell(row.Cancelled), strconv.Itoa(row.Count)})
		sumReturns += row.Returns
		sumDiscounts += row.Discounts
		sumNet += row.NetAmount
		sumCancelled += row.Cancelled
	}
	total := ""
	if rep.NetAvailable {
		total = yenCell(rep.NetTotal)
	}
	b := rep.Breakdown
	// 合計は、上の行をそのまま足したもの（品目別は税抜、ほかは税込。行と食い違わないように）
	rows = append(rows, []string{"合計", yenCell(rep.Total), total, yenCell(sumReturns),
		yenCell(sumDiscounts), yenCell(sumNet), yenCell(sumCancelled), strconv.Itoa(rep.Count)})
	for _, rate := range b.Rates {
		rows = append(rows, []string{"　税率 " + sales.TaxRateLabel(rate.TaxRate), yenCell(rate.Taxable), yenCell(rate.Tax),
			yenCell(rate.CreditTaxable), yenCell(rate.CreditTax), yenCell(rate.NetTaxable), "", ""})
	}
	ar := rep.Receivable
	rows = append(rows, []string{"売掛残高（" + formatDateForExport(ar.AsOf) + " 時点）", yenCell(ar.Invoiced),
		"", yenCell(ar.Credited), yenCell(ar.Paid), yenCell(ar.Outstanding), "", strconv.Itoa(ar.InvoiceCount)})
	title := "売上集計（" + rep.BasisLabel + "・" + rep.GroupLabel + "・" + formatDateForExport(rep.From) + "〜" + formatDateForExport(rep.To) + "）"
	if scope.Limited {
		title += "［見る権限の範囲の部署だけ］"
	}
	return s.writeTableDownload(w, r, "売上集計_"+rep.BasisLabel, export.Table{
		Name: "売上集計", Title: title,
		Headers: []string{rep.GroupLabel, "当初売上（" + rep.AmountLabel + "）", "当初売上（税抜）", "返品", "値引き・割戻し",
			"純売上", "取消", "件数"},
		Rows:    rows,
		Numeric: []bool{false, true, true, true, true, true, true, true},
	})
}

// ---------------------------------------------------------------------------
// ホーム画面の販売の件数
// ---------------------------------------------------------------------------

// salesDashboard は、見られる権限・範囲と有効なモジュールの分だけ「次にやること」の件数を返す。
func (s *Server) salesDashboard(ctx context.Context, p *rbac.Principal) map[string]any {
	enabled, err := modules.EnabledSet(ctx, s.db.Read())
	if err != nil || p == nil {
		return nil
	}
	out := map[string]any{}
	var cached *sales.Summary
	sum := func() sales.Summary {
		if cached == nil {
			acc, err := s.salesDashboardAccess(ctx)
			if err != nil {
				acc = sales.DashboardAccess{}
			}
			v := s.sales.DashboardSummary(ctx, acc)
			cached = &v
		}
		return *cached
	}
	if enabled[modules.Quote] && p.Has(rbac.PermQuoteRead) {
		v := sum()
		out["quotes_draft"], out["quotes_pending"], out["quotes_to_order"] = v.QuotesDraft, v.QuotesPending, v.QuotesToOrder
	}
	if enabled[modules.Order] && p.Has(rbac.PermOrderRead) {
		out["orders_open"] = sum().OrdersOpen
	}
	if enabled[modules.Invoice] && enabled[modules.Delivery] && p.Has(rbac.PermInvoiceCreate) {
		out["deliveries_uninvoiced"] = sum().DeliveriesUninvoiced
	}
	if enabled[modules.Invoice] && p.Has(rbac.PermInvoiceRead) {
		v := sum()
		out["invoices_draft"], out["invoices_unpaid"] = v.InvoicesDraft, v.InvoicesUnpaid
		out["unpaid_amount"], out["invoices_overdue"] = v.UnpaidAmount, v.InvoicesOverdue
	}
	return out
}

func itoa(n int) string { return strconv.Itoa(n) }
