// Package cost は原価（労務費の単価・作業の記録・手入力の直接費）と、案件ごとの粗利の集計を扱う。
//
// 原価の内訳
//   - 材料費: 在庫から案件で使った・出した分（取り消した分を除く。品目の単価・税抜）と、在庫を通さない材料費（手入力）
//   - 労務費: 作業の記録（分）× その日に有効な 1 時間あたりの単価（社員ごと。無ければ標準の単価）
//   - 経費: 承認済み・精算済みの経費のうち、案件を指定した明細（消費税を除くかは設定による）と、手入力の経費
//   - 外注費: 手入力
//
// 作業の記録は勤怠とつなげる: 退勤済みの日は、勤怠の労働時間を超えて記録させない。締めた月は変えさせない。
// 社員ごとの単価は給与に関わるため、単価を管理する権限の人にだけ見せる（集計は案件の合計で見せる）。
package cost

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"gyomu/app/internal/attendance"
	"gyomu/app/internal/audit"
	"gyomu/app/internal/biz"
	"gyomu/app/internal/expense"
	"gyomu/app/internal/opsscope"
	"gyomu/app/internal/project"
	"gyomu/app/internal/store"
	"gyomu/app/internal/timeutil"
	"gyomu/app/internal/trash"
)

// StateError の種類。
const (
	CodeOverAttendance = "over_attendance"
	CodeMonthClosed    = "month_closed"
	CodeInvalidState   = "invalid_state"
)

var entryCategoryLabels = map[string]string{
	"outsource": "外注費", "material": "材料費（在庫を通さないもの）", "expense": "経費（直接）", "other": "その他",
}

// EntryCategoryLabel は手入力の直接費の区分の表示名。
func EntryCategoryLabel(c string) string { return entryCategoryLabels[c] }

// Service は原価の窓口。権限の確認は呼び出し側（HTTP 層）で行う。
type Service struct {
	db  *store.DB
	now func() time.Time
}

// NewService を作る。
func NewService(db *store.DB) *Service { return &Service{db: db, now: timeutil.Now} }

// SetClock はテスト用に時計を差し替える。
func (s *Service) SetClock(fn func() time.Time) { s.now = fn }

func (s *Service) today() string { return timeutil.DateIn(s.now(), timeutil.JST) }

func isDate(v string) bool {
	_, err := time.Parse(timeutil.DateLayout, v)
	return err == nil && len(v) == 10
}

// HM は分を「7:30」の形にする。
func HM(minutes int) string {
	sign := ""
	if minutes < 0 {
		sign, minutes = "-", -minutes
	}
	return fmt.Sprintf("%s%d:%02d", sign, minutes/60, minutes%60)
}

func nz(p *int64) any {
	if p == nil || *p == 0 {
		return nil
	}
	return *p
}

// ---------------------------------------------------------------------------
// 設定
// ---------------------------------------------------------------------------

// Settings は原価の設定。
type Settings struct {
	// StandardLaborRate は、社員ごとの単価が無いときに使う 1 時間あたりの労務費（円）
	StandardLaborRate int64 `json:"standard_labor_rate"`
	// ExpenseTaxMode は経費を原価に入れるときの消費税の扱い（exclude: 除く / include: 含める）
	ExpenseTaxMode string `json:"expense_tax_mode"`
	UpdatedAt      string `json:"updated_at"`
	Version        int    `json:"version"`
}

func loadSettings(ctx context.Context, q store.Queryer) (Settings, error) {
	var st Settings
	err := q.QueryRowContext(ctx, `SELECT standard_labor_rate, expense_tax_mode, updated_at, version FROM cost_setting WHERE id = 1`).
		Scan(&st.StandardLaborRate, &st.ExpenseTaxMode, &st.UpdatedAt, &st.Version)
	return st, err
}

// Settings は原価の設定を返す。
func (s *Service) Settings(ctx context.Context) (Settings, error) {
	return loadSettings(ctx, s.db.Read())
}

// UpdateSettings は原価の設定を変える。
func (s *Service) UpdateSettings(ctx context.Context, in Settings, actor biz.Actor) error {
	errs := map[string]string{}
	if in.StandardLaborRate < 0 || in.StandardLaborRate > 1_000_000 {
		errs["standard_labor_rate"] = "標準の単価は 0〜1,000,000 円で入力してください。"
	}
	if in.ExpenseTaxMode != "exclude" && in.ExpenseTaxMode != "include" {
		errs["expense_tax_mode"] = "経費の消費税の扱いを選んでください。"
	}
	if len(errs) > 0 {
		return biz.Invalid(errs)
	}
	return s.db.Tx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `
            UPDATE cost_setting SET standard_labor_rate = ?, expense_tax_mode = ?, updated_at = ?, updated_by = ?, version = version + 1
            WHERE id = 1 AND version = ?`, in.StandardLaborRate, in.ExpenseTaxMode, timeutil.NowString(), actor.UserID, in.Version)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return store.ErrConflict
		}
		return audit.Write(ctx, tx, actor.Entry(audit.ActionSettingUpdate, "cost_setting", 1, "原価の設定を変更しました",
			map[string]any{"standard_labor_rate": in.StandardLaborRate, "expense_tax_mode": in.ExpenseTaxMode}))
	})
}

// ---------------------------------------------------------------------------
// 労務費の単価
// ---------------------------------------------------------------------------

// Rate は社員ごとの 1 時間あたりの労務費（適用を始める日つき）。
type Rate struct {
	ID            int64  `json:"id"`
	EmployeeID    int64  `json:"employee_id"`
	EmployeeName  string `json:"employee_name"`
	EffectiveFrom string `json:"effective_from"`
	RatePerHour   int64  `json:"rate_per_hour"`
	CreatedAt     string `json:"created_at"`
}

// Rates は単価の一覧（社員ごと・新しい順）を返す。employeeID が 0 なら全員。
// scope・scopeArgs は社員（別名 e）に対する範囲の条件（単価を管理する権限の範囲。rbac.Visibility.DepartmentFilter で、
// 呼び出し側がリテラルの列名で作る）。空なら絞らない（業務の内部処理・テスト用）。
func (s *Service) Rates(ctx context.Context, employeeID int64, scope string, scopeArgs []any) ([]Rate, error) {
	// ごみ箱に入れた単価は出さない
	where := "e.deleted_at IS NULL AND r.deleted_at IS NULL"
	var args []any
	if scope != "" {
		where += " AND (" + scope + ")"
		args = append(args, scopeArgs...)
	}
	if employeeID > 0 {
		where += " AND r.employee_id = ?"
		args = append(args, employeeID)
	}
	rows, err := s.db.Read().QueryContext(ctx, `
        SELECT r.id, r.employee_id, e.last_name || ' ' || e.first_name, r.effective_from, r.rate_per_hour, r.created_at
        FROM labor_rate r JOIN employee e ON e.id = r.employee_id
        WHERE `+where+` ORDER BY e.employee_no, e.id, r.effective_from DESC`, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []Rate{}
	for rows.Next() {
		var r Rate
		if err := rows.Scan(&r.ID, &r.EmployeeID, &r.EmployeeName, &r.EffectiveFrom, &r.RatePerHour, &r.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// RateInput は単価の入力。
type RateInput struct {
	EmployeeID    int64
	EffectiveFrom string
	RatePerHour   int64
	// Scope・ScopeArgs は、単価を登録できる社員（別名 e）の条件（単価を管理する権限の範囲）。
	// 範囲の外の社員は、いない社員と同じ「見つかりません」。空なら絞らない（業務の内部処理・テスト用）
	Scope     string
	ScopeArgs []any
}

// SaveRate は単価を登録する。同じ社員・同じ適用開始日があれば置き換える。
func (s *Service) SaveRate(ctx context.Context, in RateInput, actor biz.Actor) (int64, error) {
	errs := map[string]string{}
	if !isDate(in.EffectiveFrom) {
		errs["effective_from"] = "適用を始める日を選んでください。"
	}
	if in.RatePerHour < 0 || in.RatePerHour > 1_000_000 {
		errs["rate_per_hour"] = "単価は 0〜1,000,000 円で入力してください。"
	}
	if len(errs) > 0 {
		return 0, biz.Invalid(errs)
	}
	var id int64
	err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		var name string
		query := `SELECT e.last_name || ' ' || e.first_name FROM employee e WHERE e.id = ? AND e.deleted_at IS NULL`
		args := []any{in.EmployeeID}
		if in.Scope != "" {
			query += " AND (" + in.Scope + ")"
			args = append(args, in.ScopeArgs...)
		}
		err := tx.QueryRowContext(ctx, query, args...).Scan(&name)
		if errors.Is(err, sql.ErrNoRows) {
			return biz.InvalidField("employee_id", "社員が見つかりません。選び直してください。")
		}
		if err != nil {
			return err
		}
		var trashed int
		err = tx.QueryRowContext(ctx, `SELECT id, deleted_at IS NOT NULL FROM labor_rate WHERE employee_id = ? AND effective_from = ?`,
			in.EmployeeID, in.EffectiveFrom).Scan(&id, &trashed)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			res, err := tx.ExecContext(ctx, `INSERT INTO labor_rate (employee_id, effective_from, rate_per_hour, created_at, created_by) VALUES (?, ?, ?, ?, ?)`,
				in.EmployeeID, in.EffectiveFrom, in.RatePerHour, timeutil.NowString(), actor.UserID)
			if err != nil {
				return err
			}
			if id, err = res.LastInsertId(); err != nil {
				return err
			}
		case err != nil:
			return err
		default:
			// 同じ社員・同じ適用開始日の単価がごみ箱にあれば、その行を使い直す（ごみ箱の記録は「戻した」にする）
			if _, err := tx.ExecContext(ctx, `UPDATE labor_rate SET rate_per_hour = ?, deleted_at = NULL WHERE id = ?`, in.RatePerHour, id); err != nil {
				return err
			}
			if trashed == 1 {
				if err := trash.Revived(ctx, tx, trash.KindLaborRate, id, actor); err != nil {
					return err
				}
			}
		}
		// 単価は給与に関わるため、操作履歴には金額を残さない
		return audit.Write(ctx, tx, actor.Entry(audit.ActionUpdate, "labor_rate", id,
			fmt.Sprintf("%s さんの労務費の単価（%s から）を登録しました", name, in.EffectiveFrom), nil))
	})
	return id, err
}

// DeleteRate は単価を削除する（ごみ箱へ。戻せる期限まで戻せる）。
func (s *Service) DeleteRate(ctx context.Context, id int64, actor biz.Actor) error {
	return s.db.Tx(ctx, func(tx *sql.Tx) error {
		var name, from string
		err := tx.QueryRowContext(ctx, `
            SELECT e.last_name || ' ' || e.first_name, r.effective_from FROM labor_rate r JOIN employee e ON e.id = r.employee_id
            WHERE r.id = ? AND r.deleted_at IS NULL`, id).Scan(&name, &from)
		if errors.Is(err, sql.ErrNoRows) {
			return store.ErrNotFound
		}
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE labor_rate SET deleted_at = ? WHERE id = ? AND deleted_at IS NULL`, timeutil.NowString(), id); err != nil {
			return err
		}
		if err := trash.Record(ctx, tx, trash.Entry{Kind: trash.KindLaborRate, RecordID: id,
			Label: fmt.Sprintf("%s さんの単価（%s から）", name, from), Actor: actor}); err != nil {
			return err
		}
		// 単価は給与に関わるため、操作履歴には金額を残さない
		return audit.Write(ctx, tx, actor.Entry(audit.ActionDelete, "labor_rate", id,
			fmt.Sprintf("%s さんの労務費の単価（%s から）を削除しました（ごみ箱へ）", name, from), nil))
	})
}

type rateRow struct {
	from string
	rate int64
}

// rateTable は社員ごとの単価（適用開始日の新しい順）。
type rateTable map[int64][]rateRow

func loadRates(ctx context.Context, q store.Queryer) (rateTable, error) {
	// ごみ箱に入れた単価は、原価の計算に使わない（前の単価、無ければ標準の単価になる）
	rows, err := q.QueryContext(ctx, `SELECT employee_id, effective_from, rate_per_hour FROM labor_rate
        WHERE deleted_at IS NULL ORDER BY employee_id, effective_from DESC`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	t := rateTable{}
	for rows.Next() {
		var emp int64
		var r rateRow
		if err := rows.Scan(&emp, &r.from, &r.rate); err != nil {
			return nil, err
		}
		t[emp] = append(t[emp], r)
	}
	return t, rows.Err()
}

// rate は社員のその日の単価を返す。社員の単価が無ければ標準の単価（own は false）。
func (t rateTable) rate(employeeID int64, date string, standard int64) (int64, bool) {
	for _, r := range t[employeeID] {
		if r.from <= date {
			return r.rate, true
		}
	}
	return standard, false
}

// LaborAmount は分 × 1 時間あたりの単価（1 円未満は四捨五入）。
func LaborAmount(minutes int, ratePerHour int64) int64 {
	return (int64(minutes)*ratePerHour + 30) / 60
}

// ExTax は税込の金額から消費税を除いた金額（1 円未満は四捨五入）。
func ExTax(amount int64, taxRate int) int64 {
	d := int64(100 + taxRate)
	return (amount*100 + d/2) / d
}

// ---------------------------------------------------------------------------
// 作業の記録
// ---------------------------------------------------------------------------

// WorkLog は作業の記録 1 件。
type WorkLog struct {
	ID           int64  `json:"id"`
	EmployeeID   int64  `json:"employee_id"`
	EmployeeName string `json:"employee_name"`
	WorkDate     string `json:"work_date"`
	ProjectID    int64  `json:"project_id"`
	ProjectNo    string `json:"project_no"`
	ProjectName  string `json:"project_name"`
	TaskID       *int64 `json:"task_id"`
	TaskName     string `json:"task_name"`
	Minutes      int    `json:"minutes"`
	Note         string `json:"note"`
	CreatedAt    string `json:"created_at"`
}

// WorkLogFilter は作業の記録の一覧の条件。
type WorkLogFilter struct {
	EmployeeID int64
	ProjectID  int64
	From       string
	To         string
	Limit      int
	Offset     int
	// Sort は並べ替えの指定（WorkLogSort の項目。ゼロ値はいつもの並び順）。見られる範囲の条件は変えない
	Sort SortSpec
	// Where・Args は、見てよい記録の条件（別名 w は作業の記録・e は社員・p は案件。opsscope.WorkLogClause などで、
	// 呼び出し側がリテラルの別名で作る）。空なら絞らない（業務の内部処理・テスト用）
	Where string
	Args  []any
}

// TeamRow は、社員 1 人の、期間の日ごとの作業時間（分）。
type TeamRow struct {
	EmployeeID   int64          `json:"employee_id"`
	Name         string         `json:"name"`
	Department   string         `json:"department"`
	Days         map[string]int `json:"days"`
	TotalMinutes int            `json:"total_minutes"`
}

// Team は、見てよい範囲の社員と、期間（from〜to）の日ごとの作業時間の合計を返す。
// scope・args は社員（別名 e）に対する範囲の条件（rbac.Visibility.DepartmentFilter で、呼び出し側がリテラルの列名で作る）。
// logWhere・logArgs は、数える作業の記録の条件（別名 w・e・p。opsscope.WorkLogClause。空なら絞らない）。一覧と同じ記録だけを数える
// （見られない案件の記録の時間を、合計に入れない）。
// 在籍中の社員は記録が無くても並べ（だれが記録していないかも分かるように）、退職した社員は期間に（見られる）記録があるときだけ並べる。
func (s *Service) Team(ctx context.Context, scope string, args []any, logWhere string, logArgs []any, from, to string) ([]TeamRow, error) {
	if logWhere == "" {
		logWhere = "1=1"
	}
	out, index, err := teamMembers(ctx, s.db.Read(), scope, args, logWhere, logArgs, from, to)
	if err != nil {
		return nil, err
	}
	qargs := append([]any{from, to}, args...)
	qargs = append(qargs, logArgs...)
	rows, err := s.db.Read().QueryContext(ctx, `
        SELECT w.employee_id, w.work_date, SUM(w.minutes)
        FROM work_log w
        JOIN employee e ON e.id = w.employee_id
        JOIN project p ON p.id = w.project_id
        WHERE w.deleted_at IS NULL AND w.work_date BETWEEN ? AND ? AND (`+scope+`) AND (`+logWhere+`)
        GROUP BY w.employee_id, w.work_date`, qargs...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id int64
		var day string
		var minutes int
		if err := rows.Scan(&id, &day, &minutes); err != nil {
			return nil, err
		}
		if i, ok := index[id]; ok {
			out[i].Days[day] = minutes
			out[i].TotalMinutes += minutes
		}
	}
	return out, rows.Err()
}

// teamMembers は、Team に並べる社員（部署の並び・社員番号の順）と、社員 ID から並びの位置を引く表を返す。
func teamMembers(ctx context.Context, q store.Queryer, scope string, args []any, logWhere string, logArgs []any, from, to string) ([]TeamRow, map[int64]int, error) {
	qargs := append(append([]any{}, args...), from, to)
	qargs = append(qargs, logArgs...)
	rows, err := q.QueryContext(ctx, `
        SELECT e.id, e.last_name || ' ' || e.first_name, COALESCE(d.name, '')
        FROM employee e
        LEFT JOIN department d ON d.id = e.department_id
        WHERE e.deleted_at IS NULL AND (`+scope+`)
          AND (e.status <> 'retired' OR EXISTS (
              SELECT 1 FROM work_log w JOIN project p ON p.id = w.project_id
              WHERE w.employee_id = e.id AND w.deleted_at IS NULL AND w.work_date BETWEEN ? AND ? AND (`+logWhere+`)))
        ORDER BY COALESCE(d.sort_order, 999999), e.employee_no, e.id`, qargs...)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []TeamRow{}
	index := map[int64]int{}
	for rows.Next() {
		r := TeamRow{Days: map[string]int{}}
		if err := rows.Scan(&r.EmployeeID, &r.Name, &r.Department); err != nil {
			return nil, nil, err
		}
		index[r.EmployeeID] = len(out)
		out = append(out, r)
	}
	return out, index, rows.Err()
}

// WorkLogs は作業の記録を返す（日付の新しい順）。
func (s *Service) WorkLogs(ctx context.Context, f WorkLogFilter) ([]WorkLog, error) {
	return workLogs(ctx, s.db.Read(), f)
}

func workLogs(ctx context.Context, q store.Queryer, f WorkLogFilter) ([]WorkLog, error) {
	where := []string{"w.deleted_at IS NULL"}
	var args []any
	if f.EmployeeID > 0 {
		where = append(where, "w.employee_id = ?")
		args = append(args, f.EmployeeID)
	}
	if f.ProjectID > 0 {
		where = append(where, "w.project_id = ?")
		args = append(args, f.ProjectID)
	}
	if f.From != "" {
		where = append(where, "w.work_date >= ?")
		args = append(args, f.From)
	}
	if f.To != "" {
		where = append(where, "w.work_date <= ?")
		args = append(args, f.To)
	}
	if f.Where != "" {
		where = append(where, "("+f.Where+")")
		args = append(args, f.Args...)
	}
	limit := f.Limit
	if limit <= 0 || limit > 2000 {
		limit = 500
	}
	rows, err := q.QueryContext(ctx, `
        SELECT w.id, w.employee_id, e.last_name || ' ' || e.first_name, w.work_date, w.project_id, p.project_no, p.name,
               w.task_id, COALESCE(t.name, ''), w.minutes, w.note, w.created_at
        FROM work_log w
        JOIN employee e ON e.id = w.employee_id
        JOIN project p ON p.id = w.project_id
        LEFT JOIN process_task t ON t.id = w.task_id
        WHERE `+strings.Join(where, " AND ")+`
        ORDER BY `+WorkLogSort.OrderBy(f.Sort)+` LIMIT ? OFFSET ?`, append(args, limit, f.Offset)...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []WorkLog{}
	for rows.Next() {
		var w WorkLog
		var task sql.NullInt64
		if err := rows.Scan(&w.ID, &w.EmployeeID, &w.EmployeeName, &w.WorkDate, &w.ProjectID, &w.ProjectNo, &w.ProjectName,
			&task, &w.TaskName, &w.Minutes, &w.Note, &w.CreatedAt); err != nil {
			return nil, err
		}
		if task.Valid {
			v := task.Int64
			w.TaskID = &v
		}
		out = append(out, w)
	}
	return out, rows.Err()
}

// Day は、社員のある日の勤怠の労働時間と、作業の記録（案件への割り当て）。
type Day struct {
	Date string `json:"date"`
	// AttendanceState は勤怠の記録の状態（none: 記録なし / open: 退勤前 / closed: 退勤済み）
	AttendanceState   string    `json:"attendance_state"`
	AttendanceMinutes *int      `json:"attendance_minutes"`
	LoggedMinutes     int       `json:"logged_minutes"`
	RemainingMinutes  *int      `json:"remaining_minutes"`
	ClosedPeriod      string    `json:"closed_period"`
	Logs              []WorkLog `json:"logs"`
}

// Day は、社員のある日の勤怠と作業の記録を返す（すべての記録。業務の内部処理・テスト用。画面は DayWith）。
func (s *Service) Day(ctx context.Context, employeeID int64, date string) (*Day, error) {
	return s.DayWith(ctx, employeeID, date, "", nil)
}

// DayWith は、Day のうち、見てよい記録（where・args。WorkLogFilter の Where と同じ別名）だけを並べ、記録済みの時間もその分で数える
// （一覧と同じ記録だけ）。
func (s *Service) DayWith(ctx context.Context, employeeID int64, date, where string, args []any) (*Day, error) {
	if !isDate(date) {
		return nil, biz.InvalidField("date", "日付の形が正しくありません。")
	}
	q := s.db.Read()
	d := &Day{Date: date, AttendanceState: "none"}
	var work int
	var clockOut sql.NullString
	err := q.QueryRowContext(ctx, `SELECT work_minutes, clock_out FROM attendance_day WHERE employee_id = ? AND work_date = ?`,
		employeeID, date).Scan(&work, &clockOut)
	switch {
	case errors.Is(err, sql.ErrNoRows):
	case err != nil:
		return nil, err
	case clockOut.Valid:
		d.AttendanceState = "closed"
		d.AttendanceMinutes = &work
	default:
		d.AttendanceState = "open"
	}
	logs, err := workLogs(ctx, q, WorkLogFilter{EmployeeID: employeeID, From: date, To: date, Where: where, Args: args})
	if err != nil {
		return nil, err
	}
	d.Logs = logs
	for _, l := range logs {
		d.LoggedMinutes += l.Minutes
	}
	if d.AttendanceMinutes != nil {
		rem := *d.AttendanceMinutes - d.LoggedMinutes
		d.RemainingMinutes = &rem
	}
	if d.ClosedPeriod, err = attendance.ClosedPeriod(ctx, q, employeeID, []string{date}); err != nil {
		return nil, err
	}
	return d, nil
}

// WorkLogInput は作業の記録の入力。
type WorkLogInput struct {
	EmployeeID int64
	WorkDate   string
	ProjectID  int64
	TaskID     *int64
	Minutes    int
	Note       string
	RequestKey string
	// Projects は、記録できる案件の範囲（案件を見る権限の範囲。選ぶ欄と同じ）。範囲の外の案件は、無い案件と同じ
	// 「案件が見つかりません」。nil なら限らない（業務の内部処理・テスト用）
	Projects *opsscope.Access
}

// checkDay は、締め済みの月でないこと、退勤済みの日なら勤怠の労働時間を超えないことを確かめる。
// CheckWorkDay は、作業の記録をその日に addMinutes 分足してよいか（締めた月でない・勤怠の労働時間を超えない）を確かめる
// （ごみ箱から作業の記録を戻すときにも、登録と同じ決まりで確かめる）。
func CheckWorkDay(ctx context.Context, tx *sql.Tx, employeeID int64, date string, addMinutes int) error {
	return checkDay(ctx, tx, employeeID, date, addMinutes)
}

func checkDay(ctx context.Context, tx *sql.Tx, employeeID int64, date string, addMinutes int) error {
	closed, err := attendance.ClosedPeriod(ctx, tx, employeeID, []string{date})
	if err != nil {
		return err
	}
	if closed != "" {
		return biz.State(CodeMonthClosed, fmt.Sprintf("%s の勤怠は締め済みのため、作業の記録を変えられません。", closed),
			"締めを解除してもらってから記録してください。")
	}
	if addMinutes <= 0 {
		return nil
	}
	var work int
	var clockOut sql.NullString
	err = tx.QueryRowContext(ctx, `SELECT work_minutes, clock_out FROM attendance_day WHERE employee_id = ? AND work_date = ?`,
		employeeID, date).Scan(&work, &clockOut)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && !clockOut.Valid) {
		// 勤怠の記録が無い日・退勤前の日は確かめない（勤怠の機能を使っていない会社もあるため）
		return nil
	}
	if err != nil {
		return err
	}
	var logged int
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(SUM(minutes), 0) FROM work_log WHERE employee_id = ? AND work_date = ? AND deleted_at IS NULL`,
		employeeID, date).Scan(&logged); err != nil {
		return err
	}
	if logged+addMinutes > work {
		return biz.State(CodeOverAttendance,
			fmt.Sprintf("この日の勤怠の労働時間（%s）を超えます（記録済み %s ＋ 今回 %s）。", HM(work), HM(logged), HM(addMinutes)),
			"作業時間を見直すか、勤怠の記録を先に直してください。")
	}
	return nil
}

// AddWorkLog は作業の記録を追加する。同じ request_key の再送は記録しない。
func (s *Service) AddWorkLog(ctx context.Context, in WorkLogInput, actor biz.Actor) (int64, error) {
	errs := map[string]string{}
	if !isDate(in.WorkDate) {
		errs["work_date"] = "作業した日を選んでください。"
	} else if in.WorkDate > s.today() {
		errs["work_date"] = "まだ来ていない日の作業は記録できません。"
	}
	if in.Minutes <= 0 || in.Minutes > 1440 {
		errs["minutes"] = "作業時間は 1 分〜24 時間で入力してください。"
	}
	if in.ProjectID <= 0 {
		errs["project_id"] = "案件を選んでください。"
	}
	if len([]rune(in.Note)) > 200 {
		errs["note"] = "メモは 200 文字以内にしてください。"
	}
	if len(errs) > 0 {
		return 0, biz.Invalid(errs)
	}
	var id int64
	err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		rid, found, err := biz.LookupRequestKey(ctx, tx, in.RequestKey, "work_log", actor.UserID)
		if err != nil {
			return err
		}
		if found {
			id = rid
			return nil
		}
		var pno, status string
		query := `SELECT p.project_no, p.status FROM project p WHERE p.id = ? AND p.deleted_at IS NULL`
		args := []any{in.ProjectID}
		if in.Projects != nil {
			c, ca := in.Projects.Clause(opsscope.Project, "p")
			query += " AND " + c
			args = append(args, ca...)
		}
		err = tx.QueryRowContext(ctx, query, args...).Scan(&pno, &status)
		if errors.Is(err, sql.ErrNoRows) {
			return biz.InvalidField("project_id", "案件が見つかりません。選び直してください。")
		}
		if err != nil {
			return err
		}
		if status == "cancelled" {
			return biz.State(CodeInvalidState, "中止した案件には作業を記録できません。", "案件の状態を確かめてください。")
		}
		if in.TaskID != nil && *in.TaskID != 0 {
			var n int
			if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM process_task WHERE id = ? AND project_id = ? AND deleted_at IS NULL`,
				*in.TaskID, in.ProjectID).Scan(&n); err != nil {
				return err
			}
			if n == 0 {
				return biz.InvalidField("task_id", "工程が見つかりません（別の案件の工程かもしれません）。選び直してください。")
			}
		}
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM employee WHERE id = ? AND deleted_at IS NULL`, in.EmployeeID).Scan(&n); err != nil {
			return err
		}
		if n == 0 {
			return biz.InvalidField("employee_id", "社員が見つかりません。")
		}
		if err := checkDay(ctx, tx, in.EmployeeID, in.WorkDate, in.Minutes); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `
            INSERT INTO work_log (employee_id, work_date, project_id, task_id, minutes, note, created_at, created_by)
            VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			in.EmployeeID, in.WorkDate, in.ProjectID, nz(in.TaskID), in.Minutes, strings.TrimSpace(in.Note), timeutil.NowString(), actor.UserID)
		if err != nil {
			return err
		}
		if id, err = res.LastInsertId(); err != nil {
			return err
		}
		if err := biz.SaveRequestKey(ctx, tx, in.RequestKey, "work_log", id, actor.UserID); err != nil {
			return err
		}
		return audit.Write(ctx, tx, actor.Entry(audit.ActionCreate, "work_log", id,
			fmt.Sprintf("%s の作業 %s を案件 %s に記録しました", in.WorkDate, HM(in.Minutes), pno), nil))
	})
	return id, err
}

// DeleteWorkLog は作業の記録を取り消す。ownerEmployeeID が 0 でなければ、その社員の記録だけを取り消せる。
func (s *Service) DeleteWorkLog(ctx context.Context, id, ownerEmployeeID int64, actor biz.Actor) error {
	return s.db.Tx(ctx, func(tx *sql.Tx) error {
		var emp int64
		var date string
		var minutes int
		err := tx.QueryRowContext(ctx, `SELECT employee_id, work_date, minutes FROM work_log WHERE id = ? AND deleted_at IS NULL`, id).
			Scan(&emp, &date, &minutes)
		if errors.Is(err, sql.ErrNoRows) {
			return store.ErrNotFound
		}
		if err != nil {
			return err
		}
		if ownerEmployeeID != 0 && emp != ownerEmployeeID {
			return store.ErrNotFound
		}
		if err := checkDay(ctx, tx, emp, date, 0); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE work_log SET deleted_at = ?, version = version + 1 WHERE id = ?`, timeutil.NowString(), id); err != nil {
			return err
		}
		var who string
		_ = tx.QueryRowContext(ctx, `SELECT last_name || ' ' || first_name FROM employee WHERE id = ?`, emp).Scan(&who)
		if err := trash.Record(ctx, tx, trash.Entry{Kind: trash.KindWorkLog, RecordID: id,
			Label: fmt.Sprintf("%s さんの %s の作業（%s）", who, date, HM(minutes)), Actor: actor}); err != nil {
			return err
		}
		return audit.Write(ctx, tx, actor.Entry(audit.ActionDelete, "work_log", id,
			fmt.Sprintf("%s の作業の記録（%s）を取り消しました（ごみ箱へ）", date, HM(minutes)), nil))
	})
}

// ---------------------------------------------------------------------------
// 手入力の直接費
// ---------------------------------------------------------------------------

// Entry は手入力の直接費（外注費など）1 件。金額は税抜。
type Entry struct {
	ID            int64  `json:"id"`
	ProjectID     int64  `json:"project_id"`
	SpentOn       string `json:"spent_on"`
	Category      string `json:"category"`
	CategoryLabel string `json:"category_label"`
	Description   string `json:"description"`
	Amount        int64  `json:"amount"`
	Note          string `json:"note"`
	CreatedBy     string `json:"created_by"`
	CreatedAt     string `json:"created_at"`
}

// EntryInput は直接費の入力。
type EntryInput struct {
	ProjectID   int64
	SpentOn     string
	Category    string
	Description string
	Amount      int64
	Note        string
	RequestKey  string
}

func entries(ctx context.Context, q store.Queryer, projectID int64) ([]Entry, error) {
	rows, err := q.QueryContext(ctx, `
        SELECT c.id, c.project_id, c.spent_on, c.category, c.description, c.amount, c.note, COALESCE(u.display_name, ''), c.created_at
        FROM cost_entry c LEFT JOIN app_user u ON u.id = c.created_by
        WHERE c.project_id = ? AND c.deleted_at IS NULL ORDER BY c.spent_on, c.id`, projectID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []Entry{}
	for rows.Next() {
		var e Entry
		if err := rows.Scan(&e.ID, &e.ProjectID, &e.SpentOn, &e.Category, &e.Description, &e.Amount, &e.Note, &e.CreatedBy, &e.CreatedAt); err != nil {
			return nil, err
		}
		e.CategoryLabel = entryCategoryLabels[e.Category]
		out = append(out, e)
	}
	return out, rows.Err()
}

// AddEntry は直接費を追加する。
func (s *Service) AddEntry(ctx context.Context, in EntryInput, actor biz.Actor) (int64, error) {
	errs := map[string]string{}
	if !isDate(in.SpentOn) {
		errs["spent_on"] = "日付を選んでください。"
	}
	if _, ok := entryCategoryLabels[in.Category]; !ok {
		errs["category"] = "区分を選んでください。"
	}
	desc := strings.TrimSpace(in.Description)
	if desc == "" || len([]rune(desc)) > 200 {
		errs["description"] = "内容を 200 文字以内で入力してください（例: 塗装の外注）。"
	}
	if in.Amount <= 0 || in.Amount > 100_000_000_000 {
		errs["amount"] = "金額は 1 円以上で入力してください。"
	}
	if len(errs) > 0 {
		return 0, biz.Invalid(errs)
	}
	var id int64
	err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		rid, found, err := biz.LookupRequestKey(ctx, tx, in.RequestKey, "cost_entry", actor.UserID)
		if err != nil {
			return err
		}
		if found {
			id = rid
			return nil
		}
		var pno, status string
		err = tx.QueryRowContext(ctx, `SELECT project_no, status FROM project WHERE id = ? AND deleted_at IS NULL`, in.ProjectID).Scan(&pno, &status)
		if errors.Is(err, sql.ErrNoRows) {
			return store.ErrNotFound
		}
		if err != nil {
			return err
		}
		if status == "cancelled" {
			return biz.State(CodeInvalidState, "中止した案件には原価を追加できません。", "案件の状態を確かめてください。")
		}
		res, err := tx.ExecContext(ctx, `
            INSERT INTO cost_entry (project_id, spent_on, category, description, amount, note, created_at, created_by)
            VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			in.ProjectID, in.SpentOn, in.Category, desc, in.Amount, strings.TrimSpace(in.Note), timeutil.NowString(), actor.UserID)
		if err != nil {
			return err
		}
		if id, err = res.LastInsertId(); err != nil {
			return err
		}
		if err := biz.SaveRequestKey(ctx, tx, in.RequestKey, "cost_entry", id, actor.UserID); err != nil {
			return err
		}
		return audit.Write(ctx, tx, actor.Entry(audit.ActionCreate, "cost_entry", id,
			fmt.Sprintf("案件 %s に%s「%s」%d 円を追加しました", pno, entryCategoryLabels[in.Category], desc, in.Amount), nil))
	})
	return id, err
}

// DeleteEntry は直接費を取り消す。
func (s *Service) DeleteEntry(ctx context.Context, projectID, id int64, actor biz.Actor) error {
	return s.db.Tx(ctx, func(tx *sql.Tx) error {
		var desc string
		err := tx.QueryRowContext(ctx, `SELECT description FROM cost_entry WHERE id = ? AND project_id = ? AND deleted_at IS NULL`, id, projectID).Scan(&desc)
		if errors.Is(err, sql.ErrNoRows) {
			return store.ErrNotFound
		}
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE cost_entry SET deleted_at = ?, version = version + 1 WHERE id = ?`, timeutil.NowString(), id); err != nil {
			return err
		}
		var pno string
		_ = tx.QueryRowContext(ctx, `SELECT project_no FROM project WHERE id = ?`, projectID).Scan(&pno)
		if err := trash.Record(ctx, tx, trash.Entry{Kind: trash.KindCostEntry, RecordID: id, Label: desc,
			Origin: "案件 " + pno + " の原価", Actor: actor}); err != nil {
			return err
		}
		return audit.Write(ctx, tx, actor.Entry(audit.ActionDelete, "cost_entry", id, "原価「"+desc+"」を取り消しました（ごみ箱へ）", nil))
	})
}

// ---------------------------------------------------------------------------
// 集計（案件ごとの原価と粗利）
// ---------------------------------------------------------------------------

// Bucket は予定と実績を並べる原価の区分。
type Bucket struct {
	Key    string `json:"key"`
	Label  string `json:"label"`
	Budget int64  `json:"budget"`
	Actual int64  `json:"actual"`
}

// LaborLine は社員ごとの作業時間と労務費。
type LaborLine struct {
	EmployeeID   int64  `json:"employee_id"`
	EmployeeName string `json:"employee_name"`
	Minutes      int    `json:"minutes"`
	Amount       int64  `json:"amount"`
	// UsesStandard は、社員ごとの単価が無く標準の単価で計算した分があること
	UsesStandard bool `json:"uses_standard"`
}

// MaterialLine は品目ごとの材料の使用。
type MaterialLine struct {
	ItemID        int64  `json:"item_id"`
	ItemCode      string `json:"item_code"`
	ItemName      string `json:"item_name"`
	Unit          string `json:"unit"`
	QuantityMilli int64  `json:"quantity_milli"`
	Amount        int64  `json:"amount"`
}

// ExpenseLine は案件に入った経費の明細。
type ExpenseLine struct {
	ClaimID       int64  `json:"claim_id"`
	ClaimNo       string `json:"claim_no"`
	EmployeeName  string `json:"employee_name"`
	SpentOn       string `json:"spent_on"`
	CategoryLabel string `json:"category_label"`
	Description   string `json:"description"`
	// Amount は税込の金額、CostAmount は原価に入れた金額（設定により税抜）
	Amount     int64 `json:"amount"`
	CostAmount int64 `json:"cost_amount"`
}

// Report は案件の原価と粗利。
type Report struct {
	ProjectID      int64  `json:"project_id"`
	ProjectNo      string `json:"project_no"`
	ProjectName    string `json:"project_name"`
	CustomerName   string `json:"customer_name"`
	Status         string `json:"status"`
	StatusLabel    string `json:"status_label"`
	DueOn          string `json:"due_on"`
	Revenue        int64  `json:"revenue"`
	MaterialStock  int64  `json:"material_stock"`
	MaterialManual int64  `json:"material_manual"`
	Labor          int64  `json:"labor"`
	LaborMinutes   int    `json:"labor_minutes"`
	ExpenseClaims  int64  `json:"expense_claims"`
	ExpenseManual  int64  `json:"expense_manual"`
	Outsource      int64  `json:"outsource"`
	// PurchaseMaterial / PurchaseOutsource / PurchaseExpense は、仕入から入った実績原価
	// （在庫を通さないものだけ。在庫品は案件へ出したときに MaterialStock で入る）
	PurchaseMaterial  int64 `json:"purchase_material"`
	PurchaseOutsource int64 `json:"purchase_outsource"`
	PurchaseExpense   int64 `json:"purchase_expense"`
	// OrderCommitted は、発注したがまだ仕入になっていない金額（**予定**。原価には入れない）
	OrderCommitted int64 `json:"order_committed"`
	TotalCost      int64 `json:"total_cost"`
	GrossProfit    int64 `json:"gross_profit"`
	// MarginPermille は粗利率（1000 分率）。売上が 0 のときは nil
	MarginPermille *int64         `json:"margin_permille"`
	BudgetTotal    int64          `json:"budget_total"`
	Buckets        []Bucket       `json:"buckets"`
	LaborLines     []LaborLine    `json:"labor_lines,omitempty"`
	MaterialLines  []MaterialLine `json:"material_lines,omitempty"`
	ExpenseLines   []ExpenseLine  `json:"expense_lines,omitempty"`
	Entries        []Entry        `json:"entries,omitempty"`
	// PurchaseLines は仕入から入った原価の明細、OrderCommits は発注済みでまだ仕入になっていないぶん
	PurchaseLines  []PurchaseLine `json:"purchase_lines,omitempty"`
	OrderCommits   []OrderCommit  `json:"order_commits,omitempty"`
	ExpenseTaxMode string         `json:"expense_tax_mode"`
	// ZeroRateMinutes は単価が 0 円のまま計算した作業の分（単価の設定を促す）
	ZeroRateMinutes int `json:"zero_rate_minutes"`
}

func materialLines(ctx context.Context, q store.Queryer, projectID int64) ([]MaterialLine, error) {
	rows, err := q.QueryContext(ctx, `
        SELECT i.id, i.code, i.name, i.unit, SUM(-m.quantity_milli), SUM(m.amount)
        FROM stock_move m JOIN item i ON i.id = m.item_id
        WHERE m.project_id = ? AND m.kind IN ('use', 'issue')
          AND NOT EXISTS (SELECT 1 FROM stock_move r WHERE r.reverses_id = m.id)
        GROUP BY i.id ORDER BY i.code`, projectID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []MaterialLine{}
	for rows.Next() {
		var ml MaterialLine
		if err := rows.Scan(&ml.ItemID, &ml.ItemCode, &ml.ItemName, &ml.Unit, &ml.QuantityMilli, &ml.Amount); err != nil {
			return nil, err
		}
		out = append(out, ml)
	}
	return out, rows.Err()
}

type logRow struct {
	emp     int64
	name    string
	date    string
	minutes int
}

func projectLogs(ctx context.Context, q store.Queryer, projectID int64) ([]logRow, error) {
	rows, err := q.QueryContext(ctx, `
        SELECT w.employee_id, e.last_name || ' ' || e.first_name, w.work_date, w.minutes
        FROM work_log w JOIN employee e ON e.id = w.employee_id
        WHERE w.project_id = ? AND w.deleted_at IS NULL ORDER BY e.employee_no, e.id, w.work_date`, projectID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []logRow
	for rows.Next() {
		var r logRow
		if err := rows.Scan(&r.emp, &r.name, &r.date, &r.minutes); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func projectExpenses(ctx context.Context, q store.Queryer, projectID int64, taxMode string) ([]ExpenseLine, error) {
	rows, err := q.QueryContext(ctx, `
        SELECT c.id, c.claim_no, e.last_name || ' ' || e.first_name, l.spent_on, l.category, l.description, l.amount, l.tax_rate
        FROM expense_line l
        JOIN expense_claim c ON c.id = l.claim_id
        JOIN employee e ON e.id = c.employee_id
        WHERE l.project_id = ? AND c.deleted_at IS NULL AND c.status IN ('approved', 'paid')
        ORDER BY l.spent_on, c.claim_no, l.line_no`, projectID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []ExpenseLine{}
	for rows.Next() {
		var x ExpenseLine
		var category string
		var taxRate int
		if err := rows.Scan(&x.ClaimID, &x.ClaimNo, &x.EmployeeName, &x.SpentOn, &category, &x.Description, &x.Amount, &taxRate); err != nil {
			return nil, err
		}
		x.CategoryLabel = expense.CategoryLabel(category)
		x.CostAmount = x.Amount
		if taxMode != "include" {
			x.CostAmount = ExTax(x.Amount, taxRate)
		}
		out = append(out, x)
	}
	return out, rows.Err()
}

func compute(ctx context.Context, q store.Queryer, st Settings, rates rateTable, projectID int64, withLines bool) (*Report, error) {
	r := &Report{ProjectID: projectID, ExpenseTaxMode: st.ExpenseTaxMode}
	var bm, bl, be, bo int64
	err := q.QueryRowContext(ctx, `
        SELECT p.project_no, p.name, COALESCE(c.name, ''), p.status, COALESCE(p.due_on, ''), p.revenue_amount,
               p.budget_material, p.budget_labor, p.budget_expense, p.budget_outsource
        FROM project p LEFT JOIN customer c ON c.id = p.customer_id
        WHERE p.id = ? AND p.deleted_at IS NULL`, projectID).
		Scan(&r.ProjectNo, &r.ProjectName, &r.CustomerName, &r.Status, &r.DueOn, &r.Revenue, &bm, &bl, &be, &bo)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, store.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	r.StatusLabel = project.StatusLabel(r.Status)

	materials, err := materialLines(ctx, q, projectID)
	if err != nil {
		return nil, err
	}
	for _, m := range materials {
		r.MaterialStock += m.Amount
	}

	logs, err := projectLogs(ctx, q, projectID)
	if err != nil {
		return nil, err
	}
	var labor []LaborLine
	index := map[int64]int{}
	for _, l := range logs {
		rate, own := rates.rate(l.emp, l.date, st.StandardLaborRate)
		amount := LaborAmount(l.minutes, rate)
		i, ok := index[l.emp]
		if !ok {
			i = len(labor)
			index[l.emp] = i
			labor = append(labor, LaborLine{EmployeeID: l.emp, EmployeeName: l.name})
		}
		labor[i].Minutes += l.minutes
		labor[i].Amount += amount
		if !own {
			labor[i].UsesStandard = true
		}
		if rate == 0 {
			r.ZeroRateMinutes += l.minutes
		}
		r.Labor += amount
		r.LaborMinutes += l.minutes
	}

	expenses, err := projectExpenses(ctx, q, projectID, st.ExpenseTaxMode)
	if err != nil {
		return nil, err
	}
	for _, x := range expenses {
		r.ExpenseClaims += x.CostAmount
	}

	manual, err := entries(ctx, q, projectID)
	if err != nil {
		return nil, err
	}
	for _, e := range manual {
		switch e.Category {
		case "outsource":
			r.Outsource += e.Amount
		case "material":
			r.MaterialManual += e.Amount
		default:
			r.ExpenseManual += e.Amount
		}
	}

	// 購買から（**仕入を計上したものだけ**。発注は予定、支払は二重になるので入れない。
	// 在庫品は、案件へ出したときの材料費〈MaterialStock〉で入るので、ここには入らない）
	pl, err := purchaseLines(ctx, q, projectID)
	if err != nil {
		return nil, err
	}
	for _, x := range pl {
		switch x.Category {
		case "outsource":
			r.PurchaseOutsource += x.Amount
		case "material":
			r.PurchaseMaterial += x.Amount
		default:
			r.PurchaseExpense += x.Amount
		}
	}
	// 発注したが、まだ仕入になっていないぶん（**予定**。原価には足さない）
	commits, err := orderCommits(ctx, q, projectID)
	if err != nil {
		return nil, err
	}
	for _, c := range commits {
		r.OrderCommitted += c.Remaining
	}

	r.TotalCost = r.MaterialStock + r.MaterialManual + r.Labor + r.ExpenseClaims + r.ExpenseManual + r.Outsource +
		r.PurchaseMaterial + r.PurchaseOutsource + r.PurchaseExpense
	r.GrossProfit = r.Revenue - r.TotalCost
	if r.Revenue > 0 {
		m := r.GrossProfit * 1000 / r.Revenue
		r.MarginPermille = &m
	}
	r.BudgetTotal = bm + bl + be + bo
	r.Buckets = []Bucket{
		{Key: "material", Label: "材料費", Budget: bm, Actual: r.MaterialStock + r.MaterialManual + r.PurchaseMaterial},
		{Key: "labor", Label: "労務費", Budget: bl, Actual: r.Labor},
		{Key: "expense", Label: "経費", Budget: be, Actual: r.ExpenseClaims + r.ExpenseManual + r.PurchaseExpense},
		{Key: "outsource", Label: "外注費", Budget: bo, Actual: r.Outsource + r.PurchaseOutsource},
	}
	if withLines {
		r.MaterialLines, r.LaborLines, r.ExpenseLines, r.Entries = materials, labor, expenses, manual
		r.PurchaseLines, r.OrderCommits = pl, commits
		if r.LaborLines == nil {
			r.LaborLines = []LaborLine{}
		}
	}
	return r, nil
}

// Report は案件の原価と粗利を返す（明細つき）。
func (s *Service) Report(ctx context.Context, projectID int64) (*Report, error) {
	q := s.db.Read()
	st, err := loadSettings(ctx, q)
	if err != nil {
		return nil, err
	}
	rates, err := loadRates(ctx, q)
	if err != nil {
		return nil, err
	}
	return compute(ctx, q, st, rates, projectID, true)
}

// ReportsFor は、指定した案件ごとの売上・原価・粗利を返す（明細なし。案件の一覧の出力用）。見つからない案件は含めない。
func (s *Service) ReportsFor(ctx context.Context, ids []int64) (map[int64]Report, error) {
	q := s.db.Read()
	st, err := loadSettings(ctx, q)
	if err != nil {
		return nil, err
	}
	rates, err := loadRates(ctx, q)
	if err != nil {
		return nil, err
	}
	out := make(map[int64]Report, len(ids))
	for _, id := range ids {
		r, err := compute(ctx, q, st, rates, id, false)
		if errors.Is(err, store.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		out[id] = *r
	}
	return out, nil
}

// SummaryFilter は案件別の粗利の一覧の条件。
type SummaryFilter struct {
	Status   string
	OpenOnly bool
	// Access は、数える案件の範囲（原価を見る権限の範囲。opsscope）。nil なら限らない（業務の内部処理・テスト用）
	Access *opsscope.Access
}

// Summary は案件ごとの売上・原価・粗利を返す（明細なし）。
func (s *Service) Summary(ctx context.Context, f SummaryFilter) ([]Report, error) {
	q := s.db.Read()
	st, err := loadSettings(ctx, q)
	if err != nil {
		return nil, err
	}
	rates, err := loadRates(ctx, q)
	if err != nil {
		return nil, err
	}
	where := []string{"p.deleted_at IS NULL"}
	var args []any
	if f.Access != nil {
		c, a := f.Access.Clause(opsscope.Project, "p")
		where = append(where, c)
		args = append(args, a...)
	}
	if f.Status != "" {
		where = append(where, "p.status = ?")
		args = append(args, f.Status)
	}
	if f.OpenOnly {
		where = append(where, "p.status IN ('planning', 'active', 'on_hold')")
	}
	ids, err := func() ([]int64, error) {
		rows, err := q.QueryContext(ctx, `SELECT p.id FROM project p WHERE `+strings.Join(where, " AND ")+`
            ORDER BY COALESCE(p.start_on, p.created_at) DESC, p.id DESC LIMIT 500`, args...)
		if err != nil {
			return nil, err
		}
		defer func() { _ = rows.Close() }()
		var out []int64
		for rows.Next() {
			var id int64
			if err := rows.Scan(&id); err != nil {
				return nil, err
			}
			out = append(out, id)
		}
		return out, rows.Err()
	}()
	if err != nil {
		return nil, err
	}
	out := []Report{}
	for _, id := range ids {
		r, err := compute(ctx, q, st, rates, id, false)
		if err != nil {
			return nil, err
		}
		out = append(out, *r)
	}
	return out, nil
}
