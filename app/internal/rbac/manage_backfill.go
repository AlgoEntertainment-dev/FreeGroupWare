package rbac

// いまいる「個別に設定した人」に、ユーザーの管理の範囲を引き継ぐ。
//
// これまで、個別に任せた「ユーザーの管理」には範囲が無かった（役割から推し量ると「自分のみ」になるため、
// 変更・削除・パスワードの再設定では範囲を当てていなかった）。全員を「全社」にすると、これまで扱えなかった人まで
// 全社を扱えるようになってしまうので、次のように決める。
//
//	1. 管理者の役割の人・役割の設定を引き継ぐ人 … 行を作らない（いつも全社／役割の範囲）
//	2. 役割に「ユーザー」の権限がある人 … その役割の範囲をそのまま持たせる（全社・自部署・自部署と配下）。
//	   これまで一覧で見えていた範囲と同じなので、確かめは要らない
//	3. それ以外（役割に「ユーザー」の権限が無い人）… これまで一覧では自分しか見えていなかった。
//	   操作履歴から、実際に操作してきた相手を調べ、その人たちだけを「指定利用者」として提案し、
//	   needs_confirm = 1（管理者が画面で確かめるまで、その狭い範囲で動く）
//
// 起動のたびに呼べる（行のある人には手を触れない）。

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"strings"

	"gyomu/app/internal/store"
)

// backfillActions は、「ユーザーの管理をしてきた」と見なす操作履歴の種類。
var backfillActions = []string{"create", "update", "delete", "password_reset", "access_update", "user_activate", "user_deactivate"}

// BackfillManageScopes は、範囲を持っていない「個別に設定した人」に範囲を作る。作った件数を返す。
func BackfillManageScopes(ctx context.Context, db *store.DB) (int, error) {
	n := 0
	err := db.Tx(ctx, func(tx *sql.Tx) error {
		ids, err := individualUserIDs(ctx, tx, `
            SELECT u.id FROM app_user u
            WHERE u.deleted_at IS NULL AND u.access_mode = 'individual'
              AND NOT EXISTS (SELECT 1 FROM user_manage_scope m WHERE m.user_id = u.id)
              AND EXISTS (SELECT 1 FROM user_permission up WHERE up.user_id = u.id AND up.permission IN (`+placeholders(len(UserManagePermissions))+`))
              AND NOT EXISTS (
                    SELECT 1 FROM user_role ur JOIN role r ON r.id = ur.role_id AND r.deleted_at IS NULL
                    WHERE ur.user_id = u.id AND r.code = ?)
            ORDER BY u.id`, append(anySlice(UserManagePermissions), RoleCodeAdmin)...)
		if err != nil {
			return err
		}
		for _, id := range ids {
			m, err := proposeManageScope(ctx, tx, id)
			if err != nil {
				return err
			}
			if err := SaveManageScope(ctx, tx, id, m, m.GrantedBy); err != nil {
				return err
			}
			n++
		}
		return nil
	})
	return n, err
}

// proposeManageScope は、1 人分の引き継ぎの案を作る。
func proposeManageScope(ctx context.Context, q store.Queryer, userID int64) (ManageScope, error) {
	role, err := RolePermissions(ctx, q, userID)
	if err != nil {
		return ManageScope{}, err
	}
	var best Scope
	for _, perm := range UserManagePermissions {
		if s, ok := role[perm]; ok && s.rank() > best.rank() {
			best = s
		}
	}
	by, err := lastAccessGranter(ctx, q, userID)
	if err != nil {
		return ManageScope{}, err
	}
	m := ManageScope{Source: ManageSourceIndividual, GrantedBy: by}

	switch best {
	case ScopeAll, ScopeDepartmentTree, ScopeDepartment:
		switch best {
		case ScopeAll:
			m.Kind = ManageAll
		case ScopeDepartmentTree:
			m.Kind = ManageOwnDeptTree
		default:
			m.Kind = ManageOwnDept
		}
		m.Note = fmt.Sprintf("役割の「ユーザー」の権限の範囲（%s）を、そのまま引き継ぎました。これまで一覧で見えていた範囲と同じです。", best.Label())
		return m, nil
	}

	// 役割に「ユーザー」の権限が無い人。これまで一覧では自分しか見えていなかったため、
	// 実際に操作してきた相手だけを提案し、管理者の確かめを待つ
	targets, err := pastManagedUsers(ctx, q, userID)
	if err != nil {
		return ManageScope{}, err
	}
	m.Kind = ManageUsers
	m.UserIDs = targets
	m.NeedsConfirm = true
	if len(targets) == 0 {
		m.Note = "これまで、この人がほかの利用者を操作した記録はありません（一覧でも自分しか見えていませんでした）。" +
			"いまは自分だけを扱えます。だれを任せるかを決めてください。"
		return m, nil
	}
	depts, err := departmentsOfUsers(ctx, q, targets)
	if err != nil {
		return ManageScope{}, err
	}
	m.Note = fmt.Sprintf("これまでに操作した記録のある %d 人だけを、そのまま扱えるようにしました（操作履歴から）。", len(targets))
	if len(depts) > 0 {
		m.Note += fmt.Sprintf("その %d 人は %d 部署に所属しています。部署ごと任せるなら「指定部署」を選び直してください。", len(targets), len(depts))
	}
	return m, nil
}

// lastAccessGranter は、その人の「使える機能」を最後に変えた人（分からなければ nil）。
func lastAccessGranter(ctx context.Context, q store.Queryer, userID int64) (*int64, error) {
	var by sql.NullInt64
	err := q.QueryRowContext(ctx, `
        SELECT actor_user_id FROM audit_log
        WHERE target_type = 'app_user' AND target_id = ? AND action = 'access_update'
        ORDER BY occurred_at DESC, id DESC LIMIT 1`, userID).Scan(&by)
	if err != nil || !by.Valid {
		return nil, nil //nolint:nilerr // 分からなければ「不明」として引き継ぐ（引き継ぎ自体は止めない）
	}
	v := by.Int64
	return &v, nil
}

// pastManagedUsers は、その人が操作履歴のうえで実際に扱ってきた利用者（いまも居る人だけ）。
func pastManagedUsers(ctx context.Context, q store.Queryer, userID int64) ([]int64, error) {
	args := append([]any{userID, userID}, anySlice(backfillActions)...)
	rows, err := q.QueryContext(ctx, `
        SELECT DISTINCT a.target_id FROM audit_log a
        JOIN app_user t ON t.id = a.target_id AND t.deleted_at IS NULL
        WHERE a.actor_user_id = ? AND a.target_type = 'app_user' AND a.target_id IS NOT NULL
          AND a.target_id <> ? AND a.action IN (`+placeholders(len(backfillActions))+`)
        ORDER BY a.target_id`, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// departmentsOfUsers は、利用者の所属部署（決まっていない人は数えない）。
func departmentsOfUsers(ctx context.Context, q store.Queryer, userIDs []int64) ([]int64, error) {
	seen := map[int64]bool{}
	var out []int64
	for _, id := range userIDs {
		dept, err := userDepartment(ctx, q, id)
		if err != nil {
			return nil, err
		}
		if dept != nil && !seen[*dept] {
			seen[*dept] = true
			out = append(out, *dept)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out, nil
}

func placeholders(n int) string {
	if n <= 0 {
		return "NULL"
	}
	return strings.TrimSuffix(strings.Repeat("?,", n), ",")
}

func anySlice(list []string) []any {
	out := make([]any, 0, len(list))
	for _, s := range list {
		out = append(out, s)
	}
	return out
}
