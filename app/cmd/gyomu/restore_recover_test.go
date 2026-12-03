package main

// 復元の適用が途中で止まったあとの起動の順番: 保存場所を確かめる前に元に戻すことと、
// 起動を確かめる前に止まった復元の記録を片付けて知らせること。

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gyomu/app/internal/backup"
	"gyomu/app/internal/config"
	"gyomu/app/internal/numbering"
)

// 復元の途中で DB の名前を変えて残したところで止まっても（記録は「DB を作り終えた」）、保存場所を確かめる前に元に戻して起動を続けること
// （前は「データベースがありません」で止まり、手順の記録からの戻しが一度も走らなかった）。-check では戻さずに理由を示す。
func TestResolveDataPlaceRecoversInterruptedRestore(t *testing.T) {
	ctx := context.Background()
	ls := testLocStore(t)
	root := filepath.Join(t.TempDir(), "data")
	loc, err := ls.Initialize(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(loc.Database), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(loc.Database, []byte("元の DB"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := ls.MarkDatabaseReady(); err != nil {
		t.Fatal(err)
	}
	aside := loc.Database + ".replaced-20260101-000000"
	if err := os.Rename(loc.Database, aside); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(map[string]any{
		"version": 1, "state": "applying", "stamp": "20260101-000000", "archive": "backup-x.zip",
		"items": []map[string]any{{"label": "データベース", "live": loc.Database,
			"src": filepath.Join(root, "restore-pending", "database", "gyomu.db"), "aside": aside, "moved": true, "main": true}},
	})
	if err := os.WriteFile(filepath.Join(root, "restore-journal.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	legacy := filepath.Join(t.TempDir(), "legacy")

	check := config.Default()
	if _, err := resolveDataPlaceWith(ctx, &check, ls, legacy, fakeDrive{}, true, noChoose(t)); err == nil || !strings.Contains(err.Error(), "復元の途中") {
		t.Fatalf("-check のとき: %v", err)
	}
	if _, err := os.Stat(aside); err != nil {
		t.Fatal("-check で戻してしまいました")
	}

	cfg := config.Default()
	p, err := resolveDataPlaceWith(ctx, &cfg, ls, legacy, fakeDrive{}, false, noChoose(t))
	if err != nil || p == nil || p.recovered == nil || !p.recovered.RolledBack || p.recovered.Archive != "backup-x.zip" {
		t.Fatalf("途中で止まった復元のあとの起動: %+v %v", p, err)
	}
	if b, err := os.ReadFile(loc.Database); err != nil || string(b) != "元の DB" {
		t.Fatalf("元の DB に戻っていません: %q %v", b, err)
	}
	if _, err := os.Stat(filepath.Join(root, "restore-journal.json")); err == nil {
		t.Error("手順の記録が残っています")
	}
}

// 前の起動で、置いて確かめたあと、起動を確かめる前に止まっていたら、この起動で開けたことを確かめて記録を片付け、結果を知らせること（戻さない）。
func TestApplyRestoreAndOpenFinishesAppliedRestoreFromPreviousStart(t *testing.T) {
	ctx := context.Background()
	t.Cleanup(func() { numbering.UseWatermark(nil) })
	cfg := preparedRestore(t)
	dirs := backup.RestoreDirs{Attachments: cfg.AttachmentDir(), SharedDocuments: cfg.SharedDocumentDir()}
	if res, err := backup.ApplyPendingRestoreDirs(cfg.Storage.DataDir, cfg.DatabasePath(), dirs); err != nil || res == nil || !res.OK {
		t.Fatalf("適用: %+v %v", res, err)
	}
	// ここで止まった（DB を開いて起動を確かめる前）。次の起動:
	db, res, _, err := applyRestoreAndOpen(ctx, &cfg, nil, false, openWatermark(cfg))
	if err != nil || res == nil || !res.OK || !strings.Contains(strings.Join(res.Steps, " "), "起動を確かめる前に止まっていました") {
		t.Fatalf("次の起動: %+v %v", res, err)
	}
	defer func() { _ = db.Close() }()
	if settingIn(t, db, "test.after") != "" {
		t.Error("復元したデータで開いていません")
	}
	if backup.HasAppliedRestore(cfg.Storage.DataDir) {
		t.Error("手順の記録が残っています")
	}
}
