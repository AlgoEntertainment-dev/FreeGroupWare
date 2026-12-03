package purchase

// 検収したときに、その案件のぶんを引当で取り置く（2026-09-26 の持ち主の指示）。
//
// **原価はここで動かさない。**在庫品の原価は、これまでどおり案件へ出したとき 1 回だけ入る。
// ここでするのは「この入荷は、どの案件のために買ったものか」を在庫の側にも残すこと。
//
//	発注・仕入の明細で案件を選んだ在庫品 → 検収したときに、その量を案件へ引当てる
//	検収を取り消した → その引当を外す（使ってしまっているぶんは外さない）
//
// **二度作らない。**同じ入荷明細から作った引当があれば、作らずに終わる
// （`stock_allocation.source_type = 'goods_receipt_line'` と `source_id` で見る）。
//
// 引当は**あとから人が外せる**（在庫の画面の「引当を外す」）。こちらから勝手に戻さない。

import (
	"context"
	"database/sql"
)

// allocSourceReceiptLine は、入荷の明細から作った引当の印。
const allocSourceReceiptLine = "goods_receipt_line"

// reserveForProject は、検収した在庫品を案件へ引当てる。
//
// 案件の付いていない行・在庫を通さない行では、何もしない。
func reserveForProject(ctx context.Context, tx *sql.Tx, receiptLineID, poLineID, qtyMilli int64,
	itemID *int64, note string, actorUserID int64, now string) error {

	if itemID == nil || *itemID == 0 || qtyMilli <= 0 {
		return nil
	}
	var projectID sql.NullInt64
	switch err := tx.QueryRowContext(ctx,
		`SELECT project_id FROM purchase_order_line WHERE id = ?`, poLineID).Scan(&projectID); {
	case isNoRows(err):
		return nil
	case err != nil:
		return err
	}
	if !projectID.Valid {
		return nil
	}
	// すでに同じ入荷明細から作った引当があれば、作らない
	var n int
	if err := tx.QueryRowContext(ctx, `
        SELECT COUNT(*) FROM stock_allocation
         WHERE source_type = ? AND source_id = ?`, allocSourceReceiptLine, receiptLineID).Scan(&n); err != nil {
		return err
	}
	if n > 0 {
		return nil
	}
	_, err := tx.ExecContext(ctx, `
        INSERT INTO stock_allocation (item_id, project_id, quantity_milli, note,
                                      source_type, source_id, created_at, created_by, updated_at)
        VALUES (?,?,?,?,?,?,?,?,?)`,
		*itemID, projectID.Int64, qtyMilli, note, allocSourceReceiptLine, receiptLineID,
		now, actorUserID, now)
	return err
}

// releaseProjectReserve は、検収を取り消したときに引当を外す。
//
// **使ってしまったぶんは外さない。**すでに案件へ出しているなら、その記録は残す
// （出庫の取消は在庫の画面から行う）。
func releaseProjectReserve(ctx context.Context, tx *sql.Tx, receiptLineID int64,
	actorUserID int64, now string) error {

	_, err := tx.ExecContext(ctx, `
        UPDATE stock_allocation
           SET status = 'released', released_at = ?, released_by = ?, updated_at = ?, version = version + 1
         WHERE source_type = ? AND source_id = ? AND status = 'active' AND used_milli = 0`,
		now, actorUserID, now, allocSourceReceiptLine, receiptLineID)
	return err
}
