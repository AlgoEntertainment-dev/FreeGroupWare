package numbering

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"sync"
	"sync/atomic"

	"gyomu/app/internal/store"
	"gyomu/app/internal/timeutil"
)

// Watermark は「これまでに発行した番号の最大値」を DB の外に控える。
//
// # なぜ DB の外か
//
// バックアップから復元すると DB 全体が過去の状態へ戻り、採番カウンターも戻る。
// そのまま使うと、バックアップ後に発行して取引先へ渡した見積書・請求書と
// **同じ番号を再発行**してしまう。UNIQUE 制約は「DB に残っている番号」しか
// 見ないため、この事故は防げない。
//
// 控えをデータフォルダ直下のファイルに置き、バックアップにも復元にも含めない。
// 復元しても控えは戻らないため、発行済みの最大番号が失われない。
//
// # 通常のロールバックとの違い
//
// 控えへの記録はトランザクションが **確定したあと** に行う（store.OnCommit）。
// 業務の登録が失敗して巻き戻った採番は、番号を消費しない（番号が飛ばない）。
// 一方、確定済みの採番は、あとで DB ごと過去へ戻されても控えに残る。
type Watermark struct {
	mu   sync.Mutex
	path string
	data map[string]map[string]int64 // code → period → 発行済みの最大連番
}

type watermarkFile struct {
	Version   int                         `json:"version"`
	UpdatedAt string                      `json:"updated_at"`
	Note      string                      `json:"note"`
	Issued    map[string]map[string]int64 `json:"issued"`
}

// DefaultWatermarkPath は控えファイルの既定の場所を返す。
//
// データフォルダ直下（DB と同じ data フォルダではない）に置く。
// 復元は data フォルダ内の DB と添付を差し替えるため、それと別の場所にする。
func DefaultWatermarkPath(dataDir string) string {
	return filepath.Join(dataDir, "numbering-issued.json")
}

// NewEmptyWatermark は空の控えを作る（ファイルは最初の記録時に作られる）。
func NewEmptyWatermark(path string) *Watermark {
	return &Watermark{path: path, data: map[string]map[string]int64{}}
}

// OpenWatermark は控えファイルを読み込む。ファイルが無ければ空で始める。
func OpenWatermark(path string) (*Watermark, error) {
	w := NewEmptyWatermark(path)
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return w, nil
	}
	if err != nil {
		return nil, fmt.Errorf("採番の控えを読み込めません: %w", err)
	}
	var f watermarkFile
	if err := json.Unmarshal(raw, &f); err != nil {
		return nil, fmt.Errorf("採番の控えの形式が正しくありません: %w", err)
	}
	for code, periods := range f.Issued {
		for period, seq := range periods {
			w.set(code, period, seq)
		}
	}
	return w, nil
}

// Max はその期で発行済みの最大連番を返す（無ければ 0）。nil でも安全に呼べる。
func (w *Watermark) Max(code, period string) int64 {
	if w == nil {
		return 0
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.data[code][period]
}

// Record は発行した連番を記録する。控えは増える方向にしか変わらない。
func (w *Watermark) Record(code, period string, seq int64) error {
	if w == nil {
		return nil
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.setLocked(code, period, seq) {
		return nil
	}
	return w.saveLocked()
}

// Merge は別の記録（DB から拾ったものなど）を取り込む。変わったら保存する。
func (w *Watermark) Merge(src map[string]map[string]int64) (bool, error) {
	if w == nil {
		return false, nil
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	changed := false
	for code, periods := range src {
		for period, seq := range periods {
			if w.setLocked(code, period, seq) {
				changed = true
			}
		}
	}
	if !changed {
		return false, nil
	}
	return true, w.saveLocked()
}

// Snapshot は現在の記録の写しを返す。
func (w *Watermark) Snapshot() map[string]map[string]int64 {
	out := map[string]map[string]int64{}
	if w == nil {
		return out
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	for code, periods := range w.data {
		out[code] = map[string]int64{}
		for p, s := range periods {
			out[code][p] = s
		}
	}
	return out
}

func (w *Watermark) set(code, period string, seq int64) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.setLocked(code, period, seq)
}

func (w *Watermark) setLocked(code, period string, seq int64) bool {
	if seq <= 0 {
		return false
	}
	if w.data[code] == nil {
		w.data[code] = map[string]int64{}
	}
	if w.data[code][period] >= seq {
		return false
	}
	w.data[code][period] = seq
	return true
}

// saveLocked は控えを書き出す。途中で止まっても壊れないよう、一時ファイル経由で置き換える。
func (w *Watermark) saveLocked() error {
	if w.path == "" {
		return nil
	}
	f := watermarkFile{
		Version:   1,
		UpdatedAt: timeutil.NowString(),
		Note: "発行済みの伝票番号の控えです。バックアップから復元しても番号を再利用しないために使います。" +
			"削除や編集をしないでください。",
		Issued: w.data,
	}
	raw, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(w.path), 0o700); err != nil {
		return err
	}
	tmp := w.path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, w.path)
}

// ---------------------------------------------------------------------------
// 有効な控え
// ---------------------------------------------------------------------------

var active atomic.Pointer[Watermark]

// UseWatermark は採番に使う控えを設定する。起動時に 1 回呼ぶ。
// 設定しない場合（テストなど）は DB のカウンターだけで採番する。
func UseWatermark(w *Watermark) { active.Store(w) }

func activeWatermark() *Watermark { return active.Load() }

// ---------------------------------------------------------------------------
// 業務データからの拾い直し
// ---------------------------------------------------------------------------

// NumberedColumn は「採番した番号を保存している列」。
type NumberedColumn struct {
	Code   string
	Table  string
	Column string
}

var (
	numberedMu      sync.Mutex
	numberedColumns []NumberedColumn
	identRE         = regexp.MustCompile(`^[a-z_][a-z0-9_]*$`)
)

// RegisterNumberedColumn は番号を保存している列を登録する。
// 各業務モジュールの初期化から呼ぶ。復元時に発行済みの番号を拾い直すために使う。
func RegisterNumberedColumn(code, table, column string) {
	if !identRE.MatchString(table) || !identRE.MatchString(column) {
		panic("numbering: 不正なテーブル名・列名です: " + table + "." + column)
	}
	numberedMu.Lock()
	defer numberedMu.Unlock()
	numberedColumns = append(numberedColumns, NumberedColumn{Code: code, Table: table, Column: column})
}

func registeredColumns() []NumberedColumn {
	numberedMu.Lock()
	defer numberedMu.Unlock()
	return append([]NumberedColumn{}, numberedColumns...)
}

// collectIssued は DB から「発行済みの最大連番」を集める。
//
// 採番カウンターだけでなく、業務データに実際に入っている番号も読む。
// 古い版のアプリで発行された番号や、カウンターと食い違った状態にも耐えるため。
func collectIssued(ctx context.Context, q store.Queryer) (map[string]map[string]int64, error) {
	out := map[string]map[string]int64{}
	put := func(code, period string, seq int64) {
		if seq <= 0 {
			return
		}
		if out[code] == nil {
			out[code] = map[string]int64{}
		}
		if out[code][period] < seq {
			out[code][period] = seq
		}
	}

	rules := map[string]Rule{}
	rows, err := q.QueryContext(ctx, `
        SELECT code, name, prefix, digits, reset_period, current_period, next_seq, version
        FROM numbering_rule`)
	if err != nil {
		return nil, fmt.Errorf("採番規則を読めません: %w", err)
	}
	for rows.Next() {
		var r Rule
		if err := rows.Scan(&r.Code, &r.Name, &r.Prefix, &r.Digits, &r.ResetPeriod,
			&r.CurrentPeriod, &r.NextSeq, &r.Version); err != nil {
			_ = rows.Close()
			return nil, err
		}
		rules[r.Code] = r
		put(r.Code, r.CurrentPeriod, r.NextSeq-1)
	}
	_ = rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	if tableExists(ctx, q, "numbering_counter") {
		crow, err := q.QueryContext(ctx, `SELECT code, period, next_seq FROM numbering_counter`)
		if err != nil {
			return nil, err
		}
		for crow.Next() {
			var code, period string
			var next int64
			if err := crow.Scan(&code, &period, &next); err != nil {
				_ = crow.Close()
				return nil, err
			}
			put(code, period, next-1)
		}
		_ = crow.Close()
		if err := crow.Err(); err != nil {
			return nil, err
		}
	}

	for _, nc := range registeredColumns() {
		r, ok := rules[nc.Code]
		if !ok || !tableExists(ctx, q, nc.Table) {
			continue
		}
		// 表名・列名は登録時に検証済みの固定値（外部入力ではない）
		vrows, err := q.QueryContext(ctx,
			`SELECT `+nc.Column+` FROM `+nc.Table+` WHERE `+nc.Column+` IS NOT NULL AND `+nc.Column+` <> ''`)
		if err != nil {
			return nil, fmt.Errorf("%s.%s を読めません: %w", nc.Table, nc.Column, err)
		}
		for vrows.Next() {
			var no string
			if err := vrows.Scan(&no); err != nil {
				_ = vrows.Close()
				return nil, err
			}
			if period, seq, ok := ParseNumber(r, no); ok {
				put(nc.Code, period, seq)
			}
		}
		_ = vrows.Close()
		if err := vrows.Err(); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func tableExists(ctx context.Context, q store.Queryer, name string) bool {
	var n int
	if err := q.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = ?`, name).Scan(&n); err != nil {
		return false
	}
	return n > 0
}

// CaptureFromDatabase は DB ファイルを開いて発行済みの最大連番を集める。
//
// 復元でファイルを差し替える **前** に、差し替えられる側（現在の DB）から読むために使う。
// 現在の DB が壊れていて読めない場合はエラーを返す（控えファイルの記録で保護する）。
func CaptureFromDatabase(ctx context.Context, dbPath string) (map[string]map[string]int64, error) {
	if _, err := os.Stat(dbPath); err != nil {
		return nil, fmt.Errorf("データベースが見つかりません: %w", err)
	}
	db, err := store.Open(dbPath)
	if err != nil {
		return nil, err
	}
	defer func() { _ = db.Close() }()
	return collectIssued(ctx, db.Read())
}

// Adjustment は Reconcile で進めたカウンター。
type Adjustment struct {
	Code   string `json:"code"`
	Period string `json:"period"`
	From   int64  `json:"from"`
	To     int64  `json:"to"`
}

// Reconcile は DB のカウンターと控えを突き合わせる。
//
//   - DB に入っている番号を控えへ取り込む（控えは増える方向にだけ変わる）
//   - 控えより遅れている DB のカウンターを進める（戻すことはない）
//
// 起動時に毎回呼ぶ。復元の直後は、ここで「復元前に発行した番号」の
// 再利用が防がれる。進めたカウンターを返す。
func Reconcile(ctx context.Context, db *store.DB, w *Watermark) ([]Adjustment, error) {
	if w == nil {
		return nil, nil
	}
	issued, err := collectIssued(ctx, db.Read())
	if err != nil {
		return nil, err
	}
	if _, err := w.Merge(issued); err != nil {
		return nil, fmt.Errorf("採番の控えを更新できません: %w", err)
	}

	snap := w.Snapshot()
	codes := make([]string, 0, len(snap))
	for c := range snap {
		codes = append(codes, c)
	}
	sort.Strings(codes)

	var adjustments []Adjustment
	err = db.Tx(ctx, func(tx *sql.Tx) error {
		for _, code := range codes {
			var exists int
			if err := tx.QueryRowContext(ctx,
				`SELECT COUNT(*) FROM numbering_rule WHERE code = ?`, code).Scan(&exists); err != nil {
				return err
			}
			if exists == 0 {
				continue // 規則が無い番号（将来のモジュールなど）は触らない
			}
			periods := make([]string, 0, len(snap[code]))
			for p := range snap[code] {
				periods = append(periods, p)
			}
			sort.Strings(periods)

			for _, period := range periods {
				want := snap[code][period] + 1
				cur, version, found, err := readCounter(ctx, tx, code, period)
				if err != nil {
					return err
				}
				if found && cur >= want {
					continue
				}
				now := timeutil.NowString()
				if found {
					if _, err := tx.ExecContext(ctx, `
                        UPDATE numbering_counter SET next_seq = ?, updated_at = ?, version = version + 1
                        WHERE code = ? AND period = ? AND version = ?`,
						want, now, code, period, version); err != nil {
						return err
					}
				} else if _, err := tx.ExecContext(ctx, `
                    INSERT INTO numbering_counter (code, period, next_seq, updated_at) VALUES (?, ?, ?, ?)`,
					code, period, want, now); err != nil {
					return err
				}
				from := cur
				if !found {
					from = 1
				}
				adjustments = append(adjustments, Adjustment{Code: code, Period: period, From: from, To: want})
			}
		}
		return nil
	})
	return adjustments, err
}
