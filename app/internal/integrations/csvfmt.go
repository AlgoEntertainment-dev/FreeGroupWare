// Package integrations は、給与ソフト・会計ソフトへ渡すための書き出し（CSV）と、
// 公式 API での連携（OAuth 2.0）を担う（利用者の依頼 §12〜§15）。
//
// 原則
//   - 給与ソフトへ渡せるのは、勤怠を**締めた月**だけ（attendance.PayrollMonths が確かめる）
//   - 会計へ渡す仕訳は、会社ごとの**対応表**で人が決めた勘定科目・税区分だけを使う。
//     システムが勝手に科目を決めない。対応の無い行は「未設定」のまま残し、承認も書き出しもさせない
//   - 同じ売上・入金を二重に計上しないよう、元の記録 1 つにつき連携 ID（link_key）を 1 つだけ持つ
//   - 名前つきのひな型（プリセット）は、**公開仕様を直接確かめたものだけ**。
//     確かめられないソフトは、汎用のひな型とサンプル CSV の見出しの読み込みで会社ごとに作る
//   - API 連携は、相手の公式の認証（OAuth 2.0 認可コード + PKCE）だけを使い、
//     ID・パスワードは預からない。トークンは封をして保存する。
//     本物の相手につないで確かめるまで「本物の連携済み」とは書かない
package integrations

import (
	"bytes"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"golang.org/x/text/encoding/japanese"
	"golang.org/x/text/transform"
)

// ---------------------------------------------------------------------------
// 文字コード・区切り・改行
// ---------------------------------------------------------------------------

// 文字コード。
const (
	EncodingUTF8    = "utf8"
	EncodingUTF8BOM = "utf8bom"
	EncodingSJIS    = "sjis"
)

// 区切り文字。
const (
	DelimiterComma     = "comma"
	DelimiterTab       = "tab"
	DelimiterSemicolon = "semicolon"
)

// 改行。
const (
	NewlineCRLF = "crlf"
	NewlineLF   = "lf"
)

// EncodingLabel は文字コードの表示名。
func EncodingLabel(e string) string {
	switch e {
	case EncodingUTF8:
		return "UTF-8（BOM なし）"
	case EncodingUTF8BOM:
		return "UTF-8（BOM つき・Excel 向け）"
	case EncodingSJIS:
		return "Shift_JIS"
	}
	return e
}

// DelimiterLabel は区切り文字の表示名。
func DelimiterLabel(d string) string {
	switch d {
	case DelimiterComma:
		return "カンマ（,）"
	case DelimiterTab:
		return "タブ"
	case DelimiterSemicolon:
		return "セミコロン（;）"
	}
	return d
}

// delimiterRune は区切り文字の実体。
func delimiterRune(d string) rune {
	switch d {
	case DelimiterTab:
		return '\t'
	case DelimiterSemicolon:
		return ';'
	}
	return ','
}

func newlineText(n string) string {
	if n == NewlineLF {
		return "\n"
	}
	return "\r\n"
}

// ValidEncoding は、使ってよい文字コードか。
func ValidEncoding(e string) bool {
	return e == EncodingUTF8 || e == EncodingUTF8BOM || e == EncodingSJIS
}

// ValidDelimiter は、使ってよい区切り文字か。
func ValidDelimiter(d string) bool {
	return d == DelimiterComma || d == DelimiterTab || d == DelimiterSemicolon
}

// ---------------------------------------------------------------------------
// Shift_JIS に直せない文字
// ---------------------------------------------------------------------------

// ErrUnencodable は、選んだ文字コードで表せない文字があることを表す。
// **化けた文字をそのまま書き出さず、必ずここで止める**（利用者の依頼 §12「文字化けの試験」）。
var ErrUnencodable = errors.New("選んだ文字コードで表せない文字があります")

// UnencodableChar は、表せなかった文字 1 つと、それがどこにあったか。
type UnencodableChar struct {
	// Char は表せなかった文字
	Char string `json:"char"`
	// Code は Unicode の符号位置（U+XXXX）
	Code string `json:"code"`
	// Row は行番号（1 から。見出しの行は 0）
	Row int `json:"row"`
	// Column は列番号（1 から）
	Column int `json:"column"`
	// Header はその列の見出し
	Header string `json:"header"`
	// Text は元の値（そのままでは分かりにくいときのため）
	Text string `json:"text"`
}

// EncodeError は、文字コードに直せなかったときの誤り。表せなかった文字を全部そろえて返す。
type EncodeError struct {
	Encoding string
	Chars    []UnencodableChar
}

func (e *EncodeError) Error() string {
	if len(e.Chars) == 0 {
		return ErrUnencodable.Error()
	}
	names := make([]string, 0, len(e.Chars))
	seen := map[string]bool{}
	for _, c := range e.Chars {
		if seen[c.Char] {
			continue
		}
		seen[c.Char] = true
		names = append(names, fmt.Sprintf("「%s」（%s）", c.Char, c.Code))
		if len(names) >= 8 {
			break
		}
	}
	return fmt.Sprintf("%s で表せない文字が %d か所あります: %s。%s",
		EncodingLabel(e.Encoding), len(e.Chars), strings.Join(names, "・"),
		"その文字を別の書き方に直すか、文字コードを UTF-8 に変えてください（化けたまま書き出しません）。")
}

func (e *EncodeError) Unwrap() error { return ErrUnencodable }

// sjisEncodable は、その文字を Shift_JIS で表せるか。
func sjisEncodable(r rune) bool {
	if r < 0x80 {
		// 半角の英数字・記号。制御文字は書き出しの前に取り除く
		return true
	}
	_, _, err := transform.String(japanese.ShiftJIS.NewEncoder(), string(r))
	return err == nil
}

// checkEncodable は、行の中で選んだ文字コードに直せない文字を集める。
func checkEncodable(encoding string, headers []string, rows [][]string) []UnencodableChar {
	if encoding != EncodingSJIS {
		return nil
	}
	var out []UnencodableChar
	scan := func(row int, cells []string) {
		for i, cell := range cells {
			for _, r := range cell {
				if sjisEncodable(r) {
					continue
				}
				header := ""
				if i < len(headers) {
					header = headers[i]
				}
				out = append(out, UnencodableChar{
					Char: string(r), Code: fmt.Sprintf("U+%04X", r),
					Row: row, Column: i + 1, Header: header, Text: cell,
				})
			}
		}
	}
	if len(headers) > 0 {
		scan(0, headers)
	}
	for i, row := range rows {
		scan(i+1, row)
	}
	return out
}

// ---------------------------------------------------------------------------
// CSV の組み立て
// ---------------------------------------------------------------------------

// FileFormat は 1 つのファイルの書き方。
type FileFormat struct {
	Encoding  string
	Delimiter string
	Newline   string
	// HeaderRow が false なら見出しの行を出さない
	HeaderRow bool
}

// Normalize は、値の無い項目に既定を入れる。
func (f FileFormat) Normalize() FileFormat {
	if !ValidEncoding(f.Encoding) {
		f.Encoding = EncodingUTF8BOM
	}
	if !ValidDelimiter(f.Delimiter) {
		f.Delimiter = DelimiterComma
	}
	if f.Newline != NewlineLF {
		f.Newline = NewlineCRLF
	}
	return f
}

// quoteAlways は、常に「"」で囲む列かどうかを決める必要が無いことを示す。
// 区切り・引用符・改行を含む値だけ囲み、そうでない値はそのまま出す
// （社員番号の前の 0 を守るため、数に見える文字列も囲まない。Excel の解釈は利用者に案内する）。
func needsQuote(v string, delim rune) bool {
	if v == "" {
		return false
	}
	if strings.ContainsRune(v, delim) || strings.ContainsAny(v, "\"\r\n") {
		return true
	}
	// 先頭・末尾の空白は、囲まないと落ちる実装があるため囲む
	return strings.TrimSpace(v) != v
}

func writeCell(b *strings.Builder, v string, delim rune) {
	if !needsQuote(v, delim) {
		b.WriteString(v)
		return
	}
	b.WriteByte('"')
	b.WriteString(strings.ReplaceAll(v, `"`, `""`))
	b.WriteByte('"')
}

// BuildCSV は、見出しと行から CSV のバイト列を作る。
//
// 選んだ文字コードで表せない文字があれば、**書き出さずに** *EncodeError を返す
// （化けた文字・「?」に置き換えた文字をそのまま渡さない）。
func BuildCSV(f FileFormat, headers []string, rows [][]string) ([]byte, error) {
	f = f.Normalize()
	if bad := checkEncodable(f.Encoding, headersFor(f, headers), rows); len(bad) > 0 {
		return nil, &EncodeError{Encoding: f.Encoding, Chars: bad}
	}
	delim := delimiterRune(f.Delimiter)
	nl := newlineText(f.Newline)

	var b strings.Builder
	line := func(cells []string) {
		for i, c := range cells {
			if i > 0 {
				b.WriteRune(delim)
			}
			writeCell(&b, c, delim)
		}
		b.WriteString(nl)
	}
	if f.HeaderRow && len(headers) > 0 {
		line(headers)
	}
	for _, row := range rows {
		line(row)
	}
	return encodeText(f.Encoding, b.String())
}

func headersFor(f FileFormat, headers []string) []string {
	if !f.HeaderRow {
		return nil
	}
	return headers
}

// encodeText は、組み立てた文字列を選んだ文字コードのバイト列にする。
func encodeText(encoding, text string) ([]byte, error) {
	switch encoding {
	case EncodingSJIS:
		out, _, err := transform.Bytes(japanese.ShiftJIS.NewEncoder(), []byte(text))
		if err != nil {
			// checkEncodable で先に見つけているはずだが、取りこぼしても化けた結果は返さない
			return nil, &EncodeError{Encoding: encoding}
		}
		return out, nil
	case EncodingUTF8BOM:
		return append([]byte{0xEF, 0xBB, 0xBF}, text...), nil
	default:
		return []byte(text), nil
	}
}

// ---------------------------------------------------------------------------
// 見出しの読み込み（サンプル CSV の 1 行目）
// ---------------------------------------------------------------------------

// DetectedHeader は、読み込んだサンプル CSV の見分け。
type DetectedHeader struct {
	Encoding  string   `json:"encoding"`
	Delimiter string   `json:"delimiter"`
	Headers   []string `json:"headers"`
	// Sample は 2 行目以降の見本（多くても 3 行）
	Sample [][]string `json:"sample"`
	// Notice は、見分けについての知らせ（文字コードを推し量ったなど）
	Notice string `json:"notice"`
}

// ReadHeaderRow は、給与ソフト・会計ソフトからもらったサンプル CSV の 1 行目を読み、
// 文字コードと区切り文字を見分けて見出しの一覧を返す。
//
// 中身（2 行目以降）は 3 行だけ見本として残し、それ以上は読まない・保存しない
// （他社の社員の値をこちらに取り込まないため）。
func ReadHeaderRow(raw []byte) (*DetectedHeader, error) {
	if len(raw) == 0 {
		return nil, errors.New("ファイルが空です。給与ソフトから取り出したサンプル CSV を選んでください。")
	}
	text, encoding, notice, err := decodeText(raw)
	if err != nil {
		return nil, err
	}
	text = strings.TrimPrefix(text, "\ufeff")
	lines := splitLines(text)
	if len(lines) == 0 || strings.TrimSpace(lines[0]) == "" {
		return nil, errors.New("1 行目に見出しがありません。給与ソフトのサンプル CSV をそのまま選んでください。")
	}
	delim := detectDelimiter(lines[0])
	out := &DetectedHeader{Encoding: encoding, Delimiter: delim, Notice: notice}
	out.Headers = parseLine(lines[0], delimiterRune(delim))
	for i := 1; i < len(lines) && len(out.Sample) < 3; i++ {
		if strings.TrimSpace(lines[i]) == "" {
			continue
		}
		out.Sample = append(out.Sample, parseLine(lines[i], delimiterRune(delim)))
	}
	if len(out.Headers) == 0 {
		return nil, errors.New("1 行目から見出しを読み取れませんでした。")
	}
	return out, nil
}

// decodeText は、UTF-8（BOM あり・なし）と Shift_JIS を見分けて文字列にする。
func decodeText(raw []byte) (text, encoding, notice string, err error) {
	if bytes.HasPrefix(raw, []byte{0xEF, 0xBB, 0xBF}) {
		return string(raw[3:]), EncodingUTF8BOM, "", nil
	}
	if utf8.Valid(raw) {
		return string(raw), EncodingUTF8, "", nil
	}
	decoded, _, derr := transform.Bytes(japanese.ShiftJIS.NewDecoder(), raw)
	if derr != nil {
		return "", "", "", errors.New("文字コードを見分けられませんでした。UTF-8 か Shift_JIS のサンプル CSV を選んでください。")
	}
	return string(decoded), EncodingSJIS,
		"文字コードを Shift_JIS と見分けました。見出しが化けていないか確かめてください。", nil
}

func splitLines(text string) []string {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	return strings.Split(text, "\n")
}

// detectDelimiter は 1 行目でいちばん多く出てくる区切り文字を選ぶ（引用符の外だけ数える）。
func detectDelimiter(line string) string {
	best, bestCount := DelimiterComma, 0
	for _, d := range []string{DelimiterComma, DelimiterTab, DelimiterSemicolon} {
		if n := countOutsideQuotes(line, delimiterRune(d)); n > bestCount {
			best, bestCount = d, n
		}
	}
	return best
}

func countOutsideQuotes(line string, delim rune) int {
	n, inQuote := 0, false
	for _, r := range line {
		switch {
		case r == '"':
			inQuote = !inQuote
		case r == delim && !inQuote:
			n++
		}
	}
	return n
}

// parseLine は 1 行を区切り文字で分ける（「"」で囲まれた中の区切りは分けない）。
func parseLine(line string, delim rune) []string {
	var out []string
	var cur strings.Builder
	inQuote := false
	rs := []rune(line)
	for i := 0; i < len(rs); i++ {
		r := rs[i]
		switch {
		case r == '"' && inQuote && i+1 < len(rs) && rs[i+1] == '"':
			cur.WriteRune('"')
			i++
		case r == '"':
			inQuote = !inQuote
		case r == delim && !inQuote:
			out = append(out, strings.TrimSpace(cur.String()))
			cur.Reset()
		default:
			cur.WriteRune(r)
		}
	}
	out = append(out, strings.TrimSpace(cur.String()))
	// 末尾の空の列は落とす（Excel が付ける余分な区切り）
	for len(out) > 0 && out[len(out)-1] == "" {
		out = out[:len(out)-1]
	}
	return out
}

// ---------------------------------------------------------------------------
// 値の書き方（時間・日数・日付・金額）
// ---------------------------------------------------------------------------

// 時間の書き方。
const (
	TimeHHMM    = "hhmm"    // 8:30
	TimeDecimal = "decimal" // 8.50
	TimeMinutes = "minutes" // 510
	// TimeHours は decimal の別名（列ごとの単位で使う）
	TimeHours = "hours"
	// UnitDays は日数の列
	UnitDays = "days"
)

// 日付の書き方。
const (
	DateISO     = "iso"     // 2026-09-30
	DateSlash   = "slash"   // 2026/09/30
	DateCompact = "compact" // 20260930
)

// 対象年月の書き方。
const (
	MonthISO     = "month_iso"     // 2026-09
	MonthSlash   = "month_slash"   // 2026/09
	MonthCompact = "month_compact" // 202609
)

// FormatMinutes は分を、決めた書き方の文字にする。
//
//	hhmm    8:30（マイナスは -8:30）
//	decimal 8.50（桁数は places）
//	minutes 510
func FormatMinutes(minutes int, format string, places int) string {
	switch format {
	case TimeMinutes:
		return strconv.Itoa(minutes)
	case TimeDecimal, TimeHours:
		if places < 0 {
			places = 0
		}
		if places > 4 {
			places = 4
		}
		return strconv.FormatFloat(float64(minutes)/60.0, 'f', places, 64)
	default:
		sign := ""
		if minutes < 0 {
			sign, minutes = "-", -minutes
		}
		return fmt.Sprintf("%s%d:%02d", sign, minutes/60, minutes%60)
	}
}

// FormatDaysMilli は 1000 = 1 日の日数を、小数の文字にする（末尾の 0 は places のぶんだけ残す）。
func FormatDaysMilli(milli, places int) string {
	if places < 0 {
		places = 0
	}
	if places > 3 {
		places = 3
	}
	return strconv.FormatFloat(float64(milli)/1000.0, 'f', places, 64)
}

// FormatDate は YYYY-MM-DD を、決めた書き方の文字にする。
func FormatDate(iso, format string) string {
	if len(iso) < 10 {
		return iso
	}
	y, m, d := iso[0:4], iso[5:7], iso[8:10]
	switch format {
	case DateSlash:
		return y + "/" + m + "/" + d
	case DateCompact:
		return y + m + d
	default:
		return y + "-" + m + "-" + d
	}
}

// FormatMonth は YYYY-MM を、決めた書き方の文字にする。
func FormatMonth(label, format string) string {
	if len(label) < 7 {
		return label
	}
	y, m := label[0:4], label[5:7]
	switch format {
	case MonthSlash:
		return y + "/" + m
	case MonthCompact:
		return y + m
	default:
		return y + "-" + m
	}
}

// FormatAmount は円の金額を文字にする（マイナスは style で決める）。
func FormatAmount(amount int64, style string) string {
	if amount >= 0 || style != "paren" {
		return strconv.FormatInt(amount, 10)
	}
	return "(" + strconv.FormatInt(-amount, 10) + ")"
}
