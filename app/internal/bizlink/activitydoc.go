package bizlink

// 営業の活動記録（営業日報の明細の実体）と、見積・受注を結ぶ（2026-09-25 の持ち主の指示 §4-④）。
//
// 型は「**結ぶ**」。**値は写さない。**
//
//	見積の金額を日報へ写したりしない。結びは「たどれる」だけで、
//	どちらかを直しても、もう一方は変わらない。
//
// **結ぶ先は、日報の明細ではなく顧客の活動記録。**
// 日報を保存し直すと明細は作り直される（id が変わる）が、活動記録は作り直されない。
// 活動記録に結べば、日報を直しても結びが切れない。
//
// **同じものを二度結ばない。**すでに結んであれば「結び済み」を返し、増やさない。

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"gyomu/app/internal/audit"
	"gyomu/app/internal/biz"
	"gyomu/app/internal/store"
	"gyomu/app/internal/timeutil"
)

// 結べる書類の種類。
const (
	DocQuote = "quote"
	DocOrder = "order"
)

// ActivityDoc は、活動記録に結んだ書類 1 件。
type ActivityDoc struct {
	ID         int64  `json:"id"`
	ActivityID int64  `json:"activity_id"`
	DocType    string `json:"doc_type"`
	DocLabel   string `json:"doc_label"`
	DocID      int64  `json:"doc_id"`
	DocNo      string `json:"doc_no"`
	Subject    string `json:"subject"`
	DocDate    string `json:"doc_date"`
	Status     string `json:"status"`
	StatusName string `json:"status_label"`
	Total      int64  `json:"total"`
	// Path は画面の行き先（/quotes/12 など）
	Path string `json:"path"`
}

// ActivityInfo は、書類の側から見た「元になった営業の記録」。
type ActivityInfo struct {
	ActivityID   int64  `json:"activity_id"`
	OccurredOn   string `json:"occurred_on"`
	Summary      string `json:"summary"`
	CustomerID   int64  `json:"customer_id"`
	CustomerName string `json:"customer_name"`
	EmployeeName string `json:"employee_name"`
	// ReportID は、その活動記録が営業日報から作られたときの日報（無ければ 0）
	ReportID int64 `json:"report_id"`
}

var docLabels = map[string]string{DocQuote: "見積", DocOrder: "受注"}

var quoteStatus = map[string]string{
	"draft": "作成中", "pending": "承認待ち", "confirmed": "確定", "lost": "失注", "expired": "期限切れ",
}
var orderStatus = map[string]string{
	"open": "受注済", "delivering": "納品中", "delivered": "納品完了", "closed": "完了", "cancelled": "取消",
}

// DocsOfActivity は、その活動記録に結んだ見積・受注を返す。
func (s *Service) DocsOfActivity(ctx context.Context, activityID int64) ([]ActivityDoc, error) {
	rows, err := s.db.Read().QueryContext(ctx, `
        SELECT l.id, l.activity_id, l.doc_type, l.doc_id,
               COALESCE(q.quote_no, o.order_no, ''),
               COALESCE(q.subject, o.subject, ''),
               COALESCE(q.quoted_on, o.ordered_on, ''),
               COALESCE(q.status, o.status, ''),
               COALESCE(q.total, o.total, 0)
          FROM activity_doc_link l
          LEFT JOIN quote q       ON l.doc_type = 'quote' AND q.id = l.doc_id AND q.deleted_at IS NULL
          LEFT JOIN sales_order o ON l.doc_type = 'order' AND o.id = l.doc_id AND o.deleted_at IS NULL
         WHERE l.activity_id = ?
         ORDER BY l.id`, activityID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []ActivityDoc{}
	for rows.Next() {
		var d ActivityDoc
		if err := rows.Scan(&d.ID, &d.ActivityID, &d.DocType, &d.DocID,
			&d.DocNo, &d.Subject, &d.DocDate, &d.Status, &d.Total); err != nil {
			return nil, err
		}
		if d.DocNo == "" {
			continue // 元の書類が消えている（結びだけ残っても見せない）
		}
		out = append(out, decorate(d))
	}
	return out, rows.Err()
}

func decorate(d ActivityDoc) ActivityDoc {
	d.DocLabel = docLabels[d.DocType]
	switch d.DocType {
	case DocQuote:
		d.StatusName, d.Path = quoteStatus[d.Status], "/quotes/"
	case DocOrder:
		d.StatusName, d.Path = orderStatus[d.Status], "/orders/"
	}
	d.Path += itoa(d.DocID)
	return d
}

func itoa(v int64) string {
	if v == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	for v > 0 {
		i--
		b[i] = byte('0' + v%10)
		v /= 10
	}
	return string(b[i:])
}

// ActivitiesOfDoc は、その見積・受注に結んだ営業の記録を返す。
func (s *Service) ActivitiesOfDoc(ctx context.Context, docType string, docID int64) ([]ActivityInfo, error) {
	rows, err := s.db.Read().QueryContext(ctx, `
        SELECT a.id, a.occurred_on, a.summary, a.customer_id, COALESCE(c.name,''),
               COALESCE(e.last_name || ' ' || e.first_name, ''),
               COALESCE((SELECT re.report_id FROM sales_report_entry re WHERE re.id = a.report_entry_id), 0)
          FROM activity_doc_link l
          JOIN customer_activity a ON a.id = l.activity_id AND a.deleted_at IS NULL
          LEFT JOIN customer c ON c.id = a.customer_id
          LEFT JOIN employee e ON e.id = a.employee_id
         WHERE l.doc_type = ? AND l.doc_id = ?
         ORDER BY a.occurred_on DESC, a.id DESC`, docType, docID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []ActivityInfo{}
	for rows.Next() {
		var a ActivityInfo
		if err := rows.Scan(&a.ActivityID, &a.OccurredOn, &a.Summary, &a.CustomerID,
			&a.CustomerName, &a.EmployeeName, &a.ReportID); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// LinkDoc は、活動記録と書類を結ぶ。
//
// すでに結んであれば、何も足さずに created=false を返す（押し直しても増えない）。
// 相手の顧客が違うときは断る（別の会社の書類を結ばない）。
func (s *Service) LinkDoc(ctx context.Context, activityID int64, docType string, docID int64,
	actor biz.Actor) (created bool, err error) {

	docType = strings.TrimSpace(docType)
	if docType != DocQuote && docType != DocOrder {
		return false, biz.InvalidField("doc_type", "結べるのは見積と受注だけです。")
	}
	err = s.db.Tx(ctx, func(tx *sql.Tx) error {
		var actCustomer int64
		switch e := tx.QueryRowContext(ctx,
			`SELECT customer_id FROM customer_activity WHERE id = ? AND deleted_at IS NULL`, activityID).
			Scan(&actCustomer); {
		case errors.Is(e, sql.ErrNoRows):
			return store.ErrNotFound
		case e != nil:
			return e
		}

		var docCustomer int64
		var docNo string
		q := `SELECT customer_id, quote_no FROM quote WHERE id = ? AND deleted_at IS NULL`
		if docType == DocOrder {
			q = `SELECT customer_id, order_no FROM sales_order WHERE id = ? AND deleted_at IS NULL`
		}
		switch e := tx.QueryRowContext(ctx, q, docID).Scan(&docCustomer, &docNo); {
		case errors.Is(e, sql.ErrNoRows):
			return biz.InvalidField("doc_id", "結ぼうとした書類が見つかりません。画面を読み込み直してください。")
		case e != nil:
			return e
		}
		if docCustomer != actCustomer {
			return biz.InvalidField("doc_id",
				"その書類は、この記録の顧客のものではありません。同じ顧客の見積・受注だけ結べます。")
		}

		// すでに結んであれば足さない
		var n int
		if e := tx.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM activity_doc_link WHERE activity_id = ? AND doc_type = ? AND doc_id = ?`,
			activityID, docType, docID).Scan(&n); e != nil {
			return e
		}
		if n > 0 {
			return nil
		}
		now := timeutil.NowString()
		if _, e := tx.ExecContext(ctx, `
            INSERT INTO activity_doc_link (activity_id, doc_type, doc_id, created_at, created_by)
            VALUES (?,?,?,?,?)`, activityID, docType, docID, now, actor.UserID); e != nil {
			return e
		}
		created = true
		return audit.Write(ctx, tx, actor.Entry(audit.ActionUpdate, "customer_activity", activityID,
			"営業の記録に"+docLabels[docType]+" "+docNo+" を結びました", nil))
	})
	return created, err
}

// UnlinkDoc は結びを外す（**書類も記録も消さない**）。
func (s *Service) UnlinkDoc(ctx context.Context, linkID int64, actor biz.Actor) error {
	return s.db.Tx(ctx, func(tx *sql.Tx) error {
		var activityID, docID int64
		var docType string
		switch e := tx.QueryRowContext(ctx,
			`SELECT activity_id, doc_type, doc_id FROM activity_doc_link WHERE id = ?`, linkID).
			Scan(&activityID, &docType, &docID); {
		case errors.Is(e, sql.ErrNoRows):
			return store.ErrNotFound
		case e != nil:
			return e
		}
		if _, e := tx.ExecContext(ctx, `DELETE FROM activity_doc_link WHERE id = ?`, linkID); e != nil {
			return e
		}
		return audit.Write(ctx, tx, actor.Entry(audit.ActionUpdate, "customer_activity", activityID,
			"営業の記録から"+docLabels[docType]+"の結びを外しました（書類は残ります）", nil))
	})
}

// DocCandidate は、結ぶ相手として選べる書類。
type DocCandidate struct {
	DocType    string `json:"doc_type"`
	DocLabel   string `json:"doc_label"`
	DocID      int64  `json:"doc_id"`
	DocNo      string `json:"doc_no"`
	Subject    string `json:"subject"`
	DocDate    string `json:"doc_date"`
	StatusName string `json:"status_label"`
	Total      int64  `json:"total"`
	// Linked は、この活動記録にもう結んであるか（画面に「結び済み」と出す）
	Linked bool `json:"linked"`
}

// ActivityCustomer は、その活動記録のお客様（見積を作る画面へ渡すため）。
func (s *Service) ActivityCustomer(ctx context.Context, activityID int64) (int64, string, string, error) {
	var id int64
	var name, summary string
	switch err := s.db.Read().QueryRowContext(ctx, `
        SELECT a.customer_id, COALESCE(c.name, ''), a.summary
          FROM customer_activity a LEFT JOIN customer c ON c.id = a.customer_id
         WHERE a.id = ? AND a.deleted_at IS NULL`, activityID).Scan(&id, &name, &summary); {
	case errors.Is(err, sql.ErrNoRows):
		return 0, "", "", store.ErrNotFound
	case err != nil:
		return 0, "", "", err
	}
	return id, name, summary, nil
}

// DocCandidates は、その活動記録の顧客の見積・受注を、新しい順に返す。
func (s *Service) DocCandidates(ctx context.Context, activityID int64) ([]DocCandidate, error) {
	q := s.db.Read()
	var customerID int64
	switch err := q.QueryRowContext(ctx,
		`SELECT customer_id FROM customer_activity WHERE id = ? AND deleted_at IS NULL`, activityID).
		Scan(&customerID); {
	case errors.Is(err, sql.ErrNoRows):
		return nil, store.ErrNotFound
	case err != nil:
		return nil, err
	}

	rows, err := q.QueryContext(ctx, `
        SELECT 'quote', id, quote_no, subject, quoted_on, status, total,
               EXISTS(SELECT 1 FROM activity_doc_link l
                       WHERE l.activity_id = ? AND l.doc_type = 'quote' AND l.doc_id = quote.id)
          FROM quote WHERE customer_id = ? AND deleted_at IS NULL
        UNION ALL
        SELECT 'order', id, order_no, subject, ordered_on, status, total,
               EXISTS(SELECT 1 FROM activity_doc_link l
                       WHERE l.activity_id = ? AND l.doc_type = 'order' AND l.doc_id = sales_order.id)
          FROM sales_order WHERE customer_id = ? AND deleted_at IS NULL
         ORDER BY 5 DESC, 2 DESC
         LIMIT 100`, activityID, customerID, activityID, customerID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []DocCandidate{}
	for rows.Next() {
		var c DocCandidate
		var status string
		if err := rows.Scan(&c.DocType, &c.DocID, &c.DocNo, &c.Subject, &c.DocDate,
			&status, &c.Total, &c.Linked); err != nil {
			return nil, err
		}
		c.DocLabel = docLabels[c.DocType]
		if c.DocType == DocQuote {
			c.StatusName = quoteStatus[status]
		} else {
			c.StatusName = orderStatus[status]
		}
		out = append(out, c)
	}
	return out, rows.Err()
}
