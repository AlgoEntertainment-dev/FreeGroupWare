package printdoc

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// 帳票の文字の折り返し。
//
// 日本語の禁則（句読点・閉じ括弧・小書きの仮名を行の頭に置かない、開き括弧を行の終わりに置かない）を守り、
// 型番・伝票番号・寸法のような英数字の続き（KB-1024、D-2026-0001、2400mm など）は途中で折り返さない。
// どうしても入らないとき（1 語が行の幅より長い）だけ、文字の途中で折り返す。

// 行の頭に来てはいけない文字。
const noLineStart = "、。，．,.：；:;？！?!）)］]｝}〕〉》」』】〙〗〟’”｠»ヽヾゝゞ々〻ーぁぃぅぇぉっゃゅょゎゕゖァィゥェォッャュョヮヵヶ・･‐゠–〜～%％‰℃°′″"

// 行の終わりに来てはいけない文字。
const noLineEnd = "（(［[｛{〔〈《「『【〘〖〝‘“｟«"

// isWordRune は、続けて 1 語として扱う英数字と記号か。
func isWordRune(r rune) bool {
	return r < utf8.RuneSelf && (unicode.IsLetter(r) || unicode.IsDigit(r) || strings.ContainsRune("-_./#:+&@%", r))
}

// breakTokens は、折り返しの単位（英数字の続きは 1 つ、それ以外は 1 文字ずつ）に分ける。
func breakTokens(s string) []string {
	rs := []rune(s)
	out := make([]string, 0, len(rs))
	for i := 0; i < len(rs); {
		if isWordRune(rs[i]) {
			j := i + 1
			for j < len(rs) && isWordRune(rs[j]) {
				j++
			}
			out = append(out, string(rs[i:j]))
			i = j
			continue
		}
		out = append(out, string(rs[i]))
		i++
	}
	return out
}

func firstRune(s string) rune {
	r, _ := utf8.DecodeRuneInString(s)
	return r
}

func lastRune(s string) rune {
	r, _ := utf8.DecodeLastRuneInString(s)
	return r
}

func noStart(tk string) bool { return tk != "" && strings.ContainsRune(noLineStart, firstRune(tk)) }
func noEnd(tk string) bool   { return tk != "" && strings.ContainsRune(noLineEnd, lastRune(tk)) }

// breakLines は、改行を含まない 1 段落を、幅（measure で測る）に収まる行に分ける。
func breakLines(s string, width float64, measure func(string) float64) []string {
	if s == "" {
		return nil
	}
	if width <= 0 {
		return []string{s}
	}
	var lines []string
	var cur []string
	join := func(ts []string) string { return strings.Join(ts, "") }
	queue := breakTokens(s)
	for len(queue) > 0 {
		tk := queue[0]
		if len(cur) == 0 && tk == " " {
			queue = queue[1:]
			continue
		}
		if measure(join(cur)+tk) <= width {
			cur = append(cur, tk)
			queue = queue[1:]
			continue
		}
		if len(cur) == 0 {
			// 1 語だけで幅を超える: 入るところまでで折り返す
			rs := []rune(tk)
			n := 0
			for n < len(rs) && measure(string(rs[:n+1])) <= width {
				n++
			}
			if n == 0 {
				n = 1
			}
			lines = append(lines, string(rs[:n]))
			if n < len(rs) {
				queue[0] = string(rs[n:])
			} else {
				queue = queue[1:]
			}
			continue
		}
		// tk の前で折り返す。行の頭に来てはいけない文字なら、いまの行の終わりの文字を次の行へ送る（追い出し）
		moved := 0
		if noStart(tk) {
			for len(cur)-moved > 1 {
				moved++
				if !noStart(cur[len(cur)-moved]) {
					break
				}
			}
		}
		// 行の終わりに開き括弧が残るなら、それも次の行へ送る
		for len(cur)-moved > 1 && noEnd(cur[len(cur)-moved-1]) {
			moved++
		}
		// 送った文字と tk が次の行に入らないときは、禁則をあきらめる（はみ出させない）
		if moved > 0 && measure(join(cur[len(cur)-moved:])+tk) > width {
			moved = 0
		}
		lines = append(lines, strings.TrimRight(join(cur[:len(cur)-moved]), " "))
		cur = append([]string(nil), cur[len(cur)-moved:]...)
	}
	if len(cur) > 0 {
		lines = append(lines, strings.TrimRight(join(cur), " "))
	}
	return lines
}
