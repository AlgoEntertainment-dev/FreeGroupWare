package opsscope_test

import (
	"context"
	"strings"
	"testing"

	"gyomu/app/internal/opsscope"
	"gyomu/app/internal/rbac"
	"gyomu/app/internal/store"
	"gyomu/app/internal/testfixture"
)

var allKinds = []opsscope.Kind{
	opsscope.Project, opsscope.Equipment, opsscope.Vehicle, opsscope.VehicleLog, opsscope.Item, opsscope.Claim,
}

// 範囲を渡し忘れた（ゼロ値）・権限の無い範囲では、何も見えず、部署も選べないこと。
func TestZeroAccessSeesNothing(t *testing.T) {
	var a opsscope.Access
	for _, k := range allKinds {
		if c, args := a.Clause(k, "x"); c != "1=0" || len(args) != 0 {
			t.Errorf("%s: ゼロ値の条件が %q %v", k, c, args)
		}
	}
	if a.AllowsAssign(nil) || a.Granted() {
		t.Error("ゼロ値の範囲で部署を選べてしまいます")
	}
	full := opsscope.Full()
	if c, _ := full.Clause(opsscope.Project, "p"); c != "1=1" || !full.AllowsAssign(nil) || !full.IsAll() {
		t.Errorf("全社の範囲の条件が %q", c)
	}
}

// 利用者の入力が別名に入ると SQL を組み立てられてしまうため、別名は決まった形だけ受け付けること。
func TestClauseRejectsUnsafeAlias(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Error("不正な別名で条件を作れてしまいます")
		}
	}()
	opsscope.Full().Clause(opsscope.Project, "p; DROP TABLE project")
}

type env struct {
	ctx        context.Context
	db         *store.DB
	d1, d2     int64 // 営業部・製造部
	e1, e2, e3 int64 // 佐藤（営業部）・田中（製造部）・部署の無い社員
	u1, u2, u3 int64 // 佐藤・田中・社員にひも付かない人
}

func newEnv(t *testing.T) *env {
	t.Helper()
	db := testfixture.NewDB(t)
	testfixture.Company(t, db, "テスト工務店株式会社")
	e := &env{ctx: context.Background(), db: db}
	e.d1 = testfixture.Department(t, db, "S", "営業部", 0)
	e.d2 = testfixture.Department(t, db, "M", "製造部", 0)
	e.e1 = testfixture.Employee(t, db, "001", "佐藤", "一郎", e.d1)
	e.e2 = testfixture.Employee(t, db, "002", "田中", "二郎", e.d2)
	e.e3 = testfixture.Employee(t, db, "003", "無所", "三郎", 0)
	e.u1 = testfixture.User(t, db, "sato", "佐藤", e.e1, "employee")
	e.u2 = testfixture.User(t, db, "tanaka", "田中", e.e2, "employee")
	e.u3 = testfixture.User(t, db, "nodept", "部署なし", 0, "employee")
	return e
}

func (e *env) exec(t *testing.T, q string, args ...any) int64 {
	t.Helper()
	res, err := e.db.Write().ExecContext(e.ctx, q, args...)
	if err != nil {
		t.Fatalf("%v\n%s", err, q)
	}
	id, _ := res.LastInsertId()
	return id
}

func (e *env) setScope(t *testing.T, perm, scope string) {
	t.Helper()
	e.exec(t, `DELETE FROM role_permission WHERE permission = ? AND role_id = (SELECT id FROM role WHERE code = 'employee')`, perm)
	e.exec(t, `INSERT INTO role_permission (role_id, permission, scope) SELECT id, ?, ? FROM role WHERE code = 'employee'`, perm, scope)
}

func (e *env) access(t *testing.T, userID int64, perm string) opsscope.Access {
	t.Helper()
	p, err := rbac.LoadPrincipal(e.ctx, e.db.Read(), userID)
	if err != nil {
		t.Fatal(err)
	}
	a, err := opsscope.For(e.ctx, e.db.Read(), p, perm)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func (e *env) visible(t *testing.T, k opsscope.Kind, a opsscope.Access, ids ...int64) map[int64]bool {
	t.Helper()
	out := map[int64]bool{}
	for _, id := range ids {
		ok, err := opsscope.CanSee(e.ctx, e.db.Read(), k, id, a)
		if err != nil {
			t.Fatal(err)
		}
		out[id] = ok
	}
	// まとめて確かめても、1 件ずつと同じになること
	many, err := opsscope.VisibleIDs(e.ctx, e.db.Read(), k, ids, a)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range ids {
		if many[id] != out[id] {
			t.Errorf("%s %d: CanSee と VisibleIDs が違います（%v・%v）", k, id, out[id], many[id])
		}
	}
	return out
}

func (e *env) project(t *testing.T, no string, dept, manager any, createdBy int64) int64 {
	t.Helper()
	return e.exec(t, `INSERT INTO project (project_no, name, department_id, manager_employee_id, status, created_at, created_by, updated_at)
        VALUES (?, ?, ?, ?, 'active', '2026-09-01T00:00:00Z', ?, '2026-09-01T00:00:00Z')`, no, "案件"+no, dept, manager, createdBy)
}

// 案件: 自部署の範囲では「自部署の案件・全社共通・自分の案件（責任者・作成者・工程の担当）」だけが見え、
// 自分のみの範囲では全社共通も見えないこと。部署の無い人は、全社共通と自分の案件だけ。
func TestProjectScopes(t *testing.T) {
	e := newEnv(t)
	sales := e.project(t, "P1", e.d1, nil, 9999)
	mfg := e.project(t, "P2", e.d2, nil, 9999)
	shared := e.project(t, "P3", nil, nil, 9999)
	managed := e.project(t, "P4", e.d2, e.e1, 9999)    // 製造部だが責任者は佐藤
	created := e.project(t, "P5", e.d2, nil, e.u1)     // 製造部だが作ったのは佐藤
	assigned := e.project(t, "P6", e.d2, nil, 9999)    // 製造部だが佐藤が工程の担当
	deletedTask := e.project(t, "P7", e.d2, nil, 9999) // 佐藤の工程はごみ箱の中
	e.exec(t, `INSERT INTO process_task (project_id, name, assignee_employee_id, planned_start_on, planned_end_on, created_at, updated_at)
        VALUES (?, '組立', ?, '2026-09-01', '2026-09-02', '2026-09-01T00:00:00Z', '2026-09-01T00:00:00Z')`, assigned, e.e1)
	e.exec(t, `INSERT INTO process_task (project_id, name, assignee_employee_id, planned_start_on, planned_end_on, created_at, updated_at, deleted_at)
        VALUES (?, '塗装', ?, '2026-09-01', '2026-09-02', '2026-09-01T00:00:00Z', '2026-09-01T00:00:00Z', '2026-09-02T00:00:00Z')`, deletedTask, e.e1)
	ids := []int64{sales, mfg, shared, managed, created, assigned, deletedTask}

	e.setScope(t, rbac.PermProjectRead, "department")
	got := e.visible(t, opsscope.Project, e.access(t, e.u1, rbac.PermProjectRead), ids...)
	want := map[int64]bool{sales: true, shared: true, managed: true, created: true, assigned: true}
	for _, id := range ids {
		if got[id] != want[id] {
			t.Errorf("自部署の範囲（営業部の佐藤）: 案件 %d が %v（期待 %v）", id, got[id], want[id])
		}
	}
	got = e.visible(t, opsscope.Project, e.access(t, e.u2, rbac.PermProjectRead), ids...)
	want = map[int64]bool{mfg: true, shared: true, managed: true, created: true, assigned: true, deletedTask: true}
	for _, id := range ids {
		if got[id] != want[id] {
			t.Errorf("自部署の範囲（製造部の田中）: 案件 %d が %v（期待 %v）", id, got[id], want[id])
		}
	}
	got = e.visible(t, opsscope.Project, e.access(t, e.u3, rbac.PermProjectRead), ids...)
	want = map[int64]bool{shared: true}
	for _, id := range ids {
		if got[id] != want[id] {
			t.Errorf("部署の無い人: 案件 %d が %v（期待 %v）", id, got[id], want[id])
		}
	}

	e.setScope(t, rbac.PermProjectRead, "self")
	got = e.visible(t, opsscope.Project, e.access(t, e.u1, rbac.PermProjectRead), ids...)
	want = map[int64]bool{managed: true, created: true, assigned: true}
	for _, id := range ids {
		if got[id] != want[id] {
			t.Errorf("自分のみの範囲: 案件 %d が %v（期待 %v）", id, got[id], want[id])
		}
	}

	// 部署に選べる範囲（販売の担当部署と同じ決まり）
	e.setScope(t, rbac.PermProjectCreate, "department")
	a := e.access(t, e.u1, rbac.PermProjectCreate)
	if !a.AllowsAssign(&e.d1) || a.AllowsAssign(&e.d2) || !a.AllowsAssign(nil) {
		t.Error("自部署の範囲で、ほかの部署を案件の部署に選べてしまいます（または自部署・全社共通を選べません）")
	}
}

// 部署の列を持たない種類: 備品は管理する人の部署、運転の記録は運転した人の部署、クレームは担当者（無ければ受け付けた人）の部署で判定し、
// 部署が決まらないものは全社共通になること。車両・品目はいつも全社共通（自分のみの範囲では自分のものだけ）。
func TestDepartmentlessKinds(t *testing.T) {
	e := newEnv(t)
	now := "2026-09-01T00:00:00Z"
	eqSales := e.exec(t, `INSERT INTO equipment (code, name, manager_employee_id, created_at, updated_at) VALUES ('B1', '工具1', ?, ?, ?)`, e.e1, now, now)
	eqMfg := e.exec(t, `INSERT INTO equipment (code, name, manager_employee_id, created_at, updated_at) VALUES ('B2', '工具2', ?, ?, ?)`, e.e2, now, now)
	eqNone := e.exec(t, `INSERT INTO equipment (code, name, created_at, updated_at) VALUES ('B3', '工具3', ?, ?)`, now, now)
	eqNoDept := e.exec(t, `INSERT INTO equipment (code, name, manager_employee_id, created_at, updated_at) VALUES ('B4', '工具4', ?, ?, ?)`, e.e3, now, now)
	eqLent := e.exec(t, `INSERT INTO equipment (code, name, manager_employee_id, created_at, updated_at) VALUES ('B5', '工具5', ?, ?, ?)`, e.e2, now, now)
	e.exec(t, `INSERT INTO equipment_loan (equipment_id, employee_id, lent_on, returned_on, created_at) VALUES (?, ?, '2026-08-01', '2026-08-02', ?)`, eqLent, e.e1, now)

	vh1 := e.exec(t, `INSERT INTO vehicle (name, created_at, updated_at) VALUES ('営業車1', ?, ?)`, now, now)
	vh2 := e.exec(t, `INSERT INTO vehicle (name, created_at, updated_at) VALUES ('営業車2', ?, ?)`, now, now)
	logSales := e.exec(t, `INSERT INTO vehicle_log (vehicle_id, employee_id, driven_on, start_km, end_km, created_at) VALUES (?, ?, '2026-09-01', 1, 2, ?)`, vh1, e.e1, now)
	logMfg := e.exec(t, `INSERT INTO vehicle_log (vehicle_id, employee_id, driven_on, start_km, end_km, created_at) VALUES (?, ?, '2026-09-01', 2, 3, ?)`, vh2, e.e2, now)
	logNone := e.exec(t, `INSERT INTO vehicle_log (vehicle_id, driven_on, start_km, end_km, created_at) VALUES (?, '2026-09-01', 3, 4, ?)`, vh2, now)

	itMine := e.exec(t, `INSERT INTO item (code, name, created_at, created_by, updated_at) VALUES ('M1', 'ねじ', ?, ?, ?)`, now, e.u1, now)
	itOther := e.exec(t, `INSERT INTO item (code, name, created_at, created_by, updated_at) VALUES ('M2', 'くぎ', ?, ?, ?)`, now, e.u2, now)

	clSales := e.exec(t, `INSERT INTO claim (claim_no, received_on, title, assignee_employee_id, created_at, updated_at) VALUES ('C1', '2026-09-01', 'a', ?, ?, ?)`, e.e1, now, now)
	clMfg := e.exec(t, `INSERT INTO claim (claim_no, received_on, title, assignee_employee_id, created_at, updated_at) VALUES ('C2', '2026-09-01', 'b', ?, ?, ?)`, e.e2, now, now)
	clRecv := e.exec(t, `INSERT INTO claim (claim_no, received_on, title, received_by_employee_id, created_at, updated_at) VALUES ('C3', '2026-09-01', 'c', ?, ?, ?)`, e.e2, now, now)
	clNone := e.exec(t, `INSERT INTO claim (claim_no, received_on, title, created_at, updated_at) VALUES ('C4', '2026-09-01', 'd', ?, ?)`, now, now)

	check := func(label string, k opsscope.Kind, perm string, user int64, want map[int64]bool, ids ...int64) {
		t.Helper()
		got := e.visible(t, k, e.access(t, user, perm), ids...)
		for _, id := range ids {
			if got[id] != want[id] {
				t.Errorf("%s: %s %d が %v（期待 %v）", label, k, id, got[id], want[id])
			}
		}
	}
	for _, perm := range []string{rbac.PermEquipmentRead, rbac.PermVehicleRead, rbac.PermItemRead, rbac.PermClaimRead} {
		e.setScope(t, perm, "department")
	}
	eqs := []int64{eqSales, eqMfg, eqNone, eqNoDept, eqLent}
	check("備品・自部署（佐藤）", opsscope.Equipment, rbac.PermEquipmentRead, e.u1,
		map[int64]bool{eqSales: true, eqNone: true, eqNoDept: true, eqLent: true}, eqs...)
	check("備品・自部署（田中）", opsscope.Equipment, rbac.PermEquipmentRead, e.u2,
		map[int64]bool{eqMfg: true, eqNone: true, eqNoDept: true, eqLent: true}, eqs...)
	check("車両・自部署", opsscope.Vehicle, rbac.PermVehicleRead, e.u2, map[int64]bool{vh1: true, vh2: true}, vh1, vh2)
	check("運転の記録・自部署（佐藤）", opsscope.VehicleLog, rbac.PermVehicleRead, e.u1,
		map[int64]bool{logSales: true, logNone: true}, logSales, logMfg, logNone)
	check("品目・自部署", opsscope.Item, rbac.PermItemRead, e.u2, map[int64]bool{itMine: true, itOther: true}, itMine, itOther)
	cls := []int64{clSales, clMfg, clRecv, clNone}
	check("クレーム・自部署（佐藤）", opsscope.Claim, rbac.PermClaimRead, e.u1, map[int64]bool{clSales: true, clNone: true}, cls...)
	check("クレーム・自部署（田中）", opsscope.Claim, rbac.PermClaimRead, e.u2,
		map[int64]bool{clMfg: true, clRecv: true, clNone: true}, cls...)
	check("クレーム・部署の無い人", opsscope.Claim, rbac.PermClaimRead, e.u3, map[int64]bool{clNone: true}, cls...)

	for _, perm := range []string{rbac.PermEquipmentRead, rbac.PermVehicleRead, rbac.PermItemRead, rbac.PermClaimRead} {
		e.setScope(t, perm, "self")
	}
	check("備品・自分のみ（佐藤）", opsscope.Equipment, rbac.PermEquipmentRead, e.u1, map[int64]bool{eqSales: true, eqLent: true}, eqs...)
	check("車両・自分のみ（佐藤）", opsscope.Vehicle, rbac.PermVehicleRead, e.u1, map[int64]bool{vh1: true}, vh1, vh2)
	check("運転の記録・自分のみ（佐藤）", opsscope.VehicleLog, rbac.PermVehicleRead, e.u1, map[int64]bool{logSales: true}, logSales, logMfg, logNone)
	check("品目・自分のみ（佐藤）", opsscope.Item, rbac.PermItemRead, e.u1, map[int64]bool{itMine: true}, itMine, itOther)
	check("クレーム・自分のみ（田中）", opsscope.Claim, rbac.PermClaimRead, e.u2, map[int64]bool{clMfg: true, clRecv: true}, cls...)
	check("クレーム・自分のみ（社員にひも付かない人）", opsscope.Claim, rbac.PermClaimRead, e.u3, map[int64]bool{}, cls...)
}

// 作業時間の記録: 本人の分はいつも見え、ほかの人の分は、作業の記録の範囲の社員で、かつ案件を見る範囲の案件のものだけ見えること。
func TestWorkLogClause(t *testing.T) {
	e := newEnv(t)
	e2b := testfixture.Employee(t, e.db, "004", "田中", "四郎", e.d2)
	now := "2026-09-01T00:00:00Z"
	pSales := e.project(t, "P1", e.d1, nil, 9999)
	pMfg := e.project(t, "P2", e.d2, nil, 9999)
	add := func(emp, project int64) int64 {
		return e.exec(t, `INSERT INTO work_log (employee_id, work_date, project_id, minutes, created_at) VALUES (?, '2026-09-01', ?, 30, ?)`, emp, project, now)
	}
	mineOnSales := add(e.e2, pSales) // 田中が営業部の案件に記録した
	mateOnMfg := add(e2b, pMfg)      // 製造部の同僚が製造部の案件に
	mateOnSales := add(e2b, pSales)  // 製造部の同僚が営業部の案件に
	otherOnSales := add(e.e1, pSales)

	e.setScope(t, rbac.PermWorkLog, "department")
	e.setScope(t, rbac.PermProjectRead, "department")
	p, err := rbac.LoadPrincipal(e.ctx, e.db.Read(), e.u2)
	if err != nil {
		t.Fatal(err)
	}
	vis, err := p.Resolve(e.ctx, e.db.Read(), rbac.ScopeDepartment)
	if err != nil {
		t.Fatal(err)
	}
	c, args := opsscope.WorkLogClause(vis, e.access(t, e.u2, rbac.PermProjectRead), "w", "we", "wp")
	rows, err := e.db.Read().QueryContext(e.ctx, `SELECT w.id FROM work_log w JOIN employee we ON we.id = w.employee_id
        JOIN project wp ON wp.id = w.project_id WHERE `+c, args...)
	if err != nil {
		t.Fatalf("%v\n%s", err, c)
	}
	got := map[int64]bool{}
	for rows.Next() {
		var id int64
		_ = rows.Scan(&id)
		got[id] = true
	}
	_ = rows.Close()
	want := map[int64]bool{mineOnSales: true, mateOnMfg: true}
	for _, id := range []int64{mineOnSales, mateOnMfg, mateOnSales, otherOnSales} {
		if got[id] != want[id] {
			t.Errorf("作業時間の記録 %d が %v（期待 %v）", id, got[id], want[id])
		}
	}
}

// どの種類・どの範囲の条件も、実際の表に対して SQL として正しく動くこと（別名の重なりが無いこと）。
func TestClausesAreValidSQLForEveryKind(t *testing.T) {
	e := newEnv(t)
	for _, scope := range []string{"self", "department", "department_tree", "all"} {
		e.setScope(t, rbac.PermProjectRead, scope)
		for _, user := range []int64{e.u1, e.u3} {
			a := e.access(t, user, rbac.PermProjectRead)
			for _, k := range allKinds {
				c, args := a.Clause(k, "so")
				var n int
				if err := e.db.Read().QueryRowContext(e.ctx, `SELECT COUNT(*) FROM `+string(k)+` so WHERE `+c, args...).Scan(&n); err != nil {
					t.Errorf("%s/%s の条件が SQL として動きません: %v\n%s", scope, k, err, c)
				}
				// 全社共通の条件は「部署の式 IS NULL」（部署の列そのもの・部署を求める副問い合わせ）
				if scope == "self" && (strings.Contains(c, ".department_id IS NULL") || strings.Contains(c, ") IS NULL")) {
					t.Errorf("%s/%s: 自分のみの範囲に全社共通の条件が入っています: %s", scope, k, c)
				}
			}
		}
	}
}
