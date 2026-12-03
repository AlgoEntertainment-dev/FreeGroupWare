package server_test

import (
	"fmt"
	"net/http"
	"testing"
)

// 削除したユーザーと同じログインID で新しく作った人は、前の人のログインの失敗を引き継がず、最初からロックされていない
// （失敗はログインID ごとに数えるため。全画面の監査で、一度も間違えていない新しい人が最初からロック中になることを発見）。
func TestNewUserWithReusedLoginIDIsNotLocked(t *testing.T) {
	h := newHarness(t)
	h.setup()
	admin := h.login("admin", adminPassword)

	create := func() int64 {
		return createdID(t, admin.do("POST", "/api/users", map[string]any{
			"login_id": "reused", "display_name": "使い回し", "password": "password-1234", "roles": []string{"employee"},
		}), "ユーザー")
	}
	first := create()

	// 前の人: パスワードを間違え続けてロックされる
	c := h.newClient()
	locked := false
	for i := 0; i < 10 && !locked; i++ {
		res := c.do("POST", "/api/auth/login", map[string]any{"login_id": "reused", "password": "wrong-password-0000"})
		locked = res.status == http.StatusTooManyRequests
	}
	if !locked {
		t.Fatal("間違え続けてもロックされませんでした（試験の前提が崩れています）")
	}
	mustStatus(t, admin.do("DELETE", fmt.Sprintf("/api/users/%d", first), nil), http.StatusOK, "前の人の削除")

	// 同じログインID で新しい人を作ると、正しいパスワードですぐにログインできる
	create()
	if res := h.newClient().do("POST", "/api/auth/login", map[string]any{"login_id": "reused", "password": "password-1234"}); res.status != http.StatusOK {
		t.Fatalf("新しい人が最初からロックされています: %d %s", res.status, res.errorMessage())
	}
}
