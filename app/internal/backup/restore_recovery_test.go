package backup_test

// 復元の適用・戻しが途中で止まったあとの起動: 戻すかどうかは記録の印ではなく、いまのファイルの有無で決め、
// 何度くり返しても、戻し終えた元のデータを消さないこと。

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"gyomu/app/internal/backup"
)

func writeJournalFile(t *testing.T, dataDir string, j map[string]any) {
	t.Helper()
	raw, err := json.Marshal(j)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataDir, "restore-journal.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func readJournalFile(t *testing.T, dataDir string) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dataDir, "restore-journal.json"))
	if err != nil {
		t.Fatal(err)
	}
	var j map[string]any
	if err := json.Unmarshal(raw, &j); err != nil {
		t.Fatal(err)
	}
	return j
}

func noJournalNorPending(t *testing.T, dataDir string) {
	t.Helper()
	if _, err := os.Stat(filepath.Join(dataDir, "restore-journal.json")); err == nil {
		t.Error("手順の記録が残っています")
	}
	if _, err := os.Stat(filepath.Join(dataDir, "restore-pending")); err == nil {
		t.Error("途中の復元の作業領域が残っています（次の起動でもう一度置いてしまう）")
	}
}

// 1 回目の戻しで DB と添付は元に戻したが、共有資料だけ元の名前に戻せずに止まった。起動し直しても、
// 戻し終えた元の DB・添付を消さずに、共有資料だけを戻すこと（前は、戻し終えたものを「置いたもの」とみなして消していた）。
func TestRecoverDoesNotDeleteAlreadyRestoredData(t *testing.T) {
	e := prepareRestoreAfterChange(t)
	stamp := "20260101-000000"
	sharedAside := e.sharedDir + ".replaced-" + stamp
	if err := os.Rename(e.sharedDir, sharedAside); err != nil {
		t.Fatal(err)
	}
	e.write(e.sharedDir, "placed.pdf", "置いたもの")
	pending := filepath.Join(e.dataDir, "restore-pending")
	writeJournalFile(t, e.dataDir, map[string]any{
		"version": 1, "state": "rolling_back", "stamp": stamp, "archive": "backup-test.zip",
		"items": []map[string]any{
			{"label": "データベース", "live": e.dbPath, "src": filepath.Join(pending, "database", "gyomu.db"),
				"aside": e.dbPath + ".replaced-" + stamp, "moved": true, "placed": true, "main": true},
			{"label": "添付ファイル", "live": e.attachDir, "src": filepath.Join(pending, "attachments"),
				"aside": e.attachDir + ".replaced-" + stamp, "moved": true, "placed": true},
			{"label": "共有資料", "live": e.sharedDir, "src": filepath.Join(pending, "shared-documents"),
				"aside": sharedAside, "moved": true, "placed": true},
		},
	})
	before := fileSHA(t, e.dbPath)

	res, err := backup.ApplyPendingRestoreDirs(e.dataDir, e.dbPath, e.dirs())
	if err != nil || res == nil || res.OK || !res.RolledBack || res.Archive != "backup-test.zip" {
		t.Fatalf("起動し直したときの戻し: %+v %v", res, err)
	}
	if fileSHA(t, e.dbPath) != before {
		t.Error("戻し終えた元の DB を消しました")
	}
	if _, err := os.Stat(filepath.Join(e.attachDir, "after.txt")); err != nil {
		t.Error("戻し終えた元の添付ファイルを消しました")
	}
	if _, err := os.Stat(filepath.Join(e.sharedDir, "202609", "doc-v1.pdf")); err != nil {
		t.Error("共有資料を元に戻していません")
	}
	if _, err := os.Stat(filepath.Join(e.sharedDir, "placed.pdf")); err == nil {
		t.Error("置いたもの（復元の途中のもの）が残っています")
	}
	if left := asideLeft(t, e.dataDir, filepath.Dir(e.dbPath)); len(left) > 0 {
		t.Errorf("残した名前が残っています: %v", left)
	}
	noJournalNorPending(t, e.dataDir)
	// もう一度起動しても、何もしない
	if again, err := backup.ApplyPendingRestoreDirs(e.dataDir, e.dbPath, e.dirs()); err != nil || again != nil {
		t.Errorf("3 回目の起動: %+v %v", again, err)
	}
	if fileSHA(t, e.dbPath) != before {
		t.Error("3 回目の起動で DB が変わりました")
	}
}

// 名前を変えて残したあと、記録（moved）を書く前に止まっても、残した名前から元に戻すこと（前は印を見て戻さず、元の DB を取り残した）。
func TestRecoverUsesFilesNotFlags(t *testing.T) {
	e := prepareRestoreAfterChange(t)
	before := fileSHA(t, e.dbPath)
	stamp := "20260101-000000"
	aside := e.dbPath + ".replaced-" + stamp
	if err := os.Rename(e.dbPath, aside); err != nil {
		t.Fatal(err)
	}
	writeJournalFile(t, e.dataDir, map[string]any{
		"version": 1, "state": "applying", "stamp": stamp,
		"items": []map[string]any{{"label": "データベース", "live": e.dbPath,
			"src": filepath.Join(e.dataDir, "restore-pending", "database", "gyomu.db"), "aside": aside, "moved": false, "placed": false, "main": true}},
	})
	res, err := backup.ApplyPendingRestoreDirs(e.dataDir, e.dbPath, e.dirs())
	if err != nil || res == nil || !res.RolledBack {
		t.Fatalf("起動し直したときの戻し: %+v %v", res, err)
	}
	if fileSHA(t, e.dbPath) != before {
		t.Error("残した名前の元の DB に戻していません")
	}
	if _, err := os.Stat(aside); err == nil {
		t.Error("残した名前が残っています")
	}
	noJournalNorPending(t, e.dataDir)
}

// 新しい PC の「バックアップから始める」で、DB を置いた直後、記録（placed）を書く前に止まったら、置いた DB を片付けて取りやめること
// （前は置いた DB を残し、添付ファイル・共有資料の無い DB のまま「復元の前のまま」と言って起動していた）。
func TestRecoverStartFromBackupRemovesPlacedDatabase(t *testing.T) {
	dataDir := t.TempDir()
	dbPath := filepath.Join(dataDir, "database", "gyomu.db")
	attach := filepath.Join(dataDir, "attachments")
	pending := filepath.Join(dataDir, "restore-pending")
	for p, body := range map[string]string{dbPath: "置いた DB", filepath.Join(pending, "attachments", "a.txt"): "まだ置いていない添付"} {
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeJournalFile(t, dataDir, map[string]any{
		"version": 1, "state": "applying", "stamp": "20260101-000000", "archive": "backup-x.zip", "start_from_backup": true,
		"items": []map[string]any{
			{"label": "データベース", "live": dbPath, "src": filepath.Join(pending, "database", "gyomu.db"), "moved": false, "placed": false, "main": true},
			{"label": "データベースの WAL", "live": dbPath + "-wal", "transient": true},
			{"label": "添付ファイル", "live": attach, "src": filepath.Join(pending, "attachments"), "empty_dir": true, "moved": false},
		},
	})
	res, err := backup.ApplyPendingRestoreDirs(dataDir, dbPath, backup.RestoreDirs{Attachments: attach})
	if err != nil || res == nil || res.OK || !res.RolledBack || !res.StartFromBackup || res.Archive != "backup-x.zip" {
		t.Fatalf("起動し直したときの戻し: %+v %v", res, err)
	}
	if _, err := os.Stat(dbPath); err == nil {
		t.Error("置いた DB が残っています（添付の無い DB で起動してしまう）")
	}
	if st, err := os.Stat(attach); err != nil || !st.IsDir() {
		t.Errorf("元の空のフォルダがありません: %v", err)
	}
	noJournalNorPending(t, dataDir)
}

// 復元したデータで起動できず、戻している途中で止まっても、次の起動で続きから戻すこと
// （前は「適用済み」の記録のまま、戻しかけのデータで開いていた）。
func TestRecoverResumesRollbackOfAppliedRestore(t *testing.T) {
	e := prepareRestoreAfterChange(t)
	applied, err := backup.ApplyPendingRestoreDirs(e.dataDir, e.dbPath, e.dirs())
	if err != nil || applied == nil || !applied.OK {
		t.Fatalf("適用: %+v %v", applied, err)
	}
	// 戻している途中で止まった: 記録は「戻している途中」、添付だけ元に戻し終えた
	j := readJournalFile(t, e.dataDir)
	j["state"] = "rolling_back"
	writeJournalFile(t, e.dataDir, j)
	if err := os.RemoveAll(e.attachDir); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(e.attachDir+applied.AsideSuffix, e.attachDir); err != nil {
		t.Fatal(err)
	}

	res, err := backup.ApplyPendingRestoreDirs(e.dataDir, e.dbPath, e.dirs())
	if err != nil || res == nil || res.OK || !res.RolledBack || res.Archive != applied.Archive {
		t.Fatalf("起動し直したときの戻し: %+v %v", res, err)
	}
	if _, err := os.Stat(filepath.Join(e.attachDir, "after.txt")); err != nil {
		t.Error("戻し終えた元の添付ファイルを消しました")
	}
	if left := asideLeft(t, e.dataDir, filepath.Dir(e.dbPath)); len(left) > 0 {
		t.Errorf("残した名前が残っています: %v", left)
	}
	noJournalNorPending(t, e.dataDir)
	db := openMigrated(t, e.dbPath)
	defer func() { _ = db.Close() }()
	if setting(t, db, "test.after") != "x" {
		t.Error("復元の前の DB に戻っていません")
	}
}

// 置いたあとに作業領域を片付けられなくても（ほかのプログラムが中のファイルを開いている）、同じ復元を次の起動でもう一度置かないこと
// （印は、置く前に消す。前は印が残り、次の起動で古いバックアップをもう一度置いて、そのあとに入れたデータを失うおそれがあった）。
func TestPendingMarkIsGoneEvenIfWorkAreaStays(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("開いているファイルを消せないのは Windows だけ")
	}
	e := prepareRestoreAfterChange(t)
	busy := filepath.Join(e.dataDir, "restore-pending", "extras", "busy.txt")
	e.write(filepath.Dir(busy), filepath.Base(busy), "開いているファイル")
	f, err := os.Open(busy)
	if err != nil {
		t.Fatal(err)
	}
	res, err := backup.ApplyPendingRestoreDirs(e.dataDir, e.dbPath, e.dirs())
	_ = f.Close()
	if err != nil || res == nil || !res.OK {
		t.Fatalf("適用: %+v %v", res, err)
	}
	if backup.HasPendingRestoreAt(e.dataDir) {
		t.Fatal("置いたのに、復元の準備の印が残っています")
	}
	if err := backup.FinishAppliedRestore(e.dataDir); err != nil {
		t.Fatal(err)
	}
	// 次の起動: 同じ復元をもう一度置かない
	before := fileSHA(t, e.dbPath)
	if again, err := backup.ApplyPendingRestoreDirs(e.dataDir, e.dbPath, e.dirs()); err != nil || again != nil {
		t.Fatalf("次の起動で、もう一度置きました: %+v %v", again, err)
	}
	if fileSHA(t, e.dbPath) != before {
		t.Error("次の起動で DB が変わりました")
	}
}

// 業務データの場所が同じでも、この PC の鍵ではない署名のバックアップから戻したら、別の PC から戻したものとして扱うこと
// （元の PC 固有の保存先の決めを既定に戻し、パスフレーズの決め直し・クラウド連携の有効化を案内するため）。
func TestSamePathOtherPCIsDetectedBySignature(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	mgr := e.manager()
	a, err := mgr.Create(ctx, backup.CreateOptions{Note: "元の PC"})
	if err != nil {
		t.Fatal(err)
	}
	// 別の PC（同じ場所に入れ直した PC）の代わり: この PC の鍵が無く、このバックアップの記録も無い
	if err := os.Remove(backup.ProtectionPath(e.dataDir)); err != nil {
		t.Fatal(err)
	}
	e.exec(`DELETE FROM backup_archive`)
	v, err := mgr.Verify(ctx, a.Name, "")
	if err != nil || !v.OtherPlace || v.Authenticity != backup.AuthUnverifiable {
		t.Fatalf("確かめの結果: other_place=%v authenticity=%s %v", v != nil && v.OtherPlace, authOf(v), err)
	}
	if _, err := mgr.PrepareRestore(ctx, a.Name, backup.RestoreOptions{AcceptUnverified: true}); err != nil {
		t.Fatal(err)
	}
	e.closeDB()
	res, err := backup.ApplyPendingRestoreDirs(e.dataDir, e.dbPath, e.dirs())
	if err != nil || res == nil || !res.OK || !res.OtherPlace {
		t.Fatalf("別の PC から戻したと分かりません: %+v %v", res, err)
	}
}

func authOf(v *backup.VerifyResult) string {
	if v == nil {
		return ""
	}
	return v.Authenticity
}
