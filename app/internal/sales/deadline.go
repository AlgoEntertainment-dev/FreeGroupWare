package sales

import (
	"context"

	"gyomu/app/internal/deadline"
	"gyomu/app/internal/modules"
	"gyomu/app/internal/rbac"
	"gyomu/app/internal/salesscope"
	"gyomu/app/internal/store"
)

// 販売の期限（受注の納期・請求の入金予定日）を期限通知へ登録する。
//
// 期限の一覧には、元の伝票を見られる人にだけ出す（部署ごとの範囲も同じ）。
func init() {
	deadline.Register(deadline.Source{
		Code: "order_due", Label: "受注の納期", Module: modules.Order, ReadPermission: rbac.PermOrderRead,
		DefaultLeadDays: 7, SortOrder: 40,
		Collect: func(ctx context.Context, q store.Queryer, until string) ([]deadline.Due, error) {
			return deadline.CollectSQL(ctx, q, `
                SELECT id, due_on, order_no || ' ' || subject, '/orders/' || id, staff_employee_id
                FROM sales_order
                WHERE deleted_at IS NULL AND status IN ('open', 'delivering') AND due_on IS NOT NULL AND due_on <= ?`, until)
		},
		Scope: func(ctx context.Context, q store.Queryer, p *rbac.Principal) (deadline.Cond, bool, error) {
			return deadlineScope(ctx, q, p, salesscope.Order, "sx_do", rbac.PermOrderRead)
		},
	})
	// 請求書の入金予定日。件名に請求書の番号とお客様の名前を出し、請求書の画面へ案内するため、
	// 請求書を見る権限（と請求書の担当部署の範囲）で出し分ける（入金を見る権限だけでは出さない）
	deadline.Register(deadline.Source{
		Code: "invoice_payment", Label: "請求の入金予定日", Module: modules.Invoice, ReadPermission: rbac.PermInvoiceRead,
		DefaultLeadDays: 3, SortOrder: 50,
		Collect: func(ctx context.Context, q store.Queryer, until string) ([]deadline.Due, error) {
			return deadline.CollectSQL(ctx, q, `
                SELECT i.id, i.payment_due_on, i.invoice_no || ' ' || c.name, '/invoices/' || i.id, c.staff_employee_id
                FROM invoice i JOIN customer c ON c.id = i.customer_id
                WHERE i.deleted_at IS NULL AND i.status = 'issued' AND i.paid_amount + i.credited_amount < i.total
                  AND i.payment_due_on IS NOT NULL AND i.payment_due_on <= ?`, until)
		},
		Scope: func(ctx context.Context, q store.Queryer, p *rbac.Principal) (deadline.Cond, bool, error) {
			return deadlineScope(ctx, q, p, salesscope.Invoice, "sx_di", rbac.PermInvoiceRead)
		},
	})
}

// deadlineScope は、期限の元の伝票（k）を、持っている権限（perms のうち持っているものすべて）の範囲に絞る条件を作る。
func deadlineScope(ctx context.Context, q store.Queryer, p *rbac.Principal, k salesscope.Kind, alias string, perms ...string) (deadline.Cond, bool, error) {
	var list []salesscope.Access
	for _, perm := range perms {
		if !p.Has(perm) {
			continue
		}
		a, err := salesscope.For(ctx, q, p, perm)
		if err != nil {
			return deadline.Cond{}, false, err
		}
		if !a.IsAll() {
			list = append(list, a)
		}
	}
	if len(list) == 0 {
		return deadline.Cond{}, false, nil
	}
	c, args := clauses(list, k, alias)
	return deadline.Cond{Clause: "i.source_id IN (SELECT " + alias + ".id FROM " + string(k) + " " + alias + " WHERE " + c + ")", Args: args}, true, nil
}
