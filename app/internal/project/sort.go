package project

import "gyomu/app/internal/listsort"

// SortSpec は一覧の並べ替えの指定（ゼロ値は「指定なし（いつもの並び順）」）。
type SortSpec = listsort.Spec

// ListSort は案件の一覧の並べ替え（見出しを押して並べ替える）に使える項目。
// 式はここに書いたものだけを使う（利用者の入力を SQL に入れない）。指定が無いときは、これまでどおり
// 進行中 → 準備中 → 保留 → そのほかの順・納期の近い順。同じ値が並んだときは ID で並べる。
var ListSort = listsort.NewTable("p.id", `CASE p.status WHEN 'active' THEN 0 WHEN 'planning' THEN 1 WHEN 'on_hold' THEN 2 ELSE 3 END,
                 COALESCE(p.due_on, '9999'), p.id DESC`, map[string]listsort.Column{
	"project_no": listsort.Col("p.project_no"),
	"name":       listsort.Col("p.name"),
	"customer":   listsort.Col(listsort.Either("c.name_kana", "c.name")).BlankLast(),
	// 状態は仕事の流れの順（準備中 → 進行中 → 保留 → 完了 → 中止）
	"status": listsort.Col("CASE p.status WHEN 'planning' THEN 0 WHEN 'active' THEN 1 WHEN 'on_hold' THEN 2 WHEN 'done' THEN 3 ELSE 4 END"),
	"due_on": listsort.Col("p.due_on").BlankLast(),
	"progress": listsort.Col(
		"COALESCE((SELECT CAST(AVG(t.progress) AS INTEGER) FROM process_task t WHERE t.project_id = p.id AND t.deleted_at IS NULL), 0)"),
	"revenue": listsort.Col("p.revenue_amount"),
})
