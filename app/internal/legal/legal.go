// Package legal は法令に由来する基準値（法令ルールマスター）を読む。
//
// 方針
//   - 法令の数値はコードに書かず、出典と確認日つきで DB に持つ（legal_rule_set / legal_rule_value）
//   - ある日に使う値は「適用開始日がその日以前で最も新しい組」
//   - 行は追記のみ（DB のトリガで更新・削除を拒否する）。法改正は新しい組を足して表す
package legal

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"gyomu/app/internal/store"
)

// CodeLaborStandards は労働時間・休暇に関する組のコード。
const CodeLaborStandards = "labor_standards"

// ErrNoRules は法令ルールが 1 件も登録されていないことを表す。
var ErrNoRules = errors.New("法令ルールが登録されていません")

// Value は 1 つの基準値。
type Value struct {
	Key     string `json:"key"`
	Label   string `json:"label"`
	Unit    string `json:"unit"`
	Basis   string `json:"basis"`
	Display string `json:"display"`
	raw     string
}

// RuleSet は適用開始日ごとの基準値の組。
type RuleSet struct {
	ID            int64   `json:"id"`
	Code          string  `json:"code"`
	Name          string  `json:"name"`
	EffectiveFrom string  `json:"effective_from"`
	SourceTitle   string  `json:"source_title"`
	SourceURL     string  `json:"source_url"`
	ConfirmedOn   string  `json:"confirmed_on"`
	Note          string  `json:"note"`
	Values        []Value `json:"values"`
}

func (rs *RuleSet) value(key string) (Value, bool) {
	for _, v := range rs.Values {
		if v.Key == key {
			return v, true
		}
	}
	return Value{}, false
}

func loadSet(ctx context.Context, q store.Queryer, id int64) (*RuleSet, error) {
	rs := &RuleSet{}
	err := q.QueryRowContext(ctx, `
        SELECT id, code, name, effective_from, source_title, source_url, confirmed_on, note
        FROM legal_rule_set WHERE id = ?`, id).
		Scan(&rs.ID, &rs.Code, &rs.Name, &rs.EffectiveFrom, &rs.SourceTitle, &rs.SourceURL, &rs.ConfirmedOn, &rs.Note)
	if err != nil {
		return nil, fmt.Errorf("法令ルールを読み込めません: %w", err)
	}
	rows, err := q.QueryContext(ctx, `
        SELECT key, value_json, unit, label, basis FROM legal_rule_value
        WHERE rule_set_id = ? ORDER BY id`, id)
	if err != nil {
		return nil, fmt.Errorf("法令ルールの値を読み込めません: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var v Value
		if err := rows.Scan(&v.Key, &v.raw, &v.Unit, &v.Label, &v.Basis); err != nil {
			return nil, err
		}
		v.Display = display(v)
		rs.Values = append(rs.Values, v)
	}
	return rs, rows.Err()
}

// setIDs は組の ID を適用開始日の古い順に返す。
func setIDs(ctx context.Context, q store.Queryer, code string) ([]int64, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT id FROM legal_rule_set WHERE code = ? ORDER BY effective_from`, code)
	if err != nil {
		return nil, fmt.Errorf("法令ルールを読み込めません: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// Load は date（YYYY-MM-DD）に使う組を読む。
// date がどの組の適用開始日よりも前なら、最も古い組を返し、before を true にする。
func Load(ctx context.Context, q store.Queryer, code, date string) (rs *RuleSet, before bool, err error) {
	var id int64
	err = q.QueryRowContext(ctx, `
        SELECT id FROM legal_rule_set WHERE code = ? AND effective_from <= ?
        ORDER BY effective_from DESC LIMIT 1`, code, date).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		before = true
		err = q.QueryRowContext(ctx, `
            SELECT id FROM legal_rule_set WHERE code = ?
            ORDER BY effective_from ASC LIMIT 1`, code).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, false, ErrNoRules
		}
	}
	if err != nil {
		return nil, false, fmt.Errorf("法令ルールを読み込めません: %w", err)
	}
	rs, err = loadSet(ctx, q, id)
	return rs, before, err
}

// ---------------------------------------------------------------------------
// 労働時間・休暇の基準値
// ---------------------------------------------------------------------------

// Labor は労働時間・休暇の基準値を型つきで持つ。時間は分、率は百分率。
type Labor struct {
	Set *RuleSet

	DailyLimit         int
	WeeklyLimit        int
	SpecialWeeklyLimit int

	BreakThresholdShort int
	BreakThresholdLong  int
	BreakShort          int
	BreakLong           int

	OvertimeMonth          int
	OvertimeYear           int
	OvertimeMonthIrregular int
	OvertimeYearIrregular  int
	SpecialYear            int
	SpecialMonth           int // 時間外＋休日の合計は、この時間「未満」
	SpecialAverage         int
	SpecialMonths          int

	Over60Threshold int
	PremiumOvertime int
	PremiumOver60   int
	PremiumHoliday  int
	PremiumNight    int
	NightStart      int // 0:00 からの分
	NightEnd        int

	AnnualNormal              []int
	AnnualProportional        map[int][]int
	ProportionalWeeklyMinutes int
	ProportionalWeeklyDays    int
	MandatoryThreshold        int // 年5日の対象になる付与日数（この日数以上）
	MandatoryDays             int
	ExpiryYears               int
}

func parseLabor(rs *RuleSet) (*Labor, error) {
	l := &Labor{Set: rs}
	var bad []string
	intv := func(key string) int {
		v, ok := rs.value(key)
		if !ok {
			bad = append(bad, key)
			return 0
		}
		n, err := strconv.Atoi(strings.TrimSpace(v.raw))
		if err != nil {
			bad = append(bad, key)
		}
		return n
	}
	clock := func(key string) int {
		v, ok := rs.value(key)
		if !ok {
			bad = append(bad, key)
			return 0
		}
		var s string
		if err := json.Unmarshal([]byte(v.raw), &s); err != nil {
			bad = append(bad, key)
			return 0
		}
		m, ok := ParseClock(s)
		if !ok {
			bad = append(bad, key)
		}
		return m
	}

	l.DailyLimit = intv("daily_limit_minutes")
	l.WeeklyLimit = intv("weekly_limit_minutes")
	l.SpecialWeeklyLimit = intv("special_weekly_limit_minutes")
	l.BreakThresholdShort = intv("break_threshold_short_minutes")
	l.BreakThresholdLong = intv("break_threshold_long_minutes")
	l.BreakShort = intv("break_over_6h_minutes")
	l.BreakLong = intv("break_over_8h_minutes")
	l.OvertimeMonth = intv("overtime_limit_month_minutes")
	l.OvertimeYear = intv("overtime_limit_year_minutes")
	l.OvertimeMonthIrregular = intv("overtime_limit_month_irregular_minutes")
	l.OvertimeYearIrregular = intv("overtime_limit_year_irregular_minutes")
	l.SpecialYear = intv("special_limit_year_minutes")
	l.SpecialMonth = intv("special_limit_month_minutes")
	l.SpecialAverage = intv("special_average_minutes")
	l.SpecialMonths = intv("special_months_per_year")
	l.Over60Threshold = intv("over60_threshold_minutes")
	l.PremiumOvertime = intv("premium_overtime_percent")
	l.PremiumOver60 = intv("premium_over60_percent")
	l.PremiumHoliday = intv("premium_holiday_percent")
	l.PremiumNight = intv("premium_night_percent")
	l.NightStart = clock("night_start")
	l.NightEnd = clock("night_end")
	l.ProportionalWeeklyMinutes = intv("annual_leave_proportional_weekly_minutes")
	l.ProportionalWeeklyDays = intv("annual_leave_proportional_weekly_days")
	l.MandatoryThreshold = intv("annual_leave_mandatory_threshold_days")
	l.MandatoryDays = intv("annual_leave_mandatory_days")
	l.ExpiryYears = intv("annual_leave_expiry_years")

	if v, ok := rs.value("annual_leave_normal_days"); !ok || json.Unmarshal([]byte(v.raw), &l.AnnualNormal) != nil || len(l.AnnualNormal) == 0 {
		bad = append(bad, "annual_leave_normal_days")
	}
	if v, ok := rs.value("annual_leave_proportional_days"); ok {
		var m map[string][]int
		if json.Unmarshal([]byte(v.raw), &m) != nil {
			bad = append(bad, "annual_leave_proportional_days")
		} else {
			l.AnnualProportional = map[int][]int{}
			for k, days := range m {
				n, err := strconv.Atoi(k)
				if err != nil || len(days) == 0 {
					bad = append(bad, "annual_leave_proportional_days")
					break
				}
				l.AnnualProportional[n] = days
			}
		}
	} else {
		bad = append(bad, "annual_leave_proportional_days")
	}

	if len(bad) > 0 {
		return nil, fmt.Errorf("法令ルール（%s から適用）の値が足りないか正しくありません: %s",
			rs.EffectiveFrom, strings.Join(bad, ", "))
	}
	return l, nil
}

// LoadLabor は date に使う労働時間・休暇の基準値を読む。
func LoadLabor(ctx context.Context, q store.Queryer, date string) (*Labor, bool, error) {
	rs, before, err := Load(ctx, q, CodeLaborStandards, date)
	if err != nil {
		return nil, false, err
	}
	l, err := parseLabor(rs)
	return l, before, err
}

// Basis は基準値の根拠（条文）を返す。
func (l *Labor) Basis(key string) string {
	if v, ok := l.Set.value(key); ok {
		return v.Basis
	}
	return ""
}

// Reference は画面に添える根拠の説明（例: 「労働基準法 第36条第4項（2026-09-10 確認）」）。
func (l *Labor) Reference(key string) string {
	b := l.Basis(key)
	if b == "" {
		b = l.Set.Name
	}
	return b + "（" + l.Set.ConfirmedOn + " 確認）"
}

// AnnualLeaveDays は年次有給休暇の付与日数を返す。
//
//	grantIndex: 0 = 雇入れから 6 か月、1 = 1 年 6 か月 …、6 以上 = 6 年 6 か月以上
//	weeklyDays / weeklyMinutes: 週の所定労働日数・所定労働時間（分）
//
// 比例付与の対象（週の所定労働時間が基準未満で、かつ週の所定労働日数が基準以下）なら proportional を true にする。
func (l *Labor) AnnualLeaveDays(grantIndex, weeklyDays, weeklyMinutes int) (days int, proportional bool) {
	if grantIndex < 0 {
		return 0, false
	}
	pick := func(tbl []int) int {
		if len(tbl) == 0 {
			return 0
		}
		if grantIndex >= len(tbl) {
			return tbl[len(tbl)-1]
		}
		return tbl[grantIndex]
	}
	if weeklyMinutes >= l.ProportionalWeeklyMinutes || weeklyDays > l.ProportionalWeeklyDays {
		return pick(l.AnnualNormal), false
	}
	return pick(l.AnnualProportional[weeklyDays]), true
}

// Book は同じコードの組をすべて持ち、日付に応じて使い分ける。
type Book struct {
	sets []*Labor // 適用開始日の古い順
}

// LoadLaborBook は労働時間・休暇の組をすべて読む。
func LoadLaborBook(ctx context.Context, q store.Queryer) (*Book, error) {
	ids, err := setIDs(ctx, q, CodeLaborStandards)
	if err != nil {
		return nil, err
	}
	if len(ids) == 0 {
		return nil, ErrNoRules
	}
	b := &Book{}
	for _, id := range ids {
		rs, err := loadSet(ctx, q, id)
		if err != nil {
			return nil, err
		}
		l, err := parseLabor(rs)
		if err != nil {
			return nil, err
		}
		b.sets = append(b.sets, l)
	}
	return b, nil
}

// For は date に使う組を返す。date が最も古い組の適用開始日より前なら、最も古い組と true を返す。
func (b *Book) For(date string) (*Labor, bool) {
	var cur *Labor
	for _, l := range b.sets {
		if l.Set.EffectiveFrom <= date {
			cur = l
		}
	}
	if cur == nil {
		return b.sets[0], true
	}
	return cur, false
}

// ---------------------------------------------------------------------------
// 表示
// ---------------------------------------------------------------------------

// ParseClock は "HH:MM" を 0:00 からの分に直す。
func ParseClock(s string) (int, bool) {
	s = strings.TrimSpace(s)
	parts := strings.Split(s, ":")
	if len(parts) != 2 || len(parts[1]) != 2 {
		return 0, false
	}
	h, err1 := strconv.Atoi(parts[0])
	m, err2 := strconv.Atoi(parts[1])
	if err1 != nil || err2 != nil || h < 0 || h > 23 || m < 0 || m > 59 {
		return 0, false
	}
	return h*60 + m, true
}

// FormatMinutes は分を「45時間」「7時間30分」「30分」の形にする。
func FormatMinutes(n int) string {
	sign := ""
	if n < 0 {
		sign, n = "-", -n
	}
	h, m := n/60, n%60
	switch {
	case h > 0 && m > 0:
		return fmt.Sprintf("%s%d時間%d分", sign, h, m)
	case h > 0:
		return fmt.Sprintf("%s%d時間", sign, h)
	default:
		return fmt.Sprintf("%s%d分", sign, m)
	}
}

func joinInts(a []int, sep string) string {
	parts := make([]string, len(a))
	for i, n := range a {
		parts[i] = strconv.Itoa(n)
	}
	return strings.Join(parts, sep)
}

func display(v Value) string {
	raw := strings.TrimSpace(v.raw)
	switch v.Unit {
	case "minutes":
		if n, err := strconv.Atoi(raw); err == nil {
			return FormatMinutes(n)
		}
	case "percent":
		return raw + "%"
	case "time":
		var s string
		if json.Unmarshal([]byte(raw), &s) == nil {
			return s
		}
	case "months":
		return raw + "か月"
	case "years":
		return raw + "年"
	case "days":
		switch {
		case strings.HasPrefix(raw, "["):
			var a []int
			if json.Unmarshal([]byte(raw), &a) == nil {
				return joinInts(a, "・") + "日"
			}
		case strings.HasPrefix(raw, "{"):
			var m map[string][]int
			if json.Unmarshal([]byte(raw), &m) == nil {
				keys := make([]string, 0, len(m))
				for k := range m {
					keys = append(keys, k)
				}
				sort.Sort(sort.Reverse(sort.StringSlice(keys)))
				parts := make([]string, 0, len(keys))
				for _, k := range keys {
					parts = append(parts, "週"+k+"日: "+joinInts(m[k], "・")+"日")
				}
				return strings.Join(parts, " ／ ")
			}
		default:
			return raw + "日"
		}
	}
	return raw
}
