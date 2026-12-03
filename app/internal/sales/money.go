// Package sales は販売業務（顧客・見積・受注・納品・請求・入金）を担う。
//
// 金額の扱い
//   - 金額は円の整数。浮動小数を使わない
//   - 数量は 1/1000 単位の整数（1.5 個 → 1500）
//   - 端数処理は会社設定（切捨／切上／四捨五入）に従う
package sales

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
)

// 端数処理の方法。
const (
	RoundFloor = "floor"
	RoundCeil  = "ceil"
	RoundHalf  = "round"
)

// QuantityScale は数量の内部表現の倍率。
const QuantityScale = 1000

// LineAmount は明細金額（税抜）を求める。
//
//	金額 = 単価 × 数量
//
// 数量は 1/1000 単位のため 1000 で割る。
// この割り算は四捨五入で行う。端数処理の設定は「税額」に対して適用するものであり、
// 明細金額の丸めまで変えると、単価×数量の見た目と合わなくなるため。
func LineAmount(unitPrice int64, quantityMilli int64) int64 {
	if unitPrice == 0 || quantityMilli == 0 {
		return 0
	}
	return divRoundHalf(unitPrice*quantityMilli, QuantityScale)
}

// divRoundHalf は四捨五入付きの整数除算（負数にも対応）。
func divRoundHalf(a, b int64) int64 {
	if b == 0 {
		return 0
	}
	neg := (a < 0) != (b < 0)
	if a < 0 {
		a = -a
	}
	if b < 0 {
		b = -b
	}
	q := (a*2 + b) / (b * 2)
	if neg {
		return -q
	}
	return q
}

// applyRounding は端数処理の設定に従って a/b を丸める。
func applyRounding(a, b int64, mode string) int64 {
	if b == 0 {
		return 0
	}
	switch mode {
	case RoundCeil:
		neg := (a < 0) != (b < 0)
		aa, bb := abs64(a), abs64(b)
		q := (aa + bb - 1) / bb
		if neg {
			return -q
		}
		return q
	case RoundHalf:
		return divRoundHalf(a, b)
	default: // RoundFloor（切り捨て）
		neg := (a < 0) != (b < 0)
		aa, bb := abs64(a), abs64(b)
		q := aa / bb
		if neg {
			return -q
		}
		return q
	}
}

func abs64(v int64) int64 {
	if v < 0 {
		return -v
	}
	return v
}

// Line は税計算に必要な明細の情報。
type Line struct {
	TaxRate int
	Amount  int64
}

// TaxRow は税率ごとの内訳。適格請求書の記載に必要。
type TaxRow struct {
	TaxRate int   `json:"tax_rate"`
	Taxable int64 `json:"taxable_amount"`
	Tax     int64 `json:"tax_amount"`
}

// Totals は伝票の合計。
type Totals struct {
	Subtotal int64    `json:"subtotal"`
	Discount int64    `json:"discount"`
	TaxTotal int64    `json:"tax_total"`
	Total    int64    `json:"total"`
	Rows     []TaxRow `json:"tax_rows"`
}

// Compute は明細と値引きから合計を求める。
//
// 値引きは税率ごとの金額に応じて按分する。
// 按分の端数は、金額が最も大きい税率へ寄せる（合計が必ず一致するようにするため）。
//
// 消費税は **税率ごとにまとめてから** 計算する。
// 明細ごとに計算して足すと、端数の積み重ねで請求額がずれる。
func Compute(lines []Line, discount int64, rounding string) Totals {
	byRate := map[int]int64{}
	var subtotal int64

	for _, l := range lines {
		byRate[l.TaxRate] += l.Amount
		subtotal += l.Amount
	}

	// 値引きが小計を超えないようにする
	if discount < 0 {
		discount = 0
	}
	if discount > subtotal {
		discount = subtotal
	}

	rates := make([]int, 0, len(byRate))
	for r := range byRate {
		rates = append(rates, r)
	}
	// 税率の高い順に並べる（請求書の表示順として自然）
	sort.Sort(sort.Reverse(sort.IntSlice(rates)))

	totals := Totals{Subtotal: subtotal, Discount: discount, Rows: []TaxRow{}}
	if subtotal == 0 {
		return totals
	}

	// 値引きの按分
	allocated := map[int]int64{}
	var allocatedSum int64
	for _, r := range rates {
		share := divRoundHalf(discount*byRate[r], subtotal)
		allocated[r] = share
		allocatedSum += share
	}
	// 端数を、金額が最大の税率へ寄せる
	if diff := discount - allocatedSum; diff != 0 && len(rates) > 0 {
		largest := rates[0]
		for _, r := range rates {
			if byRate[r] > byRate[largest] {
				largest = r
			}
		}
		allocated[largest] += diff
	}

	for _, r := range rates {
		taxable := byRate[r] - allocated[r]
		// 値引きの割り振りで元の金額を下回らないようにする。
		// ただし、その税率の明細がもともとマイナス（値引きの行だけの納品など）のときは
		// マイナスのまま計算し、税額も差し引く。
		if byRate[r] >= 0 && taxable < 0 {
			taxable = 0
		}
		tax := applyRounding(taxable*int64(r), 100, rounding)

		totals.Rows = append(totals.Rows, TaxRow{TaxRate: r, Taxable: taxable, Tax: tax})
		totals.TaxTotal += tax
	}

	totals.Total = subtotal - discount + totals.TaxTotal
	return totals
}

// ---------------------------------------------------------------------------
// 表示・入力の変換
// ---------------------------------------------------------------------------

// FormatQuantity は内部表現の数量を表示用の文字列にする。
//
//	1000 → "1"、1500 → "1.5"、1234 → "1.234"
//
// 不要な 0 は落とす。
func FormatQuantity(milli int64) string {
	neg := milli < 0
	if neg {
		milli = -milli
	}
	whole := milli / QuantityScale
	frac := milli % QuantityScale

	var s string
	if frac == 0 {
		s = strconv.FormatInt(whole, 10)
	} else {
		fracStr := fmt.Sprintf("%03d", frac)
		fracStr = strings.TrimRight(fracStr, "0")
		s = strconv.FormatInt(whole, 10) + "." + fracStr
	}
	if neg {
		return "-" + s
	}
	return s
}

// ParseQuantity は入力された数量を内部表現へ変換する。
//
// "1" → 1000、"1.5" → 1500、"" → 0。
// 小数第 4 位以下は四捨五入する。
func ParseQuantity(s string) (int64, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, nil
	}
	// 全角のピリオドやマイナスにも耐える
	s = strings.NewReplacer("．", ".", "－", "-", "ー", "-", "，", "", ",", "").Replace(s)

	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return 0, fmt.Errorf("数量として読み取れません: %q", s)
	}
	if f > 1e9 || f < -1e9 {
		return 0, fmt.Errorf("数量が大きすぎます: %q", s)
	}
	// 浮動小数の誤差を避けるため、いったん 1000 倍して四捨五入する
	if f >= 0 {
		return int64(f*QuantityScale + 0.5), nil
	}
	return int64(f*QuantityScale - 0.5), nil
}

// ParseMoney は入力された金額（円）を整数へ変換する。
func ParseMoney(s string) (int64, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, nil
	}
	s = strings.NewReplacer("，", "", ",", "", "円", "", "￥", "", "¥", "", "－", "-", "ー", "-").Replace(s)
	v, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		// 小数が入力された場合は四捨五入して受け入れる
		f, ferr := strconv.ParseFloat(s, 64)
		if ferr != nil {
			return 0, fmt.Errorf("金額として読み取れません: %q", s)
		}
		if f >= 0 {
			return int64(f + 0.5), nil
		}
		return int64(f - 0.5), nil
	}
	return v, nil
}

// FormatYen は金額を「1,234円」の形にする。
func FormatYen(v int64) string {
	return addThousandSeparator(v) + "円"
}

func addThousandSeparator(v int64) string {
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

// ValidTaxRates は扱える税率（%）。
var ValidTaxRates = []int{10, 8, 0}

// IsValidTaxRate は税率が扱える値かを返す。
func IsValidTaxRate(rate int) bool {
	for _, r := range ValidTaxRates {
		if r == rate {
			return true
		}
	}
	return false
}

// TaxRateLabel は税率の表示名を返す。
func TaxRateLabel(rate int) string {
	switch rate {
	case 10:
		return "10%"
	case 8:
		return "8%（軽減）"
	case 0:
		return "非課税"
	default:
		return fmt.Sprintf("%d%%", rate)
	}
}
