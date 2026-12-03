package expense

import "gyomu/app/internal/listsort"

// SortSpec は一覧の並べ替えの指定（ゼロ値は「指定なし（いつもの並び順）」）。
type SortSpec = listsort.Spec

// ListSort は経費の一覧の並べ替え（見出しを押して並べ替える）に使える項目。
// 式はここに書いたものだけを使う（利用者の入力を SQL に入れない）。指定が無いときは、これまでどおり新しい順。
// 一覧と出力（明細ごと）で同じ並び順にする。見られる範囲の条件（WHERE）は並べ替えで変わらない。
var ListSort = listsort.NewTable("c.id", "c.id DESC", map[string]listsort.Column{
	"claim_no": listsort.Col("c.claim_no"),
	"title":    listsort.Col("c.title"),
	"employee": listsort.Col(listsort.Either("e.last_name_kana || e.first_name_kana", "e.last_name || e.first_name")),
	"total":    listsort.Col("c.total"),
	// 申請した日時（まだ申請していない下書きは最後）
	"submitted_at": listsort.Col("c.submitted_at").BlankLast(),
})
