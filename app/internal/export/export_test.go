package export_test

import (
	"bytes"
	"strconv"
	"testing"

	"github.com/xuri/excelize/v2"

	"gyomu/app/internal/export"
)

// 数値の列は、整数も小数（数量）も数値のセルにし、コードの列は文字列のまま残すこと。
func TestWriteExcelNumericCells(t *testing.T) {
	var buf bytes.Buffer
	err := export.WriteExcel(&buf, []export.Table{{
		Name: "数量", Title: "数量の一覧",
		Headers: []string{"品名", "数量", "金額", "コード"},
		Rows: [][]string{
			{"鋼板", "2.5", "3750", "0123"},
			{"ボルト", "10", "1200", "12-34"},
			{"ナット", "-0.125", "12", "abc"},
		},
		Numeric: []bool{false, true, true, false},
	}})
	if err != nil {
		t.Fatalf("Excel を書き出せません: %v", err)
	}
	f, err := excelize.OpenReader(&buf)
	if err != nil {
		t.Fatalf("Excel を読めません: %v", err)
	}
	defer func() { _ = f.Close() }()
	sheet := f.GetSheetName(0)

	// 見出しは 3 行目（1 行目は表の名前）、データは 4 行目から
	if v, _ := f.GetCellValue(sheet, "B3"); v != "数量" {
		t.Errorf("見出しの位置が想定と異なります: %q", v)
	}
	for cell, want := range map[string]float64{"B4": 2.5, "B5": 10, "B6": -0.125, "C4": 3750, "C5": 1200} {
		typ, err := f.GetCellType(sheet, cell)
		if err != nil {
			t.Fatal(err)
		}
		if typ == excelize.CellTypeSharedString || typ == excelize.CellTypeInlineString {
			t.Errorf("%s が文字列のセルになっています（数値のセルにしてください）", cell)
			continue
		}
		raw, _ := f.GetCellValue(sheet, cell, excelize.Options{RawCellValue: true})
		got, err := strconv.ParseFloat(raw, 64)
		if err != nil || got != want {
			t.Errorf("%s の値: %q（%v のはず）", cell, raw, want)
		}
	}
	// コードは先頭の 0 を守るため文字列のまま
	if typ, _ := f.GetCellType(sheet, "D4"); typ != excelize.CellTypeSharedString {
		t.Errorf("コードの列が文字列のセルになっていません: %v", typ)
	}
	if v, _ := f.GetCellValue(sheet, "D4"); v != "0123" {
		t.Errorf("コードの先頭の 0 が消えています: %q", v)
	}
}

func TestWriteCSVHasBOM(t *testing.T) {
	var buf bytes.Buffer
	if err := export.WriteCSV(&buf, export.Table{Headers: []string{"品名", "数量"}, Rows: [][]string{{"鋼板", "2.5"}}}); err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(buf.Bytes(), []byte{0xEF, 0xBB, 0xBF}) {
		t.Error("CSV に UTF-8 BOM が付いていません")
	}
	if !bytes.Contains(buf.Bytes(), []byte("鋼板,2.5")) {
		t.Errorf("CSV の中身: %q", buf.String())
	}
}
