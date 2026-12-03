package sales

// 請求書の訂正版（修正インボイス）。
//
// 交付した請求書に誤りがあったときは、上書きしない。誤った請求書を取り消し（記録と、発行した時点の内容は残る）、
// 正しい内容の請求書（訂正版）を新しい番号で作る。訂正版には「どの請求書を訂正したか」を記載して発行する
// （国税庁 Q&A 問 32・問 33 の「誤りを修正し、記載事項の全てを改めて記載したもの」を交付する方法）。
// 関係は sales_document_link（追記だけ）に残し、訂正前・訂正版の両方の請求書からたどれる。操作履歴にも残す。

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"gyomu/app/internal/audit"
	"gyomu/app/internal/store"
	"gyomu/app/internal/timeutil"
)

// CodeAlreadyCorrected は、すでに訂正版（取り消していないもの）がある請求書を、もう一度訂正しようとしたこと。
const CodeAlreadyCorrected = "already_corrected"

// InvoiceRef は、訂正の関係にある請求書。
type InvoiceRef struct {
	ID          int64  `json:"id"`
	InvoiceNo   string `json:"invoice_no"`
	InvoicedOn  string `json:"invoiced_on"`
	Status      string `json:"status"`
	StatusLabel string `json:"status_label"`
}

// CorrectionInput は、訂正版を作るときの入力（空・nil の項目は、訂正する前の請求書のまま）。
type CorrectionInput struct {
	RequestKey   string
	Reason       string
	InvoicedOn   string
	PaymentDueOn string
	Note         *string
	Discount     *int64
	Version      int
}

// CorrectInvoice は、請求書の訂正版を、同じ納品の明細で作成中として作る。
//
//   - 発行済みの請求書 … 取り消してから作る（同じトランザクション）。取消に承認が要る設定なら断る
//     （取消の承認を申請し、取り消されてから、取り消した請求書で訂正版を作る）
//   - 発行したあとに取り消した請求書 … そのまま作る
//
// 明細（数量・単価）を直すときは、納品を直してから、請求書を作る画面で「訂正する請求書」を選ぶ（InvoiceInput.CorrectsInvoiceID）。
// 訂正版は、ふつうの請求書と同じく内容を確かめてから発行する（承認が要る設定なら承認のあと）。
func (s *Service) CorrectInvoice(ctx context.Context, id int64, in CorrectionInput, actor Actor) (newID int64, replay bool, err error) {
	reason := strings.TrimSpace(in.Reason)
	errs := map[string]string{}
	if reason == "" {
		errs["reason"] = "訂正する理由を入力してください（例: 宛先の会社名の誤り）。"
	}
	if in.InvoicedOn != "" && !isDate(in.InvoicedOn) {
		errs["invoiced_on"] = "請求日の日付が正しくありません。"
	}
	if in.PaymentDueOn != "" && !isDate(in.PaymentDueOn) {
		errs["payment_due_on"] = "入金予定日の日付が正しくありません。"
	}
	if in.Discount != nil && *in.Discount < 0 {
		errs["discount"] = "値引きにマイナスは入力できません。"
	}
	if len(errs) > 0 {
		return 0, false, invalid(errs)
	}
	needApproval := s.approvalRequired(ctx, TargetInvoiceCancel)
	comp := LoadCompany(ctx, s.db.Read())

	err = s.db.Tx(ctx, func(tx *sql.Tx) error {
		if existing, ok, err := lookupRequestKey(ctx, tx, in.RequestKey, "invoice_correct", actor.UserID); err != nil {
			return err
		} else if ok {
			newID, replay = existing, true
			return nil
		}
		var (
			no, status, issuedAt, invoicedOn, periodFrom, periodTo, dueOn, note string
			customerID, discount                                                int64
			version                                                             int
		)
		err := tx.QueryRowContext(ctx, `
            SELECT invoice_no, status, COALESCE(issued_at, ''), customer_id, invoiced_on, COALESCE(period_from, ''),
                   COALESCE(period_to, ''), COALESCE(payment_due_on, ''), discount, note, version
            FROM invoice WHERE id = ? AND deleted_at IS NULL`, id).
			Scan(&no, &status, &issuedAt, &customerID, &invoicedOn, &periodFrom, &periodTo, &dueOn, &discount, &note, &version)
		if errors.Is(err, sql.ErrNoRows) {
			return store.ErrNotFound
		}
		if err != nil {
			return err
		}
		if issuedAt == "" {
			return stateError(CodeInvalidState, "発行していない請求書には、訂正版を作りません。",
				"作成中の請求書は、取りやめて作り直してください（承認待ちなら、申請を取り下げてから）。")
		}
		if live := liveCorrection(ctx, tx, id); live != "" {
			return stateError(CodeAlreadyCorrected, "この請求書には、すでに訂正版 "+live+" があります。", "訂正版の画面から進めてください。")
		}
		switch status {
		case InvoiceIssued:
			if needApproval {
				return stateError(CodeApprovalRequired,
					"発行済みの請求書の取消に承認が要る設定のため、すぐには訂正版を作れません。",
					"「取消の承認を申請する」で取り消し（承認のあと）、取り消した請求書の画面で「訂正版を作る」を押してください。")
			}
			if in.Version != 0 && in.Version != version {
				return store.ErrConflict
			}
			if err := cancelInvoiceTx(ctx, tx, id, "訂正版を作るため取消: "+reason, actor.UserID); err != nil {
				return err
			}
		case InvoiceCancelled:
		default:
			return stateError(CodeInvalidState, "この請求書には、訂正版を作れません（現在: "+InvoiceStatusLabel(status)+"）。", "")
		}

		rows, err := tx.QueryContext(ctx, `SELECT delivery_line_id FROM invoice_line
            WHERE invoice_id = ? AND delivery_line_id IS NOT NULL ORDER BY line_no`, id)
		if err != nil {
			return err
		}
		var lines []int64
		for rows.Next() {
			var dl int64
			if err := rows.Scan(&dl); err != nil {
				_ = rows.Close()
				return err
			}
			lines = append(lines, dl)
		}
		_ = rows.Close()
		if len(lines) == 0 {
			return stateError(CodeInvalidState, "訂正版に入れる納品がありません。", "請求書を作る画面で、納品を選んで作ってください。")
		}
		ci := InvoiceInput{
			CustomerID: customerID, InvoicedOn: invoicedOn, PeriodFrom: periodFrom, PeriodTo: periodTo, PaymentDueOn: dueOn,
			DeliveryLineIDs: lines, Discount: discount, Note: note, CorrectsInvoiceID: id, CorrectionReason: reason,
		}
		if in.InvoicedOn != "" {
			ci.InvoicedOn = in.InvoicedOn
		}
		if in.PaymentDueOn != "" {
			ci.PaymentDueOn = in.PaymentDueOn
		}
		if in.Note != nil {
			ci.Note = *in.Note
		}
		if in.Discount != nil {
			ci.Discount = *in.Discount
		}
		on, _ := parseDocDate(ci.InvoicedOn)
		if err := createInvoiceTx(ctx, tx, ci, actor, comp, on, &newID); err != nil {
			return err
		}
		return saveRequestKey(ctx, tx, in.RequestKey, "invoice_correct", newID, actor.UserID)
	})
	return newID, replay, err
}

// InvoiceStatus は、請求書の状態を返す（無ければ store.ErrNotFound）。
func (s *Service) InvoiceStatus(ctx context.Context, id int64) (string, error) {
	var status string
	err := s.db.Read().QueryRowContext(ctx, `SELECT status FROM invoice WHERE id = ? AND deleted_at IS NULL`, id).Scan(&status)
	if errors.Is(err, sql.ErrNoRows) {
		return "", store.ErrNotFound
	}
	return status, err
}

// liveCorrection は、請求書 id を訂正した請求書のうち、取り消していないものの番号を返す（無ければ空）。
func liveCorrection(ctx context.Context, q store.Queryer, id int64) string {
	var no string
	_ = q.QueryRowContext(ctx, `
        SELECT i.invoice_no FROM sales_document_link l JOIN invoice i ON i.id = l.from_id
        WHERE l.to_type = 'invoice' AND l.to_id = ? AND l.relation = 'corrects' AND l.from_type = 'invoice'
          AND i.status <> 'cancelled' AND i.deleted_at IS NULL
        ORDER BY l.id DESC LIMIT 1`, id).Scan(&no)
	return no
}

// checkCorrectable は、請求書 original を、お客様 customerID の新しい請求書で訂正できるかを確かめ、
// 元の担当部署と番号を返す。
func checkCorrectable(ctx context.Context, q store.Queryer, original, customerID int64) (*int64, string, error) {
	var no, status, issuedAt string
	var cust int64
	var dept sql.NullInt64
	err := q.QueryRowContext(ctx, `SELECT invoice_no, status, COALESCE(issued_at, ''), customer_id, department_id
        FROM invoice WHERE id = ? AND deleted_at IS NULL`, original).Scan(&no, &status, &issuedAt, &cust, &dept)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, "", invalid(map[string]string{"corrects_invoice_id": "訂正する請求書が見つかりません。"})
	}
	if err != nil {
		return nil, "", err
	}
	if cust != customerID {
		return nil, "", invalid(map[string]string{"corrects_invoice_id": "訂正する請求書は、同じお客様の請求書を選んでください。"})
	}
	if issuedAt == "" || status != InvoiceCancelled {
		return nil, "", stateError(CodeInvalidState, "訂正する請求書 "+no+" は、発行したあとに取り消した請求書ではありません。",
			"発行済みの請求書は、先に取り消す（または請求書の画面の「訂正版を作る」を使う）してから選んでください。")
	}
	if live := liveCorrection(ctx, q, original); live != "" {
		return nil, "", stateError(CodeAlreadyCorrected, "請求書 "+no+" には、すでに訂正版 "+live+" があります。", "訂正版の画面から進めてください。")
	}
	var d *int64
	if dept.Valid {
		v := dept.Int64
		d = &v
	}
	return d, no, nil
}

// linkCorrection は、新しい請求書 newID が originalID を訂正したことを残す（関係の記録と、両方の請求書の操作履歴）。
func linkCorrection(ctx context.Context, tx *sql.Tx, newID int64, newNo string, originalID int64, originalNo, reason string, actor Actor) error {
	var by any
	if actor.UserID > 0 {
		by = actor.UserID
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO sales_document_link (from_type, from_id, relation, to_type, to_id, reason, created_at, created_by)
        VALUES ('invoice', ?, 'corrects', 'invoice', ?, ?, ?, ?)`, newID, originalID, reason, timeutil.NowString(), by); err != nil {
		return translateDBError(err)
	}
	if err := audit.Write(ctx, tx, actor.entry(audit.ActionCreate, "invoice", newID,
		"請求書 "+newNo+" を、請求書 "+originalNo+" の訂正版（修正インボイス）として作りました（理由: "+reason+"）",
		map[string]any{"corrects_invoice_id": originalID, "corrects_no": originalNo, "reason": reason})); err != nil {
		return err
	}
	return audit.Write(ctx, tx, actor.entry(audit.ActionUpdate, "invoice", originalID,
		"請求書 "+originalNo+" の訂正版として、請求書 "+newNo+" を作りました",
		map[string]any{"corrected_by_id": newID, "corrected_by_no": newNo, "reason": reason}))
}

// invoiceCorrects は、請求書 id が訂正した前の請求書（無ければ nil）。
func invoiceCorrects(ctx context.Context, q store.Queryer, id int64) *InvoiceRef {
	var r InvoiceRef
	err := q.QueryRowContext(ctx, `
        SELECT i.id, i.invoice_no, i.invoiced_on, i.status FROM sales_document_link l JOIN invoice i ON i.id = l.to_id
        WHERE l.from_type = 'invoice' AND l.from_id = ? AND l.relation = 'corrects' AND l.to_type = 'invoice'
        ORDER BY l.id DESC LIMIT 1`, id).Scan(&r.ID, &r.InvoiceNo, &r.InvoicedOn, &r.Status)
	if err != nil {
		return nil
	}
	r.StatusLabel = InvoiceStatusLabel(r.Status)
	return &r
}

// invoiceCorrectedBy は、請求書 id を訂正した請求書（取り消したものを含む。古い順）。
func invoiceCorrectedBy(ctx context.Context, q store.Queryer, id int64) ([]InvoiceRef, error) {
	rows, err := q.QueryContext(ctx, `
        SELECT i.id, i.invoice_no, i.invoiced_on, i.status FROM sales_document_link l JOIN invoice i ON i.id = l.from_id
        WHERE l.to_type = 'invoice' AND l.to_id = ? AND l.relation = 'corrects' AND l.from_type = 'invoice' AND i.deleted_at IS NULL
        ORDER BY l.id`, id)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []InvoiceRef{}
	for rows.Next() {
		var r InvoiceRef
		if err := rows.Scan(&r.ID, &r.InvoiceNo, &r.InvoicedOn, &r.Status); err != nil {
			return nil, err
		}
		r.StatusLabel = InvoiceStatusLabel(r.Status)
		out = append(out, r)
	}
	return out, rows.Err()
}

func hasLiveCredit(list []CreditNoteSummary) bool {
	for _, c := range list {
		if c.Status == CreditIssued {
			return true
		}
	}
	return false
}

func hasLiveCorrection(list []InvoiceRef) bool {
	for _, r := range list {
		if r.Status != InvoiceCancelled {
			return true
		}
	}
	return false
}
