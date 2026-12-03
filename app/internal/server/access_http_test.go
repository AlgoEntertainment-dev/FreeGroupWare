package server_test

// 人ごとの使える機能の HTTP の試験。
//   - 個別に設定した人は、選んだ機能だけを使える（画面を隠すだけでなく、API もサーバーで断る）
//   - 作成・変更を選んでも、削除・確定などの強い操作は付かない
//   - 見える範囲は役割のまま（個人の設定で広げない）
//   - 持っていない権限は付けられない。会社で使っていない機能は選べない
//     （自分の分・管理者の役割の人も変えられる。外せない管理は access_self_http_test.go）
//   - ログイン中の人の権限を外すと、次の要求から断り、応答の印（X-Gyomu-Access）が変わる
//   - 変更は操作履歴に残る。いまの利用者は、移行しても権限が変わらない

import (
	"context"
	"fmt"
	"net/http"
	"testing"

	"gyomu/app/internal/modules"
	"gyomu/app/internal/testfixture"
)

type accessEnv struct {
	h       *harness
	admin   *client
	sales   int64
	mfg     int64
	salesID int64
	mfgID   int64
}

func newAccessEnv(t *testing.T) *accessEnv {
	t.Helper()
	h := newHarness(t)
	h.setup()
	ctx := context.Background()
	for _, id := range []string{"employee", "customer", "quote", "order", "delivery", "invoice", "sales",
		"attendance", "leave", "schedule", "project", "process", "cost", "inventory", "expense"} {
		if _, err := modules.Enable(ctx, h.db, id, true, nil); err != nil {
			t.Fatalf("%s を使うようにできません: %v", id, err)
		}
	}
	e := &accessEnv{h: h, admin: h.login("admin", adminPassword)}
	e.sales = testfixture.Department(t, h.db, "EIGYO", "営業部", 0)
	e.mfg = testfixture.Department(t, h.db, "SEIZO", "製造部", 0)
	return e
}

func (e *accessEnv) userID(t *testing.T, login string) int64 {
	t.Helper()
	var id int64
	if err := e.h.db.Read().QueryRowContext(context.Background(),
		`SELECT id FROM app_user WHERE login_id = ?`, login).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

type accessView struct {
	User struct {
		Version int    `json:"version"`
		Mode    string `json:"access_mode"`
	} `json:"user"`
	Mode   string `json:"mode"`
	States []struct {
		Key    string   `json:"key"`
		Level  string   `json:"level"`
		Strong []string `json:"strong"`
		Scope  string   `json:"scope"`
	} `json:"states"`
	Effective map[string]string `json:"effective"`
	EditBlock string            `json:"edit_block"`
}

func getAccess(t *testing.T, c *client, id int64) accessView {
	t.Helper()
	res := c.do("GET", fmt.Sprintf("/api/users/%d/access", id), nil)
	if res.status != http.StatusOK {
		t.Fatalf("使える機能を読めません: %d %s", res.status, res.errorMessage())
	}
	var v accessView
	res.decode(t, &v)
	return v
}

func putAccess(t *testing.T, c *client, id int64, mode string, features map[string]string, strong ...string) response {
	t.Helper()
	v := getAccess(t, c, id)
	if strong == nil {
		strong = []string{}
	}
	body := map[string]any{"mode": mode, "features": features, "strong": strong, "version": v.User.Version}
	// 「ユーザー」の管理を任せるときは、扱ってよい範囲も選ぶ。試験では全社にする
	if features["users"] != "" && features["users"] != "none" {
		body["manage_scope"] = map[string]any{"kind": "all"}
	}
	return c.do("PUT", fmt.Sprintf("/api/users/%d/access", id), body)
}

func mustStatus(t *testing.T, res response, want int, what string) {
	t.Helper()
	if res.status != want {
		t.Errorf("%s: %d のはずが %d でした: %s", what, want, res.status, res.errorMessage())
	}
}

// 営業・製造・経理の人に、それぞれ使える機能を選ぶと、選んだ機能だけを使える（API もサーバーで断る）
func TestIndividualAccessLimitsFeatures(t *testing.T) {
	e := newAccessEnv(t)
	h := e.h
	sales := h.userWithRole("eigyo", "employee", e.sales)
	mfg := h.userWithRole("seizo", "employee", e.mfg)
	acct := h.userWithRole("keiri", "employee", e.sales)
	viewer := h.userWithRole("miru", "employee", e.sales)

	// 役割（一般社員）のままなら、製造の人も見積を見られる
	mustStatus(t, mfg.do("GET", "/api/quotes", nil), http.StatusOK, "役割のままの製造の人の見積")

	mustStatus(t, putAccess(t, e.admin, e.userID(t, "seizo"), "individual", map[string]string{
		"project": "write", "process": "write", "inventory": "write", "worklog": "write",
		"schedule": "write", "attendance": "write", "leave": "write",
	}), http.StatusOK, "製造の人の設定")
	mustStatus(t, putAccess(t, e.admin, e.userID(t, "eigyo"), "individual", map[string]string{
		"customer": "write", "quote": "write", "order": "write", "schedule": "write", "attendance": "write", "leave": "write",
	}), http.StatusOK, "営業の人の設定")
	mustStatus(t, putAccess(t, e.admin, e.userID(t, "keiri"), "individual", map[string]string{
		"invoice": "write", "payment": "write", "report": "read", "expense": "write",
	}), http.StatusOK, "経理の人の設定")
	mustStatus(t, putAccess(t, e.admin, e.userID(t, "miru"), "individual", map[string]string{"quote": "read"}),
		http.StatusOK, "閲覧のみの人の設定")

	// ログインし直さなくても、次の要求から新しい権限で判定する
	mustStatus(t, mfg.do("GET", "/api/quotes", nil), http.StatusForbidden, "製造の人が見積の API を直接呼ぶ")
	mustStatus(t, mfg.do("GET", "/api/customers", nil), http.StatusForbidden, "製造の人がお客様の API を直接呼ぶ")
	mustStatus(t, mfg.do("POST", "/api/quotes", map[string]any{}), http.StatusForbidden, "製造の人が見積を作る")
	mustStatus(t, mfg.do("GET", "/api/projects", nil), http.StatusOK, "製造の人の案件")
	mustStatus(t, mfg.do("GET", "/api/items", nil), http.StatusOK, "製造の人の在庫")

	mustStatus(t, sales.do("GET", "/api/quotes", nil), http.StatusOK, "営業の人の見積")
	mustStatus(t, sales.do("GET", "/api/projects", nil), http.StatusForbidden, "営業の人の案件（役割にはあるが個別の設定で外した）")
	mustStatus(t, sales.do("GET", "/api/invoices", nil), http.StatusForbidden, "営業の人の請求書")
	// 作成・変更を選んでも、削除（強い操作）は付かない
	mustStatus(t, sales.do("DELETE", "/api/customers/1", nil), http.StatusForbidden, "営業の人がお客様を削除する")

	mustStatus(t, acct.do("GET", "/api/sales/report", nil), http.StatusOK, "経理の人の売上集計")
	mustStatus(t, acct.do("GET", "/api/invoices", nil), http.StatusOK, "経理の人の請求書")
	mustStatus(t, acct.do("GET", "/api/quotes", nil), http.StatusForbidden, "経理の人の見積")
	// 請求書の作成を選んでも、発行（確定）は付かない
	mustStatus(t, acct.do("POST", "/api/invoices/1/issue", map[string]any{}), http.StatusForbidden, "経理の人が請求書を発行する")

	// 閲覧のみの人は、見られるが、作成・変更はできない
	mustStatus(t, viewer.do("GET", "/api/quotes", nil), http.StatusOK, "閲覧のみの人の見積の一覧")
	mustStatus(t, viewer.do("POST", "/api/quotes", map[string]any{}), http.StatusForbidden, "閲覧のみの人が見積を作る")
	mustStatus(t, viewer.do("PUT", "/api/quotes/1", map[string]any{}), http.StatusForbidden, "閲覧のみの人が見積を変える")

	// 見積の作成・変更には、お客様の閲覧だけが足される（お客様の変更は付かない）
	v := getAccess(t, e.admin, e.userID(t, "eigyo"))
	if _, ok := v.Effective["sales.customer:read"]; !ok {
		t.Error("見積の作成に要るお客様の閲覧がありません")
	}
	w := getAccess(t, e.admin, e.userID(t, "miru"))
	for _, p := range []string{"sales.customer:read", "sales.customer:update", "sales.quote:create"} {
		if _, ok := w.Effective[p]; ok {
			t.Errorf("閲覧のみの人に %s が付きました", p)
		}
	}
}

// 管理者がログイン中の人の権限を外すと、同じセッションの次の要求から断り、応答の印が変わる
func TestAccessChangeReachesLoggedInSession(t *testing.T) {
	e := newAccessEnv(t)
	sales := e.h.userWithRole("eigyo", "employee", e.sales)
	id := e.userID(t, "eigyo")

	stamp := func() string {
		t.Helper()
		resp, err := sales.http.Get(sales.ts.URL + "/api/dashboard")
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("ホームを開けません: %d", resp.StatusCode)
		}
		return resp.Header.Get("X-Gyomu-Access")
	}
	before := stamp()
	if before == "" {
		t.Fatal("応答に権限の印がありません")
	}
	var boot struct {
		AccessStamp string `json:"access_stamp"`
	}
	sales.do("GET", "/api/bootstrap", nil).decode(t, &boot)
	if boot.AccessStamp != before {
		t.Errorf("画面の状態の印（%s）と応答の印（%s）が違います", boot.AccessStamp, before)
	}
	mustStatus(t, sales.do("GET", "/api/quotes", nil), http.StatusOK, "外す前の見積")

	mustStatus(t, putAccess(t, e.admin, id, "individual", map[string]string{"schedule": "read"}), http.StatusOK, "権限を外す")

	after := stamp()
	if after == before {
		t.Error("権限を外しても、応答の印が変わりません")
	}
	mustStatus(t, sales.do("GET", "/api/quotes", nil), http.StatusForbidden, "外したあとの見積（同じセッション）")

	// 役割の設定を引き継ぐに戻すと、もとの権限に戻る
	mustStatus(t, putAccess(t, e.admin, id, "role", nil), http.StatusOK, "役割の設定に戻す")
	mustStatus(t, sales.do("GET", "/api/quotes", nil), http.StatusOK, "戻したあとの見積")
	if stamp() != before {
		t.Error("役割の設定に戻しても、印がもとに戻りません")
	}
}

// 自分の分・管理者の役割の人から、ユーザーと役割の管理は外せない。権限の無い人は変えられない。会社で使っていない機能は選べない。
// 持っていない権限はほかの人にも自分にも付けられない
func TestAccessSettingGuards(t *testing.T) {
	e := newAccessEnv(t)
	h := e.h
	staff := h.userWithRole("staff", "employee", e.sales)
	staffID := e.userID(t, "staff")
	adminID := e.userID(t, "admin")

	mustStatus(t, putAccess(t, e.admin, adminID, "individual", map[string]string{"quote": "read"}),
		http.StatusUnprocessableEntity, "自分からユーザーと役割の管理を外す")
	testfixture.User(t, h.db, "admin2", "もう一人の管理者", 0, "admin")
	mustStatus(t, putAccess(t, e.admin, e.userID(t, "admin2"), "individual", map[string]string{"quote": "read"}),
		http.StatusUnprocessableEntity, "管理者の役割の人からユーザーと役割の管理を外す")

	mustStatus(t, staff.do("GET", fmt.Sprintf("/api/users/%d/access", staffID), nil), http.StatusForbidden, "一般社員が使える機能を見る")
	mustStatus(t, staff.do("PUT", fmt.Sprintf("/api/users/%d/access", staffID), map[string]any{
		"mode": "individual", "features": map[string]string{"quote": "write"}, "strong": []string{}, "version": 1,
	}), http.StatusForbidden, "一般社員が自分の権限を増やす")

	// クレームは会社で使っていない（有効にしていない）
	mustStatus(t, putAccess(t, e.admin, staffID, "individual", map[string]string{"claim": "read"}),
		http.StatusUnprocessableEntity, "会社で使っていない機能を選ぶ")
	// 閲覧の無い機能の削除（強い操作）は選べない
	mustStatus(t, putAccess(t, e.admin, staffID, "individual", map[string]string{}, "sales.customer:delete"),
		http.StatusUnprocessableEntity, "閲覧の無い機能の削除を選ぶ")

	// ユーザーと役割の変更だけを任された人（管理者ではない）は、自分が持っていない権限を付けられない
	h.userWithRole("manager", "employee", e.sales)
	managerID := e.userID(t, "manager")
	mustStatus(t, putAccess(t, e.admin, managerID, "individual", map[string]string{
		"users": "read", "roles": "read", "customer": "read",
	}, "core.user:update", "core.role:update"), http.StatusOK, "ユーザーと役割の変更を任せる")
	manager := h.login("manager", testfixture.TestPassword)
	mustStatus(t, putAccess(t, manager, staffID, "individual", map[string]string{"quote": "write"}),
		http.StatusUnprocessableEntity, "持っていない見積の作成を付ける")
	mustStatus(t, putAccess(t, manager, staffID, "individual", map[string]string{"customer": "read"}),
		http.StatusOK, "持っているお客様の閲覧を付ける")
	// 自分の分も変えられるが、持っていない権限は自分にも付けられない
	mustStatus(t, putAccess(t, manager, managerID, "individual", map[string]string{
		"users": "read", "roles": "read", "customer": "read", "quote": "write",
	}, "core.user:update", "core.role:update"), http.StatusUnprocessableEntity, "任された人が自分に持っていない見積の作成を付ける")
}

// 個別の設定の範囲は役割のまま（広げない）。役割の権限が変わると、個別に設定した人の範囲も作り直す
func TestIndividualScopeFollowsRole(t *testing.T) {
	e := newAccessEnv(t)
	e.h.userWithRole("keiri", "employee", e.sales)
	id := e.userID(t, "keiri")
	mustStatus(t, putAccess(t, e.admin, id, "individual", map[string]string{"expense": "write", "quote": "read"}, "expense.claim:settle"),
		http.StatusOK, "経費の精算を任せる")
	v := getAccess(t, e.admin, id)
	// 一般社員の役割の経費は「自分のみ」。精算を選んでも全社にはならない
	if v.Effective["expense.claim:settle"] != "self" || v.Effective["expense.claim:read"] != "self" {
		t.Errorf("経費の範囲が役割より広くなりました: %v", v.Effective)
	}
	if v.Effective["sales.quote:read"] != "all" {
		t.Errorf("見積の範囲が役割（全社）と違います: %v", v.Effective["sales.quote:read"])
	}

	// 一般社員の役割の見積の閲覧を「自部署」に狭めると、個別に設定した人も自部署になる
	var roles struct {
		Items []struct {
			ID          int64             `json:"id"`
			Code        string            `json:"code"`
			Permissions map[string]string `json:"permissions"`
		} `json:"items"`
	}
	e.admin.do("GET", "/api/roles", nil).decode(t, &roles)
	for _, r := range roles.Items {
		if r.Code != "employee" {
			continue
		}
		r.Permissions["sales.quote:read"] = "department"
		mustStatus(t, e.admin.do("PUT", fmt.Sprintf("/api/roles/%d/permissions", r.ID), map[string]any{"permissions": r.Permissions}),
			http.StatusOK, "役割の範囲を狭める")
	}
	if got := getAccess(t, e.admin, id).Effective["sales.quote:read"]; got != "department" {
		t.Errorf("役割を狭めても、個別に設定した人の範囲が %q のままです", got)
	}
}

// いまの利用者は、移行しても権限が変わらない（役割の設定を引き継ぐ）。変更は操作履歴に残る
func TestExistingUsersKeepRoleAndChangesAreAudited(t *testing.T) {
	e := newAccessEnv(t)
	staff := e.h.userWithRole("staff", "employee", e.sales)
	id := e.userID(t, "staff")

	var boot struct {
		Permissions map[string]string `json:"permissions"`
	}
	staff.do("GET", "/api/bootstrap", nil).decode(t, &boot)
	rows, err := e.h.db.Read().QueryContext(context.Background(), `
        SELECT rp.permission FROM role_permission rp JOIN role r ON r.id = rp.role_id WHERE r.code = 'employee'`)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{}
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			t.Fatal(err)
		}
		want[p] = true
	}
	_ = rows.Close()
	if len(boot.Permissions) != len(want) {
		t.Errorf("役割の設定を引き継ぐ人の権限の数（%d）が、役割の権限の数（%d）と違います", len(boot.Permissions), len(want))
	}
	for p := range want {
		if _, ok := boot.Permissions[p]; !ok {
			t.Errorf("役割の権限 %s がありません", p)
		}
	}
	// クレームの変更ができる役割には、これまでどおり削除も付いている（削除を別の権限に分けても、いまの人は変わらない）
	if _, ok := boot.Permissions["claim.claim:delete"]; !ok {
		t.Error("一般社員の役割から、クレームの削除が消えました")
	}
	if getAccess(t, e.admin, id).Mode != "role" {
		t.Error("いまの利用者が「役割の設定を引き継ぐ」になっていません")
	}

	mustStatus(t, putAccess(t, e.admin, id, "individual", map[string]string{"schedule": "read"}), http.StatusOK, "個別に設定する")
	var n int
	if err := e.h.db.Read().QueryRowContext(context.Background(),
		`SELECT COUNT(*) FROM audit_log WHERE action = 'access_update' AND target_type = 'app_user' AND target_id = ?`, id).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Errorf("使える機能の変更が操作履歴に %d 件（1 件のはず）", n)
	}
}

// ユーザーの一覧は「ユーザーを見る」の範囲の人だけを返す（範囲の外の人を送らない）
func TestUserListFollowsScope(t *testing.T) {
	e := newAccessEnv(t)
	approver := e.h.userWithRole("bucho", "approver", e.sales) // 承認者の役割のユーザーの閲覧は「自部署と配下」
	e.h.userWithRole("eigyo", "employee", e.sales)
	e.h.userWithRole("seizo", "employee", e.mfg)

	var list struct {
		Items []struct {
			LoginID string `json:"login_id"`
		} `json:"items"`
	}
	approver.do("GET", "/api/users", nil).decode(t, &list)
	got := map[string]bool{}
	for _, u := range list.Items {
		got[u.LoginID] = true
	}
	if !got["bucho"] || !got["eigyo"] {
		t.Errorf("自部署の人が一覧にいません: %v", got)
	}
	if got["seizo"] || got["admin"] {
		t.Errorf("範囲の外の人が一覧に入っています: %v", got)
	}
}

// クレームの削除は、対応の記録（変更）とは別の強い操作
func TestClaimDeleteIsSeparateStrongOperation(t *testing.T) {
	e := newAccessEnv(t)
	if _, err := modules.Enable(context.Background(), e.h.db, "claim", true, nil); err != nil {
		t.Fatal(err)
	}
	staff := e.h.userWithRole("staff", "employee", e.sales)
	id := e.userID(t, "staff")
	mustStatus(t, putAccess(t, e.admin, id, "individual", map[string]string{"claim": "write"}), http.StatusOK, "クレームの対応を任せる")
	mustStatus(t, staff.do("DELETE", "/api/claims/999999", nil), http.StatusForbidden, "削除を選んでいない人がクレームを削除する")
	mustStatus(t, putAccess(t, e.admin, id, "individual", map[string]string{"claim": "write"}, "claim.claim:delete"), http.StatusOK, "削除も任せる")
	if res := staff.do("DELETE", "/api/claims/999999", nil); res.status == http.StatusForbidden {
		t.Errorf("削除を選んだ人が断られました: %s", res.errorMessage())
	}
}
