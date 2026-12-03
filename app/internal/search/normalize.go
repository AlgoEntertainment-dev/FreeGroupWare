package search

import (
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

// ---------------------------------------------------------------------------
// 文字のそろえ方（索引に入れる文と、検索語を同じ形にする）
//
//   - NFKC: 全角の英数字・記号を半角に、半角のカタカナを全角に、㈱ を (株) にそろえる
//   - 小文字: ABC と abc を同じにする
//   - ラテン文字のアクセント記号を外す（é → e）。日本語の濁点・半濁点（が・ぱ）はそのまま
//
// ひらがなとカタカナは区別する（「かな」で「カナ」は当たらない）。
// ---------------------------------------------------------------------------

// Fold は、探すための形にそろえた文を返す。
func Fold(s string) string {
	if s == "" {
		return ""
	}
	return stripLatinMarks(strings.ToLower(norm.NFKC.String(s)))
}

func isLatinExt(r rune) bool       { return (r >= 0xC0 && r <= 0x24F) || (r >= 0x1E00 && r <= 0x1EFF) }
func isCombiningLatin(r rune) bool { return r >= 0x300 && r <= 0x36F }

// stripLatinMarks は、ラテン文字のアクセント記号を外す（ほかの文字には触れない）。
func stripLatinMarks(s string) string {
	need := false
	for _, r := range s {
		if isLatinExt(r) || isCombiningLatin(r) {
			need = true
			break
		}
	}
	if !need {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	prevLatin := false
	for _, r := range s {
		switch {
		case isCombiningLatin(r) && prevLatin:
			// アクセント記号だけの文字（前がラテン文字のとき）は落とす
			continue
		case isLatinExt(r):
			d := norm.NFD.String(string(r))
			base, size := utf8.DecodeRuneInString(d)
			if size < len(d) && base < 0x250 && allCombiningLatin(d[size:]) {
				b.WriteRune(base)
			} else {
				b.WriteRune(r)
			}
			prevLatin = true
			continue
		default:
			b.WriteRune(r)
		}
		prevLatin = r < 0x250 && unicode.IsLetter(r)
	}
	return b.String()
}

func allCombiningLatin(s string) bool {
	for _, r := range s {
		if !isCombiningLatin(r) {
			return false
		}
	}
	return s != ""
}

// isBreak は、語の区切り（空白・改行・制御文字）か。
func isBreak(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }

// bigramText は、そろえた文から、2 文字ずつ重ねて区切った並び（タブ区切り）を作る（2 文字の語を探す索引に入れる）。
// 空白・改行をまたぐ組は作らない。同じ組は 1 回だけ入れる。
func bigramText(folded string) string {
	var b strings.Builder
	b.Grow(len(folded) * 2)
	// 組は 2 つの字の番号で覚える（組ごとに文字列を作らない。作り直しで 20 万件を入れるときの手間を減らす）
	seen := make(map[uint64]struct{}, 64)
	var prev rune
	has := false
	for _, r := range folded {
		if isBreak(r) {
			has = false
			continue
		}
		if has {
			key := uint64(uint32(prev))<<32 | uint64(uint32(r))
			if _, dup := seen[key]; !dup {
				seen[key] = struct{}{}
				b.WriteRune(prev)
				b.WriteRune(r)
				b.WriteByte('\t')
			}
		}
		prev, has = r, true
	}
	return b.String()
}

// digitsOnly は、数字だけを取り出す（全角の数字も半角にする）。
func digitsOnly(s string) string {
	s = norm.NFKC.String(s)
	var b strings.Builder
	for _, r := range s {
		if r >= '0' && r <= '9' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// withDigits は、番号・電話番号に、数字だけの形を添える（「03-1234-5678」を「0312345678」でも探せるように）。
func withDigits(s string) string {
	s = strings.TrimSpace(s)
	d := digitsOnly(s)
	if len(d) < 2 || d == norm.NFKC.String(s) {
		return s
	}
	return s + " " + d
}

// groupDigits は、金額を 3 桁ごとに「,」で区切る（12000 → 12,000）。
func groupDigits(n int64) string {
	s := strconv.FormatInt(n, 10)
	neg := strings.HasPrefix(s, "-")
	if neg {
		s = s[1:]
	}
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

// amountText は、金額を「12000」「12,000円」のどちらでも探せる文にする。
func amountText(n int64) string {
	plain := strconv.FormatInt(n, 10)
	grouped := groupDigits(n)
	if plain == grouped {
		return grouped + "円"
	}
	return plain + " " + grouped + "円"
}

// ---------------------------------------------------------------------------
// 抜粋のための、元の文とそろえた文の対応
// ---------------------------------------------------------------------------

// foldedText は、そろえた文と、そろえた文の 1 バイトごとに、それを作った元の文の範囲（バイト）を持つ。
// NFKC は「㈱」→「(株)」のように長さを変えるため、元の文の範囲で印を付けるのに使う。
type foldedText struct {
	orig  string
	text  string
	start []int
	end   []int
}

// foldWithMap は、Fold と同じ文を作り、元の文との対応を記録する（NFKC の区切りごとに処理する）。
func foldWithMap(orig string) foldedText {
	ft := foldedText{orig: orig}
	var it norm.Iter
	it.InitString(norm.NFKC, orig)
	var b strings.Builder
	for !it.Done() {
		p0 := it.Pos()
		seg := it.Next()
		p1 := it.Pos()
		f := stripLatinMarks(strings.ToLower(string(seg)))
		b.WriteString(f)
		for i := 0; i < len(f); i++ {
			ft.start = append(ft.start, p0)
			ft.end = append(ft.end, p1)
		}
	}
	ft.text = b.String()
	return ft
}

// span は元の文の中の範囲（バイト。[a, b)）。
type span struct{ a, b int }

// hits は、元の文の中で、語（そろえた形）に当たる範囲を、重なりをまとめて返す。
func (ft foldedText) hits(terms []string) []span {
	var out []span
	for _, t := range terms {
		if t == "" {
			continue
		}
		from := 0
		for from <= len(ft.text)-len(t) {
			i := strings.Index(ft.text[from:], t)
			if i < 0 {
				break
			}
			a := from + i
			b := a + len(t)
			out = append(out, span{ft.start[a], ft.end[b-1]})
			_, size := utf8.DecodeRuneInString(ft.text[a:])
			from = a + size
		}
	}
	if len(out) == 0 {
		return nil
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].a != out[j].a {
			return out[i].a < out[j].a
		}
		return out[i].b < out[j].b
	})
	merged := []span{out[0]}
	for _, s := range out[1:] {
		last := &merged[len(merged)-1]
		if s.a <= last.b {
			if s.b > last.b {
				last.b = s.b
			}
			continue
		}
		merged = append(merged, s)
	}
	return merged
}
