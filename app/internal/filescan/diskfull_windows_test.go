//go:build windows

package filescan

import "golang.org/x/sys/windows"

// diskFullErrForTest は、Windows で容量不足のときに書き込みが返すエラー。
func diskFullErrForTest() error { return windows.ERROR_DISK_FULL }
