package attendance_test

import (
	"errors"
	"strings"
	"testing"

	"gyomu/app/internal/attendance"
)

// 2026-09-16 の決めを確かめる。
//
//   - 未確認の日（打刻も休暇も欠勤の登録も無い出勤日）は締めを止める。止めない場合をひとつずつ確かめる
//   - 欠勤は登録したものだけ数える（打刻が無いことから推測しない）
//   - 丸めは打刻そのものを書き換えない。給与計算の丸めと表示だけの丸めを分ける
//   - 一方的に不利な丸めは、理由と確認の印が無ければ保存しない（既定は丸めない）

// unconfirmedDates は、その月の未確認の日の日付。
func (e *tenv) unconfirmedDates(period string) []string {
	e.t.Helper()
	v, err := e.svc.Unconfirmed(e.ctx, allVisible, period)
	if err != nil {
		e.t.Fatalf("未確認の日を取得できません: %v", err)
	}
	out := make([]string, 0, len(v.Days))
	for _, d := range v.Days {
		out = append(out, d.Date)
	}
	return out
}

func (e *tenv) mark(emp int64, date, kind, reason string) *attendance.MarkResult {
	e.t.Helper()
	res, err := e.svc.MarkDays(e.ctx, allVisible, attendance.MarkInput{Kind: kind, Reason: reason,
		Days: []attendance.MarkDayInput{{EmployeeID: emp, Date: date}}}, e.admin)
	if err != nil {
		e.t.Fatalf("%s を「%s」にできません: %v", date, kind, err)
	}
	return res
}

func contains(list []string, want string) bool {
	for _, v := range list {
		if v == want {
			return true
		}
	}
	return false
}

// 未確認の日: 打刻も休暇も欠勤の登録も無い出勤日は締めを止める。
// 欠勤・有給・会社休日・所定休日・打刻の要らない型・確認済み・承認済みの代替記録なら止めない。
func TestUnconfirmedDaysBlockCloseExceptExplicitOnes(t *testing.T) {
	e := newTEnv(t)
	e.at("2026-09-30 20:00")
	// 9/1(火) 打刻あり／9/2(水) 有給／9/3(木) 会社休日／9/4(金) 未確認のまま
	// 9/7(月) 欠勤として登録／9/8(火) 確認済み／9/9(水) 代替記録
	e.edit("2026-09-01", "9:00", "18:00")
	e.leaveOn(e.satoEmp, "2026-09-02", "full", "approved")
	if err := e.svc.SaveCalendar(e.ctx, []attendance.CalendarEntry{{Day: "2026-09-03", Kind: "holiday", Name: "創立記念日"}}, nil, e.admin); err != nil {
		t.Fatal(err)
	}

	un := e.unconfirmedDates("2026-09")
	for _, ok := range []string{"2026-09-02", "2026-09-03", "2026-09-05", "2026-09-06"} {
		if contains(un, ok) {
			t.Fatalf("%s は未確認にしないはずです: %v", ok, un)
		}
	}
	if !contains(un, "2026-09-04") || !contains(un, "2026-09-07") {
		t.Fatalf("記録も休暇も無い出勤日が未確認になっていません: %v", un)
	}

	e.mark(e.satoEmp, "2026-09-07", attendance.MarkAbsent, "本人からの連絡（私用のため）")
	e.mark(e.satoEmp, "2026-09-08", attendance.MarkConfirmed, "打刻の押し忘れ。本人と上長に確認済み")
	e.mark(e.satoEmp, "2026-09-09", attendance.MarkAlternative, "直行直帰。出張報告書で確認")
	un = e.unconfirmedDates("2026-09")
	for _, d := range []string{"2026-09-07", "2026-09-08", "2026-09-09"} {
		if contains(un, d) {
			t.Fatalf("片づけた %s が未確認のままです: %v", d, un)
		}
	}
	// 欠勤は登録した日だけ。確認済み・代替記録は欠勤に数えない
	if d := e.day("2026-09-07"); !d.Absent || d.Unconfirmed || d.Mark == nil || d.Mark.Reason == "" {
		t.Fatalf("欠勤として登録した日: %+v", d)
	}
	for _, date := range []string{"2026-09-08", "2026-09-09"} {
		if d := e.day(date); d.Absent || d.Unconfirmed || d.Mark == nil {
			t.Fatalf("%s（欠勤にしない片づけ）: %+v", date, d)
		}
	}
	if m := e.month("2026-09"); m.Summary.AbsentDays != 1 {
		t.Fatalf("欠勤の日数は登録した 1 日のはずです: %+v", m.Summary)
	}

	// 未確認の日が残っているうちは締められない
	e.at("2026-10-02 09:00")
	res, err := e.svc.Close(e.ctx, allVisible, "2026-09", []int64{e.satoEmp}, e.admin)
	if err != nil || len(res.Closed) != 0 || !strings.Contains(strings.Join(res.Skipped[0].Reasons, ""), "未確認の日") {
		t.Fatalf("未確認の日があるのに締められました: %+v %v", res, err)
	}

	// 打刻の要らない勤務の型にすると、未確認にしない
	e.companyVersion("2026-09-01", func(in *attendance.PatternInput) { in.NoPunch = true })
	if un := e.unconfirmedDates("2026-09"); len(un) != 0 {
		t.Fatalf("打刻の要らない型の日が未確認になっています: %v", un)
	}
	if d := e.day("2026-09-04"); !d.NoPunch || d.Unconfirmed {
		t.Fatalf("打刻の要らない型の日: %+v", d)
	}
	res, err = e.svc.Close(e.ctx, allVisible, "2026-09", []int64{e.satoEmp}, e.admin)
	if err != nil || len(res.Closed) != 1 {
		t.Fatalf("打刻の要らない型にしたのに締められません: %+v %v", res, err)
	}
	// 締めた月の印は変えられない
	mres, err := e.svc.MarkDays(e.ctx, allVisible, attendance.MarkInput{Kind: attendance.MarkAbsent, Reason: "締めた月を変えようとした",
		Days: []attendance.MarkDayInput{{EmployeeID: e.satoEmp, Date: "2026-09-04"}}}, e.admin)
	if err != nil || len(mres.Skipped) != 1 || !strings.Contains(strings.Join(mres.Skipped[0].Reasons, ""), "締めた月") {
		t.Fatalf("締めた月の印を変えられました: %+v %v", mres, err)
	}
}

// 欠勤として登録した日は、給与ソフトへ渡す「控除の候補」に入る。確認済み・代替記録は入らない。
func TestRegisteredAbsenceGoesToPayrollDeduction(t *testing.T) {
	e := newTEnv(t)
	e.at("2026-09-30 20:00")
	e.edit("2026-09-01", "9:00", "18:00")
	e.mark(e.satoEmp, "2026-09-02", attendance.MarkAbsent, "本人からの連絡")
	e.mark(e.satoEmp, "2026-09-03", attendance.MarkConfirmed, "打刻の押し忘れ")
	e.at("2026-10-02 09:00")
	for _, d := range e.unconfirmedDates("2026-09") {
		e.mark(e.satoEmp, d, attendance.MarkConfirmed, "試験のため")
	}
	if res, err := e.svc.Close(e.ctx, allVisible, "2026-09", []int64{e.satoEmp}, e.admin); err != nil || len(res.Closed) != 1 {
		t.Fatalf("締められません: %+v %v", res, err)
	}
	pv, err := e.svc.PayrollMonths(e.ctx, allVisible, "2026-09", []int64{e.satoEmp})
	if err != nil || len(pv.Rows) != 1 {
		t.Fatalf("給与へ渡す値: %+v %v", pv, err)
	}
	row := pv.Rows[0]
	// 欠勤 1 日ぶんの所定（9:00〜18:00・休憩60分 = 480 分）だけが控除の候補に入る
	if row.AbsentDays != 1 || row.DeductionMinutes != 480 {
		t.Fatalf("欠勤の日数と控除対象時間: 欠勤 %d 日・控除 %d 分", row.AbsentDays, row.DeductionMinutes)
	}
}

// 丸め: 打刻そのものは書き換えない。給与計算の丸めと表示だけの丸めを分ける。
func TestRoundingKeepsPunchesAndSeparatesDisplay(t *testing.T) {
	e := newTEnv(t)
	e.at("2026-09-07 08:53")
	e.punch(attendance.PunchIn)
	e.at("2026-09-07 18:07")
	e.punch(attendance.PunchOut)

	// 既定は丸めない
	base := e.day("2026-09-07")
	if base.ClockIn != "08:53" || base.ClockOut != "18:07" || base.WorkMinutes != 494 ||
		base.DisplayIn != "" || base.DisplayOut != "" {
		t.Fatalf("既定（丸めない）: %+v", base)
	}

	// 表示だけの丸め: 計算は変わらず、打刻のほかに「表示の時刻」を添える
	e.companyVersion("2026-09-01", func(in *attendance.PatternInput) {
		in.Rounding = attendance.Rounding{Display: attendance.RoundPair{
			In: attendance.RoundRule{Unit: 15, Dir: attendance.RoundDown}, Out: attendance.RoundRule{Unit: 15, Dir: attendance.RoundUp}}}
		in.RoundingReason = "勤務表の見た目を 15 分単位にそろえるため"
	})
	e.applyPending()
	d := e.day("2026-09-07")
	if d.ClockIn != "08:53" || d.ClockOut != "18:07" || d.WorkMinutes != 494 {
		t.Fatalf("表示の丸めで計算や打刻が変わりました: %+v", d)
	}
	if d.DisplayIn != "08:45" || d.DisplayOut != "18:15" {
		t.Fatalf("表示の丸めの時刻: %+v", d)
	}

	// 給与計算の丸め: 労働時間は変わるが、打刻の記録そのものは変わらない
	e.companyVersion("2026-09-01", func(in *attendance.PatternInput) {
		in.Rounding = attendance.Rounding{
			In:  attendance.RoundRule{Unit: 15, Dir: attendance.RoundDown},
			Out: attendance.RoundRule{Unit: 15, Dir: attendance.RoundUp}}
		in.RoundingReason = "就業規則のとおり 15 分単位で計算するため"
	})
	e.applyPending()
	d = e.day("2026-09-07")
	if d.ClockIn != "08:53" || d.ClockOut != "18:07" {
		t.Fatalf("丸めで打刻の表示が書き換わりました: %+v", d)
	}
	if d.WorkMinutes != 510 {
		t.Fatalf("給与計算の丸めが効いていません（8:45〜18:15 − 休憩60分 = 510 分）: %d", d.WorkMinutes)
	}
	// 打刻の表（attendance_punch）と勤怠の記録（attendance_day）の時刻は、丸める前のまま
	var in, out string
	if err := e.db.Read().QueryRowContext(e.ctx,
		`SELECT COALESCE(clock_in, ''), COALESCE(clock_out, '') FROM attendance_day WHERE employee_id = ? AND work_date = '2026-09-07'`,
		e.satoEmp).Scan(&in, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(in, "T23:53") || !strings.Contains(out, "T09:07") {
		t.Fatalf("勤怠の記録の時刻が丸められています: 出勤 %q・退勤 %q", in, out)
	}
	if n := e.count(`SELECT COUNT(*) FROM attendance_punch WHERE employee_id = ? AND punched_at LIKE '%T23:53%'`, e.satoEmp); n != 1 {
		t.Fatalf("打刻の記録が丸められています（%d 件）", n)
	}
}

// 丸めの決まり: 理由が要る。労働者に一方的に不利な丸めは、確認の印が無ければ保存しない（既定は丸めない）。
func TestRoundingNeedsReasonAndOneSidedNeedsAcknowledgement(t *testing.T) {
	e := newTEnv(t)
	e.at("2026-09-07 08:00")
	id, _ := e.companyPattern()
	base := func() attendance.PatternInput {
		return attendance.PatternInput{EffectiveFrom: "2026-09-01", WorkStart: "09:00", WorkEnd: "18:00",
			BreakMinutes: 60, AutoBreak: true, WorkWeekdays: []int{1, 2, 3, 4, 5}, LegalHolidayWeekday: 0,
			UseCompanyCalendar: true, LateEarlyRule: attendance.LateEarlyScheduled}
	}
	// 既定（作ったばかりの会社の標準）は丸めない
	if _, cur := e.companyPattern(); cur.Rounding.In.Unit != 0 || cur.Rounding.Out.Unit != 0 ||
		cur.Rounding.Display.In.Unit != 0 || cur.Rounding.Display.Out.Unit != 0 || cur.RoundingReason != "" {
		t.Fatalf("既定で丸めが入っています: %+v", cur.Rounding)
	}

	// 理由が無ければ保存できない
	in := base()
	in.Rounding = attendance.Rounding{In: attendance.RoundRule{Unit: 15, Dir: attendance.RoundDown}}
	if msg := fieldError(t, mustFail(t, e, id, in), "rounding_reason"); !strings.Contains(msg, "理由") {
		t.Fatalf("丸めの理由の説明: %q", msg)
	}

	// 一方的に不利な丸め（短く数えるだけ）は、確認の印が無ければ保存できない
	in = base()
	in.Rounding = attendance.Rounding{
		In:  attendance.RoundRule{Unit: 15, Dir: attendance.RoundUp},
		Out: attendance.RoundRule{Unit: 15, Dir: attendance.RoundDown}}
	in.RoundingReason = "15 分単位で運用するため"
	if msg := fieldError(t, mustFail(t, e, id, in), "rounding"); !strings.Contains(msg, "一方的に不利") {
		t.Fatalf("一方的に不利な丸めの説明: %q", msg)
	}
	in.RoundingAcknowledged = true
	res, err := e.svc.AddPatternVersion(e.ctx, allVisible, false, id, in, e.admin)
	if err != nil {
		t.Fatalf("確認の印を付けても保存できません: %v", err)
	}
	if len(res.Warnings) == 0 {
		t.Fatalf("不利な丸めの注意が返りません: %+v", res)
	}
	// 会社の設定の画面に、丸めの一覧と履歴（適用期間・理由）が出る
	v, err := e.svc.SettingsView(e.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if v.Rounding == nil || !v.Rounding.Any || len(v.Rounding.Rules) != 1 {
		t.Fatalf("丸めの一覧: %+v", v.Rounding)
	}
	r := v.Rounding.Rules[0]
	if !r.OneSided || r.Reason != "15 分単位で運用するため" || r.EffectiveFrom != "2026-09-01" || !r.Current {
		t.Fatalf("丸めの履歴の 1 件: %+v", r)
	}
	if v.Rounding.NotAdded == "" {
		t.Fatal("根拠を確かめられず入れなかった丸めの説明がありません")
	}
}

// mustFail は勤務の型の版の保存が断られることを確かめ、そのエラーを返す。
func mustFail(t *testing.T, e *tenv, patternID int64, in attendance.PatternInput) error {
	t.Helper()
	_, err := e.svc.AddPatternVersion(e.ctx, allVisible, false, patternID, in, e.admin)
	if err == nil {
		t.Fatal("保存できてしまいました")
	}
	return err
}

// 勤怠の設定から「勤務の型」へ移した項目は、機械で分かる印と行き先つきで断り、
// 自動の移行の前と後を設定の画面で見せる。
func TestSettingsMovedToWorkPatternsAndMigrationView(t *testing.T) {
	e := newTEnv(t)
	e.at("2026-09-07 08:00")
	st, err := e.svc.Settings(e.ctx)
	if err != nil {
		t.Fatal(err)
	}
	bad := st
	bad.WorkStart = "10:00"
	err = e.svc.SaveSettings(e.ctx, bad, e.admin)
	var moved *attendance.MovedError
	if !errors.As(err, &moved) {
		t.Fatalf("機械で分かる印がありません: %v", err)
	}
	if moved.Code != attendance.CodeMovedToPatterns || moved.Where != "/attendance/patterns" || moved.Fields["work_start"] == "" {
		t.Fatalf("移した項目の応答: %+v", moved)
	}
	// これまでどおり、入力の誤り（422・項目ごとの説明）としても扱える
	if msg := fieldError(t, err, "work_start"); !strings.Contains(msg, "勤務の型") {
		t.Fatalf("項目ごとの説明: %q", msg)
	}

	v, err := e.svc.SettingsView(e.ctx)
	if err != nil {
		t.Fatal(err)
	}
	m := v.Migration
	if m == nil || !m.Done || m.Where != "/attendance/patterns" || len(m.Rows) < 6 {
		t.Fatalf("移行の前と後: %+v", m)
	}
	rows := map[string][2]string{}
	for _, r := range m.Rows {
		rows[r.Label] = [2]string{r.Before, r.After}
	}
	for _, label := range []string{"始業", "終業", "休憩", "所定労働時間", "出勤の曜日", "休日の曜日", "法定休日"} {
		if _, ok := rows[label]; !ok {
			t.Fatalf("移行の一覧に「%s」がありません: %+v", label, m.Rows)
		}
	}
	if got := rows["始業"]; got[0] != st.WorkStart || got[1] != st.WorkStart {
		t.Fatalf("始業の前と後（移行で計算は変わらない）: %v", got)
	}
	if m.Changed {
		t.Fatal("版を足していないのに「移行のあとに変えた」になっています")
	}
	// 版を足すと、移行のときの中身と、いまの中身が分かれる
	e.companyVersion("2026-09-01", func(in *attendance.PatternInput) { in.WorkStart, in.WorkEnd = "10:00", "19:00" })
	v, err = e.svc.SettingsView(e.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if v.Migration == nil || !v.Migration.Changed || len(v.Migration.Versions) != 2 {
		t.Fatalf("移行のあとに版を足したとき: %+v", v.Migration)
	}
}

// 締めの解除・締め直しの権限は、締めの権限を持っているだけでは付かない（更新のときも自動で付けない）。
// 既定で持つのは管理者の役割だけで、権限を外せば管理者でも締め直せない。
func TestReclosePermissionIsSeparateFromClose(t *testing.T) {
	e := newTEnv(t)
	rows, err := e.db.Read().QueryContext(e.ctx, `
        SELECT r.code FROM role_permission p JOIN role r ON r.id = p.role_id
        WHERE p.permission = 'attendance.month:reclose' ORDER BY r.code`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var codes []string
	for rows.Next() {
		var code string
		if err := rows.Scan(&code); err != nil {
			t.Fatal(err)
		}
		codes = append(codes, code)
	}
	if strings.Join(codes, ",") != "admin" {
		t.Fatalf("締めの解除・締め直しの権限を持つ役割: %v（管理者だけのはず）", codes)
	}
	// 締めの権限だけを持つ役割を作っても、締め直しの権限は付かない
	e.exec(`INSERT INTO role (code, name, is_system, created_at, updated_at) VALUES ('closer', '締めだけ', 0, '', '')`)
	e.exec(`INSERT INTO role_permission (role_id, permission, scope)
	        SELECT id, 'attendance.month:close', 'all' FROM role WHERE code = 'closer'`)
	if n := e.count(`SELECT COUNT(*) FROM role_permission p JOIN role r ON r.id = p.role_id
	                 WHERE r.code = 'closer' AND p.permission = 'attendance.month:reclose'`); n != 0 {
		t.Fatalf("締めの権限を足しただけで締め直しの権限が付きました（%d 件）", n)
	}
}
