package server_test

import (
	"context"
	"fmt"
	"net/http"
	"sync"
	"testing"
	"time"
)

// 多くの人が同時に探し（同時に動かす数の上限を超える数）、記録が直され続け、作り直しが 2 回あっても、検索の API は 1 回も失敗しない
// （5xx を返さない）。作り直しのあとも、直した記録は、いまの内容で見つかる。
func TestSearchNoServerErrorsDuringRebuildAndUpdates(t *testing.T) {
	w := newSearchWorld(t)
	admin := w.c["admin"]
	doSearch(t, admin, map[string]any{"q": commonTerm})
	var (
		mu   sync.Mutex
		errs []string
		wg   sync.WaitGroup
	)
	fail := func(format string, a ...any) {
		mu.Lock()
		errs = append(errs, fmt.Sprintf(format, a...))
		mu.Unlock()
	}
	stop := make(chan struct{})
	logins := []string{"admin", "empA", "empB", "viewerA", "approverA", "indiv"}
	for i := 0; i < 24; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			c := w.c[logins[i%len(logins)]]
			for n := 0; ; n++ {
				select {
				case <-stop:
					return
				default:
				}
				if r := c.do("POST", "/api/search", map[string]any{"q": commonTerm}); r.status != http.StatusOK {
					fail("%s %d: %d %s", logins[i%len(logins)], n, r.status, r.errorMessage())
				}
			}
		}(i)
	}
	quote := w.rec("qt", "A")
	last := ""
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			note := fmt.Sprintf("%s 更新の確かめ%d", commonTerm, i)
			if _, err := w.h.db.Write().ExecContext(context.Background(), `UPDATE quote SET note = ? WHERE id = ?`, note, quote); err != nil {
				fail("直せません: %v", err)
				continue
			}
			mu.Lock()
			last = note
			mu.Unlock()
			time.Sleep(3 * time.Millisecond)
		}
	}()
	type status struct {
		State      string `json:"state"`
		Generation int64  `json:"generation"`
		Job        *struct {
			Percent int `json:"percent"`
		} `json:"job"`
		LastJob *struct {
			Error string `json:"error"`
		} `json:"last_job"`
	}
	for round := 0; round < 2; round++ {
		var before status
		admin.do("GET", "/api/admin/search/status", nil).decode(t, &before)
		if r := admin.do("POST", "/api/admin/search/reindex", map[string]any{}); r.status != http.StatusAccepted {
			t.Fatalf("作り直しを始められません: %d %s", r.status, r.errorMessage())
		}
		deadline := time.Now().Add(60 * time.Second)
		for {
			var st status
			admin.do("GET", "/api/admin/search/status", nil).decode(t, &st)
			if st.Job == nil && st.Generation > before.Generation {
				if st.State != "ready" || st.LastJob == nil || st.LastJob.Error != "" {
					t.Errorf("作り直しの結果が違います: %+v", st)
				}
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("作り直しが終わりません: %+v", st)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	close(stop)
	wg.Wait()
	for i, e := range errs {
		if i >= 10 {
			t.Errorf("ほか %d 件", len(errs)-10)
			break
		}
		t.Error(e)
	}
	mu.Lock()
	want := last
	mu.Unlock()
	if want == "" {
		t.Fatal("記録を直せていません")
	}
	if !doSearch(t, admin, map[string]any{"q": want[len(commonTerm)+1:]}).has("quote", quote) {
		t.Errorf("作り直しのあと、最後に直した内容（%s）で見つかりません", want)
	}
}
