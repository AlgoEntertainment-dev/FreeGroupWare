package integrations

import "gyomu/app/internal/branding"

// ---------------------------------------------------------------------------
// 名前つきのひな型（プリセット）
// ---------------------------------------------------------------------------
//
// **公開されている仕様を直接確かめたものだけ**を、製品名を付けたひな型にする。
// 確かめられないソフト（マネーフォワード クラウド給与・弥生給与 Next・給与奉行クラウドなど）は、
// 推測のひな型を「正式対応」として入れず、汎用のひな型とサンプル CSV の見出しの読み込みで
// 会社ごとに作る（利用者の依頼 §12 の最後の 1 文）。

// PresetFreeeHR は freee 人事労務の「勤怠サマリー」の取り込み（インポート元「freee形式」）。
const PresetFreeeHR = "freee_hr"

// PresetSource は、ひな型の根拠（画面とヘルプに出す）。
type PresetSource struct {
	// Product は相手のソフトの名前
	Product string `json:"product"`
	// Screen は相手のソフトのどの画面の形か
	Screen string `json:"screen"`
	// URL は確かめた公開ページ
	URL string `json:"url"`
	// ConfirmedOn は確かめた日
	ConfirmedOn string `json:"confirmed_on"`
	// Caution は、使う前に確かめてほしいこと
	Caution string `json:"caution"`
}

// PresetDef はひな型 1 つの定義。
type PresetDef struct {
	Code   string       `json:"code"`
	Name   string       `json:"name"`
	Kind   string       `json:"kind"` // payroll / accounting
	Source PresetSource `json:"source"`
	// Format はひな型の既定の書き方
	Format PresetFormat `json:"format"`
	// Columns は列の並び（見出しと、割り当てる項目）
	Columns []PresetColumn `json:"columns"`
}

// PresetFormat はひな型の既定の書き方。
type PresetFormat struct {
	Encoding      string `json:"encoding"`
	Delimiter     string `json:"delimiter"`
	Newline       string `json:"newline"`
	HeaderRow     bool   `json:"header_row"`
	TimeFormat    string `json:"time_format"`
	DecimalPlaces int    `json:"decimal_places"`
	DateFormat    string `json:"date_format"`
	MonthFormat   string `json:"month_format"`
	ZeroForBlank  bool   `json:"zero_for_blank"`
	DayDecimals   int    `json:"day_decimals"`
	// 会計のひな型だけで使う
	Layout        string `json:"layout,omitempty"`
	HeaderMarker  string `json:"header_marker,omitempty"`
	RowMarker     string `json:"row_marker,omitempty"`
	NegativeStyle string `json:"negative_style,omitempty"`
}

// PresetColumn はひな型の列 1 つ。
type PresetColumn struct {
	Header     string `json:"header"`
	Item       string `json:"item"`
	Unit       string `json:"unit,omitempty"`
	FixedValue string `json:"fixed_value,omitempty"`
	Required   bool   `json:"required"`
	Note       string `json:"note,omitempty"`
}

// freeeHRPreset は freee 人事労務の勤怠サマリーの「freee形式」。
//
// 出典: https://support.freee.co.jp/hc/ja/articles/204922194 （2026-09-16 に画面で確かめた。更新 2026-08-05）
//
//   - 画面: 勤怠 → 勤怠情報 → 一括更新 → 勤怠サマリー。インポート元「freee形式」
//   - 時間はすべて**分**。実績が無いときは空欄ではなく **0**
//   - 日付は YYYY/MM/DD（YYYY-MM-DD も可）
//   - 文字コードは公開ページに書かれていない（**未確認**）ため、UTF-8 と Shift_JIS のどちらも選べるようにする
//   - 見出しの文字（全角かっこなど）は freee のサンプルの 1 行目に合わせる必要がある。
//     サンプルの 1 行目の文字そのものは公開ページで確かめられなかったため、
//     違っていたら「サンプル CSV の見出しの読み込み」で直せるようにしている
var freeeHRPreset = PresetDef{
	Code: PresetFreeeHR,
	Name: "freee人事労務 勤怠サマリー（freee形式）",
	Kind: "payroll",
	Source: PresetSource{
		Product: "freee人事労務", Screen: "勤怠 → 勤怠情報 → 一括更新 → 勤怠サマリー（インポート元「freee形式」）",
		URL: "https://support.freee.co.jp/hc/ja/articles/204922194", ConfirmedOn: "2026-09-16",
		Caution: "見出しの文字は、freee の画面から取ったサンプル CSV の 1 行目に合わせてください。" +
			"違っていたら「サンプル CSV の見出しを読み込む」で直せます。文字コードは公開ページに書かれていないため、" +
			"取り込みが失敗したらもう一方（UTF-8 / Shift_JIS）で出し直してください。",
	},
	Format: PresetFormat{
		Encoding: EncodingUTF8BOM, Delimiter: DelimiterComma, Newline: NewlineCRLF, HeaderRow: true,
		TimeFormat: TimeMinutes, DecimalPlaces: 2, DateFormat: DateSlash, MonthFormat: MonthSlash,
		ZeroForBlank: true, DayDecimals: 1,
	},
	Columns: []PresetColumn{
		{Header: "従業員番号", Item: "employee_no", Required: true,
			Note: "freee 側の従業員番号と一致させてください（255 文字まで）"},
		{Header: "氏名", Item: "employee_name",
			Note: "参考の列（freee には取り込まれません）"},
		{Header: "所定労働時間（分）", Item: "within_scheduled_minutes", Unit: TimeMinutes, Required: true,
			Note: "freee では「所定内・深夜該当分・有休取得分を含む」時間です。有休の分を含めるかは会社で確かめてください"},
		{Header: "法定内残業時間（分）", Item: "within_legal_over_minutes", Unit: TimeMinutes, Required: true},
		{Header: "時間外労働時間（分）", Item: "over_minutes", Unit: TimeMinutes, Required: true},
		{Header: "所定休日労働時間（分）", Item: "holiday_minutes", Unit: TimeMinutes,
			Note: "freee の勤務賃金設定で「所定休日労働に計上する」にしているときだけ使われます"},
		{Header: "深夜労働時間（分）", Item: "night_minutes", Unit: TimeMinutes, Required: true,
			Note: "時間外・休日から除かず、重ねて入れます"},
		{Header: "法定休日労働時間（分）", Item: "legal_holiday_minutes", Unit: TimeMinutes, Required: true},
		{Header: "総労働時間（分）", Item: "work_minutes", Unit: TimeMinutes, Required: true,
			Note: "freee では「所定・法定内残業・時間外・法定休日の合計（有休分を含む）」です"},
		{Header: "総労働日数", Item: "work_days", Required: true,
			Note: "freee では「所定出勤・所定休日出勤・法定休日出勤の合計（有休日を含む）」です"},
		{Header: "所定労働出勤日数", Item: "scheduled_work_days", Required: true,
			Note: "freee では有休の日を含みます"},
		{Header: "所定休日出勤日数", Item: "holiday_work_days"},
		{Header: "法定休日出勤日数", Item: "legal_holiday_work_days"},
		{Header: "遅刻時間（分）", Item: "late_minutes", Unit: TimeMinutes, Required: true},
		{Header: "早退時間（分）", Item: "early_minutes", Unit: TimeMinutes, Required: true},
		{Header: "欠勤日数", Item: "absent_days", Required: true},
		{Header: "遅刻日数", Item: "late_days", Required: true},
		{Header: "早退日数", Item: "early_days", Required: true},
		{Header: "有休取得日数", Item: "paid_leave_days", Required: true},
		{Header: "集計開始日", Item: "period_from", Required: true},
		{Header: "集計終了日", Item: "period_to", Required: true},
		{Header: "みなし外の法定内残業時間（分）", Item: ItemBlank,
			Note: "裁量労働制のときだけ使う列です。" + branding.Defaults().DisplayName + "は裁量労働制の集計に対応していないため、空で出します"},
		{Header: "みなし外の時間外労働時間（分）", Item: ItemBlank,
			Note: "裁量労働制のときだけ使う列です"},
		{Header: "不足時間（分）", Item: "short_minutes", Unit: TimeMinutes,
			Note: "フレックスタイム制のときだけ使う列です"},
		{Header: "所定内時間外労働時間（分）", Item: ItemBlank,
			Note: "固定時間・シフト・変形労働時間制で月給・日給のときに使う列です。" +
				"意味が会社によって変わるため、必要なら対応付けで項目を選んでください"},
	},
}

// genericPayrollPreset は、名前を付けない汎用のひな型（どのソフトの正式対応でもない）。
// 会社独自のひな型の出発点として使い、足りない列はサンプル CSV の見出しの読み込みで足す。
var genericPayrollPreset = PresetDef{
	Code: "",
	Name: "汎用（" + branding.Defaults().DisplayName + "の標準）",
	Kind: "payroll",
	Source: PresetSource{
		Product: "（汎用）",
		Caution: "どの給与ソフトの正式な形でもありません。相手のソフトのサンプル CSV に合わせて、" +
			"見出しと並びを直してから使ってください。",
	},
	Format: PresetFormat{
		Encoding: EncodingUTF8BOM, Delimiter: DelimiterComma, Newline: NewlineCRLF, HeaderRow: true,
		TimeFormat: TimeHHMM, DecimalPlaces: 2, DateFormat: DateSlash, MonthFormat: MonthSlash,
		ZeroForBlank: false, DayDecimals: 1,
	},
	Columns: []PresetColumn{
		{Header: "社員コード", Item: "employee_no", Required: true},
		{Header: "氏名", Item: "employee_name"},
		{Header: "対象年月", Item: "month", Required: true},
		{Header: "出勤日数", Item: "work_days"},
		{Header: "所定労働日数", Item: "scheduled_days"},
		{Header: "実労働時間", Item: "work_minutes"},
		{Header: "所定内労働", Item: "within_scheduled_minutes"},
		{Header: "法定内残業", Item: "within_legal_over_minutes"},
		{Header: "法定外残業", Item: "over_minutes"},
		{Header: "深夜", Item: "night_minutes"},
		{Header: "法定休日", Item: "legal_holiday_minutes"},
		{Header: "所定休日", Item: "holiday_minutes"},
		{Header: "遅刻", Item: "late_minutes"},
		{Header: "早退", Item: "early_minutes"},
		{Header: "欠勤", Item: "absent_days"},
		{Header: "有給", Item: "paid_leave_days"},
		{Header: "特別休暇", Item: "special_leave_days"},
		{Header: "控除対象時間", Item: "deduction_minutes"},
	},
}

// payrollPresets は使えるひな型（汎用 + 公開仕様を確かめたもの）。
var payrollPresets = []PresetDef{genericPayrollPreset, freeeHRPreset}

// PayrollPresets はひな型の一覧を返す。
func PayrollPresets() []PresetDef { return append([]PresetDef(nil), payrollPresets...) }

// PayrollPreset はコードからひな型を返す。
func PayrollPreset(code string) (PresetDef, bool) {
	for _, p := range payrollPresets {
		if p.Code == code {
			return p, true
		}
	}
	return PresetDef{}, false
}

// UnsupportedProducts は、公開仕様を確かめられなかったため、名前つきのひな型を作らないソフト。
// 画面とヘルプで「汎用のひな型とサンプル CSV の見出しの読み込みで作ってください」と案内する。
var UnsupportedProducts = []struct {
	Product string `json:"product"`
	Reason  string `json:"reason"`
	How     string `json:"how"`
}{
	{Product: "マネーフォワード クラウド給与",
		Reason: "列の並びが会社ごとに変わり（A 列 Version・B 列 従業員識別子 / C 列 従業員番号のあとは、会社が決めた勤怠項目）、" +
			"固定の形が公開されていません。",
		How: "クラウド給与の「給与計算 → 支給/控除/勤怠CSVインポート → サンプルCSV」で取った CSV を、" +
			"「サンプル CSV の見出しを読み込む」で取り込んでください。時間の単位は、クラウド給与の「勤怠項目設定」に合わせてください。"},
	{Product: "弥生給与 Next",
		Reason: "勤怠データの列の並び・文字コードの公開の仕様を確かめられませんでした。",
		How:    "弥生給与から取ったサンプル CSV の見出しを読み込んで作ってください。時間の単位を「分」にすると取り込めません（時間で出してください）。"},
	{Product: "給与奉行クラウド",
		Reason: "「汎用データ受入」の固定の列（OBC受入形式）の仕様が公開されていません。",
		How:    "奉行の「随時処理 → 汎用データ受入」で作る「独自の受入データ形式」に合わせて、見出しを読み込んで作ってください。"},
}
