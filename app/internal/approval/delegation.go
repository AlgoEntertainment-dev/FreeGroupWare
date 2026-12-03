package approval

// 代理承認の設定（open-issues P1-7）
//
// 決まりごと
//   - 期間は日本時間の日付（開始日の 0 時から終了日の 23 時 59 分まで）。開始日と終了日が同じ 1 日だけの代理もできる。
//     期間は 1 年以内。開始日はきょう以降（始まっている代理の開始日は変えられない）
//   - 本来の承認者と同じ人は代理にできない。代理の人は、ログインできて、承認の権限（申請を見る・承認する）がある人
//   - 同じ人の代理は、期間が重ならないように 1 人だけ。重なるときは断る（黙って置き換えない）
//   - 代理の代理はできない。不在の予定の人（自分の代理を立てている人）を代理にすること、
//     代理を頼まれている期間に自分の代理を立てること、のどちらも断る（エンジンも 1 段しかたどらない）
//   - 代理の人は、期間中だけ、頼んだ人の承認待ちを「自分の承認待ち」で見て、承認・差戻し・却下できる。
//     自分の申請は代理でもできない。履歴には「（○○さんの代理）」と残る
//   - 終了は is_active = 0（行は消さない）。設定・変更・終了は操作履歴に残し、代理の人へお知らせを送る
//     （ほかの人が設定したときは、頼んだ人へも）

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"gyomu/app/internal/audit"
	"gyomu/app/internal/biz"
	"gyomu/app/internal/notify"
	"gyomu/app/internal/rbac"
	"gyomu/app/internal/store"
	"gyomu/app/internal/timeutil"
)

// KindDelegation は代理承認の設定のお知らせの種類（notification.kind）。
const KindDelegation = "approval_delegation"

// 代理承認の状態。
const (
	DelegationScheduled = "scheduled" // これから
	DelegationActive    = "active"    // 代理中
	DelegationExpired   = "expired"   // 期間が終わった
	DelegationEnded     = "ended"     // 途中で終了した（取り消した）
)

// 代理承認の設定で断るときの種類（画面側の分岐に使う）。
const (
	CodeDelegationOverlap = "delegation_overlap"
	CodeDelegationChain   = "delegation_chain"
	CodeDelegationClosed  = "delegation_closed"
)

// activeDelegatorsSQL は「? の人に、いま代理を頼んでいる人」の副問い合わせ。引数は、代理の人・きょう・きょう。
const activeDelegatorsSQL = `SELECT d.from_user_id FROM approval_delegation d
    WHERE d.to_user_id = ? AND d.is_active = 1 AND d.starts_on <= ? AND d.ends_on >= ?`

// pendingFor は「userID の人の承認待ち（代理として届いているものを含む）」の条件と引数を返す（ar は approval_request）。
//
// 代理として届くのは、代理を頼んでいる承認者がまだ操作していないもの。自分の申請と、自分もその段階の承認者のもの
// （自分の枠で操作する）は、代理としては数えない。承認エンジンの Act と同じ決まり。
func pendingFor(userID int64, today string) (string, []any) {
	return `EXISTS (
        SELECT 1 FROM approval_assignee aa
        WHERE aa.request_id = ar.id AND aa.step_no = ar.current_step_no AND aa.acted_at IS NULL
          AND (aa.user_id = ?
               OR (ar.requester_user_id <> ?
                   AND aa.user_id IN (` + activeDelegatorsSQL + `)
                   AND NOT EXISTS (SELECT 1 FROM approval_assignee me
                                   WHERE me.request_id = ar.id AND me.step_no = ar.current_step_no AND me.user_id = ?))))`,
		[]any{userID, userID, userID, today, today, userID}
}

func placeholders(n int) string {
	return strings.TrimSuffix(strings.Repeat("?,", n), ",")
}

// fillDelegatedFrom は「自分の承認待ち」の一覧で、代理として届いているものに本来の承認者の名前を付ける。
func (e *Engine) fillDelegatedFrom(ctx context.Context, list []Request, userID int64) error {
	args := make([]any, 0, len(list)+4)
	for _, r := range list {
		args = append(args, r.ID)
	}
	today := e.today()
	args = append(args, userID, today, today, userID)
	rows, err := e.db.Read().QueryContext(ctx, `
        SELECT ar.id, COALESCE(u.display_name, '')
        FROM approval_request ar
        JOIN approval_assignee aa ON aa.request_id = ar.id AND aa.step_no = ar.current_step_no AND aa.acted_at IS NULL
        JOIN app_user u ON u.id = aa.user_id
        WHERE ar.id IN (`+placeholders(len(list))+`)
          AND aa.user_id IN (`+activeDelegatorsSQL+`)
          AND NOT EXISTS (SELECT 1 FROM approval_assignee me
                          WHERE me.request_id = ar.id AND me.step_no = ar.current_step_no AND me.user_id = ?)
        ORDER BY ar.id, aa.id`, args...)
	if err != nil {
		return fmt.Errorf("代理承認の設定を確認できません: %w", err)
	}
	defer func() { _ = rows.Close() }()
	names := map[int64][]string{}
	for rows.Next() {
		var id int64
		var name string
		if err := rows.Scan(&id, &name); err != nil {
			return err
		}
		names[id] = append(names[id], name)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for i := range list {
		list[i].DelegatedFrom = names[list[i].ID]
	}
	return nil
}

// notifyDelegates は、承認を頼んだ人（assignees）が代理を頼んでいるとき、いま期間中の代理の人にも知らせる。
//
// 承認者本人（自分の枠で届いている）・申請した本人（代理でも操作できない）・ログインできない人には送らない。
func notifyDelegates(ctx context.Context, tx *sql.Tx, requestID int64, assignees []int64, requester int64, title, typeName, today string) error {
	if len(assignees) == 0 {
		return nil
	}
	args := []any{today, today}
	for _, id := range assignees {
		args = append(args, id)
	}
	rows, err := tx.QueryContext(ctx, `
        SELECT d.to_user_id, COALESCE(f.display_name, '')
        FROM approval_delegation d
        JOIN app_user f ON f.id = d.from_user_id
        JOIN app_user t ON t.id = d.to_user_id AND t.is_active = 1 AND t.deleted_at IS NULL
        WHERE d.is_active = 1 AND d.starts_on <= ? AND d.ends_on >= ?
          AND d.from_user_id IN (`+placeholders(len(assignees))+`)
        ORDER BY d.to_user_id, d.id`, args...)
	if err != nil {
		return fmt.Errorf("代理承認の設定を確認できません: %w", err)
	}
	names := map[int64][]string{}
	var order []int64
	for rows.Next() {
		var to int64
		var from string
		if err := rows.Scan(&to, &from); err != nil {
			_ = rows.Close()
			return err
		}
		if _, ok := names[to]; !ok {
			order = append(order, to)
		}
		names[to] = append(names[to], from)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	// 書き込みの接続は 1 本のため、行を閉じてからお知らせを作る
	if err := rows.Close(); err != nil {
		return err
	}
	isAssignee := map[int64]bool{}
	for _, id := range assignees {
		isAssignee[id] = true
	}
	for _, to := range order {
		if isAssignee[to] || to == requester {
			continue
		}
		rid := requestID
		if _, err := notify.Create(ctx, tx, notify.New{
			Kind:         notify.KindApprovalRequested,
			Severity:     notify.SeverityInfo,
			Title:        fmt.Sprintf("承認をお願いします（%sさんの代理）: %s", strings.Join(names[to], "さん・"), typeName),
			Body:         title,
			LinkPath:     fmt.Sprintf("/approvals/%d", requestID),
			SourceModule: "approval",
			SourceType:   "approval_request",
			SourceID:     &rid,
			UserIDs:      []int64{to},
		}); err != nil {
			return err
		}
	}
	return nil
}

// behalf は、代理として操作したときに操作履歴へ添える文（「（○○さんの代理）」）と詳細を返す。
func behalf(ctx context.Context, q store.Queryer, in ActInput, base map[string]any) (string, any) {
	if in.onBehalfOf == 0 {
		if base == nil {
			return "", nil
		}
		return "", base
	}
	var name string
	_ = q.QueryRowContext(ctx, `SELECT display_name FROM app_user WHERE id = ?`, in.onBehalfOf).Scan(&name)
	detail := map[string]any{}
	for k, v := range base {
		detail[k] = v
	}
	detail["on_behalf_of_user_id"] = in.onBehalfOf
	return fmt.Sprintf("（%sさんの代理）", name), detail
}

// ---------------------------------------------------------------------------
// 申請への関わり（画面の出し分けと、見てよいかの判断）
// ---------------------------------------------------------------------------

// Involvement は、ある人がある申請にどう関わっているか。
type Involvement struct {
	// Assignee は、いずれかの段階の承認者（に指定された人）。
	Assignee bool `json:"assignee"`
	// Acted は、この申請を操作したことがある（代理を含む）。
	Acted bool `json:"acted"`
	// CanAct は、いまの段階で承認・差戻し・却下ができる（自分の枠か、代理として）。
	CanAct bool `json:"can_act"`
	// OnBehalfOf は、代理として操作できるときの本来の承認者の名前。
	OnBehalfOf []string `json:"on_behalf_of"`
}

// Involvement は、userID の人が申請 requestID にどう関わっているかを返す（承認エンジンの Act と同じ決まり）。
func (e *Engine) Involvement(ctx context.Context, requestID, userID int64) (Involvement, error) {
	q := e.db.Read()
	inv := Involvement{OnBehalfOf: []string{}}
	var status string
	var step int
	var requester int64
	err := q.QueryRowContext(ctx, `SELECT status, current_step_no, requester_user_id FROM approval_request WHERE id = ?`, requestID).
		Scan(&status, &step, &requester)
	if errors.Is(err, sql.ErrNoRows) {
		return inv, store.ErrNotFound
	}
	if err != nil {
		return inv, err
	}
	var n, open int
	if err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM approval_assignee WHERE request_id = ? AND user_id = ?`, requestID, userID).Scan(&n); err != nil {
		return inv, err
	}
	inv.Assignee = n > 0
	if err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM approval_action WHERE request_id = ? AND actor_user_id = ?`, requestID, userID).Scan(&n); err != nil {
		return inv, err
	}
	inv.Acted = n > 0
	if status != StatusPending {
		return inv, nil
	}
	// いまの段階の承認者なら、自分の枠で操作する（代理としては操作しない）
	if err := q.QueryRowContext(ctx, `
        SELECT COUNT(*), COALESCE(SUM(CASE WHEN acted_at IS NULL THEN 1 ELSE 0 END), 0)
        FROM approval_assignee WHERE request_id = ? AND step_no = ? AND user_id = ?`, requestID, step, userID).Scan(&n, &open); err != nil {
		return inv, err
	}
	if n > 0 {
		inv.CanAct = open > 0
		return inv, nil
	}
	if requester == userID {
		return inv, nil
	}
	today := e.today()
	rows, err := q.QueryContext(ctx, `
        SELECT COALESCE(u.display_name, '') FROM approval_assignee aa JOIN app_user u ON u.id = aa.user_id
        WHERE aa.request_id = ? AND aa.step_no = ? AND aa.acted_at IS NULL
          AND aa.user_id IN (`+activeDelegatorsSQL+`)
        ORDER BY aa.id`, requestID, step, userID, today, today)
	if err != nil {
		return inv, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return inv, err
		}
		inv.OnBehalfOf = append(inv.OnBehalfOf, name)
	}
	inv.CanAct = len(inv.OnBehalfOf) > 0
	return inv, rows.Err()
}

// ---------------------------------------------------------------------------
// 代理承認の設定
// ---------------------------------------------------------------------------

// Delegation は代理承認の設定 1 件。
type Delegation struct {
	ID             int64  `json:"id"`
	FromUserID     int64  `json:"from_user_id"`
	FromName       string `json:"from_name"`
	FromDepartment string `json:"from_department"`
	ToUserID       int64  `json:"to_user_id"`
	ToName         string `json:"to_name"`
	ToDepartment   string `json:"to_department"`
	StartsOn       string `json:"starts_on"`
	EndsOn         string `json:"ends_on"`
	PeriodLabel    string `json:"period_label"`
	Reason         string `json:"reason"`
	IsActive       bool   `json:"is_active"`
	Status         string `json:"status"`
	StatusLabel    string `json:"status_label"`
	CreatedAt      string `json:"created_at"`
	CreatedByName  string `json:"created_by_name"`
	UpdatedAt      string `json:"updated_at"`
	UpdatedByName  string `json:"updated_by_name"`
	Version        int    `json:"version"`
	// CanManage は、見ている人がこの代理を変更・終了できるか（HTTP 層が埋める）。
	CanManage bool `json:"can_manage"`
}

// Closed は、終了した・期間が終わった代理か（変更・終了できない）。
func (d *Delegation) Closed() bool {
	return d.Status == DelegationEnded || d.Status == DelegationExpired
}

func delegationStatus(active bool, starts, ends, today string) (string, string) {
	switch {
	case !active:
		return DelegationEnded, "終了"
	case ends < today:
		return DelegationExpired, "期間終了"
	case starts > today:
		return DelegationScheduled, "これから"
	default:
		return DelegationActive, "代理中"
	}
}

var weekdays = []string{"日", "月", "火", "水", "木", "金", "土"}

// dateLabel は日付を「2026/9/1(火)」の形にする（お知らせ・操作履歴・説明に使う）。
func dateLabel(date string) string {
	t, err := time.Parse(timeutil.DateLayout, date)
	if err != nil {
		return date
	}
	return fmt.Sprintf("%d/%d/%d(%s)", t.Year(), int(t.Month()), t.Day(), weekdays[t.Weekday()])
}

func periodLabel(starts, ends string) string {
	if starts == ends {
		return dateLabel(starts)
	}
	return dateLabel(starts) + "〜" + dateLabel(ends)
}

func validDate(s string) bool {
	if len(s) != len(timeutil.DateLayout) {
		return false
	}
	_, err := time.Parse(timeutil.DateLayout, s)
	return err == nil
}

// lastDayWithinYear は、開始日から 1 年以内の最後の日（1 年後の前の日）を返す（うるう年も正しく数える）。
func lastDayWithinYear(start string) string {
	t, err := time.Parse(timeutil.DateLayout, start)
	if err != nil {
		return start
	}
	return t.AddDate(1, 0, -1).Format(timeutil.DateLayout)
}

// Today は、代理承認の期間の判定に使う、きょうの日付（日本時間）を返す。
func (e *Engine) Today() string { return e.today() }

const delegationSelect = `
        SELECT d.id, d.from_user_id, COALESCE(fu.display_name, ''), COALESCE(fd.name, ''),
               d.to_user_id, COALESCE(tu.display_name, ''), COALESCE(td.name, ''),
               d.starts_on, d.ends_on, d.reason, d.is_active,
               d.created_at, COALESCE(cu.display_name, ''), d.updated_at, COALESCE(uu.display_name, ''), d.version
        FROM approval_delegation d
        LEFT JOIN app_user fu   ON fu.id = d.from_user_id
        LEFT JOIN employee fe   ON fe.id = fu.employee_id AND fe.deleted_at IS NULL
        LEFT JOIN department fd ON fd.id = fe.department_id AND fd.deleted_at IS NULL
        LEFT JOIN app_user tu   ON tu.id = d.to_user_id
        LEFT JOIN employee te   ON te.id = tu.employee_id AND te.deleted_at IS NULL
        LEFT JOIN department td ON td.id = te.department_id AND td.deleted_at IS NULL
        LEFT JOIN app_user cu   ON cu.id = d.created_by
        LEFT JOIN app_user uu   ON uu.id = d.updated_by`

type rowScanner interface {
	Scan(dest ...any) error
}

func scanDelegation(r rowScanner, today string) (*Delegation, error) {
	var d Delegation
	var active int
	if err := r.Scan(&d.ID, &d.FromUserID, &d.FromName, &d.FromDepartment, &d.ToUserID, &d.ToName, &d.ToDepartment,
		&d.StartsOn, &d.EndsOn, &d.Reason, &active, &d.CreatedAt, &d.CreatedByName, &d.UpdatedAt, &d.UpdatedByName, &d.Version); err != nil {
		return nil, err
	}
	d.IsActive = active == 1
	d.Status, d.StatusLabel = delegationStatus(d.IsActive, d.StartsOn, d.EndsOn, today)
	d.PeriodLabel = periodLabel(d.StartsOn, d.EndsOn)
	return &d, nil
}

func loadDelegation(ctx context.Context, q store.Queryer, id int64, today string) (*Delegation, error) {
	d, err := scanDelegation(q.QueryRowContext(ctx, delegationSelect+` WHERE d.id = ?`, id), today)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, store.ErrNotFound
	}
	return d, err
}

// DelegationFilter は代理承認の一覧の条件。
type DelegationFilter struct {
	// Mine が 0 でなければ、その人が頼んだもの・頼まれたものだけ（LimitDepartments のときは、それに部署の分を足す）。
	Mine int64
	// LimitDepartments が true なら、頼んだ人か頼まれた人の部署が DepartmentIDs のどれかのものだけ（Mine の分は含める）。
	LimitDepartments bool
	DepartmentIDs    []int64
	// IncludeClosed が false なら、これからのもの・代理中のものだけ。
	IncludeClosed bool
}

// Delegation は代理承認の設定 1 件を返す。
func (e *Engine) Delegation(ctx context.Context, id int64) (*Delegation, error) {
	return loadDelegation(ctx, e.db.Read(), id, e.today())
}

// Delegations は代理承認の設定の一覧を返す（代理中・これからのものを先に、終わったものは新しい順）。
func (e *Engine) Delegations(ctx context.Context, f DelegationFilter) ([]Delegation, error) {
	today := e.today()
	where := []string{"1=1"}
	var args []any
	switch {
	case f.LimitDepartments:
		part := "d.from_user_id = ? OR d.to_user_id = ?"
		args = append(args, f.Mine, f.Mine)
		if len(f.DepartmentIDs) > 0 {
			ph := placeholders(len(f.DepartmentIDs))
			part += " OR fe.department_id IN (" + ph + ") OR te.department_id IN (" + ph + ")"
			for i := 0; i < 2; i++ {
				for _, id := range f.DepartmentIDs {
					args = append(args, id)
				}
			}
		}
		where = append(where, "("+part+")")
	case f.Mine != 0:
		where = append(where, "(d.from_user_id = ? OR d.to_user_id = ?)")
		args = append(args, f.Mine, f.Mine)
	}
	if !f.IncludeClosed {
		where = append(where, "d.is_active = 1 AND d.ends_on >= ?")
		args = append(args, today)
	}
	args = append(args, today, today)
	rows, err := e.db.Read().QueryContext(ctx, delegationSelect+`
        WHERE `+strings.Join(where, " AND ")+`
        ORDER BY CASE WHEN d.is_active = 1 AND d.ends_on >= ? THEN 0 ELSE 1 END,
                 CASE WHEN d.is_active = 1 AND d.ends_on >= ? THEN d.starts_on ELSE '' END,
                 d.updated_at DESC, d.id DESC
        LIMIT 500`, args...)
	if err != nil {
		return nil, fmt.Errorf("代理承認の設定を読み込めません: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := []Delegation{}
	for rows.Next() {
		d, err := scanDelegation(rows, today)
		if err != nil {
			return nil, err
		}
		out = append(out, *d)
	}
	return out, rows.Err()
}

// DelegationCandidate は、代理の人・本来の承認者に選べる人（ログインできて、承認の権限がある人）。
type DelegationCandidate struct {
	ID         int64  `json:"id"`
	Name       string `json:"name"`
	Department string `json:"department"`
}

// approvalPermsSQL は、ユーザー u が「申請を見る」「承認する」の両方の権限を持つかの条件。
// 権限の判定と同じ v_user_permission を見る（人ごとに個別に設定した人を含む）。
const approvalPermsSQL = `(SELECT COUNT(DISTINCT vp.permission) FROM v_user_permission vp
        WHERE vp.user_id = u.id AND vp.permission IN ('` + rbac.PermApprovalRead + `', '` + rbac.PermApprovalApprove + `')) = 2`

// DelegationCandidates は、代理の人・本来の承認者に選べる人を、部署の並び順に返す。
func (e *Engine) DelegationCandidates(ctx context.Context) ([]DelegationCandidate, error) {
	rows, err := e.db.Read().QueryContext(ctx, `
        SELECT u.id, u.display_name, COALESCE(dp.name, '')
        FROM app_user u
        LEFT JOIN employee em ON em.id = u.employee_id AND em.deleted_at IS NULL
        LEFT JOIN department dp ON dp.id = em.department_id AND dp.deleted_at IS NULL
        WHERE u.deleted_at IS NULL AND u.is_active = 1 AND `+approvalPermsSQL+`
        ORDER BY COALESCE(dp.sort_order, 999999), u.display_name, u.id`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []DelegationCandidate{}
	for rows.Next() {
		var c DelegationCandidate
		if err := rows.Scan(&c.ID, &c.Name, &c.Department); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// userState は、ユーザーの名前・ログインできるか・承認の権限（見る・承認する）があるかを返す。
func userState(ctx context.Context, q store.Queryer, id int64) (name string, active, canApprove, found bool, err error) {
	var a, can int
	err = q.QueryRowContext(ctx, `SELECT u.display_name, u.is_active, CASE WHEN `+approvalPermsSQL+` THEN 1 ELSE 0 END
        FROM app_user u WHERE u.id = ? AND u.deleted_at IS NULL`, id).Scan(&name, &a, &can)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, false, false, nil
	}
	if err != nil {
		return "", false, false, false, err
	}
	return name, a == 1, can == 1, true, nil
}

// DelegationInput は代理承認の設定の入力。
type DelegationInput struct {
	// FromUserID は本来の承認者（代理を頼む人）。変更のときは変えられない（元のまま）。
	FromUserID int64
	ToUserID   int64
	StartsOn   string
	EndsOn     string
	Reason     string
	// Version は画面が読み込んだときの版（変更のとき）。
	Version int
	// RequestKey は設定の送信の識別子（押し直しで二重に設定しない。biz.LookupRequestKey）。
	RequestKey string
}

// checkDelegation は入力と、ほかの代理との重なり・代理の代理を確かめる（cur は変更前。新しく作るときは nil）。
func checkDelegation(ctx context.Context, tx *sql.Tx, in *DelegationInput, cur *Delegation, today string, actor biz.Actor) error {
	in.Reason = strings.TrimSpace(in.Reason)
	in.StartsOn = strings.TrimSpace(in.StartsOn)
	in.EndsOn = strings.TrimSpace(in.EndsOn)
	errs := map[string]string{}
	if in.FromUserID <= 0 {
		errs["from_user_id"] = "代理を頼む人（本来の承認者）を選んでください。"
	}
	switch {
	case in.ToUserID <= 0:
		errs["to_user_id"] = "代理の人を選んでください。"
	case in.ToUserID == in.FromUserID:
		errs["to_user_id"] = "本来の承認者と同じ人は、代理の人にできません。別の人を選んでください。"
	}
	startOK, endOK := validDate(in.StartsOn), validDate(in.EndsOn)
	if !startOK {
		errs["starts_on"] = "開始日を日付で入力してください。"
	}
	if !endOK {
		errs["ends_on"] = "終了日を日付で入力してください。"
	}
	if startOK && (cur == nil || cur.StartsOn != in.StartsOn) {
		switch {
		case cur != nil && cur.StartsOn <= today:
			errs["starts_on"] = "始まっている代理の開始日は変えられません。"
		case in.StartsOn < today:
			errs["starts_on"] = "開始日は、きょう以降の日にしてください。"
		}
	}
	if startOK && endOK {
		switch {
		case in.EndsOn < in.StartsOn:
			errs["ends_on"] = "終了日は、開始日と同じ日か、それより後の日にしてください。"
		case in.EndsOn < today:
			errs["ends_on"] = "終了日は、きょう以降の日にしてください。"
		case in.EndsOn > lastDayWithinYear(in.StartsOn):
			errs["ends_on"] = "代理の期間は 1 年以内にしてください。"
		}
	}
	if utf8.RuneCountInString(in.Reason) > 200 {
		errs["reason"] = "理由は 200 文字以内で入力してください。"
	}
	if len(errs) > 0 {
		return biz.Invalid(errs)
	}

	fromName, _, fromCan, found, err := userState(ctx, tx, in.FromUserID)
	if err != nil {
		return err
	}
	if !found {
		return biz.InvalidField("from_user_id", "代理を頼む人が見つかりません。選び直してください。")
	}
	if !fromCan {
		return biz.InvalidField("from_user_id", fmt.Sprintf("%sさんには承認の権限が無いため、代理を立てる必要はありません。", fromName))
	}
	toName, toActive, toCan, found, err := userState(ctx, tx, in.ToUserID)
	if err != nil {
		return err
	}
	switch {
	case !found:
		return biz.InvalidField("to_user_id", "代理の人が見つかりません。選び直してください。")
	case !toActive:
		return biz.InvalidField("to_user_id", fmt.Sprintf("%sさんはログインできない（無効な）ユーザーのため、代理の人に選べません。", toName))
	case !toCan:
		return biz.InvalidField("to_user_id", fmt.Sprintf("%sさんには承認の権限（申請を見る・承認する）が無いため、代理の人に選べません。役割と権限の画面で「承認者」などの役割を付けてください。", toName))
	}

	var excludeID int64
	if cur != nil {
		excludeID = cur.ID
	}
	// 同じ人の代理は、期間が重ならないように 1 人だけ
	var s, en, name string
	err = tx.QueryRowContext(ctx, `
        SELECT d.starts_on, d.ends_on, COALESCE(u.display_name, '') FROM approval_delegation d JOIN app_user u ON u.id = d.to_user_id
        WHERE d.from_user_id = ? AND d.is_active = 1 AND d.id <> ? AND d.starts_on <= ? AND d.ends_on >= ?
        ORDER BY d.starts_on LIMIT 1`, in.FromUserID, excludeID, in.EndsOn, in.StartsOn).Scan(&s, &en, &name)
	switch {
	case err == nil:
		who := fromName + "さんの"
		if in.FromUserID == actor.UserID {
			who = "あなたの"
		}
		return biz.State(CodeDelegationOverlap,
			fmt.Sprintf("この期間には、すでに%s代理（%sさん・%s）が設定されています。", who, name, periodLabel(s, en)),
			"期間が重ならないようにするか、先にその代理を変更・終了してください。")
	case !errors.Is(err, sql.ErrNoRows):
		return err
	}
	// 代理の代理はできない（1）: 代理の人が、この期間に自分の代理を立てている（不在の予定）
	err = tx.QueryRowContext(ctx, `
        SELECT d.starts_on, d.ends_on, COALESCE(u.display_name, '') FROM approval_delegation d JOIN app_user u ON u.id = d.to_user_id
        WHERE d.from_user_id = ? AND d.is_active = 1 AND d.starts_on <= ? AND d.ends_on >= ?
        ORDER BY d.starts_on LIMIT 1`, in.ToUserID, in.EndsOn, in.StartsOn).Scan(&s, &en, &name)
	switch {
	case err == nil:
		return biz.State(CodeDelegationChain,
			fmt.Sprintf("%sさんは、この期間（%s）にご自身の代理を%sさんに頼んでいます（不在の予定です）。", toName, periodLabel(s, en), name),
			"代理の代理はできないため、別の人を選んでください。")
	case !errors.Is(err, sql.ErrNoRows):
		return err
	}
	// 代理の代理はできない（2）: 頼む人が、この期間にほかの人の代理を頼まれている
	err = tx.QueryRowContext(ctx, `
        SELECT d.starts_on, d.ends_on, COALESCE(u.display_name, '') FROM approval_delegation d JOIN app_user u ON u.id = d.from_user_id
        WHERE d.to_user_id = ? AND d.is_active = 1 AND d.id <> ? AND d.starts_on <= ? AND d.ends_on >= ?
        ORDER BY d.starts_on LIMIT 1`, in.FromUserID, excludeID, in.EndsOn, in.StartsOn).Scan(&s, &en, &name)
	switch {
	case err == nil:
		who := fromName + "さんは"
		if in.FromUserID == actor.UserID {
			who = "あなたは"
		}
		return biz.State(CodeDelegationChain,
			fmt.Sprintf("この期間（%s）、%s%sさんの代理を頼まれています。", periodLabel(s, en), who, name),
			fmt.Sprintf("代理の代理はできません。%sさんに代理を別の人へ変えてもらうか、期間が重ならないようにしてください。", name))
	case !errors.Is(err, sql.ErrNoRows):
		return err
	}
	return nil
}

// delegationNotice は代理承認の設定についてのお知らせを 1 人へ送る（操作した本人には送らない）。
func delegationNotice(ctx context.Context, tx *sql.Tx, d *Delegation, actor biz.Actor, userID int64, title, body, link string) error {
	id, by := d.ID, actor.UserID
	_, err := notify.Create(ctx, tx, notify.New{
		Kind: KindDelegation, Severity: notify.SeverityInfo, Title: title, Body: body, LinkPath: link,
		SourceModule: "approval", SourceType: "approval_delegation", SourceID: &id, CreatedBy: &by,
		UserIDs: []int64{userID}, ExcludeUserIDs: []int64{actor.UserID},
	})
	return err
}

func reasonText(reason string) string {
	if reason == "" {
		return ""
	}
	return "理由: " + reason
}

// noticeStarted は、代理の人へ「代理を頼まれた」ことを知らせる（ほかの人が設定したときは、頼んだ人へも）。
func noticeStarted(ctx context.Context, tx *sql.Tx, d *Delegation, actor biz.Actor, changed bool) error {
	title := fmt.Sprintf("代理承認を頼まれました（%sさんの代理・%s）", d.FromName, d.PeriodLabel)
	if changed {
		title = fmt.Sprintf("代理承認の内容が変わりました（%sさんの代理・%s）", d.FromName, d.PeriodLabel)
	}
	body := strings.TrimSpace(fmt.Sprintf("期間中は、%sさんの承認待ちの申請を、あなたが代わりに承認・差戻し・却下できます。"+
		"「申請・承認」の画面の「自分の承認待ち」に出ます。%s", d.FromName, reasonText(d.Reason)))
	if err := delegationNotice(ctx, tx, d, actor, d.ToUserID, title, body, "/approvals?view=pending"); err != nil {
		return err
	}
	if actor.UserID == d.FromUserID {
		return nil
	}
	title = fmt.Sprintf("代理承認が設定されました（代理: %sさん・%s）", d.ToName, d.PeriodLabel)
	if changed {
		title = fmt.Sprintf("代理承認の内容が変わりました（代理: %sさん・%s）", d.ToName, d.PeriodLabel)
	}
	return delegationNotice(ctx, tx, d, actor, d.FromUserID, title,
		fmt.Sprintf("期間中は、%sさんがあなたの代わりに承認・差戻し・却下できます。", d.ToName), "/approvals")
}

// noticeEnded は、代理の人（toUserID）へ「代理が終わった」ことを知らせる。
func noticeEnded(ctx context.Context, tx *sql.Tx, d *Delegation, actor biz.Actor, toUserID int64) error {
	return delegationNotice(ctx, tx, d, actor, toUserID,
		fmt.Sprintf("代理承認が終わりました（%sさんの代理）", d.FromName),
		fmt.Sprintf("これからは、%sさんの申請を代わりに承認することはできません。", d.FromName), "/approvals")
}

func delegationDetail(d *Delegation) map[string]any {
	return map[string]any{"from_user_id": d.FromUserID, "to_user_id": d.ToUserID, "starts_on": d.StartsOn, "ends_on": d.EndsOn, "reason": d.Reason}
}

// CreateDelegation は代理承認を設定する。
func (e *Engine) CreateDelegation(ctx context.Context, in DelegationInput, actor biz.Actor) (*Delegation, error) {
	today := e.today()
	var id int64
	err := e.db.Tx(ctx, func(tx *sql.Tx) error {
		// 同じ送信の識別子で設定済みなら、前の設定を返す（「期間が重なる」と断らない。二重にも作らない）
		if rid, found, err := biz.LookupRequestKey(ctx, tx, in.RequestKey, "approval_delegation", actor.UserID); err != nil || found {
			id = rid
			return err
		}
		if err := checkDelegation(ctx, tx, &in, nil, today, actor); err != nil {
			return err
		}
		now := timeutil.NowString()
		res, err := tx.ExecContext(ctx, `
            INSERT INTO approval_delegation (from_user_id, to_user_id, starts_on, ends_on, reason, is_active, created_at, created_by, updated_at, updated_by)
            VALUES (?, ?, ?, ?, ?, 1, ?, ?, ?, ?)`,
			in.FromUserID, in.ToUserID, in.StartsOn, in.EndsOn, in.Reason, now, actor.UserID, now, actor.UserID)
		if err != nil {
			return fmt.Errorf("代理承認を設定できません: %w", err)
		}
		if id, err = res.LastInsertId(); err != nil {
			return err
		}
		if err := biz.SaveRequestKey(ctx, tx, in.RequestKey, "approval_delegation", id, actor.UserID); err != nil {
			return err
		}
		d, err := loadDelegation(ctx, tx, id, today)
		if err != nil {
			return err
		}
		if err := audit.Write(ctx, tx, actor.Entry(audit.ActionCreate, "approval_delegation", id,
			fmt.Sprintf("%sさんの代理承認を設定しました（代理: %sさん・%s）", d.FromName, d.ToName, d.PeriodLabel), delegationDetail(d))); err != nil {
			return err
		}
		return noticeStarted(ctx, tx, d, actor, false)
	})
	if err != nil {
		return nil, err
	}
	return e.Delegation(ctx, id)
}

// UpdateDelegation は代理承認の設定（代理の人・期間・理由）を変える。本来の承認者は変えられない。
// 終了した・期間が終わった代理は変えられない。版が合わなければ store.ErrConflict。
func (e *Engine) UpdateDelegation(ctx context.Context, id int64, in DelegationInput, actor biz.Actor) (*Delegation, error) {
	today := e.today()
	err := e.db.Tx(ctx, func(tx *sql.Tx) error {
		cur, err := loadDelegation(ctx, tx, id, today)
		if err != nil {
			return err
		}
		if cur.Version != in.Version {
			return store.ErrConflict
		}
		if cur.Closed() {
			return biz.State(CodeDelegationClosed, "終わった代理は変更できません。", "新しく代理を頼んでください。")
		}
		in.FromUserID = cur.FromUserID
		if err := checkDelegation(ctx, tx, &in, cur, today, actor); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `
            UPDATE approval_delegation SET to_user_id = ?, starts_on = ?, ends_on = ?, reason = ?,
                updated_at = ?, updated_by = ?, version = version + 1
            WHERE id = ? AND version = ? AND is_active = 1`,
			in.ToUserID, in.StartsOn, in.EndsOn, in.Reason, timeutil.NowString(), actor.UserID, id, in.Version)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return store.ErrConflict
		}
		after, err := loadDelegation(ctx, tx, id, today)
		if err != nil {
			return err
		}
		if err := audit.Write(ctx, tx, actor.Entry(audit.ActionUpdate, "approval_delegation", id,
			fmt.Sprintf("%sさんの代理承認を変更しました（代理: %sさん・%s）", after.FromName, after.ToName, after.PeriodLabel),
			map[string]any{"before": delegationDetail(cur), "after": delegationDetail(after)})); err != nil {
			return err
		}
		if cur.ToUserID != after.ToUserID {
			// 代理の人が変わった: 前の代理の人へ「終わった」、新しい代理の人へ「頼まれた」
			if err := noticeEnded(ctx, tx, cur, actor, cur.ToUserID); err != nil {
				return err
			}
			return noticeStarted(ctx, tx, after, actor, false)
		}
		return noticeStarted(ctx, tx, after, actor, true)
	})
	if err != nil {
		return nil, err
	}
	return e.Delegation(ctx, id)
}

// EndDelegation は代理承認を終了する（これからの代理は取り消す）。行は消さずに is_active = 0 にする。
func (e *Engine) EndDelegation(ctx context.Context, id int64, version int, actor biz.Actor) (*Delegation, error) {
	today := e.today()
	err := e.db.Tx(ctx, func(tx *sql.Tx) error {
		cur, err := loadDelegation(ctx, tx, id, today)
		if err != nil {
			return err
		}
		if cur.Version != version {
			return store.ErrConflict
		}
		switch cur.Status {
		case DelegationEnded:
			return biz.State(CodeDelegationClosed, "この代理は、すでに終了しています。", "画面を再読み込みしてください。")
		case DelegationExpired:
			return biz.State(CodeDelegationClosed, "この代理は、期間が終わっています。", "画面を再読み込みしてください。")
		}
		res, err := tx.ExecContext(ctx, `
            UPDATE approval_delegation SET is_active = 0, updated_at = ?, updated_by = ?, version = version + 1
            WHERE id = ? AND version = ? AND is_active = 1`, timeutil.NowString(), actor.UserID, id, version)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return store.ErrConflict
		}
		verb := "終了しました"
		if cur.Status == DelegationScheduled {
			verb = "取り消しました（始まる前）"
		}
		if err := audit.Write(ctx, tx, actor.Entry(audit.ActionUpdate, "approval_delegation", id,
			fmt.Sprintf("%sさんの代理承認を%s（代理: %sさん・%s）", cur.FromName, verb, cur.ToName, cur.PeriodLabel), delegationDetail(cur))); err != nil {
			return err
		}
		if err := noticeEnded(ctx, tx, cur, actor, cur.ToUserID); err != nil {
			return err
		}
		if actor.UserID != cur.FromUserID {
			return delegationNotice(ctx, tx, cur, actor, cur.FromUserID,
				fmt.Sprintf("代理承認が終了されました（代理: %sさん）", cur.ToName),
				"これからは、ご自身の承認待ちをご自身で操作してください。", "/approvals")
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return e.Delegation(ctx, id)
}
