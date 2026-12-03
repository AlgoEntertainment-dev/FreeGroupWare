package sales_test

import (
	"context"
	"strings"
	"testing"

	"gyomu/app/internal/testfixture"
)

// 見積の「改訂して新しい版がある」の判定（ホーム画面の件数・見積の一覧）は、版の元（parent_quote_id）から
// 子の版を索引で探す。索引が無いと、作成中の見積 1 件ごとに見積をすべて読み直し、見積が数千件あると
// ホーム画面の表示に 1 回 2 秒以上かかった（全体の同時操作の試験で発見。マイグレーション 0029）。
func TestSupersededQuoteLookupUsesTheParentIndex(t *testing.T) {
	db := testfixture.NewDB(t)
	rows, err := db.Read().QueryContext(context.Background(), `EXPLAIN QUERY PLAN
        SELECT COUNT(*) FROM quote q WHERE q.status = 'draft' AND q.deleted_at IS NULL
          AND NOT EXISTS (SELECT 1 FROM quote ch WHERE ch.parent_quote_id = q.id AND ch.deleted_at IS NULL)`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var plan []string
	for rows.Next() {
		var id, parent, notUsed int
		var detail string
		if err := rows.Scan(&id, &parent, &notUsed, &detail); err != nil {
			t.Fatal(err)
		}
		plan = append(plan, detail)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(plan, " / "); !strings.Contains(got, "ix_quote_parent") {
		t.Fatalf("子の版を索引で探していません（見積が増えるとホーム画面が遅くなる）: %s", got)
	}
}
