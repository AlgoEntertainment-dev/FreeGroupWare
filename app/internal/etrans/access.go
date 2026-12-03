package etrans

import (
	"context"
	"sort"
	"strings"

	"gyomu/app/internal/rbac"
	"gyomu/app/internal/store"
)

// Access は、ログイン中の人が扱える電子取引データの範囲とできる操作。
//
// 見られる範囲は、記録の担当部署と、役割の範囲（全社・自部署・自部署と配下・自分のみ）で決まる。
// 範囲の外の記録は「見つかりません」（404）として扱い、あることも知らせない。
type Access struct {
	// Granted は、見る権限を持っているか
	Granted bool
	// All は全社（絞り込み不要）
	All bool
	// Departments は見られる部署（All が false のとき）。空なら、全社共通の記録と自分が登録したものだけ
	Departments []int64
	// UserID は、範囲が「自分のみ」のときに自分の登録した記録を見るための利用者
	UserID int64
	// SelfOnly は、範囲が「自分のみ」（自分が登録したものだけ）
	SelfOnly bool

	// できる操作
	CanCreate  bool
	CanCorrect bool
	CanDelete  bool
	CanExport  bool
	CanSetting bool

	// ownDept は、登録するときに担当部署へ選べる部署（全社の人は all）
	own []int64
}

// ResolveAccess は、ログイン中の人の範囲を求める。
func ResolveAccess(ctx context.Context, q store.Queryer, p *rbac.Principal) (Access, error) {
	a := Access{}
	if p == nil {
		return a, nil
	}
	a.UserID = p.UserID
	scope, ok := p.Can(PermRead)
	if !ok {
		return a, nil
	}
	a.Granted = true
	a.CanCreate = p.Has(PermCreate)
	a.CanCorrect = p.Has(PermCorrect)
	a.CanDelete = p.Has(PermDelete)
	a.CanExport = p.Has(PermExport)
	a.CanSetting = p.Has(PermSetting)

	switch scope {
	case rbac.ScopeAll:
		a.All = true
		return a, nil
	case rbac.ScopeSelf:
		a.SelfOnly = true
		return a, nil
	case rbac.ScopeDepartment:
		if p.DepartmentID != nil {
			a.Departments = []int64{*p.DepartmentID}
			a.own = []int64{*p.DepartmentID}
		}
		return a, nil
	case rbac.ScopeDepartmentTree:
		if p.DepartmentID == nil {
			return a, nil
		}
		ids, err := rbac.DescendantDepartmentIDs(ctx, q, *p.DepartmentID)
		if err != nil {
			return a, err
		}
		sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
		a.Departments, a.own = ids, ids
		return a, nil
	}
	return a, nil
}

// Clause は、電子取引データの表 alias に対する WHERE の条件とその引数を返す（いつも非空の条件）。
// alias は呼ぶ側がリテラルで渡すこと（外から来た値を渡さない）。
func (a Access) Clause(alias string) (string, []any) {
	if !a.Granted {
		return "1=0", nil
	}
	col := func(name string) string {
		if alias == "" {
			return name
		}
		return alias + "." + name
	}
	if a.All {
		return "1=1", nil
	}
	// 自分が登録したものは、どの範囲でも見られる（担当部署が空の記録も、登録した本人には見える）
	own := col("created_by") + " = ?"
	args := []any{a.UserID}
	if a.SelfOnly {
		return "(" + own + ")", args
	}
	if len(a.Departments) == 0 {
		// 部署が決まっていない人は、全社共通の記録と自分の登録したものだけ
		return "(" + own + " OR " + col("department_id") + " IS NULL)", args
	}
	ph := make([]string, len(a.Departments))
	for i, id := range a.Departments {
		ph[i] = "?"
		args = append(args, id)
	}
	return "(" + own + " OR " + col("department_id") + " IS NULL OR " +
		col("department_id") + " IN (" + strings.Join(ph, ",") + "))", args
}

// AllowsDepartment は、登録・訂正でその部署を担当部署に選べるかを返す（全社共通＝nil はだれでも選べる）。
func (a Access) AllowsDepartment(dept *int64) bool {
	if !a.Granted {
		return false
	}
	if a.All || dept == nil {
		return true
	}
	for _, id := range a.own {
		if id == *dept {
			return true
		}
	}
	return false
}

// AssignableDepartments は、担当部署に選べる部署（all なら全部署）。
func (a Access) AssignableDepartments() (all bool, ids []int64) {
	if a.All {
		return true, nil
	}
	return false, append([]int64{}, a.own...)
}
