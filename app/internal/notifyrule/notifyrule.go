// Package notifyrule は「お知らせの宛先」の設定を受け持つ。
//
// お知らせの種類（期限の通知の連携元ごと・バックアップの失敗など）ごとに、「いつも届く人」（担当の人・管理者。
// 呼び出し側が決める）に加えて届ける宛先を、役割・部署（配下の部署を含めることもできる）・特定の人で指定できる。
//
// 決まりごと（open-issues P1-6 / P4-3 / P5-10）
//   - 宛先は送るときに実際の人へ広げる（役割・部署の顔ぶれが変わっても設定を直さずに済む）
//   - 同じ人に二度は届けない。無効なユーザー・削除したユーザー・退職した社員には届けない
//   - 使っていない機能のお知らせは届けない
//   - 見る権限の無い人には届けない。種類ごとに受け取るのに必要な権限があり、期限の通知は 1 件ごとに
//     元の記録を見られるか（販売の伝票の担当部署など）も確かめる
//   - この設定で「いつも届く人」を減らすことはできない
//
// 送るときの組み込みは notify.SetExtraRecipients で行う（notify.Create が宛先を広げるときに呼ばれる）。
// 新しい種類は、お知らせを送る側のパッケージが Register で登録する（期限の通知は deadline.Register が登録する）。
package notifyrule

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"

	"gyomu/app/internal/modules"
	"gyomu/app/internal/notify"
	"gyomu/app/internal/rbac"
	"gyomu/app/internal/store"
)

// 種類のまとまり（画面の見出し）。
const (
	GroupDeadline = "期限の通知"
	GroupSystem   = "バックアップ・システムのお知らせ"
)

var groupOrder = map[string]int{GroupDeadline: 1, GroupSystem: 2}

// システムのお知らせの種類のコード。
const (
	BackupFailed     = "backup_failed"
	BackupDirProblem = "backup_dir_problem"
	BackupSucceeded  = "backup_succeeded"
)

// 宛先の指定方法。
const (
	KindRole       = "role"
	KindDepartment = "department"
	KindUser       = "user"
)

// MaxTargets は 1 つの種類に追加できる宛先の数の上限。
const MaxTargets = 30

// Defaults は「いつも届く人」の、いまの設定（画面の表示用）。
type Defaults struct {
	// Labels はいつも届く人（例: 担当の人・管理者）。
	Labels []string `json:"labels"`
	// Note は補足（止められるか・どこで変えるか）。
	Note string `json:"note"`
	// Link は、いつも届く人を変える画面（無ければ空）。
	Link string `json:"link"`
	// Paused は、この種類のお知らせそのものを止めている（だれにも届かない）こと。
	Paused bool `json:"paused"`
}

// Category は宛先を追加できるお知らせの種類。
type Category struct {
	Code  string
	Label string
	Group string
	// Description は、いつ届くか。
	Description string
	// Always / AlwaysNote は「いつも届く人」の表示（DefaultsFn が無いとき）。
	Always     []string
	AlwaysNote string
	// DefaultsFn は「いつも届く人」のいまの設定を返す（設定で変わる種類。nil なら Always を使う）。
	DefaultsFn func(ctx context.Context, q store.Queryer) (Defaults, error)
	// Modules は、すべて有効なときだけ届ける機能（使っていない機能のお知らせは届けない）。
	Modules []string
	// ReadPermission は、受け取るのに必要な権限（元の記録・画面を見る権限）。
	ReadPermission string
	// Match は、Category を指定しない送り方でこの種類に当たるもの（notify.New の Kind、または "Kind/SourceType"）。
	Match []string
	// CanSee は、1 件ごとに元の記録を見られるかを確かめる（nil なら権限だけで決める）。
	CanSee func(ctx context.Context, q store.Queryer, p *rbac.Principal, n notify.New) (bool, error)
	// ItemNote は、1 件ごとに確かめる内容の説明（画面に出す）。
	ItemNote  string
	SortOrder int
}

var (
	mu       sync.RWMutex
	registry = map[string]Category{}
	matchers = map[string]string{}
)

// Register は種類を登録する（同じコードは置き換える）。お知らせを送る側のパッケージの init から呼ぶ。
func Register(c Category) {
	mu.Lock()
	defer mu.Unlock()
	registry[c.Code] = c
	for _, m := range c.Match {
		matchers[m] = c.Code
	}
}

// Lookup は種類を返す。
func Lookup(code string) (Category, bool) {
	mu.RLock()
	defer mu.RUnlock()
	c, ok := registry[code]
	return c, ok
}

// Categories は登録されている種類を、まとまり・並び順に返す。
func Categories() []Category {
	mu.RLock()
	out := make([]Category, 0, len(registry))
	for _, c := range registry {
		out = append(out, c)
	}
	mu.RUnlock()
	sort.Slice(out, func(i, j int) bool {
		gi, gj := groupOrder[out[i].Group], groupOrder[out[j].Group]
		if gi != gj {
			return gi < gj
		}
		if out[i].SortOrder != out[j].SortOrder {
			return out[i].SortOrder < out[j].SortOrder
		}
		return out[i].Code < out[j].Code
	})
	return out
}

// For は、お知らせがどの種類に当たるかを返す（Category の指定 → "Kind/SourceType" → Kind の順に探す）。
func For(n notify.New) (Category, bool) {
	mu.RLock()
	defer mu.RUnlock()
	if n.Category != "" {
		c, ok := registry[n.Category]
		return c, ok
	}
	if n.SourceType != "" {
		if code, ok := matchers[n.Kind+"/"+n.SourceType]; ok {
			return registry[code], true
		}
	}
	if code, ok := matchers[n.Kind]; ok {
		return registry[code], true
	}
	return Category{}, false
}

func init() {
	always := []string{"管理者"}
	note := "管理者にはいつも届きます（直せるのは管理者のため、止められません）。"
	Register(Category{
		Code: BackupFailed, Label: "バックアップの失敗", Group: GroupSystem,
		Description: "自動・手動のバックアップを作れなかったとき",
		Always:      always, AlwaysNote: note,
		Modules: []string{modules.Backup}, ReadPermission: rbac.PermBackupRead,
		Match: []string{notify.KindBackupFailed}, SortOrder: 10,
	})
	Register(Category{
		Code: BackupDirProblem, Label: "バックアップの保存先の問題", Group: GroupSystem,
		Description: "バックアップの保存先に書き込めないとき（起動のときと毎日確かめます）",
		Always:      always, AlwaysNote: note,
		Modules: []string{modules.Backup}, ReadPermission: rbac.PermBackupRead,
		Match: []string{notify.KindBackupDirProblem}, SortOrder: 20,
	})
	Register(Category{
		Code: BackupSucceeded, Label: "自動バックアップの完了", Group: GroupSystem,
		Description: "毎日の自動バックアップが終わったとき",
		Always:      always, AlwaysNote: note,
		Modules: []string{modules.Backup}, ReadPermission: rbac.PermBackupRead,
		Match: []string{notify.KindBackupSucceeded}, SortOrder: 30,
	})
	notify.SetExtraRecipients(Recipients)
}

// ---------------------------------------------------------------------------
// 宛先
// ---------------------------------------------------------------------------

// Target は追加の宛先 1 つ。
type Target struct {
	Kind            string `json:"kind"`
	RoleID          *int64 `json:"role_id"`
	DepartmentID    *int64 `json:"department_id"`
	IncludeChildren bool   `json:"include_children"`
	UserID          *int64 `json:"user_id"`
	// Label は画面に出す名前（保存するときは使わない）。
	Label string `json:"label"`
	// Missing は、指定した役割・部署・人が削除された（または人が無効になった）もの。だれにも届かない。
	Missing bool `json:"missing"`
}

func (t Target) key() string {
	switch t.Kind {
	case KindRole:
		return fmt.Sprintf("r:%d", deref(t.RoleID))
	case KindDepartment:
		return fmt.Sprintf("d:%d:%t", deref(t.DepartmentID), t.IncludeChildren)
	default:
		return fmt.Sprintf("u:%d", deref(t.UserID))
	}
}

func deref(p *int64) int64 {
	if p == nil {
		return 0
	}
	return *p
}

// label は宛先の表示名と、削除・無効になっていないかを調べて埋める。
func label(ctx context.Context, q store.Queryer, t *Target) error {
	var name sql.NullString
	var err error
	switch t.Kind {
	case KindRole:
		err = q.QueryRowContext(ctx, `SELECT name FROM role WHERE id = ? AND deleted_at IS NULL`, deref(t.RoleID)).Scan(&name)
		t.Label = "役割「" + name.String + "」"
		if !name.Valid {
			t.Label = "（削除された役割）"
		}
	case KindDepartment:
		err = q.QueryRowContext(ctx, `SELECT name FROM department WHERE id = ? AND deleted_at IS NULL`, deref(t.DepartmentID)).Scan(&name)
		t.Label = "部署「" + name.String + "」"
		if t.IncludeChildren {
			t.Label += "（配下の部署も含む）"
		}
		if !name.Valid {
			t.Label = "（削除された部署）"
		}
	default:
		var active int
		err = q.QueryRowContext(ctx, `SELECT display_name, is_active FROM app_user WHERE id = ? AND deleted_at IS NULL`, deref(t.UserID)).Scan(&name, &active)
		t.Label = name.String + " さん"
		switch {
		case !name.Valid:
			t.Label = "（削除されたユーザー）"
		case active != 1:
			t.Label += "（ログインできないユーザー）"
			t.Missing = true
		}
	}
	if errors.Is(err, sql.ErrNoRows) {
		t.Missing = true
		return nil
	}
	return err
}

// loadTargets は、種類に設定されている追加の宛先を返す（外したものは含めない）。
func loadTargets(ctx context.Context, q store.Queryer, code string) ([]Target, error) {
	rows, err := q.QueryContext(ctx, `
        SELECT target_kind, role_id, department_id, include_children, user_id
        FROM notification_rule_target
        WHERE category = ? AND deleted_at IS NULL
        ORDER BY id`, code)
	if err != nil {
		return nil, err
	}
	var out []Target
	for rows.Next() {
		var t Target
		var children int
		if err := rows.Scan(&t.Kind, &t.RoleID, &t.DepartmentID, &children, &t.UserID); err != nil {
			_ = rows.Close()
			return nil, err
		}
		t.IncludeChildren = children == 1
		out = append(out, t)
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// 名前は行を閉じてから調べる（書き込み用の接続が 1 本のため、開いたまま次の問い合わせをしない）
	for i := range out {
		if err := label(ctx, q, &out[i]); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// member は宛先から広げた 1 人。
type member struct {
	active bool
	via    []string
}

// expand は宛先を実際の人（ユーザー ID）へ広げる。削除したユーザー・退職した社員は含めない。
// 無効なユーザーは active=false で返す（届けないが、画面で「届かない人」として示す）。
func expand(ctx context.Context, q store.Queryer, targets []Target) (map[int64]*member, error) {
	out := map[int64]*member{}
	for _, t := range targets {
		var query string
		var args []any
		switch t.Kind {
		case KindRole:
			if t.RoleID == nil {
				continue
			}
			query = `
                SELECT u.id, u.is_active FROM app_user u
                JOIN user_role ur ON ur.user_id = u.id
                JOIN role r ON r.id = ur.role_id AND r.deleted_at IS NULL
                WHERE ur.role_id = ? AND u.deleted_at IS NULL`
			args = []any{*t.RoleID}
		case KindDepartment:
			if t.DepartmentID == nil {
				continue
			}
			depts, err := departments(ctx, q, *t.DepartmentID, t.IncludeChildren)
			if err != nil {
				return nil, err
			}
			if len(depts) == 0 {
				continue
			}
			query = `
                SELECT u.id, u.is_active FROM app_user u
                JOIN employee e ON e.id = u.employee_id AND e.deleted_at IS NULL AND e.status <> 'retired'
                WHERE u.deleted_at IS NULL AND e.department_id IN (` + placeholders(len(depts)) + `)`
			for _, d := range depts {
				args = append(args, d)
			}
		case KindUser:
			if t.UserID == nil {
				continue
			}
			query = `SELECT id, is_active FROM app_user WHERE id = ? AND deleted_at IS NULL`
			args = []any{*t.UserID}
		default:
			continue
		}
		found, err := queryUsers(ctx, q, query, args...)
		if err != nil {
			return nil, err
		}
		for id, active := range found {
			m := out[id]
			if m == nil {
				m = &member{active: active}
				out[id] = m
			}
			m.via = append(m.via, t.Label)
		}
	}
	return out, nil
}

// departments は部署（と、指定があれば配下の部署）のうち、削除していないものを返す。
func departments(ctx context.Context, q store.Queryer, id int64, children bool) ([]int64, error) {
	if children {
		return rbac.DescendantDepartmentIDs(ctx, q, id)
	}
	var n int
	if err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM department WHERE id = ? AND deleted_at IS NULL`, id).Scan(&n); err != nil {
		return nil, err
	}
	if n == 0 {
		return nil, nil
	}
	return []int64{id}, nil
}

func queryUsers(ctx context.Context, q store.Queryer, query string, args ...any) (map[int64]bool, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := map[int64]bool{}
	for rows.Next() {
		var id int64
		var active int
		if err := rows.Scan(&id, &active); err != nil {
			return nil, err
		}
		out[id] = active == 1
	}
	return out, rows.Err()
}

func placeholders(n int) string {
	return strings.TrimSuffix(strings.Repeat("?,", n), ",")
}

func sortedIDs(m map[int64]*member) []int64 {
	out := make([]int64, 0, len(m))
	for id := range m {
		out = append(out, id)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// modulesOn は、機能がすべて有効かを返す。
func modulesOn(ctx context.Context, q store.Queryer, list []string) (bool, error) {
	if len(list) == 0 {
		return true, nil
	}
	enabled, err := modules.EnabledSet(ctx, q)
	if err != nil {
		return false, err
	}
	for _, m := range list {
		if !enabled[m] {
			return false, nil
		}
	}
	return true, nil
}

// PermissionLabel は権限の説明（役割と権限の画面と同じ言葉）を返す。
func PermissionLabel(perm string) string {
	for _, d := range rbac.AllPermissions {
		if d.Key == perm {
			return d.Description
		}
	}
	return perm
}

// check は、ある人がこの種類のお知らせを受け取れるかと、受け取れない理由を返す。
// n が nil なら種類そのもの（権限だけ）を確かめ、n があれば 1 件ごとの確認（CanSee）もする。
func check(ctx context.Context, q store.Queryer, c Category, n *notify.New, userID int64) (bool, string, error) {
	p, err := rbac.LoadPrincipal(ctx, q, userID)
	if errors.Is(err, store.ErrNotFound) {
		return false, "ユーザーが見つかりません", nil
	}
	if err != nil {
		return false, "", err
	}
	if c.ReadPermission != "" && !p.Has(c.ReadPermission) {
		return false, fmt.Sprintf("「%s」の権限がありません", PermissionLabel(c.ReadPermission)), nil
	}
	if n != nil && c.CanSee != nil {
		ok, err := c.CanSee(ctx, q, p, *n)
		if err != nil {
			return false, "", err
		}
		if !ok {
			return false, "元の記録を見られる範囲の外です", nil
		}
	}
	return true, "", nil
}

// Recipients は、お知らせ n に宛先の設定で追加する人を、ID の順に返す（同じ人は 1 回だけ）。
//
// 使っていない機能のお知らせ・無効なユーザー・見る権限の無い人（1 件ごとの確認を含む）は含めない。
// notify.Create から呼ばれる（notify.SetExtraRecipients）。
func Recipients(ctx context.Context, q store.Queryer, n notify.New) ([]int64, error) {
	c, ok := For(n)
	if !ok {
		return nil, nil
	}
	targets, err := loadTargets(ctx, q, c.Code)
	if err != nil || len(targets) == 0 {
		return nil, err
	}
	on, err := modulesOn(ctx, q, c.Modules)
	if err != nil || !on {
		return nil, err
	}
	members, err := expand(ctx, q, targets)
	if err != nil {
		return nil, err
	}
	var out []int64
	for _, id := range sortedIDs(members) {
		if !members[id].active {
			continue
		}
		ok, _, err := check(ctx, q, c, &n, id)
		if err != nil {
			return nil, err
		}
		if ok {
			out = append(out, id)
		}
	}
	return out, nil
}
