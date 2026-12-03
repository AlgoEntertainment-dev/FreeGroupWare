package sales

import "gyomu/app/internal/listsort"

// ---------------------------------------------------------------------------
// 一覧の並べ替え（見出しを押して並べ替える）
//
// 並べ替えに使える項目と、その SQL の式の許可リスト。式はここに書いたものだけを使い、
// 利用者の入力（sort・order）は鍵としてだけ使う。指定が無いときは、これまでどおりの並び順。
// 同じ値が並んだときは ID で並べ、ページをまたいでも順番が変わらないようにする。
// 見られる範囲（担当部署）の条件は WHERE で先に絞っており、並べ替えでは変わらない。
// ---------------------------------------------------------------------------

// SortSpec は一覧の並べ替えの指定（ゼロ値は「指定なし（いつもの並び順）」）。
type SortSpec = listsort.Spec

// personSort は、社員（担当者）をフリガナで並べる式（フリガナが無ければ名前）。alias はリテラルで渡す。
func personSort(alias string) string {
	return listsort.Either(alias+".last_name_kana || "+alias+".first_name_kana", alias+".last_name || "+alias+".first_name")
}

// customerNameSort は、お客様をフリガナで並べる式（フリガナが無ければ名前）。
var customerNameSort = listsort.Either("c.name_kana", "c.name")

// departmentSort は、担当部署を部署の並び順で並べる（全社共通（担当部署なし）は最後）。
var departmentSort = listsort.Col("dp.sort_order", "dp.name").BlankLast()

// CustomerSort はお客様の一覧の並べ替え。
var CustomerSort = listsort.NewTable("c.id", "c.name_kana, c.code", map[string]listsort.Column{
	"code":        listsort.Col("c.code"),
	"name":        listsort.Col(customerNameSort),
	"staff":       listsort.Col(personSort("e")).BlankLast(),
	"department":  departmentSort,
	"open_orders": listsort.Col("open_orders"),
	"unpaid":      listsort.Col("unpaid"),
})

// QuoteSort は見積の一覧の並べ替え。
var QuoteSort = listsort.NewTable("q.id", "q.quoted_on DESC, q.id DESC", map[string]listsort.Column{
	"quote_no":   listsort.Col("q.quote_no"),
	"quoted_on":  listsort.Col("q.quoted_on"),
	"customer":   listsort.Col(customerNameSort),
	"subject":    listsort.Col("q.subject").BlankLast(),
	"total":      listsort.Col("q.total"),
	"staff":      listsort.Col(personSort("e")).BlankLast(),
	"department": departmentSort,
})

// OrderSort は受注の一覧の並べ替え。
var OrderSort = listsort.NewTable("so.id", "so.ordered_on DESC, so.id DESC", map[string]listsort.Column{
	"order_no":   listsort.Col("so.order_no"),
	"ordered_on": listsort.Col("so.ordered_on"),
	"customer":   listsort.Col(customerNameSort),
	"subject":    listsort.Col("so.subject").BlankLast(),
	"total":      listsort.Col("so.total"),
	"due_on":     listsort.Col("so.due_on").BlankLast(),
	"department": departmentSort,
})

// DeliverySort は納品の一覧の並べ替え。
var DeliverySort = listsort.NewTable("d.id", "d.delivered_on DESC, d.id DESC", map[string]listsort.Column{
	"delivery_no":  listsort.Col("d.delivery_no"),
	"delivered_on": listsort.Col("d.delivered_on"),
	"customer":     listsort.Col(customerNameSort),
	"order_no":     listsort.Col("so.order_no").BlankLast(),
	"subject":      listsort.Col("so.subject").BlankLast(),
	"total":        listsort.Col("d.total"),
	"department":   departmentSort,
})

// InvoiceSort は請求書の一覧の並べ替え。
var InvoiceSort = listsort.NewTable("i.id", "i.invoiced_on DESC, i.id DESC", map[string]listsort.Column{
	"invoice_no":     listsort.Col("i.invoice_no"),
	"invoiced_on":    listsort.Col("i.invoiced_on"),
	"customer":       listsort.Col(customerNameSort),
	"total":          listsort.Col("i.total"),
	"paid":           listsort.Col("i.paid_amount"),
	"outstanding":    listsort.Col("i.total - i.paid_amount - i.credited_amount"),
	"payment_due_on": listsort.Col("i.payment_due_on").BlankLast(),
	"department":     departmentSort,
})

// PaymentSort は入金の一覧の並べ替え。
var PaymentSort = listsort.NewTable("p.id", "p.paid_on DESC, p.id DESC", map[string]listsort.Column{
	"paid_on":  listsort.Col("p.paid_on"),
	"customer": listsort.Col(customerNameSort),
	"amount":   listsort.Col("p.amount"),
	"unallocated": listsort.Col(
		"p.amount - (SELECT COALESCE(SUM(sa.amount), 0) FROM payment_allocation sa WHERE sa.payment_id = p.id)"),
	"department": departmentSort,
})
