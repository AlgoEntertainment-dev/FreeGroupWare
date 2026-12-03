package netguard

import (
	"errors"
	"fmt"
	"sort"
	"strings"
)

// 開くときの名前（Host）の決まり（DNS リバインディングを防ぐ）。
//
// 攻撃者は、自分の名前（evil.example.com）を親機の IP に向け直すと、ブラウザからは「同じサイト」に見えるため、
// 別のサイトの画面から親機の API を呼び、応答を読める。登録していない名前での要求を断ると、これが成り立たない。
//   - 数字のアドレス（IP アドレス）・localhost・名前の無い要求は、いつでも受け付ける（名前を向け直す余地が無い）
//   - 親機の名前（Windows のコンピューター名）と、それにインターネットで取れない末尾（.local など）が付いた名前も受け付ける
//   - それ以外（VPN の名前など）は、管理者が「使ってよい名前」に登録したものだけ

// MaxHosts は「使ってよい名前」に登録できる数。
const MaxHosts = 32

// localSuffixes は、インターネットで取れない名前の末尾（mDNS・家庭内・社内向けに予約されたもの）。
// 親機の名前にこれ（または「何か.これ」）が付いた名前は、登録しなくても使える。
var localSuffixes = []string{"local", "lan", "home", "home.arpa", "localdomain", "internal", "intranet", "corp"}

// HostInput は、画面から受け取った名前 1 つ分（確かめる前）。
type HostInput struct {
	Name  string
	Label string
}

// AllowedHost は、管理者が登録した名前 1 つ分。
type AllowedHost struct {
	Name  string
	Label string
}

// NormalizeHost は、Host 見出しから名前だけを取り出す（小文字にし、番号・[ ]・末尾の「.」を除く）。
func NormalizeHost(hostport string) string {
	h := strings.ToLower(strings.TrimSpace(hostport))
	if h == "" {
		return ""
	}
	if strings.HasPrefix(h, "[") {
		if i := strings.Index(h, "]"); i > 0 {
			return h[1:i]
		}
		return h
	}
	if strings.Count(h, ":") == 1 {
		h = h[:strings.LastIndex(h, ":")]
	}
	return strings.TrimSuffix(h, ".")
}

var (
	errHostEmpty    = errors.New("名前を入力してください（例: office-pc.tail1234.ts.net）。")
	errHostIP       = errors.New("数字のアドレス（IP アドレス）は、登録しなくても使えます。")
	errHostLocal    = errors.New("localhost は、登録しなくても使えます。")
	errHostWildcard = errors.New("「*」は使えません。名前を 1 つずつ登録してください。")
	errHostSyntax   = errors.New("名前に使えない文字があります。使えるのは英字・数字・「-」・「_」・「.」です（例: office-pc.tail1234.ts.net）。")
	errHostLong     = errors.New("名前が長すぎます（253 文字まで）。")
)

// ParseHostName は、管理者が登録する名前 1 つを確かめ、そろえた形（小文字）にする。
//
// ブラウザのアドレス（http://名前:8765/）を貼り付けても、名前だけを取り出す。
func ParseHostName(input string) (string, error) {
	s := strings.ToLower(normalizeInput(input))
	if i := strings.Index(s, "://"); i >= 0 {
		s = s[i+3:]
	}
	if i := strings.IndexAny(s, "/?#"); i >= 0 {
		s = s[:i]
	}
	if i := strings.LastIndex(s, "@"); i >= 0 {
		s = s[i+1:]
	}
	s = NormalizeHost(s)
	switch {
	case s == "":
		return "", errHostEmpty
	case s == "localhost":
		return "", errHostLocal
	case strings.Contains(s, "*"):
		return "", errHostWildcard
	}
	if _, ok := parseIP(s); ok {
		return "", errHostIP
	}
	if len(s) > 253 {
		return "", errHostLong
	}
	for _, label := range strings.Split(s, ".") {
		if label == "" || len(label) > 63 || strings.HasPrefix(label, "-") || strings.HasSuffix(label, "-") {
			return "", errHostSyntax
		}
		for _, r := range label {
			if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-' || r == '_') {
				return "", errHostSyntax
			}
		}
	}
	return s, nil
}

// ValidateHosts は、画面から受け取った名前の一覧を確かめる。
func (g *Guard) ValidateHosts(in []HostInput) ([]AllowedHost, []FieldError) {
	if len(in) > MaxHosts {
		return nil, []FieldError{{Index: -1, Field: "items",
			Message: fmt.Sprintf("登録できる名前は %d 個までです。使っていない名前を外してください。", MaxHosts)}}
	}
	var errs []FieldError
	out := make([]AllowedHost, 0, len(in))
	seen := map[string]int{}
	for i, item := range in {
		name, nerr := ParseHostName(item.Name)
		if nerr == nil {
			if j, dup := seen[name]; dup {
				nerr = fmt.Errorf("同じ名前（%s）が %d 行目にもあります。", name, j+1)
			} else if g.IsMachineName(name) {
				nerr = errors.New("この名前は親機の名前なので、登録しなくても使えます。")
			} else {
				seen[name] = i
			}
		}
		if nerr != nil {
			errs = append(errs, FieldError{Index: i, Field: "name", Message: nerr.Error()})
		}
		label, lerr := cleanLabel(item.Label, "何の名前かが分かる説明を入れてください（例: Tailscale の名前）。")
		if lerr != nil {
			errs = append(errs, FieldError{Index: i, Field: "label", Message: lerr.Error()})
		}
		if nerr == nil && lerr == nil {
			out = append(out, AllowedHost{Name: name, Label: label})
		}
	}
	if len(errs) > 0 {
		return nil, errs
	}
	return out, nil
}

// SetHostNames は、管理者が登録した名前を入れ替える（すぐに効く）。
func (g *Guard) SetHostNames(names []string) {
	m := make(map[string]bool, len(names))
	for _, n := range names {
		if n = NormalizeHost(n); n != "" {
			m[n] = true
		}
	}
	g.mu.Lock()
	g.names = m
	g.mu.Unlock()
}

// HostNames は、管理者が登録した「使ってよい名前」を返す（社内 LAN の HTTPS の証明書に入れる。並びは名前の順）。
func (g *Guard) HostNames() []string {
	g.mu.RLock()
	out := make([]string, 0, len(g.names))
	for n := range g.names {
		out = append(out, n)
	}
	g.mu.RUnlock()
	sort.Strings(out)
	return out
}

// machineNames は親機の名前を小文字にそろえる（ドメイン付きの名前なら、先頭の部分も加える）。
func machineNames(in []string) []string {
	set := map[string]bool{}
	for _, raw := range in {
		n := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(raw)), ".")
		if n == "" {
			continue
		}
		set[n] = true
		if i := strings.IndexByte(n, '.'); i > 0 {
			set[n[:i]] = true
		}
	}
	out := make([]string, 0, len(set))
	for n := range set {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// MachineNames は、登録しなくても使える親機の名前を返す（画面の案内に使う）。
func (g *Guard) MachineNames() []string {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return append([]string(nil), g.machine...)
}

// IsMachineName は、名前が親機の名前（または、それにインターネットで取れない末尾が付いた名前）かを返す。
func (g *Guard) IsMachineName(name string) bool {
	h := NormalizeHost(name)
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.machineMatchLocked(h)
}

func (g *Guard) machineMatchLocked(h string) bool {
	for _, m := range g.machine {
		if h == m {
			return true
		}
		rest, ok := strings.CutPrefix(h, m+".")
		if !ok {
			continue
		}
		for _, s := range localSuffixes {
			if rest == s || strings.HasSuffix(rest, "."+s) {
				return true
			}
		}
	}
	return false
}

// HostAllowed は、この名前（Host 見出し）で開いてよいかを返す。
func (g *Guard) HostAllowed(hostHeader string) bool {
	h := NormalizeHost(hostHeader)
	if h == "" || h == "localhost" {
		return true
	}
	if _, ok := parseIP(h); ok {
		return true
	}
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.names[h] || g.machineMatchLocked(h)
}
