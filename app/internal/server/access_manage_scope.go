package server

// 「ユーザーの管理」を任せるときの範囲。
//
//	GET  /api/users/manage-scope/pending   引き継ぎで決められず、確かめ待ちになっている範囲の一覧
//	PUT  /api/users/{id}/manage-scope      その人の範囲を決める（確かめ待ちを解く）
//
// 使える機能の画面（handlers_access.go）でも、「ユーザー」の管理を個別に任せるときは、ここの決まりで範囲を選ぶ。
//
//	決まり
//	  - 自分が任されている範囲より広い範囲は、ほかの人に任せられない（rbac.CanGrant）
//	  - 全社と「自部署」を任せられるのは、全社を任されている人だけ
//	    （自部署は、任された人の部署が変わると範囲も動くため、部署を任された人からは選べない）
//	  - 自分の範囲は、自分では変えられない（管理者の役割の人は、いつも全社なので関わらない）
//	  - 範囲の外の人は、どの口でも「見つかりません」（user_scope.go）

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"

	"gyomu/app/internal/audit"
	"gyomu/app/internal/httpx"
	"gyomu/app/internal/rbac"
	"gyomu/app/internal/store"
)

// manageScopeInput は、画面から届く範囲の指定。
type manageScopeInput struct {
	Kind          string  `json:"kind"`
	DepartmentIDs []int64 `json:"department_ids"`
	UserIDs       []int64 `json:"user_ids"`
}

func (in *manageScopeInput) toScope() rbac.ManageScope {
	if in == nil {
		return rbac.ManageScope{}
	}
	return rbac.ManageScope{
		Kind:          rbac.ManageKind(in.Kind),
		DepartmentIDs: in.DepartmentIDs,
		UserIDs:       in.UserIDs,
	}.Normalize()
}

// sameManageScope は、2 つの範囲が同じかを返す（自分の範囲を変えていないかの確かめ）。
func sameManageScope(a, b rbac.ManageScope) bool {
	a, b = a.Normalize(), b.Normalize()
	if a.Kind != b.Kind || len(a.DepartmentIDs) != len(b.DepartmentIDs) || len(a.UserIDs) != len(b.UserIDs) {
		return false
	}
	for i := range a.DepartmentIDs {
		if a.DepartmentIDs[i] != b.DepartmentIDs[i] {
			return false
		}
	}
	for i := range a.UserIDs {
		if a.UserIDs[i] != b.UserIDs[i] {
			return false
		}
	}
	return true
}

// validateManageScope は、任せようとしている範囲を確かめる（だめなら 422）。
func (s *Server) validateManageScope(ctx context.Context, q store.Queryer, m rbac.ManageScope) error {
	if !m.Kind.Valid() || m.Kind == rbac.ManageNone {
		return httpx.UnprocessableEntity("扱ってよい範囲を選んでください。").
			WithField("manage_scope", "全社・指定部署・自部署・指定利用者 から選んでください。")
	}
	set, err := s.manageSet(ctx)
	if err != nil {
		return err
	}
	ok, why, err := rbac.CanGrant(ctx, q, set, m)
	if err != nil {
		return err
	}
	if !ok {
		return httpx.UnprocessableEntity("あなたが任されている範囲より広い範囲は、任せられません。").
			WithField("manage_scope", why)
	}
	// 選んだ部署が本当にあるか（無い部署は、選び直してもらう）
	for _, id := range m.DepartmentIDs {
		var n int
		if err := q.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM department WHERE id = ? AND deleted_at IS NULL`, id).Scan(&n); err != nil {
			return err
		}
		if n == 0 {
			return httpx.UnprocessableEntity("選んだ部署が見つかりません。").
				WithField("manage_scope", "一覧から選び直してください。")
		}
	}
	return nil
}

// planManageScope は、使える機能の保存で持たせる範囲を決める（nil なら範囲を持たせない = 消す）。
func (s *Server) planManageScope(ctx context.Context, q store.Queryer, t accessTarget, req accessRequest, chosen map[string]rbac.Source) (*rbac.ManageScope, error) {
	p := principalFrom(ctx)
	// 役割の設定を引き継ぐ人・管理者の役割の人は、範囲を持たせない（役割で決まる／いつも全社）
	if req.Mode != rbac.AccessIndividual || t.IsAdmin {
		return nil, nil
	}
	if !rbac.HasUserManagePermission(chosen) {
		return nil, nil
	}
	stored, hadStored, err := rbac.StoredManageScope(ctx, q, t.ID)
	if err != nil {
		return nil, err
	}
	// 自分の範囲は、自分では広げられない（いまの範囲をそのまま持ち続ける）
	if t.IsSelf && !p.IsAdmin() {
		cur := stored
		if !hadStored {
			eff, err := rbac.LoadManageScope(ctx, q, p)
			if err != nil {
				return nil, err
			}
			cur = eff
		}
		if req.ManageScope != nil && !sameManageScope(cur, req.ManageScope.toScope()) {
			return nil, httpx.UnprocessableEntity("自分の「ユーザーの管理」の範囲は、自分では変えられません。").
				WithField("manage_scope", "いまの範囲（"+cur.Describe()+"）のままにしてください。ほかの管理者に頼んでください。")
		}
		cur.NeedsConfirm = false
		return &cur, nil
	}
	if req.ManageScope == nil || req.ManageScope.Kind == "" {
		return nil, httpx.UnprocessableEntity("「ユーザー」の管理を任せるときは、扱ってよい範囲を選んでください。").
			WithField("manage_scope", "全社・指定部署・自部署・指定利用者 から選んでください。")
	}
	m := req.ManageScope.toScope()
	if err := s.validateManageScope(ctx, q, m); err != nil {
		return nil, err
	}
	m.NeedsConfirm = false
	return &m, nil
}

// saveManageScopePlan は、決めた範囲を保存する（nil なら消す）。
func saveManageScopePlan(ctx context.Context, q store.Queryer, userID int64, m *rbac.ManageScope, by int64) error {
	if m == nil {
		return rbac.DeleteManageScope(ctx, q, userID)
	}
	return rbac.SaveManageScope(ctx, q, userID, *m, &by)
}

// manageScopeView は、画面に出す範囲（名前つき）。
type manageScopeView struct {
	rbac.ManageScope
	KindLabel     string           `json:"kind_label"`
	Text          string           `json:"text"`
	Departments   []namedRef       `json:"departments"`
	Users         []namedRef       `json:"users"`
	GrantedByName string           `json:"granted_by_name,omitempty"`
	Options       *manageScopeOpts `json:"options,omitempty"`
}

type namedRef struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

// manageScopeOpts は、いま操作している人が任せられる範囲の選択肢。
type manageScopeOpts struct {
	Kinds       []manageKindOption `json:"kinds"`
	Departments []namedRef         `json:"departments"`
	Note        string             `json:"note"`
}

type manageKindOption struct {
	Value string `json:"value"`
	Label string `json:"label"`
}

// manageScopeViewOf は、その人の実際の範囲を、名前つきで返す。
func (s *Server) manageScopeViewOf(ctx context.Context, q store.Queryer, userID int64) (manageScopeView, error) {
	tp, err := rbac.LoadPrincipal(ctx, q, userID)
	if err != nil {
		return manageScopeView{}, err
	}
	m, err := rbac.LoadManageScope(ctx, q, tp)
	if err != nil {
		return manageScopeView{}, err
	}
	return s.decorateManageScope(ctx, q, m)
}

func (s *Server) decorateManageScope(ctx context.Context, q store.Queryer, m rbac.ManageScope) (manageScopeView, error) {
	v := manageScopeView{ManageScope: m, KindLabel: m.Kind.Label(), Text: m.Describe(),
		Departments: []namedRef{}, Users: []namedRef{}}
	for _, id := range m.DepartmentIDs {
		var name string
		if err := q.QueryRowContext(ctx, `SELECT name FROM department WHERE id = ?`, id).Scan(&name); err == nil {
			v.Departments = append(v.Departments, namedRef{ID: id, Name: name})
		}
	}
	for _, id := range m.UserIDs {
		var name, login string
		if err := q.QueryRowContext(ctx,
			`SELECT display_name, login_id FROM app_user WHERE id = ?`, id).Scan(&name, &login); err == nil {
			v.Users = append(v.Users, namedRef{ID: id, Name: fmt.Sprintf("%s（%s）", name, login)})
		}
	}
	if m.GrantedBy != nil {
		var name string
		if err := q.QueryRowContext(ctx, `SELECT display_name FROM app_user WHERE id = ?`, *m.GrantedBy).Scan(&name); err == nil {
			v.GrantedByName = name
		}
	}
	return v, nil
}

// manageGrantOptions は、いま操作している人が任せられる範囲の選択肢を返す。
func (s *Server) manageGrantOptions(ctx context.Context) (*manageScopeOpts, error) {
	set, err := s.manageSet(ctx)
	if err != nil {
		return nil, err
	}
	opts := &manageScopeOpts{Kinds: []manageKindOption{}, Departments: []namedRef{}}
	kinds := []rbac.ManageKind{rbac.ManageDepartments, rbac.ManageUsers}
	if set.All {
		kinds = rbac.ManageKinds
		opts.Note = "あなたは全社を任されています。任せる相手の範囲を、全社・部署・人から選べます。"
	} else {
		opts.Note = "あなたが任されている部署（と、その中の人）だけを、ほかの人に任せられます。" +
			"「全社」と「自部署」は選べません（自部署は、相手の部署が変わると範囲も動くため）。"
	}
	for _, k := range kinds {
		opts.Kinds = append(opts.Kinds, manageKindOption{Value: string(k), Label: k.Label()})
	}
	rows, err := s.db.Read().QueryContext(ctx, `SELECT id, name FROM department WHERE deleted_at IS NULL ORDER BY sort_order, code`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var ref namedRef
		if err := rows.Scan(&ref.ID, &ref.Name); err != nil {
			return nil, err
		}
		if set.All || set.AllowsDepartment(&ref.ID) {
			opts.Departments = append(opts.Departments, ref)
		}
	}
	return opts, rows.Err()
}

// ---------------------------------------------------------------------------
// 引き継ぎの確かめ（古いデータの引き継ぎで決められなかった分）
// ---------------------------------------------------------------------------

// handlePendingManageScopes は、管理者の確かめを待っている範囲を返す。
func (s *Server) handlePendingManageScopes(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	p := principalFrom(ctx)
	if !p.Has(rbac.PermRoleUpdate) {
		return httpx.Forbidden("使える機能を変える権限が要ります。")
	}
	list, err := rbac.PendingManageScopes(ctx, s.db.Read())
	if err != nil {
		return err
	}
	items := []map[string]any{}
	for _, it := range list {
		// 自分が扱える相手の分だけを出す（範囲の外の人は、ここにも出さない）
		ok, err := s.userInManageScope(ctx, s.db.Read(), it.UserID)
		if err != nil {
			return err
		}
		if !ok {
			continue
		}
		view, err := s.decorateManageScope(ctx, s.db.Read(), it.Scope)
		if err != nil {
			return err
		}
		items = append(items, map[string]any{
			"user_id": it.UserID, "login_id": it.LoginID, "display_name": it.DisplayName, "scope": view,
		})
	}
	opts, err := s.manageGrantOptions(ctx)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": items, "total": len(items), "options": opts})
	return nil
}

// handleSaveManageScope は、その人の「ユーザーの管理」の範囲を決める（確かめ待ちも、ここで解く）。
func (s *Server) handleSaveManageScope(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	p := principalFrom(ctx)
	if !p.Has(rbac.PermRoleUpdate) {
		return httpx.Forbidden("使える機能を変える権限が要ります。")
	}
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	var in manageScopeInput
	if err := httpx.DecodeJSON(w, r, &in); err != nil {
		return err
	}

	var saved rbac.ManageScope
	err = s.db.Tx(ctx, func(tx *sql.Tx) error {
		// 範囲の外は、無い利用者と同じ「見つかりません」
		if err := s.requireUserInScope(ctx, tx, id, recordNotFound()); err != nil {
			return err
		}
		if id == p.UserID && !p.IsAdmin() {
			return httpx.UnprocessableEntity("自分の「ユーザーの管理」の範囲は、自分では変えられません。").
				WithField("manage_scope", "ほかの管理者に頼んでください。")
		}
		t, _, err := loadAccessTarget(ctx, tx, id, p.UserID)
		if err != nil {
			return err
		}
		if !p.IsAdmin() && t.IsAdmin {
			return httpx.UnprocessableEntity("管理者の役割の人の範囲は、管理者の役割の人だけが変えられます。").
				WithField("id", "管理者に依頼してください。")
		}
		if t.Mode != rbac.AccessIndividual {
			return httpx.UnprocessableEntity("この人は「役割の設定を引き継ぐ」の設定です。範囲は役割で決まります。").
				WithField("manage_scope", "個別に設定してから、範囲を決めてください。")
		}
		before, _, err := rbac.StoredManageScope(ctx, tx, id)
		if err != nil {
			return err
		}
		m := in.toScope()
		if err := s.validateManageScope(ctx, tx, m); err != nil {
			return err
		}
		m.NeedsConfirm = false
		if err := rbac.SaveManageScope(ctx, tx, id, m, &p.UserID); err != nil {
			return err
		}
		saved = m

		e := auditEntryBase(r)
		e.Action = audit.ActionAccessUpdate
		e.TargetType = "app_user"
		e.TargetID = &id
		e.Summary = fmt.Sprintf("ユーザー「%s」のユーザーの管理の範囲を「%s」にしました", t.DisplayName, m.Describe())
		e.Detail = map[string]any{
			"manage_scope_before": before.Describe(), "manage_scope_after": m.Describe(),
			"kind": string(m.Kind), "department_ids": m.DepartmentIDs, "user_ids": m.UserIDs,
			"confirmed_legacy": before.NeedsConfirm,
		}
		return audit.Write(ctx, tx, e)
	})
	if err != nil {
		return err
	}
	view, err := s.decorateManageScope(ctx, s.db.Read(), saved)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"ok": true, "scope": view,
		"message": "ユーザーの管理の範囲を「" + saved.Describe() + "」にしました。",
	})
	return nil
}
