package purchase

// 仕入計上（買掛のもと）と、仕入返品。
//
// **金額は相手が決める。**発注のときの金額（order_amount）も一緒に控えて、
// 相手の請求額との差を画面に出す。
//
// **経費精算と二重に計上しない。**社員の立て替えから起票した仕入には
// 買掛を作らない（払う相手が仕入先ではなく社員のため）。
// 同じ立て替えから 2 回起票することも、DB の一意で止める。

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"gyomu/app/internal/audit"
	"gyomu/app/internal/biz"
	"gyomu/app/internal/numbering"
	"gyomu/app/internal/sales"
	"gyomu/app/internal/store"
)

// 仕入の状態と種類。
const (
	PUdraft     = "draft"
	PUconfirmed = "confirmed"
	PUcancelled = "cancelled"

	KindPurchase = "purchase"
	KindReturn   = "return"
)

var puStatusLabels = map[string]string{
	PUdraft: "作成中", PUconfirmed: "計上済み", PUcancelled: "取消",
}

// PurchaseStatusLabel は仕入の状態の表示名。
func PurchaseStatusLabel(s string) string {
	if v, ok := puStatusLabels[s]; ok {
		return v
	}
	return s
}

// KindLabel は仕入の種類の表示名。
func KindLabel(k string) string {
	if k == KindReturn {
		return "仕入返品"
	}
	return "仕入"
}

// Purchase は仕入 1 件。
type Purchase struct {
	ID              int64  `json:"id"`
	PurchaseNo      string `json:"purchase_no"`
	SupplierID      int64  `json:"supplier_id"`
	SupplierName    string `json:"supplier_name"`
	GoodsReceiptID  *int64 `json:"goods_receipt_id"`
	ReceiptNo       string `json:"receipt_no"`
	PurchaseOrderID *int64 `json:"purchase_order_id"`
	OrderNo         string `json:"order_no"`
	PurchasedOn     string `json:"purchased_on"`
	Kind            string `json:"kind"`
	KindLabel       string `json:"kind_label"`
	Status          string `json:"status"`
	StatusLabel     string `json:"status_label"`
	Subtotal        int64  `json:"subtotal"`
	TaxTotal        int64  `json:"tax_total"`
	Total           int64  `json:"total"`
	// OrderAmount は発注のときの金額。Total との差を画面に出す
	OrderAmount int64 `json:"order_amount"`
	// AmountDiff は 相手の請求額 − 発注額（プラスなら高くなっている）
	AmountDiff        int64   `json:"amount_diff"`
	SupplierInvoiceNo string  `json:"supplier_invoice_no"`
	ExpenseClaimID    *int64  `json:"expense_claim_id"`
	ExpenseClaimNo    string  `json:"expense_claim_no"`
	Note              string  `json:"note"`
	ConfirmedAt       *string `json:"confirmed_at"`
	CancelledAt       *string `json:"cancelled_at"`
	CancelReason      string  `json:"cancel_reason"`
	Version           int     `json:"version"`

	Lines []PurchaseLine `json:"lines,omitempty"`
	// Payable はこの仕入から立てた買掛（立て替えのときは nil）
	Payable *Payable `json:"payable"`
	// EtransCount は、電子取引データ保存に紐づけた相手の書類の件数
	EtransCount int `json:"etrans_count"`
}

// PurchaseLine は仕入の明細。
type PurchaseLine struct {
	ID                  int64  `json:"id"`
	LineNo              int    `json:"line_no"`
	PurchaseOrderLineID *int64 `json:"purchase_order_line_id"`
	ItemID              *int64 `json:"item_id"`
	ItemName            string `json:"item_name"`
	Spec                string `json:"spec"`
	QuantityMilli       int64  `json:"quantity_milli"`
	Unit                string `json:"unit"`
	UnitPrice           int64  `json:"unit_price"`
	TaxRate             int    `json:"tax_rate"`
	Amount              int64  `json:"amount"`
	ExpenseCategory     string `json:"expense_category"`
	// ProjectID / CostCategory は、案件の原価につなぐとき（連携。使わない会社では空）
	ProjectID    *int64 `json:"project_id"`
	ProjectName  string `json:"project_name,omitempty"`
	CostCategory string `json:"cost_category"`
	Note         string `json:"note"`
}

// PurchaseInput は仕入の入力。
type PurchaseInput struct {
	SupplierID        int64               `json:"supplier_id"`
	GoodsReceiptID    *int64              `json:"goods_receipt_id"`
	PurchaseOrderID   *int64              `json:"purchase_order_id"`
	PurchasedOn       string              `json:"purchased_on"`
	Kind              string              `json:"kind"`
	SupplierInvoiceNo string              `json:"supplier_invoice_no"`
	ExpenseClaimID    *int64              `json:"expense_claim_id"`
	Note              string              `json:"note"`
	Lines             []PurchaseLineInput `json:"lines"`
	Version           int                 `json:"version"`
}

// PurchaseLineInput は仕入明細の入力。
type PurchaseLineInput struct {
	PurchaseOrderLineID *int64 `json:"purchase_order_line_id"`
	ItemID              *int64 `json:"item_id"`
	ItemName            string `json:"item_name"`
	Spec                string `json:"spec"`
	QuantityMilli       int64  `json:"quantity_milli"`
	Unit                string `json:"unit"`
	UnitPrice           int64  `json:"unit_price"`
	TaxRate             int    `json:"tax_rate"`
	ExpenseCategory     string `json:"expense_category"`
	// ProjectID / CostCategory は、案件の原価につなぐとき（連携。使わない会社では空）
	ProjectID    *int64 `json:"project_id"`
	ProjectName  string `json:"project_name,omitempty"`
	CostCategory string `json:"cost_category"`
	Note         string `json:"note"`
}

// ListPurchases は仕入の一覧。
func (s *Service) ListPurchases(ctx context.Context, f OrderFilter, kind string) ([]Purchase, error) {
	where := []string{"1=1"}
	args := []any{}
	if f.Status != "" && f.Status != "all" {
		where = append(where, "p.status = ?")
		args = append(args, f.Status)
	}
	if kind != "" && kind != "all" {
		where = append(where, "p.kind = ?")
		args = append(args, kind)
	}
	if f.SupplierID > 0 {
		where = append(where, "p.supplier_id = ?")
		args = append(args, f.SupplierID)
	}
	if f.From != "" {
		where = append(where, "p.purchased_on >= ?")
		args = append(args, f.From)
	}
	if f.To != "" {
		where = append(where, "p.purchased_on <= ?")
		args = append(args, f.To)
	}
	if kw := strings.TrimSpace(f.Keyword); kw != "" {
		where = append(where, `(p.purchase_no LIKE ? ESCAPE '\' OR sp.name LIKE ? ESCAPE '\'
            OR p.supplier_invoice_no LIKE ? ESCAPE '\' OR p.note LIKE ? ESCAPE '\')`)
		like := "%" + escapeLike(kw) + "%"
		args = append(args, like, like, like, like)
	}
	limit := f.Limit
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := s.db.Read().QueryContext(ctx, purchaseSelect+`
         WHERE `+strings.Join(where, " AND ")+`
         ORDER BY p.purchased_on DESC, p.id DESC LIMIT ? OFFSET ?`, append(args, limit, f.Offset)...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	list := []Purchase{}
	for rows.Next() {
		p, err := scanPurchase(rows)
		if err != nil {
			return nil, err
		}
		list = append(list, p)
	}
	return list, rows.Err()
}

const purchaseSelect = `
        SELECT p.id, p.purchase_no, p.supplier_id, sp.name, p.goods_receipt_id, COALESCE(g.receipt_no,''),
               p.purchase_order_id, COALESCE(o.order_no,''), p.purchased_on, p.kind, p.status,
               p.subtotal, p.tax_total, p.total, p.order_amount, p.supplier_invoice_no,
               p.expense_claim_id, COALESCE(ec.claim_no,''), p.note,
               p.confirmed_at, p.cancelled_at, p.cancel_reason, p.version,
               (SELECT COUNT(*) FROM electronic_transaction_link el
                 WHERE el.doc_type = 'purchase' AND el.doc_id = p.id)
          FROM purchase p
          JOIN supplier sp ON sp.id = p.supplier_id
          LEFT JOIN goods_receipt g ON g.id = p.goods_receipt_id
          LEFT JOIN purchase_order o ON o.id = p.purchase_order_id
          LEFT JOIN expense_claim ec ON ec.id = p.expense_claim_id`

func scanPurchase(row scanner) (Purchase, error) {
	var p Purchase
	err := row.Scan(&p.ID, &p.PurchaseNo, &p.SupplierID, &p.SupplierName, &p.GoodsReceiptID, &p.ReceiptNo,
		&p.PurchaseOrderID, &p.OrderNo, &p.PurchasedOn, &p.Kind, &p.Status,
		&p.Subtotal, &p.TaxTotal, &p.Total, &p.OrderAmount, &p.SupplierInvoiceNo,
		&p.ExpenseClaimID, &p.ExpenseClaimNo, &p.Note,
		&p.ConfirmedAt, &p.CancelledAt, &p.CancelReason, &p.Version, &p.EtransCount)
	p.StatusLabel = PurchaseStatusLabel(p.Status)
	p.KindLabel = KindLabel(p.Kind)
	if p.OrderAmount > 0 {
		p.AmountDiff = p.Total - p.OrderAmount
	}
	return p, err
}

// GetPurchase は仕入 1 件（明細・買掛つき）。
func (s *Service) GetPurchase(ctx context.Context, id int64) (*Purchase, error) {
	p, err := scanPurchase(s.db.Read().QueryRowContext(ctx, purchaseSelect+` WHERE p.id = ?`, id))
	if err != nil {
		return nil, err
	}
	rows, err := s.db.Read().QueryContext(ctx, `
        SELECT l.id, l.line_no, l.purchase_order_line_id, l.item_id, l.item_name, l.spec, l.quantity_milli, l.unit,
               l.unit_price, l.tax_rate, l.amount, l.expense_category, l.note,
               l.project_id, COALESCE(pj.name,''), l.cost_category
          FROM purchase_line l LEFT JOIN project pj ON pj.id = l.project_id
         WHERE l.purchase_id = ? ORDER BY l.line_no`, id)
	if err != nil {
		return nil, err
	}
	p.Lines = []PurchaseLine{}
	for rows.Next() {
		var l PurchaseLine
		if err := rows.Scan(&l.ID, &l.LineNo, &l.PurchaseOrderLineID, &l.ItemID, &l.ItemName, &l.Spec,
			&l.QuantityMilli, &l.Unit, &l.UnitPrice, &l.TaxRate, &l.Amount,
			&l.ExpenseCategory, &l.Note,
			&l.ProjectID, &l.ProjectName, &l.CostCategory); err != nil {
			_ = rows.Close()
			return nil, err
		}
		p.Lines = append(p.Lines, l)
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	pay, err := s.payableOfPurchase(ctx, id)
	if err != nil {
		return nil, err
	}
	p.Payable = pay
	return &p, nil
}

// PrepareFromReceipt は、検収した入荷から仕入の下書きの中身を作る。
//
// **数えるのは検収した量**（届いた量ではない）。単価は発注の単価を初期値にする。
// 相手の請求額が違えば、画面で直せる。
func (s *Service) PrepareFromReceipt(ctx context.Context, receiptID int64) (*PurchaseInput, error) {
	var supplierID, orderID int64
	var status, receivedOn string
	switch err := s.db.Read().QueryRowContext(ctx,
		`SELECT supplier_id, purchase_order_id, status, received_on FROM goods_receipt WHERE id = ?`,
		receiptID).Scan(&supplierID, &orderID, &status, &receivedOn); {
	case isNoRows(err):
		return nil, store.ErrNotFound
	case err != nil:
		return nil, err
	}
	if status != GRconfirmed {
		return nil, biz.State(CodeInvalidState,
			"検収の終わった入荷からだけ仕入を起こせます（いま: "+ReceiptStatusLabel(status)+"）。",
			"先に入荷の画面で「検収する」を押してください。")
	}
	var already int
	if err := s.db.Read().QueryRowContext(ctx,
		`SELECT COUNT(*) FROM purchase WHERE goods_receipt_id = ? AND status <> 'cancelled'`,
		receiptID).Scan(&already); err != nil {
		return nil, err
	}
	if already > 0 {
		return nil, biz.State(CodeDoubleCount,
			"この入荷からはすでに仕入を起こしています。",
			"同じ入荷を二重に計上しないため、既にある仕入を開いてください。")
	}
	in := &PurchaseInput{
		SupplierID: supplierID, GoodsReceiptID: &receiptID, PurchaseOrderID: &orderID,
		PurchasedOn: receivedOn, Kind: KindPurchase,
	}
	rows, err := s.db.Read().QueryContext(ctx, `
        SELECT gl.purchase_order_line_id, l.item_id, l.item_name, l.spec, gl.accepted_milli, l.unit,
               l.unit_price, l.tax_rate, l.expense_category, l.project_id, l.cost_category
          FROM goods_receipt_line gl JOIN purchase_order_line l ON l.id = gl.purchase_order_line_id
         WHERE gl.goods_receipt_id = ? AND gl.accepted_milli > 0 ORDER BY l.line_no`, receiptID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var l PurchaseLineInput
		if err := rows.Scan(&l.PurchaseOrderLineID, &l.ItemID, &l.ItemName, &l.Spec, &l.QuantityMilli,
			&l.Unit, &l.UnitPrice, &l.TaxRate, &l.ExpenseCategory, &l.ProjectID, &l.CostCategory); err != nil {
			return nil, err
		}
		in.Lines = append(in.Lines, l)
	}
	return in, rows.Err()
}

// SavePurchase は仕入を作る・直す（**作成中のときだけ**）。
func (s *Service) SavePurchase(ctx context.Context, id int64, in PurchaseInput, actor biz.Actor) (int64, error) {
	lines, err := normalizePurchaseLines(&in)
	if err != nil {
		return 0, err
	}
	company := sales.LoadCompany(ctx, s.db.Read())
	taxLines := make([]sales.Line, 0, len(lines))
	for _, l := range lines {
		taxLines = append(taxLines, sales.Line{TaxRate: l.TaxRate, Amount: sales.LineAmount(l.UnitPrice, l.QuantityMilli)})
	}
	totals := sales.Compute(taxLines, 0, company.Rounding)

	var outID int64
	err = s.db.Tx(ctx, func(tx *sql.Tx) error {
		now := s.nowStr()
		// 立て替え（経費精算）から起こすときの決まり
		if in.ExpenseClaimID != nil {
			if err := checkExpenseClaim(ctx, tx, *in.ExpenseClaimID, id); err != nil {
				return err
			}
		}
		orderAmount, err := orderAmountFor(ctx, tx, in.PurchaseOrderID, lines, company.Rounding)
		if err != nil {
			return err
		}
		if id > 0 {
			var status string
			var v int
			switch err := tx.QueryRowContext(ctx,
				`SELECT status, version FROM purchase WHERE id = ?`, id).Scan(&status, &v); {
			case isNoRows(err):
				return store.ErrNotFound
			case err != nil:
				return err
			}
			if status != PUdraft {
				return biz.State(CodeInvalidState,
					"この仕入は直せる状態ではありません（いま: "+PurchaseStatusLabel(status)+"）。",
					"計上したあとに直すときは、取り消してから作り直してください。")
			}
			if in.Version != 0 && in.Version != v {
				return store.ErrConflict
			}
			if _, err := tx.ExecContext(ctx, `
                UPDATE purchase SET supplier_id = ?, goods_receipt_id = ?, purchase_order_id = ?,
                       purchased_on = ?, kind = ?, subtotal = ?, tax_total = ?, total = ?, order_amount = ?,
                       supplier_invoice_no = ?, expense_claim_id = ?, note = ?,
                       updated_at = ?, updated_by = ?, version = version + 1 WHERE id = ?`,
				in.SupplierID, in.GoodsReceiptID, in.PurchaseOrderID, in.PurchasedOn, in.Kind,
				totals.Subtotal, totals.TaxTotal, totals.Total, orderAmount,
				in.SupplierInvoiceNo, in.ExpenseClaimID, in.Note, now, actor.UserID, id); err != nil {
				return translatePurchaseErr(err)
			}
			outID = id
			if _, err := tx.ExecContext(ctx, `DELETE FROM purchase_line WHERE purchase_id = ?`, id); err != nil {
				return err
			}
		} else {
			no, err := numbering.NextWithRetry(ctx, tx, "purchase", s.now(), company.FiscalStart)
			if err != nil {
				return err
			}
			res, err := tx.ExecContext(ctx, `
                INSERT INTO purchase (purchase_no, supplier_id, goods_receipt_id, purchase_order_id,
                        purchased_on, kind, status, subtotal, tax_total, total, order_amount,
                        supplier_invoice_no, expense_claim_id, note, created_at, created_by, updated_at, updated_by)
                VALUES (?,?,?,?,?,?,'draft',?,?,?,?,?,?,?,?,?,?,?)`,
				no, in.SupplierID, in.GoodsReceiptID, in.PurchaseOrderID, in.PurchasedOn, in.Kind,
				totals.Subtotal, totals.TaxTotal, totals.Total, orderAmount,
				in.SupplierInvoiceNo, in.ExpenseClaimID, in.Note, now, actor.UserID, now, actor.UserID)
			if err != nil {
				return translatePurchaseErr(err)
			}
			outID, _ = res.LastInsertId()
		}
		for i, l := range lines {
			if _, err := tx.ExecContext(ctx, `
                INSERT INTO purchase_line (purchase_id, line_no, purchase_order_line_id, item_id, item_name,
                        spec, quantity_milli, unit, unit_price, tax_rate, amount, expense_category, note,
                        project_id, cost_category)
                VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
				outID, i+1, l.PurchaseOrderLineID, l.ItemID, l.ItemName, l.Spec, l.QuantityMilli, l.Unit,
				l.UnitPrice, l.TaxRate, sales.LineAmount(l.UnitPrice, l.QuantityMilli),
				l.ExpenseCategory, l.Note, l.ProjectID, l.CostCategory); err != nil {
				return err
			}
		}
		what := "登録"
		if id > 0 {
			what = "変更"
		}
		return audit.Write(ctx, tx, actor.Entry(audit.ActionUpdate, "purchase", outID,
			fmt.Sprintf("%sを%sしました（%d 円）", KindLabel(in.Kind), what, totals.Total), nil))
	})
	return outID, err
}

func translatePurchaseErr(err error) error {
	if isUniqueErr(err) && strings.Contains(err.Error(), "expense") {
		return biz.State(CodeDoubleCount,
			"この立て替えからは、すでに仕入を起こしています。",
			"同じ支出を二重に計上しないため、既にある仕入を開いてください。")
	}
	return err
}

// checkExpenseClaim は、立て替えから仕入を起こしてよいかを確かめる。
func checkExpenseClaim(ctx context.Context, tx *sql.Tx, claimID, purchaseID int64) error {
	var status, no string
	switch err := tx.QueryRowContext(ctx,
		`SELECT status, claim_no FROM expense_claim WHERE id = ? AND deleted_at IS NULL`, claimID).
		Scan(&status, &no); {
	case isNoRows(err):
		return biz.InvalidField("expense_claim_id", "その経費精算が見つかりません。")
	case err != nil:
		return err
	}
	if status != "approved" && status != "paid" {
		return biz.State(CodeInvalidState,
			"承認の終わった経費精算からだけ仕入を起こせます（"+no+"）。",
			"先に経費精算の承認を済ませてください。")
	}
	var other int64
	switch err := tx.QueryRowContext(ctx,
		`SELECT id FROM purchase WHERE expense_claim_id = ? AND id <> ?`, claimID, purchaseID).Scan(&other); {
	case isNoRows(err):
		return nil
	case err != nil:
		return err
	}
	return biz.State(CodeDoubleCount,
		"この経費精算（"+no+"）からは、すでに仕入を起こしています。",
		"同じ支出を二重に計上しないため、既にある仕入を開いてください。")
}

func normalizePurchaseLines(in *PurchaseInput) ([]PurchaseLineInput, error) {
	f := map[string]string{}
	if in.SupplierID <= 0 {
		f["supplier_id"] = "仕入先を選んでください。"
	}
	if !isDate(in.PurchasedOn) {
		f["purchased_on"] = "計上日を入れてください。"
	}
	switch in.Kind {
	case "", KindPurchase:
		in.Kind = KindPurchase
	case KindReturn:
	default:
		f["kind"] = "仕入か仕入返品かを選んでください。"
	}
	out := []PurchaseLineInput{}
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

// ConfirmPurchase は仕入を計上する。**ここで買掛が立つ。**
//
// 例外: 社員の立て替え（expense_claim_id）から起こした仕入は買掛を作らない。
// 払う相手が仕入先ではなく社員で、返す道はこれまでどおり経費精算だから。
func (s *Service) ConfirmPurchase(ctx context.Context, id int64, actor biz.Actor) error {
	return s.db.Tx(ctx, func(tx *sql.Tx) error {
		var status, no, kind, purchasedOn string
		var supplierID, total int64
		var claimID *int64
		switch err := tx.QueryRowContext(ctx, `
            SELECT status, purchase_no, kind, purchased_on, supplier_id, total, expense_claim_id
              FROM purchase WHERE id = ?`, id).
			Scan(&status, &no, &kind, &purchasedOn, &supplierID, &total, &claimID); {
		case isNoRows(err):
			return store.ErrNotFound
		case err != nil:
			return err
		}
		if status == PUconfirmed {
			return biz.State(CodeAlreadyClosed, "この"+KindLabel(kind)+"はすでに計上済みです。", "")
		}
		if status != PUdraft {
			return biz.State(CodeInvalidState,
				"この"+KindLabel(kind)+"は計上できません（いま: "+PurchaseStatusLabel(status)+"）。", "")
		}
		now := s.nowStr()
		res, err := tx.ExecContext(ctx, `
            UPDATE purchase SET status = 'confirmed', confirmed_at = ?, updated_at = ?, updated_by = ?,
                   version = version + 1 WHERE id = ? AND status = 'draft'`,
			now, now, actor.UserID, id)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil {
			return err
		} else if n == 0 {
			// ほかの人が先に計上した
			return biz.State(CodeAlreadyClosed, "この"+KindLabel(kind)+"はすでに計上済みです。",
				"画面を読み込み直してください。")
		}

		if claimID != nil {
			// **立て替えは買掛を立てない。**払う相手が社員のため
			return audit.Write(ctx, tx, actor.Entry(audit.ActionUpdate, "purchase", id,
				KindLabel(kind)+" "+no+" を計上しました（立て替えのため買掛は立てません）", nil))
		}

		amount := total
		if kind == KindReturn {
			amount = -total
		}
		dueOn, err := payableDueDate(ctx, tx, supplierID, purchasedOn)
		if err != nil {
			return err
		}
		// **仕入 1 件に買掛は 1 つだけ**（ux_payable_purchase）。やり直しても増えない
		if _, err := tx.ExecContext(ctx, `
            INSERT INTO payable (supplier_id, purchase_id, due_on, amount, status, created_at, updated_at)
            VALUES (?,?,?,?,'open',?,?)`, supplierID, id, dueOn, amount, now, now); err != nil {
			if isUniqueErr(err) {
				return biz.State(CodeDoubleCount, "この"+KindLabel(kind)+"の買掛はすでに立っています。",
					"画面を読み込み直してください。")
			}
			return err
		}
		return audit.Write(ctx, tx, actor.Entry(audit.ActionUpdate, "purchase", id,
			fmt.Sprintf("%s %s を計上しました（買掛 %d 円・支払予定 %s）", KindLabel(kind), no, amount, dueOn), nil))
	})
}

// CancelPurchase は仕入の計上を取り消す。**支払を充てた買掛は取り消せない。**
func (s *Service) CancelPurchase(ctx context.Context, id int64, reason string, actor biz.Actor) error {
	if strings.TrimSpace(reason) == "" {
		return biz.InvalidField("reason", "取り消す理由を入れてください。")
	}
	return s.db.Tx(ctx, func(tx *sql.Tx) error {
		var status, no, kind string
		switch err := tx.QueryRowContext(ctx,
			`SELECT status, purchase_no, kind FROM purchase WHERE id = ?`, id).Scan(&status, &no, &kind); {
		case isNoRows(err):
			return store.ErrNotFound
		case err != nil:
			return err
		}
		if status == PUcancelled {
			return biz.State(CodeAlreadyClosed, "この"+KindLabel(kind)+"はすでに取り消されています。", "")
		}
		var paid int64
		if err := tx.QueryRowContext(ctx, `
            SELECT COALESCE(SUM(a.amount),0) FROM supplier_payment_allocation a
              JOIN payable p ON p.id = a.payable_id
              JOIN supplier_payment sp ON sp.id = a.supplier_payment_id
             WHERE p.purchase_id = ? AND sp.status = 'confirmed'`, id).Scan(&paid); err != nil {
			return err
		}
		if paid != 0 {
			return biz.State(CodeInvalidState,
				"この"+KindLabel(kind)+"の買掛には、すでに支払が充てられています。",
				"先に支払の記録を取り消してから、もう一度この操作をしてください。")
		}
		now := s.nowStr()
		if _, err := tx.ExecContext(ctx, `
            UPDATE purchase SET status = 'cancelled', cancelled_at = ?, cancel_reason = ?,
                   updated_at = ?, updated_by = ?, version = version + 1 WHERE id = ?`,
			now, reason, now, actor.UserID, id); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
            UPDATE payable SET status = 'cancelled', updated_at = ?, version = version + 1
             WHERE purchase_id = ?`, now, id); err != nil {
			return err
		}
		return audit.Write(ctx, tx, actor.Entry(audit.ActionUpdate, "purchase", id,
			KindLabel(kind)+" "+no+" の計上を取り消しました（"+reason+"）", nil))
	})
}

// DeletePurchase は作成中の仕入を消す。
func (s *Service) DeletePurchase(ctx context.Context, id int64, actor biz.Actor) error {
	return s.db.Tx(ctx, func(tx *sql.Tx) error {
		var status string
		switch err := tx.QueryRowContext(ctx, `SELECT status FROM purchase WHERE id = ?`, id).Scan(&status); {
		case isNoRows(err):
			return store.ErrNotFound
		case err != nil:
			return err
		}
		if status != PUdraft {
			return biz.State(CodeInvalidState,
				"作成中の仕入だけ消せます（いま: "+PurchaseStatusLabel(status)+"）。",
				"計上したあとは「取り消す」を使ってください。記録が残ります。")
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM purchase_line WHERE purchase_id = ?`, id); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM purchase WHERE id = ?`, id); err != nil {
			return err
		}
		return audit.Write(ctx, tx, actor.Entry(audit.ActionDelete, "purchase", id, "仕入を削除しました", nil))
	})
}

// orderAmountFor は「この仕入のぶんを、発注のときの単価で数えるといくらか」を返す。
//
// **発注の合計ではない。**部分入荷では、届いたぶんだけを仕入に起こすので、
// 発注の合計と比べると、いつも「安くなっている」ように見えてしまう
// （実機で確かめて見つけた。2026-09-25）。
//
// 数え方
//   - 発注の明細と結び付いている行は、その発注の単価 × 今回の数量
//   - 結び付いていない行（あとから足したもの）は 0（比べるもとが無いため）
//   - 1 行も結び付いていなければ 0（画面では差を出さない）
//
// 税は、明細の税率ごとにまとめてから会社の端数処理で計算する（本体と同じやり方）。
func orderAmountFor(ctx context.Context, tx *sql.Tx, orderID *int64,
	lines []PurchaseLineInput, rounding string) (int64, error) {
	if orderID == nil {
		return 0, nil
	}
	taxLines := make([]sales.Line, 0, len(lines))
	for _, l := range lines {
		if l.PurchaseOrderLineID == nil {
			continue
		}
		var unitPrice int64
		var taxRate int
		switch err := tx.QueryRowContext(ctx,
			`SELECT unit_price, tax_rate FROM purchase_order_line WHERE id = ? AND purchase_order_id = ?`,
			*l.PurchaseOrderLineID, *orderID).Scan(&unitPrice, &taxRate); {
		case isNoRows(err):
			continue
		case err != nil:
			return 0, err
		}
		taxLines = append(taxLines, sales.Line{
			TaxRate: taxRate, Amount: sales.LineAmount(unitPrice, l.QuantityMilli),
		})
	}
	if len(taxLines) == 0 {
		return 0, nil
	}
	return sales.Compute(taxLines, 0, rounding).Total, nil
}

// payableDueDate は仕入先の締日・支払条件から支払期日を求める（既存の DueDate を使う）。
func payableDueDate(ctx context.Context, tx *sql.Tx, supplierID int64, base string) (string, error) {
	var closing, offset, payDay int
	switch err := tx.QueryRowContext(ctx,
		`SELECT closing_day, payment_month_offset, payment_day FROM supplier WHERE id = ?`, supplierID).
		Scan(&closing, &offset, &payDay); {
	case isNoRows(err):
		return base, nil
	case err != nil:
		return "", err
	}
	if d := sales.DueDate(base, closing, offset, payDay); d != "" {
		return d, nil
	}
	return base, nil
}
