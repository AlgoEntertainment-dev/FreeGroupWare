package purchase_test

// 在庫・受注から発注の下書きを作る試験（2026-09-25 の持ち主の指示 §4-②③）。
//
// 見るところ
//   - 発注点を下回った品目だけが出る。足りている品目は出ない
//   - **すでに発注したぶんを差し引く**（続けて 2 回押しても、二重に頼まない）
//   - 発注の単位（ロット）で切り上がる
//   - 仕入先ごとに 1 件ずつ、下書き（draft）でできる
//   - 受注からは、明細ごとに**まだ発注していない量**までしか作れない
//   - 取り消した受注からは作れない。取り消した発注は、発注済みの数から外れる
//   - **売価は発注に写さない**

import (
	"database/sql"
	"testing"

	"gyomu/app/internal/biz"
	"gyomu/app/internal/purchase"
)

// setReorder は、品目に発注点・いつもの仕入先・発注の単位を入れる。
func (e *env) setReorder(t *testing.T, itemID, reorderMilli, lotMilli int64, supplierID *int64) {
	t.Helper()
	if _, err := e.db.Write().ExecContext(e.ctx,
		`UPDATE item SET reorder_point_milli = ?, order_lot_milli = ?, default_supplier_id = ? WHERE id = ?`,
		reorderMilli, lotMilli, supplierID, itemID); err != nil {
		t.Fatalf("品目の発注点を入れられません: %v", err)
	}
}

// receiveStock は、在庫を増やす（入庫の記録を直に入れる）。
func (e *env) receiveStock(t *testing.T, itemID, qtyMilli int64) {
	t.Helper()
	if _, err := e.db.Write().ExecContext(e.ctx, `
        INSERT INTO stock_move (item_id, kind, quantity_milli, unit_cost, amount, moved_on, created_at, created_by)
        VALUES (?, 'receive', ?, 100, ?, '2026-09-01', '2026-09-01T00:00:00Z', ?)`,
		itemID, qtyMilli, qtyMilli/10, e.userID); err != nil {
		t.Fatalf("在庫を増やせません: %v", err)
	}
}

// 発注点を下回った品目だけが出て、発注の単位で切り上がる。
func TestStockShortagesShowsOnlyWhatIsShort(t *testing.T) {
	e := newEnv(t)
	e.setReorder(t, e.item, 50000, 10000, &e.supplier) // 発注点 50 個・10 個単位
	e.receiveStock(t, e.item, 5000)                    // 手元 5 個 → 45 個足りない

	list, err := e.svc.StockShortages(e.ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 {
		t.Fatalf("足りない品目の件数 = %d（1 件のはず）: %+v", len(list), list)
	}
	got := list[0]
	if got.AvailableMilli != 5000 {
		t.Fatalf("使える量 = %d（5000 のはず）", got.AvailableMilli)
	}
	if got.SuggestMilli != 50000 {
		t.Fatalf("足すとよい量 = %d（45 個を 10 個単位で切り上げて 50 個＝50000 のはず）", got.SuggestMilli)
	}
	if got.SupplierID == nil || *got.SupplierID != e.supplier {
		t.Fatal("いつもの仕入先が出ていません")
	}

	// 足りるまで入れたら、もう出ない
	e.receiveStock(t, e.item, 50000)
	list, err = e.svc.StockShortages(e.ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 0 {
		t.Fatalf("**足りている品目が出ています**: %+v", list)
	}
}

// **すでに発注したぶんを差し引く。**続けて 2 回作っても、二重に頼まない。
func TestStockShortagesSubtractsWhatIsAlreadyOrdered(t *testing.T) {
	e := newEnv(t)
	e.setReorder(t, e.item, 50000, 0, &e.supplier)
	e.receiveStock(t, e.item, 5000)

	list, err := e.svc.StockShortages(e.ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].SuggestMilli != 45000 {
		t.Fatalf("最初の不足 = %+v（45000 のはず）", list)
	}

	// 1 回目の下書きを作る
	made, err := e.svc.CreateFromStock(e.ctx, purchase.StockDraftInput{
		OrderedOn: "2026-09-10",
		Items: []purchase.StockDraftItem{{
			ItemID: e.item, SupplierID: e.supplier, QuantityMilli: list[0].SuggestMilli,
		}},
	}, e.actor())
	if err != nil {
		t.Fatalf("下書きを作れません: %v", err)
	}
	if len(made) != 1 || made[0].Lines != 1 {
		t.Fatalf("作った下書き = %+v", made)
	}
	var status string
	if err := e.db.Read().QueryRowContext(e.ctx,
		`SELECT status FROM purchase_order WHERE id = ?`, made[0].OrderID).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status != "draft" {
		t.Fatalf("作った発注の状態 = %q（**下書きのはず**。勝手に承認・発注しない）", status)
	}

	// 2 回目：**下書きで押さえているので、足りない量は 0**。
	// ただし行は消さず、「下書きで手配中」として、どこで確保しているかを見せる。
	list, err = e.svc.StockShortages(e.ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 {
		t.Fatalf("下書きで押さえた品目が一覧から消えています（どこで確保したか分からなくなります）: %+v", list)
	}
	got := list[0]
	if got.ShortMilli != 0 {
		t.Fatalf("足りない量 = %d（下書きで押さえたので 0 のはず）", got.ShortMilli)
	}
	if got.DraftMilli != 45000 || got.OrderedMilli != 0 {
		t.Fatalf("**下書きを「発注済み」と数えています**: 下書き %d / 発注済み %d",
			got.DraftMilli, got.OrderedMilli)
	}
	if got.State != purchase.StateDraft || got.StateLabel != "下書きで手配中" {
		t.Fatalf("手配の状態 = %q / %q（下書きで手配中のはず）", got.State, got.StateLabel)
	}
	if len(got.Orders) != 1 || got.Orders[0].OrderID != made[0].OrderID || !got.Orders[0].Draft {
		t.Fatalf("どの発注で押さえているかが分かりません: %+v", got.Orders)
	}

	// **下書きを取り消すと、必要な量がまた出る。**
	if err := e.svc.CancelOrder(e.ctx, made[0].OrderID, "やっぱり要らない", e.actor()); err != nil {
		t.Fatal(err)
	}
	list, err = e.svc.StockShortages(e.ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].ShortMilli != 45000 || list[0].DraftMilli != 0 {
		t.Fatalf("**下書きを取り消したのに、押さえたままになっています**: %+v", list)
	}
	if list[0].State != purchase.StateNone {
		t.Fatalf("取り消したあとの状態 = %q（未手配のはず）", list[0].State)
	}
}

// 承認まで進めた発注は「発注済み」、下書きのままなら「下書きで手配中」。
func TestStockShortageTellsDraftFromOrdered(t *testing.T) {
	e := newEnv(t)
	e.setReorder(t, e.item, 50000, 0, &e.supplier)
	e.receiveStock(t, e.item, 5000)

	made, err := e.svc.CreateFromStock(e.ctx, purchase.StockDraftInput{
		OrderedOn: "2026-09-10",
		Items:     []purchase.StockDraftItem{{ItemID: e.item, SupplierID: e.supplier, QuantityMilli: 45000}},
	}, e.actor())
	if err != nil {
		t.Fatal(err)
	}
	list, err := e.svc.StockShortages(e.ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	if list[0].State != purchase.StateDraft {
		t.Fatalf("作った直後の状態 = %q（下書きで手配中のはず）", list[0].State)
	}

	// 承認して発注書まで出すと「発注済み」になる
	if err := e.svc.ApproveOrderWithoutApproval(e.ctx, made[0].OrderID, e.actor()); err != nil {
		t.Fatal(err)
	}
	list, err = e.svc.StockShortages(e.ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	if list[0].State != purchase.StateOrdered {
		t.Fatalf("承認したあとの状態 = %q（発注済みのはず）", list[0].State)
	}
	if list[0].DraftMilli != 0 || list[0].OrderedMilli != 45000 {
		t.Fatalf("下書き %d / 発注済み %d（0 / 45000 のはず）", list[0].DraftMilli, list[0].OrderedMilli)
	}
}

// 下書きの数量を減らすと、足りない量がその分だけ戻る。
func TestStockShortageFollowsDraftQuantity(t *testing.T) {
	e := newEnv(t)
	e.setReorder(t, e.item, 50000, 0, &e.supplier)
	e.receiveStock(t, e.item, 5000)

	made, err := e.svc.CreateFromStock(e.ctx, purchase.StockDraftInput{
		OrderedOn: "2026-09-10",
		Items:     []purchase.StockDraftItem{{ItemID: e.item, SupplierID: e.supplier, QuantityMilli: 45000}},
	}, e.actor())
	if err != nil {
		t.Fatal(err)
	}
	po, err := e.svc.GetOrder(e.ctx, made[0].OrderID)
	if err != nil {
		t.Fatal(err)
	}
	// 45 個 → 20 個に減らす
	line := po.Lines[0]
	if _, err := e.svc.SaveOrder(e.ctx, po.ID, purchase.OrderInput{
		SupplierID: po.SupplierID, OrderedOn: po.OrderedOn, Version: po.Version,
		Lines: []purchase.OrderLineInput{{
			ItemID: line.ItemID, ItemName: line.ItemName, QuantityMilli: 20000,
			Unit: line.Unit, UnitPrice: line.UnitPrice, TaxRate: line.TaxRate,
		}},
	}, e.actor()); err != nil {
		t.Fatalf("下書きの数量を変えられません: %v", err)
	}
	list, err := e.svc.StockShortages(e.ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	if list[0].DraftMilli != 20000 || list[0].ShortMilli != 25000 {
		t.Fatalf("**数量を減らしたのに、押さえた量が戻っていません**: 下書き %d / 足りない %d（20000 / 25000 のはず）",
			list[0].DraftMilli, list[0].ShortMilli)
	}
}

// 仕入先が 2 つあれば、発注の下書きも 2 件に分かれる。
func TestStockDraftSplitsBySupplier(t *testing.T) {
	e := newEnv(t)
	other, err := e.svc.SaveSupplier(e.ctx, 0, purchase.SupplierInput{
		Name: "仕入先B", ClosingDay: 31, PaymentMonthOffset: 1, PaymentDay: 31,
		PaymentMethod: "bank", IsActive: true,
	}, e.actor())
	if err != nil {
		t.Fatal(err)
	}
	var item2 int64
	if err := e.db.Tx(e.ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(e.ctx, `
            INSERT INTO item (code, name, unit, unit_cost, created_at, updated_at)
            VALUES ('I-002','ボルト','個',200,'2026-09-01T00:00:00Z','2026-09-01T00:00:00Z')`)
		if err != nil {
			return err
		}
		item2, _ = res.LastInsertId()
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	made, err := e.svc.CreateFromStock(e.ctx, purchase.StockDraftInput{
		OrderedOn: "2026-09-10",
		Items: []purchase.StockDraftItem{
			{ItemID: e.item, SupplierID: e.supplier, QuantityMilli: 10000},
			{ItemID: item2, SupplierID: other, QuantityMilli: 5000},
		},
	}, e.actor())
	if err != nil {
		t.Fatal(err)
	}
	if len(made) != 2 {
		t.Fatalf("作った下書きの件数 = %d（仕入先ごとに 1 件で 2 件のはず）: %+v", len(made), made)
	}
}

// --- ③ 受注 → 発注 ----------------------------------------------------------

// salesOrder は、受注を 1 件作って明細の id を返す。
func (e *env) salesOrder(t *testing.T, qtyMilli, sellPrice int64) (int64, int64) {
	t.Helper()
	var orderID, lineID int64
	if err := e.db.Tx(e.ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(e.ctx, `
            INSERT INTO customer (code, name, created_at, updated_at)
            VALUES ('C-0001','得意先A','2026-09-01T00:00:00Z','2026-09-01T00:00:00Z')`)
		if err != nil {
			return err
		}
		customer, _ := res.LastInsertId()
		res, err = tx.ExecContext(e.ctx, `
            INSERT INTO sales_order (order_no, customer_id, subject, ordered_on, due_on, status, created_at, updated_at)
            VALUES ('SO-0001', ?, '工事一式', '2026-09-01', '2026-10-31', 'open',
                    '2026-09-01T00:00:00Z','2026-09-01T00:00:00Z')`, customer)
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

// 受注から発注の下書きを作ると、まだ発注していない量が減る。売価は写さない。
func TestSalesOrderDraftTracksRemaining(t *testing.T) {
	e := newEnv(t)
	soID, lineID := e.salesOrder(t, 3000, 200000) // 3 台・売価 200,000 円

	src, err := e.svc.SalesOrderForPurchase(e.ctx, soID)
	if err != nil {
		t.Fatal(err)
	}
	if len(src.Lines) != 1 || src.Lines[0].RemainMilli != 3000 {
		t.Fatalf("最初の残り = %+v（3000 のはず）", src.Lines)
	}

	// 2 台だけ発注する
	made, err := e.svc.CreateFromSalesOrder(e.ctx, soID, purchase.SalesOrderDraftInput{
		SupplierID: e.supplier, OrderedOn: "2026-09-10",
		Lines: []purchase.SalesOrderDraftLine{{OrderLineID: lineID, QuantityMilli: 2000, UnitPrice: 120000, TaxRate: 10}},
	}, e.actor())
	if err != nil {
		t.Fatalf("受注から発注を作れません: %v", err)
	}
	po, err := e.svc.GetOrder(e.ctx, made.OrderID)
	if err != nil {
		t.Fatal(err)
	}
	if po.Status != "draft" {
		t.Fatalf("作った発注の状態 = %q（下書きのはず）", po.Status)
	}
	if po.SourceOrderID == nil || *po.SourceOrderID != soID || po.SourceOrderNo != "SO-0001" {
		t.Fatalf("元の受注が付いていません: %+v / %q", po.SourceOrderID, po.SourceOrderNo)
	}
	if po.Lines[0].UnitPrice != 120000 {
		t.Fatalf("**売価が発注に写っています**（単価 = %d。入れた 120000 のはず）", po.Lines[0].UnitPrice)
	}
	if po.Lines[0].SourceOrderLineID == nil || *po.Lines[0].SourceOrderLineID != lineID {
		t.Fatal("元の受注明細が付いていません")
	}

	// 残りは 1 台
	src, err = e.svc.SalesOrderForPurchase(e.ctx, soID)
	if err != nil {
		t.Fatal(err)
	}
	// **できたのは下書きなので「発注済み」ではない。**「下書きで手配中」として数える
	if src.Lines[0].DraftMilli != 2000 || src.Lines[0].OrderedMilli != 0 {
		t.Fatalf("**下書きを「発注済み」と数えています**: 下書き %d / 発注済み %d",
			src.Lines[0].DraftMilli, src.Lines[0].OrderedMilli)
	}
	if src.Lines[0].ArrangedMilli != 2000 || src.Lines[0].RemainMilli != 1000 {
		t.Fatalf("手配中 = %d / 残り = %d（2000 / 1000 のはず）",
			src.Lines[0].ArrangedMilli, src.Lines[0].RemainMilli)
	}
	if src.Lines[0].State != purchase.StateDraft || src.Lines[0].StateLabel != "下書きで手配中" {
		t.Fatalf("手配の状態 = %q / %q", src.Lines[0].State, src.Lines[0].StateLabel)
	}
	if len(src.Orders) != 1 || src.Orders[0].OrderID != made.OrderID {
		t.Fatalf("受注の画面に出す「作った発注」が合いません: %+v", src.Orders)
	}

	// 残りを超える量は断る（**二重発注を防ぐ**）
	_, err = e.svc.CreateFromSalesOrder(e.ctx, soID, purchase.SalesOrderDraftInput{
		SupplierID: e.supplier, OrderedOn: "2026-09-11",
		Lines: []purchase.SalesOrderDraftLine{{OrderLineID: lineID, QuantityMilli: 2000, TaxRate: 10}},
	}, e.actor())
	var ve *biz.ValidationError
	if !asValidation(err, &ve) {
		t.Fatalf("**まだ発注していない量を超えて発注できてしまいます**: %v", err)
	}
}

// 取り消した発注は、発注済みの数から外れる（頼み直せる）。
func TestCancelledOrderFreesTheRemaining(t *testing.T) {
	e := newEnv(t)
	soID, lineID := e.salesOrder(t, 3000, 200000)

	made, err := e.svc.CreateFromSalesOrder(e.ctx, soID, purchase.SalesOrderDraftInput{
		SupplierID: e.supplier, OrderedOn: "2026-09-10",
		Lines: []purchase.SalesOrderDraftLine{{OrderLineID: lineID, QuantityMilli: 3000, TaxRate: 10}},
	}, e.actor())
	if err != nil {
		t.Fatal(err)
	}
	if err := e.svc.CancelOrder(e.ctx, made.OrderID, "先方の都合で取りやめ", e.actor()); err != nil {
		t.Fatalf("発注を取り消せません: %v", err)
	}
	src, err := e.svc.SalesOrderForPurchase(e.ctx, soID)
	if err != nil {
		t.Fatal(err)
	}
	if src.Lines[0].RemainMilli != 3000 {
		t.Fatalf("取り消したあとの残り = %d（3000 に戻るはず）", src.Lines[0].RemainMilli)
	}
	if src.Lines[0].State != purchase.StateNone {
		t.Fatalf("取り消したあとの状態 = %q（未手配のはず）", src.Lines[0].State)
	}
}

// **同じ需要を二重に手配しない。**
//
// 受注から在庫の品目を選んで発注すると、在庫の不足の一覧でも「手配中」として数える。
func TestSalesOrderDraftCountsAsStockArrangement(t *testing.T) {
	e := newEnv(t)
	e.setReorder(t, e.item, 50000, 0, &e.supplier)
	e.receiveStock(t, e.item, 5000)
	soID, lineID := e.salesOrder(t, 10000, 200000)

	before, err := e.svc.StockShortages(e.ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	if before[0].ShortMilli != 45000 {
		t.Fatalf("はじめの不足 = %d（45000 のはず）", before[0].ShortMilli)
	}

	// 受注から、在庫の品目として 10 個を手配する
	item := e.item
	if _, err := e.svc.CreateFromSalesOrder(e.ctx, soID, purchase.SalesOrderDraftInput{
		SupplierID: e.supplier, OrderedOn: "2026-09-10",
		Lines: []purchase.SalesOrderDraftLine{{
			OrderLineID: lineID, QuantityMilli: 10000, UnitPrice: 100, TaxRate: 10, ItemID: &item,
		}},
	}, e.actor()); err != nil {
		t.Fatal(err)
	}

	after, err := e.svc.StockShortages(e.ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	if after[0].DraftMilli != 10000 {
		t.Fatalf("**受注から手配したぶんが、在庫の側で数えられていません**（二重に手配してしまいます）: 下書き %d",
			after[0].DraftMilli)
	}
	if after[0].ShortMilli != 35000 {
		t.Fatalf("受注の手配を引いた不足 = %d（35000 のはず）", after[0].ShortMilli)
	}
	if len(after[0].Orders) != 1 || after[0].Orders[0].SourceOrderNo != "SO-0001" {
		t.Fatalf("どの受注から手配したかが分かりません: %+v", after[0].Orders)
	}
}

// 取り消した受注からは、発注を作れない。
func TestCancelledSalesOrderCannotMakePurchaseOrder(t *testing.T) {
	e := newEnv(t)
	soID, lineID := e.salesOrder(t, 3000, 200000)
	if _, err := e.db.Write().ExecContext(e.ctx,
		`UPDATE sales_order SET status = 'cancelled' WHERE id = ?`, soID); err != nil {
		t.Fatal(err)
	}
	_, err := e.svc.CreateFromSalesOrder(e.ctx, soID, purchase.SalesOrderDraftInput{
		SupplierID: e.supplier, OrderedOn: "2026-09-10",
		Lines: []purchase.SalesOrderDraftLine{{OrderLineID: lineID, QuantityMilli: 1000, TaxRate: 10}},
	}, e.actor())
	if err == nil {
		t.Fatal("**取り消した受注から発注が作れてしまいます**")
	}
}
