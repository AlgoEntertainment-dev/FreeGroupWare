package purchase

// 入荷・検収。
//
// **届いた量（received）と、受け取ってよい量（accepted）は別。**
// 不良・員数違いを引いた accepted だけが、在庫と仕入に載る。
//
// **在庫は二重に動かさない。**検収 1 行につき stock_move は 1 行だけで、
// (source_type='goods_receipt_line', source_id=行の id) の一意で守る。
// やり直しても 2 回入らない。取り消すときは「逆の記録」を足す
// （stock_move は追記専用で、消せないため）。

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"gyomu/app/internal/audit"
	"gyomu/app/internal/biz"
	"gyomu/app/internal/numbering"
	"gyomu/app/internal/sales"
	"gyomu/app/internal/store"
)

// 入荷の状態。
const (
	GRdraft     = "draft"
	GRconfirmed = "confirmed"
	GRcancelled = "cancelled"
)

var grStatusLabels = map[string]string{
	GRdraft: "入力中", GRconfirmed: "検収済み", GRcancelled: "取消",
}

// ReceiptStatusLabel は入荷の状態の表示名。
func ReceiptStatusLabel(s string) string {
	if v, ok := grStatusLabels[s]; ok {
		return v
	}
	return s
}

// 在庫の増減の出どころ（stock_move.source_type）。
const (
	sourceReceiptLine       = "goods_receipt_line"
	sourceReceiptLineCancel = "goods_receipt_line_cancel"
)

// Receipt は入荷 1 件。
type Receipt struct {
	ID              int64         `json:"id"`
	ReceiptNo       string        `json:"receipt_no"`
	PurchaseOrderID int64         `json:"purchase_order_id"`
	OrderNo         string        `json:"order_no"`
	SupplierID      int64         `json:"supplier_id"`
	SupplierName    string        `json:"supplier_name"`
	ReceivedOn      string        `json:"received_on"`
	Status          string        `json:"status"`
	StatusLabel     string        `json:"status_label"`
	InspectedBy     *int64        `json:"inspected_by"`
	InspectorName   string        `json:"inspector_name"`
	InspectedAt     *string       `json:"inspected_at"`
	Note            string        `json:"note"`
	CancelledAt     *string       `json:"cancelled_at"`
	CancelReason    string        `json:"cancel_reason"`
	Version         int           `json:"version"`
	Lines           []ReceiptLine `json:"lines,omitempty"`
	// PurchaseID は、この入荷から起票した仕入（あれば）
	PurchaseID int64  `json:"purchase_id"`
	PurchaseNo string `json:"purchase_no"`
}

// ReceiptLine は入荷の明細。
type ReceiptLine struct {
	ID                  int64  `json:"id"`
	PurchaseOrderLineID int64  `json:"purchase_order_line_id"`
	LineNo              int    `json:"line_no"`
	ItemID              *int64 `json:"item_id"`
	ItemName            string `json:"item_name"`
	Spec                string `json:"spec"`
	Unit                string `json:"unit"`
	UnitPrice           int64  `json:"unit_price"`
	TaxRate             int    `json:"tax_rate"`
	// OrderedMilli は発注した量、AlreadyMilli はこの入荷より前に検収した量
	OrderedMilli  int64  `json:"ordered_milli"`
	AlreadyMilli  int64  `json:"already_milli"`
	ReceivedMilli int64  `json:"received_milli"`
	AcceptedMilli int64  `json:"accepted_milli"`
	RejectReason  string `json:"reject_reason"`
	Note          string `json:"note"`
}

// ReceiptInput は入荷の入力。
type ReceiptInput struct {
	PurchaseOrderID int64              `json:"purchase_order_id"`
	ReceivedOn      string             `json:"received_on"`
	Note            string             `json:"note"`
	Lines           []ReceiptLineInput `json:"lines"`
	Version         int                `json:"version"`
}

// ReceiptLineInput は入荷明細の入力。
type ReceiptLineInput struct {
	PurchaseOrderLineID int64  `json:"purchase_order_line_id"`
	ReceivedMilli       int64  `json:"received_milli"`
	AcceptedMilli       int64  `json:"accepted_milli"`
	RejectReason        string `json:"reject_reason"`
	Note                string `json:"note"`
}

// ListReceipts は入荷の一覧。
func (s *Service) ListReceipts(ctx context.Context, f OrderFilter) ([]Receipt, error) {
	where := []string{"1=1"}
	args := []any{}
	if f.Status != "" && f.Status != "all" {
		where = append(where, "g.status = ?")
		args = append(args, f.Status)
	}
	if f.SupplierID > 0 {
		where = append(where, "g.supplier_id = ?")
		args = append(args, f.SupplierID)
	}
	if f.From != "" {
		where = append(where, "g.received_on >= ?")
		args = append(args, f.From)
	}
	if f.To != "" {
		where = append(where, "g.received_on <= ?")
		args = append(args, f.To)
	}
	if kw := strings.TrimSpace(f.Keyword); kw != "" {
		where = append(where, `(g.receipt_no LIKE ? ESCAPE '\' OR o.order_no LIKE ? ESCAPE '\' OR sp.name LIKE ? ESCAPE '\')`)
		like := "%" + escapeLike(kw) + "%"
		args = append(args, like, like, like)
	}
	limit := f.Limit
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := s.db.Read().QueryContext(ctx, `
        SELECT g.id, g.receipt_no, g.purchase_order_id, o.order_no, g.supplier_id, sp.name,
               g.received_on, g.status, g.inspected_by, COALESCE(u.login_id,''), g.inspected_at,
               g.note, g.cancelled_at, g.cancel_reason, g.version,
               COALESCE((SELECT p.id FROM purchase p WHERE p.goods_receipt_id = g.id AND p.status <> 'cancelled' LIMIT 1),0),
               COALESCE((SELECT p.purchase_no FROM purchase p WHERE p.goods_receipt_id = g.id AND p.status <> 'cancelled' LIMIT 1),'')
          FROM goods_receipt g
          JOIN purchase_order o ON o.id = g.purchase_order_id
          JOIN supplier sp ON sp.id = g.supplier_id
          LEFT JOIN app_user u ON u.id = g.inspected_by
         WHERE `+strings.Join(where, " AND ")+`
         ORDER BY g.received_on DESC, g.id DESC LIMIT ? OFFSET ?`, append(args, limit, f.Offset)...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	list := []Receipt{}
	for rows.Next() {
		r, err := scanReceipt(rows)
		if err != nil {
			return nil, err
		}
		list = append(list, r)
	}
	return list, rows.Err()
}

func scanReceipt(row scanner) (Receipt, error) {
	var r Receipt
	err := row.Scan(&r.ID, &r.ReceiptNo, &r.PurchaseOrderID, &r.OrderNo, &r.SupplierID, &r.SupplierName,
		&r.ReceivedOn, &r.Status, &r.InspectedBy, &r.InspectorName, &r.InspectedAt,
		&r.Note, &r.CancelledAt, &r.CancelReason, &r.Version, &r.PurchaseID, &r.PurchaseNo)
	r.StatusLabel = ReceiptStatusLabel(r.Status)
	return r, err
}

// GetReceipt は入荷 1 件（明細つき）。
func (s *Service) GetReceipt(ctx context.Context, id int64) (*Receipt, error) {
	row := s.db.Read().QueryRowContext(ctx, `
        SELECT g.id, g.receipt_no, g.purchase_order_id, o.order_no, g.supplier_id, sp.name,
               g.received_on, g.status, g.inspected_by, COALESCE(u.login_id,''), g.inspected_at,
               g.note, g.cancelled_at, g.cancel_reason, g.version,
               COALESCE((SELECT p.id FROM purchase p WHERE p.goods_receipt_id = g.id AND p.status <> 'cancelled' LIMIT 1),0),
               COALESCE((SELECT p.purchase_no FROM purchase p WHERE p.goods_receipt_id = g.id AND p.status <> 'cancelled' LIMIT 1),'')
          FROM goods_receipt g
          JOIN purchase_order o ON o.id = g.purchase_order_id
          JOIN supplier sp ON sp.id = g.supplier_id
          LEFT JOIN app_user u ON u.id = g.inspected_by
         WHERE g.id = ?`, id)
	r, err := scanReceipt(row)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.Read().QueryContext(ctx, `
        SELECT gl.id, gl.purchase_order_line_id, l.line_no, l.item_id, l.item_name, l.spec, l.unit,
               l.unit_price, l.tax_rate, l.quantity_milli,
               COALESCE((SELECT SUM(x.accepted_milli) FROM goods_receipt_line x
                           JOIN goods_receipt xg ON xg.id = x.goods_receipt_id
                          WHERE x.purchase_order_line_id = gl.purchase_order_line_id
                            AND xg.status = 'confirmed' AND xg.id <> gl.goods_receipt_id), 0),
               gl.received_milli, gl.accepted_milli, gl.reject_reason, gl.note
          FROM goods_receipt_line gl
          JOIN purchase_order_line l ON l.id = gl.purchase_order_line_id
         WHERE gl.goods_receipt_id = ? ORDER BY l.line_no`, id)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	r.Lines = []ReceiptLine{}
	for rows.Next() {
		var l ReceiptLine
		if err := rows.Scan(&l.ID, &l.PurchaseOrderLineID, &l.LineNo, &l.ItemID, &l.ItemName, &l.Spec,
			&l.Unit, &l.UnitPrice, &l.TaxRate, &l.OrderedMilli, &l.AlreadyMilli,
			&l.ReceivedMilli, &l.AcceptedMilli, &l.RejectReason, &l.Note); err != nil {
			return nil, err
		}
		r.Lines = append(r.Lines, l)
	}
	return &r, rows.Err()
}

// SaveReceipt は入荷を作る・直す（**入力中のときだけ**）。
func (s *Service) SaveReceipt(ctx context.Context, id int64, in ReceiptInput, actor biz.Actor) (int64, error) {
	f := map[string]string{}
	if in.PurchaseOrderID <= 0 && id == 0 {
		f["purchase_order_id"] = "どの発注の入荷かを選んでください。"
	}
	if !isDate(in.ReceivedOn) {
		f["received_on"] = "入荷日を入れてください。"
	}
	if len(f) > 0 {
		return 0, biz.Invalid(f)
	}

	var outID int64
	err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		now := s.nowStr()
		orderID := in.PurchaseOrderID
		if id > 0 {
			var status string
			var v int
			switch err := tx.QueryRowContext(ctx,
				`SELECT status, version, purchase_order_id FROM goods_receipt WHERE id = ?`, id).
				Scan(&status, &v, &orderID); {
			case isNoRows(err):
				return store.ErrNotFound
			case err != nil:
				return err
			}
			if status != GRdraft {
				return biz.State(CodeInvalidState,
					"この入荷は直せる状態ではありません（いま: "+ReceiptStatusLabel(status)+"）。",
					"検収を取り消してから直すか、新しい入荷を作ってください。")
			}
			if in.Version != 0 && in.Version != v {
				return store.ErrConflict
			}
		}

		// 発注の状態と仕入先を確かめる
		var poStatus string
		var supplierID int64
		switch err := tx.QueryRowContext(ctx,
			`SELECT status, supplier_id FROM purchase_order WHERE id = ? AND deleted_at IS NULL`, orderID).
			Scan(&poStatus, &supplierID); {
		case isNoRows(err):
			return biz.InvalidField("purchase_order_id", "その発注が見つかりません。")
		case err != nil:
			return err
		}
		if poStatus == POcancelled {
			return biz.State(CodeInvalidState, "取り消した発注には入荷を入れられません。", "")
		}
		if poStatus == POdraft || poStatus == POpending {
			return biz.State(CodeInvalidState,
				"承認が終わっていない発注には入荷を入れられません（いま: "+POStatusLabel(poStatus)+"）。",
				"先に発注の承認を済ませてください。")
		}

		lines, err := s.checkReceiptLines(ctx, tx, orderID, id, in.Lines)
		if err != nil {
			return err
		}

		if id > 0 {
			if _, err := tx.ExecContext(ctx, `
                UPDATE goods_receipt SET received_on = ?, note = ?, updated_at = ?, updated_by = ?,
                       version = version + 1 WHERE id = ?`,
				in.ReceivedOn, in.Note, now, actor.UserID, id); err != nil {
				return err
			}
			outID = id
			if _, err := tx.ExecContext(ctx, `DELETE FROM goods_receipt_line WHERE goods_receipt_id = ?`, id); err != nil {
				return err
			}
		} else {
			company := sales.LoadCompany(ctx, tx)
			no, err := numbering.NextWithRetry(ctx, tx, "goods_receipt", s.now(), company.FiscalStart)
			if err != nil {
				return err
			}
			res, err := tx.ExecContext(ctx, `
                INSERT INTO goods_receipt (receipt_no, purchase_order_id, supplier_id, received_on, status,
                        note, created_at, created_by, updated_at, updated_by)
                VALUES (?,?,?,?,'draft',?,?,?,?,?)`,
				no, orderID, supplierID, in.ReceivedOn, in.Note, now, actor.UserID, now, actor.UserID)
			if err != nil {
				return err
			}
			outID, _ = res.LastInsertId()
		}
		for _, l := range lines {
			if _, err := tx.ExecContext(ctx, `
                INSERT INTO goods_receipt_line (goods_receipt_id, purchase_order_line_id, received_milli,
                        accepted_milli, reject_reason, note)
                VALUES (?,?,?,?,?,?)`,
				outID, l.PurchaseOrderLineID, l.ReceivedMilli, l.AcceptedMilli, l.RejectReason, l.Note); err != nil {
				return err
			}
		}
		what := "登録"
		if id > 0 {
			what = "変更"
		}
		return audit.Write(ctx, tx, actor.Entry(audit.ActionUpdate, "goods_receipt", outID,
			"入荷を"+what+"しました", nil))
	})
	return outID, err
}

// checkReceiptLines は入荷明細を確かめる。
//
// **頼んだ量を超えて検収しない。**ほかの入荷で検収済みのぶんを引いた残りが上限。
func (s *Service) checkReceiptLines(ctx context.Context, tx *sql.Tx, orderID, receiptID int64,
	in []ReceiptLineInput) ([]ReceiptLineInput, error) {
	f := map[string]string{}
	out := []ReceiptLineInput{}
	for _, l := range in {
		if l.ReceivedMilli <= 0 {
			continue // 今回は届いていない行
		}
		var ordered, already int64
		var name string
		switch err := tx.QueryRowContext(ctx, `
            SELECT l.quantity_milli, l.item_name,
                   COALESCE((SELECT SUM(x.accepted_milli) FROM goods_receipt_line x
                               JOIN goods_receipt g ON g.id = x.goods_receipt_id
                              WHERE x.purchase_order_line_id = l.id AND g.status = 'confirmed'
                                AND g.id <> ?), 0)
              FROM purchase_order_line l WHERE l.id = ? AND l.purchase_order_id = ?`,
			receiptID, l.PurchaseOrderLineID, orderID).Scan(&ordered, &name, &already); {
		case isNoRows(err):
			f["lines"] = "この発注に無い明細が混ざっています。"
			continue
		case err != nil:
			return nil, err
		}
		if l.AcceptedMilli < 0 || l.AcceptedMilli > l.ReceivedMilli {
			f["lines"] = fmt.Sprintf("検収した量は、届いた量以下にしてください（%s）。", name)
			continue
		}
		if already+l.AcceptedMilli > ordered {
			f["lines"] = fmt.Sprintf("頼んだ量を超えています（%s：頼んだ %s、すでに検収 %s、今回 %s）。",
				name, milli(ordered), milli(already), milli(l.AcceptedMilli))
			continue
		}
		if l.AcceptedMilli < l.ReceivedMilli && strings.TrimSpace(l.RejectReason) == "" {
			f["lines"] = fmt.Sprintf("受け取らなかった理由を入れてください（%s）。", name)
			continue
		}
		out = append(out, l)
	}
	if len(out) == 0 && f["lines"] == "" {
		f["lines"] = "届いた明細を 1 行は入れてください。"
	}
	if len(f) > 0 {
		return nil, biz.Invalid(f)
	}
	return out, nil
}

// ConfirmReceipt は検収する。**ここで在庫が動く。**
//
// 在庫を動かすのは、品目（item_id）が入っている明細だけ。
// サービス・経費の購買は在庫を動かさない。
func (s *Service) ConfirmReceipt(ctx context.Context, id int64, actor biz.Actor) error {
	return s.db.Tx(ctx, func(tx *sql.Tx) error {
		var status, no, receivedOn string
		var orderID int64
		switch err := tx.QueryRowContext(ctx,
			`SELECT status, receipt_no, received_on, purchase_order_id FROM goods_receipt WHERE id = ?`, id).
			Scan(&status, &no, &receivedOn, &orderID); {
		case isNoRows(err):
			return store.ErrNotFound
		case err != nil:
			return err
		}
		if status == GRconfirmed {
			return biz.State(CodeAlreadyClosed, "この入荷はすでに検収済みです。", "")
		}
		if status != GRdraft {
			return biz.State(CodeInvalidState, "この入荷は検収できません（いま: "+ReceiptStatusLabel(status)+"）。", "")
		}
		// 保存のあとに他の入荷が検収されているかもしれないので、もう一度確かめる
		rows, err := tx.QueryContext(ctx, `
            SELECT gl.id, gl.purchase_order_line_id, gl.accepted_milli, l.item_id, l.unit_price, l.item_name,
                   l.quantity_milli,
                   COALESCE((SELECT SUM(x.accepted_milli) FROM goods_receipt_line x
                               JOIN goods_receipt g ON g.id = x.goods_receipt_id
                              WHERE x.purchase_order_line_id = l.id AND g.status = 'confirmed'), 0)
              FROM goods_receipt_line gl JOIN purchase_order_line l ON l.id = gl.purchase_order_line_id
             WHERE gl.goods_receipt_id = ? ORDER BY l.line_no`, id)
		if err != nil {
			return err
		}
		type todo struct {
			lineID, polID, accepted, unitPrice, ordered, already int64
			itemID                                               *int64
			name                                                 string
		}
		var work []todo
		for rows.Next() {
			var t todo
			if err := rows.Scan(&t.lineID, &t.polID, &t.accepted, &t.itemID, &t.unitPrice, &t.name,
				&t.ordered, &t.already); err != nil {
				_ = rows.Close()
				return err
			}
			work = append(work, t)
		}
		if err := rows.Close(); err != nil {
			return err
		}
		if len(work) == 0 {
			return biz.State(CodeInvalidState, "明細の無い入荷は検収できません。", "先に届いた量を入れてください。")
		}
		now := s.nowStr()
		for _, t := range work {
			if t.already+t.accepted > t.ordered {
				return biz.State(CodeOverReceive,
					fmt.Sprintf("頼んだ量を超えるため検収できません（%s：頼んだ %s、すでに検収 %s、今回 %s）。",
						t.name, milli(t.ordered), milli(t.already), milli(t.accepted)),
					"ほかの入荷で先に検収されていないか確かめてください。")
			}
			// 発注明細の検収済み量を積む
			if _, err := tx.ExecContext(ctx,
				`UPDATE purchase_order_line SET accepted_milli = accepted_milli + ? WHERE id = ?`,
				t.accepted, t.polID); err != nil {
				return err
			}
			// **在庫は品目のある行だけ、1 行につき 1 回。**
			if t.itemID == nil || t.accepted == 0 {
				continue
			}
			if err := insertStockMove(ctx, tx, stockMove{
				ItemID: *t.itemID, MovedOn: receivedOn, Kind: "receive",
				QuantityMilli: t.accepted, UnitCost: t.unitPrice,
				SourceType: sourceReceiptLine, SourceID: t.lineID,
				Note: "入荷 " + no, ActorUserID: actor.UserID, Now: now,
			}); err != nil {
				return err
			}
			// 案件のために買った在庫品は、その案件へ引当てて取り置く（**原価はここで動かさない**）
			if err := reserveForProject(ctx, tx, t.lineID, t.polID, t.accepted, t.itemID,
				"入荷 "+no+" から", actor.UserID, now); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, `
            UPDATE goods_receipt SET status = 'confirmed', inspected_by = ?, inspected_at = ?,
                   updated_at = ?, updated_by = ?, version = version + 1
             WHERE id = ? AND status = 'draft'`, actor.UserID, now, now, actor.UserID, id); err != nil {
			return err
		}
		// 全部そろったら発注を完了にする
		if err := closeOrderIfComplete(ctx, tx, orderID, now); err != nil {
			return err
		}
		return audit.Write(ctx, tx, actor.Entry(audit.ActionUpdate, "goods_receipt", id,
			"入荷 "+no+" を検収しました（在庫に入れました）", nil))
	})
}

// CancelReceipt は検収を取り消す。
//
// **在庫は「逆の記録」で戻す。**元の増減は消さない（追記専用のため）。
// すでに仕入を計上している入荷は、先に仕入を取り消してもらう。
func (s *Service) CancelReceipt(ctx context.Context, id int64, reason string, actor biz.Actor) error {
	if strings.TrimSpace(reason) == "" {
		return biz.InvalidField("reason", "取り消す理由を入れてください。")
	}
	return s.db.Tx(ctx, func(tx *sql.Tx) error {
		var status, no string
		var orderID int64
		var purchases int
		switch err := tx.QueryRowContext(ctx, `
            SELECT g.status, g.receipt_no, g.purchase_order_id,
                   (SELECT COUNT(*) FROM purchase p WHERE p.goods_receipt_id = g.id AND p.status = 'confirmed')
              FROM goods_receipt g WHERE g.id = ?`, id).Scan(&status, &no, &orderID, &purchases); {
		case isNoRows(err):
			return store.ErrNotFound
		case err != nil:
			return err
		}
		if status == GRcancelled {
			return biz.State(CodeAlreadyClosed, "この入荷はすでに取り消されています。", "")
		}
		if purchases > 0 {
			return biz.State(CodeInvalidState,
				"この入荷からは仕入を計上しています。先に仕入を取り消してください。",
				"仕入の画面で「取り消す」を押してから、もう一度この操作をしてください。")
		}
		now := s.nowStr()
		if status == GRconfirmed {
			rows, err := tx.QueryContext(ctx, `
                SELECT gl.id, gl.purchase_order_line_id, gl.accepted_milli, l.item_id, l.unit_price
                  FROM goods_receipt_line gl JOIN purchase_order_line l ON l.id = gl.purchase_order_line_id
                 WHERE gl.goods_receipt_id = ?`, id)
			if err != nil {
				return err
			}
			type back struct {
				lineID, polID, accepted, unitPrice int64
				itemID                             *int64
			}
			var work []back
			for rows.Next() {
				var b back
				if err := rows.Scan(&b.lineID, &b.polID, &b.accepted, &b.itemID, &b.unitPrice); err != nil {
					_ = rows.Close()
					return err
				}
				work = append(work, b)
			}
			if err := rows.Close(); err != nil {
				return err
			}
			for _, b := range work {
				if _, err := tx.ExecContext(ctx,
					`UPDATE purchase_order_line SET accepted_milli = MAX(accepted_milli - ?, 0) WHERE id = ?`,
					b.accepted, b.polID); err != nil {
					return err
				}
				if b.itemID == nil || b.accepted == 0 {
					continue
				}
				// 元の増減を探して、逆の記録を足す（**2 回目は一意で止まる**）
				var origID int64
				switch err := tx.QueryRowContext(ctx,
					`SELECT id FROM stock_move WHERE source_type = ? AND source_id = ?`,
					sourceReceiptLine, b.lineID).Scan(&origID); {
				case isNoRows(err):
					origID = 0
				case err != nil:
					return err
				}
				// **入れたぶんを戻せるかを先に確かめる。**
				// すでに出庫・使用してしまった分があると、手元の数量がマイナスになる。
				// DB のトリガでも止まるが、そのままだと内部の言葉が画面に出るため、ここで断る
				var onHand int64
				if err := tx.QueryRowContext(ctx,
					`SELECT COALESCE(SUM(quantity_milli), 0) FROM stock_move WHERE item_id = ?`, *b.itemID).
					Scan(&onHand); err != nil {
					return err
				}
				if onHand-b.accepted < 0 {
					return biz.State(CodeInvalidState,
						"この検収を取り消すと、在庫の数量がマイナスになります。すでに出庫・使用した分があります。",
						"先に、その品目の出庫・使用の記録を取り消してから、もう一度この操作をしてください。")
				}
				if err := insertStockMove(ctx, tx, stockMove{
					ItemID: *b.itemID, MovedOn: s.today(), Kind: "cancel",
					QuantityMilli: -b.accepted, UnitCost: b.unitPrice,
					SourceType: sourceReceiptLineCancel, SourceID: b.lineID, ReversesID: origID,
					Note: "入荷 " + no + " の検収取消: " + reason, ActorUserID: actor.UserID, Now: now,
				}); err != nil {
					return err
				}
				// 案件のために取り置いた引当を外す（**使ってしまったぶんは外さない**）
				if err := releaseProjectReserve(ctx, tx, b.lineID, actor.UserID, now); err != nil {
					return err
				}
			}
		}
		if _, err := tx.ExecContext(ctx, `
            UPDATE goods_receipt SET status = 'cancelled', cancelled_at = ?, cancel_reason = ?,
                   updated_at = ?, updated_by = ?, version = version + 1 WHERE id = ?`,
			now, reason, now, actor.UserID, id); err != nil {
			return err
		}
		// 完了にしていた発注を「発注済み」へ戻す（残りが出るため）
		if _, err := tx.ExecContext(ctx, `
            UPDATE purchase_order SET status = 'issued', updated_at = ?, version = version + 1
             WHERE id = ? AND status = 'closed'
               AND EXISTS (SELECT 1 FROM purchase_order_line l
                            WHERE l.purchase_order_id = ? AND l.accepted_milli < l.quantity_milli)`,
			now, orderID, orderID); err != nil {
			return err
		}
		return audit.Write(ctx, tx, actor.Entry(audit.ActionUpdate, "goods_receipt", id,
			"入荷 "+no+" の検収を取り消しました（"+reason+"）", nil))
	})
}

// closeOrderIfComplete は、全明細が検収済みになった発注を完了にする。
func closeOrderIfComplete(ctx context.Context, tx *sql.Tx, orderID int64, now string) error {
	var open int
	if err := tx.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM purchase_order_line WHERE purchase_order_id = ? AND accepted_milli < quantity_milli`,
		orderID).Scan(&open); err != nil {
		return err
	}
	if open > 0 {
		return nil
	}
	_, err := tx.ExecContext(ctx, `
        UPDATE purchase_order SET status = 'closed', updated_at = ?, version = version + 1
         WHERE id = ? AND status IN ('approved','issued')`, now, orderID)
	return err
}

// stockMove は在庫の増減 1 行。
type stockMove struct {
	ItemID        int64
	MovedOn       string
	Kind          string
	QuantityMilli int64
	UnitCost      int64
	SourceType    string
	SourceID      int64
	ReversesID    int64
	Note          string
	ActorUserID   int64
	Now           string
}

// insertStockMove は在庫の増減を 1 行入れる。
//
// **同じもとから 2 回は入らない**（stock_move の (source_type, source_id) が一意）。
// 2 回目は「すでに入っている」として何もせずに終わる。やり直しても二重に増えない。
func insertStockMove(ctx context.Context, tx *sql.Tx, m stockMove) error {
	amount := m.QuantityMilli * m.UnitCost / 1000
	if amount < 0 {
		amount = -amount
	}
	var reverses any
	if m.ReversesID > 0 {
		reverses = m.ReversesID
	}
	_, err := tx.ExecContext(ctx, `
        INSERT INTO stock_move (item_id, moved_on, kind, quantity_milli, unit_cost, amount,
                reverses_id, source_type, source_id, note, created_at, created_by)
        VALUES (?,?,?,?,?,?,?,?,?,?,?,?)`,
		m.ItemID, m.MovedOn, m.Kind, m.QuantityMilli, m.UnitCost, amount,
		reverses, m.SourceType, m.SourceID, m.Note, m.Now, m.ActorUserID)
	if isUniqueErr(err) {
		// すでに入っている（やり直し）。**二重に増やさない**
		return nil
	}
	return err
}

// milli は 1/1000 単位の数量を読みやすくする。
func milli(v int64) string {
	if v%1000 == 0 {
		return fmt.Sprintf("%d", v/1000)
	}
	return strings.TrimRight(fmt.Sprintf("%.3f", float64(v)/1000), "0")
}
