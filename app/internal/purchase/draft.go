package purchase

// 在庫・受注から発注の下書きを作る（2026-09-25 の持ち主の指示 §4-②③）。
//
// 型は「**下書きを作る**」。
//   - 作るのは**発注の下書き**（draft）だけ。承認や発注書は、これまでどおり人が進める
//   - 値を写すのは作るときの 1 回だけ。**あとから元を直しても、発注は追いかけない**
//   - 元の記録（品目・受注）は、こちらからは変えない。**双方向に写さない**
//
// **手配漏れと二重発注を防ぐ。**
//
//	在庫から … 発注点を下回った品目に、「すでに発注して、まだ届いていない量」を差し引いた
//	           不足分を出す。足りている品目は出さない（＝同じものを二度頼まない）
//	受注から … 明細ごとに「すでに発注した量」を引いた残りを出す。残りが無い明細は選べない
//
// 下書き（draft）の発注も、すでに頼んだ扱いで数える。数えないと、続けて 2 回押したときに
// 同じものが 2 倍になる。

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"gyomu/app/internal/audit"
	"gyomu/app/internal/biz"
)

// 手配の状態。**下書きを「発注済み」と書かない。**
//
//	未手配        … どこにも手配していない
//	下書きで手配中 … 発注の下書き・承認待ち（相手にはまだ出していない）
//	発注済み      … 承認済み・発注書を出した（相手に頼んである）
//	入荷済み      … 検収まで終わった
const (
	StateNone    = "none"
	StateDraft   = "draft"
	StateOrdered = "ordered"
	StateDone    = "received"
)

// StateLabel は手配の状態の表示名。
func StateLabel(s string) string {
	switch s {
	case StateDraft:
		return "下書きで手配中"
	case StateOrdered:
		return "発注済み"
	case StateDone:
		return "入荷済み"
	}
	return "未手配"
}

// draftStatuses は「まだ相手に出していない発注」、orderedStatuses は「相手に頼んである発注」。
const (
	draftStatuses   = `('draft','pending')`
	orderedStatuses = `('approved','issued')`
)

// StockShortage は、発注点を下回った品目 1 件と、その不足分。
type StockShortage struct {
	ItemID   int64  `json:"item_id"`
	Code     string `json:"code"`
	Name     string `json:"name"`
	Unit     string `json:"unit"`
	UnitCost int64  `json:"unit_cost"`
	// AvailableMilli は使える量（手元 − 引当済み）
	AvailableMilli int64 `json:"available_milli"`
	ReorderMilli   int64 `json:"reorder_point_milli"`
	// DraftMilli は、発注の下書き・承認待ちで押さえている量（**まだ相手には出していない**）
	DraftMilli int64 `json:"draft_milli"`
	// OrderedMilli は、承認済み・発注書を出した発注のうち、まだ届いていない量
	OrderedMilli int64 `json:"ordered_milli"`
	// OnOrderMilli は、下書きと発注済みを合わせた「手配中」の量（重複手配を防ぐための予約）
	OnOrderMilli int64 `json:"on_order_milli"`
	// State は手配の状態（none / draft / ordered / received）
	State      string `json:"state"`
	StateLabel string `json:"state_label"`
	// ShortMilli は、手配を差し引いても足りない量（0 なら手配は足りている）
	ShortMilli int64 `json:"short_milli"`
	// SuggestMilli は、足すとよい量（足りない量を発注の単位で切り上げ。足りていれば 0）
	SuggestMilli int64  `json:"suggest_milli"`
	LotMilli     int64  `json:"order_lot_milli"`
	SupplierID   *int64 `json:"supplier_id"`
	SupplierName string `json:"supplier_name"`
	// Orders は、この品目を押さえている発注（下書きも含む。**どこで確保しているかを見せる**）
	Orders []ItemOrder `json:"orders"`
	// Reason は、そのままでは発注の下書きに入れられない理由（空なら入れられる）
	Reason string `json:"reason"`
}

// ItemOrder は、その品目を押さえている発注 1 件。
type ItemOrder struct {
	OrderID     int64  `json:"order_id"`
	OrderNo     string `json:"order_no"`
	Supplier    string `json:"supplier_name"`
	Status      string `json:"status"`
	StatusLabel string `json:"status_label"`
	// RemainMilli は、この発注でまだ届いていない量
	RemainMilli int64 `json:"remain_milli"`
	// Draft は、まだ相手に出していない発注か
	Draft bool `json:"draft"`
	// SourceOrderNo は、受注から作った発注のときの元の受注（同じ需要の重複手配に気づくため）
	SourceOrderNo string `json:"source_order_no"`
}

// StockShortages は、発注点を下回っていて、まだ手配が足りない品目を返す。
//
// 足りている品目・すでに十分に発注した品目は**返さない**（二重発注を防ぐ）。
func (s *Service) StockShortages(ctx context.Context, all bool) ([]StockShortage, error) {
	rows, err := s.db.Read().QueryContext(ctx, `
        SELECT i.id, i.code, i.name, i.unit, i.unit_cost, i.reorder_point_milli,
               COALESCE(i.order_lot_milli, 0), i.default_supplier_id, COALESCE(sp.name, ''),
               COALESCE((SELECT SUM(m.quantity_milli) FROM stock_move m WHERE m.item_id = i.id), 0),
               COALESCE((SELECT SUM(a.quantity_milli - a.used_milli) FROM stock_allocation a
                          WHERE a.item_id = i.id AND a.status = 'active'), 0),
               COALESCE((SELECT SUM(pol.quantity_milli - pol.accepted_milli)
                           FROM purchase_order_line pol
                           JOIN purchase_order po ON po.id = pol.purchase_order_id
                          WHERE pol.item_id = i.id AND po.deleted_at IS NULL
                            AND po.status IN `+draftStatuses+`
                            AND pol.quantity_milli > pol.accepted_milli), 0),
               COALESCE((SELECT SUM(pol.quantity_milli - pol.accepted_milli)
                           FROM purchase_order_line pol
                           JOIN purchase_order po ON po.id = pol.purchase_order_id
                          WHERE pol.item_id = i.id AND po.deleted_at IS NULL
                            AND po.status IN `+orderedStatuses+`
                            AND pol.quantity_milli > pol.accepted_milli), 0)
          FROM item i
          LEFT JOIN supplier sp ON sp.id = i.default_supplier_id AND sp.deleted_at IS NULL
         WHERE i.deleted_at IS NULL AND i.is_active = 1 AND i.reorder_point_milli > 0
         ORDER BY i.code`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	out := []StockShortage{}
	for rows.Next() {
		var t StockShortage
		var onHand, allocated int64
		var supplierID sql.NullInt64
		if err := rows.Scan(&t.ItemID, &t.Code, &t.Name, &t.Unit, &t.UnitCost, &t.ReorderMilli,
			&t.LotMilli, &supplierID, &t.SupplierName, &onHand, &allocated,
			&t.DraftMilli, &t.OrderedMilli); err != nil {
			return nil, err
		}
		t.AvailableMilli = onHand - allocated
		t.OnOrderMilli = t.DraftMilli + t.OrderedMilli

		// **手配の状態を分ける。**下書きを「発注済み」と書かない
		switch {
		case t.OrderedMilli > 0:
			t.State = StateOrdered
		case t.DraftMilli > 0:
			t.State = StateDraft
		case t.AvailableMilli >= t.ReorderMilli:
			t.State = StateDone
		default:
			t.State = StateNone
		}
		t.StateLabel = StateLabel(t.State)

		if short := t.ReorderMilli - t.AvailableMilli - t.OnOrderMilli; short > 0 {
			t.ShortMilli = short
			t.SuggestMilli = roundUpToLot(short, t.LotMilli)
		}
		// 何も手配していなくて足りているものは、ふだんは出さない。
		// **手配中のもの（下書き・発注済み）は、足りていても出す**
		// （どこで・いくつ確保しているかを確かめられるようにするため）。
		if !all && t.ShortMilli <= 0 && t.OnOrderMilli == 0 {
			continue
		}
		if supplierID.Valid {
			id := supplierID.Int64
			t.SupplierID = &id
		}
		if t.SupplierName == "" && t.ShortMilli > 0 {
			t.Reason = "いつもの仕入先が決まっていません。品目の設定で決めるか、この画面で選んでください。"
		}
		out = append(out, t)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// どの発注で押さえているかを付ける（画面で「関連先」を見せるため）。
	// **品目ごとに 1 回ずつ引かない**（品目が増えるほど問い合わせが増えるため）。
	// 手配のある品目だけを 1 回でまとめて引く
	need := make([]int64, 0, len(out))
	for i := range out {
		out[i].Orders = []ItemOrder{}
		if out[i].OnOrderMilli > 0 {
			need = append(need, out[i].ItemID)
		}
	}
	byItem, err := s.itemOrders(ctx, need)
	if err != nil {
		return nil, err
	}
	for i := range out {
		if list := byItem[out[i].ItemID]; len(list) > 0 {
			out[i].Orders = list
		}
	}
	return out, nil
}

// itemOrders は、その品目をまだ押さえている発注を返す（下書きも含む）。
func (s *Service) itemOrders(ctx context.Context, itemIDs []int64) (map[int64][]ItemOrder, error) {
	out := map[int64][]ItemOrder{}
	if len(itemIDs) == 0 {
		return out, nil
	}
	ph := strings.TrimSuffix(strings.Repeat("?,", len(itemIDs)), ",")
	args := make([]any, 0, len(itemIDs))
	for _, id := range itemIDs {
		args = append(args, id)
	}
	// **品目と発注の組ごとにまとめる。**仕入先・元の受注はどちらも 1 対 1 で付くので、
	// 足し合わせが重ならない（JOIN で数量が二重になることはない）
	rows, err := s.db.Read().QueryContext(ctx, `
        SELECT pol.item_id, po.id, po.order_no, sp.name, po.status,
               SUM(pol.quantity_milli - pol.accepted_milli), COALESCE(so.order_no, '')
          FROM purchase_order_line pol
          JOIN purchase_order po ON po.id = pol.purchase_order_id
          JOIN supplier sp ON sp.id = po.supplier_id
          LEFT JOIN sales_order so ON so.id = po.source_order_id
         WHERE pol.item_id IN (`+ph+`) AND po.deleted_at IS NULL
           AND po.status IN ('draft','pending','approved','issued')
         GROUP BY pol.item_id, po.id
        HAVING SUM(pol.quantity_milli - pol.accepted_milli) > 0
         ORDER BY pol.item_id, po.id`, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var itemID int64
		var o ItemOrder
		if err := rows.Scan(&itemID, &o.OrderID, &o.OrderNo, &o.Supplier, &o.Status,
			&o.RemainMilli, &o.SourceOrderNo); err != nil {
			return nil, err
		}
		o.StatusLabel = POStatusLabel(o.Status)
		o.Draft = o.Status == POdraft || o.Status == POpending
		out[itemID] = append(out[itemID], o)
	}
	return out, rows.Err()
}

// roundUpToLot は、発注の単位で切り上げる（単位が 0 なら、そのまま）。
func roundUpToLot(need, lot int64) int64 {
	if lot <= 0 {
		return need
	}
	return ((need + lot - 1) / lot) * lot
}

// StockDraftInput は「どの品目を、いくつ、どの仕入先へ」。
type StockDraftInput struct {
	OrderedOn string           `json:"ordered_on"`
	DueOn     string           `json:"due_on"`
	Items     []StockDraftItem `json:"items"`
}

// StockDraftItem は 1 品目ぶん。
type StockDraftItem struct {
	ItemID        int64 `json:"item_id"`
	SupplierID    int64 `json:"supplier_id"`
	QuantityMilli int64 `json:"quantity_milli"`
}

// DraftResult は、作った発注の下書き 1 件。
type DraftResult struct {
	OrderID      int64  `json:"order_id"`
	OrderNo      string `json:"order_no"`
	SupplierName string `json:"supplier_name"`
	Lines        int    `json:"lines"`
	Total        int64  `json:"total"`
}

// CreateFromStock は、選んだ品目から**仕入先ごとに 1 件ずつ**発注の下書きを作る。
//
// 作るのは下書きだけ。承認・発注書は、これまでどおり人が進める。
func (s *Service) CreateFromStock(ctx context.Context, in StockDraftInput, actor biz.Actor) ([]DraftResult, error) {
	f := map[string]string{}
	if !isDate(in.OrderedOn) {
		f["ordered_on"] = "発注日を入れてください。"
	}
	if in.DueOn != "" && !isDate(in.DueOn) {
		f["due_on"] = "希望納期の日付が正しくありません。"
	}
	if len(in.Items) == 0 {
		f["items"] = "発注する品目を選んでください。"
	}
	if len(f) > 0 {
		return nil, biz.Invalid(f)
	}

	// 仕入先ごとにまとめる（並び順は、選ばれた順のまま）
	type group struct {
		supplierID int64
		lines      []OrderLineInput
	}
	groups := []*group{}
	bySupplier := map[int64]*group{}
	for _, it := range in.Items {
		if it.QuantityMilli <= 0 {
			return nil, biz.InvalidField("items", "数量は 0 より大きい値を入れてください。")
		}
		if it.SupplierID <= 0 {
			return nil, biz.InvalidField("items", "仕入先を選んでください。")
		}
		var name, unit string
		var unitCost int64
		switch err := s.db.Read().QueryRowContext(ctx,
			`SELECT name, unit, unit_cost FROM item WHERE id = ? AND deleted_at IS NULL`, it.ItemID).
			Scan(&name, &unit, &unitCost); {
		case isNoRows(err):
			return nil, biz.InvalidField("items", "選んだ品目が見つかりません。画面を読み込み直してください。")
		case err != nil:
			return nil, err
		}
		g := bySupplier[it.SupplierID]
		if g == nil {
			g = &group{supplierID: it.SupplierID}
			bySupplier[it.SupplierID] = g
			groups = append(groups, g)
		}
		itemID := it.ItemID
		g.lines = append(g.lines, OrderLineInput{
			ItemID: &itemID, ItemName: name, QuantityMilli: it.QuantityMilli, Unit: unit,
			UnitPrice: unitCost, TaxRate: 10,
			Note: "在庫が発注点を下回ったため",
		})
	}

	out := []DraftResult{}
	for _, g := range groups {
		id, err := s.SaveOrder(ctx, 0, OrderInput{
			SupplierID: g.supplierID, OrderedOn: in.OrderedOn, DueOn: in.DueOn,
			Note:  "在庫の不足から作りました。数量と単価を確かめてください。",
			Lines: g.lines,
		}, actor)
		if err != nil {
			// すでに作ったぶんは残る。**成功したふりをしない**ので、どこまで作れたかを返す
			return out, err
		}
		r, err := s.draftResult(ctx, id)
		if err != nil {
			return out, err
		}
		out = append(out, *r)
	}
	return out, nil
}

// draftResult は、作った発注の見出しを読む。
func (s *Service) draftResult(ctx context.Context, id int64) (*DraftResult, error) {
	r := DraftResult{OrderID: id}
	if err := s.db.Read().QueryRowContext(ctx, `
        SELECT po.order_no, sp.name, po.total,
               (SELECT COUNT(*) FROM purchase_order_line l WHERE l.purchase_order_id = po.id)
          FROM purchase_order po JOIN supplier sp ON sp.id = po.supplier_id
         WHERE po.id = ?`, id).Scan(&r.OrderNo, &r.SupplierName, &r.Total, &r.Lines); err != nil {
		return nil, err
	}
	return &r, nil
}

// ---------------------------------------------------------------------------
// ③ 受注 → 発注
// ---------------------------------------------------------------------------

// SalesOrderLine は、受注の明細 1 行と、そこからすでに発注した量。
type SalesOrderLine struct {
	OrderLineID   int64  `json:"order_line_id"`
	LineNo        int    `json:"line_no"`
	ItemName      string `json:"item_name"`
	Spec          string `json:"spec"`
	QuantityMilli int64  `json:"quantity_milli"`
	Unit          string `json:"unit"`
	// SellPrice は売る側の単価（参考に出すだけ。発注の単価には写さない）
	SellPrice int64 `json:"sell_price"`
	// DraftMilli は、発注の下書き・承認待ちで押さえている量（**まだ相手には出していない**）
	DraftMilli int64 `json:"draft_milli"`
	// OrderedMilli は、承認済み・発注書を出した発注で頼んである量
	OrderedMilli int64 `json:"ordered_milli"`
	// ArrangedMilli は、下書きと発注済みを合わせた「手配中」の量
	ArrangedMilli int64 `json:"arranged_milli"`
	// RemainMilli は、まだどこにも手配していない量
	RemainMilli int64 `json:"remain_milli"`
	// State は手配の状態（none / draft / ordered）
	State      string `json:"state"`
	StateLabel string `json:"state_label"`
}

// SalesOrderPurchase は、受注 1 件と、そこから起こした発注。
type SalesOrderPurchase struct {
	OrderID      int64            `json:"sales_order_id"`
	OrderNo      string           `json:"sales_order_no"`
	Subject      string           `json:"subject"`
	CustomerName string           `json:"customer_name"`
	DueOn        string           `json:"due_on"`
	Cancelled    bool             `json:"cancelled"`
	Lines        []SalesOrderLine `json:"lines"`
	// Orders は、この受注から起こした発注（**すでに作ったものを見せて、二度作らせない**）
	Orders []LinkedOrder `json:"orders"`
}

// LinkedOrder は、受注から起こした発注 1 件。
type LinkedOrder struct {
	OrderID     int64  `json:"order_id"`
	OrderNo     string `json:"order_no"`
	Supplier    string `json:"supplier_name"`
	OrderedOn   string `json:"ordered_on"`
	Status      string `json:"status"`
	StatusLabel string `json:"status_label"`
	Total       int64  `json:"total"`
}

// SalesOrderForPurchase は、受注の明細と、そこからすでに発注した量を返す。
func (s *Service) SalesOrderForPurchase(ctx context.Context, salesOrderID int64) (*SalesOrderPurchase, error) {
	q := s.db.Read()
	t := SalesOrderPurchase{OrderID: salesOrderID}
	var due sql.NullString
	var status string
	switch err := q.QueryRowContext(ctx, `
        SELECT so.order_no, so.subject, COALESCE(c.name, ''), so.due_on, so.status
          FROM sales_order so LEFT JOIN customer c ON c.id = so.customer_id
         WHERE so.id = ? AND so.deleted_at IS NULL`, salesOrderID).
		Scan(&t.OrderNo, &t.Subject, &t.CustomerName, &due, &status); {
	case isNoRows(err):
		return nil, biz.State(CodeInvalidState, "受注が見つかりません。", "画面を読み込み直してください。")
	case err != nil:
		return nil, err
	}
	t.DueOn = due.String
	t.Cancelled = status == "cancelled"

	rows, err := q.QueryContext(ctx, `
        SELECT ol.id, ol.line_no, ol.item_name, ol.spec, ol.quantity_milli, ol.unit, ol.unit_price,
               COALESCE((SELECT SUM(pol.quantity_milli)
                           FROM purchase_order_line pol
                           JOIN purchase_order po ON po.id = pol.purchase_order_id
                          WHERE pol.source_order_line_id = ol.id
                            AND po.deleted_at IS NULL AND po.status IN `+draftStatuses+`), 0),
               COALESCE((SELECT SUM(pol.quantity_milli)
                           FROM purchase_order_line pol
                           JOIN purchase_order po ON po.id = pol.purchase_order_id
                          WHERE pol.source_order_line_id = ol.id
                            AND po.deleted_at IS NULL AND po.status IN `+orderedStatuses+`), 0)
          FROM order_line ol WHERE ol.order_id = ? ORDER BY ol.line_no`, salesOrderID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	t.Lines = []SalesOrderLine{}
	for rows.Next() {
		var l SalesOrderLine
		if err := rows.Scan(&l.OrderLineID, &l.LineNo, &l.ItemName, &l.Spec, &l.QuantityMilli,
			&l.Unit, &l.SellPrice, &l.DraftMilli, &l.OrderedMilli); err != nil {
			return nil, err
		}
		l.ArrangedMilli = l.DraftMilli + l.OrderedMilli
		if l.RemainMilli = l.QuantityMilli - l.ArrangedMilli; l.RemainMilli < 0 {
			l.RemainMilli = 0
		}
		switch {
		case l.OrderedMilli > 0:
			l.State = StateOrdered
		case l.DraftMilli > 0:
			l.State = StateDraft
		default:
			l.State = StateNone
		}
		l.StateLabel = StateLabel(l.State)
		t.Lines = append(t.Lines, l)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	orders, err := s.LinkedOrders(ctx, salesOrderID)
	if err != nil {
		return nil, err
	}
	t.Orders = orders
	return &t, nil
}

// LinkedOrders は、その受注から起こした発注の一覧。
func (s *Service) LinkedOrders(ctx context.Context, salesOrderID int64) ([]LinkedOrder, error) {
	rows, err := s.db.Read().QueryContext(ctx, `
        SELECT po.id, po.order_no, sp.name, po.ordered_on, po.status, po.total
          FROM purchase_order po JOIN supplier sp ON sp.id = po.supplier_id
         WHERE po.source_order_id = ? AND po.deleted_at IS NULL
         ORDER BY po.id DESC`, salesOrderID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []LinkedOrder{}
	for rows.Next() {
		var o LinkedOrder
		if err := rows.Scan(&o.OrderID, &o.OrderNo, &o.Supplier, &o.OrderedOn, &o.Status, &o.Total); err != nil {
			return nil, err
		}
		o.StatusLabel = POStatusLabel(o.Status)
		out = append(out, o)
	}
	return out, rows.Err()
}

// SalesOrderDraftInput は、受注から発注の下書きを作る入力。
type SalesOrderDraftInput struct {
	SupplierID int64  `json:"supplier_id"`
	OrderedOn  string `json:"ordered_on"`
	DueOn      string `json:"due_on"`
	// ShipTo に届け先を入れると、仕入先から直接送ってもらうときに使える
	ShipTo string                `json:"ship_to"`
	Lines  []SalesOrderDraftLine `json:"lines"`
}

// SalesOrderDraftLine は 1 行ぶん（単価は買う側の値。売価は写さない）。
type SalesOrderDraftLine struct {
	OrderLineID   int64 `json:"order_line_id"`
	QuantityMilli int64 `json:"quantity_milli"`
	UnitPrice     int64 `json:"unit_price"`
	TaxRate       int   `json:"tax_rate"`
	// ItemID を選ぶと、その在庫の品目として手配する。
	// **在庫の不足の一覧でも「手配中」として数えるので、同じ需要を二重に手配しない。**
	ItemID *int64 `json:"item_id"`
	// ProjectID は、どの案件のために手配するか（在庫品でも付けられる）
	ProjectID *int64 `json:"project_id"`
}

// CreateFromSalesOrder は、受注の明細から発注の下書きを 1 件作る。
//
// **売価は写さない。**買う値段は相手と決めるものなので、単価は入れ直してもらう。
// 写すのは、品名・仕様・数量・単位だけ。
//
// **同じ明細を二度発注しない。**明細ごとに、すでに発注した量を超える数量は断る。
func (s *Service) CreateFromSalesOrder(ctx context.Context, salesOrderID int64,
	in SalesOrderDraftInput, actor biz.Actor) (*DraftResult, error) {

	src, err := s.SalesOrderForPurchase(ctx, salesOrderID)
	if err != nil {
		return nil, err
	}
	if src.Cancelled {
		return nil, biz.State(CodeInvalidState, "取り消した受注からは発注を作れません。",
			"別の受注を選んでください。")
	}
	byID := map[int64]SalesOrderLine{}
	for _, l := range src.Lines {
		byID[l.OrderLineID] = l
	}

	f := map[string]string{}
	if in.SupplierID <= 0 {
		f["supplier_id"] = "仕入先を選んでください。"
	}
	if !isDate(in.OrderedOn) {
		f["ordered_on"] = "発注日を入れてください。"
	}
	lines := []OrderLineInput{}
	for _, l := range in.Lines {
		if l.QuantityMilli <= 0 {
			continue
		}
		s, ok := byID[l.OrderLineID]
		if !ok {
			f["lines"] = "選んだ明細が、この受注にありません。画面を読み込み直してください。"
			continue
		}
		if s.RemainMilli <= 0 {
			f["lines"] = "「" + s.ItemName + "」は、すでに全部手配しています（" + s.StateLabel + "）。"
			continue
		}
		if l.QuantityMilli > s.RemainMilli {
			f["lines"] = fmt.Sprintf("「%s」は、まだ手配していない量（%s %s）を超えています。",
				s.ItemName, milliText(s.RemainMilli), s.Unit)
			continue
		}
		rate := l.TaxRate
		if rate != 0 && rate != 8 && rate != 10 {
			rate = 10
		}
		id := l.OrderLineID
		lines = append(lines, OrderLineInput{
			ItemID: l.ItemID, ItemName: s.ItemName, Spec: s.Spec,
			QuantityMilli: l.QuantityMilli, Unit: s.Unit,
			UnitPrice: l.UnitPrice, TaxRate: rate,
			ProjectID:         l.ProjectID,
			SourceOrderLineID: &id,
			Note:              "受注 " + src.OrderNo + " から",
		})
	}
	if len(lines) == 0 && len(f) == 0 {
		f["lines"] = "発注する明細を選んでください。"
	}
	if len(f) > 0 {
		return nil, biz.Invalid(f)
	}

	id, err := s.SaveOrder(ctx, 0, OrderInput{
		SupplierID: in.SupplierID, OrderedOn: in.OrderedOn, DueOn: in.DueOn,
		ShipTo: strings.TrimSpace(in.ShipTo), SourceOrderID: &salesOrderID,
		Note:  "受注 " + src.OrderNo + "（" + src.Subject + "）から作りました。単価を確かめてください。",
		Lines: lines,
	}, actor)
	if err != nil {
		return nil, err
	}
	if err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		return audit.Write(ctx, tx, actor.Entry(audit.ActionUpdate, "purchase_order", id,
			fmt.Sprintf("受注 %s から発注の下書きを作りました", src.OrderNo), nil))
	}); err != nil {
		return nil, err
	}
	return s.draftResult(ctx, id)
}

// milliText は 1000 分の 1 の数を人の読む形にする（1500 → "1.5"）。
func milliText(v int64) string {
	t := strings.TrimRight(fmt.Sprintf("%.3f", float64(v)/1000), "0")
	return strings.TrimSuffix(t, ".")
}
