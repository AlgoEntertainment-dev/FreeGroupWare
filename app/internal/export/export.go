// Package export は一覧の CSV / Excel 出力と、全データの一括エクスポートを担う。
//
// 方針
//   - CSV は UTF-8 BOM 付き。BOM が無いと Excel で開いたときに日本語が化けるため
//   - Excel は見出しを固定表示（スクロールしても項目名が見える）
//   - 数字に見える文字列（電話番号・郵便番号・社員番号）は文字列として書き出し、
//     先頭の 0 が消えたり指数表記になったりしないようにする
package export

import (
	"encoding/csv"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/xuri/excelize/v2"

	"gyomu/app/internal/timeutil"
)

// Table は出力する 1 枚分の表。
type Table struct {
	// Name はシート名・ファイル名に使う。
	Name string
	// Title は表の上に出す見出し（Excel のみ。空なら出さない）。
	Title   string
	Headers []string
	Rows    [][]string
	// Numeric は列ごとに「金額・件数などの数値として書く」かどうか（Excel のみ）。
	// 整数（1200）と小数（2.5）を数値のセルにする。空の値はそのまま空にする。
	// 指定の無い列は文字列として書く（コードや電話番号の先頭の 0 を守るため）。
	Numeric []bool
}

// WriteCSV は CSV を書き出す。
//
// Excel で開けるよう UTF-8 BOM を付ける。
func WriteCSV(w io.Writer, t Table) error {
	// BOM。これが無いと Excel が Shift_JIS と誤認して文字化けする。
	if _, err := w.Write([]byte{0xEF, 0xBB, 0xBF}); err != nil {
		return err
	}

	cw := csv.NewWriter(w)
	if len(t.Headers) > 0 {
		if err := cw.Write(t.Headers); err != nil {
			return err
		}
	}
	for _, row := range t.Rows {
		if err := cw.Write(row); err != nil {
			return err
		}
	}
	cw.Flush()
	return cw.Error()
}

// WriteExcel は 1 つ以上の表を 1 つの Excel ファイルへ書き出す。
func WriteExcel(w io.Writer, tables []Table) error {
	if len(tables) == 0 {
		return fmt.Errorf("出力する表がありません")
	}

	f := excelize.NewFile()
	defer func() { _ = f.Close() }()

	headerStyle, err := f.NewStyle(&excelize.Style{
		Font:      &excelize.Font{Bold: true, Size: 11},
		Fill:      excelize.Fill{Type: "pattern", Pattern: 1, Color: []string{"#E8F3EC"}},
		Alignment: &excelize.Alignment{Vertical: "center", WrapText: false},
		Border: []excelize.Border{
			{Type: "bottom", Color: "#8AA99A", Style: 1},
		},
	})
	if err != nil {
		return err
	}
	titleStyle, err := f.NewStyle(&excelize.Style{
		Font: &excelize.Font{Bold: true, Size: 14},
	})
	if err != nil {
		return err
	}
	textStyle, err := f.NewStyle(&excelize.Style{
		// 数字に見える文字列を、そのままの形で表示する
		NumFmt: 49, // "@"（文字列）
	})
	if err != nil {
		return err
	}
	numberFormat := "#,##0"
	numberStyle, err := f.NewStyle(&excelize.Style{CustomNumFmt: &numberFormat})
	if err != nil {
		return err
	}
	// 数量（2.5 枚など）・率は小数の数値のセルにする（小数点以下は必要な桁だけ見せる）
	decimalFormat := "#,##0.0##"
	decimalStyle, err := f.NewStyle(&excelize.Style{CustomNumFmt: &decimalFormat})
	if err != nil {
		return err
	}

	used := map[string]bool{}
	firstSheet := ""

	for _, t := range tables {
		sheet := uniqueSheetName(t.Name, used)
		if firstSheet == "" {
			firstSheet = sheet
			// 既定シートの名前を変えて使う
			if err := f.SetSheetName("Sheet1", sheet); err != nil {
				return err
			}
		} else if _, err := f.NewSheet(sheet); err != nil {
			return err
		}

		row := 1
		if t.Title != "" {
			cell, _ := excelize.CoordinatesToCellName(1, row)
			if err := f.SetCellValue(sheet, cell, t.Title); err != nil {
				return err
			}
			_ = f.SetCellStyle(sheet, cell, cell, titleStyle)
			row += 2
		}

		headerRow := row
		for i, h := range t.Headers {
			cell, _ := excelize.CoordinatesToCellName(i+1, headerRow)
			if err := f.SetCellValue(sheet, cell, h); err != nil {
				return err
			}
			_ = f.SetCellStyle(sheet, cell, cell, headerStyle)
		}
		row++

		for _, r := range t.Rows {
			for i, v := range r {
				cell, _ := excelize.CoordinatesToCellName(i+1, row)
				if i < len(t.Numeric) && t.Numeric[i] {
					// 金額・件数は数値のセルにする（Excel で合計できるように）
					if n, err := strconv.ParseInt(v, 10, 64); err == nil {
						if err := f.SetCellInt(sheet, cell, n); err != nil {
							return err
						}
						_ = f.SetCellStyle(sheet, cell, cell, numberStyle)
						continue
					}
					if decimalLike.MatchString(v) {
						if x, err := strconv.ParseFloat(v, 64); err == nil {
							if err := f.SetCellFloat(sheet, cell, x, -1, 64); err != nil {
								return err
							}
							_ = f.SetCellStyle(sheet, cell, cell, decimalStyle)
							continue
						}
					}
				}
				if looksNumericString(v) {
					// 電話番号や社員番号を数値化させない
					if err := f.SetCellStr(sheet, cell, v); err != nil {
						return err
					}
					_ = f.SetCellStyle(sheet, cell, cell, textStyle)
				} else if err := f.SetCellValue(sheet, cell, v); err != nil {
					return err
				}
			}
			row++
		}

		// 見出しを固定して、スクロールしても項目名が見えるようにする
		if len(t.Headers) > 0 {
			top, _ := excelize.CoordinatesToCellName(1, headerRow+1)
			_ = f.SetPanes(sheet, &excelize.Panes{
				Freeze: true, Split: false, XSplit: 0, YSplit: headerRow,
				TopLeftCell: top, ActivePane: "bottomLeft",
			})
		}
		applyColumnWidths(f, sheet, t)
	}

	if idx, err := f.GetSheetIndex(firstSheet); err == nil {
		f.SetActiveSheet(idx)
	}
	return f.Write(w)
}

// applyColumnWidths は内容に応じて列幅を調整する。
func applyColumnWidths(f *excelize.File, sheet string, t Table) {
	for i := range t.Headers {
		width := utf8.RuneCountInString(t.Headers[i])
		for _, r := range t.Rows {
			if i < len(r) {
				if n := utf8.RuneCountInString(r[i]); n > width {
					width = n
				}
			}
		}
		// 日本語は 1 文字あたりの幅が広いので少し余裕を持たせる
		w := float64(width)*1.4 + 3
		if w < 8 {
			w = 8
		}
		if w > 60 {
			w = 60
		}
		col, err := excelize.ColumnNumberToName(i + 1)
		if err != nil {
			continue
		}
		_ = f.SetColWidth(sheet, col, col, w)
	}
}

// numericLike は「数値に見えるが数値として扱ってほしくない」文字列。
var numericLike = regexp.MustCompile(`^[0-9]+([-－][0-9]+)*$`)

// decimalLike は、数値の列に書く小数（数量・率）。
var decimalLike = regexp.MustCompile(`^-?[0-9]+\.[0-9]+$`)

func looksNumericString(v string) bool {
	if v == "" {
		return false
	}
	// 先頭が 0 の連番、ハイフン区切りの電話番号など
	return numericLike.MatchString(v) && (strings.HasPrefix(v, "0") || strings.Contains(v, "-"))
}

// uniqueSheetName は Excel の制約に合うシート名を作る。
//
// 31 文字以内、`: \ / ? * [ ]` を含まない、重複しない。
func uniqueSheetName(name string, used map[string]bool) string {
	cleaned := strings.Map(func(r rune) rune {
		switch r {
		case ':', '\\', '/', '?', '*', '[', ']':
			return '_'
		}
		return r
	}, name)
	cleaned = strings.TrimSpace(cleaned)
	if cleaned == "" {
		cleaned = "データ"
	}

	runes := []rune(cleaned)
	if len(runes) > 31 {
		runes = runes[:31]
		cleaned = string(runes)
	}

	base := cleaned
	for i := 2; used[cleaned]; i++ {
		suffix := fmt.Sprintf("(%d)", i)
		r := []rune(base)
		if len(r)+len(suffix) > 31 {
			r = r[:31-len(suffix)]
		}
		cleaned = string(r) + suffix
	}
	used[cleaned] = true
	return cleaned
}

// FileName は日本語名と日時から、保存しやすいファイル名を作る。
func FileName(base, ext string) string {
	stamp := timeutil.Now().In(timeutil.JST).Format("20060102-1504")
	safe := strings.Map(func(r rune) rune {
		switch r {
		case '/', '\\', ':', '*', '?', '"', '<', '>', '|', ' ':
			return '_'
		}
		return r
	}, base)
	return fmt.Sprintf("%s_%s%s", safe, stamp, ext)
}

// ContentType は形式に応じた MIME 型を返す。
func ContentType(format string) string {
	if format == "xlsx" {
		return "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"
	}
	return "text/csv; charset=utf-8"
}

// NormalizeFormat は指定された形式を csv / xlsx のどちらかへ寄せる。
func NormalizeFormat(format string) string {
	if strings.EqualFold(format, "xlsx") || strings.EqualFold(format, "excel") {
		return "xlsx"
	}
	return "csv"
}
