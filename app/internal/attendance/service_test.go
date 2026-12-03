package attendance_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"gyomu/app/internal/approval"
	"gyomu/app/internal/attendance"
	"gyomu/app/internal/biz"
	"gyomu/app/internal/rbac"
	"gyomu/app/internal/store"
	"gyomu/app/internal/testfixture"
	"gyomu/app/internal/timeutil"
)

// 勤怠の一連の流れ（打刻・修正申請と承認・週の時間外・月の締め・36 協定の警告）を
// 実際の DB とマイグレーションで確かめる。

type tenv struct {
	t       *testing.T
	ctx     context.Context
	db      *store.DB
	eng     *approval.Engine
	svc     *attendance.Service
	now     time.Time
	admin   biz.Actor
	sato    biz.Actor
	boss    biz.Actor
	satoEmp int64
	bossEmp int64
}

var allVisible = rbac.Visibility{All: true}

func newTEnv(t *testing.T) *tenv {
	t.Helper()
	db := testfixture.NewDB(t)
	testfixture.Company(t, db, "テスト工務店株式会社")
	dept := testfixture.Department(t, db, "S01", "工事部", 0)
	satoEmp := testfixture.Employee(t, db, "E001", "佐藤", "花子", dept)
	bossEmp := testfixture.Employee(t, db, "E002", "鈴木", "一郎", dept)
	adminID := testfixture.User(t, db, "admin", "管理者", 0, "admin")
	satoID := testfixture.User(t, db, "sato", "佐藤 花子", satoEmp, "employee")
	bossID := testfixture.User(t, db, "boss", "鈴木 一郎", bossEmp, "approver")
	eng := approval.NewEngine(db)
	e := &tenv{
		t: t, ctx: context.Background(), db: db, eng: eng, svc: attendance.NewService(db, eng),
		admin:   biz.Actor{UserID: adminID, LoginID: "admin"},
		sato:    biz.Actor{UserID: satoID, LoginID: "sato"},
		boss:    biz.Actor{UserID: bossID, LoginID: "boss"},
		satoEmp: satoEmp, bossEmp: bossEmp,
	}
	e.svc.SetClock(func() time.Time { return e.now })
	e.at("2026-09-07 08:00")
	return e
}

func (e *tenv) at(s string) {
	e.t.Helper()
	t, err := time.ParseInLocation("2006-01-02 15:04", s, timeutil.JST)
	if err != nil {
		e.t.Fatal(err)
	}
	e.now = t.UTC()
}

func (e *tenv) punch(kind string) *attendance.TodayStatus {
	e.t.Helper()
	st, err := e.svc.Punch(e.ctx, e.satoEmp, kind, "", e.sato)
	if err != nil {
		e.t.Fatalf("打刻（%s）に失敗しました: %v", attendance.PunchLabel(kind), err)
	}
	return st
}

func (e *tenv) expectCode(err error, code, what string) {
	e.t.Helper()
	if !biz.IsCode(err, code) {
		e.t.Fatalf("%s: %s で拒否されるはずが %v", what, code, err)
	}
}

func (e *tenv) month(period string) *attendance.MonthView {
	e.t.Helper()
	m, err := e.svc.Month(e.ctx, e.satoEmp, period)
	if err != nil {
		e.t.Fatalf("勤務表を取得できません: %v", err)
	}
	return m
}

func (e *tenv) day(date string) attendance.DayView {
	e.t.Helper()
	for _, d := range e.month(date[:7]).Days {
		if d.Date == date {
			return d
		}
	}
	e.t.Fatalf("%s が勤務表にありません", date)
	return attendance.DayView{}
}

func (e *tenv) edit(date, in, out string) {
	e.t.Helper()
	if err := e.svc.AdminEdit(e.ctx, attendance.CorrectionInput{
		EmployeeID: e.satoEmp, WorkDate: date, ClockIn: in, ClockOut: out, Reason: "テストのための入力",
	}, e.admin); err != nil {
		e.t.Fatalf("%s の修正に失敗しました: %v", date, err)
	}
}

// resolveUnconfirmed は、その月の「未確認の日」（打刻も休暇も欠勤の登録も無い出勤日）を、
// まとめて片づける（kind が空なら「確認済み」）。締めを進めるために、多くの試験の前に呼ぶ。
func (e *tenv) resolveUnconfirmed(period, kind string) *attendance.MarkResult {
	e.t.Helper()
	if kind == "" {
		kind = attendance.MarkConfirmed
	}
	v, err := e.svc.Unconfirmed(e.ctx, allVisible, period)
	if err != nil {
		e.t.Fatalf("未確認の日を取得できません: %v", err)
	}
	if len(v.Days) == 0 {
		return &attendance.MarkResult{}
	}
	days := make([]attendance.MarkDayInput, len(v.Days))
	for i, d := range v.Days {
		days[i] = attendance.MarkDayInput{EmployeeID: d.Employee.ID, Date: d.Date}
	}
	res, err := e.svc.MarkDays(e.ctx, allVisible, attendance.MarkInput{
		Kind: kind, Reason: "試験のため片づけました", Days: days}, e.admin)
	if err != nil {
		e.t.Fatalf("未確認の日を片づけられません: %v", err)
	}
	return res
}

func (e *tenv) count(query string, args ...any) int {
	e.t.Helper()
	var n int
	if err := e.db.Read().QueryRowContext(e.ctx, query, args...).Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return n
}

func hasWarning(ws []attendance.Warning, level, title string) bool {
	for _, w := range ws {
		if w.Level == level && w.Title == title {
			return true
		}
	}
	return false
}

// 打刻の順序の確認と、再送（二重クリック）で二重に記録しないこと。
func TestPunchFlowAndReplay(t *testing.T) {
	e := newTEnv(t)
	e.at("2026-09-07 09:00")
	st, err := e.svc.Punch(e.ctx, e.satoEmp, attendance.PunchIn, "punch-key-0001", e.sato)
	if err != nil {
		t.Fatal(err)
	}
	if st.State != "working" || st.ClockIn != "09:00" {
		t.Fatalf("出勤後の状態: %+v", st)
	}
	e.at("2026-09-07 09:01")
	if _, err := e.svc.Punch(e.ctx, e.satoEmp, attendance.PunchIn, "punch-key-0001", e.sato); err != nil {
		t.Fatalf("再送がエラーになりました: %v", err)
	}
	if n := e.count(`SELECT COUNT(*) FROM attendance_punch WHERE employee_id = ?`, e.satoEmp); n != 1 {
		t.Fatalf("再送で打刻が %d 件になりました", n)
	}
	_, err = e.svc.Punch(e.ctx, e.satoEmp, attendance.PunchIn, "", e.sato)
	e.expectCode(err, attendance.CodeAlreadyIn, "二重の出勤")
	_, err = e.svc.Punch(e.ctx, e.satoEmp, attendance.PunchBreakEnd, "", e.sato)
	e.expectCode(err, attendance.CodeNotOnBreak, "休憩の開始なしの休憩終わり")

	e.at("2026-09-07 12:00")
	if st := e.punch(attendance.PunchBreakStart); st.State != "on_break" {
		t.Fatalf("休憩中になりません: %s", st.State)
	}
	_, err = e.svc.Punch(e.ctx, e.satoEmp, attendance.PunchBreakStart, "", e.sato)
	e.expectCode(err, attendance.CodeOnBreak, "二重の休憩")
	e.at("2026-09-07 13:00")
	e.punch(attendance.PunchBreakEnd)
	e.at("2026-09-07 18:30")
	if st := e.punch(attendance.PunchOut); st.State != "done" {
		t.Fatalf("退勤済みになりません: %s", st.State)
	}
	_, err = e.svc.Punch(e.ctx, e.satoEmp, attendance.PunchOut, "", e.sato)
	e.expectCode(err, attendance.CodeNotIn, "退勤後の退勤")
	_, err = e.svc.Punch(e.ctx, e.satoEmp, attendance.PunchIn, "", e.sato)
	e.expectCode(err, attendance.CodeAlreadyOut, "退勤後の出勤")

	d := e.day("2026-09-07")
	if d.ClockIn != "09:00" || d.ClockOut != "18:30" || d.BreakMinutes != 60 || d.BreakSource != "punch" ||
		d.WorkMinutes != 510 || d.OvertimeMinutes != 30 {
		t.Fatalf("勤務表の値が想定と異なります: %+v", d)
	}
}

// 日をまたぐ勤務と、退勤の押し忘れ。
func TestNightShiftAndForgottenClockOut(t *testing.T) {
	e := newTEnv(t)
	e.at("2026-09-08 22:00")
	e.punch(attendance.PunchIn)
	e.at("2026-09-09 06:00")
	e.punch(attendance.PunchOut)
	d := e.day("2026-09-08")
	if d.ClockOut != "翌06:00" || d.WorkMinutes != 420 || d.NightMinutes != 420 || d.LateMinutes != 0 {
		t.Fatalf("夜勤の値が想定と異なります: %+v", d)
	}

	e.at("2026-09-10 09:00")
	e.punch(attendance.PunchIn)
	e.at("2026-09-11 10:00") // 25 時間後
	_, err := e.svc.Punch(e.ctx, e.satoEmp, attendance.PunchOut, "", e.sato)
	e.expectCode(err, attendance.CodeStaleOpen, "押し忘れの翌日の退勤")
	st := e.punch(attendance.PunchIn)
	if st.WorkDate != "2026-09-11" || st.State != "working" || st.Stale == nil || st.Stale.WorkDate != "2026-09-10" {
		t.Fatalf("押し忘れのある日の出勤: %+v", st)
	}
	if d := e.day("2026-09-10"); !d.Incomplete {
		t.Fatalf("押し忘れの日が「退勤なし」になっていません: %+v", d)
	}
}

// 週 40 時間の計算は、ある日を直すと同じ週の後の日も計算し直す。1 日の時間外とは二重に数えない。
func TestWeeklyOvertimePropagates(t *testing.T) {
	e := newTEnv(t)
	e.at("2026-09-14 08:00")
	for _, d := range []string{"2026-09-07", "2026-09-08", "2026-09-09", "2026-09-10", "2026-09-11"} {
		e.edit(d, "9:00", "18:00")
	}
	e.edit("2026-09-12", "9:00", "12:00") // 土曜（所定の休日）
	if sat := e.day("2026-09-12"); sat.OvertimeMinutes != 180 || sat.DayType != attendance.DayHoliday {
		t.Fatalf("土曜の週の時間外: %+v", sat)
	}
	e.edit("2026-09-09", "9:00", "20:00")
	if wed := e.day("2026-09-09"); wed.OvertimeMinutes != 120 {
		t.Fatalf("水曜の時間外 = %d", wed.OvertimeMinutes)
	}
	if sat := e.day("2026-09-12"); sat.OvertimeMinutes != 180 {
		t.Fatalf("1日の時間外を週の時間外に二重に数えています: 土曜 = %d", sat.OvertimeMinutes)
	}
	e.edit("2026-09-10", "9:00", "15:00") // 木曜を 6 時間に
	if sat := e.day("2026-09-12"); sat.OvertimeMinutes != 60 || sat.WithinExtraMinutes != 120 {
		t.Fatalf("木曜の修正が土曜に反映されていません: %+v", sat)
	}
	e.edit("2026-09-13", "10:00", "14:00") // 日曜（法定休日）
	if sun := e.day("2026-09-13"); sun.HolidayMinutes != 240 || sun.OvertimeMinutes != 0 || sun.DayType != attendance.DayLegalHoliday {
		t.Fatalf("法定休日の労働: %+v", sun)
	}
	m := e.month("2026-09")
	if m.Summary.OvertimeMinutes != 180 || m.Summary.HolidayMinutes != 240 || m.Summary.HolidayWorkDays != 2 {
		t.Fatalf("月の集計: %+v", m.Summary)
	}
	if m.Summary.AbsentDays != 0 {
		t.Fatalf("使い始める前の日を欠勤に数えています: %d", m.Summary.AbsentDays)
	}
	// 記録が 1 件も無い人は、記録なしの日を数えない（入社日から数えない）
	if _, err := e.db.Write().ExecContext(e.ctx, `UPDATE employee SET hired_on = '2020-04-01' WHERE id = ?`, e.bossEmp); err != nil {
		t.Fatal(err)
	}
	bm, err := e.svc.Month(e.ctx, e.bossEmp, "2026-09")
	if err != nil {
		t.Fatal(err)
	}
	if bm.Summary.AbsentDays != 0 {
		t.Fatalf("記録の無い人の「記録なし」の日 = %d（0 のはず）", bm.Summary.AbsentDays)
	}
}

// 修正申請は承認が終わるまで勤怠を変えず、承認で反映し、却下では反映しない。
func TestCorrectionApprovalFlow(t *testing.T) {
	e := newTEnv(t)
	testfixture.Route(t, e.db, attendance.TargetCorrection, "勤怠修正", 100, "",
		testfixture.RouteStep{StepNo: 1, Name: "部長承認", ApproverKind: approval.ApproverUser, ApproverUserID: e.boss.UserID})
	e.at("2026-09-07 09:00")
	e.punch(attendance.PunchIn)
	e.at("2026-09-07 18:00")
	e.punch(attendance.PunchOut)

	e.at("2026-09-08 10:00")
	in := attendance.CorrectionInput{EmployeeID: e.satoEmp, WorkDate: "2026-09-07", ClockIn: "9:00", ClockOut: "20:00",
		Reason: "退勤を早く押してしまったため", RequestKey: "corr-key-0001"}
	id, applied, err := e.svc.RequestCorrection(e.ctx, in, e.sato)
	if err != nil || applied {
		t.Fatalf("修正の申請: applied=%v err=%v", applied, err)
	}
	d := e.day("2026-09-07")
	if d.ClockOut != "18:00" || d.PendingCorrection == nil || d.PendingCorrection.ClockOut != "20:00" {
		t.Fatalf("承認前に反映された、または申請中の表示がありません: %+v", d)
	}
	again := in
	again.RequestKey = ""
	_, _, err = e.svc.RequestCorrection(e.ctx, again, e.sato)
	e.expectCode(err, attendance.CodePending, "同じ日の二重申請")
	if id2, _, err := e.svc.RequestCorrection(e.ctx, in, e.sato); err != nil || id2 != id {
		t.Fatalf("再送が別の申請になりました: %d %d %v", id, id2, err)
	}

	req, err := e.eng.Current(e.ctx, attendance.TargetCorrection, id)
	if err != nil || req == nil {
		t.Fatalf("承認の申請が見つかりません: %v", err)
	}
	if _, err := e.eng.Act(e.ctx, approval.ActInput{RequestID: req.ID, Action: approval.ActionApprove, ActorUserID: e.boss.UserID}); err != nil {
		t.Fatalf("承認に失敗しました: %v", err)
	}
	d = e.day("2026-09-07")
	if d.ClockOut != "20:00" || d.OvertimeMinutes != 120 || d.Source != "correction" || d.PendingCorrection != nil {
		t.Fatalf("承認後に反映されていません: %+v", d)
	}
	m := e.month("2026-09")
	if len(m.Corrections) == 0 || m.Corrections[0].Status != "applied" || !strings.Contains(m.Corrections[0].Before, "18:00") {
		t.Fatalf("修正の履歴: %+v", m.Corrections)
	}

	id3, _, err := e.svc.RequestCorrection(e.ctx, attendance.CorrectionInput{EmployeeID: e.satoEmp, WorkDate: "2026-09-07",
		ClockIn: "8:00", ClockOut: "20:00", Reason: "出勤を押し忘れたため"}, e.sato)
	if err != nil {
		t.Fatal(err)
	}
	req3, _ := e.eng.Current(e.ctx, attendance.TargetCorrection, id3)
	if _, err := e.eng.Act(e.ctx, approval.ActInput{RequestID: req3.ID, Action: approval.ActionReject, ActorUserID: e.boss.UserID, Comment: "記録と合わないため"}); err != nil {
		t.Fatalf("却下に失敗しました: %v", err)
	}
	if d := e.day("2026-09-07"); d.ClockIn != "09:00" {
		t.Fatalf("却下したのに反映されました: %+v", d)
	}
	if n := e.count(`SELECT COUNT(*) FROM attendance_correction WHERE id = ? AND status = 'rejected'`, id3); n != 1 {
		t.Fatal("却下した申請の状態が「却下」になっていません")
	}
}

// 承認ルートが無いときは申請できず、準備中の行も残らない。承認を使わない設定ならその場で反映する。
func TestCorrectionWithoutRouteOrApproval(t *testing.T) {
	e := newTEnv(t)
	e.at("2026-09-08 10:00")
	in := attendance.CorrectionInput{EmployeeID: e.satoEmp, WorkDate: "2026-09-07", ClockIn: "9:00", ClockOut: "18:00", Reason: "出勤を押し忘れたため"}
	if _, _, err := e.svc.RequestCorrection(e.ctx, in, e.sato); !errors.Is(err, approval.ErrNoRoute) {
		t.Fatalf("承認ルートが無いのに申請できました: %v", err)
	}
	if n := e.count(`SELECT COUNT(*) FROM attendance_correction`); n != 0 {
		t.Fatalf("申請できなかった行が %d 件残っています", n)
	}
	if _, err := e.db.Write().ExecContext(e.ctx, `UPDATE approval_target_type SET enabled = 0 WHERE code = ?`, attendance.TargetCorrection); err != nil {
		t.Fatal(err)
	}
	if _, applied, err := e.svc.RequestCorrection(e.ctx, in, e.sato); err != nil || !applied {
		t.Fatalf("承認を使わない設定での修正: applied=%v err=%v", applied, err)
	}
	if d := e.day("2026-09-07"); d.ClockIn != "09:00" || d.WorkMinutes != 480 {
		t.Fatalf("その場で反映されていません: %+v", d)
	}
	// 未来の時刻・理由なしは受け付けない
	bad := attendance.CorrectionInput{EmployeeID: e.satoEmp, WorkDate: "2026-09-08", ClockIn: "9:00", ClockOut: "18:00", Reason: "x"}
	if _, _, err := e.svc.RequestCorrection(e.ctx, bad, e.sato); err == nil {
		t.Fatal("まだ来ていない退勤の時刻を受け付けました")
	}
	bad = attendance.CorrectionInput{EmployeeID: e.satoEmp, WorkDate: "2026-09-04", ClockIn: "9:00", ClockOut: "18:00"}
	if _, _, err := e.svc.RequestCorrection(e.ctx, bad, e.sato); err == nil {
		t.Fatal("理由の無い修正を受け付けました")
	}
}

// 月の締め: 問題のある月は締められず、締めた月は変更できない（DB でも拒否）。古い月から順に締め、新しい月から順に解除する。
func TestMonthCloseLocksAttendance(t *testing.T) {
	e := newTEnv(t)
	e.at("2026-09-28 08:00")
	e.edit("2026-09-07", "9:00", "18:00")
	e.at("2026-09-29 09:00")
	e.punch(attendance.PunchIn) // 退勤なし

	e.at("2026-10-02 09:00")
	res, err := e.svc.Close(e.ctx, allVisible, "2026-09", []int64{e.satoEmp}, e.admin)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Closed) != 0 || len(res.Skipped) != 1 || !strings.Contains(strings.Join(res.Skipped[0].Reasons, ""), "退勤の打刻が無い日") {
		t.Fatalf("退勤の無い日がある月を締められました: %+v", res)
	}
	e.edit("2026-09-29", "9:00", "18:00")
	res, err = e.svc.Close(e.ctx, allVisible, "2026-10", []int64{e.satoEmp}, e.admin)
	if err != nil || len(res.Closed) != 0 || !strings.Contains(strings.Join(res.Skipped[0].Reasons, ""), "期間がまだ終わっていません") {
		t.Fatalf("終わっていない月を締められました: %+v %v", res, err)
	}
	// 未確認の日（打刻も休暇も欠勤の登録も無い出勤日）があるうちは締められない
	res, err = e.svc.Close(e.ctx, allVisible, "2026-09", []int64{e.satoEmp}, e.admin)
	if err != nil || len(res.Closed) != 0 || !strings.Contains(strings.Join(res.Skipped[0].Reasons, ""), "未確認の日") {
		t.Fatalf("未確認の日があるのに締められました: %+v %v", res, err)
	}
	e.resolveUnconfirmed("2026-09", "")
	res, err = e.svc.Close(e.ctx, allVisible, "2026-09", []int64{e.satoEmp}, e.admin)
	if err != nil || len(res.Closed) != 1 {
		t.Fatalf("締められません: %+v %v", res, err)
	}
	if n := e.count(`SELECT work_minutes FROM attendance_month WHERE employee_id = ? AND period = '2026-09'`, e.satoEmp); n != 960 {
		t.Fatalf("締めた時点の集計の写し = %d", n)
	}

	err = e.svc.AdminEdit(e.ctx, attendance.CorrectionInput{EmployeeID: e.satoEmp, WorkDate: "2026-09-07",
		ClockIn: "9:00", ClockOut: "19:00", Reason: "締めた後の修正"}, e.admin)
	e.expectCode(err, attendance.CodeMonthClosed, "締めた月の管理者の修正")
	_, _, err = e.svc.RequestCorrection(e.ctx, attendance.CorrectionInput{EmployeeID: e.satoEmp, WorkDate: "2026-09-07",
		ClockIn: "9:00", ClockOut: "19:00", Reason: "締めた後の申請"}, e.sato)
	e.expectCode(err, attendance.CodeMonthClosed, "締めた月の修正申請")
	if _, err := e.db.Write().ExecContext(e.ctx,
		`UPDATE attendance_day SET clock_out = clock_in WHERE employee_id = ? AND work_date = '2026-09-07'`, e.satoEmp); err == nil ||
		!strings.Contains(err.Error(), "month_closed") {
		t.Fatalf("締めた月の勤怠を DB で直接変更できました: %v", err)
	}

	if err := e.svc.Reopen(e.ctx, allVisible, "2026-09", e.satoEmp, "", e.admin); err == nil {
		t.Fatal("理由なしで締めを解除できました")
	}
	if err := e.svc.Reopen(e.ctx, allVisible, "2026-09", e.satoEmp, "打刻の誤りが見つかったため", e.admin); err != nil {
		t.Fatal(err)
	}
	e.edit("2026-09-07", "9:00", "19:00")

	// 古い月から順に締める
	e.at("2026-11-02 09:00")
	e.edit("2026-10-05", "9:00", "18:00")
	res, _ = e.svc.Close(e.ctx, allVisible, "2026-10", []int64{e.satoEmp}, e.admin)
	if len(res.Closed) != 0 || !strings.Contains(strings.Join(res.Skipped[0].Reasons, ""), "前の月") {
		t.Fatalf("前の月を締めずに次の月を締められました: %+v", res)
	}
	e.resolveUnconfirmed("2026-10", "")
	for _, p := range []string{"2026-09", "2026-10"} {
		if res, err := e.svc.Close(e.ctx, allVisible, p, []int64{e.satoEmp}, e.admin); err != nil || len(res.Closed) != 1 {
			t.Fatalf("%s を締められません: %+v %v", p, res, err)
		}
	}
	// 新しい月から順に解除する
	e.expectCode(e.svc.Reopen(e.ctx, allVisible, "2026-09", e.satoEmp, "確認のため", e.admin), attendance.CodeNotReopenable, "後の月が締まっている月の解除")
	if err := e.svc.Reopen(e.ctx, allVisible, "2026-10", e.satoEmp, "確認のため", e.admin); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.Reopen(e.ctx, allVisible, "2026-09", e.satoEmp, "確認のため", e.admin); err != nil {
		t.Fatal(err)
	}
}

// 36 協定の警告は会社の設定にもとづき、設定が無ければ「未設定」とする。法令の上限を超える設定は保存できない。
func TestAgreementWarnings(t *testing.T) {
	e := newTEnv(t)
	e.at("2026-09-30 23:00")
	yes, no := true, false
	m45, m46, y360 := 45*60, 46*60, 360*60

	save := func(mut func(*attendance.Settings)) error {
		st, err := e.svc.Settings(e.ctx)
		if err != nil {
			t.Fatal(err)
		}
		mut(&st)
		return e.svc.SaveSettings(e.ctx, st, e.admin)
	}
	err := save(func(s *attendance.Settings) {
		s.AgreementEnabled, s.AgreementMonthMinutes, s.AgreementYearMinutes = &yes, &m46, &y360
	})
	var verr *biz.ValidationError
	if !errors.As(err, &verr) || verr.Fields["agreement_month_minutes"] == "" {
		t.Fatalf("法令の上限（月45時間）を超える協定の時間を保存できました: %v", err)
	}
	if err := save(func(s *attendance.Settings) {
		s.AgreementEnabled, s.AgreementMonthMinutes, s.AgreementYearMinutes = &yes, &m45, &y360
	}); err != nil {
		t.Fatal(err)
	}

	days := []string{"2026-09-01", "2026-09-02", "2026-09-03", "2026-09-04", "2026-09-07",
		"2026-09-08", "2026-09-09", "2026-09-10", "2026-09-11", "2026-09-14"}
	for _, d := range days {
		e.edit(d, "9:00", "22:00") // 時間外 4 時間
	}
	m := e.month("2026-09")
	if m.Summary.OvertimeMinutes != 2400 || !hasWarning(m.Warnings, attendance.LevelCaution, "協定の時間（月45時間）に近づいています") {
		t.Fatalf("40時間で「近づいています」が出ません: %d %+v", m.Summary.OvertimeMinutes, m.Warnings)
	}
	e.edit("2026-09-15", "9:00", "22:00")
	e.edit("2026-09-16", "9:00", "22:00")
	m = e.month("2026-09")
	if m.Summary.OvertimeMinutes != 2880 || !hasWarning(m.Warnings, attendance.LevelExceeded, "協定の時間（月45時間）を超えています") {
		t.Fatalf("48時間で「超えています」が出ません: %+v", m.Warnings)
	}

	if err := save(func(s *attendance.Settings) { s.AgreementEnabled = &no }); err != nil {
		t.Fatal(err)
	}
	if m := e.month("2026-09"); !hasWarning(m.Warnings, attendance.LevelCaution, "36協定を結んでいない設定です") {
		t.Fatalf("協定なしの設定での警告: %+v", m.Warnings)
	}
	if err := save(func(s *attendance.Settings) { s.AgreementEnabled = nil }); err != nil {
		t.Fatal(err)
	}
	if m := e.month("2026-09"); attendance.MaxLevel(m.Warnings) != attendance.LevelUnset {
		t.Fatalf("未設定のときに警告が出ています: %+v", m.Warnings)
	}

	sm100, sy720, sn := 100*60, 720*60, 6
	err = save(func(s *attendance.Settings) {
		s.AgreementEnabled, s.AgreementMonthMinutes, s.AgreementYearMinutes = &yes, &m45, &y360
		s.SpecialClause, s.SpecialMonthMinutes, s.SpecialYearMinutes, s.SpecialMonths = true, &sm100, &sy720, &sn
	})
	if !errors.As(err, &verr) || verr.Fields["special_month_minutes"] == "" {
		t.Fatalf("特別条項の月100時間（未満でない）を保存できました: %v", err)
	}
	sm80 := 80 * 60
	if err := save(func(s *attendance.Settings) {
		s.AgreementEnabled, s.AgreementMonthMinutes, s.AgreementYearMinutes = &yes, &m45, &y360
		s.SpecialClause, s.SpecialMonthMinutes, s.SpecialYearMinutes, s.SpecialMonths = true, &sm80, &sy720, &sn
	}); err != nil {
		t.Fatal(err)
	}
	if m := e.month("2026-09"); !hasWarning(m.Warnings, attendance.LevelCaution, "協定の時間（月45時間）を超えています") {
		t.Fatalf("特別条項があるときの警告: %+v", m.Warnings)
	}
}

// 勤務の型・会社カレンダーを変えても、記録のある過去の日の計算は黙って変えない。
// 変わる日は「設定の変更を反映」で前後を確かめてから反映し、反映すると休日・法定休日の区分と時間が新しい設定になる。
func TestSettingsAndCalendarRecompute(t *testing.T) {
	e := newTEnv(t)
	e.at("2026-09-14 08:00")
	for _, d := range []string{"2026-09-07", "2026-09-08", "2026-09-09", "2026-09-10", "2026-09-11"} {
		e.edit(d, "9:00", "18:00")
	}
	e.edit("2026-09-12", "9:00", "12:00")

	// 始業・終業・休憩・休日は、勤怠の設定ではなく「会社の標準」の勤務の型で変える
	st, _ := e.svc.Settings(e.ctx)
	bad := st
	bad.LegalHolidayWeekday = 6
	if msg := fieldError(t, e.svc.SaveSettings(e.ctx, bad, e.admin), "legal_holiday_weekday"); !strings.Contains(msg, "勤務の型") {
		t.Fatalf("勤怠の設定で法定休日を変えようとしたときの説明: %q", msg)
	}
	// 会社の標準の型を 9/1 から「土曜が法定休日」に変える
	e.companyVersion("2026-09-01", func(in *attendance.PatternInput) { in.LegalHolidayWeekday = 6 })
	if sat := e.day("2026-09-12"); sat.DayType != attendance.DayHoliday || sat.OvertimeMinutes != 180 {
		t.Fatalf("設定を変えただけで、記録のある過去の日の計算が変わりました: %+v", sat)
	}
	pv := e.pending()
	if pv.Count != 1 || pv.Days[0].Date != "2026-09-12" ||
		pv.Days[0].Before.DayType != attendance.DayHoliday || pv.Days[0].After.DayType != attendance.DayLegalHoliday ||
		pv.Days[0].After.Holiday != 180 || len(pv.Days[0].Changes) == 0 {
		t.Fatalf("未反映の日の前と後: %+v", pv.Days)
	}
	if res := e.applyPending(); res.Applied != 1 {
		t.Fatalf("反映の結果: %+v", res)
	}
	if sat := e.day("2026-09-12"); sat.DayType != attendance.DayLegalHoliday || sat.HolidayMinutes != 180 || sat.OvertimeMinutes != 0 {
		t.Fatalf("反映した後: %+v", sat)
	}
	if n := e.count(`SELECT COUNT(*) FROM audit_log WHERE target_type = 'attendance_recompute'`); n != 1 {
		t.Fatalf("反映が操作履歴に残っていません（%d 件）", n)
	}

	// 会社カレンダーも同じ（記録のある過去の日は、反映するまで変えない）
	if err := e.svc.SaveCalendar(e.ctx, []attendance.CalendarEntry{{Day: "2026-09-10", Kind: "holiday", Name: "創立記念日"}}, nil, e.admin); err != nil {
		t.Fatal(err)
	}
	if thu := e.day("2026-09-10"); thu.DayType != attendance.DayWorkday {
		t.Fatalf("カレンダーを変えただけで過去の日の区分が変わりました: %+v", thu)
	}
	if pv := e.pending(); pv.Count != 1 || pv.Days[0].Date != "2026-09-10" {
		t.Fatalf("カレンダーの変更の未反映の日: %+v", pv.Days)
	}
	e.applyPending()
	thu := e.day("2026-09-10")
	if thu.DayType != attendance.DayHoliday || thu.HolidayName != "創立記念日" || thu.WithinExtraMinutes != 480 {
		t.Fatalf("会社カレンダーの休日: %+v", thu)
	}
	if pv := e.pending(); pv.Count != 0 {
		t.Fatalf("反映した後も未反映の日が残っています: %+v", pv.Days)
	}

	// 古い版の設定では保存できない（同時に変更したときに上書きしない）
	st, _ = e.svc.Settings(e.ctx)
	st.WarnPercent = 90
	if err := e.svc.SaveSettings(e.ctx, st, e.admin); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.SaveSettings(e.ctx, st, e.admin); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("古い版の設定で保存できました: %v", err)
	}
}
