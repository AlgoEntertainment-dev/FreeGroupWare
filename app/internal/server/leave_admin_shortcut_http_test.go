package server_test

import (
	"context"
	"testing"

	"gyomu/app/internal/modules"
	"gyomu/app/internal/testfixture"
)

// 休暇の管理は、付与する人に加えて、休暇を見られる範囲が自分より広い承認者（部門長。見るだけの表示）も
// ホームに置ける（画面のメニュー・画面の行き先と同じ決まり）。自分の休暇だけを見る一般社員は置けない。
func TestLeaveAdminShortcutForApprovers(t *testing.T) {
	h := newHarness(t)
	h.setup()
	ctx := context.Background()
	if _, err := modules.Enable(ctx, h.db, modules.Leave, true, nil); err != nil {
		t.Fatal(err)
	}
	dept := testfixture.Department(t, h.db, "SALES", "営業部", 0)
	boss := h.userWithRole("boss1", "approver", dept)
	emp := h.userWithRole("emp9", "employee", dept)

	has := func(v shortcutView, key string) bool {
		for _, c := range v.Catalog {
			if c.Key == key {
				return true
			}
		}
		return false
	}

	var bv, ev shortcutView
	boss.do("GET", "/api/me/shortcuts", nil).decode(t, &bv)
	if !has(bv, "leave_admin") {
		t.Error("部門長（休暇を部署の範囲で見られる承認者）が、休暇の管理をホームに置けません")
	}
	emp.do("GET", "/api/me/shortcuts", nil).decode(t, &ev)
	if has(ev, "leave_admin") {
		t.Error("一般社員（自分の休暇だけを見る）が、休暇の管理をホームに置けます")
	}
}
