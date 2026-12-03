package sales

// 定期請求（保守契約・顧問料など、毎月同じ請求）。2026-09-25 の持ち主の指示。
//
// **別の請求書実装を作らない。**作るのは、いまの invoice / invoice_line そのもの。
// 採番・税の計算・税率ごとの内訳・承認・取消・PDF は、既存のものをそのまま通る。
// ここが持つのは「何を・いつ・いくらで出すか」というひな型と、
// 「どの期間ぶんを出したか」という控えだけ。
//
// **同じ期間ぶんを二重に作らない。**
//
//	recurring_invoice_run の (recurring_id, period_key) が一意。
//	行を取るのと請求書を作るのを**同じ取引**にしているので、
//	再起動・やり直し・同時実行・会社の引っ越しのどれでも、先に行を取った側だけが作る。
//
// **発行済みの請求書は、ひな型を直しても書き換えない。**
//
//	請求書は作った時点で独立した記録になる。ひな型の変更は次に作るぶんから効く。
//	将来ぶんの契約変更は「版（revision）」で持ち、effective_from の月から使う。

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"gyomu/app/internal/audit"
	"gyomu/app/internal/numbering"
	"gyomu/app/internal/store"
	"gyomu/app/internal/timeutil"
)

// 定期請求の状態。
const (
	RecurringActive = "active"
	RecurringPaused = "paused"
	RecurringEnded  = "ended"
)

// 生成の結果。
const (
	RunGenerated = "generated"
	RunSkipped   = "skipped"
)

var recurringStatusLabels = map[string]string{
	RecurringActive: "動いています", RecurringPaused: "一時停止", RecurringEnded: "終了",
}

var taxCategoryRate = map[string]int{"standard": 10, "reduced": 8, "exempt": 0, "free": 0}

var taxCategoryLabels = map[string]string{
	"standard": "課税（10%）", "reduced": "軽減（8%）", "exempt": "非課税", "free": "不課税",
}

// RecurringStatusLabel は状態の表示名。
func RecurringStatusLabel(s string) string { return recurringStatusLabels[s] }

// TaxCategoryLabel は税区分の表示名。
func TaxCategoryLabel(c string) string { return taxCategoryLabels[c] }

// Recurring は定期請求のひな型。
type Recurring struct {
	ID             int64           `json:"id"`
	Title          string          `json:"title"`
	CustomerID     int64           `json:"customer_id"`
	CustomerName   string          `json:"customer_name"`
	Status         string          `json:"status"`
	StatusLabel    string          `json:"status_label"`
	IntervalMonths int             `json:"interval_months"`
	StartOn        string          `json:"start_on"`
	EndOn          *string         `json:"end_on"`
	IssueDay       int             `json:"issue_day"`
	DayPolicy      string          `json:"day_policy"`
	DueMonthOffset int             `json:"due_month_offset"`
	DueDay         int             `json:"due_day"`
	Note           string          `json:"note"`
	NextIssueOn    *string         `json:"next_issue_on"`
	Version        int             `json:"version"`
	Lines          []RecurringLine `json:"lines"`
	// Preview は、次に作る請求書の中身（画面で「これが出ます」と見せる）
	Preview *RecurringPreview `json:"preview,omitempty"`
	Runs    []RecurringRun    `json:"runs,omitempty"`
}

// RecurringLine はひな型の明細。
type RecurringLine struct {
	ID            int64  `json:"id"`
	LineNo        int    `json:"line_no"`
	ItemName      string `json:"item_name"`
	Spec          string `json:"spec"`
	QuantityMilli int64  `json:"quantity_milli"`
	Unit          string `json:"unit"`
	UnitPrice     int64  `json:"unit_price"`
	TaxRate       int    `json:"tax_rate"`
	TaxCategory   string `json:"tax_category"`
	TaxLabel      string `json:"tax_category_label"`
	Note          string `json:"note"`
}

// RecurringPreview は、次に作る請求書の見込み。
type RecurringPreview struct {
	PeriodKey  string    `json:"period_key"`
	IssueOn    string    `json:"issue_on"`
	DueOn      string    `json:"due_on"`
	Lines      []DocLine `json:"lines"`
	Subtotal   int64     `json:"subtotal"`
	TaxTotal   int64     `json:"tax_total"`
	Total      int64     `json:"total"`
	SkipReason string    `json:"skip_reason,omitempty"`
}

// RecurringRun は、作った（または作らなかった）控え。
type RecurringRun struct {
	ID         int64   `json:"id"`
	PeriodKey  string  `json:"period_key"`
	IssueOn    string  `json:"issue_on"`
	Status     string  `json:"status"`
	InvoiceID  *int64  `json:"invoice_id"`
	InvoiceNo  string  `json:"invoice_no"`
	Reason     string  `json:"reason"`
	CreatedAt  string  `json:"created_at"`
	InvoiceTot *int64  `json:"invoice_total"`
	InvoiceSt  *string `json:"invoice_status"`
}

// RecurringInput は保存の入力。
type RecurringInput struct {
	Title          string               `json:"title"`
	CustomerID     int64                `json:"customer_id"`
	IntervalMonths int                  `json:"interval_months"`
	StartOn        string               `json:"start_on"`
	EndOn          string               `json:"end_on"`
	IssueDay       int                  `json:"issue_day"`
	DayPolicy      string               `json:"day_policy"`
	DueMonthOffset int                  `json:"due_month_offset"`
	DueDay         int                  `json:"due_day"`
	Note           string               `json:"note"`
	Lines          []RecurringLineInput `json:"lines"`
	// EffectiveFrom は、この明細を使い始める月（YYYY-MM）。
	// 空なら「いますぐ」（いちばん古い版として入れる）。**過去の請求書は書き換えない**
	EffectiveFrom string `json:"effective_from"`
}

// RecurringLineInput は明細の入力。
type RecurringLineInput struct {
	ItemName      string `json:"item_name"`
	Spec          string `json:"spec"`
	QuantityMilli int64  `json:"quantity_milli"`
	Unit          string `json:"unit"`
	UnitPrice     int64  `json:"unit_price"`
	TaxCategory   string `json:"tax_category"`
	Note          string `json:"note"`
}

// --- 読み ------------------------------------------------------------------

// ListRecurring は定期請求の一覧。
func (s *Service) ListRecurring(ctx context.Context, status string, customerID int64) ([]Recurring, error) {
	where := []string{"r.deleted_at IS NULL"}
	args := []any{}
	if status != "" {
		where = append(where, "r.status = ?")
		args = append(args, status)
	}
	if customerID > 0 {
		where = append(where, "r.customer_id = ?")
		args = append(args, customerID)
	}
	rows, err := s.db.Read().QueryContext(ctx, `
        SELECT r.id, r.title, r.customer_id, COALESCE(c.name,''), r.status, r.interval_months,
               r.start_on, r.end_on, r.issue_day, r.day_policy, r.due_month_offset, r.due_day,
               r.note, r.next_issue_on, r.version
          FROM recurring_invoice r
          LEFT JOIN customer c ON c.id = r.customer_id
         WHERE `+strings.Join(where, " AND ")+`
         ORDER BY r.status, r.next_issue_on, r.id`, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	list := []Recurring{}
	for rows.Next() {
		var r Recurring
		if err := rows.Scan(&r.ID, &r.Title, &r.CustomerID, &r.CustomerName, &r.Status, &r.IntervalMonths,
			&r.StartOn, &r.EndOn, &r.IssueDay, &r.DayPolicy, &r.DueMonthOffset, &r.DueDay,
			&r.Note, &r.NextIssueOn, &r.Version); err != nil {
			return nil, err
		}
		r.StatusLabel = RecurringStatusLabel(r.Status)
		list = append(list, r)
	}
	return list, rows.Err()
}

// GetRecurring は 1 件（明細・次に作る中身・作った控えつき）。
func (s *Service) GetRecurring(ctx context.Context, id int64) (*Recurring, error) {
	var r Recurring
	err := s.db.Read().QueryRowContext(ctx, `
        SELECT r.id, r.title, r.customer_id, COALESCE(c.name,''), r.status, r.interval_months,
               r.start_on, r.end_on, r.issue_day, r.day_policy, r.due_month_offset, r.due_day,
               r.note, r.next_issue_on, r.version
          FROM recurring_invoice r
          LEFT JOIN customer c ON c.id = r.customer_id
         WHERE r.id = ? AND r.deleted_at IS NULL`, id).
		Scan(&r.ID, &r.Title, &r.CustomerID, &r.CustomerName, &r.Status, &r.IntervalMonths,
			&r.StartOn, &r.EndOn, &r.IssueDay, &r.DayPolicy, &r.DueMonthOffset, &r.DueDay,
			&r.Note, &r.NextIssueOn, &r.Version)
	if err != nil {
		return nil, err
	}
	r.StatusLabel = RecurringStatusLabel(r.Status)

	revID, lines, err := recurringLinesFor(ctx, s.db.Read(), id, timeutil.DateIn(timeutil.Now(), timeutil.JST))
	if err != nil {
		return nil, err
	}
	_ = revID
	r.Lines = lines

	// 次に作る中身
	if r.NextIssueOn != nil && *r.NextIssueOn != "" {
		p, err := s.previewRecurring(ctx, r, *r.NextIssueOn)
		if err != nil {
			return nil, err
		}
		r.Preview = p
	}
	runs, err := s.recurringRuns(ctx, id)
	if err != nil {
		return nil, err
	}
	r.Runs = runs
	return &r, nil
}

func (s *Service) recurringRuns(ctx context.Context, id int64) ([]RecurringRun, error) {
	rows, err := s.db.Read().QueryContext(ctx, `
        SELECT n.id, n.period_key, n.issue_on, n.status, n.invoice_id, COALESCE(i.invoice_no,''),
               n.reason, n.created_at, i.total, i.status
          FROM recurring_invoice_run n
          LEFT JOIN invoice i ON i.id = n.invoice_id
         WHERE n.recurring_id = ?
         ORDER BY n.period_key DESC, n.id DESC`, id)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	list := []RecurringRun{}
	for rows.Next() {
		var n RecurringRun
		if err := rows.Scan(&n.ID, &n.PeriodKey, &n.IssueOn, &n.Status, &n.InvoiceID, &n.InvoiceNo,
			&n.Reason, &n.CreatedAt, &n.InvoiceTot, &n.InvoiceSt); err != nil {
			return nil, err
		}
		list = append(list, n)
	}
	return list, rows.Err()
}

// recurringLinesFor は、その日に効いている版の明細を返す。
func recurringLinesFor(ctx context.Context, q store.Queryer, id int64, on string) (int64, []RecurringLine, error) {
	var revID int64
	err := q.QueryRowContext(ctx, `
        SELECT id FROM recurring_invoice_revision
         WHERE recurring_id = ? AND effective_from <= ?
         ORDER BY effective_from DESC LIMIT 1`, id, monthStart(on)).Scan(&revID)
	if errors.Is(err, sql.ErrNoRows) {
		// その日より前の版が無ければ、いちばん古い版を使う
		err = q.QueryRowContext(ctx, `
            SELECT id FROM recurring_invoice_revision
             WHERE recurring_id = ? ORDER BY effective_from LIMIT 1`, id).Scan(&revID)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return 0, []RecurringLine{}, nil
	}
	if err != nil {
		return 0, nil, err
	}
	rows, err := q.QueryContext(ctx, `
        SELECT id, line_no, item_name, spec, quantity_milli, unit, unit_price, tax_rate, tax_category, note
          FROM recurring_invoice_line WHERE revision_id = ? ORDER BY line_no`, revID)
	if err != nil {
		return 0, nil, err
	}
	defer func() { _ = rows.Close() }()
	list := []RecurringLine{}
	for rows.Next() {
		var l RecurringLine
		if err := rows.Scan(&l.ID, &l.LineNo, &l.ItemName, &l.Spec, &l.QuantityMilli, &l.Unit,
			&l.UnitPrice, &l.TaxRate, &l.TaxCategory, &l.Note); err != nil {
			return 0, nil, err
		}
		l.TaxLabel = TaxCategoryLabel(l.TaxCategory)
		list = append(list, l)
	}
	return revID, list, rows.Err()
}

// previewRecurring は、その発行日に作る請求書の中身を返す（**作らない**）。
func (s *Service) previewRecurring(ctx context.Context, r Recurring, issueOn string) (*RecurringPreview, error) {
	p := &RecurringPreview{PeriodKey: issueOn[:7], IssueOn: issueOn}
	_, lines, err := recurringLinesFor(ctx, s.db.Read(), r.ID, issueOn)
	if err != nil {
		return nil, err
	}
	if len(lines) == 0 {
		p.SkipReason = "明細がありません"
		return p, nil
	}
	comp := LoadCompany(ctx, s.db.Read())
	docLines := NormalizeLines(toDocLines(lines))
	t := Compute(ToTaxLines(docLines), 0, comp.Rounding)
	p.Lines, p.Subtotal, p.TaxTotal, p.Total = docLines, t.Subtotal, t.TaxTotal, t.Total
	p.DueOn = DueDate(issueOn, 31, r.DueMonthOffset, r.DueDay)
	return p, nil
}

func toDocLines(lines []RecurringLine) []DocLine {
	out := make([]DocLine, 0, len(lines))
	for _, l := range lines {
		out = append(out, DocLine{
			LineNo: l.LineNo, ItemName: l.ItemName, Spec: l.Spec, QuantityMilli: l.QuantityMilli,
			Unit: l.Unit, UnitPrice: l.UnitPrice, TaxRate: l.TaxRate, Note: l.Note,
		})
	}
	return out
}

// --- 書き ------------------------------------------------------------------

// SaveRecurring はひな型を作る・直す（id が 0 なら新しく作る）。
//
// **発行済みの請求書は書き換えない。**明細を直すと新しい版になり、
// EffectiveFrom の月から使われる。
func (s *Service) SaveRecurring(ctx context.Context, id int64, in RecurringInput, actor Actor) (int64, error) {
	if err := validateRecurring(in); err != nil {
		return 0, err
	}
	var outID int64
	err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		if err := visibleCustomer(ctx, tx, actor.Guard.Customer, in.CustomerID); err != nil {
			return err
		}
		now := timeutil.NowString()
		endOn := nullIfEmpty(in.EndOn)
		if id > 0 {
			var status string
			if err := tx.QueryRowContext(ctx,
				`SELECT status FROM recurring_invoice WHERE id = ? AND deleted_at IS NULL`, id).Scan(&status); err != nil {
				return err
			}
			if status == RecurringEnded {
				return stateError(CodeInvalidState, "終了した定期請求は直せません。",
					"新しく作り直してください。")
			}
			if _, err := tx.ExecContext(ctx, `
                UPDATE recurring_invoice SET title = ?, customer_id = ?, interval_months = ?,
                       start_on = ?, end_on = ?, issue_day = ?, day_policy = ?,
                       due_month_offset = ?, due_day = ?, note = ?,
                       updated_at = ?, updated_by = ?, version = version + 1
                 WHERE id = ?`,
				in.Title, in.CustomerID, in.IntervalMonths, in.StartOn, endOn, in.IssueDay, in.DayPolicy,
				in.DueMonthOffset, in.DueDay, in.Note, now, actor.UserID, id); err != nil {
				return err
			}
			outID = id
		} else {
			res, err := tx.ExecContext(ctx, `
                INSERT INTO recurring_invoice (title, customer_id, status, cycle, interval_months,
                        start_on, end_on, issue_day, day_policy, due_month_offset, due_day, note,
                        created_at, created_by, updated_at, updated_by)
                VALUES (?,?,'active','monthly',?,?,?,?,?,?,?,?,?,?,?,?)`,
				in.Title, in.CustomerID, in.IntervalMonths, in.StartOn, endOn, in.IssueDay, in.DayPolicy,
				in.DueMonthOffset, in.DueDay, in.Note, now, actor.UserID, now, actor.UserID)
			if err != nil {
				return err
			}
			outID, _ = res.LastInsertId()
		}
		if err := saveRecurringRevision(ctx, tx, outID, in, now, actor.UserID); err != nil {
			return err
		}
		if err := refreshNextIssue(ctx, tx, outID); err != nil {
			return err
		}
		what := "作成"
		if id > 0 {
			what = "変更"
		}
		return audit.Write(ctx, tx, actor.entry(audit.ActionUpdate, "recurring_invoice", outID,
			fmt.Sprintf("定期請求「%s」を%sしました", in.Title, what), nil))
	})
	return outID, err
}

func saveRecurringRevision(ctx context.Context, tx *sql.Tx, id int64, in RecurringInput, now string, userID int64) error {
	from := monthStart(in.EffectiveFrom)
	if from == "" {
		from = monthStart(in.StartOn)
	}
	var revID int64
	err := tx.QueryRowContext(ctx,
		`SELECT id FROM recurring_invoice_revision WHERE recurring_id = ? AND effective_from = ?`, id, from).
		Scan(&revID)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		res, err := tx.ExecContext(ctx, `
            INSERT INTO recurring_invoice_revision (recurring_id, effective_from, created_at, created_by)
            VALUES (?,?,?,?)`, id, from, now, userID)
		if err != nil {
			return err
		}
		revID, _ = res.LastInsertId()
	case err != nil:
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM recurring_invoice_line WHERE revision_id = ?`, revID); err != nil {
		return err
	}
	for i, l := range in.Lines {
		rate := taxCategoryRate[l.TaxCategory]
		qty := l.QuantityMilli
		if qty <= 0 {
			qty = 1000
		}
		unit := l.Unit
		if unit == "" {
			unit = "式"
		}
		if _, err := tx.ExecContext(ctx, `
            INSERT INTO recurring_invoice_line (revision_id, line_no, item_name, spec, quantity_milli,
                    unit, unit_price, tax_rate, tax_category, note, sort_order)
            VALUES (?,?,?,?,?,?,?,?,?,?,?)`,
			revID, i+1, l.ItemName, l.Spec, qty, unit, l.UnitPrice, rate, l.TaxCategory, l.Note, i); err != nil {
			return err
		}
	}
	return nil
}

// SetRecurringStatus は一時停止・再開・終了。
func (s *Service) SetRecurringStatus(ctx context.Context, id int64, status string, actor Actor) error {
	if status != RecurringActive && status != RecurringPaused && status != RecurringEnded {
		return invalid(map[string]string{"status": "状態が正しくありません。"})
	}
	return s.db.Tx(ctx, func(tx *sql.Tx) error {
		now := timeutil.NowString()
		var paused, ended any
		if status == RecurringPaused {
			paused = now
		}
		if status == RecurringEnded {
			ended = now
		}
		if _, err := tx.ExecContext(ctx, `
            UPDATE recurring_invoice SET status = ?, paused_at = ?, ended_at = ?,
                   updated_at = ?, updated_by = ?, version = version + 1
             WHERE id = ? AND deleted_at IS NULL`,
			status, paused, ended, now, actor.UserID, id); err != nil {
			return err
		}
		if err := refreshNextIssue(ctx, tx, id); err != nil {
			return err
		}
		return audit.Write(ctx, tx, actor.entry(audit.ActionUpdate, "recurring_invoice", id,
			"定期請求を「"+RecurringStatusLabel(status)+"」にしました", nil))
	})
}

// --- 生成 ------------------------------------------------------------------

// RecurringDue は、まだ作っていない発行の予定 1 件。
type RecurringDue struct {
	RecurringID int64  `json:"recurring_id"`
	Title       string `json:"title"`
	PeriodKey   string `json:"period_key"`
	IssueOn     string `json:"issue_on"`
}

// DueRecurring は、その日までに作るべきで、まだ作っていないものを返す。
//
// **親機が止まっていたぶんも拾う。**start_on から until までの発行日を全部並べ、
// 控え（run）に無いものを返す。次に起動したときに、対象の期間が画面に出る。
func (s *Service) DueRecurring(ctx context.Context, until string) ([]RecurringDue, error) {
	rows, err := s.db.Read().QueryContext(ctx, `
        SELECT id, title, start_on, end_on, issue_day, day_policy, interval_months
          FROM recurring_invoice
         WHERE deleted_at IS NULL AND status = 'active' AND start_on <= ?
         ORDER BY id`, until)
	if err != nil {
		return nil, err
	}
	type row struct {
		id                     int64
		title, startOn, policy string
		endOn                  *string
		issueDay, interval     int
	}
	var defs []row
	for rows.Next() {
		var d row
		if err := rows.Scan(&d.id, &d.title, &d.startOn, &d.endOn, &d.issueDay, &d.policy, &d.interval); err != nil {
			_ = rows.Close()
			return nil, err
		}
		defs = append(defs, d)
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	out := []RecurringDue{}
	for _, d := range defs {
		done := map[string]bool{}
		r2, err := s.db.Read().QueryContext(ctx,
			`SELECT period_key FROM recurring_invoice_run WHERE recurring_id = ?`, d.id)
		if err != nil {
			return nil, err
		}
		for r2.Next() {
			var k string
			if err := r2.Scan(&k); err != nil {
				_ = r2.Close()
				return nil, err
			}
			done[k] = true
		}
		if err := r2.Close(); err != nil {
			return nil, err
		}
		for _, sch := range schedule(d.startOn, d.endOn, until, d.issueDay, d.policy, d.interval) {
			if !done[sch.period] {
				out = append(out, RecurringDue{RecurringID: d.id, Title: d.title,
					PeriodKey: sch.period, IssueOn: sch.issueOn})
			}
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].IssueOn != out[j].IssueOn {
			return out[i].IssueOn < out[j].IssueOn
		}
		return out[i].RecurringID < out[j].RecurringID
	})
	return out, nil
}

// GenerateRecurring は、その期間ぶんの請求書を作る。
//
// **同じ (定期, 期間) は 1 回だけ。**控えの行を取れた側だけが請求書を作り、
// 取れなかった側は「すでに作られています」で何もしない。
func (s *Service) GenerateRecurring(ctx context.Context, id int64, periodKey string, actor Actor) (invoiceID int64, created bool, err error) {
	comp := LoadCompany(ctx, s.db.Read())
	err = s.db.Tx(ctx, func(tx *sql.Tx) error {
		var r Recurring
		var cname string
		err := tx.QueryRowContext(ctx, `
            SELECT r.id, r.title, r.customer_id, COALESCE(c.name,''), r.status, r.interval_months,
                   r.start_on, r.end_on, r.issue_day, r.day_policy, r.due_month_offset, r.due_day, r.note
              FROM recurring_invoice r LEFT JOIN customer c ON c.id = r.customer_id
             WHERE r.id = ? AND r.deleted_at IS NULL`, id).
			Scan(&r.ID, &r.Title, &r.CustomerID, &cname, &r.Status, &r.IntervalMonths,
				&r.StartOn, &r.EndOn, &r.IssueDay, &r.DayPolicy, &r.DueMonthOffset, &r.DueDay, &r.Note)
		if err != nil {
			return err
		}
		// その期間が、この定期請求の予定に入っているか
		var issueOn string
		for _, sch := range schedule(r.StartOn, r.EndOn, lastDayOfPeriod(periodKey), r.IssueDay, r.DayPolicy, r.IntervalMonths) {
			if sch.period == periodKey {
				issueOn = sch.issueOn
			}
		}
		now := timeutil.NowString()
		skip := func(reason string) error {
			_, e := tx.ExecContext(ctx, `
                INSERT INTO recurring_invoice_run (recurring_id, period_key, issue_on, status, reason, created_at, created_by)
                VALUES (?,?,?,'skipped',?,?,?)`, id, periodKey, firstDayOfPeriod(periodKey), reason, now, actor.UserID)
			if isUniqueErr(e) {
				return nil // すでに控えがある＝ほかが処理した
			}
			return e
		}
		if issueOn == "" {
			return skip("この月は発行日がありません（指定の日が無い月・期間の外）")
		}
		if r.Status != RecurringActive {
			return skip("定期請求が「" + RecurringStatusLabel(r.Status) + "」です")
		}
		revID, lines, err := recurringLinesFor(ctx, tx, id, issueOn)
		if err != nil {
			return err
		}
		if len(lines) == 0 {
			return skip("明細がありません")
		}

		// **すでに作っていないかを先に見る**（ふつうはここで止まる）
		var dummy int
		switch err := tx.QueryRowContext(ctx,
			`SELECT 1 FROM recurring_invoice_run WHERE recurring_id = ? AND period_key = ?`,
			id, periodKey).Scan(&dummy); {
		case err == nil:
			return nil // すでに作ってある（created は false のまま）
		case !errors.Is(err, sql.ErrNoRows):
			return err
		}

		docLines := NormalizeLines(toDocLines(lines))
		t := Compute(ToTaxLines(docLines), 0, comp.Rounding)
		on, _ := parseDocDate(issueOn)
		no, err := numbering.NextWithRetry(ctx, tx, numbering.CodeInvoice, on, comp.FiscalStart)
		if err != nil {
			return err
		}
		due := DueDate(issueOn, 31, r.DueMonthOffset, r.DueDay)
		ires, err := tx.ExecContext(ctx, `
            INSERT INTO invoice
                (invoice_no, customer_id, invoiced_on, period_from, period_to, payment_due_on, status,
                 subtotal, discount, tax_total, total, paid_amount, note, recurring_id,
                 created_at, created_by, updated_at, updated_by)
            VALUES (?,?,?,?,?,?, 'draft', ?,0,?,?,0,?,?,?,?,?,?)`,
			no, r.CustomerID, issueOn, firstDayOfPeriod(periodKey), lastDayOfPeriod(periodKey), due,
			t.Subtotal, t.TaxTotal, t.Total, r.Note, id, now, actor.UserID, now, actor.UserID)
		if err != nil {
			return err
		}
		invoiceID, _ = ires.LastInsertId()
		for _, l := range docLines {
			if _, err := tx.ExecContext(ctx, `
                INSERT INTO invoice_line (invoice_id, line_no, item_name, spec, quantity_milli, unit,
                        unit_price, tax_rate, amount, note)
                VALUES (?,?,?,?,?,?,?,?,?,?)`,
				invoiceID, l.LineNo, l.ItemName, l.Spec, l.QuantityMilli, l.Unit,
				l.UnitPrice, l.TaxRate, l.Amount, l.Note); err != nil {
				return translateDBError(err)
			}
		}
		if err := SaveTaxSummary(ctx, tx, "invoice", invoiceID, t.Rows); err != nil {
			return err
		}
		// **控えは、請求書を作ったあとに 1 回だけ入れる**（追記専用なので書き換えない）。
		// 同時にもう 1 つが進んでいたら、ここの一意で落ち、
		// **この取引ごと巻き戻る**（作りかけの請求書も残らない）
		if _, err := tx.ExecContext(ctx, `
            INSERT INTO recurring_invoice_run (recurring_id, period_key, revision_id, issue_on, status,
                                               invoice_id, created_at, created_by)
            VALUES (?,?,?,?,'generated',?,?,?)`,
			id, periodKey, revID, issueOn, invoiceID, now, actor.UserID); err != nil {
			if isUniqueErr(err) {
				return errAlreadyGenerated
			}
			return err
		}
		if err := refreshNextIssue(ctx, tx, id); err != nil {
			return err
		}
		created = true
		return audit.Write(ctx, tx, actor.entry(audit.ActionCreate, "invoice", invoiceID,
			fmt.Sprintf("定期請求「%s」から請求書 %s を作りました（%s ぶん・%s）",
				r.Title, no, periodKey, FormatYen(t.Total)), nil))
	})
	if errors.Is(err, errAlreadyGenerated) {
		// 同時にもう 1 つが作った。**こちらは何も残していない**ので、誤りにしない
		return 0, false, nil
	}
	return invoiceID, created, err
}

// errAlreadyGenerated は、同じ期間ぶんをほかが先に作ったときの印（取引を巻き戻すためだけに使う）。
var errAlreadyGenerated = errors.New("この期間の請求書は、すでに作られています")

// refreshNextIssue は「次に作る予定の発行日」を更新する。
func refreshNextIssue(ctx context.Context, tx *sql.Tx, id int64) error {
	var startOn, policy, status string
	var endOn *string
	var issueDay, interval int
	if err := tx.QueryRowContext(ctx, `
        SELECT start_on, end_on, issue_day, day_policy, interval_months, status
          FROM recurring_invoice WHERE id = ?`, id).
		Scan(&startOn, &endOn, &issueDay, &policy, &interval, &status); err != nil {
		return err
	}
	if status != RecurringActive {
		_, err := tx.ExecContext(ctx, `UPDATE recurring_invoice SET next_issue_on = NULL WHERE id = ?`, id)
		return err
	}
	done := map[string]bool{}
	rows, err := tx.QueryContext(ctx, `SELECT period_key FROM recurring_invoice_run WHERE recurring_id = ?`, id)
	if err != nil {
		return err
	}
	for rows.Next() {
		var k string
		if err := rows.Scan(&k); err != nil {
			_ = rows.Close()
			return err
		}
		done[k] = true
	}
	if err := rows.Close(); err != nil {
		return err
	}
	// 2 年先まで見て、まだ作っていないいちばん早い発行日
	until := timeutil.Now().In(timeutil.JST).AddDate(2, 0, 0).Format("2006-01-02")
	var next any
	for _, sch := range schedule(startOn, endOn, until, issueDay, policy, interval) {
		if !done[sch.period] {
			next = sch.issueOn
			break
		}
	}
	_, err = tx.ExecContext(ctx, `UPDATE recurring_invoice SET next_issue_on = ? WHERE id = ?`, next, id)
	return err
}

// --- 日付の決まり -----------------------------------------------------------

type sched struct{ period, issueOn string }

// schedule は start から until までの発行の予定を並べる。
//
//	issueDay = 31 は「月末」。
//	ほかの日で、その月に日が無いときは policy で決める:
//	  last_day … その月の末日
//	  skip     … その月は作らない（予定に入れない）
func schedule(startOn string, endOn *string, until string, issueDay int, policy string, interval int) []sched {
	start, err := time.Parse("2006-01-02", startOn)
	if err != nil {
		return nil
	}
	last, err := time.Parse("2006-01-02", until)
	if err != nil {
		return nil
	}
	var end time.Time
	hasEnd := false
	if endOn != nil && *endOn != "" {
		if e, err := time.Parse("2006-01-02", *endOn); err == nil {
			end, hasEnd = e, true
		}
	}
	if interval <= 0 {
		interval = 1
	}
	out := []sched{}
	cur := time.Date(start.Year(), start.Month(), 1, 0, 0, 0, 0, time.UTC)
	for i := 0; ; i++ {
		if cur.After(last) {
			break
		}
		if i > 400 { // 念のため（33 年ぶん）
			break
		}
		day, ok := issueDateIn(cur.Year(), cur.Month(), issueDay, policy)
		if ok {
			d := time.Date(cur.Year(), cur.Month(), day, 0, 0, 0, 0, time.UTC)
			inRange := !d.Before(start) && !d.After(last) && (!hasEnd || !d.After(end))
			if inRange {
				out = append(out, sched{period: cur.Format("2006-01"), issueOn: d.Format("2006-01-02")})
			}
		}
		cur = cur.AddDate(0, interval, 0)
	}
	return out
}

// issueDateIn は、その年月の発行日（無ければ ok = false）。
func issueDateIn(year int, month time.Month, issueDay int, policy string) (int, bool) {
	lastDay := time.Date(year, month+1, 0, 0, 0, 0, 0, time.UTC).Day()
	if issueDay >= 31 {
		return lastDay, true // 31 は「月末」
	}
	if issueDay <= lastDay {
		return issueDay, true
	}
	if policy == "skip" {
		return 0, false
	}
	return lastDay, true // last_day（既定）
}

func monthStart(s string) string {
	if len(s) >= 7 {
		return s[:7] + "-01"
	}
	return ""
}

func firstDayOfPeriod(periodKey string) string { return periodKey + "-01" }

func lastDayOfPeriod(periodKey string) string {
	t, err := time.Parse("2006-01", periodKey)
	if err != nil {
		return periodKey + "-28"
	}
	return time.Date(t.Year(), t.Month()+1, 0, 0, 0, 0, 0, time.UTC).Format("2006-01-02")
}

func isUniqueErr(err error) bool {
	return err != nil && strings.Contains(strings.ToLower(err.Error()), "unique")
}

func validateRecurring(in RecurringInput) error {
	errs := map[string]string{}
	if strings.TrimSpace(in.Title) == "" {
		errs["title"] = "名前を入れてください（例: 〇〇保守契約）。"
	}
	if in.CustomerID <= 0 {
		errs["customer_id"] = "お客様を選んでください。"
	}
	if !isDate(in.StartOn) {
		errs["start_on"] = "開始日を入れてください。"
	}
	if in.EndOn != "" && !isDate(in.EndOn) {
		errs["end_on"] = "終了日の日付が正しくありません。"
	}
	if in.EndOn != "" && isDate(in.StartOn) && in.EndOn < in.StartOn {
		errs["end_on"] = "終了日は開始日より後にしてください。"
	}
	if in.IssueDay < 1 || in.IssueDay > 31 {
		errs["issue_day"] = "発行日は 1〜31 で入れてください（31 は月末）。"
	}
	if in.DayPolicy != "" && in.DayPolicy != "last_day" && in.DayPolicy != "skip" {
		errs["day_policy"] = "その日が無い月の扱いが正しくありません。"
	}
	if in.IntervalMonths < 1 || in.IntervalMonths > 12 {
		errs["interval_months"] = "何か月ごとかは 1〜12 で入れてください。"
	}
	if in.DueMonthOffset < 0 || in.DueMonthOffset > 6 {
		errs["due_month_offset"] = "支払期日の月は 0〜6 で入れてください。"
	}
	if in.DueDay < 1 || in.DueDay > 31 {
		errs["due_day"] = "支払期日の日は 1〜31 で入れてください（31 は月末）。"
	}
	if len(in.Lines) == 0 {
		errs["lines"] = "明細を 1 行以上入れてください。"
	}
	for i, l := range in.Lines {
		if strings.TrimSpace(l.ItemName) == "" {
			errs[fmt.Sprintf("lines[%d].item_name", i)] = "品名を入れてください。"
		}
		if _, ok := taxCategoryRate[l.TaxCategory]; !ok {
			errs[fmt.Sprintf("lines[%d].tax_category", i)] = "税区分を選んでください。"
		}
		if l.UnitPrice < 0 {
			errs[fmt.Sprintf("lines[%d].unit_price", i)] = "単価にマイナスは入れられません。"
		}
	}
	if in.EffectiveFrom != "" && len(in.EffectiveFrom) < 7 {
		errs["effective_from"] = "いつから使うかは、年月（2026-10）で入れてください。"
	}
	if len(errs) > 0 {
		return invalid(errs)
	}
	return nil
}
