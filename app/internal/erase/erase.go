// Package erase は、「会社のデータの全消去」を担う（親機の PC を手放す・使うのをやめるとき）。
//
// 流れ
//  1. 計画（MakePlan）: 保存場所の記録と目印で確かめた業務データの場所の中の、決まった名前のもの（DB・添付・共有資料・
//     社内メールの添付・検索の索引・隔離・一時・更新のファイル・社内 LAN の HTTPS の鍵 など）だけを、大きさつきで並べる。
//     バックアップの世代は既定では消さない（場所を出す）。知らないファイルも消さない
//  2. 予約（Schedule）: 手順の記録（erase-journal.json）を、業務データの場所の外（記録の置き場 %ProgramData%\Gyomu）に書く。
//     アプリは予約のあいだ、ほかの操作を断る（サーバーの側）
//  3. 実行（Execute）: 次の起動で、DB を開く前に、記録のとおり 1 つずつ消す（リンク・ジャンクションはたどらない）。
//     1 つ消すたびに記録を書き直し、途中で止まっても、次の起動で続きから消す
//  4. 仕上げ: 目印と保存場所の記録を消し（次の起動は、はじめての起動の画面）、結果（erase-result.json）を記録の置き場に書く
//
// 置いたファイルの記録と使用量（stored_file・storage_usage）は DB の中にあるため、DB と一緒に消える。
//
// 消してよい場所の決まり（safety.go）: 絶対の場所・きれいな形・ドライブの直下でない・Windows・Program Files・ProgramData そのもの・
// 利用者のフォルダの直下・インストール先でない・目印（識別子と製品）が合う・リンクでない。消すのは決まった名前だけ。
package erase

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"gyomu/app/internal/datalocation"
)

const (
	journalFile = "erase-journal.json"
	resultFile  = "erase-result.json"
	markerFile  = "data-location.json"

	// StateScheduled は、予約したがまだ消し始めていない（取りやめられる）。StateErasing は、消している途中（続きから消す）。
	StateScheduled = "scheduled"
	StateErasing   = "erasing"
)

// Target は、消すもの（または残すもの）1 つ。
type Target struct {
	// Rel は、業務データの場所からの相対の名前（/ 区切り）
	Rel   string `json:"rel"`
	Label string `json:"label"`
	Dir   bool   `json:"dir"`
	Bytes int64  `json:"bytes"`
	Files int    `json:"files"`
	// Reason は、消せなかった理由（結果だけ）
	Reason string `json:"reason,omitempty"`
}

// Plan は、全消去の計画（消すもの・残すもの）。
type Plan struct {
	Root       string   `json:"root"`
	Layout     string   `json:"layout"`
	MarkerID   string   `json:"marker_id"`
	Targets    []Target `json:"targets"`
	TotalBytes int64    `json:"total_bytes"`
	TotalFiles int      `json:"total_files"`
	// Kept は、消さないもの（バックアップ・知らないファイル）
	Kept []Target `json:"kept"`
	// BackupDirs は、バックアップの保存先（既定では消さない。場所を出す）
	BackupDirs []string `json:"backup_dirs"`
	// Hash は、計画の印（消すものの名前の並び。確かめたものと同じ計画のときだけ予約する）
	Hash string `json:"hash"`
}

// Options は、計画を作るときの依存。
type Options struct {
	Store datalocation.Store
	Env   Env
	// BackupDirs は、画面で決めたバックアップの保存先など（表示だけ。消さない）
	BackupDirs []string
}

// Journal は、全消去の手順の記録（業務データの場所の外に置く）。
type Journal struct {
	Version  int      `json:"version"`
	State    string   `json:"state"`
	Root     string   `json:"root"`
	Layout   string   `json:"layout"`
	MarkerID string   `json:"marker_id"`
	Product  string   `json:"product"`
	PlanHash string   `json:"plan_hash"`
	Targets  []Target `json:"targets"`
	Done     []string `json:"done"`
	// Failed は、この起動で消せなかったもの（次の起動でもう一度試す）。Tries はその回数
	Failed map[string]string `json:"failed,omitempty"`
	Tries  map[string]int    `json:"tries,omitempty"`
	// Skipped は、消さずに残したもの（リンクになっている・決まった名前でない・何度試しても消せない）と理由
	Skipped map[string]string `json:"skipped,omitempty"`
	// LastError は、消し始める前に止めた理由（画面に出す。何も消していない）
	LastError   string   `json:"last_error,omitempty"`
	Kept        []Target `json:"kept"`
	BackupDirs  []string `json:"backup_dirs"`
	RequestedBy string   `json:"requested_by"`
	RequestedAt string   `json:"requested_at"`
	StartedAt   string   `json:"started_at,omitempty"`
	// MarkerRemoved は、目印と保存場所の記録を消し終えたこと
	MarkerRemoved bool `json:"marker_removed"`
}

// Result は、全消去の結果（はじめての起動の画面に出す）。
type Result struct {
	At     string   `json:"at"`
	Root   string   `json:"root"`
	Erased []Target `json:"erased"`
	// NotErased は、消せなかったもの（理由つき。手作業で消してもらう）
	NotErased  []Target `json:"not_erased"`
	Kept       []Target `json:"kept"`
	BackupDirs []string `json:"backup_dirs"`
	Message    string   `json:"message"`
	// Incomplete は、消し終えていないもの（消せなかったもの）があること。そのときは、画面に「全消去は完了していない」と出す
	// （すべて消したとは言わない）
	Incomplete bool `json:"incomplete"`
}

// ---------------------------------------------------------------------------
// 計画
// ---------------------------------------------------------------------------

// entry は、消してよい名前の決まり（exact は名前そのもの、prefix は名前の頭〔.work- など〕）。
type entry struct {
	rel    string
	prefix bool
	dir    bool
	label  string
}

// allowlist は、並び（v2・legacy）ごとの、消してよい名前（業務データの場所からの相対）。ここに無いものは消さない。
func allowlist(layout, dbFile string) []entry {
	common := []entry{
		{rel: "mail-attachments", dir: true, label: "社内メールの添付ファイル"},
		{rel: "mail-attachments.replaced-", prefix: true, dir: true, label: "社内メールの添付ファイル（復元の前に残したもの）"},
		{rel: "search", dir: true, label: "検索の索引"},
		{rel: "lan-https", dir: true, label: "社内 LAN の HTTPS の認証局と証明書"},
		{rel: "updates", dir: true, label: "アプリの更新のファイル"},
		{rel: "restore-pending", dir: true, label: "復元の準備の作業領域"},
		{rel: ".work-", prefix: true, dir: true, label: "バックアップの作業領域"},
		{rel: "numbering-issued.json", label: "伝票番号の使用の控え"},
		{rel: "backup-protection.json", label: "バックアップの暗号化の決めと鍵"},
		{rel: "backup-protection.json.broken-", prefix: true, label: "バックアップの暗号化の決め（壊れていたもの）"},
		{rel: "backup-filehash.json", label: "バックアップの、変わっていないファイルを読み直さないための控え"},
		{rel: "restore-journal.json", label: "復元の手順の記録"},
	}
	if layout == datalocation.LayoutLegacy {
		return append([]entry{
			{rel: "data/" + dbFile, label: "データベース"},
			{rel: "data/" + dbFile + "-wal", label: "データベース（書き込みの途中の記録）"},
			{rel: "data/" + dbFile + "-shm", label: "データベース（共有の記録）"},
			{rel: "data/" + dbFile + ".replaced-", prefix: true, label: "データベース（復元の前に残したもの）"},
			{rel: "data/" + dbFile + "-wal.replaced-", prefix: true, label: "データベース（復元の前に残したもの）"},
			{rel: "data/" + dbFile + "-shm.replaced-", prefix: true, label: "データベース（復元の前に残したもの）"},
			{rel: "data/pre-migrate", dir: true, label: "データベースの更新の前の写し"},
			{rel: "data/attachments", dir: true, label: "添付ファイル"},
			{rel: "data/attachments.replaced-", prefix: true, dir: true, label: "添付ファイル（復元の前に残したもの）"},
			{rel: "data/shared-documents", dir: true, label: "共有資料（すべての版）"},
			{rel: "data/shared-documents.replaced-", prefix: true, dir: true, label: "共有資料（復元の前に残したもの）"},
			{rel: "data/quarantine", dir: true, label: "受け取りの検査の隔離の場所"},
			{rel: "data/mail-attachments", dir: true, label: "社内メールの添付ファイル"},
			{rel: "data/search", dir: true, label: "検索の索引"},
		}, common...)
	}
	return append([]entry{
		{rel: "database", dir: true, label: "データベース（更新の前の写し・復元の前に残したものを含む）"},
		{rel: "attachments", dir: true, label: "添付ファイル"},
		{rel: "attachments.replaced-", prefix: true, dir: true, label: "添付ファイル（復元の前に残したもの）"},
		{rel: "shared-documents", dir: true, label: "共有資料（すべての版）"},
		{rel: "shared-documents.replaced-", prefix: true, dir: true, label: "共有資料（復元の前に残したもの）"},
		{rel: "quarantine", dir: true, label: "受け取りの検査の隔離の場所"},
	}, common...)
}

// matchEntry は、相対の名前が、消してよい名前の決まりに合うかを返す。
func matchEntry(list []entry, rel string, isDir bool) (entry, bool) {
	for _, e := range list {
		if e.dir != isDir {
			continue
		}
		if e.prefix {
			if strings.HasPrefix(rel, e.rel) && len(rel) > len(e.rel) && !strings.Contains(rel[len(e.rel):], "/") {
				return e, true
			}
			continue
		}
		if rel == e.rel {
			return e, true
		}
	}
	return entry{}, false
}

// Marker は、目印（data-location.json）の中身のうち、確かめに使うもの。
type Marker struct {
	ID      string `json:"id"`
	Product string `json:"product"`
	Layout  string `json:"layout"`
}

func readMarker(root string) (*Marker, error) {
	raw, err := os.ReadFile(filepath.Join(root, markerFile))
	if err != nil {
		return nil, err
	}
	var m Marker
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("目印（%s）を読めません: %w", markerFile, err)
	}
	return &m, nil
}

// verifyRoot は、業務データの場所が、記録と目印で確かめたこの製品の場所かを確かめる（消してよい場所の決まりも確かめる）。
func verifyRoot(root, layout string, o Options) (*Marker, error) {
	if err := CheckRoot(root, o.Env); err != nil {
		return nil, err
	}
	p, err := o.Store.ReadPointer()
	if err != nil {
		return nil, fmt.Errorf("保存場所の記録を読めません: %w", err)
	}
	if p == nil || !samePath(p.Root, root) || p.Layout != layout {
		return nil, errors.New("保存場所の記録が、この場所を指していません（曖昧な場所は消しません）")
	}
	m, err := readMarker(root)
	if err != nil {
		return nil, fmt.Errorf("業務データの場所の目印（%s）を読めません。この製品の場所と確かめられないため、消しません: %w", markerFile, err)
	}
	if m.ID == "" || m.ID != p.ID {
		return nil, errors.New("目印が保存場所の記録と合いません（別の場所の可能性があるため、消しません）")
	}
	if o.Store.Product != "" && m.Product != o.Store.Product {
		return nil, fmt.Errorf("目印の製品（%s）が、この製品ではありません（ほかの製品のデータは消しません）", m.Product)
	}
	return m, nil
}

// MakePlan は、業務データの場所（root・layout）の全消去の計画を作る（何も消さない）。
func MakePlan(root, layout string, o Options) (*Plan, error) {
	root = filepath.Clean(root)
	m, err := verifyRoot(root, layout, o)
	if err != nil {
		return nil, err
	}
	list := allowlist(layout, o.Store.DBFile)
	plan := &Plan{Root: root, Layout: layout, MarkerID: m.ID, Targets: []Target{}, Kept: []Target{}, BackupDirs: []string{}}
	scan := func(dir, prefix string) error {
		entries, err := os.ReadDir(dir)
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		for _, de := range entries {
			rel := prefix + de.Name()
			abs := filepath.Join(dir, de.Name())
			fi, err := os.Lstat(abs)
			if err != nil {
				return err
			}
			if isReparse(fi) {
				return fmt.Errorf("「%s」がリンク（ジャンクション・シンボリックリンク）になっているため、止めました（リンクの先は消しません）。", rel)
			}
			if rel == markerFile {
				continue
			}
			if layout == datalocation.LayoutLegacy && rel == "data" && fi.IsDir() {
				continue // 中を別に見る
			}
			if e, ok := matchEntry(list, rel, fi.IsDir()); ok {
				t := Target{Rel: rel, Label: e.label, Dir: fi.IsDir()}
				if t.Bytes, t.Files, err = measure(abs, fi); err != nil {
					return err
				}
				plan.Targets = append(plan.Targets, t)
				plan.TotalBytes += t.Bytes
				plan.TotalFiles += t.Files
				continue
			}
			label := "知らないファイル・フォルダ（消しません）"
			switch rel {
			case "backups":
				label = "バックアップの世代（既定では消しません）"
				plan.BackupDirs = append(plan.BackupDirs, abs)
			case "logs":
				label = "動作の記録（ログ。消しません）"
			case "config":
				label = "設定ファイル（消しません）"
			case "storage.json", "data-location.txt":
				label = "保存場所の記録（消し終えたら片付けます）"
			case journalFile, resultFile:
				label = "全消去の手順の記録・結果"
			}
			plan.Kept = append(plan.Kept, Target{Rel: rel, Label: label, Dir: fi.IsDir()})
		}
		return nil
	}
	if err := scan(root, ""); err != nil {
		return nil, err
	}
	if layout == datalocation.LayoutLegacy {
		if err := scan(filepath.Join(root, "data"), "data/"); err != nil {
			return nil, err
		}
	}
	for _, d := range o.BackupDirs {
		if d != "" && !containsPath(plan.BackupDirs, d) {
			plan.BackupDirs = append(plan.BackupDirs, d)
		}
	}
	sort.Slice(plan.Targets, func(i, j int) bool { return plan.Targets[i].Rel < plan.Targets[j].Rel })
	sort.Slice(plan.Kept, func(i, j int) bool { return plan.Kept[i].Rel < plan.Kept[j].Rel })
	plan.Hash = planHash(plan)
	return plan, nil
}

// measure は、ファイル・フォルダの大きさと数を数える（リンクがあれば止める）。
func measure(abs string, fi fs.FileInfo) (int64, int, error) {
	if !fi.IsDir() {
		return fi.Size(), 1, nil
	}
	var bytes int64
	files := 0
	err := filepath.WalkDir(abs, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := os.Lstat(p)
		if err != nil {
			return err
		}
		if isReparse(info) {
			return fmt.Errorf("「%s」の中にリンク（ジャンクション・シンボリックリンク）があるため、止めました（リンクの先は消しません）。", filepath.Base(abs))
		}
		if !info.IsDir() {
			bytes += info.Size()
			files++
		}
		return nil
	})
	return bytes, files, err
}

func planHash(p *Plan) string {
	names := make([]string, 0, len(p.Targets))
	for _, t := range p.Targets {
		names = append(names, t.Rel)
	}
	sort.Strings(names)
	sum := sha256.Sum256([]byte(strings.ToLower(p.Root) + "|" + p.Layout + "|" + p.MarkerID + "|" + strings.Join(names, "\n")))
	return hex.EncodeToString(sum[:16])
}

// ---------------------------------------------------------------------------
// 予約・取りやめ・結果
// ---------------------------------------------------------------------------

// Meta は、予約した人と時刻。
type Meta struct {
	RequestedBy string
	Now         time.Time
}

// Schedule は、全消去を予約する（手順の記録を、業務データの場所の外〔controlDir〕に書く。消すのは次の起動）。
func Schedule(controlDir string, plan *Plan, product string, meta Meta) (*Journal, error) {
	if controlDir == "" {
		return nil, errors.New("記録の置き場が決まっていません")
	}
	if within(controlDir, plan.Root) && !samePath(controlDir, plan.Root) {
		return nil, errors.New("手順の記録の置き場が、業務データの場所の中にあります（消すものと同じ場所には置きません）")
	}
	if meta.Now.IsZero() {
		meta.Now = time.Now()
	}
	j := &Journal{
		Version: 1, State: StateScheduled, Root: plan.Root, Layout: plan.Layout, MarkerID: plan.MarkerID, Product: product,
		PlanHash: plan.Hash, Targets: plan.Targets, Done: []string{}, Kept: plan.Kept, BackupDirs: plan.BackupDirs,
		RequestedBy: meta.RequestedBy, RequestedAt: meta.Now.UTC().Format(time.RFC3339),
	}
	if err := os.MkdirAll(controlDir, 0o700); err != nil {
		return nil, err
	}
	if err := writeJSONAtomic(filepath.Join(controlDir, journalFile), j); err != nil {
		return nil, fmt.Errorf("全消去の手順の記録を書けません: %w", err)
	}
	return j, nil
}

// JournalPath は、全消去の手順の記録の場所。
func JournalPath(controlDir string) string { return filepath.Join(controlDir, journalFile) }

// Pending は、予約した全消去の手順の記録を返す（無ければ nil）。
func Pending(controlDir string) (*Journal, error) {
	if controlDir == "" {
		return nil, nil
	}
	var j Journal
	ok, err := readJSON(JournalPath(controlDir), &j)
	if err != nil || !ok {
		return nil, err
	}
	return &j, nil
}

// ErrAlreadyStarted は、すでに消し始めているため、取りやめられないこと。
var ErrAlreadyStarted = errors.New("すでに消し始めているため、取りやめられません（次の起動で続きから消します）")

// Cancel は、まだ消し始めていない予約を取りやめる（消している途中なら ErrAlreadyStarted）。予約が無ければ false。
func Cancel(controlDir string) (bool, error) {
	j, err := Pending(controlDir)
	if err != nil || j == nil {
		return false, err
	}
	if j.State != StateScheduled {
		return false, ErrAlreadyStarted
	}
	if err := os.Remove(JournalPath(controlDir)); err != nil {
		return false, err
	}
	return true, nil
}

// ReadResult は、前の全消去の結果を返す（無ければ nil）。
func ReadResult(controlDir string) (*Result, error) {
	if controlDir == "" {
		return nil, nil
	}
	var r Result
	ok, err := readJSON(filepath.Join(controlDir, resultFile), &r)
	if err != nil || !ok {
		return nil, err
	}
	return &r, nil
}

// DismissResult は、全消去の結果を画面で確かめ終えたら片付ける。
func DismissResult(controlDir string) error {
	if controlDir == "" {
		return nil
	}
	err := os.Remove(filepath.Join(controlDir, resultFile))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

// ---------------------------------------------------------------------------
// 小さな道具
// ---------------------------------------------------------------------------

func readJSON(path string, v any) (bool, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if err := json.Unmarshal(raw, v); err != nil {
		return false, fmt.Errorf("%s を読めません: %w", filepath.Base(path), err)
	}
	return true, nil
}

// writeJSONAtomic は、一時ファイルに書いて同期してから名前を付ける（書きかけの記録を残さない）。
func writeJSONAtomic(path string, v any) error {
	raw, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, werr := f.Write(raw)
	serr := f.Sync()
	cerr := f.Close()
	if werr != nil || serr != nil || cerr != nil {
		_ = os.Remove(tmp)
		return errors.Join(werr, serr, cerr)
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

func containsPath(list []string, p string) bool {
	for _, x := range list {
		if samePath(x, p) {
			return true
		}
	}
	return false
}
