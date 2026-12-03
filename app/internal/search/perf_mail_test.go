package search

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand"
	"os"
	"runtime"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"gyomu/app/internal/notify"
	"gyomu/app/internal/rbac"
	"gyomu/app/internal/timeutil"
)

// ---------------------------------------------------------------------------
// 社内メールの横断検索の性能。GYOMU_PERF=1 のときだけ動かす。
//
//	GYOMU_PERF=1 GYOMU_PERF_MAIL_SEARCH_OUT=perf-search-mail.json go test ./internal/search/ -run TestSearchMailPerformance -timeout 60m -v
//
// perf_test.go の会社（業務の記録 約 10 万件・うち添付と資料 1 万件・利用者 50 人）に、社内メール 10 万通（件名と 200〜600 文字の本文・
// 宛先 1〜5 人・一部に添付の記録）を足し（registerPerfGenerator。TestSearchPerformance でも同じメールが入る）、次を測って JSON に書く。
//   - 多くのメールを持つ人（perfMailHeavy）・ふつうの人の、1 ページ目までの時間（2 文字・3 文字以上・長い語句。すべての種類と社内メールだけ。
//     多くのメールに当たる語と、ふつうの頻度の語。実際に当たった数は hits）
//   - ページ送り・絞り込み（部署・日付・未読・添付・自分が送った・本人のごみ箱）・多くのメールに当たる言葉・20 人が同時に探したとき
//   - 索引をはじめから作る時間・作り直しの時間（そのあいだの検索）と索引の大きさ
//   - 送った直後・自分の箱から消した直後・全員が消した直後の次の検索（遅れ 0 か。全員が消したものは索引から外れるか）
// ---------------------------------------------------------------------------

const (
	// perfMailCount は、作る社内メールの数
	perfMailCount = 100000
	// perfMailHeavy は、多くのメールを持つ人（perfEnv.ids["user"] の番号。一般社員。約 4 分の 1 のメールの宛先に入る）
	perfMailHeavy = 10
	// perfMailTypical は、ふつうの人（一般社員）
	perfMailTypical = 30
)

func init() {
	registerPerfGenerator(perfGenerator{Name: "mail_message", Count: perfMailCount, Gen: genPerfMail})
}

var (
	perfMailCustomers = []string{"青葉商事", "白樺工業", "東都精機", "北斗製作所", "丸山電機", "大和金属", "三崎化成", "朝日部品", "中央機工", "山城産業"}
	perfMailTopics    = []string{"アルミ部品", "ステンレス加工", "試作品", "量産の立ち上げ", "金型の修理", "治具の手配", "品質会議", "安全衛生委員会",
		"棚卸し", "月次決算", "新製品の図面", "外注の見積", "設備の点検", "出荷の段取り", "梱包の仕様", "展示会の準備", "新人研修", "予算の見直し"}
	perfMailDocs     = []string{"資料", "図面", "見積書", "議事録", "報告書", "工程表", "チェックリスト", "仕様書"}
	perfMailCities   = []string{"東京", "大阪", "名古屋", "福岡", "仙台", "広島", "札幌", "横浜"}
	perfMailWeekdays = []string{"月", "火", "水", "木", "金"}
	perfMailExts     = []string{".pdf", ".xlsx", ".docx", ".jpg"}
)

// ひとりで探すときの言葉（目標は、3 文字以上の語と 2 文字の語で分けてある）。
// 「多くのメールに当たる語」は、この作り方では社内メールの半分以上に出てくる（厳しめに測る）。「ふつうの頻度の語」は 1〜3 割ほど。
// 実際に当たった数（多くのメールを持つ人が見られる数）は、結果の hits に残す。
var (
	perfMail2     = []string{"納期", "図面", "在庫", "品質", "出張", "見積", "工程", "会議"}
	perfMail3     = []string{"打ち合わせ", "議事録", "ステンレス", "前倒し", "安全衛生", "修正版", "不具合", "展示会"}
	perfMailLong  = []string{"納期の前倒しのご要望", "ご確認のうえ、金曜日までにご返信", "品質 検査 手順", "アルミ部品 出荷 予定", "第3会議室で"}
	perfMailRare2 = []string{"札幌", "仙台", "広島", "横浜", "金型", "治具", "梱包", "研修"}
	perfMailRare3 = []string{"北斗製作所", "丸山電機", "展示会の準備", "新人研修", "月次決算", "梱包の仕様", "設備の点検", "外注の見積"}
)

func pickOf(r *rand.Rand, list []string) string { return list[r.Intn(len(list))] }

// perfMailSubject は、社内メールらしい件名を作る。
func perfMailSubject(r *rand.Rand) string {
	topic := pickOf(r, perfMailTopics)
	switch r.Intn(14) {
	case 0:
		return "【ご確認】" + topic + "の" + pickOf(r, perfMailDocs) + "について"
	case 1:
		return pickOf(r, perfMailCustomers) + "様 " + topic + "の件"
	case 2:
		return topic + "の打ち合わせの日程調整"
	case 3:
		return fmt.Sprintf("%d月度 %sの報告", 1+r.Intn(12), topic)
	case 4:
		return topic + "の納期変更のお願い"
	case 5:
		return "出張報告（" + pickOf(r, perfMailCities) + "・" + pickOf(r, perfMailCustomers) + "様）"
	case 6:
		return topic + "の見積依頼"
	case 7:
		return "【共有】" + topic + "の議事録"
	case 8:
		return topic + "の" + pickOf(r, perfMailDocs) + "の修正版を送ります"
	case 9:
		return "来週の" + topic + "について"
	case 10:
		return "【至急】" + topic + "の不具合の件"
	case 11:
		return topic + "の在庫の確認"
	case 12:
		return fmt.Sprintf("休暇の予定のご連絡（%d/%d）", 1+r.Intn(12), 1+r.Intn(28))
	default:
		return topic + "の点検結果"
	}
}

// perfMailSentence は、本文の用件の文を 1 つ作る。
func perfMailSentence(r *rand.Rand) string {
	switch r.Intn(11) {
	case 0:
		return pickOf(r, perfMailTopics) + "の件でご連絡いたします。"
	case 1:
		return fmt.Sprintf("先日の打ち合わせでご相談した%sの%sについて、%s様から納期の前倒しのご要望がありました。",
			pickOf(r, perfMailTopics), pickOf(r, perfWords), pickOf(r, perfMailCustomers))
	case 2:
		return fmt.Sprintf("添付の%sをご確認のうえ、%s曜日までにご返信いただけますでしょうか。", pickOf(r, perfMailDocs), pickOf(r, perfMailWeekdays))
	case 3:
		return fmt.Sprintf("%sの工程は、%sのあとに%sを行う予定です。", pickOf(r, perfMailTopics), pickOf(r, perfWords), pickOf(r, perfWords))
	case 4:
		return fmt.Sprintf("現在の在庫は%d個で、来月の%sに向けて%d個の追加が必要です。", 10+r.Intn(990), pickOf(r, perfMailTopics), 10+r.Intn(500))
	case 5:
		return fmt.Sprintf("%d日の%d時から、第%d会議室で%sの打ち合わせを行います。", 1+r.Intn(28), 9+r.Intn(8), 1+r.Intn(5), pickOf(r, perfMailTopics))
	case 6:
		return fmt.Sprintf("品質の改善のため、%sの検査の手順を見直しました。変更点は%sにまとめています。", pickOf(r, perfMailTopics), pickOf(r, perfMailDocs))
	case 7:
		return fmt.Sprintf("%sへの出張の結果、%s様と%sの価格について合意できました。", pickOf(r, perfMailCities), pickOf(r, perfMailCustomers), pickOf(r, perfMailTopics))
	case 8:
		return fmt.Sprintf("ご不明な点があれば、内線%dまでご連絡ください。", 200+r.Intn(300))
	case 9:
		return fmt.Sprintf("%sの%sが%d%%ほど遅れています。対策は%s曜日の朝礼で共有します。",
			pickOf(r, perfMailTopics), pickOf(r, perfWords), 5+r.Intn(30), pickOf(r, perfMailWeekdays))
	default:
		return fmt.Sprintf("%s様からの%sの注文は、%d月%d日に出荷する予定です。", pickOf(r, perfMailCustomers), pickOf(r, perfMailTopics), 1+r.Intn(12), 1+r.Intn(28))
	}
}

// perfMailBody は、200〜600 文字の本文を作る（あいさつ・用件の文・結び）。
func perfMailBody(r *rand.Rand, to, from string) string {
	const closing = "\nよろしくお願いいたします。"
	target := 200 + r.Intn(401)
	head := to + "さん\nお疲れさまです。" + from + "です。\n"
	var b strings.Builder
	b.WriteString(head)
	n, cl := utf8.RuneCountInString(head), utf8.RuneCountInString(closing)
	for {
		s := perfMailSentence(r)
		sl := utf8.RuneCountInString(s)
		if n+sl+cl > target && n+cl >= 200 {
			break
		}
		b.WriteString(s)
		n += sl
		if r.Intn(3) == 0 {
			b.WriteByte('\n')
			n++
		}
	}
	b.WriteString(closing)
	return b.String()
}

// genPerfMail は、社内メールを、送信の API と同じ順（下書き → 宛先・添付 → 送信済み → 箱の行）で n 通作る。
// 件名と 200〜600 文字の本文・宛先 1〜5 人・12% に添付の記録（1〜3 個。中身のファイルは置かない）・2% は下書きのまま・15% は返信。
// 箱の行: 受け取った人の 15% は未読・3% はごみ箱・1% は自分の箱から完全に消した（差出人は 2%・1%）。
// 乱数はほかの種類の作り方と別にする（ほかの種類の記録を、社内メールを足す前と同じにする）。
func genPerfMail(ctx context.Context, tx *sql.Tx, e *perfEnv, n int) error {
	r := rand.New(rand.NewSource(39))
	users := e.ids["user"]
	if len(users) <= perfMailTypical {
		return errors.New("社内メールの宛先にする利用者が足りません")
	}
	heavy := users[perfMailHeavy]
	names := make(map[int64]string, len(users))
	for i, u := range users {
		names[u] = fmt.Sprintf("性能 %02d", i)
	}
	stmts := map[string]*sql.Stmt{}
	for key, q := range map[string]string{
		"msg": `INSERT INTO mail_message (sender_id, status, kind, subject, body, thread_id, parent_id, created_at, updated_at)
            VALUES (?, 'draft', ?, ?, ?, ?, ?, ?, ?)`,
		"rcpt": `INSERT INTO mail_recipient (message_id, user_id, sort_order) VALUES (?, ?, ?)`,
		"att": `INSERT INTO mail_attachment (message_id, file_name, ext, format, content_type, size_bytes, sha256, stored_name, added_by, created_at)
            VALUES (?, ?, ?, ?, 'application/octet-stream', ?, 'x', ?, ?, ?)`,
		"sent": `UPDATE mail_message SET status = 'sent', sent_at = ?, updated_at = ?, recipient_count = ?, attachment_count = ?,
            attachment_bytes = ?, version = version + 1 WHERE id = ?`,
		"box": `INSERT INTO mail_box (message_id, user_id, role, sent_at, is_unread, first_read_at, trashed_at, purged_at)
            VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
	} {
		st, err := tx.PrepareContext(ctx, q)
		if err != nil {
			return err
		}
		defer func() { _ = st.Close() }()
		stmts[key] = st
	}
	start := time.Date(2025, 4, 1, 0, 0, 0, 0, time.UTC)
	ids := make([]int64, 0, n)
	for i := 0; i < n; i++ {
		sender := users[r.Intn(len(users))]
		if r.Intn(100) < 4 {
			sender = heavy
		}
		k := 1 + r.Intn(5)
		seen := map[int64]bool{sender: true}
		to := make([]int64, 0, k)
		if sender != heavy && r.Intn(100) < 25 {
			to = append(to, heavy)
			seen[heavy] = true
		}
		for len(to) < k {
			if u := users[r.Intn(len(users))]; !seen[u] {
				seen[u] = true
				to = append(to, u)
			}
		}
		sent := start.Add(time.Duration(r.Int63n(int64(540 * 24 * time.Hour))))
		at := timeutil.Format(sent)
		kind, subject := "new", perfMailSubject(r)
		var parent, thread any
		if len(ids) > 0 && r.Intn(100) < 15 {
			p := ids[r.Intn(len(ids))]
			kind, subject, parent, thread = "reply", "Re: "+subject, p, p
		}
		res, err := stmts["msg"].ExecContext(ctx, sender, kind, subject, perfMailBody(r, names[to[0]], names[sender]), thread, parent, at, at)
		if err != nil {
			return fmt.Errorf("%d 通目: %w", i+1, err)
		}
		id, err := res.LastInsertId()
		if err != nil {
			return err
		}
		ids = append(ids, id)
		for j, u := range to {
			if _, err := stmts["rcpt"].ExecContext(ctx, id, u, j); err != nil {
				return err
			}
		}
		files, size := 0, int64(0)
		if r.Intn(100) < 12 {
			nf := 1 + r.Intn(3)
			for j := 0; j < nf; j++ {
				ext := pickOf(r, perfMailExts)
				bytes := int64(20000 + r.Intn(2000000))
				name := fmt.Sprintf("%s_%s_%d%s", pickOf(r, perfMailTopics), pickOf(r, perfMailDocs), i, ext)
				if _, err := stmts["att"].ExecContext(ctx, id, name, ext, strings.TrimPrefix(ext, "."), bytes,
					fmt.Sprintf("perf/%07d-%d%s", i, j, ext), sender, at); err != nil {
					return err
				}
				files++
				size += bytes
			}
		}
		if r.Intn(100) < 2 {
			continue // 下書きのまま
		}
		if _, err := stmts["sent"].ExecContext(ctx, at, at, len(to), files, size, id); err != nil {
			return err
		}
		later := timeutil.Format(sent.Add(time.Duration(1+r.Intn(30*24)) * time.Hour))
		box := func(user int64, role string, unreadPct, trashPct, purgePct int) error {
			var unread int
			var first, trashed, purged any
			if role == "recipient" {
				if r.Intn(100) < unreadPct {
					unread = 1
				} else {
					first = timeutil.Format(sent.Add(time.Duration(1+r.Intn(600)) * time.Minute))
				}
			}
			switch x := r.Intn(100); {
			case x < purgePct:
				trashed, purged = later, later
			case x < purgePct+trashPct:
				trashed = later
			}
			_, err := stmts["box"].ExecContext(ctx, id, user, role, at, unread, first, trashed, purged)
			return err
		}
		if err := box(sender, "sender", 0, 2, 1); err != nil {
			return err
		}
		for _, u := range to {
			if err := box(u, "recipient", 15, 3, 1); err != nil {
				return err
			}
		}
	}
	e.ids["mail_message"] = ids
	return nil
}

type perfMailReport struct {
	GeneratedAt     string         `json:"generated_at"`
	Go              string         `json:"go"`
	OS              string         `json:"os"`
	CPUs            int            `json:"cpus"`
	Records         map[string]int `json:"records"`
	TotalRecords    int            `json:"total_records"`
	GenerateSeconds float64        `json:"generate_seconds"`
	Mail            struct {
		Messages         int64 `json:"messages"`
		Sent             int64 `json:"sent"`
		Drafts           int64 `json:"drafts"`
		BoxRows          int64 `json:"box_rows"`
		Attachments      int64 `json:"attachments"`
		HeavyUserMails   int64 `json:"heavy_user_mails"`
		TypicalUserMails int64 `json:"typical_user_mails"`
	} `json:"mail"`
	Index struct {
		Documents     int64   `json:"documents"`
		MailDocuments int64   `json:"mail_documents"`
		BuildSeconds  float64 `json:"build_seconds"`
		DocsPerSecond float64 `json:"docs_per_second"`
		Bytes         int64   `json:"bytes"`
	} `json:"index"`
	// Hits は、語ごとに、多くのメールを持つ人が見られる社内メールの数（2 万件で数えるのをやめる）
	Hits       map[string]int     `json:"hits"`
	Phases     []perfPhase        `json:"phases"`
	FirstPage  []perfSingleResult `json:"first_page"`
	Paging     []perfSingleResult `json:"paging"`
	Filters    []perfSingleResult `json:"filters"`
	CommonTerm []perfCommonResult `json:"common_term"`
	Concurrent perfLatency        `json:"concurrent_20"`
	Freshness  struct {
		AfterSendMs           float64 `json:"after_send_ms"`
		AfterOwnPurgeMs       float64 `json:"after_own_purge_ms"`
		AfterEveryonePurgedMs float64 `json:"after_everyone_purged_ms"`
		IndexDocRemoved       bool    `json:"index_doc_removed"`
	} `json:"freshness"`
	Reindex struct {
		Seconds      float64     `json:"seconds"`
		Bytes        int64       `json:"bytes"`
		DuringSearch perfLatency `json:"during_search"`
	} `json:"reindex"`
	// Targets は 目標に届いたか（3 文字以上の語は中央値 300ms・2 文字の語は 500ms・作り直し 5 分・そのあいだの検索 1 秒）
	Targets map[string]bool `json:"targets"`
	HeapMB  float64         `json:"heap_mb"`
}

// mailReqs は、語の並びから検索の依頼を作る。
func mailReqs(qs []string, kinds []string, f Filters) []Request {
	out := make([]Request, 0, len(qs))
	for _, q := range qs {
		out = append(out, Request{Q: q, Kinds: kinds, Filters: f})
	}
	return out
}

// perfRequests は、ひとりで reqs を rounds 回ずつ探したときの、1 ページ目までの時間をまとめる。
func perfRequests(ctx context.Context, t *testing.T, s *Service, p *rbac.Principal, name string, reqs []Request, rounds int) perfSingleResult {
	t.Helper()
	var lat []time.Duration
	for r := 0; r < rounds; r++ {
		for _, req := range reqs {
			t0 := time.Now()
			if _, err := s.Search(ctx, p, req); err != nil {
				t.Errorf("%s（%s）: %v", name, req.Q, err)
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

// perfRunRequests は、ps の人が同時に perUser 回ずつ（reqs から選んで）探したときの応答時間をまとめる。
func perfRunRequests(ctx context.Context, t *testing.T, s *Service, ps []*rbac.Principal, perUser int, seed int64, reqs []Request) perfLatency {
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
				req := reqs[r.Intn(len(reqs))]
				t0 := time.Now()
				_, err := s.Search(ctx, p, req)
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

func TestSearchMailPerformance(t *testing.T) {
	if os.Getenv("GYOMU_PERF") != "1" {
		t.Skip("性能の確かめは GYOMU_PERF=1 のときだけ動かします")
	}
	ctx := context.Background()
	w := newPerfWorld(t)
	db := w.db
	users := w.e.ids["user"]
	heavyID, typicalID := users[perfMailHeavy], users[perfMailTypical]
	heavy, typical := w.principals[perfMailHeavy], w.principals[perfMailTypical]
	rep := perfMailReport{
		GeneratedAt: time.Now().UTC().Format(time.RFC3339), Go: runtime.Version(), OS: runtime.GOOS + "/" + runtime.GOARCH,
		CPUs: runtime.NumCPU(), Records: w.records, TotalRecords: w.total, GenerateSeconds: w.genSeconds,
		Hits: map[string]int{}, Targets: map[string]bool{},
	}
	count := func(q string, args ...any) int64 {
		t.Helper()
		var n int64
		if err := db.Read().QueryRowContext(ctx, q, args...).Scan(&n); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		return n
	}
	rep.Mail.Messages = count(`SELECT COUNT(*) FROM mail_message`)
	rep.Mail.Sent = count(`SELECT COUNT(*) FROM mail_message WHERE status = 'sent'`)
	rep.Mail.Drafts = rep.Mail.Messages - rep.Mail.Sent
	rep.Mail.BoxRows = count(`SELECT COUNT(*) FROM mail_box`)
	rep.Mail.Attachments = count(`SELECT COUNT(*) FROM mail_attachment`)
	const visible = `SELECT COUNT(*) FROM mail_box WHERE user_id = ? AND purged_at IS NULL AND trashed_at IS NULL`
	rep.Mail.HeavyUserMails, rep.Mail.TypicalUserMails = count(visible, heavyID), count(visible, typicalID)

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
	for q, dst := range map[string]*int64{
		`SELECT COUNT(*) FROM doc`: &rep.Index.Documents,
		`SELECT COUNT(*) FROM doc d JOIN kind k ON k.id = d.kind_id WHERE k.name = 'mail_message'`: &rep.Index.MailDocuments,
	} {
		if err := s.index().r.QueryRowContext(ctx, q).Scan(dst); err != nil {
			t.Fatal(err)
		}
	}
	rep.Index.DocsPerSecond = float64(rep.Index.Documents) / rep.Index.BuildSeconds
	rep.Index.Bytes = dirBytes(dir)

	// 語ごとに、多くのメールを持つ人が見られる社内メールの数（測る語の厳しさが分かるように）
	mailOnly := []string{"mail_message"}
	for _, qs := range [][]string{perfMail2, perfMail3, perfMailRare2, perfMailRare3, perfMailLong} {
		for _, q := range qs {
			res, err := s.Search(ctx, heavy, Request{Q: q, Kinds: mailOnly})
			if err != nil {
				t.Fatal(err)
			}
			n := 0
			for _, g := range res.Groups {
				n += g.Total
			}
			rep.Hits[q] = n
		}
	}
	for _, text := range []string{"納期", "打ち合わせ", "お疲れさまです", "札幌", "北斗製作所"} {
		rep.Phases = append(rep.Phases, perfPhases(ctx, t, s, "多くのメールを持つ人", heavy, text))
	}

	// ひとりで探したときの 1 ページ目まで（すべての種類・社内メールだけ）
	people := []struct {
		name string
		p    *rbac.Principal
	}{{"多くのメールを持つ人", heavy}, {"ふつうの人", typical}}
	for _, who := range people {
		for _, set := range []struct {
			name string
			qs   []string
		}{
			{"多くのメールに当たる 2 文字の語", perfMail2}, {"多くのメールに当たる 3 文字以上の語", perfMail3},
			{"ふつうの頻度の 2 文字の語", perfMailRare2}, {"ふつうの頻度の 3 文字以上の語", perfMailRare3},
			{"長い語句・複数の語", perfMailLong},
		} {
			for _, scope := range []struct {
				name  string
				kinds []string
			}{{"すべての種類", nil}, {"社内メールだけ", mailOnly}} {
				rep.FirstPage = append(rep.FirstPage,
					perfRequests(ctx, t, s, who.p, who.name+"・"+set.name+"・"+scope.name, mailReqs(set.qs, scope.kinds, Filters{}), 3))
			}
		}
	}
	// ページ送り（社内メールだけ・20 件ずつ）
	for _, page := range []int{1, 2, 5, 10, 50, 100} {
		rep.Paging = append(rep.Paging, perfRequests(ctx, t, s, heavy, fmt.Sprintf("「打ち合わせ」%d ページ目（社内メールだけ・20 件ずつ）", page),
			[]Request{{Q: "打ち合わせ", Kinds: mailOnly, Page: page, PerPage: 20}}, 5))
	}
	// 絞り込み（社内メールだけ）
	dept := count(`SELECT e.department_id FROM mail_message m JOIN app_user u ON u.id = m.sender_id JOIN employee e ON e.id = u.employee_id
        GROUP BY e.department_id ORDER BY COUNT(*) DESC LIMIT 1`)
	mixed := append(append([]string{}, perfMail2...), perfMailRare3...)
	for _, f := range []struct {
		name string
		f    Filters
	}{
		{"部署（差出人の部署）", Filters{DepartmentID: dept}},
		{"日付の範囲（3 か月）", Filters{DateFrom: "2026-01-01", DateTo: "2026-03-31"}},
		{"未読だけ", Filters{Unread: true}},
		{"添付ありだけ", Filters{HasAttachment: true}},
		{"自分が送ったものだけ", Filters{CreatorUserID: heavyID}},
		{"削除済みを含む（本人のごみ箱）", Filters{IncludeDeleted: true}},
	} {
		rep.Filters = append(rep.Filters, perfRequests(ctx, t, s, heavy, f.name+"・社内メールだけ", mailReqs(mixed, mailOnly, f.f), 2))
	}
	// 多くのメールに当たる言葉（どのメールの本文にもある）
	for _, who := range people {
		t0 := time.Now()
		res, err := s.Search(ctx, who.p, Request{Q: "お疲れさまです"})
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
	// 20 人が同時に探す（すべての種類と社内メールだけ・多くのメールに当たる語とふつうの頻度の語を混ぜる）
	all := append(mailReqs(perfMail2, nil, Filters{}), mailReqs(perfMail3, mailOnly, Filters{})...)
	all = append(all, mailReqs(perfMailRare2, nil, Filters{})...)
	all = append(all, mailReqs(perfMailRare3, mailOnly, Filters{})...)
	all = append(all, mailReqs(perfMailLong, nil, Filters{})...)
	rep.Concurrent = perfRunRequests(ctx, t, s, w.spread(20), 10, 4101, all)

	// 送った直後・自分の箱から消した直後・全員が消した直後の次の検索
	found := func(p *rbac.Principal, id int64) bool {
		t.Helper()
		res, err := s.Search(ctx, p, Request{Q: "鮮度の確かめ", Kinds: mailOnly})
		if err != nil {
			t.Fatal(err)
		}
		for _, g := range res.Groups {
			for _, it := range g.Items {
				if it.ID == id {
					return true
				}
			}
		}
		return false
	}
	senderID, sender := users[20], w.principals[20]
	t0 = time.Now()
	fresh, err := insertSentMail(ctx, db, senderID, []int64{heavyID}, false, "鮮度の確かめ（送った直後）", "送った直後の次の検索に出るかを確かめます。")
	if err != nil {
		t.Fatal(err)
	}
	ok := found(heavy, fresh)
	rep.Freshness.AfterSendMs = durMs(time.Since(t0))
	if !ok {
		t.Error("送った直後のメールが、次の検索に出ません")
	}
	purge := func(uid int64) {
		t.Helper()
		now := timeutil.NowString()
		if _, err := db.Write().ExecContext(ctx, `UPDATE mail_box SET trashed_at = ?, purged_at = ? WHERE message_id = ? AND user_id = ?`,
			now, now, fresh, uid); err != nil {
			t.Fatal(err)
		}
	}
	t0 = time.Now()
	purge(heavyID)
	gone := !found(heavy, fresh)
	rep.Freshness.AfterOwnPurgeMs = durMs(time.Since(t0))
	if !gone || !found(sender, fresh) {
		t.Error("自分の箱から消した直後の検索が違います（消した人に出る・差出人に出ない）")
	}
	t0 = time.Now()
	purge(senderID)
	goneAll := !found(sender, fresh)
	rep.Freshness.AfterEveryonePurgedMs = durMs(time.Since(t0))
	rep.Freshness.IndexDocRemoved = !hasDoc(t, s, "mail_message", fresh)
	if !goneAll || !rep.Freshness.IndexDocRemoved {
		t.Error("全員が消したメールが、検索か索引に残っています")
	}

	// 作り直し（そのあいだも 10 人が探す）
	t0 = time.Now()
	started, err := s.Reindex(ctx)
	if err != nil || !started {
		t.Fatalf("作り直しを始められません: %v %v", started, err)
	}
	rep.Reindex.DuringSearch = perfRunRequests(ctx, t, s, w.spread(10), 10, 4102, all)
	if err := s.WaitIdle(ctx); err != nil {
		t.Fatal(err)
	}
	rep.Reindex.Seconds = time.Since(t0).Seconds()
	rep.Reindex.Bytes = dirBytes(dir)

	target := func(label string, limit float64) bool {
		ok := true
		for _, r := range rep.FirstPage {
			if strings.Contains(r.Name, label) {
				ok = ok && r.P50Ms <= limit
			}
		}
		return ok
	}
	rep.Targets["ふつうの頻度の3文字以上の語_中央値300ms以内"] = target("ふつうの頻度の 3 文字以上", 300)
	rep.Targets["ふつうの頻度の2文字の語_中央値500ms以内"] = target("ふつうの頻度の 2 文字", 500)
	rep.Targets["多くのメールに当たる3文字以上の語_中央値300ms以内"] = target("多くのメールに当たる 3 文字以上", 300)
	rep.Targets["多くのメールに当たる2文字の語_中央値500ms以内"] = target("多くのメールに当たる 2 文字", 500)
	rep.Targets["作り直し_5分以内"] = rep.Reindex.Seconds <= 300
	rep.Targets["作り直しのあいだの検索_95%が1秒以内"] = rep.Reindex.DuringSearch.P95Ms <= 1000

	var mem runtime.MemStats
	runtime.ReadMemStats(&mem)
	rep.HeapMB = float64(mem.HeapAlloc) / (1 << 20)
	out, err := json.MarshalIndent(rep, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%s", out)
	if path := os.Getenv("GYOMU_PERF_MAIL_SEARCH_OUT"); path != "" {
		if err := os.WriteFile(path, out, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}
