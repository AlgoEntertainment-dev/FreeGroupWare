package server_test

// 全体の模擬試験で見つかった不具合の、回帰の試験。

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"gyomu/app/internal/approval"
	"gyomu/app/internal/modules"
	"gyomu/app/internal/rbac"
	"gyomu/app/internal/testfixture"
)

// §6-1 「申請した人の上長」の段で、申請した本人がその部署でただ 1 人の承認者のとき（課長が自分の経費を出すなど）は、
// 本人を除いて上の部署の承認者へたどる。上に誰もいない（会社のいちばん上の人）ときは、500 ではなく、承認の設定を見直す案内（422）で断る。
func TestManagerStepSkipsTheRequesterAndClimbsToTheParentDepartment(t *testing.T) {
	h := newHarness(t)
	h.setup()
	if _, err := modules.Enable(context.Background(), h.db, modules.Expense, true, nil); err != nil {
		t.Fatal(err)
	}
	mfg := testfixture.Department(t, h.db, "MFG", "製造部", 0)
	mfg1 := testfixture.Department(t, h.db, "MFG1", "製造一課", mfg)
	testfixture.User(t, h.db, "bucho", "製造 部長", testfixture.Employee(t, h.db, "E301", "製造", "部長", mfg), "approver")
	testfixture.User(t, h.db, "kacho", "製造 課長", testfixture.Employee(t, h.db, "E302", "製造", "課長", mfg1), "approver")
	testfixture.EnableApprovalTarget(t, h.db, "expense_request")
	testfixture.Route(t, h.db, "expense_request", "上長の承認", 100, "",
		testfixture.RouteStep{StepNo: 1, Name: "上長", ApproverKind: approval.ApproverManager, RequiredApprovals: 1})

	submit := func(c *client, title string) response {
		t.Helper()
		id := createdID(t, c.do("POST", "/api/expenses", map[string]any{
			"title": title, "lines": []map[string]any{
				{"spent_on": todayPlus(-1), "category": "transport", "description": "電車", "amount": 1200, "tax_rate": 10},
			},
		}), "経費")
		return c.do("POST", fmt.Sprintf("/api/expenses/%d/submit", id), map[string]any{})
	}
	assigned := func(login string) int {
		return countRows(t, h.db, `SELECT COUNT(*) FROM approval_assignee aa JOIN app_user u ON u.id = aa.user_id WHERE u.login_id = ?`, login)
	}

	// 課長（製造一課のただ 1 人の承認者）の申請は、上の製造部の部長に承認を頼む。課長本人は承認者にならない
	mustStatus(t, submit(h.login("kacho", testfixture.TestPassword), "課長の出張の交通費"), http.StatusOK, "課長の経費の申請")
	if n := assigned("bucho"); n != 1 {
		t.Errorf("課長の申請の承認を、上の部署の部長に頼んでいません（部長への依頼 %d 件）", n)
	}
	if n := assigned("kacho"); n != 0 {
		t.Errorf("課長が自分の申請の承認者になっています（%d 件）", n)
	}

	// いちばん上の部署の部長には上長がいない。500 ではなく、承認の設定を見直す案内で断る
	res := submit(h.login("bucho", testfixture.TestPassword), "部長の出張の交通費")
	if res.status != http.StatusUnprocessableEntity || !strings.Contains(res.errorMessage(), "承認できる人が見つかりません") {
		t.Fatalf("上長のいない人の申請: %d %s（422 と、承認できる人が見つからない案内のはず）", res.status, res.errorMessage())
	}
}

// §6-3 ユーザーと役割の管理を任された人（管理者ではない役割）は、自分が持っていない権限を、自分にも・ほかの人にも・役割にも付けられない
// （自分や人を「役割の設定を引き継ぐ」に戻して、役割の権限を付けることも含む）。管理者の役割の人は、すべてを任された人として、
// 自分で絞った機能も元に戻せる（TestAdminCanLimitOwnAccessButKeepsManagement）。
func TestDelegatedManagerCannotGrantWhatTheyDoNotHave(t *testing.T) {
	h := newHarness(t)
	h.setup()
	for _, m := range []string{modules.Quote, modules.Sales} {
		if _, err := modules.Enable(context.Background(), h.db, m, true, nil); err != nil {
			t.Fatal(err)
		}
	}
	admin := h.login("admin", adminPassword)
	delegateID := testfixture.User(t, h.db, "delegate", "総務 任され", 0, "employee")
	empID := testfixture.User(t, h.db, "emp2", "一般 二郎", 0, "employee")
	// 一般社員の役割の人に、ユーザーと役割と権限の管理だけを任せる
	mustStatus(t, putAccess(t, admin, delegateID, "individual", map[string]string{"users": "read", "roles": "read"},
		rbac.PermUserUpdate, rbac.PermRoleUpdate), http.StatusOK, "ユーザーと役割の管理を任せる")
	delegate := h.login("delegate", testfixture.TestPassword)

	refused := func(res response, what string) {
		t.Helper()
		if res.status != http.StatusUnprocessableEntity || !strings.Contains(res.errorMessage(), "持っていない権限") {
			t.Errorf("%s: 断られませんでした（または別の理由）: %d %s", what, res.status, res.errorMessage())
		}
	}
	refused(putAccess(t, delegate, delegateID, "individual", map[string]string{"users": "read", "roles": "read", "quote": "write"},
		rbac.PermUserUpdate, rbac.PermRoleUpdate), "任された人が、自分に見積を付ける")
	refused(putAccess(t, delegate, delegateID, "role", nil), "任された人が、自分を「役割の設定を引き継ぐ」に戻して役割の権限を付ける")
	refused(putAccess(t, delegate, empID, "individual", map[string]string{"invoice": "write"}, "sales.invoice:issue"),
		"任された人が、自分に無い請求書の権限をほかの人に付ける")

	// 役割を通して付けることもできない
	var roles struct {
		Items []struct {
			ID          int64             `json:"id"`
			Code        string            `json:"code"`
			Permissions map[string]string `json:"permissions"`
		} `json:"items"`
	}
	delegate.do("GET", "/api/roles", nil).decode(t, &roles)
	found := false
	for _, r := range roles.Items {
		if r.Code != "employee" {
			continue
		}
		found = true
		r.Permissions["sales.invoice:issue"] = "all"
		refused(delegate.do("PUT", fmt.Sprintf("/api/roles/%d/permissions", r.ID), map[string]any{"permissions": r.Permissions}),
			"任された人が、一般社員の役割に自分に無い権限を足す")
	}
	if !found {
		t.Fatal("一般社員の役割が見つかりません")
	}

	// 管理者は、これまでどおり設定できる（任された人を役割の設定に戻す）
	mustStatus(t, putAccess(t, admin, delegateID, "role", nil), http.StatusOK, "管理者が、任された人を役割の設定に戻す")
}

// §6-4 取り消していない納品に使われた受注の明細は、単価・税率を変えられない（納品・請求書と受注の金額が食い違わないように）。
// 納品に使われていない明細は、これまでどおり変えられる。
func TestDeliveredOrderLinePriceCannotChange(t *testing.T) {
	sh := newSalesHarness(t)
	orderID := scopeID(t, sh.admin.do("POST", "/api/orders", map[string]any{
		"customer_id": sh.customerID, "subject": "部品の納入", "ordered_on": "2026-09-01", "due_on": "2026-09-30",
		"lines": []map[string]any{
			{"item_name": "部品A", "quantity": "2", "unit": "個", "unit_price": "1000", "tax_rate": 10},
			{"item_name": "部品B", "quantity": "1", "unit": "個", "unit_price": "5000", "tax_rate": 10},
		}}), "受注の登録")
	path := fmt.Sprintf("/api/orders/%d", orderID)
	type line struct {
		ID            int64  `json:"id"`
		ItemName      string `json:"item_name"`
		QuantityMilli int64  `json:"quantity_milli"`
		Unit          string `json:"unit"`
		TaxRate       int    `json:"tax_rate"`
	}
	read := func() []line {
		t.Helper()
		var o struct {
			Lines []line `json:"lines"`
		}
		sh.admin.do("GET", path, nil).decode(t, &o)
		if len(o.Lines) != 2 {
			t.Fatalf("受注の明細: %+v", o.Lines)
		}
		return o.Lines
	}
	// 部品A だけ 1 個納品する
	scopeID(t, sh.admin.do("POST", "/api/deliveries", map[string]any{"order_id": orderID, "delivered_on": "2026-09-05",
		"lines": []map[string]any{{"order_line_id": read()[0].ID, "quantity": "1"}}}), "納品の登録")

	put := func(priceA, priceB int) response {
		t.Helper()
		body := []map[string]any{}
		for i, l := range read() {
			price := priceA
			if i == 1 {
				price = priceB
			}
			body = append(body, map[string]any{"id": l.ID, "item_name": l.ItemName, "quantity": fmt.Sprint(l.QuantityMilli / 1000),
				"unit": l.Unit, "unit_price": fmt.Sprint(price), "tax_rate": l.TaxRate})
		}
		return sh.admin.do("PUT", path, map[string]any{"customer_id": sh.customerID, "subject": "部品の納入",
			"ordered_on": "2026-09-01", "due_on": "2026-09-30", "lines": body, "version": docVersion(t, sh.admin, path)})
	}
	// 納品に使われていない部品B の単価は変えられる
	mustStatus(t, put(1000, 6000), http.StatusOK, "納品に使われていない明細の単価の変更")
	// 納品に使われた部品A の単価は変えられない
	res := put(1200, 6000)
	if res.status != http.StatusConflict || !strings.Contains(res.errorMessage(), "単価・税率は変えられません") {
		t.Fatalf("納品に使われた明細の単価を変えられました（または別の断り方）: %d %s", res.status, res.errorMessage())
	}
}

// §6-2 販売の伝票の添付は、付けた本人でも、伝票を直せなくなったら（承認の申請中など）外せず、一覧も「外せる」と言わない。
// 作成中のあいだは付けた本人が外せる。削除の権限のある管理者は、これまでどおり外せる。
func TestUploaderCannotRemoveSalesAttachmentAfterSubmitting(t *testing.T) {
	sh := newSalesHarness(t)
	testfixture.EnableApprovalTarget(t, sh.db, "quote_confirm")
	testfixture.Route(t, sh.db, "quote_confirm", "見積承認", 100, "",
		testfixture.RouteStep{StepNo: 1, Name: "部長承認", ApproverKind: approval.ApproverUser, ApproverUserID: sh.bossID})
	id := sh.createQuote(sh.emp)
	canDelete := func(c *client) map[int64]bool {
		t.Helper()
		var l struct {
			Items []struct {
				ID        int64 `json:"id"`
				CanDelete bool  `json:"can_delete"`
			} `json:"items"`
		}
		c.do("GET", fmt.Sprintf("/api/attachments?owner_type=quote&owner_id=%d", id), nil).decode(t, &l)
		out := map[int64]bool{}
		for _, it := range l.Items {
			out[it.ID] = it.CanDelete
		}
		return out
	}

	// 作成中のあいだは、付けた本人が外せる
	first := createdID(t, sh.emp.upload("quote", id, "図面.pdf", []byte("%PDF-1.4 test")), "添付")
	if !canDelete(sh.emp)[first] {
		t.Error("作成中の見積なのに、付けた本人に「外せる」と言っていません")
	}
	mustStatus(t, sh.emp.do("DELETE", fmt.Sprintf("/api/attachments/%d", first), nil), http.StatusOK, "作成中の見積から、付けた本人が外す")

	// 承認を申請したら、付けた本人でも外せない
	second := createdID(t, sh.emp.upload("quote", id, "図面2.pdf", []byte("%PDF-1.4 test")), "添付 2")
	mustStatus(t, sh.emp.do("POST", fmt.Sprintf("/api/quotes/%d/submit", id), map[string]any{"comment": "お願いします"}), http.StatusOK, "見積の承認の申請")
	if res := sh.emp.do("DELETE", fmt.Sprintf("/api/attachments/%d", second), nil); res.status != http.StatusConflict {
		t.Errorf("承認の申請中の見積から、付けた本人が外せました: %d %s", res.status, res.errorMessage())
	}
	if canDelete(sh.emp)[second] {
		t.Error("承認の申請中の見積なのに、付けた本人に「外せる」と言っています")
	}
	// 削除の権限のある管理者は外せる（これまでどおり）
	mustStatus(t, sh.admin.do("DELETE", fmt.Sprintf("/api/attachments/%d", second), nil), http.StatusOK, "管理者が申請中の見積の添付を外す")
}
