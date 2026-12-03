package attendance

import (
	"fmt"
	"sort"
	"strings"

	"gyomu/app/internal/legal"
)

// ---------------------------------------------------------------------------
// 変形労働時間制（1 か月単位: 労基法32条の2 / 1 年単位: 労基法32条の4・施行規則12条の4）。
// ---------------------------------------------------------------------------
//
//   - 対象期間の勤務日・勤務時間を、期間が始まる前に確定する（確定するまで時間外を計算しない）。
//     確定したあとに変えるには、権限（attendance.worksystem:change）・理由・履歴が要る
//   - 時間外の判定は 日 → 週 → 対象期間 の三段階で行い、すでに数えた時間は差し引いて二重に数えない
//   - 深夜・法定休日・36協定・有給の扱いは、通常の労働時間制と同じ
//
// 三段階の判定は **行政解釈によるもので、一次資料（通達）の本文は今回の調査では確認できていない**
// （legal-digest-2026-09.md D-3・E-4）。画面・ヘルプ・ADR にもそのことを書く。
// 変形労働時間制は、この判定をしないと時間外を数えられないため、統括の判断で実装している。

// VariableInterpretationNote は、三段階の判定の出どころ（画面・出力・ヘルプで共通に出す）。
const VariableInterpretationNote = "日→週→対象期間の三段階で時間外を判定する方法は、行政解釈によるものです（一次資料の本文は未確認）。" +
	"条文（労働基準法 第32条の2・第32条の4、同施行規則 第12条の2・第12条の4）に定めがあるのは、期間・総枠・日数と時間の限度・届出などで、" +
	"時間外の数え方の順序ではありません。実際の運用は社会保険労務士などの専門家にご確認ください。"

// VariableNo44hText は、変形労働時間制でも週44時間の特例に対応していないこと。
const VariableNo44hText = "44時間の特例は未対応"

// VariableParams は変形労働時間制の設定（work_pattern_version.system_params）。
type VariableParams struct {
	// Months は対象期間の長さ（勤怠の月の数）。1 か月単位は 1、1 年単位は 2〜12（労基法32条の4第1項「1箇月を超え1年以内」）
	Months int `json:"months"`
	// StartPeriod は最初の対象期間の勤怠の月（YYYY-MM）。起算日はその月の期間の初日（施行規則12条の2第1項）
	StartPeriod string `json:"start_period"`
	// SpecialFrom・SpecialTo は特定期間（1 年単位。連続して労働させる日数の限度が変わる。施行規則12条の4第5項）
	SpecialFrom string `json:"special_from"`
	SpecialTo   string `json:"special_to"`
	// AgreementExpiresOn は労使協定の有効期間の終わり（1 年単位で必要）
	AgreementExpiresOn string `json:"agreement_expires_on"`
}

// Summary は変形労働時間制の設定の要約。
func (v VariableParams) Summary() string {
	parts := []string{fmt.Sprintf("対象期間 %d か月", v.Months)}
	if v.StartPeriod != "" {
		parts = append(parts, "起算 "+v.StartPeriod)
	}
	if v.SpecialFrom != "" && v.SpecialTo != "" {
		parts = append(parts, "特定期間 "+v.SpecialFrom+"〜"+v.SpecialTo)
	}
	return strings.Join(parts, "・")
}

// longYear は、対象期間が 3 か月を超えるか（労働日数 280 日・週48時間の限度が加わる。施行規則12条の4第3項・第4項）。
func (v VariableParams) longYear() bool { return v.Months > 3 }

// validateVariable は変形労働時間制の設定を確かめる。
func validateVariable(v *VariableParams, system string, errs map[string]string) {
	key := func(k, msg string) {
		if _, ok := errs[k]; !ok {
			errs[k] = msg
		}
	}
	if system == WorkSystemVariableMonth {
		v.Months = 1
		v.SpecialFrom, v.SpecialTo, v.AgreementExpiresOn = "", "", ""
	} else {
		if v.Months == 0 {
			v.Months = 12
		}
		if v.Months < 2 || v.Months > 12 {
			key("system.months", "1年単位の変形労働時間制の対象期間は 2〜12 か月で選んでください（労働基準法 第32条の4第1項で「1箇月を超え1年以内」と定められています）。")
		}
		if _, ok := parseDate(v.AgreementExpiresOn); !ok {
			key("system.agreement_expires_on", "労使協定の有効期間の終わりの日を入れてください（労働基準法 第32条の4第1項第5号・同施行規則 第12条の4）。"+
				"労使協定は様式第4号で所轄の労働基準監督署長へ届け出る必要があります（同施行規則 第12条の4第6項）。")
		}
		okFrom := v.SpecialFrom == ""
		okTo := v.SpecialTo == ""
		if v.SpecialFrom != "" {
			_, okFrom = parseDate(v.SpecialFrom)
		}
		if v.SpecialTo != "" {
			_, okTo = parseDate(v.SpecialTo)
		}
		if !okFrom || !okTo || (v.SpecialFrom == "") != (v.SpecialTo == "") || (v.SpecialFrom != "" && v.SpecialTo < v.SpecialFrom) {
			key("system.special_from", "特定期間は、はじめとおわりの日を両方入れてください（設けないときは両方を空に）。")
		}
	}
	if !validPeriodLabel(v.StartPeriod) {
		key("system.start_period", "対象期間の起算（最初の対象期間の月）を「2026-10」の形で選んでください（労働基準法施行規則 第12条の2第1項で、起算日を明らかにすることが求められています）。")
	}
}

// variableNotices は、変形労働時間制の設定について画面に出す知らせ。
func variableNotices(v VariableParams, system string, special44h bool) []string {
	out := []string{VariableInterpretationNote}
	if system == WorkSystemVariableMonth {
		out = append(out, "1か月単位の変形労働時間制は、労使協定または就業規則その他これに準ずるもので定めます。労使協定によるときは、"+
			"所轄の労働基準監督署長への届出が必要です（労働基準法 第32条の2第2項）。届出はこのシステムでは行えません。")
	} else {
		out = append(out, "1年単位の変形労働時間制は労使協定で定め、様式第4号で所轄の労働基準監督署長へ届け出ます（労働基準法施行規則 第12条の4第6項）。"+
			"対象期間を区分したときは、最初の期間を除く各期間の初日の少なくとも30日前に、過半数代表の同意を得て労働日・労働時間を書面で定める必要があります"+
			"（労働基準法 第32条の4第2項）。")
		if v.longYear() {
			out = append(out, "対象期間が3か月を超えるため、36協定の限度時間は1か月42時間・1年320時間になります（労働基準法 第36条第4項）。")
		}
	}
	if special44h {
		out = append(out, "この会社は「週44時間の特例」の設定になっていますが、変形労働時間制では"+VariableNo44hText+"です。週40時間の総枠で数えます。")
	}
	return out
}

// ---------------------------------------------------------------------------
// 1 日の計算（日→週の二段階。対象期間は精算で数える）
// ---------------------------------------------------------------------------

type variableSystem struct {
	code  string
	label string
}

func (v variableSystem) Code() string  { return v.code }
func (v variableSystem) Label() string { return v.label }

// Day は変形労働時間制の 1 日を数える。
//
//   - 1 日: 前もって決めた所定が法定労働時間（8 時間）を超える日はその所定、それ以外の日は 8 時間 を超えた分が時間外
//   - 週: 前もって決めた所定の合計が法定労働時間（40 時間）を超える週はその合計、それ以外の週は 40 時間 を超えた分が時間外
//     （1 日で数えた分は除く）
//   - 対象期間: 精算（settlement.go）で数える（日・週で数えた分は除く）
//
// 対象期間を確定していない日（DayPlan.SystemFixed が false）は、時間外を数えない（実績に合わせて基準を
// あとから決めないため）。労働時間・休憩・深夜・法定休日労働は数える。
func (v variableSystem) Day(in DayInput, p Params, weekSoFar int) DayResult {
	r := computeBase(in, p)
	if r.Incomplete {
		return r
	}
	switch {
	case in.DayType == DayLegalHoliday:
		r.Holiday = r.Work
	case in.Sched != nil && !in.Sched.SystemFixed:
		// 確定前: 日・週の時間外は数えない（画面に「確定していないため計算していません」と出す）
	default:
		planned := scheduledOf(in, p)
		dailyLimit := p.DailyLimit
		if planned > dailyLimit {
			dailyLimit = planned
		}
		weeklyLimit := p.WeeklyLimit
		if in.WeekPlanned > weeklyLimit {
			weeklyLimit = in.WeekPlanned
		}
		splitOvertime(&r, dailyLimit, weeklyLimit, weekSoFar, planned)
	}
	applyLateEarly(&r, in, p)
	breakNotes(&r, p)
	return r
}

func (variableSystem) Settle(SettlementInput) SettlementResult { return SettlementResult{} }

// ---------------------------------------------------------------------------
// 確定するときの確かめ（法令上の限度）
// ---------------------------------------------------------------------------

// 1 年単位の変形労働時間制の限度（労働基準法施行規則 第12条の4）。
const (
	yearDayLimit      = 10 * 60 // 1 日 10 時間（第4項）
	yearWeekLimit     = 52 * 60 // 1 週 52 時間（第4項）
	yearWeek48        = 48 * 60 // 対象期間が 3 か月を超えるときの「週48時間」（第4項1号・2号）
	yearWorkDaysPer1Y = 280     // 1 年あたりの労働日数の限度（第3項。対象期間が 3 か月を超えるとき）
	yearRunLimit      = 6       // 連続して労働させる日数の限度（第5項）
	yearRunSpecial    = 12      // 特定期間（1 週間に 1 日の休日が確保できる日数。第5項）
	yearWeek48Run     = 3       // 週48時間を超える週が連続してよい数（第4項1号）
	yearWeek48PerQuar = 3       // 3 か月ごとの区分で、週48時間を超える週の初日の数（第4項2号）
)

// PlanDay は、確定した対象期間の 1 日（勤務日か休日か・その日の所定労働時間）。
type PlanDay struct {
	Date    string `json:"d"`
	DayType string `json:"t"`
	Minutes int    `json:"m"`
}

// PlanCheck は、確定するときの確かめの結果。
type PlanCheck struct {
	From string `json:"from"`
	To   string `json:"to"`
	Days int    `json:"days"`
	// WorkDays は勤務日の数、PlannedMinutes は勤務日の所定労働時間の合計
	WorkDays       int `json:"work_days"`
	PlannedMinutes int `json:"planned_minutes"`
	// FrameMinutes は対象期間の法定労働時間の総枠（週40時間×暦日数÷7）
	FrameMinutes int `json:"frame_minutes"`
	// Violations は、この設定では確定できない理由（法令上の限度を超えているもの）
	Violations []string `json:"violations"`
	// Notices は、確定はできるが確かめてほしいこと
	Notices []string `json:"notices"`
}

// OK は確定できるか。
func (c PlanCheck) OK() bool { return len(c.Violations) == 0 }

// checkPlan は、確定しようとしている対象期間の勤務日・勤務時間を、法令上の限度に照らす。
//
// 共通: 対象期間の所定労働時間の合計が総枠（40 時間×暦日数÷7）を超えないこと
// （労基法32条の2第1項・32条の4第1項。週44時間の特例は未対応）
// 1 年単位だけ: 1 日 10 時間・1 週 52 時間・連続労働日数・（3 か月を超えるとき）労働日数 280 日換算・週48時間の回数
func checkPlan(days []PlanDay, from, to string, v VariableParams, system string, l *legal.Labor) PlanCheck {
	c := PlanCheck{From: from, To: to, Days: len(days), Violations: []string{}, Notices: []string{}}
	fm := legal.FormatMinutes
	sort.Slice(days, func(i, j int) bool { return days[i].Date < days[j].Date })
	for _, d := range days {
		if d.DayType == DayWorkday {
			c.WorkDays++
			c.PlannedMinutes += d.Minutes
		}
	}
	c.FrameMinutes = weeklyFrameMinutes(l.WeeklyLimit, c.Days)
	if c.PlannedMinutes > c.FrameMinutes {
		c.Violations = append(c.Violations, fmt.Sprintf(
			"対象期間の所定労働時間の合計が %s で、法定労働時間の総枠 %s（週40時間×%d日÷7）を超えています。勤務日か勤務時間を減らしてください。",
			fm(c.PlannedMinutes), fm(c.FrameMinutes), c.Days))
	}
	if system != WorkSystemVariableYear {
		return c
	}

	var longDays, longWeeks []string
	for _, d := range days {
		if d.DayType == DayWorkday && d.Minutes > yearDayLimit {
			longDays = append(longDays, jpDate(d.Date))
		}
	}
	if len(longDays) > 0 {
		c.Violations = append(c.Violations, fmt.Sprintf("1日の労働時間が10時間を超える日があります（%s）。1年単位の変形労働時間制の1日の限度は10時間です（労働基準法施行規則 第12条の4第4項）。",
			strings.Join(limitList(longDays, 8), "、")))
	}
	// 週は対象期間の初日から 7 日ごとに区切る
	weeks := weeksOfPlan(days)
	var over48 []int
	for i, w := range weeks {
		if w.minutes > yearWeekLimit {
			longWeeks = append(longWeeks, fmt.Sprintf("%sの週（%s）", jpDate(w.from), fm(w.minutes)))
		}
		if w.minutes > yearWeek48 {
			over48 = append(over48, i)
		}
	}
	if len(longWeeks) > 0 {
		c.Violations = append(c.Violations, fmt.Sprintf("1週間の労働時間が52時間を超える週があります（%s）。1年単位の変形労働時間制の1週の限度は52時間です（労働基準法施行規則 第12条の4第4項）。",
			strings.Join(limitList(longWeeks, 6), "、")))
	}
	if v.longYear() {
		limit := yearWorkDaysPer1Y * c.Days / 365
		if c.WorkDays > limit {
			c.Violations = append(c.Violations, fmt.Sprintf("勤務日が %d 日で、労働日数の限度 %d 日を超えています（対象期間が3か月を超えるときは1年あたり280日。%d日の期間に直しています。労働基準法施行規則 第12条の4第3項）。",
				c.WorkDays, limit, c.Days))
		}
		if run := maxRun(over48); run > yearWeek48Run {
			c.Violations = append(c.Violations, fmt.Sprintf("1週間の労働時間が48時間を超える週が %d 週続いています。続けてよいのは3週までです（労働基準法施行規則 第12条の4第4項第1号）。", run))
		}
		for q, n := range quarterCounts(weeks, over48) {
			if n > yearWeek48PerQuar {
				c.Violations = append(c.Violations, fmt.Sprintf("対象期間を初日から3か月ごとに区分した %d 番目の期間で、1週間の労働時間が48時間を超える週の初日が %d 回あります。3回までです（労働基準法施行規則 第12条の4第4項第2号）。",
					q+1, n))
			}
		}
	}
	if bad := longRuns(days, v); len(bad) > 0 {
		c.Violations = append(c.Violations, fmt.Sprintf("連続して勤務する日が限度を超えています（%s）。連続して労働させる日数の限度は6日です（特定期間は、1週間に1日の休日が確保できる日数まで）。労働基準法施行規則 第12条の4第5項。",
			strings.Join(limitList(bad, 5), "、")))
	}
	return c
}

type planWeek struct {
	from    string
	minutes int
}

// weeksOfPlan は、対象期間の初日から 7 日ごとに区切った各週の所定労働時間を返す。
func weeksOfPlan(days []PlanDay) []planWeek {
	var out []planWeek
	for i := 0; i < len(days); i += 7 {
		w := planWeek{from: days[i].Date}
		for j := i; j < i+7 && j < len(days); j++ {
			if days[j].DayType == DayWorkday {
				w.minutes += days[j].Minutes
			}
		}
		out = append(out, w)
	}
	return out
}

// maxRun は、連続する番号の最も長い並びの長さを返す。
func maxRun(idx []int) int {
	best, cur := 0, 0
	prev := -2
	for _, i := range idx {
		if i == prev+1 {
			cur++
		} else {
			cur = 1
		}
		if cur > best {
			best = cur
		}
		prev = i
	}
	return best
}

// quarterCounts は、対象期間を初日から 3 か月（13 週として数える）ごとに区分し、週48時間を超える週の初日の数を返す。
func quarterCounts(weeks []planWeek, over48 []int) []int {
	if len(weeks) == 0 {
		return nil
	}
	out := make([]int, (len(weeks)+12)/13)
	for _, i := range over48 {
		q := i / 13
		if q < len(out) {
			out[q]++
		}
	}
	return out
}

// longRuns は、連続して勤務する日が限度を超えている並びの説明を返す。
// 並びのすべての日が特定期間の中にあるときだけ 12 日まで、そうでなければ 6 日までとする（安全側）。
func longRuns(days []PlanDay, v VariableParams) []string {
	var out []string
	start, count, allSpecial := "", 0, true
	flush := func(end string) {
		if count == 0 {
			return
		}
		limit := yearRunLimit
		if allSpecial && v.SpecialFrom != "" {
			limit = yearRunSpecial
		}
		if count > limit {
			out = append(out, fmt.Sprintf("%s〜%s（%d日連続・限度%d日）", jpDate(start), jpDate(end), count, limit))
		}
		start, count, allSpecial = "", 0, true
	}
	last := ""
	for _, d := range days {
		if d.DayType != DayWorkday {
			flush(last)
			continue
		}
		if count == 0 {
			start = d.Date
		}
		count++
		last = d.Date
		if v.SpecialFrom == "" || d.Date < v.SpecialFrom || d.Date > v.SpecialTo {
			allSpecial = false
		}
	}
	flush(last)
	return out
}
