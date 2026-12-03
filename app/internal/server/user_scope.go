package server

// 利用者（app_user）の口に、「ユーザーの管理」の範囲を当てる。
//
// これまでは権限だけで決めていた（個別に任せた「ユーザーの管理」の範囲が、役割から推し量ると「自分のみ」になり、
// 任せた人が自分以外を扱えなくなるため）。範囲をはっきり持たせたので、ここで当てる。
//
//	決め（社員の口と同じ）
//	  - 範囲の外の利用者は、無い利用者と同じ「見つかりません」（404）。有るかどうかを知らせない。
//	    どの口でも、いまと同じ「見つかりません」を返す（403 と 404 の違いからも分からないようにする）
//	  - 一覧・検索にも出さない（画面で隠すのではなく、SQL で絞って送らない）
//	  - 範囲の中でも、管理者の役割の人・自分より広い権限を持つ人への操作は、これまでどおり privilege.go が断る

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"gyomu/app/internal/httpx"
	"gyomu/app/internal/rbac"
	"gyomu/app/internal/store"
)

// manageSet は、いま操作している人が「ユーザーの管理」をしてよい相手の範囲。
func (s *Server) manageSet(ctx context.Context) (rbac.ManageSet, error) {
	p := principalFrom(ctx)
	if p == nil {
		return rbac.ManageSet{}, httpx.Unauthorized()
	}
	scope, err := rbac.LoadManageScope(ctx, s.db.Read(), p)
	if err != nil {
		return rbac.ManageSet{}, err
	}
	return scope.Resolve(ctx, s.db.Read(), p)
}

// userInManageScope は、その利用者を扱ってよいかを返す。
//
// 無い利用者も false を返す（「無い」と「範囲の外」を呼ぶ側から区別できないようにする）。
// 範囲を求める仕事（役割・部署の解決）は、どちらでも同じだけ行う。
func (s *Server) userInManageScope(ctx context.Context, q store.Queryer, id int64) (bool, error) {
	return s.userInManageScopeIn(ctx, q, id, false)
}

// userInManageScopeIn は、ごみ箱に入っている利用者も見るかを選べる userInManageScope。
//
// 削除の口では、すでにごみ箱にある利用者も「扱ってよい人」として扱う（そのごみ箱の記録を見られる人には、
// すでにごみ箱にあることを知らせる）。見られない人には、無い利用者と同じ答えのまま。
func (s *Server) userInManageScopeIn(ctx context.Context, q store.Queryer, id int64, includeTrashed bool) (bool, error) {
	set, err := s.manageSet(ctx)
	if err != nil {
		return false, err
	}
	cond, args := set.Clause("u.id", "e.department_id")
	alive := "u.deleted_at IS NULL AND "
	if includeTrashed {
		alive = ""
	}
	var one int
	err = q.QueryRowContext(ctx, `
        SELECT 1 FROM app_user u
        LEFT JOIN employee e ON e.id = u.employee_id AND e.deleted_at IS NULL
        WHERE u.id = ? AND `+alive+cond,
		append([]any{id}, args...)...).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

// requireUserInScope は、範囲の外（と無い利用者）を、その口の「見つかりません」にする。
// notFound には、その口が今まで返してきた「見つかりません」を渡す（応答を同じにするため）。
func (s *Server) requireUserInScope(ctx context.Context, q store.Queryer, id int64, notFound error) error {
	ok, err := s.userInManageScope(ctx, q, id)
	if err != nil {
		return err
	}
	if !ok {
		return notFound
	}
	return nil
}

// requireUserInScopeForDelete は、削除の口の確かめ（すでにごみ箱にある利用者も、見られる人には同じ答えを返す）。
func (s *Server) requireUserInScopeForDelete(ctx context.Context, q store.Queryer, id int64, notFound error) error {
	ok, err := s.userInManageScopeIn(ctx, q, id, true)
	if err != nil {
		return err
	}
	if !ok {
		return notFound
	}
	return nil
}

// manageAllowsDepartment は、その部署の人を扱ってよいかを確かめる（部署を決めない利用者は、全社を任された人だけ）。
// 利用者の登録・社員のひも付けの変更で使う（範囲の外へ移して、見えなくしないため）。
func (s *Server) manageAllowsEmployee(ctx context.Context, employeeID *int64, what string) error {
	set, err := s.manageSet(ctx)
	if err != nil {
		return err
	}
	if set.All {
		return nil
	}
	if employeeID == nil {
		return httpx.UnprocessableEntity("社員を選んでください。").
			WithField("employee_id", fmt.Sprintf("社員にひも付かない利用者を%sできるのは、全社を任された人だけです。", what))
	}
	var dept sql.NullInt64
	err = s.db.Read().QueryRowContext(ctx,
		`SELECT department_id FROM employee WHERE id = ? AND deleted_at IS NULL`, *employeeID).Scan(&dept)
	if errors.Is(err, sql.ErrNoRows) {
		return httpx.NotFound("社員")
	}
	if err != nil {
		return err
	}
	var dp *int64
	if dept.Valid {
		v := dept.Int64
		dp = &v
	}
	if set.AllowsDepartment(dp) {
		return nil
	}
	return httpx.UnprocessableEntity("この社員は、あなたが任されている範囲の外です。").
		WithField("employee_id", fmt.Sprintf("あなたが任されている部署の社員だけを%sできます。", what))
}

// userEmployeeID は、利用者にひも付く社員（無ければ nil）。
func userEmployeeID(ctx context.Context, q store.Queryer, userID int64) (*int64, error) {
	var emp sql.NullInt64
	err := q.QueryRowContext(ctx, `SELECT employee_id FROM app_user WHERE id = ? AND deleted_at IS NULL`, userID).Scan(&emp)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, store.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if !emp.Valid {
		return nil, nil
	}
	v := emp.Int64
	return &v, nil
}

// sameEmployee は、2 つの社員の指定が同じか（どちらも決めていないときも同じ）。
func sameEmployee(a, b *int64) bool {
	switch {
	case a == nil && b == nil:
		return true
	case a == nil || b == nil:
		return false
	}
	return *a == *b
}

// userNotFound は、ユーザーの口の「見つかりません」（handleUnlockUser・ログイン中の端末と同じ文）。
func userNotFound() error { return httpx.NotFound("ユーザー") }

// recordNotFound は、store.ErrNotFound と同じ「見つかりません」（変更・削除・パスワードの再設定と同じ文）。
func recordNotFound() error { return store.ErrNotFound }
