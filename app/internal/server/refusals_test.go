package server

import (
	"sync"
	"testing"
	"time"
)

// 断った要求は 1 件ずつ書かず、数え始めてから決まった間隔のあとに、そのあいだの数を 1 行だけ書く。起動からの数は死活の確かめに残す。
// 閉じるときは、まだ書いていない数を書く。
func TestRefusalStatsWritesOneSummaryPerInterval(t *testing.T) {
	r := newRefusalStats(30 * time.Millisecond)
	var mu sync.Mutex
	var lines []map[string]int64
	r.write = func(_ time.Time, c map[string]int64) {
		mu.Lock()
		lines = append(lines, c)
		mu.Unlock()
	}
	written := func() int {
		mu.Lock()
		defer mu.Unlock()
		return len(lines)
	}
	for i := 0; i < 100; i++ {
		r.note("migration_redeem.migration_code_invalid")
	}
	r.note("trial_access.wrong_code")
	if n := written(); n != 0 {
		t.Fatalf("間隔の前に %d 行書きました（1 件ずつ書いています）", n)
	}
	for end := time.Now().Add(3 * time.Second); written() == 0 && time.Now().Before(end); {
		time.Sleep(5 * time.Millisecond)
	}
	time.Sleep(60 * time.Millisecond) // 2 行目を書かないこと（数えていないあいだは書かない）
	mu.Lock()
	if len(lines) != 1 || lines[0]["migration_redeem.migration_code_invalid"] != 100 || lines[0]["trial_access.wrong_code"] != 1 {
		t.Fatalf("まとめの行: %v（1 行・100 と 1 のはず）", lines)
	}
	mu.Unlock()
	r.note("migration_session.migration_unauthorized")
	r.stop()
	mu.Lock()
	if len(lines) != 2 || len(lines[1]) != 1 || lines[1]["migration_session.migration_unauthorized"] != 1 {
		t.Errorf("閉じるときのまとめ: %v", lines)
	}
	mu.Unlock()
	snap := r.snapshot()
	if snap["migration_redeem.migration_code_invalid"] != 100 || snap["trial_access.wrong_code"] != 1 || snap["migration_session.migration_unauthorized"] != 1 {
		t.Errorf("起動からの数: %v", snap)
	}
	if got := refusalCountsText(map[string]int64{"b": 2, "a": 1}); got != "a=1 b=2" {
		t.Errorf("まとめの文: %q", got)
	}
}
