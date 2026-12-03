package cost

import "gyomu/app/internal/listsort"

// SortSpec は一覧の並べ替えの指定（ゼロ値は「指定なし（いつもの並び順）」）。
type SortSpec = listsort.Spec

// WorkLogSort は作業時間の記録の一覧の並べ替え（見出しを押して並べ替える）に使える項目。
//
// 式はここに書いたものだけを使う（利用者の入力を SQL に入れない）。指定が無いときは、これまでどおり作業した日の新しい順。
// 同じ値が並んだときは ID で並べ、分けて読んでも（出力は 2000 件ずつ読む）順番が変わらないようにする。
// 見られる範囲（本人か、権限の範囲の社員 1 人・案件）の条件は WHERE で先に絞っており、並べ替えでは変わらない。
var WorkLogSort = listsort.NewTable("w.id", "w.work_date DESC, w.id DESC", map[string]listsort.Column{
	"work_date": listsort.Col("w.work_date"),
	// 社員はフリガナの順（フリガナが無ければ名前）
	"employee": listsort.Col(listsort.Either("e.last_name_kana || e.first_name_kana", "e.last_name || e.first_name")),
	"project":  listsort.Col("p.project_no"),
	// 工程（工程を選んでいない記録は最後）
	"task":       listsort.Col("t.name").BlankLast(),
	"minutes":    listsort.Col("w.minutes"),
	"created_at": listsort.Col("w.created_at"),
})
