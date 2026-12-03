package server_test

// 管理者が自分の使える機能を変える・管理者の役割の人を個別に設定する（2026-09-13）の HTTP の試験。
//   - 自分の分も変えられる。ユーザーと役割の管理（閲覧・変更）は外せない（外すと 422）
//   - 管理者の役割の人も個別に設定できる（同じく外せない）。絞った後も、ユーザーと使える機能の画面を開いて戻せる
//   - ユーザーの変更（社員とのひも付けなど）で、管理者が自分で絞った設定は消えない。新しく管理者にした人は役割のまま始める

import (
	"fmt"
	"net/http"
	"testing"
)

// keepStrong は、管理者の役割の人と自分の分で外せない強い操作（ユーザーを変更する・役割の権限を変える）。
var keepStrong = []string{"core.user:update", "core.role:update"}

func TestAdminCanLimitOwnAccessButKeepsManagement(t *testing.T) {
	e := newAccessEnv(t)
	adminID := e.userID(t, "admin")

	if v := getAccess(t, e.admin, adminID); v.EditBlock != "" {
		t.Errorf("自分の使える機能に、変えられない理由が出ます: %s", v.EditBlock)
	}
	// ユーザーと役割の管理を外すと断る（外すと、自分で戻せなくなる）
	mustStatus(t, putAccess(t, e.admin, adminID, "individual", map[string]string{"attendance": "write"}),
		http.StatusUnprocessableEntity, "管理者が自分からユーザーと役割の管理を外す")
	mustStatus(t, putAccess(t, e.admin, adminID, "individual", map[string]string{"users": "read", "roles": "read", "attendance": "write"}),
		http.StatusUnprocessableEntity, "管理者が自分からユーザーと役割の変更を外す")
	// 外せない管理を残せば、自分の分も絞れる。絞った分は API もサーバーで断る
	mustStatus(t, putAccess(t, e.admin, adminID, "individual",
		map[string]string{"users": "read", "roles": "read", "attendance": "write"}, keepStrong...),
		http.StatusOK, "管理者が自分の分を絞る")
	mustStatus(t, e.admin.do("GET", "/api/quotes", nil), http.StatusForbidden, "絞った管理者が見積の API を呼ぶ")
	mustStatus(t, e.admin.do("GET", "/api/users", nil), http.StatusOK, "絞った管理者がユーザーの一覧を見る")
	// 絞った後も、自分で役割の設定に戻せる
	mustStatus(t, putAccess(t, e.admin, adminID, "role", map[string]string{}), http.StatusOK, "絞った管理者が自分を役割の設定に戻す")
	mustStatus(t, e.admin.do("GET", "/api/quotes", nil), http.StatusOK, "戻した管理者が見積の API を呼ぶ")
}

func TestAdminRoleUserCanBeLimitedIndividually(t *testing.T) {
	e := newAccessEnv(t)
	e.h.userWithRole("kanri2", "admin", e.sales)
	id := e.userID(t, "kanri2")
	mustStatus(t, putAccess(t, e.admin, id, "individual", map[string]string{"quote": "read"}),
		http.StatusUnprocessableEntity, "ほかの管理者からユーザーと役割の管理を外す")
	mustStatus(t, putAccess(t, e.admin, id, "individual",
		map[string]string{"users": "read", "roles": "read", "quote": "read"}, keepStrong...),
		http.StatusOK, "ほかの管理者の使える機能を絞る")
	if v := getAccess(t, e.admin, id); v.User.Mode != "individual" {
		t.Errorf("ほかの管理者の個別の設定が保存されていません: %s", v.User.Mode)
	}
}

func TestUserEditKeepsAdminOwnLimitsAndNewAdminStartsFull(t *testing.T) {
	e := newAccessEnv(t)
	adminID := e.userID(t, "admin")
	mustStatus(t, putAccess(t, e.admin, adminID, "individual",
		map[string]string{"users": "read", "roles": "read", "attendance": "write"}, keepStrong...),
		http.StatusOK, "管理者が自分の分を絞る")
	// ユーザーの変更（表示名・社員とのひも付けなど）では、管理者が自分で絞った設定は消えない
	patchUserRoles(t, e.admin, adminID, []string{"admin"})
	if v := getAccess(t, e.admin, adminID); v.User.Mode != "individual" {
		t.Errorf("ユーザーを変えたら、管理者が自分で絞った設定が消えました: %s", v.User.Mode)
	}
	// 新しく管理者にした人は、役割の設定（すべての機能）から始める
	e.h.userWithRole("kari", "employee", e.sales)
	kari := e.userID(t, "kari")
	mustStatus(t, putAccess(t, e.admin, kari, "individual", map[string]string{"quote": "read"}), http.StatusOK, "一般社員を絞る")
	patchUserRoles(t, e.admin, kari, []string{"admin"})
	if v := getAccess(t, e.admin, kari); v.User.Mode != "role" {
		t.Errorf("新しく管理者にした人に、個別の設定が残りました: %s", v.User.Mode)
	}
}

// patchUserRoles は、ユーザーの役割を変える（表示名・社員とのひも付け・有効はそのまま）。
func patchUserRoles(t *testing.T, c *client, id int64, roles []string) {
	t.Helper()
	res := c.do("GET", "/api/users", nil)
	if res.status != http.StatusOK {
		t.Fatalf("ユーザーの一覧を読めません: %d %s", res.status, res.errorMessage())
	}
	var list struct {
		Items []struct {
			ID          int64  `json:"id"`
			DisplayName string `json:"display_name"`
			EmployeeID  *int64 `json:"employee_id"`
			Version     int    `json:"version"`
		} `json:"items"`
	}
	res.decode(t, &list)
	for _, u := range list.Items {
		if u.ID != id {
			continue
		}
		mustStatus(t, c.do("PATCH", fmt.Sprintf("/api/users/%d", id), map[string]any{
			"display_name": u.DisplayName, "employee_id": u.EmployeeID, "is_active": true, "roles": roles, "version": u.Version,
		}), http.StatusOK, "ユーザーの変更")
		return
	}
	t.Fatalf("ユーザー %d が一覧にありません", id)
}
