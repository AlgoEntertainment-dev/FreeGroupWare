package attendance_test

import (
	"strings"
	"testing"

	"gyomu/app/internal/attendance"
	"gyomu/app/internal/biz"
)

// 変形労働時間制（1 か月単位: 労基法32条の2 / 1 年単位: 労基法32条の4・施行規則12条の4）。
//
// 確かめること: 確定する前は計算しない・日→週→対象期間の三段階・法令上の限度で確定を断る・
// 確定後の変更には権限と理由が要る・途中退職・締めと締め直し。

// variablePattern は変形労働時間制の勤務の型を作る（所定 8 時間・月〜金・法定休日は日曜）。
func (e *tenv) variablePattern(name, system string, mut func(*attendance.PatternInput)) int64 {
	e.t.Helper()
	return e.pattern(name, func(in *attendance.PatternInput) {
		in.WorkSystem = system
		in.Variable = attendance.VariableParams{Months: 1, StartPeriod: "2026-10"}
		if system == attendance.WorkSystemVariableYear {
			in.Variable.Months = 12
			in.Variable.AgreementExpiresOn = "2027-09-30"
		}
		in.WorkStart, in.WorkEnd, in.BreakMinutes, in.AutoBreak = "09:00", "18:00", 60, true
		in.WorkWeekdays = []int{1, 2, 3, 4, 5}
		in.LegalHolidayWeekday, in.UseCompanyCalendar = 0, false
		if mut != nil {
			mut(in)
		}
	})
}

// setShift はシフト（前もって決めた勤務日・勤務時間）を入れる。
func (e *tenv) setShift(emp int64, canChange bool, reason string, days ...attendance.ShiftInput) error {
	e.t.Helper()
	_, err := e.svc.SaveShifts(e.ctx, allVisible, canChange,
		attendance.ShiftSaveInput{EmployeeID: emp, Set: days, ChangeReason: reason}, e.admin)
	return err
}

func workShift(date, start, end string) attendance.ShiftInput {
	return attendance.ShiftInput{Date: date, Kind: attendance.ShiftWork, WorkStart: start, WorkEnd: end, BreakMinutes: 60}
}

// fixPeriod は期間を確定する。
func (e *tenv) fixPeriod(id int64, canChange bool, reason string) (*attendance.SystemPeriodResult, error) {
	e.t.Helper()
	return e.svc.FixSystemPeriod(e.ctx, allVisible, canChange, id, reason, e.admin)
}

// ---------------------------------------------------------------------------
// 確定していないうちは、対象期間の時間外を計算しない
// ---------------------------------------------------------------------------

func TestVariableMonthNotFixedIsNotComputed(t *testing.T) {
	e := newTEnv(t)
	e.at("2026-11-02 08:00")
	p := e.variablePattern("1か月単位", attendance.WorkSystemVariableMonth, nil)
	e.assignEmployee(e.satoEmp, p, "2026-10-01")
	e.systemPeriod(p, 0, 0)
	e.hire(e.satoEmp, "2026-10-01", "")

	// 所定 10 時間の日に 10 時間働いた（確定していれば時間外にならない日）
	if err := e.setShift(e.satoEmp, false, "", workShift("2026-10-05", "09:00", "20:00")); err != nil {
		t.Fatal(err)
	}
	e.editFor(e.satoEmp, "2026-10-05", "09:00", "20:00", false)
	d := e.dayOf(e.satoEmp, "2026-10-05")
	if d.OvertimeMinutes != 0 {
		t.Fatalf("確定前は時間外を数えないはずが %d 分です", d.OvertimeMinutes)
	}
	m := e.monthOf(e.satoEmp, "2026-10")
	if !containsText(m.SystemNotices, "確定していない") {
		t.Fatalf("確定していないことの知らせがありません: %v", m.SystemNotices)
	}
	if !containsText(m.SystemNotices, "行政解釈") {
		t.Fatalf("三段階の判定が行政解釈であることの知らせがありません: %v", m.SystemNotices)
	}
}

// ---------------------------------------------------------------------------
// 日→週→対象期間の三段階
// ---------------------------------------------------------------------------

// 前もって 10 時間と決めた日は 10 時間まで時間外にならず、超えた分だけ 1 日の時間外になる。
// 8 時間と決めた日は 8 時間を超えた分が時間外になる。週は、決めた所定の合計と 40 時間の大きいほうで見る。
func TestVariableMonthThreeStageOvertime(t *testing.T) {
	e := newTEnv(t)
	e.at("2026-11-02 08:00")
	p := e.variablePattern("1か月単位", attendance.WorkSystemVariableMonth, nil)
	e.assignEmployee(e.satoEmp, p, "2026-10-01")
	id := e.systemPeriod(p, 0, 0)
	e.hire(e.satoEmp, "2026-10-01", "")

	// 10/5（月）〜10/9（金）: 月・火は 10 時間、水・木は 8 時間、金は休み（所定の合計 36 時間）
	if err := e.setShift(e.satoEmp, false, "",
		workShift("2026-10-05", "09:00", "20:00"), workShift("2026-10-06", "09:00", "20:00"),
		workShift("2026-10-07", "09:00", "18:00"), workShift("2026-10-08", "09:00", "18:00"),
		attendance.ShiftInput{Date: "2026-10-09", Kind: attendance.ShiftOff}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.fixPeriod(id, false, "対象期間が始まっているため（試験）"); err != nil {
		t.Fatalf("確定できません: %v", err)
	}

	// 月: 10 時間の所定どおり → 時間外なし
	e.editFor(e.satoEmp, "2026-10-05", "09:00", "20:00", false)
	if got := e.dayOf(e.satoEmp, "2026-10-05").OvertimeMinutes; got != 0 {
		t.Fatalf("所定 10 時間の日に 10 時間働いて時間外 %d 分です（0 のはず）", got)
	}
	// 火: 11 時間働いた → 1 日の時間外 60 分（所定 10 時間を超えた分）
	e.editFor(e.satoEmp, "2026-10-06", "09:00", "21:00", false)
	if got := e.dayOf(e.satoEmp, "2026-10-06").OvertimeMinutes; got != 60 {
		t.Fatalf("所定 10 時間の日に 11 時間働いて時間外 %d 分です（60 分のはず）", got)
	}
	// 水: 所定 8 時間の日に 9 時間 → 1 日の時間外 60 分（法定の 8 時間を超えた分）
	e.editFor(e.satoEmp, "2026-10-07", "09:00", "19:00", false)
	if got := e.dayOf(e.satoEmp, "2026-10-07").OvertimeMinutes; got != 60 {
		t.Fatalf("所定 8 時間の日に 9 時間働いて時間外 %d 分です（60 分のはず）", got)
	}
	// 木: 所定 8 時間の日に 8 時間 → 週の合計は 10+10+8+8 = 36 時間（法定内で、週の時間外は無い）
	e.editFor(e.satoEmp, "2026-10-08", "09:00", "18:00", false)
	if got := e.dayOf(e.satoEmp, "2026-10-08").OvertimeMinutes; got != 0 {
		t.Fatalf("週の合計が 40 時間以内なのに時間外 %d 分です", got)
	}
	// 金（休みの日）に 8 時間働いた → 週の合計が 44 時間になり、超えた 4 時間が週の時間外
	e.editFor(e.satoEmp, "2026-10-09", "09:00", "18:00", false)
	if got := e.dayOf(e.satoEmp, "2026-10-09").OvertimeMinutes; got != 4*60 {
		t.Fatalf("週の時間外が %d 分です（4 時間のはず）", got)
	}
	m := e.monthOf(e.satoEmp, "2026-10")
	if m.Summary.OvertimeMinutes != 60+60+4*60 {
		t.Fatalf("月の時間外が %d 分です（6 時間のはず）", m.Summary.OvertimeMinutes)
	}
}

// 対象期間の総枠を超えた分は、日・週で数えた分を差し引いて、期間の時間外として数える。
func TestVariableMonthPeriodFrame(t *testing.T) {
	e := newTEnv(t)
	e.at("2026-11-02 08:00")
	p := e.variablePattern("1か月単位", attendance.WorkSystemVariableMonth, nil)
	e.assignEmployee(e.satoEmp, p, "2026-10-01")
	id := e.systemPeriod(p, 0, 0)
	// 10/25 入社 → 対象期間のうち在籍は 7 日（10/25〜10/31）、総枠は 40 時間。所定は月〜金の 5 日 × 8 時間
	e.hire(e.satoEmp, "2026-10-25", "")
	if _, err := e.fixPeriod(id, false, "試験のため"); err != nil {
		t.Fatalf("確定できません: %v", err)
	}
	// 10/26〜10/30 の 5 日、所定 8 時間の日に 9 時間ずつ（45 時間）
	e.workDays(e.satoEmp, "2026-10-26", 5, "09:00", "19:00")

	s := settlementOf(e.monthOf(e.satoEmp, "2026-10"), attendance.SettlePeriod)
	if s == nil {
		t.Fatal("対象期間の精算がありません")
	}
	if s.FrameMinutes != 40*60 {
		t.Fatalf("総枠が %d 分です（40 時間のはず）", s.FrameMinutes)
	}
	if s.WorkMinutes != 45*60 {
		t.Fatalf("労働時間が %d 分です（45 時間のはず）", s.WorkMinutes)
	}
	if s.CountedMinutes != 5*60 {
		t.Fatalf("日・週で数えた分が %d 分です（5 時間のはず）", s.CountedMinutes)
	}
	if s.OverMinutes != 0 {
		t.Fatalf("期間の時間外が %d 分です（45 − 5 − 40 = 0 のはず）", s.OverMinutes)
	}
	if !s.Partial {
		t.Fatal("途中入社の印が立っていません")
	}
	if !containsText(s.Notes, "行政解釈") && !strings.Contains(s.Basis, "行政解釈") {
		t.Fatalf("三段階の判定が行政解釈であることが示されていません: %s / %v", s.Basis, s.Notes)
	}
}

// ---------------------------------------------------------------------------
// 1 年単位の限度（施行規則12条の4）
// ---------------------------------------------------------------------------

func TestVariableYearPlanLimitsRefused(t *testing.T) {
	cases := []struct {
		name  string
		want  string
		shift []attendance.ShiftInput
	}{
		{"1日10時間を超える", "1日の労働時間が10時間を超える日があります",
			[]attendance.ShiftInput{workShift("2026-10-05", "09:00", "21:00")}}, // 11 時間
		{"1週52時間を超える", "1週間の労働時間が52時間を超える週があります",
			[]attendance.ShiftInput{ // 10/1(木)から 7 日で 54 時間
				workShift("2026-10-01", "09:00", "19:00"), workShift("2026-10-02", "09:00", "19:00"),
				workShift("2026-10-03", "09:00", "19:00"), workShift("2026-10-04", "09:00", "19:00"),
				workShift("2026-10-05", "09:00", "19:00"), workShift("2026-10-06", "09:00", "19:00"),
			}},
		{"連続して7日勤務", "連続して勤務する日が限度を超えています",
			[]attendance.ShiftInput{
				workShift("2026-10-03", "09:00", "18:00"), workShift("2026-10-04", "09:00", "18:00"),
				workShift("2026-10-10", "09:00", "18:00"),
			}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := newTEnv(t)
			e.at("2026-09-20 08:00")
			p := e.variablePattern("1年単位", attendance.WorkSystemVariableYear, func(in *attendance.PatternInput) {
				in.Variable.Months = 12
			})
			e.assignEmployee(e.satoEmp, p, "2026-10-01")
			id := e.systemPeriod(p, 0, 0)
			e.hire(e.satoEmp, "2026-10-01", "")
			if err := e.setShift(e.satoEmp, false, "", c.shift...); err != nil {
				t.Fatal(err)
			}
			_, err := e.fixPeriod(id, false, "")
			if err == nil {
				t.Fatalf("%s は確定を断られるはずです", c.name)
			}
			if !biz.IsCode(err, attendance.CodePlanInvalid) {
				t.Fatalf("%s: 限度を超えているとして断られるはずが %v", c.name, err)
			}
			if !strings.Contains(err.Error(), c.want) {
				t.Fatalf("%s: 理由に「%s」が無い: %v", c.name, c.want, err)
			}
		})
	}
}

// 対象期間の所定労働時間の合計が総枠を超える計画は確定できない（労基法32条の2・32条の4）。
func TestVariableMonthPlanOverFrameRefused(t *testing.T) {
	e := newTEnv(t)
	e.at("2026-09-20 08:00")
	p := e.variablePattern("1か月単位（毎日出勤）", attendance.WorkSystemVariableMonth, func(in *attendance.PatternInput) {
		in.WorkWeekdays = []int{0, 1, 2, 3, 4, 5, 6}
		in.LegalHolidayWeekday = -1
	})
	e.assignEmployee(e.satoEmp, p, "2026-10-01")
	id := e.systemPeriod(p, 0, 0)
	e.hire(e.satoEmp, "2026-10-01", "")
	// 毎日 8 時間 × 31 日 = 248 時間 > 総枠（40×31÷7 ≒ 177 時間）
	_, err := e.fixPeriod(id, false, "")
	if !biz.IsCode(err, attendance.CodePlanInvalid) {
		t.Fatalf("総枠を超える計画は断られるはずが %v", err)
	}
	if !strings.Contains(err.Error(), "法定労働時間の総枠") {
		t.Fatalf("理由に総枠の説明がありません: %v", err)
	}
}

// ---------------------------------------------------------------------------
// 確定したあとの変更（権限・理由・履歴）
// ---------------------------------------------------------------------------

func TestVariableFixedShiftNeedsPermissionAndReason(t *testing.T) {
	e := newTEnv(t)
	e.at("2026-09-20 08:00")
	p := e.variablePattern("1か月単位", attendance.WorkSystemVariableMonth, nil)
	e.assignEmployee(e.satoEmp, p, "2026-10-01")
	id := e.systemPeriod(p, 0, 0)
	e.hire(e.satoEmp, "2026-10-01", "")
	if err := e.setShift(e.satoEmp, false, "", workShift("2026-10-05", "09:00", "19:00")); err != nil {
		t.Fatal(err)
	}
	if _, err := e.fixPeriod(id, false, ""); err != nil {
		t.Fatalf("確定できません: %v", err)
	}

	// 権限が無い人は変えられない
	err := e.setShift(e.satoEmp, false, "", workShift("2026-10-06", "09:00", "20:00"))
	if !biz.IsCode(err, attendance.CodePeriodFixed) {
		t.Fatalf("確定後のシフトは権限なしに変えられないはずが %v", err)
	}
	// 権限があっても理由が要る
	err = e.setShift(e.satoEmp, true, "", workShift("2026-10-06", "09:00", "20:00"))
	if msg := fieldError(t, err, "change_reason"); msg == "" {
		t.Fatalf("理由を求められるはずが %v", err)
	}
	// 権限と理由があれば変えられ、履歴に残る
	if err := e.setShift(e.satoEmp, true, "急な受注のため（試験）", workShift("2026-10-06", "09:00", "20:00")); err != nil {
		t.Fatalf("権限と理由があれば変えられるはずが %v", err)
	}
	events, err := e.svc.SystemPeriodEvents(e.ctx, allVisible, id)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, ev := range events {
		if ev.Kind == "change" && strings.Contains(ev.Reason, "急な受注") {
			found = true
		}
	}
	if !found {
		t.Fatalf("確定後の変更が履歴に残っていません: %+v", events)
	}
}

// 期間が始まったあとの確定は、理由が要る（労働基準法では期間の開始前に特定する）。
func TestVariableFixAfterStartNeedsReason(t *testing.T) {
	e := newTEnv(t)
	e.at("2026-10-10 08:00")
	p := e.variablePattern("1か月単位", attendance.WorkSystemVariableMonth, nil)
	e.assignEmployee(e.satoEmp, p, "2026-10-01")
	id := e.systemPeriod(p, 0, 0)
	e.hire(e.satoEmp, "2026-10-01", "")
	if _, err := e.fixPeriod(id, false, ""); fieldError(t, err, "reason") == "" {
		t.Fatalf("期間の開始後の確定は理由が要るはずが %v", err)
	}
	res, err := e.fixPeriod(id, false, "運用の開始が遅れたため（試験）")
	if err != nil {
		t.Fatalf("理由を入れれば確定できるはずが %v", err)
	}
	if !strings.Contains(res.Message, "開始後に確定") {
		t.Fatalf("開始後の確定であることが示されていません: %s", res.Message)
	}
}

// ---------------------------------------------------------------------------
// 途中退職・締めと締め直し
// ---------------------------------------------------------------------------

func TestVariableMidPeriodLeaveAndClose(t *testing.T) {
	e := newTEnv(t)
	e.at("2026-11-02 08:00")
	p := e.variablePattern("1か月単位", attendance.WorkSystemVariableMonth, nil)
	e.assignEmployee(e.satoEmp, p, "2026-10-01")
	id := e.systemPeriod(p, 0, 0)
	e.hire(e.satoEmp, "2026-10-01", "2026-10-07") // 10/1〜10/7 の 7 日だけ在籍（総枠 40 時間）
	if _, err := e.fixPeriod(id, false, "試験のため"); err != nil {
		t.Fatalf("確定できません: %v", err)
	}
	// 10/1〜10/3 と 10/5〜10/7 の 6 日、8 時間ずつ（48 時間。10/4 は法定休日）
	e.workDays(e.satoEmp, "2026-10-01", 3, "09:00", "18:00")
	e.workDays(e.satoEmp, "2026-10-05", 3, "09:00", "18:00")

	m := e.monthOf(e.satoEmp, "2026-10")
	s := settlementOf(m, attendance.SettlePeriod)
	if s == nil {
		t.Fatal("対象期間の精算がありません")
	}
	if s.Days != 7 || s.FrameMinutes != 40*60 {
		t.Fatalf("在籍 %d 日・総枠 %d 分です（7 日・40 時間のはず）", s.Days, s.FrameMinutes)
	}
	if s.WorkMinutes != 48*60 {
		t.Fatalf("労働時間が %d 分です（48 時間のはず）", s.WorkMinutes)
	}
	// 1 日 8 時間・週 40 時間の中に収まるため、日と週では数えていない。48 − 40 = 8 時間が対象期間の時間外
	if s.CountedMinutes != 0 || s.OverMinutes != 8*60 {
		t.Fatalf("日・週で数えた分 %d 分・期間の時間外 %d 分です（0 分・8 時間のはず）", s.CountedMinutes, s.OverMinutes)
	}
	if !containsText(s.Notes, "在籍した") {
		t.Fatalf("途中退職の扱いの説明がありません: %v", s.Notes)
	}

	res, err := e.svc.Close(e.ctx, allVisible, "2026-10", []int64{e.satoEmp}, e.admin)
	if err != nil || len(res.Closed) != 1 {
		t.Fatalf("締められません: %v / %+v", err, res.Skipped)
	}
	before := e.monthOf(e.satoEmp, "2026-10").Summary.OvertimeMinutes
	if err := e.svc.Reopen(e.ctx, allVisible, "2026-10", e.satoEmp, "試験のため", e.admin); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.Close(e.ctx, allVisible, "2026-10", []int64{e.satoEmp}, e.admin); err != nil {
		t.Fatalf("締め直せません: %v", err)
	}
	if after := e.monthOf(e.satoEmp, "2026-10").Summary.OvertimeMinutes; after != before {
		t.Fatalf("締め直しで時間外が %d → %d 分に変わりました", before, after)
	}
}

// 締め済みの月を含む対象期間は、確定した内容を変えられない。
func TestVariableClosedMonthLocksPeriod(t *testing.T) {
	e := newTEnv(t)
	e.at("2026-11-02 08:00")
	p := e.variablePattern("1か月単位", attendance.WorkSystemVariableMonth, nil)
	e.assignEmployee(e.satoEmp, p, "2026-10-01")
	id := e.systemPeriod(p, 0, 0)
	e.hire(e.satoEmp, "2026-10-01", "")
	if _, err := e.fixPeriod(id, false, "試験のため"); err != nil {
		t.Fatal(err)
	}
	if res, err := e.svc.Close(e.ctx, allVisible, "2026-10", []int64{e.satoEmp}, e.admin); err != nil || len(res.Closed) != 1 {
		t.Fatalf("締められません: %v / %+v", err, res)
	}
	_, err := e.svc.CancelSystemPeriodFix(e.ctx, allVisible, true, id, "試験のため", e.admin)
	if !biz.IsCode(err, attendance.CodePeriodLocked) {
		t.Fatalf("締め済みの月を含む期間の確定は取り消せないはずが %v", err)
	}
}

// 対象期間が 3 か月を超える 1 年単位の変形労働時間制では、36 協定の限度時間が 1 か月 42 時間になる。
func TestVariableYearLongPeriodAgreementLimit(t *testing.T) {
	e := newTEnv(t)
	e.at("2026-11-02 08:00")
	// 対象期間 6 か月（2026-10〜2027-03 の 182 日ちょうど 26 週。月〜金の 130 日 × 8 時間 = 総枠と同じ）
	p := e.variablePattern("1年単位（6か月）", attendance.WorkSystemVariableYear, func(in *attendance.PatternInput) {
		in.Variable.Months = 6
	})
	e.assignEmployee(e.satoEmp, p, "2026-10-01")
	id := e.systemPeriod(p, 0, 0)
	e.hire(e.satoEmp, "2026-10-01", "")
	if _, err := e.fixPeriod(id, false, "試験のため"); err != nil {
		t.Fatalf("確定できません: %v", err)
	}
	// 10 日 × 14 時間。所定 8 時間のため 1 日 6 時間ずつ（60 時間）が日の時間外になり、月 42 時間を超える
	e.workOn(e.satoEmp, []string{"2026-10-05", "2026-10-06", "2026-10-07", "2026-10-08", "2026-10-09",
		"2026-10-12", "2026-10-13", "2026-10-14", "2026-10-15", "2026-10-16"}, "08:00", "23:00")
	m := e.monthOf(e.satoEmp, "2026-10")
	found := ""
	for _, w := range m.Warnings {
		if strings.Contains(w.Title, "1年単位の変形労働時間制") {
			found = w.Title
		}
	}
	if found == "" {
		t.Fatalf("1年単位（3か月超）の限度時間の警告がありません（時間外 %d 分）: %+v", m.Summary.OvertimeMinutes, m.Warnings)
	}
	if !strings.Contains(found, "42時間") {
		t.Fatalf("限度時間が 42 時間として示されていません: %s", found)
	}
}
