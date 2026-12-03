package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gyomu/app/internal/branding"
	"gyomu/app/internal/config"
	"gyomu/app/internal/datalocation"
	"gyomu/app/internal/server"
	"gyomu/app/internal/store"
)

// 業務データの保存場所を、起動の流れで確かめる:
// 見つからなければ空の DB を作らずに止める・はじめての起動は画面で決める・前の版の場所はそのまま使う・
// 予約した移動は DB を開く前に行い、新しい場所で起動できなければ元の場所に戻す・確かめで断られたら元の場所のまま。

// fakeDrive は、試験の一時フォルダを「内蔵の NTFS のドライブ」と見なす（本物のドライブの確かめは datalocation の試験で行う）。
type fakeDrive struct{}

func (fakeDrive) DriveType(string) (datalocation.DriveKind, error) {
	return datalocation.DriveFixed, nil
}
func (fakeDrive) ExternalBus(string) (bool, error)  { return false, nil }
func (fakeDrive) FileSystem(string) (string, error) { return "NTFS", nil }
func (fakeDrive) FreeBytes(string) (uint64, error)  { return 100 << 30, nil }
func (fakeDrive) SharedFolders() ([]string, error)  { return nil, nil }
func (fakeDrive) Env(string) string                 { return "" }

func testLocStore(t *testing.T) datalocation.Store {
	t.Helper()
	return datalocation.Store{ControlDir: filepath.Join(t.TempDir(), "control"), DBFile: branding.DatabaseFileName, Product: branding.TechnicalID}
}

func noChoose(t *testing.T) chooseFunc {
	return func(context.Context, config.Config, datalocation.Store) (server.StorageChoice, error) {
		t.Fatal("はじめての起動の画面を出してはいけない場面で出しました")
		return server.StorageChoice{}, nil
	}
}

func TestResolveDataPlaceStopsWhenLocationIsMissing(t *testing.T) {
	ctx := context.Background()

	// 1) 保存場所のフォルダが無い（ドライブが外れた・消した）
	ls := testLocStore(t)
	root := filepath.Join(t.TempDir(), "data")
	if _, err := ls.Initialize(root); err != nil {
		t.Fatal(err)
	}
	if err := ls.MarkDatabaseReady(); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(root); err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	_, err := resolveDataPlaceWith(ctx, &cfg, ls, filepath.Join(t.TempDir(), "legacy"), fakeDrive{}, false, noChoose(t))
	if err == nil || !strings.Contains(err.Error(), "データの保存場所が見つかりません") || !strings.Contains(err.Error(), "空のデータベースは作らず") {
		t.Fatalf("見つからない保存場所で止まりません: %v", err)
	}
	if _, err := os.Stat(root); !os.IsNotExist(err) {
		t.Fatalf("見つからない保存場所に何かを作りました: %v", err)
	}

	// 2) フォルダはあるが、DB が無い（作り終えたあと）
	ls2 := testLocStore(t)
	root2 := filepath.Join(t.TempDir(), "data")
	loc2, err := ls2.Initialize(root2)
	if err != nil {
		t.Fatal(err)
	}
	if err := ls2.MarkDatabaseReady(); err != nil {
		t.Fatal(err)
	}
	cfg2 := config.Default()
	if _, err := resolveDataPlaceWith(ctx, &cfg2, ls2, filepath.Join(t.TempDir(), "legacy"), fakeDrive{}, false, noChoose(t)); err == nil ||
		!strings.Contains(err.Error(), "データの保存場所が見つかりません") {
		t.Fatalf("DB の無い保存場所で止まりません: %v", err)
	}
	if _, err := os.Stat(loc2.Database); !os.IsNotExist(err) {
		t.Fatalf("空の DB を作りました: %v", err)
	}
}

func TestResolveDataPlaceFirstRunAsksAndUsesNewLayout(t *testing.T) {
	ctx := context.Background()
	ls := testLocStore(t)
	root := filepath.Join(t.TempDir(), "data")
	asked := false
	choose := func(_ context.Context, _ config.Config, s datalocation.Store) (server.StorageChoice, error) {
		asked = true
		loc, err := s.Initialize(root)
		return server.StorageChoice{Location: loc}, err
	}
	cfg := config.Default()
	p, err := resolveDataPlaceWith(ctx, &cfg, ls, filepath.Join(t.TempDir(), "legacy"), fakeDrive{}, false, choose)
	if err != nil {
		t.Fatal(err)
	}
	if !asked || !p.chosen {
		t.Fatalf("はじめての起動で保存場所を尋ねていません: asked=%v chosen=%v", asked, p.chosen)
	}
	want := map[string]string{
		cfg.DatabasePath():      filepath.Join(root, "database", branding.DatabaseFileName),
		cfg.AttachmentDir():     filepath.Join(root, "attachments"),
		cfg.SharedDocumentDir(): filepath.Join(root, "shared-documents"),
		cfg.Storage.BackupDir:   filepath.Join(root, "backups"),
	}
	for got, w := range want {
		if got != w {
			t.Errorf("新しい並びの場所: %s（期待 %s）", got, w)
		}
	}

	// -check では、はじめての起動の画面を出さずに止める
	ls2 := testLocStore(t)
	cfg2 := config.Default()
	if _, err := resolveDataPlaceWith(ctx, &cfg2, ls2, filepath.Join(t.TempDir(), "legacy"), fakeDrive{}, true, noChoose(t)); err == nil ||
		!strings.Contains(err.Error(), "まだ決まっていません") {
		t.Fatalf("-check で、決まっていない保存場所を知らせません: %v", err)
	}
}

func TestResolveDataPlaceKeepsPreviousVersionData(t *testing.T) {
	ctx := context.Background()
	ls := testLocStore(t)
	legacy := t.TempDir()
	cfgOld := config.Default()
	cfgOld.UseLocation(legacy, "legacy")
	db, err := openDatabase(ctx, cfgOld)
	if err != nil {
		t.Fatal(err)
	}
	_ = db.Close()

	cfg := config.Default()
	p, err := resolveDataPlaceWith(ctx, &cfg, ls, legacy, fakeDrive{}, false, noChoose(t))
	if err != nil {
		t.Fatal(err)
	}
	if !p.loc.Adopted || cfg.DatabasePath() != filepath.Join(legacy, "data", branding.DatabaseFileName) ||
		cfg.AttachmentDir() != filepath.Join(legacy, "data", "attachments") {
		t.Fatalf("前の版の場所をそのまま使っていません: %+v / %s", p.loc, cfg.DatabasePath())
	}
}

// newPlaceWithData は、新しい並びの保存場所に、業務データ（DB・添付・共有資料・採番の控え）を作る。
func newPlaceWithData(t *testing.T) (*dataPlace, *config.Config) {
	t.Helper()
	ctx := context.Background()
	ls := testLocStore(t)
	loc, err := ls.Initialize(filepath.Join(t.TempDir(), "old"))
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.UseLocation(loc.Root, loc.Layout)
	db, err := openDatabase(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Write().ExecContext(ctx, `INSERT INTO app_setting (key, value, updated_at) VALUES ('test.move', 'v1', '2026-09-14T00:00:00Z')`)
	_ = db.Close()
	if err != nil {
		t.Fatal(err)
	}
	if err := ls.MarkDatabaseReady(); err != nil {
		t.Fatal(err)
	}
	for rel, body := range map[string]string{
		filepath.Join("attachments", "2026", "a.txt"):         "添付",
		filepath.Join("shared-documents", "x", "doc.pdf"):     "%PDF-1.7 資料",
		filepath.Join("backups", "gyomu-backup-20260914.zip"): "書庫",
		"numbering-issued.json":                               `{"version":1}`,
	} {
		p := filepath.Join(loc.Root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return &dataPlace{store: ls, loc: loc, sys: fakeDrive{}}, &cfg
}

func settingIn(t *testing.T, db *store.DB, key string) string {
	t.Helper()
	var v string
	_ = db.Read().QueryRow(`SELECT value FROM app_setting WHERE key = ?`, key).Scan(&v)
	return v
}

func auditSummaries(t *testing.T, db *store.DB) []string {
	t.Helper()
	rows, err := db.Read().Query(`SELECT summary FROM audit_log WHERE target_type = 'data_location' ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	return out
}

func TestOpenBusinessDataMovesVerifiesAndSwitches(t *testing.T) {
	ctx := context.Background()
	p, cfg := newPlaceWithData(t)
	old := p.loc.Root
	to := filepath.Join(t.TempDir(), "new")
	if err := p.store.RequestMove(datalocation.MoveRequest{To: to, From: old, RequestedBy: "管理者"}); err != nil {
		t.Fatal(err)
	}

	db, err := openBusinessData(ctx, cfg, p, false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()

	if cfg.Storage.DataDir != to || cfg.DatabasePath() != filepath.Join(to, "database", branding.DatabaseFileName) || p.loc.Root != to {
		t.Fatalf("移した先に切り替わっていません: %s / %s", cfg.Storage.DataDir, cfg.DatabasePath())
	}
	if v := settingIn(t, db, "test.move"); v != "v1" {
		t.Fatalf("移した DB に、元の業務データがありません: %q", v)
	}
	for rel, body := range map[string]string{
		filepath.Join("attachments", "2026", "a.txt"):         "添付",
		filepath.Join("shared-documents", "x", "doc.pdf"):     "%PDF-1.7 資料",
		filepath.Join("backups", "gyomu-backup-20260914.zip"): "書庫",
		"numbering-issued.json":                               `{"version":1}`,
	} {
		got, err := os.ReadFile(filepath.Join(to, rel))
		if err != nil || string(got) != body {
			t.Errorf("移した先の %s が元と違います: %q (%v)", rel, got, err)
		}
		if _, err := os.Stat(filepath.Join(old, rel)); err != nil {
			t.Errorf("元の場所の %s を消しました（元のデータは残すこと）: %v", rel, err)
		}
	}
	ptr, err := p.store.ReadPointer()
	if err != nil || ptr == nil || ptr.Root != to || !ptr.DatabaseReady {
		t.Fatalf("記録が移した先を指していません: %+v (%v)", ptr, err)
	}
	marker, _ := os.ReadFile(filepath.Join(old, "data-location.json"))
	if !strings.Contains(string(marker), `"moved_to"`) {
		t.Fatalf("元の場所の目印に「移した」とありません: %s", marker)
	}
	if _, err := os.Stat(filepath.Join(old, "MOVED_TO.txt")); err != nil {
		t.Fatalf("元の場所に移した先の案内がありません: %v", err)
	}
	if req, _ := p.store.PendingMove(); req != nil {
		t.Fatalf("移したあとも予約が残っています: %+v", req)
	}
	last, _ := p.store.LastMoveResult()
	if last == nil || !last.OK || last.Rows == 0 || last.Files < 3 {
		t.Fatalf("移した結果が残っていません: %+v", last)
	}
	sums := auditSummaries(t, db)
	if len(sums) == 0 || !strings.Contains(sums[len(sums)-1], "移しました") {
		t.Fatalf("移した結果が操作履歴にありません: %v", sums)
	}
}

func TestOpenBusinessDataRollsBackWhenNewPlaceFails(t *testing.T) {
	ctx := context.Background()
	p, cfg := newPlaceWithData(t)
	old := p.loc.Root
	to := filepath.Join(t.TempDir(), "new")
	if err := p.store.RequestMove(datalocation.MoveRequest{To: to, From: old}); err != nil {
		t.Fatal(err)
	}
	openDatabaseHook = func(c config.Config) error {
		if datalocation.Within(c.DatabasePath(), to) {
			return errors.New("試験: 新しい保存場所で起動できません")
		}
		return nil
	}
	t.Cleanup(func() { openDatabaseHook = nil })

	db, err := openBusinessData(ctx, cfg, p, false)
	if err != nil {
		t.Fatalf("元の保存場所に戻して起動できません: %v", err)
	}
	defer func() { _ = db.Close() }()

	if cfg.Storage.DataDir != old || p.loc.Root != old {
		t.Fatalf("元の保存場所に戻っていません: %s", cfg.Storage.DataDir)
	}
	ptr, _ := p.store.ReadPointer()
	if ptr == nil || ptr.Root != old {
		t.Fatalf("記録が元の保存場所に戻っていません: %+v", ptr)
	}
	if v := settingIn(t, db, "test.move"); v != "v1" {
		t.Fatalf("元の DB の業務データが変わりました: %q", v)
	}
	marker, _ := os.ReadFile(filepath.Join(old, "data-location.json"))
	if strings.Contains(string(marker), `"moved_to"`) {
		t.Fatalf("戻したのに、元の場所の目印に「移した」とあります: %s", marker)
	}
	last, _ := p.store.LastMoveResult()
	if last == nil || last.OK || !strings.Contains(last.Message, "元の保存場所に戻しました") {
		t.Fatalf("戻した結果が残っていません: %+v", last)
	}
	sums := auditSummaries(t, db)
	if len(sums) == 0 || !strings.Contains(sums[len(sums)-1], "元の保存場所に戻しました") {
		t.Fatalf("戻した結果が元の DB の操作履歴にありません: %v", sums)
	}
}

func TestOpenBusinessDataKeepsOldPlaceWhenCheckFails(t *testing.T) {
	ctx := context.Background()
	p, cfg := newPlaceWithData(t)
	old := p.loc.Root
	to := t.TempDir()
	if err := p.store.RequestMove(datalocation.MoveRequest{To: to, From: old}); err != nil {
		t.Fatal(err)
	}
	// 予約のあとで、移す先に別のファイルが置かれた（空でなくなった）
	other := filepath.Join(to, "other.txt")
	if err := os.WriteFile(other, []byte("別のデータ"), 0o600); err != nil {
		t.Fatal(err)
	}

	db, err := openBusinessData(ctx, cfg, p, false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if cfg.Storage.DataDir != old {
		t.Fatalf("確かめで断られたのに、保存場所が変わりました: %s", cfg.Storage.DataDir)
	}
	entries, _ := os.ReadDir(to)
	if len(entries) != 1 {
		t.Fatalf("移す先に何かを残しました・消しました: %v", entries)
	}
	sums := auditSummaries(t, db)
	if len(sums) == 0 || !strings.Contains(sums[len(sums)-1], "元の保存場所のまま") {
		t.Fatalf("移せなかった結果が操作履歴にありません: %v", sums)
	}
}

func TestOpenBusinessDataCheckOnlyDoesNotMove(t *testing.T) {
	ctx := context.Background()
	p, cfg := newPlaceWithData(t)
	old := p.loc.Root
	to := filepath.Join(t.TempDir(), "new")
	if err := p.store.RequestMove(datalocation.MoveRequest{To: to, From: old}); err != nil {
		t.Fatal(err)
	}
	db, err := openBusinessData(ctx, cfg, p, true)
	if err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	if cfg.Storage.DataDir != old {
		t.Fatalf("-check で保存場所を移しました: %s", cfg.Storage.DataDir)
	}
	if req, _ := p.store.PendingMove(); req == nil {
		t.Fatal("-check で移す予約を消しました")
	}
	if _, err := os.Stat(to); !os.IsNotExist(err) {
		t.Fatalf("-check で移す先に何かを作りました: %v", err)
	}
}
