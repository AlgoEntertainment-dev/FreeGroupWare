package netguard

import (
	"fmt"
	"strings"
	"testing"
)

// 開くときの名前（Host）の決まり（DNS リバインディングを防ぐ）。

func TestHostAllowlist(t *testing.T) {
	g := newTestGuard(t, true, officeNets()) // 親機の名前: OFFICE-PC・office-pc.example.local

	for _, h := range []string{
		"", "127.0.0.1:8765", "[::1]:8765", "192.168.10.20:8765", "[2001:db8:10:1::20]:8765",
		"localhost", "LOCALHOST:8765", "localhost.:8765",
		"office-pc", "OFFICE-PC:8765", "office-pc.local", "Office-PC.local.:8765",
		"office-pc.home.arpa", "office-pc.lan", "office-pc.example.local",
	} {
		if !g.HostAllowed(h) {
			t.Errorf("%q で開けません（数字のアドレス・localhost・親機の名前は、登録しなくても使える）", h)
		}
	}
	for _, h := range []string{
		"evil.example.com", "evil.example.com:8765", "office-pc.evil.com", "office-pc.local.evil.com",
		"office-pc-evil.local", "xoffice-pc", "office-pc.tail1234.ts.net", "127.0.0.1.nip.io", "localhost.evil.com",
	} {
		if g.HostAllowed(h) {
			t.Errorf("登録していない名前 %q で開けてしまいます", h)
		}
	}

	// 管理者が登録した名前（VPN の名前など）は、すぐに使える。外せば、すぐに使えない
	g.SetHostNames([]string{"office-pc.tail1234.ts.net", " Office-VPN.example.jp "})
	for _, h := range []string{"OFFICE-PC.TAIL1234.TS.NET:8765", "office-vpn.example.jp"} {
		if !g.HostAllowed(h) {
			t.Errorf("登録した名前 %q で開けません", h)
		}
	}
	if g.HostAllowed("evil.example.com") {
		t.Error("登録していない名前で開けてしまいます")
	}
	g.SetHostNames(nil)
	if g.HostAllowed("office-pc.tail1234.ts.net") {
		t.Error("外した名前で開けてしまいます")
	}
}

func TestParseHostName(t *testing.T) {
	ok := map[string]string{
		"office-pc.tail1234.ts.net":                       "office-pc.tail1234.ts.net",
		"http://Office-PC.Tail1234.ts.net:8765/login?x=1": "office-pc.tail1234.ts.net",
		"ｏｆｆｉｃｅ－ｐｃ．ｅｘａｍｐｌｅ．ｊｐ":                            "office-pc.example.jp",
		"vpn_gw.example.jp.":                              "vpn_gw.example.jp",
	}
	for in, want := range ok {
		got, err := ParseHostName(in)
		if err != nil || got != want {
			t.Errorf("%q: %q のはずが %q (%v)", in, want, got, err)
		}
	}
	bad := map[string]string{
		"":                                       "名前を入力",
		"localhost":                              "localhost",
		"192.168.1.20":                           "IP アドレス",
		"http://[::1]:8765/":                     "IP アドレス",
		"*.ts.net":                               "「*」",
		"-bad.example.jp":                        "使えない文字",
		"a..b":                                   "使えない文字",
		"bad!name.jp":                            "使えない文字",
		strings.Repeat("abcdefghij.", 24) + "jp": "長すぎ",
	}
	for in, want := range bad {
		got, err := ParseHostName(in)
		if err == nil {
			t.Errorf("%q を登録できてしまいました（%s）", in, got)
			continue
		}
		if !strings.Contains(err.Error(), want) {
			t.Errorf("%q の説明に「%s」がありません: %s", in, want, err)
		}
	}
}

func TestValidateHostsRejectsMachineNamesAndDuplicates(t *testing.T) {
	g := newTestGuard(t, true, officeNets())
	_, errs := g.ValidateHosts([]HostInput{
		{Name: "OFFICE-PC.local", Label: "親機"},
		{Name: "vpn.example.jp", Label: "VPN"},
		{Name: "http://VPN.example.jp:8765", Label: "重なり"},
		{Name: "x.example.jp", Label: ""},
	})
	got := map[string]string{}
	for _, e := range errs {
		got[fmt.Sprintf("%d.%s", e.Index, e.Field)] = e.Message
	}
	want := map[string]string{"0.name": "親機の名前", "2.name": "2 行目", "3.label": "説明を入れて"}
	if len(got) != len(want) {
		t.Fatalf("誤り: %v", got)
	}
	for k, sub := range want {
		if !strings.Contains(got[k], sub) {
			t.Errorf("%s の説明に「%s」がありません: %q", k, sub, got[k])
		}
	}
	many := make([]HostInput, MaxHosts+1)
	for i := range many {
		many[i] = HostInput{Name: fmt.Sprintf("pc%d.example.jp", i), Label: "拠点"}
	}
	if _, errs := g.ValidateHosts(many); len(errs) != 1 || errs[0].Field != "items" {
		t.Fatalf("登録できる数を超えたのに断りません: %+v", errs)
	}
}
