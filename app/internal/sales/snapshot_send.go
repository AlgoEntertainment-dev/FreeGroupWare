package sales

// 発行した帳票を社外へ送るときに読む口。
//
// 帳票そのものは変えない。送った「版」を記録に残せるように、固定した写しの中身の SHA-256 を返すだけ。
// PDF は、いままでどおり Snapshot.PrintDocument から作る（画面・再ダウンロードと同じ 1 つの入口）。

import (
	"context"
	"database/sql"
	"errors"

	"gyomu/app/internal/store"
)

// SnapshotHash は、発行した帳票の固定した写しの中身の SHA-256 を返す（写しが無ければ空）。
//
// 社外へ送った帳票の版を記録に残すために使う。中身の確かめ（写しが壊れていないか）は LoadSnapshot が行う。
func SnapshotHash(ctx context.Context, q store.Queryer, docType string, docID int64) (string, error) {
	var sum string
	err := q.QueryRowContext(ctx,
		`SELECT payload_sha256 FROM sales_document_snapshot WHERE doc_type = ? AND doc_id = ?`,
		docType, docID).Scan(&sum)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return sum, nil
}
