package cashflow_test

import (
	"database/sql"
	"testing"

	"gyomu/app/internal/cashflow"
)

// payment は、入金の記録を 1 件作る（cancelledAt が空でなければ、取り消された入金）。
func (e *env) payment(t *testing.T, invoiceID int64, paidOn string, amount int64, cancelledAt string) int64 {
	t.Helper()
	var id int64
	if err := e.db.Tx(e.ctx, func(tx *sql.Tx) error {
		var cust int64
		if err := tx.QueryRowContext(e.ctx, `SELECT customer_id FROM invoice WHERE id = ?`, invoiceID).Scan(&cust); err != nil {
			return err
		}
		res, err := tx.ExecContext(e.ctx, `
            INSERT INTO payment (customer_id, paid_on, amount, method, created_at, updated_at, cancelled_at)
            VALUES (?, ?, ?, 'transfer', '2026-09-01T00:00:00Z', '2026-09-01T00:00:00Z', ?)`,
			cust, paidOn, amount, sql.NullString{String: cancelledAt, Valid: cancelledAt != ""})
		if err != nil {
			return err
		}
		id, _ = res.LastInsertId()
		_, err = tx.ExecContext(e.ctx, `
            INSERT INTO payment_allocation (payment_id, invoice_id, amount, created_at) VALUES (?, ?, ?, '2026-09-01T00:00:00Z')`, id, invoiceID, amount)
		return err
	}); err != nil {
		t.Fatalf("入金を作れません: %v", err)
	}
	return id
}

// **取り消した入金は、資金繰りの「入った」に残さない。**
//
// 入金を取り消すと、請求書の入金済額は計算し直されて未収が戻る（sales 側の試験）。
// 資金繰りの実績も同じで、取り消した入金は無かったことにする。
// 残すと、その月に入っていないお金が入ったように見える。
func TestCancelledPaymentLeavesCashflowActual(t *testing.T) {
	e := newEnv(t)
	// 22,000 円の請求。5,000 円だけ入って、そのあと取り消した（未収は 22,000 に戻る）
	inv := e.invoice(t, "I-1", "2026-10-31", 22000, 0, 0, "issued")
	e.payment(t, inv, "2026-10-10", 5000, "2026-10-12T00:00:00Z") // 取り消した入金
	e.payment(t, inv, "2026-10-20", 7000, "")                     // 生きている入金

	rep := e.build(t, cashflow.UnitMonth, "2026-10-01", "2026-10-31")
	if len(rep.Rows) != 1 {
		t.Fatalf("期間の数 = %d: %+v", len(rep.Rows), rep.Rows)
	}
	if got := rep.Rows[0].InActual; got != 7000 {
		t.Fatalf("入った（実績） = %d 円（**7000 のはず。取り消した 5000 は入れない**）", got)
	}

	// 内訳にも、取り消した入金を出さない
	det, err := e.svc.Details(e.ctx, cashflow.DetailInput{
		From: "2026-10-01", To: "2026-10-31", CanSeeIn: true, CanSeeOut: true})
	if err != nil {
		t.Fatal(err)
	}
	actual := 0
	for _, it := range det.Items {
		if it.Kind == cashflow.KindInActual {
			actual++
			if it.Amount == 5000 {
				t.Fatalf("**取り消した入金が内訳に出ています**: %+v", it)
			}
		}
	}
	if actual != 1 {
		t.Fatalf("入った記録 = %d 件（1 件のはず）", actual)
	}
}
