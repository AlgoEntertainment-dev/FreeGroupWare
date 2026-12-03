package bizlink

// クレーム → 返品・返還請求（2026-09-25 の持ち主の指示 §4-⑥）。
//
// 型は「**結ぶ**」＋「**別の画面へ渡す**」。
//
//	クレームの画面から、その顧客の請求書を選んで返還請求書（適格返還請求書）を出せる。
//	出した返還請求書には、どのクレームからかが残り、クレームの画面に並ぶ。
//
// **返還請求書の中身は変えない。**
// 金額・消費税・在庫の戻し・取消の決まりは、これまでどおり返還請求書の側のまま。
// ここでするのは「元をたどれるようにする」ことと「請求書を選びやすくする」ことだけ。
//
// **クレームの側からは金額を持たない。**返還した額はそのつど読む（写しを作らない）ので、
// 返還請求書を取り消せば、クレームの画面からもすぐ消える。

import (
	"context"
	"database/sql"
	"errors"

	"gyomu/app/internal/store"
)

// ClaimCreditNote は、そのクレームから出した返還請求書 1 件。
type ClaimCreditNote struct {
	ID          int64  `json:"id"`
	CreditNo    string `json:"credit_no"`
	InvoiceID   int64  `json:"invoice_id"`
	InvoiceNo   string `json:"invoice_no"`
	Kind        string `json:"kind"`
	KindLabel   string `json:"kind_label"`
	CreditedOn  string `json:"credited_on"`
	Status      string `json:"status"`
	StatusLabel string `json:"status_label"`
	Total       int64  `json:"total"`
	// StockLines は、返品の品物の行数（返品のときだけ 1 以上）
	StockLines int `json:"stock_lines"`
	// StockDone は、その品物の扱いを決めた行数（在庫へ戻した・使えないので捨てた など）
	StockDone int `json:"stock_done"`
	// StockPending は、まだ品物の扱いを決めていない行数（**やり残しが見えるように**）
	StockPending int `json:"stock_pending"`
}

// ClaimInvoice は、返還請求書を出せる請求書の候補。
type ClaimInvoice struct {
	ID        int64  `json:"id"`
	InvoiceNo string `json:"invoice_no"`
	IssuedOn  string `json:"issued_on"`
	Total     int64  `json:"total"`
	// Credited は、この請求書にもう出した返還の合計（税込。取消したものは数えない）
	Credited int64 `json:"credited"`
}

// ClaimCreditView は、クレームの画面に出す返品・返還請求のまとめ。
type ClaimCreditView struct {
	// Available が false のときは、画面に欄を出さない
	Available bool `json:"available"`
	// CustomerID はクレームの顧客（顧客の付いていないクレームでは 0）
	CustomerID   int64             `json:"customer_id"`
	CustomerName string            `json:"customer_name"`
	CreditNotes  []ClaimCreditNote `json:"credit_notes"`
	Invoices     []ClaimInvoice    `json:"invoices"`
	// Returned は、このクレームで返した合計（税込。取り消したものは数えない）
	Returned int64 `json:"returned"`
}

var creditKind = map[string]string{
	"return": "返品", "discount": "値引き", "rebate": "割戻し", "other": "その他",
}
var creditStatus = map[string]string{"issued": "発行済み", "cancelled": "取消"}

// ClaimCredits は、そのクレームの返品・返還請求のまとめを返す。
//
// 顧客の付いていないクレームでは、請求書の候補を出さない（だれに返すか決まらないため）。
func (s *Service) ClaimCredits(ctx context.Context, claimID int64) (*ClaimCreditView, error) {
	q := s.db.Read()
	v := ClaimCreditView{Available: true, CreditNotes: []ClaimCreditNote{}, Invoices: []ClaimInvoice{}}

	var customerID sql.NullInt64
	switch err := q.QueryRowContext(ctx, `
        SELECT c.customer_id, COALESCE(cu.name, c.customer_name)
          FROM claim c LEFT JOIN customer cu ON cu.id = c.customer_id
         WHERE c.id = ? AND c.deleted_at IS NULL`, claimID).Scan(&customerID, &v.CustomerName); {
	case errors.Is(err, sql.ErrNoRows):
		return nil, store.ErrNotFound
	case err != nil:
		return nil, err
	}
	if customerID.Valid {
		v.CustomerID = customerID.Int64
	}

	// 返品の品物をどうしたか（在庫へ戻したか）も数える。
	// **返還請求書を出しただけでは在庫は動かない**ので、やり残しが見えるようにする。
	rows, err := q.QueryContext(ctx, `
        SELECT cn.id, cn.credit_no, cn.invoice_id, COALESCE(i.invoice_no, ''), cn.kind,
               cn.credited_on, cn.status, cn.total,
               COALESCE((SELECT COUNT(*) FROM credit_note_line cl
                          WHERE cl.credit_note_id = cn.id
                            AND EXISTS (SELECT 1 FROM invoice_line il
                                         WHERE il.id = cl.invoice_line_id)), 0),
               COALESCE((SELECT COUNT(*) FROM credit_note_stock cs
                          WHERE cs.credit_note_id = cn.id), 0)
          FROM credit_note cn LEFT JOIN invoice i ON i.id = cn.invoice_id
         WHERE cn.claim_id = ? AND cn.deleted_at IS NULL
         ORDER BY cn.credited_on DESC, cn.id DESC`, claimID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var c ClaimCreditNote
		if err := rows.Scan(&c.ID, &c.CreditNo, &c.InvoiceID, &c.InvoiceNo, &c.Kind,
			&c.CreditedOn, &c.Status, &c.Total, &c.StockLines, &c.StockDone); err != nil {
			return nil, err
		}
		c.KindLabel, c.StatusLabel = creditKind[c.Kind], creditStatus[c.Status]
		// 返品で、まだ品物の扱いを決めていない行があるか（値引き・割戻しには品物が無い）
		if c.Kind == "return" && c.Status != "cancelled" {
			if c.StockPending = c.StockLines - c.StockDone; c.StockPending < 0 {
				c.StockPending = 0
			}
		}
		if c.Status != "cancelled" {
			v.Returned += c.Total
		}
		v.CreditNotes = append(v.CreditNotes, c)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if v.CustomerID == 0 {
		return &v, nil
	}

	// 返還請求書を出せる請求書の候補（発行済みで、取り消していないもの）
	irows, err := q.QueryContext(ctx, `
        SELECT i.id, i.invoice_no, i.invoiced_on, i.total,
               COALESCE((SELECT SUM(cn.total) FROM credit_note cn
                          WHERE cn.invoice_id = i.id AND cn.status = 'issued' AND cn.deleted_at IS NULL), 0)
          FROM invoice i
         WHERE i.customer_id = ? AND i.deleted_at IS NULL AND i.status = 'issued'
         ORDER BY i.invoiced_on DESC, i.id DESC
         LIMIT 50`, v.CustomerID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = irows.Close() }()
	for irows.Next() {
		var i ClaimInvoice
		if err := irows.Scan(&i.ID, &i.InvoiceNo, &i.IssuedOn, &i.Total, &i.Credited); err != nil {
			return nil, err
		}
		v.Invoices = append(v.Invoices, i)
	}
	return &v, irows.Err()
}
