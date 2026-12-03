package winenv

import (
	"reflect"
	"strings"
	"testing"
)

// ファイアウォールの規則は、プライベートネットワークの、社内 LAN（LocalSubnet）と許可した VPN の範囲からの、
// アプリのポートだけを開ける（この PC では管理者の netsh を動かせないため、組み立てる引数を確かめる）。
func TestFirewallArgsLimitToLocalSubnetAndVPNRanges(t *testing.T) {
	spec := FirewallSpec{
		Name: `業務アプリ"&`,
		Port: 8765,
		VPNRanges: []string{
			"100.64.0.0/10",
			" 192.168.100.0/24",
			"100.64.0.0/10",       // 重なり
			"not-a-range",         // 書式の誤り（引数に入れない）
			"fd7a:115c:a1e0::/48", // IPv6
			"0.0.0.0/0",           // すべて（入れない）
			"192.168.100.7/24",    // 途中のアドレス → 範囲の先頭にそろい、重なりとして除く
			"x remoteip=any",      // 引数の注入（入れない）
		},
	}
	wantRemote := "remoteip=LocalSubnet,100.64.0.0/10,192.168.100.0/24,fd7a:115c:a1e0::/48"

	add := FirewallAddArgs(spec)
	wantAdd := []string{
		"advfirewall", "firewall", "add", "rule",
		"name=業務アプリ", "dir=in", "action=allow", "protocol=TCP",
		"localport=8765", wantRemote, "profile=private",
	}
	if !reflect.DeepEqual(add, wantAdd) {
		t.Fatalf("規則を作る引数:\n got %q\nwant %q", add, wantAdd)
	}

	upd := FirewallUpdateArgs(spec)
	wantUpd := []string{
		"advfirewall", "firewall", "set", "rule", "name=業務アプリ",
		"new", "protocol=TCP", "localport=8765", wantRemote, "profile=private",
	}
	if !reflect.DeepEqual(upd, wantUpd) {
		t.Fatalf("規則を直す引数:\n got %q\nwant %q", upd, wantUpd)
	}

	del := FirewallDeleteArgs(spec.Name)
	if !reflect.DeepEqual(del, []string{"advfirewall", "firewall", "delete", "rule", "name=業務アプリ"}) {
		t.Fatalf("規則を消す引数: %q", del)
	}

	for _, args := range [][]string{add, upd} {
		joined := strings.Join(args, " ")
		if strings.Contains(joined, "public") || strings.Contains(joined, "domain") || strings.Contains(joined, "any") {
			t.Errorf("パブリック・すべての接続元を開ける引数があります: %s", joined)
		}
	}
}

// netsh の show rule の出力から、規則の受け付ける接続元を読む（表示の言語によらない。netsh のマスクの書き方も読む）。
// 英語の出力は、この PC の netsh の実際の書式（Rule Name・RemoteIP の行）に合わせた。
func TestParseFirewallRemoteIPs(t *testing.T) {
	english := "\r\nRule Name:                            業務アプリ\r\n" +
		"----------------------------------------------------------------------\r\n" +
		"Enabled:                              Yes\r\n" +
		"Direction:                            In\r\n" +
		"Profiles:                             Private\r\n" +
		"Grouping:                             \r\n" +
		"LocalIP:                              Any\r\n" +
		"RemoteIP:                             LocalSubnet,100.64.0.0/255.192.0.0,192.168.100.200/255.255.255.255,fd7a:115c:a1e0::/48\r\n" +
		"Protocol:                             TCP\r\n" +
		"LocalPort:                            8765\r\n" +
		"RemotePort:                           Any\r\n" +
		"Edge traversal:                       No\r\n" +
		"Action:                               Allow\r\nOk.\r\n"
	got := ParseFirewallRemoteIPs(english)
	want := [][]string{{"LocalSubnet", "100.64.0.0/10", "192.168.100.200/32", "fd7a:115c:a1e0::/48"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("英語の表示:\n got %q\nwant %q", got, want)
	}
	if !SameRemoteIPs(got[0], FirewallRemoteIPs([]string{"192.168.100.200/32", "fd7a:115c:a1e0::/48", "100.64.0.0/10"})) {
		t.Fatal("順番が違うだけで、違うと判断しました")
	}
	if SameRemoteIPs(got[0], FirewallRemoteIPs([]string{"100.64.0.0/10"})) {
		t.Fatal("範囲が多い規則を、同じと判断しました")
	}

	// 日本語の表示。同じ名前の規則が 2 つ（導入のときに作った、接続元を絞っていない規則が残っている）
	japanese := "規則名:                               業務アプリ\n" +
		"----------------------------------------------------------------------\n" +
		"有効:                                 はい\n" +
		"ローカル IP:                          任意\n" +
		"リモート IP:                          LocalSubnet\n" +
		"プロトコル:                           TCP\n" +
		"\n規則名:                               業務アプリ\n" +
		"----------------------------------------------------------------------\n" +
		"ローカル IP:                          任意\n" +
		"リモート IP:                          任意\n" +
		"OK\n"
	got = ParseFirewallRemoteIPs(japanese)
	if len(got) != 2 || !SameRemoteIPs(got[0], FirewallRemoteIPs(nil)) || SameRemoteIPs(got[1], FirewallRemoteIPs(nil)) {
		t.Fatalf("日本語の表示: %q", got)
	}

	if got := ParseFirewallRemoteIPs("No rules match the specified criteria.\r\n"); len(got) != 0 {
		t.Fatalf("規則が無いのに読めました: %q", got)
	}
	// 連続していないマスクは /8 と読まない（違うと判断する）
	if SameRemoteIPs([]string{"LocalSubnet", "10.0.0.0/255.0.255.0"}, []string{"LocalSubnet", "10.0.0.0/8"}) {
		t.Fatal("連続していないマスクを /8 と読みました")
	}
}

// VPN の範囲が無ければ、社内 LAN（LocalSubnet）だけ。
func TestFirewallRemoteIPsWithoutVPN(t *testing.T) {
	if got := RemoteIPValue(nil); got != "LocalSubnet" {
		t.Fatalf("VPN の範囲が無いときの remoteip: %q", got)
	}
	spec := FirewallSpec{Name: "gyomu", Port: 8890}
	if got := FirewallCommand(spec); got != `netsh advfirewall firewall add rule name="gyomu" dir=in action=allow protocol=TCP localport=8890 remoteip=LocalSubnet profile=private` {
		t.Fatalf("画面に出すコマンド: %s", got)
	}
	if got := FirewallUpdateCommand(FirewallSpec{Name: "gyomu", Port: 8890, VPNRanges: []string{"100.64.0.0/10"}}); got != `netsh advfirewall firewall set rule name="gyomu" new protocol=TCP localport=8890 remoteip=LocalSubnet,100.64.0.0/10 profile=private` {
		t.Fatalf("画面に出す、規則を直すコマンド: %s", got)
	}
	if got := FirewallRemoveCommand("gyomu"); got != `netsh advfirewall firewall delete rule name="gyomu"` {
		t.Fatalf("画面に出す、規則を消すコマンド: %s", got)
	}
}
