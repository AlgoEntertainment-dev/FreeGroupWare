//go:build windows

package filescan

import (
	"errors"
	"syscall"
)

// Windows のエラーの番号。
const (
	// errorVirusInfected は ERROR_VIRUS_INFECTED（ウイルス対策ソフトが、書き込み・読み込みを止めた）
	errorVirusInfected syscall.Errno = 225
	// errorVirusDeleted は ERROR_VIRUS_DELETED（ウイルス対策ソフトが、ファイルを消した）
	errorVirusDeleted syscall.Errno = 226
	// errorNotSameDevice は ERROR_NOT_SAME_DEVICE（別のドライブへは名前の付け替えで移せない）
	errorNotSameDevice syscall.Errno = 17
)

// isVirusErr は、ウイルス対策ソフト（リアルタイム保護）がファイルの書き込み・読み込み・移動を止めたことを表すエラーか。
func isVirusErr(err error) bool {
	var en syscall.Errno
	return errors.As(err, &en) && (en == errorVirusInfected || en == errorVirusDeleted)
}

func isCrossDevice(err error) bool {
	var en syscall.Errno
	return errors.As(err, &en) && en == errorNotSameDevice
}
