package salesscope_test

import (
	"context"
	"strings"
	"testing"

	"gyomu/app/internal/rbac"
	"gyomu/app/internal/salesscope"
	"gyomu/app/internal/store"
	"gyomu/app/internal/testfixture"
)

var allKinds = []salesscope.Kind{
	salesscope.Customer, salesscope.Quote, salesscope.Order, salesscope.Delivery, salesscope.Invoice, salesscope.Payment,
}

// 範囲を渡し忘れた（ゼロ値）・権限の無い範囲では、何も見えず、担当部署も選べないこと。
func TestZeroAccessSeesNothing(t *testing.T) {
	var a salesscope.Access
	for _, k := range allKinds {
		if c, args := a.Clause(k, "x"); c != "1=0" || len(args) != 0 {
			t.Errorf("%s: ゼロ値の条件が %q %v", k, c, args)
		}
	}
	if a.AllowsAssign(nil) || a.Granted() {
		t.Error("ゼロ値の範囲で担当部署を選べてしまいます")
	}
	full := salesscope.Full()
	if c, _ := full.Clause(salesscope.Invoice, "i"); c != "1=1" || !full.AllowsAssign(nil) {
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
	salesscope.Full().Clause(salesscope.Quote, "q; DROP TABLE quote")
}

type scopeEnv struct {
	ctx        context.Context
	db         *store.DB
	d1, d2     int64 // 営業部・製造部
	e1, e2     int64
	u1, u2, u3 int64
}

func newScopeEnv(t *testing.T) *scopeEnv {
	t.Helper()
	db := testfixture.NewDB(t)
	testfixture.Company(t, db, "テスト工務店株式会社")
	e := &scopeEnv{ctx: context.Background(), db: db}
	e.d1 = testfixture.Department(t, db, "S", "営業部", 0)
	e.d2 = testfixture.Department(t, db, "M", "製造部", 0)
	e.e1 = testfixture.Employee(t, db, "001", "佐藤", "一郎", e.d1)
	e.e2 = testfixture.Employee(t, db, "002", "田中", "二郎", e.d2)
	e.u1 = testfixture.User(t, db, "sato", "佐藤", e.e1, "employee")
	e.u2 = testfixture.User(t, db, "tanaka", "田中", e.e2, "employee")
	e.u3 = testfixture.User(t, db, "nodept", "部署なし", 0, "employee")
	return e
}

func (e *scopeEnv) setScope(t *testing.T, perm, scope string) {
	t.Helper()
	if _, err := e.db.Write().ExecContext(e.ctx, `UPDATE role_permission SET scope = ?
        WHERE permission = ? AND role_id = (SELECT id FROM role WHERE code = 'employee')`, scope, perm); err != nil {
		t.Fatal(err)
	}
}

func (e *scopeEnv) access(t *testing.T, userID int64, perm string) salesscope.Access {
	t.Helper()
	p, err := rbac.LoadPrincipal(e.ctx, e.db.Read(), userID)
	if err != nil {
		t.Fatal(err)
	}
	a, err := salesscope.For(e.ctx, e.db.Read(), p, perm)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func (e *scopeEnv) customer(t *testing.T, code string, dept, staff *int64, createdBy int64) int64 {
	t.Helper()
	res, err := e.db.Write().ExecContext(e.ctx, `INSERT INTO customer (code, name, department_id, staff_employee_id,
        created_at, created_by, updated_at, updated_by) VALUES (?, ?, ?, ?, '2026-09-01T00:00:00Z', ?, '2026-09-01T00:00:00Z', ?)`,
		code, "顧客"+code, dept, staff, createdBy, createdBy)
	if err != nil {
		t.Fatal(err)
	}
	id, _ := res.LastInsertId()
	return id
}

func (e *scopeEnv) visible(t *testing.T, a salesscope.Access, ids ...int64) map[int64]bool {
	t.Helper()
	out := map[int64]bool{}
	for _, id := range ids {
		ok, err := salesscope.CanSee(e.ctx, e.db.Read(), salesscope.Customer, id, a)
		if err != nil {
			t.Fatal(err)
		}
		out[id] = ok
	}
	return out
}

// 自部署の範囲では「自部署のもの・全社共通・自分が担当のもの」だけが見え、ほかの部署のものは見えないこと。
// 自分のみの範囲では、全社共通のものも見えないこと。
func TestDepartmentAndSelfScopes(t *testing.T) {
	e := newScopeEnv(t)
	e.setScope(t, rbac.PermCustomerRead, "department")
	own := e.customer(t, "C1", &e.d1, nil, 9999)        // 営業部
	other := e.customer(t, "C2", &e.d2, nil, 9999)      // 製造部
	shared := e.customer(t, "C3", nil, nil, 9999)       // 全社共通
	assigned := e.customer(t, "C4", &e.d2, &e.e1, 9999) // 製造部だが担当は佐藤

	got := e.visible(t, e.access(t, e.u1, rbac.PermCustomerRead), own, other, shared, assigned)
	if !got[own] || got[other] || !got[shared] || !got[assigned] {
		t.Errorf("自部署の範囲で見えるもの: %v（自部署・全社共通・担当だけのはず）", got)
	}
	got = e.visible(t, e.access(t, e.u2, rbac.PermCustomerRead), own, other, shared, assigned)
	if got[own] || !got[other] || !got[shared] || !got[assigned] {
		t.Errorf("製造部の人に見えるもの: %v", got)
	}
	// 部署の無い人は、自分のものと全社共通だけ
	got = e.visible(t, e.access(t, e.u3, rbac.PermCustomerRead), own, other, shared, assigned)
	if got[own] || got[other] || !got[shared] || got[assigned] {
		t.Errorf("部署の無い人に見えるもの: %v", got)
	}

	e.setScope(t, rbac.PermCustomerRead, "self")
	got = e.visible(t, e.access(t, e.u1, rbac.PermCustomerRead), own, other, shared, assigned)
	if got[own] || got[other] || got[shared] || !got[assigned] {
		t.Errorf("自分のみの範囲で見えるもの: %v（担当のものだけのはず）", got)
	}

	// 担当部署に選べる範囲
	e.setScope(t, rbac.PermCustomerCreate, "department")
	a := e.access(t, e.u1, rbac.PermCustomerCreate)
	if !a.AllowsAssign(&e.d1) || a.AllowsAssign(&e.d2) || !a.AllowsAssign(nil) {
		t.Error("自部署の範囲で、ほかの部署を担当部署に選べてしまいます（または自部署・全社共通を選べません）")
	}
	e.setScope(t, rbac.PermCustomerCreate, "self")
	a = e.access(t, e.u1, rbac.PermCustomerCreate)
	if !a.AllowsAssign(&e.d1) || a.AllowsAssign(&e.d2) {
		t.Error("自分のみの範囲で、自分の部署以外を担当部署に選べてしまいます")
	}
	if all, ids := a.AssignableDepartments(); all || len(ids) != 1 || ids[0] != e.d1 {
		t.Errorf("選べる部署: all=%v %v", all, ids)
	}
}

// どの種類・どの範囲の条件も、実際の表に対して SQL として正しく動くこと（別名の重なりが無いこと）。
func TestClausesAreValidSQLForEveryKind(t *testing.T) {
	e := newScopeEnv(t)
	for _, scope := range []string{"self", "department", "department_tree", "all"} {
		e.setScope(t, rbac.PermQuoteRead, scope)
		a := e.access(t, e.u1, rbac.PermQuoteRead)
		for _, k := range allKinds {
			c, args := a.Clause(k, "so")
			var n int
			if err := e.db.Read().QueryRowContext(e.ctx, `SELECT COUNT(*) FROM `+string(k)+` so WHERE `+c, args...).Scan(&n); err != nil {
				t.Errorf("%s/%s の条件が SQL として動きません: %v\n%s", scope, k, err, c)
			}
			if scope != "all" && !strings.Contains(c, "created_by") {
				t.Errorf("%s/%s の条件に作成者の判定がありません: %s", scope, k, c)
			}
		}
	}
}
