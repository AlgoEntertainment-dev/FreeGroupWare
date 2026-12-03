package datalocation

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"gyomu/app/internal/store"
)

// MoveRequest は、保存場所の移動の予約（move-pending.json）。管理者が画面で確かめてから予約し、次の起動で移す。
type MoveRequest struct {
	To          string `json:"to"`
	From        string `json:"from"`
	RequestedBy string `json:"requested_by"`
	RequestedAt string `json:"requested_at"`
}

// MoveResult は、移動の結果（起動のあとのお知らせ・操作履歴と、画面に出す最後の結果）。
type MoveResult struct {
	OK          bool     `json:"ok"`
	From        string   `json:"from"`
	To          string   `json:"to"`
	Message     string   `json:"message"`
	Files       int      `json:"files"`
	Bytes       int64    `json:"bytes"`
	Tables      int      `json:"tables"`
	Rows        int64    `json:"rows"`
	Steps       []string `json:"steps"`
	RequestedBy string   `json:"requested_by"`
	FinishedAt  string   `json:"finished_at"`
}

// RequestMove は、次の起動で保存場所を移す予約をする。
func (s Store) RequestMove(req MoveRequest) error {
	req.RequestedAt = s.ts()
	req.To = filepath.Clean(strings.TrimSpace(req.To))
	return writeJSONAtomic(filepath.Join(s.ControlDir, movePending), req)
}

// PendingMove は予約を読む（無ければ nil）。
func (s Store) PendingMove() (*MoveRequest, error) {
	var r MoveRequest
	ok, err := readJSON(filepath.Join(s.ControlDir, movePending), &r)
	if err != nil || !ok {
		return nil, err
	}
	return &r, nil
}

// CancelMove は予約を取り消す。
func (s Store) CancelMove() error {
	err := os.Remove(filepath.Join(s.ControlDir, movePending))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

func (s Store) saveResult(r MoveResult) {
	r.FinishedAt = s.ts()
	_ = writeJSONAtomic(filepath.Join(s.ControlDir, moveResult), r)
	_ = writeJSONAtomic(filepath.Join(s.ControlDir, moveLast), r)
}

// TakeMoveResult は、まだ知らせていない移動の結果を読んで消す（起動のあと、お知らせと操作履歴に残すため）。
func (s Store) TakeMoveResult() (*MoveResult, error) {
	var r MoveResult
	p := filepath.Join(s.ControlDir, moveResult)
	ok, err := readJSON(p, &r)
	if err != nil || !ok {
		return nil, err
	}
	_ = os.Remove(p)
	return &r, nil
}

// LastMoveResult は、最後の移動の結果（画面に出す。無ければ nil）。
func (s Store) LastMoveResult() (*MoveResult, error) {
	var r MoveResult
	ok, err := readJSON(filepath.Join(s.ControlDir, moveLast), &r)
	if err != nil || !ok {
		return nil, err
	}
	return &r, nil
}

// MoveOptions は移動の指定。
type MoveOptions struct {
	System System
	// Extra は、置き場のいちばん上にある、DB のほかに移すファイル（採番の控えなど。無ければ飛ばす）
	Extra []string
}

// Moved は、移したあと、新しい置き場での起動の確かめ（DB を開く・整合性・マイグレーション）が済むまで持つもの。
type Moved struct {
	From, To Location
	Result   MoveResult
	prev     Pointer
	store    Store
}

// Rollback は、新しい置き場で起動できなかったとき、記録を元の置き場に戻す（元の置き場には触っていない）。
func (m *Moved) Rollback(reason string) error {
	m.Result.OK = false
	m.Result.Message = "新しい保存場所で起動できなかったため、元の保存場所に戻しました: " + reason
	m.Result.Steps = append(m.Result.Steps, "7. 元の保存場所に戻しました（元のデータには触っていません）")
	if err := m.store.writePointer(m.prev); err != nil {
		return fmt.Errorf("元の保存場所に戻す記録を書けません: %w", err)
	}
	m.store.saveResult(m.Result)
	return nil
}

// Finish は、新しい置き場で起動できたあと（6. 起動の確かめ）に呼ぶ。元の置き場の目印に「移した」と書き、結果を残す。
// 元の置き場のデータは消さない（確かめたあとで、管理者が消せる）。
func (m *Moved) Finish() {
	m.Result.Steps = append(m.Result.Steps, "6. 新しい保存場所で起動できることを確かめました")
	if old, err := readMarker(m.From.Root); err == nil && old != nil {
		old.MovedTo = m.To.Root
		_ = writeMarker(m.From.Root, *old)
	}
	note := "この業務データは " + m.To.Root + " へ移しました（" + m.store.ts() + "）。\r\n" +
		"新しい保存場所で動いていることを確かめたあとで、ここのデータは消せます。消す前にバックアップを確かめてください。\r\n"
	_ = os.WriteFile(filepath.Join(m.From.Root, "MOVED_TO.txt"), append([]byte("\xEF\xBB\xBF"), []byte(note)...), 0o600)
	m.store.saveResult(m.Result)
}

// copyHook は、試験で写しの途中の失敗を起こすためのもの（普段は nil）。
var copyHook func(rel string) error

// PerformMove は、予約した移動を行う（アプリの起動の途中、DB を開く前に呼ぶ。予約は 1 回だけ試す）。
// 確かめる → 写す（DB は一貫した写し）→ 件数と SHA-256 で確かめる → 新しい置き場に目印を置き、開けるか確かめる → 記録を切り替える。
// 成功したら *Moved を返す（新しい置き場で起動できたら Finish、できなければ Rollback を呼ぶ）。
// 失敗したら、記録を変えず（元の置き場のまま）、写したものを片付けて、理由を結果に残す。
func (s Store) PerformMove(ctx context.Context, cur Location, req MoveRequest, opt MoveOptions) (*Moved, MoveResult) {
	_ = s.CancelMove()
	to := filepath.Clean(strings.TrimSpace(req.To))
	res := MoveResult{From: cur.Root, To: to, RequestedBy: req.RequestedBy}
	step := func(format string, a ...any) { res.Steps = append(res.Steps, fmt.Sprintf(format, a...)) }
	existed, touched := false, false
	cleanup := func() {
		if !touched {
			return
		}
		if !existed {
			_ = os.RemoveAll(to)
			return
		}
		// もともと空のフォルダだった（Check で確かめた）: 中に作ったものだけを消す
		if entries, err := os.ReadDir(to); err == nil {
			for _, e := range entries {
				_ = os.RemoveAll(filepath.Join(to, e.Name()))
			}
		}
	}
	fail := func(msg string) (*Moved, MoveResult) {
		cleanup()
		res.OK = false
		res.Message = msg + "。元の保存場所のまま使います（元のデータには触っていません）。"
		step("×. 途中でやめ、写したものを片付けました")
		s.saveResult(res)
		return nil, res
	}
	prev, err := s.ReadPointer()
	if err != nil || prev == nil {
		return fail("保存場所の記録を読めません")
	}

	var size int64
	for _, p := range []string{cur.Database, cur.Attachments, cur.SharedDocuments, cur.MailAttachments, cur.Backups} {
		size += treeSize(p)
	}
	chk := Check(to, Options{System: opt.System, NeedBytes: uint64(size) * 2, Current: cur.Root})
	if !chk.OK {
		return fail("新しい保存場所が使えません（" + strings.Join(chk.Problems(), "・") + "）")
	}
	step("1. 新しい保存場所を確かめました（%s・空き %s・必要 %s）", chk.FileSystem, humanBytes(chk.FreeBytes), humanBytes(chk.NeedBytes))
	step("2. アプリを止めた状態で移します（起動の途中・データベースを開く前）")

	if _, err := os.Stat(to); err == nil {
		existed = true
	}
	dst := PathsFor(to, LayoutV2, s.DBFile)
	touched = true
	for _, d := range []string{filepath.Dir(dst.Database), dst.Attachments, dst.SharedDocuments, dst.MailAttachments, dst.Backups} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return fail("新しい保存場所にフォルダを作れません: " + err.Error())
		}
	}

	// 3) データベース（一貫した写しを作り、表ごとの件数を比べる）
	src, err := store.Open(cur.Database)
	if err != nil {
		return fail("いまのデータベースを開けません: " + err.Error())
	}
	want, err := tableCounts(ctx, src.Read())
	if err != nil {
		_ = src.Close()
		return fail("いまのデータベースの件数を数えられません: " + err.Error())
	}
	_, err = src.CopyTo(ctx, dst.Database)
	_ = src.Close()
	if err != nil {
		return fail("データベースを写せません: " + err.Error())
	}
	got, err := tableCountsFile(ctx, dst.Database)
	if err != nil {
		return fail("写したデータベースの件数を数えられません: " + err.Error())
	}
	if diff := compareCounts(want, got); diff != "" {
		return fail("写したデータベースの件数が合いません（" + diff + "）")
	}
	res.Tables = len(want)
	for _, n := range want {
		res.Rows += n
	}
	step("3. データベースを写しました（表 %d・行 %d）", res.Tables, res.Rows)

	// 4) ファイル（1 件ずつ SHA-256 を比べ、最後に件数を比べる）
	for _, pair := range []struct{ label, from, to string }{
		{"添付ファイル", cur.Attachments, dst.Attachments},
		{"共有資料", cur.SharedDocuments, dst.SharedDocuments},
		{"社内メールの添付", cur.MailAttachments, dst.MailAttachments},
		{"バックアップ", cur.Backups, dst.Backups},
	} {
		n, b, err := copyTree(pair.from, pair.to)
		if err != nil {
			return fail(pair.label + "を写せません: " + err.Error())
		}
		res.Files += n
		res.Bytes += b
	}
	for _, name := range opt.Extra {
		from := filepath.Join(cur.Root, name)
		if _, err := os.Stat(from); err != nil {
			continue
		}
		b, err := copyVerified(from, filepath.Join(to, name), name)
		if err != nil {
			return fail(name + " を写せません: " + err.Error())
		}
		res.Files++
		res.Bytes += b
	}
	step("4. 件数と SHA-256 で確かめました（ファイル %d 件・%s）", res.Files, humanBytes(uint64(res.Bytes)))

	// 5) 目印を置き、新しい置き場で開けるかを確かめてから、記録を切り替える
	id := cur.ID
	if m, err := readMarker(cur.Root); err == nil && m != nil && m.ID != "" {
		id = m.ID
	}
	if err := writeMarker(to, Marker{ID: id, Product: s.Product, Layout: LayoutV2, CreatedAt: s.ts()}); err != nil {
		return fail("新しい保存場所に目印を置けません: " + err.Error())
	}
	db2, err := store.Open(dst.Database)
	if err != nil {
		return fail("写したデータベースを開けません: " + err.Error())
	}
	qerr := db2.QuickCheck(ctx)
	_ = db2.Close()
	if qerr != nil {
		return fail("写したデータベースの整合性の確かめで問題が見つかりました: " + qerr.Error())
	}
	if err := s.writePointer(Pointer{Root: to, Layout: LayoutV2, ID: id, DatabaseReady: true}); err != nil {
		return fail("保存場所の記録を切り替えられません: " + err.Error())
	}
	step("5. 接続先を新しい保存場所に切り替えました")
	res.OK = true
	res.Message = "業務データの保存場所を " + to + " へ移しました。元の保存場所のデータは残しています（確かめたあとで消せます）。"
	return &Moved{From: cur, To: Location{Paths: dst, Layout: LayoutV2, ID: id}, Result: res, prev: *prev, store: s}, res
}

// treeSize は、ファイルかフォルダの大きさ（無ければ 0）。
func treeSize(p string) int64 {
	var n int64
	_ = filepath.WalkDir(p, func(_ string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			if info, err := d.Info(); err == nil {
				n += info.Size()
			}
		}
		return nil
	})
	return n
}

// copyTree は、src の中を dst へ写す（受け取りの途中の一時ファイル .incoming は写さない）。1 件ずつ SHA-256 を比べ、最後に件数を比べる。
func copyTree(src, dst string) (int, int64, error) {
	if _, err := os.Stat(src); errors.Is(err, os.ErrNotExist) {
		return 0, 0, nil
	}
	count, total := 0, int64(0)
	err := filepath.WalkDir(src, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == ".incoming" && rel != "." {
				return filepath.SkipDir
			}
			return os.MkdirAll(filepath.Join(dst, rel), 0o700)
		}
		n, err := copyVerified(p, filepath.Join(dst, rel), filepath.ToSlash(rel))
		if err != nil {
			return err
		}
		count++
		total += n
		return nil
	})
	if err != nil {
		return count, total, err
	}
	copied := 0
	_ = filepath.WalkDir(dst, func(_ string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			copied++
		}
		return nil
	})
	if copied != count {
		return count, total, fmt.Errorf("写したファイルの数が合いません（元 %d 件・写し %d 件）", count, copied)
	}
	return count, total, nil
}

// copyVerified は、1 つのファイルを写し、写したものを読み直して SHA-256 を比べる（上書きしない）。
func copyVerified(src, dst, rel string) (int64, error) {
	if copyHook != nil {
		if err := copyHook(rel); err != nil {
			return 0, err
		}
	}
	in, err := os.Open(src)
	if err != nil {
		return 0, err
	}
	defer func() { _ = in.Close() }()
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return 0, err
	}
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return 0, err
	}
	h := sha256.New()
	n, werr := io.Copy(io.MultiWriter(out, h), in)
	serr := out.Sync()
	cerr := out.Close()
	if werr != nil || serr != nil || cerr != nil {
		return n, fmt.Errorf("%s: %w", rel, errors.Join(werr, serr, cerr))
	}
	want := hex.EncodeToString(h.Sum(nil))
	got, err := hashFile(dst)
	if err != nil {
		return n, err
	}
	if got != want {
		return n, fmt.Errorf("%s: 写したファイルの SHA-256 が合いません", rel)
	}
	return n, nil
}

func hashFile(p string) (string, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func quoteIdent(s string) string { return `"` + strings.ReplaceAll(s, `"`, `""`) + `"` }

// tableCounts は、表ごとの行の数を数える。
func tableCounts(ctx context.Context, q *sql.DB) (map[string]int64, error) {
	rows, err := q.QueryContext(ctx, `SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%' ORDER BY name`)
	if err != nil {
		return nil, err
	}
	var names []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			_ = rows.Close()
			return nil, err
		}
		names = append(names, n)
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	out := make(map[string]int64, len(names))
	for _, n := range names {
		var c int64
		if err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM `+quoteIdent(n)).Scan(&c); err != nil {
			return nil, err
		}
		out[n] = c
	}
	return out, nil
}

// tableCountsFile は、DB のファイルを読むだけで開いて、表ごとの行の数を数える。
func tableCountsFile(ctx context.Context, path string) (map[string]int64, error) {
	db, err := sql.Open("sqlite", "file:"+path+"?mode=ro&immutable=1")
	if err != nil {
		return nil, err
	}
	defer func() { _ = db.Close() }()
	return tableCounts(ctx, db)
}

func compareCounts(want, got map[string]int64) string {
	var diffs []string
	for name, n := range want {
		if g, ok := got[name]; !ok || g != n {
			diffs = append(diffs, fmt.Sprintf("%s: 元 %d 行・写し %d 行", name, n, g))
		}
	}
	for name := range got {
		if _, ok := want[name]; !ok {
			diffs = append(diffs, name+": 写しにだけあります")
		}
	}
	sort.Strings(diffs)
	return strings.Join(diffs, "、")
}
