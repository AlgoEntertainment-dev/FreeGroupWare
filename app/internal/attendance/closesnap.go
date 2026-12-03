package attendance

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"gyomu/app/internal/store"
)

// ---------------------------------------------------------------------------
// 締めの写し・締め直しの差・締めの記録
// ---------------------------------------------------------------------------
//
// 締めるたびに、その月の集計と日ごとの値・記録の無い日の所定を attendance_close_event に写す（追記だけ）。
// 締めた月の勤務表は、この写しで当時を再現する（あとで勤務の型・カレンダーを変えても、記録の無い日の区分・集計は変わらない）。
// 締め直しでは、前の写しと、いまの計算の差を示して残す。

// snapDay は締めたときの 1 日の写し。
type snapDay struct {
	Date            string `json:"d"`
	DayType         string `json:"t"`
	HolidayName     string `json:"h,omitempty"`
	Absent          bool   `json:"a,omitempty"`
	OutOfEmployment bool   `json:"o,omitempty"`
	HasRecord       bool   `json:"r,omitempty"`
	// Unconfirmed は締めたときに「未確認」だった日（通常は締められないため、ふつうは無い）
	Unconfirmed bool `json:"u,omitempty"`
	// MarkKind は未確認の日を片づけた印（absent / confirmed / alternative）
	MarkKind string `json:"mk,omitempty"`
	// Plan は記録の無い日の所定（記録のある日の所定は attendance_day.basis_json）
	Plan        *DayPlan `json:"p,omitempty"`
	ClockIn     string   `json:"in,omitempty"`
	ClockOut    string   `json:"out,omitempty"`
	Break       int      `json:"b,omitempty"`
	Work        int      `json:"w,omitempty"`
	Overtime    int      `json:"ot,omitempty"`
	WithinExtra int      `json:"we,omitempty"`
	Holiday     int      `json:"hol,omitempty"`
	Night       int      `json:"n,omitempty"`
	Late        int      `json:"late,omitempty"`
	Early       int      `json:"early,omitempty"`
	LeaveMilli  int      `json:"l,omitempty"`
}

// closeSnapshot は最新の締め（締め直し）の写し。
type closeSnapshot struct {
	EventID int64
	Seq     int
	Summary MonthSummary
	Days    map[string]snapDay
	HasDays bool
}

// latestCloseSnapshot は社員のその月の最新の締めの写し（締めの記録が無ければ nil。この機能の前に締めた月）。
func latestCloseSnapshot(ctx context.Context, q store.Queryer, employeeID int64, period string) (*closeSnapshot, error) {
	var (
		s                 closeSnapshot
		summary, daysJSON string
	)
	err := q.QueryRowContext(ctx, `
        SELECT id, seq, summary_json, days_json FROM attendance_close_event
        WHERE employee_id = ? AND period = ? AND kind IN ('close', 'reclose')
        ORDER BY id DESC LIMIT 1`, employeeID, period).Scan(&s.EventID, &s.Seq, &summary, &daysJSON)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal([]byte(summary), &s.Summary); err != nil {
		return nil, fmt.Errorf("締めの写しを読めません: %w", err)
	}
	s.Days = map[string]snapDay{}
	if daysJSON != "" {
		var days []snapDay
		if err := json.Unmarshal([]byte(daysJSON), &days); err != nil {
			return nil, fmt.Errorf("締めの写し（日ごと）を読めません: %w", err)
		}
		for _, d := range days {
			s.Days[d.Date] = d
		}
		s.HasDays = len(days) > 0
	}
	return &s, nil
}

// legacyKnown は、この機能の前に締めた月の attendance_month に写してある集計の項目。
var legacyKnown = map[string]bool{"work_days": true, "work_minutes": true, "overtime_minutes": true, "over60_minutes": true,
	"holiday_minutes": true, "night_minutes": true, "within_extra_minutes": true, "late_count": true, "early_count": true,
	"leave_days_milli": true, "absent_days": true}

// monthRowSummary は attendance_month に写した集計（この機能の前に締めた月の、締めたときの値）。
func monthRowSummary(ctx context.Context, q store.Queryer, employeeID int64, period string) (*MonthSummary, error) {
	var s MonthSummary
	err := q.QueryRowContext(ctx, `
        SELECT work_days, work_minutes, overtime_minutes, over60_minutes, holiday_minutes, night_minutes,
               within_extra_minutes, late_count, early_count, leave_days_milli, absent_days
        FROM attendance_month WHERE employee_id = ? AND period = ?`, employeeID, period).
		Scan(&s.WorkDays, &s.WorkMinutes, &s.OvertimeMinutes, &s.Over60Minutes, &s.HolidayMinutes, &s.NightMinutes,
			&s.WithinExtraMinutes, &s.LateCount, &s.EarlyCount, &s.LeaveDaysMilli, &s.AbsentDays)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return &s, err
}

// snapshotDays は勤務表の日ごとの値を写しにする。
func snapshotDays(md *monthData) []snapDay {
	out := make([]snapDay, 0, len(md.days))
	for i, d := range md.days {
		sd := snapDay{Date: d.Date, DayType: d.DayType, HolidayName: d.HolidayName, Absent: d.Absent,
			OutOfEmployment: d.OutOfEmployment, HasRecord: d.HasRecord, Unconfirmed: d.Unconfirmed,
			ClockIn: d.ClockIn, ClockOut: d.ClockOut}
		if d.Mark != nil {
			sd.MarkKind = d.Mark.Kind
		}
		if d.HasRecord {
			sd.Break, sd.Work, sd.Overtime, sd.WithinExtra = d.BreakMinutes, d.WorkMinutes, d.OvertimeMinutes, d.WithinExtraMinutes
			sd.Holiday, sd.Night, sd.Late, sd.Early = d.HolidayMinutes, d.NightMinutes, d.LateMinutes, d.EarlyMinutes
		} else if i < len(md.plans) {
			p := md.plans[i]
			sd.Plan = &p
		}
		for _, l := range d.Leave {
			if l.Status == "approved" {
				sd.LeaveMilli += l.DaysMilli
			}
		}
		out = append(out, sd)
	}
	return out
}

// FieldChange は締め直しの差 1 項目。時間は分・日数は日・休暇は 1000 = 1 日。Unit が text なら文字の差。
type FieldChange struct {
	Key        string `json:"key"`
	Label      string `json:"label"`
	Unit       string `json:"unit"`
	Before     int    `json:"before"`
	After      int    `json:"after"`
	BeforeText string `json:"before_text,omitempty"`
	AfterText  string `json:"after_text,omitempty"`
}

// DayChange は締め直しで値が変わった日。
type DayChange struct {
	Date     string        `json:"date"`
	DateText string        `json:"date_text"`
	Changes  []FieldChange `json:"changes"`
}

// MonthDiff は、前の締めと、いまの計算の差。
type MonthDiff struct {
	Summary []FieldChange `json:"summary"`
	Days    []DayChange   `json:"days"`
	// DaysKnown は前の締めの日ごとの写しがあったか（この機能の前に締めた月は、集計の差だけを示す）
	DaysKnown bool `json:"days_known"`
}

// Empty は差が無いか。
func (d MonthDiff) Empty() bool { return len(d.Summary) == 0 && len(d.Days) == 0 }

var summaryFields = []struct {
	key, label, unit string
	get              func(MonthSummary) int
}{
	{"work_days", "出勤日数", "days", func(s MonthSummary) int { return s.WorkDays }},
	{"scheduled_days", "所定の出勤日数", "days", func(s MonthSummary) int { return s.ScheduledDays }},
	{"holiday_work_days", "休日出勤日数", "days", func(s MonthSummary) int { return s.HolidayWorkDays }},
	{"work_minutes", "労働時間", "minutes", func(s MonthSummary) int { return s.WorkMinutes }},
	{"scheduled_minutes", "所定労働時間", "minutes", func(s MonthSummary) int { return s.ScheduledMinutes }},
	{"overtime_minutes", "時間外", "minutes", func(s MonthSummary) int { return s.OvertimeMinutes }},
	{"over60_minutes", "うち月60時間を超えた分", "minutes", func(s MonthSummary) int { return s.Over60Minutes }},
	{"within_extra_minutes", "法定内残業", "minutes", func(s MonthSummary) int { return s.WithinExtraMinutes }},
	{"holiday_minutes", "休日労働", "minutes", func(s MonthSummary) int { return s.HolidayMinutes }},
	{"night_minutes", "深夜", "minutes", func(s MonthSummary) int { return s.NightMinutes }},
	{"late_count", "遅刻の回数", "count", func(s MonthSummary) int { return s.LateCount }},
	{"early_count", "早退の回数", "count", func(s MonthSummary) int { return s.EarlyCount }},
	{"leave_days_milli", "休暇の日数", "milli", func(s MonthSummary) int { return s.LeaveDaysMilli }},
	{"absent_days", "欠勤の日数", "days", func(s MonthSummary) int { return s.AbsentDays }},
	{"unconfirmed_days", "未確認の日数", "days", func(s MonthSummary) int { return s.UnconfirmedDays }},
}

// diffSummary は集計の差（known が nil ならすべての項目、そうでなければ known の項目だけ比べる）。
func diffSummary(before, after MonthSummary, known map[string]bool) []FieldChange {
	out := []FieldChange{}
	for _, f := range summaryFields {
		if known != nil && !known[f.key] {
			continue
		}
		if b, a := f.get(before), f.get(after); b != a {
			out = append(out, FieldChange{Key: f.key, Label: f.label, Unit: f.unit, Before: b, After: a})
		}
	}
	return out
}

func absentText(d snapDay) string {
	switch {
	case d.OutOfEmployment:
		return "在籍外"
	case d.MarkKind != "":
		return dayMarkLabels[d.MarkKind]
	case d.Absent:
		return "欠勤"
	case d.Unconfirmed:
		return "未確認"
	case d.HasRecord:
		return "記録あり"
	}
	return "—"
}

// diffDays は日ごとの差。
func diffDays(before map[string]snapDay, after []snapDay) []DayChange {
	out := []DayChange{}
	for _, a := range after {
		b, ok := before[a.Date]
		if !ok {
			continue
		}
		var ch []FieldChange
		text := func(key, label, bv, av string) {
			if bv != av {
				ch = append(ch, FieldChange{Key: key, Label: label, Unit: "text", BeforeText: bv, AfterText: av})
			}
		}
		num := func(key, label, unit string, bv, av int) {
			if bv != av {
				ch = append(ch, FieldChange{Key: key, Label: label, Unit: unit, Before: bv, After: av})
			}
		}
		text("day_type", "日の区分", DayTypeLabel(b.DayType), DayTypeLabel(a.DayType))
		text("record", "記録", absentText(b), absentText(a))
		text("clock_in", "出勤", b.ClockIn, a.ClockIn)
		text("clock_out", "退勤", b.ClockOut, a.ClockOut)
		num("break_minutes", "休憩", "minutes", b.Break, a.Break)
		num("work_minutes", "労働時間", "minutes", b.Work, a.Work)
		num("overtime_minutes", "時間外", "minutes", b.Overtime, a.Overtime)
		num("within_extra_minutes", "法定内残業", "minutes", b.WithinExtra, a.WithinExtra)
		num("holiday_minutes", "休日労働", "minutes", b.Holiday, a.Holiday)
		num("night_minutes", "深夜", "minutes", b.Night, a.Night)
		num("late_minutes", "遅刻", "minutes", b.Late, a.Late)
		num("early_minutes", "早退", "minutes", b.Early, a.Early)
		num("leave_days_milli", "休暇", "milli", b.LeaveMilli, a.LeaveMilli)
		if len(ch) > 0 {
			out = append(out, DayChange{Date: a.Date, DateText: jpDate(a.Date), Changes: ch})
		}
	}
	return out
}

// diffAgainstLastClose は、前の締め（無ければ attendance_month の写し）と、いまの勤務表の差を返す。
// 前に締めたことが無ければ nil。
func diffAgainstLastClose(ctx context.Context, q store.Queryer, employeeID int64, period string, md *monthData) (*MonthDiff, *MonthSummary, error) {
	snap, err := latestCloseSnapshot(ctx, q, employeeID, period)
	if err != nil {
		return nil, nil, err
	}
	if snap != nil {
		d := MonthDiff{Summary: diffSummary(snap.Summary, md.summary, nil), Days: []DayChange{}, DaysKnown: snap.HasDays}
		if snap.HasDays {
			d.Days = diffDays(snap.Days, snapshotDays(md))
		}
		before := snap.Summary
		return &d, &before, nil
	}
	legacy, err := monthRowSummary(ctx, q, employeeID, period)
	if err != nil || legacy == nil {
		return nil, nil, err
	}
	d := MonthDiff{Summary: diffSummary(*legacy, md.summary, legacyKnown), Days: []DayChange{}}
	return &d, legacy, nil
}

// CloseEvent は締めの記録 1 件（締め・締め直し・締めの解除・給与計算へ渡した印）。
type CloseEvent struct {
	ID                    int64      `json:"id"`
	Kind                  string     `json:"kind"`
	KindLabel             string     `json:"kind_label"`
	Seq                   int        `json:"seq"`
	Reason                string     `json:"reason"`
	OverrideReason        string     `json:"override_reason"`
	PayrollExportedBefore bool       `json:"payroll_exported_before"`
	ResendNeeded          bool       `json:"resend_needed"`
	Diff                  *MonthDiff `json:"diff,omitempty"`
	ActorName             string     `json:"actor_name"`
	CreatedAt             string     `json:"created_at"`
}

var closeEventLabels = map[string]string{"close": "締め", "reclose": "締め直し", "reopen": "締めの解除",
	"payroll_export": "給与計算へ渡した", "accounting_export": "会計へ渡した"}

func closeEvents(ctx context.Context, q store.Queryer, employeeID int64, period string) ([]CloseEvent, error) {
	rows, err := q.QueryContext(ctx, `
        SELECT c.id, c.kind, c.seq, c.reason, c.override_reason, c.payroll_exported_before, c.resend_needed,
               c.diff_json, COALESCE(u.display_name, ''), c.created_at
        FROM attendance_close_event c LEFT JOIN app_user u ON u.id = c.actor_user_id
        WHERE c.employee_id = ? AND c.period = ? ORDER BY c.id`, employeeID, period)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []CloseEvent{}
	for rows.Next() {
		var ev CloseEvent
		var exported, resend int
		var diff string
		if err := rows.Scan(&ev.ID, &ev.Kind, &ev.Seq, &ev.Reason, &ev.OverrideReason, &exported, &resend, &diff,
			&ev.ActorName, &ev.CreatedAt); err != nil {
			return nil, err
		}
		ev.KindLabel, ev.PayrollExportedBefore, ev.ResendNeeded = closeEventLabels[ev.Kind], exported == 1, resend == 1
		if diff != "" {
			var d MonthDiff
			if json.Unmarshal([]byte(diff), &d) == nil {
				ev.Diff = &d
			}
		}
		out = append(out, ev)
	}
	return out, rows.Err()
}
