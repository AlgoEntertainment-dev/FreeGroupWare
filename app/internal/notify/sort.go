package notify

import "gyomu/app/internal/listsort"

// SortSpec は一覧の並べ替えの指定（ゼロ値は「指定なし（いつもの並び順）」）。
type SortSpec = listsort.Spec

// ListSort はお知らせの一覧の並べ替え（見出しを押して並べ替える）に使える項目。
//
// 式はここに書いたものだけを使う（利用者の入力を SQL に入れない）。指定が無いときは、これまでどおり新しい順。
// 同じ日時のお知らせが並んだときは ID で並べ、ページをまたいでも順番が変わらないようにする。
// 宛先（本人あてのものだけ）・未読だけの条件は WHERE で先に絞っており、並べ替えでは変わらない。
var ListSort = listsort.NewTable("n.id", "n.created_at DESC, n.id DESC", map[string]listsort.Column{
	"created_at": listsort.Col("n.created_at"),
	"title":      listsort.Col("n.title"),
	// 重要度は 重要 → 注意 → お知らせ の順
	"severity": listsort.Col("CASE n.severity WHEN 'critical' THEN 0 WHEN 'warn' THEN 1 ELSE 2 END"),
	// 未読・既読は 未読 → 既読 の順
	"read": listsort.Col("CASE WHEN nr.read_at IS NULL THEN 0 ELSE 1 END"),
})
