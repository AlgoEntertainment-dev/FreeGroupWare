package documents

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"gyomu/app/internal/filescan"
	"gyomu/app/internal/filestore"
	"gyomu/app/internal/storagequota"
)

// ファイルの受け取りのエラー（受け取りの共通の口と同じ値。errors.Is でどちらでも見分けられる）。
var (
	ErrTooLarge    = filescan.ErrTooLarge
	ErrEmpty       = filescan.ErrEmpty
	ErrInterrupted = filescan.ErrInterrupted
	ErrBadName     = filescan.ErrBadName
)

// Files は、共有資料のファイルの実体（業務データの場所の shared-documents）を扱う。
//
// 受け取りは、受け取りの共通の口（filescan）に任せる: 隔離の場所に書く（上限・空き容量・SHA-256）→
// 名前と形式を確かめる → ウイルスの検査 → 安全なものだけを置き場（storagequota・filestore）に置く。
// 途中で切れた・上限を超えた・空き容量が足りない・形式が合わない・検査で受け付けなかった・容量の上限に達しているときは、何も残さない。
// 置いたファイルは変えない・消さない（版は追記だけ。消した資料のファイルも、戻せるように残す）。
type Files struct {
	root     string
	maxBytes int64
	intake   *filescan.Intake
	vault    *storagequota.Service
}

// NewFiles は Files を作る。root は shared-documents のフォルダ、maxBytes は 1 ファイルの上限、
// intake は受け取りの共通の口（nil なら、検査を省かずに、どのファイルも受け付けない）。置き場は root のフォルダ（上限なし）。
func NewFiles(root string, maxBytes int64, intake *filescan.Intake) *Files {
	vault, _ := storagequota.NewLocal(nil, map[string]string{storagequota.CategorySharedDocuments: root})
	return NewFilesWith(root, maxBytes, intake, vault)
}

// NewFilesWith は、置き場（記録・使用量・容量の上限）を指定して Files を作る。
func NewFilesWith(root string, maxBytes int64, intake *filescan.Intake, vault *storagequota.Service) *Files {
	if maxBytes <= 0 {
		maxBytes = 50 << 20
	}
	return &Files{root: root, maxBytes: maxBytes, intake: intake, vault: vault}
}

// Root は保存先のフォルダを返す（ローカルの置き場）。
func (f *Files) Root() string { return f.root }

// MaxBytes は 1 ファイルの上限を返す。
func (f *Files) MaxBytes() int64 { return f.maxBytes }

// Stored は、置いたファイル。
type Stored struct {
	// Name は利用者のファイル名を整えたもの（表示とダウンロードの名前。パスには使わない）
	Name       string
	StoredName string
	Ext        string
	Format     Format
	Size       int64
	SHA256     string
	// ScanID は検査の記録（file_scan）の番号（版を登録するときに、同じトランザクションで結び付ける）
	ScanID int64

	// kept は、置いたがまだ登録していないファイル（版の登録と同じトランザクションで記録と使用量を書く）
	kept *storagequota.Kept
}

// Upload は、受け取り 1 件。
type Upload struct {
	// Name は利用者が付けたファイル名（パスには使わない）
	Name string
	Body io.Reader
	// SizeHint は、分かっていれば送られてくる大きさ（分からなければ 0）
	SizeHint int64
	// Channel は経路（filescan.ChannelDocument・filescan.ChannelDocumentVersion。空なら ChannelDocument）
	Channel string
	// Actor は送った人（検査の記録に残す）
	Actor filescan.Actor
}

// Put は、ファイルを受け取って確かめ、安全と分かったものだけを置く。
// 置き場を使えない・容量の上限に達しているときは、中身を受け取る前に断る（*storagequota.UnavailableError・*storagequota.QuotaError）。
func (f *Files) Put(ctx context.Context, u Upload) (Stored, error) {
	if f.intake == nil {
		return Stored{}, &filescan.ScanError{Verdict: filescan.VerdictUnavailable, Detail: "受け取りの口が組み立てられていません"}
	}
	if f.vault == nil {
		return Stored{}, &storagequota.UnavailableError{Reason: "共有資料の置き場が組み立てられていません。"}
	}
	if u.Channel == "" {
		u.Channel = filescan.ChannelDocument
	}
	if err := f.vault.Admit(ctx, u.SizeHint); err != nil {
		return Stored{}, err
	}
	file, err := f.intake.Receive(ctx, filescan.Request{Name: u.Name, Body: u.Body, SizeHint: u.SizeHint, MaxBytes: f.maxBytes,
		Policy: policy, Channel: u.Channel, Actor: u.Actor})
	if err != nil {
		return Stored{}, err
	}
	kept, err := f.vault.Keep(ctx, file, storagequota.KeepInput{Category: storagequota.CategorySharedDocuments,
		ContentType: file.Format.ContentType, Now: time.Now()})
	if err != nil {
		return Stored{}, err
	}
	return Stored{Name: file.Name, StoredName: kept.StoredName, Ext: file.Ext, Format: file.Format, Size: file.Size, SHA256: file.SHA256,
		ScanID: file.ScanID, kept: kept}, nil
}

// commit は、版を登録したトランザクションで、置いたファイルの記録を書き、使用量を足す（上限を超えるなら断る）。
// Put で置いたものでなければ（記録の要らない、前の版の置き方のファイル）何もしない。
func (f *Files) commit(ctx context.Context, tx *sql.Tx, st Stored, versionID, userID int64) error {
	if st.kept == nil {
		return nil
	}
	uid := userID
	return st.kept.Commit(ctx, tx, storagequota.Owner{Kind: storagequota.OwnerDocumentVersion, ID: versionID}, st.Name, &uid)
}

// CheckSpace は、送られてくる大きさ（送信の全体。分からなければ 0）と残しておく分の空き容量があるかを、受け取る前に確かめる。
func (f *Files) CheckSpace(sizeHint int64) error {
	if f.intake == nil {
		return nil
	}
	return f.intake.CheckSpace(sizeHint)
}

// DiscardStored は、置いたが DB に登録できなかったファイルを片付ける（どの版からも参照していないファイルだけに使う）。
func (f *Files) DiscardStored(st Stored) {
	if st.kept != nil {
		st.kept.Abandon(context.Background())
		return
	}
	f.Discard(st.StoredName)
}

// Discard は、置いたが DB に登録できなかったファイルを片付ける（どの版からも参照していないファイルだけに使う。
// 置いたファイルの記録があるもの＝登録済みのものは消さない）。
func (f *Files) Discard(stored string) {
	if f.vault != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		err := f.vault.Remove(ctx, storagequota.CategorySharedDocuments, stored)
		if err == nil || errors.Is(err, storagequota.ErrRecorded) || f.vault.Store().Kind() != filestore.KindLocal {
			return
		}
	}
	if p, err := f.resolve(stored); err == nil {
		_ = os.Remove(p)
	}
}

// locate は、置き場の記録（いまの会社・共有資料の種類・同じ保存名のもの）から置き場の鍵を求める。
func (f *Files) locate(ctx context.Context, stored string) (storagequota.Located, error) {
	if f.vault == nil {
		return storagequota.Located{Legacy: true}, nil
	}
	return f.vault.Locate(ctx, storagequota.CategorySharedDocuments, stored)
}

// Open は、置いたファイルを読むために開く。
func (f *Files) Open(stored string) (io.ReadCloser, error) {
	return f.OpenContext(context.Background(), stored)
}

// OpenContext は、置いたファイルを読むために開く（置き場の記録が、いまの会社のものであることを確かめる）。
func (f *Files) OpenContext(ctx context.Context, stored string) (io.ReadCloser, error) {
	const missing = "資料のファイルが見つかりません。管理者にお知らせください（バックアップから戻せます）"
	loc, err := f.locate(ctx, stored)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", missing, err)
	}
	if loc.Legacy {
		p, err := f.resolve(stored)
		if err != nil {
			return nil, err
		}
		fh, err := os.Open(p)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", missing, err)
		}
		return fh, nil
	}
	obj, err := f.vault.Store().Open(ctx, loc.Key, nil)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", missing, err)
	}
	return obj.Body, nil
}

// Serve は、置いたファイルを応答で渡す（Range に応える。見出しは filestore.Serve）。
// 置き場の記録が無い・いまの会社のものでない・実体が無いときは、見出しを書く前に filestore.ErrNotFound を返す。
func (f *Files) Serve(w http.ResponseWriter, r *http.Request, stored string, o filestore.ServeOptions) error {
	loc, err := f.locate(r.Context(), stored)
	if err != nil {
		return err
	}
	if loc.Legacy {
		p, err := f.resolve(stored)
		if err != nil {
			return filestore.ErrNotFound
		}
		return filestore.ServeFile(w, r, p, o)
	}
	return filestore.Serve(w, r, f.vault.Store(), loc.Key, o)
}

// CleanupIncoming は、前の版の受け取りの途中で止まった一時ファイル（.incoming の中の olderThan より古いもの）を片付ける
// （起動のときに呼ぶ。いまの受け取りは、隔離の場所 quarantine を使う）。
func (f *Files) CleanupIncoming(olderThan time.Duration) int {
	dir := filepath.Join(f.root, ".incoming")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0
	}
	n := 0
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".part") {
			continue
		}
		if info, err := e.Info(); err == nil && time.Since(info.ModTime()) > olderThan {
			if os.Remove(filepath.Join(dir, e.Name())) == nil {
				n++
			}
		}
	}
	return n
}

// resolve は保存名から実際のパスを求める（記録の無い、前の版の置き方のファイル）。DB の値でも、保存先の外を指していないことを
// 必ず確かめる（DB が汚されたときの被害を抑える）。
func (f *Files) resolve(stored string) (string, error) {
	bad := errors.New("資料のファイルの保存先が正しくありません")
	if stored == "" || strings.Contains(stored, "..") || strings.ContainsAny(stored, ":\\") || strings.HasPrefix(stored, "/") {
		return "", bad
	}
	root, err := filepath.Abs(f.root)
	if err != nil {
		return "", err
	}
	target := filepath.Join(root, filepath.FromSlash(stored))
	rel, err := filepath.Rel(root, target)
	if err != nil || rel == "." || strings.HasPrefix(rel, "..") || filepath.IsAbs(rel) || strings.HasPrefix(rel, ".incoming") {
		return "", bad
	}
	return target, nil
}

// CleanFileName は、表示とダウンロードに使うファイル名を安全な形に整える（パスには使わない）。
// フォルダの部分・制御文字・見えない書式の文字・Windows で使えない文字を除き、先頭の「.」と末尾の空白・「.」を取り、200 文字までにする。
func CleanFileName(name string) string { return filescan.DisplayName(name) }

// TitleFromFileName は、ファイル名から資料名（拡張子を除いたもの）を作る。
func TitleFromFileName(name string) string {
	clean := CleanFileName(name)
	return strings.TrimSpace(strings.TrimSuffix(clean, filepath.Ext(clean)))
}
