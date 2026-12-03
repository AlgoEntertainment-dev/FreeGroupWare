package attendance_test

import (
	"fmt"
	"strings"
	"testing"

	"gyomu/app/internal/approval"
	"gyomu/app/internal/attendance"
	"gyomu/app/internal/modules"
	"gyomu/app/internal/testfixture"
)

// enableAttendance は勤怠の機能を有効にする（見回りは、勤怠の機能を使っている会社だけで動く）。
func (e *tenv) enableAttendance() {
	e.t.Helper()
	if _, err := modules.Enable(e.ctx, e.db, modules.Attendance, true, nil); err != nil {
		e.t.Fatalf("勤怠の機能を有効にできません: %v", err)
	}
}

// 36 協定の上限に近づいた・超えたときのお知らせ（open-issues P3-8）を、実際の DB で確かめる。

type notice struct {
	title, body, severity, link string
}

func (e *tenv) notices(userID int64) []notice {
	e.t.Helper()
	rows, err := e.db.Read().QueryContext(e.ctx, `
        SELECT n.title, n.body, n.severity, n.link_path FROM notification n
        JOIN notification_recipient r ON r.notification_id = n.id
        WHERE r.user_id = ? AND n.kind = ? ORDER BY n.id`, userID, attendance.NotifyKindOvertime)
	if err != nil {
		e.t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var out []notice
	for rows.Next() {
		var n notice
		if err := rows.Scan(&n.title, &n.body, &n.severity, &n.link); err != nil {
			e.t.Fatal(err)
		}
		out = append(out, n)
	}
	return out
}

func (e *tenv) agreement(month, year int) {
	e.t.Helper()
	yes := true
	if err := e.saveSettings(func(s *attendance.Settings) {
		s.AgreementEnabled, s.AgreementMonthMinutes, s.AgreementYearMinutes = &yes, &month, &year
	}); err != nil {
		e.t.Fatal(err)
	}
}

// septDays は 2026 年 9 月の出勤日。9:00〜22:00 の勤務は 1 日に時間外 4 時間（週 40 時間は超えない）。
var septDays = []string{"2026-09-01", "2026-09-02", "2026-09-03", "2026-09-04", "2026-09-07",
	"2026-09-08", "2026-09-09", "2026-09-10", "2026-09-11", "2026-09-14", "2026-09-15", "2026-09-16", "2026-09-17"}

// 月の協定の時間の 80% に達したら「近づいています」、超えたら「超えました」を、本人と、
// その人の勤怠を見る立場の人（管理者・同じ部署の部門長）へ 1 回ずつ知らせる。
func TestOvertimeAlertThresholdsAndRecipients(t *testing.T) {
	e := newTEnv(t)
	var dept int64
	if err := e.db.Read().QueryRowContext(e.ctx, `SELECT department_id FROM employee WHERE id = ?`, e.satoEmp).Scan(&dept); err != nil {
		t.Fatal(err)
	}
	otherDept := testfixture.Department(t, e.db, "S02", "営業部", 0)
	otherBoss := testfixture.User(t, e.db, "boss2", "高橋 次郎", testfixture.Employee(t, e.db, "E003", "高橋", "次郎", otherDept), "approver")
	viewer := testfixture.User(t, e.db, "viewer", "閲覧 三郎", testfixture.Employee(t, e.db, "E004", "閲覧", "三郎", dept), "viewer")
	inactive := testfixture.User(t, e.db, "admin2", "元の管理者", 0, "admin")
	if _, err := e.db.Write().ExecContext(e.ctx, `UPDATE app_user SET is_active = 0 WHERE id = ?`, inactive); err != nil {
		t.Fatal(err)
	}

	e.agreement(45*60, 360*60)
	e.at("2026-09-30 23:00")
	for _, d := range septDays[:8] {
		e.edit(d, "9:00", "22:00")
	}
	if n := len(e.notices(e.sato.UserID)); n != 0 {
		t.Fatalf("32時間（80%%未満）でお知らせが届きました: %d 件", n)
	}

	e.edit(septDays[8], "9:00", "22:00") // 36 時間 = 45 時間の 80%
	self := e.notices(e.sato.UserID)
	link := fmt.Sprintf("/attendance?employee_id=%d&period=2026-09", e.satoEmp)
	if len(self) != 1 || self[0].title != "時間外労働が36協定の月の上限（45時間）の80%に近づいています" ||
		!strings.Contains(self[0].body, "2026年9月分の時間外労働は 36時間 です（上限まで あと 9時間）") ||
		self[0].severity != "warn" || self[0].link != link {
		t.Fatalf("本人へのお知らせ: %+v", self)
	}
	for _, uid := range []int64{e.boss.UserID, e.admin.UserID} {
		got := e.notices(uid)
		if len(got) != 1 || got[0].title != "佐藤 花子 さんの時間外労働が36協定の月の上限（45時間）の80%に近づいています" || got[0].link != link {
			t.Fatalf("勤怠を見る立場の人（ユーザー %d）へのお知らせ: %+v", uid, got)
		}
	}
	for _, uid := range []int64{otherBoss, viewer, inactive} {
		if got := e.notices(uid); len(got) != 0 {
			t.Fatalf("届くはずの無い人（ユーザー %d）に届きました: %+v", uid, got)
		}
	}

	// 同じ月・同じ段階は 1 回だけ（その後の修正・直し直しでは送らない）
	e.edit(septDays[9], "9:00", "22:00")
	e.edit(septDays[9], "9:00", "22:30")
	e.edit(septDays[10], "9:00", "22:00") // 44 時間 30 分
	if n := len(e.notices(e.sato.UserID)); n != 1 {
		t.Fatalf("同じ段階のお知らせが %d 件になりました", n)
	}

	// 超えたら「超えました」を 1 回
	e.edit(septDays[11], "9:00", "22:00") // 48 時間 30 分
	e.edit(septDays[12], "9:00", "22:00") // 52 時間 30 分
	self = e.notices(e.sato.UserID)
	if len(self) != 2 || self[1].title != "時間外労働が36協定の月の上限（45時間）を超えました" ||
		!strings.Contains(self[1].body, "48時間30分 です（3時間30分 超えています）") || self[1].severity != "critical" {
		t.Fatalf("超えたときのお知らせ: %+v", self)
	}
	if got := e.notices(e.boss.UserID); len(got) != 2 || got[1].title != "佐藤 花子 さんの時間外労働が36協定の月の上限（45時間）を超えました" {
		t.Fatalf("部門長へのお知らせ: %+v", got)
	}
	for _, n := range append(self, e.notices(e.admin.UserID)...) {
		if strings.Contains(n.title+n.body, "違反") {
			t.Errorf("お知らせが断定しています: %+v", n)
		}
	}
	if n := e.count(`SELECT COUNT(*) FROM attendance_overtime_alert WHERE employee_id = ? AND period = '2026-09'`, e.satoEmp); n != 2 {
		t.Fatalf("送った印 = %d 件（想定 2 件）", n)
	}
}

// 月が替わると、新しい月の分をもう一度知らせる。
func TestOvertimeAlertMonthRollover(t *testing.T) {
	e := newTEnv(t)
	e.agreement(45*60, 360*60)
	e.at("2026-09-30 23:00")
	for _, d := range septDays[:9] {
		e.edit(d, "9:00", "22:00") // 9 月 36 時間
	}
	e.at("2026-10-31 23:00")
	for _, d := range []string{"2026-10-01", "2026-10-02", "2026-10-05", "2026-10-06", "2026-10-07",
		"2026-10-08", "2026-10-09", "2026-10-12", "2026-10-13"} {
		e.edit(d, "9:00", "22:00") // 10 月 36 時間（年 72 時間は 360 時間の 80% 未満）
	}
	got := e.notices(e.sato.UserID)
	if len(got) != 2 || !strings.Contains(got[0].body, "2026年9月分") || !strings.Contains(got[1].body, "2026年10月分") ||
		got[1].title != "時間外労働が36協定の月の上限（45時間）の80%に近づいています" ||
		!strings.HasSuffix(got[1].link, "period=2026-10") {
		t.Fatalf("月が替わったときのお知らせ: %+v", got)
	}
}

// 36 協定が未設定・結んでいない設定ならお知らせしない。見回り（ScanOvertime）は協定の時間を入れた後の分を拾い、
// 年の上限は、上回っている間は月に 1 回まで知らせる（時計は差し替えて確かめる）。
func TestOvertimeAlertScanAndYearLimit(t *testing.T) {
	e := newTEnv(t)
	if res, err := e.svc.ScanOvertime(e.ctx); err != nil || res.Checked != 0 {
		t.Fatalf("勤怠の機能を使っていない会社で見回りました: %+v %v", res, err)
	}
	e.enableAttendance()
	e.at("2026-10-31 23:00")
	for _, d := range septDays[:10] {
		e.edit(d, "9:00", "22:00") // 9 月 40 時間
	}
	if n := len(e.notices(e.sato.UserID)); n != 0 {
		t.Fatalf("36協定が未設定なのにお知らせしました: %d 件", n)
	}
	no := false
	if err := e.saveSettings(func(s *attendance.Settings) { s.AgreementEnabled = &no }); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{"2026-10-01", "2026-10-02", "2026-10-05"} {
		e.edit(d, "9:00", "22:00") // 10 月 12 時間（年 52 時間）
	}
	if res, err := e.svc.ScanOvertime(e.ctx); err != nil || res.Notified != 0 || len(e.notices(e.sato.UserID)) != 0 {
		t.Fatalf("36協定を結んでいない設定でお知らせしました: %+v %v", res, err)
	}

	e.agreement(45*60, 60*60) // 年 60 時間（80% = 48 時間）。設定を保存しただけでは送らない
	if n := len(e.notices(e.sato.UserID)); n != 0 {
		t.Fatalf("設定の保存でお知らせしました: %d 件", n)
	}
	res, err := e.svc.ScanOvertime(e.ctx)
	if err != nil || res.Checked != 1 || res.Notified != 2 {
		t.Fatalf("見回り（10 月）: %+v %v", res, err)
	}
	if res, err := e.svc.ScanOvertime(e.ctx); err != nil || res.Notified != 0 {
		t.Fatalf("2 回目の見回りで二重にお知らせしました: %+v %v", res, err)
	}
	e.at("2026-11-02 09:00")
	if res, err := e.svc.ScanOvertime(e.ctx); err != nil || res.Notified != 2 {
		t.Fatalf("見回り（11 月）: %+v %v", res, err)
	}
	if res, err := e.svc.ScanOvertime(e.ctx); err != nil || res.Notified != 0 {
		t.Fatalf("11 月の 2 回目の見回り: %+v %v", res, err)
	}
	got := e.notices(e.sato.UserID)
	if len(got) != 2 || got[0].title != "時間外労働が36協定の年の上限（60時間）の80%に近づいています" ||
		!strings.Contains(got[0].body, "2026年4月分から2026年10月分までの時間外労働の合計は 52時間 です（上限まで あと 8時間）") ||
		!strings.Contains(got[1].body, "2026年4月分から2026年11月分まで") {
		t.Fatalf("年の上限のお知らせ: %+v", got)
	}
	if got := e.notices(e.boss.UserID); len(got) != 2 || !strings.HasPrefix(got[0].title, "佐藤 花子 さんの時間外労働が36協定の年の上限（60時間）") {
		t.Fatalf("部門長への年の上限のお知らせ: %+v", got)
	}
}

// 退勤の打刻と、承認で反映した修正でも確かめる。お知らせを作れなくても、打刻は止めない。
func TestOvertimeAlertOnPunchAndApproval(t *testing.T) {
	e := newTEnv(t)
	testfixture.Route(t, e.db, attendance.TargetCorrection, "勤怠修正", 100, "",
		testfixture.RouteStep{StepNo: 1, Name: "部長承認", ApproverKind: approval.ApproverUser, ApproverUserID: e.boss.UserID})
	e.agreement(45*60, 360*60)
	e.at("2026-09-11 08:00")
	for _, d := range septDays[:8] {
		e.edit(d, "9:00", "22:00") // 32 時間
	}
	e.at("2026-09-11 09:00")
	e.punch(attendance.PunchIn)
	e.at("2026-09-11 22:00")
	e.punch(attendance.PunchOut) // 36 時間
	if got := e.notices(e.sato.UserID); len(got) != 1 || !strings.Contains(got[0].title, "80%に近づいています") {
		t.Fatalf("退勤の打刻でお知らせしません: %+v", got)
	}

	e.at("2026-09-15 23:59")
	e.edit("2026-09-15", "9:00", "22:00") // 40 時間
	id, applied, err := e.svc.RequestCorrection(e.ctx, attendance.CorrectionInput{EmployeeID: e.satoEmp, WorkDate: "2026-09-14",
		ClockIn: "9:00", ClockOut: "23:30", Reason: "打刻を忘れたため"}, e.sato)
	if err != nil || applied {
		t.Fatalf("修正の申請: %v %v", applied, err)
	}
	if n := len(e.notices(e.sato.UserID)); n != 1 {
		t.Fatalf("承認の前にお知らせしました: %d 件", n)
	}
	req, err := e.eng.Current(e.ctx, attendance.TargetCorrection, id)
	if err != nil || req == nil {
		t.Fatalf("承認の申請が見つかりません: %v", err)
	}
	if _, err := e.eng.Act(e.ctx, approval.ActInput{RequestID: req.ID, Action: approval.ActionApprove, ActorUserID: e.boss.UserID}); err != nil {
		t.Fatalf("承認に失敗しました: %v", err)
	}
	if got := e.notices(e.sato.UserID); len(got) != 2 || got[1].title != "時間外労働が36協定の月の上限（45時間）を超えました" {
		t.Fatalf("承認で反映した修正でお知らせしません: %+v", got)
	}

	// お知らせの記録が作れない状態（故障）でも、打刻と修正は止めない
	if _, err := e.db.Write().ExecContext(e.ctx, `DROP TABLE attendance_overtime_alert`); err != nil {
		t.Fatal(err)
	}
	e.at("2026-09-16 09:00")
	e.punch(attendance.PunchIn)
	e.at("2026-09-16 22:00")
	if st := e.punch(attendance.PunchOut); st.State != "done" {
		t.Fatalf("お知らせを作れないときに退勤できません: %+v", st)
	}
	e.at("2026-09-17 23:00")
	e.edit("2026-09-17", "9:00", "22:00")
	if d := e.day("2026-09-17"); d.OvertimeMinutes != 240 {
		t.Fatalf("お知らせを作れないときの修正: %+v", d)
	}
	if n := len(e.notices(e.sato.UserID)); n != 2 {
		t.Fatalf("お知らせの数が変わりました: %d 件", n)
	}
}
