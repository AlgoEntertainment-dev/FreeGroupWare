package bizlink

// 期限通知の連携元を足す（2026-09-25 の持ち主の指示 §5）。
//
// **新しい通知の仕組みを作らない。**既存の期限通知に「どこから期日を集めるか」を
// 足すだけ。知らせ方・先送り・完了・見える範囲は、これまでどおり期限通知の側の決まり。
//
// **既定はどれも「使わない」**（migration で enabled = 0）。
// 管理者が期限通知の設定で使うようにするまで、一覧にも通知にも出ない。
//
// 足したもの
//
//	report_next_action … 営業日報の「次の対応」の予定日
//	equipment_return   … 備品の返却の期限（貸出中のもの）
//
// 車検・保険・備品の点検・受注の納期・請求の入金予定日・クレームの対応期限・工程の終了予定は、
// **すでにある**ので作り直さない。

import (
	"context"

	"gyomu/app/internal/deadline"
	"gyomu/app/internal/modules"
	"gyomu/app/internal/rbac"
	"gyomu/app/internal/store"
)

func init() {
	// 営業日報の「次の対応」。
	//
	// **片付いたら出さない。**次の対応を消すか、日報から明細を消せば、期限の一覧からも外れる。
	// 提出前の下書きは出さない（本人の書きかけを、上長の一覧に出さないため）。
	deadline.Register(deadline.Source{
		Code: "report_next_action", Label: "営業日報の次の対応", Module: modules.SalesReport,
		ReadPermission:  rbac.PermSalesDailyReportRead,
		DefaultLeadDays: 1, SortOrder: 90,
		AssigneeLabel: "日報を出した人",
		Collect: func(ctx context.Context, q store.Queryer, until string) ([]deadline.Due, error) {
			return deadline.CollectSQL(ctx, q, `
                SELECT e.id, e.next_action_on,
                       COALESCE(c.name, e.contact_name, '（相手なし）') || '　' || e.next_action,
                       '/sales-reports/' || r.id, r.employee_id
                  FROM sales_report_entry e
                  JOIN sales_report r ON r.id = e.report_id AND r.deleted_at IS NULL
                  LEFT JOIN customer c ON c.id = e.customer_id
                 WHERE e.next_action <> '' AND e.next_action_on IS NOT NULL
                   AND e.next_action_on <= ?
                   AND r.status IN ('submitted','reviewed')
                 ORDER BY e.next_action_on`, until)
		},
	})

	// 備品の返却の期限（貸出中で、まだ返っていないもの）。
	//
	// 返したらその場で一覧から外れる（returned_on が入るため）。
	deadline.Register(deadline.Source{
		Code: "equipment_return", Label: "備品の返却の期限", Module: modules.Equipment,
		ReadPermission:  rbac.PermEquipmentRead,
		DefaultLeadDays: 1, SortOrder: 91,
		AssigneeLabel: "借りている人",
		Collect: func(ctx context.Context, q store.Queryer, until string) ([]deadline.Due, error) {
			return deadline.CollectSQL(ctx, q, `
                SELECT l.id, l.due_on, eq.name || '　' || (em.last_name || ' ' || em.first_name),
                       '/equipment/' || eq.id, l.employee_id
                  FROM equipment_loan l
                  JOIN equipment eq ON eq.id = l.equipment_id
                  JOIN employee em  ON em.id = l.employee_id
                 WHERE l.returned_on IS NULL AND l.due_on IS NOT NULL AND l.due_on <= ?
                 ORDER BY l.due_on`, until)
		},
	})
}
