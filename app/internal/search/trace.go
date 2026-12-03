package search

import (
	"context"
	"log/slog"
	"os"
	"sort"
	"strconv"
	"time"
)

// ---------------------------------------------------------------------------
// 遅い検索の内訳（どこに時間がかかっているかを、憶測でなく数字で見るため）
//
//   - GYOMU_SEARCH_TRACE_MS に 1 以上を入れると、その ms を超えた検索の段階ごとの時間をログ（INFO）に書く。
//     入れないときは何もしない（ふだんは止まっている）。
//   - 検索語・件名・本文は書かない。書くのは時間と件数だけ。
// ---------------------------------------------------------------------------

// traceThreshold は、内訳を書く下限（0 なら書かない）。起動のときに 1 度だけ読む。
var traceThreshold = func() time.Duration {
	ms, err := strconv.Atoi(os.Getenv("GYOMU_SEARCH_TRACE_MS"))
	if err != nil || ms <= 0 {
		return 0
	}
	return time.Duration(ms) * time.Millisecond
}()

// trace は、1 回の検索の段階ごとの時間。
type trace struct {
	start time.Time
	// wait は、同時に動かす検索の枠が空くのを待った時間
	wait time.Duration
	// flush は、変更を索引に反映した時間
	flush time.Duration
	// candQuery は、索引の照合（FTS）と doc を引いて読み出す時間。candSort は、Go での並べ替え
	candQuery, candSort time.Duration
	// authorize は、業務の DB で見る権限を確かめる時間（種類ごとの合計）。present は、1 ページ分の結果を作る時間
	authorize, present time.Duration
	// cands は索引から出した候補の数、allowed は見てよいと確かめた数
	cands, allowed int
	// perKind は、種類ごとの（候補の数・見てよい数・確かめた時間）
	perKind map[string]*kindTrace
}

type kindTrace struct {
	cands, allowed int
	authorize      time.Duration
	bySet          bool
}

type traceKey struct{}

// newTrace は、内訳を書く設定のときだけ trace を作る（そうでなければ nil）。
func newTrace() *trace {
	if traceThreshold <= 0 {
		return nil
	}
	return &trace{start: time.Now(), perKind: map[string]*kindTrace{}}
}

func withTrace(ctx context.Context, t *trace) context.Context {
	if t == nil {
		return ctx
	}
	return context.WithValue(ctx, traceKey{}, t)
}

func traceFrom(ctx context.Context) *trace {
	t, _ := ctx.Value(traceKey{}).(*trace)
	return t
}

func (t *trace) kind(name string) *kindTrace {
	if t == nil {
		return nil
	}
	k := t.perKind[name]
	if k == nil {
		k = &kindTrace{}
		t.perKind[name] = k
	}
	return k
}

// mark は、いま（内訳を書く設定のときだけ）。書かない設定では、時計を読まない。
func (t *trace) mark() time.Time {
	if t == nil {
		return time.Time{}
	}
	return time.Now()
}

// 段階ごとの足し込み（t が nil のときは何もしない）。
func (t *trace) addWait(from time.Time) {
	if t != nil {
		t.wait += time.Since(from)
	}
}

func (t *trace) addFlush(from time.Time) {
	if t != nil {
		t.flush += time.Since(from)
	}
}

func (t *trace) addCandQuery(from time.Time) {
	if t != nil {
		t.candQuery += time.Since(from)
	}
}

func (t *trace) addCandSort(from time.Time) {
	if t != nil {
		t.candSort += time.Since(from)
	}
}

func (t *trace) addPresent(from time.Time) {
	if t != nil {
		t.present += time.Since(from)
	}
}

// addAuthorize は、1 つの種類の見る権限の確かめ（時間と件数）を足す。
func (t *trace) addAuthorize(name string, from time.Time, cands, allowed int, bySet bool) {
	if t == nil {
		return
	}
	d := time.Since(from)
	t.authorize += d
	k := t.kind(name)
	k.authorize += d
	k.cands, k.allowed, k.bySet = cands, allowed, bySet
	t.allowed += allowed
}

// addCandidates は、索引から出した候補の数を足す。
func (t *trace) addCandidates(n int) {
	if t != nil {
		t.cands += n
	}
}

func ms(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }

// log は、しきい値を超えていれば内訳を書く（検索語は書かない）。
func (t *trace) log(groups int) {
	if t == nil {
		return
	}
	total := time.Since(t.start)
	if total < traceThreshold {
		return
	}
	names := make([]string, 0, len(t.perKind))
	for n := range t.perKind {
		names = append(names, n)
	}
	sort.Slice(names, func(i, j int) bool { return t.perKind[names[i]].authorize > t.perKind[names[j]].authorize })
	kinds := make([]any, 0, len(names))
	for _, n := range names[:min(5, len(names))] {
		k := t.perKind[n]
		kinds = append(kinds, slog.Group(n, "cands", k.cands, "allowed", k.allowed, "auth_ms", ms(k.authorize), "by_set", k.bySet))
	}
	slog.Info("検索の内訳（遅い検索）",
		"total_ms", ms(total), "wait_ms", ms(t.wait), "flush_ms", ms(t.flush),
		"cand_query_ms", ms(t.candQuery), "cand_sort_ms", ms(t.candSort),
		"authorize_ms", ms(t.authorize), "present_ms", ms(t.present),
		"candidates", t.cands, "allowed", t.allowed, "groups", groups,
		slog.Group("kinds", kinds...))
}
