package filestore

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"time"
)

// ServeOptions は、置いたファイルを応答で渡すときの指定。
type ServeOptions struct {
	// ContentType は、中身を確かめた形式の Content-Type（利用者が送ってきた値は使わない）
	ContentType string
	// Disposition は Content-Disposition の値（attachment; … か inline; …）
	Disposition string
	// CSP は Content-Security-Policy（画面の中で見せるときだけ）
	CSP string
	// Size は、記録にある大きさ（食い違いを記録に残すために使う。0 なら確かめない）
	Size int64
}

// Serve は、置いたファイルを応答で渡す（Range に応える。http.ServeContent）。
//
// いつもアプリが中継する（呼ぶ側が権限・会社・ファイル ID を確かめたあとで呼ぶ）。署名つきの URL へは移さない
// （接続先・バケット・アクセスキー ID をブラウザに渡さないため）。
// 見出し: Content-Type（確かめた形式）・X-Content-Type-Options: nosniff・Cache-Control: private, no-store・Content-Disposition・
// （画面の中で見せるときは）Content-Security-Policy。ファイルが無い・開けないときは、見出しを書く前に誤りを返す（ErrNotFound は 404 にする）。
// 渡している途中で読めなくなったときは、見出しを書いたあとのため、記録に残すだけにする（呼ぶ側は何も書かない）。
func Serve(w http.ResponseWriter, r *http.Request, st Store, key string, o ServeOptions) error {
	setHeaders := func() {
		h := w.Header()
		h.Set("Content-Type", o.ContentType)
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Cache-Control", "private, no-store")
		if o.Disposition != "" {
			h.Set("Content-Disposition", o.Disposition)
		}
		if o.CSP != "" {
			h.Set("Content-Security-Policy", o.CSP)
		}
	}
	if ps, ok := st.(PathStore); ok {
		p, err := ps.Path(key)
		if err != nil {
			return err
		}
		return serveOSFile(w, r, p, setHeaders)
	}
	// 無い・読めないことを、見出しを書く前に確かめる（大きさもここで分かる）
	info, err := st.Stat(r.Context(), key)
	if err != nil {
		return err
	}
	if o.Size > 0 && info.Size != o.Size {
		slog.Warn("置いたファイルの大きさが、記録と違います（照らし合わせで確かめてください）", "store", st.Kind(), "key", key,
			"recorded", o.Size, "actual", info.Size)
	}
	rr := &rangeReader{ctx: r.Context(), st: st, key: key, size: info.Size}
	defer rr.Close()
	setHeaders()
	http.ServeContent(w, r, "", time.Time{}, rr)
	if rr.err != nil && !errors.Is(rr.err, context.Canceled) {
		slog.Warn("ファイルを渡している途中で読めなくなりました", "store", st.Kind(), "key", key, "error", rr.err)
	}
	return nil
}

// ServeFile は、この PC のファイル path を、Serve と同じ見出しで渡す（記録の無い、前の版の置き方のファイル）。
func ServeFile(w http.ResponseWriter, r *http.Request, path string, o ServeOptions) error {
	return serveOSFile(w, r, path, func() {
		h := w.Header()
		h.Set("Content-Type", o.ContentType)
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Cache-Control", "private, no-store")
		if o.Disposition != "" {
			h.Set("Content-Disposition", o.Disposition)
		}
		if o.CSP != "" {
			h.Set("Content-Security-Policy", o.CSP)
		}
	})
}

// serveOSFile は、この PC のファイルを開いて、見出しを付けて渡す（無ければ、見出しを書く前に ErrNotFound）。
func serveOSFile(w http.ResponseWriter, r *http.Request, p string, setHeaders func()) error {
	f, err := os.Open(p)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return ErrNotFound
		}
		return err
	}
	defer func() { _ = f.Close() }()
	if fi, err := f.Stat(); err != nil || fi.IsDir() {
		return ErrNotFound
	}
	setHeaders()
	http.ServeContent(w, r, "", time.Time{}, f)
	return nil
}

// rangeReader は、Store のファイルを、読む位置から先を範囲の指定で開いて読む（http.ServeContent に渡す）。
// 位置を変えたら、次に読むときに開き直す。大きさは先に分かっているものを使う。
type rangeReader struct {
	ctx  context.Context
	st   Store
	key  string
	size int64
	off  int64
	body io.ReadCloser
	err  error
}

func (r *rangeReader) Read(p []byte) (int, error) {
	if r.off >= r.size {
		return 0, io.EOF
	}
	if r.body == nil {
		obj, err := r.st.Open(r.ctx, r.key, &Range{Start: r.off, End: r.size - 1})
		if err != nil {
			r.err = err
			return 0, err
		}
		if obj.Offset != r.off {
			_ = obj.Body.Close()
			r.err = errors.New("ファイルの置き場が、頼んだ位置と違う位置から返しました")
			return 0, r.err
		}
		r.body = obj.Body
	}
	n, err := r.body.Read(p)
	r.off += int64(n)
	if errors.Is(err, io.EOF) && r.off < r.size {
		err = io.ErrUnexpectedEOF
	}
	if err != nil && !errors.Is(err, io.EOF) {
		r.err = err
	}
	return n, err
}

func (r *rangeReader) Seek(offset int64, whence int) (int64, error) {
	var abs int64
	switch whence {
	case io.SeekStart:
		abs = offset
	case io.SeekCurrent:
		abs = r.off + offset
	case io.SeekEnd:
		abs = r.size + offset
	default:
		return 0, errors.New("読む位置の指定が正しくありません")
	}
	if abs < 0 {
		return 0, errors.New("読む位置が、ファイルの前です")
	}
	if abs != r.off && r.body != nil {
		_ = r.body.Close()
		r.body = nil
	}
	r.off = abs
	return abs, nil
}

func (r *rangeReader) Close() error {
	if r.body != nil {
		err := r.body.Close()
		r.body = nil
		return err
	}
	return nil
}
