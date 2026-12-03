package store

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
)

// 前の版で適用したデータベース（コメントを書き換える前のチェックサムを記録している）でも、起動できる。
// 書き換えたもの以外の食い違いは、これまでどおり止める。
func TestCommentOnlyRewriteAcceptsTheChecksumBefore(t *testing.T) {
	ctx := context.Background()
	db, err := Open(filepath.Join(t.TempDir(), "old.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if len(commentOnlyRewrites) == 0 {
		t.Fatal("コメントだけを書き換えたマイグレーションの記録がありません")
	}
	// 前の版の記録に戻す（書き換える前のチェックサム）
	for v, before := range commentOnlyRewrites {
		if _, err := db.Write().ExecContext(ctx, `UPDATE schema_migration SET checksum = ? WHERE version = ?`, before, v); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Migrate(ctx); err != nil {
		t.Fatalf("前の版のチェックサムで止まりました: %v", err)
	}

	// 書き換える前の値でも、いまの値でもないものは止める
	if _, err := db.Write().ExecContext(ctx, `UPDATE schema_migration SET checksum = 'x' WHERE version = 65`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Migrate(ctx); err == nil || !strings.Contains(err.Error(), "変更されています") {
		t.Fatalf("知らないチェックサムを通しました: %v", err)
	}
	// ほかの番号に、書き換える前の値を当てても通さない
	if commentOnlyRewrite(64, commentOnlyRewrites[65]) {
		t.Error("書き換えていない番号に、前の値を認めました")
	}
}
