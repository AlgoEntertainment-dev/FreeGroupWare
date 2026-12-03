package datalocation

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"gyomu/app/internal/store"
)

// fakeSystem は、ドライブ・フォルダの調べを差し替える（実際の PC の OneDrive・一時フォルダの場所には左右されない）。
type fakeSystem struct {
	drive    DriveKind
	driveErr error
	external bool
	fs       string
	free     uint64
	shares   []string
	env      map[string]string
}

func okSystem() *fakeSystem {
	return &fakeSystem{drive: DriveFixed, fs: "NTFS", free: 100 << 30, env: map[string]string{}}
}

func (f *fakeSystem) DriveType(string) (DriveKind, error) { return f.drive, f.driveErr }
func (f *fakeSystem) ExternalBus(string) (bool, error)    { return f.external, nil }
func (f *fakeSystem) FileSystem(string) (string, error)   { return f.fs, nil }
func (f *fakeSystem) FreeBytes(string) (uint64, error)    { return f.free, nil }
func (f *fakeSystem) SharedFolders() ([]string, error)    { return f.shares, nil }
func (f *fakeSystem) Env(k string) string                 { return f.env[k] }

func windowsOnly(t *testing.T) {
	t.Helper()
	if runtime.GOOS != "windows" {
		t.Skip("保存場所の確かめは Windows の場所（ドライブ名）で行う")
	}
}

func failedKeys(r Result) string {
	var out []string
	for _, it := range r.Items {
		if !it.OK {
			out = append(out, it.Key)
		}
	}
	return strings.Join(out, ",")
}

// 内蔵ドライブ・NTFS・空き容量・空のフォルダで、書き込めれば使える。確かめだけでは何も残さない。
func TestCheckAcceptsAnInternalEmptyFolder(t *testing.T) {
	windowsOnly(t)
	base := t.TempDir()
	target := filepath.Join(base, "業務データ", "data")
	r := Check(target, Options{System: okSystem()})
	if !r.OK || failedKeys(r) != "" {
		t.Fatalf("使えるはずの場所: %+v", r)
	}
	if _, err := os.Stat(filepath.Join(base, "業務データ")); !errors.Is(err, os.ErrNotExist) {
		t.Error("確かめのために作ったフォルダが残っています")
	}
}

// OneDrive・ネットワークドライブ・共有フォルダ・USB・一時フォルダ・Windows のシステムのフォルダ・FAT32・空き容量不足・
// 空でないフォルダ・いまの保存場所との入れ子は断る（書き込みを試さず、何も作らない）。
func TestCheckRejectsForbiddenPlaces(t *testing.T) {
	windowsOnly(t)
	base := t.TempDir()
	busy := filepath.Join(base, "busy")
	_ = os.MkdirAll(busy, 0o700)
	_ = os.WriteFile(filepath.Join(busy, "x.txt"), []byte("x"), 0o600)
	cases := []struct {
		name, path, want string
		mod              func(*fakeSystem)
		current          string
	}{
		{"空", "", "place", nil, ""},
		{"ネットワークの場所", `\\server\share\data`, "place", nil, ""},
		{"ドライブ名が無い", `data\x`, "place", nil, ""},
		{"ドライブの直下", filepath.VolumeName(base) + `\`, "place", nil, ""},
		{"OneDrive の名前", filepath.Join(base, "OneDrive - テスト株式会社", "data"), "forbidden", nil, ""},
		{"OneDrive の環境変数", filepath.Join(base, "od", "data"), "forbidden", func(f *fakeSystem) { f.env["OneDrive"] = filepath.Join(base, "od") }, ""},
		{"一時フォルダ", filepath.Join(base, "tmp", "data"), "forbidden", func(f *fakeSystem) { f.env["TEMP"] = filepath.Join(base, "tmp") }, ""},
		{"Windows のフォルダ", filepath.Join(base, "Windows", "data"), "forbidden", func(f *fakeSystem) { f.env["SystemRoot"] = filepath.Join(base, "Windows") }, ""},
		{"Program Files", filepath.Join(base, "pf", "data"), "forbidden", func(f *fakeSystem) { f.env["ProgramFiles"] = filepath.Join(base, "pf") }, ""},
		{"ネットワークドライブ", filepath.Join(base, "n"), "drive", func(f *fakeSystem) { f.drive = DriveRemote }, ""},
		{"USB メモリ", filepath.Join(base, "u"), "drive", func(f *fakeSystem) { f.drive = DriveRemovable }, ""},
		{"USB の外付けドライブ", filepath.Join(base, "e"), "drive", func(f *fakeSystem) { f.external = true }, ""},
		{"ドライブが無い", filepath.Join(base, "z"), "drive", func(f *fakeSystem) { f.driveErr = errors.New("no drive") }, ""},
		{"共有フォルダの中", filepath.Join(base, "share", "data"), "shared", func(f *fakeSystem) { f.shares = []string{filepath.Join(base, "share")} }, ""},
		{"共有フォルダを含む", filepath.Join(base, "outer"), "shared", func(f *fakeSystem) { f.shares = []string{filepath.Join(base, "outer", "pub")} }, ""},
		{"FAT32", filepath.Join(base, "f"), "filesystem", func(f *fakeSystem) { f.fs = "FAT32" }, ""},
		{"空き容量不足", filepath.Join(base, "s"), "space", func(f *fakeSystem) { f.free = 10 << 20 }, ""},
		{"空でないフォルダ", busy, "empty", nil, ""},
		{"いまの保存場所の中", filepath.Join(base, "cur", "new"), "nesting", nil, filepath.Join(base, "cur")},
		{"いまの保存場所の外側", filepath.Join(base, "outer2"), "nesting", nil, filepath.Join(base, "outer2", "cur")},
	}
	for _, c := range cases {
		sys := okSystem()
		if c.mod != nil {
			c.mod(sys)
		}
		r := Check(c.path, Options{System: sys, Current: c.current})
		if r.OK || !strings.Contains(failedKeys(r), c.want) {
			t.Errorf("%s: 断ったもの %q（%s を含むはず） %+v", c.name, failedKeys(r), c.want, r.Items)
		}
		for _, it := range r.Items {
			if it.Key == "write" {
				t.Errorf("%s: 断ったのに書き込みを試しました", c.name)
			}
		}
	}
	if entries, _ := os.ReadDir(base); len(entries) != 1 {
		t.Errorf("確かめで作ったフォルダが残っています: %d 個", len(entries))
	}
}

func newStore(t *testing.T) Store {
	t.Helper()
	return Store{ControlDir: filepath.Join(t.TempDir(), "Gyomu"), DBFile: "gyomu.db", Product: "gyomu"}
}

// 記録が無く前の版のデータも無ければ「まだ決まっていない」、決めたら並びと目印と記録を作る。
// 記録した置き場が消えた・目印が合わない・DB が消えたときは、空の DB を作らずに「見つかりません」とする。
func TestResolveInitializeAndMissing(t *testing.T) {
	s := newStore(t)
	legacy := filepath.Join(t.TempDir(), "legacy")
	if _, err := s.Resolve(legacy); !errors.Is(err, ErrNotChosen) {
		t.Fatalf("はじめての起動: %v", err)
	}
	root := filepath.Join(t.TempDir(), "data")
	loc, err := s.Initialize(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{filepath.Join(root, "database"), loc.Attachments, loc.SharedDocuments, loc.Backups} {
		if st, err := os.Stat(d); err != nil || !st.IsDir() {
			t.Errorf("フォルダがありません: %s", d)
		}
	}
	// DB を作り終える前に止まったときは、DB が無くても続けられる
	if loc2, err := s.Resolve(legacy); err != nil || !loc2.Fresh || loc2.Database != filepath.Join(root, "database", "gyomu.db") {
		t.Fatalf("DB を作る前: %+v %v", loc2, err)
	}
	if err := s.MarkDatabaseReady(); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Resolve(legacy); !errors.Is(err, ErrMissing) || !strings.Contains(err.Error(), "データの保存場所が見つかりません") {
		t.Fatalf("DB を作ったと記録したのに DB が無い: %v", err)
	}
	if err := os.WriteFile(loc.Database, []byte{}, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Resolve(legacy); err != nil {
		t.Fatalf("DB があるとき: %v", err)
	}
	// 目印が合わない（別のフォルダ）
	m, _ := readMarker(root)
	m.ID = "other"
	_ = writeMarker(root, *m)
	if _, err := s.Resolve(legacy); !errors.Is(err, ErrMissing) {
		t.Errorf("目印が合わない: %v", err)
	}
	// 置き場が消えた（ドライブが外れた）
	if err := os.RemoveAll(root); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Resolve(legacy); !errors.Is(err, ErrMissing) {
		t.Errorf("置き場が消えた: %v", err)
	}
	if _, err := os.Stat(root); !errors.Is(err, os.ErrNotExist) {
		t.Error("置き場が消えたのに、フォルダを作り直しました")
	}
}

// 前の版の置き場（%ProgramData%\Gyomu\data\gyomu.db）に DB があれば、記録して使い始める（データは動かさない）。
func TestResolveAdoptsLegacyData(t *testing.T) {
	s := newStore(t)
	legacy := filepath.Join(t.TempDir(), "Gyomu")
	_ = os.MkdirAll(filepath.Join(legacy, "data"), 0o700)
	if err := os.WriteFile(filepath.Join(legacy, "data", "gyomu.db"), []byte("db"), 0o600); err != nil {
		t.Fatal(err)
	}
	loc, err := s.Resolve(legacy)
	if err != nil || !loc.Adopted || loc.Layout != LayoutLegacy || loc.Database != filepath.Join(legacy, "data", "gyomu.db") {
		t.Fatalf("前の版の置き場: %+v %v", loc, err)
	}
	if loc2, err := s.Resolve(legacy); err != nil || loc2.Adopted || loc2.ID != loc.ID {
		t.Errorf("記録したあと: %+v %v", loc2, err)
	}
	txt, _ := os.ReadFile(filepath.Join(s.ControlDir, pointerText))
	if !strings.Contains(string(txt), legacy) {
		t.Errorf("インストーラのための文字のファイル: %q", txt)
	}
}

// legacyWithData は、前の版の並びの置き場（DB・添付・共有資料・受け取りの途中の一時ファイル・バックアップ・採番の控え）を作る。
func legacyWithData(t *testing.T, s Store) Location {
	t.Helper()
	root := filepath.Join(t.TempDir(), "Gyomu")
	paths := PathsFor(root, LayoutLegacy, s.DBFile)
	db, err := store.Open(paths.Database)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := db.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{`CREATE TABLE move_test_customer (id INTEGER PRIMARY KEY, name TEXT)`,
		`INSERT INTO move_test_customer (name) VALUES ('山田商店'), ('鈴木工業'), ('田中運輸')`} {
		if _, err := db.Write().ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	_ = db.Close()
	write := func(p, body string) {
		_ = os.MkdirAll(filepath.Dir(p), 0o700)
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(paths.Attachments, "202609", "a.pdf"), "添付")
	write(filepath.Join(paths.SharedDocuments, "202609", "b.pdf"), "共有資料")
	write(filepath.Join(paths.SharedDocuments, ".incoming", "c.part"), "途中")
	write(filepath.Join(paths.Backups, "backup-1.zip"), "書庫")
	write(filepath.Join(root, "numbering-issued.json"), `{"quote":{"2026":3}}`)
	loc, err := s.Resolve(root)
	if err != nil {
		t.Fatal(err)
	}
	return loc
}

// 移動: 確かめ → 写す → 件数と SHA-256 → 目印・開けるか → 記録の切り替え。起動の確かめのあとで元の目印に「移した」と書く。
// 元の置き場のデータは消さない。受け取りの途中の一時ファイルは写さない。
func TestPerformMoveCopiesVerifiesAndSwitches(t *testing.T) {
	windowsOnly(t)
	ctx := context.Background()
	s := newStore(t)
	cur := legacyWithData(t, s)
	to := filepath.Join(t.TempDir(), "新しい保存場所")
	if err := s.RequestMove(MoveRequest{To: to, From: cur.Root, RequestedBy: "admin"}); err != nil {
		t.Fatal(err)
	}
	req, err := s.PendingMove()
	if err != nil || req == nil {
		t.Fatalf("予約: %+v %v", req, err)
	}
	want, err := tableCountsFile(ctx, cur.Database)
	if err != nil {
		t.Fatal(err)
	}
	var wantRows int64
	for _, n := range want {
		wantRows += n
	}
	moved, res := s.PerformMove(ctx, cur, *req, MoveOptions{System: okSystem(), Extra: []string{"numbering-issued.json"}})
	if moved == nil || !res.OK || res.Tables != len(want) || res.Rows != wantRows || res.Files != 4 || want["move_test_customer"] != 3 {
		t.Fatalf("移動: %+v（表 %d・行 %d のはず）", res, len(want), wantRows)
	}
	if got, err := tableCountsFile(ctx, filepath.Join(to, "database", "gyomu.db")); err != nil || compareCounts(want, got) != "" {
		t.Errorf("写したデータベースの件数: %v", err)
	}
	if p, _ := s.PendingMove(); p != nil {
		t.Error("予約が残っています（1 回だけ試すはず）")
	}
	for rel, want := range map[string]string{`attachments\202609\a.pdf`: "添付", `shared-documents\202609\b.pdf`: "共有資料",
		`backups\backup-1.zip`: "書庫", "numbering-issued.json": `{"quote":{"2026":3}}`} {
		got, err := os.ReadFile(filepath.Join(to, rel))
		if err != nil || string(got) != want {
			t.Errorf("%s: %q %v", rel, got, err)
		}
	}
	if _, err := os.Stat(filepath.Join(to, "shared-documents", ".incoming")); !errors.Is(err, os.ErrNotExist) {
		t.Error("受け取りの途中の一時ファイルを写しました")
	}
	if _, err := os.Stat(cur.Database); err != nil {
		t.Error("元のデータベースを消しました")
	}
	loc, err := s.Resolve(cur.Root)
	if err != nil || loc.Root != to || loc.Layout != LayoutV2 || loc.ID != cur.ID {
		t.Fatalf("切り替えたあと: %+v %v", loc, err)
	}
	moved.Finish()
	if m, _ := readMarker(cur.Root); m == nil || m.MovedTo != to {
		t.Errorf("元の目印に移した先がありません: %+v", m)
	}
	r, err := s.TakeMoveResult()
	if err != nil || r == nil || !r.OK || len(r.Steps) != 6 || !strings.HasPrefix(r.Steps[5], "6.") {
		t.Errorf("結果: %+v %v", r, err)
	}
	if again, _ := s.TakeMoveResult(); again != nil {
		t.Error("結果を 2 回知らせます")
	}
	if last, _ := s.LastMoveResult(); last == nil || !last.OK {
		t.Error("画面に出す最後の結果がありません")
	}
}

// 移せなかったら（使えない場所・写しの途中の失敗）、記録を変えず、写したものを片付ける。空でないフォルダの中身には触らない。
// 新しい置き場で起動できなかったら、記録を元の置き場に戻す。
func TestPerformMoveFailsSafely(t *testing.T) {
	windowsOnly(t)
	ctx := context.Background()
	s := newStore(t)
	cur := legacyWithData(t, s)

	busy := filepath.Join(t.TempDir(), "busy")
	_ = os.MkdirAll(busy, 0o700)
	_ = os.WriteFile(filepath.Join(busy, "大事なファイル.txt"), []byte("消さない"), 0o600)
	if moved, res := s.PerformMove(ctx, cur, MoveRequest{To: busy}, MoveOptions{System: okSystem()}); moved != nil || res.OK || !strings.Contains(res.Message, "元の保存場所のまま") {
		t.Fatalf("空でないフォルダ: %+v", res)
	}
	if got, _ := os.ReadFile(filepath.Join(busy, "大事なファイル.txt")); string(got) != "消さない" {
		t.Error("移せなかったのに、そのフォルダの中身を消しました")
	}

	to := filepath.Join(t.TempDir(), "途中で失敗")
	copyHook = func(rel string) error {
		if strings.Contains(rel, "b.pdf") {
			return errors.New("試験の書き込みの失敗")
		}
		return nil
	}
	moved, res := s.PerformMove(ctx, cur, MoveRequest{To: to}, MoveOptions{System: okSystem()})
	copyHook = nil
	if moved != nil || res.OK {
		t.Fatalf("写しの途中の失敗: %+v", res)
	}
	if _, err := os.Stat(to); !errors.Is(err, os.ErrNotExist) {
		t.Error("途中まで写したものが残っています")
	}
	if loc, err := s.Resolve(cur.Root); err != nil || loc.Root != cur.Root {
		t.Fatalf("失敗のあとの記録: %+v %v", loc, err)
	}

	to2 := filepath.Join(t.TempDir(), "起動できない")
	moved, res = s.PerformMove(ctx, cur, MoveRequest{To: to2}, MoveOptions{System: okSystem()})
	if moved == nil || !res.OK {
		t.Fatalf("移動: %+v", res)
	}
	if err := moved.Rollback("試験のための起動の失敗"); err != nil {
		t.Fatal(err)
	}
	if loc, err := s.Resolve(cur.Root); err != nil || loc.Root != cur.Root {
		t.Fatalf("戻したあとの記録: %+v %v", loc, err)
	}
	if r, _ := s.TakeMoveResult(); r == nil || r.OK || !strings.Contains(r.Message, "元の保存場所に戻しました") {
		t.Errorf("戻した結果: %+v", r)
	}
}
