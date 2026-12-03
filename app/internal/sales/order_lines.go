package sales

import (
	"context"
	"database/sql"
)

// ReplaceOrderLines は受注明細を保存し直す。
//
// 既存の明細は ID を保ったまま更新する。納品明細が受注明細を参照している
// （外部キー）ため、削除して作り直すと参照が壊れる。
//   - ID のある明細      … その場で更新（納品済み数量は保持）
//   - ID の無い明細      … 追加
//   - 画面から消えた明細 … 納品に使われていなければ削除、使われていれば拒否
//
// 納品済みの数量より少なくしようとすると、DB のトリガが拒否する。
func ReplaceOrderLines(ctx context.Context, tx *sql.Tx, orderID int64, lines []DocLine) error {
	existing := map[int64]bool{}
	rows, err := tx.QueryContext(ctx, `SELECT id FROM order_line WHERE order_id = ?`, orderID)
	if err != nil {
		return err
	}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return err
		}
		existing[id] = true
	}
	_ = rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}

	keep := map[int64]bool{}
	for _, l := range lines {
		if l.ID == 0 {
			continue
		}
		if !existing[l.ID] {
			return invalid(map[string]string{"lines": "明細が見つかりません。画面を再読み込みしてください。"})
		}
		keep[l.ID] = true
	}

	// 消された明細
	for id := range existing {
		if keep[id] {
			continue
		}
		var refs int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM delivery_line WHERE order_line_id = ?`, id).Scan(&refs); err != nil {
			return err
		}
		if refs > 0 {
			return stateError(CodeHasDeliveries, "納品に使われた明細は削除できません。",
				"数量を変える場合は、納品済みの数量以上にしてください。")
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM order_line WHERE id = ?`, id); err != nil {
			return err
		}
	}

	// 行番号の付け直しで一意制約（order_id, line_no）がぶつからないよう、いったん負の番号へ退避する
	if _, err := tx.ExecContext(ctx, `UPDATE order_line SET line_no = -line_no - 100000 WHERE order_id = ?`, orderID); err != nil {
		return err
	}
	for _, l := range lines {
		if l.ID != 0 {
			// 取り消していない納品に使われた明細の単価・税率は変えない（納品・請求書はそれぞれ金額を控えているため、
			// 受注の合計だけが食い違ってしまう。全体の模擬試験で発見）。品名・数量（納品済みより多く）は、これまでどおり変えられる
			curPrice, curRate := l.UnitPrice, l.TaxRate
			var refs int
			if err := tx.QueryRowContext(ctx, `
                SELECT ol.unit_price, ol.tax_rate,
                       (SELECT COUNT(*) FROM delivery_line dl JOIN delivery d ON d.id = dl.delivery_id
                         WHERE dl.order_line_id = ol.id AND d.status <> 'cancelled')
                FROM order_line ol WHERE ol.id = ? AND ol.order_id = ?`, l.ID, orderID).Scan(&curPrice, &curRate, &refs); err != nil {
				return err
			}
			if refs > 0 && (curPrice != l.UnitPrice || curRate != l.TaxRate) {
				return stateError(CodeHasDeliveries, "「"+l.ItemName+"」は納品に使われているため、単価・税率は変えられません。",
					"直すときは、その納品を取り消してから変えてください（請求書に含まれていれば、先に請求書を取り消します）。")
			}
			if _, err := tx.ExecContext(ctx, `
                UPDATE order_line SET line_no = ?, item_name = ?, spec = ?, quantity_milli = ?, unit = ?,
                    unit_price = ?, tax_rate = ?, amount = ?, note = ?
                WHERE id = ? AND order_id = ?`,
				l.LineNo, l.ItemName, l.Spec, l.QuantityMilli, l.Unit, l.UnitPrice, l.TaxRate, l.Amount, l.Note,
				l.ID, orderID); err != nil {
				if IsStateCode(translateDBError(err), CodeOverDelivery) {
					return stateError(CodeOverDelivery, "「"+l.ItemName+"」は、納品済みの数量より少なくできません。",
						"納品を取り消してから数量を減らしてください。")
				}
				return err
			}
			continue
		}
		if _, err := tx.ExecContext(ctx, `
            INSERT INTO order_line
                (order_id, line_no, source_quote_line_id, item_name, spec,
                 quantity_milli, unit, unit_price, tax_rate, amount, delivered_milli, note)
            VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 0, ?)`,
			orderID, l.LineNo, l.SourceQuoteLineID, l.ItemName, l.Spec,
			l.QuantityMilli, l.Unit, l.UnitPrice, l.TaxRate, l.Amount, l.Note); err != nil {
			return err
		}
	}
	return nil
}
