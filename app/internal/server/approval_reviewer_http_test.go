package server_test

import (
	"context"
	"fmt"
	"net/http"
	"testing"

	"gyomu/app/internal/approval"
	"gyomu/app/internal/modules"
	"gyomu/app/internal/testfixture"
)

// 名指しの承認者は、自分の見られる範囲の外（ほかの部署）の人の申請でも、承認のために中身（勤怠の修正・休暇・経費と領収書）を
// 見られる（申請・承認の画面の「〜を確かめる」から開けるように）。承認を頼まれていない人は、同じ部署の承認者でも見られない。
// 見るだけで、直す・精算するなどの操作は、これまでどおり見られる範囲の人だけ（精算のボタンも出さない）。
func TestNamedApproverOutsideScopeCanReviewTheRecord(t *testing.T) {
	p := newClockPeople(t, jst(2025, 9, 15, 10, 0, 0))
	ctx := context.Background()
	if _, err := modules.Enable(ctx, p.db, modules.Expense, true, nil); err != nil {
		t.Fatal(err)
	}
	// ほかの部署（製造部）の承認者 2 人。1 人（高橋）だけを名指しの承認者にする
	dept2 := testfixture.Department(t, p.db, "D2", "製造部", 0)
	revEmp := testfixture.Employee(t, p.db, "E101", "高橋", "課長", dept2)
	revUser := testfixture.User(t, p.db, "rev", "高橋 課長", revEmp, "approver")
	othEmp := testfixture.Employee(t, p.db, "E102", "田中", "課長", dept2)
	testfixture.User(t, p.db, "oth", "田中 課長", othEmp, "approver")
	rev := p.login("rev", testfixture.TestPassword)
	oth := p.login("oth", testfixture.TestPassword)
	for _, target := range []string{"attendance_correction", "leave_request", "expense_request"} {
		testfixture.Route(t, p.db, target, "製造部の課長の承認", 100, "",
			testfixture.RouteStep{StepNo: 1, ApproverKind: approval.ApproverUser, ApproverUserID: revUser})
	}

	// 営業部の佐藤さんの申請 3 つ（勤怠の修正・休暇・経費）
	corr := createdID(t, p.emp.do("POST", "/api/attendance/corrections", map[string]any{
		"work_date": "2025-09-12", "clock_in": "9:00", "clock_out": "18:00", "reason": "退勤を押し忘れたため", "request_key": "rev-corr-0001"}), "勤怠の修正の申請")
	setHiredOn(t, p.admin, p.empID, "2025-03-15")
	annual := annualTypeID(t, p.admin)
	p.grantAnnual(annual, p.empID, "2025-09-15", 10000)
	leaveID := createdID(t, p.requestLeave(annual, "2025-09-18", "2025-09-18", "rev-leave-0001"), "休暇の申請")
	exp := createdID(t, p.emp.do("POST", "/api/expenses", map[string]any{
		"title": "出張の交通費", "lines": []map[string]any{
			{"spent_on": "2025-09-12", "category": "transport", "description": "電車", "amount": 1200, "tax_rate": 10},
		},
	}), "経費")
	mustStatus(t, p.emp.do("POST", fmt.Sprintf("/api/expenses/%d/submit", exp), map[string]any{}), http.StatusOK, "経費の申請")

	paths := map[string]string{
		"勤怠の修正":  fmt.Sprintf("/api/attendance/corrections/%d", corr),
		"休暇の申請":  fmt.Sprintf("/api/leave/requests/%d", leaveID),
		"経費":     fmt.Sprintf("/api/expenses/%d", exp),
		"経費の領収書": fmt.Sprintf("/api/attachments?owner_type=expense_claim&owner_id=%d", exp),
	}
	for name, path := range paths {
		if res := rev.do("GET", path, nil); res.status != http.StatusOK {
			t.Errorf("名指しの承認者が%sを見られません: %d %s", name, res.status, res.errorMessage())
		}
		if res := oth.do("GET", path, nil); res.status != http.StatusNotFound {
			t.Errorf("承認を頼まれていない承認者が%sを見られます: %d", name, res.status)
		}
	}

	// 見るだけ: 精算のボタンは出さず、直すことはできない
	var detail struct {
		Can map[string]bool `json:"can"`
	}
	rev.do("GET", paths["経費"], nil).decode(t, &detail)
	if detail.Can["settle"] || detail.Can["edit"] {
		t.Errorf("名指しの承認者に、変える操作のボタンが出ています: %+v", detail.Can)
	}
	if res := rev.do("PUT", paths["経費"], map[string]any{"title": "書き換え", "lines": []map[string]any{}}); res.status != http.StatusNotFound {
		t.Errorf("名指しの承認者が、見られる範囲の外の経費を直せました: %d", res.status)
	}
}
