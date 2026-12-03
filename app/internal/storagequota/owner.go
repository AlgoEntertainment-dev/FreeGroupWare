package storagequota

// 持ち主の行を完全に消すときの、置いたファイルの記録の扱い（ごみ箱の完全削除・会社のデータの全消去）。
//
//   - FileRecords: 種類とファイル ID で記録を探す（保存名の書き方の違いは、呼ぶ側がならして選ぶ）
//   - Handover: 持ち主の行を完全に消したが、同じファイルを別の行（過去の版から戻した共有資料の版など）がまだ使っているときに、
//     記録の持ち主をその行へ移す（最後の持ち主を完全に消したときに Purge で消す。使用量は、ファイルが残るあいだ変えない）
//   - MarkRestored: ごみ箱から戻した持ち主の、記録の消した日時（論理）を消す

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"gyomu/app/internal/store"
)

// FileRecord は、置いたファイルの記録 1 つ。
type FileRecord struct {
	Tenant     string
	FileID     string
	Category   string
	StoredName string
	Key        string
	Size       int64
	Owner      Owner
	Purged     bool
}

// FileRecords は、種類 category で、ファイル ID が fileIDs のどれかの記録を返す（完全に消したものは withPurged のときだけ。
// 完全に消していないものを先に）。
func FileRecords(ctx context.Context, q store.Queryer, category string, withPurged bool, fileIDs ...string) ([]FileRecord, error) {
	ids := make([]any, 0, len(fileIDs))
	seen := map[string]bool{}
	for _, id := range fileIDs {
		if id != "" && !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return nil, nil
	}
	query := `SELECT tenant_id, file_id, category, stored_name, storage_key, size_bytes, owner_kind, owner_id, purged_at IS NOT NULL
        FROM stored_file WHERE category = ? AND file_id IN (?` + strings.Repeat(", ?", len(ids)-1) + `)`
	if !withPurged {
		query += ` AND purged_at IS NULL`
	}
	rows, err := q.QueryContext(ctx, query+` ORDER BY purged_at IS NOT NULL, tenant_id, file_id`, append([]any{category}, ids...)...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []FileRecord
	for rows.Next() {
		var r FileRecord
		if err := rows.Scan(&r.Tenant, &r.FileID, &r.Category, &r.StoredName, &r.Key, &r.Size, &r.Owner.Kind, &r.Owner.ID, &r.Purged); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// Handover は、記録 rec の持ち主を to に移す（同じトランザクション tx）。deletedAt は新しい持ち主を消した（論理）日時で、
// 空なら使っているもの。完全に消した記録は移さない。
func Handover(ctx context.Context, tx *sql.Tx, rec FileRecord, to Owner, deletedAt string) error {
	if to.Kind == "" || to.ID <= 0 {
		return errors.New("記録の新しい持ち主が正しくありません")
	}
	var del any
	if deletedAt != "" {
		del = deletedAt
	}
	_, err := tx.ExecContext(ctx, `UPDATE stored_file SET owner_kind = ?, owner_id = ?, deleted_at = ?
        WHERE tenant_id = ? AND file_id = ? AND purged_at IS NULL`, to.Kind, to.ID, del, rec.Tenant, rec.FileID)
	return err
}

// MarkRestored は、ごみ箱から戻した持ち主の記録の、消した日時（論理）を消す（MarkDeleted の逆。実体と使用量はそのまま）。
func MarkRestored(ctx context.Context, q store.Queryer, owner Owner) error {
	_, err := q.ExecContext(ctx, `UPDATE stored_file SET deleted_at = NULL WHERE owner_kind = ? AND owner_id = ? AND purged_at IS NULL`,
		owner.Kind, owner.ID)
	return err
}
