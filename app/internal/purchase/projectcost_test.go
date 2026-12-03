package purchase_test

// 購買と案件の原価の試験（2026-09-25 の持ち主の指示 §4-①）。
//
// 見るところ
//   - **在庫品の行には案件を付けられない**（買ったときと出したときで二重計上になるため）
//   - 案件を付けた行には、原価の区分が要る
//   - 案件と区分は、発注 → 入荷 → 仕入 と引き継がれる

import (
	"testing"

	"gyomu/app/internal/biz"
	"gyomu/app/internal/purchase"
)

// project は案件を 1 件作る。
func (e *env) project(t *testing.T, name string) int64 {
	t.Helper()
	res, err := e.db.Write().ExecContext(e.ctx, `
        INSERT INTO project (project_no, name, status, created_at, updated_at)
        VALUES (?, ?, 'planning', '2026-09-01T00:00:00Z', '2026-09-01T00:00:00Z')`,
		"PJ-"+name, name)
	if err != nil {
		t.Fatalf("案件を作れません: %v", err)
	}
	id, _ := res.LastInsertId()
	return id
}

// **在庫の品目を選んだ行にも案件は付けられる。**
//
// 「どの案件のために買うか」と「いつ案件の原価に入れるか」は別のこと。
// 原価の区分は持たない（案件へ出したときに材料費で入るため）。
func TestStockLineKeepsProjectWithoutCostCategory(t *testing.T) {
	e := newEnv(t)
	pj := e.project(t, "検証案件")

	line := stockLine(e.item, 10000, 100)
	line.ProjectID = &pj
	line.CostCategory = purchase.CostMaterial // 在庫品では持たない（黙って落とす）

	id, err := e.svc.SaveOrder(e.ctx, 0, purchase.OrderInput{
		SupplierID: e.supplier, OrderedOn: "2026-09-01",
		Lines: []purchase.OrderLineInput{line},
	}, e.actor())
	if err != nil {
		t.Fatalf("**在庫品の行に案件を付けられません**（手配の目的が記録できません）: %v", err)
	}
	po, err := e.svc.GetOrder(e.ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if po.Lines[0].ProjectID == nil || *po.Lines[0].ProjectID != pj {
		t.Fatal("在庫品の行に案件が残っていません")
	}
	if po.Lines[0].CostCategory != "" {
		t.Fatalf("在庫品の行に原価の区分が残っています: %q（案件へ出したときに入るので持たない）",
			po.Lines[0].CostCategory)
	}
}

// 案件を付けた行には、原価の区分が要る。
func TestProjectLineNeedsCostCategory(t *testing.T) {
	e := newEnv(t)
	pj := e.project(t, "検証案件")

	_, err := e.svc.SaveOrder(e.ctx, 0, purchase.OrderInput{
		SupplierID: e.supplier, OrderedOn: "2026-09-01",
		Lines: []purchase.OrderLineInput{{
			ItemName: "外注の加工", QuantityMilli: 1000, Unit: "式", UnitPrice: 50000, TaxRate: 10,
			ProjectID: &pj, // 区分を入れない
		}},
	}, e.actor())
	var ve *biz.ValidationError
	if !asValidation(err, &ve) {
		t.Fatalf("区分の無い案件の行が通ってしまいます: %v", err)
	}
}

// 案件と区分が、発注 → 入荷 → 仕入 と引き継がれる。
func TestProjectCarriesToPurchase(t *testing.T) {
	e := newEnv(t)
	pj := e.project(t, "検証案件")

	poID := e.order(t, purchase.OrderLineInput{
		ItemName: "外注の加工", QuantityMilli: 1000, Unit: "式", UnitPrice: 50000, TaxRate: 10,
		ProjectID: &pj, CostCategory: purchase.CostOutsource,
	})
	po, err := e.svc.GetOrder(e.ctx, poID)
	if err != nil {
		t.Fatal(err)
	}
	if po.Lines[0].ProjectID == nil || *po.Lines[0].ProjectID != pj {
		t.Fatalf("発注に案件が入っていません: %+v", po.Lines[0].ProjectID)
	}
	if po.Lines[0].CostCategory != purchase.CostOutsource {
		t.Fatalf("発注の原価の区分 = %q（外注費のはず）", po.Lines[0].CostCategory)
	}

	grID := e.receiveAll(t, poID, 1000)
	in, err := e.svc.PrepareFromReceipt(e.ctx, grID)
	if err != nil {
		t.Fatal(err)
	}
	if in.Lines[0].ProjectID == nil || *in.Lines[0].ProjectID != pj {
		t.Fatal("入荷から起こした仕入に、案件が引き継がれていません")
	}
	if in.Lines[0].CostCategory != purchase.CostOutsource {
		t.Fatalf("仕入の原価の区分 = %q（外注費のはず）", in.Lines[0].CostCategory)
	}

	puID, err := e.svc.SavePurchase(e.ctx, 0, *in, e.actor())
	if err != nil {
		t.Fatal(err)
	}
	pu, err := e.svc.GetPurchase(e.ctx, puID)
	if err != nil {
		t.Fatal(err)
	}
	if pu.Lines[0].ProjectID == nil || *pu.Lines[0].ProjectID != pj {
		t.Fatal("保存した仕入に案件が入っていません")
	}
	if pu.Lines[0].ProjectName != "検証案件" {
		t.Fatalf("案件の名前 = %q", pu.Lines[0].ProjectName)
	}
}
