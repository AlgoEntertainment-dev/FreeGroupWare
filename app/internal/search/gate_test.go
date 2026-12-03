package search

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

// 枠が空いていれば、待たずに通ること。
func TestGateAdmitsUpToSlots(t *testing.T) {
	g := newAdmitGate(2)
	ctx := context.Background()
	r1, err := g.admit(ctx)
	if err != nil {
		t.Fatal(err)
	}
	r2, err := g.admit(ctx)
	if err != nil {
		t.Fatal(err)
	}
	r1()
	r2()
	if len(g.slots) != 0 {
		t.Fatalf("枠が返っていません: %d", len(g.slots))
	}
}

// 待っても時間切れになる見込みなら、待たせずに断ること（ErrBusy）。
func TestGateRefusesWhenQueueIsFull(t *testing.T) {
	g := newAdmitGate(1)
	g.maxWait = 2 * time.Second
	g.serviceNs.Store(int64(time.Second)) // 1 回 1 秒かかる台。2 人並んだ先は、待っても 2 秒を超える
	ctx := context.Background()
	release, err := g.admit(ctx)
	if err != nil {
		t.Fatal(err)
	}

	// 上限まで並ばせる
	var wg sync.WaitGroup
	started := make(chan struct{}, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			started <- struct{}{}
			if r, err := g.admit(ctx); err == nil {
				r()
			}
		}()
	}
	for i := 0; i < 2; i++ {
		<-started
	}
	// 2 人が並ぶまで待つ
	for i := 0; i < 200 && g.waiting.Load() < 2; i++ {
		time.Sleep(5 * time.Millisecond)
	}
	if g.waiting.Load() != 2 {
		t.Fatalf("並んでいる数が違います: %d", g.waiting.Load())
	}
	t0 := time.Now()
	if _, err := g.admit(ctx); !errors.Is(err, ErrBusy) {
		t.Fatalf("あふれたのに断りません: %v", err)
	}
	if d := time.Since(t0); d > time.Second {
		t.Errorf("断るのに待たせています: %v", d)
	}
	release()
	wg.Wait()
}

// 待ち時間の上限を過ぎたら断ること。
func TestGateRefusesAfterMaxWait(t *testing.T) {
	g := newAdmitGate(1)
	g.maxWait = 80 * time.Millisecond
	release, err := g.admit(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	t0 := time.Now()
	if _, err := g.admit(context.Background()); !errors.Is(err, ErrBusy) {
		t.Fatalf("待ち時間を過ぎたのに断りません: %v", err)
	}
	if d := time.Since(t0); d < 50*time.Millisecond || d > 2*time.Second {
		t.Errorf("待った長さが決まりと違います: %v", d)
	}
}

// 待ち行列に並べる**件数**の上限（hardCap）を超えたら、時間の見積もりに関わらず、待たせずに断ること。
func TestGateRefusesOverQueueCount(t *testing.T) {
	g := newAdmitGate(1)
	g.maxWait = 10 * time.Second
	g.hardCap = 3
	// 1 回にかかる時間をとても短くして、「時間の見積もり」では断らないようにする（件数の上限だけを見る）
	g.serviceNs.Store(int64(time.Microsecond))

	release, err := g.admit(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var wg sync.WaitGroup
	for i := 0; i < 3; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if r, err := g.admit(ctx); err == nil {
				r()
			}
		}()
	}
	for i := 0; i < 400 && g.waiting.Load() < 3; i++ {
		time.Sleep(5 * time.Millisecond)
	}
	if g.waiting.Load() != 3 {
		t.Fatalf("並んでいる数が違います: %d", g.waiting.Load())
	}
	t0 := time.Now()
	if _, err := g.admit(context.Background()); !errors.Is(err, ErrBusy) {
		t.Fatalf("件数の上限を超えたのに断りません: %v", err)
	}
	if d := time.Since(t0); d > time.Second {
		t.Errorf("断るのに待たせています: %v", d)
	}
	if n := g.waiting.Load(); n != 3 {
		t.Errorf("断った要求が待ち行列に残っています: %d", n)
	}
	if len(g.slots) != 1 {
		t.Errorf("断った要求が枠を取っています: %d", len(g.slots))
	}
	cancel()
	release()
	wg.Wait()
}

// 待っているあいだに取り消し・時間切れになったら、待ち行列と枠が解放されること
// （次に来た要求が、ふつうに通る）。
func TestGateFreesQueueAndSlotAfterCancel(t *testing.T) {
	g := newAdmitGate(1)
	g.maxWait = 50 * time.Millisecond
	g.serviceNs.Store(int64(time.Microsecond))
	release, err := g.admit(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	// 1 人は取り消しで抜け、1 人は待ち時間の上限で抜ける
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 2)
	go func() { _, err := g.admit(ctx); done <- err }()
	go func() { _, err := g.admit(context.Background()); done <- err }()
	time.Sleep(10 * time.Millisecond)
	cancel()
	for i := 0; i < 2; i++ {
		select {
		case err := <-done:
			if err == nil {
				t.Fatal("枠が空いていないのに通りました")
			}
		case <-time.After(3 * time.Second):
			t.Fatal("待つのをやめません")
		}
	}
	for i := 0; i < 200 && g.waiting.Load() != 0; i++ {
		time.Sleep(5 * time.Millisecond)
	}
	if n := g.waiting.Load(); n != 0 {
		t.Fatalf("待ち行列が解放されていません: %d", n)
	}
	release()
	if len(g.slots) != 0 {
		t.Fatalf("枠が解放されていません: %d", len(g.slots))
	}
	// あとから来た要求は、ふつうに通る
	r2, err := g.admit(context.Background())
	if err != nil {
		t.Fatalf("解放したのに通りません: %v", err)
	}
	r2()
}

// 利用者が画面を離れた（context を止めた）ら、待つのをやめること。
func TestGateStopsWaitingWhenCancelled(t *testing.T) {
	g := newAdmitGate(1)
	g.maxWait = 10 * time.Second
	release, err := g.admit(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := g.admit(ctx)
		done <- err
	}()
	time.Sleep(20 * time.Millisecond)
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("取り消しで抜けません: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("取り消しても待ち続けています")
	}
}
