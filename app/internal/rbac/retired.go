package rbac

import (
	"context"
	"database/sql"
)

// PruneUnknownPermissions は、コードに定義の無くなった権限（前の版の AI・自社の台帳・クラウド連携など）を、
// 役割の権限（role_permission）と人ごとの権限（user_permission）から外す。外した行の数を返す。
//
// マイグレーションが作った役割には、この版で無くした機能の権限の行が残る。残したままだと、役割の画面で
// 権限を保存し直したときに「この権限は存在しません」で断られる（画面は読んだ権限をそのまま送り返すため）。
// どれも、この版では何も許さない権限なので、外しても、できることは変わらない。
func PruneUnknownPermissions(ctx context.Context, tx *sql.Tx) (int64, error) {
	var removed int64
	for _, table := range []string{"role_permission", "user_permission"} {
		perms, err := distinctPermissions(ctx, tx, table)
		if err != nil {
			return removed, err
		}
		for _, p := range perms {
			if IsKnownPermission(p) {
				continue
			}
			res, err := tx.ExecContext(ctx, `DELETE FROM `+table+` WHERE permission = ?`, p)
			if err != nil {
				return removed, err
			}
			n, _ := res.RowsAffected()
			removed += n
		}
	}
	return removed, nil
}

// distinctPermissions は、表にある権限の名前を読み切って返す（1 本の接続のトランザクションの中でも、次の問い合わせの前に読み終える）。
func distinctPermissions(ctx context.Context, tx *sql.Tx, table string) ([]string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT DISTINCT permission FROM `+table)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}
