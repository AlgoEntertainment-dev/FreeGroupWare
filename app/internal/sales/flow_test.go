package sales_test

import (
	"context"
	"fmt"
	"testing"

	"gyomu/app/internal/approval"
	"gyomu/app/internal/sales"
	"gyomu/app/internal/salesscope"
	"gyomu/app/internal/store"
	"gyomu/app/internal/testfixture"
)

// 販売の一連の流れ（見積 → 承認 → 受注 → 分納 → 合算請求 → 一部入金・完済 → 3 基準の売上）を
// 実際の DB とマイグレーションで確かめる。

type env struct {
	t        *testing.T
	ctx      context.Context
	db       *store.DB
	eng      *approval.Engine
	svc      *sales.Service
	admin    sales.Actor
	bossID   int64
	customer int64
}

func newEnv(t *testing.T) *env {
	t.Helper()
	db := testfixture.NewDB(t)
	testfixture.Company(t, db, "テスト工務店株式会社")
	eng := approval.NewEngine(db)
	adminID := testfixture.User(t, db, "admin", "管理者", 0, "admin")
	bossID := testfixture.User(t, db, "boss", "部長", 0, "approver")
	e := &env{t: t, ctx: context.Background(), db: db, eng: eng, svc: sales.NewService(db, eng),
		admin: sales.Actor{UserID: adminID, LoginID: "admin", Guard: sales.FullGuard()}, bossID: bossID}

	id, _, err := e.svc.CreateCustomer(e.ctx, sales.SaveCustomerInput{
		Name: "株式会社サンプル商事", CustomerType: "corporate", ClosingDay: 31, PaymentMonthOffset: 1, PaymentDay: 31,
		IsActive: true,
	}, "", e.admin)
	if err != nil {
		t.Fatalf("顧客を登録できません: %v", err)
	}
	e.customer = id
	return e
}

func (e *env) must(err error, what string) {
	e.t.Helper()
	if err != nil {
		e.t.Fatalf("%s: %v", what, err)
	}
}

func (e *env) expectCode(err error, code, what string) {
	e.t.Helper()
	if !sales.IsStateCode(err, code) {
		e.t.Fatalf("%s: %s で拒否されるはずが %v", what, code, err)
	}
}

func line(item string, qty int64, price int64, rate int) sales.DocLine {
	return sales.DocLine{ItemName: item, QuantityMilli: qty * 1000, Unit: "式", UnitPrice: price, TaxRate: rate}
}

// 承認が必要な設定では、承認前に見積を確定できず、承認で自動的に確定すること。
func TestQuoteApprovalFlow(t *testing.T) {
	e := newEnv(t)
	testfixture.EnableApprovalTarget(t, e.db, sales.TargetQuoteConfirm)
	testfixture.Route(t, e.db, sales.TargetQuoteConfirm, "見積承認", 100, "",
		testfixture.RouteStep{StepNo: 1, Name: "部長承認", ApproverKind: approval.ApproverUser, ApproverUserID: e.bossID})

	id, _, err := e.svc.CreateQuote(e.ctx, sales.QuoteInput{
		CustomerID: e.customer, Subject: "事務所改装工事", QuotedOn: "2026-09-10", ValidUntil: "2026-10-10",
		Discount: 10000,
		Lines: []sales.DocLine{
			line("内装工事一式", 1, 500000, 10),
			line("打合せ用 お茶菓子", 2, 1080, 8),
		},
	}, e.admin)
	e.must(err, "見積を作成")

	q, err := e.svc.GetQuote(e.ctx, id)
	e.must(err, "見積を取得")
	// 値引き 10,000 円を税率ごとに按分し、税率ごとにまとめて消費税を計算する
	//   10% 対象: 500,000 − 9,957 = 490,043 → 税 49,004（切り捨て）
	//    8% 対象:   2,160 −    43 =   2,117 → 税    169
	if q.Subtotal != 502160 || q.Discount != 10000 || q.TaxTotal != 49173 || q.Total != 541333 {
		t.Fatalf("見積の金額が想定と異なります: 小計=%d 値引=%d 税=%d 合計=%d", q.Subtotal, q.Discount, q.TaxTotal, q.Total)
	}
	if len(q.TaxRows) != 2 || q.TaxRows[0].TaxRate != 10 || q.TaxRows[0].Taxable != 490043 || q.TaxRows[1].Tax != 169 {
		t.Fatalf("税率ごとの内訳が想定と異なります: %+v", q.TaxRows)
	}

	// 承認前の確定は拒否
	e.expectCode(e.svc.ConfirmQuote(e.ctx, id, 0, e.admin), sales.CodeApprovalRequired, "承認前の確定")
	// 確定していない見積からは受注を作れない
	if _, _, err := e.svc.ConvertQuoteToOrder(e.ctx, id, sales.ConvertInput{OrderedOn: "2026-09-11"}, e.admin); err == nil {
		t.Fatal("確定前の見積から受注を作れてしまいました")
	}

	req, err := e.svc.SubmitQuote(e.ctx, id, "ご確認お願いします", e.admin)
	e.must(err, "承認を申請")
	q, _ = e.svc.GetQuote(e.ctx, id)
	if q.Status != sales.QuotePending {
		t.Fatalf("申請後の状態 = %s", q.Status)
	}
	// 承認待ちのあいだは変更できない
	err = e.svc.UpdateQuote(e.ctx, sales.QuoteInput{ID: id, CustomerID: e.customer, Subject: "書き換え", QuotedOn: "2026-09-10",
		Lines: []sales.DocLine{line("内装工事一式", 1, 1, 10)}}, e.admin)
	e.expectCode(err, sales.CodeLocked, "承認待ちの見積の変更")

	_, err = e.eng.Act(e.ctx, approval.ActInput{RequestID: req.ID, Action: approval.ActionApprove, ActorUserID: e.bossID})
	e.must(err, "承認")
	q, _ = e.svc.GetQuote(e.ctx, id)
	if q.Status != sales.QuoteConfirmed {
		t.Fatalf("承認後に確定していません: %s", q.Status)
	}

	// 受注にする。同じ送信の再送は 1 件として扱い、別の送信で二重に作ろうとすると拒否する
	orderID, replay, err := e.svc.ConvertQuoteToOrder(e.ctx, id, sales.ConvertInput{RequestKey: "convert-key-0001", OrderedOn: "2026-09-11"}, e.admin)
	e.must(err, "受注にする")
	if replay {
		t.Fatal("初回なのに再送扱いになりました")
	}
	again, replay, err := e.svc.ConvertQuoteToOrder(e.ctx, id, sales.ConvertInput{RequestKey: "convert-key-0001", OrderedOn: "2026-09-11"}, e.admin)
	if err != nil || !replay || again != orderID {
		t.Fatalf("再送が同じ受注として扱われません: id=%d replay=%v err=%v", again, replay, err)
	}
	_, _, err = e.svc.ConvertQuoteToOrder(e.ctx, id, sales.ConvertInput{RequestKey: "convert-key-0002", OrderedOn: "2026-09-11"}, e.admin)
	e.expectCode(err, sales.CodeAlreadyConverted, "同じ見積から 2 件目の受注")

	o, err := e.svc.GetOrder(e.ctx, orderID)
	e.must(err, "受注を取得")
	// 見積全体の値引きは、税率ごとの「値引き」の行として引き継ぐ（合計・税額は変わらない）
	if o.Total != q.Total || o.TaxTotal != q.TaxTotal || o.Discount != 0 || len(o.Lines) != 4 {
		t.Fatalf("見積の内容が受注へ正しく引き継がれていません: 合計=%d 税=%d 値引=%d 明細=%d",
			o.Total, o.TaxTotal, o.Discount, len(o.Lines))
	}
	var discount10, discount8 int64
	for _, l := range o.Lines {
		if l.ItemName == "値引き" && l.TaxRate == 10 {
			discount10 = l.Amount
		}
		if l.ItemName == "値引き" && l.TaxRate == 8 {
			discount8 = l.Amount
		}
	}
	if discount10 != -9957 || discount8 != -43 {
		t.Fatalf("値引きの行が想定と異なります: 10%%=%d 8%%=%d", discount10, discount8)
	}
}

// 見積の値引きが分納にもそのまま引き継がれ、受注日ベースと納品日ベースの売上が一致すること。
func TestQuoteDiscountFlowsThroughPartialDeliveries(t *testing.T) {
	e := newEnv(t)
	qid, _, err := e.svc.CreateQuote(e.ctx, sales.QuoteInput{
		CustomerID: e.customer, Subject: "事務所改装工事", QuotedOn: "2026-09-10", Discount: 10000,
		Lines: []sales.DocLine{line("内装工事一式", 1, 500000, 10), line("打合せ用 お茶菓子", 2, 1080, 8)},
	}, e.admin)
	e.must(err, "見積を作成")
	e.must(e.svc.ConfirmQuote(e.ctx, qid, 0, e.admin), "見積を確定")
	orderID, _, err := e.svc.ConvertQuoteToOrder(e.ctx, qid, sales.ConvertInput{OrderedOn: "2026-09-11"}, e.admin)
	e.must(err, "受注にする")
	o, _ := e.svc.GetOrder(e.ctx, orderID)
	id := map[string]int64{}
	for _, l := range o.Lines {
		id[fmt.Sprintf("%s/%d", l.ItemName, l.TaxRate)] = l.ID
	}

	// 1 回目: 内装工事の半分とお茶菓子
	d1, _, err := e.svc.CreateDelivery(e.ctx, sales.DeliveryInput{OrderID: orderID, DeliveredOn: "2026-09-20",
		Lines: []sales.DeliveryLineInput{{OrderLineID: id["内装工事一式/10"], QuantityMilli: 500}, {OrderLineID: id["打合せ用 お茶菓子/8"], QuantityMilli: 2000}}}, e.admin)
	e.must(err, "1 回目の納品")
	// 2 回目: 残りと値引き
	d2, _, err := e.svc.CreateDelivery(e.ctx, sales.DeliveryInput{OrderID: orderID, DeliveredOn: "2026-09-30",
		Lines: []sales.DeliveryLineInput{
			{OrderLineID: id["内装工事一式/10"], QuantityMilli: 500},
			{OrderLineID: id["値引き/10"], QuantityMilli: 1000},
			{OrderLineID: id["値引き/8"], QuantityMilli: 1000},
		}}, e.admin)
	e.must(err, "2 回目の納品")

	dl1, _ := e.svc.GetDelivery(e.ctx, d1)
	dl2, _ := e.svc.GetDelivery(e.ctx, d2)
	if dl1.Total != 277332 || dl2.Total != 264001 {
		t.Fatalf("納品の金額: 1 回目=%d 2 回目=%d", dl1.Total, dl2.Total)
	}
	if dl1.Total+dl2.Total != o.Total {
		t.Fatalf("納品の合計（%d）が受注の合計（%d）と一致しません", dl1.Total+dl2.Total, o.Total)
	}
	o, _ = e.svc.GetOrder(e.ctx, orderID)
	if o.Status != sales.OrderDelivered {
		t.Fatalf("値引きの行まで納品したのに完納になりません: %s", o.Status)
	}
	byOrder, err := e.svc.SalesReport(e.ctx, sales.ReportFilter{Basis: sales.BasisOrder, From: "2026-09-01", To: "2026-09-30", GroupBy: "month", Scope: sales.FullReportScope()})
	e.must(err, "受注日ベース")
	byDelivery, err := e.svc.SalesReport(e.ctx, sales.ReportFilter{Basis: sales.BasisDelivery, From: "2026-09-01", To: "2026-09-30", GroupBy: "month", Scope: sales.FullReportScope()})
	e.must(err, "納品日ベース")
	if byOrder.Total != 541333 || byDelivery.Total != 541333 {
		t.Fatalf("受注日ベース=%d 納品日ベース=%d（どちらも 541,333 のはず）", byOrder.Total, byDelivery.Total)
	}
}

// 分納・合算請求・一部入金・完済と、取消・再送で二重計上されないことを確かめる。
func TestPartialDeliveryCombinedInvoiceAndPayments(t *testing.T) {
	e := newEnv(t)

	qid, _, err := e.svc.CreateQuote(e.ctx, sales.QuoteInput{
		CustomerID: e.customer, Subject: "部品納入", QuotedOn: "2026-09-01",
		Lines: []sales.DocLine{line("部品A", 10, 1000, 10), line("部品B", 5, 2000, 10)},
	}, e.admin)
	e.must(err, "見積を作成")
	e.must(e.svc.ConfirmQuote(e.ctx, qid, 0, e.admin), "見積を確定")
	orderID, _, err := e.svc.ConvertQuoteToOrder(e.ctx, qid, sales.ConvertInput{OrderedOn: "2026-09-02"}, e.admin)
	e.must(err, "受注にする")
	o, _ := e.svc.GetOrder(e.ctx, orderID)
	lineA, lineB := o.Lines[0].ID, o.Lines[1].ID

	// 1 回目の納品（部品A を 10 個中 4 個）
	d1, _, err := e.svc.CreateDelivery(e.ctx, sales.DeliveryInput{RequestKey: "delivery-key-0001", OrderID: orderID, DeliveredOn: "2026-09-05",
		Lines: []sales.DeliveryLineInput{{OrderLineID: lineA, QuantityMilli: 4000}}}, e.admin)
	e.must(err, "1 回目の納品")
	// 同じ送信の再送は二重に数えない
	again, replay, err := e.svc.CreateDelivery(e.ctx, sales.DeliveryInput{RequestKey: "delivery-key-0001", OrderID: orderID, DeliveredOn: "2026-09-05",
		Lines: []sales.DeliveryLineInput{{OrderLineID: lineA, QuantityMilli: 4000}}}, e.admin)
	if err != nil || !replay || again != d1 {
		t.Fatalf("納品の再送が二重に登録されました: id=%d replay=%v err=%v", again, replay, err)
	}
	// 残り 6 個を超える納品は拒否
	_, _, err = e.svc.CreateDelivery(e.ctx, sales.DeliveryInput{OrderID: orderID, DeliveredOn: "2026-09-06",
		Lines: []sales.DeliveryLineInput{{OrderLineID: lineA, QuantityMilli: 7000}}}, e.admin)
	e.expectCode(err, sales.CodeOverDelivery, "過剰納品")
	// アプリを通さずに書き換えようとしても DB が拒否する
	if _, err := e.db.Write().ExecContext(e.ctx, `UPDATE order_line SET delivered_milli = quantity_milli + 1 WHERE id = ?`, lineA); err == nil {
		t.Fatal("DB の歯止めが効かず、受注数量を超える納品済み数量を書き込めました")
	}
	o, _ = e.svc.GetOrder(e.ctx, orderID)
	if o.Status != sales.OrderDelivering || o.Lines[0].DeliveredMilli != 4000 {
		t.Fatalf("分納後の状態が想定と異なります: %s 納品済み=%d", o.Status, o.Lines[0].DeliveredMilli)
	}

	// 2 回目の納品で完納
	d2, _, err := e.svc.CreateDelivery(e.ctx, sales.DeliveryInput{OrderID: orderID, DeliveredOn: "2026-09-12",
		Lines: []sales.DeliveryLineInput{{OrderLineID: lineA, QuantityMilli: 6000}, {OrderLineID: lineB, QuantityMilli: 5000}}}, e.admin)
	e.must(err, "2 回目の納品")
	o, _ = e.svc.GetOrder(e.ctx, orderID)
	if o.Status != sales.OrderDelivered {
		t.Fatalf("完納後の状態 = %s", o.Status)
	}

	// 2 回分の納品をまとめて 1 枚の請求書に（合算請求）
	cands, err := e.svc.InvoiceCandidates(e.ctx, e.customer, "", "", salesscope.Full())
	e.must(err, "請求の候補")
	var lineIDs []int64
	for _, c := range cands {
		for _, l := range c.Lines {
			lineIDs = append(lineIDs, l.DeliveryLineID)
		}
	}
	if len(cands) != 2 || len(lineIDs) != 3 {
		t.Fatalf("請求の候補 = 納品 %d 件・明細 %d 行（2 件・3 行のはず）", len(cands), len(lineIDs))
	}
	invID, _, err := e.svc.CreateInvoice(e.ctx, sales.InvoiceInput{RequestKey: "invoice-key-0001", CustomerID: e.customer,
		InvoicedOn: "2026-09-30", DeliveryLineIDs: lineIDs}, e.admin)
	e.must(err, "請求書を作成")
	inv, _ := e.svc.GetInvoice(e.ctx, invID)
	if inv.Subtotal != 20000 || inv.TaxTotal != 2000 || inv.Total != 22000 {
		t.Fatalf("合算請求の金額: 小計=%d 税=%d 合計=%d", inv.Subtotal, inv.TaxTotal, inv.Total)
	}
	if inv.PaymentDueOn != "2026-10-31" {
		t.Fatalf("月末締め翌月末払いの入金予定日 = %s", inv.PaymentDueOn)
	}
	// 同じ納品を別の請求書に入れることはできない（重複請求の防止）
	_, _, err = e.svc.CreateInvoice(e.ctx, sales.InvoiceInput{CustomerID: e.customer, InvoicedOn: "2026-09-30",
		DeliveryLineIDs: lineIDs[:1]}, e.admin)
	e.expectCode(err, sales.CodeDoubleBilling, "重複請求")
	// 請求書の作成の再送も 1 枚として扱う
	againInv, replay, err := e.svc.CreateInvoice(e.ctx, sales.InvoiceInput{RequestKey: "invoice-key-0001", CustomerID: e.customer,
		InvoicedOn: "2026-09-30", DeliveryLineIDs: lineIDs}, e.admin)
	if err != nil || !replay || againInv != invID {
		t.Fatalf("請求書の再送が二重に作成されました: id=%d replay=%v err=%v", againInv, replay, err)
	}

	// 発行前は入金を充当できない
	_, _, err = e.svc.CreatePayment(e.ctx, sales.PaymentInput{CustomerID: e.customer, PaidOn: "2026-10-01", Amount: 1000,
		Allocations: []sales.AllocationInput{{InvoiceID: invID, Amount: 1000}}}, e.admin)
	e.expectCode(err, sales.CodeInvalidState, "発行前の請求書への入金")

	e.must(e.svc.IssueInvoice(e.ctx, invID, 0, e.admin), "請求書を発行")

	// 一部入金
	p1, _, err := e.svc.CreatePayment(e.ctx, sales.PaymentInput{RequestKey: "payment-key-0001", CustomerID: e.customer,
		PaidOn: "2026-10-10", Amount: 5000, Method: "transfer",
		Allocations: []sales.AllocationInput{{InvoiceID: invID, Amount: 5000}}}, e.admin)
	e.must(err, "一部入金")
	inv, _ = e.svc.GetInvoice(e.ctx, invID)
	if inv.PaidAmount != 5000 || inv.PaymentState != "一部入金" || inv.Outstanding != 17000 {
		t.Fatalf("一部入金後: 入金済=%d 状況=%s 残=%d", inv.PaidAmount, inv.PaymentState, inv.Outstanding)
	}
	// 入金の再送は二重に数えない
	if again, replay, err := e.svc.CreatePayment(e.ctx, sales.PaymentInput{RequestKey: "payment-key-0001", CustomerID: e.customer,
		PaidOn: "2026-10-10", Amount: 5000, Allocations: []sales.AllocationInput{{InvoiceID: invID, Amount: 5000}}}, e.admin); err != nil || !replay || again != p1 {
		t.Fatalf("入金の再送が二重に登録されました: id=%d replay=%v err=%v", again, replay, err)
	}
	// 残高を超える充当は拒否
	_, _, err = e.svc.CreatePayment(e.ctx, sales.PaymentInput{CustomerID: e.customer, PaidOn: "2026-10-20", Amount: 20000,
		Allocations: []sales.AllocationInput{{InvoiceID: invID, Amount: 17001}}}, e.admin)
	e.expectCode(err, sales.CodeOverAllocation, "残高を超える充当")

	// 完済
	_, _, err = e.svc.CreatePayment(e.ctx, sales.PaymentInput{CustomerID: e.customer, PaidOn: "2026-10-31", Amount: 17000,
		AutoAllocate: true}, e.admin)
	e.must(err, "残りの入金（自動で充当）")
	inv, _ = e.svc.GetInvoice(e.ctx, invID)
	if inv.PaidAmount != 22000 || inv.PaymentState != "入金済み" {
		t.Fatalf("完済後: 入金済=%d 状況=%s", inv.PaidAmount, inv.PaymentState)
	}

	// 入金がある請求書は取り消せない（取消は承認が必要な初期設定なので、申請の時点で止まる）
	_, err = e.svc.SubmitInvoiceCancel(e.ctx, invID, "誤り", e.admin)
	e.expectCode(err, sales.CodeHasPayments, "入金のある請求書の取消")
	e.expectCode(e.svc.CancelInvoice(e.ctx, invID, "誤り", 0, e.admin), sales.CodeApprovalRequired, "承認なしの請求書の取消")
	// 請求書に含まれた納品は取り消せない
	e.expectCode(e.svc.CancelDelivery(e.ctx, d1, "誤り", 0, e.admin), sales.CodeHasInvoice, "請求済みの納品の取消")

	// 入金の取消。入金済額は合計から計算し直され、二重に減らない
	e.must(e.svc.CancelPayment(e.ctx, p1, "金額の入力間違い", e.admin), "入金の取消")
	e.expectCode(e.svc.CancelPayment(e.ctx, p1, "もう一度", e.admin), sales.CodeAlreadyCancelled, "入金の二重取消")
	inv, _ = e.svc.GetInvoice(e.ctx, invID)
	if inv.PaidAmount != 17000 || inv.PaymentState != "一部入金" {
		t.Fatalf("入金取消後: 入金済=%d 状況=%s", inv.PaidAmount, inv.PaymentState)
	}

	// 3 基準の売上（それぞれ 1 つの表だけから数えるので二重にならない）
	report := func(basis string) *sales.Report {
		rep, err := e.svc.SalesReport(e.ctx, sales.ReportFilter{Basis: basis, From: "2026-09-01", To: "2026-12-31", GroupBy: "month", Scope: sales.FullReportScope()})
		e.must(err, "売上集計 "+basis)
		return rep
	}
	if rep := report(sales.BasisOrder); rep.Total != 22000 || rep.Count != 1 {
		t.Fatalf("受注日ベース: %d 円・%d 件", rep.Total, rep.Count)
	}
	if rep := report(sales.BasisDelivery); rep.Total != 22000 || rep.Count != 2 || len(rep.Rows) != 1 || rep.Rows[0].Key != "2026-09" {
		t.Fatalf("納品日ベース: %d 円・%d 件 %+v", rep.Total, rep.Count, rep.Rows)
	}
	rep := report(sales.BasisPayment)
	if rep.Total != 17000 || rep.Count != 1 {
		t.Fatalf("入金日ベース（取り消した入金を除く）: %d 円・%d 件", rep.Total, rep.Count)
	}
	_ = d2
}

// 請求書を取りやめると納品が「未請求」に戻り、請求し直しても二重にならないこと。
// 納品を取り消すと、受注の残り数量と納品日ベースの売上から外れること。
func TestCancellationsRestoreStateWithoutDoubleCounting(t *testing.T) {
	e := newEnv(t)
	qid, _, err := e.svc.CreateQuote(e.ctx, sales.QuoteInput{CustomerID: e.customer, Subject: "保守", QuotedOn: "2026-09-01",
		Lines: []sales.DocLine{line("保守作業", 3, 10000, 10)}}, e.admin)
	e.must(err, "見積")
	e.must(e.svc.ConfirmQuote(e.ctx, qid, 0, e.admin), "確定")
	orderID, _, err := e.svc.ConvertQuoteToOrder(e.ctx, qid, sales.ConvertInput{OrderedOn: "2026-09-01"}, e.admin)
	e.must(err, "受注")
	o, _ := e.svc.GetOrder(e.ctx, orderID)

	d1, _, err := e.svc.CreateDelivery(e.ctx, sales.DeliveryInput{OrderID: orderID, DeliveredOn: "2026-09-03",
		Lines: []sales.DeliveryLineInput{{OrderLineID: o.Lines[0].ID, QuantityMilli: 1000}}}, e.admin)
	e.must(err, "納品 1")
	d2, _, err := e.svc.CreateDelivery(e.ctx, sales.DeliveryInput{OrderID: orderID, DeliveredOn: "2026-09-04",
		Lines: []sales.DeliveryLineInput{{OrderLineID: o.Lines[0].ID, QuantityMilli: 1000}}}, e.admin)
	e.must(err, "納品 2")

	// 納品 2 を取り消す → 受注の残りが戻り、納品日ベースの売上から外れる
	e.must(e.svc.CancelDelivery(e.ctx, d2, "数量違い", 0, e.admin), "納品の取消")
	o, _ = e.svc.GetOrder(e.ctx, orderID)
	if o.Lines[0].DeliveredMilli != 1000 {
		t.Fatalf("取消後の納品済み数量 = %d", o.Lines[0].DeliveredMilli)
	}
	rep, err := e.svc.SalesReport(e.ctx, sales.ReportFilter{Basis: sales.BasisDelivery, From: "2026-09-01", To: "2026-09-30", GroupBy: "day", Scope: sales.FullReportScope()})
	e.must(err, "集計")
	if rep.Total != 11000 || rep.Count != 1 {
		t.Fatalf("取り消した納品が売上に残っています: %d 円・%d 件", rep.Total, rep.Count)
	}

	// 請求書を作って取りやめる → 同じ納品で請求し直せる
	dl, _ := e.svc.GetDelivery(e.ctx, d1)
	inv1, _, err := e.svc.CreateInvoice(e.ctx, sales.InvoiceInput{CustomerID: e.customer, InvoicedOn: "2026-09-30",
		DeliveryLineIDs: []int64{dl.Lines[0].ID}}, e.admin)
	e.must(err, "請求書 1")
	e.must(e.svc.CancelInvoice(e.ctx, inv1, "宛先の誤り", 0, e.admin), "作成中の請求書の取りやめ")
	inv2, _, err := e.svc.CreateInvoice(e.ctx, sales.InvoiceInput{CustomerID: e.customer, InvoicedOn: "2026-09-30",
		DeliveryLineIDs: []int64{dl.Lines[0].ID}}, e.admin)
	e.must(err, "請求し直し")
	if inv2 == inv1 {
		t.Fatal("取りやめた請求書が再利用されました")
	}
	// DB でも、有効な請求書 2 枚に同じ納品明細が入らないことを確かめる
	var active int
	if err := e.db.Read().QueryRowContext(e.ctx, `
        SELECT COUNT(*) FROM invoice_line il JOIN invoice i ON i.id = il.invoice_id
        WHERE il.delivery_line_id = ? AND i.status <> 'cancelled'`, dl.Lines[0].ID).Scan(&active); err != nil {
		t.Fatal(err)
	}
	if active != 1 {
		t.Fatalf("同じ納品明細が有効な請求書 %d 枚に入っています", active)
	}
}
