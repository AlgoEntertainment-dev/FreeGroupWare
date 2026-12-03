package server_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"testing"
	"time"

	"gyomu/app/internal/trash"
)

// まとめての削除と完全削除の性能（GYOMU_PERF=1 のときだけ）。
// お客様 1,000 件（担当者つき）を、まとめての削除（1 回 200 件まで）でごみ箱へ入れて検索から消えることを確かめ、
// ごみ箱から完全に削除（200 件ずつの処理）して、行と索引から消えることを、時間とあわせて確かめる。
// 結果は GYOMU_PERF_TRASH_OUT（JSON）にも書く。
func TestTrashBulkPerformance(t *testing.T) {
	if os.Getenv("GYOMU_PERF") == "" {
		t.Skip("GYOMU_PERF=1 のときだけ動かす（性能の確かめ）")
	}
	const total, batch = 1000, 200
	e := newTrashEnv(t)
	seedStart := time.Now()
	ids := make([]int64, 0, total)
	for i := 0; i < total; i++ {
		id, _ := e.customer(t)
		ids = append(ids, id)
	}
	seedSec := time.Since(seedStart).Seconds()

	// count は、管理者が「ごみ箱商事」でお客様を探したときの件数。
	count := func(includeDeleted bool) (int, time.Duration) {
		var out struct {
			Groups []struct {
				Total int `json:"total"`
			} `json:"groups"`
		}
		t0 := time.Now()
		e.admin.do("POST", "/api/search", map[string]any{"q": "ごみ箱商事", "kinds": []string{"customer"},
			"filters": map[string]any{"include_deleted": includeDeleted}}).decode(t, &out)
		n := 0
		for _, g := range out.Groups {
			n += g.Total
		}
		return n, time.Since(t0)
	}
	if n, _ := count(false); n != total {
		t.Fatalf("削除の前の検索: %d 件（%d 件のはず）", n, total)
	}

	type round struct {
		Items    int     `json:"items"`
		CheckMS  float64 `json:"check_ms"`
		DeleteMS float64 `json:"delete_ms"`
	}
	var rounds []round
	var trashIDs []int64
	bulkStart := time.Now()
	for off := 0; off < total; off += batch {
		items := []map[string]any{}
		for _, id := range ids[off:min(off+batch, total)] {
			items = append(items, map[string]any{"kind": trash.KindCustomer, "id": id})
		}
		t0 := time.Now()
		var pv struct {
			Token    string            `json:"token"`
			ToDelete []json.RawMessage `json:"to_delete"`
		}
		e.admin.do("POST", "/api/trash/bulk-check", map[string]any{"items": items}).decode(t, &pv)
		if pv.Token == "" || len(pv.ToDelete) != len(items) {
			t.Fatalf("まとめての削除の確かめ: 消せるもの %d 件（%d 件のはず）", len(pv.ToDelete), len(items))
		}
		t1 := time.Now()
		res := e.admin.do("POST", "/api/trash/bulk", map[string]any{"items": items, "token": pv.Token, "reason": "性能の確かめ"})
		if res.status != http.StatusOK {
			t.Fatalf("まとめて削除できません: %d %s", res.status, res.errorMessage())
		}
		var done struct {
			Deleted []struct {
				TrashItemID int64 `json:"trash_item_id"`
			} `json:"deleted"`
			Failed []json.RawMessage `json:"failed"`
		}
		res.decode(t, &done)
		if len(done.Deleted) != len(items) || len(done.Failed) != 0 {
			t.Fatalf("まとめての削除の結果: 削除 %d 件・失敗 %d 件（%d 件のはず）", len(done.Deleted), len(done.Failed), len(items))
		}
		for _, d := range done.Deleted {
			trashIDs = append(trashIDs, d.TrashItemID)
		}
		rounds = append(rounds, round{Items: len(items), CheckMS: ms(t1.Sub(t0)), DeleteMS: ms(time.Since(t1))})
	}
	bulkSec := time.Since(bulkStart).Seconds()
	if n := e.one(t, `SELECT COUNT(*) FROM customer WHERE deleted_at IS NOT NULL`); n != total {
		t.Errorf("ごみ箱に入ったお客様: %d 件（%d 件のはず）", n, total)
	}
	afterTrash, searchAfterTrash := count(false)
	if afterTrash != 0 {
		t.Errorf("ごみ箱へ入れたのに、検索に %d 件出ます", afterTrash)
	}
	if n, _ := count(true); n != total {
		t.Errorf("「削除済みを含む」の検索: %d 件（%d 件のはず）", n, total)
	}

	type purgeRound struct {
		Items int     `json:"items"`
		MS    float64 `json:"ms"`
	}
	var purges []purgeRound
	purgeStart := time.Now()
	for off, n := 0, 0; off < len(trashIDs); off, n = off+batch, n+1 {
		part := trashIDs[off:min(off+batch, len(trashIDs))]
		t0 := time.Now()
		job := e.purge(t, part, fmt.Sprintf("job-perf-%04d", n))
		if job.State != "done" || job.Purged != len(part) {
			t.Fatalf("完全削除の処理: %+v（%d 件のはず）", job, len(part))
		}
		purges = append(purges, purgeRound{Items: len(part), MS: ms(time.Since(t0))})
	}
	purgeSec := time.Since(purgeStart).Seconds()
	if n := e.one(t, `SELECT COUNT(*) FROM customer WHERE name LIKE 'ごみ箱商事%'`); n != 0 {
		t.Errorf("完全に削除したのに、お客様の行が %d 件残っています", n)
	}
	if n := e.one(t, `SELECT COUNT(*) FROM customer_contact WHERE name LIKE '担当%'`); n != 0 {
		t.Errorf("完全に削除したのに、担当者の行が %d 件残っています", n)
	}
	if n, _ := count(true); n != 0 {
		t.Errorf("完全に削除したのに、「削除済みを含む」の検索に %d 件出ます", n)
	}

	rep := map[string]any{
		"records": total, "batch": batch, "seed_seconds": seedSec,
		"bulk_seconds": bulkSec, "bulk_rounds": rounds, "search_after_trash_ms": ms(searchAfterTrash),
		"purge_seconds": purgeSec, "purge_rounds": purges,
	}
	t.Logf("お客様 %d 件: まとめての削除 %.2f 秒（%d 回）・直後の検索 %.0fms・完全削除 %.2f 秒（%d 回）",
		total, bulkSec, len(rounds), ms(searchAfterTrash), purgeSec, len(purges))
	if out := os.Getenv("GYOMU_PERF_TRASH_OUT"); out != "" {
		b, _ := json.MarshalIndent(rep, "", "  ")
		if err := os.WriteFile(out, b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func ms(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }
