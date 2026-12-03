package storagequota_test

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gyomu/app/internal/filescan"
	"gyomu/app/internal/filescan/scantest"
	"gyomu/app/internal/filestore"
	"gyomu/app/internal/storagequota"
	"gyomu/app/internal/store"
	"gyomu/app/internal/testfixture"
)

var ctx = context.Background()

type env struct {
	t         *testing.T
	db        *store.DB
	in        *filescan.Intake
	q         string
	att, docs string
	svc       *storagequota.Service
	nextOwner int64
}

func newEnv(t *testing.T, mod func(*storagequota.Options)) *env {
	t.Helper()
	db := testfixture.NewDB(t)
	// 知らせを受け取る管理者（役割 admin）
	testfixture.User(t, db, "admin1", "管理者", 0, "admin")
	root := t.TempDir()
	e := &env{t: t, db: db, q: filepath.Join(root, "quarantine"), att: filepath.Join(root, "attachments"), docs: filepath.Join(root, "shared-documents")}
	e.in = filescan.New(filescan.Options{Dir: e.q, Scanner: scantest.New(), DB: db})
	st, err := filestore.NewLocal(map[string]string{storagequota.CategoryAttachments: e.att, storagequota.CategorySharedDocuments: e.docs})
	if err != nil {
		t.Fatal(err)
	}
	o := storagequota.Options{DB: db, Store: st}
	if mod != nil {
		mod(&o)
	}
	e.svc = storagequota.New(o)
	return e
}

// receive は、n バイトのテキストのファイルを受け取りの口に通す（検査は差し替えの検査器）。
func (e *env) receive(n int) *filescan.File {
	e.t.Helper()
	f, err := e.in.Receive(ctx, filescan.Request{Name: "メモ.txt", Body: strings.NewReader(strings.Repeat("x", n)), MaxBytes: 1 << 20,
		Policy: filescan.AllKnown(), Channel: filescan.ChannelAttachment})
	if err != nil {
		e.t.Fatal(err)
	}
	return f
}

// upload は、受け取る前の確かめ → 受け取り → 置く → 登録（添付 #k の持ち主で記録と使用量）までを行う。
func (e *env) upload(n int) (*storagequota.Kept, error) {
	e.t.Helper()
	if err := e.svc.Admit(ctx, 0); err != nil {
		return nil, err
	}
	kept, err := e.svc.Keep(ctx, e.receive(n), storagequota.KeepInput{Category: storagequota.CategoryAttachments,
		ContentType: "text/plain; charset=utf-8"})
	if err != nil {
		return nil, err
	}
	e.nextOwner++
	owner := storagequota.Owner{Kind: storagequota.OwnerAttachment, ID: e.nextOwner}
	if err := e.db.Tx(ctx, func(tx *sql.Tx) error { return kept.Commit(ctx, tx, owner, "メモ.txt", nil) }); err != nil {
		kept.Abandon(ctx)
		return nil, err
	}
	return kept, nil
}

func (e *env) mustUpload(n int) *storagequota.Kept {
	e.t.Helper()
	k, err := e.upload(n)
	if err != nil {
		e.t.Fatalf("%d バイトを登録できません: %v", n, err)
	}
	return k
}

func (e *env) used(tenant string) int64 {
	e.t.Helper()
	var n int64
	if err := e.db.Read().QueryRowContext(ctx, `SELECT used_bytes FROM storage_usage WHERE tenant_id = ?`, tenant).Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return n
}

func (e *env) purge(owner int64) bool {
	e.t.Helper()
	var ok bool
	if err := e.db.Tx(ctx, func(tx *sql.Tx) error {
		var err error
		ok, err = e.svc.Purge(ctx, tx, storagequota.Owner{Kind: storagequota.OwnerAttachment, ID: owner})
		return err
	}); err != nil {
		e.t.Fatal(err)
	}
	return ok
}

func quarantineFiles(t *testing.T, dir string) []string {
	t.Helper()
	entries, _ := os.ReadDir(dir)
	var out []string
	for _, e := range entries {
		out = append(out, e.Name())
	}
	return out
}

// 使用量: 登録で + 大きさ、完全に消すと − 大きさ（同じトランザクション）。消した（論理）だけでは変わらない。
func TestUsageAccountingUploadAndPurge(t *testing.T) {
	e := newEnv(t, nil)
	k1, k2 := e.mustUpload(100), e.mustUpload(200)
	if got := e.used(storagequota.LocalTenant); got != 300 {
		t.Fatalf("使用量 %d（300 のはず）", got)
	}
	if l := quarantineFiles(t, e.q); len(l) != 0 {
		t.Fatalf("隔離の場所に残っています: %v", l)
	}
	// ローカルの置き場は、これまでの置き方（添付のフォルダの {年月}/{ID}.txt）
	if !strings.HasPrefix(k1.Key, "attachments/") || k1.Key != "attachments/"+k1.StoredName || !strings.HasSuffix(k1.StoredName, k1.FileID+".txt") {
		t.Fatalf("鍵・保存名: %s %s", k1.Key, k1.StoredName)
	}
	if _, err := os.Stat(filepath.Join(e.att, filepath.FromSlash(k1.StoredName))); err != nil {
		t.Fatalf("添付のフォルダに置かれていません: %v", err)
	}
	var owner int64
	var mime, sum, created string
	if err := e.db.Read().QueryRowContext(ctx, `SELECT owner_id, mime_type, sha256, created_at FROM stored_file WHERE file_id = ?`, k2.FileID).
		Scan(&owner, &mime, &sum, &created); err != nil || owner != 2 || mime != "text/plain; charset=utf-8" || sum != k2.SHA256 || created == "" {
		t.Fatalf("記録: %d %s %s %s %v", owner, mime, sum, created, err)
	}
	// 消した（論理）: 実体と使用量はそのまま
	if err := e.svc.MarkDeleted(ctx, e.db.Write(), storagequota.Owner{Kind: storagequota.OwnerAttachment, ID: 1}); err != nil {
		t.Fatal(err)
	}
	if got := e.used(storagequota.LocalTenant); got != 300 {
		t.Fatalf("消した（論理）だけで使用量が変わりました: %d", got)
	}
	// 完全に消す: 使用量が減り、実体も消える。もう受け取れない
	if !e.purge(1) {
		t.Fatal("完全に消せませんでした")
	}
	if got := e.used(storagequota.LocalTenant); got != 200 {
		t.Fatalf("完全に消したあとの使用量 %d（200 のはず）", got)
	}
	if _, err := os.Stat(filepath.Join(e.att, filepath.FromSlash(k1.StoredName))); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("完全に消した実体が残っています: %v", err)
	}
	if _, err := e.svc.Locate(ctx, storagequota.CategoryAttachments, k1.StoredName); !errors.Is(err, filestore.ErrNotFound) {
		t.Fatalf("完全に消したファイルを受け取れます: %v", err)
	}
	if e.purge(1) {
		t.Fatal("2 回目の完全削除で、また使用量を減らしました")
	}
	if got := e.used(storagequota.LocalTenant); got != 200 {
		t.Fatalf("使用量 %d（200 のはず）", got)
	}
	u, err := e.svc.Usage(ctx)
	if err != nil || u.UsedBytes != 200 || u.FileCount != 1 || u.StoreKind != filestore.KindLocal {
		t.Fatalf("使用量の画面: %+v %v", u, err)
	}
}

func TestLocateChecksTenantCategoryAndKey(t *testing.T) {
	e := newEnv(t, nil)
	if loc, err := e.svc.Locate(ctx, storagequota.CategoryAttachments, "202609/legacy.pdf"); err != nil || !loc.Legacy {
		t.Fatalf("記録の無い前の版のファイル: %+v %v", loc, err)
	}
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := e.db.Write().ExecContext(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	// ほかの会社の記録（同じファイル ID）
	exec(`INSERT INTO stored_file (tenant_id, file_id, category, stored_name, storage_key, size_bytes, created_at, owner_kind, owner_id)
          VALUES ('other-co', 'aaaa', 'attachments', '202609/aaaa.pdf', 'tenants/other-co/attachments/202609/aaaa', 10, 'x', 'attachment', 9)`)
	if _, err := e.svc.Locate(ctx, storagequota.CategoryAttachments, "202609/aaaa.pdf"); !errors.Is(err, filestore.ErrNotFound) {
		t.Fatalf("ほかの会社の記録を使いました: %v", err)
	}
	// 同じ会社でも、種類の違う記録・鍵が保存名と合わない記録は使わない
	exec(`INSERT INTO stored_file (tenant_id, file_id, category, stored_name, storage_key, size_bytes, created_at, owner_kind, owner_id)
          VALUES ('local', 'bbbb', 'shared-documents', '202609/bbbb.pdf', 'shared-documents/202609/bbbb.pdf', 10, 'x', 'document_version', 1),
                 ('local', 'cccc', 'attachments', '202609/cccc.pdf', 'attachments/202609/other.pdf', 10, 'x', 'attachment', 3)`)
	if _, err := e.svc.Locate(ctx, storagequota.CategoryAttachments, "202609/bbbb.pdf"); !errors.Is(err, filestore.ErrNotFound) {
		t.Fatalf("種類の違う記録を使いました: %v", err)
	}
	if _, err := e.svc.Locate(ctx, storagequota.CategoryAttachments, "202609/cccc.pdf"); !errors.Is(err, filestore.ErrNotFound) {
		t.Fatalf("鍵の合わない記録を使いました: %v", err)
	}
}

func TestFileIDAndHumanBytes(t *testing.T) {
	for in, want := range map[string]string{
		"202609/0123abcd.pdf": "0123abcd", "202609/a.b.c": "a.b", "202609/noext": "noext", "x.tar.gz": "x.tar", "202609/.hidden": ".hidden",
	} {
		if got := storagequota.FileIDFromStoredName(in); got != want {
			t.Errorf("FileIDFromStoredName(%q) = %q, want %q", in, got, want)
		}
	}
	for n, want := range map[int64]string{
		50_000_000_000: "50 GB", 150_000_000_000: "150 GB", 1_000_000_000_000: "1 TB", 40_100_000_000: "40.1 GB",
		1_500_000: "1.5 MB", 999: "999 バイト", 0: "0 バイト",
	} {
		if got := storagequota.HumanBytes(n); got != want {
			t.Errorf("HumanBytes(%d) = %q, want %q", n, got, want)
		}
	}
}
