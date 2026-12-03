//go:build windows

package filescan

import "syscall"

// virusErrForTest は、ウイルス対策ソフトが書き込みを止めたときのエラー（ERROR_VIRUS_INFECTED）。
func virusErrForTest() error { return syscall.Errno(225) }
