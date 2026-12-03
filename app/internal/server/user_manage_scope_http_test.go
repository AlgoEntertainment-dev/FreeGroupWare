package server_test

// 個別に任せた「ユーザーの管理」に、はっきりした範囲を当てる。
//
//   - 範囲の外の利用者は、一覧に出ず、番号を指定しても「無い利用者」と同じ答え（403 と 404 の違いからも分からない）
//   - 自分が任されている範囲より広い範囲は、ほかの人に任せられない
//   - 自分の範囲は、自分では広げられない
//   - 古いデータの引き継ぎで決められなかった分は、管理者が画面で確かめるまで、いちばん狭い範囲で動く

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"testing"

	"gyomu/app/internal/modules"
	"gyomu/app/internal/rbac"
	"gyomu/app/internal/testfixture"
)

// grantUserManagement は、その人に「ユーザーの管理」を個別に任せる（範囲つき）。
func grantUserManagement(t *testing.T, actor *client, userID int64, version int, scope map[string]any, strong ...string) response {
	t.Helper()
	if len(strong) == 0 {
		strong = []string{"core.user:update", "core.user:delete", "core.user:reset_password", "core.role:update"}
	}
	return actor.do("PUT", fmt.Sprintf("/api/users/%d/access", userID), map[string]any{
		"mode":         "individual",
		"features":     map[string]string{"users": "read", "roles": "read"},
		"strong":       strong,
		"version":      version,
		"manage_scope": scope,
	})
}

// userIDOf は、ログイン ID から利用者の番号を引く。
func userIDOf(t *testing.T, h *harness, loginID string) int64 {
	t.Helper()
	var id int64
	if err := h.db.Read().QueryRow(`SELECT id FROM app_user WHERE login_id = ?`, loginID).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

// employeeIDOf は、利用者にひも付く社員の番号（無ければ nil）。
func employeeIDOf(t *testing.T, h *harness, id int64) any {
	t.Helper()
	var emp *int64
	if err := h.db.Read().QueryRow(`SELECT employee_id FROM app_user WHERE id = ?`, id).Scan(&emp); err != nil {
		t.Fatal(err)
	}
	if emp == nil {
		return nil
	}
	return *emp
}

func userVersionOf(t *testing.T, h *harness, id int64) int {
	t.Helper()
	var v int
	if err := h.db.Read().QueryRow(`SELECT version FROM app_user WHERE id = ?`, id).Scan(&v); err != nil {
		t.Fatal(err)
	}
	return v
}

// 指定部署を任された人は、その部署の人だけを扱える。範囲の外は、無い利用者と同じ答え（中身までそろえる）。
func TestUserManageScopeHidesOutsideUsers(t *testing.T) {
	h := newHarness(t)
	h.setup()
	ctx := context.Background()
	if _, err := modules.Enable(ctx, h.db, modules.Employee, true, nil); err != nil {
		t.Fatal(err)
	}
	admin := h.login("admin", adminPassword)
	deptA := testfixture.Department(t, h.db, "AA", "総務部", 0)
	deptB := testfixture.Department(t, h.db, "BB", "製造部", 0)

	h.userWithRole("mgr1", "employee", deptA) // 任される人
	h.userWithRole("inA", "employee", deptA)  // 同じ部署の人
	h.userWithRole("inB", "employee", deptB)  // ほかの部署の人
	mgrID := userIDOf(t, h, "mgr1")
	inA := userIDOf(t, h, "inA")
	inB := userIDOf(t, h, "inB")

	r := grantUserManagement(t, admin, mgrID, userVersionOf(t, h, mgrID),
		map[string]any{"kind": "departments", "department_ids": []int64{deptA}})
	if r.status != http.StatusOK {
		t.Fatalf("ユーザーの管理を任せられません: %d %s", r.status, r.body)
	}
	mgr := h.login("mgr1", testfixture.TestPassword)

	// 1. 一覧は、範囲の中の人と自分だけ
	var list struct {
		Items []struct {
			ID      int64  `json:"id"`
			LoginID string `json:"login_id"`
		} `json:"items"`
	}
	lr := mgr.do("GET", "/api/users", nil)
	if lr.status != http.StatusOK {
		t.Fatalf("一覧: %d %s", lr.status, lr.body)
	}
	lr.decode(t, &list)
	seen := map[string]bool{}
	for _, it := range list.Items {
		seen[it.LoginID] = true
	}
	if !seen["mgr1"] || !seen["inA"] {
		t.Errorf("範囲の中の人が一覧に出ません: %v", seen)
	}
	if seen["inB"] || seen["admin"] {
		t.Errorf("範囲の外の人が一覧に出ています: %v", seen)
	}

	// 2. 範囲の外の人への操作は、無い利用者と同じ答え（状態も中身も同じ）
	const missing = 999999
	patch := func(id int64) response {
		return mgr.do("PATCH", fmt.Sprintf("/api/users/%d", id), map[string]any{
			"display_name": "変えた", "employee_id": nil, "is_active": true, "roles": []string{"employee"}, "version": 1,
		})
	}
	cases := []struct {
		name          string
		out, notFound response
	}{
		{"変更", patch(inB), patch(missing)},
		{"削除", mgr.do("DELETE", fmt.Sprintf("/api/users/%d", inB), nil), mgr.do("DELETE", fmt.Sprintf("/api/users/%d", missing), nil)},
		{"パスワードの再設定",
			mgr.do("POST", fmt.Sprintf("/api/users/%d/password", inB), map[string]any{"new_password": "Passw0rd-Test-123"}),
			mgr.do("POST", fmt.Sprintf("/api/users/%d/password", missing), map[string]any{"new_password": "Passw0rd-Test-123"})},
		{"ロックの解除", mgr.do("POST", fmt.Sprintf("/api/users/%d/unlock", inB), nil), mgr.do("POST", fmt.Sprintf("/api/users/%d/unlock", missing), nil)},
		{"ログイン中の端末", mgr.do("GET", fmt.Sprintf("/api/users/%d/sessions", inB), nil), mgr.do("GET", fmt.Sprintf("/api/users/%d/sessions", missing), nil)},
		{"使える機能", mgr.do("GET", fmt.Sprintf("/api/users/%d/access", inB), nil), mgr.do("GET", fmt.Sprintf("/api/users/%d/access", missing), nil)},
	}
	for _, c := range cases {
		if c.out.status != http.StatusNotFound {
			t.Errorf("%s: 範囲の外の人に %d（404 のはず）%s", c.name, c.out.status, c.out.body)
			continue
		}
		if string(c.out.body) != string(c.notFound.body) {
			t.Errorf("%s: 無い利用者と答えが違います\n 範囲の外: %s\n 無い番号: %s", c.name, c.out.body, c.notFound.body)
		}
	}
	// 本当に変わっていないこと
	var name string
	if err := h.db.Read().QueryRow(`SELECT display_name FROM app_user WHERE id = ?`, inB).Scan(&name); err != nil {
		t.Fatal(err)
	}
	if name == "変えた" {
		t.Error("範囲の外の人が変えられました")
	}

	// 3. 範囲の中の人は、これまでどおり扱える
	if r := mgr.do("PATCH", fmt.Sprintf("/api/users/%d", inA), map[string]any{
		"display_name": "総務の人", "employee_id": employeeIDOf(t, h, inA), "is_active": true, "roles": []string{"employee"},
		"version": userVersionOf(t, h, inA),
	}); r.status != http.StatusOK {
		t.Errorf("範囲の中の人を変える: %d %s", r.status, r.body)
	}
	// 範囲の外へ移して見えなくすることはできない（社員のひも付けを外す・ほかの部署の社員に付け替える）
	if r := mgr.do("PATCH", fmt.Sprintf("/api/users/%d", inA), map[string]any{
		"display_name": "総務の人", "employee_id": nil, "is_active": true, "roles": []string{"employee"},
		"version": userVersionOf(t, h, inA),
	}); r.status != http.StatusUnprocessableEntity {
		t.Errorf("社員のひも付けを外せてしまいました: %d %s", r.status, r.body)
	}
	if r := mgr.do("PATCH", fmt.Sprintf("/api/users/%d", inA), map[string]any{
		"display_name": "総務の人", "employee_id": employeeIDOf(t, h, inB), "is_active": true, "roles": []string{"employee"},
		"version": userVersionOf(t, h, inA),
	}); r.status != http.StatusUnprocessableEntity {
		t.Errorf("範囲の外の社員へ付け替えられてしまいました: %d %s", r.status, r.body)
	}
	if r := mgr.do("POST", fmt.Sprintf("/api/users/%d/unlock", inA), nil); r.status != http.StatusOK {
		t.Errorf("範囲の中の人のロックを解く: %d %s", r.status, r.body)
	}
}

// 自分が任されているより広い範囲は、ほかの人に任せられない。自分の範囲も、自分では広げられない。
func TestUserManageScopeCannotGrantBeyondOwn(t *testing.T) {
	h := newHarness(t)
	h.setup()
	ctx := context.Background()
	if _, err := modules.Enable(ctx, h.db, modules.Employee, true, nil); err != nil {
		t.Fatal(err)
	}
	admin := h.login("admin", adminPassword)
	deptA := testfixture.Department(t, h.db, "AA", "総務部", 0)
	deptA1 := testfixture.Department(t, h.db, "AA1", "総務部 一課", deptA)
	deptB := testfixture.Department(t, h.db, "BB", "製造部", 0)

	h.userWithRole("mgr2", "employee", deptA)
	h.userWithRole("sub2", "employee", deptA1)
	h.userWithRole("out2", "employee", deptB)
	mgrID, subID := userIDOf(t, h, "mgr2"), userIDOf(t, h, "sub2")
	outID := userIDOf(t, h, "out2")

	if r := grantUserManagement(t, admin, mgrID, userVersionOf(t, h, mgrID),
		map[string]any{"kind": "departments", "department_ids": []int64{deptA}}); r.status != http.StatusOK {
		t.Fatalf("任せられません: %d %s", r.status, r.body)
	}
	mgr := h.login("mgr2", testfixture.TestPassword)

	// 1. 全社・自部署は、全社を任された人だけが任せられる
	for _, kind := range []string{"all", "own_department", "own_department_tree"} {
		r := grantUserManagement(t, mgr, subID, userVersionOf(t, h, subID), map[string]any{"kind": kind})
		if r.status != http.StatusUnprocessableEntity {
			t.Errorf("「%s」を任せられてしまいました: %d %s", kind, r.status, r.body)
		}
	}
	// 2. 自分が任されていない部署・人も任せられない
	if r := grantUserManagement(t, mgr, subID, userVersionOf(t, h, subID),
		map[string]any{"kind": "departments", "department_ids": []int64{deptB}}); r.status != http.StatusUnprocessableEntity {
		t.Errorf("範囲の外の部署を任せられてしまいました: %d %s", r.status, r.body)
	}
	if r := grantUserManagement(t, mgr, subID, userVersionOf(t, h, subID),
		map[string]any{"kind": "users", "user_ids": []int64{outID}}); r.status != http.StatusUnprocessableEntity {
		t.Errorf("範囲の外の人を任せられてしまいました: %d %s", r.status, r.body)
	}
	// 3. 範囲の中（配下の部署）なら任せられる
	if r := grantUserManagement(t, mgr, subID, userVersionOf(t, h, subID),
		map[string]any{"kind": "departments", "department_ids": []int64{deptA1}}); r.status != http.StatusOK {
		t.Fatalf("配下の部署を任せられません: %d %s", r.status, r.body)
	}
	// 4. 任された人（配下の部署だけ）は、さらに広げて任せられない（元の範囲を越えない）
	sub := h.login("sub2", testfixture.TestPassword)
	if r := grantUserManagement(t, sub, mgrID, userVersionOf(t, h, mgrID),
		map[string]any{"kind": "departments", "department_ids": []int64{deptA}}); r.status == http.StatusOK {
		t.Error("任された人が、元より広い範囲を任せられました")
	}
	// 5. 自分の範囲は、自分では広げられない
	if r := grantUserManagement(t, mgr, mgrID, userVersionOf(t, h, mgrID), map[string]any{"kind": "all"}); r.status == http.StatusOK {
		t.Error("自分の範囲を全社に広げられました")
	}
	if r := grantUserManagement(t, mgr, mgrID, userVersionOf(t, h, mgrID),
		map[string]any{"kind": "departments", "department_ids": []int64{deptA, deptB}}); r.status == http.StatusOK {
		t.Error("自分の範囲に、任されていない部署を足せました")
	}
	// 変わっていないこと
	m, ok, err := rbac.StoredManageScope(ctx, h.db.Read(), mgrID)
	if err != nil || !ok {
		t.Fatalf("範囲が読めません: %v", err)
	}
	if m.Kind != rbac.ManageDepartments || len(m.DepartmentIDs) != 1 || m.DepartmentIDs[0] != deptA {
		t.Errorf("自分の範囲が変わりました: %+v", m)
	}
}

// 古いデータ（範囲の無い個別の設定）は、いちばん狭い範囲で引き継ぎ、管理者の確かめを待つ。
func TestLegacyManageScopeNeedsConfirmation(t *testing.T) {
	h := newHarness(t)
	h.setup()
	ctx := context.Background()
	if _, err := modules.Enable(ctx, h.db, modules.Employee, true, nil); err != nil {
		t.Fatal(err)
	}
	admin := h.login("admin", adminPassword)
	dept := testfixture.Department(t, h.db, "AA", "総務部", 0)
	h.userWithRole("old1", "employee", dept)
	h.userWithRole("other1", "employee", dept)
	oldID, otherID := userIDOf(t, h, "old1"), userIDOf(t, h, "other1")

	// 範囲の決まりが無かったころの形（個別の設定だけがあり、範囲の行が無い）を作る
	if err := h.db.Tx(ctx, func(tx *sql.Tx) error {
		return rbac.SaveIndividual(ctx, tx, oldID, map[string]rbac.Source{
			rbac.PermUserRead: rbac.SourceChosen, rbac.PermUserUpdate: rbac.SourceChosen,
		})
	}); err != nil {
		t.Fatal(err)
	}
	// これまでに 1 人だけ操作していた（操作履歴から引き継ぐ）
	if _, err := h.db.Write().ExecContext(ctx, `
        INSERT INTO audit_log (occurred_at, actor_user_id, actor_login_id, action, target_type, target_id, summary, detail_json, ip, user_agent, request_id)
        VALUES (?, ?, 'old1', 'update', 'app_user', ?, 'ユーザーを変更しました', '', '', '', '')`,
		"2026-09-01 10:00:00", oldID, otherID); err != nil {
		t.Fatal(err)
	}

	n, err := rbac.BackfillManageScopes(ctx, h.db)
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("引き継いだ件数: %d（1 のはず）", n)
	}
	m, ok, err := rbac.StoredManageScope(ctx, h.db.Read(), oldID)
	if err != nil || !ok {
		t.Fatalf("引き継いだ範囲が読めません: %v", err)
	}
	if m.Kind != rbac.ManageUsers || !m.NeedsConfirm {
		t.Errorf("引き継ぎの案が広すぎます: %+v", m)
	}
	if len(m.UserIDs) != 1 || m.UserIDs[0] != otherID {
		t.Errorf("これまで操作していた人だけになっていません: %+v", m.UserIDs)
	}
	// もう一度呼んでも作り直さない
	if n, err := rbac.BackfillManageScopes(ctx, h.db); err != nil || n != 0 {
		t.Errorf("引き継ぎを繰り返しました: %d %v", n, err)
	}

	// 確かめ待ちの一覧に出る
	var pending struct {
		Items []struct {
			UserID  int64  `json:"user_id"`
			LoginID string `json:"login_id"`
		} `json:"items"`
	}
	r := admin.do("GET", "/api/users/manage-scope/pending", nil)
	if r.status != http.StatusOK {
		t.Fatalf("確かめ待ちの一覧: %d %s", r.status, r.body)
	}
	r.decode(t, &pending)
	if len(pending.Items) != 1 || pending.Items[0].LoginID != "old1" {
		t.Fatalf("確かめ待ちの一覧が違います: %+v", pending.Items)
	}

	// 確かめ待ちのあいだも、引き継いだ範囲の外は扱えない
	old := h.login("old1", testfixture.TestPassword)
	h.userWithRole("third1", "employee", dept)
	thirdID := userIDOf(t, h, "third1")
	if r := old.do("PATCH", fmt.Sprintf("/api/users/%d", thirdID), map[string]any{
		"display_name": "変えた", "employee_id": nil, "is_active": true, "roles": []string{"employee"}, "version": 1,
	}); r.status != http.StatusNotFound {
		t.Errorf("引き継いだ範囲の外を扱えました: %d %s", r.status, r.body)
	}

	// 管理者が範囲を決めると、確かめ待ちが解ける
	if r := admin.do("PUT", fmt.Sprintf("/api/users/%d/manage-scope", oldID), map[string]any{
		"kind": "departments", "department_ids": []int64{dept},
	}); r.status != http.StatusOK {
		t.Fatalf("範囲を決められません: %d %s", r.status, r.body)
	}
	m, _, err = rbac.StoredManageScope(ctx, h.db.Read(), oldID)
	if err != nil {
		t.Fatal(err)
	}
	if m.NeedsConfirm || m.Kind != rbac.ManageDepartments {
		t.Errorf("確かめが解けていません: %+v", m)
	}
	if r := admin.do("GET", "/api/users/manage-scope/pending", nil); r.status == http.StatusOK {
		var after struct {
			Total int `json:"total"`
		}
		r.decode(t, &after)
		if after.Total != 0 {
			t.Errorf("確かめ待ちが残っています: %d", after.Total)
		}
	}
	// 決めたあとは、その部署の人を扱える
	old = h.login("old1", testfixture.TestPassword)
	if r := old.do("PATCH", fmt.Sprintf("/api/users/%d", thirdID), map[string]any{
		"display_name": "変えた", "employee_id": employeeIDOf(t, h, thirdID), "is_active": true, "roles": []string{"employee"},
		"version": userVersionOf(t, h, thirdID),
	}); r.status != http.StatusOK {
		t.Errorf("決めた範囲の人を扱えません: %d %s", r.status, r.body)
	}
}
