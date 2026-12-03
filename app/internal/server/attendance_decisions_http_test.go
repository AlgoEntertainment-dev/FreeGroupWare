package server_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
)

// 2026-09-16 の決めを HTTP で確かめる。
//
//   - 未確認の日（打刻も休暇も欠勤の登録も無い出勤日）は締めを止め、まとめて片づける口がある
//   - 締めの解除・締め直しは、権限に加えて直前の再認証（パスワードの確認）と理由が要る
//   - 勤怠の設定で始業・終業・休憩・休日を変えようとすると、機械で分かる印と行き先を返す

// apiError は応答の error（code・fields）。
type apiError struct {
	Error struct {
		Code    string            `json:"code"`
		Message string            `json:"message"`
		Remedy  string            `json:"remedy"`
		Fields  map[string]string `json:"fields"`
	} `json:"error"`
}

type unconfirmedResp struct {
	Count int `json:"count"`
	Days  []struct {
		Employee struct {
			ID int64 `json:"id"`
		} `json:"employee"`
		Date string `json:"date"`
	} `json:"days"`
	Kinds []struct {
		Kind string `json:"kind"`
	} `json:"kinds"`
}

type closeResp struct {
	Closed                 []string `json:"closed"`
	Reclosed               []string `json:"reclosed"`
	ResendNeeded           []string `json:"resend_needed"`
	AccountingResendNeeded []string `json:"accounting_resend_needed"`
	Skipped                []struct {
		Name    string   `json:"name"`
		Reasons []string `json:"reasons"`
	} `json:"skipped"`
}

// freshAuthFor は、そのログインで再認証する（5 分のあいだ、強い操作ができる）。
func freshAuthFor(t *testing.T, c *client, password string) {
	t.Helper()
	if res := c.do("POST", "/api/auth/reauth", map[string]any{"password": password}); res.status != http.StatusOK {
		t.Fatalf("再認証できません: %d %s", res.status, res.errorMessage())
	}
}

// markAll は、その月の未確認の日をまとめて片づける。
func markAll(t *testing.T, ph *peopleHarness, period, kind, reason string) unconfirmedResp {
	t.Helper()
	var un unconfirmedResp
	ph.admin.do("GET", "/api/attendance/unconfirmed?period="+period, nil).decode(t, &un)
	if un.Count == 0 {
		return un
	}
	days := make([]map[string]any, len(un.Days))
	for i, d := range un.Days {
		days[i] = map[string]any{"employee_id": d.Employee.ID, "date": d.Date}
	}
	res := ph.admin.do("POST", "/api/attendance/unconfirmed/mark", map[string]any{"kind": kind, "reason": reason, "days": days})
	if res.status != http.StatusOK {
		t.Fatalf("未確認の日を片づけられません: %d %s", res.status, res.errorMessage())
	}
	return un
}

func TestAttendanceUnconfirmedAndRecloseOverHTTP(t *testing.T) {
	ph := newPeopleHarness(t)
	day, period := lastMonthWeekday()

	edit := map[string]any{"employee_id": ph.empID, "work_date": day, "clock_in": "9:00", "clock_out": "18:00", "reason": "試験のための入力"}
	if res := ph.admin.do("POST", "/api/attendance/edit", edit); res.status != http.StatusOK {
		t.Fatalf("修正できません: %d %s", res.status, res.errorMessage())
	}

	// 1) 未確認の日があるうちは締められない
	var un unconfirmedResp
	ph.admin.do("GET", "/api/attendance/unconfirmed?period="+period, nil).decode(t, &un)
	if un.Count == 0 || len(un.Kinds) != 3 {
		t.Fatalf("未確認の日の画面: %+v", un)
	}
	var cr closeResp
	ph.admin.do("POST", "/api/attendance/close", map[string]any{"period": period, "employee_ids": []int64{ph.empID}}).decode(t, &cr)
	if len(cr.Closed) != 0 || len(cr.Skipped) != 1 || !strings.Contains(strings.Join(cr.Skipped[0].Reasons, ""), "未確認の日") {
		t.Fatalf("未確認の日があるのに締められました: %+v", cr)
	}
	// 理由なしでは片づけられない
	bad := ph.admin.do("POST", "/api/attendance/unconfirmed/mark", map[string]any{
		"kind": "absent", "reason": "  ", "days": []map[string]any{{"employee_id": ph.empID, "date": un.Days[0].Date}}})
	if bad.status != http.StatusUnprocessableEntity {
		t.Fatalf("理由なしで片づけられました: %d %s", bad.status, bad.errorMessage())
	}
	// 勤怠を直せない人（閲覧専用）は片づけられない
	if res := ph.viewer.do("GET", "/api/attendance/unconfirmed?period="+period, nil); res.status != http.StatusForbidden {
		t.Fatalf("閲覧専用が未確認の日を見られました: %d", res.status)
	}

	markAll(t, ph, period, "confirmed", "本人へ確認済み（打刻の押し忘れ）")

	// 2) 片づけたら締められる
	ph.admin.do("POST", "/api/attendance/close", map[string]any{"period": period, "employee_ids": []int64{ph.empID}}).decode(t, &cr)
	if len(cr.Closed) != 1 {
		t.Fatalf("締められません: %+v", cr)
	}

	// 3) 締めの解除は、権限があっても直前の再認証が要る
	reopen := map[string]any{"period": period, "employee_id": ph.empID, "reason": "打刻の誤りが見つかったため"}
	res := ph.admin.do("POST", "/api/attendance/reopen", reopen)
	var ae apiError
	res.decode(t, &ae)
	if res.status != http.StatusForbidden || ae.Error.Code != "reauth_required" {
		t.Fatalf("再認証なしで締めを解除できました: %d %s", res.status, res.errorMessage())
	}
	if res := ph.boss.do("POST", "/api/attendance/reopen", reopen); res.status != http.StatusForbidden {
		t.Fatalf("権限のない人が締めを解除できました: %d", res.status)
	}
	freshAuthFor(t, ph.admin, adminPassword)
	if res := ph.admin.do("POST", "/api/attendance/reopen", reopen); res.status != http.StatusOK {
		t.Fatalf("再認証したのに締めを解除できません: %d %s", res.status, res.errorMessage())
	}

	// 4) 締め直しは、理由が必須。別のログイン（再認証していない）からはできない
	edit["clock_out"] = "20:00"
	if res := ph.admin.do("POST", "/api/attendance/edit", edit); res.status != http.StatusOK {
		t.Fatalf("解除したあとに直せません: %d %s", res.status, res.errorMessage())
	}
	other := ph.login("admin", adminPassword)
	res = other.do("POST", "/api/attendance/close", map[string]any{
		"period": period, "employee_ids": []int64{ph.empID}, "reclose_reason": "打刻の誤りを直したため"})
	res.decode(t, &ae)
	if res.status != http.StatusForbidden || ae.Error.Code != "reauth_required" {
		t.Fatalf("再認証していないログインから締め直せました: %d %s", res.status, res.errorMessage())
	}
	ph.admin.do("POST", "/api/attendance/close", map[string]any{"period": period, "employee_ids": []int64{ph.empID}}).decode(t, &cr)
	if len(cr.Closed) != 0 || len(cr.Skipped) != 1 || !strings.Contains(strings.Join(cr.Skipped[0].Reasons, ""), "理由") {
		t.Fatalf("理由なしで締め直せました: %+v", cr)
	}
	ph.admin.do("POST", "/api/attendance/close", map[string]any{
		"period": period, "employee_ids": []int64{ph.empID}, "reclose_reason": "打刻の誤りを直したため"}).decode(t, &cr)
	if len(cr.Reclosed) != 1 {
		t.Fatalf("締め直せません: %+v", cr)
	}
	// 締め直しの理由が記録に残る
	var diff struct {
		View struct {
			RecloseNote string `json:"reclose_note"`
			Events      []struct {
				Kind   string `json:"kind"`
				Reason string `json:"reason"`
			} `json:"events"`
		} `json:"view"`
		CanReclose bool `json:"can_reclose"`
	}
	ph.admin.do("GET", fmt.Sprintf("/api/attendance/close/diff?employee_id=%d&period=%s", ph.empID, period), nil).decode(t, &diff)
	if !diff.CanReclose || !strings.Contains(diff.View.RecloseNote, "再認証") {
		t.Fatalf("締め直しの説明: %+v", diff.View)
	}
	last := diff.View.Events[len(diff.View.Events)-1]
	if last.Kind != "reclose" || last.Reason != "打刻の誤りを直したため" {
		t.Fatalf("締め直しの記録: %+v", diff.View.Events)
	}
	// 締めた月の未確認の印は変えられない
	res = ph.admin.do("POST", "/api/attendance/unconfirmed/mark", map[string]any{
		"kind": "absent", "reason": "締めた月を変えようとした", "days": []map[string]any{{"employee_id": ph.empID, "date": un.Days[0].Date}}})
	if res.status != http.StatusOK || !strings.Contains(string(res.body), "締めた月") {
		t.Fatalf("締めた月の印を変えられました: %d %s", res.status, string(res.body))
	}
}

// 勤怠の設定で始業・終業・休憩・休日を変えようとすると、機械で分かる印と行き先を返し、
// 自動の移行の前と後を設定の画面で見せる。
func TestAttendanceSettingsMovedToWorkPatternsOverHTTP(t *testing.T) {
	ph := newPeopleHarness(t)
	var st struct {
		View struct {
			Settings  map[string]any `json:"settings"`
			Migration struct {
				Done       bool   `json:"done"`
				Where      string `json:"where"`
				WhereLabel string `json:"where_label"`
				Rows       []struct {
					Label  string `json:"label"`
					Before string `json:"before"`
					After  string `json:"after"`
				} `json:"rows"`
			} `json:"migration"`
			Rounding struct {
				Any      bool   `json:"any"`
				NotAdded string `json:"not_added"`
			} `json:"rounding"`
		} `json:"view"`
	}
	ph.admin.do("GET", "/api/attendance/settings", nil).decode(t, &st)
	if !st.View.Migration.Done || len(st.View.Migration.Rows) < 6 || st.View.Migration.Where != "/attendance/patterns" {
		t.Fatalf("移行の前と後がありません: %+v", st.View.Migration)
	}
	labels := map[string]bool{}
	for _, r := range st.View.Migration.Rows {
		labels[r.Label] = true
	}
	for _, want := range []string{"始業", "終業", "休憩", "休日の曜日"} {
		if !labels[want] {
			t.Errorf("移行の一覧に「%s」がありません: %+v", want, st.View.Migration.Rows)
		}
	}
	// 既定では丸めを使っていない
	if st.View.Rounding.Any || st.View.Rounding.NotAdded == "" {
		t.Errorf("丸めの既定: %+v", st.View.Rounding)
	}

	body := st.View.Settings
	body["work_start"] = "10:00"
	res := ph.admin.do("PUT", "/api/attendance/settings", body)
	var ae apiError
	res.decode(t, &ae)
	if res.status != http.StatusUnprocessableEntity || ae.Error.Code != "moved_to_work_patterns" {
		t.Fatalf("移した項目の応答: %d %s", res.status, res.errorMessage())
	}
	if ae.Error.Fields["moved_to"] != "/attendance/patterns" || ae.Error.Fields["work_start"] == "" {
		t.Fatalf("行き先と項目ごとの説明: %+v", ae.Error.Fields)
	}
	if !strings.Contains(ae.Error.Remedy, "勤務の型") {
		t.Fatalf("対処の説明: %q", ae.Error.Remedy)
	}
}
