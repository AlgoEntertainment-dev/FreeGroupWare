package rbac

// 「ユーザーの管理」の範囲の組み立て。SQL の条件と、扱ってよいかの判断。

import (
	"strings"
	"testing"
)

func TestManageScopeNormalize(t *testing.T) {
	m := ManageScope{Kind: ManageDepartments, DepartmentIDs: []int64{3, 1, 3, 0}, UserIDs: []int64{9}}.Normalize()
	if len(m.DepartmentIDs) != 2 || m.DepartmentIDs[0] != 1 || m.DepartmentIDs[1] != 3 {
		t.Errorf("部署の並べ替え・重なりの除きが効いていません: %v", m.DepartmentIDs)
	}
	if m.UserIDs != nil {
		t.Errorf("指定部署のときは、人の指定を残しません: %v", m.UserIDs)
	}
	u := ManageScope{Kind: ManageUsers, DepartmentIDs: []int64{1}, UserIDs: []int64{5, 5}}.Normalize()
	if len(u.UserIDs) != 1 || u.DepartmentIDs != nil {
		t.Errorf("指定利用者のときの片付けが効いていません: %+v", u)
	}
	if a := (ManageScope{Kind: ManageAll, DepartmentIDs: []int64{1}}).Normalize(); a.DepartmentIDs != nil {
		t.Error("全社のときは、部署の指定を残しません")
	}
}

// SQL の条件は、必ず自分を含み、範囲が空なら 1 件も返さない。
func TestManageSetClause(t *testing.T) {
	all := ManageSet{All: true}
	if cond, args := all.Clause("u.id", "e.department_id"); cond != "1=1" || len(args) != 0 {
		t.Errorf("全社の条件: %q %v", cond, args)
	}
	empty := ManageSet{}
	if cond, _ := empty.Clause("u.id", "e.department_id"); cond != "1=0" {
		t.Errorf("何も任されていない人の条件: %q（1 件も返さないはず）", cond)
	}
	set := ManageSet{DepartmentIDs: []int64{2, 3}, UserIDs: []int64{7}, SelfUserID: 11}
	cond, args := set.Clause("u.id", "e.department_id")
	if !strings.Contains(cond, "u.id = ?") || !strings.Contains(cond, "e.department_id IN (?,?)") || !strings.Contains(cond, "u.id IN (?)") {
		t.Errorf("条件の組み立て: %q", cond)
	}
	if len(args) != 4 || args[0] != int64(11) {
		t.Errorf("条件に渡す値: %v（自分・部署・人の順のはず）", args)
	}
}

// 扱ってよいかの判断（部署の決まっていない人は、全社の人だけが扱える）。
func TestManageSetAllowsUser(t *testing.T) {
	dept := int64(2)
	other := int64(9)
	set := ManageSet{DepartmentIDs: []int64{2}, UserIDs: []int64{7}, SelfUserID: 11}
	for _, c := range []struct {
		name string
		id   int64
		dept *int64
		want bool
	}{
		{"自分", 11, nil, true},
		{"名指しの人", 7, &other, true},
		{"範囲の部署の人", 5, &dept, true},
		{"ほかの部署の人", 5, &other, false},
		{"部署の決まっていない人", 5, nil, false},
	} {
		if got := set.AllowsUser(c.id, c.dept); got != c.want {
			t.Errorf("%s: %v（%v のはず）", c.name, got, c.want)
		}
	}
	if !(ManageSet{All: true}).AllowsUser(5, nil) {
		t.Error("全社の人は、部署の決まっていない人も扱えるはず")
	}
}

// 役割の範囲から決まる「ユーザーの管理」の範囲。
func TestRoleManageScopeMapping(t *testing.T) {
	for scope, want := range map[Scope]ManageKind{
		ScopeAll:            ManageAll,
		ScopeDepartmentTree: ManageOwnDeptTree,
		ScopeDepartment:     ManageOwnDept,
		ScopeSelf:           ManageNone,
	} {
		p := &Principal{UserID: 1, perms: map[string]Scope{PermUserUpdate: scope}}
		if got := roleManageScope(p).Kind; got != want {
			t.Errorf("役割の範囲 %s → %s（%s のはず）", scope, got, want)
		}
	}
	// 「ユーザーの管理」の権限が無ければ、だれも扱えない
	if got := roleManageScope(&Principal{UserID: 1, perms: map[string]Scope{PermEmployeeRead: ScopeAll}}).Kind; got != ManageNone {
		t.Errorf("ユーザーの権限が無い人: %s（none のはず）", got)
	}
}
