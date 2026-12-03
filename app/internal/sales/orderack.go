package sales

// 受注書・注文請書。
//
//   - 見積が受注になったときに「何を、いくらで、いつまでに」で決まったかを、お客様に渡せる形で残す
//   - 受注書（confirmation）… ご注文を承ったことを、こちらから知らせる帳票
//     注文請書（acceptance）… お客様の注文書に対してお返しする「請書」（契約として扱われることがある）
//   - 作ると同時に発行し、発行の時点で内容を固定する（sales_document_snapshot）。あとから変えない
//   - 受注の内容が変わったときは、新しい版を発行する。前の版は「差し替え」になり、記録と帳票は残る
//   - 間違えたときは取り消す（記録と、発行した時点の内容は残る）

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

// 受注書の種類（order_ack.kind）。
const (
	// AckConfirmation は受注書（ご注文を承ったことを、こちらから知らせる）
	AckConfirmation = "confirmation"
	// AckAcceptance は注文請書（お客様の注文書に対してお返しする請書）
	AckAcceptance = "acceptance"
)

// 受注書の状態（order_ack.status）。
const (
	AckIssued     = "issued"
	AckSuperseded = "superseded"
	AckCancelled  = "cancelled"
)

// AckKindLabel は受注書の種類の表示名。
func AckKindLabel(kind string) string {
	switch kind {
	case AckConfirmation:
		return "受注書"
	case AckAcceptance:
		return "注文請書"
	}
	return kind
}

// AckStatusLabel は受注書の状態の表示名。
func AckStatusLabel(status string) string {
	switch status {
	case AckIssued:
		return "発行済み"
	case AckSuperseded:
		return "差し替え済み（旧版）"
	case AckCancelled:
		return "取消"
	}
	return status
}

// StampDutyNotice は、注文請書にかかる印紙税の注意（このアプリは税額を決めない）。
//
// 請負契約の注文請書（第2号文書）などは、紙で作って渡すと印紙税がかかることがある。
// 電子で渡す（PDF をメール・ダウンロードで渡す）ときは、文書の「作成」に当たらないとされている。
const StampDutyNotice = "注文請書は、工事・製作などの請負のときは課税文書（第2号文書）に当たることがあり、" +
	"紙に印刷してお渡しする場合は収入印紙が必要になることがあります（金額で決まります）。" +
	"PDF のまま電子で渡す場合は、印紙は不要とされています。詳しくは国税庁の「印紙税額の一覧表」でお確かめください。" +
	"このアプリは印紙税の額を判断しません。"

// OrderAck は受注書・注文請書。
type OrderAck struct {
	ID             int64  `json:"id"`
	AckNo          string `json:"ack_no"`
	OrderID        int64  `json:"order_id"`
	OrderNo        string `json:"order_no"`
	CustomerID     int64  `json:"customer_id"`
	CustomerName   string `json:"customer_name"`
	DepartmentID   *int64 `json:"department_id"`
	DepartmentName string `json:"department_name"`
	Kind           string `json:"kind"`
	KindLabel      string `json:"kind_label"`
	Revision       int    `json:"revision"`
	// SupersedesID・SupersedesNo は、この版が差し替えた前の版
	SupersedesID *int64 `json:"supersedes_id"`
	SupersedesNo string `json:"supersedes_no"`
	// SupersededByID・SupersededByNo は、この版を差し替えた新しい版
	SupersededByID *int64 `json:"superseded_by_id"`
	SupersededByNo string `json:"superseded_by_no"`
	IssuedOn       string `json:"issued_on"`
	Status         string `json:"status"`
	StatusLabel    string `json:"status_label"`
	Subject        string `json:"subject"`
	CustomerPONo   string `json:"customer_po_no"`
	CustomerPOOn   string `json:"customer_po_on"`
	DeliveryTerms  string `json:"delivery_terms"`
	PaymentTerms   string `json:"payment_terms"`
	Subtotal       int64  `json:"subtotal"`
	Discount       int64  `json:"discount"`
	TaxTotal       int64  `json:"tax_total"`
	Total          int64  `json:"total"`
	Note           string `json:"note"`
	IssuedAt       string `json:"issued_at"`
	CancelledAt    string `json:"cancelled_at"`
	CancelReason   string `json:"cancel_reason"`
	CreatedAt      string `json:"created_at"`
	Version        int    `json:"version"`
	// StampDutyNotice は、注文請書のときに画面へ出す印紙税の注意（空なら出さない）
	StampDutyNotice string          `json:"stamp_duty_notice,omitempty"`
	Frozen          *FrozenDocument `json:"frozen"`
	Actions         []Action        `json:"actions"`
}

// OrderAckSummary は、受注の画面に並べる受注書。
type OrderAckSummary struct {
	ID          int64  `json:"id"`
	AckNo       string `json:"ack_no"`
	Kind        string `json:"kind"`
	KindLabel   string `json:"kind_label"`
	Revision    int    `json:"revision"`
	IssuedOn    string `json:"issued_on"`
	Status      string `json:"status"`
	StatusLabel string `json:"status_label"`
	Total       int64  `json:"total"`
}

// OrderAckInput は受注書の発行の入力。
type OrderAckInput struct {
	RequestKey    string
	OrderID       int64
	Kind          string
	IssuedOn      string
	Subject       string
	CustomerPONo  string
	CustomerPOOn  string
	DeliveryTerms string
	PaymentTerms  string
	Note          string
}

// ---------------------------------------------------------------------------
// 発行・取消
// ---------------------------------------------------------------------------

// IssueOrderAck は受注書・注文請書を発行する（発行の時点で内容を固定する）。
//
// 同じ受注ですでに発行済みの版があれば、その版を「差し替え」にして、新しい版（第 n 版）を発行する。
func (s *Service) IssueOrderAck(ctx context.Context, in OrderAckInput, actor Actor) (id int64, replay bool, err error) {
	errs := map[string]string{}
	switch in.Kind {
	case AckConfirmation, AckAcceptance:
	default:
		errs["kind"] = "受注書と注文請書のどちらを出すかを選んでください。"
	}
	if in.IssuedOn == "" {
		in.IssuedOn = today()
	}
	if !isDate(in.IssuedOn) {
		errs["issued_on"] = "発行日を入力してください。"
	}
	if in.CustomerPOOn != "" && !isDate(in.CustomerPOOn) {
		errs["customer_po_on"] = "お客様の注文書の日付を「2026-09-16」の形で入力してください。"
	}
	if len([]rune(in.Note)) > 2000 {
		errs["note"] = "備考は 2000 文字までにしてください。"
	}
	if len(errs) > 0 {
		return 0, false, invalid(errs)
	}

	err = s.db.Tx(ctx, func(tx *sql.Tx) error {
		if existing, ok, err := lookupRequestKey(ctx, tx, in.RequestKey, "order_ack", actor.UserID); err != nil {
			return err
		} else if ok {
			id, replay = existing, true
			return nil
		}
		var (
			orderNo, orderedOn, status, subject string
			customerID                          int64
			dept                                sql.NullInt64
			t                                   Totals
		)
		err := tx.QueryRowContext(ctx, `SELECT order_no, ordered_on, status, subject, customer_id, department_id,
            subtotal, discount, tax_total, total FROM sales_order WHERE id = ? AND deleted_at IS NULL`, in.OrderID).
			Scan(&orderNo, &orderedOn, &status, &subject, &customerID, &dept, &t.Subtotal, &t.Discount, &t.TaxTotal, &t.Total)
		if errors.Is(err, sql.ErrNoRows) {
			return store.ErrNotFound
		}
		if err != nil {
			return err
		}
		if status == OrderCancelled {
			return stateError(CodeInvalidState, "取り消した受注では、"+AckKindLabel(in.Kind)+"を発行できません。",
				"受注の内容を確かめてください。")
		}
		if in.IssuedOn < orderedOn {
			return invalid(map[string]string{"issued_on": "発行日は、受注日（" + formatDateJP(orderedOn) + "）より前にできません。"})
		}
		var lines int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM order_line WHERE order_id = ?`, in.OrderID).Scan(&lines); err != nil {
			return err
		}
		if lines == 0 {
			return stateError(CodeInvalidState, "明細のない受注では、"+AckKindLabel(in.Kind)+"を発行できません。", "受注に明細を入れてください。")
		}

		// いまの版（発行済み）と、次の版の番号
		var prevID sql.NullInt64
		var prevNo string
		_ = tx.QueryRowContext(ctx, `SELECT id, ack_no FROM order_ack WHERE order_id = ? AND status = 'issued'
            AND deleted_at IS NULL ORDER BY revision DESC LIMIT 1`, in.OrderID).Scan(&prevID, &prevNo)
		var revision int
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(revision), 0) + 1 FROM order_ack WHERE order_id = ?`,
			in.OrderID).Scan(&revision); err != nil {
			return err
		}

		comp := LoadCompany(ctx, tx)
		on, _ := parseDocDate(in.IssuedOn)
		no, err := numbering.NextWithRetry(ctx, tx, numbering.CodeOrderAck, on, comp.FiscalStart)
		if err != nil {
			return err
		}
		if strings.TrimSpace(in.Subject) == "" {
			in.Subject = subject
		}
		now := timeutil.NowString()
		res, err := tx.ExecContext(ctx, `
            INSERT INTO order_ack
                (ack_no, order_id, customer_id, department_id, kind, revision, supersedes_id, issued_on, status,
                 subject, customer_po_no, customer_po_on, delivery_terms, payment_terms,
                 subtotal, discount, tax_total, total, note, issued_at, created_at, created_by, updated_at, updated_by)
            VALUES (?, ?, ?, ?, ?, ?, ?, ?, 'issued', ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			no, in.OrderID, customerID, dept, in.Kind, revision, nullableID(prevID), in.IssuedOn,
			strings.TrimSpace(in.Subject), strings.TrimSpace(in.CustomerPONo), in.CustomerPOOn,
			strings.TrimSpace(in.DeliveryTerms), strings.TrimSpace(in.PaymentTerms),
			t.Subtotal, t.Discount, t.TaxTotal, t.Total, strings.TrimSpace(in.Note), now, now, actor.UserID, now, actor.UserID)
		if err != nil {
			return translateDBError(err)
		}
		if id, err = res.LastInsertId(); err != nil {
			return err
		}
		// 前の版は「差し替え」にして、帳票どうしの関連（追記だけ）に残す
		if prevID.Valid {
			if _, err := tx.ExecContext(ctx, `UPDATE order_ack SET status = 'superseded', updated_at = ?, updated_by = ?,
                version = version + 1 WHERE id = ? AND status = 'issued'`, now, actor.UserID, prevID.Int64); err != nil {
				return err
			}
			if err := addDocumentLink(ctx, tx, DocOrderAck, id, "supersedes", DocOrderAck, prevID.Int64,
				"受注の内容が変わったため、新しい版を発行しました", actor.UserID); err != nil {
				return err
			}
		}
		if _, err := freezeIssued(ctx, tx, DocOrderAck, id, actor.UserID, false); err != nil {
			return err
		}
		if err := saveRequestKey(ctx, tx, in.RequestKey, "order_ack", id, actor.UserID); err != nil {
			return err
		}
		summary := fmt.Sprintf("%s %s（第%d版）を発行しました（受注 %s／税込 %s）",
			AckKindLabel(in.Kind), no, revision, orderNo, FormatYen(t.Total))
		if err := audit.Write(ctx, tx, actor.entry(audit.ActionCreate, "order_ack", id, summary,
			map[string]any{"order_id": in.OrderID, "order_no": orderNo, "kind": in.Kind, "revision": revision,
				"supersedes": prevNo, "total": t.Total})); err != nil {
			return err
		}
		return audit.Write(ctx, tx, actor.entry(audit.ActionUpdate, "sales_order", in.OrderID,
			fmt.Sprintf("受注 %s の%s %s（第%d版）を発行しました", orderNo, AckKindLabel(in.Kind), no, revision),
			map[string]any{"order_ack_id": id, "ack_no": no}))
	})
	return id, replay, err
}

// CancelOrderAck は受注書を取り消す（記録と、発行した時点の内容は残る）。
func (s *Service) CancelOrderAck(ctx context.Context, id int64, reason string, version int, actor Actor) error {
	if strings.TrimSpace(reason) == "" {
		return invalid(map[string]string{"reason": "取り消す理由を入力してください。"})
	}
	return s.db.Tx(ctx, func(tx *sql.Tx) error {
		var status, no, kind, orderNo string
		var orderID int64
		var v int
		err := tx.QueryRowContext(ctx, `SELECT a.status, a.ack_no, a.kind, a.order_id, so.order_no, a.version
            FROM order_ack a JOIN sales_order so ON so.id = a.order_id
            WHERE a.id = ? AND a.deleted_at IS NULL`, id).Scan(&status, &no, &kind, &orderID, &orderNo, &v)
		if errors.Is(err, sql.ErrNoRows) {
			return store.ErrNotFound
		}
		if err != nil {
			return err
		}
		if status == AckCancelled {
			return stateError(CodeAlreadyCancelled, "この"+AckKindLabel(kind)+"は、すでに取り消されています。", "")
		}
		if version != 0 && version != v {
			return store.ErrConflict
		}
		now := timeutil.NowString()
		res, err := tx.ExecContext(ctx, `UPDATE order_ack SET status = 'cancelled', cancelled_at = ?, cancel_reason = ?,
            updated_at = ?, updated_by = ?, version = version + 1 WHERE id = ? AND status <> 'cancelled'`,
			now, strings.TrimSpace(reason), now, actor.UserID, id)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return stateError(CodeAlreadyCancelled, "この"+AckKindLabel(kind)+"は、すでに取り消されています。", "")
		}
		return audit.Write(ctx, tx, actor.entry(audit.ActionUpdate, "order_ack", id,
			AckKindLabel(kind)+" "+no+" を取り消しました（受注 "+orderNo+"）", map[string]any{"reason": reason}))
	})
}

// ---------------------------------------------------------------------------
// 読む
// ---------------------------------------------------------------------------

// OrderAckOrderID は、受注書の元の受注の ID を返す（見てよいかを元の受注で決めるため）。
func (s *Service) OrderAckOrderID(ctx context.Context, id int64) (int64, error) {
	var orderID int64
	err := s.db.Read().QueryRowContext(ctx, `SELECT order_id FROM order_ack WHERE id = ? AND deleted_at IS NULL`, id).Scan(&orderID)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, store.ErrNotFound
	}
	return orderID, err
}

// GetOrderAck は受注書を、発行した時点の内容つきで返す。
func (s *Service) GetOrderAck(ctx context.Context, id int64) (*OrderAck, error) {
	q := s.db.Read()
	var a OrderAck
	err := q.QueryRowContext(ctx, `
        SELECT a.id, a.ack_no, a.order_id, so.order_no, a.customer_id, c.name, a.department_id, COALESCE(dp.name, ''),
               a.kind, a.revision, a.supersedes_id, COALESCE(prev.ack_no, ''), a.issued_on, a.status, a.subject,
               a.customer_po_no, a.customer_po_on, a.delivery_terms, a.payment_terms,
               a.subtotal, a.discount, a.tax_total, a.total, a.note,
               COALESCE(a.issued_at, ''), COALESCE(a.cancelled_at, ''), a.cancel_reason, a.created_at, a.version,
               (SELECT nx.id FROM order_ack nx WHERE nx.supersedes_id = a.id AND nx.deleted_at IS NULL ORDER BY nx.id LIMIT 1),
               COALESCE((SELECT nx.ack_no FROM order_ack nx WHERE nx.supersedes_id = a.id AND nx.deleted_at IS NULL ORDER BY nx.id LIMIT 1), '')
        FROM order_ack a
        JOIN sales_order so ON so.id = a.order_id
        JOIN customer c ON c.id = a.customer_id
        LEFT JOIN department dp ON dp.id = a.department_id
        LEFT JOIN order_ack prev ON prev.id = a.supersedes_id
        WHERE a.id = ? AND a.deleted_at IS NULL`, id).
		Scan(&a.ID, &a.AckNo, &a.OrderID, &a.OrderNo, &a.CustomerID, &a.CustomerName, &a.DepartmentID, &a.DepartmentName,
			&a.Kind, &a.Revision, &a.SupersedesID, &a.SupersedesNo, &a.IssuedOn, &a.Status, &a.Subject,
			&a.CustomerPONo, &a.CustomerPOOn, &a.DeliveryTerms, &a.PaymentTerms,
			&a.Subtotal, &a.Discount, &a.TaxTotal, &a.Total, &a.Note,
			&a.IssuedAt, &a.CancelledAt, &a.CancelReason, &a.CreatedAt, &a.Version,
			&a.SupersededByID, &a.SupersededByNo)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, store.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	a.KindLabel, a.StatusLabel = AckKindLabel(a.Kind), AckStatusLabel(a.Status)
	if a.Kind == AckAcceptance {
		a.StampDutyNotice = StampDutyNotice
	}
	a.Actions = orderAckActions(a)
	if a.Frozen, err = frozenView(ctx, q, DocOrderAck, id, a.IssuedAt != ""); err != nil {
		return nil, err
	}
	if a.Frozen != nil {
		a.Frozen.Print = newPrintView(orderAckDocument(&a, a.Frozen.Snapshot, a.Frozen))
	}
	return &a, nil
}

// OrderAcksOfOrder は、受注に対して発行した受注書（取り消した版・旧版を含む）を返す。
func OrderAcksOfOrder(ctx context.Context, q store.Queryer, orderID int64) ([]OrderAckSummary, error) {
	rows, err := q.QueryContext(ctx, `SELECT id, ack_no, kind, revision, issued_on, status, total
        FROM order_ack WHERE order_id = ? AND deleted_at IS NULL ORDER BY revision, id`, orderID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []OrderAckSummary{}
	for rows.Next() {
		var a OrderAckSummary
		if err := rows.Scan(&a.ID, &a.AckNo, &a.Kind, &a.Revision, &a.IssuedOn, &a.Status, &a.Total); err != nil {
			return nil, err
		}
		a.KindLabel, a.StatusLabel = AckKindLabel(a.Kind), AckStatusLabel(a.Status)
		out = append(out, a)
	}
	return out, rows.Err()
}

// OrderAckDocument は受注書の帳票（PDF・Excel の元）を返す。発行した時点で固定した内容から作る。
func (s *Service) OrderAckDocument(ctx context.Context, id int64) (*printdoc.Document, error) {
	a, err := s.GetOrderAck(ctx, id)
	if err != nil {
		return nil, err
	}
	if a.Frozen != nil && a.Frozen.Print != nil {
		return a.Frozen.Print.Document, nil
	}
	snap, err := buildOrderAckSnapshot(ctx, s.db.Read(), id)
	if err != nil {
		return nil, err
	}
	return orderAckDocument(a, snap, nil), nil
}

func orderAckDocument(a *OrderAck, snap *Snapshot, frozen *FrozenDocument) *printdoc.Document {
	d := snap.PrintDocument()
	switch a.Status {
	case AckCancelled:
		d.Stamp = "取消"
		d.StampNote = strings.TrimSpace("取消日 " + jstDate(a.CancelledAt) + "　理由: " + a.CancelReason)
	case AckSuperseded:
		d.Stamp = "旧版"
		if a.SupersededByNo != "" {
			d.StampNote = "新しい版があります（" + a.SupersededByNo + "）"
		}
	}
	frozenFooter(d, frozen)
	return d
}

func orderAckActions(a OrderAck) []Action {
	list := []Action{{Key: "pdf", Label: "PDFで見る・印刷する", Primary: a.Status == AckIssued}, {Key: "excel", Label: "Excelで保存する"}}
	if a.Status != AckCancelled {
		list = append(list, Action{Key: "cancel", Label: AckKindLabel(a.Kind) + "を取り消す", Variant: "danger",
			Hint: "取り消した記録と、発行した時点の内容は残ります。出し直すときは、受注の画面からもう一度発行します。"})
	}
	list = append(list, Action{Key: "open_order", Label: "受注を開く", Link: fmt.Sprintf("/orders/%d", a.OrderID)})
	return list
}

// nullableID は、NULL かもしれない ID を SQL に渡す値にする。
func nullableID(v sql.NullInt64) any {
	if !v.Valid {
		return nil
	}
	return v.Int64
}
