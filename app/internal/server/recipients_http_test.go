package server_test

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"gyomu/app/internal/testfixture"
	"gyomu/app/internal/timeutil"
)

// お知らせの宛先・代理承認の設定の API で、権限と見てよい範囲がサーバー側で守られることを確かめる。

type recipHarness struct {
	*harness
	admin, kacho, daiko, bucho, stranger, ippan, viewer *client
	kachoID, daikoID, buchoID, ippanID                  int64
}

// 営業部（sales）─ 営業1課（sales1）: 山田（一般社員）・佐藤課長（承認者）
// 営業部: 鈴木部長（承認者）・閲覧（閲覧専用）
// 製造部（factory）: 高橋代理（承認者。ふだんは営業の申請を見られない）・田中工場長（承認者）
func newRecipHarness(t *testing.T) *recipHarness {
	t.Helper()
	h := newHarness(t)
	h.setup()
	sales := testfixture.Department(t, h.db, "SALES", "営業部", 0)
	sales1 := testfixture.Department(t, h.db, "SALES1", "営業1課", sales)
	factory := testfixture.Department(t, h.db, "FAC", "製造部", 0)
	rh := &recipHarness{harness: h}
	rh.ippanID = testfixture.User(t, h.db, "ippan", "山田太郎", testfixture.Employee(t, h.db, "E1", "山田", "太郎", sales1), "employee")
	rh.kachoID = testfixture.User(t, h.db, "kacho", "佐藤課長", testfixture.Employee(t, h.db, "E2", "佐藤", "課長", sales1), "approver")
	rh.buchoID = testfixture.User(t, h.db, "bucho", "鈴木部長", testfixture.Employee(t, h.db, "E3", "鈴木", "部長", sales), "approver")
	rh.daikoID = testfixture.User(t, h.db, "daiko", "高橋代理", testfixture.Employee(t, h.db, "E4", "高橋", "代理", factory), "approver")
	testfixture.User(t, h.db, "stranger", "田中工場長", testfixture.Employee(t, h.db, "E5", "田中", "工場長", factory), "approver")
	testfixture.User(t, h.db, "view", "閲覧 花子", testfixture.Employee(t, h.db, "E6", "閲覧", "花子", sales), "viewer")
	rh.admin = h.login("admin", adminPassword)
	rh.kacho = h.login("kacho", testfixture.TestPassword)
	rh.daiko = h.login("daiko", testfixture.TestPassword)
	rh.bucho = h.login("bucho", testfixture.TestPassword)
	rh.stranger = h.login("stranger", testfixture.TestPassword)
	rh.ippan = h.login("ippan", testfixture.TestPassword)
	rh.viewer = h.login("view", testfixture.TestPassword)
	return rh
}

func (rh *recipHarness) roleID(code string) int64 {
	rh.t.Helper()
	var id int64
	if err := rh.db.Read().QueryRowContext(context.Background(), `SELECT id FROM role WHERE code = ?`, code).Scan(&id); err != nil {
		rh.t.Fatal(err)
	}
	return id
}

func TestNotificationRulesAPIPermissions(t *testing.T) {
	rh := newRecipHarness(t)

	res := rh.admin.do("GET", "/api/notification-rules", nil)
	if res.status != http.StatusOK {
		t.Fatalf("管理者が宛先の設定を見られません: %d %s", res.status, res.errorMessage())
	}
	var body struct {
		Items []struct {
			Code     string `json:"code"`
			Label    string `json:"label"`
			Defaults struct {
				Labels []string `json:"labels"`
			} `json:"defaults"`
			PermissionLabel string `json:"permission_label"`
		} `json:"items"`
	}
	res.decode(t, &body)
	codes := map[string]bool{}
	for _, it := range body.Items {
		codes[it.Code] = true
	}
	// 期限の連携元ごとの種類と、バックアップのお知らせが並ぶ
	for _, want := range []string{"backup_failed", "backup_dir_problem", "backup_succeeded",
		"deadline.vehicle_inspection", "deadline.vehicle_insurance", "deadline.equipment_inspection", "deadline.order_due",
		"deadline.invoice_payment", "deadline.claim_response", "deadline.process_end"} {
		if !codes[want] {
			t.Errorf("種類 %s がありません", want)
		}
	}

	// 管理者（お知らせの宛先を設定する権限）以外は、見る・保存する・確かめるのどれもできない
	empty := map[string]any{"targets": []any{}, "version": 0}
	for name, c := range map[string]*client{"承認者": rh.kacho, "一般社員": rh.ippan, "閲覧専用": rh.viewer} {
		if r := c.do("GET", "/api/notification-rules", nil); r.status != http.StatusForbidden {
			t.Errorf("%sが宛先の設定を見られます: %d", name, r.status)
		}
		if r := c.do("PUT", "/api/notification-rules/backup_failed", empty); r.status != http.StatusForbidden {
			t.Errorf("%sが宛先を保存できます: %d", name, r.status)
		}
		if r := c.do("POST", "/api/notification-rules/backup_failed/preview", map[string]any{"targets": []any{}}); r.status != http.StatusForbidden {
			t.Errorf("%sが宛先を確かめられます: %d", name, r.status)
		}
	}

	// 保存する前の確認: 承認者はバックアップの一覧を見る権限が無いので、「届かない人」に理由つきで出る
	targets := []map[string]any{{"kind": "role", "role_id": rh.roleID("approver")}}
	res = rh.admin.do("POST", "/api/notification-rules/backup_failed/preview", map[string]any{"targets": targets})
	if res.status != http.StatusOK {
		t.Fatalf("確かめられません: %d %s", res.status, res.errorMessage())
	}
	var prev struct {
		Recipients []struct {
			Name string `json:"name"`
		} `json:"recipients"`
		Skipped []struct {
			Name   string `json:"name"`
			Reason string `json:"reason"`
		} `json:"skipped"`
	}
	res.decode(t, &prev)
	if len(prev.Recipients) != 0 || len(prev.Skipped) != 4 || !strings.Contains(prev.Skipped[0].Reason, "バックアップの一覧を見る") {
		t.Fatalf("届く人 %+v / 届かない人 %+v", prev.Recipients, prev.Skipped)
	}

	// 保存（版 0 → 1）。古い版は 409、無い種類は 404、誤った宛先は 422
	if r := rh.admin.do("PUT", "/api/notification-rules/deadline.order_due", map[string]any{"targets": targets, "version": 0}); r.status != http.StatusOK {
		t.Fatalf("保存できません: %d %s", r.status, r.errorMessage())
	}
	if r := rh.admin.do("PUT", "/api/notification-rules/deadline.order_due", map[string]any{"targets": targets, "version": 0}); r.status != http.StatusConflict {
		t.Errorf("古い版で保存できました: %d", r.status)
	}
	if r := rh.admin.do("PUT", "/api/notification-rules/no.such", empty); r.status != http.StatusNotFound {
		t.Errorf("無い種類: %d", r.status)
	}
	bad := map[string]any{"targets": []map[string]any{{"kind": "group"}}, "version": 1}
	if r := rh.admin.do("PUT", "/api/notification-rules/deadline.order_due", bad); r.status != http.StatusUnprocessableEntity {
		t.Errorf("誤った宛先: %d", r.status)
	}
	// 操作履歴に残る
	res = rh.admin.do("GET", "/api/audit-logs?target_type=notification_rule", nil)
	var logs struct {
		Total int `json:"total"`
		Items []struct {
			Summary string `json:"summary"`
		} `json:"items"`
	}
	res.decode(t, &logs)
	if logs.Total != 1 || !strings.Contains(logs.Items[0].Summary, "受注の納期") {
		t.Fatalf("操作履歴: %+v", logs)
	}
}

type delegationItem struct {
	ID            int64  `json:"id"`
	FromUserID    int64  `json:"from_user_id"`
	ToUserID      int64  `json:"to_user_id"`
	Status        string `json:"status"`
	Version       int    `json:"version"`
	CanManage     bool   `json:"can_manage"`
	FromName      string `json:"from_name"`
	ToName        string `json:"to_name"`
	PeriodLabel   string `json:"period_label"`
	UpdatedByName string `json:"updated_by_name"`
}

func delegations(t *testing.T, c *client, query string) (int, []delegationItem) {
	t.Helper()
	res := c.do("GET", "/api/approval-delegations"+query, nil)
	var body struct {
		Items []delegationItem `json:"items"`
	}
	if res.status == http.StatusOK {
		res.decode(t, &body)
	}
	return res.status, body.Items
}

func TestDelegationAPIAndDelegatedInbox(t *testing.T) {
	rh := newRecipHarness(t)
	ctx := context.Background()
	// 業務の画面を持たない申請の種類（汎用の申請 API で申請できる）と、その承認ルート（佐藤課長が承認する）
	now := timeutil.NowString()
	if _, err := rh.db.Write().ExecContext(ctx, `INSERT INTO approval_target_type (code, module_id, name, enabled, sort_order, created_at, updated_at)
        VALUES ('test_request', 'core', 'テストの申請', 1, 999, ?, ?)`, now, now); err != nil {
		t.Fatal(err)
	}
	testfixture.Route(t, rh.db, "test_request", "課長", 100, "",
		testfixture.RouteStep{StepNo: 1, Name: "課長", ApproverKind: "user", ApproverUserID: rh.kachoID})
	today, tomorrow := todayPlus(0), todayPlus(1)

	// 一般社員・閲覧専用は、代理承認の設定を見られない・設定できない
	for name, c := range map[string]*client{"一般社員": rh.ippan, "閲覧専用": rh.viewer} {
		if status, _ := delegations(t, c, ""); status != http.StatusForbidden {
			t.Errorf("%sが代理承認の設定を見られます: %d", name, status)
		}
		if r := c.do("POST", "/api/approval-delegations", map[string]any{"to_user_id": rh.daikoID, "starts_on": today, "ends_on": tomorrow}); r.status != http.StatusForbidden {
			t.Errorf("%sが代理を頼めます: %d", name, r.status)
		}
	}

	// 承認者は、自分の代理を頼める
	res := rh.kacho.do("POST", "/api/approval-delegations", map[string]any{"to_user_id": rh.daikoID, "starts_on": today, "ends_on": tomorrow, "reason": "出張"})
	if res.status != http.StatusCreated {
		t.Fatalf("代理を頼めません: %d %s", res.status, res.errorMessage())
	}
	var created struct {
		Item delegationItem `json:"item"`
	}
	res.decode(t, &created)
	if created.Item.FromUserID != rh.kachoID || created.Item.ToName != "高橋代理" || created.Item.Status != "active" {
		t.Fatalf("頼んだ代理: %+v", created.Item)
	}
	// ほかの人の代理は設定できない。自分を代理にはできない
	if r := rh.kacho.do("POST", "/api/approval-delegations", map[string]any{"from_user_id": rh.buchoID, "to_user_id": rh.daikoID, "starts_on": today, "ends_on": tomorrow}); r.status != http.StatusForbidden {
		t.Errorf("承認者がほかの人の代理を設定できました: %d", r.status)
	}
	if r := rh.bucho.do("POST", "/api/approval-delegations", map[string]any{"to_user_id": rh.buchoID, "starts_on": today, "ends_on": tomorrow}); r.status != http.StatusUnprocessableEntity {
		t.Errorf("自分を代理にできました: %d", r.status)
	}
	// 同じ期間に 2 人目の代理は頼めない（重なりは断る）
	if r := rh.kacho.do("POST", "/api/approval-delegations", map[string]any{"to_user_id": rh.buchoID, "starts_on": tomorrow, "ends_on": tomorrow}); errorCode(t, r) != "delegation_overlap" {
		t.Errorf("重なる代理: %d %s", r.status, errorCode(t, r))
	}

	// 代理の人は、頼まれた代理を見られるが、変更・終了はできない。関わりの無い人には「見つからない」
	_, list := delegations(t, rh.daiko, "")
	if len(list) != 1 || list[0].CanManage {
		t.Fatalf("代理の人から見た代理: %+v", list)
	}
	path := fmt.Sprintf("/api/approval-delegations/%d", created.Item.ID)
	change := map[string]any{"to_user_id": rh.daikoID, "starts_on": today, "ends_on": todayPlus(3), "version": created.Item.Version}
	if r := rh.daiko.do("PUT", path, change); r.status != http.StatusForbidden {
		t.Errorf("代理の人が代理を変えられました: %d", r.status)
	}
	if r := rh.daiko.do("POST", path+"/end", map[string]any{"version": created.Item.Version}); r.status != http.StatusForbidden {
		t.Errorf("代理の人が代理を終了できました: %d", r.status)
	}
	if r := rh.bucho.do("PUT", path, change); r.status != http.StatusNotFound {
		t.Errorf("関わりの無い承認者が代理を変えられます: %d", r.status)
	}
	// 承認者は全員分を見られない。管理者は見られて、だれの代理でも設定できる
	if status, _ := delegations(t, rh.kacho, "?view=all"); status != http.StatusForbidden {
		t.Errorf("承認者が全員分の代理を見られます: %d", status)
	}
	if status, all := delegations(t, rh.admin, "?view=all"); status != http.StatusOK || len(all) != 1 || !all[0].CanManage {
		t.Fatalf("管理者から見た代理: %d %+v", status, all)
	}
	if r := rh.admin.do("POST", "/api/approval-delegations", map[string]any{"from_user_id": rh.buchoID, "to_user_id": rh.daikoID, "starts_on": today, "ends_on": today}); r.status != http.StatusCreated {
		t.Fatalf("管理者がほかの人の代理を設定できません: %d %s", r.status, r.errorMessage())
	}
	// 代理の人に選べるのは、承認の権限がある人だけ
	res = rh.kacho.do("GET", "/api/approval-delegations/candidates", nil)
	if res.status != http.StatusOK || !strings.Contains(string(res.body), "高橋代理") || strings.Contains(string(res.body), "山田太郎") {
		t.Fatalf("代理の人の候補: %d %s", res.status, string(res.body))
	}

	// 申請すると、代理の人の「自分の承認待ち」に「佐藤課長さんの代理」として出る。ほかの部署の申請でも開ける
	res = rh.ippan.do("POST", "/api/approvals", map[string]any{"target_type": "test_request", "target_id": 1, "title": "テストの申請です", "amount": 1000})
	reqID := createdID(t, res, "申請")
	res = rh.daiko.do("GET", "/api/approvals?view=pending", nil)
	var inbox struct {
		Items []struct {
			ID            int64    `json:"id"`
			DelegatedFrom []string `json:"delegated_from"`
		} `json:"items"`
	}
	res.decode(t, &inbox)
	if len(inbox.Items) != 1 || inbox.Items[0].ID != reqID || strings.Join(inbox.Items[0].DelegatedFrom, ",") != "佐藤課長" {
		t.Fatalf("代理の人の承認待ち: %s", string(res.body))
	}
	res = rh.daiko.do("GET", fmt.Sprintf("/api/approvals/%d", reqID), nil)
	var detail struct {
		Viewer struct {
			CanAct     bool     `json:"can_act"`
			OnBehalfOf []string `json:"on_behalf_of"`
		} `json:"viewer"`
	}
	if res.status != http.StatusOK {
		t.Fatalf("代理の人が申請を開けません: %d %s", res.status, res.errorMessage())
	}
	res.decode(t, &detail)
	if !detail.Viewer.CanAct || strings.Join(detail.Viewer.OnBehalfOf, ",") != "佐藤課長" {
		t.Fatalf("代理の人から見た申請: %+v", detail.Viewer)
	}
	// 関わりの無い、ほかの部署の承認者は開けない
	if r := rh.stranger.do("GET", fmt.Sprintf("/api/approvals/%d", reqID), nil); r.status != http.StatusNotFound {
		t.Errorf("関わりの無い人が申請を開けます: %d", r.status)
	}
	// 代理の人が承認すると、履歴に「佐藤課長さんの代理」が残る
	res = rh.daiko.do("POST", fmt.Sprintf("/api/approvals/%d/act", reqID), map[string]any{"action": "approve", "comment": "代理で確認しました",
		"version": approvalVersion(t, rh.db, reqID)})
	if res.status != http.StatusOK {
		t.Fatalf("代理で承認できません: %d %s", res.status, res.errorMessage())
	}
	var acted struct {
		Status  string `json:"status"`
		Actions []struct {
			ActorName    string `json:"actor_name"`
			OnBehalfName string `json:"on_behalf_name"`
		} `json:"actions"`
	}
	res.decode(t, &acted)
	last := acted.Actions[len(acted.Actions)-1]
	if acted.Status != "approved" || last.ActorName != "高橋代理" || last.OnBehalfName != "佐藤課長" {
		t.Fatalf("代理の承認の結果: %+v", acted)
	}
	// 承認した後も、操作した代理の人は申請を開ける
	if r := rh.daiko.do("GET", fmt.Sprintf("/api/approvals/%d", reqID), nil); r.status != http.StatusOK {
		t.Errorf("操作した代理の人が申請を開けません: %d", r.status)
	}

	// 代理の人自身の申請は、代理でも承認できない
	res = rh.daiko.do("POST", "/api/approvals", map[string]any{"target_type": "test_request", "target_id": 2, "title": "高橋代理の申請"})
	own := createdID(t, res, "代理の人の申請")
	if r := rh.daiko.do("POST", fmt.Sprintf("/api/approvals/%d/act", own), map[string]any{"action": "approve",
		"version": approvalVersion(t, rh.db, own)}); r.status != http.StatusForbidden || !strings.Contains(r.errorMessage(), "ご自身の申請") {
		t.Errorf("代理で自分の申請を承認できました: %d %s", r.status, r.errorMessage())
	}

	// 課長が代理を終了すると、代理の人の承認待ちから消える
	if r := rh.kacho.do("POST", path+"/end", map[string]any{"version": created.Item.Version}); r.status != http.StatusOK {
		t.Fatalf("代理を終了できません: %d %s", r.status, r.errorMessage())
	}
	res = rh.ippan.do("POST", "/api/approvals", map[string]any{"target_type": "test_request", "target_id": 3, "title": "終了した後の申請"})
	after := createdID(t, res, "終了した後の申請")
	if r := rh.daiko.do("POST", fmt.Sprintf("/api/approvals/%d/act", after), map[string]any{"action": "approve",
		"version": approvalVersion(t, rh.db, after)}); r.status != http.StatusForbidden {
		t.Errorf("終了した代理で承認できました: %d", r.status)
	}
	res = rh.daiko.do("GET", "/api/approvals?view=pending", nil)
	res.decode(t, &inbox)
	if len(inbox.Items) != 0 {
		t.Fatalf("終了した後も代理の承認待ちに出ます: %s", string(res.body))
	}
	// 操作履歴（設定 2 件・終了 1 件）
	res = rh.admin.do("GET", "/api/audit-logs?target_type=approval_delegation", nil)
	var logs struct {
		Total int `json:"total"`
	}
	res.decode(t, &logs)
	if logs.Total != 3 {
		t.Fatalf("代理承認の操作履歴: %d 件", logs.Total)
	}
}
