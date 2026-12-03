package attendance

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"gyomu/app/internal/legal"
	"gyomu/app/internal/store"
	"gyomu/app/internal/timeutil"
)

// ---------------------------------------------------------------------------
// 清算期間・対象期間の精算
// ---------------------------------------------------------------------------
//
// 日ごとの記録（attendance_day）には、日と週で数えた時間外だけを残す。期間で数える時間外は
// work_system_settlement に、社員と勤怠の月ごとに残す（同じ時間を二重に数えないため）。
//
//   - フレックス: 清算期間を平均して週 40 時間を超えた分（労基法32条の3第1項）。清算期間が 1 か月を超えるときは、
//     1 か月ごとに区分した各期間の週平均 50 時間を超えた分を先にその区分で数え、清算期間の精算から差し引く（同第2項）
//   - 変形: 対象期間の総枠（週 40 時間×暦日数÷7）を超えた分から、日・週で数えた分を差し引く（行政解釈による）
//   - 途中入社・退職: 在籍した日だけで総枠を数える（清算期間が 1 か月を超えるフレックスは労基法32条の3の2、
//     1 年単位の変形は労基法32条の4の2。1 か月以内は統括の安全側の決め）
//   - 不足時間は繰り越さない（フレックス）。超過時間も繰り越さない

// 精算の種類。
const (
	SettleMonth  = "month"  // 清算期間を 1 か月ごとに区分した期間（週平均50時間）
	SettlePeriod = "settle" // 清算期間・対象期間そのもの
)

// Settlement は精算の 1 件（保存する形・画面に出す形）。
type Settlement struct {
	EmployeeID  int64  `json:"employee_id"`
	Period      string `json:"period"`
	Kind        string `json:"kind"`
	KindLabel   string `json:"kind_label"`
	System      string `json:"system"`
	SystemLabel string `json:"system_label"`
	PeriodID    int64  `json:"period_id"`
	Label       string `json:"label"`
	From        string `json:"from"`
	To          string `json:"to"`
	Days        int    `json:"days"`
	// WorkMinutes は期間の実労働時間（法定休日の労働は含まない）
	WorkMinutes int `json:"work_minutes"`
	// FrameMinutes は法定労働時間の総枠（週40時間×暦日数÷7。month は週50時間）
	FrameMinutes int `json:"frame_minutes"`
	// PlannedMinutes は清算期間における総労働時間（会社と労働者で決めた時間。フレックス）
	PlannedMinutes int `json:"planned_minutes"`
	// LeaveMinutes は休暇の日を「標準となる1日の労働時間」で数えた分（過不足の計算にだけ使う）
	LeaveMinutes int `json:"leave_minutes"`
	// CountedMinutes は、日・週・前の区分ですでに時間外として数えた分
	CountedMinutes int `json:"counted_minutes"`
	// OverMinutes は、この精算で新しく数える法定時間外
	OverMinutes int `json:"over_minutes"`
	// ShortMinutes は総労働時間に足りない分、ExcessMinutes は総労働時間を超えた分
	ShortMinutes  int      `json:"short_minutes"`
	ExcessMinutes int      `json:"excess_minutes"`
	Partial       bool     `json:"partial"`
	Notes         []string `json:"notes"`
	Basis         string   `json:"basis"`
}

var settleKindLabels = map[string]string{
	SettleMonth:  "1か月ごとの区分（週平均50時間）",
	SettlePeriod: "期間の精算",
}

// ---------------------------------------------------------------------------
// 読み込み
// ---------------------------------------------------------------------------

const settlementColumns = `employee_id, period, kind, system, COALESCE(period_id, 0), from_date, to_date, days,
    work_minutes, frame_minutes, planned_minutes, leave_minutes, counted_minutes, over_minutes, short_minutes,
    partial, notes`

func scanSettlement(sc scanner) (Settlement, error) {
	var s Settlement
	var partial int
	var notes string
	err := sc.Scan(&s.EmployeeID, &s.Period, &s.Kind, &s.System, &s.PeriodID, &s.From, &s.To, &s.Days,
		&s.WorkMinutes, &s.FrameMinutes, &s.PlannedMinutes, &s.LeaveMinutes, &s.CountedMinutes, &s.OverMinutes,
		&s.ShortMinutes, &partial, &notes)
	s.Partial = partial == 1
	s.KindLabel, s.SystemLabel = settleKindLabels[s.Kind], PatternSystemLabel(s.System)
	s.Notes = []string{}
	if notes != "" {
		s.Notes = strings.Split(notes, "\n")
	}
	s.Label = periodRangeText(s.From, s.To)
	if s.PlannedMinutes > 0 && s.WorkMinutes+s.LeaveMinutes > s.PlannedMinutes {
		s.ExcessMinutes = s.WorkMinutes + s.LeaveMinutes - s.PlannedMinutes
	}
	s.Basis = settlementBasis(s.System, s.Kind)
	return s, err
}

func settlementBasis(system, kind string) string {
	switch {
	case system == WorkSystemFlex && kind == SettleMonth:
		return "労働基準法 第32条の3第2項（清算期間を1か月ごとに区分した各期間の週平均50時間）"
	case system == WorkSystemFlex:
		return "労働基準法 第32条の3第1項（清算期間を平均した1週間あたりの法定労働時間）"
	case system == WorkSystemVariableYear:
		return "労働基準法 第32条の4（対象期間の総枠）／" + VariableInterpretationNote
	case system == WorkSystemVariableMonth:
		return "労働基準法 第32条の2（対象期間の総枠）／" + VariableInterpretationNote
	}
	return ""
}

// loadSettlements は社員のその勤怠の月の精算を返す。
func loadSettlements(ctx context.Context, q store.Queryer, employeeID int64, period string) ([]Settlement, error) {
	rows, err := q.QueryContext(ctx, `SELECT `+settlementColumns+` FROM work_system_settlement
        WHERE employee_id = ? AND period = ? ORDER BY CASE kind WHEN 'month' THEN 0 ELSE 1 END`, employeeID, period)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []Settlement{}
	for rows.Next() {
		s, err := scanSettlement(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// settlementOvertime は、社員の勤怠の月ごとの精算の時間外の合計（36 協定の確かめに足す）。
func settlementOvertime(ctx context.Context, q store.Queryer, employeeID int64, fromLabel, toLabel string) (map[string]int, error) {
	out := map[string]int{}
	if fromLabel > toLabel {
		return out, nil
	}
	rows, err := q.QueryContext(ctx, `
        SELECT period, COALESCE(SUM(over_minutes), 0) FROM work_system_settlement
        WHERE employee_id = ? AND period >= ? AND period <= ? GROUP BY period`, employeeID, fromLabel, toLabel)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var p string
		var n int
		if err := rows.Scan(&p, &n); err != nil {
			return nil, err
		}
		out[p] = n
	}
	return out, rows.Err()
}

// refreshLeaveMinutes は、フレックスの精算の「休暇の日の分」を、いまの承認済みの休暇で数え直す。
//
// 精算は勤怠の記録を書いたときに計算するため、そのあとで休暇が承認されると、総労働時間の過不足が古いままになる。
// 勤務表を出すときに数え直して示す（保存し直すのは、次に勤怠を書いたときと、月を締めるとき）。
func refreshLeaveMinutes(ctx context.Context, q store.Queryer, rows []Settlement, employeeID int64, std int) error {
	if std <= 0 {
		return nil
	}
	for i := range rows {
		s := &rows[i]
		if s.System != WorkSystemFlex || s.Kind != SettlePeriod || s.Days <= 0 {
			continue
		}
		milli, err := leaveMilli(ctx, q, employeeID, s.From, s.To)
		if err != nil {
			return err
		}
		s.LeaveMinutes = milli * std / 1000
		s.ShortMinutes, s.ExcessMinutes = 0, 0
		if s.PlannedMinutes > 0 {
			if short := s.PlannedMinutes - (s.WorkMinutes + s.LeaveMinutes); short > 0 {
				s.ShortMinutes = short
			}
			if over := s.WorkMinutes + s.LeaveMinutes - s.PlannedMinutes; over > 0 {
				s.ExcessMinutes = over
			}
		}
	}
	return nil
}

// standardDayOf は、その月に使ったフレックスの勤務の型の「標準となる1日の労働時間」。
func standardDayOf(plans []DayPlan, b *patternBook) int {
	for _, p := range plans {
		if p.WorkSystem != WorkSystemFlex {
			continue
		}
		if v := b.byID[p.VersionID]; v != nil && v.flex.StandardDayMinutes > 0 {
			return v.flex.StandardDayMinutes
		}
	}
	return 0
}

// systemNotices は、その月に使った労働時間制について、勤務表に出す知らせを返す。
func systemNotices(md *monthData, b *patternBook, special44h bool) []string {
	seen := map[string]bool{}
	out := []string{}
	unfixed := false
	for _, p := range md.plans {
		if p.WorkSystem == "" || p.WorkSystem == WorkSystemNormal {
			continue
		}
		if SystemNeedsFix(p.WorkSystem) && !p.SystemFixed {
			unfixed = true
		}
		if seen[p.WorkSystem] {
			continue
		}
		seen[p.WorkSystem] = true
		v := b.byID[p.VersionID]
		if v == nil {
			continue
		}
		switch p.WorkSystem {
		case WorkSystemFlex:
			out = append(out, flexNotices(v.flex, special44h)...)
			out = append(out, flexUnsupported...)
		case WorkSystemVariableMonth, WorkSystemVariableYear:
			out = append(out, variableNotices(v.vari, p.WorkSystem, special44h)...)
		}
	}
	if unfixed {
		out = append([]string{"対象期間の勤務日・勤務時間が確定していない日があります。確定するまで、対象期間の時間外は計算していません" +
			"（労働基準法では、期間が始まる前に各日・各週の労働時間を特定します）。"}, out...)
	}
	if len(out) > 0 {
		out = append(out, "労使協定・就業規則・労働基準監督署への届出は、会社で行う手続です。このシステムが代わりに行うものではありません。")
	}
	return out
}

// ---------------------------------------------------------------------------
// 計算
// ---------------------------------------------------------------------------

// dayTotals は期間の労働時間の合計（法定休日の労働は別）。
type dayTotals struct {
	work    int // 法定休日以外の労働時間
	holiday int // 法定休日の労働時間
	counted int // 日・週で数えた時間外
	days    int // 記録のある日
}

func sumDays(ctx context.Context, q store.Queryer, employeeID int64, from, to string) (dayTotals, error) {
	var t dayTotals
	err := q.QueryRowContext(ctx, `
        SELECT COALESCE(SUM(CASE WHEN day_type = 'legal_holiday' THEN 0 ELSE work_minutes END), 0),
               COALESCE(SUM(CASE WHEN day_type = 'legal_holiday' THEN work_minutes ELSE 0 END), 0),
               COALESCE(SUM(daily_over_minutes + weekly_over_minutes), 0),
               COUNT(*)
        FROM attendance_day WHERE employee_id = ? AND work_date BETWEEN ? AND ?`,
		employeeID, from, to).Scan(&t.work, &t.holiday, &t.counted, &t.days)
	return t, err
}

// leaveMilli は期間の承認済みの休暇の日数（1000 = 1 日）。
func leaveMilli(ctx context.Context, q store.Queryer, employeeID int64, from, to string) (int, error) {
	var n int
	err := q.QueryRowContext(ctx, `
        SELECT COALESCE(SUM(d.days_milli), 0) FROM leave_request_day d
        JOIN leave_request r ON r.id = d.request_id
        WHERE r.employee_id = ? AND r.status = 'approved' AND d.day BETWEEN ? AND ?`,
		employeeID, from, to).Scan(&n)
	return n, err
}

// settleContext は精算に使う一式。
type settleContext struct {
	emp     empInfo
	version *PatternVersion
	period  *SystemPeriod
	rng     PeriodRange
	system  string
}

// settleFor は、社員のその勤怠の月に当てはまる清算期間・対象期間を割り出す（無ければ ok が false）。
func (e *env) settleFor(empID int64, p Period) (settleContext, bool, error) {
	var sc settleContext
	b, err := e.patterns()
	if err != nil {
		return sc, false, err
	}
	emp, err := e.employee(empID)
	if err != nil {
		return sc, false, err
	}
	sc.emp = emp
	// その月の最後の日（在籍の最終日）の型で決める
	date := p.To
	if emp.RetiredOn != "" && emp.RetiredOn < date && emp.RetiredOn >= p.From {
		date = emp.RetiredOn
	}
	r := b.resolve(emp, date)
	if r.assign == nil {
		return sc, false, nil
	}
	v := b.versionAt(r.assign.Pattern, date)
	if v == nil || !SystemNeedsPeriod(v.WorkSystem) {
		return sc, false, nil
	}
	start, months := v.systemMonths()
	rng, ok := systemPeriodRange(start, months, date, e.settings.ClosingDay)
	if !ok {
		return sc, false, nil
	}
	sc.version, sc.rng, sc.system = v, rng, v.WorkSystem
	sc.period = b.periodAt(v.PatternID, date)
	return sc, true, nil
}

// settleMonth は、社員のその勤怠の月の精算を計算し直して保存する（締めた月は書き換えない）。
//
// 清算期間・対象期間の精算は、期間の最後の勤怠の月に記録する。清算期間が 1 か月を超えるフレックスでは、
// 1 か月ごとの区分（週平均 50 時間）を各月に記録する。
func (e *env) settleMonth(empID int64, p Period) error {
	if e.tx == nil {
		return errNoTx
	}
	if closed, err := e.isClosed(empID, p.Label); err != nil || closed {
		return err
	}
	sc, ok, err := e.settleFor(empID, p)
	if err != nil {
		return err
	}
	if !ok {
		return e.clearSettlements(empID, p.Label)
	}
	var rows []Settlement
	isLast := sc.rng.ToLabel == p.Label
	if sc.system == WorkSystemFlex && sc.version.flex.SettlementMonths > 1 {
		s, err := e.settleFlexSubMonth(sc, p)
		if err != nil {
			return err
		}
		rows = append(rows, s)
	}
	if isLast {
		s, err := e.settlePeriodRow(sc, p)
		if err != nil {
			return err
		}
		rows = append(rows, s)
	}
	return e.saveSettlements(empID, p.Label, rows)
}

// settleFlexSubMonth は、清算期間を 1 か月ごとに区分した期間の週平均 50 時間の精算（労基法32条の3第2項）。
func (e *env) settleFlexSubMonth(sc settleContext, p Period) (Settlement, error) {
	from, to, days := overlapDays(p.From, p.To, sc.emp.HiredOn, sc.emp.RetiredOn)
	s := Settlement{EmployeeID: sc.emp.ID, Period: p.Label, Kind: SettleMonth, System: sc.system,
		From: from, To: to, Days: days, Partial: days < daysBetween(p.From, p.To)}
	if sc.period != nil {
		s.PeriodID = sc.period.ID
	}
	if days <= 0 {
		return s, nil
	}
	t, err := sumDays(e.ctx, e.q, sc.emp.ID, from, to)
	if err != nil {
		return s, err
	}
	s.WorkMinutes = t.work
	s.FrameMinutes = flexMonthFrame(days)
	if over := s.WorkMinutes - s.FrameMinutes; over > 0 {
		s.OverMinutes = over
	}
	s.Notes = append(s.Notes, fmt.Sprintf("清算期間を1か月ごとに区分した期間（%s）の労働時間は %s、週平均50時間の枠は %s です。",
		periodRangeText(from, to), legal.FormatMinutes(s.WorkMinutes), legal.FormatMinutes(s.FrameMinutes)))
	if s.Partial {
		s.Notes = append(s.Notes, "在籍していた日だけで枠を数えています（途中入社・退職）。")
	}
	return s, nil
}

// settlePeriodRow は、清算期間・対象期間そのものの精算。
func (e *env) settlePeriodRow(sc settleContext, p Period) (Settlement, error) {
	from, to, days := overlapDays(sc.rng.From, sc.rng.To, sc.emp.HiredOn, sc.emp.RetiredOn)
	s := Settlement{EmployeeID: sc.emp.ID, Period: p.Label, Kind: SettlePeriod, System: sc.system,
		From: from, To: to, Days: days, Partial: days < daysBetween(sc.rng.From, sc.rng.To)}
	if sc.period != nil {
		s.PeriodID = sc.period.ID
		if sc.period.PlannedMinutes != nil {
			s.PlannedMinutes = *sc.period.PlannedMinutes
		}
	}
	if days <= 0 {
		return s, nil
	}
	// 変形労働時間制は、対象期間を確定していなければ期間の時間外を数えない
	if SystemNeedsFix(sc.system) && !sc.period.fixed() {
		s.Notes = append(s.Notes, "対象期間の勤務日・勤務時間が確定していないため、対象期間の時間外を計算していません。"+
			"「勤務の型」の画面で対象期間を確定してください（労働基準法では、期間が始まる前に各日・各週の労働時間を特定します）。")
		return s, nil
	}
	t, err := sumDays(e.ctx, e.q, sc.emp.ID, from, to)
	if err != nil {
		return s, err
	}
	l, _ := e.book.For(to)
	s.WorkMinutes = t.work
	s.FrameMinutes = weeklyFrameMinutes(l.WeeklyLimit, days)
	s.CountedMinutes = t.counted
	if sc.system == WorkSystemFlex {
		// 清算期間が 1 か月を超えるときは、1 か月ごとの区分ですでに数えた分を差し引く（二重に数えない。労基法32条の3第2項）。
		// 1 か月以内の清算期間には、週平均 50 時間の決まりはない
		s.CountedMinutes = 0
		if sc.version.flex.SettlementMonths > 1 {
			sub, err := e.subMonthOver(sc, p)
			if err != nil {
				return s, err
			}
			s.CountedMinutes = sub
		}
		std := sc.version.flex.StandardDayMinutes
		milli, err := leaveMilli(e.ctx, e.q, sc.emp.ID, from, to)
		if err != nil {
			return s, err
		}
		s.LeaveMinutes = milli * std / 1000
	}
	if over := s.WorkMinutes - s.CountedMinutes - s.FrameMinutes; over > 0 {
		s.OverMinutes = over
	}
	if s.PlannedMinutes > 0 {
		if short := s.PlannedMinutes - (s.WorkMinutes + s.LeaveMinutes); short > 0 {
			s.ShortMinutes = short
		}
	}
	s.Notes = append(s.Notes, fmt.Sprintf("%s（%s）の労働時間は %s、法定労働時間の総枠は %s（週40時間×%d日÷7）です。",
		PatternSystemLabel(sc.system), periodRangeText(from, to), legal.FormatMinutes(s.WorkMinutes),
		legal.FormatMinutes(s.FrameMinutes), days))
	if s.CountedMinutes > 0 {
		s.Notes = append(s.Notes, fmt.Sprintf("すでに時間外として数えた %s を差し引いています（同じ時間を二重に数えないため）。",
			legal.FormatMinutes(s.CountedMinutes)))
	}
	switch {
	case s.PlannedMinutes <= 0 && sc.system == WorkSystemFlex:
		s.Notes = append(s.Notes, "清算期間における総労働時間（会社と労働者で決めた時間）が未設定のため、過不足を計算していません。"+
			"「勤務の型」の画面で清算期間の総労働時間を入れてください。")
	case s.ShortMinutes > 0:
		s.Notes = append(s.Notes, fmt.Sprintf("総労働時間 %s に対して %s 不足しています。%s（給与計算での扱いは会社でお決めください）。",
			legal.FormatMinutes(s.PlannedMinutes), legal.FormatMinutes(s.ShortMinutes), FlexNoCarryText))
	}
	if s.LeaveMinutes > 0 {
		s.Notes = append(s.Notes, fmt.Sprintf("休暇の日は、標準となる1日の労働時間で %s として過不足を数えています（法定時間外には数えません）。",
			legal.FormatMinutes(s.LeaveMinutes)))
	}
	if s.Partial {
		s.Notes = append(s.Notes, partialNote(sc.system, sc.version))
	}
	if t.holiday > 0 {
		s.Notes = append(s.Notes, fmt.Sprintf("法定休日の労働 %s は、この期間の労働時間に入れず、休日労働として別に数えています。",
			legal.FormatMinutes(t.holiday)))
	}
	return s, nil
}

// partialNote は、途中入社・退職で期間の一部だけ在籍したときの根拠。
func partialNote(system string, v *PatternVersion) string {
	switch {
	case system == WorkSystemFlex && v.flex.SettlementMonths > 1:
		return "清算期間の途中で入社・退職したため、在籍した期間を平均して1週間あたり40時間を超えた分を時間外として数えています（労働基準法 第32条の3の2）。"
	case system == WorkSystemFlex:
		return "清算期間の途中で入社・退職したため、在籍した日だけで総枠を数えています（清算期間が1か月以内の場合の扱いは一次資料で確認できていないため、安全側の扱いです）。"
	case system == WorkSystemVariableYear:
		return "対象期間の途中で入社・退職したため、在籍した期間を平均して1週間あたり40時間を超えた分を時間外として数えています（労働基準法 第32条の4の2）。"
	}
	return "対象期間の途中で入社・退職したため、在籍した日だけで総枠を数えています（1か月単位の変形労働時間制の扱いは一次資料で確認できていないため、安全側の扱いです）。"
}

// subMonthOver は、清算期間の 1 か月ごとの区分ですでに数えた時間外の合計。
func (e *env) subMonthOver(sc settleContext, last Period) (int, error) {
	total := 0
	for _, p := range subMonths(sc.rng, e.settings.ClosingDay) {
		if p.Label == last.Label {
			// この月の区分は、同じ取引で計算し直したものを使う
			s, err := e.settleFlexSubMonth(sc, p)
			if err != nil {
				return 0, err
			}
			total += s.OverMinutes
			continue
		}
		var n sql.NullInt64
		if err := e.q.QueryRowContext(e.ctx, `SELECT over_minutes FROM work_system_settlement
            WHERE employee_id = ? AND period = ? AND kind = 'month'`, sc.emp.ID, p.Label).Scan(&n); err != nil {
			if err != sql.ErrNoRows {
				return 0, err
			}
			continue
		}
		total += int(n.Int64)
	}
	return total, nil
}

// ---------------------------------------------------------------------------
// 保存
// ---------------------------------------------------------------------------

func (e *env) clearSettlements(empID int64, period string) error {
	_, err := e.tx.ExecContext(e.ctx, `DELETE FROM work_system_settlement WHERE employee_id = ? AND period = ?`, empID, period)
	return err
}

func (e *env) saveSettlements(empID int64, period string, rows []Settlement) error {
	keep := make([]string, 0, len(rows))
	for _, s := range rows {
		keep = append(keep, s.Kind)
		if _, err := e.tx.ExecContext(e.ctx, `
            INSERT INTO work_system_settlement
                (employee_id, period, kind, system, period_id, from_date, to_date, days, work_minutes, frame_minutes,
                 planned_minutes, leave_minutes, counted_minutes, over_minutes, short_minutes, partial, notes, computed_at)
            VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
            ON CONFLICT(employee_id, period, kind) DO UPDATE SET
                system = excluded.system, period_id = excluded.period_id, from_date = excluded.from_date,
                to_date = excluded.to_date, days = excluded.days, work_minutes = excluded.work_minutes,
                frame_minutes = excluded.frame_minutes, planned_minutes = excluded.planned_minutes,
                leave_minutes = excluded.leave_minutes, counted_minutes = excluded.counted_minutes,
                over_minutes = excluded.over_minutes, short_minutes = excluded.short_minutes,
                partial = excluded.partial, notes = excluded.notes, computed_at = excluded.computed_at`,
			empID, period, s.Kind, s.System, idOrNil(s.PeriodID), s.From, s.To, s.Days, s.WorkMinutes, s.FrameMinutes,
			s.PlannedMinutes, s.LeaveMinutes, s.CountedMinutes, s.OverMinutes, s.ShortMinutes, boolInt(s.Partial),
			strings.Join(s.Notes, "\n"), timeutil.NowString()); err != nil {
			return err
		}
	}
	switch len(keep) {
	case 0:
		return e.clearSettlements(empID, period)
	case 1:
		_, err := e.tx.ExecContext(e.ctx,
			`DELETE FROM work_system_settlement WHERE employee_id = ? AND period = ? AND kind <> ?`, empID, period, keep[0])
		return err
	}
	return nil
}

// settleAround は、date を含む勤怠の月と、その月が属する清算期間・対象期間の最後の月を計算し直す。
// 打刻・修正・設定の反映のあとに呼ぶ。
func (e *env) settleAround(empID int64, date string) error {
	p := e.period(date)
	if p.Label == "" {
		return nil
	}
	if err := e.settleMonth(empID, p); err != nil {
		return err
	}
	sc, ok, err := e.settleFor(empID, p)
	if err != nil || !ok || sc.rng.ToLabel == p.Label {
		return err
	}
	last, err := PeriodByLabel(sc.rng.ToLabel, e.settings.ClosingDay)
	if err != nil {
		return nil //nolint:nilerr // 期間の割り出しに失敗しても打刻は止めない
	}
	return e.settleMonth(empID, last)
}
