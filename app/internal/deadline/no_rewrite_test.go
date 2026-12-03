package deadline_test

// 見回りは「変わったものだけ書く」（2026-09-27 の軽量化）。
//
// 1 時間ごとに動くので、開いている期限を毎回すべて書き直すと、書き込みだけが増える。
// **書かなくなったせいで、変わったものが反映されない**ことが無いように確かめる。

import (
	"strings"
	"testing"

	"gyomu/app/internal/claim"
	"gyomu/app/internal/deadline"
)

// writes は、書き込みの側で起きた変更の総数（SQLite の total_changes）。
func (e *denv) writes(t *testing.T) int64 {
	t.Helper()
	var n int64
	if err := e.db.Write().QueryRowContext(e.ctx, `SELECT total_changes()`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestScanWritesOnlyWhatChanged(t *testing.T) {
	e := newDEnv(t)
	cid, err := e.clm.Save(e.ctx, claim.Input{Title: "最初の件名", ReceivedOn: "2026-09-10",
		AssigneeEmployeeID: &e.satoEmp, ResponseDueOn: "2026-09-12"}, e.admin)
	if err != nil {
		t.Fatal(err)
	}
	if r := e.scan(); r.Created != 1 {
		t.Fatalf("初回の見回り: %+v", r)
	}

	// --- 何も変わっていないとき: 書かない ---
	// 知らせ直しの書き込みが混ざらないよう、同じ日に 2 回目を済ませてから測る
	e.scan()
	before := e.writes(t)
	if r := e.scan(); r.Created != 0 || r.Notified != 0 || r.Closed != 0 {
		t.Fatalf("変わっていないのに動きました: %+v", r)
	}
	if n := e.writes(t) - before; n != 0 {
		t.Fatalf("**変わっていないのに %d 回書きました**（見回りは 1 時間ごとに動きます）", n)
	}

	// --- 件名が変わったとき: 書く ---
	c, err := e.clm.Get(e.ctx, cid)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.clm.Save(e.ctx, claim.Input{ID: cid, Title: "直した件名", ReceivedOn: c.ReceivedOn,
		AssigneeEmployeeID: c.AssigneeEmployeeID, ResponseDueOn: c.ResponseDueOn, Version: c.Version}, e.admin); err != nil {
		t.Fatal(err)
	}
	e.scan()
	items := e.items("")
	if len(items) != 1 || !strings.Contains(items[0].Title, "直した件名") {
		t.Fatalf("**件名の変更が期限に届いていません**: %+v", items)
	}

	// --- 担当が変わったとき: 書く ---
	c, _ = e.clm.Get(e.ctx, cid)
	if _, err := e.clm.Save(e.ctx, claim.Input{ID: cid, Title: c.Title, ReceivedOn: c.ReceivedOn,
		AssigneeEmployeeID: nil, ResponseDueOn: c.ResponseDueOn, Version: c.Version}, e.admin); err != nil {
		t.Fatal(err)
	}
	e.scan()
	var assignee *int64
	if err := e.db.Read().QueryRowContext(e.ctx,
		`SELECT assignee_employee_id FROM deadline_item WHERE source = 'claim_response'`).Scan(&assignee); err != nil {
		t.Fatal(err)
	}
	if assignee != nil {
		t.Fatalf("**担当の変更が期限に届いていません**: %v", *assignee)
	}

	// --- 自動で外したものが、また対象になったら戻す ---
	items = e.items("")
	if len(items) != 1 {
		t.Fatalf("期限の件数: %d", len(items))
	}
	// 自動で外した形にする（片付けた人を空のままにする）
	e.exec(`UPDATE deadline_item SET status = 'done', completed_at = ?, completed_by = NULL WHERE id = ?`,
		"2026-09-10T00:00:00Z", items[0].ID)
	e.scan()
	var status string
	if err := e.db.Read().QueryRowContext(e.ctx,
		`SELECT status FROM deadline_item WHERE id = ?`, items[0].ID).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status != "open" {
		t.Fatalf("**自動で外した期限が、対象に戻っても開き直しません**: %s", status)
	}
	var _ = deadline.KindDeadline
}
