package backup

// 保存先と業務データのドライブ（ボリューム）・物理ディスクを調べる。
//
// 業務データと同じ物理ディスクにあるバックアップは、パソコンの故障・盗難・ランサムウェアで一緒に失われる。
// Windows では、ボリュームが載っている物理ディスクの番号で比べる（IOCTL_VOLUME_GET_VOLUME_DISK_EXTENTS・
// IOCTL_STORAGE_GET_DEVICE_NUMBER。管理者の権限は要らない）。取れないときは、同じボリューム（シリアル）か、同じドライブの文字かで判断する。

import (
	"path/filepath"
	"strings"
)

// VolumeInfo は、ある場所があるドライブ（ボリューム）の情報。
type VolumeInfo struct {
	Path string `json:"path"`
	// Root はボリュームの根（例 E:\）
	Root  string `json:"root"`
	Label string `json:"label"`
	// Serial はボリュームのシリアル（例 1A2B-3C4D。媒体を見分ける目安）
	Serial     string `json:"serial"`
	FileSystem string `json:"file_system"`
	// Kind はドライブの種類（fixed 内蔵・removable 取り外せる・remote ネットワーク・cdrom・ramdisk・unknown）
	Kind string `json:"kind"`
	// External は、USB などで外付けした（取り外せる）媒体であること
	External bool `json:"external"`
	// Disks は、ボリュームが載っている物理ディスクの番号（取れないときは空）
	Disks   []int  `json:"disks,omitempty"`
	Problem string `json:"problem,omitempty"`
}

// VolumeProbe は、場所のドライブを調べる（試験で差し替える）。
type VolumeProbe func(path string) (VolumeInfo, error)

// Placement は、バックアップの保存先と業務データの位置の関係。
type Placement struct {
	Data   VolumeInfo `json:"data"`
	Backup VolumeInfo `json:"backup"`
	// SameDisk は、同じ物理ディスクにあること（パソコンの故障・ランサムウェアで一緒に失われる）
	SameDisk bool `json:"same_disk"`
	// How は判断の根拠（disk 物理ディスクの番号・volume 同じボリューム・drive 同じドライブの文字・unknown 分からない）
	How     string `json:"how"`
	Warning string `json:"warning,omitempty"`
}

// Placement は、いまの保存先と業務データの位置の関係を返す。
func (m *Manager) Placement() Placement { return m.placementOf(m.BackupDir()) }

func (m *Manager) placementOf(dir string) Placement {
	data, bk := m.volume(m.dbPath), m.volume(dir)
	same, how := samePhysicalDisk(data, bk)
	pl := Placement{Data: data, Backup: bk, SameDisk: same, How: how}
	if same {
		pl.Warning = sameDiskWarning(how)
	}
	return pl
}

func (m *Manager) volume(path string) VolumeInfo {
	v, err := m.probe(path)
	if v.Path == "" {
		v.Path = path
	}
	if v.Kind == "" {
		v.Kind = "unknown"
	}
	if err != nil && v.Problem == "" {
		v.Problem = err.Error()
	}
	return v
}

func sameDiskWarning(how string) string {
	where := "同じ物理ディスク"
	if how == "drive" || how == "volume" {
		where = "同じドライブ"
	}
	return "バックアップの保存先が、業務データと" + where + "にあります。パソコンの故障・盗難・ランサムウェアで、業務データと一緒に失われます。" +
		"外付けの SSD・HDD・USB メモリなど、別の媒体を保存先にするか、一覧の「別の媒体へ写す」で写して、取り外して保管してください。"
}

// samePhysicalDisk は、2 つの場所が同じ物理ディスクにあるかと、その判断の根拠を返す。
func samePhysicalDisk(a, b VolumeInfo) (bool, string) {
	// ネットワークの場所は別の機械（同じ共有を指すときだけ同じ）
	if a.Kind == "remote" || b.Kind == "remote" {
		return a.Kind == b.Kind && a.Root != "" && strings.EqualFold(a.Root, b.Root), "volume"
	}
	if len(a.Disks) > 0 && len(b.Disks) > 0 {
		for _, x := range a.Disks {
			for _, y := range b.Disks {
				if x == y {
					return true, "disk"
				}
			}
		}
		return false, "disk"
	}
	if a.Serial != "" && a.Serial == b.Serial && a.Root != "" && strings.EqualFold(a.Root, b.Root) {
		return true, "volume"
	}
	if da, db := driveLetter(a.Path), driveLetter(b.Path); da != "" && db != "" {
		return da == db, "drive"
	}
	if a.Serial != "" && b.Serial != "" {
		return a.Serial == b.Serial, "volume"
	}
	return false, "unknown"
}

// driveLetter は、場所のドライブの文字（"C:" の形。無ければ空）。
func driveLetter(p string) string {
	v := filepath.VolumeName(p)
	if len(v) == 2 && v[1] == ':' {
		return strings.ToUpper(v)
	}
	return ""
}
