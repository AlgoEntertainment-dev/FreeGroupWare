package search

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// 全角・半角・カタカナ・大文字小文字・アクセント記号をそろえる（日本語の濁点は残す）。
func TestFold(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"ＡＢＣ１２３", "abc123"},
		{"ｶﾀｶﾅ", "カタカナ"},
		{"ｶﾞｷﾞｸﾞ", "ガギグ"},
		{"㈱山田", "(株)山田"},
		{"Café", "cafe"},
		{"WIDGET Widget", "widget widget"},
		{"がぎぐぱ", "がぎぐぱ"},
		{"　全角の空白", " 全角の空白"},
		{"見積 Q-2026-0001", "見積 q-2026-0001"},
	} {
		if got := Fold(c.in); got != c.want {
			t.Errorf("Fold(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

// 抜粋に使う「元の文との対応つき」のそろえ方は、索引に入れる Fold と同じ文を作る。
func TestFoldWithMapMatchesFold(t *testing.T) {
	for _, s := range []string{"", "ＡＢＣｶﾞ㈱Café", "山田商事の見積（Ｑ－００１）", "éclair", "ﾊﾟｿｺﾝ　ＰＣ", strings.Repeat("あいう", 50)} {
		ft := foldWithMap(s)
		if ft.text != Fold(s) {
			t.Errorf("foldWithMap(%q) = %q, Fold = %q", s, ft.text, Fold(s))
		}
		if len(ft.start) != len(ft.text) || len(ft.end) != len(ft.text) {
			t.Errorf("対応の長さが違います: %q", s)
		}
	}
}

// 2 文字の索引は、空白をまたがない 2 文字の組を 1 回ずつ入れる（記号も字として扱う）。
func TestBigramText(t *testing.T) {
	got := bigramText("山田 太郎 山田a-b")
	for _, want := range []string{"山田\t", "太郎\t", "a-\t", "-b\t"} {
		if !strings.Contains(got, want) {
			t.Errorf("%q が入っていません: %q", want, got)
		}
	}
	if strings.Count(got, "山田\t") != 1 {
		t.Errorf("同じ組が 2 回入っています: %q", got)
	}
	if strings.Contains(got, "田 ") || strings.Contains(got, " 太") {
		t.Errorf("空白をまたぐ組が入っています: %q", got)
	}
}

// 金額は数字だけの形と区切りの形、番号・電話番号は数字だけの形も入れる。
func TestDigitsAndAmounts(t *testing.T) {
	if got := withDigits("03-1234-5678"); got != "03-1234-5678 0312345678" {
		t.Errorf("withDigits = %q", got)
	}
	if got := withDigits("１２３４"); got != "１２３４" {
		t.Errorf("数字だけの番号は、そのままのはず: %q", got)
	}
	if got := amountText(12000); got != "12000 12,000円" {
		t.Errorf("amountText(12000) = %q", got)
	}
	if got := amountText(500); got != "500円" {
		t.Errorf("amountText(500) = %q", got)
	}
	if got := groupDigits(-1234567); got != "-1,234,567" {
		t.Errorf("groupDigits = %q", got)
	}
}

// 検索語: 空白で分け、1 文字の語は使わず、長さ・数の上限を超えたら断る。
func TestParseQuery(t *testing.T) {
	q, err := ParseQuery("  山田　見積 a ＡＢＣ 山田 ")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(q.Terms, "|") != "山田|見積|abc" || strings.Join(q.Ignored, "|") != "a" {
		t.Errorf("語の分け方が違います: %+v", q)
	}
	for _, c := range []struct {
		in   string
		want error
	}{
		{"", ErrQueryEmpty},
		{"   　 ", ErrQueryEmpty},
		{strings.Repeat("あ", MaxQueryRunes+1), ErrQueryTooLong},
		{"aa bb cc dd ee ff gg hh ii", ErrQueryTooMany},
		{"a b c", ErrQueryTooShort},
	} {
		if _, err := ParseQuery(c.in); !errors.Is(err, c.want) {
			t.Errorf("ParseQuery(%q) = %v, want %v", c.in, err, c.want)
		}
	}
	if _, err := ParseQuery(strings.Repeat("あ", MaxQueryRunes)); err != nil {
		t.Errorf("200 文字ちょうどは受け付けるはず: %v", err)
	}
}

// 語は必ず FTS の文字列として囲む（中の " は二重にする）。3 文字以上は trigram、2 文字は 2 文字の索引。
func TestMatchExpressionsQuoteEverything(t *testing.T) {
	q, err := ParseQuery(`a"b OR NEAR( *^ 山田 アルミ`)
	if err != nil {
		t.Fatal(err)
	}
	if got := q.trigramMatch(); got != `"a""b" AND "near(" AND "アルミ"` {
		t.Errorf("trigramMatch = %s", got)
	}
	if got := q.bigramMatch(); got != `"or" AND "*^" AND "山田"` {
		t.Errorf("bigramMatch = %s", got)
	}
}

// 語に当たったところに印を付ける（元の文のまま。半角のカタカナでも、元の文字に印が付く）。
func TestHighlight(t *testing.T) {
	segs, ok := highlight("見積書のｱﾙﾐ部品とアルミ", []string{Fold("アルミ")}, 0)
	if !ok {
		t.Fatal("当たりがありません")
	}
	var hits []string
	var all strings.Builder
	for _, s := range segs {
		all.WriteString(s.Text)
		if s.Hit {
			hits = append(hits, s.Text)
		}
	}
	if strings.Join(hits, "|") != "ｱﾙﾐ|アルミ" || all.String() != "見積書のｱﾙﾐ部品とアルミ" {
		t.Errorf("印の付け方が違います: %+v", segs)
	}
	long := strings.Repeat("前置き", 60) + "目当ての語" + strings.Repeat("後書き", 60)
	segs, ok = highlight(long, []string{Fold("目当て")}, 40)
	if !ok || segs[0].Text != "…" || segs[len(segs)-1].Text != "…" {
		t.Errorf("長い文は前後を省くはず: %+v", segs)
	}
	if _, ok := highlight("関係の無い文", []string{"見積"}, 40); ok {
		t.Error("当たらない文に印が付きました")
	}
}

// この SQLite で FTS5 と trigram（と 2 文字の索引の形）を使える（使えなければ検索を止める。起動は止めない）。
func TestProbeFTS(t *testing.T) {
	if err := ProbeFTS(context.Background()); err != nil {
		t.Fatalf("FTS5・trigram を使えません: %v", err)
	}
}
