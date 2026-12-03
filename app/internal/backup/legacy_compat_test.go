package backup_test

// 前の版で作ったバックアップを、無償のローカル版が読めること・誤って戻さないこと。
//
//   - 前の版のクラウド版（ファイルの実体を Object Storage に置く環境）で作った書庫・世代は、内容の記録に
//     object_store・objects・object_count・object_bytes を持つ。いまのアプリは、これらを書かない。
//     読むときは、知らない項目として黙って読み飛ばし（一覧・確かめで「壊れている」にしない）、
//     ただし**添付ファイル・共有資料の中身が入っていない**ため、試しの復元に通さず、復元・はじめての起動にも使わない
//   - 前の版の「AI の変更の直前の写し」（データベースだけの書庫。pre-ai-*）は、いまのアプリは作らないが、
//     これまでどおり確かめ・試しの復元・復元（データベースだけを戻し、ファイルはいまのまま）ができる

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gyomu/app/internal/backup"
)

// cloudObjects は、前の版のクラウド版が内容の記録に書いていた「置いたファイルの一覧」の形。
func cloudObjects() []any {
	return []any{
		map[string]any{"key": "tenants/t1/attachments/202609/f1", "size": 100, "sha256": strings.Repeat("a", 64),
			"created_at": "2026-09-01T00:00:00+09:00", "state": "active"},
	}
}

// isFileEntry は、書庫の中の添付ファイル・共有資料・社内メールの添付か。
func isFileEntry(name string) bool {
	for _, p := range []string{"attachments/", "shared-documents/", "mail-attachments/"} {
		if strings.HasPrefix(name, p) {
			return true
		}
	}
	return false
}

// クラウド版で作った前の形式の書庫は、一覧・確かめでは読めるが、試しの復元に通さず、復元・はじめての起動にも使わない。
func TestCloudMadeArchiveIsReadButNeverRestoredHere(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	mgr := e.manager()
	a, err := mgr.Create(ctx, backup.CreateOptions{Note: "手動"})
	if err != nil {
		t.Fatal(err)
	}
	const cloudName = "backup-20260901-220000.zip"
	cloud := filepath.Join(e.backupDir, cloudName)
	if err := backup.RewriteArchiveForTest(a.Path, cloud, isFileEntry, func(mf map[string]any) {
		mf["object_store"], mf["objects"], mf["object_count"], mf["object_bytes"] = "s3", cloudObjects(), 1, 100
		mf["attachments"], mf["attachment_count"], mf["attachment_bytes"] = map[string]any{}, 0, 0
		mf["shared_documents"], mf["shared_document_count"], mf["shared_document_bytes"] = map[string]any{}, 0, 0
	}); err != nil {
		t.Fatal(err)
	}

	// 一覧・確かめ: 知らない項目（objects など）があっても読める
	var found *backup.Archive
	for _, x := range mustList(t, mgr) {
		if x.Name == cloudName {
			found = &x
		}
	}
	if found == nil || !found.Readable || found.State == backup.StateBroken {
		t.Fatalf("クラウド版で作った書庫を一覧で読めません: %+v", found)
	}
	res, err := mgr.Verify(ctx, cloudName, "")
	if err != nil || !res.OK || res.Manifest.ObjectStore != "s3" || res.Authenticity != backup.AuthUnverifiable {
		t.Fatalf("クラウド版で作った書庫の確かめ: %+v %v", res, err)
	}

	// 試しの復元に通さない（通すと、一覧に「復元できます」と出てしまう）
	tr, err := mgr.TestRestore(ctx, cloudName, "")
	if err != nil {
		t.Fatal(err)
	}
	if tr.OK || !strings.Contains(tr.Message, "クラウド版") {
		t.Errorf("クラウド版で作った書庫が試しの復元に通りました: %+v", tr)
	}

	// 復元しない（確かめたうえで進める、を選んでも）
	if _, err := mgr.PrepareRestore(ctx, cloudName, backup.RestoreOptions{AcceptUnverified: true}); err == nil || !strings.Contains(err.Error(), "クラウド版") {
		t.Errorf("クラウド版で作った書庫を戻す準備をしました: %v", err)
	}
	if p := mgr.PendingRestore(); p != nil {
		t.Errorf("断ったのに、復元の準備が残っています: %+v", p)
	}

	// はじめての起動（新しい PC）でも使わない。作ったフォルダも残さない
	newRoot := filepath.Join(t.TempDir(), "新しい PC", "Gyomu")
	if _, err := backup.PrepareStartFromBackup(ctx, backup.StartOptions{ArchivePath: cloud, DataDir: newRoot, AcceptUnverified: true}); err == nil ||
		!strings.Contains(err.Error(), "クラウド版") {
		t.Errorf("クラウド版で作った書庫から、はじめての起動の準備をしました: %v", err)
	}
	if _, err := os.Stat(newRoot); err == nil {
		t.Errorf("断ったのに、業務データの場所が残っています: %s", newRoot)
	}

	// クラウド版の「AI の変更の直前の写し」（データベースだけ）も戻さない（DB が指すファイルの場所が置き場の鍵のため）
	const cloudDBOnly = "pre-ai-20260901T220000.000Z-change.zip"
	if err := backup.RewriteArchiveForTest(a.Path, filepath.Join(e.backupDir, cloudDBOnly), isFileEntry, func(mf map[string]any) {
		mf["object_store"], mf["objects"], mf["object_count"], mf["database_only"] = "s3", cloudObjects(), 1, true
		mf["attachments"], mf["attachment_count"], mf["attachment_bytes"] = map[string]any{}, 0, 0
		mf["shared_documents"], mf["shared_document_count"], mf["shared_document_bytes"] = map[string]any{}, 0, 0
	}); err != nil {
		t.Fatal(err)
	}
	if tr, err := mgr.TestRestore(ctx, cloudDBOnly, ""); err != nil || tr.OK {
		t.Errorf("クラウド版のデータベースだけの写しが試しの復元に通りました: %+v %v", tr, err)
	}
	if _, err := mgr.PrepareRestore(ctx, cloudDBOnly, backup.RestoreOptions{AcceptUnverified: true}); err == nil || !strings.Contains(err.Error(), "クラウド版") {
		t.Errorf("クラウド版のデータベースだけの写しを戻す準備をしました: %v", err)
	}
}

// クラウド版で作った世代も同じ（世代の内容の記録・書き終えた印の object_store を読む）。
func TestCloudMadeGenerationIsReadButNeverRestoredHere(t *testing.T) {
	ctx := context.Background()
	src := newStoreEnv(t)
	// クラウド版の世代には、ファイルの場所が入っていなかった（DB の写しと置いたファイルの一覧だけ）
	cloudMgr := src.mgr(func(o *backup.Options) { o.AttachmentDir, o.SharedDocumentDir, o.MailAttachmentDir = "", "", "" })
	g := mustCreate(t, cloudMgr, "クラウド版")
	if err := backup.RewriteGenerationForTest(src.backupDir, g.Name, func(gm, c map[string]any) {
		gm["object_store"], gm["objects"], gm["object_count"], gm["object_bytes"] = "s3", cloudObjects(), 1, 100
		c["object_store"] = "s3"
	}); err != nil {
		t.Fatal(err)
	}

	// 別の PC（記録の無い DB）で、その保存先を見る
	other := newStoreEnv(t)
	mgr := other.mgr(func(o *backup.Options) { o.BackupDir = src.backupDir })
	list := mustList(t, mgr)
	if len(list) != 1 || list[0].Name != g.Name || list[0].State == backup.StateBroken {
		t.Fatalf("クラウド版で作った世代を一覧で読めません: %+v", list)
	}
	res, err := mgr.Verify(ctx, g.Name, "")
	if err != nil || !res.OK || res.Manifest.ObjectStore != "s3" {
		t.Fatalf("クラウド版で作った世代の確かめ: %+v %v", res, err)
	}
	tr, err := mgr.TestRestore(ctx, g.Name, "")
	if err != nil {
		t.Fatal(err)
	}
	if tr.OK || !strings.Contains(tr.Message, "クラウド版") {
		t.Errorf("クラウド版で作った世代が試しの復元に通りました: %+v", tr)
	}
	if _, err := mgr.PrepareRestore(ctx, g.Name, backup.RestoreOptions{AcceptUnverified: true}); err == nil || !strings.Contains(err.Error(), "クラウド版") {
		t.Errorf("クラウド版で作った世代を戻す準備をしました: %v", err)
	}
	newRoot := filepath.Join(t.TempDir(), "新しい PC", "Gyomu")
	if _, err := backup.PrepareStartFromBackup(ctx, backup.StartOptions{
		ArchivePath: filepath.Join(src.backupDir, g.Name), DataDir: newRoot, AcceptUnverified: true}); err == nil ||
		!strings.Contains(err.Error(), "クラウド版") {
		t.Errorf("クラウド版で作った世代から、はじめての起動の準備をしました: %v", err)
	}
}

// 前の版の「AI の変更の直前の写し」（データベースだけの書庫）は、これまでどおり確かめ・試しの復元・復元ができ、
// 戻すのはデータベースだけ（添付ファイル・共有資料はいまのまま）。新しい PC の「バックアップから始める」には使わない。
func TestOldDatabaseOnlyArchiveStillRestoresOnlyTheDatabase(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	mgr := e.manager()
	e.exec(`INSERT INTO app_setting (key, value, updated_at) VALUES ('test.before', 'x', '2026-09-15T00:00:00Z')`)
	a, err := mgr.Create(ctx, backup.CreateOptions{Note: "手動"})
	if err != nil {
		t.Fatal(err)
	}
	const dbOnlyName = "pre-ai-20260915T000000.000Z-change-1.zip"
	dbOnly := filepath.Join(e.backupDir, dbOnlyName)
	if err := backup.RewriteArchiveForTest(a.Path, dbOnly, isFileEntry, func(mf map[string]any) {
		mf["database_only"], mf["note"] = true, "AI の変更の直前（データベースだけ）"
		mf["attachments"], mf["attachment_count"], mf["attachment_bytes"] = map[string]any{}, 0, 0
		mf["shared_documents"], mf["shared_document_count"], mf["shared_document_bytes"] = map[string]any{}, 0, 0
	}); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(a.Path); err != nil {
		t.Fatal(err)
	}

	var found *backup.Archive
	for _, x := range mustList(t, mgr) {
		if x.Name == dbOnlyName {
			found = &x
		}
	}
	if found == nil || !found.DatabaseOnly || found.State == backup.StateBroken {
		t.Fatalf("データベースだけの書庫の一覧: %+v", found)
	}
	if tr, err := mgr.TestRestore(ctx, dbOnlyName, ""); err != nil || !tr.OK || !tr.DatabaseOnly {
		t.Fatalf("データベースだけの書庫の試しの復元: %+v %v", tr, err)
	}

	// 戻すと、DB はその時点に戻り、添付ファイル・共有資料はいまのまま
	e.write(e.attachDir, "after.txt", "あとから足した添付")
	e.exec(`INSERT INTO app_setting (key, value, updated_at) VALUES ('test.after', 'x', '2026-09-16T00:00:00Z')`)
	prep, err := mgr.PrepareRestore(ctx, dbOnlyName, backup.RestoreOptions{AcceptUnverified: true})
	if err != nil || !prep.DatabaseOnly {
		t.Fatalf("データベースだけの書庫を戻す準備: %+v %v", prep, err)
	}
	if p := mgr.PendingRestore(); p == nil || p.ReplaceAttachments || p.ReplaceShared || p.ReplaceMail {
		t.Fatalf("データベースだけの書庫で、ファイルの場所を入れ替えようとしています: %+v", p)
	}
	e.closeDB()
	res, err := backup.ApplyPendingRestoreDirs(e.dataDir, e.dbPath, e.dirs())
	if err != nil || res == nil || !res.OK {
		t.Fatalf("データベースだけの書庫からの復元: %+v %v", res, err)
	}
	if _, err := os.Stat(filepath.Join(e.attachDir, "after.txt")); err != nil {
		t.Errorf("データベースだけを戻したのに、いまの添付が無くなりました: %v", err)
	}
	if got := fileSHA(t, filepath.Join(e.attachDir, "2026", "09", "sample.txt")); got == "" {
		t.Error("もとの添付が無くなりました")
	}
	db := openMigrated(t, e.dbPath)
	defer func() { _ = db.Close() }()
	if setting(t, db, "test.after") != "" || setting(t, db, "test.before") != "x" {
		t.Error("データベースが、写しを取った時点に戻っていません")
	}

	// 新しい PC の「バックアップから始める」には使わない（ファイルが入っていないため）
	newRoot := filepath.Join(t.TempDir(), "新しい PC", "Gyomu")
	if _, err := backup.PrepareStartFromBackup(ctx, backup.StartOptions{ArchivePath: dbOnly, DataDir: newRoot, AcceptUnverified: true}); kindOf(err) != backup.KindInvalid {
		t.Errorf("データベースだけの書庫から、はじめての起動の準備をしました: %v", err)
	}
}
