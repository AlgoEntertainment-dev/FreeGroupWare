package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gyomu/app/internal/backup"
	"gyomu/app/internal/config"
	"gyomu/app/internal/datalocation"
	"gyomu/app/internal/numbering"
)

// backupArchive は、元の PC の業務データを作ってバックアップを取り、書庫のファイルの場所を返す。
func backupArchive(t *testing.T) string {
	t.Helper()
	ctx := context.Background()
	cfg := config.Default()
	cfg.UseLocation(filepath.Join(t.TempDir(), "old-pc", "data"), config.LayoutV2)
	for _, d := range []string{cfg.AttachmentDir(), cfg.SharedDocumentDir()} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	db, err := openDatabase(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if err := os.WriteFile(filepath.Join(cfg.AttachmentDir(), "a.txt"), []byte("添付"), 0o600); err != nil {
		t.Fatal(err)
	}
	mgr := backup.NewManager(backup.Options{
		DB: db, DataDir: cfg.Storage.DataDir, DatabasePath: cfg.DatabasePath(), AttachmentDir: cfg.AttachmentDir(),
		SharedDocumentDir: cfg.SharedDocumentDir(), BackupDir: cfg.Storage.BackupDir, AppVersion: "test",
	})
	a, err := mgr.Create(ctx, backup.CreateOptions{Note: "元の PC"})
	if err != nil {
		t.Fatal(err)
	}
	return a.Path
}

// 新しい PC の「バックアップから始める」を置けなかったら（確かめに通らない）、空の DB を作らずに起動を止め、保存場所の記録を消して、
// 次の起動で、はじめての起動の画面に戻すこと（前は空の DB を作って、空の状態で起動していた）。
func TestStartFromBackupFailureReturnsToFirstRun(t *testing.T) {
	ctx := context.Background()
	t.Cleanup(func() { numbering.UseWatermark(nil) })
	archive := backupArchive(t)
	ls := testLocStore(t)
	newRoot := filepath.Join(t.TempDir(), "new-pc", "data")
	if _, err := backup.PrepareStartFromBackup(ctx, backup.StartOptions{ArchivePath: archive, DataDir: newRoot, AcceptUnverified: true}); err != nil {
		t.Fatal(err)
	}
	loc, err := ls.Initialize(newRoot)
	if err != nil {
		t.Fatal(err)
	}
	// 置いたあとの確かめに通らないようにする（壊れた書庫の代わり）
	mark := filepath.Join(newRoot, "restore-pending", "RESTORE_PENDING")
	raw, err := os.ReadFile(mark)
	if err != nil {
		t.Fatal(err)
	}
	var info map[string]any
	if err := json.Unmarshal(raw, &info); err != nil {
		t.Fatal(err)
	}
	info["counts"].(map[string]any)["company"] = 99
	out, _ := json.Marshal(info)
	if err := os.WriteFile(mark, out, 0o600); err != nil {
		t.Fatal(err)
	}

	cfg := config.Default()
	cfg.UseLocation(newRoot, config.LayoutV2)
	place := &dataPlace{store: ls, loc: loc, chosen: true, restored: true}
	db, res, _, err := applyRestoreAndOpen(ctx, &cfg, place, false, openWatermark(cfg))
	if db != nil {
		_ = db.Close()
		t.Fatal("空の DB を開いて起動を続けました")
	}
	if err == nil || !strings.Contains(err.Error(), "バックアップから始めることができませんでした") || !strings.Contains(err.Error(), "はじめての起動の画面に戻ります") {
		t.Fatalf("起動を止めた理由: %v", err)
	}
	if res == nil || !res.StartFromBackup || res.OK || !res.RolledBack {
		t.Errorf("結果: %+v", res)
	}
	if _, err := os.Stat(cfg.DatabasePath()); err == nil {
		t.Error("空の DB を作りました")
	}
	if p, err := ls.ReadPointer(); err != nil || p != nil {
		t.Errorf("保存場所の記録が残っています: %+v %v", p, err)
	}
	if _, err := ls.Resolve(filepath.Join(t.TempDir(), "legacy")); !errors.Is(err, datalocation.ErrNotChosen) {
		t.Errorf("次の起動が、はじめての起動になりません: %v", err)
	}
}
