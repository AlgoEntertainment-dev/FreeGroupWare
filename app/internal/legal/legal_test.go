package legal_test

import (
	"context"
	"strings"
	"testing"

	"gyomu/app/internal/legal"
	"gyomu/app/internal/testfixture"
)

// 法令の値はマイグレーションのルールマスターから読み、コードには持たない。
func TestLaborRulesFromMaster(t *testing.T) {
	ctx := context.Background()
	db := testfixture.NewDB(t)

	l, before, err := legal.LoadLabor(ctx, db.Read(), "2026-09-10")
	if err != nil || before {
		t.Fatalf("法令ルールを読み込めません: before=%v err=%v", before, err)
	}
	checks := []struct {
		name      string
		got, want int
	}{
		{"1日の法定労働時間", l.DailyLimit, 480}, {"1週の法定労働時間", l.WeeklyLimit, 2400},
		{"特例の週", l.SpecialWeeklyLimit, 2640}, {"休憩（6時間超）", l.BreakShort, 45}, {"休憩（8時間超）", l.BreakLong, 60},
		{"限度時間（月）", l.OvertimeMonth, 2700}, {"限度時間（年）", l.OvertimeYear, 21600},
		{"限度時間（月・1年変形）", l.OvertimeMonthIrregular, 2520}, {"限度時間（年・1年変形）", l.OvertimeYearIrregular, 19200},
		{"特別条項（年）", l.SpecialYear, 43200}, {"月の上限（未満）", l.SpecialMonth, 6000},
		{"複数月平均", l.SpecialAverage, 4800}, {"超えられる月数", l.SpecialMonths, 6},
		{"60時間", l.Over60Threshold, 3600}, {"割増（60時間超）", l.PremiumOver60, 50}, {"割増（休日）", l.PremiumHoliday, 35},
		{"深夜の始まり", l.NightStart, 22 * 60}, {"深夜の終わり", l.NightEnd, 5 * 60},
		{"年5日", l.MandatoryDays, 5}, {"時効", l.ExpiryYears, 2},
	}
	for _, c := range checks {
		if c.got != c.want {
			t.Errorf("%s = %d（想定 %d）", c.name, c.got, c.want)
		}
	}
	if l.Set.ConfirmedOn != "2026-09-10" || l.Set.SourceURL == "" {
		t.Errorf("出典・確認日: %+v", l.Set)
	}
	if !strings.Contains(l.Reference("overtime_limit_month_minutes"), "第36条第4項") {
		t.Errorf("根拠の表示: %s", l.Reference("overtime_limit_month_minutes"))
	}

	grants := []struct {
		idx, days, minutes int
		want               int
		proportional       bool
	}{
		{0, 5, 2400, 10, false}, {1, 5, 2400, 11, false}, {3, 5, 2400, 14, false}, {6, 5, 2400, 20, false}, {9, 5, 2400, 20, false},
		{0, 4, 1200, 7, true}, {6, 4, 1200, 15, true}, {2, 3, 1200, 6, true}, {1, 1, 300, 2, true},
		{0, 5, 1200, 10, false}, // 週5日なら時間が短くても通常の付与
		{0, 4, 1920, 10, false}, // 週32時間なら週4日でも通常の付与
		{0, 0, 0, 0, true},
	}
	for _, g := range grants {
		days, prop := l.AnnualLeaveDays(g.idx, g.days, g.minutes)
		if days != g.want || prop != g.proportional {
			t.Errorf("年休（%d回目・週%d日・週%d分）= %d日 比例=%v（想定 %d日 比例=%v）", g.idx+1, g.days, g.minutes, days, prop, g.want, g.proportional)
		}
	}

	found := false
	for _, v := range l.Set.Values {
		if v.Key == "annual_leave_proportional_days" {
			found = strings.Contains(v.Display, "週4日: 7・8・9・10・12・13・15日")
		}
	}
	if !found {
		t.Error("比例付与の表の表示が想定と異なります")
	}

	if _, before, err := legal.LoadLabor(ctx, db.Read(), "2020-01-01"); err != nil || !before {
		t.Errorf("適用開始日より前の日付: before=%v err=%v", before, err)
	}

	// 追記のみ（更新・削除は DB が拒否する）
	if _, err := db.Write().ExecContext(ctx, `UPDATE legal_rule_value SET value_json = '600' WHERE key = 'daily_limit_minutes'`); err == nil {
		t.Error("法令ルールの値を書き換えられました")
	}
	if _, err := db.Write().ExecContext(ctx, `DELETE FROM legal_rule_set`); err == nil {
		t.Error("法令ルールを削除できました")
	}
}
