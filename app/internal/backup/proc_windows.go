//go:build windows

package backup

import (
	"errors"

	"golang.org/x/sys/windows"
)

// stillActive は、GetExitCodeProcess が「まだ動いている」ときに返す値（STILL_ACTIVE）。
const stillActive = 259

// processAlive は、この PC でプロセスが動いているかを返す（置き場の印が、止まった作業の残りかを決めるのに使う）。
// 開く権限が無いだけ（別の利用者のプロセス）なら、動いているものとみなす（安全の側）。
func processAlive(pid int) bool {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return errors.Is(err, windows.ERROR_ACCESS_DENIED)
	}
	defer func() { _ = windows.CloseHandle(h) }()
	var code uint32
	if err := windows.GetExitCodeProcess(h, &code); err != nil {
		return true
	}
	return code == stillActive
}
