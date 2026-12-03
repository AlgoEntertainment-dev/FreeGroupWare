package attendance

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"gyomu/app/internal/legal"
	"gyomu/app/internal/rbac"
	"gyomu/app/internal/store"
	"gyomu/app/internal/timeutil"
)

// 警告の強さ。
const (
	LevelExceeded = "exceeded" // 上限を超えている
	LevelCaution  = "caution"  // 近づいている・確認が必要
	LevelUnset    = "unset"    // 設定が無いため確認できない
	LevelInfo     = "info"     // お知らせ
	// LevelUnsupported は、未対応の労働時間制のため時間外などを計算せず、上限も確認していないこと。
	LevelUnsupported = "unsupported"
)

func levelRank(l string) int {
	switch l {
	case LevelExceeded:
		return 4
	case LevelCaution:
		return 3
	case LevelUnset, LevelUnsupported:
		return 2
	case LevelInfo:
		return 1
	}
	return 0
}

// Warning は勤務表に出す警告。断定せず、根拠を添える。
type Warning struct {
	Level   string `json:"level"`
	Title   string `json:"title"`
	Message string `json:"message"`
	Basis   string `json:"basis"`
}

// MaxLevel は最も強い警告の種類を返す（無ければ空）。
func MaxLevel(ws []Warning) string {
	best := ""
	for _, w := range ws {
		if levelRank(w.Level) > levelRank(best) {
			best = w.Level
		}
	}
	return best
}

// LeaveMark は勤務表に出す休暇。
type LeaveMark struct {
	RequestID   int64  `json:"request_id"`
	Name        string `json:"name"`
	Unit        string `json:"unit"`
	UnitLabel   string `json:"unit_label"`
	Status      string `json:"status"`
	StatusLabel string `json:"status_label"`
	DaysMilli   int    `json:"days_milli"`
}

// DayView は勤務表の 1 日。時間はすべて分。
type DayView struct {
	Date               string      `json:"date"`
	DateText           string      `json:"date_text"`
	Weekday            int         `json:"weekday"`
	DayType            string      `json:"day_type"`
	DayTypeLabel       string      `json:"day_type_label"`
	HolidayName        string      `json:"holiday_name"`
	HasRecord          bool        `json:"has_record"`
	ClockIn            string      `json:"clock_in"`
	ClockOut           string      `json:"clock_out"`
	BreakMinutes       int         `json:"break_minutes"`
	BreakSource        string      `json:"break_source"`
	WorkMinutes        int         `json:"work_minutes"`
	OvertimeMinutes    int         `json:"overtime_minutes"`
	WithinExtraMinutes int         `json:"within_extra_minutes"`
	HolidayMinutes     int         `json:"holiday_minutes"`
	NightMinutes       int         `json:"night_minutes"`
	LateMinutes        int         `json:"late_minutes"`
	EarlyMinutes       int         `json:"early_minutes"`
	Source             string      `json:"source"`
	Leave              []LeaveMark `json:"leave"`
	Notes              []string    `json:"notes"`
	Working            bool        `json:"working"`
	Incomplete         bool        `json:"incomplete"`
	// Absent は欠勤として登録した日（打刻が無いことから推測はしない）
	Absent bool `json:"absent"`
	// Unconfirmed は「未確認」の日（所定の出勤日で、記録も休暇も欠勤の登録も無い）。締めを止める
	Unconfirmed bool `json:"unconfirmed"`
	// Mark は未確認の日を片づけた印（欠勤・確認済み・代替記録）
	Mark              *DayMark        `json:"mark,omitempty"`
	Future            bool            `json:"future"`
	PendingCorrection *CorrectionView `json:"pending_correction,omitempty"`
	// DisplayIn・DisplayOut は、表示だけの丸めを当てた時刻（丸めないときは空）。打刻そのものは ClockIn・ClockOut のまま
	DisplayIn  string `json:"display_in,omitempty"`
	DisplayOut string `json:"display_out,omitempty"`
	// NoPunch は打刻の要らない勤務の型の日か
	NoPunch bool `json:"no_punch,omitempty"`
	// その日の所定（勤務の型・シフト）。記録のある日は計算に使った元、締めた月は締めたときの写し
	Schedule         string `json:"schedule"`
	ScheduleSource   string `json:"schedule_source"`
	ScheduledMinutes int    `json:"scheduled_minutes"`
	Shift            bool   `json:"shift"`
	Level            string `json:"level"`
	Location         string `json:"location,omitempty"`
	// OutOfEmployment は入社の前・退職の後の日（所定の日数・欠勤に数えない）
	OutOfEmployment bool `json:"out_of_employment"`
}

// MonthSummary は 1 か月の集計（分・日・回）。
type MonthSummary struct {
	ScheduledDays      int `json:"scheduled_days"`
	WorkDays           int `json:"work_days"`
	HolidayWorkDays    int `json:"holiday_work_days"`
	WorkMinutes        int `json:"work_minutes"`
	OvertimeMinutes    int `json:"overtime_minutes"`
	Over60Minutes      int `json:"over60_minutes"`
	HolidayMinutes     int `json:"holiday_minutes"`
	NightMinutes       int `json:"night_minutes"`
	WithinExtraMinutes int `json:"within_extra_minutes"`
	LateCount          int `json:"late_count"`
	EarlyCount         int `json:"early_count"`
	LeaveDaysMilli     int `json:"leave_days_milli"`
	AbsentDays         int `json:"absent_days"`
	// UnconfirmedDays は「未確認」の日の数（締めを止める）
	UnconfirmedDays int `json:"unconfirmed_days"`
	IncompleteDays  int `json:"incomplete_days"`
	// ScheduledMinutes は在籍中の所定の出勤日の所定労働時間の合計（勤務の型・シフトによる）
	ScheduledMinutes int `json:"scheduled_minutes"`
	// SettlementOverMinutes は、清算期間・対象期間の精算で数えた時間外（OvertimeMinutes に含む）
	SettlementOverMinutes int `json:"settlement_over_minutes"`
	// ShortMinutes は清算期間の総労働時間に足りない分（フレックス。繰り越さない）
	ShortMinutes int `json:"short_minutes"`
}

// LegalRef は参照した法令ルールの組。
type LegalRef struct {
	Name          string `json:"name"`
	EffectiveFrom string `json:"effective_from"`
	ConfirmedOn   string `json:"confirmed_on"`
	SourceURL     string `json:"source_url"`
}

// MonthView は勤務表（1 人・1 か月）。
type MonthView struct {
	Employee         EmployeeRef      `json:"employee"`
	Period           Period           `json:"period"`
	Title            string           `json:"title"`
	Prev             string           `json:"prev"`
	Next             string           `json:"next"`
	Today            string           `json:"today"`
	Status           string           `json:"status"` // open / closed / reopened
	ClosedAt         string           `json:"closed_at"`
	ClosedBy         string           `json:"closed_by"`
	ReopenReason     string           `json:"reopen_reason"`
	Days             []DayView        `json:"days"`
	Summary          MonthSummary     `json:"summary"`
	Warnings         []Warning        `json:"warnings"`
	Corrections      []CorrectionView `json:"corrections"`
	Legal            LegalRef         `json:"legal"`
	ApprovalRequired bool             `json:"approval_required"`
	Disclaimer       string           `json:"disclaimer"`
	// Calculation は時間外などを計算しているか。false なら Days と Summary の時間の区分は 0（計算していない）
	Calculation CalcStatus `json:"calculation"`
	// Patterns はこの月に使った勤務の型と、その出どころ（会社の標準・部署の標準・雇用区分の標準・社員個別）
	Patterns []PlanSegment `json:"patterns"`
	// Settlements は清算期間・対象期間の精算（フレックス・変形労働時間制）
	Settlements []Settlement `json:"settlements"`
	// SystemNotices は、この月の労働時間制について知らせること（未対応の扱い・行政解釈・届出）
	SystemNotices []string `json:"system_notices"`
	// PendingDays は、設定の変更が反映されていない日の数（締めていない月だけ）
	PendingDays            int    `json:"pending_days"`
	CloseCount             int    `json:"close_count"`
	PayrollExportedAt      string `json:"payroll_exported_at"`
	PayrollResendNeeded    bool   `json:"payroll_resend_needed"`
	AccountingExportedAt   string `json:"accounting_exported_at"`
	AccountingResendNeeded bool   `json:"accounting_resend_needed"`
	// RoundingNotes は、この月に使った勤務の型の丸めについて知らせること（表示の丸め・不利な丸めなど）
	RoundingNotes []string `json:"rounding_notes"`
	// UnconfirmedNote は「未確認の日」の説明（未確認の日があるときだけ画面に出す）
	UnconfirmedNote string `json:"unconfirmed_note"`
}

var leaveUnitLabels = map[string]string{"full": "1日", "am": "午前半休", "pm": "午後半休"}
var leaveStatusLabels = map[string]string{"pending": "承認待ち", "approved": "承認済み"}

func loadLeaveMarks(ctx context.Context, q store.Queryer, employeeID int64, from, to string) (map[string][]LeaveMark, error) {
	rows, err := q.QueryContext(ctx, `
        SELECT d.day, r.id, t.name, r.unit, r.status, d.days_milli
        FROM leave_request_day d
        JOIN leave_request r ON r.id = d.request_id
        JOIN leave_type t ON t.id = r.leave_type_id
        WHERE r.employee_id = ? AND d.day BETWEEN ? AND ? AND r.status IN ('pending', 'approved')
        ORDER BY d.day, r.id`, employeeID, from, to)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := map[string][]LeaveMark{}
	for rows.Next() {
		var day string
		var m LeaveMark
		if err := rows.Scan(&day, &m.RequestID, &m.Name, &m.Unit, &m.Status, &m.DaysMilli); err != nil {
			return nil, err
		}
		m.UnitLabel = leaveUnitLabels[m.Unit]
		m.StatusLabel = leaveStatusLabels[m.Status]
		out[day] = append(out[day], m)
	}
	return out, rows.Err()
}

func hasApprovedLeave(ls []LeaveMark) bool {
	for _, l := range ls {
		if l.Status == "approved" {
			return true
		}
	}
	return false
}

// hasApprovedUnit は、承認済みの休暇に、指定した取り方（full / am / pm）があるか。
func hasApprovedUnit(ls []LeaveMark, units ...string) bool {
	for _, l := range ls {
		if l.Status != "approved" {
			continue
		}
		for _, u := range units {
			if l.Unit == u {
				return true
			}
		}
	}
	return false
}

// firstRecordDate は社員の最初の勤怠の記録の日（無ければ空）。
// これより前の日は、システムを使い始める前なので欠勤として数えない。
func firstRecordDate(ctx context.Context, q store.Queryer, employeeID int64) (string, error) {
	var d sql.NullString
	err := q.QueryRowContext(ctx, `SELECT MIN(work_date) FROM attendance_day WHERE employee_id = ?`, employeeID).Scan(&d)
	return d.String, err
}

type monthData struct {
	days    []DayView
	summary MonthSummary
	// plans は日ごとの所定（days と同じ順）
	plans  []DayPlan
	status monthStatus
	// settlements は清算期間・対象期間の精算（フレックス・変形労働時間制）
	settlements []Settlement
	// system はこの月に使った労働時間制（通常の労働時間制なら空）
	system string
	// longYear は、対象期間が 3 か月を超える 1 年単位の変形労働時間制の月か（36 協定の限度時間が変わる）
	longYear bool
}

// buildMonth は 1 か月の勤務表と集計を組み立てる。
//
// 記録のある日は計算に使った元（basis_json）の所定を示す。記録の無い日は、いまの設定（勤務の型・シフト・会社カレンダー）
// で所定の出勤日かを決める。締めた月は、締めたときの写し（記録の無い日の区分・集計）で当時を再現する。
func (s *Service) buildMonth(ctx context.Context, q store.Queryer, e *env, emp *EmployeeRef, p Period) (*monthData, error) {
	if err := e.ensureCalendar(p.From, p.To); err != nil {
		return nil, err
	}
	if err := e.ensureShifts(emp.ID, p.From, p.To); err != nil {
		return nil, err
	}
	rows, err := loadDays(ctx, q, emp.ID, p.From, p.To)
	if err != nil {
		return nil, err
	}
	byDate := make(map[string]dayRow, len(rows))
	for _, r := range rows {
		byDate[r.WorkDate] = r
	}
	leaves, err := loadLeaveMarks(ctx, q, emp.ID, p.From, p.To)
	if err != nil {
		return nil, err
	}
	marks, err := loadDayMarks(ctx, q, emp.ID, p.From, p.To)
	if err != nil {
		return nil, err
	}
	pending, err := pendingCorrections(ctx, q, emp.ID, p.From, p.To)
	if err != nil {
		return nil, err
	}
	first, err := firstRecordDate(ctx, q, emp.ID)
	if err != nil {
		return nil, err
	}
	ms, err := loadMonthStatus(ctx, q, emp.ID, p.Label)
	if err != nil {
		return nil, err
	}
	var snap *closeSnapshot
	if ms.Status == "closed" {
		if snap, err = latestCloseSnapshot(ctx, q, emp.ID, p.Label); err != nil {
			return nil, err
		}
	}
	legacyClosed := ms.Status == "closed" && snap == nil
	// 記録が 1 件も無い人（打刻を使っていない人）は、記録なしの日を数えない
	absentFrom := ""
	if first != "" {
		absentFrom = first
		if emp.HiredOn > absentFrom {
			absentFrom = emp.HiredOn
		}
	}

	now := s.now()
	today := timeutil.DateIn(now, loc)
	md := &monthData{status: ms}
	sum := &md.summary
	// 未対応の労働時間制では、時間の区分（時間外・法定内残業・休日労働・深夜・遅刻・早退）を出さない。
	// 0 のままにし、画面と出力は calculation を見て「計算していません」と示す（締めの写しも 0 になる）
	calc := e.calcSupported()
	for date := p.From; date <= p.To; date = addDays(date, 1) {
		r, hasRec := byDate[date]
		var sd *snapDay
		if snap != nil {
			if x, ok := snap.Days[date]; ok {
				sd = &x
			}
		}
		var plan DayPlan
		switch {
		case hasRec:
			plan, err = e.pinnedPlan(r)
		case sd != nil && sd.Plan != nil:
			plan = *sd.Plan
		case legacyClosed:
			plan, err = e.legacyPlanForDate(date)
		default:
			plan, err = e.planFor(emp.ID, date)
		}
		if err != nil {
			return nil, err
		}
		name := plan.HolidayName
		if c, ok := e.cal[date]; ok && name == "" {
			name = c.Name
		}
		v := DayView{Date: date, DateText: jpDate(date), Weekday: weekdayOf(date), DayType: plan.DayType, HolidayName: name,
			Leave: leaves[date], Notes: []string{}, Future: date > today,
			Schedule: plan.ScheduleText(), ScheduleSource: plan.SourceText(), Shift: plan.ShiftID > 0, Level: plan.Level,
			Location: plan.Location}
		v.OutOfEmployment = (emp.HiredOn != "" && date < emp.HiredOn) || (emp.RetiredOn != "" && date > emp.RetiredOn)
		v.NoPunch = plan.NoPunch
		if mk, ok := marks[date]; ok {
			m := mk
			v.Mark = &m
		}
		if v.Leave == nil {
			v.Leave = []LeaveMark{}
		}
		if c, ok := pending[date]; ok {
			cc := c
			v.PendingCorrection = &cc
		}
		if hasRec {
			v.HasRecord = true
			v.DayType = r.DayType
			v.ClockIn = clockText(r.ClockIn, date)
			v.ClockOut = clockText(r.ClockOut, date)
			// 表示だけの丸め（計算にも打刻そのものにも使わない）
			v.DisplayIn = roundedClockText(r.ClockIn, date, plan.Round.Display.In)
			v.DisplayOut = roundedClockText(r.ClockOut, date, plan.Round.Display.Out)
			v.BreakMinutes, v.BreakSource = r.Break, r.BreakSource
			v.WorkMinutes = r.Work
			if calc {
				v.OvertimeMinutes, v.WithinExtraMinutes = r.Overtime, r.WithinExtra
				v.HolidayMinutes, v.NightMinutes = r.Holiday, r.Night
				v.LateMinutes, v.EarlyMinutes = r.Late, r.Early
				// 半休の日: 午前半休の日は遅刻を、午後半休の日は早退を数えない（1 日の休暇の日はどちらも）
				if hasApprovedUnit(v.Leave, "am", "full") {
					v.LateMinutes = 0
				}
				if hasApprovedUnit(v.Leave, "pm", "full") {
					v.EarlyMinutes = 0
				}
			}
			v.Source = r.Source
			if r.Notes != "" {
				v.Notes = append(v.Notes, strings.Split(r.Notes, "\n")...)
			}
			if r.ClockIn != "" && r.ClockOut == "" {
				if in, ok := parseInstant(r.ClockIn); ok && now.Sub(in) > openLimit {
					v.Incomplete = true
					v.Notes = append(v.Notes, "退勤の打刻がありません。「修正を申請」から時刻を申請してください。")
					sum.IncompleteDays++
				} else {
					v.Working = true
				}
			}
			if r.Work > 0 {
				sum.WorkDays++
				if r.DayType != DayWorkday {
					sum.HolidayWorkDays++
				}
			}
			sum.WorkMinutes += r.Work
			if calc {
				sum.OvertimeMinutes += r.Overtime
				sum.HolidayMinutes += r.Holiday
				sum.NightMinutes += r.Night
				sum.WithinExtraMinutes += r.WithinExtra
				if v.LateMinutes > 0 {
					sum.LateCount++
				}
				if v.EarlyMinutes > 0 {
					sum.EarlyCount++
				}
			}
		}
		v.DayTypeLabel = DayTypeLabel(v.DayType)
		if v.DayType == DayWorkday && !v.OutOfEmployment {
			sum.ScheduledDays++
			v.ScheduledMinutes = plan.Scheduled
			sum.ScheduledMinutes += plan.Scheduled
		}
		for _, lv := range v.Leave {
			if lv.Status == "approved" {
				sum.LeaveDaysMilli += lv.DaysMilli
			}
		}
		// 欠勤は登録したものだけ（打刻が無いことから推測しない）。所定の出勤日で記録も休暇も欠勤の登録も無い日は
		// 「未確認」とし、締めを止める。締めた月は締めたときの写し
		switch {
		case sd != nil && !hasRec:
			v.Absent, v.Unconfirmed = sd.Absent, sd.Unconfirmed
		default:
			v.Absent = !hasRec && v.Mark != nil && v.Mark.Kind == MarkAbsent
			v.Unconfirmed = v.DayType == DayWorkday && date < today && !v.HasRecord && !hasApprovedLeave(v.Leave) &&
				!v.OutOfEmployment && !v.NoPunch && v.Mark == nil &&
				absentFrom != "" && date >= absentFrom && (emp.RetiredOn == "" || date <= emp.RetiredOn)
		}
		if v.Absent {
			sum.AbsentDays++
		}
		if v.Unconfirmed {
			sum.UnconfirmedDays++
		}
		md.days = append(md.days, v)
		md.plans = append(md.plans, plan)
	}
	// 清算期間・対象期間の精算で数えた時間外を、この月の時間外に足す（日ごとの記録には入れない）
	if md.settlements, err = loadSettlements(ctx, q, emp.ID, p.Label); err != nil {
		return nil, err
	}
	book, err := e.patterns()
	if err != nil {
		return nil, err
	}
	if err := refreshLeaveMinutes(ctx, q, md.settlements, emp.ID, standardDayOf(md.plans, book)); err != nil {
		return nil, err
	}
	for _, pl := range md.plans {
		if pl.WorkSystem != WorkSystemVariableYear {
			continue
		}
		if v := book.byID[pl.VersionID]; v != nil && v.vari.longYear() {
			md.longYear = true
		}
	}
	for _, s := range md.settlements {
		md.system = s.System
		if calc {
			sum.OvertimeMinutes += s.OverMinutes
			sum.SettlementOverMinutes += s.OverMinutes
			sum.ShortMinutes += s.ShortMinutes
		}
	}
	if l, _ := e.book.For(p.To); sum.OvertimeMinutes > l.Over60Threshold {
		sum.Over60Minutes = sum.OvertimeMinutes - l.Over60Threshold
	}
	// 締めた月は、締めたときの集計を使う（あとで勤務の型・カレンダーを変えても変わらない）。
	// 未対応の労働時間制で締めた月の写しは、時間の区分を計算せず 0 にしたもの。締めた記録（打刻・時間）は変わらないため、
	// 通常の労働時間制に選び直したあとは、その記録の値を示す（worksystem.go）
	switch {
	case snap != nil && ms.UnsupportedSystem == "":
		md.summary = snap.Summary
	case legacyClosed && ms.UnsupportedSystem == "":
		if old, err := monthRowSummary(ctx, q, emp.ID, p.Label); err != nil {
			return nil, err
		} else if old != nil {
			sum.WorkDays, sum.WorkMinutes, sum.OvertimeMinutes, sum.Over60Minutes = old.WorkDays, old.WorkMinutes, old.OvertimeMinutes, old.Over60Minutes
			sum.HolidayMinutes, sum.NightMinutes, sum.WithinExtraMinutes = old.HolidayMinutes, old.NightMinutes, old.WithinExtraMinutes
			sum.LateCount, sum.EarlyCount, sum.LeaveDaysMilli, sum.AbsentDays = old.LateCount, old.EarlyCount, old.LeaveDaysMilli, old.AbsentDays
		}
	}
	return md, nil
}

// longYearCaps は、対象期間が 3 か月を超える 1 年単位の変形労働時間制の 36 協定の限度時間
// （1 か月 42 時間・1 年 320 時間。労働基準法 第36条第4項。条文の本文を確認済み）。
func longYearCaps(l *legal.Labor, c LegalCaps) LegalCaps {
	c.AgreementMonth, c.AgreementYear = l.OvertimeMonthIrregular, l.OvertimeYearIrregular
	return c
}

type totals struct{ ot, hol int }

func periodTotals(ctx context.Context, q store.Queryer, employeeID int64, fromLabel, toLabel string) (map[string]totals, error) {
	out := map[string]totals{}
	if fromLabel > toLabel {
		return out, nil
	}
	rows, err := q.QueryContext(ctx, `
        SELECT period, COALESCE(SUM(overtime_minutes), 0), COALESCE(SUM(holiday_minutes), 0)
        FROM attendance_day WHERE employee_id = ? AND period >= ? AND period <= ?
        GROUP BY period`, employeeID, fromLabel, toLabel)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var p string
		var t totals
		if err := rows.Scan(&p, &t.ot, &t.hol); err != nil {
			_ = rows.Close()
			return nil, err
		}
		out[p] = t
	}
	_ = rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// 清算期間・対象期間の精算で数えた時間外も足す（日ごとの記録に入れていないため）
	extra, err := settlementOvertime(ctx, q, employeeID, fromLabel, toLabel)
	if err != nil {
		return nil, err
	}
	for p, n := range extra {
		t := out[p]
		t.ot += n
		out[p] = t
	}
	return out, nil
}

func monthText(label string) string {
	t, err := time.Parse("2006-01", label)
	if err != nil {
		return label
	}
	return fmt.Sprintf("%d年%d月", t.Year(), int(t.Month()))
}

// warnings は 36 協定と法令上の上限に照らした警告を返す。
//
// 会社の設定（協定の時間）が無いものは警告せず「未設定のため確認できません」とする。
func (s *Service) warnings(ctx context.Context, q store.Queryer, e *env, employeeID int64, p Period, md *monthData) ([]Warning, error) {
	sum := md.summary
	st := e.settings
	l, before := e.book.For(p.To)
	fm := legal.FormatMinutes
	ws := []Warning{}
	// 対象期間が 3 か月を超える 1 年単位の変形労働時間制では、36 協定の限度時間が
	// 1 か月 42 時間・1 年 320 時間になる（労働基準法 第36条第4項）
	caps := capsFor(l, st.IrregularSystem)
	if md.longYear {
		caps = longYearCaps(l, caps)
	}
	add := func(level, title, msg, basis string) {
		ws = append(ws, Warning{Level: level, Title: title, Message: msg, Basis: basis})
	}
	if before {
		add(LevelInfo, "法令ルールの適用開始日より前の月です",
			fmt.Sprintf("登録されている法令ルールは %s から適用するものです。この月の基準は参考としてご覧ください。", l.Set.EffectiveFrom), l.Set.Name)
	}
	// 未対応の労働時間制では時間外などを計算していないため、36 協定・法令の上限も確かめない
	// （通常の労働時間制の計算で「近づいています」「超えています」と出すと、誤った警告・誤った安心になる）
	if !e.calcSupported() {
		add(LevelUnsupported, "未対応の労働時間制のため、時間外・休日・深夜などを計算していません",
			calcStatus(st).Message, "")
		return ws, nil
	}
	ot, hol := sum.OvertimeMinutes, sum.HolidayMinutes
	if sum.Over60Minutes > 0 {
		add(LevelInfo, "月60時間を超える時間外労働があります",
			fmt.Sprintf("60時間を超えた時間外労働は %s です。この部分の割増賃金の率は %d%% 以上です。", fm(sum.Over60Minutes), l.PremiumOver60),
			l.Reference("premium_over60_percent"))
	}
	// (0) 対象期間が 3 か月を超える 1 年単位の変形労働時間制の限度時間（労働基準法 第36条第4項）。
	// 会社の 36 協定の設定にかかわらず、法令の限度として確かめる
	if md.longYear {
		ref := l.Reference("overtime_limit_month_irregular_minutes")
		if ref == "" {
			ref = "労働基準法 第36条第4項（" + l.Set.ConfirmedOn + " 確認）"
		}
		if ot > caps.AgreementMonth {
			add(LevelExceeded, fmt.Sprintf("1年単位の変形労働時間制（対象期間が3か月超）の限度時間（月%s）を超えています", fm(caps.AgreementMonth)),
				fmt.Sprintf("この月の時間外労働は %s です。対象期間が3か月を超える1年単位の変形労働時間制では、限度時間は1か月42時間・1年320時間です。ご確認ください。", fm(ot)), ref)
		}
		if st.AgreementMonthMinutes != nil && *st.AgreementMonthMinutes > caps.AgreementMonth {
			add(LevelCaution, "36協定の時間が、1年単位の変形労働時間制の限度時間を超えています",
				fmt.Sprintf("「勤怠の設定」の協定の時間（1か月）は %s ですが、対象期間が3か月を超える1年単位の変形労働時間制の限度時間は %s です。協定の内容をご確認ください。",
					fm(*st.AgreementMonthMinutes), fm(caps.AgreementMonth)), ref)
		}
	}
	if st.AgreementEnabled == nil {
		if ot > 0 || hol > 0 {
			add(LevelUnset, "36協定の内容が未設定のため、上限を確認できません",
				"「勤怠の設定」で36協定の内容を入力すると、上限に近づいたときにお知らせします。", "")
		}
		return ws, nil
	}
	if !*st.AgreementEnabled {
		if ot > 0 || hol > 0 {
			add(LevelCaution, "36協定を結んでいない設定です",
				fmt.Sprintf("この月は時間外労働が %s、休日労働が %s あります。時間外労働や休日労働をさせるには、36協定を結んで労働基準監督署へ届け出る必要があります。ご確認ください。", fm(ot), fm(hol)),
				"労働基準法 第36条第1項（"+l.Set.ConfirmedOn+" 確認）")
		}
		return ws, nil
	}
	warnAt := func(limit int) int { return limit * st.WarnPercent / 100 }
	const agreementRef = "会社の36協定（勤怠の設定）"

	// (1) 1 か月の時間外労働（協定の時間）
	if st.AgreementMonthMinutes != nil {
		lim := *st.AgreementMonthMinutes
		basis := agreementRef + "／" + l.Reference("overtime_limit_month_minutes")
		switch {
		case ot > lim && st.SpecialClause:
			add(LevelCaution, fmt.Sprintf("協定の時間（月%s）を超えています", fm(lim)),
				fmt.Sprintf("時間外労働は %s です。特別条項の範囲内か（時間と回数）をご確認ください。", fm(ot)), basis)
		case ot > lim:
			add(LevelExceeded, fmt.Sprintf("協定の時間（月%s）を超えています", fm(lim)),
				fmt.Sprintf("時間外労働は %s です（%s 超過）。ご確認ください。", fm(ot), fm(ot-lim)), basis)
		case ot > 0 && ot >= warnAt(lim):
			add(LevelCaution, fmt.Sprintf("協定の時間（月%s）に近づいています", fm(lim)),
				fmt.Sprintf("時間外労働は %s です（あと %s）。", fm(ot), fm(lim-ot)), basis)
		}
	}
	// (2) 特別条項の時間（1 か月・時間外労働と休日労働の合計）
	if st.SpecialClause && st.SpecialMonthMinutes != nil {
		lim, v := *st.SpecialMonthMinutes, ot+hol
		switch {
		case v > lim:
			add(LevelExceeded, fmt.Sprintf("特別条項の時間（月%s）を超えています", fm(lim)),
				fmt.Sprintf("時間外労働と休日労働の合計は %s です。ご確認ください。", fm(v)), agreementRef)
		case v > 0 && v >= warnAt(lim):
			add(LevelCaution, fmt.Sprintf("特別条項の時間（月%s）に近づいています", fm(lim)),
				fmt.Sprintf("時間外労働と休日労働の合計は %s です（あと %s）。", fm(v), fm(lim-v)), agreementRef)
		}
	}
	// (3) 1 か月の時間外労働と休日労働の合計（法令: この時間未満）
	{
		lim, v := l.SpecialMonth, ot+hol
		switch {
		case v >= lim:
			add(LevelExceeded, fmt.Sprintf("時間外労働と休日労働の合計が月%s以上です", fm(lim)),
				fmt.Sprintf("この月は %s です。法令では%s未満にする必要があります。ご確認ください。", fm(v), fm(lim)),
				l.Reference("special_limit_month_minutes"))
		case v > 0 && v >= warnAt(lim):
			add(LevelCaution, fmt.Sprintf("時間外労働と休日労働の合計が月%sに近づいています", fm(lim)),
				fmt.Sprintf("この月は %s です（法令では%s未満）。", fm(v), fm(lim)), l.Reference("special_limit_month_minutes"))
		}
	}
	// (4) 2〜6 か月の平均（法令: 1 か月あたりこの時間以内）
	prev, err := periodTotals(ctx, q, employeeID, shiftLabel(p.Label, -5), shiftLabel(p.Label, -1))
	if err != nil {
		return nil, err
	}
	acc, worstAvg, worstK, missing := ot+hol, 0, 0, false
	for k := 2; k <= 6; k++ {
		t, ok := prev[shiftLabel(p.Label, -(k-1))]
		if !ok {
			missing = true
		}
		acc += t.ot + t.hol
		if avg := acc / k; avg > worstAvg {
			worstAvg, worstK = avg, k
		}
	}
	if worstK > 0 {
		lim := l.SpecialAverage
		note := ""
		if missing {
			note = "（記録の無い月は0時間として計算しています）"
		}
		switch {
		case worstAvg > lim:
			add(LevelExceeded, fmt.Sprintf("%dか月の平均が%sを超えています", worstK, fm(lim)),
				fmt.Sprintf("時間外労働と休日労働の合計の、直近%dか月の平均は %s です%s。ご確認ください。", worstK, fm(worstAvg), note),
				l.Reference("special_average_minutes"))
		case worstAvg >= warnAt(lim):
			add(LevelCaution, fmt.Sprintf("%dか月の平均が%sに近づいています", worstK, fm(lim)),
				fmt.Sprintf("時間外労働と休日労働の合計の、直近%dか月の平均は %s です%s。", worstK, fm(worstAvg), note),
				l.Reference("special_average_minutes"))
		}
	}
	// (5) 1 年の時間外労働と、(6) 協定の時間を超えた月の回数
	ys := agreementYearStart(p.Label, st.AgreementStartMonth)
	yearTotals, err := periodTotals(ctx, q, employeeID, ys, shiftLabel(p.Label, -1))
	if err != nil {
		return nil, err
	}
	yearOT, overMonths := ot, 0
	if st.AgreementMonthMinutes != nil && ot > *st.AgreementMonthMinutes {
		overMonths++
	}
	for _, t := range yearTotals {
		yearOT += t.ot
		if st.AgreementMonthMinutes != nil && t.ot > *st.AgreementMonthMinutes {
			overMonths++
		}
	}
	yearLim, yearKey := 0, ""
	switch {
	case st.SpecialClause && st.SpecialYearMinutes != nil:
		yearLim, yearKey = *st.SpecialYearMinutes, "special_limit_year_minutes"
	case st.AgreementYearMinutes != nil:
		yearLim, yearKey = *st.AgreementYearMinutes, "overtime_limit_year_minutes"
	}
	if yearLim > 0 {
		basis := agreementRef + "／" + l.Reference(yearKey)
		switch {
		case yearOT > yearLim:
			add(LevelExceeded, fmt.Sprintf("協定の時間（年%s）を超えています", fm(yearLim)),
				fmt.Sprintf("%sからの時間外労働の合計は %s です。ご確認ください。", monthText(ys), fm(yearOT)), basis)
		case yearOT > 0 && yearOT >= warnAt(yearLim):
			add(LevelCaution, fmt.Sprintf("協定の時間（年%s）に近づいています", fm(yearLim)),
				fmt.Sprintf("%sからの時間外労働の合計は %s です（あと %s）。", monthText(ys), fm(yearOT), fm(yearLim-yearOT)), basis)
		}
	}
	if st.SpecialClause && st.SpecialMonths != nil && st.AgreementMonthMinutes != nil {
		n := *st.SpecialMonths
		basis := agreementRef + "／" + l.Reference("special_months_per_year")
		switch {
		case overMonths > n:
			add(LevelExceeded, fmt.Sprintf("協定の時間を超えた月が年%d回を超えています", n),
				fmt.Sprintf("%sからの1年で、協定の時間（月%s）を超えた月は %d 回です。ご確認ください。", monthText(ys), fm(*st.AgreementMonthMinutes), overMonths), basis)
		case overMonths == n && n > 0:
			add(LevelCaution, fmt.Sprintf("協定の時間を超えられる回数（年%d回）に達しています", n),
				fmt.Sprintf("%sからの1年で、協定の時間（月%s）を超えた月は %d 回です。", monthText(ys), fm(*st.AgreementMonthMinutes), overMonths), basis)
		}
	}
	return ws, nil
}

type monthStatus struct {
	ID                  int64
	Status              string
	ClosedAt            string
	ClosedBy            string
	ReopenReason        string
	CloseCount          int
	OverrideReason      string
	PayrollExportedAt   string
	PayrollExportedBy   string
	PayrollResendNeeded bool
	// 会計へ渡した印と、渡し直しの要否（給与と同じ形）
	AccountingExportedAt   string
	AccountingExportedBy   string
	AccountingResendNeeded bool
	// UnsupportedSystem は、未対応の労働時間制のまま締めたときのその制度（空なら通常の労働時間制で締めた）
	UnsupportedSystem string
}

// closedBefore は、前に締めたことがある（締め済み・締めを解除した）月か。
func (m monthStatus) closedBefore() bool {
	return m.CloseCount > 0 || m.Status == "reopened" || m.Status == "closed"
}

func loadMonthStatus(ctx context.Context, q store.Queryer, employeeID int64, period string) (monthStatus, error) {
	var m monthStatus
	var resend, accResend int
	err := q.QueryRowContext(ctx, `
        SELECT m.id, m.status, COALESCE(m.closed_at, ''), COALESCE(u.display_name, ''), m.reopen_reason, m.close_count,
               m.override_reason, COALESCE(m.payroll_exported_at, ''), COALESCE(pu.display_name, ''), m.payroll_resend_needed,
               COALESCE(m.accounting_exported_at, ''), COALESCE(au.display_name, ''), m.accounting_resend_needed,
               COALESCE(m.unsupported_system, '')
        FROM attendance_month m
        LEFT JOIN app_user u ON u.id = m.closed_by
        LEFT JOIN app_user pu ON pu.id = m.payroll_exported_by
        LEFT JOIN app_user au ON au.id = m.accounting_exported_by
        WHERE m.employee_id = ? AND m.period = ?`, employeeID, period).
		Scan(&m.ID, &m.Status, &m.ClosedAt, &m.ClosedBy, &m.ReopenReason, &m.CloseCount, &m.OverrideReason,
			&m.PayrollExportedAt, &m.PayrollExportedBy, &resend,
			&m.AccountingExportedAt, &m.AccountingExportedBy, &accResend, &m.UnsupportedSystem)
	if errors.Is(err, sql.ErrNoRows) {
		return monthStatus{Status: "open"}, nil
	}
	m.PayrollResendNeeded, m.AccountingResendNeeded = resend == 1, accResend == 1
	return m, err
}

// Month は 1 人・1 か月の勤務表を返す。label が空なら今日を含む月。
func (s *Service) Month(ctx context.Context, employeeID int64, label string) (*MonthView, error) {
	q := s.db.Read()
	emp, err := loadEmployee(ctx, q, employeeID)
	if err != nil {
		return nil, err
	}
	e, err := newEnv(ctx, q, nil)
	if err != nil {
		return nil, err
	}
	if label == "" {
		label = e.period(s.today()).Label
	}
	// 日付（YYYY-MM-DD）で指定されたときは、その日を含む月を開く（締日が月末でない会社のため）
	if len(label) == 10 {
		if _, ok := parseDate(label); ok {
			label = e.period(label).Label
		}
	}
	p, err := PeriodByLabel(label, e.settings.ClosingDay)
	if err != nil {
		return nil, err
	}
	md, err := s.buildMonth(ctx, q, e, emp, p)
	if err != nil {
		return nil, err
	}
	ws, err := s.warnings(ctx, q, e, emp.ID, p, md)
	if err != nil {
		return nil, err
	}
	ms := md.status
	corr, err := loadCorrections(ctx, q, emp.ID, p.From, p.To)
	if err != nil {
		return nil, err
	}
	b, err := e.patterns()
	if err != nil {
		return nil, err
	}
	pendingDays := 0
	if ms.Status != "closed" {
		if pendingDays, err = e.pendingCount(ctx, *emp, p, s.today()); err != nil {
			return nil, err
		}
	}
	l, _ := e.book.For(p.To)
	return &MonthView{
		Employee: *emp, Period: p, Title: PeriodTitle(p),
		Prev: shiftLabel(p.Label, -1), Next: shiftLabel(p.Label, 1), Today: s.today(),
		Status: ms.Status, ClosedAt: ms.ClosedAt, ClosedBy: ms.ClosedBy, ReopenReason: ms.ReopenReason,
		Days: md.days, Summary: md.summary, Warnings: ws, Corrections: corr,
		Legal:            LegalRef{Name: l.Set.Name, EffectiveFrom: l.Set.EffectiveFrom, ConfirmedOn: l.Set.ConfirmedOn, SourceURL: l.Set.SourceURL},
		ApprovalRequired: s.ApprovalRequired(ctx),
		Disclaimer:       Disclaimer,
		Calculation:      calcStatus(e.settings),
		Patterns:         segmentsOf(md.plans, b),
		Settlements:      md.settlements,
		SystemNotices:    systemNotices(md, b, e.settings.Special44h),
		PendingDays:      pendingDays,
		CloseCount:       ms.CloseCount, PayrollExportedAt: ms.PayrollExportedAt, PayrollResendNeeded: ms.PayrollResendNeeded,
		AccountingExportedAt: ms.AccountingExportedAt, AccountingResendNeeded: ms.AccountingResendNeeded,
		RoundingNotes:   roundingNotes(md.plans),
		UnconfirmedNote: UnconfirmedNote,
	}, nil
}

// roundingNotes は、この月に使った勤務の型の丸めについて知らせること（重ねて出さない）。
func roundingNotes(plans []DayPlan) []string {
	out := []string{}
	seen := map[string]bool{}
	for _, p := range plans {
		for _, n := range roundingWarnings(p.Round) {
			if !seen[n] {
				seen[n] = true
				out = append(out, n)
			}
		}
	}
	return out
}

// ---------------------------------------------------------------------------
// 部署・全社の一覧
// ---------------------------------------------------------------------------

// listEmployees は見てよい範囲の社員のうち、期間中に在籍していた人を返す。
func listEmployees(ctx context.Context, q store.Queryer, vis rbac.Visibility, p Period) ([]EmployeeRef, error) {
	clause, args := vis.DepartmentFilter("e.department_id", "e.id")
	rows, err := q.QueryContext(ctx, `
        SELECT `+employeeColumns+`
        FROM employee e LEFT JOIN department d ON d.id = e.department_id
        WHERE e.deleted_at IS NULL
          AND (e.status <> 'retired' OR COALESCE(e.retired_on, '') >= ?)
          AND (COALESCE(e.hired_on, '') = '' OR e.hired_on <= ?)
          AND `+clause+`
        ORDER BY COALESCE(d.sort_order, 999999), COALESCE(d.name, ''), e.employee_no, e.id`,
		append([]any{p.From, p.To}, args...)...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []EmployeeRef
	for rows.Next() {
		emp, err := scanEmployee(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, emp)
	}
	return out, rows.Err()
}

// TeamRow は一覧の 1 人分。
type TeamRow struct {
	Employee      EmployeeRef  `json:"employee"`
	TodayState    string       `json:"today_state"`
	TodayLabel    string       `json:"today_label"`
	ClockIn       string       `json:"clock_in"`
	ClockOut      string       `json:"clock_out"`
	Summary       MonthSummary `json:"summary"`
	WarningLevel  string       `json:"warning_level"`
	WarningTitles []string     `json:"warning_titles"`
	Status        string       `json:"status"`
}

// TeamView は部署・全社の勤怠の一覧。
type TeamView struct {
	Period     Period    `json:"period"`
	Title      string    `json:"title"`
	Prev       string    `json:"prev"`
	Next       string    `json:"next"`
	IsCurrent  bool      `json:"is_current"`
	Rows       []TeamRow `json:"rows"`
	Disclaimer string    `json:"disclaimer"`
	// Calculation は時間外などを計算しているか。false なら各行の集計の時間の区分は 0（計算していない）
	Calculation CalcStatus `json:"calculation"`
}

// Team は見てよい範囲の社員の、今日の状態と月の集計を返す。締めた月は締めたときの集計。
func (s *Service) Team(ctx context.Context, vis rbac.Visibility, label string) (*TeamView, error) {
	q := s.db.Read()
	e, err := newEnv(ctx, q, nil)
	if err != nil {
		return nil, err
	}
	current := e.period(s.today()).Label
	if label == "" {
		label = current
	}
	p, err := PeriodByLabel(label, e.settings.ClosingDay)
	if err != nil {
		return nil, err
	}
	emps, err := listEmployees(ctx, q, vis, p)
	if err != nil {
		return nil, err
	}
	v := &TeamView{Period: p, Title: PeriodTitle(p), Prev: shiftLabel(label, -1), Next: shiftLabel(label, 1),
		IsCurrent: label == current, Rows: []TeamRow{}, Disclaimer: Disclaimer, Calculation: calcStatus(e.settings)}
	now := s.now()
	for i := range emps {
		emp := &emps[i]
		md, err := s.buildMonth(ctx, q, e, emp, p)
		if err != nil {
			return nil, err
		}
		ws, err := s.warnings(ctx, q, e, emp.ID, p, md)
		if err != nil {
			return nil, err
		}
		row := TeamRow{Employee: *emp, Summary: md.summary, WarningLevel: MaxLevel(ws), WarningTitles: []string{}, Status: md.status.Status}
		for _, w := range ws {
			if w.Level == LevelExceeded || w.Level == LevelCaution {
				row.WarningTitles = append(row.WarningTitles, w.Title)
			}
		}
		if v.IsCurrent {
			ts, err := todayStatus(ctx, q, emp, now)
			if err != nil {
				return nil, err
			}
			row.TodayState, row.TodayLabel, row.ClockIn, row.ClockOut = ts.State, ts.StateLabel, ts.ClockIn, ts.ClockOut
		}
		v.Rows = append(v.Rows, row)
	}
	return v, nil
}
