// Package approval は各モジュールから使える共通の承認エンジン。
//
// 対象（見積・請求・休暇申請など）は approval_target_type に登録するだけで
// 承認機能を得られる。承認の状態遷移・多段承認・ルート分岐・代理承認・
// 再承認・履歴の記録はすべてこの package が担う。
//
// 状態遷移
//
//	draft → pending → approved
//	              ├→ returned → draft
//	              ├→ rejected
//	              └→ withdrawn
//	approved →（承認済みデータの変更）→ pending  ※再承認
package approval

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sync"
	"time"

	"gyomu/app/internal/audit"
	"gyomu/app/internal/notify"
	"gyomu/app/internal/store"
	"gyomu/app/internal/timeutil"
)

// 申請の状態。
const (
	StatusDraft     = "draft"
	StatusPending   = "pending"
	StatusApproved  = "approved"
	StatusReturned  = "returned"
	StatusRejected  = "rejected"
	StatusWithdrawn = "withdrawn"
)

// 段階の状態。
const (
	StepWaiting  = "waiting"
	StepActive   = "active"
	StepApproved = "approved"
	StepReturned = "returned"
	StepRejected = "rejected"
	StepSkipped  = "skipped"
)

// 操作。
const (
	ActionSubmit   = "submit"
	ActionApprove  = "approve"
	ActionReturn   = "return"
	ActionReject   = "reject"
	ActionWithdraw = "withdraw"
)

var (
	// ErrNotApprovable は承認対象として登録されていないことを表す。
	ErrNotApprovable = errors.New("この種別は承認対象として登録されていません")
	// ErrNoRoute は該当する承認ルートが無いことを表す。
	ErrNoRoute = errors.New("承認ルートが設定されていません")
	// ErrNoApprover は、承認ルートはあるが、ある段で承認できる人が見つからないことを表す（上長がいない・申請した本人しかいない部署など）。
	ErrNoApprover = errors.New("承認できる人が見つかりません")
	// ErrNotAssignee は承認者でない人が承認しようとしたことを表す。
	ErrNotAssignee = errors.New("この申請の承認者ではありません")
	// ErrAlreadyActed は同じ段階で既に操作済みであることを表す。
	ErrAlreadyActed = errors.New("この申請には既に操作済みです")
	// ErrInvalidState は現在の状態で行えない操作を表す。
	ErrInvalidState = errors.New("現在の状態ではこの操作を行えません")
	// ErrLocked は申請中のため対象データを変更できないことを表す。
	ErrLocked = errors.New("申請中のため変更できません。取り下げてから編集してください")
	// ErrOwnRequest は、代理として自分の申請を操作しようとしたことを表す（自己承認の抜け道にしない）。
	ErrOwnRequest = errors.New("ご自身の申請は、代理として承認・差戻し・却下できません")
)

// StatusLabel は状態の日本語表示名を返す。
func StatusLabel(status string) string {
	switch status {
	case StatusDraft:
		return "下書き"
	case StatusPending:
		return "申請中"
	case StatusApproved:
		return "承認済み"
	case StatusReturned:
		return "差戻し"
	case StatusRejected:
		return "却下"
	case StatusWithdrawn:
		return "取下げ"
	default:
		return status
	}
}

// Request は 1 件の申請。
type Request struct {
	ID                 int64  `json:"id"`
	TargetType         string `json:"target_type"`
	TargetTypeName     string `json:"target_type_name"`
	TargetID           int64  `json:"target_id"`
	RouteID            *int64 `json:"route_id"`
	Title              string `json:"title"`
	Amount             int64  `json:"amount"`
	Status             string `json:"status"`
	StatusLabel        string `json:"status_label"`
	CurrentStepNo      int    `json:"current_step_no"`
	RequesterUserID    int64  `json:"requester_user_id"`
	RequesterName      string `json:"requester_name"`
	RequesterDeptID    *int64 `json:"requester_dept_id"`
	RequestedAt        string `json:"requested_at"`
	DecidedAt          string `json:"decided_at"`
	PreviousApprovedAt string `json:"previous_approved_at"`
	Revision           int    `json:"revision"`
	Version            int    `json:"version"`
	Steps              []Step `json:"steps"`
	Actions            []Act  `json:"actions"`
	// DelegatedFrom は「自分の承認待ち」の一覧で、代理として届いているものの本来の承認者の名前。
	DelegatedFrom []string `json:"delegated_from,omitempty"`
}

// Step は申請の 1 段階の状態。
type Step struct {
	StepNo            int      `json:"step_no"`
	Name              string   `json:"name"`
	Status            string   `json:"status"`
	RequiredApprovals int      `json:"required_approvals"`
	ApprovalsDone     int      `json:"approvals_done"`
	ActivatedAt       string   `json:"activated_at"`
	CompletedAt       string   `json:"completed_at"`
	AssigneeNames     []string `json:"assignee_names"`
}

// Act は承認操作の履歴 1 件。
type Act struct {
	ID           int64  `json:"id"`
	StepNo       int    `json:"step_no"`
	Action       string `json:"action"`
	ActionLabel  string `json:"action_label"`
	ActorName    string `json:"actor_name"`
	OnBehalfName string `json:"on_behalf_name"`
	Comment      string `json:"comment"`
	ActedAt      string `json:"acted_at"`
}

// ActionLabel は操作の日本語表示名を返す。
func ActionLabel(a string) string {
	switch a {
	case ActionSubmit:
		return "申請"
	case ActionApprove:
		return "承認"
	case ActionReturn:
		return "差戻し"
	case ActionReject:
		return "却下"
	case ActionWithdraw:
		return "取下げ"
	default:
		return a
	}
}

// Engine は承認エンジン。
type Engine struct {
	db *store.DB
	// now は現在時刻（代理承認の期間の判定に使う）。テストでは SetClock で差し替える。
	now func() time.Time
}

// Hook は、承認の結果を業務データへ反映する受け口。
//
// 各モジュールは承認対象の種別ごとに登録する。
// 例: 見積確定の承認が終わったら、見積を「確定」にする。
//
// 呼び出しは承認操作と **同じトランザクションの中** で行う。
// Hook がエラーを返すと承認操作ごと取り消されるため、
// 「承認はされたのに業務データが変わっていない」状態にならない。
type Hook struct {
	OnSubmitted func(ctx context.Context, tx *sql.Tx, req *Request) error
	OnApproved  func(ctx context.Context, tx *sql.Tx, req *Request) error
	OnReturned  func(ctx context.Context, tx *sql.Tx, req *Request) error
	OnRejected  func(ctx context.Context, tx *sql.Tx, req *Request) error
	OnWithdrawn func(ctx context.Context, tx *sql.Tx, req *Request) error
}

var (
	hooksMu sync.RWMutex
	// hooks は Engine ごとではなく package で持つ。
	// Engine は用途ごとに複数作られることがあるが、業務側の反映は 1 つに揃えたいため。
	hooks = map[string]Hook{}
)

// RegisterHook は承認対象の種別ごとに Hook を登録する。
// 同じ種別に再登録すると置き換わる。
func RegisterHook(targetType string, h Hook) {
	hooksMu.Lock()
	defer hooksMu.Unlock()
	hooks[targetType] = h
}

// HasHook は、その種別に業務側の受け口が登録されているかを返す。
//
// 受け口がある種別（見積の確定・請求書の取消・勤怠の修正・休暇など）は、各業務の画面から
// だけ申請できるようにする。件名や金額を自由に書ける汎用の申請 API から申請されると、
// 承認者が実際とは違う内容で判断してしまうため。
func HasHook(targetType string) bool {
	hooksMu.RLock()
	defer hooksMu.RUnlock()
	_, ok := hooks[targetType]
	return ok
}

const (
	eventSubmitted = "submitted"
	eventApproved  = "approved"
	eventReturned  = "returned"
	eventRejected  = "rejected"
	eventWithdrawn = "withdrawn"
)

// fire は登録された Hook を呼ぶ。登録が無ければ何もしない。
func fire(ctx context.Context, tx *sql.Tx, event string, req *Request) error {
	if req == nil {
		return nil
	}
	hooksMu.RLock()
	h, ok := hooks[req.TargetType]
	hooksMu.RUnlock()
	if !ok {
		return nil
	}

	var fn func(context.Context, *sql.Tx, *Request) error
	switch event {
	case eventSubmitted:
		fn = h.OnSubmitted
	case eventApproved:
		fn = h.OnApproved
	case eventReturned:
		fn = h.OnReturned
	case eventRejected:
		fn = h.OnRejected
	case eventWithdrawn:
		fn = h.OnWithdrawn
	}
	if fn == nil {
		return nil
	}
	return fn(ctx, tx, req)
}

// NewEngine を作る。
func NewEngine(db *store.DB) *Engine { return &Engine{db: db, now: timeutil.Now} }

// SetClock はテスト用に時計を差し替える（代理承認の期間の判定に使う）。
func (e *Engine) SetClock(fn func() time.Time) { e.now = fn }

// today は、きょうの日付（日本時間）。代理承認の期間は日付で決める。
func (e *Engine) today() string {
	if e.now == nil {
		return timeutil.Today(timeutil.JST)
	}
	return timeutil.DateIn(e.now(), timeutil.JST)
}

// ---------------------------------------------------------------------------
// 参照
// ---------------------------------------------------------------------------

// IsRequired はその種別で承認が必要かを返す。
func (e *Engine) IsRequired(ctx context.Context, targetType string) (bool, error) {
	var enabled int
	err := e.db.Read().QueryRowContext(ctx,
		`SELECT enabled FROM approval_target_type WHERE code = ?`, targetType).Scan(&enabled)
	if errors.Is(err, sql.ErrNoRows) {
		return false, ErrNotApprovable
	}
	if err != nil {
		return false, err
	}
	return enabled == 1, nil
}

// Current は対象の最新の申請を返す。申請が無ければ nil を返す。
func (e *Engine) Current(ctx context.Context, targetType string, targetID int64) (*Request, error) {
	return e.currentWith(ctx, e.db.Read(), targetType, targetID)
}

func (e *Engine) currentWith(ctx context.Context, q store.Queryer, targetType string, targetID int64) (*Request, error) {
	var id int64
	err := q.QueryRowContext(ctx, `
        SELECT id FROM approval_request
        WHERE target_type = ? AND target_id = ?
        ORDER BY revision DESC, id DESC LIMIT 1`, targetType, targetID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return e.load(ctx, q, id)
}

// IsLocked は対象データを変更してよいかを返す。
//
// 申請中（pending）のあいだは内容を変更できない。要件
// 「申請後の内容変更制限」に対応する。各モジュールは更新前にこれを呼ぶこと。
func (e *Engine) IsLocked(ctx context.Context, targetType string, targetID int64) (bool, error) {
	var n int
	err := e.db.Read().QueryRowContext(ctx, `
        SELECT COUNT(*) FROM approval_request
        WHERE target_type = ? AND target_id = ? AND status = ?`,
		targetType, targetID, StatusPending).Scan(&n)
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

// Load は申請を段階・履歴つきで読み込む。
func (e *Engine) Load(ctx context.Context, requestID int64) (*Request, error) {
	return e.load(ctx, e.db.Read(), requestID)
}

func (e *Engine) load(ctx context.Context, q store.Queryer, requestID int64) (*Request, error) {
	var r Request
	var routeID sql.NullInt64
	var deptID sql.NullInt64
	var requestedAt, decidedAt, prevApproved sql.NullString

	err := q.QueryRowContext(ctx, `
        SELECT ar.id, ar.target_type, COALESCE(att.name, ar.target_type), ar.target_id, ar.route_id,
               ar.title, ar.amount, ar.status, ar.current_step_no,
               ar.requester_user_id, COALESCE(u.display_name, ''), ar.requester_dept_id,
               ar.requested_at, ar.decided_at, ar.previous_approved_at, ar.revision, ar.version
        FROM approval_request ar
        LEFT JOIN approval_target_type att ON att.code = ar.target_type
        LEFT JOIN app_user u ON u.id = ar.requester_user_id
        WHERE ar.id = ?`, requestID).
		Scan(&r.ID, &r.TargetType, &r.TargetTypeName, &r.TargetID, &routeID,
			&r.Title, &r.Amount, &r.Status, &r.CurrentStepNo,
			&r.RequesterUserID, &r.RequesterName, &deptID,
			&requestedAt, &decidedAt, &prevApproved, &r.Revision, &r.Version)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, store.ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("申請を読み込めません: %w", err)
	}

	if routeID.Valid {
		r.RouteID = &routeID.Int64
	}
	if deptID.Valid {
		r.RequesterDeptID = &deptID.Int64
	}
	r.RequestedAt = requestedAt.String
	r.DecidedAt = decidedAt.String
	r.PreviousApprovedAt = prevApproved.String
	r.StatusLabel = StatusLabel(r.Status)

	if r.Steps, err = loadStepStates(ctx, q, requestID); err != nil {
		return nil, err
	}
	if r.Actions, err = loadActions(ctx, q, requestID); err != nil {
		return nil, err
	}
	return &r, nil
}

func loadStepStates(ctx context.Context, q store.Queryer, requestID int64) ([]Step, error) {
	rows, err := q.QueryContext(ctx, `
        SELECT step_no, name, status, required_approvals, approvals_done,
               COALESCE(activated_at,''), COALESCE(completed_at,'')
        FROM approval_step_state WHERE request_id = ? ORDER BY step_no`, requestID)
	if err != nil {
		return nil, fmt.Errorf("承認段階を読み込めません: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var steps []Step
	for rows.Next() {
		var s Step
		if err := rows.Scan(&s.StepNo, &s.Name, &s.Status, &s.RequiredApprovals, &s.ApprovalsDone,
			&s.ActivatedAt, &s.CompletedAt); err != nil {
			return nil, err
		}
		steps = append(steps, s)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	// 承認候補者の氏名を付ける
	arows, err := q.QueryContext(ctx, `
        SELECT a.step_no, COALESCE(u.display_name, '')
        FROM approval_assignee a
        LEFT JOIN app_user u ON u.id = a.user_id
        WHERE a.request_id = ? ORDER BY a.step_no, a.id`, requestID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = arows.Close() }()

	byStep := map[int][]string{}
	for arows.Next() {
		var stepNo int
		var name string
		if err := arows.Scan(&stepNo, &name); err != nil {
			return nil, err
		}
		byStep[stepNo] = append(byStep[stepNo], name)
	}
	if err := arows.Err(); err != nil {
		return nil, err
	}
	for i := range steps {
		if names := byStep[steps[i].StepNo]; names != nil {
			steps[i].AssigneeNames = names
		} else {
			steps[i].AssigneeNames = []string{}
		}
	}
	// JSON で null ではなく空配列を返す。
	// 画面側が毎回 null 判定をしなくて済むようにするため。
	if steps == nil {
		steps = []Step{}
	}
	return steps, nil
}

func loadActions(ctx context.Context, q store.Queryer, requestID int64) ([]Act, error) {
	rows, err := q.QueryContext(ctx, `
        SELECT aa.id, aa.step_no, aa.action,
               COALESCE(u.display_name,''), COALESCE(b.display_name,''),
               aa.comment, aa.acted_at
        FROM approval_action aa
        LEFT JOIN app_user u ON u.id = aa.actor_user_id
        LEFT JOIN app_user b ON b.id = aa.on_behalf_of_user_id
        WHERE aa.request_id = ? ORDER BY aa.acted_at, aa.id`, requestID)
	if err != nil {
		return nil, fmt.Errorf("承認履歴を読み込めません: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var list []Act
	for rows.Next() {
		var a Act
		if err := rows.Scan(&a.ID, &a.StepNo, &a.Action, &a.ActorName, &a.OnBehalfName,
			&a.Comment, &a.ActedAt); err != nil {
			return nil, err
		}
		a.ActionLabel = ActionLabel(a.Action)
		list = append(list, a)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// JSON で null ではなく空配列を返す
	if list == nil {
		list = []Act{}
	}
	return list, nil
}

// ---------------------------------------------------------------------------
// 申請
// ---------------------------------------------------------------------------

// SubmitInput は申請の入力。
type SubmitInput struct {
	TargetType      string
	TargetID        int64
	Title           string
	Amount          int64
	RequesterUserID int64
	Comment         string

	// 監査ログ用
	IP        string
	UserAgent string
	RequestID string
}

// Submit は申請を行う（承認ルートは、対象の種別と条件から選ぶ）。
//
// 同じ対象に差戻し中・下書きの申請があれば、それを再利用して申請中へ進める。
// 申請中のものがある場合はエラーにする（二重申請の防止）。
func (e *Engine) Submit(ctx context.Context, in SubmitInput) (*Request, error) {
	var result *Request
	err := e.db.Tx(ctx, func(tx *sql.Tx) error {
		var err error
		result, err = e.submit(ctx, tx, in)
		return err
	})
	return result, err
}

// SubmitInTx は、呼び出し側のトランザクション tx の中で申請する（ルートは種別と条件から選ぶ。ほかは Submit と同じ）。
//
// 申請の対象の記録を作るのと、申請を出すのを、1 つの取引にしたいときに使う
// （途中で失敗したら、対象の記録も残らない。例: 返還請求書の申請）。
func (e *Engine) SubmitInTx(ctx context.Context, tx *sql.Tx, in SubmitInput) (*Request, error) {
	return e.submit(ctx, tx, in)
}

// submit は申請の本体（tx の中で行う）。ルートは、対象の種別と条件から SelectRoute で選ぶ。
func (e *Engine) submit(ctx context.Context, tx *sql.Tx, in SubmitInput) (*Request, error) {
	var result *Request
	err := func() error {
		// 承認対象として有効か
		var enabled int
		var typeName string
		err := tx.QueryRowContext(ctx,
			`SELECT enabled, name FROM approval_target_type WHERE code = ?`, in.TargetType).
			Scan(&enabled, &typeName)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotApprovable
		}
		if err != nil {
			return err
		}
		if enabled != 1 {
			return fmt.Errorf("「%s」は承認の対象として有効になっていません", typeName)
		}

		// 申請者の部署（申請時点で固定する。後の異動で経路がぶれないようにする）
		var deptID sql.NullInt64
		_ = tx.QueryRowContext(ctx, `
            SELECT e.department_id FROM app_user u
            JOIN employee e ON e.id = u.employee_id AND e.deleted_at IS NULL
            WHERE u.id = ?`, in.RequesterUserID).Scan(&deptID)

		var requesterDept *int64
		if deptID.Valid {
			requesterDept = &deptID.Int64
		}

		// 既存の未決申請
		var existingID int64
		var existingStatus string
		var revision int
		err = tx.QueryRowContext(ctx, `
            SELECT id, status, revision FROM approval_request
            WHERE target_type = ? AND target_id = ? AND status IN (?, ?, ?)
            ORDER BY id DESC LIMIT 1`,
			in.TargetType, in.TargetID, StatusDraft, StatusPending, StatusReturned).
			Scan(&existingID, &existingStatus, &revision)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if existingStatus == StatusPending {
			return fmt.Errorf("%w: すでに申請中です", ErrInvalidState)
		}

		// ルート選択
		route, err := SelectRoute(ctx, tx, in.TargetType, EvalContext{
			Amount:       in.Amount,
			DepartmentID: requesterDept,
			TargetType:   in.TargetType,
		})
		if err != nil {
			return err
		}
		if route == nil {
			return fmt.Errorf("%w（対象: %s）。承認が必要な設定ですが、使える承認ルートがないため申請できません", ErrNoRoute, typeName)
		}

		// すべての段階で承認者を特定できるかを、申請前に確認する。
		// 途中で承認者が居ないと申請が止まってしまうため、先に気づけるようにする。
		for _, st := range route.Steps {
			ids, err := resolveAssignees(ctx, tx, st, in.RequesterUserID, requesterDept)
			if err != nil {
				return fmt.Errorf("承認ルート「%s」の %d 段目: %w", route.Name, st.StepNo, err)
			}
			if len(ids) == 0 {
				return fmt.Errorf(
					"%w（承認ルート「%s」の %d 段目）。\n"+
						"承認者の設定を見直すか、対象の方に「承認者」の役割を割り当ててください",
					ErrNoApprover, route.Name, st.StepNo)
			}
		}

		now := timeutil.NowString()

		// 申請レコードの作成または再利用
		var requestID int64
		if existingID != 0 {
			// 差戻し・下書きからの再申請。段階の状態は作り直す
			if _, err := tx.ExecContext(ctx,
				`DELETE FROM approval_step_state WHERE request_id = ?`, existingID); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx,
				`DELETE FROM approval_assignee WHERE request_id = ?`, existingID); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `
                UPDATE approval_request
                SET route_id = ?, title = ?, amount = ?, status = ?, current_step_no = 0,
                    requester_dept_id = ?, requested_at = ?, decided_at = NULL,
                    updated_at = ?, updated_by = ?, version = version + 1
                WHERE id = ?`,
				route.ID, in.Title, in.Amount, StatusPending,
				requesterDept, now, now, in.RequesterUserID, existingID); err != nil {
				return err
			}
			requestID = existingID
		} else {
			res, err := tx.ExecContext(ctx, `
                INSERT INTO approval_request
                    (target_type, target_id, route_id, title, amount, status, current_step_no,
                     requester_user_id, requester_dept_id, requested_at, revision,
                     created_at, created_by, updated_at, updated_by)
                VALUES (?, ?, ?, ?, ?, ?, 0, ?, ?, ?, 0, ?, ?, ?, ?)`,
				in.TargetType, in.TargetID, route.ID, in.Title, in.Amount, StatusPending,
				in.RequesterUserID, requesterDept, now,
				now, in.RequesterUserID, now, in.RequesterUserID)
			if err != nil {
				return fmt.Errorf("申請を作成できません: %w", err)
			}
			requestID, err = res.LastInsertId()
			if err != nil {
				return err
			}
		}

		// 段階の状態を作る
		for _, st := range route.Steps {
			name := st.Name
			if name == "" {
				name = fmt.Sprintf("%d 段目", st.StepNo)
			}
			if _, err := tx.ExecContext(ctx, `
                INSERT INTO approval_step_state
                    (request_id, step_no, name, status, required_approvals, approvals_done)
                VALUES (?, ?, ?, ?, ?, 0)`,
				requestID, st.StepNo, name, StepWaiting, st.RequiredApprovals); err != nil {
				return err
			}
		}

		// 申請の履歴
		if _, err := tx.ExecContext(ctx, `
            INSERT INTO approval_action (request_id, step_no, action, actor_user_id, comment, acted_at)
            VALUES (?, 0, ?, ?, ?, ?)`,
			requestID, ActionSubmit, in.RequesterUserID, in.Comment, now); err != nil {
			return err
		}

		// 1 段目を有効化する
		if err := activateStep(ctx, tx, requestID, route, route.Steps[0].StepNo, in.RequesterUserID, requesterDept, in.Title, typeName, e.today()); err != nil {
			return err
		}

		audit.Record(ctx, tx, audit.Entry{
			ActorUserID: &in.RequesterUserID,
			Action:      audit.ActionApprovalSubmit,
			TargetType:  "approval_request",
			TargetID:    &requestID,
			Summary:     fmt.Sprintf("%s を申請しました（%s）", typeName, in.Title),
			Detail: map[string]any{
				"target_type": in.TargetType,
				"target_id":   in.TargetID,
				"route":       route.Name,
				"amount":      in.Amount,
			},
			IP: in.IP, UserAgent: in.UserAgent, RequestID: in.RequestID,
		})

		result, err = e.load(ctx, tx, requestID)
		if err != nil {
			return err
		}
		return fire(ctx, tx, eventSubmitted, result)
	}()
	return result, err
}

// activateStep は指定段階を有効化し、承認候補者を展開して通知する。
func activateStep(ctx context.Context, tx *sql.Tx, requestID int64, route *Route, stepNo int,
	requesterUserID int64, requesterDept *int64, title, typeName, today string) error {

	var step *RouteStep
	for i := range route.Steps {
		if route.Steps[i].StepNo == stepNo {
			step = &route.Steps[i]
			break
		}
	}
	if step == nil {
		return fmt.Errorf("承認段階 %d がルートにありません", stepNo)
	}

	assignees, err := resolveAssignees(ctx, tx, *step, requesterUserID, requesterDept)
	if err != nil {
		return err
	}
	if len(assignees) == 0 {
		return fmt.Errorf("%d 段目に承認できる人が見つかりません。承認ルートの設定を見直してください", stepNo)
	}

	now := timeutil.NowString()
	for _, uid := range assignees {
		if _, err := tx.ExecContext(ctx,
			`INSERT OR IGNORE INTO approval_assignee (request_id, step_no, user_id) VALUES (?, ?, ?)`,
			requestID, stepNo, uid); err != nil {
			return err
		}
	}

	// 必要承認数が候補者数を超えていたら、候補者数まで下げる（永遠に完了しない状態を避ける）
	required := step.RequiredApprovals
	if required > len(assignees) {
		required = len(assignees)
	}

	if _, err := tx.ExecContext(ctx, `
        UPDATE approval_step_state
        SET status = ?, activated_at = ?, required_approvals = ?, version = version + 1
        WHERE request_id = ? AND step_no = ?`,
		StepActive, now, required, requestID, stepNo); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE approval_request SET current_step_no = ?, updated_at = ? WHERE id = ?`,
		stepNo, now, requestID); err != nil {
		return err
	}

	if _, err := notify.Create(ctx, tx, notify.New{
		Kind:         notify.KindApprovalRequested,
		Severity:     notify.SeverityInfo,
		Title:        fmt.Sprintf("承認をお願いします: %s", typeName),
		Body:         title,
		LinkPath:     fmt.Sprintf("/approvals/%d", requestID),
		SourceModule: "approval",
		SourceType:   "approval_request",
		SourceID:     &requestID,
		UserIDs:      assignees,
	}); err != nil {
		return err
	}
	// 代理を頼んでいる承認者の、いま期間中の代理の人にも知らせる
	return notifyDelegates(ctx, tx, requestID, assignees, requesterUserID, title, typeName, today)
}

// ---------------------------------------------------------------------------
// 承認・差戻し・却下・取下げ
// ---------------------------------------------------------------------------

// ActInput は承認操作の入力。
type ActInput struct {
	RequestID   int64
	Action      string // approve / return / reject / withdraw
	ActorUserID int64
	Comment     string
	// ExpectedVersion は画面が読み込んだ時点の版。0 なら競合検知を行わない。
	ExpectedVersion int

	IP        string
	UserAgent string
	ReqID     string

	// onBehalfOf は、代理として操作したときの本来の承認者（操作履歴に残す。Act が決める）。
	onBehalfOf int64
}

// Act は承認操作を実行する。
func (e *Engine) Act(ctx context.Context, in ActInput) (*Request, error) {
	switch in.Action {
	case ActionApprove, ActionReturn, ActionReject, ActionWithdraw:
	default:
		return nil, fmt.Errorf("不正な操作です: %s", in.Action)
	}

	var result *Request

	err := e.db.Tx(ctx, func(tx *sql.Tx) error {
		var (
			status     string
			stepNo     int
			requester  int64
			version    int
			targetType string
			title      string
			typeName   string
		)
		err := tx.QueryRowContext(ctx, `
            SELECT ar.status, ar.current_step_no, ar.requester_user_id, ar.version,
                   ar.target_type, ar.title, COALESCE(att.name, ar.target_type)
            FROM approval_request ar
            LEFT JOIN approval_target_type att ON att.code = ar.target_type
            WHERE ar.id = ?`, in.RequestID).
			Scan(&status, &stepNo, &requester, &version, &targetType, &title, &typeName)
		if errors.Is(err, sql.ErrNoRows) {
			return store.ErrNotFound
		}
		if err != nil {
			return err
		}

		if in.ExpectedVersion != 0 && in.ExpectedVersion != version {
			return store.ErrConflict
		}

		if in.Action == ActionWithdraw {
			if err := e.withdraw(ctx, tx, in, status, requester, typeName, title); err != nil {
				return err
			}
			result, err = e.load(ctx, tx, in.RequestID)
			if err != nil {
				return err
			}
			return fire(ctx, tx, eventWithdrawn, result)
		}

		if status != StatusPending {
			return fmt.Errorf("%w（現在: %s）", ErrInvalidState, StatusLabel(status))
		}

		// 承認候補者の確認
		assignees, err := queryIDs(ctx, tx,
			`SELECT user_id FROM approval_assignee WHERE request_id = ? AND step_no = ?`,
			in.RequestID, stepNo)
		if err != nil {
			return err
		}

		actingFor := in.ActorUserID // 誰の枠として操作するか
		var onBehalf *int64

		isAssignee := false
		for _, id := range assignees {
			if id == in.ActorUserID {
				isAssignee = true
				break
			}
		}
		if !isAssignee {
			// 代理承認の確認（期間は日本時間の日付で決める。代理の代理はできない）
			from, ok, err := delegatorFor(ctx, tx, in.ActorUserID, in.RequestID, stepNo, e.today())
			if err != nil {
				return err
			}
			if !ok {
				return ErrNotAssignee
			}
			// 代理でも、自分の申請は承認・差戻し・却下できない（自己承認の抜け道にしない）
			if requester == in.ActorUserID {
				return ErrOwnRequest
			}
			actingFor = from
			onBehalf = &from
			in.onBehalfOf = from
		}

		// 同じ段階で既に操作済みでないか
		var acted sql.NullString
		err = tx.QueryRowContext(ctx,
			`SELECT acted_at FROM approval_assignee WHERE request_id = ? AND step_no = ? AND user_id = ?`,
			in.RequestID, stepNo, actingFor).Scan(&acted)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotAssignee
		}
		if err != nil {
			return err
		}
		if acted.Valid && acted.String != "" {
			return ErrAlreadyActed
		}

		now := timeutil.NowString()
		if _, err := tx.ExecContext(ctx,
			`UPDATE approval_assignee SET acted_at = ? WHERE request_id = ? AND step_no = ? AND user_id = ?`,
			now, in.RequestID, stepNo, actingFor); err != nil {
			return err
		}

		// 履歴（追記専用）
		if _, err := tx.ExecContext(ctx, `
            INSERT INTO approval_action (request_id, step_no, action, actor_user_id, on_behalf_of_user_id, comment, acted_at)
            VALUES (?, ?, ?, ?, ?, ?, ?)`,
			in.RequestID, stepNo, in.Action, in.ActorUserID, onBehalf, in.Comment, now); err != nil {
			return err
		}

		switch in.Action {
		case ActionReturn, ActionReject:
			err = e.finishNegative(ctx, tx, in, stepNo, requester, typeName, title, now)
		case ActionApprove:
			err = e.advance(ctx, tx, in, stepNo, requester, targetType, typeName, title, now)
		}
		if err != nil {
			return err
		}

		result, err = e.load(ctx, tx, in.RequestID)
		if err != nil {
			return err
		}

		// 業務データへの反映（同じトランザクション内）
		switch in.Action {
		case ActionApprove:
			// 途中の段の承認では反映しない。最後の承認で確定したときだけ
			if result.Status == StatusApproved {
				return fire(ctx, tx, eventApproved, result)
			}
		case ActionReturn:
			return fire(ctx, tx, eventReturned, result)
		case ActionReject:
			return fire(ctx, tx, eventRejected, result)
		}
		return nil
	})
	return result, err
}

// advance は 1 件の承認を反映し、必要なら次の段階へ進める。
func (e *Engine) advance(ctx context.Context, tx *sql.Tx, in ActInput, stepNo int,
	requester int64, targetType, typeName, title, now string) error {

	// 楽観ロックで承認数を加算する。同時承認による二重計上を防ぐ。
	res, err := tx.ExecContext(ctx, `
        UPDATE approval_step_state
        SET approvals_done = approvals_done + 1, version = version + 1
        WHERE request_id = ? AND step_no = ? AND status = ?`,
		in.RequestID, stepNo, StepActive)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("%w: この段階はすでに完了しています", ErrInvalidState)
	}

	var done, required int
	if err := tx.QueryRowContext(ctx,
		`SELECT approvals_done, required_approvals FROM approval_step_state WHERE request_id = ? AND step_no = ?`,
		in.RequestID, stepNo).Scan(&done, &required); err != nil {
		return err
	}
	if done < required {
		// まだ必要な承認数に達していない
		return nil
	}

	// この段階は完了
	if _, err := tx.ExecContext(ctx, `
        UPDATE approval_step_state SET status = ?, completed_at = ?, version = version + 1
        WHERE request_id = ? AND step_no = ?`,
		StepApproved, now, in.RequestID, stepNo); err != nil {
		return err
	}

	// 次の段階があるか
	var nextStepNo int
	err = tx.QueryRowContext(ctx, `
        SELECT step_no FROM approval_step_state
        WHERE request_id = ? AND step_no > ? AND status = ?
        ORDER BY step_no LIMIT 1`, in.RequestID, stepNo, StepWaiting).Scan(&nextStepNo)

	switch {
	case errors.Is(err, sql.ErrNoRows):
		// すべての段階が完了 → 承認済み
		if _, err := tx.ExecContext(ctx, `
            UPDATE approval_request
            SET status = ?, decided_at = ?, updated_at = ?, version = version + 1
            WHERE id = ?`, StatusApproved, now, now, in.RequestID); err != nil {
			return err
		}

		_, err = notify.Create(ctx, tx, notify.New{
			Kind:         notify.KindApprovalApproved,
			Severity:     notify.SeverityInfo,
			Title:        fmt.Sprintf("承認されました: %s", typeName),
			Body:         title,
			LinkPath:     fmt.Sprintf("/approvals/%d", in.RequestID),
			SourceModule: "approval",
			SourceType:   "approval_request",
			SourceID:     &in.RequestID,
			UserIDs:      []int64{requester},
		})
		if err != nil {
			return err
		}

		note, detail := behalf(ctx, tx, in, map[string]any{"target_type": targetType, "final": true})
		audit.Record(ctx, tx, audit.Entry{
			ActorUserID: &in.ActorUserID,
			Action:      audit.ActionApprovalApprove,
			TargetType:  "approval_request",
			TargetID:    &in.RequestID,
			Summary:     fmt.Sprintf("%s を承認しました（%s）%s", typeName, title, note),
			Detail:      detail,
			IP:          in.IP, UserAgent: in.UserAgent, RequestID: in.ReqID,
		})
		return nil

	case err != nil:
		return err

	default:
		// 次の段階を有効化する
		var routeID sql.NullInt64
		var requesterDept sql.NullInt64
		if err := tx.QueryRowContext(ctx,
			`SELECT route_id, requester_dept_id FROM approval_request WHERE id = ?`, in.RequestID).
			Scan(&routeID, &requesterDept); err != nil {
			return err
		}
		if !routeID.Valid {
			return errors.New("この申請には承認ルートが設定されていません")
		}
		route, err := LoadRoute(ctx, tx, routeID.Int64)
		if err != nil {
			return err
		}
		var deptPtr *int64
		if requesterDept.Valid {
			deptPtr = &requesterDept.Int64
		}

		note, detail := behalf(ctx, tx, in, nil)
		audit.Record(ctx, tx, audit.Entry{
			ActorUserID: &in.ActorUserID,
			Action:      audit.ActionApprovalApprove,
			TargetType:  "approval_request",
			TargetID:    &in.RequestID,
			Summary:     fmt.Sprintf("%s の %d 段目を承認しました（%s）%s", typeName, stepNo, title, note),
			Detail:      detail,
			IP:          in.IP, UserAgent: in.UserAgent, RequestID: in.ReqID,
		})

		return activateStep(ctx, tx, in.RequestID, route, nextStepNo, requester, deptPtr, title, typeName, e.today())
	}
}

// finishNegative は差戻し・却下を反映する。
func (e *Engine) finishNegative(ctx context.Context, tx *sql.Tx, in ActInput, stepNo int,
	requester int64, typeName, title, now string) error {

	stepStatus, reqStatus, kind, label := StepReturned, StatusReturned, notify.KindApprovalReturned, "差し戻されました"
	auditAction := audit.ActionApprovalReturn
	if in.Action == ActionReject {
		stepStatus, reqStatus, kind, label = StepRejected, StatusRejected, notify.KindApprovalRejected, "却下されました"
		auditAction = audit.ActionApprovalReject
	}

	if _, err := tx.ExecContext(ctx, `
        UPDATE approval_step_state SET status = ?, completed_at = ?, version = version + 1
        WHERE request_id = ? AND step_no = ?`, stepStatus, now, in.RequestID, stepNo); err != nil {
		return err
	}

	decidedAt := any(nil)
	if in.Action == ActionReject {
		decidedAt = now
	}
	if _, err := tx.ExecContext(ctx, `
        UPDATE approval_request SET status = ?, decided_at = ?, updated_at = ?, version = version + 1
        WHERE id = ?`, reqStatus, decidedAt, now, in.RequestID); err != nil {
		return err
	}

	if _, err := notify.Create(ctx, tx, notify.New{
		Kind:         kind,
		Severity:     notify.SeverityWarn,
		Title:        fmt.Sprintf("%s: %s", typeName, label),
		Body:         joinNonEmpty(title, in.Comment),
		LinkPath:     fmt.Sprintf("/approvals/%d", in.RequestID),
		SourceModule: "approval",
		SourceType:   "approval_request",
		SourceID:     &in.RequestID,
		UserIDs:      []int64{requester},
	}); err != nil {
		return err
	}

	note, detail := behalf(ctx, tx, in, map[string]any{"comment": in.Comment})
	audit.Record(ctx, tx, audit.Entry{
		ActorUserID: &in.ActorUserID,
		Action:      auditAction,
		TargetType:  "approval_request",
		TargetID:    &in.RequestID,
		Summary:     fmt.Sprintf("%s を%s（%s）%s", typeName, label, title, note),
		Detail:      detail,
		IP:          in.IP, UserAgent: in.UserAgent, RequestID: in.ReqID,
	})
	return nil
}

// withdraw は申請者による取下げ。
func (e *Engine) withdraw(ctx context.Context, tx *sql.Tx, in ActInput,
	status string, requester int64, typeName, title string) error {

	if in.ActorUserID != requester {
		return fmt.Errorf("%w: 取り下げられるのは申請した本人だけです", ErrNotAssignee)
	}
	switch status {
	case StatusPending, StatusReturned, StatusDraft:
	default:
		return fmt.Errorf("%w（現在: %s）", ErrInvalidState, StatusLabel(status))
	}

	now := timeutil.NowString()
	if _, err := tx.ExecContext(ctx, `
        UPDATE approval_request SET status = ?, decided_at = ?, updated_at = ?, version = version + 1
        WHERE id = ?`, StatusWithdrawn, now, now, in.RequestID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
        UPDATE approval_step_state SET status = ?, completed_at = ?, version = version + 1
        WHERE request_id = ? AND status IN (?, ?)`,
		StepSkipped, now, in.RequestID, StepActive, StepWaiting); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
        INSERT INTO approval_action (request_id, step_no, action, actor_user_id, comment, acted_at)
        VALUES (?, ?, ?, ?, ?, ?)`,
		in.RequestID, 0, ActionWithdraw, in.ActorUserID, in.Comment, now); err != nil {
		return err
	}

	// 承認待ちだった人へ、対応不要になったことを知らせる
	assignees, err := queryIDs(ctx, tx,
		`SELECT user_id FROM approval_assignee WHERE request_id = ? AND acted_at IS NULL`, in.RequestID)
	if err != nil {
		return err
	}
	if len(assignees) > 0 {
		if _, err := notify.Create(ctx, tx, notify.New{
			Kind:           notify.KindApprovalWithdrawn,
			Severity:       notify.SeverityInfo,
			Title:          fmt.Sprintf("申請が取り下げられました: %s", typeName),
			Body:           title,
			LinkPath:       fmt.Sprintf("/approvals/%d", in.RequestID),
			SourceModule:   "approval",
			SourceType:     "approval_request",
			SourceID:       &in.RequestID,
			UserIDs:        assignees,
			ExcludeUserIDs: []int64{in.ActorUserID},
		}); err != nil {
			return err
		}
	}

	audit.Record(ctx, tx, audit.Entry{
		ActorUserID: &in.ActorUserID,
		Action:      audit.ActionApprovalWithdraw,
		TargetType:  "approval_request",
		TargetID:    &in.RequestID,
		Summary:     fmt.Sprintf("%s の申請を取り下げました（%s）", typeName, title),
		IP:          in.IP, UserAgent: in.UserAgent, RequestID: in.ReqID,
	})
	return nil
}

// ---------------------------------------------------------------------------
// 再承認
// ---------------------------------------------------------------------------

// Reopen は承認済みの対象が変更されたときに、再承認を開始する。
//
// 各モジュールは、承認済みデータの変更を許す場合に必ずこれを呼ぶこと。
// 呼ばないと「承認済みのまま中身が変わっている」状態になる。
func (e *Engine) Reopen(ctx context.Context, targetType string, targetID int64, actorUserID int64, reason string) error {
	return e.db.Tx(ctx, func(tx *sql.Tx) error {
		var (
			id        int64
			status    string
			revision  int
			decidedAt sql.NullString
			title     string
			amount    int64
			typeName  string
		)
		err := tx.QueryRowContext(ctx, `
            SELECT ar.id, ar.status, ar.revision, ar.decided_at, ar.title, ar.amount,
                   COALESCE(att.name, ar.target_type)
            FROM approval_request ar
            LEFT JOIN approval_target_type att ON att.code = ar.target_type
            WHERE ar.target_type = ? AND ar.target_id = ?
            ORDER BY ar.revision DESC, ar.id DESC LIMIT 1`, targetType, targetID).
			Scan(&id, &status, &revision, &decidedAt, &title, &amount, &typeName)
		if errors.Is(err, sql.ErrNoRows) {
			return nil // まだ申請されたことがない対象。何もしない
		}
		if err != nil {
			return err
		}
		if status != StatusApproved {
			return nil // 承認済み以外は再承認の対象外
		}

		now := timeutil.NowString()
		// 元の承認済み申請は履歴として残し、新しい版を作る
		res, err := tx.ExecContext(ctx, `
            INSERT INTO approval_request
                (target_type, target_id, title, amount, status, current_step_no,
                 requester_user_id, requester_dept_id, revision, previous_approved_at,
                 created_at, created_by, updated_at, updated_by)
            SELECT target_type, target_id, ?, ?, ?, 0,
                   requester_user_id, requester_dept_id, ?, ?,
                   ?, ?, ?, ?
            FROM approval_request WHERE id = ?`,
			title, amount, StatusDraft, revision+1, decidedAt,
			now, actorUserID, now, actorUserID, id)
		if err != nil {
			return fmt.Errorf("再承認を開始できません: %w", err)
		}
		newID, err := res.LastInsertId()
		if err != nil {
			return err
		}

		if _, err := tx.ExecContext(ctx, `
            INSERT INTO approval_action (request_id, step_no, action, actor_user_id, comment, acted_at)
            VALUES (?, 0, ?, ?, ?, ?)`,
			newID, ActionSubmit, actorUserID,
			"承認済みの内容が変更されたため、再承認が必要です。"+reason, now); err != nil {
			return err
		}

		audit.Record(ctx, tx, audit.Entry{
			ActorUserID: &actorUserID,
			Action:      audit.ActionApprovalReopen,
			TargetType:  "approval_request",
			TargetID:    &newID,
			Summary:     fmt.Sprintf("%s が変更されたため再承認が必要になりました（%s）", typeName, title),
			Detail:      map[string]any{"previous_request_id": id, "reason": reason},
		})
		return nil
	})
}

// ---------------------------------------------------------------------------
// 一覧
// ---------------------------------------------------------------------------

// ListFilter は申請一覧の絞り込み条件。
type ListFilter struct {
	Status     string
	TargetType string
	// PendingForUserID が指定されると「その人の承認待ち」だけを返す。
	PendingForUserID *int64
	// RequestedByUserID が指定されると「その人が申請したもの」だけを返す。
	RequestedByUserID *int64
	// DepartmentIDs が指定されると、申請者の部署で絞り込む（部署スコープ）。
	DepartmentIDs []int64
	// AllDepartments が true なら部署による絞り込みを行わない。
	AllDepartments bool
	Limit          int
	Offset         int
	// Sort は並べ替えの指定（ListSort の項目。ゼロ値はいつもの並び順）。見られる範囲の条件は変えない。
	Sort SortSpec
	// Viewer が指定されると、その人に見せてよい申請だけを返す（決まりは Viewer の説明のとおり。上の条件にさらに重ねる）。
	// 画面・出力へ返す一覧では必ず指定する。nil なら絞らない（業務の内部の呼び出し用）。
	Viewer *Viewer
}

// Viewer は申請を見る人。一覧・出力・詳しい画面・お知らせで、見てよい申請だけに絞るのに使う（どこでも同じ決まりにする）。
//
// 見てよいのは、次のどちらかに当たる申請。
//   - 見る人が関わっている申請: 申請した本人・いずれかの段階の承認を頼まれた人・操作したことがある人（代理を含む）・
//     いまの段階のまだ操作していない承認者から代理を頼まれている（期間中の）人。承認の流れの当事者なので、
//     対象の業務を見る権限が無くても見られる
//   - 「申請を見る」権限の範囲（全社、または申請した人の部署）に入り、かつ対象の業務（見積・経費など）を見られる種別の申請
//
// 権限は後から外れることがあるため、申請を読むたびに作り直す（申請した時点・お知らせを送った時点の権限では決めない）。
type Viewer struct {
	UserID int64
	// AllDepartments・DepartmentIDs は「申請を見る」権限の範囲（申請した人の部署で決める）。
	// どちらも無ければ（自分のみ・権限なし）、関わっている申請だけを見られる
	AllDepartments bool
	DepartmentIDs  []int64
	// ReadableTargetTypes は、対象の業務を見られる申請の種別（その業務の機能が有効で、対象を見る権限がある）。
	ReadableTargetTypes []string
}

// involvedSQL は「userID の人が関わっている申請」の条件と引数を返す（ar は approval_request）。
//
// 申請した本人・いずれかの段階の承認を頼まれた人・操作したことがある人（代理を含む）・いまの段階のまだ操作していない
// 承認者から代理を頼まれている（期間中の）人。詳しい画面の出し分け（Involvement）と同じ決まり。
func involvedSQL(userID int64, today string) (string, []any) {
	return `(ar.requester_user_id = ?
        OR EXISTS (SELECT 1 FROM approval_assignee va WHERE va.request_id = ar.id AND va.user_id = ?)
        OR EXISTS (SELECT 1 FROM approval_action vc WHERE vc.request_id = ar.id AND vc.actor_user_id = ?)
        OR (ar.status = 'pending' AND EXISTS (
            SELECT 1 FROM approval_assignee vd
            WHERE vd.request_id = ar.id AND vd.step_no = ar.current_step_no AND vd.acted_at IS NULL
              AND vd.user_id IN (` + activeDelegatorsSQL + `))))`,
		[]any{userID, userID, userID, userID, today, today}
}

// cond は、見る人に見せてよい申請の条件と引数を返す（ar は approval_request。today は代理の期間の判定に使う日付）。
func (v Viewer) cond(today string) (string, []any) {
	cond, args := involvedSQL(v.UserID, today)
	if len(v.ReadableTargetTypes) == 0 || (!v.AllDepartments && len(v.DepartmentIDs) == 0) {
		// 範囲に入る申請でも、対象の業務を見られる種別が無い（または範囲が無い）: 関わっている申請だけ
		return cond, args
	}
	scope := ""
	if !v.AllDepartments {
		scope = "ar.requester_dept_id IN (" + placeholders(len(v.DepartmentIDs)) + ") AND "
		for _, id := range v.DepartmentIDs {
			args = append(args, id)
		}
	}
	scope += "ar.target_type IN (" + placeholders(len(v.ReadableTargetTypes)) + ")"
	for _, t := range v.ReadableTargetTypes {
		args = append(args, t)
	}
	return "(" + cond + " OR (" + scope + "))", args
}

// visibleChunk は、VisibleIDs で 1 回の問い合わせに入れる申請の数（SQL の引数の数の上限を超えないように分ける）。
const visibleChunk = 400

// VisibleIDs は、ids の申請のうち、見る人 v に見せてよいものの ID を返す（決まりは Viewer の説明のとおり）。
// 詳しい画面と、申請についてのお知らせの絞り込みに使う。無い申請は含めない。
func (e *Engine) VisibleIDs(ctx context.Context, v Viewer, ids []int64) (map[int64]bool, error) {
	out := map[int64]bool{}
	today := e.today()
	for start := 0; start < len(ids); start += visibleChunk {
		end := start + visibleChunk
		if end > len(ids) {
			end = len(ids)
		}
		chunk := ids[start:end]
		cond, condArgs := v.cond(today)
		args := make([]any, 0, len(chunk)+len(condArgs))
		for _, id := range chunk {
			args = append(args, id)
		}
		rows, err := e.db.Read().QueryContext(ctx, `
            SELECT ar.id FROM approval_request ar
            WHERE ar.id IN (`+placeholders(len(chunk))+`) AND `+cond, append(args, condArgs...)...)
		if err != nil {
			return nil, fmt.Errorf("申請を見てよいかを確かめられません: %w", err)
		}
		for rows.Next() {
			var id int64
			if err := rows.Scan(&id); err != nil {
				_ = rows.Close()
				return nil, err
			}
			out[id] = true
		}
		if err := rows.Close(); err != nil {
			return nil, err
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// VisibleSQL は、見る人 v に見せてよい申請の ID を選ぶ副問い合わせ（SELECT ar.id FROM approval_request ar WHERE …）と
// 引数を返す（決まりは Viewer の説明のとおり）。申請についてのお知らせを、読むときに絞るのに使う。
func (e *Engine) VisibleSQL(v Viewer) (string, []any) {
	cond, args := v.cond(e.today())
	return "SELECT ar.id FROM approval_request ar WHERE " + cond, args
}

// PendingForSQL は「userID の人の承認待ち（代理として届いているものを含む）」の条件と引数を返す（ar は approval_request）。
// 申請の一覧の「自分の承認待ち」（view=pending）と同じ決まり。横断検索で、一覧に出るものと同じ範囲にするために使う。
func (e *Engine) PendingForSQL(userID int64) (string, []any) { return pendingFor(userID, e.today()) }

// CanView は、見る人 v が申請 requestID を見てよいかを返す（VisibleIDs と同じ決まり）。
func (e *Engine) CanView(ctx context.Context, v Viewer, requestID int64) (bool, error) {
	ids, err := e.VisibleIDs(ctx, v, []int64{requestID})
	if err != nil {
		return false, err
	}
	return ids[requestID], nil
}

// List は申請の一覧を返す。
func (e *Engine) List(ctx context.Context, f ListFilter) ([]Request, int, error) {
	where := []string{"1=1"}
	args := []any{}

	if f.Status != "" {
		where = append(where, "ar.status = ?")
		args = append(args, f.Status)
	}
	if f.TargetType != "" {
		where = append(where, "ar.target_type = ?")
		args = append(args, f.TargetType)
	}
	if f.RequestedByUserID != nil {
		where = append(where, "ar.requester_user_id = ?")
		args = append(args, *f.RequestedByUserID)
	}
	if f.PendingForUserID != nil {
		// 自分が承認者のもの。代理を頼まれている期間は、頼んだ人の承認待ちも（自分の申請は除く）
		cond, condArgs := pendingFor(*f.PendingForUserID, e.today())
		where = append(where, `ar.status = 'pending' AND `+cond)
		args = append(args, condArgs...)
	}
	if !f.AllDepartments && f.RequestedByUserID == nil {
		if len(f.DepartmentIDs) == 0 {
			where = append(where, "1=0")
		} else {
			ph := ""
			for i, id := range f.DepartmentIDs {
				if i > 0 {
					ph += ","
				}
				ph += "?"
				args = append(args, id)
			}
			where = append(where, "ar.requester_dept_id IN ("+ph+")")
		}
	}
	if f.Viewer != nil {
		// 見る人に見せてよい申請だけ（関わっている申請か、対象の業務を見られる種別の申請）
		cond, condArgs := f.Viewer.cond(e.today())
		where = append(where, cond)
		args = append(args, condArgs...)
	}

	clause := ""
	for i, w := range where {
		if i > 0 {
			clause += " AND "
		}
		clause += w
	}

	var total int
	if err := e.db.Read().QueryRowContext(ctx,
		`SELECT COUNT(*) FROM approval_request ar WHERE `+clause, args...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("申請の件数を取得できません: %w", err)
	}

	limit := f.Limit
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	offset := f.Offset
	if offset < 0 {
		offset = 0
	}

	rows, err := e.db.Read().QueryContext(ctx, `
        SELECT ar.id, ar.target_type, COALESCE(att.name, ar.target_type), ar.target_id,
               ar.title, ar.amount, ar.status, ar.current_step_no,
               ar.requester_user_id, COALESCE(u.display_name,''),
               COALESCE(ar.requested_at,''), COALESCE(ar.decided_at,''), ar.revision, ar.version
        FROM approval_request ar
        LEFT JOIN approval_target_type att ON att.code = ar.target_type
        LEFT JOIN app_user u ON u.id = ar.requester_user_id
        WHERE `+clause+`
        ORDER BY `+ListSort.OrderBy(f.Sort)+`
        LIMIT ? OFFSET ?`, append(args, limit, offset)...)
	if err != nil {
		return nil, 0, fmt.Errorf("申請一覧を取得できません: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var list []Request
	for rows.Next() {
		var r Request
		if err := rows.Scan(&r.ID, &r.TargetType, &r.TargetTypeName, &r.TargetID,
			&r.Title, &r.Amount, &r.Status, &r.CurrentStepNo,
			&r.RequesterUserID, &r.RequesterName,
			&r.RequestedAt, &r.DecidedAt, &r.Revision, &r.Version); err != nil {
			return nil, 0, err
		}
		r.StatusLabel = StatusLabel(r.Status)
		list = append(list, r)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	_ = rows.Close()
	// 「自分の承認待ち」では、代理として届いているものに本来の承認者の名前を付ける
	if f.PendingForUserID != nil && len(list) > 0 {
		if err := e.fillDelegatedFrom(ctx, list, *f.PendingForUserID); err != nil {
			return nil, 0, err
		}
	}
	return list, total, nil
}

// PendingCount はその人の承認待ち件数を返す（ダッシュボード表示用）。
// 代理を頼まれている期間は、頼んだ人の承認待ちも数える（「自分の承認待ち」の一覧と同じ条件）。
func (e *Engine) PendingCount(ctx context.Context, userID int64) (int, error) {
	var n int
	cond, args := pendingFor(userID, e.today())
	err := e.db.Read().QueryRowContext(ctx, `
        SELECT COUNT(*) FROM approval_request ar WHERE ar.status = 'pending' AND `+cond, args...).Scan(&n)
	return n, err
}

func joinNonEmpty(parts ...string) string {
	out := ""
	for _, p := range parts {
		if p == "" {
			continue
		}
		if out != "" {
			out += " / "
		}
		out += p
	}
	return out
}
