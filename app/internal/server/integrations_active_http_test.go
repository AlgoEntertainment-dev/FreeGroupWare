package server_test

import (
	"context"
	"net/http"
	"testing"

	"gyomu/app/internal/bizlink"
	"gyomu/app/internal/modules"
	"gyomu/app/internal/testfixture"
)

// 連携の「使う・使わない」は、ふつうの利用者の画面でも要る。
//
// 設定の一覧（GET /api/integrations）は管理者だけが読める。それしか無かったころは、
// 一般社員の画面で「この連携を使わない設定です」と**誤って**出ていた（2026-09-26 の確認で発覚）。
// 名前と状態だけを返す口（GET /api/integrations/active）は、だれでも読めること。
func TestActiveIntegrationsReadableWithoutSettingPermission(t *testing.T) {
	h := newHarness(t)
	h.setup()
	ctx := context.Background()
	dept := testfixture.Department(t, h.db, "SALES", "営業部", 0)
	admin := h.login("admin", adminPassword)
	plain := h.userWithRole("plain1", "employee", dept)

	// 設定の一覧は、一般社員には読ませない（これまでどおり）
	if got := plain.do(http.MethodGet, "/api/integrations", nil).status; got == http.StatusOK {
		t.Fatalf("設定の一覧が一般社員に読めてしまいました: %d", got)
	}

	// 予定 ⇄ 期限通知の両側の機能を使うようにして、連携も使う設定にする
	for _, id := range []string{modules.Schedule, modules.Deadline} {
		if _, err := modules.Enable(ctx, h.db, id, true, nil); err != nil {
			t.Fatal(err)
		}
	}
	if got := admin.do(http.MethodPut, "/api/integrations/"+bizlink.ScheduleDeadline,
		map[string]any{"enabled": true, "default_on": false}).status; got != http.StatusOK {
		t.Fatalf("連携を使う設定にできませんでした: %d", got)
	}

	has := func(c *client, code string) bool {
		t.Helper()
		res := c.do(http.MethodGet, "/api/integrations/active", nil)
		if res.status != http.StatusOK {
			t.Fatalf("使える連携の一覧が読めませんでした: %d %s", res.status, res.errorMessage())
		}
		var got struct {
			Items []struct {
				Code      string `json:"code"`
				Name      string `json:"name"`
				DefaultOn bool   `json:"default_on"`
			} `json:"items"`
		}
		res.decode(t, &got)
		for _, it := range got.Items {
			if it.Code != code {
				continue
			}
			if it.Name == "" {
				t.Fatalf("連携の名前が空です: %+v", it)
			}
			return true
		}
		return false
	}

	// 一般社員にも「使う設定になっている」ことが分かる
	if !has(plain, bizlink.ScheduleDeadline) {
		t.Fatal("使う設定なのに、一般社員の一覧に出ませんでした")
	}

	// 使わない設定に戻したら、一般社員の一覧からも消える
	if got := admin.do(http.MethodPut, "/api/integrations/"+bizlink.ScheduleDeadline,
		map[string]any{"enabled": false, "default_on": false}).status; got != http.StatusOK {
		t.Fatalf("連携を使わない設定にできませんでした: %d", got)
	}
	if has(plain, bizlink.ScheduleDeadline) {
		t.Fatal("使わない設定にしたのに、一般社員の一覧に残りました")
	}
}
