package search

import (
	"strings"
	"unicode/utf8"
)

// 絞り込みの名前（画面が、種類ごとに意味のある絞り込みだけを出すのに使う）。
const (
	facetDept    = "department"
	facetStaff   = "staff"
	facetDate    = "date"
	facetStatus  = "status"
	facetAmount  = "amount"
	facetCreator = "creator"
	facetAttach  = "attachment"
	facetNumber  = "number"
	facetUnread  = "unread"
)

// options は、状態の選択肢を、表示名の関数から作る。
func options(label func(string) string, codes ...string) []Option {
	out := make([]Option, 0, len(codes))
	for _, c := range codes {
		out = append(out, Option{Code: c, Label: label(c)})
	}
	return out
}

// mapLabel は、表示名の表を関数にする（無ければコードのまま）。
func mapLabel(m map[string]string) func(string) string {
	return func(c string) string {
		if v, ok := m[c]; ok {
			return v
		}
		return c
	}
}

// 「使っている・使っていない」の状態（お客様・品目・部屋・車両・承認ルート）。
var activeLabels = map[string]string{"active": "使っている", "inactive": "使っていない"}

func activeCode(active bool) (string, string) {
	if active {
		return "active", activeLabels["active"]
	}
	return "inactive", activeLabels["inactive"]
}

var activeOptions = options(mapLabel(activeLabels), "active", "inactive")

// truncate は、表示の件名を n 文字までにする。
func truncate(s string, n int) string {
	s = strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(s, "\r", " "), "\n", " "))
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n]) + "…"
}

// period は「開始〜終了」の表示（同じ日なら 1 つ）。
func period(from, to string) string {
	if to == "" || to == from {
		return from
	}
	return from + "〜" + to
}

// refIn は、参照している表の ID（JSON の配列）から、この種類の記録の ID を返す SQL を作る。
func refIn(table, column string) string {
	return "SELECT id FROM " + table + " WHERE " + column + " IN (SELECT value FROM json_each(?))"
}
