package server_test

// 画面の案内の試験。
//   - 申請の画面の近くの「承認する人が未設定です」は、承認が必要で使えるルートが無い手続きだけ
//     （承認が不要な手続き・ルートがある手続き・会社で使っていない機能の手続きには出さない）

import (
	"context"
	"net/http"
	"testing"

	"gyomu/app/internal/approval"
	"gyomu/app/internal/modules"
	"gyomu/app/internal/testfixture"
)

func TestApprovalReadinessFollowsSettings(t *testing.T) {
	h := newHarness(t)
	h.setup()
	if _, err := modules.Enable(context.Background(), h.db, "leave", true, nil); err != nil {
		t.Fatal(err)
	}
	admin := h.login("admin", adminPassword)
	dept := testfixture.Department(t, h.db, "SALES", "営業部", 0)
	approverID := testfixture.User(t, h.db, "app1", "承認花子", testfixture.Employee(t, h.db, "S002", "承認", "花子", dept), "approver")
	staff := h.userWithRole("staff1", "employee", dept)

	type item struct {
		Code       string `json:"code"`
		Required   bool   `json:"required"`
		HasRoute   bool   `json:"has_route"`
		NeedsRoute bool   `json:"needs_route"`
	}
	state := func(c *client, code string) (it item, found, canConfigure bool) {
		t.Helper()
		var d struct {
			Items        []item `json:"items"`
			CanConfigure bool   `json:"can_configure"`
		}
		res := c.do("GET", "/api/approval-readiness", nil)
		if res.status != http.StatusOK {
			t.Fatalf("承認の準備の状態を読めません: %d %s", res.status, res.errorMessage())
		}
		res.decode(t, &d)
		for _, x := range d.Items {
			if x.Code == code {
				return x, true, d.CanConfigure
			}
		}
		return item{}, false, d.CanConfigure
	}

	// 1) 初期の設定: 休暇申請は承認が必要で、ルートが無い → 未設定と知らせる（承認を不要には変えない）
	if it, found, can := state(staff, "leave_request"); !found || !it.Required || it.HasRoute || !it.NeedsRoute || can {
		t.Errorf("ルートの無い休暇申請（一般社員）: %+v 見つかった %v 設定できる %v", it, found, can)
	}
	if _, _, can := state(admin, "leave_request"); !can {
		t.Error("管理者に、承認設定を変えられると返りません")
	}
	// 会社で使っていない機能の手続きは返さない（経費は使っていない）
	if _, found, _ := state(staff, "expense_request"); found {
		t.Error("会社で使っていない機能の手続きを返しています")
	}

	// 2) ルートを作ると、未設定ではない
	mustStatus(t, admin.do("POST", "/api/approval-routes", map[string]any{
		"target_type": "leave_request", "name": "休暇の承認", "priority": 10, "condition_json": "",
		"steps": []map[string]any{{"approver_kind": approval.ApproverUser, "approver_user_id": approverID}},
	}), http.StatusCreated, "休暇申請のルートを作る")
	if it, _, _ := state(staff, "leave_request"); !it.Required || !it.HasRoute || it.NeedsRoute {
		t.Errorf("ルートを作った後の休暇申請: %+v", it)
	}

	// 3) 承認を不要にすると、未設定とは知らせない
	mustStatus(t, admin.do("PATCH", "/api/approval-targets/leave_request", map[string]any{"enabled": false}),
		http.StatusOK, "休暇申請の承認を不要にする")
	if it, _, _ := state(staff, "leave_request"); it.Required || it.NeedsRoute {
		t.Errorf("承認を不要にした後の休暇申請: %+v", it)
	}
}
