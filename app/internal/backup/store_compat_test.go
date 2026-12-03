package backup_test

// 前の形式の書庫との互換。
//   - 前の版で作った書庫（1 つのファイル）は、世代の置き場に変えたあとも、一覧・確かめ・試しの復元・復元ができる
//   - 前の形式の書庫も、世代を残す決まりで日付から片付く（残すものは、世代と同じ決まり）
// 前の版のクラウド版・AI の変更の直前の写しで作ったものの読み方は、legacy_compat_test.go で確かめる。

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"gyomu/app/internal/backup"
	"gyomu/app/internal/timeutil"
)

func TestStoreKeepsOldFormatArchivesUsable(t *testing.T) {
	ctx := context.Background()
	s := newStoreEnv(t)
	legacy := s.mgr(func(o *backup.Options) { o.Format = backup.FormatArchive })
	old, err := legacy.Create(ctx, backup.CreateOptions{Note: "前の版", Auto: true})
	if err != nil || old.Format != "" && old.Format != backup.FormatArchive || !strings.HasSuffix(old.Name, ".zip") {
		t.Fatalf("前の版の書庫: %+v %v", old, err)
	}
	s.nextDay()
	mgr := s.mgr()
	g := mustCreate(t, mgr, "新しい形式")
	list := mustList(t, mgr)
	if len(list) != 2 || list[0].Name != g.Name || list[1].Name != old.Name || list[1].Format != backup.FormatArchive || list[1].State != backup.StateOK {
		t.Fatalf("一覧: %+v", list)
	}
	if res, err := mgr.Verify(ctx, old.Name, ""); err != nil || !res.OK || res.Authenticity != backup.AuthVerified {
		t.Fatalf("前の形式の確かめ: %+v %v", res, err)
	}
	if tr, err := mgr.TestRestore(ctx, old.Name, ""); err != nil || !tr.OK {
		t.Fatalf("前の形式の試しの復元: %+v %v", tr, err)
	}
	// 前の形式の書庫からの復元（退避は世代の置き場に作る）
	s.write(s.attachDir, "after.txt", "あとから")
	s.exec(`INSERT INTO app_setting (key, value, updated_at) VALUES ('test.after', 'x', '2026-09-15T00:00:00Z')`)
	prep, err := mgr.PrepareRestore(ctx, old.Name, backup.RestoreOptions{})
	if err != nil || !strings.HasPrefix(prep.SafetyBackup, "pre-restore-") || !strings.HasSuffix(prep.SafetyBackup, ".gen") {
		t.Fatalf("前の形式からの復元の準備: %+v %v", prep, err)
	}
	s.closeDB()
	res, err := backup.ApplyPendingRestoreDirs(s.dataDir, s.dbPath, s.dirs())
	if err != nil || res == nil || !res.OK {
		t.Fatalf("前の形式からの復元: %+v %v", res, err)
	}
	if _, err := os.Stat(filepath.Join(s.attachDir, "after.txt")); err == nil {
		t.Error("前の形式から戻したのに、あとから足した添付が残っています")
	}
	db := openMigrated(t, s.dbPath)
	defer func() { _ = db.Close() }()
	if setting(t, db, "test.after") != "" {
		t.Error("前の形式から戻したのに、あとから足した行が残っています")
	}
}

// 前の版で毎週作っていた書庫（10 個）は、世代の置き場に変えたあと、世代を残す決まり（毎日 7・毎週 4・毎月 3）の外のものから消える。
func TestStoreRetentionAgesOutOldFormatArchives(t *testing.T) {
	ctx := context.Background()
	s := newStoreEnv(t)
	legacy := s.mgr(func(o *backup.Options) { o.Format = backup.FormatArchive; o.KeepGens = 100 })
	s.clock.Set(time.Date(2026, 6, 1, 22, 0, 0, 0, timeutil.JST)) // 月曜
	var olds []string
	for i := 0; i < 10; i++ { // 6/1・6/8・…・8/3
		a, err := legacy.Create(ctx, backup.CreateOptions{Note: "前の版", Auto: true})
		if err != nil {
			t.Fatal(err)
		}
		olds = append(olds, a.Name)
		s.clock.Advance(7 * 24 * time.Hour)
	}
	// 8/10: 世代の置き場の最初の世代。毎日 7 は「作った日」を新しいほうから 7 日分（8/10・8/3・7/27・7/20・7/13・7/6・6/29）
	g := mustCreate(t, s.mgr(), "新しい形式")
	left := names(t, s.backupDir)
	for i, n := range olds {
		want := i >= 4 // 6/1・6/8・6/15・6/22 は消え、6/29 からあとは残る
		if slices.Contains(left, n) != want {
			t.Errorf("前の形式の書庫 %s（%d 番め）: 残っている=%v（期待 %v）", n, i+1, !want, want)
		}
	}
	list := mustList(t, s.mgr())
	if len(list) != 7 || list[0].Name != g.Name {
		t.Fatalf("一覧: %d 件 %+v", len(list), list)
	}
	for _, a := range list {
		if len(a.KeptFor) == 0 {
			t.Errorf("残す理由の無いものが一覧にあります: %s", a.Name)
		}
	}
}
