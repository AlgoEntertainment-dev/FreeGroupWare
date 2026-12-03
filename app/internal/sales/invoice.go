package sales

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"gyomu/app/internal/approval"
	"gyomu/app/internal/audit"
	"gyomu/app/internal/numbering"
	"gyomu/app/internal/salesscope"
	"gyomu/app/internal/store"
	"gyomu/app/internal/timeutil"
)

// 請求書の状態。
const (
	InvoiceDraft     = "draft"
	InvoicePending   = "pending"
	InvoiceIssued    = "issued"
	InvoiceCancelled = "cancelled"
)

// InvoiceStatusLabel は請求書の状態の表示名を返す。
func InvoiceStatusLabel(s string) string {
	switch s {
	case InvoiceDraft:
		return "作成中"
	case InvoicePending:
		return "発行の承認待ち"
	case InvoiceIssued:
		return "発行済み"
	case InvoiceCancelled:
		return "取消"
	default:
		return s
	}
}

// PaymentStateLabel は入金の状況の表示名を返す（total は、請求額から返還請求書の分を引いた、いま請求している額）。
func PaymentStateLabel(status string, total, paid int64) string {
	switch {
	case status == InvoiceCancelled:
		return "—"
	case status != InvoiceIssued:
		return "未発行"
	case total <= 0 && paid <= 0:
		return "精算済み" // 返品・値引きの返還請求書で、請求の額が 0 になった
	case paid <= 0:
		return "未入金"
	case paid < total:
		return "一部入金"
	default:
		return "入金済み"
	}
}

// IssueLogEntry は発行・取消・再発行の履歴。
type IssueLogEntry struct {
	Action      string `json:"action"`
	ActionLabel string `json:"action_label"`
	ActedAt     string `json:"acted_at"`
	ActorName   string `json:"actor_name"`
	Note        string `json:"note"`
}

// InvoicePayment は請求書の画面に出す入金。
type InvoicePayment struct {
	PaymentID   int64  `json:"payment_id"`
	PaidOn      string `json:"paid_on"`
	Amount      int64  `json:"amount"`
	MethodLabel string `json:"method_label"`
	Cancelled   bool   `json:"cancelled"`
}

// Invoice は請求書。
type Invoice struct {
	ID             int64  `json:"id"`
	InvoiceNo      string `json:"invoice_no"`
	CustomerID     int64  `json:"customer_id"`
	CustomerName   string `json:"customer_name"`
	DepartmentID   *int64 `json:"department_id"`
	DepartmentName string `json:"department_name"`
	InvoicedOn     string `json:"invoiced_on"`
	PeriodFrom     string `json:"period_from"`
	PeriodTo       string `json:"period_to"`
	PaymentDueOn   string `json:"payment_due_on"`
	Status         string `json:"status"`
	StatusLabel    string `json:"status_label"`
	Subtotal       int64  `json:"subtotal"`
	Discount       int64  `json:"discount"`
	TaxTotal       int64  `json:"tax_total"`
	Total          int64  `json:"total"`
	PaidAmount     int64  `json:"paid_amount"`
	// CreditedAmount は、この請求書に対して発行した返還請求書（取り消していないもの）の税込の合計
	CreditedAmount int64  `json:"credited_amount"`
	Outstanding    int64  `json:"outstanding"`
	PaymentState   string `json:"payment_state"`
	Overdue        bool   `json:"overdue"`
	// Overpaid は、入金と返還の合計が請求額を超えた額（返金などで精算が要る）
	Overpaid      int64            `json:"overpaid"`
	IssuerName    string           `json:"issuer_name"`
	IssuerAddress string           `json:"issuer_address"`
	IssuerTel     string           `json:"issuer_tel"`
	IssuerRegNo   string           `json:"issuer_reg_no"`
	IssuedAt      string           `json:"issued_at"`
	IssueCount    int              `json:"issue_count"`
	Note          string           `json:"note"`
	CancelledAt   string           `json:"cancelled_at"`
	CancelReason  string           `json:"cancel_reason"`
	CreatedAt     string           `json:"created_at"`
	Version       int              `json:"version"`
	Lines         []DocLine        `json:"lines"`
	TaxRows       []TaxRow         `json:"tax_rows"`
	Payments      []InvoicePayment `json:"payments"`
	IssueLog      []IssueLogEntry  `json:"issue_log"`
	DeliveryNos   []string         `json:"delivery_nos"`
	OrderNos      []string         `json:"order_nos"`
	// CreditNotes は、この請求書に対して作った返還請求書（取り消したものを含む）
	CreditNotes []CreditNoteSummary `json:"credit_notes"`
	// CreditApprovalRequired は、返還請求書の発行に承認が要る設定か
	CreditApprovalRequired bool `json:"credit_approval_required"`
	// CreditRequests は、この請求書に対する返還請求書の申請（承認が要る設定のとき。新しい順）
	CreditRequests []CreditRequest `json:"credit_requests"`
	// Corrects は、この請求書が訂正した前の請求書（修正インボイス）。CorrectedBy は、この請求書を訂正した請求書
	Corrects               *InvoiceRef      `json:"corrects"`
	CorrectedBy            []InvoiceRef     `json:"corrected_by"`
	IssueApprovalRequired  bool             `json:"issue_approval_required"`
	CancelApprovalRequired bool             `json:"cancel_approval_required"`
	IssueApproval          *ApprovalSummary `json:"issue_approval"`
	CancelApproval         *ApprovalSummary `json:"cancel_approval"`
	Flow                   []FlowStage      `json:"flow"`
	Actions                []Action         `json:"actions"`
	// Frozen は、発行した請求書の内容（発行の時点で固定したもの・固定する前に発行したもの）。発行していなければ nil
	Frozen *FrozenDocument `json:"frozen"`
}

// InvoiceFilter は請求書一覧の絞り込み条件。
type InvoiceFilter struct {
	Status       string
	PaymentState string // unpaid / partial / paid
	Keyword      string
	CustomerID   int64
	// DepartmentID は担当部署での絞り込み（0 は指定なし、-1 は全社共通だけ）
	DepartmentID int64
	From         string
	To           string
	Overdue      bool
	Limit        int
	Offset       int
	// Sort は並べ替えの指定（InvoiceSort の項目。ゼロ値はいつもの並び順）
	Sort SortSpec
	// Access は見られる範囲（ゼロ値は何も返さない）
	Access salesscope.Access
}

// InvoiceCandidate は請求書にまとめられる納品（未請求のもの）。
type InvoiceCandidate struct {
	DeliveryID     int64           `json:"delivery_id"`
	DeliveryNo     string          `json:"delivery_no"`
	DeliveredOn    string          `json:"delivered_on"`
	OrderNo        string          `json:"order_no"`
	Subject        string          `json:"subject"`
	DepartmentID   *int64          `json:"department_id"`
	DepartmentName string          `json:"department_name"`
	Subtotal       int64           `json:"subtotal"`
	Lines          []CandidateLine `json:"lines"`
}

// CandidateLine は未請求の納品明細。
type CandidateLine struct {
	DeliveryLineID int64  `json:"delivery_line_id"`
	ItemName       string `json:"item_name"`
	QuantityText   string `json:"quantity_text"`
	Unit           string `json:"unit"`
	UnitPrice      int64  `json:"unit_price"`
	TaxRate        int    `json:"tax_rate"`
	Amount         int64  `json:"amount"`
}

// InvoiceInput は請求書の作成の入力。
type InvoiceInput struct {
	RequestKey      string
	CustomerID      int64
	InvoicedOn      string
	PeriodFrom      string
	PeriodTo        string
	PaymentDueOn    string
	DeliveryLineIDs []int64
	Discount        int64
	Note            string
	// DepartmentID は担当部署（nil は全社共通）。DepartmentSet が false なら、
	// 含める納品の担当部署が 1 つにそろっていればその部署、そろわなければ操作した人の部署にする
	DepartmentID  *int64
	DepartmentSet bool
	// CorrectsInvoiceID は、この請求書で訂正する前の請求書（発行したあとに取り消したもの。0 は訂正ではない）。
	// 訂正版の担当部署は、前の請求書と同じにする
	CorrectsInvoiceID int64
	CorrectionReason  string
}

// ListInvoices は請求書の一覧を返す。
func (s *Service) ListInvoices(ctx context.Context, f InvoiceFilter) ([]Invoice, int, error) {
	scope, scopeArgs := f.Access.Clause(salesscope.Invoice, "i")
	where := []string{"i.deleted_at IS NULL", scope}
	args := append([]any{}, scopeArgs...)
	switch {
	case f.DepartmentID > 0:
		where = append(where, "i.department_id = ?")
		args = append(args, f.DepartmentID)
	case f.DepartmentID < 0:
		where = append(where, "i.department_id IS NULL")
	}
	if f.Status != "" {
		where = append(where, "i.status = ?")
		args = append(args, f.Status)
	}
	// いま請求している額は、請求額から返還請求書（返品・値引き）の分を引いた額
	switch f.PaymentState {
	case "unpaid":
		where = append(where, "i.status = 'issued' AND i.paid_amount = 0 AND i.total - i.credited_amount > 0")
	case "partial":
		where = append(where, "i.status = 'issued' AND i.paid_amount > 0 AND i.paid_amount < i.total - i.credited_amount")
	case "paid":
		where = append(where, "i.status = 'issued' AND i.paid_amount >= i.total - i.credited_amount")
	case "outstanding":
		where = append(where, "i.status = 'issued' AND i.paid_amount < i.total - i.credited_amount")
	}
	if f.Overdue {
		where = append(where, "i.status = 'issued' AND i.paid_amount < i.total - i.credited_amount AND i.payment_due_on < ?")
		args = append(args, today())
	}
	if f.CustomerID > 0 {
		where = append(where, "i.customer_id = ?")
		args = append(args, f.CustomerID)
	}
	if kw := strings.TrimSpace(f.Keyword); kw != "" {
		where = append(where, "(i.invoice_no LIKE ? OR c.name LIKE ? OR c.name_kana LIKE ?)")
		like := "%" + kw + "%"
		args = append(args, like, like, like)
	}
	if f.From != "" {
		where = append(where, "i.invoiced_on >= ?")
		args = append(args, f.From)
	}
	if f.To != "" {
		where = append(where, "i.invoiced_on <= ?")
		args = append(args, f.To)
	}
	clause := strings.Join(where, " AND ")

	q := s.db.Read()
	var total int
	if err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM invoice i JOIN customer c ON c.id = i.customer_id WHERE `+clause,
		args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	limit, offset := normalizePage(f.Limit, f.Offset)
	rows, err := q.QueryContext(ctx, `
        SELECT i.id, i.invoice_no, i.customer_id, c.name, i.department_id, COALESCE(dp.name, ''),
               i.invoiced_on, COALESCE(i.payment_due_on, ''),
               i.status, i.subtotal, i.discount, i.tax_total, i.total, i.paid_amount, i.credited_amount, i.issue_count, i.version
        FROM invoice i JOIN customer c ON c.id = i.customer_id
        LEFT JOIN department dp ON dp.id = i.department_id
        WHERE `+clause+`
        ORDER BY `+InvoiceSort.OrderBy(f.Sort)+`
        LIMIT ? OFFSET ?`, append(args, limit, offset)...)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = rows.Close() }()

	list := []Invoice{}
	now := today()
	for rows.Next() {
		var inv Invoice
		if err := rows.Scan(&inv.ID, &inv.InvoiceNo, &inv.CustomerID, &inv.CustomerName,
			&inv.DepartmentID, &inv.DepartmentName, &inv.InvoicedOn,
			&inv.PaymentDueOn, &inv.Status, &inv.Subtotal, &inv.Discount, &inv.TaxTotal, &inv.Total,
			&inv.PaidAmount, &inv.CreditedAmount, &inv.IssueCount, &inv.Version); err != nil {
			return nil, 0, err
		}
		finishInvoice(&inv, now)
		list = append(list, inv)
	}
	return list, total, rows.Err()
}

func finishInvoice(inv *Invoice, now string) {
	inv.StatusLabel = InvoiceStatusLabel(inv.Status)
	inv.Outstanding, inv.Overpaid = 0, 0
	if inv.Status == InvoiceIssued {
		// 残高 ＝ 合計 − 入金済み − 返還済み（返品・値引きの返還請求書）
		inv.Outstanding = inv.Total - inv.PaidAmount - inv.CreditedAmount
		if inv.Outstanding < 0 {
			inv.Overpaid, inv.Outstanding = -inv.Outstanding, 0
		}
	}
	inv.PaymentState = PaymentStateLabel(inv.Status, inv.Total-inv.CreditedAmount, inv.PaidAmount)
	inv.Overdue = inv.Status == InvoiceIssued && inv.Outstanding > 0 &&
		inv.PaymentDueOn != "" && inv.PaymentDueOn < now
}

// GetInvoice は請求書を明細・入金・履歴・次にできる操作つきで返す。
func (s *Service) GetInvoice(ctx context.Context, id int64) (*Invoice, error) {
	q := s.db.Read()
	var inv Invoice
	err := q.QueryRowContext(ctx, `
        SELECT i.id, i.invoice_no, i.customer_id, c.name, i.department_id, COALESCE(dp.name, ''), i.invoiced_on,
               COALESCE(i.period_from, ''), COALESCE(i.period_to, ''), COALESCE(i.payment_due_on, ''),
               i.status, i.subtotal, i.discount, i.tax_total, i.total, i.paid_amount, i.credited_amount,
               i.issuer_name, i.issuer_address, i.issuer_tel, i.issuer_reg_no,
               COALESCE(i.issued_at, ''), i.issue_count, i.note,
               COALESCE(i.cancelled_at, ''), i.cancel_reason, i.created_at, i.version
        FROM invoice i JOIN customer c ON c.id = i.customer_id
        LEFT JOIN department dp ON dp.id = i.department_id
        WHERE i.id = ? AND i.deleted_at IS NULL`, id).
		Scan(&inv.ID, &inv.InvoiceNo, &inv.CustomerID, &inv.CustomerName,
			&inv.DepartmentID, &inv.DepartmentName, &inv.InvoicedOn,
			&inv.PeriodFrom, &inv.PeriodTo, &inv.PaymentDueOn, &inv.Status,
			&inv.Subtotal, &inv.Discount, &inv.TaxTotal, &inv.Total, &inv.PaidAmount, &inv.CreditedAmount,
			&inv.IssuerName, &inv.IssuerAddress, &inv.IssuerTel, &inv.IssuerRegNo,
			&inv.IssuedAt, &inv.IssueCount, &inv.Note, &inv.CancelledAt, &inv.CancelReason,
			&inv.CreatedAt, &inv.Version)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, store.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	finishInvoice(&inv, today())

	if inv.Lines, err = LoadInvoiceLines(ctx, q, id); err != nil {
		return nil, err
	}
	if inv.TaxRows, err = LoadTaxSummary(ctx, q, "invoice", id); err != nil {
		return nil, err
	}

	inv.Payments = []InvoicePayment{}
	prows, err := q.QueryContext(ctx, `
        SELECT p.id, p.paid_on, pa.amount, p.method, p.cancelled_at IS NOT NULL
        FROM payment_allocation pa JOIN payment p ON p.id = pa.payment_id
        WHERE pa.invoice_id = ? AND p.deleted_at IS NULL
        ORDER BY p.paid_on, p.id`, id)
	if err != nil {
		return nil, err
	}
	for prows.Next() {
		var ip InvoicePayment
		var method string
		if err := prows.Scan(&ip.PaymentID, &ip.PaidOn, &ip.Amount, &method, &ip.Cancelled); err != nil {
			_ = prows.Close()
			return nil, err
		}
		ip.MethodLabel = PaymentMethodLabel(method)
		inv.Payments = append(inv.Payments, ip)
	}
	_ = prows.Close()

	inv.IssueLog = []IssueLogEntry{}
	lrows, err := q.QueryContext(ctx, `
        SELECT l.action, l.acted_at, COALESCE(u.display_name, ''), l.note
        FROM invoice_issue_log l LEFT JOIN app_user u ON u.id = l.acted_by
        WHERE l.invoice_id = ? ORDER BY l.acted_at, l.id`, id)
	if err != nil {
		return nil, err
	}
	for lrows.Next() {
		var e IssueLogEntry
		if err := lrows.Scan(&e.Action, &e.ActedAt, &e.ActorName, &e.Note); err != nil {
			_ = lrows.Close()
			return nil, err
		}
		e.ActionLabel = map[string]string{"issue": "発行", "cancel": "取消", "reissue": "再発行"}[e.Action]
		inv.IssueLog = append(inv.IssueLog, e)
	}
	_ = lrows.Close()

	inv.DeliveryNos = distinctStrings(ctx, q, `
        SELECT DISTINCT d.delivery_no FROM invoice_line il
        JOIN delivery_line dl ON dl.id = il.delivery_line_id
        JOIN delivery d ON d.id = dl.delivery_id
        WHERE il.invoice_id = ? ORDER BY d.delivery_no`, id)
	inv.OrderNos = distinctStrings(ctx, q, `
        SELECT DISTINCT so.order_no FROM invoice_line il
        JOIN sales_order so ON so.id = il.order_id
        WHERE il.invoice_id = ? ORDER BY so.order_no`, id)
	// 返還請求書（返品・値引き）と、訂正の関係（修正インボイス）
	if inv.CreditNotes, err = CreditNotesOfInvoice(ctx, q, id); err != nil {
		return nil, err
	}
	inv.Corrects = invoiceCorrects(ctx, q, id)
	if inv.CorrectedBy, err = invoiceCorrectedBy(ctx, q, id); err != nil {
		return nil, err
	}
	// 返還請求書の承認（要る設定のときは、承認されるまで発行しない）
	inv.CreditApprovalRequired = s.approvalRequired(ctx, TargetCreditNoteIssue)
	if inv.CreditRequests, err = CreditRequestsOfInvoice(ctx, q, id); err != nil {
		return nil, err
	}

	inv.IssueApprovalRequired = s.approvalRequired(ctx, TargetInvoiceIssue)
	inv.CancelApprovalRequired = s.approvalRequired(ctx, TargetInvoiceCancel)
	inv.IssueApproval = s.approvalSummary(ctx, TargetInvoiceIssue, id)
	inv.CancelApproval = s.approvalSummary(ctx, TargetInvoiceCancel, id)
	inv.Flow = invoiceFlow(inv)
	inv.Actions = invoiceActions(inv)
	// 発行した請求書は、発行の時点で固定した内容で表示する（PDF・Excel と同じ中身）
	if inv.Frozen, err = frozenView(ctx, q, DocInvoice, id, inv.IssuedAt != ""); err != nil {
		return nil, err
	}
	if inv.Frozen != nil {
		inv.Frozen.Print = newPrintView(invoiceDocument(&inv, inv.Frozen.Snapshot, inv.Frozen))
	}
	return &inv, nil
}

func distinctStrings(ctx context.Context, q store.Queryer, query string, args ...any) []string {
	out := []string{}
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return out
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var v string
		if rows.Scan(&v) == nil {
			out = append(out, v)
		}
	}
	return out
}

// InvoiceCandidates はまだ請求していない納品を返す（合算請求の候補）。
//
// access は見られる納品の範囲（範囲の外の納品は候補に出さない）。
func (s *Service) InvoiceCandidates(ctx context.Context, customerID int64, from, to string, access salesscope.Access) ([]InvoiceCandidate, error) {
	scope, scopeArgs := access.Clause(salesscope.Delivery, "d")
	where := []string{"d.customer_id = ?", "d.status = 'issued'", "d.deleted_at IS NULL", "dl.invoiced = 0", scope}
	args := append([]any{customerID}, scopeArgs...)
	if from != "" {
		where = append(where, "d.delivered_on >= ?")
		args = append(args, from)
	}
	if to != "" {
		where = append(where, "d.delivered_on <= ?")
		args = append(args, to)
	}
	rows, err := s.db.Read().QueryContext(ctx, `
        SELECT d.id, d.delivery_no, d.delivered_on, COALESCE(so.order_no, ''), COALESCE(so.subject, ''),
               d.department_id, COALESCE(dp.name, ''),
               dl.id, dl.item_name, dl.quantity_milli, dl.unit, dl.unit_price, dl.tax_rate, dl.amount
        FROM delivery d
        JOIN delivery_line dl ON dl.delivery_id = d.id
        LEFT JOIN sales_order so ON so.id = d.order_id
        LEFT JOIN department dp ON dp.id = d.department_id
        WHERE `+strings.Join(where, " AND ")+`
        ORDER BY d.delivered_on, d.id, dl.line_no`, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	out := []InvoiceCandidate{}
	index := map[int64]int{}
	for rows.Next() {
		var c InvoiceCandidate
		var l CandidateLine
		var qty int64
		if err := rows.Scan(&c.DeliveryID, &c.DeliveryNo, &c.DeliveredOn, &c.OrderNo, &c.Subject,
			&c.DepartmentID, &c.DepartmentName,
			&l.DeliveryLineID, &l.ItemName, &qty, &l.Unit, &l.UnitPrice, &l.TaxRate, &l.Amount); err != nil {
			return nil, err
		}
		l.QuantityText = FormatQuantity(qty)
		i, ok := index[c.DeliveryID]
		if !ok {
			c.Lines = []CandidateLine{}
			out = append(out, c)
			i = len(out) - 1
			index[c.DeliveryID] = i
		}
		out[i].Lines = append(out[i].Lines, l)
		out[i].Subtotal += l.Amount
	}
	return out, rows.Err()
}

// DueDate は締日と支払条件から入金予定日を求める。
//
// 例: 月末締め・翌月末払い（closingDay=31, monthOffset=1, payDay=31）で
// 請求日 2026-09-10 → 2026-10-31。
func DueDate(base string, closingDay, monthOffset, payDay int) string {
	t, err := parseDocDate(base)
	if err != nil {
		return ""
	}
	y, m, d := t.Date()
	lastDay := daysIn(y, m)
	closeDay := closingDay
	if closeDay <= 0 || closeDay >= 31 || closeDay > lastDay {
		closeDay = lastDay
	}
	closing := time.Date(y, m, 1, 0, 0, 0, 0, timeutil.JST)
	if d > closeDay {
		closing = closing.AddDate(0, 1, 0)
	}
	due := closing.AddDate(0, monthOffset, 0)
	dl := daysIn(due.Year(), due.Month())
	pd := payDay
	if pd <= 0 || pd >= 31 || pd > dl {
		pd = dl
	}
	return time.Date(due.Year(), due.Month(), pd, 0, 0, 0, 0, timeutil.JST).Format(timeutil.DateLayout)
}

func daysIn(y int, m time.Month) int {
	return time.Date(y, m+1, 0, 0, 0, 0, 0, time.UTC).Day()
}

// CreateInvoice は未請求の納品明細をまとめて請求書を作る（合算請求）。
//
// 同じ納品明細を二重に請求しないよう、「請求済み」の印を条件付きで立てる。
// 印がすでに立っていれば拒否する。DB のトリガでも同じ規則を守っている。
func (s *Service) CreateInvoice(ctx context.Context, in InvoiceInput, actor Actor) (id int64, replay bool, err error) {
	errs := map[string]string{}
	if in.CustomerID <= 0 {
		errs["customer_id"] = "お客様を選んでください。"
	}
	if !isDate(in.InvoicedOn) {
		errs["invoiced_on"] = "請求日を入力してください。"
	}
	if in.PaymentDueOn != "" && !isDate(in.PaymentDueOn) {
		errs["payment_due_on"] = "入金予定日の日付が正しくありません。"
	}
	if in.PeriodFrom != "" && !isDate(in.PeriodFrom) {
		errs["period_from"] = "対象期間の日付が正しくありません。"
	}
	if in.PeriodTo != "" && !isDate(in.PeriodTo) {
		errs["period_to"] = "対象期間の日付が正しくありません。"
	}
	if len(in.DeliveryLineIDs) == 0 {
		errs["delivery_line_ids"] = "請求する納品を 1 つ以上選んでください。"
	}
	if in.Discount < 0 {
		errs["discount"] = "値引きにマイナスは入力できません。"
	}
	if len(errs) > 0 {
		return 0, false, invalid(errs)
	}
	comp := LoadCompany(ctx, s.db.Read())
	on, _ := parseDocDate(in.InvoicedOn)

	err = s.db.Tx(ctx, func(tx *sql.Tx) error {
		if existing, ok, err := lookupRequestKey(ctx, tx, in.RequestKey, "invoice", actor.UserID); err != nil {
			return err
		} else if ok {
			id, replay = existing, true
			return nil
		}
		if err := createInvoiceTx(ctx, tx, in, actor, comp, on, &id); err != nil {
			return err
		}
		return saveRequestKey(ctx, tx, in.RequestKey, "invoice", id, actor.UserID)
	})
	return id, replay, err
}

// createInvoiceTx は、作成中の請求書を、呼ぶ側のトランザクションの中で作る（CreateInvoice と、訂正版を作る CorrectInvoice で使う）。
// 作った請求書の ID を out に入れる。
func createInvoiceTx(ctx context.Context, tx *sql.Tx, in InvoiceInput, actor Actor, comp Company, on time.Time, out *int64) error {
	var id int64
	var cname string
	var closingDay, monthOffset, payDay int
	err := tx.QueryRowContext(ctx, `SELECT name, closing_day, payment_month_offset, payment_day
            FROM customer WHERE id = ? AND deleted_at IS NULL`, in.CustomerID).Scan(&cname, &closingDay, &monthOffset, &payDay)
	if errors.Is(err, sql.ErrNoRows) {
		return invalid(map[string]string{"customer_id": "お客様が見つかりません。"})
	}
	if err != nil {
		return err
	}
	if err := visibleCustomer(ctx, tx, actor.Guard.Customer, in.CustomerID); err != nil {
		return err
	}
	// 訂正版（修正インボイス）なら、訂正する前の請求書を確かめる（担当部署は前の請求書と同じにする）
	var correctsDept *int64
	var correctsNo string
	if in.CorrectsInvoiceID > 0 {
		var err error
		if correctsDept, correctsNo, err = checkCorrectable(ctx, tx, in.CorrectsInvoiceID, in.CustomerID); err != nil {
			return err
		}
		if strings.TrimSpace(in.CorrectionReason) == "" {
			return invalid(map[string]string{"correction_reason": "訂正する理由を入力してください（例: 宛先の会社名の誤り）。"})
		}
	}

	// 含める納品の担当部署（1 つにそろっていれば請求書もその部署にする）
	var common *int64
	first, mixed := true, false

	ids := append([]int64{}, in.DeliveryLineIDs...)
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	type src struct {
		line    DocLine
		orderID sql.NullInt64
	}
	var srcs []src
	for i, dlID := range ids {
		if i > 0 && ids[i-1] == dlID {
			return invalid(map[string]string{"delivery_line_ids": "同じ納品明細が 2 回指定されています。"})
		}
		var l DocLine
		var invoiced int
		var custID, deliveryID int64
		var dStatus, dno, deliveredOn string
		var orderID, deliveryDept sql.NullInt64
		err := tx.QueryRowContext(ctx, `
                SELECT dl.item_name, dl.spec, dl.quantity_milli, dl.unit, dl.unit_price, dl.tax_rate, dl.invoiced,
                       d.customer_id, d.status, d.delivery_no, d.delivered_on, d.order_id, d.id, d.department_id
                FROM delivery_line dl JOIN delivery d ON d.id = dl.delivery_id
                WHERE dl.id = ? AND d.deleted_at IS NULL`, dlID).
			Scan(&l.ItemName, &l.Spec, &l.QuantityMilli, &l.Unit, &l.UnitPrice, &l.TaxRate, &invoiced,
				&custID, &dStatus, &dno, &deliveredOn, &orderID, &deliveryID, &deliveryDept)
		if errors.Is(err, sql.ErrNoRows) {
			return invalid(map[string]string{"delivery_line_ids": "納品が見つかりません。画面を再読み込みしてください。"})
		}
		if err != nil {
			return err
		}
		// 見られない納品は「見つからない」と同じ扱い（ID を直接指定されても請求書に入れない）
		if ok, err := salesscope.CanSee(ctx, tx, salesscope.Delivery, deliveryID, actor.Guard.Refs); err != nil {
			return err
		} else if !ok {
			return invalid(map[string]string{"delivery_line_ids": "納品が見つかりません。画面を再読み込みしてください。"})
		}
		var d *int64
		if deliveryDept.Valid {
			v := deliveryDept.Int64
			d = &v
		}
		switch {
		case first:
			common, first = d, false
		case (common == nil) != (d == nil) || (common != nil && *common != *d):
			mixed = true
		}
		if custID != in.CustomerID {
			return invalid(map[string]string{"delivery_line_ids": "別のお客様の納品が含まれています。"})
		}
		if dStatus != DeliveryIssued {
			return stateError(CodeInvalidState, "納品 "+dno+" は取り消されているため請求できません。", "")
		}
		if invoiced == 1 {
			return stateError(CodeDoubleBilling,
				"納品 "+dno+" はすでに請求書 "+invoiceNoOfDeliveryLine(ctx, tx, dlID)+" に含まれています。二重に請求しないよう止めました。",
				"請求書の一覧で確認してください。")
		}
		res, err := tx.ExecContext(ctx, `UPDATE delivery_line SET invoiced = 1 WHERE id = ? AND invoiced = 0`, dlID)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return stateError(CodeDoubleBilling, "納品 "+dno+" は同時にほかの請求書へ入れられました。",
				"画面を再読み込みしてください。")
		}
		id := dlID
		l.DeliveryLineID = &id
		l.Note = "納品 " + dno + "（" + formatDateJP(deliveredOn) + "）"
		srcs = append(srcs, src{line: l, orderID: orderID})
	}

	lines := make([]DocLine, len(srcs))
	for i := range srcs {
		lines[i] = srcs[i].line
	}
	lines = NormalizeLines(lines)
	t := Compute(ToTaxLines(lines), in.Discount, comp.Rounding)

	due := in.PaymentDueOn
	if due == "" {
		due = DueDate(in.InvoicedOn, closingDay, monthOffset, payDay)
	}
	var dept *int64
	switch {
	case in.CorrectsInvoiceID > 0:
		dept = correctsDept
	case in.DepartmentSet:
		if dept, err = resolveDepartment(ctx, tx, actor.Guard, true, in.DepartmentID, nil, actor.UserID); err != nil {
			return err
		}
	case !mixed && actor.Guard.Assign.AllowsAssign(common):
		dept = common
	default:
		if dept, err = resolveDepartment(ctx, tx, actor.Guard, false, nil, nil, actor.UserID); err != nil {
			return err
		}
	}
	no, err := numbering.NextWithRetry(ctx, tx, numbering.CodeInvoice, on, comp.FiscalStart)
	if err != nil {
		return err
	}
	now := timeutil.NowString()
	res, err := tx.ExecContext(ctx, `
            INSERT INTO invoice
                (invoice_no, customer_id, department_id, invoiced_on, period_from, period_to, payment_due_on, status,
                 subtotal, discount, tax_total, total, paid_amount, note,
                 created_at, created_by, updated_at, updated_by)
            VALUES (?, ?, ?, ?, ?, ?, ?, 'draft', ?, ?, ?, ?, 0, ?, ?, ?, ?, ?)`,
		no, in.CustomerID, nullDept(dept), in.InvoicedOn, nullIfEmpty(in.PeriodFrom), nullIfEmpty(in.PeriodTo), nullIfEmpty(due),
		t.Subtotal, t.Discount, t.TaxTotal, t.Total, in.Note, now, actor.UserID, now, actor.UserID)
	if err != nil {
		return err
	}
	if id, err = res.LastInsertId(); err != nil {
		return err
	}
	for i, l := range lines {
		if _, err := tx.ExecContext(ctx, `
                INSERT INTO invoice_line
                    (invoice_id, line_no, delivery_line_id, order_id, item_name, spec, quantity_milli, unit,
                     unit_price, tax_rate, amount, note)
                VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			id, l.LineNo, l.DeliveryLineID, srcs[i].orderID, l.ItemName, l.Spec, l.QuantityMilli, l.Unit,
			l.UnitPrice, l.TaxRate, l.Amount, l.Note); err != nil {
			return translateDBError(err)
		}
	}
	if err := SaveTaxSummary(ctx, tx, "invoice", id, t.Rows); err != nil {
		return err
	}
	if in.CorrectsInvoiceID > 0 {
		if err := linkCorrection(ctx, tx, id, no, in.CorrectsInvoiceID, correctsNo, strings.TrimSpace(in.CorrectionReason), actor); err != nil {
			return err
		}
	}
	*out = id
	return audit.Write(ctx, tx, actor.entry(audit.ActionCreate, "invoice", id,
		fmt.Sprintf("請求書 %s を作成しました（%s／納品 %d 件分／%s）", no, cname, len(lines), FormatYen(t.Total)), nil))
}

func invoiceNoOfDeliveryLine(ctx context.Context, q store.Queryer, deliveryLineID int64) string {
	var no string
	_ = q.QueryRowContext(ctx, `SELECT i.invoice_no FROM invoice_line il JOIN invoice i ON i.id = il.invoice_id
        WHERE il.delivery_line_id = ? AND i.status <> 'cancelled' ORDER BY i.id DESC LIMIT 1`, deliveryLineID).Scan(&no)
	if no == "" {
		return "（不明）"
	}
	return no
}

// IssueInvoice は承認を使わない設定のときに、請求書を発行する。
func (s *Service) IssueInvoice(ctx context.Context, id int64, version int, actor Actor) error {
	if s.approvalRequired(ctx, TargetInvoiceIssue) {
		return stateError(CodeApprovalRequired,
			"請求書は、承認を受けてから発行する設定になっています。",
			"「発行の承認を申請する」を押してください。承認が終わると自動で発行されます。")
	}
	return s.db.Tx(ctx, func(tx *sql.Tx) error {
		var status string
		var v int
		err := tx.QueryRowContext(ctx, `SELECT status, version FROM invoice WHERE id = ? AND deleted_at IS NULL`, id).Scan(&status, &v)
		if errors.Is(err, sql.ErrNoRows) {
			return store.ErrNotFound
		}
		if err != nil {
			return err
		}
		if status != InvoiceDraft {
			return stateError(CodeInvalidState, "この請求書は発行できる状態ではありません（現在: "+InvoiceStatusLabel(status)+"）。", "")
		}
		if version != 0 && version != v {
			return store.ErrConflict
		}
		return issueInvoiceTx(ctx, tx, id, InvoiceDraft, actor.UserID, "")
	})
}

// issueInvoiceTx は請求書を「発行済み」にする。発行時点の自社情報を書き写す。
//
// あとで会社情報（住所・登録番号）を変えても、発行済みの請求書は変わらないようにするため。
func issueInvoiceTx(ctx context.Context, tx *sql.Tx, id int64, from string, actorID int64, note string) error {
	comp := LoadCompany(ctx, tx)
	address := comp.Address
	if comp.PostalCode != "" {
		address = "〒" + comp.PostalCode + " " + address
	}
	now := timeutil.NowString()
	res, err := tx.ExecContext(ctx, `
        UPDATE invoice SET status = 'issued', issuer_name = ?, issuer_address = ?, issuer_tel = ?, issuer_reg_no = ?,
            issued_at = ?, issue_count = 1, updated_at = ?, version = version + 1
        WHERE id = ? AND status = ? AND deleted_at IS NULL`,
		comp.Name, address, comp.Phone, comp.RegNo, now, now, id, from)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return stateError(CodeInvalidState, "請求書の状態がほかの操作で変わっています。", "画面を再読み込みしてください。")
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO invoice_issue_log (invoice_id, action, acted_at, acted_by, note)
        VALUES (?, 'issue', ?, ?, ?)`, id, now, actorID, note); err != nil {
		return err
	}
	// 発行した時点の請求書の内容（発行者・登録番号・宛先・明細・税率ごとの合計と消費税額・端数処理・振込先）を固定する。
	// 金額が明細から税率ごとに 1 回の端数処理で計算し直した金額と合わなければ、発行しない
	if _, err := freezeIssued(ctx, tx, DocInvoice, id, actorID, true); err != nil {
		return err
	}
	var no string
	_ = tx.QueryRowContext(ctx, `SELECT invoice_no FROM invoice WHERE id = ?`, id).Scan(&no)
	uid, tid := actorID, id
	return audit.Write(ctx, tx, audit.Entry{
		ActorUserID: &uid, Action: audit.ActionUpdate, TargetType: "invoice", TargetID: &tid,
		Summary: strings.TrimSpace("請求書 " + no + " を発行しました " + note),
	})
}

// SubmitInvoiceIssue は請求書の発行について承認を申請する。
func (s *Service) SubmitInvoiceIssue(ctx context.Context, id int64, comment string, actor Actor) (*approval.Request, error) {
	if s.approval == nil || !s.approvalRequired(ctx, TargetInvoiceIssue) {
		return nil, stateError(CodeApprovalNotUsed, "請求書の発行に承認を使わない設定です。", "「請求書を発行する」を押してください。")
	}
	var no, status, cname string
	var total int64
	err := s.db.Read().QueryRowContext(ctx, `SELECT i.invoice_no, i.status, c.name, i.total
        FROM invoice i JOIN customer c ON c.id = i.customer_id WHERE i.id = ? AND i.deleted_at IS NULL`, id).
		Scan(&no, &status, &cname, &total)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, store.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if status != InvoiceDraft {
		return nil, stateError(CodeInvalidState, "作成中の請求書だけ申請できます（現在: "+InvoiceStatusLabel(status)+"）。", "")
	}
	return s.approval.Submit(ctx, approval.SubmitInput{
		TargetType: TargetInvoiceIssue, TargetID: id,
		Title:  fmt.Sprintf("請求書の発行 %s　%s 様", no, cname),
		Amount: total, RequesterUserID: actor.UserID, Comment: comment,
		IP: actor.IP, UserAgent: actor.UserAgent, RequestID: actor.RequestID,
	})
}

// ReissueInvoice は請求書を再発行する（紛失時など）。回数と履歴を残す。
//
// 押し直し（同じ requestKey）では回数を増やさずに成功で返す（識別子は再発行と同じトランザクションで控える）。
// version は画面が読み込んだときの版。0 なら確かめない（画面からの要求は、ハンドラーが 0 を断る）。
func (s *Service) ReissueInvoice(ctx context.Context, id int64, reason string, version int, requestKey string, actor Actor) error {
	return s.db.Tx(ctx, func(tx *sql.Tx) error {
		if _, found, err := lookupRequestKey(ctx, tx, requestKey, "invoice_reissue", actor.UserID); err != nil || found {
			return err
		}
		var status, no string
		var v int
		err := tx.QueryRowContext(ctx, `SELECT status, invoice_no, version FROM invoice WHERE id = ? AND deleted_at IS NULL`, id).Scan(&status, &no, &v)
		if errors.Is(err, sql.ErrNoRows) {
			return store.ErrNotFound
		}
		if err != nil {
			return err
		}
		if status != InvoiceIssued {
			return stateError(CodeInvalidState, "発行済みの請求書だけ再発行できます。", "")
		}
		if version != 0 && version != v {
			return store.ErrConflict
		}
		now := timeutil.NowString()
		if _, err := tx.ExecContext(ctx, `UPDATE invoice SET issue_count = issue_count + 1, updated_at = ?, version = version + 1
            WHERE id = ?`, now, id); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `INSERT INTO invoice_issue_log (invoice_id, action, acted_at, acted_by, note)
            VALUES (?, 'reissue', ?, ?, ?)`, id, now, actor.UserID, strings.TrimSpace(reason))
		if err != nil {
			return err
		}
		logID, err := res.LastInsertId()
		if err != nil {
			return err
		}
		if err := saveRequestKey(ctx, tx, requestKey, "invoice_reissue", logID, actor.UserID); err != nil {
			return err
		}
		return audit.Write(ctx, tx, actor.entry(audit.ActionUpdate, "invoice", id,
			"請求書 "+no+" を再発行しました", map[string]any{"reason": reason}))
	})
}

// CancelInvoice は請求書を取り消す。
//
//   - 作成中 … そのまま取りやめられる（承認不要）
//   - 発行済み … 入金が無いことが条件。承認を使う設定なら承認の申請が必要
func (s *Service) CancelInvoice(ctx context.Context, id int64, reason string, version int, actor Actor) error {
	if strings.TrimSpace(reason) == "" {
		return invalid(map[string]string{"reason": "取り消す理由を入力してください。"})
	}
	var status string
	err := s.db.Read().QueryRowContext(ctx, `SELECT status FROM invoice WHERE id = ? AND deleted_at IS NULL`, id).Scan(&status)
	if errors.Is(err, sql.ErrNoRows) {
		return store.ErrNotFound
	}
	if err != nil {
		return err
	}
	switch status {
	case InvoiceCancelled:
		return stateError(CodeAlreadyCancelled, "この請求書はすでに取り消されています。", "")
	case InvoicePending:
		return stateError(CodeInvalidState, "発行の承認待ちです。", "申請を取り下げると作成中に戻ります。そのあと取りやめてください。")
	case InvoiceIssued:
		if s.approvalRequired(ctx, TargetInvoiceCancel) {
			return stateError(CodeApprovalRequired,
				"発行済みの請求書の取消は、承認を受けてから行う設定になっています。",
				"「取消の承認を申請する」を押してください。")
		}
	}
	return s.db.Tx(ctx, func(tx *sql.Tx) error {
		var v int
		if err := tx.QueryRowContext(ctx, `SELECT version FROM invoice WHERE id = ?`, id).Scan(&v); err != nil {
			return err
		}
		if version != 0 && version != v {
			return store.ErrConflict
		}
		return cancelInvoiceTx(ctx, tx, id, reason, actor.UserID)
	})
}

// SubmitInvoiceCancel は発行済みの請求書の取消について承認を申請する。
func (s *Service) SubmitInvoiceCancel(ctx context.Context, id int64, reason string, actor Actor) (*approval.Request, error) {
	if strings.TrimSpace(reason) == "" {
		return nil, invalid(map[string]string{"reason": "取り消す理由を入力してください。承認する人の判断材料になります。"})
	}
	if s.approval == nil || !s.approvalRequired(ctx, TargetInvoiceCancel) {
		return nil, stateError(CodeApprovalNotUsed, "請求書の取消に承認を使わない設定です。", "「請求書を取り消す」を押してください。")
	}
	var no, cname string
	var total int64
	err := s.db.Read().QueryRowContext(ctx, `SELECT i.invoice_no, c.name, i.total FROM invoice i
        JOIN customer c ON c.id = i.customer_id WHERE i.id = ? AND i.deleted_at IS NULL`, id).Scan(&no, &cname, &total)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, store.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if err := checkInvoiceCancellable(ctx, s.db.Read(), id); err != nil {
		return nil, err
	}
	return s.approval.Submit(ctx, approval.SubmitInput{
		TargetType: TargetInvoiceCancel, TargetID: id,
		Title:  fmt.Sprintf("請求書の取消 %s　%s 様", no, cname),
		Amount: total, RequesterUserID: actor.UserID, Comment: strings.TrimSpace(reason),
		IP: actor.IP, UserAgent: actor.UserAgent, RequestID: actor.RequestID,
	})
}

// checkInvoiceCancellable は取消の前提（発行済みか作成中で、入金が無い）を確かめる。
func checkInvoiceCancellable(ctx context.Context, q store.Queryer, id int64) error {
	var status string
	err := q.QueryRowContext(ctx, `SELECT status FROM invoice WHERE id = ? AND deleted_at IS NULL`, id).Scan(&status)
	if errors.Is(err, sql.ErrNoRows) {
		return store.ErrNotFound
	}
	if err != nil {
		return err
	}
	if status == InvoiceCancelled {
		return stateError(CodeAlreadyCancelled, "この請求書はすでに取り消されています。", "")
	}
	var paid int64
	if err := q.QueryRowContext(ctx, `
        SELECT COALESCE(SUM(pa.amount), 0) FROM payment_allocation pa JOIN payment p ON p.id = pa.payment_id
        WHERE pa.invoice_id = ? AND p.cancelled_at IS NULL AND p.deleted_at IS NULL`, id).Scan(&paid); err != nil {
		return err
	}
	if paid > 0 {
		return stateError(CodeHasPayments,
			"この請求書には入金が登録されています（"+FormatYen(paid)+"）。入金のある請求書は取り消せません。",
			"先に入金を取り消してから、請求書を取り消してください。")
	}
	var creditNo string
	_ = q.QueryRowContext(ctx, `SELECT credit_no FROM credit_note WHERE invoice_id = ? AND status = 'issued' AND deleted_at IS NULL
        ORDER BY id LIMIT 1`, id).Scan(&creditNo)
	if creditNo != "" {
		return stateError(CodeHasCreditNotes,
			"この請求書には返還請求書 "+creditNo+"（返品・値引き）があるため、取り消せません。",
			"先に返還請求書を取り消してから、請求書を取り消してください。")
	}
	return nil
}

// cancelInvoiceTx は請求書を取り消し、含まれていた納品明細を「未請求」に戻す。
func cancelInvoiceTx(ctx context.Context, tx *sql.Tx, id int64, reason string, actorID int64) error {
	if err := checkInvoiceCancellable(ctx, tx, id); err != nil {
		return err
	}
	now := timeutil.NowString()
	if _, err := tx.ExecContext(ctx, `
        UPDATE delivery_line SET invoiced = 0
        WHERE id IN (SELECT delivery_line_id FROM invoice_line WHERE invoice_id = ? AND delivery_line_id IS NOT NULL)`,
		id); err != nil {
		return err
	}
	res, err := tx.ExecContext(ctx, `
        UPDATE invoice SET status = 'cancelled', cancelled_at = ?, cancel_reason = ?, updated_at = ?, version = version + 1
        WHERE id = ? AND status <> 'cancelled'`, now, strings.TrimSpace(reason), now, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return stateError(CodeAlreadyCancelled, "この請求書はすでに取り消されています。", "")
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO invoice_issue_log (invoice_id, action, acted_at, acted_by, note)
        VALUES (?, 'cancel', ?, ?, ?)`, id, now, actorID, strings.TrimSpace(reason)); err != nil {
		return err
	}
	var no string
	_ = tx.QueryRowContext(ctx, `SELECT invoice_no FROM invoice WHERE id = ?`, id).Scan(&no)
	uid, tid := actorID, id
	return audit.Write(ctx, tx, audit.Entry{
		ActorUserID: &uid, Action: audit.ActionUpdate, TargetType: "invoice", TargetID: &tid,
		Summary: "請求書 " + no + " を取り消しました（含まれていた納品は未請求に戻りました）",
		Detail:  map[string]any{"reason": reason},
	})
}

func transitionInvoice(ctx context.Context, tx *sql.Tx, id int64, from, to string) error {
	res, err := tx.ExecContext(ctx, `UPDATE invoice SET status = ?, updated_at = ?, version = version + 1
        WHERE id = ? AND status = ? AND deleted_at IS NULL`, to, timeutil.NowString(), id, from)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return stateError(CodeInvalidState, "請求書の状態がほかの操作で変わっています。", "画面を再読み込みしてください。")
	}
	return nil
}

// ---------------------------------------------------------------------------
// 入金
// ---------------------------------------------------------------------------

// PaymentMethodLabel は入金方法の表示名を返す。
func PaymentMethodLabel(m string) string {
	switch m {
	case "transfer":
		return "振込"
	case "cash":
		return "現金"
	case "check":
		return "小切手・手形"
	case "offset":
		return "相殺"
	case "other":
		return "その他"
	default:
		return m
	}
}

// Allocation は入金の請求書への充当（消込）。
type Allocation struct {
	InvoiceID int64  `json:"invoice_id"`
	InvoiceNo string `json:"invoice_no"`
	Amount    int64  `json:"amount"`
}

// Payment は入金。
type Payment struct {
	ID             int64        `json:"id"`
	CustomerID     int64        `json:"customer_id"`
	CustomerName   string       `json:"customer_name"`
	DepartmentID   *int64       `json:"department_id"`
	DepartmentName string       `json:"department_name"`
	PaidOn         string       `json:"paid_on"`
	Amount         int64        `json:"amount"`
	Method         string       `json:"method"`
	MethodLabel    string       `json:"method_label"`
	Note           string       `json:"note"`
	Cancelled      bool         `json:"cancelled"`
	CancelledAt    string       `json:"cancelled_at"`
	CancelReason   string       `json:"cancel_reason"`
	CreatedAt      string       `json:"created_at"`
	Allocated      int64        `json:"allocated"`
	Unallocated    int64        `json:"unallocated"`
	Allocations    []Allocation `json:"allocations"`
	// HiddenAllocated は、見る権限の無い請求書へ充当した額（請求書の番号は出さない）
	HiddenAllocated int64 `json:"hidden_allocated"`
	// Receipts は、この入金で発行した領収書（取り消したものを含む）
	Receipts []ReceiptSummary `json:"receipts"`
}

// IssuedReceipt は、取り消していない領収書（あれば）。二重発行の注意に使う。
func (p Payment) IssuedReceipt() *ReceiptSummary {
	for i, r := range p.Receipts {
		if r.Status == ReceiptIssued {
			return &p.Receipts[i]
		}
	}
	return nil
}

// PaymentFilter は入金一覧の絞り込み条件。
type PaymentFilter struct {
	CustomerID int64
	// DepartmentID は担当部署での絞り込み（0 は指定なし、-1 は全社共通だけ）
	DepartmentID     int64
	From             string
	To               string
	IncludeCancelled bool
	Limit            int
	Offset           int
	// Sort は並べ替えの指定（PaymentSort の項目。ゼロ値はいつもの並び順）
	Sort SortSpec
	// Access は見られる入金の範囲、InvoiceAccess は充当先として番号を出してよい請求書の範囲（ゼロ値は何も出さない）
	Access        salesscope.Access
	InvoiceAccess salesscope.Access
}

// OutstandingInvoice は入金待ちの請求書。
type OutstandingInvoice struct {
	ID           int64  `json:"id"`
	InvoiceNo    string `json:"invoice_no"`
	InvoicedOn   string `json:"invoiced_on"`
	PaymentDueOn string `json:"payment_due_on"`
	Total        int64  `json:"total"`
	PaidAmount   int64  `json:"paid_amount"`
	// CreditedAmount は返還請求書（返品・値引き）の分
	CreditedAmount int64 `json:"credited_amount"`
	Outstanding    int64 `json:"outstanding"`
	Overdue        bool  `json:"overdue"`
}

// AllocationInput は充当の入力。
type AllocationInput struct {
	InvoiceID int64 `json:"invoice_id"`
	Amount    int64 `json:"amount"`
}

// PaymentInput は入金の登録の入力。
type PaymentInput struct {
	RequestKey   string
	CustomerID   int64
	PaidOn       string
	Amount       int64
	Method       string
	Note         string
	Allocations  []AllocationInput
	AutoAllocate bool
	// DepartmentID は担当部署（nil は全社共通）。DepartmentSet が false なら、
	// 充当する請求書の担当部署が 1 つにそろっていればその部署、そろわなければ操作した人の部署にする
	DepartmentID  *int64
	DepartmentSet bool
}

// OutstandingInvoices はそのお客様の入金待ちの請求書を、期限の早い順に返す（access の範囲だけ）。
func (s *Service) OutstandingInvoices(ctx context.Context, customerID int64, access salesscope.Access) ([]OutstandingInvoice, error) {
	return outstandingInvoices(ctx, s.db.Read(), customerID, access)
}

func outstandingInvoices(ctx context.Context, q store.Queryer, customerID int64, access salesscope.Access) ([]OutstandingInvoice, error) {
	scope, scopeArgs := access.Clause(salesscope.Invoice, "i")
	rows, err := q.QueryContext(ctx, `
        SELECT i.id, i.invoice_no, i.invoiced_on, COALESCE(i.payment_due_on, ''), i.total, i.paid_amount, i.credited_amount
        FROM invoice i
        WHERE i.customer_id = ? AND i.status = 'issued' AND i.deleted_at IS NULL
          AND i.total > i.paid_amount + i.credited_amount AND `+scope+`
        ORDER BY COALESCE(i.payment_due_on, i.invoiced_on), i.id`, append([]any{customerID}, scopeArgs...)...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	now := today()
	out := []OutstandingInvoice{}
	for rows.Next() {
		var o OutstandingInvoice
		if err := rows.Scan(&o.ID, &o.InvoiceNo, &o.InvoicedOn, &o.PaymentDueOn, &o.Total, &o.PaidAmount, &o.CreditedAmount); err != nil {
			return nil, err
		}
		o.Outstanding = o.Total - o.PaidAmount - o.CreditedAmount
		o.Overdue = o.PaymentDueOn != "" && o.PaymentDueOn < now
		out = append(out, o)
	}
	return out, rows.Err()
}

// CreatePayment は入金を登録し、請求書へ充当する（一部入金にも対応）。
//
// 請求の残高を超える充当は拒否する（DB のトリガでも守っている）。
// 充当しきれなかった金額は「未充当」として残り、売上（入金日ベース）には数えない。
func (s *Service) CreatePayment(ctx context.Context, in PaymentInput, actor Actor) (id int64, replay bool, err error) {
	errs := map[string]string{}
	if in.CustomerID <= 0 {
		errs["customer_id"] = "お客様を選んでください。"
	}
	if !isDate(in.PaidOn) {
		errs["paid_on"] = "入金日を入力してください。"
	}
	if in.Amount <= 0 {
		errs["amount"] = "入金額を入力してください（0 より大きい金額）。"
	}
	switch in.Method {
	case "transfer", "cash", "check", "offset", "other":
	case "":
		in.Method = "transfer"
	default:
		errs["method"] = "入金方法を選んでください。"
	}
	var allocSum int64
	seen := map[int64]bool{}
	for _, a := range in.Allocations {
		if a.Amount < 0 {
			errs["allocations"] = "充当額にマイナスは入力できません。"
		}
		if a.Amount == 0 {
			continue
		}
		if seen[a.InvoiceID] {
			errs["allocations"] = "同じ請求書が 2 回指定されています。"
		}
		seen[a.InvoiceID] = true
		allocSum += a.Amount
	}
	if in.Amount > 0 && allocSum > in.Amount {
		errs["allocations"] = fmt.Sprintf("充当額の合計（%s）が入金額（%s）を超えています。", FormatYen(allocSum), FormatYen(in.Amount))
	}
	if len(errs) > 0 {
		return 0, false, invalid(errs)
	}

	err = s.db.Tx(ctx, func(tx *sql.Tx) error {
		if existing, ok, err := lookupRequestKey(ctx, tx, in.RequestKey, "payment", actor.UserID); err != nil {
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

		allocs := []AllocationInput{}
		for _, a := range in.Allocations {
			if a.Amount > 0 {
				allocs = append(allocs, a)
			}
		}
		if len(allocs) == 0 && in.AutoAllocate {
			// 自動の充当も、見られる請求書だけに行う
			outs, err := outstandingInvoices(ctx, tx, in.CustomerID, actor.Guard.Refs)
			if err != nil {
				return err
			}
			left := in.Amount
			for _, o := range outs {
				if left <= 0 {
					break
				}
				a := o.Outstanding
				if a > left {
					a = left
				}
				allocs = append(allocs, AllocationInput{InvoiceID: o.ID, Amount: a})
				left -= a
			}
		}

		var common *int64
		first, mixed := true, false
		for _, a := range allocs {
			var custID, total, paid, credited int64
			var status, no string
			var idept sql.NullInt64
			err := tx.QueryRowContext(ctx, `SELECT customer_id, status, invoice_no, total, paid_amount, credited_amount, department_id
                FROM invoice WHERE id = ? AND deleted_at IS NULL`, a.InvoiceID).Scan(&custID, &status, &no, &total, &paid, &credited, &idept)
			// いま請求している額（返品・値引きの返還請求書の分を引いた額）
			total -= credited
			if errors.Is(err, sql.ErrNoRows) {
				return invalid(map[string]string{"allocations": "請求書が見つかりません。"})
			}
			if err != nil {
				return err
			}
			// 見られない請求書は「見つからない」と同じ扱い（ID を直接指定されても充当しない）
			if ok, err := salesscope.CanSee(ctx, tx, salesscope.Invoice, a.InvoiceID, actor.Guard.Refs); err != nil {
				return err
			} else if !ok {
				return invalid(map[string]string{"allocations": "請求書が見つかりません。"})
			}
			var d *int64
			if idept.Valid {
				v := idept.Int64
				d = &v
			}
			switch {
			case first:
				common, first = d, false
			case (common == nil) != (d == nil) || (common != nil && *common != *d):
				mixed = true
			}
			if custID != in.CustomerID {
				return invalid(map[string]string{"allocations": "別のお客様の請求書が含まれています。"})
			}
			if status != InvoiceIssued {
				return stateError(CodeInvalidState, "請求書 "+no+" は発行済みではないため、入金を充当できません（現在: "+InvoiceStatusLabel(status)+"）。", "")
			}
			if a.Amount > total-paid {
				return stateError(CodeOverAllocation,
					fmt.Sprintf("請求書 %s の残高は %s です。それを超えて充当することはできません。", no, FormatYen(total-paid)),
					"充当額を残高以下にしてください。")
			}
		}

		var dept *int64
		switch {
		case in.DepartmentSet:
			if dept, err = resolveDepartment(ctx, tx, actor.Guard, true, in.DepartmentID, nil, actor.UserID); err != nil {
				return err
			}
		case !first && !mixed && actor.Guard.Assign.AllowsAssign(common):
			dept = common
		default:
			if dept, err = resolveDepartment(ctx, tx, actor.Guard, false, nil, nil, actor.UserID); err != nil {
				return err
			}
		}
		now := timeutil.NowString()
		res, err := tx.ExecContext(ctx, `
            INSERT INTO payment (customer_id, department_id, paid_on, amount, method, note, created_at, created_by, updated_at, updated_by)
            VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			in.CustomerID, nullDept(dept), in.PaidOn, in.Amount, in.Method, in.Note, now, actor.UserID, now, actor.UserID)
		if err != nil {
			return err
		}
		if id, err = res.LastInsertId(); err != nil {
			return err
		}
		for _, a := range allocs {
			if _, err := tx.ExecContext(ctx, `INSERT INTO payment_allocation (payment_id, invoice_id, amount, created_at, created_by)
                VALUES (?, ?, ?, ?, ?)`, id, a.InvoiceID, a.Amount, now, actor.UserID); err != nil {
				return translateDBError(err)
			}
			if err := recomputeInvoicePaid(ctx, tx, a.InvoiceID); err != nil {
				return err
			}
		}
		if err := saveRequestKey(ctx, tx, in.RequestKey, "payment", id, actor.UserID); err != nil {
			return err
		}
		return audit.Write(ctx, tx, actor.entry(audit.ActionCreate, "payment", id,
			fmt.Sprintf("入金を登録しました（%s／%s／%s）", cname, formatDateJP(in.PaidOn), FormatYen(in.Amount)),
			map[string]any{"allocations": allocs}))
	})
	return id, replay, err
}

// CancelPayment は入金を取り消す。行は残し、取消の印と理由を記録する。
func (s *Service) CancelPayment(ctx context.Context, id int64, reason string, actor Actor) error {
	if strings.TrimSpace(reason) == "" {
		return invalid(map[string]string{"reason": "取り消す理由を入力してください（例: 金額の入力間違い）。"})
	}
	return s.db.Tx(ctx, func(tx *sql.Tx) error {
		var cancelled sql.NullString
		var amount int64
		var paidOn string
		err := tx.QueryRowContext(ctx, `SELECT cancelled_at, amount, paid_on FROM payment WHERE id = ? AND deleted_at IS NULL`,
			id).Scan(&cancelled, &amount, &paidOn)
		if errors.Is(err, sql.ErrNoRows) {
			return store.ErrNotFound
		}
		if err != nil {
			return err
		}
		if cancelled.Valid {
			return stateError(CodeAlreadyCancelled, "この入金はすでに取り消されています。", "")
		}
		now := timeutil.NowString()
		if _, err := tx.ExecContext(ctx, `UPDATE payment SET cancelled_at = ?, cancel_reason = ?, updated_at = ?,
            updated_by = ?, version = version + 1 WHERE id = ? AND cancelled_at IS NULL`,
			now, strings.TrimSpace(reason), now, actor.UserID, id); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `SELECT invoice_id FROM payment_allocation WHERE payment_id = ?`, id)
		if err != nil {
			return err
		}
		var invoiceIDs []int64
		for rows.Next() {
			var iid int64
			if err := rows.Scan(&iid); err != nil {
				_ = rows.Close()
				return err
			}
			invoiceIDs = append(invoiceIDs, iid)
		}
		_ = rows.Close()
		for _, iid := range invoiceIDs {
			if err := recomputeInvoicePaid(ctx, tx, iid); err != nil {
				return err
			}
		}
		return audit.Write(ctx, tx, actor.entry(audit.ActionUpdate, "payment", id,
			fmt.Sprintf("入金（%s／%s）を取り消しました", formatDateJP(paidOn), FormatYen(amount)),
			map[string]any{"reason": reason}))
	})
}

// recomputeInvoicePaid は請求書の入金済額を、有効な充当の合計から計算し直す。
//
// 足し引きで更新せず毎回合計から求める。取消や再送があっても値がずれないようにするため。
func recomputeInvoicePaid(ctx context.Context, tx *sql.Tx, invoiceID int64) error {
	_, err := tx.ExecContext(ctx, `
        UPDATE invoice SET paid_amount = (
            SELECT COALESCE(SUM(pa.amount), 0) FROM payment_allocation pa JOIN payment p ON p.id = pa.payment_id
            WHERE pa.invoice_id = invoice.id AND p.cancelled_at IS NULL AND p.deleted_at IS NULL
        ), updated_at = ?
        WHERE id = ?`, timeutil.NowString(), invoiceID)
	return err
}

// ListPayments は入金の一覧を返す。
func (s *Service) ListPayments(ctx context.Context, f PaymentFilter) ([]Payment, int, error) {
	scope, scopeArgs := f.Access.Clause(salesscope.Payment, "p")
	where := []string{"p.deleted_at IS NULL", scope}
	args := append([]any{}, scopeArgs...)
	switch {
	case f.DepartmentID > 0:
		where = append(where, "p.department_id = ?")
		args = append(args, f.DepartmentID)
	case f.DepartmentID < 0:
		where = append(where, "p.department_id IS NULL")
	}
	if !f.IncludeCancelled {
		where = append(where, "p.cancelled_at IS NULL")
	}
	if f.CustomerID > 0 {
		where = append(where, "p.customer_id = ?")
		args = append(args, f.CustomerID)
	}
	if f.From != "" {
		where = append(where, "p.paid_on >= ?")
		args = append(args, f.From)
	}
	if f.To != "" {
		where = append(where, "p.paid_on <= ?")
		args = append(args, f.To)
	}
	clause := strings.Join(where, " AND ")
	q := s.db.Read()
	var total int
	if err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM payment p WHERE `+clause, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	limit, offset := normalizePage(f.Limit, f.Offset)
	rows, err := q.QueryContext(ctx, `
        SELECT p.id, p.customer_id, c.name, p.department_id, COALESCE(dp.name, ''),
               p.paid_on, p.amount, p.method, p.note,
               COALESCE(p.cancelled_at, ''), p.cancel_reason, p.created_at,
               (SELECT COALESCE(SUM(amount), 0) FROM payment_allocation WHERE payment_id = p.id)
        FROM payment p JOIN customer c ON c.id = p.customer_id
        LEFT JOIN department dp ON dp.id = p.department_id
        WHERE `+clause+`
        ORDER BY `+PaymentSort.OrderBy(f.Sort)+` LIMIT ? OFFSET ?`, append(args, limit, offset)...)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = rows.Close() }()
	list := []Payment{}
	for rows.Next() {
		var p Payment
		if err := rows.Scan(&p.ID, &p.CustomerID, &p.CustomerName, &p.DepartmentID, &p.DepartmentName,
			&p.PaidOn, &p.Amount, &p.Method, &p.Note,
			&p.CancelledAt, &p.CancelReason, &p.CreatedAt, &p.Allocated); err != nil {
			return nil, 0, err
		}
		p.MethodLabel = PaymentMethodLabel(p.Method)
		p.Cancelled = p.CancelledAt != ""
		p.Unallocated = p.Amount - p.Allocated
		p.Allocations = []Allocation{}
		p.Receipts = []ReceiptSummary{}
		list = append(list, p)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	ids := make([]int64, 0, len(list))
	for _, p := range list {
		ids = append(ids, p.ID)
	}
	receipts, err := ReceiptsOfPayments(ctx, q, ids)
	if err != nil {
		return nil, 0, err
	}
	for i := range list {
		if rs := receipts[list[i].ID]; len(rs) > 0 {
			list[i].Receipts = rs
		}
		list[i].Allocations = paymentAllocations(ctx, q, list[i].ID, f.InvoiceAccess)
		shown := int64(0)
		for _, a := range list[i].Allocations {
			shown += a.Amount
		}
		list[i].HiddenAllocated = list[i].Allocated - shown
	}
	return list, total, nil
}

// paymentAllocations は入金の充当先を返す。見る権限の無い請求書は返さない（呼び出し側で「ほかの請求書」の額として示す）。
func paymentAllocations(ctx context.Context, q store.Queryer, paymentID int64, access salesscope.Access) []Allocation {
	out := []Allocation{}
	scope, scopeArgs := access.Clause(salesscope.Invoice, "i")
	rows, err := q.QueryContext(ctx, `SELECT pa.invoice_id, i.invoice_no, pa.amount FROM payment_allocation pa
        JOIN invoice i ON i.id = pa.invoice_id WHERE pa.payment_id = ? AND `+scope+` ORDER BY pa.id`,
		append([]any{paymentID}, scopeArgs...)...)
	if err != nil {
		return out
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var a Allocation
		if rows.Scan(&a.InvoiceID, &a.InvoiceNo, &a.Amount) == nil {
			out = append(out, a)
		}
	}
	return out
}
