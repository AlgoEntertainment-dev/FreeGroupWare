package attendance_test

import (
	"strings"
	"testing"

	"gyomu/app/internal/attendance"
	"gyomu/app/internal/testfixture"
	"gyomu/app/internal/timeutil"
)

// 社員ごとの勤務の型。パート・時短・夜勤・日をまたぐ勤務・複数休憩・休日出勤・有給・欠勤・
// 中途入退社・継承と出どころを、実際の DB とマイグレーションで確かめる。

// ---------------------------------------------------------------------------
// 試験の補助
// ---------------------------------------------------------------------------

func (e *tenv) exec(query string, args ...any) {
	e.t.Helper()
	if _, err := e.db.Write().ExecContext(e.ctx, query, args...); err != nil {
		e.t.Fatalf("%s: %v", query, err)
	}
}

// addEmployee は社員を足す（雇用区分つき）。
func (e *tenv) addEmployee(no, last, first string, dept int64, employmentType string) int64 {
	e.t.Helper()
	id := testfixture.Employee(e.t, e.db, no, last, first, dept)
	if employmentType != "" {
		e.exec(`UPDATE employee SET employment_type = ? WHERE id = ?`, employmentType, id)
	}
	return id
}

// deptOf は社員の部署。
func (e *tenv) deptOf(emp int64) int64 {
	e.t.Helper()
	var dept int64
	if err := e.db.Read().QueryRowContext(e.ctx, `SELECT COALESCE(department_id, 0) FROM employee WHERE id = ?`, emp).Scan(&dept); err != nil {
		e.t.Fatal(err)
	}
	return dept
}

// pattern は勤務の型を作る（既定は会社の標準と同じ 9:00〜18:00・休憩60分・月〜金・法定休日 日曜）。
func (e *tenv) pattern(name string, mut func(*attendance.PatternInput)) int64 {
	e.t.Helper()
	in := attendance.PatternInput{Name: name, WorkStart: "09:00", WorkEnd: "18:00", BreakMinutes: 60, AutoBreak: true,
		WorkWeekdays: []int{1, 2, 3, 4, 5}, LegalHolidayWeekday: 0, UseCompanyCalendar: true}
	if mut != nil {
		mut(&in)
	}
	res, err := e.svc.CreatePattern(e.ctx, allVisible, in, e.admin)
	if err != nil {
		e.t.Fatalf("勤務の型「%s」を作れません: %v", name, err)
	}
	return res.ID
}

// assign は勤務の型を割り当てる。
func (e *tenv) assign(in attendance.AssignmentInput) *attendance.AssignmentResult {
	e.t.Helper()
	if in.EffectiveFrom == "" {
		in.EffectiveFrom = "2026-09-01"
	}
	res, err := e.svc.AddAssignment(e.ctx, allVisible, in, e.admin)
	if err != nil {
		e.t.Fatalf("割り当てに失敗しました（%s）: %v", in.Level, err)
	}
	return res
}

// assignEmployee・assignType は、よく使う割り当ての近道。
func (e *tenv) assignEmployee(emp, pattern int64, from string) {
	e.t.Helper()
	e.assign(attendance.AssignmentInput{Level: attendance.AssignEmployee, EmployeeID: emp, PatternID: pattern, EffectiveFrom: from})
}

func (e *tenv) assignType(code string, pattern int64, from string) {
	e.t.Helper()
	e.assign(attendance.AssignmentInput{Level: attendance.AssignEmploymentType, EmploymentType: code, PatternID: pattern, EffectiveFrom: from})
}

// editFor は社員の 1 日を管理者の修正で入れる（nextDay なら退勤は翌日）。
func (e *tenv) editFor(emp int64, date, in, out string, nextDay bool) {
	e.t.Helper()
	if err := e.svc.AdminEdit(e.ctx, attendance.CorrectionInput{EmployeeID: emp, WorkDate: date, ClockIn: in, ClockOut: out,
		ClockOutNextDay: nextDay, Reason: "試験のための入力"}, e.admin); err != nil {
		e.t.Fatalf("%s（社員 %d）の修正に失敗しました: %v", date, emp, err)
	}
}

// monthOf・dayOf は社員の勤務表とその 1 日。
func (e *tenv) monthOf(emp int64, period string) *attendance.MonthView {
	e.t.Helper()
	m, err := e.svc.Month(e.ctx, emp, period)
	if err != nil {
		e.t.Fatalf("勤務表（社員 %d・%s）を取得できません: %v", emp, period, err)
	}
	return m
}

func (e *tenv) dayOf(emp int64, date string) attendance.DayView {
	e.t.Helper()
	for _, d := range e.monthOf(emp, date[:7]).Days {
		if d.Date == date {
			return d
		}
	}
	e.t.Fatalf("%s が勤務表（社員 %d）にありません", date, emp)
	return attendance.DayView{}
}

// companyPattern は「会社の標準」の型の番号と、いまの中身。
func (e *tenv) companyPattern() (int64, attendance.PatternVersion) {
	e.t.Helper()
	v, err := e.svc.PatternsView(e.ctx, allVisible)
	if err != nil {
		e.t.Fatal(err)
	}
	for _, p := range v.Patterns {
		if p.Code == attendance.PatternCompanyCode && len(p.Versions) > 0 {
			return p.ID, p.Versions[len(p.Versions)-1]
		}
	}
	e.t.Fatal("会社の標準の勤務の型がありません")
	return 0, attendance.PatternVersion{}
}

// companyVersion は「会社の標準」の型に、from から使う新しい版を足す（いまの版を元にする）。
func (e *tenv) companyVersion(from string, mut func(*attendance.PatternInput)) {
	e.t.Helper()
	id, cur := e.companyPattern()
	in := attendance.PatternInput{EffectiveFrom: from, WorkSystem: cur.WorkSystem, WorkStart: cur.WorkStart, WorkEnd: cur.WorkEnd,
		Breaks: cur.Breaks, BreakMinutes: cur.BreakMinutes, AutoBreak: cur.AutoBreak, WorkWeekdays: cur.WorkWeekdays,
		LegalHolidayWeekday: cur.LegalHolidayWeekday, UseCompanyCalendar: cur.UseCompanyCalendar,
		LateEarlyRule: cur.LateEarlyRule, Rounding: cur.Rounding, NoPunch: !cur.PunchRequired,
		RoundingReason: cur.RoundingReason, RoundingAcknowledged: true, Location: cur.Location}
	if mut != nil {
		mut(&in)
	}
	if _, err := e.svc.AddPatternVersion(e.ctx, allVisible, false, id, in, e.admin); err != nil {
		e.t.Fatalf("会社の標準の型を変えられません: %v", err)
	}
}

// leaveOn は休暇を 1 日入れる（status: approved / pending）。
func (e *tenv) leaveOn(emp int64, day, unit, status string) int64 {
	e.t.Helper()
	milli := 1000
	if unit != "full" {
		milli = 500
	}
	var typeID int64
	if err := e.db.Read().QueryRowContext(e.ctx, `SELECT id FROM leave_type WHERE code = 'annual'`).Scan(&typeID); err != nil {
		e.t.Fatal(err)
	}
	res, err := e.db.Write().ExecContext(e.ctx, `
        INSERT INTO leave_request (employee_id, leave_type_id, start_date, end_date, unit, days_milli, status, requested_by, created_at)
        VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`, emp, typeID, day, day, unit, milli, status, e.admin.UserID, timeutil.NowString())
	if err != nil {
		e.t.Fatal(err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		e.t.Fatal(err)
	}
	e.exec(`INSERT INTO leave_request_day (request_id, day, days_milli) VALUES (?, ?, ?)`, id, day, milli)
	return id
}

// pending は設定の変更が反映されていない日の一覧。
func (e *tenv) pending() *attendance.PendingView {
	e.t.Helper()
	v, err := e.svc.Pending(e.ctx, allVisible, attendance.PendingInput{})
	if err != nil {
		e.t.Fatalf("未反映の日を取得できません: %v", err)
	}
	return v
}

// applyPending は未反映の日を反映する。
func (e *tenv) applyPending() *attendance.PendingApplyResult {
	e.t.Helper()
	res, err := e.svc.ApplyPending(e.ctx, allVisible, attendance.PendingInput{}, e.admin)
	if err != nil {
		e.t.Fatalf("設定の変更を反映できません: %v", err)
	}
	return res
}

// ---------------------------------------------------------------------------
// パート・時短・夜勤・複数休憩
// ---------------------------------------------------------------------------

// 午後だけのパート（13:00〜17:00）は、会社の始業・終業ではなく、その人の所定で遅刻・早退を判定する。
// 会社の標準のままの社員は、これまでどおり会社の時刻で判定する。
func TestPartTimeAfternoonPattern(t *testing.T) {
	e := newTEnv(t)
	e.at("2026-09-14 08:00")
	tanaka := e.addEmployee("E101", "田中", "美咲", e.deptOf(e.satoEmp), "parttime")
	p := e.pattern("パート（午後）", func(in *attendance.PatternInput) {
		in.WorkStart, in.WorkEnd, in.BreakMinutes = "13:00", "17:00", 0
		in.WorkWeekdays = []int{1, 3, 5}
	})
	e.assignType("parttime", p, "2026-09-01")

	e.editFor(tanaka, "2026-09-07", "13:00", "17:00", false) // 月
	e.editFor(tanaka, "2026-09-09", "13:05", "16:50", false) // 水
	e.editFor(tanaka, "2026-09-11", "13:00", "18:00", false) // 金
	// 同じ打刻を、会社の標準のままの社員にも入れる（直す前は、パートもこの人と同じ「遅刻240分・早退60分」になっていた）
	e.edit("2026-09-07", "13:00", "17:00")

	mon := e.dayOf(tanaka, "2026-09-07")
	if mon.WorkMinutes != 240 || mon.BreakMinutes != 0 || mon.LateMinutes != 0 || mon.EarlyMinutes != 0 || mon.OvertimeMinutes != 0 {
		t.Fatalf("パートの所定どおりの日: %+v", mon)
	}
	if mon.Schedule != "13:00〜17:00" || !strings.Contains(mon.ScheduleSource, "雇用区分の標準（パート・アルバイト）") {
		t.Fatalf("所定と出どころの表示: %q / %q", mon.Schedule, mon.ScheduleSource)
	}
	if std := e.day("2026-09-07"); std.LateMinutes != 240 || std.EarlyMinutes != 60 {
		t.Fatalf("会社の標準の社員は会社の時刻で判定する: %+v", std)
	}
	if wed := e.dayOf(tanaka, "2026-09-09"); wed.LateMinutes != 5 || wed.EarlyMinutes != 10 || wed.WorkMinutes != 225 {
		t.Fatalf("パートの遅刻・早退: %+v", wed)
	}
	if fri := e.dayOf(tanaka, "2026-09-11"); fri.WithinExtraMinutes != 60 || fri.OvertimeMinutes != 0 || fri.WorkMinutes != 300 {
		t.Fatalf("所定を超えた分は法定内残業: %+v", fri)
	}
	tue := e.dayOf(tanaka, "2026-09-08")
	if tue.DayType != attendance.DayHoliday || tue.Absent || tue.Schedule != "休み（所定の休日）" {
		t.Fatalf("出勤しない曜日: %+v", tue)
	}
	m := e.monthOf(tanaka, "2026-09")
	if m.Summary.ScheduledDays != 13 || m.Summary.ScheduledMinutes != 13*240 {
		t.Fatalf("所定の出勤日数・所定労働時間: %+v", m.Summary)
	}
	// 休暇の対象の日も、その人の出勤日で決める
	days, err := attendance.EmployeeWorkdays(e.ctx, e.db.Read(), tanaka, "2026-09-07", "2026-09-13")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(days, ",") != "2026-09-07,2026-09-09,2026-09-11" {
		t.Fatalf("パートの出勤日: %v", days)
	}
}

// 時短勤務（9:00〜16:00）と複数の休憩。休憩の時間帯は、勤務の中にすっぽり入るときだけ引く。
func TestShortTimeWorkAndMultipleBreaks(t *testing.T) {
	e := newTEnv(t)
	e.at("2026-09-14 08:00")
	p := e.pattern("時短（複数休憩）", func(in *attendance.PatternInput) {
		in.WorkStart, in.WorkEnd, in.BreakMinutes = "09:00", "16:00", 0
		in.Breaks = []attendance.BreakSlot{{Start: "12:00", End: "13:00"}, {Start: "15:00", End: "15:15"}}
	})
	e.assignEmployee(e.satoEmp, p, "2026-09-01")

	e.edit("2026-09-07", "9:00", "16:00")
	e.edit("2026-09-08", "9:00", "17:00")
	e.edit("2026-09-09", "9:00", "12:30")
	e.edit("2026-09-10", "9:00", "20:00")

	d := e.day("2026-09-07")
	if d.BreakMinutes != 75 || d.WorkMinutes != 345 || d.WithinExtraMinutes != 0 || d.LateMinutes != 0 || d.EarlyMinutes != 0 {
		t.Fatalf("所定どおりの日（休憩 75 分）: %+v", d)
	}
	if d.Schedule != "9:00〜16:00（休憩 12:00〜13:00・15:00〜15:15）" || d.ScheduledMinutes != 345 {
		t.Fatalf("所定の表示: %q / %d", d.Schedule, d.ScheduledMinutes)
	}
	if d := e.day("2026-09-08"); d.WorkMinutes != 405 || d.WithinExtraMinutes != 60 || d.OvertimeMinutes != 0 {
		t.Fatalf("所定を超えた分は法定内残業: %+v", d)
	}
	if d := e.day("2026-09-09"); d.BreakMinutes != 0 || d.WorkMinutes != 210 || d.EarlyMinutes != 210 {
		t.Fatalf("途中で帰った日は、とっていない休憩を引かない: %+v", d)
	}
	if d := e.day("2026-09-10"); d.BreakMinutes != 75 || d.WorkMinutes != 585 || d.OvertimeMinutes != 105 || d.WithinExtraMinutes != 135 {
		t.Fatalf("時短の人の残業: %+v", d)
	}
}

// 夜勤（22:00〜翌7:00・休憩 2:00〜3:00）と、日をまたぐシフト。日をまたぐ勤務は出勤した日の勤務として数える。
func TestNightShiftPatternAndOvernightShift(t *testing.T) {
	e := newTEnv(t)
	e.at("2026-09-14 08:00")
	p := e.pattern("夜勤", func(in *attendance.PatternInput) {
		in.WorkStart, in.WorkEnd, in.BreakMinutes = "22:00", "07:00", 0
		in.Breaks = []attendance.BreakSlot{{Start: "02:00", End: "03:00"}}
	})
	e.assignEmployee(e.bossEmp, p, "2026-09-01")

	e.editFor(e.bossEmp, "2026-09-07", "22:00", "7:00", true)
	e.editFor(e.bossEmp, "2026-09-08", "22:10", "6:30", true)

	d := e.dayOf(e.bossEmp, "2026-09-07")
	if d.ClockOut != "翌07:00" || d.BreakMinutes != 60 || d.WorkMinutes != 480 || d.NightMinutes != 360 ||
		d.LateMinutes != 0 || d.EarlyMinutes != 0 || d.OvertimeMinutes != 0 {
		t.Fatalf("夜勤の日: %+v", d)
	}
	if d.Schedule != "22:00〜翌7:00（休憩 翌2:00〜翌3:00）" || d.ScheduledMinutes != 480 {
		t.Fatalf("夜勤の所定の表示: %q / %d", d.Schedule, d.ScheduledMinutes)
	}
	if d := e.dayOf(e.bossEmp, "2026-09-08"); d.LateMinutes != 10 || d.EarlyMinutes != 30 || d.WorkMinutes != 440 || d.NightMinutes != 350 {
		t.Fatalf("夜勤の遅刻・早退: %+v", d)
	}
	// 日をまたぐシフト（遅番 17:00〜翌2:00）。シフトは型より優先する
	if _, err := e.svc.SaveShifts(e.ctx, allVisible, false, attendance.ShiftSaveInput{EmployeeID: e.satoEmp, Set: []attendance.ShiftInput{
		{Date: "2026-09-10", Kind: attendance.ShiftWork, WorkStart: "17:00", WorkEnd: "2:00", BreakMinutes: 60},
	}}, e.admin); err != nil {
		t.Fatalf("シフトを保存できません: %v", err)
	}
	e.editFor(e.satoEmp, "2026-09-10", "17:00", "2:00", true)
	d = e.day("2026-09-10")
	if !d.Shift || d.WorkMinutes != 480 || d.NightMinutes != 240 || d.LateMinutes != 0 || d.EarlyMinutes != 0 {
		t.Fatalf("日をまたぐシフトの日: %+v", d)
	}
	if !strings.HasPrefix(d.ScheduleSource, "シフト") {
		t.Fatalf("シフトの出どころ: %q", d.ScheduleSource)
	}
}

// 休日出勤: その人の出勤しない曜日は所定の休日、法定休日の労働は休日労働。シフトで会社の休日に出勤もできる。
func TestHolidayWorkWithPatternAndShift(t *testing.T) {
	e := newTEnv(t)
	e.at("2026-09-30 08:00")
	sasaki := e.addEmployee("E102", "佐々木", "健", e.deptOf(e.satoEmp), "parttime")
	p := e.pattern("パート（火木土）", func(in *attendance.PatternInput) {
		in.WorkStart, in.WorkEnd, in.BreakMinutes = "09:00", "13:00", 0
		in.WorkWeekdays = []int{2, 4, 6}
	})
	e.assignEmployee(sasaki, p, "2026-09-01")

	e.editFor(sasaki, "2026-09-12", "9:00", "13:00", false) // 土（この人の出勤日）
	e.editFor(sasaki, "2026-09-13", "9:00", "13:00", false) // 日（法定休日）
	e.editFor(sasaki, "2026-09-07", "9:00", "13:00", false) // 月（この人の所定の休日）

	if sat := e.dayOf(sasaki, "2026-09-12"); sat.DayType != attendance.DayWorkday || sat.WorkMinutes != 240 || sat.HolidayMinutes != 0 {
		t.Fatalf("土曜が出勤日の人: %+v", sat)
	}
	if sun := e.dayOf(sasaki, "2026-09-13"); sun.DayType != attendance.DayLegalHoliday || sun.HolidayMinutes != 240 || sun.OvertimeMinutes != 0 {
		t.Fatalf("法定休日の労働: %+v", sun)
	}
	if mon := e.dayOf(sasaki, "2026-09-07"); mon.DayType != attendance.DayHoliday || mon.WithinExtraMinutes != 240 || mon.HolidayMinutes != 0 {
		t.Fatalf("所定の休日の労働: %+v", mon)
	}

	// 会社カレンダーの休日に、シフトで出勤する
	if err := e.svc.SaveCalendar(e.ctx, []attendance.CalendarEntry{{Day: "2026-09-21", Kind: "holiday", Name: "敬老の日"}}, nil, e.admin); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.SaveShifts(e.ctx, allVisible, false, attendance.ShiftSaveInput{EmployeeID: e.satoEmp, Set: []attendance.ShiftInput{
		{Date: "2026-09-21", Kind: attendance.ShiftWork, WorkStart: "9:00", WorkEnd: "18:00", BreakMinutes: 60},
		{Date: "2026-09-16", Kind: attendance.ShiftOff},
	}}, e.admin); err != nil {
		t.Fatalf("シフトを保存できません: %v", err)
	}
	e.edit("2026-09-21", "9:00", "18:00")
	e.edit("2026-09-16", "9:00", "12:00")
	if d := e.day("2026-09-21"); d.DayType != attendance.DayWorkday || d.WorkMinutes != 480 || d.HolidayName != "敬老の日" || !d.Shift {
		t.Fatalf("会社の休日にシフトで出勤した日: %+v", d)
	}
	if d := e.day("2026-09-16"); d.DayType != attendance.DayHoliday || d.WithinExtraMinutes != 180 {
		t.Fatalf("シフトで休みにした日の労働: %+v", d)
	}
}

// 有給・欠勤・中途入社・中途退社。半休の日は、遅刻・早退を数えない。
func TestLeaveAbsenceAndEmploymentPeriod(t *testing.T) {
	e := newTEnv(t)
	e.at("2026-10-01 08:00")
	tanaka := e.addEmployee("E101", "田中", "美咲", e.deptOf(e.satoEmp), "parttime")
	p := e.pattern("パート（月水金）", func(in *attendance.PatternInput) {
		in.WorkStart, in.WorkEnd, in.BreakMinutes = "13:00", "17:00", 0
		in.WorkWeekdays = []int{1, 3, 5}
	})
	e.assignType("parttime", p, "2026-09-01")

	e.editFor(tanaka, "2026-09-02", "13:00", "17:00", false)
	e.editFor(tanaka, "2026-09-04", "13:00", "17:00", false)
	e.leaveOn(tanaka, "2026-09-07", "full", "approved")

	if d := e.dayOf(tanaka, "2026-09-07"); d.Absent || d.Unconfirmed || len(d.Leave) != 1 {
		t.Fatalf("承認済みの休暇の日は欠勤にも未確認にもしない: %+v", d)
	}
	// 記録も休暇も無い出勤日は「未確認」。欠勤は登録したときだけ（打刻が無いことから推測しない）
	if d := e.dayOf(tanaka, "2026-09-09"); !d.Unconfirmed || d.Absent {
		t.Fatalf("記録も休暇も無い出勤日は未確認（欠勤にはしない）: %+v", d)
	}
	if d := e.dayOf(tanaka, "2026-09-08"); d.Absent || d.Unconfirmed {
		t.Fatalf("出勤しない曜日を欠勤・未確認に数えています: %+v", d)
	}
	if _, err := e.svc.MarkDays(e.ctx, allVisible, attendance.MarkInput{Kind: attendance.MarkAbsent,
		Reason: "本人からの連絡（私用のため）", Days: []attendance.MarkDayInput{{EmployeeID: tanaka, Date: "2026-09-09"}}}, e.admin); err != nil {
		t.Fatalf("欠勤を登録できません: %v", err)
	}
	if d := e.dayOf(tanaka, "2026-09-09"); !d.Absent || d.Unconfirmed || d.Mark == nil || d.Mark.Kind != attendance.MarkAbsent {
		t.Fatalf("欠勤を登録した日: %+v", d)
	}

	// 半休の日（会社の標準の社員）
	e.leaveOn(e.satoEmp, "2026-09-08", "am", "approved")
	e.leaveOn(e.satoEmp, "2026-09-09", "pm", "approved")
	e.edit("2026-09-08", "13:00", "18:00")
	e.edit("2026-09-09", "9:00", "12:00")
	if d := e.day("2026-09-08"); d.LateMinutes != 0 {
		t.Fatalf("午前半休の日に遅刻を数えています: %+v", d)
	}
	if d := e.day("2026-09-09"); d.EarlyMinutes != 0 {
		t.Fatalf("午後半休の日に早退を数えています: %+v", d)
	}
	if m := e.month("2026-09"); m.Summary.LateCount != 0 || m.Summary.EarlyCount != 0 {
		t.Fatalf("半休の日を遅刻・早退に数えています: %+v", m.Summary)
	}

	// 中途入社（9/16 入社）
	newcomer := e.addEmployee("E103", "新井", "翔", e.deptOf(e.satoEmp), "fulltime")
	e.exec(`UPDATE employee SET hired_on = '2026-09-16' WHERE id = ?`, newcomer)
	e.editFor(newcomer, "2026-09-16", "9:00", "18:00", false)
	e.editFor(newcomer, "2026-09-17", "9:00", "18:00", false)
	m := e.monthOf(newcomer, "2026-09")
	if d := e.dayOf(newcomer, "2026-09-07"); !d.OutOfEmployment || d.Absent || d.Unconfirmed {
		t.Fatalf("入社の前の日: %+v", d)
	}
	if m.Summary.ScheduledDays != 11 || m.Summary.AbsentDays != 0 || m.Summary.UnconfirmedDays != 9 {
		t.Fatalf("中途入社の月の所定の出勤日数・欠勤・未確認: %+v", m.Summary)
	}

	// 中途退社（9/18 退職）
	leaver := e.addEmployee("E104", "退職", "太郎", e.deptOf(e.satoEmp), "fulltime")
	for _, d := range []string{"2026-09-14", "2026-09-15", "2026-09-16", "2026-09-17", "2026-09-18"} {
		e.editFor(leaver, d, "9:00", "18:00", false)
	}
	e.exec(`UPDATE employee SET retired_on = '2026-09-18', status = 'retired' WHERE id = ?`, leaver)
	lm := e.monthOf(leaver, "2026-09")
	if d := e.dayOf(leaver, "2026-09-21"); !d.OutOfEmployment || d.Absent || d.Unconfirmed {
		t.Fatalf("退職の後の日: %+v", d)
	}
	if lm.Summary.ScheduledDays != 14 || lm.Summary.AbsentDays != 0 || lm.Summary.UnconfirmedDays != 0 {
		t.Fatalf("中途退社の月の所定の出勤日数・欠勤・未確認: %+v", lm.Summary)
	}
}

// 継承: 社員個別 → 雇用区分の標準 → 部署の標準（上の部署へさかのぼる）→ 会社の標準。どの設定が使われたかを示す。
func TestPatternInheritanceAndSource(t *testing.T) {
	e := newTEnv(t)
	e.at("2026-09-30 08:00")
	head := testfixture.Department(t, e.db, "H01", "本社", 0)
	sales := testfixture.Department(t, e.db, "S02", "営業部", head)
	a := e.addEmployee("E201", "青木", "一郎", sales, "fulltime")
	b := e.addEmployee("E202", "伊藤", "二郎", sales, "parttime")

	deptPattern := e.pattern("本社の標準", func(in *attendance.PatternInput) { in.WorkStart, in.WorkEnd = "08:30", "17:30" })
	typePattern := e.pattern("パート（短時間）", func(in *attendance.PatternInput) {
		in.WorkStart, in.WorkEnd, in.BreakMinutes = "10:00", "15:00", 0
	})
	ownPattern := e.pattern("早出", func(in *attendance.PatternInput) { in.WorkStart, in.WorkEnd = "07:00", "16:00" })

	e.assign(attendance.AssignmentInput{Level: attendance.AssignDepartment, DepartmentID: head, PatternID: deptPattern, EffectiveFrom: "2026-09-01"})
	e.assignType("parttime", typePattern, "2026-09-01")
	e.assign(attendance.AssignmentInput{Level: attendance.AssignEmployee, EmployeeID: a, PatternID: ownPattern,
		EffectiveFrom: "2026-09-15", EffectiveTo: "2026-09-20"})

	// 上の部署（本社）の標準が、営業部の人に届く
	got, err := e.svc.PatternFor(e.ctx, a, "2026-09-10")
	if err != nil {
		t.Fatal(err)
	}
	if got.Plan.PatternName != "本社の標準" || !strings.Contains(got.Source, "本社") || got.Plan.Level != attendance.AssignDepartment {
		t.Fatalf("部署の標準（上の部署）: %+v", got.Plan)
	}
	// 雇用区分の標準は、部署の標準より優先する
	gotB, err := e.svc.PatternFor(e.ctx, b, "2026-09-10")
	if err != nil {
		t.Fatal(err)
	}
	if gotB.Plan.PatternName != "パート（短時間）" || gotB.Plan.Level != attendance.AssignEmploymentType {
		t.Fatalf("雇用区分の標準: %+v", gotB.Plan)
	}
	// 社員個別は、期間の中だけいちばん優先する
	mid, err := e.svc.PatternFor(e.ctx, a, "2026-09-16")
	if err != nil {
		t.Fatal(err)
	}
	if mid.Plan.PatternName != "早出" || mid.Plan.Level != attendance.AssignEmployee || mid.Schedule != "7:00〜16:00（休憩60分）" {
		t.Fatalf("社員個別: %+v", mid.Plan)
	}
	after, err := e.svc.PatternFor(e.ctx, a, "2026-09-21")
	if err != nil {
		t.Fatal(err)
	}
	if after.Plan.PatternName != "本社の標準" {
		t.Fatalf("社員個別の期間の後: %+v", after.Plan)
	}
	// 探した道のり（どの段に設定があり、どれを使ったか）
	applied, found := 0, 0
	for _, c := range mid.Chain {
		if c.Applied {
			applied++
		}
		if c.Found {
			found++
		}
	}
	if applied != 1 || found != 3 || mid.Chain[0].Level != attendance.AssignEmployee || !mid.Chain[0].Applied {
		t.Fatalf("探した道のり: %+v", mid.Chain)
	}
	// 部署も雇用区分も社員個別も無い人は、会社の標準
	c, err := e.svc.PatternFor(e.ctx, e.satoEmp, "2026-09-10")
	if err != nil {
		t.Fatal(err)
	}
	if c.Plan.Level != attendance.AssignCompany || c.Schedule != "9:00〜18:00（休憩60分）" {
		t.Fatalf("会社の標準: %+v", c.Plan)
	}

	// 勤務表に、その月に使った型と出どころを出す（月の途中で変わる）
	e.editFor(a, "2026-09-10", "8:30", "17:30", false)
	e.editFor(a, "2026-09-16", "7:00", "16:00", false)
	m := e.monthOf(a, "2026-09")
	if len(m.Patterns) != 3 {
		t.Fatalf("月に使った型のまとまり: %+v", m.Patterns)
	}
	if m.Patterns[0].PatternName != "本社の標準" || m.Patterns[1].PatternName != "早出" || m.Patterns[2].PatternName != "本社の標準" {
		t.Fatalf("月に使った型の並び: %+v", m.Patterns)
	}
	if m.Patterns[1].From != "2026-09-15" || m.Patterns[1].To != "2026-09-20" {
		t.Fatalf("社員個別の期間: %+v", m.Patterns[1])
	}
	if d := e.dayOf(a, "2026-09-16"); d.LateMinutes != 0 || d.WorkMinutes != 480 {
		t.Fatalf("社員個別の型で計算した日: %+v", d)
	}
	if d := e.dayOf(a, "2026-09-10"); d.LateMinutes != 0 || d.WorkMinutes != 480 {
		t.Fatalf("部署の標準の型で計算した日: %+v", d)
	}
}
