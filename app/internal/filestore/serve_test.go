package filestore_test

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"gyomu/app/internal/filestore"
)

const (
	testCSP         = "default-src 'none'; img-src 'self'; style-src 'unsafe-inline'; frame-ancestors 'none'; sandbox"
	testDisposition = `attachment; filename="report.pdf"; filename*=UTF-8''report.pdf`
)

func serve(t *testing.T, st filestore.Store, key, rangeHeader string, o filestore.ServeOptions) (*httptest.ResponseRecorder, error) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/download", nil)
	if rangeHeader != "" {
		req.Header.Set("Range", rangeHeader)
	}
	rec := httptest.NewRecorder()
	err := filestore.Serve(rec, req, st, key, o)
	return rec, err
}

func checkSafeHeaders(t *testing.T, rec *httptest.ResponseRecorder, disposition, csp string) {
	t.Helper()
	h := rec.Header()
	if h.Get("Content-Type") != "application/pdf" || h.Get("X-Content-Type-Options") != "nosniff" ||
		h.Get("Cache-Control") != "private, no-store" || h.Get("Content-Disposition") != disposition || h.Get("Content-Security-Policy") != csp {
		t.Errorf("見出しが違います: %v", h)
	}
}

func TestServeLocalWithRange(t *testing.T) {
	ctx := context.Background()
	l, _, _ := newLocal(t)
	data := []byte("%PDF-1.4 0123456789")
	key := "shared-documents/202609/r.pdf"
	if err := l.Put(ctx, key, bytes.NewReader(data), int64(len(data)), sum(data), ""); err != nil {
		t.Fatal(err)
	}
	opts := filestore.ServeOptions{ContentType: "application/pdf", Disposition: testDisposition}
	rec, err := serve(t, l, key, "", opts)
	if err != nil || rec.Code != http.StatusOK || !bytes.Equal(rec.Body.Bytes(), data) || rec.Header().Get("Content-Length") != "19" {
		t.Fatalf("全体: %d %q %v", rec.Code, rec.Body.String(), err)
	}
	checkSafeHeaders(t, rec, testDisposition, "")
	rec, _ = serve(t, l, key, "bytes=9-12", opts)
	if rec.Code != http.StatusPartialContent || rec.Body.String() != "0123" || rec.Header().Get("Content-Range") != "bytes 9-12/19" {
		t.Fatalf("範囲: %d %q %s", rec.Code, rec.Body.String(), rec.Header().Get("Content-Range"))
	}
	checkSafeHeaders(t, rec, testDisposition, "")
	rec, _ = serve(t, l, key, "bytes=50-", opts)
	if rec.Code != http.StatusRequestedRangeNotSatisfiable {
		t.Fatalf("外の範囲: %d", rec.Code)
	}
	// 無いファイルは、見出しを書く前に ErrNotFound（呼ぶ側が 404 にする）
	rec, err = serve(t, l, "shared-documents/202609/none.pdf", "", opts)
	if !errors.Is(err, filestore.ErrNotFound) || rec.Body.Len() != 0 || rec.Header().Get("Content-Type") != "" {
		t.Fatalf("無いファイル: %v %d", err, rec.Body.Len())
	}
	// 画面の中で見せる（CSP を付ける）
	inline := filestore.ServeOptions{ContentType: "application/pdf", Disposition: "inline" + strings.TrimPrefix(testDisposition, "attachment"), CSP: testCSP}
	rec, _ = serve(t, l, key, "", inline)
	checkSafeHeaders(t, rec, inline.Disposition, testCSP)
}
