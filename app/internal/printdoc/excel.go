package printdoc

import (
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/xuri/excelize/v2"
)

// excelFont は Windows に標準で入っている日本語フォント。
const excelFont = "游ゴシック"

// WriteExcel は帳票を Excel（1 シート）に書き出す。
//
// 金額・数量は数値のセルとして書く（あとで Excel で集計できるように）。
// ただし値はサーバーで計算した結果そのもので、Excel の数式には置き換えない。
func WriteExcel(out io.Writer, doc *Document) error {
	f := excelize.NewFile()
	defer func() { _ = f.Close() }()

	sheet := sheetTitle(doc.Title)
	if err := f.SetSheetName("Sheet1", sheet); err != nil {
		return err
	}
	_ = f.SetDefaultFont(excelFont)

	st, err := newExcelStyles(f)
	if err != nil {
		return err
	}

	cols := excelColumns(doc.ShowDate)
	n := len(cols)
	col := func(i int) string { // 1 始まり
		name, _ := excelize.ColumnNumberToName(i)
		return name
	}
	cell := func(c, r int) string {
		name, _ := excelize.CoordinatesToCellName(c, r)
		return name
	}
	set := func(c, r int, v any, style int) {
		_ = f.SetCellValue(sheet, cell(c, r), v)
		if style != 0 {
			_ = f.SetCellStyle(sheet, cell(c, r), cell(c, r), style)
		}
	}
	merge := func(c1, r1, c2, r2 int) {
		if c1 != c2 || r1 != r2 {
			_ = f.MergeCell(sheet, cell(c1, r1), cell(c2, r2))
		}
	}
	for i, c := range cols {
		_ = f.SetColWidth(sheet, col(i+1), col(i+1), c.width)
	}

	// 1 行目: タイトル
	set(1, 1, doc.Title, st.title)
	merge(1, 1, n, 1)
	_ = f.SetRowHeight(sheet, 1, 34)

	// 2 行目: 下書き・取消の印
	if doc.Stamp != "" {
		set(1, 2, strings.TrimSpace("【"+doc.Stamp+"】 "+doc.StampNote), st.stamp)
		merge(1, 2, n, 2)
	}

	// 右上: 番号・日付
	r := 3
	for _, fl := range doc.Fields {
		set(n-1, r, fl.Label, st.label)
		set(n, r, fl.Value, st.valueRight)
		r++
	}
	fieldsEnd := r

	// 左: 宛先
	lastLeft := n - 3
	if lastLeft < 2 {
		lastLeft = 2
	}
	lr := 3
	if addr := joinNonEmpty("　", PostalMark(doc.Recipient.PostalCode), doc.Recipient.Address); addr != "" {
		set(1, lr, addr, st.small)
		merge(1, lr, lastLeft, lr)
		lr++
	}
	name := doc.Recipient.Name
	if doc.Recipient.Honorific != "" {
		name += "　" + doc.Recipient.Honorific
	}
	set(1, lr, name, st.recipient)
	merge(1, lr, lastLeft, lr)
	_ = f.SetCellStyle(sheet, cell(1, lr), cell(lastLeft, lr), st.recipient)
	_ = f.SetRowHeight(sheet, lr, 24)
	lr++
	if doc.Recipient.Contact != "" {
		set(1, lr, doc.Recipient.Contact, st.normal)
		merge(1, lr, lastLeft, lr)
		lr++
	}

	// 右: 発行者
	ir := fieldsEnd + 1
	is := doc.Issuer
	issuerLines := []struct {
		text  string
		style int
	}{
		{is.Name, st.issuerName},
		{joinNonEmpty("　", PostalMark(is.PostalCode), is.Address), st.small},
		{joinNonEmpty("　", prefixed("TEL ", is.Phone), prefixed("FAX ", is.Fax)), st.small},
		{is.Email, st.small},
		{prefixed("登録番号　", is.RegNo), st.small},
		{prefixed("担当　", is.Staff), st.small},
	}
	for _, l := range issuerLines {
		if strings.TrimSpace(l.text) == "" {
			continue
		}
		set(n-2, ir, l.text, l.style)
		merge(n-2, ir, n, ir)
		ir++
	}

	// 件名・前文・合計金額
	sr := lr + 1
	if sr < 7 {
		sr = 7
	}
	if doc.Subject != "" {
		set(1, sr, "件名　"+doc.Subject, st.subject)
		merge(1, sr, lastLeft, sr)
		sr++
	}
	if doc.Lead != "" {
		set(1, sr, doc.Lead, st.normal)
		merge(1, sr, lastLeft, sr)
		sr++
	}
	if doc.TotalLabel != "" {
		sr++
		set(1, sr, doc.TotalLabel, st.totalLabel)
		merge(1, sr, 2, sr)
		_ = f.SetCellStyle(sheet, cell(1, sr), cell(2, sr), st.totalLabel)
		set(3, sr, doc.Total, st.totalValue)
		merge(3, sr, lastLeft, sr)
		_ = f.SetCellStyle(sheet, cell(3, sr), cell(lastLeft, sr), st.totalValue)
		_ = f.SetRowHeight(sheet, sr, 28)
		sr++
	}

	// 明細
	tr := maxInt(sr, ir) + 1
	for i, c := range cols {
		set(i+1, tr, c.title, st.th)
	}
	tr++
	firstLine := tr
	for i, l := range doc.Lines {
		for ci, c := range cols {
			x := ci + 1
			switch c.key {
			case "no":
				set(x, tr, i+1, st.tdCenter)
			case "date":
				set(x, tr, l.Date, st.tdCenter)
			case "item":
				text := l.Item
				if sub := joinNonEmpty("　", l.Spec, l.Note); sub != "" {
					text += "\n" + sub
				}
				set(x, tr, text, st.tdWrap)
			case "qty":
				if v, err := strconv.ParseFloat(l.Quantity, 64); err == nil {
					set(x, tr, v, st.tdQty)
				} else {
					set(x, tr, l.Quantity, st.tdRight)
				}
			case "unit":
				set(x, tr, l.Unit, st.tdCenter)
			case "price":
				set(x, tr, l.UnitPrice, st.tdMoney)
			case "tax":
				set(x, tr, RateMark(l.TaxRate), st.tdCenter)
			case "amount":
				set(x, tr, l.Amount, st.tdMoney)
			}
		}
		if strings.Contains(l.Item, "\n") || l.Spec != "" || l.Note != "" || len([]rune(l.Item)) > 26 {
			_ = f.SetRowHeight(sheet, tr, 30)
		}
		tr++
	}
	if len(doc.Lines) == 0 {
		set(1, tr, "明細はありません", st.tdCenter)
		merge(1, tr, n, tr)
		tr++
	}
	_ = firstLine

	// 合計
	tr++
	for _, row := range excelTotals(doc) {
		ls, vs := st.label, st.money
		if row.strong {
			ls, vs = st.totalRowLabel, st.totalRowValue
		}
		set(n-2, tr, row.label, ls)
		merge(n-2, tr, n-1, tr)
		_ = f.SetCellStyle(sheet, cell(n-2, tr), cell(n-1, tr), ls)
		set(n, tr, row.value, vs)
		tr++
	}

	// 備考・振込先など
	tr++
	if strings.TrimSpace(doc.Notes) != "" {
		set(1, tr, "備考", st.th)
		merge(1, tr, n, tr)
		_ = f.SetCellStyle(sheet, cell(1, tr), cell(n, tr), st.th)
		tr++
		set(1, tr, strings.TrimSpace(doc.Notes), st.noteBody)
		merge(1, tr, n, tr)
		lines := strings.Count(strings.TrimSpace(doc.Notes), "\n") + 1
		_ = f.SetRowHeight(sheet, tr, float64(lines)*15+6)
		tr += 2
	}
	for _, fl := range doc.Extra {
		set(1, tr, fl.Label, st.label)
		merge(1, tr, 2, tr)
		set(3, tr, fl.Value, st.noteBody)
		merge(3, tr, n, tr)
		lines := strings.Count(fl.Value, "\n") + 1
		if lines > 1 {
			_ = f.SetRowHeight(sheet, tr, float64(lines)*15+4)
		}
		tr++
	}
	if doc.Footer != "" {
		tr++
		set(1, tr, doc.Footer, st.small)
		merge(1, tr, n, tr)
	}

	// 印刷の設定: A4 縦・横幅を 1 ページに収める・枠線は印刷しない
	size, orient, one, zero := 9, "portrait", 1, 0
	_ = f.SetPageLayout(sheet, &excelize.PageLayoutOptions{
		Size: &size, Orientation: &orient, FitToWidth: &one, FitToHeight: &zero,
	})
	fit := true
	_ = f.SetSheetProps(sheet, &excelize.SheetPropsOptions{FitToPage: &fit})
	m, mt := 0.5, 0.6
	_ = f.SetPageMargins(sheet, &excelize.PageLayoutMarginsOptions{Left: &m, Right: &m, Top: &mt, Bottom: &mt})
	noGrid := false
	_ = f.SetSheetView(sheet, 0, &excelize.ViewOptions{ShowGridLines: &noGrid})

	return f.Write(out)
}

type excelColumn struct {
	key   string
	title string
	width float64
}

func excelColumns(showDate bool) []excelColumn {
	cols := []excelColumn{{"no", "No.", 5}}
	if showDate {
		cols = append(cols, excelColumn{"date", "日付", 11})
	}
	return append(cols,
		excelColumn{"item", "品名・仕様", 40},
		excelColumn{"qty", "数量", 9},
		excelColumn{"unit", "単位", 7},
		excelColumn{"price", "単価", 12},
		excelColumn{"tax", "税率", 9},
		excelColumn{"amount", "金額", 14},
	)
}

type excelTotalRow struct {
	label  string
	value  int64
	strong bool
}

func excelTotals(d *Document) []excelTotalRow {
	lines := d.TotalLines()
	rows := make([]excelTotalRow, 0, len(lines))
	for _, t := range lines {
		rows = append(rows, excelTotalRow{label: t.Label, value: t.Value, strong: t.Strong})
	}
	return rows
}

type excelStyles struct {
	title, stamp, label, valueRight, small, normal, recipient, issuerName, subject int
	totalLabel, totalValue, th, tdCenter, tdRight, tdWrap, tdQty, tdMoney          int
	money, totalRowLabel, totalRowValue, noteBody                                  int
}

func newExcelStyles(f *excelize.File) (*excelStyles, error) {
	money := `#,##0`
	yen := `"￥"#,##0"-"`
	qty := `#,##0.###`
	thin := func(color string) []excelize.Border {
		return []excelize.Border{
			{Type: "left", Color: color, Style: 1}, {Type: "right", Color: color, Style: 1},
			{Type: "top", Color: color, Style: 1}, {Type: "bottom", Color: color, Style: 1},
		}
	}
	font := func(size float64, bold bool, color string) *excelize.Font {
		return &excelize.Font{Family: excelFont, Size: size, Bold: bold, Color: color}
	}
	defs := []struct {
		dst *int
		s   *excelize.Style
	}{}
	st := &excelStyles{}
	add := func(dst *int, s *excelize.Style) {
		defs = append(defs, struct {
			dst *int
			s   *excelize.Style
		}{dst, s})
	}

	add(&st.title, &excelize.Style{Font: font(18, true, ""), Alignment: &excelize.Alignment{Horizontal: "center", Vertical: "center"}})
	add(&st.stamp, &excelize.Style{Font: font(12, true, "C62828")})
	add(&st.label, &excelize.Style{Font: font(9, false, "555555"), Alignment: &excelize.Alignment{Vertical: "center"}})
	add(&st.valueRight, &excelize.Style{Font: font(9, false, ""), Alignment: &excelize.Alignment{Horizontal: "right", Vertical: "center"}})
	add(&st.small, &excelize.Style{Font: font(9, false, ""), Alignment: &excelize.Alignment{Vertical: "center"}})
	add(&st.normal, &excelize.Style{Font: font(10.5, false, ""), Alignment: &excelize.Alignment{Vertical: "center"}})
	add(&st.recipient, &excelize.Style{Font: font(14, true, ""), Alignment: &excelize.Alignment{Vertical: "center"},
		Border: []excelize.Border{{Type: "bottom", Color: "333333", Style: 1}}})
	add(&st.issuerName, &excelize.Style{Font: font(11, true, "")})
	add(&st.subject, &excelize.Style{Font: font(11, false, ""), Alignment: &excelize.Alignment{Vertical: "center"}})
	add(&st.totalLabel, &excelize.Style{Font: font(11, true, ""), Fill: excelize.Fill{Type: "pattern", Pattern: 1, Color: []string{"ECEFF1"}},
		Alignment: &excelize.Alignment{Horizontal: "center", Vertical: "center"}, Border: thin("333333")})
	add(&st.totalValue, &excelize.Style{Font: font(16, true, ""), CustomNumFmt: &yen,
		Alignment: &excelize.Alignment{Horizontal: "right", Vertical: "center"}, Border: thin("333333")})
	add(&st.th, &excelize.Style{Font: font(9.5, true, ""), Fill: excelize.Fill{Type: "pattern", Pattern: 1, Color: []string{"ECEFF1"}},
		Alignment: &excelize.Alignment{Horizontal: "center", Vertical: "center"}, Border: thin("777777")})
	add(&st.tdCenter, &excelize.Style{Font: font(9.5, false, ""), Alignment: &excelize.Alignment{Horizontal: "center", Vertical: "center"}, Border: thin("BBBBBB")})
	add(&st.tdRight, &excelize.Style{Font: font(9.5, false, ""), Alignment: &excelize.Alignment{Horizontal: "right", Vertical: "center"}, Border: thin("BBBBBB")})
	add(&st.tdWrap, &excelize.Style{Font: font(9.5, false, ""), Alignment: &excelize.Alignment{Vertical: "center", WrapText: true}, Border: thin("BBBBBB")})
	add(&st.tdQty, &excelize.Style{Font: font(9.5, false, ""), CustomNumFmt: &qty, Alignment: &excelize.Alignment{Horizontal: "right", Vertical: "center"}, Border: thin("BBBBBB")})
	add(&st.tdMoney, &excelize.Style{Font: font(9.5, false, ""), CustomNumFmt: &money, Alignment: &excelize.Alignment{Horizontal: "right", Vertical: "center"}, Border: thin("BBBBBB")})
	add(&st.money, &excelize.Style{Font: font(10, false, ""), CustomNumFmt: &money, Alignment: &excelize.Alignment{Horizontal: "right", Vertical: "center"},
		Border: []excelize.Border{{Type: "bottom", Color: "CCCCCC", Style: 1}}})
	add(&st.totalRowLabel, &excelize.Style{Font: font(11, true, ""), Fill: excelize.Fill{Type: "pattern", Pattern: 1, Color: []string{"ECEFF1"}},
		Alignment: &excelize.Alignment{Vertical: "center"}})
	add(&st.totalRowValue, &excelize.Style{Font: font(11, true, ""), CustomNumFmt: &money, Fill: excelize.Fill{Type: "pattern", Pattern: 1, Color: []string{"ECEFF1"}},
		Alignment: &excelize.Alignment{Horizontal: "right", Vertical: "center"}})
	add(&st.noteBody, &excelize.Style{Font: font(9.5, false, ""), Alignment: &excelize.Alignment{Vertical: "top", WrapText: true}})

	for _, d := range defs {
		id, err := f.NewStyle(d.s)
		if err != nil {
			return nil, fmt.Errorf("Excel の書式を作れません: %w", err)
		}
		*d.dst = id
	}
	return st, nil
}

// sheetTitle は Excel のシート名に使えない文字を除く。
func sheetTitle(title string) string {
	s := strings.Map(func(r rune) rune {
		switch r {
		case ':', '\\', '/', '?', '*', '[', ']':
			return '_'
		}
		return r
	}, strings.TrimSpace(title))
	if s == "" {
		s = "帳票"
	}
	if r := []rune(s); len(r) > 31 {
		s = string(r[:31])
	}
	return s
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}
