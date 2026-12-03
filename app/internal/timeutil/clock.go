package timeutil

import (
	"sync"
	"sync/atomic"
	"time"
)

// Clock は「いま」を返す時計。
//
// 業務の日時（打刻・勤怠の締め・採番の期・休暇の付与と期限・期限通知・承認・セッション・操作履歴・
// 背景の処理など）は、すべてプロセスで 1 つの「業務の時計」（Now・NowString・Today）から読む
// 。既定は OS の時計のまま。差し替えるのは、テスト（ManualClock）と、
// 開発・検証のための起動（gyomu -test-clock。OffsetClock）だけ。
type Clock interface {
	Now() time.Time
}

// SystemClock は OS の時計（本番の時計）。
type SystemClock struct{}

// Now は OS の時計のいまを返す。
func (SystemClock) Now() time.Time { return time.Now() }

// ManualClock は手で動かす時計（テスト用）。Set・Advance で動かすまで止まっている。
// 複数の goroutine から使ってよい。
type ManualClock struct {
	mu sync.Mutex
	t  time.Time
}

// NewManualClock は t で止まった時計を作る。
func NewManualClock(t time.Time) *ManualClock { return &ManualClock{t: t} }

// Now は時計のいまを返す。
func (c *ManualClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

// Set は時計を t に合わせる（過去へ戻すこともできる）。
func (c *ManualClock) Set(t time.Time) {
	c.mu.Lock()
	c.t = t
	c.mu.Unlock()
}

// Advance は時計を d だけ進める。
func (c *ManualClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

// OffsetClock は OS の時計に一定のずれを足した時計（開発・検証のための起動で使う）。
// 時間は OS の時計と同じ速さで進む（止まった時計にすると、セッションの期限や背景の処理が進まないため）。
type OffsetClock struct{ Offset time.Duration }

// Now は OS の時計のいまに、ずれを足して返す。
func (c OffsetClock) Now() time.Time { return time.Now().Add(c.Offset) }

type installedClock struct{ c Clock }

// current はプロセスの業務の時計（nil なら OS の時計）。
var current atomic.Pointer[installedClock]

// Use は業務の時計を c に差し替え、元に戻す関数を返す（nil は OS の時計）。
//
// 時計はプロセスで 1 つ（サーバーの API・背景の処理・採番・操作履歴が同じ時計を読む）。
// テストでは戻す関数を t.Cleanup に渡す。並行に動くテスト（t.Parallel）では使わない（t.Setenv と同じ理由）。
// 本番の起動では呼ばない（-test-clock を付けた開発・検証の起動だけ。cmd/gyomu/testclock.go）。
func Use(c Clock) (restore func()) {
	if c == nil {
		c = SystemClock{}
	}
	prev := current.Swap(&installedClock{c: c})
	return func() { current.Store(prev) }
}

// CurrentClock は、いま使っている業務の時計を返す。
func CurrentClock() Clock {
	if p := current.Load(); p != nil {
		return p.c
	}
	return SystemClock{}
}

// TestClockActive は、OS の時計の代わりにテスト用の時計を使っているかを返す
// （画面の「テスト用の時計で動いています」の案内と、起動時の警告に使う）。
func TestClockActive() bool {
	switch CurrentClock().(type) {
	case SystemClock, *SystemClock:
		return false
	}
	return true
}

// Now は業務の時計のいまを UTC で返す。
func Now() time.Time { return CurrentClock().Now().UTC() }
