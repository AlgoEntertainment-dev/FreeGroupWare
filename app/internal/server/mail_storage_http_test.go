package server_test

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"gyomu/app/internal/filestore"
	"gyomu/app/internal/storagequota"
)

// 社内メールの添付を、添付・共有資料と同じファイルの置き場（storagequota・filestore）に
// 載せたことを HTTP で確かめる。

// mailVault は、試験のサーバーと同じローカルの置き場（業務データの場所の mail-attachments）を、業務の関数から使うために作る。
func (h *harness) mailVault(t *testing.T) *storagequota.Service {
	t.Helper()
	v, err := storagequota.NewLocal(h.db, map[string]string{storagequota.CategoryMailAttachments: h.mailDir()})
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// storageUsed は、会社の使用量（storage_usage。行が無ければ 0）。
func (h *harness) storageUsed(t *testing.T, tenant string) int64 {
	t.Helper()
	var n int64
	err := h.db.Read().QueryRowContext(context.Background(), `SELECT used_bytes FROM storage_usage WHERE tenant_id = ?`, tenant).Scan(&n)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		t.Fatal(err)
	}
	return n
}

// mailStoredRow は、社内メールの添付の、置いたファイルの記録（stored_file）。
type mailStoredRow struct {
	Tenant, Category, StoredName, Key, OriginalName, SHA256 string
	Size                                                    int64
	CreatedBy                                               sql.NullInt64
	Purged                                                  bool
}

// mailStored は、社内メールの添付 attID の、置いたファイルの記録を返す（無ければ false）。
func (h *harness) mailStored(t *testing.T, attID int64) (mailStoredRow, bool) {
	t.Helper()
	var r mailStoredRow
	err := h.db.Read().QueryRowContext(context.Background(), `
        SELECT tenant_id, category, stored_name, storage_key, original_filename, sha256, size_bytes, created_by, purged_at IS NOT NULL
        FROM stored_file WHERE owner_kind = ? AND owner_id = ?`, storagequota.OwnerMailAttachment, attID).
		Scan(&r.Tenant, &r.Category, &r.StoredName, &r.Key, &r.OriginalName, &r.SHA256, &r.Size, &r.CreatedBy, &r.Purged)
	if errors.Is(err, sql.ErrNoRows) {
		return r, false
	}
	if err != nil {
		t.Fatal(err)
	}
	return r, true
}

// mailAttachmentFile は、社内メールの添付 attID の保存の名前と SHA-256（mail_attachment）。
func (h *harness) mailAttachmentFile(t *testing.T, attID int64) (stored, sum string) {
	t.Helper()
	if err := h.db.Read().QueryRowContext(context.Background(), `SELECT stored_name, sha256 FROM mail_attachment WHERE id = ?`, attID).
		Scan(&stored, &sum); err != nil {
		t.Fatalf("添付 %d が見つかりません: %v", attID, err)
	}
	return stored, sum
}

// checkMailHeaders は、社内メールの添付の受け取りの見出しを確かめる（形式はサーバーで決める・必ず添付として保存させる・画面の中で動かさない）。
func checkMailHeaders(t *testing.T, hdr http.Header) {
	t.Helper()
	for k, want := range map[string]string{
		"Content-Type": "application/pdf", "X-Content-Type-Options": "nosniff",
		"Content-Security-Policy": "default-src 'none'; sandbox", "Cache-Control": "private, no-store",
	} {
		if got := hdr.Get(k); got != want {
			t.Errorf("見出し %s: %q（%q のはず）", k, got, want)
		}
	}
	if cd := hdr.Get("Content-Disposition"); !strings.HasPrefix(cd, "attachment;") || !strings.Contains(cd, "filename*=UTF-8''") {
		t.Errorf("Content-Disposition: %q", cd)
	}
}

// mailReconcileView は、置き場の照らし合わせの結果（数だけ）。
type mailReconcileView struct {
	Records  int `json:"records"`
	Objects  int `json:"objects"`
	Missing  int `json:"missing_count"`
	Orphans  int `json:"orphan_count"`
	Mismatch int `json:"size_mismatch_count"`
}

// mailReconcile は、管理者の画面の「照らし合わせ」を行う（鍵を出さないことも確かめる）。
func mailReconcile(t *testing.T, admin *client) mailReconcileView {
	t.Helper()
	res := admin.do("POST", "/api/file-storage/reconcile", map[string]any{})
	mailExpect(t, res, http.StatusOK, "照らし合わせ")
	if strings.Contains(string(res.body), "tenants/") || strings.Contains(string(res.body), "mail-attachments/") {
		t.Errorf("照らし合わせの応答に置き場の鍵を出しました: %s", res.body)
	}
	var v mailReconcileView
	res.decode(t, &v)
	return v
}

// rawMailUpload は、mailUpload と同じ送り方で、試験を止めずに送る（ほかの goroutine から使う。送れなければ状態 -1）。
func rawMailUpload(c *client, draftID int64, name string, content []byte) response {
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	part, err := mw.CreateFormFile("file", name)
	if err == nil {
		_, err = part.Write(content)
	}
	if err == nil {
		err = mw.Close()
	}
	if err != nil {
		return response{status: -1, body: []byte(err.Error())}
	}
	req, err := http.NewRequest("POST", fmt.Sprintf("%s/api/mail/drafts/%d/attachments", c.ts.URL, draftID), &body)
	if err != nil {
		return response{status: -1, body: []byte(err.Error())}
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("Origin", c.ts.URL)
	for _, ck := range c.http.Jar.Cookies(req.URL) {
		if ck.Name == "gyomu_csrf" {
			req.Header.Set("X-CSRF-Token", ck.Value)
		}
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return response{status: -1, body: []byte(err.Error())}
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(resp.Body)
	return response{status: resp.StatusCode, body: raw}
}

// ローカル版: 社内メールの添付は、これまでと同じ業務データの場所の mail-attachments/<年月>/<ID><拡張子> に置き、置いたファイルの記録
// （会社 local・鍵 mail-attachments/<保存名>・持ち主 mail_attachment）と使用量に入る（保存容量の画面・照らし合わせにも入る）。
// 受け取り（範囲も）の見出しは社内メールの決まりのまま。外すと、記録に完全に消した日時が入り、使用量が戻り、実体も消える。
func TestMailAttachmentsInLocalStorage(t *testing.T) {
	e := newMailEnv(t)
	h := e.h
	d := e.a.mailDraft(t, []int64{e.bID}, "ローカルの添付")
	content := mailPDF("ローカルに置く")
	res := e.a.mailUpload(d.ID, "ローカル.pdf", content)
	mailExpect(t, res, http.StatusCreated, "添付を足す")
	attID := fsCreatedID(t, res)
	stored, sum := h.mailAttachmentFile(t, attID)
	if !regexp.MustCompile(`^\d{6}/[0-9a-f]{32}\.pdf$`).MatchString(stored) {
		t.Fatalf("保存の名前の形: %s", stored)
	}
	if b, err := os.ReadFile(filepath.Join(h.mailDir(), filepath.FromSlash(stored))); err != nil || !bytes.Equal(b, content) {
		t.Fatalf("業務データの場所の mail-attachments に置かれていません: %v", err)
	}
	rec, ok := h.mailStored(t, attID)
	if !ok || rec.Tenant != storagequota.LocalTenant || rec.Category != storagequota.CategoryMailAttachments ||
		rec.Key != storagequota.CategoryMailAttachments+"/"+stored || rec.StoredName != stored || rec.SHA256 != sum ||
		rec.Size != int64(len(content)) || rec.OriginalName != "ローカル.pdf" || !rec.CreatedBy.Valid || rec.CreatedBy.Int64 != e.aID || rec.Purged {
		t.Fatalf("置いたファイルの記録: %+v（保存名 %s）", rec, stored)
	}
	if got := h.storageUsed(t, storagequota.LocalTenant); got != int64(len(content)) {
		t.Fatalf("使用量 %d（%d のはず）", got, len(content))
	}
	if v := e.admin.storage(t); v.UsedBytes != int64(len(content)) || v.FileCount != 1 || v.StoreKind != filestore.KindLocal || !v.CanReconcile {
		t.Fatalf("保存容量の画面: %+v", v)
	}
	if rep := mailReconcile(t, e.admin); rep.Records != 1 || rep.Objects != 1 || rep.Missing+rep.Orphans+rep.Mismatch != 0 {
		t.Fatalf("照らし合わせ: %+v", rep)
	}
	st, body, hdr := download(t, e.a, fmt.Sprintf("/api/mail/attachments/%d", attID), "bytes=0-7")
	if st != http.StatusPartialContent || string(body) != "%PDF-1.7" || hdr.Get("Content-Range") != fmt.Sprintf("bytes 0-7/%d", len(content)) {
		t.Fatalf("範囲の受け取り: %d %q %s", st, body, hdr.Get("Content-Range"))
	}
	checkMailHeaders(t, hdr)
	mailExpect(t, e.a.do("DELETE", fmt.Sprintf("/api/mail/drafts/%d/attachments/%d", d.ID, attID), nil), http.StatusOK, "添付を外す")
	if rec, _ := h.mailStored(t, attID); !rec.Purged {
		t.Error("外した添付の記録に、完全に消した日時が入っていません")
	}
	if got := h.storageUsed(t, storagequota.LocalTenant); got != 0 {
		t.Errorf("外したあとの使用量 %d", got)
	}
	if n := countTree(h.mailDir()); n != 0 {
		t.Errorf("外した添付の実体が残っています: %d", n)
	}
}

// 検査のあいだに下書きを送ったら、その添付は足さない（同じ取引の中で下書きであることを確かめる）。置き場に置いたものは消し、
// 使用量・記録も残さない。
func TestMailAttachmentSentDuringScanLeavesNothing(t *testing.T) {
	e := newMailEnv(t)
	h := e.h
	d := e.a.mailDraft(t, []int64{e.bID}, "検査のあいだに送る")
	h.scanner.SetDelay(700 * time.Millisecond)
	done := make(chan response, 1)
	go func() { done <- rawMailUpload(e.a, d.ID, "遅い検査.pdf", mailPDF("遅い検査")) }()
	deadline := time.Now().Add(10 * time.Second)
	for h.scanner.Calls() == 0 {
		if time.Now().After(deadline) {
			t.Fatal("検査が始まりません")
		}
		time.Sleep(5 * time.Millisecond)
	}
	e.a.mailSendDraft(t, d)
	res := <-done
	h.scanner.SetDelay(0)
	mailExpect(t, res, http.StatusConflict, "送ったあとに届いた添付")
	if code, _, _ := mailErr(res); code != "mail_already_sent" {
		t.Errorf("誤りの種類: %s", code)
	}
	if n := countTree(h.mailDir()); n != 0 {
		t.Errorf("置き場に残りました: %d", n)
	}
	if got := h.storageUsed(t, storagequota.LocalTenant); got != 0 {
		t.Errorf("使用量 %d", got)
	}
	for _, q := range []string{`SELECT COUNT(*) FROM stored_file`, `SELECT COUNT(*) FROM mail_attachment`} {
		if n := h.mailCount(t, q); n != 0 {
			t.Errorf("%s: %d", q, n)
		}
	}
	h.quarantineEmpty(t)
}
