package sales_test

import (
	"testing"

	"gyomu/app/internal/sales"
	"gyomu/app/internal/salesscope"
)

// 売上集計で、当初売上・値引き・返品・取消・純売上・税率ごとの金額・売掛残高を混ぜないこと。

func (e *env) report(basis, from, to string) *sales.Report {
	e.t.Helper()
	rep, err := e.svc.SalesReport(e.ctx, sales.ReportFilter{Basis: basis, From: from, To: to, GroupBy: "month",
		Scope: sales.FullReportScope()})
	e.must(err, "売上の集計（"+basis+"）")
	return rep
}

// 返品は「返還等を行った日」の月に出て、元の売上の月（締めた月）は変わらないこと。
// 3 つの基準それぞれで、当初売上・返品・純売上・売掛残高が正しいこと。
func TestSalesReportKeepsPastMonthsAndShowsReturnsWhenTheyHappen(t *testing.T) {
	e := newEnv(t)
	contactID, staffID := e.setupMasters()
	// 見積 9/10 → 受注 9/11 → 納品 9/20 → 請求 9/30（税込 541,333 円）
	c := e.issueChain(contactID, staffID)
	// 一部入金 10/10（200,000 円）
	_, _, err := e.svc.CreatePayment(e.ctx, sales.PaymentInput{CustomerID: e.customer, PaidOn: "2026-10-10",
		Amount: 200000, Method: "transfer",
		Allocations: []sales.AllocationInput{{InvoiceID: c.invoiceID, Amount: 200000}}}, e.admin)
	e.must(err, "一部入金")

	// --- 返品の前 ---
	sepOrder := e.report(sales.BasisOrder, "2026-09-01", "2026-09-30")
	sepDelivery := e.report(sales.BasisDelivery, "2026-09-01", "2026-09-30")
	octPayment := e.report(sales.BasisPayment, "2026-10-01", "2026-10-31")
	if sepOrder.Breakdown.GrossIncluding != 541333 || sepOrder.Breakdown.NetIncluding != 541333 {
		t.Fatalf("9 月の受注日ベース: %+v", sepOrder.Breakdown)
	}
	if sepDelivery.Breakdown.GrossIncluding != 541333 || octPayment.Breakdown.GrossIncluding != 200000 {
		t.Fatalf("9 月の納品日ベース・10 月の入金日ベース: %d / %d",
			sepDelivery.Breakdown.GrossIncluding, octPayment.Breakdown.GrossIncluding)
	}
	// 税率ごとの金額（10% と 8%）が並ぶ
	if len(sepOrder.Breakdown.Rates) != 2 || sepOrder.Breakdown.Rates[0].TaxRate != 10 || sepOrder.Breakdown.Rates[1].TaxRate != 8 {
		t.Fatalf("税率ごとの金額: %+v", sepOrder.Breakdown.Rates)
	}
	// 売掛残高 ＝ 請求済み − 返還済み − 入金済み
	if ar := e.report(sales.BasisOrder, "2026-09-01", "2026-10-31").Receivable; ar.Invoiced != 541333 ||
		ar.Paid != 200000 || ar.Credited != 0 || ar.Outstanding != 341333 {
		t.Fatalf("売掛残高: %+v", ar)
	}

	// --- 10/05 に返品（内装工事一式 100,000 円ぶんの値引きではなく、数量の返品） ---
	lines := e.creditableLines(c.invoiceID)
	var food sales.CreditableLine
	for _, l := range lines {
		if l.TaxRate == 8 {
			food = l
		}
	}
	if food.InvoiceLineID == 0 {
		t.Fatal("軽減税率の明細が見つかりません")
	}
	creditID, _, err := e.svc.CreateCreditNote(e.ctx, sales.CreditNoteInput{
		InvoiceID: c.invoiceID, Kind: sales.CreditReturn, CreditedOn: "2026-10-05", Reason: "数量違いのため返品",
		Lines: []sales.CreditNoteLineInput{{InvoiceLineID: food.InvoiceLineID, QuantityMilli: 1000}},
	}, e.admin)
	e.must(err, "返品の返還請求書")
	cn, err := e.svc.GetCreditNote(e.ctx, creditID)
	e.must(err, "返還請求書")
	if cn.Subtotal != 1080 || cn.Total != 1166 {
		t.Fatalf("返品の金額: 税抜=%d 税込=%d", cn.Subtotal, cn.Total)
	}

	// --- 過去（9 月）の集計は変わらない ---
	for _, basis := range []string{sales.BasisOrder, sales.BasisDelivery} {
		after := e.report(basis, "2026-09-01", "2026-09-30")
		before := sepOrder
		if basis == sales.BasisDelivery {
			before = sepDelivery
		}
		if after.Breakdown.GrossIncluding != before.Breakdown.GrossIncluding ||
			after.Breakdown.NetIncluding != before.Breakdown.NetIncluding ||
			after.Breakdown.ReturnIncluding != 0 {
			t.Errorf("%s: 返品で 9 月の集計が変わりました: 前 %+v 後 %+v", basis, before.Breakdown, after.Breakdown)
		}
	}

	// --- 返品は 10 月（返還等を行った日）に出る ---
	for _, basis := range []string{sales.BasisOrder, sales.BasisDelivery} {
		oct := e.report(basis, "2026-10-01", "2026-10-31")
		b := oct.Breakdown
		if b.GrossIncluding != 0 || b.ReturnIncluding != 1166 || b.ReturnExcluding != 1080 || b.CreditDiscountIncluding != 0 {
			t.Errorf("%s の 10 月: %+v", basis, b)
		}
		if b.NetIncluding != -1166 {
			t.Errorf("%s の 10 月の純売上: %d（当初売上 0 − 返品 1,166 のはず）", basis, b.NetIncluding)
		}
		if len(oct.Rows) != 1 || oct.Rows[0].Returns != 1166 || oct.Rows[0].Amount != 0 || oct.Rows[0].NetAmount != -1166 {
			t.Errorf("%s の 10 月の行: %+v", basis, oct.Rows)
		}
		if len(b.Rates) != 1 || b.Rates[0].TaxRate != 8 || b.Rates[0].CreditTaxable != 1080 || b.Rates[0].NetTaxable != -1080 {
			t.Errorf("%s の 10 月の税率ごとの金額: %+v", basis, b.Rates)
		}
	}

	// --- 入金日ベースは、返品で入金額を減らさない（売掛の残高が減る） ---
	octPay := e.report(sales.BasisPayment, "2026-10-01", "2026-10-31")
	if octPay.Breakdown.GrossIncluding != 200000 || octPay.Breakdown.NetIncluding != 200000 {
		t.Errorf("入金日ベースの 10 月: %+v", octPay.Breakdown)
	}
	if octPay.Breakdown.ReturnIncluding != 1166 {
		t.Errorf("入金日ベースでも、返品の額は別に出すこと: %+v", octPay.Breakdown)
	}
	if octPay.Rows[0].NetAmount != 200000 {
		t.Errorf("入金日ベースの純額は、受け取ったお金のまま: %+v", octPay.Rows[0])
	}
	if ar := e.report(sales.BasisOrder, "2026-09-01", "2026-10-31").Receivable; ar.Credited != 1166 ||
		ar.Outstanding != 541333-1166-200000 {
		t.Errorf("返品のあとの売掛残高: %+v", ar)
	}

	// --- 値引き（返還請求書）は、返品と分けて数える ---
	work := sales.CreditableLine{}
	for _, l := range e.creditableLines(c.invoiceID) {
		if l.TaxRate == 10 {
			work = l
		}
	}
	_, _, err = e.svc.CreateCreditNote(e.ctx, sales.CreditNoteInput{
		InvoiceID: c.invoiceID, Kind: sales.CreditDiscount, CreditedOn: "2026-10-20", Reason: "仕上げの不備のため値引き",
		Lines: []sales.CreditNoteLineInput{{InvoiceLineID: work.InvoiceLineID, Amount: 50000}},
	}, e.admin)
	e.must(err, "値引きの返還請求書")
	b := e.report(sales.BasisOrder, "2026-10-01", "2026-10-31").Breakdown
	if b.ReturnIncluding != 1166 || b.CreditDiscountIncluding != 55000 || b.CreditDiscountExcluding != 50000 {
		t.Errorf("返品と値引きを分けて数えていません: %+v", b)
	}
	if b.NetIncluding != -(1166 + 55000) {
		t.Errorf("純売上: %d", b.NetIncluding)
	}
	if b.CreditNoteCount != 2 {
		t.Errorf("返還請求書の件数: %d", b.CreditNoteCount)
	}
}

// 見る範囲を限っても、内訳・税率ごとの金額・売掛残高が出せること（範囲の条件を含む問い合わせが正しいこと）。
func TestSalesReportBreakdownWithLimitedScope(t *testing.T) {
	e := newEnv(t)
	contactID, staffID := e.setupMasters()
	c := e.issueChain(contactID, staffID)
	_, _, err := e.svc.CreatePayment(e.ctx, sales.PaymentInput{CustomerID: e.customer, PaidOn: "2026-10-10",
		Amount: 100000, Method: "transfer",
		Allocations: []sales.AllocationInput{{InvoiceID: c.invoiceID, Amount: 100000}}}, e.admin)
	e.must(err, "入金")

	// 「全社共通（担当部署なし）」だけの範囲。試験の伝票は担当部署なしで作っている
	shared := []salesscope.Access{salesscope.SharedOnly()}
	scope := sales.ReportScope{Order: shared, Delivery: shared, Payment: shared, Limited: true}
	for _, basis := range []string{sales.BasisOrder, sales.BasisDelivery, sales.BasisPayment} {
		rep, err := e.svc.SalesReport(e.ctx, sales.ReportFilter{Basis: basis, From: "2026-09-01", To: "2026-10-31",
			GroupBy: "month", Scope: scope})
		e.must(err, "範囲を限った集計（"+basis+"）")
		if rep.Breakdown.GrossIncluding <= 0 {
			t.Errorf("%s: 範囲の中の伝票が数えられていません: %+v", basis, rep.Breakdown)
		}
		if rep.Receivable.Invoiced != 541333 || rep.Receivable.Paid != 100000 {
			t.Errorf("%s: 範囲を限った売掛残高: %+v", basis, rep.Receivable)
		}
	}
	// 何も見られない範囲では、0 になる（数字がもれない）
	none := []salesscope.Access{salesscope.None()}
	rep, err := e.svc.SalesReport(e.ctx, sales.ReportFilter{Basis: sales.BasisOrder, From: "2026-09-01", To: "2026-10-31",
		GroupBy: "month", Scope: sales.ReportScope{Order: none, Delivery: none, Payment: none, Limited: true}})
	e.must(err, "範囲の無い集計")
	if rep.Total != 0 || rep.Breakdown.GrossIncluding != 0 || rep.Receivable.Invoiced != 0 {
		t.Errorf("範囲の外の金額が出ています: total=%d %+v %+v", rep.Total, rep.Breakdown, rep.Receivable)
	}
}

// 取り消した受注・納品・入金は、当初売上に入れず「取消」として別に数えること（元の伝票の日で数える）。
func TestSalesReportCountsCancelledDocumentsSeparately(t *testing.T) {
	e := newEnv(t)
	id, _, err := e.svc.CreateOrder(e.ctx, sales.OrderInput{
		CustomerID: e.customer, Subject: "棚の取り付け", OrderedOn: "2026-09-10",
		Lines: []sales.DocLine{line("棚", 1, 30000, 10)},
	}, e.admin)
	e.must(err, "受注を作成")

	before := e.report(sales.BasisOrder, "2026-09-01", "2026-09-30")
	if before.Breakdown.GrossIncluding != 33000 || before.Breakdown.CancelledIncluding != 0 {
		t.Fatalf("取消の前: %+v", before.Breakdown)
	}

	o, err := e.svc.GetOrder(e.ctx, id)
	e.must(err, "受注を読む")
	e.must(e.svc.CancelOrder(e.ctx, id, "お客様のご都合", o.Version, e.admin), "受注を取り消す")

	after := e.report(sales.BasisOrder, "2026-09-01", "2026-09-30")
	if after.Breakdown.GrossIncluding != 0 || after.Breakdown.NetIncluding != 0 {
		t.Errorf("取り消した受注が当初売上に残っています: %+v", after.Breakdown)
	}
	if after.Breakdown.CancelledIncluding != 33000 || after.Breakdown.CancelledCount != 1 {
		t.Errorf("取消を別に数えていません: %+v", after.Breakdown)
	}
	if len(after.Rows) != 1 || after.Rows[0].Cancelled != 33000 || after.Rows[0].Amount != 0 {
		t.Errorf("月ごとの行: %+v", after.Rows)
	}
}
