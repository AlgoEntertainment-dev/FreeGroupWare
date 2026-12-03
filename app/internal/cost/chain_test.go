package cost_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"gyomu/app/internal/approval"
	"gyomu/app/internal/biz"
	"gyomu/app/internal/cost"
	"gyomu/app/internal/expense"
	"gyomu/app/internal/inventory"
	"gyomu/app/internal/project"
	"gyomu/app/internal/store"
	"gyomu/app/internal/testfixture"
	"gyomu/app/internal/timeutil"
)

// Phase 4 の完了条件
//   受注 → 在庫引当 → 工程で材料使用 → 勤怠から労務費 → 経費から原価 → 粗利
// を、実際の DB とマイグレーションで一続きに確かめる。あわせて
//   在庫の増減がすべて記録に残ること・二重に実行されないこと（再送・二重の取消・DB の拒否）
// も確かめる。

type chain struct {
	t       *testing.T
	ctx     context.Context
	db      *store.DB
	eng     *approval.Engine
	proj    *project.Service
	inv     *inventory.Service
	cost    *cost.Service
	exp     *expense.Service
	admin   biz.Actor
	sato    biz.Actor
	boss    biz.Actor
	satoEmp int64
	bossEmp int64
	now     time.Time
}

func newChain(t *testing.T) *chain {
	t.Helper()
	db := testfixture.NewDB(t)
	testfixture.Company(t, db, "テスト製作所株式会社")
	dept := testfixture.Department(t, db, "M01", "製造部", 0)
	satoEmp := testfixture.Employee(t, db, "E001", "佐藤", "花子", dept)
	bossEmp := testfixture.Employee(t, db, "E002", "鈴木", "一郎", dept)
	adminID := testfixture.User(t, db, "admin", "管理者", 0, "admin")
	satoID := testfixture.User(t, db, "sato", "佐藤 花子", satoEmp, "employee")
	bossID := testfixture.User(t, db, "boss", "鈴木 一郎", bossEmp, "approver")
	eng := approval.NewEngine(db)
	c := &chain{
		t: t, ctx: context.Background(), db: db, eng: eng,
		proj: project.NewService(db), inv: inventory.NewService(db, eng), cost: cost.NewService(db), exp: expense.NewService(db, eng),
		admin:   biz.Actor{UserID: adminID, LoginID: "admin"},
		sato:    biz.Actor{UserID: satoID, LoginID: "sato"},
		boss:    biz.Actor{UserID: bossID, LoginID: "boss"},
		satoEmp: satoEmp, bossEmp: bossEmp,
	}
	now, err := time.ParseInLocation("2006-01-02 15:04", "2026-09-10 18:00", timeutil.JST)
	if err != nil {
		t.Fatal(err)
	}
	c.now = now.UTC()
	clock := func() time.Time { return c.now }
	c.cost.SetClock(clock)
	c.exp.SetClock(clock)
	return c
}

func (c *chain) ts() string { return timeutil.NowString() }

func (c *chain) exec(query string, args ...any) {
	c.t.Helper()
	if _, err := c.db.Write().ExecContext(c.ctx, query, args...); err != nil {
		c.t.Fatal(err)
	}
}

func (c *chain) insert(query string, args ...any) int64 {
	c.t.Helper()
	res, err := c.db.Write().ExecContext(c.ctx, query, args...)
	if err != nil {
		c.t.Fatal(err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		c.t.Fatal(err)
	}
	return id
}

func (c *chain) count(query string, args ...any) int {
	c.t.Helper()
	var n int
	if err := c.db.Read().QueryRowContext(c.ctx, query, args...).Scan(&n); err != nil {
		c.t.Fatal(err)
	}
	return n
}

func (c *chain) expectCode(err error, code, what string) {
	c.t.Helper()
	if !biz.IsCode(err, code) {
		c.t.Fatalf("%s: %s で止まるはずが、結果は %v", what, code, err)
	}
}

// expectDBRefusal は、アプリを通さず DB を直接書き換えても拒否されることを確かめる。
func (c *chain) expectDBRefusal(what, want, query string, args ...any) {
	c.t.Helper()
	_, err := c.db.Write().ExecContext(c.ctx, query, args...)
	if err == nil || !strings.Contains(err.Error(), want) {
		c.t.Fatalf("%s: DB が拒否しませんでした（%v）", what, err)
	}
}

func (c *chain) item(id int64) *inventory.Item {
	c.t.Helper()
	it, err := c.inv.Item(c.ctx, id)
	if err != nil {
		c.t.Fatal(err)
	}
	return it
}

func (c *chain) report(projectID int64) *cost.Report {
	c.t.Helper()
	r, err := c.cost.Report(c.ctx, projectID)
	if err != nil {
		c.t.Fatal(err)
	}
	return r
}

func (c *chain) route(target string) {
	testfixture.Route(c.t, c.db, target, "部長の承認", 100, "",
		testfixture.RouteStep{StepNo: 1, Name: "部長承認", ApproverKind: approval.ApproverUser, ApproverUserID: c.boss.UserID})
}

func (c *chain) approve(target string, id int64) {
	c.t.Helper()
	req, err := c.eng.Current(c.ctx, target, id)
	if err != nil || req == nil {
		c.t.Fatalf("承認の申請が見つかりません: %v", err)
	}
	if _, err := c.eng.Act(c.ctx, approval.ActInput{RequestID: req.ID, Action: approval.ActionApprove, ActorUserID: c.boss.UserID}); err != nil {
		c.t.Fatalf("承認に失敗しました: %v", err)
	}
}

func TestOrderToGrossProfitChain(t *testing.T) {
	c := newChain(t)

	// 1) 受注 → 案件（売上は税抜の金額を写す。1 つの受注から 2 つは作れない）
	custID := c.insert(`INSERT INTO customer (code, name, created_at, updated_at) VALUES ('C0001', '山田工業株式会社', ?, ?)`, c.ts(), c.ts())
	orderID := c.insert(`
        INSERT INTO sales_order (order_no, customer_id, subject, ordered_on, due_on, status, staff_employee_id,
            subtotal, tax_total, total, created_at, updated_at)
        VALUES ('O-2026-0001', ?, '倉庫の棚の製作', '2026-09-01', '2026-09-30', 'open', ?, 200000, 20000, 220000, ?, ?)`,
		custID, c.satoEmp, c.ts(), c.ts())
	lineID := c.insert(`
        INSERT INTO order_line (order_id, line_no, item_name, quantity_milli, unit, unit_price, tax_rate, amount)
        VALUES (?, 1, 'スチール棚', 2000, '台', 100000, 10, 200000)`, orderID)
	pid, err := c.proj.CreateFromOrder(c.ctx, orderID, c.admin)
	if err != nil {
		t.Fatal(err)
	}
	p, err := c.proj.Get(c.ctx, pid)
	if err != nil {
		t.Fatal(err)
	}
	if p.RevenueAmount != 200000 || p.CustomerName != "山田工業株式会社" || p.Status != "active" || p.DueOn != "2026-09-30" || p.OrderNo != "O-2026-0001" {
		t.Fatalf("受注から作った案件: %+v", p)
	}
	_, err = c.proj.CreateFromOrder(c.ctx, orderID, c.admin)
	c.expectCode(err, project.CodeAlreadyConverted, "同じ受注から 2 つ目の案件")

	taskID, err := c.proj.SaveTask(c.ctx, project.TaskInput{ProjectID: pid, Name: "切断・曲げ", PlannedStartOn: "2026-09-01", PlannedEndOn: "2026-09-05", Progress: 50}, c.admin)
	if err != nil {
		t.Fatal(err)
	}

	// 2) 在庫: 入庫 → 受注の明細へ引当（受注から作った案件にもひも付く）
	itemID, err := c.inv.SaveItem(c.ctx, inventory.ItemInput{Name: "鋼板 1.6mm", Unit: "枚", UnitCost: 1500}, c.admin)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.inv.Move(c.ctx, inventory.MoveInput{ItemID: itemID, MovedOn: "2026-09-02", Kind: "receive", QuantityMilli: 10000}, c.sato); err != nil {
		t.Fatal(err)
	}
	allocID, err := c.inv.Allocate(c.ctx, inventory.AllocationInput{ItemID: itemID, OrderLineID: &lineID, QuantityMilli: 6000}, c.sato)
	if err != nil {
		t.Fatal(err)
	}
	allocs, err := c.inv.Allocations(c.ctx, inventory.AllocationFilter{ProjectID: pid})
	if err != nil || len(allocs) != 1 || allocs[0].ID != allocID || allocs[0].OrderNo != "O-2026-0001" {
		t.Fatalf("引当が受注と案件にひも付いていません: %+v %v", allocs, err)
	}
	// 引当の分には手を付けない（手元 10・引当 6 → 出せるのは 4）
	_, err = c.inv.Move(c.ctx, inventory.MoveInput{ItemID: itemID, MovedOn: "2026-09-02", Kind: "issue", QuantityMilli: 5000}, c.sato)
	c.expectCode(err, inventory.CodeInsufficientAvailable, "引当の分まで使う出庫")
	_, err = c.inv.Allocate(c.ctx, inventory.AllocationInput{ItemID: itemID, ProjectID: &pid, QuantityMilli: 5000}, c.sato)
	c.expectCode(err, inventory.CodeOverAllocation, "手元を超える引当")

	// 3) 工程で材料を使う（引当から。同じ送信を再送しても 1 回だけ）
	use := inventory.MoveInput{ItemID: itemID, MovedOn: "2026-09-03", Kind: "use", QuantityMilli: 4000, AllocationID: &allocID, RequestKey: "use-0001-abcdef"}
	useID, err := c.inv.Move(c.ctx, use, c.sato)
	if err != nil {
		t.Fatal(err)
	}
	again, err := c.inv.Move(c.ctx, use, c.sato)
	if err != nil || again != useID {
		t.Fatalf("再送で別の記録ができました（%d → %d, %v）", useID, again, err)
	}
	if n := c.count(`SELECT COUNT(*) FROM stock_move WHERE kind = 'use'`); n != 1 {
		t.Fatalf("使用の記録が %d 件あります（1 件のはず）", n)
	}
	if it := c.item(itemID); it.OnHandMilli != 6000 || it.AllocatedMilli != 2000 || it.AvailableMilli != 4000 {
		t.Fatalf("使用後の在庫: %+v", it)
	}
	// 取り消すと逆の記録が足され、引当も戻る。二度は取り消せない
	if _, err := c.inv.CancelMove(c.ctx, useID, "数え間違い", c.sato); err != nil {
		t.Fatal(err)
	}
	_, err = c.inv.CancelMove(c.ctx, useID, "もう一度", c.sato)
	c.expectCode(err, inventory.CodeAlreadyCancelled, "同じ使用の二重の取消")
	if it := c.item(itemID); it.OnHandMilli != 10000 || it.AllocatedMilli != 6000 {
		t.Fatalf("取消後の在庫: %+v", it)
	}
	useID, err = c.inv.Move(c.ctx, inventory.MoveInput{ItemID: itemID, MovedOn: "2026-09-03", Kind: "use", QuantityMilli: 4000, AllocationID: &allocID}, c.sato)
	if err != nil {
		t.Fatal(err)
	}
	// 増減はすべて記録に残る（入庫・使用・取消・使用）
	moves, total, err := c.inv.Moves(c.ctx, inventory.MoveFilter{ItemID: itemID})
	if err != nil || total != 4 || len(moves) != 4 {
		t.Fatalf("増減の記録: %d 件（4 件のはず）%v", total, err)
	}
	// DB でも守る: 変更・削除はできない。手元を超えて減らせない。手元を超えて引当てられない
	c.expectDBRefusal("在庫の記録の変更", "append-only", `UPDATE stock_move SET quantity_milli = -1 WHERE id = ?`, useID)
	c.expectDBRefusal("在庫の記録の削除", "append-only", `DELETE FROM stock_move WHERE id = ?`, useID)
	c.expectDBRefusal("手元を超える出庫", "insufficient_stock",
		`INSERT INTO stock_move (item_id, moved_on, kind, quantity_milli, created_at) VALUES (?, '2026-09-03', 'issue', -7000, ?)`, itemID, c.ts())
	c.expectDBRefusal("手元を超える引当", "over_allocation_stock",
		`INSERT INTO stock_allocation (item_id, project_id, quantity_milli, created_at, updated_at) VALUES (?, ?, 5000, ?, ?)`, itemID, pid, c.ts(), c.ts())

	// 棚卸の調整は承認を通す。反映するのは「数えた数 − 申請時の帳簿」の差だけ（承認待ちの間の入庫は生かす）
	c.route(inventory.TargetAdjust)
	adjID, applied, err := c.inv.RequestAdjustment(c.ctx, inventory.AdjustmentInput{ItemID: itemID, CountedMilli: 5000, CountedOn: "2026-09-05", Reason: "破損 1 枚"}, c.sato)
	if err != nil || applied {
		t.Fatalf("棚卸の調整の申請: applied=%v %v", applied, err)
	}
	if it := c.item(itemID); it.OnHandMilli != 6000 {
		t.Fatalf("承認の前に在庫が変わりました: %+v", it)
	}
	if _, err := c.inv.Move(c.ctx, inventory.MoveInput{ItemID: itemID, MovedOn: "2026-09-06", Kind: "receive", QuantityMilli: 2000}, c.sato); err != nil {
		t.Fatal(err)
	}
	c.approve(inventory.TargetAdjust, adjID)
	if it := c.item(itemID); it.OnHandMilli != 7000 {
		t.Fatalf("棚卸の調整の後の手元: %d（6 − 1 + 2 = 7 のはず）", it.OnHandMilli)
	}

	// 4) 勤怠から労務費: 退勤済みの日は、勤怠の労働時間を超えて記録できない
	c.exec(`INSERT INTO attendance_day (employee_id, work_date, period, clock_in, clock_out, work_minutes, created_at, updated_at)
        VALUES (?, '2026-09-04', '2026-09', '2026-09-04T00:00:00Z', '2026-09-04T09:00:00Z', 480, ?, ?)`, c.satoEmp, c.ts(), c.ts())
	st, err := c.cost.Settings(c.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.cost.UpdateSettings(c.ctx, cost.Settings{StandardLaborRate: 2400, ExpenseTaxMode: "exclude", Version: st.Version}, c.admin); err != nil {
		t.Fatal(err)
	}
	if _, err := c.cost.SaveRate(c.ctx, cost.RateInput{EmployeeID: c.satoEmp, EffectiveFrom: "2026-09-01", RatePerHour: 3000}, c.admin); err != nil {
		t.Fatal(err)
	}
	logKey := cost.WorkLogInput{EmployeeID: c.satoEmp, WorkDate: "2026-09-04", ProjectID: pid, TaskID: &taskID, Minutes: 300, RequestKey: "log-0001-abcdef"}
	if _, err := c.cost.AddWorkLog(c.ctx, logKey, c.sato); err != nil {
		t.Fatal(err)
	}
	if _, err := c.cost.AddWorkLog(c.ctx, logKey, c.sato); err != nil {
		t.Fatal(err)
	}
	_, err = c.cost.AddWorkLog(c.ctx, cost.WorkLogInput{EmployeeID: c.satoEmp, WorkDate: "2026-09-04", ProjectID: pid, Minutes: 200}, c.sato)
	c.expectCode(err, cost.CodeOverAttendance, "勤怠の労働時間を超える作業の記録")
	day, err := c.cost.Day(c.ctx, c.satoEmp, "2026-09-04")
	if err != nil || day.AttendanceState != "closed" || day.RemainingMinutes == nil || *day.RemainingMinutes != 180 || len(day.Logs) != 1 {
		t.Fatalf("その日の勤怠と作業: %+v %v", day, err)
	}
	// 勤怠の記録が無い日は確かめない（社員ごとの単価が無い人は標準の単価）
	if _, err := c.cost.AddWorkLog(c.ctx, cost.WorkLogInput{EmployeeID: c.bossEmp, WorkDate: "2026-09-05", ProjectID: pid, Minutes: 60}, c.boss); err != nil {
		t.Fatal(err)
	}
	if _, err := c.cost.AddEntry(c.ctx, cost.EntryInput{ProjectID: pid, SpentOn: "2026-09-07", Category: "outsource", Description: "塗装の外注", Amount: 30000}, c.admin); err != nil {
		t.Fatal(err)
	}

	// 5) 経費から原価: 承認されたものだけ入る（消費税は除く設定）
	c.route(expense.TargetExpense)
	claimID, err := c.exp.Save(c.ctx, expense.ClaimInput{EmployeeID: c.satoEmp, Title: "9 月の材料の買い出し", Lines: []expense.LineInput{
		{SpentOn: "2026-09-06", Category: "supplies", Description: "ホームセンターで塗料", Amount: 11000, TaxRate: 10, ProjectID: &pid},
		{SpentOn: "2026-09-06", Category: "transport", Description: "駐車場", Amount: 500, TaxRate: 10},
	}}, c.sato)
	if err != nil {
		t.Fatal(err)
	}
	approved, err := c.exp.Submit(c.ctx, claimID, c.sato)
	if err != nil || approved {
		t.Fatalf("経費の申請: approved=%v %v", approved, err)
	}
	_, err = c.exp.Save(c.ctx, expense.ClaimInput{ID: claimID, EmployeeID: c.satoEmp, Title: "書き換え",
		Lines: []expense.LineInput{{SpentOn: "2026-09-06", Category: "other", Description: "x", Amount: 1, TaxRate: 10}}, Version: 2}, c.sato)
	c.expectCode(err, expense.CodeLocked, "申請中の経費の変更")
	c.expectDBRefusal("申請中の経費の明細の変更", "expense_locked", `UPDATE expense_line SET amount = 1 WHERE claim_id = ?`, claimID)
	if r := c.report(pid); r.ExpenseClaims != 0 {
		t.Fatalf("承認前の経費が原価に入っています: %d", r.ExpenseClaims)
	}
	c.approve(expense.TargetExpense, claimID)

	// 6) 粗利 = 売上 − （材料 + 労務 + 経費 + 外注）
	r := c.report(pid)
	if r.MaterialStock != 6000 || r.Labor != 17400 || r.LaborMinutes != 360 || r.ExpenseClaims != 10000 || r.Outsource != 30000 {
		t.Fatalf("原価の内訳: 材料 %d / 労務 %d（%d 分）/ 経費 %d / 外注 %d", r.MaterialStock, r.Labor, r.LaborMinutes, r.ExpenseClaims, r.Outsource)
	}
	if r.TotalCost != 63400 || r.GrossProfit != 136600 || r.MarginPermille == nil || *r.MarginPermille != 683 {
		t.Fatalf("粗利: 原価 %d / 粗利 %d / 率 %v", r.TotalCost, r.GrossProfit, r.MarginPermille)
	}
	if len(r.LaborLines) != 2 || r.LaborLines[0].Amount+r.LaborLines[1].Amount != 17400 {
		t.Fatalf("社員ごとの労務費: %+v", r.LaborLines)
	}
	rows, err := c.cost.Summary(c.ctx, cost.SummaryFilter{})
	if err != nil || len(rows) != 1 || rows[0].GrossProfit != 136600 {
		t.Fatalf("案件別の粗利: %+v %v", rows, err)
	}

	// 精算しても原価はそのまま。二重には精算できない
	if n, err := c.exp.Settle(c.ctx, []int64{claimID}, "2026-09-10", c.admin); err != nil || n != 1 {
		t.Fatalf("精算: %d %v", n, err)
	}
	_, err = c.exp.Settle(c.ctx, []int64{claimID}, "2026-09-10", c.admin)
	c.expectCode(err, expense.CodeInvalidState, "二重の精算")
	if r := c.report(pid); r.ExpenseClaims != 10000 {
		t.Fatalf("精算後の経費: %d", r.ExpenseClaims)
	}

	// 7) 締めた月の作業の記録は、追加も取消もできない
	c.exec(`INSERT INTO attendance_month (employee_id, period, period_from, period_to, status, closed_at)
        VALUES (?, '2026-09', '2026-09-01', '2026-09-30', 'closed', ?)`, c.satoEmp, c.ts())
	_, err = c.cost.AddWorkLog(c.ctx, cost.WorkLogInput{EmployeeID: c.satoEmp, WorkDate: "2026-09-04", ProjectID: pid, Minutes: 30}, c.sato)
	c.expectCode(err, cost.CodeMonthClosed, "締めた月の作業の記録")
	err = c.cost.DeleteWorkLog(c.ctx, day.Logs[0].ID, c.satoEmp, c.sato)
	c.expectCode(err, cost.CodeMonthClosed, "締めた月の作業の記録の取消")

	// 記録のある案件は削除できない（中止にする）
	err = c.proj.Delete(c.ctx, pid, c.admin)
	c.expectCode(err, project.CodeHasRecords, "記録のある案件の削除")
}

func TestLaborRateHistoryAndTaxMode(t *testing.T) {
	c := newChain(t)
	pid, err := c.proj.Create(c.ctx, project.Input{Name: "社内の改修", RevenueAmount: 100000}, c.admin)
	if err != nil {
		t.Fatal(err)
	}
	// 単価は適用を始めた日から。9/5 より前の作業は古い単価
	for _, r := range []cost.RateInput{
		{EmployeeID: c.satoEmp, EffectiveFrom: "2026-08-01", RatePerHour: 2000},
		{EmployeeID: c.satoEmp, EffectiveFrom: "2026-09-05", RatePerHour: 2600},
	} {
		if _, err := c.cost.SaveRate(c.ctx, r, c.admin); err != nil {
			t.Fatal(err)
		}
	}
	for _, d := range []string{"2026-09-04", "2026-09-05"} {
		if _, err := c.cost.AddWorkLog(c.ctx, cost.WorkLogInput{EmployeeID: c.satoEmp, WorkDate: d, ProjectID: pid, Minutes: 90}, c.sato); err != nil {
			t.Fatal(err)
		}
	}
	if r := c.report(pid); r.Labor != 3000+3900 {
		t.Fatalf("労務費: %d（1.5h × 2000 + 1.5h × 2600 = 6900 のはず）", r.Labor)
	}
	// 未来の日の作業は記録できない
	_, err = c.cost.AddWorkLog(c.ctx, cost.WorkLogInput{EmployeeID: c.satoEmp, WorkDate: "2026-09-11", ProjectID: pid, Minutes: 30}, c.sato)
	if err == nil {
		t.Fatal("まだ来ていない日の作業を記録できました")
	}

	// 経費の消費税: 除く設定（課税事業者）と含める設定（免税事業者など）
	c.exec(`UPDATE approval_target_type SET enabled = 0 WHERE code = ?`, expense.TargetExpense)
	claimID, err := c.exp.Save(c.ctx, expense.ClaimInput{EmployeeID: c.satoEmp, Title: "消耗品", Lines: []expense.LineInput{
		{SpentOn: "2026-09-06", Category: "supplies", Description: "軍手", Amount: 1080, TaxRate: 8, ProjectID: &pid},
	}}, c.sato)
	if err != nil {
		t.Fatal(err)
	}
	if approved, err := c.exp.Submit(c.ctx, claimID, c.sato); err != nil || !approved {
		t.Fatalf("承認を使わない設定の申請: approved=%v %v", approved, err)
	}
	if r := c.report(pid); r.ExpenseClaims != 1000 {
		t.Fatalf("税を除いた経費: %d（1000 のはず）", r.ExpenseClaims)
	}
	st, _ := c.cost.Settings(c.ctx)
	if err := c.cost.UpdateSettings(c.ctx, cost.Settings{StandardLaborRate: 0, ExpenseTaxMode: "include", Version: st.Version}, c.admin); err != nil {
		t.Fatal(err)
	}
	if r := c.report(pid); r.ExpenseClaims != 1080 {
		t.Fatalf("税を含めた経費: %d（1080 のはず）", r.ExpenseClaims)
	}
	// 古い版での設定の変更は競合として止める
	if err := c.cost.UpdateSettings(c.ctx, cost.Settings{StandardLaborRate: 1, ExpenseTaxMode: "include", Version: st.Version}, c.admin); err != store.ErrConflict {
		t.Fatalf("古い版の設定の変更: %v", err)
	}
}
