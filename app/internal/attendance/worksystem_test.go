package attendance_test

import (
	"errors"
	"strings"
	"testing"

	"gyomu/app/internal/attendance"
	"gyomu/app/internal/biz"
)

// 労働時間制（open-issues P3-1）: 未対応の制度は選べず、以前に保存された未対応の制度では、
// 時間外・休日・深夜などを計算せずに印を付ける。打刻と労働時間の記録はそのまま使える。

func (e *tenv) saveSettings(mut func(*attendance.Settings)) error {
	e.t.Helper()
	st, err := e.svc.Settings(e.ctx)
	if err != nil {
		e.t.Fatal(err)
	}
	mut(&st)
	return e.svc.SaveSettings(e.ctx, st, e.admin)
}

// setLegacySystem は、以前の版で保存された未対応の労働時間制を再現する（いまの API では保存できないため DB を直接変える）。
func (e *tenv) setLegacySystem(code string) {
	e.t.Helper()
	if _, err := e.db.Write().ExecContext(e.ctx, `UPDATE attendance_setting SET irregular_system = ? WHERE id = 1`, code); err != nil {
		e.t.Fatal(err)
	}
}

func fieldError(t *testing.T, err error, field string) string {
	t.Helper()
	var verr *biz.ValidationError
	if !errors.As(err, &verr) {
		t.Fatalf("入力の誤りになるはずが %v", err)
	}
	return verr.Fields[field]
}

// 未対応の労働時間制は、分かる説明をつけて保存を拒否する。選べるのは通常の労働時間制だけ。
func TestUnsupportedWorkSystemRejected(t *testing.T) {
	e := newTEnv(t)
	for _, code := range []string{"1month", "1year", "1week", "flex", "discretionary", "deemed"} {
		msg := fieldError(t, e.saveSettings(func(s *attendance.Settings) { s.IrregularSystem = code }), "irregular_system")
		if !strings.Contains(msg, "「"+attendance.WorkSystemLabel(code)+"」には対応していません") ||
			!strings.Contains(msg, "社労士など専門家の確認のうえ別に行ってください") {
			t.Errorf("%s を選んだときの説明: %q", code, msg)
		}
	}
	if msg := fieldError(t, e.saveSettings(func(s *attendance.Settings) { s.IrregularSystem = "shift" }), "irregular_system"); msg != "労働時間制を選んでください。" {
		t.Errorf("知らない値を選んだときの説明: %q", msg)
	}
	if st, _ := e.svc.Settings(e.ctx); st.IrregularSystem != attendance.SystemNormal {
		t.Fatalf("拒否したのに保存されています: %s", st.IrregularSystem)
	}

	v, err := e.svc.SettingsView(e.ctx)
	if err != nil {
		t.Fatal(err)
	}
	var selectable []string
	for _, w := range v.WorkSystems {
		if w.Supported {
			selectable = append(selectable, w.Code)
		}
	}
	if len(v.WorkSystems) != 7 || len(selectable) != 1 || selectable[0] != attendance.SystemNormal || !v.Calculation.Supported {
		t.Fatalf("労働時間制の選択肢: %+v / 計算: %+v", v.WorkSystems, v.Calculation)
	}
	for _, c := range v.Cautions {
		if strings.Contains(c, "参考の値") {
			t.Errorf("「参考の値」とする注意が残っています: %q", c)
		}
	}
	// 通常の労働時間制のままなら、ほかの項目は保存できる
	if err := e.saveSettings(func(s *attendance.Settings) { s.WarnPercent = 90 }); err != nil {
		t.Fatal(err)
	}
}

// 以前に保存された未対応の労働時間制は黙って変えず、時間の区分（時間外・法定内残業・休日労働・深夜・遅刻・早退）を
// 返さない（0 と「計算していない」印）。上限の警告も出さない。打刻と修正はそのまま使え、月の締めには確認の印が要る。
// 通常の労働時間制に選び直すと、同じ記録から、これまでと同じ方法で計算した値を返す。
func TestLegacyUnsupportedWorkSystem(t *testing.T) {
	e := newTEnv(t)
	e.enableAttendance()
	yes := true
	m10, y360 := 10*60, 360*60
	if err := e.saveSettings(func(s *attendance.Settings) {
		s.AgreementEnabled, s.AgreementMonthMinutes, s.AgreementYearMinutes = &yes, &m10, &y360
	}); err != nil {
		t.Fatal(err)
	}
	e.at("2026-09-14 08:00")
	e.edit("2026-09-07", "9:10", "22:30")  // 遅刻 10 分・時間外 4 時間 20 分・深夜 30 分
	e.edit("2026-09-13", "10:00", "14:00") // 日曜（法定休日）
	for _, d := range []string{"2026-09-08", "2026-09-09", "2026-09-10", "2026-09-11"} {
		e.edit(d, "9:00", "22:00")
	}
	normal := e.month("2026-09")
	ns := normal.Summary
	if !normal.Calculation.Supported || ns.OvertimeMinutes != 1220 || ns.HolidayMinutes != 240 || ns.NightMinutes != 30 || ns.LateCount != 1 ||
		!hasWarning(normal.Warnings, attendance.LevelExceeded, "協定の時間（月10時間）を超えています") {
		t.Fatalf("通常の労働時間制の集計と警告: %+v %+v", ns, normal.Warnings)
	}
	alerts := e.count(`SELECT COUNT(*) FROM notification WHERE kind = ?`, attendance.NotifyKindOvertime)

	e.setLegacySystem("1month")
	m := e.month("2026-09")
	if m.Calculation.Supported || m.Calculation.System != "1month" ||
		!strings.Contains(m.Calculation.Message, "「1か月単位の変形労働時間制」") || !strings.Contains(m.Calculation.Message, "計算していません") {
		t.Fatalf("計算していない印がありません: %+v", m.Calculation)
	}
	sm := m.Summary
	if sm.OvertimeMinutes != 0 || sm.Over60Minutes != 0 || sm.HolidayMinutes != 0 || sm.NightMinutes != 0 ||
		sm.WithinExtraMinutes != 0 || sm.LateCount != 0 || sm.EarlyCount != 0 {
		t.Fatalf("未対応の制度なのに時間の区分を返しています: %+v", sm)
	}
	if sm.WorkMinutes != ns.WorkMinutes || sm.WorkDays != ns.WorkDays || sm.HolidayWorkDays != ns.HolidayWorkDays {
		t.Fatalf("労働時間の記録が変わりました: %+v / 通常 %+v", sm, ns)
	}
	for _, d := range m.Days {
		if d.OvertimeMinutes+d.WithinExtraMinutes+d.HolidayMinutes+d.NightMinutes+d.LateMinutes+d.EarlyMinutes != 0 {
			t.Fatalf("%s の時間の区分を返しています: %+v", d.Date, d)
		}
	}
	if d := e.day("2026-09-07"); d.ClockIn != "09:10" || d.ClockOut != "22:30" || d.WorkMinutes != 740 || d.BreakMinutes != 60 {
		t.Fatalf("出勤・退勤・労働時間の記録: %+v", d)
	}
	if attendance.MaxLevel(m.Warnings) != attendance.LevelUnsupported {
		t.Fatalf("計算していないことの表示がありません: %+v", m.Warnings)
	}
	for _, w := range m.Warnings {
		if w.Level == attendance.LevelExceeded || w.Level == attendance.LevelCaution {
			t.Fatalf("未対応の制度で上限の警告を出しています: %+v", w)
		}
	}
	team, err := e.svc.Team(e.ctx, allVisible, "2026-09")
	if err != nil {
		t.Fatal(err)
	}
	if team.Calculation.Supported {
		t.Fatal("一覧に計算していない印がありません")
	}
	for _, r := range team.Rows {
		if r.Summary.OvertimeMinutes != 0 || r.Summary.NightMinutes != 0 || len(r.WarningTitles) != 0 || r.WarningLevel != attendance.LevelUnsupported {
			t.Fatalf("一覧の %s さん: %+v", r.Employee.Name, r)
		}
	}

	// 打刻と修正（労働時間の記録）はそのまま使える。36 協定のお知らせは送らない
	e.at("2026-09-15 09:00")
	e.punch(attendance.PunchIn)
	e.at("2026-09-15 23:00")
	if st := e.punch(attendance.PunchOut); st.State != "done" || st.WorkMinutes != 780 {
		t.Fatalf("未対応の制度で退勤できません: %+v", st)
	}
	e.at("2026-09-16 23:00")
	e.edit("2026-09-16", "9:00", "21:00")
	if n := e.count(`SELECT COUNT(*) FROM notification WHERE kind = ?`, attendance.NotifyKindOvertime); n != alerts {
		t.Fatalf("未対応の制度なのに36協定のお知らせを送りました（%d → %d）", alerts, n)
	}
	if res, err := e.svc.ScanOvertime(e.ctx); err != nil || res.Notified != 0 {
		t.Fatalf("未対応の制度の見回り: %+v %v", res, err)
	}

	// 保存済みの未対応の制度は、そのままなら保存し直せる（黙って変えない）。ほかの未対応の制度へは変えられない
	if err := e.saveSettings(func(s *attendance.Settings) { s.WarnPercent = 90 }); err != nil {
		t.Fatalf("未対応の制度のまま、ほかの項目を保存できません: %v", err)
	}
	if st, _ := e.svc.Settings(e.ctx); st.IrregularSystem != "1month" {
		t.Fatalf("保存し直したら労働時間制が変わりました: %s", st.IrregularSystem)
	}
	if msg := fieldError(t, e.saveSettings(func(s *attendance.Settings) { s.IrregularSystem = "flex" }), "irregular_system"); !strings.Contains(msg, "フレックスタイム制") {
		t.Fatalf("ほかの未対応の制度へ変えられました: %q", msg)
	}
	if v, err := e.svc.SettingsView(e.ctx); err != nil || v.Calculation.Supported || v.Settings.IrregularSystem != "1month" {
		t.Fatalf("設定の画面に計算していない印がありません: %+v %v", v, err)
	}

	// 月の締め: 確認の印が無ければ締めない。印を付ければ締め、時間の区分は 0 として写す
	e.at("2026-10-02 09:00")
	if ov, err := e.svc.CloseOverview(e.ctx, allVisible, "2026-09"); err != nil || ov.Calculation.Supported {
		t.Fatalf("締めの画面に計算していない印がありません: %v", err)
	}
	_, err = e.svc.Close(e.ctx, allVisible, "2026-09", []int64{e.satoEmp}, e.admin)
	e.expectCode(err, attendance.CodeUnsupportedSystem, "確認の印なしの締め")
	if n := e.count(`SELECT COUNT(*) FROM attendance_month`); n != 0 {
		t.Fatalf("確認の印なしで締められました（%d 件）", n)
	}
	e.resolveUnconfirmed("2026-09", "")
	res, err := e.svc.CloseMonths(e.ctx, allVisible, attendance.CloseInput{
		Period: "2026-09", EmployeeIDs: []int64{e.satoEmp}, AcknowledgeUnsupported: true,
	}, e.admin)
	if err != nil || len(res.Closed) != 1 {
		t.Fatalf("確認の印を付けて締められません: %+v %v", res, err)
	}
	var ot, hol, night, work int
	var sys string
	if err := e.db.Read().QueryRowContext(e.ctx, `
        SELECT overtime_minutes, holiday_minutes, night_minutes, work_minutes, unsupported_system
        FROM attendance_month WHERE employee_id = ? AND period = '2026-09'`, e.satoEmp).Scan(&ot, &hol, &night, &work, &sys); err != nil {
		t.Fatal(err)
	}
	if ot != 0 || hol != 0 || night != 0 || work != sm.WorkMinutes+780+660 || sys != "1month" {
		t.Fatalf("締めた時点の写し: 時間外 %d・休日 %d・深夜 %d・労働 %d・制度 %q", ot, hol, night, work, sys)
	}

	// 通常の労働時間制に選び直すと、同じ記録から、これまでと同じ方法で計算する
	if err := e.saveSettings(func(s *attendance.Settings) { s.IrregularSystem = attendance.SystemNormal }); err != nil {
		t.Fatal(err)
	}
	back := e.month("2026-09")
	if !back.Calculation.Supported || back.Summary.HolidayMinutes != 240 {
		t.Fatalf("選び直した後の集計: %+v", back.Summary)
	}
	if d := e.day("2026-09-07"); d.OvertimeMinutes != 260 || d.LateMinutes != 10 || d.NightMinutes != 30 {
		t.Fatalf("選び直した後の 9/7: %+v", d)
	}
	if d := e.day("2026-09-15"); d.OvertimeMinutes != 300 || d.NightMinutes != 60 {
		t.Fatalf("未対応の制度の間に打刻した 9/15 の計算: %+v", d)
	}
}
