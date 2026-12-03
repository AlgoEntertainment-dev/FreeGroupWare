package netguard

import (
	"errors"
	"fmt"
	"net/netip"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Source は、管理者が許可した VPN の接続元の範囲 1 つ分。
type Source struct {
	Prefix netip.Prefix
	Label  string
}

// SourceInput は、画面から受け取った範囲 1 つ分（確かめる前）。
type SourceInput struct {
	CIDR  string
	Label string
}

// FieldError は、一覧の何行目のどの項目が正しくないか（利用者向けの日本語）。
type FieldError struct {
	// Index は 0 から数えた行。一覧全体の誤りは -1。
	Index int
	// Field は "cidr"・"label"・"name"・"items"。
	Field   string
	Message string
}

// VPN の接続元の範囲の決まり。
//
//   - 登録できるのは、インターネットでは使われない範囲だけ（10/8・172.16/12・192.168/16・100.64/10・fc00::/7）。
//     インターネット上のアドレスを登録すると、ルーターの設定の誤りなどで外から届いたときに入口が開いてしまうため
//   - 広さの下限は、よく使われる VPN の範囲でいちばん広いものに合わせる（IPv4 は Tailscale の 100.64.0.0/10、
//     IPv6 は ULA の 1 つの組織分の /48）。それより広い範囲は、ほぼ入力の誤りで、来客用の無線 LAN などを巻き込むため
//   - 親機自身（127.・::1）はもとから受け付けるため登録させない。リンクローカル・マルチキャスト・:: は接続元にならない
const (
	// MaxSources は登録できる範囲の数（VPN の製品 2〜3 個分に十分で、一覧を画面で見渡せる数）。
	MaxSources = 32
	// MaxLabelRunes は範囲・名前に付ける説明の長さ。
	MaxLabelRunes = 40
	// MinIPv4Bits は IPv4 の範囲の「/」のあとの数字の下限（100.64.0.0/10 まで）。
	MinIPv4Bits = 10
	// MinIPv6Bits は IPv6 の範囲の「/」のあとの数字の下限（/48 まで）。
	MinIPv6Bits = 48
)

var (
	privateV4 = []netip.Prefix{
		netip.MustParsePrefix("10.0.0.0/8"),
		netip.MustParsePrefix("172.16.0.0/12"),
		netip.MustParsePrefix("192.168.0.0/16"),
		netip.MustParsePrefix("100.64.0.0/10"),
	}
	privateV6 = netip.MustParsePrefix("fc00::/7")

	specialRanges = []struct {
		prefix netip.Prefix
		msg    string
	}{
		{netip.MustParsePrefix("127.0.0.0/8"), "127. で始まる範囲は、この親機自身です。はじめから受け付けているため、登録はいりません。"},
		{netip.MustParsePrefix("::1/128"), "::1 は、この親機自身です。はじめから受け付けているため、登録はいりません。"},
		{netip.MustParsePrefix("169.254.0.0/16"), "169.254. で始まる範囲（自動で割り当てられるアドレス）は登録できません。"},
		{netip.MustParsePrefix("fe80::/10"), "fe80: で始まる範囲（リンクローカル）は登録できません。"},
		{netip.MustParsePrefix("224.0.0.0/4"), "マルチキャストの範囲（224.〜239. で始まる範囲）は登録できません。"},
		{netip.MustParsePrefix("ff00::/8"), "マルチキャストの範囲（ff で始まる範囲）は登録できません。"},
		{netip.MustParsePrefix("0.0.0.0/8"), "0. で始まる範囲は登録できません。"},
		{netip.MustParsePrefix("::/128"), ":: は登録できません。"},
		{netip.MustParsePrefix("240.0.0.0/4"), "240. 以上で始まる範囲は登録できません。"},
	}
)

var (
	errSourceEmpty  = errors.New("範囲を入力してください（例: 100.64.0.0/10）。")
	errSourceSyntax = errors.New("範囲の書き方が正しくありません。192.168.100.0/24 のように「アドレス/数字」で、" +
		"1 つのアドレスだけなら 192.168.100.10 のように入力してください。")
	errSourceAll = errors.New("すべての接続元（/0）は登録できません。VPN の接続元の範囲だけを登録してください。")
	errTooBroad4 = fmt.Errorf("範囲が広すぎます。「/」のあとの数字は %d〜32 にしてください"+
		"（数字が小さいほど広くなります。例: 192.168.100.0/24 は 256 個）。", MinIPv4Bits)
	errTooBroad6 = fmt.Errorf("範囲が広すぎます。IPv6 の「/」のあとの数字は %d〜128 にしてください。", MinIPv6Bits)
	errPublic4   = errors.New("インターネット上のアドレス（グローバルアドレス）は登録できません。" +
		"VPN の接続元の範囲は、ふつう 10.・172.16.〜172.31.・192.168.・100.64.〜100.127. のどれかで始まります。VPN の管理画面で確かめてください。")
	errPublic6 = errors.New("インターネット上の IPv6 アドレスは登録できません。登録できるのは fd で始まる範囲など（fc00::/7 の中）だけです。")
)

// ParseSource は、VPN の接続元の範囲 1 つを確かめ、そろえた形（例 192.168.100.0/24）にする。
//
// 1 つのアドレスは /32（IPv6 は /128）として扱う。範囲の途中のアドレス（192.168.100.5/24）は範囲の先頭にそろえる。
// 全角の数字・記号は半角にそろえる。
func ParseSource(input string) (netip.Prefix, error) {
	s := normalizeInput(input)
	if s == "" {
		return netip.Prefix{}, errSourceEmpty
	}
	var p netip.Prefix
	if strings.Contains(s, "/") {
		pp, err := netip.ParsePrefix(s)
		if err != nil {
			return netip.Prefix{}, errSourceSyntax
		}
		p = pp
	} else {
		a, err := netip.ParseAddr(s)
		if err != nil || a.Zone() != "" {
			return netip.Prefix{}, errSourceSyntax
		}
		p = netip.PrefixFrom(a, a.BitLen())
	}
	// IPv4 を IPv6 の形で書いた範囲（::ffff:192.168.100.0/120）は、IPv4 の範囲にそろえる
	if p.Addr().Is4In6() {
		if p.Bits() < 96 {
			return netip.Prefix{}, errTooBroad4
		}
		p = netip.PrefixFrom(p.Addr().Unmap(), p.Bits()-96)
	}
	p = p.Masked()
	if p.Bits() == 0 {
		return netip.Prefix{}, errSourceAll
	}
	if p.Addr().Is4() {
		return checkSourceRange(p, privateV4, MinIPv4Bits, errTooBroad4, errPublic4)
	}
	return checkSourceRange(p, []netip.Prefix{privateV6}, MinIPv6Bits, errTooBroad6, errPublic6)
}

func checkSourceRange(p netip.Prefix, allowed []netip.Prefix, minBits int, tooBroad, public error) (netip.Prefix, error) {
	for _, b := range allowed {
		if b.Bits() <= p.Bits() && b.Contains(p.Addr()) {
			if p.Bits() < minBits {
				return netip.Prefix{}, tooBroad
			}
			return p, nil
		}
	}
	// 登録できる範囲をまるごと含むほど広い（例 10.0.0.0/7・100.0.0.0/8）
	for _, b := range allowed {
		if p.Bits() < b.Bits() && p.Contains(b.Addr()) {
			return netip.Prefix{}, tooBroad
		}
	}
	for _, sp := range specialRanges {
		if sp.prefix.Overlaps(p) {
			return netip.Prefix{}, errors.New(sp.msg)
		}
	}
	return netip.Prefix{}, public
}

// ValidateSources は、画面から受け取った一覧を確かめる。誤りがあれば、行と項目ごとの説明を返す。
func ValidateSources(in []SourceInput) ([]Source, []FieldError) {
	if len(in) > MaxSources {
		return nil, []FieldError{{Index: -1, Field: "items",
			Message: fmt.Sprintf("登録できる範囲は %d 個までです。使っていない範囲を外してください。", MaxSources)}}
	}
	var errs []FieldError
	out := make([]Source, 0, len(in))
	seen := map[netip.Prefix]int{}
	for i, item := range in {
		p, perr := ParseSource(item.CIDR)
		if perr == nil {
			if j, dup := seen[p]; dup {
				perr = fmt.Errorf("同じ範囲（%s）が %d 行目にもあります。", p, j+1)
			} else {
				seen[p] = i
			}
		}
		if perr != nil {
			errs = append(errs, FieldError{Index: i, Field: "cidr", Message: perr.Error()})
		}
		label, lerr := cleanLabel(item.Label, "何の範囲かが分かる名前を入れてください（例: Tailscale、本社のルーターの VPN）。")
		if lerr != nil {
			errs = append(errs, FieldError{Index: i, Field: "label", Message: lerr.Error()})
		}
		if perr == nil && lerr == nil {
			out = append(out, Source{Prefix: p, Label: label})
		}
	}
	if len(errs) > 0 {
		return nil, errs
	}
	return out, nil
}

// cleanLabel は説明の文字列を整える（前後の空白・制御文字を除き、長さを確かめる）。
func cleanLabel(s, emptyMsg string) (string, error) {
	s = strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, s))
	if s == "" {
		return "", errors.New(emptyMsg)
	}
	if utf8.RuneCountInString(s) > MaxLabelRunes {
		return "", fmt.Errorf("名前は %d 文字までにしてください。", MaxLabelRunes)
	}
	return s, nil
}

// normalizeInput は、全角の英数字・記号を半角にし、空白を除く（日本語入力のまま打った範囲・名前を受け付けるため）。
func normalizeInput(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 0xFF01 && r <= 0xFF5E:
			b.WriteRune(r - 0xFEE0)
		case r == '　' || unicode.IsSpace(r):
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// cleanText は、ログと画面に出す文字列から制御文字を除き、長さを切り詰める。
func cleanText(s string, max int) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, s)
	if utf8.RuneCountInString(s) > max {
		return string([]rune(s)[:max]) + "…"
	}
	return s
}
