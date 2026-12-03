package server

import (
	"context"

	"gyomu/app/internal/modules"
	"gyomu/app/internal/rbac"
	"gyomu/app/internal/sales"
	"gyomu/app/internal/salesscope"
)

// salesLinks は、見積・受注の画面と一覧に載せる、ほかの伝票（見積・受注・納品・請求・入金）の情報を
// 見てよい範囲を作る（リクエストごとに、いまの権限と有効なモジュールから決める）。
//
// その伝票を見る権限が無い・その機能を会社で使っていないものは、何も見せない範囲にする。
// 入金は「請求書・入金」の機能（invoice）に含まれる。
func (s *Server) salesLinks(ctx context.Context) (sales.LinkAccess, error) {
	var a sales.LinkAccess
	enabled, err := modules.EnabledSet(ctx, s.db.Read())
	if err != nil {
		return a, err
	}
	for _, x := range []struct {
		dst    *salesscope.Access
		module string
		perm   string
	}{
		{&a.Quote, modules.Quote, rbac.PermQuoteRead},
		{&a.Order, modules.Order, rbac.PermOrderRead},
		{&a.Delivery, modules.Delivery, rbac.PermDeliveryRead},
		{&a.Invoice, modules.Invoice, rbac.PermInvoiceRead},
		{&a.Payment, modules.Invoice, rbac.PermPaymentRead},
	} {
		if !enabled[x.module] {
			continue
		}
		if *x.dst, err = s.salesAccess(ctx, x.perm); err != nil {
			return a, err
		}
	}
	return a, nil
}

// orderDeliveredCell は、受注一覧の出力の「納品済み（税抜）」の欄（納品を見てよくない行は空）。
func orderDeliveredCell(o sales.Order) string {
	if o.DeliveryHidden {
		return ""
	}
	return yenCell(o.DeliveredAmount)
}
