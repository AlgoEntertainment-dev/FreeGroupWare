package server

import (
	"context"
	"net/http"

	"gyomu/app/internal/export"
	"gyomu/app/internal/httpx"
	"gyomu/app/internal/modules"
	"gyomu/app/internal/rbac"
	"gyomu/app/internal/sales"
	"gyomu/app/internal/salesscope"
)

// ---------------------------------------------------------------------------
// 見積
//
// 見てよい範囲（担当部署）は internal/salesscope で決める。範囲の外の見積は、
// ID を直接指定しても「見つかりません」とし、帳票・添付・操作も受け付けない。
// ただし、その見積の承認を頼まれている人は、承認の判断のために見られる。
// ---------------------------------------------------------------------------

type quoteReq struct {
	RequestKey      string       `json:"request_key"`
	CustomerID      int64        `json:"customer_id"`
	ContactID       *int64       `json:"contact_id"`
	Subject         string       `json:"subject"`
	QuotedOn        string       `json:"quoted_on"`
	ValidUntil      string       `json:"valid_until"`
	StaffEmployeeID *int64       `json:"staff_employee_id"`
	DepartmentID    optionalID   `json:"department_id"`
	Discount        string       `json:"discount"`
	Note            string       `json:"note"`
	InternalNote    string       `json:"internal_note"`
	Lines           []docLineReq `json:"lines"`
	Version         int          `json:"version"`
}

func (req quoteReq) input(id int64) (sales.QuoteInput, error) {
	lines, errs := parseDocLines(req.Lines)
	discount := parseMoneyField(req.Discount, "discount", "値引き", errs)
	if err := validation(errs); err != nil {
		return sales.QuoteInput{}, err
	}
	return sales.QuoteInput{
		ID: id, RequestKey: req.RequestKey, CustomerID: req.CustomerID, ContactID: req.ContactID,
		Subject: req.Subject, QuotedOn: req.QuotedOn, ValidUntil: req.ValidUntil,
		StaffEmployeeID: nonZero(req.StaffEmployeeID), DepartmentID: req.DepartmentID.Value, DepartmentSet: req.DepartmentID.Set,
		Discount: discount, Note: req.Note, InternalNote: req.InternalNote, Lines: lines, Version: req.Version,
	}, nil
}

func nonZero(id *int64) *int64 {
	if id == nil || *id == 0 {
		return nil
	}
	return id
}

// quoteRules は見積の「次にできる操作」を出す条件。
var quoteRules = map[string]actionRule{
	"edit":          rule("", rbac.PermQuoteUpdate),
	"submit":        rule("", rbac.PermQuoteUpdate, rbac.PermApprovalSubmit),
	"confirm":       rule("", rbac.PermQuoteUpdate),
	"lost":          rule("", rbac.PermQuoteUpdate),
	"revise":        rule("", rbac.PermQuoteCreate),
	"duplicate":     rule("", rbac.PermQuoteCreate),
	"convert":       rule(modules.Order, rbac.PermOrderCreate),
	"pdf":           rule("", rbac.PermQuoteRead),
	"excel":         rule("", rbac.PermQuoteRead),
	"open_order":    rule(modules.Order, rbac.PermOrderRead),
	"open_newer":    rule("", rbac.PermQuoteRead),
	"open_approval": rule("", rbac.PermApprovalRead),
}

// quoteView は、見る人に合わせた見積を返す。受注の番号と取引の流れ（納品・請求・入金）は、その伝票を
// 見てよいとき（見る権限があり、その機能を使っていて、担当部署の範囲に入るとき）だけ載せる（salesLinks）。
func (s *Server) quoteView(ctx context.Context, id int64) (*sales.Quote, error) {
	links, err := s.salesLinks(ctx)
	if err != nil {
		return nil, err
	}
	q, err := s.sales.QuoteFor(ctx, id, links)
	if err != nil {
		return nil, err
	}
	// 確定した見積書の内容の「関連する帳票」は、見る人が見られるものだけ。移行時点の固定は管理者だけに出す
	if err := sales.RedactFrozen(ctx, s.db.Read(), q.Frozen, links); err != nil {
		return nil, err
	}
	s.limitFreeze(ctx, q.Frozen, salesscope.Quote, id, rbac.PermQuoteRead, rbac.PermQuoteUpdate)
	q.Actions = s.filterActions(ctx, q.Actions, quoteRules)
	// 承認の申請を開けない人には、「承認の状況を見る」を押せる形で出さない（開くと「見つかりません」と断られるため）
	if q.Approval != nil && !s.canOpenApproval(ctx, principalFrom(ctx), q.Approval.RequestID) {
		q.Actions = sales.HideApprovalLink(q.Actions, sales.QuoteApprovalAfter)
	}
	return q, nil
}

func (s *Server) writeQuote(w http.ResponseWriter, r *http.Request, id int64, status int) error {
	q, err := s.quoteView(r.Context(), id)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, status, q)
	return nil
}

// quoteFilter は、一覧と出力で同じ条件・同じ範囲を使うための絞り込み条件を作る。
func (s *Server) quoteFilter(r *http.Request) (sales.QuoteFilter, error) {
	q := r.URL.Query()
	f := sales.QuoteFilter{
		Status: q.Get("status"), Keyword: q.Get("q"), CustomerID: queryID(r, "customer_id"),
		DepartmentID: deptFilter(r), From: dateParam(r, "from"), To: dateParam(r, "to"),
	}
	var err error
	if f.Sort, err = listSort(r, sales.QuoteSort); err != nil {
		return f, err
	}
	if f.Access, err = s.salesAccess(r.Context(), rbac.PermQuoteRead); err != nil {
		return f, err
	}
	// 受注の番号は、その受注を見てよい行だけ（一覧と出力で同じ）
	links, err := s.salesLinks(r.Context())
	f.Links = &links
	return f, err
}

func (s *Server) handleListQuotes(w http.ResponseWriter, r *http.Request) error {
	pq := readPage(r)
	f, err := s.quoteFilter(r)
	if err != nil {
		return err
	}
	f.Limit, f.Offset = pq.limit(), pq.offset()
	list, total, err := s.sales.ListQuotes(r.Context(), f)
	if err != nil {
		return err
	}
	writePage(w, list, total, pq)
	return nil
}

func (s *Server) handleGetQuote(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	if err := s.requireSalesReadable(r.Context(), salesscope.Quote, id, rbac.PermQuoteRead, sales.TargetQuoteConfirm); err != nil {
		return err
	}
	return s.writeQuote(w, r, id, http.StatusOK)
}

func (s *Server) handleCreateQuote(w http.ResponseWriter, r *http.Request) error {
	var req quoteReq
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	in, err := req.input(0)
	if err != nil {
		return err
	}
	actor, err := s.salesActorWith(r, rbac.PermQuoteCreate, "")
	if err != nil {
		return err
	}
	id, replay, err := s.sales.CreateQuote(r.Context(), in, actor)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusCreated, map[string]any{"id": id, "replay": replay})
	return nil
}

func (s *Server) handleUpdateQuote(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	var req quoteReq
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	in, err := req.input(id)
	if err != nil {
		return err
	}
	if err := s.requireSalesRecord(r.Context(), salesscope.Quote, id, rbac.PermQuoteRead, rbac.PermQuoteUpdate); err != nil {
		return err
	}
	// 見られる範囲を確かめたあとで、版（読み込んだときの version）が送られているかを確かめる
	if err := requireVersion(req.Version); err != nil {
		return err
	}
	actor, err := s.salesActorWith(r, rbac.PermQuoteUpdate, "")
	if err != nil {
		return err
	}
	if err := s.sales.UpdateQuote(r.Context(), in, actor); err != nil {
		return err
	}
	return s.writeQuote(w, r, id, http.StatusOK)
}

// versionReq・reasonReq・commentReq は状態を変える操作の本文。request_key（押し直しの識別子）も受け取る（actionOnce）。
type versionReq struct {
	Version int `json:"version"`
	requestKeyReq
}

type reasonReq struct {
	Reason  string `json:"reason"`
	Version int    `json:"version"`
	requestKeyReq
}

type commentReq struct {
	Comment string `json:"comment"`
	requestKeyReq
}

type requestKeyReq struct {
	RequestKey string `json:"request_key"`
}

// handleConfirmQuote は承認を使わない設定のときに見積を確定する。
// 承認が必要な設定なら、サービス層が拒否する（承認前の確定禁止）。
func (s *Server) handleConfirmQuote(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	var req versionReq
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	if err := s.requireSalesRecord(r.Context(), salesscope.Quote, id, rbac.PermQuoteRead, rbac.PermQuoteUpdate); err != nil {
		return err
	}
	if err := requireVersion(req.Version); err != nil {
		return err
	}
	if _, err := s.actionOnce(r, req.RequestKey, "quote_confirm", id, func() error {
		return s.sales.ConfirmQuote(r.Context(), id, req.Version, salesActor(r))
	}); err != nil {
		return err
	}
	return s.writeQuote(w, r, id, http.StatusOK)
}

func (s *Server) handleSubmitQuote(w http.ResponseWriter, r *http.Request) error {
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
	if err := s.requireSalesRecord(r.Context(), salesscope.Quote, id, rbac.PermQuoteRead, rbac.PermQuoteUpdate); err != nil {
		return err
	}
	if _, err := s.actionOnce(r, req.RequestKey, "quote_submit", id, func() error {
		_, err := s.sales.SubmitQuote(r.Context(), id, req.Comment, salesActor(r))
		return err
	}); err != nil {
		return err
	}
	return s.writeQuote(w, r, id, http.StatusOK)
}

func (s *Server) handleMarkQuoteLost(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	var req reasonReq
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	if err := s.requireSalesRecord(r.Context(), salesscope.Quote, id, rbac.PermQuoteRead, rbac.PermQuoteUpdate); err != nil {
		return err
	}
	if err := requireVersion(req.Version); err != nil {
		return err
	}
	if _, err := s.actionOnce(r, req.RequestKey, "quote_lost", id, func() error {
		return s.sales.MarkQuoteLost(r.Context(), id, req.Reason, req.Version, salesActor(r))
	}); err != nil {
		return err
	}
	return s.writeQuote(w, r, id, http.StatusOK)
}

func (s *Server) handleReviseQuote(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	var req requestKeyReq
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	if err := s.requireSalesRecord(r.Context(), salesscope.Quote, id, rbac.PermQuoteRead); err != nil {
		return err
	}
	actor, err := s.salesActorWith(r, rbac.PermQuoteCreate, "")
	if err != nil {
		return err
	}
	newID, replay, err := s.sales.ReviseQuote(r.Context(), id, req.RequestKey, actor)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusCreated, map[string]any{"id": newID, "replay": replay})
	return nil
}

func (s *Server) handleDuplicateQuote(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	var req requestKeyReq
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	if err := s.requireSalesRecord(r.Context(), salesscope.Quote, id, rbac.PermQuoteRead); err != nil {
		return err
	}
	actor, err := s.salesActorWith(r, rbac.PermQuoteCreate, "")
	if err != nil {
		return err
	}
	newID, replay, err := s.sales.DuplicateQuote(r.Context(), id, req.RequestKey, actor)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusCreated, map[string]any{"id": newID, "replay": replay})
	return nil
}

type convertReq struct {
	RequestKey string `json:"request_key"`
	OrderedOn  string `json:"ordered_on"`
	DueOn      string `json:"due_on"`
}

func (s *Server) handleConvertQuote(w http.ResponseWriter, r *http.Request) error {
	if err := s.requireModule(r.Context(), modules.Order); err != nil {
		return err
	}
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	var req convertReq
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	if err := s.requireSalesRecord(r.Context(), salesscope.Quote, id, rbac.PermQuoteRead); err != nil {
		return err
	}
	actor, err := s.salesActorWith(r, rbac.PermOrderCreate, rbac.PermQuoteRead)
	if err != nil {
		return err
	}
	orderID, replay, err := s.sales.ConvertQuoteToOrder(r.Context(), id, sales.ConvertInput{
		RequestKey: req.RequestKey, OrderedOn: req.OrderedOn, DueOn: req.DueOn,
	}, actor)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusCreated, map[string]any{"order_id": orderID, "replay": replay})
	return nil
}

func (s *Server) handleQuoteDocument(format string) handlerFunc {
	return func(w http.ResponseWriter, r *http.Request) error {
		id, err := pathID(r, "id")
		if err != nil {
			return err
		}
		if err := s.requireSalesReadable(r.Context(), salesscope.Quote, id, rbac.PermQuoteRead, sales.TargetQuoteConfirm); err != nil {
			return err
		}
		doc, err := s.sales.QuoteDocument(r.Context(), id)
		if err != nil {
			return err
		}
		return s.writeDocument(w, r, doc, format, "quote", id)
	}
}

// handleExportQuotes は見積の一覧を出力する（一覧と同じ条件・同じ範囲）。
func (s *Server) handleExportQuotes(w http.ResponseWriter, r *http.Request) error {
	f, err := s.quoteFilter(r)
	if err != nil {
		return err
	}
	var rows [][]string
	for off := 0; off < maxExportRows; off += 500 {
		f.Limit, f.Offset = 500, off
		list, _, err := s.sales.ListQuotes(r.Context(), f)
		if err != nil {
			return err
		}
		for _, q := range list {
			rows = append(rows, []string{
				q.QuoteNo, formatDateForExport(q.QuotedOn), q.CustomerName, q.Subject, q.StatusLabel,
				yenCell(q.Subtotal), yenCell(q.Discount), yenCell(q.TaxTotal), yenCell(q.Total),
				q.StaffName, deptLabel(q.DepartmentName), formatDateForExport(q.ValidUntil), q.OrderNo,
			})
		}
		if len(list) < 500 {
			break
		}
	}
	return s.writeTableDownload(w, r, "見積一覧", export.Table{
		Name: "見積一覧", Title: "見積一覧",
		Headers: []string{"見積番号", "見積日", "お客様", "件名", "状態", "小計（税抜）", "値引き", "消費税", "合計（税込）",
			"担当者", "担当部署", "有効期限", "受注番号"},
		Rows:    rows,
		Numeric: []bool{false, false, false, false, false, true, true, true, true},
	})
}
