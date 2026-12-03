package server

// 機械が読む死活の確かめ。
//
//	GET /api/health  親機の中から読む（ログインは要らない）
//
// 会社・利用者・場所・秘密は入れない（版はコミットの印を除いたもの）。?format=text なら「名前=値」の行（シェルで読むため）。

import (
	"context"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"gyomu/app/internal/httpx"
)

// HealthReport は、死活の確かめの中身。
type HealthReport struct {
	// Status は ok・degraded（誤りが多い）・failing（データベース・移行の失敗）
	Status            string `json:"status"`
	Edition           string `json:"edition"`
	Version           string `json:"version"`
	SchemaVersion     int    `json:"schema_version"`
	PendingMigrations int    `json:"pending_migrations"`
	Database          string `json:"database"`
	Draining          bool   `json:"draining"`
	InflightWrites    int64  `json:"inflight_writes"`
	LongOps           int64  `json:"long_ops"`
	Jobs              int    `json:"jobs"`
	Requests5m        int64  `json:"requests_5m"`
	Errors5m          int64  `json:"errors_5m"`
	UptimeSeconds     int64  `json:"uptime_seconds"`
	// P95MS は、この 5 分の API の応答のうち、遅いほうから 5% 目の速さ（ミリ秒。おおよその値）。
	P95MS int64 `json:"p95_ms"`
	// Logins5m・LoginFailures5m は、この 5 分のログインの試みと、通らなかった数。
	// 試みが続いているのに 1 つも通っていなければ、「ログインできない」ことに人が気づく前に分かる。
	// ログイン ID・送信元は数に入れない（誰が失敗したかは、これまでどおり業務の DB の認証の記録だけ）
	Logins5m        int64 `json:"logins_5m"`
	LoginFailures5m int64 `json:"login_failures_5m"`
	// Refusals は、起動からの、認証の無い要求・認証の通らなかった要求を断った数（種類 → 数。refusals.go。業務の DB には残さない）
	Refusals map[string]int64 `json:"refusals,omitempty"`
}

// Health は、いまの死活の確かめの中身を返す。
func (s *Server) Health(ctx context.Context) HealthReport {
	rep := HealthReport{
		Edition: "local", Version: publicVersion(s.version), Database: "ok",
		Draining:       s.maint.draining.Load(),
		InflightWrites: s.maint.writes.Load(), LongOps: s.maint.longs.Load(), Jobs: len(s.busyJobs()),
	}
	rep.Requests5m, rep.Errors5m = s.metrics.last5()
	rep.P95MS = s.metrics.p95MS()
	rep.Logins5m, rep.LoginFailures5m = s.metrics.lastLogins5()
	rep.UptimeSeconds = int64(time.Since(s.metrics.startedAt()).Seconds())
	rep.Refusals = s.refusals.snapshot()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	dbOK := true
	var one int
	if err := s.db.Read().QueryRowContext(ctx, `SELECT 1`).Scan(&one); err != nil {
		rep.Database, dbOK = "error", false
	} else if cur, pending, err := s.db.Pending(ctx); err != nil {
		rep.Database, dbOK = "error", false
	} else {
		rep.SchemaVersion, rep.PendingMigrations = cur, len(pending)
	}
	switch {
	case !dbOK || rep.PendingMigrations > 0:
		rep.Status = "failing"
	case rep.Requests5m >= 20 && rep.Errors5m*20 >= rep.Requests5m:
		rep.Status = "degraded" // この 5 分の要求の 5% 以上が 500 番台
	default:
		rep.Status = "ok"
	}
	return rep
}

// Text は、「名前=値」の行（決まった順）。
func (h HealthReport) Text() string {
	var b strings.Builder
	for _, kv := range [][2]any{
		{"status", h.Status}, {"edition", h.Edition}, {"version", h.Version}, {"schema_version", h.SchemaVersion},
		{"pending_migrations", h.PendingMigrations}, {"database", h.Database},
		{"draining", h.Draining}, {"inflight_writes", h.InflightWrites},
		{"long_ops", h.LongOps}, {"jobs", h.Jobs}, {"requests_5m", h.Requests5m}, {"errors_5m", h.Errors5m},
		{"uptime_seconds", h.UptimeSeconds},
		{"p95_ms", h.P95MS}, {"logins_5m", h.Logins5m}, {"login_failures_5m", h.LoginFailures5m},
	} {
		fmt.Fprintf(&b, "%s=%v\n", kv[0], kv[1])
	}
	// 断った要求の数（refused.<種類>=数。種類の名前の順）
	kinds := make([]string, 0, len(h.Refusals))
	for k := range h.Refusals {
		kinds = append(kinds, k)
	}
	sort.Strings(kinds)
	for _, k := range kinds {
		fmt.Fprintf(&b, "refused.%s=%d\n", k, h.Refusals[k])
	}
	return b.String()
}

func (s *Server) writeHealth(w http.ResponseWriter, r *http.Request) {
	rep := s.Health(r.Context())
	w.Header().Set("Cache-Control", "no-store")
	code := http.StatusOK
	if rep.Status == "failing" {
		code = http.StatusServiceUnavailable
	}
	if r.URL.Query().Get("format") == "text" {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(code)
		_, _ = w.Write([]byte(rep.Text()))
		return
	}
	httpx.WriteJSON(w, code, rep)
}

// busyJobs は、動いている背景の長い作業の名前。
func (s *Server) busyJobs() []string {
	var jobs []string
	if s.search != nil && s.search.Rebuilding() {
		jobs = append(jobs, "横断検索の索引の作り直し")
	}
	if s.trash != nil && s.trash.Busy() {
		jobs = append(jobs, "ごみ箱の完全削除")
	}
	return jobs
}

// handleHealth は GET /api/health（ログインは要らない。会社・利用者・場所・秘密は返さない）。
func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) error {
	s.writeHealth(w, r)
	return nil
}

// ---------------------------------------------------------------------------
// この 5 分の要求と誤り（API だけ。死活の確かめそのものは数えない）
// ---------------------------------------------------------------------------

type requestMetrics struct {
	mu      sync.Mutex
	now     func() time.Time
	started time.Time
	minute  [5]int64
	total   [5]int64
	errors  [5]int64
	// logins・loginFails は、この 5 分のログインの試みと、通らなかった数。
	// ログイン ID・送信元は持たない（数だけ）
	logins     [5]int64
	loginFails [5]int64
	// latency は、応答の速さの数（分の枠 × 目盛り。いちばん上を超えた分は、最後の枠に入る）
	latency [5][len(latencyBucketsMS) + 1]int64
}

// latencyBucketsMS は、応答の速さの目盛り（ミリ秒）。95% の値は、この目盛りの上の端で答える（おおよその値）。
var latencyBucketsMS = [...]int64{5, 10, 25, 50, 100, 250, 500, 1000, 2500, 5000}

// latencyOverMS は、いちばん上の目盛りを超えたときに答える値（5 秒より遅い、という意味）。
const latencyOverMS = 10000

// loginPath は、ログインの口（この経路だけ、通った・通らなかったを数える）。
const loginPath = "/api/auth/login"

func (m *requestMetrics) clock() time.Time {
	if m.now != nil {
		return m.now()
	}
	return time.Now()
}

func (m *requestMetrics) startedAt() time.Time {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.started.IsZero() {
		m.started = m.clock()
	}
	return m.started
}

// record は、1 つの要求の結果を数える（状態・かかった時間・ログインの口かどうか）。
func (m *requestMetrics) record(status int, login bool, took time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	b := m.bucket()
	m.total[b]++
	if status >= 500 {
		m.errors[b]++
	}
	if login {
		m.logins[b]++
		// 通ったのは 2xx だけ（401・429・503 は、通らなかったこと）
		if status < 200 || status >= 300 {
			m.loginFails[b]++
		}
	}
	m.latency[b][latencyBucket(took)]++
}

// bucket は、いまの分の枠を返す（分が変わっていれば、その枠を空にする）。呼ぶ側で mu を持つこと。
func (m *requestMetrics) bucket() int64 {
	idx := m.clock().Unix() / 60
	b := idx % 5
	if m.minute[b] != idx {
		m.minute[b], m.total[b], m.errors[b] = idx, 0, 0
		m.logins[b], m.loginFails[b] = 0, 0
		m.latency[b] = [len(latencyBucketsMS) + 1]int64{}
	}
	return b
}

// latencyBucket は、かかった時間が入る目盛りの位置。
func latencyBucket(d time.Duration) int {
	ms := d.Milliseconds()
	for i, edge := range latencyBucketsMS {
		if ms <= edge {
			return i
		}
	}
	return len(latencyBucketsMS)
}

// live は、いま数に入れてよい分の枠か（5 分より前の枠は数えない）。呼ぶ側で mu を持つこと。
func (m *requestMetrics) live(b int) bool {
	idx := m.clock().Unix() / 60
	return m.minute[b] > idx-5 && m.minute[b] <= idx
}

func (m *requestMetrics) last5() (total, errors int64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for b := range m.minute {
		if m.live(b) {
			total += m.total[b]
			errors += m.errors[b]
		}
	}
	return total, errors
}

// lastLogins5 は、この 5 分のログインの試みと、通らなかった数。
func (m *requestMetrics) lastLogins5() (tries, failures int64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for b := range m.minute {
		if m.live(b) {
			tries += m.logins[b]
			failures += m.loginFails[b]
		}
	}
	return tries, failures
}

// p95MS は、この 5 分の応答のうち、遅いほうから 5% 目の速さ（目盛りの上の端。要求が無ければ 0）。
func (m *requestMetrics) p95MS() int64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	var sum [len(latencyBucketsMS) + 1]int64
	var total int64
	for b := range m.minute {
		if !m.live(b) {
			continue
		}
		for i, n := range m.latency[b] {
			sum[i] += n
			total += n
		}
	}
	if total == 0 {
		return 0
	}
	// 95% 目に届く目盛りを探す（切り上げ）
	target := (total*95 + 99) / 100
	var seen int64
	for i, n := range sum {
		seen += n
		if seen >= target {
			if i == len(latencyBucketsMS) {
				return latencyOverMS
			}
			return latencyBucketsMS[i]
		}
	}
	return latencyOverMS
}

type metricsRecorder struct {
	http.ResponseWriter
	status int
}

func (w *metricsRecorder) WriteHeader(code int) {
	if w.status == 0 {
		w.status = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *metricsRecorder) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.ResponseWriter.Write(b)
}

// Unwrap は、応答の書き込みの期限を延ばす仕組み（http.ResponseController）のため。
func (w *metricsRecorder) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// middleware は、API の要求と誤り（500 番台）・応答の速さ・ログインが通ったかを数える。
func (m *requestMetrics) middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/api/") || r.URL.Path == "/api/health" {
			next.ServeHTTP(w, r)
			return
		}
		login := r.Method == http.MethodPost && r.URL.Path == loginPath
		started := m.clock()
		rec := &metricsRecorder{ResponseWriter: w}
		defer func() {
			if rec.status == 0 {
				rec.status = http.StatusOK
			}
			m.record(rec.status, login, m.clock().Sub(started))
		}()
		next.ServeHTTP(rec, r)
	})
}
