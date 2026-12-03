package audit

import "gyomu/app/internal/listsort"

// SortSpec は一覧の並べ替えの指定（ゼロ値は「指定なし（いつもの並び順）」）。
type SortSpec = listsort.Spec

// ListSort は操作履歴の一覧の並べ替え（見出しを押して並べ替える）に使える項目。
//
// 式はここに書いたものだけを使う（利用者の入力を SQL に入れない）。指定が無いときは、これまでどおり新しい順。
// 同じ日時の記録が並んだときは ID で並べ、ページをまたいでも順番が変わらないようにする。
// 絞り込み（操作・利用者・対象・期間・キーワード）は WHERE で先に絞っており、並べ替えでは変わらない。
// 一覧と出力（操作履歴の CSV / Excel）で同じ並び順にする。
var ListSort = listsort.NewTable("id", "occurred_at DESC, id DESC", map[string]listsort.Column{
	"occurred_at": listsort.Col("occurred_at"),
	// 利用者はログイン ID の順（利用者の無い記録は最後）
	"actor": listsort.Col("actor_login_id").BlankLast(),
	// 操作は種類ごとにまとまる順（操作のコードの順）
	"action": listsort.Col("action"),
	// 接続元は同じ接続元がまとまる順（接続元の無い記録は最後）
	"ip": listsort.Col("ip").BlankLast(),
})
