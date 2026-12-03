package purchase

// 購買の期限を、既存の期限通知へつなぐ（2026-09-25 の持ち主の指示 §4-⑦）。
//
// **新しい通知の仕組みは作らない。**既存の期限通知の連携元として登録するだけで、
// 一覧・事前通知の日数・知らせる相手・完了と延期は、これまでどおり期限通知の設定で決まる。
//
// **既定は「使わない」**（0098 の deadline_rule を enabled = 0 で入れてある）。
// 既存の会社に、黙って通知を増やさないため。管理者が期限通知の設定で使うようにすると、
// そこから知らせ始める。
//
// **片付いたものは出さない。**
//   - 買掛 … 払い終わった・取り消したものは Collect が返さない → 見回りが一覧から外す
//   - 発注 … 全部入荷した・完了・取消のものは返さない
// これで「処理済みの督促を出し続けない」。

import (
	"context"

	"gyomu/app/internal/deadline"
	"gyomu/app/internal/modules"
	"gyomu/app/internal/rbac"
	"gyomu/app/internal/store"
)

func init() {
	// 買掛の支払期日。まだ残りのあるものだけ。
	// 件名に仕入先と仕入番号を出すので、仕入を見る権限で出し分ける
	deadline.Register(deadline.Source{
		Code: "payable_due", Label: "買掛の支払期日", Module: modules.Purchase,
		ReadPermission:  rbac.PermPayableRead,
		DefaultLeadDays: 5, SortOrder: 80,
		AssigneeLabel: "仕入先の自社担当者",
		Collect: func(ctx context.Context, q store.Queryer, until string) ([]deadline.Due, error) {
			return deadline.CollectSQL(ctx, q, `
                SELECT pa.id, pa.due_on, sp.name || '　' || p.purchase_no, '/payables/' || pa.id,
                       sp.staff_employee_id
                  FROM payable pa
                  JOIN purchase p  ON p.id  = pa.purchase_id
                  JOIN supplier sp ON sp.id = pa.supplier_id
                 WHERE pa.status IN ('open','partial') AND p.status = 'confirmed'
                   AND pa.due_on <= ?`, until)
		},
	})

	// 発注の納期（希望納期）。まだ全部は届いていないものだけ
	deadline.Register(deadline.Source{
		Code: "purchase_order_due", Label: "発注の納期", Module: modules.Purchase,
		ReadPermission:  rbac.PermPurchaseOrderRead,
		DefaultLeadDays: 3, SortOrder: 85,
		AssigneeLabel: "発注の自社担当者",
		Collect: func(ctx context.Context, q store.Queryer, until string) ([]deadline.Due, error) {
			return deadline.CollectSQL(ctx, q, `
                SELECT o.id, o.due_on, o.order_no || '　' || sp.name, '/purchase-orders/' || o.id,
                       o.staff_employee_id
                  FROM purchase_order o
                  JOIN supplier sp ON sp.id = o.supplier_id
                 WHERE o.deleted_at IS NULL AND o.status IN ('approved','issued')
                   AND o.due_on IS NOT NULL AND o.due_on <= ?
                   AND EXISTS (SELECT 1 FROM purchase_order_line l
                                WHERE l.purchase_order_id = o.id
                                  AND l.accepted_milli < l.quantity_milli)`, until)
		},
	})
}
