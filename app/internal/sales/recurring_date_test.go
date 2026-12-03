package sales

// 定期請求の日付の決まり（月末・その日が無い月・何か月ごと）。DB は使わない。

import (
	"testing"
	"time"
)

func TestIssueDateInMonth(t *testing.T) {
	for _, c := range []struct {
		name    string
		year    int
		month   time.Month
		day     int
		policy  string
		wantDay int
		wantOK  bool
	}{
		{"31 は月末（2 月）", 2026, time.February, 31, "last_day", 28, true},
		{"31 は月末（うるう年）", 2028, time.February, 31, "last_day", 29, true},
		{"31 は月末（4 月）", 2026, time.April, 31, "last_day", 30, true},
		{"ふつうの日", 2026, time.March, 15, "last_day", 15, true},
		{"30 日が無い 2 月・末日にする", 2026, time.February, 30, "last_day", 28, true},
		{"30 日が無い 2 月・作らない", 2026, time.February, 30, "skip", 0, false},
		{"4 月の 30 日はある", 2026, time.April, 30, "skip", 30, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			day, ok := issueDateIn(c.year, c.month, c.day, c.policy)
			if ok != c.wantOK || (ok && day != c.wantDay) {
				t.Errorf("%d 年 %d 月・%d 日・%s → %d 日・%v（%d 日・%v のはず）",
					c.year, c.month, c.day, c.policy, day, ok, c.wantDay, c.wantOK)
			}
		})
	}
}

func TestScheduleMonthlyMonthEnd(t *testing.T) {
	got := schedule("2026-01-31", nil, "2026-04-30", 31, "last_day", 1)
	want := []string{"2026-01-31", "2026-02-28", "2026-03-31", "2026-04-30"}
	if len(got) != len(want) {
		t.Fatalf("%d 件（%d 件のはず）: %+v", len(got), len(want), got)
	}
	for i := range want {
		if got[i].issueOn != want[i] {
			t.Errorf("%d 件目 = %s（%s のはず）", i+1, got[i].issueOn, want[i])
		}
	}
}

func TestScheduleSkipsMissingDay(t *testing.T) {
	got := schedule("2026-01-30", nil, "2026-03-31", 30, "skip", 1)
	for _, g := range got {
		if g.period == "2026-02" {
			t.Fatalf("**2 月 30 日は無いのに予定に入っています**: %+v", got)
		}
	}
	if len(got) != 2 {
		t.Fatalf("%d 件（1 月と 3 月の 2 件のはず）: %+v", len(got), got)
	}
}

func TestScheduleEveryTwoMonthsAndEnd(t *testing.T) {
	end := "2026-06-30"
	got := schedule("2026-01-15", &end, "2026-12-31", 15, "last_day", 2)
	want := []string{"2026-01-15", "2026-03-15", "2026-05-15"}
	if len(got) != len(want) {
		t.Fatalf("%d 件（%d 件のはず）: %+v", len(got), len(want), got)
	}
	for i := range want {
		if got[i].issueOn != want[i] {
			t.Errorf("%d 件目 = %s（%s のはず）", i+1, got[i].issueOn, want[i])
		}
	}
}
