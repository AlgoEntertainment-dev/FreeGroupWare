package purchase

// 案件の原価につなぐときの決まり（2026-09-25 の持ち主の指示 §4-①。2026-09-26 に直した）。
//
// **「どの案件のために買うか」と「いつ案件の原価に入れるか」は別のこと。**
//
//	買う目的（どの案件のため）は、**在庫品でも記録できる**。手配漏れを見つけるのに要るため。
//	原価に入れる時は、品物の種類で変わる。
//
//	在庫を通さないもの（外注・サービス・直送の材料）
//	    … 仕入を計上したときに、原価の区分（外注費・材料費・経費）で入る
//	在庫の品目を選んだもの
//	    … 仕入では原価に入れない。これまでどおり**案件へ出したとき 1 回だけ**入る
//	      （在庫の評価の決まりに従う）。検収のときは、その案件のぶんを**引当**で取り置く
//
// **三重に計上しない。**発注・仕入・支払のうち、実績原価に入るのは仕入の計上だけ。
// 発注は「予定」として別に出し、支払は（すでに仕入で入っているので）入れない。
//
// 2026-09-26 に直したところ:
//
//	前は「在庫の品目を選んだ行に案件を付けられない」と断っていた。
//	二重計上は防げていたが、**必要な業務上の結び付き（どの案件のために買うか）まで削っていた**。
//	いまは付けられる。二重計上は、案件の原価の集計が在庫品の行を数えないことで防ぐ。

import "gyomu/app/internal/biz"

// 原価の区分（cost_category）。
const (
	CostOutsource = "outsource"
	CostMaterial  = "material"
	CostExpense   = "expense"
)

var costCategories = map[string]string{
	CostOutsource: "外注費", CostMaterial: "材料費", CostExpense: "経費",
}

// projectLine は、案件と原価の区分を持つ明細（発注・仕入で共通に見るための形）。
type projectLine struct {
	itemID       *int64
	projectID    *int64
	costCategory string
	name         string
}

// checkProjectLines は、案件を付けた明細の決まりを確かめる。
//
//   - 在庫の品目を選んだ行にも**案件は付けられる**（どの案件のために買うかの記録）。
//     ただし**原価の区分は持たない**（原価は案件へ出したときに材料費で入るため）。空にする。
//   - 在庫を通さない行に案件を付けたら、原価の区分（外注費・材料費・経費）が要る
//   - 案件を付けていない行の区分は、黙って捨てる（残しても使わないため）
func checkProjectLines(lines []projectLine) error {
	f := map[string]string{}
	for i := range lines {
		l := &lines[i]
		stock := l.itemID != nil && *l.itemID != 0
		if l.projectID == nil || *l.projectID == 0 {
			l.costCategory = ""
			continue
		}
		if stock {
			// 在庫品は、案件へ出したときに材料費へ入る。ここでは区分を持たない
			l.costCategory = ""
			continue
		}
		if _, ok := costCategories[l.costCategory]; !ok {
			f["lines"] = "案件を選んだ行には、原価の区分（外注費・材料費・経費）を選んでください（" + l.name + "）。" +
				"在庫の品目を選んだ行は、区分が要りません（案件へ出したときに材料費へ入ります）。"
		}
	}
	if len(f) > 0 {
		return biz.Invalid(f)
	}
	return nil
}

// ClearOrderProjects は、連携を使わない会社のために案件と区分を落とす。
//
// 画面に選択肢が無くても、口を直に叩かれたときに原価が動かないようにする。
//
// **すでに保存してある発注・仕入の案件は消さない。**ここで落とすのは、
// これから入ってくる入力だけ（「今後の新規連携を止める」と「既存の結びを解除する」は別のこと）。
func ClearOrderProjects(lines []OrderLineInput) {
	for i := range lines {
		lines[i].ProjectID, lines[i].CostCategory = nil, ""
	}
}

// ClearPurchaseProjects は、仕入の側で同じことをする。
func ClearPurchaseProjects(lines []PurchaseLineInput) {
	for i := range lines {
		lines[i].ProjectID, lines[i].CostCategory = nil, ""
	}
}
