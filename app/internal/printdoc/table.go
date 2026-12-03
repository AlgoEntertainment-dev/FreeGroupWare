package printdoc

import (
	"bytes"
	"errors"
	"fmt"
	"time"

	"github.com/signintech/gopdf"

	"gyomu/app/internal/assets"
)

// TableReport は一覧の形の帳票（一覧の帳票など）。値は表示用に整えた文字列で受け取る。
type TableReport struct {
	Title     string
	Subtitle  string // 題名の下に出す 1 行（出力した日時・件数など）
	Headers   []string
	Numeric   []bool // 列ごとに右寄せにするか（数・金額）
	Rows      [][]string
	Creator   string
	CreatedAt time.Time
}

const (
	tableFont  = 8.5
	tableLineH = 11.0
	tableMaxLn = 8 // 1 つの枠は 8 行まで（それ以上は省略記号）
	minColW    = 36.0
	maxColW    = 220.0
)

// RenderTablePDF は一覧の帳票を PDF にする。
// A4 縦。列の見出しは各ページの頭にくり返し、長い文字は枠の中で折り返す（日本語の禁則・英数字の続きを守る）。
func RenderTablePDF(t TableReport) ([]byte, error) {
	if len(t.Headers) == 0 {
		return nil, errors.New("帳票の列がありません")
	}
	font, err := assets.JapaneseFont()
	if err != nil {
		return nil, fmt.Errorf("日本語フォントを読み込めません: %w", err)
	}
	gp := &gopdf.GoPdf{}
	gp.Start(gopdf.Config{PageSize: *gopdf.PageSizeA4, Unit: gopdf.UnitPT})
	if err := gp.AddTTFFontData(fontName, font); err != nil {
		return nil, fmt.Errorf("日本語フォントを組み込めません: %w", err)
	}
	gp.SetInfo(gopdf.PdfInfo{Title: t.Title, Subject: t.Title, Creator: t.Creator, CreationDate: t.CreatedAt})

	w := &pdfWriter{gp: gp, doc: &Document{Title: t.Title, Creator: t.Creator, CreatedAt: t.CreatedAt}}
	w.cols = w.tableColumns(t)

	w.newPage(true)
	w.text(marginL, marginT, contentW, 24, t.Title, 15, gopdf.Center)
	w.y = marginT + 30
	if t.Subtitle != "" {
		gp.SetTextColor(90, 90, 90)
		w.text(marginL, w.y, contentW, 12, t.Subtitle, 8, gopdf.Right)
		w.black()
		w.y += 16
	}
	w.tableHeader()
	if len(t.Rows) == 0 {
		w.emptyText("記録はありません")
	}
	for _, r := range t.Rows {
		w.tableRow(t, r)
	}
	w.closeTable()
	w.pageNumbers()
	if w.err != nil {
		return nil, w.err
	}
	var buf bytes.Buffer
	if err := gp.Write(&buf); err != nil {
		return nil, fmt.Errorf("PDF を書き出せません: %w", err)
	}
	return buf.Bytes(), nil
}

func (t TableReport) numeric(i int) bool { return i < len(t.Numeric) && t.Numeric[i] }

// tableColumns は、見出しと中身（はじめの 50 行）の長さから列の幅を決め、紙の幅に合わせて伸び縮みさせる。
func (w *pdfWriter) tableColumns(t TableReport) []column {
	cols := make([]column, len(t.Headers))
	natural := make([]float64, len(t.Headers))
	total := 0.0
	for i, h := range t.Headers {
		width := w.measure(h, 8) + 12
		for j, r := range t.Rows {
			if j >= 50 {
				break
			}
			if i < len(r) {
				if cw := w.measure(r[i], tableFont) + 12; cw > width {
					width = cw
				}
			}
		}
		if width < minColW {
			width = minColW
		}
		if width > maxColW {
			width = maxColW
		}
		natural[i] = width
		total += width
	}
	for i, h := range t.Headers {
		// 数の列は中身の幅のまま、文字の列で残りを分ける（足りなければ全体を縮め、折り返しで収める）
		cols[i] = column{key: fmt.Sprint(i), title: h, width: natural[i] * contentW / total}
	}
	if total < contentW {
		textTotal := 0.0
		for i := range cols {
			if !t.numeric(i) {
				textTotal += natural[i]
			}
		}
		for i := range cols {
			switch {
			case t.numeric(i):
				cols[i].width = natural[i]
			case textTotal > 0:
				cols[i].width = natural[i] + (contentW-total)*natural[i]/textTotal
			}
		}
		if textTotal == 0 {
			for i := range cols {
				cols[i].width = natural[i] * contentW / total
			}
		}
	}
	for i := range cols {
		if cols[i].width < minColW {
			cols[i].width = minColW
		}
	}
	return cols
}

func (w *pdfWriter) tableRow(t TableReport, r []string) {
	gp := w.gp
	lines := make([][]string, len(w.cols))
	maxLn := 1
	for i, c := range w.cols {
		v := ""
		if i < len(r) {
			v = r[i]
		}
		if t.numeric(i) {
			w.font(tableFont)
			lines[i] = []string{w.fit(v, c.width-6)} // 数は折り返さない
		} else {
			ls := w.split(v, c.width-8, tableFont, tableMaxLn)
			if len(ls) == 0 {
				ls = []string{""}
			}
			lines[i] = ls
		}
		if len(lines[i]) > maxLn {
			maxLn = len(lines[i])
		}
	}
	h := 6 + float64(maxLn)*tableLineH
	w.ensure(h, true)
	y := w.y
	x := marginL
	for i, c := range w.cols {
		ty := y + 3
		for _, s := range lines[i] {
			if t.numeric(i) {
				w.text(x+2, ty, c.width-6, tableLineH, s, tableFont, gopdf.Right)
			} else {
				w.text(x+4, ty, c.width-8, tableLineH, s, tableFont, gopdf.Left)
			}
			ty += tableLineH
		}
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

func (w *pdfWriter) emptyText(msg string) {
	h := 22.0
	w.gp.SetTextColor(110, 110, 110)
	w.text(marginL, w.y, contentW, h, msg, 8.5, gopdf.Center)
	w.black()
	w.gp.Line(marginL, w.y, marginL, w.y+h)
	w.gp.Line(marginL+contentW, w.y, marginL+contentW, w.y+h)
	w.y += h
}
