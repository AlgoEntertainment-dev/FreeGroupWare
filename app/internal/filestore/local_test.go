package filestore_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"gyomu/app/internal/filestore"
)

func sum(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

func newLocal(t *testing.T) (*filestore.Local, string, string) {
	t.Helper()
	root := t.TempDir()
	att, docs := filepath.Join(root, "data", "attachments"), filepath.Join(root, "data", "shared-documents")
	l, err := filestore.NewLocal(map[string]string{"attachments": att, "shared-documents": docs})
	if err != nil {
		t.Fatal(err)
	}
	return l, att, docs
}

func TestLocalKeepsLayout(t *testing.T) {
	l, att, docs := newLocal(t)
	p, err := l.Path("attachments/202609/0123456789abcdef0123456789abcdef.pdf")
	if err != nil || p != filepath.Join(att, "202609", "0123456789abcdef0123456789abcdef.pdf") {
		t.Fatalf("添付の置き場がこれまでと違います: %s %v", p, err)
	}
	p, err = l.Path("shared-documents/202609/abc.xlsx")
	if err != nil || p != filepath.Join(docs, "202609", "abc.xlsx") {
		t.Fatalf("共有資料の置き場がこれまでと違います: %s %v", p, err)
	}
	if k, err := filestore.LocalKey("attachments", "202609/abc.pdf"); err != nil || k != "attachments/202609/abc.pdf" {
		t.Fatalf("LocalKey = %q %v", k, err)
	}
}

func TestLocalRefusesTraversal(t *testing.T) {
	l, _, _ := newLocal(t)
	bad := []string{
		"", "/attachments/a.pdf", "attachments/", "attachments", "attachments/../x.pdf", "attachments/./x.pdf", "../attachments/a",
		"attachments/.incoming/x.part", "attachments/.hidden", `attachments/a\b.pdf`, "attachments/a:b.pdf", "C:/x.pdf",
		"unknown/a.pdf", "attachments//a.pdf", "attachments/%2e%2e/x", `attachments/..\x`, "attachments/a b.pdf", "attachments/あ.pdf",
	}
	for _, k := range bad {
		if _, err := l.Path(k); !errors.Is(err, filestore.ErrInvalidKey) {
			t.Errorf("鍵 %q を受け付けました（%v）", k, err)
		}
		if _, err := l.Open(context.Background(), k, nil); err == nil {
			t.Errorf("鍵 %q のファイルを開けました", k)
		}
	}
}

func TestLocalPutOpenRangeStatListDelete(t *testing.T) {
	ctx := context.Background()
	l, att, _ := newLocal(t)
	data := []byte("0123456789")
	key := "attachments/202609/aaa.txt"
	if err := l.Put(ctx, key, bytes.NewReader(data), int64(len(data)), sum(data), "text/plain"); err != nil {
		t.Fatal(err)
	}
	if err := l.Put(ctx, key, bytes.NewReader(data), int64(len(data)), sum(data), "text/plain"); !errors.Is(err, filestore.ErrExists) {
		t.Fatalf("同じ鍵に上書きしました: %v", err)
	}
	// 中身が SHA-256 と合わない・大きさが違う: 何も残さない
	if err := l.Put(ctx, "attachments/202609/bad.txt", bytes.NewReader(data), 10, sum([]byte("other")), ""); !errors.Is(err, filestore.ErrIntegrity) {
		t.Fatalf("SHA-256 の違いを見つけませんでした: %v", err)
	}
	if err := l.Put(ctx, "attachments/202609/short.txt", bytes.NewReader(data), 11, sum(data), ""); !errors.Is(err, filestore.ErrIntegrity) {
		t.Fatalf("大きさの違いを見つけませんでした: %v", err)
	}
	entries, _ := os.ReadDir(filepath.Join(att, "202609"))
	if len(entries) != 1 || entries[0].Name() != "aaa.txt" {
		t.Fatalf("置けなかったファイル・一時ファイルが残っています: %v", entries)
	}

	info, err := l.Stat(ctx, key)
	if err != nil || info.Size != 10 {
		t.Fatalf("Stat = %+v %v", info, err)
	}
	read := func(rng *filestore.Range) (string, error) {
		obj, err := l.Open(ctx, key, rng)
		if err != nil {
			return "", err
		}
		defer func() { _ = obj.Body.Close() }()
		b, err := io.ReadAll(obj.Body)
		return string(b), err
	}
	for _, c := range []struct {
		rng  *filestore.Range
		want string
	}{{nil, "0123456789"}, {&filestore.Range{Start: 2, End: 5}, "2345"}, {&filestore.Range{Start: 7, End: -1}, "789"}, {&filestore.Range{Start: 8, End: 99}, "89"}} {
		if got, err := read(c.rng); err != nil || got != c.want {
			t.Errorf("範囲 %+v: %q %v, want %q", c.rng, got, err, c.want)
		}
	}
	if _, err := read(&filestore.Range{Start: 10, End: -1}); !errors.Is(err, filestore.ErrRangeNotSatisfiable) {
		t.Errorf("ファイルの外の範囲: %v", err)
	}

	// 「.」で始まるもの（受け取りの途中の置き場・一時ファイル）は一覧に出さない
	_ = os.MkdirAll(filepath.Join(att, ".incoming"), 0o700)
	_ = os.WriteFile(filepath.Join(att, ".incoming", "x.part"), []byte("x"), 0o600)
	_ = os.WriteFile(filepath.Join(att, "202609", ".put-1.tmp"), []byte("x"), 0o600)
	docData := []byte("doc")
	if err := l.Put(ctx, "shared-documents/202609/d.pdf", bytes.NewReader(docData), 3, sum(docData), ""); err != nil {
		t.Fatal(err)
	}
	list := func(prefix string) []string {
		var keys []string
		if err := l.List(ctx, prefix, func(i filestore.Info) error { keys = append(keys, i.Key); return nil }); err != nil {
			t.Fatal(err)
		}
		sort.Strings(keys)
		return keys
	}
	if got := strings.Join(list(""), ","); got != "attachments/202609/aaa.txt,shared-documents/202609/d.pdf" {
		t.Errorf("一覧 = %s", got)
	}
	if got := strings.Join(list("attachments/"), ","); got != "attachments/202609/aaa.txt" {
		t.Errorf("添付の一覧 = %s", got)
	}

	if err := l.Delete(ctx, key); err != nil {
		t.Fatal(err)
	}
	if _, err := l.Stat(ctx, key); !errors.Is(err, filestore.ErrNotFound) {
		t.Errorf("消したファイル: %v", err)
	}
	if err := l.Delete(ctx, key); err != nil {
		t.Errorf("無いファイルを消すと誤り: %v", err)
	}
}
