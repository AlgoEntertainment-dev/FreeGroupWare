package backup_test

// バックアップの保存先に NAS（\\サーバー\共有）や、NAS につないだドライブ（Z: など）を入れたとき、許可した場所かを、その場所に触れる前に決める
//。

import (
	"context"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"gyomu/app/internal/backup"
	"gyomu/app/internal/datalocation"
)

// recSys は、置けない場所・ドライブの種類・空きを調べる環境の差し替え（呼ばれた場所を記録する）。
type recSys struct{ calls *[]string }

func (s recSys) note(what, p string) { *s.calls = append(*s.calls, what+" "+p) }
func (s recSys) DriveType(p string) (datalocation.DriveKind, error) {
	s.note("DriveType", p)
	return datalocation.DriveFixed, nil
}
func (s recSys) ExternalBus(p string) (bool, error)  { s.note("ExternalBus", p); return false, nil }
func (s recSys) FileSystem(p string) (string, error) { s.note("FileSystem", p); return "NTFS", nil }
func (s recSys) FreeBytes(p string) (uint64, error)  { s.note("FreeBytes", p); return 100 << 30, nil }
func (s recSys) SharedFolders() ([]string, error)    { s.note("SharedFolders", ""); return nil, nil }
func (s recSys) Env(string) string                   { return "" }

// 許可していない NAS の場所は、どこにも触れずに断る（ドライブを調べる・空きを調べる・置けない場所の決まり・つないだ先・存在・すでにある
// バックアップ・試しの書き込みのどれも呼ばない。触れると、Windows がその機械へ利用者の資格情報を送ってしまうため）。
// 許可した NAS の場所は、これまでどおり調べる。
func TestUNCDestinationIsCheckedAgainstTheAllowlistBeforeAnyAccess(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	var touched []string
	note := func(what, p string) { touched = append(touched, what+" "+p) }
	m := e.destManager(func(o *backup.Options) {
		o.VolumeProbe = func(p string) (backup.VolumeInfo, error) {
			note("VolumeProbe", p)
			return backup.VolumeInfo{Path: p, Root: `\\nas.invalid\backup\`, Kind: "remote"}, nil
		}
		o.FreeBytes = func(p string) (uint64, error) { note("FreeBytes", p); return 100 << 30, nil }
	})
	defer backup.SetDestinationAccessHookForTest(func(p string) { note("access", p) })()
	o := backup.DestinationOptions{System: recSys{calls: &touched}, NetworkTarget: func(d string) (string, bool) { note("NetworkTarget", d); return "", false }}

	for _, unc := range []string{`\\attacker.invalid\share\バックアップ`, `\\attacker.invalid\share`, `//attacker.invalid/share/x`} {
		touched = nil
		chk := m.CheckDestination(ctx, unc, o)
		if chk.OK || chk.Tested || chk.Media != backup.MediaNetwork || destLevel(chk, "media") != backup.CheckNG ||
			!strings.Contains(destMessage(chk, "media"), "allowed_network_paths") {
			t.Errorf("%s: %+v", unc, chk)
		}
		if len(touched) != 0 {
			t.Errorf("%s: 許可していない NAS の場所に触れました: %v", unc, touched)
		}
	}

	// 許可した NAS の場所は、ドライブの種類などを調べる（書き込みは試さない）
	touched = nil
	allowed := o
	allowed.AllowedNetwork, allowed.SkipTests = []string{`\\nas.invalid\backup`}, true
	if chk := m.CheckDestination(ctx, `\\nas.invalid\backup\バックアップ`, allowed); destLevel(chk, "media") != backup.CheckOK || len(touched) == 0 {
		t.Errorf("許可した NAS: %+v（調べた場所 %v）", chk, touched)
	}
}

// NAS につないだドライブ（Z: など）も、NAS と同じく、許可した場所かを、その場所に触れる前に決める（ドライブがつないだ先は、この PC の中の
// 情報だけで求める。NetworkTarget）。許可していない場所につないだドライブ・つないだ先の分からないネットワークのドライブは、どこにも
// 触れずに断る（名前の問い合わせ・SMB の接続をしない）。許可した NAS につないだドライブは、つないだ先で決めて、これまでどおり調べる。
func TestMappedDriveIsCheckedAgainstTheAllowlistBeforeAnyAccess(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	var touched, asked []string
	note := func(what, p string) { touched = append(touched, what+" "+p) }
	m := e.destManager(func(o *backup.Options) {
		o.VolumeProbe = func(p string) (backup.VolumeInfo, error) {
			note("VolumeProbe", p)
			return backup.VolumeInfo{Path: p, Root: filepath.VolumeName(p) + `\`, Kind: "remote"}, nil
		}
		o.FreeBytes = func(p string) (uint64, error) { note("FreeBytes", p); return 100 << 30, nil }
	})
	defer backup.SetDestinationAccessHookForTest(func(p string) { note("access", p) })()
	mapping := map[string]string{"Z:": `\\attacker.invalid\share`, "Y:": "", "N:": `\\nas.invalid\backup`}
	o := backup.DestinationOptions{System: recSys{calls: &touched}, AllowedNetwork: []string{`\\nas.invalid\backup`}, SkipTests: true,
		NetworkTarget: func(d string) (string, bool) {
			asked = append(asked, d)
			target, ok := mapping[strings.ToUpper(d)]
			return target, ok
		}}

	for _, c := range []struct{ path, msg string }{
		{`Z:\バックアップ`, "allowed_network_paths"}, {`z:\`, "allowed_network_paths"}, {`Y:\バックアップ`, "つないだ先"},
	} {
		touched = nil
		chk := m.CheckDestination(ctx, c.path, o)
		if chk.OK || chk.Tested || chk.Media != backup.MediaNetwork || destLevel(chk, "media") != backup.CheckNG ||
			!strings.Contains(destMessage(chk, "media"), c.msg) {
			t.Errorf("%s: %+v", c.path, chk)
		}
		if len(touched) != 0 {
			t.Errorf("%s: 許可していない・つないだ先の分からないネットワークのドライブに触れました: %v", c.path, touched)
		}
	}
	if chk := m.CheckDestination(ctx, `Z:\バックアップ`, o); chk.NetworkTarget != `\\attacker.invalid\share\バックアップ` {
		t.Errorf("断ったドライブのつないだ先: %q", chk.NetworkTarget)
	}

	touched = nil
	if chk := m.CheckDestination(ctx, `N:\バックアップ`, o); destLevel(chk, "media") != backup.CheckOK ||
		chk.NetworkTarget != `\\nas.invalid\backup\バックアップ` || len(touched) == 0 {
		t.Errorf("許可した NAS につないだドライブ: %+v（調べた場所 %v）", chk, touched)
	}
	if len(asked) == 0 {
		t.Error("ドライブのつないだ先を尋ねていません")
	}
}

// ドライブがネットワークの場所につないだものかは、DOS デバイスの行き先の名前だけで決める（つながない）。
func TestDOSDeviceTargetsAreReadWithoutConnecting(t *testing.T) {
	for _, c := range []struct {
		in, unc string
		network bool
		sub     string
	}{
		{`\Device\LanmanRedirector\;Z:0000000000012345\nas01\backup`, `\\nas01\backup`, true, ""},
		{`\Device\Mup\;LanmanRedirector\;Z:0000000000012345\nas01\backup`, `\\nas01\backup`, true, ""},
		{`\??\UNC\nas01\backup\x`, `\\nas01\backup\x`, true, ""},
		{`\Device\WebDavRedirector\;W:0000000000012345\example.jp@SSL\DavWWWRoot`, `\\example.jp@SSL\DavWWWRoot`, true, ""},
		{`\Device\SomeOtherRedirector\x`, "", true, ""},
		{`\Device\HarddiskVolume3`, "", false, ""},
		{`\Device\CdRom0`, "", false, ""},
		{`\??\C:\work\backup`, "", false, `C:\work\backup`},
	} {
		unc, network, sub := backup.DOSTargetNetworkForTest(c.in)
		if unc != c.unc || network != c.network || sub != c.sub {
			t.Errorf("%s: %q %v %q（%q %v %q のはず）", c.in, unc, network, sub, c.unc, c.network, c.sub)
		}
	}
	// この PC の C: は、ネットワークの場所ではない（この PC の中の情報だけを読む）
	if runtime.GOOS == "windows" {
		if target, ok := backup.NetworkDriveTargetForTest("C:"); ok {
			t.Errorf("C: がネットワークの場所になりました: %q", target)
		}
	}
}
