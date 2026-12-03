package server

// 認証の無い要求・認証の通らなかった要求を断った数。
//
// 招待の合言葉の失敗・上限で断った要求などは、業務の DB（操作履歴を含む）に 1 件ずつ残さない。メモリーの中で種類ごとに数え、
//   - アプリのログへ、まとめて 1 行だけ書く（数え始めてから refusalSummaryEvery のあと。そのあいだに増えた数。1 件ずつは書かない）
//   - 死活の確かめ（/api/health・/healthz）の refusals に、起動からの数を出す
//
// 種類の名前は、このアプリが決めたもの（誤りの種類の名前など）だけにする。送信元・番号・ログイン ID など、接続元が決められる文は数に入れない。
// 認証の通った正しい操作（招待で参加したなど）は、これまでどおり操作履歴に残す。

import (
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"
)

// refusalSummaryEvery は、断った数をまとめてログに書く間隔（数え始めてから、この長さのあとに 1 行）。
const refusalSummaryEvery = 10 * time.Minute

// refusalStats は、断った要求の数（種類ごと）。
type refusalStats struct {
	mu        sync.Mutex
	every     time.Duration
	total     map[string]int64 // 起動からの数
	pending   map[string]int64 // まだログに書いていない数
	since     time.Time        // pending を数え始めた時刻
	scheduled bool
	timer     *time.Timer
	now       func() time.Time
	// write は、まとめの 1 行を書く口（試験で差し替える）
	write func(since time.Time, counts map[string]int64)
}

func newRefusalStats(every time.Duration) *refusalStats {
	return &refusalStats{every: every, total: map[string]int64{}, pending: map[string]int64{}, now: time.Now, write: logRefusalSummary}
}

// note は、断った要求を 1 つ数える（kind は、このアプリが決めた種類の名前だけ）。
func (r *refusalStats) note(kind string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.total[kind]++
	if len(r.pending) == 0 {
		r.since = r.now()
	}
	r.pending[kind]++
	if !r.scheduled {
		r.scheduled = true
		r.timer = time.AfterFunc(r.every, r.flush)
	}
}

// flush は、まだログに書いていない数を、まとめて 1 行だけ書く（無ければ何もしない）。
func (r *refusalStats) flush() {
	if r == nil {
		return
	}
	r.mu.Lock()
	pending, since := r.pending, r.since
	r.pending, r.scheduled, r.timer = map[string]int64{}, false, nil
	r.mu.Unlock()
	if len(pending) > 0 {
		r.write(since, pending)
	}
}

// stop は、書いていない数を書き、次のまとめの予定を止める（サーバーを閉じるとき）。
func (r *refusalStats) stop() {
	if r == nil {
		return
	}
	r.mu.Lock()
	if r.timer != nil {
		r.timer.Stop()
	}
	r.mu.Unlock()
	r.flush()
}

// snapshot は、起動からの数（死活の確かめ）。
func (r *refusalStats) snapshot() map[string]int64 {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.total) == 0 {
		return nil
	}
	out := make(map[string]int64, len(r.total))
	for k, v := range r.total {
		out[k] = v
	}
	return out
}

// refusalCountsText は、数を「種類=数」の並び（種類の名前の順）にする。
func refusalCountsText(counts map[string]int64) string {
	keys := make([]string, 0, len(counts))
	for k := range counts {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%s=%d", k, counts[k]))
	}
	return strings.Join(parts, " ")
}

func logRefusalSummary(since time.Time, counts map[string]int64) {
	var n int64
	for _, v := range counts {
		n += v
	}
	slog.Warn("認証の無い要求・認証の通らなかった要求を断りました（まとめ。1 件ずつは DB にもログにも残しません）",
		"since", since.UTC().Format(time.RFC3339), "total", n, "counts", refusalCountsText(counts))
}
