package notifyrule

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"

	"gyomu/app/internal/audit"
	"gyomu/app/internal/biz"
	"gyomu/app/internal/modules"
	"gyomu/app/internal/store"
	"gyomu/app/internal/timeutil"
)

// Service は宛先の設定の読み書き。権限の確認は呼び出し側（HTTP 層）で行う。
type Service struct {
	db *store.DB
}

// NewService を作る。
func NewService(db *store.DB) *Service { return &Service{db: db} }

// Rule は種類ごとの追加の宛先。
type Rule struct {
	Category      string   `json:"category"`
	Targets       []Target `json:"targets"`
	Version       int      `json:"version"`
	UpdatedAt     string   `json:"updated_at"`
	UpdatedByName string   `json:"updated_by_name"`
}

func loadRule(ctx context.Context, q store.Queryer, code string) (Rule, error) {
	r := Rule{Category: code, Targets: []Target{}}
	err := q.QueryRowContext(ctx, `
        SELECT n.version, n.updated_at, COALESCE(u.display_name, '')
        FROM notification_rule n LEFT JOIN app_user u ON u.id = n.updated_by
        WHERE n.category = ?`, code).Scan(&r.Version, &r.UpdatedAt, &r.UpdatedByName)
	if errors.Is(err, sql.ErrNoRows) {
		return r, nil
	}
	if err != nil {
		return r, err
	}
	t, err := loadTargets(ctx, q, code)
	if err != nil {
		return r, err
	}
	if t != nil {
		r.Targets = t
	}
	return r, nil
}

// View は画面に出す種類 1 つ（いつも届く人・追加の宛先・受け取るのに必要な権限など）。
type View struct {
	Code            string   `json:"code"`
	Label           string   `json:"label"`
	Group           string   `json:"group"`
	Description     string   `json:"description"`
	Defaults        Defaults `json:"defaults"`
	ModuleEnabled   bool     `json:"module_enabled"`
	ModuleNames     []string `json:"module_names"`
	Permission      string   `json:"permission"`
	PermissionLabel string   `json:"permission_label"`
	ItemNote        string   `json:"item_note"`
	Targets         []Target `json:"targets"`
	Version         int      `json:"version"`
	UpdatedAt       string   `json:"updated_at"`
	UpdatedByName   string   `json:"updated_by_name"`
}

// Views は、登録されている種類ごとの設定を、まとまり・並び順に返す。
func (s *Service) Views(ctx context.Context) ([]View, error) {
	q := s.db.Read()
	enabled, err := modules.EnabledSet(ctx, q)
	if err != nil {
		return nil, err
	}
	out := []View{}
	for _, c := range Categories() {
		v, err := buildView(ctx, q, c, enabled)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, nil
}

// View は 1 つの種類の設定を返す。
func (s *Service) View(ctx context.Context, code string) (View, error) {
	c, ok := Lookup(code)
	if !ok {
		return View{}, store.ErrNotFound
	}
	q := s.db.Read()
	enabled, err := modules.EnabledSet(ctx, q)
	if err != nil {
		return View{}, err
	}
	return buildView(ctx, q, c, enabled)
}

func buildView(ctx context.Context, q store.Queryer, c Category, enabled map[string]bool) (View, error) {
	d := Defaults{Labels: c.Always, Note: c.AlwaysNote}
	if c.DefaultsFn != nil {
		var err error
		if d, err = c.DefaultsFn(ctx, q); err != nil {
			return View{}, err
		}
	}
	if d.Labels == nil {
		d.Labels = []string{}
	}
	r, err := loadRule(ctx, q, c.Code)
	if err != nil {
		return View{}, err
	}
	v := View{
		Code: c.Code, Label: c.Label, Group: c.Group, Description: c.Description, Defaults: d,
		ModuleEnabled: true, ModuleNames: []string{},
		Permission: c.ReadPermission, PermissionLabel: PermissionLabel(c.ReadPermission), ItemNote: c.ItemNote,
		Targets: r.Targets, Version: r.Version, UpdatedAt: r.UpdatedAt, UpdatedByName: r.UpdatedByName,
	}
	for _, m := range c.Modules {
		if !enabled[m] {
			v.ModuleEnabled = false
		}
		if def, ok := modules.Get(m); ok && !def.IsCore {
			v.ModuleNames = append(v.ModuleNames, def.Name)
		}
	}
	return v, nil
}

// indexed は、送られた順番（項目ごとのエラーの表示に使う）つきの宛先。
type indexed struct {
	pos int
	t   Target
}

// normalize は宛先の入力を確かめ、保存する形にそろえる（同じ宛先は 1 つにまとめる）。
func normalize(in []Target) ([]indexed, error) {
	if len(in) > MaxTargets {
		return nil, biz.InvalidField("targets", fmt.Sprintf("追加の宛先は %d 件までにしてください。", MaxTargets))
	}
	errs := map[string]string{}
	seen := map[string]bool{}
	out := []indexed{}
	for i, t := range in {
		field := fmt.Sprintf("targets[%d]", i)
		var c Target
		switch t.Kind {
		case KindRole:
			if t.RoleID == nil || *t.RoleID <= 0 {
				errs[field] = fmt.Sprintf("%d 件目: 役割を選んでください。", i+1)
				continue
			}
			c = Target{Kind: KindRole, RoleID: t.RoleID}
		case KindDepartment:
			if t.DepartmentID == nil || *t.DepartmentID <= 0 {
				errs[field] = fmt.Sprintf("%d 件目: 部署を選んでください。", i+1)
				continue
			}
			c = Target{Kind: KindDepartment, DepartmentID: t.DepartmentID, IncludeChildren: t.IncludeChildren}
		case KindUser:
			if t.UserID == nil || *t.UserID <= 0 {
				errs[field] = fmt.Sprintf("%d 件目: 届ける人を選んでください。", i+1)
				continue
			}
			c = Target{Kind: KindUser, UserID: t.UserID}
		default:
			errs[field] = fmt.Sprintf("%d 件目: 宛先の種類（役割・部署・特定の人）を選んでください。", i+1)
			continue
		}
		if seen[c.key()] {
			continue
		}
		seen[c.key()] = true
		out = append(out, indexed{pos: i, t: c})
	}
	if len(errs) > 0 {
		return nil, biz.Invalid(errs)
	}
	return out, nil
}

// validateRefs は、選んだ役割・部署・人がいまもあるか（人はログインできるか）を確かめる。
func validateRefs(ctx context.Context, q store.Queryer, list []indexed) error {
	errs := map[string]string{}
	for _, x := range list {
		t := x.t
		if err := label(ctx, q, &t); err != nil {
			return err
		}
		if !t.Missing {
			continue
		}
		field := fmt.Sprintf("targets[%d]", x.pos)
		switch t.Kind {
		case KindRole:
			errs[field] = fmt.Sprintf("%d 件目: 役割が見つかりません。選び直してください。", x.pos+1)
		case KindDepartment:
			errs[field] = fmt.Sprintf("%d 件目: 部署が見つかりません。選び直してください。", x.pos+1)
		default:
			errs[field] = fmt.Sprintf("%d 件目: この人は選べません（削除されたか、ログインできないユーザーです）。", x.pos+1)
		}
	}
	if len(errs) > 0 {
		return biz.Invalid(errs)
	}
	return nil
}

func targetLabels(list []Target) []string {
	out := make([]string, 0, len(list))
	for _, t := range list {
		out = append(out, t.Label)
	}
	return out
}

// Save は種類の追加の宛先を、送られた内容で置き換える（外した宛先は論理削除する）。
// version は画面が読み込んだときの版（まだ設定が無い種類は 0）。合わなければ store.ErrConflict。
func (s *Service) Save(ctx context.Context, code string, targets []Target, version int, actor biz.Actor) (View, error) {
	c, ok := Lookup(code)
	if !ok {
		return View{}, store.ErrNotFound
	}
	list, err := normalize(targets)
	if err != nil {
		return View{}, err
	}
	err = s.db.Tx(ctx, func(tx *sql.Tx) error {
		if err := validateRefs(ctx, tx, list); err != nil {
			return err
		}
		cur, err := loadRule(ctx, tx, code)
		if err != nil {
			return err
		}
		if cur.Version != version {
			return store.ErrConflict
		}
		now := timeutil.NowString()
		var res sql.Result
		if cur.Version == 0 {
			res, err = tx.ExecContext(ctx, `INSERT OR IGNORE INTO notification_rule (category, updated_at, updated_by, version) VALUES (?, ?, ?, 1)`,
				code, now, actor.UserID)
		} else {
			res, err = tx.ExecContext(ctx, `UPDATE notification_rule SET updated_at = ?, updated_by = ?, version = version + 1 WHERE category = ? AND version = ?`,
				now, actor.UserID, code, version)
		}
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return store.ErrConflict
		}
		if _, err := tx.ExecContext(ctx, `UPDATE notification_rule_target SET deleted_at = ?, deleted_by = ? WHERE category = ? AND deleted_at IS NULL`,
			now, actor.UserID, code); err != nil {
			return err
		}
		for _, x := range list {
			t := x.t
			if _, err := tx.ExecContext(ctx, `
                INSERT INTO notification_rule_target (category, target_kind, role_id, department_id, include_children, user_id, created_at, created_by)
                VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
				code, t.Kind, t.RoleID, t.DepartmentID, boolInt(t.IncludeChildren), t.UserID, now, actor.UserID); err != nil {
				return err
			}
		}
		after, err := loadTargets(ctx, tx, code)
		if err != nil {
			return err
		}
		labels := targetLabels(after)
		summary := "なし"
		if len(labels) > 0 {
			summary = strings.Join(labels, "、")
		}
		return audit.Write(ctx, tx, actor.Entry(audit.ActionSettingUpdate, "notification_rule", 0,
			fmt.Sprintf("お知らせの宛先「%s」を変更しました（追加の宛先: %s）", c.Label, summary),
			map[string]any{"category": code, "before": targetLabels(cur.Targets), "after": labels}))
	})
	if err != nil {
		return View{}, err
	}
	return s.View(ctx, code)
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// Person は、届く人・届かない人の 1 人。
type Person struct {
	UserID     int64    `json:"user_id"`
	Name       string   `json:"name"`
	Department string   `json:"department"`
	Via        []string `json:"via"`
	Reason     string   `json:"reason,omitempty"`
}

// Preview は、宛先の設定で「いま届く人」と「届かない人（理由つき）」。
type Preview struct {
	Recipients []Person `json:"recipients"`
	Skipped    []Person `json:"skipped"`
	// ModuleOff は、使っていない機能のお知らせのため、いまはだれにも届かないこと。
	ModuleOff bool `json:"module_off"`
	// ItemNote は、1 件ごとに確かめること（ここでは確かめられない）の説明。
	ItemNote string `json:"item_note"`
}

// Preview は、targets（保存前でもよい）で届く人を調べる。
// 1 件ごとの確認（担当部署の範囲など）は、お知らせを送るときに行う（ItemNote で説明する）。
func (s *Service) Preview(ctx context.Context, code string, targets []Target) (Preview, error) {
	c, ok := Lookup(code)
	if !ok {
		return Preview{}, store.ErrNotFound
	}
	list, err := normalize(targets)
	if err != nil {
		return Preview{}, err
	}
	q := s.db.Read()
	out := Preview{Recipients: []Person{}, Skipped: []Person{}, ItemNote: c.ItemNote}
	on, err := modulesOn(ctx, q, c.Modules)
	if err != nil {
		return out, err
	}
	out.ModuleOff = !on
	clean := make([]Target, 0, len(list))
	for _, x := range list {
		t := x.t
		if err := label(ctx, q, &t); err != nil {
			return out, err
		}
		clean = append(clean, t)
	}
	members, err := expand(ctx, q, clean)
	if err != nil {
		return out, err
	}
	ids := sortedIDs(members)
	names, err := personNames(ctx, q, ids)
	if err != nil {
		return out, err
	}
	for _, id := range ids {
		m := members[id]
		p := names[id]
		p.UserID, p.Via = id, m.via
		if !m.active {
			p.Reason = "ログインできない（無効な）ユーザーです"
			out.Skipped = append(out.Skipped, p)
			continue
		}
		ok, reason, err := check(ctx, q, c, nil, id)
		if err != nil {
			return out, err
		}
		if !ok {
			p.Reason = reason
			out.Skipped = append(out.Skipped, p)
			continue
		}
		out.Recipients = append(out.Recipients, p)
	}
	return out, nil
}

func personNames(ctx context.Context, q store.Queryer, ids []int64) (map[int64]Person, error) {
	out := map[int64]Person{}
	if len(ids) == 0 {
		return out, nil
	}
	args := make([]any, len(ids))
	for i, id := range ids {
		args[i] = id
	}
	rows, err := q.QueryContext(ctx, `
        SELECT u.id, u.display_name, COALESCE(d.name, '')
        FROM app_user u
        LEFT JOIN employee e ON e.id = u.employee_id AND e.deleted_at IS NULL
        LEFT JOIN department d ON d.id = e.department_id AND d.deleted_at IS NULL
        WHERE u.id IN (`+placeholders(len(ids))+`)`, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var p Person
		if err := rows.Scan(&p.UserID, &p.Name, &p.Department); err != nil {
			return nil, err
		}
		out[p.UserID] = p
	}
	return out, rows.Err()
}

// Option は宛先に選べるもの（役割・部署・人）1 つ。
type Option struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
	Hint string `json:"hint"`
	// Depth は部署の階層の深さ（最上位が 0。字下げの表示に使う）。
	Depth int `json:"depth"`
}

// Options は宛先の選択肢。
type Options struct {
	Roles       []Option `json:"roles"`
	Departments []Option `json:"departments"`
	Users       []Option `json:"users"`
}

// Options は宛先に選べる役割・部署（階層順）・人（ログインできる人だけ）を返す。
func (s *Service) Options(ctx context.Context) (Options, error) {
	q := s.db.Read()
	out := Options{Roles: []Option{}, Departments: []Option{}, Users: []Option{}}
	var err error
	if out.Roles, err = options(ctx, q, `SELECT id, name, description FROM role WHERE deleted_at IS NULL ORDER BY sort_order, code`); err != nil {
		return out, err
	}
	if out.Users, err = options(ctx, q, `
        SELECT u.id, u.display_name, COALESCE(d.name, '')
        FROM app_user u
        LEFT JOIN employee e ON e.id = u.employee_id AND e.deleted_at IS NULL
        LEFT JOIN department d ON d.id = e.department_id AND d.deleted_at IS NULL
        WHERE u.deleted_at IS NULL AND u.is_active = 1
        ORDER BY COALESCE(d.sort_order, 999999), u.display_name, u.id`); err != nil {
		return out, err
	}
	out.Departments, err = departmentTree(ctx, q)
	return out, err
}

func options(ctx context.Context, q store.Queryer, query string) ([]Option, error) {
	rows, err := q.QueryContext(ctx, query)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []Option{}
	for rows.Next() {
		var o Option
		if err := rows.Scan(&o.ID, &o.Name, &o.Hint); err != nil {
			return nil, err
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

// departmentTree は部署を階層の順（親の次に子）に並べる。
func departmentTree(ctx context.Context, q store.Queryer) ([]Option, error) {
	rows, err := q.QueryContext(ctx, `SELECT id, name, parent_id FROM department WHERE deleted_at IS NULL ORDER BY sort_order, code, id`)
	if err != nil {
		return nil, err
	}
	type dept struct {
		id     int64
		name   string
		parent sql.NullInt64
	}
	var all []dept
	for rows.Next() {
		var d dept
		if err := rows.Scan(&d.id, &d.name, &d.parent); err != nil {
			_ = rows.Close()
			return nil, err
		}
		all = append(all, d)
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	exists := map[int64]bool{}
	for _, d := range all {
		exists[d.id] = true
	}
	children := map[int64][]dept{}
	var roots []dept
	for _, d := range all {
		if d.parent.Valid && exists[d.parent.Int64] && d.parent.Int64 != d.id {
			children[d.parent.Int64] = append(children[d.parent.Int64], d)
		} else {
			roots = append(roots, d)
		}
	}
	out := []Option{}
	seen := map[int64]bool{}
	var walk func(d dept, depth int)
	walk = func(d dept, depth int) {
		if seen[d.id] || depth > 32 {
			return
		}
		seen[d.id] = true
		out = append(out, Option{ID: d.id, Name: d.name, Depth: depth})
		for _, c := range children[d.id] {
			walk(c, depth+1)
		}
	}
	for _, r := range roots {
		walk(r, 0)
	}
	// 親子が循環しているなどで漏れた部署も、最上位として出す
	rest := []dept{}
	for _, d := range all {
		if !seen[d.id] {
			rest = append(rest, d)
		}
	}
	sort.SliceStable(rest, func(i, j int) bool { return rest[i].id < rest[j].id })
	for _, d := range rest {
		walk(d, 0)
	}
	return out, nil
}
