package server_test

// 社員の招待のリンク（2026-09-28。handlers_invite.go・app/internal/invite）。
//
//   - 招待で作るのは、この会社の利用者だけ（会社・契約・ほかの表は増えない）
//   - 1 回だけ使える・期限切れ・取り消しは使えない
//   - 利用者を作れない人は、招待も作れない（利用者の追加と同じ判定）
//   - 合言葉は、操作履歴・DB・ログのどこにも残らない（DB にはハッシュだけ）
//   - 合言葉を試した回数を送信元ごとに数え、多すぎれば正しいリンクでも少しのあいだ断る

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"

	"gyomu/app/internal/invite"
	"gyomu/app/internal/modules"
	"gyomu/app/internal/rbac"
	"gyomu/app/internal/testfixture"
)

type createdInvite struct {
	ID        int64    `json:"id"`
	Code      string   `json:"code"`
	Path      string   `json:"path"`
	ExpiresAt string   `json:"expires_at"`
	LANURLs   []string `json:"lan_urls"`
}

// makeInvite は、招待を作って合言葉を返す（作れなければ試験を止める）。
func makeInvite(t *testing.T, c *client, body map[string]any) createdInvite {
	t.Helper()
	res := c.do("POST", "/api/user-invitations", body)
	if res.status != http.StatusCreated {
		t.Fatalf("招待を作れません: %d %s", res.status, res.errorMessage())
	}
	var out createdInvite
	res.decode(t, &out)
	if !invite.WellFormed(out.Code) || out.Path != "/join?code="+out.Code {
		t.Fatalf("招待の合言葉・行き先の形が違います: %+v", out)
	}
	return out
}

// basicOnlyRole は、基本の権限（ホーム）だけの役割を作る（「ユーザーの管理」だけを個別に任された人でも、
// 自分が持っていない権限を含まないので付けられる役割）。
func basicOnlyRole(t *testing.T, h *harness) string {
	t.Helper()
	const at = "2026-09-28T00:00:00Z"
	res, err := h.db.Write().Exec(`INSERT INTO role (code, name, description, is_system, sort_order, created_at, updated_at)
        VALUES ('basic_only', '基本だけ', '', 0, 90, ?, ?)`, at, at)
	if err != nil {
		t.Fatal(err)
	}
	id, _ := res.LastInsertId()
	if _, err := h.db.Write().Exec(`INSERT INTO role_permission (role_id, permission, scope) VALUES (?, 'core.dashboard:read', 'all')`, id); err != nil {
		t.Fatal(err)
	}
	return "basic_only"
}

// tableCounts は、表ごとの行の数。
func tableCounts(t *testing.T, h *harness) map[string]int {
	t.Helper()
	rows, err := h.db.Read().Query(`SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%'`)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			t.Fatal(err)
		}
		names = append(names, n)
	}
	_ = rows.Close()
	out := map[string]int{}
	for _, n := range names {
		var c int
		if err := h.db.Read().QueryRow(`SELECT COUNT(*) FROM "` + n + `"`).Scan(&c); err != nil {
			t.Fatal(err)
		}
		out[n] = c
	}
	return out
}

// dbContains は、DB のどこかの文字の欄に s が入っているか（入っていれば「表.列」を返す）。
func dbContains(t *testing.T, h *harness, s string) string {
	t.Helper()
	for table := range tableCounts(t, h) {
		rows, err := h.db.Read().Query(`SELECT * FROM "` + table + `"`)
		if err != nil {
			t.Fatal(err)
		}
		cols, _ := rows.Columns()
		for rows.Next() {
			vals := make([]any, len(cols))
			ptrs := make([]any, len(cols))
			for i := range vals {
				ptrs[i] = &vals[i]
			}
			if err := rows.Scan(ptrs...); err != nil {
				t.Fatal(err)
			}
			for i, v := range vals {
				var text string
				switch x := v.(type) {
				case string:
					text = x
				case []byte:
					text = string(x)
				}
				if strings.Contains(text, s) {
					_ = rows.Close()
					return table + "." + cols[i]
				}
			}
		}
		_ = rows.Close()
	}
	return ""
}

// 招待のリンクから参加すると、この会社の利用者が 1 人だけ増える（会社・契約は増えない）。同じリンクは 2 回使えない。
func TestInvitationJoinCreatesOneUserOfThisCompany(t *testing.T) {
	h := newHarness(t)
	h.setup()
	admin := h.login("admin", adminPassword)

	inv := makeInvite(t, admin, map[string]any{"email": "shinjin@example.jp", "roles": []string{"employee"}})
	before := tableCounts(t, h)

	guest := h.newClient()
	pre := guest.do("POST", "/api/join/preview", map[string]any{"code": inv.Code})
	if pre.status != http.StatusOK {
		t.Fatalf("招待の中身を見られません: %d %s", pre.status, pre.errorMessage())
	}
	var preview struct {
		CompanyName string   `json:"company_name"`
		RoleNames   []string `json:"role_names"`
		PasswordMin int      `json:"password_min"`
	}
	pre.decode(t, &preview)
	if preview.CompanyName != "テスト株式会社" || len(preview.RoleNames) != 1 || preview.RoleNames[0] != "一般社員" || preview.PasswordMin != 10 {
		t.Errorf("招待の中身が違います: %+v", preview)
	}

	// パスワードの決まり（既存と同じ 10 文字以上）
	short := guest.do("POST", "/api/join", map[string]any{"code": inv.Code, "login_id": "shinjin", "display_name": "新人", "password": "short"})
	if short.status != http.StatusUnprocessableEntity {
		t.Errorf("短いパスワードで参加できてしまいます: %d", short.status)
	}

	res := guest.do("POST", "/api/join", map[string]any{
		"code": inv.Code, "login_id": "shinjin", "display_name": "新人 花子", "password": "shinjin-pass-1234"})
	if res.status != http.StatusCreated {
		t.Fatalf("参加できません: %d %s", res.status, res.errorMessage())
	}

	// 決めたパスワードでログインでき、パスワードの決め直しは求められない。役割は招待のとおり
	login := h.newClient().do("POST", "/api/auth/login", map[string]any{"login_id": "shinjin", "password": "shinjin-pass-1234"})
	if login.status != http.StatusOK {
		t.Fatalf("参加した人がログインできません: %d %s", login.status, login.errorMessage())
	}
	var lr struct {
		MustChange bool `json:"must_change_password"`
	}
	login.decode(t, &lr)
	if lr.MustChange {
		t.Error("自分で決めたパスワードなのに、決め直しを求められます")
	}
	var roles string
	if err := h.db.Read().QueryRow(`SELECT GROUP_CONCAT(r.code) FROM user_role ur JOIN role r ON r.id = ur.role_id
        JOIN app_user u ON u.id = ur.user_id WHERE u.login_id = 'shinjin'`).Scan(&roles); err != nil || roles != "employee" {
		t.Errorf("参加した人の役割が %q です: %v", roles, err)
	}

	// 増えたのは、利用者・役割・招待の使用の印・操作履歴（と、その控え）だけ。会社・契約・ほかの業務の表は変わらない
	after := tableCounts(t, h)
	allowed := map[string]bool{"app_user": true, "user_role": true, "audit_log": true, "search_queue": true,
		"auth_unlock": true, "login_attempt": true, "user_session": true}
	for table, n := range after {
		if n != before[table] && !allowed[table] {
			t.Errorf("参加で「%s」の行の数が変わりました: %d → %d", table, before[table], n)
		}
	}
	if after["company"] != 1 || before["company"] != 1 {
		t.Errorf("会社の数が変わりました: %d → %d", before["company"], after["company"])
	}
	if after["app_user"] != before["app_user"]+1 {
		t.Errorf("利用者の数が %d → %d です（1 人だけ増えるはず）", before["app_user"], after["app_user"])
	}

	// 同じリンクは 2 回使えない（中身を見ることもできない）
	again := h.newClient().do("POST", "/api/join", map[string]any{
		"code": inv.Code, "login_id": "shinjin2", "display_name": "二人目", "password": "shinjin-pass-5678"})
	if again.status != http.StatusGone || !strings.Contains(string(again.body), "join_used") {
		t.Errorf("使ったリンクで、もう一度参加できてしまいます: %d %s", again.status, again.body)
	}
	if p := h.newClient().do("POST", "/api/join/preview", map[string]any{"code": inv.Code}); p.status != http.StatusGone {
		t.Errorf("使ったリンクの中身が見えます: %d", p.status)
	}

	// 使った招待は、未使用の一覧に出ない
	var list struct {
		Items []struct {
			ID int64 `json:"id"`
		} `json:"items"`
	}
	admin.do("GET", "/api/user-invitations", nil).decode(t, &list)
	if len(list.Items) != 0 {
		t.Errorf("使った招待が一覧に残っています: %+v", list.Items)
	}
	// 操作履歴に、だれが招待し、だれが参加したかが残る
	var n int
	if err := h.db.Read().QueryRow(`SELECT COUNT(*) FROM audit_log WHERE target_type = 'app_user' AND actor_login_id = 'shinjin'
        AND summary LIKE '%招待のリンクから%' AND summary LIKE '%admin%'`).Scan(&n); err != nil || n != 1 {
		t.Errorf("参加の操作履歴が %d 件です: %v", n, err)
	}
	if err := h.db.Read().QueryRow(`SELECT COUNT(*) FROM audit_log WHERE target_type = 'user_invitation' AND actor_login_id = 'admin'
        AND summary LIKE '%shinjin@example.jp%'`).Scan(&n); err != nil || n != 1 {
		t.Errorf("招待の操作履歴が %d 件です: %v", n, err)
	}
}

// 同時に 2 人が同じリンクで参加しても、作られるのは 1 人だけ。
func TestInvitationConcurrentJoinCreatesOnlyOne(t *testing.T) {
	h := newHarness(t)
	h.setup()
	admin := h.login("admin", adminPassword)
	inv := makeInvite(t, admin, map[string]any{"email": "race@example.jp", "roles": []string{"employee"}})

	const n = 4
	statuses := make([]int, n)
	var wg sync.WaitGroup
	clients := make([]*client, n)
	for i := range clients {
		clients[i] = h.newClient()
	}
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			statuses[i] = clients[i].do("POST", "/api/join", map[string]any{
				"code": inv.Code, "login_id": fmt.Sprintf("race%d", i), "display_name": "同時", "password": "race-pass-123456"}).status
		}(i)
	}
	wg.Wait()
	ok := 0
	for _, s := range statuses {
		if s == http.StatusCreated {
			ok++
		}
	}
	var users int
	if err := h.db.Read().QueryRow(`SELECT COUNT(*) FROM app_user WHERE login_id LIKE 'race%'`).Scan(&users); err != nil {
		t.Fatal(err)
	}
	if ok != 1 || users != 1 {
		t.Errorf("同じリンクで %d 人が参加できました（利用者 %d 人。1 人のはず）: %v", ok, users, statuses)
	}
}

// 期限切れ・取り消しの招待は使えない。取り消しは 1 回だけ。
func TestInvitationExpiredAndRevoked(t *testing.T) {
	h := newHarness(t)
	h.setup()
	admin := h.login("admin", adminPassword)
	join := func(code, login string) response {
		return h.newClient().do("POST", "/api/join", map[string]any{
			"code": code, "login_id": login, "display_name": "参加", "password": "join-pass-123456"})
	}

	// 期限切れ
	exp := makeInvite(t, admin, map[string]any{"email": "exp@example.jp", "roles": []string{"employee"}, "hours": 24})
	if _, err := h.db.Write().Exec(`UPDATE user_invitation SET expires_at = '2020-01-01T00:00:00Z' WHERE id = ?`, exp.ID); err != nil {
		t.Fatal(err)
	}
	if r := join(exp.Code, "expired1"); r.status != http.StatusGone || !strings.Contains(string(r.body), "join_expired") {
		t.Errorf("期限切れの招待で参加できてしまいます: %d %s", r.status, r.body)
	}
	// 期限切れは一覧に「期限切れ」として残り、取り消して一覧から外せる
	var list struct {
		Items []struct {
			ID    int64  `json:"id"`
			State string `json:"state"`
		} `json:"items"`
	}
	admin.do("GET", "/api/user-invitations", nil).decode(t, &list)
	if len(list.Items) != 1 || list.Items[0].State != "expired" {
		t.Errorf("期限切れの招待の一覧が違います: %+v", list.Items)
	}

	// 取り消し
	rv := makeInvite(t, admin, map[string]any{"email": "rv@example.jp", "roles": []string{"employee"}, "hours": 168})
	mustStatus(t, admin.do("DELETE", fmt.Sprintf("/api/user-invitations/%d", rv.ID), nil), http.StatusOK, "取り消し")
	if r := join(rv.Code, "revoked1"); r.status != http.StatusGone || !strings.Contains(string(r.body), "join_revoked") {
		t.Errorf("取り消した招待で参加できてしまいます: %d %s", r.status, r.body)
	}
	mustStatus(t, admin.do("DELETE", fmt.Sprintf("/api/user-invitations/%d", rv.ID), nil), http.StatusConflict, "2 回目の取り消し")
	mustStatus(t, admin.do("DELETE", "/api/user-invitations/999999", nil), http.StatusNotFound, "無い招待の取り消し")

	var users int
	if err := h.db.Read().QueryRow(`SELECT COUNT(*) FROM app_user WHERE login_id IN ('expired1', 'revoked1')`).Scan(&users); err != nil || users != 0 {
		t.Errorf("使えない招待で利用者が作られました: %d %v", users, err)
	}

	// 選べない有効期間は断る
	bad := admin.do("POST", "/api/user-invitations", map[string]any{"email": "x@example.jp", "roles": []string{"employee"}, "hours": 720})
	mustStatus(t, bad, http.StatusUnprocessableEntity, "30 日の有効期間")
}

// 利用者を作れない人は招待を作れない。管理者の役割は招待で付けられない。任された範囲の外の社員へは招待できない。
func TestInvitationRequiresUserCreatePermission(t *testing.T) {
	h := newHarness(t)
	h.setup()
	ctx := context.Background()
	if _, err := modules.Enable(ctx, h.db, modules.Employee, true, nil); err != nil {
		t.Fatal(err)
	}
	admin := h.login("admin", adminPassword)
	deptA := testfixture.Department(t, h.db, "AA", "総務部", 0)
	deptB := testfixture.Department(t, h.db, "BB", "製造部", 0)

	body := map[string]any{"email": "someone@example.jp", "roles": []string{"employee"}}

	// 一般社員・承認者（ユーザーを見るだけ）は作れない・一覧も見られない
	for _, role := range []string{"employee", "approver", "viewer"} {
		c := h.userWithRole("u_"+role, role, deptA)
		mustStatus(t, c.do("POST", "/api/user-invitations", body), http.StatusForbidden, role+" の招待")
		mustStatus(t, c.do("GET", "/api/user-invitations", nil), http.StatusForbidden, role+" の招待の一覧")
	}
	// ログインしていない人も作れない
	mustStatus(t, h.newClient().do("POST", "/api/user-invitations", body), http.StatusUnauthorized, "ログインなしの招待")

	// 管理者の役割は、管理者でも招待では付けられない
	adm := admin.do("POST", "/api/user-invitations", map[string]any{"email": "boss@example.jp", "roles": []string{"admin"}})
	mustStatus(t, adm, http.StatusUnprocessableEntity, "管理者の役割の招待")

	// 総務部を任された人: 総務部の社員へは招待でき、製造部の社員・社員にひも付けない招待はできない
	h.userWithRole("mgr1", "employee", deptA)
	mgrID := userIDOf(t, h, "mgr1")
	if r := grantUserManagement(t, admin, mgrID, userVersionOf(t, h, mgrID),
		map[string]any{"kind": "departments", "department_ids": []int64{deptA}}, rbac.PermUserCreate); r.status != http.StatusOK {
		t.Fatalf("ユーザーの管理を任せられません: %d %s", r.status, r.body)
	}
	mgr := h.login("mgr1", testfixture.TestPassword)
	basic := basicOnlyRole(t, h)
	empA := testfixture.Employee(t, h.db, "A100", "総務", "新人", deptA)
	empB := testfixture.Employee(t, h.db, "B100", "製造", "新人", deptB)
	// 自分が持っていない権限を含む役割（一般社員）は、利用者の追加と同じく付けられない
	refusedRole := mgr.do("POST", "/api/user-invitations", map[string]any{"email": "e@example.jp", "roles": []string{"employee"}, "employee_id": empA})
	if refusedRole.status != http.StatusUnprocessableEntity || !strings.Contains(refusedRole.errorMessage(), "持っていない権限") {
		t.Errorf("自分に無い権限を含む役割で招待できてしまいます: %d %s", refusedRole.status, refusedRole.errorMessage())
	}
	mustStatus(t, mgr.do("POST", "/api/user-invitations", map[string]any{"email": "b@example.jp", "roles": []string{basic}, "employee_id": empB}),
		http.StatusUnprocessableEntity, "範囲の外の社員への招待")
	mustStatus(t, mgr.do("POST", "/api/user-invitations", map[string]any{"email": "n@example.jp", "roles": []string{basic}}),
		http.StatusUnprocessableEntity, "社員にひも付けない招待（部署を任された人）")
	inA := makeInvite(t, mgr, map[string]any{"email": "a@example.jp", "roles": []string{basic}, "employee_id": empA})
	// 同じ社員へ 2 つ目は作れない
	mustStatus(t, mgr.do("POST", "/api/user-invitations", map[string]any{"email": "a2@example.jp", "roles": []string{basic}, "employee_id": empA}),
		http.StatusUnprocessableEntity, "同じ社員への 2 つ目の招待")
	// 部署を任された人の一覧には、自分の範囲の招待だけが出る（管理者が作った、社員にひも付けない招待は出ない）
	makeInvite(t, admin, map[string]any{"email": "whole@example.jp", "roles": []string{"employee"}})
	var mine struct {
		Items []struct {
			Email          string `json:"email"`
			DepartmentName string `json:"department_name"`
			EmployeeName   string `json:"employee_name"`
		} `json:"items"`
		CanChangeDefault bool `json:"can_change_default"`
	}
	mgr.do("GET", "/api/user-invitations", nil).decode(t, &mine)
	if len(mine.Items) != 1 || mine.Items[0].Email != "a@example.jp" || mine.Items[0].DepartmentName != "総務部" || mine.Items[0].EmployeeName != "総務 新人" {
		t.Errorf("部署を任された人の招待の一覧が違います: %+v", mine.Items)
	}
	if mine.CanChangeDefault {
		t.Error("部署を任された人が、有効期間の既定を変えられることになっています")
	}
	// 有効期間の既定は、全社を任された人だけが変えられる
	mustStatus(t, mgr.do("PUT", "/api/user-invitations/settings", map[string]any{"default_hours": 168}), http.StatusForbidden, "部署の人の既定の変更")
	mustStatus(t, admin.do("PUT", "/api/user-invitations/settings", map[string]any{"default_hours": 168}), http.StatusOK, "管理者の既定の変更")

	// 参加すると、その社員（総務部）にひも付く
	res := h.newClient().do("POST", "/api/join", map[string]any{"code": inA.Code, "login_id": "soumu1", "display_name": "総務 新人", "password": "soumu-pass-12345"})
	if res.status != http.StatusCreated {
		t.Fatalf("参加できません: %d %s", res.status, res.errorMessage())
	}
	if got := employeeIDOf(t, h, userIDOf(t, h, "soumu1")); got != empA {
		t.Errorf("参加した人の社員が %v です（%d のはず）", got, empA)
	}
	// その社員には、もう招待を作れない（すでにユーザーがある）
	mustStatus(t, admin.do("POST", "/api/user-invitations", map[string]any{"email": "a3@example.jp", "roles": []string{"employee"}, "employee_id": empA}),
		http.StatusUnprocessableEntity, "ユーザーのある社員への招待")
}

// 招待したあとで、招待した人が利用者を作れなくなったら、その招待では参加できない。
func TestInvitationFailsWhenInviterLosesPermission(t *testing.T) {
	h := newHarness(t)
	h.setup()
	admin := h.login("admin", adminPassword)
	delegateID := testfixture.User(t, h.db, "delegate", "総務 任され", 0, "employee")
	mustStatus(t, putAccess(t, admin, delegateID, "individual", map[string]string{"users": "read"}, rbac.PermUserCreate),
		http.StatusOK, "ユーザーの追加を任せる")
	delegate := h.login("delegate", testfixture.TestPassword)
	inv := makeInvite(t, delegate, map[string]any{"email": "later@example.jp", "roles": []string{basicOnlyRole(t, h)}})

	// 任せたのをやめる
	mustStatus(t, putAccess(t, admin, delegateID, "individual", map[string]string{}), http.StatusOK, "任せたのをやめる")

	guest := h.newClient()
	if r := guest.do("POST", "/api/join/preview", map[string]any{"code": inv.Code}); r.status != http.StatusConflict {
		t.Errorf("招待した人の権限が無くなっても、招待の中身が見えます: %d %s", r.status, r.body)
	}
	if r := guest.do("POST", "/api/join", map[string]any{"code": inv.Code, "login_id": "later1", "display_name": "あとから", "password": "later-pass-12345"}); r.status != http.StatusConflict {
		t.Errorf("招待した人の権限が無くなっても参加できます: %d %s", r.status, r.body)
	}
	var n int
	if err := h.db.Read().QueryRow(`SELECT COUNT(*) FROM app_user WHERE login_id = 'later1'`).Scan(&n); err != nil || n != 0 {
		t.Errorf("利用者が作られました: %d %v", n, err)
	}
}

// 合言葉は、操作履歴・DB・ログのどこにも残らない（DB にはハッシュだけ）。
func TestInvitationCodeIsNotRecorded(t *testing.T) {
	var buf bytes.Buffer
	var mu sync.Mutex
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&lockedWriter{w: &buf, mu: &mu}, &slog.HandlerOptions{Level: slog.LevelDebug})))
	defer slog.SetDefault(old)

	h := newHarness(t)
	h.setup()
	admin := h.login("admin", adminPassword)
	inv := makeInvite(t, admin, map[string]any{"email": "secret@example.jp", "roles": []string{"employee"}})

	guest := h.newClient()
	// 画面を開く（URL の問い合わせの部分に合言葉が入る）
	if resp := guest.rawGet(inv.Path); resp != nil {
		_ = resp.Body.Close()
	}
	mustStatus(t, guest.do("POST", "/api/join/preview", map[string]any{"code": inv.Code}), http.StatusOK, "招待の中身")
	mustStatus(t, guest.do("POST", "/api/join", map[string]any{
		"code": inv.Code, "login_id": "secret1", "display_name": "秘密", "password": "secret-pass-12345"}), http.StatusCreated, "参加")
	mustStatus(t, admin.do("GET", "/api/user-invitations", nil), http.StatusOK, "一覧")

	if where := dbContains(t, h, inv.Code); where != "" {
		t.Errorf("合言葉そのものが DB（%s）に残っています", where)
	}
	hash := invite.HashToken(inv.Code)
	var n int
	if err := h.db.Read().QueryRow(`SELECT COUNT(*) FROM audit_log WHERE summary LIKE ? OR detail_json LIKE ?`, "%"+hash+"%", "%"+hash+"%").Scan(&n); err != nil || n != 0 {
		t.Errorf("合言葉のハッシュが操作履歴に残っています: %d %v", n, err)
	}
	if err := h.db.Read().QueryRow(`SELECT COUNT(*) FROM user_invitation WHERE token_hash = ?`, hash).Scan(&n); err != nil || n != 1 {
		t.Errorf("招待にハッシュが記録されていません: %d %v", n, err)
	}
	mu.Lock()
	logged := buf.String()
	mu.Unlock()
	if strings.Contains(logged, inv.Code) {
		t.Errorf("合言葉がログに残りました")
	}
	if !strings.Contains(logged, "/api/join") {
		t.Errorf("アクセスのログ（経路）が残っていません")
	}
}

// 正しくないリンクを続けて試した送信元は、正しいリンクでも少しのあいだ断る（ほかの送信元は止めない）。
func TestJoinRateLimitPerClient(t *testing.T) {
	h := newHarness(t)
	h.setup()
	admin := h.login("admin", adminPassword)
	inv := makeInvite(t, admin, map[string]any{"email": "limit@example.jp", "roles": []string{"employee"}})

	c := h.newClient()
	wrong := strings.Repeat("A", 43)
	for i := 0; i < 20; i++ {
		r := c.do("POST", "/api/join/preview", map[string]any{"code": wrong})
		if r.status != http.StatusNotFound {
			t.Fatalf("%d 回目の違う合言葉が %d でした（404 のはず）", i+1, r.status)
		}
	}
	if r := c.do("POST", "/api/join/preview", map[string]any{"code": inv.Code}); r.status != http.StatusTooManyRequests {
		t.Errorf("試しすぎた送信元が、正しいリンクを使えています: %d", r.status)
	}
	if r := c.do("POST", "/api/join", map[string]any{"code": inv.Code, "login_id": "limit1", "display_name": "上限", "password": "limit-pass-12345"}); r.status != http.StatusTooManyRequests {
		t.Errorf("試しすぎた送信元が、参加できています: %d", r.status)
	}
}

// 使われているログイン ID で参加しようとしても、招待は使われたことにならない（別のログイン ID で続けられる）。
func TestJoinWithTakenLoginIDKeepsInvitation(t *testing.T) {
	h := newHarness(t)
	h.setup()
	admin := h.login("admin", adminPassword)
	inv := makeInvite(t, admin, map[string]any{"email": "taken@example.jp", "roles": []string{"employee"}})

	guest := h.newClient()
	taken := guest.do("POST", "/api/join", map[string]any{"code": inv.Code, "login_id": "admin", "display_name": "なりすまし", "password": "taken-pass-12345"})
	if taken.status != http.StatusUnprocessableEntity || !strings.Contains(string(taken.body), "login_id") {
		t.Fatalf("使われているログイン ID で参加できてしまう（または別の答え）: %d %s", taken.status, taken.body)
	}
	ok := guest.do("POST", "/api/join", map[string]any{"code": inv.Code, "login_id": "taken2", "display_name": "二度目", "password": "taken-pass-12345"})
	if ok.status != http.StatusCreated {
		t.Fatalf("別のログイン ID で続けられません: %d %s", ok.status, ok.errorMessage())
	}
	// 管理者のパスワードは変わっていない（なりすましで上書きされない）
	if r := h.newClient().do("POST", "/api/auth/login", map[string]any{"login_id": "admin", "password": adminPassword}); r.status != http.StatusOK {
		t.Errorf("管理者がログインできなくなりました: %d", r.status)
	}
}
