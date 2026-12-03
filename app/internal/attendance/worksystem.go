package attendance

import "fmt"

// 労働時間制（attendance_setting.irregular_system）。
//
// この製品が時間外・休日労働・深夜などを計算できるのは「通常の労働時間制」（1日8時間・週40時間。
// 週44時間の特例を含む）だけ。ほかの制度は設定で選べない（API でも拒否する）。
// 以前に保存された未対応の制度は黙って変えず、時間の区分を計算せずに「計算していません」と示す
// （勤務表・一覧・月の締め・出力）。打刻と労働時間の記録はそのまま使える。
const SystemNormal = "none" // DB の値は互換のため "none"（変形労働時間制などを使っていない）

// NotComputedText は、未対応の労働時間制のため計算していない値の代わりに出す文言（画面・出力で共通）。
const NotComputedText = "未対応の制度のため計算していません"

// unsupportedAdvice は、未対応の制度の会社への案内。
const unsupportedAdvice = "この制度の会社は、時間外の計算を社労士など専門家の確認のうえ別に行ってください。"

// WorkSystem は労働時間制の選択肢。
type WorkSystem struct {
	Code      string `json:"code"`
	Label     string `json:"label"`
	Supported bool   `json:"supported"`
	Note      string `json:"note"`
}

// workSystems は画面に出す労働時間制の一覧。対応しているのは最初の 1 つだけ。
// DB に保存できるのは none / 1month / 1year / flex（以前の版で選べたもの）。ほかは説明のために並べる。
var workSystems = []WorkSystem{
	{Code: SystemNormal, Label: "通常の労働時間制（1日8時間・週40時間）", Supported: true,
		Note: "時間外・休日労働・深夜・法定内残業・遅刻・早退を計算します。週44時間の特例（対象の事業場だけ）にも対応しています。"},
	{Code: "1month", Label: "1か月単位の変形労働時間制"},
	{Code: "1year", Label: "1年単位の変形労働時間制"},
	{Code: "1week", Label: "1週間単位の非定型的変形労働時間制"},
	{Code: "flex", Label: "フレックスタイム制"},
	{Code: "discretionary", Label: "裁量労働制（専門業務型・企画業務型）"},
	{Code: "deemed", Label: "事業場外みなし労働時間制"},
}

// WorkSystems は労働時間制の選択肢を返す（画面の表示用）。
func WorkSystems() []WorkSystem { return append([]WorkSystem(nil), workSystems...) }

func lookupWorkSystem(code string) (WorkSystem, bool) {
	for _, w := range workSystems {
		if w.Code == code {
			return w, true
		}
	}
	return WorkSystem{}, false
}

// WorkSystemLabel は労働時間制の表示名を返す（知らない値はそのまま返す）。
func WorkSystemLabel(code string) string {
	if w, ok := lookupWorkSystem(code); ok {
		return w.Label
	}
	return code
}

// IsSupportedSystem は、この製品が時間外などを計算できる労働時間制かを返す。
func IsSupportedSystem(code string) bool { return code == SystemNormal }

// unsupportedSystemMessage は、未対応の制度を選ぼうとしたときの説明。
func unsupportedSystemMessage(label string) string {
	return fmt.Sprintf("「%s」には対応していません。選べるのは「通常の労働時間制」だけです。%s", label, unsupportedAdvice)
}

// CalcStatus は、時間の区分（時間外・休日労働・深夜・法定内残業・遅刻・早退）を計算しているかどうか。
//
// Supported が false のとき、勤務表・一覧・締めの画面の該当の値は 0 で返し、画面と出力では
// NotComputedText を示す（0 を「時間外なし」と読まれないよう、必ずこの印を見て表示を変える）。
type CalcStatus struct {
	Supported   bool   `json:"supported"`
	System      string `json:"system"`
	SystemLabel string `json:"system_label"`
	Message     string `json:"message"`
}

func calcStatus(st Settings) CalcStatus {
	c := CalcStatus{Supported: IsSupportedSystem(st.IrregularSystem), System: st.IrregularSystem,
		SystemLabel: WorkSystemLabel(st.IrregularSystem)}
	if !c.Supported {
		c.Message = fmt.Sprintf("労働時間制が「%s」になっています。この制度には対応していないため、"+
			"時間外・休日労働・深夜・法定内残業・遅刻・早退は計算していません（出勤・退勤・休憩・労働時間は記録しています）。%s",
			c.SystemLabel, unsupportedAdvice)
	}
	return c
}

// calcSupported は、会社の設定の労働時間制で時間の区分を計算できるかを返す。
func (e *env) calcSupported() bool { return IsSupportedSystem(e.settings.IrregularSystem) }

// ---------------------------------------------------------------------------
// 勤務の型の労働時間制（work_pattern_version.work_system）
// ---------------------------------------------------------------------------

// WorkSystemNormal は勤務の型の「通常の労働時間制」。会社の設定（irregular_system）の "none" と同じもの。
const WorkSystemNormal = "normal"

// 次の版で足す労働時間制（勤務の型で選べるようにするときの値。いまは選べない）。
const (
	WorkSystemFlex          = "flex"           // フレックスタイム制（清算期間は work_system_period）
	WorkSystemVariableMonth = "variable_month" // 1 か月単位の変形労働時間制（各日の所定は work_shift.planned_minutes）
	WorkSystemVariableYear  = "variable_year"  // 1 年単位の変形労働時間制（対象期間は work_system_period）
)

// SystemCalculator は労働時間制ごとの計算。いまは通常の労働時間制だけを登録している。
//
// フレックスタイム制（清算期間の総枠）・1 か月単位／1 年単位の変形労働時間制（前もって決めた各日・各週の所定と対象期間）は、
// この形で足す: 日の計算（Day）と、期間の終わりの精算（Settle）を分け、期間と前もって決めた所定は
// work_system_period・work_shift から渡す。
type SystemCalculator interface {
	Code() string
	Label() string
	// Day は 1 日の労働時間を区分する。weekSoFar は同じ週のこの日より前の日の法定内の労働（分）
	Day(in DayInput, p Params, weekSoFar int) DayResult
	// Settle は、清算期間・対象期間の終わりに、期間の総枠を超えた分などを数える（通常の労働時間制は何もしない）
	Settle(in SettlementInput) SettlementResult
}

// SettlementInput は期間の精算に渡すもの（通常の労働時間制では使わない）。
type SettlementInput struct {
	From, To string
	Days     []DayResult
	// PlannedMinutes は期間の所定の総労働時間（work_system_period.planned_minutes）
	PlannedMinutes int
}

// SettlementResult は期間の精算の結果（分）。
type SettlementResult struct {
	OverMinutes  int // 期間の総枠を超えた分（時間外）
	ShortMinutes int // 総労働時間に足りない分（フレックスタイム制）
	Notes        []string
}

type normalSystem struct{}

func (normalSystem) Code() string  { return WorkSystemNormal }
func (normalSystem) Label() string { return workSystems[0].Label }
func (normalSystem) Day(in DayInput, p Params, weekSoFar int) DayResult {
	return ComputeDay(in, p, weekSoFar)
}
func (normalSystem) Settle(SettlementInput) SettlementResult { return SettlementResult{} }

var systemCalculators = map[string]SystemCalculator{
	WorkSystemNormal:        normalSystem{},
	WorkSystemFlex:          flexSystem{},
	WorkSystemVariableMonth: variableSystem{code: WorkSystemVariableMonth, label: "1か月単位の変形労働時間制"},
	WorkSystemVariableYear:  variableSystem{code: WorkSystemVariableYear, label: "1年単位の変形労働時間制"},
}

// patternSystems は勤務の型で選べる労働時間制（画面の並び順）。
var patternSystems = []WorkSystem{
	{Code: WorkSystemNormal, Label: workSystems[0].Label, Supported: true, Note: workSystems[0].Note},
	{Code: WorkSystemFlex, Label: "フレックスタイム制",
		Note: "清算期間（1〜3か月）を平均して、1週間あたり40時間を超えた分を時間外として数えます（労働基準法 第32条の3）。" +
			"1日8時間・週40時間では時間外を数えません。深夜・法定休日の労働は別に数えます。" + FlexNo44hText + "・" + FlexNoCarryText + "。"},
	{Code: WorkSystemVariableMonth, Label: "1か月単位の変形労働時間制",
		Note: "対象期間（1か月）の勤務日・勤務時間を、期間が始まる前に確定してから使います（労働基準法 第32条の2）。" +
			"時間外は 日→週→対象期間 の三段階で数えます（行政解釈による。一次資料の本文は未確認）。"},
	{Code: WorkSystemVariableYear, Label: "1年単位の変形労働時間制",
		Note: "対象期間（1か月を超え1年以内）の勤務日・勤務時間を、期間が始まる前に確定してから使います（労働基準法 第32条の4）。" +
			"1日10時間・1週52時間・連続労働日数などの限度を確かめます（同施行規則 第12条の4）。"},
}

// PatternSystemLabel は勤務の型の労働時間制の表示名。
func PatternSystemLabel(code string) string {
	for _, w := range patternSystems {
		if w.Code == code {
			return w.Label
		}
	}
	if code == "" {
		return patternSystems[0].Label
	}
	return code
}

// SystemFor は勤務の型の労働時間制の計算を返す（空は通常の労働時間制。登録していなければ false）。
func SystemFor(code string) (SystemCalculator, bool) {
	if code == "" {
		code = WorkSystemNormal
	}
	c, ok := systemCalculators[code]
	return c, ok
}

// PatternWorkSystems は勤務の型の労働時間制の選択肢（選べるのは計算を登録したものだけ）。
func PatternWorkSystems() []WorkSystem {
	out := make([]WorkSystem, 0, len(patternSystems))
	for _, w := range patternSystems {
		_, w.Supported = systemCalculators[w.Code]
		if !w.Supported {
			w.Note = "まだ選べません（対応を準備しています）。"
		}
		out = append(out, w)
	}
	return out
}

// SystemNeedsPeriod は、その労働時間制が清算期間・対象期間を要るか。
func SystemNeedsPeriod(code string) bool {
	return code == WorkSystemFlex || code == WorkSystemVariableMonth || code == WorkSystemVariableYear
}

// SystemNeedsFix は、その労働時間制が「対象期間の確定」を要るか（変形労働時間制）。
func SystemNeedsFix(code string) bool {
	return code == WorkSystemVariableMonth || code == WorkSystemVariableYear
}
