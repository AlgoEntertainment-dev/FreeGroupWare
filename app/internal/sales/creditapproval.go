package sales

// 返還請求書（返品・値引き）の承認。
//
//   - 会社の設定（承認設定の「返還請求書の発行」）で、承認が要るかを切り替える。既定は「要らない」
//   - 承認が要る設定のときは、**承認されるまで返還請求書を作らない**。番号も採らず、売上（請求書の残高・
//     売上の集計）も在庫も動かない。申請の中身（credit_note_request）だけが残る
//   - 承認された時点で、承認の操作と同じトランザクションで返還請求書を発行する
//     （「承認されたのに発行されていない」状態を作らない）
//   - 差戻し・却下・取下げのときは、申請の状態だけが変わる（帳票は作られない）

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"gyomu/app/internal/approval"
	"gyomu/app/internal/audit"
	"gyomu/app/internal/store"
	"gyomu/app/internal/timeutil"
)

// 返還請求書の申請の状態（credit_note_request.status）。
const (
	CreditReqDraft     = "draft"
	CreditReqPending   = "pending"
	CreditReqIssued    = "issued"
	CreditReqReturned  = "returned"
	CreditReqRejected  = "rejected"
	CreditReqWithdrawn = "withdrawn"
)

// CreditRequestStatusLabel は申請の状態の表示名。
func CreditRequestStatusLabel(s string) string {
	switch s {
	case CreditReqDraft:
		return "申請前"
	case CreditReqPending:
		return "承認待ち"
	case CreditReqIssued:
		return "承認済み（発行しました）"
	case CreditReqReturned:
		return "差戻し"
	case CreditReqRejected:
		return "却下"
	case CreditReqWithdrawn:
		return "取下げ"
	}
	return s
}

// CreditRequestLine は申請の明細。
type CreditRequestLine struct {
	ID            int64  `json:"id"`
	LineNo        int    `json:"line_no"`
	InvoiceLineID int64  `json:"invoice_line_id"`
	ItemName      string `json:"item_name"`
	QuantityMilli int64  `json:"quantity_milli"`
	QuantityText  string `json:"quantity_text"`
	Amount        int64  `json:"amount"`
	Note          string `json:"note"`
}

// CreditRequest は返還請求書の申請（承認が要る設定のときに使う）。
type CreditRequest struct {
	ID             int64               `json:"id"`
	InvoiceID      int64               `json:"invoice_id"`
	InvoiceNo      string              `json:"invoice_no"`
	CustomerID     int64               `json:"customer_id"`
	CustomerName   string              `json:"customer_name"`
	DepartmentID   *int64              `json:"department_id"`
	DepartmentName string              `json:"department_name"`
	Kind           string              `json:"kind"`
	KindLabel      string              `json:"kind_label"`
	CreditedOn     string              `json:"credited_on"`
	Reason         string              `json:"reason"`
	Note           string              `json:"note"`
	Subtotal       int64               `json:"subtotal"`
	TaxTotal       int64               `json:"tax_total"`
	Total          int64               `json:"total"`
	Status         string              `json:"status"`
	StatusLabel    string              `json:"status_label"`
	CreditNoteID   *int64              `json:"credit_note_id"`
	CreditNo       string              `json:"credit_no"`
	IssuedAt       string              `json:"issued_at"`
	CreatedAt      string              `json:"created_at"`
	Version        int                 `json:"version"`
	Lines          []CreditRequestLine `json:"lines"`
	Approval       *ApprovalSummary    `json:"approval"`
}

// SubmitCreditNoteRequest は、返還請求書の発行について承認を申請する（承認されるまで発行しない）。
//
// 申請の中身は、そのとき計算した金額つきで残す（承認のときに、もう一度その時点の内容で計算し直す）。
func (s *Service) SubmitCreditNoteRequest(ctx context.Context, in CreditNoteInput, comment string, actor Actor) (int64, error) {
	if s.approval == nil || !s.approvalRequired(ctx, TargetCreditNoteIssue) {
		return 0, stateError(CodeApprovalNotUsed, "返還請求書の発行に承認を使わない設定です。",
			"そのまま「返還請求書を発行する」を押してください。")
	}
	// 申請の時点でも、返せる金額・数量を確かめる（承認のときにも確かめる）
	p, err := planCreditNote(ctx, s.db.Read(), in)
	if err != nil {
		return 0, err
	}
	var id int64
	err = s.db.Tx(ctx, func(tx *sql.Tx) error {
		if existing, ok, err := lookupRequestKey(ctx, tx, in.RequestKey, "credit_note_request", actor.UserID); err != nil {
			return err
		} else if ok {
			id = existing
			return nil
		}
		now := timeutil.NowString()
		res, err := tx.ExecContext(ctx, `
            INSERT INTO credit_note_request
                (invoice_id, customer_id, department_id, kind, credited_on, reason, note,
                 subtotal, tax_total, total, claim_id, status, created_at, created_by, updated_at, updated_by)
            VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 'draft', ?, ?, ?, ?)`,
			in.InvoiceID, p.customerID, nullDept(p.departmentID), in.Kind, in.CreditedOn,
			strings.TrimSpace(in.Reason), strings.TrimSpace(in.Note),
			p.totals.Subtotal, p.totals.TaxTotal, p.totals.Total, in.ClaimID,
			now, actor.UserID, now, actor.UserID)
		if err != nil {
			if strings.Contains(err.Error(), "ux_credit_note_request_open") {
				return stateError(CodeInvalidState, "この請求書には、まだ決まっていない返還請求書の申請があります。",
					"承認・差戻し・取下げのあとに、もう一度申請してください。")
			}
			return translateDBError(err)
		}
		if id, err = res.LastInsertId(); err != nil {
			return err
		}
		for i, l := range in.Lines {
			if _, err := tx.ExecContext(ctx, `
                INSERT INTO credit_note_request_line (request_id, line_no, invoice_line_id, quantity_milli, amount, note)
                VALUES (?, ?, ?, ?, ?, ?)`,
				id, i+1, l.InvoiceLineID, l.QuantityMilli, l.Amount, strings.TrimSpace(l.Note)); err != nil {
				return err
			}
		}
		if err := saveRequestKey(ctx, tx, in.RequestKey, "credit_note_request", id, actor.UserID); err != nil {
			return err
		}
		if err := audit.Write(ctx, tx, actor.entry(audit.ActionCreate, "credit_note_request", id,
			fmt.Sprintf("返還請求書（%s・税込 %s）の発行を申請しました（請求書 %s）",
				CreditKindLabel(in.Kind), FormatYen(p.totals.Total), p.invoiceNo),
			map[string]any{"invoice_id": in.InvoiceID, "kind": in.Kind, "total": p.totals.Total})); err != nil {
			return err
		}
		var customerName string
		_ = tx.QueryRowContext(ctx, `SELECT name FROM customer WHERE id = ?`, p.customerID).Scan(&customerName)
		_, err = s.approval.SubmitInTx(ctx, tx, approval.SubmitInput{
			TargetType: TargetCreditNoteIssue, TargetID: id,
			Title:  fmt.Sprintf("返還請求書の発行（%s） 請求書 %s　%s 様", CreditKindLabel(in.Kind), p.invoiceNo, customerName),
			Amount: p.totals.Total, RequesterUserID: actor.UserID, Comment: comment,
			IP: actor.IP, UserAgent: actor.UserAgent, RequestID: actor.RequestID,
		})
		return err
	})
	return id, err
}

// GetCreditRequest は返還請求書の申請を返す。
func (s *Service) GetCreditRequest(ctx context.Context, id int64) (*CreditRequest, error) {
	q := s.db.Read()
	var r CreditRequest
	err := q.QueryRowContext(ctx, `
        SELECT rq.id, rq.invoice_id, i.invoice_no, rq.customer_id, c.name, rq.department_id, COALESCE(dp.name, ''),
               rq.kind, rq.credited_on, rq.reason, rq.note, rq.subtotal, rq.tax_total, rq.total, rq.status,
               rq.credit_note_id, COALESCE(cn.credit_no, ''), COALESCE(rq.issued_at, ''), rq.created_at, rq.version
        FROM credit_note_request rq
        JOIN invoice i ON i.id = rq.invoice_id
        JOIN customer c ON c.id = rq.customer_id
        LEFT JOIN department dp ON dp.id = rq.department_id
        LEFT JOIN credit_note cn ON cn.id = rq.credit_note_id
        WHERE rq.id = ? AND rq.deleted_at IS NULL`, id).
		Scan(&r.ID, &r.InvoiceID, &r.InvoiceNo, &r.CustomerID, &r.CustomerName, &r.DepartmentID, &r.DepartmentName,
			&r.Kind, &r.CreditedOn, &r.Reason, &r.Note, &r.Subtotal, &r.TaxTotal, &r.Total, &r.Status,
			&r.CreditNoteID, &r.CreditNo, &r.IssuedAt, &r.CreatedAt, &r.Version)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, store.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	r.KindLabel, r.StatusLabel = CreditKindLabel(r.Kind), CreditRequestStatusLabel(r.Status)
	if r.Lines, err = loadCreditRequestLines(ctx, q, id); err != nil {
		return nil, err
	}
	r.Approval = s.approvalSummary(ctx, TargetCreditNoteIssue, id)
	return &r, nil
}

// CreditRequestsOfInvoice は、請求書に対する返還請求書の申請を返す（新しい順）。
func CreditRequestsOfInvoice(ctx context.Context, q store.Queryer, invoiceID int64) ([]CreditRequest, error) {
	rows, err := q.QueryContext(ctx, `
        SELECT rq.id, rq.kind, rq.credited_on, rq.reason, rq.total, rq.status, rq.credit_note_id,
               COALESCE(cn.credit_no, ''), rq.created_at, rq.version
        FROM credit_note_request rq LEFT JOIN credit_note cn ON cn.id = rq.credit_note_id
        WHERE rq.invoice_id = ? AND rq.deleted_at IS NULL ORDER BY rq.id DESC`, invoiceID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []CreditRequest{}
	for rows.Next() {
		var r CreditRequest
		if err := rows.Scan(&r.ID, &r.Kind, &r.CreditedOn, &r.Reason, &r.Total, &r.Status, &r.CreditNoteID,
			&r.CreditNo, &r.CreatedAt, &r.Version); err != nil {
			return nil, err
		}
		r.InvoiceID = invoiceID
		r.KindLabel, r.StatusLabel = CreditKindLabel(r.Kind), CreditRequestStatusLabel(r.Status)
		out = append(out, r)
	}
	return out, rows.Err()
}

// CreditRequestInvoiceID は、申請の元の請求書の ID を返す（見てよいかを元の請求書で決めるため）。
func (s *Service) CreditRequestInvoiceID(ctx context.Context, id int64) (int64, error) {
	var invoiceID int64
	err := s.db.Read().QueryRowContext(ctx,
		`SELECT invoice_id FROM credit_note_request WHERE id = ? AND deleted_at IS NULL`, id).Scan(&invoiceID)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, store.ErrNotFound
	}
	return invoiceID, err
}

func loadCreditRequestLines(ctx context.Context, q store.Queryer, id int64) ([]CreditRequestLine, error) {
	rows, err := q.QueryContext(ctx, `
        SELECT rl.id, rl.line_no, rl.invoice_line_id, COALESCE(il.item_name, ''), rl.quantity_milli, rl.amount, rl.note
        FROM credit_note_request_line rl LEFT JOIN invoice_line il ON il.id = rl.invoice_line_id
        WHERE rl.request_id = ? ORDER BY rl.line_no`, id)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []CreditRequestLine{}
	for rows.Next() {
		var l CreditRequestLine
		if err := rows.Scan(&l.ID, &l.LineNo, &l.InvoiceLineID, &l.ItemName, &l.QuantityMilli, &l.Amount, &l.Note); err != nil {
			return nil, err
		}
		l.QuantityText = FormatQuantity(l.QuantityMilli)
		out = append(out, l)
	}
	return out, rows.Err()
}

// ---------------------------------------------------------------------------
// 承認の反映（承認の操作と同じトランザクションで呼ばれる）
// ---------------------------------------------------------------------------

// transitionCreditRequest は、申請の状態を from から to へ変える。
func transitionCreditRequest(ctx context.Context, tx *sql.Tx, id int64, from, to string) error {
	res, err := tx.ExecContext(ctx, `UPDATE credit_note_request SET status = ?, updated_at = ?, version = version + 1
        WHERE id = ? AND status = ? AND deleted_at IS NULL`, to, timeutil.NowString(), id, from)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return stateError(CodeInvalidState, "返還請求書の申請の状態が、ほかの操作で変わっています。",
			"画面を読み込み直して、いまの状態を確かめてください。")
	}
	return nil
}

// issueCreditNoteFromRequest は、承認された申請から返還請求書を発行する（承認の操作と同じトランザクション）。
func issueCreditNoteFromRequest(ctx context.Context, tx *sql.Tx, requestID, actorID int64) error {
	var in CreditNoteInput
	var status string
	err := tx.QueryRowContext(ctx, `SELECT invoice_id, kind, credited_on, reason, note, claim_id, status
        FROM credit_note_request WHERE id = ? AND deleted_at IS NULL`, requestID).
		Scan(&in.InvoiceID, &in.Kind, &in.CreditedOn, &in.Reason, &in.Note, &in.ClaimID, &status)
	if errors.Is(err, sql.ErrNoRows) {
		return store.ErrNotFound
	}
	if err != nil {
		return err
	}
	if status == CreditReqIssued {
		return stateError(CodeAlreadyCancelled, "この申請の返還請求書は、すでに発行しています。", "画面を読み込み直してください。")
	}
	lines, err := loadCreditRequestLines(ctx, tx, requestID)
	if err != nil {
		return err
	}
	for _, l := range lines {
		in.Lines = append(in.Lines, CreditNoteLineInput{
			InvoiceLineID: l.InvoiceLineID, QuantityMilli: l.QuantityMilli, Amount: l.Amount, Note: l.Note,
		})
	}
	// 発行は、ふだんと同じ道を通る（金額は、この時点の請求書の残りで計算し直す）
	id, err := issueCreditNoteTx(ctx, tx, in, actorID)
	if err != nil {
		return err
	}
	var total int64
	var no string
	if err := tx.QueryRowContext(ctx, `SELECT credit_no, total FROM credit_note WHERE id = ?`, id).Scan(&no, &total); err != nil {
		return err
	}
	now := timeutil.NowString()
	if _, err := tx.ExecContext(ctx, `UPDATE credit_note_request SET status = 'issued', credit_note_id = ?, issued_at = ?,
        subtotal = (SELECT subtotal FROM credit_note WHERE id = ?), tax_total = (SELECT tax_total FROM credit_note WHERE id = ?),
        total = ?, updated_at = ?, version = version + 1 WHERE id = ? AND status = 'pending'`,
		id, now, id, id, total, now, requestID); err != nil {
		return err
	}
	uid, tid := actorID, requestID
	return audit.Write(ctx, tx, audit.Entry{
		ActorUserID: &uid, Action: audit.ActionUpdate, TargetType: "credit_note_request", TargetID: &tid,
		Summary: fmt.Sprintf("承認が完了したため、返還請求書 %s（税込 %s）を発行しました", no, FormatYen(total)),
		Detail:  map[string]any{"credit_note_id": id, "credit_no": no},
	})
}

// registerCreditApprovalHook は、返還請求書の承認の受け口を登録する（registerApprovalHooks から呼ぶ）。
func registerCreditApprovalHook() {
	approval.RegisterHook(TargetCreditNoteIssue, approval.Hook{
		OnSubmitted: func(ctx context.Context, tx *sql.Tx, req *approval.Request) error {
			return transitionCreditRequest(ctx, tx, req.TargetID, CreditReqDraft, CreditReqPending)
		},
		OnApproved: func(ctx context.Context, tx *sql.Tx, req *approval.Request) error {
			return issueCreditNoteFromRequest(ctx, tx, req.TargetID, req.RequesterUserID)
		},
		OnReturned: func(ctx context.Context, tx *sql.Tx, req *approval.Request) error {
			return transitionCreditRequest(ctx, tx, req.TargetID, CreditReqPending, CreditReqReturned)
		},
		OnRejected: func(ctx context.Context, tx *sql.Tx, req *approval.Request) error {
			return transitionCreditRequest(ctx, tx, req.TargetID, CreditReqPending, CreditReqRejected)
		},
		OnWithdrawn: func(ctx context.Context, tx *sql.Tx, req *approval.Request) error {
			return transitionCreditRequest(ctx, tx, req.TargetID, CreditReqPending, CreditReqWithdrawn)
		},
	})
}
