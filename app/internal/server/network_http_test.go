package server_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"gyomu/app/internal/approval"
	"gyomu/app/internal/attach"
	"gyomu/app/internal/auth"
	"gyomu/app/internal/backup"
	"gyomu/app/internal/branding"
	"gyomu/app/internal/config"
	"gyomu/app/internal/httpx"
	"gyomu/app/internal/netguard"
	"gyomu/app/internal/server"
	"gyomu/app/internal/testfixture"
	"gyomu/app/internal/winenv"
)

// 社外・別拠点から VPN 経由で使うときの入口（接続元・開くときの名前）と、ログイン・権限・CSRF の確かめを、HTTP の要求で確かめる。
//
// 別の端末・VPN からの本物の接続は、この PC だけでは作れない。テストのサーバーは
// この PC の 127.0.0.1 で待ち受け、前に置いたテスト用の差し替えで、接続元（RemoteAddr）を社内 LAN・VPN・社外の
// アドレスに書き換える。本物のサーバーは、接続元を TCP の接続からだけ決める（見出しは読まない。netguard.RemoteIP）。

const testRemoteHeader = "X-Test-Remote-Addr"

// fakeOSEnv は、Windows ファイアウォールの操作を記録するだけの差し替え（この PC の設定は変えない）。
type fakeOSEnv struct {
	mu       sync.Mutex
	exists   bool
	elevated bool
	remote   []string // 規則にいま入っている受け付ける接続元（nil は Windows から読めない）
	ensured  []winenv.FirewallSpec
	removed  int
}

func (f *fakeOSEnv) Platform() string { return "windows" }
func (f *fakeOSEnv) Supported() bool  { return true }
func (f *fakeOSEnv) IsElevated() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.elevated
}
func (f *fakeOSEnv) AutostartStatus(_ context.Context, name string) (winenv.AutostartInfo, error) {
	return winenv.AutostartInfo{Name: name}, nil
}
func (f *fakeOSEnv) EnableAutostart(context.Context, string, string) error { return nil }
func (f *fakeOSEnv) DisableAutostart(context.Context, string) error        { return nil }
func (f *fakeOSEnv) FirewallRuleExists(context.Context, string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.exists, nil
}
func (f *fakeOSEnv) EnsureFirewallRule(_ context.Context, spec winenv.FirewallSpec) (winenv.FirewallResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ensured = append(f.ensured, spec)
	res := winenv.FirewallResult{RuleName: spec.Name, RemoteIPs: winenv.RemoteIPValue(spec.VPNRanges)}
	if f.exists {
		res.ManualCommand = winenv.FirewallUpdateCommand(spec)
	} else {
		res.ManualCommand = winenv.FirewallCommand(spec)
	}
	if f.elevated {
		res.Applied, res.Updated, f.exists = true, f.exists, true
		f.remote = winenv.FirewallRemoteIPs(spec.VPNRanges)
	}
	return res, nil
}
func (f *fakeOSEnv) FirewallRuleRemoteIPs(context.Context, string) ([][]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.exists || f.remote == nil {
		return nil, nil
	}
	return [][]string{append([]string(nil), f.remote...)}, nil
}

// setRemote は、管理者が画面のコマンドを「管理者として実行」して、規則を直したときを模す。
func (f *fakeOSEnv) setRemote(list ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.remote = list
}
func (f *fakeOSEnv) RemoveFirewallRule(_ context.Context, name string) (winenv.FirewallResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	res := winenv.FirewallResult{RuleName: name, ManualCommand: winenv.FirewallRemoveCommand(name)}
	if f.elevated && f.exists {
		f.exists = false
		f.remote = nil
		f.removed++
		res.Applied, res.Removed = true, true
	}
	return res, nil
}
func (f *fakeOSEnv) set(exists, elevated bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.exists, f.elevated = exists, elevated
}
func (f *fakeOSEnv) specs() []winenv.FirewallSpec {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]winenv.FirewallSpec(nil), f.ensured...)
}

type netHarness struct {
	*harness
	os *fakeOSEnv
}

// newNetHarness は、社内 LAN が 192.168.10.0/24（親機は 192.168.10.20・名前は OFFICE-PC）で、
// 社内 LAN へ公開して動いている親機を模したサーバーを作る。
func newNetHarness(t *testing.T, adjust func(*server.Options)) *netHarness {
	t.Helper()
	db := testfixture.NewDB(t)
	cfg := config.Default()
	cfg.Storage.DataDir = t.TempDir()
	cfg.Storage.BackupDir = t.TempDir()
	cfg.Brand = branding.Defaults()
	cfg.Network.Expose = config.ExposeLAN
	attachDir := filepath.Join(cfg.Storage.DataDir, "data", "attachments")
	if err := os.MkdirAll(attachDir, 0o700); err != nil {
		t.Fatal(err)
	}
	guard, err := netguard.New(netguard.Options{
		RestrictToLocalSubnet: true,
		Networks: func() ([]netguard.LocalNet, error) {
			p := netip.MustParsePrefix("192.168.10.20/24")
			return []netguard.LocalNet{{Interface: "イーサネット", Index: 12, Addr: p.Addr(), Prefix: p.Masked()}}, nil
		},
		Hostnames: func() []string { return []string{"OFFICE-PC"} },
		Log:       func(string, ...any) {},
	})
	if err != nil {
		t.Fatal(err)
	}
	fake := &fakeOSEnv{elevated: true}
	sessions := auth.NewSessionManager(db, time.Hour)
	opts := server.Options{
		DB:       db,
		Config:   cfg,
		Auth:     auth.NewAuthenticator(db, sessions, auth.LoginPolicy{MaxFailures: 5, Lockout: time.Minute}),
		Approval: approval.NewEngine(db),
		Backup: backup.NewManager(backup.Options{
			DB: db, DataDir: cfg.Storage.DataDir, DatabasePath: db.Path(), AttachmentDir: attachDir,
			BackupDir: cfg.Storage.BackupDir, AppVersion: "test",
		}),
		Attach: attach.NewManager(attach.Options{
			DB: db, Dir: attachDir, MaxBytes: cfg.AttachmentMaxBytes(), AllowedExt: cfg.Storage.AttachmentAllowedExt,
		}),
		Guard:   guard,
		OSEnv:   fake,
		Version: "test",
	}
	if adjust != nil {
		adjust(&opts)
	}
	srv, err := server.New(opts)
	if err != nil {
		t.Fatalf("サーバーを組み立てられません: %v", err)
	}
	handler := srv.Handler()
	// テストのときだけ: 接続元を書き換える（本物のサーバーは、この見出しを読まない）
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if a := r.Header.Get(testRemoteHeader); a != "" {
			r.RemoteAddr = a
			r.Header.Del(testRemoteHeader)
		}
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(ts.Close)
	return &netHarness{harness: &harness{t: t, ts: ts, db: db, engine: approval.NewEngine(db)}, os: fake}
}

// netClient は、決めた接続元（VPN・社内 LAN など）から、決めた名前（Host）で開いた画面と同じ要求を送る。
type netClient struct {
	t      *testing.T
	ts     *httptest.Server
	http   *http.Client
	remote string
	host   string
}

func (nh *netHarness) from(remote, host string) *netClient {
	jar, err := cookiejar.New(nil)
	if err != nil {
		nh.t.Fatal(err)
	}
	return &netClient{t: nh.t, ts: nh.ts, http: &http.Client{Jar: jar}, remote: remote, host: host}
}

type reqOpt struct {
	origin string // 空なら http://<開いた名前>
	noCSRF bool
}

func (c *netClient) send(method, path string, body any, opt reqOpt) (response, http.Header) {
	c.t.Helper()
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			c.t.Fatal(err)
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, c.ts.URL+path, reader)
	if err != nil {
		c.t.Fatal(err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	host := c.host
	if host == "" {
		host = strings.TrimPrefix(c.ts.URL, "http://")
	}
	req.Host = host
	if c.remote != "" {
		req.Header.Set(testRemoteHeader, c.remote)
	}
	origin := opt.origin
	if origin == "" {
		origin = "http://" + host
	}
	req.Header.Set("Origin", origin)
	if !opt.noCSRF {
		// http.Client は、Host を決めた要求の Cookie を、その名前（req.Host）で控える（ブラウザと同じ）
		for _, ck := range c.http.Jar.Cookies(c.cookieURL()) {
			if ck.Name == httpx.CSRFCookieName {
				req.Header.Set(httpx.CSRFHeaderName, ck.Value)
			}
		}
	}
	resp, err := c.http.Do(req)
	if err != nil {
		c.t.Fatalf("要求に失敗しました (%s %s): %v", method, path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(resp.Body)
	return response{status: resp.StatusCode, body: raw}, resp.Header
}

// cookieURL は、この利用者の Cookie を控えてある場所（開いた名前。決めていなければテストのサーバーのアドレス）。
func (c *netClient) cookieURL() *url.URL {
	u, err := url.Parse(c.ts.URL)
	if err != nil {
		c.t.Fatal(err)
	}
	if c.host != "" {
		u.Host = c.host
	}
	return u
}

func (c *netClient) do(method, path string, body any) response {
	c.t.Helper()
	res, _ := c.send(method, path, body, reqOpt{})
	return res
}

// login は CSRF の Cookie を受け取ってからログインする。
func (c *netClient) login(loginID, password string) {
	c.t.Helper()
	boot, hdr := c.send("GET", "/api/bootstrap", nil, reqOpt{})
	if res := c.do("POST", "/api/auth/login", map[string]any{"login_id": loginID, "password": password}); res.status != http.StatusOK {
		c.t.Fatalf("%s のログイン（接続元 %s）: %d %s\n起動時の状態: %d Set-Cookie=%q\nCookie の控え: %v",
			loginID, c.remote, res.status, res.errorMessage(), boot.status, hdr.Values("Set-Cookie"), c.http.Jar.Cookies(c.cookieURL()))
	}
}

type doer interface {
	do(method, path string, body any) response
}

type netInfo struct {
	Expose          string `json:"expose"`
	ExposeSaved     string `json:"expose_saved"`
	ExposeSource    string `json:"expose_source"`
	LANOffNow       bool   `json:"lan_off_now"`
	RestartRequired bool   `json:"restart_required"`
	ClientIP        string `json:"client_ip"`
	ClientKind      string `json:"client_kind"`
	VPNSources      []struct {
		CIDR        string `json:"cidr"`
		Label       string `json:"label"`
		OverlapsLAN bool   `json:"overlaps_lan"`
	} `json:"vpn_sources"`
	VPNSourcesRev int `json:"vpn_sources_rev"`
	AllowedHosts  []struct {
		Name  string `json:"name"`
		Label string `json:"label"`
	} `json:"allowed_hosts"`
	AllowedHostsRev  int `json:"allowed_hosts_rev"`
	RecentRejections []struct {
		IP     string `json:"ip"`
		Reason string `json:"reason"`
		Count  int    `json:"count"`
	} `json:"recent_rejections"`
	FirewallConfigured    bool   `json:"firewall_configured"`
	FirewallRemoteIPs     string `json:"firewall_remote_ips"`
	FirewallRemoteApplied string `json:"firewall_remote_applied"`
	FirewallRemoteRead    bool   `json:"firewall_remote_read"`
	FirewallNeedsUpdate   bool   `json:"firewall_needs_update"`
}

func (nh *netHarness) network(c doer) netInfo {
	nh.t.Helper()
	res := c.do("GET", "/api/network", nil)
	if res.status != http.StatusOK {
		nh.t.Fatalf("接続設定を読めません: %d %s", res.status, res.errorMessage())
	}
	var info netInfo
	res.decode(nh.t, &info)
	return info
}

// allowVPN は、管理者（この親機から）が VPN の接続元の範囲を登録する。
func (nh *netHarness) allowVPN(cidrs ...string) {
	nh.t.Helper()
	admin := nh.login("admin", adminPassword)
	items := []map[string]string{}
	for _, c := range cidrs {
		items = append(items, map[string]string{"cidr": c, "label": "VPN"})
	}
	res := admin.do("PUT", "/api/network/vpn-sources", map[string]any{"rev": nh.network(admin).VPNSourcesRev, "items": items})
	if res.status != http.StatusOK {
		nh.t.Fatalf("VPN の接続元を登録できません: %d %s", res.status, res.errorMessage())
	}
}

// errorFields（項目ごとの誤り）は schedule_repeat_http_test.go のものを使う。

func auditSummaries(t *testing.T, h *harness, action string) string {
	t.Helper()
	rows, err := h.db.Read().QueryContext(context.Background(), `SELECT summary FROM audit_log WHERE action = ?`, action)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var all []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		all = append(all, s)
	}
	return strings.Join(all, "\n")
}

// VPN の範囲からの接続は、管理者が許可するまで断る。許可しても、ログインは要る。外すと、すぐに断る。
func TestVPNClientIsAllowedOnlyAfterTheAdminAllowsTheRange(t *testing.T) {
	nh := newNetHarness(t, nil)
	nh.setup()
	admin := nh.login("admin", adminPassword) // この親機（127.0.0.1）から
	vpn := nh.from("100.101.1.2:50002", "192.168.10.20:8765")

	// 許可する前: 画面は何をすればよいかを書いたページ（防御の見出しつき）、API は JSON
	res, hdr := vpn.send("GET", "/", nil, reqOpt{})
	if res.status != http.StatusForbidden || !strings.HasPrefix(hdr.Get("Content-Type"), "text/html") ||
		!strings.Contains(string(res.body), "この端末からは使えない設定です") || !strings.Contains(string(res.body), "100.101.1.2") {
		t.Fatalf("許可していない VPN の接続元への画面: %d %s", res.status, res.body)
	}
	if hdr.Get("Content-Security-Policy") == "" {
		t.Error("案内の画面に防御の見出しがありません")
	}
	if r := vpn.do("GET", "/api/bootstrap", nil); r.status != http.StatusForbidden || errorCode(t, r) != netguard.CodeOutside {
		t.Fatalf("許可していない VPN の接続元への API: %d %s", r.status, r.body)
	}

	// 管理者が「VPN の接続元」に登録する（すぐに効く。再起動はいらない）
	info := nh.network(admin)
	if info.ClientKind != "loopback" {
		t.Errorf("親機自身の接続元の種類: %q", info.ClientKind)
	}
	res = admin.do("PUT", "/api/network/vpn-sources", map[string]any{
		"rev": info.VPNSourcesRev, "items": []map[string]string{{"cidr": "100.64.0.0/10", "label": "Tailscale"}},
	})
	mustStatus(t, res, http.StatusOK, "VPN の接続元の登録")

	// 許可した範囲からでも、ログインしないと使えない
	var boot struct {
		Authenticated bool `json:"authenticated"`
	}
	vpn.do("GET", "/api/bootstrap", nil).decode(t, &boot)
	if boot.Authenticated {
		t.Fatal("ログインしていない VPN の利用者が、ログイン済みになりました")
	}
	mustStatus(t, vpn.do("GET", "/api/me", nil), http.StatusUnauthorized, "ログインしていない VPN の利用者")

	// 同じ接続元（VPN の中継・NAT）でのほかの人の失敗で、ほかの人はロックされない（ロックはアカウントごと）
	for i := 0; i < 25; i++ {
		vpn.do("POST", "/api/auth/login", map[string]any{"login_id": fmt.Sprintf("nobody-%d", i%5), "password": "wrong-password-1"})
	}
	vpn.login("admin", adminPassword)
	mustStatus(t, vpn.do("GET", "/api/me", nil), http.StatusOK, "ログインした VPN の利用者")
	if got := nh.network(vpn); got.ClientKind != "vpn" || got.ClientIP != "100.101.1.2" {
		t.Errorf("VPN の利用者の接続元: %s（%s）", got.ClientIP, got.ClientKind)
	}
	if s := auditSummaries(t, nh.harness, "network_update"); !strings.Contains(s, "VPN の接続元の範囲を変更しました（追加 1 件") {
		t.Errorf("操作履歴に残っていません: %s", s)
	}

	// 範囲を外すと、ログイン中の人も、次の要求から断る
	res = admin.do("PUT", "/api/network/vpn-sources", map[string]any{"rev": nh.network(admin).VPNSourcesRev, "items": []map[string]string{}})
	mustStatus(t, res, http.StatusOK, "VPN の接続元を外す")
	if r := vpn.do("GET", "/api/me", nil); r.status != http.StatusForbidden || errorCode(t, r) != netguard.CodeOutside {
		t.Fatalf("外した範囲から使えます: %d", r.status)
	}
	// 断った接続は「最近断った接続」に、接続元・理由つきで出る
	found := false
	for _, rj := range nh.network(admin).RecentRejections {
		if rj.IP == "100.101.1.2" && rj.Reason == netguard.ReasonOutside && rj.Count >= 2 {
			found = true
		}
	}
	if !found {
		t.Error("最近断った接続に、VPN の接続元がありません")
	}
}

// VPN の利用者にも、CSRF の確かめと、同じ画面からの要求（Origin）の確かめはそのまま効く。
func TestVPNClientStillNeedsCSRFAndSameOrigin(t *testing.T) {
	nh := newNetHarness(t, nil)
	nh.setup()
	nh.allowVPN("100.64.0.0/10")
	vpn := nh.from("100.101.1.2:50002", "192.168.10.20:8765")
	vpn.login("admin", adminPassword)

	body := map[string]any{"code": "VPN1", "name": "VPN の部署"}
	if r, _ := vpn.send("POST", "/api/departments", body, reqOpt{noCSRF: true}); r.status != http.StatusForbidden {
		t.Fatalf("CSRF の合言葉なしで登録できました: %d", r.status)
	}
	if r, _ := vpn.send("POST", "/api/departments", body, reqOpt{origin: "http://evil.example.com"}); r.status != http.StatusForbidden || errorCode(t, r) != "csrf_origin" {
		t.Fatalf("別のサイトからの要求で登録できました: %d %s", r.status, r.body)
	}
	if r := vpn.do("POST", "/api/departments", body); r.status != http.StatusCreated && r.status != http.StatusOK {
		t.Fatalf("正しい画面からの登録: %d %s", r.status, r.errorMessage())
	}
}

// 利用停止にした人は、VPN からもすぐに使えなくなる（セッションを取り消し、ログインもできない）。
func TestDeactivatedUserFromVPNIsRejected(t *testing.T) {
	nh := newNetHarness(t, nil)
	nh.setup()
	nh.allowVPN("100.64.0.0/10")
	dept := testfixture.Department(t, nh.db, "SALES", "営業部", 0)
	empID := testfixture.Employee(t, nh.db, "E100", "営業", "花子", dept)
	userID := testfixture.User(t, nh.db, "hanako", "営業花子", empID, "employee")

	vpn := nh.from("100.101.1.2:50002", "192.168.10.20:8765")
	vpn.login("hanako", testfixture.TestPassword)
	mustStatus(t, vpn.do("GET", "/api/me", nil), http.StatusOK, "利用停止の前")

	admin := nh.login("admin", adminPassword)
	var list struct {
		Items []struct {
			ID      int64 `json:"id"`
			Version int   `json:"version"`
		} `json:"items"`
	}
	admin.do("GET", "/api/users", nil).decode(t, &list)
	version := 0
	for _, u := range list.Items {
		if u.ID == userID {
			version = u.Version
		}
	}
	res := admin.do("PATCH", fmt.Sprintf("/api/users/%d", userID), map[string]any{
		"display_name": "営業花子", "employee_id": empID, "is_active": false, "roles": []string{"employee"}, "version": version,
	})
	mustStatus(t, res, http.StatusOK, "利用停止")

	if r := vpn.do("GET", "/api/me", nil); r.status != http.StatusUnauthorized && r.status != http.StatusForbidden {
		t.Fatalf("利用停止にした人が VPN から使えます: %d", r.status)
	}
	r := vpn.do("POST", "/api/auth/login", map[string]any{"login_id": "hanako", "password": testfixture.TestPassword})
	if r.status != http.StatusForbidden || errorCode(t, r) != "user_inactive" {
		t.Fatalf("利用停止にした人が VPN からログインできます: %d %s", r.status, r.body)
	}
}

// 登録していない名前（Host）での要求は 421 で断る（DNS リバインディング対策）。IP・親機の名前はそのまま使え、名前は画面から登録できる。
func TestHostAllowlistOverHTTP(t *testing.T) {
	nh := newNetHarness(t, nil)
	nh.setup()
	admin := nh.login("admin", adminPassword)

	byName := nh.from("192.168.10.55:50003", "office-vpn.example.jp:8765")
	res, hdr := byName.send("GET", "/", nil, reqOpt{})
	if res.status != http.StatusMisdirectedRequest || !strings.HasPrefix(hdr.Get("Content-Type"), "text/html") ||
		!strings.Contains(string(res.body), "この名前では開けません") {
		t.Fatalf("登録していない名前の画面: %d %s", res.status, res.body)
	}
	if r := byName.do("GET", "/api/bootstrap", nil); r.status != http.StatusMisdirectedRequest || errorCode(t, r) != netguard.CodeUnknownHost {
		t.Fatalf("登録していない名前の API: %d %s", r.status, r.body)
	}
	for _, host := range []string{"192.168.10.20:8765", "OFFICE-PC:8765", "office-pc.local:8765"} {
		if r := nh.from("192.168.10.55:50003", host).do("GET", "/api/bootstrap", nil); r.status != http.StatusOK {
			t.Errorf("%s で開けません: %d", host, r.status)
		}
	}

	rev := nh.network(admin).AllowedHostsRev
	// 親機の名前は登録できない（登録しなくても使える）
	res = admin.do("PUT", "/api/network/allowed-hosts", map[string]any{"rev": rev, "items": []map[string]string{{"name": "office-pc", "label": "親機"}}})
	if res.status != http.StatusUnprocessableEntity || !strings.Contains(errorFields(t, res)["items.0.name"], "親機の名前") {
		t.Fatalf("親機の名前の登録: %d %s", res.status, res.body)
	}
	// 貼り付けたアドレスから名前を取り出して登録する（すぐに効く）
	res = admin.do("PUT", "/api/network/allowed-hosts", map[string]any{"rev": rev, "items": []map[string]string{{"name": "http://Office-VPN.example.jp:8765/", "label": "VPN の名前"}}})
	mustStatus(t, res, http.StatusOK, "名前の登録")
	mustStatus(t, byName.do("GET", "/api/bootstrap", nil), http.StatusOK, "登録した名前で開く")
	// 読んだあとに、ほかの管理者が変えていたら、上書きしない
	res = admin.do("PUT", "/api/network/allowed-hosts", map[string]any{"rev": rev, "items": []map[string]string{}})
	if res.status != http.StatusConflict {
		t.Fatalf("古い版で上書きできました: %d", res.status)
	}
	if got := nh.network(admin).AllowedHosts; len(got) != 1 || got[0].Name != "office-vpn.example.jp" {
		t.Fatalf("登録した名前: %+v", got)
	}
	if s := auditSummaries(t, nh.harness, "network_update"); !strings.Contains(s, "使ってよい名前を変更しました（追加 1 件") {
		t.Errorf("操作履歴に残っていません: %s", s)
	}
}

// 範囲の決まりは画面からの保存でも効き、接続設定を変える権限の無い人は変えられない。
func TestVPNSourceRulesOverHTTP(t *testing.T) {
	nh := newNetHarness(t, nil)
	nh.setup()
	admin := nh.login("admin", adminPassword)
	rev := nh.network(admin).VPNSourcesRev

	res := admin.do("PUT", "/api/network/vpn-sources", map[string]any{"rev": rev, "items": []map[string]string{
		{"cidr": "0.0.0.0/0", "label": "全部"}, {"cidr": "8.8.8.8", "label": "外"},
		{"cidr": "100.64.0.0/10", "label": ""}, {"cidr": "10.0.0.0/8", "label": "広い"},
	}})
	f := errorFields(t, res)
	if res.status != http.StatusUnprocessableEntity || !strings.Contains(f["items.0.cidr"], "/0") ||
		!strings.Contains(f["items.1.cidr"], "インターネット上") || !strings.Contains(f["items.2.label"], "名前を入れて") ||
		!strings.Contains(f["items.3.cidr"], "広すぎ") {
		t.Fatalf("範囲の決まり: %d %v", res.status, f)
	}
	if got := nh.network(admin).VPNSources; len(got) != 0 {
		t.Fatalf("誤りがあるのに保存しました: %+v", got)
	}

	dept := testfixture.Department(t, nh.db, "SALES", "営業部", 0)
	emp := nh.userWithRole("employee1", "employee", dept)
	mustStatus(t, emp.do("PUT", "/api/network/vpn-sources", map[string]any{"rev": rev, "items": []map[string]string{{"cidr": "100.64.0.0/10", "label": "x"}}}),
		http.StatusForbidden, "社員が VPN の接続元を変える")

	// 社内 LAN と重なる範囲は、重なると示す（重なる部分は、登録しなくても受け付けている）
	res = admin.do("PUT", "/api/network/vpn-sources", map[string]any{"rev": rev, "items": []map[string]string{{"cidr": "192.168.10.192/27", "label": "LAN の中のアドレスを配る VPN"}}})
	mustStatus(t, res, http.StatusOK, "重なる範囲の登録")
	if got := nh.network(admin).VPNSources; len(got) != 1 || !got[0].OverlapsLAN {
		t.Fatalf("重なりを示しません: %+v", got)
	}
}

// 管理者が作った人・パスワードを再設定した人は、パスワードを変えるまで、ほかの操作ができない（画面だけでなく、サーバーが断る）。
func TestMustChangePasswordIsEnforcedByTheServer(t *testing.T) {
	h := newHarness(t)
	h.setup()
	admin := h.login("admin", adminPassword)
	res := admin.do("POST", "/api/users", map[string]any{
		"login_id": "newuser", "display_name": "新規", "password": "first-password-1", "roles": []string{"employee"},
	})
	if res.status != http.StatusCreated && res.status != http.StatusOK {
		t.Fatalf("ユーザーを作れません: %d %s", res.status, res.errorMessage())
	}

	u := h.newClient()
	res = u.do("POST", "/api/auth/login", map[string]any{"login_id": "newuser", "password": "first-password-1"})
	var lr struct {
		MustChange bool `json:"must_change_password"`
	}
	res.decode(t, &lr)
	if res.status != http.StatusOK || !lr.MustChange {
		t.Fatalf("最初のログイン: %d must_change=%v", res.status, lr.MustChange)
	}
	for _, call := range []struct {
		method, path string
		body         any
	}{
		{"GET", "/api/me", nil},
		{"GET", "/api/dashboard", nil},
		{"GET", "/api/me/shortcuts", nil},
		{"POST", "/api/departments", map[string]any{"code": "X", "name": "x"}},
	} {
		if r := u.do(call.method, call.path, call.body); r.status != http.StatusForbidden || errorCode(t, r) != "password_change_required" {
			t.Errorf("パスワードを変える前に %s %s を使えました: %d %s", call.method, call.path, r.status, r.body)
		}
	}
	var boot struct {
		Authenticated bool              `json:"authenticated"`
		MustChange    bool              `json:"must_change_password"`
		Permissions   map[string]string `json:"permissions"`
		User          struct {
			MustChange bool `json:"must_change_password"`
		} `json:"user"`
	}
	u.do("GET", "/api/bootstrap", nil).decode(t, &boot)
	if !boot.Authenticated || !boot.MustChange || !boot.User.MustChange || len(boot.Permissions) != 0 {
		t.Fatalf("パスワードの変更を求められている間の起動時の状態: %+v", boot)
	}

	// パスワードの変更はできる。変えるとログアウトされ、新しいパスワードで使える
	mustStatus(t, u.do("POST", "/api/me/password", map[string]any{"current_password": "first-password-1", "new_password": "second-password-2"}),
		http.StatusOK, "パスワードの変更")
	u2 := h.login("newuser", "second-password-2")
	mustStatus(t, u2.do("GET", "/api/me", nil), http.StatusOK, "変えたあと")

	// 管理者が再設定すると、また変更を求める。変える前でもログアウトはできる
	var users struct {
		Items []struct {
			ID      int64  `json:"id"`
			LoginID string `json:"login_id"`
		} `json:"items"`
	}
	admin.do("GET", "/api/users", nil).decode(t, &users)
	var id int64
	for _, it := range users.Items {
		if it.LoginID == "newuser" {
			id = it.ID
		}
	}
	mustStatus(t, admin.do("POST", fmt.Sprintf("/api/users/%d/password", id), map[string]any{"new_password": "reset-password-3"}),
		http.StatusOK, "管理者の再設定")
	u3 := h.newClient()
	mustStatus(t, u3.do("POST", "/api/auth/login", map[string]any{"login_id": "newuser", "password": "reset-password-3"}), http.StatusOK, "再設定のあとのログイン")
	if r := u3.do("GET", "/api/me", nil); errorCode(t, r) != "password_change_required" {
		t.Fatalf("再設定のあと、変更を求めません: %d %s", r.status, r.body)
	}
	mustStatus(t, u3.do("POST", "/api/auth/logout", nil), http.StatusOK, "変える前のログアウト")
	mustStatus(t, u3.do("GET", "/api/me", nil), http.StatusUnauthorized, "ログアウトのあと")
}

// 公開を止めたら、再起動を待たずに親機以外からの接続を断り、ファイアウォールの規則も消す。保存した値と、起動し直す必要を返す。
func TestLANSwitchOffAppliesImmediately(t *testing.T) {
	nh := newNetHarness(t, nil)
	nh.setup()
	admin := nh.login("admin", adminPassword)
	lan := nh.from("192.168.10.55:50003", "192.168.10.20:8765")
	mustStatus(t, lan.do("GET", "/api/bootstrap", nil), http.StatusOK, "社内 LAN の子機")

	info := nh.network(admin)
	if info.Expose != "lan" || info.ExposeSaved != "" || info.RestartRequired || info.LANOffNow {
		t.Fatalf("はじめの状態: %+v", info)
	}

	nh.os.set(true, true)
	var off struct {
		LANOffNow       bool `json:"lan_off_now"`
		RestartRequired bool `json:"restart_required"`
		Firewall        *struct {
			Removed bool `json:"removed"`
		} `json:"firewall"`
	}
	admin.do("PATCH", "/api/network", map[string]any{"expose": "localhost"}).decode(t, &off)
	if !off.LANOffNow || !off.RestartRequired || off.Firewall == nil || !off.Firewall.Removed {
		t.Fatalf("公開を止めた応答: %+v", off)
	}
	if r := lan.do("GET", "/api/bootstrap", nil); r.status != http.StatusForbidden || errorCode(t, r) != netguard.CodeOutside {
		t.Fatalf("公開を止めたのに社内 LAN の子機から使えます: %d", r.status)
	}
	mustStatus(t, admin.do("GET", "/api/me", nil), http.StatusOK, "親機自身")
	info = nh.network(admin)
	if info.ExposeSaved != "localhost" || !info.RestartRequired || !info.LANOffNow || info.ExposeSource != config.ExposeFromDefault {
		t.Fatalf("止めたあとの状態: %+v", info)
	}

	// 注意事項の確認なしでは公開できない。確認して戻すと、すぐにまた受け付ける
	mustStatus(t, admin.do("PATCH", "/api/network", map[string]any{"expose": "lan"}), http.StatusUnprocessableEntity, "確認なしの公開")
	mustStatus(t, admin.do("PATCH", "/api/network", map[string]any{"expose": "lan", "acknowledged": true}), http.StatusOK, "公開に戻す")
	mustStatus(t, lan.do("GET", "/api/bootstrap", nil), http.StatusOK, "戻したあとの社内 LAN の子機")

	s := auditSummaries(t, nh.harness, "network_update")
	if !strings.Contains(s, "接続の公開範囲を「この端末のみ」に変更しました") || !strings.Contains(s, "接続の公開範囲を「社内LAN」に変更しました") {
		t.Errorf("操作履歴: %s", s)
	}
}

// 環境変数 GYOMU_EXPOSE で決まっているときは、画面では変えられない（優先順位のいちばん上）。
func TestExposeFixedByEnvironmentCannotBeChanged(t *testing.T) {
	nh := newNetHarness(t, func(o *server.Options) { o.Config.Network.ExposeSource = config.ExposeFromEnv })
	nh.setup()
	admin := nh.login("admin", adminPassword)
	if r := admin.do("PATCH", "/api/network", map[string]any{"expose": "localhost"}); r.status != http.StatusConflict || errorCode(t, r) != "expose_fixed_by_env" {
		t.Fatalf("環境変数で決まった公開範囲を変えられました: %d %s", r.status, r.body)
	}
}

// ファイアウォールの規則は、社内 LAN と許可した範囲・アプリのポートだけ。範囲を変えたら直し、自動でできなければコマンドを返す。
func TestFirewallRuleFollowsAllowedRanges(t *testing.T) {
	nh := newNetHarness(t, nil)
	nh.setup()
	admin := nh.login("admin", adminPassword)
	nh.allowVPN("100.64.0.0/10") // 規則がまだ無いので、ファイアウォールには触れない
	if n := len(nh.os.specs()); n != 0 {
		t.Fatalf("規則が無いのに、ファイアウォールを %d 回操作しました", n)
	}

	var fw struct {
		Applied   bool   `json:"applied"`
		RemoteIPs string `json:"remote_ips"`
	}
	admin.do("POST", "/api/network/firewall", nil).decode(t, &fw)
	if !fw.Applied || fw.RemoteIPs != "LocalSubnet,100.64.0.0/10" {
		t.Fatalf("規則を作った結果: %+v", fw)
	}
	if specs := nh.os.specs(); len(specs) != 1 || specs[0].Port != 8765 || len(specs[0].VPNRanges) != 1 || specs[0].VPNRanges[0] != "100.64.0.0/10" {
		t.Fatalf("規則の中身: %+v", specs)
	}
	info := nh.network(admin)
	if !info.FirewallConfigured || info.FirewallNeedsUpdate || info.FirewallRemoteApplied != "LocalSubnet,100.64.0.0/10" {
		t.Fatalf("規則を作ったあとの状態: %+v", info)
	}

	// 範囲を足すと、規則の受け付ける接続元も直す
	var upd struct {
		Firewall *struct {
			Applied   bool   `json:"applied"`
			Updated   bool   `json:"updated"`
			RemoteIPs string `json:"remote_ips"`
		} `json:"firewall"`
	}
	admin.do("PUT", "/api/network/vpn-sources", map[string]any{"rev": info.VPNSourcesRev, "items": []map[string]string{
		{"cidr": "100.64.0.0/10", "label": "Tailscale"}, {"cidr": "192.168.100.192/27", "label": "本社のルーター"},
	}}).decode(t, &upd)
	if upd.Firewall == nil || !upd.Firewall.Updated || upd.Firewall.RemoteIPs != "LocalSubnet,100.64.0.0/10,192.168.100.192/27" {
		t.Fatalf("範囲を足したときの規則: %+v", upd.Firewall)
	}

	// 管理者の権限で動いていないときは、実行してもらうコマンドを返し、画面は「直す必要がある」と示す
	nh.os.set(true, false)
	var upd2 struct {
		Firewall *struct {
			Applied       bool   `json:"applied"`
			ManualCommand string `json:"manual_command"`
		} `json:"firewall"`
	}
	admin.do("PUT", "/api/network/vpn-sources", map[string]any{"rev": nh.network(admin).VPNSourcesRev, "items": []map[string]string{
		{"cidr": "100.64.0.0/10", "label": "Tailscale"},
	}}).decode(t, &upd2)
	if upd2.Firewall == nil || upd2.Firewall.Applied ||
		!strings.Contains(upd2.Firewall.ManualCommand, "remoteip=LocalSubnet,100.64.0.0/10 profile=private") {
		t.Fatalf("権限が無いときの規則: %+v", upd2.Firewall)
	}
	if info := nh.network(admin); !info.FirewallNeedsUpdate {
		t.Fatal("規則の範囲が古いのに、直す必要を示しません")
	}

	// 管理者が画面のコマンドを「管理者として実行」して直した: Windows から読んだ規則の中身で、直ったと示す（netsh のマスクの書き方）
	nh.os.setRemote("LocalSubnet", "100.64.0.0/255.192.0.0")
	if info := nh.network(admin); info.FirewallNeedsUpdate || !info.FirewallRemoteRead || info.FirewallRemoteApplied != "LocalSubnet,100.64.0.0/10" {
		t.Fatalf("コマンドで直したあとの状態: %+v", info)
	}
	// 導入のときに作った、接続元を絞っていない規則は、直す必要を示す
	nh.os.setRemote("Any")
	if info := nh.network(admin); !info.FirewallNeedsUpdate {
		t.Fatal("接続元を絞っていない規則なのに、直す必要を示しません")
	}
}
