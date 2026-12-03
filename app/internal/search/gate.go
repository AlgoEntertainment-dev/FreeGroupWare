package search

import (
	"context"
	"errors"
	"runtime"
	"sync/atomic"
	"time"
)

// ---------------------------------------------------------------------------
// 同時に動かす検索の数の枠
//
// 同時に動かしすぎると、SQLite の中の鍵で待ち合って全体が遅くなるので、いちどに動かす検索は CPU の数までにする。
// 越えた分は来た順に待つが、待たせ方に上限を置く:
//   - 待ち行列の上限: いま並んでいる数と、直近の 1 回にかかった時間から待ち時間を見積もり、maxWait を超えるようなら、
//     待たせずに断る（利用者に分かる文で。「待たせたあげく時間切れ」にしない）。数だけで決めないのは、
//     1 回にかかる時間が、同じ台のほかの会社の込み具合で何倍も変わるため
//   - 待てる長さの上限（maxWait）。見積もりが外れて長引いたときの止め
//   - 取り消し（利用者が画面を離れた・要求が切れた）は、待っているあいだも、走っているあいだも効く
//     （待ちは context で抜け、走っている問い合わせは QueryContext の context で止まる）
//
// この枠は、そのアプリ（＝ 1 つの会社）の中だけの決まり。**アプリの中の制限は、その会社の中にしか効かない。**
// ホスト全体の制限には、共通の受付かプロセス間の連携が要る。今回は測定の結果を踏まえて導入を見送った
//。
// ---------------------------------------------------------------------------

// ErrBusy は、いま混んでいて検索を受け付けられないこと（待っても時間切れになる見込み・待ち時間が長すぎた）。
var ErrBusy = errors.New("いま検索が混み合っています")

const (
	// maxWait は、枠が空くのを待つ長さの上限。
	// 数え始めは「枠が空いていないと分かって、待ち行列に並んだところ」（admit の中）。
	maxWait = 5 * time.Second
	// firstService は、1 回にかかる時間がまだ分からないときに使う見積もり
	firstService = 50 * time.Millisecond
	// hardWaitCap は、**待ち行列に並べる要求の数**の上限（時間の見積もりとは別の、件数そのものの上限）。
	// これを超えた要求は、待たせず・**処理を始めず**に断る（ErrBusy → 503 search_busy）。
	// 512 にしたのは、2 vCPU・枠 2 本の台で 1 社 200 人が同時に探しても断らずに返せている（p50 1.6 秒）一方、
	// 700 人では時間の見積もりの方が先に効く（98% を断る）ため、件数の上限は「見積もりが効かないときの止め」として、
	// その間より上に置けばよいから。時間の見積もりと、この件数の上限の、どちらか先に当たった方で断る。
	hardWaitCap = 512
	// serviceSmooth は、1 回にかかる時間のならし方（大きいほどゆっくり動く）
	serviceSmooth = 8
)

// maxTotal は、1 回の検索の、**待ち時間＋処理時間**の上限（これを過ぎたら、走っている問い合わせも止める）。
// 数え始めは「検索の入り口（Service.Search）に入ったところ」で、枠を待つ前。つまり **待っていた時間も、この 30 秒に入る**。
// var にしてあるのは、試験で短くするため（ふだんは 30 秒のまま）。
var maxTotal = 30 * time.Second

// admitGate は、同時に動かす検索の数の枠と、その待ち行列。
type admitGate struct {
	slots   chan struct{}
	maxWait time.Duration
	// hardCap は、待ち行列に並べる要求の数の上限（hardWaitCap）。超えた要求は、処理を始めずに断る
	hardCap int64
	waiting atomic.Int64
	// serviceNs は、枠を持っていた時間（＝ 1 回の検索そのものにかかった時間）のならした値
	serviceNs atomic.Int64
}

func newAdmitGate(n int) *admitGate {
	g := &admitGate{slots: make(chan struct{}, n), maxWait: maxWait, hardCap: hardWaitCap}
	g.serviceNs.Store(int64(firstService))
	return g
}

// searchConns は、同時に動かす検索の数（CPU の数。2〜32）。
// 2 つの CPU の台では、4 本まで動かすより 2 本に絞る方が、待ち時間を入れた応答時間の後ろの方（95%・99%）が短くなる
// （2 vCPU・8 社・重い語の同時検索で、95% 477〜495ms → 398〜419ms・99% 543〜566ms → 431〜446ms。毎秒の件数は落ちない）。
func searchConns() int {
	return min(max(runtime.GOMAXPROCS(0), 2), 32)
}

// estimate は、いま並ぶとどれくらい待つかの見積もり（並んでいる数 ÷ 枠の数 × 1 回にかかる時間）。
func (g *admitGate) estimate(waiting int64) time.Duration {
	slots := int64(cap(g.slots))
	if slots < 1 {
		slots = 1
	}
	return time.Duration((waiting + slots - 1) / slots * g.serviceNs.Load())
}

// admit は、枠を取る（空いていなければ、上の決まりの中で待つ）。返した関数で枠を返す。
func (g *admitGate) admit(ctx context.Context) (func(), error) {
	select {
	case g.slots <- struct{}{}:
		return g.hold(), nil
	case <-ctx.Done():
		return nil, ctx.Err()
	default:
	}
	// 空いていない。待ち行列に並ぶ。
	// 断るのは、(1) 並んでいる数が上限（hardCap）を超えた、(2) 待っても時間切れになる見込み、のどちらか。
	// どちらの場合も、**枠を取らず・処理を始めずに**断る（待たせたあげく時間切れ、にしない）
	n := g.waiting.Add(1)
	if n > g.hardCap || g.estimate(n) > g.maxWait {
		g.waiting.Add(-1)
		return nil, ErrBusy
	}
	defer g.waiting.Add(-1)
	t := time.NewTimer(g.maxWait)
	defer t.Stop()
	select {
	case g.slots <- struct{}{}:
		return g.hold(), nil
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-t.C:
		return nil, ErrBusy
	}
}

// hold は、枠を返す関数を作る（返すときに、1 回にかかった時間をならして覚える）。
func (g *admitGate) hold() func() {
	start := time.Now()
	return func() {
		<-g.slots
		old := g.serviceNs.Load()
		g.serviceNs.Store(old + (int64(time.Since(start))-old)/serviceSmooth)
	}
}
