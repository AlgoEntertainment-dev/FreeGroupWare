package purchase_test

import (
	"database/sql"
	"testing"

	"gyomu/app/internal/purchase"
)

// salesOrderNo は、番号を指定して受注を 1 件作る（同じ品目を要る受注を 2 件作るため）。
func (e *env) salesOrderNo(t *testing.T, no string, qtyMilli, sellPrice int64) (int64, int64) {
	t.Helper()
	var orderID, lineID int64
	if err := e.db.Tx(e.ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(e.ctx, `
            INSERT INTO customer (code, name, created_at, updated_at)
            VALUES (?, ?, '2026-09-01T00:00:00Z','2026-09-01T00:00:00Z')`, "C-"+no, "得意先"+no)
		if err != nil {
			return err
		}
		customer, _ := res.LastInsertId()
		res, err = tx.ExecContext(e.ctx, `
            INSERT INTO sales_order (order_no, customer_id, subject, ordered_on, due_on, status, created_at, updated_at)
            VALUES (?, ?, '工事一式', '2026-09-01', '2026-10-31', 'open',
                    '2026-09-01T00:00:00Z','2026-09-01T00:00:00Z')`, no, customer)
		if err != nil {
			return err
		}
		orderID, _ = res.LastInsertId()
		res, err = tx.ExecContext(e.ctx, `
            INSERT INTO order_line (order_id, line_no, item_name, spec, quantity_milli, unit, unit_price, tax_rate, amount)
            VALUES (?, 1, '特注の架台', 'SUS304', ?, '台', ?, 10, ?)`,
			orderID, qtyMilli, sellPrice, sellPrice*qtyMilli/1000)
		if err != nil {
			return err
		}
		lineID, _ = res.LastInsertId()
		return nil
	}); err != nil {
		t.Fatalf("受注を作れません: %v", err)
	}
	return orderID, lineID
}

// **別々の受注が、同じ手配・同じ入荷予定を重ねて自分のものにしない。**
//
// 受注 A のために 10 個の発注を作っても、受注 B の必要数は減らない。
// 在庫の側でも、その発注は **1 回だけ**数える（2 つの受注ぶんとして二重に数えない）。
func TestTwoSalesOrdersDoNotShareOneArrangement(t *testing.T) {
	e := newEnv(t)
	e.setReorder(t, e.item, 50000, 0, &e.supplier)
	item := e.item

	soA, lineA := e.salesOrderNo(t, "SO-A", 10000, 200000) // 10 個
	soB, lineB := e.salesOrderNo(t, "SO-B", 10000, 200000) // 10 個（同じ品目）

	// 受注 A のぶんだけ、在庫の品目として 10 個を手配する
	made, err := e.svc.CreateFromSalesOrder(e.ctx, soA, purchase.SalesOrderDraftInput{
		SupplierID: e.supplier, OrderedOn: "2026-09-10",
		Lines: []purchase.SalesOrderDraftLine{{
			OrderLineID: lineA, QuantityMilli: 10000, UnitPrice: 100, TaxRate: 10, ItemID: &item,
		}},
	}, e.actor())
	if err != nil {
		t.Fatal(err)
	}

	// 受注 A は手配済み、受注 B は**まだ手配していない**
	a, err := e.svc.SalesOrderForPurchase(e.ctx, soA)
	if err != nil {
		t.Fatal(err)
	}
	if a.Lines[0].ArrangedMilli != 10000 || a.Lines[0].RemainMilli != 0 {
		t.Fatalf("受注 A: 手配 %d / 残り %d（10000 / 0 のはず）", a.Lines[0].ArrangedMilli, a.Lines[0].RemainMilli)
	}
	b, err := e.svc.SalesOrderForPurchase(e.ctx, soB)
	if err != nil {
		t.Fatal(err)
	}
	if b.Lines[0].ArrangedMilli != 0 || b.Lines[0].RemainMilli != 10000 {
		t.Fatalf("**受注 A の手配を、受注 B のものとして数えています**: 手配 %d / 残り %d",
			b.Lines[0].ArrangedMilli, b.Lines[0].RemainMilli)
	}
	if b.Lines[0].State != purchase.StateNone {
		t.Fatalf("受注 B の状態 = %q（未手配のはず）", b.Lines[0].State)
	}

	// 在庫の側では、その発注を 1 回だけ数える（2 つの受注ぶんとして 20000 にしない）
	sh, err := e.svc.StockShortages(e.ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(sh) != 1 {
		t.Fatalf("在庫の不足の行 = %d 件（1 件のはず）", len(sh))
	}
	if sh[0].DraftMilli != 10000 || sh[0].OnOrderMilli != 10000 {
		t.Fatalf("**同じ入荷予定を二重に数えています**: 下書き %d / 手配中 %d（どちらも 10000 のはず）",
			sh[0].DraftMilli, sh[0].OnOrderMilli)
	}
	if sh[0].ShortMilli != 40000 {
		t.Fatalf("不足 = %d（発注点 50000 − 手配中 10000 = 40000 のはず）", sh[0].ShortMilli)
	}
	// どの受注のための手配かが分かる（受注 A だけ）
	if len(sh[0].Orders) != 1 || sh[0].Orders[0].SourceOrderNo != "SO-A" || sh[0].Orders[0].OrderID != made.OrderID {
		t.Fatalf("手配の関連先が合いません: %+v", sh[0].Orders)
	}

	// 受注 B のぶんも手配すると、そこではじめて在庫の手配中が 20 個になる
	if _, err := e.svc.CreateFromSalesOrder(e.ctx, soB, purchase.SalesOrderDraftInput{
		SupplierID: e.supplier, OrderedOn: "2026-09-11",
		Lines: []purchase.SalesOrderDraftLine{{
			OrderLineID: lineB, QuantityMilli: 10000, UnitPrice: 100, TaxRate: 10, ItemID: &item,
		}},
	}, e.actor()); err != nil {
		t.Fatal(err)
	}
	sh, err = e.svc.StockShortages(e.ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	if sh[0].OnOrderMilli != 20000 || sh[0].ShortMilli != 30000 {
		t.Fatalf("2 件ぶんの手配 = %d / 不足 = %d（20000 / 30000 のはず）", sh[0].OnOrderMilli, sh[0].ShortMilli)
	}
	if len(sh[0].Orders) != 2 {
		t.Fatalf("手配の関連先 = %d 件（2 件のはず）", len(sh[0].Orders))
	}

	// 受注 A の残りを超える追加の手配は、これまでどおり断る
	_, err = e.svc.CreateFromSalesOrder(e.ctx, soA, purchase.SalesOrderDraftInput{
		SupplierID: e.supplier, OrderedOn: "2026-09-12",
		Lines: []purchase.SalesOrderDraftLine{{
			OrderLineID: lineA, QuantityMilli: 1000, UnitPrice: 100, TaxRate: 10, ItemID: &item,
		}},
	}, e.actor())
	if err == nil {
		t.Fatal("**手配済みの受注に、さらに発注できてしまいます**")
	}
	var _ = sql.ErrNoRows
}
