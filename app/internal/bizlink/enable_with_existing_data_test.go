package bizlink_test

import (
	"testing"

	"gyomu/app/internal/bizlink"
)

// **すでに記録がある会社で連携を「使う」にしても、過去の記録へ一括で作らない。**
//
// 連携を入れた会社に、何年ぶんもの予定・請求・発注がある。そこで有効にした瞬間に
// 期限や通知が何百件も湧くと、本当に見るべきものが埋もれる。
//
// 仕組み：予定から期限を作るのは「期限通知にも登録」の印（deadline_enabled）が
// ついた予定だけ。印は**その予定を作る・直すときに人が付ける**もので、既定は付かない。
// だから、連携を有効にしただけでは、既存の予定に印は付かず、何も作られない。
func TestTurningTheIntegrationOnDoesNotBackfillExistingRecords(t *testing.T) {
	e := newEnv(t)
	e.enableRule(bizlink.SourceScheduleEvent)

	// 連携を使う前から、予定がたくさんある（印は付いていない）
	for _, d := range []string{"2026-09-10 09:00", "2026-09-11 09:00", "2026-09-12 00:00", "2026-09-12 13:00"} {
		e.eventUTC("既存の予定 "+d, d, d[11:] == "00:00", false)
	}
	if n := e.countEvents(); n != 4 {
		t.Fatalf("下ごしらえの予定 = %d 件（4 件のはず）", n)
	}

	// ここで連携を「使う」にする
	e.useLink(false)
	if _, err := e.dl.Scan(e.ctx); err != nil {
		t.Fatal(err)
	}
	if n := e.countItems(bizlink.SourceScheduleEvent); n != 0 {
		t.Fatalf("**連携を有効にしただけで、既存の予定から期限が %d 件できました**", n)
	}
	var notices int
	if err := e.db.Read().QueryRowContext(e.ctx, `SELECT COUNT(*) FROM notification`).Scan(&notices); err != nil {
		t.Fatal(err)
	}
	if notices != 0 {
		t.Fatalf("**連携を有効にしただけで、お知らせが %d 件できました**", notices)
	}

	// 「はじめからチェックを入れる」設定にしても、既存の予定には付かない
	if err := e.links.Update(e.ctx, bizlink.ScheduleDeadline, true, true, e.actor); err != nil {
		t.Fatal(err)
	}
	if _, err := e.dl.Scan(e.ctx); err != nil {
		t.Fatal(err)
	}
	if n := e.countItems(bizlink.SourceScheduleEvent); n != 0 {
		t.Fatalf("**「はじめからチェック」の設定で、既存の予定に %d 件さかのぼって付きました**", n)
	}

	// 有効にしたあと、**人が印を付けた予定だけ**が期限になる
	e.eventUTC("これから入れる予定", "2026-09-11 10:00", false, true)
	if _, err := e.dl.Scan(e.ctx); err != nil {
		t.Fatal(err)
	}
	if n := e.countItems(bizlink.SourceScheduleEvent); n != 1 {
		t.Fatalf("印を付けた予定の期限 = %d 件（1 件のはず）", n)
	}
}
