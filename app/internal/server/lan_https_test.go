package server_test

// 社内 LAN の HTTPS: 入口の決まり（社内 LAN からの平文は案内だけ・TLS では Secure の Cookie）と、
// 認証局の公開の証明書の取り出し・作り直し・使うかの保存（管理者だけ・秘密鍵を出さない）を、HTTP の要求で確かめる。

import (
	"archive/zip"
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gyomu/app/internal/audit"
	"gyomu/app/internal/httpx"
	"gyomu/app/internal/lantls"
	"gyomu/app/internal/server"
	"gyomu/app/internal/testfixture"
)

// 試験の封（元の値がそのまま見えない形。ふだんは DPAPI）。
func testSeal(purpose string, plain []byte) (string, error) {
	b := make([]byte, len(plain))
	for i, c := range plain {
		b[i] = c ^ 0x5a
	}
	return "test-sealed:" + purpose + ":" + hex.EncodeToString(b), nil
}

func testOpen(purpose, sealed string) ([]byte, error) {
	rest, ok := strings.CutPrefix(sealed, "test-sealed:"+purpose+":")
	if !ok {
		return nil, errors.New("用途が違います")
	}
	b, err := hex.DecodeString(rest)
	for i := range b {
		b[i] ^= 0x5a
	}
	return b, err
}

// newHTTPSHarness は、社内 LAN へ公開していて、社内 LAN の HTTPS を使っている親機を模す（認証局は試験の置き場・試験の封）。
func newHTTPSHarness(t *testing.T) (*netHarness, *server.LANTLS, server.Options) {
	t.Helper()
	var captured server.Options
	var lt *server.LANTLS
	nh := newNetHarness(t, func(o *server.Options) {
		o.Config.Network.HTTPSEnabled = true
		st := lantls.Store{Dir: filepath.Join(o.Config.Storage.DataDir, lantls.DirName), Seal: testSeal, Open: testOpen}
		ca, _, _, err := st.Ensure("試験の製品", []string{"office-pc"}, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		m := lantls.NewManager(ca, nil)
		if _, err := m.Update([]net.IP{net.ParseIP("192.168.10.20")}, []string{"office-pc"}); err != nil {
			t.Fatal(err)
		}
		lt = &server.LANTLS{Store: st, DisplayName: "試験の製品", Manager: m, Active: true}
		o.LANTLS = lt
		captured = *o
	})
	// 初期設定（この親機〈127.0.0.1〉から。この端末からの平文は、HTTPS を使うときもそのまま）
	nh.setup()
	return nh, lt, captured
}

// 社内 LAN からの平文の要求には、業務の画面・API・ログインを出さず、https の同じ場所を案内するだけ。この端末からの平文は、そのまま使える。
func TestLANHTTPSPlainFromLANGetsOnlyNotice(t *testing.T) {
	nh, _, _ := newHTTPSHarness(t)
	lan := nh.from("192.168.10.30:50000", "192.168.10.20:8765")
	if res := lan.do("GET", "/api/bootstrap", nil); res.status != http.StatusForbidden || !strings.Contains(string(res.body), "https_required") {
		t.Fatalf("社内 LAN からの平文の API: %d %s", res.status, res.body)
	}
	page, hdr := lan.send("GET", "/dashboard?x=1", nil, reqOpt{})
	body := string(page.body)
	if page.status != http.StatusForbidden || !strings.Contains(hdr.Get("Content-Type"), "text/html") ||
		!strings.Contains(body, "https://192.168.10.20:8765/dashboard?x=1") || !strings.Contains(body, "先へ進まずに") {
		t.Fatalf("社内 LAN からの平文の画面: %d %q %s", page.status, hdr.Get("Content-Type"), body)
	}
	for _, bad := range []string{"無視", "続行"} {
		if strings.Contains(body, bad) {
			t.Errorf("案内に「%s」があります（証明書の警告を無視させない）", bad)
		}
	}
	// ログインもさせない（パスワードを平文で送らせない）
	if res := lan.do("POST", "/api/auth/login", map[string]any{"login_id": "admin", "password": adminPassword}); res.status != http.StatusForbidden {
		t.Errorf("社内 LAN から平文でログインできました: %d", res.status)
	}
	// この端末（親機）からの平文は、これまでどおり
	local := nh.from("127.0.0.1:50000", "localhost:8765")
	if res := local.do("GET", "/api/bootstrap", nil); res.status != http.StatusOK {
		t.Errorf("この端末からの平文: %d %s", res.status, res.body)
	}
}

// TLS で届いた要求では、Cookie に Secure を付ける。Origin の確かめは https でも同じように効く。
func TestLANHTTPSCookiesAreSecureOverTLS(t *testing.T) {
	_, lt, opts := newHTTPSHarness(t)
	srv, err := server.New(opts)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewUnstartedServer(srv.Handler())
	// 試験のサーバーは、証明書が空だと自分の試験の証明書を入れる（アドレスで開くと名前の知らせが無く、そちらが使われる）。
	// 親機の認証局で作った証明書を、はっきり入れる（本番の待ち受けは空のまま GetCertificate で読む）
	tcfg := lt.Manager.TLSConfig()
	leaf, err := tcfg.GetCertificate(nil)
	if err != nil {
		t.Fatal(err)
	}
	tcfg.Certificates = []tls.Certificate{*leaf}
	ts.TLS = tcfg
	ts.StartTLS()
	t.Cleanup(ts.Close)
	roots := x509.NewCertPool()
	roots.AddCert(lt.Manager.CA().Cert)
	jar, _ := cookiejar.New(nil)
	c := &http.Client{Jar: jar, Timeout: 10 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots}}}

	boot, err := c.Get(ts.URL + "/api/bootstrap")
	if err != nil {
		t.Fatal(err)
	}
	_ = boot.Body.Close()
	for _, sc := range boot.Header.Values("Set-Cookie") {
		if !strings.Contains(sc, "Secure") {
			t.Errorf("https の Cookie に Secure がありません: %s", sc)
		}
	}
	u, _ := url.Parse(ts.URL)
	var csrf string
	for _, ck := range jar.Cookies(u) {
		if ck.Name == httpx.CSRFCookieName {
			csrf = ck.Value
		}
	}
	login := func(origin string) *http.Response {
		req, _ := http.NewRequest("POST", ts.URL+"/api/auth/login", strings.NewReader(`{"login_id":"admin","password":"`+adminPassword+`"}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", origin)
		req.Header.Set(httpx.CSRFHeaderName, csrf)
		res, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = res.Body.Close()
		return res
	}
	// 別の場所からの要求は、https でも断る
	if res := login("https://evil.example"); res.StatusCode != http.StatusForbidden {
		t.Errorf("別の場所（Origin）からのログインを受け付けました: %d", res.StatusCode)
	}
	res := login(ts.URL)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("https のログイン: %d", res.StatusCode)
	}
	if len(res.Header.Values("Set-Cookie")) == 0 {
		t.Fatal("ログインの Cookie がありません")
	}
	for _, sc := range res.Header.Values("Set-Cookie") {
		if !strings.Contains(sc, "Secure") {
			t.Errorf("https のログインの Cookie に Secure がありません: %s", sc)
		}
	}
}

// 親機の認証局の公開の証明書の取り出し・作り直し・使うかの保存は管理者だけ。答えに秘密鍵は出ない。作り直すと、サーバーの証明書も新しい認証局で作り直す。
func TestLANCAEndpointsAreAdminOnly(t *testing.T) {
	nh, lt, _ := newHTTPSHarness(t)
	admin := nh.login("admin", adminPassword)
	st := admin.do("GET", "/api/network/https", nil)
	var view struct {
		Active bool `json:"active"`
		CA     *struct {
			Fingerprint string `json:"fingerprint_sha256"`
		} `json:"ca"`
		Server *struct {
			DNSNames []string `json:"dns_names"`
		} `json:"server_certificate"`
		URLs []string `json:"https_urls"`
	}
	st.decode(t, &view)
	if st.status != http.StatusOK || !view.Active || view.CA == nil || view.CA.Fingerprint != lt.Manager.CA().Fingerprint() || view.Server == nil {
		t.Fatalf("状態: %d %s", st.status, st.body)
	}
	cer := admin.do("GET", "/api/network/https/ca-certificate", nil)
	if cer.status != http.StatusOK {
		t.Fatalf("公開の証明書: %d %s", cer.status, cer.body)
	}
	cert, err := x509.ParseCertificate(cer.body)
	if err != nil || !cert.IsCA || !cert.PermittedDNSDomainsCritical {
		t.Fatalf("公開の証明書の中身: %v", err)
	}
	sealed, err := os.ReadFile(filepath.Join(lt.Store.Dir, "ca-key.sealed"))
	if err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string][]byte{"状態": st.body, "公開の証明書": cer.body} {
		if bytes.Contains(body, []byte("PRIVATE")) || bytes.Contains(body, sealed) {
			t.Errorf("%sの答えに秘密鍵（の封）が入っています", name)
		}
	}

	dept := testfixture.Department(t, nh.db, "D10", "営業部", 0)
	emp := testfixture.Employee(t, nh.db, "E200", "営業", "次郎", dept)
	testfixture.User(t, nh.db, "jiro", "営業次郎", emp, "employee")
	user := nh.login("jiro", testfixture.TestPassword)
	for _, rq := range []struct {
		method, path string
		body         any
	}{
		{"GET", "/api/network/https/ca-certificate", nil},
		{"POST", "/api/network/https/regenerate-ca", nil},
		{"PUT", "/api/network/https", map[string]any{"enabled": false}},
	} {
		if res := user.do(rq.method, rq.path, rq.body); res.status != http.StatusForbidden {
			t.Errorf("管理者でない人の %s %s: %d", rq.method, rq.path, res.status)
		}
	}

	before := lt.Manager.CA().Fingerprint()
	if res := admin.do("POST", "/api/network/https/regenerate-ca", nil); res.status != http.StatusOK {
		t.Fatalf("作り直し: %d %s", res.status, res.body)
	}
	newCA := lt.Manager.CA()
	if newCA.Fingerprint() == before {
		t.Fatal("作り直しても指紋が変わりません")
	}
	leaf, err := lt.Manager.TLSConfig().GetCertificate(nil)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(newCA.Cert)
	if _, err := leaf.Leaf.Verify(x509.VerifyOptions{DNSName: "office-pc", Roots: pool}); err != nil {
		t.Errorf("サーバーの証明書を、新しい認証局で作り直していません: %v", err)
	}
	if !strings.Contains(auditSummaries(t, nh.harness, audit.ActionNetworkUpdate), "認証局を作り直しました") {
		t.Error("作り直しを操作履歴に残していません")
	}
}

// 使うかの保存は、次の起動から効く（いまの待ち受けは変えない）。値の無い送信は断る。
func TestLANHTTPSSettingIsForNextStart(t *testing.T) {
	nh, _, _ := newHTTPSHarness(t)
	admin := nh.login("admin", adminPassword)
	res := admin.do("PUT", "/api/network/https", map[string]any{"enabled": false})
	var out struct {
		Saved           string `json:"saved"`
		RestartRequired bool   `json:"restart_required"`
	}
	res.decode(t, &out)
	if res.status != http.StatusOK || out.Saved != "false" || !out.RestartRequired {
		t.Fatalf("保存: %d %s", res.status, res.body)
	}
	st := admin.do("GET", "/api/network/https", nil)
	var view struct {
		Saved           string `json:"saved"`
		Active          bool   `json:"active"`
		RestartRequired bool   `json:"restart_required"`
	}
	st.decode(t, &view)
	if view.Saved != "false" || !view.Active || !view.RestartRequired {
		t.Errorf("保存のあとの状態: %s", st.body)
	}
	if res := admin.do("PUT", "/api/network/https", map[string]any{}); res.status != http.StatusBadRequest {
		t.Errorf("値の無い送信: %d", res.status)
	}
	if !strings.Contains(auditSummaries(t, nh.harness, audit.ActionNetworkUpdate), "HTTPS を使わないことにしました") {
		t.Error("保存を操作履歴に残していません")
	}
}

// 全データの書き出しに、認証局の置き場（封をした秘密鍵）は入らない。
func TestExportAllExcludesLANCA(t *testing.T) {
	nh, _, _ := newHTTPSHarness(t)
	admin := nh.login("admin", adminPassword)
	res := admin.do("GET", "/api/export/all", nil)
	if res.status != http.StatusOK {
		t.Fatalf("全データの書き出し: %d %s", res.status, res.body)
	}
	zr, err := zip.NewReader(bytes.NewReader(res.body), int64(len(res.body)))
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range zr.File {
		if strings.Contains(f.Name, lantls.DirName) || strings.Contains(f.Name, "ca-key") {
			t.Errorf("書き出しに %s が入っています", f.Name)
		}
	}
}
