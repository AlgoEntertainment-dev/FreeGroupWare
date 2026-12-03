package approval

import "gyomu/app/internal/listsort"

// SortSpec は一覧の並べ替えの指定（ゼロ値は「指定なし（いつもの並び順）」）。
type SortSpec = listsort.Spec

// ListSort は申請の一覧の並べ替え（見出しを押して並べ替える）に使える項目。
//
// 式はここに書いたものだけを使う（利用者の入力を SQL に入れない）。指定が無いときは、これまでどおり申請日時の新しい順。
// 同じ値が並んだときは ID で並べ、ページをまたいでも順番が変わらないようにする。
// 見られる範囲（本人・部署・自分の承認待ち）の条件は WHERE で先に絞っており、並べ替えでは変わらない。
// 一覧と出力（申請一覧の CSV / Excel）で同じ並び順にする。
var ListSort = listsort.NewTable("ar.id", "ar.requested_at DESC, ar.id DESC", map[string]listsort.Column{
	// 状態は仕事の流れの順（下書き → 申請中 → 差戻し → 承認済み → 却下 → 取下げ）
	"status": listsort.Col("CASE ar.status WHEN 'draft' THEN 0 WHEN 'pending' THEN 1 WHEN 'returned' THEN 2 " +
		"WHEN 'approved' THEN 3 WHEN 'rejected' THEN 4 ELSE 5 END"),
	// 種別は承認の設定の並び順（同じ並び順なら名前）
	"target_type": listsort.Col("COALESCE(att.sort_order, 0)", "COALESCE(att.name, ar.target_type)"),
	"title":       listsort.Col("ar.title").BlankLast(),
	// 申請した人はフリガナの順（社員とひも付いていない人・フリガナの無い人は表示名）
	"requester": listsort.Col(listsort.Either(
		"(SELECT re.last_name_kana || re.first_name_kana FROM employee re WHERE re.id = u.employee_id)",
		"COALESCE(u.display_name, '')")),
	"amount": listsort.Col("ar.amount"),
	// 申請した日時（まだ申請していない下書きは最後）
	"requested_at": listsort.Col("ar.requested_at").BlankLast(),
})
