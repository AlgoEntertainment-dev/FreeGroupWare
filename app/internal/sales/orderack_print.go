package sales

// 受注書・注文請書の帳票（発行した時点で固定する内容）。
//
// 載せるもの
//   - 発行者（自社）・宛先（お客様・先方の担当者）・受注書番号・発行日・第何版か
//   - 受注番号・受注日・件名・納期（受注の納期、または書き添えた条件）・お支払い条件
//   - 明細（受注の明細をそのまま）と、税率ごとの合計・消費税・合計（税込）
//   - お客様の注文書の番号・日付（注文請書のとき）と、差し替えた前の版の番号

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"gyomu/app/internal/printdoc"
	"gyomu/app/internal/store"
)

func buildOrderAckSnapshot(ctx context.Context, q store.Queryer, id int64) (*Snapshot, error) {
	var (
		no, kind, issuedOn, subject, poNo, poOn, deliveryTerms, paymentTerms, note string
		orderNo, orderedOn, dueOn, staff, quoteNo, quotedOn, prevNo                string
		revision                                                                   int
		orderID, customerID                                                        int64
		contactID, quoteID                                                         *int64
		t                                                                          Totals
	)
	err := q.QueryRowContext(ctx, `
        SELECT a.ack_no, a.kind, a.revision, a.issued_on, a.subject, a.customer_po_no, a.customer_po_on,
               a.delivery_terms, a.payment_terms, a.note, a.subtotal, a.discount, a.tax_total, a.total,
               a.order_id, a.customer_id, so.order_no, so.ordered_on, COALESCE(so.due_on, ''), so.contact_id,
               COALESCE(e.last_name || ' ' || e.first_name, ''), so.source_quote_id,
               COALESCE(qt.quote_no, ''), COALESCE(qt.quoted_on, ''), COALESCE(prev.ack_no, '')
        FROM order_ack a
        JOIN sales_order so ON so.id = a.order_id
        LEFT JOIN employee e ON e.id = so.staff_employee_id
        LEFT JOIN quote qt ON qt.id = so.source_quote_id
        LEFT JOIN order_ack prev ON prev.id = a.supersedes_id
        WHERE a.id = ? AND a.deleted_at IS NULL`, id).
		Scan(&no, &kind, &revision, &issuedOn, &subject, &poNo, &poOn, &deliveryTerms, &paymentTerms, &note,
			&t.Subtotal, &t.Discount, &t.TaxTotal, &t.Total, &orderID, &customerID, &orderNo, &orderedOn, &dueOn,
			&contactID, &staff, &quoteID, &quoteNo, &quotedOn, &prevNo)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, store.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	lines, err := LoadOrderLines(ctx, q, orderID)
	if err != nil {
		return nil, err
	}
	if t.Rows, err = LoadTaxSummary(ctx, q, "order", orderID); err != nil {
		return nil, err
	}
	comp := LoadCompany(ctx, q)
	recipient, err := snapshotRecipient(ctx, q, customerID, contactID)
	if err != nil {
		return nil, err
	}
	lead := "下記のとおり、ご注文を承りました。"
	if kind == AckAcceptance {
		lead = "下記のとおり、ご注文をお請けいたします。"
	}
	snap := &Snapshot{
		DocType: DocOrderAck, DocID: id, Title: AckKindLabel(kind), Number: no, Date: issuedOn,
		Subject: subject, Lead: lead, TotalLabel: "御請負金額（税込）",
		Recipient: recipient, Issuer: snapshotIssuer(comp, staff), Notes: note,
		AckKind: kind, Revision: revision, SupersedesNo: prevNo,
		CustomerPONo: poNo, CustomerPOOn: poOn,
		DeliveryTerms: strings.TrimSpace(deliveryTerms), PaymentTerms: strings.TrimSpace(paymentTerms),
	}
	if kind == AckConfirmation {
		snap.TotalLabel = "ご注文金額（税込）"
	}
	if snap.DeliveryTerms == "" && dueOn != "" {
		snap.DeliveryTerms = printdoc.JapaneseDate(dueOn)
	}
	snap.Related = append(snap.Related, SnapshotRef{Type: RefOrder, ID: orderID, No: orderNo, Date: orderedOn})
	if quoteID != nil && quoteNo != "" {
		snap.Related = append(snap.Related, SnapshotRef{Type: RefQuote, ID: *quoteID, No: quoteNo, Date: quotedOn})
	}
	fillAmounts(snap, lines, nil, t, comp.Rounding)
	return snap, nil
}

func orderAckFields(s *Snapshot) []printdoc.Field {
	label := "受注書番号"
	if s.AckKind == AckAcceptance {
		label = "注文請書番号"
	}
	f := []printdoc.Field{{Label: label, Value: s.Number}, {Label: "発行日", Value: printdoc.JapaneseDate(s.Date)}}
	if s.Revision > 1 {
		f = append(f, printdoc.Field{Label: "版", Value: "第" + itoa(s.Revision) + "版"})
	}
	if nos := s.relatedNos(RefOrder); len(nos) > 0 {
		f = append(f, printdoc.Field{Label: "受注番号", Value: nos[0]})
	}
	if s.CustomerPONo != "" {
		f = append(f, printdoc.Field{Label: "御注文書番号", Value: s.CustomerPONo})
	}
	return f
}

func orderAckExtra(s *Snapshot) []printdoc.Field {
	var out []printdoc.Field
	if s.DeliveryTerms != "" {
		out = append(out, printdoc.Field{Label: "納期", Value: s.DeliveryTerms})
	}
	if s.PaymentTerms != "" {
		out = append(out, printdoc.Field{Label: "お支払い条件", Value: s.PaymentTerms})
	}
	if s.CustomerPOOn != "" {
		out = append(out, printdoc.Field{Label: "御注文日", Value: printdoc.JapaneseDate(s.CustomerPOOn)})
	}
	if nos := s.relatedNos(RefQuote); len(nos) > 0 {
		out = append(out, printdoc.Field{Label: "御見積番号", Value: strings.Join(nos, "、")})
	}
	if s.SupersedesNo != "" {
		out = append(out, printdoc.Field{Label: "差し替え",
			Value: "この" + AckKindLabel(s.AckKind) + "は、" + s.SupersedesNo + "（第" + itoa(s.Revision-1) + "版）に代わるものです。"})
	}
	return out
}
