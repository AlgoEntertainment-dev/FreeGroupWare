package server_test

// 社員の登録・変更・削除も、役割の見る範囲・操作の範囲に従う（R-25）:
// 範囲の外は、無い記録と同じ 404。見られるが操作の権限の範囲の外なら 403。部署を移す先・登録する部署も、その権限の範囲だけ。

import (
	"context"
	"fmt"
	"net/http"
	"testing"

	"gyomu/app/internal/modules"
	"gyomu/app/internal/rbac"
	"gyomu/app/internal/testfixture"
)

// setScopes は、役割 role の権限と範囲を入れ替える。
func setScopes(t *testing.T, h *harness, role string, perms map[string]string) {
	t.Helper()
	for perm, scope := range perms {
		if _, err := h.db.Write().ExecContext(context.Background(),
			`INSERT OR REPLACE INTO role_permission (role_id, permission, scope) SELECT id, ?, ? FROM role WHERE code = ?`, perm, scope, role); err != nil {
			t.Fatal(err)
		}
	}
}

// 「自部署」の範囲で社員を変える権限を持つ人は、ほかの部署の社員を変えられない（404）。見られる（自部署と配下）が変える範囲の外の社員は 403。
// 部署を移す先・登録する部署も、変える・登録する権限の範囲だけ。
func TestEmployeeWritesFollowTheScope(t *testing.T) {
	h := newHarness(t)
	h.setup()
	ctx := context.Background()
	if _, err := modules.Enable(ctx, h.db, modules.Employee, true, nil); err != nil {
		t.Fatal(err)
	}
	deptA := testfixture.Department(t, h.db, "AA", "総務部", 0)
	deptA1 := testfixture.Department(t, h.db, "AA1", "総務部 一課", deptA)
	deptB := testfixture.Department(t, h.db, "BB", "製造部", 0)
	empA := testfixture.Employee(t, h.db, "A001", "総務", "一郎", deptA)
	empA1 := testfixture.Employee(t, h.db, "A101", "一課", "二郎", deptA1)
	empB := testfixture.Employee(t, h.db, "B001", "製造", "三郎", deptB)
	// 見るのは「自部署と配下」、変える・登録する・削除するのは「自部署」だけ
	setScopes(t, h, "employee", map[string]string{
		rbac.PermEmployeeRead: "department_tree", rbac.PermEmployeeUpdate: "department",
		rbac.PermEmployeeCreate: "department", rbac.PermEmployeeDelete: "department",
	})
	actor := h.userWithRole("scopeA", "employee", deptA)

	body := func(no, last string, dept int64) map[string]any {
		b := map[string]any{"employee_no": no, "last_name": last, "first_name": "花子", "last_name_kana": "ハナ", "first_name_kana": "ハナコ",
			"position": "", "phone": "", "mobile": "", "email": "", "hired_on": "", "retired_on": "", "employment_type": "fulltime",
			"status": "active", "version": 1}
		if dept > 0 {
			b["department_id"] = dept
		} else {
			b["department_id"] = nil
		}
		return b
	}
	patch := func(id int64, dept int64) response {
		return actor.do("PATCH", fmt.Sprintf("/api/employees/%d", id), body("A001", "総務", dept))
	}

	// 1. ほかの部署（製造部）の社員は、変えるときも無い社員と同じ 404（有るかどうかを知らせない）
	if r := patch(empB, deptB); r.status != http.StatusNotFound {
		t.Errorf("ほかの部署の社員を変える: %d %s（404 のはず）", r.status, r.body)
	}
	if r := actor.do("DELETE", fmt.Sprintf("/api/employees/%d", empB), nil); r.status != http.StatusNotFound {
		t.Errorf("ほかの部署の社員を削除する: %d %s（404 のはず）", r.status, r.body)
	}
	// 2. 見られる（配下の一課）が、変える権限の範囲（自部署）の外の社員は 403
	if r := patch(empA1, deptA1); r.status != http.StatusForbidden {
		t.Errorf("配下の部署の社員を変える: %d %s（403 のはず）", r.status, r.body)
	}
	if r := actor.do("DELETE", fmt.Sprintf("/api/employees/%d", empA1), nil); r.status != http.StatusForbidden {
		t.Errorf("配下の部署の社員を削除する: %d %s（403 のはず）", r.status, r.body)
	}
	// 3. 自部署の社員は、これまでどおり変えられる
	if r := patch(empA, deptA); r.status != http.StatusOK {
		t.Fatalf("自部署の社員を変える: %d %s", r.status, r.body)
	}
	// 4. 範囲の外の部署へは移せない（部署を決めない〈全社共通〉にもできない）
	if r := patch(empA, deptB); r.status != http.StatusForbidden {
		t.Errorf("範囲の外の部署へ移す: %d %s（403 のはず）", r.status, r.body)
	}
	if r := actor.do("PATCH", fmt.Sprintf("/api/employees/%d", empA), body("A001", "総務", 0)); r.status != http.StatusForbidden {
		t.Errorf("部署を決めない社員にする: %d %s（403 のはず）", r.status, r.body)
	}
	var dept int64
	if err := h.db.Read().QueryRow(`SELECT COALESCE(department_id, 0) FROM employee WHERE id = ?`, empA).Scan(&dept); err != nil {
		t.Fatal(err)
	}
	if dept != deptA {
		t.Errorf("断ったのに部署が変わりました: %d", dept)
	}
	// 5. 登録できるのは、範囲の部署だけ
	if r := actor.do("POST", "/api/employees", body("N001", "新人", deptB)); r.status != http.StatusForbidden {
		t.Errorf("範囲の外の部署に登録: %d %s（403 のはず）", r.status, r.body)
	}
	if r := actor.do("POST", "/api/employees", body("N002", "新人", 0)); r.status != http.StatusForbidden {
		t.Errorf("部署を決めずに登録: %d %s（403 のはず）", r.status, r.body)
	}
	r := actor.do("POST", "/api/employees", body("N003", "新人", deptA))
	if r.status != http.StatusCreated {
		t.Fatalf("自部署に登録: %d %s", r.status, r.body)
	}
	var newID struct {
		ID int64 `json:"id"`
	}
	r.decode(t, &newID)
	if r := actor.do("DELETE", fmt.Sprintf("/api/employees/%d", newID.ID), nil); r.status != http.StatusOK {
		t.Errorf("自部署の社員を削除する: %d %s", r.status, r.body)
	}
	// 6. 「全社」の範囲なら、これまでどおりどの部署でも扱える
	setScopes(t, h, "employee", map[string]string{rbac.PermEmployeeUpdate: "all", rbac.PermEmployeeRead: "all"})
	all := h.login("scopeA", testfixture.TestPassword)
	if r := all.do("PATCH", fmt.Sprintf("/api/employees/%d", empB), body("B001", "製造", deptB)); r.status != http.StatusOK {
		t.Errorf("全社の範囲でほかの部署の社員を変える: %d %s", r.status, r.body)
	}
}
