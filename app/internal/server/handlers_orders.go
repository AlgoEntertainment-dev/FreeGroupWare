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
// 受注
//
// 見てよい範囲（担当部署）は internal/salesscope で決める。範囲の外の受注は、
// ID を直接指定しても「見つかりません」とし、納品の登録・添付・操作も受け付けない。
// ---------------------------------------------------------------------------

type orderReq struct {
	RequestKey      string       `json:"request_key"`
	CustomerID      int64        `json:"customer_id"`
	ContactID       *int64       `json:"contact_id"`
	Subject         string       `json:"subject"`
	OrderedOn       string       `json:"ordered_on"`
	DueOn           string       `json:"due_on"`
	StaffEmployeeID *int64       `json:"staff_employee_id"`
	DepartmentID    optionalID   `json:"department_id"`
	Discount        string       `json:"discount"`
	Note            string       `json:"note"`
	Lines           []docLineReq `json:"lines"`
	Version         int          `json:"version"`
}

func (req orderReq) input(id int64) (sales.OrderInput, error) {
	lines, errs := parseDocLines(req.Lines)
	discount := parseMoneyField(req.Discount, "discount", "値引き", errs)
	if err := validation(errs); err != nil {
		return sales.OrderInput{}, err
	}
	return sales.OrderInput{
		ID: id, RequestKey: req.RequestKey, CustomerID: req.CustomerID, ContactID: req.ContactID,
		Subject: req.Subject, OrderedOn: req.OrderedOn, DueOn: req.DueOn,
		StaffEmployeeID: nonZero(req.StaffEmployeeID), DepartmentID: req.DepartmentID.Value, DepartmentSet: req.DepartmentID.Set,
		Discount: discount, Note: req.Note, Lines: lines, Version: req.Version,
	}, nil
}

var orderRules = map[string]actionRule{
	"add_delivery":   rule(modules.Delivery, rbac.PermDeliveryCreate),
	"create_invoice": rule(modules.Invoice, rbac.PermInvoiceCreate),
	"edit":           rule("", rbac.PermOrderUpdate),
	"cancel":         rule("", rbac.PermOrderCancel),
}

// writeOrder は、見る人に合わせた受注を返す。元の見積の番号・納品の一覧と進み具合・請求済みの金額・取引の流れは、
// その伝票を見てよいとき（見る権限があり、その機能を使っていて、担当部署の範囲に入るとき）だけ載せる（salesLinks）。
func (s *Server) writeOrder(w http.ResponseWriter, r *http.Request, id int64, status int) error {
	links, err := s.salesLinks(r.Context())
	if err != nil {
		return err
	}
	o, err := s.sales.OrderFor(r.Context(), id, links)
	if err != nil {
		return err
	}
	o.Actions = s.filterActions(r.Context(), o.Actions, orderRules)
	httpx.WriteJSON(w, status, o)
	return nil
}

// orderFilter は、一覧と出力で同じ条件・同じ範囲を使うための絞り込み条件を作る。
func (s *Server) orderFilter(r *http.Request) (sales.OrderFilter, error) {
	q := r.URL.Query()
	f := sales.OrderFilter{
		Status: q.Get("status"), Keyword: q.Get("q"), CustomerID: queryID(r, "customer_id"),
		DepartmentID: deptFilter(r), From: dateParam(r, "from"), To: dateParam(r, "to"), OnlyOpen: q.Get("open") == "1",
	}
	var err error
	if f.Sort, err = listSort(r, sales.OrderSort); err != nil {
		return f, err
	}
	if f.Access, err = s.salesAccess(r.Context(), rbac.PermOrderRead); err != nil {
		return f, err
	}
	// 元の見積の番号・納品の進み具合は、その伝票を見てよい行だけ（一覧と出力で同じ）
	links, err := s.salesLinks(r.Context())
	f.Links = &links
	return f, err
}

func (s *Server) handleListOrders(w http.ResponseWriter, r *http.Request) error {
	pq := readPage(r)
	f, err := s.orderFilter(r)
	if err != nil {
		return err
	}
	f.Limit, f.Offset = pq.limit(), pq.offset()
	list, total, err := s.sales.ListOrders(r.Context(), f)
	if err != nil {
		return err
	}
	writePage(w, list, total, pq)
	return nil
}

func (s *Server) handleGetOrder(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	if err := s.requireSalesRecord(r.Context(), salesscope.Order, id, rbac.PermOrderRead); err != nil {
		return err
	}
	return s.writeOrder(w, r, id, http.StatusOK)
}

func (s *Server) handleCreateOrder(w http.ResponseWriter, r *http.Request) error {
	var req orderReq
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	in, err := req.input(0)
	if err != nil {
		return err
	}
	actor, err := s.salesActorWith(r, rbac.PermOrderCreate, "")
	if err != nil {
		return err
	}
	id, replay, err := s.sales.CreateOrder(r.Context(), in, actor)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusCreated, map[string]any{"id": id, "replay": replay})
	return nil
}

func (s *Server) handleUpdateOrder(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	var req orderReq
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	in, err := req.input(id)
	if err != nil {
		return err
	}
	if err := s.requireSalesRecord(r.Context(), salesscope.Order, id, rbac.PermOrderRead, rbac.PermOrderUpdate); err != nil {
		return err
	}
	// 見られる範囲を確かめたあとで、版（読み込んだときの version）が送られているかを確かめる
	if err := requireVersion(req.Version); err != nil {
		return err
	}
	actor, err := s.salesActorWith(r, rbac.PermOrderUpdate, "")
	if err != nil {
		return err
	}
	if err := s.sales.UpdateOrder(r.Context(), in, actor); err != nil {
		return err
	}
	return s.writeOrder(w, r, id, http.StatusOK)
}

func (s *Server) handleCancelOrder(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	var req reasonReq
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	if err := s.requireSalesRecord(r.Context(), salesscope.Order, id, rbac.PermOrderRead, rbac.PermOrderCancel); err != nil {
		return err
	}
	if err := requireVersion(req.Version); err != nil {
		return err
	}
	if _, err := s.actionOnce(r, req.RequestKey, "order_cancel", id, func() error {
		return s.sales.CancelOrder(r.Context(), id, req.Reason, req.Version, salesActor(r))
	}); err != nil {
		return err
	}
	return s.writeOrder(w, r, id, http.StatusOK)
}

// handleExportOrders は受注の一覧を出力する（一覧と同じ条件・同じ範囲）。
func (s *Server) handleExportOrders(w http.ResponseWriter, r *http.Request) error {
	f, err := s.orderFilter(r)
	if err != nil {
		return err
	}
	var rows [][]string
	for off := 0; off < maxExportRows; off += 500 {
		f.Limit, f.Offset = 500, off
		list, _, err := s.sales.ListOrders(r.Context(), f)
		if err != nil {
			return err
		}
		for _, o := range list {
			rows = append(rows, []string{
				o.OrderNo, formatDateForExport(o.OrderedOn), o.CustomerName, o.Subject, o.StatusLabel,
				yenCell(o.Subtotal), yenCell(o.Discount), yenCell(o.TaxTotal), yenCell(o.Total),
				orderDeliveredCell(o), formatDateForExport(o.DueOn), o.StaffName, deptLabel(o.DepartmentName), o.SourceQuoteNo,
			})
		}
		if len(list) < 500 {
			break
		}
	}
	return s.writeTableDownload(w, r, "受注一覧", export.Table{
		Name: "受注一覧", Title: "受注一覧",
		Headers: []string{"受注番号", "受注日", "お客様", "件名", "状態", "小計（税抜）", "値引き", "消費税", "合計（税込）",
			"納品済み（税抜）", "納期", "担当者", "担当部署", "見積番号"},
		Rows:    rows,
		Numeric: []bool{false, false, false, false, false, true, true, true, true, true},
	})
}

// ---------------------------------------------------------------------------
// 納品
// ---------------------------------------------------------------------------

type deliveryLineReq struct {
	OrderLineID int64  `json:"order_line_id"`
	Quantity    string `json:"quantity"`
}

type deliveryReq struct {
	RequestKey  string            `json:"request_key"`
	OrderID     int64             `json:"order_id"`
	DeliveredOn string            `json:"delivered_on"`
	Note        string            `json:"note"`
	Lines       []deliveryLineReq `json:"lines"`
}

var deliveryRules = map[string]actionRule{
	"pdf":            rule("", rbac.PermDeliveryRead),
	"excel":          rule("", rbac.PermDeliveryRead),
	"create_invoice": rule(modules.Invoice, rbac.PermInvoiceCreate),
	"cancel":         rule("", rbac.PermDeliveryCancel),
}

func (s *Server) deliveryView(ctx context.Context, id int64) (*sales.Delivery, error) {
	d, err := s.sales.GetDelivery(ctx, id)
	if err != nil {
		return nil, err
	}
	// 納品書の内容の「関連する帳票」は、見る人が見られるものだけ。移行時点の固定は管理者だけに出す
	links, err := s.salesLinks(ctx)
	if err != nil {
		return nil, err
	}
	if err := sales.RedactFrozen(ctx, s.db.Read(), d.Frozen, links); err != nil {
		return nil, err
	}
	s.limitFreeze(ctx, d.Frozen, salesscope.Delivery, id, rbac.PermDeliveryRead, rbac.PermDeliveryCreate)
	d.Actions = s.filterActions(ctx, d.Actions, deliveryRules)
	return d, nil
}

// deliveryFilter は、一覧と出力で同じ条件・同じ範囲を使うための絞り込み条件を作る。
func (s *Server) deliveryFilter(r *http.Request) (sales.DeliveryFilter, error) {
	q := r.URL.Query()
	f := sales.DeliveryFilter{
		Status: q.Get("status"), Keyword: q.Get("q"), CustomerID: queryID(r, "customer_id"),
		OrderID: queryID(r, "order_id"), DepartmentID: deptFilter(r), From: dateParam(r, "from"), To: dateParam(r, "to"),
	}
	var err error
	if f.Sort, err = listSort(r, sales.DeliverySort); err != nil {
		return f, err
	}
	f.Access, err = s.salesAccess(r.Context(), rbac.PermDeliveryRead)
	return f, err
}

func (s *Server) handleListDeliveries(w http.ResponseWriter, r *http.Request) error {
	pq := readPage(r)
	f, err := s.deliveryFilter(r)
	if err != nil {
		return err
	}
	f.Limit, f.Offset = pq.limit(), pq.offset()
	list, total, err := s.sales.ListDeliveries(r.Context(), f)
	if err != nil {
		return err
	}
	writePage(w, list, total, pq)
	return nil
}

func (s *Server) handleGetDelivery(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	if err := s.requireSalesRecord(r.Context(), salesscope.Delivery, id, rbac.PermDeliveryRead); err != nil {
		return err
	}
	d, err := s.deliveryView(r.Context(), id)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, d)
	return nil
}

// handleCreateDelivery は受注の明細から納品を登録する（分納できる）。
// 見られない受注の納品は登録できない（サービス層が同じトランザクションの中で確かめる）。
func (s *Server) handleCreateDelivery(w http.ResponseWriter, r *http.Request) error {
	var req deliveryReq
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	errs := map[string]string{}
	lines := make([]sales.DeliveryLineInput, 0, len(req.Lines))
	for i, l := range req.Lines {
		qty, err := sales.ParseQuantity(l.Quantity)
		if err != nil {
			errs["lines"] = "数量を数字で入力してください（" + itoa(i+1) + " 行目）。"
			continue
		}
		lines = append(lines, sales.DeliveryLineInput{OrderLineID: l.OrderLineID, QuantityMilli: qty})
	}
	if err := validation(errs); err != nil {
		return err
	}
	actor, err := s.salesActorWith(r, rbac.PermDeliveryCreate, rbac.PermOrderRead)
	if err != nil {
		return err
	}
	id, replay, err := s.sales.CreateDelivery(r.Context(), sales.DeliveryInput{
		RequestKey: req.RequestKey, OrderID: req.OrderID, DeliveredOn: req.DeliveredOn, Note: req.Note, Lines: lines,
	}, actor)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusCreated, map[string]any{"id": id, "replay": replay})
	return nil
}

func (s *Server) handleCancelDelivery(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	var req reasonReq
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	if err := s.requireSalesRecord(r.Context(), salesscope.Delivery, id, rbac.PermDeliveryRead, rbac.PermDeliveryCancel); err != nil {
		return err
	}
	if err := requireVersion(req.Version); err != nil {
		return err
	}
	if _, err := s.actionOnce(r, req.RequestKey, "delivery_cancel", id, func() error {
		return s.sales.CancelDelivery(r.Context(), id, req.Reason, req.Version, salesActor(r))
	}); err != nil {
		return err
	}
	d, err := s.deliveryView(r.Context(), id)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, d)
	return nil
}

func (s *Server) handleDeliveryDocument(format string) handlerFunc {
	return func(w http.ResponseWriter, r *http.Request) error {
		id, err := pathID(r, "id")
		if err != nil {
			return err
		}
		if err := s.requireSalesRecord(r.Context(), salesscope.Delivery, id, rbac.PermDeliveryRead); err != nil {
			return err
		}
		doc, err := s.sales.DeliveryDocument(r.Context(), id)
		if err != nil {
			return err
		}
		return s.writeDocument(w, r, doc, format, "delivery", id)
	}
}

// handleExportDeliveries は納品の一覧を出力する（一覧と同じ条件・同じ範囲）。
func (s *Server) handleExportDeliveries(w http.ResponseWriter, r *http.Request) error {
	f, err := s.deliveryFilter(r)
	if err != nil {
		return err
	}
	var rows [][]string
	for off := 0; off < maxExportRows; off += 500 {
		f.Limit, f.Offset = 500, off
		list, _, err := s.sales.ListDeliveries(r.Context(), f)
		if err != nil {
			return err
		}
		for _, d := range list {
			invoiced := "未請求"
			if d.Invoiced {
				invoiced = "請求済み"
			}
			rows = append(rows, []string{
				d.DeliveryNo, formatDateForExport(d.DeliveredOn), d.CustomerName, d.OrderNo, d.Subject, d.StatusLabel,
				yenCell(d.Subtotal), yenCell(d.TaxTotal), yenCell(d.Total), invoiced, deptLabel(d.DepartmentName),
			})
		}
		if len(list) < 500 {
			break
		}
	}
	return s.writeTableDownload(w, r, "納品一覧", export.Table{
		Name: "納品一覧", Title: "納品一覧",
		Headers: []string{"納品番号", "納品日", "お客様", "受注番号", "件名", "状態", "小計（税抜）", "消費税", "合計（税込）", "請求", "担当部署"},
		Rows:    rows,
		Numeric: []bool{false, false, false, false, false, false, true, true, true},
	})
}
