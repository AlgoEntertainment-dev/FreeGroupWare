package search

import (
	"errors"
	"strings"
	"unicode/utf8"
)

// 検索語の決まり。
const (
	// MaxQueryRunes は、検索語の全体の長さの上限（文字）。
	MaxQueryRunes = 200
	// MaxTerms は、空白で区切った語の数の上限。
	MaxTerms = 8
	// MinTermRunes は、使う語の最短の長さ。1 文字の語は使わない（「2 文字以上で」と案内する）。
	MinTermRunes = 2
)

// 検索語の誤り。どれも「送り直せば直る」入力の誤り（400）。
var (
	ErrQueryEmpty    = errors.New("検索する言葉が入っていません")
	ErrQueryTooLong  = errors.New("検索する言葉が長すぎます")
	ErrQueryTooMany  = errors.New("検索する言葉の数が多すぎます")
	ErrQueryTooShort = errors.New("検索する言葉が短すぎます")
)

// Query は、そろえた検索語。すべての語を含むもの（AND）を探す。
type Query struct {
	// Terms は 2 文字以上の語（そろえた形・重なりなし・入力の順）
	Terms []string
	// Ignored は、使わなかった 1 文字の語（そろえた形）
	Ignored []string
}

// ParseQuery は、入力された検索語を語に分けて確かめる。
func ParseQuery(raw string) (Query, error) {
	var q Query
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return q, ErrQueryEmpty
	}
	if utf8.RuneCountInString(raw) > MaxQueryRunes {
		return q, ErrQueryTooLong
	}
	words := strings.FieldsFunc(Fold(raw), isBreak)
	if len(words) == 0 {
		return q, ErrQueryEmpty
	}
	if len(words) > MaxTerms {
		return q, ErrQueryTooMany
	}
	seen := map[string]bool{}
	for _, w := range words {
		if utf8.RuneCountInString(w) < MinTermRunes {
			q.Ignored = append(q.Ignored, w)
			continue
		}
		if !seen[w] {
			seen[w] = true
			q.Terms = append(q.Terms, w)
		}
	}
	if len(q.Terms) == 0 {
		return q, ErrQueryTooShort
	}
	return q, nil
}

// phrase は、語を FTS の文字列として囲む（中の " は二重にする）。語は必ずこれを通し、FTS の構文（OR・NEAR・*・^ など）を入れさせない。
func phrase(term string) string {
	return `"` + strings.ReplaceAll(term, `"`, `""`) + `"`
}

// trigramMatch は、3 文字以上の語を trigram の索引で探す式（無ければ空）。
func (q Query) trigramMatch() string {
	var parts []string
	for _, t := range q.Terms {
		if utf8.RuneCountInString(t) >= 3 {
			parts = append(parts, phrase(t))
		}
	}
	return strings.Join(parts, " AND ")
}

// bigramMatch は、2 文字の語を 2 文字の索引で探す式（無ければ空）。
func (q Query) bigramMatch() string {
	var parts []string
	for _, t := range q.Terms {
		if utf8.RuneCountInString(t) == 2 {
			parts = append(parts, phrase(t))
		}
	}
	return strings.Join(parts, " AND ")
}

// matchesAll は、そろえた文が、すべての語を含むか。
func (q Query) matchesAll(folded string) bool {
	for _, t := range q.Terms {
		if !strings.Contains(folded, t) {
			return false
		}
	}
	return true
}
