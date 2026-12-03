package purchase_test

// 購買から案件の原価へ入る金額の試験（2026-09-25 の持ち主の指示 §4-①）。
//
// 見るところ
//   - **原価に入るのは仕入を計上したときだけ**（発注しただけでは入らない）
//   - 発注のぶんは「予定」として別に出る（原価の合計には足さない）
//   - 仕入返品は、そのままマイナスに効く
//   - 仕入の計上を取り消すと、原価からその場で消える
//   - 支払を記録しても、原価は増えない（**三重計上しない**）

import (
	"testing"

	"gyomu/app/internal/cost"
	"gyomu/app/internal/purchase"
)

// report は、その案件のいまの原価を読む。
func (e *env) report(t *testing.T, projectID int64) *cost.Report {
	t.Helper()
	r, err := cost.NewService(e.db).Report(e.ctx, projectID)
	if err != nil {
		t.Fatalf("案件の原価を読めません: %v", err)
	}
	return r
}

// 発注しただけでは原価に入らず、仕入を計上して初めて入る。取り消せば消える。
func TestPurchaseCostEntersOnlyAtConfirm(t *testing.T) {
	e := newEnv(t)
	pj := e.project(t, "検証案件")

	// 発注（外注費 50,000 円）
	poID := e.order(t, purchase.OrderLineInput{
		ItemName: "外注の加工", QuantityMilli: 1000, Unit: "式", UnitPrice: 50000, TaxRate: 10,
		ProjectID: &pj, CostCategory: purchase.CostOutsource,
	})

	r := e.report(t, pj)
	if r.PurchaseOutsource != 0 {
		t.Fatalf("**発注しただけで原価に入っています**: 外注費 = %d", r.PurchaseOutsource)
	}
	if r.OrderCommitted != 50000 {
		t.Fatalf("発注済み（予定）= %d（50000 のはず）", r.OrderCommitted)
	}
	if r.TotalCost != 0 {
		t.Fatalf("**発注の予定が原価の合計に入っています**: 合計 = %d", r.TotalCost)
	}

	// 検収 → 仕入を起こして計上
	grID := e.receiveAll(t, poID, 1000)
	in, err := e.svc.PrepareFromReceipt(e.ctx, grID)
	if err != nil {
		t.Fatal(err)
	}
	puID, err := e.svc.SavePurchase(e.ctx, 0, *in, e.actor())
	if err != nil {
		t.Fatal(err)
	}
	if r := e.report(t, pj); r.PurchaseOutsource != 0 {
		t.Fatalf("**下書きの仕入が原価に入っています**: 外注費 = %d", r.PurchaseOutsource)
	}
	if err := e.svc.ConfirmPurchase(e.ctx, puID, e.actor()); err != nil {
		t.Fatalf("仕入を計上できません: %v", err)
	}

	r = e.report(t, pj)
	if r.PurchaseOutsource != 50000 {
		t.Fatalf("計上した仕入が原価に入っていません: 外注費 = %d", r.PurchaseOutsource)
	}
	if r.TotalCost != 50000 {
		t.Fatalf("原価の合計 = %d（50000 のはず）", r.TotalCost)
	}
	if r.OrderCommitted != 0 {
		t.Fatalf("**検収が済んだ発注が、まだ予定に残っています**: %d", r.OrderCommitted)
	}
	if len(r.PurchaseLines) != 1 || r.PurchaseLines[0].Amount != 50000 {
		t.Fatalf("原価の明細が合いません: %+v", r.PurchaseLines)
	}
	var outsource int64
	for _, b := range r.Buckets {
		if b.Key == "outsource" {
			outsource = b.Actual
		}
	}
	if outsource != 50000 {
		t.Fatalf("外注費の内訳 = %d（50000 のはず）", outsource)
	}

	// 取り消すと、原価からその場で消える
	if err := e.svc.CancelPurchase(e.ctx, puID, "誤りのため", e.actor()); err != nil {
		t.Fatalf("計上を取り消せません: %v", err)
	}
	r = e.report(t, pj)
	if r.PurchaseOutsource != 0 || r.TotalCost != 0 {
		t.Fatalf("**取り消した仕入が原価に残っています**: 外注費 = %d / 合計 = %d",
			r.PurchaseOutsource, r.TotalCost)
	}
}

// 仕入返品は、そのままマイナスに効く。支払を記録しても原価は増えない。
func TestPurchaseReturnSubtractsAndPaymentDoesNotAdd(t *testing.T) {
	e := newEnv(t)
	pj := e.project(t, "検証案件")

	line := purchase.PurchaseLineInput{
		ItemName: "材料の手配", QuantityMilli: 1000, Unit: "式", UnitPrice: 30000, TaxRate: 10,
		ProjectID: &pj, CostCategory: purchase.CostMaterial,
	}
	puID, err := e.svc.SavePurchase(e.ctx, 0, purchase.PurchaseInput{
		SupplierID: e.supplier, PurchasedOn: "2026-09-10", Kind: purchase.KindPurchase,
		Lines: []purchase.PurchaseLineInput{line},
	}, e.actor())
	if err != nil {
		t.Fatal(err)
	}
	if err := e.svc.ConfirmPurchase(e.ctx, puID, e.actor()); err != nil {
		t.Fatal(err)
	}
	if r := e.report(t, pj); r.PurchaseMaterial != 30000 {
		t.Fatalf("材料費 = %d（30000 のはず）", r.PurchaseMaterial)
	}

	// 支払を記録しても、原価は増えない（仕入ですでに入っているため）
	var payable int64
	if err := e.db.Read().QueryRowContext(e.ctx,
		`SELECT id FROM payable WHERE purchase_id = ?`, puID).Scan(&payable); err != nil {
		t.Fatalf("買掛が立っていません: %v", err)
	}
	if _, err := e.svc.SavePayment(e.ctx, 0, purchase.PaymentInput{
		SupplierID: e.supplier, PaidOn: "2026-09-30", Method: "bank", Amount: 33000,
		Allocations: []purchase.PaymentAllocationInput{{PayableID: payable, Amount: 33000}},
	}, e.actor()); err != nil {
		t.Fatalf("支払を記録できません: %v", err)
	}
	if r := e.report(t, pj); r.PurchaseMaterial != 30000 || r.TotalCost != 30000 {
		t.Fatalf("**支払で原価が増えています（三重計上）**: 材料費 = %d / 合計 = %d",
			r.PurchaseMaterial, r.TotalCost)
	}

	// 返品（10,000 円ぶん）はマイナスに効く
	retLine := line
	retLine.UnitPrice = 10000
	retID, err := e.svc.SavePurchase(e.ctx, 0, purchase.PurchaseInput{
		SupplierID: e.supplier, PurchasedOn: "2026-09-20", Kind: purchase.KindReturn,
		Lines: []purchase.PurchaseLineInput{retLine},
	}, e.actor())
	if err != nil {
		t.Fatal(err)
	}
	if err := e.svc.ConfirmPurchase(e.ctx, retID, e.actor()); err != nil {
		t.Fatal(err)
	}
	r := e.report(t, pj)
	if r.PurchaseMaterial != 20000 {
		t.Fatalf("返品のあとの材料費 = %d（20000 のはず）", r.PurchaseMaterial)
	}
	if r.TotalCost != 20000 {
		t.Fatalf("返品のあとの原価の合計 = %d（20000 のはず）", r.TotalCost)
	}
}
