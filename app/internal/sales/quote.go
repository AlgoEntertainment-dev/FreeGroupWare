package sales

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"gyomu/app/internal/approval"
	"gyomu/app/internal/audit"
	"gyomu/app/internal/numbering"
	"gyomu/app/internal/salesscope"
	"gyomu/app/internal/store"
	"gyomu/app/internal/timeutil"
)

// 見積の状態。
const (
	QuoteDraft     = "draft"
	QuotePending   = "pending"
	QuoteConfirmed = "confirmed"
	QuoteLost      = "lost"
	QuoteExpired   = "expired"
)

// QuoteStatusLabel は見積の状態の表示名を返す。
func QuoteStatusLabel(s string) string {
	switch s {
	case QuoteDraft:
		return "作成中"
	case QuotePending:
		return "承認待ち"
	case QuoteConfirmed:
		return "確定"
	case QuoteLost:
		return "失注"
	case QuoteExpired:
		return "期限切れ"
	default:
		return s
	}
}

// Quote は見積。
type Quote struct {
	ID              int64  `json:"id"`
	QuoteNo         string `json:"quote_no"`
	CustomerID      int64  `json:"customer_id"`
	CustomerName    string `json:"customer_name"`
	ContactID       *int64 `json:"contact_id"`
	ContactName     string `json:"contact_name"`
	Subject         string `json:"subject"`
	QuotedOn        string `json:"quoted_on"`
	ValidUntil      string `json:"valid_until"`
	Status          string `json:"status"`
	StatusLabel     string `json:"status_label"`
	Revision        int    `json:"revision"`
	ParentQuoteID   *int64 `json:"parent_quote_id"`
	ParentQuoteNo   string `json:"parent_quote_no"`
	Superseded      bool   `json:"superseded"`
	NewerQuoteID    *int64 `json:"newer_quote_id"`
	NewerQuoteNo    string `json:"newer_quote_no"`
	StaffEmployeeID *int64 `json:"staff_employee_id"`
	StaffName       string `json:"staff_name"`
	DepartmentID    *int64 `json:"department_id"`
	DepartmentName  string `json:"department_name"`
	Subtotal        int64  `json:"subtotal"`
	Discount        int64  `json:"discount"`
	TaxTotal        int64  `json:"tax_total"`
	Total           int64  `json:"total"`
	Note            string `json:"note"`
	InternalNote    string `json:"internal_note"`
	LostReason      string `json:"lost_reason"`
	ConfirmedAt     string `json:"confirmed_at"`
	CreatedAt       string `json:"created_at"`
	UpdatedAt       string `json:"updated_at"`
	Version         int    `json:"version"`
	OrderID         *int64 `json:"order_id"`
	OrderNo         string `json:"order_no"`
	// OrderHidden は、受注済みだが、見る人がその受注を見てよくないため order_id・order_no を空にしたこと
	OrderHidden      bool             `json:"order_hidden"`
	Lines            []DocLine        `json:"lines"`
	TaxRows          []TaxRow         `json:"tax_rows"`
	ApprovalRequired bool             `json:"approval_required"`
	Approval         *ApprovalSummary `json:"approval"`
	Flow             []FlowStage      `json:"flow"`
	Actions          []Action         `json:"actions"`
	// Frozen は、確定した見積書の内容（確定の時点で固定したもの・固定する前に確定したもの）。確定していなければ nil
	Frozen *FrozenDocument `json:"frozen"`
}

// QuoteFilter は見積一覧の絞り込み条件。
type QuoteFilter struct {
	Status     string
	Keyword    string
	CustomerID int64
	// DepartmentID は担当部署での絞り込み（0 は指定なし、-1 は全社共通だけ）
	DepartmentID int64
	From         string
	To           string
	Limit        int
	Offset       int
	// Sort は並べ替えの指定（QuoteSort の項目。ゼロ値はいつもの並び順）
	Sort SortSpec
	// Access は見られる範囲（ゼロ値は何も返さない）
	Access salesscope.Access
	// Links は、一覧に載せる受注の番号・ID を見てよい範囲（Order を使う）。範囲の外の受注は order_id を null・
	// order_no を空にして order_hidden を true にする。nil なら限らない（業務の内部処理・テスト用。画面へ返すときは必ず渡す）
	Links *LinkAccess
}

// QuoteInput は見積の作成・変更の入力。
type QuoteInput struct {
	ID              int64
	RequestKey      string
	CustomerID      int64
	ContactID       *int64
	Subject         string
	QuotedOn        string
	ValidUntil      string
	StaffEmployeeID *int64
	// DepartmentID は担当部署（nil は全社共通）。DepartmentSet が false なら、
	// 作成では担当者・操作した人の部署を使い、変更では今の担当部署のままにする
	DepartmentID  *int64
	DepartmentSet bool
	Discount      int64
	Note          string
	InternalNote  string
	Lines         []DocLine
	Version       int
}

// ListQuotes は見積の一覧を返す（明細は含めない）。
func (s *Service) ListQuotes(ctx context.Context, f QuoteFilter) ([]Quote, int, error) {
	scope, scopeArgs := f.Access.Clause(salesscope.Quote, "q")
	where := []string{"q.deleted_at IS NULL", scope}
	args := append([]any{}, scopeArgs...)
	if f.Status != "" {
		where = append(where, "q.status = ?")
		args = append(args, f.Status)
	}
	if f.CustomerID > 0 {
		where = append(where, "q.customer_id = ?")
		args = append(args, f.CustomerID)
	}
	switch {
	case f.DepartmentID > 0:
		where = append(where, "q.department_id = ?")
		args = append(args, f.DepartmentID)
	case f.DepartmentID < 0:
		where = append(where, "q.department_id IS NULL")
	}
	if kw := strings.TrimSpace(f.Keyword); kw != "" {
		where = append(where, "(q.quote_no LIKE ? OR q.subject LIKE ? OR c.name LIKE ? OR c.name_kana LIKE ?)")
		like := "%" + kw + "%"
		args = append(args, like, like, like, like)
	}
	if f.From != "" {
		where = append(where, "q.quoted_on >= ?")
		args = append(args, f.From)
	}
	if f.To != "" {
		where = append(where, "q.quoted_on <= ?")
		args = append(args, f.To)
	}
	clause := strings.Join(where, " AND ")

	q := s.db.Read()
	var total int
	if err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM quote q JOIN customer c ON c.id = q.customer_id WHERE `+clause,
		args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	limit, offset := normalizePage(f.Limit, f.Offset)

	// 受注の番号・ID は、受注を見てよい行だけ（f.Links の範囲）。受注済みかどうか（状態の表示）は、見る人によらず出す
	orderScope, orderArgs := "1=1", []any(nil)
	if f.Links != nil {
		orderScope, orderArgs = f.Links.Order.Clause(salesscope.Order, "so")
	}
	selArgs := append(append([]any{}, orderArgs...), orderArgs...)
	rows, err := q.QueryContext(ctx, `
        SELECT q.id, q.quote_no, q.customer_id, c.name, q.subject, q.quoted_on, COALESCE(q.valid_until, ''),
               q.status, q.revision, q.subtotal, q.discount, q.tax_total, q.total,
               q.staff_employee_id, COALESCE(e.last_name || ' ' || e.first_name, ''),
               q.department_id, COALESCE(dp.name, ''),
               q.updated_at, q.version,
               (SELECT so.id FROM sales_order so WHERE so.source_quote_id = q.id
                  AND so.status <> 'cancelled' AND so.deleted_at IS NULL AND `+orderScope+` ORDER BY so.id DESC LIMIT 1),
               COALESCE((SELECT so.order_no FROM sales_order so WHERE so.source_quote_id = q.id
                  AND so.status <> 'cancelled' AND so.deleted_at IS NULL AND `+orderScope+` ORDER BY so.id DESC LIMIT 1), ''),
               EXISTS (SELECT 1 FROM sales_order so WHERE so.source_quote_id = q.id
                  AND so.status <> 'cancelled' AND so.deleted_at IS NULL),
               (SELECT ch.id FROM quote ch WHERE ch.parent_quote_id = q.id AND ch.deleted_at IS NULL
                  ORDER BY ch.id DESC LIMIT 1)
        FROM quote q
        JOIN customer c ON c.id = q.customer_id
        LEFT JOIN employee e ON e.id = q.staff_employee_id
        LEFT JOIN department dp ON dp.id = q.department_id
        WHERE `+clause+`
        ORDER BY `+QuoteSort.OrderBy(f.Sort)+`
        LIMIT ? OFFSET ?`, append(append(selArgs, args...), limit, offset)...)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = rows.Close() }()

	list := []Quote{}
	for rows.Next() {
		var x Quote
		var converted bool
		if err := rows.Scan(&x.ID, &x.QuoteNo, &x.CustomerID, &x.CustomerName, &x.Subject, &x.QuotedOn, &x.ValidUntil,
			&x.Status, &x.Revision, &x.Subtotal, &x.Discount, &x.TaxTotal, &x.Total,
			&x.StaffEmployeeID, &x.StaffName, &x.DepartmentID, &x.DepartmentName, &x.UpdatedAt, &x.Version,
			&x.OrderID, &x.OrderNo, &converted, &x.NewerQuoteID); err != nil {
			return nil, 0, err
		}
		x.OrderHidden = converted && x.OrderID == nil
		x.Superseded = x.NewerQuoteID != nil
		x.StatusLabel = quoteDisplayLabel(x)
		list = append(list, x)
	}
	return list, total, rows.Err()
}

func quoteDisplayLabel(x Quote) string {
	switch {
	case x.OrderID != nil || x.OrderHidden:
		return "受注済み"
	case x.Superseded:
		return QuoteStatusLabel(x.Status) + "（改訂済み）"
	}
	return QuoteStatusLabel(x.Status)
}

// GetQuote は見積を明細・承認状況・次にできる操作つきで返す。
func (s *Service) GetQuote(ctx context.Context, id int64) (*Quote, error) {
	q := s.db.Read()
	var x Quote
	err := q.QueryRowContext(ctx, `
        SELECT q.id, q.quote_no, q.customer_id, c.name, q.contact_id, COALESCE(cc.name, ''),
               q.subject, q.quoted_on, COALESCE(q.valid_until, ''), q.status, q.revision,
               q.parent_quote_id, COALESCE(pq.quote_no, ''),
               q.staff_employee_id, COALESCE(e.last_name || ' ' || e.first_name, ''),
               q.department_id, COALESCE(dp.name, ''),
               q.subtotal, q.discount, q.tax_total, q.total, q.note, q.internal_note, q.lost_reason,
               COALESCE(q.confirmed_at, ''), q.created_at, q.updated_at, q.version
        FROM quote q
        JOIN customer c ON c.id = q.customer_id
        LEFT JOIN customer_contact cc ON cc.id = q.contact_id
        LEFT JOIN quote pq ON pq.id = q.parent_quote_id
        LEFT JOIN employee e ON e.id = q.staff_employee_id
        LEFT JOIN department dp ON dp.id = q.department_id
        WHERE q.id = ? AND q.deleted_at IS NULL`, id).
		Scan(&x.ID, &x.QuoteNo, &x.CustomerID, &x.CustomerName, &x.ContactID, &x.ContactName,
			&x.Subject, &x.QuotedOn, &x.ValidUntil, &x.Status, &x.Revision,
			&x.ParentQuoteID, &x.ParentQuoteNo, &x.StaffEmployeeID, &x.StaffName,
			&x.DepartmentID, &x.DepartmentName, &x.Subtotal, &x.Discount, &x.TaxTotal, &x.Total, &x.Note, &x.InternalNote, &x.LostReason,
			&x.ConfirmedAt, &x.CreatedAt, &x.UpdatedAt, &x.Version)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, store.ErrNotFound
	}
	if err != nil {
		return nil, err
	}

	var newerID sql.NullInt64
	var newerNo string
	_ = q.QueryRowContext(ctx, `SELECT id, quote_no FROM quote WHERE parent_quote_id = ? AND deleted_at IS NULL
        ORDER BY id DESC LIMIT 1`, id).Scan(&newerID, &newerNo)
	if newerID.Valid {
		v := newerID.Int64
		x.NewerQuoteID, x.NewerQuoteNo, x.Superseded = &v, newerNo, true
	}

	var orderID sql.NullInt64
	var orderNo string
	_ = q.QueryRowContext(ctx, `SELECT id, order_no FROM sales_order WHERE source_quote_id = ?
        AND status <> 'cancelled' AND deleted_at IS NULL ORDER BY id DESC LIMIT 1`, id).Scan(&orderID, &orderNo)
	if orderID.Valid {
		v := orderID.Int64
		x.OrderID, x.OrderNo = &v, orderNo
	}

	if x.Lines, err = LoadQuoteLines(ctx, q, id); err != nil {
		return nil, err
	}
	if x.TaxRows, err = LoadTaxSummary(ctx, q, "quote", id); err != nil {
		return nil, err
	}
	x.StatusLabel = quoteDisplayLabel(x)
	x.ApprovalRequired = s.approvalRequired(ctx, TargetQuoteConfirm)
	x.Approval = s.approvalSummary(ctx, TargetQuoteConfirm, id)

	if x.OrderID != nil {
		// 業務の内部で使う全部の情報。画面へ返すときは QuoteFor で、見る人に合わせて出し分ける
		x.Flow = s.orderFlow(ctx, *x.OrderID, fullFlowView())
	} else {
		x.Flow = quoteOnlyFlow(x)
	}
	x.Actions = quoteActions(x)
	// 確定した見積書は、確定の時点で固定した内容で表示する（PDF・Excel と同じ中身）
	if x.Frozen, err = frozenView(ctx, q, DocQuote, id, x.ConfirmedAt != ""); err != nil {
		return nil, err
	}
	if x.Frozen != nil {
		x.Frozen.Print = newPrintView(quoteDocument(&x, x.Frozen.Snapshot, x.Frozen))
	}
	return &x, nil
}

func validateQuote(in QuoteInput) error {
	errs := map[string]string{}
	if in.CustomerID <= 0 {
		errs["customer_id"] = "お客様を選んでください。"
	}
	if strings.TrimSpace(in.Subject) == "" {
		errs["subject"] = "件名を入力してください（例: 事務所改装工事）。"
	}
	if !isDate(in.QuotedOn) {
		errs["quoted_on"] = "見積日を入力してください。"
	}
	if in.ValidUntil != "" {
		if !isDate(in.ValidUntil) {
			errs["valid_until"] = "有効期限の日付が正しくありません。"
		} else if isDate(in.QuotedOn) && in.ValidUntil < in.QuotedOn {
			errs["valid_until"] = "有効期限は見積日より後の日付にしてください。"
		}
	}
	if in.Discount < 0 {
		errs["discount"] = "値引きにマイナスは入力できません。"
	}
	for k, v := range ValidateLines(in.Lines) {
		errs[k] = v
	}
	if len(errs) > 0 {
		return invalid(errs)
	}
	return nil
}

// CreateQuote は見積を作成する。replay が true なら再送で、既存の見積を返している。
func (s *Service) CreateQuote(ctx context.Context, in QuoteInput, actor Actor) (id int64, replay bool, err error) {
	if err := validateQuote(in); err != nil {
		return 0, false, err
	}
	comp := LoadCompany(ctx, s.db.Read())
	on, _ := parseDocDate(in.QuotedOn)

	err = s.db.Tx(ctx, func(tx *sql.Tx) error {
		if existing, ok, err := lookupRequestKey(ctx, tx, in.RequestKey, "quote", actor.UserID); err != nil {
			return err
		} else if ok {
			id, replay = existing, true
			return nil
		}
		if err := visibleCustomer(ctx, tx, actor.Guard.Customer, in.CustomerID); err != nil {
			return err
		}
		cname, err := customerName(ctx, tx, in.CustomerID)
		if err != nil {
			return err
		}
		if err := ensureContact(ctx, tx, in.CustomerID, in.ContactID); err != nil {
			return err
		}
		dept, err := resolveDepartment(ctx, tx, actor.Guard, in.DepartmentSet, in.DepartmentID, in.StaffEmployeeID, actor.UserID)
		if err != nil {
			return err
		}
		no, err := numbering.NextWithRetry(ctx, tx, numbering.CodeQuote, on, comp.FiscalStart)
		if err != nil {
			return err
		}
		lines := NormalizeLines(in.Lines)
		t := Compute(ToTaxLines(lines), in.Discount, comp.Rounding)
		now := timeutil.NowString()

		res, err := tx.ExecContext(ctx, `
            INSERT INTO quote
                (quote_no, customer_id, contact_id, subject, quoted_on, valid_until, status, revision,
                 staff_employee_id, department_id, subtotal, discount, tax_total, total, note, internal_note,
                 created_at, created_by, updated_at, updated_by)
            VALUES (?, ?, ?, ?, ?, ?, 'draft', 0, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			no, in.CustomerID, normalizeContact(in.ContactID), strings.TrimSpace(in.Subject),
			in.QuotedOn, nullIfEmpty(in.ValidUntil), in.StaffEmployeeID, nullDept(dept),
			t.Subtotal, t.Discount, t.TaxTotal, t.Total, in.Note, in.InternalNote,
			now, actor.UserID, now, actor.UserID)
		if err != nil {
			return err
		}
		if id, err = res.LastInsertId(); err != nil {
			return err
		}
		if err := ReplaceQuoteLines(ctx, tx, id, lines); err != nil {
			return err
		}
		if err := SaveTaxSummary(ctx, tx, "quote", id, t.Rows); err != nil {
			return err
		}
		if err := saveRequestKey(ctx, tx, in.RequestKey, "quote", id, actor.UserID); err != nil {
			return err
		}
		return audit.Write(ctx, tx, actor.entry(audit.ActionCreate, "quote", id,
			fmt.Sprintf("見積 %s を作成しました（%s／%s）", no, cname, FormatYen(t.Total)), nil))
	})
	return id, replay, err
}

// UpdateQuote は作成中の見積を変更する。
func (s *Service) UpdateQuote(ctx context.Context, in QuoteInput, actor Actor) error {
	if err := validateQuote(in); err != nil {
		return err
	}
	if locked, err := s.lockedByApproval(ctx, TargetQuoteConfirm, in.ID); err != nil {
		return err
	} else if locked {
		return stateError(CodeLocked, "承認待ちのため、この見積は変更できません。",
			"内容を直す場合は、申請を取り下げてから直してください。")
	}
	comp := LoadCompany(ctx, s.db.Read())

	return s.db.Tx(ctx, func(tx *sql.Tx) error {
		var status, no string
		var version int
		err := tx.QueryRowContext(ctx, `SELECT status, version, quote_no FROM quote WHERE id = ? AND deleted_at IS NULL`,
			in.ID).Scan(&status, &version, &no)
		if errors.Is(err, sql.ErrNoRows) {
			return store.ErrNotFound
		}
		if err != nil {
			return err
		}
		if status != QuoteDraft {
			return stateError(CodeInvalidState, "作成中ではない見積は直接変更できません（現在: "+QuoteStatusLabel(status)+"）。",
				"内容を変える場合は「改訂版を作る」で新しい版を作ってください。")
		}
		if in.Version != 0 && in.Version != version {
			return store.ErrConflict
		}
		if err := visibleCustomer(ctx, tx, actor.Guard.Customer, in.CustomerID); err != nil {
			return err
		}
		if _, err := customerName(ctx, tx, in.CustomerID); err != nil {
			return err
		}
		if err := ensureContact(ctx, tx, in.CustomerID, in.ContactID); err != nil {
			return err
		}
		var dept *int64
		if in.DepartmentSet {
			if dept, err = resolveDepartment(ctx, tx, actor.Guard, true, in.DepartmentID, nil, actor.UserID); err != nil {
				return err
			}
		}

		lines := NormalizeLines(in.Lines)
		t := Compute(ToTaxLines(lines), in.Discount, comp.Rounding)
		res, err := tx.ExecContext(ctx, `
            UPDATE quote SET customer_id = ?, contact_id = ?, subject = ?, quoted_on = ?, valid_until = ?,
                staff_employee_id = ?, department_id = CASE WHEN ? THEN ? ELSE department_id END,
                subtotal = ?, discount = ?, tax_total = ?, total = ?,
                note = ?, internal_note = ?, updated_at = ?, updated_by = ?, version = version + 1
            WHERE id = ? AND version = ? AND status = 'draft'`,
			in.CustomerID, normalizeContact(in.ContactID), strings.TrimSpace(in.Subject), in.QuotedOn,
			nullIfEmpty(in.ValidUntil), in.StaffEmployeeID, in.DepartmentSet, nullDept(dept),
			t.Subtotal, t.Discount, t.TaxTotal, t.Total,
			in.Note, in.InternalNote, timeutil.NowString(), actor.UserID, in.ID, version)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return store.ErrConflict
		}
		if err := ReplaceQuoteLines(ctx, tx, in.ID, lines); err != nil {
			return err
		}
		if err := SaveTaxSummary(ctx, tx, "quote", in.ID, t.Rows); err != nil {
			return err
		}
		return audit.Write(ctx, tx, actor.entry(audit.ActionUpdate, "quote", in.ID,
			fmt.Sprintf("見積 %s を変更しました（%s）", no, FormatYen(t.Total)), nil))
	})
}

func (s *Service) lockedByApproval(ctx context.Context, targetType string, id int64) (bool, error) {
	if s.approval == nil {
		return false, nil
	}
	return s.approval.IsLocked(ctx, targetType, id)
}

// ConfirmQuote は承認を使わない設定のときに、見積を確定する。
//
// 承認が必要な設定なら拒否する（承認前の確定を許さない）。
// 画面にボタンが無くても、API を直接呼ばれたときに同じ規則が働くようにする。
func (s *Service) ConfirmQuote(ctx context.Context, id int64, version int, actor Actor) error {
	if s.approvalRequired(ctx, TargetQuoteConfirm) {
		return stateError(CodeApprovalRequired,
			"この見積は、承認を受けてから確定する設定になっています。",
			"「承認を申請する」を押してください。承認が終わると自動で確定します。")
	}
	return s.db.Tx(ctx, func(tx *sql.Tx) error {
		var status, no string
		var v, lines int
		err := tx.QueryRowContext(ctx, `
            SELECT status, version, quote_no, (SELECT COUNT(*) FROM quote_line WHERE quote_id = q.id)
            FROM quote q WHERE id = ? AND deleted_at IS NULL`, id).Scan(&status, &v, &no, &lines)
		if errors.Is(err, sql.ErrNoRows) {
			return store.ErrNotFound
		}
		if err != nil {
			return err
		}
		if status != QuoteDraft {
			return stateError(CodeInvalidState, "この見積は確定できる状態ではありません（現在: "+QuoteStatusLabel(status)+"）。",
				"画面を再読み込みして状態を確認してください。")
		}
		if version != 0 && version != v {
			return store.ErrConflict
		}
		if lines == 0 {
			return invalid(map[string]string{"lines": "明細が 1 行もありません。明細を入力してから確定してください。"})
		}
		if err := transitionQuote(ctx, tx, id, QuoteDraft, QuoteConfirmed); err != nil {
			return err
		}
		// 確定した時点の見積書の内容（宛先・担当者・自社の情報・明細・金額）を固定する
		if _, err := freezeIssued(ctx, tx, DocQuote, id, actor.UserID, false); err != nil {
			return err
		}
		return audit.Write(ctx, tx, actor.entry(audit.ActionUpdate, "quote", id, "見積 "+no+" を確定しました", nil))
	})
}

// SubmitQuote は見積の確定について承認を申請する。
func (s *Service) SubmitQuote(ctx context.Context, id int64, comment string, actor Actor) (*approval.Request, error) {
	if s.approval == nil || !s.approvalRequired(ctx, TargetQuoteConfirm) {
		return nil, stateError(CodeApprovalNotUsed, "見積の確定に承認を使わない設定です。",
			"「見積を確定する」を押してください。")
	}
	var no, status, cname, subject string
	var total int64
	err := s.db.Read().QueryRowContext(ctx, `
        SELECT q.quote_no, q.status, c.name, q.subject, q.total
        FROM quote q JOIN customer c ON c.id = q.customer_id
        WHERE q.id = ? AND q.deleted_at IS NULL`, id).Scan(&no, &status, &cname, &subject, &total)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, store.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if status != QuoteDraft {
		return nil, stateError(CodeInvalidState, "作成中の見積だけ申請できます（現在: "+QuoteStatusLabel(status)+"）。",
			"画面を再読み込みして状態を確認してください。")
	}
	return s.approval.Submit(ctx, approval.SubmitInput{
		TargetType:      TargetQuoteConfirm,
		TargetID:        id,
		Title:           fmt.Sprintf("見積 %s　%s 様　%s", no, cname, subject),
		Amount:          total,
		RequesterUserID: actor.UserID,
		Comment:         comment,
		IP:              actor.IP, UserAgent: actor.UserAgent, RequestID: actor.RequestID,
	})
}

// MarkQuoteLost は見積を失注にする。
func (s *Service) MarkQuoteLost(ctx context.Context, id int64, reason string, version int, actor Actor) error {
	return s.db.Tx(ctx, func(tx *sql.Tx) error {
		var status, no string
		var v int
		err := tx.QueryRowContext(ctx, `SELECT status, version, quote_no FROM quote WHERE id = ? AND deleted_at IS NULL`,
			id).Scan(&status, &v, &no)
		if errors.Is(err, sql.ErrNoRows) {
			return store.ErrNotFound
		}
		if err != nil {
			return err
		}
		if status != QuoteDraft && status != QuoteConfirmed {
			return stateError(CodeInvalidState, "この見積は失注にできません（現在: "+QuoteStatusLabel(status)+"）。",
				"承認待ちの場合は、先に申請を取り下げてください。")
		}
		if version != 0 && version != v {
			return store.ErrConflict
		}
		if orderNo := activeOrderNo(ctx, tx, id); orderNo != "" {
			return stateError(CodeAlreadyConverted, "受注 "+orderNo+" になった見積は失注にできません。",
				"取引をやめる場合は、受注を取り消してください。")
		}
		if _, err := tx.ExecContext(ctx, `
            UPDATE quote SET status = 'lost', lost_reason = ?, updated_at = ?, updated_by = ?, version = version + 1
            WHERE id = ?`, strings.TrimSpace(reason), timeutil.NowString(), actor.UserID, id); err != nil {
			return err
		}
		return audit.Write(ctx, tx, actor.entry(audit.ActionUpdate, "quote", id,
			"見積 "+no+" を失注にしました", map[string]any{"reason": reason}))
	})
}

var revisionSuffixRE = regexp.MustCompile(`-R\d+$`)

// ReviseQuote は見積の改訂版（新しい版）を作る。元の見積は履歴として残る。
func (s *Service) ReviseQuote(ctx context.Context, id int64, requestKey string, actor Actor) (newID int64, replay bool, err error) {
	err = s.db.Tx(ctx, func(tx *sql.Tx) error {
		if existing, ok, err := lookupRequestKey(ctx, tx, requestKey, "quote", actor.UserID); err != nil {
			return err
		} else if ok {
			newID, replay = existing, true
			return nil
		}
		var (
			no, status, subject, validUntil, note, internalNote string
			customerID                                          int64
			contactID, staffID                                  *int64
			discount                                            int64
			revision                                            int
		)
		err := tx.QueryRowContext(ctx, `
            SELECT quote_no, status, subject, COALESCE(valid_until, ''), note, internal_note,
                   customer_id, contact_id, staff_employee_id, discount, revision
            FROM quote WHERE id = ? AND deleted_at IS NULL`, id).
			Scan(&no, &status, &subject, &validUntil, &note, &internalNote,
				&customerID, &contactID, &staffID, &discount, &revision)
		if errors.Is(err, sql.ErrNoRows) {
			return store.ErrNotFound
		}
		if err != nil {
			return err
		}
		if status == QuotePending {
			return stateError(CodeInvalidState, "承認待ちの見積は改訂できません。", "先に申請を取り下げてください。")
		}
		if status == QuoteDraft {
			return stateError(CodeInvalidState, "作成中の見積はそのまま直せます。改訂版は不要です。", "「内容を直す」を押してください。")
		}
		var newer int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM quote WHERE parent_quote_id = ? AND deleted_at IS NULL`,
			id).Scan(&newer); err != nil {
			return err
		}
		if newer > 0 {
			return stateError(CodeSuperseded, "この見積にはすでに新しい版があります。", "最新の版から改訂してください。")
		}
		if orderNo := activeOrderNo(ctx, tx, id); orderNo != "" {
			return stateError(CodeAlreadyConverted, "受注 "+orderNo+" になった見積は改訂できません。",
				"内容を変える場合は、受注の内容を直してください。")
		}
		dept, err := salesscope.DepartmentOf(ctx, tx, salesscope.Quote, id)
		if err != nil {
			return err
		}
		if err := actor.Guard.checkDerived(dept, "見積"); err != nil {
			return err
		}

		base := revisionSuffixRE.ReplaceAllString(no, "")
		var maxRev int
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(revision), 0) FROM quote WHERE quote_no = ? OR quote_no LIKE ?`,
			base, base+"-R%").Scan(&maxRev); err != nil {
			return err
		}
		newRev := maxRev + 1
		newNo := fmt.Sprintf("%s-R%d", base, newRev)
		now := timeutil.NowString()
		quotedOn := today()
		if validUntil != "" {
			validUntil = addDays(quotedOn, 30)
		}

		res, err := tx.ExecContext(ctx, `
            INSERT INTO quote
                (quote_no, customer_id, contact_id, subject, quoted_on, valid_until, status, revision, parent_quote_id,
                 staff_employee_id, subtotal, discount, tax_total, total, note, internal_note, department_id,
                 created_at, created_by, updated_at, updated_by)
            SELECT ?, customer_id, contact_id, subject, ?, ?, 'draft', ?, id,
                   staff_employee_id, subtotal, discount, tax_total, total, note, internal_note, department_id,
                   ?, ?, ?, ?
            FROM quote WHERE id = ?`,
			newNo, quotedOn, nullIfEmpty(validUntil), newRev, now, actor.UserID, now, actor.UserID, id)
		if err != nil {
			return err
		}
		if newID, err = res.LastInsertId(); err != nil {
			return err
		}
		if err := copyQuoteLines(ctx, tx, id, newID); err != nil {
			return err
		}
		if err := copyTaxSummary(ctx, tx, "quote", id, newID); err != nil {
			return err
		}
		if err := saveRequestKey(ctx, tx, requestKey, "quote", newID, actor.UserID); err != nil {
			return err
		}
		return audit.Write(ctx, tx, actor.entry(audit.ActionCreate, "quote", newID,
			fmt.Sprintf("見積 %s の改訂版 %s を作成しました", no, newNo), nil))
	})
	return newID, replay, err
}

// DuplicateQuote は見積を複製して、新しい番号の作成中の見積を作る。
func (s *Service) DuplicateQuote(ctx context.Context, id int64, requestKey string, actor Actor) (newID int64, replay bool, err error) {
	comp := LoadCompany(ctx, s.db.Read())
	err = s.db.Tx(ctx, func(tx *sql.Tx) error {
		if existing, ok, err := lookupRequestKey(ctx, tx, requestKey, "quote", actor.UserID); err != nil {
			return err
		} else if ok {
			newID, replay = existing, true
			return nil
		}
		var no, validUntil string
		err := tx.QueryRowContext(ctx, `SELECT quote_no, COALESCE(valid_until, '') FROM quote WHERE id = ? AND deleted_at IS NULL`,
			id).Scan(&no, &validUntil)
		if errors.Is(err, sql.ErrNoRows) {
			return store.ErrNotFound
		}
		if err != nil {
			return err
		}
		dept, err := salesscope.DepartmentOf(ctx, tx, salesscope.Quote, id)
		if err != nil {
			return err
		}
		if err := actor.Guard.checkDerived(dept, "見積"); err != nil {
			return err
		}
		quotedOn := today()
		on, _ := parseDocDate(quotedOn)
		newNo, err := numbering.NextWithRetry(ctx, tx, numbering.CodeQuote, on, comp.FiscalStart)
		if err != nil {
			return err
		}
		if validUntil != "" {
			validUntil = addDays(quotedOn, 30)
		}
		now := timeutil.NowString()
		res, err := tx.ExecContext(ctx, `
            INSERT INTO quote
                (quote_no, customer_id, contact_id, subject, quoted_on, valid_until, status, revision,
                 staff_employee_id, subtotal, discount, tax_total, total, note, internal_note, department_id,
                 created_at, created_by, updated_at, updated_by)
            SELECT ?, customer_id, contact_id, subject, ?, ?, 'draft', 0,
                   staff_employee_id, subtotal, discount, tax_total, total, note, internal_note, department_id,
                   ?, ?, ?, ?
            FROM quote WHERE id = ?`,
			newNo, quotedOn, nullIfEmpty(validUntil), now, actor.UserID, now, actor.UserID, id)
		if err != nil {
			return err
		}
		if newID, err = res.LastInsertId(); err != nil {
			return err
		}
		if err := copyQuoteLines(ctx, tx, id, newID); err != nil {
			return err
		}
		if err := copyTaxSummary(ctx, tx, "quote", id, newID); err != nil {
			return err
		}
		if err := saveRequestKey(ctx, tx, requestKey, "quote", newID, actor.UserID); err != nil {
			return err
		}
		return audit.Write(ctx, tx, actor.entry(audit.ActionCreate, "quote", newID,
			fmt.Sprintf("見積 %s を複製して %s を作成しました", no, newNo), nil))
	})
	return newID, replay, err
}

// ConvertInput は見積から受注を作るときの入力。
type ConvertInput struct {
	RequestKey string
	OrderedOn  string
	DueOn      string
}

// ConvertQuoteToOrder は確定した見積から受注を作る。明細を引き継ぎ、再入力を不要にする。
//
// 1 件の見積から作れる有効な受注は 1 件。二重に作ろうとすると拒否する
// （DB の一意索引でも守っている）。
func (s *Service) ConvertQuoteToOrder(ctx context.Context, quoteID int64, in ConvertInput, actor Actor) (orderID int64, replay bool, err error) {
	orderedOn := in.OrderedOn
	if orderedOn == "" {
		orderedOn = today()
	}
	errs := map[string]string{}
	if !isDate(orderedOn) {
		errs["ordered_on"] = "受注日の日付が正しくありません。"
	}
	if in.DueOn != "" && !isDate(in.DueOn) {
		errs["due_on"] = "納期の日付が正しくありません。"
	}
	if len(errs) > 0 {
		return 0, false, invalid(errs)
	}
	comp := LoadCompany(ctx, s.db.Read())
	on, _ := parseDocDate(orderedOn)
	needApproval := s.approvalRequired(ctx, TargetQuoteConfirm)

	err = s.db.Tx(ctx, func(tx *sql.Tx) error {
		if existing, ok, err := lookupRequestKey(ctx, tx, in.RequestKey, "sales_order", actor.UserID); err != nil {
			return err
		} else if ok {
			orderID, replay = existing, true
			return nil
		}
		var (
			qno, status, subject, note string
			customerID                 int64
			contactID, staffID         sql.NullInt64
			discount, quoteTotal       int64
		)
		err := tx.QueryRowContext(ctx, `
            SELECT quote_no, status, customer_id, contact_id, subject, staff_employee_id, discount, total, note
            FROM quote WHERE id = ? AND deleted_at IS NULL`, quoteID).
			Scan(&qno, &status, &customerID, &contactID, &subject, &staffID, &discount, &quoteTotal, &note)
		if errors.Is(err, sql.ErrNoRows) {
			return store.ErrNotFound
		}
		if err != nil {
			return err
		}
		if status != QuoteConfirmed {
			remedy := "先に見積を確定してください。"
			if needApproval {
				remedy = "承認を受けて確定してから受注にしてください。"
			}
			return stateError(CodeInvalidState, "確定していない見積は受注にできません（現在: "+QuoteStatusLabel(status)+"）。", remedy)
		}
		var newer int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM quote WHERE parent_quote_id = ? AND deleted_at IS NULL`,
			quoteID).Scan(&newer); err != nil {
			return err
		}
		if newer > 0 {
			return stateError(CodeSuperseded, "この見積には新しい版があります。", "最新の版から受注にしてください。")
		}
		if orderNo := activeOrderNo(ctx, tx, quoteID); orderNo != "" {
			return stateError(CodeAlreadyConverted, "この見積からはすでに受注 "+orderNo+" を作成しています。",
				"受注の画面で確認してください。")
		}
		dept, err := salesscope.DepartmentOf(ctx, tx, salesscope.Quote, quoteID)
		if err != nil {
			return err
		}
		if err := actor.Guard.checkDerived(dept, "受注"); err != nil {
			return err
		}

		// 明細を引き継ぐ。見積全体の値引きは、税率ごとの「値引き」の行に置き換える
		// （分納・合算請求でも値引きが一緒に動き、受注・納品・請求の金額が食い違わないように）
		qlines, err := LoadQuoteLines(ctx, tx, quoteID)
		if err != nil {
			return err
		}
		lines := make([]DocLine, 0, len(qlines)+2)
		for _, l := range qlines {
			src := l.ID
			l.ID = 0
			l.SourceQuoteLineID = &src
			lines = append(lines, l)
		}
		lines = append(lines, DiscountLines(qlines, discount, comp.Rounding, "見積 "+qno+" の値引き")...)
		lines = NormalizeLines(lines)
		t := Compute(ToTaxLines(lines), 0, comp.Rounding)
		if t.Total != quoteTotal {
			return errorf("受注の合計（%s）が見積の合計（%s）と一致しません", FormatYen(t.Total), FormatYen(quoteTotal))
		}

		no, err := numbering.NextWithRetry(ctx, tx, numbering.CodeOrder, on, comp.FiscalStart)
		if err != nil {
			return err
		}
		now := timeutil.NowString()
		var contact, staff any
		if contactID.Valid {
			contact = contactID.Int64
		}
		if staffID.Valid {
			staff = staffID.Int64
		}
		res, err := tx.ExecContext(ctx, `
            INSERT INTO sales_order
                (order_no, customer_id, contact_id, subject, ordered_on, due_on, status, source_quote_id,
                 staff_employee_id, department_id, subtotal, discount, tax_total, total, note,
                 created_at, created_by, updated_at, updated_by)
            VALUES (?, ?, ?, ?, ?, ?, 'open', ?, ?, ?, ?, 0, ?, ?, ?, ?, ?, ?, ?)`,
			no, customerID, contact, subject, orderedOn, nullIfEmpty(in.DueOn), quoteID,
			staff, nullDept(dept), t.Subtotal, t.TaxTotal, t.Total, note, now, actor.UserID, now, actor.UserID)
		if err != nil {
			return translateDBError(err)
		}
		if orderID, err = res.LastInsertId(); err != nil {
			return err
		}
		if err := ReplaceOrderLines(ctx, tx, orderID, lines); err != nil {
			return translateDBError(err)
		}
		if err := SaveTaxSummary(ctx, tx, "order", orderID, t.Rows); err != nil {
			return err
		}
		if err := saveRequestKey(ctx, tx, in.RequestKey, "sales_order", orderID, actor.UserID); err != nil {
			return err
		}
		return audit.Write(ctx, tx, actor.entry(audit.ActionCreate, "sales_order", orderID,
			fmt.Sprintf("見積 %s から受注 %s を作成しました", qno, no), nil))
	})
	return orderID, replay, err
}

// transitionQuote は見積の状態を変える。想定した状態でなければ拒否する。
func transitionQuote(ctx context.Context, tx *sql.Tx, id int64, from, to string) error {
	query := `UPDATE quote SET status = ?, updated_at = ?, version = version + 1`
	args := []any{to, timeutil.NowString()}
	if to == QuoteConfirmed {
		query += `, confirmed_at = ?`
		args = append(args, timeutil.NowString())
	}
	query += ` WHERE id = ? AND status = ? AND deleted_at IS NULL`
	args = append(args, id, from)

	res, err := tx.ExecContext(ctx, query, args...)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return stateError(CodeInvalidState, "見積の状態がほかの操作で変わっています。",
			"画面を再読み込みして、最新の状態を確認してください。")
	}
	return nil
}

func activeOrderNo(ctx context.Context, q store.Queryer, quoteID int64) string {
	var no string
	_ = q.QueryRowContext(ctx, `SELECT order_no FROM sales_order WHERE source_quote_id = ?
        AND status <> 'cancelled' AND deleted_at IS NULL ORDER BY id DESC LIMIT 1`, quoteID).Scan(&no)
	return no
}

func copyQuoteLines(ctx context.Context, tx *sql.Tx, fromID, toID int64) error {
	_, err := tx.ExecContext(ctx, `
        INSERT INTO quote_line (quote_id, line_no, item_name, spec, quantity_milli, unit, unit_price, tax_rate, amount, note)
        SELECT ?, line_no, item_name, spec, quantity_milli, unit, unit_price, tax_rate, amount, note
        FROM quote_line WHERE quote_id = ? ORDER BY line_no`, toID, fromID)
	return err
}

func copyTaxSummary(ctx context.Context, tx *sql.Tx, docType string, fromID, toID int64) error {
	return copyTaxSummaryAs(ctx, tx, docType, fromID, docType, toID)
}

func copyTaxSummaryAs(ctx context.Context, tx *sql.Tx, fromType string, fromID int64, toType string, toID int64) error {
	_, err := tx.ExecContext(ctx, `
        INSERT INTO document_tax_summary (doc_type, doc_id, tax_rate, taxable_amount, tax_amount)
        SELECT ?, ?, tax_rate, taxable_amount, tax_amount
        FROM document_tax_summary WHERE doc_type = ? AND doc_id = ?`, toType, toID, fromType, fromID)
	return err
}

func normalizePage(limit, offset int) (int, int) {
	if limit <= 0 || limit > 500 {
		limit = 50
	}
	if offset < 0 {
		offset = 0
	}
	return limit, offset
}
