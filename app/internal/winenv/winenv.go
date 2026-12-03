// Package winenv は Windows 固有の設定（自動起動・ファイアウォール）を扱う。
//
// 方針
//   - ファイアウォール規則は「プライベートネットワーク」限定で作る。
//     パブリックには決して追加しない
//   - 受け付ける接続元は、社内 LAN（LocalSubnet）と、管理者が許可した VPN の接続元の範囲だけにする（remoteip）
//   - 管理者権限が無ければ自動実行せず、実行すべきコマンドを画面に表示して
//     手動実行を案内する（黙って失敗させない）
//   - 登録した名前は呼び出し側が控え、製品名の変更時に旧登録を削除する
package winenv

import (
	"context"
	"math/bits"
	"net/netip"
	"strings"
)

// AutostartInfo は自動起動の状態。
type AutostartInfo struct {
	Enabled bool `json:"enabled"`
	// Method は "task"（タスクスケジューラ）または "registry"（レジストリ）。
	Method string `json:"method"`
	Name   string `json:"name"`
}

// FirewallSpec は、親機のアプリへの通信を許可する規則の中身。
type FirewallSpec struct {
	// Name は規則の名前（表示名から作る）。
	Name string
	// Port は親機のアプリのポート（この番号だけを開ける）。
	Port int
	// VPNRanges は、管理者が許可した VPN の接続元の範囲（例 100.64.0.0/10）。社内 LAN（LocalSubnet）は必ず加える。
	VPNRanges []string
}

// FirewallResult はファイアウォール設定の結果。
type FirewallResult struct {
	// Applied が true なら自動で設定できた。
	Applied bool `json:"applied"`
	// Updated は、すでにあった規則の受け付ける接続元を直したか。
	Updated bool `json:"updated,omitempty"`
	// Removed は、規則を消したか。
	Removed bool `json:"removed,omitempty"`
	// RuleName は作成した（または作成すべき）規則名。
	RuleName string `json:"rule_name"`
	// RemoteIPs は、規則で受け付ける接続元（netsh の remoteip の値）。
	RemoteIPs string `json:"remote_ips,omitempty"`
	// ManualCommand は自動設定できなかった場合に、利用者へ提示するコマンド。
	ManualCommand string `json:"manual_command"`
	// Message は日本語の説明。
	Message string `json:"message"`
}

// Environment は OS 連携の窓口。
type Environment interface {
	// Platform は "windows" などの識別子を返す。
	Platform() string
	// Supported は現在の OS でこれらの機能を使えるかを返す。
	Supported() bool
	// IsElevated は管理者権限で動作しているかを返す。
	IsElevated() bool

	AutostartStatus(ctx context.Context, name string) (AutostartInfo, error)
	EnableAutostart(ctx context.Context, name, exePath string) error
	DisableAutostart(ctx context.Context, name string) error

	FirewallRuleExists(ctx context.Context, name string) (bool, error)
	// EnsureFirewallRule は、規則が無ければ作り、あれば受け付ける接続元・ポートを spec のとおりに直す。
	EnsureFirewallRule(ctx context.Context, spec FirewallSpec) (FirewallResult, error)
	// RemoveFirewallRule は規則を消す（社内 LAN への公開を止めたとき）。権限が無ければコマンドを返す。
	RemoveFirewallRule(ctx context.Context, name string) (FirewallResult, error)
	// FirewallRuleRemoteIPs は、同じ名前の規則ごとの、受け付ける接続元を読む（読むだけ。管理者権限はいらない）。
	// 規則が無い・読めないときは空。管理者が画面のコマンドで直したときも、画面に正しい状態を出すために使う。
	FirewallRuleRemoteIPs(ctx context.Context, name string) ([][]string, error)
}

// AutostartArgument は、ログオンの自動起動でアプリに渡す引数（窓もブラウザも開かずに動き始める）。
const AutostartArgument = "-background"

// AutostartTaskScript は、ログオンのときにアプリを起動するタスクを登録する PowerShell の命令を作る（インストーラと同じ登録の仕方）。
// その利用者だけ・対話のログオン・通常の権限（Limited）で動かし、実行の時間の上限を付けない
// （schtasks /Create の既定の「72 時間で止める」だと、動き続ける親機のアプリが 3 日で止まるため）。
// 名前と場所は、PowerShell の文字どおりの文字列（' で囲み、中の ' は 2 つ重ねる）として渡す。
func AutostartTaskScript(taskName, exePath string) string {
	return "$ErrorActionPreference='Stop';" +
		"$u=[System.Security.Principal.WindowsIdentity]::GetCurrent().Name;" +
		"$a=New-ScheduledTaskAction -Execute " + psQuote(exePath) + " -Argument " + psQuote(AutostartArgument) + ";" +
		"$t=New-ScheduledTaskTrigger -AtLogOn -User $u;" +
		"$p=New-ScheduledTaskPrincipal -UserId $u -LogonType Interactive -RunLevel Limited;" +
		"$s=New-ScheduledTaskSettingsSet -AllowStartIfOnBatteries -DontStopIfGoingOnBatteries -ExecutionTimeLimit ([TimeSpan]::Zero);" +
		"Register-ScheduledTask -TaskName " + psQuote(taskName) + " -Action $a -Trigger $t -Principal $p -Settings $s -Force | Out-Null"
}

// psQuote は、PowerShell の文字どおりの文字列にする（' で囲み、中の ' は 2 つ重ねる）。
func psQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }

// sanitizeName は OS へ渡す名前から、扱いに困る文字を取り除く。
//
// exec は shell を経由しないため注入の心配は小さいが、
// 引用符や制御文字が入ると netsh / schtasks の解釈が崩れるため落とす。
func sanitizeName(name string) string {
	cleaned := strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		switch r {
		case '"', '\'', '\\', '/', '|', '<', '>', '&', '%', '^', '`', '$':
			return -1
		}
		return r
	}, name)
	cleaned = strings.TrimSpace(cleaned)
	if cleaned == "" {
		cleaned = "gyomu"
	}
	const maxLen = 96
	if len(cleaned) > maxLen {
		cleaned = cleaned[:maxLen]
	}
	return cleaned
}

// LocalSubnet は、Windows ファイアウォールで「親機と同じネットワーク（社内 LAN）」を表す言葉（netsh の remoteip に書く）。
const LocalSubnet = "LocalSubnet"

// FirewallRemoteIPs は、規則で受け付ける接続元を並べる（先頭は LocalSubnet、続けて VPN の範囲。重なり・書式の誤りは除く）。
//
// 範囲は netip で読み直した形だけを使う（netsh の引数に、範囲以外の文字を入れないため）。
func FirewallRemoteIPs(vpnRanges []string) []string {
	out := []string{LocalSubnet}
	seen := map[string]bool{}
	for _, raw := range vpnRanges {
		p, err := netip.ParsePrefix(strings.TrimSpace(raw))
		if err != nil || p.Bits() == 0 {
			continue
		}
		s := p.Masked().String()
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

// RemoteIPValue は、netsh の remoteip= に書く値（例 LocalSubnet,100.64.0.0/10）。
func RemoteIPValue(vpnRanges []string) string {
	return strings.Join(FirewallRemoteIPs(vpnRanges), ",")
}

// FirewallAddArgs は、規則を新しく作る netsh の引数（exec にそのまま渡す。シェルは通さない）。
//
// profile=private に固定しているのが要点。パブリックネットワークで開放すると、外出先の Wi-Fi などで危険になる。
func FirewallAddArgs(spec FirewallSpec) []string {
	return []string{
		"advfirewall", "firewall", "add", "rule",
		"name=" + sanitizeName(spec.Name),
		"dir=in", "action=allow", "protocol=TCP",
		"localport=" + itoa(spec.Port),
		"remoteip=" + RemoteIPValue(spec.VPNRanges),
		"profile=private",
	}
}

// FirewallUpdateArgs は、すでにある同じ名前の規則の、受け付ける接続元・ポート・プロファイルを直す netsh の引数。
//
// 導入のとき（インストーラー）や前の版で作った規則にも、接続元の絞り込みを付け直す。
func FirewallUpdateArgs(spec FirewallSpec) []string {
	return []string{
		"advfirewall", "firewall", "set", "rule",
		"name=" + sanitizeName(spec.Name),
		"new",
		"protocol=TCP",
		"localport=" + itoa(spec.Port),
		"remoteip=" + RemoteIPValue(spec.VPNRanges),
		"profile=private",
	}
}

// FirewallDeleteArgs は、規則を消す netsh の引数。
func FirewallDeleteArgs(ruleName string) []string {
	return []string{"advfirewall", "firewall", "delete", "rule", "name=" + sanitizeName(ruleName)}
}

// commandLine は、利用者に見せる netsh のコマンドの文字列（name の値は " で囲む）。
func commandLine(args []string) string {
	parts := make([]string, 0, len(args)+1)
	parts = append(parts, "netsh")
	for _, a := range args {
		if v, ok := strings.CutPrefix(a, "name="); ok {
			a = `name="` + v + `"`
		}
		parts = append(parts, a)
	}
	return strings.Join(parts, " ")
}

// FirewallCommand は、規則を作るコマンド（管理者として実行してもらう）。
func FirewallCommand(spec FirewallSpec) string { return commandLine(FirewallAddArgs(spec)) }

// FirewallUpdateCommand は、すでにある規則の受け付ける接続元を直すコマンド。
func FirewallUpdateCommand(spec FirewallSpec) string { return commandLine(FirewallUpdateArgs(spec)) }

// FirewallRemoveCommand は規則を削除するコマンドを返す。
func FirewallRemoveCommand(ruleName string) string { return commandLine(FirewallDeleteArgs(ruleName)) }

// ParseFirewallRemoteIPs は、netsh advfirewall firewall show rule の出力から、規則ごとの受け付ける接続元（RemoteIP）を読む。
//
// 見出しの言葉は Windows の表示の言語で変わる（RemoteIP・リモート IP）ため、言葉では探さない。
// 規則ごとに「…IP:」の行が LocalIP・RemoteIP の順に 2 つ並ぶので、2 つめを読む（規則の区切りは「----」の行）。
// 値は FirewallRemoteIPs と同じ書き方にそろえる（netsh のマスクの書き方 100.64.0.0/255.192.0.0 も 100.64.0.0/10 にする）。
func ParseFirewallRemoteIPs(out string) [][]string {
	var lists [][]string
	ipLines := 0
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(strings.ReplaceAll(line, "：", ":"))
		if len(line) >= 10 && strings.Trim(line, "-") == "" {
			ipLines = 0 // 次の規則
			continue
		}
		label, value, ok := strings.Cut(line, ":")
		if !ok || !strings.HasSuffix(strings.ToUpper(strings.TrimSpace(label)), "IP") {
			continue
		}
		ipLines++
		if ipLines != 2 {
			continue
		}
		list := []string{}
		for _, v := range strings.Split(value, ",") {
			if v = strings.TrimSpace(v); v != "" {
				list = append(list, normalizeRemoteEntry(v))
			}
		}
		lists = append(lists, list)
	}
	return lists
}

// NormalizeRemoteIPs は、受け付ける接続元の並びを、比べられる書き方にそろえる（画面に出すとき）。
func NormalizeRemoteIPs(list []string) []string {
	out := make([]string, 0, len(list))
	for _, s := range list {
		out = append(out, normalizeRemoteEntry(s))
	}
	return out
}

// SameRemoteIPs は、受け付ける接続元の並びが（順番を問わず）同じかを返す。
func SameRemoteIPs(got, wanted []string) bool {
	set := func(list []string) map[string]bool {
		m := make(map[string]bool, len(list))
		for _, s := range list {
			m[normalizeRemoteEntry(s)] = true
		}
		return m
	}
	a, b := set(got), set(wanted)
	if len(a) != len(b) {
		return false
	}
	for k := range a {
		if !b[k] {
			return false
		}
	}
	return true
}

// normalizeRemoteEntry は、受け付ける接続元 1 つを、比べられる書き方にそろえる（読めないものは小文字にするだけ）。
func normalizeRemoteEntry(s string) string {
	s = strings.TrimSpace(s)
	if strings.EqualFold(s, LocalSubnet) {
		return LocalSubnet
	}
	if addr, mask, ok := strings.Cut(s, "/"); ok {
		if m, err := netip.ParseAddr(mask); err == nil && m.Is4() {
			if n, ok := maskBits(m); ok {
				if a, err := netip.ParseAddr(addr); err == nil {
					if p, err := a.Prefix(n); err == nil {
						return p.String()
					}
				}
			}
		}
		if p, err := netip.ParsePrefix(s); err == nil {
			return p.Masked().String()
		}
		return strings.ToLower(s)
	}
	if a, err := netip.ParseAddr(s); err == nil {
		return netip.PrefixFrom(a, a.BitLen()).String()
	}
	return strings.ToLower(s)
}

// maskBits は、255.192.0.0 のようなマスクを「/」のあとの数字（10）にする（連続していないマスクは扱わない）。
func maskBits(m netip.Addr) (int, bool) {
	b := m.As4()
	v := uint32(b[0])<<24 | uint32(b[1])<<16 | uint32(b[2])<<8 | uint32(b[3])
	n := bits.LeadingZeros32(^v)
	if n < 32 && v<<uint(n) != 0 {
		return 0, false
	}
	return n, true
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}
