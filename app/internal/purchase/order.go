package purchase

// 発注（作成 → 承認 → 発注書発行 → 完了／取消）。
//
// **承認は既存の仕組みを使う。**approval_target_type の 'purchase_order' が
// 有効なら、承認が終わるまで発注書を出せない。有効でなければ、その場で承認済みにする。

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"gyomu/app/internal/approval"
	"gyomu/app/internal/audit"
	"gyomu/app/internal/biz"
	"gyomu/app/internal/numbering"
	"gyomu/app/internal/sales"
	"gyomu/app/internal/store"
)

// TargetPurchaseOrder は発注の承認の種別（0096 で入れた approval_target_type）。
const TargetPurchaseOrder = "purchase_order"

// 発注の状態。
const (
	POdraft     = "draft"
	POpending   = "pending"
	POapproved  = "approved"
	POissued    = "issued"
	POclosed    = "closed"
	POcancelled = "cancelled"
)

var poStatusLabels = map[string]string{
	POdraft: "作成中", POpending: "承認待ち", POapproved: "承認済み",
	POissued: "発注済み", POclosed: "完了", POcancelled: "取消",
}

// POStatusLabel は発注の状態の表示名。
func POStatusLabel(s string) string {
	if v, ok := poStatusLabels[s]; ok {
		return v
	}
	return s
}

// Order は発注。
type Order struct {
	ID           int64  `json:"id"`
	OrderNo      string `json:"order_no"`
	SupplierID   int64  `json:"supplier_id"`
	SupplierName string `json:"supplier_name"`
	OrderedOn    string `json:"ordered_on"`
	DueOn        string `json:"due_on"`
	Status       string `json:"status"`
	StatusLabel  string `json:"status_label"`
	Subtotal     int64  `json:"subtotal"`
	TaxTotal     int64  `json:"tax_total"`
	Total        int64  `json:"total"`

	StaffEmployeeID *int64 `json:"staff_employee_id"`
	StaffName       string `json:"staff_name"`
	DepartmentID    *int64 `json:"department_id"`
	DepartmentName  string `json:"department_name"`
	ProjectID       *int64 `json:"project_id"`
	ProjectName     string `json:"project_name"`

	ShipTo string `json:"ship_to"`
	// SourceOrder* は、どの受注から起こした発注か（連携。たどれるようにするだけ）
	SourceOrderID      *int64  `json:"source_order_id"`
	SourceOrderNo      string  `json:"source_order_no"`
	SourceOrderSubject string  `json:"source_order_subject"`
	Note               string  `json:"note"`
	IssuedAt           *string `json:"issued_at"`
	IssueCount         int     `json:"issue_count"`
	CancelledAt        *string `json:"cancelled_at"`
	CancelReason       string  `json:"cancel_reason"`
	Version            int     `json:"version"`

	Lines []OrderLine `json:"lines,omitempty"`
	// ReceivedCount は検収済みの入荷の件数（取消できるかの判断に使う）
	ReceivedCount int `json:"received_count"`
	// OpenMilli は未入荷残のある明細数
	OpenLines int `json:"open_lines"`
	// ApprovalRequired は、この会社で発注に承認が要るか
	ApprovalRequired bool `json:"approval_required"`
	// Approval はいまの申請の様子（無ければ nil）
	Approval *ApprovalInfo  `json:"approval"`
	Log      []OrderLog     `json:"log,omitempty"`
	Receipts []ReceiptBrief `json:"receipts,omitempty"`
	// Purchases は、この発注から起票した仕入
	Purchases []PurchaseBrief `json:"purchases,omitempty"`
	// Issuer は発注書に刷る自社の情報（会社設定の権限が無くても発注書を出せるように、ここに入れる）
	Issuer *Issuer `json:"issuer,omitempty"`
	// SupplierInfo は発注書の宛先（そのときの住所などを見せる）
	SupplierInfo *Supplier `json:"supplier_info,omitempty"`
}

// Issuer は発注書に刷る自社の情報。
type Issuer struct {
	Name       string `json:"name"`
	PostalCode string `json:"postal_code"`
	Address    string `json:"address"`
	Phone      string `json:"phone"`
	Fax        string `json:"fax"`
	RegNo      string `json:"reg_no"`
	Rounding   string `json:"rounding"`
}

// OrderLine は発注の明細。
type OrderLine struct {
	ID            int64  `json:"id"`
	LineNo        int    `json:"line_no"`
	ItemID        *int64 `json:"item_id"`
	ItemCode      string `json:"item_code"`
	ItemName      string `json:"item_name"`
	Spec          string `json:"spec"`
	QuantityMilli int64  `json:"quantity_milli"`
	Unit          string `json:"unit"`
	UnitPrice     int64  `json:"unit_price"`
	TaxRate       int    `json:"tax_rate"`
	Amount        int64  `json:"amount"`
	AcceptedMilli int64  `json:"accepted_milli"`
	// RemainingMilli は未入荷残（頼んだ量 − 検収した量）
	RemainingMilli  int64  `json:"remaining_milli"`
	ExpenseCategory string `json:"expense_category"`
	// ProjectID / CostCategory は、案件の原価につなぐとき（連携。使わない会社では空）
	ProjectID    *int64 `json:"project_id"`
	ProjectName  string `json:"project_name,omitempty"`
	CostCategory string `json:"cost_category"`
	// SourceOrderLineID は、どの受注明細から起こした行か（**二重発注を数えるため**）
	SourceOrderLineID *int64 `json:"source_order_line_id"`
	Note              string `json:"note"`
}

// OrderLog は発注書の発行・取消の記録。
type OrderLog struct {
	Action     string `json:"action"`
	ActionName string `json:"action_name"`
	Reason     string `json:"reason"`
	ActedAt    string `json:"acted_at"`
	ActedBy    string `json:"acted_by"`
}

var logActionNames = map[string]string{
	"issue": "発注書を出した", "reissue": "発注書を出し直した",
	"cancel": "取り消した", "close": "完了にした", "reopen": "完了を戻した",
}

// ApprovalInfo は承認の様子（画面に出すぶんだけ）。
type ApprovalInfo struct {
	RequestID   int64  `json:"request_id"`
	Status      string `json:"status"`
	StatusLabel string `json:"status_label"`
	StepName    string `json:"step_name"`
	LastComment string `json:"last_comment"`
}

// ReceiptBrief は入荷の要約。
type ReceiptBrief struct {
	ID          int64  `json:"id"`
	ReceiptNo   string `json:"receipt_no"`
	ReceivedOn  string `json:"received_on"`
	Status      string `json:"status"`
	StatusLabel string `json:"status_label"`
	LineCount   int    `json:"line_count"`
}

// PurchaseBrief は仕入の要約。
type PurchaseBrief struct {
	ID          int64  `json:"id"`
	PurchaseNo  string `json:"purchase_no"`
	PurchasedOn string `json:"purchased_on"`
	Kind        string `json:"kind"`
	Status      string `json:"status"`
	StatusLabel string `json:"status_label"`
	Total       int64  `json:"total"`
}

// OrderInput は発注の入力。
type OrderInput struct {
	SupplierID      int64  `json:"supplier_id"`
	OrderedOn       string `json:"ordered_on"`
	DueOn           string `json:"due_on"`
	StaffEmployeeID *int64 `json:"staff_employee_id"`
	DepartmentID    *int64 `json:"department_id"`
	ProjectID       *int64 `json:"project_id"`
	ShipTo          string `json:"ship_to"`
	// SourceOrderID は、どの受注から起こした発注か（連携。たどれるようにするだけ）
	SourceOrderID *int64           `json:"source_order_id"`
	Note          string           `json:"note"`
	Lines         []OrderLineInput `json:"lines"`
	Version       int              `json:"version"`
}

// OrderLineInput は発注明細の入力。
type OrderLineInput struct {
	ItemID          *int64 `json:"item_id"`
	ItemName        string `json:"item_name"`
	Spec            string `json:"spec"`
	QuantityMilli   int64  `json:"quantity_milli"`
	Unit            string `json:"unit"`
	UnitPrice       int64  `json:"unit_price"`
	TaxRate         int    `json:"tax_rate"`
	ExpenseCategory string `json:"expense_category"`
	// ProjectID / CostCategory は、案件の原価につなぐとき（連携。使わない会社では空）
	ProjectID    *int64 `json:"project_id"`
	ProjectName  string `json:"project_name,omitempty"`
	CostCategory string `json:"cost_category"`
	// SourceOrderLineID は、どの受注明細から起こした行か（**二重発注を数えるため**）
	SourceOrderLineID *int64 `json:"source_order_line_id"`
	Note              string `json:"note"`
}

// OrderFilter は発注の絞り込み。
type OrderFilter struct {
	Status     string
	SupplierID int64
	From       string
	To         string
	Keyword    string
	// OpenOnly は未入荷残のあるものだけ
	OpenOnly bool
	Limit    int
	Offset   int
}

// SetApproval は承認の仕組みを差し込む（server から）。
func (s *Service) SetApproval(e *approval.Engine) { s.approval = e }

func (s *Service) approvalRequired(ctx context.Context) bool {
	if s.approval == nil {
		return false
	}
	need, err := s.approval.IsRequired(ctx, TargetPurchaseOrder)
	return err == nil && need
}

// ListOrders は発注の一覧。
func (s *Service) ListOrders(ctx context.Context, f OrderFilter) ([]Order, error) {
	where := []string{"o.deleted_at IS NULL"}
	args := []any{}
	if f.Status != "" && f.Status != "all" {
		where = append(where, "o.status = ?")
		args = append(args, f.Status)
	}
	if f.SupplierID > 0 {
		where = append(where, "o.supplier_id = ?")
		args = append(args, f.SupplierID)
	}
	if f.From != "" {
		where = append(where, "o.ordered_on >= ?")
		args = append(args, f.From)
	}
	if f.To != "" {
		where = append(where, "o.ordered_on <= ?")
		args = append(args, f.To)
	}
	if kw := strings.TrimSpace(f.Keyword); kw != "" {
		where = append(where, `(o.order_no LIKE ? ESCAPE '\' OR sp.name LIKE ? ESCAPE '\' OR o.note LIKE ? ESCAPE '\'
            OR EXISTS (SELECT 1 FROM purchase_order_line l WHERE l.purchase_order_id = o.id AND l.item_name LIKE ? ESCAPE '\'))`)
		like := "%" + escapeLike(kw) + "%"
		args = append(args, like, like, like, like)
	}
	if f.OpenOnly {
		where = append(where, `o.status IN ('approved','issued') AND EXISTS (
            SELECT 1 FROM purchase_order_line l
             WHERE l.purchase_order_id = o.id AND l.accepted_milli < l.quantity_milli)`)
	}
	limit := f.Limit
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := s.db.Read().QueryContext(ctx, `
        SELECT o.id, o.order_no, o.supplier_id, sp.name, o.ordered_on, COALESCE(o.due_on,''),
               o.status, o.subtotal, o.tax_total, o.total,
               o.staff_employee_id, COALESCE(e.last_name || ' ' || e.first_name,''),
               o.department_id, COALESCE(d.name,''), o.project_id, COALESCE(pj.name,''),
               o.ship_to, o.note, o.issued_at, o.issue_count, o.cancelled_at, o.cancel_reason, o.version,
               o.source_order_id, COALESCE(so.order_no,''), COALESCE(so.subject,''),
               (SELECT COUNT(*) FROM goods_receipt g WHERE g.purchase_order_id = o.id AND g.status = 'confirmed'),
               (SELECT COUNT(*) FROM purchase_order_line l WHERE l.purchase_order_id = o.id AND l.accepted_milli < l.quantity_milli)
          FROM purchase_order o
          JOIN supplier sp ON sp.id = o.supplier_id
          LEFT JOIN employee e ON e.id = o.staff_employee_id
          LEFT JOIN department d ON d.id = o.department_id
          LEFT JOIN project pj ON pj.id = o.project_id
          LEFT JOIN sales_order so ON so.id = o.source_order_id
         WHERE `+strings.Join(where, " AND ")+`
         ORDER BY o.ordered_on DESC, o.id DESC LIMIT ? OFFSET ?`,
		append(args, limit, f.Offset)...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	list := []Order{}
	for rows.Next() {
		o, err := scanOrder(rows)
		if err != nil {
			return nil, err
		}
		list = append(list, o)
	}
	return list, rows.Err()
}

func scanOrder(row scanner) (Order, error) {
	var o Order
	err := row.Scan(&o.ID, &o.OrderNo, &o.SupplierID, &o.SupplierName, &o.OrderedOn, &o.DueOn,
		&o.Status, &o.Subtotal, &o.TaxTotal, &o.Total,
		&o.StaffEmployeeID, &o.StaffName, &o.DepartmentID, &o.DepartmentName,
		&o.ProjectID, &o.ProjectName, &o.ShipTo, &o.Note, &o.IssuedAt, &o.IssueCount,
		&o.CancelledAt, &o.CancelReason, &o.Version,
		&o.SourceOrderID, &o.SourceOrderNo, &o.SourceOrderSubject,
		&o.ReceivedCount, &o.OpenLines)
	o.StatusLabel = POStatusLabel(o.Status)
	return o, err
}

// GetOrder は発注 1 件（明細・記録・入荷・仕入つき）。
func (s *Service) GetOrder(ctx context.Context, id int64) (*Order, error) {
	row := s.db.Read().QueryRowContext(ctx, `
        SELECT o.id, o.order_no, o.supplier_id, sp.name, o.ordered_on, COALESCE(o.due_on,''),
               o.status, o.subtotal, o.tax_total, o.total,
               o.staff_employee_id, COALESCE(e.last_name || ' ' || e.first_name,''),
               o.department_id, COALESCE(d.name,''), o.project_id, COALESCE(pj.name,''),
               o.ship_to, o.note, o.issued_at, o.issue_count, o.cancelled_at, o.cancel_reason, o.version,
               o.source_order_id, COALESCE(so.order_no,''), COALESCE(so.subject,''),
               (SELECT COUNT(*) FROM goods_receipt g WHERE g.purchase_order_id = o.id AND g.status = 'confirmed'),
               (SELECT COUNT(*) FROM purchase_order_line l WHERE l.purchase_order_id = o.id AND l.accepted_milli < l.quantity_milli)
          FROM purchase_order o
          JOIN supplier sp ON sp.id = o.supplier_id
          LEFT JOIN employee e ON e.id = o.staff_employee_id
          LEFT JOIN department d ON d.id = o.department_id
          LEFT JOIN project pj ON pj.id = o.project_id
          LEFT JOIN sales_order so ON so.id = o.source_order_id
         WHERE o.id = ? AND o.deleted_at IS NULL`, id)
	o, err := scanOrder(row)
	if err != nil {
		return nil, err
	}
	if o.Lines, err = s.orderLines(ctx, s.db.Read(), id); err != nil {
		return nil, err
	}
	o.ApprovalRequired = s.approvalRequired(ctx)
	o.Approval = s.approvalInfo(ctx, id)

	logs, err := s.db.Read().QueryContext(ctx, `
        SELECT l.action, l.reason, l.acted_at, COALESCE(u.login_id,'')
          FROM purchase_order_log l LEFT JOIN app_user u ON u.id = l.acted_by
         WHERE l.purchase_order_id = ? ORDER BY l.id DESC`, id)
	if err != nil {
		return nil, err
	}
	o.Log = []OrderLog{}
	for logs.Next() {
		var g OrderLog
		if err := logs.Scan(&g.Action, &g.Reason, &g.ActedAt, &g.ActedBy); err != nil {
			_ = logs.Close()
			return nil, err
		}
		g.ActionName = logActionNames[g.Action]
		o.Log = append(o.Log, g)
	}
	if err := logs.Close(); err != nil {
		return nil, err
	}

	rcs, err := s.db.Read().QueryContext(ctx, `
        SELECT g.id, g.receipt_no, g.received_on, g.status,
               (SELECT COUNT(*) FROM goods_receipt_line gl WHERE gl.goods_receipt_id = g.id)
          FROM goods_receipt g WHERE g.purchase_order_id = ? ORDER BY g.received_on, g.id`, id)
	if err != nil {
		return nil, err
	}
	o.Receipts = []ReceiptBrief{}
	for rcs.Next() {
		var b ReceiptBrief
		if err := rcs.Scan(&b.ID, &b.ReceiptNo, &b.ReceivedOn, &b.Status, &b.LineCount); err != nil {
			_ = rcs.Close()
			return nil, err
		}
		b.StatusLabel = ReceiptStatusLabel(b.Status)
		o.Receipts = append(o.Receipts, b)
	}
	if err := rcs.Close(); err != nil {
		return nil, err
	}

	pus, err := s.db.Read().QueryContext(ctx, `
        SELECT id, purchase_no, purchased_on, kind, status, total
          FROM purchase WHERE purchase_order_id = ? ORDER BY purchased_on, id`, id)
	if err != nil {
		return nil, err
	}
	o.Purchases = []PurchaseBrief{}
	for pus.Next() {
		var b PurchaseBrief
		if err := pus.Scan(&b.ID, &b.PurchaseNo, &b.PurchasedOn, &b.Kind, &b.Status, &b.Total); err != nil {
			_ = pus.Close()
			return nil, err
		}
		b.StatusLabel = PurchaseStatusLabel(b.Status)
		o.Purchases = append(o.Purchases, b)
	}
	if err := pus.Close(); err != nil {
		return nil, err
	}

	// 発注書に刷る自社と宛先の情報
	c := sales.LoadCompany(ctx, s.db.Read())
	o.Issuer = &Issuer{
		Name: c.Name, PostalCode: c.PostalCode, Address: c.Address, Phone: c.Phone,
		Fax: c.Fax, RegNo: c.RegNo, Rounding: c.Rounding,
	}
	if sp, err := s.GetSupplier(ctx, o.SupplierID); err == nil {
		o.SupplierInfo = sp
	}
	return &o, nil
}

func (s *Service) orderLines(ctx context.Context, q store.Queryer, orderID int64) ([]OrderLine, error) {
	rows, err := q.QueryContext(ctx, `
        SELECT l.id, l.line_no, l.item_id, COALESCE(i.code,''), l.item_name, l.spec, l.quantity_milli, l.unit,
               l.unit_price, l.tax_rate, l.amount, l.accepted_milli, l.expense_category, l.note,
               l.project_id, COALESCE(pj.name,''), l.cost_category, l.source_order_line_id
          FROM purchase_order_line l LEFT JOIN item i ON i.id = l.item_id
          LEFT JOIN project pj ON pj.id = l.project_id
         WHERE l.purchase_order_id = ? ORDER BY l.line_no`, orderID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []OrderLine{}
	for rows.Next() {
		var l OrderLine
		if err := rows.Scan(&l.ID, &l.LineNo, &l.ItemID, &l.ItemCode, &l.ItemName, &l.Spec, &l.QuantityMilli,
			&l.Unit, &l.UnitPrice, &l.TaxRate, &l.Amount, &l.AcceptedMilli, &l.ExpenseCategory, &l.Note,
			&l.ProjectID, &l.ProjectName, &l.CostCategory, &l.SourceOrderLineID); err != nil {
			return nil, err
		}
		l.RemainingMilli = l.QuantityMilli - l.AcceptedMilli
		if l.RemainingMilli < 0 {
			l.RemainingMilli = 0
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

func (s *Service) approvalInfo(ctx context.Context, id int64) *ApprovalInfo {
	if s.approval == nil {
		return nil
	}
	req, err := s.approval.Current(ctx, TargetPurchaseOrder, id)
	if err != nil || req == nil {
		return nil
	}
	info := &ApprovalInfo{RequestID: req.ID, Status: req.Status, StatusLabel: approval.StatusLabel(req.Status)}
	for i := range req.Steps {
		if req.Steps[i].Status == approval.StatusPending {
			info.StepName = req.Steps[i].Name
			break
		}
	}
	for i := len(req.Actions) - 1; i >= 0; i-- {
		if c := strings.TrimSpace(req.Actions[i].Comment); c != "" {
			info.LastComment = req.Actions[i].ActorName + "：" + c
			break
		}
	}
	return info
}

// SaveOrder は発注を作る・直す（**作成中と差戻しのときだけ**）。
func (s *Service) SaveOrder(ctx context.Context, id int64, in OrderInput, actor biz.Actor) (int64, error) {
	lines, err := normalizeOrderLines(in)
	if err != nil {
		return 0, err
	}
	company := sales.LoadCompany(ctx, s.db.Read())
	totals := sales.Compute(toTaxLines(lines), 0, company.Rounding)

	var outID int64
	err = s.db.Tx(ctx, func(tx *sql.Tx) error {
		now := s.nowStr()
		if id > 0 {
			var status string
			var v int
			switch err := tx.QueryRowContext(ctx,
				`SELECT status, version FROM purchase_order WHERE id = ? AND deleted_at IS NULL`, id).
				Scan(&status, &v); {
			case isNoRows(err):
				return store.ErrNotFound
			case err != nil:
				return err
			}
			if status != POdraft {
				return biz.State(CodeInvalidState,
					"この発注は直せる状態ではありません（いま: "+POStatusLabel(status)+"）。",
					"承認の申請を取り下げるか、画面を読み込み直してください。")
			}
			if in.Version != 0 && in.Version != v {
				return store.ErrConflict
			}
			if _, err := tx.ExecContext(ctx, `
                UPDATE purchase_order SET supplier_id = ?, ordered_on = ?, due_on = ?,
                       staff_employee_id = ?, department_id = ?, project_id = ?, ship_to = ?, note = ?,
                       subtotal = ?, tax_total = ?, total = ?,
                       updated_at = ?, updated_by = ?, version = version + 1
                 WHERE id = ?`,
				in.SupplierID, in.OrderedOn, nullIfEmpty(in.DueOn), in.StaffEmployeeID, in.DepartmentID,
				in.ProjectID, in.ShipTo, in.Note, totals.Subtotal, totals.TaxTotal, totals.Total,
				now, actor.UserID, id); err != nil {
				return err
			}
			outID = id
		} else {
			no, err := numbering.NextWithRetry(ctx, tx, "purchase_order", s.now(), company.FiscalStart)
			if err != nil {
				return err
			}
			res, err := tx.ExecContext(ctx, `
                INSERT INTO purchase_order (order_no, supplier_id, ordered_on, due_on, status,
                        subtotal, tax_total, total, staff_employee_id, department_id, project_id,
                        ship_to, note, source_order_id, created_at, created_by, updated_at, updated_by)
                VALUES (?,?,?,?,'draft',?,?,?,?,?,?,?,?,?,?,?,?,?)`,
				no, in.SupplierID, in.OrderedOn, nullIfEmpty(in.DueOn),
				totals.Subtotal, totals.TaxTotal, totals.Total,
				in.StaffEmployeeID, in.DepartmentID, in.ProjectID, in.ShipTo, in.Note, in.SourceOrderID,
				now, actor.UserID, now, actor.UserID)
			if err != nil {
				return err
			}
			outID, _ = res.LastInsertId()
		}

		// **明細は入れ直す。**検収の量（accepted_milli）は、まだ 0 のときしか直せないので
		// 入れ直しても消えない（作成中の発注に入荷は付かない）
		if _, err := tx.ExecContext(ctx, `DELETE FROM purchase_order_line WHERE purchase_order_id = ?`, outID); err != nil {
			return err
		}
		for i, l := range lines {
			if _, err := tx.ExecContext(ctx, `
                INSERT INTO purchase_order_line (purchase_order_id, line_no, item_id, item_name, spec,
                        quantity_milli, unit, unit_price, tax_rate, amount, accepted_milli, expense_category, note,
                        project_id, cost_category, source_order_line_id)
                VALUES (?,?,?,?,?,?,?,?,?,?,0,?,?,?,?,?)`,
				outID, i+1, l.ItemID, l.ItemName, l.Spec, l.QuantityMilli, l.Unit,
				l.UnitPrice, l.TaxRate, sales.LineAmount(l.UnitPrice, l.QuantityMilli),
				l.ExpenseCategory, l.Note, l.ProjectID, l.CostCategory, l.SourceOrderLineID); err != nil {
				return err
			}
		}
		what := "登録"
		if id > 0 {
			what = "変更"
		}
		return audit.Write(ctx, tx, actor.Entry(audit.ActionUpdate, "purchase_order", outID,
			fmt.Sprintf("発注を%sしました（%d 円）", what, totals.Total), nil))
	})
	return outID, err
}

func normalizeOrderLines(in OrderInput) ([]OrderLineInput, error) {
	f := map[string]string{}
	if in.SupplierID <= 0 {
		f["supplier_id"] = "仕入先を選んでください。"
	}
	if !isDate(in.OrderedOn) {
		f["ordered_on"] = "発注日を入れてください。"
	}
	if in.DueOn != "" && !isDate(in.DueOn) {
		f["due_on"] = "希望納期の日付が正しくありません。"
	}
	out := []OrderLineInput{}
	for _, l := range in.Lines {
		l.ItemName = strings.TrimSpace(l.ItemName)
		if l.ItemName == "" && l.QuantityMilli == 0 && l.UnitPrice == 0 {
			continue
		}
		if l.ItemName == "" {
			f["lines"] = "品名の入っていない行があります。"
			continue
		}
		if l.QuantityMilli <= 0 {
			f["lines"] = "数量は 0 より大きい値を入れてください（" + l.ItemName + "）。"
			continue
		}
		if l.UnitPrice < 0 {
			f["lines"] = "単価にマイナスは入れられません（" + l.ItemName + "）。"
			continue
		}
		switch l.TaxRate {
		case 0, 8, 10:
		default:
			l.TaxRate = 10
		}
		if strings.TrimSpace(l.Unit) == "" {
			l.Unit = "個"
		}
		out = append(out, l)
	}
	if len(out) == 0 && f["lines"] == "" {
		f["lines"] = "明細を 1 行は入れてください。"
	}
	if len(f) > 0 {
		return nil, biz.Invalid(f)
	}
	// 案件を付けた行の決まり（在庫品には付けさせない・区分が要る）
	pl := make([]projectLine, len(out))
	for i, l := range out {
		pl[i] = projectLine{itemID: l.ItemID, projectID: l.ProjectID, costCategory: l.CostCategory, name: l.ItemName}
	}
	if err := checkProjectLines(pl); err != nil {
		return nil, err
	}
	for i := range out {
		out[i].CostCategory = pl[i].costCategory
	}
	return out, nil
}

func toTaxLines(lines []OrderLineInput) []sales.Line {
	out := make([]sales.Line, 0, len(lines))
	for _, l := range lines {
		out = append(out, sales.Line{TaxRate: l.TaxRate, Amount: sales.LineAmount(l.UnitPrice, l.QuantityMilli)})
	}
	return out
}

// SubmitOrder は発注の承認を申請する。
func (s *Service) SubmitOrder(ctx context.Context, id int64, comment string, actor biz.Actor) error {
	if !s.approvalRequired(ctx) {
		return biz.State(CodeInvalidState, "発注に承認を使わない設定です。",
			"「承認済みにする」を押してください。")
	}
	var no, status, supplier string
	var total int64
	switch err := s.db.Read().QueryRowContext(ctx, `
        SELECT o.order_no, o.status, sp.name, o.total FROM purchase_order o
          JOIN supplier sp ON sp.id = o.supplier_id
         WHERE o.id = ? AND o.deleted_at IS NULL`, id).Scan(&no, &status, &supplier, &total); {
	case isNoRows(err):
		return store.ErrNotFound
	case err != nil:
		return err
	}
	if status != POdraft {
		return biz.State(CodeInvalidState, "作成中の発注だけ申請できます（いま: "+POStatusLabel(status)+"）。",
			"画面を読み込み直してください。")
	}
	_, err := s.approval.Submit(ctx, approval.SubmitInput{
		TargetType: TargetPurchaseOrder, TargetID: id,
		Title:           fmt.Sprintf("発注 %s　%s　%d 円", no, supplier, total),
		Amount:          total,
		RequesterUserID: actor.UserID, Comment: comment,
		IP: actor.IP, UserAgent: actor.UserAgent, RequestID: actor.RequestID,
	})
	return err
}

// ApproveOrderWithoutApproval は、承認を使わない設定のときに発注を承認済みにする。
//
// **承認が要る設定なら断る。**画面にボタンが無くても、口を直に叩かれたときに同じ決まりが働く。
func (s *Service) ApproveOrderWithoutApproval(ctx context.Context, id int64, actor biz.Actor) error {
	if s.approvalRequired(ctx) {
		return biz.State(CodeApprovalOpen, "この発注は、承認を受けてから発注書を出す設定になっています。",
			"「承認を申請する」を押してください。承認が終わると発注書を出せます。")
	}
	return s.db.Tx(ctx, func(tx *sql.Tx) error {
		if err := transitionOrder(ctx, tx, id, POdraft, POapproved, s.nowStr()); err != nil {
			return err
		}
		return audit.Write(ctx, tx, actor.Entry(audit.ActionUpdate, "purchase_order", id,
			"発注を承認済みにしました（承認を使わない設定）", nil))
	})
}

// IssueOrder は発注書を出す（出し直しもここ）。
func (s *Service) IssueOrder(ctx context.Context, id int64, actor biz.Actor) error {
	return s.db.Tx(ctx, func(tx *sql.Tx) error {
		var status, no string
		var count int
		switch err := tx.QueryRowContext(ctx,
			`SELECT status, order_no, issue_count FROM purchase_order WHERE id = ? AND deleted_at IS NULL`, id).
			Scan(&status, &no, &count); {
		case isNoRows(err):
			return store.ErrNotFound
		case err != nil:
			return err
		}
		if status != POapproved && status != POissued {
			return biz.State(CodeInvalidState,
				"承認が終わってから発注書を出してください（いま: "+POStatusLabel(status)+"）。",
				"作成中なら、先に承認を申請してください。")
		}
		now := s.nowStr()
		action := "issue"
		if status == POissued {
			action = "reissue"
		}
		if _, err := tx.ExecContext(ctx, `
            UPDATE purchase_order SET status = 'issued', issued_at = ?, issue_count = issue_count + 1,
                   updated_at = ?, updated_by = ?, version = version + 1 WHERE id = ?`,
			now, now, actor.UserID, id); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
            INSERT INTO purchase_order_log (purchase_order_id, action, reason, acted_at, acted_by)
            VALUES (?,?,'',?,?)`, id, action, now, actor.UserID); err != nil {
			return err
		}
		return audit.Write(ctx, tx, actor.Entry(audit.ActionUpdate, "purchase_order", id,
			"発注書 "+no+" を出しました（"+fmt.Sprint(count+1)+" 回目）", nil))
	})
}

// CancelOrder は発注を取り消す。**検収済みの入荷があるものは取り消せない。**
func (s *Service) CancelOrder(ctx context.Context, id int64, reason string, actor biz.Actor) error {
	if strings.TrimSpace(reason) == "" {
		return biz.InvalidField("reason", "取り消す理由を入れてください。")
	}
	return s.db.Tx(ctx, func(tx *sql.Tx) error {
		var status, no string
		var received int
		switch err := tx.QueryRowContext(ctx, `
            SELECT o.status, o.order_no,
                   (SELECT COUNT(*) FROM goods_receipt g WHERE g.purchase_order_id = o.id AND g.status = 'confirmed')
              FROM purchase_order o WHERE o.id = ? AND o.deleted_at IS NULL`, id).
			Scan(&status, &no, &received); {
		case isNoRows(err):
			return store.ErrNotFound
		case err != nil:
			return err
		}
		if status == POcancelled {
			return biz.State(CodeAlreadyClosed, "この発注はすでに取り消されています。", "")
		}
		if received > 0 {
			return biz.State(CodeHasReceipts,
				"この発注には検収済みの入荷があるため、取り消せません。",
				"先に入荷の検収を取り消すか、残りだけを「完了にする」で締めてください。")
		}
		now := s.nowStr()
		if _, err := tx.ExecContext(ctx, `
            UPDATE purchase_order SET status = 'cancelled', cancelled_at = ?, cancel_reason = ?,
                   updated_at = ?, updated_by = ?, version = version + 1 WHERE id = ?`,
			now, reason, now, actor.UserID, id); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
            INSERT INTO purchase_order_log (purchase_order_id, action, reason, acted_at, acted_by)
            VALUES (?,'cancel',?,?,?)`, id, reason, now, actor.UserID); err != nil {
			return err
		}
		return audit.Write(ctx, tx, actor.Entry(audit.ActionUpdate, "purchase_order", id,
			"発注 "+no+" を取り消しました（"+reason+"）", nil))
	})
}

// CloseOrder は、残りが来ないと分かった発注を完了にする（未入荷残を締める）。
func (s *Service) CloseOrder(ctx context.Context, id int64, reason string, actor biz.Actor) error {
	return s.db.Tx(ctx, func(tx *sql.Tx) error {
		var status, no string
		switch err := tx.QueryRowContext(ctx,
			`SELECT status, order_no FROM purchase_order WHERE id = ? AND deleted_at IS NULL`, id).
			Scan(&status, &no); {
		case isNoRows(err):
			return store.ErrNotFound
		case err != nil:
			return err
		}
		if status != POissued && status != POapproved {
			return biz.State(CodeInvalidState, "この発注は完了にできません（いま: "+POStatusLabel(status)+"）。", "")
		}
		now := s.nowStr()
		if _, err := tx.ExecContext(ctx, `
            UPDATE purchase_order SET status = 'closed', updated_at = ?, updated_by = ?, version = version + 1
             WHERE id = ?`, now, actor.UserID, id); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
            INSERT INTO purchase_order_log (purchase_order_id, action, reason, acted_at, acted_by)
            VALUES (?,'close',?,?,?)`, id, reason, now, actor.UserID); err != nil {
			return err
		}
		return audit.Write(ctx, tx, actor.Entry(audit.ActionUpdate, "purchase_order", id,
			"発注 "+no+" を完了にしました", nil))
	})
}

// DeleteOrder は作成中の発注を消す。
func (s *Service) DeleteOrder(ctx context.Context, id int64, actor biz.Actor) error {
	return s.db.Tx(ctx, func(tx *sql.Tx) error {
		var status string
		switch err := tx.QueryRowContext(ctx,
			`SELECT status FROM purchase_order WHERE id = ? AND deleted_at IS NULL`, id).Scan(&status); {
		case isNoRows(err):
			return store.ErrNotFound
		case err != nil:
			return err
		}
		if status != POdraft {
			return biz.State(CodeInvalidState,
				"作成中の発注だけ消せます（いま: "+POStatusLabel(status)+"）。",
				"出したあとの発注は「取り消す」を使ってください。記録が残ります。")
		}
		now := s.nowStr()
		if _, err := tx.ExecContext(ctx,
			`UPDATE purchase_order SET deleted_at = ?, updated_at = ?, updated_by = ? WHERE id = ?`,
			now, now, actor.UserID, id); err != nil {
			return err
		}
		return audit.Write(ctx, tx, actor.Entry(audit.ActionDelete, "purchase_order", id, "発注を削除しました", nil))
	})
}

// transitionOrder は状態を条件つきで変える（同時に 2 人が押しても 1 回だけ通る）。
func transitionOrder(ctx context.Context, tx *sql.Tx, id int64, from, to, now string) error {
	res, err := tx.ExecContext(ctx, `
        UPDATE purchase_order SET status = ?, updated_at = ?, version = version + 1
         WHERE id = ? AND status = ? AND deleted_at IS NULL`, to, now, id, from)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		var status string
		if err := tx.QueryRowContext(ctx,
			`SELECT status FROM purchase_order WHERE id = ? AND deleted_at IS NULL`, id).Scan(&status); err != nil {
			if isNoRows(err) {
				return store.ErrNotFound
			}
			return err
		}
		return biz.State(CodeInvalidState,
			"この発注は「"+POStatusLabel(to)+"」にできません（いま: "+POStatusLabel(status)+"）。",
			"画面を読み込み直してください。")
	}
	return nil
}

// registerApprovalHook は、承認の結果を発注へ反映する受け口を登録する。
//
// **承認の操作と同じ取引の中で呼ばれる。**ここで失敗すると承認ごと取り消されるので、
// 「承認されたのに発注が承認済みになっていない」状態にならない。
func registerApprovalHook() {
	back := func(ctx context.Context, tx *sql.Tx, req *approval.Request) error {
		return transitionOrder(ctx, tx, req.TargetID, POpending, POdraft, nowText())
	}
	approval.RegisterHook(TargetPurchaseOrder, approval.Hook{
		OnSubmitted: func(ctx context.Context, tx *sql.Tx, req *approval.Request) error {
			return transitionOrder(ctx, tx, req.TargetID, POdraft, POpending, nowText())
		},
		OnApproved: func(ctx context.Context, tx *sql.Tx, req *approval.Request) error {
			if err := transitionOrder(ctx, tx, req.TargetID, POpending, POapproved, nowText()); err != nil {
				return err
			}
			uid, tid := req.RequesterUserID, req.TargetID
			return audit.Write(ctx, tx, audit.Entry{
				ActorUserID: &uid, Action: audit.ActionUpdate, TargetType: "purchase_order", TargetID: &tid,
				Summary: "承認が終わったので発注を承認済みにしました（" + req.Title + "）",
			})
		},
		OnReturned:  back,
		OnRejected:  back,
		OnWithdrawn: back,
	})
}

func init() { registerApprovalHook() }
