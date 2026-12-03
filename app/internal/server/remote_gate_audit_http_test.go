package server_test

// 監査「遠隔利用（VPN）の入口と安全」のための追加試験。
//
// 既存の試験（network_http_test.go・access_http_test.go・server_test.go・
// netguard パッケージ・auth パッケージ・winenv パッケージなど）がすでに確かめていることは、
// ここでは繰り返さない。
// このファイルで補うのは次の項目だけ。
//   - 転送見出し（X-Forwarded-For など）は、接続元の判定にも、記録される接続元にも使われない
//   - 役割の権限を外すと、VPN の接続元からのセッションも次の要求から断る（利用停止と同じ扱い）
//   - セッション Cookie の Path・平文 HTTP での Secure 無し
//   - セッションが無くても使える経路（一覧と、それぞれの応答）
//   - 断った接続の記録に、クエリ文字列や見出しの値が残らない

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strings"
	"testing"

	"gyomu/app/internal/branding"
	"gyomu/app/internal/httpx"
	"gyomu/app/internal/netguard"
	"gyomu/app/internal/rbac"
	"gyomu/app/internal/testfixture"
)

// ---------------------------------------------------------------------------
// 補助: 任意の見出し（本物のブラウザは送らない転送見出しなど）を付けて送る、Cookie を保つクライアント
// ---------------------------------------------------------------------------

type spoofedClient struct {
	t      *testing.T
	base   string
	http   *http.Client
	host   string
	remote string            // テストのサーバーだけが読む、接続元を差し替える見出しに渡す値（例 "203.0.113.9:41000"）
	forged map[string]string // 本物のサーバーは読まないはずの転送見出し
}

func newSpoofedClient(t *testing.T, base, remote, host string, forged map[string]string) *spoofedClient {
	t.Helper()
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	return &spoofedClient{t: t, base: base, http: &http.Client{Jar: jar}, host: host, remote: remote, forged: forged}
}

func (c *spoofedClient) do(method, path string, body any) response {
	c.t.Helper()
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			c.t.Fatal(err)
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, c.base+path, reader)
	if err != nil {
		c.t.Fatal(err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Host = c.host
	req.Header.Set(testRemoteHeader, c.remote)
	req.Header.Set("Origin", "http://"+c.host)
	for k, v := range c.forged {
		req.Header.Set(k, v)
	}
	// net/http.Client は、req.Host を決めた要求の Cookie を、その名前で控える（cookieURL も同じ名前で読む）
	for _, ck := range c.http.Jar.Cookies(c.cookieURL()) {
		if ck.Name == httpx.CSRFCookieName {
			req.Header.Set(httpx.CSRFHeaderName, ck.Value)
		}
	}
	resp, err := c.http.Do(req)
	if err != nil {
		c.t.Fatalf("要求に失敗しました (%s %s): %v", method, path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(resp.Body)
	return response{status: resp.StatusCode, body: raw}
}

// cookieURL は、net/http.Client が req.Host を決めた要求の Cookie を控える先と同じ名前（実物の httptest.Server の
// アドレスではなく、テストで決めた「開いた名前」）。net/http/client.go の cookieURL の作り方と合わせている。
func (c *spoofedClient) cookieURL() *url.URL {
	c.t.Helper()
	u, err := url.Parse(c.base)
	if err != nil {
		c.t.Fatal(err)
	}
	u.Host = c.host
	return u
}

func auditIPFor(t *testing.T, h *harness, action, loginID string) string {
	t.Helper()
	var ip string
	if err := h.db.Read().QueryRowContext(context.Background(),
		`SELECT ip FROM audit_log WHERE action = ? AND actor_login_id = ? ORDER BY id DESC LIMIT 1`,
		action, loginID).Scan(&ip); err != nil {
		t.Fatalf("操作履歴を読めません: %v", err)
	}
	return ip
}

func loginAttemptIPFor(t *testing.T, h *harness, loginID string) string {
	t.Helper()
	var ip string
	if err := h.db.Read().QueryRowContext(context.Background(),
		`SELECT ip FROM login_attempt WHERE login_id = ? AND succeeded = 1 ORDER BY id DESC LIMIT 1`,
		loginID).Scan(&ip); err != nil {
		t.Fatalf("ログインの記録を読めません: %v", err)
	}
	return ip
}

// ---------------------------------------------------------------------------
// 3. 転送見出し（X-Forwarded-For／X-Real-IP／Forwarded）は、接続元の判定にも、
//    記録される接続元にも使われない（ローカル版。中継を前提としないため netguard.RemoteIP は見出しを読まない）
// ---------------------------------------------------------------------------

func TestForwardedHeadersDoNotBypassOrChangeRecordedSource(t *testing.T) {
	nh := newNetHarness(t, nil)
	nh.setup()
	admin := nh.login("admin", adminPassword) // 親機自身から
	nh.allowVPN("100.64.0.0/10")
	host := "192.168.10.20:8765"

	// (1) 許可していない接続元が、転送見出しで「社内 LAN」「許可した VPN の範囲」を名乗っても、断られたまま
	outsider := newSpoofedClient(t, nh.ts.URL, "203.0.113.9:41000", host, map[string]string{
		"X-Forwarded-For": "192.168.10.55",
		"X-Real-Ip":       "100.64.1.2",
		"Forwarded":       "for=192.168.10.55",
	})
	if r := outsider.do("GET", "/api/bootstrap", nil); r.status != http.StatusForbidden || errorCode(t, r) != netguard.CodeOutside {
		t.Fatalf("転送見出しで許可された範囲を名乗ると通ってしまいます: %d %s", r.status, r.body)
	}

	realFound, fakeFound := false, false
	for _, rj := range nh.network(admin).RecentRejections {
		switch rj.IP {
		case "203.0.113.9":
			realFound = true
		case "192.168.10.55", "100.64.1.2":
			fakeFound = true
		}
	}
	if !realFound {
		t.Error("本当の接続元（203.0.113.9）が「最近断った接続」に記録されていません")
	}
	if fakeFound {
		t.Error("転送見出しに書いた値が、接続元として記録されました（詐称に使われています）")
	}

	// (2) 許可した VPN の接続元からの要求に転送見出しを付けても、ログインの記録・操作履歴の接続元は変わらない
	vpn := newSpoofedClient(t, nh.ts.URL, "100.101.1.9:51000", host, map[string]string{
		"X-Forwarded-For": "10.9.9.9",
		"X-Real-Ip":       "10.9.9.9",
		"Forwarded":       "for=10.9.9.9",
	})
	vpn.do("GET", "/api/bootstrap", nil) // CSRF Cookie を受け取る
	if r := vpn.do("POST", "/api/auth/login", map[string]any{"login_id": "admin", "password": adminPassword}); r.status != http.StatusOK {
		t.Fatalf("VPN の接続元からログインできません: %d %s", r.status, r.body)
	}
	if got := auditIPFor(t, nh.harness, "login_success", "admin"); got != "100.101.1.9" {
		t.Errorf("操作履歴（ログイン成功）の接続元が転送見出しに引きずられました: %q（本当は 100.101.1.9 のはず）", got)
	}
	if got := loginAttemptIPFor(t, nh.harness, "admin"); got != "100.101.1.9" {
		t.Errorf("login_attempt.ip が転送見出しに引きずられました: %q（本当は 100.101.1.9 のはず）", got)
	}
	if got := nh.network(vpn).ClientIP; got != "100.101.1.9" {
		t.Errorf("いまの接続元の表示が転送見出しに引きずられました: %q", got)
	}
}

// ---------------------------------------------------------------------------
// 6. 役割の権限を外すと、VPN の接続元からのセッションも、次の要求から断る
//    （利用停止は TestDeactivatedUserFromVPNIsRejected で確認済み。ここでは権限を「狭める」場合を補う）
// ---------------------------------------------------------------------------

func TestPermissionNarrowingReachesVPNSessionImmediately(t *testing.T) {
	nh := newNetHarness(t, nil)
	nh.setup()
	nh.allowVPN("100.64.0.0/10")
	dept := testfixture.Department(t, nh.db, "SALES2", "営業部2", 0)
	empID := testfixture.Employee(t, nh.db, "E200", "営業", "次郎", dept)
	testfixture.User(t, nh.db, "jiro", "営業次郎", empID, "employee")

	admin := nh.login("admin", adminPassword) // 管理者は親機から（二つの別々のセッション）
	vpn := nh.from("100.101.1.9:51000", "192.168.10.20:8765")
	vpn.login("jiro", testfixture.TestPassword)
	mustStatus(t, vpn.do("GET", "/api/departments", nil), http.StatusOK, "権限を外す前（部署の閲覧は一般社員の既定権限）")

	var roles struct {
		Items []struct {
			ID          int64             `json:"id"`
			Code        string            `json:"code"`
			Permissions map[string]string `json:"permissions"`
		} `json:"items"`
	}
	admin.do("GET", "/api/roles", nil).decode(t, &roles)
	changed := false
	for _, r := range roles.Items {
		if r.Code != "employee" {
			continue
		}
		delete(r.Permissions, rbac.PermDepartmentRead)
		mustStatus(t, admin.do("PUT", fmt.Sprintf("/api/roles/%d/permissions", r.ID), map[string]any{"permissions": r.Permissions}),
			http.StatusOK, "一般社員の役割から部署の閲覧を外す")
		changed = true
	}
	if !changed {
		t.Fatal("一般社員の役割が見つかりません")
	}

	// 同じ VPN のセッション・同じ Cookie のまま、次の要求から断る（利用停止のときと同じ、即時反映）
	if r := vpn.do("GET", "/api/departments", nil); r.status != http.StatusForbidden {
		t.Fatalf("役割から権限を外したのに、同じ VPN のセッションから見えます（次の要求ですぐ反映されるはず）: %d %s", r.status, r.body)
	}
}

// ---------------------------------------------------------------------------
// 5. セッション Cookie の Path・平文 HTTP での Secure 無し・ログアウトでの失効
//    （HttpOnly・SameSite は server_test.go の TestSessionCookieIsHttpOnly で確認済み）
// ---------------------------------------------------------------------------

func TestSessionCookiePathAndNoSecureOverPlainHTTP(t *testing.T) {
	h := newHarness(t)
	h.setup()

	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	hc := &http.Client{Jar: jar}
	c := &client{t: t, ts: h.ts, http: hc}
	c.do("GET", "/api/bootstrap", nil) // CSRF Cookie を受け取る

	doRaw := func(method, path string) *http.Response {
		t.Helper()
		req, err := http.NewRequest(method, h.ts.URL+path, bytes.NewReader(mustJSON(t, map[string]any{"login_id": "admin", "password": adminPassword})))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", h.ts.URL)
		for _, ck := range jar.Cookies(req.URL) {
			if ck.Name == httpx.CSRFCookieName {
				req.Header.Set(httpx.CSRFHeaderName, ck.Value)
			}
		}
		resp, err := hc.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}

	loginResp := doRaw("POST", "/api/auth/login")
	defer func() { _ = loginResp.Body.Close() }()
	if loginResp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(loginResp.Body)
		t.Fatalf("ログインに失敗しました: %d %s", loginResp.StatusCode, body)
	}

	found := false
	for _, ck := range loginResp.Cookies() {
		if ck.Name != branding.SessionCookieName {
			continue
		}
		found = true
		if ck.Path != "/" {
			t.Errorf("セッション Cookie の Path が %q です（/ のはず。一部の画面でしか送られなくなります）", ck.Path)
		}
		if ck.Secure {
			t.Error("平文 HTTP の運用なのに、セッション Cookie に Secure が付いています（ブラウザが Cookie を送らなくなり、ログインが壊れます）")
		}
		if !ck.HttpOnly {
			t.Error("セッション Cookie が HttpOnly ではありません")
		}
	}
	if !found {
		t.Fatal("セッション Cookie が発行されていません")
	}

	// ログアウトすると、同じ名前の Cookie を失効させる応答が来る（MaxAge < 0）
	logoutReq, err := http.NewRequest("POST", h.ts.URL+"/api/auth/logout", nil)
	if err != nil {
		t.Fatal(err)
	}
	logoutReq.Header.Set("Origin", h.ts.URL)
	for _, ck := range jar.Cookies(logoutReq.URL) {
		if ck.Name == httpx.CSRFCookieName {
			logoutReq.Header.Set(httpx.CSRFHeaderName, ck.Value)
		}
	}
	logoutResp, err := hc.Do(logoutReq)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = logoutResp.Body.Close() }()
	cleared := false
	for _, ck := range logoutResp.Cookies() {
		if ck.Name == branding.SessionCookieName {
			cleared = true
			if ck.MaxAge >= 0 {
				t.Errorf("ログアウトの応答が、セッション Cookie を失効させていません（MaxAge=%d）", ck.MaxAge)
			}
		}
	}
	if !cleared {
		t.Error("ログアウトの応答に、セッション Cookie の失効がありません")
	}
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// ---------------------------------------------------------------------------
// 2. セッションが無くても使える経路の一覧と、それぞれの動き
//    （routes.go の public な経路と、GET / の静的配信のすべて）
// ---------------------------------------------------------------------------

func TestEndpointsReachableWithoutSession(t *testing.T) {
	h := newHarness(t)
	h.setup()
	c := h.newClient() // 未ログイン（CSRF Cookie だけを受け取った状態）

	if r := c.do("GET", "/api/branding", nil); r.status != http.StatusOK {
		t.Errorf("/api/branding（製品名だけ・業務データを含まない）が未ログインで使えません: %d", r.status)
	} else if strings.Contains(string(r.body), "テスト株式会社") {
		t.Error("/api/branding に会社名（業務データ）が含まれています")
	}

	var boot struct {
		Authenticated bool `json:"authenticated"`
	}
	if r := c.do("GET", "/api/bootstrap", nil); r.status != http.StatusOK {
		t.Errorf("/api/bootstrap が未ログインで使えません: %d", r.status)
	} else {
		r.decode(t, &boot)
		if boot.Authenticated {
			t.Error("未ログインなのに /api/bootstrap が authenticated=true を返しました")
		}
	}

	if r := c.do("POST", "/api/setup", map[string]any{}); r.status != http.StatusForbidden {
		t.Errorf("初期設定は済んでいるのに /api/setup が %d でした（403 のはず。第三者による初期管理者の先取りを防ぐ）", r.status)
	}

	if r := c.do("POST", "/api/auth/login", map[string]any{"login_id": "no-such-user", "password": "wrong-password"}); r.status != http.StatusUnauthorized {
		t.Errorf("存在しないログイン ID でのログインが %d でした（401 のはず）", r.status)
	}

	if r := c.do("POST", "/api/auth/logout", nil); r.status != http.StatusOK {
		t.Errorf("未ログインでのログアウトが %d でした（何もせず 200 のはず）", r.status)
	}

	// 広告は廃止した。前の広告の経路は残っていない
	for _, p := range []string{"/api/ads/slot", "/api/ads/status"} {
		if r := c.do("GET", p, nil); r.status != http.StatusNotFound {
			t.Errorf("廃止した広告の経路 %s が %d でした（404 のはず）", p, r.status)
		}
	}

	// ログインが要る経路の代表として 1 つ確認する（すべての経路は TestPermissionMatrix・
	// server.validateRoutes の起動時チェックで、権限宣言の無い経路が無いことまで保証している）
	if r := c.do("GET", "/api/me", nil); r.status != http.StatusUnauthorized {
		t.Errorf("ログイン必須の /api/me が、未ログインで %d でした", r.status)
	}

	// 画面（SPA）の入り口はログイン不要で読めるが、業務データを含まない静的ファイルだけ
	resp, err := http.Get(h.ts.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK || !strings.Contains(resp.Header.Get("Content-Type"), "text/html") {
		t.Errorf("画面の入り口: %d %s", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	if strings.Contains(string(body), "テスト株式会社") {
		t.Error("画面の入り口（index.html）に会社名（業務データ）が含まれています")
	}
}

// ---------------------------------------------------------------------------
// 7. 断った接続の記録に、クエリ文字列や見出しの値が残らない
// ---------------------------------------------------------------------------

func TestRejectLogExcludesQueryStrings(t *testing.T) {
	nh := newNetHarness(t, nil)
	nh.setup()
	admin := nh.login("admin", adminPassword)
	outsider := nh.from("203.0.113.44:40000", "192.168.10.20:8765")

	outsider.do("GET", "/api/bootstrap?password=hunter2&token=SECRET-TOKEN-VALUE", nil)

	res := admin.do("GET", "/api/network", nil)
	mustStatus(t, res, http.StatusOK, "接続設定を読む")
	if strings.Contains(string(res.body), "hunter2") || strings.Contains(string(res.body), "SECRET-TOKEN-VALUE") {
		t.Fatalf("「最近断った接続」に、クエリ文字列（パスワードらしき値）が残っています: %s", res.body)
	}

	var out struct {
		RecentRejections []struct {
			IP   string `json:"ip"`
			Path string `json:"path"`
		} `json:"recent_rejections"`
	}
	res.decode(t, &out)
	found := false
	for _, rj := range out.RecentRejections {
		if rj.IP != "203.0.113.44" {
			continue
		}
		found = true
		if strings.ContainsAny(rj.Path, "?") || strings.Contains(rj.Path, "password") || strings.Contains(rj.Path, "hunter2") {
			t.Errorf("記録されたパスにクエリ文字列が含まれています: %q", rj.Path)
		}
		if rj.Path != "/api/bootstrap" {
			t.Errorf("記録されたパス: %q（/api/bootstrap のはず）", rj.Path)
		}
	}
	if !found {
		t.Fatal("この接続元の断った記録が見つかりません")
	}
}
