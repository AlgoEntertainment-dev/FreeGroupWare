package seed_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"gyomu/app/internal/approval"
	"gyomu/app/internal/biz"
	"gyomu/app/internal/inventory"
	"gyomu/app/internal/modules"
	"gyomu/app/internal/project"
	"gyomu/app/internal/rbac"
	"gyomu/app/internal/sales"
	"gyomu/app/internal/salesscope"
	"gyomu/app/internal/seed"
	"gyomu/app/internal/store"
	"gyomu/app/internal/testfixture"
	"gyomu/app/internal/timeutil"
)

// お試し用データ（販売・工程・在庫の練習用の取引）を、実際の DB とマイグレーションで確かめる。

var ctx = context.Background()

type env struct {
	t     *testing.T
	db    *store.DB
	admin int64
	sales *sales.Service
	sa    sales.Actor
	ba    biz.Actor
}

func newEnv(t *testing.T) *env {
	t.Helper()
	db := testfixture.NewDB(t)
	testfixture.Company(t, db, "テスト工務店株式会社")
	admin := testfixture.User(t, db, "admin", "管理者", 0, "admin")
	return &env{
		t: t, db: db, admin: admin, sales: sales.NewService(db, approval.NewEngine(db)),
		sa: sales.Actor{UserID: admin, LoginID: "admin", Guard: sales.FullGuard()},
		ba: biz.Actor{UserID: admin, LoginID: "admin"},
	}
}

func (e *env) must(err error, what string) {
	e.t.Helper()
	if err != nil {
		e.t.Fatalf("%s: %v", what, err)
	}
}

func (e *env) count(query string, args ...any) int {
	e.t.Helper()
	var n int
	if err := e.db.Read().QueryRowContext(ctx, query, args...).Scan(&n); err != nil {
		e.t.Fatalf("%s: %v", query, err)
	}
	return n
}

func (e *env) userID(login string) int64 {
	e.t.Helper()
	var id int64
	if err := e.db.Read().QueryRowContext(ctx,
		`SELECT id FROM app_user WHERE login_id = ? AND deleted_at IS NULL`, login).Scan(&id); err != nil {
		e.t.Fatalf("利用者 %s が見つかりません: %v", login, err)
	}
	return id
}

func (e *env) install() *seed.Result {
	e.t.Helper()
	res, err := seed.Install(ctx, e.db, e.admin)
	if err != nil {
		e.t.Fatalf("お試し用のデータを入れられません: %v", err)
	}
	return res
}

func (e *env) remove() *seed.RemoveResult {
	e.t.Helper()
	res, err := seed.RemoveAs(ctx, e.db, seed.Actor{UserID: e.admin, LoginID: "admin"})
	if err != nil {
		e.t.Fatalf("お試し用のデータを消せません: %v", err)
	}
	return res
}

func today() string { return timeutil.Today(timeutil.JST) }

func shift(date string, days int) string {
	t, _ := time.ParseInLocation(timeutil.DateLayout, date, timeutil.JST)
	return t.AddDate(0, 0, days).Format(timeutil.DateLayout)
}

func line(item string, qty, price int64, rate int) sales.DocLine {
	return sales.DocLine{ItemName: item, QuantityMilli: qty * 1000, Unit: "式", UnitPrice: price, TaxRate: rate}
}

// checkTotals は、保存された伝票の金額が、明細から税計算（sales.Compute）した結果と一致することを確かめる。
func (e *env) checkTotals(what string, lines []sales.DocLine, discount int64, rounding string, subtotal, tax, total int64) {
	e.t.Helper()
	for _, l := range lines {
		if l.Amount != sales.LineAmount(l.UnitPrice, l.QuantityMilli) {
			e.t.Errorf("%sの明細「%s」の金額 %d が単価×数量と一致しません", what, l.ItemName, l.Amount)
		}
	}
	want := sales.Compute(sales.ToTaxLines(lines), discount, rounding)
	if want.Subtotal != subtotal || want.TaxTotal != tax || want.Total != total {
		e.t.Errorf("%sの金額が計算と一致しません: 保存 %d/%d/%d 計算 %d/%d/%d",
			what, subtotal, tax, total, want.Subtotal, want.TaxTotal, want.Total)
	}
}

// realData は、お試し用ではない（実際に入力した）データ。
type realData struct {
	customer, item, project int64
}

// makeRealData は、実際に使っている会社のデータを 1 通り作る（見積・受注・納品・請求・入金・案件・工程・品目・引当）。
func (e *env) makeRealData() realData {
	e.t.Helper()
	on := today()
	cust, _, err := e.sales.CreateCustomer(ctx, sales.SaveCustomerInput{Name: "山田工業株式会社", NameKana: "ヤマダコウギョウ",
		CustomerType: "corporate", ClosingDay: 31, PaymentMonthOffset: 1, PaymentDay: 31, IsActive: true}, "", e.sa)
	e.must(err, "本物のお客様")
	_, _, err = e.sales.CreateQuote(ctx, sales.QuoteInput{CustomerID: cust, Subject: "倉庫の修理（別件）", QuotedOn: on,
		Lines: []sales.DocLine{line("修理一式", 1, 80000, 10)}}, e.sa)
	e.must(err, "本物の見積")
	order, _, err := e.sales.CreateOrder(ctx, sales.OrderInput{CustomerID: cust, Subject: "倉庫の修理", OrderedOn: on,
		Lines: []sales.DocLine{line("修理一式", 1, 100000, 10)}}, e.sa)
	e.must(err, "本物の受注")
	ol, err := sales.LoadOrderLines(ctx, e.db.Read(), order)
	e.must(err, "受注の明細")
	delivery, _, err := e.sales.CreateDelivery(ctx, sales.DeliveryInput{OrderID: order, DeliveredOn: on,
		Lines: []sales.DeliveryLineInput{{OrderLineID: ol[0].ID, QuantityMilli: 1000}}}, e.sa)
	e.must(err, "本物の納品")
	dl, err := sales.LoadDeliveryLines(ctx, e.db.Read(), delivery)
	e.must(err, "納品の明細")
	invoice, _, err := e.sales.CreateInvoice(ctx, sales.InvoiceInput{CustomerID: cust, InvoicedOn: on,
		DeliveryLineIDs: []int64{dl[0].ID}}, e.sa)
	e.must(err, "本物の請求書")
	e.must(e.sales.IssueInvoice(ctx, invoice, 0, e.sa), "本物の請求書の発行")
	_, _, err = e.sales.CreatePayment(ctx, sales.PaymentInput{CustomerID: cust, PaidOn: on, Amount: 50000,
		Allocations: []sales.AllocationInput{{InvoiceID: invoice, Amount: 50000}}}, e.sa)
	e.must(err, "本物の入金")

	psvc := project.NewService(e.db)
	proj, err := psvc.CreateFromOrder(ctx, order, e.ba)
	e.must(err, "本物の案件")
	_, err = psvc.SaveTask(ctx, project.TaskInput{ProjectID: proj, Name: "修理", PlannedStartOn: on,
		PlannedEndOn: shift(on, 5)}, e.ba)
	e.must(err, "本物の工程")

	isvc := inventory.NewService(e.db, nil)
	item, err := isvc.SaveItem(ctx, inventory.ItemInput{Name: "コンクリートブロック", Unit: "個", UnitCost: 150, IsActive: true}, e.ba)
	e.must(err, "本物の品目")
	_, err = isvc.Move(ctx, inventory.MoveInput{ItemID: item, MovedOn: on, Kind: "receive", QuantityMilli: 10000}, e.ba)
	e.must(err, "本物の入庫")
	_, err = isvc.Allocate(ctx, inventory.AllocationInput{ItemID: item, ProjectID: &proj, QuantityMilli: 2000}, e.ba)
	e.must(err, "本物の引当")
	return realData{customer: cust, item: item, project: proj}
}

// snapshot は、一覧・ホームの件数・売上の集計・在庫の数量など、画面に出る数字をまとめたもの。
type snapshot struct {
	report                                                    [3]int64 // 受注日・納品日・入金日ベースの合計
	quotes, orders, deliveries, invoices, payments, customers int
	summary                                                   sales.Summary
	projects, tasks, items, moves, allocations, adjustments   int
	realOnHand, realAvailable                                 int64
}

func (e *env) snapshot(real realData) snapshot {
	e.t.Helper()
	full := salesscope.Full()
	var s snapshot
	for i, basis := range []string{sales.BasisOrder, sales.BasisDelivery, sales.BasisPayment} {
		rep, err := e.sales.SalesReport(ctx, sales.ReportFilter{Basis: basis, From: "2000-01-01", To: "2099-12-31",
			GroupBy: "month", Scope: sales.FullReportScope()})
		e.must(err, "売上の集計")
		s.report[i] = rep.Total
	}
	var err error
	_, s.quotes, err = e.sales.ListQuotes(ctx, sales.QuoteFilter{Access: full})
	e.must(err, "見積の一覧")
	_, s.orders, err = e.sales.ListOrders(ctx, sales.OrderFilter{Access: full})
	e.must(err, "受注の一覧")
	_, s.deliveries, err = e.sales.ListDeliveries(ctx, sales.DeliveryFilter{Access: full})
	e.must(err, "納品の一覧")
	_, s.invoices, err = e.sales.ListInvoices(ctx, sales.InvoiceFilter{Access: full})
	e.must(err, "請求書の一覧")
	_, s.payments, err = e.sales.ListPayments(ctx, sales.PaymentFilter{Access: full, InvoiceAccess: full})
	e.must(err, "入金の一覧")
	_, s.customers, err = e.sales.Customers(ctx, sales.CustomerFilter{Access: full, OrderAccess: full, InvoiceAccess: full})
	e.must(err, "お客様の一覧")
	s.summary = e.sales.DashboardSummary(ctx, sales.DashboardAccess{Quote: full, Order: full, Delivery: full, Invoice: full})

	psvc := project.NewService(e.db)
	_, s.projects, err = psvc.List(ctx, project.Filter{})
	e.must(err, "案件の一覧")
	gantt, err := psvc.Gantt(ctx, "2000-01-01", "2099-12-31", 0)
	e.must(err, "作業工程表")
	s.tasks = len(gantt)

	isvc := inventory.NewService(e.db, nil)
	items, err := isvc.Items(ctx, inventory.ItemFilter{IncludeInactive: true})
	e.must(err, "品目の一覧")
	s.items = len(items)
	_, s.moves, err = isvc.Moves(ctx, inventory.MoveFilter{})
	e.must(err, "入出庫の記録")
	allocs, err := isvc.Allocations(ctx, inventory.AllocationFilter{})
	e.must(err, "引当の一覧")
	s.allocations = len(allocs)
	adjs, err := isvc.Adjustments(ctx, 0)
	e.must(err, "棚卸の調整の一覧")
	s.adjustments = len(adjs)
	it, err := isvc.Item(ctx, real.item)
	e.must(err, "本物の品目")
	s.realOnHand, s.realAvailable = it.OnHandMilli, it.AvailableMilli
	return s
}

// noDemoLeftExceptIssued は、発行した帳票（と、それにつながるお客様・受注・入金）のほかに、
// 「デモ」の付いたものが一覧に残っていないことを確かめる。
func (e *env) noDemoLeftExceptIssued() {
	e.t.Helper()
	full := salesscope.Full()
	check := func(what, name string) {
		if strings.Contains(name, "デモ") {
			e.t.Errorf("%sの一覧にお試し用のデータが残っています: %s", what, name)
		}
	}
	// 作成中の見積・納品していない受注は消える（確定した見積・納品・請求書は残るため数えない）
	quotes, _, _ := e.sales.ListQuotes(ctx, sales.QuoteFilter{Access: full})
	for _, x := range quotes {
		if x.Status != sales.QuoteConfirmed {
			check("作成中の見積", x.CustomerName+" "+x.Subject)
		}
	}
	psvc := project.NewService(e.db)
	projects, _, _ := psvc.List(ctx, project.Filter{})
	for _, x := range projects {
		check("案件", x.Name)
	}
	gantt, _ := psvc.Gantt(ctx, "2000-01-01", "2099-12-31", 0)
	for _, x := range gantt {
		check("作業工程表", x.ProjectName)
	}
	isvc := inventory.NewService(e.db, nil)
	items, _ := isvc.Items(ctx, inventory.ItemFilter{IncludeInactive: true})
	for _, x := range items {
		check("品目", x.Name)
	}
	moves, _, _ := isvc.Moves(ctx, inventory.MoveFilter{})
	for _, x := range moves {
		check("入出庫の記録", x.ItemName+" "+x.ProjectName)
	}
	allocs, _ := isvc.Allocations(ctx, inventory.AllocationFilter{})
	for _, x := range allocs {
		check("引当", x.ItemName+" "+x.ProjectName)
	}
}

// 入れると、見積（確定）→ 受注 → 一部の納品 → 請求書（発行）→ 一部の入金の流れと、案件・工程・在庫が、
// ふだんの操作と同じ計算・番号・操作履歴でそろうこと。二重には入らないこと。
func TestInstallBuildsPracticeChain(t *testing.T) {
	e := newEnv(t)
	real := e.makeRealData()
	before := e.snapshot(real)

	res := e.install()
	if res.Customers != 3 || res.Quotes != 2 || res.Orders != 2 || res.Deliveries != 1 || res.Invoices != 1 ||
		res.Payments != 1 || res.Projects != 1 || res.Tasks != 4 || res.Items != 4 || res.StockMoves != 5 || res.Allocations != 1 {
		t.Fatalf("入れた件数が想定と違います: %+v", res)
	}
	if res.Departments != 4 || res.Employees != 6 || res.Users != 6 || res.Routes != 2 {
		t.Fatalf("部署・社員・ユーザー・承認ルートの件数が想定と違います: %+v", res)
	}
	for _, want := range []string{"見積", "案件", "品目", seed.DemoPassword} {
		if !strings.Contains(res.Message, want) {
			t.Errorf("結果のメッセージに「%s」がありません: %s", want, res.Message)
		}
	}

	// 二重に入れない
	if _, err := seed.Install(ctx, e.db, e.admin); !errors.Is(err, seed.ErrAlreadySeeded) {
		t.Fatalf("二重に入れられました: %v", err)
	}
	if n := e.count(`SELECT COUNT(*) FROM customer WHERE code LIKE 'DEMO-%' AND deleted_at IS NULL`); n != 3 {
		t.Fatalf("お試しのお客様が %d 件あります（二重に入った可能性）", n)
	}

	full := salesscope.Full()
	rounding, err := sales.CompanyTaxRounding(ctx, e.db.Read())
	e.must(err, "端数処理")
	quotes, _, err := e.sales.ListQuotes(ctx, sales.QuoteFilter{Keyword: "デモ", Access: full})
	e.must(err, "見積の一覧")
	var confirmedID, draftID int64
	for _, x := range quotes {
		switch {
		case x.Status == sales.QuoteConfirmed && x.OrderID != nil:
			confirmedID = x.ID
		case x.Status == sales.QuoteDraft:
			draftID = x.ID
		}
	}
	if len(quotes) != 2 || confirmedID == 0 || draftID == 0 {
		t.Fatalf("確定して受注にした見積と、作成中の見積が 1 件ずつありません: %+v", quotes)
	}

	// 見積（確定）: 10% と軽減税率 8% の内訳・値引き・番号
	q, err := e.sales.GetQuote(ctx, confirmedID)
	e.must(err, "見積")
	e.checkTotals("見積", q.Lines, q.Discount, rounding, q.Subtotal, q.TaxTotal, q.Total)
	if q.Discount <= 0 || len(q.TaxRows) != 2 || !strings.HasPrefix(q.QuoteNo, "Q-") {
		t.Errorf("見積の値引き・税率ごとの内訳・番号が想定と違います: 値引き %d 内訳 %+v 番号 %s", q.Discount, q.TaxRows, q.QuoteNo)
	}

	// 受注: 見積と同じ合計。値引きは税率ごとの「値引き」の行。一部だけ納品済み
	o, err := e.sales.GetOrder(ctx, *q.OrderID)
	e.must(err, "受注")
	if o.Total != q.Total || o.Status != sales.OrderDelivering || !o.HasRemaining || !strings.HasPrefix(o.OrderNo, "O-") {
		t.Errorf("受注の合計・状態が想定と違います: 合計 %d（見積 %d） 状態 %s 番号 %s", o.Total, q.Total, o.Status, o.OrderNo)
	}
	e.checkTotals("受注", o.Lines, 0, rounding, o.Subtotal, o.TaxTotal, o.Total)
	discounts := 0
	for _, l := range o.Lines {
		if l.ItemName == "値引き" && l.UnitPrice < 0 {
			discounts++
		}
	}
	if discounts != 2 {
		t.Errorf("受注に税率ごとの値引きの行が 2 行ありません（%d 行）", discounts)
	}

	// 納品（一部）→ 請求書（発行済み・一部入金）
	if len(o.Deliveries) != 1 {
		t.Fatalf("納品が 1 件ではありません: %+v", o.Deliveries)
	}
	d, err := e.sales.GetDelivery(ctx, o.Deliveries[0].ID)
	e.must(err, "納品")
	e.checkTotals("納品", d.Lines, 0, rounding, d.Subtotal, d.TaxTotal, d.Total)
	if d.Subtotal <= 0 || d.Subtotal >= o.Subtotal || !d.Invoiced || len(d.InvoiceIDs) != 1 {
		t.Fatalf("一部の納品が請求書に含まれていません: 納品 %d / 受注 %d 請求 %v", d.Subtotal, o.Subtotal, d.InvoiceIDs)
	}
	inv, err := e.sales.GetInvoice(ctx, d.InvoiceIDs[0])
	e.must(err, "請求書")
	e.checkTotals("請求書", inv.Lines, inv.Discount, rounding, inv.Subtotal, inv.TaxTotal, inv.Total)
	if inv.Status != sales.InvoiceIssued || inv.Total != d.Total || inv.PaidAmount <= 0 || inv.PaidAmount >= inv.Total ||
		inv.PaymentState != "一部入金" || !strings.HasPrefix(inv.InvoiceNo, "I-") {
		t.Errorf("請求書の状態・金額が想定と違います: %s 合計 %d 入金 %d %s", inv.StatusLabel, inv.Total, inv.PaidAmount, inv.PaymentState)
	}

	// まだ納品していない受注
	orders, _, err := e.sales.ListOrders(ctx, sales.OrderFilter{Keyword: "デモ", Access: full})
	e.must(err, "受注の一覧")
	var demoOrders int64
	open := 0
	for _, x := range orders {
		demoOrders += x.Total
		if x.Status == sales.OrderOpen && x.DeliveredAmount == 0 {
			open++
		}
	}
	if len(orders) != 2 || open != 1 {
		t.Errorf("まだ納品していない受注が 1 件ありません: %+v", orders)
	}

	// ふだんの操作と同じ窓口を通っている（操作履歴が残る）
	if n := e.count(`SELECT COUNT(*) FROM audit_log WHERE target_type = 'quote' AND target_id = ? AND action = 'create'`, q.ID); n != 1 {
		t.Errorf("見積を作った操作履歴がありません（%d 件）", n)
	}
	if n := e.count(`SELECT COUNT(*) FROM audit_log WHERE target_type = 'invoice' AND target_id = ?`, inv.ID); n < 2 {
		t.Errorf("請求書の作成・発行の操作履歴が足りません（%d 件）", n)
	}
	// 担当部署はすべてデモの部署（全社共通にしない。部署ごとの見られる範囲を試せるように）
	for _, table := range []string{"customer", "quote", "sales_order", "delivery", "invoice", "payment"} {
		col := "customer_id"
		if table == "customer" {
			col = "id"
		}
		if n := e.count(`SELECT COUNT(*) FROM ` + table + ` x LEFT JOIN department d ON d.id = x.department_id
            WHERE x.` + col + ` IN (SELECT id FROM customer WHERE code LIKE 'DEMO-%')
              AND (d.id IS NULL OR d.code NOT LIKE 'DEMO-%')`); n != 0 {
			t.Errorf("%s に、担当部署がデモの部署ではないお試しの記録が %d 件あります", table, n)
		}
	}

	// 売上の 3 基準・ホームの件数（本物の取引の分 ＋ お試しの分）
	after := e.snapshot(real)
	want := [3]int64{before.report[0] + demoOrders, before.report[1] + d.Total, before.report[2] + inv.PaidAmount}
	if after.report != want {
		t.Errorf("売上の 3 基準の合計が想定と違います: %v（想定 %v）", after.report, want)
	}
	if after.summary.QuotesDraft != before.summary.QuotesDraft+1 || after.summary.OrdersOpen != before.summary.OrdersOpen+2 ||
		after.summary.InvoicesUnpaid != before.summary.InvoicesUnpaid+1 {
		t.Errorf("ホームの件数が想定と違います: 前 %+v 後 %+v", before.summary, after.summary)
	}

	// 案件と工程（受注から作った案件。4 件のうち 1 件完了・1 件遅れ）
	psvc := project.NewService(e.db)
	projects, _, err := psvc.List(ctx, project.Filter{Q: "デモ"})
	e.must(err, "案件の一覧")
	if len(projects) != 1 || projects[0].SourceOrderID == nil || *projects[0].SourceOrderID != o.ID || projects[0].Status != "active" {
		t.Fatalf("受注から作った案件がありません: %+v", projects)
	}
	p := projects[0]
	tasks, err := psvc.Tasks(ctx, p.ID)
	e.must(err, "工程")
	late, done := 0, 0
	for _, tk := range tasks {
		if tk.Late {
			late++
		}
		if tk.Status == "done" {
			done++
		}
		if tk.AssigneeEmployeeID == nil {
			t.Errorf("工程「%s」に担当がいません", tk.Name)
		}
	}
	if len(tasks) != 4 || late != 1 || done != 1 {
		t.Errorf("工程が想定と違います（4 件・遅れ 1 件・完了 1 件）: %+v", tasks)
	}
	gantt, err := psvc.Gantt(ctx, shift(today(), -30), shift(today(), 30), 0)
	e.must(err, "作業工程表")
	inGantt := 0
	for _, g := range gantt {
		if g.ProjectID == p.ID {
			inGantt++
		}
	}
	if inGantt != 4 {
		t.Errorf("作業工程表にお試しの工程が %d 件しかありません", inGantt)
	}

	// 在庫: 入庫・引当・引当からの使用（手元の数量は記録の合計と一致する）
	isvc := inventory.NewService(e.db, nil)
	items, err := isvc.Items(ctx, inventory.ItemFilter{Q: "デモ"})
	e.must(err, "品目")
	byCode := map[string]inventory.Item{}
	for _, it := range items {
		byCode[it.Code] = it
	}
	floor := byCode["DEMO-Z01"]
	if len(items) != 4 || floor.OnHandMilli != 45000 || floor.AllocatedMilli != 15000 || floor.AvailableMilli != 30000 {
		t.Errorf("在庫の数量が想定と違います（手元 45・引当 15・使える 30）: %+v", floor)
	}
	if !byCode["DEMO-Z04"].BelowReorder {
		t.Error("発注点を下回る品目の例がありません")
	}
	moves, total, err := isvc.Moves(ctx, inventory.MoveFilter{ItemID: floor.ID})
	e.must(err, "入出庫の記録")
	var sum int64
	for _, m := range moves {
		sum += m.QuantityMilli
	}
	if total != 2 || sum != floor.OnHandMilli {
		t.Errorf("入出庫の記録の合計が手元の数量と一致しません: %d 件 合計 %d 手元 %d", total, sum, floor.OnHandMilli)
	}
	used, _, err := isvc.Moves(ctx, inventory.MoveFilter{ProjectID: p.ID})
	e.must(err, "案件での使用")
	if len(used) != 1 || used[0].Kind != "use" || used[0].AllocationID == nil {
		t.Errorf("案件で使った記録（引当から）がありません: %+v", used)
	}
	allocs, err := isvc.Allocations(ctx, inventory.AllocationFilter{ProjectID: p.ID})
	e.must(err, "引当")
	if len(allocs) != 1 || allocs[0].Status != "active" || allocs[0].RemainingMilli != 15000 || allocs[0].OrderLineID == nil {
		t.Errorf("案件への引当が想定と違います: %+v", allocs)
	}
	if after.realOnHand != before.realOnHand || after.realAvailable != before.realAvailable {
		t.Errorf("本物の品目の数量が変わりました: 手元 %d → %d", before.realOnHand, after.realOnHand)
	}

	// 見るための機能が「使う」になっている（結果のメッセージでも知らせる）
	for _, id := range []string{modules.Employee, modules.Customer, modules.Quote, modules.Order, modules.Delivery,
		modules.Invoice, modules.Sales, modules.Project, modules.Process, modules.Inventory} {
		if ok, err := modules.IsEnabled(ctx, e.db.Read(), id); err != nil || !ok {
			t.Errorf("「%s」が使うになっていません", modules.Name(id))
		}
	}
	if len(res.EnabledModules) == 0 || !strings.Contains(res.Message, "「見積管理」") {
		t.Errorf("使うようにした機能が結果に出ていません: %v %s", res.EnabledModules, res.Message)
	}
}

// お試しの取引はデモの営業の部署の担当になっていて、部署ごとの見られる範囲が効くこと
// （範囲を「自部署」にした役割では、ほかの部署のデモ社員からは見えない）。
func TestDemoSalesAreScopedByDepartment(t *testing.T) {
	e := newEnv(t)
	e.install()
	// 一般社員の役割の販売の権限を「自部署」にする（既定は全社。範囲を狭めるかは管理者が役割の画面で決める）
	if _, err := e.db.Write().ExecContext(ctx, `UPDATE role_permission SET scope = 'department'
        WHERE permission LIKE 'sales.%' AND role_id = (SELECT id FROM role WHERE code = 'employee')`); err != nil {
		t.Fatal(err)
	}

	type view struct {
		quotes, orders, deliveries, invoices, payments, customers int
		summary                                                   sales.Summary
	}
	principal := func(login string) *rbac.Principal {
		t.Helper()
		p, err := rbac.LoadPrincipal(ctx, e.db.Read(), e.userID(login))
		e.must(err, login)
		return p
	}
	access := func(p *rbac.Principal, perm string) salesscope.Access {
		t.Helper()
		a, err := salesscope.For(ctx, e.db.Read(), p, perm)
		e.must(err, perm)
		return a
	}
	look := func(login string) view {
		t.Helper()
		p := principal(login)
		var v view
		var err error
		_, v.quotes, err = e.sales.ListQuotes(ctx, sales.QuoteFilter{Access: access(p, rbac.PermQuoteRead)})
		e.must(err, "見積")
		_, v.orders, err = e.sales.ListOrders(ctx, sales.OrderFilter{Access: access(p, rbac.PermOrderRead)})
		e.must(err, "受注")
		_, v.deliveries, err = e.sales.ListDeliveries(ctx, sales.DeliveryFilter{Access: access(p, rbac.PermDeliveryRead)})
		e.must(err, "納品")
		_, v.invoices, err = e.sales.ListInvoices(ctx, sales.InvoiceFilter{Access: access(p, rbac.PermInvoiceRead)})
		e.must(err, "請求書")
		_, v.payments, err = e.sales.ListPayments(ctx, sales.PaymentFilter{Access: access(p, rbac.PermPaymentRead),
			InvoiceAccess: access(p, rbac.PermInvoiceRead)})
		e.must(err, "入金")
		_, v.customers, err = e.sales.Customers(ctx, sales.CustomerFilter{Access: access(p, rbac.PermCustomerRead),
			OrderAccess: access(p, rbac.PermOrderRead), InvoiceAccess: access(p, rbac.PermInvoiceRead)})
		e.must(err, "お客様")
		v.summary = e.sales.DashboardSummary(ctx, sales.DashboardAccess{Quote: access(p, rbac.PermQuoteRead),
			Order: access(p, rbac.PermOrderRead), Delivery: access(p, rbac.PermDeliveryRead), Invoice: access(p, rbac.PermInvoiceRead)})
		return v
	}

	// デモ製造部の人からは、デモ営業部・営業1課の取引は見えない（ホームの件数にも入らない）
	if v := look("demo-seizo"); v != (view{}) {
		t.Errorf("ほかの部署のお試しの取引が見えています: %+v", v)
	}
	// デモ営業1課の人には、自分の課の取引（お客様 2・見積 2・受注 1・納品 1・請求書 1・入金 1）が見え、
	// デモ営業部の受注（会議室の照明の交換）とそのお客様は見えない
	v := look("demo-eigyo")
	if v.customers != 2 || v.quotes != 2 || v.orders != 1 || v.deliveries != 1 || v.invoices != 1 || v.payments != 1 {
		t.Errorf("デモ営業1課の人に見える範囲が想定と違います: %+v", v)
	}
	if v.summary.OrdersOpen != 1 || v.summary.QuotesDraft != 1 || v.summary.InvoicesUnpaid != 1 {
		t.Errorf("デモ営業1課の人のホームの件数が想定と違います: %+v", v.summary)
	}
	// ほかの部署の受注は、ID を直接指定しても見えない
	var lighting int64
	if err := e.db.Read().QueryRowContext(ctx, `SELECT so.id FROM sales_order so JOIN customer c ON c.id = so.customer_id
        WHERE c.code = 'DEMO-C03'`).Scan(&lighting); err != nil {
		t.Fatal(err)
	}
	if ok, err := salesscope.CanSee(ctx, e.db.Read(), salesscope.Order, lighting,
		access(principal("demo-eigyo"), rbac.PermOrderRead)); err != nil || ok {
		t.Errorf("ほかの部署の受注が見えています（%v）", err)
	}
}

// 消すと、発行していないお試しのデータ（作成中の見積・納品していない受注・案件・品目・利用者）は消え、
// 本物のデータは残ること。発行した帳票（確定した見積・納品・発行した請求書）は、消さずに残して知らせること
// （行の目印による逃げ道は作らない）。使った伝票番号は二度使わないこと。
func TestRemoveLeavesOnlyRealDataAndKeepsIssuedDocuments(t *testing.T) {
	e := newEnv(t)
	real := e.makeRealData()
	before := e.snapshot(real)

	e.install()
	if during := e.snapshot(real); during.report == before.report || during.quotes == before.quotes || during.items == before.items {
		t.Fatalf("お試し用のデータが集計・一覧に入っていません: %+v", during)
	}
	kacho := e.userID("demo-kacho")

	res := e.remove()
	// 消えるのは、発行していないもの（作成中の見積 1・納品していない受注 1・お客様 2）だけ
	if res.Customers != 2 || res.Quotes != 1 || res.Orders != 1 || res.Deliveries != 0 || res.Invoices != 0 || res.Payments != 0 ||
		res.Projects != 1 || res.Tasks != 4 || res.Items != 4 || res.Allocations != 1 ||
		res.Departments != 4 || res.Employees != 6 || res.Users != 6 || res.Routes != 2 {
		t.Errorf("消した件数が想定と違います: %+v", res)
	}
	// 発行した帳票（確定した見積 1・納品 1・請求書 1）と、たどるための受注 1・入金 1・お客様 1 は残る
	want := seed.RetainedResult{Quotes: 1, Deliveries: 1, Invoices: 1, Orders: 1, Payments: 1, Customers: 1}
	if res.Retained != want {
		t.Errorf("残った発行済みの帳票が想定と違います: %+v（%+v のはず）", res.Retained, want)
	}
	for _, s := range []string{"消しました", "番号", "発行した帳票", "あとから消せません"} {
		if !strings.Contains(res.Message, s) {
			t.Errorf("結果のメッセージに「%s」がありません: %s", s, res.Message)
		}
	}
	after := e.snapshot(real)
	if after.quotes != before.quotes+1 || after.orders != before.orders+1 || after.deliveries != before.deliveries+1 ||
		after.invoices != before.invoices+1 || after.payments != before.payments+1 || after.customers != before.customers+1 {
		t.Errorf("発行した帳票が残っていません:\n前 %+v\n後 %+v", before, after)
	}
	if after.report[0] <= before.report[0] || after.report[1] <= before.report[1] || after.report[2] <= before.report[2] {
		t.Errorf("残した帳票が売上の集計に入っていません: 前 %v 後 %v", before.report, after.report)
	}
	// 案件・工程・品目・在庫・本物のデータは、入れる前に戻る
	if after.projects != before.projects || after.tasks != before.tasks || after.items != before.items ||
		after.allocations != before.allocations || after.realOnHand != before.realOnHand || after.realAvailable != before.realAvailable {
		t.Errorf("案件・品目・在庫が入れる前に戻っていません:\n前 %+v\n後 %+v", before, after)
	}
	e.noDemoLeftExceptIssued()

	// 発行していない伝票は行を残して削除の印を付け、発行した帳票には印を付けない
	if n := e.count(`SELECT COUNT(*) FROM quote q JOIN customer c ON c.id = q.customer_id
        WHERE c.code LIKE 'DEMO-%' AND q.deleted_at IS NOT NULL`); n != 1 {
		t.Errorf("作成中のお試しの見積に削除の印が付いていません（%d 件）", n)
	}
	if n := e.count(`SELECT COUNT(*) FROM quote WHERE confirmed_at IS NOT NULL AND deleted_at IS NOT NULL`); n != 0 {
		t.Errorf("確定した見積に削除の印が付いています（%d 件）", n)
	}
	if n := e.count(`SELECT COUNT(*) FROM invoice WHERE issued_at IS NOT NULL AND deleted_at IS NOT NULL`); n != 0 {
		t.Errorf("発行した請求書に削除の印が付いています（%d 件）", n)
	}
	if n := e.count(`SELECT COUNT(*) FROM stock_move m JOIN item i ON i.id = m.item_id WHERE i.code LIKE 'DEMO-%'`); n != 5 {
		t.Errorf("在庫の増減の記録が %d 件です（追記だけなので 5 件のまま残るはず）", n)
	}
	// デモの利用者は使えなくなる
	if _, err := rbac.LoadPrincipal(ctx, e.db.Read(), kacho); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("消したデモの利用者の権限が読み込めてしまいます: %v", err)
	}
	// もう一度消しても何も起きない（残る帳票のことは、そのつど知らせる）
	again := e.remove()
	if again.Customers != 0 || again.Users != 0 || again.Retained != want ||
		!strings.Contains(again.Message, "見つかりません") || !strings.Contains(again.Message, "発行した帳票") {
		t.Errorf("2 回目の削除の結果が想定と違います: %+v", again)
	}

	// 帳票が残っているあいだは「入っている」ままで、入れ直せない（同じお客様のコード・同じ番号になるため）
	if seeded, err := seed.IsSeeded(ctx, e.db.Read()); err != nil || !seeded {
		t.Errorf("発行した帳票が残っているのに、入っていない扱いになっています（%v）", err)
	}
	var re *seed.RetainedError
	if _, err := seed.Install(ctx, e.db, e.admin); !errors.As(err, &re) {
		t.Fatalf("発行した帳票が残っているのに入れ直せました: %v", err)
	}
	if !strings.Contains(re.Error(), "発行した帳票") || re.Retained != want {
		t.Errorf("入れ直せない理由が想定と違います: %v", re)
	}

	// お試しで使った伝票番号は二度使わない（同じ期の次の番号から付く）
	var maxDemo, demoOn string
	if err := e.db.Read().QueryRowContext(ctx, `SELECT MAX(q.quote_no), MIN(q.quoted_on) FROM quote q
        JOIN customer c ON c.id = q.customer_id WHERE c.code LIKE 'DEMO-%'`).Scan(&maxDemo, &demoOn); err != nil {
		t.Fatal(err)
	}
	id, _, err := e.sales.CreateQuote(ctx, sales.QuoteInput{CustomerID: real.customer, Subject: "消したあとの見積",
		QuotedOn: demoOn, Lines: []sales.DocLine{line("点検", 1, 10000, 10)}}, e.sa)
	e.must(err, "消したあとの見積")
	q, err := e.sales.GetQuote(ctx, id)
	e.must(err, "見積")
	if q.QuoteNo <= maxDemo || e.count(`SELECT COUNT(*) FROM quote WHERE quote_no = ?`, q.QuoteNo) != 1 {
		t.Errorf("お試しで使った番号（最大 %s）を使い直しています: %s", maxDemo, q.QuoteNo)
	}
}

// 発行した帳票は、DB の側でもごみ箱へ入れられないこと（0047 で戻した歯止め。アプリを通さない書き込みでも断る）。
func TestIssuedDocumentsCannotBeTrashedInTheDatabase(t *testing.T) {
	e := newEnv(t)
	e.install()
	now := timeutil.NowString()
	for _, c := range []struct {
		what  string
		query string
	}{
		{"確定した見積", `UPDATE quote SET deleted_at = ? WHERE confirmed_at IS NOT NULL`},
		{"納品", `UPDATE delivery SET deleted_at = ? WHERE 1 = 1`},
		{"発行した請求書", `UPDATE invoice SET deleted_at = ? WHERE issued_at IS NOT NULL`},
	} {
		if _, err := e.db.Write().ExecContext(ctx, c.query, now); err == nil ||
			!strings.Contains(err.Error(), "issued_document_retained") {
			t.Errorf("%sをごみ箱へ入れられました（DB が断るはず）: %v", c.what, err)
		}
	}
	// 作成中の見積は、これまでどおりごみ箱へ入れられる
	if _, err := e.db.Write().ExecContext(ctx,
		`UPDATE quote SET deleted_at = ? WHERE confirmed_at IS NULL`, now); err != nil {
		t.Errorf("作成中の見積をごみ箱へ入れられません: %v", err)
	}
}

// お試しの伝票にかかる申請（承認待ち・差戻し中）は、消すときに取り下げて、承認待ちの一覧に残さないこと。
func TestRemoveWithdrawsOpenApprovals(t *testing.T) {
	e := newEnv(t)
	e.install()
	testfixture.EnableApprovalTarget(t, e.db, sales.TargetQuoteConfirm)
	kacho, eigyo := e.userID("demo-kacho"), e.userID("demo-eigyo")
	testfixture.Route(t, e.db, sales.TargetQuoteConfirm, "見積の承認", 10, "",
		testfixture.RouteStep{StepNo: 1, Name: "課長の承認", ApproverKind: approval.ApproverUser, ApproverUserID: kacho})
	eng := approval.NewEngine(e.db)
	svc := sales.NewService(e.db, eng)
	asEigyo := sales.Actor{UserID: eigyo, LoginID: "demo-eigyo", Guard: sales.FullGuard()}

	// 練習: 作成中のお試しの見積を申請する（承認待ちのまま）
	var draft, customer int64
	if err := e.db.Read().QueryRowContext(ctx, `SELECT q.id, q.customer_id FROM quote q JOIN customer c ON c.id = q.customer_id
        WHERE c.code = 'DEMO-C02' AND q.status = 'draft'`).Scan(&draft, &customer); err != nil {
		t.Fatal(err)
	}
	pending, err := svc.SubmitQuote(ctx, draft, "確認をお願いします", asEigyo)
	e.must(err, "見積の申請")

	// 練習: もう 1 件見積を作って申請し、差し戻してもらう
	another, _, err := svc.CreateQuote(ctx, sales.QuoteInput{CustomerID: customer, Subject: "【デモ】練習の見積", QuotedOn: today(),
		Lines: []sales.DocLine{line("点検", 1, 20000, 10)}}, asEigyo)
	e.must(err, "練習の見積")
	returned, err := svc.SubmitQuote(ctx, another, "", asEigyo)
	e.must(err, "練習の見積の申請")
	_, err = eng.Act(ctx, approval.ActInput{RequestID: returned.ID, Action: approval.ActionReturn, ActorUserID: kacho,
		Comment: "金額を見直してください"})
	e.must(err, "差戻し")
	if n, _ := eng.PendingCount(ctx, kacho); n != 1 {
		t.Fatalf("承認待ちが 1 件ではありません: %d", n)
	}

	res := e.remove()
	if res.Withdrawn != 2 {
		t.Errorf("取り下げた申請が 2 件ではありません: %d", res.Withdrawn)
	}
	for _, id := range []int64{pending.ID, returned.ID} {
		var status string
		if err := e.db.Read().QueryRowContext(ctx, `SELECT status FROM approval_request WHERE id = ?`, id).Scan(&status); err != nil {
			t.Fatal(err)
		}
		if status != approval.StatusWithdrawn {
			t.Errorf("申請 %d が取り下げになっていません: %s", id, status)
		}
	}
	if n := e.count(`SELECT COUNT(*) FROM approval_request WHERE status IN ('draft', 'pending', 'returned')`); n != 0 {
		t.Errorf("決まっていない申請が %d 件残っています", n)
	}
	// 承認待ちだった見積は、ふだんの取下げと同じく作成中に戻ってから削除の印が付く
	var status string
	var deleted bool
	if err := e.db.Read().QueryRowContext(ctx, `SELECT status, deleted_at IS NOT NULL FROM quote WHERE id = ?`, draft).
		Scan(&status, &deleted); err != nil {
		t.Fatal(err)
	}
	if status != sales.QuoteDraft || !deleted {
		t.Errorf("承認待ちだった見積が想定と違います: %s 削除 %v", status, deleted)
	}
	// 練習で足した見積（お試しのお客様のもの）も消える
	if n := e.count(`SELECT COUNT(*) FROM quote WHERE id = ? AND deleted_at IS NULL`, another); n != 0 {
		t.Error("練習で足した見積が残っています")
	}
}

// 本物の品目をお試しの案件で使った記録があっても、本物の在庫の数量は勝手に変えず、そのことを知らせること。
// お試しの案件のための引当は解除して、ほかで使えるようにすること。
func TestRemoveKeepsRealStockUsedOnDemoProject(t *testing.T) {
	e := newEnv(t)
	e.install()
	isvc := inventory.NewService(e.db, nil)
	item, err := isvc.SaveItem(ctx, inventory.ItemInput{Name: "養生テープ", Unit: "巻", UnitCost: 300, IsActive: true}, e.ba)
	e.must(err, "本物の品目")
	_, err = isvc.Move(ctx, inventory.MoveInput{ItemID: item, MovedOn: today(), Kind: "receive", QuantityMilli: 10000}, e.ba)
	e.must(err, "入庫")
	var demoProject int64
	if err := e.db.Read().QueryRowContext(ctx,
		`SELECT id FROM project WHERE name LIKE '%デモ%' AND deleted_at IS NULL`).Scan(&demoProject); err != nil {
		t.Fatal(err)
	}
	// 練習: 本物の品目をお試しの案件に 3 巻引当て、別に 1 巻使った
	_, err = isvc.Allocate(ctx, inventory.AllocationInput{ItemID: item, ProjectID: &demoProject, QuantityMilli: 3000}, e.ba)
	e.must(err, "引当")
	_, err = isvc.Move(ctx, inventory.MoveInput{ItemID: item, MovedOn: today(), Kind: "use", QuantityMilli: 1000,
		ProjectID: &demoProject}, e.ba)
	e.must(err, "使用")

	res := e.remove()
	if res.RealItemUses != 1 || !strings.Contains(res.Message, "在庫の数は戻していません") {
		t.Errorf("本物の品目を使った記録を知らせていません: %+v", res)
	}
	it, err := isvc.Item(ctx, item)
	e.must(err, "本物の品目")
	if it.OnHandMilli != 9000 || it.AllocatedMilli != 0 || it.AvailableMilli != 9000 {
		t.Errorf("本物の品目の数量が想定と違います（手元 9・引当 0・使える 9）: %+v", it)
	}
}

// 入れる途中で止まったら、途中まで入れたものを取り除き、本物のデータには触れないこと。
func TestInstallFailureRemovesPartialData(t *testing.T) {
	e := newEnv(t)
	// 本物のお客様が、たまたまお試し用と同じコードを使っている（2 件目のお客様を作るところで止まる）
	realID, _, err := e.sales.CreateCustomer(ctx, sales.SaveCustomerInput{Code: "DEMO-C02", Name: "山田工業株式会社",
		CustomerType: "corporate", ClosingDay: 31, PaymentMonthOffset: 1, PaymentDay: 31, IsActive: true}, "", e.sa)
	e.must(err, "本物のお客様")

	_, err = seed.Install(ctx, e.db, e.admin)
	var ie *seed.InstallError
	if !errors.As(err, &ie) || ie.CleanupErr != nil {
		t.Fatalf("途中で止まったときに InstallError（片付け済み）になっていません: %v", err)
	}
	if !strings.Contains(err.Error(), "途中まで入れたデータは消しました") || !strings.Contains(err.Error(), "顧客コード") {
		t.Errorf("失敗の説明が想定と違います: %v", err)
	}
	if seeded, _ := seed.IsSeeded(ctx, e.db.Read()); seeded {
		t.Error("失敗したのに投入済みの印が残っています")
	}
	for what, q := range map[string]string{
		"部署":    `SELECT COUNT(*) FROM department WHERE code LIKE 'DEMO-%' AND deleted_at IS NULL`,
		"利用者":   `SELECT COUNT(*) FROM app_user WHERE login_id LIKE 'demo-%' AND deleted_at IS NULL`,
		"お客様":   `SELECT COUNT(*) FROM customer WHERE name LIKE '%デモ%' AND deleted_at IS NULL`,
		"承認ルート": `SELECT COUNT(*) FROM approval_route WHERE name LIKE 'デモ%' AND deleted_at IS NULL`,
	} {
		if n := e.count(q); n != 0 {
			t.Errorf("途中まで入れた%sが %d 件残っています", what, n)
		}
	}
	if _, err := e.sales.Customer(ctx, realID); err != nil {
		t.Errorf("本物のお客様まで消えています: %v", err)
	}
	// 本物のお客様のコードを変えれば、入れられる
	if _, err := e.db.Write().ExecContext(ctx, `UPDATE customer SET code = 'C-9001' WHERE id = ?`, realID); err != nil {
		t.Fatal(err)
	}
	e.install()
}
