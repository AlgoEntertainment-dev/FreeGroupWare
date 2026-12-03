//go:build windows

package backup

import (
	"path/filepath"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	modMpr                 = windows.NewLazySystemDLL("mpr.dll")
	procWNetGetConnectionW = modMpr.NewProc("WNetGetConnectionW")
)

const (
	errMoreData          = 234  // ERROR_MORE_DATA
	errConnectionUnavail = 1201 // ERROR_CONNECTION_UNAVAIL（覚えているつなぎ先だが、いまはつないでいない。名前は返る）
)

// networkDriveTarget は、ドライブ（"Z:"）がネットワークの場所につないだドライブなら、つないだ先（\\サーバー\共有）と true を返す
// （ネットワークの場所だが、つないだ先が分からなければ、空と true）。この PC の中の情報（ネットワークの接続の表〈WNetGetConnection〉と、
// DOS デバイスの名前〈QueryDosDevice〉）だけを読み、つないだ先へはつながない（名前の問い合わせ〈DNS〉・SMB の接続をしない。管理者の権限は要らない）。
func networkDriveTarget(drive string) (string, bool) {
	return driveNetworkTarget(strings.ToUpper(strings.TrimSuffix(drive, `\`)), 0)
}

func driveNetworkTarget(d string, depth int) (string, bool) {
	if t, ok := wnetConnection(d); ok {
		return t, true
	}
	target, ok := queryDosDevice(d)
	if !ok {
		return "", false
	}
	unc, network, sub := dosTargetNetwork(target)
	if network {
		return unc, true
	}
	// ほかのドライブのフォルダへ subst したドライブは、そのドライブを見直す（深さ 4 まで）
	if len(sub) >= 2 && sub[1] == ':' && depth < 4 {
		v := strings.ToUpper(sub[:2])
		if t, ok := driveNetworkTarget(v, depth+1); ok {
			if t == "" {
				return "", true
			}
			return filepath.Join(t, sub[2:]), true
		}
	}
	return "", false
}

// wnetConnection は、ドライブのつないだ先を、ネットワークの接続の表から読む（つないでいないドライブ・読めないときは false）。
func wnetConnection(d string) (string, bool) {
	local, err := windows.UTF16PtrFromString(d)
	if err != nil || procWNetGetConnectionW.Find() != nil {
		return "", false
	}
	n := uint32(1024)
	for i := 0; i < 3; i++ {
		buf := make([]uint16, n)
		r, _, _ := procWNetGetConnectionW.Call(uintptr(unsafe.Pointer(local)), uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&n)))
		switch r {
		case 0, errConnectionUnavail:
			return windows.UTF16ToString(buf), true
		case errMoreData:
			if n <= uint32(len(buf)) {
				n = uint32(len(buf)) * 2
			}
			continue
		}
		return "", false
	}
	return "", true // つないだ先の名前が長すぎる（ネットワークの場所だが、つないだ先は分からない）
}

// queryDosDevice は、ドライブの DOS デバイスの行き先（例: \Device\HarddiskVolume3・\Device\LanmanRedirector\;Z:…\サーバー\共有）を読む。
func queryDosDevice(d string) (string, bool) {
	name, err := windows.UTF16PtrFromString(d)
	if err != nil {
		return "", false
	}
	buf := make([]uint16, 4096)
	n, err := windows.QueryDosDevice(name, &buf[0], uint32(len(buf)))
	if err != nil || n == 0 {
		return "", false
	}
	return windows.UTF16ToString(buf[:n]), true
}
