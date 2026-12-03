package rbac

// 人ごとの使える機能の保存と、実際の権限の作り直し。
//
// 権限の判定は、役割の設定を引き継ぐ人も、個別に設定した人も、同じ v_user_permission を読む（LoadPrincipal）。
// 個別に設定した人の行（user_permission）は、選んだ権限・要る閲覧・基本の権限を、役割から決めた範囲つきで持つ。
// 役割や役割の権限が変わったら、ここで作り直す（範囲がいつも役割の範囲の中に収まるように）。

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"gyomu/app/internal/store"
)

// 使える機能の決め方（app_user.access_mode）。
const (
	// AccessRole は「役割の設定を引き継ぐ」（既定）。
	AccessRole = "role"
	// AccessIndividual は「この人だけ個別に設定する」。
	AccessIndividual = "individual"
)

// AccessSetting は、ユーザーの使える機能の設定。
type AccessSetting struct {
	Mode string
	// Chosen は、個別に設定した人の、管理者が選んだ権限と要る閲覧（基本の権限は含まない）。
	Chosen map[string]Source
}

// LoadAccess は、ユーザーの使える機能の設定を読む。
func LoadAccess(ctx context.Context, q store.Queryer, userID int64) (AccessSetting, error) {
	st := AccessSetting{Chosen: map[string]Source{}}
	err := q.QueryRowContext(ctx,
		`SELECT access_mode FROM app_user WHERE id = ? AND deleted_at IS NULL`, userID).Scan(&st.Mode)
	if errors.Is(err, sql.ErrNoRows) {
		return st, store.ErrNotFound
	}
	if err != nil {
		return st, fmt.Errorf("使える機能の設定を読めません: %w", err)
	}
	rows, err := q.QueryContext(ctx,
		`SELECT permission, source FROM user_permission WHERE user_id = ? AND source <> 'basic'`, userID)
	if err != nil {
		return st, fmt.Errorf("使える機能の設定を読めません: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var perm, src string
		if err := rows.Scan(&perm, &src); err != nil {
			return st, err
		}
		st.Chosen[perm] = Source(src)
	}
	return st, rows.Err()
}

// RolePermissions は、ユーザーの役割の権限（範囲つき。複数の役割を持つときは広い範囲）を読む。
func RolePermissions(ctx context.Context, q store.Queryer, userID int64) (map[string]Scope, error) {
	return scopedPermissions(ctx, q, `
        SELECT rp.permission, rp.scope
        FROM user_role ur
        JOIN role r ON r.id = ur.role_id AND r.deleted_at IS NULL
        JOIN role_permission rp ON rp.role_id = r.id
        WHERE ur.user_id = ?`, userID)
}

// EffectivePermissions は、ユーザーの実際の権限（範囲つき）を読む。権限の判定と同じ v_user_permission を使う。
func EffectivePermissions(ctx context.Context, q store.Queryer, userID int64) (map[string]Scope, error) {
	return scopedPermissions(ctx, q, `SELECT permission, scope FROM v_user_permission WHERE user_id = ?`, userID)
}

func scopedPermissions(ctx context.Context, q store.Queryer, query string, args ...any) (map[string]Scope, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("権限を読み込めません: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := map[string]Scope{}
	for rows.Next() {
		var perm string
		var scope Scope
		if err := rows.Scan(&perm, &scope); err != nil {
			return nil, err
		}
		if cur, ok := out[perm]; !ok || scope.rank() > cur.rank() {
			out[perm] = scope
		}
	}
	return out, rows.Err()
}

// SaveIndividual は、「この人だけ個別に設定する」の選択を保存し、実際の権限を作る。
// 呼ぶ側のトランザクションの中で使う（検証・操作の記録と一緒に確定する）。
func SaveIndividual(ctx context.Context, q store.Queryer, userID int64, chosen map[string]Source) error {
	if _, err := q.ExecContext(ctx, `UPDATE app_user SET access_mode = ? WHERE id = ?`, AccessIndividual, userID); err != nil {
		return err
	}
	if _, err := q.ExecContext(ctx, `DELETE FROM user_permission WHERE user_id = ?`, userID); err != nil {
		return err
	}
	for perm, src := range chosen {
		// 範囲は RefreshIndividual で役割から決め直す（ここでは仮に「自分のみ」）
		if _, err := q.ExecContext(ctx,
			`INSERT INTO user_permission (user_id, permission, scope, source) VALUES (?, ?, 'self', ?)`,
			userID, perm, string(src)); err != nil {
			return err
		}
	}
	return RefreshIndividual(ctx, q, userID)
}

// SetRoleMode は、「役割の設定を引き継ぐ」に戻す（個別の選択は消す。データは消さない）。
func SetRoleMode(ctx context.Context, q store.Queryer, userID int64) error {
	if _, err := q.ExecContext(ctx, `UPDATE app_user SET access_mode = ? WHERE id = ?`, AccessRole, userID); err != nil {
		return err
	}
	_, err := q.ExecContext(ctx, `DELETE FROM user_permission WHERE user_id = ?`, userID)
	return err
}

// RefreshIndividual は、個別に設定した人の実際の権限を、いまの役割から作り直す。
//
// 役割・役割の権限が変わったとき、起動したとき（新しい版で基本の権限が増えたとき）に呼ぶ。役割を引き継ぐ人には何もしない。
// 範囲は DeriveScopes で役割から決める（個人の設定で広げない）。
func RefreshIndividual(ctx context.Context, q store.Queryer, userID int64) error {
	st, err := LoadAccess(ctx, q, userID)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if st.Mode != AccessIndividual {
		return nil
	}
	role, err := RolePermissions(ctx, q, userID)
	if err != nil {
		return err
	}
	scopes := DeriveScopes(role, st.Chosen)
	if _, err := q.ExecContext(ctx, `DELETE FROM user_permission WHERE user_id = ?`, userID); err != nil {
		return err
	}
	for perm, scope := range scopes {
		src := SourceBasic
		if s, ok := st.Chosen[perm]; ok {
			src = s
		}
		if _, err := q.ExecContext(ctx,
			`INSERT INTO user_permission (user_id, permission, scope, source) VALUES (?, ?, ?, ?)`,
			userID, perm, string(scope), string(src)); err != nil {
			return err
		}
	}
	return nil
}

// RefreshIndividualByRole は、その役割を持つ「個別に設定した人」を作り直す（役割の権限を変えたとき）。
func RefreshIndividualByRole(ctx context.Context, q store.Queryer, roleID int64) error {
	ids, err := individualUserIDs(ctx, q, `
        SELECT DISTINCT u.id FROM app_user u
        JOIN user_role ur ON ur.user_id = u.id
        WHERE ur.role_id = ? AND u.access_mode = 'individual' AND u.deleted_at IS NULL`, roleID)
	if err != nil {
		return err
	}
	for _, id := range ids {
		if err := RefreshIndividual(ctx, q, id); err != nil {
			return err
		}
	}
	return nil
}

// RefreshAllIndividual は、「個別に設定した人」をすべて作り直す（起動したとき）。
func RefreshAllIndividual(ctx context.Context, db *store.DB) error {
	return db.Tx(ctx, func(tx *sql.Tx) error {
		ids, err := individualUserIDs(ctx, tx,
			`SELECT id FROM app_user WHERE access_mode = 'individual' AND deleted_at IS NULL`)
		if err != nil {
			return err
		}
		for _, id := range ids {
			if err := RefreshIndividual(ctx, tx, id); err != nil {
				return err
			}
		}
		return nil
	})
}

// individualUserIDs は利用者 ID を読み切って返す（1 本の接続で動くトランザクションの中でも、次の問い合わせの前に読み終える）。
func individualUserIDs(ctx context.Context, q store.Queryer, query string, args ...any) ([]int64, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}
