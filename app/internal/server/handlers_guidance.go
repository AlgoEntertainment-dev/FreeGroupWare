package server

import (
	"net/http"

	"gyomu/app/internal/httpx"
	"gyomu/app/internal/modules"
	"gyomu/app/internal/rbac"
)

// ---------------------------------------------------------------------------
// 画面の案内（申請の画面の「承認する人が未設定です」）
// ---------------------------------------------------------------------------

// approvalReadiness は、手続きごとの「承認が要るか・使える承認ルートがあるか」。
type approvalReadiness struct {
	Code string `json:"code"`
	Name string `json:"name"`
	// Required は承認が必要な設定か。HasRoute は使える（止めていない）承認ルートがあるか
	Required bool `json:"required"`
	HasRoute bool `json:"has_route"`
	// NeedsRoute は、承認が必要なのに使えるルートが無いこと（このままでは申請すると断られる。approval_not_configured）
	NeedsRoute bool `json:"needs_route"`
}

// handleApprovalReadiness は、会社で使っている機能の手続きごとに、承認が必要か・使える承認ルートがあるかを返す。
//
// 申請の画面・操作の近くで、申請を押す前に「承認する人が未設定です」と知らせるために使う。だれでも読める
// （手続きの名前と、承認の要・不要・ルートの有無だけ。ルートの中身・承認する人は返さない）。
// can_configure は、承認設定の画面で承認ルートを作れるか（案内の文と、承認設定へのリンクの出し分けに使う）。
// 承認を勝手に不要にしたり、承認する人を決めたりはしない。ルートの無い申請を断る仕組みもそのまま。
func (s *Server) handleApprovalReadiness(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	p := principalFrom(ctx)
	enabled, err := modules.EnabledSet(ctx, s.db.Read())
	if err != nil {
		return err
	}
	rows, err := s.db.Read().QueryContext(ctx, `
        SELECT t.code, t.module_id, t.name, t.enabled,
               EXISTS (SELECT 1 FROM approval_route ar
                       WHERE ar.target_type = t.code AND ar.is_active = 1 AND ar.deleted_at IS NULL)
        FROM approval_target_type t
        WHERE t.code <> ?
        ORDER BY t.sort_order, t.code`, retiredApprovalTarget)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	items := []approvalReadiness{}
	for rows.Next() {
		var x approvalReadiness
		var module string
		if err := rows.Scan(&x.Code, &module, &x.Name, &x.Required, &x.HasRoute); err != nil {
			return err
		}
		if !enabled[module] {
			continue // 会社で使っていない機能の手続き
		}
		x.NeedsRoute = x.Required && !x.HasRoute
		items = append(items, x)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"items":         items,
		"can_configure": p.Has(rbac.PermApprovalRouteRead) && p.Has(rbac.PermApprovalRouteWrite),
	})
	return nil
}

