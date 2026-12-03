package claim

import "gyomu/app/internal/listsort"

// SortSpec は一覧の並べ替えの指定（ゼロ値は「指定なし（いつもの並び順）」）。
type SortSpec = listsort.Spec

// ListSort はクレームの一覧の並べ替え（見出しを押して並べ替える）に使える項目。
// 式はここに書いたものだけを使う（利用者の入力を SQL に入れない）。指定が無いときは、これまでどおり
// 対応が終わっていないものが先・受け付けた日の新しい順。同じ値が並んだときは ID で並べる。
var ListSort = listsort.NewTable("c.id", `CASE c.status WHEN 'open' THEN 0 WHEN 'in_progress' THEN 1 WHEN 'resolved' THEN 2 ELSE 3 END,
                 c.received_on DESC, c.id DESC`, map[string]listsort.Column{
	"claim_no": listsort.Col("c.claim_no"),
	"title":    listsort.Col("c.title"),
	// お客様（登録済みのお客様はフリガナ、手入力の名前はそのまま）。お客様の無いものは最後
	"customer": listsort.Col(
		"CASE WHEN c.customer_id IS NOT NULL THEN COALESCE(NULLIF(cu.name_kana, ''), cu.name, c.customer_name) ELSE c.customer_name END").BlankLast(),
	"received_on": listsort.Col("c.received_on"),
	// 重さは 軽微 → 通常 → 重大 の順
	"severity": listsort.Col("CASE c.severity WHEN 'low' THEN 0 WHEN 'medium' THEN 1 WHEN 'high' THEN 2 ELSE 3 END"),
	// 状態は 受付 → 対応中 → 解決 → 完了 の順
	"status":          listsort.Col("CASE c.status WHEN 'open' THEN 0 WHEN 'in_progress' THEN 1 WHEN 'resolved' THEN 2 ELSE 3 END"),
	"assignee":        listsort.Col(listsort.Either("a.last_name_kana || a.first_name_kana", "a.last_name || a.first_name")).BlankLast(),
	"response_due_on": listsort.Col("c.response_due_on").BlankLast(),
})
