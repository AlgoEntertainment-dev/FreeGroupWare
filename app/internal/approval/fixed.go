package approval

// 決まったルート（前の版の「自社の台帳」の承認の決まりが、業務の定義から作ったルート）
//
// いまのアプリは作らないが、DB の表（approval_fixed_route）には行が残る。
// それらのルートは、承認ルートの画面では変えない（IsFixedRoute）。

import (
	"context"

	"gyomu/app/internal/store"
)

// IsFixedRoute は、ルートが決まったルート（業務の定義から作ったもの。承認ルートの画面では変えない）かを返す。
func IsFixedRoute(ctx context.Context, q store.Queryer, routeID int64) (bool, error) {
	var n int
	err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM approval_fixed_route WHERE route_id = ?`, routeID).Scan(&n)
	return n > 0, err
}

// PendingApprover は、userID の人が、対象の申請（申請中）のいまの段階の承認を頼まれているか（代理として頼まれている期間を含む）を返す。
//
// 承認の判断のために対象を開けるようにする（見る権限の範囲の外でも）。操作したあと・申請が終わったあとは false。
// 自分の申請は、代理としては数えない（承認エンジンの Act と同じ決まり）。
func (e *Engine) PendingApprover(ctx context.Context, targetType string, targetID, userID int64) (bool, error) {
	today := e.today()
	var n int
	err := e.db.Read().QueryRowContext(ctx, `
        SELECT COUNT(*) FROM approval_request ar
        JOIN approval_assignee aa ON aa.request_id = ar.id AND aa.step_no = ar.current_step_no AND aa.acted_at IS NULL
        WHERE ar.status = 'pending' AND ar.target_type = ? AND ar.target_id = ?
          AND (aa.user_id = ? OR (ar.requester_user_id <> ? AND aa.user_id IN (`+activeDelegatorsSQL+`)))`,
		targetType, targetID, userID, userID, userID, today, today).Scan(&n)
	return n > 0, err
}
