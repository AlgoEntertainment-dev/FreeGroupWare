package backup_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"gyomu/app/internal/backup"
	"gyomu/app/internal/testfixture"
)

// 共有資料（すべての版のファイル）も書庫に入れて SHA-256 を記録し、復元の前に確かめ、復元で書庫のときの状態に戻す。
// 受け取りの途中の一時ファイル（.incoming）は入れない。
func TestBackupIncludesSharedDocumentsAndRestoresThem(t *testing.T) {
	ctx := context.Background()
	db := testfixture.NewDB(t)
	testfixture.Company(t, db, "テスト株式会社")
	dataDir := t.TempDir()
	attachDir := filepath.Join(dataDir, "data", "attachments")
	sharedDir := filepath.Join(dataDir, "data", "shared-documents")
	backupDir := filepath.Join(dataDir, "backups")
	write := func(rel, body string) {
		t.Helper()
		p := filepath.Join(sharedDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, d := range []string{attachDir, backupDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	write("202609/aaaa.pdf", "%PDF 第 1 版")
	write("202609/bbbb.pdf", "%PDF 第 2 版")
	write(".incoming/cccc.part", "受け取りの途中")

	mgr := backup.NewManager(backup.Options{
		DB: db, DataDir: dataDir, DatabasePath: db.Path(), AttachmentDir: attachDir, SharedDocumentDir: sharedDir,
		BackupDir: backupDir, AppVersion: "test", KeepGens: 3,
	})
	archive, err := mgr.Create(ctx, backup.CreateOptions{Note: "共有資料の試験"})
	if err != nil {
		t.Fatal(err)
	}
	res, err := mgr.Verify(ctx, archive.Name, "")
	if err != nil || !res.OK {
		t.Fatalf("書庫の確認: %+v %v", res, err)
	}
	mf := res.Manifest
	if mf.SharedDocumentCount != 2 || mf.SharedDocuments["202609/aaaa.pdf"] == "" || mf.SharedDocuments["202609/bbbb.pdf"] == "" {
		t.Errorf("書庫の共有資料: %d 件 %v", mf.SharedDocumentCount, mf.SharedDocuments)
	}
	if _, has := mf.SharedDocuments[".incoming/cccc.part"]; has {
		t.Error("受け取りの途中の一時ファイルを書庫に入れました")
	}

	// 書庫を作ったあとに、ファイルが消えた・足された
	if err := os.Remove(filepath.Join(sharedDir, "202609", "aaaa.pdf")); err != nil {
		t.Fatal(err)
	}
	write("202609/dddd.pdf", "%PDF あとから足した版")
	if _, err := mgr.PrepareRestore(ctx, archive.Name, backup.RestoreOptions{}); err != nil {
		t.Fatalf("復元の準備: %v", err)
	}
	// 適用は DB を開く前に行う（開いたままの DB は名前を変えられない）
	_ = db.Close()
	rr, err := backup.ApplyPendingRestoreDirs(dataDir, db.Path(), backup.RestoreDirs{Attachments: attachDir, SharedDocuments: sharedDir})
	if err != nil || rr == nil || !rr.OK {
		t.Fatalf("復元の適用: %+v %v", rr, err)
	}
	got, err := os.ReadFile(filepath.Join(sharedDir, "202609", "aaaa.pdf"))
	if err != nil || string(got) != "%PDF 第 1 版" {
		t.Errorf("消えた版のファイルが戻っていません: %q %v", got, err)
	}
	if _, err := os.Stat(filepath.Join(sharedDir, "202609", "dddd.pdf")); err == nil {
		t.Error("書庫のあとに足したファイルが、戻したあとの置き場に残っています（退避の場所へ移すはず）")
	}
	// 入れ替える前の共有資料は、消さずに退避してある
	matches, _ := filepath.Glob(sharedDir + ".replaced-*")
	if len(matches) != 1 {
		t.Errorf("入れ替える前の共有資料の退避: %v", matches)
	}
}
