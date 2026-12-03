package attendance

import (
	"context"

	"gyomu/app/internal/store"
)

// ほかの業務（休暇など）から使う勤怠の情報。

// EmployeeWorkdays は社員の from〜to のうち所定の出勤日（勤務の型・シフト・会社カレンダーによる）を返す。
// employeeID が 0 なら会社の標準の勤務の型で決める。休暇の申請の対象の日に使う（パートの出勤しない曜日は休暇にしない）。
func EmployeeWorkdays(ctx context.Context, q store.Queryer, employeeID int64, from, to string) ([]string, error) {
	e, err := newEnv(ctx, q, nil)
	if err != nil {
		return nil, err
	}
	if err := e.ensureCalendar(from, to); err != nil {
		return nil, err
	}
	if employeeID != 0 {
		if err := e.ensureShifts(employeeID, from, to); err != nil {
			return nil, err
		}
	}
	var out []string
	for d := from; d <= to; d = addDays(d, 1) {
		p, err := e.planFor(employeeID, d)
		if err != nil {
			return nil, err
		}
		if p.DayType == DayWorkday {
			out = append(out, d)
		}
	}
	return out, nil
}

// ClosedPeriod は、社員の dates のうち締め済みの月に入る日があれば、その月の表示名を返す（無ければ空）。
func ClosedPeriod(ctx context.Context, q store.Queryer, employeeID int64, dates []string) (string, error) {
	st, err := loadSettings(ctx, q)
	if err != nil {
		return "", err
	}
	seen := map[string]bool{}
	for _, d := range dates {
		p := PeriodOf(d, st.ClosingDay)
		if seen[p.Label] {
			continue
		}
		seen[p.Label] = true
		var n int
		if err := q.QueryRowContext(ctx, `
            SELECT COUNT(*) FROM attendance_month WHERE employee_id = ? AND period = ? AND status = 'closed'`,
			employeeID, p.Label).Scan(&n); err != nil {
			return "", err
		}
		if n > 0 {
			return PeriodTitle(p), nil
		}
	}
	return "", nil
}
