package sales

// 領収書。
//
//   - 代金を受け取った記録（入金）1 件につき 1 通を出す。分割で入金があるときは、その回ごとに出す
//   - 金額は、その入金の額（税込）そのもの。画面から書き換えられない（受け取った額と食い違わないため）
//   - 但し書き（「〜代として」）・宛名を書ける。発行の時点で内容を固定する（sales_document_snapshot）
//   - 同じ入金に 2 通目を出そうとしたときは、はっきり断る（二重発行の歯止め。DB の一意索引でも守る）。
//     出し直すときは、いまの領収書を取り消してから、作り直す（元の領収書との関連を残す）
//   - 領収書は「代金を受け取った証明」で、適格請求書（インボイス）ではない。仕入税額控除の書類としては、
//     別に渡す請求書を使ってもらう（帳票の下にその旨を入れる。適格簡易請求書は、まだ作れない）

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"gyomu/app/internal/audit"
	"gyomu/app/internal/numbering"
	"gyomu/app/internal/printdoc"
	"gyomu/app/internal/store"
	"gyomu/app/internal/timeutil"
)

// 領収書の状態（receipt.status）。
const (
	ReceiptIssued    = "issued"
	ReceiptCancelled = "cancelled"
)

// CodeReceiptExists は、同じ入金にもう 1 通の領収書を出そうとしたこと。
const CodeReceiptExists = "receipt_already_issued"

// ReceiptStampFrom は、紙で渡す領収書に収入印紙が要ることのある金額（記載金額がこの額以上。印紙税法 別表第一 第17号文書。
// 5 万円未満は非課税）。電子で渡す（PDF のまま渡す）ときは、文書の作成に当たらないとされている。
const ReceiptStampFrom = 50000

// ReceiptStampNotice は、印紙についての注意（このアプリは印紙税の額を判断しない）。
const ReceiptStampNotice = "紙に印刷してお渡しする領収書は、記載金額が 5 万円以上のとき収入印紙が必要です" +
	"（印紙税法 別表第一 第17号文書。5 万円未満は非課税）。PDF のまま電子で渡す場合は、印紙は不要とされています。" +
	"金額や貼る額は国税庁の「印紙税額の一覧表」でお確かめください。このアプリは印紙税の額を判断しません。"

// ReceiptNotInvoiceNotice は、領収書がインボイス（適格請求書）ではないことの断り書き。
const ReceiptNotInvoiceNotice = "※この領収書は、代金を受け取ったことの証明です。消費税の仕入税額控除にお使いの書類は、" +
	"別にお渡しする請求書（適格請求書）をご覧ください。"

// ReceiptStatusLabel は領収書の状態の表示名。
func ReceiptStatusLabel(status string) string {
	switch status {
	case ReceiptIssued:
		return "発行済み"
	case ReceiptCancelled:
		return "取消"
	}
	return status
}

// ReceiptAllocation は、この入金を充当した請求書（領収書の内訳に出す）。
type ReceiptAllocation struct {
	InvoiceID int64  `json:"invoice_id"`
	InvoiceNo string `json:"invoice_no"`
	Amount    int64  `json:"amount"`
}

// Receipt は領収書。
type Receipt struct {
	ID             int64  `json:"id"`
	ReceiptNo      string `json:"receipt_no"`
	PaymentID      int64  `json:"payment_id"`
	CustomerID     int64  `json:"customer_id"`
	CustomerName   string `json:"customer_name"`
	DepartmentID   *int64 `json:"department_id"`
	DepartmentName string `json:"department_name"`
	AddressedTo    string `json:"addressed_to"`
	Purpose        string `json:"purpose"`
	IssuedOn       string `json:"issued_on"`
	PaidOn         string `json:"paid_on"`
	Method         string `json:"method"`
	MethodLabel    string `json:"method_label"`
	Amount         int64  `json:"amount"`
	Status         string `json:"status"`
	StatusLabel    string `json:"status_label"`
	// ReissueOfID・ReissueOfNo は、取り消した領収書を作り直したときの元の領収書
	ReissueOfID *int64 `json:"reissue_of_id"`
	ReissueOfNo string `json:"reissue_of_no"`
	Note        string `json:"note"`
	IssuedAt    string `json:"issued_at"`
	CancelledAt string `json:"cancelled_at"`
	// CancelReason は取り消した理由
	CancelReason string `json:"cancel_reason"`
	CreatedAt    string `json:"created_at"`
	Version      int    `json:"version"`
	// StampNotice は、紙で渡すときの収入印紙の注意（金額が 5 万円以上のときだけ）
	StampNotice string              `json:"stamp_notice,omitempty"`
	Allocations []ReceiptAllocation `json:"allocations"`
	Frozen      *FrozenDocument     `json:"frozen"`
	Actions     []Action            `json:"actions"`
}

// ReceiptSummary は、入金の一覧・画面に並べる領収書。
type ReceiptSummary struct {
	ID          int64  `json:"id"`
	ReceiptNo   string `json:"receipt_no"`
	PaymentID   int64  `json:"payment_id"`
	IssuedOn    string `json:"issued_on"`
	Amount      int64  `json:"amount"`
	Status      string `json:"status"`
	StatusLabel string `json:"status_label"`
}

// ReceiptInput は領収書の発行の入力。
type ReceiptInput struct {
	RequestKey  string
	PaymentID   int64
	IssuedOn    string
	AddressedTo string
	Purpose     string
	Note        string
}

// ---------------------------------------------------------------------------
// 発行・取消
// ---------------------------------------------------------------------------

// IssueReceipt は、入金に対する領収書を発行する（発行の時点で内容を固定する）。
//
// 同じ入金に、取り消していない領収書があるときは断る（二重発行の歯止め）。
func (s *Service) IssueReceipt(ctx context.Context, in ReceiptInput, actor Actor) (id int64, replay bool, err error) {
	errs := map[string]string{}
	if in.IssuedOn == "" {
		in.IssuedOn = today()
	}
	if !isDate(in.IssuedOn) {
		errs["issued_on"] = "発行日を入力してください。"
	}
	if len([]rune(in.AddressedTo)) > 100 {
		errs["addressed_to"] = "宛名は 100 文字までにしてください。"
	}
	if len([]rune(in.Purpose)) > 200 {
		errs["purpose"] = "但し書きは 200 文字までにしてください。"
	}
	if len(errs) > 0 {
		return 0, false, invalid(errs)
	}

	err = s.db.Tx(ctx, func(tx *sql.Tx) error {
		if existing, ok, err := lookupRequestKey(ctx, tx, in.RequestKey, "receipt", actor.UserID); err != nil {
			return err
		} else if ok {
			id, replay = existing, true
			return nil
		}
		var (
			paidOn, method, cancelledAt string
			customerID, amount          int64
			dept                        sql.NullInt64
		)
		err := tx.QueryRowContext(ctx, `SELECT customer_id, department_id, paid_on, amount, method, COALESCE(cancelled_at, '')
            FROM payment WHERE id = ? AND deleted_at IS NULL`, in.PaymentID).
			Scan(&customerID, &dept, &paidOn, &amount, &method, &cancelledAt)
		if errors.Is(err, sql.ErrNoRows) {
			return store.ErrNotFound
		}
		if err != nil {
			return err
		}
		if cancelledAt != "" {
			return stateError(CodeInvalidState, "取り消した入金には、領収書を発行できません。",
				"入金の記録を確かめてください。")
		}
		if amount <= 0 {
			return stateError(CodeInvalidState, "入金の額が 0 円のため、領収書を発行できません。", "")
		}
		if in.IssuedOn < paidOn {
			return invalid(map[string]string{"issued_on": "発行日は、入金日（" + formatDateJP(paidOn) + "）より前にできません。"})
		}
		// 二重発行の歯止め（DB の一意索引でも守る）
		var existingNo string
		_ = tx.QueryRowContext(ctx, `SELECT receipt_no FROM receipt WHERE payment_id = ? AND status = 'issued'
            AND deleted_at IS NULL LIMIT 1`, in.PaymentID).Scan(&existingNo)
		if existingNo != "" {
			return stateError(CodeReceiptExists,
				"この入金には、すでに領収書 "+existingNo+" を発行しています。同じ入金に 2 通目は出せません。",
				"再発行するときは、いまの領収書を取り消してから、もう一度発行してください（取り消した記録は残ります）。")
		}
		// 取り消した領収書があれば、作り直しとして関連を残す
		var prevID sql.NullInt64
		var prevNo string
		_ = tx.QueryRowContext(ctx, `SELECT id, receipt_no FROM receipt WHERE payment_id = ? AND status = 'cancelled'
            AND deleted_at IS NULL ORDER BY id DESC LIMIT 1`, in.PaymentID).Scan(&prevID, &prevNo)

		comp := LoadCompany(ctx, tx)
		on, _ := parseDocDate(in.IssuedOn)
		no, err := numbering.NextWithRetry(ctx, tx, numbering.CodeReceipt, on, comp.FiscalStart)
		if err != nil {
			return err
		}
		purpose := strings.TrimSpace(in.Purpose)
		if purpose == "" {
			purpose = defaultReceiptPurpose(ctx, tx, in.PaymentID)
		}
		now := timeutil.NowString()
		res, err := tx.ExecContext(ctx, `
            INSERT INTO receipt
                (receipt_no, payment_id, customer_id, department_id, addressed_to, purpose, issued_on, amount,
                 status, reissue_of_id, note, issued_at, created_at, created_by, updated_at, updated_by)
            VALUES (?, ?, ?, ?, ?, ?, ?, ?, 'issued', ?, ?, ?, ?, ?, ?, ?)`,
			no, in.PaymentID, customerID, dept, strings.TrimSpace(in.AddressedTo), purpose, in.IssuedOn, amount,
			nullableID(prevID), strings.TrimSpace(in.Note), now, now, actor.UserID, now, actor.UserID)
		if err != nil {
			if strings.Contains(err.Error(), "ux_receipt_payment_issued") {
				return stateError(CodeReceiptExists, "この入金には、すでに領収書を発行しています。", "画面を読み込み直してください。")
			}
			return translateDBError(err)
		}
		if id, err = res.LastInsertId(); err != nil {
			return err
		}
		if prevID.Valid {
			if err := addDocumentLink(ctx, tx, DocReceipt, id, RelReissues, DocReceipt, prevID.Int64,
				"取り消した領収書を作り直しました", actor.UserID); err != nil {
				return err
			}
		}
		if _, err := freezeIssued(ctx, tx, DocReceipt, id, actor.UserID, false); err != nil {
			return err
		}
		if err := saveRequestKey(ctx, tx, in.RequestKey, "receipt", id, actor.UserID); err != nil {
			return err
		}
		return audit.Write(ctx, tx, actor.entry(audit.ActionCreate, "receipt", id,
			fmt.Sprintf("領収書 %s を発行しました（%s の入金 %s）", no, formatDateJP(paidOn), FormatYen(amount)),
			map[string]any{"payment_id": in.PaymentID, "amount": amount, "purpose": purpose, "reissue_of": prevNo}))
	})
	return id, replay, err
}

// defaultReceiptPurpose は、但し書きの初期値（充当した請求書があればその番号、無ければ「売上代金」）。
func defaultReceiptPurpose(ctx context.Context, q store.Queryer, paymentID int64) string {
	rows, err := q.QueryContext(ctx, `SELECT i.invoice_no FROM payment_allocation pa JOIN invoice i ON i.id = pa.invoice_id
        WHERE pa.payment_id = ? ORDER BY i.invoice_no LIMIT 3`, paymentID)
	if err != nil {
		return "売上代金として"
	}
	defer func() { _ = rows.Close() }()
	var nos []string
	for rows.Next() {
		var no string
		if err := rows.Scan(&no); err == nil {
			nos = append(nos, no)
		}
	}
	if len(nos) == 0 {
		return "売上代金として"
	}
	return "請求書 " + strings.Join(nos, "・") + " の代金として"
}

// CancelReceipt は領収書を取り消す（記録と、発行した時点の内容は残る）。取り消すと、同じ入金で出し直せる。
func (s *Service) CancelReceipt(ctx context.Context, id int64, reason string, version int, actor Actor) error {
	if strings.TrimSpace(reason) == "" {
		return invalid(map[string]string{"reason": "取り消す理由を入力してください。"})
	}
	return s.db.Tx(ctx, func(tx *sql.Tx) error {
		var status, no string
		var paymentID int64
		var v int
		err := tx.QueryRowContext(ctx, `SELECT status, receipt_no, payment_id, version FROM receipt
            WHERE id = ? AND deleted_at IS NULL`, id).Scan(&status, &no, &paymentID, &v)
		if errors.Is(err, sql.ErrNoRows) {
			return store.ErrNotFound
		}
		if err != nil {
			return err
		}
		if status == ReceiptCancelled {
			return stateError(CodeAlreadyCancelled, "この領収書はすでに取り消されています。", "")
		}
		if version != 0 && version != v {
			return store.ErrConflict
		}
		now := timeutil.NowString()
		res, err := tx.ExecContext(ctx, `UPDATE receipt SET status = 'cancelled', cancelled_at = ?, cancel_reason = ?,
            updated_at = ?, updated_by = ?, version = version + 1 WHERE id = ? AND status = 'issued'`,
			now, strings.TrimSpace(reason), now, actor.UserID, id)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return stateError(CodeAlreadyCancelled, "この領収書はすでに取り消されています。", "")
		}
		return audit.Write(ctx, tx, actor.entry(audit.ActionUpdate, "receipt", id,
			"領収書 "+no+" を取り消しました（お客様にお渡しした分は、回収するか、破棄をお願いしてください）",
			map[string]any{"payment_id": paymentID, "reason": reason}))
	})
}

// ---------------------------------------------------------------------------
// 読む
// ---------------------------------------------------------------------------

// ReceiptPaymentID は、領収書の元の入金の ID を返す（見てよいかを元の入金で決めるため）。
func (s *Service) ReceiptPaymentID(ctx context.Context, id int64) (int64, error) {
	var paymentID int64
	err := s.db.Read().QueryRowContext(ctx, `SELECT payment_id FROM receipt WHERE id = ? AND deleted_at IS NULL`, id).Scan(&paymentID)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, store.ErrNotFound
	}
	return paymentID, err
}

// GetReceipt は領収書を、発行した時点の内容つきで返す。
func (s *Service) GetReceipt(ctx context.Context, id int64) (*Receipt, error) {
	q := s.db.Read()
	var r Receipt
	err := q.QueryRowContext(ctx, `
        SELECT r.id, r.receipt_no, r.payment_id, r.customer_id, c.name, r.department_id, COALESCE(dp.name, ''),
               r.addressed_to, r.purpose, r.issued_on, p.paid_on, p.method, r.amount, r.status,
               r.reissue_of_id, COALESCE(prev.receipt_no, ''), r.note,
               COALESCE(r.issued_at, ''), COALESCE(r.cancelled_at, ''), r.cancel_reason, r.created_at, r.version
        FROM receipt r
        JOIN payment p ON p.id = r.payment_id
        JOIN customer c ON c.id = r.customer_id
        LEFT JOIN department dp ON dp.id = r.department_id
        LEFT JOIN receipt prev ON prev.id = r.reissue_of_id
        WHERE r.id = ? AND r.deleted_at IS NULL`, id).
		Scan(&r.ID, &r.ReceiptNo, &r.PaymentID, &r.CustomerID, &r.CustomerName, &r.DepartmentID, &r.DepartmentName,
			&r.AddressedTo, &r.Purpose, &r.IssuedOn, &r.PaidOn, &r.Method, &r.Amount, &r.Status,
			&r.ReissueOfID, &r.ReissueOfNo, &r.Note,
			&r.IssuedAt, &r.CancelledAt, &r.CancelReason, &r.CreatedAt, &r.Version)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, store.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	r.MethodLabel, r.StatusLabel = PaymentMethodLabel(r.Method), ReceiptStatusLabel(r.Status)
	if r.Amount >= ReceiptStampFrom {
		r.StampNotice = ReceiptStampNotice
	}
	if r.Allocations, err = receiptAllocations(ctx, q, r.PaymentID); err != nil {
		return nil, err
	}
	r.Actions = receiptActions(r)
	if r.Frozen, err = frozenView(ctx, q, DocReceipt, id, r.IssuedAt != ""); err != nil {
		return nil, err
	}
	if r.Frozen != nil {
		r.Frozen.Print = newPrintView(receiptDocument(&r, r.Frozen.Snapshot, r.Frozen))
	}
	return &r, nil
}

func receiptAllocations(ctx context.Context, q store.Queryer, paymentID int64) ([]ReceiptAllocation, error) {
	rows, err := q.QueryContext(ctx, `SELECT i.id, i.invoice_no, pa.amount FROM payment_allocation pa
        JOIN invoice i ON i.id = pa.invoice_id WHERE pa.payment_id = ? ORDER BY i.invoice_no`, paymentID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []ReceiptAllocation{}
	for rows.Next() {
		var a ReceiptAllocation
		if err := rows.Scan(&a.InvoiceID, &a.InvoiceNo, &a.Amount); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// ReceiptsOfPayment は、入金に対して発行した領収書（取り消したものを含む）を返す。
func ReceiptsOfPayment(ctx context.Context, q store.Queryer, paymentID int64) ([]ReceiptSummary, error) {
	return receiptsWhere(ctx, q, `WHERE payment_id = ? AND deleted_at IS NULL ORDER BY id`, paymentID)
}

// ReceiptsOfPayments は、入金の並びに対して発行した領収書を、入金ごとにまとめて返す（一覧の印に使う）。
func ReceiptsOfPayments(ctx context.Context, q store.Queryer, paymentIDs []int64) (map[int64][]ReceiptSummary, error) {
	out := map[int64][]ReceiptSummary{}
	if len(paymentIDs) == 0 {
		return out, nil
	}
	in := strings.TrimSuffix(strings.Repeat("?,", len(paymentIDs)), ",")
	args := make([]any, len(paymentIDs))
	for i, id := range paymentIDs {
		args[i] = id
	}
	list, err := receiptsWhere(ctx, q, `WHERE payment_id IN (`+in+`) AND deleted_at IS NULL ORDER BY payment_id, id`, args...)
	if err != nil {
		return nil, err
	}
	for _, r := range list {
		out[r.PaymentID] = append(out[r.PaymentID], r)
	}
	return out, nil
}

func receiptsWhere(ctx context.Context, q store.Queryer, where string, args ...any) ([]ReceiptSummary, error) {
	rows, err := q.QueryContext(ctx, `SELECT id, receipt_no, payment_id, issued_on, amount, status FROM receipt `+where, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []ReceiptSummary{}
	for rows.Next() {
		var r ReceiptSummary
		if err := rows.Scan(&r.ID, &r.ReceiptNo, &r.PaymentID, &r.IssuedOn, &r.Amount, &r.Status); err != nil {
			return nil, err
		}
		r.StatusLabel = ReceiptStatusLabel(r.Status)
		out = append(out, r)
	}
	return out, rows.Err()
}

// ReceiptDocument は領収書の帳票（PDF・Excel の元）を返す。発行した時点で固定した内容から作る。
func (s *Service) ReceiptDocument(ctx context.Context, id int64) (*printdoc.Document, error) {
	r, err := s.GetReceipt(ctx, id)
	if err != nil {
		return nil, err
	}
	if r.Frozen != nil && r.Frozen.Print != nil {
		return r.Frozen.Print.Document, nil
	}
	snap, err := buildReceiptSnapshot(ctx, s.db.Read(), id)
	if err != nil {
		return nil, err
	}
	return receiptDocument(r, snap, nil), nil
}

func receiptDocument(r *Receipt, snap *Snapshot, frozen *FrozenDocument) *printdoc.Document {
	d := snap.PrintDocument()
	if r.Status == ReceiptCancelled {
		d.Stamp = "取消"
		d.StampNote = strings.TrimSpace("取消日 " + jstDate(r.CancelledAt) + "　理由: " + r.CancelReason)
	}
	frozenFooter(d, frozen)
	return d
}

func receiptActions(r Receipt) []Action {
	list := []Action{{Key: "pdf", Label: "PDFで見る・印刷する", Primary: r.Status == ReceiptIssued}, {Key: "excel", Label: "Excelで保存する"}}
	if r.Status == ReceiptIssued {
		list = append(list, Action{Key: "cancel", Label: "領収書を取り消す", Variant: "danger",
			Hint: "取り消すと、この入金でもう一度発行できます。お客様にお渡しした分は、回収するか破棄をお願いしてください。"})
	}
	return list
}

// ---------------------------------------------------------------------------
// 帳票（発行した時点で固定する内容）
// ---------------------------------------------------------------------------

func buildReceiptSnapshot(ctx context.Context, q store.Queryer, id int64) (*Snapshot, error) {
	var (
		no, addressedTo, purpose, issuedOn, note, paidOn, method, prevNo string
		customerID, paymentID, amount                                    int64
	)
	err := q.QueryRowContext(ctx, `
        SELECT r.receipt_no, r.addressed_to, r.purpose, r.issued_on, r.note, r.customer_id, r.payment_id, r.amount,
               p.paid_on, p.method, COALESCE(prev.receipt_no, '')
        FROM receipt r JOIN payment p ON p.id = r.payment_id
        LEFT JOIN receipt prev ON prev.id = r.reissue_of_id
        WHERE r.id = ? AND r.deleted_at IS NULL`, id).
		Scan(&no, &addressedTo, &purpose, &issuedOn, &note, &customerID, &paymentID, &amount, &paidOn, &method, &prevNo)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, store.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	comp := LoadCompany(ctx, q)
	recipient, err := snapshotRecipient(ctx, q, customerID, nil)
	if err != nil {
		return nil, err
	}
	if to := strings.TrimSpace(addressedTo); to != "" {
		recipient.Name, recipient.Contact = to, ""
	}
	issuer := snapshotIssuer(comp, "")
	// 領収書は適格請求書ではない。登録番号を載せて「インボイスの代わり」と受け取られないようにする
	issuer.RegNo = ""
	snap := &Snapshot{
		DocType: DocReceipt, DocID: id, Title: "領収書", Number: no, Date: issuedOn,
		Subject: purpose, Lead: "下記のとおり、正に領収いたしました。", TotalLabel: "領収金額（税込）",
		Recipient: recipient, Issuer: issuer, Notes: note,
		Purpose: purpose, PaidOn: paidOn, PaymentMethod: PaymentMethodLabel(method), ReissueOfNo: prevNo,
		Simple: true, Total: amount, PriceBasis: PriceBasisTaxExcluded,
		Lines: []SnapshotLine{}, TaxRows: []SnapshotTaxRow{},
	}
	// 充当した請求書（内訳）。関連は「見てよい人にだけ返す」ため Related に入れる
	allocs, err := receiptAllocations(ctx, q, paymentID)
	if err != nil {
		return nil, err
	}
	for _, a := range allocs {
		var invoicedOn string
		_ = q.QueryRowContext(ctx, `SELECT invoiced_on FROM invoice WHERE id = ?`, a.InvoiceID).Scan(&invoicedOn)
		snap.Related = append(snap.Related, SnapshotRef{Type: RefInvoice, ID: a.InvoiceID, No: a.InvoiceNo, Date: invoicedOn})
	}
	snap.Related = append(snap.Related, SnapshotRef{Type: RefPayment, ID: paymentID, No: "入金 " + formatDateJP(paidOn), Date: paidOn})
	return snap, nil
}

func receiptFields(s *Snapshot) []printdoc.Field {
	f := []printdoc.Field{{Label: "領収番号", Value: s.Number}, {Label: "発行日", Value: printdoc.JapaneseDate(s.Date)}}
	if s.PaidOn != "" && s.PaidOn != s.Date {
		f = append(f, printdoc.Field{Label: "受領日", Value: printdoc.JapaneseDate(s.PaidOn)})
	}
	if s.PaymentMethod != "" {
		f = append(f, printdoc.Field{Label: "お支払い方法", Value: s.PaymentMethod})
	}
	return f
}

func receiptExtra(s *Snapshot) []printdoc.Field {
	out := []printdoc.Field{{Label: "但し書き", Value: strings.TrimSpace(s.Purpose)}}
	if nos := s.relatedNos(RefInvoice); len(nos) > 0 {
		out = append(out, printdoc.Field{Label: "対象の請求書", Value: strings.Join(nos, "、")})
	}
	if s.ReissueOfNo != "" {
		out = append(out, printdoc.Field{Label: "再発行",
			Value: "この領収書は、" + s.ReissueOfNo + "（取消）に代わるものです。"})
	}
	return out
}
