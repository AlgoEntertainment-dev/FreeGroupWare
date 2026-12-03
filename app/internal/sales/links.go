package sales

import (
	"context"

	"gyomu/app/internal/salesscope"
	"gyomu/app/internal/store"
)

// ---------------------------------------------------------------------------
// 見積・受注の画面に載せる、ほかの伝票の情報の出し分け
//
// 見積の画面には受注の番号と取引の流れ（納品の進み具合・請求の金額・入金の金額）が、
// 受注の画面には元の見積の番号・納品の一覧と進み具合・請求済みの金額・取引の流れが載る。
// これらは、その伝票を見てよい人（その伝票を見る権限があり、その機能を会社で使っていて、
// 伝票が見る権限の範囲（担当部署）に入る人）にだけ返す。画面で隠すのではなく、応答に入れない。
// ---------------------------------------------------------------------------

// LinkAccess は、ほかの伝票の情報を見てよい範囲（HTTP 層が、見る権限と有効なモジュールから作る）。
// ゼロ値の範囲は何も見せない（見る権限が無い・その機能を会社で使っていない）。
type LinkAccess struct {
	Quote    salesscope.Access // 見積の番号
	Order    salesscope.Access // 受注の番号・受注日
	Delivery salesscope.Access // 納品の一覧・進み具合
	Invoice  salesscope.Access // 請求した金額・請求書の合計
	Payment  salesscope.Access // 入金の金額
}

// FlowView は、取引の流れのうち中身を出してよい段階。出さない段階は、状態を hidden にして中身を空にする。
type FlowView struct {
	Quote    bool
	Order    bool
	Delivery bool
	Invoice  bool
	// Payment は入金の段階。入金待ちの額（請求書の合計）も出すため、Invoice も true のときだけ出す
	Payment bool
}

func fullFlowView() FlowView {
	return FlowView{Quote: true, Order: true, Delivery: true, Invoice: true, Payment: true}
}

// linkView は、受注 orderID（元の見積 quoteID）にかかわるほかの伝票のうち、a の範囲で見てよいものを決める。
//
//   - 見積・受注 … その伝票が範囲に入るとき
//   - 納品 … その受注の納品（取り消したものを含む）がすべて範囲に入るとき
//   - 請求 … その受注を含む請求書（取りやめ・取消を除く）がすべて範囲に入るとき
//   - 入金 … 請求を見てよく、その請求書に充当した入金（取り消したものを除く）がすべて範囲に入るとき
//
// 納品・請求・入金は、一部でも範囲の外なら出さない（合計や進み具合から、範囲の外の金額が分かってしまうため）。
func linkView(ctx context.Context, q store.Queryer, orderID int64, quoteID *int64, a LinkAccess) (FlowView, error) {
	var v FlowView
	var err error
	if quoteID != nil && a.Quote.Granted() {
		if v.Quote, err = salesscope.CanSee(ctx, q, salesscope.Quote, *quoteID, a.Quote); err != nil {
			return v, err
		}
	}
	if a.Order.Granted() {
		if v.Order, err = salesscope.CanSee(ctx, q, salesscope.Order, orderID, a.Order); err != nil {
			return v, err
		}
	}
	if a.Delivery.Granted() {
		if v.Delivery, err = allInScope(ctx, q, a.Delivery, salesscope.Delivery, "vd",
			`FROM delivery vd WHERE vd.order_id = ? AND vd.deleted_at IS NULL`, orderID); err != nil {
			return v, err
		}
	}
	if a.Invoice.Granted() {
		if v.Invoice, err = allInScope(ctx, q, a.Invoice, salesscope.Invoice, "vi",
			`FROM invoice vi WHERE vi.deleted_at IS NULL AND vi.status <> 'cancelled'
               AND vi.id IN (SELECT il.invoice_id FROM invoice_line il WHERE il.order_id = ?)`, orderID); err != nil {
			return v, err
		}
	}
	if v.Invoice && a.Payment.Granted() {
		if v.Payment, err = allInScope(ctx, q, a.Payment, salesscope.Payment, "vp",
			`FROM payment vp WHERE vp.deleted_at IS NULL AND vp.cancelled_at IS NULL
               AND vp.id IN (SELECT pa.payment_id FROM payment_allocation pa
                   JOIN invoice_line il ON il.invoice_id = pa.invoice_id WHERE il.order_id = ?)`, orderID); err != nil {
			return v, err
		}
	}
	return v, nil
}

// allInScope は、from（別名 alias の k の伝票を選ぶ FROM … WHERE …）の伝票が、すべて a の範囲に入るかを返す。
// 1 件も無ければ true。from と alias は呼び出し側がリテラルで渡す（利用者の入力を渡さない）。
func allInScope(ctx context.Context, q store.Queryer, a salesscope.Access, k salesscope.Kind, alias, from string, args ...any) (bool, error) {
	c, cargs := a.Clause(k, alias)
	var total, inside int
	err := q.QueryRowContext(ctx, `SELECT COUNT(*), COALESCE(SUM(CASE WHEN `+c+` THEN 1 ELSE 0 END), 0) `+from,
		append(cargs, args...)...).Scan(&total, &inside)
	if err != nil {
		return false, err
	}
	return total == inside, nil
}

// QuoteFor は、見る人に合わせた見積を返す（a は、ほかの伝票を見てよい範囲）。
//
// 受注の番号・ID は、その受注を見てよいときだけ返す。見てよくないときは order_id を null・order_no を空にして
// order_hidden を true にし、受注を開く操作も出さない（受注済みであることは、状態の表示で分かる）。
// 取引の流れは、見てよい段階だけ中身を出す。
func (s *Service) QuoteFor(ctx context.Context, id int64, a LinkAccess) (*Quote, error) {
	x, err := s.GetQuote(ctx, id)
	if err != nil {
		return nil, err
	}
	// 次にできる操作は、見積の状態（受注済みかどうか）で決める。受注の番号を空にする前に作る
	x.Actions = quoteActions(*x)
	if x.OrderID == nil {
		x.Flow = quoteOnlyFlow(*x)
		return x, nil
	}
	v, err := linkView(ctx, s.db.Read(), *x.OrderID, nil, a)
	if err != nil {
		return nil, err
	}
	v.Quote = true // 見積そのもの（見ている本人が見られる）
	x.Flow = s.orderFlow(ctx, *x.OrderID, v)
	if !v.Order {
		x.OrderID, x.OrderNo, x.OrderHidden = nil, "", true
		x.Actions = withoutAction(x.Actions, "open_order")
	}
	return x, nil
}

// OrderFor は、見る人に合わせた受注を返す（a は、ほかの伝票を見てよい範囲）。
//
// 見てよくない伝票の情報は空にして、それぞれの印（*_hidden）を true にする。
//   - 元の見積 … source_quote_id を null・source_quote_no を空にする（明細の source_quote_line_id も出さない）
//   - 納品 … deliveries を空の配列、delivered_amount・delivered_percent を 0、uninvoiced_delivered を false にする
//   - 請求 … invoiced_amount を 0 にする
//
// 取引の流れは、見てよい段階だけ中身を出す。受注の明細の納品済みの数量（受注の状態を決める、受注の情報）はそのまま返す。
func (s *Service) OrderFor(ctx context.Context, id int64, a LinkAccess) (*Order, error) {
	o, err := s.GetOrder(ctx, id)
	if err != nil {
		return nil, err
	}
	// 次にできる操作は、受注と納品の状態で決める。納品の一覧を空にする前に作る
	o.Actions = orderActions(*o)
	v, err := linkView(ctx, s.db.Read(), id, o.SourceQuoteID, a)
	if err != nil {
		return nil, err
	}
	v.Order = true // 受注そのもの（見ている本人が見られる）
	o.Flow = s.orderFlow(ctx, id, v)
	if o.SourceQuoteID != nil && !v.Quote {
		o.SourceQuoteID, o.SourceQuoteNo, o.SourceQuoteHidden = nil, "", true
		for i := range o.Lines {
			o.Lines[i].SourceQuoteLineID = nil
		}
	}
	if !v.Delivery {
		o.Deliveries = []DeliverySummary{}
		o.DeliveredAmount, o.DeliveredPercent, o.UninvoicedDelivered, o.DeliveryHidden = 0, 0, false, true
	}
	if !v.Invoice {
		o.InvoicedAmount, o.InvoiceHidden = 0, true
	}
	return o, nil
}

// withoutAction は、key の操作を除いた一覧を返す。
func withoutAction(list []Action, key string) []Action {
	out := make([]Action, 0, len(list))
	for _, a := range list {
		if a.Key != key {
			out = append(out, a)
		}
	}
	return out
}
