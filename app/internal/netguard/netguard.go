// Package netguard は、親機へつなぐ端末の接続元と、開くときの名前（Host）を確かめる。子機へ案内する接続 URL も作る。
//
// 方針
//   - 既定では親機のみ（127.0.0.1）で待ち受ける
//   - 社内 LAN へ公開しても、受け付けるのは、親機自身・親機と同じネットワーク（サブネット）・
//     管理者が許可した VPN の接続元の範囲だけ。それ以外は断る
//   - 許可した範囲から来ても、ログイン・使える機能・部署の範囲・承認の権限は、これまでどおりサーバーが確かめる
//     （ここは入口の絞り込みだけ。VPN の利用者だけログインを省く、といった扱いはしない）
//   - 接続元の IP は TCP の接続から決める。X-Forwarded-For などの見出しは信じない（詐称で制限を逃れられるため）
//   - 登録していない名前（Host）での要求は断る（DNS リバインディングで、別のサイトから親機を操作されないように）
//   - 社外公開・ルーターのポート開放は行わない。VPN そのもの・暗号は作らない（VPN の製品に任せる）
package netguard

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Interface は親機のネットワークインターフェース 1 つ分の情報。
type Interface struct {
	Name string `json:"name"`
	IP   string `json:"ip"`
	// CIDR はサブネット表記（例 192.168.1.0/24）。
	CIDR string `json:"cidr"`
	// URL は子機のブラウザに入力してもらうアドレス。
	URL string `json:"url"`
}

// ConnectionURLs は子機に伝える接続先の候補を返す。
//
// 複数の NIC がある場合はすべて列挙する。どれを使うべきかは
// 管理画面で説明し、利用者に選んでもらう。
func ConnectionURLs(port int) ([]Interface, error) {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil, fmt.Errorf("ネットワーク情報を取得できません: %w", err)
	}

	var out []Interface
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, addr := range addrs {
			ipnet, ok := addr.(*net.IPNet)
			if !ok {
				continue
			}
			ip4 := ipnet.IP.To4()
			// 子機からの接続に使えるのは IPv4 のプライベートアドレスに限る。
			// IPv6 やグローバルアドレスを案内すると、社外公開の誤解を招く。
			if ip4 == nil || !ip4.IsPrivate() {
				continue
			}
			out = append(out, Interface{
				Name: iface.Name,
				IP:   ip4.String(),
				CIDR: (&net.IPNet{IP: ip4.Mask(ipnet.Mask), Mask: ipnet.Mask}).String(),
				URL:  fmt.Sprintf("http://%s:%d", ip4.String(), port),
			})
		}
	}

	sort.Slice(out, func(i, j int) bool { return out[i].IP < out[j].IP })
	return out, nil
}

// VPNConnectionURLs は、親機そのものが VPN（Tailscale など）に入っているときに、VPN の中から開くアドレスを返す。
//
// VPN の範囲（overlayRanges）のアドレスだけを返す。社内 LAN のアドレスは ConnectionURLs が返す。
func VPNConnectionURLs(port int) ([]Interface, error) {
	nets, err := SystemNetworks()
	if err != nil {
		return nil, err
	}
	var out []Interface
	for _, n := range nets {
		if !inOverlay(n.Addr) {
			continue
		}
		host := n.Addr.String()
		if n.Addr.Is6() {
			host = "[" + host + "]"
		}
		out = append(out, Interface{
			Name: n.Interface, IP: n.Addr.String(), CIDR: n.Prefix.String(),
			URL: fmt.Sprintf("http://%s:%d", host, port),
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].IP < out[j].IP })
	return out, nil
}

// LocalNet は親機のネットワーク 1 つ分（インターフェースの名前・番号・親機のアドレス・その範囲）。
type LocalNet struct {
	Interface string
	// Index はインターフェースの番号（IPv6 のリンクローカルの接続元に付く「%番号」と比べる）。
	Index  int
	Addr   netip.Addr
	Prefix netip.Prefix
}

// SystemNetworks は、動いているインターフェース（ループバックを除く）のアドレスと範囲を読む。
func SystemNetworks() ([]LocalNet, error) {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil, fmt.Errorf("ネットワーク情報を取得できません: %w", err)
	}
	var out []LocalNet
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, addr := range addrs {
			ipnet, ok := addr.(*net.IPNet)
			if !ok {
				continue
			}
			if n, ok := toLocalNet(iface.Name, iface.Index, ipnet); ok {
				out = append(out, n)
			}
		}
	}
	return out, nil
}

func toLocalNet(name string, index int, ipnet *net.IPNet) (LocalNet, bool) {
	a, ok := netip.AddrFromSlice(ipnet.IP)
	if !ok {
		return LocalNet{}, false
	}
	ones, bits := ipnet.Mask.Size()
	if bits == 0 {
		return LocalNet{}, false // 連続していないマスクは扱わない
	}
	if a.Is4In6() {
		a = a.Unmap()
		if bits == 128 {
			ones -= 96
		}
	}
	if ones < 0 || ones > a.BitLen() {
		return LocalNet{}, false
	}
	p, err := a.WithZone("").Prefix(ones)
	if err != nil {
		return LocalNet{}, false
	}
	return LocalNet{Interface: name, Index: index, Addr: a.WithZone(""), Prefix: p}, true
}

// overlayRanges は、VPN の製品が使う範囲。親機のアダプターにこの範囲があっても社内 LAN とは扱わず、
// 管理者が「VPN の接続元」に登録したときだけ受け付ける。
//
// 100.64.0.0/10 は共有アドレス（Tailscale・携帯の回線の NAT）で、事務所の LAN には使われない。
// 親機が携帯の回線に直接つながっているときに、同じ回線のほかの利用者を「同じネットワーク」と扱わないためでもある。
var overlayRanges = []netip.Prefix{
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("fd7a:115c:a1e0::/48"), // Tailscale の IPv6
}

func inOverlay(a netip.Addr) bool {
	for _, o := range overlayRanges {
		if o.Contains(a) {
			return true
		}
	}
	return false
}

// localRanges は、接続元の判定に使う親機の範囲を選ぶ（同じ範囲は 1 つにまとめる）。
//
// ループバック・リンクローカル（fe80::・169.254.）・VPN の範囲（overlayRanges）・/0 は使わない。
func localRanges(nets []LocalNet) []LocalNet {
	seen := map[netip.Prefix]bool{}
	var out []LocalNet
	for _, n := range nets {
		a := n.Addr
		if !a.IsValid() || !n.Prefix.IsValid() || n.Prefix.Bits() == 0 ||
			a.IsLoopback() || a.IsLinkLocalUnicast() || a.IsMulticast() || a.IsUnspecified() {
			continue
		}
		p := n.Prefix.Masked()
		overlay := false
		for _, o := range overlayRanges {
			if o.Overlaps(p) {
				overlay = true
				break
			}
		}
		if overlay || seen[p] {
			continue
		}
		seen[p] = true
		out = append(out, LocalNet{Interface: n.Interface, Index: n.Index, Addr: a, Prefix: p})
	}
	// 同じアダプターの、ほかの範囲にすっかり入っている範囲（一時的な IPv6 アドレスの /128 など）は除く。
	// 判定は変わらず、「いま許可している範囲」が見やすくなる
	kept := make([]LocalNet, 0, len(out))
	for i, n := range out {
		inside := false
		for j, m := range out {
			if i != j && m.Interface == n.Interface && m.Prefix.Bits() < n.Prefix.Bits() && m.Prefix.Contains(n.Prefix.Addr()) {
				inside = true
				break
			}
		}
		if !inside {
			kept = append(kept, n)
		}
	}
	sort.Slice(kept, func(i, j int) bool { return lessPrefix(kept[i].Prefix, kept[j].Prefix) })
	return kept
}

func lessPrefix(a, b netip.Prefix) bool {
	if c := a.Addr().Compare(b.Addr()); c != 0 {
		return c < 0
	}
	return a.Bits() < b.Bits()
}

// Kind は接続元の種類。
type Kind string

const (
	// KindLoopback は親機自身（127.0.0.1・::1）。
	KindLoopback Kind = "loopback"
	// KindLocal は親機と同じネットワーク（社内 LAN）。
	KindLocal Kind = "local"
	// KindVPN は管理者が許可した VPN の接続元の範囲。
	KindVPN Kind = "vpn"
	// KindAny は、制限をしない設定（config.yaml の restrict_to_local_subnet: false）で受け付けたもの。
	KindAny Kind = "any"
)

// Options は Guard の作り方。
type Options struct {
	// RestrictToLocalSubnet が false なら、接続元の範囲を確かめない（config.yaml で管理者が明示的に緩めた場合だけ。既定は true）。
	RestrictToLocalSubnet bool
	// Networks は親機のネットワークを読む関数。nil なら SystemNetworks（テストで差し替える）。
	Networks func() ([]LocalNet, error)
	// Hostnames は親機の名前を返す関数。nil なら OS から読む（テストで差し替える）。
	Hostnames func() []string
	// Now は時刻。nil なら time.Now（テストで差し替える）。
	Now func() time.Time
	// Log は断った接続を記録する先。nil なら slog.Warn（テストで差し替える）。
	Log func(msg string, args ...any)
}

// Guard は接続元と、開くときの名前を確かめる。
type Guard struct {
	restrict  bool
	networks  func() ([]LocalNet, error)
	hostnames func() []string
	now       func() time.Time

	mu           sync.RWMutex
	initialized  bool
	loopbackOnly bool // 管理者が「この端末のみ」に戻した（再起動の前から、親機自身の接続だけを受け付ける）
	local        []LocalNet
	sources      []Source
	names        map[string]bool // 管理者が登録した名前（小文字）
	machine      []string        // 親機の名前（小文字）

	rejects *rejectLog
}

// New は Guard を作り、親機のネットワークを 1 回読む。
func New(opts Options) (*Guard, error) {
	g := &Guard{
		restrict:  opts.RestrictToLocalSubnet,
		networks:  opts.Networks,
		hostnames: opts.Hostnames,
		now:       opts.Now,
		names:     map[string]bool{},
	}
	if g.networks == nil {
		g.networks = SystemNetworks
	}
	if g.hostnames == nil {
		g.hostnames = systemHostnames
	}
	if g.now == nil {
		g.now = time.Now
	}
	logf := opts.Log
	if logf == nil {
		logf = slog.Warn
	}
	g.rejects = newRejectLog(g.now, logf)
	if err := g.Refresh(); err != nil {
		return nil, err
	}
	return g, nil
}

// NewGuard は、実際の NIC と親機の名前から Guard を作る。
func NewGuard(restrictToLocalSubnet bool) (*Guard, error) {
	return New(Options{RestrictToLocalSubnet: restrictToLocalSubnet})
}

// Refresh は親機のネットワークと名前を読み直す（DHCP でアドレスが変わった・VPN のアダプターが増えた・減ったときに備える）。
//
// 読めなかったときは、前の範囲のまま続ける（エラーを返す）。
func (g *Guard) Refresh() error {
	nets, err := g.networks()
	if err != nil {
		return fmt.Errorf("ネットワーク情報を取得できません: %w", err)
	}
	local := localRanges(nets)
	machine := machineNames(g.hostnames())

	g.mu.Lock()
	changed := g.initialized && !sameLocal(g.local, local)
	g.local = local
	g.machine = machine
	g.initialized = true
	g.mu.Unlock()

	if changed {
		slog.Info("親機のネットワークが変わったため、接続を受け付ける範囲を読み直しました", "ranges", localText(local))
	}
	return nil
}

// Start は、親機のネットワークを interval ごとに読み直す。戻り値の関数で止める。
func (g *Guard) Start(ctx context.Context, interval time.Duration) func() {
	if interval <= 0 {
		interval = time.Minute
	}
	ctx, cancel := context.WithCancel(ctx)
	go func() {
		t := time.NewTicker(interval)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				if err := g.Refresh(); err != nil {
					slog.Warn("親機のネットワークを読み直せませんでした（前の範囲のまま続けます）", "error", err)
				}
			}
		}
	}()
	return cancel
}

func sameLocal(a, b []LocalNet) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Prefix != b[i].Prefix || a[i].Interface != b[i].Interface {
			return false
		}
	}
	return true
}

func localText(list []LocalNet) string {
	parts := make([]string, 0, len(list))
	for _, n := range list {
		parts = append(parts, n.Prefix.String()+"("+n.Interface+")")
	}
	return strings.Join(parts, ", ")
}

// parseRemote は接続元の文字列を IP にする。IPv4 を IPv6 の形で表したものは IPv4 にそろえ、
// ゾーン（fe80::1%3 の「3」。届いたインターフェース）は別に返す。
func parseRemote(s string) (netip.Addr, string, bool) {
	s = strings.TrimSpace(s)
	if strings.HasPrefix(s, "[") && strings.HasSuffix(s, "]") {
		s = s[1 : len(s)-1]
	}
	a, err := netip.ParseAddr(s)
	if err != nil {
		return netip.Addr{}, "", false
	}
	return a.WithZone("").Unmap(), a.Zone(), true
}

// parseIP は接続元の文字列を IP にする（ゾーンは除く）。
func parseIP(s string) (netip.Addr, bool) {
	a, _, ok := parseRemote(s)
	return a, ok
}

// Check は接続元の種類と、受け付けてよいかを返す。
func (g *Guard) Check(remoteIP string) (Kind, bool) {
	a, zone, ok := parseRemote(remoteIP)
	if !ok {
		// 判定できないものは断る（安全側に倒す）
		return "", false
	}
	// 親機自身からの接続は常に受け付ける（ログインは必要）
	if a.IsLoopback() {
		return KindLoopback, true
	}
	g.mu.RLock()
	defer g.mu.RUnlock()
	if g.loopbackOnly {
		return "", false
	}
	for _, n := range g.local {
		if n.Prefix.Contains(a) {
			return KindLocal, true
		}
	}
	// IPv6 のリンクローカル（fe80::）はルーターを越えて届かない。社内 LAN のアダプターに直接届いたものだけ、
	// 同じネットワークと扱う（親機の名前で開くと、この形の接続元になることがある）。VPN のアダプターに届いたものは扱わない
	if a.Is6() && a.IsLinkLocalUnicast() && zone != "" && g.lanZoneLocked(zone) {
		return KindLocal, true
	}
	for _, s := range g.sources {
		if s.Prefix.Contains(a) {
			return KindVPN, true
		}
	}
	if !g.restrict {
		return KindAny, true
	}
	return "", false
}

// lanZoneLocked は、ゾーン（インターフェースの名前か番号）が社内 LAN のアダプターかを返す。
func (g *Guard) lanZoneLocked(zone string) bool {
	for _, n := range g.local {
		if n.Interface == zone || (n.Index > 0 && strconv.Itoa(n.Index) == zone) {
			return true
		}
	}
	return false
}

// Allow は接続元 IP を受け付けてよいかを返す。
func (g *Guard) Allow(remoteIP string) bool {
	_, ok := g.Check(remoteIP)
	return ok
}

// SetLoopbackOnly は、この親機自身からの接続だけを受け付けるかを切り替える（すぐに効く）。
//
// 管理者が「この端末のみ」に戻したとき、待ち受けを変える再起動の前から、子機・VPN からの接続を断るために使う。
func (g *Guard) SetLoopbackOnly(on bool) {
	g.mu.Lock()
	g.loopbackOnly = on
	g.mu.Unlock()
}

// LoopbackOnly は、この親機自身からの接続だけを受け付けているかを返す。
func (g *Guard) LoopbackOnly() bool {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.loopbackOnly
}

// SetSources は、管理者が許可した VPN の接続元の範囲を入れ替える（すぐに効く。再起動はいらない）。
func (g *Guard) SetSources(list []Source) {
	cp := make([]Source, 0, len(list))
	for _, s := range list {
		if s.Prefix.IsValid() {
			cp = append(cp, Source{Prefix: s.Prefix.Masked(), Label: s.Label})
		}
	}
	g.mu.Lock()
	g.sources = cp
	g.mu.Unlock()
}

// Sources は、いま許可している VPN の接続元の範囲を返す。
func (g *Guard) Sources() []Source {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return append([]Source(nil), g.sources...)
}

// Range は「いま受け付けている範囲」の 1 行。
type Range struct {
	CIDR string `json:"cidr"`
	Kind Kind   `json:"kind"`
	// Label はインターフェースの名前（社内 LAN）か、管理者が付けた名前（VPN）。
	Label string `json:"label"`
}

// Ranges は、いま受け付けている範囲（親機自身・社内 LAN・VPN）を返す。
func (g *Guard) Ranges() []Range {
	out := []Range{
		{CIDR: "127.0.0.0/8", Kind: KindLoopback, Label: "この親機自身"},
		{CIDR: "::1/128", Kind: KindLoopback, Label: "この親機自身"},
	}
	g.mu.RLock()
	defer g.mu.RUnlock()
	if g.loopbackOnly {
		return out
	}
	var lanIfaces []string
	for _, n := range g.local {
		out = append(out, Range{CIDR: n.Prefix.String(), Kind: KindLocal, Label: n.Interface})
		if !slices.Contains(lanIfaces, n.Interface) {
			lanIfaces = append(lanIfaces, n.Interface)
		}
	}
	if len(lanIfaces) > 0 {
		out = append(out, Range{CIDR: "fe80::/10", Kind: KindLocal,
			Label: "IPv6 のリンクローカル（" + strings.Join(lanIfaces, "・") + " に直接届いたものだけ）"})
	}
	for _, s := range g.sources {
		out = append(out, Range{CIDR: s.Prefix.String(), Kind: KindVPN, Label: s.Label})
	}
	if !g.restrict {
		out = append(out, Range{CIDR: "*", Kind: KindAny,
			Label: "接続元を確かめない設定（config.yaml の network.restrict_to_local_subnet: false）"})
	}
	return out
}

// OverlapsLocal は、範囲が親機の社内 LAN の範囲と重なるかを返す（画面の案内に使う）。
func (g *Guard) OverlapsLocal(p netip.Prefix) bool {
	g.mu.RLock()
	defer g.mu.RUnlock()
	for _, n := range g.local {
		if n.Prefix.Overlaps(p) {
			return true
		}
	}
	return false
}

// RecentRejections は、最近断った接続（新しい順・最大 n 件）を返す。親機のアプリを起動し直すと消える。
func (g *Guard) RecentRejections(n int) []Rejection {
	return g.rejects.recent(n)
}

// RemoteIP はリクエストの接続元 IP を返す。
//
// ローカル版では X-Forwarded-For 等のヘッダは信用しない。
// 本製品はリバースプロキシを前提とせず、ヘッダを信用すると
// 接続元の詐称でサブネット制限を回避されるため。
func RemoteIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// DisplayIP は、画面とログに出す接続元の書き方（IPv4 を IPv6 の形で表したものは IPv4 に、ゾーンは除く）。
func DisplayIP(remoteIP string) string {
	if a, ok := parseIP(remoteIP); ok {
		return a.String()
	}
	return cleanText(remoteIP, 64)
}

// Middleware は、許可していない接続元と、登録していない名前（Host）での要求を断る。
//
// 画面（/api/ 以外）には、何をすればよいかを書いたページを、API には JSON を返す。
// 断った接続は、接続元・理由・パスを、回数を絞ってログに書く（大量の接続でログがあふれないように）。
func (g *Guard) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		remote := RemoteIP(r)
		if _, ok := g.Check(remote); !ok {
			ip := DisplayIP(remote)
			lanOff := g.LoopbackOnly()
			reason := ReasonOutside
			if lanOff {
				reason = ReasonLANOff
			}
			g.rejects.record(ip, reason, "", r.URL.Path)
			g.writeOutside(w, r, ip, lanOff)
			return
		}
		if !g.HostAllowed(r.Host) {
			ip := DisplayIP(remote)
			host := cleanText(NormalizeHost(r.Host), 100)
			g.rejects.record(ip, ReasonUnknownHost, host, r.URL.Path)
			g.writeUnknownHost(w, r, host)
			return
		}
		next.ServeHTTP(w, r)
	})
}
