package store

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 前の版で作った業務のデータベースの写しに、いまのマイグレーションを当てる試験（既存の DB の試験）。
//
// リポジトリには業務のデータベースを置かないため、GYOMU_EXISTING_DB に場所を「;」区切りで入れたときだけ動く。
// 元のファイルには触れず、一時フォルダへの写しだけを使う。当てたあとに、整合性（integrity_check）・外部キー
// （foreign_key_check）と、前からある表が消えず件数が減っていないことを確かめる。
func TestMigrateExistingDatabaseCopy(t *testing.T) {
	raw := os.Getenv("GYOMU_EXISTING_DB")
	if raw == "" {
		t.Skip("GYOMU_EXISTING_DB が無いため飛ばします（前の版の DB の写しで確かめるときに使います）")
	}
	for _, src := range strings.Split(raw, ";") {
		src = strings.TrimSpace(src)
		if src == "" {
			continue
		}
		t.Run(filepath.Base(src), func(t *testing.T) {
			ctx := context.Background()
			dst := filepath.Join(t.TempDir(), "copy.db")
			copyForTest(t, src, dst)
			if _, err := os.Stat(src + "-wal"); err == nil {
				copyForTest(t, src+"-wal", dst+"-wal")
			}
			db, err := Open(dst)
			if err != nil {
				t.Fatalf("写しを開けません: %v", err)
			}
			defer db.Close()

			before := tableRowCounts(t, db)
			res, err := db.Migrate(ctx)
			if err != nil {
				t.Fatalf("マイグレーションに失敗しました: %v", err)
			}
			after := tableRowCounts(t, db)

			var ic string
			if err := db.Read().QueryRowContext(ctx, `PRAGMA integrity_check`).Scan(&ic); err != nil || ic != "ok" {
				t.Errorf("整合性の確かめに通りません: %q %v", ic, err)
			}
			rows, err := db.Read().QueryContext(ctx, `PRAGMA foreign_key_check`)
			if err != nil {
				t.Fatalf("外部キーの確かめに失敗しました: %v", err)
			}
			bad := 0
			for rows.Next() {
				bad++
			}
			rows.Close()
			if bad > 0 {
				t.Errorf("外部キーの食い違いが %d 件あります", bad)
			}
			for table, n := range before {
				a, ok := after[table]
				switch {
				case !ok:
					t.Errorf("表 %s が消えました", table)
				case a < n:
					t.Errorf("表 %s の件数が減りました: %d → %d", table, n, a)
				}
			}
			t.Logf("版 %d → %d（%d 件を適用）・表 %d → %d", res.FromVersion, res.ToVersion, len(res.Applied), len(before), len(after))
		})
	}
}

func copyForTest(t *testing.T, src, dst string) {
	t.Helper()
	in, err := os.Open(src)
	if err != nil {
		t.Fatalf("元の DB を開けません: %v", err)
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		t.Fatalf("写しを作れません: %v", err)
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		t.Fatalf("写せません: %v", err)
	}
	if err := out.Close(); err != nil {
		t.Fatalf("写しを閉じられません: %v", err)
	}
}

// tableRowCounts は、利用者の表（sqlite_ で始まるもの以外）ごとの件数を返す。
func tableRowCounts(t *testing.T, db *DB) map[string]int64 {
	t.Helper()
	ctx := context.Background()
	rows, err := db.Read().QueryContext(ctx,
		`SELECT name FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%' ORDER BY name`)
	if err != nil {
		t.Fatalf("表の一覧を読めません: %v", err)
	}
	var names []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			t.Fatal(err)
		}
		names = append(names, n)
	}
	rows.Close()
	counts := make(map[string]int64, len(names))
	for _, n := range names {
		var c int64
		if err := db.Read().QueryRowContext(ctx, `SELECT COUNT(*) FROM "`+strings.ReplaceAll(n, `"`, `""`)+`"`).Scan(&c); err != nil {
			// 仮想表（全文検索の索引など）は数えられないことがある。表があることだけを記録する
			counts[n] = 0
			continue
		}
		counts[n] = c
	}
	return counts
}
