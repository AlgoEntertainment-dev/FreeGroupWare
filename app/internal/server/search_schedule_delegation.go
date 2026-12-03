package server

import (
	"context"
	"strconv"
	"strings"

	"gyomu/app/internal/rbac"
	"gyomu/app/internal/schedule"
	"gyomu/app/internal/search"
)

// searchScheduleDelegation は、横断検索の予定の見る権限に足す、予定の代理の条件
// （search.Providers.ScheduleDelegation。ev は schedule_event の別名）。
//
// 予定の画面（scheduleViewer → schedule.Viewer）と同じ Service.Grants を検索のたびに DB から読み、「非公開の予定の中身も見せる」
// （include_private）で任されている持ち主の、個人の予定だけを足す。予定の画面で中身が見える非公開の予定と同じ範囲になる。
// 取り消し・期限切れ・持ち主か代理の人の無効・削除・予定の機能や予定を見る権限を外したときは、次の検索から効かない。
func (s *Server) searchScheduleDelegation(ctx context.Context, p *rbac.Principal) (search.Pred, error) {
	none := search.Pred{Where: "1=0"}
	if p == nil {
		return none, nil
	}
	grants, err := s.schedule.Grants(ctx, p.UserID,
		schedule.Ability{Read: p.Has(rbac.PermScheduleRead), Create: p.Has(rbac.PermScheduleCreate)})
	if err != nil {
		return search.Pred{}, err
	}
	var owners []string
	for _, g := range schedule.GrantList(grants) {
		if g.IncludePrivate {
			owners = append(owners, strconv.FormatInt(g.OwnerEmployeeID, 10))
		}
	}
	if len(owners) == 0 {
		return none, nil
	}
	return search.Pred{
		Where: "ev.scope = '" + schedule.ScopePersonal + "' AND ev.owner_employee_id IN (SELECT value FROM json_each(?))",
		Args:  []any{"[" + strings.Join(owners, ",") + "]"},
	}, nil
}
