package sales_test

import (
	"strings"
	"testing"

	"gyomu/app/internal/approval"
	"gyomu/app/internal/biz"
	"gyomu/app/internal/inventory"
	"gyomu/app/internal/sales"
	"gyomu/app/internal/testfixture"
)

// 返品のあとの品物の扱いと、返還請求書の承認（§7）を、実際の DB で確かめる。

// makeItem は、在庫の品目を 1 つ作り、入庫しておく。
func (e *env) makeItem(name string, onHandMilli int64) int64 {
	e.t.Helper()
	isvc := inventory.NewService(e.db, nil)
	ba := biz.Actor{UserID: e.admin.UserID, LoginID: "admin"}
	id, err := isvc.SaveItem(e.ctx, inventory.ItemInput{Name: name, Unit: "個", UnitCost: 500, IsActive: true}, ba)
	e.must(err, "品目")
	if onHandMilli > 0 {
		_, err = isvc.Move(e.ctx, inventory.MoveInput{ItemID: id, MovedOn: "2026-09-01", Kind: "receive",
			QuantityMilli: onHandMilli}, ba)
		e.must(err, "入庫")
	}
	return id
}

func (e *env) onHand(itemID int64) int64 {
	e.t.Helper()
	isvc := inventory.NewService(e.db, nil)
	it, err := isvc.Item(e.ctx, itemID)
	e.must(err, "品目の数量")
	return it.OnHandMilli
}

// 返還請求書だけでは在庫が動かないこと。良品として戻したときだけ在庫が増え、
// 不良品・廃棄・在庫を動かさない扱いでは増えないこと。同じ処理は二度行えないこと。
func TestCreditNoteDoesNotMoveStockUntilHandled(t *testing.T) {
	e := newEnv(t)
	contactID, staffID := e.setupMasters()
	c := e.issueChain(contactID, staffID)
	item := e.makeItem("フローリング材", 10000)
	before := e.onHand(item)

	var work sales.CreditableLine
	for _, l := range e.creditableLines(c.invoiceID) {
		if l.TaxRate == 8 {
			work = l
		}
	}
	creditID, _, err := e.svc.CreateCreditNote(e.ctx, sales.CreditNoteInput{
		InvoiceID: c.invoiceID, Kind: sales.CreditReturn, CreditedOn: "2026-10-05", Reason: "数量違いのため返品",
		Lines: []sales.CreditNoteLineInput{{InvoiceLineID: work.InvoiceLineID, QuantityMilli: 1000}},
	}, e.admin)
	e.must(err, "返品の返還請求書")

	// 返還請求書だけでは在庫は動かない
	if got := e.onHand(item); got != before {
		t.Fatalf("返還請求書だけで在庫が動きました: %d → %d", before, got)
	}
	plan, err := e.svc.CreditStockPlanFor(e.ctx, creditID)
	e.must(err, "品物の扱いの画面")
	if !plan.NeedsHandling || len(plan.Lines) != 1 || plan.Lines[0].Handled {
		t.Fatalf("品物の扱いを決める画面が出ません: %+v", plan)
	}
	line := plan.Lines[0]

	// 置き場を入れないと断る
	_, _, err = e.svc.ApplyCreditStock(e.ctx, sales.CreditStockInput{CreditNoteID: creditID,
		CreditNoteLineID: line.CreditNoteLineID, Disposition: sales.DispositionToStock, ItemID: item,
		QuantityMilli: 1000, MovedOn: "2026-10-05"}, e.admin)
	if msg := fieldMessage(err, "location"); msg == "" {
		t.Errorf("置き場を確かめずに在庫へ戻せました: %v", err)
	}
	// 品目を選ばないと断る
	_, _, err = e.svc.ApplyCreditStock(e.ctx, sales.CreditStockInput{CreditNoteID: creditID,
		CreditNoteLineID: line.CreditNoteLineID, Disposition: sales.DispositionToStock,
		QuantityMilli: 1000, Location: "A-1", MovedOn: "2026-10-05"}, e.admin)
	if msg := fieldMessage(err, "item_id"); msg == "" {
		t.Errorf("品目を確かめずに在庫へ戻せました: %v", err)
	}

	// 良品として在庫に戻す（品目・数量・置き場・ロットを確かめて記録する）
	stockID, replay, err := e.svc.ApplyCreditStock(e.ctx, sales.CreditStockInput{CreditNoteID: creditID,
		CreditNoteLineID: line.CreditNoteLineID, Disposition: sales.DispositionToStock, ItemID: item,
		QuantityMilli: 1000, Location: "A-1 棚", LotNo: "LOT-2026-09", MovedOn: "2026-10-05",
		ProcessKey: line.ProcessKey}, e.admin)
	e.must(err, "良品として在庫に戻す")
	if replay {
		t.Error("1 回目が「すでに処理済み」になりました")
	}
	if got := e.onHand(item); got != before+1000 {
		t.Fatalf("在庫が戻っていません: %d → %d", before, got)
	}

	// 同じ処理の番号では、二度と在庫が動かない（押し直し・通信のやり直し）
	againID, replay, err := e.svc.ApplyCreditStock(e.ctx, sales.CreditStockInput{CreditNoteID: creditID,
		CreditNoteLineID: line.CreditNoteLineID, Disposition: sales.DispositionToStock, ItemID: item,
		QuantityMilli: 1000, Location: "A-1 棚", MovedOn: "2026-10-05", ProcessKey: line.ProcessKey}, e.admin)
	e.must(err, "同じ処理の番号で、もう一度")
	if !replay || againID != stockID {
		t.Errorf("同じ処理が二度行われました: id=%d replay=%v", againID, replay)
	}
	if got := e.onHand(item); got != before+1000 {
		t.Fatalf("同じ処理で在庫が二重に増えました: %d", got)
	}
	// DB の側でも、同じ処理の番号は 1 回だけ
	if err := e.execErr(`INSERT INTO credit_note_stock (credit_note_id, disposition, reason_kind, quantity_milli,
        location, lot_no, process_key, note, created_at) VALUES (?, 'none', 'other', 0, '', '', ?, '', '2026-10-05T00:00:00Z')`,
		creditID, line.ProcessKey); err == nil || !strings.Contains(err.Error(), "UNIQUE") {
		t.Errorf("同じ処理の番号を DB が受け付けました: %v", err)
	}

	// 扱いが決まると、画面は「決まった」になる
	plan, err = e.svc.CreditStockPlanFor(e.ctx, creditID)
	e.must(err, "品物の扱いの画面（2 回目）")
	if plan.NeedsHandling || !plan.Lines[0].Handled || plan.Lines[0].Record == nil {
		t.Fatalf("扱いが記録されていません: %+v", plan)
	}
	r := plan.Lines[0].Record
	if r.Location != "A-1 棚" || r.LotNo != "LOT-2026-09" || r.StockMoveID == nil || r.QuantityMilli != 1000 {
		t.Errorf("扱いの記録: %+v", r)
	}
}

// 不良品・廃棄・在庫を動かさない扱いでは、使える在庫が増えないこと（記録は残る）。
func TestCreditStockDefectiveAndScrapDoNotIncreaseStock(t *testing.T) {
	e := newEnv(t)
	contactID, staffID := e.setupMasters()
	c := e.issueChain(contactID, staffID)
	item := e.makeItem("スチール棚", 5000)
	before := e.onHand(item)

	var work sales.CreditableLine
	for _, l := range e.creditableLines(c.invoiceID) {
		if l.TaxRate == 8 {
			work = l
		}
	}
	creditID, _, err := e.svc.CreateCreditNote(e.ctx, sales.CreditNoteInput{
		InvoiceID: c.invoiceID, Kind: sales.CreditReturn, CreditedOn: "2026-10-05", Reason: "破損のため返品",
		Lines: []sales.CreditNoteLineInput{{InvoiceLineID: work.InvoiceLineID, QuantityMilli: 1000}},
	}, e.admin)
	e.must(err, "返品の返還請求書")

	for _, tc := range []struct {
		name string
		in   sales.CreditStockInput
	}{
		{"不良品として別の置き場へ", sales.CreditStockInput{Disposition: sales.DispositionToDefective, ItemID: item,
			QuantityMilli: 1000, Location: "不良品置き場", LotNo: "LOT-X", ProcessKey: "t-defective"}},
		{"廃棄", sales.CreditStockInput{Disposition: sales.DispositionScrap, ItemID: item,
			QuantityMilli: 1000, Location: "廃棄置き場", ProcessKey: "t-scrap"}},
		{"金額だけの値引き", sales.CreditStockInput{Disposition: sales.DispositionNone,
			ReasonKind: sales.ReasonMoneyDiscount, ProcessKey: "t-money"}},
		{"役務の取消", sales.CreditStockInput{Disposition: sales.DispositionNone,
			ReasonKind: sales.ReasonServiceCancel, ProcessKey: "t-service"}},
		{"返金だけ", sales.CreditStockInput{Disposition: sales.DispositionNone,
			ReasonKind: sales.ReasonRefundOnly, ProcessKey: "t-refund"}},
	} {
		in := tc.in
		in.CreditNoteID = creditID
		in.MovedOn = "2026-10-06"
		id, _, err := e.svc.ApplyCreditStock(e.ctx, in, e.admin)
		e.must(err, tc.name)
		if id == 0 {
			t.Errorf("%s: 記録が作られていません", tc.name)
		}
		if got := e.onHand(item); got != before {
			t.Errorf("%s: 使える在庫が増えました（%d → %d）", tc.name, before, got)
		}
	}
	// 在庫を動かさない扱いは、理由が要る
	_, _, err = e.svc.ApplyCreditStock(e.ctx, sales.CreditStockInput{CreditNoteID: creditID,
		Disposition: sales.DispositionNone, ProcessKey: "t-noreason"}, e.admin)
	if msg := fieldMessage(err, "reason_kind"); msg == "" {
		t.Errorf("理由を確かめずに受け付けました: %v", err)
	}
	plan, err := e.svc.CreditStockPlanFor(e.ctx, creditID)
	e.must(err, "品物の扱いの画面")
	if len(plan.Records) != 5 {
		t.Errorf("扱いの記録が %d 件です（5 件のはず）", len(plan.Records))
	}
}

// 承認が要る設定では、承認されるまで返還請求書を発行せず（売上も在庫も動かない）、承認で発行されること。
func TestCreditNoteApprovalIssuesOnlyAfterApproval(t *testing.T) {
	e := newEnv(t)
	contactID, staffID := e.setupMasters()
	c := e.issueChain(contactID, staffID)
	testfixture.EnableApprovalTarget(t, e.db, sales.TargetCreditNoteIssue)
	testfixture.Route(t, e.db, sales.TargetCreditNoteIssue, "返還請求書の承認", 100, "",
		testfixture.RouteStep{StepNo: 1, Name: "部長承認", ApproverKind: approval.ApproverUser, ApproverUserID: e.bossID})

	inv, err := e.svc.GetInvoice(e.ctx, c.invoiceID)
	e.must(err, "請求書")
	beforeCredited := inv.CreditedAmount

	var work sales.CreditableLine
	for _, l := range e.creditableLines(c.invoiceID) {
		if l.TaxRate == 10 {
			work = l
		}
	}
	in := sales.CreditNoteInput{
		InvoiceID: c.invoiceID, Kind: sales.CreditDiscount, CreditedOn: "2026-10-05", Reason: "仕上げの不備のため値引き",
		Lines: []sales.CreditNoteLineInput{{InvoiceLineID: work.InvoiceLineID, Amount: 50000}},
	}
	// 承認が要る設定では、そのままは発行できない
	_, _, err = e.svc.CreateCreditNote(e.ctx, in, e.admin)
	e.expectCode(err, sales.CodeApprovalRequired, "承認前の発行")

	reqID, err := e.svc.SubmitCreditNoteRequest(e.ctx, in, "お客様と合意しました", e.admin)
	e.must(err, "承認の申請")
	req, err := e.svc.GetCreditRequest(e.ctx, reqID)
	e.must(err, "申請を読む")
	if req.Status != sales.CreditReqPending || req.Total != 55000 || len(req.Lines) != 1 {
		t.Fatalf("申請: %+v", req)
	}
	// 承認待ちのあいだは、返還請求書も、請求書の残高の変化も無い
	if n := e.count(`SELECT COUNT(*) FROM credit_note WHERE invoice_id = ?`, c.invoiceID); n != 0 {
		t.Fatalf("承認前に返還請求書が %d 件できています", n)
	}
	inv, err = e.svc.GetInvoice(e.ctx, c.invoiceID)
	e.must(err, "請求書（承認待ち）")
	if inv.CreditedAmount != beforeCredited {
		t.Fatalf("承認前に請求書の返還済みの額が動きました: %d → %d", beforeCredited, inv.CreditedAmount)
	}
	rep := e.report(sales.BasisOrder, "2026-10-01", "2026-10-31")
	if rep.Breakdown.CreditDiscountIncluding != 0 {
		t.Fatalf("承認前に売上の集計が動きました: %+v", rep.Breakdown)
	}

	// 承認すると、その場で発行される
	if req.Approval == nil {
		t.Fatal("申請の状況が読めません")
	}
	_, err = e.eng.Act(e.ctx, approval.ActInput{RequestID: req.Approval.RequestID, Action: approval.ActionApprove,
		ActorUserID: e.bossID, Comment: "確認しました"})
	e.must(err, "承認")

	req, err = e.svc.GetCreditRequest(e.ctx, reqID)
	e.must(err, "承認後の申請")
	if req.Status != sales.CreditReqIssued || req.CreditNoteID == nil || req.CreditNo == "" {
		t.Fatalf("承認後の申請: %+v", req)
	}
	cn, err := e.svc.GetCreditNote(e.ctx, *req.CreditNoteID)
	e.must(err, "発行された返還請求書")
	if cn.Total != 55000 || cn.Status != sales.CreditIssued || cn.Frozen == nil {
		t.Fatalf("発行された返還請求書: %+v", cn)
	}
	inv, err = e.svc.GetInvoice(e.ctx, c.invoiceID)
	e.must(err, "請求書（承認後）")
	if inv.CreditedAmount != beforeCredited+55000 {
		t.Errorf("承認後の請求書の返還済みの額: %d", inv.CreditedAmount)
	}
	if rep := e.report(sales.BasisOrder, "2026-10-01", "2026-10-31"); rep.Breakdown.CreditDiscountIncluding != 55000 {
		t.Errorf("承認後の売上の集計: %+v", rep.Breakdown)
	}
}
