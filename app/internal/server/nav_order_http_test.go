package server_test

// 上のメニューの大分類の並び（本人が長押しで並べ替えた順）の試験。
//   - 保存した順は、起動時の状態（/api/bootstrap の nav_order）で返る。ログインし直しても残る
//   - 本人の分だけ（ほかの人の並びは変わらない）
//   - 形の正しくない鍵・重なり・多すぎる並びは受け付けない。空の並びで決まった順に戻せる

import (
	"fmt"
	"net/http"
	"reflect"
	"testing"

	"gyomu/app/internal/testfixture"
)

func navOrderOf(t *testing.T, c *client) []string {
	t.Helper()
	var b struct {
		NavOrder []string `json:"nav_order"`
	}
	c.do("GET", "/api/bootstrap", nil).decode(t, &b)
	return b.NavOrder
}

func TestNavOrderSavedPerUser(t *testing.T) {
	h := newHarness(t)
	h.setup()
	dept := testfixture.Department(t, h.db, "SALES", "営業部", 0)
	staff := h.userWithRole("staff", "employee", dept)
	other := h.userWithRole("other", "employee", dept)

	if got := navOrderOf(t, staff); len(got) != 0 {
		t.Fatalf("並べ替える前から並びがあります: %v", got)
	}
	want := []string{"sales", "home", "approvals"}
	mustStatus(t, staff.do("PUT", "/api/me/nav-order", map[string]any{"keys": want}), http.StatusOK, "並びの保存")
	if got := navOrderOf(t, staff); !reflect.DeepEqual(got, want) {
		t.Errorf("保存した並びが返りません: %v", got)
	}
	if got := navOrderOf(t, h.login("staff", testfixture.TestPassword)); !reflect.DeepEqual(got, want) {
		t.Errorf("ログインし直すと並びが消えます: %v", got)
	}
	if got := navOrderOf(t, other); len(got) != 0 {
		t.Errorf("ほかの人の並びが変わりました: %v", got)
	}

	// 形の正しくない並びは受け付けない（保存していた並びは変わらない）
	many := make([]string, 41)
	for i := range many {
		many[i] = fmt.Sprintf("k%d", i)
	}
	for name, keys := range map[string][]string{
		"大文字・記号": {"Sales!"},
		"重なり":    {"home", "home"},
		"多すぎる":   many,
		"空の鍵":    {""},
	} {
		if r := staff.do("PUT", "/api/me/nav-order", map[string]any{"keys": keys}); r.status != http.StatusUnprocessableEntity {
			t.Errorf("%s の並びを受け付けました: %d", name, r.status)
		}
	}
	if got := navOrderOf(t, staff); !reflect.DeepEqual(got, want) {
		t.Errorf("受け付けなかった並びで、保存していた並びが変わりました: %v", got)
	}

	// 空の並びで、決まった順に戻す
	mustStatus(t, staff.do("PUT", "/api/me/nav-order", map[string]any{"keys": []string{}}), http.StatusOK, "決まった順に戻す")
	if got := navOrderOf(t, staff); len(got) != 0 {
		t.Errorf("決まった順に戻りません: %v", got)
	}

	// ログインしていなければ、保存できない
	if r := h.newClient().do("PUT", "/api/me/nav-order", map[string]any{"keys": want}); r.status == http.StatusOK {
		t.Error("ログインしていない人が並びを保存できました")
	}
}
