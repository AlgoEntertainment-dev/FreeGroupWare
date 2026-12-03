package mail

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"gyomu/app/internal/filescan"
	"gyomu/app/internal/filestore"
	"gyomu/app/internal/storagequota"
)

// Files は、社内メールの添付の実体の置き場。
//
//   - 置き場は、添付・共有資料と同じ仕組み（storagequota・filestore）: 業務データの場所の mail-attachments
//     （Web の公開の場所の外。置き方・名前はこれまでと同じ）
//   - 置く前に、置き場を使えるか・容量の上限を確かめ、添付の行と同じ取引で、置いたファイルの記録（stored_file）と使用量を書く。
//     完全に消すときは、行を消すのと同じ取引で、記録に完全に消した日時を入れて使用量を減らし、実体は確定したあとに置き場から消す
//   - 保存の名前は <YYYYMM>/<受け取りのファイル ID〈ランダムな 32 文字〉><拡張子>（利用者のファイル名はパス・鍵に使わない）
//   - 実体はメール 1 通に 1 つ（宛先の人数だけ写さない）。受け取りは、受け取りの共通の口（filescan）を通す
type Files struct {
	// root は、ローカルの置き場のフォルダ（記録の無い前の版のファイルも、ここから読む・消す）
	root string
	// vault は置き場（置いたファイルの記録・使用量・容量の上限。添付・共有資料と同じもの）
	vault    *storagequota.Service
	intake   *filescan.Intake
	maxBytes int64
	policy   filescan.Policy
	ignored  []string
}

// NewFiles を作る。root はローカルの置き場のフォルダ（業務データの場所の mail-attachments）、vault は置き場
// （添付・共有資料と同じもの。nil なら root のフォルダに置く〈ローカル版と同じ。上限なし〉）。
// maxBytes は 1 ファイルの上限・allowedExt は受け付ける形式（どちらも添付ファイルと同じ決まり）。
// intake が nil なら、どのファイルも受け付けない（検査を省かない）。
func NewFiles(root string, vault *storagequota.Service, intake *filescan.Intake, maxBytes int64, allowedExt []string) *Files {
	if maxBytes <= 0 {
		maxBytes = 20 << 20
	}
	if vault == nil && root != "" {
		vault, _ = storagequota.NewLocal(nil, map[string]string{storagequota.CategoryMailAttachments: root})
	}
	p, ignored := filescan.NewPolicy(allowedExt)
	return &Files{root: root, vault: vault, intake: intake, maxBytes: maxBytes, policy: p, ignored: ignored}
}

// MaxBytes は 1 ファイルの上限。
func (f *Files) MaxBytes() int64 { return f.maxBytes }

// AllowedExt は受け付ける拡張子。
func (f *Files) AllowedExt() []string { return f.policy.AllowedExts() }

// local は、置き場がこの PC のフォルダか（置き場が使えないときは、受け取りは storagequota が断る）。
func (f *Files) local() bool {
	return f.vault == nil || f.vault.Store() == nil || f.vault.Store().Kind() == filestore.KindLocal
}

// localRoot は、ローカルの置き場の、社内メールの添付のフォルダ（置き場に決めたフォルダ。無ければ root）。
func (f *Files) localRoot() string {
	if f.vault != nil {
		if l, ok := f.vault.Store().(*filestore.Local); ok {
			if dir := l.Root(storagequota.CategoryMailAttachments); dir != "" {
				return dir
			}
		}
	}
	return f.root
}

// resolve は、記録の無い前の版のファイルの、保存の名前から実際の場所を求める（DB に入っている値でも、置き場の外を指していないことを
// 必ず確かめる）。
func (f *Files) resolve(stored string) (string, error) {
	if f == nil || f.root == "" {
		return "", errors.New("社内メールの添付の置き場が決まっていません")
	}
	if stored == "" || strings.Contains(stored, "..") || strings.ContainsAny(stored, `\:`) {
		return "", errors.New("社内メールの添付の保存先が正しくありません")
	}
	absRoot, err := filepath.Abs(f.root)
	if err != nil {
		return "", err
	}
	target := filepath.Join(absRoot, filepath.FromSlash(stored))
	rel, err := filepath.Rel(absRoot, target)
	if err != nil || rel == "." || strings.HasPrefix(rel, "..") || filepath.IsAbs(rel) {
		return "", errors.New("社内メールの添付の保存先が正しくありません")
	}
	return target, nil
}

// admit は、中身を受け取る前に、置き場を使えるか・容量が 100% に達していないかを確かめる。
func (f *Files) admit(ctx context.Context, sizeHint int64) error {
	if f.vault == nil {
		return &storagequota.UnavailableError{Reason: "社内メールの添付の置き場が組み立てられていません。"}
	}
	return f.vault.Admit(ctx, sizeHint)
}

// keep は、検査を通ったファイルを置き場に置く（容量の上限を超える・置き場を使えないときは置かない。隔離の場所には何も残さない）。
// 保存の名前の年月は now（日本時間）で決める。登録は、添付の行を入れる取引で Commit し、登録できなければ Abandon する。
func (f *Files) keep(ctx context.Context, file *filescan.File, now time.Time) (*storagequota.Kept, error) {
	if f.vault == nil {
		file.Discard()
		return nil, &storagequota.UnavailableError{Reason: "社内メールの添付の置き場が組み立てられていません。"}
	}
	return f.vault.Keep(ctx, file, storagequota.KeepInput{Category: storagequota.CategoryMailAttachments,
		ContentType: ContentTypeFor(file.Ext), Now: now})
}

// locate は、置き場の記録（いまの会社・社内メールの添付の種類・同じ保存名のもの）から、置き場の鍵を求める
// （記録の無い前の版のファイルは、ローカルだけ Legacy）。ほかの会社の記録・鍵が合わない・完全に消したものは filestore.ErrNotFound。
func (f *Files) locate(ctx context.Context, stored string) (storagequota.Located, error) {
	if f == nil || f.vault == nil {
		return storagequota.Located{Legacy: true}, nil
	}
	return f.vault.Locate(ctx, storagequota.CategoryMailAttachments, stored)
}

// Serve は、添付を応答で渡す（Range に応える。見出しは filestore.Serve: o の Content-Type・Content-Disposition・CSP と、
// nosniff・private, no-store）。置き場の記録が、いまの会社・社内メールの添付の種類・同じ保存名のものかを確かめてから、
// フォルダから中継して渡す。記録が無い（ローカルの前の版のファイルを除く）・ほかの会社のもの・
// 実体が無いときは、見出しを書く前に filestore.ErrNotFound を返す。受け取ってよい人か（OpenAttachment・AuditAttachment）は、呼ぶ前に確かめる。
func (f *Files) Serve(w http.ResponseWriter, r *http.Request, a *Attachment, o filestore.ServeOptions) error {
	loc, err := f.locate(r.Context(), a.stored)
	if err != nil {
		return err
	}
	if loc.Legacy {
		p, err := f.resolve(a.stored)
		if err != nil {
			return filestore.ErrNotFound
		}
		return filestore.ServeFile(w, r, p, o)
	}
	return filestore.Serve(w, r, f.vault.Store(), loc.Key, o)
}

// open は、添付の実体を読むために開く（転送で、元の添付を写すときに使う）。Serve と同じ確かめを通し、置き場の記録が
// いまの会社・社内メールの添付の種類・同じ保存名のものであることを確かめてから開く。ほかの会社のもの・実体が無いときは
// filestore.ErrNotFound（置き場へも問い合わせない）。読み終わったら、呼ぶ側が閉じる。
func (f *Files) open(ctx context.Context, stored string) (io.ReadCloser, int64, error) {
	loc, err := f.locate(ctx, stored)
	if err != nil {
		return nil, 0, err
	}
	if loc.Legacy {
		p, err := f.resolve(stored)
		if err != nil {
			return nil, 0, filestore.ErrNotFound
		}
		file, err := os.Open(p)
		if err != nil {
			return nil, 0, filestore.ErrNotFound
		}
		st, err := file.Stat()
		if err != nil || st.IsDir() {
			_ = file.Close()
			return nil, 0, filestore.ErrNotFound
		}
		return file, st.Size(), nil
	}
	obj, err := f.vault.Store().Open(ctx, loc.Key, nil)
	if err != nil {
		return nil, 0, err
	}
	return obj.Body, obj.Size, nil
}

// available は、添付の実体を渡せるか（置き場の記録がいまの会社のもので、実体がある）を確かめる（監査で見たことを残す前に使う）。
// 渡せないときは filestore.ErrNotFound（置き場から読めないときは、その誤り）。
func (f *Files) available(ctx context.Context, stored string) error {
	loc, err := f.locate(ctx, stored)
	if err != nil {
		return err
	}
	if loc.Legacy {
		p, err := f.resolve(stored)
		if err != nil {
			return filestore.ErrNotFound
		}
		if st, err := os.Stat(p); err != nil || st.IsDir() {
			return filestore.ErrNotFound
		}
		return nil
	}
	_, err = f.vault.Store().Stat(ctx, loc.Key)
	return err
}

// storedAttachment は、実体を完全に消す添付（行の ID と保存の名前）。
type storedAttachment struct {
	id     int64
	stored string
}

// purge は、添付の実体を完全に消す（tx は、添付の行を消すのと同じ取引）。置いたファイルの記録があれば、記録に完全に消した日時を入れて
// 使用量を減らし、実体は確定したあとに置き場から消す（storagequota.Purge。消せなければ記録に残り、照らし合わせで見つかる。
// ローカルの置き場は、毎日の片付けでも消し直す）。記録の無い前の版のファイル（ローカルだけ）は、保存の名前を返す
// （呼ぶ側が、確定したあとに removeLegacy で消す）。
func (f *Files) purge(ctx context.Context, tx *sql.Tx, list []storedAttachment) ([]string, error) {
	if f == nil {
		return nil, nil
	}
	var legacy []string
	for _, a := range list {
		if f.vault != nil {
			ok, err := f.vault.Purge(ctx, tx, storagequota.Owner{Kind: storagequota.OwnerMailAttachment, ID: a.id})
			if err != nil {
				return nil, fmt.Errorf("社内メールの添付の記録を消せません: %w", err)
			}
			if ok {
				continue
			}
		}
		// 記録の無いファイルは、ローカルの前の版の置き方のものだけ
		if f.local() {
			legacy = append(legacy, a.stored)
		}
	}
	return legacy, nil
}

// removeLegacy は、記録の無い前の版のファイル（ローカルのフォルダ）を消し、消せた数と消せなかった数を返す
// （消せなかったものは、毎日の片付けで、使われていない実体として消し直す）。もう無いものは、消せたものとして数える。
func (f *Files) removeLegacy(list []string) (removed, failed int) {
	for _, st := range list {
		p, err := f.resolve(st)
		if err == nil {
			if err = os.Remove(p); errors.Is(err, fs.ErrNotExist) {
				err = nil
			}
		}
		if err != nil {
			failed++
			continue
		}
		removed++
	}
	return removed, failed
}

// removeOrphan は、どの添付にも使われていない実体（ローカルの置き場のフォルダ）を消す。置いたファイルの記録が生きているもの
// （完全に消していないもの）は、置き場の側でも消さない（storagequota.ErrRecorded）。
func (f *Files) removeOrphan(ctx context.Context, stored string) error {
	if f.vault != nil {
		return f.vault.Remove(ctx, storagequota.CategoryMailAttachments, stored)
	}
	p, err := f.resolve(stored)
	if err != nil {
		return err
	}
	return os.Remove(p)
}

// ContentTypeFor は、拡張子から返すときの形式を決める（送られてきた形式は使わない）。
// ブラウザで動くもの（HTML・SVG・XML・スクリプトなど）や知らないものは、中身が何でも application/octet-stream にする。
func ContentTypeFor(ext string) string {
	switch strings.ToLower(ext) {
	case ".pdf":
		return "application/pdf"
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".png":
		return "image/png"
	case ".gif":
		return "image/gif"
	case ".webp":
		return "image/webp"
	case ".csv":
		return "text/csv; charset=utf-8"
	case ".txt":
		return "text/plain; charset=utf-8"
	case ".xlsx":
		return "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"
	case ".docx":
		return "application/vnd.openxmlformats-officedocument.wordprocessingml.document"
	case ".pptx":
		return "application/vnd.openxmlformats-officedocument.presentationml.presentation"
	case ".xls":
		return "application/vnd.ms-excel"
	case ".doc":
		return "application/msword"
	case ".zip":
		return "application/zip"
	}
	return "application/octet-stream"
}
