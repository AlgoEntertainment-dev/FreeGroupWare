package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"gyomu/app/internal/backup"
	"gyomu/app/internal/config"
	"gyomu/app/internal/store"
)

// preMigrateKeep は、データベースを更新する前の写しを残す数（新しいものから）。
const preMigrateKeep = 5

// preMigrateDirs は、データベースを更新する前の写しの置き場所の候補（バックアップの保存先 → DB の隣の順）。
// バックアップを暗号化すると決めているときは、平文の写しを保存先（外付けの媒体など）へ置かず、DB の隣だけにする。
// 決めのファイルが無くても、画面で「暗号化する」と決めた控えが DB にあれば同じ（別の PC へ移した直後など）。
func preMigrateDirs(ctx context.Context, cfg config.Config, db *store.DB) []string {
	dataSide := filepath.Join(filepath.Dir(cfg.DatabasePath()), "pre-migrate")
	if backup.ProtectionEncrypts(cfg.Storage.DataDir, cfg.Backup.Encrypt) || backup.EncryptDecidedIn(ctx, db) {
		return []string{dataSide}
	}
	return []string{filepath.Join(cfg.Storage.BackupDir, "pre-migrate"), dataSide}
}

// backupBeforeMigrate は、まだ適用していないマイグレーションがあるとき、適用の前に DB を写して、
// 読むだけで開いて戻せることを確かめる（既存のデータを変える前のバックアップ）。
// 写せない・確かめられないときは、DB を変えずに起動を止める。新しい DB（まだ何も適用していない）と、
// 適用するものが無いときは何もしない。写しは新しいものから preMigrateKeep 個を残す。写しの場所を返す（無ければ空）。
func backupBeforeMigrate(ctx context.Context, db *store.DB, dirs []string, now time.Time) (string, error) {
	current, pending, err := db.Pending(ctx)
	if err != nil {
		return "", fmt.Errorf("データベースを更新する前の確かめができませんでした: %w", err)
	}
	if current == 0 || len(pending) == 0 {
		return "", nil
	}
	to := pending[len(pending)-1].Version
	name := fmt.Sprintf("pre-migrate-%04d-to-%04d-%s.db", current, to, now.UTC().Format("20060102T150405Z"))
	var problems []string
	for _, dir := range dirs {
		info, err := db.CopyTo(ctx, filepath.Join(dir, name))
		if err != nil {
			problems = append(problems, err.Error())
			continue
		}
		if info.SchemaVersion != current {
			_ = os.Remove(info.Path)
			problems = append(problems, fmt.Sprintf("写しの版が %d でした（%d のはず）", info.SchemaVersion, current))
			continue
		}
		prunePreMigrate(dir, preMigrateKeep)
		slog.Info("データベースを更新する前に写しを取り、戻せることを確かめました",
			"file", info.Path, "schema_from", current, "schema_to", to, "size_bytes", info.SizeBytes)
		return info.Path, nil
	}
	return "", fmt.Errorf("データベースを更新する前の写しを作れなかったため、データを変えずに起動を止めました"+
		"（空き容量と、バックアップの保存先の書き込みの権限を確かめてください）:\n  %s", strings.Join(problems, "\n  "))
}

// prunePreMigrate は、更新の前の写しを新しいものから keep 個だけ残す（ほかのファイルには触らない）。
func prunePreMigrate(dir string, keep int) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	type item struct {
		name string
		mod  time.Time
	}
	var list []item
	for _, e := range entries {
		n := e.Name()
		if e.IsDir() || !strings.HasPrefix(n, "pre-migrate-") || !strings.HasSuffix(n, ".db") {
			continue
		}
		if fi, err := e.Info(); err == nil {
			list = append(list, item{n, fi.ModTime()})
		}
	}
	sort.Slice(list, func(i, j int) bool { return list[i].mod.After(list[j].mod) })
	for i := keep; i < len(list); i++ {
		if err := os.Remove(filepath.Join(dir, list[i].name)); err == nil {
			slog.Info("古い更新の前の写しを片付けました", "file", list[i].name)
		}
	}
}

// removeRetiredAdQueue は、廃止した広告の表示の記録のファイル（業務の DB とは別のファイル。匿名の ID と表示の回数だけ）を片付ける
// 。無ければ何もしない。
func removeRetiredAdQueue(dataDir string) {
	for _, name := range []string{"adqueue.db", "adqueue.db-wal", "adqueue.db-shm"} {
		p := filepath.Join(dataDir, name)
		if err := os.Remove(p); err == nil {
			slog.Info("廃止した広告の表示の記録のファイルを片付けました", "file", p)
		}
	}
}
