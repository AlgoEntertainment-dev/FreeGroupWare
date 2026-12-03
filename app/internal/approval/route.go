package approval

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"gyomu/app/internal/rbac"
	"gyomu/app/internal/store"
)

// 承認者の指定方法。
const (
	ApproverUser       = "user"       // 特定のユーザーを指名する
	ApproverRole       = "role"       // 役割を持つ人すべて
	ApproverDepartment = "department" // 部署に所属する人すべて
	ApproverManager    = "manager"    // 申請者の上長（部署階層をさかのぼって探す）
)

// Route は承認ルート。
type Route struct {
	ID            int64       `json:"id"`
	TargetType    string      `json:"target_type"`
	Name          string      `json:"name"`
	Priority      int         `json:"priority"`
	ConditionJSON string      `json:"condition_json"`
	IsActive      bool        `json:"is_active"`
	Version       int         `json:"version"`
	Steps         []RouteStep `json:"steps"`
}

// RouteStep はルートの 1 段階。
type RouteStep struct {
	ID                   int64  `json:"id"`
	RouteID              int64  `json:"route_id"`
	StepNo               int    `json:"step_no"`
	Name                 string `json:"name"`
	ApproverKind         string `json:"approver_kind"`
	ApproverUserID       *int64 `json:"approver_user_id"`
	ApproverRoleID       *int64 `json:"approver_role_id"`
	ApproverDepartmentID *int64 `json:"approver_department_id"`
	RequiredApprovals    int    `json:"required_approvals"`
	AllowSelfApprove     bool   `json:"allow_self_approve"`
}

// ---------------------------------------------------------------------------
// 条件式
//
// 金額や種別によってルートを分岐させるための、ごく小さな評価器。
// AI や利用者が任意のコードを実行できないよう、演算子と項目を限定している。
// ---------------------------------------------------------------------------

// Condition は条件式。all（すべて満たす）と any（いずれか満たす）を持てる。
type Condition struct {
	All []Predicate `json:"all,omitempty"`
	Any []Predicate `json:"any,omitempty"`
}

// Predicate は 1 つの比較。
type Predicate struct {
	Field string          `json:"field"`
	Op    string          `json:"op"`
	Value json.RawMessage `json:"value"`
}

// EvalContext は条件式が参照できる値。ここに無いものは参照できない。
type EvalContext struct {
	Amount       int64
	DepartmentID *int64
	TargetType   string
}

// 参照できる項目。
const (
	fieldAmount       = "amount"
	fieldDepartmentID = "department_id"
	fieldTargetType   = "target_type"
)

// Matches は条件式が成立するかを返す。空の条件は常に成立する（無条件ルート）。
func (c Condition) Matches(ec EvalContext) (bool, error) {
	if len(c.All) == 0 && len(c.Any) == 0 {
		return true, nil
	}
	for _, p := range c.All {
		ok, err := p.eval(ec)
		if err != nil {
			return false, err
		}
		if !ok {
			return false, nil
		}
	}
	if len(c.Any) > 0 {
		matched := false
		for _, p := range c.Any {
			ok, err := p.eval(ec)
			if err != nil {
				return false, err
			}
			if ok {
				matched = true
				break
			}
		}
		if !matched {
			return false, nil
		}
	}
	return true, nil
}

func (p Predicate) eval(ec EvalContext) (bool, error) {
	switch p.Field {
	case fieldAmount:
		var want int64
		if err := json.Unmarshal(p.Value, &want); err != nil {
			return false, fmt.Errorf("条件 %s の値が数値ではありません", p.Field)
		}
		return compareInt(ec.Amount, p.Op, want)

	case fieldDepartmentID:
		var want int64
		if err := json.Unmarshal(p.Value, &want); err != nil {
			return false, fmt.Errorf("条件 %s の値が数値ではありません", p.Field)
		}
		var got int64 = -1
		if ec.DepartmentID != nil {
			got = *ec.DepartmentID
		}
		return compareInt(got, p.Op, want)

	case fieldTargetType:
		var want string
		if err := json.Unmarshal(p.Value, &want); err != nil {
			return false, fmt.Errorf("条件 %s の値が文字列ではありません", p.Field)
		}
		switch p.Op {
		case "==":
			return ec.TargetType == want, nil
		case "!=":
			return ec.TargetType != want, nil
		default:
			return false, fmt.Errorf("条件 %s で使えない演算子です: %s", p.Field, p.Op)
		}

	default:
		return false, fmt.Errorf("条件で参照できない項目です: %s", p.Field)
	}
}

func compareInt(got int64, op string, want int64) (bool, error) {
	switch op {
	case ">=":
		return got >= want, nil
	case ">":
		return got > want, nil
	case "<=":
		return got <= want, nil
	case "<":
		return got < want, nil
	case "==":
		return got == want, nil
	case "!=":
		return got != want, nil
	default:
		return false, fmt.Errorf("使えない演算子です: %s", op)
	}
}

// ParseCondition は JSON 文字列を条件式へ変換する。空文字は無条件。
func ParseCondition(s string) (Condition, error) {
	var c Condition
	s = strings.TrimSpace(s)
	if s == "" {
		return c, nil
	}
	if err := json.Unmarshal([]byte(s), &c); err != nil {
		return c, fmt.Errorf("承認ルートの条件式を読み取れません: %w", err)
	}
	return c, nil
}

// ---------------------------------------------------------------------------
// ルートの選択
// ---------------------------------------------------------------------------

// SelectRoute は対象と条件に合うルートを 1 つ選ぶ。
// priority の小さい順に評価し、最初に条件を満たしたものを使う。
func SelectRoute(ctx context.Context, q store.Queryer, targetType string, ec EvalContext) (*Route, error) {
	rows, err := q.QueryContext(ctx, `
        SELECT id, target_type, name, priority, condition_json, is_active, version
        FROM approval_route
        WHERE target_type = ? AND is_active = 1 AND deleted_at IS NULL
        ORDER BY priority, id`, targetType)
	if err != nil {
		return nil, fmt.Errorf("承認ルートを取得できません: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var candidates []Route
	for rows.Next() {
		var r Route
		var active int
		if err := rows.Scan(&r.ID, &r.TargetType, &r.Name, &r.Priority, &r.ConditionJSON, &active, &r.Version); err != nil {
			return nil, err
		}
		r.IsActive = active == 1
		candidates = append(candidates, r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	for i := range candidates {
		cond, err := ParseCondition(candidates[i].ConditionJSON)
		if err != nil {
			return nil, fmt.Errorf("承認ルート「%s」の条件式に誤りがあります: %w", candidates[i].Name, err)
		}
		ok, err := cond.Matches(ec)
		if err != nil {
			return nil, fmt.Errorf("承認ルート「%s」の条件を評価できません: %w", candidates[i].Name, err)
		}
		if !ok {
			continue
		}
		steps, err := loadSteps(ctx, q, candidates[i].ID)
		if err != nil {
			return nil, err
		}
		if len(steps) == 0 {
			return nil, fmt.Errorf("承認ルート「%s」に承認段階が設定されていません。管理画面で設定してください", candidates[i].Name)
		}
		candidates[i].Steps = steps
		return &candidates[i], nil
	}
	return nil, nil // 該当ルートなし
}

func loadSteps(ctx context.Context, q store.Queryer, routeID int64) ([]RouteStep, error) {
	rows, err := q.QueryContext(ctx, `
        SELECT id, route_id, step_no, name, approver_kind,
               approver_user_id, approver_role_id, approver_department_id,
               required_approvals, allow_self_approve
        FROM approval_route_step
        WHERE route_id = ?
        ORDER BY step_no`, routeID)
	if err != nil {
		return nil, fmt.Errorf("承認段階を取得できません: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var steps []RouteStep
	for rows.Next() {
		var s RouteStep
		var allowSelf int
		if err := rows.Scan(&s.ID, &s.RouteID, &s.StepNo, &s.Name, &s.ApproverKind,
			&s.ApproverUserID, &s.ApproverRoleID, &s.ApproverDepartmentID,
			&s.RequiredApprovals, &allowSelf); err != nil {
			return nil, err
		}
		s.AllowSelfApprove = allowSelf == 1
		steps = append(steps, s)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// JSON で null ではなく空配列を返す
	if steps == nil {
		steps = []RouteStep{}
	}
	return steps, nil
}

// LoadRoute はルートを段階つきで読み込む。
func LoadRoute(ctx context.Context, q store.Queryer, routeID int64) (*Route, error) {
	var r Route
	var active int
	err := q.QueryRowContext(ctx, `
        SELECT id, target_type, name, priority, condition_json, is_active, version
        FROM approval_route WHERE id = ? AND deleted_at IS NULL`, routeID).
		Scan(&r.ID, &r.TargetType, &r.Name, &r.Priority, &r.ConditionJSON, &active, &r.Version)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, store.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	r.IsActive = active == 1
	steps, err := loadSteps(ctx, q, r.ID)
	if err != nil {
		return nil, err
	}
	r.Steps = steps
	return &r, nil
}

// ListRoutes は対象種別ごとのルート一覧を返す（target が空なら全件）。
func ListRoutes(ctx context.Context, q store.Queryer, targetType string) ([]Route, error) {
	query := `
        SELECT id, target_type, name, priority, condition_json, is_active, version
        FROM approval_route WHERE deleted_at IS NULL`
	var args []any
	if targetType != "" {
		query += ` AND target_type = ?`
		args = append(args, targetType)
	}
	query += ` ORDER BY target_type, priority, id`

	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("承認ルートを取得できません: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var list []Route
	for rows.Next() {
		var r Route
		var active int
		if err := rows.Scan(&r.ID, &r.TargetType, &r.Name, &r.Priority, &r.ConditionJSON, &active, &r.Version); err != nil {
			return nil, err
		}
		r.IsActive = active == 1
		list = append(list, r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i := range list {
		steps, err := loadSteps(ctx, q, list[i].ID)
		if err != nil {
			return nil, err
		}
		list[i].Steps = steps
	}
	return list, nil
}

// ---------------------------------------------------------------------------
// 承認者の解決
// ---------------------------------------------------------------------------

// resolveAssignees は 1 段階の承認候補者を実ユーザー ID へ展開する。
//
// role / department / manager の場合は「承認権限を持つ人」に限る。
// 権限の無い人を割り当てると、その人が操作できず申請が止まってしまうため。
func resolveAssignees(ctx context.Context, q store.Queryer, step RouteStep, requesterUserID int64, requesterDeptID *int64) ([]int64, error) {
	var ids []int64
	var err error

	switch step.ApproverKind {
	case ApproverUser:
		if step.ApproverUserID == nil {
			return nil, fmt.Errorf("承認段階 %d に承認者が指定されていません", step.StepNo)
		}
		// 指名の場合は、管理者が明示的に選んだ相手をそのまま使う
		ids, err = queryIDs(ctx, q, `
            SELECT id FROM app_user
            WHERE id = ? AND is_active = 1 AND deleted_at IS NULL`, *step.ApproverUserID)

	case ApproverRole:
		if step.ApproverRoleID == nil {
			return nil, fmt.Errorf("承認段階 %d に役割が指定されていません", step.StepNo)
		}
		ids, err = queryIDs(ctx, q, `
            SELECT DISTINCT u.id
            FROM app_user u
            JOIN user_role ur ON ur.user_id = u.id
            WHERE u.is_active = 1 AND u.deleted_at IS NULL
              AND ur.role_id = ?
              AND `+hasApprovePermission, *step.ApproverRoleID)

	case ApproverDepartment:
		if step.ApproverDepartmentID == nil {
			return nil, fmt.Errorf("承認段階 %d に部署が指定されていません", step.StepNo)
		}
		ids, err = queryIDs(ctx, q, `
            SELECT DISTINCT u.id
            FROM app_user u
            JOIN employee e ON e.id = u.employee_id AND e.deleted_at IS NULL
            WHERE u.is_active = 1 AND u.deleted_at IS NULL
              AND e.department_id = ?
              AND `+hasApprovePermission, *step.ApproverDepartmentID)

	case ApproverManager:
		// 申請した本人は自分の上長になれない（自己承認を許す段を除く）。本人を除いて誰も残らない部署からは、上の部署へたどる
		var self int64
		if !step.AllowSelfApprove {
			self = requesterUserID
		}
		ids, err = resolveManagers(ctx, q, requesterDeptID, self)

	default:
		return nil, fmt.Errorf("承認者の指定方法が不正です: %s", step.ApproverKind)
	}
	if err != nil {
		return nil, err
	}

	// 自己承認の除外
	if !step.AllowSelfApprove {
		filtered := ids[:0]
		for _, id := range ids {
			if id != requesterUserID {
				filtered = append(filtered, id)
			}
		}
		ids = filtered
	}
	return ids, nil
}

// hasApprovePermission は「承認権限を持つ」ことを表す EXISTS 条件。
// 役割の設定を引き継ぐ人・この人だけ個別に設定した人の両方を、権限の判定と同じ v_user_permission で見る。
// 文字列連結だが、埋め込むのは定数のみ（外部入力を連結していない）。
const hasApprovePermission = `EXISTS (
    SELECT 1 FROM v_user_permission vp
    WHERE vp.user_id = u.id AND vp.permission = '` + rbac.PermApprovalApprove + `')`

// resolveManagers は申請者の部署から上へたどり、最初に見つかった承認権限者を返す。
// exclude の人（自分の申請を出す課長など、申請した本人）は数えず、ほかに誰もいない部署からは上の部署へたどる（0 はだれも除かない）。
// 以前は、本人しかいない部署で止まってから本人を除いて 0 人になり、上に上長がいても申請できなかった（全体の模擬試験で発見）。
func resolveManagers(ctx context.Context, q store.Queryer, deptID *int64, exclude int64) ([]int64, error) {
	if deptID == nil {
		return nil, fmt.Errorf("%w（申請者に部署が設定されていないため、上長を特定できません）", ErrNoApprover)
	}

	current := *deptID
	for depth := 0; depth < 32; depth++ {
		ids, err := queryIDs(ctx, q, `
            SELECT DISTINCT u.id
            FROM app_user u
            JOIN employee e ON e.id = u.employee_id AND e.deleted_at IS NULL
            WHERE u.is_active = 1 AND u.deleted_at IS NULL
              AND e.department_id = ?
              AND `+hasApprovePermission, current)
		if err != nil {
			return nil, err
		}
		kept := ids[:0]
		for _, id := range ids {
			if id != exclude {
				kept = append(kept, id)
			}
		}
		if len(kept) > 0 {
			return kept, nil
		}

		var parent sql.NullInt64
		err = q.QueryRowContext(ctx,
			`SELECT parent_id FROM department WHERE id = ? AND deleted_at IS NULL`, current).Scan(&parent)
		if errors.Is(err, sql.ErrNoRows) || !parent.Valid {
			break
		}
		if err != nil {
			return nil, err
		}
		current = parent.Int64
	}
	return nil, nil
}

func queryIDs(ctx context.Context, q store.Queryer, query string, args ...any) ([]int64, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("承認者を特定できません: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// ---------------------------------------------------------------------------
// 代理承認
// ---------------------------------------------------------------------------

// delegatorFor は、actor が、この申請のいまの段階で、誰の代理として操作できるかを返す（today は日本時間の日付）。
//
// 戻り値は「本来の承認者のユーザーID」。代理関係が無ければ ok=false。
// 頼んだ人がこの段階の承認者のときだけ代理になれる（代理の代理はできない）。
// 同じ人が複数の承認者の代理のときは、まだ操作していない承認者の代理を先にする。
func delegatorFor(ctx context.Context, q store.Queryer, actorUserID, requestID int64, stepNo int, today string) (int64, bool, error) {
	var from int64
	err := q.QueryRowContext(ctx, `
        SELECT d.from_user_id FROM approval_delegation d
        JOIN approval_assignee aa ON aa.request_id = ? AND aa.step_no = ? AND aa.user_id = d.from_user_id
        WHERE d.to_user_id = ? AND d.is_active = 1
          AND d.starts_on <= ? AND d.ends_on >= ?
        ORDER BY CASE WHEN aa.acted_at IS NULL THEN 0 ELSE 1 END, d.id
        LIMIT 1`, requestID, stepNo, actorUserID, today, today).Scan(&from)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, fmt.Errorf("代理承認の設定を確認できません: %w", err)
	}
	return from, true, nil
}
