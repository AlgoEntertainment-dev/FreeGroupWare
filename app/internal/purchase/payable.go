package purchase

// 買掛（支払予定）と、支払の記録。
//
// **銀行への振込はしない。**払ったことを記録して、残りを見えるようにするだけ。
// 口座引落しの手続きもここではしない。
//
// 支払と買掛は 1 対 1 ではない
//
//	まとめ払い … 1 回の支払を複数の買掛へ分けて充てる
//	分割払い   … 1 つの買掛へ、複数回の支払を充てる
//
// どちらも supplier_payment_allocation（充当）で表す。
// **買掛ごとの充当の合計が、その買掛の金額を超えない。**
//
// 手数料の考え方
//
//	amount … 実際に振り込んだ額（うちの口座から出た額）
//	fee    … 振込手数料のうち**先方が負担したぶん**（差し引いて振り込んだ額）
//	充当の合計 = amount + fee
//
// 例: 10,000 円の買掛を、手数料 220 円を先方負担で払う
//
//	→ 振込 9,780 円（amount）、fee 220 円、充当 10,000 円で、買掛は払い終わる。
//	   当方負担なら amount 10,000・fee 0。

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

// 買掛の状態。
const (
	PAopen      = "open"
	PApartial   = "partial"
	PApaid      = "paid"
	PAcancelled = "cancelled"
)

var payableStatusLabels = map[string]string{
	PAopen: "未払い", PApartial: "一部払い", PApaid: "支払済み", PAcancelled: "取消",
}

// PayableStatusLabel は買掛の状態の表示名。
func PayableStatusLabel(s string) string {
	if v, ok := payableStatusLabels[s]; ok {
		return v
	}
	return s
}

// Payable は買掛 1 件。
type Payable struct {
	ID           int64  `json:"id"`
	SupplierID   int64  `json:"supplier_id"`
	SupplierName string `json:"supplier_name"`
	PurchaseID   int64  `json:"purchase_id"`
	PurchaseNo   string `json:"purchase_no"`
	Kind         string `json:"kind"`
	PurchasedOn  string `json:"purchased_on"`
	// SupplierInvoiceNo は相手の請求書番号（照合に使う）
	SupplierInvoiceNo string `json:"supplier_invoice_no"`
	ClosedOn          string `json:"closed_on"`
	DueOn             string `json:"due_on"`
	Amount            int64  `json:"amount"`
	// PaidAmount は充当済みの合計、Remaining は残り
	PaidAmount  int64  `json:"paid_amount"`
	Remaining   int64  `json:"remaining"`
	Status      string `json:"status"`
	StatusLabel string `json:"status_label"`
	// Overdue は支払期日を過ぎているか
	Overdue bool `json:"overdue"`
	Version int  `json:"version"`
	// Payments はこの買掛に充てた支払（明細の画面用）
	Payments []PaymentAllocation `json:"payments,omitempty"`
}

// PaymentAllocation は「どの支払を、いくら、どの買掛へ充てたか」。
type PaymentAllocation struct {
	PaymentID  int64  `json:"payment_id"`
	PaymentNo  string `json:"payment_no"`
	PaidOn     string `json:"paid_on"`
	Method     string `json:"method"`
	Status     string `json:"status"`
	PayableID  int64  `json:"payable_id"`
	PurchaseNo string `json:"purchase_no"`
	DueOn      string `json:"due_on"`
	Amount     int64  `json:"amount"`
}

// PayableFilter は買掛の絞り込み。
type PayableFilter struct {
	SupplierID int64
	Status     string
	DueFrom    string
	DueTo      string
	// UnpaidOnly は残りのあるものだけ
	UnpaidOnly bool
	Limit      int
	Offset     int
}

// PayableSummary は支払予定の合計。
type PayableSummary struct {
	Count     int   `json:"count"`
	Amount    int64 `json:"amount"`
	Paid      int64 `json:"paid"`
	Remaining int64 `json:"remaining"`
	// OverdueCount / OverdueAmount は期日を過ぎた未払い
	OverdueCount  int   `json:"overdue_count"`
	OverdueAmount int64 `json:"overdue_amount"`
}

const payableSelect = `
        SELECT pa.id, pa.supplier_id, sp.name, pa.purchase_id, p.purchase_no, p.kind, p.purchased_on,
               p.supplier_invoice_no, COALESCE(pa.closed_on,''), pa.due_on, pa.amount,
               COALESCE((SELECT SUM(a.amount) FROM supplier_payment_allocation a
                           JOIN supplier_payment spm ON spm.id = a.supplier_payment_id
                          WHERE a.payable_id = pa.id AND spm.status = 'confirmed'), 0),
               pa.status, pa.version
          FROM payable pa
          JOIN supplier sp ON sp.id = pa.supplier_id
          JOIN purchase p ON p.id = pa.purchase_id`

func scanPayable(row scanner, today string) (Payable, error) {
	var p Payable
	err := row.Scan(&p.ID, &p.SupplierID, &p.SupplierName, &p.PurchaseID, &p.PurchaseNo, &p.Kind,
		&p.PurchasedOn, &p.SupplierInvoiceNo, &p.ClosedOn, &p.DueOn, &p.Amount, &p.PaidAmount,
		&p.Status, &p.Version)
	p.Remaining = p.Amount - p.PaidAmount
	p.StatusLabel = PayableStatusLabel(p.Status)
	p.Overdue = p.Status != PApaid && p.Status != PAcancelled && p.Remaining != 0 && p.DueOn < today
	return p, err
}

// ListPayables は買掛（支払予定）の一覧と合計。
func (s *Service) ListPayables(ctx context.Context, f PayableFilter) ([]Payable, PayableSummary, error) {
	where := []string{"pa.status <> 'cancelled'"}
	args := []any{}
	if f.SupplierID > 0 {
		where = append(where, "pa.supplier_id = ?")
		args = append(args, f.SupplierID)
	}
	if f.Status != "" && f.Status != "all" {
		where = append(where, "pa.status = ?")
		args = append(args, f.Status)
	}
	if f.DueFrom != "" {
		where = append(where, "pa.due_on >= ?")
		args = append(args, f.DueFrom)
	}
	if f.DueTo != "" {
		where = append(where, "pa.due_on <= ?")
		args = append(args, f.DueTo)
	}
	if f.UnpaidOnly {
		where = append(where, "pa.status IN ('open','partial')")
	}
	cond := strings.Join(where, " AND ")
	limit := f.Limit
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	today := s.today()
	rows, err := s.db.Read().QueryContext(ctx, payableSelect+`
         WHERE `+cond+` ORDER BY pa.due_on, pa.id LIMIT ? OFFSET ?`, append(args, limit, f.Offset)...)
	if err != nil {
		return nil, PayableSummary{}, err
	}
	defer func() { _ = rows.Close() }()
	list := []Payable{}
	for rows.Next() {
		p, err := scanPayable(rows, today)
		if err != nil {
			return nil, PayableSummary{}, err
		}
		list = append(list, p)
	}
	if err := rows.Err(); err != nil {
		return nil, PayableSummary{}, err
	}

	// 合計は絞り込みの全件で数える（画面の頁に左右されない）
	var sum PayableSummary
	err = s.db.Read().QueryRowContext(ctx, `
        SELECT COUNT(*), COALESCE(SUM(pa.amount),0),
               COALESCE(SUM((SELECT COALESCE(SUM(a.amount),0) FROM supplier_payment_allocation a
                               JOIN supplier_payment spm ON spm.id = a.supplier_payment_id
                              WHERE a.payable_id = pa.id AND spm.status = 'confirmed')),0)
          FROM payable pa JOIN purchase p ON p.id = pa.purchase_id WHERE `+cond, args...).
		Scan(&sum.Count, &sum.Amount, &sum.Paid)
	if err != nil {
		return nil, PayableSummary{}, err
	}
	sum.Remaining = sum.Amount - sum.Paid
	err = s.db.Read().QueryRowContext(ctx, `
        SELECT COUNT(*), COALESCE(SUM(pa.amount - (SELECT COALESCE(SUM(a.amount),0)
                   FROM supplier_payment_allocation a
                   JOIN supplier_payment spm ON spm.id = a.supplier_payment_id
                  WHERE a.payable_id = pa.id AND spm.status = 'confirmed')),0)
          FROM payable pa JOIN purchase p ON p.id = pa.purchase_id
         WHERE `+cond+` AND pa.status IN ('open','partial') AND pa.due_on < ?`,
		append(append([]any{}, args...), today)...).
		Scan(&sum.OverdueCount, &sum.OverdueAmount)
	if err != nil {
		return nil, PayableSummary{}, err
	}
	return list, sum, nil
}

// GetPayable は買掛 1 件（充てた支払つき）。
func (s *Service) GetPayable(ctx context.Context, id int64) (*Payable, error) {
	p, err := scanPayable(s.db.Read().QueryRowContext(ctx, payableSelect+` WHERE pa.id = ?`, id), s.today())
	if err != nil {
		return nil, err
	}
	if p.Payments, err = s.allocationsOfPayable(ctx, id); err != nil {
		return nil, err
	}
	return &p, nil
}

func (s *Service) payableOfPurchase(ctx context.Context, purchaseID int64) (*Payable, error) {
	p, err := scanPayable(s.db.Read().QueryRowContext(ctx, payableSelect+` WHERE pa.purchase_id = ?`, purchaseID),
		s.today())
	if isNoRows(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if p.Payments, err = s.allocationsOfPayable(ctx, p.ID); err != nil {
		return nil, err
	}
	return &p, nil
}

func (s *Service) allocationsOfPayable(ctx context.Context, payableID int64) ([]PaymentAllocation, error) {
	rows, err := s.db.Read().QueryContext(ctx, `
        SELECT spm.id, spm.payment_no, spm.paid_on, spm.method, spm.status, a.payable_id, a.amount
          FROM supplier_payment_allocation a JOIN supplier_payment spm ON spm.id = a.supplier_payment_id
         WHERE a.payable_id = ? ORDER BY spm.paid_on, spm.id`, payableID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []PaymentAllocation{}
	for rows.Next() {
		var a PaymentAllocation
		if err := rows.Scan(&a.PaymentID, &a.PaymentNo, &a.PaidOn, &a.Method, &a.Status,
			&a.PayableID, &a.Amount); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// --- 支払の記録 ---------------------------------------------------------------

// Payment は支払 1 件。
type Payment struct {
	ID           int64               `json:"id"`
	PaymentNo    string              `json:"payment_no"`
	SupplierID   int64               `json:"supplier_id"`
	SupplierName string              `json:"supplier_name"`
	PaidOn       string              `json:"paid_on"`
	Amount       int64               `json:"amount"`
	Method       string              `json:"method"`
	MethodLabel  string              `json:"method_label"`
	Fee          int64               `json:"fee"`
	Note         string              `json:"note"`
	Status       string              `json:"status"`
	StatusLabel  string              `json:"status_label"`
	CancelledAt  *string             `json:"cancelled_at"`
	CancelReason string              `json:"cancel_reason"`
	Version      int                 `json:"version"`
	Allocations  []PaymentAllocation `json:"allocations,omitempty"`
}

var methodLabels = map[string]string{
	"bank": "振込", "cash": "現金", "note": "手形", "debit": "口座振替", "other": "その他",
}

// MethodLabel は支払方法の表示名。
func MethodLabel(m string) string {
	if v, ok := methodLabels[m]; ok {
		return v
	}
	return m
}

// PaymentInput は支払の入力。
type PaymentInput struct {
	SupplierID  int64                    `json:"supplier_id"`
	PaidOn      string                   `json:"paid_on"`
	Amount      int64                    `json:"amount"`
	Method      string                   `json:"method"`
	Fee         int64                    `json:"fee"`
	Note        string                   `json:"note"`
	Allocations []PaymentAllocationInput `json:"allocations"`
	Version     int                      `json:"version"`
}

// PaymentAllocationInput は「どの買掛へいくら充てるか」。
type PaymentAllocationInput struct {
	PayableID int64 `json:"payable_id"`
	Amount    int64 `json:"amount"`
}

// ListPayments は支払の一覧。
func (s *Service) ListPayments(ctx context.Context, f PayableFilter) ([]Payment, error) {
	where := []string{"1=1"}
	args := []any{}
	if f.SupplierID > 0 {
		where = append(where, "spm.supplier_id = ?")
		args = append(args, f.SupplierID)
	}
	if f.Status != "" && f.Status != "all" {
		where = append(where, "spm.status = ?")
		args = append(args, f.Status)
	}
	if f.DueFrom != "" {
		where = append(where, "spm.paid_on >= ?")
		args = append(args, f.DueFrom)
	}
	if f.DueTo != "" {
		where = append(where, "spm.paid_on <= ?")
		args = append(args, f.DueTo)
	}
	limit := f.Limit
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := s.db.Read().QueryContext(ctx, `
        SELECT spm.id, spm.payment_no, spm.supplier_id, sp.name, spm.paid_on, spm.amount, spm.method,
               spm.fee, spm.note, spm.status, spm.cancelled_at, spm.cancel_reason, spm.version
          FROM supplier_payment spm JOIN supplier sp ON sp.id = spm.supplier_id
         WHERE `+strings.Join(where, " AND ")+`
         ORDER BY spm.paid_on DESC, spm.id DESC LIMIT ? OFFSET ?`, append(args, limit, f.Offset)...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	list := []Payment{}
	for rows.Next() {
		p, err := scanPayment(rows)
		if err != nil {
			return nil, err
		}
		list = append(list, p)
	}
	return list, rows.Err()
}

func scanPayment(row scanner) (Payment, error) {
	var p Payment
	err := row.Scan(&p.ID, &p.PaymentNo, &p.SupplierID, &p.SupplierName, &p.PaidOn, &p.Amount,
		&p.Method, &p.Fee, &p.Note, &p.Status, &p.CancelledAt, &p.CancelReason, &p.Version)
	p.MethodLabel = MethodLabel(p.Method)
	p.StatusLabel = "記録済み"
	if p.Status == "cancelled" {
		p.StatusLabel = "取消"
	}
	return p, err
}

// GetPayment は支払 1 件（充当つき）。
func (s *Service) GetPayment(ctx context.Context, id int64) (*Payment, error) {
	p, err := scanPayment(s.db.Read().QueryRowContext(ctx, `
        SELECT spm.id, spm.payment_no, spm.supplier_id, sp.name, spm.paid_on, spm.amount, spm.method,
               spm.fee, spm.note, spm.status, spm.cancelled_at, spm.cancel_reason, spm.version
          FROM supplier_payment spm JOIN supplier sp ON sp.id = spm.supplier_id WHERE spm.id = ?`, id))
	if err != nil {
		return nil, err
	}
	rows, err := s.db.Read().QueryContext(ctx, `
        SELECT a.payable_id, pu.purchase_no, pa.due_on, a.amount
          FROM supplier_payment_allocation a
          JOIN payable pa ON pa.id = a.payable_id
          JOIN purchase pu ON pu.id = pa.purchase_id
         WHERE a.supplier_payment_id = ? ORDER BY pa.due_on, pa.id`, id)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	p.Allocations = []PaymentAllocation{}
	for rows.Next() {
		var a PaymentAllocation
		if err := rows.Scan(&a.PayableID, &a.PurchaseNo, &a.DueOn, &a.Amount); err != nil {
			return nil, err
		}
		a.PaymentID, a.PaymentNo, a.PaidOn, a.Status = p.ID, p.PaymentNo, p.PaidOn, p.Status
		p.Allocations = append(p.Allocations, a)
	}
	return &p, rows.Err()
}

// SavePayment は支払を記録する（**銀行への振込はしない**）。
//
// 直せるのは、取り消していない支払だけ。充当は入れ直す。
func (s *Service) SavePayment(ctx context.Context, id int64, in PaymentInput, actor biz.Actor) (int64, error) {
	f := map[string]string{}
	if in.SupplierID <= 0 {
		f["supplier_id"] = "仕入先を選んでください。"
	}
	if !isDate(in.PaidOn) {
		f["paid_on"] = "支払日を入れてください。"
	}
	if in.Amount <= 0 {
		f["amount"] = "支払った額を入れてください。"
	}
	if in.Fee < 0 {
		f["fee"] = "手数料にマイナスは入れられません。"
	}
	switch in.Method {
	case "", "bank":
		in.Method = "bank"
	case "cash", "note", "debit", "other":
	default:
		f["method"] = "支払方法を選んでください。"
	}
	allocs := []PaymentAllocationInput{}
	var allocSum int64
	seen := map[int64]bool{}
	for _, a := range in.Allocations {
		if a.Amount == 0 {
			continue
		}
		if a.PayableID <= 0 {
			f["allocations"] = "どの買掛へ充てるかを選んでください。"
			continue
		}
		if seen[a.PayableID] {
			// **同じ買掛へ 2 行は入れない**（DB の一意でも止まるが、先に分かりやすく断る）
			f["allocations"] = "同じ買掛が 2 行あります。1 行にまとめてください。"
			continue
		}
		seen[a.PayableID] = true
		allocs = append(allocs, a)
		allocSum += a.Amount
	}
	if len(allocs) == 0 && f["allocations"] == "" {
		f["allocations"] = "どの買掛へ充てるかを 1 行は入れてください。"
	}
	if len(f) == 0 && allocSum != in.Amount+in.Fee {
		f["allocations"] = fmt.Sprintf(
			"充てた合計（%d 円）が、支払った額と手数料の合計（%d 円）と合いません。",
			allocSum, in.Amount+in.Fee)
	}
	if len(f) > 0 {
		return 0, biz.Invalid(f)
	}

	var outID int64
	err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		now := s.nowStr()
		if id > 0 {
			var status string
			var v int
			switch err := tx.QueryRowContext(ctx,
				`SELECT status, version FROM supplier_payment WHERE id = ?`, id).Scan(&status, &v); {
			case isNoRows(err):
				return store.ErrNotFound
			case err != nil:
				return err
			}
			if status != "confirmed" {
				return biz.State(CodeInvalidState, "取り消した支払は直せません。",
					"新しく記録し直してください。")
			}
			if in.Version != 0 && in.Version != v {
				return store.ErrConflict
			}
			if _, err := tx.ExecContext(ctx, `
                UPDATE supplier_payment SET supplier_id = ?, paid_on = ?, amount = ?, method = ?, fee = ?,
                       note = ?, updated_at = ?, updated_by = ?, version = version + 1 WHERE id = ?`,
				in.SupplierID, in.PaidOn, in.Amount, in.Method, in.Fee, in.Note,
				now, actor.UserID, id); err != nil {
				return err
			}
			outID = id
			// 直す前の充当を外す（あとで入れ直す。残りの確かめは入れ直したあと）
			if _, err := tx.ExecContext(ctx,
				`DELETE FROM supplier_payment_allocation WHERE supplier_payment_id = ?`, id); err != nil {
				return err
			}
		} else {
			company := sales.LoadCompany(ctx, tx)
			no, err := numbering.NextWithRetry(ctx, tx, "supplier_payment", s.now(), company.FiscalStart)
			if err != nil {
				return err
			}
			res, err := tx.ExecContext(ctx, `
                INSERT INTO supplier_payment (payment_no, supplier_id, paid_on, amount, method, fee, note,
                        status, created_at, created_by, updated_at, updated_by)
                VALUES (?,?,?,?,?,?,?,'confirmed',?,?,?,?)`,
				no, in.SupplierID, in.PaidOn, in.Amount, in.Method, in.Fee, in.Note,
				now, actor.UserID, now, actor.UserID)
			if err != nil {
				return err
			}
			outID, _ = res.LastInsertId()
		}

		touched := make([]int64, 0, len(allocs))
		for _, a := range allocs {
			if err := checkAllocation(ctx, tx, a, in.SupplierID, outID); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `
                INSERT INTO supplier_payment_allocation (supplier_payment_id, payable_id, amount, created_at)
                VALUES (?,?,?,?)`, outID, a.PayableID, a.Amount, now); err != nil {
				if isUniqueErr(err) {
					return biz.State(CodeOverAllocate, "同じ買掛へ 2 回充てることはできません。",
						"1 行にまとめてください。")
				}
				return err
			}
			touched = append(touched, a.PayableID)
		}
		for _, pid := range touched {
			if err := refreshPayableStatus(ctx, tx, pid, now); err != nil {
				return err
			}
		}
		what := "登録"
		if id > 0 {
			what = "変更"
		}
		return audit.Write(ctx, tx, actor.Entry(audit.ActionUpdate, "supplier_payment", outID,
			fmt.Sprintf("支払の記録を%sしました（%d 円・%d 件へ充当）", what, in.Amount, len(allocs)), nil))
	})
	return outID, err
}

// checkAllocation は 1 件の充当を確かめる。
//
//   - 別の仕入先の買掛へは充てない
//   - 取り消した買掛へは充てない
//   - **買掛ごとの充当の合計が、その買掛の金額を超えない**（ほかの支払のぶんも数える）
//   - 向きをそろえる（仕入の買掛にはプラス、仕入返品の買掛にはマイナス）
func checkAllocation(ctx context.Context, tx *sql.Tx, a PaymentAllocationInput,
	supplierID, thisPaymentID int64) error {
	var paySupplier, amount int64
	var status, no string
	switch err := tx.QueryRowContext(ctx, `
        SELECT pa.supplier_id, pa.amount, pa.status, p.purchase_no
          FROM payable pa JOIN purchase p ON p.id = pa.purchase_id WHERE pa.id = ?`, a.PayableID).
		Scan(&paySupplier, &amount, &status, &no); {
	case isNoRows(err):
		return biz.InvalidField("allocations", "その買掛が見つかりません。")
	case err != nil:
		return err
	}
	if paySupplier != supplierID {
		return biz.InvalidField("allocations", "ほかの仕入先の買掛へは充てられません（"+no+"）。")
	}
	if status == PAcancelled {
		return biz.InvalidField("allocations", "取り消した買掛へは充てられません（"+no+"）。")
	}
	if (amount > 0 && a.Amount < 0) || (amount < 0 && a.Amount > 0) {
		return biz.InvalidField("allocations",
			"仕入返品の買掛にはマイナス、仕入の買掛にはプラスで充ててください（"+no+"）。")
	}
	// ほかの支払（取り消していないもの）から、すでに充てられているぶん
	var other int64
	if err := tx.QueryRowContext(ctx, `
        SELECT COALESCE(SUM(x.amount),0) FROM supplier_payment_allocation x
          JOIN supplier_payment spm ON spm.id = x.supplier_payment_id
         WHERE x.payable_id = ? AND spm.status = 'confirmed' AND x.supplier_payment_id <> ?`,
		a.PayableID, thisPaymentID).Scan(&other); err != nil {
		return err
	}
	total := other + a.Amount
	if abs64(total) > abs64(amount) {
		return biz.State(CodeOverAllocate,
			fmt.Sprintf("買掛の金額（%d 円）を超えて充てられません（%s：すでに %d 円、今回 %d 円）。",
				amount, no, other, a.Amount),
			"残りのぶんだけを入れてください。")
	}
	return nil
}

// refreshPayableStatus は充当の合計から買掛の状態を付け直す。
func refreshPayableStatus(ctx context.Context, tx *sql.Tx, payableID int64, now string) error {
	var amount, paid int64
	var status string
	if err := tx.QueryRowContext(ctx, `
        SELECT pa.amount, pa.status,
               COALESCE((SELECT SUM(a.amount) FROM supplier_payment_allocation a
                           JOIN supplier_payment spm ON spm.id = a.supplier_payment_id
                          WHERE a.payable_id = pa.id AND spm.status = 'confirmed'), 0)
          FROM payable pa WHERE pa.id = ?`, payableID).Scan(&amount, &status, &paid); err != nil {
		return err
	}
	if status == PAcancelled {
		return nil
	}
	next := PAopen
	switch {
	case paid == 0:
		next = PAopen
	case abs64(paid) >= abs64(amount):
		next = PApaid
	default:
		next = PApartial
	}
	_, err := tx.ExecContext(ctx,
		`UPDATE payable SET status = ?, updated_at = ?, version = version + 1 WHERE id = ?`,
		next, now, payableID)
	return err
}

// CancelPayment は支払の記録を取り消す。充当も外し、買掛の残りを戻す。
func (s *Service) CancelPayment(ctx context.Context, id int64, reason string, actor biz.Actor) error {
	if strings.TrimSpace(reason) == "" {
		return biz.InvalidField("reason", "取り消す理由を入れてください。")
	}
	return s.db.Tx(ctx, func(tx *sql.Tx) error {
		var status, no string
		switch err := tx.QueryRowContext(ctx,
			`SELECT status, payment_no FROM supplier_payment WHERE id = ?`, id).Scan(&status, &no); {
		case isNoRows(err):
			return store.ErrNotFound
		case err != nil:
			return err
		}
		if status == "cancelled" {
			return biz.State(CodeAlreadyClosed, "この支払はすでに取り消されています。", "")
		}
		rows, err := tx.QueryContext(ctx,
			`SELECT payable_id FROM supplier_payment_allocation WHERE supplier_payment_id = ?`, id)
		if err != nil {
			return err
		}
		var touched []int64
		for rows.Next() {
			var pid int64
			if err := rows.Scan(&pid); err != nil {
				_ = rows.Close()
				return err
			}
			touched = append(touched, pid)
		}
		if err := rows.Close(); err != nil {
			return err
		}
		now := s.nowStr()
		// **充当は消さない。**支払を「取消」にすると、合計から外れる（記録は残る）
		if _, err := tx.ExecContext(ctx, `
            UPDATE supplier_payment SET status = 'cancelled', cancelled_at = ?, cancel_reason = ?,
                   updated_at = ?, updated_by = ?, version = version + 1 WHERE id = ?`,
			now, reason, now, actor.UserID, id); err != nil {
			return err
		}
		for _, pid := range touched {
			if err := refreshPayableStatus(ctx, tx, pid, now); err != nil {
				return err
			}
		}
		return audit.Write(ctx, tx, actor.Entry(audit.ActionUpdate, "supplier_payment", id,
			"支払 "+no+" の記録を取り消しました（"+reason+"）", nil))
	})
}

// OpenPayables は、その仕入先の残りのある買掛（支払の画面で選ぶためのもの）。
func (s *Service) OpenPayables(ctx context.Context, supplierID int64, dueTo string) ([]Payable, error) {
	f := PayableFilter{SupplierID: supplierID, UnpaidOnly: true, DueTo: dueTo, Limit: 500}
	list, _, err := s.ListPayables(ctx, f)
	return list, err
}

func abs64(v int64) int64 {
	if v < 0 {
		return -v
	}
	return v
}
