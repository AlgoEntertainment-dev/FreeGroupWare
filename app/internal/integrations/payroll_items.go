package integrations

import (
	"strconv"

	"gyomu/app/internal/attendance"
)

// ---------------------------------------------------------------------------
// 給与ソフトへ渡せる項目（利用者の依頼 §12 の出力候補）
// ---------------------------------------------------------------------------

// 項目の種類。列の単位（時間・日数）の選び方が変わる。
const (
	KindText    = "text"    // 文字（社員コード・氏名・部署）
	KindMinutes = "minutes" // 時間（分で持ち、列の単位で書き方を変える）
	KindDays    = "days"    // 日数（1000 = 1 日）
	KindCount   = "count"   // 回数・日数（整数）
	KindDate    = "date"    // 日付
	KindMonth   = "month"   // 対象年月
	KindFixed   = "fixed"   // 決まった値（fixed_value）
)

// 特別な項目のコード。
const (
	ItemBlank = ""      // いつも空で出す列
	ItemFixed = "fixed" // 決まった値を出す列
)

// PayrollItem は、給与ソフトへ渡せる項目 1 つ。
type PayrollItem struct {
	Code  string `json:"code"`
	Label string `json:"label"`
	Kind  string `json:"kind"`
	// Note は、意味の取り違えを防ぐための説明（画面の対応付けに出す）
	Note string `json:"note"`
	// value は PayrollMonth から値を取り出す（Kind ごとに、分・1000 分の 1 日・整数・文字）
	value func(m *attendance.PayrollMonth) any
}

// payrollItems は項目の一覧（画面に出す順）。
var payrollItems = []PayrollItem{
	{Code: "employee_no", Label: "社員コード", Kind: KindText,
		Note:  "社員の登録の「社員番号」。給与ソフト側の従業員番号と一致させてください",
		value: func(m *attendance.PayrollMonth) any { return m.Employee.EmployeeNo }},
	{Code: "employee_name", Label: "氏名", Kind: KindText,
		value: func(m *attendance.PayrollMonth) any { return m.Employee.Name }},
	{Code: "department", Label: "部署", Kind: KindText,
		value: func(m *attendance.PayrollMonth) any { return m.Employee.Department }},
	{Code: "employment_type", Label: "雇用区分", Kind: KindText,
		value: func(m *attendance.PayrollMonth) any { return m.Employee.EmploymentTypeLabel }},
	{Code: "month", Label: "対象年月", Kind: KindMonth,
		value: func(m *attendance.PayrollMonth) any { return m.Period.Label }},
	{Code: "period_from", Label: "集計開始日", Kind: KindDate,
		value: func(m *attendance.PayrollMonth) any { return m.Period.From }},
	{Code: "period_to", Label: "集計終了日", Kind: KindDate,
		value: func(m *attendance.PayrollMonth) any { return m.Period.To }},

	{Code: "scheduled_days", Label: "所定労働日数", Kind: KindCount,
		Note:  "その月の所定の出勤日の数（在籍している日だけ）",
		value: func(m *attendance.PayrollMonth) any { return m.ScheduledDays }},
	{Code: "work_days", Label: "出勤日数", Kind: KindCount,
		Note:  "働いた日の数（所定の出勤日 + 休日出勤）",
		value: func(m *attendance.PayrollMonth) any { return m.WorkDays }},
	{Code: "scheduled_work_days", Label: "所定労働日の出勤日数", Kind: KindCount,
		value: func(m *attendance.PayrollMonth) any { return m.ScheduledWorkDays }},
	{Code: "holiday_work_days", Label: "所定休日の出勤日数", Kind: KindCount,
		value: func(m *attendance.PayrollMonth) any { return m.HolidayWorkDays }},
	{Code: "legal_holiday_work_days", Label: "法定休日の出勤日数", Kind: KindCount,
		value: func(m *attendance.PayrollMonth) any { return m.LegalHolidayWorkDays }},

	{Code: "work_minutes", Label: "実労働時間", Kind: KindMinutes,
		Note:  "働いた時間の合計（所定内 + 残業 + 休日労働）",
		value: func(m *attendance.PayrollMonth) any { return m.WorkMinutes }},
	{Code: "scheduled_minutes", Label: "所定労働時間", Kind: KindMinutes,
		Note:  "勤務の型で決めた、その月の所定労働時間の合計",
		value: func(m *attendance.PayrollMonth) any { return m.ScheduledMinutes }},
	{Code: "within_scheduled_minutes", Label: "所定内労働", Kind: KindMinutes,
		Note:  "実労働時間から、法定内残業・法定外残業・法定休日労働を引いた分",
		value: func(m *attendance.PayrollMonth) any { return m.WithinScheduledMinutes }},
	{Code: "within_legal_over_minutes", Label: "法定内残業", Kind: KindMinutes,
		Note:  "所定は超えたが、法定労働時間の中に収まっている分（割増の要らない残業）",
		value: func(m *attendance.PayrollMonth) any { return m.WithinLegalOverMinutes }},
	{Code: "over_minutes", Label: "法定外残業", Kind: KindMinutes,
		Note:  "法定労働時間を超えた分（割増の要る時間外）",
		value: func(m *attendance.PayrollMonth) any { return m.OverMinutes }},
	{Code: "over60_minutes", Label: "月 60 時間超の残業", Kind: KindMinutes,
		value: func(m *attendance.PayrollMonth) any { return m.Over60Minutes }},
	{Code: "night_minutes", Label: "深夜", Kind: KindMinutes,
		Note:  "22 時〜5 時の労働（時間外・休日と重ねて数えます）",
		value: func(m *attendance.PayrollMonth) any { return m.NightMinutes }},
	{Code: "legal_holiday_minutes", Label: "法定休日労働", Kind: KindMinutes,
		value: func(m *attendance.PayrollMonth) any { return m.LegalHolidayMinutes }},
	{Code: "holiday_minutes", Label: "所定休日労働", Kind: KindMinutes,
		Note:  "法定休日ではない休日に働いた分（時間外にも数えています）",
		value: func(m *attendance.PayrollMonth) any { return m.HolidayMinutes }},
	{Code: "short_minutes", Label: "不足時間", Kind: KindMinutes,
		Note:  "フレックスタイム制で、清算期間の総労働時間に足りない分",
		value: func(m *attendance.PayrollMonth) any { return m.ShortMinutes }},

	{Code: "late_minutes", Label: "遅刻", Kind: KindMinutes,
		value: func(m *attendance.PayrollMonth) any { return m.LateMinutes }},
	{Code: "early_minutes", Label: "早退", Kind: KindMinutes,
		value: func(m *attendance.PayrollMonth) any { return m.EarlyMinutes }},
	{Code: "late_days", Label: "遅刻日数", Kind: KindCount,
		value: func(m *attendance.PayrollMonth) any { return m.LateDays }},
	{Code: "early_days", Label: "早退日数", Kind: KindCount,
		value: func(m *attendance.PayrollMonth) any { return m.EarlyDays }},
	{Code: "absent_days", Label: "欠勤", Kind: KindCount,
		value: func(m *attendance.PayrollMonth) any { return m.AbsentDays }},

	{Code: "paid_leave_days", Label: "有給", Kind: KindDays,
		Note:  "承認済みの年次有給休暇（半日は 0.5）",
		value: func(m *attendance.PayrollMonth) any { return m.PaidLeaveDaysMilli }},
	{Code: "special_leave_days", Label: "特別休暇", Kind: KindDays,
		value: func(m *attendance.PayrollMonth) any { return m.SpecialLeaveDaysMilli }},
	{Code: "unpaid_leave_days", Label: "無給の休暇", Kind: KindDays,
		value: func(m *attendance.PayrollMonth) any { return m.UnpaidLeaveDaysMilli }},
	{Code: "leave_days", Label: "休暇の合計", Kind: KindDays,
		value: func(m *attendance.PayrollMonth) any { return m.LeaveDaysMilli }},

	{Code: "deduction_minutes", Label: "控除対象時間", Kind: KindMinutes,
		Note:  "遅刻 + 早退 + 欠勤の日の所定 + フレックスの不足時間。何を引くかは給与ソフト側で決めてください",
		value: func(m *attendance.PayrollMonth) any { return m.DeductionMinutes }},

	{Code: ItemFixed, Label: "決まった値", Kind: KindFixed,
		Note: "相手のソフトが求める、いつも同じ値（版の番号など）を出す列"},
}

var payrollItemByCode = func() map[string]*PayrollItem {
	m := make(map[string]*PayrollItem, len(payrollItems))
	for i := range payrollItems {
		m[payrollItems[i].Code] = &payrollItems[i]
	}
	return m
}()

// PayrollItems は、画面の対応付けに出す項目の一覧。
func PayrollItems() []PayrollItem {
	out := make([]PayrollItem, len(payrollItems))
	copy(out, payrollItems)
	return out
}

// KnownPayrollItem は、その項目のコードが分かるか（空 = 空欄の列は true）。
func KnownPayrollItem(code string) bool {
	if code == ItemBlank {
		return true
	}
	_, ok := payrollItemByCode[code]
	return ok
}

// PayrollItemLabel は項目の表示名（分からなければコードをそのまま）。
func PayrollItemLabel(code string) string {
	if code == ItemBlank {
		return "（空欄）"
	}
	if it, ok := payrollItemByCode[code]; ok {
		return it.Label
	}
	return code
}

// ---------------------------------------------------------------------------
// 値を列の書き方に直す
// ---------------------------------------------------------------------------

// cellFormat は 1 列分の書き方。
type cellFormat struct {
	// Unit は列ごとの単位（空ならひな型の既定）
	Unit string
	// TimeFormat・DecimalPlaces・DateFormat・MonthFormat・DayDecimals はひな型の既定
	TimeFormat    string
	DecimalPlaces int
	DateFormat    string
	MonthFormat   string
	DayDecimals   int
	// ZeroForBlank が true なら、値が 0 のときも空欄ではなく 0 を出す
	ZeroForBlank bool
}

// renderPayrollCell は、項目 1 つの値を文字にする。
func renderPayrollCell(item, unit, fixed string, m *attendance.PayrollMonth, f cellFormat) string {
	if item == ItemBlank {
		return ""
	}
	if item == ItemFixed {
		return fixed
	}
	def, ok := payrollItemByCode[item]
	if !ok || def.value == nil {
		return ""
	}
	v := def.value(m)
	switch def.Kind {
	case KindText:
		s, _ := v.(string)
		return s
	case KindDate:
		s, _ := v.(string)
		return FormatDate(s, f.DateFormat)
	case KindMonth:
		s, _ := v.(string)
		return FormatMonth(s, f.MonthFormat)
	case KindMinutes:
		n, _ := v.(int)
		if n == 0 && !f.ZeroForBlank {
			return ""
		}
		format := f.TimeFormat
		switch unit {
		case TimeHHMM, TimeDecimal, TimeMinutes, TimeHours:
			format = unit
		case UnitDays:
			// 時間の項目を「日数」で出すことはできない。分のまま出す
			format = TimeMinutes
		}
		return FormatMinutes(n, format, f.DecimalPlaces)
	case KindDays:
		n, _ := v.(int)
		if n == 0 && !f.ZeroForBlank {
			return ""
		}
		return FormatDaysMilli(n, f.DayDecimals)
	case KindCount:
		n, _ := v.(int)
		if n == 0 && !f.ZeroForBlank {
			return ""
		}
		return strconv.Itoa(n)
	}
	return ""
}
