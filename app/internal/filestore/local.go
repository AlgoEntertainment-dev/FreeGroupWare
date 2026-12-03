package filestore

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Local は、業務データの場所のフォルダに置く保存先（ローカル版）。鍵の最初の区切り（種類）が、種類ごとのフォルダに対応する
// （鍵 attachments/202609/<ID>.pdf は、添付のフォルダの 202609\<ID>.pdf。これまでの置き方・名前のまま）。
//
// 鍵は ValidKey で形を確かめ、フォルダの外（.. など）・受け取りの途中の置き場（.incoming など「.」で始まる名前）を指すものは使わない
// （DB の値であっても確かめる。DB が汚されたときの被害を抑える）。
type Local struct {
	roots map[string]string
}

// NewLocal は Local を作る。roots は、種類 → フォルダ（例 attachments → …\attachments）。
func NewLocal(roots map[string]string) (*Local, error) {
	l := &Local{roots: map[string]string{}}
	for cat, dir := range roots {
		if !ValidCategory(cat) || strings.TrimSpace(dir) == "" {
			return nil, fmt.Errorf("保存先の種類 %q のフォルダの指定が正しくありません", cat)
		}
		abs, err := filepath.Abs(dir)
		if err != nil {
			return nil, err
		}
		l.roots[cat] = abs
	}
	return l, nil
}

// Kind は KindLocal を返す。
func (l *Local) Kind() string { return KindLocal }

// Categories は、この保存先の種類の一覧（名前の順）。
func (l *Local) Categories() []string {
	out := make([]string, 0, len(l.roots))
	for c := range l.roots {
		out = append(out, c)
	}
	sort.Strings(out)
	return out
}

// Root は、種類のフォルダを返す（知らない種類なら空）。
func (l *Local) Root(category string) string { return l.roots[category] }

// Path は、鍵を、この PC のファイルの場所に直す（種類のフォルダの外を指していないことを確かめる）。
func (l *Local) Path(key string) (string, error) {
	if err := ValidKey(key); err != nil {
		return "", err
	}
	cat, rest, ok := strings.Cut(key, "/")
	root, known := l.roots[cat]
	if !ok || !known || rest == "" {
		return "", ErrInvalidKey
	}
	target := filepath.Join(root, filepath.FromSlash(rest))
	rel, err := filepath.Rel(root, target)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", ErrInvalidKey
	}
	return target, nil
}

// Put は、ファイルを置く（同じ場所の一時ファイルに書いて、大きさと SHA-256 を確かめてから名前を付ける。すでにあれば置かない）。
func (l *Local) Put(ctx context.Context, key string, body io.Reader, size int64, sum, _ string) error {
	p, err := l.Path(key)
	if err != nil {
		return err
	}
	if size < 0 || !validSHA256(sum) {
		return ErrIntegrity
	}
	if _, err := os.Lstat(p); err == nil {
		return ErrExists
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	dir := filepath.Dir(p)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".put-*.tmp")
	if err != nil {
		return err
	}
	name := tmp.Name()
	fail := func(e error) error {
		_ = tmp.Close()
		_ = os.Remove(name)
		return e
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(tmp, h), io.LimitReader(ctxReader{ctx: ctx, r: body}, size+1))
	if err != nil {
		return fail(err)
	}
	if n != size || hex.EncodeToString(h.Sum(nil)) != strings.ToLower(sum) {
		return fail(ErrIntegrity)
	}
	if err := tmp.Sync(); err != nil {
		return fail(err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(name)
		return err
	}
	if err := os.Rename(name, p); err != nil {
		_ = os.Remove(name)
		return err
	}
	return nil
}

// Open は、ファイル（rng があればその部分）を読むために開く。
func (l *Local) Open(_ context.Context, key string, rng *Range) (*Object, error) {
	p, err := l.Path(key)
	if err != nil {
		return nil, err
	}
	f, err := os.Open(p)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	st, err := f.Stat()
	if err != nil || st.IsDir() {
		_ = f.Close()
		return nil, ErrNotFound
	}
	size := st.Size()
	obj := &Object{Body: f, Size: size, Length: size}
	if rng == nil {
		return obj, nil
	}
	start, end, err := clampRange(*rng, size)
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	if _, err := f.Seek(start, io.SeekStart); err != nil {
		_ = f.Close()
		return nil, err
	}
	obj.Offset, obj.Length = start, end-start+1
	obj.Body = readCloser{Reader: io.LimitReader(f, obj.Length), Closer: f}
	return obj, nil
}

// Stat は、ファイルの大きさと更新の日時を返す。
func (l *Local) Stat(_ context.Context, key string) (Info, error) {
	p, err := l.Path(key)
	if err != nil {
		return Info{}, err
	}
	st, err := os.Stat(p)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return Info{}, ErrNotFound
		}
		return Info{}, err
	}
	if st.IsDir() {
		return Info{}, ErrNotFound
	}
	return Info{Key: key, Size: st.Size(), LastModified: st.ModTime()}, nil
}

// Delete は、ファイルを消す（無くても誤りにしない）。
func (l *Local) Delete(_ context.Context, key string) error {
	p, err := l.Path(key)
	if err != nil {
		return err
	}
	if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// List は、鍵が prefix で始まるファイルを渡す（「.」で始まる名前のファイル・フォルダ〈受け取りの途中の置き場など〉は渡さない）。
func (l *Local) List(ctx context.Context, prefix string, fn func(Info) error) error {
	if err := validPrefix(prefix); err != nil {
		return err
	}
	for _, cat := range l.Categories() {
		if prefix != "" && !strings.HasPrefix(cat+"/", prefix) && !strings.HasPrefix(prefix, cat+"/") {
			continue
		}
		root := l.roots[cat]
		err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				if p == root && errors.Is(err, fs.ErrNotExist) {
					return filepath.SkipDir
				}
				return err
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if d.IsDir() {
				if p != root && strings.HasPrefix(d.Name(), ".") {
					return filepath.SkipDir
				}
				return nil
			}
			if strings.HasPrefix(d.Name(), ".") || !d.Type().IsRegular() {
				return nil
			}
			rel, err := filepath.Rel(root, p)
			if err != nil {
				return nil
			}
			key := cat + "/" + filepath.ToSlash(rel)
			if ValidKey(key) != nil || !strings.HasPrefix(key, prefix) {
				return nil
			}
			info, err := d.Info()
			if err != nil {
				return nil
			}
			return fn(Info{Key: key, Size: info.Size(), LastModified: info.ModTime()})
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// clampRange は、読む範囲をファイルの大きさに合わせる（始まりがファイルの外なら ErrRangeNotSatisfiable）。
func clampRange(r Range, size int64) (int64, int64, error) {
	if r.Start < 0 || r.Start >= size {
		return 0, 0, ErrRangeNotSatisfiable
	}
	end := r.End
	if end < 0 || end >= size {
		end = size - 1
	}
	if end < r.Start {
		return 0, 0, ErrRangeNotSatisfiable
	}
	return r.Start, end, nil
}

func validSHA256(s string) bool {
	if len(s) != 64 {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

type readCloser struct {
	io.Reader
	io.Closer
}

// ctxReader は、読むたびに ctx の取り消しを確かめる。
type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (c ctxReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}
