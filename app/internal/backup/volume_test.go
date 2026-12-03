package backup_test

// 保存先と業務データが同じ物理ディスクにあるかの判断（ディスクの番号 → ボリューム → ドライブの文字）。

import (
	"runtime"
	"testing"

	"gyomu/app/internal/backup"
)

func TestSamePhysicalDisk(t *testing.T) {
	cases := []struct {
		name string
		a, b backup.VolumeInfo
		same bool
		how  string
	}{
		{"同じディスクの番号（別のドライブの文字）", backup.VolumeInfo{Path: `C:\data`, Disks: []int{0}}, backup.VolumeInfo{Path: `D:\bk`, Disks: []int{1, 0}}, true, "disk"},
		{"別のディスク", backup.VolumeInfo{Path: `C:\data`, Disks: []int{0}}, backup.VolumeInfo{Path: `E:\bk`, Disks: []int{2}}, false, "disk"},
		{"番号が無く同じボリューム", backup.VolumeInfo{Path: `C:\a`, Root: `C:\`, Serial: "1"}, backup.VolumeInfo{Path: `C:\b`, Root: `C:\`, Serial: "1"}, true, "volume"},
		{"番号が無く同じドライブの文字", backup.VolumeInfo{Path: `C:\a`}, backup.VolumeInfo{Path: `c:\b`}, true, "drive"},
		{"番号が無く別のドライブの文字", backup.VolumeInfo{Path: `C:\a`}, backup.VolumeInfo{Path: `E:\b`}, false, "drive"},
		{"ネットワークの場所", backup.VolumeInfo{Path: `C:\a`, Kind: "fixed", Disks: []int{0}}, backup.VolumeInfo{Path: `\\nas\share`, Kind: "remote", Root: `\\nas\share\`}, false, "volume"},
	}
	for _, c := range cases {
		if runtime.GOOS != "windows" && c.how == "drive" {
			continue // ドライブの文字は Windows だけ
		}
		same, how := backup.SamePhysicalDiskForTest(c.a, c.b)
		if same != c.same || how != c.how {
			t.Errorf("%s: 同じ=%v（根拠 %s）。%v（根拠 %s）のはず", c.name, same, how, c.same, c.how)
		}
	}
}

// 業務データと同じディスクの保存先には注意を付け、外付けの媒体には付けないこと。
func TestPlacementWarnsOnlyOnSameDisk(t *testing.T) {
	e := newEnv(t)
	same := e.manager(func(o *backup.Options) {
		o.VolumeProbe = func(p string) (backup.VolumeInfo, error) {
			return backup.VolumeInfo{Path: p, Root: `C:\`, Serial: "CCCC-0000", Kind: "fixed", Disks: []int{0}}, nil
		}
	})
	if pl := same.Placement(); !pl.SameDisk || pl.Warning == "" {
		t.Errorf("同じディスクの注意: %+v", pl)
	}
	ext := e.manager(func(o *backup.Options) { o.VolumeProbe = usbProbe(e.backupDir, "EEEE-0001", "USB") })
	if pl := ext.Placement(); pl.SameDisk || pl.Warning != "" || !pl.Backup.External {
		t.Errorf("外付けの媒体の扱い: %+v", pl)
	}
}

// この PC のドライブを実際に調べられること（管理者の権限なし）。
func TestProbeVolumeOnThisPC(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows だけ")
	}
	v, err := backup.ProbeVolumeForTest(t.TempDir())
	if err != nil || v.Root == "" || v.Serial == "" || v.Kind == "unknown" {
		t.Fatalf("この PC のドライブ: %+v %v", v, err)
	}
	w, err := backup.ProbeVolumeForTest(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	same, how := backup.SamePhysicalDiskForTest(v, w)
	t.Logf("この PC のドライブ: root=%s kind=%s fs=%s serial=%s disks=%v external=%v（同じ一時フォルダどうし: 同じ=%v・根拠 %s）",
		v.Root, v.Kind, v.FileSystem, v.Serial, v.Disks, v.External, same, how)
	if !same {
		t.Errorf("同じドライブの 2 つのフォルダを、別のディスクとしました（根拠 %s）", how)
	}
}
