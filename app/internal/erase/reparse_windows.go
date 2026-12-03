//go:build windows

package erase

import (
	"os"
	"syscall"
)

// isReparse は、リンク（ジャンクション・シンボリックリンク・そのほかの再解析ポイント）かを返す（たどらないため）。
func isReparse(fi os.FileInfo) bool {
	if fi.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 {
		return true
	}
	if d, ok := fi.Sys().(*syscall.Win32FileAttributeData); ok {
		return d.FileAttributes&syscall.FILE_ATTRIBUTE_REPARSE_POINT != 0
	}
	return false
}

// Windows の誤りの番号（ほかのプログラムが開いている）。
const (
	errorSharingViolation syscall.Errno = 32
	errorLockViolation    syscall.Errno = 33
)

// inUse は、ほかのプログラム（もう 1 つのアプリの窓 など）がファイルを開いているかを返す。
// 共有なしで開けるかで確かめる（中身は読まない・変えない）。ファイルが無ければ false。
func inUse(path string) bool {
	p, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return false
	}
	h, err := syscall.CreateFile(p, syscall.GENERIC_READ, 0, nil, syscall.OPEN_EXISTING, syscall.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		return err == errorSharingViolation || err == errorLockViolation
	}
	_ = syscall.CloseHandle(h)
	return false
}
