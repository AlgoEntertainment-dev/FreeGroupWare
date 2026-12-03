package lantls

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"errors"
	"io"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"gyomu/app/internal/secretbox"
)

var testNow = time.Date(2026, 9, 15, 3, 0, 0, 0, time.UTC)

func mustCA(t *testing.T, names ...string) *CA {
	t.Helper()
	ca, err := NewCA("試験の製品", names, testNow)
	if err != nil {
		t.Fatal(err)
	}
	return ca
}

func pool(ca *CA) *x509.CertPool {
	p := x509.NewCertPool()
	p.AddCert(ca.Cert)
	return p
}

// 試験の封（元の値がそのまま見えない形。ふだんは DPAPI）。
func fakeSeal(purpose string, plain []byte) (string, error) {
	b := make([]byte, len(plain))
	for i, c := range plain {
		b[i] = c ^ 0x5a
	}
	return "test-sealed:" + purpose + ":" + hex.EncodeToString(b), nil
}

func fakeOpen(purpose, sealed string) ([]byte, error) {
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

// 認証局は、中間の認証局を作れず、使い道はサーバーの認証だけ。名前の制約で、社内 LAN・VPN のアドレスと社内の名前にだけ証明書を出せる。
func TestCAIsConstrained(t *testing.T) {
	ca := mustCA(t, "OYAKI-PC", "oyaki.example-vpn.ts.net", "営業のPC")
	c := ca.Cert
	if !c.IsCA || c.MaxPathLen != 0 || !c.MaxPathLenZero || c.KeyUsage&x509.KeyUsageCertSign == 0 {
		t.Errorf("認証局の基本の制約: IsCA=%v MaxPathLen=%d Zero=%v KeyUsage=%v", c.IsCA, c.MaxPathLen, c.MaxPathLenZero, c.KeyUsage)
	}
	if !slices.Equal(c.ExtKeyUsage, []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}) {
		t.Errorf("使い道がサーバーの認証だけではありません: %v", c.ExtKeyUsage)
	}
	if k, ok := c.PublicKey.(*ecdsa.PublicKey); !ok || k.Curve != elliptic.P256() {
		t.Errorf("鍵の種類: %T", c.PublicKey)
	}
	if !c.PermittedDNSDomainsCritical {
		t.Error("名前の制約を必須（critical）にしていません")
	}
	for _, want := range []string{"oyaki-pc", "oyaki.example-vpn.ts.net", "local", "lan", "internal", "home.arpa", "localhost"} {
		if !slices.Contains(c.PermittedDNSDomains, want) {
			t.Errorf("制約に %s がありません: %v", want, c.PermittedDNSDomains)
		}
	}
	if slices.ContainsFunc(c.PermittedDNSDomains, func(d string) bool { return strings.Contains(d, "営業") }) {
		t.Error("証明書に使えない名前を、制約に入れました")
	}
	if len(c.PermittedIPRanges) == 0 {
		t.Error("アドレスの制約がありません")
	}
	if got := c.NotAfter.Sub(testNow); got < 9*365*24*time.Hour {
		t.Errorf("認証局の期限が短すぎます: %v", got)
	}
	if !strings.Contains(c.Subject.CommonName, "試験の製品 親機の認証局") {
		t.Errorf("認証局の名前: %q", c.Subject.CommonName)
	}
}

// サーバーの証明書は、LAN・VPN のアドレスと名前だけを入れ、制約の外のもの（外のアドレス・外の名前・日本語の名前）は入れずに返す。
// 期限は 398 日より短い。
func TestServerCertificateNamesAndValidity(t *testing.T) {
	ca := mustCA(t, "oyaki-pc")
	cert, in, err := ca.IssueServer([]net.IP{net.ParseIP("192.168.1.10"), net.ParseIP("100.64.1.2"), net.ParseIP("8.8.8.8")},
		[]string{"OYAKI-PC", "www.example.com", "営業のPC", "nas.local"}, testNow)
	if err != nil {
		t.Fatal(err)
	}
	leaf := cert.Leaf
	for _, want := range []string{"localhost", "oyaki-pc", "nas.local"} {
		if !slices.Contains(leaf.DNSNames, want) {
			t.Errorf("名前に %s がありません: %v", want, leaf.DNSNames)
		}
	}
	var ips []string
	for _, ip := range leaf.IPAddresses {
		ips = append(ips, ip.String())
	}
	for _, want := range []string{"127.0.0.1", "192.168.1.10", "100.64.1.2"} {
		if !slices.Contains(ips, want) {
			t.Errorf("アドレスに %s がありません: %v", want, ips)
		}
	}
	for _, ex := range []string{"8.8.8.8", "www.example.com", "営業のPC"} {
		if !slices.Contains(in.Excluded, ex) {
			t.Errorf("入れなかったものに %s がありません: %v", ex, in.Excluded)
		}
	}
	if slices.Contains(ips, "8.8.8.8") || slices.Contains(leaf.DNSNames, "www.example.com") {
		t.Error("制約の外のものを証明書に入れました")
	}
	if d := leaf.NotAfter.Sub(leaf.NotBefore); d > 398*24*time.Hour {
		t.Errorf("サーバーの証明書の期限が長すぎます: %v", d)
	}
	if leaf.IsCA || !slices.Equal(leaf.ExtKeyUsage, []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}) {
		t.Errorf("サーバーの証明書の使い道: IsCA=%v %v", leaf.IsCA, leaf.ExtKeyUsage)
	}
	for _, name := range []string{"oyaki-pc", "192.168.1.10", "localhost"} {
		if _, err := leaf.Verify(x509.VerifyOptions{DNSName: name, Roots: pool(ca), CurrentTime: testNow}); err != nil {
			t.Errorf("%s で確かめられません: %v", name, err)
		}
	}
}

// 認証局の鍵で、外のサイトの名前・外のアドレスの証明書を作っても、認証局を信頼した子機は受け付けない（鍵が漏れても、なりすませない）。
func TestConstraintsRejectOutsideNames(t *testing.T) {
	ca := mustCA(t, "oyaki-pc")
	for _, c := range []struct {
		dns string
		ip  net.IP
	}{{"www.example-bank.jp", nil}, {"", net.ParseIP("203.0.113.5")}} {
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		tmpl := &x509.Certificate{SerialNumber: big.NewInt(7), Subject: pkix.Name{CommonName: "outside"},
			NotBefore: testNow.Add(-time.Hour), NotAfter: testNow.Add(24 * time.Hour),
			KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
		name := c.dns
		if c.dns != "" {
			tmpl.DNSNames = []string{c.dns}
		} else {
			tmpl.IPAddresses = []net.IP{c.ip}
			name = c.ip.String()
		}
		der, err := x509.CreateCertificate(rand.Reader, tmpl, ca.Cert, &key.PublicKey, ca.key)
		if err != nil {
			t.Fatal(err)
		}
		leaf, err := x509.ParseCertificate(der)
		if err != nil {
			t.Fatal(err)
		}
		_, err = leaf.Verify(x509.VerifyOptions{DNSName: name, Roots: pool(ca), CurrentTime: testNow})
		var ce x509.CertificateInvalidError
		if !errors.As(err, &ce) || ce.Reason != x509.CANotAuthorizedForThisName {
			t.Errorf("%s: 制約の外の証明書を受け付けました（または別の誤り）: %v", name, err)
		}
	}
}

func get(t *testing.T, c *http.Client, url string) string {
	t.Helper()
	res, err := c.Get(url)
	if err != nil {
		t.Fatalf("%s: %v", url, err)
	}
	defer func() { _ = res.Body.Close() }()
	b, _ := io.ReadAll(res.Body)
	return string(b)
}

// 同じポートで、認証局を信頼した子機は HTTPS でつながり、平文の HTTP（親機の画面）もそのまま使える。
// 認証局を信頼していない子機は、TLS の証明書の確かめで失敗する（確かめを省かない）。
func TestSplitServesTLSAndPlainOnOnePort(t *testing.T) {
	// 実際の時計で確かめる（TLS の握手は、いまの時刻で期限を見る）
	ca, err := NewCA("試験の製品", nil, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	m := NewManager(ca, nil)
	if _, err := m.Update([]net.IP{net.ParseIP("127.0.0.1")}, nil); err != nil {
		t.Fatal(err)
	}
	base, lerr := net.Listen("tcp", "127.0.0.1:0")
	if lerr != nil {
		t.Fatal(lerr)
	}
	tlsL, plainL := Split(base)
	tlsSrv := &http.Server{ReadHeaderTimeout: 5 * time.Second, TLSConfig: m.TLSConfig(),
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.TLS == nil {
				w.WriteHeader(http.StatusInternalServerError)
			}
			_, _ = io.WriteString(w, "tls")
		})}
	plainSrv := &http.Server{ReadHeaderTimeout: 5 * time.Second,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, "plain") })}
	go func() { _ = tlsSrv.ServeTLS(tlsL, "", "") }()
	go func() { _ = plainSrv.Serve(plainL) }()
	t.Cleanup(func() { _ = tlsSrv.Close(); _ = plainSrv.Close() })
	addr := base.Addr().String()

	trusted := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool(ca)}}}
	if body := get(t, trusted, "https://"+addr+"/"); body != "tls" {
		t.Errorf("HTTPS の答え: %q", body)
	}
	plain := &http.Client{Timeout: 5 * time.Second}
	if body := get(t, plain, "http://"+addr+"/"); body != "plain" {
		t.Errorf("平文の答え: %q", body)
	}
	untrusted := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{}}}
	_, err = untrusted.Get("https://" + addr + "/")
	var cve *tls.CertificateVerificationError
	if !errors.As(err, &cve) {
		t.Errorf("認証局を信頼していない子機が、証明書の確かめで失敗しませんでした: %v", err)
	}
}

// 秘密鍵は封をして置き（平文では書かない）、読み直すと同じ認証局になる。開けないときは作り直し、理由を返す。
func TestStoreSealsKeyAndReloads(t *testing.T) {
	dir := t.TempDir()
	st := Store{Dir: dir, Seal: fakeSeal, Open: fakeOpen}
	ca, created, reason, err := st.Ensure("試験の製品", []string{"oyaki-pc"}, testNow)
	if err != nil || !created || reason == "" {
		t.Fatalf("はじめての認証局: %v %v %q", err, created, reason)
	}
	raw, err := os.ReadFile(filepath.Join(dir, caKeyFile))
	if err != nil {
		t.Fatal(err)
	}
	keyDER, _ := x509.MarshalPKCS8PrivateKey(ca.key)
	if bytes.Contains(raw, keyDER) || bytes.Contains(raw, []byte("PRIVATE KEY")) {
		t.Error("秘密鍵を封をせずに書きました")
	}
	pub, err := os.ReadFile(filepath.Join(dir, caCertFile))
	if err != nil || bytes.Contains(pub, []byte("PRIVATE")) {
		t.Errorf("公開の証明書のファイル: %v", err)
	}
	again, created2, _, err := st.Ensure("試験の製品", []string{"oyaki-pc"}, testNow)
	if err != nil || created2 || again.Fingerprint() != ca.Fingerprint() {
		t.Fatalf("読み直し: %v %v", err, created2)
	}
	// 開けない（別の PC の封）: 作り直して知らせる
	other := Store{Dir: dir, Seal: fakeSeal, Open: func(string, string) ([]byte, error) { return nil, errors.New("別の PC の封") }}
	ca3, created3, reason3, err := other.Ensure("試験の製品", nil, testNow)
	if err != nil || !created3 || !strings.Contains(reason3, "開けません") || ca3.Fingerprint() == ca.Fingerprint() {
		t.Fatalf("開けないとき: %v %v %q", err, created3, reason3)
	}
	// 作り直すと指紋が変わる
	re, err := st.Regenerate("試験の製品", nil, testNow)
	if err != nil || re.Fingerprint() == ca3.Fingerprint() {
		t.Fatalf("作り直し: %v", err)
	}
	if loaded, err := st.Load(); err != nil || loaded.Fingerprint() != re.Fingerprint() {
		t.Fatalf("作り直したものを読めません: %v", err)
	}
}

// この PC の DPAPI（secretbox）で封をしても、読み直せる。
func TestStoreWithSecretbox(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("DPAPI は Windows だけ")
	}
	st := Store{Dir: t.TempDir(), Seal: secretbox.SealFor, Open: secretbox.OpenFor}
	ca, _, _, err := st.Ensure("試験の製品", nil, testNow)
	if err != nil {
		t.Fatal(err)
	}
	if loaded, err := st.Load(); err != nil || loaded.Fingerprint() != ca.Fingerprint() {
		t.Fatalf("DPAPI の封から読めません: %v", err)
	}
}

// アドレス・名前が変わったときだけ作り直し、認証局を替えたら作り直す。
func TestManagerReissuesOnlyWhenNeeded(t *testing.T) {
	ca := mustCA(t, "oyaki-pc")
	now := testNow
	m := NewManager(ca, func() time.Time { return now })
	ips := []net.IP{net.ParseIP("192.168.1.10")}
	if changed, err := m.Update(ips, []string{"oyaki-pc"}); err != nil || !changed {
		t.Fatalf("はじめて: %v %v", changed, err)
	}
	first := m.Issued()
	if changed, _ := m.Update([]net.IP{net.ParseIP("192.168.1.10")}, []string{"OYAKI-PC"}); changed {
		t.Error("同じ組なのに作り直しました")
	}
	if changed, _ := m.Update([]net.IP{net.ParseIP("192.168.1.20")}, []string{"oyaki-pc"}); !changed {
		t.Error("アドレスが変わったのに作り直しませんでした")
	}
	now = first.NotAfter.Add(-24 * time.Hour)
	if changed, _ := m.Update([]net.IP{net.ParseIP("192.168.1.20")}, []string{"oyaki-pc"}); !changed {
		t.Error("期限が近いのに作り直しませんでした")
	}
	m.SetCA(mustCA(t, "oyaki-pc"))
	if changed, _ := m.Update([]net.IP{net.ParseIP("192.168.1.20")}, []string{"oyaki-pc"}); !changed {
		t.Error("認証局を替えたのに作り直しませんでした")
	}
}
