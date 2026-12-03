// Package attendance は勤怠（打刻・勤務表・修正申請・月次の締め・36 協定の確認）を扱う。
//
// 原則
//   - 打刻の時刻はサーバーの時計で決める（利用者の端末の時計を使わない）
//   - 打刻の記録は追記のみ。直すときは修正申請（承認）か管理者の修正で行い、履歴を残す
//   - 計算に使う法令の値は法令ルールマスター（package legal）から読み、会社の設定と分けて持つ
//   - 締めた月の勤怠は変更させない（アプリで確かめ、DB のトリガでも拒否する）
//   - 警告は断定せず、根拠（条文と確認日）を添える。完全な法令適合は保証しない
package attendance

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"gyomu/app/internal/approval"
	"gyomu/app/internal/biz"
	"gyomu/app/internal/store"
	"gyomu/app/internal/timeutil"
)

// TargetCorrection は勤怠の修正申請の承認対象（approval_target_type.code）。
const TargetCorrection = "attendance_correction"

// StateError の種類。画面とテストが区別に使う。
const (
	CodeMonthClosed   = "month_closed"
	CodeAlreadyIn     = "already_in"
	CodeAlreadyOut    = "already_out"
	CodeNotIn         = "not_in"
	CodeOnBreak       = "already_on_break"
	CodeNotOnBreak    = "not_on_break"
	CodeStaleOpen     = "stale_open"
	CodePending       = "correction_pending"
	CodeNoEmployee    = "no_employee"
	CodeRetired       = "retired"
	CodeNotReopenable = "not_reopenable"
	CodeInvalidState  = "invalid_state"
	CodeClosingLocked = "closing_day_locked"
	// CodeUnsupportedSystem は、未対応の労働時間制の会社が、確認の印なしで月を締めようとしたこと。
	CodeUnsupportedSystem = "unsupported_work_system"
)

// Disclaimer は勤怠の画面に常に添える説明。
const Disclaimer = "この機能は、労働時間の確認と設定を支援するものです。完全な法令適合を保証するものではありません。" +
	"業種・事業の規模・労働時間制によって適用される内容が異なるため、実際の運用は社会保険労務士などの専門家にご確認ください。"

// loc は勤怠の日付と時刻を判断するタイムゾーン。
var loc = timeutil.JST

// Service は勤怠の窓口。権限の確認は呼び出し側（HTTP 層）で行い、
// ここでは「業務として許される操作か」（締め・打刻の順序・承認）を確かめる。
type Service struct {
	db       *store.DB
	approval *approval.Engine
	now      func() time.Time
}

// NewService を作る。修正申請の承認結果を勤怠へ反映する受け口も登録する。
func NewService(db *store.DB, engine *approval.Engine) *Service {
	registerHooks()
	return &Service{db: db, approval: engine, now: timeutil.Now}
}

// SetClock はテスト用に時計を差し替える。
func (s *Service) SetClock(fn func() time.Time) { s.now = fn }

func (s *Service) today() string { return timeutil.DateIn(s.now(), loc) }

// ApprovalRequired は修正申請に承認が必要な設定かを返す。
func (s *Service) ApprovalRequired(ctx context.Context) bool {
	if s.approval == nil {
		return false
	}
	ok, err := s.approval.IsRequired(ctx, TargetCorrection)
	return err == nil && ok
}

// ---------------------------------------------------------------------------
// 社員
// ---------------------------------------------------------------------------

// EmployeeRef は画面に出す社員の情報。
type EmployeeRef struct {
	ID           int64  `json:"id"`
	EmployeeNo   string `json:"employee_no"`
	Name         string `json:"name"`
	DepartmentID *int64 `json:"department_id"`
	Department   string `json:"department"`
	Status       string `json:"status"`
	HiredOn      string `json:"hired_on"`
	RetiredOn    string `json:"retired_on"`
	// EmploymentType は雇用区分（勤務の型の「雇用区分の標準」を決める）
	EmploymentType      string `json:"employment_type"`
	EmploymentTypeLabel string `json:"employment_type_label"`
}

const employeeColumns = `e.id, e.employee_no, e.last_name || ' ' || e.first_name, e.department_id,
        COALESCE(d.name, ''), e.status, COALESCE(e.hired_on, ''), COALESCE(e.retired_on, ''), e.employment_type`

func scanEmployee(sc interface{ Scan(...any) error }) (EmployeeRef, error) {
	var e EmployeeRef
	var dept sql.NullInt64
	err := sc.Scan(&e.ID, &e.EmployeeNo, &e.Name, &dept, &e.Department, &e.Status, &e.HiredOn, &e.RetiredOn, &e.EmploymentType)
	if dept.Valid {
		v := dept.Int64
		e.DepartmentID = &v
	}
	e.EmploymentTypeLabel = EmploymentTypeLabel(e.EmploymentType)
	return e, err
}

func loadEmployee(ctx context.Context, q store.Queryer, id int64) (*EmployeeRef, error) {
	e, err := scanEmployee(q.QueryRowContext(ctx, `
        SELECT `+employeeColumns+`
        FROM employee e LEFT JOIN department d ON d.id = e.department_id
        WHERE e.id = ? AND e.deleted_at IS NULL`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, biz.State(CodeNoEmployee, "社員の情報が見つかりません。", "社員名簿を確認してください。")
	}
	if err != nil {
		return nil, err
	}
	return &e, nil
}

// ensureWorking は打刻できる社員か（退職していないか）を確かめる。
func ensureWorking(ctx context.Context, q store.Queryer, id int64) (*EmployeeRef, error) {
	e, err := loadEmployee(ctx, q, id)
	if err != nil {
		return nil, err
	}
	if e.Status == "retired" {
		return nil, biz.State(CodeRetired, "退職した社員の勤怠は登録できません。", "社員名簿の状態を確認してください。")
	}
	return e, nil
}

// ---------------------------------------------------------------------------
// DB のエラー
// ---------------------------------------------------------------------------

func monthClosedError() error {
	return biz.State(CodeMonthClosed,
		"この月の勤怠は締め済みのため、変更できません。",
		"変更が必要な場合は、管理者に締めの解除を依頼してください。")
}

// translateDBError は DB の歯止め（トリガ）によるエラーを分かる言葉に直す。
func translateDBError(err error) error {
	if err == nil {
		return nil
	}
	if strings.Contains(err.Error(), "month_closed") {
		return monthClosedError()
	}
	return err
}

// ---------------------------------------------------------------------------
// 再送（二重送信）の検出
// ---------------------------------------------------------------------------

// lookupRequestKey・saveRequestKey の決まりは biz.LookupRequestKey（ほかの人のキーは断る）。
func lookupRequestKey(ctx context.Context, tx *sql.Tx, key, resourceType string, actor int64) (int64, bool, error) {
	return biz.LookupRequestKey(ctx, tx, key, resourceType, actor)
}

func saveRequestKey(ctx context.Context, tx *sql.Tx, key, resourceType string, id, actor int64) error {
	return biz.SaveRequestKey(ctx, tx, key, resourceType, id, actor)
}

// ---------------------------------------------------------------------------
// 日付・時刻の補助
// ---------------------------------------------------------------------------

var weekdayJP = []string{"日", "月", "火", "水", "木", "金", "土"}

// WeekdayLabel は曜日（0=日曜）の表示名を返す。
func WeekdayLabel(wd int) string {
	if wd < 0 || wd > 6 {
		return ""
	}
	return weekdayJP[wd]
}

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

func weekdayOf(date string) int {
	t, ok := parseDate(date)
	if !ok {
		return 0
	}
	return int(t.Weekday())
}

// weekStart は date を含む週の初日（会社の設定の起算曜日）を返す。
func weekStart(date string, startWeekday int) string {
	diff := (weekdayOf(date) - startWeekday + 7) % 7
	return addDays(date, -diff)
}

// jpDate は「9/3(水)」の形にする。
func jpDate(date string) string {
	t, ok := parseDate(date)
	if !ok {
		return date
	}
	return t.Format("1/2") + "(" + weekdayJP[int(t.Weekday())] + ")"
}

func parseInstant(s string) (time.Time, bool) {
	if s == "" {
		return time.Time{}, false
	}
	t, err := timeutil.Parse(s)
	return t, err == nil
}

// clockText は時刻を「09:00」の形にする。勤務日より後の日付なら「翌 02:00」とする。
func clockText(iso, workDate string) string {
	t, ok := parseInstant(iso)
	if !ok {
		return ""
	}
	return clockTextAt(t, workDate)
}

// clockTextAt は clockText と同じ（時刻をそのまま受け取る）。
func clockTextAt(t time.Time, workDate string) string {
	local := t.In(loc)
	s := local.Format("15:04")
	if d := local.Format(timeutil.DateLayout); d > workDate {
		if d == addDays(workDate, 1) {
			return "翌" + s
		}
		return local.Format("1/2 ") + s
	}
	return s
}

func intOrNil(p *int) any {
	if p == nil {
		return nil
	}
	return *p
}

func nullIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}
