package purchase_test

import (
	"strings"
	"testing"

	"gyomu/app/internal/biz"
	"gyomu/app/internal/cost"
	"gyomu/app/internal/inventory"
)

// **検収したものを一部使ったあと、検収を取り消そうとしたら何が起きるか。**
//
// 取り消すと、入れた数をまるごと戻す記録を足す。すでに出してしまった分があると、
// 手元の数量がマイナスになる。**そうなる取消は断る**（在庫・引当・原価を壊さないため）。
// 断ったあと、在庫も引当も原価も、取消の前と変わらないことを確かめる。
func TestCancelReceiptRefusedAfterPartOfItWasUsed(t *testing.T) {
	e := newEnv(t)
	pj := e.project(t, "一部だけ使った案件")

	line := stockLine(e.item, 10000, 100) // 10 個・単価 100 円
	line.ProjectID = &pj
	poID := e.order(t, line)
	grID := e.receiveAll(t, poID, 10000)

	if n := e.onHand(t, e.item); n != 10000 {
		t.Fatalf("検収後の在庫 = %d（10000 のはず）", n)
	}
	alloc := e.allocationsOf(t, pj)
	if alloc != 10000 {
		t.Fatalf("検収後の引当 = %d（10000 のはず）", alloc)
	}

	// 10 個のうち 4 個を、この案件で使う（取り置いた引当から出す。原価に入る）
	var allocID int64
	if err := e.db.Read().QueryRowContext(e.ctx, `
        SELECT id FROM stock_allocation WHERE project_id = ? AND status = 'active' ORDER BY id LIMIT 1`, pj).
		Scan(&allocID); err != nil {
		t.Fatal(err)
	}
	inv := inventory.NewService(e.db, nil)
	if _, err := inv.Move(e.ctx, inventory.MoveInput{
		ItemID: e.item, MovedOn: "2026-09-20", Kind: "use", QuantityMilli: 4000,
		ProjectID: &pj, AllocationID: &allocID,
	}, e.actor()); err != nil {
		t.Fatalf("案件で使えません: %v", err)
	}
	onHandBefore, allocBefore := e.onHand(t, e.item), e.allocationsOf(t, pj)
	repBefore, err := cost.NewService(e.db).Report(e.ctx, pj)
	if err != nil {
		t.Fatal(err)
	}
	if onHandBefore != 6000 {
		t.Fatalf("使ったあとの在庫 = %d（6000 のはず）", onHandBefore)
	}
	if repBefore.MaterialStock == 0 {
		t.Fatal("案件へ出したのに材料費が入っていません")
	}

	// ここで検収を取り消す → 10 個ぶんを戻すと在庫が -4 個になるので、**断る**
	err = e.svc.CancelReceipt(e.ctx, grID, "誤って検収した", e.actor())
	if err == nil {
		t.Fatal("**一部を使ったあとでも検収を取り消せてしまいました**（在庫がマイナスになります）")
	}
	// 断り方が利用者に分かること（内部の言葉をそのまま出さない）
	msg := err.Error()
	if se, ok := err.(*biz.StateError); ok {
		msg = se.Message
	}
	if strings.Contains(msg, "insufficient_stock") || strings.Contains(msg, "SQL") || strings.Contains(msg, "constraint") {
		t.Fatalf("**断りの文に内部の言葉が出ています**: %q", msg)
	}

	// 断ったあと、在庫・引当・原価が変わっていないこと
	if n := e.onHand(t, e.item); n != onHandBefore {
		t.Fatalf("断ったのに在庫が変わりました: %d → %d", onHandBefore, n)
	}
	if n := e.allocationsOf(t, pj); n != allocBefore {
		t.Fatalf("断ったのに引当が変わりました: %d → %d", allocBefore, n)
	}
	repAfter, err := cost.NewService(e.db).Report(e.ctx, pj)
	if err != nil {
		t.Fatal(err)
	}
	if repAfter.MaterialStock != repBefore.MaterialStock || repAfter.TotalCost != repBefore.TotalCost {
		t.Fatalf("断ったのに原価が変わりました: 材料 %d → %d / 合計 %d → %d",
			repBefore.MaterialStock, repAfter.MaterialStock, repBefore.TotalCost, repAfter.TotalCost)
	}
	// 検収そのものも生きたまま（中途半端に取り消されていない）
	gr, err := e.svc.GetReceipt(e.ctx, grID)
	if err != nil {
		t.Fatal(err)
	}
	if gr.Status == "cancelled" {
		t.Fatal("**断ったのに検収が取消になっています**")
	}
}
