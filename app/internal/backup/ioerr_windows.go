//go:build windows

package backup

import (
	"errors"
	"os"
	"syscall"

	"golang.org/x/sys/windows"
)

// Windows の誤りの番号（x/sys/windows に名前の無いもの）。
const (
	errUnexpNetErr    syscall.Errno = 59   // ERROR_UNEXP_NET_ERR
	errNetnameDeleted syscall.Errno = 64   // ERROR_NETNAME_DELETED
	errBadNetName     syscall.Errno = 67   // ERROR_BAD_NET_NAME
	errSemTimeout     syscall.Errno = 121  // ERROR_SEM_TIMEOUT
	errFileInvalid    syscall.Errno = 1006 // ERROR_FILE_INVALID（開いていたファイルのボリュームが外された）
	errIODevice       syscall.Errno = 1117 // ERROR_IO_DEVICE
	errDeviceRemoved  syscall.Errno = 1617 // ERROR_DEVICE_REMOVED
	errLockViolation  syscall.Errno = 33   // ERROR_LOCK_VIOLATION
)

func errnoIn(err error, codes ...syscall.Errno) bool {
	for _, c := range codes {
		if errors.Is(err, c) {
			return true
		}
	}
	return false
}

// ioErrorKind は、書き込み・読み取りの失敗を、原因の種類に分ける。
func ioErrorKind(err error) string {
	switch {
	case err == nil:
		return ""
	case errnoIn(err, windows.ERROR_DISK_FULL, windows.ERROR_HANDLE_DISK_FULL):
		return KindNoSpace
	case errnoIn(err, windows.ERROR_WRITE_PROTECT, windows.ERROR_ACCESS_DENIED), errors.Is(err, os.ErrPermission):
		return KindDenied
	case errnoIn(err, windows.ERROR_PATH_NOT_FOUND, windows.ERROR_INVALID_DRIVE, windows.ERROR_NOT_READY, windows.ERROR_DEV_NOT_EXIST,
		windows.ERROR_DEVICE_NOT_CONNECTED, windows.ERROR_NO_MEDIA_IN_DRIVE, windows.ERROR_BAD_NETPATH, errBadNetName),
		errors.Is(err, os.ErrNotExist):
		return KindMissing
	case errnoIn(err, windows.ERROR_CRC, windows.ERROR_GEN_FAILURE, errIODevice, errSemTimeout, errNetnameDeleted, errUnexpNetErr,
		errFileInvalid, errDeviceRemoved):
		return KindMedia
	}
	return KindOther
}

// isExistError は、置く先に同じ名前のファイルがあって置けなかったことを返す。
func isExistError(err error) bool {
	return errnoIn(err, windows.ERROR_ALREADY_EXISTS, windows.ERROR_FILE_EXISTS) || errors.Is(err, os.ErrExist)
}

// isBusyError は、ほかのプログラム（ウイルス対策など）が一時的に開いていて動かせなかったことを返す。
func isBusyError(err error) bool {
	return errnoIn(err, windows.ERROR_SHARING_VIOLATION, errLockViolation, windows.ERROR_ACCESS_DENIED)
}

// renameNoReplace は、同じ名前のファイルがあれば上書きせずに誤りを返す名前の付け替え（同じボリュームの中）。
// os.Rename は Windows では既存のファイルを上書きするため使わない。
func renameNoReplace(from, to string) error {
	f, err := windows.UTF16PtrFromString(from)
	if err != nil {
		return err
	}
	t, err := windows.UTF16PtrFromString(to)
	if err != nil {
		return err
	}
	if err := windows.MoveFileEx(f, t, windows.MOVEFILE_WRITE_THROUGH); err != nil {
		return &os.LinkError{Op: "rename", Old: from, New: to, Err: err}
	}
	return nil
}
