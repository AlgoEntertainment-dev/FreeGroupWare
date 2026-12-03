package search

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"gyomu/app/internal/modules"
	"gyomu/app/internal/rbac"
	"gyomu/app/internal/store"
	"gyomu/app/internal/testfixture"
	"gyomu/app/internal/timeutil"
)

func newTestService(t *testing.T, db *store.DB, dir string, opts ...func(*Options)) *Service {
	t.Helper()
	o := Options{DB: db, Dir: dir, SyncInitialBuild: true}
	for _, f := range opts {
		f(&o)
	}
	s := New(o)
	t.Cleanup(func() { _ = s.Close() })
	if _, err := s.open(context.Background()); err != nil {
		t.Fatalf("索引を開けません: %v", err)
	}
	return s
}

func insertCustomer(t *testing.T, db *store.DB, code, note string) int64 {
	t.Helper()
	now := timeutil.NowString()
	res, err := db.Write().ExecContext(context.Background(),
		`INSERT INTO customer (code, name, note, created_at, updated_at) VALUES (?, ?, ?, ?, ?)`, code, "顧客"+code, note, now, now)
	if err != nil {
		t.Fatal(err)
	}
	id, _ := res.LastInsertId()
	return id
}

func hasDoc(t *testing.T, s *Service, kind string, id int64) bool {
	t.Helper()
	ix := s.index()
	if ix == nil {
		t.Fatal("索引が開いていません")
	}
	var n int
	if err := ix.reader().QueryRowContext(context.Background(), `SELECT COUNT(*) FROM doc d JOIN kind k ON k.id = d.kind_id
        WHERE k.name = ? AND d.rec_id = ?`, kind, id).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n > 0
}

// 復元（業務の DB が前の状態に戻る）を見つけて、索引を作り直す。復元で消えた記録は索引から消える。
func TestRestoredDatabaseRebuildsIndex(t *testing.T) {
	ctx := context.Background()
	db := testfixture.NewDB(t)
	dir := t.TempDir()
	s := newTestService(t, db, dir)
	c1 := insertCustomer(t, db, "C1", "復元の前からある")
	if err := s.flush(ctx); err != nil {
		t.Fatal(err)
	}
	backupPath := filepath.Join(t.TempDir(), "backup.db")
	if _, err := db.Write().ExecContext(ctx, `VACUUM INTO ?`, backupPath); err != nil {
		t.Fatal(err)
	}
	c2 := insertCustomer(t, db, "C2", "復元で消える")
	if err := s.flush(ctx); err != nil {
		t.Fatal(err)
	}
	if !hasDoc(t, s, "customer", c2) {
		t.Fatal("反映した記録が索引にありません")
	}
	_ = s.Close()

	restored, err := store.Open(backupPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = restored.Close() }()
	s2 := newTestService(t, restored, dir)
	if hasDoc(t, s2, "customer", c2) {
		t.Error("復元のあとも、復元で消えた記録が索引に残っています")
	}
	if !hasDoc(t, s2, "customer", c1) {
		t.Error("復元のあとの作り直しで、残っている記録が索引にありません")
	}
	s2.jobMu.Lock()
	last := s2.lastJob
	s2.jobMu.Unlock()
	if last == nil || !last.Full {
		t.Errorf("作り直しが行われていません: %+v", last)
	}
}

// 起動のときに「復元した」と伝えられたら、必ず作り直す。
func TestForceRebuildAfterRestore(t *testing.T) {
	db := testfixture.NewDB(t)
	dir := t.TempDir()
	s := newTestService(t, db, dir)
	_ = s.Close()
	s2 := newTestService(t, db, dir, func(o *Options) { o.ForceRebuild, o.ForceReason = true, "バックアップから復元したため" })
	s2.jobMu.Lock()
	defer s2.jobMu.Unlock()
	if s2.lastJob == nil || s2.lastJob.Reason != "バックアップから復元したため" {
		t.Errorf("復元のあとの作り直しが行われていません: %+v", s2.lastJob)
	}
}

// 壊れた索引のファイル・形の版が違う索引は、消して作り直す（業務は止めない）。
func TestBrokenOrOldIndexIsRecreated(t *testing.T) {
	ctx := context.Background()
	db := testfixture.NewDB(t)
	dir := t.TempDir()
	c1 := insertCustomer(t, db, "C1", "作り直しで戻る")
	s := newTestService(t, db, dir)
	if !hasDoc(t, s, "customer", c1) {
		t.Fatal("はじめの作り直しで記録が入っていません")
	}
	path := s.IndexPath()
	_ = s.Close()

	for _, p := range []string{path + "-wal", path + "-shm"} {
		_ = os.Remove(p)
	}
	if err := os.WriteFile(path, []byte("this is not a sqlite database at all, just garbage bytes for the test"), 0o600); err != nil {
		t.Fatal(err)
	}
	s2 := newTestService(t, db, dir)
	if !hasDoc(t, s2, "customer", c1) {
		t.Error("壊れた索引を作り直していません")
	}
	if err := setMeta(ctx, s2.index().w, "schema_version", "0"); err != nil {
		t.Fatal(err)
	}
	_ = s2.Close()
	s3 := newTestService(t, db, dir)
	if v := s3.index().meta(ctx, "schema_version"); v != fmt.Sprint(indexSchemaVersion) {
		t.Errorf("形の版の違う索引を作り直していません: %s", v)
	}
	if !hasDoc(t, s3, "customer", c1) {
		t.Error("形の版の違う索引の作り直しで、記録が入っていません")
	}
}

// 種類の版（索引に入れる内容）が変わったら、作り直す（統合で種類が増えたとき）。作り直しは新しいファイルに作って切り替える
// （前は変わった種類だけをいまのファイルの中で作り直していた）。
func TestChangedKindIsRebuilt(t *testing.T) {
	ctx := context.Background()
	db := testfixture.NewDB(t)
	dir := t.TempDir()
	c1 := insertCustomer(t, db, "C1", "種類の版の試験")
	s := newTestService(t, db, dir)
	if err := setMeta(ctx, s.index().w, "kind:customer", "0"); err != nil {
		t.Fatal(err)
	}
	first := s.IndexPath()
	_ = s.Close()
	s2 := newTestService(t, db, dir)
	s2.jobMu.Lock()
	last := s2.lastJob
	s2.jobMu.Unlock()
	if last == nil || last.Reason != "検索の対象が増えた・変わったため" || last.Error != "" {
		t.Errorf("種類の版が変わったときの作り直しになっていません: %+v", last)
	}
	if s2.IndexPath() == first {
		t.Errorf("新しいファイルに作り直していません: %s", first)
	}
	if v := s2.index().meta(ctx, "kind:customer"); v != fmt.Sprint(kindByName("customer").Version) {
		t.Errorf("作り直したあとの種類の版が違います: %s", v)
	}
	if !hasDoc(t, s2, "customer", c1) {
		t.Error("作り直したあとの索引に、記録が入っていません")
	}
}

// 見られるものが上限に届いたら、数えるのをやめて「上限以上」と返す（件数は見られるものの数）。
func TestAuthorizedCap(t *testing.T) {
	ctx := context.Background()
	db := testfixture.NewDB(t)
	if _, err := modules.Enable(ctx, db, modules.Customer, true, nil); err != nil {
		t.Fatal(err)
	}
	uid := testfixture.User(t, db, "admin1", "管理者", 0, rbac.RoleCodeAdmin)
	p, err := rbac.LoadPrincipal(ctx, db.Read(), uid)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 5; i++ {
		insertCustomer(t, db, fmt.Sprintf("K%d", i), "上限の試験の語")
	}
	s := newTestService(t, db, t.TempDir())
	old := authorizedCap
	authorizedCap = 3
	defer func() { authorizedCap = old }()
	res, err := s.Search(ctx, p, Request{Q: "上限の試験", Kinds: []string{"customer"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Groups) != 1 || res.Groups[0].Total != 3 || !res.Groups[0].Capped {
		t.Errorf("上限の扱いが違います: %+v", res.Groups)
	}
	authorizedCap = 5
	res, err = s.Search(ctx, p, Request{Q: "上限の試験", Kinds: []string{"customer"}})
	if err != nil {
		t.Fatal(err)
	}
	if res.Groups[0].Total != 5 || res.Groups[0].Capped {
		t.Errorf("ちょうど上限のときは「上限以上」にしないはず: %+v", res.Groups[0])
	}
}

// 登録されている種類は、どれも名前・表・見る権限・読み方がそろっていて、表が業務の DB にある。
func TestKindsAreComplete(t *testing.T) {
	ctx := context.Background()
	db := testfixture.NewDB(t)
	for _, k := range Kinds() {
		var n int
		if err := db.Read().QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = ?`, k.Table).Scan(&n); err != nil || n != 1 {
			t.Errorf("%s: 表 %s がありません", k.Name, k.Table)
		}
		var trig int
		if err := db.Read().QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type = 'trigger' AND tbl_name = ? AND name LIKE 'search_q_%'`,
			k.Table).Scan(&trig); err != nil || trig == 0 {
			t.Errorf("%s: 変更の控え（search_queue）へ積む trigger がありません", k.Name)
		}
		if _, err := k.Build(ctx, db.Read(), Selector{After: 0, Limit: 10}); err != nil {
			t.Errorf("%s: 読めません: %v", k.Name, err)
		}
		if len(k.Perms) == 0 {
			t.Errorf("%s: 探すのに要る権限がありません", k.Name)
		}
		for _, p := range k.Perms {
			if !rbac.IsKnownPermission(p) {
				t.Errorf("%s: 定義の無い権限 %s", k.Name, p)
			}
		}
		for _, m := range k.Modules {
			if _, ok := modules.Get(m); !ok {
				t.Errorf("%s: 定義の無い機能 %s", k.Name, m)
			}
		}
	}
}
