package backup_test

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gyomu/app/internal/backup"
	"gyomu/app/internal/testfixture"
)

// 社内メールの添付（mail-attachments）も書庫に入れて SHA-256 を記録し、確かめ・試しの復元で照らし、復元で書庫のときの状態に戻す
// 。書庫の中の添付が書き換えられていれば見つける。
func TestBackupIncludesMailAttachmentsWithSHA256(t *testing.T) {
	ctx := context.Background()
	db := testfixture.NewDB(t)
	testfixture.Company(t, db, "テスト株式会社")
	dataDir := t.TempDir()
	attachDir := filepath.Join(dataDir, "data", "attachments")
	mailDir := filepath.Join(dataDir, "data", "mail-attachments")
	backupDir := filepath.Join(dataDir, "backups")
	for _, d := range []string{attachDir, backupDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	files := map[string]string{
		"202609/0123456789abcdef0123456789abcdef.pdf": "%PDF 社内メールの添付 1",
		"202609/fedcba9876543210fedcba9876543210.txt": "社内メールの添付 2",
	}
	write := func(rel, body string) {
		t.Helper()
		p := filepath.Join(mailDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for rel, body := range files {
		write(rel, body)
	}

	// 前の形式の書庫（書庫の中の添付を書き換えて見つける試験のため。世代の置き場は store_roundtrip_test.go で確かめる）
	mgr := backup.NewManager(backup.Options{
		DB: db, DataDir: dataDir, DatabasePath: db.Path(), AttachmentDir: attachDir, MailAttachmentDir: mailDir,
		BackupDir: backupDir, AppVersion: "test", KeepGens: 3, Format: backup.FormatArchive,
	})
	archive, err := mgr.Create(ctx, backup.CreateOptions{Note: "社内メールの添付の試験"})
	if err != nil {
		t.Fatal(err)
	}
	res, err := mgr.Verify(ctx, archive.Name, "")
	if err != nil || !res.OK {
		t.Fatalf("書庫の確認: %+v %v", res, err)
	}
	mf := res.Manifest
	if !mf.MailIncluded || mf.MailAttachmentCount != 2 || len(mf.MailAttachments) != 2 {
		t.Fatalf("書庫の社内メールの添付: %+v", mf)
	}
	for rel, body := range files {
		sum := sha256.Sum256([]byte(body))
		if mf.MailAttachments[rel] != hex.EncodeToString(sum[:]) {
			t.Errorf("記録した SHA-256 が中身と違います: %s", rel)
		}
	}

	// 試しの復元: 展開して、社内メールの添付の SHA-256 と数を照らす
	tr, err := mgr.TestRestore(ctx, archive.Name, "")
	if err != nil || !tr.OK || tr.MailAttachments != 2 {
		t.Fatalf("試しの復元: %+v %v", tr, err)
	}
	if !strings.Contains(strings.Join(tr.Steps, " "), "社内メールの添付 2 件") {
		t.Errorf("試しの復元の手順に、社内メールの添付がありません: %v", tr.Steps)
	}

	// 書庫の中の社内メールの添付を書き換えたもの（内容の記録と署名はそのまま）は、確かめで見つける
	tampered := filepath.Join(backupDir, "backup-20990101-000000.zip")
	rewriteEntry(t, filepath.Join(backupDir, archive.Name), tampered, "mail-attachments/202609/fedcba9876543210fedcba9876543210.txt", "書き換えた中身")
	bad, err := mgr.Verify(ctx, filepath.Base(tampered), "")
	if err != nil {
		t.Fatal(err)
	}
	if bad.OK || !strings.Contains(strings.Join(bad.Problems, " "), "社内メールの添付 1 件が記録（SHA-256）と一致しません") {
		t.Errorf("書き換えた社内メールの添付を見つけられません: %+v", bad.Problems)
	}
	if tr2, err := mgr.TestRestore(ctx, filepath.Base(tampered), ""); err != nil || tr2.OK {
		t.Errorf("書き換えた書庫の試しの復元が通りました: %+v %v", tr2, err)
	}

	// 書庫を作ったあとに、添付が消えた・足された → 復元で書庫のときの状態に戻す（入れ替える前のものは退避）
	if err := os.Remove(filepath.Join(mailDir, "202609", "0123456789abcdef0123456789abcdef.pdf")); err != nil {
		t.Fatal(err)
	}
	write("202609/11111111111111111111111111111111.pdf", "%PDF あとから足した添付")
	if _, err := mgr.PrepareRestore(ctx, archive.Name, backup.RestoreOptions{}); err != nil {
		t.Fatalf("復元の準備: %v", err)
	}
	_ = db.Close()
	rr, err := backup.ApplyPendingRestoreDirs(dataDir, db.Path(), backup.RestoreDirs{Attachments: attachDir, MailAttachments: mailDir})
	if err != nil || rr == nil || !rr.OK {
		t.Fatalf("復元の適用: %+v %v", rr, err)
	}
	got, err := os.ReadFile(filepath.Join(mailDir, "202609", "0123456789abcdef0123456789abcdef.pdf"))
	if err != nil || string(got) != files["202609/0123456789abcdef0123456789abcdef.pdf"] {
		t.Errorf("消えた添付が戻っていません: %q %v", got, err)
	}
	if _, err := os.Stat(filepath.Join(mailDir, "202609", "11111111111111111111111111111111.pdf")); err == nil {
		t.Error("書庫のあとに足した添付が、戻したあとの置き場に残っています（退避の場所へ移すはず）")
	}
	if matches, _ := filepath.Glob(mailDir + ".replaced-*"); len(matches) != 1 {
		t.Errorf("入れ替える前の社内メールの添付の退避: %v", matches)
	}
}

// rewriteEntry は、書庫 src の name の中身だけを body に変えた書庫を dst に作る（ほかはそのまま写す）。
func rewriteEntry(t *testing.T, src, dst, name, body string) {
	t.Helper()
	zr, err := zip.OpenReader(src)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = zr.Close() }()
	out, err := os.Create(dst)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(out)
	found := false
	for _, f := range zr.File {
		w, err := zw.CreateHeader(&zip.FileHeader{Name: f.Name, Method: zip.Deflate})
		if err != nil {
			t.Fatal(err)
		}
		if f.Name == name {
			found = true
			if _, err := io.WriteString(w, body); err != nil {
				t.Fatal(err)
			}
			continue
		}
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.Copy(w, rc); err != nil {
			t.Fatal(err)
		}
		_ = rc.Close()
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := out.Close(); err != nil {
		t.Fatal(err)
	}
	if !found {
		t.Fatalf("書庫に %s がありません", name)
	}
}
