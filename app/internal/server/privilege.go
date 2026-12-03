package server

import (
	"context"
	"fmt"
	"sort"

	"gyomu/app/internal/httpx"
	"gyomu/app/internal/rbac"
	"gyomu/app/internal/store"
)

// 権限の昇格を防ぐ決まり（リリース前のセキュリティの監査 A-1）。
//
// 管理者の役割の人は、すべてを任された人として確かめない。管理者ではない役割で「ユーザー」「役割と権限」の管理を任された人は、
// 使える機能・役割の権限の変更（handlers_access.go・handleUpdateRolePermissions）と同じ考え方で:
//   - 管理者の役割を、自分にもほかの人にも付けられない
//   - 自分が持っていない権限（自分より広い範囲）を含む役割を、新しく付けられない（もともと付いている役割はそのままでよい）
//   - 管理者の役割の人を変える・無効にする・削除する・パスワードを再設定する・使える機能を変える、ができない
//   - 自分が持っていない権限を持つ人のパスワードは再設定できない（その人としてログインすると、その権限を使えるため）
//   - 管理者の役割の権限は変えられない。ほかの役割からも、自分が持っていない権限は外せない

// rolesPermissions は、役割のコードの一覧の権限（範囲つき）を合わせて返す（同じ権限は広い方の範囲）。
// admin は、管理者の役割を含むか。知らない役割のコードは無視する（付けるときに assignRoles が断る）。
func rolesPermissions(ctx context.Context, q store.Queryer, codes []string) (map[string]rbac.Scope, bool, error) {
	out := map[string]rbac.Scope{}
	admin := false
	for _, code := range codes {
		if code == rbac.RoleCodeAdmin {
			admin = true
		}
		rows, err := q.QueryContext(ctx, `
            SELECT rp.permission, rp.scope FROM role r JOIN role_permission rp ON rp.role_id = r.id
            WHERE r.code = ? AND r.deleted_at IS NULL`, code)
		if err != nil {
			return nil, false, err
		}
		for rows.Next() {
			var perm, scope string
			if err := rows.Scan(&perm, &scope); err != nil {
				_ = rows.Close()
				return nil, false, err
			}
			s := rbac.Scope(scope)
			if prev, ok := out[perm]; !ok || s.Covers(prev) {
				out[perm] = s
			}
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return nil, false, err
		}
		if err := rows.Close(); err != nil {
			return nil, false, err
		}
	}
	return out, admin, nil
}

// permsBeyond は、perms のうち、actor が持っていない（範囲が足りない）権限を並べて返す。
func permsBeyond(actor *rbac.Principal, perms map[string]rbac.Scope) []string {
	var out []string
	for perm, scope := range perms {
		if mine, ok := actor.Can(perm); !ok || !mine.Covers(scope) {
			out = append(out, perm)
		}
	}
	sort.Strings(out)
	return out
}

// beyondText は、持っていない権限を、画面に出せる短い説明にする（名前が分かるものは名前で。多ければ数だけ）。
func beyondText(perms []string) string {
	labels := make([]string, 0, len(perms))
	for _, perm := range perms {
		labels = append(labels, permissionText(perm))
	}
	if len(labels) > 5 {
		return fmt.Sprintf("%s など %d 個", joinLabels(labels[:5]), len(labels))
	}
	return joinLabels(labels)
}

// permissionText は、権限の説明（定義に説明があれば「説明」、無ければキー）を返す。
func permissionText(perm string) string {
	for _, def := range rbac.AllPermissions {
		if def.Key == perm && def.Description != "" {
			return "「" + def.Description + "」"
		}
	}
	return perm
}

func joinLabels(labels []string) string {
	out := ""
	for i, l := range labels {
		if i > 0 {
			out += "・"
		}
		out += l
	}
	return out
}

// refuseGrantBeyond は、管理者でない actor が、管理者の役割か、自分が持っていない権限を含む役割を付けようとしたら断る。
func refuseGrantBeyond(ctx context.Context, q store.Queryer, actor *rbac.Principal, roles []string) error {
	if actor == nil || actor.IsAdmin() || len(roles) == 0 {
		return nil
	}
	perms, admin, err := rolesPermissions(ctx, q, roles)
	if err != nil {
		return err
	}
	if admin {
		return httpx.UnprocessableEntity("管理者の役割は、管理者の役割の人だけが付けられます（あなたが持っていない権限を付けることになるため）。").
			WithField("roles", "管理者の役割を外してください。")
	}
	if over := permsBeyond(actor, perms); len(over) > 0 {
		return httpx.UnprocessableEntity("あなたが持っていない権限を含む役割は、付けられません。").
			WithField("roles", "あなた自身が持っていない権限: "+beyondText(over))
	}
	return nil
}

// targetRoleCodes は、ユーザーのいまの役割のコードを返す。
func targetRoleCodes(ctx context.Context, q store.Queryer, userID int64) ([]string, error) {
	rows, err := q.QueryContext(ctx, `
        SELECT r.code FROM user_role ur JOIN role r ON r.id = ur.role_id AND r.deleted_at IS NULL
        WHERE ur.user_id = ? ORDER BY r.code`, userID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var code string
		if err := rows.Scan(&code); err != nil {
			return nil, err
		}
		out = append(out, code)
	}
	return out, rows.Err()
}

// refuseStrongerTarget は、管理者でない actor が、管理者の役割の人に対して what（変更・削除・パスワードの再設定など）を行うのを断る。
// strict なら、自分が持っていない権限を持つ人に対しても断る（パスワードの再設定。その人としてログインすると、その権限を使えるため）。
func refuseStrongerTarget(ctx context.Context, q store.Queryer, actor *rbac.Principal, targetID int64, strict bool, what string) error {
	if actor == nil || actor.IsAdmin() {
		return nil
	}
	codes, err := targetRoleCodes(ctx, q, targetID)
	if err != nil {
		return err
	}
	if containsString(codes, rbac.RoleCodeAdmin) {
		return httpx.UnprocessableEntity(fmt.Sprintf("管理者の役割の人の%sは、管理者の役割の人だけができます（あなたが持っていない権限を持つ人のため）。", what)).
			WithField("id", "管理者に依頼してください。")
	}
	if !strict || targetID == actor.UserID {
		return nil
	}
	perms, err := rbac.EffectivePermissions(ctx, q, targetID)
	if err != nil {
		return err
	}
	if over := permsBeyond(actor, perms); len(over) > 0 {
		return httpx.UnprocessableEntity(fmt.Sprintf("あなたが持っていない権限を持つ人の%sはできません（その人としてログインすると、その権限を使えるため）。", what)).
			WithField("id", "あなた自身が持っていない権限: "+beyondText(over)+"。管理者に依頼してください。")
	}
	return nil
}

// refuseUserUpdateBeyond は、ユーザーの変更（役割・有効・表示名）を、管理者でない actor が行うときの確かめ。
// 管理者の役割の人は変えられず、新しく付ける役割（いまの役割に無いもの）は、自分が持っている権限の中だけ。
func refuseUserUpdateBeyond(ctx context.Context, q store.Queryer, actor *rbac.Principal, targetID int64, roles []string) error {
	if actor == nil || actor.IsAdmin() {
		return nil
	}
	if err := refuseStrongerTarget(ctx, q, actor, targetID, false, "変更（役割・有効・無効・表示名）"); err != nil {
		return err
	}
	current, err := targetRoleCodes(ctx, q, targetID)
	if err != nil {
		return err
	}
	var added []string
	for _, code := range roles {
		if !containsString(current, code) {
			added = append(added, code)
		}
	}
	return refuseGrantBeyond(ctx, q, actor, added)
}

// refuseRoleEditBeyond は、役割の権限の変更を、管理者でない actor が行うときの確かめ（before・next は 権限 → 範囲）。
// 管理者の役割は変えられない。新しく付ける・広げる権限と、外す・狭める権限は、どちらも自分が持っている範囲の中だけ。
func refuseRoleEditBeyond(actor *rbac.Principal, code string, before, next map[string]string) error {
	if actor == nil || actor.IsAdmin() {
		return nil
	}
	if code == rbac.RoleCodeAdmin {
		return httpx.UnprocessableEntity("管理者の役割の権限は、管理者の役割の人だけが変えられます（あなたが持っていない権限を含むため）。")
	}
	verr := httpx.UnprocessableEntity("あなたが持っていない権限・範囲は、役割に付けたり、役割から外したりできません。")
	for perm, scope := range next {
		if prev, had := before[perm]; had && prev == scope {
			continue
		}
		if mine, ok := actor.Can(perm); !ok || !mine.Covers(rbac.Scope(scope)) {
			verr.WithField(perm, "あなた自身がこの権限（この範囲）を持っていません。")
		}
	}
	for perm, prev := range before {
		if scope, kept := next[perm]; kept && scope == prev {
			continue
		}
		if mine, ok := actor.Can(perm); !ok || !mine.Covers(rbac.Scope(prev)) {
			verr.WithField(perm, "あなた自身が持っていない権限は、役割から外したり狭めたりできません。")
		}
	}
	if len(verr.Fields) > 0 {
		return verr
	}
	return nil
}
