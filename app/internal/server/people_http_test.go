package server_test

import (
	"context"
	"fmt"
	"net/http"
	"testing"

	"gyomu/app/internal/modules"
	"gyomu/app/internal/testfixture"
)

// 勤怠・休暇の API で、権限と見てよい範囲がサーバー側で守られることを確かめる。

type peopleHarness struct {
	*harness
	admin, emp, other, boss, viewer *client
	empID, otherID                  int64
}

func newPeopleHarness(t *testing.T) *peopleHarness {
	t.Helper()
	h := newHarness(t)
	h.setup()
	ctx := context.Background()
	for _, m := range []string{modules.Attendance, modules.Leave} {
		if _, err := modules.Enable(ctx, h.db, m, true, nil); err != nil {
			t.Fatalf("モジュール %s を有効にできません: %v", m, err)
		}
	}
	salesDept := testfixture.Department(t, h.db, "D1", "営業部", 0)
	factory := testfixture.Department(t, h.db, "D2", "製造部", 0)
	empID := testfixture.Employee(t, h.db, "E001", "佐藤", "花子", salesDept)
	otherID := testfixture.Employee(t, h.db, "E002", "田中", "太郎", factory)
	bossEmp := testfixture.Employee(t, h.db, "E003", "鈴木", "部長", salesDept)
	viewEmp := testfixture.Employee(t, h.db, "E004", "閲覧", "次郎", salesDept)
	testfixture.User(t, h.db, "emp", "佐藤 花子", empID, "employee")
	testfixture.User(t, h.db, "other", "田中 太郎", otherID, "employee")
	testfixture.User(t, h.db, "boss", "鈴木 部長", bossEmp, "approver")
	testfixture.User(t, h.db, "view", "閲覧 次郎", viewEmp, "viewer")

	ph := &peopleHarness{harness: h, empID: empID, otherID: otherID}
	ph.admin = h.login("admin", adminPassword)
	ph.emp = h.login("emp", testfixture.TestPassword)
	ph.other = h.login("other", testfixture.TestPassword)
	ph.boss = h.login("boss", testfixture.TestPassword)
	ph.viewer = h.login("view", testfixture.TestPassword)
	return ph
}

func TestAttendanceAPIPermissions(t *testing.T) {
	ph := newPeopleHarness(t)

	res := ph.emp.do("POST", "/api/attendance/punch", map[string]any{"kind": "in", "request_key": "http-punch-0001"})
	if res.status != http.StatusOK {
		t.Fatalf("本人が打刻できません: %d %s", res.status, res.errorMessage())
	}
	if res := ph.viewer.do("POST", "/api/attendance/punch", map[string]any{"kind": "in"}); res.status != http.StatusForbidden {
		t.Errorf("閲覧専用が打刻できました: %d", res.status)
	}
	var today struct {
		Linked bool `json:"linked"`
	}
	ph.admin.do("GET", "/api/attendance/today", nil).decode(t, &today)
	if today.Linked {
		t.Error("社員とひも付いていない管理者が、打刻できる状態になっています")
	}
	if res := ph.admin.do("POST", "/api/attendance/punch", map[string]any{"kind": "in"}); errorCode(t, res) != "no_employee" {
		t.Errorf("社員とひも付いていない管理者の打刻: %d %s", res.status, res.errorMessage())
	}

	// 一般社員はほかの人の勤務表を見られない（存在も知らせない）
	if res := ph.emp.do("GET", fmt.Sprintf("/api/attendance/month?employee_id=%d", ph.otherID), nil); res.status != http.StatusNotFound {
		t.Errorf("一般社員がほかの人の勤務表を見られます: %d", res.status)
	}
	// 部門長は自部署の人は見られるが、ほかの部署の人は見られない
	if res := ph.boss.do("GET", fmt.Sprintf("/api/attendance/month?employee_id=%d", ph.empID), nil); res.status != http.StatusOK {
		t.Errorf("部門長が自部署の人の勤務表を見られません: %d %s", res.status, res.errorMessage())
	}
	if res := ph.boss.do("GET", fmt.Sprintf("/api/attendance/month?employee_id=%d", ph.otherID), nil); res.status != http.StatusNotFound {
		t.Errorf("部門長がほかの部署の人の勤務表を見られます: %d", res.status)
	}
	var team struct {
		Rows []struct {
			Employee struct {
				ID int64 `json:"id"`
			} `json:"employee"`
		} `json:"rows"`
	}
	ph.boss.do("GET", "/api/attendance/team", nil).decode(t, &team)
	if len(team.Rows) == 0 {
		t.Error("部門長の一覧に自部署の人が出ていません")
	}
	for _, r := range team.Rows {
		if r.Employee.ID == ph.otherID {
			t.Error("部門長の一覧に、ほかの部署の人が出ています")
		}
	}
	var own struct {
		Rows []struct {
			Employee struct {
				ID int64 `json:"id"`
			} `json:"employee"`
		} `json:"rows"`
	}
	ph.emp.do("GET", "/api/attendance/team", nil).decode(t, &own)
	if len(own.Rows) != 1 || own.Rows[0].Employee.ID != ph.empID {
		t.Errorf("一般社員の一覧に本人以外が出ています: %+v", own.Rows)
	}

	// 一般社員は、直接の修正・締め・設定の変更ができない
	for _, c := range []struct {
		method, path string
		body         any
	}{
		{"POST", "/api/attendance/edit", map[string]any{"employee_id": ph.empID, "work_date": "2026-09-01", "clock_in": "9:00", "clock_out": "18:00", "reason": "x"}},
		{"POST", "/api/attendance/close", map[string]any{"period": "2026-08", "employee_ids": []int64{ph.empID}}},
		{"POST", "/api/attendance/reopen", map[string]any{"period": "2026-08", "employee_id": ph.empID, "reason": "x"}},
		{"PUT", "/api/attendance/settings", map[string]any{}},
		{"PUT", "/api/attendance/calendar", map[string]any{"set": []any{}}},
	} {
		if res := ph.emp.do(c.method, c.path, c.body); res.status != http.StatusForbidden {
			t.Errorf("一般社員の %s %s が拒否されません: %d", c.method, c.path, res.status)
		}
	}

	// 業務の画面に入口がある申請は、件名を自由に書ける汎用の申請 API からは出せない
	res = ph.admin.do("POST", "/api/approvals", map[string]any{"target_type": "attendance_correction", "target_id": 1, "title": "偽の件名"})
	if errorCode(t, res) != "use_module_screen" {
		t.Errorf("汎用の申請 API から勤怠の修正を申請できました: %d %s", res.status, res.errorMessage())
	}
	res = ph.admin.do("POST", "/api/approvals", map[string]any{"target_type": "invoice_cancel", "target_id": 1, "title": "偽の件名"})
	if errorCode(t, res) != "use_module_screen" {
		t.Errorf("汎用の申請 API から請求書の取消を申請できました: %d %s", res.status, res.errorMessage())
	}
}

func TestLeaveAPIPermissions(t *testing.T) {
	ph := newPeopleHarness(t)
	ctx := context.Background()

	var types struct {
		Items []struct {
			ID   int64  `json:"id"`
			Code string `json:"code"`
		} `json:"items"`
	}
	ph.emp.do("GET", "/api/leave/types", nil).decode(t, &types)
	var annual int64
	for _, ty := range types.Items {
		if ty.Code == "annual" {
			annual = ty.ID
		}
	}
	if annual == 0 {
		t.Fatal("年次有給休暇の種類がありません")
	}

	grant := map[string]any{"employee_id": ph.empID, "type_id": annual, "granted_on": "2026-04-01", "days_milli": 10000, "source": "manual"}
	if res := ph.emp.do("POST", "/api/leave/grants", grant); res.status != http.StatusForbidden {
		t.Errorf("一般社員が付与できました: %d", res.status)
	}
	if res := ph.admin.do("POST", "/api/leave/grants", grant); res.status != http.StatusCreated {
		t.Fatalf("管理者が付与できません: %d %s", res.status, res.errorMessage())
	}

	if _, err := ph.db.Write().ExecContext(ctx, `UPDATE approval_target_type SET enabled = 0 WHERE code = 'leave_request'`); err != nil {
		t.Fatal(err)
	}
	req := map[string]any{"type_id": annual, "start_date": "2026-10-05", "end_date": "2026-10-05", "unit": "full", "reason": "", "request_key": "http-leave-0001"}
	var first, second struct {
		ID       int64 `json:"id"`
		Approved bool  `json:"approved"`
	}
	res := ph.emp.do("POST", "/api/leave/requests", req)
	if res.status != http.StatusCreated {
		t.Fatalf("本人が休暇を申請できません: %d %s", res.status, res.errorMessage())
	}
	res.decode(t, &first)
	ph.emp.do("POST", "/api/leave/requests", req).decode(t, &second)
	if !first.Approved || second.ID != first.ID {
		t.Fatalf("再送が別の申請になりました: %+v %+v", first, second)
	}

	if res := ph.other.do("GET", fmt.Sprintf("/api/leave/summary?employee_id=%d", ph.empID), nil); res.status != http.StatusNotFound {
		t.Errorf("ほかの人の休暇を見られます: %d", res.status)
	}
	if res := ph.other.do("POST", fmt.Sprintf("/api/leave/requests/%d/cancel", first.ID), map[string]any{"reason": "いたずら"}); res.status != http.StatusNotFound {
		t.Errorf("ほかの人の休暇を取り消せます: %d", res.status)
	}
	if res := ph.boss.do("POST", fmt.Sprintf("/api/leave/requests/%d/cancel", first.ID), map[string]any{"reason": "部門長"}); res.status != http.StatusForbidden {
		t.Errorf("付与の権限の無い部門長が、ほかの人の休暇を取り消せます: %d", res.status)
	}

	var sum struct {
		Balances []struct {
			TypeCode       string `json:"type_code"`
			RemainingMilli int    `json:"remaining_milli"`
		} `json:"balances"`
	}
	ph.emp.do("GET", "/api/leave/summary", nil).decode(t, &sum)
	found := false
	for _, b := range sum.Balances {
		if b.TypeCode == "annual" {
			found = true
			if b.RemainingMilli != 9000 {
				t.Errorf("残りの日数 = %d（想定 9000）", b.RemainingMilli)
			}
		}
	}
	if !found {
		t.Error("年次有給休暇の残りが返っていません")
	}

	var dash struct {
		People struct {
			Leave          bool `json:"leave"`
			LeaveRemaining int  `json:"leave_remaining_milli"`
		} `json:"people"`
	}
	ph.emp.do("GET", "/api/dashboard", nil).decode(t, &dash)
	if !dash.People.Leave || dash.People.LeaveRemaining != 9000 {
		t.Errorf("ホームの休暇の要点: %+v", dash.People)
	}

	if _, err := modules.Disable(ctx, ph.db, modules.Leave, nil); err != nil {
		t.Fatal(err)
	}
	if res := ph.emp.do("GET", "/api/leave/summary", nil); errorCode(t, res) != "module_disabled" {
		t.Errorf("無効にした機能が使えます: %d", res.status)
	}
}

// 休暇の管理の画面（web の LeaveAdminPage）が欄ごとに読む API の権限。画面は見る人の権限で読む欄を決める
// （leave.request:read の欄だけか、leave.grant:manage の欄も。web の leaveAdminAccess）。ここではサーバー側の区別を確かめる。
func TestLeaveAdminPageEndpointsFollowRoles(t *testing.T) {
	ph := newPeopleHarness(t)
	viewPaths := []string{"/api/leave/mandatory", "/api/leave/overview", "/api/leave/requests?status=pending&per_page=100", "/api/leave/types?all=1"}
	managePaths := []string{"/api/leave/proposals", "/api/leave/ledger/export"}

	for name, c := range map[string]*client{"部門長（承認者）": ph.boss, "一般社員": ph.emp, "閲覧専用": ph.viewer} {
		for _, p := range viewPaths {
			if res := c.do("GET", p, nil); res.status != http.StatusOK {
				t.Errorf("%s が %s を読めません: %d %s", name, p, res.status, res.errorMessage())
			}
		}
		for _, p := range managePaths {
			if res := c.do("GET", p, nil); res.status != http.StatusForbidden {
				t.Errorf("%s が付与の権限の要る %s を読めます: %d", name, p, res.status)
			}
		}
	}
	for _, p := range append(viewPaths, managePaths...) {
		if res := ph.admin.do("GET", p, nil); res.status != http.StatusOK {
			t.Errorf("管理者が %s を読めません: %d %s", p, res.status, res.errorMessage())
		}
	}

	// 付与の権限が要る書き込み（画面では、付与の権限の無い人にはボタンを出さない）
	for _, w := range []struct {
		method, path string
		body         any
	}{
		{"POST", "/api/leave/types", map[string]any{"name": "夏季休暇", "paid": true, "allow_half": true, "is_active": true}},
		{"PUT", fmt.Sprintf("/api/leave/work-pattern/%d", ph.empID), map[string]any{"weekly_days": 5, "weekly_minutes": 2400}},
		{"POST", "/api/leave/grants", map[string]any{"employee_id": ph.empID, "type_id": 1, "granted_on": "2026-04-01", "days_milli": 10000, "source": "manual"}},
	} {
		if res := ph.boss.do(w.method, w.path, w.body); res.status != http.StatusForbidden {
			t.Errorf("部門長（承認者）が %s %s を使えます: %d", w.method, w.path, res.status)
		}
	}
}
