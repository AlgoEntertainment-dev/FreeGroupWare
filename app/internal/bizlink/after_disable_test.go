package bizlink_test

import (
	"testing"

	"gyomu/app/internal/bizlink"
	"gyomu/app/internal/timeutil"
)

// **連携を「使わない」に戻したあとも、すでにある結びが壊れない。**
//
// 止まるのは「これから新しく結ぶ」ことだけ。すでに結んだものは、
// 元の記録を変えれば付いてきて、取り消せば外れる。
// 途中で止まると、片方だけ残って直しようが無くなる。
func TestExistingLinksStayConsistentAfterTurningTheIntegrationOff(t *testing.T) {
	e := newEnv(t)
	e.useLink(false)
	e.enableRule(bizlink.SourceScheduleEvent)

	// ① 予定 → 期限（印つきの予定）
	evID := e.event("現場の立会い", "2026-09-12", true, false)
	// ② 期限 → 予定（写しの予定）
	itemID := e.deadlineItem("invoice_payment", "I-0001 お得意先A", "2026-09-15", 1)
	mirrorID, _, err := e.links.AddToSchedule(e.ctx, itemID, e.viewer(), e.actor)
	if err != nil {
		t.Fatalf("写しの予定を作れません: %v", err)
	}
	if _, err := e.dl.Scan(e.ctx); err != nil {
		t.Fatal(err)
	}
	if n := e.countItems(bizlink.SourceScheduleEvent); n != 1 {
		t.Fatalf("予定から作った期限 = %d 件（1 件のはず）", n)
	}

	// --- ここで連携を「使わない」に戻す ---
	if err := e.links.Update(e.ctx, bizlink.ScheduleDeadline, false, false, e.actor); err != nil {
		t.Fatal(err)
	}
	if use, _ := e.links.Use(e.ctx, bizlink.ScheduleDeadline); use {
		t.Fatal("使わない設定にできていません")
	}

	// 1) 新しく結ぶのは止まる
	other := e.deadlineItem("invoice_payment", "I-0002 お得意先B", "2026-09-16", 2)
	if _, _, err := e.links.AddToSchedule(e.ctx, other, e.viewer(), e.actor); err == nil {
		t.Fatal("**使わない設定なのに、新しく予定を作れました**")
	}

	// 2) すでにある期限は残る。**元の予定の日を変えたら、期限も動く**
	if _, err := e.db.Write().ExecContext(e.ctx,
		`UPDATE schedule_event SET start_at = ?, end_at = ?, updated_at = ? WHERE id = ?`,
		"2026-09-11T00:00:00+09:00", "2026-09-11T23:59:00+09:00", timeutil.NowString(), evID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.dl.Scan(e.ctx); err != nil {
		t.Fatal(err)
	}
	if n := e.countItems(bizlink.SourceScheduleEvent); n != 1 {
		t.Fatalf("**日を変えたら期限が %d 件になりました**（1 件のはず。増やさない・消さない）", n)
	}
	var due string
	if err := e.db.Read().QueryRowContext(e.ctx,
		`SELECT due_on FROM deadline_item WHERE source = ? AND status <> 'done'`,
		bizlink.SourceScheduleEvent).Scan(&due); err != nil {
		t.Fatal(err)
	}
	if due != "2026-09-11" {
		t.Fatalf("**使わない設定にしたら、日付の変更が期限へ届かなくなりました**: %s", due)
	}

	// 3) 元の予定を取り消すと、期限も外れる（片方だけ残さない）
	if _, err := e.db.Write().ExecContext(e.ctx,
		`UPDATE schedule_event SET deleted_at = ? WHERE id = ?`, timeutil.NowString(), evID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.dl.Scan(e.ctx); err != nil {
		t.Fatal(err)
	}
	if n := e.countItems(bizlink.SourceScheduleEvent); n != 0 {
		t.Fatalf("**予定を取り消したのに期限が %d 件残っています**", n)
	}

	// 4) すでに作った写しの予定は残り、1 件ずつ外せる
	if e.countEvents() < 1 {
		t.Fatal("写しの予定が消えています")
	}
	if err := e.links.RemoveFromSchedule(e.ctx, itemID, e.actor); err != nil {
		t.Fatalf("**使わない設定にすると、結びを外せなくなりました**: %v", err)
	}
	var left int
	if err := e.db.Read().QueryRowContext(e.ctx,
		`SELECT COUNT(*) FROM schedule_event WHERE id = ? AND deleted_at IS NULL`, mirrorID).Scan(&left); err != nil {
		t.Fatal(err)
	}
	if left != 0 {
		t.Fatal("写しの予定を外せていません")
	}
	// 元の期限は残る（外したのは予定だけ）
	var status string
	if err := e.db.Read().QueryRowContext(e.ctx,
		`SELECT status FROM deadline_item WHERE id = ?`, itemID).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status == "done" {
		t.Fatal("**予定から外したら、元の期限まで片付いてしまいました**")
	}
}
