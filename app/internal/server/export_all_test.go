package server_test

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gyomu/app/internal/server"
)

// 全データの書き出しには、共有資料の実体（ファイル）も入る（利用を止めているあいだも、自分のデータを取り出せるように）。
// 受け取りの途中のもの（.incoming）は入れない。中身（SHA-256）と件数が合う。
func TestExportAllIncludesSharedDocuments(t *testing.T) {
	var docDir string
	h := newHarnessWith(t, func(o *server.Options) { docDir = o.Config.SharedDocumentDir() })
	h.setup()
	admin := h.login("admin", adminPassword)

	content := []byte("%PDF-1.4\n共有資料の書き出しの試験\n")
	for _, f := range []struct {
		rel  string
		body []byte
	}{
		{filepath.Join("202609", "abc123.pdf"), content},
		{filepath.Join(".incoming", "x.part"), []byte("受け取りの途中")},
	} {
		p := filepath.Join(docDir, f.rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, f.body, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	res := admin.do("GET", "/api/export/all", nil)
	mustStatus(t, res, http.StatusOK, "全データの書き出し")
	zr, err := zip.NewReader(bytes.NewReader(res.body), int64(len(res.body)))
	if err != nil {
		t.Fatal(err)
	}
	files := map[string][]byte{}
	for _, f := range zr.File {
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		b, err := io.ReadAll(rc)
		_ = rc.Close()
		if err != nil {
			t.Fatal(err)
		}
		files[f.Name] = b
	}
	got, ok := files["共有資料/202609/abc123.pdf"]
	if !ok || sha256.Sum256(got) != sha256.Sum256(content) {
		t.Errorf("共有資料の実体が書き出しに入っていないか、中身が違います（入っている: %v）", ok)
	}
	for name := range files {
		if strings.Contains(name, ".incoming") {
			t.Errorf("受け取りの途中のものを書き出しました: %s", name)
		}
	}
	var info struct {
		SharedDocumentCount int   `json:"shared_document_count"`
		SharedDocumentBytes int64 `json:"shared_document_bytes"`
	}
	if err := json.Unmarshal(files["export-info.json"], &info); err != nil {
		t.Fatal(err)
	}
	if info.SharedDocumentCount != 1 || info.SharedDocumentBytes != int64(len(content)) {
		t.Errorf("要約の共有資料の件数・大きさ: %+v", info)
	}
	if readme := string(files["はじめにお読みください.txt"]); !strings.Contains(readme, "共有資料/") {
		t.Errorf("説明書きに共有資料の説明がありません")
	}
}
