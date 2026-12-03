package leave

import "gyomu/app/internal/listsort"

// SortSpec は一覧の並べ替えの指定（ゼロ値は「指定なし（いつもの並び順）」）。
type SortSpec = listsort.Spec

// RequestSort は休暇の申請の一覧の並べ替え（見出しを押して並べ替える）に使える項目。
//
// 式はここに書いたものだけを使う（利用者の入力を SQL に入れない）。指定が無いときは、これまでどおり休む日の新しい順。
// 同じ値が並んだときは ID で並べ、ページをまたいでも順番が変わらないようにする。
// 見てよい範囲（部署・本人）の条件は WHERE で先に絞っており、並べ替えでは変わらない。
var RequestSort = listsort.NewTable("r.id", "r.start_date DESC, r.id DESC", map[string]listsort.Column{
	// 社員はフリガナの順（フリガナが無ければ名前）
	"employee": listsort.Col(listsort.Either("e.last_name_kana || e.first_name_kana", "e.last_name || e.first_name")),
	// 休む日（始まりの日。同じなら終わりの日）
	"start_date": listsort.Col("r.start_date", "r.end_date"),
	// 休暇の種類は、休暇の種類の設定の並び順（同じ並び順なら名前）
	"type": listsort.Col("t.sort_order", "t.name"),
	"days": listsort.Col("r.days_milli"),
	// 状態は 承認待ち → 差戻し → 承認済み → 却下 → 取下げ → 取消 の順
	"status": listsort.Col("CASE r.status WHEN 'pending' THEN 0 WHEN 'returned' THEN 1 WHEN 'approved' THEN 2 " +
		"WHEN 'rejected' THEN 3 WHEN 'withdrawn' THEN 4 ELSE 5 END"),
	"created_at": listsort.Col("r.created_at"),
})
