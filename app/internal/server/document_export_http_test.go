package server_test

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/csv"
	"io"
	"net/http"
	"strings"
	"testing"
)

// 帳票の PDF のまとめての書き出し: 画面の PDF と同じ帳票が種類ごとのフォルダに入り、一覧が付く。
// ごみ箱のものは入れない・種類と期間で絞れる・権限の無い人は使えない・書き出したことが操作履歴に残る。
func TestExportDocumentsAsPDFs(t *testing.T) {
	sh := newSalesHarness(t)
	ctx := context.Background()
	keep := sh.createQuote(sh.admin)
	trashed := sh.createQuote(sh.admin)
	old := sh.createQuote(sh.admin)
	if _, err := sh.db.Write().ExecContext(ctx, `UPDATE quote SET deleted_at = '2026-09-11T00:00:00Z' WHERE id = ?`, trashed); err != nil {
		t.Fatal(err)
	}
	// 一覧を Excel で開いたときに、件名が式として動かないこと
	if _, err := sh.db.Write().ExecContext(ctx, `UPDATE quote SET subject = '=1+1', quoted_on = '2026-04-01' WHERE id = ?`, old); err != nil {
		t.Fatal(err)
	}
	_ = keep

	// 権限の無い人（一般社員）は使えない
	if res := sh.emp.do("GET", "/api/export/documents", nil); res.status != http.StatusForbidden {
		t.Fatalf("一般社員が帳票をまとめて書き出せてしまいます: %d", res.status)
	}

	res := sh.admin.do("GET", "/api/export/documents", nil)
	mustStatus(t, res, http.StatusOK, "帳票のまとめての書き出し")
	files := unzipAll(t, res.body)
	var pdfs []string
	for name, b := range files {
		if strings.HasSuffix(name, ".pdf") {
			if !strings.HasPrefix(name, "帳票/見積書/") || !bytes.HasPrefix(b, []byte("%PDF-")) {
				t.Errorf("PDF の置き場・中身が違います: %s", name)
			}
			pdfs = append(pdfs, name)
		}
	}
	if len(pdfs) != 2 {
		t.Fatalf("PDF は 2 件のはず（ごみ箱の 1 件は入れない）: %v", pdfs)
	}
	if _, ok := files["はじめにお読みください.txt"]; !ok {
		t.Error("説明のファイルがありません")
	}
	rows := readIndexCSV(t, files["帳票の一覧.csv"])
	if len(rows) != 3 { // 見出し + 2 件
		t.Fatalf("一覧の行の数: %d", len(rows))
	}
	// 日付の順に並び、古いもの（件名を「=1+1」にしたもの）が先に来る
	if rows[1][2] != "2026-04-01" || rows[1][4] != "'=1+1" {
		t.Errorf("一覧の 1 件目: %q", rows[1])
	}
	if rows[1][6] != "下書き" || !strings.Contains(rows[1][7], "下書き") || files[rows[1][7]] == nil {
		t.Errorf("下書きの印・ファイル名が一覧と合いません: %q", rows[1])
	}

	// 種類で絞る（見積を入れなければ、PDF は無い）
	res = sh.admin.do("GET", "/api/export/documents?kinds=invoice,receipt", nil)
	mustStatus(t, res, http.StatusOK, "種類で絞った書き出し")
	for name := range unzipAll(t, res.body) {
		if strings.HasSuffix(name, ".pdf") {
			t.Errorf("選んでいない種類が入っています: %s", name)
		}
	}
	// 期間で絞る
	res = sh.admin.do("GET", "/api/export/documents?from=2026-09-01&to=2026-09-30", nil)
	mustStatus(t, res, http.StatusOK, "期間で絞った書き出し")
	if n := len(readIndexCSV(t, unzipAll(t, res.body)["帳票の一覧.csv"])); n != 2 {
		t.Errorf("期間で絞った一覧の行の数: %d（見出し + 1 件のはず）", n)
	}
	// 入力の誤り
	for _, q := range []string{"?kinds=unknown", "?from=2026/09/01", "?from=2026-10-01&to=2026-09-01"} {
		if res := sh.admin.do("GET", "/api/export/documents"+q, nil); res.status != http.StatusUnprocessableEntity {
			t.Errorf("%s を断りません: %d", q, res.status)
		}
	}

	// 書き出したことは操作履歴に残る（成功した 3 回分）
	var n int
	if err := sh.db.Read().QueryRowContext(ctx, `
        SELECT COUNT(*) FROM audit_log WHERE action = 'export' AND target_type = 'documents_pdf'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 3 {
		t.Errorf("書き出しの記録が %d 件（3 件のはず）", n)
	}
}

func unzipAll(t *testing.T, body []byte) map[string][]byte {
	t.Helper()
	zr, err := zip.NewReader(bytes.NewReader(body), int64(len(body)))
	if err != nil {
		t.Fatalf("zip を開けません: %v", err)
	}
	out := map[string][]byte{}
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
		out[f.Name] = b
	}
	return out
}

func readIndexCSV(t *testing.T, b []byte) [][]string {
	t.Helper()
	if !bytes.HasPrefix(b, []byte{0xEF, 0xBB, 0xBF}) {
		t.Fatal("一覧に BOM がありません（Excel で文字化けします）")
	}
	rows, err := csv.NewReader(bytes.NewReader(b[3:])).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	return rows
}
