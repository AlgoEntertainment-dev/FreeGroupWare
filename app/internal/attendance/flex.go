package attendance

import (
	"fmt"
	"strings"

	"gyomu/app/internal/legal"
)

// ---------------------------------------------------------------------------
// フレックスタイム制（労働基準法 第32条の3、同施行規則 第12条の3）。
// ---------------------------------------------------------------------------
//
// 通常の労働時間制の例外ではなく、勤務の型の「労働時間制」の 1 つとして実装する（SystemCalculator）。
//
//   - 1 日・1 週の法定労働時間で時間外を決めない。清算期間を平均して 1 週間あたり法定労働時間を超えた分が時間外
//     （労基法32条の3第1項。条文は e-Gov 法令検索で確認）
//   - 清算期間は 3 か月以内（同第1項）。1 か月を超えるときは、1 か月ごとに区分した各期間を平均して
//     1 週間あたり 50 時間を超えた分も、その区分の時間外になる（同第2項）
//   - 労使協定で定める事項（施行規則12条の3第1項）: 標準となる 1 日の労働時間（1号）・コアタイムを定める場合はその時間帯（2号）・
//     フレキシブルタイムを限る場合はその時間帯（3号）・清算期間が 1 か月を超えるときは協定の有効期間（4号）
//   - 深夜・法定休日の労働は、フレックスタイム制でも別に数える（この製品はこれまでどおり数える）
//
// この製品で対応しないもの（一次資料の本文を確認できなかったため。legal-digest-2026-09.md C-3・C-4・C-7）
//   - 週 44 時間の特例（特例措置対象事業場）: 常に 40 時間の総枠で数える
//   - 完全週休 2 日制の特例（労働日数×8 時間を総枠とする計算）: 常に 40 時間×暦日数÷7 で数える
//   - 不足時間の次の清算期間への繰り越し: 繰り越さず「不足時間」として示す（超過時間は決して繰り越さない）

// フレックスタイム制の対応していない扱い（画面・API・ヘルプで共通に出す）。
const (
	FlexNo44hText     = "44時間の特例は未対応"
	FlexNoCarryText   = "不足時間の繰り越しは未対応"
	FlexNoFullWeekend = "完全週休2日制の特例は未対応"
)

// flexUnsupported は、フレックスタイム制で対応していない扱いの説明（勤務の型・勤務表・ヘルプ）。
var flexUnsupported = []string{
	FlexNo44hText + "：商業・サービス業などの特例措置対象事業場でも、週40時間の総枠で数えます（根拠の条文の本文を確認できていないため）。",
	FlexNoFullWeekend + "：完全週休2日制の事業場でも、40時間×清算期間の暦日数÷7 を総枠にします（同上）。",
	FlexNoCarryText + "：清算期間の不足時間は次の期間へ繰り越さず、その期間の「不足時間」として示します。給与計算での扱い（欠勤控除など）は会社で決めてください。超過時間は繰り越しません（繰り越すと賃金の全額払いに反するおそれがあります）。",
}

// FlexUnsupported は、フレックスタイム制で対応していない扱いの説明を返す。
func FlexUnsupported() []string { return append([]string(nil), flexUnsupported...) }

// FlexParams はフレックスタイム制の設定（work_pattern_version.system_params）。
type FlexParams struct {
	// SettlementMonths は清算期間の長さ（勤怠の月の数。1〜3。労基法32条の3第1項）
	SettlementMonths int `json:"settlement_months"`
	// StartPeriod は最初の清算期間の勤怠の月（YYYY-MM）。清算期間の開始日は、その月の期間の初日（締日の翌日）
	StartPeriod string `json:"start_period"`
	// StandardDayMinutes は標準となる 1 日の労働時間（分。施行規則12条の3第1項1号）
	StandardDayMinutes int `json:"standard_day_minutes"`
	// CoreStart・CoreEnd はコアタイム（任意。同2号）
	CoreStart string `json:"core_start"`
	CoreEnd   string `json:"core_end"`
	// FlexStart・FlexEnd はフレキシブルタイム（任意。同3号）
	FlexStart string `json:"flex_start"`
	FlexEnd   string `json:"flex_end"`
	// FullFlex は完全フレックス（コアタイムを設けない）
	FullFlex bool `json:"full_flex"`
	// AgreementExpiresOn は労使協定の有効期間の終わり（清算期間が 1 か月を超えるときに必要。同4号）
	AgreementExpiresOn string `json:"agreement_expires_on"`
}

// hasCore はコアタイムを定めているか。
func (f FlexParams) hasCore() bool { return !f.FullFlex && f.CoreStart != "" && f.CoreEnd != "" }

// Summary はフレックスタイム制の設定の要約（画面の一覧）。
func (f FlexParams) Summary() string {
	parts := []string{fmt.Sprintf("清算期間 %d か月", f.SettlementMonths)}
	if f.StartPeriod != "" {
		parts = append(parts, "開始 "+f.StartPeriod)
	}
	parts = append(parts, "標準の1日 "+legal.FormatMinutes(f.StandardDayMinutes))
	if f.hasCore() {
		parts = append(parts, "コアタイム "+f.CoreStart+"〜"+f.CoreEnd)
	} else {
		parts = append(parts, "完全フレックス（コアタイムなし）")
	}
	if f.FlexStart != "" && f.FlexEnd != "" {
		parts = append(parts, "フレキシブルタイム "+f.FlexStart+"〜"+f.FlexEnd)
	}
	return strings.Join(parts, "・")
}

// validateFlex はフレックスタイム制の設定を確かめる（制度上できない組み合わせは断る）。
func validateFlex(f *FlexParams, errs map[string]string) {
	key := func(k, msg string) {
		if _, ok := errs[k]; !ok {
			errs[k] = msg
		}
	}
	if f.SettlementMonths == 0 {
		f.SettlementMonths = 1
	}
	if f.SettlementMonths < 1 || f.SettlementMonths > 3 {
		key("system.settlement_months", "清算期間は 1〜3 か月で選んでください（労働基準法 第32条の3第1項で「3箇月以内」と定められています）。")
	}
	if !validPeriodLabel(f.StartPeriod) {
		key("system.start_period", "清算期間の開始（最初の清算期間の月）を「2026-10」の形で選んでください（労働基準法施行規則 第12条の2・第12条の3）。")
	}
	if f.StandardDayMinutes <= 0 || f.StandardDayMinutes > 1440 {
		key("system.standard_day_minutes", "標準となる1日の労働時間を入力してください（労働基準法施行規則 第12条の3第1項第1号で、労使協定に定める事項とされています）。")
	}
	f.CoreStart, f.CoreEnd = normalizeClock(f.CoreStart), normalizeClock(f.CoreEnd)
	f.FlexStart, f.FlexEnd = normalizeClock(f.FlexStart), normalizeClock(f.FlexEnd)
	if f.FullFlex {
		if f.CoreStart != "" || f.CoreEnd != "" {
			key("system.core_start", "「完全フレックス」を選んだときは、コアタイムを空にしてください（コアタイムを設けないのが完全フレックスです）。")
		}
		f.CoreStart, f.CoreEnd = "", ""
	}
	cs, okCS := legal.ParseClock(f.CoreStart)
	ce, okCE := legal.ParseClock(f.CoreEnd)
	if (f.CoreStart != "") != (f.CoreEnd != "") || (f.CoreStart != "" && (!okCS || !okCE || ce <= cs)) {
		key("system.core_start", "コアタイムは、始まりと終わりの時刻を「10:00」の形で、終わりが後になるように入力してください（設けないときは両方を空にしてください）。")
	}
	fs, okFS := legal.ParseClock(f.FlexStart)
	fe, okFE := legal.ParseClock(f.FlexEnd)
	if (f.FlexStart != "") != (f.FlexEnd != "") || (f.FlexStart != "" && (!okFS || !okFE || fe <= fs)) {
		key("system.flex_start", "フレキシブルタイムは、始まりと終わりの時刻を「07:00」の形で、終わりが後になるように入力してください（限らないときは両方を空にしてください）。")
	}
	if okCS && okCE && okFS && okFE && f.CoreStart != "" && f.FlexStart != "" {
		if cs < fs || ce > fe {
			key("system.core_start", "コアタイムは、フレキシブルタイムの中に収めてください（フレキシブルタイムの外に、働かなければならない時間帯は置けません）。")
		} else if cs == fs && ce == fe {
			key("system.core_start", "フレキシブルタイムがコアタイムと同じで、労働者が始業・終業の時刻を決められません。この設定はフレックスタイム制とは認められないおそれがあります"+
				"（厚生労働省「フレックスタイム制のわかりやすい解説」）。コアタイムを短くするか、フレキシブルタイムを広げてください。")
		}
	}
	if f.SettlementMonths > 1 {
		if _, ok := parseDate(f.AgreementExpiresOn); !ok {
			key("system.agreement_expires_on", "清算期間が1か月を超えるときは、労使協定の有効期間の終わりの日を入れてください"+
				"（労働基準法施行規則 第12条の3第1項第4号）。また、労使協定を所轄の労働基準監督署長へ届け出る必要があります。")
		}
	} else {
		f.AgreementExpiresOn = ""
	}
}

// flexNotices は、フレックスタイム制の設定について画面に出す知らせ（断りはしないが、会社の手続として必要なこと）。
func flexNotices(f FlexParams, special44h bool) []string {
	var out []string
	if f.SettlementMonths > 1 {
		out = append(out, "清算期間が1か月を超えるため、労使協定を所轄の労働基準監督署長へ届け出る必要があります（届出はこのシステムでは行えません）。"+
			"また、1か月ごとに区分した各期間を平均して1週間あたり50時間を超えた分は、その区分の時間外労働になります（労働基準法 第32条の3第2項）。")
	}
	if special44h {
		out = append(out, "この会社は「週44時間の特例」の設定になっていますが、フレックスタイム制では"+FlexNo44hText+"です。週40時間の総枠で数えます。")
	}
	if !f.hasCore() {
		out = append(out, "コアタイムを設けていません（完全フレックス）。コアタイムは労使協定で定める場合にだけ必要です（労働基準法施行規則 第12条の3第1項第2号）。遅刻・早退は数えません。")
	}
	return out
}

// ---------------------------------------------------------------------------
// 1 日の計算
// ---------------------------------------------------------------------------

type flexSystem struct{}

func (flexSystem) Code() string  { return WorkSystemFlex }
func (flexSystem) Label() string { return "フレックスタイム制" }

// Day はフレックスタイム制の 1 日を数える。
//
// 1 日・1 週の法定労働時間では時間外を決めない（清算期間の精算で決める。労基法32条の3第1項）。
// 深夜と法定休日の労働は、これまでどおりその日に数える。
// 遅刻・早退は、コアタイムを定めているときだけ、その時間帯で数える（完全フレックスでは数えない）。
func (flexSystem) Day(in DayInput, p Params, _ int) DayResult {
	r := computeBase(in, p)
	if r.Incomplete {
		return r
	}
	if in.DayType == DayLegalHoliday {
		// 法定休日の労働は清算期間の総労働時間に入れず、休日労働として別に数える
		r.Holiday = r.Work
	} else {
		// 清算期間で精算するため、日と週の時間外は数えない（Contribution も 0。週の積み上げに混ぜない）
		r.WithinExtra = 0
	}
	if in.DayType == DayWorkday && in.Sched != nil && in.Sched.CoreStart != nil && in.Sched.CoreEnd != nil {
		markLateEarly(&r, in, *in.Sched.CoreStart, *in.Sched.CoreEnd)
	}
	breakNotes(&r, p)
	return r
}

func (flexSystem) Settle(SettlementInput) SettlementResult { return SettlementResult{} }

// ---------------------------------------------------------------------------
// 総枠（法定労働時間の総枠）
// ---------------------------------------------------------------------------

// weeklyFrameMinutes は「1 週間あたり weeklyMinutes 時間」を days 日の期間に直した分（切り捨て）。
//
// 労基法32条の3第1項の「その期間を平均し 1 週間当たりの労働時間が法定労働時間を超えない範囲」の総枠。
// 端数は切り捨てる（総枠を小さく見積もるため、時間外を少なく数えることはない）。
func weeklyFrameMinutes(weeklyMinutes, days int) int {
	if days <= 0 {
		return 0
	}
	return weeklyMinutes * days / 7
}

// flexMonthFrame は、清算期間を 1 か月ごとに区分した期間（days 日）の、週平均 50 時間の枠（労基法32条の3第2項）。
func flexMonthFrame(days int) int { return weeklyFrameMinutes(50*60, days) }
