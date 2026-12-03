package purchase_test

// 購買の業務の試験。
//
// 見るところ（2026-09-25 の持ち主の指示）
//   - 部分入荷と未入荷残
//   - 検収でやり直しても**在庫が二重に増えない**
//   - 仕入返品と、取り消したあとの残高が明細と合う
//   - 一部払い・まとめ払いで、**買掛の金額を超えて充てられない**
//   - 経費精算と**同じ支出を二重に計上しない**
//   - 在庫を動かさない購買（サービス・経費）
//   - 発注 → 検収 → 仕入 → 買掛 → 支払 の通し

import (
	"context"
	"database/sql"
	"testing"

	"gyomu/app/internal/approval"
	"gyomu/app/internal/biz"
	"gyomu/app/internal/purchase"
	"gyomu/app/internal/store"
	"gyomu/app/internal/testfixture"
)

type env struct {
	db       *store.DB
	svc      *purchase.Service
	ctx      context.Context
	supplier int64
	item     int64
	empID    int64
	userID   int64
}

func newEnv(t testing.TB) *env {
	t.Helper()
	db := testfixture.NewDB(t)
	testfixture.Company(t, db, "試験株式会社")
	deptID := testfixture.Department(t, db, "D1", "購買部", 0)
	empID := testfixture.Employee(t, db, "E001", "山田", "太郎", deptID)
	userID := testfixture.User(t, db, "yamada", "山田 太郎", empID, "admin")
	ctx := context.Background()
	e := &env{db: db, svc: purchase.NewService(db), ctx: ctx, empID: empID, userID: userID}

	// この試験では、ことわりが無いかぎり承認は使わない設定にする
	if _, err := db.Write().ExecContext(ctx,
		`UPDATE approval_target_type SET enabled = 0 WHERE code = 'purchase_order'`); err != nil {
		t.Fatal(err)
	}
	var err error
	e.supplier, err = e.svc.SaveSupplier(ctx, 0, purchase.SupplierInput{
		Name: "仕入先A", ClosingDay: 31, PaymentMonthOffset: 1, PaymentDay: 31,
		PaymentMethod: "bank", IsActive: true,
	}, e.actor())
	if err != nil {
		t.Fatalf("仕入先を作れません: %v", err)
	}
	if err := db.Tx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `
            INSERT INTO item (code, name, unit, unit_cost, created_at, updated_at)
            VALUES ('I-001','ねじ','個',100,'2026-09-01T00:00:00Z','2026-09-01T00:00:00Z')`)
		if err != nil {
			return err
		}
		e.item, _ = res.LastInsertId()
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return e
}

func (e *env) actor() biz.Actor { return biz.Actor{UserID: e.userID, LoginID: "yamada"} }

// onHand は、その品目のいまの在庫（stock_move の合計）。
func (e *env) onHand(t *testing.T, itemID int64) int64 {
	t.Helper()
	var v int64
	if err := e.db.Read().QueryRowContext(e.ctx,
		`SELECT COALESCE(SUM(quantity_milli),0) FROM stock_move WHERE item_id = ?`, itemID).Scan(&v); err != nil {
		t.Fatal(err)
	}
	return v
}

// order は、発注を作って承認済みにし、発注書まで出す。
func (e *env) order(t *testing.T, lines ...purchase.OrderLineInput) int64 {
	t.Helper()
	id, err := e.svc.SaveOrder(e.ctx, 0, purchase.OrderInput{
		SupplierID: e.supplier, OrderedOn: "2026-09-01", DueOn: "2026-09-30", Lines: lines,
	}, e.actor())
	if err != nil {
		t.Fatalf("発注を作れません: %v", err)
	}
	if err := e.svc.ApproveOrderWithoutApproval(e.ctx, id, e.actor()); err != nil {
		t.Fatalf("承認済みにできません: %v", err)
	}
	if err := e.svc.IssueOrder(e.ctx, id, e.actor()); err != nil {
		t.Fatalf("発注書を出せません: %v", err)
	}
	return id
}

func stockLine(itemID int64, qtyMilli, price int64) purchase.OrderLineInput {
	return purchase.OrderLineInput{
		ItemID: &itemID, ItemName: "ねじ", QuantityMilli: qtyMilli, Unit: "個",
		UnitPrice: price, TaxRate: 10,
	}
}

// --- 発注 --------------------------------------------------------------------

// 発注は、承認が要る設定のときに、その場で承認済みにできない。
func TestOrderCannotSkipApproval(t *testing.T) {
	e := newEnv(t)
	if _, err := e.db.Write().ExecContext(e.ctx,
		`UPDATE approval_target_type SET enabled = 1 WHERE code = 'purchase_order'`); err != nil {
		t.Fatal(err)
	}
	e.svc.SetApproval(approval.NewEngine(e.db))

	id, err := e.svc.SaveOrder(e.ctx, 0, purchase.OrderInput{
		SupplierID: e.supplier, OrderedOn: "2026-09-01",
		Lines: []purchase.OrderLineInput{stockLine(e.item, 10000, 100)},
	}, e.actor())
	if err != nil {
		t.Fatal(err)
	}
	err = e.svc.ApproveOrderWithoutApproval(e.ctx, id, e.actor())
	if !biz.IsCode(err, purchase.CodeApprovalOpen) {
		t.Fatalf("**承認を飛ばして承認済みにできてしまいます**: %v", err)
	}
	// 承認前は発注書も出せない
	if err := e.svc.IssueOrder(e.ctx, id, e.actor()); err == nil {
		t.Fatal("**承認前に発注書が出せてしまいます**")
	}
}

// 承認の道を通ると、承認済みになって発注書が出せる。
func TestOrderThroughApproval(t *testing.T) {
	e := newEnv(t)
	testfixture.EnableApprovalTarget(t, e.db, "purchase_order")
	bossEmp := testfixture.Employee(t, e.db, "E002", "佐藤", "一郎", 0)
	boss := testfixture.User(t, e.db, "sato", "佐藤 一郎", bossEmp, "admin")
	testfixture.Route(t, e.db, "purchase_order", "発注の承認", 10, "",
		testfixture.RouteStep{StepNo: 1, Name: "上長", ApproverKind: "user", ApproverUserID: boss})
	eng := approval.NewEngine(e.db)
	e.svc.SetApproval(eng)

	id, err := e.svc.SaveOrder(e.ctx, 0, purchase.OrderInput{
		SupplierID: e.supplier, OrderedOn: "2026-09-01",
		Lines: []purchase.OrderLineInput{stockLine(e.item, 10000, 100)},
	}, e.actor())
	if err != nil {
		t.Fatal(err)
	}
	if err := e.svc.SubmitOrder(e.ctx, id, "お願いします", e.actor()); err != nil {
		t.Fatalf("申請できません: %v", err)
	}
	got, err := e.svc.GetOrder(e.ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != "pending" {
		t.Fatalf("申請したのに状態 = %s（承認待ちのはず）", got.Status)
	}
	req, err := eng.Current(e.ctx, "purchase_order", id)
	if err != nil || req == nil {
		t.Fatalf("申請が見つかりません: %v", err)
	}
	if _, err := eng.Act(e.ctx, approval.ActInput{
		RequestID: req.ID, Action: "approve", ActorUserID: boss,
	}); err != nil {
		t.Fatalf("承認できません: %v", err)
	}
	got, err = e.svc.GetOrder(e.ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != "approved" {
		t.Fatalf("承認したのに状態 = %s（承認済みのはず）", got.Status)
	}
	if err := e.svc.IssueOrder(e.ctx, id, e.actor()); err != nil {
		t.Fatalf("承認後に発注書を出せません: %v", err)
	}
}

// --- 入荷・検収 ---------------------------------------------------------------

// 部分入荷のとき、未入荷残が残る。全部そろうと発注が完了になる。
func TestPartialReceiptLeavesRemaining(t *testing.T) {
	e := newEnv(t)
	poID := e.order(t, stockLine(e.item, 10000, 100)) // 10 個

	grID, err := e.svc.SaveReceipt(e.ctx, 0, purchase.ReceiptInput{
		PurchaseOrderID: poID, ReceivedOn: "2026-09-10",
		Lines: []purchase.ReceiptLineInput{{
			PurchaseOrderLineID: e.lineID(t, poID, 1), ReceivedMilli: 4000, AcceptedMilli: 4000,
		}},
	}, e.actor())
	if err != nil {
		t.Fatalf("入荷を作れません: %v", err)
	}
	if err := e.svc.ConfirmReceipt(e.ctx, grID, e.actor()); err != nil {
		t.Fatalf("検収できません: %v", err)
	}
	po, err := e.svc.GetOrder(e.ctx, poID)
	if err != nil {
		t.Fatal(err)
	}
	if po.Lines[0].RemainingMilli != 6000 {
		t.Fatalf("未入荷残 = %d（6000 のはず）", po.Lines[0].RemainingMilli)
	}
	if po.Status != "issued" {
		t.Fatalf("まだ残りがあるのに状態 = %s", po.Status)
	}
	if got := e.onHand(t, e.item); got != 4000 {
		t.Fatalf("在庫 = %d（4000 のはず）", got)
	}

	// 残りを入荷する
	gr2, err := e.svc.SaveReceipt(e.ctx, 0, purchase.ReceiptInput{
		PurchaseOrderID: poID, ReceivedOn: "2026-09-20",
		Lines: []purchase.ReceiptLineInput{{
			PurchaseOrderLineID: e.lineID(t, poID, 1), ReceivedMilli: 6000, AcceptedMilli: 6000,
		}},
	}, e.actor())
	if err != nil {
		t.Fatal(err)
	}
	if err := e.svc.ConfirmReceipt(e.ctx, gr2, e.actor()); err != nil {
		t.Fatal(err)
	}
	po, err = e.svc.GetOrder(e.ctx, poID)
	if err != nil {
		t.Fatal(err)
	}
	if po.Status != "closed" {
		t.Fatalf("全部そろったのに状態 = %s（完了のはず）", po.Status)
	}
	if got := e.onHand(t, e.item); got != 10000 {
		t.Fatalf("在庫 = %d（10000 のはず）", got)
	}
}

// 頼んだ量を超えて検収できない。
func TestCannotReceiveMoreThanOrdered(t *testing.T) {
	e := newEnv(t)
	poID := e.order(t, stockLine(e.item, 10000, 100))
	_, err := e.svc.SaveReceipt(e.ctx, 0, purchase.ReceiptInput{
		PurchaseOrderID: poID, ReceivedOn: "2026-09-10",
		Lines: []purchase.ReceiptLineInput{{
			PurchaseOrderLineID: e.lineID(t, poID, 1), ReceivedMilli: 12000, AcceptedMilli: 12000,
		}},
	}, e.actor())
	if err == nil {
		t.Fatal("**頼んだ量を超えて検収できてしまいます**")
	}
	var ve *biz.ValidationError
	if !asValidation(err, &ve) {
		t.Fatalf("入力の誤りとして断っていません: %v", err)
	}
}

// 検収で数が減ったぶんは、在庫にも仕入にも載らない。
func TestInspectionReducesQuantity(t *testing.T) {
	e := newEnv(t)
	poID := e.order(t, stockLine(e.item, 10000, 100))
	grID, err := e.svc.SaveReceipt(e.ctx, 0, purchase.ReceiptInput{
		PurchaseOrderID: poID, ReceivedOn: "2026-09-10",
		Lines: []purchase.ReceiptLineInput{{
			PurchaseOrderLineID: e.lineID(t, poID, 1),
			ReceivedMilli:       10000, AcceptedMilli: 9000, RejectReason: "1 個は傷",
		}},
	}, e.actor())
	if err != nil {
		t.Fatal(err)
	}
	if err := e.svc.ConfirmReceipt(e.ctx, grID, e.actor()); err != nil {
		t.Fatal(err)
	}
	if got := e.onHand(t, e.item); got != 9000 {
		t.Fatalf("在庫 = %d（検収した 9000 のはず）", got)
	}
	in, err := e.svc.PrepareFromReceipt(e.ctx, grID)
	if err != nil {
		t.Fatal(err)
	}
	if in.Lines[0].QuantityMilli != 9000 {
		t.Fatalf("仕入の数量 = %d（検収した 9000 のはず）", in.Lines[0].QuantityMilli)
	}
}

// **検収をやり直しても、在庫は二重に増えない。**
func TestConfirmReceiptIsIdempotent(t *testing.T) {
	e := newEnv(t)
	poID := e.order(t, stockLine(e.item, 10000, 100))
	grID, err := e.svc.SaveReceipt(e.ctx, 0, purchase.ReceiptInput{
		PurchaseOrderID: poID, ReceivedOn: "2026-09-10",
		Lines: []purchase.ReceiptLineInput{{
			PurchaseOrderLineID: e.lineID(t, poID, 1), ReceivedMilli: 10000, AcceptedMilli: 10000,
		}},
	}, e.actor())
	if err != nil {
		t.Fatal(err)
	}
	if err := e.svc.ConfirmReceipt(e.ctx, grID, e.actor()); err != nil {
		t.Fatal(err)
	}
	// 2 回目は断られる（状態が変わっているため）
	if err := e.svc.ConfirmReceipt(e.ctx, grID, e.actor()); !biz.IsCode(err, purchase.CodeAlreadyClosed) {
		t.Fatalf("2 回目の検収が断られていません: %v", err)
	}
	if got := e.onHand(t, e.item); got != 10000 {
		t.Fatalf("**在庫が二重に増えています**: %d（10000 のはず）", got)
	}
	var moves int
	if err := e.db.Read().QueryRowContext(e.ctx,
		`SELECT COUNT(*) FROM stock_move WHERE source_type = 'goods_receipt_line'`).Scan(&moves); err != nil {
		t.Fatal(err)
	}
	if moves != 1 {
		t.Fatalf("在庫の増減 = %d 行（1 行のはず）", moves)
	}
}

// 検収を取り消すと、在庫は逆の記録で戻り、未入荷残も戻る。
func TestCancelReceiptRestoresStock(t *testing.T) {
	e := newEnv(t)
	poID := e.order(t, stockLine(e.item, 10000, 100))
	grID, err := e.svc.SaveReceipt(e.ctx, 0, purchase.ReceiptInput{
		PurchaseOrderID: poID, ReceivedOn: "2026-09-10",
		Lines: []purchase.ReceiptLineInput{{
			PurchaseOrderLineID: e.lineID(t, poID, 1), ReceivedMilli: 10000, AcceptedMilli: 10000,
		}},
	}, e.actor())
	if err != nil {
		t.Fatal(err)
	}
	if err := e.svc.ConfirmReceipt(e.ctx, grID, e.actor()); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.CancelReceipt(e.ctx, grID, "誤って登録した", e.actor()); err != nil {
		t.Fatalf("検収を取り消せません: %v", err)
	}
	if got := e.onHand(t, e.item); got != 0 {
		t.Fatalf("取り消したのに在庫 = %d（0 のはず）", got)
	}
	// **元の記録は消えていない**（追記専用）
	var n int
	if err := e.db.Read().QueryRowContext(e.ctx, `SELECT COUNT(*) FROM stock_move`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Fatalf("在庫の記録 = %d 行（入庫 1 + 取消 1 のはず）", n)
	}
	po, err := e.svc.GetOrder(e.ctx, poID)
	if err != nil {
		t.Fatal(err)
	}
	if po.Lines[0].RemainingMilli != 10000 {
		t.Fatalf("未入荷残 = %d（10000 に戻るはず）", po.Lines[0].RemainingMilli)
	}
	if po.Status != "issued" {
		t.Fatalf("完了のままです: %s", po.Status)
	}
}

// 検収済みの入荷がある発注は取り消せない。
func TestCannotCancelOrderWithReceipts(t *testing.T) {
	e := newEnv(t)
	poID := e.order(t, stockLine(e.item, 10000, 100))
	grID, err := e.svc.SaveReceipt(e.ctx, 0, purchase.ReceiptInput{
		PurchaseOrderID: poID, ReceivedOn: "2026-09-10",
		Lines: []purchase.ReceiptLineInput{{
			PurchaseOrderLineID: e.lineID(t, poID, 1), ReceivedMilli: 5000, AcceptedMilli: 5000,
		}},
	}, e.actor())
	if err != nil {
		t.Fatal(err)
	}
	if err := e.svc.ConfirmReceipt(e.ctx, grID, e.actor()); err != nil {
		t.Fatal(err)
	}
	err = e.svc.CancelOrder(e.ctx, poID, "やめた", e.actor())
	if !biz.IsCode(err, purchase.CodeHasReceipts) {
		t.Fatalf("入荷済みの発注が取り消せてしまいます: %v", err)
	}
}

// --- 仕入・買掛・支払 ----------------------------------------------------------

// 発注 → 検収 → 仕入 → 買掛 → 支払 の通し。
func TestFullFlow(t *testing.T) {
	e := newEnv(t)
	poID := e.order(t, stockLine(e.item, 10000, 100)) // 1,000 円 + 税 = 1,100 円
	grID := e.receiveAll(t, poID, 10000)

	in, err := e.svc.PrepareFromReceipt(e.ctx, grID)
	if err != nil {
		t.Fatal(err)
	}
	in.SupplierInvoiceNo = "A-123"
	puID, err := e.svc.SavePurchase(e.ctx, 0, *in, e.actor())
	if err != nil {
		t.Fatalf("仕入を作れません: %v", err)
	}
	if err := e.svc.ConfirmPurchase(e.ctx, puID, e.actor()); err != nil {
		t.Fatalf("仕入を計上できません: %v", err)
	}
	pu, err := e.svc.GetPurchase(e.ctx, puID)
	if err != nil {
		t.Fatal(err)
	}
	if pu.Total != 1100 {
		t.Fatalf("仕入の金額 = %d（1100 のはず）", pu.Total)
	}
	if pu.Payable == nil {
		t.Fatal("**買掛が立っていません**")
	}
	if pu.Payable.Amount != 1100 || pu.Payable.Remaining != 1100 {
		t.Fatalf("買掛 = %d / 残り %d（1100 / 1100 のはず）", pu.Payable.Amount, pu.Payable.Remaining)
	}
	// 締日 31・翌月 31 → 2026-10-31
	if pu.Payable.DueOn != "2026-10-31" {
		t.Fatalf("支払期日 = %s（2026-10-31 のはず）", pu.Payable.DueOn)
	}

	// 支払う
	payID, err := e.svc.SavePayment(e.ctx, 0, purchase.PaymentInput{
		SupplierID: e.supplier, PaidOn: "2026-10-31", Amount: 1100, Method: "bank",
		Allocations: []purchase.PaymentAllocationInput{{PayableID: pu.Payable.ID, Amount: 1100}},
	}, e.actor())
	if err != nil {
		t.Fatalf("支払を記録できません: %v", err)
	}
	pa, err := e.svc.GetPayable(e.ctx, pu.Payable.ID)
	if err != nil {
		t.Fatal(err)
	}
	if pa.Status != "paid" || pa.Remaining != 0 {
		t.Fatalf("買掛の状態 = %s / 残り %d（支払済み / 0 のはず）", pa.Status, pa.Remaining)
	}
	pay, err := e.svc.GetPayment(e.ctx, payID)
	if err != nil {
		t.Fatal(err)
	}
	if len(pay.Allocations) != 1 || pay.Allocations[0].Amount != 1100 {
		t.Fatalf("充当の明細が合いません: %+v", pay.Allocations)
	}
}

// 相手の請求額が発注額と違うとき、差が見える。
func TestAmountDifferenceVisible(t *testing.T) {
	e := newEnv(t)
	poID := e.order(t, stockLine(e.item, 10000, 100)) // 発注 1,100 円（税込）
	grID := e.receiveAll(t, poID, 10000)
	in, err := e.svc.PrepareFromReceipt(e.ctx, grID)
	if err != nil {
		t.Fatal(err)
	}
	in.Lines[0].UnitPrice = 120 // 相手の請求は 1 個 120 円だった
	puID, err := e.svc.SavePurchase(e.ctx, 0, *in, e.actor())
	if err != nil {
		t.Fatal(err)
	}
	pu, err := e.svc.GetPurchase(e.ctx, puID)
	if err != nil {
		t.Fatal(err)
	}
	if pu.OrderAmount != 1100 {
		t.Fatalf("発注額 = %d（1100 のはず）", pu.OrderAmount)
	}
	if pu.Total != 1320 || pu.AmountDiff != 220 {
		t.Fatalf("請求額 = %d・差 = %d（1320 / 220 のはず）", pu.Total, pu.AmountDiff)
	}
}

// **部分入荷のとき、発注額は「今回のぶん」で比べる。**
//
// 発注の合計と比べると、いつも安く見えてしまう（2026-09-25 に実機で見つけた）。
func TestOrderAmountUsesReceivedPortion(t *testing.T) {
	e := newEnv(t)
	// 10 個 @ 500 円（税込 5,500 円）＋ 保守 1 式 @ 50,000 円（税込 55,000 円）
	poID := e.order(t,
		stockLine(e.item, 10000, 500),
		purchase.OrderLineInput{
			ItemName: "保守費用", QuantityMilli: 1000, Unit: "式", UnitPrice: 50000, TaxRate: 10,
		})
	// 3 個だけ検収する
	grID, err := e.svc.SaveReceipt(e.ctx, 0, purchase.ReceiptInput{
		PurchaseOrderID: poID, ReceivedOn: "2026-09-10",
		Lines: []purchase.ReceiptLineInput{{
			PurchaseOrderLineID: e.lineID(t, poID, 1),
			ReceivedMilli:       4000, AcceptedMilli: 3000, RejectReason: "1 個が破損",
		}},
	}, e.actor())
	if err != nil {
		t.Fatal(err)
	}
	if err := e.svc.ConfirmReceipt(e.ctx, grID, e.actor()); err != nil {
		t.Fatal(err)
	}
	in, err := e.svc.PrepareFromReceipt(e.ctx, grID)
	if err != nil {
		t.Fatal(err)
	}
	puID, err := e.svc.SavePurchase(e.ctx, 0, *in, e.actor())
	if err != nil {
		t.Fatal(err)
	}
	pu, err := e.svc.GetPurchase(e.ctx, puID)
	if err != nil {
		t.Fatal(err)
	}
	// 3 個 × 500 円 = 1,500 円 + 税 150 円 = 1,650 円
	if pu.OrderAmount != 1650 {
		t.Fatalf("発注額 = %d（今回のぶん 1650 のはず。発注の合計 60500 ではない）", pu.OrderAmount)
	}
	if pu.AmountDiff != 0 {
		t.Fatalf("値段が同じなのに差 = %d（0 のはず）", pu.AmountDiff)
	}

	// 相手の請求が 1 個 520 円だったとき、差は 3 個ぶんだけ出る
	in.Lines[0].UnitPrice = 520
	if _, err := e.svc.SavePurchase(e.ctx, puID, *in, e.actor()); err != nil {
		t.Fatal(err)
	}
	pu, err = e.svc.GetPurchase(e.ctx, puID)
	if err != nil {
		t.Fatal(err)
	}
	if pu.Total != 1716 || pu.AmountDiff != 66 {
		t.Fatalf("請求額 = %d・差 = %d（1716 / 66 のはず）", pu.Total, pu.AmountDiff)
	}
}

// 同じ入荷から仕入を 2 回起こせない。
func TestNoDoublePurchaseFromReceipt(t *testing.T) {
	e := newEnv(t)
	poID := e.order(t, stockLine(e.item, 10000, 100))
	grID := e.receiveAll(t, poID, 10000)
	in, err := e.svc.PrepareFromReceipt(e.ctx, grID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.SavePurchase(e.ctx, 0, *in, e.actor()); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.PrepareFromReceipt(e.ctx, grID); !biz.IsCode(err, purchase.CodeDoubleCount) {
		t.Fatalf("**同じ入荷から 2 回目の仕入が起こせてしまいます**: %v", err)
	}
}

// 一部払い → 残りの払いで、買掛の残りが明細と合う。
func TestPartialPayment(t *testing.T) {
	e := newEnv(t)
	payableID := e.purchaseWithPayable(t, 10000, 100) // 1,100 円

	if _, err := e.svc.SavePayment(e.ctx, 0, purchase.PaymentInput{
		SupplierID: e.supplier, PaidOn: "2026-10-31", Amount: 600,
		Allocations: []purchase.PaymentAllocationInput{{PayableID: payableID, Amount: 600}},
	}, e.actor()); err != nil {
		t.Fatal(err)
	}
	pa, err := e.svc.GetPayable(e.ctx, payableID)
	if err != nil {
		t.Fatal(err)
	}
	if pa.Status != "partial" || pa.Remaining != 500 {
		t.Fatalf("状態 = %s / 残り %d（一部払い / 500 のはず）", pa.Status, pa.Remaining)
	}
	if _, err := e.svc.SavePayment(e.ctx, 0, purchase.PaymentInput{
		SupplierID: e.supplier, PaidOn: "2026-11-30", Amount: 500,
		Allocations: []purchase.PaymentAllocationInput{{PayableID: payableID, Amount: 500}},
	}, e.actor()); err != nil {
		t.Fatal(err)
	}
	pa, err = e.svc.GetPayable(e.ctx, payableID)
	if err != nil {
		t.Fatal(err)
	}
	if pa.Status != "paid" || pa.Remaining != 0 {
		t.Fatalf("状態 = %s / 残り %d（支払済み / 0 のはず）", pa.Status, pa.Remaining)
	}
	if len(pa.Payments) != 2 {
		t.Fatalf("充当の記録 = %d 件（2 件のはず）", len(pa.Payments))
	}
}

// **買掛の金額を超えて充てられない。**
func TestCannotOverAllocate(t *testing.T) {
	e := newEnv(t)
	payableID := e.purchaseWithPayable(t, 10000, 100) // 1,100 円

	if _, err := e.svc.SavePayment(e.ctx, 0, purchase.PaymentInput{
		SupplierID: e.supplier, PaidOn: "2026-10-31", Amount: 1000,
		Allocations: []purchase.PaymentAllocationInput{{PayableID: payableID, Amount: 1000}},
	}, e.actor()); err != nil {
		t.Fatal(err)
	}
	// 残り 100 円のところへ 200 円を充てようとする
	_, err := e.svc.SavePayment(e.ctx, 0, purchase.PaymentInput{
		SupplierID: e.supplier, PaidOn: "2026-11-30", Amount: 200,
		Allocations: []purchase.PaymentAllocationInput{{PayableID: payableID, Amount: 200}},
	}, e.actor())
	if !biz.IsCode(err, purchase.CodeOverAllocate) {
		t.Fatalf("**買掛の金額を超えて充てられてしまいます**: %v", err)
	}
	pa, err := e.svc.GetPayable(e.ctx, payableID)
	if err != nil {
		t.Fatal(err)
	}
	if pa.PaidAmount != 1000 {
		t.Fatalf("充当済み = %d（1000 のはず）", pa.PaidAmount)
	}
}

// まとめ払い（1 回の支払を複数の買掛へ）。
func TestConsolidatedPayment(t *testing.T) {
	e := newEnv(t)
	p1 := e.purchaseWithPayable(t, 10000, 100) // 1,100 円
	p2 := e.purchaseWithPayable(t, 5000, 200)  // 1,100 円

	if _, err := e.svc.SavePayment(e.ctx, 0, purchase.PaymentInput{
		SupplierID: e.supplier, PaidOn: "2026-10-31", Amount: 2200,
		Allocations: []purchase.PaymentAllocationInput{
			{PayableID: p1, Amount: 1100}, {PayableID: p2, Amount: 1100},
		},
	}, e.actor()); err != nil {
		t.Fatalf("まとめ払いを記録できません: %v", err)
	}
	for _, id := range []int64{p1, p2} {
		pa, err := e.svc.GetPayable(e.ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if pa.Status != "paid" {
			t.Fatalf("買掛 %d の状態 = %s（支払済みのはず）", id, pa.Status)
		}
	}
}

// 充てた合計が、支払った額と手数料の合計に合わないと断る。
func TestAllocationMustMatchAmount(t *testing.T) {
	e := newEnv(t)
	payableID := e.purchaseWithPayable(t, 10000, 100)
	_, err := e.svc.SavePayment(e.ctx, 0, purchase.PaymentInput{
		SupplierID: e.supplier, PaidOn: "2026-10-31", Amount: 1100,
		Allocations: []purchase.PaymentAllocationInput{{PayableID: payableID, Amount: 900}},
	}, e.actor())
	var ve *biz.ValidationError
	if !asValidation(err, &ve) {
		t.Fatalf("合計の合わない支払が通ってしまいます: %v", err)
	}
	// 手数料を先方が負担したぶんは、充当に含める
	if _, err := e.svc.SavePayment(e.ctx, 0, purchase.PaymentInput{
		SupplierID: e.supplier, PaidOn: "2026-10-31", Amount: 880, Fee: 220,
		Allocations: []purchase.PaymentAllocationInput{{PayableID: payableID, Amount: 1100}},
	}, e.actor()); err != nil {
		t.Fatalf("手数料を差し引いた支払を記録できません: %v", err)
	}
	pa, err := e.svc.GetPayable(e.ctx, payableID)
	if err != nil {
		t.Fatal(err)
	}
	if pa.Status != "paid" {
		t.Fatalf("手数料差引で払い終わっていません: %s", pa.Status)
	}
}

// 支払を取り消すと、買掛の残りが戻る（記録は残る）。
func TestCancelPaymentRestoresBalance(t *testing.T) {
	e := newEnv(t)
	payableID := e.purchaseWithPayable(t, 10000, 100)
	payID, err := e.svc.SavePayment(e.ctx, 0, purchase.PaymentInput{
		SupplierID: e.supplier, PaidOn: "2026-10-31", Amount: 1100,
		Allocations: []purchase.PaymentAllocationInput{{PayableID: payableID, Amount: 1100}},
	}, e.actor())
	if err != nil {
		t.Fatal(err)
	}
	if err := e.svc.CancelPayment(e.ctx, payID, "振込に失敗した", e.actor()); err != nil {
		t.Fatalf("支払を取り消せません: %v", err)
	}
	pa, err := e.svc.GetPayable(e.ctx, payableID)
	if err != nil {
		t.Fatal(err)
	}
	if pa.Status != "open" || pa.Remaining != 1100 {
		t.Fatalf("状態 = %s / 残り %d（未払い / 1100 のはず）", pa.Status, pa.Remaining)
	}
	if len(pa.Payments) != 1 {
		t.Fatal("取り消した支払の記録が消えています（残すべき）")
	}
	// 取り消したあと、もう一度払える
	if _, err := e.svc.SavePayment(e.ctx, 0, purchase.PaymentInput{
		SupplierID: e.supplier, PaidOn: "2026-11-05", Amount: 1100,
		Allocations: []purchase.PaymentAllocationInput{{PayableID: payableID, Amount: 1100}},
	}, e.actor()); err != nil {
		t.Fatalf("取消のあとに払えません: %v", err)
	}
}

// 仕入返品はマイナスの買掛になり、まとめ払いで相殺できる。
func TestPurchaseReturn(t *testing.T) {
	e := newEnv(t)
	p1 := e.purchaseWithPayable(t, 10000, 100) // 1,100 円

	// 返品（2 個ぶん = 220 円）
	retID, err := e.svc.SavePurchase(e.ctx, 0, purchase.PurchaseInput{
		SupplierID: e.supplier, PurchasedOn: "2026-09-20", Kind: "return",
		Lines: []purchase.PurchaseLineInput{{
			ItemID: &e.item, ItemName: "ねじ", QuantityMilli: 2000, Unit: "個", UnitPrice: 100, TaxRate: 10,
		}},
	}, e.actor())
	if err != nil {
		t.Fatal(err)
	}
	if err := e.svc.ConfirmPurchase(e.ctx, retID, e.actor()); err != nil {
		t.Fatal(err)
	}
	ret, err := e.svc.GetPurchase(e.ctx, retID)
	if err != nil {
		t.Fatal(err)
	}
	if ret.Payable == nil || ret.Payable.Amount != -220 {
		t.Fatalf("返品の買掛 = %+v（-220 のはず）", ret.Payable)
	}
	// 相殺して 880 円を払う
	if _, err := e.svc.SavePayment(e.ctx, 0, purchase.PaymentInput{
		SupplierID: e.supplier, PaidOn: "2026-10-31", Amount: 880,
		Allocations: []purchase.PaymentAllocationInput{
			{PayableID: p1, Amount: 1100}, {PayableID: ret.Payable.ID, Amount: -220},
		},
	}, e.actor()); err != nil {
		t.Fatalf("相殺した支払を記録できません: %v", err)
	}
	pa, err := e.svc.GetPayable(e.ctx, p1)
	if err != nil {
		t.Fatal(err)
	}
	if pa.Status != "paid" {
		t.Fatalf("仕入の買掛が払い終わっていません: %s", pa.Status)
	}
	pr, err := e.svc.GetPayable(e.ctx, ret.Payable.ID)
	if err != nil {
		t.Fatal(err)
	}
	if pr.Status != "paid" || pr.Remaining != 0 {
		t.Fatalf("返品の買掛 = %s / 残り %d（相殺済みのはず）", pr.Status, pr.Remaining)
	}
}

// 支払を充てた仕入は取り消せない。
func TestCannotCancelPaidPurchase(t *testing.T) {
	e := newEnv(t)
	payableID := e.purchaseWithPayable(t, 10000, 100)
	var puID int64
	if err := e.db.Read().QueryRowContext(e.ctx,
		`SELECT purchase_id FROM payable WHERE id = ?`, payableID).Scan(&puID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.SavePayment(e.ctx, 0, purchase.PaymentInput{
		SupplierID: e.supplier, PaidOn: "2026-10-31", Amount: 1100,
		Allocations: []purchase.PaymentAllocationInput{{PayableID: payableID, Amount: 1100}},
	}, e.actor()); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.CancelPurchase(e.ctx, puID, "誤り", e.actor()); err == nil {
		t.Fatal("**支払済みの仕入が取り消せてしまいます**")
	}
}

// --- 経費精算との二重計上 -------------------------------------------------------

// 社員の立て替えから起こした仕入には、**買掛を作らない**。
func TestExpenseClaimPurchaseHasNoPayable(t *testing.T) {
	e := newEnv(t)
	claimID := e.expenseClaim(t, "approved")

	puID, err := e.svc.SavePurchase(e.ctx, 0, purchase.PurchaseInput{
		SupplierID: e.supplier, PurchasedOn: "2026-09-10", ExpenseClaimID: &claimID,
		Lines: []purchase.PurchaseLineInput{{
			ItemName: "文具", QuantityMilli: 1000, Unit: "式", UnitPrice: 3000, TaxRate: 10,
			ExpenseCategory: "消耗品費",
		}},
	}, e.actor())
	if err != nil {
		t.Fatalf("立て替えからの仕入を作れません: %v", err)
	}
	if err := e.svc.ConfirmPurchase(e.ctx, puID, e.actor()); err != nil {
		t.Fatal(err)
	}
	pu, err := e.svc.GetPurchase(e.ctx, puID)
	if err != nil {
		t.Fatal(err)
	}
	if pu.Payable != nil {
		t.Fatal("**立て替えなのに買掛が立っています**（社員へ返す道と二重になります）")
	}
}

// 同じ立て替えから 2 回、仕入を起こせない。
func TestExpenseClaimCannotBeCountedTwice(t *testing.T) {
	e := newEnv(t)
	claimID := e.expenseClaim(t, "approved")
	in := purchase.PurchaseInput{
		SupplierID: e.supplier, PurchasedOn: "2026-09-10", ExpenseClaimID: &claimID,
		Lines: []purchase.PurchaseLineInput{{
			ItemName: "文具", QuantityMilli: 1000, Unit: "式", UnitPrice: 3000, TaxRate: 10,
		}},
	}
	if _, err := e.svc.SavePurchase(e.ctx, 0, in, e.actor()); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.SavePurchase(e.ctx, 0, in, e.actor()); !biz.IsCode(err, purchase.CodeDoubleCount) {
		t.Fatalf("**同じ立て替えから 2 回、仕入を起こせてしまいます**: %v", err)
	}
}

// 承認の終わっていない経費精算からは仕入を起こせない。
func TestExpenseClaimMustBeApproved(t *testing.T) {
	e := newEnv(t)
	claimID := e.expenseClaim(t, "draft")
	_, err := e.svc.SavePurchase(e.ctx, 0, purchase.PurchaseInput{
		SupplierID: e.supplier, PurchasedOn: "2026-09-10", ExpenseClaimID: &claimID,
		Lines: []purchase.PurchaseLineInput{{
			ItemName: "文具", QuantityMilli: 1000, Unit: "式", UnitPrice: 3000, TaxRate: 10,
		}},
	}, e.actor())
	if !biz.IsCode(err, purchase.CodeInvalidState) {
		t.Fatalf("承認前の経費精算から仕入が起こせてしまいます: %v", err)
	}
}

// --- 在庫を動かさない購買 ------------------------------------------------------

// サービス・経費の購買は在庫を動かさない（品目を選ばない）。
func TestNonStockPurchase(t *testing.T) {
	e := newEnv(t)
	poID := e.order(t, purchase.OrderLineInput{
		ItemName: "保守費用（9 月）", QuantityMilli: 1000, Unit: "式", UnitPrice: 50000, TaxRate: 10,
		ExpenseCategory: "外注費",
	})
	grID := e.receiveAll(t, poID, 1000)
	if got := e.onHand(t, e.item); got != 0 {
		t.Fatalf("**品目の無い購買で在庫が動いています**: %d", got)
	}
	var moves int
	if err := e.db.Read().QueryRowContext(e.ctx, `SELECT COUNT(*) FROM stock_move`).Scan(&moves); err != nil {
		t.Fatal(err)
	}
	if moves != 0 {
		t.Fatalf("在庫の増減 = %d 行（0 行のはず）", moves)
	}
	in, err := e.svc.PrepareFromReceipt(e.ctx, grID)
	if err != nil {
		t.Fatal(err)
	}
	puID, err := e.svc.SavePurchase(e.ctx, 0, *in, e.actor())
	if err != nil {
		t.Fatal(err)
	}
	if err := e.svc.ConfirmPurchase(e.ctx, puID, e.actor()); err != nil {
		t.Fatal(err)
	}
	pu, err := e.svc.GetPurchase(e.ctx, puID)
	if err != nil {
		t.Fatal(err)
	}
	if pu.Payable == nil || pu.Payable.Amount != 55000 {
		t.Fatalf("買掛 = %+v（55000 のはず）", pu.Payable)
	}
}

// --- 仕入先 ------------------------------------------------------------------

// 販売先を兼ねる仕入先を結び付けても、情報は同期しない（別々に持つ）。
func TestSupplierLinkedToCustomerIsNotSynced(t *testing.T) {
	e := newEnv(t)
	var custID int64
	if err := e.db.Tx(e.ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(e.ctx, `
            INSERT INTO customer (code, name, closing_day, payment_day, created_at, updated_at)
            VALUES ('C-0001','兼業商事',20,10,'2026-09-01T00:00:00Z','2026-09-01T00:00:00Z')`)
		if err != nil {
			return err
		}
		custID, _ = res.LastInsertId()
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	id, err := e.svc.SaveSupplier(e.ctx, 0, purchase.SupplierInput{
		Name: "兼業商事", CustomerID: &custID, ClosingDay: 31, PaymentMonthOffset: 2, PaymentDay: 15,
		IsActive: true,
	}, e.actor())
	if err != nil {
		t.Fatal(err)
	}
	sp, err := e.svc.GetSupplier(e.ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if sp.CustomerName != "兼業商事" {
		t.Fatalf("販売先の名前が引けません: %q", sp.CustomerName)
	}
	// **買う側の締日・支払条件は、売る側とは別**
	if sp.ClosingDay != 31 || sp.PaymentMonthOffset != 2 || sp.PaymentDay != 15 {
		t.Fatalf("支払条件が変わっています: %d / %d / %d", sp.ClosingDay, sp.PaymentMonthOffset, sp.PaymentDay)
	}
	var custClosing int
	if err := e.db.Read().QueryRowContext(e.ctx,
		`SELECT closing_day FROM customer WHERE id = ?`, custID).Scan(&custClosing); err != nil {
		t.Fatal(err)
	}
	if custClosing != 20 {
		t.Fatalf("**販売先の締日が書き換わっています**: %d（20 のはず）", custClosing)
	}
}

// 発注や仕入のある仕入先は消せない。
func TestCannotDeleteSupplierInUse(t *testing.T) {
	e := newEnv(t)
	e.order(t, stockLine(e.item, 1000, 100))
	if err := e.svc.DeleteSupplier(e.ctx, e.supplier, e.actor()); !biz.IsCode(err, purchase.CodeInvalidState) {
		t.Fatalf("使っている仕入先が消せてしまいます: %v", err)
	}
}

// 登録番号の形を確かめる。
func TestSupplierRegNoFormat(t *testing.T) {
	e := newEnv(t)
	_, err := e.svc.SaveSupplier(e.ctx, 0, purchase.SupplierInput{
		Name: "仕入先B", RegNo: "1234567890123", ClosingDay: 31, PaymentMonthOffset: 1, PaymentDay: 31,
	}, e.actor())
	var ve *biz.ValidationError
	if !asValidation(err, &ve) {
		t.Fatalf("登録番号の形を確かめていません: %v", err)
	}
	if _, err := e.svc.SaveSupplier(e.ctx, 0, purchase.SupplierInput{
		Name: "仕入先B", RegNo: "T1234567890123", ClosingDay: 31, PaymentMonthOffset: 1, PaymentDay: 31,
	}, e.actor()); err != nil {
		t.Fatalf("正しい登録番号が通りません: %v", err)
	}
}

// --- 手伝い ------------------------------------------------------------------

func (e *env) lineID(t *testing.T, poID int64, lineNo int) int64 {
	t.Helper()
	var id int64
	if err := e.db.Read().QueryRowContext(e.ctx,
		`SELECT id FROM purchase_order_line WHERE purchase_order_id = ? AND line_no = ?`,
		poID, lineNo).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

// receiveAll は、発注の 1 行目を全量入荷・検収する。
func (e *env) receiveAll(t *testing.T, poID, qty int64) int64 {
	t.Helper()
	grID, err := e.svc.SaveReceipt(e.ctx, 0, purchase.ReceiptInput{
		PurchaseOrderID: poID, ReceivedOn: "2026-09-10",
		Lines: []purchase.ReceiptLineInput{{
			PurchaseOrderLineID: e.lineID(t, poID, 1), ReceivedMilli: qty, AcceptedMilli: qty,
		}},
	}, e.actor())
	if err != nil {
		t.Fatalf("入荷を作れません: %v", err)
	}
	if err := e.svc.ConfirmReceipt(e.ctx, grID, e.actor()); err != nil {
		t.Fatalf("検収できません: %v", err)
	}
	return grID
}

// purchaseWithPayable は、発注から支払予定（買掛）までを作って買掛の番号を返す。
func (e *env) purchaseWithPayable(t *testing.T, qty, price int64) int64 {
	t.Helper()
	poID := e.order(t, stockLine(e.item, qty, price))
	grID := e.receiveAll(t, poID, qty)
	in, err := e.svc.PrepareFromReceipt(e.ctx, grID)
	if err != nil {
		t.Fatal(err)
	}
	puID, err := e.svc.SavePurchase(e.ctx, 0, *in, e.actor())
	if err != nil {
		t.Fatal(err)
	}
	if err := e.svc.ConfirmPurchase(e.ctx, puID, e.actor()); err != nil {
		t.Fatal(err)
	}
	pu, err := e.svc.GetPurchase(e.ctx, puID)
	if err != nil {
		t.Fatal(err)
	}
	if pu.Payable == nil {
		t.Fatal("買掛が立っていません")
	}
	return pu.Payable.ID
}

func (e *env) expenseClaim(t *testing.T, status string) int64 {
	t.Helper()
	var id int64
	if err := e.db.Tx(e.ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(e.ctx, `
            INSERT INTO expense_claim (claim_no, employee_id, title, status, total, created_at, updated_at)
            VALUES ('EX-0001', ?, '文具の立て替え', ?, 3300, '2026-09-10T00:00:00Z', '2026-09-10T00:00:00Z')`,
			e.empID, status)
		if err != nil {
			return err
		}
		id, _ = res.LastInsertId()
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return id
}

func asValidation(err error, target **biz.ValidationError) bool {
	if err == nil {
		return false
	}
	ve, ok := err.(*biz.ValidationError)
	if ok {
		*target = ve
	}
	return ok
}
