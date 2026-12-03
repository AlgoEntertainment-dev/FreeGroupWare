package server_test

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"gyomu/app/internal/approval"
	"gyomu/app/internal/testfixture"
)

// 同じ品目に承認待ちの棚卸の調整があるあいだは、2 件目の調整を受け付けない。
// どちらも「数えた数量 − 申請したときの帳簿の数量」の差で反映するため、2 件とも承認されると差が二重に反映される
// （全体の同時操作の試験で、2 人が同じ品目を数えて申請し、2 件とも承認されて在庫が 2 回分減ったのを発見）。
func TestSecondStocktakeWaitsForThePendingOne(t *testing.T) {
	oh := newOpsHarness(t)
	ctx := context.Background()
	var bossUser int64
	if err := oh.db.Read().QueryRowContext(ctx, `SELECT id FROM app_user WHERE login_id = 'boss'`).Scan(&bossUser); err != nil {
		t.Fatal(err)
	}
	testfixture.EnableApprovalTarget(t, oh.db, "stock_adjustment")
	testfixture.Route(t, oh.db, "stock_adjustment", "部長の承認", 100, "",
		testfixture.RouteStep{StepNo: 1, Name: "部長承認", ApproverKind: approval.ApproverUser, ApproverUserID: bossUser})

	itemID := createdID(t, oh.admin.do("POST", "/api/items", map[string]any{"name": "鋼板", "unit": "枚", "unit_cost": 1500}), "品目")
	createdID(t, oh.emp.do("POST", "/api/stock/moves", map[string]any{"item_id": itemID, "kind": "receive", "quantity_milli": 10000, "moved_on": todayPlus(0)}), "入庫")
	adjust := func(c *client, counted int64) response {
		return c.do("POST", "/api/stock/adjustments", map[string]any{"item_id": itemID, "counted_milli": counted, "counted_on": todayPlus(0), "reason": "破損 2 枚"})
	}
	onHand := func() int64 {
		t.Helper()
		var d struct {
			Item struct {
				OnHand int64 `json:"on_hand_milli"`
			} `json:"item"`
		}
		oh.emp.do("GET", fmt.Sprintf("/api/items/%d", itemID), nil).decode(t, &d)
		return d.Item.OnHand
	}

	first := createdID(t, adjust(oh.emp, 8000), "1 件目の棚卸の調整")

	// 別の人が同じ品目を数えて申請しても、承認待ちの 1 件目があるあいだは断る（帳簿はまだ 10 枚のまま）
	res := adjust(oh.other, 8000)
	if res.status != http.StatusConflict || errorCode(t, res) != "invalid_state" || !strings.Contains(res.errorMessage(), "承認を待っている棚卸の調整") {
		t.Fatalf("承認待ちの調整がある品目に、2 件目の調整を申請できました: %d %s", res.status, res.errorMessage())
	}
	var pending int
	if err := oh.db.Read().QueryRowContext(ctx, `SELECT COUNT(*) FROM stock_adjustment WHERE item_id = ?`, itemID).Scan(&pending); err != nil || pending != 1 {
		t.Fatalf("棚卸の調整の件数: %d %v（1 件のはず）", pending, err)
	}
	if got := onHand(); got != 10000 {
		t.Fatalf("承認の前に在庫が変わりました: %d", got)
	}

	// 1 件目が承認されると差（−2 枚）が 1 回だけ反映され、そのあとは新しく数えた調整を申請できる
	var reqID, ver int64
	if err := oh.db.Read().QueryRowContext(ctx, `SELECT id, version FROM approval_request WHERE target_type = 'stock_adjustment' AND target_id = ? AND status = 'pending'`, first).Scan(&reqID, &ver); err != nil {
		t.Fatalf("1 件目の申請が見つかりません: %v", err)
	}
	if res := oh.boss.do("POST", fmt.Sprintf("/api/approvals/%d/act", reqID), map[string]any{"action": "approve", "comment": "確認しました", "version": ver}); !succeeded(res) {
		t.Fatalf("1 件目を承認できません: %d %s", res.status, res.errorMessage())
	}
	if got := onHand(); got != 8000 {
		t.Fatalf("承認の後の在庫: %d（8000 のはず）", got)
	}
	createdID(t, adjust(oh.other, 7000), "承認の後の棚卸の調整")
	if got := onHand(); got != 8000 {
		t.Errorf("2 件目の承認の前に在庫が変わりました: %d", got)
	}
}
