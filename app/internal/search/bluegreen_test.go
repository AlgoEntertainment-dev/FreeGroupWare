package search

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"testing"
	"time"

	"gyomu/app/internal/modules"
	"gyomu/app/internal/rbac"
	"gyomu/app/internal/store"
	"gyomu/app/internal/testfixture"
)

// 作り直し（新しい世代のファイルに作り、確かめてから切り替える）と、検索の読み取りの接続の確かめ。

const bgTerm = "青緑の試験"

type bgWorld struct {
	db  *store.DB
	dir string
	p   *rbac.Principal
	ids []int64
}

// newBGWorld は、お客様を使う会社（管理者 1 人）と、共通の語を持つお客様 n 件を作る。
func newBGWorld(t *testing.T, n int) *bgWorld {
	t.Helper()
	ctx := context.Background()
	db := testfixture.NewDB(t)
	if _, err := modules.Enable(ctx, db, modules.Customer, true, nil); err != nil {
		t.Fatal(err)
	}
	uid := testfixture.User(t, db, "bgadmin", "管理者", 0, rbac.RoleCodeAdmin)
	p, err := rbac.LoadPrincipal(ctx, db.Read(), uid)
	if err != nil {
		t.Fatal(err)
	}
	w := &bgWorld{db: db, dir: t.TempDir(), p: p}
	for i := 0; i < n; i++ {
		w.ids = append(w.ids, insertCustomer(t, db, fmt.Sprintf("BG%03d", i), bgTerm))
	}
	return w
}

func (w *bgWorld) want() map[int64]bool {
	out := map[int64]bool{}
	for _, id := range w.ids {
		out[id] = true
	}
	return out
}

// bgFind は、語 q で見つかるお客様の ID（1 ページ 50 件まで）と、索引の状況。
func bgFind(ctx context.Context, s *Service, p *rbac.Principal, q string) (map[int64]bool, IndexState, error) {
	res, err := s.Search(ctx, p, Request{Q: q, Kinds: []string{"customer"}, PerPage: 50})
	if err != nil {
		return nil, IndexState{}, err
	}
	out := map[int64]bool{}
	for _, g := range res.Groups {
		for _, it := range g.Items {
			out[it.ID] = true
		}
	}
	return out, res.Index, nil
}

func sameIDs(a, b map[int64]bool) bool {
	if len(a) != len(b) {
		return false
	}
	for k := range a {
		if !b[k] {
			return false
		}
	}
	return true
}

func mustFind(t *testing.T, s *Service, p *rbac.Principal, want map[int64]bool, label string) IndexState {
	t.Helper()
	got, st, err := bgFind(context.Background(), s, p, bgTerm)
	if err != nil {
		t.Fatalf("%s: 探せません: %v", label, err)
	}
	if !sameIDs(got, want) {
		t.Errorf("%s: 結果が違います（%d 件。%d 件のはず）", label, len(got), len(want))
	}
	return st
}

// gate は、作り直しの途中で止めて、試験がそのあいだに確かめるための門。
type gate struct{ reached, release chan struct{} }

func newGate() gate { return gate{make(chan struct{}), make(chan struct{})} }

func hookAt(s *Service, gates map[string]gate) {
	s.testHook = func(stage string) {
		if g, ok := gates[stage]; ok {
			g.reached <- struct{}{}
			<-g.release
		}
	}
}

func waitGate(t *testing.T, g gate, stage string) {
	t.Helper()
	select {
	case <-g.reached:
	case <-time.After(60 * time.Second):
		t.Fatalf("作り直しが %s に来ません", stage)
	}
}

func hasDocIn(t *testing.T, ix *indexDB, kind string, id int64) bool {
	t.Helper()
	var n int
	if err := ix.reader().QueryRowContext(context.Background(), `SELECT COUNT(*) FROM doc d JOIN kind k ON k.id = d.kind_id
        WHERE k.name = ? AND d.rec_id = ?`, kind, id).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n > 0
}

func lastJobOf(s *Service) *JobStatus {
	s.jobMu.Lock()
	defer s.jobMu.Unlock()
	return s.lastJob
}

// 作り直しのあいだは、いまの索引で探せ、結果は欠けない。作り直しのあいだの変更は、いまの索引にすぐ反映され、新しい索引にも追いつく。
// 切り替えは、同時に探している人の結果を混ぜず・欠かさず、前の索引のファイルは消える。
func TestRebuildKeepsServingOldIndex(t *testing.T) {
	ctx := context.Background()
	w := newBGWorld(t, 30)
	s := newTestService(t, w.db, w.dir)
	want := w.want()
	if st := mustFind(t, s, w.p, want, "作り直しの前"); st.State != "ready" {
		t.Fatalf("索引の状況が違います: %+v", st)
	}
	oldPath := s.IndexPath()

	build, sw := newGate(), newGate()
	hookAt(s, map[string]gate{"build": build, "switch": sw})
	if started, err := s.Reindex(ctx); err != nil || !started {
		t.Fatalf("作り直しを始められません: %v %v", started, err)
	}
	waitGate(t, build, "build")
	if st := mustFind(t, s, w.p, want, "作り直しを始めた直後"); st.State != "ready" {
		t.Errorf("作り直しのあいだも、いまの索引で探せる（ready）はず: %+v", st)
	}
	nx := s.building.Load()
	if s.IndexPath() != oldPath || nx == nil || nx.path == oldPath {
		t.Fatalf("作っている索引を検索に使っています: いま %s・作っている %v", s.IndexPath(), nx)
	}
	added := insertCustomer(t, w.db, "BGX1", bgTerm+" 追加")
	want[added] = true
	mustFind(t, s, w.p, want, "作り直しのあいだに足した直後")

	close(build.release)
	waitGate(t, sw, "switch")
	if !hasDocIn(t, nx, "customer", added) {
		t.Error("作り直しのあいだの変更が、新しい索引に追いついていません")
	}
	if _, err := w.db.Write().ExecContext(ctx, `UPDATE customer SET note = '別の語' WHERE id = ?`, w.ids[0]); err != nil {
		t.Fatal(err)
	}
	delete(want, w.ids[0])
	mustFind(t, s, w.p, want, "切り替えの直前に直した直後")

	// 切り替えのあいだも、どの検索も同じ結果（前後の索引の結果を混ぜない・欠けない）
	var wg sync.WaitGroup
	var mu sync.Mutex
	var errs []string
	stop := make(chan struct{})
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for n := 0; ; n++ {
				select {
				case <-stop:
					return
				default:
				}
				got, _, err := bgFind(ctx, s, w.p, bgTerm)
				if err != nil || !sameIDs(got, want) {
					mu.Lock()
					errs = append(errs, fmt.Sprintf("%d-%d: %d 件 %v", g, n, len(got), err))
					mu.Unlock()
				}
			}
		}(g)
	}
	close(sw.release)
	if err := s.WaitIdle(ctx); err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	close(stop)
	wg.Wait()
	for _, e := range errs {
		t.Error("切り替えのあいだの検索:", e)
	}
	if last := lastJobOf(s); last == nil || last.Error != "" {
		t.Fatalf("作り直しが終わっていません: %+v", last)
	}
	if s.IndexPath() != nx.path {
		t.Errorf("新しい索引に切り替わっていません: %s", s.IndexPath())
	}
	if _, err := os.Stat(oldPath); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("前の索引のファイルが残っています: %v", err)
	}
	mustFind(t, s, w.p, want, "切り替えたあと")
	if files, _ := listIndexFiles(w.dir); len(files) != 1 {
		t.Errorf("索引のファイルが 1 つではありません: %+v", files)
	}
}

// 作り直しの途中で落ちた（作り終えた印の無いファイルが残った）ときは、そのファイルを使わずに消し、いまの索引で探せるまま作り直す。
func TestRebuildInterruptedKeepsOldIndex(t *testing.T) {
	ctx := context.Background()
	w := newBGWorld(t, 5)
	s := newTestService(t, w.db, w.dir)
	oldPath, oldGen := s.IndexPath(), s.index().gen
	_ = s.Close()
	leftover := filepath.Join(w.dir, indexFileName(oldGen+1))
	nx, err := createIndexDB(ctx, leftover, oldGen+1)
	if err != nil {
		t.Fatal(err)
	}
	nx.retire(false)

	s2 := New(Options{DB: w.db, Dir: w.dir})
	t.Cleanup(func() { _ = s2.Close() })
	build := newGate()
	hookAt(s2, map[string]gate{"build": build})
	j, err := s2.open(ctx)
	if err != nil || j == nil {
		t.Fatalf("作り直しが始まりません: %v %v", j, err)
	}
	if _, err := os.Stat(leftover); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("作りかけのファイルが残っています: %v", err)
	}
	if s2.IndexPath() != oldPath {
		t.Errorf("前の索引を使っていません: %s", s2.IndexPath())
	}
	s2.launch(j)
	waitGate(t, build, "build")
	if st := mustFind(t, s2, w.p, w.want(), "作り直しのあいだ"); st.State != "ready" {
		t.Errorf("作り直しのあいだも、いまの索引で探せるはず: %+v", st)
	}
	close(build.release)
	if err := s2.WaitIdle(ctx); err != nil {
		t.Fatal(err)
	}
	if last := lastJobOf(s2); last == nil || last.Reason != "前の作り直しが途中で止まったため" || last.Error != "" {
		t.Errorf("作り直しの理由・結果が違います: %+v", last)
	}
	if s2.IndexPath() == oldPath {
		t.Error("作り直した索引に切り替わっていません")
	}
	mustFind(t, s2, w.p, w.want(), "作り直したあと")
}

// 作り直しの途中でアプリを止めたときは、作りかけのファイルを消し、次の起動で（いまの索引を使ったまま）作り直す。
func TestRebuildStoppedMidwayResumesOnNextStart(t *testing.T) {
	ctx := context.Background()
	w := newBGWorld(t, 5)
	s := newTestService(t, w.db, w.dir)
	oldPath := s.IndexPath()
	build := newGate()
	hookAt(s, map[string]gate{"build": build})
	if started, err := s.Reindex(ctx); err != nil || !started {
		t.Fatalf("作り直しを始められません: %v %v", started, err)
	}
	waitGate(t, build, "build")
	building := s.building.Load().path
	s.stop() // アプリを止める（作り直しは途中で止まる）
	close(build.release)
	_ = s.Close()
	if _, err := os.Stat(building); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("止めたあとに、作りかけのファイルが残っています: %v", err)
	}
	if _, err := os.Stat(oldPath); err != nil {
		t.Fatalf("止めたあとに、いまの索引のファイルがありません: %v", err)
	}
	s2 := New(Options{DB: w.db, Dir: w.dir, SyncInitialBuild: true})
	t.Cleanup(func() { _ = s2.Close() })
	if _, err := s2.open(ctx); err != nil {
		t.Fatal(err)
	}
	if last := lastJobOf(s2); last == nil || last.Reason != "前の作り直しが途中で止まったため" || last.Error != "" {
		t.Errorf("次の起動で作り直していません: %+v", last)
	}
	mustFind(t, s2, w.p, w.want(), "次の起動のあと")
}

// 切り替えで外した索引は、使っている検索が終わるまで閉じず・消さず、使い終わったときに消す。
func TestRetiredIndexClosedAfterLastUse(t *testing.T) {
	ctx := context.Background()
	w := newBGWorld(t, 3)
	s := newTestService(t, w.db, w.dir)
	old := s.acquire()
	if old == nil {
		t.Fatal("索引がありません")
	}
	if started, err := s.Reindex(ctx); err != nil || !started {
		t.Fatalf("作り直しを始められません: %v %v", started, err)
	}
	if err := s.WaitIdle(ctx); err != nil {
		t.Fatal(err)
	}
	if s.IndexPath() == old.path {
		t.Fatal("切り替わっていません")
	}
	var n int
	if err := old.r.QueryRowContext(ctx, `SELECT COUNT(*) FROM doc`).Scan(&n); err != nil || n == 0 {
		t.Errorf("使っているあいだに、前の索引が閉じました: %d %v", n, err)
	}
	if _, err := os.Stat(old.path); err != nil {
		t.Errorf("使っているあいだに、前の索引のファイルが消えました: %v", err)
	}
	old.release()
	if _, err := os.Stat(old.path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("使い終わったあとも、前の索引のファイルが残っています: %v", err)
	}
}

// 業務のデータと組み合わせの違う索引（復元・別の PC のデータ）は、作り直しのあいだも使わない（結果を出さず、作っていると知らせる）。
func TestMismatchedIndexIsNotServed(t *testing.T) {
	ctx := context.Background()
	w := newBGWorld(t, 5)
	s := newTestService(t, w.db, w.dir)
	_ = s.Close()
	if _, err := w.db.Write().ExecContext(ctx, `UPDATE app_setting SET value = '999' WHERE key = ?`, settingGeneration); err != nil {
		t.Fatal(err)
	}
	s2 := New(Options{DB: w.db, Dir: w.dir})
	t.Cleanup(func() { _ = s2.Close() })
	build := newGate()
	hookAt(s2, map[string]gate{"build": build})
	j, err := s2.open(ctx)
	if err != nil || j == nil {
		t.Fatalf("作り直しが始まりません: %v %v", j, err)
	}
	s2.launch(j)
	waitGate(t, build, "build")
	res, err := s2.Search(ctx, w.p, Request{Q: bgTerm, Kinds: []string{"customer"}})
	if err != nil {
		t.Fatal(err)
	}
	if res.Index.State != "rebuilding" || len(res.Groups) != 0 || s2.IndexPath() != "" {
		t.Errorf("組み合わせの違う索引の結果を出しました: %+v %d 件 %s", res.Index, len(res.Groups), s2.IndexPath())
	}
	close(build.release)
	if err := s2.WaitIdle(ctx); err != nil {
		t.Fatal(err)
	}
	mustFind(t, s2, w.p, w.want(), "作り直したあと")
	if g := s2.index().gen; g <= 999 {
		t.Errorf("新しい世代が業務の DB の世代より大きくありません: %d", g)
	}
}

// 前の形の索引のファイル（index.db）は使わずに消し、新しい形で作り直す。
func TestLegacyIndexFileIsReplaced(t *testing.T) {
	w := newBGWorld(t, 3)
	legacy := filepath.Join(w.dir, legacyIndexFileName)
	for _, p := range []string{legacy, legacy + "-wal"} {
		if err := os.WriteFile(p, []byte("前の形の索引"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	s := newTestService(t, w.db, w.dir)
	for _, p := range []string{legacy, legacy + "-wal"} {
		if _, err := os.Stat(p); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("前の形の索引のファイルが残っています: %s", p)
		}
	}
	if last := lastJobOf(s); last == nil || last.Reason != "アプリの更新で索引の形が変わったため" {
		t.Errorf("作り直しの理由が違います: %+v", last)
	}
	mustFind(t, s, w.p, w.want(), "作り直したあと")
}

// 変更の控えの片付けは、作っている索引の追いつきに要る分を消さない（作り直しのあいだの変更が、新しい索引から抜けない）。
func TestTrimKeepsChangesForBuildingIndex(t *testing.T) {
	ctx := context.Background()
	w := newBGWorld(t, 3)
	s := newTestService(t, w.db, w.dir)
	build, sw := newGate(), newGate()
	hookAt(s, map[string]gate{"build": build, "switch": sw})
	if started, err := s.Reindex(ctx); err != nil || !started {
		t.Fatalf("作り直しを始められません: %v %v", started, err)
	}
	waitGate(t, build, "build")
	nx := s.building.Load()
	added := insertCustomer(t, w.db, "BGT1", bgTerm+" 片付け")
	want := w.want()
	want[added] = true
	mustFind(t, s, w.p, want, "作り直しのあいだに足した直後")
	s.trimQueue(ctx)
	var n int
	if err := w.db.Read().QueryRowContext(ctx, `SELECT COUNT(*) FROM search_queue WHERE id > ?`, nx.applied.Load()).Scan(&n); err != nil || n == 0 {
		t.Errorf("作っている索引の追いつきに要る控えを消しました: %d %v", n, err)
	}
	close(build.release)
	waitGate(t, sw, "switch")
	if !hasDocIn(t, nx, "customer", added) {
		t.Error("作り直しのあいだの変更が、新しい索引に追いついていません")
	}
	close(sw.release)
	if err := s.WaitIdle(ctx); err != nil {
		t.Fatal(err)
	}
	mustFind(t, s, w.p, want, "切り替えたあと")
}

// 横断検索が業務の DB を読む接続は、ほかの画面の接続とは別で、読むだけ（書き込めない）、メモリに写して読む。
func TestSearchReadPoolIsReadOnlyAndMapped(t *testing.T) {
	ctx := context.Background()
	w := newBGWorld(t, 1)
	s := newTestService(t, w.db, w.dir)
	rp := s.readPool()
	if rp == w.db.Read() {
		t.Fatal("横断検索だけの読み取りの接続を開いていません")
	}
	if _, err := rp.ExecContext(ctx, `UPDATE app_setting SET value = value WHERE key = ?`, settingGeneration); err == nil {
		t.Error("横断検索の読み取りの接続で、業務の DB に書き込めました")
	}
	var mm int64
	if err := rp.QueryRowContext(ctx, `PRAGMA mmap_size`).Scan(&mm); err != nil || mm == 0 {
		t.Errorf("業務の DB をメモリに写して読んでいません: %d %v", mm, err)
	}
	if err := s.index().r.QueryRowContext(ctx, `PRAGMA mmap_size`).Scan(&mm); err != nil || mm < 1<<30 {
		t.Errorf("索引をメモリに写して読んでいません: %d %v", mm, err)
	}
}

// 背景の係は、業務の DB と索引の WAL の中身をファイルへ移す（読み取りが WAL の中を探さずに済むように。書き込みを待たせない PASSIVE）。
// 横断検索の読み取りの接続（読むだけ）でも、業務の DB の WAL を移せる。
func TestCheckpointWALMovesFrames(t *testing.T) {
	ctx := context.Background()
	w := newBGWorld(t, 3)
	s := newTestService(t, w.db, w.dir)
	for i := 0; i < 20; i++ {
		insertCustomer(t, w.db, fmt.Sprintf("CK%02d", i), "WAL の試験")
	}
	if err := s.flush(ctx); err != nil {
		t.Fatal(err)
	}
	mainStat, indexStat, err := s.checkpointWAL(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if mainStat.log == 0 || mainStat.done != mainStat.log || mainStat.busy != 0 {
		t.Errorf("業務の DB の WAL を移し終えていません: %+v", mainStat)
	}
	if indexStat.log == 0 || indexStat.done != indexStat.log || indexStat.busy != 0 {
		t.Errorf("索引の WAL を移し終えていません: %+v", indexStat)
	}
	if got, _, err := bgFind(ctx, s, w.p, "WAL の試験"); err != nil || len(got) != 20 {
		t.Errorf("移したあとも探せるはず: %d 件 %v", len(got), err)
	}
}

// 結果は、更新日時の新しい順（同じなら ID の大きい順）。並べ替えを Go で行っても、前の並び（SQLite の ORDER BY）と同じ。
func TestResultsNewestFirst(t *testing.T) {
	ctx := context.Background()
	w := newBGWorld(t, 4)
	s := newTestService(t, w.db, w.dir)
	times := []string{"2026-01-01T00:00:00Z", "2026-02-01T00:00:00Z", "2026-02-01T00:00:00Z", "2025-12-31T23:59:59Z"}
	for i, ts := range times {
		if _, err := w.db.Write().ExecContext(ctx, `UPDATE customer SET updated_at = ? WHERE id = ?`, ts, w.ids[i]); err != nil {
			t.Fatal(err)
		}
	}
	res, err := s.Search(ctx, w.p, Request{Q: bgTerm, Kinds: []string{"customer"}, PerPage: 10})
	if err != nil || len(res.Groups) != 1 {
		t.Fatalf("探せません: %+v %v", res, err)
	}
	var got []int64
	for _, it := range res.Groups[0].Items {
		got = append(got, it.ID)
	}
	want := []int64{w.ids[2], w.ids[1], w.ids[0], w.ids[3]}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("並びが違います: %v（%v のはず）", got, want)
	}
}

// 多くの人が同時に探しても（同時に動かす数の上限を超えても）、作り直しと記録の変更が重なっても、どの検索も失敗しない。
func TestConcurrentSearchesWhileRebuildingAndUpdating(t *testing.T) {
	ctx := context.Background()
	w := newBGWorld(t, 40)
	s := newTestService(t, w.db, w.dir)
	stable := w.ids[0]
	var wg sync.WaitGroup
	var mu sync.Mutex
	var errs []string
	stop := make(chan struct{})
	users := searchConns() + 8
	for g := 0; g < users; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for n := 0; ; n++ {
				select {
				case <-stop:
					return
				default:
				}
				got, _, err := bgFind(ctx, s, w.p, bgTerm)
				if err != nil || !got[stable] {
					mu.Lock()
					errs = append(errs, fmt.Sprintf("%d-%d: %v 見つかった %d 件", g, n, err, len(got)))
					mu.Unlock()
				}
			}
		}(g)
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			id := w.ids[1+i%(len(w.ids)-1)]
			if _, err := w.db.Write().ExecContext(ctx, `UPDATE customer SET note = ? WHERE id = ?`, fmt.Sprintf("%s %d", bgTerm, i), id); err != nil {
				mu.Lock()
				errs = append(errs, "直せません: "+err.Error())
				mu.Unlock()
			}
			time.Sleep(2 * time.Millisecond)
		}
	}()
	for r := 0; r < 2; r++ {
		if started, err := s.Reindex(ctx); err != nil || !started {
			t.Errorf("作り直しを始められません: %v %v", started, err)
		}
		if err := s.WaitIdle(ctx); err != nil {
			t.Fatal(err)
		}
		if last := lastJobOf(s); last == nil || last.Error != "" {
			t.Errorf("作り直しが失敗しました: %+v", last)
		}
	}
	close(stop)
	wg.Wait()
	sort.Strings(errs)
	for i, e := range errs {
		if i >= 10 {
			t.Errorf("ほか %d 件", len(errs)-10)
			break
		}
		t.Error(e)
	}
}
