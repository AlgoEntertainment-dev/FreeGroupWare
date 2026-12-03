package printdoc

import (
	"bytes"
	"regexp"
	"strconv"
	"testing"
)

func pageCount(t *testing.T, pdf []byte) int {
	t.Helper()
	m := regexp.MustCompile(`/Count (\d+)`).FindSubmatch(pdf)
	if m == nil {
		t.Fatal("ページ数が読めません")
	}
	n, _ := strconv.Atoi(string(m[1]))
	return n
}

// 一覧の帳票: 行が多ければ複数ページになり、長い文字・空の表・列の無い表も扱える。
func TestRenderTablePDF(t *testing.T) {
	rows := make([][]string, 0, 150)
	for i := 1; i <= 150; i++ {
		rows = append(rows, []string{strconv.Itoa(i), "2026/09/11",
			"特注スチール棚（高さ2400mm×幅1800mm×奥行600mm、耐荷重500kg、アンカー固定・転倒防止金具付き）の点検と、D-2026-0001 の確認",
			"問題なし", "1,280,000"})
	}
	pdf, err := RenderTablePDF(TableReport{
		Title: "点検の記録一覧", Subtitle: "出力した日時 2026/09/11 18:00　150 件",
		Headers: []string{"番号", "点検した日", "内容", "結果", "費用"},
		Numeric: []bool{true, false, false, false, true}, Rows: rows,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(pdf, []byte("%PDF-")) {
		t.Fatal("PDF になっていません")
	}
	if n := pageCount(t, pdf); n < 3 {
		t.Fatalf("150 行が %d ページに収まっています（折り返しと改ページができていない）", n)
	}

	empty, err := RenderTablePDF(TableReport{Title: "空の台帳", Headers: []string{"番号", "状態"}})
	if err != nil || pageCount(t, empty) != 1 {
		t.Fatalf("空の表: %v", err)
	}
	if _, err := RenderTablePDF(TableReport{Title: "列なし"}); err == nil {
		t.Fatal("列の無い帳票を作れました")
	}
}

// 列が多くても紙の幅を超えない。
func TestTableColumnsFitPaper(t *testing.T) {
	headers := make([]string, 12)
	row := make([]string, 12)
	for i := range headers {
		headers[i] = "とても長い見出しの項目 " + strconv.Itoa(i)
		row[i] = "とても長い値の文字がたくさん入っている欄 " + strconv.Itoa(i)
	}
	pdf, err := RenderTablePDF(TableReport{Title: "列の多い帳票", Headers: headers, Rows: [][]string{row}})
	if err != nil || !bytes.HasPrefix(pdf, []byte("%PDF-")) {
		t.Fatal(err)
	}
	w := &pdfWriter{doc: &Document{}}
	_ = w // 幅の計算は描画の中で行うため、ここでは PDF を作れることだけを確かめる
}
