package equipment

import "gyomu/app/internal/listsort"

// SortSpec は一覧の並べ替えの指定（ゼロ値は「指定なし（いつもの並び順）」）。
type SortSpec = listsort.Spec

// ListSort は備品の一覧の並べ替え（見出しを押して並べ替える）に使える項目。
// 式はここに書いたものだけを使う（利用者の入力を SQL に入れない）。指定が無いときは、これまでどおり備品コードの順。
var ListSort = listsort.NewTable("q.id", "q.code, q.id", map[string]listsort.Column{
	"code":     listsort.Col("q.code"),
	"name":     listsort.Col("q.name"),
	"location": listsort.Col("q.location").BlankLast(),
	// 状態は 使える → 貸出中 → 修理・点検中 → 廃棄済み の順
	"status": listsort.Col("CASE q.status WHEN 'available' THEN 0 WHEN 'lent' THEN 1 WHEN 'repair' THEN 2 ELSE 3 END"),
	// 借りている人（貸していないものは最後）
	"borrower":          listsort.Col(listsort.Either("le.last_name_kana || le.first_name_kana", "le.last_name || le.first_name")).BlankLast(),
	"inspection_due_on": listsort.Col("q.inspection_due_on").BlankLast(),
})

// LoanSort は貸出の記録の一覧の並べ替えに使える項目。指定が無いときは、これまでどおり借りた日の新しい順。
// 同じ日の記録が並んだときは ID で並べ、ページをまたいでも（出力は 1000 件ずつ読む）順番が変わらないようにする。
// 絞り込み（備品・貸出中だけ・自分が借りたもの・期間）は WHERE で先に絞っており、並べ替えでは変わらない。
var LoanSort = listsort.NewTable("l.id", "l.lent_on DESC, l.id DESC", map[string]listsort.Column{
	"equipment": listsort.Col("q.code"),
	// 借りた人はフリガナの順（フリガナが無ければ名前）
	"borrower": listsort.Col(listsort.Either("e.last_name_kana || e.first_name_kana", "e.last_name || e.first_name")),
	"lent_on":  listsort.Col("l.lent_on"),
	// 返す予定の日・返した日（決めていない・まだ返していないものは最後）
	"due_on":      listsort.Col("l.due_on").BlankLast(),
	"returned_on": listsort.Col("l.returned_on").BlankLast(),
})
