// Package backup はバックアップの作成・確かめ・試しの復元・復元を担う。
//
//   - 一貫した時点: SQLite の VACUUM INTO で DB の写しを取り（WAL の中身も含む）、そのあとで添付ファイル・共有資料（すべての版）・
//     採番の控え・設定ファイルの写しを同じ書庫へ入れる。添付と版のファイルは追記だけ（消さない）ため、DB の写しが指すファイルは必ず入る
//   - 作業領域は業務データの場所（.work-*）に作り、保存先へは完成したファイルだけを置く
//     （途中の名前で書き、読み戻して SHA-256 を照合してから名前を付ける。同じ名前のファイルは上書きしない）
//   - manifest.json に、ファイルごとの SHA-256・表ごとの件数を記録し、この PC の鍵（DPAPI で封）で署名する（manifest.sig）
//   - 復元は 2 段階: PrepareRestore（確かめ・いまの状態の退避・業務データの場所の作業領域へ展開）→ 次の起動で DB を開く前に ApplyPending
//     （いまのデータを名前を変えて残す → 置く → 整合性と件数を確かめる → 通らなければ残したデータを戻して、そのまま起動を続ける）
package backup

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"gyomu/app/internal/fsinfo"
	"gyomu/app/internal/store"
	"gyomu/app/internal/timeutil"
)

const (
	manifestName    = "manifest.json"
	signatureName   = "manifest.sig"
	dbEntryName     = "database/gyomu.db"
	attachPrefix    = "attachments/"
	sharedDocPrefix = "shared-documents/"
	// mailAttachPrefix は社内メールの添付
	mailAttachPrefix = "mail-attachments/"
	extrasPrefix     = "extras/"
	pendingDirName   = "restore-pending"
	pendingMarkFile  = "RESTORE_PENDING"
	// workPrefix は作業領域の名前の頭（業務データの場所に作る。前の版は保存先に作っていた）
	workPrefix = ".work-"
	// partialMarker は、保存先へ書いている途中のファイルの名前に付ける印（一覧には出さず、次に作る前に片付ける）
	partialMarker = ".partial-"
	// preRestorePrefix は、復元の前にとった退避の名前の頭（世代の削除では消さない）
	preRestorePrefix = "pre-restore"
	autoPrefix       = "backup"

	// 書庫に入れる、DB の外のファイル（extras/）
	extraWatermark = "numbering-issued.json"
	extraConfig    = "config.yaml"

	// ManifestVersion は書庫の形式版（2: 署名・表ごとの件数・採番の控え・設定ファイルの写し・作った場所）。
	ManifestVersion = 2

	defaultMaxExtract int64 = 512 << 30
)

// Manifest はバックアップの内容と検証情報。
type Manifest struct {
	FormatVersion   int    `json:"format_version"`
	CreatedAt       string `json:"created_at"`
	AppVersion      string `json:"app_version"`
	SchemaVersion   int    `json:"schema_version"`
	DatabaseSHA256  string `json:"database_sha256"`
	DatabaseBytes   int64  `json:"database_bytes"`
	AttachmentCount int    `json:"attachment_count"`
	AttachmentBytes int64  `json:"attachment_bytes"`
	// Attachments はファイルごとのチェックサム（保存名 → SHA-256）。
	Attachments map[string]string `json:"attachments"`
	// SharedDocumentCount・SharedDocumentBytes・SharedDocuments は、共有資料のファイル（すべての版）の数・大きさ・
	// ファイルごとのチェックサム（保存名 → SHA-256）。前の版の書庫には無い（無ければ、いまの共有資料をそのまま使う）
	SharedDocumentCount int               `json:"shared_document_count"`
	SharedDocumentBytes int64             `json:"shared_document_bytes"`
	SharedDocuments     map[string]string `json:"shared_documents,omitempty"`
	// MailIncluded・MailAttachmentCount・MailAttachmentBytes・MailAttachments は、社内メールの添付の、
	// 入れたか・数・大きさ・ファイルごとのチェックサム（保存名 → SHA-256）。前の版の書庫には無い（無ければ、いまの社内メールの添付をそのまま使う）
	MailIncluded        bool              `json:"mail_included,omitempty"`
	MailAttachmentCount int               `json:"mail_attachment_count,omitempty"`
	MailAttachmentBytes int64             `json:"mail_attachment_bytes,omitempty"`
	MailAttachments     map[string]string `json:"mail_attachments,omitempty"`
	// Extras は、DB の外のファイル（採番の控え・設定ファイルの写し）の SHA-256 と大きさ（形式 2 から）
	Extras map[string]ExtraFile `json:"extras,omitempty"`
	// Counts は、DB の写しで数えた表ごとの件数（復元・試しの復元で比べる。形式 2 から）
	Counts map[string]int64 `json:"counts,omitempty"`
	// SourceDataDir は、作った PC の業務データの場所（別の PC では使わない。保存先の決めを既定に戻す判断に使う）
	SourceDataDir string `json:"source_data_dir,omitempty"`
	// DatabaseOnly は、データベースだけを入れたこと（前の版の「AI の変更の直前の写し」。このアプリは作らない。読むだけ）。
	// 戻すときは添付ファイル・共有資料をいまのままにする
	DatabaseOnly bool `json:"database_only,omitempty"`
	// ObjectStore は、前の版のクラウド版（ファイルの実体を Object Storage に置く環境）で作ったこと（"s3"）。**読むだけ**。
	// このアプリは書かない（いつも空）。入っている書庫・世代には添付ファイル・共有資料の中身が入っていないため、
	// 試しの復元・復元・はじめての起動に使わない（refuseCloudMade）。
	// 前の版の記録にある objects・object_count・object_bytes は、読むときに黙って読み飛ばす（このアプリでは使わない）
	ObjectStore string `json:"object_store,omitempty"`
	// Note は「自動」「手動」「復元前の自動退避」などの説明。
	Note string `json:"note"`
}

// ExtraFile は、書庫に入れた DB の外のファイル 1 つ。
type ExtraFile struct {
	SHA256 string `json:"sha256"`
	Bytes  int64  `json:"bytes"`
}

// Archive は保存済みバックアップ 1 件。
type Archive struct {
	Name      string `json:"name"`
	Path      string `json:"-"`
	CreatedAt string `json:"created_at"`
	SizeBytes int64  `json:"size_bytes"`
	Encrypted bool   `json:"encrypted"`
	Note      string `json:"note"`
	// Readable が false の場合、書庫が壊れているか鍵が必要で中身を読めない。
	Readable      bool `json:"readable"`
	SchemaVersion int  `json:"schema_version"`
	// PreRestore は、復元の前にとった退避（世代の削除では消さない）
	PreRestore bool   `json:"pre_restore"`
	SHA256     string `json:"sha256,omitempty"`
	// Recorded は、この PC の記録（作った・確かめた）があること
	Recorded bool `json:"recorded"`
	// State は一覧に出す状態（ok 記録と一致を確かめた・unchecked まだ確かめていない・broken 壊れている／書き換えられている）
	State        string `json:"state"`
	StateMessage string `json:"state_message,omitempty"`
	CheckedAt    string `json:"checked_at,omitempty"`
	// Authenticity は、最後に確かめた真正性（AuthVerified など。まだなら空）
	Authenticity string `json:"authenticity,omitempty"`
	// TestRestore は、最後の試しの復元（nil なら、まだ試していない）
	TestRestore *TestRestoreSummary `json:"test_restore,omitempty"`
	// Restorable は、記録と一致し、試しの復元で戻せることを確かめてあること（画面の「復元できます」は、これが true のときだけ）
	Restorable bool `json:"restorable"`
	// DatabaseOnly は、データベースだけのバックアップ（前の版の「AI の変更の直前の写し」。このアプリは作らない）
	DatabaseOnly bool `json:"database_only"`
	// Warnings は、作ったときの注意（古い世代を消せなかったなど）
	Warnings []string `json:"warnings,omitempty"`
	// Format は形式（store: 世代の置き場の世代・archive: 1 つのファイルにまとめた前の形式の書庫）
	Format string `json:"format"`
	// Kind は世代の種類（auto・manual・pre_restore・update。前の形式では空）
	Kind string `json:"kind,omitempty"`
	// StoredBytes は、この世代を作ったときに保存先に増えた大きさ（変わっていないファイルは前の世代と共有するため、SizeBytes より小さい）。
	// 世代の SizeBytes は、戻すと出てくる大きさ（論理の大きさ）
	StoredBytes int64 `json:"stored_bytes"`
	// KeptFor は、世代を残す決まりで残している理由（daily・weekly・monthly・pre_restore・restorable。無ければ、次の片付けで消える）
	KeptFor []string `json:"kept_for,omitempty"`

	// broken は、書庫を開けなかった理由（一覧で「壊れている」と示す）
	broken string
}

// TestRestoreSummary は、試しの復元の結果の要点。
type TestRestoreSummary struct {
	At      string `json:"at"`
	OK      bool   `json:"ok"`
	Message string `json:"message"`
}

// 一覧の状態。
const (
	StateOK        = "ok"
	StateUnchecked = "unchecked"
	StateBroken    = "broken"
)

// FileCheck は、復元で戻すファイルのフォルダ（展開した添付ファイル・共有資料）を確かめる口。誤りを返したら戻さない。
// 中身の検査（形式・大きさなど）は受け取りの検査と同じものを、起動の組み立てで差し込む（nil なら何もしない）。
type FileCheck func(ctx context.Context, dir string) error

// Manager はバックアップ処理をまとめる。
type Manager struct {
	db             *store.DB
	dataDir        string
	dbPath         string
	attachmentDir  string
	sharedDocDir   string
	mailDir        string
	configPath     string
	appVersion     string
	keepGens       int
	encryptDefault bool
	freeBytes      func(string) (uint64, error)
	probe          VolumeProbe
	maxExtract     int64
	// format は形式（FormatStore・FormatArchive）
	format string
	// retention・retentionSource は、画面で決めていないときの世代を残す決まりと、その出どころ（config・default）
	retention       RetentionPolicy
	retentionSource string
	// loc は、世代を残す決まりの日・週・月の境目を決めるタイムゾーン
	loc *time.Location
	// keys は、パスフレーズから作った置き場の鍵の控え（作り直しは重いため）
	keys *keyCache

	// RestoreFileCheck は、復元で戻すファイルを確かめる口（nil なら何もしない。FileCheck）。
	RestoreFileCheck FileCheck
	// TestAfterAuto が true なら、自動のバックアップを作った直後に試しの復元をする
	TestAfterAuto bool

	// opMu は、作成・写し・試しの復元・復元の準備を 1 つずつにする
	opMu sync.Mutex
	// act は、いま動いている作業（画面の「保存中」。activity.go）
	act activityHolder
	// protMu は、暗号化の決めと鍵のファイルを守る
	protMu sync.Mutex

	// 保存先は画面から変更できるため、ロックで守る
	mu     sync.RWMutex
	dir    string
	health Health
}

// Health は保存先の状態。
//
// 保存先に問題があっても業務は止めない。そのかわり、ここに問題を記録して
// 管理者へ知らせ、画面から保存先を直せるようにする。
type Health struct {
	OK  bool   `json:"ok"`
	Dir string `json:"dir"`
	// Kind は問題の種類（KindNoSpace・KindDenied・KindMissing など）
	Kind      string `json:"kind,omitempty"`
	Problem   string `json:"problem"`
	Remedy    string `json:"remedy"`
	CheckedAt string `json:"checked_at"`
}

// Options は Manager の設定。
type Options struct {
	DB *store.DB
	// DataDir はデータ全体の親フォルダ。作業領域・復元の作業領域・暗号化の決めのファイルをこの下に置く。
	//
	// ApplyPending も同じ値を受け取る。ここが食い違うと
	// 「準備したのに復元されない」状態になるため、必ず同じ値を渡すこと。
	DataDir       string
	DatabasePath  string
	AttachmentDir string
	// SharedDocumentDir は共有資料のファイル（すべての版）の置き場所。空なら書庫に入れない
	SharedDocumentDir string
	// MailAttachmentDir は社内メールの添付の置き場所。空なら書庫に入れない
	MailAttachmentDir string
	BackupDir         string
	AppVersion        string
	KeepGens          int
	// ConfigPath は設定ファイル（config.yaml）の場所。あれば書庫に写しを入れる（復元では戻さない）
	ConfigPath string
	// EncryptDefault は、画面で決めていないときの「自動のバックアップを暗号化する」（設定ファイルの backup.encrypt）
	EncryptDefault bool
	// FreeBytes は空き容量を調べる（nil なら fsinfo.FreeBytes。試験で差し替える）
	FreeBytes func(path string) (uint64, error)
	// VolumeProbe はドライブ（ボリューム）を調べる（nil ならこの PC。試験で差し替える）
	VolumeProbe VolumeProbe
	// MaxExtractBytes は、復元で展開する合計の上限（0 なら 512 GiB）
	MaxExtractBytes int64
	// RestoreFileCheck は、復元で戻すファイルを確かめる口（nil なら何もしない）
	RestoreFileCheck FileCheck
	// Format は形式（空なら FormatStore: 世代の置き場）。FormatArchive は前の形式（1 つのファイル。互換の確かめに使う）
	Format string
	// Retention は、画面で決めていないときの世代を残す決まり（0 のままなら既定の毎日 7・毎週 4・毎月 3）
	Retention RetentionPolicy
	// Location は、世代を残す決まりの日・週・月の境目を決めるタイムゾーン（nil なら日本時間）
	Location *time.Location
}

// NewManager を作る。
func NewManager(o Options) *Manager {
	if o.KeepGens <= 0 {
		o.KeepGens = 14
	}
	if o.DataDir == "" {
		// 指定漏れは設定ミス。作業領域が想定外の場所を指すと
		// 復元が適用されないため、ここで気づけるようにする。
		panic("backup: DataDir が指定されていません")
	}
	m := &Manager{
		db:               o.DB,
		dataDir:          o.DataDir,
		dbPath:           o.DatabasePath,
		attachmentDir:    o.AttachmentDir,
		sharedDocDir:     o.SharedDocumentDir,
		mailDir:          o.MailAttachmentDir,
		configPath:       o.ConfigPath,
		dir:              o.BackupDir,
		appVersion:       o.AppVersion,
		keepGens:         o.KeepGens,
		encryptDefault:   o.EncryptDefault,
		freeBytes:        o.FreeBytes,
		probe:            o.VolumeProbe,
		maxExtract:       o.MaxExtractBytes,
		format:           o.Format,
		retention:        o.Retention,
		retentionSource:  "config",
		loc:              o.Location,
		keys:             newKeyCache(),
		RestoreFileCheck: o.RestoreFileCheck,
		health:           Health{OK: true, Dir: o.BackupDir},
	}
	if m.format != FormatArchive {
		m.format = FormatStore
	}
	if m.retention == (RetentionPolicy{}) || m.retention.Validate() != nil {
		m.retention, m.retentionSource = DefaultRetention, "default"
	}
	if m.loc == nil {
		m.loc = timeutil.JST
	}
	if m.freeBytes == nil {
		m.freeBytes = fsinfo.FreeBytes
	}
	if m.probe == nil {
		m.probe = probeVolume
	}
	if m.maxExtract <= 0 {
		m.maxExtract = defaultMaxExtract
	}
	return m
}

// BackupDir は保存先を返す。
func (m *Manager) BackupDir() string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.dir
}

// DataDir は業務データの場所（作業領域を作る場所）を返す。
func (m *Manager) DataDir() string { return m.dataDir }

// Health は直近に確認した保存先の状態を返す。
func (m *Manager) Health() Health {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.health
}

// probeDest は、保存先を確かめる（フォルダを作り、書いて読み戻す）。試験では差し替えて、媒体を抜いた・つなぎ直したことを模す
// （本物の媒体が無いときの試験は、使っていないドライブの文字で行う: failure_test.go の TestMissingDestinationIsExplained）。
var probeDest = probeDir

// CheckHealth は保存先を実際に確認する（フォルダを作り、書き込んで読み戻せるか試す）。
func (m *Manager) CheckHealth() Health {
	dir := m.BackupDir()
	h := probeDest(dir)
	m.mu.Lock()
	if m.dir == dir {
		m.health = h
	}
	m.mu.Unlock()
	return h
}

// UseBackupDir は保存先を切り替え、状態を確認する。
// 問題があっても切り替える（起動時に、画面で設定済みの保存先を反映するため）。
func (m *Manager) UseBackupDir(dir string) Health {
	m.mu.Lock()
	m.dir = dir
	m.mu.Unlock()
	return m.CheckHealth()
}

// ChangeBackupDir は保存先を切り替える。先に確認し、問題があれば切り替えない。
// 画面から保存先を直すときに使う。取り外せる媒体（USB・外付け）も選べる（業務データの保存場所の決まりとは別）。
func (m *Manager) ChangeBackupDir(dir string) (Health, error) {
	dir = strings.TrimSpace(dir)
	if !filepath.IsAbs(dir) {
		return Health{Dir: dir, Kind: KindInvalid, Problem: "保存先はドライブ名から始まる場所で指定してください（例: D:\\バックアップ）"},
			errors.New("保存先はドライブ名から始まる場所で指定してください")
	}
	dir = filepath.Clean(dir)
	if reason := m.forbiddenBackupDir(dir); reason != "" {
		return Health{Dir: dir, Kind: KindInvalid, Problem: reason}, errors.New(reason)
	}
	h := probeDest(dir)
	if !h.OK {
		return h, errors.New(h.Problem)
	}
	m.mu.Lock()
	m.dir = dir
	m.health = h
	m.mu.Unlock()
	return h, nil
}

// forbiddenBackupDir は、保存先にできない場所（業務データのフォルダの中）なら、その理由を返す。
func (m *Manager) forbiddenBackupDir(dir string) string {
	for _, p := range []struct{ path, label string }{
		{filepath.Dir(m.dbPath), "データベースのフォルダ"},
		{m.attachmentDir, "添付ファイルのフォルダ"},
		{m.sharedDocDir, "共有資料のフォルダ"},
		{m.mailDir, "社内メールの添付のフォルダ"},
		{m.pendingDir(), "復元の作業領域"},
	} {
		if p.path != "" && p.path != "." && within(dir, p.path) {
			return p.label + "（" + p.path + "）の中は、バックアップの保存先にできません（バックアップの中に自分自身が入ってしまいます）。"
		}
	}
	return ""
}

// probeDir はフォルダを作り、試しにファイルを書いて読み戻し、消す。
func probeDir(dir string) Health {
	h := Health{Dir: dir, CheckedAt: timeutil.NowString()}
	if strings.TrimSpace(dir) == "" {
		h.Kind = KindMissing
		h.Problem = "保存先が設定されていません。"
		h.Remedy = "バックアップの画面で保存先を指定してください。"
		return h
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		f := writeFailure("保存先のフォルダを作る", err)
		h.Kind, h.Problem, h.Remedy = f.Kind, f.Error(), f.Remedy
		return h
	}
	probe := filepath.Join(dir, ".write-test-"+randomHex(4))
	err := writeAndReadBack(probe, []byte("ok"))
	_ = os.Remove(probe)
	if err != nil {
		f := writeFailure("保存先に書き込む", err)
		h.Kind, h.Problem, h.Remedy = f.Kind, f.Error(), f.Remedy
		return h
	}
	h.OK = true
	return h
}

// writeAndReadBack は、ファイルを書いて、読み戻して同じか確かめる。
func writeAndReadBack(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, werr := f.Write(data)
	serr := f.Sync()
	cerr := f.Close()
	if err := errors.Join(werr, serr, cerr); err != nil {
		return err
	}
	got, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if string(got) != string(data) {
		return errors.New("書いた内容を読み戻せません")
	}
	return nil
}

func (m *Manager) markProblem(dir string, err error) {
	h := Health{
		Dir: dir, CheckedAt: timeutil.NowString(), Kind: KindOther,
		Problem: err.Error(),
		Remedy:  "保存先の場所・書き込み権限・空き容量を確認してください。",
	}
	if be := AsError(err); be != nil {
		h.Kind = be.Kind
		if be.Remedy != "" {
			h.Remedy = be.Remedy
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.dir != dir {
		return
	}
	m.health = h
}

func (m *Manager) markOK(dir string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.dir != dir {
		return
	}
	m.health = Health{OK: true, Dir: dir, CheckedAt: timeutil.NowString()}
}

// HasPendingRestoreAt は、データフォルダに保留中の復元があるかを返す。
// Manager を作る前（DB を開く前）に確認するために使う。
func HasPendingRestoreAt(dataDir string) bool {
	_, err := os.Stat(filepath.Join(dataDir, pendingDirName, pendingMarkFile))
	return err == nil
}

// ---------------------------------------------------------------------------
// 一覧
// ---------------------------------------------------------------------------

// List は保存済みバックアップを新しい順に返す（この PC の記録と照らして、状態と試しの復元の結果を付ける）。
func (m *Manager) List() ([]Archive, error) {
	dir := m.BackupDir()
	list, err := scanDir(dir)
	if err != nil {
		// 保存先が壊れていても一覧の画面は開けるようにする（保存先を直せるように）。
		// 問題は Health で知らせる。
		m.markProblem(dir, writeFailure("バックアップの保存先を読む", err))
		return nil, nil
	}
	// 世代の置き場の世代（書き終えた印のあるものだけ）
	list = append(list, scanGens(dir)...)
	sortArchives(list)
	recs := m.recordsByName(context.Background())
	for i := range list {
		a := &list[i]
		if a.Format == "" {
			a.Format = FormatArchive
		}
		applyRecord(a, recs[a.Name])
		if a.broken != "" {
			a.State, a.StateMessage, a.Restorable = StateBroken, a.broken, false
		}
	}
	m.labelRetention(list)
	return list, nil
}

// scanDir は、フォルダの中の書庫を新しい順に返す（暗号化していないものは内容の記録を読む。フォルダが無ければ空）。
func scanDir(dir string) ([]Archive, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var list []Archive
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !isArchiveName(name) {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		a := Archive{
			Name:         name,
			Path:         filepath.Join(dir, name),
			SizeBytes:    info.Size(),
			Encrypted:    strings.HasSuffix(name, ".enc"),
			CreatedAt:    timeutil.Format(info.ModTime()),
			PreRestore:   strings.HasPrefix(name, preRestorePrefix+"-"),
			DatabaseOnly: strings.HasPrefix(name, "pre-ai-"),
			State:        StateUnchecked,
		}
		// 暗号化されていなければ manifest を読む
		if !a.Encrypted {
			if mf, err := readManifest(a.Path); err == nil {
				a.Readable = true
				a.CreatedAt = mf.CreatedAt
				a.Note = mf.Note
				a.SchemaVersion = mf.SchemaVersion
				a.DatabaseOnly = a.DatabaseOnly || mf.DatabaseOnly
			} else {
				a.broken = "書庫を開けません（壊れている可能性があります）。"
			}
		}
		list = append(list, a)
	}
	sortArchives(list)
	return list, nil
}

// sortArchives は、一覧を新しい順に並べる（同じ日時なら名前の逆順）。
func sortArchives(list []Archive) {
	sort.SliceStable(list, func(i, j int) bool {
		if list[i].CreatedAt != list[j].CreatedAt {
			return list[i].CreatedAt > list[j].CreatedAt
		}
		return list[i].Name > list[j].Name
	})
}

// isArchiveName は、一覧に出す書庫の名前か（途中まで書いたファイル・隠しファイルは出さない）。
func isArchiveName(name string) bool {
	if strings.HasPrefix(name, ".") || strings.Contains(name, partialMarker) {
		return false
	}
	return strings.HasSuffix(name, ".zip") || strings.HasSuffix(name, ".zip.enc")
}

// pendingDir は復元の作業領域を返す。
//
// ApplyPending と同じ計算にすること。食い違うと復元が適用されない。
func (m *Manager) pendingDir() string {
	return filepath.Join(m.dataDir, pendingDirName)
}

// uniqueArchiveName は、まだ使われていないファイル名を選ぶ。
//
// ファイル名は秒までしか含まないため、同じ秒に複数のバックアップを作ると
// 衝突する。衝突を放置すると直前のバックアップが消えるおそれがあるため、必ず未使用の名前を選ぶ
// （置くときも、上書きしない名前の付け替えで確かめる）。
func uniqueArchiveName(dir, base, suffix string) (string, string, error) {
	for i := 0; i < 1000; i++ {
		name := base + suffix
		if i > 0 {
			name = fmt.Sprintf("%s-%d%s", base, i+1, suffix)
		}
		path := filepath.Join(dir, name)
		if _, err := os.Lstat(path); errors.Is(err, fs.ErrNotExist) {
			return name, path, nil
		}
	}
	return "", "", errors.New("バックアップのファイル名を決められませんでした")
}

// resolve は書庫名から実際のパスを求める。
//
// 利用者が指定した名前をそのままパスに使わない（パストラバーサル対策）。
func (m *Manager) resolve(name string) (string, error) {
	if name == "" {
		return "", &Error{Kind: KindInvalid, Message: "バックアップの名前が指定されていません"}
	}
	// ディレクトリ区切りや親参照を含む名前は受け付けない
	if name != filepath.Base(name) || strings.ContainsAny(name, `/\:`) || strings.Contains(name, "..") || (!isArchiveName(name) && !isGenName(name)) {
		return "", &Error{Kind: KindInvalid, Message: "バックアップの名前が正しくありません"}
	}
	if isGenName(name) {
		// 世代は、保存先の世代の置き場の中にある（場所は、保存先と名前をつないだものとして扱う）
		dir := m.BackupDir()
		if _, err := openStore(dir).readCommit(name); errors.Is(err, fs.ErrNotExist) {
			return "", &Error{Kind: KindInvalid, Message: "指定されたバックアップが見つかりません: " + name,
				Remedy: "保存先の媒体がつながっているか、一覧を読み直して確かめてください。"}
		}
		return filepath.Join(dir, name), nil
	}
	path := filepath.Join(m.BackupDir(), name)
	if st, err := os.Stat(path); err != nil || st.IsDir() {
		return "", &Error{Kind: KindInvalid, Message: "指定されたバックアップが見つかりません: " + name,
			Remedy: "保存先の媒体がつながっているか、一覧を読み直して確かめてください。"}
	}
	return path, nil
}

// ---------------------------------------------------------------------------
// 補助
// ---------------------------------------------------------------------------

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// within は、path が base の中（同じ場所を含む）かを返す（大文字・小文字を区別しない）。
func within(path, base string) bool {
	if base == "" || path == "" {
		return false
	}
	b := strings.ToLower(filepath.Clean(base))
	p := strings.ToLower(filepath.Clean(path))
	rel, err := filepath.Rel(b, p)
	if err != nil || filepath.IsAbs(rel) {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

func fileSize(p string) int64 {
	if st, err := os.Stat(p); err == nil && !st.IsDir() {
		return st.Size()
	}
	return 0
}

// treeSize は、フォルダの中のファイルの大きさの合計（受け取りの途中の一時ファイル .incoming は数えない）。
func treeSize(dir string) int64 {
	var n int64
	if dir == "" {
		return 0
	}
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if d.Name() == ".incoming" {
				return filepath.SkipDir
			}
			return nil
		}
		if info, err := d.Info(); err == nil {
			n += info.Size()
		}
		return nil
	})
	return n
}

// stampNow は、ファイル名に使う日時（日本時間・秒まで）。
func stampNow() string { return timeutil.Now().In(timeutil.JST).Format("20060102-150405") }
