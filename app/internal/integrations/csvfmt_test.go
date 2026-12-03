package integrations

import (
	"errors"
	"strings"
	"testing"
)

// 文字コード: UTF-8（BOM なし・あり）と Shift_JIS で、それぞれ正しいバイト列になる。
func TestBuildCSVEncodings(t *testing.T) {
	headers := []string{"社員コード", "氏名"}
	rows := [][]string{{"E001", "山田 太郎"}}

	utf8, err := BuildCSV(FileFormat{Encoding: EncodingUTF8, HeaderRow: true}, headers, rows)
	if err != nil {
		t.Fatal(err)
	}
	if strings.HasPrefix(string(utf8), "\ufeff") {
		t.Error("UTF-8（BOM なし）なのに BOM が付いています")
	}
	if !strings.Contains(string(utf8), "山田 太郎") {
		t.Errorf("中身が入っていません: %q", string(utf8))
	}

	bom, err := BuildCSV(FileFormat{Encoding: EncodingUTF8BOM, HeaderRow: true}, headers, rows)
	if err != nil {
		t.Fatal(err)
	}
	if len(bom) < 3 || bom[0] != 0xEF || bom[1] != 0xBB || bom[2] != 0xBF {
		t.Error("UTF-8（BOM つき）なのに BOM がありません")
	}

	sjis, err := BuildCSV(FileFormat{Encoding: EncodingSJIS, HeaderRow: true}, headers, rows)
	if err != nil {
		t.Fatal(err)
	}
	// Shift_JIS の「山」は 0x8E 0x52。UTF-8 のままなら 3 バイトになる
	if len(sjis) >= len(bom) {
		t.Errorf("Shift_JIS のほうがバイト数が多いままです（%d / %d）", len(sjis), len(bom))
	}
	if strings.Contains(string(sjis), "山田") {
		t.Error("Shift_JIS に直っていません")
	}
}

// Shift_JIS で表せない文字は、化けたまま書き出さずに止め、どの行・どの列かを返す。
func TestBuildCSVRefusesUnencodable(t *testing.T) {
	headers := []string{"社員コード", "氏名"}
	// 「𠮷」（U+20BB7。いわゆる「つちよし」）は Shift_JIS で表せない
	rows := [][]string{{"E001", "𠮷田 花子"}}

	if _, err := BuildCSV(FileFormat{Encoding: EncodingUTF8, HeaderRow: true}, headers, rows); err != nil {
		t.Fatalf("UTF-8 では書き出せるはずです: %v", err)
	}
	_, err := BuildCSV(FileFormat{Encoding: EncodingSJIS, HeaderRow: true}, headers, rows)
	if err == nil {
		t.Fatal("Shift_JIS で表せない文字を、断らずに書き出しました")
	}
	if !errors.Is(err, ErrUnencodable) {
		t.Fatalf("違う誤りです: %v", err)
	}
	var ee *EncodeError
	if !errors.As(err, &ee) || len(ee.Chars) == 0 {
		t.Fatalf("表せなかった文字を返していません: %v", err)
	}
	c := ee.Chars[0]
	if c.Row != 1 || c.Column != 2 || c.Header != "氏名" {
		t.Errorf("場所が違います: %+v", c)
	}
	if !strings.Contains(err.Error(), "U+20BB7") {
		t.Errorf("符号位置を示していません: %v", err)
	}
}

// 区切り文字と改行を変えられる。区切り・引用符・改行を含む値は「"」で囲む。
func TestBuildCSVDelimitersAndQuoting(t *testing.T) {
	headers := []string{"a", "b"}
	rows := [][]string{{"x,y", `z"w`}, {"改\n行", " 前後の空白 "}}

	comma, err := BuildCSV(FileFormat{Encoding: EncodingUTF8, Delimiter: DelimiterComma,
		Newline: NewlineLF, HeaderRow: true}, headers, rows)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(comma), `"x,y"`) {
		t.Errorf("区切りを含む値を囲んでいません: %q", string(comma))
	}
	if !strings.Contains(string(comma), `"z""w"`) {
		t.Errorf("引用符を二重にしていません: %q", string(comma))
	}
	if !strings.Contains(string(comma), `" 前後の空白 "`) {
		t.Errorf("前後の空白を囲んでいません: %q", string(comma))
	}

	tab, err := BuildCSV(FileFormat{Encoding: EncodingUTF8, Delimiter: DelimiterTab,
		Newline: NewlineCRLF, HeaderRow: true}, headers, [][]string{{"x,y", "z"}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(tab), "x,y\tz") {
		t.Errorf("タブ区切りなのにカンマの値を囲んでいます: %q", string(tab))
	}
	if !strings.Contains(string(tab), "\r\n") {
		t.Errorf("CRLF になっていません: %q", string(tab))
	}
}

// 桁落ち: 社員コードの前の 0 と、大きな数は、そのままの文字で書き出す（丸めない・指数にしない）。
func TestBuildCSVKeepsDigits(t *testing.T) {
	headers := []string{"社員コード", "電話", "金額"}
	rows := [][]string{{"000123", "0312345678", "1234567890123"}}
	out, err := BuildCSV(FileFormat{Encoding: EncodingUTF8, Newline: NewlineLF, HeaderRow: true}, headers, rows)
	if err != nil {
		t.Fatal(err)
	}
	body := string(out)
	for _, want := range []string{"000123", "0312345678", "1234567890123"} {
		if !strings.Contains(body, want) {
			t.Errorf("%q がそのまま出ていません: %q", want, body)
		}
	}
	if strings.Contains(body, "E+") || strings.Contains(body, "e+") {
		t.Errorf("指数の書き方になっています: %q", body)
	}
	// 数に見える値は囲まない（囲む・囲まないで取り込みが変わる給与ソフトがあるため、素直に出す）
	if strings.Contains(body, `"000123"`) {
		t.Errorf("数に見える値を囲んでいます: %q", body)
	}
}

// 時間の書き方: hh:mm・小数・分。
func TestFormatMinutes(t *testing.T) {
	for _, c := range []struct {
		min    int
		format string
		places int
		want   string
	}{
		{510, TimeHHMM, 2, "8:30"},
		{510, TimeDecimal, 2, "8.50"},
		{510, TimeDecimal, 1, "8.5"},
		{510, TimeMinutes, 2, "510"},
		{-90, TimeHHMM, 2, "-1:30"},
		{0, TimeHHMM, 2, "0:00"},
		{605, TimeHHMM, 2, "10:05"},
		{606, TimeDecimal, 2, "10.10"},
	} {
		if got := FormatMinutes(c.min, c.format, c.places); got != c.want {
			t.Errorf("%d 分（%s）: %s ではなく %s", c.min, c.format, c.want, got)
		}
	}
}

// 日数（1000 = 1 日）と日付・対象年月の書き方。
func TestFormatDaysAndDates(t *testing.T) {
	if got := FormatDaysMilli(1500, 1); got != "1.5" {
		t.Errorf("日数: %s", got)
	}
	if got := FormatDaysMilli(1000, 0); got != "1" {
		t.Errorf("日数（桁 0）: %s", got)
	}
	for _, c := range []struct{ in, format, want string }{
		{"2026-09-30", DateISO, "2026-09-30"},
		{"2026-09-30", DateSlash, "2026/09/30"},
		{"2026-09-30", DateCompact, "20260930"},
	} {
		if got := FormatDate(c.in, c.format); got != c.want {
			t.Errorf("日付 %s: %s ではなく %s", c.format, c.want, got)
		}
	}
	for _, c := range []struct{ in, format, want string }{
		{"2026-09", MonthISO, "2026-09"},
		{"2026-09", MonthSlash, "2026/09"},
		{"2026-09", MonthCompact, "202609"},
	} {
		if got := FormatMonth(c.in, c.format); got != c.want {
			t.Errorf("対象年月 %s: %s ではなく %s", c.format, c.want, got)
		}
	}
}

// サンプル CSV の見出しの読み込み: 文字コードと区切り文字を見分け、見出しを取り出す。
func TestReadHeaderRow(t *testing.T) {
	utf8 := "\ufeffVersion,従業員識別子,従業員番号,,,,,,,所定労働時間\n2,,E001,,,,,,,8:00\n"
	d, err := ReadHeaderRow([]byte(utf8))
	if err != nil {
		t.Fatal(err)
	}
	if d.Encoding != EncodingUTF8BOM || d.Delimiter != DelimiterComma {
		t.Errorf("見分けが違います: %s / %s", d.Encoding, d.Delimiter)
	}
	if len(d.Headers) != 10 || d.Headers[0] != "Version" || d.Headers[9] != "所定労働時間" {
		t.Errorf("見出しが違います: %q", d.Headers)
	}
	if len(d.Sample) != 1 || d.Sample[0][2] != "E001" {
		t.Errorf("見本が違います: %q", d.Sample)
	}

	tab, err := ReadHeaderRow([]byte("社員コード\t氏名\t実労働時間\r\nE001\t山田\t8:00\r\n"))
	if err != nil {
		t.Fatal(err)
	}
	if tab.Delimiter != DelimiterTab || len(tab.Headers) != 3 {
		t.Errorf("タブ区切りを見分けられません: %s %q", tab.Delimiter, tab.Headers)
	}

	sjisBytes, err := encodeText(EncodingSJIS, "社員コード,氏名\nE001,山田\n")
	if err != nil {
		t.Fatal(err)
	}
	sjis, err := ReadHeaderRow(sjisBytes)
	if err != nil {
		t.Fatal(err)
	}
	if sjis.Encoding != EncodingSJIS || sjis.Headers[1] != "氏名" {
		t.Errorf("Shift_JIS を見分けられません: %s %q", sjis.Encoding, sjis.Headers)
	}
	if sjis.Notice == "" {
		t.Error("Shift_JIS と見分けたことを知らせていません")
	}

	if _, err := ReadHeaderRow(nil); err == nil {
		t.Error("空のファイルを受け付けました")
	}
}

// 見出しから項目を推し量る（下書き。人が確かめて決める）。
func TestGuessItem(t *testing.T) {
	for _, c := range []struct{ header, want string }{
		{"従業員番号", "employee_no"},
		{"社員コード", "employee_no"},
		{"氏名", "employee_name"},
		{"時間外労働時間（分）", "over_minutes"},
		{"法定内残業時間（分）", "within_legal_over_minutes"},
		{"深夜労働時間（分）", "night_minutes"},
		{"有休取得日数", "paid_leave_days"},
		{"遅刻日数", "late_days"},
		{"遅刻時間（分）", "late_minutes"},
		{"借方セグメント1", ItemBlank},
	} {
		if got := guessItem(c.header); got != c.want {
			t.Errorf("「%s」: %q ではなく %q", c.header, c.want, got)
		}
	}
}
