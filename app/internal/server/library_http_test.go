package server_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gyomu/app/internal/modules"
	"gyomu/app/internal/testfixture"
)

// 資料・リンクを HTTP で確かめる: 機能を止めたら API にも出ない・権限・部署の外には返さない・
// 危険なファイルを断る・途中で切れた送信を残さない・版の差し替えの食い違い・ダウンロードとプレビューの見出し。

const httpPDF = "%PDF-1.7\n1 0 obj\n<<>>\nendobj\n"

type upFile struct{ field, name, body string }

// multipartBody は、「meta」（JSON）とファイルの multipart の本文を作る。
func multipartBody(t *testing.T, meta any, files ...upFile) (*bytes.Buffer, string) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	if meta != nil {
		raw, err := json.Marshal(meta)
		if err != nil {
			t.Fatal(err)
		}
		w, _ := mw.CreateFormField("meta")
		_, _ = w.Write(raw)
	}
	for _, f := range files {
		w, err := mw.CreateFormFile(f.field, f.name)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write([]byte(f.body))
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	return &buf, mw.FormDataContentType()
}

// sendRaw は、Cookie と CSRF のトークンを付けて、本文をそのまま送る（応答の見出しも返す）。
func (c *client) sendRaw(method, path string, body io.Reader, contentType string) (response, http.Header) {
	c.t.Helper()
	req, err := http.NewRequest(method, c.ts.URL+path, body)
	if err != nil {
		c.t.Fatal(err)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	req.Header.Set("Origin", c.ts.URL)
	for _, ck := range c.http.Jar.Cookies(req.URL) {
		if ck.Name == "gyomu_csrf" {
			req.Header.Set("X-CSRF-Token", ck.Value)
		}
	}
	resp, err := c.http.Do(req)
	if err != nil {
		c.t.Fatalf("要求に失敗しました (%s %s): %v", method, path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(resp.Body)
	return response{status: resp.StatusCode, body: raw}, resp.Header
}

func (c *client) uploadDocs(path string, meta any, files ...upFile) response {
	c.t.Helper()
	body, ct := multipartBody(c.t, meta, files...)
	res, _ := c.sendRaw("POST", path, body, ct)
	return res
}

type libEnv struct {
	h            *harness
	admin        *client
	sales, maker *client
	salesDept    int64
	makerDept    int64
}

func newLibEnv(t *testing.T) *libEnv {
	t.Helper()
	h := newHarness(t)
	h.setup()
	for _, m := range []string{modules.Documents, modules.Links} {
		if _, err := modules.Enable(context.Background(), h.db, m, true, nil); err != nil {
			t.Fatal(err)
		}
	}
	e := &libEnv{h: h, admin: h.login("admin", adminPassword)}
	e.salesDept = testfixture.Department(t, h.db, "SALES", "営業部", 0)
	e.makerDept = testfixture.Department(t, h.db, "MAKE", "製造部", 0)
	e.sales = h.userWithRole("eigyo1", "employee", e.salesDept)
	e.maker = h.userWithRole("seizo1", "employee", e.makerDept)
	return e
}

// sharedFiles は、共有資料の置き場に残っているファイル（受け取りの途中の一時ファイルも数える）。
func (e *libEnv) sharedFiles() []string {
	var out []string
	root := filepath.Join(e.h.dataDir, "data", "shared-documents")
	_ = filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			rel, _ := filepath.Rel(root, p)
			out = append(out, filepath.ToSlash(rel))
		}
		return nil
	})
	return out
}

func itemsOf(t *testing.T, r response) []map[string]any {
	t.Helper()
	var body struct {
		Items []map[string]any `json:"items"`
	}
	r.decode(t, &body)
	return body.Items
}

// 共有資料とリンクは、それぞれ個別に止められ、止めたら API も 404（機能が無効）を返す。
func TestLibraryModulesCanBeTurnedOffIndependently(t *testing.T) {
	e := newLibEnv(t)
	ctx := context.Background()
	mustStatus(t, e.admin.do("GET", "/api/documents", nil), http.StatusOK, "共有資料の一覧")
	mustStatus(t, e.admin.do("GET", "/api/links", nil), http.StatusOK, "リンクの一覧")

	if _, err := modules.Disable(ctx, e.h.db, modules.Documents, nil); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"/api/documents", "/api/documents/meta", "/api/documents/1", "/api/documents/1/versions/1/download"} {
		if r := e.admin.do("GET", p, nil); r.status != http.StatusNotFound || errorCode(t, r) != "module_disabled" {
			t.Errorf("止めた共有資料 %s: %d %s", p, r.status, r.errorMessage())
		}
	}
	if r := e.admin.uploadDocs("/api/documents", map[string]any{"target_all": true}, upFile{"files", "a.pdf", httpPDF}); r.status != http.StatusNotFound {
		t.Errorf("止めた共有資料への登録: %d", r.status)
	}
	mustStatus(t, e.admin.do("GET", "/api/links", nil), http.StatusOK, "共有資料を止めてもリンクは使える")

	if _, err := modules.Disable(ctx, e.h.db, modules.Links, nil); err != nil {
		t.Fatal(err)
	}
	if r := e.admin.do("GET", "/api/links", nil); r.status != http.StatusNotFound {
		t.Errorf("止めたリンク: %d", r.status)
	}
	if _, err := modules.Enable(ctx, e.h.db, modules.Documents, true, nil); err != nil {
		t.Fatal(err)
	}
	mustStatus(t, e.admin.do("GET", "/api/documents", nil), http.StatusOK, "有効に戻した共有資料")
}

// 登録・一覧・詳細・ダウンロード・プレビュー・版の差し替えと戻し。部署の外の人・権限の無い人には返さない。
func TestDocumentsOverHTTP(t *testing.T) {
	e := newLibEnv(t)
	meta := map[string]any{"department_ids": []int64{e.salesDept}, "tags": []string{"手順"}}
	res := e.admin.uploadDocs("/api/documents", meta, upFile{"files", "営業の手順.pdf", httpPDF}, upFile{"files", "価格表.csv", "品目,価格\r\nA,100\r\n"})
	mustStatus(t, res, http.StatusCreated, "資料の登録")
	var created struct {
		IDs []int64 `json:"ids"`
	}
	res.decode(t, &created)
	if len(created.IDs) != 2 {
		t.Fatalf("登録した資料: %v", created.IDs)
	}
	id := created.IDs[0]

	if items := itemsOf(t, e.sales.do("GET", "/api/documents", nil)); len(items) != 2 {
		t.Errorf("営業部の人の一覧: %d 件", len(items))
	}
	if items := itemsOf(t, e.maker.do("GET", "/api/documents", nil)); len(items) != 0 {
		t.Errorf("製造部の人に営業部の資料が見えます: %d 件", len(items))
	}
	for _, p := range []string{fmt.Sprintf("/api/documents/%d", id), fmt.Sprintf("/api/documents/%d/versions/1/download", id),
		fmt.Sprintf("/api/documents/%d/versions/1/preview", id)} {
		if r := e.maker.do("GET", p, nil); r.status != http.StatusNotFound {
			t.Errorf("部署の外の人 %s: %d", p, r.status)
		}
	}
	// 権限の無い人の API の直接の呼び出し
	if r := e.sales.uploadDocs("/api/documents", meta, upFile{"files", "勝手に.pdf", httpPDF}); r.status != http.StatusForbidden {
		t.Errorf("追加の権限の無い人の登録: %d", r.status)
	}
	if r := e.sales.do("DELETE", fmt.Sprintf("/api/documents/%d?version=1", id), nil); r.status != http.StatusForbidden {
		t.Errorf("削除の権限の無い人の削除: %d", r.status)
	}
	if r := e.sales.do("POST", fmt.Sprintf("/api/documents/%d/versions/1/restore", id), map[string]any{"base_version": 1}); r.status != http.StatusForbidden {
		t.Errorf("復元の権限の無い人の復元: %d", r.status)
	}

	// ダウンロードは添付として、プレビューは PDF・画像だけを画面の中で
	res, h := e.sales.sendRaw("GET", fmt.Sprintf("/api/documents/%d/versions/1/download", id), nil, "")
	if res.status != http.StatusOK || string(res.body) != httpPDF || !strings.HasPrefix(h.Get("Content-Disposition"), "attachment;") ||
		!strings.Contains(h.Get("Content-Disposition"), "filename*=UTF-8''") || h.Get("Content-Type") != "application/pdf" || h.Get("X-Content-Type-Options") != "nosniff" {
		t.Errorf("ダウンロード: %d %v", res.status, h)
	}
	res, h = e.sales.sendRaw("GET", fmt.Sprintf("/api/documents/%d/versions/1/preview", id), nil, "")
	if res.status != http.StatusOK || !strings.HasPrefix(h.Get("Content-Disposition"), "inline;") || !strings.Contains(h.Get("Content-Security-Policy"), "object-src 'self'") {
		t.Errorf("PDF のプレビュー: %d %v", res.status, h)
	}
	if r := e.sales.do("GET", fmt.Sprintf("/api/documents/%d/versions/1/preview", created.IDs[1]), nil); r.status != http.StatusBadRequest {
		t.Errorf("CSV のプレビュー: %d", r.status)
	}

	// 新しい版への差し替え（読んだときの版と違えば、上書きしない）と、過去の版への戻し
	up := func(base int, name string) response {
		body, ct := multipartBody(t, map[string]any{"base_version": base, "note": "改訂"}, upFile{"file", name, httpPDF + name})
		r, _ := e.admin.sendRaw("POST", fmt.Sprintf("/api/documents/%d/versions", id), body, ct)
		return r
	}
	mustStatus(t, up(1, "営業の手順_改訂.pdf"), http.StatusCreated, "新しい版")
	if r := up(1, "営業の手順_別の改訂.pdf"); r.status != http.StatusConflict || errorCode(t, r) != "document_version_conflict" {
		t.Errorf("同時の差し替え: %d %s", r.status, r.errorMessage())
	}
	mustStatus(t, e.admin.do("POST", fmt.Sprintf("/api/documents/%d/versions/1/restore", id), map[string]any{"base_version": 2}), http.StatusCreated, "第 1 版に戻す")
	var d struct {
		CurrentVersion int `json:"current_version"`
		Versions       []struct {
			No           int  `json:"no"`
			RestoredFrom *int `json:"restored_from"`
		} `json:"versions"`
	}
	e.sales.do("GET", fmt.Sprintf("/api/documents/%d", id), nil).decode(t, &d)
	if d.CurrentVersion != 3 || len(d.Versions) != 3 || d.Versions[0].RestoredFrom == nil || *d.Versions[0].RestoredFrom != 1 {
		t.Errorf("版: %+v", d)
	}
	var downloads int
	_ = e.h.db.Read().QueryRowContext(context.Background(), `SELECT COUNT(*) FROM audit_log WHERE target_type = 'document' AND summary LIKE '%ダウンロードしました%'`).Scan(&downloads)
	if downloads != 1 {
		t.Errorf("ダウンロードの操作履歴: %d 件", downloads)
	}
}

// 危険なファイル（実行ファイル・HTML・拡張子を偽ったもの・マクロ付き）は断り、受け取ったものを残さない。
// 通信が途中で切れた送信も残さない。
func TestDocumentUploadsRejectDangerousAndInterrupted(t *testing.T) {
	e := newLibEnv(t)
	meta := map[string]any{"target_all": true}
	for _, f := range []upFile{
		{"files", "setup.exe", "MZ\x90\x00"},
		{"files", "page.html", "<html><script>alert(1)</script></html>"},
		{"files", "偽物.pdf", "<html><script>alert(1)</script></html>"},
		{"files", "マクロ.xlsm", "PK\x03\x04"},
		{"files", `..\..\Windows\win.ini`, "[x]"},
	} {
		if r := e.admin.uploadDocs("/api/documents", meta, f); r.status != http.StatusUnprocessableEntity || errorCode(t, r) != "document_file_rejected" {
			t.Errorf("%s: %d %s", f.name, r.status, r.errorMessage())
		}
	}
	// 安全なファイルと危険なファイルを一度に送ったら、1 つも登録しない
	if r := e.admin.uploadDocs("/api/documents", meta, upFile{"files", "よい.pdf", httpPDF}, upFile{"files", "悪い.exe", "MZ"}); r.status != http.StatusUnprocessableEntity {
		t.Errorf("安全なファイルと危険なファイル: %d", r.status)
	}
	// 途中で切れた送信（閉じの区切りの前で終わる本文）
	body, ct := multipartBody(t, meta, upFile{"files", "大きな資料.pdf", httpPDF + strings.Repeat("0", 4096)})
	cut := bytes.NewReader(body.Bytes()[:body.Len()-3000])
	if r, _ := e.admin.sendRaw("POST", "/api/documents", cut, ct); r.status != http.StatusBadRequest || errorCode(t, r) != "upload_interrupted" {
		t.Errorf("途中で切れた送信: %d %s", r.status, r.errorMessage())
	}
	if files := e.sharedFiles(); len(files) != 0 {
		t.Errorf("断った・途中で切れたファイルが残っています: %v", files)
	}
	if items := itemsOf(t, e.admin.do("GET", "/api/documents", nil)); len(items) != 0 {
		t.Errorf("断ったのに資料があります: %v", items)
	}
}

// リンク: 危険な URL は断り、http・秘密の情報らしいものは確かめてから保存する。部署の外の人・管理できない人には返さない。
func TestLinksOverHTTP(t *testing.T) {
	e := newLibEnv(t)
	add := func(body map[string]any) response { return e.admin.do("POST", "/api/links", body) }
	mustStatus(t, add(map[string]any{"title": "得意先の EDI", "url": "https://edi.example.jp/", "department_ids": []int64{e.salesDept}, "enabled": true, "open_new_tab": true}), http.StatusCreated, "営業部のリンク")
	mustStatus(t, add(map[string]any{"title": "会社のホームページ", "url": "https://www.example.jp/", "target_all": true, "enabled": true}), http.StatusCreated, "全社のリンク")
	mustStatus(t, add(map[string]any{"title": "止めたリンク", "url": "https://old.example.jp/", "target_all": true, "enabled": false}), http.StatusCreated, "無効のリンク")
	if r := add(map[string]any{"title": "悪い", "url": "javascript:alert(1)", "target_all": true}); r.status != http.StatusUnprocessableEntity {
		t.Errorf("javascript: の URL: %d", r.status)
	}
	if r := add(map[string]any{"title": "古い社内", "url": "http://intranet.example.local/", "target_all": true, "enabled": true}); errorCode(t, r) != "link_url_warning" {
		t.Errorf("http の URL: %d %s", r.status, r.errorMessage())
	}
	mustStatus(t, add(map[string]any{"title": "古い社内", "url": "http://intranet.example.local/", "target_all": true, "enabled": true, "acknowledge_warnings": true}), http.StatusCreated, "確かめたうえでの保存")

	titles := func(c *client) string {
		var out []string
		for _, it := range itemsOf(t, c.do("GET", "/api/links", nil)) {
			out = append(out, fmt.Sprint(it["title"]))
		}
		return strings.Join(out, ",")
	}
	if got := titles(e.sales); !strings.Contains(got, "得意先の EDI") || strings.Contains(got, "止めたリンク") {
		t.Errorf("営業部の人: %s", got)
	}
	if got := titles(e.maker); strings.Contains(got, "得意先の EDI") || strings.Contains(got, "止めたリンク") || !strings.Contains(got, "会社のホームページ") {
		t.Errorf("製造部の人: %s", got)
	}
	if !strings.Contains(titles(e.admin), "止めたリンク") {
		t.Error("管理者に無効のリンクが見えません")
	}
	if r := e.sales.do("POST", "/api/links", map[string]any{"title": "x", "url": "https://x.example.jp/", "target_all": true}); r.status != http.StatusForbidden {
		t.Errorf("管理の権限の無い人の登録: %d", r.status)
	}
}
