package rbac

// 「ユーザーの管理」を任せるときの、はっきりした範囲。
//
// これまで、個別に任せた権限の範囲は DeriveScopes が役割から決めていた。役割に「ユーザー」の権限が無い人へ
// ユーザーの管理だけを任せると、範囲が「自分のみ」になり、任された人が自分以外を扱えなかった。
// そのため、ユーザーの変更・削除・パスワードの再設定には範囲を当てられず、権限だけで決めていた。
//
// ここでは、その範囲を役割から推し量るのをやめ、任せるときに選んで持たせる。
//
//	全社（all）             … すべての利用者
//	指定部署（departments） … 選んだ部署（と、その配下）に所属する社員の利用者
//	自部署（own_department / own_department_tree）… 任された人自身の部署（と配下）
//	指定利用者（users）     … 選んだ人だけ
//
// 決まり
//   - 自分が持っている範囲より広い範囲は任せられない（CanGrant）。
//     全社を持つ人だけが「全社」「自部署」を任せられる（自部署は、相手の部署が変わると範囲も動くため）
//   - 任された人がさらに任せるときも同じ確かめを通るので、元の範囲を越えられない
//   - 部署の決まっていない人（社員にひも付かない人・部署の無い社員）は、部署の範囲には入らない。
//     「指定利用者」で名指しするか、「全社」の人だけが扱える（社員の決まりと同じ）
//   - 自分自身はいつも範囲に入る（自分の表示名を変えるなど。強くする操作は privilege.go が別に断る）

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"

	"gyomu/app/internal/store"
	"gyomu/app/internal/timeutil"
)

// ManageKind は「ユーザーの管理」の範囲の種類。
type ManageKind string

const (
	// ManageNone は、だれも管理できない（自分だけ）。
	ManageNone ManageKind = "none"
	// ManageAll は全社。
	ManageAll ManageKind = "all"
	// ManageDepartments は、選んだ部署（と配下）。
	ManageDepartments ManageKind = "departments"
	// ManageOwnDept は、任された人自身の部署。
	ManageOwnDept ManageKind = "own_department"
	// ManageOwnDeptTree は、任された人自身の部署と配下。
	ManageOwnDeptTree ManageKind = "own_department_tree"
	// ManageUsers は、選んだ利用者だけ。
	ManageUsers ManageKind = "users"
)

// Valid は既知の種類かを返す。
func (k ManageKind) Valid() bool {
	switch k {
	case ManageNone, ManageAll, ManageDepartments, ManageOwnDept, ManageOwnDeptTree, ManageUsers:
		return true
	}
	return false
}

// Label は画面に出す日本語。
func (k ManageKind) Label() string {
	switch k {
	case ManageAll:
		return "全社"
	case ManageDepartments:
		return "指定部署"
	case ManageOwnDept:
		return "自部署"
	case ManageOwnDeptTree:
		return "自部署と配下"
	case ManageUsers:
		return "指定利用者"
	case ManageNone:
		return "自分だけ"
	}
	return string(k)
}

// ManageKinds は、画面で選べる種類（選ばせる順）。
var ManageKinds = []ManageKind{ManageAll, ManageDepartments, ManageOwnDept, ManageOwnDeptTree, ManageUsers}

// UserManagePermissions は「ユーザーの管理」の権限。ここに入る権限を個別に任せるときは、範囲を選ばせる。
var UserManagePermissions = []string{
	PermUserRead, PermUserCreate, PermUserUpdate, PermUserDelete, PermUserResetPassword,
}

// IsUserManagePermission は、その権限が「ユーザーの管理」かを返す。
func IsUserManagePermission(perm string) bool {
	for _, p := range UserManagePermissions {
		if p == perm {
			return true
		}
	}
	return false
}

// HasUserManagePermission は、権限の一覧に「ユーザーの管理」が含まれるかを返す。
func HasUserManagePermission(perms map[string]Source) bool {
	for perm := range perms {
		if IsUserManagePermission(perm) {
			return true
		}
	}
	return false
}

// 範囲の決まり方（画面と操作の記録に出す）。
const (
	ManageSourceAdmin      = "admin"      // 管理者の役割（いつも全社）
	ManageSourceRole       = "role"       // 役割の設定を引き継ぐ人（役割の範囲から決まる）
	ManageSourceIndividual = "individual" // 個別に任せた範囲（選んで持たせたもの）
	ManageSourceMissing    = "missing"    // 個別に任せたのに範囲が無い（いちばん狭く扱い、管理者の確かめを待つ）
)

// ManageScope は、その人が「ユーザーの管理」をしてよい相手の範囲。
type ManageScope struct {
	Kind          ManageKind `json:"kind"`
	DepartmentIDs []int64    `json:"department_ids"`
	UserIDs       []int64    `json:"user_ids"`
	// NeedsConfirm は、古いデータからの引き継ぎで安全に決められず、管理者の確かめを待っている状態。
	NeedsConfirm bool `json:"needs_confirm"`
	// Source は範囲の決まり方（admin / role / individual / missing）。
	Source string `json:"source"`
	// GrantedBy・GrantedAt は、だれがいつ任せたか（個別に任せた範囲だけ）。
	GrantedBy *int64 `json:"granted_by"`
	GrantedAt string `json:"granted_at"`
	// Note は引き継ぎの覚え書き（なぜこの範囲を提案したか）。
	Note string `json:"note"`
}

// Normalize は、種類に合わない指定を落として並べ替える（保存の前に必ず通す）。
func (m ManageScope) Normalize() ManageScope {
	switch m.Kind {
	case ManageDepartments:
		m.DepartmentIDs, m.UserIDs = uniqueSorted(m.DepartmentIDs), nil
	case ManageUsers:
		m.UserIDs, m.DepartmentIDs = uniqueSorted(m.UserIDs), nil
	default:
		m.DepartmentIDs, m.UserIDs = nil, nil
	}
	return m
}

func uniqueSorted(ids []int64) []int64 {
	seen := map[int64]bool{}
	out := make([]int64, 0, len(ids))
	for _, id := range ids {
		if id <= 0 || seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// Describe は、範囲を 1 行の日本語にする（操作の記録・確かめの画面）。
func (m ManageScope) Describe() string {
	switch m.Kind {
	case ManageDepartments:
		return fmt.Sprintf("指定部署（%d 部署）", len(m.DepartmentIDs))
	case ManageUsers:
		return fmt.Sprintf("指定利用者（%d 人）", len(m.UserIDs))
	default:
		return m.Kind.Label()
	}
}

// ---------------------------------------------------------------------------
// 読み書き
// ---------------------------------------------------------------------------

// StoredManageScope は、個別に任せた範囲の保存されている中身を返す（無ければ ok = false）。
func StoredManageScope(ctx context.Context, q store.Queryer, userID int64) (ManageScope, bool, error) {
	var (
		m       ManageScope
		by      sql.NullInt64
		confirm int
	)
	err := q.QueryRowContext(ctx, `
        SELECT kind, granted_by, granted_at, needs_confirm, note
        FROM user_manage_scope WHERE user_id = ?`, userID).
		Scan(&m.Kind, &by, &m.GrantedAt, &confirm, &m.Note)
	if errors.Is(err, sql.ErrNoRows) {
		return ManageScope{}, false, nil
	}
	if err != nil {
		return m, false, fmt.Errorf("ユーザーの管理の範囲を読めません: %w", err)
	}
	if by.Valid {
		v := by.Int64
		m.GrantedBy = &v
	}
	m.NeedsConfirm = confirm == 1
	m.Source = ManageSourceIndividual

	rows, err := q.QueryContext(ctx,
		`SELECT target_kind, target_id FROM user_manage_scope_target WHERE user_id = ? ORDER BY target_kind, target_id`, userID)
	if err != nil {
		return m, false, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var kind string
		var id int64
		if err := rows.Scan(&kind, &id); err != nil {
			return m, false, err
		}
		if kind == "department" {
			m.DepartmentIDs = append(m.DepartmentIDs, id)
		} else {
			m.UserIDs = append(m.UserIDs, id)
		}
	}
	return m, true, rows.Err()
}

// SaveManageScope は、個別に任せた範囲を保存する（呼ぶ側のトランザクションの中で使う）。
func SaveManageScope(ctx context.Context, q store.Queryer, userID int64, m ManageScope, grantedBy *int64) error {
	m = m.Normalize()
	if !m.Kind.Valid() {
		return fmt.Errorf("ユーザーの管理の範囲が不正です: %q", m.Kind)
	}
	confirm := 0
	if m.NeedsConfirm {
		confirm = 1
	}
	if _, err := q.ExecContext(ctx, `
        INSERT INTO user_manage_scope (user_id, kind, granted_by, granted_at, needs_confirm, note)
        VALUES (?, ?, ?, ?, ?, ?)
        ON CONFLICT(user_id) DO UPDATE SET
            kind = excluded.kind, granted_by = excluded.granted_by, granted_at = excluded.granted_at,
            needs_confirm = excluded.needs_confirm, note = excluded.note`,
		userID, string(m.Kind), grantedBy, timeutil.NowString(), confirm, m.Note); err != nil {
		return fmt.Errorf("ユーザーの管理の範囲を保存できません: %w", err)
	}
	if _, err := q.ExecContext(ctx, `DELETE FROM user_manage_scope_target WHERE user_id = ?`, userID); err != nil {
		return err
	}
	for _, id := range m.DepartmentIDs {
		if _, err := q.ExecContext(ctx,
			`INSERT OR IGNORE INTO user_manage_scope_target (user_id, target_kind, target_id) VALUES (?, 'department', ?)`,
			userID, id); err != nil {
			return err
		}
	}
	for _, id := range m.UserIDs {
		if _, err := q.ExecContext(ctx,
			`INSERT OR IGNORE INTO user_manage_scope_target (user_id, target_kind, target_id) VALUES (?, 'user', ?)`,
			userID, id); err != nil {
			return err
		}
	}
	return nil
}

// DeleteManageScope は、個別に任せた範囲を消す（役割の設定へ戻すとき・ユーザーの管理を外すとき）。
func DeleteManageScope(ctx context.Context, q store.Queryer, userID int64) error {
	if _, err := q.ExecContext(ctx, `DELETE FROM user_manage_scope_target WHERE user_id = ?`, userID); err != nil {
		return err
	}
	_, err := q.ExecContext(ctx, `DELETE FROM user_manage_scope WHERE user_id = ?`, userID)
	return err
}

// LoadManageScope は、その人が実際に持っている「ユーザーの管理」の範囲を返す。
//
//   - 管理者の役割: 全社
//   - 役割の設定を引き継ぐ人: 役割の範囲から決める（全社 → 全社、自部署（と配下）→ 自部署（と配下）、自分のみ → 自分だけ）
//   - 個別に任せた人: 保存した範囲。保存が無ければ「自分だけ」（いちばん狭い）とし、管理者の確かめを待つ
func LoadManageScope(ctx context.Context, q store.Queryer, p *Principal) (ManageScope, error) {
	if p == nil {
		return ManageScope{Kind: ManageNone, Source: ManageSourceMissing}, nil
	}
	if p.IsAdmin() {
		return ManageScope{Kind: ManageAll, Source: ManageSourceAdmin}, nil
	}
	var mode string
	err := q.QueryRowContext(ctx, `SELECT access_mode FROM app_user WHERE id = ? AND deleted_at IS NULL`, p.UserID).Scan(&mode)
	if errors.Is(err, sql.ErrNoRows) {
		return ManageScope{Kind: ManageNone, Source: ManageSourceMissing}, nil
	}
	if err != nil {
		return ManageScope{}, fmt.Errorf("使える機能の設定を読めません: %w", err)
	}
	if mode != AccessIndividual {
		return roleManageScope(p), nil
	}
	m, ok, err := StoredManageScope(ctx, q, p.UserID)
	if err != nil {
		return ManageScope{}, err
	}
	if !ok {
		// 個別に任せたのに範囲が無い（引き継ぎ前・手で入れたデータ）。いちばん狭く扱う
		return ManageScope{Kind: ManageNone, Source: ManageSourceMissing, NeedsConfirm: true}, nil
	}
	return m, nil
}

// roleManageScope は、役割の範囲から「ユーザーの管理」の範囲を決める。
func roleManageScope(p *Principal) ManageScope {
	var best Scope
	for _, perm := range UserManagePermissions {
		if s, ok := p.Can(perm); ok && s.rank() > best.rank() {
			best = s
		}
	}
	switch best {
	case ScopeAll:
		return ManageScope{Kind: ManageAll, Source: ManageSourceRole}
	case ScopeDepartmentTree:
		return ManageScope{Kind: ManageOwnDeptTree, Source: ManageSourceRole}
	case ScopeDepartment:
		return ManageScope{Kind: ManageOwnDept, Source: ManageSourceRole}
	case ScopeSelf:
		return ManageScope{Kind: ManageNone, Source: ManageSourceRole}
	}
	return ManageScope{Kind: ManageNone, Source: ManageSourceRole}
}

// ---------------------------------------------------------------------------
// 実際の絞り込み
// ---------------------------------------------------------------------------

// ManageSet は、範囲を実際の絞り込みへ落としたもの。
type ManageSet struct {
	// All が true なら全社（絞り込み不要）。
	All bool
	// DepartmentIDs は、扱ってよい部署（配下まで広げたもの）。
	DepartmentIDs []int64
	// UserIDs は、名指しで扱ってよい利用者。
	UserIDs []int64
	// SelfUserID は本人（いつも範囲に入る）。
	SelfUserID int64
}

// Resolve は、範囲を実際の絞り込みへ落とす（自部署は holder の部署から、指定部署は配下まで広げる）。
func (m ManageScope) Resolve(ctx context.Context, q store.Queryer, holder *Principal) (ManageSet, error) {
	set := ManageSet{}
	if holder != nil {
		set.SelfUserID = holder.UserID
	}
	switch m.Kind {
	case ManageAll:
		set.All = true
		return set, nil

	case ManageDepartments:
		ids, err := withDescendants(ctx, q, m.DepartmentIDs)
		if err != nil {
			return set, err
		}
		set.DepartmentIDs = ids
		return set, nil

	case ManageOwnDept:
		if holder == nil || holder.DepartmentID == nil {
			return set, nil
		}
		set.DepartmentIDs = []int64{*holder.DepartmentID}
		return set, nil

	case ManageOwnDeptTree:
		if holder == nil || holder.DepartmentID == nil {
			return set, nil
		}
		ids, err := DescendantDepartmentIDs(ctx, q, *holder.DepartmentID)
		if err != nil {
			return set, err
		}
		set.DepartmentIDs = ids
		return set, nil

	case ManageUsers:
		set.UserIDs = uniqueSorted(m.UserIDs)
		return set, nil

	case ManageNone:
		return set, nil
	}
	return set, fmt.Errorf("不正なユーザーの管理の範囲です: %q", m.Kind)
}

// withDescendants は、指定した部署に配下の部署を足して返す。
func withDescendants(ctx context.Context, q store.Queryer, ids []int64) ([]int64, error) {
	seen := map[int64]bool{}
	var out []int64
	for _, id := range ids {
		kids, err := DescendantDepartmentIDs(ctx, q, id)
		if err != nil {
			return nil, err
		}
		for _, k := range kids {
			if !seen[k] {
				seen[k] = true
				out = append(out, k)
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out, nil
}

// Clause は、利用者の一覧に当てる WHERE 条件を組み立てる。
//
// userColumn・deptColumn は呼ぶ側がリテラルで渡す（外から来た文字列を渡さない）。
// 部署の列は、利用者にひも付く社員の部署（NULL は範囲に入らない）。自分はいつも入る。
func (s ManageSet) Clause(userColumn, deptColumn string) (string, []any) {
	if s.All {
		return "1=1", nil
	}
	var (
		parts []string
		args  []any
	)
	if s.SelfUserID > 0 {
		parts = append(parts, userColumn+" = ?")
		args = append(args, s.SelfUserID)
	}
	if len(s.DepartmentIDs) > 0 {
		ph := make([]string, len(s.DepartmentIDs))
		for i, id := range s.DepartmentIDs {
			ph[i] = "?"
			args = append(args, id)
		}
		parts = append(parts, deptColumn+" IN ("+strings.Join(ph, ",")+")")
	}
	if len(s.UserIDs) > 0 {
		ph := make([]string, len(s.UserIDs))
		for i, id := range s.UserIDs {
			ph[i] = "?"
			args = append(args, id)
		}
		parts = append(parts, userColumn+" IN ("+strings.Join(ph, ",")+")")
	}
	if len(parts) == 0 {
		return "1=0", nil
	}
	return "(" + strings.Join(parts, " OR ") + ")", args
}

// AllowsUser は、その利用者を扱ってよいかを返す（deptID はひも付く社員の部署。決まっていなければ nil）。
func (s ManageSet) AllowsUser(userID int64, deptID *int64) bool {
	if s.All {
		return true
	}
	if userID > 0 && userID == s.SelfUserID {
		return true
	}
	for _, id := range s.UserIDs {
		if id == userID {
			return true
		}
	}
	if deptID == nil {
		return false
	}
	for _, id := range s.DepartmentIDs {
		if id == *deptID {
			return true
		}
	}
	return false
}

// AllowsDepartment は、その部署を扱ってよいかを返す（部署を決めないときは全社の人だけ）。
func (s ManageSet) AllowsDepartment(deptID *int64) bool {
	if s.All {
		return true
	}
	if deptID == nil {
		return false
	}
	for _, id := range s.DepartmentIDs {
		if id == *deptID {
			return true
		}
	}
	return false
}

// ---------------------------------------------------------------------------
// 任せられるか（自分より広い範囲は任せられない）
// ---------------------------------------------------------------------------

// CanGrant は、granter の範囲で proposed を任せてよいかを返す。だめなときは、画面に出す理由も返す。
//
//   - 全社を持つ人だけが「全社」と「自部署（と配下）」を任せられる。
//     自部署は、任された人の部署が変わると範囲も動くため、部署を任された人からは任せられない（指定部署で名指しする）
//   - 指定部署は、自分の範囲の部署（配下を含む）だけ
//   - 指定利用者は、自分の範囲に入っている人だけ
func CanGrant(ctx context.Context, q store.Queryer, granter ManageSet, proposed ManageScope) (bool, string, error) {
	if granter.All {
		return true, "", nil
	}
	switch proposed.Kind {
	case ManageNone:
		return true, "", nil

	case ManageAll:
		return false, "「全社」を任せられるのは、全社を任されている人だけです。扱ってよい部署か人を選んでください。", nil

	case ManageOwnDept, ManageOwnDeptTree:
		return false, "「自部署」を任せられるのは、全社を任されている人だけです（相手の部署が変わると、範囲も変わるため）。" +
			"扱ってよい部署を「指定部署」で選んでください。", nil

	case ManageDepartments:
		ids, err := withDescendants(ctx, q, proposed.DepartmentIDs)
		if err != nil {
			return false, "", err
		}
		if len(ids) == 0 {
			return false, "扱ってよい部署を 1 つ以上選んでください。", nil
		}
		for _, id := range ids {
			if !granter.AllowsDepartment(&id) {
				return false, "あなたが任されていない部署は、ほかの人に任せられません。", nil
			}
		}
		return true, "", nil

	case ManageUsers:
		if len(proposed.UserIDs) == 0 {
			return false, "扱ってよい人を 1 人以上選んでください。", nil
		}
		for _, id := range proposed.UserIDs {
			dept, err := userDepartment(ctx, q, id)
			// 居ない人と、扱えない人は、同じ答えにする（居るかどうかを知らせない）
			if errors.Is(err, store.ErrNotFound) {
				return false, "あなたが扱えない人は、ほかの人に任せられません。", nil
			}
			if err != nil {
				return false, "", err
			}
			if !granter.AllowsUser(id, dept) {
				return false, "あなたが扱えない人は、ほかの人に任せられません。", nil
			}
		}
		return true, "", nil
	}
	return false, "扱ってよい範囲を選んでください。", nil
}

// userDepartment は、利用者にひも付く社員の部署（無ければ nil）。
func userDepartment(ctx context.Context, q store.Queryer, userID int64) (*int64, error) {
	var dept sql.NullInt64
	err := q.QueryRowContext(ctx, `
        SELECT e.department_id FROM app_user u
        LEFT JOIN employee e ON e.id = u.employee_id AND e.deleted_at IS NULL
        WHERE u.id = ? AND u.deleted_at IS NULL`, userID).Scan(&dept)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, store.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if !dept.Valid {
		return nil, nil
	}
	v := dept.Int64
	return &v, nil
}

// PendingManageScope は、引き継ぎで決められず、管理者の確かめを待っている 1 件。
type PendingManageScope struct {
	UserID      int64       `json:"user_id"`
	LoginID     string      `json:"login_id"`
	DisplayName string      `json:"display_name"`
	Scope       ManageScope `json:"scope"`
}

// PendingManageScopes は、管理者の確かめを待っている範囲を返す（新しく任せた分は入らない）。
func PendingManageScopes(ctx context.Context, q store.Queryer) ([]PendingManageScope, error) {
	rows, err := q.QueryContext(ctx, `
        SELECT u.id, u.login_id, u.display_name
        FROM user_manage_scope m
        JOIN app_user u ON u.id = m.user_id AND u.deleted_at IS NULL
        WHERE m.needs_confirm = 1 AND u.access_mode = ?
        ORDER BY u.login_id`, AccessIndividual)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []PendingManageScope
	for rows.Next() {
		var p PendingManageScope
		if err := rows.Scan(&p.UserID, &p.LoginID, &p.DisplayName); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i := range out {
		m, ok, err := StoredManageScope(ctx, q, out[i].UserID)
		if err != nil {
			return nil, err
		}
		if ok {
			out[i].Scope = m
		}
	}
	return out, nil
}
