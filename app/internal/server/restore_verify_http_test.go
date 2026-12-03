package server_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"gyomu/app/internal/approval"
	"gyomu/app/internal/attach"
	"gyomu/app/internal/auth"
	"gyomu/app/internal/backup"
	"gyomu/app/internal/config"
	"gyomu/app/internal/filescan"
	"gyomu/app/internal/filescan/scantest"
	"gyomu/app/internal/modules"
	"gyomu/app/internal/netguard"
	"gyomu/app/internal/recovery"
	"gyomu/app/internal/search"
	"gyomu/app/internal/server"
	"gyomu/app/internal/store"
	"gyomu/app/internal/testfixture"
	"gyomu/app/internal/winenv"
)

// 同じ PC・新しい PC へ戻したあと、元（バックアップを作った時点）と比べる（自動の確かめ）:
//   - 表ごとの件数と中身（すべての行・すべての列）
//   - ファイルの数と SHA-256（添付ファイル・共有資料のすべての版・社内メールの添付）
//   - 社内メールの宛先・既読・スレッド、予定の参加者と代理、ごみ箱、共有資料の過去の版、権限（表の中身と、見える範囲）
//   - 索引を作り直したあとの検索（管理者・一般社員）
// 親機のアプリの起動し直しは、起動の組み立て（cmd/gyomu の applyRestoreAndOpen と main）と同じ順で、試験の中で行う。

// restoreEnv は、戻す試験の親機の置き場（業務データの場所・DB・ファイルのフォルダ・バックアップの保存先）。
type restoreEnv struct {
	cfg       config.Config
	dbPath    string
	attach    string
	shared    string
	mail      string
	backupDir string
}

func (e restoreEnv) dataDir() string { return e.cfg.Storage.DataDir }

func (e restoreEnv) dirs() backup.RestoreDirs {
	return backup.RestoreDirs{Attachments: e.attach, SharedDocuments: e.shared, MailAttachments: e.mail}
}

// restoreFileCheck は、戻すファイルを受け取りと同じ決まり（形式・ウイルス）で確かめる口（試験の検査器）。
func restoreFileCheck() backup.FileCheck {
	return filescan.New(filescan.Options{Scanner: scantest.New(), Timeout: 2 * time.Second}).CheckRestored
}

func (e restoreEnv) manager(db *store.DB) *backup.Manager {
	m := backup.NewManager(backup.Options{DB: db, DataDir: e.dataDir(), DatabasePath: e.dbPath, AttachmentDir: e.attach,
		SharedDocumentDir: e.shared, MailAttachmentDir: e.mail, BackupDir: e.backupDir, AppVersion: "test"})
	m.RestoreFileCheck = restoreFileCheck()
	return m
}

// withRestoreEnv は、添付ファイル・共有資料・社内メールの添付もバックアップに入れる親機にする（env に置き場を控える）。
func withRestoreEnv(t *testing.T, env *restoreEnv) func(*server.Options) {
	return func(o *server.Options) {
		*env = restoreEnv{cfg: o.Config, dbPath: o.DB.Path(), attach: filepath.Join(o.Config.Storage.DataDir, "data", "attachments"),
			shared: o.Config.SharedDocumentDir(), mail: o.Config.MailAttachmentDir(), backupDir: o.Config.Storage.BackupDir}
		o.Backup = env.manager(o.DB)
	}
}

// startOn は、起動し直した親機（戻したあとの DB と、同じ置き場）を組み立てる。検索の索引は、起動の組み立てと同じく作り直す。
func startOn(t *testing.T, env restoreEnv, db *store.DB) *harness {
	t.Helper()
	return startOnWith(t, env, db, nil)
}

// startOnWith は、組み立ての前に Options を変えられる startOn。
func startOnWith(t *testing.T, env restoreEnv, db *store.DB, adjust func(*server.Options)) *harness {
	t.Helper()
	sessions := auth.NewSessionManager(db, time.Hour)
	authn := auth.NewAuthenticator(db, sessions, auth.LoginPolicy{MaxFailures: 5, Lockout: time.Minute})
	guard, err := netguard.NewGuard(true)
	if err != nil {
		t.Fatal(err)
	}
	scanner := scantest.New()
	intake := filescan.New(filescan.Options{Dir: env.cfg.QuarantineDir(), Scanner: scanner, Timeout: 2 * time.Second, DB: db})
	engine := approval.NewEngine(db)
	idx := search.New(search.Options{DB: db, Dir: env.cfg.SearchIndexDir(), Approval: engine, SyncInitialBuild: true,
		ForceRebuild: true, ForceReason: "バックアップから復元したため"})
	opts := server.Options{
		DB: db, Config: env.cfg, Auth: authn, Approval: engine, Backup: env.manager(db),
		Attach: attach.NewManager(attach.Options{DB: db, Dir: env.attach, MaxBytes: env.cfg.AttachmentMaxBytes(),
			AllowedExt: env.cfg.Storage.AttachmentAllowedExt, Intake: intake}),
		FileScan: intake, Guard: guard, OSEnv: winenv.New(), Version: "test", Search: idx,
	}
	if adjust != nil {
		adjust(&opts)
	}
	srv, err := server.New(opts)
	if err != nil {
		t.Fatalf("起動し直した親機を組み立てられません: %v", err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(func() {
		ts.Close()
		_ = srv.Close()
		_ = idx.Close()
	})
	return &harness{t: t, ts: ts, db: db, srv: srv, engine: engine, dataDir: env.dataDir(), scanner: scanner,
		quarantine: env.cfg.QuarantineDir(), backupDir: env.backupDir}
}

// finishStart は、置いたあとの起動の続き（DB を開いて移行 → 起動を確かめたら手順の記録を片付ける → この PC に結び付くものを整える →
// 結果を残す → 起動）。
func finishStart(t *testing.T, env restoreEnv, res *backup.RestoreResult, prior *recovery.PCState) *harness {
	t.Helper()
	ctx := context.Background()
	db, err := store.Open(env.dbPath)
	if err != nil {
		t.Fatalf("戻したあとの DB を開けません: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if err := modules.Sync(ctx, db); err != nil {
		t.Fatal(err)
	}
	if res.OK {
		if err := backup.FinishAppliedRestore(env.dataDir()); err != nil {
			t.Fatal(err)
		}
		res.StartConfirmed = true
		if _, err := recovery.Apply(ctx, db, res, prior); err != nil {
			t.Fatalf("この PC に結び付くものを整えられません: %v", err)
		}
	}
	env.manager(db).AfterRestore(ctx, res)
	return startOn(t, env, db)
}

// restartAfterRestore は、親機のアプリを起動し直す（止める → 戻す前の DB から、この PC のものを読む → DB を開く前に置き、整合性・件数・
// ファイルの数を確かめる〈通らなければ戻す〉→ 起動の続き）。
func restartAfterRestore(t *testing.T, h *harness, env restoreEnv) (*harness, *backup.RestoreResult) {
	t.Helper()
	h.ts.Close()
	_ = h.srv.Close()
	_ = h.db.Close()
	prior, err := recovery.Capture(context.Background(), env.dbPath)
	if err != nil {
		t.Fatalf("戻す前のこの PC のもの: %v", err)
	}
	res, err := backup.ApplyPendingRestoreDirs(env.dataDir(), env.dbPath, env.dirs())
	if err != nil || res == nil {
		t.Fatalf("復元の適用: %+v %v", res, err)
	}
	return finishStart(t, env, res, prior), res
}

// startOnNewPC は、新しい PC のはじめての起動の「バックアップから始める」（新しい業務データの場所へ展開して確かめる → 起動の続き）。
// 元の PC の封は、この PC では開けない。
func startOnNewPC(t *testing.T, src restoreEnv, genName string) (*harness, restoreEnv, *backup.RestoreResult) {
	t.Helper()
	root := t.TempDir()
	cfg := src.cfg
	cfg.Storage.DataDir = filepath.Join(root, "業務データ")
	cfg.Storage.BackupDir = filepath.Join(root, "バックアップ")
	env := restoreEnv{cfg: cfg, dbPath: filepath.Join(cfg.Storage.DataDir, "database", "gyomu.db"),
		attach: filepath.Join(cfg.Storage.DataDir, "data", "attachments"), shared: cfg.SharedDocumentDir(), mail: cfg.MailAttachmentDir(),
		backupDir: cfg.Storage.BackupDir}
	if _, err := backup.PrepareStartFromBackup(context.Background(), backup.StartOptions{ArchivePath: filepath.Join(src.backupDir, genName),
		AcceptUnverified: true, DataDir: env.dataDir(), RestoreFileCheck: restoreFileCheck()}); err != nil {
		t.Fatalf("バックアップから始める準備: %v", err)
	}
	res, err := backup.ApplyPendingRestoreDirs(env.dataDir(), env.dbPath, env.dirs())
	if err != nil || res == nil || !res.OK {
		t.Fatalf("新しい PC への復元の適用: %+v %v", res, err)
	}
	h := finishStart(t, env, res, nil)
	return h, env, res
}

// ---------------------------------------------------------------------------
// 比べる
// ---------------------------------------------------------------------------

// dbSnapshot は、表ごとのすべての行（列の名前と値の文。並びによらない）。
type dbSnapshot map[string][]string

// snapshotIgnoredColumns は、起動のたびに変わるため比べない列（理由）。行そのものと、ほかの列は比べる。
var snapshotIgnoredColumns = map[string]map[string]string{
	"module": {"updated_at": "起動のたびに、機能の定義を合わせ直した日時を入れる（使うかどうか〈enabled〉は比べる）"},
}

func snapshotDB(t *testing.T, db *store.DB) dbSnapshot {
	t.Helper()
	rows, err := db.Read().QueryContext(context.Background(), `SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%'`)
	if err != nil {
		t.Fatal(err)
	}
	var tables []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			t.Fatal(err)
		}
		tables = append(tables, n)
	}
	_ = rows.Close()
	out := dbSnapshot{}
	for _, table := range tables {
		out[table] = tableRows(t, db, table)
	}
	return out
}

func tableRows(t *testing.T, db *store.DB, table string) []string {
	t.Helper()
	rows, err := db.Read().QueryContext(context.Background(), `SELECT * FROM "`+table+`"`)
	if err != nil {
		t.Fatalf("表「%s」を読めません: %v", table, err)
	}
	defer func() { _ = rows.Close() }()
	cols, _ := rows.Columns()
	out := []string{}
	for rows.Next() {
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			t.Fatal(err)
		}
		var b strings.Builder
		for i, c := range cols {
			if _, skip := snapshotIgnoredColumns[table][c]; skip {
				continue
			}
			if i > 0 {
				b.WriteString(" | ")
			}
			b.WriteString(c + "=")
			switch v := vals[i].(type) {
			case nil:
				b.WriteString("NULL")
			case []byte:
				b.WriteString(string(v))
			default:
				fmt.Fprint(&b, v)
			}
		}
		out = append(out, b.String())
	}
	sort.Strings(out)
	return out
}

// diffRows は、a にだけある行と b にだけある行。
func diffRows(a, b []string) (onlyA, onlyB []string) {
	n := map[string]int{}
	for _, r := range a {
		n[r]++
	}
	for _, r := range b {
		n[r]--
	}
	for r, c := range n {
		for ; c > 0; c-- {
			onlyA = append(onlyA, r)
		}
		for ; c < 0; c++ {
			onlyB = append(onlyB, r)
		}
	}
	sort.Strings(onlyA)
	sort.Strings(onlyB)
	return onlyA, onlyB
}

func someRows(rows []string) string {
	if len(rows) > 2 {
		rows = rows[:2]
	}
	out := make([]string, 0, len(rows))
	for _, r := range rows {
		if rs := []rune(r); len(rs) > 400 {
			r = string(rs[:400]) + "…"
		}
		out = append(out, r)
	}
	return strings.Join(out, "\n    ")
}

// sameTables は、戻したデータの表を元と比べる。skip の表は比べない（理由は値に書く）。grows の表は、元の行がすべて残っていること
// （戻したあとに記録を足す表）。
func sameTables(t *testing.T, what string, before, after dbSnapshot, skip, grows map[string]string) {
	t.Helper()
	for table, rows := range before {
		if _, ok := skip[table]; ok {
			continue
		}
		got, ok := after[table]
		if !ok {
			t.Errorf("%s: 表「%s」がありません", what, table)
			continue
		}
		missing, extra := diffRows(rows, got)
		if _, ok := grows[table]; ok {
			extra = nil
		}
		if len(missing) > 0 || len(extra) > 0 {
			t.Errorf("%s: 表「%s」が元と違います（元 %d 件・戻したもの %d 件）\n  元にだけある行:\n    %s\n  戻したものにだけある行:\n    %s",
				what, table, len(rows), len(got), someRows(missing), someRows(extra))
		}
	}
	if len(after) != len(before) {
		t.Errorf("%s: 表の数が違います（元 %d・戻したもの %d）", what, len(before), len(after))
	}
}

// fileHashes は、フォルダのファイルの SHA-256（キーは「何番めのフォルダ:中の場所」）。受け取りの途中の一時ファイルは数えない。
func fileHashes(t *testing.T, dirs ...string) map[string]string {
	t.Helper()
	out := map[string]string{}
	for i, d := range dirs {
		err := filepath.WalkDir(d, func(p string, e fs.DirEntry, err error) error {
			if err != nil {
				if p == d && errors.Is(err, fs.ErrNotExist) {
					return nil
				}
				return err
			}
			if e.IsDir() || strings.Contains(e.Name(), ".incoming") {
				return nil
			}
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			rel, _ := filepath.Rel(d, p)
			sum := sha256.Sum256(b)
			out[fmt.Sprintf("%d:%s", i, filepath.ToSlash(rel))] = hex.EncodeToString(sum[:])
			return nil
		})
		if err != nil {
			t.Fatalf("ファイルを読めません（%s）: %v", d, err)
		}
	}
	return out
}

func sameFiles(t *testing.T, what string, before, after map[string]string) {
	t.Helper()
	for k, sum := range before {
		if got, ok := after[k]; !ok {
			t.Errorf("%s: ファイル %s がありません", what, k)
		} else if got != sum {
			t.Errorf("%s: ファイル %s の SHA-256 が違います", what, k)
		}
	}
	for k := range after {
		if _, ok := before[k]; !ok {
			t.Errorf("%s: 元に無いファイル %s があります", what, k)
		}
	}
}

// 検索で比べる種類（管理者と一般社員。見える範囲も比べる）。
var restoreSearchKinds = []string{"customer", "quote", "invoice", "mail_message", "schedule_event", "document", "link", "attachment", "project",
	"leave_request"}

func searchHits(t *testing.T, c *client) map[string]map[int64]bool {
	t.Helper()
	out := map[string]map[int64]bool{}
	for _, k := range restoreSearchKinds {
		hits, _ := allHits(t, c, commonTerm, k, nil)
		out[k] = hits
	}
	return out
}

func sameHits(t *testing.T, what string, before, after map[string]map[int64]bool) {
	t.Helper()
	for k, ids := range before {
		if len(ids) == 0 {
			t.Errorf("%s: 元の検索で「%s」が見つかりません（比べる意味がありません）", what, k)
		}
		if !sameIDSet(ids, after[k]) {
			t.Errorf("%s: 「%s」の検索の結果が違います（元 %v・戻したあと %v）", what, k, keysOfIDs(ids), keysOfIDs(after[k]))
		}
	}
}

func sameIDSet(a, b map[int64]bool) bool {
	if len(a) != len(b) {
		return false
	}
	for id := range a {
		if !b[id] {
			return false
		}
	}
	return true
}

func keysOfIDs(m map[int64]bool) []int64 {
	out := make([]int64, 0, len(m))
	for id := range m {
		out = append(out, id)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

func oneInt(t *testing.T, db *store.DB, q string, args ...any) int {
	t.Helper()
	var v int
	if err := db.Read().QueryRowContext(context.Background(), q, args...).Scan(&v); err != nil {
		t.Fatalf("%v\n%s", err, q)
	}
	return v
}

// ---------------------------------------------------------------------------
// 試験の世界（横断検索の試験の世界に、参加者・既読とスレッド・共有資料の過去の版・ファイルの実体・ごみ箱を足す）
// ---------------------------------------------------------------------------

func pdfBody(label string) []byte {
	return []byte("%PDF-1.4\n% " + label + "\n" + strings.Repeat(label+"。", 300))
}

func writeFileAt(t *testing.T, dir, rel string, body []byte) {
	t.Helper()
	p := filepath.Join(dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, body, 0o600); err != nil {
		t.Fatal(err)
	}
}

func buildRestoreWorld(t *testing.T) (*sworld, restoreEnv) {
	t.Helper()
	return buildRestoreWorldWith(t, nil)
}

// buildRestoreWorldWith は、組み立ての前に Options を変えられる buildRestoreWorld（試験で必要な部品を足す）。
func buildRestoreWorldWith(t *testing.T, adjust func(*server.Options)) (*sworld, restoreEnv) {
	t.Helper()
	var env restoreEnv
	w := newSearchWorldOn(t, newHarnessWith(t, func(o *server.Options) {
		withRestoreEnv(t, &env)(o)
		if adjust != nil {
			adjust(o)
		}
	}))
	now := w.now

	// 予定の参加者（部署 A の 2 人）
	w.exec(`INSERT INTO schedule_attendee (event_id, employee_id) VALUES (?, ?), (?, ?)`, w.rec("ev", "A"), w.emp["A1"], w.rec("ev", "A"), w.emp["A2"])
	// 社内メール: 青木は A を読んだ（既読）。青木から管理者へ、A への返信（同じスレッド。送ったメールは変えられないため、下書きのうちに決めて送る）
	mlA := w.rec("ml", "A")
	w.exec(`UPDATE mail_box SET is_unread = 0, first_read_at = ? WHERE message_id = ? AND user_id = ?`, now, mlA, w.user["empA"])
	reply := w.exec(`INSERT INTO mail_message (sender_id, status, kind, subject, body, thread_id, parent_id, created_at, updated_at)
        VALUES (?, 'draft', 'reply', ?, '承知しました。', ?, ?, ?, ?)`, w.user["empA"], commonTerm+" Re: 月次の打ち合わせ", mlA, mlA, now, now)
	w.exec(`INSERT INTO mail_recipient (message_id, user_id, sort_order) VALUES (?, ?, 0)`, reply, w.user["admin"])
	w.exec(`UPDATE mail_message SET status = 'sent', sent_at = ?, updated_at = ?, recipient_count = 1, version = version + 1 WHERE id = ?`, now, now, reply)
	w.exec(`INSERT INTO mail_box (message_id, user_id, role, sent_at, is_unread) VALUES (?, ?, 'sender', ?, 0)`, reply, w.user["empA"], now)
	w.exec(`INSERT INTO mail_box (message_id, user_id, role, sent_at, is_unread) VALUES (?, ?, 'recipient', ?, 1)`, reply, w.user["admin"], now)
	w.set("ml", "R", reply)
	// 共有資料 A の第 2 版（第 1 版は過去の版として残る）
	w.exec(`INSERT INTO document_version (document_id, version_no, original_name, stored_name, ext, format, content_type, size_bytes, sha256, created_at)
        VALUES (?, 2, '規程1（改訂）.pdf', 's/doc1-v2.pdf', '.pdf', 'pdf', 'application/pdf', 10, 'x', ?)`, w.rec("dc", "A"), now)
	w.exec(`UPDATE document SET current_version = 2 WHERE id = ?`, w.rec("dc", "A"))
	// ファイルの実体（添付ファイル・共有資料のすべての版・社内メールの添付）
	writeFileAt(t, env.attach, "at-A.pdf", pdfBody("見積 A の添付"))
	writeFileAt(t, env.attach, "at-B.pdf", pdfBody("見積 B の添付"))
	writeFileAt(t, env.shared, "s/doc1.pdf", pdfBody("規程 1 の第 1 版"))
	writeFileAt(t, env.shared, "s/doc2.pdf", pdfBody("規程 2"))
	writeFileAt(t, env.shared, "s/doc1-v2.pdf", pdfBody("規程 1 の第 2 版"))
	writeFileAt(t, env.mail, fmt.Sprintf("209901/%032d.pdf", mlA), pdfBody("月次資料"))
	// ごみ箱: 取引の無い取引先を、理由をつけて消す
	cu := w.exec(`INSERT INTO customer (code, name, name_kana, department_id, staff_employee_id, phone, note, created_at, created_by, updated_at)
        VALUES ('CX99', '消す商店', 'ケスショウテン', ?, ?, '', '', ?, ?, ?)`, w.deptA, w.emp["A1"], now, w.user["admin"], now)
	if res := w.c["admin"].do("DELETE", fmt.Sprintf("/api/customers/%d", cu), map[string]any{"reason": "取引が終わったため"}); res.status != http.StatusOK &&
		res.status != http.StatusNoContent {
		t.Fatalf("取引先をごみ箱へ入れられません: %d %s", res.status, res.errorMessage())
	}
	w.set("cu", "X", cu)
	return w, env
}

// recoveryView は GET /api/recovery の応答（最後に戻したあとに行ったこと）。
type recoveryView struct {
	Report *struct {
		NewPC bool `json:"new_pc"`
	} `json:"report"`
}

func getRecovery(t *testing.T, c requester) recoveryView {
	t.Helper()
	res := c.do("GET", "/api/recovery", nil)
	if res.status != http.StatusOK {
		t.Fatalf("新しい PC への復旧の状態を読めません: %d %s", res.status, res.errorMessage())
	}
	var v recoveryView
	res.decode(t, &v)
	return v
}

// 戻したあと、比べない表・行が増える表（理由）。
var (
	restoreGrows = map[string]string{
		"audit_log":              "戻したことを操作履歴に足す（元の行はすべて残る）",
		"notification":           "戻したことを管理者へ知らせる",
		"notification_recipient": "戻したことを管理者へ知らせる",
		"search_queue":           "足した操作履歴・お知らせを、検索の索引へ反映する控え（元の行はすべて残る）",
	}
	samePCSkip = map[string]string{
		"user_session": "ログインのセッション（再認証の印を含む）は片付ける",
		"request_key":  "押し直しの控え（一時的な印）は片付ける",
		"app_setting":  "この PC の設定（保存先の決め・接続の設定）は戻す前のこの PC のもの。最後の復元・復旧の記録を足す",
	}
	newPCSkip = map[string]string{
		"user_session":  "ログインのセッション（再認証の印を含む）は片付ける",
		"request_key":   "押し直しの控え（一時的な印）は片付ける",
		"login_attempt": "元の PC のログインの失敗の記録は引き継がない",
		"app_setting":   "元の PC の実行の記録は引き継がない。最後の復元・復旧の記録を足す",
	}
)

// 同じ PC（復元の案内）と新しい PC（はじめての起動の「バックアップから始める」）へ戻したあと、元と比べて同じであること。
// 同じ PC では、バックアップのあとに入れたものが消える。新しい PC では、元の PC に結び付くものを引き継がない。
func TestRestoreMatchesTheSourceOnSamePCAndNewPC(t *testing.T) {
	ctx := context.Background()
	w, env := buildRestoreWorld(t)
	h, admin, empA := w.h, w.c["admin"], w.c["empA"]

	hitsAdmin, hitsEmp := searchHits(t, admin), searchHits(t, empA)
	mailEmp := mailListedIDs(t, empA, true)
	before := snapshotDB(t, h.db)
	filesBefore := fileHashes(t, env.attach, env.shared, env.mail)
	for _, table := range []string{"company", "department", "employee", "app_user", "user_role", "user_permission", "role_permission",
		"customer", "quote", "sales_order", "delivery", "invoice", "payment", "attendance_correction", "leave_request", "project", "process_task",
		"work_log", "item", "stock_move", "expense_claim", "mail_message", "mail_recipient", "mail_box", "mail_attachment",
		"schedule_event", "schedule_attendee", "schedule_delegation", "document", "document_version", "link", "attachment", "trash_item",
		"audit_log", "user_session", "login_attempt"} {
		if len(before[table]) == 0 {
			t.Fatalf("元に「%s」の行がありません（比べる意味がありません）", table)
		}
	}
	if len(filesBefore) != 6 {
		t.Fatalf("元のファイル: %v", filesBefore)
	}

	name := mustCreateBackup(t, admin, "比べる時点")
	// バックアップには、この PC の鍵（署名の鍵・パスフレーズの封）・社内 LAN の HTTPS の認証局を入れない
	vr, err := backup.VerifyGenerationAt(ctx, env.backupDir, name, "", false)
	if err != nil || !vr.OK {
		t.Fatalf("バックアップの確かめ: %+v %v", vr, err)
	}
	for extra := range vr.Manifest.Extras {
		if strings.Contains(extra, "backup-protection") || strings.Contains(extra, "lan-https") {
			t.Errorf("バックアップに、この PC の鍵が入っています: %s", extra)
		}
	}

	t.Run("新しい PC", func(t *testing.T) {
		nh, nenv, res := startOnNewPC(t, env, name)
		if c := res.Compared; !res.StartFromBackup || c == nil || c.Attachments != 2 || c.SharedDocuments != 3 || c.MailAttachments != 1 || c.Rows <= 0 {
			t.Errorf("置いたあとに比べたもの: %+v", res.Compared)
		}
		sameTables(t, "新しい PC", before, snapshotDB(t, nh.db), newPCSkip, restoreGrows)
		sameFiles(t, "新しい PC", filesBefore, fileHashes(t, nenv.attach, nenv.shared, nenv.mail))

		// 引き継がずに作り直した・片付けたもの
		for _, table := range []string{"user_session", "request_key", "login_attempt"} {
			if n := oneInt(t, nh.db, "SELECT COUNT(*) FROM "+table); n != 0 {
				t.Errorf("新しい PC に、元の PC の %s が %d 件あります", table, n)
			}
		}
		if n := oneInt(t, nh.db, `SELECT COUNT(*) FROM app_setting WHERE key IN ('backup.last_run', 'backup.last_success')`); n != 0 {
			t.Errorf("新しい PC に、元の PC の実行の記録があります: %d", n)
		}
		for _, p := range []string{"lan-https", backup.ProtectionFileName} {
			if _, err := os.Stat(filepath.Join(nenv.dataDir(), p)); err == nil {
				t.Errorf("新しい PC に、元の PC の %s があります", p)
			}
		}

		// 元の管理者・社員でログインでき、同じものが見え、検索できる（索引は戻したデータから作り直した）
		na, ne := nh.login("admin", adminPassword), nh.login("empA", testfixture.TestPassword)
		sameHits(t, "新しい PC・管理者", hitsAdmin, searchHits(t, na))
		sameHits(t, "新しい PC・一般社員（部署 A）", hitsEmp, searchHits(t, ne))
		if got := mailListedIDs(t, ne, true); !sameIDSet(got, mailEmp) {
			t.Errorf("新しい PC の一般社員のメールの一覧: %v（元 %v）", keysOfIDs(got), keysOfIDs(mailEmp))
		}
		if v := getRecovery(t, na); v.Report == nil || !v.Report.NewPC {
			t.Errorf("新しい PC への復旧の結果: %+v", v)
		}
		if wz := getWizard(t, na); wz.Phase != "restored" || wz.states() != "done,done,skipped,done,done,done,done,done,done,skipped" {
			t.Errorf("新しい PC の案内の手順: %s %s", wz.Phase, wz.states())
		}
	})

	t.Run("同じ PC", func(t *testing.T) {
		// バックアップのあとに入れたもの（戻すと消えるはず）
		const later = "復元の後に入れた取引先"
		lateID := w.exec(`INSERT INTO customer (code, name, name_kana, department_id, staff_employee_id, phone, note, created_at, created_by, updated_at)
            VALUES ('CL01', ?, 'フッコウノアト', ?, ?, '', '', ?, ?, ?)`, later, w.deptA, w.emp["A1"], w.now, w.user["admin"], w.now)
		w.exec(`UPDATE mail_box SET is_unread = 1 WHERE message_id = ? AND user_id = ?`, w.rec("ml", "A"), w.user["empA"]) // 未読に戻した
		writeFileAt(t, env.attach, "late.pdf", pdfBody("あとから置いた添付"))

		u, _ := url.Parse(h.ts.URL)
		oldCookies := admin.http.Jar.Cookies(u)
		freshAuth(t, admin, adminPassword)
		if res := admin.do("POST", "/api/restore-wizard/prepare", map[string]any{"name": name, "confirm": true}); res.status != http.StatusOK {
			t.Fatalf("戻す準備ができません: %d %s", res.status, res.errorMessage())
		}
		h2, res := restartAfterRestore(t, h, env)
		if c := res.Compared; !res.OK || !res.StartConfirmed || res.RolledBack || c == nil || c.Attachments != 2 || c.SharedDocuments != 3 || c.MailAttachments != 1 {
			t.Fatalf("同じ PC への復元: %+v", res)
		}
		sameTables(t, "同じ PC", before, snapshotDB(t, h2.db), samePCSkip, restoreGrows)
		sameFiles(t, "同じ PC", filesBefore, fileHashes(t, env.attach, env.shared, env.mail))
		if n := oneInt(t, h2.db, `SELECT COUNT(*) FROM customer WHERE id = ?`, lateID); n != 0 {
			t.Error("バックアップのあとに入れた取引先が残っています")
		}
		if n := oneInt(t, h2.db, `SELECT COUNT(*) FROM user_session`); n != 0 {
			t.Errorf("ログインのセッションが %d 件残っています", n)
		}

		// 前のセッションは使えない（みなさんログインし直す）
		jar, _ := cookiejar.New(nil)
		u2, _ := url.Parse(h2.ts.URL)
		jar.SetCookies(u2, oldCookies)
		stale := &client{t: t, ts: h2.ts, http: &http.Client{Jar: jar}}
		if res := stale.do("GET", "/api/departments", nil); res.status != http.StatusUnauthorized {
			t.Errorf("前のセッションが使えます: %d", res.status)
		}

		a2, e2 := h2.login("admin", adminPassword), h2.login("empA", testfixture.TestPassword)
		sameHits(t, "同じ PC・管理者", hitsAdmin, searchHits(t, a2))
		sameHits(t, "同じ PC・一般社員（部署 A）", hitsEmp, searchHits(t, e2))
		if r := doSearch(t, a2, map[string]any{"q": later}); r.Total != 0 {
			t.Errorf("バックアップのあとに入れた取引先が、検索で見つかります: %d 件", r.Total)
		}
		if got := mailListedIDs(t, e2, true); !sameIDSet(got, mailEmp) {
			t.Errorf("同じ PC の一般社員のメールの一覧: %v（元 %v）", keysOfIDs(got), keysOfIDs(mailEmp))
		}
		if wz := getWizard(t, a2); wz.Phase != "restored" || wz.states() != "done,done,done,done,done,done,done,done,done,skipped" {
			t.Errorf("同じ PC の案内の手順: %s %s", wz.Phase, wz.states())
		}
		if v := getRecovery(t, a2); v.Report == nil || v.Report.NewPC {
			t.Errorf("同じ PC への復元の結果: %+v", v)
		}
	})
}

// 置いたあとの確かめ（表ごとの件数）で通らなければ、戻す前の状態へ自動で戻す: データ・ファイルは準備の前のまま（バックアップのあとに
// 入れたものも残る）、案内の手順は「比べる」が通らず「戻す前の状態に戻した」、いつもどおり登録できる。
func TestRestoreRollsBackAutomaticallyWhenThePlacedDataDoesNotMatch(t *testing.T) {
	var env restoreEnv
	h := newHarnessWith(t, withRestoreEnv(t, &env))
	h.setup()
	admin := h.login("admin", adminPassword)
	if res := admin.do("POST", "/api/departments", map[string]any{"code": "DKEEP", "name": "残す部署"}); res.status != http.StatusCreated {
		t.Fatalf("部署: %d %s", res.status, res.errorMessage())
	}
	writeFileAt(t, env.attach, "keep.pdf", pdfBody("残す添付"))
	name := mustCreateBackup(t, admin, "戻す時点")
	if res := admin.do("POST", "/api/departments", map[string]any{"code": "DLATE", "name": "あとから作った部署"}); res.status != http.StatusCreated {
		t.Fatalf("部署: %d %s", res.status, res.errorMessage())
	}
	writeFileAt(t, env.attach, "late.pdf", pdfBody("あとから置いた添付"))
	freshAuth(t, admin, adminPassword)
	if res := admin.do("POST", "/api/restore-wizard/prepare", map[string]any{"name": name, "confirm": true}); res.status != http.StatusOK {
		t.Fatalf("戻す準備ができません: %d %s", res.status, res.errorMessage())
	}
	before := snapshotDB(t, h.db)
	files := fileHashes(t, env.attach, env.shared, env.mail)

	// 置く前の作業用の場所の DB を、記録と合わないように変える（置いたあとの件数の確かめで見つかるはず）
	pdb, err := store.Open(filepath.Join(env.dataDir(), "restore-pending", "database", "gyomu.db"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pdb.Write().Exec(`DELETE FROM department WHERE code = 'DKEEP'`); err != nil {
		t.Fatal(err)
	}
	_ = pdb.Close()

	h2, res := restartAfterRestore(t, h, env)
	if res.OK || !res.RolledBack || res.FailedStep != backup.FailedAtCompare || !strings.Contains(strings.Join(res.Problems, " "), "department") {
		t.Fatalf("通らなかった復元: %+v", res)
	}
	sameTables(t, "戻す前の状態に戻したあと", before, snapshotDB(t, h2.db), map[string]string{"app_setting": "最後の復元の結果を残す"}, restoreGrows)
	sameFiles(t, "戻す前の状態に戻したあと", files, fileHashes(t, env.attach, env.shared, env.mail))
	a2 := h2.login("admin", adminPassword)
	wz := getWizard(t, a2)
	if wz.Phase != "rolled_back" || wz.states() != "done,done,done,done,done,done,failed,skipped,done,done" || wz.LastRestore == nil ||
		wz.LastRestore.FailedStep != backup.FailedAtCompare {
		t.Errorf("通らずに戻したときの案内: %s %s %+v", wz.Phase, wz.states(), wz.LastRestore)
	}
	if res := a2.do("POST", "/api/departments", map[string]any{"code": "DNEXT", "name": "戻したあとの部署"}); res.status != http.StatusCreated {
		t.Errorf("戻す前の状態のまま、登録できません: %d %s", res.status, res.body)
	}
}
