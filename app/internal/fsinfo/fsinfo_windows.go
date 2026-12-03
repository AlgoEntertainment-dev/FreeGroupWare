//go:build windows

package fsinfo

import (
	"errors"
	"fmt"

	"golang.org/x/sys/windows"
)

// FreeBytes は、path があるドライブで、この利用者が使える空き容量（バイト）を返す。
func FreeBytes(path string) (uint64, error) {
	p := NearestExisting(path)
	if p == "" {
		return 0, fmt.Errorf("%s のドライブが見つかりません", path)
	}
	ptr, err := windows.UTF16PtrFromString(p)
	if err != nil {
		return 0, err
	}
	var free, total, totalFree uint64
	if err := windows.GetDiskFreeSpaceEx(ptr, &free, &total, &totalFree); err != nil {
		return 0, fmt.Errorf("%s の空き容量を調べられません: %w", p, err)
	}
	return free, nil
}

// IsDiskFull は、書き込みの失敗が容量不足によるものかを返す。
func IsDiskFull(err error) bool {
	return errors.Is(err, windows.ERROR_DISK_FULL) || errors.Is(err, windows.ERROR_HANDLE_DISK_FULL)
}
