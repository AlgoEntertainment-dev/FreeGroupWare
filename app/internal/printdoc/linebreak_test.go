package printdoc

import (
	"reflect"
	"testing"
	"unicode/utf8"
)

// 1 文字を幅 1 として測る（全角・半角を区別しない簡単な物差し）。
func runeWidth(s string) float64 { return float64(utf8.RuneCountInString(s)) }

func TestBreakLines(t *testing.T) {
	cases := []struct {
		name  string
		in    string
		width float64
		want  []string
	}{
		{"ふつうの折り返し", "あいうえおかきくけこ", 4, []string{"あいうえ", "おかきく", "けこ"}},
		{"読点を行の頭に置かない", "あいう、えお", 3, []string{"あい", "う、え", "お"}},
		{"句点と閉じ括弧が続いても行の頭に置かない", "あいう。」え", 3, []string{"あい", "う。」", "え"}},
		{"開き括弧を行の終わりに置かない", "あい（うえ）お", 3, []string{"あい", "（う", "え）お"}},
		{"伝票番号・型番を途中で折り返さない", "型番 KB-1024 納品 D-2026-0001", 12, []string{"型番 KB-1024 納", "品", "D-2026-0001"}},
		{"寸法の数字と単位を分けない", "高さ2400mm×幅1800mm", 8, []string{"高さ2400mm", "×幅1800mm"}},
		{"行の幅より長い語だけは文字の途中で折り返す", "ABCDEFGHIJ", 4, []string{"ABCD", "EFGH", "IJ"}},
		{"折り返した行の頭の空白は消す", "abc def ghi", 7, []string{"abc def", "ghi"}},
		{"禁則を守ると次の行に入らないときは、はみ出させない", "あ。", 1, []string{"あ", "。"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := breakLines(c.in, c.width, runeWidth)
			if !reflect.DeepEqual(got, c.want) {
				t.Errorf("breakLines(%q, %v) = %q, want %q", c.in, c.width, got, c.want)
			}
			for _, l := range got {
				if runeWidth(l) > c.width {
					t.Errorf("行が幅を超えています: %q", l)
				}
			}
		})
	}
}
