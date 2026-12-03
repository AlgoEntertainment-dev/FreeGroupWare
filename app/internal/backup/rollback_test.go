package backup_test

// 復元の適用の失敗時のロールバック（置いたあとの確かめに通らない・途中で止まった・起動できない）。

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"gyomu/app/internal/backup"
)

// prepareRestoreAfterChange は、バックアップを作ったあとにデータを変え、そのバックアップからの復元を準備して DB を閉じる。
func prepareRestoreAfterChange(t *testing.T) *testEnv {
	t.Helper()
	ctx := context.Background()
	e := newEnv(t)
	mgr := e.manager()
	a, err := mgr.Create(ctx, backup.CreateOptions{Note: "元"})
	if err != nil {
		t.Fatal(err)
	}
	e.write(e.attachDir, "after.txt", "あとから")
	e.exec(`INSERT INTO app_setting (key, value, updated_at) VALUES ('test.after', 'x', '2026-09-15T00:00:00Z')`)
	if _, err := mgr.PrepareRestore(ctx, a.Name, backup.RestoreOptions{}); err != nil {
		t.Fatal(err)
	}
	e.closeDB()
	return e
}

// asideLeft は、置く前のデータを残した名前（.replaced-）が残っていれば返す。
func asideLeft(t *testing.T, dirs ...string) []string {
	var out []string
	for _, d := range dirs {
		for _, n := range names(t, d) {
			if strings.Contains(n, ".replaced-") {
				out = append(out, filepath.Join(d, n))
			}
		}
	}
	return out
}

// 置いたあとの確かめ（件数）に通らなければ、置く前のデータに戻し、起動は続けられること。
func TestApplyRollsBackWhenPlacedDataDoesNotMatch(t *testing.T) {
	e := prepareRestoreAfterChange(t)
	before := fileSHA(t, e.dbPath)
	// 印の件数を変えて、置いたあとの確かめに通らないようにする（展開の誤り・壊れた書庫の代わり）
	mark := filepath.Join(e.dataDir, "restore-pending", "RESTORE_PENDING")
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

	res, err := backup.ApplyPendingRestoreDirs(e.dataDir, e.dbPath, e.dirs())
	if err != nil || res == nil || res.OK || !res.RolledBack || len(res.Problems) == 0 {
		t.Fatalf("確かめに通らないときの扱い: %+v %v", res, err)
	}
	if fileSHA(t, e.dbPath) != before {
		t.Error("置く前の DB に戻っていません")
	}
	if _, err := os.Stat(filepath.Join(e.attachDir, "after.txt")); err != nil {
		t.Error("置く前の添付ファイルに戻っていません")
	}
	if left := asideLeft(t, e.dataDir, filepath.Dir(e.dbPath)); len(left) > 0 {
		t.Errorf("戻したのに、残した名前が残っています: %v", left)
	}
	if backup.HasPendingRestoreAt(e.dataDir) || backup.HasAppliedRestore(e.dataDir) {
		t.Error("戻したあとも、復元の準備・記録が残っています（起動のたびにやり直してしまう）")
	}
	if _, err := os.Stat(filepath.Join(e.dataDir, "restore-journal.json")); err == nil {
		t.Error("手順の記録が残っています")
	}
}

// いまの DB の名前を変えられない（ほかのプログラムが開いている）ときは、元の DB と WAL に触らずに、復元をやめること
// （置く前にある WAL は元の DB のもの。消すと書き戻していない取引が失われる）。
func TestApplyKeepsOriginalWALWhenDBIsBusy(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("開いているファイルの名前を変えられないのは Windows だけ")
	}
	e := prepareRestoreAfterChange(t)
	before := fileSHA(t, e.dbPath)
	wal := e.dbPath + "-wal"
	if err := os.WriteFile(wal, []byte("書き戻していない取引"), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(e.dbPath) // ほかのプログラムが開いている
	if err != nil {
		t.Fatal(err)
	}
	res, err := backup.ApplyPendingRestoreDirs(e.dataDir, e.dbPath, e.dirs())
	_ = f.Close()
	if err != nil || res == nil || res.OK || !res.RolledBack {
		t.Fatalf("名前を変えられないときの扱い: %+v %v", res, err)
	}
	if b, err := os.ReadFile(wal); err != nil || string(b) != "書き戻していない取引" {
		t.Fatalf("元の DB の WAL を消しました: %q %v", b, err)
	}
	if fileSHA(t, e.dbPath) != before {
		t.Error("元の DB が変わりました")
	}
	if left := asideLeft(t, e.dataDir, filepath.Dir(e.dbPath)); len(left) > 0 {
		t.Errorf("残した名前が残っています: %v", left)
	}
}

// 前の起動が適用の途中で止まっていたら（停電など）、置く前のデータに戻すこと。途中の復元はやり直さない
// （作業領域の中身は、置くときに動かしてあり、全部はそろっていないため。もう一度準備してもらう）。
func TestApplyRecoversFromInterruptedApply(t *testing.T) {
	e := prepareRestoreAfterChange(t)
	before := fileSHA(t, e.dbPath)
	aside := e.dbPath + ".replaced-20260101-000000"
	if err := os.Rename(e.dbPath, aside); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(e.dbPath, []byte("置く途中のもの"), 0o600); err != nil {
		t.Fatal(err)
	}
	journal := map[string]any{
		"version": 1, "state": "applying", "stamp": "20260101-000000",
		"items": []map[string]any{{
			"label": "データベース", "live": e.dbPath,
			"src":   filepath.Join(e.dataDir, "restore-pending", "database", "gyomu.db"),
			"aside": aside, "moved": true, "placed": false,
		}},
	}
	raw, _ := json.Marshal(journal)
	if err := os.WriteFile(filepath.Join(e.dataDir, "restore-journal.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}

	res, err := backup.ApplyPendingRestoreDirs(e.dataDir, e.dbPath, e.dirs())
	if err != nil || res == nil || res.OK || !res.RolledBack || len(res.Problems) == 0 {
		t.Fatalf("途中で止まったあとの起動: %+v %v", res, err)
	}
	if fileSHA(t, e.dbPath) != before {
		t.Error("置く前の DB に戻っていません（置く途中のものが残っています）")
	}
	if _, err := os.Stat(aside); err == nil {
		t.Error("前の起動の残り（残した名前）がそのままです")
	}
	if backup.HasPendingRestoreAt(e.dataDir) || backup.HasAppliedRestore(e.dataDir) {
		t.Error("途中の復元の準備・記録が残っています（起動のたびにやり直してしまう）")
	}
	if _, err := os.Stat(filepath.Join(e.dataDir, "restore-journal.json")); err == nil {
		t.Error("手順の記録が残っています")
	}
	db := openMigrated(t, e.dbPath)
	defer func() { _ = db.Close() }()
	if setting(t, db, "test.after") != "x" {
		t.Error("復元の前のデータに戻っていません")
	}
}

// 復元したデータで起動できなかったら（DB の移行の失敗など）、復元の前のデータに戻せること。
func TestRollbackAppliedRestoreRestoresPreviousData(t *testing.T) {
	e := prepareRestoreAfterChange(t)
	res, err := backup.ApplyPendingRestoreDirs(e.dataDir, e.dbPath, e.dirs())
	if err != nil || !res.OK {
		t.Fatalf("適用: %+v %v", res, err)
	}
	// 復元したデータを開いたときの WAL が残っている（起動の途中で失敗した）
	if err := os.WriteFile(e.dbPath+"-wal", []byte("復元したデータの WAL"), 0o600); err != nil {
		t.Fatal(err)
	}
	rb, err := backup.RollbackAppliedRestore(e.dataDir, "DB の移行に失敗しました（試験）")
	if err != nil || rb == nil || rb.OK || !rb.RolledBack || !strings.Contains(strings.Join(rb.Problems, " "), "移行") {
		t.Fatalf("戻し: %+v %v", rb, err)
	}
	if _, err := os.Stat(e.dbPath + "-wal"); err == nil {
		t.Error("復元したデータの WAL を片付けていません（元の DB に当ててしまう）")
	}
	if _, err := os.Stat(filepath.Join(e.attachDir, "after.txt")); err != nil {
		t.Error("置く前の添付ファイルに戻っていません")
	}
	if left := asideLeft(t, e.dataDir, filepath.Dir(e.dbPath)); len(left) > 0 {
		t.Errorf("戻したのに、残した名前が残っています: %v", left)
	}
	if backup.HasAppliedRestore(e.dataDir) {
		t.Error("戻したあとも記録が残っています")
	}
	db := openMigrated(t, e.dbPath)
	defer func() { _ = db.Close() }()
	if setting(t, db, "test.after") != "x" {
		t.Error("復元の前のデータに戻っていません")
	}
}
