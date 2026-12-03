package datalocation

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 入れ直す前の業務データ（目印と DB がそろったフォルダ）は引き継げる。移したあとの元の場所・別の製品・DB の無いフォルダは引き継がない。
func TestInspectAndReconnect(t *testing.T) {
	s := newStore(t)
	root := filepath.Join(t.TempDir(), "data")
	if ex := s.Inspect(root); ex.Found || ex.Usable {
		t.Fatalf("目印の無いフォルダを業務データと見なしました: %+v", ex)
	}
	loc, err := s.Initialize(root)
	if err != nil {
		t.Fatal(err)
	}
	if ex := s.Inspect(root); !ex.Found || ex.Usable || !strings.Contains(ex.Message, "データベース") {
		t.Fatalf("DB の無いフォルダを引き継げると見なしました: %+v", ex)
	}
	if err := os.MkdirAll(filepath.Dir(loc.Database), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(loc.Database, []byte("db"), 0o600); err != nil {
		t.Fatal(err)
	}
	if ex := s.Inspect(root); !ex.Usable || ex.Layout != LayoutV2 {
		t.Fatalf("引き継げるはずのフォルダ: %+v", ex)
	}

	// 記録を失った（Windows を入れ直した）あとで、同じフォルダを選んで引き継ぐ
	s2 := newStore(t)
	got, err := s2.Reconnect(root)
	if err != nil {
		t.Fatal(err)
	}
	if got.Root != root || got.Layout != LayoutV2 || got.ID != loc.ID || !got.Adopted || got.Database != loc.Database {
		t.Fatalf("引き継いだ保存場所: %+v（元 %+v）", got, loc)
	}
	p, err := s2.ReadPointer()
	if err != nil || p == nil || p.Root != root || !p.DatabaseReady {
		t.Fatalf("引き継いだ記録: %+v (%v)", p, err)
	}
	if again, err := s2.Resolve(filepath.Join(t.TempDir(), "legacy")); err != nil || again.ID != loc.ID {
		t.Fatalf("引き継いだあとの起動: %+v (%v)", again, err)
	}

	// 移したあとの元の場所は引き継がない（移した先を選んでもらう）
	if err := writeMarker(root, Marker{ID: loc.ID, Product: "gyomu", Layout: LayoutV2, MovedTo: `D:\new`}); err != nil {
		t.Fatal(err)
	}
	if ex := s.Inspect(root); ex.Usable || !strings.Contains(ex.Message, "移してあります") {
		t.Fatalf("移したあとの元の場所を引き継げると見なしました: %+v", ex)
	}
	if _, err := newStore(t).Reconnect(root); err == nil {
		t.Fatal("移したあとの元の場所を引き継ぎました")
	}

	// 別の製品の目印
	if err := writeMarker(root, Marker{ID: "x", Product: "other", Layout: LayoutV2}); err != nil {
		t.Fatal(err)
	}
	if ex := s.Inspect(root); ex.Usable || !strings.Contains(ex.Message, "別の製品") {
		t.Fatalf("別の製品のフォルダを引き継げると見なしました: %+v", ex)
	}
}

// 引き継ぐときは、空でないフォルダでよい（中身には触らず、書き込みの確かめのファイルも残さない）。フォルダが無ければ断る。
func TestCheckExistingAllowsTheDataFolder(t *testing.T) {
	windowsOnly(t)
	base := t.TempDir()
	root := filepath.Join(base, "data")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "x.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if r := Check(root, Options{System: okSystem()}); r.OK || !strings.Contains(failedKeys(r), "empty") {
		t.Fatalf("新しく使うときに、空でないフォルダを通しました: %+v", r.Items)
	}
	if r := Check(root, Options{System: okSystem(), Existing: true}); !r.OK {
		t.Fatalf("引き継ぐフォルダを断りました: %+v", r.Items)
	}
	entries, _ := os.ReadDir(root)
	if len(entries) != 1 || entries[0].Name() != "x.txt" {
		t.Fatalf("引き継ぐフォルダの中身が変わりました: %v", entries)
	}
	if r := Check(filepath.Join(base, "none"), Options{System: okSystem(), Existing: true}); r.OK || !strings.Contains(failedKeys(r), "empty") {
		t.Fatalf("無いフォルダを引き継げると見なしました: %+v", r.Items)
	}
	// 引き継ぐときも、置けない場所は断る
	sys := okSystem()
	sys.drive = DriveRemovable
	if r := Check(root, Options{System: sys, Existing: true}); r.OK {
		t.Fatal("取り外せるドライブのフォルダを引き継げると見なしました")
	}
}

// volSystem は、ドライブごとに種類・ファイルシステム・空き容量・接続を変えられる。
type volSystem struct {
	kinds    map[string]DriveKind
	fs       map[string]string
	free     map[string]uint64
	external map[string]bool
}

func (v volSystem) DriveType(root string) (DriveKind, error) { return v.kinds[root], nil }
func (v volSystem) ExternalBus(vol string) (bool, error)     { return v.external[vol], nil }
func (v volSystem) FileSystem(root string) (string, error) {
	if fs, ok := v.fs[root]; ok {
		return fs, nil
	}
	return "NTFS", nil
}
func (v volSystem) FreeBytes(root string) (uint64, error) {
	if n, ok := v.free[root]; ok {
		return n, nil
	}
	return 200 << 30, nil
}
func (v volSystem) SharedFolders() ([]string, error) { return nil, nil }
func (v volSystem) Env(string) string                { return "" }

// 候補は、既定の場所と、ほかの内蔵ドライブ（取り外せない・NTFS か ReFS・空きが 1 GiB 以上）だけ。
func TestCandidatesListOnlyInternalDrives(t *testing.T) {
	sys := volSystem{
		kinds: map[string]DriveKind{`C:\`: DriveFixed, `D:\`: DriveFixed, `E:\`: DriveRemovable, `F:\`: DriveFixed,
			`G:\`: DriveFixed, `H:\`: DriveCDROM, `I:\`: DriveFixed, `J:\`: DriveRemote, `K:\`: DriveFixed},
		fs:       map[string]string{`F:\`: "FAT32", `K:\`: "ReFS"},
		free:     map[string]uint64{`G:\`: 10 << 20},
		external: map[string]bool{"I:": true},
	}
	def := filepath.Join(`C:\`, "ProgramData", "Vendor", "Product", "data")
	suffix := filepath.Join("Vendor", "Product", "data")
	got := Candidates(sys, []string{"C:", "D:", "E:", "F:", "G:", "H:", "I:", "J:", "K:"}, def, suffix)
	var paths []string
	for _, c := range got {
		paths = append(paths, c.Path)
	}
	want := []string{def, filepath.Join(`D:\`, suffix), filepath.Join(`K:\`, suffix)}
	if strings.Join(paths, "|") != strings.Join(want, "|") {
		t.Fatalf("候補: %v（期待 %v）", paths, want)
	}
	if !got[0].Default || got[1].Default || got[0].Drive != "C:" || got[2].FileSystem != "ReFS" {
		t.Fatalf("候補の中身: %+v", got)
	}
}
