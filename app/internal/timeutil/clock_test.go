package timeutil

import (
	"sync"
	"testing"
	"time"
)

// 業務の時計（Now・NowString・Today）が、差し替えた時計を読み、戻すと OS の時計に戻ること。
func TestUseSwitchesTheBusinessClockAndRestores(t *testing.T) {
	if TestClockActive() {
		t.Fatal("何もしていないのに、テスト用の時計になっています")
	}
	// 年度末の最後の 1 分（日本時間）
	base := time.Date(2027, 3, 31, 23, 59, 0, 0, JST)
	clk := NewManualClock(base)
	restore := Use(clk)

	if !TestClockActive() {
		t.Fatal("テスト用の時計に差し替えたのに、OS の時計と判定されます")
	}
	if got := Now(); !got.Equal(base) || got.Location() != time.UTC {
		t.Fatalf("Now = %v（想定 %v・UTC）", got, base.UTC())
	}
	if got := NowString(); got != "2027-03-31T14:59:00Z" {
		t.Fatalf("NowString = %s", got)
	}
	if got := Today(JST); got != "2027-03-31" {
		t.Fatalf("Today = %s", got)
	}

	// 2 分進めると、日本時間の日付が変わる（UTC ではまだ 3/31）
	clk.Advance(2 * time.Minute)
	if got := Today(JST); got != "2027-04-01" {
		t.Fatalf("0 時をまたいだあとの Today = %s", got)
	}
	if got := DateIn(Now(), time.UTC); got != "2027-03-31" {
		t.Fatalf("UTC の日付 = %s", got)
	}

	// 入れ子で差し替えても、戻すと外側の時計に戻る
	inner := Use(NewManualClock(time.Date(2028, 2, 29, 12, 0, 0, 0, JST)))
	if got := Today(JST); got != "2028-02-29" {
		t.Fatalf("入れ子の時計の Today = %s", got)
	}
	inner()
	if got := Today(JST); got != "2027-04-01" {
		t.Fatalf("入れ子を戻したあとの Today = %s", got)
	}

	restore()
	if TestClockActive() {
		t.Fatal("戻したのに、テスト用の時計のままです")
	}
	if d := time.Since(Now()); d < -time.Minute || d > time.Minute {
		t.Fatalf("戻したあとの Now が OS の時計から %v ずれています", d)
	}
}

// nil を渡すと OS の時計（本番と同じ）になる。
func TestUseNilMeansSystemClock(t *testing.T) {
	restore := Use(nil)
	defer restore()
	if TestClockActive() {
		t.Fatal("nil（OS の時計）なのに、テスト用の時計と判定されます")
	}
	restoreSys := Use(&SystemClock{})
	defer restoreSys()
	if TestClockActive() {
		t.Fatal("*SystemClock なのに、テスト用の時計と判定されます")
	}
}

// ずれの時計は、OS の時計と同じ速さで進む（止まらない）。
func TestOffsetClockRunsAtRealSpeed(t *testing.T) {
	c := OffsetClock{Offset: 400 * 24 * time.Hour}
	before := time.Now().Add(c.Offset)
	got := c.Now()
	after := time.Now().Add(c.Offset)
	if got.Before(before) || got.After(after) {
		t.Fatalf("ずれの時計 = %v（%v〜%v のはず）", got, before, after)
	}
	restore := Use(c)
	defer restore()
	if !TestClockActive() {
		t.Fatal("ずれの時計なのに、OS の時計と判定されます")
	}
}

// 手で動かす時計は、複数の goroutine から同時に使っても壊れない（サーバーの要求は並行に来る）。
func TestManualClockConcurrentUse(t *testing.T) {
	c := NewManualClock(time.Date(2026, 12, 31, 23, 0, 0, 0, JST))
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 100; j++ {
				c.Advance(time.Second)
				_ = c.Now()
			}
		}()
	}
	wg.Wait()
	want := time.Date(2026, 12, 31, 23, 13, 20, 0, JST) // 800 秒後
	if got := c.Now(); !got.Equal(want) {
		t.Fatalf("800 回進めたあと = %v（想定 %v）", got, want)
	}
	c.Set(want.Add(-time.Hour))
	if got := c.Now(); !got.Equal(want.Add(-time.Hour)) {
		t.Fatalf("過去へ戻したあと = %v", got)
	}
}
