package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gyomu/app/internal/backup"
	"gyomu/app/internal/config"
	"gyomu/app/internal/numbering"
)

// preparedRestore は、業務データを作ってバックアップを取り、そのあとにデータを変えてから、そのバックアップからの復元を準備する
// （DB は閉じて返す。本番では、準備のあとアプリを起動し直す）。
func preparedRestore(t *testing.T) config.Config {
	t.Helper()
	ctx := context.Background()
	root := filepath.Join(t.TempDir(), "data")
	cfg := config.Default()
	cfg.UseLocation(root, config.LayoutV2)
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
	a, err := mgr.Create(ctx, backup.CreateOptions{Note: "試験"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Write().ExecContext(ctx, `INSERT INTO app_setting (key, value, updated_at) VALUES ('test.after', 'x', '2026-09-15T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfg.AttachmentDir(), "after.txt"), []byte("あとから"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.PrepareRestore(ctx, a.Name, backup.RestoreOptions{}); err != nil {
		t.Fatal(err)
	}
	return cfg
}

// 起動のとき、準備した復元を置いて確かめ、DB を開けたら手順の記録を片付けること。
func TestApplyRestoreAndOpenRestoresThenFinishes(t *testing.T) {
	ctx := context.Background()
	t.Cleanup(func() { numbering.UseWatermark(nil) })
	cfg := preparedRestore(t)

	db, res, _, err := applyRestoreAndOpen(ctx, &cfg, nil, false, openWatermark(cfg))
	if err != nil || res == nil || !res.OK {
		t.Fatalf("復元して起動: %+v %v", res, err)
	}
	defer func() { _ = db.Close() }()
	if settingIn(t, db, "test.after") != "" {
		t.Error("バックアップのあとに足した行が残っています（復元されていません）")
	}
	if _, err := os.Stat(filepath.Join(cfg.AttachmentDir(), "after.txt")); err == nil {
		t.Error("バックアップのあとに足した添付が残っています")
	}
	if backup.HasAppliedRestore(cfg.Storage.DataDir) || backup.HasPendingRestoreAt(cfg.Storage.DataDir) {
		t.Error("起動できたのに、復元の準備・手順の記録が残っています")
	}
}

// 復元したデータで起動できなければ（DB の移行の失敗など）、復元の前のデータに戻して起動を続けること。
func TestApplyRestoreAndOpenRollsBackWhenRestoredDataCannotOpen(t *testing.T) {
	ctx := context.Background()
	t.Cleanup(func() { numbering.UseWatermark(nil) })
	cfg := preparedRestore(t)
	calls := 0
	openDatabaseHook = func(config.Config) error {
		calls++
		if calls == 1 {
			return errors.New("DB の移行に失敗しました（試験）")
		}
		return nil
	}
	t.Cleanup(func() { openDatabaseHook = nil })

	db, res, _, err := applyRestoreAndOpen(ctx, &cfg, nil, false, openWatermark(cfg))
	if err != nil || res == nil || res.OK || !res.RolledBack {
		t.Fatalf("起動できないときの戻し: %+v %v", res, err)
	}
	defer func() { _ = db.Close() }()
	if calls != 2 {
		t.Errorf("開き直した回数 = %d（2 のはず）", calls)
	}
	if settingIn(t, db, "test.after") != "x" {
		t.Error("復元の前のデータに戻っていません")
	}
	if _, err := os.Stat(filepath.Join(cfg.AttachmentDir(), "after.txt")); err != nil {
		t.Error("復元の前の添付ファイルに戻っていません")
	}
	entries, _ := os.ReadDir(cfg.Storage.DataDir)
	for _, e := range entries {
		if strings.Contains(e.Name(), ".replaced-") {
			t.Errorf("戻したのに、残した名前が残っています: %s", e.Name())
		}
	}
	if !strings.Contains(strings.Join(res.Problems, " "), "移行") {
		t.Errorf("戻した理由: %v", res.Problems)
	}
}
