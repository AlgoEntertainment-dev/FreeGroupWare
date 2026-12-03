package inventory

import "gyomu/app/internal/listsort"

// SortSpec は一覧の並べ替えの指定（ゼロ値は「指定なし（いつもの並び順）」）。
type SortSpec = listsort.Spec

// 品目の手元の数量・引当済みの数量（1000 = 1）。一覧の項目と並べ替えで同じ式を使う。
const (
	onHandExpr    = `COALESCE((SELECT SUM(m.quantity_milli) FROM stock_move m WHERE m.item_id = i.id), 0)`
	allocatedExpr = `COALESCE((SELECT SUM(a.quantity_milli - a.used_milli) FROM stock_allocation a WHERE a.item_id = i.id AND a.status = 'active'), 0)`
)

// ItemSort は品目の一覧の並べ替え（見出しを押して並べ替える）に使える項目。
// 式はここに書いたものだけを使う（利用者の入力を SQL に入れない）。指定が無いときは、これまでどおり品目コードの順。
var ItemSort = listsort.NewTable("i.id", "i.code, i.id", map[string]listsort.Column{
	"code":      listsort.Col("i.code"),
	"name":      listsort.Col("i.name"),
	"location":  listsort.Col("i.location").BlankLast(),
	"on_hand":   listsort.Col(onHandExpr),
	"allocated": listsort.Col(allocatedExpr),
	"available": listsort.Col("(" + onHandExpr + ") - (" + allocatedExpr + ")"),
	"unit_cost": listsort.Col("i.unit_cost"),
	// 在庫金額（手元 × 単価）。1 円未満の丸めの前の値で並べる（並び順は変わらない）
	"stock_value": listsort.Col("(" + onHandExpr + ") * i.unit_cost"),
})

// MoveSort は在庫の増減（入出庫）の記録の一覧の並べ替えに使える項目。指定が無いときは、これまでどおり日付の新しい順。
// 同じ日の記録が並んだときは ID で並べ、ページをまたいでも（出力は 1000 件ずつ読む）順番が変わらないようにする。
// 絞り込み（品目・案件・期間）は WHERE で先に絞っており、並べ替えでは変わらない。一覧と出力で同じ並び順にする。
var MoveSort = listsort.NewTable("m.id", "m.moved_on DESC, m.id DESC", map[string]listsort.Column{
	"moved_on": listsort.Col("m.moved_on"),
	"item":     listsort.Col("i.name", "i.code"),
	// 種類は 入庫 → 出庫 → 案件で使用 → 棚卸の調整 → 取消 の順
	"kind":      listsort.Col("CASE m.kind WHEN 'receive' THEN 0 WHEN 'issue' THEN 1 WHEN 'use' THEN 2 WHEN 'adjust' THEN 3 ELSE 4 END"),
	"quantity":  listsort.Col("m.quantity_milli"),
	"unit_cost": listsort.Col("m.unit_cost"),
	"amount":    listsort.Col("m.amount"),
	// 案件（案件で使っていない記録は最後）
	"project": listsort.Col("p.project_no").BlankLast(),
	// 記録した人（記録した人の分からないものは最後）
	"created_by": listsort.Col("u.display_name").BlankLast(),
})

// AllocationSort は引当の一覧の並べ替えに使える項目。指定が無いときは、これまでどおり引当中のものを先に、新しい順。
var AllocationSort = listsort.NewTable("a.id", "CASE a.status WHEN 'active' THEN 0 ELSE 1 END, a.id DESC", map[string]listsort.Column{
	"item": listsort.Col("i.name", "i.code"),
	// 案件・受注（決めていないものは最後）
	"project":  listsort.Col("p.project_no").BlankLast(),
	"order_no": listsort.Col("o.order_no").BlankLast(),
	"quantity": listsort.Col("a.quantity_milli"),
	"used":     listsort.Col("a.used_milli"),
	// 残り（引当中のものだけ。解除・使い終わりのものは 0。一覧の項目と同じ）
	"remaining": listsort.Col("CASE WHEN a.status = 'active' THEN a.quantity_milli - a.used_milli ELSE 0 END"),
	// 状態は 引当中 → 使い終わり → 解除 の順
	"status": listsort.Col("CASE a.status WHEN 'active' THEN 0 WHEN 'done' THEN 1 ELSE 2 END"),
})

// AdjustmentSort は棚卸の調整の一覧の並べ替えに使える項目。指定が無いときは、これまでどおり新しい順。
var AdjustmentSort = listsort.NewTable("a.id", "a.id DESC", map[string]listsort.Column{
	"counted_on": listsort.Col("a.counted_on"),
	"item":       listsort.Col("i.name", "i.code"),
	"system":     listsort.Col("a.system_milli"),
	"counted":    listsort.Col("a.counted_milli"),
	// 差（数えた数 − 帳簿）
	"diff": listsort.Col("a.counted_milli - a.system_milli"),
	// 申請した人（分からないものは最後）
	"requested_by": listsort.Col("u.display_name").BlankLast(),
	// 状態は 承認待ち → 差戻し → 反映済み → 却下 → 取下げ の順
	"status": listsort.Col("CASE a.status WHEN 'pending' THEN 0 WHEN 'returned' THEN 1 WHEN 'applied' THEN 2 WHEN 'rejected' THEN 3 ELSE 4 END"),
})
