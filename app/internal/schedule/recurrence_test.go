package schedule

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"gyomu/app/internal/timeutil"
)

// くり返しの決まりの展開（毎週・毎月・間隔・終わり・上限）を確かめる。

func mustDay(t *testing.T, s string) time.Time {
	t.Helper()
	d, ok := dayStart(s)
	if !ok {
		t.Fatalf("日付を読めません: %s", s)
	}
	return d
}

func mustRule(t *testing.T, in Repeat) rule {
	t.Helper()
	r, errs := parseRepeat(in)
	if len(errs) > 0 {
		t.Fatalf("くり返しの決まりが通りません: %v", errs)
	}
	return r
}

func occDates(list []occ) []string {
	out := []string{}
	for _, o := range list {
		out = append(out, o.date.Format(timeutil.DateLayout))
	}
	return out
}

// jst は日本時間の日時を UTC の保存形式にする。
func jst(t *testing.T, date, clock string) string {
	t.Helper()
	v, err := time.ParseInLocation("2006-01-02 15:04", date+" "+clock, loc)
	if err != nil {
		t.Fatal(err)
	}
	return timeutil.Format(v)
}

func TestWeeklyAcrossMonthBoundary(t *testing.T) {
	r := mustRule(t, Repeat{Freq: FreqWeekly, Weekdays: []int{1, 4}, Count: 5}) // 月・木
	list, capped := r.dates(mustDay(t, "2026-09-28"), time.Time{})
	want := []string{"2026-09-28", "2026-10-01", "2026-10-05", "2026-10-08", "2026-10-12"}
	if got := occDates(list); !reflect.DeepEqual(got, want) || capped {
		t.Fatalf("毎週（月をまたぐ）: %v（上限 %v）", got, capped)
	}
	for i, o := range list {
		if o.no != i+1 {
			t.Fatalf("回の番号: %+v", list)
		}
	}
	if text := r.text(list[0].date); text != "毎週 月・木曜日（5 回）" {
		t.Errorf("説明: %s", text)
	}
}

func TestWeeklyStartsOnFirstMatchingDayAndKeepsInterval(t *testing.T) {
	// 開始日が月曜でも、火・木だけなら最初の回は火曜。2 週間ごとは最初の週から 1 週おき
	r := mustRule(t, Repeat{Freq: FreqWeekly, Interval: 2, Weekdays: []int{2, 4}, Until: "2026-10-16"})
	p, errs := planSeries(r, jst(t, "2026-09-14", "10:00"), jst(t, "2026-09-14", "11:00"), false)
	if len(errs) > 0 {
		t.Fatal(errs)
	}
	want := []string{"2026-09-15", "2026-09-17", "2026-09-29", "2026-10-01", "2026-10-13", "2026-10-15"}
	if got := occDates(p.occs); !reflect.DeepEqual(got, want) {
		t.Fatalf("2 週間ごとの火・木: %v", got)
	}
	if got := timeutil.Format(p.starts[0]); got != jst(t, "2026-09-15", "10:00") {
		t.Errorf("最初の回の始まり: %s", got)
	}
	if got := p.endAt; got != jst(t, "2026-10-15", "11:00") {
		t.Errorf("最後の回の終わり: %s", got)
	}
	// 保存した最初の回から数え直しても同じ回になる（週の数え方がずれない）
	again, _ := r.dates(p.first, time.Time{})
	if !reflect.DeepEqual(occDates(again), want) {
		t.Fatalf("最初の回から数え直すと変わります: %v", occDates(again))
	}
	if text := r.text(p.first); text != "2 週間ごとの 火・木曜日（2026/10/16 まで）" {
		t.Errorf("説明: %s", text)
	}
}

func TestMonthlyOn31stSkipsShortMonths(t *testing.T) {
	r := mustRule(t, Repeat{Freq: FreqMonthly, Count: 6})
	list, _ := r.dates(mustDay(t, "2026-01-31"), time.Time{})
	want := []string{"2026-01-31", "2026-03-31", "2026-05-31", "2026-07-31", "2026-08-31", "2026-10-31"}
	if got := occDates(list); !reflect.DeepEqual(got, want) {
		t.Fatalf("毎月 31 日（無い月はとばし、回数にも数えない）: %v", got)
	}
	if text := r.text(list[0].date); text != "毎月 31 日（6 回）" {
		t.Errorf("説明: %s", text)
	}
}

func TestMonthlyOn29thUsesLeapYear(t *testing.T) {
	r := mustRule(t, Repeat{Freq: FreqMonthly, Until: "2028-03-31"})
	list, _ := r.dates(mustDay(t, "2027-01-29"), time.Time{})
	got := strings.Join(occDates(list), ",")
	if strings.Contains(got, "2027-02") || !strings.Contains(got, "2028-02-29") || len(list) != 14 {
		t.Fatalf("毎月 29 日（2027 年 2 月はとばし、2028 年 2 月 29 日は入る）: %s（%d 回）", got, len(list))
	}
}

func TestIntervalDailyAndMonthly(t *testing.T) {
	daily := mustRule(t, Repeat{Freq: FreqDaily, Interval: 3, Count: 4})
	if got := occDates(mustDates(daily, mustDay(t, "2026-09-29"))); !reflect.DeepEqual(got, []string{"2026-09-29", "2026-10-02", "2026-10-05", "2026-10-08"}) {
		t.Errorf("3 日ごと: %v", got)
	}
	monthly := mustRule(t, Repeat{Freq: FreqMonthly, Interval: 2, Count: 3})
	if got := occDates(mustDates(monthly, mustDay(t, "2026-11-15"))); !reflect.DeepEqual(got, []string{"2026-11-15", "2027-01-15", "2027-03-15"}) {
		t.Errorf("2 か月ごと: %v", got)
	}
	if text := monthly.text(mustDay(t, "2026-11-15")); text != "2 か月ごとの 15 日（3 回）" {
		t.Errorf("説明: %s", text)
	}
}

func mustDates(r rule, anchor time.Time) []occ {
	list, _ := r.dates(anchor, time.Time{})
	return list
}

func TestUntilIsInclusiveAndCountStops(t *testing.T) {
	anchor := mustDay(t, "2026-09-14")
	byDate := mustRule(t, Repeat{Freq: FreqDaily, Until: "2026-09-17"})
	byCount := mustRule(t, Repeat{Freq: FreqDaily, Count: 4})
	want := []string{"2026-09-14", "2026-09-15", "2026-09-16", "2026-09-17"}
	if got := occDates(mustDates(byDate, anchor)); !reflect.DeepEqual(got, want) {
		t.Errorf("日付まで（その日を含む）: %v", got)
	}
	if got := occDates(mustDates(byCount, anchor)); !reflect.DeepEqual(got, want) {
		t.Errorf("回数: %v", got)
	}
	// 表示の範囲の終わり（to）でも止まる。番号は最初の回から数える
	part, _ := byCount.dates(anchor, mustDay(t, "2026-09-15"))
	if len(part) != 2 || part[1].no != 2 {
		t.Errorf("範囲の終わりで止まりません: %+v", part)
	}
	// 終わりは必ずどちらか一方
	if _, errs := parseRepeat(Repeat{Freq: FreqDaily}); errs["repeat_end"] == "" {
		t.Error("終わりの無いくり返しを受け付けました")
	}
	if _, errs := parseRepeat(Repeat{Freq: FreqDaily, Until: "2026-09-30", Count: 3}); errs["repeat_end"] == "" {
		t.Error("日付と回数の両方を受け付けました")
	}
	if _, errs := parseRepeat(Repeat{Freq: FreqWeekly, Count: 3}); errs["repeat_weekdays"] == "" {
		t.Error("曜日の無い毎週を受け付けました")
	}
	if _, errs := parseRepeat(Repeat{Freq: FreqDaily, Interval: 100, Count: 3}); errs["repeat_interval"] == "" {
		t.Error("100 の間隔を受け付けました")
	}
}

func TestExceptionsAreLeftOutButStillCounted(t *testing.T) {
	r := mustRule(t, Repeat{Freq: FreqWeekly, Weekdays: []int{1}, Count: 4})
	p, errs := planSeries(r, jst(t, "2026-09-14", "10:00"), jst(t, "2026-09-14", "11:00"), false)
	if len(errs) > 0 {
		t.Fatal(errs)
	}
	// 9/21 を取り消しても、回数で終わる予定は延びない（最後は 10/5 のまま）
	got := p.intervals(map[string]bool{"2026-09-21": true})
	if len(got) != 3 || timeutil.Format(got[1].start) != jst(t, "2026-09-28", "10:00") || p.endAt != jst(t, "2026-10-05", "11:00") {
		t.Fatalf("取り消した日の扱い: %+v / %s", got, p.endAt)
	}
}

func TestCapsAreExplained(t *testing.T) {
	// 回数は 500 まで
	if _, errs := parseRepeat(Repeat{Freq: FreqDaily, Count: 501}); !strings.Contains(errs["repeat_count"], "500") {
		t.Errorf("501 回: %v", errs)
	}
	start, end := jst(t, "2026-09-14", "10:00"), jst(t, "2026-09-14", "11:00")
	// 終わりの日は 2 年後の前日まで
	_, errs := planSeries(mustRule(t, Repeat{Freq: FreqWeekly, Weekdays: []int{1}, Until: "2028-09-14"}), start, end, false)
	if !strings.Contains(errs["repeat_until"], "2028/9/13 まで") {
		t.Errorf("2 年を超える終わりの日: %v", errs)
	}
	if _, errs := planSeries(mustRule(t, Repeat{Freq: FreqWeekly, Weekdays: []int{1}, Until: "2028-09-13"}), start, end, false); len(errs) > 0 {
		t.Errorf("ちょうど 2 年の終わりの日を拒否しました: %v", errs)
	}
	// 毎日を 2 年近く続けると 500 回を超える。終わりの日の上限を示す
	_, errs = planSeries(mustRule(t, Repeat{Freq: FreqDaily, Until: "2028-09-13"}), start, end, false)
	if !strings.Contains(errs["repeat_until"], "500 回を超えます") || !strings.Contains(errs["repeat_until"], "2028/1/26 まで") {
		t.Errorf("500 回を超える終わりの日: %v", errs)
	}
	if p, errs := planSeries(mustRule(t, Repeat{Freq: FreqDaily, Until: "2028-01-26"}), start, end, false); len(errs) > 0 || len(p.occs) != 500 {
		t.Errorf("ちょうど 500 回: %v", errs)
	}
	// 回数で 2 年を超える（毎月 25 回）は、2 年でおさまる回数を示す
	_, errs = planSeries(mustRule(t, Repeat{Freq: FreqMonthly, Count: 25}), start, end, false)
	if !strings.Contains(errs["repeat_count"], "24 回まで") {
		t.Errorf("2 年を超える回数: %v", errs)
	}
	// 展開は、決まりが壊れていても上限で止まる
	list, capped := rule{freq: FreqDaily, interval: 1}.dates(mustDay(t, "2026-09-14"), time.Time{})
	if len(list) != MaxOccurrences || !capped {
		t.Errorf("終わりの無い決まりの展開: %d 回（上限 %v）", len(list), capped)
	}
}

func TestSeriesMustNotOverlapItselfOrBeEmpty(t *testing.T) {
	// 2 日間の終日の予定を毎日は、回どうしが重なる
	_, errs := planSeries(mustRule(t, Repeat{Freq: FreqDaily, Count: 3}), jst(t, "2026-09-14", "00:00"), jst(t, "2026-09-16", "00:00"), true)
	if !strings.Contains(errs["repeat"], "重なります") {
		t.Errorf("重なるくり返し: %v", errs)
	}
	// 毎週なら 2 日間でも重ならない
	p, errs := planSeries(mustRule(t, Repeat{Freq: FreqWeekly, Weekdays: []int{1}, Count: 3}), jst(t, "2026-09-14", "00:00"), jst(t, "2026-09-16", "00:00"), true)
	if len(errs) > 0 || p.endAt != jst(t, "2026-09-30", "00:00") {
		t.Errorf("毎週の 2 日間の予定: %v %v", errs, p)
	}
	// 夜をまたぐ予定（22:00〜翌 6:00）を毎日は重ならない
	if _, errs := planSeries(mustRule(t, Repeat{Freq: FreqDaily, Count: 3}), jst(t, "2026-09-14", "22:00"), jst(t, "2026-09-15", "06:00"), false); len(errs) > 0 {
		t.Errorf("夜をまたぐ毎日の予定: %v", errs)
	}
	// 1 回も入らない決まり（月曜から始めて火曜だけ・終わりが月曜）
	_, errs = planSeries(mustRule(t, Repeat{Freq: FreqWeekly, Weekdays: []int{2}, Until: "2026-09-14"}), jst(t, "2026-09-14", "10:00"), jst(t, "2026-09-14", "11:00"), false)
	if !strings.Contains(errs["repeat_until"], "2026/9/15") {
		t.Errorf("1 回も入らない決まり: %v", errs)
	}
}

func TestOverlapsFindsEveryPair(t *testing.T) {
	at := func(h int) time.Time { return time.Date(2026, 9, 14, h, 0, 0, 0, loc) }
	a := []interval{{at(9), at(10)}, {at(12), at(13)}, {at(15), at(16)}}
	b := []interval{{at(8), at(18)}, {at(10), at(11)}, {at(12), at(12).Add(30 * time.Minute)}}
	got := overlaps(a, b)
	want := [][2]int{{0, 0}, {1, 0}, {1, 2}, {2, 0}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("重なりの組: %v", got)
	}
}
