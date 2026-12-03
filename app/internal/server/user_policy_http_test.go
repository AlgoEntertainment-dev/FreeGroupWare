package server_test

// ユーザー（app_user）の管理の決まり（2026-09-19 の持ち主の判断）。
//
// 持ち主が必須にしたこと
//   - 他会社の app_user は閲覧・変更・削除・再設定できない（会社ごとに別の DB・別のプロセス。
//     app/cmd/trial-edge/crosscompany_app_test.go で確かめる）
//   - 一般利用者は、自分自身の通常項目と自分のパスワードだけ変更できる
//   - 権限付与・剥奪、利用停止、他人のパスワードの再設定は、その権限を持つ人だけ
//   - 自分自身への権限昇格は禁止（privilege_http_test.go で確かめる）
//   - 最後の管理者を削除・無効化・降格できない
//   - ユーザーの削除は、原則として物理削除ではなく無効化
//   - パスワードの再設定のときは、既存のセッションと再設定トークンを失効させる
//   - 実行者・対象者・操作種別・時刻・成否を監査記録へ残す
//   - パスワード・再設定トークン・秘密値は記録しない

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"gyomu/app/internal/rbac"
	"gyomu/app/internal/testfixture"
)

// 一般利用者（ユーザーの管理を任されていない人）は、他人を一切さわれない。
// 自分のパスワードだけは、自分で変えられる。
func TestPlainUserCanOnlyChangeOwnPassword(t *testing.T) {
	h := newHarness(t)
	h.setup()
	admin := h.login("admin", adminPassword)
	otherID := testfixture.User(t, h.db, "other", "ほか 花子", 0, "employee")
	testfixture.User(t, h.db, "plain", "一般 太郎", 0, "employee")
	plain := h.login("plain", testfixture.TestPassword)

	// 他人には、どの口も通らない
	for _, c := range []struct {
		what   string
		method string
		path   string
		body   map[string]any
	}{
		{"他人のパスワードを再設定する", "POST", fmt.Sprintf("/api/users/%d/password", otherID),
			map[string]any{"new_password": "Nottori-Pass-2026!x"}},
		{"他人の役割を変える", "PATCH", fmt.Sprintf("/api/users/%d", otherID),
			map[string]any{"display_name": "ほか 花子", "roles": []string{"admin"}, "is_active": true, "version": 1}},
		{"他人を利用停止にする", "PATCH", fmt.Sprintf("/api/users/%d", otherID),
			map[string]any{"display_name": "ほか 花子", "roles": []string{"employee"}, "is_active": false, "version": 1}},
		{"他人を削除する", "DELETE", fmt.Sprintf("/api/users/%d", otherID), nil},
		{"他人のロックを解く", "POST", fmt.Sprintf("/api/users/%d/unlock", otherID), nil},
		{"他人の使える機能を変える", "PUT", fmt.Sprintf("/api/users/%d/access", otherID),
			map[string]any{"access_mode": "role"}},
		{"利用者を作る", "POST", "/api/users",
			map[string]any{"login_id": "newone", "display_name": "新しい人", "password": "Atarashii-Pass-2026!x", "roles": []string{"employee"}}},
	} {
		res := plain.do(c.method, c.path, c.body)
		if res.status != http.StatusForbidden && res.status != http.StatusNotFound {
			t.Errorf("%s: %d が返りました（403 か 404 のはず）", c.what, res.status)
		}
	}

	// 自分自身に対しても、役割は変えられない（権限が無いので、そもそも口に届かない）
	var me struct {
		ID int64 `json:"id"`
	}
	plain.do("GET", "/api/me", nil).decode(t, &me)
	res := plain.do("PATCH", fmt.Sprintf("/api/users/%d", me.ID), map[string]any{
		"display_name": "一般 太郎", "roles": []string{"admin"}, "is_active": true, "version": 1})
	if res.status != http.StatusForbidden && res.status != http.StatusNotFound {
		t.Errorf("自分に管理者の役割を付ける: %d が返りました（403 か 404 のはず）", res.status)
	}
	// 管理者から見て、役割が変わっていないこと
	if roles := rolesOf(t, admin, "plain"); containsStr(roles, "admin") {
		t.Errorf("一般利用者が自分を管理者にできました: %v", roles)
	}

	// 自分のパスワードは、自分で変えられる。
	// **いちばん最後に行う**。パスワードを変えると、いまのセッションも失効するため
	mustStatus(t, plain.do("POST", "/api/me/password", map[string]any{
		"current_password": testfixture.TestPassword, "new_password": "Jibun-No-Pass-2026!x",
	}), http.StatusOK, "自分のパスワードを変える")
	// 変えたあとは、前のセッションでは使えない
	if res := plain.do("GET", "/api/me", nil); res.status != http.StatusUnauthorized {
		t.Errorf("自分でパスワードを変えたのに、前のセッションが使えます: %d", res.status)
	}
	// 新しいパスワードでは入れる
	h.login("plain", "Jibun-No-Pass-2026!x")
}

// 最後の管理者は、削除も・無効化も・降格もできない。
func TestLastAdminCannotBeRemovedDeactivatedOrDemoted(t *testing.T) {
	h := newHarness(t)
	h.setup()
	admin := h.login("admin", adminPassword)
	// もう 1 人の管理者を作って、最後の 1 人ではない状態にしてから確かめる
	secondID := testfixture.User(t, h.db, "admin2", "管理 二郎", 0, "admin")
	admin2 := h.login("admin2", testfixture.TestPassword)

	first := userRow(t, admin, "admin")
	firstID := int64(first["id"].(float64))

	// 2 人いるあいだは、1 人目を降格できる
	mustStatus(t, admin2.do("PATCH", fmt.Sprintf("/api/users/%d", firstID), map[string]any{
		"display_name": first["display_name"], "employee_id": first["employee_id"],
		"roles": []string{"employee"}, "is_active": true, "version": first["version"],
	}), http.StatusOK, "2 人いるときの降格")

	// これで管理者は admin2 だけ。自分自身・ほかの人、どちらの道からも外せない
	second := userRow(t, admin2, "admin2")
	body := func(roles []string, active bool) map[string]any {
		return map[string]any{"display_name": second["display_name"], "employee_id": second["employee_id"],
			"roles": roles, "is_active": active, "version": second["version"]}
	}
	for _, c := range []struct {
		what string
		res  response
	}{
		{"最後の管理者から役割を外す", admin2.do("PATCH", fmt.Sprintf("/api/users/%d", secondID), body([]string{"employee"}, true))},
		{"最後の管理者を無効にする", admin2.do("PATCH", fmt.Sprintf("/api/users/%d", secondID), body([]string{"admin"}, false))},
		{"最後の管理者を削除する", admin2.do("DELETE", fmt.Sprintf("/api/users/%d", secondID), nil)},
	} {
		if c.res.status != http.StatusUnprocessableEntity {
			t.Errorf("%s: %d が返りました（422 のはず）", c.what, c.res.status)
		}
	}
	// 実際に管理者のままであること
	if roles := rolesOf(t, admin2, "admin2"); !containsStr(roles, "admin") {
		t.Errorf("最後の管理者の役割が外れました: %v", roles)
	}
}

// ユーザーの削除は、行を消すのではなく無効にして、ごみ箱へ入れる。
func TestUserDeleteIsDeactivationNotPhysicalDelete(t *testing.T) {
	h := newHarness(t)
	h.setup()
	admin := h.login("admin", adminPassword)
	id := testfixture.User(t, h.db, "leaving", "退職 太郎", 0, "employee")

	mustStatus(t, admin.do("DELETE", fmt.Sprintf("/api/users/%d", id), nil), http.StatusOK, "利用者を削除する")

	var (
		rows      int
		deletedAt string
		active    int
	)
	if err := h.db.Read().QueryRow(
		`SELECT COUNT(*) FROM app_user WHERE id = ?`, id).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 1 {
		t.Fatalf("行が消えています（物理削除になっています）: %d 行", rows)
	}
	if err := h.db.Read().QueryRow(
		`SELECT COALESCE(deleted_at, ''), is_active FROM app_user WHERE id = ?`, id).Scan(&deletedAt, &active); err != nil {
		t.Fatal(err)
	}
	if deletedAt == "" {
		t.Error("deleted_at が入っていません")
	}
	if active != 0 {
		t.Error("is_active が 0 になっていません")
	}
	// ログイン中の端末も失効している
	var sessions int
	if err := h.db.Read().QueryRow(
		`SELECT COUNT(*) FROM user_session WHERE user_id = ? AND revoked_at IS NULL`, id).Scan(&sessions); err != nil {
		t.Fatal(err)
	}
	if sessions != 0 {
		t.Errorf("ログイン中の端末が %d 件残っています", sessions)
	}
}

// パスワードを再設定すると、その人の既存のセッションは失効する。
//
// 再設定トークン（メールの link などで渡す一時の合言葉）の仕組みは、この製品には**無い**。
// 管理者が新しいパスワードを決めて本人へ渡す道だけ。だから失効させるトークンも無い。
// あとで再設定トークンを作るときは、ここで一緒に失効させること。
func TestPasswordResetRevokesExistingSessions(t *testing.T) {
	h := newHarness(t)
	h.setup()
	admin := h.login("admin", adminPassword)
	id := testfixture.User(t, h.db, "target", "対象 花子", 0, "employee")
	target := h.login("target", testfixture.TestPassword)

	mustStatus(t, target.do("GET", "/api/me", nil), http.StatusOK, "再設定の前は使える")

	mustStatus(t, admin.do("POST", fmt.Sprintf("/api/users/%d/password", id),
		map[string]any{"new_password": "Saisettei-Pass-2026!x"}), http.StatusOK, "パスワードを再設定する")

	if res := target.do("GET", "/api/me", nil); res.status != http.StatusUnauthorized {
		t.Errorf("再設定のあとも前のセッションが使えます: %d（401 のはず）", res.status)
	}
	// 再設定トークンの表が無いこと（あるなら、ここで失効させる決まりを足す）
	var tables int
	if err := h.db.Read().QueryRow(`
        SELECT COUNT(*) FROM sqlite_master
        WHERE type = 'table' AND (name LIKE '%reset_token%' OR name LIKE '%password_token%')`).Scan(&tables); err != nil {
		t.Fatal(err)
	}
	if tables != 0 {
		t.Errorf("再設定トークンの表が %d 件あります。失効させる決まりを足してください", tables)
	}
}

// 断られたユーザーの管理の操作も、だれが・だれに・何を・いつ・成否として残る。
// 残すのは答えの種類と番号だけで、入力された値（パスワードなど）は残さない。
func TestRefusedUserManagementIsAudited(t *testing.T) {
	h := newHarness(t)
	h.setup()
	admin := h.login("admin", adminPassword)
	adminRow := userRow(t, admin, "admin")
	adminID := int64(adminRow["id"].(float64))
	delegateID := testfixture.User(t, h.db, "delegate", "総務 任され", 0, "employee")
	mustStatus(t, putAccess(t, admin, delegateID, "individual", map[string]string{"users": "read"},
		rbac.PermUserUpdate, rbac.PermUserResetPassword), http.StatusOK, "ユーザーの管理を任せる")
	delegate := h.login("delegate", testfixture.TestPassword)

	const secret = "Himitsu-No-Pass-2026!x"
	res := delegate.do("POST", fmt.Sprintf("/api/users/%d/password", adminID),
		map[string]any{"new_password": secret})
	if res.status == http.StatusOK {
		t.Fatal("管理者のパスワードを再設定できてしまいました")
	}

	var (
		action, targetType, outcome, detail, actorLogin string
		targetID                                        int64
		occurredAt                                      string
	)
	err := h.db.Read().QueryRow(`
        SELECT action, target_type, COALESCE(target_id, 0), outcome, detail_json, actor_login_id, occurred_at
        FROM audit_log WHERE outcome = 'failure' ORDER BY id DESC LIMIT 1`).
		Scan(&action, &targetType, &targetID, &outcome, &detail, &actorLogin, &occurredAt)
	if err != nil {
		t.Fatalf("断られた記録がありません: %v", err)
	}
	if action != "password_reset" {
		t.Errorf("操作種別が %q です（password_reset のはず）", action)
	}
	if targetType != "app_user" || targetID != adminID {
		t.Errorf("対象者が %s/%d です（app_user/%d のはず）", targetType, targetID, adminID)
	}
	if actorLogin != "delegate" {
		t.Errorf("実行者が %q です（delegate のはず）", actorLogin)
	}
	if occurredAt == "" {
		t.Error("時刻が空です")
	}
	if strings.Contains(detail, secret) {
		t.Error("**断られた記録に、入力されたパスワードが残っています**")
	}
	// うまくいった操作は success のまま
	var okRows int
	if err := h.db.Read().QueryRow(
		`SELECT COUNT(*) FROM audit_log WHERE outcome = 'success'`).Scan(&okRows); err != nil {
		t.Fatal(err)
	}
	if okRows == 0 {
		t.Error("うまくいった操作が success になっていません")
	}
}

// 管理者によるロックの解除は、操作履歴と認証の記録の両方に残る。
func TestAdminUnlockIsAudited(t *testing.T) {
	h := newHarness(t)
	h.setup()
	admin := h.login("admin", adminPassword)
	id := testfixture.User(t, h.db, "locked", "困り 太郎", 0, "employee")

	c := h.newClient()
	for i := 0; i < 5; i++ {
		if r := c.do("POST", "/api/auth/login", map[string]any{"login_id": "locked", "password": "chigau-password-1"}); r.status != http.StatusUnauthorized {
			t.Fatalf("%d 回目: %d", i+1, r.status)
		}
	}
	// 6 回目は、正しいパスワードでもロック（正誤を外へ示さない）
	if r := c.do("POST", "/api/auth/login", map[string]any{"login_id": "locked", "password": testfixture.TestPassword}); r.status != http.StatusTooManyRequests {
		t.Fatalf("ロックされていません: %d", r.status)
	}
	mustStatus(t, admin.do("POST", fmt.Sprintf("/api/users/%d/unlock", id), nil), http.StatusOK, "ロックを解く")

	var audits int
	if err := h.db.Read().QueryRow(`
        SELECT COUNT(*) FROM audit_log
        WHERE target_type = 'app_user' AND target_id = ? AND summary LIKE '%ロック%'`, id).Scan(&audits); err != nil {
		t.Fatal(err)
	}
	if audits == 0 {
		t.Error("操作履歴にロックの解除が残っていません")
	}
	var unlocks int
	var actor string
	if err := h.db.Read().QueryRow(`
        SELECT COUNT(*), COALESCE(MAX(actor_login_id), '') FROM auth_unlock WHERE login_id = ?`, "locked").
		Scan(&unlocks, &actor); err != nil {
		t.Fatal(err)
	}
	if unlocks == 0 {
		t.Error("認証の記録にロックの解除が残っていません")
	}
	if actor != "admin" {
		t.Errorf("解いた人が %q です（admin のはず）", actor)
	}
	// 解けていること（連続失敗回数も 0 に戻る）
	var states int
	if err := h.db.Read().QueryRow(
		`SELECT COUNT(*) FROM auth_lock_state WHERE login_id = ?`, "locked").Scan(&states); err != nil {
		t.Fatal(err)
	}
	if states != 0 {
		t.Errorf("ロックの状態が %d 件残っています", states)
	}
}

func userRow(t *testing.T, c *client, login string) map[string]any {
	t.Helper()
	var list struct {
		Items []map[string]any `json:"items"`
	}
	c.do("GET", "/api/users", nil).decode(t, &list)
	for _, u := range list.Items {
		if u["login_id"] == login {
			return u
		}
	}
	t.Fatalf("ユーザー %s が見つかりません", login)
	return nil
}

func rolesOf(t *testing.T, c *client, login string) []string {
	t.Helper()
	u := userRow(t, c, login)
	var out []string
	for _, r := range u["roles"].([]any) {
		out = append(out, fmt.Sprint(r))
	}
	return out
}

func containsStr(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}
