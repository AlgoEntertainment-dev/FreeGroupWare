package search

import (
	"context"
	"database/sql"

	"gyomu/app/internal/modules"
	"gyomu/app/internal/rbac"
	"gyomu/app/internal/sales"
	"gyomu/app/internal/salesscope"
	"gyomu/app/internal/store"
)

// 販売（お客様・見積・受注・納品・請求書・入金）。
// 見る権限は、それぞれの一覧と同じ salesscope（担当部署・担当者・作成者）。削除済みは deleted_at。
// 取消（受注・納品・請求書・入金）は削除ではないので、状態「取消」として探せる。
func init() {
	salesFacets := []string{facetDept, facetStaff, facetDate, facetStatus, facetAmount, facetCreator, facetAttach, facetNumber}
	Register(Kind{
		Name: "customer", Label: "お客様", Table: "customer", Alias: "c", Order: 100,
		Modules: []string{modules.Customer}, Perms: []string{rbac.PermCustomerRead}, SoftDelete: true,
		Visible:  salesVisible(rbac.PermCustomerRead, salesscope.Customer, "c"),
		Build:    buildCustomers,
		Refs:     []Ref{{"employee", refIn("customer", "staff_employee_id")}},
		Statuses: activeOptions,
		Facets:   []string{facetDept, facetStaff, facetStatus, facetCreator, facetAttach, facetNumber},
	})
	Register(Kind{
		Name: "quote", Label: "見積", Table: "quote", Alias: "q", Order: 110,
		Modules: []string{modules.Quote}, Perms: []string{rbac.PermQuoteRead}, SoftDelete: true,
		Visible: salesVisible(rbac.PermQuoteRead, salesscope.Quote, "q"),
		Build:   buildQuotes,
		Refs: []Ref{{"customer", refIn("quote", "customer_id")}, {"employee", refIn("quote", "staff_employee_id")},
			{"customer_contact", refIn("quote", "contact_id")}},
		Statuses: options(sales.QuoteStatusLabel, "draft", "pending", "confirmed", "lost", "expired"),
		Facets:   salesFacets,
	})
	Register(Kind{
		Name: "sales_order", Label: "受注", Table: "sales_order", Alias: "so", Order: 120,
		Modules: []string{modules.Order}, Perms: []string{rbac.PermOrderRead}, SoftDelete: true,
		Visible: salesVisible(rbac.PermOrderRead, salesscope.Order, "so"),
		Build:   buildOrders,
		Refs: []Ref{{"customer", refIn("sales_order", "customer_id")}, {"employee", refIn("sales_order", "staff_employee_id")},
			{"customer_contact", refIn("sales_order", "contact_id")}},
		Statuses: options(sales.OrderStatusLabel, "open", "delivering", "delivered", "closed", "cancelled"),
		Facets:   salesFacets,
	})
	Register(Kind{
		Name: "delivery", Label: "納品", Table: "delivery", Alias: "dv", Order: 130,
		Modules: []string{modules.Delivery}, Perms: []string{rbac.PermDeliveryRead}, SoftDelete: true,
		Visible:  salesVisible(rbac.PermDeliveryRead, salesscope.Delivery, "dv"),
		Build:    buildDeliveries,
		Refs:     []Ref{{"customer", refIn("delivery", "customer_id")}, {"sales_order", refIn("delivery", "order_id")}},
		Statuses: options(sales.DeliveryStatusLabel, "issued", "cancelled"),
		Facets:   []string{facetDept, facetDate, facetStatus, facetAmount, facetCreator, facetAttach, facetNumber},
	})
	Register(Kind{
		Name: "invoice", Label: "請求書", Table: "invoice", Alias: "iv", Order: 140,
		Modules: []string{modules.Invoice}, Perms: []string{rbac.PermInvoiceRead}, SoftDelete: true,
		Visible:  salesVisible(rbac.PermInvoiceRead, salesscope.Invoice, "iv"),
		Build:    buildInvoices,
		Refs:     []Ref{{"customer", refIn("invoice", "customer_id")}},
		Statuses: options(sales.InvoiceStatusLabel, "draft", "pending", "issued", "cancelled"),
		Facets:   []string{facetDept, facetDate, facetStatus, facetAmount, facetCreator, facetAttach, facetNumber},
	})
	Register(Kind{
		Name: "payment", Label: "入金", Table: "payment", Alias: "pm", Order: 150,
		Modules: []string{modules.Invoice}, Perms: []string{rbac.PermPaymentRead}, SoftDelete: true,
		Visible:  salesVisible(rbac.PermPaymentRead, salesscope.Payment, "pm"),
		Build:    buildPayments,
		Refs:     []Ref{{"customer", refIn("payment", "customer_id")}},
		Statuses: options(mapLabel(paymentLabels), "active", "cancelled"),
		Facets:   []string{facetDept, facetDate, facetStatus, facetAmount, facetCreator},
	})
}

var paymentLabels = map[string]string{"active": "有効", "cancelled": "取消"}

// salesVisible は、販売のデータの見る権限の条件（一覧と同じ salesscope）。
func salesVisible(perm string, k salesscope.Kind, alias string) func(env *Env) (Pred, error) {
	return func(env *Env) (Pred, error) {
		a, err := env.sales(perm)
		if err != nil {
			return Pred{}, err
		}
		w, args := a.Clause(k, alias)
		return Pred{Where: w, Args: args}, nil
	}
}

const customerSQL = `SELECT c.id, c.code, c.name, c.name_kana, c.postal_code, c.address1, c.address2, c.phone, c.fax, c.email,
    c.contact_department, c.note, c.is_active, c.staff_employee_id, COALESCE(e.last_name || ' ' || e.first_name, ''),
    c.department_id, COALESCE(dp.name, ''), c.created_by, c.updated_at, c.deleted_at IS NOT NULL
  FROM customer c
  LEFT JOIN employee e ON e.id = c.staff_employee_id
  LEFT JOIN department dp ON dp.id = c.department_id
  WHERE {SEL}`

func buildCustomers(ctx context.Context, q store.Queryer, sel Selector) ([]*Doc, error) {
	docs, err := selectDocs(ctx, q, customerSQL, "c", sel, func(sc scanner) (*Doc, error) {
		d := &Doc{Kind: "customer"}
		var code, name, kana, postal, a1, a2, phone, fax, email, cdept, note string
		var active, deleted bool
		var staff, dept, creator sql.NullInt64
		if err := sc.Scan(&d.ID, &code, &name, &kana, &postal, &a1, &a2, &phone, &fax, &email, &cdept, &note, &active,
			&staff, &d.Staff, &dept, &d.Department, &creator, &d.UpdatedAt, &deleted); err != nil {
			return nil, err
		}
		d.Number, d.Title = code, name
		d.StaffID, d.DeptID, d.CreatorID, d.Deleted = nid(staff), nid(dept), nid(creator), deleted
		d.Status, d.StatusLabel = activeCode(active)
		d.Link = linkf("/customers/%d", d.ID)
		d.add("顧客コード", withDigits(code))
		d.add("お客様の名前", name, kana)
		d.add("住所", withDigits(postal), a1, a2)
		d.add("電話・FAX", withDigits(phone), withDigits(fax))
		d.add("メール", email)
		d.add("先方の部署", cdept)
		d.add("担当者", d.Staff)
		d.add("メモ", note)
		return d, nil
	})
	if err != nil || len(docs) == 0 {
		return docs, err
	}
	ids := docIDs(docs)
	contacts, err := children(ctx, q, `SELECT customer_id, name, name_kana, title, department, phone, mobile, email, note
        FROM customer_contact WHERE customer_id IN (SELECT value FROM json_each(?)) AND deleted_at IS NULL
        ORDER BY customer_id, id`, ids, 8)
	if err != nil {
		return nil, err
	}
	acts, err := children(ctx, q, `SELECT customer_id, summary, detail FROM customer_activity
        WHERE customer_id IN (SELECT value FROM json_each(?)) AND deleted_at IS NULL
        ORDER BY customer_id, occurred_on DESC, id DESC`, ids, 2)
	if err != nil {
		return nil, err
	}
	for _, d := range docs {
		d.add("先方の担当者", joinRows(contacts[d.ID], func(r []string) []string {
			r[4], r[5] = withDigits(r[4]), withDigits(r[5])
			return r
		}))
		d.add("対応履歴", joinRows(acts[d.ID], nil))
	}
	return docs, markAttachments(ctx, q, "customer", docs)
}

// salesDoc は、見積・受注の共通の読み方。
type salesDoc struct {
	no, subject, date, status, note, extra1, extra2, custName, custKana, contact string
	total                                                                        int64
}

const quoteSQL = `SELECT q.id, q.quote_no, q.subject, q.quoted_on, q.status, q.total, q.note, q.internal_note, q.lost_reason,
    c.name, c.name_kana, COALESCE(ct.name, ''), q.staff_employee_id, COALESCE(e.last_name || ' ' || e.first_name, ''),
    q.department_id, COALESCE(dp.name, ''), q.created_by, q.updated_at, q.deleted_at IS NOT NULL
  FROM quote q
  JOIN customer c ON c.id = q.customer_id
  LEFT JOIN customer_contact ct ON ct.id = q.contact_id
  LEFT JOIN employee e ON e.id = q.staff_employee_id
  LEFT JOIN department dp ON dp.id = q.department_id
  WHERE {SEL}`

func buildQuotes(ctx context.Context, q store.Queryer, sel Selector) ([]*Doc, error) {
	docs, err := selectDocs(ctx, q, quoteSQL, "q", sel, func(sc scanner) (*Doc, error) {
		d := &Doc{Kind: "quote"}
		var x salesDoc
		var staff, dept, creator sql.NullInt64
		if err := sc.Scan(&d.ID, &x.no, &x.subject, &x.date, &x.status, &x.total, &x.note, &x.extra1, &x.extra2,
			&x.custName, &x.custKana, &x.contact, &staff, &d.Staff, &dept, &d.Department, &creator, &d.UpdatedAt, &d.Deleted); err != nil {
			return nil, err
		}
		d.Number, d.Title, d.Counterparty, d.Date = x.no, x.subject, x.custName, x.date
		d.Status, d.StatusLabel, d.Amount = x.status, sales.QuoteStatusLabel(x.status), i64p(x.total)
		d.StaffID, d.DeptID, d.CreatorID = nid(staff), nid(dept), nid(creator)
		d.Link = linkf("/quotes/%d", d.ID)
		d.add("見積番号", withDigits(x.no))
		d.add("件名", x.subject)
		d.add("お客様", x.custName, x.custKana, x.contact)
		d.add("担当者", d.Staff)
		d.add("備考", x.note)
		d.add("社内メモ", x.extra1)
		d.add("失注の理由", x.extra2)
		d.add("金額", amountText(x.total))
		return d, nil
	})
	if err != nil || len(docs) == 0 {
		return docs, err
	}
	if err := addLines(ctx, q, docs, `SELECT quote_id, item_name, spec, note FROM quote_line
        WHERE quote_id IN (SELECT value FROM json_each(?)) ORDER BY quote_id, line_no`); err != nil {
		return nil, err
	}
	return docs, markAttachments(ctx, q, "quote", docs)
}

const orderSQL = `SELECT so.id, so.order_no, so.subject, so.ordered_on, so.status, so.total, so.note, so.cancel_reason,
    c.name, c.name_kana, COALESCE(ct.name, ''), so.staff_employee_id, COALESCE(e.last_name || ' ' || e.first_name, ''),
    so.department_id, COALESCE(dp.name, ''), so.created_by, so.updated_at, so.deleted_at IS NOT NULL
  FROM sales_order so
  JOIN customer c ON c.id = so.customer_id
  LEFT JOIN customer_contact ct ON ct.id = so.contact_id
  LEFT JOIN employee e ON e.id = so.staff_employee_id
  LEFT JOIN department dp ON dp.id = so.department_id
  WHERE {SEL}`

func buildOrders(ctx context.Context, q store.Queryer, sel Selector) ([]*Doc, error) {
	docs, err := selectDocs(ctx, q, orderSQL, "so", sel, func(sc scanner) (*Doc, error) {
		d := &Doc{Kind: "sales_order"}
		var x salesDoc
		var staff, dept, creator sql.NullInt64
		if err := sc.Scan(&d.ID, &x.no, &x.subject, &x.date, &x.status, &x.total, &x.note, &x.extra1,
			&x.custName, &x.custKana, &x.contact, &staff, &d.Staff, &dept, &d.Department, &creator, &d.UpdatedAt, &d.Deleted); err != nil {
			return nil, err
		}
		d.Number, d.Title, d.Counterparty, d.Date = x.no, x.subject, x.custName, x.date
		d.Status, d.StatusLabel, d.Amount = x.status, sales.OrderStatusLabel(x.status), i64p(x.total)
		d.StaffID, d.DeptID, d.CreatorID = nid(staff), nid(dept), nid(creator)
		d.Link = linkf("/orders/%d", d.ID)
		d.add("受注番号", withDigits(x.no))
		d.add("件名", x.subject)
		d.add("お客様", x.custName, x.custKana, x.contact)
		d.add("担当者", d.Staff)
		d.add("備考", x.note)
		d.add("取消の理由", x.extra1)
		d.add("金額", amountText(x.total))
		return d, nil
	})
	if err != nil || len(docs) == 0 {
		return docs, err
	}
	if err := addLines(ctx, q, docs, `SELECT order_id, item_name, spec, note FROM order_line
        WHERE order_id IN (SELECT value FROM json_each(?)) ORDER BY order_id, line_no`); err != nil {
		return nil, err
	}
	return docs, markAttachments(ctx, q, "sales_order", docs)
}

const deliverySQL = `SELECT dv.id, dv.delivery_no, dv.delivered_on, dv.status, dv.total, dv.note, dv.cancel_reason,
    c.name, c.name_kana, COALESCE(so.order_no, ''), COALESCE(so.subject, ''),
    dv.department_id, COALESCE(dp.name, ''), dv.created_by, dv.updated_at, dv.deleted_at IS NOT NULL
  FROM delivery dv
  JOIN customer c ON c.id = dv.customer_id
  LEFT JOIN sales_order so ON so.id = dv.order_id
  LEFT JOIN department dp ON dp.id = dv.department_id
  WHERE {SEL}`

func buildDeliveries(ctx context.Context, q store.Queryer, sel Selector) ([]*Doc, error) {
	docs, err := selectDocs(ctx, q, deliverySQL, "dv", sel, func(sc scanner) (*Doc, error) {
		d := &Doc{Kind: "delivery"}
		var no, date, status, note, cancel, cust, kana, orderNo, subject string
		var total int64
		var dept, creator sql.NullInt64
		if err := sc.Scan(&d.ID, &no, &date, &status, &total, &note, &cancel, &cust, &kana, &orderNo, &subject,
			&dept, &d.Department, &creator, &d.UpdatedAt, &d.Deleted); err != nil {
			return nil, err
		}
		d.Number, d.Title, d.Counterparty, d.Date = no, subject, cust, date
		if d.Title == "" {
			d.Title = "納品 " + no
		}
		d.Status, d.StatusLabel, d.Amount = status, sales.DeliveryStatusLabel(status), i64p(total)
		d.DeptID, d.CreatorID = nid(dept), nid(creator)
		d.Link = linkf("/deliveries/%d", d.ID)
		d.add("納品番号", withDigits(no))
		d.add("お客様", cust, kana)
		d.add("受注", withDigits(orderNo), subject)
		d.add("備考", note)
		d.add("取消の理由", cancel)
		d.add("金額", amountText(total))
		return d, nil
	})
	if err != nil || len(docs) == 0 {
		return docs, err
	}
	if err := addLines(ctx, q, docs, `SELECT delivery_id, item_name, spec, note FROM delivery_line
        WHERE delivery_id IN (SELECT value FROM json_each(?)) ORDER BY delivery_id, line_no`); err != nil {
		return nil, err
	}
	return docs, markAttachments(ctx, q, "delivery", docs)
}

const invoiceSQL = `SELECT iv.id, iv.invoice_no, iv.invoiced_on, iv.status, iv.total, iv.note, iv.cancel_reason, c.name, c.name_kana,
    iv.department_id, COALESCE(dp.name, ''), iv.created_by, iv.updated_at, iv.deleted_at IS NOT NULL
  FROM invoice iv
  JOIN customer c ON c.id = iv.customer_id
  LEFT JOIN department dp ON dp.id = iv.department_id
  WHERE {SEL}`

func buildInvoices(ctx context.Context, q store.Queryer, sel Selector) ([]*Doc, error) {
	docs, err := selectDocs(ctx, q, invoiceSQL, "iv", sel, func(sc scanner) (*Doc, error) {
		d := &Doc{Kind: "invoice"}
		var no, date, status, note, cancel, cust, kana string
		var total int64
		var dept, creator sql.NullInt64
		if err := sc.Scan(&d.ID, &no, &date, &status, &total, &note, &cancel, &cust, &kana, &dept, &d.Department, &creator,
			&d.UpdatedAt, &d.Deleted); err != nil {
			return nil, err
		}
		d.Number, d.Title, d.Counterparty, d.Date = no, "請求書 "+no, cust, date
		d.Status, d.StatusLabel, d.Amount = status, sales.InvoiceStatusLabel(status), i64p(total)
		d.DeptID, d.CreatorID = nid(dept), nid(creator)
		d.Link = linkf("/invoices/%d", d.ID)
		d.add("請求番号", withDigits(no))
		d.add("お客様", cust, kana)
		d.add("備考", note)
		d.add("取消の理由", cancel)
		d.add("金額", amountText(total))
		return d, nil
	})
	if err != nil || len(docs) == 0 {
		return docs, err
	}
	if err := addLines(ctx, q, docs, `SELECT invoice_id, item_name, spec, note FROM invoice_line
        WHERE invoice_id IN (SELECT value FROM json_each(?)) ORDER BY invoice_id, line_no`); err != nil {
		return nil, err
	}
	return docs, markAttachments(ctx, q, "invoice", docs)
}

const paymentSQL = `SELECT pm.id, pm.paid_on, pm.amount, pm.method, pm.note, pm.cancel_reason, pm.cancelled_at IS NOT NULL,
    c.name, c.name_kana, pm.department_id, COALESCE(dp.name, ''), pm.created_by, pm.updated_at, pm.deleted_at IS NOT NULL
  FROM payment pm
  JOIN customer c ON c.id = pm.customer_id
  LEFT JOIN department dp ON dp.id = pm.department_id
  WHERE {SEL}`

func buildPayments(ctx context.Context, q store.Queryer, sel Selector) ([]*Doc, error) {
	return selectDocs(ctx, q, paymentSQL, "pm", sel, func(sc scanner) (*Doc, error) {
		d := &Doc{Kind: "payment"}
		var date, method, note, cancel, cust, kana string
		var amount int64
		var cancelled bool
		var dept, creator sql.NullInt64
		if err := sc.Scan(&d.ID, &date, &amount, &method, &note, &cancel, &cancelled, &cust, &kana, &dept, &d.Department,
			&creator, &d.UpdatedAt, &d.Deleted); err != nil {
			return nil, err
		}
		d.Title, d.Counterparty, d.Date, d.Amount = cust+"からの入金", cust, date, i64p(amount)
		d.Status = "active"
		if cancelled {
			d.Status = "cancelled"
		}
		d.StatusLabel = paymentLabels[d.Status]
		d.DeptID, d.CreatorID = nid(dept), nid(creator)
		d.Link = "/payments"
		d.add("お客様", cust, kana)
		d.add("入金の方法", sales.PaymentMethodLabel(method))
		d.add("備考", note)
		d.add("取消の理由", cancel)
		d.add("金額", amountText(amount))
		return d, nil
	})
}

// addLines は、伝票の明細（品名・仕様・備考）を「明細」の項目にする。
func addLines(ctx context.Context, q store.Queryer, docs []*Doc, query string) error {
	lines, err := children(ctx, q, query, docIDs(docs), 3)
	if err != nil {
		return err
	}
	for _, d := range docs {
		d.add("明細", joinRows(lines[d.ID], nil))
	}
	return nil
}
