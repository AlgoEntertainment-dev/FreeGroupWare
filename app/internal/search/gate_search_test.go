package search

import (
	"context"
	"errors"
	"testing"
	"time"
)

// ---------------------------------------------------------------------------
// 待ち行列の決まりを、検索の入り口（Service.Search）ごしに確かめる。
//   - 上限を超えた要求は、**処理を始めずに**断る
//   - 待っているあいだの取り消し・時間切れで、待ち行列と枠が解放される
//   - **総計 30 秒には、待っていた時間が入る**（数え始めは検索の入り口。枠を待つ前）
//   - 取り消しは、走っている問い合わせ（SQL）まで届く
// ---------------------------------------------------------------------------

// fillGate は、枠をすべて取り、これ以上並べないようにする（返した関数で戻す）。
func fillGate(t *testing.T, s *Service) func() {
	t.Helper()
	n := cap(s.gate.slots)
	releases := make([]func(), 0, n)
	for i := 0; i < n; i++ {
		r, err := s.gate.admit(context.Background())
		if err != nil {
			t.Fatalf("枠を取れません: %v", err)
		}
		releases = append(releases, r)
	}
	return func() {
		for _, r := range releases {
			r()
		}
	}
}

// 待ち行列の上限を超えた要求は、**索引の反映も問い合わせもせずに**断ること（503 search_busy のもと）。
func TestSearchRefusedBeforeAnyWork(t *testing.T) {
	ctx := context.Background()
	w := newAuthWorld(t)
	p := w.principal(t, "admin")

	// 反映待ちの記録を 1 件作る（検索が「始まった」なら、入り口の反映（flush）で索引に入るはず）
	id := insertCustomer(t, w.db, "BUSY1", "横断の確かめ・混み合い")
	if hasDoc(t, w.s, "customer", id) {
		t.Fatal("まだ反映していないのに索引にあります")
	}

	release := fillGate(t, w.s)
	w.s.gate.hardCap = 0 // 件数の上限（並べる数 0）＝ これ以上は並べない

	t0 := time.Now()
	_, err := w.s.Search(ctx, p, Request{Q: "横断"})
	if !errors.Is(err, ErrBusy) {
		release()
		t.Fatalf("混み合っているのに断りません: %v", err)
	}
	if d := time.Since(t0); d > 2*time.Second {
		t.Errorf("断るのに待たせています: %v", d)
	}
	if hasDoc(t, w.s, "customer", id) {
		t.Error("断ったのに、索引への反映（処理）が始まっています")
	}

	// 枠を返せば、ふつうに通り、そこで初めて反映される
	release()
	w.s.gate.hardCap = hardWaitCap
	if _, err := w.s.Search(ctx, p, Request{Q: "横断"}); err != nil {
		t.Fatalf("枠を返したあとに通りません: %v", err)
	}
	if !hasDoc(t, w.s, "customer", id) {
		t.Error("通ったのに反映されていません")
	}
}

// 総計（maxTotal）の数え始めは検索の入り口で、**枠を待っていた時間もそこに入る**こと。
// 枠が空かないまま総計を過ぎたら、枠を待つ上限（maxWait）を待たずに、時間切れで返す。
func TestSearchTotalTimeoutCountsWaiting(t *testing.T) {
	ctx := context.Background()
	w := newAuthWorld(t)
	p := w.principal(t, "admin")

	old := maxTotal
	maxTotal = 300 * time.Millisecond
	defer func() { maxTotal = old }()
	w.s.gate.maxWait = 10 * time.Second // 枠を待つ上限は、総計よりずっと長くする
	w.s.gate.serviceNs.Store(int64(time.Microsecond))

	release := fillGate(t, w.s)
	defer release()

	t0 := time.Now()
	_, err := w.s.Search(ctx, p, Request{Q: "横断"})
	d := time.Since(t0)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("総計の時間切れになりません: %v", err)
	}
	if d < 200*time.Millisecond || d > 5*time.Second {
		t.Errorf("待っていた時間が総計に入っていないようです: %v", d)
	}
	// 時間切れで抜けた要求は、待ち行列に残らない
	for i := 0; i < 200 && w.s.gate.waiting.Load() != 0; i++ {
		time.Sleep(5 * time.Millisecond)
	}
	if n := w.s.gate.waiting.Load(); n != 0 {
		t.Errorf("時間切れの要求が待ち行列に残っています: %d", n)
	}
}

// 利用者が画面を離れた（取り消した）ら、**枠を待っているあいだでも**すぐ抜け、待ち行列が解放されること。
func TestSearchCancelWhileWaitingFreesQueue(t *testing.T) {
	w := newAuthWorld(t)
	p := w.principal(t, "admin")
	w.s.gate.maxWait = 10 * time.Second
	w.s.gate.serviceNs.Store(int64(time.Microsecond))
	release := fillGate(t, w.s)
	defer release()

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := w.s.Search(ctx, p, Request{Q: "横断"})
		done <- err
	}()
	for i := 0; i < 400 && w.s.gate.waiting.Load() == 0; i++ {
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("取り消しで抜けません: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("取り消しても待ち続けています")
	}
	for i := 0; i < 200 && w.s.gate.waiting.Load() != 0; i++ {
		time.Sleep(5 * time.Millisecond)
	}
	if n := w.s.gate.waiting.Load(); n != 0 {
		t.Errorf("取り消した要求が待ち行列に残っています: %d", n)
	}
}

// 取り消しが、走っている問い合わせ（SQL）まで届いていること。
// 検索の各段（候補・見る権限の確かめ 3 とおり・1 ページ分を作る）が、止めた context で必ず止まる。
func TestSearchStagesStopWhenContextCancelled(t *testing.T) {
	ctx := context.Background()
	w := newAuthWorld(t)
	p := w.principal(t, "admin")
	if err := w.s.flush(ctx); err != nil {
		t.Fatal(err)
	}
	k := kindByName("customer")
	ids := w.ids["customer"]

	dead, cancel := context.WithCancel(context.Background())
	cancel()

	// 候補を出す問い合わせ（索引）
	ix := w.s.acquire()
	if ix == nil {
		t.Fatal("索引が開いていません")
	}
	defer ix.release()
	q, err := ParseQuery("横断")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.s.candidates(dead, ix, q, []*Kind{k}, Filters{}); !errors.Is(err, context.Canceled) {
		t.Errorf("候補の問い合わせが止まりません: %v", err)
	}

	// 見る権限の確かめ（1 件ずつ・ID の範囲・見てよい ID の一覧）と、1 ページ分を作るところ
	env, err := w.s.newEnv(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	env.q = w.db.Read()
	env.ctx = dead
	pred, err := env.pred(k)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := w.s.authorizeByProbe(env, k, pred, ids, Filters{}); !errors.Is(err, context.Canceled) {
		t.Errorf("1 件ずつ確かめる問い合わせが止まりません: %v", err)
	}
	if _, _, err := w.s.authorizeByRange(env, k, pred, ids, Filters{}); !errors.Is(err, context.Canceled) {
		t.Errorf("ID の範囲で絞る問い合わせが止まりません: %v", err)
	}
	if mail := kindByName("mail_message"); mail != nil && mail.VisibleIDs != nil {
		if _, _, _, err := w.s.authorizeBySet(env, mail, ids, Filters{}, len(ids)); !errors.Is(err, context.Canceled) {
			t.Errorf("見てよい ID の一覧の問い合わせが止まりません: %v", err)
		}
	}
	if _, err := w.s.present(env, k, q, ids[:min(3, len(ids))], Filters{}); !errors.Is(err, context.Canceled) {
		t.Errorf("1 ページ分を作る問い合わせが止まりません: %v", err)
	}
}

// 取り消しは、検索が走っている最中（枠を取ったあと）にも効くこと。
func TestSearchCancelWhileRunning(t *testing.T) {
	w := newAuthWorld(t)
	p := w.principal(t, "admin")
	if err := w.s.flush(context.Background()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := w.s.Search(ctx, p, Request{Q: "横断"})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("止めた context で検索が止まりません: %v", err)
	}
	if n := w.s.gate.waiting.Load(); n != 0 {
		t.Errorf("待ち行列に残っています: %d", n)
	}
	if len(w.s.gate.slots) != 0 {
		t.Errorf("枠が返っていません: %d", len(w.s.gate.slots))
	}
}
