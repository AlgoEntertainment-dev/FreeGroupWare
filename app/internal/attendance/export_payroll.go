package attendance

import (
	"context"
	"fmt"

	"gyomu/app/internal/rbac"
	"gyomu/app/internal/store"
)

// ---------------------------------------------------------------------------
// 給与ソフトへ渡す、締めた月の値
// ---------------------------------------------------------------------------
//
// 給与ソフト向けの CSV・API 連携（package integrations）が使う読み取り専用の口。
// ここは勤怠の中の値を「渡せる形」に直すだけで、締めの状態は変えない。
//
//   - 出せるのは締めた月だけ（status = closed）。締めていない月は Exportable = false と理由を返す
//   - 値は締めたときの写し（attendance_close_event）から作る。あとで勤務の型・カレンダーを変えても変わらない
//   - 締め直したあとで、まだ渡し直していない月は ResendNeeded が立つ（締めの記録が持っている）

// PayrollLeaveKind は、給与ソフトへ渡す休暇の内訳 1 件（1000 = 1 日）。
type PayrollLeaveKind struct {
	Code      string `json:"code"`
	Name      string `json:"name"`
	Paid      bool   `json:"paid"`
	DaysMilli int    `json:"days_milli"`
}

// PayrollMonth は、1 人・1 か月分の、給与ソフトへ渡す値。時間は分、日数は 1000 = 1 日。
//
// 項目の意味（利用者の依頼 §12 の出力候補に合わせる）
//   - ScheduledDays 所定労働日数 / WorkDays 出勤日数 / WorkMinutes 実労働時間
//   - WithinScheduledMinutes 所定内労働（実労働から法定内残業・法定外残業・法定休日労働を引いた分）
//   - WithinLegalOverMinutes 法定内残業 / OverMinutes 法定外残業 / NightMinutes 深夜
//   - LegalHolidayMinutes 法定休日労働 / HolidayMinutes 所定休日労働
//   - LateMinutes 遅刻 / EarlyMinutes 早退 / AbsentDays 欠勤
//   - PaidLeaveDaysMilli 有給 / SpecialLeaveDaysMilli 特別休暇
//   - DeductionMinutes 控除対象時間（遅刻 + 早退 + 欠勤の所定 + フレックスの不足時間）
type PayrollMonth struct {
	Employee    EmployeeRef `json:"employee"`
	Period      Period      `json:"period"`
	Title       string      `json:"title"`
	Status      string      `json:"status"`
	StatusLabel string      `json:"status_label"`
	// Exportable は、給与ソフトへ渡してよい月か（締めた月だけ）。Reason は渡せない理由
	Exportable bool   `json:"exportable"`
	Reason     string `json:"reason"`
	// Calculated は、時間の区分（時間外・深夜・休日）を計算しているか。
	// 未対応の労働時間制のまま締めた月は false（時間の区分は 0）
	Calculated          bool   `json:"calculated"`
	ClosedAt            string `json:"closed_at"`
	ClosedBy            string `json:"closed_by"`
	CloseCount          int    `json:"close_count"`
	PayrollExportedAt   string `json:"payroll_exported_at"`
	PayrollExportedBy   string `json:"payroll_exported_by"`
	PayrollResendNeeded bool   `json:"payroll_resend_needed"`

	ScheduledDays          int `json:"scheduled_days"`
	WorkDays               int `json:"work_days"`
	ScheduledWorkDays      int `json:"scheduled_work_days"`
	HolidayWorkDays        int `json:"holiday_work_days"`
	LegalHolidayWorkDays   int `json:"legal_holiday_work_days"`
	ScheduledMinutes       int `json:"scheduled_minutes"`
	WorkMinutes            int `json:"work_minutes"`
	WithinScheduledMinutes int `json:"within_scheduled_minutes"`
	WithinLegalOverMinutes int `json:"within_legal_over_minutes"`
	OverMinutes            int `json:"over_minutes"`
	Over60Minutes          int `json:"over60_minutes"`
	NightMinutes           int `json:"night_minutes"`
	LegalHolidayMinutes    int `json:"legal_holiday_minutes"`
	HolidayMinutes         int `json:"holiday_minutes"`
	LateMinutes            int `json:"late_minutes"`
	EarlyMinutes           int `json:"early_minutes"`
	LateDays               int `json:"late_days"`
	EarlyDays              int `json:"early_days"`
	AbsentDays             int `json:"absent_days"`
	ShortMinutes           int `json:"short_minutes"`
	DeductionMinutes       int `json:"deduction_minutes"`

	LeaveDaysMilli        int                `json:"leave_days_milli"`
	PaidLeaveDaysMilli    int                `json:"paid_leave_days_milli"`
	SpecialLeaveDaysMilli int                `json:"special_leave_days_milli"`
	UnpaidLeaveDaysMilli  int                `json:"unpaid_leave_days_milli"`
	Leaves                []PayrollLeaveKind `json:"leaves"`
}

// PayrollExport は、ある月の、見える範囲の全員分。
type PayrollExport struct {
	Period Period         `json:"period"`
	Title  string         `json:"title"`
	Rows   []PayrollMonth `json:"rows"`
	// Disclaimer は勤怠の画面と同じ説明
	Disclaimer string `json:"disclaimer"`
}

// Closed は、渡せる（締めた）行だけを返す。
func (e *PayrollExport) Closed() []PayrollMonth {
	out := make([]PayrollMonth, 0, len(e.Rows))
	for _, r := range e.Rows {
		if r.Exportable {
			out = append(out, r)
		}
	}
	return out
}

// PayrollMonths は、その月の、見える範囲の社員の、給与ソフトへ渡す値を返す（保存しない）。
//
// 締めていない月の行も「渡せない理由」つきで返す（画面で件数と理由を示すため）。
// employeeIDs を渡すと、その社員だけに絞る（範囲の外の社員は返さない）。
func (s *Service) PayrollMonths(ctx context.Context, vis rbac.Visibility, label string, employeeIDs []int64) (*PayrollExport, error) {
	q := s.db.Read()
	env, err := newEnv(ctx, q, nil)
	if err != nil {
		return nil, err
	}
	if label == "" {
		label = shiftLabel(env.period(s.today()).Label, -1)
	}
	p, err := PeriodByLabel(label, env.settings.ClosingDay)
	if err != nil {
		return nil, err
	}
	emps, err := listEmployees(ctx, q, vis, p)
	if err != nil {
		return nil, err
	}
	want := map[int64]bool{}
	for _, id := range employeeIDs {
		want[id] = true
	}
	out := &PayrollExport{Period: p, Title: PeriodTitle(p), Rows: []PayrollMonth{}, Disclaimer: Disclaimer}
	for i := range emps {
		emp := &emps[i]
		if len(want) > 0 && !want[emp.ID] {
			continue
		}
		row, err := s.payrollMonth(ctx, q, env, emp, p)
		if err != nil {
			return nil, err
		}
		out.Rows = append(out.Rows, *row)
	}
	return out, nil
}

func (s *Service) payrollMonth(ctx context.Context, q store.Queryer, e *env, emp *EmployeeRef, p Period) (*PayrollMonth, error) {
	md, err := s.buildMonth(ctx, q, e, emp, p)
	if err != nil {
		return nil, err
	}
	ms := md.status
	sum := md.summary
	row := &PayrollMonth{
		Employee: *emp, Period: p, Title: PeriodTitle(p),
		Status: ms.Status, StatusLabel: monthStatusLabels[ms.Status],
		Calculated:        ms.UnsupportedSystem == "" && calcStatus(e.settings).Supported,
		ClosedAt:          ms.ClosedAt,
		ClosedBy:          ms.ClosedBy,
		CloseCount:        ms.CloseCount,
		PayrollExportedAt: ms.PayrollExportedAt, PayrollExportedBy: ms.PayrollExportedBy,
		PayrollResendNeeded: ms.PayrollResendNeeded,

		ScheduledDays:    sum.ScheduledDays,
		WorkDays:         sum.WorkDays,
		HolidayWorkDays:  sum.HolidayWorkDays,
		ScheduledMinutes: sum.ScheduledMinutes,
		WorkMinutes:      sum.WorkMinutes,

		WithinLegalOverMinutes: sum.WithinExtraMinutes,
		OverMinutes:            sum.OvertimeMinutes,
		Over60Minutes:          sum.Over60Minutes,
		NightMinutes:           sum.NightMinutes,
		LegalHolidayMinutes:    sum.HolidayMinutes,
		AbsentDays:             sum.AbsentDays,
		ShortMinutes:           sum.ShortMinutes,
		LeaveDaysMilli:         sum.LeaveDaysMilli,
		Leaves:                 []PayrollLeaveKind{},
	}
	row.ScheduledWorkDays = sum.WorkDays - sum.HolidayWorkDays
	// 所定内労働 = 実労働 −（法定内残業 + 法定外残業 + 法定休日労働）。マイナスにはしない
	row.WithinScheduledMinutes = sum.WorkMinutes - sum.WithinExtraMinutes - sum.OvertimeMinutes - sum.HolidayMinutes
	if row.WithinScheduledMinutes < 0 {
		row.WithinScheduledMinutes = 0
	}
	// 日ごとの値（遅刻・早退の分と日数・所定休日の労働・欠勤の日の所定）は、締めたときの写しから数える
	absentScheduled := 0
	for i, d := range md.days {
		row.LateMinutes += d.LateMinutes
		row.EarlyMinutes += d.EarlyMinutes
		if d.LateMinutes > 0 {
			row.LateDays++
		}
		if d.EarlyMinutes > 0 {
			row.EarlyDays++
		}
		switch d.DayType {
		case DayHoliday:
			row.HolidayMinutes += d.WorkMinutes
		case DayLegalHoliday:
			if d.WorkMinutes > 0 {
				row.LegalHolidayWorkDays++
			}
		}
		if d.Absent {
			if d.ScheduledMinutes > 0 {
				absentScheduled += d.ScheduledMinutes
			} else if i < len(md.plans) {
				absentScheduled += md.plans[i].Scheduled
			}
		}
	}
	// 所定休日の出勤日数は、休日出勤の合計から法定休日の分を引く
	if row.HolidayWorkDays -= row.LegalHolidayWorkDays; row.HolidayWorkDays < 0 {
		row.HolidayWorkDays = 0
	}
	// 控除対象時間（給与から引く時間の候補）。会社が何を引くかは給与ソフト側で決めるため、
	// 本製品は「遅刻 + 早退 + 欠勤の日の所定 + フレックスの不足時間」を候補として渡す
	row.DeductionMinutes = row.LateMinutes + row.EarlyMinutes + absentScheduled + sum.ShortMinutes

	kinds, err := payrollLeaveKinds(ctx, q, emp.ID, p)
	if err != nil {
		return nil, err
	}
	row.Leaves = kinds
	for _, k := range kinds {
		switch {
		case k.Code == "annual":
			row.PaidLeaveDaysMilli += k.DaysMilli
		case k.Code == "special":
			row.SpecialLeaveDaysMilli += k.DaysMilli
		case k.Paid:
			row.PaidLeaveDaysMilli += k.DaysMilli
		default:
			row.UnpaidLeaveDaysMilli += k.DaysMilli
		}
	}

	switch {
	case ms.Status == "closed":
		row.Exportable = true
	case ms.Status == "reopened":
		row.Reason = "締めを解除したままです。もう一度締めてから渡してください。"
	default:
		row.Reason = fmt.Sprintf("%s はまだ締めていません。「勤怠の締め」で締めてから渡してください。", PeriodTitle(p))
	}
	return row, nil
}

// payrollLeaveKinds は、その期間の承認済みの休暇を、休暇の種類ごとに数える（1000 = 1 日）。
func payrollLeaveKinds(ctx context.Context, q store.Queryer, employeeID int64, p Period) ([]PayrollLeaveKind, error) {
	rows, err := q.QueryContext(ctx, `
        SELECT t.code, t.name, t.paid, COALESCE(SUM(d.days_milli), 0)
        FROM leave_request_day d
        JOIN leave_request r ON r.id = d.request_id
        JOIN leave_type t ON t.id = r.leave_type_id
        WHERE r.employee_id = ? AND d.day BETWEEN ? AND ? AND r.status = 'approved'
        GROUP BY t.id ORDER BY t.sort_order, t.id`, employeeID, p.From, p.To)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []PayrollLeaveKind{}
	for rows.Next() {
		var k PayrollLeaveKind
		var paid int
		if err := rows.Scan(&k.Code, &k.Name, &paid, &k.DaysMilli); err != nil {
			return nil, err
		}
		k.Paid = paid != 0
		out = append(out, k)
	}
	return out, rows.Err()
}
