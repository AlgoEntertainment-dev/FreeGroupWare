package backup_test

// 世代の暗号化と真正性: 塊の名前は鍵つき（中身の SHA-256 を出さない）・置き場のどのファイルにも平文が無い・
// 違うパスフレーズ・暗号文の書き換え・署名の書き換え・パスフレーズを決め直したあと・別の PC（鍵も記録も無い）。

import (
	"bytes"
	"context"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gyomu/app/internal/backup"
)

func TestStoreEncryptedGenerationHidesContentAndDetectsTampering(t *testing.T) {
	ctx := context.Background()
	s := newStoreEnv(t)
	mgr := s.mgr()
	pass := testPassphrase(t)
	if _, err := mgr.SetProtection(true, pass); err != nil {
		t.Fatal(err)
	}
	marker := "秘密の見積の中身-" + testPassphrase(t)
	secret := []byte(strings.Repeat(marker, 300))
	s.write(s.attachDir, "2026/09/secret.txt", string(secret))
	s.exec(`INSERT INTO app_setting (key, value, updated_at) VALUES ('test.secret', ?, '2026-09-01T13:00:00Z')`, marker)
	g := mustCreate(t, mgr, "暗号化")
	if !g.Encrypted || g.Authenticity != backup.AuthVerified {
		t.Fatalf("暗号化した世代: %+v", g)
	}
	// 塊の名前は鍵つき。置き場のどのファイルにも、平文と、中身の SHA-256 が無い
	plain := []string{shaOf(secret), shaOf([]byte("添付ファイルの中身")), shaOf([]byte("%PDF 第 1 版"))}
	files := 0
	_ = filepath.WalkDir(filepath.Join(s.backupDir, backup.StoreDirName), func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		files++
		raw, _ := os.ReadFile(p)
		if bytes.Contains(raw, []byte(marker)) || bytes.Contains(raw, []byte("見積の中身")) {
			t.Errorf("平文が入っています: %s", p)
		}
		for _, sum := range plain {
			if d.Name() == sum || bytes.Contains(raw, []byte(sum)) {
				t.Errorf("中身の SHA-256 が名前か中身に出ています: %s", p)
			}
		}
		return nil
	})
	if files < 6 {
		t.Fatalf("置き場のファイルが少なすぎます: %d", files)
	}
	if res := mustVerify(t, mgr, g.Name); res.Authenticity != backup.AuthVerified || !res.Encrypted {
		t.Errorf("確かめ（保存したパスフレーズ）: %+v", res)
	}
	if tr, err := mgr.TestRestore(ctx, g.Name, ""); err != nil || !tr.OK {
		t.Fatalf("試しの復元: %+v %v", tr, err)
	}
	if _, err := mgr.Verify(ctx, g.Name, "wrong-passphrase-1"); kindOf(err) != backup.KindPassphrase {
		t.Errorf("違うパスフレーズ: %v", err)
	}

	// 暗号文を 1 バイト変えると見つけ、復元を始めない
	var target string
	var size int64
	for _, p := range blobFiles(t, s.backupDir) {
		if st, err := os.Stat(p); err == nil && st.Size() > size {
			target, size = p, st.Size()
		}
	}
	flipByte(t, target, size/2)
	if _, err := mgr.PrepareRestore(ctx, g.Name, backup.RestoreOptions{}); kindOf(err) != backup.KindBroken {
		t.Fatalf("暗号文の書き換えを見つけません: %v", err)
	}
	if mgr.HasPendingRestore() {
		t.Fatal("復元の準備が残っています")
	}

	// 署名を書き換えると「書き換えられている」とし、戻さない
	s.nextDay()
	g2 := mustCreate(t, mgr, "2")
	sigPath := filepath.Join(genDir(s.backupDir, g2.Name), "manifest.sig")
	orig, err := os.ReadFile(sigPath)
	if err != nil {
		t.Fatal(err)
	}
	var sig map[string]any
	if err := json.Unmarshal(orig, &sig); err != nil {
		t.Fatal(err)
	}
	sig["mac"] = strings.Repeat("0", 64)
	forged, _ := json.Marshal(sig)
	if err := os.WriteFile(sigPath, forged, 0o600); err != nil {
		t.Fatal(err)
	}
	if res, err := mgr.Verify(ctx, g2.Name, ""); err != nil || res.OK || res.Authenticity != backup.AuthTampered {
		t.Fatalf("署名の書き換え: %+v %v", res, err)
	}
	if _, err := mgr.PrepareRestore(ctx, g2.Name, backup.RestoreOptions{}); kindOf(err) != backup.KindBroken {
		t.Errorf("署名の合わない世代から復元を始めました: %v", err)
	}
	if err := os.WriteFile(sigPath, orig, 0o600); err != nil {
		t.Fatal(err)
	}
	mustVerify(t, mgr, g2.Name)

	// パスフレーズを決め直すと、新しい鍵の世代で、すべての中身を置き直す（前の世代は、前のパスフレーズで開ける）
	newPass := testPassphrase(t)
	if _, err := mgr.SetProtection(true, newPass); err != nil {
		t.Fatal(err)
	}
	s.nextDay()
	before := len(blobFiles(t, s.backupDir))
	g3 := mustCreate(t, mgr, "3")
	if after := len(blobFiles(t, s.backupDir)); after < before+4 || g3.StoredBytes <= g2.StoredBytes {
		t.Errorf("新しい鍵の世代で置き直していません: 塊 %d → %d・増えた %d（前 %d）", before, after, g3.StoredBytes, g2.StoredBytes)
	}
	mustVerify(t, mgr, g3.Name)
	if _, err := mgr.Verify(ctx, g2.Name, ""); kindOf(err) != backup.KindPassphrase {
		t.Errorf("前の鍵の世代を、新しいパスフレーズで開きました: %v", err)
	}
	if res, err := mgr.Verify(ctx, g2.Name, pass); err != nil || !res.OK {
		t.Errorf("前の鍵の世代を、前のパスフレーズで開けません: %+v %v", res, err)
	}
}

// 別の PC（この PC の鍵も記録も無い）では、暗号化した世代は「パスフレーズの暗号で守られている」。はじめての起動から始められる。
func TestStoreEncryptedGenerationOnAnotherPC(t *testing.T) {
	ctx := context.Background()
	s := newStoreEnv(t)
	mgr := s.mgr()
	pass := testPassphrase(t)
	if _, err := mgr.SetProtection(true, pass); err != nil {
		t.Fatal(err)
	}
	s.write(s.mailDir, "202609/m.pdf", "%PDF 社内メールの添付")
	g := mustCreate(t, mgr, "元の PC")
	want := hashTree(t, s.attachDir)
	if err := os.Remove(backup.ProtectionPath(s.dataDir)); err != nil {
		t.Fatal(err)
	}
	s.exec(`DELETE FROM backup_archive`)
	res, err := mgr.Verify(ctx, g.Name, pass)
	if err != nil || !res.OK || res.Authenticity != backup.AuthPassphrase || !res.OtherPlace {
		t.Fatalf("別の PC での確かめ: %+v %v", res, err)
	}
	if _, err := mgr.Verify(ctx, g.Name, ""); kindOf(err) != backup.KindPassphrase {
		t.Errorf("パスフレーズ無し: %v", err)
	}
	path := filepath.Join(s.backupDir, g.Name)
	newRoot := filepath.Join(t.TempDir(), "新しい PC")
	if _, err := backup.InspectFile(ctx, path, "", newRoot); kindOf(err) != backup.KindPassphrase {
		t.Errorf("はじめての起動（パスフレーズ無し）: %v", err)
	}
	vr, err := backup.InspectFile(ctx, path, pass, newRoot)
	if err != nil || !vr.OK || vr.Authenticity != backup.AuthPassphrase {
		t.Fatalf("はじめての起動での確かめ: %+v %v", vr, err)
	}
	if _, err := backup.PrepareStartFromBackup(ctx, backup.StartOptions{ArchivePath: path, Passphrase: pass, DataDir: newRoot}); err != nil {
		t.Fatalf("バックアップから始める: %v", err)
	}
	dirs := backup.RestoreDirs{Attachments: filepath.Join(newRoot, "attachments"), SharedDocuments: filepath.Join(newRoot, "shared-documents"),
		MailAttachments: filepath.Join(newRoot, "mail-attachments")}
	rr, err := backup.ApplyPendingRestoreDirs(newRoot, filepath.Join(newRoot, "database", "gyomu.db"), dirs)
	if err != nil || rr == nil || !rr.OK || !rr.OtherPlace || !rr.StartFromBackup {
		t.Fatalf("新しい PC への適用: %+v %v", rr, err)
	}
	if got := hashTree(t, dirs.Attachments); !sameMap(got, want) {
		t.Errorf("添付ファイルの SHA-256: %v / %v", got, want)
	}
	if got := hashTree(t, dirs.MailAttachments); len(got) != 1 {
		t.Errorf("社内メールの添付: %v", got)
	}
}
