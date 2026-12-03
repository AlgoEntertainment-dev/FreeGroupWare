package backup

// 復元。
//
// 準備（PrepareRestore・はじめての起動の PrepareStartFromBackup）:
//   確かめる（中身・真正性。確かめられないものは、利用者が確かめたうえでだけ進める）→ いまのデータを退避する（復元の前の退避。
//   暗号化の決めに従う）→ 業務データの場所の作業領域（restore-pending）へ、内容の記録にあるものだけを SHA-256 を照らしながら展開する →
//   戻すファイルを確かめる口（RestoreFileCheck）→ 最後に印（RESTORE_PENDING）を付ける
// 適用（ApplyPendingRestoreDirs。次の起動で DB を開く前）:
//   いまの DB・添付ファイル・共有資料の名前を変えて残す（<名前>.replaced-<日時>）→ 置く → 整合性（integrity_check）と件数を確かめる →
//   通らなければ、残したものを元の名前に戻して起動を続ける（管理者へ知らせる）。手順は restore-journal.json に書きながら進め、
//   途中で止まっても（停電など）、次の起動で元に戻す（やり直さない。作業領域の中身は置くときに動かしてあるため。もう一度準備してもらう）。
//   戻すかどうかは、記録の印ではなく、いまのファイルの有無で決める（何度くり返しても同じ結果。印を書く前に止まっても戻せる）
// 起動の確かめ（cmd/gyomu）: 復元したデータで DB を開けなければ（DB の移行の失敗など）RollbackAppliedRestore で戻す。開けたら FinishAppliedRestore

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"gyomu/app/internal/fsinfo"
	"gyomu/app/internal/store"
	"gyomu/app/internal/timeutil"
)

const (
	journalName   = "restore-journal.json"
	asideMarker   = ".replaced-"
	stateApplying = "applying"
	stateApplied  = "applied"
	// stateRollingBack は、置く前のデータへ戻している途中（途中で止まっても、次の起動で続きから戻す）
	stateRollingBack = "rolling_back"
)

// RestoreOptions は復元の準備の指定。
type RestoreOptions struct {
	// Passphrase は暗号化したバックアップのパスフレーズ（空なら、保存したパスフレーズを使う）
	Passphrase string
	// AcceptUnverified は、真正性を確かめられない（別の PC・前の版で作った）ことを、利用者が確かめたうえで進めること
	AcceptUnverified bool
}

// RestorePrepared は復元の準備結果。
type RestorePrepared struct {
	// SafetyBackup は復元前に自動で取った現在状態の退避。
	SafetyBackup string `json:"safety_backup"`
	// PendingDir は次回起動時に適用される内容の置き場所。
	PendingDir string `json:"pending_dir"`
	// RestartRequired は常に true（ファイルの差し替えに再起動が必要）。
	RestartRequired bool   `json:"restart_required"`
	Authenticity    string `json:"authenticity"`
	// Tested は、試しの復元で戻せることを確かめてあったこと
	Tested       bool     `json:"tested"`
	DatabaseOnly bool     `json:"database_only"`
	Manifest     Manifest `json:"manifest"`
}

// PendingRestoreInfo は、復元の作業領域の印（RESTORE_PENDING）の中身。
type PendingRestoreInfo struct {
	Archive       string `json:"archive"`
	SHA256        string `json:"sha256,omitempty"`
	PreparedAt    string `json:"prepared_at,omitempty"`
	Authenticity  string `json:"authenticity,omitempty"`
	SafetyBackup  string `json:"safety_backup,omitempty"`
	SourceDataDir string `json:"source_data_dir,omitempty"`
	FormatVersion int    `json:"format_version,omitempty"`
	SchemaVersion int    `json:"schema_version,omitempty"`
	// DatabaseOnly は、データベースだけを戻すこと（添付ファイル・共有資料はいまのまま）
	DatabaseOnly bool `json:"database_only,omitempty"`
	// ReplaceAttachments・ReplaceShared は、添付ファイル・共有資料を書庫の中身に入れ替えること
	// （前の版の書庫で共有資料が入っていなければ、いまの共有資料をそのまま使う）
	ReplaceAttachments  bool             `json:"replace_attachments"`
	ReplaceShared       bool             `json:"replace_shared"`
	Counts              map[string]int64 `json:"counts,omitempty"`
	AttachmentCount     int              `json:"attachment_count"`
	SharedDocumentCount int              `json:"shared_document_count"`
	// ReplaceMail は、社内メールの添付を書庫の中身に入れ替えること（社内メールの添付を入れた書庫だけ。前の版の書庫なら、いまのままにする）
	ReplaceMail         bool `json:"replace_mail,omitempty"`
	MailAttachmentCount int  `json:"mail_attachment_count,omitempty"`
	// StartFromBackup は、はじめての起動の「バックアップから始める」で準備したこと
	StartFromBackup bool `json:"start_from_backup,omitempty"`
	// OtherPlace は、別の PC・別の業務データの場所で作ったバックアップ（確かめたときの判断。場所の違いか、この PC の鍵ではない署名）
	OtherPlace bool `json:"other_place,omitempty"`
	// Legacy は、前の版で準備した印（名前と日時だけ）
	Legacy bool `json:"-"`
}

// PrepareRestore は復元の準備を行う。
//
// 実際のファイル差し替えは行わず、次回起動時に ApplyPendingRestoreDirs が適用する。
// 使用中のデータベースファイルを差し替えられない Windows の制約への対応であり、
// 「復元の途中で失敗して両方壊れる」事態も防げる。
func (m *Manager) PrepareRestore(ctx context.Context, name string, opt RestoreOptions) (*RestorePrepared, error) {
	m.opMu.Lock()
	defer m.opMu.Unlock()
	defer m.track(ActivityPrepare, "復元の準備をしています")()
	m.cleanupWorkLocked()
	path, err := m.resolve(name)
	if err != nil {
		return nil, err
	}
	work, err := m.newWorkDir()
	if err != nil {
		return nil, dataWriteFailure("作業領域を作る", err)
	}
	defer func() { _ = os.RemoveAll(work) }()

	// 1) 確かめる（壊れた・書き換えられた書庫・塊の足りない世代で上書きしない。世代は、すべての塊を開いて中身の SHA-256 まで確かめてから、
	//    いまのデータの退避・展開に進む）
	var src restoreSource
	if isGenName(name) {
		g, err := m.openGenByName(ctx, name, opt.Passphrase, true)
		if err != nil {
			return nil, err
		}
		src = g
	} else {
		oa, err := m.inspect(ctx, path, opt.Passphrase, work)
		if err != nil {
			return nil, err
		}
		src = oa
	}
	defer src.Close()
	res := src.result()
	m.recordVerify(ctx, res)
	if err := checkUsable(res, opt.AcceptUnverified); err != nil {
		return nil, err
	}
	// 前の版のクラウド版で作ったもの（添付ファイル・共有資料の中身が入っていない）は戻さない
	if err := refuseCloudMade(res.Manifest); err != nil {
		return nil, err
	}
	if err := m.checkWorkSpace(res.EntryBytes, "復元の準備（展開）"); err != nil {
		return nil, err
	}

	// 2) いまの状態を退避する（復元をやり直せるようにする。暗号化の決めに従う）
	safety, err := m.createLocked(ctx, CreateOptions{Note: "復元前の自動退避", PreRestore: true})
	if err != nil {
		e := &Error{Kind: KindOther, Message: "復元の前に、いまのデータを退避できなかったため、中止しました（" + err.Error() + "）。", Err: err}
		if be := AsError(err); be != nil {
			e.Kind, e.Remedy = be.Kind, be.Remedy
		}
		return nil, e
	}
	// 退避（既定の保存先は業務データと同じドライブ）で空きが減るため、展開の前にもう一度確かめる
	if err := m.checkWorkSpace(res.EntryBytes, "復元の準備（展開）"); err != nil {
		return nil, err
	}

	// 3) 作業領域へ展開し、印を付ける
	info := pendingInfoFrom(res, safety.Name)
	if err := preparePending(ctx, src, m.pendingDir(), info, m.RestoreFileCheck); err != nil {
		return nil, err
	}
	return &RestorePrepared{
		SafetyBackup: safety.Name, PendingDir: m.pendingDir(), RestartRequired: true,
		Authenticity: res.Authenticity, Tested: res.Restorable, DatabaseOnly: res.Manifest.DatabaseOnly, Manifest: res.Manifest,
	}, nil
}

// checkUsable は、確かめた結果から、復元に使えるかを決める。
func checkUsable(res *VerifyResult, acceptUnverified bool) error {
	switch {
	case res.SchemaTooNew:
		return &Error{Kind: KindTooNew, Message: strings.Join(res.Problems, " "), Remedy: "アプリを新しい版にしてから、もう一度お試しください。"}
	case !res.OK:
		return &Error{Kind: KindBroken, Message: "バックアップを確かめると問題があったため、復元を中止しました: " + strings.Join(res.Problems, " "),
			Remedy: "ほかのバックアップ（外付けの媒体に保管したものなど）から戻してください。"}
	case res.Authenticity == AuthUnverifiable && !acceptUnverified:
		return &Error{Kind: KindUnverified, Message: "このバックアップの真正性は確かめられません。" + res.AuthenticityMessage,
			Remedy: "自分たちが作って保管したバックアップに間違いないことを確かめたうえで、「確かめたうえで進める」を選んでください。"}
	}
	return nil
}

// checkWorkSpace は、業務データの場所に、作業に要る空きがあるかを確かめる。
func (m *Manager) checkWorkSpace(need int64, what string) error {
	free, err := m.freeBytes(m.dataDir)
	if err != nil || free >= uint64(need+workReserve) {
		return nil
	}
	return &Error{Kind: KindNoSpace, Place: PlaceData,
		Message: fmt.Sprintf("業務データの場所の空きが足りないため、%sができません（要る空き %s・空き %s）。", what,
			humanBytes(uint64(need+workReserve)), humanBytes(free)),
		Remedy: "業務データのドライブの空きを増やしてから、もう一度お試しください。"}
}

func pendingInfoFrom(res *VerifyResult, safety string) PendingRestoreInfo {
	mf := res.Manifest
	info := PendingRestoreInfo{
		Archive: res.Name, SHA256: res.SHA256, PreparedAt: timeutil.NowString(), Authenticity: res.Authenticity,
		SafetyBackup: safety, SourceDataDir: mf.SourceDataDir, FormatVersion: mf.FormatVersion, SchemaVersion: mf.SchemaVersion,
		DatabaseOnly: mf.DatabaseOnly, Counts: mf.Counts, AttachmentCount: mf.AttachmentCount, SharedDocumentCount: mf.SharedDocumentCount,
		MailAttachmentCount: mf.MailAttachmentCount, OtherPlace: res.OtherPlace,
	}
	switch {
	case res.Format == FormatStore:
		// 世代は、入れた場所だけを入れ替える（入れていない場所は、いまのまま）
		for _, a := range res.Areas {
			switch a {
			case areaAttachments:
				info.ReplaceAttachments = true
			case areaShared:
				info.ReplaceShared = true
			case areaMail:
				info.ReplaceMail = true
			}
		}
	case !mf.DatabaseOnly && mf.ObjectStore == "":
		info.ReplaceAttachments = true
		info.ReplaceShared = mf.FormatVersion >= 2 || len(mf.SharedDocuments) > 0
		info.ReplaceMail = mf.MailIncluded || len(mf.MailAttachments) > 0
	}
	return info
}

// refuseCloudMade は、前の版のクラウド版（ファイルの実体を Object Storage に置く環境）で作ったバックアップを、この PC へ戻さない。
// その書庫・世代には、添付ファイル・共有資料の中身が入っていない（置き場の鍵の一覧だけ）ため、戻すと DB だけが入れ替わり、
// DB が指すファイルがこの PC に無い状態になる。データベースだけの写しも、クラウド版の DB（ファイルの場所が置き場の鍵）なので戻さない。
// 復元（PrepareRestore）・はじめての起動（PrepareStartFromBackup）・試しの復元（TestRestore）の 3 か所で使う
// （試しの復元に通すと、一覧に「復元できます」と出てしまうため）。
func refuseCloudMade(mf Manifest) error {
	if mf.ObjectStore == "" {
		return nil
	}
	return &Error{Kind: KindOther,
		Message: "このバックアップは、前の版のクラウド版（ファイルを Object Storage に置く環境）で作ったものです。添付ファイル・共有資料の中身が入っていないため、この PC へは戻せません。",
		Remedy:  "この PC で作ったバックアップ（外付けの媒体に保管したものなど）から戻してください。"}
}

// restoreSource は、復元・はじめての起動で取り出す元（前の形式の書庫・世代）。
type restoreSource interface {
	result() *VerifyResult
	// extractAll は、記録にあるものだけを dest へ出す（名前を確かめ、SHA-256 を照らしながら書く）
	extractAll(ctx context.Context, dest string) error
	Close()
}

func (o *openedArchive) result() *VerifyResult { return o.res }

func (o *openedArchive) extractAll(ctx context.Context, dest string) error {
	return extractListed(ctx, o, dest)
}

// preparePending は、作業領域へ展開し、戻すファイルを確かめてから、最後に印を付ける（途中で失敗したら片付ける）。
func preparePending(ctx context.Context, src restoreSource, pending string, info PendingRestoreInfo, check FileCheck) (err error) {
	if err := os.RemoveAll(pending); err != nil {
		return fmt.Errorf("復元の作業領域を片付けられません: %w", err)
	}
	if err := os.MkdirAll(pending, 0o700); err != nil {
		return dataWriteFailure("復元の作業領域を作る", err)
	}
	defer func() {
		if err != nil {
			_ = os.RemoveAll(pending)
		}
	}()
	dirs := []string{"database", "extras"}
	if info.ReplaceAttachments {
		dirs = append(dirs, "attachments")
	}
	if info.ReplaceShared {
		dirs = append(dirs, "shared-documents")
	}
	if info.ReplaceMail {
		dirs = append(dirs, "mail-attachments")
	}
	for _, d := range dirs {
		if err := os.MkdirAll(filepath.Join(pending, d), 0o700); err != nil {
			return dataWriteFailure("復元の作業領域を作る", err)
		}
	}
	if err := src.extractAll(ctx, pending); err != nil {
		return err
	}
	if check != nil {
		for _, d := range []string{"attachments", "shared-documents", "mail-attachments"} {
			p := filepath.Join(pending, d)
			if st, serr := os.Stat(p); serr != nil || !st.IsDir() {
				continue
			}
			if cerr := check(ctx, p); cerr != nil {
				return &Error{Kind: KindBroken, Err: cerr,
					Message: "戻すファイルを確かめると問題があったため、復元を中止しました。",
					Remedy:  "ほかのバックアップから戻してください。"}
			}
		}
	}
	raw, err := json.MarshalIndent(info, "", "  ")
	if err != nil {
		return err
	}
	// 最後に印を付ける（印の無い作業領域は、次の片付けで消す）。書きかけの印を残さない（一時ファイルに書いて同期してから名前を付ける）
	return writeFileAtomic(filepath.Join(pending, pendingMarkFile), raw)
}

// extractListed は、内容の記録にあるものだけを展開する（名前を確かめ、SHA-256 を照らしながら書く）。
func extractListed(ctx context.Context, oa *openedArchive, dest string) error {
	mf := oa.res.Manifest
	type want struct{ entry, sum string }
	list := []want{{dbEntryName, mf.DatabaseSHA256}}
	if !mf.DatabaseOnly {
		for rel, sum := range mf.Attachments {
			list = append(list, want{attachPrefix + rel, sum})
		}
		for rel, sum := range mf.SharedDocuments {
			list = append(list, want{sharedDocPrefix + rel, sum})
		}
		for rel, sum := range mf.MailAttachments {
			list = append(list, want{mailAttachPrefix + rel, sum})
		}
	}
	for n, x := range mf.Extras {
		list = append(list, want{extrasPrefix + n, x.SHA256})
	}
	sort.Slice(list, func(i, j int) bool { return list[i].entry < list[j].entry })
	absDest, err := filepath.Abs(dest)
	if err != nil {
		return err
	}
	for _, w := range list {
		if err := ctx.Err(); err != nil {
			return err
		}
		f := oa.files[w.entry]
		if f == nil {
			return &Error{Kind: KindBroken, Message: "書庫に " + w.entry + " が入っていません。"}
		}
		if err := safeEntryPath(w.entry); err != nil {
			return &Error{Kind: KindBroken, Message: err.Error()}
		}
		target := filepath.Join(absDest, filepath.FromSlash(w.entry))
		if !within(target, absDest) || samePath(target, absDest) {
			return &Error{Kind: KindBroken, Message: "書庫に展開できない名前があります: " + w.entry}
		}
		if err := extractOne(f, target, w.sum); err != nil {
			return err
		}
	}
	return nil
}

// taggedReader は、読み取りの誤り（書庫が壊れている）と、書き込みの誤り（空きが無いなど）を分けるため、読み取りの誤りを覚える。
type taggedReader struct {
	r   io.Reader
	err error
}

func (t *taggedReader) Read(p []byte) (int, error) {
	n, err := t.r.Read(p)
	if err != nil && err != io.EOF {
		t.err = err
	}
	return n, err
}

// extractOne は、書庫の中のファイル 1 つを書き出し、SHA-256 を照らす。
func extractOne(f *zip.File, target, want string) error {
	if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
		return dataWriteFailure("業務データの場所に展開する", err)
	}
	rc, err := f.Open()
	if err != nil {
		return &Error{Kind: KindBroken, Message: "書庫の " + f.Name + " を読めません（壊れている可能性があります）。"}
	}
	defer func() { _ = rc.Close() }()
	out, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return dataWriteFailure("業務データの場所に展開する", err)
	}
	tr := &taggedReader{r: rc}
	h := sha256.New()
	_, cerr := io.Copy(io.MultiWriter(out, h), tr)
	serr := out.Sync()
	clerr := out.Close()
	switch {
	case tr.err != nil:
		return &Error{Kind: KindBroken, Message: "書庫の " + f.Name + " を最後まで読めません（壊れている可能性があります）。"}
	case cerr != nil || serr != nil || clerr != nil:
		return dataWriteFailure("業務データの場所に展開する", errors.Join(cerr, serr, clerr))
	case hex.EncodeToString(h.Sum(nil)) != want:
		return &Error{Kind: KindBroken, Message: "書庫の " + f.Name + " が記録（SHA-256）と違います。"}
	}
	return nil
}

// writeFileSync は、ファイルを書いて同期する。
func writeFileSync(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, werr := f.Write(data)
	serr := f.Sync()
	cerr := f.Close()
	return errors.Join(werr, serr, cerr)
}

// HasPendingRestore は復元待ちがあるかを返す。
func (m *Manager) HasPendingRestore() bool { return HasPendingRestoreAt(m.dataDir) }

// PendingRestore は、準備した復元の中身を返す（無ければ nil）。
func (m *Manager) PendingRestore() *PendingRestoreInfo {
	info, ok := readPendingInfo(m.pendingDir())
	if !ok {
		return nil
	}
	return &info
}

// CancelPendingRestore は保留中の復元を取り消す。
func (m *Manager) CancelPendingRestore() error {
	m.opMu.Lock()
	defer m.opMu.Unlock()
	return os.RemoveAll(m.pendingDir())
}

// CancelPendingRestoreAt は、業務データの場所の準備した復元を取り消す（Manager を作る前・はじめての起動で使う）。
func CancelPendingRestoreAt(dataDir string) error {
	return os.RemoveAll(filepath.Join(dataDir, pendingDirName))
}

// readPendingInfo は、作業領域の印を読む（前の版の印は、名前と日時の 2 行）。
func readPendingInfo(pending string) (PendingRestoreInfo, bool) {
	raw, err := os.ReadFile(filepath.Join(pending, pendingMarkFile))
	if err != nil {
		return PendingRestoreInfo{}, false
	}
	var info PendingRestoreInfo
	if json.Unmarshal(raw, &info) == nil && info.Archive != "" {
		return info, true
	}
	lines := strings.SplitN(strings.TrimSpace(string(raw)), "\n", 2)
	// 前の版の印は、1 行目がバックアップの名前。そうでなければ（書きかけの印など）使わない
	if !isArchiveName(strings.TrimSpace(lines[0])) {
		slog.Warn("復元の作業領域の印を読めません。この復元は使いません", "mark", filepath.Join(pending, pendingMarkFile))
		return PendingRestoreInfo{}, false
	}
	info = PendingRestoreInfo{Archive: strings.TrimSpace(lines[0]), Legacy: true}
	info.ReplaceAttachments = dirExists(filepath.Join(pending, "attachments"))
	info.ReplaceShared = dirExists(filepath.Join(pending, "shared-documents"))
	info.ReplaceMail = dirExists(filepath.Join(pending, "mail-attachments"))
	return info, true
}

// PendingExtraPath は、準備した復元の中の DB の外のファイル（採番の控えなど）の場所を返す（無ければ空）。
// 起動の組み立てで、復元を適用する前に、採番の控えを合わせるために使う。
func PendingExtraPath(dataDir, name string) string {
	if !HasPendingRestoreAt(dataDir) {
		return ""
	}
	p := filepath.Join(dataDir, pendingDirName, "extras", name)
	if st, err := os.Stat(p); err == nil && !st.IsDir() {
		return p
	}
	return ""
}

// ---------------------------------------------------------------------------
// はじめての起動の「バックアップから始める」
// ---------------------------------------------------------------------------

// StartOptions は、はじめての起動の「バックアップから始める」の指定。
type StartOptions struct {
	// ArchivePath は、選んだバックアップのファイル（外付けの媒体など。ドライブ名から始まる場所）
	ArchivePath      string
	Passphrase       string
	AcceptUnverified bool
	// DataDir は、決めた業務データの場所（新しい・空のフォルダ）。ここの restore-pending へ展開する
	DataDir          string
	RestoreFileCheck FileCheck
	MaxExtractBytes  int64
	// FreeBytes は空き容量を調べる（nil ならこの PC）
	FreeBytes func(string) (uint64, error)
}

// PrepareStartFromBackup は、はじめての起動で、決めた業務データの場所へバックアップを展開して確かめ、印を付ける
// （このあと、いつもの起動が DB を開く前に ApplyPendingRestoreDirs で置く）。失敗したら、展開したものを片付ける。
// 元の PC 固有のパス（データの場所・保存先の決め）は使わない（起動の組み立てで、この PC に無い保存先の決めを既定に戻す）。
func PrepareStartFromBackup(ctx context.Context, o StartOptions) (*RestorePrepared, error) {
	p, err := checkArchivePath(o.ArchivePath)
	if err != nil {
		return nil, err
	}
	if o.FreeBytes == nil {
		o.FreeBytes = fsinfo.FreeBytes
	}
	if o.MaxExtractBytes <= 0 {
		o.MaxExtractBytes = defaultMaxExtract
	}
	created, err := makeDirs(o.DataDir)
	if err != nil {
		return nil, dataWriteFailure("業務データの場所を作る", err)
	}
	ok := false
	defer func() {
		if !ok && len(created) > 0 {
			// 作ったフォルダ（親も）は片付ける（空のフォルダを選び直せるように）
			_ = os.RemoveAll(o.DataDir)
			removeCreated(created)
		}
	}()
	var src restoreSource
	if base := filepath.Base(p); isGenName(base) {
		// 世代（外付けの媒体の gyomu-store）。すべての塊を開いて中身の SHA-256 まで確かめてから展開する
		g, err := openGen(ctx, openStore(filepath.Dir(p)), base, genOpen{passphrase: o.Passphrase, maxExtract: o.MaxExtractBytes,
			maxSchema: latestSchema(), dataDir: o.DataDir, deep: true, keys: newKeyCache()})
		if err != nil {
			return nil, err
		}
		src = g
	} else {
		work, err := os.MkdirTemp(o.DataDir, workPrefix)
		if err != nil {
			return nil, dataWriteFailure("作業領域を作る", err)
		}
		defer func() { _ = os.RemoveAll(work) }()
		oa, err := inspectArchive(ctx, p, inspectOptions{
			passphrase: o.Passphrase, work: work, maxExtract: o.MaxExtractBytes, maxSchema: latestSchema(),
			freeBytes: o.FreeBytes, dataDir: o.DataDir,
		})
		if err != nil {
			return nil, err
		}
		src = oa
	}
	defer src.Close()
	res := src.result()
	if err := checkUsable(res, o.AcceptUnverified); err != nil {
		return nil, err
	}
	if err := refuseCloudMade(res.Manifest); err != nil {
		return nil, err
	}
	if res.Manifest.DatabaseOnly {
		return nil, &Error{Kind: KindInvalid, Message: "データベースだけのバックアップ（前の版で作った、AI の変更の直前の写し）からは始められません。",
			Remedy: "ふだんのバックアップ（backup- で始まるファイル）を選んでください。"}
	}
	if free, err := o.FreeBytes(o.DataDir); err == nil && free < uint64(res.EntryBytes+workReserve) {
		return nil, &Error{Kind: KindNoSpace,
			Message: fmt.Sprintf("業務データの場所の空きが足りません（要る空き %s・空き %s）。", humanBytes(uint64(res.EntryBytes+workReserve)), humanBytes(free)),
			Remedy:  "空きの多いドライブを業務データの場所に選んでください。"}
	}
	info := pendingInfoFrom(res, "")
	info.StartFromBackup = true
	pending := filepath.Join(o.DataDir, pendingDirName)
	if err := preparePending(ctx, src, pending, info, o.RestoreFileCheck); err != nil {
		return nil, err
	}
	ok = true
	return &RestorePrepared{PendingDir: pending, RestartRequired: true, Authenticity: res.Authenticity, Manifest: res.Manifest}, nil
}

// ---------------------------------------------------------------------------
// 適用（次の起動で、DB を開く前）
// ---------------------------------------------------------------------------

// RestoreDirs は、復元で入れ替えるフォルダ（添付ファイル・共有資料・社内メールの添付）。
type RestoreDirs struct {
	Attachments     string
	SharedDocuments string
	// MailAttachments は社内メールの添付。空なら入れ替えない
	MailAttachments string
}

// RestoreResult は、復元の適用の結果（起動のあとで、操作履歴・お知らせ・画面に出す）。
type RestoreResult struct {
	At      string `json:"at"`
	Archive string `json:"archive"`
	SHA256  string `json:"sha256,omitempty"`
	OK      bool   `json:"ok"`
	// RolledBack は、確かめに通らなかった・起動できなかったため、復元の前のデータに戻したこと
	RolledBack   bool     `json:"rolled_back"`
	Message      string   `json:"message"`
	Problems     []string `json:"problems,omitempty"`
	Steps        []string `json:"steps,omitempty"`
	SafetyBackup string   `json:"safety_backup,omitempty"`
	// AsideSuffix は、置く前のデータを残した名前の末尾（手作業で戻すときに使う。例: .replaced-20260915-220000）
	AsideSuffix   string `json:"aside_suffix,omitempty"`
	SourceDataDir string `json:"source_data_dir,omitempty"`
	// OtherPlace は、別の PC・別の業務データの場所で作ったバックアップから戻したこと
	OtherPlace      bool             `json:"other_place"`
	StartFromBackup bool             `json:"start_from_backup,omitempty"`
	DatabaseOnly    bool             `json:"database_only,omitempty"`
	Authenticity    string           `json:"authenticity,omitempty"`
	Counts          map[string]int64 `json:"counts,omitempty"`
	// Compared は、置いたあとに記録と比べて一致したもの（件数・ファイルの数。確かめに通ったときだけ）
	Compared *RestoreComparison `json:"compared,omitempty"`
	// FailedStep は、復元の案内の手順のどこで通らなかったか（FailedAt…。通らず戻したときだけ）
	FailedStep string `json:"failed_step,omitempty"`
	// StartConfirmed は、戻したデータでふつうに起動できることを確かめたこと（起動の組み立てが、DB を開けたあとに付ける）
	StartConfirmed bool `json:"start_confirmed,omitempty"`
}

// 復元の案内の手順で、通らなかったところ（RestoreResult.FailedStep）。
const (
	// FailedAtRestore は、置く途中（名前を変えて残す・置く・途中で止まった）
	FailedAtRestore = "restore"
	// FailedAtCompare は、置いたあとの確かめ（整合性・表ごとの件数・ファイルの数が記録と違う）
	FailedAtCompare = "compare"
	// FailedAtStartCheck は、戻したデータで起動できなかった（DB の移行の失敗など）
	FailedAtStartCheck = "start_check"
)

// journalItem は、適用で動かすもの 1 つ。
type journalItem struct {
	Label string `json:"label"`
	Live  string `json:"live"`
	// Src は、置くもの（作業領域の中）。空なら置かない（WAL・SHM）
	Src string `json:"src,omitempty"`
	// Aside は、置く前のものを残す場所（空なら、置く前には無かった）。Moved は、残し終えたこと
	Aside string `json:"aside,omitempty"`
	Moved bool   `json:"moved"`
	// Placed は、置き終えたこと
	Placed bool `json:"placed"`
	// Transient は WAL・SHM（DB を置いたあとは、戻すときに必ず片付ける。古いジャーナルを別の DB に当てないため。
	// DB を置く前のものは、元の DB のものなので触らない）
	Transient bool `json:"transient,omitempty"`
	// Main は DB 本体。EmptyDir は、置く前は空のフォルダだったこと（残さずに消し、戻すときは作り直す）
	Main     bool `json:"main,omitempty"`
	EmptyDir bool `json:"empty_dir,omitempty"`
}

// restoreJournal は、適用の手順の記録（restore-journal.json）。
type restoreJournal struct {
	Version int    `json:"version"`
	State   string `json:"state"`
	Stamp   string `json:"stamp"`
	// Archive・StartFromBackup は、途中で止まったときの知らせに使う
	Archive         string         `json:"archive,omitempty"`
	StartFromBackup bool           `json:"start_from_backup,omitempty"`
	Items           []journalItem  `json:"items"`
	Result          *RestoreResult `json:"result,omitempty"`
}

// ApplyPendingRestore は保留中の復元を適用する（添付ファイルだけを入れ替える。共有資料も入れ替えるときは ApplyPendingRestoreDirs）。
func ApplyPendingRestore(dataDir, dbPath, attachmentDir string) (*RestoreResult, error) {
	return ApplyPendingRestoreDirs(dataDir, dbPath, RestoreDirs{Attachments: attachmentDir})
}

// ApplyPendingRestoreDirs は、保留中の復元を適用する（データベースを開く前に呼ぶ。開いたあとでは差し替えられない）。
//   - 保留が無ければ (nil, nil)
//   - 置いて確かめられたら OK（そのあと起動を確かめて FinishAppliedRestore・起動できなければ RollbackAppliedRestore）
//   - 確かめに通らなければ、置く前のデータに戻して RolledBack（誤りは返さない。起動は続けられる）
//   - 戻すこともできなければ誤りを返す（起動を止める。手作業の戻し方を誤りの文に書く）
func ApplyPendingRestoreDirs(dataDir, dbPath string, dirs RestoreDirs) (*RestoreResult, error) {
	j, err := readJournal(dataDir)
	if err != nil {
		return nil, fmt.Errorf("復元の手順の記録（%s）を読めません。データは消していません: %w", journalPath(dataDir), err)
	}
	if j != nil && (j.State == stateApplying || j.State == stateRollingBack) {
		// 前の起動が、適用・戻しの途中で止まっていた（停電・窓を閉じた など）。置く前のデータに戻す（やり直さない）
		return recoverInterrupted(dataDir, j)
	}

	pending := filepath.Join(dataDir, pendingDirName)
	info, ok := readPendingInfo(pending)
	if !ok {
		return nil, nil
	}
	res := &RestoreResult{
		At: timeutil.NowString(), Archive: info.Archive, SHA256: info.SHA256, SafetyBackup: info.SafetyBackup,
		SourceDataDir: info.SourceDataDir, Authenticity: info.Authenticity, Counts: info.Counts,
		StartFromBackup: info.StartFromBackup, DatabaseOnly: info.DatabaseOnly,
	}
	// 別の PC から戻したか（場所が同じでも、はじめての起動の「バックアップから始める」や、この PC の鍵ではない署名なら別の PC）
	res.OtherPlace = info.StartFromBackup || info.OtherPlace || (info.SourceDataDir != "" && !samePath(info.SourceDataDir, dataDir))
	abandon := func(problem string) (*RestoreResult, error) {
		_ = os.RemoveAll(pending)
		res.RolledBack = true
		if res.FailedStep == "" {
			res.FailedStep = FailedAtRestore
		}
		res.Problems = append(res.Problems, problem)
		res.Message = "バックアップ「" + info.Archive + "」からの復元を中止しました（データは復元の前のままです。業務はそのまま続けられます）。"
		return res, nil
	}
	srcDB := filepath.Join(pending, filepath.FromSlash(dbEntryName))
	if !isFile(srcDB) {
		return abandon("復元用のデータベースが作業領域にありません。")
	}

	stamp := stampNow()
	all := []journalItem{
		{Label: "データベース", Live: dbPath, Src: srcDB, Main: true},
		{Label: "データベースの WAL", Live: dbPath + "-wal", Transient: true},
		{Label: "データベースの SHM", Live: dbPath + "-shm", Transient: true},
	}
	if info.ReplaceAttachments && dirs.Attachments != "" {
		all = append(all, journalItem{Label: "添付ファイル", Live: dirs.Attachments, Src: filepath.Join(pending, "attachments")})
	}
	if info.ReplaceShared && dirs.SharedDocuments != "" {
		all = append(all, journalItem{Label: "共有資料", Live: dirs.SharedDocuments, Src: filepath.Join(pending, "shared-documents")})
	}
	if info.ReplaceMail && dirs.MailAttachments != "" {
		all = append(all, journalItem{Label: "社内メールの添付", Live: dirs.MailAttachments, Src: filepath.Join(pending, "mail-attachments")})
	}
	var items []journalItem
	for _, it := range all {
		if it.Src != "" && !exists(it.Src) {
			continue // 作業領域に無いもの（前の版の印で、共有資料が入っていなかった など）は置かない
		}
		switch {
		case !exists(it.Live):
		case isEmptyDir(it.Live):
			it.EmptyDir = true // 空のフォルダは残さない（新しい PC の「バックアップから始める」など）
		default:
			it.Aside = it.Live + asideMarker + stamp
		}
		items = append(items, it)
	}
	j = &restoreJournal{Version: 1, State: stateApplying, Stamp: stamp, Archive: info.Archive, StartFromBackup: info.StartFromBackup, Items: items}
	if err := writeJournal(dataDir, j); err != nil {
		return abandon("手順の記録（" + journalName + "）を書けないため、復元しませんでした: " + err.Error())
	}
	// 印を先に消す（置いたあとで作業領域を片付けられなくても、同じ復元を次の起動でもう一度置かないため。要るものは、手順の記録と info にある）
	if err := os.Remove(filepath.Join(pending, pendingMarkFile)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		_ = removeJournal(dataDir)
		return abandon("作業領域の印（" + pendingMarkFile + "）を片付けられないため、復元しませんでした: " + err.Error())
	}
	fail := func(problem string) (*RestoreResult, error) {
		// 戻している途中と記録してから戻す（途中で止まっても、次の起動で続きから戻す）
		j.State = stateRollingBack
		if err := writeJournal(dataDir, j); err != nil {
			slog.Warn("復元の手順の記録を書き直せませんでした", "error", err)
		}
		if err := rollbackItems(j.Items); err != nil {
			return nil, manualError(dataDir, j, err)
		}
		_ = removeJournal(dataDir)
		return abandon(problem)
	}

	// 1) いまのものの名前を変えて残す（空のフォルダは消す）
	for i := range j.Items {
		it := &j.Items[i]
		switch {
		case it.EmptyDir:
			if err := os.Remove(it.Live); err != nil {
				return fail(fmt.Sprintf("いまの%s（空のフォルダ）を片付けられません: %v", it.Label, err))
			}
		case it.Aside != "":
			if err := renameRetry(it.Live, it.Aside); err != nil {
				return fail(fmt.Sprintf("いまの%sの名前を変えて残せません（ほかのプログラムが開いている可能性があります）: %v", it.Label, err))
			}
			res.Steps = append(res.Steps, fmt.Sprintf("いまの%sを %s に残しました", it.Label, filepath.Base(it.Aside)))
		default:
			continue
		}
		it.Moved = true
		_ = writeJournal(dataDir, j)
	}
	// 2) 置く
	for i := range j.Items {
		it := &j.Items[i]
		if it.Src == "" {
			continue
		}
		if err := placeFromPending(it.Src, it.Live); err != nil {
			_ = os.RemoveAll(it.Live) // 置く途中のもの（写しの途中で止まったもの）を残さない。元のものは残してある
			return fail(fmt.Sprintf("%sを置けません: %v", it.Label, err))
		}
		it.Placed = true
		_ = writeJournal(dataDir, j)
	}
	// 3) 確かめる（整合性・件数・ファイルの数）
	if problems := verifyPlaced(dbPath, info, dirs); len(problems) > 0 {
		res.FailedStep = FailedAtCompare
		r, err := fail("復元したデータを確かめると問題がありました: " + strings.Join(problems, " "))
		if r != nil {
			r.Message = "復元したデータを確かめると問題があったため、復元の前のデータに戻しました（業務はそのまま続けられます）。"
		}
		return r, err
	}
	res.OK = true
	res.Compared = comparisonOf(info, dirs)
	res.AsideSuffix = asideMarker + stamp
	res.Message = "バックアップ「" + info.Archive + "」から復元しました。"
	res.Steps = append(res.Steps, "整合性（integrity_check）と、表ごとの件数・ファイルの数を確かめました")
	j.State, j.Result = stateApplied, res
	if err := writeJournal(dataDir, j); err != nil {
		slog.Warn("復元の手順の記録を書き直せませんでした", "error", err)
	}
	if err := os.RemoveAll(pending); err != nil {
		res.Steps = append(res.Steps, "作業領域（"+pending+"）を片付けられませんでした: "+err.Error())
	}
	return res, nil
}

// placeFromPending は、作業領域のものを置く（同じドライブなら名前の付け替え。できなければ写す）。
func placeFromPending(src, live string) error {
	if err := os.MkdirAll(filepath.Dir(live), 0o700); err != nil {
		return err
	}
	if err := renameRetry(src, live); err == nil {
		return nil
	}
	st, err := os.Stat(src)
	if err != nil {
		return err
	}
	if st.IsDir() {
		return copyDir(src, live)
	}
	return copyFile(src, live)
}

// verifyPlaced は、置いたものを確かめる（DB の整合性と版・表ごとの件数・ファイルの数）。問題を返す。
func verifyPlaced(dbPath string, info PendingRestoreInfo, dirs RestoreDirs) []string {
	ctx := context.Background()
	var problems []string
	ci, err := store.VerifyCopy(ctx, dbPath)
	if err != nil {
		return append(problems, "データベース: "+err.Error())
	}
	if info.SchemaVersion > 0 && ci.SchemaVersion != info.SchemaVersion {
		problems = append(problems, fmt.Sprintf("データベースの版が記録と違います（記録 %d・戻したもの %d）。", info.SchemaVersion, ci.SchemaVersion))
	}
	if len(info.Counts) > 0 {
		c, err := openReadOnly(dbPath)
		if err != nil {
			return append(problems, "データベースの件数を数えられません: "+err.Error())
		}
		got, err := countRows(ctx, c)
		_ = c.Close()
		if err != nil {
			return append(problems, err.Error())
		}
		problems = append(problems, compareCounts(info.Counts, got)...)
	}
	if !info.Legacy && info.ReplaceAttachments && dirs.Attachments != "" {
		if n := countFiles(dirs.Attachments); n != info.AttachmentCount {
			problems = append(problems, fmt.Sprintf("添付ファイルの数が記録と違います（記録 %d・戻したもの %d）。", info.AttachmentCount, n))
		}
	}
	if !info.Legacy && info.ReplaceShared && dirs.SharedDocuments != "" {
		if n := countFiles(dirs.SharedDocuments); n != info.SharedDocumentCount {
			problems = append(problems, fmt.Sprintf("共有資料のファイルの数が記録と違います（記録 %d・戻したもの %d）。", info.SharedDocumentCount, n))
		}
	}
	if !info.Legacy && info.ReplaceMail && dirs.MailAttachments != "" {
		if n := countFiles(dirs.MailAttachments); n != info.MailAttachmentCount {
			problems = append(problems, fmt.Sprintf("社内メールの添付の数が記録と違います（記録 %d・戻したもの %d）。", info.MailAttachmentCount, n))
		}
	}
	return problems
}

// compareCounts は、表ごとの件数を記録と比べて、違いを返す。
func compareCounts(want, got map[string]int64) []string {
	keys := make([]string, 0, len(want))
	for k := range want {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var out []string
	for _, k := range keys {
		g, ok := got[k]
		switch {
		case !ok:
			out = append(out, fmt.Sprintf("表「%s」がありません。", k))
		case g != want[k]:
			out = append(out, fmt.Sprintf("表「%s」の件数が記録と違います（記録 %d・戻したもの %d）。", k, want[k], g))
		}
	}
	return out
}

// countFiles は、フォルダの中のファイルの数（受け取りの途中の一時ファイル .incoming は数えない）。
func countFiles(dir string) int {
	n := 0
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if d.Name() == ".incoming" && p != dir {
				return filepath.SkipDir
			}
			return nil
		}
		n++
		return nil
	})
	return n
}

// rollbackItems は、置いたものを片付け、残したものを元の名前に戻す（後ろから）。
// 何をするかは、記録の印（Moved・Placed）ではなく、いまのファイルの有無で決める（何度くり返しても同じ結果になる。
// 改名のあと、印を書く前に止まっても戻せる）:
//   - 残した名前（Aside）にある: 元のものは、まだ残した名前のまま。いまの場所にあるもの（置いたもの・置く途中のもの・
//     置いた DB の WAL・SHM）を片付けてから、元の名前に戻す
//   - 残した名前に無い（元のものがあった）: 元のものは、いまの場所にある（まだ動かしていない・戻し終えた）ので触らない
//     （置く前の DB の WAL・SHM もここで守られる。消すと書き戻していない取引が失われる）
//   - 元は空のフォルダ: 中に何かあれば置いたものなので片付け、無ければ空のフォルダを作り直す
//   - 元は無かった: いまの場所にあるものは、置いたもの（か、置いた DB の WAL・SHM）なので片付ける
func rollbackItems(items []journalItem) error {
	var errs []error
	for i := len(items) - 1; i >= 0; i-- {
		it := items[i]
		switch {
		case it.Aside != "":
			if !exists(it.Aside) {
				continue
			}
			if err := removeIfExists(it.Live); err != nil {
				errs = append(errs, fmt.Errorf("%s を片付けられません: %w", it.Live, err))
				continue
			}
			if err := renameRetry(it.Aside, it.Live); err != nil {
				errs = append(errs, fmt.Errorf("%s を %s に戻せません: %w", it.Aside, filepath.Base(it.Live), err))
			}
		case it.EmptyDir:
			if exists(it.Live) && !isEmptyDir(it.Live) {
				if err := os.RemoveAll(it.Live); err != nil {
					errs = append(errs, fmt.Errorf("%s を片付けられません: %w", it.Live, err))
					continue
				}
			}
			if !exists(it.Live) {
				if err := os.MkdirAll(it.Live, 0o700); err != nil {
					errs = append(errs, fmt.Errorf("%s を作り直せません: %w", it.Live, err))
				}
			}
		default:
			if err := removeIfExists(it.Live); err != nil {
				errs = append(errs, fmt.Errorf("%s を片付けられません: %w", it.Live, err))
			}
		}
	}
	return errors.Join(errs...)
}

// removeIfExists は、あれば消す（フォルダは中身ごと）。
func removeIfExists(p string) error {
	if !exists(p) {
		return nil
	}
	return os.RemoveAll(p)
}

// isEmptyDir は、空のフォルダかを返す。
func isEmptyDir(p string) bool {
	entries, err := os.ReadDir(p)
	return err == nil && len(entries) == 0
}

// manualError は、自動では戻せなかったときの、手作業の戻し方を書いた誤り（起動を止める）。
// 並べるのは、いまのファイルの有無から見て、まだ要ることだけ（戻し終えたものに触らせない）。
func manualError(dataDir string, j *restoreJournal, cause error) error {
	var b strings.Builder
	b.WriteString("バックアップからの復元の途中で失敗し、復元の前のデータにも自動では戻せませんでした（" + cause.Error() + "）。データは消していません。\n")
	b.WriteString("  もう一度起動すると、自動でもう一度戻すことを試します（ほかのプログラム〔エクスプローラー・ウイルス対策など〕がファイルを開いていると失敗します）。\n")
	b.WriteString("  それでも止まるときは、アプリを止めたまま、業務データの場所で次のとおり名前を戻してから、起動し直してください:\n")
	for _, it := range j.Items {
		switch {
		case it.Aside != "" && exists(it.Aside):
			if exists(it.Live) {
				fmt.Fprintf(&b, "  - %s を別の名前に変えてから（復元の途中のもの）、%s の名前を %s に戻す\n", it.Live, it.Aside, filepath.Base(it.Live))
			} else {
				fmt.Fprintf(&b, "  - %s の名前を %s に戻す\n", it.Aside, filepath.Base(it.Live))
			}
		case it.Aside != "":
			// 元のものは、いまの場所にある（触らない）
		case it.EmptyDir:
			if exists(it.Live) && !isEmptyDir(it.Live) {
				fmt.Fprintf(&b, "  - %s を別の名前に変えてから（復元の途中のもの）、同じ名前の空のフォルダを作る\n", it.Live)
			} else if !exists(it.Live) {
				fmt.Fprintf(&b, "  - %s という名前の空のフォルダを作る\n", it.Live)
			}
		case exists(it.Live):
			fmt.Fprintf(&b, "  - %s を別の名前に変える（復元の前には無かったもの）\n", it.Live)
		}
	}
	fmt.Fprintf(&b, "  - 終わったら %s を消す", journalPath(dataDir))
	return errors.New(b.String())
}

// HasAppliedRestore は、復元を置いて確かめたが、まだ起動を確かめていないこと（FinishAppliedRestore の前）を返す。
func HasAppliedRestore(dataDir string) bool {
	j, err := readJournal(dataDir)
	return err == nil && j != nil && j.State == stateApplied
}

// RollbackAppliedRestore は、復元したデータで起動できなかったとき（DB の移行の失敗など）、復元の前のデータに戻す
// （DB を閉じてから呼ぶ）。戻せたら、その結果を返す。
func RollbackAppliedRestore(dataDir, reason string) (*RestoreResult, error) {
	j, err := readJournal(dataDir)
	if err != nil {
		return nil, fmt.Errorf("復元の手順の記録（%s）を読めません: %w", journalPath(dataDir), err)
	}
	if j == nil || j.State != stateApplied {
		return nil, errors.New("戻せる復元がありません")
	}
	// 戻している途中と記録してから戻す（途中で止まっても、次の起動で続きから戻す。戻しかけのデータのまま開かない）
	j.State = stateRollingBack
	if err := writeJournal(dataDir, j); err != nil {
		slog.Warn("復元の手順の記録を書き直せませんでした", "error", err)
	}
	if err := rollbackItems(j.Items); err != nil {
		return nil, manualError(dataDir, j, err)
	}
	_ = removeJournal(dataDir)
	res := &RestoreResult{At: timeutil.NowString()}
	if j.Result != nil {
		r := *j.Result
		res = &r
	}
	res.OK, res.RolledBack, res.AsideSuffix, res.FailedStep = false, true, "", FailedAtStartCheck
	res.Problems = append(res.Problems, reason)
	res.Message = "復元したデータで起動できなかったため、復元の前のデータに戻しました（業務はそのまま続けられます）。"
	return res, nil
}

// FinishAppliedRestore は、復元したデータで起動できたあとに、手順の記録を片付ける
// （置く前のデータ〔.replaced-<日時>〕は、手作業で戻せるように残す）。
func FinishAppliedRestore(dataDir string) error {
	j, err := readJournal(dataDir)
	if err != nil || j == nil || j.State != stateApplied {
		return err
	}
	return removeJournal(dataDir)
}

func journalPath(dataDir string) string { return filepath.Join(dataDir, journalName) }

func readJournal(dataDir string) (*restoreJournal, error) {
	raw, err := os.ReadFile(journalPath(dataDir))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var j restoreJournal
	if err := json.Unmarshal(raw, &j); err != nil {
		return nil, err
	}
	return &j, nil
}

// writeJournal は、手順の記録を書く（一時ファイルに書いて同期してから置き換える）。
func writeJournal(dataDir string, j *restoreJournal) error {
	raw, err := json.MarshalIndent(j, "", "  ")
	if err != nil {
		return err
	}
	tmp := journalPath(dataDir) + ".tmp-" + randomHex(4)
	if err := writeFileSync(tmp, raw); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, journalPath(dataDir)); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

func removeJournal(dataDir string) error {
	err := os.Remove(journalPath(dataDir))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

func exists(p string) bool {
	_, err := os.Lstat(p)
	return err == nil
}

func isFile(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}

func dirExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.IsDir()
}

// writeFileAtomic は、一時ファイルに書いて同期してから名前を付ける（書きかけのファイルを残さない）。
func writeFileAtomic(path string, data []byte) error {
	tmp := path + ".tmp-" + randomHex(4)
	if err := writeFileSync(tmp, data); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// HasInterruptedRestoreAt は、復元の適用・戻しの途中で止まった記録があるかを返す（記録を読めないときも true。安全の側）。
func HasInterruptedRestoreAt(dataDir string) bool {
	j, err := readJournal(dataDir)
	return err != nil || (j != nil && (j.State == stateApplying || j.State == stateRollingBack))
}

// RecoverInterruptedRestore は、前の起動で、復元の適用・戻しの途中で止まっていたら（停電・窓を閉じた など）、置く前のデータに戻す
// （無ければ nil, nil）。業務データの保存場所を確かめる前に呼ぶ（DB の名前を変えて残したところで止まると、DB が無いように見えるため）。
func RecoverInterruptedRestore(dataDir string) (*RestoreResult, error) {
	j, err := readJournal(dataDir)
	if err != nil {
		return nil, fmt.Errorf("復元の手順の記録（%s）を読めません。データは消していません: %w", journalPath(dataDir), err)
	}
	if j == nil || (j.State != stateApplying && j.State != stateRollingBack) {
		return nil, nil
	}
	return recoverInterrupted(dataDir, j)
}

// recoverInterrupted は、途中で止まった適用・戻しを、置く前のデータに戻して片付ける（何度くり返しても同じ結果）。
// 途中で止まった復元はやり直さない（作業領域の中身は、置くときに動かしてあり、全部はそろっていないため）。準備した作業領域も片付ける。
func recoverInterrupted(dataDir string, j *restoreJournal) (*RestoreResult, error) {
	if j.State != stateRollingBack {
		j.State = stateRollingBack
		if err := writeJournal(dataDir, j); err != nil {
			slog.Warn("復元の手順の記録を書き直せませんでした", "error", err)
		}
	}
	if err := rollbackItems(j.Items); err != nil {
		return nil, manualError(dataDir, j, err)
	}
	if err := removeJournal(dataDir); err != nil {
		slog.Warn("復元の手順の記録を片付けられませんでした", "error", err)
	}
	_ = os.RemoveAll(filepath.Join(dataDir, pendingDirName))
	res := &RestoreResult{At: timeutil.NowString(), Archive: j.Archive, StartFromBackup: j.StartFromBackup}
	if j.Result != nil {
		r := *j.Result
		res = &r
	}
	res.OK, res.RolledBack, res.AsideSuffix, res.FailedStep = false, true, "", FailedAtRestore
	res.Problems = append(res.Problems, "前の起動で、復元（または復元の前のデータへの戻し）の途中で止まっていました（停電・アプリの窓を閉じた など）。")
	res.Message = "前の起動で、復元の途中で止まっていたため、復元の前のデータに戻しました（業務はそのまま続けられます）。復元が要るときは、もう一度やり直してください。"
	slog.Warn("前の起動で、復元の途中で止まっていました。置く前のデータに戻しました", "archive", res.Archive)
	return res, nil
}

// TakeAppliedRestore は、置いて確かめたあと、前の起動が起動を確かめる前に止まっていた復元の記録を片付けて、その結果を返す（無ければ nil）。
// DB を開けたあとに呼ぶ（戻しはしない。結果を操作履歴と管理者へのお知らせに残すため）。
func TakeAppliedRestore(dataDir string) *RestoreResult {
	j, err := readJournal(dataDir)
	if err != nil || j == nil || j.State != stateApplied {
		return nil
	}
	if err := removeJournal(dataDir); err != nil {
		slog.Warn("復元の手順の記録を片付けられませんでした", "error", err)
		return nil
	}
	res := &RestoreResult{At: timeutil.NowString(), Archive: j.Archive, OK: true}
	if j.Result != nil {
		r := *j.Result
		res = &r
	}
	res.Steps = append(res.Steps, "前の起動で、復元したデータを置いて確かめたあと、起動を確かめる前に止まっていました。この起動で、復元したデータを開けることを確かめました。")
	return res
}
