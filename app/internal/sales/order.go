package sales

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"gyomu/app/internal/audit"
	"gyomu/app/internal/numbering"
	"gyomu/app/internal/salesscope"
	"gyomu/app/internal/store"
	"gyomu/app/internal/timeutil"
)

// 受注の状態。
const (
	OrderOpen       = "open"
	OrderDelivering = "delivering"
	OrderDelivered  = "delivered"
	OrderClosed     = "closed"
	OrderCancelled  = "cancelled"
)

// OrderStatusLabel は受注の状態の表示名を返す。
func OrderStatusLabel(s string) string {
	switch s {
	case OrderOpen:
		return "受注済み（未納品）"
	case OrderDelivering:
		return "一部納品済み"
	case OrderDelivered:
		return "納品完了"
	case OrderClosed:
		return "完了"
	case OrderCancelled:
		return "取消"
	default:
		return s
	}
}

// DeliverySummary は受注の画面に出す納品の一覧の 1 行。
type DeliverySummary struct {
	ID          int64  `json:"id"`
	DeliveryNo  string `json:"delivery_no"`
	DeliveredOn string `json:"delivered_on"`
	Status      string `json:"status"`
	StatusLabel string `json:"status_label"`
	Total       int64  `json:"total"`
	Invoiced    bool   `json:"invoiced"`
}

// Order は受注。
type Order struct {
	ID            int64  `json:"id"`
	OrderNo       string `json:"order_no"`
	CustomerID    int64  `json:"customer_id"`
	CustomerName  string `json:"customer_name"`
	ContactID     *int64 `json:"contact_id"`
	ContactName   string `json:"contact_name"`
	Subject       string `json:"subject"`
	OrderedOn     string `json:"ordered_on"`
	DueOn         string `json:"due_on"`
	Status        string `json:"status"`
	StatusLabel   string `json:"status_label"`
	SourceQuoteID *int64 `json:"source_quote_id"`
	SourceQuoteNo string `json:"source_quote_no"`
	// SourceQuoteHidden は、元の見積があるが、見る人がその見積を見てよくないため source_quote_id・source_quote_no を空にしたこと
	SourceQuoteHidden bool   `json:"source_quote_hidden"`
	StaffEmployeeID   *int64 `json:"staff_employee_id"`
	StaffName         string `json:"staff_name"`
	DepartmentID      *int64 `json:"department_id"`
	DepartmentName    string `json:"department_name"`
	Subtotal          int64  `json:"subtotal"`
	Discount          int64  `json:"discount"`
	TaxTotal          int64  `json:"tax_total"`
	Total             int64  `json:"total"`
	Note              string `json:"note"`
	CancelledAt       string `json:"cancelled_at"`
	CancelReason      string `json:"cancel_reason"`
	CreatedAt         string `json:"created_at"`
	UpdatedAt         string `json:"updated_at"`
	Version           int    `json:"version"`
	DeliveredAmount   int64  `json:"delivered_amount"`
	DeliveredPercent  int    `json:"delivered_percent"`
	// DeliveryHidden は、見る人が納品を見てよくないため、納品の一覧・納品済みの金額・進み具合を空にしたこと
	DeliveryHidden bool  `json:"delivery_hidden"`
	InvoicedAmount int64 `json:"invoiced_amount"`
	// InvoiceHidden は、見る人が請求書を見てよくないため、請求済みの金額を空にしたこと（詳細だけ。一覧では請求済みの金額を出さない）
	InvoiceHidden       bool              `json:"invoice_hidden"`
	UninvoicedDelivered bool              `json:"uninvoiced_delivered"`
	HasRemaining        bool              `json:"has_remaining"`
	Lines               []DocLine         `json:"lines"`
	TaxRows             []TaxRow          `json:"tax_rows"`
	Deliveries          []DeliverySummary `json:"deliveries"`
	// Acks は、この受注で発行した受注書・注文請書（旧版・取り消した版を含む。新しい順ではなく版の順）
	Acks    []OrderAckSummary `json:"acks"`
	Flow    []FlowStage       `json:"flow"`
	Actions []Action          `json:"actions"`
}

// OrderFilter は受注一覧の絞り込み条件。
type OrderFilter struct {
	Status     string
	Keyword    string
	CustomerID int64
	// DepartmentID は担当部署での絞り込み（0 は指定なし、-1 は全社共通だけ）
	DepartmentID int64
	From         string
	To           string
	OnlyOpen     bool
	Limit        int
	Offset       int
	// Sort は並べ替えの指定（OrderSort の項目。ゼロ値はいつもの並び順）
	Sort SortSpec
	// Access は見られる範囲（ゼロ値は何も返さない）
	Access salesscope.Access
	// Links は、一覧に載せる元の見積の番号・ID（Quote を使う）と納品の進み具合（Delivery を使う）を見てよい範囲。
	// 範囲の外の見積は source_quote_id を null・source_quote_no を空にして source_quote_hidden を true にする。
	// 納品を見てよくない・その受注の納品が 1 件でも範囲の外なら、delivered_amount・delivered_percent を 0 にして
	// delivery_hidden を true にする。nil なら限らない（業務の内部処理・テスト用。画面へ返すときは必ず渡す）
	Links *LinkAccess
}

// OrderInput は受注の作成・変更の入力。
type OrderInput struct {
	ID              int64
	RequestKey      string
	CustomerID      int64
	ContactID       *int64
	Subject         string
	OrderedOn       string
	DueOn           string
	StaffEmployeeID *int64
	// DepartmentID は担当部署（nil は全社共通）。DepartmentSet が false なら、
	// 登録では担当者・操作した人の部署を使い、変更では今の担当部署のままにする
	DepartmentID  *int64
	DepartmentSet bool
	Discount      int64
	Note          string
	Lines         []DocLine
	Version       int
}

// ListOrders は受注の一覧を返す。
func (s *Service) ListOrders(ctx context.Context, f OrderFilter) ([]Order, int, error) {
	scope, scopeArgs := f.Access.Clause(salesscope.Order, "so")
	where := []string{"so.deleted_at IS NULL", scope}
	args := append([]any{}, scopeArgs...)
	switch {
	case f.DepartmentID > 0:
		where = append(where, "so.department_id = ?")
		args = append(args, f.DepartmentID)
	case f.DepartmentID < 0:
		where = append(where, "so.department_id IS NULL")
	}
	if f.Status != "" {
		where = append(where, "so.status = ?")
		args = append(args, f.Status)
	}
	if f.OnlyOpen {
		where = append(where, "so.status IN ('open','delivering')")
	}
	if f.CustomerID > 0 {
		where = append(where, "so.customer_id = ?")
		args = append(args, f.CustomerID)
	}
	if kw := strings.TrimSpace(f.Keyword); kw != "" {
		where = append(where, "(so.order_no LIKE ? OR so.subject LIKE ? OR c.name LIKE ? OR c.name_kana LIKE ?)")
		like := "%" + kw + "%"
		args = append(args, like, like, like, like)
	}
	if f.From != "" {
		where = append(where, "so.ordered_on >= ?")
		args = append(args, f.From)
	}
	if f.To != "" {
		where = append(where, "so.ordered_on <= ?")
		args = append(args, f.To)
	}
	clause := strings.Join(where, " AND ")

	q := s.db.Read()
	var total int
	if err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM sales_order so JOIN customer c ON c.id = so.customer_id WHERE `+clause,
		args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	limit, offset := normalizePage(f.Limit, f.Offset)

	// 元の見積の番号・ID は見積を見てよい行だけ、納品の進み具合は納品を見てよく、その受注の納品がすべて範囲に入る行だけ（f.Links）
	quoteVis, quoteArgs := "1", []any(nil)
	delivVis, delivArgs := "1", []any(nil)
	if f.Links != nil {
		qc, qa := f.Links.Quote.Clause(salesscope.Quote, "lq")
		quoteVis = "(so.source_quote_id IS NULL OR EXISTS (SELECT 1 FROM quote lq WHERE lq.id = so.source_quote_id AND lq.deleted_at IS NULL AND " + qc + "))"
		quoteArgs = qa
		delivVis = "0"
		if f.Links.Delivery.Granted() {
			dc, da := f.Links.Delivery.Clause(salesscope.Delivery, "ld")
			delivVis = "NOT EXISTS (SELECT 1 FROM delivery ld WHERE ld.order_id = so.id AND ld.deleted_at IS NULL AND NOT (" + dc + "))"
			delivArgs = da
		}
	}
	selArgs := append(append([]any{}, quoteArgs...), delivArgs...)

	rows, err := q.QueryContext(ctx, `
        SELECT so.id, so.order_no, so.customer_id, c.name, so.subject, so.ordered_on, COALESCE(so.due_on, ''),
               so.status, so.source_quote_id, COALESCE(qt.quote_no, ''),
               so.staff_employee_id, COALESCE(e.last_name || ' ' || e.first_name, ''),
               so.department_id, COALESCE(dp.name, ''),
               so.subtotal, so.discount, so.tax_total, so.total, so.version,
               (SELECT COALESCE(SUM(d.subtotal), 0) FROM delivery d
                WHERE d.order_id = so.id AND d.status = 'issued' AND d.deleted_at IS NULL),
               `+quoteVis+`, `+delivVis+`
        FROM sales_order so
        JOIN customer c ON c.id = so.customer_id
        LEFT JOIN quote qt ON qt.id = so.source_quote_id
        LEFT JOIN employee e ON e.id = so.staff_employee_id
        LEFT JOIN department dp ON dp.id = so.department_id
        WHERE `+clause+`
        ORDER BY `+OrderSort.OrderBy(f.Sort)+`
        LIMIT ? OFFSET ?`, append(append(selArgs, args...), limit, offset)...)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = rows.Close() }()

	list := []Order{}
	for rows.Next() {
		var o Order
		var quoteOK, delivOK bool
		if err := rows.Scan(&o.ID, &o.OrderNo, &o.CustomerID, &o.CustomerName, &o.Subject, &o.OrderedOn, &o.DueOn,
			&o.Status, &o.SourceQuoteID, &o.SourceQuoteNo, &o.StaffEmployeeID, &o.StaffName,
			&o.DepartmentID, &o.DepartmentName,
			&o.Subtotal, &o.Discount, &o.TaxTotal, &o.Total, &o.Version, &o.DeliveredAmount, &quoteOK, &delivOK); err != nil {
			return nil, 0, err
		}
		o.StatusLabel = OrderStatusLabel(o.Status)
		o.DeliveredPercent = pct(o.DeliveredAmount, o.Subtotal)
		if !quoteOK && o.SourceQuoteID != nil {
			o.SourceQuoteID, o.SourceQuoteNo, o.SourceQuoteHidden = nil, "", true
		}
		if !delivOK {
			o.DeliveredAmount, o.DeliveredPercent, o.DeliveryHidden = 0, 0, true
		}
		list = append(list, o)
	}
	return list, total, rows.Err()
}

// GetOrder は受注を明細・納品・次にできる操作つきで返す。
func (s *Service) GetOrder(ctx context.Context, id int64) (*Order, error) {
	q := s.db.Read()
	var o Order
	err := q.QueryRowContext(ctx, `
        SELECT so.id, so.order_no, so.customer_id, c.name, so.contact_id, COALESCE(cc.name, ''),
               so.subject, so.ordered_on, COALESCE(so.due_on, ''), so.status,
               so.source_quote_id, COALESCE(qt.quote_no, ''),
               so.staff_employee_id, COALESCE(e.last_name || ' ' || e.first_name, ''),
               so.department_id, COALESCE(dp.name, ''),
               so.subtotal, so.discount, so.tax_total, so.total, so.note,
               COALESCE(so.cancelled_at, ''), so.cancel_reason, so.created_at, so.updated_at, so.version
        FROM sales_order so
        JOIN customer c ON c.id = so.customer_id
        LEFT JOIN customer_contact cc ON cc.id = so.contact_id
        LEFT JOIN quote qt ON qt.id = so.source_quote_id
        LEFT JOIN employee e ON e.id = so.staff_employee_id
        LEFT JOIN department dp ON dp.id = so.department_id
        WHERE so.id = ? AND so.deleted_at IS NULL`, id).
		Scan(&o.ID, &o.OrderNo, &o.CustomerID, &o.CustomerName, &o.ContactID, &o.ContactName,
			&o.Subject, &o.OrderedOn, &o.DueOn, &o.Status, &o.SourceQuoteID, &o.SourceQuoteNo,
			&o.StaffEmployeeID, &o.StaffName, &o.DepartmentID, &o.DepartmentName,
			&o.Subtotal, &o.Discount, &o.TaxTotal, &o.Total, &o.Note,
			&o.CancelledAt, &o.CancelReason, &o.CreatedAt, &o.UpdatedAt, &o.Version)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, store.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	o.StatusLabel = OrderStatusLabel(o.Status)

	if o.Lines, err = LoadOrderLines(ctx, q, id); err != nil {
		return nil, err
	}
	for _, l := range o.Lines {
		if l.DeliveredMilli < l.QuantityMilli {
			o.HasRemaining = true
		}
	}
	if o.TaxRows, err = LoadTaxSummary(ctx, q, "order", id); err != nil {
		return nil, err
	}

	o.Deliveries = []DeliverySummary{}
	drows, err := q.QueryContext(ctx, `
        SELECT d.id, d.delivery_no, d.delivered_on, d.status, d.total,
               EXISTS (SELECT 1 FROM delivery_line dl WHERE dl.delivery_id = d.id AND dl.invoiced = 1)
        FROM delivery d WHERE d.order_id = ? AND d.deleted_at IS NULL
        ORDER BY d.delivered_on, d.id`, id)
	if err != nil {
		return nil, err
	}
	for drows.Next() {
		var ds DeliverySummary
		if err := drows.Scan(&ds.ID, &ds.DeliveryNo, &ds.DeliveredOn, &ds.Status, &ds.Total, &ds.Invoiced); err != nil {
			_ = drows.Close()
			return nil, err
		}
		ds.StatusLabel = DeliveryStatusLabel(ds.Status)
		if ds.Status == DeliveryIssued {
			o.DeliveredAmount += 0 // 金額は下で税抜の合計を取る
		}
		o.Deliveries = append(o.Deliveries, ds)
	}
	_ = drows.Close()
	if err := drows.Err(); err != nil {
		return nil, err
	}

	_ = q.QueryRowContext(ctx, `SELECT COALESCE(SUM(subtotal), 0) FROM delivery
        WHERE order_id = ? AND status = 'issued' AND deleted_at IS NULL`, id).Scan(&o.DeliveredAmount)
	_ = q.QueryRowContext(ctx, `
        SELECT COALESCE(SUM(il.amount), 0) FROM invoice_line il
        JOIN invoice i ON i.id = il.invoice_id
        WHERE il.order_id = ? AND i.status <> 'cancelled' AND i.deleted_at IS NULL`, id).Scan(&o.InvoicedAmount)
	var uninvoiced int
	_ = q.QueryRowContext(ctx, `
        SELECT COUNT(*) FROM delivery_line dl JOIN delivery d ON d.id = dl.delivery_id
        WHERE d.order_id = ? AND d.status = 'issued' AND d.deleted_at IS NULL AND dl.invoiced = 0`, id).Scan(&uninvoiced)
	o.UninvoicedDelivered = uninvoiced > 0
	o.DeliveredPercent = pct(o.DeliveredAmount, o.Subtotal)
	if o.Acks, err = OrderAcksOfOrder(ctx, q, id); err != nil {
		return nil, err
	}

	// 業務の内部で使う全部の情報。画面へ返すときは OrderFor で、見る人に合わせて出し分ける
	o.Flow = s.orderFlow(ctx, id, fullFlowView())
	o.Actions = orderActions(o)
	return &o, nil
}

func validateOrder(in OrderInput) error {
	errs := map[string]string{}
	if in.CustomerID <= 0 {
		errs["customer_id"] = "お客様を選んでください。"
	}
	if strings.TrimSpace(in.Subject) == "" {
		errs["subject"] = "件名を入力してください。"
	}
	if !isDate(in.OrderedOn) {
		errs["ordered_on"] = "受注日を入力してください。"
	}
	if in.DueOn != "" && !isDate(in.DueOn) {
		errs["due_on"] = "納期の日付が正しくありません。"
	}
	if in.Discount < 0 {
		errs["discount"] = "値引きにマイナスは入力できません。"
	}
	for k, v := range ValidateLines(in.Lines) {
		errs[k] = v
	}
	if len(errs) > 0 {
		return invalid(errs)
	}
	return nil
}

// CreateOrder は見積を使わずに受注を登録する。
func (s *Service) CreateOrder(ctx context.Context, in OrderInput, actor Actor) (id int64, replay bool, err error) {
	if err := validateOrder(in); err != nil {
		return 0, false, err
	}
	comp := LoadCompany(ctx, s.db.Read())
	on, _ := parseDocDate(in.OrderedOn)

	err = s.db.Tx(ctx, func(tx *sql.Tx) error {
		if existing, ok, err := lookupRequestKey(ctx, tx, in.RequestKey, "sales_order", actor.UserID); err != nil {
			return err
		} else if ok {
			id, replay = existing, true
			return nil
		}
		if err := visibleCustomer(ctx, tx, actor.Guard.Customer, in.CustomerID); err != nil {
			return err
		}
		cname, err := customerName(ctx, tx, in.CustomerID)
		if err != nil {
			return err
		}
		if err := ensureContact(ctx, tx, in.CustomerID, in.ContactID); err != nil {
			return err
		}
		dept, err := resolveDepartment(ctx, tx, actor.Guard, in.DepartmentSet, in.DepartmentID, in.StaffEmployeeID, actor.UserID)
		if err != nil {
			return err
		}
		no, err := numbering.NextWithRetry(ctx, tx, numbering.CodeOrder, on, comp.FiscalStart)
		if err != nil {
			return err
		}
		lines := NormalizeLines(in.Lines)
		// 伝票全体の値引きは「値引き」の行にして持つ（納品・請求へ引き継ぐため）
		lines = NormalizeLines(append(lines, DiscountLines(lines, in.Discount, comp.Rounding, "値引き")...))
		t := Compute(ToTaxLines(lines), 0, comp.Rounding)
		now := timeutil.NowString()
		res, err := tx.ExecContext(ctx, `
            INSERT INTO sales_order
                (order_no, customer_id, contact_id, subject, ordered_on, due_on, status,
                 staff_employee_id, department_id, subtotal, discount, tax_total, total, note,
                 created_at, created_by, updated_at, updated_by)
            VALUES (?, ?, ?, ?, ?, ?, 'open', ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			no, in.CustomerID, normalizeContact(in.ContactID), strings.TrimSpace(in.Subject), in.OrderedOn,
			nullIfEmpty(in.DueOn), in.StaffEmployeeID, nullDept(dept), t.Subtotal, t.Discount, t.TaxTotal, t.Total, in.Note,
			now, actor.UserID, now, actor.UserID)
		if err != nil {
			return err
		}
		if id, err = res.LastInsertId(); err != nil {
			return err
		}
		if err := ReplaceOrderLines(ctx, tx, id, lines); err != nil {
			return err
		}
		if err := SaveTaxSummary(ctx, tx, "order", id, t.Rows); err != nil {
			return err
		}
		if err := saveRequestKey(ctx, tx, in.RequestKey, "sales_order", id, actor.UserID); err != nil {
			return err
		}
		return audit.Write(ctx, tx, actor.entry(audit.ActionCreate, "sales_order", id,
			fmt.Sprintf("受注 %s を登録しました（%s／%s）", no, cname, FormatYen(t.Total)), nil))
	})
	return id, replay, err
}

// UpdateOrder は受注の内容を変更する。納品済みの数量より減らすことはできない。
func (s *Service) UpdateOrder(ctx context.Context, in OrderInput, actor Actor) error {
	if err := validateOrder(in); err != nil {
		return err
	}
	if in.Discount > 0 {
		// 変更のたびに値引きの行が増えないよう、変更では伝票全体の値引きを受け付けない
		return invalid(map[string]string{"discount": "受注の値引きは、品名を「値引き」にして単価をマイナスにした行で入力してください。"})
	}
	comp := LoadCompany(ctx, s.db.Read())

	return s.db.Tx(ctx, func(tx *sql.Tx) error {
		var status, no string
		var version int
		err := tx.QueryRowContext(ctx, `SELECT status, version, order_no FROM sales_order WHERE id = ? AND deleted_at IS NULL`,
			in.ID).Scan(&status, &version, &no)
		if errors.Is(err, sql.ErrNoRows) {
			return store.ErrNotFound
		}
		if err != nil {
			return err
		}
		if status == OrderCancelled || status == OrderClosed {
			return stateError(CodeInvalidState, "この受注は変更できません（現在: "+OrderStatusLabel(status)+"）。", "")
		}
		if in.Version != 0 && in.Version != version {
			return store.ErrConflict
		}
		if err := visibleCustomer(ctx, tx, actor.Guard.Customer, in.CustomerID); err != nil {
			return err
		}
		if _, err := customerName(ctx, tx, in.CustomerID); err != nil {
			return err
		}
		if err := ensureContact(ctx, tx, in.CustomerID, in.ContactID); err != nil {
			return err
		}
		var dept *int64
		if in.DepartmentSet {
			if dept, err = resolveDepartment(ctx, tx, actor.Guard, true, in.DepartmentID, nil, actor.UserID); err != nil {
				return err
			}
		}
		lines := NormalizeLines(in.Lines)
		if err := ReplaceOrderLines(ctx, tx, in.ID, lines); err != nil {
			return err
		}
		t := Compute(ToTaxLines(lines), in.Discount, comp.Rounding)
		res, err := tx.ExecContext(ctx, `
            UPDATE sales_order SET customer_id = ?, contact_id = ?, subject = ?, ordered_on = ?, due_on = ?,
                staff_employee_id = ?, department_id = CASE WHEN ? THEN ? ELSE department_id END,
                subtotal = ?, discount = ?, tax_total = ?, total = ?, note = ?,
                updated_at = ?, updated_by = ?, version = version + 1
            WHERE id = ? AND version = ?`,
			in.CustomerID, normalizeContact(in.ContactID), strings.TrimSpace(in.Subject), in.OrderedOn,
			nullIfEmpty(in.DueOn), in.StaffEmployeeID, in.DepartmentSet, nullDept(dept),
			t.Subtotal, t.Discount, t.TaxTotal, t.Total, in.Note,
			timeutil.NowString(), actor.UserID, in.ID, version)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return store.ErrConflict
		}
		if err := SaveTaxSummary(ctx, tx, "order", in.ID, t.Rows); err != nil {
			return err
		}
		if err := recomputeOrderStatus(ctx, tx, in.ID); err != nil {
			return err
		}
		return audit.Write(ctx, tx, actor.entry(audit.ActionUpdate, "sales_order", in.ID,
			fmt.Sprintf("受注 %s を変更しました（%s）", no, FormatYen(t.Total)), nil))
	})
}

// CancelOrder は受注を取り消す。有効な納品があるときは取り消せない。
func (s *Service) CancelOrder(ctx context.Context, id int64, reason string, version int, actor Actor) error {
	if strings.TrimSpace(reason) == "" {
		return invalid(map[string]string{"reason": "取り消す理由を入力してください。あとから経緯が分かるようにするためです。"})
	}
	return s.db.Tx(ctx, func(tx *sql.Tx) error {
		var status, no string
		var v int
		err := tx.QueryRowContext(ctx, `SELECT status, version, order_no FROM sales_order WHERE id = ? AND deleted_at IS NULL`,
			id).Scan(&status, &v, &no)
		if errors.Is(err, sql.ErrNoRows) {
			return store.ErrNotFound
		}
		if err != nil {
			return err
		}
		if status == OrderCancelled {
			return stateError(CodeAlreadyCancelled, "この受注はすでに取り消されています。", "")
		}
		if version != 0 && version != v {
			return store.ErrConflict
		}
		var dno string
		_ = tx.QueryRowContext(ctx, `SELECT delivery_no FROM delivery WHERE order_id = ? AND status = 'issued'
            AND deleted_at IS NULL ORDER BY id LIMIT 1`, id).Scan(&dno)
		if dno != "" {
			return stateError(CodeHasDeliveries, "納品 "+dno+" が登録されているため、受注を取り消せません。",
				"先に納品を取り消してから、受注を取り消してください。")
		}
		now := timeutil.NowString()
		if _, err := tx.ExecContext(ctx, `
            UPDATE sales_order SET status = 'cancelled', cancelled_at = ?, cancel_reason = ?,
                updated_at = ?, updated_by = ?, version = version + 1
            WHERE id = ?`, now, strings.TrimSpace(reason), now, actor.UserID, id); err != nil {
			return err
		}
		return audit.Write(ctx, tx, actor.entry(audit.ActionUpdate, "sales_order", id,
			"受注 "+no+" を取り消しました", map[string]any{"reason": reason}))
	})
}

// recomputeOrderStatus は納品の状況から受注の状態を決め直す。
func recomputeOrderStatus(ctx context.Context, tx *sql.Tx, orderID int64) error {
	var status string
	var qty, delivered int64
	if err := tx.QueryRowContext(ctx, `
        SELECT so.status,
               COALESCE((SELECT SUM(quantity_milli) FROM order_line WHERE order_id = so.id), 0),
               COALESCE((SELECT SUM(delivered_milli) FROM order_line WHERE order_id = so.id), 0)
        FROM sales_order so WHERE so.id = ?`, orderID).Scan(&status, &qty, &delivered); err != nil {
		return err
	}
	if status == OrderCancelled || status == OrderClosed {
		return nil
	}
	next := OrderOpen
	if delivered > 0 {
		next = OrderDelivering
	}
	if qty > 0 && delivered >= qty {
		next = OrderDelivered
	}
	if next == status {
		return nil
	}
	_, err := tx.ExecContext(ctx, `UPDATE sales_order SET status = ?, updated_at = ?, version = version + 1 WHERE id = ?`,
		next, timeutil.NowString(), orderID)
	return err
}

// ---------------------------------------------------------------------------
// 納品
// ---------------------------------------------------------------------------

// 納品の状態。
const (
	DeliveryIssued    = "issued"
	DeliveryCancelled = "cancelled"
)

// DeliveryStatusLabel は納品の状態の表示名を返す。
func DeliveryStatusLabel(s string) string {
	switch s {
	case DeliveryIssued:
		return "納品済み"
	case DeliveryCancelled:
		return "取消"
	default:
		return s
	}
}

// Delivery は納品（納品書）。
type Delivery struct {
	ID           int64  `json:"id"`
	DeliveryNo   string `json:"delivery_no"`
	CustomerID   int64  `json:"customer_id"`
	CustomerName string `json:"customer_name"`
	OrderID      *int64 `json:"order_id"`
	OrderNo      string `json:"order_no"`
	Subject      string `json:"subject"`
	// DepartmentID は担当部署（受注の担当部署を引き継ぐ。nil は全社共通）
	DepartmentID   *int64    `json:"department_id"`
	DepartmentName string    `json:"department_name"`
	DeliveredOn    string    `json:"delivered_on"`
	Status         string    `json:"status"`
	StatusLabel    string    `json:"status_label"`
	Subtotal       int64     `json:"subtotal"`
	TaxTotal       int64     `json:"tax_total"`
	Total          int64     `json:"total"`
	Note           string    `json:"note"`
	CancelledAt    string    `json:"cancelled_at"`
	CancelReason   string    `json:"cancel_reason"`
	CreatedAt      string    `json:"created_at"`
	Version        int       `json:"version"`
	Invoiced       bool      `json:"invoiced"`
	InvoiceNos     []string  `json:"invoice_nos"`
	InvoiceIDs     []int64   `json:"invoice_ids"`
	Lines          []DocLine `json:"lines"`
	TaxRows        []TaxRow  `json:"tax_rows"`
	Actions        []Action  `json:"actions"`
	// Frozen は、納品書の内容（登録の時点で固定したもの・固定する前に登録したもの）
	Frozen *FrozenDocument `json:"frozen"`
}

// DeliveryFilter は納品一覧の絞り込み条件。
type DeliveryFilter struct {
	Status     string
	Keyword    string
	CustomerID int64
	OrderID    int64
	// DepartmentID は担当部署での絞り込み（0 は指定なし、-1 は全社共通だけ）
	DepartmentID int64
	From         string
	To           string
	Limit        int
	Offset       int
	// Sort は並べ替えの指定（DeliverySort の項目。ゼロ値はいつもの並び順）
	Sort SortSpec
	// Access は見られる範囲（ゼロ値は何も返さない）
	Access salesscope.Access
}

// DeliveryLineInput は納品する明細と数量。
type DeliveryLineInput struct {
	OrderLineID   int64 `json:"order_line_id"`
	QuantityMilli int64 `json:"quantity_milli"`
}

// DeliveryInput は納品の登録の入力。
type DeliveryInput struct {
	RequestKey  string
	OrderID     int64
	DeliveredOn string
	Note        string
	Lines       []DeliveryLineInput
}

// ListDeliveries は納品の一覧を返す。
func (s *Service) ListDeliveries(ctx context.Context, f DeliveryFilter) ([]Delivery, int, error) {
	scope, scopeArgs := f.Access.Clause(salesscope.Delivery, "d")
	where := []string{"d.deleted_at IS NULL", scope}
	args := append([]any{}, scopeArgs...)
	switch {
	case f.DepartmentID > 0:
		where = append(where, "d.department_id = ?")
		args = append(args, f.DepartmentID)
	case f.DepartmentID < 0:
		where = append(where, "d.department_id IS NULL")
	}
	if f.Status != "" {
		where = append(where, "d.status = ?")
		args = append(args, f.Status)
	}
	if f.CustomerID > 0 {
		where = append(where, "d.customer_id = ?")
		args = append(args, f.CustomerID)
	}
	if f.OrderID > 0 {
		where = append(where, "d.order_id = ?")
		args = append(args, f.OrderID)
	}
	if kw := strings.TrimSpace(f.Keyword); kw != "" {
		where = append(where, "(d.delivery_no LIKE ? OR c.name LIKE ? OR COALESCE(so.subject, '') LIKE ?)")
		like := "%" + kw + "%"
		args = append(args, like, like, like)
	}
	if f.From != "" {
		where = append(where, "d.delivered_on >= ?")
		args = append(args, f.From)
	}
	if f.To != "" {
		where = append(where, "d.delivered_on <= ?")
		args = append(args, f.To)
	}
	clause := strings.Join(where, " AND ")

	q := s.db.Read()
	var total int
	if err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM delivery d JOIN customer c ON c.id = d.customer_id
        LEFT JOIN sales_order so ON so.id = d.order_id WHERE `+clause, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	limit, offset := normalizePage(f.Limit, f.Offset)
	rows, err := q.QueryContext(ctx, `
        SELECT d.id, d.delivery_no, d.customer_id, c.name, d.order_id, COALESCE(so.order_no, ''),
               COALESCE(so.subject, ''), d.department_id, COALESCE(dp.name, ''),
               d.delivered_on, d.status, d.subtotal, d.tax_total, d.total, d.version,
               EXISTS (SELECT 1 FROM delivery_line dl WHERE dl.delivery_id = d.id AND dl.invoiced = 1)
        FROM delivery d
        JOIN customer c ON c.id = d.customer_id
        LEFT JOIN sales_order so ON so.id = d.order_id
        LEFT JOIN department dp ON dp.id = d.department_id
        WHERE `+clause+`
        ORDER BY `+DeliverySort.OrderBy(f.Sort)+`
        LIMIT ? OFFSET ?`, append(args, limit, offset)...)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = rows.Close() }()

	list := []Delivery{}
	for rows.Next() {
		var d Delivery
		if err := rows.Scan(&d.ID, &d.DeliveryNo, &d.CustomerID, &d.CustomerName, &d.OrderID, &d.OrderNo,
			&d.Subject, &d.DepartmentID, &d.DepartmentName,
			&d.DeliveredOn, &d.Status, &d.Subtotal, &d.TaxTotal, &d.Total, &d.Version, &d.Invoiced); err != nil {
			return nil, 0, err
		}
		d.StatusLabel = DeliveryStatusLabel(d.Status)
		list = append(list, d)
	}
	return list, total, rows.Err()
}

// GetDelivery は納品を明細つきで返す。
func (s *Service) GetDelivery(ctx context.Context, id int64) (*Delivery, error) {
	q := s.db.Read()
	var d Delivery
	err := q.QueryRowContext(ctx, `
        SELECT d.id, d.delivery_no, d.customer_id, c.name, d.order_id, COALESCE(so.order_no, ''),
               COALESCE(so.subject, ''), d.department_id, COALESCE(dp.name, ''),
               d.delivered_on, d.status, d.subtotal, d.tax_total, d.total, d.note,
               COALESCE(d.cancelled_at, ''), d.cancel_reason, d.created_at, d.version
        FROM delivery d
        JOIN customer c ON c.id = d.customer_id
        LEFT JOIN sales_order so ON so.id = d.order_id
        LEFT JOIN department dp ON dp.id = d.department_id
        WHERE d.id = ? AND d.deleted_at IS NULL`, id).
		Scan(&d.ID, &d.DeliveryNo, &d.CustomerID, &d.CustomerName, &d.OrderID, &d.OrderNo,
			&d.Subject, &d.DepartmentID, &d.DepartmentName,
			&d.DeliveredOn, &d.Status, &d.Subtotal, &d.TaxTotal, &d.Total, &d.Note,
			&d.CancelledAt, &d.CancelReason, &d.CreatedAt, &d.Version)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, store.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	d.StatusLabel = DeliveryStatusLabel(d.Status)
	if d.Lines, err = LoadDeliveryLines(ctx, q, id); err != nil {
		return nil, err
	}
	for _, l := range d.Lines {
		if l.Invoiced {
			d.Invoiced = true
		}
	}
	if d.TaxRows, err = LoadTaxSummary(ctx, q, "delivery", id); err != nil {
		return nil, err
	}

	d.InvoiceNos, d.InvoiceIDs = []string{}, []int64{}
	irows, err := q.QueryContext(ctx, `
        SELECT DISTINCT i.id, i.invoice_no FROM invoice i
        JOIN invoice_line il ON il.invoice_id = i.id
        JOIN delivery_line dl ON dl.id = il.delivery_line_id
        WHERE dl.delivery_id = ? AND i.status <> 'cancelled' AND i.deleted_at IS NULL
        ORDER BY i.id`, id)
	if err != nil {
		return nil, err
	}
	for irows.Next() {
		var iid int64
		var ino string
		if err := irows.Scan(&iid, &ino); err != nil {
			_ = irows.Close()
			return nil, err
		}
		d.InvoiceIDs = append(d.InvoiceIDs, iid)
		d.InvoiceNos = append(d.InvoiceNos, ino)
	}
	_ = irows.Close()
	if err := irows.Err(); err != nil {
		return nil, err
	}
	d.Actions = deliveryActions(d)
	// 納品書は登録した時点で発行済み。登録の時点で固定した内容で表示する（PDF・Excel と同じ中身）
	if d.Frozen, err = frozenView(ctx, q, DocDelivery, id, true); err != nil {
		return nil, err
	}
	if d.Frozen != nil {
		d.Frozen.Print = newPrintView(deliveryDocument(&d, d.Frozen.Snapshot, d.Frozen))
	}
	return &d, nil
}

// CreateDelivery は受注の明細から納品を登録する（分納できる）。
//
// 受注の残り数量を超える納品は拒否する。数量の確認と加算は同じトランザクションで行い、
// さらに DB のトリガでも「受注数量を超えない」ことを守る。
func (s *Service) CreateDelivery(ctx context.Context, in DeliveryInput, actor Actor) (id int64, replay bool, err error) {
	errs := map[string]string{}
	if in.OrderID <= 0 {
		errs["order_id"] = "どの受注の納品かを選んでください。"
	}
	if !isDate(in.DeliveredOn) {
		errs["delivered_on"] = "納品日を入力してください。"
	}
	count := 0
	for _, l := range in.Lines {
		if l.QuantityMilli < 0 {
			errs["lines"] = "数量にマイナスは入力できません。"
		}
		if l.QuantityMilli > 0 {
			count++
		}
	}
	if count == 0 {
		errs["lines"] = "納品する数量を 1 つ以上入力してください。"
	}
	if len(errs) > 0 {
		return 0, false, invalid(errs)
	}
	comp := LoadCompany(ctx, s.db.Read())
	on, _ := parseDocDate(in.DeliveredOn)

	err = s.db.Tx(ctx, func(tx *sql.Tx) error {
		if existing, ok, err := lookupRequestKey(ctx, tx, in.RequestKey, "delivery", actor.UserID); err != nil {
			return err
		} else if ok {
			id, replay = existing, true
			return nil
		}
		var status, orderNo string
		var customerID int64
		err := tx.QueryRowContext(ctx, `SELECT status, order_no, customer_id FROM sales_order WHERE id = ? AND deleted_at IS NULL`,
			in.OrderID).Scan(&status, &orderNo, &customerID)
		if errors.Is(err, sql.ErrNoRows) {
			return store.ErrNotFound
		}
		if err != nil {
			return err
		}
		// 見られない受注は「見つからない」と同じ扱い（ID を直接指定されても納品を登録しない）
		if ok, err := salesscope.CanSee(ctx, tx, salesscope.Order, in.OrderID, actor.Guard.Refs); err != nil {
			return err
		} else if !ok {
			return store.ErrNotFound
		}
		dept, err := salesscope.DepartmentOf(ctx, tx, salesscope.Order, in.OrderID)
		if err != nil {
			return err
		}
		if err := actor.Guard.checkDerived(dept, "納品"); err != nil {
			return err
		}
		if status == OrderCancelled || status == OrderClosed {
			return stateError(CodeInvalidState, "受注 "+orderNo+" は"+OrderStatusLabel(status)+"のため、納品を登録できません。", "")
		}

		seen := map[int64]bool{}
		var lines []DocLine
		for _, li := range in.Lines {
			if li.QuantityMilli == 0 {
				continue
			}
			if seen[li.OrderLineID] {
				return invalid(map[string]string{"lines": "同じ明細が 2 回指定されています。"})
			}
			seen[li.OrderLineID] = true

			var ol DocLine
			var qty, delivered int64
			err := tx.QueryRowContext(ctx, `
                SELECT id, item_name, spec, quantity_milli, unit, unit_price, tax_rate, delivered_milli, note
                FROM order_line WHERE id = ? AND order_id = ?`, li.OrderLineID, in.OrderID).
				Scan(&ol.ID, &ol.ItemName, &ol.Spec, &qty, &ol.Unit, &ol.UnitPrice, &ol.TaxRate, &delivered, &ol.Note)
			if errors.Is(err, sql.ErrNoRows) {
				return invalid(map[string]string{"lines": "受注の明細が見つかりません。画面を再読み込みしてください。"})
			}
			if err != nil {
				return err
			}
			remaining := qty - delivered
			if li.QuantityMilli > remaining {
				return stateError(CodeOverDelivery,
					fmt.Sprintf("「%s」の残りは %s%s です。それを超えて納品することはできません。",
						ol.ItemName, FormatQuantity(remaining), ol.Unit),
					"数量を残り以下にしてください。追加で納める場合は、先に受注の数量を増やしてください。")
			}
			// 版を条件に入れて加算する（同時に 2 人が納品しても超過しない）
			res, err := tx.ExecContext(ctx, `
                UPDATE order_line SET delivered_milli = delivered_milli + ?
                WHERE id = ? AND delivered_milli = ?`, li.QuantityMilli, ol.ID, delivered)
			if err != nil {
				return translateDBError(err)
			}
			if n, _ := res.RowsAffected(); n == 0 {
				return store.ErrConflict
			}
			olID := ol.ID
			lines = append(lines, DocLine{
				OrderLineID: &olID, ItemName: ol.ItemName, Spec: ol.Spec, QuantityMilli: li.QuantityMilli,
				Unit: ol.Unit, UnitPrice: ol.UnitPrice, TaxRate: ol.TaxRate,
			})
		}

		lines = NormalizeLines(lines)
		t := Compute(ToTaxLines(lines), 0, comp.Rounding)
		no, err := numbering.NextWithRetry(ctx, tx, numbering.CodeDelivery, on, comp.FiscalStart)
		if err != nil {
			return err
		}
		now := timeutil.NowString()
		res, err := tx.ExecContext(ctx, `
            INSERT INTO delivery
                (delivery_no, customer_id, order_id, department_id, delivered_on, status, subtotal, tax_total, total, note,
                 created_at, created_by, updated_at, updated_by)
            VALUES (?, ?, ?, ?, ?, 'issued', ?, ?, ?, ?, ?, ?, ?, ?)`,
			no, customerID, in.OrderID, nullDept(dept), in.DeliveredOn, t.Subtotal, t.TaxTotal, t.Total, in.Note,
			now, actor.UserID, now, actor.UserID)
		if err != nil {
			return err
		}
		if id, err = res.LastInsertId(); err != nil {
			return err
		}
		for _, l := range lines {
			if _, err := tx.ExecContext(ctx, `
                INSERT INTO delivery_line
                    (delivery_id, line_no, order_line_id, item_name, spec, quantity_milli, unit,
                     unit_price, tax_rate, amount, invoiced, note)
                VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 0, ?)`,
				id, l.LineNo, l.OrderLineID, l.ItemName, l.Spec, l.QuantityMilli, l.Unit,
				l.UnitPrice, l.TaxRate, l.Amount, l.Note); err != nil {
				return err
			}
		}
		if err := SaveTaxSummary(ctx, tx, "delivery", id, t.Rows); err != nil {
			return err
		}
		// 納品書は登録した時点で発行する。宛先・担当者・自社の情報・明細・金額を固定する
		if _, err := freezeIssued(ctx, tx, DocDelivery, id, actor.UserID, false); err != nil {
			return err
		}
		if err := recomputeOrderStatus(ctx, tx, in.OrderID); err != nil {
			return err
		}
		if err := saveRequestKey(ctx, tx, in.RequestKey, "delivery", id, actor.UserID); err != nil {
			return err
		}
		return audit.Write(ctx, tx, actor.entry(audit.ActionCreate, "delivery", id,
			fmt.Sprintf("受注 %s の納品 %s を登録しました（%s）", orderNo, no, FormatYen(t.Total)), nil))
	})
	return id, replay, err
}

// CancelDelivery は納品を取り消す。請求書に含まれている納品は取り消せない。
func (s *Service) CancelDelivery(ctx context.Context, id int64, reason string, version int, actor Actor) error {
	if strings.TrimSpace(reason) == "" {
		return invalid(map[string]string{"reason": "取り消す理由を入力してください。"})
	}
	return s.db.Tx(ctx, func(tx *sql.Tx) error {
		var status, no string
		var orderID sql.NullInt64
		var v int
		err := tx.QueryRowContext(ctx, `SELECT status, delivery_no, order_id, version FROM delivery WHERE id = ? AND deleted_at IS NULL`,
			id).Scan(&status, &no, &orderID, &v)
		if errors.Is(err, sql.ErrNoRows) {
			return store.ErrNotFound
		}
		if err != nil {
			return err
		}
		if status == DeliveryCancelled {
			return stateError(CodeAlreadyCancelled, "この納品はすでに取り消されています。", "")
		}
		if version != 0 && version != v {
			return store.ErrConflict
		}
		var ino string
		_ = tx.QueryRowContext(ctx, `
            SELECT i.invoice_no FROM invoice i
            JOIN invoice_line il ON il.invoice_id = i.id
            JOIN delivery_line dl ON dl.id = il.delivery_line_id
            WHERE dl.delivery_id = ? AND i.status <> 'cancelled' AND i.deleted_at IS NULL
            LIMIT 1`, id).Scan(&ino)
		if ino != "" {
			return stateError(CodeHasInvoice, "この納品は請求書 "+ino+" に含まれているため、取り消せません。",
				"先に請求書を取り消してから、納品を取り消してください。")
		}

		rows, err := tx.QueryContext(ctx, `SELECT order_line_id, quantity_milli FROM delivery_line
            WHERE delivery_id = ? AND order_line_id IS NOT NULL`, id)
		if err != nil {
			return err
		}
		type back struct{ lineID, qty int64 }
		var backs []back
		for rows.Next() {
			var b back
			if err := rows.Scan(&b.lineID, &b.qty); err != nil {
				_ = rows.Close()
				return err
			}
			backs = append(backs, b)
		}
		_ = rows.Close()
		for _, b := range backs {
			if _, err := tx.ExecContext(ctx, `UPDATE order_line SET delivered_milli = delivered_milli - ? WHERE id = ?`,
				b.qty, b.lineID); err != nil {
				return translateDBError(err)
			}
		}

		now := timeutil.NowString()
		if _, err := tx.ExecContext(ctx, `
            UPDATE delivery SET status = 'cancelled', cancelled_at = ?, cancel_reason = ?,
                updated_at = ?, updated_by = ?, version = version + 1
            WHERE id = ?`, now, strings.TrimSpace(reason), now, actor.UserID, id); err != nil {
			return err
		}
		if orderID.Valid {
			if err := recomputeOrderStatus(ctx, tx, orderID.Int64); err != nil {
				return err
			}
		}
		return audit.Write(ctx, tx, actor.entry(audit.ActionUpdate, "delivery", id,
			"納品 "+no+" を取り消しました", map[string]any{"reason": reason}))
	})
}
