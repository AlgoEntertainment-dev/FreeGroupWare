package sales

// 返品のあとの、品物の扱い。
//
//   - **返還請求書は、それだけでは在庫を動かさない**。お金の戻し（売上の減り）と、品物の動きは別のことだから。
//     品物をどうしたかは、この記録（credit_note_stock）を作ったときに、はじめて在庫に反映する
//   - 扱いは 4 つ
//     to_stock      … 良品として在庫に戻す（入庫の記録を作る。ここだけ在庫が増える）
//     to_defective  … 不良品として別の置き場へ（使える在庫には戻さない。置き場とロットを記録に残す）
//     scrap         … 廃棄（使える在庫には戻さない）
//     none          … 在庫は動かさない（金額だけの値引き・役務〈サービス〉の取消・返金だけ・品物が返ってきていない）
//   - 在庫を動かすときは、品目・数量・置き場・ロットを確かめてから記録する
//   - 処理の番号（process_key）を持ち、同じ処理は二度行えない（DB の一意の索引でも守る）。
//     二度目の要求は、はじめの記録をそのまま返す（押し直し・通信のやり直しで在庫が二重に増えない）

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"gyomu/app/internal/audit"
	"gyomu/app/internal/store"
	"gyomu/app/internal/timeutil"
)

// 返品の品物の扱い（credit_note_stock.disposition）。
const (
	// DispositionToStock は、良品として在庫に戻す（入庫の記録を作る）
	DispositionToStock = "to_stock"
	// DispositionToDefective は、不良品として別の置き場へ（使える在庫には戻さない）
	DispositionToDefective = "to_defective"
	// DispositionScrap は廃棄（使える在庫には戻さない）
	DispositionScrap = "scrap"
	// DispositionNone は、在庫を動かさない（金額だけの値引き・役務の取消・返金だけ・品物が返ってきていない）
	DispositionNone = "none"
)

// 在庫を動かさない理由（credit_note_stock.reason_kind）。
const (
	ReasonMoneyDiscount   = "money_discount"
	ReasonServiceCancel   = "service_cancelled"
	ReasonRefundOnly      = "refund_only"
	ReasonNotReturned     = "not_returned"
	ReasonOtherNoMovement = "other"
)

// CodeStockAlreadyApplied は、同じ処理をもう一度行おうとしたこと。
const CodeStockAlreadyApplied = "stock_already_applied"

// DispositionLabel は品物の扱いの表示名。
func DispositionLabel(d string) string {
	switch d {
	case DispositionToStock:
		return "良品として在庫に戻す"
	case DispositionToDefective:
		return "不良品として別の置き場へ"
	case DispositionScrap:
		return "廃棄する"
	case DispositionNone:
		return "在庫は動かさない"
	}
	return d
}

// NoMovementReasonLabel は、在庫を動かさない理由の表示名。
func NoMovementReasonLabel(r string) string {
	switch r {
	case ReasonMoneyDiscount:
		return "金額だけの値引き（品物の動きなし）"
	case ReasonServiceCancel:
		return "役務（サービス）の取消"
	case ReasonRefundOnly:
		return "返金だけ（品物の動きなし）"
	case ReasonNotReturned:
		return "品物はまだ返ってきていない"
	case ReasonOtherNoMovement:
		return "その他"
	}
	return r
}

// CreditStock は、返品のあとの品物の扱いの記録。
type CreditStock struct {
	ID               int64  `json:"id"`
	CreditNoteID     int64  `json:"credit_note_id"`
	CreditNoteLineID *int64 `json:"credit_note_line_id"`
	Disposition      string `json:"disposition"`
	DispositionLabel string `json:"disposition_label"`
	ReasonKind       string `json:"reason_kind"`
	ReasonLabel      string `json:"reason_label"`
	ItemID           *int64 `json:"item_id"`
	ItemName         string `json:"item_name"`
	ItemCode         string `json:"item_code"`
	QuantityMilli    int64  `json:"quantity_milli"`
	QuantityText     string `json:"quantity_text"`
	Location         string `json:"location"`
	LotNo            string `json:"lot_no"`
	ProcessKey       string `json:"process_key"`
	StockMoveID      *int64 `json:"stock_move_id"`
	Note             string `json:"note"`
	CreatedAt        string `json:"created_at"`
	CreatedBy        string `json:"created_by"`
}

// CreditStockInput は、返品のあとの品物の扱いの入力。
type CreditStockInput struct {
	CreditNoteID int64
	// CreditNoteLineID は、どの明細の品物か（0 なら明細に結びつけない）
	CreditNoteLineID int64
	Disposition      string
	ReasonKind       string
	// ItemID・QuantityMilli は、在庫に戻すときの品目と数量
	ItemID        int64
	QuantityMilli int64
	// Location・LotNo は、確かめた置き場とロット
	Location string
	LotNo    string
	// MovedOn は在庫を動かす日（空なら今日）
	MovedOn string
	Note    string
	// ProcessKey は処理の番号（空なら「返還請求書 ID ＋ 明細 ID」から作る）。同じ番号の処理は 1 回だけ
	ProcessKey string
}

// CreditStockPlanLine は、返品の明細ごとの「品物をどうするか」の候補（画面に出す）。
type CreditStockPlanLine struct {
	CreditNoteLineID int64  `json:"credit_note_line_id"`
	LineNo           int    `json:"line_no"`
	ItemName         string `json:"item_name"`
	Spec             string `json:"spec"`
	QuantityMilli    int64  `json:"quantity_milli"`
	QuantityText     string `json:"quantity_text"`
	Unit             string `json:"unit"`
	// Handled は、この明細の扱いがもう決まっているか
	Handled bool         `json:"handled"`
	Record  *CreditStock `json:"record"`
	// ProcessKey は、この明細の処理の番号（画面はそのまま送り返す）
	ProcessKey string `json:"process_key"`
}

// CreditStockPlan は、返還請求書の「品物の扱い」の画面の中身。
type CreditStockPlan struct {
	CreditNoteID int64  `json:"credit_note_id"`
	CreditNo     string `json:"credit_no"`
	Kind         string `json:"kind"`
	KindLabel    string `json:"kind_label"`
	Status       string `json:"status"`
	// NeedsHandling は、品物の扱いを決める画面を出すか（返品で、まだ決めていない明細があるとき）
	NeedsHandling bool                  `json:"needs_handling"`
	Lines         []CreditStockPlanLine `json:"lines"`
	Records       []CreditStock         `json:"records"`
	Notice        string                `json:"notice"`
}

// CreditStockNotice は、画面に出す決まりの説明。
const CreditStockNotice = "返還請求書（返品・値引き）は、それだけでは在庫を動かしません。" +
	"品物が返ってきたときは、良品として在庫に戻すか、不良品として別の置き場へ移すか、廃棄するかを選んでください。" +
	"金額だけの値引き・役務（サービス）の取消・返金だけのときは「在庫は動かさない」を選びます。" +
	"不良品・廃棄は、使える在庫には戻しません（置き場とロットの記録は残ります）。"

// defaultProcessKey は、明細ごとの処理の番号（同じ明細の扱いを二度行わないための鍵）。
func defaultProcessKey(creditNoteID, lineID int64) string {
	if lineID > 0 {
		return fmt.Sprintf("credit_note:%d:line:%d", creditNoteID, lineID)
	}
	return fmt.Sprintf("credit_note:%d:whole", creditNoteID)
}

// CreditStockPlanFor は、返還請求書の「品物の扱い」の画面の中身を返す。
func (s *Service) CreditStockPlanFor(ctx context.Context, creditNoteID int64) (*CreditStockPlan, error) {
	q := s.db.Read()
	p := &CreditStockPlan{CreditNoteID: creditNoteID, Lines: []CreditStockPlanLine{}, Records: []CreditStock{},
		Notice: CreditStockNotice}
	err := q.QueryRowContext(ctx, `SELECT credit_no, kind, status FROM credit_note WHERE id = ? AND deleted_at IS NULL`,
		creditNoteID).Scan(&p.CreditNo, &p.Kind, &p.Status)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, store.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	p.KindLabel = CreditKindLabel(p.Kind)
	records, err := loadCreditStock(ctx, q, creditNoteID)
	if err != nil {
		return nil, err
	}
	p.Records = records
	byLine := map[int64]*CreditStock{}
	for i := range records {
		if records[i].CreditNoteLineID != nil {
			byLine[*records[i].CreditNoteLineID] = &records[i]
		}
	}
	lines, err := loadCreditNoteLines(ctx, q, creditNoteID)
	if err != nil {
		return nil, err
	}
	for _, l := range lines {
		pl := CreditStockPlanLine{
			CreditNoteLineID: l.ID, LineNo: l.LineNo, ItemName: l.ItemName, Spec: l.Spec,
			QuantityMilli: l.QuantityMilli, QuantityText: l.QuantityText, Unit: l.Unit,
			ProcessKey: defaultProcessKey(creditNoteID, l.ID),
		}
		if r, ok := byLine[l.ID]; ok {
			pl.Handled, pl.Record = true, r
		}
		p.Lines = append(p.Lines, pl)
		// 返品（品物が戻る種類）で、まだ決めていない明細があれば画面を出す
		if p.Kind == CreditReturn && p.Status == CreditIssued && !pl.Handled {
			p.NeedsHandling = true
		}
	}
	return p, nil
}

// ApplyCreditStock は、返品のあとの品物の扱いを決めて記録する（良品として戻すときだけ、在庫が増える）。
//
// 同じ処理の番号の記録がすでにあれば、その ID をそのまま返す（二度は行わない）。
func (s *Service) ApplyCreditStock(ctx context.Context, in CreditStockInput, actor Actor) (id int64, replay bool, err error) {
	errs := map[string]string{}
	switch in.Disposition {
	case DispositionToStock, DispositionToDefective, DispositionScrap, DispositionNone:
	default:
		errs["disposition"] = "品物をどうするかを選んでください。"
	}
	if in.Disposition == DispositionNone {
		switch in.ReasonKind {
		case ReasonMoneyDiscount, ReasonServiceCancel, ReasonRefundOnly, ReasonNotReturned, ReasonOtherNoMovement:
		default:
			errs["reason_kind"] = "在庫を動かさない理由を選んでください（金額だけの値引き・役務の取消・返金だけ など）。"
		}
	} else {
		if in.QuantityMilli <= 0 {
			errs["quantity"] = "数量を入力してください。"
		}
		if strings.TrimSpace(in.Location) == "" {
			errs["location"] = "置き場（どこへ入れたか）を入力してください。"
		}
	}
	if in.Disposition == DispositionToStock && in.ItemID <= 0 {
		errs["item_id"] = "在庫に戻す品目を選んでください。"
	}
	if in.MovedOn == "" {
		in.MovedOn = today()
	}
	if !isDate(in.MovedOn) {
		errs["moved_on"] = "日付を選んでください。"
	}
	if len(errs) > 0 {
		return 0, false, invalid(errs)
	}
	key := strings.TrimSpace(in.ProcessKey)
	if key == "" {
		key = defaultProcessKey(in.CreditNoteID, in.CreditNoteLineID)
	}

	err = s.db.Tx(ctx, func(tx *sql.Tx) error {
		// 同じ処理がすでに済んでいれば、そのまま返す（押し直し・通信のやり直し）
		var existing int64
		err := tx.QueryRowContext(ctx, `SELECT id FROM credit_note_stock WHERE process_key = ?`, key).Scan(&existing)
		if err == nil {
			id, replay = existing, true
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		var creditNo, kind, status string
		if err := tx.QueryRowContext(ctx, `SELECT credit_no, kind, status FROM credit_note WHERE id = ? AND deleted_at IS NULL`,
			in.CreditNoteID).Scan(&creditNo, &kind, &status); errors.Is(err, sql.ErrNoRows) {
			return store.ErrNotFound
		} else if err != nil {
			return err
		}
		if status != CreditIssued {
			return stateError(CodeInvalidState, "取り消した返還請求書では、品物の扱いを決められません。", "")
		}
		var lineID any
		if in.CreditNoteLineID > 0 {
			var n int
			if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM credit_note_line WHERE id = ? AND credit_note_id = ?`,
				in.CreditNoteLineID, in.CreditNoteID).Scan(&n); err != nil {
				return err
			}
			if n == 0 {
				return invalid(map[string]string{"credit_note_line_id": "返還請求書の明細が見つかりません。画面を読み込み直してください。"})
			}
			lineID = in.CreditNoteLineID
		}

		var itemID any
		var moveID any
		var itemName, unit string
		if in.ItemID > 0 {
			var cost int64
			if err := tx.QueryRowContext(ctx, `SELECT name, unit, unit_cost FROM item WHERE id = ? AND deleted_at IS NULL`,
				in.ItemID).Scan(&itemName, &unit, &cost); errors.Is(err, sql.ErrNoRows) {
				return invalid(map[string]string{"item_id": "品目が見つかりません。選び直してください。"})
			} else if err != nil {
				return err
			}
			itemID = in.ItemID
			// 良品として戻すときだけ、使える在庫を増やす（不良品・廃棄は増やさない）
			if in.Disposition == DispositionToStock {
				note := fmt.Sprintf("返品の受け入れ（返還請求書 %s）　置き場: %s", creditNo, strings.TrimSpace(in.Location))
				if lot := strings.TrimSpace(in.LotNo); lot != "" {
					note += "　ロット: " + lot
				}
				now := timeutil.NowString()
				res, err := tx.ExecContext(ctx, `
                    INSERT INTO stock_move (item_id, moved_on, kind, quantity_milli, unit_cost, amount, note, created_at, created_by)
                    VALUES (?, ?, 'receive', ?, ?, ?, ?, ?, ?)`,
					in.ItemID, in.MovedOn, in.QuantityMilli, cost, cost*in.QuantityMilli/QuantityScale, note, now, actor.UserID)
				if err != nil {
					return translateDBError(err)
				}
				mid, err := res.LastInsertId()
				if err != nil {
					return err
				}
				moveID = mid
			}
		}

		now := timeutil.NowString()
		res, err := tx.ExecContext(ctx, `
            INSERT INTO credit_note_stock
                (credit_note_id, credit_note_line_id, disposition, reason_kind, item_id, quantity_milli,
                 location, lot_no, process_key, stock_move_id, note, created_at, created_by)
            VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			in.CreditNoteID, lineID, in.Disposition, in.ReasonKind, itemID, in.QuantityMilli,
			strings.TrimSpace(in.Location), strings.TrimSpace(in.LotNo), key, moveID, strings.TrimSpace(in.Note),
			now, actor.UserID)
		if err != nil {
			if strings.Contains(err.Error(), "ux_credit_note_stock") {
				return stateError(CodeStockAlreadyApplied, "この返品の品物の扱いは、すでに記録しています。",
					"画面を読み込み直してください（同じ処理を二度は行いません）。")
			}
			return translateDBError(err)
		}
		if id, err = res.LastInsertId(); err != nil {
			return err
		}
		summary := fmt.Sprintf("返還請求書 %s の品物を「%s」で扱いました", creditNo, DispositionLabel(in.Disposition))
		if in.Disposition == DispositionNone {
			summary += "（" + NoMovementReasonLabel(in.ReasonKind) + "）"
		} else {
			summary += fmt.Sprintf("（%s %s%s・置き場 %s）", itemName, FormatQuantity(in.QuantityMilli), unit, in.Location)
		}
		return audit.Write(ctx, tx, actor.entry(audit.ActionCreate, "credit_note_stock", id, summary,
			map[string]any{"credit_note_id": in.CreditNoteID, "disposition": in.Disposition, "reason_kind": in.ReasonKind,
				"item_id": in.ItemID, "quantity_milli": in.QuantityMilli, "location": in.Location, "lot_no": in.LotNo,
				"process_key": key, "stock_move_id": moveID}))
	})
	return id, replay, err
}

// loadCreditStock は、返還請求書の品物の扱いの記録を読む。
func loadCreditStock(ctx context.Context, q store.Queryer, creditNoteID int64) ([]CreditStock, error) {
	rows, err := q.QueryContext(ctx, `
        SELECT cs.id, cs.credit_note_id, cs.credit_note_line_id, cs.disposition, cs.reason_kind, cs.item_id,
               COALESCE(it.name, ''), COALESCE(it.code, ''), cs.quantity_milli, cs.location, cs.lot_no,
               cs.process_key, cs.stock_move_id, cs.note, cs.created_at, COALESCE(u.display_name, '')
        FROM credit_note_stock cs
        LEFT JOIN item it ON it.id = cs.item_id
        LEFT JOIN app_user u ON u.id = cs.created_by
        WHERE cs.credit_note_id = ? ORDER BY cs.id`, creditNoteID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []CreditStock{}
	for rows.Next() {
		var c CreditStock
		if err := rows.Scan(&c.ID, &c.CreditNoteID, &c.CreditNoteLineID, &c.Disposition, &c.ReasonKind, &c.ItemID,
			&c.ItemName, &c.ItemCode, &c.QuantityMilli, &c.Location, &c.LotNo, &c.ProcessKey, &c.StockMoveID,
			&c.Note, &c.CreatedAt, &c.CreatedBy); err != nil {
			return nil, err
		}
		c.DispositionLabel = DispositionLabel(c.Disposition)
		if c.ReasonKind != "" {
			c.ReasonLabel = NoMovementReasonLabel(c.ReasonKind)
		}
		c.QuantityText = FormatQuantity(c.QuantityMilli)
		out = append(out, c)
	}
	return out, rows.Err()
}
