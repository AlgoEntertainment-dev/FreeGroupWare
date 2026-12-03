package server_test

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"gyomu/app/internal/attach"
	"gyomu/app/internal/filestore"
	"gyomu/app/internal/modules"
	"gyomu/app/internal/server"
	"gyomu/app/internal/storagequota"
)

// ファイルの置き場（業務データの場所のフォルダ）を HTTP で確かめる。

// newFileStorageHarness は、置き場（storagequota）を差し替えた親機を作る（添付と共有資料が同じ置き場を使う）。
func newFileStorageHarness(t *testing.T, build func(o *server.Options) *storagequota.Service) *harness {
	t.Helper()
	h := newHarnessWith(t, func(o *server.Options) {
		files := build(o)
		o.FileStore = files
		o.Attach = attach.NewManager(attach.Options{DB: o.DB, Dir: o.Config.AttachmentDir(), MaxBytes: o.Config.AttachmentMaxBytes(),
			AllowedExt: o.Config.Storage.AttachmentAllowedExt, Intake: o.FileScan, Files: files})
	})
	h.setup()
	for _, m := range []string{modules.Employee, modules.Documents} {
		if _, err := modules.Enable(context.Background(), h.db, m, true, nil); err != nil {
			t.Fatal(err)
		}
	}
	return h
}

func localStore(t *testing.T, o *server.Options) filestore.Store {
	t.Helper()
	st, err := filestore.NewLocal(map[string]string{
		storagequota.CategoryAttachments:     o.Config.AttachmentDir(),
		storagequota.CategorySharedDocuments: o.Config.SharedDocumentDir(),
		storagequota.CategoryMailAttachments: o.Config.MailAttachmentDir(),
	})
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func pdfOf(n int) []byte {
	head := "%PDF-1.7\n"
	return []byte(head + strings.Repeat("0", n-len(head)))
}

type storageView struct {
	UsedBytes    int64  `json:"used_bytes"`
	FileCount    int64  `json:"file_count"`
	StoreKind    string `json:"store_kind"`
	CanReconcile bool   `json:"can_reconcile"`
}

func (c *client) storage(t *testing.T) storageView {
	t.Helper()
	var v storageView
	res := c.do("GET", "/api/file-storage", nil)
	mustStatus(t, res, http.StatusOK, "ファイルの保存容量")
	res.decode(t, &v)
	return v
}

func fsCreatedID(t *testing.T, r response) int64 {
	t.Helper()
	var body struct {
		ID int64 `json:"id"`
	}
	r.decode(t, &body)
	return body.ID
}

func download(t *testing.T, c *client, path, rangeHeader string) (int, []byte, http.Header) {
	t.Helper()
	req, err := http.NewRequest("GET", c.ts.URL+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Origin", c.ts.URL)
	if rangeHeader != "" {
		req.Header.Set("Range", rangeHeader)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, b, resp.Header
}

// 添付・共有資料を置くと、使用量（大きさ・数）が増え、受け取れる（全体・範囲）。照らし合わせは、記録と置き場が合っていれば違いなし。
func TestLocalFileStorageUsageAndReconcile(t *testing.T) {
	h := newFileStorageHarness(t, func(o *server.Options) *storagequota.Service {
		return storagequota.New(storagequota.Options{DB: o.DB, Store: localStore(t, o)})
	})
	admin := h.login("admin", adminPassword)
	emp := h.enableEmployees(t)
	content := pdfOf(300)
	res := admin.upload("employee", emp, "契約書.pdf", content)
	mustStatus(t, res, http.StatusCreated, "添付")
	attID := fsCreatedID(t, res)
	res = admin.uploadDocs("/api/documents", map[string]any{"target_all": true}, upFile{"files", "規程.pdf", httpPDF})
	mustStatus(t, res, http.StatusCreated, "共有資料")
	v := admin.storage(t)
	if v.UsedBytes != int64(len(content)+len(httpPDF)) || v.FileCount != 2 || v.StoreKind != "local" || !v.CanReconcile {
		t.Fatalf("使用量: %+v", v)
	}

	st, body, hdr := download(t, admin, fmt.Sprintf("/api/attachments/%d/download", attID), "")
	if st != http.StatusOK || !bytes.Equal(body, content) || hdr.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("添付を受け取れません: %d %v", st, hdr)
	}
	st, body, hdr = download(t, admin, fmt.Sprintf("/api/attachments/%d/download", attID), "bytes=0-7")
	if st != http.StatusPartialContent || string(body) != "%PDF-1.7" || hdr.Get("Content-Range") != fmt.Sprintf("bytes 0-7/%d", len(content)) {
		t.Fatalf("範囲の受け取り: %d %q %s", st, body, hdr.Get("Content-Range"))
	}

	freshAuth(t, admin, adminPassword)
	var rep struct {
		Records           int `json:"records"`
		MissingCount      int `json:"missing_count"`
		OrphanCount       int `json:"orphan_count"`
		SizeMismatchCount int `json:"size_mismatch_count"`
	}
	r := admin.do("POST", "/api/file-storage/reconcile", map[string]any{})
	mustStatus(t, r, http.StatusOK, "照らし合わせ")
	r.decode(t, &rep)
	if rep.Records != 2 || rep.MissingCount != 0 || rep.OrphanCount != 0 || rep.SizeMismatchCount != 0 {
		t.Fatalf("照らし合わせ: %+v", rep)
	}

}
