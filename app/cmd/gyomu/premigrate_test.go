package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gyomu/app/internal/store"
)

// データベースを更新する前に写しを取り、読むだけで開いて戻せることを確かめる。写せなければ、データを変えずに止める。
func TestBackupBeforeMigrateCopiesAndVerifiesFirst(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "data", "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	first := filepath.Join(dir, "backups", "pre-migrate")
	second := filepath.Join(dir, "data", "pre-migrate")

	// 新しい DB（まだ何も適用していない）は写さない
	if path, err := backupBeforeMigrate(ctx, db, []string{first}, time.Now()); err != nil || path != "" {
		t.Fatalf("新しい DB: %q %v", path, err)
	}
	if _, err := db.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	// 適用するものが無ければ写さない
	if path, err := backupBeforeMigrate(ctx, db, []string{first}, time.Now()); err != nil || path != "" {
		t.Fatalf("最新の DB: %q %v", path, err)
	}

	// 最後のマイグレーションを「まだ適用していない」ことにする（更新の前の状態）
	var last int
	if err := db.Read().QueryRowContext(ctx, `SELECT MAX(version) FROM schema_migration`).Scan(&last); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Write().ExecContext(ctx, `DELETE FROM schema_migration WHERE version = ?`, last); err != nil {
		t.Fatal(err)
	}
	// ひとつ前の版（番号は担当ごとの割り当てで飛ぶことがあるため、残った最大の版を読む）
	var prev int
	if err := db.Read().QueryRowContext(ctx, `SELECT MAX(version) FROM schema_migration`).Scan(&prev); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 9, 14, 1, 2, 3, 0, time.UTC)
	path, err := backupBeforeMigrate(ctx, db, []string{first, second}, at)
	want := filepath.Join(first, fmt.Sprintf("pre-migrate-%04d-to-%04d-20260914T010203Z.db", prev, last))
	if err != nil || path != want {
		t.Fatalf("更新の前の写し: %q %v（%q のはず）", path, err, want)
	}
	info, err := store.VerifyCopy(ctx, path)
	if err != nil || info.SchemaVersion != prev {
		t.Fatalf("写しの確認: %+v %v", info, err)
	}
	if leftovers, _ := filepath.Glob(filepath.Join(first, ".*partial*")); len(leftovers) != 0 {
		t.Errorf("途中のファイルが残っています: %v", leftovers)
	}

	// 最初の置き場所に書けないときは、次の置き場所（DB の隣）に置く
	blocked := filepath.Join(dir, "blocked")
	if err := os.WriteFile(blocked, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	path, err = backupBeforeMigrate(ctx, db, []string{filepath.Join(blocked, "pre-migrate"), second}, at.Add(time.Second))
	if err != nil || filepath.Dir(path) != second {
		t.Fatalf("次の置き場所: %q %v", path, err)
	}
	// どこにも置けなければ、データを変えずに止める
	if _, err := backupBeforeMigrate(ctx, db, []string{filepath.Join(blocked, "a"), filepath.Join(blocked, "b")}, at.Add(2*time.Second)); err == nil ||
		!strings.Contains(err.Error(), "データを変えずに起動を止めました") {
		t.Fatalf("置けないとき: %v", err)
	}
	var still int
	_ = db.Read().QueryRowContext(ctx, `SELECT COUNT(*) FROM schema_migration WHERE version = ?`, last).Scan(&still)
	if still != 0 {
		t.Fatal("写せなかったのに更新が進みました")
	}

	// 写しは新しいものから 5 個だけ残す（ほかのファイルには触らない）
	keep := filepath.Join(dir, "keep")
	if err := os.MkdirAll(keep, 0o700); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(keep, "memo.txt")
	if err := os.WriteFile(other, []byte("残す"), 0o600); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 7; i++ {
		if _, err := backupBeforeMigrate(ctx, db, []string{keep}, at.Add(time.Duration(10+i)*time.Second)); err != nil {
			t.Fatal(err)
		}
		time.Sleep(20 * time.Millisecond) // 更新の時刻で並べるため
	}
	copies, _ := filepath.Glob(filepath.Join(keep, "pre-migrate-*.db"))
	if len(copies) != preMigrateKeep {
		t.Errorf("残した写し: %d 個（%d 個のはず）", len(copies), preMigrateKeep)
	}
	if _, err := os.Stat(filepath.Join(keep, fmt.Sprintf("pre-migrate-%04d-to-%04d-20260914T010219Z.db", prev, last))); err != nil {
		t.Errorf("いちばん新しい写しがありません: %v", err)
	}
	if _, err := os.Stat(other); err != nil {
		t.Errorf("ほかのファイルを消しました: %v", err)
	}
}

// 廃止した広告の表示の記録のファイルだけを片付ける（業務の DB には触らない）。
func TestRemoveRetiredAdQueue(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"adqueue.db", "adqueue.db-wal", "adqueue.db-shm", "gyomu.db", "gyomu.db-wal"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	removeRetiredAdQueue(dir)
	for name, want := range map[string]bool{"adqueue.db": false, "adqueue.db-wal": false, "adqueue.db-shm": false, "gyomu.db": true, "gyomu.db-wal": true} {
		_, err := os.Stat(filepath.Join(dir, name))
		if got := err == nil; got != want {
			t.Errorf("%s: 残っている %v（%v のはず）", name, got, want)
		}
	}
	removeRetiredAdQueue(dir) // 無ければ何もしない
}
