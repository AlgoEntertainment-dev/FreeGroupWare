package server

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"

	"gyomu/app/internal/biz"
	"gyomu/app/internal/outbound"
	"gyomu/app/internal/printdoc"
	"gyomu/app/internal/sales"
	"gyomu/app/internal/store"
)

// outboundDocs は、社外送信へ「発行した時点で固定した帳票」を渡す口。
//
// 帳票は読むだけで、写し（sales_document_snapshot）そのものは変えない。
// 送る PDF は、画面・再ダウンロードと同じ 1 つの入口（Snapshot.PrintDocument）から作るので、
// あとでお客様・会社の情報が変わっても、送ったものと同じ PDF を作り直せる。
type outboundDocs struct {
	db *store.DB
	// brand は PDF の文書情報に入れるアプリ名
	brand string
}

// FrozenDocument は、発行した帳票の PDF と、その写しの SHA-256・番号・お客様を返す。
//
// 発行していない・写しの無い帳票は送れない（送ったあとで中身が変わらないことを示せないため）。
func (d outboundDocs) FrozenDocument(ctx context.Context, docType string, docID int64) (*outbound.Attachment, error) {
	switch docType {
	case sales.DocQuote, sales.DocDelivery, sales.DocInvoice, sales.DocCreditNote:
	default:
		return nil, biz.InvalidField("doc_type", "送れる帳票は、見積書・納品書・請求書・返還請求書です。")
	}
	st, err := sales.LoadSnapshot(ctx, d.db.Read(), docType, docID)
	if err != nil {
		return nil, err
	}
	if st == nil {
		return nil, biz.State("outbound_not_frozen",
			"この帳票は、発行した時点の内容を保存していないため、社外へ送れません。",
			"発行した時点の内容を保存していない古い帳票は、画面から PDF を取り出してお渡しください。"+
				"管理者が「移行時点の情報で固定」したものは、そのあとで送れます。")
	}
	sum, err := sales.SnapshotHash(ctx, d.db.Read(), docType, docID)
	if err != nil {
		return nil, err
	}
	// 取り消した帳票は送らない（取り消したものが取引先へ届かないように）
	cancelled, err := d.cancelled(ctx, docType, docID)
	if err != nil {
		return nil, err
	}
	if cancelled {
		return nil, biz.State("outbound_cancelled",
			"取り消した帳票は、社外へ送れません。",
			"取り消しをお知らせするときは、取り消しの連絡を別に送ってください。")
	}
	snap := st.Snapshot
	doc := snap.PrintDocument()
	doc.Creator = d.brand
	pdf, err := printdoc.RenderPDF(doc)
	if err != nil {
		return nil, fmt.Errorf("帳票の PDF を作れません: %w", err)
	}
	fileSum := sha256.Sum256(pdf)
	return &outbound.Attachment{
		FileName: doc.FileName(".pdf"), Bytes: pdf, SHA256: hex.EncodeToString(fileSum[:]),
		SnapshotSHA256: sum, DocType: docType, DocID: docID, DocNo: snap.Number, Title: snap.Title,
		CustomerID: snap.Recipient.CustomerID, CustomerName: snap.Recipient.Name,
		IssuerName: snap.Issuer.Name, IssuedOn: snap.Date, Total: snap.Total, DueOn: snap.PaymentDueOn,
	}, nil
}

// cancelled は、取り消した帳票かを返す（見積は取り消しの状態を持たない）。
func (d outboundDocs) cancelled(ctx context.Context, docType string, docID int64) (bool, error) {
	table := map[string]string{
		sales.DocDelivery:   "delivery",
		sales.DocInvoice:    "invoice",
		sales.DocCreditNote: "credit_note",
	}[docType]
	if table == "" {
		return false, nil
	}
	var status string
	err := d.db.Read().QueryRowContext(ctx,
		`SELECT CASE WHEN deleted_at IS NULL THEN status ELSE 'cancelled' END FROM `+table+` WHERE id = ?`,
		docID).Scan(&status)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return status == "cancelled", nil
}
