package server_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
)

// ---------------------------------------------------------------------------
// 勤怠の日付の境目（月末・締日・日と月をまたぐ勤務・うるう日）をテスト用の時計と API で確かめる。
//
// 打刻はすべてサーバーの時計（テスト用の時計）で記録する。業務の DB の日時は書き換えない。データは架空のもの。
// 勤怠の既定の設定: 9:00〜18:00・休憩 60 分（6 時間を超える日は自動で差し引く）・土日休み・締日は月末（31）。
// ---------------------------------------------------------------------------

type attStatus struct {
	WorkDate string `json:"work_date"`
	State    string `json:"state"`
	ClockIn  string `json:"clock_in"`
	ClockOut string `json:"clock_out"`
	Now      string `json:"now"`
}

type attDay struct {
	Date            string `json:"date"`
	HasRecord       bool   `json:"has_record"`
	ClockIn         string `json:"clock_in"`
	ClockOut        string `json:"clock_out"`
	BreakMinutes    int    `json:"break_minutes"`
	WorkMinutes     int    `json:"work_minutes"`
	OvertimeMinutes int    `json:"overtime_minutes"`
	NightMinutes    int    `json:"night_minutes"`
}

type attPeriod struct {
	Label string `json:"label"`
	From  string `json:"from"`
	To    string `json:"to"`
}

type attMonth struct {
	Period   attPeriod `json:"period"`
	Today    string    `json:"today"`
	Status   string    `json:"status"`
	ClosedAt string    `json:"closed_at"`
	Days     []attDay  `json:"days"`
	Summary  struct {
		WorkDays     int `json:"work_days"`
		WorkMinutes  int `json:"work_minutes"`
		NightMinutes int `json:"night_minutes"`
	} `json:"summary"`
}

func (m attMonth) day(t *testing.T, date string) attDay {
	t.Helper()
	for _, d := range m.Days {
		if d.Date == date {
			return d
		}
	}
	t.Fatalf("勤務表（%s）に %s がありません", m.Period.Label, date)
	return attDay{}
}

type closeOutcome struct {
	Closed  []string `json:"closed"`
	Skipped []struct {
		Name    string   `json:"name"`
		Reasons []string `json:"reasons"`
	} `json:"skipped"`
}

func (c closeOutcome) reasons() string {
	var all []string
	for _, s := range c.Skipped {
		all = append(all, s.Reasons...)
	}
	return strings.Join(all, " / ")
}

// punchAt は時計を at に合わせてから、社員（c・empID）が打刻する。時刻は送らない（サーバーの時計で決まる）。
func (p *clockPeople) punchAt(c *client, empID int64, at time.Time, kind string) attStatus {
	p.t.Helper()
	p.clk.Set(at)
	key := fmt.Sprintf("clk-%d-%s-%s", empID, strings.ReplaceAll(kind, "_", "-"), at.In(time.UTC).Format("200601021504"))
	res := c.do("POST", "/api/attendance/punch", map[string]any{"kind": kind, "request_key": key})
	if res.status != http.StatusOK {
		p.t.Fatalf("%s の打刻（%s）: %d %s", at.Format("1/2 15:04"), kind, res.status, res.errorMessage())
	}
	var out struct {
		Status attStatus `json:"status"`
	}
	res.decode(p.t, &out)
	return out.Status
}

// todayOf は、いまの打刻の状態（サーバーの時計で決まる勤務日）を返す。
func todayOf(t *testing.T, c *client) attStatus {
	t.Helper()
	res := c.do("GET", "/api/attendance/today", nil)
	mustStatus(t, res, http.StatusOK, "打刻の状態")
	var out struct {
		Status attStatus `json:"status"`
	}
	res.decode(t, &out)
	return out.Status
}

// monthOf は勤務表（1 人・1 か月）を返す。period は YYYY-MM か、その日を含む月を開く YYYY-MM-DD。
func monthOf(t *testing.T, c *client, empID int64, period string) attMonth {
	t.Helper()
	res := c.do("GET", fmt.Sprintf("/api/attendance/month?employee_id=%d&period=%s", empID, period), nil)
	if res.status != http.StatusOK {
		t.Fatalf("勤務表（%s）: %d %s", period, res.status, res.errorMessage())
	}
	var out struct {
		Month attMonth `json:"month"`
	}
	res.decode(t, &out)
	return out.Month
}

// closeMonth は管理者が月を締める（締められない人は理由つきで飛ばされる）。
// resolveUnconfirmed は、その月の未確認の日（打刻も休暇も欠勤の登録も無い出勤日）を
// 「確認済み」にして片づける（締められるようにする）。
func (p *clockPeople) resolveUnconfirmed(period string) {
	p.t.Helper()
	var un struct {
		Days []struct {
			Employee struct {
				ID int64 `json:"id"`
			} `json:"employee"`
			Date string `json:"date"`
		} `json:"days"`
	}
	p.admin.do("GET", "/api/attendance/unconfirmed?period="+period, nil).decode(p.t, &un)
	if len(un.Days) == 0 {
		return
	}
	days := make([]map[string]any, len(un.Days))
	for i, d := range un.Days {
		days[i] = map[string]any{"employee_id": d.Employee.ID, "date": d.Date}
	}
	res := p.admin.do("POST", "/api/attendance/unconfirmed/mark",
		map[string]any{"kind": "confirmed", "reason": "試験のため確認済みにしました", "days": days})
	if res.status != http.StatusOK {
		p.t.Fatalf("未確認の日を片づけられません（%s）: %d %s", period, res.status, res.errorMessage())
	}
}

func (p *clockPeople) closeMonth(period string, empIDs ...int64) closeOutcome {
	p.t.Helper()
	p.resolveUnconfirmed(period)
	res := p.admin.do("POST", "/api/attendance/close", map[string]any{"period": period, "employee_ids": empIDs})
	if res.status != http.StatusOK {
		p.t.Fatalf("月の締め（%s）: %d %s", period, res.status, res.errorMessage())
	}
	var out closeOutcome
	res.decode(p.t, &out)
	return out
}

// attendanceSettings は勤怠の会社の設定（画面と同じく、読んだものを変えて PUT する）。
func (p *clockPeople) attendanceSettings() map[string]any {
	p.t.Helper()
	var st struct {
		View struct {
			Settings map[string]any `json:"settings"`
		} `json:"view"`
	}
	p.admin.do("GET", "/api/attendance/settings", nil).decode(p.t, &st)
	return st.View.Settings
}

// setClosingDay は勤怠の会社の設定の締日を変える（締めた月が無いうちに）。
func (p *clockPeople) setClosingDay(day int) {
	p.t.Helper()
	body := p.attendanceSettings()
	body["closing_day"] = day
	mustStatus(p.t, p.admin.do("PUT", "/api/attendance/settings", body), http.StatusOK, "締日の変更")
}

// 月末締め（既定）: 月の最後の日の 23:59 の退勤はその月の勤務。締められるのは翌日の 0:00 から（23:59:59 は不可）。
// 翌日の出勤は次の月に入り、締めた月は変わらない。締めた月の修正は申請できない。
func TestClockAttendanceMonthEndWithMonthEndClosing(t *testing.T) {
	// 2026-09-30 は水曜（所定の出勤日）
	p := newClockPeople(t, jst(2026, 9, 30, 8, 30, 0))
	p.route("attendance_correction")

	if st := p.punchAt(p.emp, p.empID, jst(2026, 9, 30, 9, 0, 0), "in"); st.WorkDate != "2026-09-30" || st.ClockIn != "09:00" {
		t.Fatalf("9/30 の出勤: %+v", st)
	}
	if st := p.punchAt(p.emp, p.empID, jst(2026, 9, 30, 23, 59, 0), "out"); st.WorkDate != "2026-09-30" || st.ClockOut != "23:59" || st.State != "done" {
		t.Fatalf("9/30 23:59 の退勤: %+v", st)
	}
	m := monthOf(t, p.emp, p.empID, "2026-09")
	if m.Period != (attPeriod{"2026-09", "2026-09-01", "2026-09-30"}) || len(m.Days) != 30 || m.Today != "2026-09-30" {
		t.Fatalf("9 月の勤務表: %+v（%d 日・今日 %s）", m.Period, len(m.Days), m.Today)
	}
	// 9:00〜23:59（14 時間 59 分）: 休憩 60 分を差し引いて 839 分。深夜は 22:00〜23:59 の 119 分。時間外は 8 時間を超えた 359 分
	if d := m.day(t, "2026-09-30"); d.ClockIn != "09:00" || d.ClockOut != "23:59" || d.BreakMinutes != 60 ||
		d.WorkMinutes != 839 || d.NightMinutes != 119 || d.OvertimeMinutes != 359 {
		t.Fatalf("9/30 の勤務: %+v", d)
	}

	// 月の最後の 1 秒（9/30 23:59:59）: 期間が終わっていないので締められない
	p.clk.Set(jst(2026, 9, 30, 23, 59, 59))
	if r := p.closeMonth("2026-09", p.empID); len(r.Closed) != 0 || !strings.Contains(r.reasons(), "期間がまだ終わっていません（9/30(水) まで）") {
		t.Fatalf("月の最後の 1 秒に締められました: %+v", r)
	}
	// 日付が変わった瞬間（10/1 0:00:00）: 締められる。締めた時刻はサーバーの時計
	p.clk.Set(jst(2026, 10, 1, 0, 0, 0))
	if r := p.closeMonth("2026-09", p.empID); len(r.Closed) != 1 || len(r.Skipped) != 0 {
		t.Fatalf("10/1 0:00 に締められません: %+v", r)
	}
	if m := monthOf(t, p.admin, p.empID, "2026-09"); m.Status != "closed" || m.ClosedAt != "2026-09-30T15:00:00Z" || m.Today != "2026-10-01" {
		t.Fatalf("締めたあとの 9 月: status=%s closed_at=%s today=%s", m.Status, m.ClosedAt, m.Today)
	}

	// 翌日の出勤は 10 月の勤務。締めた 9 月には入らない
	if st := p.punchAt(p.emp, p.empID, jst(2026, 10, 1, 9, 0, 0), "in"); st.WorkDate != "2026-10-01" || st.State != "working" {
		t.Fatalf("10/1 の出勤: %+v", st)
	}
	m10 := monthOf(t, p.emp, p.empID, "2026-10")
	if m10.Period != (attPeriod{"2026-10", "2026-10-01", "2026-10-31"}) {
		t.Fatalf("10 月の期間: %+v", m10.Period)
	}
	if d := m10.day(t, "2026-10-01"); !d.HasRecord || d.ClockIn != "09:00" || d.ClockOut != "" {
		t.Fatalf("10/1 の勤務: %+v", d)
	}
	if got := dbString(t, p.harness, `SELECT period FROM attendance_day WHERE employee_id = ? AND work_date = '2026-10-01'`, p.empID); got != "2026-10" {
		t.Fatalf("10/1 の勤務の月 = %s", got)
	}
	// 締めた月（9/30）の修正は申請できない
	res := p.emp.do("POST", "/api/attendance/corrections", map[string]any{
		"work_date": "2026-09-30", "clock_in": "9:00", "clock_out": "18:00", "reason": "締めたあとに気づいたため", "request_key": "clock-corr-closed-0001"})
	if res.status < 400 || errorCode(t, res) != "month_closed" {
		t.Fatalf("締めた月の修正の申請: %d %s", res.status, res.body)
	}
}

// 日と月をまたぐ夜勤（11/30 22:00〜12/1 5:00）: 勤務日は出勤した 11/30（11 月分）で、退勤は「翌05:00」。
// 12/1 0:30（勤務中）は、11 月の期間は終わっていても退勤が無いので締められない。退勤のあとは締められる。
func TestClockAttendanceOvernightShiftAcrossMonthEnd(t *testing.T) {
	// 2026-11-30 は月曜
	p := newClockPeople(t, jst(2026, 11, 30, 21, 0, 0))
	p.punchAt(p.emp, p.empID, jst(2026, 11, 30, 22, 0, 0), "in")

	p.clk.Set(jst(2026, 12, 1, 0, 30, 0))
	if st := todayOf(t, p.emp); st.WorkDate != "2026-11-30" || st.State != "working" || st.ClockIn != "22:00" {
		t.Fatalf("日付が変わったあとの勤務中の状態: %+v", st)
	}
	r := p.closeMonth("2026-11", p.empID)
	if len(r.Closed) != 0 || !strings.Contains(r.reasons(), "退勤の打刻が無い日があります（11/30(月)）") ||
		strings.Contains(r.reasons(), "期間がまだ終わっていません") {
		t.Fatalf("夜勤の途中の締め: %+v", r)
	}

	// 退勤のあとの打刻の画面は、新しい日（12/1）の「出勤前」になる（その日の次の勤務を始められるように）。
	// 終えた夜勤は 11/30 の勤務として勤務表に入る
	if st := p.punchAt(p.emp, p.empID, jst(2026, 12, 1, 5, 0, 0), "out"); st.WorkDate != "2026-12-01" || st.State != "before" || st.Now != "2026-11-30T20:00:00Z" {
		t.Fatalf("翌 5:00 の退勤のあとの状態: %+v", st)
	}
	// 7 時間の勤務: 6 時間を超えるので休憩 60 分を差し引く。深夜以外の時間が無いため、休憩は深夜の時間から引き、深夜も 360 分
	m := monthOf(t, p.emp, p.empID, "2026-11")
	if d := m.day(t, "2026-11-30"); d.ClockIn != "22:00" || d.ClockOut != "翌05:00" || d.BreakMinutes != 60 || d.WorkMinutes != 360 || d.NightMinutes != 360 {
		t.Fatalf("11/30 の夜勤: %+v", d)
	}
	if m.Summary.WorkMinutes != 360 || m.Summary.NightMinutes != 360 || m.Summary.WorkDays != 1 {
		t.Fatalf("11 月の集計: %+v", m.Summary)
	}
	if d := monthOf(t, p.emp, p.empID, "2026-12").day(t, "2026-12-01"); d.HasRecord {
		t.Fatalf("12/1 に夜勤の記録が入っています: %+v", d)
	}
	// 退勤の打刻の時刻は 12/1 5:00（UTC では 11/30 20:00）で、勤務日は 11/30
	if got := dbString(t, p.harness, `SELECT work_date || ' ' || punched_at FROM attendance_punch WHERE employee_id = ? AND kind = 'out'`, p.empID); got != "2026-11-30 2026-11-30T20:00:00Z" {
		t.Fatalf("退勤の打刻の記録 = %s", got)
	}
	if r := p.closeMonth("2026-11", p.empID); len(r.Closed) != 1 {
		t.Fatalf("退勤のあとに締められません: %+v", r)
	}
	// 締めたあとも、12/1 の夜の出勤は 12 月の勤務として記録できる
	if st := p.punchAt(p.emp, p.empID, jst(2026, 12, 1, 22, 0, 0), "in"); st.WorkDate != "2026-12-01" {
		t.Fatalf("12/1 の夜の出勤: %+v", st)
	}
	if got := dbString(t, p.harness, `SELECT period FROM attendance_day WHERE employee_id = ? AND work_date = '2026-12-01'`, p.empID); got != "2026-12" {
		t.Fatalf("12/1 の勤務の月 = %s", got)
	}
}

// 20 日締め（勤怠の会社の設定）: 「2026-10」は 9/21〜10/20、「2026-11」は 10/21〜11/20。
// 締日の夜（10/20 22:00〜10/21 5:00）の勤務は、締日をまたいでも 10 月分。10/21 の日勤は 11 月分。
// 締められるのは締日の翌日の 0:00 から。締めた月があると締日は変えられない。
func TestClockAttendanceTwentiethClosingDay(t *testing.T) {
	// 2026-10-20 は火曜
	p := newClockPeople(t, jst(2026, 10, 20, 8, 0, 0))
	p.setClosingDay(20)

	p.punchAt(p.emp, p.empID, jst(2026, 10, 20, 22, 0, 0), "in")
	p.clk.Set(jst(2026, 10, 20, 23, 59, 0))
	r := p.closeMonth("2026-10", p.empID)
	if len(r.Closed) != 0 || !strings.Contains(r.reasons(), "期間がまだ終わっていません（10/20(火) まで）") ||
		!strings.Contains(r.reasons(), "退勤の打刻が無い日があります（10/20(火)）") {
		t.Fatalf("締日の夜の締め: %+v", r)
	}
	if st := p.punchAt(p.emp, p.empID, jst(2026, 10, 21, 5, 0, 0), "out"); st.WorkDate != "2026-10-21" || st.State != "before" {
		t.Fatalf("締日をまたいだ退勤のあとの状態（新しい日の出勤前のはず）: %+v", st)
	}
	// 部長は 10/21 に日勤（11 月分）
	p.punchAt(p.boss, p.bossEmpID, jst(2026, 10, 21, 9, 0, 0), "in")
	p.punchAt(p.boss, p.bossEmpID, jst(2026, 10, 21, 18, 0, 0), "out")

	m10 := monthOf(t, p.admin, p.empID, "2026-10")
	if m10.Period != (attPeriod{"2026-10", "2026-09-21", "2026-10-20"}) || len(m10.Days) != 30 {
		t.Fatalf("20 日締めの 10 月の期間: %+v（%d 日）", m10.Period, len(m10.Days))
	}
	if d := m10.Days[len(m10.Days)-1]; d.Date != "2026-10-20" || d.ClockIn != "22:00" || d.ClockOut != "翌05:00" ||
		d.WorkMinutes != 360 || d.NightMinutes != 360 {
		t.Fatalf("締日の夜の勤務: %+v", d)
	}
	m11 := monthOf(t, p.admin, p.bossEmpID, "2026-11")
	if m11.Period != (attPeriod{"2026-11", "2026-10-21", "2026-11-20"}) {
		t.Fatalf("20 日締めの 11 月の期間: %+v", m11.Period)
	}
	if d := m11.Days[0]; d.Date != "2026-10-21" || d.ClockIn != "09:00" || d.ClockOut != "18:00" || d.WorkMinutes != 480 {
		t.Fatalf("10/21 の日勤: %+v", d)
	}
	// 日付で開くと、その日を含む締めの月になる（10/21 → 2026-11、10/20 → 2026-10）
	if got := monthOf(t, p.admin, p.bossEmpID, "2026-10-21").Period.Label; got != "2026-11" {
		t.Fatalf("10/21 を含む月 = %s", got)
	}
	if got := monthOf(t, p.admin, p.empID, "2026-10-20").Period.Label; got != "2026-10" {
		t.Fatalf("10/20 を含む月 = %s", got)
	}

	// 10/21 5:00 の退勤のあと: 10 月分は締められる
	if r := p.closeMonth("2026-10", p.empID); len(r.Closed) != 1 {
		t.Fatalf("10 月分を締められません: %+v", r)
	}
	// 11 月分は 11/20（金）が終わるまで締められない
	p.clk.Set(jst(2026, 11, 20, 23, 59, 59))
	if r := p.closeMonth("2026-11", p.bossEmpID); len(r.Closed) != 0 || !strings.Contains(r.reasons(), "期間がまだ終わっていません（11/20(金) まで）") {
		t.Fatalf("11/20 23:59:59 の締め: %+v", r)
	}
	p.clk.Set(jst(2026, 11, 21, 0, 0, 0))
	if r := p.closeMonth("2026-11", p.bossEmpID); len(r.Closed) != 1 {
		t.Fatalf("11/21 0:00 に 11 月分を締められません: %+v", r)
	}
	// 締めた月があると締日は変えられない（区切りが変わると、締めた集計と合わなくなるため）
	body := p.attendanceSettings()
	body["closing_day"] = 31
	if res := p.admin.do("PUT", "/api/attendance/settings", body); res.status < 400 || errorCode(t, res) != "closing_day_locked" {
		t.Fatalf("締めたあとの締日の変更: %d %s", res.status, res.body)
	}
}

// うるう日（2028-02-29・火曜）の勤務は 2 月分（2/1〜2/29 の 29 日）。締められるのは 3/1 の 0:00 から。
func TestClockAttendanceOnLeapDay(t *testing.T) {
	p := newClockPeople(t, jst(2028, 2, 29, 8, 50, 0))
	if st := p.punchAt(p.emp, p.empID, jst(2028, 2, 29, 9, 0, 0), "in"); st.WorkDate != "2028-02-29" {
		t.Fatalf("うるう日の出勤: %+v", st)
	}
	p.punchAt(p.emp, p.empID, jst(2028, 2, 29, 18, 0, 0), "out")

	m := monthOf(t, p.emp, p.empID, "2028-02")
	if m.Period != (attPeriod{"2028-02", "2028-02-01", "2028-02-29"}) || len(m.Days) != 29 {
		t.Fatalf("うるう年の 2 月の勤務表: %+v（%d 日）", m.Period, len(m.Days))
	}
	if d := m.day(t, "2028-02-29"); d.ClockIn != "09:00" || d.ClockOut != "18:00" || d.WorkMinutes != 480 {
		t.Fatalf("うるう日の勤務: %+v", d)
	}
	p.clk.Set(jst(2028, 2, 29, 23, 59, 59))
	if r := p.closeMonth("2028-02", p.empID); len(r.Closed) != 0 || !strings.Contains(r.reasons(), "期間がまだ終わっていません（2/29(火) まで）") {
		t.Fatalf("2/29 23:59:59 の締め: %+v", r)
	}
	p.clk.Set(jst(2028, 3, 1, 0, 0, 0))
	if r := p.closeMonth("2028-02", p.empID); len(r.Closed) != 1 {
		t.Fatalf("3/1 0:00 に 2 月分を締められません: %+v", r)
	}
	if m := monthOf(t, p.emp, p.empID, "2028-03"); m.Period.From != "2028-03-01" || m.Today != "2028-03-01" {
		t.Fatalf("3 月の勤務表: %+v（今日 %s）", m.Period, m.Today)
	}
}
