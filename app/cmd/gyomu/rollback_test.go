package main

import (
	"context"
	"database/sql"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gyomu/app/internal/store"
)

func setMarker(t *testing.T, db *store.DB, v string) {
	t.Helper()
	if _, err := db.Write().ExecContext(context.Background(), `
        INSERT INTO app_setting (key, value, updated_at) VALUES ('test.marker', ?, '2026-09-15T00:00:00Z')
        ON CONFLICT(key) DO UPDATE SET value = excluded.value`, v); err != nil {
		t.Fatal(err)
	}
}

func readMarker(t *testing.T, path string) (string, int) {
	t.Helper()
	c, err := sql.Open("sqlite", "file:"+filepath.ToSlash(path)+"?mode=ro&immutable=1")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	var v string
	var ver int
	if err := c.QueryRow(`SELECT value FROM app_setting WHERE key = 'test.marker'`).Scan(&v); err != nil {
		t.Fatal(err)
	}
	if err := c.QueryRow(`SELECT MAX(version) FROM schema_migration`).Scan(&ver); err != nil {
		t.Fatal(err)
	}
	return v, ver
}

// 更新の前の写しで戻す: いまの DB は消さずに退避し、写しを置いて確かめる。写しより新しくない DB は戻さない。
func TestRollbackDBRestoresPreMigrateCopyAndKeepsCurrent(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "data", "test.db")
	db, err := store.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	var last, prev int
	if err := db.Read().QueryRowContext(ctx, `SELECT MAX(version) FROM schema_migration`).Scan(&last); err != nil {
		t.Fatal(err)
	}
	// 1 つ前のマイグレーションの版（番号は飛ぶことがある。別のブランチの番号を空けておくため）
	if err := db.Read().QueryRowContext(ctx, `SELECT MAX(version) FROM schema_migration WHERE version < ?`, last).Scan(&prev); err != nil {
		t.Fatal(err)
	}
	setMarker(t, db, "更新の前")
	copyDir := filepath.Join(dir, "backups", "pre-migrate")
	info, err := db.CopyTo(ctx, filepath.Join(copyDir, "pre-migrate-0034-to-0035-20260914T010203Z.db"))
	if err != nil {
		t.Fatal(err)
	}
	// 写しを「移す前」の版にする（最後のマイグレーションの記録を消す）
	c, err := sql.Open("sqlite", info.Path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Exec(`DELETE FROM schema_migration WHERE version = ?`, last); err != nil {
		t.Fatal(err)
	}
	_ = c.Close()
	setMarker(t, db, "更新のあと")
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 9, 15, 1, 2, 3, 0, time.UTC)
	p, err := planRollback(ctx, dbPath, []string{copyDir, filepath.Join(dir, "none")}, "", now)
	if err != nil {
		t.Fatal(err)
	}
	if p.CopySchema != prev || p.CurrentSchema != last || p.Copy != info.Path {
		t.Fatalf("計画: %+v（写しの版 %d・いまの版 %d のはず）", p, prev, last)
	}
	if err := applyRollback(ctx, p); err != nil {
		t.Fatal(err)
	}
	if v, ver := readMarker(t, dbPath); v != "更新の前" || ver != prev {
		t.Errorf("戻したデータベース: %q 版 %d", v, ver)
	}
	if v, ver := readMarker(t, p.Aside); v != "更新のあと" || ver != last {
		t.Errorf("退避したデータベース: %q 版 %d", v, ver)
	}
	if _, err := os.Stat(dbPath + ".rollback-partial"); !os.IsNotExist(err) {
		t.Error("途中のファイルが残っています")
	}

	// 写しと同じ版のデータベースは戻さない（写しのあとの登録を消さないため）
	if _, err := planRollback(ctx, dbPath, []string{copyDir}, "", now.Add(time.Minute)); err == nil || !strings.Contains(err.Error(), "戻す必要はありません") {
		t.Errorf("同じ版: %v", err)
	}
	// 名前を選べる。無い名前・写しが無いときは止める
	if _, err := planRollback(ctx, dbPath, []string{copyDir}, "pre-migrate-none.db", now); err == nil {
		t.Error("無い写しの名前で進みました")
	}
	if _, err := planRollback(ctx, dbPath, []string{filepath.Join(dir, "none")}, "", now); err == nil {
		t.Error("写しが無いのに進みました")
	}
	if _, err := planRollback(ctx, filepath.Join(dir, "missing.db"), []string{copyDir}, "", now); err == nil {
		t.Error("データベースが無いのに進みました")
	}
}

// 壊れた写しでは戻さない（いまのデータベースは動かさない）。
func TestRollbackDBRefusesBrokenCopy(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "test.db")
	db, err := store.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	copyDir := filepath.Join(dir, "pre-migrate")
	if err := os.MkdirAll(copyDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(copyDir, "pre-migrate-0001-to-0002-20260914T010203Z.db"), []byte("壊れた写し"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := planRollback(ctx, dbPath, []string{copyDir}, "", time.Now()); err == nil {
		t.Fatal("壊れた写しで進みました")
	}
	if _, err := os.Stat(dbPath); err != nil {
		t.Errorf("いまのデータベースが動きました: %v", err)
	}
}

// アプリが動いているあいだは戻さない。確認は「はい」か yes のときだけ進む。
func TestRollbackDBGuards(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	if !appRunning(port) {
		t.Error("待ち受けているのに、動いていないと判断しました")
	}
	_ = ln.Close()
	for in, want := range map[string]bool{"はい\n": true, "yes\n": true, "YES": true, "いいえ\n": false, "\n": false, "y\n": false} {
		if got := confirmRollback(strings.NewReader(in)); got != want {
			t.Errorf("%q → %v", in, got)
		}
	}
}
