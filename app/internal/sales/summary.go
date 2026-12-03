package sales

import (
	"context"

	"gyomu/app/internal/salesscope"
)

// Summary はホーム画面に出す「いま対応が必要な販売の件数」。
type Summary struct {
	QuotesDraft          int   `json:"quotes_draft"`
	QuotesPending        int   `json:"quotes_pending"`
	QuotesToOrder        int   `json:"quotes_to_order"`
	OrdersOpen           int   `json:"orders_open"`
	DeliveriesUninvoiced int   `json:"deliveries_uninvoiced"`
	InvoicesDraft        int   `json:"invoices_draft"`
	InvoicesUnpaid       int   `json:"invoices_unpaid"`
	UnpaidAmount         int64 `json:"unpaid_amount"`
	InvoicesOverdue      int   `json:"invoices_overdue"`
}

// DefaultPeriod は集計の既定の期間（今年度の初めから今日まで）を返す。
func (s *Service) DefaultPeriod(ctx context.Context) (string, string) {
	return s.defaultPeriod(ctx)
}

// DashboardAccess は、ホーム画面の件数に数える伝票の範囲（種類ごと）。ゼロ値の種類は数えない。
type DashboardAccess struct {
	Quote, Order, Delivery, Invoice salesscope.Access
}

// DashboardSummary は販売の「次にやること」の件数を数える（見られる範囲の伝票だけ）。
//
// 表示してよいかどうか（権限・モジュール）は呼び出し側で判断する。
func (s *Service) DashboardSummary(ctx context.Context, a DashboardAccess) Summary {
	q := s.db.Read()
	var out Summary
	qs, qa := a.Quote.Clause(salesscope.Quote, "q")
	os, oa := a.Order.Clause(salesscope.Order, "so")
	ds, da := a.Delivery.Clause(salesscope.Delivery, "d")
	is, ia := a.Invoice.Clause(salesscope.Invoice, "i")
	notSuperseded := `NOT EXISTS (SELECT 1 FROM quote ch WHERE ch.parent_quote_id = q.id AND ch.deleted_at IS NULL)`
	_ = q.QueryRowContext(ctx, `SELECT COUNT(*) FROM quote q WHERE q.status = 'draft' AND q.deleted_at IS NULL AND `+notSuperseded+` AND `+qs, qa...).
		Scan(&out.QuotesDraft)
	_ = q.QueryRowContext(ctx, `SELECT COUNT(*) FROM quote q WHERE q.status = 'pending' AND q.deleted_at IS NULL AND `+qs, qa...).
		Scan(&out.QuotesPending)
	_ = q.QueryRowContext(ctx, `
        SELECT COUNT(*) FROM quote q WHERE q.status = 'confirmed' AND q.deleted_at IS NULL AND `+notSuperseded+`
          AND NOT EXISTS (SELECT 1 FROM sales_order so2 WHERE so2.source_quote_id = q.id
                          AND so2.status <> 'cancelled' AND so2.deleted_at IS NULL) AND `+qs, qa...).Scan(&out.QuotesToOrder)
	_ = q.QueryRowContext(ctx, `SELECT COUNT(*) FROM sales_order so WHERE so.status IN ('open','delivering') AND so.deleted_at IS NULL AND `+os, oa...).
		Scan(&out.OrdersOpen)
	_ = q.QueryRowContext(ctx, `
        SELECT COUNT(DISTINCT d.id) FROM delivery d JOIN delivery_line dl ON dl.delivery_id = d.id
        WHERE d.status = 'issued' AND d.deleted_at IS NULL AND dl.invoiced = 0 AND `+ds, da...).Scan(&out.DeliveriesUninvoiced)
	_ = q.QueryRowContext(ctx, `SELECT COUNT(*) FROM invoice i WHERE i.status IN ('draft','pending') AND i.deleted_at IS NULL AND `+is, ia...).
		Scan(&out.InvoicesDraft)
	_ = q.QueryRowContext(ctx, `
        SELECT COUNT(*), COALESCE(SUM(i.total - i.credited_amount - i.paid_amount), 0) FROM invoice i
        WHERE i.status = 'issued' AND i.deleted_at IS NULL AND i.total - i.credited_amount > i.paid_amount AND `+is, ia...).Scan(&out.InvoicesUnpaid, &out.UnpaidAmount)
	_ = q.QueryRowContext(ctx, `
        SELECT COUNT(*) FROM invoice i
        WHERE i.status = 'issued' AND i.deleted_at IS NULL AND i.total - i.credited_amount > i.paid_amount
          AND i.payment_due_on IS NOT NULL AND i.payment_due_on < ? AND `+is, append([]any{today()}, ia...)...).Scan(&out.InvoicesOverdue)
	return out
}
