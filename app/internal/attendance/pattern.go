package attendance

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"gyomu/app/internal/legal"
	"gyomu/app/internal/store"
)

// ---------------------------------------------------------------------------
// 社員ごとの勤務の型
// ---------------------------------------------------------------------------
//
//   - 勤務の型（work_pattern）は名前つきのまとまり。中身（労働時間制・始業・終業・休憩・所定労働時間・出勤の曜日・
//     法定休日・日をまたぐ勤務・遅刻早退の判定・丸め・勤務場所）は版（work_pattern_version）で持ち、追記だけ
//   - 割り当て（work_pattern_assignment）で、会社・部署・雇用区分・社員の段ごとに、期間つきで型を当てる。
//     会社の標準 → 部署の標準 → 雇用区分の標準 → 社員個別 の順に、あとの段が前の段を上書きする
//     （ある日の型は、社員 → 雇用区分 → 部署（上の部署へさかのぼる）→ 会社 の順に探して最初に見つかったもの）
//   - 日ごとのシフト（work_shift）は型より優先する（パート・シフト勤務）
//   - 日をまたぐ勤務は、始業の日の勤務として数える（日の区分・週・月はその日で決める）

// 割り当ての段。
const (
	AssignCompany        = "company"
	AssignDepartment     = "department"
	AssignEmploymentType = "employment_type"
	AssignEmployee       = "employee"
	// assignSetting は、割り当てが無い日に使う会社の設定（勤怠の設定）。移行のあとは通常は起きない
	assignSetting = "setting"
)

// 遅刻・早退の判定。
const (
	LateEarlyScheduled = "scheduled" // 所定の始業・終業で判定する
	LateEarlyNone      = "none"      // 判定しない
)

// シフトの種類。
const (
	ShiftWork     = "work"
	ShiftOff      = "off"
	ShiftLegalOff = "legal_off"
)

// PatternCompanyCode は、移行で会社の設定から作った「会社の標準」の型の印（work_pattern.code）。
const PatternCompanyCode = "company"

var assignLevelLabels = map[string]string{
	AssignCompany: "会社の標準", AssignDepartment: "部署の標準", AssignEmploymentType: "雇用区分の標準",
	AssignEmployee: "社員個別", assignSetting: "勤怠の設定（会社の設定）",
}

// AssignLevelLabel は割り当ての段の表示名。
func AssignLevelLabel(level string) string {
	if l, ok := assignLevelLabels[level]; ok {
		return l
	}
	return level
}

// EmploymentTypeOption は雇用区分（employee.employment_type）の選択肢。
type EmploymentTypeOption struct {
	Code  string `json:"code"`
	Label string `json:"label"`
}

var employmentTypes = []EmploymentTypeOption{
	{"fulltime", "正社員"}, {"contract", "契約社員"}, {"parttime", "パート・アルバイト"}, {"temporary", "派遣"}, {"officer", "役員"},
}

// EmploymentTypeLabel は雇用区分の表示名。
func EmploymentTypeLabel(code string) string {
	for _, t := range employmentTypes {
		if t.Code == code {
			return t.Label
		}
	}
	return code
}

var shiftKindLabels = map[string]string{ShiftWork: "出勤", ShiftOff: "休み（所定の休日）", ShiftLegalOff: "休み（法定休日）"}

// BreakSlot は所定の休憩の時間帯（「12:00」の形）。
type BreakSlot struct {
	Start string `json:"start"`
	End   string `json:"end"`
}

// PatternVersion は勤務の型の版（中身）。版は追記だけで、過去の版は変えない。
type PatternVersion struct {
	ID            int64  `json:"id"`
	PatternID     int64  `json:"pattern_id"`
	EffectiveFrom string `json:"effective_from"`
	// WorkSystem は労働時間制（normal。flex / variable_month / variable_year は次の版で足す）
	WorkSystem   string         `json:"work_system"`
	SystemParams map[string]any `json:"system_params"`
	WorkStart    string         `json:"work_start"`
	WorkEnd      string         `json:"work_end"`
	// Overnight は終業が翌日になる（始業と同じか前の時刻）こと。保存はせず、時刻から決める
	Overnight           bool        `json:"overnight"`
	Breaks              []BreakSlot `json:"breaks"`
	BreakMinutes        int         `json:"break_minutes"`
	AutoBreak           bool        `json:"auto_break"`
	ScheduledMinutes    int         `json:"scheduled_minutes"`
	WorkWeekdays        []int       `json:"work_weekdays"`
	LegalHolidayWeekday int         `json:"legal_holiday_weekday"`
	UseCompanyCalendar  bool        `json:"use_company_calendar"`
	LateEarlyRule       string      `json:"late_early_rule"`
	Rounding            Rounding    `json:"rounding"`
	// PunchRequired は打刻が要る型か（既定は要る）。要らない型の日は「未確認」にしない
	PunchRequired bool `json:"punch_required"`
	// RoundingReason は丸めを使う理由（丸めない版では空）
	RoundingReason string `json:"rounding_reason"`
	Location       string `json:"location"`
	Note           string `json:"note"`
	CreatedAt      string `json:"created_at"`
	CreatedBy      string `json:"created_by"`
	// Summary は「9:00〜18:00・休憩60分・月〜金…」の形の要約
	Summary string `json:"summary"`
	// SystemSummary は労働時間制の設定の要約（フレックス・変形。通常の労働時間制は空）
	SystemSummary string `json:"system_summary"`
	// Warnings は、この版について確かめてほしいこと（労働時間を短く数える丸めなど）
	Warnings []string `json:"warnings"`
	// Notices は、労働時間制について知らせること（届出・未対応の扱いなど）
	Notices []string `json:"notices"`

	// flex・vari は SystemParams を型にしたもの（保存はしない）
	flex FlexParams
	vari VariableParams
}

// Flex はフレックスタイム制の設定。
func (v *PatternVersion) Flex() FlexParams { return v.flex }

// Variable は変形労働時間制の設定。
func (v *PatternVersion) Variable() VariableParams { return v.vari }

// systemMonths はこの版の清算期間・対象期間の長さ（勤怠の月の数）と開始の月。
func (v *PatternVersion) systemMonths() (start string, months int) {
	switch v.WorkSystem {
	case WorkSystemFlex:
		return v.flex.StartPeriod, v.flex.SettlementMonths
	case WorkSystemVariableMonth:
		return v.vari.StartPeriod, 1
	case WorkSystemVariableYear:
		return v.vari.StartPeriod, v.vari.Months
	}
	return "", 0
}

// parseSystemParams は system_params を労働時間制ごとの型に直す。
func (v *PatternVersion) parseSystemParams() {
	v.flex, v.vari = FlexParams{}, VariableParams{}
	raw, err := json.Marshal(v.SystemParams)
	if err != nil {
		return
	}
	switch v.WorkSystem {
	case WorkSystemFlex:
		_ = json.Unmarshal(raw, &v.flex)
	case WorkSystemVariableMonth, WorkSystemVariableYear:
		_ = json.Unmarshal(raw, &v.vari)
		if v.WorkSystem == WorkSystemVariableMonth {
			v.vari.Months = 1
		}
	}
}

// WorkPattern は勤務の型（名前つきのまとまり）。
type WorkPattern struct {
	ID        int64            `json:"id"`
	Code      string           `json:"code"`
	Name      string           `json:"name"`
	Note      string           `json:"note"`
	IsActive  bool             `json:"is_active"`
	Version   int              `json:"version"`
	UpdatedAt string           `json:"updated_at"`
	Versions  []PatternVersion `json:"versions"`
	// InUse は、割り当てかシフトで使われていること
	InUse bool `json:"in_use"`
}

// Assignment は型の割り当て 1 件。
type Assignment struct {
	ID             int64  `json:"id"`
	Level          string `json:"level"`
	LevelLabel     string `json:"level_label"`
	DepartmentID   *int64 `json:"department_id"`
	EmploymentType string `json:"employment_type"`
	EmployeeID     *int64 `json:"employee_id"`
	TargetLabel    string `json:"target_label"`
	PatternID      int64  `json:"pattern_id"`
	PatternName    string `json:"pattern_name"`
	EffectiveFrom  string `json:"effective_from"`
	EffectiveTo    string `json:"effective_to"`
	Note           string `json:"note"`
	Version        int    `json:"version"`
}

// Shift は日ごとのシフト（型より優先する）。
type Shift struct {
	ID             int64       `json:"id"`
	EmployeeID     int64       `json:"employee_id"`
	WorkDate       string      `json:"work_date"`
	Kind           string      `json:"kind"`
	KindLabel      string      `json:"kind_label"`
	PatternID      *int64      `json:"pattern_id"`
	WorkStart      string      `json:"work_start"`
	WorkEnd        string      `json:"work_end"`
	Breaks         []BreakSlot `json:"breaks"`
	BreakMinutes   int         `json:"break_minutes"`
	PlannedMinutes *int        `json:"planned_minutes"`
	Location       string      `json:"location"`
	Note           string      `json:"note"`
	Version        int         `json:"version"`
}

// DayPlan は、ある社員のある日の所定（どの型のどの版を、どの段から使ったか・シフト・その日の区分）。
//
// 1 日の計算の元として attendance_day.basis_json に残す。締めた月の日は、この元で当時の設定を再現する。
// 時刻はその日の 0:00 からの分（日をまたぐときは 1440 を超える）。休日は Start・End が -1。
type DayPlan struct {
	Date         string   `json:"date"`
	DayType      string   `json:"day_type"`
	HolidayName  string   `json:"holiday_name,omitempty"`
	WorkSystem   string   `json:"work_system"`
	PatternID    int64    `json:"pattern_id,omitempty"`
	VersionID    int64    `json:"version_id,omitempty"`
	PatternName  string   `json:"pattern_name"`
	VersionFrom  string   `json:"version_from,omitempty"`
	Level        string   `json:"level"`
	Source       string   `json:"source"`
	AssignmentID int64    `json:"assignment_id,omitempty"`
	AssignFrom   string   `json:"assign_from,omitempty"`
	AssignTo     string   `json:"assign_to,omitempty"`
	ShiftID      int64    `json:"shift_id,omitempty"`
	ShiftKind    string   `json:"shift_kind,omitempty"`
	Start        int      `json:"start"`
	End          int      `json:"end"`
	Breaks       [][2]int `json:"breaks,omitempty"`
	FlatBreak    int      `json:"flat_break"`
	AutoBreak    bool     `json:"auto_break"`
	Scheduled    int      `json:"scheduled"`
	LateEarly    string   `json:"late_early"`
	Round        Rounding `json:"round"`
	// NoPunch は打刻の要らない型の日か（この機能の前に保存した元には無いため、無ければ「打刻が要る」）
	NoPunch  bool   `json:"no_punch,omitempty"`
	Location string `json:"location,omitempty"`
	// CoreStart・CoreEnd はコアタイム（フレックスタイム制。0:00 からの分。CoreEnd > CoreStart のときだけ定めている）
	CoreStart int `json:"core_start,omitempty"`
	CoreEnd   int `json:"core_end,omitempty"`
	// SystemPeriodID は、この日を含む清算期間・対象期間（work_system_period）。0 なら期間が無い
	SystemPeriodID int64 `json:"system_period_id,omitempty"`
	// SystemFixed は、変形労働時間制で対象期間の勤務日・勤務時間を確定しているか（確定前は時間外を計算しない）
	SystemFixed bool `json:"system_fixed,omitempty"`
}

// hasSchedule は、所定の始業・終業がある日（出勤日）か。
func (p DayPlan) hasSchedule() bool {
	return p.DayType == DayWorkday && p.Start >= 0 && p.End > p.Start
}

// schedule は計算に使う所定（絶対時刻）を返す。
func (p DayPlan) schedule(loc *time.Location) *DaySchedule {
	s := &DaySchedule{FlatBreak: p.FlatBreak, AutoBreak: p.AutoBreak, Scheduled: p.Scheduled, LateEarly: p.LateEarly,
		Round: p.Round, SystemFixed: p.SystemFixed}
	base, err := time.ParseInLocation("2006-01-02", p.Date, loc)
	if err != nil {
		return s
	}
	at := func(min int) time.Time { return base.Add(time.Duration(min) * time.Minute) }
	if p.hasSchedule() {
		s.Start, s.End = at(p.Start), at(p.End)
	}
	if p.CoreEnd > p.CoreStart {
		cs, ce := at(p.CoreStart), at(p.CoreEnd)
		s.CoreStart, s.CoreEnd = &cs, &ce
	}
	for _, b := range p.Breaks {
		if b[1] > b[0] {
			s.Breaks = append(s.Breaks, Interval{Start: at(b[0]), End: at(b[1])})
		}
	}
	return s
}

// clockLabel は 0:00 からの分を「9:00」「翌7:00」の形にする。
func clockLabel(min int) string {
	prefix := ""
	if min >= 1440 {
		prefix, min = "翌", min-1440
	}
	return fmt.Sprintf("%s%d:%02d", prefix, min/60, min%60)
}

// ScheduleText はその日の所定の要約（「13:00〜17:00」「休み（所定の休日）」）。
func (p DayPlan) ScheduleText() string {
	switch {
	case p.DayType == DayLegalHoliday:
		return "休み（法定休日）"
	case p.DayType == DayHoliday:
		return "休み（所定の休日）"
	case !p.hasSchedule():
		return "出勤日"
	}
	s := clockLabel(p.Start) + "〜" + clockLabel(p.End)
	var br []string
	for _, b := range p.Breaks {
		br = append(br, clockLabel(b[0])+"〜"+clockLabel(b[1]))
	}
	switch {
	case len(br) > 0:
		s += "（休憩 " + strings.Join(br, "・") + "）"
	case p.FlatBreak > 0:
		s += fmt.Sprintf("（休憩%d分）", p.FlatBreak)
	}
	return s
}

// SourceText は「パート（午後）・社員個別（9/1から）」の形の出どころ。
func (p DayPlan) SourceText() string {
	s := p.PatternName
	if s == "" {
		s = AssignLevelLabel(p.Level)
	}
	src := p.Source
	if p.AssignFrom != "" && p.AssignFrom > "0001-01-01" {
		src += "・" + jpShortDate(p.AssignFrom) + "から"
	}
	if p.ShiftID > 0 {
		return "シフト（" + s + "・" + src + "）"
	}
	return s + "（" + src + "）"
}

func jpShortDate(d string) string {
	t, ok := parseDate(d)
	if !ok {
		return d
	}
	if t.Year() <= 1 {
		return "はじめ"
	}
	return fmt.Sprintf("%d/%d/%d", t.Year(), int(t.Month()), t.Day())
}

// ---------------------------------------------------------------------------
// 読み込み（勤務の型・版・割り当て・部署の親子）
// ---------------------------------------------------------------------------

type patternRec struct {
	ID     int64
	Code   string
	Name   string
	Active bool
}

type assignRec struct {
	ID      int64
	Level   string
	Dept    int64
	Type    string
	Emp     int64
	Pattern int64
	From    string
	To      string
}

// patternBook は計算に使う勤務の型の一式（env ごとに 1 回読む）。
type patternBook struct {
	patterns   map[int64]*patternRec
	versions   map[int64][]*PatternVersion
	byID       map[int64]*PatternVersion
	assigns    []assignRec
	deptParent map[int64]int64
	deptName   map[int64]string
	// periods は勤務の型ごとの清算期間・対象期間（フレックス・変形労働時間制）
	periods map[int64][]*SystemPeriod
	// fallback は、割り当てが無い日に使う会社の設定（勤怠の設定）
	fallback *PatternVersion
	// companyFirst は、会社の標準の最初の版（この機能の前に計算した日の元）
	companyFirst *PatternVersion
}

const versionColumns = `v.id, v.pattern_id, v.effective_from, v.work_system, v.system_params, v.work_start, v.work_end,
    v.breaks, v.break_minutes, v.auto_break, v.scheduled_minutes, v.work_weekdays, v.legal_holiday_weekday,
    v.use_company_calendar, v.late_early_rule, v.rounding, v.punch_required, v.rounding_reason,
    v.location, v.note, v.created_at, COALESCE(u.display_name, '')`

func scanVersion(sc scanner) (*PatternVersion, error) {
	var (
		v                                  PatternVersion
		params, breaks, rnd                string
		weekdays                           string
		autoBreak, useCalendar, needsPunch int
	)
	if err := sc.Scan(&v.ID, &v.PatternID, &v.EffectiveFrom, &v.WorkSystem, &params, &v.WorkStart, &v.WorkEnd,
		&breaks, &v.BreakMinutes, &autoBreak, &v.ScheduledMinutes, &weekdays, &v.LegalHolidayWeekday,
		&useCalendar, &v.LateEarlyRule, &rnd, &needsPunch, &v.RoundingReason,
		&v.Location, &v.Note, &v.CreatedAt, &v.CreatedBy); err != nil {
		return nil, err
	}
	v.AutoBreak, v.UseCompanyCalendar, v.PunchRequired = autoBreak == 1, useCalendar == 1, needsPunch == 1
	v.WorkWeekdays = parseWeekdays(weekdays)
	v.Breaks = parseBreakSlots(breaks)
	v.SystemParams = map[string]any{}
	_ = json.Unmarshal([]byte(params), &v.SystemParams)
	_ = json.Unmarshal([]byte(rnd), &v.Rounding)
	v.Rounding.Reason = v.RoundingReason
	v.finish()
	return &v, nil
}

// finish は保存しない項目（日をまたぐか・要約・注意）を決める。
func (v *PatternVersion) finish() {
	if v.Breaks == nil {
		v.Breaks = []BreakSlot{}
	}
	if v.WorkWeekdays == nil {
		v.WorkWeekdays = []int{}
	}
	if v.SystemParams == nil {
		v.SystemParams = map[string]any{}
	}
	s, ok1 := legal.ParseClock(v.WorkStart)
	e, ok2 := legal.ParseClock(v.WorkEnd)
	v.Overnight = ok1 && ok2 && e <= s
	if v.WorkSystem == "" {
		v.WorkSystem = WorkSystemNormal
	}
	v.parseSystemParams()
	v.Summary = versionSummary(v)
	switch v.WorkSystem {
	case WorkSystemFlex:
		v.SystemSummary = v.flex.Summary()
	case WorkSystemVariableMonth, WorkSystemVariableYear:
		v.SystemSummary = v.vari.Summary()
	}
	v.Warnings = roundingWarnings(v.Rounding)
	if v.Warnings == nil {
		v.Warnings = []string{}
	}
	if v.Notices == nil {
		v.Notices = []string{}
	}
}

func parseBreakSlots(s string) []BreakSlot {
	out := []BreakSlot{}
	if strings.TrimSpace(s) == "" {
		return out
	}
	_ = json.Unmarshal([]byte(s), &out)
	if out == nil {
		out = []BreakSlot{}
	}
	return out
}

func marshalJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return ""
	}
	return string(b)
}

// weekdaysText は出勤の曜日を「月〜金」「月・水・金」の形にする。
func weekdaysText(days []int) string {
	if len(days) == 0 {
		return "出勤日はシフトで決める"
	}
	if len(days) == 7 {
		return "毎日"
	}
	// 月曜はじまりで並べ、続いていれば「月〜金」にする
	order := []int{1, 2, 3, 4, 5, 6, 0}
	has := map[int]bool{}
	for _, d := range days {
		has[d] = true
	}
	var seq []int
	for _, d := range order {
		if has[d] {
			seq = append(seq, d)
		}
	}
	idx := map[int]int{1: 0, 2: 1, 3: 2, 4: 3, 5: 4, 6: 5, 0: 6}
	contiguous := len(seq) >= 3
	for i := 1; i < len(seq) && contiguous; i++ {
		if idx[seq[i]] != idx[seq[i-1]]+1 {
			contiguous = false
		}
	}
	if contiguous {
		return weekdayJP[seq[0]] + "〜" + weekdayJP[seq[len(seq)-1]]
	}
	parts := make([]string, len(seq))
	for i, d := range seq {
		parts[i] = weekdayJP[d]
	}
	return strings.Join(parts, "・")
}

// versionSummary は版の要約（画面の一覧・出どころの表示に使う）。
func versionSummary(v *PatternVersion) string {
	s, ok1 := legal.ParseClock(v.WorkStart)
	e, ok2 := legal.ParseClock(v.WorkEnd)
	var parts []string
	if v.WorkSystem != "" && v.WorkSystem != WorkSystemNormal {
		parts = append(parts, PatternSystemLabel(v.WorkSystem))
	}
	if ok1 && ok2 {
		if e <= s {
			e += 1440
		}
		parts = append(parts, clockLabel(s)+"〜"+clockLabel(e))
	}
	var br []string
	for _, b := range v.Breaks {
		br = append(br, b.Start+"〜"+b.End)
	}
	switch {
	case len(br) > 0:
		parts = append(parts, "休憩 "+strings.Join(br, "・"))
	case v.BreakMinutes > 0:
		parts = append(parts, fmt.Sprintf("休憩%d分", v.BreakMinutes))
	default:
		parts = append(parts, "休憩なし")
	}
	parts = append(parts, "所定"+legal.FormatMinutes(v.ScheduledMinutes))
	wd := weekdaysText(v.WorkWeekdays)
	if v.LegalHolidayWeekday >= 0 && v.LegalHolidayWeekday <= 6 {
		wd += "（法定休日 " + weekdayJP[v.LegalHolidayWeekday] + "）"
	}
	parts = append(parts, wd)
	if v.LateEarlyRule == LateEarlyNone {
		parts = append(parts, "遅刻・早退は判定しない")
	}
	if !v.Rounding.Payroll().none() {
		parts = append(parts, "給与計算の丸めあり")
	}
	if !v.Rounding.Display.none() {
		parts = append(parts, "表示の丸めあり")
	}
	if !v.PunchRequired {
		parts = append(parts, "打刻は要らない")
	}
	if v.Location != "" {
		parts = append(parts, v.Location)
	}
	return strings.Join(parts, "・")
}

// versionFromSettings は、会社の設定（勤怠の設定）から型の版を作る（割り当てが無い日の元）。
func versionFromSettings(st Settings) *PatternVersion {
	holiday := map[int]bool{}
	for _, d := range st.WeeklyHolidays {
		holiday[d] = true
	}
	var work []int
	for d := 0; d <= 6; d++ {
		if !holiday[d] {
			work = append(work, d)
		}
	}
	v := &PatternVersion{
		EffectiveFrom: "0001-01-01", WorkSystem: WorkSystemNormal, WorkStart: st.WorkStart, WorkEnd: st.WorkEnd,
		BreakMinutes: st.BreakMinutes, AutoBreak: st.AutoBreak, ScheduledMinutes: st.ScheduledMinutes,
		WorkWeekdays: work, LegalHolidayWeekday: st.LegalHolidayWeekday, UseCompanyCalendar: true,
		LateEarlyRule: LateEarlyScheduled, PunchRequired: true,
	}
	v.finish()
	return v
}

func loadPatternBook(ctx context.Context, q store.Queryer, st Settings) (*patternBook, error) {
	b := &patternBook{
		patterns: map[int64]*patternRec{}, versions: map[int64][]*PatternVersion{}, byID: map[int64]*PatternVersion{},
		deptParent: map[int64]int64{}, deptName: map[int64]string{}, fallback: versionFromSettings(st),
		periods: map[int64][]*SystemPeriod{},
	}
	// トランザクションの中でも使うため、行はすべて読んでから次を問い合わせる
	rows, err := q.QueryContext(ctx, `SELECT id, code, name, is_active FROM work_pattern`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var p patternRec
		var active int
		if err := rows.Scan(&p.ID, &p.Code, &p.Name, &active); err != nil {
			_ = rows.Close()
			return nil, err
		}
		p.Active = active == 1
		b.patterns[p.ID] = &p
	}
	_ = rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	rows, err = q.QueryContext(ctx, `SELECT `+versionColumns+`
        FROM work_pattern_version v LEFT JOIN app_user u ON u.id = v.created_by
        ORDER BY v.pattern_id, v.effective_from, v.id`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		v, err := scanVersion(rows)
		if err != nil {
			_ = rows.Close()
			return nil, err
		}
		b.versions[v.PatternID] = append(b.versions[v.PatternID], v)
		b.byID[v.ID] = v
	}
	_ = rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	rows, err = q.QueryContext(ctx, `
        SELECT id, level, COALESCE(department_id, 0), employment_type, COALESCE(employee_id, 0), pattern_id,
               effective_from, COALESCE(effective_to, '')
        FROM work_pattern_assignment ORDER BY id`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var a assignRec
		if err := rows.Scan(&a.ID, &a.Level, &a.Dept, &a.Type, &a.Emp, &a.Pattern, &a.From, &a.To); err != nil {
			_ = rows.Close()
			return nil, err
		}
		b.assigns = append(b.assigns, a)
	}
	_ = rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	rows, err = q.QueryContext(ctx, `SELECT id, COALESCE(parent_id, 0), name FROM department`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var id, parent int64
		var name string
		if err := rows.Scan(&id, &parent, &name); err != nil {
			_ = rows.Close()
			return nil, err
		}
		b.deptParent[id], b.deptName[id] = parent, name
	}
	_ = rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	if b.periods, err = loadSystemPeriods(ctx, q); err != nil {
		return nil, err
	}
	for id, list := range b.periods {
		for _, p := range list {
			p.PatternName = b.patternName(id)
		}
	}
	for _, p := range b.patterns {
		if p.Code == PatternCompanyCode {
			if vs := b.versions[p.ID]; len(vs) > 0 {
				first := vs[0]
				for _, v := range vs {
					if v.ID < first.ID {
						first = v
					}
				}
				b.companyFirst = first
			}
		}
	}
	return b, nil
}

// versionAt は型のその日の版（effective_from がその日以前で最も新しいもの。同じ日ならあとから足したもの）。
func (b *patternBook) versionAt(patternID int64, date string) *PatternVersion {
	var cur *PatternVersion
	for _, v := range b.versions[patternID] {
		if v.EffectiveFrom <= date {
			cur = v
		}
	}
	return cur
}

func (b *patternBook) patternName(id int64) string {
	if p, ok := b.patterns[id]; ok {
		return p.Name
	}
	return ""
}

// covers は割り当てがその日に有効か。
func (a assignRec) covers(date string) bool {
	return a.From <= date && (a.To == "" || a.To >= date)
}

func (b *patternBook) find(date string, match func(assignRec) bool) *assignRec {
	var best *assignRec
	for i := range b.assigns {
		a := &b.assigns[i]
		if !a.covers(date) || !match(*a) {
			continue
		}
		if best == nil || a.From > best.From || (a.From == best.From && a.ID > best.ID) {
			best = a
		}
	}
	return best
}

// ChainStep は、ある日の型を探した道のり 1 段（画面の「どの設定が使われたか」の説明）。
type ChainStep struct {
	Level       string `json:"level"`
	Label       string `json:"label"`
	Found       bool   `json:"found"`
	Applied     bool   `json:"applied"`
	PatternName string `json:"pattern_name"`
	From        string `json:"from"`
	To          string `json:"to"`
}

type resolution struct {
	assign *assignRec
	level  string
	source string
	chain  []ChainStep
}

// resolve は社員のその日の割り当てを、社員 → 雇用区分 → 部署（上の部署へさかのぼる）→ 会社 の順に探す。
func (b *patternBook) resolve(emp empInfo, date string) resolution {
	var r resolution
	step := func(level, label string, a *assignRec) {
		s := ChainStep{Level: level, Label: label, Found: a != nil}
		if a != nil {
			s.PatternName, s.From, s.To = b.patternName(a.Pattern), a.From, a.To
			if r.assign == nil {
				r.assign, r.level, r.source, s.Applied = a, level, label, true
			}
		}
		r.chain = append(r.chain, s)
	}
	step(AssignEmployee, AssignLevelLabel(AssignEmployee),
		b.find(date, func(a assignRec) bool { return a.Level == AssignEmployee && a.Emp == emp.ID }))
	step(AssignEmploymentType, AssignLevelLabel(AssignEmploymentType)+"（"+EmploymentTypeLabel(emp.Type)+"）",
		b.find(date, func(a assignRec) bool { return a.Level == AssignEmploymentType && a.Type == emp.Type }))
	// 部署: 自分の部署に無ければ、上の部署へさかのぼる
	label := AssignLevelLabel(AssignDepartment)
	var found *assignRec
	if emp.Dept != 0 {
		label += "（" + b.deptName[emp.Dept] + "）"
		d, seen := emp.Dept, map[int64]bool{}
		for depth := 0; d != 0 && depth < 32 && !seen[d]; depth++ {
			seen[d] = true
			dd := d
			if a := b.find(date, func(a assignRec) bool { return a.Level == AssignDepartment && a.Dept == dd }); a != nil {
				found = a
				if dd != emp.Dept {
					label = AssignLevelLabel(AssignDepartment) + "（" + b.deptName[dd] + "。" + b.deptName[emp.Dept] + "の上の部署）"
				}
				break
			}
			d = b.deptParent[d]
		}
	} else {
		label += "（部署なし）"
	}
	step(AssignDepartment, label, found)
	step(AssignCompany, AssignLevelLabel(AssignCompany),
		b.find(date, func(a assignRec) bool { return a.Level == AssignCompany }))
	return r
}

// planFromVersion は、版とその日から所定の時刻を決める（日の区分は呼び出し側で決める）。
func planFromVersion(date string, v *PatternVersion) DayPlan {
	p := DayPlan{Date: date, WorkSystem: v.WorkSystem, VersionID: v.ID, PatternID: v.PatternID, VersionFrom: v.EffectiveFrom,
		FlatBreak: v.BreakMinutes, AutoBreak: v.AutoBreak, Scheduled: v.ScheduledMinutes, LateEarly: v.LateEarlyRule,
		Round: v.Rounding, NoPunch: !v.PunchRequired, Location: v.Location, Start: -1, End: -1}
	if p.WorkSystem == "" {
		p.WorkSystem = WorkSystemNormal
	}
	if p.LateEarly == "" {
		p.LateEarly = LateEarlyScheduled
	}
	start, ok1 := legal.ParseClock(v.WorkStart)
	end, ok2 := legal.ParseClock(v.WorkEnd)
	if ok1 && ok2 {
		if end <= start {
			end += 1440
		}
		p.Start, p.End = start, end
	}
	p.Breaks = slotsFrom(v.Breaks, p.Start)
	if p.WorkSystem == WorkSystemFlex && v.flex.hasCore() {
		cs, okC1 := legal.ParseClock(v.flex.CoreStart)
		ce, okC2 := legal.ParseClock(v.flex.CoreEnd)
		if okC1 && okC2 && ce > cs {
			p.CoreStart, p.CoreEnd = cs, ce
		}
	}
	return p
}

// slotsFrom は休憩の時間帯を、その日の 0:00 からの分に直す。日をまたぐ勤務で始業より前の時刻は翌日とみなす。
func slotsFrom(slots []BreakSlot, start int) [][2]int {
	var out [][2]int
	for _, b := range slots {
		s, ok1 := legal.ParseClock(b.Start)
		e, ok2 := legal.ParseClock(b.End)
		if !ok1 || !ok2 {
			continue
		}
		if start >= 0 && s < start {
			s += 1440
		}
		for e <= s {
			e += 1440
		}
		out = append(out, [2]int{s, e})
	}
	return out
}

// derivedScheduled は始業から終業までから休憩を引いた所定労働時間（分）。
func derivedScheduled(start, end int, slots [][2]int, flat int) int {
	if start < 0 || end <= start {
		return 0
	}
	n := end - start
	if len(slots) > 0 {
		for _, b := range slots {
			s, e := b[0], b[1]
			if s < start {
				s = start
			}
			if e > end {
				e = end
			}
			if e > s {
				n -= e - s
			}
		}
	} else {
		n -= flat
	}
	if n < 0 {
		n = 0
	}
	return n
}

// ---------------------------------------------------------------------------
// env から使う（社員・シフト・その日の所定）
// ---------------------------------------------------------------------------

// empInfo は型を決めるのに使う社員の情報。
type empInfo struct {
	ID        int64
	Dept      int64
	Type      string
	HiredOn   string
	RetiredOn string
}

func (e *env) patterns() (*patternBook, error) {
	if e.pat == nil {
		b, err := loadPatternBook(e.ctx, e.q, e.settings)
		if err != nil {
			return nil, err
		}
		e.pat = b
	}
	return e.pat, nil
}

func (e *env) employee(id int64) (empInfo, error) {
	if info, ok := e.emps[id]; ok {
		return info, nil
	}
	var info empInfo
	err := e.q.QueryRowContext(e.ctx, `
        SELECT id, COALESCE(department_id, 0), employment_type, COALESCE(hired_on, ''), COALESCE(retired_on, '')
        FROM employee WHERE id = ?`, id).Scan(&info.ID, &info.Dept, &info.Type, &info.HiredOn, &info.RetiredOn)
	if errors.Is(err, sql.ErrNoRows) {
		info = empInfo{ID: id}
	} else if err != nil {
		return info, err
	}
	e.emps[id] = info
	return info, nil
}

const shiftColumns = `id, employee_id, work_date, kind, pattern_id, work_start, work_end, breaks, break_minutes,
    planned_minutes, location, note, version`

func scanShift(sc scanner) (*Shift, error) {
	var s Shift
	var pattern, planned sql.NullInt64
	var breaks string
	if err := sc.Scan(&s.ID, &s.EmployeeID, &s.WorkDate, &s.Kind, &pattern, &s.WorkStart, &s.WorkEnd, &breaks,
		&s.BreakMinutes, &planned, &s.Location, &s.Note, &s.Version); err != nil {
		return nil, err
	}
	if pattern.Valid {
		v := pattern.Int64
		s.PatternID = &v
	}
	s.PlannedMinutes = nullIntPtr(planned)
	s.Breaks = parseBreakSlots(breaks)
	s.KindLabel = shiftKindLabels[s.Kind]
	return &s, nil
}

// ensureShifts は社員の from〜to を含む月のシフトを読み込む。
func (e *env) ensureShifts(empID int64, from, to string) error {
	if from > to {
		from, to = to, from
	}
	t, ok := parseDate(from[:7] + "-01")
	if !ok {
		return nil
	}
	if e.shifts[empID] == nil {
		e.shifts[empID] = map[string]*Shift{}
		e.shiftLoaded[empID] = map[string]bool{}
	}
	for m := t; m.Format("2006-01") <= to[:7]; m = m.AddDate(0, 1, 0) {
		key := m.Format("2006-01")
		if e.shiftLoaded[empID][key] {
			continue
		}
		rows, err := e.q.QueryContext(e.ctx, `SELECT `+shiftColumns+` FROM work_shift
            WHERE employee_id = ? AND work_date >= ? AND work_date <= ?`, empID, key+"-01", key+"-31")
		if err != nil {
			return err
		}
		for rows.Next() {
			s, err := scanShift(rows)
			if err != nil {
				_ = rows.Close()
				return err
			}
			e.shifts[empID][s.WorkDate] = s
		}
		_ = rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		e.shiftLoaded[empID][key] = true
	}
	return nil
}

// planFor は社員のその日の所定を、いまの設定（割り当て・型の版・シフト・会社カレンダー）から決める。
func (e *env) planFor(empID int64, date string) (DayPlan, error) { return e.planOpt(empID, date, true) }

// planOpt は planFor と同じ。withShift が false ならシフトを使わない（シフトの画面の「型のとおりなら」）。
func (e *env) planOpt(empID int64, date string, withShift bool) (DayPlan, error) {
	b, err := e.patterns()
	if err != nil {
		return DayPlan{}, err
	}
	emp, err := e.employee(empID)
	if err != nil {
		return DayPlan{}, err
	}
	if err := e.ensureShifts(empID, date, date); err != nil {
		return DayPlan{}, err
	}
	if err := e.ensureCalendar(date, date); err != nil {
		return DayPlan{}, err
	}
	r := b.resolve(emp, date)
	var v *PatternVersion
	if r.assign != nil {
		v = b.versionAt(r.assign.Pattern, date)
	}
	level, source := r.level, r.source
	if v == nil {
		v, level, source = b.fallback, assignSetting, AssignLevelLabel(assignSetting)
	}
	p := planFromVersion(date, v)
	p.Level, p.Source = level, source
	if v.PatternID != 0 {
		p.PatternName = b.patternName(v.PatternID)
	} else {
		p.PatternName = AssignLevelLabel(assignSetting)
	}
	if r.assign != nil && level != assignSetting {
		p.AssignmentID, p.AssignFrom, p.AssignTo = r.assign.ID, r.assign.From, r.assign.To
	}
	var sh *Shift
	if withShift {
		sh = e.shifts[empID][date]
	}
	e.applyDayType(&p, v, sh, b)
	if p.WorkSystem != WorkSystemNormal {
		if sp := b.periodAt(v.PatternID, date); sp != nil {
			p.SystemPeriodID, p.SystemFixed = sp.ID, sp.fixed()
		}
	}
	return p, nil
}

// chainFor は、社員のその日の型を探した道のり（社員個別 → 雇用区分 → 部署 → 会社）を返す。
func (e *env) chainFor(empID int64, date string) ([]ChainStep, error) {
	b, err := e.patterns()
	if err != nil {
		return nil, err
	}
	emp, err := e.employee(empID)
	if err != nil {
		return nil, err
	}
	return b.resolve(emp, date).chain, nil
}

// applyDayType はその日の区分を決め、シフトがあれば所定を置き換える。
//
// シフト → 会社カレンダー（型が従う設定のとき）→ 型の曜日（法定休日の曜日・出勤の曜日・それ以外は所定の休日）の順。
func (e *env) applyDayType(p *DayPlan, v *PatternVersion, sh *Shift, b *patternBook) {
	cal, hasCal := e.cal[p.Date]
	if hasCal {
		p.HolidayName = cal.Name
	}
	switch {
	case sh != nil:
		p.ShiftID, p.ShiftKind = sh.ID, sh.Kind
		switch sh.Kind {
		case ShiftOff:
			p.DayType = DayHoliday
		case ShiftLegalOff:
			p.DayType = DayLegalHoliday
		default:
			p.DayType = DayWorkday
			applyShiftTimes(p, sh, b)
		}
		if sh.Location != "" {
			p.Location = sh.Location
		}
	case hasCal && v.UseCompanyCalendar:
		switch cal.Kind {
		case "holiday":
			p.DayType = DayHoliday
		case "legal_holiday":
			p.DayType = DayLegalHoliday
		default:
			p.DayType = DayWorkday
		}
	default:
		wd := weekdayOf(p.Date)
		p.DayType = DayHoliday
		if wd == v.LegalHolidayWeekday {
			p.DayType = DayLegalHoliday
		} else {
			for _, d := range v.WorkWeekdays {
				if d == wd {
					p.DayType = DayWorkday
				}
			}
		}
	}
	if p.DayType != DayWorkday {
		// 休日は所定の時刻・所定労働時間なし（休憩の決まりは、休日に働いたときにも使う）
		p.Start, p.End, p.Scheduled = -1, -1, 0
	}
}

// applyShiftTimes はシフトの時刻と休憩で所定を置き換える。時刻の無いシフトは、シフトの型（無ければその日の型）の時刻を使う。
func applyShiftTimes(p *DayPlan, sh *Shift, b *patternBook) {
	start, ok1 := legal.ParseClock(sh.WorkStart)
	end, ok2 := legal.ParseClock(sh.WorkEnd)
	if !ok1 || !ok2 {
		if sh.PatternID != nil {
			if v := b.versionAt(*sh.PatternID, p.Date); v != nil {
				base := planFromVersion(p.Date, v)
				p.Start, p.End, p.Breaks, p.FlatBreak, p.Scheduled = base.Start, base.End, base.Breaks, base.FlatBreak, base.Scheduled
			}
		}
	} else {
		if end <= start {
			end += 1440
		}
		p.Start, p.End = start, end
		p.Breaks = slotsFrom(sh.Breaks, start)
		p.FlatBreak = sh.BreakMinutes
		p.Scheduled = derivedScheduled(p.Start, p.End, p.Breaks, p.FlatBreak)
	}
	if sh.PlannedMinutes != nil {
		p.Scheduled = *sh.PlannedMinutes
	}
}

// legacyPlan は、この機能の前に計算した日（basis_json が空）の元。会社の標準の最初の版（移行の時点の会社の設定）と、
// 保存済みのその日の区分で固定する（設定をあとで変えても、ほかの日の直しのついでに黙って変えない）。
func (e *env) legacyPlan(d dayRow) (DayPlan, error) {
	b, err := e.patterns()
	if err != nil {
		return DayPlan{}, err
	}
	v := b.companyFirst
	level, source := AssignCompany, AssignLevelLabel(AssignCompany)
	if v == nil {
		v, level, source = b.fallback, assignSetting, AssignLevelLabel(assignSetting)
	}
	p := planFromVersion(d.WorkDate, v)
	p.Level, p.Source = level, source+"（この機能の前に計算した日）"
	p.PatternName = b.patternName(v.PatternID)
	if p.PatternName == "" {
		p.PatternName = AssignLevelLabel(assignSetting)
	}
	p.DayType = d.DayType
	if p.DayType == "" {
		p.DayType = DayWorkday
	}
	if p.DayType != DayWorkday {
		p.Start, p.End, p.Scheduled = -1, -1, 0
	}
	return p, nil
}

// legacyPlanForDate は、この機能の前に締めた月の、記録の無い日の所定（会社の標準の最初の版と会社カレンダー）。
func (e *env) legacyPlanForDate(date string) (DayPlan, error) {
	b, err := e.patterns()
	if err != nil {
		return DayPlan{}, err
	}
	if err := e.ensureCalendar(date, date); err != nil {
		return DayPlan{}, err
	}
	v := b.companyFirst
	level := AssignCompany
	if v == nil {
		v, level = b.fallback, assignSetting
	}
	p := planFromVersion(date, v)
	p.Level, p.Source = level, AssignLevelLabel(level)+"（この機能の前に締めた月）"
	p.PatternName = b.patternName(v.PatternID)
	if p.PatternName == "" {
		p.PatternName = AssignLevelLabel(assignSetting)
	}
	e.applyDayType(&p, v, nil, b)
	return p, nil
}

// pinnedPlan は保存済みの日の元（basis_json）を返す。空ならこの機能の前に計算した日。
func (e *env) pinnedPlan(d dayRow) (DayPlan, error) {
	if d.BasisJSON == "" {
		return e.legacyPlan(d)
	}
	var p DayPlan
	if err := json.Unmarshal([]byte(d.BasisJSON), &p); err != nil || p.Date == "" {
		return e.legacyPlan(d)
	}
	return p, nil
}

// PlanSegment は、月の中で同じ型（同じ版・同じ出どころ）を使った日のまとまり（画面の「適用している勤務の型」）。
type PlanSegment struct {
	From        string `json:"from"`
	To          string `json:"to"`
	PatternName string `json:"pattern_name"`
	Level       string `json:"level"`
	Source      string `json:"source"`
	Summary     string `json:"summary"`
	VersionFrom string `json:"version_from"`
	AssignFrom  string `json:"assign_from"`
	AssignTo    string `json:"assign_to"`
	ShiftDays   int    `json:"shift_days"`
}

// segmentsOf は日ごとの所定を、型・版・出どころの同じ続きの日にまとめる（シフトの日は数だけ数える）。
func segmentsOf(plans []DayPlan, b *patternBook) []PlanSegment {
	out := []PlanSegment{}
	for _, p := range plans {
		n := len(out)
		if n > 0 && out[n-1].Level == p.Level && out[n-1].Source == p.Source && out[n-1].PatternName == p.PatternName &&
			out[n-1].VersionFrom == p.VersionFrom {
			out[n-1].To = p.Date
			if p.ShiftID > 0 {
				out[n-1].ShiftDays++
			}
			continue
		}
		seg := PlanSegment{From: p.Date, To: p.Date, PatternName: p.PatternName, Level: p.Level, Source: p.Source,
			VersionFrom: p.VersionFrom, AssignFrom: p.AssignFrom, AssignTo: p.AssignTo}
		if v := b.byID[p.VersionID]; v != nil {
			seg.Summary = v.Summary
		} else if p.Level == assignSetting {
			seg.Summary = b.fallback.Summary
		}
		if p.ShiftID > 0 {
			seg.ShiftDays = 1
		}
		out = append(out, seg)
	}
	return out
}

// companyStandard はその日の「会社の標準」の型の要約（割り当てが無ければ会社の設定）。
func (b *patternBook) companyStandard(date string) *PlanSegment {
	seg := &PlanSegment{From: date, To: date, Level: AssignCompany, Source: AssignLevelLabel(AssignCompany)}
	a := b.find(date, func(a assignRec) bool { return a.Level == AssignCompany })
	var v *PatternVersion
	if a != nil {
		v = b.versionAt(a.Pattern, date)
		seg.AssignFrom, seg.AssignTo = a.From, a.To
	}
	if v == nil {
		seg.Level, seg.Source, seg.PatternName, seg.Summary = assignSetting, AssignLevelLabel(assignSetting), AssignLevelLabel(assignSetting), b.fallback.Summary
		return seg
	}
	seg.PatternName, seg.Summary, seg.VersionFrom = b.patternName(v.PatternID), v.Summary, v.EffectiveFrom
	return seg
}

// sortedVersions は版を適用の日の順に返す（同じ日はあとから足した版があと）。
func sortedVersions(vs []*PatternVersion) []PatternVersion {
	out := make([]PatternVersion, 0, len(vs))
	for _, v := range vs {
		out = append(out, *v)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].EffectiveFrom != out[j].EffectiveFrom {
			return out[i].EffectiveFrom < out[j].EffectiveFrom
		}
		return out[i].ID < out[j].ID
	})
	return out
}
