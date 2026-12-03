package backup_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gyomu/app/internal/backup"
	"gyomu/app/internal/store"
	"gyomu/app/internal/testfixture"
)

// testEnv は、本番と同じ並び（業務データの場所の中に database・attachments・shared-documents・backups）の作業場所。
type testEnv struct {
	t                                                *testing.T
	dataDir, dbPath, attachDir, sharedDir, backupDir string
	db                                               *store.DB
}

func newEnv(t *testing.T) *testEnv {
	t.Helper()
	dataDir := t.TempDir()
	e := &testEnv{
		t: t, dataDir: dataDir,
		dbPath:    filepath.Join(dataDir, "database", "gyomu.db"),
		attachDir: filepath.Join(dataDir, "attachments"),
		sharedDir: filepath.Join(dataDir, "shared-documents"),
		backupDir: filepath.Join(dataDir, "backups"),
	}
	for _, d := range []string{e.attachDir, e.sharedDir, e.backupDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	e.db = openMigrated(t, e.dbPath)
	t.Cleanup(e.closeDB)
	testfixture.Company(t, e.db, "テスト株式会社")
	e.write(e.attachDir, "2026/09/sample.txt", "添付ファイルの中身")
	e.write(e.sharedDir, "202609/doc-v1.pdf", "%PDF 第 1 版")
	return e
}

// options は、前の形式（1 つのファイルにまとめる書庫・形式 2）で作る設定。この設定を使う試験は、前の形式の書庫の作成・確かめ・
// 書き換えの検出・復元・世代数での片付けを確かめる（前の形式の書庫を、これからも確かめ・復元できることの試験）。
// 世代の置き場（いまの既定）の試験は、storeOptions を使う（store_test.go など）。
func (e *testEnv) options() backup.Options {
	return backup.Options{
		DB: e.db, DataDir: e.dataDir, DatabasePath: e.dbPath, AttachmentDir: e.attachDir,
		SharedDocumentDir: e.sharedDir, BackupDir: e.backupDir, AppVersion: "test", KeepGens: 3,
		Format: backup.FormatArchive,
	}
}

func (e *testEnv) manager(adjust ...func(*backup.Options)) *backup.Manager {
	o := e.options()
	for _, f := range adjust {
		f(&o)
	}
	return backup.NewManager(o)
}

func (e *testEnv) write(dir, rel, body string) {
	e.t.Helper()
	p := filepath.Join(dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		e.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		e.t.Fatal(err)
	}
}

func (e *testEnv) exec(query string, args ...any) {
	e.t.Helper()
	if _, err := e.db.Write().ExecContext(context.Background(), query, args...); err != nil {
		e.t.Fatal(err)
	}
}

// closeDB は DB を閉じる（復元の適用は、DB を開く前に行うため）。
func (e *testEnv) closeDB() {
	if e.db != nil {
		_ = e.db.Close()
		e.db = nil
	}
}

func (e *testEnv) dirs() backup.RestoreDirs {
	return backup.RestoreDirs{Attachments: e.attachDir, SharedDocuments: e.sharedDir}
}

// setting は app_setting の値（無ければ空）。
func setting(t *testing.T, db *store.DB, key string) string {
	t.Helper()
	var v string
	_ = db.Read().QueryRowContext(context.Background(), `SELECT value FROM app_setting WHERE key = ?`, key).Scan(&v)
	return v
}

func fileSHA(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// names は、フォルダの中の名前（無ければ空）。
func names(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		out = append(out, e.Name())
	}
	return out
}

// noWorkLeft は、作業領域（.work-*）と途中まで書いたファイル（.partial-）が残っていないことを確かめる。
func noWorkLeft(t *testing.T, dirs ...string) {
	t.Helper()
	for _, d := range dirs {
		for _, n := range names(t, d) {
			if strings.HasPrefix(n, ".work-") || strings.Contains(n, ".partial-") {
				t.Errorf("%s に作業の残り（%s）があります", d, n)
			}
		}
	}
}

func kindOf(err error) string {
	if be := backup.AsError(err); be != nil {
		return be.Kind
	}
	return ""
}

// testPassphrase は、試験のたびに作るパスフレーズ（リポジトリに置かない）。
func testPassphrase(t *testing.T) string {
	t.Helper()
	b := make([]byte, 12)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return "pp-" + hex.EncodeToString(b)
}

func copyFileT(t *testing.T, src, dst string) {
	t.Helper()
	b, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst, b, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestCreateAndVerify(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	mgr := e.manager()

	archive, err := mgr.Create(ctx, backup.CreateOptions{Note: "テスト"})
	if err != nil {
		t.Fatalf("バックアップを作成できません: %v", err)
	}
	if archive.SizeBytes == 0 || archive.State != backup.StateOK || !archive.Recorded || archive.Authenticity != backup.AuthVerified {
		t.Errorf("作ったバックアップの状態: %+v", archive)
	}
	if archive.Restorable {
		t.Error("試しの復元をする前に「復元できます」になっています")
	}
	if got := fileSHA(t, archive.Path); got != archive.SHA256 {
		t.Errorf("記録した SHA-256 と、保存先のファイルが違います: %s / %s", got, archive.SHA256)
	}

	res, err := mgr.Verify(ctx, archive.Name, "")
	if err != nil || !res.OK {
		t.Fatalf("確かめ: %+v %v", res, err)
	}
	mf := res.Manifest
	if mf.AttachmentCount != 1 || mf.SharedDocumentCount != 1 || mf.Counts["company"] != 1 || mf.SourceDataDir != e.dataDir {
		t.Errorf("内容の記録: 添付 %d・共有資料 %d・会社 %d・場所 %s", mf.AttachmentCount, mf.SharedDocumentCount, mf.Counts["company"], mf.SourceDataDir)
	}
	if res.Authenticity != backup.AuthVerified || res.Restorable || !strings.Contains(res.Message, "記録と一致") {
		t.Errorf("確かめの結果: %+v", res)
	}
	noWorkLeft(t, e.dataDir, e.backupDir)
}

// 壊れたバックアップを検出し、一覧でも壊れていると示すこと。
func TestVerifyDetectsCorruption(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	mgr := e.manager()

	archive, err := mgr.Create(ctx, backup.CreateOptions{Note: "テスト"})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(archive.Path)
	if err != nil {
		t.Fatal(err)
	}
	copy(raw[len(raw)/2:], []byte("BROKENBROKENBROKEN"))
	if err := os.WriteFile(archive.Path, raw, 0o600); err != nil {
		t.Fatal(err)
	}

	res, err := mgr.Verify(ctx, archive.Name, "")
	if err == nil && res.OK {
		t.Fatal("壊れたバックアップが「問題なし」と判定されました")
	}
	list, _ := mgr.List()
	if len(list) != 1 || list[0].State != backup.StateBroken || list[0].Restorable {
		t.Errorf("一覧で壊れていると示していません: %+v", list)
	}
}

// 暗号化して作成し、同じパスフレーズで検証できること。
func TestEncryptedBackup(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	mgr := e.manager()
	pass := testPassphrase(t)

	archive, err := mgr.Create(ctx, backup.CreateOptions{Note: "暗号化", Passphrase: pass})
	if err != nil {
		t.Fatalf("暗号化バックアップを作成できません: %v", err)
	}
	if !archive.Encrypted || !strings.HasSuffix(archive.Name, ".zip.enc") {
		t.Errorf("暗号化の印・名前: %+v", archive)
	}
	raw, err := os.ReadFile(archive.Path)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.HasPrefix(raw, []byte("PK")) {
		t.Error("暗号化されていません（zip のまま保存されています）")
	}
	// 平文の写し（zip・作業領域）を保存先に残さない
	for _, n := range names(t, e.backupDir) {
		if n != archive.Name {
			t.Errorf("保存先に %s があります", n)
		}
	}

	res, err := mgr.Verify(ctx, archive.Name, pass)
	if err != nil || !res.OK || res.Authenticity != backup.AuthVerified {
		t.Fatalf("暗号化バックアップを確かめられません: %+v %v", res, err)
	}
	if _, err := mgr.Verify(ctx, archive.Name, "wrong-passphrase"); kindOf(err) != backup.KindPassphrase {
		t.Errorf("誤ったパスフレーズの扱い: %v", err)
	}
	// 保存したパスフレーズが無ければ、パスフレーズを求める
	if _, err := mgr.Verify(ctx, archive.Name, ""); kindOf(err) != backup.KindPassphrase {
		t.Errorf("パスフレーズ無しの扱い: %v", err)
	}
	noWorkLeft(t, e.dataDir, e.backupDir)
}

// バックアップ → データ変更 → 復元 で、元の内容に戻ること（置く前のデータは名前を変えて残す）。
func TestRestoreRoundTrip(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	mgr := e.manager()

	archive, err := mgr.Create(ctx, backup.CreateOptions{Note: "復元テスト"})
	if err != nil {
		t.Fatal(err)
	}
	// バックアップ後にデータを変える
	e.write(e.attachDir, "after.txt", "あとから追加")
	e.exec(`INSERT INTO app_setting (key, value, updated_at) VALUES ('test.after', 'x', '2026-09-15T00:00:00Z')`)

	prepared, err := mgr.PrepareRestore(ctx, archive.Name, backup.RestoreOptions{})
	if err != nil {
		t.Fatalf("復元を準備できません: %v", err)
	}
	if prepared.SafetyBackup == "" || !mgr.HasPendingRestore() || prepared.Tested {
		t.Errorf("準備の結果: %+v", prepared)
	}
	if _, err := os.Stat(filepath.Join(e.backupDir, prepared.SafetyBackup)); err != nil {
		t.Errorf("退避したバックアップが見つかりません: %v", err)
	}

	// 適用する（本来は再起動時に DB を開く前に行う）
	e.closeDB()
	res, err := backup.ApplyPendingRestoreDirs(e.dataDir, e.dbPath, e.dirs())
	if err != nil || res == nil || !res.OK {
		t.Fatalf("復元の適用: %+v %v", res, err)
	}
	if _, err := os.Stat(filepath.Join(e.attachDir, "2026", "09", "sample.txt")); err != nil {
		t.Errorf("バックアップ時点の添付が復元されていません: %v", err)
	}
	if _, err := os.Stat(filepath.Join(e.attachDir, "after.txt")); err == nil {
		t.Error("バックアップ後に追加した添付が残っています（復元されていません）")
	}
	if _, err := os.Stat(filepath.Join(e.attachDir+res.AsideSuffix, "after.txt")); err != nil {
		t.Errorf("置く前の添付を残していません: %v", err)
	}
	if mgr.HasPendingRestore() || !backup.HasAppliedRestore(e.dataDir) {
		t.Error("適用のあとの状態が違います")
	}
	db2 := openMigrated(t, e.dbPath)
	t.Cleanup(func() { _ = db2.Close() })
	if v := setting(t, db2, "test.after"); v != "" {
		t.Error("バックアップの後に足した行が残っています")
	}
	// 起動できたら、手順の記録を片付ける（置く前のデータは、手作業で戻せるように残す）
	if err := backup.FinishAppliedRestore(e.dataDir); err != nil || backup.HasAppliedRestore(e.dataDir) {
		t.Errorf("手順の記録を片付けられません: %v", err)
	}
	if _, err := os.Stat(e.dbPath + res.AsideSuffix); err != nil {
		t.Errorf("置く前の DB を残していません: %v", err)
	}
}

// 壊れたバックアップからは復元を始めないこと。
func TestRestoreRefusesBrokenArchive(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	mgr := e.manager()

	archive, err := mgr.Create(ctx, backup.CreateOptions{Note: "テスト"})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(archive.Path, []byte("これは壊れたファイルです"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.PrepareRestore(ctx, archive.Name, backup.RestoreOptions{}); kindOf(err) != backup.KindBroken {
		t.Fatalf("壊れたバックアップの扱い: %v", err)
	}
	if mgr.HasPendingRestore() {
		t.Error("失敗したのに保留状態になっています")
	}
	if n := names(t, e.backupDir); len(n) != 1 {
		t.Errorf("復元をやめたのに、退避などを作りました: %v", n)
	}
}

// 世代管理: 保持数を超えた古いバックアップが消えること。
func TestRotation(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	mgr := e.manager() // KeepGens = 3

	for i := 0; i < 5; i++ {
		if _, err := mgr.Create(ctx, backup.CreateOptions{Note: "自動", Auto: true}); err != nil {
			t.Fatalf("%d 回目のバックアップに失敗しました: %v", i+1, err)
		}
	}
	list, err := mgr.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 3 {
		t.Errorf("世代管理が効いていません: %d 件残っています", len(list))
	}
}

// 復元前の退避は世代管理で消されないこと（最後の砦を守る）。
func TestSafetyBackupSurvivesRotation(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	mgr := e.manager()

	archive, err := mgr.Create(ctx, backup.CreateOptions{Note: "元"})
	if err != nil {
		t.Fatal(err)
	}
	prepared, err := mgr.PrepareRestore(ctx, archive.Name, backup.RestoreOptions{})
	if err != nil {
		t.Fatal(err)
	}
	_ = mgr.CancelPendingRestore()
	for i := 0; i < 5; i++ {
		if _, err := mgr.Create(ctx, backup.CreateOptions{Note: "自動"}); err != nil {
			t.Fatal(err)
		}
	}
	list, err := mgr.List()
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, a := range list {
		found = found || (a.Name == prepared.SafetyBackup && a.PreRestore)
	}
	if !found {
		t.Errorf("復元前の退避が世代管理で削除されました: %s", prepared.SafetyBackup)
	}
}

// 存在しない名前・不正な名前を拒否すること（パストラバーサル対策）。
func TestRejectsInvalidNames(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	mgr := e.manager()

	for _, name := range []string{
		"", "..", "../secret.zip", "sub/backup.zip", `..\secret.zip`,
		"backup.txt", "notfound.zip", "backup-1.zip.partial-abcd", "C:backup.zip",
	} {
		if _, err := mgr.Verify(ctx, name, ""); err == nil {
			t.Errorf("不正な名前が受け入れられました: %q", name)
		}
	}
}

// 暗号化と復号が往復すること（単体）。
func TestEncryptDecryptRoundTrip(t *testing.T) {
	original := bytes.Repeat([]byte("日本語のデータ 0123456789 "), 5000) // チャンク境界をまたぐ大きさ

	var encrypted bytes.Buffer
	if err := backup.Encrypt(&encrypted, bytes.NewReader(original), "pass-phrase"); err != nil {
		t.Fatalf("暗号化に失敗しました: %v", err)
	}
	if bytes.Contains(encrypted.Bytes(), []byte("日本語のデータ")) {
		t.Fatal("暗号文に平文が含まれています")
	}

	var decrypted bytes.Buffer
	if err := backup.Decrypt(&decrypted, bytes.NewReader(encrypted.Bytes()), "pass-phrase"); err != nil {
		t.Fatalf("復号に失敗しました: %v", err)
	}
	if !bytes.Equal(original, decrypted.Bytes()) {
		t.Error("復号した内容が元と一致しません")
	}

	var wrong bytes.Buffer
	if err := backup.Decrypt(&wrong, bytes.NewReader(encrypted.Bytes()), "wrong"); err == nil {
		t.Error("誤ったパスフレーズで復号できてしまいました")
	}
}

// 改竄された暗号文を検出すること（GCM の認証タグ）。
func TestDecryptDetectsTampering(t *testing.T) {
	var encrypted bytes.Buffer
	if err := backup.Encrypt(&encrypted, strings.NewReader("大切なデータ"), "pass-phrase"); err != nil {
		t.Fatal(err)
	}
	raw := encrypted.Bytes()
	if len(raw) > 40 {
		raw[len(raw)-10] ^= 0xff
	}
	var out bytes.Buffer
	if err := backup.Decrypt(&out, bytes.NewReader(raw), "pass-phrase"); err == nil {
		t.Error("改竄された暗号文を検出できませんでした")
	}
}
