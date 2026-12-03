package search

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	_ "modernc.org/sqlite" // 純 Go の SQLite ドライバ（業務の DB と同じもの）

	"gyomu/app/internal/timeutil"
)

// ---------------------------------------------------------------------------
// 索引のファイル（業務データの場所の search/index-<世代>.db。業務の DB とは別の SQLite。バックアップに入れない）
//
//   - doc     … 種類（番号）・元の ID・並びの値（更新日時の秒）・番号・部署・担当者・作成者・日付・状態・金額・添付あり・削除済み・内容の印。
//     元の文は持たない（結果の件名・抜粋は、業務の DB のいまの記録から作る。持っていた元の文は、索引の 4 割を占めながら読まれていなかった）
//   - kind    … 種類の名前と番号（doc は番号で持つ）
//   - fts     … 3 文字以上の語の索引（trigram。本文は持たない contentless）
//   - fts2    … 2 文字の語の索引（2 文字ずつ重ねて区切った並び。本文は持たない）
//   - pending … ほかの表の名前が変わったときに作り直す記録（背景で少しずつ）
//   - meta    … 形の版・世代・作り終えた印・反映済みの変更の番号・種類の版
//
// 作り直しは、新しい世代のファイルに作り、確かめてから切り替える。そのあいだの検索は、いまのファイルを使う。
// ---------------------------------------------------------------------------

// indexSchemaVersion は索引のファイルの形の版。変えたら、ファイルを作り直す（版 1 は元の文を持っていた形）。
const indexSchemaVersion = 2

// 索引のファイルの名前: index-<世代 6 桁>.db。前の形（版 1）の索引は index.db で、見つけたら消す。
const (
	indexFilePrefix     = "index-"
	indexFileSuffix     = ".db"
	legacyIndexFileName = "index.db"
)

var (
	indexFileRE   = regexp.MustCompile(`^index-(\d+)\.db$`)
	indexFamilyRE = regexp.MustCompile(`^(index(?:-\d+)?\.db)(?:-wal|-shm|-journal)?$`)
)

func indexFileName(gen int64) string {
	return fmt.Sprintf("%s%06d%s", indexFilePrefix, gen, indexFileSuffix)
}

// 作り終えた印（meta の state）。作りかけのファイルは、検索に使わず、次の起動で消す。
const (
	stateBuilding = "building"
	stateReady    = "ready"
)

// errFTSUnavailable は、この SQLite で FTS5・trigram を使えないこと。
var errFTSUnavailable = errors.New("この環境の SQLite では全文検索（FTS5 の trigram）を使えません")

const (
	trigramTokenize = `'trigram case_sensitive 0 remove_diacritics 1'`
	// 2 文字の並びは、記号も 1 つの字として扱う（タブだけで区切る）。例: "a-" "株式"
	bigramTokenize = `"unicode61 remove_diacritics 0 categories 'L* N* Co M* P* S* Zs'"`
)

var indexSchema = []string{
	`CREATE TABLE IF NOT EXISTS meta (key TEXT PRIMARY KEY, value TEXT NOT NULL)`,
	`CREATE TABLE IF NOT EXISTS kind (id INTEGER PRIMARY KEY, name TEXT NOT NULL UNIQUE)`,
	`CREATE TABLE IF NOT EXISTS doc (
        id         INTEGER PRIMARY KEY,
        kind_id    INTEGER NOT NULL,
        rec_id     INTEGER NOT NULL,
        ord        INTEGER NOT NULL,
        number     TEXT    NOT NULL DEFAULT '',
        dept_id    INTEGER,
        staff_id   INTEGER,
        creator_id INTEGER,
        date       TEXT    NOT NULL DEFAULT '',
        status     TEXT    NOT NULL DEFAULT '',
        amount     INTEGER,
        has_attach INTEGER NOT NULL DEFAULT 0,
        deleted    INTEGER NOT NULL DEFAULT 0,
        sig        INTEGER NOT NULL
    )`,
	`CREATE UNIQUE INDEX IF NOT EXISTS doc_kind_rec ON doc(kind_id, rec_id)`,
	`CREATE TABLE IF NOT EXISTS pending (kind TEXT NOT NULL, rec_id INTEGER NOT NULL, PRIMARY KEY (kind, rec_id)) WITHOUT ROWID`,
	`CREATE VIRTUAL TABLE IF NOT EXISTS fts USING fts5(t, content='', contentless_delete=1, tokenize=` + trigramTokenize + `)`,
	`CREATE VIRTUAL TABLE IF NOT EXISTS fts2 USING fts5(t, content='', contentless_delete=1, detail=none, tokenize=` + bigramTokenize + `)`,
}

// indexMmapSize は、読み取りの接続が索引のファイルをメモリに写して読む大きさの上限（この SQLite の上限の 2GB）。
// 写さずに読むページは、1 枚ずつファイルから読み（ReadFile）、すべての接続が共有するページの控えの鍵で待たされる
// （索引が 470MB になり、256MB を超えた分がそうなっていた。CPU の記録で確かめた）。
const indexMmapSize = 2147418112

type dsnMode int

const (
	dsnRead  dsnMode = iota // 検索の読み取り（メモリに写す・読むだけ）
	dsnWrite                // 使っている索引の書き込み（変更の反映）
	dsnBuild                // 作っている索引の書き込み（検索に使っていないので、書き込みを確かめない）
)

func indexDSN(path string, mode dsnMode) string {
	s := "file:" + path + "?_pragma=busy_timeout(10000)"
	switch mode {
	case dsnRead:
		s += fmt.Sprintf("&_pragma=mmap_size(%d)&_query_only=1", indexMmapSize)
	case dsnWrite:
		s += "&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=cache_size(-16000)&_txlock=immediate"
	case dsnBuild:
		// 作りかけのファイルは、止まれば次の起動で消す。書き込みを確かめない（仕上げで確かめてから検索に使う）
		s += "&_pragma=journal_mode(WAL)&_pragma=synchronous(OFF)&_pragma=cache_size(-64000)&_pragma=wal_autocheckpoint(10000)&_txlock=immediate"
	}
	return s
}

// indexDB は索引のファイル 1 つ（1 本だけの書き込みの接続と、読み取りの接続）。
// 検索と反映は acquire で使い始め、release で終える。作り直しで外した索引（retire）は、使い終わったときに閉じ、
// 要ればファイルを消す（使っているあいだに閉じない・消さない）。
type indexDB struct {
	path string
	gen  int64
	r    *sql.DB // 読み取り（メモリに写す）。作っているあいだは nil
	w    *sql.DB // 書き込み（1 本）

	// applied は、この索引に反映した業務の DB の変更の控え（search_queue）の番号
	applied atomic.Int64
	kinds   atomic.Pointer[kindTable]

	refMu   sync.Mutex
	refs    int
	retired bool
	drop    bool
	closed  bool
	onClose func()
}

// kindTable は、種類の名前と、索引のファイルの中の番号。
type kindTable struct {
	byName map[string]int64
	byID   map[int64]string
}

func (ix *indexDB) kindID(name string) (int64, bool) {
	t := ix.kinds.Load()
	if t == nil {
		return 0, false
	}
	id, ok := t.byName[name]
	return id, ok
}

// reader は読み取りに使う接続（作っているあいだは書き込みの接続）。
func (ix *indexDB) reader() *sql.DB {
	if ix.r != nil {
		return ix.r
	}
	return ix.w
}

// acquire は、この索引を使い始める（外されていれば false）。
func (ix *indexDB) acquire() bool {
	ix.refMu.Lock()
	defer ix.refMu.Unlock()
	if ix.retired {
		return false
	}
	ix.refs++
	return true
}

// release は、この索引を使い終える（外された索引は、最後の人が閉じる）。
func (ix *indexDB) release() {
	ix.refMu.Lock()
	ix.refs--
	last := ix.retired && ix.refs == 0 && !ix.closed
	if last {
		ix.closed = true
	}
	ix.refMu.Unlock()
	if last {
		ix.shutdown()
	}
}

// retire は、この索引を外す（もう使い始めさせない）。使っている人がいなければすぐ、いれば最後の人が閉じる。drop ならファイルも消す。
func (ix *indexDB) retire(drop bool) {
	ix.refMu.Lock()
	ix.retired = true
	if drop {
		ix.drop = true
	}
	last := ix.refs == 0 && !ix.closed
	if last {
		ix.closed = true
	}
	ix.refMu.Unlock()
	if last {
		ix.shutdown()
	}
}

func (ix *indexDB) shutdown() {
	if ix.r != nil {
		_ = ix.r.Close()
	}
	if ix.w != nil {
		_ = ix.w.Close()
	}
	if ix.drop {
		if err := removeIndexFiles(ix.path); err != nil {
			slog.Warn("使い終えた検索の索引のファイルを消せませんでした（次の起動で消します）", "error", err)
		}
	}
	if ix.onClose != nil {
		ix.onClose()
	}
}

// createIndexDB は、新しい世代の索引のファイルを作る（作っているあいだの設定。読み取りの接続は finish で開く）。
func createIndexDB(ctx context.Context, path string, gen int64) (*indexDB, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("索引の置き場を作れません: %w", err)
	}
	if err := removeIndexFiles(path); err != nil {
		return nil, err
	}
	w, err := sql.Open("sqlite", indexDSN(path, dsnBuild))
	if err != nil {
		return nil, err
	}
	w.SetMaxOpenConns(1)
	w.SetMaxIdleConns(1)
	ix := &indexDB{path: path, gen: gen, w: w}
	fail := func(err error) (*indexDB, error) {
		_ = w.Close()
		_ = removeIndexFiles(path)
		if isFTSMissing(err) {
			return nil, errFTSUnavailable
		}
		return nil, err
	}
	for _, stmt := range indexSchema {
		if _, err := w.ExecContext(ctx, stmt); err != nil {
			return fail(err)
		}
	}
	for key, val := range map[string]string{"schema_version": strconv.Itoa(indexSchemaVersion), "generation": strconv.FormatInt(gen, 10),
		"state": stateBuilding} {
		if err := setMeta(ctx, w, key, val); err != nil {
			return fail(err)
		}
	}
	if err := ix.syncKinds(ctx); err != nil {
		return fail(err)
	}
	return ix, nil
}

// openIndexFile は、作り終えた索引のファイルを開く（検索に使う設定）。
func openIndexFile(ctx context.Context, path string, gen int64) (*indexDB, error) {
	w, err := sql.Open("sqlite", indexDSN(path, dsnWrite))
	if err != nil {
		return nil, err
	}
	w.SetMaxOpenConns(1)
	w.SetMaxIdleConns(1)
	r, err := openIndexReaders(path)
	if err != nil {
		_ = w.Close()
		return nil, err
	}
	ix := &indexDB{path: path, gen: gen, w: w, r: r}
	if err := ix.syncKinds(ctx); err != nil {
		_ = r.Close()
		_ = w.Close()
		return nil, err
	}
	ix.applied.Store(ix.metaInt(ctx, "applied_seq"))
	return ix, nil
}

func openIndexReaders(path string) (*sql.DB, error) {
	r, err := sql.Open("sqlite", indexDSN(path, dsnRead))
	if err != nil {
		return nil, err
	}
	n := searchConns() + 2
	r.SetMaxOpenConns(n)
	r.SetMaxIdleConns(n)
	r.SetConnMaxIdleTime(10 * time.Minute)
	return r, nil
}

// syncKinds は、登録されている種類を kind の表に入れ（無いものだけ）、番号を読み直す。
func (ix *indexDB) syncKinds(ctx context.Context) error {
	tx, err := ix.w.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	for _, k := range Kinds() {
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO kind (name) VALUES (?)`, k.Name); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	rows, err := ix.w.QueryContext(ctx, `SELECT id, name FROM kind`)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	t := &kindTable{byName: map[string]int64{}, byID: map[int64]string{}}
	for rows.Next() {
		var id int64
		var name string
		if err := rows.Scan(&id, &name); err != nil {
			return err
		}
		t.byName[name], t.byID[id] = id, name
	}
	if err := rows.Err(); err != nil {
		return err
	}
	ix.kinds.Store(t)
	return nil
}

// quickCheck は索引のファイルが壊れていないかを確かめる。
func (ix *indexDB) quickCheck(ctx context.Context) error {
	rows, err := ix.reader().QueryContext(ctx, `PRAGMA quick_check`)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			return err
		}
		if v != "ok" {
			return errors.New("索引のファイルに問題があります")
		}
	}
	return rows.Err()
}

func (ix *indexDB) meta(ctx context.Context, key string) string {
	var v string
	if err := ix.reader().QueryRowContext(ctx, `SELECT value FROM meta WHERE key = ?`, key).Scan(&v); err != nil {
		return ""
	}
	return v
}

func (ix *indexDB) metaInt(ctx context.Context, key string) int64 {
	n, _ := strconv.ParseInt(ix.meta(ctx, key), 10, 64)
	return n
}

// finish は、作り終えた索引を検索に使える形に仕上げる（FTS の部分を 1 つにまとめる・書き込みを確実にする・読み取りの接続を開く）。
func (ix *indexDB) finish(ctx context.Context) error {
	// 部分に分かれた FTS の索引を 1 つにまとめる（探すときに読む部分が減る）
	for _, t := range []string{"fts", "fts2"} {
		if _, err := ix.w.ExecContext(ctx, `INSERT INTO `+t+`(`+t+`) VALUES('optimize')`); err != nil {
			return err
		}
	}
	// 作っているあいだの設定（書き込みを確かめない）の接続を閉じ、ふつうの設定で開き直す
	if err := ix.w.Close(); err != nil {
		return err
	}
	w, err := sql.Open("sqlite", indexDSN(ix.path, dsnWrite))
	if err != nil {
		return err
	}
	w.SetMaxOpenConns(1)
	w.SetMaxIdleConns(1)
	ix.w = w
	// WAL の中身をファイルへ移す（synchronous=NORMAL の checkpoint は、終わったあとにファイルを同期する）
	if _, err := ix.w.ExecContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
		return err
	}
	r, err := openIndexReaders(ix.path)
	if err != nil {
		return err
	}
	ix.r = r
	return nil
}

// markReady は、作り終えた印（と種類の版）を置き、確実に書く。これより前に止まったファイルは、次の起動で消す。
func (ix *indexDB) markReady(ctx context.Context, kinds []*Kind) error {
	tx, err := ix.w.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := setMeta(ctx, tx, "state", stateReady); err != nil {
		return err
	}
	for _, k := range kinds {
		if err := setMeta(ctx, tx, "kind:"+k.Name, strconv.Itoa(k.Version)); err != nil {
			return err
		}
	}
	if err := setMeta(ctx, tx, "last_built_at", timeutil.NowString()); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	_, err = ix.w.ExecContext(ctx, `PRAGMA wal_checkpoint(PASSIVE)`)
	return err
}

type execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

func setMeta(ctx context.Context, x execer, key, value string) error {
	_, err := x.ExecContext(ctx, `INSERT INTO meta (key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`, key, value)
	return err
}

// removeIndexFiles は索引のファイル（と WAL の付属のファイル）を消す。索引は業務の DB から作り直せる。
func removeIndexFiles(path string) error {
	for _, p := range []string{path, path + "-wal", path + "-shm", path + "-journal"} {
		if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("索引のファイルを消せません: %w", err)
		}
	}
	return nil
}

// indexFile は、置き場にある索引のファイル 1 つ。
type indexFile struct {
	path string
	gen  int64
}

// listIndexFiles は、置き場の索引のファイル（index-<世代>.db）を、新しい世代から並べる。
func listIndexFiles(dir string) ([]indexFile, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []indexFile
	for _, e := range entries {
		m := indexFileRE.FindStringSubmatch(e.Name())
		if m == nil || e.IsDir() {
			continue
		}
		gen, err := strconv.ParseInt(m[1], 10, 64)
		if err != nil {
			continue
		}
		out = append(out, indexFile{path: filepath.Join(dir, e.Name()), gen: gen})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].gen > out[j].gen })
	return out, nil
}

// probeIndexFile は、索引のファイルの形の版・作り終えた印・世代を読む（壊れていれば誤り）。
func probeIndexFile(ctx context.Context, path string) (ver int, state string, gen int64, err error) {
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(10000)")
	if err != nil {
		return 0, "", 0, err
	}
	defer func() { _ = db.Close() }()
	db.SetMaxOpenConns(1)
	rows, err := db.QueryContext(ctx, `SELECT key, value FROM meta WHERE key IN ('schema_version', 'state', 'generation')`)
	if err != nil {
		return 0, "", 0, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			return 0, "", 0, err
		}
		switch k {
		case "schema_version":
			ver, _ = strconv.Atoi(v)
		case "state":
			state = v
		case "generation":
			gen, _ = strconv.ParseInt(v, 10, 64)
		}
	}
	return ver, state, gen, rows.Err()
}

// openBestIndex は、置き場から、使える索引（いちばん新しい世代で、形の版が合い、作り終えた印があり、壊れていないもの）を開く。
// 作りかけのファイル（作り直しの途中で止まった）は飛ばし、interrupted を返す。いちばん新しい作り終えたファイルが使えなければ、
// 古い世代には戻らない（切り替えのあとの変更が入っていないため）。使わないファイル（前の形・作りかけ・古い世代）は消す。
func openBestIndex(ctx context.Context, dir string) (ix *indexDB, reason string, interrupted bool, err error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, "", false, fmt.Errorf("索引の置き場を作れません: %w", err)
	}
	files, err := listIndexFiles(dir)
	if err != nil {
		return nil, "", false, err
	}
	if _, err := os.Stat(filepath.Join(dir, legacyIndexFileName)); err == nil && len(files) == 0 {
		reason = "アプリの更新で索引の形が変わったため"
	}
	for _, f := range files {
		ver, state, gen, perr := probeIndexFile(ctx, f.path)
		if perr == nil && ver == indexSchemaVersion && state == stateBuilding {
			interrupted = true
			continue
		}
		switch {
		case perr != nil && isFTSMissing(perr):
			return nil, "", false, errFTSUnavailable
		case perr != nil:
			reason = "索引のファイルが壊れていたため"
			slog.Warn("検索の索引を作り直します", "reason", reason, "error", perr)
		case ver != indexSchemaVersion:
			reason = "アプリの更新で索引の形が変わったため"
		case state != stateReady:
			reason = "索引のファイルが壊れていたため"
		default:
			opened, oerr := openIndexFile(ctx, f.path, gen)
			if oerr == nil {
				if qerr := opened.quickCheck(ctx); qerr != nil {
					opened.retire(false)
					oerr = qerr
				}
			}
			if oerr != nil {
				if isFTSMissing(oerr) {
					return nil, "", false, errFTSUnavailable
				}
				reason = "索引のファイルが壊れていたため"
				slog.Warn("検索の索引を作り直します", "reason", reason, "error", oerr)
			} else {
				ix = opened
			}
		}
		break
	}
	keep := map[string]bool{}
	if ix != nil {
		keep[filepath.Base(ix.path)] = true
	}
	cleanupIndexDir(dir, keep)
	return ix, reason, interrupted, nil
}

// cleanupIndexDir は、置き場の索引のファイルのうち、keep に無いもの（前の形・作りかけ・古い世代）を消す。
// 開いているファイル（使っている・作っている・使い終わるのを待っている索引）は keep に入れて渡す。
func cleanupIndexDir(dir string, keep map[string]bool) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		m := indexFamilyRE.FindStringSubmatch(e.Name())
		if m == nil || e.IsDir() || keep[m[1]] {
			continue
		}
		if err := os.Remove(filepath.Join(dir, e.Name())); err != nil && !errors.Is(err, os.ErrNotExist) {
			slog.Warn("使わない検索の索引のファイルを消せませんでした（次の起動で消します）", "file", e.Name(), "error", err)
		}
	}
}

func isFTSMissing(err error) bool {
	msg := err.Error()
	return strings.Contains(msg, "no such module: fts5") || strings.Contains(msg, "no such tokenizer")
}

// isCorrupt は、索引のファイルが壊れていることを表す誤りか。
func isCorrupt(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "malformed") || strings.Contains(msg, "not a database") || strings.Contains(msg, "corrupt")
}

// ProbeFTS は、この SQLite で FTS5 と trigram の tokenizer（と 2 文字の索引の形）を使えるかを確かめる（起動と試験で使う）。
func ProbeFTS(ctx context.Context) error {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	db.SetMaxOpenConns(1)
	for _, stmt := range indexSchema[len(indexSchema)-2:] {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			if isFTSMissing(err) {
				return errFTSUnavailable
			}
			return err
		}
	}
	return nil
}

// ---------------------------------------------------------------------------
// 索引に入れる値
// ---------------------------------------------------------------------------

// orderValue は、更新日時（RFC3339 の UTC・秒まで）を、並べるための整数（秒）にする。日付だけの値はその日の 0 時。
// 読めなければ 0（いちばん後ろ）。同じ値の記録は、元の ID の大きい順に並べる（前の「更新日時の文字の大きい順・ID の大きい順」と同じ並び）。
func orderValue(ts string) int64 {
	ts = strings.TrimSpace(ts)
	for _, layout := range []string{time.RFC3339, timeutil.DateLayout, "2006-01-02 15:04:05"} {
		if t, err := time.Parse(layout, ts); err == nil {
			return t.Unix()
		}
	}
	return 0
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

func ptrVal(p *int64) any {
	if p == nil {
		return "-"
	}
	return *p
}

// docSig は、索引に入れる内容の印（同じなら書き直さない）。索引に入る値（種類の版・並び・絞り込みの値・探す文）だけから作る。
func docSig(k *Kind, d *Doc, ord int64, number, text string) int64 {
	h := sha256.New()
	ver := 0
	if k != nil {
		ver = k.Version
	}
	fmt.Fprintf(h, "%d|%d|%s|%v|%v|%v|%s|%s|%v|%t|%t|", ver, ord, number, ptrVal(d.DeptID), ptrVal(d.StaffID), ptrVal(d.CreatorID),
		d.Date, d.Status, ptrVal(d.Amount), d.HasAttach, d.Deleted)
	h.Write([]byte(text))
	return int64(binary.BigEndian.Uint64(h.Sum(nil)[:8]))
}

// prepared は、索引に入れる 1 件（前もって作る値）。
type prepared struct {
	d      *Doc
	kind   int64
	ord    int64
	number string
	sig    int64
	text   string // 3 文字以上の語の索引に入れる文（そろえた項目を改行でつないだもの）
	bi     string // 2 文字の語の索引に入れる並び（作り直しのときだけ前もって作る）
}

// prepare は、1 件を索引に入れる値にする。索引に入れない記録（Skip）・登録の無い種類は ok が false。
func (ix *indexDB) prepare(d *Doc, withBigram bool) (p prepared, ok bool) {
	kid, known := ix.kindID(d.Kind)
	if !known || d.Skip {
		return prepared{d: d, kind: kid}, false
	}
	p = prepared{d: d, kind: kid, ord: orderValue(d.UpdatedAt), number: Fold(d.Number), text: d.foldedBody()}
	p.sig = docSig(kindByName(d.Kind), d, p.ord, p.number, p.text)
	if withBigram {
		p.bi = bigramText(p.text)
	}
	return p, true
}

// ---------------------------------------------------------------------------
// 1 件ずつの書き込み（使っている索引への変更の反映・作った索引の追いつき）
// ---------------------------------------------------------------------------

type docWriter struct {
	ix                                           *indexDB
	sel, ins, upd, del, fIns, f2Ins, fDel, f2Del *sql.Stmt
}

func newDocWriter(ctx context.Context, tx *sql.Tx, ix *indexDB) (*docWriter, error) {
	w := &docWriter{ix: ix}
	for _, p := range []struct {
		dst **sql.Stmt
		sql string
	}{
		{&w.sel, `SELECT id, sig FROM doc WHERE kind_id = ? AND rec_id = ?`},
		{&w.ins, `INSERT INTO doc (kind_id, rec_id, ord, number, dept_id, staff_id, creator_id, date, status, amount, has_attach, deleted, sig)
            VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`},
		{&w.upd, `UPDATE doc SET ord = ?, number = ?, dept_id = ?, staff_id = ?, creator_id = ?, date = ?, status = ?, amount = ?,
            has_attach = ?, deleted = ?, sig = ? WHERE id = ?`},
		{&w.del, `DELETE FROM doc WHERE id = ?`},
		{&w.fIns, `INSERT OR REPLACE INTO fts (rowid, t) VALUES (?, ?)`},
		{&w.f2Ins, `INSERT OR REPLACE INTO fts2 (rowid, t) VALUES (?, ?)`},
		{&w.fDel, `DELETE FROM fts WHERE rowid = ?`},
		{&w.f2Del, `DELETE FROM fts2 WHERE rowid = ?`},
	} {
		st, err := tx.PrepareContext(ctx, p.sql)
		if err != nil {
			w.close()
			return nil, err
		}
		*p.dst = st
	}
	return w, nil
}

func (w *docWriter) close() {
	for _, st := range []*sql.Stmt{w.sel, w.ins, w.upd, w.del, w.fIns, w.f2Ins, w.fDel, w.f2Del} {
		if st != nil {
			_ = st.Close()
		}
	}
}

// put は、1 件を索引に入れる（中身が同じなら何もしない。索引に入れない記録は消す）。
func (w *docWriter) put(ctx context.Context, d *Doc) error {
	p, ok := w.ix.prepare(d, false)
	if !ok {
		if d.Skip {
			return w.remove(ctx, d.Kind, d.ID)
		}
		return nil
	}
	var id, old int64
	err := w.sel.QueryRowContext(ctx, p.kind, d.ID).Scan(&id, &old)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		res, err := w.ins.ExecContext(ctx, p.kind, d.ID, p.ord, p.number, d.DeptID, d.StaffID, d.CreatorID, d.Date, d.Status, d.Amount,
			b2i(d.HasAttach), b2i(d.Deleted), p.sig)
		if err != nil {
			return err
		}
		if id, err = res.LastInsertId(); err != nil {
			return err
		}
	case err != nil:
		return err
	case old == p.sig:
		return nil
	default:
		if _, err := w.upd.ExecContext(ctx, p.ord, p.number, d.DeptID, d.StaffID, d.CreatorID, d.Date, d.Status, d.Amount,
			b2i(d.HasAttach), b2i(d.Deleted), p.sig, id); err != nil {
			return err
		}
	}
	if _, err := w.fIns.ExecContext(ctx, id, p.text); err != nil {
		return err
	}
	_, err = w.f2Ins.ExecContext(ctx, id, bigramText(p.text))
	return err
}

// remove は、1 件を索引から消す（無ければ何もしない）。
func (w *docWriter) remove(ctx context.Context, kind string, recID int64) error {
	kid, ok := w.ix.kindID(kind)
	if !ok {
		return nil
	}
	var id, sig int64
	err := w.sel.QueryRowContext(ctx, kid, recID).Scan(&id, &sig)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if _, err := w.fDel.ExecContext(ctx, id); err != nil {
		return err
	}
	if _, err := w.f2Del.ExecContext(ctx, id); err != nil {
		return err
	}
	_, err = w.del.ExecContext(ctx, id)
	return err
}

// bulkWrite は、作っている索引（空のファイルに、種類ごとに 1 回ずつ入れる）へ、前もって作った値をまとめて入れる（1 つの取引）。
func (ix *indexDB) bulkWrite(ctx context.Context, docs []prepared) error {
	tx, err := ix.w.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	ins, err := tx.PrepareContext(ctx, `INSERT INTO doc (kind_id, rec_id, ord, number, dept_id, staff_id, creator_id, date, status, amount,
        has_attach, deleted, sig) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`)
	if err != nil {
		return err
	}
	defer func() { _ = ins.Close() }()
	fIns, err := tx.PrepareContext(ctx, `INSERT INTO fts (rowid, t) VALUES (?, ?)`)
	if err != nil {
		return err
	}
	defer func() { _ = fIns.Close() }()
	f2Ins, err := tx.PrepareContext(ctx, `INSERT INTO fts2 (rowid, t) VALUES (?, ?)`)
	if err != nil {
		return err
	}
	defer func() { _ = f2Ins.Close() }()
	for _, p := range docs {
		d := p.d
		res, err := ins.ExecContext(ctx, p.kind, d.ID, p.ord, p.number, d.DeptID, d.StaffID, d.CreatorID, d.Date, d.Status, d.Amount,
			b2i(d.HasAttach), b2i(d.Deleted), p.sig)
		if err != nil {
			return err
		}
		id, err := res.LastInsertId()
		if err != nil {
			return err
		}
		if _, err := fIns.ExecContext(ctx, id, p.text); err != nil {
			return err
		}
		if _, err := f2Ins.ExecContext(ctx, id, p.bi); err != nil {
			return err
		}
	}
	return tx.Commit()
}
