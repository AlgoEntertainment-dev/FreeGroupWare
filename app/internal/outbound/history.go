package outbound

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"gyomu/app/internal/store"
)

// HistoryItem は、送った（送ろうとした）1 通の記録。
type HistoryItem struct {
	ID      int64  `json:"id"`
	Purpose string `json:"purpose"`
	DocType string `json:"doc_type"`
	DocID   int64  `json:"doc_id"`
	DocNo   string `json:"doc_no"`
	// SnapshotSHA256 は、添付した帳票の版（発行の時点で固定した写しの SHA-256）
	SnapshotSHA256   string `json:"snapshot_sha256"`
	AttachmentName   string `json:"attachment_name"`
	AttachmentBytes  int64  `json:"attachment_bytes"`
	AttachmentSHA256 string `json:"attachment_sha256"`
	CustomerID       int64  `json:"customer_id"`
	CustomerName     string `json:"customer_name"`
	To               string `json:"to"`
	// CustomerAddress は、送った時点でお客様に登録してあった宛先
	CustomerAddress string `json:"customer_address"`
	Subject         string `json:"subject"`
	Body            string `json:"body"`
	Transport       string `json:"transport"`
	FromAddress     string `json:"from_address"`
	Status          string `json:"status"`
	StatusLabel     string `json:"status_label"`
	ErrorText       string `json:"error_text"`
	SentAt          string `json:"sent_at"`
	CreatedAt       string `json:"created_at"`
	CreatedBy       string `json:"created_by"`
	ResendOf        int64  `json:"resend_of"`
}

// StatusLabelOf は、結果の表示名。
func StatusLabelOf(status string) string {
	switch status {
	case StatusSent:
		return "送信済み"
	case StatusFailed:
		return "失敗"
	default:
		return "送信中"
	}
}

// HistoryFilter は、送信履歴の絞り込み。
type HistoryFilter struct {
	Purpose  string
	DocType  string
	DocID    int64
	Customer int64
	Status   string
	// Address は宛先（一部でも当たる）
	Address string
	Limit   int
	Offset  int
}

// History は、送信履歴を新しい順に返す。
func (s *Service) History(ctx context.Context, f HistoryFilter) ([]HistoryItem, error) {
	where := []string{"1=1"}
	args := []any{}
	if f.Purpose != "" {
		where = append(where, "m.purpose = ?")
		args = append(args, f.Purpose)
	}
	if f.DocType != "" {
		where = append(where, "m.doc_type = ?")
		args = append(args, f.DocType)
	}
	if f.DocID > 0 {
		where = append(where, "m.doc_id = ?")
		args = append(args, f.DocID)
	}
	if f.Customer > 0 {
		where = append(where, "m.customer_id = ?")
		args = append(args, f.Customer)
	}
	if f.Status != "" {
		where = append(where, "m.status = ?")
		args = append(args, f.Status)
	}
	if a := strings.TrimSpace(strings.ToLower(f.Address)); a != "" {
		where = append(where, "m.to_address LIKE ?")
		args = append(args, "%"+a+"%")
	}
	limit := f.Limit
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := s.db.Read().QueryContext(ctx, `
        SELECT m.id, m.purpose, m.doc_type, COALESCE(m.doc_id, 0), m.doc_no, m.snapshot_sha256,
               m.attachment_name, m.attachment_bytes, m.attachment_sha256,
               COALESCE(m.customer_id, 0), COALESCE(c.name, ''), m.to_address, m.customer_address,
               m.subject, m.body, m.transport, m.from_address, m.status, m.error_text,
               COALESCE(m.sent_at, ''), m.created_at, COALESCE(u.display_name, ''), COALESCE(m.resend_of, 0)
        FROM outbound_message m
        LEFT JOIN customer c ON c.id = m.customer_id
        LEFT JOIN app_user u ON u.id = m.created_by
        WHERE `+strings.Join(where, " AND ")+`
        ORDER BY m.id DESC LIMIT ? OFFSET ?`, append(args, limit, f.Offset)...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	list := []HistoryItem{}
	for rows.Next() {
		var h HistoryItem
		if err := rows.Scan(&h.ID, &h.Purpose, &h.DocType, &h.DocID, &h.DocNo, &h.SnapshotSHA256,
			&h.AttachmentName, &h.AttachmentBytes, &h.AttachmentSHA256,
			&h.CustomerID, &h.CustomerName, &h.To, &h.CustomerAddress,
			&h.Subject, &h.Body, &h.Transport, &h.FromAddress, &h.Status, &h.ErrorText,
			&h.SentAt, &h.CreatedAt, &h.CreatedBy, &h.ResendOf); err != nil {
			return nil, err
		}
		h.StatusLabel = StatusLabelOf(h.Status)
		list = append(list, h)
	}
	return list, rows.Err()
}

// Message は、送信履歴の 1 件を返す。
func (s *Service) Message(ctx context.Context, id int64) (*HistoryItem, error) {
	var h HistoryItem
	err := s.db.Read().QueryRowContext(ctx, `
        SELECT m.id, m.purpose, m.doc_type, COALESCE(m.doc_id, 0), m.doc_no, m.snapshot_sha256,
               m.attachment_name, m.attachment_bytes, m.attachment_sha256,
               COALESCE(m.customer_id, 0), COALESCE(c.name, ''), m.to_address, m.customer_address,
               m.subject, m.body, m.transport, m.from_address, m.status, m.error_text,
               COALESCE(m.sent_at, ''), m.created_at, COALESCE(u.display_name, ''), COALESCE(m.resend_of, 0)
        FROM outbound_message m
        LEFT JOIN customer c ON c.id = m.customer_id
        LEFT JOIN app_user u ON u.id = m.created_by
        WHERE m.id = ?`, id).
		Scan(&h.ID, &h.Purpose, &h.DocType, &h.DocID, &h.DocNo, &h.SnapshotSHA256,
			&h.AttachmentName, &h.AttachmentBytes, &h.AttachmentSHA256,
			&h.CustomerID, &h.CustomerName, &h.To, &h.CustomerAddress,
			&h.Subject, &h.Body, &h.Transport, &h.FromAddress, &h.Status, &h.ErrorText,
			&h.SentAt, &h.CreatedAt, &h.CreatedBy, &h.ResendOf)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, store.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	h.StatusLabel = StatusLabelOf(h.Status)
	return &h, nil
}

// AddressChange は、宛先を変えて送ったこと 1 件。
type AddressChange struct {
	ID          int64  `json:"id"`
	CustomerID  int64  `json:"customer_id"`
	MessageID   int64  `json:"message_id"`
	DocType     string `json:"doc_type"`
	DocID       int64  `json:"doc_id"`
	FromAddress string `json:"from_address"`
	ToAddress   string `json:"to_address"`
	Reason      string `json:"reason"`
	CreatedAt   string `json:"created_at"`
	CreatedBy   string `json:"created_by"`
}

// AddressChanges は、宛先変更履歴を新しい順に返す（お客様を指定すると、その分だけ）。
func (s *Service) AddressChanges(ctx context.Context, customerID int64, limit int) ([]AddressChange, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	where, args := "1=1", []any{}
	if customerID > 0 {
		where, args = "a.customer_id = ?", []any{customerID}
	}
	rows, err := s.db.Read().QueryContext(ctx, `
        SELECT a.id, COALESCE(a.customer_id, 0), COALESCE(a.message_id, 0), a.doc_type, COALESCE(a.doc_id, 0),
               a.from_address, a.to_address, a.reason, a.created_at, COALESCE(u.display_name, '')
        FROM outbound_address_change a
        LEFT JOIN app_user u ON u.id = a.created_by
        WHERE `+where+`
        ORDER BY a.id DESC LIMIT ?`, append(args, limit)...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	list := []AddressChange{}
	for rows.Next() {
		var c AddressChange
		if err := rows.Scan(&c.ID, &c.CustomerID, &c.MessageID, &c.DocType, &c.DocID,
			&c.FromAddress, &c.ToAddress, &c.Reason, &c.CreatedAt, &c.CreatedBy); err != nil {
			return nil, err
		}
		list = append(list, c)
	}
	return list, rows.Err()
}
