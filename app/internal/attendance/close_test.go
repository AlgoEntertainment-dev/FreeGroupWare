package attendance_test

import (
	"errors"
	"strings"
	"testing"

	"gyomu/app/internal/approval"
	"gyomu/app/internal/attendance"
	"gyomu/app/internal/rbac"
	"gyomu/app/internal/testfixture"
)

// 勤怠の締めと締め直し。締めた月は設定を変えても変わらないこと、未処理の警告、
// 締め直しの権限・理由・前後の差・給与計算へ渡した印、役割の範囲（自分・部署・全社）を確かめる。

func hasWarningKind(ws []attendance.CloseWarning, kind string) bool {
	for _, w := range ws {
		if w.Kind == kind {
			return true
		}
	}
	return false
}

func closeRowOf(t *testing.T, ov *attendance.CloseOverview, emp int64) attendance.CloseRow {
	t.Helper()
	for _, r := range ov.Rows {
		if r.Employee.ID == emp {
			return r
		}
	}
	t.Fatalf("締めの画面に社員 %d がいません", emp)
	return attendance.CloseRow{}
}

// 締めた月は、あとで勤務の型・シフト・会社カレンダーを変えても計算し直さない（当時の設定を再現する）。
func TestClosedMonthUnchangedAfterPatternChange(t *testing.T) {
	e := newTEnv(t)
	e.at("2026-09-14 08:00")
	for _, d := range []string{"2026-09-07", "2026-09-08", "2026-09-09", "2026-09-10", "2026-09-11"} {
		e.edit(d, "9:00", "18:00")
	}
	e.at("2026-10-02 09:00")
	e.resolveUnconfirmed("2026-09", "")
	res, err := e.svc.Close(e.ctx, allVisible, "2026-09", []int64{e.satoEmp}, e.admin)
	if err != nil || len(res.Closed) != 1 {
		t.Fatalf("締められません: %+v %v", res, err)
	}
	before := e.month("2026-09")

	// 締めたあとに、会社の標準の型・社員個別の型・会社カレンダーを変える
	e.companyVersion("2026-09-01", func(in *attendance.PatternInput) {
		in.WorkStart, in.WorkEnd = "10:00", "19:00"
		in.WorkWeekdays = []int{1, 2, 3, 4, 5, 6}
	})
	p := e.pattern("パート（午後）", func(in *attendance.PatternInput) {
		in.WorkStart, in.WorkEnd, in.BreakMinutes = "13:00", "17:00", 0
	})
	e.assignEmployee(e.satoEmp, p, "2026-09-01")
	if err := e.svc.SaveCalendar(e.ctx, []attendance.CalendarEntry{{Day: "2026-09-08", Kind: "holiday", Name: "創立記念日"}}, nil, e.admin); err != nil {
		t.Fatal(err)
	}

	after := e.month("2026-09")
	if after.Summary != before.Summary {
		t.Fatalf("締めた月の集計が変わりました\n前: %+v\n後: %+v", before.Summary, after.Summary)
	}
	for i := range before.Days {
		b, a := before.Days[i], after.Days[i]
		if b.DayType != a.DayType || b.WorkMinutes != a.WorkMinutes || b.LateMinutes != a.LateMinutes ||
			b.EarlyMinutes != a.EarlyMinutes || b.Absent != a.Absent || b.Schedule != a.Schedule || b.ScheduleSource != a.ScheduleSource {
			t.Fatalf("締めた月の %s が変わりました\n前: %+v\n後: %+v", b.Date, b, a)
		}
	}
	for _, d := range e.pending().Days {
		if d.Period == "2026-09" {
			t.Fatalf("締めた月が「設定の変更が反映されていない日」に出ています: %+v", d)
		}
	}
	// 締めた月のシフトは入れられない（アプリの確かめと DB のトリガ）
	_, err = e.svc.SaveShifts(e.ctx, allVisible, false, attendance.ShiftSaveInput{EmployeeID: e.satoEmp,
		Set: []attendance.ShiftInput{{Date: "2026-09-08", Kind: attendance.ShiftOff}}}, e.admin)
	e.expectCode(err, attendance.CodeMonthClosed, "締めた月のシフト")
	if _, err := e.db.Write().ExecContext(e.ctx, `
        INSERT INTO work_shift (employee_id, work_date, period, kind, created_at, updated_at)
        VALUES (?, '2026-09-08', '2026-09', 'off', '', '')`, e.satoEmp); err == nil || !strings.Contains(err.Error(), "month_closed") {
		t.Fatalf("締めた月のシフトを DB で入れられました: %v", err)
	}
	// 締めていない月は、いまの設定（社員個別の型）で計算する
	e.at("2026-10-05 20:00")
	e.edit("2026-10-05", "13:00", "17:00")
	if d := e.day("2026-10-05"); d.LateMinutes != 0 || d.WorkMinutes != 240 {
		t.Fatalf("締めていない月は新しい型で計算する: %+v", d)
	}
}

// 締め直し: 権限が要り、解除の理由・前の締めとの差・給与計算へ渡したか・渡し直しが必要かを記録する。
func TestRecloseReasonDiffAndPayroll(t *testing.T) {
	e := newTEnv(t)
	e.at("2026-09-14 08:00")
	e.edit("2026-09-07", "9:00", "18:00")
	e.edit("2026-09-08", "9:00", "18:00")
	e.at("2026-10-02 09:00")
	e.resolveUnconfirmed("2026-09", "")
	if res, err := e.svc.Close(e.ctx, allVisible, "2026-09", []int64{e.satoEmp}, e.admin); err != nil || len(res.Closed) != 1 {
		t.Fatalf("締められません: %+v %v", res, err)
	}
	if res, err := e.svc.MarkPayrollExported(e.ctx, allVisible, "2026-09", []int64{e.satoEmp}, "給与ソフトへ取り込み", e.admin); err != nil || len(res.Marked) != 1 {
		t.Fatalf("給与計算へ渡した印を付けられません: %+v %v", res, err)
	}
	if res, err := e.svc.MarkHandedOver(e.ctx, allVisible, "2026-09", []int64{e.satoEmp},
		attendance.HandoffAccounting, "会計ソフトへ取り込み", e.admin); err != nil || len(res.Marked) != 1 {
		t.Fatalf("会計へ渡した印を付けられません: %+v %v", res, err)
	}
	if m := e.month("2026-09"); m.PayrollExportedAt == "" || m.PayrollResendNeeded ||
		m.AccountingExportedAt == "" || m.AccountingResendNeeded {
		t.Fatalf("給与計算・会計へ渡した印: %+v", m)
	}

	if _, err := e.svc.ReopenMonth(e.ctx, allVisible, "2026-09", e.satoEmp, "   ", e.admin); err == nil {
		t.Fatal("理由なしで締めを解除できました")
	}
	rr, err := e.svc.ReopenMonth(e.ctx, allVisible, "2026-09", e.satoEmp, "打刻の誤りが見つかったため", e.admin)
	if err != nil || !rr.PayrollExported || !strings.Contains(rr.Message, "渡し直") {
		t.Fatalf("締めの解除: %+v %v", rr, err)
	}
	e.edit("2026-09-07", "9:00", "20:00")

	// 締め直しの権限が無ければ締められない
	res, err := e.svc.CloseMonths(e.ctx, allVisible, attendance.CloseInput{Period: "2026-09", EmployeeIDs: []int64{e.satoEmp}}, e.admin)
	if err != nil || len(res.Closed) != 0 || len(res.Skipped) != 1 || !strings.Contains(strings.Join(res.Skipped[0].Reasons, ""), "締め直し") {
		t.Fatalf("締め直しの権限なしで締められました: %+v %v", res, err)
	}
	// 権限があっても、理由が無ければ締め直せない
	res, err = e.svc.CloseMonths(e.ctx, allVisible, attendance.CloseInput{Period: "2026-09",
		EmployeeIDs: []int64{e.satoEmp}, RecloseVis: &allVisible}, e.admin)
	if err != nil || len(res.Closed) != 0 || !strings.Contains(strings.Join(res.Skipped[0].Reasons, ""), "理由") {
		t.Fatalf("理由なしで締め直せました: %+v %v", res, err)
	}
	// 締め直しの前に、前の締めとの差を確かめる
	diff, err := e.svc.RecloseDiff(e.ctx, allVisible, "2026-09", e.satoEmp)
	if err != nil {
		t.Fatal(err)
	}
	if diff.Diff == nil || diff.Diff.Empty() || !diff.ResendNeededIfClosed || !diff.AccountingResendIfClosed ||
		diff.Before == nil || diff.ReopenReason != "打刻の誤りが見つかったため" {
		t.Fatalf("締め直しの差: %+v", diff)
	}
	if !strings.Contains(diff.HandoffCaution, "給与計算・会計") {
		t.Fatalf("給与・会計へ渡したあとの強い注意がありません: %q", diff.HandoffCaution)
	}
	var ot *attendance.FieldChange
	for i := range diff.Diff.Summary {
		if diff.Diff.Summary[i].Key == "overtime_minutes" {
			ot = &diff.Diff.Summary[i]
		}
	}
	if ot == nil || ot.Before != 0 || ot.After != 120 {
		t.Fatalf("時間外の差: %+v", diff.Diff.Summary)
	}
	if len(diff.Diff.Days) != 1 || diff.Diff.Days[0].Date != "2026-09-07" {
		t.Fatalf("日ごとの差: %+v", diff.Diff.Days)
	}

	res, err = e.svc.CloseMonths(e.ctx, allVisible, attendance.CloseInput{Period: "2026-09",
		EmployeeIDs: []int64{e.satoEmp}, RecloseVis: &allVisible, RecloseReason: "打刻の誤りを直したため"}, e.admin)
	if err != nil || len(res.Reclosed) != 1 || len(res.ResendNeeded) != 1 || len(res.AccountingResendNeeded) != 1 {
		t.Fatalf("締め直し: %+v %v", res, err)
	}
	m := e.month("2026-09")
	if !m.PayrollResendNeeded || !m.AccountingResendNeeded || m.CloseCount != 2 || m.Summary.OvertimeMinutes != 120 {
		t.Fatalf("締め直しの後の月: %+v", m)
	}
	ev, err := e.svc.RecloseDiff(e.ctx, allVisible, "2026-09", e.satoEmp)
	if err != nil {
		t.Fatal(err)
	}
	var kinds []string
	for _, x := range ev.Events {
		kinds = append(kinds, x.Kind)
	}
	if strings.Join(kinds, ",") != "close,payroll_export,accounting_export,reopen,reclose" {
		t.Fatalf("締めの記録: %v", kinds)
	}
	last := ev.Events[len(ev.Events)-1]
	if last.Reason != "打刻の誤りを直したため" || !last.PayrollExportedBefore || !last.ResendNeeded || last.Diff == nil || last.Diff.Empty() {
		t.Fatalf("締め直しの記録: %+v", last)
	}
	if _, err := e.svc.MarkPayrollExported(e.ctx, allVisible, "2026-09", []int64{e.satoEmp}, "", e.admin); err != nil {
		t.Fatal(err)
	}
	if m := e.month("2026-09"); m.PayrollResendNeeded {
		t.Fatal("給与計算へ渡し直したのに、渡し直しの印が残っています")
	}
	if m := e.month("2026-09"); !m.AccountingResendNeeded {
		t.Fatal("会計へは渡し直していないのに、渡し直しの印が消えています")
	}
	if _, err := e.svc.MarkHandedOver(e.ctx, allVisible, "2026-09", []int64{e.satoEmp},
		attendance.HandoffAccounting, "", e.admin); err != nil {
		t.Fatal(err)
	}
	if m := e.month("2026-09"); m.AccountingResendNeeded {
		t.Fatal("会計へ渡し直したのに、渡し直しの印が残っています")
	}
}

// 締めの画面の未処理の警告: 退勤の打刻が無い日・承認待ちの修正・承認待ちの休暇は解消が必要。
// 記録の無い出勤日は知らせるだけ。設定の変更が反映されていない日は、理由を入れれば締められる。
func TestCloseWarningsAndOverride(t *testing.T) {
	e := newTEnv(t)
	testfixture.Route(t, e.db, attendance.TargetCorrection, "勤怠修正", 100, "",
		testfixture.RouteStep{StepNo: 1, Name: "部長承認", ApproverKind: approval.ApproverUser, ApproverUserID: e.boss.UserID})
	e.at("2026-09-07 09:00")
	e.punch(attendance.PunchIn)
	e.at("2026-09-07 18:00")
	e.punch(attendance.PunchOut)
	e.at("2026-09-08 09:00")
	e.punch(attendance.PunchIn) // 退勤の打刻を忘れた日
	e.at("2026-09-10 10:00")
	corr, _, err := e.svc.RequestCorrection(e.ctx, attendance.CorrectionInput{EmployeeID: e.satoEmp, WorkDate: "2026-09-09",
		ClockIn: "9:00", ClockOut: "18:00", Reason: "打刻を忘れたため"}, e.sato)
	if err != nil {
		t.Fatal(err)
	}
	e.leaveOn(e.satoEmp, "2026-09-11", "full", "pending")

	e.at("2026-10-02 09:00")
	ov, err := e.svc.CloseOverview(e.ctx, allVisible, "2026-09")
	if err != nil {
		t.Fatal(err)
	}
	row := closeRowOf(t, ov, e.satoEmp)
	joined := strings.Join(row.Problems, " ")
	if row.Closable || !strings.Contains(joined, "退勤の打刻が無い日") || !strings.Contains(joined, "承認待ちの勤怠の修正申請") ||
		!strings.Contains(joined, "承認待ちの休暇") || !strings.Contains(joined, "未確認の日") {
		t.Fatalf("締められない理由: %+v", row)
	}
	if row.UnconfirmedDays == 0 {
		t.Fatalf("未確認の日の数がありません: %+v", row)
	}

	// 解消する（退勤を入れる・修正を却下する・休暇を取り下げる）
	e.edit("2026-09-08", "9:00", "18:00")
	req, err := e.eng.Current(e.ctx, attendance.TargetCorrection, corr)
	if err != nil || req == nil {
		t.Fatalf("承認の申請が見つかりません: %v", err)
	}
	if _, err := e.eng.Act(e.ctx, approval.ActInput{RequestID: req.ID, Action: approval.ActionReject,
		ActorUserID: e.boss.UserID, Comment: "記録と合わないため"}); err != nil {
		t.Fatal(err)
	}
	e.exec(`UPDATE leave_request SET status = 'withdrawn' WHERE employee_id = ?`, e.satoEmp)
	// 未確認の日は、欠勤として登録すると片づく（打刻が無いだけでは欠勤に数えない）
	e.resolveUnconfirmed("2026-09", attendance.MarkAbsent)
	ov, err = e.svc.CloseOverview(e.ctx, allVisible, "2026-09")
	if err != nil {
		t.Fatal(err)
	}
	if row = closeRowOf(t, ov, e.satoEmp); !row.Closable || len(row.Problems) != 0 {
		t.Fatalf("解消したのに締められません: %+v", row)
	}
	if !hasWarningKind(row.Warnings, "absent") || row.Summary.AbsentDays == 0 {
		t.Fatalf("欠勤として登録した日の知らせがありません: %+v", row)
	}

	// 設定の変更が反映されていない日があると、理由を入れなければ締めない
	e.companyVersion("2026-09-01", func(in *attendance.PatternInput) { in.WorkStart, in.WorkEnd = "10:00", "19:00" })
	ov, err = e.svc.CloseOverview(e.ctx, allVisible, "2026-09")
	if err != nil {
		t.Fatal(err)
	}
	row = closeRowOf(t, ov, e.satoEmp)
	if row.PendingDays == 0 || !row.NeedsOverride || !hasWarningKind(row.Warnings, "pending") {
		t.Fatalf("未反映の日の警告: %+v", row)
	}
	res, err := e.svc.CloseMonths(e.ctx, allVisible, attendance.CloseInput{Period: "2026-09", EmployeeIDs: []int64{e.satoEmp}}, e.admin)
	if err != nil || len(res.Closed) != 0 || !strings.Contains(strings.Join(res.Skipped[0].Reasons, ""), "反映されていない日") {
		t.Fatalf("理由なしで締められました: %+v %v", res, err)
	}
	res, err = e.svc.CloseMonths(e.ctx, allVisible, attendance.CloseInput{Period: "2026-09", EmployeeIDs: []int64{e.satoEmp},
		OverrideReason: "9月分は前の所定のまま締める（新しい所定は10月から）"}, e.admin)
	if err != nil || len(res.Closed) != 1 {
		t.Fatalf("理由を入れても締められません: %+v %v", res, err)
	}
	var reason string
	if err := e.db.Read().QueryRowContext(e.ctx,
		`SELECT override_reason FROM attendance_month WHERE employee_id = ? AND period = '2026-09'`, e.satoEmp).Scan(&reason); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(reason, "前の所定のまま") {
		t.Fatalf("締めの理由が残っていません: %q", reason)
	}
	err = e.svc.AdminEdit(e.ctx, attendance.CorrectionInput{EmployeeID: e.satoEmp, WorkDate: "2026-09-07",
		ClockIn: "9:00", ClockOut: "19:00", Reason: "締めた後の修正"}, e.admin)
	e.expectCode(err, attendance.CodeMonthClosed, "締めた月の修正")
}

// 役割の範囲（自分・部署・全社）: 型の中身と会社・雇用区分の割り当ては全社の人だけ。
// 部署・社員の割り当て、シフト、未反映の日、締めの画面、締め直しの差は、見てよい範囲の中だけ。
func TestPatternAndCloseScopes(t *testing.T) {
	e := newTEnv(t)
	e.at("2026-09-14 08:00")
	dept1 := e.deptOf(e.satoEmp)
	dept2 := testfixture.Department(t, e.db, "S02", "製造部", 0)
	other := e.addEmployee("E301", "大橋", "三郎", dept2, "fulltime")
	selfVis := rbac.Visibility{SelfOnly: true, EmployeeID: &e.satoEmp}
	deptVis := rbac.Visibility{DepartmentIDs: []int64{dept1}}
	p := e.pattern("パート（午後）", func(in *attendance.PatternInput) {
		in.WorkStart, in.WorkEnd, in.BreakMinutes = "13:00", "17:00", 0
	})

	if _, err := e.svc.CreatePattern(e.ctx, deptVis, attendance.PatternInput{Name: "部署が作る型", WorkStart: "09:00",
		WorkEnd: "18:00", WorkWeekdays: []int{1, 2, 3, 4, 5}, LegalHolidayWeekday: 0}, e.admin); !errors.Is(err, rbac.ErrForbidden) {
		t.Fatalf("全社の範囲でない人が勤務の型を作れました: %v", err)
	}
	for _, in := range []attendance.AssignmentInput{
		{Level: attendance.AssignCompany, PatternID: p, EffectiveFrom: "2026-09-01"},
		{Level: attendance.AssignEmploymentType, EmploymentType: "parttime", PatternID: p, EffectiveFrom: "2026-09-01"},
		{Level: attendance.AssignDepartment, DepartmentID: dept2, PatternID: p, EffectiveFrom: "2026-09-01"},
		{Level: attendance.AssignEmployee, EmployeeID: other, PatternID: p, EffectiveFrom: "2026-09-01"},
	} {
		if _, err := e.svc.AddAssignment(e.ctx, deptVis, in, e.admin); !errors.Is(err, rbac.ErrForbidden) {
			t.Fatalf("範囲の外の割り当て（%s）ができました: %v", in.Level, err)
		}
	}
	if _, err := e.svc.AddAssignment(e.ctx, deptVis, attendance.AssignmentInput{Level: attendance.AssignEmployee,
		EmployeeID: e.bossEmp, PatternID: p, EffectiveFrom: "2026-09-01"}, e.admin); err != nil {
		t.Fatalf("自部署の社員に割り当てられません: %v", err)
	}

	v, err := e.svc.PatternsView(e.ctx, deptVis)
	if err != nil {
		t.Fatal(err)
	}
	if v.CompanyWide {
		t.Fatal("部署の範囲の人に「全社の範囲」の印が出ています")
	}
	for _, emp := range v.Employees {
		if emp.ID == other {
			t.Fatal("勤務の型の画面に、範囲の外の社員が出ています")
		}
	}
	if _, err := e.svc.ShiftsMonth(e.ctx, deptVis, other, "2026-09"); !errors.Is(err, rbac.ErrForbidden) {
		t.Fatalf("範囲の外の社員のシフトを見られました: %v", err)
	}
	if _, err := e.svc.SaveShifts(e.ctx, deptVis, false, attendance.ShiftSaveInput{EmployeeID: other,
		Set: []attendance.ShiftInput{{Date: "2026-09-16", Kind: attendance.ShiftOff}}}, e.admin); !errors.Is(err, rbac.ErrForbidden) {
		t.Fatalf("範囲の外の社員のシフトを変えられました: %v", err)
	}

	// 未反映の日も、見てよい範囲の人だけ
	e.edit("2026-09-07", "9:00", "18:00")
	e.editFor(other, "2026-09-07", "9:00", "18:00", false)
	e.companyVersion("2026-09-01", func(in *attendance.PatternInput) { in.WorkStart, in.WorkEnd = "10:00", "19:00" })
	pv, err := e.svc.Pending(e.ctx, selfVis, attendance.PendingInput{})
	if err != nil {
		t.Fatal(err)
	}
	if pv.Employees != 1 || len(pv.Days) == 0 || pv.Days[0].Employee.ID != e.satoEmp {
		t.Fatalf("自分の範囲の未反映の日: %+v", pv)
	}
	pv, err = e.svc.Pending(e.ctx, deptVis, attendance.PendingInput{})
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range pv.Days {
		if d.Employee.ID == other {
			t.Fatal("部署の範囲に、ほかの部署の人の未反映の日が出ています")
		}
	}

	e.at("2026-10-02 09:00")
	if _, err := e.svc.RecloseDiff(e.ctx, deptVis, "2026-09", other); !errors.Is(err, rbac.ErrForbidden) {
		t.Fatalf("範囲の外の社員の締め直しの差を見られました: %v", err)
	}
	ov, err := e.svc.CloseOverview(e.ctx, deptVis, "2026-09")
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range ov.Rows {
		if r.Employee.ID == other {
			t.Fatal("締めの画面に、ほかの部署の人が出ています")
		}
	}
	if _, err := e.svc.CloseMonths(e.ctx, deptVis, attendance.CloseInput{Period: "2026-09",
		EmployeeIDs: []int64{other}, OverrideReason: "試験"}, e.admin); !errors.Is(err, rbac.ErrForbidden) {
		t.Fatalf("範囲の外の社員を締められました: %v", err)
	}
}
