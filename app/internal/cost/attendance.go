package cost

// 勤怠 → 原価（2026-09-25 の持ち主の指示 §4-⑧）。
//
// **労務費を二重に数えない。**
//
//	案件の労務費は、これまでどおり**作業の記録（work_log）だけ**から出す。
//	勤怠（出退勤）の時間を、案件の原価へ足すことはしない。
//	足すと、同じ 1 時間を「働いた時間」と「案件に付けた時間」で二度数えてしまう。
//
// ここでするのは**突き合わせ**。
//
//	勤怠の実働時間 と 案件に付けた作業時間 を並べ、その差を出す。
//	差は「どの案件にも付いていない時間」（付け漏れ、または案件に付かない仕事）。
//	原価に入っていない工数が見えるので、付け忘れに気づける。
//
// **勝手に振り分けない。**差をどこかの案件へ自動で配ることはしない。
// どの案件の仕事だったかは人にしか分からないので、作業の記録から入れてもらう。
//
// 労務費そのものは、これまでどおり**作業の記録から**計算する（cost.go の compute）。
//
//	作業時間（work_log。案件・工程ごと）× 社員の時間単価（labor_rate。適用を始める日つき）
//	単価が無い社員は、原価の設定の「標準の単価」を使い、0 円のままなら画面で知らせる
//
// この画面には、その労務費も並べて出す（**単価が分かってしまうので、
// 単価を管理する権限のある人にだけ**。権限が無ければ時間だけ出す）。
//
// 入れすぎは、**作業の記録を入れるときにすでに断っている**
// （その日の勤怠の労働時間を超える記録は受け付けない。cost.go の checkDay）。
// この画面で出る「実働より多い」は、勤怠をあとから直したときに気づくためのもの。

import (
	"context"

	"gyomu/app/internal/store"
)

// AttendanceRow は、社員 1 人ぶんの突き合わせ。
type AttendanceRow struct {
	EmployeeID     int64  `json:"employee_id"`
	EmployeeName   string `json:"employee_name"`
	DepartmentName string `json:"department_name"`
	// WorkedMinutes は勤怠の実働時間（休憩を除く）
	WorkedMinutes int `json:"worked_minutes"`
	// OvertimeMinutes は勤怠の残業時間（実働時間の内数）
	OvertimeMinutes int `json:"overtime_minutes"`
	// ScheduledMinutes は所定の労働時間（**予定**。1 日あたりの所定 × 出勤した日）
	ScheduledMinutes int `json:"scheduled_minutes"`
	// BreakMinutes は休憩（実働には入っていない。案件にも付かない）
	BreakMinutes int `json:"break_minutes"`
	// LaborAmount は、その期間の作業の記録から計算した労務費
	// （単価を見てよい人にだけ出す。見られないときは 0）
	LaborAmount int64 `json:"labor_amount"`
	// ZeroRateMinutes は、単価が 0 円のまま数えた作業の分（単価の設定を促す）
	ZeroRateMinutes int `json:"zero_rate_minutes"`
	// LoggedMinutes は、案件に付けた作業時間
	LoggedMinutes int `json:"logged_minutes"`
	// UnassignedMinutes は、どの案件にも付いていない時間（実働 − 案件に付けた時間）
	UnassignedMinutes int `json:"unassigned_minutes"`
	// OverLogged は、案件に付けた時間が実働時間を超えていること（入力の見直しを促す）
	OverLogged bool `json:"over_logged"`
	// Days は、勤怠のある日数（働いた日）
	Days int `json:"days"`
	// UnconfirmedDays は、まだ締めていない勤怠の日数
	UnconfirmedDays int `json:"unconfirmed_days"`
}

// AttendanceCompare は、期間ぜんぶの突き合わせ。
type AttendanceCompare struct {
	From string          `json:"from"`
	To   string          `json:"to"`
	Rows []AttendanceRow `json:"rows"`
	// 合計（画面の見出しに出す）
	WorkedMinutes     int `json:"worked_minutes"`
	LoggedMinutes     int `json:"logged_minutes"`
	UnassignedMinutes int `json:"unassigned_minutes"`
	// UnconfirmedDays は、期間のうち、まだ締めていない勤怠の日数（全員ぶん）
	UnconfirmedDays int   `json:"unconfirmed_days"`
	BreakMinutes    int   `json:"break_minutes"`
	LaborAmount     int64 `json:"labor_amount"`
	// ShowAmounts は、労務費を出しているか（単価を管理する権限があるか）
	ShowAmounts bool `json:"show_amounts"`
}

// CompareAttendance は、勤怠の実働時間と、案件に付けた作業時間を突き合わせる。
//
// **読むだけ。**原価も勤怠も動かさない。
func (s *Service) CompareAttendance(ctx context.Context, scope string, args []any,
	from, to string, showAmounts bool) (*AttendanceCompare, error) {

	q := s.db.Read()
	out := AttendanceCompare{From: from, To: to, Rows: []AttendanceRow{}}
	// 1 日あたりの所定の労働時間（会社の設定）。出勤した日に掛けて「予定」とする
	var perDay int
	if err := q.QueryRowContext(ctx,
		`SELECT scheduled_minutes FROM attendance_setting WHERE id = 1`).Scan(&perDay); err != nil {
		perDay = 0
	}

	qargs := append(append([]any{}, args...), from, to, from, to, from, to, from, to)
	rows, err := q.QueryContext(ctx, `
        SELECT e.id, e.last_name || ' ' || e.first_name, COALESCE(d.name, ''),
               COALESCE((SELECT SUM(a.work_minutes) FROM attendance_day a
                          WHERE a.employee_id = e.id AND a.work_date BETWEEN ? AND ?), 0),
               COALESCE((SELECT SUM(a.overtime_minutes) FROM attendance_day a
                          WHERE a.employee_id = e.id AND a.work_date BETWEEN ? AND ?), 0),
               COALESCE((SELECT SUM(a.break_minutes) FROM attendance_day a
                          WHERE a.employee_id = e.id AND a.work_date BETWEEN ? AND ?), 0),
               COALESCE((SELECT COUNT(*) FROM attendance_day a
                          WHERE a.employee_id = e.id AND a.work_date BETWEEN ? AND ?
                            AND a.work_minutes > 0), 0)
          FROM employee e
          LEFT JOIN department d ON d.id = e.department_id
         WHERE e.deleted_at IS NULL AND (`+scope+`)
         ORDER BY d.sort_order, d.id, e.employee_no`, qargs...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	index := map[int64]int{}
	for rows.Next() {
		var r AttendanceRow
		if err := rows.Scan(&r.EmployeeID, &r.EmployeeName, &r.DepartmentName,
			&r.WorkedMinutes, &r.OvertimeMinutes, &r.BreakMinutes, &r.Days); err != nil {
			return nil, err
		}
		index[r.EmployeeID] = len(out.Rows)
		out.Rows = append(out.Rows, r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(out.Rows) == 0 {
		return &out, nil
	}

	if err := s.addLogged(ctx, q, &out, index, from, to); err != nil {
		return nil, err
	}
	if err := s.addUnconfirmed(ctx, q, &out, index, from, to); err != nil {
		return nil, err
	}
	// 労務費（作業の記録 × その日に効いている単価）。**単価を見てよい人にだけ出す**
	out.ShowAmounts = showAmounts
	if err := s.addLaborAmount(ctx, q, &out, index, from, to, showAmounts); err != nil {
		return nil, err
	}

	for i := range out.Rows {
		r := &out.Rows[i]
		r.ScheduledMinutes = perDay * r.Days
		r.UnassignedMinutes = r.WorkedMinutes - r.LoggedMinutes
		if r.UnassignedMinutes < 0 {
			r.UnassignedMinutes, r.OverLogged = 0, true
		}
		out.WorkedMinutes += r.WorkedMinutes
		out.LoggedMinutes += r.LoggedMinutes
		out.UnassignedMinutes += r.UnassignedMinutes
		out.UnconfirmedDays += r.UnconfirmedDays
		out.BreakMinutes += r.BreakMinutes
		out.LaborAmount += r.LaborAmount
	}
	return &out, nil
}

// addLogged は、案件に付けた作業時間を足す。
func (s *Service) addLogged(ctx context.Context, q store.Queryer, out *AttendanceCompare,
	index map[int64]int, from, to string) error {

	rows, err := q.QueryContext(ctx, `
        SELECT w.employee_id, SUM(w.minutes)
          FROM work_log w
         WHERE w.deleted_at IS NULL AND w.work_date BETWEEN ? AND ?
         GROUP BY w.employee_id`, from, to)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id int64
		var minutes int
		if err := rows.Scan(&id, &minutes); err != nil {
			return err
		}
		if i, ok := index[id]; ok {
			out.Rows[i].LoggedMinutes = minutes
		}
	}
	return rows.Err()
}

// addUnconfirmed は、まだ締めていない勤怠の日数を足す。
//
// 締めていない期間の原価は、あとで変わることがある。画面でそれを知らせるために数える。
// 締めた月だけ attendance_month に closed の行が立つ（開け直すと reopened になる）。
func (s *Service) addUnconfirmed(ctx context.Context, q store.Queryer, out *AttendanceCompare,
	index map[int64]int, from, to string) error {

	rows, err := q.QueryContext(ctx, `
        SELECT a.employee_id, COUNT(*)
          FROM attendance_day a
         WHERE a.work_date BETWEEN ? AND ? AND a.work_minutes > 0
           AND NOT EXISTS (
                 SELECT 1 FROM attendance_month m
                  WHERE m.employee_id = a.employee_id AND m.period = a.period
                    AND m.status = 'closed')
         GROUP BY a.employee_id`, from, to)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id int64
		var days int
		if err := rows.Scan(&id, &days); err != nil {
			return err
		}
		if i, ok := index[id]; ok {
			out.Rows[i].UnconfirmedDays = days
		}
	}
	return rows.Err()
}

// addLaborAmount は、その期間の作業の記録から労務費を計算して足す。
//
// **原価の画面と同じ数え方**（作業時間 × その日に効いている単価。無ければ標準の単価）。
// 単価を見てよくない人には、金額を出さずに「単価が 0 円のまま」の分だけ知らせる。
func (s *Service) addLaborAmount(ctx context.Context, q store.Queryer, out *AttendanceCompare,
	index map[int64]int, from, to string, showAmounts bool) error {

	st, err := loadSettings(ctx, q)
	if err != nil {
		return err
	}
	rates, err := loadRates(ctx, q)
	if err != nil {
		return err
	}
	rows, err := q.QueryContext(ctx, `
        SELECT w.employee_id, w.work_date, SUM(w.minutes)
          FROM work_log w
         WHERE w.deleted_at IS NULL AND w.work_date BETWEEN ? AND ?
         GROUP BY w.employee_id, w.work_date`, from, to)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id int64
		var date string
		var minutes int
		if err := rows.Scan(&id, &date, &minutes); err != nil {
			return err
		}
		i, ok := index[id]
		if !ok {
			continue
		}
		rate, _ := rates.rate(id, date, st.StandardLaborRate)
		if rate == 0 {
			out.Rows[i].ZeroRateMinutes += minutes
		}
		if showAmounts {
			out.Rows[i].LaborAmount += LaborAmount(minutes, rate)
		}
	}
	return rows.Err()
}
