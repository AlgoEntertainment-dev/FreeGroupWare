package etrans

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
	ErrInterrupted = filescan.ErrInterrupted
)

// Formats は、電子取引データの元ファイルとして登録できる形式。
//
// 「PDF・Excel・CSV 等の元ファイル」を受け取れるようにしつつ、実行ファイル・スクリプト・HTML・SVG・
// マクロ付きのファイルは受け付けない。メールの本文をそのまま残したいときは、
// PDF に印刷してから登録する（.eml・.msg は中に実行できるものを入れられるため受け付けない）。
var Formats = filescan.FormatsByKey("pdf", "xlsx", "docx", "pptx", "csv", "png", "jpeg", "gif", "webp")

// AllowedText は、登録できる形式の説明（画面とエラーの文に使う）。
const AllowedText = "PDF・Excel（.xlsx）・Word（.docx）・PowerPoint（.pptx）・CSV・画像（PNG・JPEG・GIF・WebP）"

// policy は、電子取引データの形式の決まり。
var policy = filescan.PolicyOf(Formats).WithText(AllowedText)

// CheckExt は、拡張子だけで分かる「登録できない形式」を、中身を受け取る前に断る。
func CheckExt(name string) (filescan.Format, error) { return filescan.CheckExt(name, policy) }

// CleanFileName は、表示とダウンロードに使うファイル名を安全な形に整える（パスには使わない）。
func CleanFileName(name string) string { return filescan.DisplayName(name) }

// Files は、電子取引データの元ファイルの実体を扱う。
//
// 置き場は共有資料と同じ（業務データの場所の shared-documents）。
// 置いたファイルは storagequota の記録（stored_file。owner_kind = etrans_file）に残るため、バックアップ・
// 使用量・完全削除は、既存の仕組みにそのまま乗る。
type Files struct {
	root     string
	maxBytes int64
	intake   *filescan.Intake
	vault    *storagequota.Service
}

// NewFiles は Files を作る。root は shared-documents のフォルダ、maxBytes は 1 ファイルの上限、
// intake は受け取りの共通の口（nil なら、検査を省かずに、どのファイルも受け付けない）、vault は置き場。
func NewFiles(root string, maxBytes int64, intake *filescan.Intake, vault *storagequota.Service) *Files {
	if maxBytes <= 0 {
		maxBytes = 50 << 20
	}
	if vault == nil {
		vault, _ = storagequota.NewLocal(nil, map[string]string{storagequota.CategorySharedDocuments: root})
	}
	return &Files{root: root, maxBytes: maxBytes, intake: intake, vault: vault}
}

// MaxBytes は 1 ファイルの上限を返す。
func (f *Files) MaxBytes() int64 { return f.maxBytes }

// Stored は、置いたが、まだ記録に結び付けていないファイル。
type Stored struct {
	Name        string
	StoredName  string
	ContentType string
	Size        int64
	SHA256      string
	// ScanID はマルウェア検査の記録（file_scan）の番号。0 のものは登録しない（DB の trigger でも断る）
	ScanID int64

	kept *storagequota.Kept
}

// Upload は、受け取り 1 件。
type Upload struct {
	Name     string
	Body     io.Reader
	SizeHint int64
	Actor    filescan.Actor
}

// Put は、ファイルを受け取って確かめ（大きさ・形式・マルウェア検査）、安全と分かったものだけを置く。
func (f *Files) Put(ctx context.Context, u Upload) (Stored, error) {
	if f.intake == nil {
		return Stored{}, &filescan.ScanError{Verdict: filescan.VerdictUnavailable, Detail: "受け取りの口が組み立てられていません"}
	}
	if f.vault == nil {
		return Stored{}, &storagequota.UnavailableError{Reason: "電子取引データの置き場が組み立てられていません。"}
	}
	if err := f.vault.Admit(ctx, u.SizeHint); err != nil {
		return Stored{}, err
	}
	file, err := f.intake.Receive(ctx, filescan.Request{Name: u.Name, Body: u.Body, SizeHint: u.SizeHint, MaxBytes: f.maxBytes,
		Policy: policy, Channel: filescan.ChannelElectronicTransaction, Actor: u.Actor})
	if err != nil {
		return Stored{}, err
	}
	kept, err := f.vault.Keep(ctx, file, storagequota.KeepInput{Category: storagequota.CategorySharedDocuments,
		ContentType: file.Format.ContentType, Now: time.Now()})
	if err != nil {
		return Stored{}, err
	}
	return Stored{Name: file.Name, StoredName: kept.StoredName, ContentType: file.Format.ContentType,
		Size: file.Size, SHA256: file.SHA256, ScanID: file.ScanID, kept: kept}, nil
}

// commit は、版を登録したトランザクションで、置いたファイルの記録を書き、使用量を足す（上限を超えるなら断る）。
func (f *Files) commit(ctx context.Context, tx *sql.Tx, st Stored, fileID, userID int64) error {
	if st.kept == nil {
		return nil
	}
	uid := userID
	var by *int64
	if uid > 0 {
		by = &uid
	}
	return st.kept.Commit(ctx, tx, storagequota.Owner{Kind: storagequota.OwnerElectronicTransaction, ID: fileID}, st.Name, by)
}

// CheckSpace は、送られてくる大きさの空き容量があるかを、受け取る前に確かめる。
func (f *Files) CheckSpace(sizeHint int64) error {
	if f.intake == nil {
		return nil
	}
	return f.intake.CheckSpace(sizeHint)
}

// Discard は、置いたが DB に登録できなかったファイルを片付ける。
func (f *Files) Discard(st Stored) {
	if st.kept != nil {
		st.kept.Abandon(context.Background())
		return
	}
	if f.vault != nil && st.StoredName != "" {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		err := f.vault.Remove(ctx, storagequota.CategorySharedDocuments, st.StoredName)
		if err == nil || errors.Is(err, storagequota.ErrRecorded) || f.vault.Store().Kind() != filestore.KindLocal {
			return
		}
	}
	if p, err := f.resolve(st.StoredName); err == nil {
		_ = os.Remove(p)
	}
}

// locate は、置き場の記録から置き場の鍵を求める（いまの会社のものであることを確かめる）。
func (f *Files) locate(ctx context.Context, stored string) (storagequota.Located, error) {
	if f.vault == nil {
		return storagequota.Located{Legacy: true}, nil
	}
	return f.vault.Locate(ctx, storagequota.CategorySharedDocuments, stored)
}

// Open は、置いたファイルを読むために開く（一括出力で使う）。
func (f *Files) Open(ctx context.Context, stored string) (io.ReadCloser, error) {
	const missing = "元ファイルが見つかりません。管理者にお知らせください（バックアップから戻せます）"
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

// Serve は、置いたファイルを応答で渡す（画面での表示・印刷・ダウンロード）。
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

// resolve は保存名から実際のパスを求める（記録の無い、前の版の置き方のファイル）。
// DB の値でも、保存先の外を指していないことを必ず確かめる。
func (f *Files) resolve(stored string) (string, error) {
	bad := errors.New("元ファイルの保存先が正しくありません")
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
