package server_test

// ログインの失敗は、業務の操作履歴ではなく、認証の記録に残す。
//
//   - 操作履歴（audit_log）には、失敗の行を入れない（消せない記録を、外からの総当たりで埋めさせない）
//   - 認証の記録（auth_failure）に、1 分の区切りでまとめて数える
//   - 接続元は丸めた形（IPv4 /24）だけを残す。生の IP は残さない
//   - ロックの決まりは変えない（ログイン ID ごと 5 回）。解除は、だれが・なぜ解いたかを残す
//   - 短い時間に集まりすぎた試みは、少しのあいだ断る（429。アカウントはロックしない）

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	"gyomu/app/internal/auth"
	"gyomu/app/internal/server"
	"gyomu/app/internal/testfixture"
)

func countRow(t *testing.T, h *harness, query string, args ...any) int {
	t.Helper()
	var n int
	if err := h.db.Read().QueryRow(query, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// 失敗は操作履歴に残さず、認証の記録にまとめて数える。接続元は丸めた形だけ。
func TestLoginFailuresGoToTheSecurityRecord(t *testing.T) {
	h := newHarness(t)
	h.setup()
	c := h.newClient()

	for i := 0; i < 3; i++ {
		if r := c.do("POST", "/api/auth/login", map[string]any{"login_id": "admin", "password": "wrong-password-123"}); r.status != http.StatusUnauthorized {
			t.Fatalf("%d 回目: %d %s", i+1, r.status, r.body)
		}
	}
	// 1. 操作履歴には入らない
	if n := countRow(t, h, `SELECT COUNT(*) FROM audit_log WHERE action IN ('login_failure','login_locked')`); n != 0 {
		t.Errorf("操作履歴にログインの失敗が %d 件入りました（0 のはず）", n)
	}
	// 2. 認証の記録に、まとめて数えてある（1 分の区切りなので 1 行）
	if n := countRow(t, h, `SELECT COALESCE(SUM(count),0) FROM auth_failure WHERE login_id = 'admin'`); n != 3 {
		t.Errorf("認証の記録の回数: %d（3 のはず）", n)
	}
	// まとめ方は「ログイン ID × 接続元 × 理由 × 1 分の区切り」。3 回の失敗が 1 分の境目をまたぐと 2 行になる
	// （2026-09-17 の全体の試験で、00:24:59 と 00:25:00 に分かれて実際に起きた）。
	// 見たいのは「同じ種類のものが 1 つにまとまっていること」なので、**種類の数**で確かめる。
	if n := countRow(t, h, `SELECT COUNT(DISTINCT login_id || '|' || source_hash || '|' || reason)
        FROM auth_failure WHERE login_id = 'admin'`); n != 1 {
		t.Errorf("まとめていません: 種類が %d 通り（1 通りのはず）", n)
	}
	if n := countRow(t, h, `SELECT COUNT(*) FROM auth_failure WHERE login_id = 'admin'`); n < 1 || n > 2 {
		t.Errorf("行の数: %d（1 行、分の境目をまたいだときだけ 2 行のはず）", n)
	}
	// 3. 接続元は丸めた形だけ（生の IP を残さない）
	var net, hash string
	if err := h.db.Read().QueryRow(`SELECT source_net, source_hash FROM auth_failure WHERE login_id = 'admin' LIMIT 1`).Scan(&net, &hash); err != nil {
		t.Fatal(err)
	}
	if net != "127.0.0.0/24" {
		t.Errorf("接続元の残し方: %q（丸めた形のはず）", net)
	}
	if hash == "" || hash == "127.0.0.1" {
		t.Errorf("まとめるための印が生の IP です: %q", hash)
	}
	if n := countRow(t, h, `SELECT COUNT(*) FROM auth_failure WHERE source_net LIKE '127.0.0.1%' OR source_hash LIKE '127.0.0.1%'`); n != 0 {
		t.Error("生の IP が認証の記録に残っています")
	}
	// 4. 失敗の理由も残る（パスワード違い）
	rows := countRow(t, h, `SELECT COUNT(*) FROM auth_failure WHERE login_id = 'admin'`)
	if n := countRow(t, h, `SELECT COUNT(*) FROM auth_failure WHERE reason = ?`, auth.FailBadPassword); n != rows {
		t.Errorf("失敗の理由が残っていません（理由つき %d 行・全体 %d 行）", n, rows)
	}
}

// ロックの決まりは変わらない（ログイン ID ごと 5 回）。解除は、だれが・なぜ解いたかを残す。
func TestLockoutAndUnlockHistory(t *testing.T) {
	h := newHarness(t)
	h.setup()
	admin := h.login("admin", adminPassword)
	dept := testfixture.Department(t, h.db, "AA", "総務部", 0)
	// 失敗は「最後に成功したあと」から数える（時刻は秒まで）。この人ではログインしないで作る
	emp := testfixture.Employee(t, h.db, "E-locked1", "ロック", "太郎", dept)
	id := testfixture.User(t, h.db, "locked1", "ロック太郎", emp, "employee")

	c := h.newClient()
	for i := 0; i < 5; i++ {
		if r := c.do("POST", "/api/auth/login", map[string]any{"login_id": "locked1", "password": "wrong-password-123"}); r.status != http.StatusUnauthorized {
			t.Fatalf("%d 回目: %d %s", i+1, r.status, r.body)
		}
	}
	// 6 回目は、正しいパスワードでもロック
	if r := c.do("POST", "/api/auth/login", map[string]any{"login_id": "locked1", "password": testfixture.TestPassword}); r.status != http.StatusTooManyRequests {
		t.Fatalf("ロックされません: %d %s", r.status, r.body)
	}
	// 管理者が解除すると、失敗の記録が消え、解除の記録が残る
	if r := admin.do("POST", fmt.Sprintf("/api/users/%d/unlock", id), nil); r.status != http.StatusOK {
		t.Fatalf("ロックを解けません: %d %s", r.status, r.body)
	}
	if n := countRow(t, h, `SELECT COUNT(*) FROM auth_failure WHERE login_id = 'locked1'`); n != 0 {
		t.Errorf("解除したのに失敗の記録が残っています: %d", n)
	}
	var reason, actor string
	var cleared int
	if err := h.db.Read().QueryRow(
		`SELECT reason, actor_login_id, cleared FROM auth_unlock WHERE login_id = 'locked1' ORDER BY id DESC LIMIT 1`).
		Scan(&reason, &actor, &cleared); err != nil {
		t.Fatalf("解除の記録がありません: %v", err)
	}
	if reason != auth.UnlockAdmin || actor != "admin" || cleared < 5 {
		t.Errorf("解除の記録: reason=%s actor=%s cleared=%d", reason, actor, cleared)
	}
	// 解除したら、またログインできる
	if r := h.newClient().do("POST", "/api/auth/login", map[string]any{"login_id": "locked1", "password": testfixture.TestPassword}); r.status != http.StatusOK {
		t.Errorf("解除したのにログインできません: %d %s", r.status, r.body)
	}
	// パスワードの再設定でも、解除として残る
	for i := 0; i < 5; i++ {
		h.newClient().do("POST", "/api/auth/login", map[string]any{"login_id": "locked1", "password": "wrong-password-123"})
	}
	if r := admin.do("POST", fmt.Sprintf("/api/users/%d/password", id), map[string]any{"new_password": "Passw0rd-Reset-123"}); r.status != http.StatusOK {
		t.Fatalf("パスワードを再設定できません: %d %s", r.status, r.body)
	}
	if n := countRow(t, h, `SELECT COUNT(*) FROM auth_unlock WHERE login_id = 'locked1' AND reason = ?`, auth.UnlockPasswordReset); n != 1 {
		t.Error("パスワードの再設定での解除が残っていません")
	}
}

// 短い時間に集まりすぎた試みは、少しのあいだ断る（429）。アカウントはロックしない。
func TestLoginRateLimited(t *testing.T) {
	h := newHarnessWith(t, func(o *server.Options) {
		o.Auth.Limiter().Configure(time.Minute, 3, 100)
	})
	h.setup()
	c := h.newClient()

	for i := 0; i < 3; i++ {
		if r := c.do("POST", "/api/auth/login", map[string]any{"login_id": "nobody", "password": "wrong-password-123"}); r.status != http.StatusUnauthorized {
			t.Fatalf("%d 回目: %d %s", i+1, r.status, r.body)
		}
	}
	r := c.do("POST", "/api/auth/login", map[string]any{"login_id": "nobody", "password": "wrong-password-123"})
	if r.status != http.StatusTooManyRequests {
		t.Fatalf("多すぎる試みが断られません: %d %s", r.status, r.body)
	}
	// ちゃんとしたアカウントはロックされていない（断られただけ）
	if n := countRow(t, h, `SELECT COALESCE(SUM(count),0) FROM auth_failure WHERE login_id = 'admin'`); n != 0 {
		t.Errorf("関係ないアカウントに失敗が付きました: %d", n)
	}
	if n := countRow(t, h, `SELECT COUNT(*) FROM auth_failure WHERE reason = ?`, auth.FailRateLimited); n == 0 {
		t.Error("断ったことが認証の記録に残っていません")
	}
}

// ログインの失敗の画面は、任されている範囲の人の分だけを出す。接続元ごとのまとめは、全社の人だけ。
func TestLoginFailureScreenFollowsManageScope(t *testing.T) {
	h := newHarness(t)
	h.setup()
	admin := h.login("admin", adminPassword)
	deptA := testfixture.Department(t, h.db, "AA", "総務部", 0)
	deptB := testfixture.Department(t, h.db, "BB", "製造部", 0)
	h.userWithRole("mgr3", "employee", deptA)
	h.userWithRole("inA3", "employee", deptA)
	h.userWithRole("inB3", "employee", deptB)
	mgrID := userIDOf(t, h, "mgr3")

	if r := grantUserManagement(t, admin, mgrID, userVersionOf(t, h, mgrID),
		map[string]any{"kind": "departments", "department_ids": []int64{deptA}}); r.status != http.StatusOK {
		t.Fatalf("任せられません: %d %s", r.status, r.body)
	}
	for _, id := range []string{"inA3", "inB3", "nobody-here"} {
		h.newClient().do("POST", "/api/auth/login", map[string]any{"login_id": id, "password": "wrong-password-123"})
	}

	type failures struct {
		Accounts []struct {
			LoginID string `json:"login_id"`
			Count   int    `json:"count"`
			Known   bool   `json:"known"`
		} `json:"accounts"`
		Sources []struct {
			SourceNet string `json:"source_net"`
		} `json:"sources"`
		WholeCompany bool `json:"whole_company"`
	}
	// 全社（管理者）は、登録の無いログイン ID への試みと、接続元ごとのまとめも見られる
	var all failures
	r := admin.do("GET", "/api/security/login-failures", nil)
	if r.status != http.StatusOK {
		t.Fatalf("管理者の画面: %d %s", r.status, r.body)
	}
	r.decode(t, &all)
	if !all.WholeCompany || len(all.Sources) == 0 {
		t.Errorf("全社の人に、接続元ごとのまとめが出ません: %+v", all)
	}
	seen := map[string]bool{}
	for _, a := range all.Accounts {
		seen[a.LoginID] = true
	}
	if !seen["inA3"] || !seen["inB3"] || !seen["nobody-here"] {
		t.Errorf("管理者に見えていない失敗があります: %v", seen)
	}

	// 部署を任された人は、その部署の人の分だけ
	mgr := h.login("mgr3", testfixture.TestPassword)
	var mine failures
	r = mgr.do("GET", "/api/security/login-failures", nil)
	if r.status != http.StatusOK {
		t.Fatalf("任された人の画面: %d %s", r.status, r.body)
	}
	r.decode(t, &mine)
	if mine.WholeCompany || len(mine.Sources) != 0 {
		t.Error("全社でない人に、接続元ごとのまとめが出ています")
	}
	got := map[string]bool{}
	for _, a := range mine.Accounts {
		got[a.LoginID] = true
	}
	if !got["inA3"] {
		t.Error("任された部署の人の失敗が出ません")
	}
	if got["inB3"] || got["nobody-here"] {
		t.Errorf("範囲の外の失敗が出ています: %v", got)
	}
}
