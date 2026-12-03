package listsort_test

import (
	"errors"
	"reflect"
	"testing"

	"gyomu/app/internal/listsort"
)

var table = listsort.NewTable("q.id", "q.quoted_on DESC, q.id DESC", map[string]listsort.Column{
	"quote_no": listsort.Col("q.quote_no"),
	"customer": listsort.Col(listsort.Either("c.name_kana", "c.name")),
	"due_on":   listsort.Col("q.due_on").BlankLast(),
	"staff":    listsort.Col("e.last_name_kana", "e.first_name_kana"),
})

func TestOrderByUsesOnlyFixedExpressions(t *testing.T) {
	cases := []struct {
		spec listsort.Spec
		want string
	}{
		// 指定なしは、これまでの並び順
		{listsort.Spec{}, "q.quoted_on DESC, q.id DESC"},
		{listsort.Spec{Key: "quote_no"}, "q.quote_no ASC, q.id ASC"},
		{listsort.Spec{Key: "quote_no", Desc: true}, "q.quote_no DESC, q.id DESC"},
		{listsort.Spec{Key: "customer"}, "COALESCE(NULLIF(c.name_kana, ''), c.name) ASC, q.id ASC"},
		// 値が無いものは、どちらの向きでも最後
		{listsort.Spec{Key: "due_on"}, "((q.due_on) IS NULL OR (q.due_on) = '') ASC, q.due_on ASC, q.id ASC"},
		{listsort.Spec{Key: "due_on", Desc: true}, "((q.due_on) IS NULL OR (q.due_on) = '') ASC, q.due_on DESC, q.id DESC"},
		// 複数の式は同じ向きで並べる
		{listsort.Spec{Key: "staff", Desc: true}, "e.last_name_kana DESC, e.first_name_kana DESC, q.id DESC"},
		// 許可リストに無い鍵は、利用者の入力を埋め込まず、いつもの並び順にする
		{listsort.Spec{Key: "q.id; DROP TABLE quote"}, "q.quoted_on DESC, q.id DESC"},
	}
	for _, c := range cases {
		if got := table.OrderBy(c.spec); got != c.want {
			t.Errorf("OrderBy(%+v) = %q（%q のはず）", c.spec, got, c.want)
		}
	}
}

func TestParseValidatesKeyAndOrder(t *testing.T) {
	ok := []struct {
		key, order string
		want       listsort.Spec
	}{
		{"", "", listsort.Spec{}},
		{"", "desc", listsort.Spec{}}, // 項目の指定が無ければ向きは見ない
		{"quote_no", "", listsort.Spec{Key: "quote_no"}},
		{"quote_no", "asc", listsort.Spec{Key: "quote_no"}},
		{" quote_no ", "DESC", listsort.Spec{Key: "quote_no", Desc: true}},
	}
	for _, c := range ok {
		got, err := listsort.Parse(c.key, c.order, table)
		if err != nil || got != c.want {
			t.Errorf("Parse(%q, %q) = %+v, %v（%+v のはず）", c.key, c.order, got, err, c.want)
		}
	}
	for _, key := range []string{"id", "password_hash", "q.quote_no", "quote_no;", "QUOTE_NO"} {
		if _, err := listsort.Parse(key, "asc", table); !errors.Is(err, listsort.ErrUnknownKey) {
			t.Errorf("Parse(%q) の誤り: %v（ErrUnknownKey のはず）", key, err)
		}
	}
	for _, order := range []string{"up", "descending", "1", "asc;"} {
		if _, err := listsort.Parse("quote_no", order, table); !errors.Is(err, listsort.ErrBadOrder) {
			t.Errorf("Parse(order=%q) の誤り: %v（ErrBadOrder のはず）", order, err)
		}
	}
}

func TestKeys(t *testing.T) {
	if got, want := table.Keys(), []string{"customer", "due_on", "quote_no", "staff"}; !reflect.DeepEqual(got, want) {
		t.Errorf("Keys() = %v（%v のはず）", got, want)
	}
	if !table.Has("due_on") || table.Has("q.due_on") {
		t.Error("Has の判定が正しくありません")
	}
}

func TestNewTableRejectsBrokenDefinitions(t *testing.T) {
	for name, fn := range map[string]func(){
		"一意の列なし":    func() { listsort.NewTable("", "x.id", map[string]listsort.Column{"a": listsort.Col("x.a")}) },
		"いつもの並び順なし": func() { listsort.NewTable("x.id", "", map[string]listsort.Column{"a": listsort.Col("x.a")}) },
		"式なし":       func() { listsort.NewTable("x.id", "x.id", map[string]listsort.Column{"a": listsort.Col()}) },
		"区切り文字": func() {
			listsort.NewTable("x.id", "x.id", map[string]listsort.Column{"a": listsort.Col("x.a; DELETE")})
		},
	} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("%s: panic しませんでした", name)
				}
			}()
			fn()
		}()
	}
}
