package netguard

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"
)

func lnet(iface string, index int, addrPrefix string) LocalNet {
	p := netip.MustParsePrefix(addrPrefix)
	return LocalNet{Interface: iface, Index: index, Addr: p.Addr(), Prefix: p.Masked()}
}

// officeNets は、よくある事務所の親機（有線 LAN の IPv4・IPv6・リンクローカルと、Tailscale のアダプター）。
func officeNets() []LocalNet {
	return []LocalNet{
		lnet("イーサネット", 12, "192.168.10.20/24"),
		lnet("イーサネット", 12, "2001:db8:10:1::20/64"),
		lnet("イーサネット", 12, "fe80::20/64"),
		lnet("Tailscale", 30, "100.101.102.103/32"),
		lnet("Tailscale", 30, "fd7a:115c:a1e0::1234/128"),
		lnet("Tailscale", 30, "fe80::99/64"),
	}
}

type testLog struct {
	mu    sync.Mutex
	lines []string
}

func (l *testLog) log(msg string, args ...any) {
	var b strings.Builder
	b.WriteString(msg)
	for i := 0; i+1 < len(args); i += 2 {
		fmt.Fprintf(&b, " %v=%v", args[i], args[i+1])
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, b.String())
}

func newTestGuard(t *testing.T, restrict bool, nets []LocalNet) *Guard {
	t.Helper()
	g, err := New(Options{
		RestrictToLocalSubnet: restrict,
		Networks:              func() ([]LocalNet, error) { return nets, nil },
		Hostnames:             func() []string { return []string{"OFFICE-PC", "office-pc.example.local"} },
		Log:                   func(string, ...any) {},
	})
	if err != nil {
		t.Fatal(err)
	}
	return g
}

func mustSources(t *testing.T, items ...SourceInput) []Source {
	t.Helper()
	list, errs := ValidateSources(items)
	if len(errs) > 0 {
		t.Fatalf("範囲を確かめられません: %+v", errs)
	}
	return list
}

// ---------------------------------------------------------------------------
// VPN の接続元の範囲の決まり
// ---------------------------------------------------------------------------

func TestParseSourceAcceptsVPNRanges(t *testing.T) {
	cases := map[string]string{
		"100.64.0.0/10":      "100.64.0.0/10", // Tailscale（登録できるいちばん広い IPv4 の範囲）
		"192.168.100.192/27": "192.168.100.192/27",
		"192.168.100.200":    "192.168.100.200/32", // 1 つのアドレス
		"192.168.100.5/24":   "192.168.100.0/24",   // 途中のアドレス → 範囲の先頭
		" 172.27.224.0/20 ":  "172.27.224.0/20",    // OpenVPN Access Server の既定
		"192.168.30.0/24":    "192.168.30.0/24",    // SoftEther の SecureNAT の既定
		"１９２．１６８．１００．０／２４":         "192.168.100.0/24",    // 全角のまま打った
		"fd7a:115c:a1e0::/48":      "fd7a:115c:a1e0::/48", // Tailscale の IPv6
		"FD00:1234:5678::/48":      "fd00:1234:5678::/48",
		"::ffff:192.168.100.0/120": "192.168.100.0/24", // IPv4 を IPv6 の形で書いた
		"::ffff:100.101.1.2":       "100.101.1.2/32",
	}
	for in, want := range cases {
		p, err := ParseSource(in)
		if err != nil {
			t.Errorf("%q を登録できません: %v", in, err)
			continue
		}
		if p.String() != want {
			t.Errorf("%q は %s にそろうはずが %s", in, want, p)
		}
	}
}

func TestParseSourceRejectsDangerousOrBroadRanges(t *testing.T) {
	cases := map[string]string{
		"":                           "範囲を入力",
		"0.0.0.0/0":                  "/0",
		"::/0":                       "/0",
		"10.0.0.0/8":                 "広すぎ",
		"10.0.0.0/7":                 "広すぎ",
		"100.0.0.0/8":                "広すぎ",
		"100.64.0.0/9":               "広すぎ",
		"fd00::/40":                  "広すぎ",
		"::ffff:192.168.0.0/95":      "広すぎ",
		"8.8.8.8":                    "インターネット上",
		"203.0.113.0/24":             "インターネット上",
		"2001:db8::/48":              "インターネット上の IPv6",
		"127.0.0.1":                  "この親機自身",
		"::1":                        "この親機自身",
		"169.254.10.0/24":            "169.254.",
		"fe80::/64":                  "fe80",
		"224.0.0.1":                  "マルチキャスト",
		"ff02::1":                    "マルチキャスト",
		"::":                         ":: は",
		"0.1.2.3":                    "0. で始まる",
		"192.168.1.0/33":             "書き方",
		"abc":                        "書き方",
		"fe80::1%eth0":               "書き方",
		"100.64.0.0/10 remoteip=any": "書き方",
	}
	for in, want := range cases {
		p, err := ParseSource(in)
		if err == nil {
			t.Errorf("%q を登録できてしまいました（%s）", in, p)
			continue
		}
		if !strings.Contains(err.Error(), want) {
			t.Errorf("%q の説明に「%s」がありません: %s", in, want, err)
		}
	}
}

func TestValidateSourcesRowsAndLimits(t *testing.T) {
	_, errs := ValidateSources([]SourceInput{
		{CIDR: "192.168.100.0/24", Label: "本社のルーター"},
		{CIDR: "192.168.100.9/24", Label: "重なり"},
		{CIDR: "100.64.0.0/10", Label: "  "},
		{CIDR: "8.8.8.8", Label: strings.Repeat("あ", MaxLabelRunes+1)},
	})
	got := map[string]string{}
	for _, e := range errs {
		got[fmt.Sprintf("%d.%s", e.Index, e.Field)] = e.Message
	}
	want := map[string]string{"1.cidr": "1 行目", "2.label": "名前を入れて", "3.cidr": "インターネット上", "3.label": "40 文字まで"}
	if len(got) != len(want) {
		t.Fatalf("誤りの数: %v", got)
	}
	for k, sub := range want {
		if !strings.Contains(got[k], sub) {
			t.Errorf("%s の説明に「%s」がありません: %q", k, sub, got[k])
		}
	}

	many := make([]SourceInput, MaxSources+1)
	for i := range many {
		many[i] = SourceInput{CIDR: fmt.Sprintf("10.1.%d.0/24", i), Label: "拠点"}
	}
	if _, errs := ValidateSources(many); len(errs) != 1 || errs[0].Field != "items" {
		t.Fatalf("登録できる数を超えたのに断りません: %+v", errs)
	}

	list := mustSources(t, SourceInput{CIDR: "100.64.0.0/10", Label: " Tail\x00scale\n "})
	if list[0].Label != "Tailscale" {
		t.Fatalf("名前の制御文字・前後の空白を除いていません: %q", list[0].Label)
	}
}

// ---------------------------------------------------------------------------
// 接続元の判定
// ---------------------------------------------------------------------------

func expectKind(t *testing.T, g *Guard, ip string, want Kind, wantOK bool) {
	t.Helper()
	k, ok := g.Check(ip)
	if ok != wantOK || k != want {
		t.Errorf("%s: %q/%v のはずが %q/%v", ip, want, wantOK, k, ok)
	}
}

func TestCheckLANAndVPNRanges(t *testing.T) {
	g := newTestGuard(t, true, officeNets())

	// 親機自身（ログインは必要）
	expectKind(t, g, "127.0.0.1", KindLoopback, true)
	expectKind(t, g, "127.0.0.2", KindLoopback, true)
	expectKind(t, g, "::1", KindLoopback, true)
	expectKind(t, g, "::ffff:127.0.0.1", KindLoopback, true)
	// 社内 LAN（IPv4・IPv4 を IPv6 の形で表したもの・IPv6）
	expectKind(t, g, "192.168.10.55", KindLocal, true)
	expectKind(t, g, "::ffff:192.168.10.55", KindLocal, true)
	expectKind(t, g, "[2001:db8:10:1::99]", KindLocal, true)
	// IPv6 のリンクローカル: 社内 LAN のアダプターに直接届いたものだけ（名前・番号のどちらでも）
	expectKind(t, g, "fe80::abcd%イーサネット", KindLocal, true)
	expectKind(t, g, "fe80::abcd%12", KindLocal, true)
	expectKind(t, g, "fe80::abcd%Tailscale", "", false)
	expectKind(t, g, "fe80::abcd%30", "", false)
	expectKind(t, g, "fe80::abcd", "", false)
	// 親機が Tailscale に入っていても、その範囲は登録するまで受け付けない
	expectKind(t, g, "100.101.1.2", "", false)
	expectKind(t, g, "fd7a:115c:a1e0::99", "", false)
	// ルーターの VPN の別の範囲・インターネット・読めないもの
	expectKind(t, g, "192.168.100.201", "", false)
	expectKind(t, g, "8.8.8.8", "", false)
	expectKind(t, g, "", "", false)
	expectKind(t, g, "not-an-ip", "", false)

	g.SetSources(mustSources(t,
		SourceInput{CIDR: "100.64.0.0/10", Label: "Tailscale"},
		SourceInput{CIDR: "fd7a:115c:a1e0::/48", Label: "Tailscale（IPv6）"},
		SourceInput{CIDR: "192.168.100.192/27", Label: "本社のルーターの VPN"},
	))
	expectKind(t, g, "100.101.1.2", KindVPN, true)
	expectKind(t, g, "::ffff:100.101.1.2", KindVPN, true)
	expectKind(t, g, "fd7a:115c:a1e0::99", KindVPN, true)
	expectKind(t, g, "192.168.100.201", KindVPN, true)
	expectKind(t, g, "192.168.100.100", "", false) // 登録した /27 の外
	expectKind(t, g, "8.8.8.8", "", false)
	expectKind(t, g, "192.168.10.55", KindLocal, true) // 社内 LAN はそのまま

	// 外すと、すぐに断る
	g.SetSources(nil)
	expectKind(t, g, "100.101.1.2", "", false)
}

// LAN と VPN の範囲が重なるとき（ルーターの VPN が LAN の中のアドレスを配る・自宅と会社が同じ 192.168.1.0/24）。
func TestOverlappingLANAndVPNRanges(t *testing.T) {
	g := newTestGuard(t, true, officeNets())
	// ルーターの VPN が LAN の中のアドレスを配ると、LAN と見分けがつかない（登録しなくても社内 LAN として受け付ける）
	expectKind(t, g, "192.168.10.200", KindLocal, true)
	if !g.OverlapsLocal(netip.MustParsePrefix("192.168.10.192/27")) {
		t.Error("社内 LAN と重なる範囲を、重なると言いません")
	}
	if g.OverlapsLocal(netip.MustParsePrefix("100.64.0.0/10")) {
		t.Error("重ならない範囲を、重なると言いました")
	}
	// 重なる範囲を VPN として登録しても、判定は変わらない（社内 LAN として受け付ける）
	g.SetSources(mustSources(t, SourceInput{CIDR: "192.168.10.0/24", Label: "自宅と同じ範囲の VPN"}))
	expectKind(t, g, "192.168.10.9", KindLocal, true)
}

func TestLoopbackOnlyAndUnrestricted(t *testing.T) {
	g := newTestGuard(t, false, officeNets())
	expectKind(t, g, "8.8.8.8", KindAny, true)
	expectKind(t, g, "192.168.10.55", KindLocal, true)
	if last := g.Ranges()[len(g.Ranges())-1]; last.Kind != KindAny {
		t.Errorf("制限しない設定が「いま受け付けている範囲」にありません: %+v", last)
	}

	// 管理者が「この端末のみ」に戻したら、再起動を待たずに親機自身だけ
	g.SetLoopbackOnly(true)
	expectKind(t, g, "192.168.10.55", "", false)
	expectKind(t, g, "8.8.8.8", "", false)
	expectKind(t, g, "127.0.0.1", KindLoopback, true)
	if n := len(g.Ranges()); n != 2 {
		t.Errorf("親機自身だけのときの範囲が %d 行あります", n)
	}
	g.SetLoopbackOnly(false)
	expectKind(t, g, "192.168.10.55", KindLocal, true)
}

func TestRangesListWhatIsAllowed(t *testing.T) {
	g := newTestGuard(t, true, officeNets())
	g.SetSources(mustSources(t, SourceInput{CIDR: "100.64.0.0/10", Label: "Tailscale"}))
	got := map[string]Kind{}
	for _, r := range g.Ranges() {
		got[r.CIDR] = r.Kind
	}
	want := map[string]Kind{
		"127.0.0.0/8": KindLoopback, "::1/128": KindLoopback,
		"192.168.10.0/24": KindLocal, "2001:db8:10:1::/64": KindLocal, "fe80::/10": KindLocal,
		"100.64.0.0/10": KindVPN,
	}
	if len(got) != len(want) {
		t.Fatalf("いま受け付けている範囲: %v", got)
	}
	for cidr, kind := range want {
		if got[cidr] != kind {
			t.Errorf("%s: %s のはずが %q", cidr, kind, got[cidr])
		}
	}
}

// 同じアダプターの、ほかの範囲にすっかり入っている範囲（一時的な IPv6 アドレスの /128 など。実機の Wi-Fi で見つけた）は並べない。判定は変わらない。
func TestLocalRangesDropContainedHostRanges(t *testing.T) {
	g := newTestGuard(t, true, []LocalNet{
		lnet("Wi-Fi", 5, "192.168.0.20/24"),
		lnet("Wi-Fi", 5, "2001:db8:114:c8eb::10/64"),
		lnet("Wi-Fi", 5, "2001:db8:114:c8eb:988c:4668:1a0c:7f61/128"),
		lnet("イーサネット 2", 7, "192.168.0.99/32"), // 別のアダプターのものは残す
	})
	var got []string
	for _, r := range g.Ranges() {
		if r.Kind == KindLocal && r.CIDR != "fe80::/10" {
			got = append(got, r.CIDR)
		}
	}
	if want := "192.168.0.0/24,192.168.0.99/32,2001:db8:114:c8eb::/64"; strings.Join(got, ",") != want {
		t.Fatalf("社内 LAN の範囲: %v（%s のはず）", got, want)
	}
	expectKind(t, g, "2001:db8:114:c8eb:988c:4668:1a0c:7f61", KindLocal, true)
	expectKind(t, g, "2001:db8:114:c8eb::99", KindLocal, true)
}

func TestRefreshFollowsNetworkChanges(t *testing.T) {
	var mu sync.Mutex
	nets := []LocalNet{lnet("Wi-Fi", 5, "192.168.1.20/24")}
	fail := false
	g, err := New(Options{
		RestrictToLocalSubnet: true,
		Networks: func() ([]LocalNet, error) {
			mu.Lock()
			defer mu.Unlock()
			if fail {
				return nil, errors.New("読めません")
			}
			return append([]LocalNet(nil), nets...), nil
		},
		Hostnames: func() []string { return nil },
		Log:       func(string, ...any) {},
	})
	if err != nil {
		t.Fatal(err)
	}
	setNets := func(list ...LocalNet) {
		mu.Lock()
		nets = list
		mu.Unlock()
	}

	if !g.Allow("192.168.1.5") || g.Allow("10.0.5.5") {
		t.Fatal("はじめの範囲が違います")
	}
	// DHCP で別の範囲になった: 読み直すまでは前の範囲、読み直したら新しい範囲
	setNets(lnet("Wi-Fi", 5, "10.0.5.20/24"))
	if !g.Allow("192.168.1.5") {
		t.Fatal("読み直す前に範囲が変わりました")
	}
	if err := g.Refresh(); err != nil {
		t.Fatal(err)
	}
	if !g.Allow("10.0.5.5") || g.Allow("192.168.1.5") {
		t.Fatal("読み直しても範囲が変わりません")
	}
	// 読めないときは前の範囲のまま
	mu.Lock()
	fail = true
	mu.Unlock()
	if err := g.Refresh(); err == nil {
		t.Fatal("読めないのにエラーになりません")
	}
	if !g.Allow("10.0.5.5") {
		t.Fatal("読めないときに範囲が消えました")
	}
	mu.Lock()
	fail = false
	mu.Unlock()

	// 判定と読み直しを同時に動かしても壊れない
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 200; j++ {
				g.Check("10.0.5.5")
				g.Ranges()
				g.HostAllowed("office-pc")
			}
		}()
	}
	for j := 0; j < 50; j++ {
		_ = g.Refresh()
	}
	wg.Wait()

	// 定期的に読み直す（Start）
	setNets(lnet("Wi-Fi", 5, "172.20.0.20/16"))
	stop := g.Start(context.Background(), 5*time.Millisecond)
	defer stop()
	deadline := time.Now().Add(3 * time.Second)
	for !g.Allow("172.20.9.9") {
		if time.Now().After(deadline) {
			t.Fatal("定期的に読み直していません")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// ---------------------------------------------------------------------------
// 断ったときの画面・API・ログ
// ---------------------------------------------------------------------------

func serve(g *Guard, method, remote, host, path string) *httptest.ResponseRecorder {
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) })
	req := httptest.NewRequest(method, path, nil)
	req.RemoteAddr = remote
	req.Host = host
	rec := httptest.NewRecorder()
	g.Middleware(next).ServeHTTP(rec, req)
	return rec
}

type apiError struct {
	Error struct {
		Code    string `json:"code"`
		Message string `json:"message"`
		Remedy  string `json:"remedy"`
	} `json:"error"`
}

func decodeError(t *testing.T, rec *httptest.ResponseRecorder) apiError {
	t.Helper()
	var e apiError
	if err := json.Unmarshal(rec.Body.Bytes(), &e); err != nil {
		t.Fatalf("JSON ではありません: %v\n%s", err, rec.Body.String())
	}
	return e
}

func TestOutsideClientsGetAReadablePageOrJSON(t *testing.T) {
	g := newTestGuard(t, true, officeNets())

	// 画面: 何をすればよいかを書いたページ（接続元を表示）
	rec := serve(g, "GET", "100.101.1.2:50000", "192.168.10.20:8765", "/")
	body := rec.Body.String()
	if rec.Code != http.StatusForbidden || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/html") ||
		rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("画面の応答: %d %v", rec.Code, rec.Header())
	}
	for _, want := range []string{"この端末からは使えない設定です", "100.101.1.2", "VPN につないでから", "管理者の方へ"} {
		if !strings.Contains(body, want) {
			t.Errorf("案内の画面に「%s」がありません", want)
		}
	}

	// API: JSON（画面側が分岐に使う識別子）
	rec = serve(g, "GET", "100.101.1.2:50000", "192.168.10.20:8765", "/api/bootstrap")
	if e := decodeError(t, rec); rec.Code != http.StatusForbidden || e.Error.Code != CodeOutside ||
		!strings.Contains(e.Error.Remedy, "100.101.1.2") {
		t.Fatalf("API の応答: %d %+v", rec.Code, e)
	}

	// 許可すると、すぐに通る（ログインは、この後ろのサーバーが求める）
	g.SetSources(mustSources(t, SourceInput{CIDR: "100.64.0.0/10", Label: "Tailscale"}))
	if rec := serve(g, "GET", "100.101.1.2:50000", "192.168.10.20:8765", "/api/bootstrap"); rec.Code != http.StatusNoContent {
		t.Fatalf("許可した範囲から通りません: %d", rec.Code)
	}
	// IPv4 を IPv6 の形で表した接続元（二つの形で待ち受けるとき）
	if rec := serve(g, "GET", "[::ffff:192.168.10.55]:50000", "192.168.10.20:8765", "/"); rec.Code != http.StatusNoContent {
		t.Fatalf("IPv4 を IPv6 の形で表した社内 LAN の接続元が通りません: %d", rec.Code)
	}
	// 社内 LAN 以外のアダプターに届いたリンクローカル: 断り、数字のアドレスで開き直す案内を出す
	rec = serve(g, "GET", "[fe80::5%Wi-Fi]:50000", "office-pc:8765", "/")
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "fe80:") {
		t.Fatalf("リンクローカルの案内: %d", rec.Code)
	}
}

func TestLANOffPageTellsTheAdminWhatToDo(t *testing.T) {
	g := newTestGuard(t, true, officeNets())
	g.SetLoopbackOnly(true)
	rec := serve(g, "GET", "192.168.10.55:50000", "192.168.10.20:8765", "/")
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "親機の中からだけ") ||
		!strings.Contains(rec.Body.String(), "「公開範囲」を社内 LAN に戻す") {
		t.Fatalf("公開を止めたときの案内: %d %s", rec.Code, rec.Body.String())
	}
	if rec := serve(g, "GET", "127.0.0.1:50000", "localhost:8765", "/"); rec.Code != http.StatusNoContent {
		t.Fatalf("親機自身から使えません: %d", rec.Code)
	}
}

func TestUnknownHostIsRefusedWith421(t *testing.T) {
	g := newTestGuard(t, true, officeNets())

	rec := serve(g, "GET", "192.168.10.55:50000", "evil.example.com:8765", "/")
	body := rec.Body.String()
	if rec.Code != http.StatusMisdirectedRequest || !strings.Contains(body, "この名前では開けません") ||
		!strings.Contains(body, "evil.example.com") || !strings.Contains(body, "使ってよい名前") {
		t.Fatalf("登録していない名前の案内: %d %s", rec.Code, body)
	}
	// 親機のアドレス・名前は書かない（試す相手に教えない）
	if strings.Contains(body, "192.168.10.20") || strings.Contains(strings.ToLower(body), "office-pc") {
		t.Fatal("案内の画面に親機のアドレス・名前が出ています")
	}
	rec = serve(g, "POST", "192.168.10.55:50000", "evil.example.com", "/api/auth/login")
	if e := decodeError(t, rec); rec.Code != http.StatusMisdirectedRequest || e.Error.Code != CodeUnknownHost {
		t.Fatalf("API の応答: %d %+v", rec.Code, e)
	}
	// 名前に書き込まれた文字は、画面でそのまま動かない
	rec = serve(g, "GET", "192.168.10.55:50000", `<script>alert(1)</script>`, "/")
	if strings.Contains(rec.Body.String(), "<script>alert") {
		t.Fatal("名前の文字をそのまま画面に出しました")
	}
	// 数字のアドレス・親機の名前はそのまま使える
	for _, host := range []string{"192.168.10.20:8765", "OFFICE-PC:8765", "office-pc.local:8765", "localhost:8765", ""} {
		if rec := serve(g, "GET", "192.168.10.55:50000", host, "/"); rec.Code != http.StatusNoContent {
			t.Errorf("%q で開けません: %d", host, rec.Code)
		}
	}
}

func TestRejectLogIsRateLimited(t *testing.T) {
	now := time.Date(2026, 9, 13, 10, 0, 0, 0, time.UTC)
	var logs testLog
	l := newRejectLog(func() time.Time { return now }, logs.log)
	count := func() int {
		logs.mu.Lock()
		defer logs.mu.Unlock()
		return len(logs.lines)
	}
	last := func() string {
		logs.mu.Lock()
		defer logs.mu.Unlock()
		return logs.lines[len(logs.lines)-1]
	}

	// 同じ接続元が繰り返しても、1 分に 1 行
	for i := 0; i < 100; i++ {
		l.record("100.101.1.2", ReasonOutside, "", "/api/x")
		now = now.Add(100 * time.Millisecond)
	}
	if n := count(); n != 1 {
		t.Fatalf("同じ接続元の 100 回で %d 行書きました", n)
	}
	if !strings.Contains(last(), "ip=100.101.1.2") || !strings.Contains(last(), "path=/api/x") || !strings.Contains(last(), "reason="+ReasonOutside) {
		t.Fatalf("ログに接続元・パス・理由がありません: %s", last())
	}
	now = now.Add(time.Minute)
	l.record("100.101.1.2", ReasonOutside, "", "/")
	if n := count(); n != 2 || !strings.Contains(last(), "omitted_since_last=99") {
		t.Fatalf("1 分後の行に、書かなかった回数がありません: %d %s", n, last())
	}

	// 別々の接続元が大量に来ても、全体で 1 分に 30 行まで。次の 1 分の始めに、省いた数を書く
	now = now.Add(2 * time.Minute)
	before := count()
	for i := 0; i < 100; i++ {
		l.record(fmt.Sprintf("203.0.113.%d", i), ReasonOutside, "", "/")
	}
	if n := count() - before; n != rejectLogPerMinute {
		t.Fatalf("1 分に %d 行書きました（上限 %d）", n, rejectLogPerMinute)
	}
	now = now.Add(time.Minute)
	l.record("198.51.100.1", ReasonUnknownHost, "evil.example.com", "/")
	logs.mu.Lock()
	summary := logs.lines[len(logs.lines)-2]
	logs.mu.Unlock()
	if !strings.Contains(summary, "一部省きました") || !strings.Contains(summary, "omitted=70") {
		t.Fatalf("省いた数の行: %s", summary)
	}
	if !strings.Contains(last(), "host=evil.example.com") {
		t.Fatalf("名前の行: %s", last())
	}

	// 画面に出す「最近断った接続」は新しい順。覚えておく数には上限がある
	recent := l.recent(3)
	if len(recent) != 3 || recent[0].IP != "198.51.100.1" || recent[0].Reason != ReasonUnknownHost {
		t.Fatalf("最近断った接続: %+v", recent)
	}
	for i := 0; i < 300; i++ {
		now = now.Add(time.Second)
		l.record(fmt.Sprintf("10.9.%d.%d", i/250, i%250), ReasonOutside, "", "/\x00x")
	}
	l.mu.Lock()
	kept := len(l.entries)
	l.mu.Unlock()
	if kept > rejectKeep {
		t.Fatalf("覚えている接続元が %d 件あります（上限 %d）", kept, rejectKeep)
	}
	if p := l.recent(1)[0].Path; p != "/x" {
		t.Fatalf("パスの制御文字を除いていません: %q", p)
	}
}

// 実際の TCP の接続（この PC の中だけ）で、接続元の書き方（127.0.0.1・127.0.0.2・::1）を読めること。
// 別の端末・VPN からの接続は、この PC だけでは作れない。
func TestRealSocketsFromThisPC(t *testing.T) {
	g := newTestGuard(t, true, nil)
	var mu sync.Mutex
	var seen []string
	h := g.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.RemoteAddr)
		mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	}))
	get := func(c *http.Client, url string) int {
		t.Helper()
		resp, err := c.Get(url)
		if err != nil {
			t.Fatalf("つなげません: %v", err)
		}
		_ = resp.Body.Close()
		return resp.StatusCode
	}

	srv := httptest.NewServer(h)
	defer srv.Close()
	if code := get(http.DefaultClient, srv.URL+"/api/x"); code != http.StatusNoContent {
		t.Fatalf("127.0.0.1 から: %d", code)
	}

	d := &net.Dialer{LocalAddr: &net.TCPAddr{IP: net.ParseIP("127.0.0.2")}, Timeout: 3 * time.Second}
	c2 := &http.Client{Transport: &http.Transport{DialContext: d.DialContext}}
	if resp, err := c2.Get(srv.URL + "/"); err != nil {
		t.Logf("127.0.0.2 からつなげない環境です（確かめを省きます）: %v", err)
	} else {
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusNoContent {
			t.Fatalf("127.0.0.2 から: %d", resp.StatusCode)
		}
	}

	if ln6, err := net.Listen("tcp", "[::1]:0"); err != nil {
		t.Logf("IPv6 の ::1 で待ち受けられない環境です（確かめを省きます）: %v", err)
	} else {
		srv6 := httptest.NewUnstartedServer(h)
		_ = srv6.Listener.Close()
		srv6.Listener = ln6
		srv6.Start()
		defer srv6.Close()
		if code := get(http.DefaultClient, srv6.URL+"/"); code != http.StatusNoContent {
			t.Fatalf("::1 から: %d", code)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	t.Logf("読んだ接続元: %v", seen)
}
