// Package printdoc は見積書・納品書・請求書などの帳票を、1 つのひな形から PDF と Excel に書き出す。
//
// 方針
//   - 金額はすべて呼び出し側（サーバーの計算結果）から受け取り、ここでは計算しない。
//     PDF・Excel・画面の金額が食い違わないようにするため
//   - 日本語フォントは実行ファイルに同梱したもの（IPAex ゴシック）を使う。
//     実行時にダウンロードしない
//   - 社内向けの項目（社内メモなど）は、呼び出し側が Document に入れない限り出力されない
package printdoc

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Party は宛先（お客様）。
type Party struct {
	Name       string `json:"name"`
	Honorific  string `json:"honorific"` // 御中・様。担当者を書く場合は空にして Contact 側に「様」を付ける
	PostalCode string `json:"postal_code"`
	Address    string `json:"address"`
	Contact    string `json:"contact"` // 先方の部署・担当者（「様」まで含めて渡す）
}

// Issuer は発行者（自社）。
type Issuer struct {
	Name       string `json:"name"`
	PostalCode string `json:"postal_code"`
	Address    string `json:"address"`
	Phone      string `json:"phone"`
	Fax        string `json:"fax"`
	Email      string `json:"email"`
	RegNo      string `json:"reg_no"` // 適格請求書発行事業者の登録番号（T＋13桁）
	Staff      string `json:"staff"`  // 自社の担当者
}

// Field は右上に並べる「番号」「日付」などの項目。
type Field struct {
	Label string `json:"label"`
	Value string `json:"value"`
}

// Line は明細の 1 行。数量・日付は表示用に整形済みの文字列で受け取る。
type Line struct {
	Date      string `json:"date"`
	Item      string `json:"item"`
	Spec      string `json:"spec"`
	Quantity  string `json:"quantity"`
	Unit      string `json:"unit"`
	UnitPrice int64  `json:"unit_price"`
	TaxRate   int    `json:"tax_rate"`
	Amount    int64  `json:"amount"`
	Note      string `json:"note"`
}

// TaxRow は税率ごとの内訳（適格請求書の記載事項）。
type TaxRow struct {
	Rate    int   `json:"rate"`
	Taxable int64 `json:"taxable"` // 税率ごとの対価の額（税抜。値引きを引いたあと）
	Tax     int64 `json:"tax"`
	// Discount は、伝票全体の値引きのうち、この税率に割り振った額（無ければ 0）
	Discount int64 `json:"discount"`
}

// Document は 1 枚の帳票。
type Document struct {
	Kind       string   `json:"kind"`  // quote / delivery / invoice / credit_note
	Title      string   `json:"title"` // 御見積書・納品書・請求書
	Number     string   `json:"number"`
	Fields     []Field  `json:"fields"`
	Recipient  Party    `json:"recipient"`
	Issuer     Issuer   `json:"issuer"`
	Subject    string   `json:"subject"`
	Lead       string   `json:"lead"` // 「下記のとおり…」
	TotalLabel string   `json:"total_label"`
	Lines      []Line   `json:"lines"`
	ShowDate   bool     `json:"show_date"` // 明細に日付の列を出す（請求書で納品日を示す）
	Subtotal   int64    `json:"subtotal"`
	Discount   int64    `json:"discount"`
	TaxTotal   int64    `json:"tax_total"`
	Total      int64    `json:"total"`
	TaxRows    []TaxRow `json:"tax_rows"`
	// Simple が true なら、合計欄は税込の 1 行だけにする（領収書など、税抜・消費税の内訳を持たない帳票）
	Simple    bool      `json:"simple,omitempty"`
	Notes     string    `json:"notes"`      // 備考（複数行可）
	Extra     []Field   `json:"extra"`      // 振込先など、備考の下に出す項目
	Stamp     string    `json:"stamp"`      // 「下書き」「取消」「再発行」など。空なら正式な書類
	StampNote string    `json:"stamp_note"` // スタンプの補足（取消理由など）
	Footer    string    `json:"footer"`     // 「※は軽減税率対象品目です」など
	Creator   string    `json:"-"`          // PDF の作成アプリ名（文書情報にだけ入れる）
	CreatedAt time.Time `json:"-"`
}

// TotalLine は合計欄の 1 行。PDF・Excel・画面は、この並びと言葉をそのまま使う（食い違わないように）。
type TotalLine struct {
	Label  string `json:"label"`
	Value  int64  `json:"value"`
	Strong bool   `json:"strong"`
}

// TotalLines は合計欄の行を返す。
//
//	小計（税抜）→ 値引き（税抜）→ 税率ごとに（値引きの割り振り → 対象額（税抜）→ 消費税）→ 消費税 合計 → 合計（税込）
func (d *Document) TotalLines() []TotalLine {
	if d.Simple {
		label := d.TotalLabel
		if label == "" {
			label = "合計（税込）"
		}
		return []TotalLine{{Label: label, Value: d.Total, Strong: true}}
	}
	rows := []TotalLine{{Label: "小計（税抜）", Value: d.Subtotal}}
	if d.Discount > 0 {
		rows = append(rows, TotalLine{Label: "値引き（税抜）", Value: -d.Discount})
	}
	for _, t := range d.TaxRows {
		if t.Discount > 0 {
			rows = append(rows, TotalLine{Label: "　うち" + RateShort(t.Rate) + "対象分の値引き", Value: -t.Discount})
		}
		rows = append(rows, TotalLine{Label: RateLabel(t.Rate) + " 対象額（税抜）", Value: t.Taxable})
		if t.Rate > 0 {
			rows = append(rows, TotalLine{Label: "　消費税（" + RateShort(t.Rate) + "）", Value: t.Tax})
		}
	}
	return append(rows,
		TotalLine{Label: "消費税 合計", Value: d.TaxTotal},
		TotalLine{Label: "合計（税込）", Value: d.Total, Strong: true},
	)
}

// FileName は保存用のファイル名を返す（例: 御見積書_Q-2026-0001.pdf）。
func (d *Document) FileName(ext string) string {
	name := d.Title
	if d.Number != "" {
		name += "_" + d.Number
	}
	if d.Stamp != "" {
		name += "_" + d.Stamp
	}
	safe := strings.Map(func(r rune) rune {
		switch r {
		case '/', '\\', ':', '*', '?', '"', '<', '>', '|', ' ', '　':
			return '_'
		}
		return r
	}, name)
	return safe + ext
}

// HasReducedRate は軽減税率（8%）の明細を含むかを返す。
func (d *Document) HasReducedRate() bool {
	for _, l := range d.Lines {
		if l.TaxRate == 8 {
			return true
		}
	}
	return false
}

// ---------------------------------------------------------------------------
// 書式
// ---------------------------------------------------------------------------

// Comma は 3 桁区切りの数字にする。
func Comma(v int64) string {
	neg := v < 0
	if neg {
		v = -v
	}
	s := strconv.FormatInt(v, 10)
	var b strings.Builder
	for i, r := range s {
		if i > 0 && (len(s)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(r)
	}
	if neg {
		return "-" + b.String()
	}
	return b.String()
}

// Yen は「￥1,234」の形にする。
func Yen(v int64) string {
	if v < 0 {
		return "-￥" + Comma(-v)
	}
	return "￥" + Comma(v)
}

// RateMark は明細の税率欄の表示（軽減税率には ※ を付ける）。
func RateMark(rate int) string {
	switch rate {
	case 8:
		return "8%※"
	case 0:
		return "非課税"
	default:
		return fmt.Sprintf("%d%%", rate)
	}
}

// RateLabel は税率ごとの内訳の見出し。
func RateLabel(rate int) string {
	switch rate {
	case 8:
		return "8%（軽減税率）"
	case 0:
		return "非課税・不課税"
	default:
		return fmt.Sprintf("%d%%", rate)
	}
}

// RateShort は括弧の中に入れる短い税率の表示（「消費税（8%・軽減税率）」のように使う）。
func RateShort(rate int) string {
	switch rate {
	case 8:
		return "8%・軽減税率"
	case 0:
		return "非課税"
	default:
		return fmt.Sprintf("%d%%", rate)
	}
}

// JapaneseDate は YYYY-MM-DD を「2026年9月10日」にする。
func JapaneseDate(s string) string {
	t, err := time.Parse("2006-01-02", s)
	if err != nil {
		return s
	}
	return fmt.Sprintf("%d年%d月%d日", t.Year(), int(t.Month()), t.Day())
}

// ShortDate は YYYY-MM-DD を「2026/09/10」にする（明細の日付欄用）。
func ShortDate(s string) string {
	if len(s) == 10 && s[4] == '-' && s[7] == '-' {
		return s[0:4] + "/" + s[5:7] + "/" + s[8:10]
	}
	return s
}

// PostalMark は郵便番号に〒を付ける。
func PostalMark(code string) string {
	code = strings.TrimSpace(code)
	if code == "" {
		return ""
	}
	return "〒" + code
}

func joinNonEmpty(sep string, parts ...string) string {
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return strings.Join(out, sep)
}

// spaced はタイトルの文字の間に空白を入れる（「請 求 書」）。4 文字以上はそのまま。
func spaced(title string) string {
	r := []rune(title)
	if len(r) > 4 {
		return title
	}
	parts := make([]string, len(r))
	for i, c := range r {
		parts[i] = string(c)
	}
	return strings.Join(parts, "　")
}
