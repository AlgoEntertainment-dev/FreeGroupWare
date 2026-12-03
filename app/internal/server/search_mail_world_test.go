package server_test

import (
	"fmt"
	"testing"

	"gyomu/app/internal/testfixture"
)

// ---------------------------------------------------------------------------
// 横断検索の試験の世界（search_world_test.go）に、統合で足した種類と決まりを加える（seed の最後に呼ぶ）。
//   - 社内メール: 送った・受け取った・下書き・ごみ箱へ移した・自分の箱から完全に消した、の目印（印ml…）つきのメール
//   - 予定の代理: 持ち主（ownerD）の非公開の予定（印evD）と、中身も任された人（delegP）・中身は任されていない人（delegN）
//
// 役割ごとの「検索で見える ⊆ 一覧で見える」（TestSearchVisibleIsSubsetOfListsForEveryRole）は、ここで足した種類の一覧の確かめ
// （oracles）と、足した利用者（w.c）も使う。
// ---------------------------------------------------------------------------

// worldExtraSeeds は、試験の世界の seed の最後に呼ぶ、統合で足した記録の作り方。
var worldExtraSeeds []func(w *sworld)

func init() {
	worldKinds["ml"] = "mail_message"
	// 社内メールの一覧（受信・送信済み）と下書きの一覧。ごみ箱は「削除済みを含む」でだけ探すので、ここには入れない
	oracles["mail_message"] = func(t *testing.T, _ *sworld, c *client, _ map[int64]bool) map[int64]bool {
		return mailListedIDs(t, c, false)
	}
	worldExtraSeeds = append(worldExtraSeeds, seedWorldMail, seedWorldDelegation)
}

// mailListedIDs は、社内メールの一覧の API（受信・送信済み・下書き。withTrash ならごみ箱も）で見えるメールの ID。
func mailListedIDs(t *testing.T, c *client, withTrash bool) map[int64]bool {
	t.Helper()
	sets := []map[int64]bool{
		listIDs(t, c, "/api/mail/messages?folder=inbox&per_page=200", "items"),
		listIDs(t, c, "/api/mail/messages?folder=sent&per_page=200", "items"),
		listIDs(t, c, "/api/mail/drafts?per_page=200", "items"),
	}
	if withTrash {
		sets = append(sets, listIDs(t, c, "/api/mail/messages?folder=trash&per_page=200", "items"))
	}
	return union(sets...)
}

// worldMail は、社内メールを、送信の API と同じ順（下書き → 宛先・添付 → 送信済み → 箱の行）で DB に入れる。
// send が false なら下書きのまま。file があれば、その名前の添付（中身の無い記録だけ）を付ける。
func (w *sworld) worldMail(from int64, to []int64, subject, body, file string, send bool) int64 {
	now := w.now
	id := w.exec(`INSERT INTO mail_message (sender_id, status, kind, subject, body, created_at, updated_at)
        VALUES (?, 'draft', 'new', ?, ?, ?, ?)`, from, subject, body, now, now)
	for i, u := range to {
		w.exec(`INSERT INTO mail_recipient (message_id, user_id, sort_order) VALUES (?, ?, ?)`, id, u, i)
	}
	files := 0
	if file != "" {
		w.exec(`INSERT INTO mail_attachment (message_id, file_name, ext, format, content_type, size_bytes, sha256, stored_name, added_by, created_at)
            VALUES (?, ?, '.pdf', 'pdf', 'application/pdf', 10, 'x', ?, ?, ?)`, id, file, fmt.Sprintf("209901/%032d.pdf", id), from, now)
		files = 1
	}
	if !send {
		return id
	}
	w.exec(`UPDATE mail_message SET status = 'sent', sent_at = ?, updated_at = ?, recipient_count = ?, attachment_count = ?, version = version + 1
        WHERE id = ?`, now, now, len(to), files, id)
	w.exec(`INSERT INTO mail_box (message_id, user_id, role, sent_at, is_unread) VALUES (?, ?, 'sender', ?, 0)`, id, from, now)
	for _, u := range to {
		w.exec(`INSERT INTO mail_box (message_id, user_id, role, sent_at, is_unread) VALUES (?, ?, 'recipient', ?, 1)`, id, u, now)
	}
	return id
}

// seedWorldMail は、社内メールの目印つきのメールを入れる。
func seedWorldMail(w *sworld) {
	note := func(label string) string { return commonTerm + " " + mark("ml", label) }
	u := w.user
	// A: 管理者 → 青木（一般社員・部署 A）。添付あり
	w.set("ml", "A", w.worldMail(u["admin"], []int64{u["empA"]}, note("A")+" 月次の打ち合わせ", "来週の打ち合わせの資料を送ります。", "月次資料.pdf", true))
	// B: 上田（部署 B）→ 江藤（閲覧専用）・小野（承認者）
	w.set("ml", "B", w.worldMail(u["empB"], []int64{u["viewerA"], u["approverA"]}, note("B")+" 開発の進み具合", "開発部からの報告です。", "", true))
	// D: 青木の下書き（宛先は上田。青木だけが探せる）
	w.set("ml", "D", w.worldMail(u["empA"], []int64{u["empB"]}, note("D")+" 書きかけの提案", "まだ送っていない下書きです。", "", false))
	// T: 上田 → 青木。青木はごみ箱へ移した（青木は「削除済みを含む」でだけ探せる。上田は送信済みで探せる）
	tr := w.worldMail(u["empB"], []int64{u["empA"]}, note("T")+" ごみ箱へ移したメール", "ごみ箱の試験です。", "", true)
	w.exec(`UPDATE mail_box SET trashed_at = ? WHERE message_id = ? AND user_id = ?`, w.now, tr, u["empA"])
	w.set("ml", "T", tr)
	// P: 上田 → 青木。青木は自分の箱から完全に消した（上田だけが探せる）
	pg := w.worldMail(u["empB"], []int64{u["empA"]}, note("P")+" 完全に消したメール", "自分の箱から消す試験です。", "", true)
	w.exec(`UPDATE mail_box SET trashed_at = ?, purged_at = ? WHERE message_id = ? AND user_id = ?`, w.now, w.now, pg, u["empA"])
	w.set("ml", "P", pg)
}

// seedWorldDelegation は、予定の代理（持ち主 ownerD の非公開の予定と、中身も任された delegP・中身は任されていない delegN）を入れる。
func seedWorldDelegation(w *sworld) {
	h, now := w.h, w.now
	w.emp["D"] = testfixture.Employee(w.t, h.db, "ED1", "木下", "六郎", w.deptB)
	w.emp["DP"] = testfixture.Employee(w.t, h.db, "ED2", "久保", "七郎", w.deptA)
	w.emp["DN"] = testfixture.Employee(w.t, h.db, "ED3", "佐野", "八郎", w.deptA)
	w.user["ownerD"] = testfixture.User(w.t, h.db, "ownerD", "木下六郎", w.emp["D"], "employee")
	w.user["delegP"] = testfixture.User(w.t, h.db, "delegP", "久保七郎", w.emp["DP"], "employee")
	w.user["delegN"] = testfixture.User(w.t, h.db, "delegN", "佐野八郎", w.emp["DN"], "employee")
	w.set("ev", "D", w.exec(`INSERT INTO schedule_event (title, start_at, end_at, scope, owner_employee_id, department_id, location, note,
        is_private, created_by, created_at, updated_at)
        VALUES (?, '2026-09-12T01:00:00Z', '2026-09-12T02:00:00Z', 'personal', ?, ?, '面談', '', 1, ?, ?, ?)`,
		commonTerm+" "+mark("ev", "D")+" 非公開の代理", w.emp["D"], w.deptB, w.user["ownerD"], now, now))
	for _, g := range []struct {
		login   string
		private int
	}{{"delegP", 1}, {"delegN", 0}} {
		w.exec(`INSERT INTO schedule_delegation (owner_user_id, delegate_user_id, level, include_private, created_at, created_by, updated_at, updated_by)
            VALUES (?, ?, 'view', ?, ?, ?, ?, ?)`, w.user["ownerD"], w.user[g.login], g.private, now, w.user["ownerD"], now, w.user["ownerD"])
	}
	for _, login := range []string{"ownerD", "delegP", "delegN"} {
		w.c[login] = h.login(login, testfixture.TestPassword)
	}
}
