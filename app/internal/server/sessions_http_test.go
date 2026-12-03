package server_test

// ログイン中の端末（セッション・端末管理）の試験。
//   - 本人は自分の端末だけを見られる。ほかの人の端末は見られない・解除できない
//   - 1 台ずつ解除できる。いま見ている端末以外をまとめて解除しても、自分は出ない
//   - 解除された端末は、次の要求から 401（ログインし直し）
//   - 画面へトークン（乗っ取りに使える値）を返さない
//   - 管理者は、その人の端末をすべて解除できる。ふつうの社員はできない

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"gyomu/app/internal/testfixture"
)

type sessionItem struct {
	ID         int64  `json:"id"`
	Device     string `json:"device"`
	IP         string `json:"ip"`
	CreatedAt  string `json:"created_at"`
	LastSeenAt string `json:"last_seen_at"`
	Current    bool   `json:"current"`
}

func mySessions(t *testing.T, c *client) []sessionItem {
	t.Helper()
	var body struct {
		Items []sessionItem `json:"items"`
	}
	res := c.do("GET", "/api/me/sessions", nil)
	mustStatus(t, res, http.StatusOK, "自分のログイン中の端末")
	res.decode(t, &body)
	return body.Items
}

func TestMySessionsListsOnlyMineAndHidesTokens(t *testing.T) {
	h := newHarness(t)
	h.setup()
	dept := testfixture.Department(t, h.db, "SALES", "営業部", 0)
	first := h.userWithRole("staff", "employee", dept)
	h.userWithRole("other", "employee", dept)
	// 同じ人が別の端末からもログインする
	second := h.login("staff", testfixture.TestPassword)

	items := mySessions(t, first)
	if len(items) != 2 {
		t.Fatalf("自分の端末が 2 台になりません: %+v", items)
	}
	currents := 0
	for _, it := range items {
		if it.Current {
			currents++
		}
		if it.Device == "" || it.LastSeenAt == "" {
			t.Errorf("端末の名前・最後に使った時刻が空です: %+v", it)
		}
	}
	if currents != 1 {
		t.Errorf("「いまの端末」の印が 1 台になりません: %+v", items)
	}
	// ほかの人（other）の端末は混ざらない
	if len(mySessions(t, second)) != 2 {
		t.Errorf("同じ人の別の端末から見た数が違います")
	}

	// トークン（乗っ取りに使える値）は返さない
	raw := first.do("GET", "/api/me/sessions", nil).body
	for _, word := range []string{"token", "hash"} {
		if bytes.Contains(bytes.ToLower(raw), []byte(word)) {
			t.Errorf("ログイン中の端末の一覧に %q が含まれています: %s", word, string(raw))
		}
	}
}

func TestRevokeOneSessionAndOthers(t *testing.T) {
	h := newHarness(t)
	h.setup()
	dept := testfixture.Department(t, h.db, "SALES", "営業部", 0)
	phone := h.userWithRole("staff", "employee", dept)
	pc := h.login("staff", testfixture.TestPassword)

	// pc から見て「いまの端末ではない方」＝ phone を 1 台だけ解除する
	var phoneID int64
	for _, it := range mySessions(t, pc) {
		if !it.Current {
			phoneID = it.ID
		}
	}
	if phoneID == 0 {
		t.Fatal("解除する端末が見つかりません")
	}
	mustStatus(t, pc.do("DELETE", fmt.Sprintf("/api/me/sessions/%d", phoneID), nil), http.StatusOK, "1 台を解除")

	// 解除された端末は、次の要求から入れない
	mustStatus(t, phone.do("GET", "/api/me", nil), http.StatusUnauthorized, "解除された端末")
	// 解除した側はそのまま使える
	mustStatus(t, pc.do("GET", "/api/me", nil), http.StatusOK, "解除した端末")

	// もう 2 台増やしてから、「いま見ている端末以外」をまとめて解除する
	a := h.login("staff", testfixture.TestPassword)
	b := h.login("staff", testfixture.TestPassword)
	var out struct {
		Revoked int `json:"revoked"`
	}
	res := pc.do("POST", "/api/me/sessions/revoke-others", map[string]any{})
	mustStatus(t, res, http.StatusOK, "ほかの端末をまとめて解除")
	res.decode(t, &out)
	if out.Revoked != 2 {
		t.Errorf("解除した台数が違います: %d（2 を期待）", out.Revoked)
	}
	mustStatus(t, a.do("GET", "/api/me", nil), http.StatusUnauthorized, "まとめて解除された端末 a")
	mustStatus(t, b.do("GET", "/api/me", nil), http.StatusUnauthorized, "まとめて解除された端末 b")
	mustStatus(t, pc.do("GET", "/api/me", nil), http.StatusOK, "自分の端末は残る")
	if got := mySessions(t, pc); len(got) != 1 {
		t.Errorf("残る端末が 1 台になりません: %+v", got)
	}
}

func TestCannotRevokeAnotherPersonsSession(t *testing.T) {
	h := newHarness(t)
	h.setup()
	dept := testfixture.Department(t, h.db, "SALES", "営業部", 0)
	mine := h.userWithRole("staff", "employee", dept)
	theirs := h.userWithRole("other", "employee", dept)

	var victimID int64
	for _, it := range mySessions(t, theirs) {
		victimID = it.ID
	}
	if victimID == 0 {
		t.Fatal("相手の端末が見つかりません")
	}
	// 番号を知っていても、他人のログインは解除できない（有無も知らせない 404）
	mustStatus(t, mine.do("DELETE", fmt.Sprintf("/api/me/sessions/%d", victimID), nil),
		http.StatusNotFound, "他人のログインの解除")
	mustStatus(t, theirs.do("GET", "/api/me", nil), http.StatusOK, "相手の端末は残る")
}

func TestAdminRevokesUserSessions(t *testing.T) {
	h := newHarness(t)
	h.setup()
	dept := testfixture.Department(t, h.db, "SALES", "営業部", 0)
	staff := h.userWithRole("staff", "employee", dept)
	staff2 := h.login("staff", testfixture.TestPassword)
	admin := h.login("admin", adminPassword)

	var staffID int64
	if err := h.db.Read().QueryRow(`SELECT id FROM app_user WHERE login_id = 'staff'`).Scan(&staffID); err != nil {
		t.Fatal(err)
	}

	// ふつうの社員は、ほかの人の端末を見ることも解除することもできない
	mustStatus(t, staff.do("GET", fmt.Sprintf("/api/users/%d/sessions", staffID), nil),
		http.StatusForbidden, "社員がユーザーの端末を見る")
	mustStatus(t, staff.do("DELETE", fmt.Sprintf("/api/users/%d/sessions", staffID), nil),
		http.StatusForbidden, "社員がユーザーの端末を解除する")

	// 管理者は見られる
	res := admin.do("GET", fmt.Sprintf("/api/users/%d/sessions", staffID), nil)
	mustStatus(t, res, http.StatusOK, "管理者がユーザーの端末を見る")
	var list struct {
		Items []sessionItem `json:"items"`
	}
	res.decode(t, &list)
	if len(list.Items) != 2 {
		t.Fatalf("その人の端末が 2 台になりません: %+v", list.Items)
	}

	// 管理者はまとめて解除できる。解除された人は次の要求から入れない
	var out struct {
		Revoked int `json:"revoked"`
	}
	res = admin.do("DELETE", fmt.Sprintf("/api/users/%d/sessions", staffID), nil)
	mustStatus(t, res, http.StatusOK, "管理者がユーザーの端末を解除する")
	res.decode(t, &out)
	if out.Revoked != 2 {
		t.Errorf("解除した台数が違います: %d（2 を期待）", out.Revoked)
	}
	mustStatus(t, staff.do("GET", "/api/me", nil), http.StatusUnauthorized, "解除された端末 1")
	mustStatus(t, staff2.do("GET", "/api/me", nil), http.StatusUnauthorized, "解除された端末 2")
	mustStatus(t, admin.do("GET", "/api/me", nil), http.StatusOK, "管理者はそのまま")

	// 居ないユーザーは 404
	mustStatus(t, admin.do("DELETE", "/api/users/999999/sessions", nil), http.StatusNotFound, "居ないユーザー")

	// 操作履歴に残る
	var logs struct {
		Items []struct {
			Action  string `json:"action"`
			Summary string `json:"summary"`
		} `json:"items"`
	}
	audit := admin.do("GET", "/api/audit-logs?action=session_revoke", nil)
	mustStatus(t, audit, http.StatusOK, "操作履歴")
	if err := json.Unmarshal(audit.body, &logs); err != nil {
		t.Fatalf("操作履歴を解釈できません: %v\n%s", err, string(audit.body))
	}
	if len(logs.Items) == 0 {
		t.Error("端末の解除が操作履歴に残っていません")
	}
}

func TestSessionsNeedLogin(t *testing.T) {
	h := newHarness(t)
	h.setup()
	anon := h.newClient()
	mustStatus(t, anon.do("GET", "/api/me/sessions", nil), http.StatusUnauthorized, "ログイン前の端末の一覧")
	mustStatus(t, anon.do("POST", "/api/me/sessions/revoke-others", map[string]any{}),
		http.StatusUnauthorized, "ログイン前のまとめて解除")
}
