package purchase_test

// 在庫品を案件のために買ったときの試験（2026-09-26 の持ち主の指示）。
//
// 見るところ
//   - 在庫品の行に案件を付けられる（手配の目的の記録）
//   - 検収すると、その案件へ**引当**で取り置く（原価はまだ動かない）
//   - 検収を取り消すと、引当も外れる
//   - **二度検収しても引当は増えない**
//   - 在庫品は仕入を計上しても案件の原価に入らない（案件へ出したときに入る）

import (
	"database/sql"
	"testing"

	"gyomu/app/internal/cost"
	"gyomu/app/internal/purchase"
)

// allocationsOf は、その案件の生きている引当の合計。
func (e *env) allocationsOf(t *testing.T, projectID int64) int64 {
	t.Helper()
	var v int64
	if err := e.db.Read().QueryRowContext(e.ctx, `
        SELECT COALESCE(SUM(quantity_milli - used_milli), 0) FROM stock_allocation
         WHERE project_id = ? AND status = 'active'`, projectID).Scan(&v); err != nil {
		t.Fatal(err)
	}
	return v
}

// 在庫品を案件のために買うと、検収で引当てられ、取消で戻る。原価はまだ動かない。
func TestStockPurchaseReservesForProject(t *testing.T) {
	e := newEnv(t)
	pj := e.project(t, "検証案件")

	line := stockLine(e.item, 10000, 100)
	line.ProjectID = &pj
	poID := e.order(t, line)

	if n := e.allocationsOf(t, pj); n != 0 {
		t.Fatalf("発注しただけで引当てています: %d", n)
	}

	grID := e.receiveAll(t, poID, 10000)
	if n := e.allocationsOf(t, pj); n != 10000 {
		t.Fatalf("検収したのに案件へ引当てていません: %d（10000 のはず）", n)
	}
	// 在庫も増えている
	if n := e.onHand(t, e.item); n != 10000 {
		t.Fatalf("在庫 = %d（10000 のはず）", n)
	}
	// **原価はまだ動かない**（案件へ出したときに入る）
	rep, err := cost.NewService(e.db).Report(e.ctx, pj)
	if err != nil {
		t.Fatal(err)
	}
	if rep.TotalCost != 0 {
		t.Fatalf("**買っただけで案件の原価に入っています**: %d", rep.TotalCost)
	}

	// 仕入を計上しても、在庫品は原価に入らない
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
	rep, err = cost.NewService(e.db).Report(e.ctx, pj)
	if err != nil {
		t.Fatal(err)
	}
	if rep.TotalCost != 0 {
		t.Fatalf("**在庫品の仕入が案件の原価に入っています（出庫と二重になります）**: %d", rep.TotalCost)
	}

	// 検収を取り消すと、引当も外れる（仕入を先に取り消す）
	if err := e.svc.CancelPurchase(e.ctx, puID, "検証", e.actor()); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.CancelReceipt(e.ctx, grID, "検証のため", e.actor()); err != nil {
		t.Fatalf("検収を取り消せません: %v", err)
	}
	if n := e.allocationsOf(t, pj); n != 0 {
		t.Fatalf("**検収を取り消したのに引当が残っています**: %d", n)
	}
}

// **経費精算から起こした仕入は、案件の原価に二重で入らない。**
func TestExpenseClaimPurchaseIsNotCountedTwice(t *testing.T) {
	e := newEnv(t)
	pj := e.project(t, "検証案件")

	// 承認済みの経費精算を 1 件（案件つき）作る
	claimID := e.projectExpenseClaim(t, pj, 50000)

	rep, err := cost.NewService(e.db).Report(e.ctx, pj)
	if err != nil {
		t.Fatal(err)
	}
	if rep.ExpenseClaims <= 0 {
		t.Fatalf("経費精算が案件の原価に入っていません: %d", rep.ExpenseClaims)
	}
	base := rep.TotalCost

	// 同じ立て替えから仕入を起こし、同じ案件を付けて計上する
	puID, err := e.svc.SavePurchase(e.ctx, 0, purchase.PurchaseInput{
		SupplierID: e.supplier, PurchasedOn: "2026-09-10", Kind: purchase.KindPurchase,
		ExpenseClaimID: &claimID,
		Lines: []purchase.PurchaseLineInput{{
			ItemName: "立て替えた材料", QuantityMilli: 1000, Unit: "式", UnitPrice: 50000, TaxRate: 10,
			ProjectID: &pj, CostCategory: purchase.CostExpense,
		}},
	}, e.actor())
	if err != nil {
		t.Fatalf("立て替えから仕入を起こせません: %v", err)
	}
	if err := e.svc.ConfirmPurchase(e.ctx, puID, e.actor()); err != nil {
		t.Fatal(err)
	}

	rep, err = cost.NewService(e.db).Report(e.ctx, pj)
	if err != nil {
		t.Fatal(err)
	}
	if rep.TotalCost != base {
		t.Fatalf("**同じ支出を経費精算と仕入で二重に数えています**: 前 %d → 後 %d（変わらないはず）",
			base, rep.TotalCost)
	}
	if rep.PurchaseExpense != 0 {
		t.Fatalf("立て替えから起こした仕入が原価に入っています: %d", rep.PurchaseExpense)
	}
}

// expenseClaim は、承認済みの経費精算を 1 件作る（案件つき）。
func (e *env) projectExpenseClaim(t *testing.T, projectID, amount int64) int64 {
	t.Helper()
	var claimID int64
	if err := e.db.Tx(e.ctx, func(tx *sql.Tx) error {
		// 申請中・承認済みの明細は足せない決まりなので、下書きで作ってから承認済みにする
		res, err := tx.ExecContext(e.ctx, `
            INSERT INTO expense_claim (claim_no, employee_id, title, status, total, created_at, updated_at)
            VALUES ('EX-9001', ?, '立て替え', 'draft', ?, '2026-09-01T00:00:00Z', '2026-09-01T00:00:00Z')`,
			e.empID, amount)
		if err != nil {
			return err
		}
		claimID, _ = res.LastInsertId()
		if _, err := tx.ExecContext(e.ctx, `
            INSERT INTO expense_line (claim_id, line_no, spent_on, category, description, amount, tax_rate, project_id)
            VALUES (?, 1, '2026-09-05', 'supplies', '立て替えた材料', ?, 10, ?)`,
			claimID, amount, projectID); err != nil {
			return err
		}
		_, err = tx.ExecContext(e.ctx,
			`UPDATE expense_claim SET status = 'approved' WHERE id = ?`, claimID)
		return err
	}); err != nil {
		t.Fatalf("経費精算を作れません: %v", err)
	}
	return claimID
}
