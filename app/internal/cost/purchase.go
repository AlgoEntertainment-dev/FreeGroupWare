package cost

// 購買から案件の原価へ（2026-09-25 の持ち主の指示 §4-①）。
//
// **三重に計上しない。**発注・仕入・支払のうち、実績原価に入るのは
// **仕入を計上したときだけ**。
//
//	発注 … まだ「頼んだ」だけ。**予定**として別に出す（原価には入れない）
//	仕入 … 計上した時点で実績原価に入る。取り消せば、その場で消える
//	支払 … すでに仕入で入っているので、原価には入れない
//
// **在庫品は、購入時ではなく案件へ出したときに入れる。**
// 品目を指している行は、ここでは数えない（既存の材料費＝stock_move に任せる）。
// 買ったときと出したときの二重計上を避けるため、どちらか一方に統一する。
// （案件を「付けられない」のではない。付けた案件は手配の目的として残り、検収のときに引当てる。）
//
// **経費精算から起こした仕入も、ここでは数えない。**
// 社員の立て替えは、経費精算の側で案件の原価に入っている（ExpenseClaims）。
// 同じ支出を、経費精算と仕入で二重に数えないため。
//
// **写さずに読む。**cost_entry へ写さないので、
//   - 仕入を取り消せば、原価からもすぐ消える
//   - 仕入返品は、そのままマイナスに効く
//   - やり直しても二重にならない（写しが無いので、増えようがない）

import (
	"context"

	"gyomu/app/internal/store"
)

// PurchaseLine は、案件に結び付いた仕入の 1 行（原価の明細に出す）。
type PurchaseLine struct {
	PurchaseID   int64  `json:"purchase_id"`
	PurchaseNo   string `json:"purchase_no"`
	PurchasedOn  string `json:"purchased_on"`
	SupplierName string `json:"supplier_name"`
	ItemName     string `json:"item_name"`
	Category     string `json:"category"`
	CategoryName string `json:"category_name"`
	// Amount は税抜の金額。**仕入返品はマイナス**
	Amount int64  `json:"amount"`
	Kind   string `json:"kind"`
}

// OrderCommit は、発注したがまだ仕入になっていない金額（**予定**。原価には入れない）。
type OrderCommit struct {
	OrderID   int64  `json:"order_id"`
	OrderNo   string `json:"order_no"`
	OrderedOn string `json:"ordered_on"`
	Supplier  string `json:"supplier_name"`
	ItemName  string `json:"item_name"`
	Category  string `json:"category"`
	// Remaining は、まだ検収していないぶんの金額（頼んだ量 − 検収した量）
	Remaining int64 `json:"remaining"`
}

var costCategoryNames = map[string]string{
	"outsource": "外注費", "material": "材料費", "expense": "経費",
}

// CostCategoryName は原価の区分の表示名。
func CostCategoryName(c string) string {
	if v, ok := costCategoryNames[c]; ok {
		return v
	}
	return "経費"
}

// purchaseLines は、その案件に結び付いた**計上済みの仕入**の行を返す。
//
//   - 在庫の品目を指している行は返さない（案件へ出したときに数えるため）
//   - **経費精算から起こした仕入は返さない**（経費精算の側ですでに数えているため）
//   - 取り消した仕入・作成中の仕入は返さない
//   - 仕入返品はマイナスで返す
func purchaseLines(ctx context.Context, q store.Queryer, projectID int64) ([]PurchaseLine, error) {
	rows, err := q.QueryContext(ctx, `
        SELECT p.id, p.purchase_no, p.purchased_on, sp.name, l.item_name,
               CASE WHEN l.cost_category IN ('outsource','material','expense')
                    THEN l.cost_category ELSE 'expense' END,
               CASE WHEN p.kind = 'return' THEN -l.amount ELSE l.amount END,
               p.kind
          FROM purchase_line l
          JOIN purchase p  ON p.id = l.purchase_id
          JOIN supplier sp ON sp.id = p.supplier_id
         WHERE l.project_id = ? AND p.status = 'confirmed' AND l.item_id IS NULL
           AND p.expense_claim_id IS NULL
         ORDER BY p.purchased_on, p.id, l.line_no`, projectID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []PurchaseLine{}
	for rows.Next() {
		var x PurchaseLine
		if err := rows.Scan(&x.PurchaseID, &x.PurchaseNo, &x.PurchasedOn, &x.SupplierName,
			&x.ItemName, &x.Category, &x.Amount, &x.Kind); err != nil {
			return nil, err
		}
		x.CategoryName = CostCategoryName(x.Category)
		out = append(out, x)
	}
	return out, rows.Err()
}

// orderCommits は、その案件で**発注したが、まだ仕入になっていない**ぶんを返す。
//
// **原価には入れない。**「これから出ていくお金」を見せるためだけのもの。
// 数え方は、頼んだ量のうち、まだ検収していないぶんの金額。
func orderCommits(ctx context.Context, q store.Queryer, projectID int64) ([]OrderCommit, error) {
	rows, err := q.QueryContext(ctx, `
        SELECT o.id, o.order_no, o.ordered_on, sp.name, l.item_name,
               CASE WHEN l.cost_category IN ('outsource','material','expense')
                    THEN l.cost_category ELSE 'expense' END,
               CAST(l.unit_price * (l.quantity_milli - l.accepted_milli) / 1000 AS INTEGER)
          FROM purchase_order_line l
          JOIN purchase_order o ON o.id = l.purchase_order_id
          JOIN supplier sp ON sp.id = o.supplier_id
         WHERE l.project_id = ? AND o.deleted_at IS NULL
           AND o.status IN ('approved','issued')
           AND l.accepted_milli < l.quantity_milli
         ORDER BY o.ordered_on, o.id, l.line_no`, projectID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []OrderCommit{}
	for rows.Next() {
		var x OrderCommit
		if err := rows.Scan(&x.OrderID, &x.OrderNo, &x.OrderedOn, &x.Supplier, &x.ItemName,
			&x.Category, &x.Remaining); err != nil {
			return nil, err
		}
		out = append(out, x)
	}
	return out, rows.Err()
}
