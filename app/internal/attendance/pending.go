package attendance

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"strings"

	"gyomu/app/internal/audit"
	"gyomu/app/internal/biz"
	"gyomu/app/internal/rbac"
	"gyomu/app/internal/store"
)

// ---------------------------------------------------------------------------
// 設定の変更が反映されていない日
// ---------------------------------------------------------------------------
//
// 勤務の型・版・割り当て・シフト・会社カレンダー・会社の設定を変えても、記録のある過去の日の計算は黙って変えない。
// 「いまの設定で計算し直すと値が変わる日」を一覧にして、変わる前と後を見せ、管理者が反映する（操作履歴に残す）。
// 締めた月の日は対象にしない（締めた月は当時の設定のまま。DB の trigger でも変えられない）。
// これからの日と、記録の無い日（欠勤・休暇・所定の日数）は、いまの設定で数える（締めた月は締めたときの写し）。

// PendingValues は 1 日の計算の値（分）と、その日の所定。
type PendingValues struct {
	DayType      string `json:"day_type"`
	DayTypeLabel string `json:"day_type_label"`
	Schedule     string `json:"schedule"`
	Source       string `json:"source"`
	Break        int    `json:"break_minutes"`
	Work         int    `json:"work_minutes"`
	Overtime     int    `json:"overtime_minutes"`
	WithinExtra  int    `json:"within_extra_minutes"`
	Holiday      int    `json:"holiday_minutes"`
	Night        int    `json:"night_minutes"`
	Late         int    `json:"late_minutes"`
	Early        int    `json:"early_minutes"`
}

// PendingDay は、いまの設定で計算し直すと値が変わる日。
type PendingDay struct {
	Employee EmployeeRef   `json:"employee"`
	Date     string        `json:"date"`
	DateText string        `json:"date_text"`
	Period   string        `json:"period"`
	ClockIn  string        `json:"clock_in"`
	ClockOut string        `json:"clock_out"`
	Before   PendingValues `json:"before"`
	After    PendingValues `json:"after"`
	// Changes は何が変わったか（勤務の型・日の区分・所定の時刻など）
	Changes []string `json:"changes"`
}

// PendingView は、設定の変更が反映されていない日の一覧。
type PendingView struct {
	Days      []PendingDay `json:"days"`
	Count     int          `json:"count"`
	Employees int          `json:"employees"`
	Today     string       `json:"today"`
}

// PendingInput は一覧・反映の条件。
type PendingInput struct {
	// EmployeeIDs が空なら、見てよい範囲の全員
	EmployeeIDs []int64
	// From・To が空なら、締めていない月の、記録のそろった日すべて（今日まで）
	From, To string
}

// PendingApplyResult は反映の結果。
type PendingApplyResult struct {
	Applied   int      `json:"applied"`
	Employees []string `json:"employees"`
	Message   string   `json:"message"`
}

// employeesInScope は見てよい範囲の社員（削除した人を除く）。ids を指定すれば、その中だけ。
func employeesInScope(ctx context.Context, q store.Queryer, vis rbac.Visibility, ids []int64) ([]EmployeeRef, error) {
	clause, args := vis.DepartmentFilter("e.department_id", "e.id")
	query := `SELECT ` + employeeColumns + `
        FROM employee e LEFT JOIN department d ON d.id = e.department_id
        WHERE e.deleted_at IS NULL AND ` + clause
	if len(ids) > 0 {
		ph := make([]string, len(ids))
		for i, id := range ids {
			ph[i] = "?"
			args = append(args, id)
		}
		query += ` AND e.id IN (` + strings.Join(ph, ",") + `)`
	}
	query += ` ORDER BY COALESCE(d.sort_order, 999999), COALESCE(d.name, ''), e.employee_no, e.id`
	rows, err := q.QueryContext(ctx, query, args...)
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

// openRange は、社員の、締めていない月で記録のそろった日の範囲（今日まで）を返す。
func openRange(ctx context.Context, q store.Queryer, employeeID int64, from, to, today string) (string, string, bool, error) {
	var first sql.NullString
	if err := q.QueryRowContext(ctx, `
        SELECT MIN(d.work_date) FROM attendance_day d
        WHERE d.employee_id = ? AND d.clock_in IS NOT NULL AND d.clock_out IS NOT NULL
          AND NOT EXISTS (SELECT 1 FROM attendance_month m
                          WHERE m.employee_id = d.employee_id AND m.period = d.period AND m.status = 'closed')`,
		employeeID).Scan(&first); err != nil {
		return "", "", false, err
	}
	if !first.Valid || first.String == "" {
		return "", "", false, nil
	}
	f, t := first.String, today
	if from != "" && from > f {
		f = from
	}
	if to != "" && to < t {
		t = to
	}
	return f, t, f <= t, nil
}

type simResult struct {
	row  dayRow
	plan DayPlan
	res  DayResult
}

// simulateFresh は社員の from〜to を含む週を、いまの設定で計算し直した結果を返す（保存しない）。
// 締めた月の日は、保存済みの値を週の積み上げに使い、結果には含めない（反映の recomputeFrom と同じ計算）。
func (e *env) simulateFresh(empID int64, from, to string) ([]simResult, error) {
	ws := weekStart(from, e.settings.WeekStart)
	we := addDays(weekStart(to, e.settings.WeekStart), 6)
	if err := e.ensureCalendar(ws, we); err != nil {
		return nil, err
	}
	if err := e.ensureShifts(empID, ws, we); err != nil {
		return nil, err
	}
	days, err := loadDays(e.ctx, e.q, empID, ws, we)
	if err != nil {
		return nil, err
	}
	punches, err := loadPunches(e.ctx, e.q, empID, ws, we)
	if err != nil {
		return nil, err
	}
	var out []simResult
	cumulative, week := 0, ""
	for _, d := range days {
		if w := weekStart(d.WorkDate, e.settings.WeekStart); w != week {
			week, cumulative = w, 0
		}
		closed, err := e.isClosed(empID, d.Period)
		if err != nil {
			return nil, err
		}
		if closed {
			if d.DayType != DayLegalHoliday {
				cumulative += d.Work - d.DailyOver
			}
			continue
		}
		plan, res, err := e.compute(d, punches[d.WorkDate], cumulative, true)
		if err != nil {
			return nil, err
		}
		cumulative += res.Contribution
		out = append(out, simResult{row: d, plan: plan, res: res})
	}
	return out, nil
}

func resultChanged(d dayRow, plan DayPlan, r DayResult) bool {
	return d.DayType != plan.DayType || d.Break != r.Break || d.Work != r.Work || d.Overtime != r.Overtime() ||
		d.DailyOver != r.DailyOver || d.WeeklyOver != r.WeeklyOver || d.WithinExtra != r.WithinExtra ||
		d.Holiday != r.Holiday || d.Night != r.Night || d.Late != r.Late || d.Early != r.Early
}

// displayChanged は「表示だけの丸め」だけが変わったか（値は変わらないが、勤務表の見え方が変わる）。
// 値が変わらないと反映されない仕組みのため、ここで拾って「設定の変更が反映されていない日」に並べる。
func displayChanged(old, now DayPlan) bool { return old.Round.Display != now.Round.Display }

// describePlanChange は、保存済みの元と、いまの設定の元の違いを文にする。
func describePlanChange(old, now DayPlan) []string {
	var out []string
	if old.VersionID != now.VersionID || old.PatternName != now.PatternName || old.Level != now.Level || old.ShiftID != now.ShiftID {
		out = append(out, "勤務の型: "+old.SourceText()+" → "+now.SourceText())
	}
	if old.DayType != now.DayType {
		out = append(out, "日の区分: "+DayTypeLabel(old.DayType)+" → "+DayTypeLabel(now.DayType))
	}
	if old.ScheduleText() != now.ScheduleText() && old.DayType == now.DayType {
		out = append(out, "所定: "+old.ScheduleText()+" → "+now.ScheduleText())
	}
	if old.Round.Payroll() != now.Round.Payroll() {
		out = append(out, "給与計算の丸め: "+roundPairText(old.Round.Payroll())+" → "+roundPairText(now.Round.Payroll()))
	}
	if old.Round.Display != now.Round.Display {
		out = append(out, "表示だけの丸め: "+roundPairText(old.Round.Display)+" → "+roundPairText(now.Round.Display)+
			"（労働時間の計算は変わりません）")
	}
	if len(out) == 0 {
		out = append(out, "同じ週のほかの日の変更、または会社の設定（週の起算・週44時間の特例）の変更による週の労働時間の積み上げ")
	}
	return out
}

func valuesOfRow(d dayRow, plan DayPlan) PendingValues {
	return PendingValues{DayType: d.DayType, DayTypeLabel: DayTypeLabel(d.DayType), Schedule: plan.ScheduleText(), Source: plan.SourceText(),
		Break: d.Break, Work: d.Work, Overtime: d.Overtime, WithinExtra: d.WithinExtra, Holiday: d.Holiday,
		Night: d.Night, Late: d.Late, Early: d.Early}
}

func valuesOfResult(plan DayPlan, r DayResult) PendingValues {
	return PendingValues{DayType: plan.DayType, DayTypeLabel: DayTypeLabel(plan.DayType), Schedule: plan.ScheduleText(),
		Source: plan.SourceText(), Break: r.Break, Work: r.Work, Overtime: r.Overtime(), WithinExtra: r.WithinExtra,
		Holiday: r.Holiday, Night: r.Night, Late: r.Late, Early: r.Early}
}

// pendingFor は社員の from〜to のうち、いまの設定で計算し直すと値が変わる日を返す。
func (e *env) pendingFor(emp EmployeeRef, from, to string) ([]PendingDay, error) {
	sims, err := e.simulateFresh(emp.ID, from, to)
	if err != nil {
		return nil, err
	}
	var out []PendingDay
	for _, s := range sims {
		d := s.row
		if d.WorkDate < from || d.WorkDate > to || d.ClockIn == "" || d.ClockOut == "" || s.res.Incomplete {
			continue
		}
		old, err := e.pinnedPlan(d)
		if err != nil {
			return nil, err
		}
		if !resultChanged(d, s.plan, s.res) && !displayChanged(old, s.plan) {
			continue
		}
		out = append(out, PendingDay{
			Employee: emp, Date: d.WorkDate, DateText: jpDate(d.WorkDate), Period: d.Period,
			ClockIn: clockText(d.ClockIn, d.WorkDate), ClockOut: clockText(d.ClockOut, d.WorkDate),
			Before: valuesOfRow(d, old), After: valuesOfResult(s.plan, s.res), Changes: describePlanChange(old, s.plan),
		})
	}
	return out, nil
}

// pendingCount は社員のその月の、設定の変更が反映されていない日の数（勤務表・締めの画面に出す）。
func (e *env) pendingCount(ctx context.Context, emp EmployeeRef, p Period, today string) (int, error) {
	from, to, ok, err := openRange(ctx, e.q, emp.ID, p.From, p.To, today)
	if err != nil || !ok {
		return 0, err
	}
	days, err := e.pendingFor(emp, from, to)
	return len(days), err
}

// Pending は、設定の変更が反映されていない日を、変わる前と後の値つきで返す（保存しない）。
func (s *Service) Pending(ctx context.Context, vis rbac.Visibility, in PendingInput) (*PendingView, error) {
	q := s.db.Read()
	e, err := newEnv(ctx, q, nil)
	if err != nil {
		return nil, err
	}
	emps, err := employeesInScope(ctx, q, vis, in.EmployeeIDs)
	if err != nil {
		return nil, err
	}
	today := s.today()
	v := &PendingView{Days: []PendingDay{}, Today: today}
	for _, emp := range emps {
		from, to, ok, err := openRange(ctx, q, emp.ID, in.From, in.To, today)
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}
		days, err := e.pendingFor(emp, from, to)
		if err != nil {
			return nil, err
		}
		if len(days) > 0 {
			v.Employees++
			v.Days = append(v.Days, days...)
		}
	}
	v.Count = len(v.Days)
	return v, nil
}

// ApplyPending は、設定の変更が反映されていない日を、いまの設定で計算し直して保存する。
//
// 変わる日を含む週を計算し直す（週の労働時間の積み上げのため）。締めた月の日は変えない。変えた日と前後の値は操作履歴に残す。
func (s *Service) ApplyPending(ctx context.Context, vis rbac.Visibility, in PendingInput, actor biz.Actor) (*PendingApplyResult, error) {
	res := &PendingApplyResult{Employees: []string{}}
	today := s.today()
	err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		e, err := newEnv(ctx, tx, tx)
		if err != nil {
			return err
		}
		emps, err := employeesInScope(ctx, tx, vis, in.EmployeeIDs)
		if err != nil {
			return err
		}
		for _, emp := range emps {
			from, to, ok, err := openRange(ctx, tx, emp.ID, in.From, in.To, today)
			if err != nil {
				return err
			}
			if !ok {
				continue
			}
			days, err := e.pendingFor(emp, from, to)
			if err != nil {
				return err
			}
			if len(days) == 0 {
				continue
			}
			weeks := map[string]bool{}
			for _, d := range days {
				weeks[weekStart(d.Date, e.settings.WeekStart)] = true
			}
			keys := make([]string, 0, len(weeks))
			for w := range weeks {
				keys = append(keys, w)
			}
			sort.Strings(keys)
			for _, ws := range keys {
				fresh := map[string]bool{}
				for i := 0; i < 7; i++ {
					fresh[addDays(ws, i)] = true
				}
				if err := e.recomputeFrom(emp.ID, ws, fresh); err != nil {
					return err
				}
			}
			res.Applied += len(days)
			res.Employees = append(res.Employees, emp.Name)
			dates := make([]string, len(days))
			for i, d := range days {
				dates[i] = jpDate(d.Date)
			}
			if err := audit.Write(ctx, tx, actor.Entry(audit.ActionUpdate, "attendance_recompute", emp.ID,
				fmt.Sprintf("%s さんの勤怠の %d 日を、いまの設定（勤務の型・シフト・会社カレンダーなど）で計算し直しました（%s）",
					emp.Name, len(days), strings.Join(dates, "、")),
				map[string]any{"employee_id": emp.ID, "days": days})); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if res.Applied == 0 {
		res.Message = "反映が必要な日はありませんでした。"
	} else {
		res.Message = fmt.Sprintf("%d 人・%d 日の勤怠を、いまの設定で計算し直しました。", len(res.Employees), res.Applied)
	}
	return res, nil
}
