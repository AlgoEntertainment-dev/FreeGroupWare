package search

import (
	"context"
	"database/sql"
	"os"
	"testing"
	"time"
)

// ---------------------------------------------------------------------------
// 索引の側の内訳を測る。すでにある索引のファイルを読むだけで、データは作らない。
//
//	GYOMU_SEARCH_DIAG_INDEX=<index-000001.db の場所> GYOMU_SEARCH_DIAG_Q=計測 \
//	  go test ./internal/search/ -run TestSearchIndexBreakdown -v
//
// 出すもの: 語に当たる行を数えるだけ（FTS の照合そのもの）・候補を出す問い合わせ（FTS＋doc）・実行計画。
// ---------------------------------------------------------------------------

func TestSearchIndexBreakdown(t *testing.T) {
	path := os.Getenv("GYOMU_SEARCH_DIAG_INDEX")
	if path == "" {
		t.Skip("GYOMU_SEARCH_DIAG_INDEX に索引のファイルを指定したときだけ動かします")
	}
	text := os.Getenv("GYOMU_SEARCH_DIAG_Q")
	if text == "" {
		text = "計測"
	}
	ctx := context.Background()
	db, err := sql.Open("sqlite", indexDSN(path, dsnRead))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	db.SetMaxOpenConns(1)

	ix := &indexDB{path: path, r: db}
	tbl := &kindTable{byName: map[string]int64{}, byID: map[int64]string{}}
	rows, err := db.QueryContext(ctx, `SELECT id, name FROM kind`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var id int64
		var name string
		if err := rows.Scan(&id, &name); err != nil {
			t.Fatal(err)
		}
		tbl.byName[name], tbl.byID[id] = id, name
	}
	_ = rows.Close()
	ix.kinds.Store(tbl)

	q, err := ParseQuery(text)
	if err != nil {
		t.Fatal(err)
	}
	var kinds []*Kind
	for _, k := range Kinds() {
		if _, ok := tbl.byName[k.Name]; ok {
			kinds = append(kinds, k)
		}
	}
	query, args, _ := candidateQuery(ix, q, kinds, Filters{})

	// 1) 語に当たる行を数えるだけ（doc を引かない。FTS の照合そのもの）
	tri, bi := q.trigramMatch(), q.bigramMatch()
	var match string
	var margs []any
	switch {
	case tri != "" && bi != "":
		match = `SELECT rowid AS id FROM fts WHERE fts MATCH ? INTERSECT SELECT rowid FROM fts2 WHERE fts2 MATCH ?`
		margs = []any{tri, bi}
	case tri != "":
		match, margs = `SELECT rowid AS id FROM fts WHERE fts MATCH ?`, []any{tri}
	default:
		match, margs = `SELECT rowid AS id FROM fts2 WHERE fts2 MATCH ?`, []any{bi}
	}

	timeIt := func(name string, n int, run func() int) {
		t.Helper()
		var best, sum time.Duration
		var got int
		for i := 0; i < n; i++ {
			t0 := time.Now()
			got = run()
			d := time.Since(t0)
			sum += d
			if best == 0 || d < best {
				best = d
			}
		}
		t.Logf("%s: 平均 %.2fms・最短 %.2fms（%d 行）", name, float64(sum.Microseconds())/1000/float64(n), float64(best.Microseconds())/1000, got)
	}

	countOf := func(sqlText string, a []any) int {
		rs, err := db.QueryContext(ctx, sqlText, a...)
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for rs.Next() {
			n++
		}
		if err := rs.Err(); err != nil {
			t.Fatal(err)
		}
		_ = rs.Close()
		return n
	}

	timeIt("FTS の照合だけ（rowid を読むまで）", 5, func() int { return countOf(match, margs) })
	timeIt("候補（FTS＋doc を引く。いまの形）", 5, func() int { return countOf(query, args) })

	// doc の引き方を変えた形（どれが速いかを実測で選ぶため）
	kindIDs := ""
	kargs := []any{}
	for _, k := range kinds {
		if id, ok := tbl.byName[k.Name]; ok {
			if kindIDs != "" {
				kindIDs += ","
			}
			kindIDs += "?"
			kargs = append(kargs, id)
		}
	}
	variants := []struct {
		name string
		s    string
		a    []any
	}{
		{"doc を外側にして、当たった rowid を絞り込みに使う",
			`SELECT d.kind_id, d.rec_id, d.ord FROM doc d WHERE d.id IN (` + match + `) AND d.kind_id IN (` + kindIDs + `) AND d.deleted = 0`,
			append(append([]any{}, margs...), kargs...)},
		{"結合の順を SQLite に任せる",
			`SELECT d.kind_id, d.rec_id, d.ord FROM (` + match + `) m JOIN doc d ON d.id = m.id WHERE d.kind_id IN (` + kindIDs + `) AND d.deleted = 0`,
			append(append([]any{}, margs...), kargs...)},
	}
	for _, v := range variants {
		timeIt(v.name, 5, func() int { return countOf(v.s, v.a) })
		rs, err := db.QueryContext(ctx, `EXPLAIN QUERY PLAN `+v.s, v.a...)
		if err != nil {
			t.Fatal(err)
		}
		for rs.Next() {
			var id, parent, notUsed int
			var detail string
			if err := rs.Scan(&id, &parent, &notUsed, &detail); err != nil {
				t.Fatal(err)
			}
			t.Logf("  実行計画[%s]: %s", v.name, detail)
		}
		_ = rs.Close()
	}

	// 2) 実行計画
	for _, pair := range []struct {
		name string
		s    string
		a    []any
	}{{"FTS の照合だけ", match, margs}, {"候補（FTS＋doc）", query, args}} {
		rs, err := db.QueryContext(ctx, `EXPLAIN QUERY PLAN `+pair.s, pair.a...)
		if err != nil {
			t.Fatal(err)
		}
		for rs.Next() {
			var id, parent, notUsed int
			var detail string
			if err := rs.Scan(&id, &parent, &notUsed, &detail); err != nil {
				t.Fatal(err)
			}
			t.Logf("実行計画[%s]: %s", pair.name, detail)
		}
		_ = rs.Close()
	}
}
