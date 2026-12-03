package filescan

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"gyomu/app/internal/fsinfo"
	"gyomu/app/internal/store"
	"gyomu/app/internal/timeutil"
)

// 受け取りの経路（記録の channel）。
const (
	ChannelAttachment      = "attachment"
	ChannelDocument        = "document"
	ChannelDocumentVersion = "document_version"
	ChannelRestore         = "restore"
	// ChannelMail は社内メールの添付
	ChannelMail = "mail"
	// ChannelElectronicTransaction は電子取引データの元ファイル
	ChannelElectronicTransaction = "electronic_transaction"
	// ChannelCompanyLogo は、画面の左上に出す会社のロゴ画像
	ChannelCompanyLogo = "company_logo"
)

// ChannelLabel は経路の日本語の名前。
func ChannelLabel(c string) string {
	switch c {
	case ChannelAttachment:
		return "添付ファイル"
	case ChannelDocument:
		return "共有資料"
	case ChannelDocumentVersion:
		return "共有資料の新しい版"
	case ChannelRestore:
		return "バックアップから戻すファイル"
	case ChannelMail:
		return "社内メールの添付"
	case ChannelElectronicTransaction:
		return "電子取引データの元ファイル"
	case ChannelCompanyLogo:
		return "会社のロゴ画像"
	}
	return c
}

// DefaultTimeout は、1 回の検査の時間の上限の既定。
const DefaultTimeout = 60 * time.Second

// spaceReserve は、受け取ったあとも残しておく空き容量（DB・バックアップが書けなくならないように）。
const spaceReserve = 64 << 20

// realtimeName は、書き込み・読み込み・移動の時点でファイルを止めたもの（ウイルス対策ソフトのリアルタイム保護）の、記録の名前。
const realtimeName = "リアルタイム保護（ウイルス対策ソフト）"

// Intake は、受け取るファイルの共通の口。添付・共有資料（新規・新しい版）・API から直接送られたファイルは、
// すべてここを通る（バックアップから戻すファイルは CheckRestored で同じ決まりで確かめる）。
//
// 受け取ったファイルは、まず隔離の場所（業務データの保存場所の quarantine。HTTP では配らない・名前はランダム）に書き、
// 名前（二重の拡張子・見えない書式の文字）・大きさ・形式（拡張子・先頭の印・中の構成・圧縮ファイルの展開後の大きさ・
// マクロ・暗号化・PDF の中の仕掛け）を確かめてから、ウイルスの検査器で検査する。安全と分かったときだけ、
// 呼んだ側が正式な保存の場所へ移す（File.MoveTo）。見つかった・検査できない・時間切れ・検査器が止まっているときは受け付けず、
// 隔離の場所のファイルも消す（何も残さない）。結果は検査の記録（file_scan）に残し、受け付けなかったものは操作履歴にも残す。
type Intake struct {
	dir     string
	scanner Scanner
	timeout time.Duration
	limits  Limits
	rec     *recorder
	sem     chan struct{}

	// 試験で差し替える（容量不足・書き込みの失敗・リアルタイム保護の再現）
	free   func(path string) (uint64, error)
	create func(path string) (tempFile, error)

	mu    sync.Mutex
	probe *ProbeResult
}

// tempFile は受け取りの隔離のファイル（os.File が満たす）。
type tempFile interface {
	io.Writer
	io.Closer
	Sync() error
}

// Options は Intake の設定。
type Options struct {
	// Dir は隔離の場所（config.Config.QuarantineDir）
	Dir string
	// Scanner はウイルスの検査器。nil なら Unavailable（どのファイルも受け付けない）
	Scanner Scanner
	// Timeout は 1 回の検査の時間の上限（0 なら 60 秒）
	Timeout time.Duration
	// Limits は、圧縮ファイル・PDF の中を確かめる上限（nil なら DefaultLimits）
	Limits *Limits
	// DB は記録（file_scan・audit_log）を書く先。nil なら記録しない（DB を開く前の、復元の確かめなど）
	DB *store.DB
	// Concurrency は同時に動かす検査の数（0 なら 2）
	Concurrency int
}

// New は Intake を作る。
func New(o Options) *Intake {
	if o.Scanner == nil {
		o.Scanner = Unavailable{Reason: "ウイルスの検査器が組み立てられていません"}
	}
	if o.Timeout <= 0 {
		o.Timeout = DefaultTimeout
	}
	lim := DefaultLimits
	if o.Limits != nil {
		lim = *o.Limits
	}
	if o.Concurrency <= 0 {
		o.Concurrency = 2
	}
	in := &Intake{dir: o.Dir, scanner: o.Scanner, timeout: o.Timeout, limits: lim, sem: make(chan struct{}, o.Concurrency),
		free: fsinfo.FreeBytes,
		create: func(p string) (tempFile, error) {
			return os.OpenFile(p, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		}}
	if o.DB != nil {
		in.rec = newRecorder(o.DB)
	}
	return in
}

// Scanner は使っている検査器を返す。
func (in *Intake) Scanner() Scanner { return in.scanner }

// Timeout は 1 回の検査の時間の上限を返す。
func (in *Intake) Timeout() time.Duration { return in.timeout }

// Request は受け取り 1 件。
type Request struct {
	// Name は利用者が付けたファイル名（確かめて整えてから、表示とダウンロードの名前にだけ使う。パスには使わない）
	Name string
	// Body は中身（受け取りながら隔離の場所に書く。先にすべてをメモリに載せない）
	Body io.Reader
	// SizeHint は、分かっていれば送られてくる大きさ（上限と空き容量を先に確かめる。分からなければ 0）
	SizeHint int64
	// MaxBytes は 1 ファイルの上限
	MaxBytes int64
	// Policy は受け付ける形式の決まり
	Policy Policy
	// Channel は経路（Channel*）
	Channel string
	Actor   Actor
}

// File は、形式の確かめとウイルスの検査を通って、隔離の場所にあるファイル。
// 呼ぶ側は、正式な保存の場所へ移す（MoveTo）か、使わないなら消す（Discard）。
type File struct {
	// ID はファイル ID（ランダムな 32 文字。記録の file_id。正式な保存名にも使う）
	ID string
	// ScanID は検査の記録（file_scan）の番号（記録しないときは 0）。登録したら、同じトランザクションで Link を呼ぶ
	ScanID int64
	// Name は整えたファイル名（表示とダウンロードの名前）
	Name   string
	Ext    string
	Format Format
	Size   int64
	SHA256 string

	path string
	in   *Intake
	rec  Record
	done bool
}

// Receive は、ファイルを 1 つ受け取って確かめる。受け付けられないときは、理由のエラーを返し、何も残さない:
//   - 名前・形式・大きさの決まりで断ったとき: IsRejection が true のエラー（利用者が直せる理由。だれに見せてもよい）
//   - ウイルスを見つけた・検査器を使えない・時間切れ・検査の失敗: *ScanError（利用者には ErrUnsafe だけを見せる）
//   - 空き容量が足りない: ErrNoSpace。通信が途中で切れた: ErrInterrupted（どちらもファイルの判定ではないため記録しない）
func (in *Intake) Receive(ctx context.Context, req Request) (*File, error) {
	start := time.Now()
	rec := Record{FileID: randomID(), Channel: req.Channel, FileName: DisplayName(req.Name), Actor: req.Actor}
	rec.Ext = strings.ToLower(filepath.Ext(rec.FileName))
	if req.MaxBytes <= 0 {
		req.MaxBytes = 20 << 20
	}

	// 1. 名前と拡張子と大きさ（中身を置く前に断る。記録の SHA-256 と大きさのために、上限まで読んで数えるだけ）
	clean, err := CleanName(req.Name)
	if err == nil {
		rec.FileName, rec.Ext = clean, strings.ToLower(filepath.Ext(clean))
		_, err = CheckExt(clean, req.Policy)
	}
	if err == nil && req.SizeHint > req.MaxBytes {
		err = tooLarge(req.MaxBytes)
	}
	if err != nil {
		rec.Size, rec.SHA256 = drain(req.Body, req.MaxBytes)
		return nil, in.done(ctx, &rec, start, err)
	}

	// 2. 隔離の場所に書く
	if err := in.CheckSpace(req.SizeHint); err != nil {
		return nil, err
	}
	f := &File{ID: rec.FileID, in: in, path: filepath.Join(in.dir, rec.FileID+".part")}
	kept := false
	defer func() {
		if !kept {
			_ = os.Remove(f.path)
		}
	}()
	n, sum, err := in.write(f.path, req.Body, req.MaxBytes)
	rec.Size = n
	if err != nil {
		return nil, in.done(ctx, &rec, start, err)
	}
	rec.SHA256 = sum

	// 3. 中身の形式（書き込んだ時点でウイルス対策ソフトが消した・止めたときは、見つかったとして扱う）
	format, err := in.inspect(f.path, clean, n, req.Policy)
	if err != nil {
		return nil, in.done(ctx, &rec, start, err)
	}
	rec.Format = format.Key

	// 4. ウイルスの検査。検査のあいだに、ウイルス対策ソフトが消していないことも確かめる
	if err := in.scan(ctx, f.path, in.timeout, &rec); err != nil {
		return nil, in.done(ctx, &rec, start, err)
	}
	if st, err := os.Stat(f.path); err != nil || st.Size() != n {
		return nil, in.done(ctx, &rec, start, blockedByAV("検査のあいだに"))
	}

	// 5. 安全だった記録を残す（記録できなければ受け付けない）
	rec.Verdict = VerdictClean
	rec.Duration = time.Since(start)
	id, err := in.rec.write(ctx, rec)
	if err != nil {
		return nil, err
	}
	f.ScanID, f.Name, f.Ext, f.Format, f.Size, f.SHA256, f.rec = id, clean, rec.Ext, format, n, sum, rec
	kept = true
	return f, nil
}

// write は、中身を隔離の場所 path に書き（上限まで）、大きさと SHA-256 を返す。
func (in *Intake) write(path string, body io.Reader, max int64) (int64, string, error) {
	tf, err := in.create(path)
	if err != nil {
		if isVirusErr(err) {
			return 0, "", blockedByAV("書き込みのとき")
		}
		return 0, "", in.storageErr(err)
	}
	h := sha256.New()
	// 書き込みの失敗（容量不足・リアルタイム保護など）と、受け取りの途中の切れ（通信）を分けるため、書き込みの失敗に印を付ける
	n, err := io.Copy(io.MultiWriter(markWrites{tf}, h), io.LimitReader(body, max+1))
	fail := func(e error) (int64, string, error) {
		_ = tf.Close()
		return n, "", e
	}
	if err != nil {
		var we *writeError
		switch {
		case errors.As(err, &we) && isVirusErr(we.err):
			return fail(blockedByAV("書き込みのとき"))
		case errors.As(err, &we):
			return fail(in.storageErr(we.err))
		}
		return fail(&interrupted{cause: err})
	}
	switch {
	case n > max:
		return fail(tooLarge(max))
	case n == 0:
		return fail(ErrEmpty)
	}
	if err := tf.Sync(); err != nil {
		if isVirusErr(err) {
			return fail(blockedByAV("書き込みのとき"))
		}
		return fail(in.storageErr(err))
	}
	if err := tf.Close(); err != nil {
		if isVirusErr(err) {
			return n, "", blockedByAV("書き込みのとき")
		}
		return n, "", in.storageErr(err)
	}
	return n, hex.EncodeToString(h.Sum(nil)), nil
}

// inspect は、隔離の場所に書いたファイルを読み直して、形式を確かめる。
func (in *Intake) inspect(path, name string, size int64, p Policy) (Format, error) {
	fh, err := os.Open(path)
	if err != nil {
		if isVirusErr(err) || errors.Is(err, fs.ErrNotExist) {
			return Format{}, blockedByAV("書き込んだ直後に")
		}
		return Format{}, in.storageErr(err)
	}
	defer func() { _ = fh.Close() }()
	f, err := InspectWith(name, fh, size, p, in.limits)
	switch {
	case err == nil:
		return f, nil
	case IsRejection(err):
		return Format{}, err
	case isVirusErr(err):
		return Format{}, blockedByAV("中身を確かめるとき")
	}
	return Format{}, &ScanError{Verdict: VerdictError, Scanner: "形式の確かめ", Detail: "中身を読めませんでした"}
}

// scan は、検査器で path を検査する（時間の上限 timeout。同時に動かす検査の数を守る）。
func (in *Intake) scan(ctx context.Context, path string, timeout time.Duration, rec *Record) error {
	rec.Scanner = in.scanner.Name()
	sctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	select {
	case in.sem <- struct{}{}:
	case <-sctx.Done():
		return in.ctxErr(ctx, timeout)
	}
	res, err := in.scanner.Scan(sctx, path)
	<-in.sem
	rec.Engine, rec.Signature = res.Engine, res.Signature
	if err == nil {
		return nil
	}
	// 検査器が時間切れ（context.DeadlineExceeded）を返したときも同じ。負荷の下では、sctx の期限の知らせが検査器の接続の期限より遅れて、
	// sctx.Err() がまだ nil のことがある
	if ctx.Err() != nil || sctx.Err() != nil || errors.Is(err, context.DeadlineExceeded) {
		return in.ctxErr(ctx, timeout)
	}
	var se *ScanError
	if errors.As(err, &se) {
		return se
	}
	// 検査器のエラーの文には、検査した場所が入ることがあるため、記録と案内には入れない
	return &ScanError{Verdict: VerdictError, Detail: "検査器がエラーを返しました"}
}

// ctxErr は、検査を待つあいだ・検査の途中で止めた理由を返す（送った人の通信が切れたのか、時間切れか）。
func (in *Intake) ctxErr(ctx context.Context, timeout time.Duration) error {
	if ctx.Err() != nil {
		return &interrupted{cause: ctx.Err()}
	}
	return &ScanError{Verdict: VerdictTimeout, Timeout: timeout}
}

// done は、受け付けなかった理由 err を記録して、そのまま返す（ファイルの判定でないエラーは記録しない）。
func (in *Intake) done(ctx context.Context, rec *Record, start time.Time, err error) error {
	var se *ScanError
	switch {
	case errors.As(err, &se):
		if se.Scanner == "" {
			se.Scanner = rec.Scanner
		}
		if se.Scanner == "" {
			se.Scanner = in.scanner.Name()
		}
		if se.Verdict == VerdictTimeout && se.Timeout == 0 {
			se.Timeout = in.timeout
		}
		rec.Verdict, rec.Scanner, rec.Threats, rec.Reason = se.Verdict, se.Scanner, se.Threats, se.Reason()
		in.withScannerVersions(ctx, rec)
	case IsRejection(err):
		rec.Verdict, rec.Reason = VerdictRejected, err.Error()
	default:
		return err
	}
	rec.Duration = time.Since(start)
	if _, werr := in.rec.write(ctx, *rec); werr != nil {
		slog.Warn("受け付けなかったファイルの検査の記録を書けませんでした", "channel", rec.Channel, "verdict", rec.Verdict, "error", werr)
	}
	return err
}

// MoveTo は、検査を通ったファイルを、正式な保存の場所 dst へ移す。移すときにウイルス対策ソフトが止めたら、
// 見つかったとして記録し、*ScanError を返す（ファイルは残さない）。
func (f *File) MoveTo(ctx context.Context, dst string) error {
	if f.done {
		return errors.New("受け取ったファイルは、すでに移したか消しました")
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		f.Discard()
		return f.in.storageErr(err)
	}
	err := os.Rename(f.path, dst)
	if err != nil && isCrossDevice(err) {
		if err = copyVerified(f.path, dst, f.SHA256); err == nil {
			_ = os.Remove(f.path)
		}
	}
	if err != nil {
		f.Discard()
		if isVirusErr(err) || errors.Is(err, fs.ErrNotExist) {
			se := blockedByAV("正式な保存の場所へ移すとき")
			rec := f.rec
			rec.Verdict, rec.Scanner, rec.Threats, rec.Reason = se.Verdict, se.Scanner, nil, se.Reason()
			f.in.withScannerVersions(ctx, &rec)
			if _, werr := f.in.rec.write(ctx, rec); werr != nil {
				slog.Warn("受け付けなかったファイルの検査の記録を書けませんでした", "channel", rec.Channel, "error", werr)
			}
			return se
		}
		return f.in.storageErr(err)
	}
	f.done = true
	return nil
}

// Discard は、使わないことにしたファイルを隔離の場所から消す（移したあとなら何もしない）。
func (f *File) Discard() {
	if f.done {
		return
	}
	f.done = true
	_ = os.Remove(f.path)
}

// copyVerified は、別のドライブへ移すときに写し、SHA-256 が同じことを確かめる（違えば写しを消す）。
func copyVerified(src, dst, sum string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	h := sha256.New()
	_, err = io.Copy(io.MultiWriter(out, h), in)
	if err == nil {
		err = out.Sync()
	}
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err == nil && hex.EncodeToString(h.Sum(nil)) != sum {
		err = errors.New("写したファイルの中身が、検査したものと違います")
	}
	if err != nil {
		_ = os.Remove(dst)
	}
	return err
}

// CheckSpace は、送られてくる大きさ（分からなければ 0）と残しておく分の空き容量が、隔離の場所にあるかを確かめる
// （調べられなければ書いてみる）。
func (in *Intake) CheckSpace(sizeHint int64) error {
	if err := os.MkdirAll(in.dir, 0o700); err != nil {
		return in.storageErr(err)
	}
	if in.free == nil {
		return nil
	}
	free, err := in.free(in.dir)
	if err != nil {
		return nil
	}
	need := uint64(spaceReserve)
	if sizeHint > 0 {
		need += uint64(sizeHint)
	}
	if free < need {
		return ErrNoSpace
	}
	return nil
}

// storageErr は、隔離の場所・保存の場所に書けないときのエラー（ファイルの判定ではないため記録しない）。
// 中の場所は、利用者への応答には出ない（呼ぶ側の共通の処理が、想定外のエラーとして伏せ、ログにだけ残す）。
func (in *Intake) storageErr(err error) error {
	if fsinfo.IsDiskFull(err) {
		return ErrNoSpace
	}
	return fmt.Errorf("受け取ったファイルを置けません（管理者は「保存・バックアップ設定」で業務データの保存場所を確かめてください）: %w", err)
}

// CleanupQuarantine は、隔離の場所に残ったファイル（受け取りの途中で止まったもの）をすべて消し、消した数を返す。
// 受け取りを始める前（起動のとき）に呼ぶ。
func (in *Intake) CleanupQuarantine() int {
	entries, err := os.ReadDir(in.dir)
	if err != nil {
		return 0
	}
	n := 0
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		if os.Remove(filepath.Join(in.dir, e.Name())) == nil {
			n++
		}
	}
	return n
}

// ProbeResult は、試しの検査の結果（管理の画面の「いま確かめる」）。
type ProbeResult struct {
	OK         bool   `json:"ok"`
	CheckedAt  string `json:"checked_at"`
	DurationMS int64  `json:"duration_ms"`
	Verdict    string `json:"verdict,omitempty"`
	Message    string `json:"message,omitempty"`
}

const probeBody = "gyomu file scan probe: harmless text\r\n"

// Probe は、害の無い小さなファイルを隔離の場所に作って、検査器で実際に検査できるかを確かめる（記録には残さない）。
func (in *Intake) Probe(ctx context.Context) ProbeResult {
	start := time.Now()
	res := ProbeResult{CheckedAt: timeutil.NowString()}
	finish := func() ProbeResult {
		res.DurationMS = time.Since(start).Milliseconds()
		in.mu.Lock()
		p := res
		in.probe = &p
		in.mu.Unlock()
		return res
	}
	if err := os.MkdirAll(in.dir, 0o700); err != nil {
		res.Verdict, res.Message = VerdictError, "隔離の場所を作れません。業務データの保存場所を確かめてください。"
		return finish()
	}
	p := filepath.Join(in.dir, randomID()+".part")
	if err := os.WriteFile(p, []byte(probeBody), 0o600); err != nil {
		res.Verdict, res.Message = VerdictError, "隔離の場所に書き込めません。業務データの保存場所を確かめてください。"
		return finish()
	}
	defer func() { _ = os.Remove(p) }()
	var rec Record
	err := in.scan(ctx, p, in.timeout, &rec)
	var se *ScanError
	switch {
	case err == nil:
		res.OK = true
	case errors.As(err, &se):
		if se.Scanner == "" {
			se.Scanner = in.scanner.Name()
		}
		res.Verdict = se.Verdict
		res.Message = se.AdminMessage()
	default:
		res.Verdict, res.Message = VerdictError, "確かめを最後まで行えませんでした。"
	}
	return finish()
}

// LastProbe は、最後に行った試しの検査の結果を返す（まだなら nil）。
func (in *Intake) LastProbe() *ProbeResult {
	in.mu.Lock()
	defer in.mu.Unlock()
	if in.probe == nil {
		return nil
	}
	p := *in.probe
	return &p
}

// blockedByAV は、書き込み・読み込み・移動の時点で、ウイルス対策ソフトのリアルタイム保護がファイルを止めたこと（見つかったとして扱う）。
func blockedByAV(when string) *ScanError {
	return &ScanError{Verdict: VerdictInfected, Scanner: realtimeName,
		Detail: when + "、ウイルス対策ソフトのリアルタイム保護がファイルを止めました"}
}

// withScannerVersions は、リアルタイム保護が止めた（検査器の検査の前に止まった）記録に、そのときの検査器
// （Microsoft Defender など）のエンジンと定義の版を入れる（どの定義で止めたかの手がかりを記録に残すため）。
// 別の製品の検査の命令（scanner: command）のときは、止めたのがその製品とは限らないため入れない。検査器を使えないときは空のまま。
func (in *Intake) withScannerVersions(ctx context.Context, rec *Record) {
	if rec.Scanner != realtimeName || rec.Engine != "" || rec.Signature != "" {
		return
	}
	if st := in.scanner.Status(ctx); st.Ready && st.Kind != "command" {
		rec.Engine, rec.Signature = st.EngineVersion, st.SignatureVersion
	}
}

// interrupted は、受け取りの途中で通信が切れた（送った人がやめた）こと。ErrInterrupted として扱い、元の理由も残す
// （http.MaxBytesError などを、呼ぶ側が見分けられるように）。
type interrupted struct{ cause error }

func (e *interrupted) Error() string {
	return ErrInterrupted.Error() + "。もう一度登録してください"
}
func (e *interrupted) Is(target error) bool { return target == ErrInterrupted }
func (e *interrupted) Unwrap() error        { return e.cause }

// writeError は、書き込みの失敗を、通信の途中の切れと区別する印。
type writeError struct{ err error }

func (e *writeError) Error() string { return e.err.Error() }
func (e *writeError) Unwrap() error { return e.err }

// markWrites は、書き込みの失敗を writeError にする。
type markWrites struct{ w io.Writer }

func (m markWrites) Write(p []byte) (int, error) {
	n, err := m.w.Write(p)
	if err != nil {
		return n, &writeError{err: err}
	}
	return n, nil
}

// tooLarge は、上限を超えたことのエラー（上限を添える）。
func tooLarge(max int64) error {
	return fmt.Errorf("%w。1 つのファイルは %s まで登録できます", ErrTooLarge, sizeLabel(max))
}

func sizeLabel(n int64) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%d MB", n>>20)
	case n >= 1<<10:
		return fmt.Sprintf("%d KB", n>>10)
	}
	return fmt.Sprintf("%d バイト", n)
}

// drain は、断ったファイルの中身を、置かずに上限まで読んで、大きさと SHA-256 を返す（上限を超えた・読み切れないときは SHA-256 を空にする）。
func drain(r io.Reader, max int64) (int64, string) {
	if r == nil {
		return 0, ""
	}
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(r, max+1))
	if err != nil || n > max {
		return n, ""
	}
	return n, hex.EncodeToString(h.Sum(nil))
}

func randomID() string {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		panic("乱数を作れません: " + err.Error())
	}
	return hex.EncodeToString(buf)
}
