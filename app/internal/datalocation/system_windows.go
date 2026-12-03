//go:build windows

package datalocation

import (
	"encoding/binary"
	"errors"
	"os"
	"strings"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"

	"gyomu/app/internal/fsinfo"
)

// winSystem は Windows の API でドライブ・フォルダを調べる。
type winSystem struct{}

// DefaultSystem は、この PC を調べる System を返す。
func DefaultSystem() System { return winSystem{} }

func (winSystem) DriveType(root string) (DriveKind, error) {
	p, err := windows.UTF16PtrFromString(root)
	if err != nil {
		return DriveUnknown, err
	}
	switch windows.GetDriveType(p) {
	case windows.DRIVE_FIXED:
		return DriveFixed, nil
	case windows.DRIVE_REMOVABLE:
		return DriveRemovable, nil
	case windows.DRIVE_REMOTE:
		return DriveRemote, nil
	case windows.DRIVE_CDROM:
		return DriveCDROM, nil
	case windows.DRIVE_RAMDISK:
		return DriveRAM, nil
	case windows.DRIVE_NO_ROOT_DIR:
		return DriveUnknown, errors.New(root + " というドライブはありません")
	}
	return DriveUnknown, nil
}

// ioctlStorageQueryProperty は IOCTL_STORAGE_QUERY_PROPERTY。
const ioctlStorageQueryProperty = 0x2D1400

// ExternalBus は、ドライブの装置の説明（STORAGE_DEVICE_DESCRIPTOR）から、取り外せる装置か・USB・SD・MMC の接続かを調べる。
// 管理者の権限は要らない（装置を読み書きせず、説明だけを問い合わせる）。
func (winSystem) ExternalBus(volume string) (bool, error) {
	p, err := windows.UTF16PtrFromString(`\\.\` + strings.TrimSuffix(volume, `\`))
	if err != nil {
		return false, err
	}
	h, err := windows.CreateFile(p, 0, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, nil, windows.OPEN_EXISTING, 0, 0)
	if err != nil {
		return false, err
	}
	defer func() { _ = windows.CloseHandle(h) }()
	// STORAGE_PROPERTY_QUERY: PropertyId = StorageDeviceProperty(0)・QueryType = PropertyStandardQuery(0)
	query := make([]byte, 12)
	out := make([]byte, 1024)
	var n uint32
	if err := windows.DeviceIoControl(h, ioctlStorageQueryProperty, &query[0], uint32(len(query)),
		&out[0], uint32(len(out)), &n, nil); err != nil {
		return false, err
	}
	if n < 32 {
		return false, errors.New("装置の説明が短すぎます")
	}
	removable := out[10] != 0
	bus := binary.LittleEndian.Uint32(out[28:32])
	const busUSB, busSD, busMMC = 7, 12, 13
	return removable || bus == busUSB || bus == busSD || bus == busMMC, nil
}

func (winSystem) FileSystem(root string) (string, error) {
	p, err := windows.UTF16PtrFromString(root)
	if err != nil {
		return "", err
	}
	name := make([]uint16, 64)
	var serial, maxComp, flags uint32
	if err := windows.GetVolumeInformation(p, nil, 0, &serial, &maxComp, &flags, &name[0], uint32(len(name))); err != nil {
		return "", err
	}
	return windows.UTF16ToString(name), nil
}

func (winSystem) FreeBytes(path string) (uint64, error) { return fsinfo.FreeBytes(path) }

// SharedFolders は、この PC の共有フォルダ（LanmanServer の Shares の Path=）を返す。
func (winSystem) SharedFolders() ([]string, error) {
	k, err := registry.OpenKey(registry.LOCAL_MACHINE, `SYSTEM\CurrentControlSet\Services\LanmanServer\Shares`, registry.QUERY_VALUE)
	if errors.Is(err, registry.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = k.Close() }()
	names, err := k.ReadValueNames(0)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, name := range names {
		vals, _, err := k.GetStringsValue(name)
		if err != nil {
			continue
		}
		for _, v := range vals {
			if strings.HasPrefix(strings.ToLower(v), "path=") && len(v) > 5 {
				out = append(out, v[5:])
			}
		}
	}
	return out, nil
}

func (winSystem) Env(key string) string { return os.Getenv(key) }

// Volumes は、この PC のドライブ（"C:" の形）の一覧。
func Volumes() []string {
	mask, err := windows.GetLogicalDrives()
	if err != nil {
		return nil
	}
	var out []string
	for i := 0; i < 26; i++ {
		if mask&(1<<uint(i)) != 0 {
			out = append(out, string(rune('A'+i))+":")
		}
	}
	return out
}
