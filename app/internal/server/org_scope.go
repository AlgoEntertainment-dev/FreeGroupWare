package server

// 社員の登録・変更・削除の口に、役割の見る範囲・操作の範囲を当てる（R-25）。
//
//   - 見る範囲の外の社員は、無い社員と同じ「見つかりません」（404）。有るかどうかを知らせない
//   - 見られるが、その操作の権限（社員を変える・削除する）の範囲の外なら 403
//   - 部署を移すとき・登録するときは、その部署も、その操作の権限の範囲でなければ断る（範囲の外へ移して見えなくしない）
//
// ユーザー（app_user）の登録・変更・削除は、いまも権限だけで決めている（範囲を当てると、個別に任せた「ユーザーの管理」が
// 自分だけになるため）。

import (
	"context"
	"database/sql"
	"errors"

	"gyomu/app/internal/httpx"
	"gyomu/app/internal/rbac"
)

// employeeVisible は、社員が「社員を見る」範囲に入るかを確かめる（その権限を持たない人は、この確かめをしない。操作の権限の範囲で決める）。
func (s *Server) employeeVisible(ctx context.Context, employeeID int64) error {
	if p := principalFrom(ctx); p == nil || !p.Has(rbac.PermEmployeeRead) {
		return nil
	}
	return s.employeeInScope(ctx, rbac.PermEmployeeRead, employeeID)
}

// employeeWritable は、社員が、その操作の権限の範囲に入るかを確かめる（見られるが範囲の外なら 403）。
func (s *Server) employeeWritable(ctx context.Context, perm, what string, employeeID int64) error {
	if err := s.employeeInScope(ctx, perm, employeeID); err != nil {
		if isNotFound(err) {
			return httpx.Forbidden("この社員は、" + what + "権限の範囲の外です。")
		}
		return err
	}
	return nil
}

// departmentWritable は、選んだ部署が、その操作の権限の範囲に入るかを確かめる（部署を決めないときは、範囲が「全社」の人だけ）。
func (s *Server) departmentWritable(ctx context.Context, perm, what string, dept *int64) error {
	vis, err := s.visibilityFor(ctx, perm)
	if err != nil {
		return err
	}
	if vis.All || vis.AllowsDepartment(dept) {
		return nil
	}
	return httpx.Forbidden("この部署は、"+what+"権限の範囲の外です。").
		WithField("department_id", "権限の範囲の部署を選んでください（部署を決めない社員は、範囲が「全社」の人だけが登録できます）。")
}

// employeeDepartment は、社員のいまの部署（無ければ nil）。無い社員は「見つかりません」。
func (s *Server) employeeDepartment(ctx context.Context, employeeID int64) (*int64, error) {
	var dept sql.NullInt64
	err := s.db.Read().QueryRowContext(ctx, `SELECT department_id FROM employee WHERE id = ? AND deleted_at IS NULL`, employeeID).Scan(&dept)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, httpx.NotFound("社員")
	}
	if err != nil {
		return nil, err
	}
	if !dept.Valid {
		return nil, nil
	}
	v := dept.Int64
	return &v, nil
}

// sameDepartment は、2 つの部署の指定が同じか（どちらも決めていないときも同じ）。
func sameDepartment(a, b *int64) bool {
	switch {
	case a == nil && b == nil:
		return true
	case a == nil || b == nil:
		return false
	}
	return *a == *b
}
