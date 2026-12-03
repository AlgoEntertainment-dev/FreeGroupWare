package server_test

import (
	"bytes"
	"context"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gyomu/app/internal/filescan"
	"gyomu/app/internal/filescan/scantest"
	"gyomu/app/internal/modules"
	"gyomu/app/internal/server"
)

// 受け取るファイルの共通の口（ウイルス検査）の HTTP の試験。本物のウイルス対策ソフトは呼ばず、
// 差し替えの検査器（scantest。中身に scantest.Marker があれば「見つけた」と答える）で、見つけた・使えないを作る。

// quarantineEmpty は、受け取りの隔離の場所に何も残っていないことを確かめる。
func (h *harness) quarantineEmpty(t *testing.T) {
	t.Helper()
	if entries, _ := os.ReadDir(h.quarantine); len(entries) != 0 {
		t.Errorf("隔離の場所に残っています: %d 件", len(entries))
	}
}

// scanRecords は、検査の記録（経路・判定・登録した先）を古い順に返す。
func (h *harness) scanRecords(t *testing.T) []string {
	t.Helper()
	rows, err := h.db.Read().QueryContext(context.Background(),
		`SELECT channel || ' ' || verdict || ' ' || COALESCE(target_type, '-') FROM file_scan ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	return out
}

// storedFiles は、業務データの場所の下 sub に置かれたファイルの数。
func (h *harness) storedFiles(sub string) int {
	n := 0
	_ = filepath.WalkDir(filepath.Join(h.dataDir, "data", sub), func(_ string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			n++
		}
		return nil
	})
	return n
}

// 添付・共有資料（新規・新しい版）・API から直接送ったファイルは、すべて同じ受け取りの口（形式の確かめとウイルスの検査）を通り、
// 検査の記録が登録した先と結び付く。API から直接送るときの Content-Type（application/pdf など）は信じず、中身で確かめる。
func TestAllUploadRoutesUseTheSameIntake(t *testing.T) {
	e := newLibEnv(t)
	h := e.h

	createdID(t, e.admin.upload("company", 1, "登記簿.pdf", []byte(httpPDF)), "添付")
	id := createdID(t, e.admin.uploadDocs("/api/documents", map[string]any{"target_all": true}, upFile{"files", "手順.pdf", httpPDF}), "共有資料")
	body, ct := multipartBody(t, map[string]any{"base_version": 1, "note": "改訂"}, upFile{"file", "手順_改訂.pdf", httpPDF + "% 改訂\n"})
	if r, _ := e.admin.sendRaw("POST", fmt.Sprintf("/api/documents/%d/versions", id), body, ct); r.status != http.StatusCreated {
		t.Fatalf("新しい版: %d %s", r.status, r.errorMessage())
	}
	if n := h.scanner.Calls(); n != 3 {
		t.Errorf("検査器を呼んだ回数: %d（添付・共有資料・新しい版の 3 回のはず）", n)
	}

	// API から直接: PDF と名乗る（Content-Type も application/pdf）実行ファイルは、中身で断る
	var raw bytes.Buffer
	mw := multipart.NewWriter(&raw)
	_ = mw.WriteField("owner_type", "company")
	_ = mw.WriteField("owner_id", "1")
	part, err := mw.CreatePart(textproto.MIMEHeader{
		"Content-Disposition": {`form-data; name="file"; filename="請求書.pdf"`},
		"Content-Type":        {"application/pdf"},
	})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = part.Write([]byte("MZ\x90\x00\x03\x00\x00\x00"))
	_ = mw.Close()
	if r, _ := e.admin.sendRaw("POST", "/api/attachments", &raw, mw.FormDataContentType()); r.status != http.StatusUnprocessableEntity {
		t.Errorf("PDF と名乗る実行ファイル: %d %s", r.status, r.errorMessage())
	}

	want := "attachment clean attachment|document clean document_version|document_version clean document_version|attachment rejected -"
	if got := strings.Join(h.scanRecords(t), "|"); got != want {
		t.Errorf("検査の記録: %s", got)
	}
	h.quarantineEmpty(t)
}

// ウイルスが見つかった・検査器を使えないときは受け付けず、何も残さない。一般の社員には「安全を確かめられなかった」ことだけを返し、
// 内部の場所・検査器の名前・脅威の名前・止まっている理由は出さない。管理者には、脅威の名前と検査器の名前を出す。
// 記録（file_scan）と操作履歴が残り、管理の画面「ウイルス検査」に出る（一般の社員は見られない）。
func TestScanFailuresHideDetailsFromGeneralUsers(t *testing.T) {
	oh := newOpsHarness(t)
	claim := createdID(t, oh.emp.do("POST", "/api/expenses", map[string]any{
		"title": "交通費", "lines": []map[string]any{
			{"spent_on": todayPlus(-1), "category": "transport", "description": "電車", "amount": 1200, "tax_rate": 10},
		},
	}), "経費")
	noLeak := func(t *testing.T, r response, extra ...string) {
		t.Helper()
		body := string(r.body)
		for _, s := range append([]string{scantest.Name, scantest.ThreatName, oh.quarantine, filepath.ToSlash(oh.quarantine),
			oh.dataDir, ".part", "quarantine"}, extra...) {
			if strings.Contains(body, s) {
				t.Errorf("一般の社員への応答に %q が入っています: %s", s, body)
			}
		}
		if r.status != http.StatusUnprocessableEntity || errorCode(t, r) != "file_unsafe" || !strings.Contains(body, filescan.ErrUnsafe.Error()) {
			t.Errorf("一般の社員への応答: %d %s", r.status, body)
		}
	}
	// 見つけた
	noLeak(t, oh.emp.upload("expense_claim", claim, "領収書.pdf", []byte("%PDF-1.4 "+scantest.Marker)))
	// 検査器を使えない（止まっている）
	oh.scanner.Set(filescan.VerdictUnavailable, "Microsoft Defender が止まっています")
	noLeak(t, oh.emp.upload("expense_claim", claim, "領収書2.pdf", []byte("%PDF-1.4 test")), "Microsoft Defender")
	oh.scanner.Set("", "")

	// 管理者: 脅威の名前と検査器の名前（内部の場所は出さない）
	r := oh.admin.upload("company", 1, "登記簿.pdf", []byte("%PDF-1.4 "+scantest.Marker))
	msg := string(r.body)
	if r.status != http.StatusUnprocessableEntity || !strings.Contains(msg, scantest.ThreatName) || !strings.Contains(msg, scantest.Name) ||
		strings.Contains(msg, filepath.ToSlash(oh.quarantine)) || strings.Contains(msg, ".part") {
		t.Errorf("管理者への応答: %d %s", r.status, msg)
	}
	oh.quarantineEmpty(t)
	if n := oh.storedFiles("attachments"); n != 0 {
		t.Errorf("受け付けなかったファイルが残っています: %d 件", n)
	}

	// 記録と操作履歴
	if got := strings.Join(oh.scanRecords(t), "|"); got != "attachment infected -|attachment unavailable -|attachment infected -" {
		t.Errorf("検査の記録: %s", got)
	}
	var n int
	if err := oh.db.Read().QueryRowContext(context.Background(), `SELECT COUNT(*) FROM audit_log WHERE action = 'file_reject'`).Scan(&n); err != nil || n != 3 {
		t.Errorf("操作履歴: %d %v", n, err)
	}

	// 管理の画面: 検査器の状態・試しの検査・受け付ける形式・最近受け付けなかったファイル
	var st struct {
		Scanner struct {
			Name  string `json:"name"`
			Ready bool   `json:"ready"`
		} `json:"scanner"`
		Probe *struct {
			OK bool `json:"ok"`
		} `json:"probe"`
		WhenUnavailable string `json:"when_unavailable"`
		Attachment      struct {
			AllowedExt []string `json:"allowed_ext"`
		} `json:"attachment"`
		Recent []struct {
			Verdict  string `json:"verdict"`
			FileName string `json:"file_name"`
			Threats  string `json:"threats"`
		} `json:"recent"`
	}
	oh.admin.do("GET", "/api/file-scan", nil).decode(t, &st)
	allowed := map[string]bool{}
	for _, ext := range st.Attachment.AllowedExt {
		allowed[ext] = true
	}
	if st.Scanner.Name != scantest.Name || !st.Scanner.Ready || st.Probe == nil || !st.Probe.OK || st.WhenUnavailable != "reject" ||
		len(st.Recent) != 3 || st.Recent[0].FileName != "登記簿.pdf" || st.Recent[0].Threats != scantest.ThreatName ||
		allowed[".zip"] || allowed[".xls"] || allowed[".doc"] || !allowed[".pdf"] {
		t.Errorf("ウイルス検査の状態: %+v（probe: %+v）", st, st.Probe)
	}
	if r := oh.emp.do("GET", "/api/file-scan", nil); r.status != http.StatusForbidden {
		t.Errorf("一般の社員がウイルス検査の状態を見られました: %d", r.status)
	}
	if r := oh.admin.do("POST", "/api/file-scan/check", map[string]any{}); r.status != http.StatusOK {
		t.Errorf("いま確かめる: %d %s", r.status, r.errorMessage())
	}
}

// 共有資料の一括登録: 1 つずつは上限の中なら、合わせて上限を超えても受け付ける（送信の全体の大きさを 1 つのファイルの大きさとして
// 確かめていたため、合計が上限を超えると 1 つ目から断っていた不具合）。1 つが上限を超えるものは、これまでどおり断る。
func TestBulkDocumentUploadOverSingleFileLimit(t *testing.T) {
	h := newHarnessWith(t, func(o *server.Options) { o.Config.Storage.SharedDocumentMaxMB = 1 })
	h.setup()
	if _, err := modules.Enable(context.Background(), h.db, modules.Documents, true, nil); err != nil {
		t.Fatal(err)
	}
	admin := h.login("admin", adminPassword)
	big := httpPDF + strings.Repeat("0", 700<<10)
	if r := admin.uploadDocs("/api/documents", map[string]any{"target_all": true},
		upFile{"files", "資料1.pdf", big}, upFile{"files", "資料2.pdf", big + "2"}); r.status != http.StatusCreated {
		t.Fatalf("合わせて上限を超える一括の登録: %d %s", r.status, r.errorMessage())
	}
	r := admin.uploadDocs("/api/documents", map[string]any{"target_all": true}, upFile{"files", "大きすぎる.pdf", httpPDF + strings.Repeat("0", 1100<<10)})
	if r.status != http.StatusUnprocessableEntity || errorCode(t, r) != "document_file_rejected" {
		t.Errorf("上限を超えるファイル: %d %s", r.status, r.errorMessage())
	}
	h.quarantineEmpty(t)
}

// 添付の既定の許可から、古い Office（.xls・.doc）と ZIP を外した。二重の拡張子・書式の文字（RLO）の名前・SVG も断る。
// どれも中身を置かずに断り、ウイルスの検査器は呼ばない。
func TestAttachmentDefaultsRejectRiskyFiles(t *testing.T) {
	h := newHarness(t)
	h.setup()
	admin := h.login("admin", adminPassword)
	for _, c := range []struct{ name, body string }{
		{"まとめ.zip", "PK\x03\x04"}, {"古い.xls", "\xD0\xCF\x11\xE0"}, {"古い.doc", "\xD0\xCF\x11\xE0"},
		{"請求書.exe.pdf", httpPDF}, {"請求書‮fdp.exe", "MZ"}, {"図.svg", "<svg onload=alert(1)>"},
	} {
		if r := admin.upload("company", 1, c.name, []byte(c.body)); r.status != http.StatusUnprocessableEntity {
			t.Errorf("%q: %d %s", c.name, r.status, r.errorMessage())
		}
	}
	if n := h.scanner.Calls(); n != 0 {
		t.Errorf("形式で断ったのに、検査器を %d 回呼びました", n)
	}
	h.quarantineEmpty(t)
	if n := h.storedFiles("attachments"); n != 0 {
		t.Errorf("断ったファイルが残っています: %d 件", n)
	}
}
