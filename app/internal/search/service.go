// Package search は、全蓄積データの横断検索を担う。
//
// 仕組み
//   - 索引は業務の DB とは別の SQLite（業務データの場所の search/index-<世代>.db）。作り直せる派生データなので、バックアップに入れない
//   - 業務の DB の対象の表の trigger が search_queue(kind, record_id) に積み、背景の係と、検索の直前の反映で索引へ入れる
//     （更新・削除・復元の直後の検索に必ず反映する）
//   - 索引で候補（種類・元の ID）を出したあと、業務の DB で、種類ごとの見る権限の条件（その種類の一覧と同じ決まり）で絞ってから、
//     件数を数え、抜粋を作る。抜粋・件名は、業務の DB のいまの記録から作る（索引の古い文を見せない）
//   - 作り直しは、新しい世代のファイルに作り、確かめてから切り替える。そのあいだの検索は、いまの索引を使う（結果は欠けない）
//   - 業務の DB は、横断検索だけの読み取りの接続（メモリに写して読む）で読み、1 回の検索の見る権限の確かめと結果は 1 つの読み取りの取引で読む。
//     同時に動かす検索は CPU の数まで（越えた分は来た順に待つ）
package search

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"gyomu/app/internal/approval"
	"gyomu/app/internal/modules"
	"gyomu/app/internal/rbac"
	"gyomu/app/internal/store"
	"gyomu/app/internal/timeutil"
)

// AuthorizedCap は、1 つの種類で数える件数の上限。見られるものがこれに届いたら数えるのをやめ、「2 万件以上」と出す。
// 見られないものの多さは知らせない（届いたかどうかは、見られるものの数だけで決める）。
const AuthorizedCap = 20000

// authorizedCap は数える件数の上限（試験で小さくする）。
var authorizedCap = AuthorizedCap

// settingGeneration は、業務の DB（app_setting）に置く索引の世代。いまの索引の世代と違えば、その索引を使わずに作り直す（復元・別の PC のデータ）。
const settingGeneration = "search.index_generation"

const (
	// bulkBatch は、作り直しで 1 回に読んで入れる件数（1 つの取引）
	bulkBatch = 1000
	// buildBatch は、変更の反映で 1 回に読む件数
	buildBatch    = 500
	queueBatch    = 1000
	pendingInline = 2000
	authChunk     = 5000
)

// businessMmapSize は、横断検索の読み取りの接続が業務の DB をメモリに写して読む大きさの上限（2GB）。
// 写さずに読むと、同時に探したときに、すべての接続が共有するページの控えの鍵と、1 枚ずつのファイルの読み込みで待たされる。
const businessMmapSize = 2147418112

// 検索の誤り。
var (
	// ErrUnavailable は、この環境で検索を使えないこと（FTS5 が無いなど）。
	ErrUnavailable = errors.New("検索を使えません")
	// ErrClosed は、アプリを止めているところ。
	ErrClosed = errors.New("検索を止めています")
	// ErrDeletedNotAllowed は、「削除済みを含む」の権限が無いこと。
	ErrDeletedNotAllowed = errors.New("削除済みを含めて探す権限がありません")
)

// Options は Service の設定。
type Options struct {
	// DB は業務の DB
	DB *store.DB
	// Dir は索引の置き場（業務データの場所の search。config.SearchIndexDir）
	Dir string
	// Approval は承認エンジン（申請の見る権限の条件に使う）
	Approval *approval.Engine
	// ForceRebuild は、起動のときに必ず作り直す（バックアップから復元したときなど）。ForceReason はその理由
	ForceRebuild bool
	ForceReason  string
	// SyncInitialBuild は、起動のときの作り直しを、最初の検索の中で終えてから返す（試験用。本番は背景で作る）
	SyncInitialBuild bool
}

// Service は横断検索の窓口。
type Service struct {
	db   *store.DB
	opts Options

	provMu sync.RWMutex
	prov   Providers

	life context.Context
	stop context.CancelFunc
	wg   sync.WaitGroup

	// rq は、横断検索が業務の DB を読む接続（読むだけ・メモリに写して読む。ほかの画面の読み取りの接続とは別）
	rqMu     sync.Mutex
	rq       atomic.Pointer[sql.DB]
	rqFailed bool
	// gate は、同時に動かす検索の数の枠と、その待ち行列（gate.go）
	gate *admitGate

	openMu   sync.Mutex
	opened   bool
	disabled atomic.Pointer[string]
	forced   bool

	// cur は、いま検索に使っている索引（作り終えて確かめたもの）。building は、作っている索引（切り替えるまで検索に使わない）
	cur      atomic.Pointer[indexDB]
	building atomic.Pointer[indexDB]
	// live は、開いている索引のファイル（使っている・作っている・使い終わるのを待っている）。片付けで消さない
	liveMu sync.Mutex
	live   map[string]*indexDB

	// writeMu は、いま使っている索引への書き込み（変更の反映・切り替え）を 1 つずつにする
	writeMu sync.Mutex

	jobMu   sync.Mutex
	job     *job
	lastJob *JobStatus

	// testHook は、試験で作り直しの途中（stage）に割り込む（ふだんは nil）
	testHook func(stage string)
}

// New は Service を作る（まだ索引は開かない。最初の検索か Start で開く）。
func New(opts Options) *Service {
	life, stop := context.WithCancel(context.Background())
	return &Service{db: opts.DB, opts: opts, life: life, stop: stop, gate: newAdmitGate(searchConns()), live: map[string]*indexDB{}}
}

// SetProviders は、HTTP 層が持っている見る権限の決まりを渡す（server.New が呼ぶ）。
func (s *Service) SetProviders(p Providers) {
	s.provMu.Lock()
	s.prov = p
	s.provMu.Unlock()
}

func (s *Service) providers() Providers {
	s.provMu.RLock()
	defer s.provMu.RUnlock()
	return s.prov
}

// index は、いま検索に使っている索引（無ければ nil。試験と状況の表示に使う）。
func (s *Service) index() *indexDB { return s.cur.Load() }

// acquire は、いま使っている索引を使い始める（無ければ nil）。使い終わったら release する。
func (s *Service) acquire() *indexDB {
	for {
		ix := s.cur.Load()
		if ix == nil {
			return nil
		}
		if ix.acquire() {
			return ix
		}
		// 切り替えで外されたところ。新しい索引を読み直す（外された索引が残っていれば、使えるものは無い）
		if s.cur.Load() == ix {
			return nil
		}
	}
}

func (s *Service) disabledReason() string {
	if p := s.disabled.Load(); p != nil {
		return *p
	}
	return ""
}

// Dir は索引の置き場を返す。
func (s *Service) Dir() string { return s.opts.Dir }

// IndexPath は、いま検索に使っている索引のファイル（無ければ空）。
func (s *Service) IndexPath() string {
	if ix := s.cur.Load(); ix != nil {
		return ix.path
	}
	return ""
}

// readPool は、横断検索が業務の DB を読む接続（読むだけ・メモリに写して読む）。
// ほかの画面の読み取りの接続とは分け、同時の検索がほかの画面を待たせないようにする。開けなければ、ふつうの読み取りの接続を使う。
func (s *Service) readPool() *sql.DB {
	if p := s.rq.Load(); p != nil {
		return p
	}
	s.rqMu.Lock()
	defer s.rqMu.Unlock()
	if p := s.rq.Load(); p != nil {
		return p
	}
	path := s.db.Path()
	if s.rqFailed || path == "" || strings.HasPrefix(path, ":memory:") || s.life.Err() != nil {
		return s.db.Read()
	}
	db, err := sql.Open("sqlite", "file:"+path+fmt.Sprintf("?_pragma=busy_timeout(5000)&_pragma=mmap_size(%d)&_query_only=1", businessMmapSize))
	if err == nil {
		if err = db.PingContext(s.life); err != nil {
			_ = db.Close()
		}
	}
	if err != nil {
		s.rqFailed = true
		slog.Warn("横断検索の読み取りの接続を開けません（ふつうの読み取りの接続で読みます）", "error", err)
		return s.db.Read()
	}
	n := searchConns() + 4
	db.SetMaxOpenConns(n)
	db.SetMaxIdleConns(n)
	db.SetConnMaxIdleTime(5 * time.Minute)
	s.rq.Store(db)
	return db
}

// admit は、同時に動かす検索の数の枠を取る（gate.go の決まりで待つ・断る）。返した関数で返す。
func (s *Service) admit(ctx context.Context) (func(), error) { return s.gate.admit(ctx) }

// hook は、試験で、作り直しの途中（stage）に割り込む（ふだんは何もしない）。
func (s *Service) hook(stage string) {
	if f := s.testHook; f != nil {
		f(stage)
	}
}

// track は、開いた索引のファイルを覚える（閉じたら忘れる）。片付けで、開いているファイルを消さないため。
func (s *Service) track(ix *indexDB) {
	name := filepath.Base(ix.path)
	s.liveMu.Lock()
	s.live[name] = ix
	s.liveMu.Unlock()
	ix.onClose = func() {
		s.liveMu.Lock()
		if s.live[name] == ix {
			delete(s.live, name)
		}
		s.liveMu.Unlock()
	}
}

// cleanup は、置き場の使わない索引のファイル（開いていないもの）を消す。
func (s *Service) cleanup() {
	keep := map[string]bool{}
	s.liveMu.Lock()
	for name := range s.live {
		keep[name] = true
	}
	s.liveMu.Unlock()
	cleanupIndexDir(s.opts.Dir, keep)
}

// ---------------------------------------------------------------------------
// 開く・作り直しが要るか
// ---------------------------------------------------------------------------

// open は索引を開く（まだなら）。作り直しが要れば、その仕事を返す（呼び出し側が動かす）。
// SyncInitialBuild のときは、作り直しをこの中で終える（同時に来た検索も、終わるまで待つ）。
func (s *Service) open(ctx context.Context) (*job, error) {
	s.openMu.Lock()
	defer s.openMu.Unlock()
	if s.life.Err() != nil {
		return nil, ErrClosed
	}
	if s.opened || s.disabledReason() != "" {
		return nil, nil
	}
	if s.opts.Dir == "" {
		return nil, errors.New("索引の置き場が決まっていません")
	}
	if err := ProbeFTS(ctx); errors.Is(err, errFTSUnavailable) {
		msg := "この環境の SQLite では全文検索（FTS5・trigram）を使えないため、横断検索を止めています。各画面の一覧の検索は使えます。"
		s.disabled.Store(&msg)
		slog.Error("横断検索を使えません（FTS5・trigram が無い）", "error", err)
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	ix, reason, interrupted, err := openBestIndex(ctx, s.opts.Dir)
	if err != nil {
		return nil, fmt.Errorf("検索の索引を開けません: %w", err)
	}
	if ix != nil {
		s.track(ix)
	}
	s.opened = true
	j, err := s.planRebuild(ctx, ix, reason, interrupted)
	if err != nil || j == nil {
		return nil, err
	}
	if s.opts.SyncInitialBuild {
		s.wg.Add(1)
		s.runJob(j)
		return nil, nil
	}
	return j, nil
}

// mainGeneration は、業務の DB に置いた索引の世代（無ければ 0）。
func (s *Service) mainGeneration(ctx context.Context) int64 {
	var v string
	_ = s.readPool().QueryRowContext(ctx, `SELECT value FROM app_setting WHERE key = ?`, settingGeneration).Scan(&v)
	n, _ := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
	return n
}

// setMainGeneration は、業務の DB に、いま使う索引の世代を置く。
func (s *Service) setMainGeneration(ctx context.Context, gen int64) error {
	_, err := s.db.Write().ExecContext(ctx, `INSERT INTO app_setting (key, value, updated_at) VALUES (?, ?, ?)
        ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`,
		settingGeneration, strconv.FormatInt(gen, 10), timeutil.NowString())
	return err
}

// mainQueueSeq は、業務の DB の変更の控え（search_queue）のいちばん新しい番号（消した分も含む）。
func (s *Service) mainQueueSeq(ctx context.Context) int64 {
	var n int64
	_ = s.readPool().QueryRowContext(ctx,
		`SELECT COALESCE((SELECT seq FROM sqlite_sequence WHERE name = 'search_queue'), 0)`).Scan(&n)
	return n
}

// planRebuild は、開いた索引を使うか・作り直しが要るかを決める。
// 業務のデータと組み合わせが違う索引（復元・別の PC のデータ）は使わない（作り終えるまで、検索の結果は出さない）。
// 使える索引は、作り直しのあいだも使い続ける（種類の版が変わった・前の作り直しが止まった・管理者の指示）。
func (s *Service) planRebuild(ctx context.Context, ix *indexDB, reason string, interrupted bool) (*job, error) {
	trusted := ix != nil
	if ix != nil {
		changed := false
		for _, k := range Kinds() {
			if ix.meta(ctx, "kind:"+k.Name) != strconv.Itoa(k.Version) {
				changed = true
				break
			}
		}
		switch {
		case s.opts.ForceRebuild && !s.forced:
			reason, trusted = s.opts.ForceReason, false
			if reason == "" {
				reason = "バックアップから復元したため"
			}
		case ix.gen != s.mainGeneration(ctx):
			reason, trusted = "業務のデータと索引の組み合わせが違うため（復元・別の PC のデータなど）", false
		case s.mainQueueSeq(ctx) < ix.applied.Load():
			reason, trusted = "業務のデータが前の状態に戻ったため（復元など）", false
		case interrupted || ix.meta(ctx, "rebuild_pending") != "":
			reason = "前の作り直しが途中で止まったため"
		case changed:
			reason = "検索の対象が増えた・変わったため"
		default:
			s.forced = true
			s.cur.Store(ix)
			return nil, nil
		}
	} else if reason == "" {
		reason = "はじめて索引を作るため"
	}
	s.forced = true
	if trusted {
		s.cur.Store(ix)
	} else if ix != nil {
		ix.retire(true)
	}
	return s.newJob(ctx, reason)
}

// nextGeneration は、新しく作る索引の世代（業務の DB の世代・置き場のファイルのどれよりも大きい番号）。
func (s *Service) nextGeneration(ctx context.Context) int64 {
	g := s.mainGeneration(ctx)
	if ix := s.cur.Load(); ix != nil && ix.gen > g {
		g = ix.gen
	}
	files, _ := listIndexFiles(s.opts.Dir)
	for _, f := range files {
		if f.gen > g {
			g = f.gen
		}
	}
	return g + 1
}

// ---------------------------------------------------------------------------
// 作り直し（新しい世代のファイルに作り、確かめてから切り替える。そのあいだの検索と変更の反映は、いまの索引で続く）
// ---------------------------------------------------------------------------

type job struct {
	kinds   []*Kind
	gen     int64
	reason  string
	total   atomic.Int64
	done    atomic.Int64
	written atomic.Int64
	started time.Time
	// phases は、作り直しの段階ごとの時間（記録に書く。どこに時間がかかったかを見るため）
	phases []string
	last   time.Time
}

// lap は、段階 name が終わったことを記録する。
func (j *job) lap(name string) {
	now := time.Now()
	if j.last.IsZero() {
		j.last = j.started
	}
	j.phases = append(j.phases, fmt.Sprintf("%s=%.1fs", name, now.Sub(j.last).Seconds()))
	j.last = now
}

// JobStatus は作り直しの状況。
type JobStatus struct {
	// Full は、すべての種類を作り直すか（新しいファイルに作り直すので、いつも true）
	Full       bool   `json:"full"`
	Reason     string `json:"reason"`
	Kinds      int    `json:"kinds"`
	Total      int64  `json:"total"`
	Done       int64  `json:"done"`
	Percent    int    `json:"percent"`
	StartedAt  string `json:"started_at"`
	FinishedAt string `json:"finished_at,omitempty"`
	Seconds    int64  `json:"seconds"`
	Error      string `json:"error,omitempty"`
}

func (j *job) status() JobStatus {
	total, done := j.total.Load(), j.done.Load()
	pct := 0
	if total > 0 {
		pct = int(done * 100 / total)
		if pct > 99 {
			pct = 99
		}
	}
	return JobStatus{Full: true, Reason: j.reason, Kinds: len(j.kinds), Total: total, Done: done, Percent: pct,
		StartedAt: timeutil.Format(j.started), Seconds: int64(time.Since(j.started).Seconds())}
}

// newJob は作り直しの仕事を作る（すでに動いていれば nil）。
func (s *Service) newJob(_ context.Context, reason string) (*job, error) {
	if s.life.Err() != nil {
		return nil, ErrClosed
	}
	s.jobMu.Lock()
	defer s.jobMu.Unlock()
	if s.job != nil {
		return nil, nil
	}
	j := &job{kinds: Kinds(), reason: reason, started: time.Now()}
	s.job = j
	return j, nil
}

// launch は作り直しを背景で動かす。
func (s *Service) launch(j *job) {
	if j == nil {
		return
	}
	s.wg.Add(1)
	go s.runJob(j)
}

// runJob は作り直しを動かす（s.wg.Add(1) を済ませてから呼ぶ）。
func (s *Service) runJob(j *job) {
	defer s.wg.Done()
	ctx := s.life
	var total int64
	for _, k := range j.kinds {
		var n int64
		_ = s.readPool().QueryRowContext(ctx, `SELECT COUNT(*) FROM `+k.Table).Scan(&n)
		total += n
	}
	j.total.Store(total)
	err := s.rebuild(ctx, j)
	st := j.status()
	st.FinishedAt = timeutil.NowString()
	if err == nil {
		st.Done, st.Percent = st.Total, 100
		if st.Done < j.done.Load() {
			st.Done = j.done.Load()
		}
		slog.Info("検索の索引を作り直しました", "reason", j.reason, "documents", j.written.Load(), "seconds", st.Seconds,
			"phases", strings.Join(j.phases, " "))
	} else {
		st.Error = "作り直しを終えられませんでした（次の起動で作り直します）。"
		if s.cur.Load() != nil {
			st.Error = "作り直しを終えられませんでした（いまの索引で探せます。次の起動で作り直します）。"
		}
		if ctx.Err() == nil {
			slog.Error("検索の索引を作り直せませんでした", "error", err)
		}
	}
	s.jobMu.Lock()
	s.job = nil
	s.lastJob = &st
	s.jobMu.Unlock()
}

// rebuild は、新しい世代のファイルに索引を作り、確かめてから切り替える。
//  1. 新しいファイルを作り、業務の DB の変更の控えの位置を覚える（ここより後の変更は、あとで追いつかせる）
//  2. すべての種類の記録を読み、入れる（読むのと入れるのを並べて動かす）
//  3. 覚えた位置より後の変更を追いつかせる（このあいだも、検索と変更の反映はいまの索引で続く）
//  4. 仕上げて確かめる（FTS の部分をまとめる・書き込みを確実にする・壊れていないか・FTS の索引がそろっているか・空でないか）
//  5. 変更の反映を止め、残りを追いつかせ、作り終えた印を置いてから、いまの索引と入れ替える。外した索引は、使い終わったときに閉じて消す
//
// 途中で止まったファイルは作り終えた印が無いため、次の起動で消し、いまの索引を使ったまま作り直す。
func (s *Service) rebuild(ctx context.Context, j *job) error {
	gen := s.nextGeneration(ctx)
	j.gen = gen
	path := filepath.Join(s.opts.Dir, indexFileName(gen))
	nx, err := createIndexDB(ctx, path, gen)
	if err != nil {
		return err
	}
	s.track(nx)
	s.building.Store(nx)
	switched := false
	defer func() {
		s.building.Store(nil)
		if !switched {
			nx.retire(true)
		}
	}()
	if err := s.markRebuildPending(ctx, j.reason); err != nil {
		return err
	}
	start := s.mainQueueSeq(ctx)
	nx.applied.Store(start)
	if err := setMeta(ctx, nx.w, "applied_seq", strconv.FormatInt(start, 10)); err != nil {
		return err
	}
	j.lap("prepare")
	s.hook("build")
	if err := s.bulkBuild(ctx, j, nx); err != nil {
		return err
	}
	j.lap("bulk")
	if err := s.catchUp(ctx, nx); err != nil {
		return err
	}
	j.lap("catchup")
	if err := nx.finish(ctx); err != nil {
		return err
	}
	j.lap("finish")
	if err := s.validate(ctx, j, nx); err != nil {
		return err
	}
	j.lap("validate")
	s.hook("switch")
	s.writeMu.Lock()
	err = func() error {
		if err := s.catchUp(ctx, nx); err != nil {
			return err
		}
		if err := nx.markReady(ctx, j.kinds); err != nil {
			return err
		}
		return s.setMainGeneration(ctx, gen)
	}()
	var old *indexDB
	if err == nil {
		old = s.cur.Swap(nx)
		switched = true
	}
	s.writeMu.Unlock()
	if err != nil {
		return err
	}
	if old != nil {
		old.retire(true)
	}
	j.lap("switch")
	s.hook("switched")
	s.cleanup()
	return nil
}

// markRebuildPending は、いまの索引に「作り直しの途中」の印を置く（止まったら、次の起動で作り直す。切り替えればファイルごと消える）。
func (s *Service) markRebuildPending(ctx context.Context, reason string) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	ix := s.cur.Load()
	if ix == nil || !ix.acquire() {
		return nil
	}
	defer ix.release()
	return setMeta(ctx, ix.w, "rebuild_pending", reason)
}

// bulkBuild は、すべての種類の記録を ID の順に読み、作っている索引に入れる。読むのと入れる値を作るのは別の係で行い、入れるのと並べる。
func (s *Service) bulkBuild(ctx context.Context, j *job, nx *indexDB) error {
	type batch struct {
		docs []prepared
		read int
		err  error
	}
	bctx, cancel := context.WithCancel(ctx)
	defer cancel()
	ch := make(chan batch, 4)
	q := s.readPool()
	go func() {
		defer close(ch)
		for _, k := range j.kinds {
			after := int64(0)
			for {
				docs, err := k.Build(bctx, q, Selector{After: after, Limit: bulkBatch})
				if err != nil {
					if bctx.Err() == nil {
						select {
						case ch <- batch{err: fmt.Errorf("%s: %w", k.Name, err)}:
						case <-bctx.Done():
						}
					}
					return
				}
				if len(docs) == 0 {
					break
				}
				after = docs[len(docs)-1].ID
				b := batch{read: len(docs), docs: make([]prepared, 0, len(docs))}
				for _, d := range docs {
					if p, ok := nx.prepare(d, true); ok {
						b.docs = append(b.docs, p)
					}
				}
				select {
				case ch <- b:
				case <-bctx.Done():
					return
				}
			}
		}
	}()
	for b := range ch {
		if b.err != nil {
			return b.err
		}
		if err := nx.bulkWrite(ctx, b.docs); err != nil {
			return err
		}
		j.done.Add(int64(b.read))
		j.written.Add(int64(len(b.docs)))
	}
	return ctx.Err()
}

// catchUp は、索引 ix に、控えの変更と、あとで作り直す記録をすべて反映する（ix を書くのが自分だけのとき・writeMu を持つときに呼ぶ）。
func (s *Service) catchUp(ctx context.Context, ix *indexDB) error {
	if err := s.applyQueue(ctx, ix); err != nil {
		return err
	}
	return s.drainAll(ctx, ix)
}

// validate は、作り終えた索引を、切り替える前に確かめる（壊れていないか・FTS の索引がそろっているか・空でないか）。
func (s *Service) validate(ctx context.Context, j *job, nx *indexDB) error {
	if err := nx.quickCheck(ctx); err != nil {
		return fmt.Errorf("作った索引に問題があります: %w", err)
	}
	j.lap("quick_check")
	for _, t := range []string{"fts", "fts2"} {
		if _, err := nx.w.ExecContext(ctx, `INSERT INTO `+t+`(`+t+`, rank) VALUES('integrity-check', 0)`); err != nil {
			return fmt.Errorf("作った索引（%s）に問題があります: %w", t, err)
		}
	}
	var docs int64
	if err := nx.r.QueryRowContext(ctx, `SELECT COUNT(*) FROM doc`).Scan(&docs); err != nil {
		return err
	}
	if docs == 0 && j.written.Load() > 0 {
		return errors.New("作った索引が空です")
	}
	return nil
}

// writeDocs は、読んだ記録を索引 ix に入れ、無くなった記録を消す（1 つの取引）。after は同じ取引で行うこと。
func (s *Service) writeDocs(ctx context.Context, ix *indexDB, docs []*Doc, missing []kindRec, after func(tx *sql.Tx) error) error {
	tx, err := ix.w.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	w, err := newDocWriter(ctx, tx, ix)
	if err != nil {
		return err
	}
	defer w.close()
	for _, d := range docs {
		if err := w.put(ctx, d); err != nil {
			return err
		}
	}
	for _, m := range missing {
		if err := w.remove(ctx, m.kind, m.id); err != nil {
			return err
		}
	}
	if after != nil {
		if err := after(tx); err != nil {
			return err
		}
	}
	return tx.Commit()
}

type kindRec struct {
	kind string
	id   int64
}

// ---------------------------------------------------------------------------
// 変更の反映（業務の DB の search_queue → 索引）
// ---------------------------------------------------------------------------

// flush は、まだ索引に入れていない変更を、いま使っている索引に反映する（検索の直前にも呼ぶ。更新・削除・復元の直後の検索に必ず反映する）。
func (s *Service) flush(ctx context.Context) error {
	cur := s.cur.Load()
	if cur == nil {
		return nil
	}
	var maxID int64
	if err := s.readPool().QueryRowContext(ctx, `SELECT COALESCE(MAX(id), 0) FROM search_queue`).Scan(&maxID); err != nil {
		return fmt.Errorf("変更の控えを読めません: %w", err)
	}
	if maxID > cur.applied.Load() {
		if err := s.applyServing(ctx); err != nil {
			return err
		}
	}
	return s.drainServing(ctx, pendingInline)
}

// applyServing は、いま使っている索引に控えの変更を反映する（writeMu を持って。待つあいだに切り替わっていれば、新しい索引に）。
func (s *Service) applyServing(ctx context.Context) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	ix := s.cur.Load()
	if ix == nil || !ix.acquire() {
		return nil
	}
	defer ix.release()
	return s.applyQueue(ctx, ix)
}

// applyQueue は、控えを番号の順に読んで索引 ix に反映する（ix を書くのが自分だけのとき・writeMu を持つときに呼ぶ）。
func (s *Service) applyQueue(ctx context.Context, ix *indexDB) error {
	q := s.readPool()
	for {
		from := ix.applied.Load()
		rows, err := q.QueryContext(ctx, `SELECT id, kind, record_id FROM search_queue WHERE id > ? ORDER BY id LIMIT ?`, from, queueBatch)
		if err != nil {
			return err
		}
		direct := map[string][]int64{}
		seen := map[kindRec]bool{}
		refs := map[string][]int64{}
		var last int64
		n := 0
		for rows.Next() {
			var id, rec int64
			var kind string
			if err := rows.Scan(&id, &kind, &rec); err != nil {
				_ = rows.Close()
				return err
			}
			last, n = id, n+1
			key := kindRec{kind, rec}
			if seen[key] {
				continue
			}
			seen[key] = true
			if strings.HasPrefix(kind, "@") {
				refs[kind[1:]] = append(refs[kind[1:]], rec)
			} else if kindByName(kind) != nil {
				direct[kind] = append(direct[kind], rec)
			}
		}
		if err := rows.Close(); err != nil {
			return err
		}
		if n == 0 {
			return nil
		}
		docs, missing, err := s.buildIDs(ctx, direct)
		if err != nil {
			return err
		}
		pend, err := s.expandRefs(ctx, refs)
		if err != nil {
			return err
		}
		err = s.writeDocs(ctx, ix, docs, missing, func(tx *sql.Tx) error {
			for _, p := range pend {
				if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO pending (kind, rec_id) VALUES (?, ?)`, p.kind, p.id); err != nil {
					return err
				}
			}
			return setMeta(ctx, tx, "applied_seq", strconv.FormatInt(last, 10))
		})
		if err != nil {
			return err
		}
		ix.applied.Store(last)
		if n < queueBatch {
			return nil
		}
	}
}

// buildIDs は、種類ごとの記録を読む。読めなかった記録（消えたもの）は missing に入れる。
func (s *Service) buildIDs(ctx context.Context, byKind map[string][]int64) ([]*Doc, []kindRec, error) {
	var docs []*Doc
	var missing []kindRec
	q := s.readPool()
	for name, ids := range byKind {
		k := kindByName(name)
		if k == nil {
			continue
		}
		for start := 0; start < len(ids); start += buildBatch {
			part := ids[start:min(start+buildBatch, len(ids))]
			got, err := k.Build(ctx, q, Selector{IDs: part})
			if err != nil {
				return nil, nil, fmt.Errorf("%s: %w", name, err)
			}
			found := map[int64]bool{}
			for _, d := range got {
				found[d.ID] = true
			}
			docs = append(docs, got...)
			for _, id := range part {
				if !found[id] {
					missing = append(missing, kindRec{name, id})
				}
			}
		}
	}
	return docs, missing, nil
}

// expandRefs は、名前の変わった表（お客様・社員など）の ID から、作り直す記録を探す。
func (s *Service) expandRefs(ctx context.Context, refs map[string][]int64) ([]kindRec, error) {
	var out []kindRec
	if len(refs) == 0 {
		return nil, nil
	}
	q := s.readPool()
	for _, k := range Kinds() {
		for _, r := range k.Refs {
			ids := refs[r.Source]
			if len(ids) == 0 {
				continue
			}
			// 同じ ID の並びを、SQL の ? の数だけ渡す（UNION で 2 つの列から探すものがある）
			args := make([]any, strings.Count(r.SQL, "?"))
			for i := range args {
				args[i] = idsJSON(ids)
			}
			rows, err := q.QueryContext(ctx, r.SQL, args...)
			if err != nil {
				return nil, fmt.Errorf("%s の作り直しの対象を探せません: %w", k.Name, err)
			}
			for rows.Next() {
				var id int64
				if err := rows.Scan(&id); err != nil {
					_ = rows.Close()
					return nil, err
				}
				out = append(out, kindRec{k.Name, id})
			}
			if err := rows.Close(); err != nil {
				return nil, err
			}
		}
	}
	return out, nil
}

// drainServing は、いま使っている索引の、あとで作り直す記録（名前の変わった表から探したもの）を limit 件まで作り直す
// （1 回ごとに writeMu を持つ。待つあいだに切り替わっていれば、次の回から新しい索引に）。
func (s *Service) drainServing(ctx context.Context, limit int) error {
	done := 0
	for done < limit {
		ix := s.acquire()
		if ix == nil {
			return nil
		}
		var has int
		if err := ix.reader().QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM pending)`).Scan(&has); err != nil || has == 0 {
			ix.release()
			return err
		}
		s.writeMu.Lock()
		n, err := 0, error(nil)
		if s.cur.Load() == ix {
			n, err = s.drainOnce(ctx, ix)
		}
		s.writeMu.Unlock()
		ix.release()
		if err != nil || n == 0 {
			return err
		}
		done += n
	}
	return nil
}

// drainAll は、索引 ix の、あとで作り直す記録をすべて作り直す（ix を書くのが自分だけのとき・writeMu を持つときに呼ぶ）。
func (s *Service) drainAll(ctx context.Context, ix *indexDB) error {
	for {
		n, err := s.drainOnce(ctx, ix)
		if err != nil || n == 0 {
			return err
		}
	}
}

func (s *Service) drainOnce(ctx context.Context, ix *indexDB) (int, error) {
	rows, err := ix.w.QueryContext(ctx, `SELECT kind, rec_id FROM pending ORDER BY kind, rec_id LIMIT ?`, buildBatch)
	if err != nil {
		return 0, err
	}
	byKind := map[string][]int64{}
	var all []kindRec
	for rows.Next() {
		var r kindRec
		if err := rows.Scan(&r.kind, &r.id); err != nil {
			_ = rows.Close()
			return 0, err
		}
		byKind[r.kind] = append(byKind[r.kind], r.id)
		all = append(all, r)
	}
	if err := rows.Close(); err != nil || len(all) == 0 {
		return 0, err
	}
	docs, missing, err := s.buildIDs(ctx, byKind)
	if err != nil {
		return 0, err
	}
	err = s.writeDocs(ctx, ix, docs, missing, func(tx *sql.Tx) error {
		for _, r := range all {
			if _, err := tx.ExecContext(ctx, `DELETE FROM pending WHERE kind = ? AND rec_id = ?`, r.kind, r.id); err != nil {
				return err
			}
		}
		return nil
	})
	return len(all), err
}

// trimQueue は、反映した変更の控えを業務の DB から消す（使えない環境では、控えをためない）。
func (s *Service) trimQueue(ctx context.Context) {
	var err error
	if s.disabledReason() != "" {
		_, err = s.db.Write().ExecContext(ctx, `DELETE FROM search_queue`)
	} else if upto := s.trimBound(); upto > 0 {
		_, err = s.db.Write().ExecContext(ctx, `DELETE FROM search_queue WHERE id <= ?`, upto)
	}
	if err != nil && ctx.Err() == nil {
		slog.Warn("検索の変更の控えを片付けられませんでした", "error", err)
	}
}

// trimBound は、消してよい控えの番号（いまの索引が反映し終えた番号。作っている索引があれば、その追いつきに要る分を残す）。
func (s *Service) trimBound() int64 {
	cur := s.cur.Load()
	if cur == nil {
		return 0
	}
	b := cur.applied.Load()
	if nx := s.building.Load(); nx != nil {
		b = min(b, nx.applied.Load())
	}
	return b
}

// indexFailed は、いま使っている索引の読み書きの失敗を扱う。壊れていれば外し（使い終わったときに消す）、新しい索引を作り直す。
func (s *Service) indexFailed(err error) {
	if !isCorrupt(err) {
		return
	}
	s.writeMu.Lock()
	ix := s.cur.Swap(nil)
	s.writeMu.Unlock()
	if ix == nil {
		return
	}
	slog.Error("検索の索引が壊れています。外して作り直します", "error", err)
	ix.retire(true)
	if j, jerr := s.newJob(s.life, "索引のファイルが壊れていたため"); jerr == nil {
		s.launch(j)
	}
}

// ---------------------------------------------------------------------------
// 背景の係・止める
// ---------------------------------------------------------------------------

// Start は、索引を開き（要れば作り直しを始め）、変更を短い間隔で反映する係を動かす。返した関数で止める。
func (s *Service) Start(ctx context.Context) func() {
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer close(done)
		s.tick(ctx, false)
		t := time.NewTicker(time.Second)
		defer t.Stop()
		for n := 1; ; n++ {
			select {
			case <-ctx.Done():
				return
			case <-s.life.Done():
				return
			case <-t.C:
			}
			s.tick(ctx, n%30 == 0)
		}
	}()
	return func() {
		cancel()
		<-done
	}
}

func (s *Service) tick(ctx context.Context, trim bool) {
	j, err := s.open(ctx)
	if err != nil {
		if ctx.Err() == nil && !errors.Is(err, ErrClosed) {
			slog.Warn("検索の索引を開けません", "error", err)
		}
		return
	}
	s.launch(j)
	if s.cur.Load() != nil {
		if err := s.flush(ctx); err != nil && ctx.Err() == nil {
			slog.Warn("変更を検索の索引に反映できませんでした", "error", err)
			s.indexFailed(err)
		}
		if err := s.drainServing(ctx, 20000); err != nil && ctx.Err() == nil {
			slog.Warn("検索の索引の作り直し（名前の変わった記録）ができませんでした", "error", err)
		}
	}
	if _, _, err := s.checkpointWAL(ctx); err != nil && ctx.Err() == nil {
		slog.Debug("WAL をファイルへ移せませんでした", "error", err)
	}
	if trim {
		s.trimQueue(ctx)
	}
}

// walStat は、WAL をファイルへ移した結果（busy: 移しきれなかった・log: WAL の長さ・done: 移し終えた長さ）。
type walStat struct{ busy, log, done int }

// checkpointWAL は、業務の DB と、いま使っている索引の WAL の中身を、それぞれのファイルへ移す（PASSIVE。書き込みも読み取りも待たせない）。
// WAL に移していない書き込みが残っていると、読み取りはページを読むたびに WAL の中を探す。この SQLite（modernc）の Windows 版では、
// そこで全接続が共有する鍵を取るため、同時に探すと待ち合う（業務の DB の WAL に 600 ページ残すと、16 人同時の検索の毎秒の件数が 3 割減った。
// 移し終えれば、読み取りは WAL を見ずに済む）。SQLite は 1000 ページたまるまで自分では移さないので、背景の係が 1 秒ごとに移す。
// 移すものが無いときは何もしない（ファイルの同期もしない）。
func (s *Service) checkpointWAL(ctx context.Context) (mainStat, indexStat walStat, err error) {
	if err = s.readPool().QueryRowContext(ctx, `PRAGMA wal_checkpoint(PASSIVE)`).Scan(&mainStat.busy, &mainStat.log, &mainStat.done); err != nil {
		return mainStat, indexStat, fmt.Errorf("業務の DB: %w", err)
	}
	if ix := s.acquire(); ix != nil {
		defer ix.release()
		if err = ix.w.QueryRowContext(ctx, `PRAGMA wal_checkpoint(PASSIVE)`).Scan(&indexStat.busy, &indexStat.log, &indexStat.done); err != nil {
			return mainStat, indexStat, fmt.Errorf("索引: %w", err)
		}
	}
	return mainStat, indexStat, nil
}

// Close は、背景の係と作り直しを止め、索引と読み取りの接続を閉じる（作りかけの索引は消す）。
func (s *Service) Close() error {
	s.stop()
	s.wg.Wait()
	s.openMu.Lock()
	defer s.openMu.Unlock()
	if ix := s.cur.Swap(nil); ix != nil {
		ix.retire(false)
	}
	s.rqMu.Lock()
	s.rqFailed = true
	p := s.rq.Swap(nil)
	s.rqMu.Unlock()
	if p != nil {
		return p.Close()
	}
	return nil
}

// Rebuilding は、索引を作り直しているかを返す（アプリの更新の前に、終わるのを待つため）。
func (s *Service) Rebuilding() bool {
	s.jobMu.Lock()
	defer s.jobMu.Unlock()
	return s.job != nil
}

// WaitIdle は、作り直しが終わるまで待つ（試験と性能の測定で使う）。
func (s *Service) WaitIdle(ctx context.Context) error {
	for {
		s.jobMu.Lock()
		running := s.job != nil
		s.jobMu.Unlock()
		if !running {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(20 * time.Millisecond):
		}
	}
}

// ---------------------------------------------------------------------------
// 作り直しの指示・状況
// ---------------------------------------------------------------------------

// Reindex は、索引をすべて作り直す（管理者の指示。すでに作り直しているときは started が false）。
// 新しいファイルに作り、確かめてから切り替える。そのあいだも、いまの索引で探せる（結果は欠けない）。
func (s *Service) Reindex(ctx context.Context) (bool, error) {
	j, err := s.open(ctx)
	if err != nil {
		return false, err
	}
	if j != nil {
		s.launch(j)
		return true, nil
	}
	if s.disabledReason() != "" {
		return false, ErrUnavailable
	}
	j, err = s.newJob(ctx, "管理者が作り直しを指示したため")
	if err != nil || j == nil {
		return false, err
	}
	s.launch(j)
	return true, nil
}

// IndexState は、検索の画面に出す索引の状況（だれにでも出してよいことだけ）。
type IndexState struct {
	// State は ready（使える）・rebuilding（索引を作っている。できあがるまで結果が出ない）・unavailable（使えない）。
	// 使える索引を新しいファイルに作り直しているあいだは ready（いまの索引で探せ、結果は欠けない）
	State   string `json:"state"`
	Percent int    `json:"percent"`
	Message string `json:"message,omitempty"`
}

// indexState は、検索の結果に出す索引の状況。いま使っている索引があれば、作り直しのあいだも ready。
func (s *Service) indexState() IndexState {
	if msg := s.disabledReason(); msg != "" {
		return IndexState{State: "unavailable", Message: msg}
	}
	if s.cur.Load() != nil {
		return IndexState{State: "ready"}
	}
	s.jobMu.Lock()
	j := s.job
	s.jobMu.Unlock()
	if j != nil {
		st := j.status()
		return IndexState{State: "rebuilding", Percent: st.Percent, Message: "検索の索引を作っています。できあがるまで、検索の結果は出ません。"}
	}
	return IndexState{State: "unavailable", Message: "いまは横断検索を使えません（検索の索引がありません）。"}
}

// KindCount は、種類ごとの索引の件数。
type KindCount struct {
	Kind      string `json:"kind"`
	Label     string `json:"label"`
	Documents int64  `json:"documents"`
}

// Status は、管理の画面に出す索引の状況（search.index:manage の人だけ）。
type Status struct {
	State       string      `json:"state"`
	Message     string      `json:"message,omitempty"`
	Job         *JobStatus  `json:"job,omitempty"`
	LastJob     *JobStatus  `json:"last_job,omitempty"`
	Documents   int64       `json:"documents"`
	Pending     int64       `json:"pending"`
	Generation  int64       `json:"generation"`
	LastBuiltAt string      `json:"last_built_at"`
	IndexBytes  int64       `json:"index_bytes"`
	Kinds       []KindCount `json:"kinds"`
}

// Status は索引の状況を返す。
func (s *Service) Status(ctx context.Context) (*Status, error) {
	j, err := s.open(ctx)
	if err != nil {
		return nil, err
	}
	s.launch(j)
	st := &Status{Kinds: []KindCount{}}
	s.jobMu.Lock()
	running := s.job != nil
	if s.job != nil {
		js := s.job.status()
		st.Job = &js
	}
	if s.lastJob != nil {
		lj := *s.lastJob
		st.LastJob = &lj
	}
	s.jobMu.Unlock()
	ix := s.acquire()
	switch {
	case s.disabledReason() != "":
		st.State, st.Message = "unavailable", s.disabledReason()
	case running && ix != nil:
		st.State, st.Message = "rebuilding", "検索の索引を新しいファイルに作り直しています。終わるまでは、いまの索引で探せます（結果は欠けません）。"
	case running:
		st.State, st.Message = "rebuilding", "検索の索引を作っています。できあがるまで、検索の結果は出ません。"
	case ix == nil:
		st.State, st.Message = "unavailable", "検索の索引がありません。「作り直す」で作ってください。"
	default:
		st.State = "ready"
	}
	if ix == nil {
		return st, nil
	}
	defer ix.release()
	st.Generation = ix.gen
	st.LastBuiltAt = ix.meta(ctx, "last_built_at")
	counts := map[string]int64{}
	t := ix.kinds.Load()
	rows, err := ix.r.QueryContext(ctx, `SELECT kind_id, COUNT(*) FROM doc GROUP BY kind_id`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var id, n int64
		if err := rows.Scan(&id, &n); err != nil {
			_ = rows.Close()
			return nil, err
		}
		if t != nil {
			counts[t.byID[id]] = n
		}
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	for _, k := range Kinds() {
		st.Kinds = append(st.Kinds, KindCount{Kind: k.Name, Label: k.Label, Documents: counts[k.Name]})
		st.Documents += counts[k.Name]
	}
	var maxID, pend int64
	_ = s.readPool().QueryRowContext(ctx, `SELECT COALESCE(MAX(id), 0) FROM search_queue`).Scan(&maxID)
	if d := maxID - ix.applied.Load(); d > 0 {
		st.Pending = d
	}
	_ = ix.r.QueryRowContext(ctx, `SELECT COUNT(*) FROM pending`).Scan(&pend)
	st.Pending += pend
	for _, p := range []string{ix.path, ix.path + "-wal"} {
		if fi, err := os.Stat(p); err == nil {
			st.IndexBytes += fi.Size()
		}
	}
	return st, nil
}

// ---------------------------------------------------------------------------
// 見る人の種類
// ---------------------------------------------------------------------------

// newEnv は、見る人 p の検索の Env を作る（業務の DB は横断検索の読み取りの接続。Search は見る権限を確かめる前に読み取りの取引に替える）。
func (s *Service) newEnv(ctx context.Context, p *rbac.Principal) (*Env, error) {
	q := s.readPool()
	enabled, err := modules.EnabledSet(ctx, q)
	if err != nil {
		return nil, err
	}
	return &Env{ctx: ctx, q: q, p: p, enabled: enabled, svc: s, memo: map[string]any{}, now: time.Now()}, nil
}

// canSearch は、見る人がこの種類を探せるか（機能が有効で、権限のどれかを持つ）。細かい範囲は Visible で絞る。
func (e *Env) canSearch(k *Kind) bool {
	for _, m := range k.Modules {
		if !e.enabled[m] {
			return false
		}
	}
	if len(k.Perms) == 0 {
		return true
	}
	for _, perm := range k.Perms {
		if e.can(perm) {
			return true
		}
	}
	return false
}

// KindInfo は、見る人が探せる種類（絞り込みの画面に使う）。
type KindInfo struct {
	Kind       string   `json:"kind"`
	Label      string   `json:"label"`
	Statuses   []Option `json:"statuses"`
	Facets     []string `json:"facets"`
	SoftDelete bool     `json:"soft_delete"`
	// OwnTrash は、ごみ箱を人ごとに持つ種類（社内メール）。「削除済みを含む」で本人のごみ箱の分を探せる（trash.item:read は要らない）
	OwnTrash bool `json:"own_trash"`
	Unread   bool `json:"unread"`
}

// MetaResult は、検索の画面を開いたときに要ること。
type MetaResult struct {
	Kinds             []KindInfo `json:"kinds"`
	Index             IndexState `json:"index"`
	CanIncludeDeleted bool       `json:"can_include_deleted"`
	MaxQueryLength    int        `json:"max_query_length"`
	MaxTerms          int        `json:"max_terms"`
	MinTermLength     int        `json:"min_term_length"`
}

// Meta は、見る人が探せる種類と索引の状況を返す。
func (s *Service) Meta(ctx context.Context, p *rbac.Principal) (*MetaResult, error) {
	j, err := s.open(ctx)
	if err != nil {
		return nil, err
	}
	s.launch(j)
	env, err := s.newEnv(ctx, p)
	if err != nil {
		return nil, err
	}
	out := &MetaResult{Kinds: []KindInfo{}, Index: s.indexState(), CanIncludeDeleted: env.can(rbac.PermTrashRead),
		MaxQueryLength: MaxQueryRunes, MaxTerms: MaxTerms, MinTermLength: MinTermRunes}
	for _, k := range Kinds() {
		if !env.canSearch(k) {
			continue
		}
		st := k.Statuses
		if st == nil {
			st = []Option{}
		}
		fc := k.Facets
		if fc == nil {
			fc = []string{}
		}
		out.Kinds = append(out.Kinds, KindInfo{Kind: k.Name, Label: k.Label, Statuses: st, Facets: fc, SoftDelete: k.SoftDelete,
			OwnTrash: k.OwnTrash, Unread: k.Unread != nil})
	}
	return out, nil
}
