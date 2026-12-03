package schedule

// 予定の代理（自分の予定をほかの人に任せる）
//
// 決まりごと
//   - 持ち主（利用者）が、代理の人（利用者）に付ける。段階は 閲覧のみ（view）・作成と変更（edit）・作成と変更と削除（edit_delete）。
//     非公開の予定の中身も見せるか（include_private。既定は見せない）と、期限（任意。日本時間の日付・その日まで）
//   - 「A の予定」は、持ち主が A の社員で、区分が個人の予定。A が社員名簿とひも付いていなければ付けられない
//   - 付ける・変える・取り消すのは持ち主だけ（持ち主はいつもログイン中の人。ほかの人の行は作れない）。代理の人は別の人に付け直せない
//   - 効き目は毎回の要求で DB から確かめる（Grants）。期限切れ・持ち主か代理の人が無効か削除・持ち主の社員の記録が無い・
//     代理の人が予定を使えない（会社で予定の機能を使っていない・予定を見る権限が無い）ときは効かない
//   - 代理の人ができることは、代理の段階と、代理の人自身の予定の権限の小さい方（予定を登録する権限が無ければ、見るだけ）
//   - 利用者を削除したときは、その人の代理の行を消す（DeleteDelegationsOfUser。同じ取引・操作履歴）。無効にしたときは消さずに止める
//   - 管理者（schedule.delegation:manage）は全員の代理を見て取り消せる。付けることはできない
//   - 付けた・変えた・取り消したは操作履歴に残し、代理の人へお知らせを送る（管理者が取り消したときは持ち主へも）

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"gyomu/app/internal/audit"
	"gyomu/app/internal/biz"
	"gyomu/app/internal/modules"
	"gyomu/app/internal/notify"
	"gyomu/app/internal/rbac"
	"gyomu/app/internal/store"
	"gyomu/app/internal/timeutil"
)

// 代理の段階。
const (
	LevelView       = "view"        // 見るだけ
	LevelEdit       = "edit"        // 作る・変える
	LevelEditDelete = "edit_delete" // 作る・変える・消す
)

// 代理の状態（一覧に出す）。
const (
	DelegationActive  = "active"  // 効いている
	DelegationStopped = "stopped" // 止まっている（無効のユーザー・権限が無いなど。条件が戻れば、また効く）
	DelegationExpired = "expired" // 期限が過ぎた
)

// KindDelegation は予定の代理のお知らせの種類（notification.kind）。
const KindDelegation = "schedule_delegation"

// CodeNoEmployee は、社員名簿とひも付いていない人が予定を任せようとしたときの種類。
const CodeNoEmployee = "no_employee"

var levelLabels = map[string]string{LevelView: "見るだけ", LevelEdit: "作る・変える", LevelEditDelete: "作る・変える・消す"}

// LevelLabel は段階の表示名。
func LevelLabel(level string) string { return levelLabels[level] }

func levelRank(level string) int {
	switch level {
	case LevelView:
		return 1
	case LevelEdit:
		return 2
	case LevelEditDelete:
		return 3
	}
	return 0
}

// Ability は、代理の人自身の予定の権限（ログイン中の人の権限から作る）。
type Ability struct {
	Read   bool // 予定を見る（schedule.event:read）
	Create bool // 予定を登録する（schedule.event:create）
}

// Grant は、ある持ち主から任されていて、いま効いている代理（見る人ごと。毎回の要求で DB から作る）。
type Grant struct {
	DelegationID    int64  `json:"delegation_id"`
	OwnerUserID     int64  `json:"owner_user_id"`
	OwnerEmployeeID int64  `json:"owner_employee_id"`
	OwnerName       string `json:"owner_name"`
	// Level は実際にできる段階（代理の段階と、代理の人自身の予定の権限の小さい方）
	Level          string `json:"level"`
	LevelLabel     string `json:"level_label"`
	IncludePrivate bool   `json:"include_private"`
	// Create は持ち主の予定を作る・変えられるか、Delete は消せるか
	Create bool `json:"can_create"`
	Delete bool `json:"can_delete"`

	seq int // 並び順（社員番号の順）
}

// Grants は、userID の人が任されていて、いま効いている代理を、持ち主の社員 ID ごとに返す（毎回の要求で呼ぶ）。
// ab は、その人自身の予定の権限。予定を見られなければ、代理は 1 つも効かない。
func (s *Service) Grants(ctx context.Context, userID int64, ab Ability) (map[int64]Grant, error) {
	out := map[int64]Grant{}
	if userID == 0 || !ab.Read {
		return out, nil
	}
	q := s.db.Read()
	on, err := modules.IsEnabled(ctx, q, modules.Schedule)
	if err != nil || !on {
		return out, err
	}
	rows, err := q.QueryContext(ctx, `
        SELECT d.id, d.owner_user_id, oe.id, oe.last_name || ' ' || oe.first_name, d.level, d.include_private
        FROM schedule_delegation d
        JOIN app_user ou ON ou.id = d.owner_user_id AND ou.is_active = 1 AND ou.deleted_at IS NULL
        JOIN employee oe ON oe.id = ou.employee_id AND oe.deleted_at IS NULL
        JOIN app_user du ON du.id = d.delegate_user_id AND du.is_active = 1 AND du.deleted_at IS NULL
        WHERE d.delegate_user_id = ? AND (d.expires_at IS NULL OR d.expires_at > ?)
        ORDER BY oe.employee_no, oe.id`, userID, timeutil.NowString())
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	for i := 0; rows.Next(); i++ {
		g := Grant{seq: i}
		var private int
		if err := rows.Scan(&g.DelegationID, &g.OwnerUserID, &g.OwnerEmployeeID, &g.OwnerName, &g.Level, &private); err != nil {
			return nil, err
		}
		g.IncludePrivate = private == 1
		if !ab.Create {
			g.Level = LevelView // 予定を登録する権限が無ければ、代理でも見るだけ
		}
		g.LevelLabel = LevelLabel(g.Level)
		g.Create, g.Delete = levelRank(g.Level) >= levelRank(LevelEdit), g.Level == LevelEditDelete
		out[g.OwnerEmployeeID] = g
	}
	return out, rows.Err()
}

// GrantList は、任されている代理を持ち主の社員番号の順に並べる（画面用）。
func GrantList(m map[int64]Grant) []Grant {
	out := make([]Grant, 0, len(m))
	for _, g := range m {
		out = append(out, g)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].seq < out[j].seq })
	return out
}

// ---------------------------------------------------------------------------
// 一覧
// ---------------------------------------------------------------------------

// Delegation は代理の 1 行（一覧・画面用）。
type Delegation struct {
	ID                 int64  `json:"id"`
	OwnerUserID        int64  `json:"owner_user_id"`
	OwnerName          string `json:"owner_name"`
	OwnerDepartment    string `json:"owner_department"`
	DelegateUserID     int64  `json:"delegate_user_id"`
	DelegateName       string `json:"delegate_name"`
	DelegateLoginID    string `json:"delegate_login_id"`
	DelegateDepartment string `json:"delegate_department"`
	Level              string `json:"level"`
	LevelLabel         string `json:"level_label"`
	IncludePrivate     bool   `json:"include_private"`
	// ExpiresOn は期限（日本時間の日付。その日まで効く。無ければ空）、ExpiresAt はその時刻から効かなくなる時刻（UTC）
	ExpiresOn string `json:"expires_on"`
	ExpiresAt string `json:"expires_at"`
	// Status は active（効いている）/ stopped（止まっている）/ expired（期限切れ）
	Status      string   `json:"status"`
	StatusLabel string   `json:"status_label"`
	StopReasons []string `json:"stop_reasons"`
	// EffectiveLevel は、いま実際にできる段階（止まっている・期限切れのときは空）
	EffectiveLevel string `json:"effective_level"`
	EffectiveLabel string `json:"effective_label"`
	CreatedAt      string `json:"created_at"`
	CreatedByName  string `json:"created_by_name"`
	UpdatedAt      string `json:"updated_at"`
	UpdatedByName  string `json:"updated_by_name"`
	Version        int    `json:"version"`
}

const delegationSelect = `SELECT d.id, d.owner_user_id, ou.display_name, COALESCE(od.name, ''),
        d.delegate_user_id, du.display_name, du.login_id, COALESCE(dd.name, ''),
        d.level, d.include_private, COALESCE(d.expires_at, ''), d.created_at, COALESCE(cu.display_name, ''),
        d.updated_at, COALESCE(uu.display_name, ''), d.version,
        ou.is_active, CASE WHEN ou.deleted_at IS NULL THEN 0 ELSE 1 END, CASE WHEN oe.id IS NULL THEN 0 ELSE 1 END,
        du.is_active, CASE WHEN du.deleted_at IS NULL THEN 0 ELSE 1 END,
        EXISTS (SELECT 1 FROM v_user_permission vp WHERE vp.user_id = d.delegate_user_id AND vp.permission = '` + rbac.PermScheduleRead + `'),
        EXISTS (SELECT 1 FROM v_user_permission vp WHERE vp.user_id = d.delegate_user_id AND vp.permission = '` + rbac.PermScheduleCreate + `')
    FROM schedule_delegation d
    JOIN app_user ou ON ou.id = d.owner_user_id
    LEFT JOIN employee oe ON oe.id = ou.employee_id AND oe.deleted_at IS NULL
    LEFT JOIN department od ON od.id = oe.department_id
    JOIN app_user du ON du.id = d.delegate_user_id
    LEFT JOIN employee de ON de.id = du.employee_id AND de.deleted_at IS NULL
    LEFT JOIN department dd ON dd.id = de.department_id
    LEFT JOIN app_user cu ON cu.id = d.created_by
    LEFT JOIN app_user uu ON uu.id = d.updated_by `

// delegationEnv は、代理の状態を決めるのに要る、会社の設定といまの時刻。
type delegationEnv struct {
	moduleOn bool
	now      string
}

func loadDelegationEnv(ctx context.Context, q store.Queryer) (delegationEnv, error) {
	on, err := modules.IsEnabled(ctx, q, modules.Schedule)
	return delegationEnv{moduleOn: on, now: timeutil.NowString()}, err
}

func scanDelegation(sc interface{ Scan(...any) error }, env delegationEnv) (Delegation, error) {
	var d Delegation
	var private, ownerActive, ownerDeleted, ownerEmp, delActive, delDeleted, canRead, canCreate int
	if err := sc.Scan(&d.ID, &d.OwnerUserID, &d.OwnerName, &d.OwnerDepartment, &d.DelegateUserID, &d.DelegateName, &d.DelegateLoginID,
		&d.DelegateDepartment, &d.Level, &private, &d.ExpiresAt, &d.CreatedAt, &d.CreatedByName, &d.UpdatedAt, &d.UpdatedByName, &d.Version,
		&ownerActive, &ownerDeleted, &ownerEmp, &delActive, &delDeleted, &canRead, &canCreate); err != nil {
		return d, err
	}
	d.IncludePrivate = private == 1
	d.LevelLabel = LevelLabel(d.Level)
	d.ExpiresOn = expiresOn(d.ExpiresAt)
	reasons := []string{}
	switch {
	case ownerDeleted == 1:
		reasons = append(reasons, "任せた人のユーザーが削除されています")
	case ownerActive != 1:
		reasons = append(reasons, "任せた人のユーザーが無効になっています")
	case ownerEmp != 1:
		reasons = append(reasons, "任せた人が社員名簿とひも付いていません")
	}
	switch {
	case delDeleted == 1:
		reasons = append(reasons, "代理の人のユーザーが削除されています")
	case delActive != 1:
		reasons = append(reasons, "代理の人のユーザーが無効になっています")
	case canRead != 1:
		reasons = append(reasons, "代理の人に予定を見る権限がありません")
	}
	if !env.moduleOn {
		reasons = append(reasons, "会社で予定の機能を使っていません")
	}
	d.StopReasons = reasons
	switch {
	case d.ExpiresAt != "" && d.ExpiresAt <= env.now:
		d.Status, d.StatusLabel = DelegationExpired, "期限切れ"
	case len(reasons) > 0:
		d.Status, d.StatusLabel = DelegationStopped, "止まっている"
	default:
		d.Status, d.StatusLabel = DelegationActive, "効いている"
		d.EffectiveLevel = d.Level
		if canCreate != 1 {
			d.EffectiveLevel = LevelView // 代理の人に予定を登録する権限が無ければ、見るだけ
		}
		d.EffectiveLabel = LevelLabel(d.EffectiveLevel)
	}
	return d, nil
}

// expiresOn は期限の時刻（その時刻から効かない）を、画面の「この日まで」（日本時間の日付）に直す。
func expiresOn(at string) string {
	if at == "" {
		return ""
	}
	t, err := timeutil.Parse(at)
	if err != nil {
		return ""
	}
	return t.In(loc).Add(-time.Second).Format(timeutil.DateLayout)
}

func (s *Service) listDelegations(ctx context.Context, where, order string, args ...any) ([]Delegation, error) {
	q := s.db.Read()
	env, err := loadDelegationEnv(ctx, q)
	if err != nil {
		return nil, err
	}
	rows, err := q.QueryContext(ctx, delegationSelect+` WHERE `+where+` ORDER BY `+order, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []Delegation{}
	for rows.Next() {
		d, err := scanDelegation(rows, env)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// DelegationsFor は、userID の人が任せている代理（granted）と、任されている代理（received）を返す。
func (s *Service) DelegationsFor(ctx context.Context, userID int64) (granted, received []Delegation, err error) {
	if granted, err = s.listDelegations(ctx, "d.owner_user_id = ?", "du.display_name, d.id", userID); err != nil {
		return nil, nil, err
	}
	if received, err = s.listDelegations(ctx, "d.delegate_user_id = ?", "ou.display_name, d.id", userID); err != nil {
		return nil, nil, err
	}
	return granted, received, nil
}

// AllDelegations は全員の代理を返す（管理者の一覧。schedule.delegation:manage）。
func (s *Service) AllDelegations(ctx context.Context) ([]Delegation, error) {
	return s.listDelegations(ctx, "1 = 1", "ou.display_name, du.display_name, d.id")
}

// DelegationByID は代理 1 行を返す。
func (s *Service) DelegationByID(ctx context.Context, id int64) (*Delegation, error) {
	list, err := s.listDelegations(ctx, "d.id = ?", "d.id", id)
	if err != nil {
		return nil, err
	}
	if len(list) == 0 {
		return nil, store.ErrNotFound
	}
	return &list[0], nil
}

// DelegateCandidate は代理の人に選べる人。
type DelegateCandidate struct {
	ID         int64  `json:"id"`
	Name       string `json:"name"`
	LoginID    string `json:"login_id"`
	Department string `json:"department"`
}

// DelegateCandidates は、代理の人に選べる人（有効で、予定を見る権限がある人。exceptUserID の人を除く）を部署の並び順に返す。
func (s *Service) DelegateCandidates(ctx context.Context, exceptUserID int64) ([]DelegateCandidate, error) {
	rows, err := s.db.Read().QueryContext(ctx, `
        SELECT u.id, u.display_name, u.login_id, COALESCE(dp.name, '')
        FROM app_user u
        LEFT JOIN employee em ON em.id = u.employee_id AND em.deleted_at IS NULL
        LEFT JOIN department dp ON dp.id = em.department_id AND dp.deleted_at IS NULL
        WHERE u.deleted_at IS NULL AND u.is_active = 1 AND u.id <> ?
          AND EXISTS (SELECT 1 FROM v_user_permission vp WHERE vp.user_id = u.id AND vp.permission = ?)
        ORDER BY COALESCE(dp.sort_order, 999999), em.employee_no, u.display_name, u.id`, exceptUserID, rbac.PermScheduleRead)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []DelegateCandidate{}
	for rows.Next() {
		var c DelegateCandidate
		if err := rows.Scan(&c.ID, &c.Name, &c.LoginID, &c.Department); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// ---------------------------------------------------------------------------
// 付ける・変える・取り消す（持ち主はいつもログイン中の人）
// ---------------------------------------------------------------------------

// DelegationInput は、代理を付ける・変えるときの入力。
type DelegationInput struct {
	DelegateUserID int64
	Level          string
	IncludePrivate bool
	// ExpiresOn は期限（日本時間の日付。その日まで効く）。空なら期限なし
	ExpiresOn string
	// Version は変えるときの版（画面が読み込んだときの版）
	Version int
}

// checkedDelegation は、確かめ終えた代理の入力。
type checkedDelegation struct {
	ownerName, delegateName string
	expiresAt               string // 空なら期限なし
	expiresOn               string
}

func (c checkedDelegation) expiresAtValue() any {
	if c.expiresAt == "" {
		return nil
	}
	return c.expiresAt
}

// checkDelegation は、持ち主（ログイン中の人）・代理の人・段階・期限を確かめる。
// change が true（いまの代理の内容を変える）のときは、代理の人が無効・予定の権限が無くても断らない（一覧で「止まっている」と出す）。
func checkDelegation(ctx context.Context, q store.Queryer, ownerUserID int64, in DelegationInput, change bool) (checkedDelegation, error) {
	var c checkedDelegation
	var ownerEmp sql.NullInt64
	err := q.QueryRowContext(ctx, `SELECT u.display_name, e.id FROM app_user u
        LEFT JOIN employee e ON e.id = u.employee_id AND e.deleted_at IS NULL
        WHERE u.id = ? AND u.deleted_at IS NULL`, ownerUserID).Scan(&c.ownerName, &ownerEmp)
	if errors.Is(err, sql.ErrNoRows) {
		return c, store.ErrNotFound
	}
	if err != nil {
		return c, err
	}
	if !ownerEmp.Valid {
		return c, biz.State(CodeNoEmployee, "このユーザーは社員名簿とひも付いていないため、予定を任せられません（任せられるのは、社員の個人の予定です）。",
			"管理者に「ユーザー」の画面で、社員とのひも付けを依頼してください。")
	}
	errs := map[string]string{}
	if levelRank(in.Level) == 0 {
		errs["level"] = "任せる段階（見るだけ／作る・変える／作る・変える・消す）を選んでください。"
	}
	if in.ExpiresOn != "" {
		d, ok := dayStart(in.ExpiresOn)
		switch {
		case !ok:
			errs["expires_on"] = "期限の日付が正しくありません。"
		case in.ExpiresOn < timeutil.Today(loc):
			errs["expires_on"] = "期限は、きょう以降の日にしてください（期限を付けないときは空にします）。"
		default:
			c.expiresAt, c.expiresOn = timeutil.Format(d.AddDate(0, 0, 1)), in.ExpiresOn
		}
	}
	switch {
	case in.DelegateUserID == 0:
		errs["delegate_user_id"] = "代理の人を選んでください。"
	case in.DelegateUserID == ownerUserID:
		errs["delegate_user_id"] = "自分を代理の人にはできません。"
	default:
		var active, canRead int
		err := q.QueryRowContext(ctx, `SELECT u.display_name, u.is_active,
                EXISTS (SELECT 1 FROM v_user_permission vp WHERE vp.user_id = u.id AND vp.permission = ?)
            FROM app_user u WHERE u.id = ? AND u.deleted_at IS NULL`, rbac.PermScheduleRead, in.DelegateUserID).Scan(&c.delegateName, &active, &canRead)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			errs["delegate_user_id"] = "代理の人が見つかりません。選び直してください。"
		case err != nil:
			return c, err
		case change:
		case active != 1:
			errs["delegate_user_id"] = fmt.Sprintf("%sさんは無効のユーザーのため、代理の人にできません。", c.delegateName)
		case canRead != 1:
			errs["delegate_user_id"] = fmt.Sprintf("%sさんには予定を見る権限が無いため、代理の人にできません。", c.delegateName)
		}
	}
	if len(errs) > 0 {
		return c, biz.Invalid(errs)
	}
	return c, nil
}

// delegationText は、操作履歴・お知らせに書く代理の内容（段階・非公開の中身・期限）。
func delegationText(level string, private bool, expires string) string {
	parts := []string{LevelLabel(level)}
	if private {
		parts = append(parts, "非公開の予定の中身も見せる")
	} else {
		parts = append(parts, "非公開の予定の中身は見せない")
	}
	if expires != "" {
		parts = append(parts, "期限 "+ymdSlash(expires)+" まで")
	} else {
		parts = append(parts, "期限なし")
	}
	return strings.Join(parts, "・")
}

// ymdSlash は日付（YYYY-MM-DD）を「2026/9/30」の形にする。
func ymdSlash(date string) string {
	t, err := time.Parse(timeutil.DateLayout, date)
	if err != nil {
		return date
	}
	return t.Format("2006/1/2")
}

// delegationRow は、変える前の代理の行。
type delegationRow struct {
	id, owner, delegate int64
	level               string
	private             bool
	expiresAt           string
	version             int
}

func loadDelegationRow(ctx context.Context, q store.Queryer, where string, args ...any) (delegationRow, error) {
	var r delegationRow
	var private int
	var expires sql.NullString
	err := q.QueryRowContext(ctx, `SELECT id, owner_user_id, delegate_user_id, level, include_private, expires_at, version
        FROM schedule_delegation WHERE `+where, args...).Scan(&r.id, &r.owner, &r.delegate, &r.level, &private, &expires, &r.version)
	if errors.Is(err, sql.ErrNoRows) {
		return r, store.ErrNotFound
	}
	r.private, r.expiresAt = private == 1, expires.String
	return r, err
}

// GrantDelegation は、ownerUserID の人（ログイン中の人）の予定を in.DelegateUserID の人に任せる。
// 同じ人に任せていれば、内容を変える（同じ内容なら何もしない。押し直しでも記録を重ねない）。created は新しく付けたとき true。
func (s *Service) GrantDelegation(ctx context.Context, ownerUserID int64, in DelegationInput, actor biz.Actor) (*Delegation, bool, error) {
	var id int64
	created := false
	err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		c, err := checkDelegation(ctx, tx, ownerUserID, in, false)
		if err != nil {
			return err
		}
		cur, err := loadDelegationRow(ctx, tx, "owner_user_id = ? AND delegate_user_id = ?", ownerUserID, in.DelegateUserID)
		if err == nil {
			id = cur.id
			return changeDelegation(ctx, tx, cur, -1, in, c, actor)
		}
		if !errors.Is(err, store.ErrNotFound) {
			return err
		}
		now := timeutil.NowString()
		res, err := tx.ExecContext(ctx, `INSERT INTO schedule_delegation
                (owner_user_id, delegate_user_id, level, include_private, expires_at, created_at, created_by, updated_at, updated_by)
            VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			ownerUserID, in.DelegateUserID, in.Level, boolInt(in.IncludePrivate), c.expiresAtValue(), now, actor.UserID, now, actor.UserID)
		if err != nil {
			return err
		}
		if id, err = res.LastInsertId(); err != nil {
			return err
		}
		created = true
		text := delegationText(in.Level, in.IncludePrivate, c.expiresOn)
		if err := audit.Write(ctx, tx, actor.Entry(audit.ActionCreate, "schedule_delegation", id,
			fmt.Sprintf("予定の代理を付けました（%sさん → %sさん・%s）", c.ownerName, c.delegateName, text),
			map[string]any{"owner_user_id": ownerUserID, "delegate_user_id": in.DelegateUserID, "level": in.Level,
				"include_private": in.IncludePrivate, "expires_on": c.expiresOn})); err != nil {
			return err
		}
		return notifyDelegation(ctx, tx, id, []int64{in.DelegateUserID},
			fmt.Sprintf("%sさんから予定を任されました（%s）", c.ownerName, LevelLabel(in.Level)),
			"任された内容: "+text+"。予定の画面の「わたしの予定」に、"+c.ownerName+"さんの行が出ます。", actor)
	})
	if err != nil {
		return nil, false, err
	}
	d, err := s.DelegationByID(ctx, id)
	return d, created, err
}

// UpdateDelegation は、ownerUserID の人（ログイン中の人）が任せている代理 id の内容を変える（版が合わなければ競合）。
// 代理の人は変えられない（取り消してから、新しく任せる）。
func (s *Service) UpdateDelegation(ctx context.Context, ownerUserID, id int64, in DelegationInput, actor biz.Actor) (*Delegation, error) {
	err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		cur, err := loadDelegationRow(ctx, tx, "id = ? AND owner_user_id = ?", id, ownerUserID)
		if err != nil {
			return err
		}
		if in.DelegateUserID != 0 && in.DelegateUserID != cur.delegate {
			return biz.InvalidField("delegate_user_id", "代理の人は変えられません。いまの代理を取り消してから、新しく任せてください。")
		}
		in.DelegateUserID = cur.delegate
		c, err := checkDelegation(ctx, tx, ownerUserID, in, true)
		if err != nil {
			return err
		}
		return changeDelegation(ctx, tx, cur, in.Version, in, c, actor)
	})
	if err != nil {
		return nil, err
	}
	return s.DelegationByID(ctx, id)
}

// changeDelegation は代理の内容を変える（同じ内容なら何もしない）。version が 0 未満なら版を確かめない。
func changeDelegation(ctx context.Context, tx *sql.Tx, cur delegationRow, version int, in DelegationInput, c checkedDelegation, actor biz.Actor) error {
	if cur.level == in.Level && cur.private == in.IncludePrivate && cur.expiresAt == c.expiresAt {
		return nil
	}
	q := `UPDATE schedule_delegation SET level = ?, include_private = ?, expires_at = ?, updated_at = ?, updated_by = ?, version = version + 1
        WHERE id = ?`
	args := []any{in.Level, boolInt(in.IncludePrivate), c.expiresAtValue(), timeutil.NowString(), actor.UserID, cur.id}
	if version >= 0 {
		q += ` AND version = ?`
		args = append(args, version)
	}
	res, err := tx.ExecContext(ctx, q, args...)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return store.ErrConflict
	}
	before := delegationText(cur.level, cur.private, expiresOn(cur.expiresAt))
	after := delegationText(in.Level, in.IncludePrivate, c.expiresOn)
	if err := audit.Write(ctx, tx, actor.Entry(audit.ActionUpdate, "schedule_delegation", cur.id,
		fmt.Sprintf("予定の代理を変えました（%sさん → %sさん・%s。変える前は %s）", c.ownerName, c.delegateName, after, before),
		map[string]any{"owner_user_id": cur.owner, "delegate_user_id": cur.delegate,
			"level": in.Level, "include_private": in.IncludePrivate, "expires_on": c.expiresOn,
			"level_before": cur.level, "include_private_before": cur.private, "expires_on_before": expiresOn(cur.expiresAt)})); err != nil {
		return err
	}
	return notifyDelegation(ctx, tx, cur.id, []int64{cur.delegate},
		fmt.Sprintf("%sさんから任されている予定の代理の内容が変わりました（%s）", c.ownerName, LevelLabel(in.Level)),
		"いまの内容: "+after+"。", actor)
}

// RevokeDelegation は代理 id を取り消す（行を消す。記録は操作履歴に残る）。
// だれが取り消せるか（持ち主本人か、schedule.delegation:manage を持つ人）は呼び出し側が確かめる。byAdmin は持ち主以外が取り消したとき。
func (s *Service) RevokeDelegation(ctx context.Context, id int64, byAdmin bool, actor biz.Actor) (*Delegation, error) {
	d, err := s.DelegationByID(ctx, id)
	if err != nil {
		return nil, err
	}
	err = s.db.Tx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `DELETE FROM schedule_delegation WHERE id = ?`, id)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return store.ErrNotFound
		}
		who := ""
		if byAdmin {
			who = "（管理者の取り消し）"
		}
		if err := audit.Write(ctx, tx, actor.Entry(audit.ActionDelete, "schedule_delegation", id,
			fmt.Sprintf("予定の代理を取り消しました%s（%sさん → %sさん・%s）", who, d.OwnerName, d.DelegateName,
				delegationText(d.Level, d.IncludePrivate, d.ExpiresOn)),
			map[string]any{"owner_user_id": d.OwnerUserID, "delegate_user_id": d.DelegateUserID, "level": d.Level, "by_admin": byAdmin})); err != nil {
			return err
		}
		if err := notifyDelegation(ctx, tx, id, []int64{d.DelegateUserID},
			fmt.Sprintf("%sさんから任されていた予定の代理が取り消されました", d.OwnerName),
			"これからは、"+d.OwnerName+"さんの予定を代理で見る・入れることはできません。", actor); err != nil {
			return err
		}
		if !byAdmin {
			return nil
		}
		return notifyDelegation(ctx, tx, id, []int64{d.OwnerUserID},
			fmt.Sprintf("あなたが%sさんに任せていた予定の代理を、管理者が取り消しました", d.DelegateName), "", actor)
	})
	if err != nil {
		return nil, err
	}
	return d, nil
}

// DeleteDelegationsOfUser は、利用者 userID が持ち主・代理の人のどちらかになっている代理の行を消す
// （利用者の削除と同じ取引で呼ぶ。1 行ずつ操作履歴を残し、残る方の人へお知らせを送る）。消した行の数を返す。
func DeleteDelegationsOfUser(ctx context.Context, tx *sql.Tx, userID int64, actor biz.Actor) (int, error) {
	rows, err := tx.QueryContext(ctx, `
        SELECT d.id, d.owner_user_id, d.delegate_user_id, COALESCE(ou.display_name, ''), COALESCE(du.display_name, ''), d.level
        FROM schedule_delegation d
        LEFT JOIN app_user ou ON ou.id = d.owner_user_id
        LEFT JOIN app_user du ON du.id = d.delegate_user_id
        WHERE d.owner_user_id = ? OR d.delegate_user_id = ?
        ORDER BY d.id`, userID, userID)
	if err != nil {
		return 0, err
	}
	type gone struct {
		id, owner, delegate            int64
		ownerName, delegateName, level string
	}
	var list []gone
	for rows.Next() {
		var g gone
		if err := rows.Scan(&g.id, &g.owner, &g.delegate, &g.ownerName, &g.delegateName, &g.level); err != nil {
			_ = rows.Close()
			return 0, err
		}
		list = append(list, g)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return 0, err
	}
	// 書き込みの接続は 1 本のため、行を閉じてから消す
	if err := rows.Close(); err != nil {
		return 0, err
	}
	for _, g := range list {
		if _, err := tx.ExecContext(ctx, `DELETE FROM schedule_delegation WHERE id = ?`, g.id); err != nil {
			return 0, err
		}
		if err := audit.Write(ctx, tx, actor.Entry(audit.ActionDelete, "schedule_delegation", g.id,
			fmt.Sprintf("ユーザーの削除にともない、予定の代理を消しました（%sさん → %sさん・%s）", g.ownerName, g.delegateName, LevelLabel(g.level)),
			map[string]any{"owner_user_id": g.owner, "delegate_user_id": g.delegate, "level": g.level, "deleted_user_id": userID})); err != nil {
			return 0, err
		}
		other, title := g.owner, fmt.Sprintf("%sさんのユーザーが削除されたため、%sさんに任せていた予定の代理を消しました", g.delegateName, g.delegateName)
		if g.owner == userID {
			other, title = g.delegate, fmt.Sprintf("%sさんのユーザーが削除されたため、%sさんから任されていた予定の代理を消しました", g.ownerName, g.ownerName)
		}
		if err := notifyDelegation(ctx, tx, g.id, []int64{other}, title, "", actor); err != nil {
			return 0, err
		}
	}
	return len(list), nil
}

// notifyDelegation は、代理の設定のお知らせを送る（操作した本人には送らない）。
func notifyDelegation(ctx context.Context, q store.Queryer, id int64, to []int64, title, body string, actor biz.Actor) error {
	sid, by := id, actor.UserID
	_, err := notify.Create(ctx, q, notify.New{
		Kind: KindDelegation, Severity: notify.SeverityInfo, Title: title, Body: body,
		LinkPath: "/schedule/delegations", SourceModule: "schedule", SourceType: "schedule_delegation", SourceID: &sid,
		CreatedBy: &by, UserIDs: to, ExcludeUserIDs: []int64{actor.UserID},
	})
	return err
}
