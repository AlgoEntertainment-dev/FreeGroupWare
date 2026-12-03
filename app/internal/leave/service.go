// Package leave は休暇（種類・付与・申請と承認・取得・残日数・年5日の取得・管理簿）を扱う。
//
// 原則
//   - 日数は 1000 = 1 日（半日は 500）の整数で持つ（小数の誤差を出さない）
//   - 年次有給休暇の付与日数・時効・年5日は法令ルールマスター（package legal）の値を使う
//   - 付与は管理者が確かめて行う。出勤率 8 割の要件は、システムに入る前の出勤の状況が
//     分からないため自動では判断しない（付与の提案を出し、管理者の確認を必須にする）
//   - 取得は古い付与から先に使う。付与の日数を超えて使わない（DB のトリガでも拒否する）
//   - 締めた月に入る日の申請・承認・取消はできない（勤怠と食い違わないように）
package leave

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"gyomu/app/internal/approval"
	"gyomu/app/internal/biz"
	"gyomu/app/internal/store"
	"gyomu/app/internal/timeutil"
)

// TargetLeave は休暇の申請の承認対象（approval_target_type.code）。
const TargetLeave = "leave_request"

// CodeAnnual は年次有給休暇の種類のコード。
const CodeAnnual = "annual"

// StateError の種類。
const (
	CodeOverBalance  = "over_balance"
	CodeInvalidState = "invalid_state"
	CodeNoWorkday    = "no_workday"
	CodeOverlap      = "overlap"
	CodeMonthClosed  = "month_closed"
	CodeHasUsage     = "has_usage"
	CodeDuplicate    = "duplicate_grant"
	CodeNoEmployee   = "no_employee"
)

var loc = timeutil.JST

// Service は休暇の窓口。権限の確認は呼び出し側（HTTP 層）で行う。
type Service struct {
	db       *store.DB
	approval *approval.Engine
	now      func() time.Time
}

// NewService を作る。休暇の申請の承認結果を反映する受け口も登録する。
func NewService(db *store.DB, engine *approval.Engine) *Service {
	registerHooks()
	return &Service{db: db, approval: engine, now: timeutil.Now}
}

// SetClock はテスト用に時計を差し替える。
func (s *Service) SetClock(fn func() time.Time) { s.now = fn }

func (s *Service) today() string { return timeutil.DateIn(s.now(), loc) }

// ApprovalRequired は休暇の申請に承認が必要な設定かを返す。
func (s *Service) ApprovalRequired(ctx context.Context) bool {
	if s.approval == nil {
		return false
	}
	ok, err := s.approval.IsRequired(ctx, TargetLeave)
	return err == nil && ok
}

// ---------------------------------------------------------------------------
// 休暇の種類
// ---------------------------------------------------------------------------

// Type は休暇の種類。
type Type struct {
	ID          int64  `json:"id"`
	Code        string `json:"code"`
	Name        string `json:"name"`
	Paid        bool   `json:"paid"`
	UsesBalance bool   `json:"uses_balance"`
	AllowHalf   bool   `json:"allow_half"`
	SortOrder   int    `json:"sort_order"`
	IsActive    bool   `json:"is_active"`
	// RequestKey は登録の送信の識別子（押し直しで二重に登録しない。画面へは返さない）。
	RequestKey string `json:"-"`
}

const typeColumns = `id, code, name, paid, uses_balance, allow_half, sort_order, is_active`

func scanType(sc interface{ Scan(...any) error }) (Type, error) {
	var t Type
	var paid, uses, half, active int
	err := sc.Scan(&t.ID, &t.Code, &t.Name, &paid, &uses, &half, &t.SortOrder, &active)
	t.Paid, t.UsesBalance, t.AllowHalf, t.IsActive = paid == 1, uses == 1, half == 1, active == 1
	return t, err
}

func loadTypes(ctx context.Context, q store.Queryer, activeOnly bool) ([]Type, error) {
	where := ""
	if activeOnly {
		where = "WHERE is_active = 1"
	}
	rows, err := q.QueryContext(ctx, `SELECT `+typeColumns+` FROM leave_type `+where+` ORDER BY sort_order, id`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []Type{}
	for rows.Next() {
		t, err := scanType(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

func loadType(ctx context.Context, q store.Queryer, id int64) (*Type, error) {
	t, err := scanType(q.QueryRowContext(ctx, `SELECT `+typeColumns+` FROM leave_type WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, biz.InvalidField("type_id", "休暇の種類を選んでください。")
	}
	if err != nil {
		return nil, err
	}
	return &t, nil
}

func typeByCode(ctx context.Context, q store.Queryer, code string) (*Type, error) {
	t, err := scanType(q.QueryRowContext(ctx, `SELECT `+typeColumns+` FROM leave_type WHERE code = ?`, code))
	if err != nil {
		return nil, err
	}
	return &t, nil
}

// Types は休暇の種類を返す。
func (s *Service) Types(ctx context.Context, activeOnly bool) ([]Type, error) {
	return loadTypes(ctx, s.db.Read(), activeOnly)
}

// ---------------------------------------------------------------------------
// 社員
// ---------------------------------------------------------------------------

// Employee は休暇の画面に出す社員の情報。
type Employee struct {
	ID            int64  `json:"id"`
	EmployeeNo    string `json:"employee_no"`
	Name          string `json:"name"`
	DepartmentID  *int64 `json:"department_id"`
	Department    string `json:"department"`
	Status        string `json:"status"`
	HiredOn       string `json:"hired_on"`
	WeeklyDays    int    `json:"weekly_days"`
	WeeklyMinutes int    `json:"weekly_minutes"`
}

const employeeColumns = `e.id, e.employee_no, e.last_name || ' ' || e.first_name, e.department_id,
        COALESCE(d.name, ''), e.status, COALESCE(e.hired_on, ''), e.weekly_work_days, e.weekly_work_minutes`

func scanEmployee(sc interface{ Scan(...any) error }) (Employee, error) {
	var e Employee
	var dept sql.NullInt64
	err := sc.Scan(&e.ID, &e.EmployeeNo, &e.Name, &dept, &e.Department, &e.Status, &e.HiredOn, &e.WeeklyDays, &e.WeeklyMinutes)
	if dept.Valid {
		v := dept.Int64
		e.DepartmentID = &v
	}
	return e, err
}

func loadEmployee(ctx context.Context, q store.Queryer, id int64) (*Employee, error) {
	e, err := scanEmployee(q.QueryRowContext(ctx, `
        SELECT `+employeeColumns+` FROM employee e LEFT JOIN department d ON d.id = e.department_id
        WHERE e.id = ? AND e.deleted_at IS NULL`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, biz.State(CodeNoEmployee, "社員の情報が見つかりません。", "社員名簿を確認してください。")
	}
	if err != nil {
		return nil, err
	}
	return &e, nil
}

// ---------------------------------------------------------------------------
// DB のエラー・再送の検出
// ---------------------------------------------------------------------------

func translateDBError(err error) error {
	if err == nil {
		return nil
	}
	msg := err.Error()
	switch {
	case strings.Contains(msg, "over_balance"):
		return biz.State(CodeOverBalance, "付与された日数を超えて休暇を使うことはできません。", "残りの日数を確かめてください。")
	case strings.Contains(msg, "ux_leave_grant_day") || strings.Contains(msg, "leave_grant.employee_id"):
		return biz.State(CodeDuplicate, "同じ日付の付与がすでにあります。", "付与の一覧で確かめてください。")
	case strings.Contains(msg, "month_closed"):
		return biz.State(CodeMonthClosed, "この月の勤怠は締め済みのため、変更できません。", "管理者に締めの解除を依頼してください。")
	}
	return err
}

// lookupRequestKey・saveRequestKey の決まりは biz.LookupRequestKey（ほかの人のキーは断る）。
func lookupRequestKey(ctx context.Context, tx *sql.Tx, key, resourceType string, actor int64) (int64, bool, error) {
	return biz.LookupRequestKey(ctx, tx, key, resourceType, actor)
}

func saveRequestKey(ctx context.Context, tx *sql.Tx, key, resourceType string, id, actor int64) error {
	return biz.SaveRequestKey(ctx, tx, key, resourceType, id, actor)
}

// ---------------------------------------------------------------------------
// 日付の補助
// ---------------------------------------------------------------------------

var weekdayJP = []string{"日", "月", "火", "水", "木", "金", "土"}

func parseDate(s string) (time.Time, bool) {
	t, err := time.Parse(timeutil.DateLayout, s)
	return t, err == nil && len(s) == 10
}

func addDays(date string, n int) string {
	t, ok := parseDate(date)
	if !ok {
		return date
	}
	return t.AddDate(0, 0, n).Format(timeutil.DateLayout)
}

// jpDate は「9/3(水)」の形にする。
func jpDate(date string) string {
	t, ok := parseDate(date)
	if !ok {
		return date
	}
	return t.Format("1/2") + "(" + weekdayJP[int(t.Weekday())] + ")"
}

// jpDateYear は年を含めて「2027/8/31(火)」の形にする（年をまたぐ期限を取り違えないように）。
func jpDateYear(date string) string {
	t, ok := parseDate(date)
	if !ok {
		return date
	}
	return t.Format("2006/1/2") + "(" + weekdayJP[int(t.Weekday())] + ")"
}

// anniversary は base から months か月後の応当日を返す。応当日が無い月（例: 8/31 の 6 か月後）は、
// その翌月の 1 日にする（期間はその月の末日で満了し、翌日から権利が生じるため。民法第143条の考え方）。
func anniversary(base time.Time, months int) time.Time {
	y, m, d := base.Date()
	first := time.Date(y, m+time.Month(months), 1, 0, 0, 0, 0, time.UTC)
	last := time.Date(first.Year(), first.Month()+1, 0, 0, 0, 0, 0, time.UTC).Day()
	if d > last {
		return first.AddDate(0, 1, 0)
	}
	return time.Date(first.Year(), first.Month(), d, 0, 0, 0, 0, time.UTC)
}

// DaysText は 1000 = 1 日の値を「1.5日」の形にする。
func DaysText(milli int) string {
	sign := ""
	if milli < 0 {
		sign, milli = "-", -milli
	}
	whole, frac := milli/1000, (milli%1000)/100
	if frac == 0 {
		return fmt.Sprintf("%s%d日", sign, whole)
	}
	return fmt.Sprintf("%s%d.%d日", sign, whole, frac)
}

// UnitLabel は取り方の表示名を返す。
func UnitLabel(u string) string {
	switch u {
	case "am":
		return "午前半休"
	case "pm":
		return "午後半休"
	}
	return "1日"
}

func periodText(start, end, unit string) string {
	if start == end {
		if unit != "full" {
			return jpDate(start) + " " + UnitLabel(unit)
		}
		return jpDate(start)
	}
	return jpDate(start) + "〜" + jpDate(end)
}
