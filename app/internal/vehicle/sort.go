package vehicle

import "gyomu/app/internal/listsort"

// SortSpec は一覧の並べ替えの指定（ゼロ値は「指定なし（いつもの並び順）」）。
type SortSpec = listsort.Spec

// ListSort は車両の一覧の並べ替え（見出しを押して並べ替える）に使える項目。
// 式はここに書いたものだけを使う（利用者の入力を SQL に入れない）。指定が無いときは、これまでどおり車の名前の順。
var ListSort = listsort.NewTable("v.id", "v.name, v.id", map[string]listsort.Column{
	"name":              listsort.Col("v.name"),
	"capacity":          listsort.Col("v.capacity"),
	"inspection_due_on": listsort.Col("v.inspection_due_on").BlankLast(),
	"insurance_due_on":  listsort.Col("v.insurance_due_on").BlankLast(),
	"odometer_km":       listsort.Col("v.odometer_km"),
	// これからの予約の数（一覧の列 upcoming_count）
	"upcoming": listsort.Col("upcoming_count"),
})
