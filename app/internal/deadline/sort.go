package deadline

import "gyomu/app/internal/listsort"

// SortSpec は一覧の並べ替えの指定（ゼロ値は「指定なし（いつもの並び順）」）。
type SortSpec = listsort.Spec

// listSortColumns は期限の一覧の並べ替え（見出しを押して並べ替える）に使える項目。
// まだ済んでいない期限・完了したもの・すべてで同じ項目を使う（いつもの並び順だけが違う）。
//
// 式はここに書いたものだけを使う（利用者の入力を SQL に入れない）。同じ値が並んだときは ID で並べ、
// ページをまたいでも順番が変わらないようにする。見られる連携元・連携元ごとの範囲・状態・担当の条件は
// WHERE で先に絞っており、並べ替えでは変わらない。一覧と出力（期限の一覧の CSV / Excel）で同じ並び順にする。
var listSortColumns = map[string]listsort.Column{
	"due_on": listsort.Col("i.due_on"),
	// 種類は「知らせ方の設定」の並び順（同じ並び順なら連携元のコード）
	"source": listsort.Col("COALESCE((SELECT dr.sort_order FROM deadline_rule dr WHERE dr.source = i.source), 0)", "i.source"),
	"title":  listsort.Col("i.title"),
	// 担当はフリガナの順（担当の無いものは最後）
	"assignee": listsort.Col(listsort.Either("e.last_name_kana || e.first_name_kana", "e.last_name || e.first_name")).BlankLast(),
	// 状態は 未対応 → 延期中 → 完了 の順
	"status": listsort.Col("CASE i.status WHEN 'open' THEN 0 WHEN 'snoozed' THEN 1 ELSE 2 END"),
	// 完了した日時（まだ済んでいないものは最後）
	"completed_at": listsort.Col("i.completed_at").BlankLast(),
}

// ListSort は期限の一覧（まだ済んでいないもの・すべて）の並べ替え。指定が無いときは、これまでどおり期限の近い順。
// 並べ替えの指定（sort・order）の確かめにも使う（完了したものの一覧と項目は同じ）。
var ListSort = listsort.NewTable("i.id", "i.due_on, i.id", listSortColumns)

// doneListSort は完了したものの一覧の並べ替え。指定が無いときは、これまでどおり完了した日時の新しい順。
var doneListSort = listsort.NewTable("i.id", "COALESCE(i.completed_at, '') DESC, i.id DESC", listSortColumns)
