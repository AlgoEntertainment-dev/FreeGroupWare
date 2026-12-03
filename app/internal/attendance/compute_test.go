package attendance

import (
	"testing"
	"time"

	"gyomu/app/internal/timeutil"
)

func testParams() Params {
	return Params{
		Loc: timeutil.JST, DailyLimit: 480, WeeklyLimit: 2400, NightStart: 22 * 60, NightEnd: 5 * 60,
		BreakThresholdShort: 360, BreakThresholdLong: 480, BreakShort: 45, BreakLong: 60,
		WorkStart: 9 * 60, WorkEnd: 18 * 60, Scheduled: 480, AutoBreak: true, BreakMinutes: 60,
	}
}

func jst(s string) time.Time {
	layout := "2006-01-02 15:04"
	if len(s) > len(layout) {
		layout = "2006-01-02 15:04:05"
	}
	t, err := time.ParseInLocation(layout, s, timeutil.JST)
	if err != nil {
		panic(err)
	}
	return t
}

type expect struct {
	brk, work, daily, weekly, within, holiday, night, late, early, notes int
}

// 1 日の区分（休憩・時間外・週の時間外・法定内残業・休日・深夜・遅刻・早退）を確かめる。
func TestComputeDay(t *testing.T) {
	p := testParams()
	short := p
	short.Scheduled, short.WorkEnd = 450, 17*60+30
	zero := 0

	cases := []struct {
		name string
		p    Params
		in   DayInput
		week int
		want expect
	}{
		{"通常の日（休憩は自動で60分）", p,
			DayInput{Date: "2026-09-07", DayType: DayWorkday, ClockIn: jst("2026-09-07 09:00"), ClockOut: jst("2026-09-07 18:00")},
			0, expect{brk: 60, work: 480}},
		{"残業（1日8時間を超える）", p,
			DayInput{Date: "2026-09-07", DayType: DayWorkday, ClockIn: jst("2026-09-07 09:00"), ClockOut: jst("2026-09-07 21:30")},
			0, expect{brk: 60, work: 690, daily: 210}},
		{"遅刻と早退", p,
			DayInput{Date: "2026-09-07", DayType: DayWorkday, ClockIn: jst("2026-09-07 09:10"), ClockOut: jst("2026-09-07 17:30")},
			0, expect{brk: 60, work: 440, late: 10, early: 30}},
		{"日をまたぐ夜勤（休憩の打刻あり）", p,
			DayInput{Date: "2026-09-08", DayType: DayWorkday, ClockIn: jst("2026-09-08 22:00"), ClockOut: jst("2026-09-09 07:00"),
				Breaks: []Interval{{jst("2026-09-09 02:00"), jst("2026-09-09 03:00")}}},
			0, expect{brk: 60, work: 480, night: 360}},
		{"深夜だけの勤務（休憩の時刻は分からない）", p,
			DayInput{Date: "2026-09-08", DayType: DayWorkday, ClockIn: jst("2026-09-08 22:00"), ClockOut: jst("2026-09-09 05:00")},
			0, expect{brk: 60, work: 360, night: 360}},
		{"法定休日の労働は休日労働（時間外に数えない）", p,
			DayInput{Date: "2026-09-13", DayType: DayLegalHoliday, ClockIn: jst("2026-09-13 10:00"), ClockOut: jst("2026-09-13 15:00")},
			2400, expect{work: 300, holiday: 300}},
		{"週40時間を超えた土曜日", p,
			DayInput{Date: "2026-09-12", DayType: DayHoliday, ClockIn: jst("2026-09-12 09:00"), ClockOut: jst("2026-09-12 12:00")},
			2400, expect{work: 180, weekly: 180}},
		{"週の途中で40時間に達する土曜日", p,
			DayInput{Date: "2026-09-12", DayType: DayHoliday, ClockIn: jst("2026-09-12 09:00"), ClockOut: jst("2026-09-12 12:00")},
			2280, expect{work: 180, weekly: 60, within: 120}},
		{"所定7時間30分の会社の法定内残業", short,
			DayInput{Date: "2026-09-07", DayType: DayWorkday, ClockIn: jst("2026-09-07 09:00"), ClockOut: jst("2026-09-07 18:00")},
			0, expect{brk: 60, work: 480, within: 30}},
		{"休憩が短い（打刻）", p,
			DayInput{Date: "2026-09-07", DayType: DayWorkday, ClockIn: jst("2026-09-07 09:00"), ClockOut: jst("2026-09-07 18:00"),
				Breaks: []Interval{{jst("2026-09-07 12:00"), jst("2026-09-07 12:30")}}},
			0, expect{brk: 30, work: 510, daily: 30, notes: 1}},
		{"休憩0分の修正（6時間以内）", p,
			DayInput{Date: "2026-09-07", DayType: DayWorkday, ClockIn: jst("2026-09-07 10:00"), ClockOut: jst("2026-09-07 15:00"), ManualBreak: &zero},
			0, expect{work: 300, late: 60, early: 180}},
		{"休憩0分の修正（6時間を超える）", p,
			DayInput{Date: "2026-09-07", DayType: DayWorkday, ClockIn: jst("2026-09-07 09:00"), ClockOut: jst("2026-09-07 16:00"), ManualBreak: &zero},
			0, expect{work: 420, early: 120, notes: 1}},
		{"秒は切り捨て（多く数えない）", p,
			DayInput{Date: "2026-09-07", DayType: DayWorkday, ClockIn: jst("2026-09-07 09:00:40"), ClockOut: jst("2026-09-07 18:00:10")},
			0, expect{brk: 60, work: 479}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := ComputeDay(c.in, c.p, c.week)
			got := expect{r.Break, r.Work, r.DailyOver, r.WeeklyOver, r.WithinExtra, r.Holiday, r.Night, r.Late, r.Early, len(r.Notes)}
			if got != c.want {
				t.Errorf("結果が想定と異なります\n  得られた値: %+v\n  想定      : %+v\n  注意: %v", got, c.want, r.Notes)
			}
			if r.Incomplete {
				t.Error("計算できない日として扱われました")
			}
		})
	}

	if r := ComputeDay(DayInput{Date: "2026-09-07", DayType: DayWorkday, ClockIn: jst("2026-09-07 09:00")}, p, 0); !r.Incomplete || r.Work != 0 {
		t.Errorf("退勤の無い日を計算してしまいました: %+v", r)
	}
}

// 締日ごとの期間・週の初日・36 協定の起算月を確かめる。
func TestPeriods(t *testing.T) {
	byLabel := []struct {
		label    string
		closing  int
		from, to string
	}{
		{"2026-09", 31, "2026-09-01", "2026-09-30"},
		{"2026-03", 20, "2026-02-21", "2026-03-20"},
		{"2026-01", 20, "2025-12-21", "2026-01-20"},
		{"2026-02", 30, "2026-01-31", "2026-02-28"},
		{"2026-03", 30, "2026-03-01", "2026-03-30"},
		{"2028-02", 31, "2028-02-01", "2028-02-29"},
	}
	for _, c := range byLabel {
		p, err := PeriodByLabel(c.label, c.closing)
		if err != nil || p.From != c.from || p.To != c.to {
			t.Errorf("%s（締日 %d）: %s〜%s（想定 %s〜%s） %v", c.label, c.closing, p.From, p.To, c.from, c.to, err)
		}
	}
	of := []struct {
		date    string
		closing int
		label   string
	}{
		{"2026-02-21", 20, "2026-03"}, {"2026-02-20", 20, "2026-02"}, {"2026-03-31", 30, "2026-04"},
		{"2026-12-25", 20, "2027-01"}, {"2026-09-30", 31, "2026-09"},
	}
	for _, c := range of {
		if got := PeriodOf(c.date, c.closing).Label; got != c.label {
			t.Errorf("%s（締日 %d）の月 = %s（想定 %s）", c.date, c.closing, got, c.label)
		}
	}
	if _, err := PeriodByLabel("2026-9", 31); err == nil {
		t.Error("正しくない月の指定を受け付けました")
	}
	weeks := []struct {
		date  string
		start int
		want  string
	}{
		{"2026-09-10", 0, "2026-09-06"}, {"2026-09-10", 1, "2026-09-07"}, {"2026-09-06", 0, "2026-09-06"}, {"2026-09-06", 1, "2026-08-31"},
	}
	for _, c := range weeks {
		if got := weekStart(c.date, c.start); got != c.want {
			t.Errorf("%s の週の初日（起算 %d） = %s（想定 %s）", c.date, c.start, got, c.want)
		}
	}
	if agreementYearStart("2026-03", 4) != "2025-04" || agreementYearStart("2026-04", 4) != "2026-04" || agreementYearStart("2026-09", 1) != "2026-01" {
		t.Error("36協定の起算月の計算が想定と異なります")
	}
	if got := clockText("2026-09-08T21:00:00Z", "2026-09-08"); got != "翌06:00" {
		t.Errorf("日をまたぐ退勤の表示 = %q", got)
	}
}
