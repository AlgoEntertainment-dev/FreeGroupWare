package server

// 人ごとの使える機能。
//
// 会社全体の「使う機能の選択」とは別に、管理者が人ごとに使える機能を選ぶ。
// 保存するのは役割と同じ権限の文字列で、権限の判定（rbac.LoadPrincipal）はこれまでと同じ 1 か所で行う。
//
//	GET  /api/access/features            機能の一覧（業務の区分ごと。会社で使っているか）
//	GET  /api/users/{id}/access           その人の設定と、いま使える機能
//	POST /api/users/{id}/access/preview   保存する前に、実際に使える機能と操作を確かめる（保存しない）
//	PUT  /api/users/{id}/access           保存する（役割と権限・ユーザーを変えられる人だけ。自分の分も変えられるが、ユーザーと役割の管理は外せない）

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"sort"

	"gyomu/app/internal/audit"
	"gyomu/app/internal/httpx"
	"gyomu/app/internal/modules"
	"gyomu/app/internal/rbac"
	"gyomu/app/internal/store"
	"gyomu/app/internal/timeutil"
)

var accessLevelOptions = []map[string]string{
	{"value": string(rbac.LevelNone), "label": "利用不可"},
	{"value": string(rbac.LevelRead), "label": "閲覧のみ"},
	{"value": string(rbac.LevelWrite), "label": "作成・変更可能"},
}

type accessFeatureDTO struct {
	rbac.Feature
	Levels        []rbac.Level `json:"levels"`
	ModuleName    string       `json:"module_name,omitempty"`
	ModuleEnabled bool         `json:"module_enabled"`
}

func (s *Server) handleAccessFeatures(w http.ResponseWriter, r *http.Request) error {
	enabled, err := modules.EnabledSet(r.Context(), s.db.Read())
	if err != nil {
		return err
	}
	list := make([]accessFeatureDTO, 0, len(rbac.Features))
	for _, f := range rbac.Features {
		d := accessFeatureDTO{Feature: f, Levels: f.Levels(), ModuleEnabled: true}
		if f.Module != "" {
			d.ModuleName = modules.Name(f.Module)
			d.ModuleEnabled = enabled[f.Module]
		}
		list = append(list, d)
	}
	basic := []rbac.PermissionDef{}
	for _, def := range rbac.AllPermissions {
		if rbac.IsBasicPermission(def.Key) {
			basic = append(basic, def)
		}
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"groups":   rbac.FeatureGroups,
		"features": list,
		"levels":   accessLevelOptions,
		"basic":    basic,
	})
	return nil
}

// accessTarget は、使える機能を設定する相手。
type accessTarget struct {
	ID          int64    `json:"id"`
	LoginID     string   `json:"login_id"`
	DisplayName string   `json:"display_name"`
	Roles       []string `json:"roles"`
	IsAdmin     bool     `json:"is_admin"`
	Version     int      `json:"version"`
	Mode        string   `json:"access_mode"`
	IsSelf      bool     `json:"is_self"`
}

func loadAccessTarget(ctx context.Context, q store.Queryer, id, viewer int64) (accessTarget, *rbac.Principal, error) {
	t := accessTarget{IsSelf: id == viewer}
	err := q.QueryRowContext(ctx,
		`SELECT id, login_id, display_name, version, access_mode FROM app_user WHERE id = ? AND deleted_at IS NULL`, id).
		Scan(&t.ID, &t.LoginID, &t.DisplayName, &t.Version, &t.Mode)
	if errors.Is(err, sql.ErrNoRows) {
		return t, nil, store.ErrNotFound
	}
	if err != nil {
		return t, nil, err
	}
	tp, err := rbac.LoadPrincipal(ctx, q, id)
	if err != nil {
		return t, nil, err
	}
	t.Roles = tp.Roles
	if t.Roles == nil {
		t.Roles = []string{}
	}
	t.IsAdmin = tp.IsAdmin()
	return t, tp, nil
}

// loadAccessTargetScoped は、loadAccessTarget に「ユーザーの管理」の範囲を当てる。
// 範囲の外の相手は、無い利用者と同じ「見つかりません」。
func (s *Server) loadAccessTargetScoped(ctx context.Context, q store.Queryer, id, viewer int64) (accessTarget, *rbac.Principal, error) {
	if err := s.requireUserInScope(ctx, q, id, recordNotFound()); err != nil {
		return accessTarget{}, nil, err
	}
	return loadAccessTarget(ctx, q, id, viewer)
}

// accessEditBlock は、使える機能を変えられない理由（変えられるなら ""）。
// 自分の分も、管理者の役割の人の分も変えられる（2026-09-13 から）。外せない権限は accessKeep で守る。
func accessEditBlock(p *rbac.Principal) string {
	if !p.Has(rbac.PermRoleUpdate) || !p.Has(rbac.PermUserUpdate) {
		return "使える機能を変えるには、「役割の権限・人ごとの使える機能を変える」と「ユーザーを変更する」の権限が要ります。"
	}
	return ""
}

// accessKeep は、管理者の役割の人と自分の分を個別に設定するときに外せない権限（ユーザーと、役割・使える機能の管理）。
// 外すと、この画面を開いて設定を戻せる人がいなくなる（自分で戻せなくなる）ため。
var accessKeep = []string{rbac.PermUserRead, rbac.PermUserUpdate, rbac.PermRoleRead, rbac.PermRoleUpdate}

// keepError は、外せない権限を外そうとしたときのエラーを返す（外していなければ nil）。
// 役割に無い権限（もともと持っていない権限）は求めない。
func keepError(t accessTarget, role map[string]rbac.Scope, chosen map[string]rbac.Source) error {
	if !t.IsAdmin && !t.IsSelf {
		return nil
	}
	verr := httpx.UnprocessableEntity("「ユーザー」と「役割と権限」の管理は外せません。")
	for _, perm := range accessKeep {
		if _, had := role[perm]; !had {
			continue
		}
		if _, ok := chosen[perm]; !ok {
			verr.WithField(perm, "管理者の役割の人と自分の分は、「ユーザー」の閲覧・変更と「役割と権限」の閲覧・変更を外せません（使える機能を戻せる人がいなくなるのを防ぐため）。")
		}
	}
	if len(verr.Fields) > 0 {
		return verr
	}
	return nil
}

func (s *Server) handleGetUserAccess(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	p := principalFrom(ctx)
	if !p.Has(rbac.PermUserRead) {
		return httpx.Forbidden("")
	}
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	t, tp, err := s.loadAccessTargetScoped(ctx, s.db.Read(), id, p.UserID)
	if err != nil {
		return err
	}
	role, err := rbac.RolePermissions(ctx, s.db.Read(), id)
	if err != nil {
		return err
	}
	choice := rbac.ChoiceFromPermissions(role)
	if t.Mode == rbac.AccessIndividual {
		st, err := rbac.LoadAccess(ctx, s.db.Read(), id)
		if err != nil {
			return err
		}
		choice = choiceFromChosen(st.Chosen)
	}
	effective := tp.Permissions()
	// 「ユーザー」の管理を任せるときの範囲（いまの範囲と、任せる人が選べる範囲）
	scope, err := s.manageScopeViewOf(ctx, s.db.Read(), id)
	if err != nil {
		return err
	}
	opts, err := s.manageGrantOptions(ctx)
	if err != nil {
		return err
	}
	scope.Options = opts
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"user":         t,
		"mode":         t.Mode,
		"choice":       choice,
		"role_states":  rbac.StatesFromPermissions(role),
		"states":       rbac.StatesFromPermissions(effective),
		"effective":    effective,
		"edit_block":   accessEditBlock(p),
		"manage_scope": scope,
	})
	return nil
}

// manageScopeText は、操作の記録に残す範囲の文（任せないときは「なし」）。
func manageScopeText(m *rbac.ManageScope) string {
	if m == nil {
		return "なし"
	}
	return m.Describe()
}

// choiceFromChosen は、保存した選択（要る閲覧として足したものを除く）を、画面の選択の形へ戻す。
func choiceFromChosen(chosen map[string]rbac.Source) rbac.Choice {
	only := map[string]rbac.Scope{}
	for perm, src := range chosen {
		if src == rbac.SourceChosen {
			only[perm] = rbac.ScopeAll
		}
	}
	return rbac.ChoiceFromPermissions(only)
}

type accessRequest struct {
	Mode     string                `json:"mode"`
	Features map[string]rbac.Level `json:"features"`
	Strong   []string              `json:"strong"`
	Version  int                   `json:"version"`
	// ManageScope は、「ユーザー」の管理を任せるときの扱ってよい範囲。
	ManageScope *manageScopeInput `json:"manage_scope"`
}

// accessPlan は、保存する前の確認の結果（保存するときも同じものを使う）。
type accessPlan struct {
	Mode      string                `json:"mode"`
	Effective map[string]rbac.Scope `json:"effective"`
	States    []rbac.FeatureState   `json:"states"`
	Added     []rbac.Addition       `json:"added"`
	Notices   []string              `json:"notices"`
	// More・Less は、役割の設定と比べて使える操作が増える・減る機能の名前
	More []string `json:"more"`
	Less []string `json:"less"`
	// ManageScope は、「ユーザー」の管理を任せるときの範囲（任せないときは nil）
	ManageScope *manageScopeView `json:"manage_scope,omitempty"`

	chosen map[string]rbac.Source
	manage *rbac.ManageScope
}

func levelRank(l rbac.Level) int {
	switch l {
	case rbac.LevelWrite:
		return 2
	case rbac.LevelRead:
		return 1
	default:
		return 0
	}
}

func notIn(a, b []string) []string {
	var out []string
	for _, x := range a {
		if !containsString(b, x) {
			out = append(out, x)
		}
	}
	return out
}

// planAccess は、選択から実際に使える機能と操作を作る（保存しない）。
func planAccess(ctx context.Context, q store.Queryer, t accessTarget, req accessRequest, enabled map[string]bool) (accessPlan, error) {
	plan := accessPlan{Mode: req.Mode, Added: []rbac.Addition{}, Notices: []string{}, More: []string{}, Less: []string{}}
	role, err := rbac.RolePermissions(ctx, q, t.ID)
	if err != nil {
		return plan, err
	}
	switch req.Mode {
	case rbac.AccessRole:
		plan.Effective = role
	case rbac.AccessIndividual:
		perms, added, err := rbac.ChoicePermissions(rbac.Choice{Levels: req.Features, Strong: req.Strong})
		if err != nil {
			var ce *rbac.ChoiceError
			if errors.As(err, &ce) {
				verr := httpx.UnprocessableEntity("使える機能の指定に誤りがあります。")
				for k, v := range ce.Fields {
					verr.WithField(k, v)
				}
				return plan, verr
			}
			return plan, err
		}
		// 会社で使っていない機能は、個人の設定だけでは使えない
		verr := httpx.UnprocessableEntity("会社で使っていない機能は選べません。")
		for key, level := range req.Features {
			f, _ := rbac.FeatureByKey(key)
			if level != rbac.LevelNone && f.Module != "" && !enabled[f.Module] {
				verr.WithField(key, fmt.Sprintf("「%s」は会社で使っていません。先に「使う機能の選択」で使うようにしてください。", f.Label))
			}
		}
		if len(verr.Fields) > 0 {
			return plan, verr
		}
		if err := keepError(t, role, perms); err != nil {
			return plan, err
		}
		if t.IsAdmin || t.IsSelf {
			plan.Notices = append(plan.Notices, "「ユーザー」と「役割と権限」の管理は外せません（使える機能を戻せる人がいなくなるのを防ぐため）。")
		}
		plan.chosen = perms
		plan.Effective = rbac.DeriveScopes(role, perms)
		plan.Added = added
		for _, a := range added {
			nf, _ := rbac.FeatureByKey(a.Feature)
			bf, _ := rbac.FeatureByKey(a.Because)
			plan.Notices = append(plan.Notices, fmt.Sprintf(
				"「%s」を作成・変更するため、「%s」の閲覧を付けます（「%s」の変更は付けません）。", bf.Label, nf.Label, nf.Label))
		}
	default:
		return plan, httpx.UnprocessableEntity("設定の方法を選んでください。").
			WithField("mode", "「役割の設定を引き継ぐ」か「この人だけ個別に設定する」を選んでください。")
	}
	plan.States = rbac.StatesFromPermissions(plan.Effective)
	roleStates := rbac.StatesFromPermissions(role)
	for i, st := range plan.States {
		f, _ := rbac.FeatureByKey(st.Key)
		rs := roleStates[i]
		if levelRank(st.Level) > levelRank(rs.Level) || len(notIn(st.Strong, rs.Strong)) > 0 {
			plan.More = append(plan.More, f.Label)
		}
		if levelRank(st.Level) < levelRank(rs.Level) || len(notIn(rs.Strong, st.Strong)) > 0 {
			plan.Less = append(plan.Less, f.Label)
		}
	}
	return plan, nil
}

func (s *Server) handlePreviewUserAccess(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	p := principalFrom(ctx)
	if !p.Has(rbac.PermUserRead) {
		return httpx.Forbidden("")
	}
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	var req accessRequest
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	t, _, err := s.loadAccessTargetScoped(ctx, s.db.Read(), id, p.UserID)
	if err != nil {
		return err
	}
	enabled, err := modules.EnabledSet(ctx, s.db.Read())
	if err != nil {
		return err
	}
	plan, err := planAccess(ctx, s.db.Read(), t, req, enabled)
	if err != nil {
		return err
	}
	if err := s.planAccessManageScope(ctx, s.db.Read(), t, req, &plan); err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, plan)
	return nil
}

// planAccessManageScope は、確かめ・保存の前に「ユーザーの管理」の範囲を決め、確かめの画面に出す形にする。
func (s *Server) planAccessManageScope(ctx context.Context, q store.Queryer, t accessTarget, req accessRequest, plan *accessPlan) error {
	m, err := s.planManageScope(ctx, q, t, req, plan.chosen)
	if err != nil {
		return err
	}
	plan.manage = m
	if m == nil {
		return nil
	}
	view, err := s.decorateManageScope(ctx, q, *m)
	if err != nil {
		return err
	}
	plan.ManageScope = &view
	plan.Notices = append(plan.Notices,
		"「ユーザー」の管理を任せます。扱ってよい相手は "+m.Describe()+" です（範囲の外の人は、一覧にも出ず、番号を指定しても扱えません）。")
	return nil
}

func accessModeLabel(mode string) string {
	if mode == rbac.AccessIndividual {
		return "この人だけ個別に設定する"
	}
	return "役割の設定を引き継ぐ"
}

func (s *Server) handleSaveUserAccess(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	p := principalFrom(ctx)
	if !p.Has(rbac.PermUserUpdate) {
		return httpx.Forbidden("")
	}
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	var req accessRequest
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	// 自分の分も変えられる。自分が持っていない権限は付けられず（下の確認）、ユーザーと役割の管理は外せない（keepError）
	enabled, err := modules.EnabledSet(ctx, s.db.Read())
	if err != nil {
		return err
	}

	var plan accessPlan
	err = s.db.Tx(ctx, func(tx *sql.Tx) error {
		t, _, err := s.loadAccessTargetScoped(ctx, tx, id, p.UserID)
		if err != nil {
			return err
		}
		// 管理者の役割の人の使える機能は、管理者の役割の人だけが変えられる（任された人が、管理者の機能を減らさないように。privilege.go）
		if !p.IsAdmin() && t.IsAdmin {
			return httpx.UnprocessableEntity("管理者の役割の人の使える機能は、管理者の役割の人だけが変えられます（あなたが持っていない権限を持つ人のため）。").
				WithField("id", "管理者に依頼してください。")
		}
		plan, err = planAccess(ctx, tx, t, req, enabled)
		if err != nil {
			return err
		}
		// 自分が持っていない権限は、ほかの人（自分を含む）に付けられない。管理者の役割の人は除く（管理者の役割は、すべてを任された人で、
		// 自分で絞った機能も自分で元に戻せる。管理の一部だけを任せる人は、管理者ではない役割にして、機能を個別に足す）。
		// 「役割の設定を引き継ぐ」に戻すと役割の権限が付くので、それも同じに確かめる（任された人が、自分や人を役割の設定に戻して、
		// 持っていない権限を付けないように。全体の模擬試験をもとに見直した）
		if !p.IsAdmin() {
			granted := map[string]bool{}
			for perm := range plan.chosen {
				granted[perm] = true
			}
			if req.Mode == rbac.AccessRole {
				for perm := range plan.Effective {
					granted[perm] = true
				}
			}
			verr := httpx.UnprocessableEntity("あなたが持っていない権限は、ほかの人に付けられません。")
			for perm := range granted {
				if !p.Has(perm) {
					verr.WithField(perm, "あなた自身がこの権限を持っていません。")
				}
			}
			if len(verr.Fields) > 0 {
				return verr
			}
		}
		// 「ユーザー」の管理を任せるときは、扱ってよい範囲を選ぶ（自分より広い範囲は任せられない）
		if err := s.planAccessManageScope(ctx, tx, t, req, &plan); err != nil {
			return err
		}
		before, err := rbac.EffectivePermissions(ctx, tx, id)
		if err != nil {
			return err
		}
		// 更新競合の検知（ほかの人が同じ人を先に変えていたら 409）
		res, err := tx.ExecContext(ctx, `
            UPDATE app_user SET updated_at = ?, updated_by = ?, version = version + 1
            WHERE id = ? AND deleted_at IS NULL AND version = ?`,
			timeutil.NowString(), p.UserID, id, req.Version)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return conflictOrNotFound(ctx, tx, "app_user", id)
		}
		if req.Mode == rbac.AccessIndividual {
			err = rbac.SaveIndividual(ctx, tx, id, plan.chosen)
		} else {
			err = rbac.SetRoleMode(ctx, tx, id)
		}
		if err != nil {
			return err
		}
		// 「ユーザー」の管理を任せる範囲（任せないときと、役割の設定へ戻すときは消す）
		if err := saveManageScopePlan(ctx, tx, id, plan.manage, p.UserID); err != nil {
			return err
		}
		after, err := rbac.EffectivePermissions(ctx, tx, id)
		if err != nil {
			return err
		}
		added, removed := diffScopedPermissions(scopeStrings(before), scopeStrings(after))
		e := auditEntryBase(r)
		e.Action = audit.ActionAccessUpdate
		e.TargetType = "app_user"
		e.TargetID = &id
		e.Summary = fmt.Sprintf("ユーザー「%s」の使える機能を変更しました（%s）", t.DisplayName, accessModeLabel(req.Mode))
		e.Detail = map[string]any{
			"mode_before": t.Mode, "mode_after": req.Mode,
			"added": added, "removed": removed,
			"features": req.Features, "strong": req.Strong,
			"manage_scope": manageScopeText(plan.manage),
		}
		return audit.Write(ctx, tx, e)
	})
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"ok":        true,
		"message":   "使える機能を保存しました。ログイン中のその人の画面にも、次の操作から反映されます。",
		"states":    plan.States,
		"effective": plan.Effective,
	})
	return nil
}

func scopeStrings(m map[string]rbac.Scope) map[string]string {
	out := make(map[string]string, len(m))
	for k, v := range m {
		out[k] = string(v)
	}
	return out
}

// diffScopedPermissions は、権限（範囲つき）の変わった所を、操作の記録に残せる形で返す。
// 範囲だけが変わったものは「権限（前の範囲→後の範囲）」として added に入れる。
func diffScopedPermissions(before, after map[string]string) (added, removed []string) {
	added, removed = []string{}, []string{}
	for perm, scope := range after {
		prev, ok := before[perm]
		switch {
		case !ok:
			added = append(added, fmt.Sprintf("%s（%s）", perm, rbac.Scope(scope).Label()))
		case prev != scope:
			added = append(added, fmt.Sprintf("%s（%s→%s）", perm, rbac.Scope(prev).Label(), rbac.Scope(scope).Label()))
		}
	}
	for perm := range before {
		if _, ok := after[perm]; !ok {
			removed = append(removed, perm)
		}
	}
	sort.Strings(added)
	sort.Strings(removed)
	return added, removed
}

// userRoleCodes は、ユーザーの役割のコード（操作の記録の「変える前」に使う）。
func userRoleCodes(ctx context.Context, q store.Queryer, userID int64) ([]string, error) {
	rows, err := q.QueryContext(ctx, `
        SELECT r.code FROM user_role ur JOIN role r ON r.id = ur.role_id AND r.deleted_at IS NULL
        WHERE ur.user_id = ? ORDER BY r.sort_order, r.code`, userID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []string{}
	for rows.Next() {
		var code string
		if err := rows.Scan(&code); err != nil {
			return nil, err
		}
		out = append(out, code)
	}
	return out, rows.Err()
}

// rolePermissionMap は、役割の権限（権限 → 範囲）。
func rolePermissionMap(ctx context.Context, q store.Queryer, roleID int64) (map[string]string, error) {
	rows, err := q.QueryContext(ctx, `SELECT permission, scope FROM role_permission WHERE role_id = ?`, roleID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := map[string]string{}
	for rows.Next() {
		var perm, scope string
		if err := rows.Scan(&perm, &scope); err != nil {
			return nil, err
		}
		out[perm] = scope
	}
	return out, rows.Err()
}
