package bizlink_test

// 予定と期限通知の連携の試験。
//
// 見るところ（2026-09-25 の持ち主の指示 §3）
//   - **連携しなくても各機能は単独で使える**（使わない設定では、期限も予定も増えない）
//   - 予定 → 期限通知（印を外す・予定を消すと、期限も外れる）
//   - 期限通知 → 予定（終日・個人の範囲・期限の印は付けない＝往復しない）
//   - もう一度押しても増えない
//   - 連携を解いても、元の業務は取り消さない
//   - 期日が動いたら予定も動き、片付いたら予定も消える（処理済みの督促を残さない）
//   - 非公開の個人の予定は、期限の一覧に出さない

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"gyomu/app/internal/biz"
	"gyomu/app/internal/bizlink"
	"gyomu/app/internal/deadline"
	"gyomu/app/internal/modules"
	"gyomu/app/internal/schedule"
	"gyomu/app/internal/store"
	"gyomu/app/internal/testfixture"
	"gyomu/app/internal/timeutil"
)

type env struct {
	t      *testing.T
	ctx    context.Context
	db     *store.DB
	links  *bizlink.Service
	dl     *deadline.Service
	actor  biz.Actor
	empID  int64
	userID int64
	now    time.Time
}

func newEnv(t *testing.T) *env {
	t.Helper()
	db := testfixture.NewDB(t)
	testfixture.Company(t, db, "試験株式会社")
	dept := testfixture.Department(t, db, "D01", "業務部", 0)
	empID := testfixture.Employee(t, db, "E001", "山田", "太郎", dept)
	userID := testfixture.User(t, db, "yamada", "山田 太郎", empID, "admin")
	ctx := context.Background()
	for _, m := range []string{modules.Deadline, modules.Schedule, modules.Invoice, modules.Customer} {
		if _, err := modules.Enable(ctx, db, m, true, nil); err != nil {
			t.Fatalf("%s を有効にできません: %v", m, err)
		}
	}
	e := &env{
		t: t, ctx: ctx, db: db,
		links: bizlink.NewService(db), dl: deadline.NewService(db),
		actor: biz.Actor{UserID: userID, LoginID: "yamada"}, empID: empID, userID: userID,
	}
	e.dl.SetClock(func() time.Time { return e.now })
	at, _ := time.ParseInLocation("2006-01-02 15:04", "2026-09-10 08:00", timeutil.JST)
	e.now = at.UTC()
	return e
}

// useLink は連携を使う設定にする（既定は「使わない」）。
func (e *env) useLink(defaultOn bool) {
	e.t.Helper()
	if err := e.links.Update(e.ctx, bizlink.ScheduleDeadline, true, defaultOn, e.actor); err != nil {
		e.t.Fatalf("連携を使う設定にできません: %v", err)
	}
}

// enableRule は期限の連携元を使う設定にする（既定は「使わない」）。
func (e *env) enableRule(source string) {
	e.t.Helper()
	if _, err := e.db.Write().ExecContext(e.ctx,
		`UPDATE deadline_rule SET enabled = 1 WHERE source = ?`, source); err != nil {
		e.t.Fatal(err)
	}
}

// event は予定を 1 件作る（deadlineOn なら「期限通知にも登録」の印つき）。
func (e *env) event(title, date string, deadlineOn, private bool) int64 {
	e.t.Helper()
	var id int64
	err := e.db.Tx(e.ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(e.ctx, `
            INSERT INTO schedule_event (title, start_at, end_at, all_day, scope, owner_employee_id,
                    is_private, deadline_enabled, created_by, created_at, updated_at)
            VALUES (?, ?, ?, 1, 'personal', ?, ?, ?, ?, ?, ?)`,
			title, date+"T00:00:00+09:00", date+"T23:59:00+09:00", e.empID,
			b(private), b(deadlineOn), e.userID, timeutil.NowString(), timeutil.NowString())
		if err != nil {
			return err
		}
		id, _ = res.LastInsertId()
		return nil
	})
	if err != nil {
		e.t.Fatal(err)
	}
	return id
}

// deadlineItem は期限を 1 件、直に作る（元の業務の代わり）。
func (e *env) deadlineItem(source, title, due string, sourceID int64) int64 {
	e.t.Helper()
	var id int64
	err := e.db.Tx(e.ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(e.ctx, `
            INSERT INTO deadline_item (source, source_id, due_on, title, link_path,
                    assignee_employee_id, status, created_at)
            VALUES (?, ?, ?, ?, ?, ?, 'open', ?)`,
			source, sourceID, due, title, "/invoices/1", e.empID, timeutil.NowString())
		if err != nil {
			return err
		}
		id, _ = res.LastInsertId()
		return nil
	})
	if err != nil {
		e.t.Fatal(err)
	}
	return id
}

func (e *env) viewer() schedule.Viewer {
	return schedule.Viewer{UserID: e.userID, EmployeeID: &e.empID}
}

func (e *env) countItems(source string) int {
	e.t.Helper()
	var n int
	if err := e.db.Read().QueryRowContext(e.ctx,
		`SELECT COUNT(*) FROM deadline_item WHERE source = ? AND status <> 'done'`, source).Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return n
}

func (e *env) countEvents() int {
	e.t.Helper()
	var n int
	if err := e.db.Read().QueryRowContext(e.ctx,
		`SELECT COUNT(*) FROM schedule_event WHERE deleted_at IS NULL`).Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return n
}

func b(v bool) int {
	if v {
		return 1
	}
	return 0
}

// --- 連携を使わないとき ---------------------------------------------------------

// **連携を使わない設定では、何も増えない。**各機能は単独で使える。
func TestWithoutIntegrationNothingHappens(t *testing.T) {
	e := newEnv(t)
	e.enableRule(bizlink.SourceScheduleEvent)
	// 印のついた予定があっても、連携の設定が「使わない」なら…
	// （印そのものは口の側で落とすので、ここでは直に立てて、期限の側の動きを見る）
	e.event("打合せ", "2026-09-12", true, false)

	use, err := e.links.Use(e.ctx, bizlink.ScheduleDeadline)
	if err != nil {
		t.Fatal(err)
	}
	if use {
		t.Fatal("既定で連携が使う設定になっています（既存の会社に黙って足さない決まり）")
	}
	on, err := e.links.DefaultOn(e.ctx, bizlink.ScheduleDeadline)
	if err != nil {
		t.Fatal(err)
	}
	if on {
		t.Fatal("使わない連携なのに、はじめからチェックが入る設定になっています")
	}

	// 期限の側から予定を作る操作も断られる
	itemID := e.deadlineItem("invoice_payment", "I-0001 お得意先A", "2026-09-15", 1)
	if _, _, err := e.links.AddToSchedule(e.ctx, itemID, e.viewer(), e.actor); err == nil {
		t.Fatal("**連携を使わない設定なのに、予定が作れてしまいます**")
	}
	if e.countEvents() != 1 {
		t.Fatalf("予定の数 = %d（増えていないはず）", e.countEvents())
	}
}

// --- ① 予定 → 期限通知 ---------------------------------------------------------

// 印をつけた予定が期限の一覧に出る。印を外すと外れる。
func TestScheduleToDeadline(t *testing.T) {
	e := newEnv(t)
	e.useLink(false)
	e.enableRule(bizlink.SourceScheduleEvent)

	id := e.event("提出の期限", "2026-09-12", true, false)
	if _, err := e.dl.Scan(e.ctx); err != nil {
		t.Fatal(err)
	}
	if n := e.countItems(bizlink.SourceScheduleEvent); n != 1 {
		t.Fatalf("期限 = %d 件（1 件のはず）", n)
	}

	// 印を外すと、期限の一覧からも外れる
	if _, err := e.db.Write().ExecContext(e.ctx,
		`UPDATE schedule_event SET deadline_enabled = 0 WHERE id = ?`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := e.dl.Scan(e.ctx); err != nil {
		t.Fatal(err)
	}
	if n := e.countItems(bizlink.SourceScheduleEvent); n != 0 {
		t.Fatalf("印を外したのに期限 = %d 件（0 件のはず）", n)
	}
}

// **非公開の個人の予定は、期限の一覧に出さない**（件名が人に見えてしまうため）。
func TestPrivateEventIsNotPublished(t *testing.T) {
	e := newEnv(t)
	e.useLink(false)
	e.enableRule(bizlink.SourceScheduleEvent)

	e.event("私用（非公開）", "2026-09-12", true, true)
	if _, err := e.dl.Scan(e.ctx); err != nil {
		t.Fatal(err)
	}
	if n := e.countItems(bizlink.SourceScheduleEvent); n != 0 {
		t.Fatalf("**非公開の予定が期限の一覧に出ています**: %d 件", n)
	}
}

// --- ② 期限通知 → 予定 ---------------------------------------------------------

// 期限から写しの予定を作る。終日・個人の範囲で、期限の印は付けない（往復しない）。
func TestDeadlineToSchedule(t *testing.T) {
	e := newEnv(t)
	e.useLink(false)
	itemID := e.deadlineItem("invoice_payment", "I-0001 お得意先A", "2026-09-15", 1)

	eventID, created, err := e.links.AddToSchedule(e.ctx, itemID, e.viewer(), e.actor)
	if err != nil {
		t.Fatalf("予定を作れません: %v", err)
	}
	if !created {
		t.Fatal("作ったのに created が false です")
	}

	var allDay, private, dlOn int
	var scope, startAt, title string
	var owner sql.NullInt64
	if err := e.db.Read().QueryRowContext(e.ctx, `
        SELECT all_day, is_private, deadline_enabled, scope, start_at, title, owner_employee_id
          FROM schedule_event WHERE id = ?`, eventID).
		Scan(&allDay, &private, &dlOn, &scope, &startAt, &title, &owner); err != nil {
		t.Fatal(err)
	}
	if allDay != 1 {
		t.Error("**終日の予定になっていません**（期限は日付しか持たないので、勝手な時刻を付けない）")
	}
	if scope != "personal" {
		t.Errorf("範囲 = %s（個人のはず。勝手に全社へ出さない）", scope)
	}
	if dlOn != 0 {
		t.Error("**写しの予定に期限通知の印が付いています**（往復して増えます）")
	}
	if startAt[:10] != "2026-09-15" {
		t.Errorf("日付 = %s（期限の日 2026-09-15 のはず）", startAt[:10])
	}
	if !owner.Valid || owner.Int64 != e.empID {
		t.Error("持ち主が期限の担当者になっていません")
	}

	// もう一度押しても増えない
	again, created2, err := e.links.AddToSchedule(e.ctx, itemID, e.viewer(), e.actor)
	if err != nil {
		t.Fatal(err)
	}
	if created2 {
		t.Fatal("**2 回目で、もう 1 つ予定が作られています**")
	}
	if again != eventID {
		t.Fatalf("2 回目の予定 = %d（1 回目と同じ %d のはず）", again, eventID)
	}
	if e.countEvents() != 1 {
		t.Fatalf("予定の数 = %d（1 件のはず）", e.countEvents())
	}

	// 一覧に出す状態も引ける
	states, err := e.links.LinkStates(e.ctx, []int64{itemID})
	if err != nil {
		t.Fatal(err)
	}
	if !states[itemID].Linked || states[itemID].EventID != eventID {
		t.Fatalf("結びの状態が引けません: %+v", states[itemID])
	}
}

// **写しの予定は、それ自体では知らせない。**
//
// 期限の知らせは期限通知の側から届く。写しの予定がさらに「予定を入れました」の
// お知らせを出すと、同じ 1 件で 2 通届いてしまう。
func TestMirrorEventSendsNoNoticeOfItsOwn(t *testing.T) {
	e := newEnv(t)
	e.useLink(false)
	itemID := e.deadlineItem("invoice_payment", "I-0002 重複の確認", "2026-09-15", 1)

	before := e.countNotifications()
	if _, _, err := e.links.AddToSchedule(e.ctx, itemID, e.viewer(), e.actor); err != nil {
		t.Fatalf("予定を作れません: %v", err)
	}
	if after := e.countNotifications(); after != before {
		t.Fatalf("写しの予定でお知らせが %d 件増えました（増えないはず）", after-before)
	}
	// 連携を解いたときも同じ（「予定を取り消しました」を出さない）
	if err := e.links.RemoveFromSchedule(e.ctx, itemID, e.actor); err != nil {
		t.Fatalf("予定から外せません: %v", err)
	}
	if after := e.countNotifications(); after != before {
		t.Fatalf("写しの予定を外してお知らせが %d 件増えました（増えないはず）", after-before)
	}
}

// countNotifications は、いまある知らせの数（種類を問わない）。
func (e *env) countNotifications() int {
	e.t.Helper()
	var n int
	if err := e.db.Read().QueryRowContext(e.ctx, `SELECT COUNT(*) FROM notification`).Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return n
}

// 予定から作った期限を、さらに予定へ写すことはできない（往復を止める）。
func TestCannotMirrorScheduleOriginDeadline(t *testing.T) {
	e := newEnv(t)
	e.useLink(false)
	e.enableRule(bizlink.SourceScheduleEvent)
	id := e.event("提出の期限", "2026-09-12", true, false)
	if _, err := e.dl.Scan(e.ctx); err != nil {
		t.Fatal(err)
	}
	var itemID int64
	if err := e.db.Read().QueryRowContext(e.ctx,
		`SELECT id FROM deadline_item WHERE source = ? AND source_id = ?`,
		bizlink.SourceScheduleEvent, id).Scan(&itemID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.links.AddToSchedule(e.ctx, itemID, e.viewer(), e.actor); err == nil {
		t.Fatal("**予定から作った期限を、さらに予定へ写せてしまいます**（往復して増えます）")
	}
}

// 連携を解くと、写しの予定だけが消える。**元の業務（期限）は残る。**
func TestUnlinkRemovesOnlyTheMirror(t *testing.T) {
	e := newEnv(t)
	e.useLink(false)
	itemID := e.deadlineItem("invoice_payment", "I-0001 お得意先A", "2026-09-15", 1)
	if _, _, err := e.links.AddToSchedule(e.ctx, itemID, e.viewer(), e.actor); err != nil {
		t.Fatal(err)
	}
	if err := e.links.RemoveFromSchedule(e.ctx, itemID, e.actor); err != nil {
		t.Fatalf("解けません: %v", err)
	}
	if e.countEvents() != 0 {
		t.Fatalf("予定 = %d 件（0 件のはず）", e.countEvents())
	}
	var status string
	if err := e.db.Read().QueryRowContext(e.ctx,
		`SELECT status FROM deadline_item WHERE id = ?`, itemID).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status != "open" {
		t.Fatalf("**予定を消したら、元の期限まで片付いています**: %s", status)
	}
	// 解いたあと、もう一度つなげる
	if _, created, err := e.links.AddToSchedule(e.ctx, itemID, e.viewer(), e.actor); err != nil || !created {
		t.Fatalf("解いたあとにつなげません: created=%v err=%v", created, err)
	}
}

// --- 期日が動いたとき・片付いたとき --------------------------------------------

// 期日が動いたら、写しの予定も動く（**元の業務が正**）。
func TestReconcileMovesMirror(t *testing.T) {
	e := newEnv(t)
	e.useLink(false)
	itemID := e.deadlineItem("invoice_payment", "I-0001 お得意先A", "2026-09-15", 1)
	eventID, _, err := e.links.AddToSchedule(e.ctx, itemID, e.viewer(), e.actor)
	if err != nil {
		t.Fatal(err)
	}
	// 元の業務の期日が変わった＝古い期限が自動で片付き、新しい期限ができる
	if _, err := e.db.Write().ExecContext(e.ctx,
		`UPDATE deadline_item SET status = 'done', completed_at = ?, completed_by = NULL WHERE id = ?`,
		timeutil.NowString(), itemID); err != nil {
		t.Fatal(err)
	}
	newItem := e.deadlineItem("invoice_payment", "I-0001 お得意先A", "2026-10-20", 1)

	moved, removed, err := e.links.Reconcile(e.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if moved != 1 || removed != 0 {
		t.Fatalf("動かした = %d・消した = %d（1・0 のはず）", moved, removed)
	}
	var startAt string
	var linked int64
	if err := e.db.Read().QueryRowContext(e.ctx,
		`SELECT e.start_at, l.deadline_item_id FROM schedule_event e
           JOIN schedule_deadline_link l ON l.event_id = e.id WHERE e.id = ?`, eventID).
		Scan(&startAt, &linked); err != nil {
		t.Fatal(err)
	}
	if startAt[:10] != "2026-10-20" {
		t.Fatalf("予定の日 = %s（新しい期日 2026-10-20 のはず）", startAt[:10])
	}
	if linked != newItem {
		t.Fatalf("結び先 = %d（新しい期限 %d のはず）", linked, newItem)
	}
}

// 元の業務が片付いたら、写しの予定も消える（**処理済みの督促を残さない**）。
func TestReconcileRemovesMirrorWhenSettled(t *testing.T) {
	e := newEnv(t)
	e.useLink(false)
	itemID := e.deadlineItem("invoice_payment", "I-0001 お得意先A", "2026-09-15", 1)
	if _, _, err := e.links.AddToSchedule(e.ctx, itemID, e.viewer(), e.actor); err != nil {
		t.Fatal(err)
	}
	// 入金があった＝期限が自動で片付いた（新しい期限は無い）
	if _, err := e.db.Write().ExecContext(e.ctx,
		`UPDATE deadline_item SET status = 'done', completed_at = ?, completed_by = NULL WHERE id = ?`,
		timeutil.NowString(), itemID); err != nil {
		t.Fatal(err)
	}
	moved, removed, err := e.links.Reconcile(e.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if moved != 0 || removed != 1 {
		t.Fatalf("動かした = %d・消した = %d（0・1 のはず）", moved, removed)
	}
	if e.countEvents() != 0 {
		t.Fatalf("片付いたのに予定 = %d 件（0 件のはず）", e.countEvents())
	}
}

// 人が「完了」にした期限は、勝手に予定を消さない（自動で片付いたものだけ扱う）。
func TestReconcileLeavesManuallyCompleted(t *testing.T) {
	e := newEnv(t)
	e.useLink(false)
	itemID := e.deadlineItem("invoice_payment", "I-0001 お得意先A", "2026-09-15", 1)
	if _, _, err := e.links.AddToSchedule(e.ctx, itemID, e.viewer(), e.actor); err != nil {
		t.Fatal(err)
	}
	if _, err := e.db.Write().ExecContext(e.ctx,
		`UPDATE deadline_item SET status = 'done', completed_at = ?, completed_by = ? WHERE id = ?`,
		timeutil.NowString(), e.userID, itemID); err != nil {
		t.Fatal(err)
	}
	moved, removed, err := e.links.Reconcile(e.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if moved != 0 || removed != 0 {
		t.Fatalf("人が完了にしたものを動かしています（動かした %d・消した %d）", moved, removed)
	}
	if e.countEvents() != 1 {
		t.Fatalf("予定 = %d 件（1 件のまま残るはず）", e.countEvents())
	}
}

// --- 設定 --------------------------------------------------------------------

// 相手の機能を使っていなければ、連携を使う設定にできない（**勝手に有効化しない**）。
func TestCannotEnableWhenModuleOff(t *testing.T) {
	e := newEnv(t)
	if _, err := modules.Disable(e.ctx, e.db, modules.Deadline, nil); err != nil {
		t.Fatal(err)
	}
	err := e.links.Update(e.ctx, bizlink.ScheduleDeadline, true, false, e.actor)
	if !biz.IsCode(err, "module_disabled") {
		t.Fatalf("機能が無効なのに連携を使う設定にできてしまいます: %v", err)
	}
	list, err := e.links.List(e.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) == 0 || list[0].Available {
		t.Fatal("使えない連携が「使える」と出ています")
	}
	if list[0].UnavailableReason == "" {
		t.Error("使えない理由が出ていません（画面で案内できません）")
	}
}
