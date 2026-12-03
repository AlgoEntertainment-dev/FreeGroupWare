package sales_test

import (
	"strings"
	"testing"

	"gyomu/app/internal/sales"
	"gyomu/app/internal/salesscope"
)

// 領収書を、実際の DB で確かめる。

// 一部入金・複数回の入金それぞれに領収書を出せること。同じ入金に 2 通目は出せず、
// 取り消してから作り直せること。発行の時点で内容が固定されること。
func TestReceiptPerPaymentAndReissue(t *testing.T) {
	e := newEnv(t)
	contactID, staffID := e.setupMasters()
	c := e.issueChain(contactID, staffID)

	// 1 回目（一部入金 200,000 円）
	first, _, err := e.svc.CreatePayment(e.ctx, sales.PaymentInput{CustomerID: e.customer, PaidOn: "2026-10-05",
		Amount: 200000, Method: "transfer",
		Allocations: []sales.AllocationInput{{InvoiceID: c.invoiceID, Amount: 200000}}}, e.admin)
	e.must(err, "一部入金")

	id, _, err := e.svc.IssueReceipt(e.ctx, sales.ReceiptInput{PaymentID: first, IssuedOn: "2026-10-05"}, e.admin)
	e.must(err, "領収書を発行")
	r, err := e.svc.GetReceipt(e.ctx, id)
	e.must(err, "領収書を読む")
	if r.Amount != 200000 || r.Status != sales.ReceiptIssued || r.PaidOn != "2026-10-05" {
		t.Fatalf("領収書: %+v", r)
	}
	if !strings.Contains(r.Purpose, "請求書") {
		t.Errorf("但し書きの初期値に請求書の番号がありません: %q", r.Purpose)
	}
	if r.StampNotice == "" || !strings.Contains(r.StampNotice, "収入印紙") {
		t.Errorf("5 万円以上の領収書に、印紙の注意がありません: %q", r.StampNotice)
	}
	if len(r.Allocations) != 1 || r.Allocations[0].Amount != 200000 {
		t.Fatalf("充当した請求書: %+v", r.Allocations)
	}
	if r.Frozen == nil || r.Frozen.State != sales.SnapshotBasisIssue || r.Frozen.Print == nil {
		t.Fatalf("発行の時点で固定されていません: %+v", r.Frozen)
	}
	p := r.Frozen.Print
	if p.Title != "領収書" || p.Total != 200000 || len(p.Totals) != 1 || p.Totals[0].Label != "領収金額（税込）" {
		t.Fatalf("帳票: %s 合計=%d 合計欄=%+v", p.Title, p.Total, p.Totals)
	}
	// 領収書は適格請求書ではない（登録番号を載せず、断り書きを入れる）
	if p.Issuer.RegNo != "" {
		t.Errorf("領収書に登録番号が載っています: %q", p.Issuer.RegNo)
	}
	if !strings.Contains(p.Footer, "適格請求書") {
		t.Errorf("インボイスではないことの断り書きがありません: %q", p.Footer)
	}
	extra := map[string]string{}
	for _, f := range p.Extra {
		extra[f.Label] = f.Value
	}
	if extra["但し書き"] == "" || extra["対象の請求書"] == "" {
		t.Fatalf("帳票の補足: %+v", extra)
	}

	// 同じ入金に 2 通目は出せない
	_, _, err = e.svc.IssueReceipt(e.ctx, sales.ReceiptInput{PaymentID: first, IssuedOn: "2026-10-06"}, e.admin)
	e.expectCode(err, sales.CodeReceiptExists, "同じ入金への 2 通目")

	// 取り消すと、同じ入金で作り直せる（前の領収書との関連が残る）
	e.must(e.svc.CancelReceipt(e.ctx, id, "宛名の誤り", r.Version, e.admin), "領収書を取り消す")
	again, _, err := e.svc.IssueReceipt(e.ctx, sales.ReceiptInput{PaymentID: first, IssuedOn: "2026-10-06",
		AddressedTo: "株式会社サンプル商事 御中", Purpose: "工事代金として"}, e.admin)
	e.must(err, "領収書を作り直す")
	r2, err := e.svc.GetReceipt(e.ctx, again)
	e.must(err, "作り直した領収書を読む")
	if r2.ReissueOfNo != r.ReceiptNo || r2.ReceiptNo == r.ReceiptNo {
		t.Fatalf("作り直した領収書: %+v", r2)
	}
	if r2.Frozen.Print.Recipient.Name != "株式会社サンプル商事 御中" {
		t.Errorf("宛名が写っていません: %q", r2.Frozen.Print.Recipient.Name)
	}
	if n := e.count(`SELECT COUNT(*) FROM sales_document_link WHERE from_type = 'receipt' AND relation = 'reissues'
        AND from_id = ? AND to_id = ?`, again, id); n != 1 {
		t.Errorf("作り直しの関連が残っていません（%d 件）", n)
	}
	cancelled, err := e.svc.GetReceipt(e.ctx, id)
	e.must(err, "取り消した領収書を読む")
	if cancelled.Status != sales.ReceiptCancelled || cancelled.Frozen.Print.Stamp != "取消" {
		t.Fatalf("取り消した領収書: %s %q", cancelled.Status, cancelled.Frozen.Print.Stamp)
	}

	// 2 回目の入金（残り）にも、別の領収書を出せる
	second, _, err := e.svc.CreatePayment(e.ctx, sales.PaymentInput{CustomerID: e.customer, PaidOn: "2026-10-31",
		Amount: 341333, Method: "transfer",
		Allocations: []sales.AllocationInput{{InvoiceID: c.invoiceID, Amount: 341333}}}, e.admin)
	e.must(err, "残りの入金")
	third, _, err := e.svc.IssueReceipt(e.ctx, sales.ReceiptInput{PaymentID: second, IssuedOn: "2026-10-31"}, e.admin)
	e.must(err, "2 回目の領収書")
	r3, err := e.svc.GetReceipt(e.ctx, third)
	e.must(err, "2 回目の領収書を読む")
	if r3.Amount != 341333 {
		t.Fatalf("2 回目の領収金額: %d", r3.Amount)
	}

	// 入金の一覧に、発行した領収書が並ぶ
	list, _, err := e.svc.ListPayments(e.ctx, sales.PaymentFilter{Access: salesscope.Full(), InvoiceAccess: salesscope.Full()})
	e.must(err, "入金の一覧")
	got := map[int64]int{}
	for _, p := range list {
		got[p.ID] = len(p.Receipts)
		if p.ID == second && (p.IssuedReceipt() == nil || p.IssuedReceipt().ReceiptNo != r3.ReceiptNo) {
			t.Errorf("入金の一覧に、取り消していない領収書が出ません: %+v", p.Receipts)
		}
	}
	if got[first] != 2 || got[second] != 1 {
		t.Errorf("入金ごとの領収書の数: %+v", got)
	}

	// 発行した帳票は、DB でも消せない・ごみ箱にも入れられない
	if err := e.execErr(`DELETE FROM receipt WHERE id = ?`, third); err == nil ||
		!strings.Contains(err.Error(), "issued_document_retained") {
		t.Errorf("領収書を消せました: %v", err)
	}
	if err := e.execErr(`UPDATE receipt SET deleted_at = '2026-11-01T00:00:00Z' WHERE id = ?`, third); err == nil ||
		!strings.Contains(err.Error(), "issued_document_retained") {
		t.Errorf("領収書をごみ箱へ入れられました: %v", err)
	}
}

// 取り消した入金・0 円の入金には発行できず、発行日は入金日より前にできないこと。
func TestReceiptRefusesCancelledPayment(t *testing.T) {
	e := newEnv(t)
	contactID, staffID := e.setupMasters()
	c := e.issueChain(contactID, staffID)
	id, _, err := e.svc.CreatePayment(e.ctx, sales.PaymentInput{CustomerID: e.customer, PaidOn: "2026-10-05",
		Amount: 100000, Method: "cash",
		Allocations: []sales.AllocationInput{{InvoiceID: c.invoiceID, Amount: 100000}}}, e.admin)
	e.must(err, "入金")

	_, _, err = e.svc.IssueReceipt(e.ctx, sales.ReceiptInput{PaymentID: id, IssuedOn: "2026-10-04"}, e.admin)
	if msg := fieldMessage(err, "issued_on"); !strings.Contains(msg, "入金日") {
		t.Errorf("入金日より前の発行日を受け付けました: %v", err)
	}
	e.must(e.svc.CancelPayment(e.ctx, id, "誤りのため", e.admin), "入金を取り消す")
	_, _, err = e.svc.IssueReceipt(e.ctx, sales.ReceiptInput{PaymentID: id, IssuedOn: "2026-10-06"}, e.admin)
	e.expectCode(err, sales.CodeInvalidState, "取り消した入金の領収書")
}
