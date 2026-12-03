package search

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io/fs"
	"math/rand"
	"os"
	"path/filepath"
	"runtime"
	"runtime/pprof"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"gyomu/app/internal/modules"
	"gyomu/app/internal/notify"
	"gyomu/app/internal/rbac"
	"gyomu/app/internal/store"
	"gyomu/app/internal/testfixture"
	"gyomu/app/internal/timeutil"
)

// ---------------------------------------------------------------------------
// 横断検索の性能の確かめ。GYOMU_PERF=1 のときだけ動かす（ふだんの go test では飛ばす）。
//
//	GYOMU_PERF=1 GYOMU_PERF_OUT=perf.json go test ./internal/search/ -run TestSearchPerformance -timeout 60m -v
//
// 記録を約 10 万件（うち添付ファイル・共有資料を 1 万件）入れて、次を測り、GYOMU_PERF_OUT に JSON で書く。
//   - 索引をはじめから作る時間と、索引の大きさ
//   - 10 人・50 人が同時に探したときの応答時間（中央値・95%・99%・最大）
//   - 多くの記録に当たる言葉（上限の 2 万件に届く）で探したときの時間
//   - 1 件を直してから次の検索に出るまでの時間・1000 件をまとめて直したあとの次の検索の時間
//   - 作り直しの時間と、作り直しのあいだの検索の応答時間
//
// 種類を足したとき（社内メールなど）は、同じパッケージの試験のファイルの init で registerPerfGenerator を呼び、
// その種類の記録の作り方を足す（perfGenerators の順に作る。先に作った記録の番号は perfEnv.ids から使える）。
// 見る権限の決まりのうち HTTP 層が持つもの（お知らせ・申請・期限）は、ここでは簡単なもので代える。
// ---------------------------------------------------------------------------

// perfCommon は、作るすべての記録に入れる語（上限の 2 万件に届く検索を測るため）。
const perfCommon = "性能試験"

var perfWords = []string{
	"アルミ", "ステンレス", "部品", "加工", "切削", "溶接", "塗装", "組立", "検査", "納期", "図面", "試作", "量産", "金型",
	"治具", "ボルト", "ナット", "シャフト", "ブラケット", "フランジ", "カバー", "ケース", "パネル", "東京", "大阪", "名古屋",
	"福岡", "打ち合わせ", "定期点検", "出荷", "梱包", "品質", "改善", "報告", "月次", "予算", "請求", "入金", "確認", "変更",
}

var perfJoints = []string{"の", "と", "を", "・", "に", " "}

// perfQueries は、同時の検索で使う言葉（2 文字・3 文字以上・番号・複数の語）。
var perfQueries = []string{
	"部品", "アルミ 加工", "ステンレス", "打ち合わせ", "納期 確認", "東京", "Q-P00012", "定期点検", "図面 試作",
	"品質 改善 報告", "ボルト", "名古屋 出荷", "株式会社", "見積", "溶接", "月次 予算",
}

// ひとりで探したときに測る言葉（目標は、3 文字以上の語と 2 文字の語で分けてある）。
var (
	perfQueries3 = []string{"ステンレス", "打ち合わせ", "定期点検", "Q-P00012", "株式会社", "ブラケット", "シャフト", "フランジ"}
	perfQueries2 = []string{"部品", "加工", "東京", "大阪", "納期", "図面", "溶接", "品質"}
)

// perfEnv は、作り方（perfGenerator）に渡す乱数と、先に作った記録の番号（種類の名前ごと）。
type perfEnv struct {
	r   *rand.Rand
	now string
	ids map[string][]int64
}

func (e *perfEnv) pick(name string) int64 {
	l := e.ids[name]
	if len(l) == 0 {
		return 0
	}
	return l[e.r.Intn(len(l))]
}

func (e *perfEnv) word() string { return perfWords[e.r.Intn(len(perfWords))] }

// text は、n 個の語をつないだ文を作る。
func (e *perfEnv) text(n int) string {
	var b strings.Builder
	for i := 0; i < n; i++ {
		if i > 0 {
			b.WriteString(perfJoints[e.r.Intn(len(perfJoints))])
		}
		b.WriteString(e.word())
	}
	return b.String()
}

func (e *perfEnv) date() string {
	return time.Date(2025, 4, 1, 0, 0, 0, 0, time.UTC).AddDate(0, 0, e.r.Intn(540)).Format("2006-01-02")
}

func (e *perfEnv) amount() int64 { return int64(1000 * (1 + e.r.Intn(3000))) }

// perfGenerator は、1 つの種類の記録の作り方。
type perfGenerator struct {
	Name  string
	Count int
	Gen   func(ctx context.Context, tx *sql.Tx, e *perfEnv, n int) error
}

var perfGenerators []perfGenerator

// registerPerfGenerator は、性能の確かめで作る記録の作り方を足す（種類を足したときに、その種類の試験のファイルの init から呼ぶ）。
func registerPerfGenerator(g perfGenerator) { perfGenerators = append(perfGenerators, g) }

// perfInsert は、query を n 回（引数は args(i)）実行し、作った行の番号を返す。
func perfInsert(ctx context.Context, tx *sql.Tx, n int, query string, args func(i int) []any) ([]int64, error) {
	st, err := tx.PrepareContext(ctx, query)
	if err != nil {
		return nil, err
	}
	defer func() { _ = st.Close() }()
	ids := make([]int64, 0, n)
	for i := 0; i < n; i++ {
		res, err := st.ExecContext(ctx, args(i)...)
		if err != nil {
			return nil, fmt.Errorf("%d 件目: %w", i+1, err)
		}
		id, err := res.LastInsertId()
		if err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, nil
}

// perfSimple は、1 つの表に n 件を作り、番号を e.ids[name] に残す作り方。
func perfSimple(name string, count int, query string, args func(e *perfEnv, i int) []any) perfGenerator {
	return perfGenerator{Name: name, Count: count, Gen: func(ctx context.Context, tx *sql.Tx, e *perfEnv, n int) error {
		ids, err := perfInsert(ctx, tx, n, query, func(i int) []any { return args(e, i) })
		e.ids[name] = ids
		return err
	}}
}

func init() {
	registerPerfGenerator(perfSimple("customer", 3000, `INSERT INTO customer (code, name, name_kana, department_id, staff_employee_id,
        phone, note, created_at, created_by, updated_at) VALUES (?, ?, '', ?, ?, ?, ?, ?, ?, ?)`, func(e *perfEnv, i int) []any {
		return []any{fmt.Sprintf("P%05d", i), "株式会社" + e.word() + e.word(), e.pick("department"), e.pick("employee"),
			fmt.Sprintf("0%d-%04d-%04d", 3+e.r.Intn(6), e.r.Intn(10000), e.r.Intn(10000)), e.text(6) + " " + perfCommon, e.now, e.pick("user"), e.now}
	}))
	registerPerfGenerator(perfGenerator{Name: "quote", Count: 22000, Gen: func(ctx context.Context, tx *sql.Tx, e *perfEnv, n int) error {
		ids, err := perfInsert(ctx, tx, n, `INSERT INTO quote (quote_no, customer_id, subject, quoted_on, status, staff_employee_id,
            department_id, subtotal, tax_total, total, note, created_at, created_by, updated_at)
            VALUES (?, ?, ?, ?, 'draft', ?, ?, ?, 0, ?, ?, ?, ?, ?)`, func(i int) []any {
			amt := e.amount()
			return []any{fmt.Sprintf("Q-P%06d", i), e.pick("customer"), e.text(3) + "の見積", e.date(), e.pick("employee"),
				e.pick("department"), amt, amt, e.text(10) + " " + perfCommon, e.now, e.pick("user"), e.now}
		})
		if err != nil {
			return err
		}
		e.ids["quote"] = ids
		_, err = perfInsert(ctx, tx, 2*len(ids), `INSERT INTO quote_line (quote_id, line_no, item_name, amount) VALUES (?, ?, ?, ?)`,
			func(i int) []any { return []any{ids[i/2], i%2 + 1, e.text(2), int64(500 * (1 + e.r.Intn(200)))} })
		return err
	}})
	registerPerfGenerator(perfSimple("sales_order", 8000, `INSERT INTO sales_order (order_no, customer_id, subject, ordered_on, status,
        staff_employee_id, department_id, total, created_at, created_by, updated_at) VALUES (?, ?, ?, ?, 'open', ?, ?, ?, ?, ?, ?)`,
		func(e *perfEnv, i int) []any {
			return []any{fmt.Sprintf("O-P%06d", i), e.pick("customer"), e.text(4) + " " + perfCommon, e.date(), e.pick("employee"),
				e.pick("department"), e.amount(), e.now, e.pick("user"), e.now}
		}))
	registerPerfGenerator(perfSimple("delivery", 6000, `INSERT INTO delivery (delivery_no, customer_id, order_id, delivered_on, status,
        department_id, total, note, created_at, created_by, updated_at) VALUES (?, ?, ?, ?, 'issued', ?, ?, ?, ?, ?, ?)`,
		func(e *perfEnv, i int) []any {
			return []any{fmt.Sprintf("D-P%06d", i), e.pick("customer"), e.pick("sales_order"), e.date(), e.pick("department"),
				e.amount(), e.text(5) + " " + perfCommon, e.now, e.pick("user"), e.now}
		}))
	registerPerfGenerator(perfSimple("invoice", 6000, `INSERT INTO invoice (invoice_no, customer_id, invoiced_on, status, department_id,
        total, note, created_at, created_by, updated_at) VALUES (?, ?, ?, 'issued', ?, ?, ?, ?, ?, ?)`, func(e *perfEnv, i int) []any {
		return []any{fmt.Sprintf("I-P%06d", i), e.pick("customer"), e.date(), e.pick("department"), e.amount(),
			e.text(5) + " " + perfCommon, e.now, e.pick("user"), e.now}
	}))
	registerPerfGenerator(perfSimple("payment", 5000, `INSERT INTO payment (customer_id, paid_on, amount, method, department_id, note,
        created_at, created_by, updated_at) VALUES (?, ?, ?, 'transfer', ?, ?, ?, ?, ?)`, func(e *perfEnv, i int) []any {
		return []any{e.pick("customer"), e.date(), e.amount(), e.pick("department"), e.text(3) + " " + perfCommon, e.now, e.pick("user"), e.now}
	}))
	registerPerfGenerator(perfSimple("project", 1000, `INSERT INTO project (project_no, name, customer_id, manager_employee_id,
        department_id, status, start_on, note, created_at, created_by, updated_at) VALUES (?, ?, ?, ?, ?, 'active', ?, ?, ?, ?, ?)`,
		func(e *perfEnv, i int) []any {
			return []any{fmt.Sprintf("PJ-P%05d", i), e.text(3) + "案件", e.pick("customer"), e.pick("employee"), e.pick("department"),
				e.date(), e.text(6) + " " + perfCommon, e.now, e.pick("user"), e.now}
		}))
	registerPerfGenerator(perfSimple("process_task", 5000, `INSERT INTO process_task (project_id, name, assignee_employee_id,
        planned_start_on, planned_end_on, status, note, created_at, updated_at) VALUES (?, ?, ?, '2026-09-01', '2026-09-30', 'doing', ?, ?, ?)`,
		func(e *perfEnv, i int) []any {
			return []any{e.pick("project"), e.text(2) + "の工程", e.pick("employee"), e.text(4) + " " + perfCommon, e.now, e.now}
		}))
	registerPerfGenerator(perfSimple("work_log", 10000, `INSERT INTO work_log (employee_id, work_date, project_id, minutes, note,
        created_at, created_by) VALUES (?, ?, ?, ?, ?, ?, ?)`, func(e *perfEnv, i int) []any {
		return []any{e.pick("employee"), e.date(), e.pick("project"), 30 + e.r.Intn(300), e.text(4) + " " + perfCommon, e.now, e.pick("user")}
	}))
	registerPerfGenerator(perfSimple("item", 1000, `INSERT INTO item (code, name, unit, unit_cost, location, note, created_at, updated_at)
        VALUES (?, ?, '個', ?, ?, ?, ?, ?)`, func(e *perfEnv, i int) []any {
		return []any{fmt.Sprintf("M-P%05d", i), e.word() + e.word() + "（" + e.word() + "）", 100 + e.r.Intn(5000), e.word() + "倉庫",
			e.text(3) + " " + perfCommon, e.now, e.now}
	}))
	registerPerfGenerator(perfSimple("stock_move", 5000, `INSERT INTO stock_move (item_id, moved_on, kind, quantity_milli, unit_cost,
        amount, note, created_at, created_by) VALUES (?, ?, 'receive', ?, 100, ?, ?, ?, ?)`, func(e *perfEnv, i int) []any {
		return []any{e.pick("item"), e.date(), 1000 * (1 + e.r.Intn(50)), int64(100 * (1 + e.r.Intn(50))), e.text(3) + " " + perfCommon, e.now, e.pick("user")}
	}))
	registerPerfGenerator(perfGenerator{Name: "expense_claim", Count: 4000, Gen: func(ctx context.Context, tx *sql.Tx, e *perfEnv, n int) error {
		ids, err := perfInsert(ctx, tx, n, `INSERT INTO expense_claim (claim_no, employee_id, title, status, total, note, created_at,
            created_by, updated_at) VALUES (?, ?, ?, 'draft', ?, ?, ?, ?, ?)`, func(i int) []any {
			return []any{fmt.Sprintf("E-P%06d", i), e.pick("employee"), e.text(3) + "の経費", e.amount(), e.text(4) + " " + perfCommon,
				e.now, e.pick("user"), e.now}
		})
		if err != nil {
			return err
		}
		e.ids["expense_claim"] = ids
		_, err = perfInsert(ctx, tx, len(ids), `INSERT INTO expense_line (claim_id, line_no, spent_on, category, description, amount,
            tax_rate) VALUES (?, 1, ?, 'transport', ?, ?, 10)`, func(i int) []any {
			return []any{ids[i], e.date(), e.text(2), int64(100 * (1 + e.r.Intn(100)))}
		})
		return err
	}})
	registerPerfGenerator(perfSimple("claim", 1000, `INSERT INTO claim (claim_no, customer_id, received_on, title, detail, status,
        created_at, updated_at) VALUES (?, ?, ?, ?, ?, 'open', ?, ?)`, func(e *perfEnv, i int) []any {
		return []any{fmt.Sprintf("C-P%05d", i), e.pick("customer"), e.date(), e.text(3) + "の件", e.text(12) + " " + perfCommon, e.now, e.now}
	}))
	registerPerfGenerator(perfSimple("schedule_event", 10000, `INSERT INTO schedule_event (title, start_at, end_at, scope,
        owner_employee_id, department_id, location, note, is_private, created_by, created_at, updated_at)
        VALUES (?, ?, ?, 'personal', ?, ?, ?, ?, ?, ?, ?, ?)`, func(e *perfEnv, i int) []any {
		d := e.date()
		private := 0
		if e.r.Intn(10) == 0 {
			private = 1
		}
		return []any{e.text(3) + "の打ち合わせ", d + "T01:00:00Z", d + "T02:00:00Z", e.pick("employee"), e.pick("department"), e.word(),
			e.text(4) + " " + perfCommon, private, e.pick("user"), e.now, e.now}
	}))
	registerPerfGenerator(perfSimple("board_post", 2000, `INSERT INTO board_post (title, body, category, department_id, status,
        published_at, author_user_id, created_at, updated_at) VALUES (?, ?, 'info', ?, 'published', ?, ?, ?, ?)`, func(e *perfEnv, i int) []any {
		var dept any
		if e.r.Intn(2) == 0 {
			dept = e.pick("department")
		}
		return []any{e.text(3), e.text(20) + " " + perfCommon, dept, e.now, e.pick("user"), e.now, e.now}
	}))
	registerPerfGenerator(perfGenerator{Name: "notification", Count: 5000, Gen: func(ctx context.Context, tx *sql.Tx, e *perfEnv, n int) error {
		ids, err := perfInsert(ctx, tx, n, `INSERT INTO notification (kind, severity, title, body, created_at) VALUES ('system', 'info', ?, ?, ?)`,
			func(i int) []any { return []any{e.text(3) + "のお知らせ", e.text(8) + " " + perfCommon, e.now} })
		if err != nil {
			return err
		}
		e.ids["notification"] = ids
		_, err = perfInsert(ctx, tx, len(ids), `INSERT INTO notification_recipient (notification_id, user_id) VALUES (?, ?)`,
			func(i int) []any { return []any{ids[i], e.pick("user")} })
		return err
	}})
	registerPerfGenerator(perfGenerator{Name: "document", Count: 4000, Gen: func(ctx context.Context, tx *sql.Tx, e *perfEnv, n int) error {
		ids, err := perfInsert(ctx, tx, n, `INSERT INTO document (title, description, target_all, current_version, status, created_at,
            created_by, updated_at) VALUES (?, ?, 1, 1, 'published', ?, ?, ?)`, func(i int) []any {
			return []any{fmt.Sprintf("%s（%d）", e.text(2), i), e.text(6) + " " + perfCommon, e.now, e.pick("user"), e.now}
		})
		if err != nil {
			return err
		}
		e.ids["document"] = ids
		_, err = perfInsert(ctx, tx, len(ids), `INSERT INTO document_version (document_id, version_no, original_name, stored_name, ext,
            format, content_type, size_bytes, sha256, created_at) VALUES (?, 1, ?, ?, '.pdf', 'pdf', 'application/pdf', 1000, 'x', ?)`,
			func(i int) []any {
				return []any{ids[i], fmt.Sprintf("%s_%d.pdf", e.word(), i), fmt.Sprintf("perf/doc%d.pdf", i), e.now}
			})
		return err
	}})
	registerPerfGenerator(perfSimple("attachment", 6000, `INSERT INTO attachment (owner_type, owner_id, original_name, stored_name, ext,
        size_bytes, content_type, uploaded_by, uploaded_at) VALUES ('quote', ?, ?, ?, '.pdf', 1000, 'application/pdf', ?, ?)`,
		func(e *perfEnv, i int) []any {
			return []any{e.pick("quote"), fmt.Sprintf("%s_%s_%d_%s.pdf", e.word(), e.word(), i, perfCommon), fmt.Sprintf("perf/at%d.pdf", i), e.pick("user"), e.now}
		}))
}

type perfLatency struct {
	Users   int     `json:"users"`
	Queries int     `json:"queries"`
	Errors  int     `json:"errors"`
	P50Ms   float64 `json:"p50_ms"`
	P95Ms   float64 `json:"p95_ms"`
	P99Ms   float64 `json:"p99_ms"`
	MaxMs   float64 `json:"max_ms"`
	MeanMs  float64 `json:"mean_ms"`
	QPS     float64 `json:"queries_per_second"`
}

type perfSingleResult struct {
	Name    string  `json:"name"`
	Queries int     `json:"queries"`
	P50Ms   float64 `json:"p50_ms"`
	P95Ms   float64 `json:"p95_ms"`
	MaxMs   float64 `json:"max_ms"`
}

// perfPhase は、1 回の検索の段階ごとの時間（どこに時間がかかるかを見るため）。
type perfPhase struct {
	Who          string  `json:"who"`
	Query        string  `json:"query"`
	Candidates   int     `json:"candidates"`
	Allowed      int     `json:"allowed"`
	FlushMs      float64 `json:"flush_ms"`
	CandidatesMs float64 `json:"candidates_ms"`
	AuthorizeMs  float64 `json:"authorize_ms"`
	PresentMs    float64 `json:"present_ms"`
}

// perfPhases は、Search と同じ段階（反映・候補・見る権限・結果を作る）を順に呼んで、それぞれの時間を測る。
func perfPhases(ctx context.Context, t *testing.T, s *Service, who string, p *rbac.Principal, text string) perfPhase {
	t.Helper()
	q, err := ParseQuery(text)
	if err != nil {
		t.Fatal(err)
	}
	req := Request{Q: text}
	if err := req.normalize(); err != nil {
		t.Fatal(err)
	}
	env, err := s.newEnv(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	kinds := s.searchKinds(env, req)
	out := perfPhase{Who: who, Query: text}
	t0 := time.Now()
	if err := s.flush(ctx); err != nil {
		t.Fatal(err)
	}
	out.FlushMs = durMs(time.Since(t0))
	t0 = time.Now()
	cands, err := s.candidates(ctx, s.index(), q, kinds, req.Filters)
	if err != nil {
		t.Fatal(err)
	}
	out.CandidatesMs = durMs(time.Since(t0))
	var auth, pres time.Duration
	for _, k := range kinds {
		ids := cands[k.Name]
		out.Candidates += len(ids)
		if len(ids) == 0 {
			continue
		}
		t1 := time.Now()
		allowed, _, err := s.authorize(env, k, ids, req.Filters)
		auth += time.Since(t1)
		if err != nil {
			t.Fatal(err)
		}
		out.Allowed += len(allowed)
		if len(allowed) > 0 {
			t2 := time.Now()
			if _, err := s.present(env, k, q, allowed[:min(req.PerPage, len(allowed))], req.Filters); err != nil {
				t.Fatal(err)
			}
			pres += time.Since(t2)
		}
	}
	out.AuthorizeMs, out.PresentMs = durMs(auth), durMs(pres)
	return out
}

// perfPlan は、候補を出す問い合わせの実行計画を書く（索引の使い方を確かめるため）。
func perfPlan(ctx context.Context, t *testing.T, s *Service, text string) {
	t.Helper()
	q, err := ParseQuery(text)
	if err != nil {
		t.Fatal(err)
	}
	ix := s.index()
	query, args, _ := candidateQuery(ix, q, []*Kind{kindByName("quote"), kindByName("customer")}, Filters{})
	rows, err := ix.r.QueryContext(ctx, `EXPLAIN QUERY PLAN `+query, args...)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id, parent, notUsed int
		var detail string
		if err := rows.Scan(&id, &parent, &notUsed, &detail); err != nil {
			t.Fatal(err)
		}
		t.Logf("実行計画: %s", detail)
	}
}

type perfCommonResult struct {
	Who         string   `json:"who"`
	Ms          float64  `json:"ms"`
	Groups      int      `json:"groups"`
	Visible     int      `json:"visible"`
	CappedKinds []string `json:"capped_kinds"`
}

type perfReport struct {
	GeneratedAt     string         `json:"generated_at"`
	Go              string         `json:"go"`
	OS              string         `json:"os"`
	CPUs            int            `json:"cpus"`
	Records         map[string]int `json:"records"`
	TotalRecords    int            `json:"total_records"`
	GenerateSeconds float64        `json:"generate_seconds"`
	Index           struct {
		Documents       int64   `json:"documents"`
		BuildSeconds    float64 `json:"build_seconds"`
		DocsPerSecond   float64 `json:"docs_per_second"`
		Bytes           int64   `json:"bytes"`
		ReaderMmapBytes int64   `json:"reader_mmap_bytes"`
	} `json:"index"`
	Phases            []perfPhase        `json:"phases"`
	Single            []perfSingleResult `json:"single_user"`
	Search            []perfLatency      `json:"search"`
	CommonTerm        []perfCommonResult `json:"common_term"`
	UpdateToVisibleMs float64            `json:"update_to_visible_ms"`
	BulkUpdate        struct {
		Records      int64   `json:"records"`
		UpdateMs     float64 `json:"update_ms"`
		NextSearchMs float64 `json:"next_search_ms"`
	} `json:"bulk_update"`
	Reindex struct {
		Seconds      float64     `json:"seconds"`
		DuringSearch perfLatency `json:"during_search"`
		// UntilDone は、2 回目の作り直しの初めから終わりまで、10 人が探し続けたときの応答時間（
		// DuringSearch は初めの 100 回だけで、作り直しの重い段階を含まないことがある）
		UntilDone        *perfLatency `json:"during_search_until_done,omitempty"`
		UntilDoneSeconds float64      `json:"until_done_seconds,omitempty"`
	} `json:"reindex"`
	HeapMB float64 `json:"heap_mb"`
}

// perfRunUntil は、ps の人が、stop が閉じるまで探し続けたときの応答時間をまとめる（最後の 1 回は閉じたあとに終わることがある）。
func perfRunUntil(ctx context.Context, t *testing.T, s *Service, ps []*rbac.Principal, seed int64, stop <-chan struct{}) perfLatency {
	t.Helper()
	var (
		mu   sync.Mutex
		lat  []time.Duration
		errs int
		wg   sync.WaitGroup
	)
	start := time.Now()
	for u, p := range ps {
		wg.Add(1)
		go func(u int, p *rbac.Principal) {
			defer wg.Done()
			r := rand.New(rand.NewSource(seed + int64(u)))
			for {
				select {
				case <-stop:
					return
				default:
				}
				q := perfQueries[r.Intn(len(perfQueries))]
				t0 := time.Now()
				_, err := s.Search(ctx, p, Request{Q: q})
				d := time.Since(t0)
				mu.Lock()
				lat = append(lat, d)
				if err != nil {
					errs++
				}
				mu.Unlock()
			}
		}(u, p)
	}
	wg.Wait()
	wall := time.Since(start)
	if len(lat) == 0 {
		return perfLatency{Users: len(ps)}
	}
	sort.Slice(lat, func(i, j int) bool { return lat[i] < lat[j] })
	var sum time.Duration
	for _, d := range lat {
		sum += d
	}
	pct := func(p float64) float64 { return durMs(lat[int(float64(len(lat)-1)*p)]) }
	if errs > 0 {
		t.Errorf("作り直しのあいだの %d 人の検索で、%d 回うまくいきませんでした", len(ps), errs)
	}
	return perfLatency{
		Users: len(ps), Queries: len(lat), Errors: errs, P50Ms: pct(0.5), P95Ms: pct(0.95), P99Ms: pct(0.99),
		MaxMs: durMs(lat[len(lat)-1]), MeanMs: durMs(sum / time.Duration(len(lat))), QPS: float64(len(lat)) / wall.Seconds(),
	}
}

func durMs(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }

// perfRun は、ps の人が同時に perUser 回ずつ探したときの応答時間をまとめる。
func perfRun(ctx context.Context, t *testing.T, s *Service, ps []*rbac.Principal, perUser int, seed int64) perfLatency {
	t.Helper()
	var (
		mu   sync.Mutex
		lat  []time.Duration
		errs int
		wg   sync.WaitGroup
	)
	start := time.Now()
	for u, p := range ps {
		wg.Add(1)
		go func(u int, p *rbac.Principal) {
			defer wg.Done()
			r := rand.New(rand.NewSource(seed + int64(u)))
			for i := 0; i < perUser; i++ {
				q := perfQueries[r.Intn(len(perfQueries))]
				t0 := time.Now()
				_, err := s.Search(ctx, p, Request{Q: q})
				d := time.Since(t0)
				mu.Lock()
				lat = append(lat, d)
				if err != nil {
					errs++
				}
				mu.Unlock()
			}
		}(u, p)
	}
	wg.Wait()
	wall := time.Since(start)
	sort.Slice(lat, func(i, j int) bool { return lat[i] < lat[j] })
	var sum time.Duration
	for _, d := range lat {
		sum += d
	}
	pct := func(p float64) float64 { return durMs(lat[int(float64(len(lat)-1)*p)]) }
	if errs > 0 {
		t.Errorf("%d 人の同時の検索で、%d 回うまくいきませんでした", len(ps), errs)
	}
	return perfLatency{
		Users: len(ps), Queries: len(lat), Errors: errs, P50Ms: pct(0.5), P95Ms: pct(0.95), P99Ms: pct(0.99),
		MaxMs: durMs(lat[len(lat)-1]), MeanMs: durMs(sum / time.Duration(len(lat))), QPS: float64(len(lat)) / wall.Seconds(),
	}
}

// perfSingle は、ひとりで queries を rounds 回ずつ探したときの応答時間をまとめる。
func perfSingle(ctx context.Context, t *testing.T, s *Service, p *rbac.Principal, name string, queries []string, rounds int) perfSingleResult {
	t.Helper()
	var lat []time.Duration
	for r := 0; r < rounds; r++ {
		for _, q := range queries {
			t0 := time.Now()
			if _, err := s.Search(ctx, p, Request{Q: q}); err != nil {
				t.Errorf("%s（%s）: %v", name, q, err)
			}
			lat = append(lat, time.Since(t0))
		}
	}
	sort.Slice(lat, func(i, j int) bool { return lat[i] < lat[j] })
	return perfSingleResult{
		Name: name, Queries: len(lat), P50Ms: durMs(lat[len(lat)/2]), P95Ms: durMs(lat[int(float64(len(lat)-1)*0.95)]),
		MaxMs: durMs(lat[len(lat)-1]),
	}
}

// perfProfile は、GYOMU_PERF_CPUPROFILE があれば、そこへ CPU の使い方を書き始める（止める関数を返す）。
func perfProfile(t *testing.T) func() {
	path := os.Getenv("GYOMU_PERF_CPUPROFILE")
	if path == "" {
		return func() {}
	}
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := pprof.StartCPUProfile(f); err != nil {
		t.Fatal(err)
	}
	return func() {
		pprof.StopCPUProfile()
		_ = f.Close()
	}
}

func dirBytes(dir string) int64 {
	var n int64
	_ = filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			if info, err := d.Info(); err == nil {
				n += info.Size()
			}
		}
		return nil
	})
	return n
}

// perfWorld は、性能の確かめの会社（部署 20・社員 300 人・利用者 50 人）と、perfGenerators で作った記録
// （TestSearchPerformance と、社内メールの TestSearchMailPerformance で共通）。
type perfWorld struct {
	db         *store.DB
	e          *perfEnv
	principals []*rbac.Principal
	records    map[string]int
	total      int
	genSeconds float64
}

// newPerfWorld は、止められる機能をすべて使う会社を作り、perfGenerators の順に記録を作る。
func newPerfWorld(t *testing.T) *perfWorld {
	t.Helper()
	ctx := context.Background()
	db := testfixture.NewDB(t)
	e := &perfEnv{r: rand.New(rand.NewSource(41)), now: timeutil.NowString(), ids: map[string][]int64{}}
	w := &perfWorld{db: db, e: e, records: map[string]int{}}

	for _, m := range modules.Registry {
		// 提供を止めた機能（給与・会計ソフト連携など）は有効にできない（server の enableAllModules と同じ）
		if m.IsCore || modules.Retired(m.ID) {
			continue
		}
		if _, err := modules.Enable(ctx, db, m.ID, true, nil); err != nil {
			t.Fatal(err)
		}
	}
	// 一般社員の販売の範囲は「自部署」（見る権限の確かめに手間のかかる形で測る）
	if _, err := db.Write().ExecContext(ctx, `UPDATE role_permission SET scope = 'department'
        WHERE permission LIKE 'sales.%' AND role_id = (SELECT id FROM role WHERE code = 'employee')`); err != nil {
		t.Fatal(err)
	}

	// 部署 20（5 つとその下に 3 つずつ）・社員 300 人・利用者 50 人（管理者 5・一般社員 35・閲覧専用 10）
	for i := 0; i < 5; i++ {
		top := testfixture.Department(t, db, fmt.Sprintf("PD%d", i), fmt.Sprintf("%s部%d", e.word(), i), 0)
		e.ids["department"] = append(e.ids["department"], top)
		for j := 0; j < 3; j++ {
			e.ids["department"] = append(e.ids["department"],
				testfixture.Department(t, db, fmt.Sprintf("PD%d-%d", i, j), fmt.Sprintf("%s課%d-%d", e.word(), i, j), top))
		}
	}
	lastNames := []string{"青木", "伊藤", "上田", "江藤", "小野", "加藤", "木村", "佐藤", "鈴木", "田中"}
	for i := 0; i < 300; i++ {
		e.ids["employee"] = append(e.ids["employee"],
			testfixture.Employee(t, db, fmt.Sprintf("PE%04d", i), lastNames[i%len(lastNames)], fmt.Sprintf("%d郎", i), e.pick("department")))
	}
	for i := 0; i < 50; i++ {
		role := "employee"
		switch {
		case i < 5:
			role = rbac.RoleCodeAdmin
		case i >= 40:
			role = "viewer"
		}
		e.ids["user"] = append(e.ids["user"], testfixture.User(t, db, fmt.Sprintf("perf%02d", i), fmt.Sprintf("性能 %02d", i), e.ids["employee"][i], role))
	}

	genStart := time.Now()
	for _, g := range perfGenerators {
		t0 := time.Now()
		if err := db.Tx(ctx, func(tx *sql.Tx) error { return g.Gen(ctx, tx, e, g.Count) }); err != nil {
			t.Fatalf("%s を作れません: %v", g.Name, err)
		}
		w.records[g.Name] = g.Count
		w.total += g.Count
		t.Logf("%s: %d 件（%.1f 秒）", g.Name, g.Count, time.Since(t0).Seconds())
	}
	w.genSeconds = time.Since(genStart).Seconds()

	for _, uid := range e.ids["user"] {
		p, err := rbac.LoadPrincipal(ctx, db.Read(), uid)
		if err != nil {
			t.Fatal(err)
		}
		w.principals = append(w.principals, p)
	}
	return w
}

// spread は、利用者から n 人を、間を空けて選ぶ（役割が偏らないように）。
func (w *perfWorld) spread(n int) []*rbac.Principal {
	out := make([]*rbac.Principal, 0, n)
	step := len(w.principals) / n
	if step < 1 {
		step = 1
	}
	for i := 0; i < n; i++ {
		out = append(out, w.principals[(i*step)%len(w.principals)])
	}
	return out
}

func TestSearchPerformance(t *testing.T) {
	if os.Getenv("GYOMU_PERF") != "1" {
		t.Skip("性能の確かめは GYOMU_PERF=1 のときだけ動かします")
	}
	ctx := context.Background()
	w := newPerfWorld(t)
	db, e, principals, spread := w.db, w.e, w.principals, w.spread
	rep := perfReport{
		GeneratedAt: time.Now().UTC().Format(time.RFC3339), Go: runtime.Version(), OS: runtime.GOOS + "/" + runtime.GOARCH,
		CPUs: runtime.NumCPU(), Records: w.records, TotalRecords: w.total, GenerateSeconds: w.genSeconds,
	}

	// 索引をはじめから作る
	dir := t.TempDir()
	s := New(Options{DB: db, Dir: dir, SyncInitialBuild: true})
	t.Cleanup(func() { _ = s.Close() })
	s.SetProviders(Providers{NotificationFilter: func(context.Context, *rbac.Principal) (notify.Filter, error) { return notify.Filter{}, nil }})
	t0 := time.Now()
	if _, err := s.open(ctx); err != nil {
		t.Fatal(err)
	}
	rep.Index.BuildSeconds = time.Since(t0).Seconds()
	if err := s.index().r.QueryRowContext(ctx, `SELECT COUNT(*) FROM doc`).Scan(&rep.Index.Documents); err != nil {
		t.Fatal(err)
	}
	rep.Index.DocsPerSecond = float64(rep.Index.Documents) / rep.Index.BuildSeconds
	rep.Index.Bytes = dirBytes(dir)
	// 読み取りの接続が、索引のファイルをメモリに写して読んでいるか（この SQLite で使えないと 0 になる）
	if err := s.index().r.QueryRowContext(ctx, `PRAGMA mmap_size`).Scan(&rep.Index.ReaderMmapBytes); err != nil {
		t.Fatal(err)
	}
	// 本番の背景の係（1 秒ごと）と同じく、業務の DB と索引の WAL をファイルへ移してから測る（この試験は背景の係を動かさない）
	if _, _, err := s.checkpointWAL(ctx); err != nil {
		t.Fatal(err)
	}

	admin, staff := principals[0], principals[10]
	perfPlan(ctx, t, s, "ステンレス")
	for _, who := range []struct {
		name string
		p    *rbac.Principal
	}{{"管理者", admin}, {"一般社員", staff}} {
		for _, text := range []string{"ステンレス", "部品", "Q-P00012", "株式会社"} {
			rep.Phases = append(rep.Phases, perfPhases(ctx, t, s, who.name, who.p, text))
		}
	}
	stopProfile := perfProfile(t)
	// ひとりで探したとき（目標: 3 文字以上の語は中央値 300ms 以内・2 文字の語は 500ms 以内）
	for _, c := range []struct {
		name string
		p    *rbac.Principal
		qs   []string
	}{
		{"管理者・3 文字以上の語", admin, perfQueries3}, {"管理者・2 文字の語", admin, perfQueries2},
		{"一般社員・3 文字以上の語", staff, perfQueries3}, {"一般社員・2 文字の語", staff, perfQueries2},
	} {
		rep.Single = append(rep.Single, perfSingle(ctx, t, s, c.p, c.name, c.qs, 3))
	}
	// 同時の検索（10 人は 20 回ずつ、50 人は 10 回ずつ）
	rep.Search = append(rep.Search, perfRun(ctx, t, s, spread(10), 20, e.r.Int63()), perfRun(ctx, t, s, spread(50), 10, e.r.Int63()))
	stopProfile()

	// 多くの記録に当たる言葉（見積は上限の 2 万件を超える）
	for _, who := range []struct {
		name string
		p    *rbac.Principal
	}{{"管理者", admin}, {"一般社員（販売は自部署）", staff}} {
		t0 := time.Now()
		res, err := s.Search(ctx, who.p, Request{Q: perfCommon})
		d := time.Since(t0)
		if err != nil {
			t.Fatal(err)
		}
		c := perfCommonResult{Who: who.name, Ms: durMs(d), Groups: len(res.Groups), CappedKinds: []string{}}
		for _, g := range res.Groups {
			c.Visible += g.Total
			if g.Capped {
				c.CappedKinds = append(c.CappedKinds, g.Kind)
			}
		}
		rep.CommonTerm = append(rep.CommonTerm, c)
	}

	// 1 件を直してから、次の検索に出るまで
	t0 = time.Now()
	if _, err := db.Write().ExecContext(ctx, `UPDATE quote SET subject = ? WHERE id = ?`, "反映の確かめの見積", e.ids["quote"][0]); err != nil {
		t.Fatal(err)
	}
	res, err := s.Search(ctx, admin, Request{Q: "反映の確かめ", Kinds: []string{"quote"}})
	rep.UpdateToVisibleMs = durMs(time.Since(t0))
	if err != nil || len(res.Groups) != 1 || res.Groups[0].Total != 1 {
		t.Errorf("直した見積が、次の検索に出ません: %+v %v", res, err)
	}

	// 1000 件をまとめて直したあとの、次の検索
	t0 = time.Now()
	r2, err := db.Write().ExecContext(ctx, `UPDATE quote SET note = note || ' 一括で直した' WHERE id IN (SELECT id FROM quote ORDER BY id LIMIT 1000)`)
	if err != nil {
		t.Fatal(err)
	}
	rep.BulkUpdate.Records, _ = r2.RowsAffected()
	rep.BulkUpdate.UpdateMs = durMs(time.Since(t0))
	t0 = time.Now()
	res, err = s.Search(ctx, admin, Request{Q: "一括で直した", Kinds: []string{"quote"}})
	rep.BulkUpdate.NextSearchMs = durMs(time.Since(t0))
	if err != nil || len(res.Groups) != 1 || res.Groups[0].Total != 1000 {
		t.Errorf("まとめて直した見積が、次の検索に出ません: %v", err)
	}

	// 作り直し（そのあいだも 10 人が探す）
	t0 = time.Now()
	started, err := s.Reindex(ctx)
	if err != nil || !started {
		t.Fatalf("作り直しを始められません: %v %v", started, err)
	}
	rep.Reindex.DuringSearch = perfRun(ctx, t, s, spread(10), 10, e.r.Int63())
	if err := s.WaitIdle(ctx); err != nil {
		t.Fatal(err)
	}
	rep.Reindex.Seconds = time.Since(t0).Seconds()

	// 2 回目の作り直しの初めから終わりまで、10 人が探し続ける（乱数は上の測り方と別にする）
	t0 = time.Now()
	if started, err := s.Reindex(ctx); err != nil || !started {
		t.Fatalf("2 回目の作り直しを始められません: %v %v", started, err)
	}
	stop := make(chan struct{})
	go func() {
		_ = s.WaitIdle(ctx)
		close(stop)
	}()
	until := perfRunUntil(ctx, t, s, spread(10), 4747, stop)
	rep.Reindex.UntilDone = &until
	rep.Reindex.UntilDoneSeconds = time.Since(t0).Seconds()

	var mem runtime.MemStats
	runtime.ReadMemStats(&mem)
	rep.HeapMB = float64(mem.HeapAlloc) / (1 << 20)

	out, err := json.MarshalIndent(rep, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%s", out)
	if path := os.Getenv("GYOMU_PERF_OUT"); path != "" {
		if err := os.WriteFile(path, out, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}
