package sales

import (
	"context"
	"strings"
	"time"

	"gyomu/app/internal/printdoc"
	"gyomu/app/internal/store"
	"gyomu/app/internal/timeutil"
)

// 帳票（見積書・納品書・請求書）の元データを作る。
//
// 発行済みの帳票（確定した見積・納品・発行した請求書）は、発行の時点で固定した内容（snapshot.go）だけから作る
// （あとでお客様・会社の情報を変えても、画面・PDF・Excel・再ダウンロードは変わらない）。
// 発行する前の帳票（下書き・承認待ち）は、いまの登録内容から作る。
//
// 金額は保存済みの伝票の値をそのまま使い、ここで計算し直さない。
// 画面・PDF・Excel の金額が必ず一致するようにするため。
// 社内メモ（internal_note）は帳票に載せない。

const reducedRateFooter = "※は軽減税率（8%）対象品目です。"

// QuoteDocument は見積書を作る。
func (s *Service) QuoteDocument(ctx context.Context, id int64) (*printdoc.Document, error) {
	q, err := s.GetQuote(ctx, id)
	if err != nil {
		return nil, err
	}
	if q.Frozen != nil && q.Frozen.Print != nil {
		return q.Frozen.Print.Document, nil
	}
	snap, err := buildSnapshot(ctx, s.db.Read(), DocQuote, id, false)
	if err != nil {
		return nil, err
	}
	return quoteDocument(q, snap, nil), nil
}

// quoteDocument は見積書の元に、見積の状態に合わせた印と注意を付ける。
func quoteDocument(q *Quote, snap *Snapshot, frozen *FrozenDocument) *printdoc.Document {
	d := snap.PrintDocument()
	// 正式な見積書（確定済み）以外には、取り違えないよう印を付ける
	switch {
	case q.OrderID != nil:
	case q.Superseded:
		d.Stamp, d.StampNote = "旧版", "新しい版があります（"+q.NewerQuoteNo+"）"
	case q.Status == QuoteDraft:
		d.Stamp, d.StampNote = "下書き", "確定前の確認用です（正式な見積書ではありません）"
	case q.Status == QuotePending:
		d.Stamp, d.StampNote = "承認待ち", "承認が終わるまで正式な見積書ではありません"
	case q.Status == QuoteLost:
		d.Stamp = "失注"
	case q.Status == QuoteExpired:
		d.Stamp = "期限切れ"
	}
	frozenFooter(d, frozen)
	return d
}

// DeliveryDocument は納品書を作る。
func (s *Service) DeliveryDocument(ctx context.Context, id int64) (*printdoc.Document, error) {
	dl, err := s.GetDelivery(ctx, id)
	if err != nil {
		return nil, err
	}
	if dl.Frozen != nil && dl.Frozen.Print != nil {
		return dl.Frozen.Print.Document, nil
	}
	snap, err := buildSnapshot(ctx, s.db.Read(), DocDelivery, id, false)
	if err != nil {
		return nil, err
	}
	return deliveryDocument(dl, snap, nil), nil
}

func deliveryDocument(dl *Delivery, snap *Snapshot, frozen *FrozenDocument) *printdoc.Document {
	d := snap.PrintDocument()
	if dl.Status == DeliveryCancelled {
		d.Stamp = "取消"
		d.StampNote = strings.TrimSpace("取消日 " + jstDate(dl.CancelledAt) + "　理由: " + dl.CancelReason)
	}
	frozenFooter(d, frozen)
	return d
}

// InvoiceDocument は請求書を作る。
//
// 適格請求書の記載事項（発行者の名称と登録番号・取引年月日・取引内容・税率ごとの対価と
// 消費税額・宛先）をそろえる。発行済みの請求書は、発行の時点で固定した内容から作る。
func (s *Service) InvoiceDocument(ctx context.Context, id int64) (*printdoc.Document, error) {
	inv, err := s.GetInvoice(ctx, id)
	if err != nil {
		return nil, err
	}
	if inv.Frozen != nil && inv.Frozen.Print != nil {
		return inv.Frozen.Print.Document, nil
	}
	snap, err := buildSnapshot(ctx, s.db.Read(), DocInvoice, id, false)
	if err != nil {
		return nil, err
	}
	return invoiceDocument(inv, snap, nil), nil
}

func invoiceDocument(inv *Invoice, snap *Snapshot, frozen *FrozenDocument) *printdoc.Document {
	d := snap.PrintDocument()
	switch {
	case inv.Status == InvoiceDraft:
		d.Stamp, d.StampNote = "下書き", "発行前の確認用です（正式な請求書ではありません）"
	case inv.Status == InvoicePending:
		d.Stamp, d.StampNote = "承認待ち", "発行の承認が終わるまで正式な請求書ではありません"
	case inv.Status == InvoiceCancelled:
		d.Stamp = "取消"
		d.StampNote = strings.TrimSpace("取消日 " + jstDate(inv.CancelledAt) + "　理由: " + inv.CancelReason)
	case inv.IssueCount >= 2:
		d.Stamp = "再発行"
		d.StampNote = "（" + itoa(inv.IssueCount) + "回目の発行）"
	}
	frozenFooter(d, frozen)
	return d
}

// ---------------------------------------------------------------------------
// 補助
// ---------------------------------------------------------------------------

// recipientOf は宛名を決める。
//
//   - 個人のお客様 … 「○○ 様」
//   - 担当者の指定あり … 会社名の下に「部署 役職 氏名 様」（会社名に御中は付けない）
//   - 部署だけ登録 … 会社名の下に「部署 御中」
//   - それ以外 … 「会社名 御中」
func recipientOf(c *Customer, contact string) printdoc.Party {
	p := printdoc.Party{
		Name:       c.Name,
		PostalCode: c.PostalCode,
		Address:    strings.TrimSpace(c.Address1 + " " + c.Address2),
	}
	dept := strings.TrimSpace(c.ContactDepartment)
	switch {
	case c.CustomerType == "individual":
		p.Honorific = "様"
	case contact != "":
		p.Contact = contact
	case dept != "":
		p.Contact = dept + "　御中"
	default:
		p.Honorific = "御中"
	}
	return p
}

// contactLine は先方の担当者を「部署　役職　氏名 様」の形にする。
func contactLine(ctx context.Context, q store.Queryer, contactID *int64) string {
	if contactID == nil || *contactID == 0 {
		return ""
	}
	var name, dept, title string
	if err := q.QueryRowContext(ctx, `SELECT name, department, title FROM customer_contact WHERE id = ?`, *contactID).
		Scan(&name, &dept, &title); err != nil || strings.TrimSpace(name) == "" {
		return ""
	}
	parts := []string{}
	for _, v := range []string{dept, title, name} {
		if v = strings.TrimSpace(v); v != "" {
			parts = append(parts, v)
		}
	}
	return strings.Join(parts, "　") + " 様"
}

type lineSource struct {
	deliveredOn string
	deliveryNo  string
}

// invoiceLineSources は請求明細ごとの納品日・納品番号を返す（取引年月日の記載に使う）。
func invoiceLineSources(ctx context.Context, q store.Queryer, invoiceID int64) map[int64]lineSource {
	out := map[int64]lineSource{}
	rows, err := q.QueryContext(ctx, `
        SELECT il.id, d.delivered_on, d.delivery_no
        FROM invoice_line il
        JOIN delivery_line dl ON dl.id = il.delivery_line_id
        JOIN delivery d ON d.id = dl.delivery_id
        WHERE il.invoice_id = ?`, invoiceID)
	if err != nil {
		return out
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id int64
		var src lineSource
		if rows.Scan(&id, &src.deliveredOn, &src.deliveryNo) == nil {
			out[id] = src
		}
	}
	return out
}

// jstDate は保存用の日時（UTC）を日本時間の「2026/09/10」にする。
func jstDate(ts string) string {
	if ts == "" {
		return ""
	}
	t, err := time.Parse(time.RFC3339, ts)
	if err != nil {
		if len(ts) >= 10 {
			return printdoc.ShortDate(ts[:10])
		}
		return ts
	}
	return t.In(timeutil.JST).Format("2006/01/02")
}

func itoa(n int) string {
	return strings.TrimSpace(strings.Replace(printdoc.Comma(int64(n)), ",", "", -1))
}
