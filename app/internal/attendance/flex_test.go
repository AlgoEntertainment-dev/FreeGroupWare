package attendance_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"gyomu/app/internal/attendance"
)

// フレックスタイム制（労基法32条の3・施行規則12条の3）。
//
// 確かめること: ふつうの日・法令の境目・できない設定を断る・途中入社と退職・休暇の日・締めと締め直し。

// ---------------------------------------------------------------------------
// 試験の補助
// ---------------------------------------------------------------------------

// flexPattern はフレックスタイム制の勤務の型を作る（曜日はすべて出勤・法定休日なし。会社カレンダーに従わない）。
func (e *tenv) flexPattern(name string, mut func(*attendance.PatternInput)) int64 {
	e.t.Helper()
	return e.pattern(name, func(in *attendance.PatternInput) {
		in.WorkSystem = attendance.WorkSystemFlex
		in.Flex = attendance.FlexParams{SettlementMonths: 1, StartPeriod: "2026-10", StandardDayMinutes: 480, FullFlex: true}
		in.WorkStart, in.WorkEnd, in.BreakMinutes, in.AutoBreak = "09:00", "18:00", 60, true
		in.WorkWeekdays = []int{0, 1, 2, 3, 4, 5, 6}
		in.LegalHolidayWeekday, in.UseCompanyCalendar = -1, false
		if mut != nil {
			mut(in)
		}
	})
}

// systemPeriod は勤務の型の期間（index 番目）を作り、総労働時間を入れる。
func (e *tenv) systemPeriod(pattern int64, index, plannedMinutes int) int64 {
	e.t.Helper()
	res, err := e.svc.SaveSystemPeriod(e.ctx, allVisible, false, 0,
		attendance.SystemPeriodInput{PatternID: pattern, Index: index, PlannedMinutes: plannedMinutes}, e.admin)
	if err != nil {
		e.t.Fatalf("期間を作れません: %v", err)
	}
	return res.ID
}

// hire は入社日・退職日を入れる。
func (e *tenv) hire(emp int64, hiredOn, retiredOn string) {
	e.t.Helper()
	e.exec(`UPDATE employee SET hired_on = ?, retired_on = ?, status = ? WHERE id = ?`,
		nullable(hiredOn), nullable(retiredOn), map[bool]string{true: "retired", false: "active"}[retiredOn != ""], emp)
}

func nullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// settlementOf は勤務表の精算（kind ごと）。
func settlementOf(m *attendance.MonthView, kind string) *attendance.Settlement {
	for i := range m.Settlements {
		if m.Settlements[i].Kind == kind {
			return &m.Settlements[i]
		}
	}
	return nil
}

// workDays は date から n 日ぶん、同じ時刻で勤務を入れる。
func (e *tenv) workDays(emp int64, date string, n int, in, out string) {
	e.t.Helper()
	d := date
	for i := 0; i < n; i++ {
		e.editFor(emp, d, in, out, false)
		d = addDay(d)
	}
}

// workOn は決めた日だけ、同じ時刻で勤務を入れる。
func (e *tenv) workOn(emp int64, dates []string, in, out string) {
	e.t.Helper()
	for _, d := range dates {
		e.editFor(emp, d, in, out, false)
	}
}

func addDay(date string) string {
	t, err := time.Parse("2006-01-02", date)
	if err != nil {
		panic(err)
	}
	return t.AddDate(0, 0, 1).Format("2006-01-02")
}

// ---------------------------------------------------------------------------
// ふつうの日
// ---------------------------------------------------------------------------

// フレックスでは、1 日 8 時間を超えても「その日の時間外」にはしない（清算期間で精算する）。
// 深夜の労働と法定休日の労働は、これまでどおりその日に数える。
func TestFlexDayHasNoDailyOvertime(t *testing.T) {
	e := newTEnv(t)
	e.at("2026-11-02 08:00")
	p := e.flexPattern("フレックス（完全）", nil)
	e.assignEmployee(e.satoEmp, p, "2026-10-01")
	e.systemPeriod(p, 0, 0)

	e.editFor(e.satoEmp, "2026-10-05", "09:00", "21:00", false) // 休憩 60 分 → 労働 11 時間
	d := e.dayOf(e.satoEmp, "2026-10-05")
	if d.WorkMinutes != 11*60 {
		t.Fatalf("労働時間が %d 分です（11 時間のはず）", d.WorkMinutes)
	}
	if d.OvertimeMinutes != 0 {
		t.Fatalf("フレックスでは 1 日の時間外を数えないはずが %d 分です", d.OvertimeMinutes)
	}
	if d.WithinExtraMinutes != 0 {
		t.Fatalf("フレックスでは法定内残業を数えないはずが %d 分です", d.WithinExtraMinutes)
	}

	// 深夜（22 時〜5 時）は数える
	e.editFor(e.satoEmp, "2026-10-06", "18:00", "23:30", false)
	if n := e.dayOf(e.satoEmp, "2026-10-06").NightMinutes; n != 90 {
		t.Fatalf("深夜が %d 分です（90 分のはず）", n)
	}
}

// コアタイムを決めた型では、コアタイムの遅刻・早退を数える。完全フレックスでは数えない。
func TestFlexCoreTimeLateEarly(t *testing.T) {
	e := newTEnv(t)
	e.at("2026-11-02 08:00")
	core := e.flexPattern("フレックス（コアあり）", func(in *attendance.PatternInput) {
		in.Flex.FullFlex = false
		in.Flex.CoreStart, in.Flex.CoreEnd = "10:00", "15:00"
		in.Flex.FlexStart, in.Flex.FlexEnd = "07:00", "20:00"
	})
	e.assignEmployee(e.satoEmp, core, "2026-10-01")
	e.systemPeriod(core, 0, 0)
	e.editFor(e.satoEmp, "2026-10-05", "11:00", "14:00", false)
	d := e.dayOf(e.satoEmp, "2026-10-05")
	if d.LateMinutes != 60 || d.EarlyMinutes != 60 {
		t.Fatalf("コアタイムの遅刻・早退が %d 分・%d 分です（60 分ずつのはず）", d.LateMinutes, d.EarlyMinutes)
	}

	full := e.flexPattern("フレックス（完全2）", nil)
	e.assignEmployee(e.bossEmp, full, "2026-10-01")
	e.systemPeriod(full, 0, 0)
	e.editFor(e.bossEmp, "2026-10-05", "11:00", "14:00", false)
	d2 := e.dayOf(e.bossEmp, "2026-10-05")
	if d2.LateMinutes != 0 || d2.EarlyMinutes != 0 {
		t.Fatalf("完全フレックスでは遅刻・早退を数えないはずが %d 分・%d 分です", d2.LateMinutes, d2.EarlyMinutes)
	}
}

// ---------------------------------------------------------------------------
// 清算期間の精算（総枠・過不足）
// ---------------------------------------------------------------------------

// 途中入社の人は、在籍した日だけで総枠を数える（10/25 入社 → 7 日 → 週40時間×7÷7 = 40 時間）。
// 総枠を超えた分が法定時間外になり、月の集計と 36 協定の確かめに足される。
func TestFlexSettlementFrameAndOvertime(t *testing.T) {
	e := newTEnv(t)
	e.at("2026-11-02 08:00")
	p := e.flexPattern("フレックス", nil)
	e.assignEmployee(e.satoEmp, p, "2026-10-01")
	e.systemPeriod(p, 0, 0)
	e.hire(e.satoEmp, "2026-10-25", "")

	// 10/26〜10/30 の 5 日、9:00〜22:00（休憩 60 分）＝ 12 時間 × 5 = 60 時間
	e.workDays(e.satoEmp, "2026-10-26", 5, "09:00", "22:00")

	m := e.monthOf(e.satoEmp, "2026-10")
	s := settlementOf(m, attendance.SettlePeriod)
	if s == nil {
		t.Fatal("清算期間の精算がありません")
	}
	if s.Days != 7 {
		t.Fatalf("在籍した日数が %d 日です（10/25〜10/31 の 7 日のはず）", s.Days)
	}
	if s.FrameMinutes != 40*60 {
		t.Fatalf("総枠が %d 分です（40 時間のはず）", s.FrameMinutes)
	}
	if s.WorkMinutes != 60*60 {
		t.Fatalf("労働時間が %d 分です（60 時間のはず）", s.WorkMinutes)
	}
	if s.OverMinutes != 20*60 {
		t.Fatalf("法定時間外が %d 分です（20 時間のはず）", s.OverMinutes)
	}
	if !s.Partial {
		t.Fatal("途中入社の印が立っていません")
	}
	if m.Summary.OvertimeMinutes != 20*60 || m.Summary.SettlementOverMinutes != 20*60 {
		t.Fatalf("月の時間外が %d 分（うち精算 %d 分）です（20 時間のはず）", m.Summary.OvertimeMinutes, m.Summary.SettlementOverMinutes)
	}
	if !strings.Contains(s.Basis, "第32条の3") {
		t.Fatalf("根拠に条文がありません: %s", s.Basis)
	}
}

// 清算期間における総労働時間に足りないときは「不足時間」として示し、次の期間へ繰り越さない。
// 休暇の日は「標準となる1日の労働時間」で数える。
func TestFlexShortageAndLeaveDay(t *testing.T) {
	e := newTEnv(t)
	e.at("2026-11-02 08:00")
	p := e.flexPattern("フレックス", nil)
	e.assignEmployee(e.satoEmp, p, "2026-10-01")
	e.hire(e.satoEmp, "2026-10-25", "")
	// 総労働時間（会社と労働者で決めた時間）を 32 時間にする
	e.systemPeriod(p, 0, 32*60)

	e.workDays(e.satoEmp, "2026-10-26", 2, "09:00", "18:00") // 8 時間 × 2 = 16 時間
	e.leaveOn(e.satoEmp, "2026-10-28", "full", "approved")   // 標準の 1 日 = 8 時間

	m := e.monthOf(e.satoEmp, "2026-10")
	s := settlementOf(m, attendance.SettlePeriod)
	if s == nil {
		t.Fatal("清算期間の精算がありません")
	}
	if s.LeaveMinutes != 8*60 {
		t.Fatalf("休暇の日が %d 分です（8 時間のはず）", s.LeaveMinutes)
	}
	if s.ShortMinutes != 8*60 {
		t.Fatalf("不足時間が %d 分です（32 −（16＋8）＝ 8 時間のはず）", s.ShortMinutes)
	}
	if m.Summary.ShortMinutes != 8*60 {
		t.Fatalf("月の不足時間が %d 分です", m.Summary.ShortMinutes)
	}
	if !containsText(s.Notes, attendance.FlexNoCarryText) {
		t.Fatalf("不足時間の繰り越しが未対応であることが書かれていません: %v", s.Notes)
	}
	if !containsText(m.SystemNotices, attendance.FlexNo44hText) {
		t.Fatalf("44 時間の特例が未対応であることが勤務表に出ていません: %v", m.SystemNotices)
	}
}

// 清算期間が 1 か月を超えるときは、1 か月ごとに区分した各期間で週平均 50 時間を超えた分を先に数え、
// 清算期間の精算から差し引く（二重に数えない。労基法32条の3第2項）。
func TestFlexFiftyHourRuleForLongSettlement(t *testing.T) {
	e := newTEnv(t)
	e.at("2026-12-02 08:00")
	p := e.flexPattern("フレックス（2か月）", func(in *attendance.PatternInput) {
		in.Flex.SettlementMonths = 2
		in.Flex.AgreementExpiresOn = "2027-09-30"
	})
	e.assignEmployee(e.satoEmp, p, "2026-10-01")
	e.hire(e.satoEmp, "2026-10-25", "")
	e.systemPeriod(p, 0, 0)

	// 10/26〜10/30 の 5 日 × 12 時間 = 60 時間。10 月の区分は 7 日 → 週平均 50 時間の枠は 50 時間
	e.workDays(e.satoEmp, "2026-10-26", 5, "09:00", "22:00")

	oct := e.monthOf(e.satoEmp, "2026-10")
	ms := settlementOf(oct, attendance.SettleMonth)
	if ms == nil {
		t.Fatal("1 か月ごとの区分の精算がありません")
	}
	if ms.FrameMinutes != 50*60 {
		t.Fatalf("週平均50時間の枠が %d 分です（50 時間のはず）", ms.FrameMinutes)
	}
	if ms.OverMinutes != 10*60 {
		t.Fatalf("区分の時間外が %d 分です（10 時間のはず）", ms.OverMinutes)
	}
	if settlementOf(oct, attendance.SettlePeriod) != nil {
		t.Fatal("清算期間の精算は、最後の月（11 月）に出るはずです")
	}

	// 11 月は働いていない。清算期間（10/25〜11/30 の 37 日）の総枠は 40 時間×37÷7
	nov := e.monthOf(e.satoEmp, "2026-11")
	ps := settlementOf(nov, attendance.SettlePeriod)
	if ps == nil {
		t.Fatal("清算期間の精算がありません")
	}
	if ps.Days != 37 {
		t.Fatalf("清算期間の日数が %d 日です（37 日のはず）", ps.Days)
	}
	if want := 40 * 60 * 37 / 7; ps.FrameMinutes != want {
		t.Fatalf("総枠が %d 分です（%d 分のはず）", ps.FrameMinutes, want)
	}
	if ps.CountedMinutes != 10*60 {
		t.Fatalf("すでに数えた分が %d 分です（10 時間のはず）", ps.CountedMinutes)
	}
	// 60 時間 − 10 時間（区分で数えた分）− 総枠（211 時間余り）< 0 → 期間の時間外は無い
	if ps.OverMinutes != 0 {
		t.Fatalf("清算期間の時間外が %d 分です（0 のはず）", ps.OverMinutes)
	}
}

// 法定休日の労働は、清算期間の労働時間に入れず、休日労働として別に数える。
func TestFlexLegalHolidayIsSeparate(t *testing.T) {
	e := newTEnv(t)
	e.at("2026-11-02 08:00")
	p := e.flexPattern("フレックス（日曜は法定休日）", func(in *attendance.PatternInput) {
		in.WorkWeekdays = []int{1, 2, 3, 4, 5, 6}
		in.LegalHolidayWeekday = 0
	})
	e.assignEmployee(e.satoEmp, p, "2026-10-01")
	e.hire(e.satoEmp, "2026-10-25", "")
	e.systemPeriod(p, 0, 0)

	e.editFor(e.satoEmp, "2026-10-25", "09:00", "18:00", false) // 日曜＝法定休日
	e.workDays(e.satoEmp, "2026-10-26", 5, "09:00", "22:00")    // 12 時間 × 5 = 60 時間

	d := e.dayOf(e.satoEmp, "2026-10-25")
	if d.HolidayMinutes != 8*60 {
		t.Fatalf("法定休日の労働が %d 分です（8 時間のはず）", d.HolidayMinutes)
	}
	s := settlementOf(e.monthOf(e.satoEmp, "2026-10"), attendance.SettlePeriod)
	if s.WorkMinutes != 60*60 {
		t.Fatalf("清算期間の労働時間が %d 分です（法定休日を除く 60 時間のはず）", s.WorkMinutes)
	}
}

// ---------------------------------------------------------------------------
// 制度上できない設定は断る
// ---------------------------------------------------------------------------

func TestFlexInvalidSettingsRefused(t *testing.T) {
	e := newTEnv(t)
	e.at("2026-11-02 08:00")
	cases := []struct {
		name  string
		field string
		mut   func(*attendance.PatternInput)
	}{
		{"清算期間が4か月", "system.settlement_months", func(in *attendance.PatternInput) { in.Flex.SettlementMonths = 4 }},
		{"標準となる1日の労働時間が無い", "system.standard_day_minutes", func(in *attendance.PatternInput) { in.Flex.StandardDayMinutes = 0 }},
		{"開始の月が無い", "system.start_period", func(in *attendance.PatternInput) { in.Flex.StartPeriod = "" }},
		{"完全フレックスなのにコアタイムがある", "system.core_start", func(in *attendance.PatternInput) {
			in.Flex.CoreStart, in.Flex.CoreEnd = "10:00", "15:00"
		}},
		{"コアタイムがフレキシブルタイムの外", "system.core_start", func(in *attendance.PatternInput) {
			in.Flex.FullFlex = false
			in.Flex.CoreStart, in.Flex.CoreEnd = "06:00", "15:00"
			in.Flex.FlexStart, in.Flex.FlexEnd = "07:00", "20:00"
		}},
		{"フレキシブルタイムがコアタイムと同じ", "system.core_start", func(in *attendance.PatternInput) {
			in.Flex.FullFlex = false
			in.Flex.CoreStart, in.Flex.CoreEnd = "09:00", "18:00"
			in.Flex.FlexStart, in.Flex.FlexEnd = "09:00", "18:00"
		}},
		{"1か月を超えるのに協定の有効期間が無い", "system.agreement_expires_on", func(in *attendance.PatternInput) {
			in.Flex.SettlementMonths = 3
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			in := attendance.PatternInput{Name: "試験" + c.name, WorkStart: "09:00", WorkEnd: "18:00", BreakMinutes: 60,
				AutoBreak: true, WorkWeekdays: []int{1, 2, 3, 4, 5}, LegalHolidayWeekday: 0,
				WorkSystem: attendance.WorkSystemFlex,
				Flex:       attendance.FlexParams{SettlementMonths: 1, StartPeriod: "2026-10", StandardDayMinutes: 480, FullFlex: true}}
			c.mut(&in)
			_, err := e.svc.CreatePattern(e.ctx, allVisible, in, e.admin)
			if err == nil {
				t.Fatalf("%s は断られるはずです", c.name)
			}
			if msg := fieldError(t, err, c.field); msg == "" {
				t.Fatalf("欄 %s の誤りが返るはずが %v", c.field, err)
			}
		})
	}
}

// ---------------------------------------------------------------------------
// 締めと締め直し
// ---------------------------------------------------------------------------

// 締めた月の集計には、清算期間の精算で数えた時間外が入る。締め直しても同じ値になる。
func TestFlexCloseAndReclose(t *testing.T) {
	e := newTEnv(t)
	e.at("2026-11-02 08:00")
	p := e.flexPattern("フレックス", nil)
	e.assignEmployee(e.satoEmp, p, "2026-10-01")
	e.hire(e.satoEmp, "2026-10-25", "")
	e.systemPeriod(p, 0, 0)
	e.workDays(e.satoEmp, "2026-10-26", 5, "09:00", "22:00")

	e.resolveUnconfirmed("2026-10", "")
	res, err := e.svc.Close(e.ctx, allVisible, "2026-10", []int64{e.satoEmp}, e.admin)
	if err != nil {
		t.Fatalf("締められません: %v", err)
	}
	if len(res.Closed) != 1 {
		t.Fatalf("締められませんでした: %+v", res.Skipped)
	}
	m := e.monthOf(e.satoEmp, "2026-10")
	if m.Status != "closed" {
		t.Fatalf("締め済みになっていません: %s", m.Status)
	}
	if m.Summary.OvertimeMinutes != 20*60 {
		t.Fatalf("締めた月の時間外が %d 分です（20 時間のはず）", m.Summary.OvertimeMinutes)
	}
	if err := e.svc.Reopen(e.ctx, allVisible, "2026-10", e.satoEmp, "試験のため", e.admin); err != nil {
		t.Fatalf("締めを解除できません: %v", err)
	}
	res, err = e.svc.Close(e.ctx, allVisible, "2026-10", []int64{e.satoEmp}, e.admin)
	if err != nil {
		t.Fatalf("締め直せません: %v", err)
	}
	if len(res.Reclosed) != 1 {
		t.Fatalf("締め直しになっていません: %+v", res)
	}
	if got := e.monthOf(e.satoEmp, "2026-10").Summary.OvertimeMinutes; got != 20*60 {
		t.Fatalf("締め直したあとの時間外が %d 分です（20 時間のはず）", got)
	}
}

// 勤務表の JSON に、打刻の位置情報（緯度・経度）を入れない。
func TestMonthViewHasNoLocation(t *testing.T) {
	e := newTEnv(t)
	e.at("2026-11-02 08:00")
	e.editFor(e.satoEmp, "2026-10-05", "09:00", "18:00", false)
	b, err := json.Marshal(e.monthOf(e.satoEmp, "2026-10"))
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"\"gps", "\"lat\"", "\"lng\""} {
		if strings.Contains(string(b), key) {
			t.Fatalf("勤務表に %s が入っています", key)
		}
	}
}

func containsText(list []string, want string) bool {
	for _, s := range list {
		if strings.Contains(s, want) {
			return true
		}
	}
	return false
}
