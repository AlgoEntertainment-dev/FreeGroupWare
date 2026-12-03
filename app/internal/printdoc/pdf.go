package printdoc

import (
	"bytes"
	"fmt"
	"strconv"
	"strings"

	"github.com/signintech/gopdf"

	"gyomu/app/internal/assets"
)

// A4 縦（pt）。
const (
	pageW       = 595.0
	pageH       = 842.0
	marginL     = 40.0
	marginR     = 40.0
	marginT     = 36.0
	contentW    = pageW - marginL - marginR
	bottomLimit = pageH - 50 // これより下には本文を書かない（ページ番号の欄）
	fontName    = "jp"

	itemLineH = 11.0 // 品名 1 行の高さ
	subLineH  = 9.5  // 仕様・備考 1 行の高さ
	maxItemLn = 6    // 品名は 6 行まで（それ以上は省略記号）
	maxSubLn  = 4
)

type column struct {
	key   string
	title string
	width float64
}

type pdfWriter struct {
	gp   *gopdf.GoPdf
	doc  *Document
	cols []column
	y    float64
	err  error
	// drawn は、書き込んだ文字（書いた順。PDFText が返す）
	drawn []string
}

// RenderPDF は帳票を PDF にする。
func RenderPDF(doc *Document) ([]byte, error) {
	gp, err := render(doc)
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	if err := gp.Write(&buf); err != nil {
		return nil, fmt.Errorf("PDF を書き出せません: %w", err)
	}
	return buf.Bytes(), nil
}

// PDFText は、帳票を PDF にしたときにページに書き込む文字を、書く順に返す（画面・Excel と同じ内容かを試験で比べるため）。
// 幅に収まらず省略記号で切った文字は、切ったあとの文字を返す。
func PDFText(doc *Document) ([]string, error) {
	w, err := renderWriter(doc)
	if err != nil {
		return nil, err
	}
	return w.drawn, nil
}

func render(doc *Document) (*gopdf.GoPdf, error) {
	w, err := renderWriter(doc)
	if err != nil {
		return nil, err
	}
	return w.gp, nil
}

func renderWriter(doc *Document) (*pdfWriter, error) {
	font, err := assets.JapaneseFont()
	if err != nil {
		return nil, fmt.Errorf("日本語フォントを読み込めません: %w", err)
	}

	gp := &gopdf.GoPdf{}
	gp.Start(gopdf.Config{PageSize: *gopdf.PageSizeA4, Unit: gopdf.UnitPT})
	if err := gp.AddTTFFontData(fontName, font); err != nil {
		return nil, fmt.Errorf("日本語フォントを組み込めません: %w", err)
	}
	gp.SetInfo(gopdf.PdfInfo{
		Title:        strings.TrimSpace(doc.Title + " " + doc.Number),
		Subject:      doc.Title,
		Creator:      doc.Creator,
		CreationDate: doc.CreatedAt,
	})

	w := &pdfWriter{gp: gp, doc: doc}
	w.cols = w.columns()

	w.newPage(true)
	w.header()
	w.tableHeader()
	if len(doc.Lines) == 0 {
		w.emptyRow()
	}
	for i, l := range doc.Lines {
		w.row(i+1, l)
	}
	w.closeTable()
	w.totals()
	w.notes()
	w.pageNumbers()

	if w.err != nil {
		return nil, w.err
	}
	return w, nil
}

// ---------------------------------------------------------------------------
// 描画の基本
// ---------------------------------------------------------------------------

func (w *pdfWriter) font(size float64) {
	if err := w.gp.SetFont(fontName, "", size); err != nil && w.err == nil {
		w.err = fmt.Errorf("フォントを設定できません: %w", err)
	}
}

func (w *pdfWriter) black() {
	w.gp.SetTextColor(20, 20, 20)
	w.gp.SetStrokeColor(90, 90, 90)
}

// text は矩形の中に 1 行の文字を置く。はみ出す場合は省略記号を付ける。
func (w *pdfWriter) text(x, y, width, height float64, s string, size float64, align int) {
	if s == "" || width <= 0 {
		return
	}
	w.font(size)
	w.gp.SetXY(x, y)
	fitted := w.fit(s, width)
	w.drawn = append(w.drawn, fitted)
	if err := w.gp.CellWithOption(&gopdf.Rect{W: width, H: height}, fitted,
		gopdf.CellOption{Align: align | gopdf.Middle}); err != nil && w.err == nil {
		w.err = fmt.Errorf("文字を書き込めません: %w", err)
	}
}

// fit は幅に収まるように文字列を切り詰める。
func (w *pdfWriter) fit(s string, width float64) string {
	if tw, err := w.gp.MeasureTextWidth(s); err == nil && tw <= width {
		return s
	}
	r := []rune(s)
	for len(r) > 0 {
		r = r[:len(r)-1]
		c := string(r) + "…"
		if tw, err := w.gp.MeasureTextWidth(c); err == nil && tw <= width {
			return c
		}
	}
	return ""
}

// split は幅に合わせて文字列を複数行に分ける（改行も尊重する）。max を超える分は省略する。
func (w *pdfWriter) split(s string, width, size float64, max int) []string {
	s = strings.TrimSpace(strings.ReplaceAll(s, "\r\n", "\n"))
	if s == "" {
		return nil
	}
	w.font(size)
	var out []string
	for _, para := range strings.Split(s, "\n") {
		if strings.TrimSpace(para) == "" {
			out = append(out, "")
			continue
		}
		// 日本語の禁則を守り、型番・伝票番号などの英数字の続きは途中で折り返さない（linebreak.go）
		lines := breakLines(para, width, func(t string) float64 {
			tw, err := w.gp.MeasureTextWidth(t)
			if err != nil {
				return width + 1
			}
			return tw
		})
		if len(lines) == 0 {
			lines = []string{w.fit(para, width)}
		}
		out = append(out, lines...)
	}
	if max > 0 && len(out) > max {
		out = out[:max]
		out[max-1] = w.fit(out[max-1]+"……", width)
	}
	return out
}

func (w *pdfWriter) measure(s string, size float64) float64 {
	w.font(size)
	tw, err := w.gp.MeasureTextWidth(s)
	if err != nil {
		return 0
	}
	return tw
}

// ---------------------------------------------------------------------------
// ページ
// ---------------------------------------------------------------------------

func (w *pdfWriter) newPage(first bool) {
	w.gp.AddPage()
	w.black()
	w.gp.SetLineWidth(0.6)
	if first {
		w.y = marginT
		return
	}
	// 2 ページ目以降: 何の帳票の続きかを示す
	w.gp.SetTextColor(90, 90, 90)
	label := w.doc.Title
	if w.doc.Number != "" {
		label += "　" + w.doc.Number
	}
	w.text(marginL, marginT, contentW, 14, label+"（続き）", 9, gopdf.Left)
	w.black()
	w.y = marginT + 24
}

func (w *pdfWriter) ensure(height float64, repeatHeader bool) {
	if w.y+height <= bottomLimit {
		return
	}
	w.newPage(false)
	if repeatHeader {
		w.tableHeader()
	}
}

func (w *pdfWriter) pageNumbers() {
	n := w.gp.GetNumberOfPages()
	for i := 1; i <= n; i++ {
		if err := w.gp.SetPage(i); err != nil {
			continue
		}
		w.gp.SetTextColor(110, 110, 110)
		w.text(marginL, pageH-36, contentW/2, 12, strings.TrimSpace(w.doc.Title+"　"+w.doc.Number), 7.5, gopdf.Left)
		w.text(pageW/2, pageH-36, contentW/2-0, 12, fmt.Sprintf("%d / %d ページ", i, n), 7.5, gopdf.Right)
	}
	w.black()
}

// ---------------------------------------------------------------------------
// 見出し（1 ページ目の上部）
// ---------------------------------------------------------------------------

func (w *pdfWriter) header() {
	d := w.doc
	gp := w.gp

	// タイトル
	w.text(marginL, marginT, contentW, 30, spaced(d.Title), 20, gopdf.Center)
	tw := w.measure(spaced(d.Title), 20)
	gp.SetLineWidth(0.8)
	gp.Line(pageW/2-tw/2-12, marginT+31, pageW/2+tw/2+12, marginT+31)
	gp.Line(pageW/2-tw/2-12, marginT+33.5, pageW/2+tw/2+12, marginT+33.5)

	// 下書き・取消などの印（正式な書類と取り違えないように左上に大きく出す）
	if d.Stamp != "" {
		w.stamp()
	}

	top := marginT + 46

	// 右上: 番号・日付
	rightW := 200.0
	rightX := pageW - marginR - rightW
	fy := top
	for _, f := range d.Fields {
		w.text(rightX, fy, 72, 13, f.Label, 8.5, gopdf.Left)
		w.text(rightX+72, fy, rightW-72, 13, f.Value, 8.5, gopdf.Right)
		gp.SetStrokeColor(200, 200, 200)
		gp.SetLineWidth(0.4)
		gp.Line(rightX, fy+13, rightX+rightW, fy+13)
		fy += 14
	}
	w.black()

	// 左: 宛先
	leftW := 285.0
	ly := top
	if addr := joinNonEmpty("　", PostalMark(d.Recipient.PostalCode), d.Recipient.Address); addr != "" {
		for _, l := range w.split(addr, leftW, 8.5, 2) {
			w.text(marginL, ly, leftW, 11, l, 8.5, gopdf.Left)
			ly += 11
		}
		ly += 4
	}
	name := d.Recipient.Name
	if d.Recipient.Honorific != "" {
		name += "　" + d.Recipient.Honorific
	}
	for _, l := range w.split(name, leftW, 14, 2) {
		w.text(marginL, ly, leftW, 20, l, 14, gopdf.Left)
		ly += 20
	}
	gp.SetLineWidth(0.8)
	gp.Line(marginL, ly+1, marginL+leftW, ly+1)
	ly += 6
	if d.Recipient.Contact != "" {
		for _, l := range w.split(d.Recipient.Contact, leftW, 10, 2) {
			w.text(marginL, ly, leftW, 14, l, 10, gopdf.Left)
			ly += 14
		}
	}

	// 右: 発行者
	iy := fy + 10
	is := d.Issuer
	for _, l := range w.split(is.Name, rightW, 11, 2) {
		w.text(rightX, iy, rightW, 15, l, 11, gopdf.Left)
		iy += 15
	}
	for _, l := range w.split(joinNonEmpty("　", PostalMark(is.PostalCode), is.Address), rightW, 8, 3) {
		w.text(rightX, iy, rightW, 10.5, l, 8, gopdf.Left)
		iy += 10.5
	}
	if tel := joinNonEmpty("　", prefixed("TEL ", is.Phone), prefixed("FAX ", is.Fax)); tel != "" {
		w.text(rightX, iy, rightW, 10.5, tel, 8, gopdf.Left)
		iy += 10.5
	}
	if is.Email != "" {
		w.text(rightX, iy, rightW, 10.5, is.Email, 8, gopdf.Left)
		iy += 10.5
	}
	if is.RegNo != "" {
		w.text(rightX, iy, rightW, 10.5, "登録番号　"+is.RegNo, 8, gopdf.Left)
		iy += 10.5
	}
	if is.Staff != "" {
		w.text(rightX, iy, rightW, 10.5, "担当　"+is.Staff, 8, gopdf.Left)
		iy += 10.5
	}

	w.y = maxf(ly, iy) + 12

	// 件名・前文
	if d.Subject != "" {
		for i, l := range w.split("件名　"+d.Subject, contentW, 10.5, 2) {
			if i > 0 {
				l = "　　　" + l
			}
			w.text(marginL, w.y, contentW, 15, l, 10.5, gopdf.Left)
			w.y += 15
		}
		w.y += 2
	}
	if d.Lead != "" {
		w.text(marginL, w.y, contentW, 13, d.Lead, 9.5, gopdf.Left)
		w.y += 16
	}

	// 合計金額の枠
	if d.TotalLabel != "" {
		boxW, boxH, labelW := 310.0, 30.0, 118.0
		gp.SetLineWidth(1)
		gp.SetFillColor(236, 239, 241)
		gp.RectFromUpperLeftWithStyle(marginL, w.y, labelW, boxH, "FD")
		gp.RectFromUpperLeftWithStyle(marginL, w.y, boxW, boxH, "D")
		w.text(marginL, w.y, labelW, boxH, d.TotalLabel, 10, gopdf.Center)
		w.text(marginL+labelW, w.y, boxW-labelW-10, boxH, Yen(d.Total)+"-", 16, gopdf.Right)
		w.y += boxH + 14
	}
	w.gp.SetLineWidth(0.6)
}

func (w *pdfWriter) stamp() {
	d := w.doc
	gp := w.gp
	gp.SetStrokeColor(198, 40, 40)
	gp.SetTextColor(198, 40, 40)
	gp.SetLineWidth(1.6)
	width := w.measure(d.Stamp, 13) + 22
	gp.RectFromUpperLeftWithStyle(marginL, marginT, width, 24, "D")
	w.text(marginL, marginT, width, 24, d.Stamp, 13, gopdf.Center)
	if d.StampNote != "" {
		w.text(marginL, marginT+26, 200, 11, d.StampNote, 7.5, gopdf.Left)
	}
	w.black()
	gp.SetLineWidth(0.6)
}

// ---------------------------------------------------------------------------
// 明細
// ---------------------------------------------------------------------------

func (w *pdfWriter) columns() []column {
	cols := []column{{key: "no", title: "No.", width: 22}}
	if w.doc.ShowDate {
		cols = append(cols, column{key: "date", title: "日付", width: 50})
	}
	cols = append(cols,
		column{key: "item", title: "品名・仕様"},
		column{key: "qty", title: "数量", width: 44},
		column{key: "unit", title: "単位", width: 30},
		column{key: "price", title: "単価", width: 62},
		column{key: "tax", title: "税率", width: 38},
		column{key: "amount", title: "金額", width: 72},
	)
	fixed := 0.0
	for _, c := range cols {
		fixed += c.width
	}
	for i := range cols {
		if cols[i].key == "item" {
			cols[i].width = contentW - fixed
		}
	}
	return cols
}

func (w *pdfWriter) tableHeader() {
	gp := w.gp
	h := 18.0
	gp.SetFillColor(236, 239, 241)
	gp.SetStrokeColor(90, 90, 90)
	gp.SetLineWidth(0.6)
	gp.RectFromUpperLeftWithStyle(marginL, w.y, contentW, h, "FD")
	x := marginL
	for i, c := range w.cols {
		w.text(x+1, w.y, c.width-2, h, c.title, 8, gopdf.Center)
		if i > 0 {
			gp.Line(x, w.y, x, w.y+h)
		}
		x += c.width
	}
	w.y += h
}

func (w *pdfWriter) itemWidth() float64 {
	for _, c := range w.cols {
		if c.key == "item" {
			return c.width - 8
		}
	}
	return 100
}

func (w *pdfWriter) row(n int, l Line) {
	gp := w.gp
	itemW := w.itemWidth()
	items := w.split(l.Item, itemW, 9, maxItemLn)
	if len(items) == 0 {
		items = []string{""}
	}
	subs := w.split(joinNonEmpty("　", l.Spec, l.Note), itemW, 7.5, maxSubLn)
	h := 6 + float64(len(items))*itemLineH + float64(len(subs))*subLineH
	if h < 18 {
		h = 18
	}
	w.ensure(h, true)
	y := w.y

	x := marginL
	for i, c := range w.cols {
		switch c.key {
		case "no":
			w.text(x, y, c.width, h, strconv.Itoa(n), 8, gopdf.Center)
		case "date":
			w.text(x+1, y, c.width-2, h, l.Date, 7.5, gopdf.Center)
		case "item":
			ty := y + 3
			for _, s := range items {
				w.text(x+4, ty, itemW, itemLineH, s, 9, gopdf.Left)
				ty += itemLineH
			}
			gp.SetTextColor(95, 95, 95)
			for _, s := range subs {
				w.text(x+4, ty, itemW, subLineH, s, 7.5, gopdf.Left)
				ty += subLineH
			}
			w.black()
		case "qty":
			w.text(x+2, y, c.width-6, h, l.Quantity, 8.5, gopdf.Right)
		case "unit":
			w.text(x+1, y, c.width-2, h, l.Unit, 8, gopdf.Center)
		case "price":
			w.text(x+2, y, c.width-6, h, Comma(l.UnitPrice), 8.5, gopdf.Right)
		case "tax":
			w.text(x+1, y, c.width-2, h, RateMark(l.TaxRate), 8, gopdf.Center)
		case "amount":
			w.text(x+2, y, c.width-6, h, Comma(l.Amount), 8.5, gopdf.Right)
		}
		// 縦の罫線
		gp.SetStrokeColor(170, 170, 170)
		gp.SetLineWidth(0.4)
		if i > 0 {
			gp.Line(x, y, x, y+h)
		}
		x += c.width
	}
	gp.SetStrokeColor(90, 90, 90)
	gp.SetLineWidth(0.6)
	gp.Line(marginL, y, marginL, y+h)
	gp.Line(marginL+contentW, y, marginL+contentW, y+h)
	gp.SetStrokeColor(190, 190, 190)
	gp.SetLineWidth(0.4)
	gp.Line(marginL, y+h, marginL+contentW, y+h)
	w.black()
	w.y += h
}

func (w *pdfWriter) emptyRow() {
	h := 22.0
	w.gp.SetTextColor(110, 110, 110)
	w.text(marginL, w.y, contentW, h, "明細はありません", 8.5, gopdf.Center)
	w.black()
	w.gp.Line(marginL, w.y, marginL, w.y+h)
	w.gp.Line(marginL+contentW, w.y, marginL+contentW, w.y+h)
	w.y += h
}

func (w *pdfWriter) closeTable() {
	w.gp.SetStrokeColor(90, 90, 90)
	w.gp.SetLineWidth(0.6)
	w.gp.Line(marginL, w.y, marginL+contentW, w.y)
}

// ---------------------------------------------------------------------------
// 合計・備考
// ---------------------------------------------------------------------------

type totalRow struct {
	label  string
	value  string
	strong bool
}

func (w *pdfWriter) totalRows() []totalRow {
	lines := w.doc.TotalLines()
	rows := make([]totalRow, 0, len(lines))
	for _, t := range lines {
		rows = append(rows, totalRow{label: t.Label, value: Yen(t.Value), strong: t.Strong})
	}
	return rows
}

func (w *pdfWriter) totals() {
	gp := w.gp
	rows := w.totalRows()
	need := 8.0
	for _, r := range rows {
		if r.strong {
			need += 20
		} else {
			need += 15
		}
	}
	if w.y+need > bottomLimit {
		w.newPage(false)
	}
	w.y += 8

	boxW := 250.0
	x := pageW - marginR - boxW
	for _, r := range rows {
		h, size := 15.0, 8.5
		if r.strong {
			h, size = 20, 10.5
			gp.SetFillColor(236, 239, 241)
			gp.RectFromUpperLeftWithStyle(x, w.y, boxW, h, "F")
		}
		w.text(x+6, w.y, 150, h, r.label, size, gopdf.Left)
		w.text(x+156, w.y, boxW-162, h, r.value, size, gopdf.Right)
		gp.SetStrokeColor(190, 190, 190)
		gp.SetLineWidth(0.4)
		gp.Line(x, w.y+h, x+boxW, w.y+h)
		w.y += h
	}
	w.black()
	w.y += 12
}

func (w *pdfWriter) notes() {
	d := w.doc
	notes := w.split(d.Notes, contentW-12, 8.5, 0)
	if len(notes) == 0 && len(d.Extra) == 0 && d.Footer == "" {
		return
	}
	if len(notes) > 0 {
		w.ensure(30, false)
		w.text(marginL, w.y, contentW, 14, "備考", 9, gopdf.Left)
		w.gp.SetStrokeColor(90, 90, 90)
		w.gp.SetLineWidth(0.6)
		w.gp.Line(marginL, w.y+14, marginL+contentW, w.y+14)
		w.y += 18
		for _, l := range notes {
			w.ensure(11, false)
			w.text(marginL+6, w.y, contentW-12, 11, l, 8.5, gopdf.Left)
			w.y += 11
		}
		w.y += 8
	}
	for _, f := range d.Extra {
		lines := w.split(f.Value, contentW-80, 8.5, 0)
		for i, l := range lines {
			w.ensure(12, false)
			if i == 0 {
				w.text(marginL, w.y, 76, 12, f.Label, 8.5, gopdf.Left)
			}
			w.text(marginL+80, w.y, contentW-80, 12, l, 8.5, gopdf.Left)
			w.y += 12
		}
		w.y += 4
	}
	if d.Footer != "" {
		w.gp.SetTextColor(90, 90, 90)
		for _, l := range w.split(d.Footer, contentW, 7.5, 0) {
			w.ensure(10, false)
			w.text(marginL, w.y, contentW, 10, l, 7.5, gopdf.Left)
			w.y += 10
		}
		w.black()
	}
}

func prefixed(prefix, v string) string {
	if strings.TrimSpace(v) == "" {
		return ""
	}
	return prefix + v
}

func maxf(a, b float64) float64 {
	if a > b {
		return a
	}
	return b
}
