package printdoc

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/xuri/excelize/v2"
)

func sampleDocument(lines int) *Document {
	d := &Document{
		Kind: "invoice", Title: "請求書", Number: "I-2026-0001",
		Fields: []Field{{"請求番号", "I-2026-0001"}, {"請求日", JapaneseDate("2026-09-10")}, {"お支払期限", JapaneseDate("2026-10-31")}},
		Recipient: Party{Name: "株式会社サンプル商事", PostalCode: "100-0001", Address: "東京都千代田区千代田1-1",
			Contact: "総務部　山田 太郎 様"},
		Issuer: Issuer{Name: "テスト工務店株式会社", PostalCode: "530-0001", Address: "大阪府大阪市北区梅田1-2-3",
			Phone: "06-0000-0000", RegNo: "T1234567890123", Staff: "佐藤"},
		Subject: "事務所改装工事", Lead: "下記のとおりご請求申し上げます。", TotalLabel: "ご請求金額（税込）",
		ShowDate: true, Notes: "お振込手数料はご負担ください。\n2 行目の備考です。",
		Extra:  []Field{{"お振込先", "サンプル銀行 本店 普通 1234567 テスト工務店（カ"}},
		Footer: "※は軽減税率（8%）対象品目です。",
		Stamp:  "再発行", StampNote: "（2回目の発行）", CreatedAt: time.Date(2026, 9, 10, 9, 0, 0, 0, time.UTC),
	}
	for i := 0; i < lines; i++ {
		rate := 10
		if i%5 == 4 {
			rate = 8
		}
		d.Lines = append(d.Lines, Line{
			Date: ShortDate("2026-09-01"), Item: fmt.Sprintf("内装工事 第%d工程（床・壁・天井の張り替えを含む長い品名の例）", i+1),
			Spec: "仕様: 標準", Quantity: "1.5", Unit: "式", UnitPrice: 12345, TaxRate: rate, Amount: 18518,
		})
	}
	d.Subtotal = 18518 * int64(lines)
	d.TaxRows = []TaxRow{{Rate: 10, Taxable: 1000, Tax: 100}, {Rate: 8, Taxable: 500, Tax: 40}}
	d.TaxTotal = 140
	d.Total = d.Subtotal + d.TaxTotal
	return d
}

func TestRenderPDFMultiPage(t *testing.T) {
	d := sampleDocument(60)
	gp, err := render(d)
	if err != nil {
		t.Fatalf("PDF を作れません: %v", err)
	}
	if n := gp.GetNumberOfPages(); n < 2 {
		t.Fatalf("60 行の明細は複数ページになるはずですが %d ページでした", n)
	}

	data, err := RenderPDF(d)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(data, []byte("%PDF-")) {
		t.Fatalf("PDF の形式になっていません")
	}
	// 目視確認用に保存する（CI では一時ディレクトリに消える）
	if dir := os.Getenv("PRINTDOC_SAMPLE_DIR"); dir != "" {
		_ = os.WriteFile(filepath.Join(dir, "sample-invoice.pdf"), data, 0o600)
	}
}

func TestRenderPDFEmptyAndSinglePage(t *testing.T) {
	d := sampleDocument(0)
	d.Stamp, d.Notes, d.Extra, d.Footer = "", "", nil, ""
	gp, err := render(d)
	if err != nil {
		t.Fatalf("明細なしでも PDF を作れるはずです: %v", err)
	}
	if n := gp.GetNumberOfPages(); n != 1 {
		t.Fatalf("1 ページのはずが %d ページでした", n)
	}
}

func TestWriteExcelValues(t *testing.T) {
	d := sampleDocument(3)
	var buf bytes.Buffer
	if err := WriteExcel(&buf, d); err != nil {
		t.Fatalf("Excel を作れません: %v", err)
	}
	f, err := excelize.OpenReader(&buf)
	if err != nil {
		t.Fatalf("書き出した Excel を開けません: %v", err)
	}
	defer func() { _ = f.Close() }()

	sheet := f.GetSheetName(0)
	if sheet != "請求書" {
		t.Fatalf("シート名 = %q", sheet)
	}
	title, _ := f.GetCellValue(sheet, "A1")
	if title != "請求書" {
		t.Fatalf("タイトル = %q", title)
	}
	rows, err := f.GetRows(sheet)
	if err != nil {
		t.Fatal(err)
	}
	var foundTotal, foundItem, foundRegNo bool
	for _, r := range rows {
		line := strings.Join(r, "|")
		if strings.Contains(line, "合計（税込）") && strings.Contains(line, "55,694") {
			foundTotal = true
		}
		if strings.Contains(line, "内装工事 第1工程") {
			foundItem = true
		}
		if strings.Contains(line, "登録番号　T1234567890123") {
			foundRegNo = true
		}
	}
	if !foundTotal || !foundItem || !foundRegNo {
		t.Fatalf("Excel に必要な記載がありません（合計=%v 明細=%v 登録番号=%v）\n%v", foundTotal, foundItem, foundRegNo, rows)
	}
}

func TestFileNameIsSafe(t *testing.T) {
	d := &Document{Title: "御見積書", Number: "Q-2026/0001", Stamp: "下書き"}
	if got := d.FileName(".pdf"); got != "御見積書_Q-2026_0001_下書き.pdf" {
		t.Fatalf("FileName = %q", got)
	}
}

func TestFormatting(t *testing.T) {
	cases := map[string]string{
		Comma(0): "0", Comma(1234567): "1,234,567", Comma(-1000): "-1,000",
		Yen(1500): "￥1,500", JapaneseDate("2026-09-01"): "2026年9月1日", ShortDate("2026-09-01"): "2026/09/01",
		RateMark(8): "8%※", RateMark(10): "10%",
	}
	for got, want := range cases {
		if got != want {
			t.Errorf("got %q want %q", got, want)
		}
	}
}
