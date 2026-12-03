// Package listsort は、一覧の並べ替え（見出しを押して並べ替える）の指定を、決まった SQL の並び順に変える。
//
// 並べ替えに使える項目は、一覧ごとの許可リスト（Table）で決める。利用者の入力（sort・order）は
// 許可リストを引く鍵としてだけ使い、SQL へ直接埋め込まない（式はすべてコードに書いたもの）。
// どの並べ替えでも最後に一意の列（ID）を加え、同じ値が並んでもページをまたいで順番が変わらないようにする。
// 並べ替えは ORDER BY だけを変える。見られる範囲・絞り込みの条件（WHERE）には触れない。
package listsort

import (
	"errors"
	"fmt"
	"sort"
	"strings"
)

// Spec は並べ替えの指定（許可リストで確かめたもの）。ゼロ値は「指定なし（いつもの並び順）」。
type Spec struct {
	Key  string
	Desc bool
}

// IsZero は指定が無いかを返す。
func (s Spec) IsZero() bool { return s.Key == "" }

// Column は並べ替えに使える 1 つの項目（決まった SQL の式）。
type Column struct {
	exprs     []string
	blankLast bool
}

// Col は並べ替えの式を作る。式は呼び出し側がリテラルで書くこと（利用者の入力を渡さない）。
// 複数渡すと、前の式が同じときに次の式で並べる（向きはすべて同じ）。
func Col(exprs ...string) Column { return Column{exprs: exprs} }

// BlankLast は、値が無いもの（NULL・空の文字）を、昇順・降順のどちらでも最後に並べる。
// 判定には最初の式を使う（納期・担当者など、決めていないものがある項目に使う）。
func (c Column) BlankLast() Column {
	c.blankLast = true
	return c
}

// Either は「primary が空なら fallback」の式を返す（フリガナが無ければ名前で並べる、など）。
// どちらも呼び出し側がリテラルで書いた式であること。
func Either(primary, fallback string) string {
	return "COALESCE(NULLIF(" + primary + ", ''), " + fallback + ")"
}

// Table は一覧ごとの並べ替えの許可リスト。
type Table struct {
	cols     map[string]Column
	tiebreak string
	fallback string
}

// NewTable は許可リストを作る。
//
//   - tiebreak: 一意の列（例: q.id）。どの並べ替えでも最後に加える
//   - fallback: 指定が無いときの並び順（ORDER BY の中身。これまでの並び順をそのまま書く）
//
// 定義の誤り（空の式など）はプログラムの誤りなので panic する（起動時・テストで見つかる）。
func NewTable(tiebreak, fallback string, cols map[string]Column) Table {
	if strings.TrimSpace(tiebreak) == "" || strings.TrimSpace(fallback) == "" {
		panic("listsort: 一意の列といつもの並び順を指定してください")
	}
	out := make(map[string]Column, len(cols))
	for k, c := range cols {
		if k == "" || len(c.exprs) == 0 {
			panic(fmt.Sprintf("listsort: 並べ替えの項目 %q に式がありません", k))
		}
		for _, e := range c.exprs {
			if strings.TrimSpace(e) == "" || strings.Contains(e, ";") {
				panic(fmt.Sprintf("listsort: 並べ替えの項目 %q の式が正しくありません", k))
			}
		}
		out[k] = c
	}
	return Table{cols: out, tiebreak: tiebreak, fallback: fallback}
}

// Keys は並べ替えに使える項目の鍵を、名前の順に返す。
func (t Table) Keys() []string {
	keys := make([]string, 0, len(t.cols))
	for k := range t.cols {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// Has は鍵が許可リストにあるかを返す。
func (t Table) Has(key string) bool {
	_, ok := t.cols[key]
	return ok
}

// OrderBy は ORDER BY の中身を返す。指定が無い・許可リストに無い鍵なら、いつもの並び順を返す。
//
// 例: 見積日の新しい順 → q.quoted_on DESC, q.id DESC
// 値が無いものを最後にする項目は、先頭に「NULL か空の文字か」の判定（昇順）を置く。
func (t Table) OrderBy(s Spec) string {
	c, ok := t.cols[s.Key]
	if s.Key == "" || !ok {
		return t.fallback
	}
	dir := " ASC"
	if s.Desc {
		dir = " DESC"
	}
	parts := make([]string, 0, len(c.exprs)+2)
	if c.blankLast {
		e := c.exprs[0]
		parts = append(parts, "(("+e+") IS NULL OR ("+e+") = '') ASC")
	}
	for _, e := range c.exprs {
		parts = append(parts, e+dir)
	}
	parts = append(parts, t.tiebreak+dir)
	return strings.Join(parts, ", ")
}

// 並べ替えの指定の誤り。
var (
	// ErrUnknownKey は、許可リストに無い項目で並べ替えようとしたとき。
	ErrUnknownKey = errors.New("この一覧は、指定された項目では並べ替えられません")
	// ErrBadOrder は、向き（order）が asc・desc のどちらでもないとき。
	ErrBadOrder = errors.New("並べ替えの向きは asc（小さい順）か desc（大きい順）で指定してください")
)

// Parse は sort・order の値を確かめて Spec にする。
//
// sort が空なら「指定なし」（order は見ない）。order が空なら asc。
// 許可リストに無い項目は ErrUnknownKey、向きの誤りは ErrBadOrder（黙って無視しない）。
func Parse(key, order string, t Table) (Spec, error) {
	key = strings.TrimSpace(key)
	if key == "" {
		return Spec{}, nil
	}
	if !t.Has(key) {
		return Spec{}, ErrUnknownKey
	}
	switch strings.ToLower(strings.TrimSpace(order)) {
	case "", "asc":
		return Spec{Key: key}, nil
	case "desc":
		return Spec{Key: key, Desc: true}, nil
	}
	return Spec{}, ErrBadOrder
}
