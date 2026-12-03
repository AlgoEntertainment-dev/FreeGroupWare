//go:build windows

package backup

import (
	"encoding/binary"
	"fmt"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"

	"gyomu/app/internal/fsinfo"
)

const (
	ioctlVolumeGetVolumeDiskExtents = 0x00560000 // IOCTL_VOLUME_GET_VOLUME_DISK_EXTENTS
	ioctlStorageGetDeviceNumber     = 0x002D1080 // IOCTL_STORAGE_GET_DEVICE_NUMBER
	ioctlStorageQueryProperty       = 0x002D1400 // IOCTL_STORAGE_QUERY_PROPERTY
)

// probeVolume は、path があるドライブ（ボリューム）を Windows の API で調べる（読み書きはしない。管理者の権限は要らない）。
func probeVolume(path string) (VolumeInfo, error) {
	info := VolumeInfo{Path: path, Kind: "unknown"}
	p := fsinfo.NearestExisting(path)
	if p == "" {
		return info, fmt.Errorf("%s のドライブが見つかりません", path)
	}
	ptr, err := windows.UTF16PtrFromString(p)
	if err != nil {
		return info, err
	}
	buf := make([]uint16, 1024)
	if err := windows.GetVolumePathName(ptr, &buf[0], uint32(len(buf))); err == nil {
		info.Root = windows.UTF16ToString(buf)
	} else if v := filepath.VolumeName(p); v != "" {
		info.Root = v + `\`
	}
	if info.Root == "" {
		return info, fmt.Errorf("%s のボリュームが分かりません", path)
	}
	rootPtr, err := windows.UTF16PtrFromString(info.Root)
	if err != nil {
		return info, err
	}
	switch windows.GetDriveType(rootPtr) {
	case windows.DRIVE_FIXED:
		info.Kind = "fixed"
	case windows.DRIVE_REMOVABLE:
		info.Kind = "removable"
	case windows.DRIVE_REMOTE:
		info.Kind = "remote"
	case windows.DRIVE_CDROM:
		info.Kind = "cdrom"
	case windows.DRIVE_RAMDISK:
		info.Kind = "ramdisk"
	}
	label := make([]uint16, 261)
	fsName := make([]uint16, 64)
	var serial, maxComp, flags uint32
	if err := windows.GetVolumeInformation(rootPtr, &label[0], uint32(len(label)), &serial, &maxComp, &flags,
		&fsName[0], uint32(len(fsName))); err == nil {
		info.Label = windows.UTF16ToString(label)
		info.Serial = fmt.Sprintf("%04X-%04X", serial>>16, serial&0xffff)
		info.FileSystem = windows.UTF16ToString(fsName)
	}
	if info.Kind == "remote" {
		return info, nil
	}
	if dev := volumeDevicePath(rootPtr, info.Root); dev != "" {
		if h, err := openVolumeDevice(dev); err == nil {
			info.Disks = diskExtents(h)
			if len(info.Disks) == 0 {
				if n, ok := deviceNumber(h); ok {
					info.Disks = []int{n}
				}
			}
			if ext, ok := externalBus(h); ok && ext {
				info.External = true
			}
			_ = windows.CloseHandle(h)
		}
	}
	if info.Kind == "removable" {
		info.External = true
	}
	return info, nil
}

// volumeDevicePath は、ボリュームを開くための名前（\\?\Volume{…}。取れなければ \\.\E: の形）。
func volumeDevicePath(rootPtr *uint16, root string) string {
	name := make([]uint16, 64)
	if err := windows.GetVolumeNameForVolumeMountPoint(rootPtr, &name[0], uint32(len(name))); err == nil {
		// 末尾の \ を付けたままだと、ボリュームではなく根のフォルダを開いてしまう
		return strings.TrimSuffix(windows.UTF16ToString(name), `\`)
	}
	if v := filepath.VolumeName(root); len(v) == 2 && v[1] == ':' {
		return `\\.\` + v
	}
	return ""
}

func openVolumeDevice(dev string) (windows.Handle, error) {
	p, err := windows.UTF16PtrFromString(dev)
	if err != nil {
		return 0, err
	}
	return windows.CreateFile(p, 0, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, nil, windows.OPEN_EXISTING, 0, 0)
}

// diskExtents は、ボリュームが載っている物理ディスクの番号（VOLUME_DISK_EXTENTS。いくつかのディスクにまたがることもある）。
func diskExtents(h windows.Handle) []int {
	// VOLUME_DISK_EXTENTS: NumberOfDiskExtents(4) + 詰め物(4) + DISK_EXTENT{DiskNumber(4)+詰め物(4)+StartingOffset(8)+ExtentLength(8)} × n
	out := make([]byte, 8+24*32)
	var n uint32
	if err := windows.DeviceIoControl(h, ioctlVolumeGetVolumeDiskExtents, nil, 0, &out[0], uint32(len(out)), &n, nil); err != nil || n < 8 {
		return nil
	}
	count := binary.LittleEndian.Uint32(out[0:4])
	var disks []int
	for i := uint32(0); i < count && 8+24*(i+1) <= n; i++ {
		d := int(binary.LittleEndian.Uint32(out[8+24*i:]))
		dup := false
		for _, x := range disks {
			dup = dup || x == d
		}
		if !dup {
			disks = append(disks, d)
		}
	}
	return disks
}

// deviceNumber は、ボリュームの装置の番号（STORAGE_DEVICE_NUMBER の DeviceNumber）。
func deviceNumber(h windows.Handle) (int, bool) {
	out := make([]byte, 12)
	var n uint32
	if err := windows.DeviceIoControl(h, ioctlStorageGetDeviceNumber, nil, 0, &out[0], uint32(len(out)), &n, nil); err != nil || n < 12 {
		return 0, false
	}
	return int(binary.LittleEndian.Uint32(out[4:8])), true
}

// externalBus は、装置の説明（STORAGE_DEVICE_DESCRIPTOR）から、取り外せる装置か・USB・SD・MMC の接続かを調べる。
func externalBus(h windows.Handle) (bool, bool) {
	// STORAGE_PROPERTY_QUERY: PropertyId = StorageDeviceProperty(0)・QueryType = PropertyStandardQuery(0)
	query := make([]byte, 12)
	out := make([]byte, 1024)
	var n uint32
	if err := windows.DeviceIoControl(h, ioctlStorageQueryProperty, &query[0], uint32(len(query)),
		&out[0], uint32(len(out)), &n, nil); err != nil || n < 32 {
		return false, false
	}
	removable := out[10] != 0
	bus := binary.LittleEndian.Uint32(out[28:32])
	const busUSB, busSD, busMMC = 7, 12, 13
	return removable || bus == busUSB || bus == busSD || bus == busMMC, true
}
