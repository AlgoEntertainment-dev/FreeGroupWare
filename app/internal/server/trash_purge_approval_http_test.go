package server_test

// 完全削除に承認を通す（2026-09-24 の持ち主の指示。trash/purgeapproval.go）。
//
// 確かめること
//   - 承認が有効な会社では、**承認が下りるまで消えない**
//   - 差し戻し・却下・取り下げでは**消えない**
//   - 承認が下りたら消える
//   - **毎日の自動の片付けは、承認なしで動く**（人の操作ではないため）
//   - 完全削除の権限が無い人は、申請もできない
//   - 同じものを 2 つの申請に入れられない
//   - 承認が無効な会社は、いままでどおりその場で消える

import (
	"net/http"
	"strconv"
	"testing"
	"time"

	"gyomu/app/internal/approval"
	"gyomu/app/internal/rbac"
	"gyomu/app/internal/testfixture"
	"gyomu/app/internal/trash"
)

// purgeApprovalEnv は、完全削除の承認を有効にしたごみ箱の試験の準備。
type purgeApprovalEnv struct {
	*trashEnv
	approverID int64
	approver   *client
}

func newPurgeApprovalEnv(t *testing.T) *purgeApprovalEnv {
	t.Helper()
	e := newTrashEnv(t)

	// 承認する人（管理者とは別の人。**自分の申請を自分で承認しない**ため）
	emp := testfixture.Employee(t, e.h.db, "E901", "承認", "花子", e.dept)
	approverID := testfixture.User(t, e.h.db, "approver", "承認 花子", emp, "admin")
	e.grant(t, "admin", rbac.PermApprovalApprove, rbac.PermApprovalSubmit, rbac.PermApprovalRead,
		rbac.PermApprovalWithdraw)

	testfixture.EnableApprovalTarget(t, e.h.db, trash.TargetPurge)
	testfixture.Route(t, e.h.db, trash.TargetPurge, "完全削除の承認", 10, "",
		testfixture.RouteStep{StepNo: 1, Name: "上長", ApproverKind: "user", ApproverUserID: approverID})

	return &purgeApprovalEnv{trashEnv: e, approverID: approverID,
		approver: e.h.login("approver", testfixture.TestPassword)}
}

// requestPurge は、完全削除を指示する（承認が有効なら申請になる）。
func (e *purgeApprovalEnv) requestPurge(t *testing.T, ids []int64, reason string) response {
	t.Helper()
	e.reauth(t, e.admin, adminPassword)
	return e.admin.do("POST", "/api/trash/purge", map[string]any{
		"ids": ids, "confirm_text": trashCompany, "job_id": "req-purge-00000001", "reason": reason})
}

// act は、承認する・差し戻す・却下する・取り下げる。
func (e *purgeApprovalEnv) act(t *testing.T, c *client, reqID int64, action string) {
	t.Helper()
	var cur approval.Request
	c.do("GET", "/api/approvals/"+fmtID(reqID), nil).decode(t, &cur)
	res := c.do("POST", "/api/approvals/"+fmtID(reqID)+"/act", map[string]any{
		"action": action, "version": cur.Version, "comment": "試験"})
	if res.status != http.StatusOK {
		t.Fatalf("%s できません: %d %s", action, res.status, res.errorMessage())
	}
	e.h.srv.WaitTrashJobs()
}

// approvalIDFor は、完全削除の申請に付いた承認の番号。
func (e *purgeApprovalEnv) approvalIDFor(t *testing.T, purgeReqID int64) int64 {
	t.Helper()
	return e.one(t, `SELECT id FROM approval_request WHERE target_type = ? AND target_id = ?
	                  ORDER BY id DESC LIMIT 1`, trash.TargetPurge, purgeReqID)
}

// trashOne は、お客様を 1 件作ってごみ箱へ入れ、ごみ箱の番号を返す。
func (e *purgeApprovalEnv) trashOne(t *testing.T, name string) (customerID, trashID int64) {
	t.Helper()
	n := e.next()
	customerID = e.insert(t, `INSERT INTO customer (code, name, created_at, updated_at)
	                          VALUES (?, ?, ?, ?)`,
		"TP"+fmtID(int64(n)), name, trashNow(), trashNow())
	trashID = e.deleteOK(t, e.admin, "/api/customers/"+fmtID(customerID), nil)
	return customerID, trashID
}

// --- 試験 -------------------------------------------------------------------

// **承認が下りるまで消えない。**下りたら消える。
func TestPurgeWaitsForApproval(t *testing.T) {
	e := newPurgeApprovalEnv(t)
	cust, item := e.trashOne(t, "承認まち商事")

	res := e.requestPurge(t, []int64{item}, "もう使わないため")
	if res.status != http.StatusAccepted {
		t.Fatalf("申請できません: %d %s", res.status, res.errorMessage())
	}
	var out struct {
		PurgeRequest trash.PurgeRequest `json:"purge_request"`
		Message      string             `json:"message"`
	}
	res.decode(t, &out)
	if out.PurgeRequest.Status != trash.PurgeReqPending {
		t.Fatalf("申請の状態 = %s（承認待ちのはず）", out.PurgeRequest.Status)
	}
	if out.PurgeRequest.StatusLabel != "承認待ち" {
		t.Fatalf("画面に出る言葉 = %q", out.PurgeRequest.StatusLabel)
	}

	// **まだ消えていない**
	e.h.srv.WaitTrashJobs()
	if e.one(t, `SELECT COUNT(*) FROM customer WHERE id = ?`, cust) != 1 {
		t.Fatal("**承認が下りる前に消えました**")
	}
	if got := e.text(t, `SELECT state FROM trash_item WHERE id = ?`, item); got != trash.StateTrashed {
		t.Fatalf("ごみ箱の状態 = %s（trashed のはず）", got)
	}

	// 一覧に「承認待ち」が出る
	var list struct {
		Items []struct {
			ID           int64               `json:"id"`
			PurgeRequest *trash.PurgeRequest `json:"purge_request"`
		} `json:"items"`
		RequiresApproval bool `json:"purge_requires_approval"`
	}
	e.admin.do("GET", "/api/trash?state=trashed", nil).decode(t, &list)
	if !list.RequiresApproval {
		t.Fatal("一覧が「承認が要る」を返していません")
	}
	found := false
	for _, it := range list.Items {
		if it.ID == item {
			found = true
			if it.PurgeRequest == nil || it.PurgeRequest.StatusLabel != "承認待ち" {
				t.Fatalf("一覧に承認待ちが出ていません: %+v", it.PurgeRequest)
			}
		}
	}
	if !found {
		t.Fatal("ごみ箱の一覧に、申請したものがありません")
	}

	// 承認すると消える
	e.act(t, e.approver, e.approvalIDFor(t, out.PurgeRequest.ID), approval.ActionApprove)
	waitPurged(t, e.trashEnv, cust)
	if got := e.text(t, `SELECT status FROM trash_purge_request WHERE id = ?`, out.PurgeRequest.ID); got != trash.PurgeReqPurged {
		t.Fatalf("申請の状態 = %s（purged のはず）", got)
	}
}

// **差し戻しでは消えない。**そのあと取り下げても消えない。
func TestPurgeReturnedDoesNotDelete(t *testing.T) {
	e := newPurgeApprovalEnv(t)
	cust, item := e.trashOne(t, "差し戻し商会")

	res := e.requestPurge(t, []int64{item}, "整理のため")
	var out struct {
		PurgeRequest trash.PurgeRequest `json:"purge_request"`
	}
	res.decode(t, &out)
	apID := e.approvalIDFor(t, out.PurgeRequest.ID)

	e.act(t, e.approver, apID, approval.ActionReturn)
	if e.one(t, `SELECT COUNT(*) FROM customer WHERE id = ?`, cust) != 1 {
		t.Fatal("**差し戻したのに消えました**")
	}
	if got := e.text(t, `SELECT status FROM trash_purge_request WHERE id = ?`, out.PurgeRequest.ID); got != trash.PurgeReqReturned {
		t.Fatalf("申請の状態 = %s（returned のはず）", got)
	}

	// 取り下げても消えない
	e.act(t, e.admin, apID, approval.ActionWithdraw)
	e.h.srv.WaitTrashJobs()
	if e.one(t, `SELECT COUNT(*) FROM customer WHERE id = ?`, cust) != 1 {
		t.Fatal("**取り下げたのに消えました**")
	}
	if got := e.text(t, `SELECT status FROM trash_purge_request WHERE id = ?`, out.PurgeRequest.ID); got != trash.PurgeReqWithdrawn {
		t.Fatalf("申請の状態 = %s（withdrawn のはず）", got)
	}
}

// **却下では消えない。**
func TestPurgeRejectedDoesNotDelete(t *testing.T) {
	e := newPurgeApprovalEnv(t)
	cust, item := e.trashOne(t, "却下産業")

	res := e.requestPurge(t, []int64{item}, "整理のため")
	var out struct {
		PurgeRequest trash.PurgeRequest `json:"purge_request"`
	}
	res.decode(t, &out)
	e.act(t, e.approver, e.approvalIDFor(t, out.PurgeRequest.ID), approval.ActionReject)
	if e.one(t, `SELECT COUNT(*) FROM customer WHERE id = ?`, cust) != 1 {
		t.Fatal("**却下したのに消えました**")
	}
	if got := e.text(t, `SELECT status FROM trash_purge_request WHERE id = ?`, out.PurgeRequest.ID); got != trash.PurgeReqRejected {
		t.Fatalf("申請の状態 = %s（rejected のはず）", got)
	}
}

// **毎日の自動の片付けは、承認なしで動く。**
//
// 戻せる期限を過ぎたものを決まりどおり消す処理で、人がその場で決めた操作ではない。
// ここを承認の対象にすると、承認する人がいない夜間に片付けが止まり、溜まり続ける。
func TestAutoPurgeDoesNotNeedApproval(t *testing.T) {
	e := newPurgeApprovalEnv(t)
	cust, item := e.trashOne(t, "期限切れ工業")

	// 戻せる期限を過ぎたことにする
	e.exec(t, `UPDATE trash_item SET restore_until = ? WHERE id = ?`, "2020-01-01T00:00:00Z", item)

	if _, err := e.h.srv.RunTrashAutoPurge(e.ctx); err != nil {
		t.Fatalf("毎日の片付けができません: %v", err)
	}
	e.h.srv.WaitTrashJobs()
	if e.one(t, `SELECT COUNT(*) FROM customer WHERE id = ?`, cust) != 0 {
		t.Fatal("**毎日の片付けが、承認を待って止まりました**")
	}
	// 承認の申請は作られていない
	if n := e.one(t, `SELECT COUNT(*) FROM trash_purge_request`); n != 0 {
		t.Fatalf("毎日の片付けで申請が %d 件できました（0 のはず）", n)
	}
}

// 完全削除の権限が無い人は、**申請もできない**。
func TestPurgeRequestNeedsPurgePermission(t *testing.T) {
	e := newPurgeApprovalEnv(t)
	_, item := e.trashOne(t, "権限なし商店")

	// **完全削除の権限を外す**（見る・戻すは残す）
	e.exec(t, `DELETE FROM role_permission WHERE permission = ?`, rbac.PermTrashPurge)
	weak := e.h.login("admin", adminPassword)
	e.reauth(t, weak, adminPassword)

	res := weak.do("POST", "/api/trash/purge", map[string]any{
		"ids": []int64{item}, "confirm_text": trashCompany, "job_id": "req-purge-00000009",
		"reason": "消したい"})
	if res.status != http.StatusForbidden && res.status != http.StatusUnauthorized {
		t.Fatalf("**権限の無い人が申請できました**: %d %s", res.status, res.body)
	}
	if n := e.one(t, `SELECT COUNT(*) FROM trash_purge_request`); n != 0 {
		t.Fatalf("申請が %d 件できました（0 のはず）", n)
	}
}

// 同じものを、**2 つの申請に入れられない**。
func TestPurgeCannotRequestTwice(t *testing.T) {
	e := newPurgeApprovalEnv(t)
	_, item := e.trashOne(t, "二重申請運輸")

	if res := e.requestPurge(t, []int64{item}, "1 回目"); res.status != http.StatusAccepted {
		t.Fatalf("1 回目が通りません: %d %s", res.status, res.errorMessage())
	}
	res := e.requestPurge(t, []int64{item}, "2 回目")
	if res.status == http.StatusAccepted {
		t.Fatal("**同じものを 2 回申請できました**")
	}
	if n := e.one(t, `SELECT COUNT(*) FROM trash_purge_request`); n != 1 {
		t.Fatalf("申請が %d 件あります（1 件のはず）", n)
	}
}

// 理由は必須（**承認する人が読むため**）。
func TestPurgeRequestNeedsReason(t *testing.T) {
	e := newPurgeApprovalEnv(t)
	_, item := e.trashOne(t, "理由なし興業")
	res := e.requestPurge(t, []int64{item}, "   ")
	if res.status == http.StatusAccepted {
		t.Fatal("**理由なしで申請できました**")
	}
}

// 承認が無効な会社は、いままでどおり**その場で消える**。
func TestPurgeWithoutApprovalStillWorks(t *testing.T) {
	e := newTrashEnv(t) // 承認の対象を有効にしていない
	cust := e.insert(t, `INSERT INTO customer (code, name, created_at, updated_at) VALUES (?,?,?,?)`,
		"TPNOAP", "そのまま商事", trashNow(), trashNow())
	item := e.deleteOK(t, e.admin, "/api/customers/"+fmtID(cust), nil)

	job := e.purge(t, []int64{item}, "plain-purge-0001")
	if job.State != "done" {
		t.Fatalf("完全削除が終わりません: %+v", job)
	}
	if e.one(t, `SELECT COUNT(*) FROM customer WHERE id = ?`, cust) != 0 {
		t.Fatal("承認が無効なのに消えていません")
	}
	if n := e.one(t, `SELECT COUNT(*) FROM trash_purge_request`); n != 0 {
		t.Fatalf("申請が %d 件できました（0 のはず）", n)
	}
}

// fmtID は、番号を URL に入れる文字にする。
func fmtID(v int64) string { return strconv.FormatInt(v, 10) }

// waitPurged は、裏で進む完全削除が終わるのを待つ。
//
// **申請の状態が落ち着くまで待つ。**完全削除は承認の返事を待たせないよう裏で進み
// （handlers_system.go の runApprovedPurges）、記録を消したあとに、別の取引で
// 申請の状態を purging から purged へ移す。記録が消えたことだけを見て次へ進むと、
// まだ purging のままの瞬間を拾ってしまう（2026-09-26 に実際に落ちた）。
func waitPurged(t *testing.T, e *trashEnv, customerID int64) {
	t.Helper()
	for i := 0; i < 250; i++ {
		e.h.srv.WaitTrashJobs()
		gone := e.one(t, `SELECT COUNT(*) FROM customer WHERE id = ?`, customerID) == 0
		// 「消えた」だけでなく、申請の状態が purging を抜けるまで待つ
		settling := e.one(t, `SELECT COUNT(*) FROM trash_purge_request WHERE status = ?`,
			trash.PurgeReqPurging) > 0
		if gone && !settling {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("**承認が下りたのに消えませんでした**")
}
