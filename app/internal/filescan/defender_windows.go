//go:build windows

package filescan

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"

	"golang.org/x/sys/windows/registry"
)

// createNoWindow は、黒い画面（コンソール）を出さずに起動する印（CREATE_NO_WINDOW）。
const createNoWindow = 0x08000000

func hideWindow(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: createNoWindow}
}

const defenderKey = `SOFTWARE\Microsoft\Windows Defender`

// locateMpCmdRun は MpCmdRun.exe を探す: 登録簿の InstallLocation（いま使っている版の場所）→ Platform の中のいちばん新しい版 →
// Program Files の順。どれも一般の利用者の権限で読める。
func locateMpCmdRun() (string, error) {
	if k, err := registry.OpenKey(registry.LOCAL_MACHINE, defenderKey, registry.QUERY_VALUE); err == nil {
		loc, _, err := k.GetStringValue("InstallLocation")
		_ = k.Close()
		if err == nil && loc != "" {
			if p := filepath.Join(loc, "MpCmdRun.exe"); fileExists(p) {
				return p, nil
			}
		}
	}
	if pd := os.Getenv("ProgramData"); pd != "" {
		if p := newestPlatform(filepath.Join(pd, "Microsoft", "Windows Defender", "Platform")); p != "" {
			return p, nil
		}
	}
	if pf := os.Getenv("ProgramFiles"); pf != "" {
		if p := filepath.Join(pf, "Windows Defender", "MpCmdRun.exe"); fileExists(p) {
			return p, nil
		}
	}
	return "", errors.New("Microsoft Defender の検査のコマンド（MpCmdRun.exe）が見つかりません。" +
		"Microsoft Defender が入っていないか、ほかのウイルス対策ソフトに切り替わっています")
}

// defenderVersions は、エンジンと定義の版と、定義を更新した日時を、登録簿から読む（読めなければ空）。
func defenderVersions() (engine, signature, updated string) {
	k, err := registry.OpenKey(registry.LOCAL_MACHINE, defenderKey+`\Signature Updates`, registry.QUERY_VALUE)
	if err != nil {
		return "", "", ""
	}
	defer func() { _ = k.Close() }()
	engine, _, _ = k.GetStringValue("EngineVersion")
	signature, _, _ = k.GetStringValue("AVSignatureVersion")
	if b, _, err := k.GetBinaryValue("AVSignatureApplied"); err == nil && len(b) == 8 {
		ft := syscall.Filetime{LowDateTime: le32(b), HighDateTime: le32(b[4:])}
		if t := time.Unix(0, ft.Nanoseconds()); t.Year() > 2000 {
			updated = t.UTC().Format(time.RFC3339)
		}
	}
	return engine, signature, updated
}
