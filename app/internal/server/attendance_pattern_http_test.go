package server_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
)

// 勤務の型（社員ごとの勤務の設定）の API で、見てよい範囲が守られることを確かめる（R-25）。
//
//   - 本人（範囲が「自分」）: 自分に使われている型は見られる。ほかの人の分は「見つかりません」
//   - 部門長（範囲が「部署」）: 自部署の人の分は見られる。ほかの部署の人の分は見られない。型の設定は変えられない
//   - 管理者（勤怠の設定の権限・全社）: 型を作り、割り当て、シフトを入れられる

type patternView struct {
	View struct {
		Employee struct {
			ID int64 `json:"id"`
		} `json:"employee"`
		Schedule string `json:"schedule"`
		Source   string `json:"source"`
		Chain    []struct {
			Level   string `json:"level"`
			Applied bool   `json:"applied"`
		} `json:"chain"`
	} `json:"view"`
	IsSelf bool `json:"is_self"`
}

func TestAttendancePatternAPIScopes(t *testing.T) {
	ph := newPeopleHarness(t)

	// 本人は、自分に使われている勤務の型と出どころを見られる
	var own patternView
	res := ph.emp.do("GET", "/api/attendance/pattern", nil)
	if res.status != http.StatusOK {
		t.Fatalf("本人が自分の勤務の型を見られません: %d %s", res.status, res.errorMessage())
	}
	res.decode(t, &own)
	if !own.IsSelf || own.View.Employee.ID != ph.empID || own.View.Schedule == "" || own.View.Source == "" || len(own.View.Chain) != 4 {
		t.Fatalf("本人の勤務の型: %+v", own)
	}
	if res := ph.emp.do("GET", fmt.Sprintf("/api/attendance/pattern?employee_id=%d", ph.otherID), nil); res.status != http.StatusNotFound {
		t.Errorf("一般社員がほかの人の勤務の型を見られます: %d", res.status)
	}
	if res := ph.boss.do("GET", fmt.Sprintf("/api/attendance/pattern?employee_id=%d", ph.empID), nil); res.status != http.StatusOK {
		t.Errorf("部門長が自部署の人の勤務の型を見られません: %d %s", res.status, res.errorMessage())
	}
	if res := ph.boss.do("GET", fmt.Sprintf("/api/attendance/pattern?employee_id=%d", ph.otherID), nil); res.status != http.StatusNotFound {
		t.Errorf("部門長がほかの部署の人の勤務の型を見られます: %d", res.status)
	}

	// 型の設定・シフト・設定の変更の反映は、勤怠の設定の権限（既定では管理者だけ）
	for _, c := range []struct {
		method, path string
		body         any
	}{
		{"GET", "/api/attendance/patterns", nil},
		{"POST", "/api/attendance/patterns", map[string]any{"name": "試し"}},
		{"POST", "/api/attendance/pattern-assignments", map[string]any{"level": "company"}},
		{"GET", fmt.Sprintf("/api/attendance/shifts?employee_id=%d", ph.empID), nil},
		{"PUT", "/api/attendance/shifts", map[string]any{"employee_id": ph.empID}},
		{"GET", "/api/attendance/pending", nil},
		{"POST", "/api/attendance/pending/apply", map[string]any{}},
	} {
		for who, cl := range map[string]*client{"一般社員": ph.emp, "部門長": ph.boss} {
			if res := cl.do(c.method, c.path, c.body); res.status != http.StatusForbidden {
				t.Errorf("%sの %s %s が拒否されません: %d", who, c.method, c.path, res.status)
			}
		}
	}

	// 管理者が型を作って社員に割り当てると、その人の画面に出る
	var created struct {
		ID int64 `json:"id"`
	}
	res = ph.admin.do("POST", "/api/attendance/patterns", map[string]any{
		"name": "パート（午後）", "work_start": "13:00", "work_end": "17:00", "break_minutes": 0, "auto_break": true,
		"work_weekdays": []int{1, 2, 3, 4, 5}, "legal_holiday_weekday": 0, "use_company_calendar": true,
		"effective_from": "2026-01-01",
	})
	if res.status != http.StatusCreated {
		t.Fatalf("勤務の型を作れません: %d %s", res.status, res.errorMessage())
	}
	res.decode(t, &created)
	if res := ph.admin.do("POST", "/api/attendance/pattern-assignments", map[string]any{
		"level": "employee", "employee_id": ph.empID, "pattern_id": created.ID, "effective_from": "2026-01-01",
	}); res.status != http.StatusCreated {
		t.Fatalf("社員に割り当てられません: %d %s", res.status, res.errorMessage())
	}
	// **日付を決めて確かめる。**この型は月〜金なので、日付を指定しないと
	// 試験を回した日が土日のとき「休み（所定の休日）」になって落ちる
	// （2026-09-26(土) に実際に落ちた）。2026/9/30 は水曜日。
	ph.emp.do("GET", "/api/attendance/pattern?date=2026-09-30", nil).decode(t, &own)
	if own.View.Schedule != "13:00〜17:00" || !strings.Contains(own.View.Source, "社員個別") {
		t.Fatalf("割り当てたあとの本人の勤務の型（水曜日）: %+v", own.View)
	}
	// 土曜日は、同じ型でも休みになる
	var sat patternView
	ph.emp.do("GET", "/api/attendance/pattern?date=2026-09-26", nil).decode(t, &sat)
	if sat.View.Schedule != "休み（所定の休日）" || !strings.Contains(sat.View.Source, "社員個別") {
		t.Fatalf("割り当てたあとの本人の勤務の型（土曜日）: %+v", sat.View)
	}
	var month struct {
		Month struct {
			Patterns []struct {
				PatternName string `json:"pattern_name"`
				Source      string `json:"source"`
			} `json:"patterns"`
		} `json:"month"`
	}
	ph.emp.do("GET", "/api/attendance/month", nil).decode(t, &month)
	if len(month.Month.Patterns) == 0 || month.Month.Patterns[0].PatternName != "パート（午後）" {
		t.Fatalf("本人の勤務表に、使っている型が出ていません: %+v", month.Month.Patterns)
	}
	if res := ph.admin.do("PUT", "/api/attendance/shifts", map[string]any{
		"employee_id": ph.empID, "set": []map[string]any{{"date": "2027-03-01", "kind": "off"}},
	}); res.status != http.StatusOK {
		t.Fatalf("管理者がシフトを入れられません: %d %s", res.status, res.errorMessage())
	}
	var shifts struct {
		View struct {
			Days []struct {
				Date  string `json:"date"`
				Shift *struct {
					Kind string `json:"kind"`
				} `json:"shift"`
			} `json:"days"`
		} `json:"view"`
	}
	ph.admin.do("GET", fmt.Sprintf("/api/attendance/shifts?employee_id=%d&period=2027-03", ph.empID), nil).decode(t, &shifts)
	found := false
	for _, d := range shifts.View.Days {
		if d.Date == "2027-03-01" && d.Shift != nil && d.Shift.Kind == "off" {
			found = true
		}
	}
	if !found {
		t.Fatalf("入れたシフトが出ていません: %+v", shifts.View.Days)
	}
}
