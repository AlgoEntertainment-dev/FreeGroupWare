package server_test

import (
	"context"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"testing"

	"gyomu/app/internal/rbac"
	"gyomu/app/internal/testfixture"
)

// リリース前のセキュリティの監査（A-1）で見つけた穴の回帰の試験:
// ユーザーの管理を任された人（管理者ではない役割）は、ユーザーの追加・変更・パスワードの再設定・削除・使える機能・役割の権限を通して、
// 管理者になったり、自分より強い人を乗っ取ったりできない。管理者の役割の人は、これまでどおりすべてできる。
func TestDelegatedUserManagerCannotEscalate(t *testing.T) {
	h := newHarness(t)
	h.setup()
	admin := h.login("admin", adminPassword)
	delegateID := testfixture.User(t, h.db, "delegate", "総務 任され", 0, "employee")
	testfixture.User(t, h.db, "emp2", "一般 二郎", 0, "employee")
	weakID := testfixture.User(t, h.db, "weak", "見るだけ 三郎", 0, "employee")
	// 一般社員の役割の人に、ユーザーの管理（追加・変更・パスワードの再設定・削除）と、役割と権限の管理だけを任せる
	mustStatus(t, putAccess(t, admin, delegateID, "individual", map[string]string{"users": "read", "roles": "read"},
		rbac.PermUserCreate, rbac.PermUserUpdate, rbac.PermUserResetPassword, rbac.PermUserDelete, rbac.PermRoleUpdate),
		http.StatusOK, "ユーザーの管理を任せる")
	// 任された人より弱い人（ユーザーを見るだけ）
	mustStatus(t, putAccess(t, admin, weakID, "individual", map[string]string{"users": "read"}), http.StatusOK, "弱い人")
	delegate := h.login("delegate", testfixture.TestPassword)
	const newPassword = "Kyouka-Pass-2026!x"

	refused := func(res response, what string) {
		t.Helper()
		if res.status != http.StatusUnprocessableEntity || !strings.Contains(res.errorMessage(), "持っていない権限") {
			t.Errorf("%s: 断られませんでした（または別の理由）: %d %s", what, res.status, res.errorMessage())
		}
	}
	user := func(login string) map[string]any {
		t.Helper()
		var list struct {
			Items []map[string]any `json:"items"`
		}
		admin.do("GET", "/api/users", nil).decode(t, &list)
		for _, u := range list.Items {
			if u["login_id"] == login {
				return u
			}
		}
		t.Fatalf("ユーザー %s が見つかりません", login)
		return nil
	}
	patch := func(c *client, login string, change func(map[string]any)) response {
		t.Helper()
		u := user(login)
		body := map[string]any{"display_name": u["display_name"], "employee_id": u["employee_id"], "is_active": u["is_active"],
			"roles": u["roles"], "version": u["version"]}
		change(body)
		return c.do("PATCH", fmt.Sprintf("/api/users/%v", u["id"]), body)
	}
	adminID := int64(user("admin")["id"].(float64))
	empID := int64(user("emp2")["id"].(float64))

	// 1) 管理者の役割を付けられない（自分にも・ほかの人にも・新しく作る人にも）
	refused(patch(delegate, "delegate", func(b map[string]any) { b["roles"] = []string{"employee", "admin"} }), "自分に管理者の役割を付ける")
	refused(patch(delegate, "emp2", func(b map[string]any) { b["roles"] = []string{"admin"} }), "ほかの人に管理者の役割を付ける")
	refused(delegate.do("POST", "/api/users", map[string]any{"login_id": "newadmin", "display_name": "新しい管理者",
		"password": newPassword, "roles": []string{"admin"}}), "管理者の役割の人を作る")

	// 2) 自分が持っていない権限を含む役割（承認者・一般社員）も新しく付けられない。いまの役割のままの変更（表示名）はできる
	refused(patch(delegate, "emp2", func(b map[string]any) { b["roles"] = []string{"approver"} }), "ほかの人に承認者の役割を付ける")
	refused(delegate.do("POST", "/api/users", map[string]any{"login_id": "newemp", "display_name": "新しい社員",
		"password": newPassword, "roles": []string{"employee"}}), "自分に無い権限を含む役割の人を作る")
	mustStatus(t, patch(delegate, "emp2", func(b map[string]any) { b["display_name"] = "一般 二郎（改）" }), http.StatusOK, "いまの役割のままの変更")

	// 3) 管理者の役割の人は、変える・無効にする・削除する・パスワードを再設定する・使える機能を変える、ができない
	refused(patch(delegate, "admin", func(b map[string]any) { b["display_name"] = "乗っ取り" }), "管理者の表示名を変える")
	refused(patch(delegate, "admin", func(b map[string]any) { b["is_active"] = false }), "管理者を無効にする")
	refused(delegate.do("DELETE", fmt.Sprintf("/api/users/%d", adminID), nil), "管理者を削除する")
	refused(delegate.do("POST", fmt.Sprintf("/api/users/%d/password", adminID), map[string]any{"new_password": newPassword}), "管理者のパスワードを再設定する")
	refused(putAccess(t, delegate, adminID, "individual", map[string]string{"users": "read", "roles": "read"},
		rbac.PermUserUpdate, rbac.PermRoleUpdate), "管理者の使える機能を減らす")

	// 4) 自分が持っていない権限を持つ人（一般社員の役割の人）のパスワードは再設定できない。自分より弱い人のはできる
	refused(delegate.do("POST", fmt.Sprintf("/api/users/%d/password", empID), map[string]any{"new_password": newPassword}), "強い人のパスワードを再設定する")
	mustStatus(t, delegate.do("POST", fmt.Sprintf("/api/users/%d/password", weakID), map[string]any{"new_password": newPassword}),
		http.StatusOK, "弱い人のパスワードの再設定")

	// 5) 役割の権限: 管理者の役割は変えられない。ほかの役割から、自分が持っていない権限は外せない
	mine, err := rbac.EffectivePermissions(context.Background(), h.db.Read(), delegateID)
	if err != nil {
		t.Fatal(err)
	}
	var roles struct {
		Items []struct {
			ID          int64             `json:"id"`
			Code        string            `json:"code"`
			Permissions map[string]string `json:"permissions"`
		} `json:"items"`
	}
	delegate.do("GET", "/api/roles", nil).decode(t, &roles)
	checked := 0
	for _, r := range roles.Items {
		switch r.Code {
		case "admin":
			checked++
			refused(delegate.do("PUT", fmt.Sprintf("/api/roles/%d/permissions", r.ID), map[string]any{"permissions": r.Permissions}),
				"管理者の役割の権限を変える")
		case "employee":
			keys := make([]string, 0, len(r.Permissions))
			for perm := range r.Permissions {
				if _, have := mine[perm]; !have {
					keys = append(keys, perm)
				}
			}
			sort.Strings(keys)
			if len(keys) == 0 {
				t.Fatal("一般社員の役割に、任された人の持っていない権限がありません（試験の前提が崩れています）")
			}
			checked++
			delete(r.Permissions, keys[0])
			refused(delegate.do("PUT", fmt.Sprintf("/api/roles/%d/permissions", r.ID), map[string]any{"permissions": r.Permissions}),
				"一般社員の役割から、自分に無い権限（"+keys[0]+"）を外す")
		}
	}
	if checked != 2 {
		t.Fatalf("管理者と一般社員の役割が見つかりません（%d）", checked)
	}

	// 6) 管理者の役割の人は、これまでどおりできる
	mustStatus(t, patch(admin, "emp2", func(b map[string]any) { b["roles"] = []string{"approver"} }), http.StatusOK, "管理者が承認者の役割を付ける")
	mustStatus(t, admin.do("POST", fmt.Sprintf("/api/users/%d/password", empID), map[string]any{"new_password": newPassword}),
		http.StatusOK, "管理者によるパスワードの再設定")
}
