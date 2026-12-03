package server

import (
	"context"
	"database/sql"
	"errors"
	"net/http"

	"gyomu/app/internal/claim"
	"gyomu/app/internal/expense"
	"gyomu/app/internal/httpx"
	"gyomu/app/internal/inventory"
	"gyomu/app/internal/modules"
	"gyomu/app/internal/opsscope"
	"gyomu/app/internal/rbac"
)

// ---------------------------------------------------------------------------
// ものづくり・管理の記録の範囲（internal/opsscope）
//
// 案件・工程・原価・作業時間・在庫・備品・車両・クレームの一覧・詳細・検索・関連・出力・集計・ホーム・期限・ごみ箱・選択肢は、
// どれもここで作った範囲を使う（取得してから画面で隠すのではなく、SQL の条件で絞る）。
// 範囲の外の記録は「見つかりません」（404）として扱い、あることも知らせない。見られるが操作の権限の範囲の外なら 403（販売の伝票と同じ）。
// ---------------------------------------------------------------------------

// opsAccess は、ログイン中の人がその権限で扱える、ものづくり・管理の記録の範囲を返す（権限が無ければ何も扱えない範囲）。
func (s *Server) opsAccess(ctx context.Context, perm string) (opsscope.Access, error) {
	return opsscope.For(ctx, s.db.Read(), principalFrom(ctx), perm)
}

// opsFilter は、一覧の条件に入れる範囲（opsAccess のポインタ）を返す。
func (s *Server) opsFilter(ctx context.Context, perm string) (*opsscope.Access, error) {
	a, err := s.opsAccess(ctx, perm)
	if err != nil {
		return nil, err
	}
	return &a, nil
}

// requireOpsRecord は、記録 id が read の権限の範囲に入ることを確かめる（入らなければ「見つかりません」）。
// ops に操作の権限を並べると、その権限の範囲に入ることも確かめる（入らなければ 403）。
func (s *Server) requireOpsRecord(ctx context.Context, k opsscope.Kind, id int64, read string, ops ...string) error {
	a, err := s.opsAccess(ctx, read)
	if err != nil {
		return err
	}
	ok, err := opsscope.CanSee(ctx, s.db.Read(), k, id, a)
	if err != nil {
		return err
	}
	if !ok {
		return httpx.NotFound(k.Label())
	}
	for _, op := range ops {
		oa, err := s.opsAccess(ctx, op)
		if err != nil {
			return err
		}
		ok, err := opsscope.CanSee(ctx, s.db.Read(), k, id, oa)
		if err != nil {
			return err
		}
		if !ok {
			return httpx.Forbidden(k.Label() + "が、この操作の権限の範囲の外です。")
		}
	}
	return nil
}

// isNotFound は、「見つかりません」（404）の誤りかを返す。
func isNotFound(err error) bool {
	var api *httpx.APIError
	return errors.As(err, &api) && api.Status == http.StatusNotFound
}

// canOps は、記録 id が、持っている操作の権限 op の範囲に入るか（画面のボタンの出し分け用。権限が無ければ false）。
func (s *Server) canOps(ctx context.Context, k opsscope.Kind, id int64, op string) bool {
	if !principalFrom(ctx).Has(op) {
		return false
	}
	a, err := s.opsAccess(ctx, op)
	if err != nil {
		return false
	}
	ok, err := opsscope.CanSee(ctx, s.db.Read(), k, id, a)
	return err == nil && ok
}

// projectRefAccess は、ほかの記録（作業時間・在庫の増減と引当・経費の明細・クレーム）に載せる案件の番号・名前を見てよい範囲
// （案件の機能を会社で使っていて、案件を見る権限の範囲。受注の番号と同じ決まり）。
func (s *Server) projectRefAccess(ctx context.Context) (opsscope.Access, error) {
	on, err := modules.IsEnabled(ctx, s.db.Read(), modules.Project)
	if err != nil || !on {
		return opsscope.None(), err
	}
	return s.opsAccess(ctx, rbac.PermProjectRead)
}

// visibleProjects は、ids の案件のうち、見る人が番号・名前を見てよいものを返す。
func (s *Server) visibleProjects(ctx context.Context, ids []int64) (map[int64]bool, error) {
	if len(ids) == 0 {
		return map[int64]bool{}, nil
	}
	a, err := s.projectRefAccess(ctx)
	if err != nil {
		return nil, err
	}
	return opsscope.VisibleIDs(ctx, s.db.Read(), opsscope.Project, ids, a)
}

// projectRefFilter は、入力で案件を指定できる範囲（projectRefAccess）を、業務の入力に渡す形で返す。
// 範囲の外の案件は、業務の側で無い案件と同じ誤りにする（ほかの項目の確かめと同じ順・同じ文。有るかどうかを漏らさない）。
func (s *Server) projectRefFilter(ctx context.Context) (*opsscope.Access, error) {
	a, err := s.projectRefAccess(ctx)
	if err != nil {
		return nil, err
	}
	return &a, nil
}

// workLogWhere は、作業時間の記録を見てよい条件（別名 w は記録・e は社員・p は案件）を返す:
// 本人の分と、作業の記録の権限の範囲の社員の分のうち見られる案件のもの（opsscope.WorkLogClause）。
func (s *Server) workLogWhere(ctx context.Context) (string, []any, error) {
	vis, err := s.visibilityFor(ctx, rbac.PermWorkLog)
	if err != nil {
		return "", nil, err
	}
	pa, err := s.projectRefAccess(ctx)
	if err != nil {
		return "", nil, err
	}
	c, args := opsscope.WorkLogClause(vis, pa, "w", "e", "p")
	return c, args, nil
}

// requireWorkLog は、作業時間の記録 id を見てよいかを確かめる（本人の分か、範囲の社員の見られる案件の分。見られなければ 404）。
func (s *Server) requireWorkLog(ctx context.Context, id int64) error {
	where, args, err := s.workLogWhere(ctx)
	if err != nil {
		return err
	}
	var n int
	if err := s.db.Read().QueryRowContext(ctx, `SELECT COUNT(*) FROM work_log w JOIN employee e ON e.id = w.employee_id
        JOIN project p ON p.id = w.project_id WHERE w.id = ? AND w.deleted_at IS NULL AND (`+where+`)`,
		append([]any{id}, args...)...).Scan(&n); err != nil {
		return err
	}
	if n == 0 {
		return httpx.NotFound("作業の記録")
	}
	return nil
}

// hideMoveProjects は、見る人が見てよくない案件の番号・名前・ID を在庫の増減から外す（project_hidden。記録そのものは残す）。
// 品目の手元の数量は、すべての増減の合計のため、行は出したまま、案件の手がかりだけを外す。
func (s *Server) hideMoveProjects(ctx context.Context, list []inventory.Move) error {
	var ids []int64
	for _, m := range list {
		if m.ProjectID != nil {
			ids = append(ids, *m.ProjectID)
		}
	}
	visible, err := s.visibleProjects(ctx, ids)
	if err != nil {
		return err
	}
	for i := range list {
		if list[i].ProjectID != nil && !visible[*list[i].ProjectID] {
			list[i].ProjectID, list[i].ProjectNo, list[i].ProjectName, list[i].ProjectHidden = nil, "", "", true
		}
	}
	return nil
}

// hideAllocationProjects は、見る人が見てよくない案件の番号・名前・ID を在庫の引当から外す（project_hidden）。
func (s *Server) hideAllocationProjects(ctx context.Context, list []inventory.Allocation) error {
	var ids []int64
	for _, a := range list {
		if a.ProjectID != nil {
			ids = append(ids, *a.ProjectID)
		}
	}
	visible, err := s.visibleProjects(ctx, ids)
	if err != nil {
		return err
	}
	for i := range list {
		if list[i].ProjectID != nil && !visible[*list[i].ProjectID] {
			list[i].ProjectID, list[i].ProjectNo, list[i].ProjectName, list[i].ProjectHidden = nil, "", "", true
		}
	}
	return nil
}

// hideClaimProjects は、見る人が見てよくない案件の番号・ID をクレームから外す（project_hidden。ひも付けそのものは残す）。
func (s *Server) hideClaimProjects(ctx context.Context, list []claim.Claim) error {
	var ids []int64
	for _, c := range list {
		if c.ProjectID != nil {
			ids = append(ids, *c.ProjectID)
		}
	}
	visible, err := s.visibleProjects(ctx, ids)
	if err != nil {
		return err
	}
	for i := range list {
		if list[i].ProjectID != nil && !visible[*list[i].ProjectID] {
			list[i].ProjectID, list[i].ProjectNo, list[i].ProjectHidden = nil, "", true
		}
	}
	return nil
}

// hideExpenseProjects は、経費の明細の案件の番号・名前・ID を、見る人が見てよくない分だけ外す（project_hidden）。
// 本人の経費（own）は、自分で選んだ案件なので外さない（作業時間の記録と同じ決まり）。
func (s *Server) hideExpenseProjects(ctx context.Context, own bool, lines []expense.Line) error {
	if own {
		return nil
	}
	var ids []int64
	for _, l := range lines {
		if l.ProjectID != nil {
			ids = append(ids, *l.ProjectID)
		}
	}
	visible, err := s.visibleProjects(ctx, ids)
	if err != nil {
		return err
	}
	for i := range lines {
		if lines[i].ProjectID != nil && !visible[*lines[i].ProjectID] {
			lines[i].ProjectID, lines[i].ProjectNo, lines[i].ProjectName, lines[i].ProjectHidden = nil, "", "", true
		}
	}
	return nil
}

// projectDepartment は、案件の担当部署を決める。a はその操作（登録・変更）の権限の範囲。
//
// 指定があれば（set）、その部署があること・範囲で選べることを確かめる（nil は全社共通）。
// 指定が無ければ、責任者の部署 → 操作した人の部署 → 全社共通のうち、範囲で選べる最初のもの（販売の伝票の担当部署と同じ決まり）。
func (s *Server) projectDepartment(ctx context.Context, a opsscope.Access, set bool, dept, manager *int64) (*int64, error) {
	q := s.db.Read()
	if set {
		if dept != nil {
			var n int
			if err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM department WHERE id = ? AND deleted_at IS NULL`, *dept).Scan(&n); err != nil {
				return nil, err
			}
			if n == 0 {
				return nil, httpx.UnprocessableEntity("部署が見つかりません。選び直してください。").WithField("department_id", "部署が見つかりません。選び直してください。")
			}
		}
		if !a.AllowsAssign(dept) {
			return nil, httpx.UnprocessableEntity("この担当部署は選べません（役割の権限の範囲の外です）。").
				WithField("department_id", "この担当部署は選べません（役割の権限の範囲の外です）。自分が扱える部署か「全社共通」を選んでください。")
		}
		return dept, nil
	}
	var candidates []*int64
	if manager != nil && *manager > 0 {
		var d sql.NullInt64
		err := q.QueryRowContext(ctx, `SELECT department_id FROM employee WHERE id = ? AND deleted_at IS NULL`, *manager).Scan(&d)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
		if d.Valid {
			v := d.Int64
			candidates = append(candidates, &v)
		}
	}
	if own := a.OwnDepartment(); own != nil {
		candidates = append(candidates, own)
	}
	for _, d := range candidates {
		if a.AllowsAssign(d) {
			return d, nil
		}
	}
	if a.AllowsAssign(nil) {
		return nil, nil
	}
	return nil, httpx.Forbidden("案件を登録する権限がありません。")
}
