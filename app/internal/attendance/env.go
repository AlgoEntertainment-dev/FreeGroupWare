package attendance

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"gyomu/app/internal/legal"
	"gyomu/app/internal/store"
	"gyomu/app/internal/timeutil"
)

// env は計算に必要な設定一式。読み取りだけなら tx は nil。
//
// トランザクションの中では、結果セットを開いたまま次の問い合わせをしない
// （1 本の接続で動くため）。行はすべて読んでから閉じ、そのあとで次を問い合わせる。
type env struct {
	ctx       context.Context
	q         store.Queryer
	tx        *sql.Tx
	settings  Settings
	book      *legal.Book
	cal       map[string]CalendarEntry
	calLoaded map[string]bool
	closed    map[int64]map[string]bool

	// 勤務の型（pattern.go）。使うときに読む
	pat         *patternBook
	emps        map[int64]empInfo
	shifts      map[int64]map[string]*Shift
	shiftLoaded map[int64]map[string]bool
	// weekPlan は「前もって決めた週の所定労働時間」（変形労働時間制の週の判定。社員と週の初日ごと）
	weekPlan map[string]int
}

func newEnv(ctx context.Context, q store.Queryer, tx *sql.Tx) (*env, error) {
	st, err := loadSettings(ctx, q)
	if err != nil {
		return nil, err
	}
	book, err := legal.LoadLaborBook(ctx, q)
	if err != nil {
		return nil, err
	}
	return &env{
		ctx: ctx, q: q, tx: tx, settings: st, book: book,
		cal: map[string]CalendarEntry{}, calLoaded: map[string]bool{}, closed: map[int64]map[string]bool{},
		emps: map[int64]empInfo{}, shifts: map[int64]map[string]*Shift{}, shiftLoaded: map[int64]map[string]bool{},
		weekPlan: map[string]int{},
	}, nil
}

// weekPlanned は、date を含む週の「前もって決めた所定労働時間」の合計（分）。
// 変形労働時間制の週の判定に使う（確定した勤務日・勤務時間から数える）。
func (e *env) weekPlanned(empID int64, date string) (int, error) {
	ws := weekStart(date, e.settings.WeekStart)
	key := fmt.Sprintf("%d/%s", empID, ws)
	if v, ok := e.weekPlan[key]; ok {
		return v, nil
	}
	total := 0
	for i := 0; i < 7; i++ {
		p, err := e.planFor(empID, addDays(ws, i))
		if err != nil {
			return 0, err
		}
		if p.DayType == DayWorkday {
			total += p.Scheduled
		}
	}
	e.weekPlan[key] = total
	return total, nil
}

// ensureCalendar は from〜to を含む月の会社カレンダーを読み込む。
func (e *env) ensureCalendar(from, to string) error {
	if from > to {
		from, to = to, from
	}
	t, ok := parseDate(from[:7] + "-01")
	if !ok {
		return nil
	}
	for m := t; m.Format("2006-01") <= to[:7]; m = m.AddDate(0, 1, 0) {
		key := m.Format("2006-01")
		if e.calLoaded[key] {
			continue
		}
		rows, err := e.q.QueryContext(e.ctx,
			`SELECT day, kind, name FROM company_calendar WHERE day >= ? AND day <= ?`, key+"-01", key+"-31")
		if err != nil {
			return err
		}
		for rows.Next() {
			var c CalendarEntry
			if err := rows.Scan(&c.Day, &c.Kind, &c.Name); err != nil {
				_ = rows.Close()
				return err
			}
			e.cal[c.Day] = c
		}
		_ = rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		e.calLoaded[key] = true
	}
	return nil
}

func (e *env) params(date string) Params {
	l, _ := e.book.For(date)
	weekly := l.WeeklyLimit
	if e.settings.Special44h {
		weekly = l.SpecialWeeklyLimit
	}
	ws, _ := legal.ParseClock(e.settings.WorkStart)
	we, _ := legal.ParseClock(e.settings.WorkEnd)
	return Params{
		Loc: loc, DailyLimit: l.DailyLimit, WeeklyLimit: weekly, NightStart: l.NightStart, NightEnd: l.NightEnd,
		BreakThresholdShort: l.BreakThresholdShort, BreakThresholdLong: l.BreakThresholdLong,
		BreakShort: l.BreakShort, BreakLong: l.BreakLong,
		WorkStart: ws, WorkEnd: we, Scheduled: e.settings.ScheduledMinutes,
		AutoBreak: e.settings.AutoBreak, BreakMinutes: e.settings.BreakMinutes,
	}
}

func (e *env) period(date string) Period { return PeriodOf(date, e.settings.ClosingDay) }

// isClosed はその社員のその月が締め済みかを返す。
func (e *env) isClosed(employeeID int64, period string) (bool, error) {
	m, ok := e.closed[employeeID]
	if !ok {
		m = map[string]bool{}
		rows, err := e.q.QueryContext(e.ctx,
			`SELECT period FROM attendance_month WHERE employee_id = ? AND status = 'closed'`, employeeID)
		if err != nil {
			return false, err
		}
		for rows.Next() {
			var p string
			if err := rows.Scan(&p); err != nil {
				_ = rows.Close()
				return false, err
			}
			m[p] = true
		}
		_ = rows.Close()
		if err := rows.Err(); err != nil {
			return false, err
		}
		e.closed[employeeID] = m
	}
	return m[period], nil
}

// ---------------------------------------------------------------------------
// 1 日の記録
// ---------------------------------------------------------------------------

type dayRow struct {
	ID          int64
	EmployeeID  int64
	WorkDate    string
	Period      string
	ClockIn     string
	ClockOut    string
	Break       int
	BreakSource string
	ManualBreak *int
	DayType     string
	Work        int
	Overtime    int
	DailyOver   int
	WeeklyOver  int
	WithinExtra int
	Holiday     int
	Night       int
	Late        int
	Early       int
	Notes       string
	Source      string
	Version     int
	UpdatedAt   string
	// 計算に使った元（勤務の型の版・シフト・その日の所定。空はこの機能の前に計算した日）
	PatternVersionID *int64
	ShiftID          *int64
	BasisJSON        string
}

const dayColumns = `id, employee_id, work_date, period, COALESCE(clock_in, ''), COALESCE(clock_out, ''),
    break_minutes, break_source, manual_break_minutes, day_type, work_minutes, overtime_minutes,
    daily_over_minutes, weekly_over_minutes, within_extra_minutes, holiday_minutes, night_minutes,
    late_minutes, early_minutes, notes, source, version, updated_at, pattern_version_id, shift_id, basis_json`

type scanner interface{ Scan(...any) error }

func scanDay(sc scanner) (dayRow, error) {
	var d dayRow
	var manual, pv, shift sql.NullInt64
	err := sc.Scan(&d.ID, &d.EmployeeID, &d.WorkDate, &d.Period, &d.ClockIn, &d.ClockOut,
		&d.Break, &d.BreakSource, &manual, &d.DayType, &d.Work, &d.Overtime,
		&d.DailyOver, &d.WeeklyOver, &d.WithinExtra, &d.Holiday, &d.Night,
		&d.Late, &d.Early, &d.Notes, &d.Source, &d.Version, &d.UpdatedAt, &pv, &shift, &d.BasisJSON)
	d.ManualBreak = nullIntPtr(manual)
	if pv.Valid {
		v := pv.Int64
		d.PatternVersionID = &v
	}
	if shift.Valid {
		v := shift.Int64
		d.ShiftID = &v
	}
	return d, err
}

func loadDays(ctx context.Context, q store.Queryer, employeeID int64, from, to string) ([]dayRow, error) {
	rows, err := q.QueryContext(ctx, `SELECT `+dayColumns+` FROM attendance_day
        WHERE employee_id = ? AND work_date BETWEEN ? AND ? ORDER BY work_date`, employeeID, from, to)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []dayRow
	for rows.Next() {
		d, err := scanDay(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

func loadDay(ctx context.Context, q store.Queryer, employeeID int64, date string) (*dayRow, error) {
	d, err := scanDay(q.QueryRowContext(ctx, `SELECT `+dayColumns+` FROM attendance_day
        WHERE employee_id = ? AND work_date = ?`, employeeID, date))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &d, nil
}

// openDay は、出勤していて退勤していない日のうち最も新しいものを返す。
// recent が true なら出勤が since 以降のもの、false なら since より前のもの（押し忘れ）。
func openDay(ctx context.Context, q store.Queryer, employeeID int64, since string, recent bool) (*dayRow, error) {
	cond := "clock_in >= ?"
	if !recent {
		cond = "clock_in < ?"
	}
	d, err := scanDay(q.QueryRowContext(ctx, `SELECT `+dayColumns+` FROM attendance_day
        WHERE employee_id = ? AND clock_in IS NOT NULL AND clock_out IS NULL AND `+cond+`
        ORDER BY clock_in DESC LIMIT 1`, employeeID, since))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &d, nil
}

type punchRec struct {
	Kind   string
	At     time.Time
	Source string
}

func loadPunches(ctx context.Context, q store.Queryer, employeeID int64, from, to string) (map[string][]punchRec, error) {
	rows, err := q.QueryContext(ctx, `
        SELECT work_date, kind, punched_at, source FROM attendance_punch
        WHERE employee_id = ? AND work_date BETWEEN ? AND ?
        ORDER BY punched_at, id`, employeeID, from, to)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := map[string][]punchRec{}
	for rows.Next() {
		var date, at string
		var p punchRec
		if err := rows.Scan(&date, &p.Kind, &at, &p.Source); err != nil {
			return nil, err
		}
		if t, ok := parseInstant(at); ok {
			p.At = t
			out[date] = append(out[date], p)
		}
	}
	return out, rows.Err()
}

// breakIntervals は休憩の打刻を時間帯に直す。終わりが無い休憩は退勤で閉じる。
// onBreak は、退勤前でいま休憩中かどうか。
func breakIntervals(ps []punchRec, clockOut time.Time) (breaks []Interval, onBreak bool) {
	sort.SliceStable(ps, func(i, j int) bool { return ps[i].At.Before(ps[j].At) })
	var start time.Time
	open := false
	for _, p := range ps {
		switch p.Kind {
		case "break_start":
			if !open {
				open, start = true, p.At
			}
		case "break_end":
			if open {
				breaks = append(breaks, Interval{Start: start, End: p.At})
				open = false
			}
		}
	}
	if open {
		if !clockOut.IsZero() {
			if clockOut.After(start) {
				breaks = append(breaks, Interval{Start: start, End: clockOut})
			}
		} else {
			onBreak = true
		}
	}
	return breaks, onBreak
}

// compute は 1 日を計算する。
//
// fresh なら、いまの設定（割り当て・勤務の型の版・シフト・会社カレンダー）からその日の所定を決め直す（その日の記録を
// 書いたとき・管理者が「設定の変更を反映」したとき）。そうでなければ保存済みの元（basis_json）で計算する
// （ほかの日を直したついでに、設定の変更を黙って反映しない）。
func (e *env) compute(d dayRow, ps []punchRec, weekSoFar int, fresh bool) (DayPlan, DayResult, error) {
	var plan DayPlan
	var err error
	if fresh {
		plan, err = e.planFor(d.EmployeeID, d.WorkDate)
	} else {
		plan, err = e.pinnedPlan(d)
	}
	if err != nil {
		return DayPlan{}, DayResult{}, err
	}
	in := DayInput{Date: d.WorkDate, DayType: plan.DayType, ManualBreak: d.ManualBreak, Sched: plan.schedule(loc)}
	in.ClockIn, _ = parseInstant(d.ClockIn)
	in.ClockOut, _ = parseInstant(d.ClockOut)
	in.Breaks, _ = breakIntervals(ps, in.ClockOut)
	if SystemNeedsFix(plan.WorkSystem) {
		if in.WeekPlanned, err = e.weekPlanned(d.EmployeeID, d.WorkDate); err != nil {
			return DayPlan{}, DayResult{}, err
		}
	}
	calc, ok := SystemFor(plan.WorkSystem)
	if !ok {
		calc = normalSystem{}
	}
	return plan, calc.Day(in, e.params(d.WorkDate), weekSoFar), nil
}

// freshOn は、その日だけ所定を決め直す印。
func freshOn(date string) map[string]bool { return map[string]bool{date: true} }

// recomputeFrom は date を含む週のうち、date 以降の日を計算し直して保存する。
//
// 週の法定労働時間は週の初めからの積み上げで決まるため、ある日が変わると同じ週の後の日も変わる。
// date より前の日と締めた月の日は、保存済みの値をそのまま積み上げに使う（書き換えない）。
// fresh の日は所定をいまの設定で決め直し、それ以外の日は保存済みの元で計算する。
func (e *env) recomputeFrom(employeeID int64, date string, fresh map[string]bool) error {
	if e.tx == nil {
		return errNoTx
	}
	ws := weekStart(date, e.settings.WeekStart)
	we := addDays(ws, 6)
	if err := e.ensureCalendar(ws, we); err != nil {
		return err
	}
	days, err := loadDays(e.ctx, e.q, employeeID, ws, we)
	if err != nil {
		return err
	}
	punches, err := loadPunches(e.ctx, e.q, employeeID, ws, we)
	if err != nil {
		return err
	}
	cumulative := 0
	for _, d := range days {
		closed, err := e.isClosed(employeeID, d.Period)
		if err != nil {
			return err
		}
		if d.WorkDate < date || closed {
			if d.DayType != DayLegalHoliday {
				cumulative += d.Work - d.DailyOver
			}
			continue
		}
		plan, res, err := e.compute(d, punches[d.WorkDate], cumulative, fresh[d.WorkDate])
		if err != nil {
			return err
		}
		cumulative += res.Contribution
		if err := e.saveComputed(d, plan, res); err != nil {
			return err
		}
	}
	// 清算期間・対象期間の精算（フレックス・変形労働時間制）を計算し直す
	return e.settleAround(employeeID, date)
}

func sameID(p *int64, id int64) bool {
	if p == nil {
		return id == 0
	}
	return *p == id
}

func idOrNil(id int64) any {
	if id == 0 {
		return nil
	}
	return id
}

func (e *env) saveComputed(d dayRow, plan DayPlan, r DayResult) error {
	period := e.period(d.WorkDate).Label
	notes := strings.Join(r.Notes, "\n")
	basis := marshalJSON(plan)
	dayType := plan.DayType
	if d.Period == period && d.DayType == dayType && d.Break == r.Break && d.BreakSource == r.BreakSource &&
		d.Work == r.Work && d.Overtime == r.Overtime() && d.DailyOver == r.DailyOver && d.WeeklyOver == r.WeeklyOver &&
		d.WithinExtra == r.WithinExtra && d.Holiday == r.Holiday && d.Night == r.Night &&
		d.Late == r.Late && d.Early == r.Early && d.Notes == notes &&
		d.BasisJSON == basis && sameID(d.PatternVersionID, plan.VersionID) && sameID(d.ShiftID, plan.ShiftID) {
		return nil
	}
	_, err := e.tx.ExecContext(e.ctx, `
        UPDATE attendance_day SET
            period = ?, day_type = ?, break_minutes = ?, break_source = ?, work_minutes = ?,
            overtime_minutes = ?, daily_over_minutes = ?, weekly_over_minutes = ?, within_extra_minutes = ?,
            holiday_minutes = ?, night_minutes = ?, late_minutes = ?, early_minutes = ?, notes = ?,
            pattern_version_id = ?, shift_id = ?, basis_json = ?,
            updated_at = ?, version = version + 1
        WHERE id = ?`,
		period, dayType, r.Break, r.BreakSource, r.Work,
		r.Overtime(), r.DailyOver, r.WeeklyOver, r.WithinExtra,
		r.Holiday, r.Night, r.Late, r.Early, notes,
		idOrNil(plan.VersionID), idOrNil(plan.ShiftID), basis,
		timeutil.NowString(), d.ID)
	return translateDBError(err)
}

// relabelPeriods は、締日を変えたあと、勤怠の記録とシフトの月（period）を付け直す（計算の結果は変えない）。
// 締日は締め済みの月が無いときだけ変えられる（SaveSettings）。
func (e *env) relabelPeriods() error {
	if e.tx == nil {
		return errNoTx
	}
	for _, table := range []string{"attendance_day", "work_shift"} {
		rows, err := e.q.QueryContext(e.ctx, `SELECT id, work_date, period FROM `+table)
		if err != nil {
			return err
		}
		type fix struct {
			id     int64
			period string
		}
		var fixes []fix
		for rows.Next() {
			var id int64
			var date, period string
			if err := rows.Scan(&id, &date, &period); err != nil {
				_ = rows.Close()
				return err
			}
			if p := e.period(date).Label; p != period {
				fixes = append(fixes, fix{id, p})
			}
		}
		_ = rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		for _, f := range fixes {
			if _, err := e.tx.ExecContext(e.ctx, `UPDATE `+table+` SET period = ? WHERE id = ?`, f.period, f.id); err != nil {
				return translateDBError(err)
			}
		}
	}
	return nil
}

// insertDay は 1 日の記録を作る（計算は recomputeFrom で行う）。
func insertDay(ctx context.Context, tx *sql.Tx, employeeID int64, date, period, clockIn, clockOut string, manualBreak *int, source string, actorID int64) error {
	now := timeutil.NowString()
	_, err := tx.ExecContext(ctx, `
        INSERT INTO attendance_day
            (employee_id, work_date, period, clock_in, clock_out, manual_break_minutes, source, created_at, updated_at, updated_by)
        VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		employeeID, date, period, nullIfEmpty(clockIn), nullIfEmpty(clockOut), intOrNil(manualBreak), source, now, now, actorID)
	return translateDBError(err)
}
