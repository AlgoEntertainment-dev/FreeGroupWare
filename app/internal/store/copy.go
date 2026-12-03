package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// Pending は、適用済みの最大の版と、まだ適用していないマイグレーションを返す（適用の前のバックアップの判断に使う）。
func (db *DB) Pending(ctx context.Context) (int, []Migration, error) {
	if err := db.ensureMigrationTable(ctx); err != nil {
		return 0, nil, err
	}
	available, err := LoadMigrations()
	if err != nil {
		return 0, nil, err
	}
	applied, err := db.AppliedMigrations(ctx)
	if err != nil {
		return 0, nil, err
	}
	done := make(map[int]bool, len(applied))
	current := 0
	for _, a := range applied {
		done[a.Version] = true
		if a.Version > current {
			current = a.Version
		}
	}
	var pending []Migration
	for _, m := range available {
		if !done[m.Version] {
			pending = append(pending, m)
		}
	}
	return current, pending, nil
}

// CopyInfo は、DB の写しを確かめた結果。
type CopyInfo struct {
	Path          string
	SchemaVersion int
	SizeBytes     int64
}

// CopyTo は、いまの DB を out へ一貫した形で写し（VACUUM INTO。WAL の中身も含む）、読むだけで開いて確かめてから置く。
// out にすでにファイルがあれば上書きしない。途中のファイルは残さない。
func (db *DB) CopyTo(ctx context.Context, out string) (CopyInfo, error) {
	if strings.ContainsAny(out, "?#") {
		return CopyInfo{}, errors.New("写しの名前に ? や # は使えません")
	}
	abs, err := filepath.Abs(out)
	if err != nil {
		return CopyInfo{}, err
	}
	if strings.EqualFold(filepath.Clean(abs), filepath.Clean(db.path)) {
		return CopyInfo{}, errors.New("動いている DB と同じ場所には写せません")
	}
	if _, err := os.Lstat(abs); err == nil {
		return CopyInfo{}, fmt.Errorf("%s はすでにあります（上書きしません）", abs)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return CopyInfo{}, err
	}
	dir := filepath.Dir(abs)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return CopyInfo{}, fmt.Errorf("写しの置き場所 %s を作れません: %w", dir, err)
	}
	suffix := make([]byte, 4)
	_, _ = rand.Read(suffix)
	tmp := filepath.Join(dir, "."+filepath.Base(abs)+".partial-"+hex.EncodeToString(suffix))
	defer func() { _ = os.Remove(tmp) }()
	if err := db.Checkpoint(ctx); err != nil {
		return CopyInfo{}, fmt.Errorf("WAL の内容を書き戻せませんでした: %w", err)
	}
	if _, err := db.read.ExecContext(ctx, `VACUUM INTO ?`, tmp); err != nil {
		return CopyInfo{}, fmt.Errorf("写しを作れませんでした（空き容量と書き込みの権限を確かめてください）: %w", err)
	}
	info, err := VerifyCopy(ctx, tmp)
	if err != nil {
		return CopyInfo{}, fmt.Errorf("作った写しを確かめられなかったため、置きませんでした: %w", err)
	}
	if err := os.Rename(tmp, abs); err != nil {
		return CopyInfo{}, fmt.Errorf("写しを %s に置けませんでした: %w", abs, err)
	}
	info.Path = abs
	return info, nil
}

// VerifyCopy は、DB の写しを読むだけで開き（ファイルは変えない。WAL・ロックのファイルも作らない）、
// 整合性（integrity_check）と、適用済みのマイグレーションの版を確かめる。
func VerifyCopy(ctx context.Context, path string) (CopyInfo, error) {
	var info CopyInfo
	if strings.ContainsAny(path, "?#") {
		return info, errors.New("ファイルの名前に ? や # は使えません")
	}
	st, err := os.Stat(path)
	if err != nil {
		return info, err
	}
	if st.IsDir() || st.Size() == 0 {
		return info, errors.New("DB のファイルではありません")
	}
	c, err := sql.Open("sqlite", "file:"+path+"?mode=ro&immutable=1")
	if err != nil {
		return info, err
	}
	defer func() { _ = c.Close() }()
	var res string
	if err := c.QueryRowContext(ctx, `PRAGMA integrity_check`).Scan(&res); err != nil {
		return info, fmt.Errorf("整合性を確かめられません: %w", err)
	}
	if res != "ok" {
		return info, fmt.Errorf("整合性の確認で問題が見つかりました: %s", res)
	}
	if err := c.QueryRowContext(ctx, `SELECT COALESCE(MAX(version), 0) FROM schema_migration`).Scan(&info.SchemaVersion); err != nil {
		return info, fmt.Errorf("マイグレーションの版を読めません: %w", err)
	}
	info.Path, info.SizeBytes = path, st.Size()
	return info, nil
}
