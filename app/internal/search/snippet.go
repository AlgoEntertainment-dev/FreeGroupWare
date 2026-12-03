package search

import (
	"strings"
	"unicode/utf8"
)

// Segment は、抜粋・件名の一続きの文字（Hit は語に当たったところ）。画面は HTML にせず、文字のまま並べて Hit に印を付ける。
type Segment struct {
	Text string `json:"text"`
	Hit  bool   `json:"hit,omitempty"`
}

// snippetWidth は、抜粋の長さ（文字）。
const snippetWidth = 90

// highlight は、元の文 s の中で語に当たるところに印を付ける。width が 0 より大きければ、最初に当たったところの前後だけにする。
// 当たるところが無ければ ok は false。
func highlight(s string, terms []string, width int) (segs []Segment, ok bool) {
	if s == "" {
		return nil, false
	}
	ft := foldWithMap(s)
	spans := ft.hits(terms)
	if len(spans) == 0 {
		return nil, false
	}
	ws, we := 0, len(s)
	if width > 0 && utf8.RuneCountInString(s) > width {
		ws, we = window(s, spans[0].a, width)
	}
	if ws > 0 {
		segs = append(segs, Segment{Text: "…"})
	}
	pos := ws
	for _, sp := range spans {
		a, b := sp.a, sp.b
		if b <= ws || a >= we {
			continue
		}
		if a < ws {
			a = ws
		}
		if b > we {
			b = we
		}
		if a > pos {
			segs = appendText(segs, s[pos:a], false)
		}
		segs = appendText(segs, s[a:b], true)
		pos = b
	}
	if pos < we {
		segs = appendText(segs, s[pos:we], false)
	}
	if we < len(s) {
		segs = append(segs, Segment{Text: "…"})
	}
	return segs, true
}

// window は、最初に当たったところ（at。バイト）の少し前から width 文字の範囲（バイト）を返す。
func window(s string, at, width int) (int, int) {
	before := width / 3
	// at の前へ before 文字戻る
	start := at
	for i := 0; i < before && start > 0; i++ {
		_, size := utf8.DecodeLastRuneInString(s[:start])
		start -= size
	}
	end := start
	for i := 0; i < width && end < len(s); i++ {
		_, size := utf8.DecodeRuneInString(s[end:])
		end += size
	}
	// 終わりまで届いたら、前へ広げて幅を使い切る
	for end >= len(s) && start > 0 && utf8.RuneCountInString(s[start:end]) < width {
		_, size := utf8.DecodeLastRuneInString(s[:start])
		start -= size
	}
	return start, end
}

// appendText は、改行・タブを空白にして区切りを足す（同じ種類が続けばつなげる）。
func appendText(segs []Segment, text string, hit bool) []Segment {
	text = strings.Map(func(r rune) rune {
		if r == '\n' || r == '\r' || r == '\t' {
			return ' '
		}
		return r
	}, text)
	if text == "" {
		return segs
	}
	if n := len(segs); n > 0 && segs[n-1].Hit == hit && segs[n-1].Text != "…" {
		segs[n-1].Text += text
		return segs
	}
	return append(segs, Segment{Text: text, Hit: hit})
}

// describe は、1 件の結果について、語に当たった項目の名前・抜粋・件名の印を作る。
// 抜粋は、件名以外で最初に当たった項目から作る（件名にしか当たらなければ件名から）。
func describe(d *Doc, terms []string) (matched []string, snippetField string, snippet []Segment, title []Segment) {
	if segs, ok := highlight(d.Title, terms, 0); ok {
		title = segs
	} else if d.Title != "" {
		title = []Segment{{Text: d.Title}}
	}
	for _, f := range d.Fields {
		segs, ok := highlight(f.Text, terms, snippetWidth)
		if !ok {
			continue
		}
		matched = append(matched, f.Label)
		if snippet == nil && !(f.Text == d.Title && len(d.Fields) > 1) {
			snippet, snippetField = segs, f.Label
		}
	}
	if snippet == nil {
		for _, f := range d.Fields {
			if segs, ok := highlight(f.Text, terms, snippetWidth); ok {
				snippet, snippetField = segs, f.Label
				break
			}
		}
	}
	return matched, snippetField, snippet, title
}
