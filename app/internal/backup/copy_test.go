package backup_test

// 別の媒体へ写す（2 台の媒体を交互に使って外して保管する）・同じ物理ディスクの注意・媒体の記録。

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gyomu/app/internal/backup"
)

// usbProbe は、usb の中だけを外付けの媒体（別の物理ディスク）とみなす、ドライブの調べ（試験の差し替え）。
func usbProbe(usb, serial, label string) backup.VolumeProbe {
	u := strings.ToLower(filepath.Clean(usb))
	return func(p string) (backup.VolumeInfo, error) {
		if strings.HasPrefix(strings.ToLower(filepath.Clean(p)), u) {
			return backup.VolumeInfo{Path: p, Root: `E:\`, Label: label, Serial: serial, Kind: "removable", External: true, Disks: []int{2}}, nil
		}
		return backup.VolumeInfo{Path: p, Root: `C:\`, Label: "OS", Serial: "CCCC-0000", Kind: "fixed", Disks: []int{0}}, nil
	}
}

func TestCopyToAnotherMediumRecordsTheMedium(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	usb := filepath.Join(t.TempDir(), "USB-A", "バックアップ")
	mgr := e.manager(func(o *backup.Options) { o.VolumeProbe = usbProbe(usb, "AAAA-0001", "BACKUP-A") })
	a, err := mgr.Create(ctx, backup.CreateOptions{Note: "手動"})
	if err != nil {
		t.Fatal(err)
	}
	// 保存先は業務データと同じディスク → 注意
	if pl := mgr.Placement(); !pl.SameDisk || pl.How != "disk" || !strings.Contains(pl.Warning, "同じ物理ディスク") {
		t.Errorf("同じディスクの注意: %+v", pl)
	}
	if off := mgr.LastOffline(ctx); off != nil {
		t.Errorf("まだ別の媒体へ取っていないのに、取ったことになっています: %+v", off)
	}

	res, err := mgr.CopyTo(ctx, a.Name, usb)
	if err != nil || res.SameDisk || !res.Volume.External || res.Warning != "" {
		t.Fatalf("別の媒体へ写す: %+v %v", res, err)
	}
	if got := fileSHA(t, filepath.Join(usb, res.Name)); got != a.SHA256 {
		t.Errorf("写したものが元と違います: %s / %s", got, a.SHA256)
	}
	off := mgr.LastOffline(ctx)
	if off == nil || off.Serial != "AAAA-0001" || off.Label != "BACKUP-A" || off.LastName != res.Name || !off.External {
		t.Fatalf("最後に別の媒体へ取った記録: %+v", off)
	}
	serials := map[string]bool{}
	for _, u := range mgr.MediaHistory(ctx) {
		serials[u.Serial] = true
	}
	if !serials["AAAA-0001"] || !serials["CCCC-0000"] {
		t.Errorf("媒体の記録: %v", serials)
	}
	// 同じ名前があっても上書きしない
	res2, err := mgr.CopyTo(ctx, a.Name, usb)
	if err != nil || res2.Name == res.Name {
		t.Errorf("同じ名前の扱い: %+v %v", res2, err)
	}
	noWorkLeft(t, usb)
}

// 書き換えられたもの・いまの保存先そのもの・ドライブ名から始まらない場所へは写さないこと。
func TestCopyRefusesTamperedOrSamePlace(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	mgr := e.manager()
	a, err := mgr.Create(ctx, backup.CreateOptions{Note: "手動"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.CopyTo(ctx, a.Name, e.backupDir); kindOf(err) != backup.KindInvalid {
		t.Errorf("いまの保存先へ写しました: %v", err)
	}
	if _, err := mgr.CopyTo(ctx, a.Name, `relative\dir`); kindOf(err) != backup.KindInvalid {
		t.Errorf("ドライブ名から始まらない場所へ写しました: %v", err)
	}
	raw, _ := os.ReadFile(a.Path)
	raw[len(raw)/2] ^= 0xff
	if err := os.WriteFile(a.Path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.CopyTo(ctx, a.Name, t.TempDir()); kindOf(err) != backup.KindBroken {
		t.Errorf("書き換えられたものを写しました: %v", err)
	}
}
