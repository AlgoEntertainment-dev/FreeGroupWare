package sales

import "testing"

func findAction(actions []Action, key string) (Action, bool) {
	for _, a := range actions {
		if a.Key == key {
			return a, true
		}
	}
	return Action{}, false
}

// 承認待ちで申請が分からないときは、押しても何も起きないボタンにせず、押せない理由を出す。
func TestOpenApprovalWithoutRequestIsDisabledWithReason(t *testing.T) {
	a, ok := findAction(quoteActions(Quote{Status: QuotePending}), "open_approval")
	if !ok {
		t.Fatal("「承認の状況を見る」がありません")
	}
	if !a.Disabled || a.Link != "" || a.Hint == "" {
		t.Errorf("申請が分からないときの形: %+v", a)
	}

	a, _ = findAction(quoteActions(Quote{Status: QuotePending, Approval: &ApprovalSummary{RequestID: 7}}), "open_approval")
	if a.Disabled || a.Link != "/approvals/7" {
		t.Errorf("申請が分かるときの形: %+v", a)
	}

	a, _ = findAction(invoiceActions(Invoice{Status: InvoicePending}), "open_approval")
	if !a.Disabled || a.Link != "" {
		t.Errorf("請求書の発行の承認待ち（申請が分からない）: %+v", a)
	}
}

// 開けない申請への「承認の状況を見る」は、押せない理由つきに替える（ほかの操作はそのまま）。
func TestHideApprovalLink(t *testing.T) {
	in := quoteActions(Quote{Status: QuotePending, Approval: &ApprovalSummary{RequestID: 7}})
	out := HideApprovalLink(in, QuoteApprovalAfter)
	if len(out) != len(in) {
		t.Fatalf("操作の数が変わりました: %d → %d", len(in), len(out))
	}
	a, _ := findAction(out, "open_approval")
	if !a.Disabled || a.Link != "" {
		t.Errorf("隠したあとの形: %+v", a)
	}
	if _, ok := findAction(out, "pdf"); !ok {
		t.Error("ほかの操作（PDF）が消えました")
	}
	// 元の並びは書き換えない
	if b, _ := findAction(in, "open_approval"); b.Link != "/approvals/7" {
		t.Errorf("元の操作が書き換わりました: %+v", b)
	}
}

// 完了した受注には「内容を直す」を出さない（直す画面でも断られる行き止まりのため）。
func TestClosedOrderHasNoEdit(t *testing.T) {
	if _, ok := findAction(orderActions(Order{Status: OrderClosed}), "edit"); ok {
		t.Error("完了した受注に「内容を直す」があります")
	}
	if _, ok := findAction(orderActions(Order{Status: OrderDelivered}), "edit"); !ok {
		t.Error("納品完了の受注に「内容を直す」がありません")
	}
}
