// Package expense は経費の申請（明細・領収書の添付・共通承認・精算）を扱う。
//
// 原則
//   - 申請中・承認済み・精算済みの経費は変更させない（DB のトリガでも拒否する）
//   - 承認は共通承認（expense_request）を通す。金額で承認のルートを分けられる
//   - 案件を指定した明細は、承認されると案件の原価（経費）に入る
//   - 領収書は添付ファイルとして付ける（本人と、経費を見る権限の範囲の人だけが見られる）
package expense

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"gyomu/app/internal/approval"
	"gyomu/app/internal/attach"
	"gyomu/app/internal/audit"
	"gyomu/app/internal/biz"
	"gyomu/app/internal/modules"
	"gyomu/app/internal/numbering"
	"gyomu/app/internal/opsscope"
	"gyomu/app/internal/rbac"
	"gyomu/app/internal/store"
	"gyomu/app/internal/timeutil"
	"gyomu/app/internal/trash"
)

// TargetExpense は経費の承認対象（approval_target_type.code）。
const TargetExpense = "expense_request"

// OwnerType は領収書を添付する先の種類（attachment.owner_type）。
const OwnerType = "expense_claim"

// StateError の種類。
const (
	CodeInvalidState = "invalid_state"
	CodeLocked       = "expense_locked"
	CodeNoLines      = "no_lines"
)

var statusLabels = map[string]string{
	"draft": "下書き", "pending": "承認待ち", "approved": "承認済み（精算待ち）", "returned": "差戻し",
	"rejected": "却下", "withdrawn": "取下げ", "paid": "精算済み",
}

var categoryLabels = map[string]string{
	"travel": "出張費", "transport": "交通費", "meal": "会議・食事代", "supplies": "消耗品費",
	"communication": "通信費", "entertainment": "接待交際費", "other": "その他",
}

// StatusLabel は状態の表示名。
func StatusLabel(status string) string { return statusLabels[status] }

// CategoryLabel は区分の表示名。
func CategoryLabel(c string) string {
	if v, ok := categoryLabels[c]; ok {
		return v
	}
	return c
}

// Editable は、申請した人が内容を直せる状態か（下書き・差戻し・取下げ）。
func Editable(status string) bool {
	return status == "draft" || status == "returned" || status == "withdrawn"
}

func init() {
	numbering.RegisterNumberedColumn(numbering.CodeExpense, "expense_claim", "claim_no")
	// 領収書を経費に添付できるようにする（本体と同じ権限を求める。見られる範囲は HTTP 層でも確かめる）
	attach.RegisterKind(attach.OwnerKind{
		Type: OwnerType, Label: "経費", Module: modules.Expense,
		ReadPermission: rbac.PermExpenseRead, WritePermission: rbac.PermExpenseCreate,
	})
}

// Service は経費の窓口。権限と見られる範囲の確認は呼び出し側（HTTP 層）で行う。
type Service struct {
	db       *store.DB
	approval *approval.Engine
	now      func() time.Time
}

// NewService を作る。経費の承認結果を反映する受け口も登録する。
func NewService(db *store.DB, engine *approval.Engine) *Service {
	registerHooks()
	return &Service{db: db, approval: engine, now: timeutil.Now}
}

// SetClock はテスト用に時計を差し替える。
func (s *Service) SetClock(fn func() time.Time) { s.now = fn }

func (s *Service) today() string { return timeutil.DateIn(s.now(), timeutil.JST) }

// ApprovalRequired は経費の申請に承認が必要な設定かを返す。
func (s *Service) ApprovalRequired(ctx context.Context) bool {
	if s.approval == nil {
		return false
	}
	ok, err := s.approval.IsRequired(ctx, TargetExpense)
	return err == nil && ok
}

func translateDBError(err error) error {
	if err != nil && strings.Contains(err.Error(), "expense_locked") {
		return biz.State(CodeLocked, "申請中・承認済み・精算済みの経費は変更できません。", "変更するときは、申請を取り下げてから直してください。")
	}
	return err
}

func isDate(v string) bool {
	_, err := time.Parse(timeutil.DateLayout, v)
	return err == nil && len(v) == 10
}

func nz(p *int64) any {
	if p == nil || *p == 0 {
		return nil
	}
	return *p
}

func nullID(v sql.NullInt64) *int64 {
	if !v.Valid {
		return nil
	}
	x := v.Int64
	return &x
}

// Yen は金額を「12,345」の形にする。
func Yen(n int64) string {
	s := strconv.FormatInt(n, 10)
	neg := strings.HasPrefix(s, "-")
	if neg {
		s = s[1:]
	}
	var b strings.Builder
	for i, r := range s {
		if i > 0 && (len(s)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(r)
	}
	if neg {
		return "-" + b.String()
	}
	return b.String()
}

// Line は経費の明細 1 行。金額は税込。
type Line struct {
	ID            int64  `json:"id"`
	LineNo        int    `json:"line_no"`
	SpentOn       string `json:"spent_on"`
	Category      string `json:"category"`
	CategoryLabel string `json:"category_label"`
	Description   string `json:"description"`
	Amount        int64  `json:"amount"`
	TaxRate       int    `json:"tax_rate"`
	ProjectID     *int64 `json:"project_id"`
	ProjectNo     string `json:"project_no"`
	ProjectName   string `json:"project_name"`
	// ProjectHidden は、案件を指定した明細だが、見る人がその案件を見てよくないため、案件の番号・名前・ID を空にしたこと
	ProjectHidden bool   `json:"project_hidden"`
	Note          string `json:"note"`
}

// Claim は経費の申請 1 件。
type Claim struct {
	ID             int64  `json:"id"`
	ClaimNo        string `json:"claim_no"`
	EmployeeID     int64  `json:"employee_id"`
	EmployeeName   string `json:"employee_name"`
	DepartmentID   *int64 `json:"department_id"`
	DepartmentName string `json:"department_name"`
	Title          string `json:"title"`
	Status         string `json:"status"`
	StatusLabel    string `json:"status_label"`
	Total          int64  `json:"total"`
	LineCount      int    `json:"line_count"`
	SubmittedAt    string `json:"submitted_at"`
	DecidedAt      string `json:"decided_at"`
	PaidOn         string `json:"paid_on"`
	Note           string `json:"note"`
	CreatedAt      string `json:"created_at"`
	UpdatedAt      string `json:"updated_at"`
	Version        int    `json:"version"`
	Lines          []Line `json:"lines,omitempty"`
}

const claimColumns = `c.id, c.claim_no, c.employee_id, e.last_name || ' ' || e.first_name, e.department_id, COALESCE(d.name, ''),
    c.title, c.status, c.total, (SELECT COUNT(*) FROM expense_line l WHERE l.claim_id = c.id),
    COALESCE(c.submitted_at, ''), COALESCE(c.decided_at, ''), COALESCE(c.paid_on, ''), c.note, c.created_at, c.updated_at, c.version`

const claimFrom = ` FROM expense_claim c JOIN employee e ON e.id = c.employee_id LEFT JOIN department d ON d.id = e.department_id `

func scanClaim(sc interface{ Scan(...any) error }) (Claim, error) {
	var c Claim
	var dept sql.NullInt64
	err := sc.Scan(&c.ID, &c.ClaimNo, &c.EmployeeID, &c.EmployeeName, &dept, &c.DepartmentName, &c.Title, &c.Status, &c.Total,
		&c.LineCount, &c.SubmittedAt, &c.DecidedAt, &c.PaidOn, &c.Note, &c.CreatedAt, &c.UpdatedAt, &c.Version)
	c.DepartmentID = nullID(dept)
	c.StatusLabel = statusLabels[c.Status]
	return c, err
}

func loadLines(ctx context.Context, q store.Queryer, claimID int64) ([]Line, error) {
	rows, err := q.QueryContext(ctx, `
        SELECT l.id, l.line_no, l.spent_on, l.category, l.description, l.amount, l.tax_rate, l.project_id,
               COALESCE(p.project_no, ''), COALESCE(p.name, ''), l.note
        FROM expense_line l LEFT JOIN project p ON p.id = l.project_id
        WHERE l.claim_id = ? ORDER BY l.line_no`, claimID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []Line{}
	for rows.Next() {
		var l Line
		var project sql.NullInt64
		if err := rows.Scan(&l.ID, &l.LineNo, &l.SpentOn, &l.Category, &l.Description, &l.Amount, &l.TaxRate, &project,
			&l.ProjectNo, &l.ProjectName, &l.Note); err != nil {
			return nil, err
		}
		l.ProjectID = nullID(project)
		l.CategoryLabel = CategoryLabel(l.Category)
		out = append(out, l)
	}
	return out, rows.Err()
}

func get(ctx context.Context, q store.Queryer, id int64, withLines bool) (*Claim, error) {
	c, err := scanClaim(q.QueryRowContext(ctx, `SELECT `+claimColumns+claimFrom+` WHERE c.id = ? AND c.deleted_at IS NULL`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, store.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if withLines {
		if c.Lines, err = loadLines(ctx, q, id); err != nil {
			return nil, err
		}
	}
	return &c, nil
}

// Get は経費 1 件を明細つきで返す。
func (s *Service) Get(ctx context.Context, id int64) (*Claim, error) {
	return get(ctx, s.db.Read(), id, true)
}

// Filter は一覧の条件。
type Filter struct {
	// Status は空ならすべて、open なら承認待ちと精算待ち、それ以外はその状態
	Status     string
	EmployeeID int64
	// SelfEmployeeID は見る人の社員 ID（ほかの人の下書きは見せない）
	SelfEmployeeID int64
	Q              string
	Limit          int
	Offset         int
	// Sort は並べ替えの指定（ListSort の項目。ゼロ値はいつもの並び順）。一覧と出力で同じ並び順にする
	Sort SortSpec
}

// listCond は一覧の絞り込み条件（見られる範囲・ほかの人の下書きを除く・状態・社員・検索）を組み立てる。
// 一覧と出力で同じ条件・同じ範囲を使うため、条件はここだけで作る。
func listCond(vis rbac.Visibility, f Filter) (string, []any) {
	clause, args := vis.DepartmentFilter("e.department_id", "e.id")
	where := []string{"c.deleted_at IS NULL", clause, "(c.status <> 'draft' OR c.employee_id = ?)"}
	args = append(args, f.SelfEmployeeID)
	switch f.Status {
	case "":
	case "open":
		where = append(where, "c.status IN ('pending', 'approved')")
	default:
		where = append(where, "c.status = ?")
		args = append(args, f.Status)
	}
	if f.EmployeeID > 0 {
		where = append(where, "c.employee_id = ?")
		args = append(args, f.EmployeeID)
	}
	if q := strings.TrimSpace(f.Q); q != "" {
		where = append(where, "(c.claim_no LIKE ? OR c.title LIKE ? OR (e.last_name || e.first_name) LIKE ?)")
		like := "%" + q + "%"
		args = append(args, like, like, like)
	}
	return strings.Join(where, " AND "), args
}

// List は見られる範囲の経費を新しい順に返す（明細は含めない）。
func (s *Service) List(ctx context.Context, vis rbac.Visibility, f Filter) ([]Claim, int, error) {
	cond, args := listCond(vis, f)
	q := s.db.Read()
	var total int
	if err := q.QueryRowContext(ctx, `SELECT COUNT(*)`+claimFrom+` WHERE `+cond, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	limit := f.Limit
	if limit <= 0 || limit > 500 {
		limit = 50
	}
	rows, err := q.QueryContext(ctx, `SELECT `+claimColumns+claimFrom+` WHERE `+cond+` ORDER BY `+ListSort.OrderBy(f.Sort)+` LIMIT ? OFFSET ?`,
		append(args, limit, f.Offset)...)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = rows.Close() }()
	out := []Claim{}
	for rows.Next() {
		c, err := scanClaim(rows)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, c)
	}
	return out, total, rows.Err()
}

// LineInput は明細の入力。
type LineInput struct {
	SpentOn     string
	Category    string
	Description string
	Amount      int64
	TaxRate     int
	ProjectID   *int64
	Note        string
}

// ClaimInput は経費の入力。
type ClaimInput struct {
	ID         int64
	EmployeeID int64
	Title      string
	Note       string
	Lines      []LineInput
	Version    int
	RequestKey string
	// Projects は、明細に指定できる案件の範囲（案件を見る権限の範囲）。範囲の外の案件は、無い案件と同じ誤り。
	// KeepProjects は、いまの明細の案件（範囲の外になっていても、そのまま保存できる）。nil なら限らない（業務の内部処理・テスト用）
	Projects     *opsscope.Access
	KeepProjects map[int64]bool
}

func (s *Service) validate(ctx context.Context, q store.Queryer, in *ClaimInput) error {
	errs := map[string]string{}
	in.Title = strings.TrimSpace(in.Title)
	if in.Title == "" || len([]rune(in.Title)) > 100 {
		errs["title"] = "件名を 100 文字以内で入力してください（例: 9 月分の交通費）。"
	}
	if len([]rune(in.Note)) > 1000 {
		errs["note"] = "メモは 1000 文字以内にしてください。"
	}
	if len(in.Lines) > 100 {
		errs["lines"] = "明細は 100 行までにしてください。"
	}
	today := s.today()
	for i := range in.Lines {
		l := &in.Lines[i]
		key := fmt.Sprintf("lines.%d.", i)
		l.Description = strings.TrimSpace(l.Description)
		if !isDate(l.SpentOn) {
			errs[key+"spent_on"] = "使った日を選んでください。"
		} else if l.SpentOn > today {
			errs[key+"spent_on"] = "まだ来ていない日は選べません。"
		}
		if _, ok := categoryLabels[l.Category]; !ok {
			errs[key+"category"] = "区分を選んでください。"
		}
		if l.Description == "" || len([]rune(l.Description)) > 200 {
			errs[key+"description"] = "内容を 200 文字以内で入力してください（例: 〇〇駅〜△△駅 往復）。"
		}
		if l.Amount <= 0 || l.Amount > 10_000_000 {
			errs[key+"amount"] = "金額は 1〜10,000,000 円で入力してください。"
		}
		if l.TaxRate != 0 && l.TaxRate != 8 && l.TaxRate != 10 {
			errs[key+"tax_rate"] = "税率を選んでください。"
		}
		if l.ProjectID != nil && *l.ProjectID != 0 {
			var status string
			query := `SELECT p.status FROM project p WHERE p.id = ? AND p.deleted_at IS NULL`
			args := []any{*l.ProjectID}
			if in.Projects != nil && !in.KeepProjects[*l.ProjectID] {
				c, ca := in.Projects.Clause(opsscope.Project, "p")
				query += " AND " + c
				args = append(args, ca...)
			}
			err := q.QueryRowContext(ctx, query, args...).Scan(&status)
			switch {
			case errors.Is(err, sql.ErrNoRows) || (err == nil && status == "cancelled"):
				errs[key+"project_id"] = "案件が見つかりません（中止した案件は選べません）。"
			case err != nil:
				return err
			}
		}
	}
	if len(errs) > 0 {
		return biz.Invalid(errs)
	}
	return nil
}

func insertLines(ctx context.Context, tx *sql.Tx, claimID int64, lines []LineInput) error {
	for i, l := range lines {
		if _, err := tx.ExecContext(ctx, `
            INSERT INTO expense_line (claim_id, line_no, spent_on, category, description, amount, tax_rate, project_id, note)
            VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			claimID, i+1, l.SpentOn, l.Category, l.Description, l.Amount, l.TaxRate, nz(l.ProjectID), strings.TrimSpace(l.Note)); err != nil {
			return translateDBError(err)
		}
	}
	return nil
}

// Save は経費を作る・直す（下書き・差戻し・取下げのときだけ直せる）。同じ request_key の再送は作らない。
func (s *Service) Save(ctx context.Context, in ClaimInput, actor biz.Actor) (int64, error) {
	if err := s.validate(ctx, s.db.Read(), &in); err != nil {
		return 0, err
	}
	var total int64
	for _, l := range in.Lines {
		total += l.Amount
	}
	id := in.ID
	err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		now := timeutil.NowString()
		if id == 0 {
			rid, found, err := biz.LookupRequestKey(ctx, tx, in.RequestKey, "expense_claim", actor.UserID)
			if err != nil {
				return err
			}
			if found {
				id = rid
				return nil
			}
			var n int
			if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM employee WHERE id = ? AND deleted_at IS NULL`, in.EmployeeID).Scan(&n); err != nil {
				return err
			}
			if n == 0 {
				return biz.InvalidField("employee_id", "社員が見つかりません。")
			}
			fiscal, err := numbering.FiscalYearStartMonth(ctx, tx)
			if err != nil {
				return err
			}
			no, err := numbering.NextWithRetry(ctx, tx, numbering.CodeExpense, s.now().In(timeutil.JST), fiscal)
			if err != nil {
				return err
			}
			res, err := tx.ExecContext(ctx, `
                INSERT INTO expense_claim (claim_no, employee_id, title, status, total, note, created_at, created_by, updated_at, updated_by)
                VALUES (?, ?, ?, 'draft', ?, ?, ?, ?, ?, ?)`,
				no, in.EmployeeID, in.Title, total, strings.TrimSpace(in.Note), now, actor.UserID, now, actor.UserID)
			if err != nil {
				return err
			}
			if id, err = res.LastInsertId(); err != nil {
				return err
			}
			if err := insertLines(ctx, tx, id, in.Lines); err != nil {
				return err
			}
			if err := biz.SaveRequestKey(ctx, tx, in.RequestKey, "expense_claim", id, actor.UserID); err != nil {
				return err
			}
			return audit.Write(ctx, tx, actor.Entry(audit.ActionCreate, "expense_claim", id,
				fmt.Sprintf("経費 %s「%s」（%s 円）を作りました", no, in.Title, Yen(total)), nil))
		}
		cur, err := get(ctx, tx, id, false)
		if err != nil {
			return err
		}
		if !Editable(cur.Status) {
			return biz.State(CodeLocked, "申請中・承認済み・精算済み・却下の経費は変更できません。", "変更するときは、申請を取り下げてから直してください。")
		}
		res, err := tx.ExecContext(ctx, `
            UPDATE expense_claim SET title = ?, total = ?, note = ?, updated_at = ?, updated_by = ?, version = version + 1
            WHERE id = ? AND deleted_at IS NULL AND version = ? AND status IN ('draft', 'returned', 'withdrawn')`,
			in.Title, total, strings.TrimSpace(in.Note), now, actor.UserID, id, in.Version)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return store.ErrConflict
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM expense_line WHERE claim_id = ?`, id); err != nil {
			return translateDBError(err)
		}
		if err := insertLines(ctx, tx, id, in.Lines); err != nil {
			return err
		}
		return audit.Write(ctx, tx, actor.Entry(audit.ActionUpdate, "expense_claim", id,
			fmt.Sprintf("経費 %s「%s」（%s 円）を直しました", cur.ClaimNo, in.Title, Yen(total)), nil))
	})
	return id, err
}

// Submit は経費を申請する。承認を使わない設定なら、その場で承認済み（精算待ち）にする。
// 戻り値の approved は、その場で承認済みにしたかどうか。
func (s *Service) Submit(ctx context.Context, id int64, actor biz.Actor) (bool, error) {
	c, err := get(ctx, s.db.Read(), id, true)
	if err != nil {
		return false, err
	}
	if !Editable(c.Status) {
		return false, biz.State(CodeInvalidState, "この経費は、いまは申請できません（"+c.StatusLabel+"）。", "画面を再読み込みしてください。")
	}
	if len(c.Lines) == 0 || c.Total <= 0 {
		return false, biz.State(CodeNoLines, "明細が 1 行も無いため申請できません。", "使った日・内容・金額を入力してください。")
	}
	if !s.ApprovalRequired(ctx) {
		err := s.db.Tx(ctx, func(tx *sql.Tx) error {
			now := timeutil.NowString()
			res, err := tx.ExecContext(ctx, `
                UPDATE expense_claim SET status = 'approved', submitted_at = ?, decided_at = ?, updated_at = ?, updated_by = ?, version = version + 1
                WHERE id = ? AND deleted_at IS NULL AND status IN ('draft', 'returned', 'withdrawn')`, now, now, now, actor.UserID, id)
			if err != nil {
				return err
			}
			if n, _ := res.RowsAffected(); n == 0 {
				return store.ErrConflict
			}
			return audit.Write(ctx, tx, actor.Entry(audit.ActionUpdate, "expense_claim", id,
				fmt.Sprintf("経費 %s を申請しました（承認を使わない設定のため、そのまま精算待ちにしました）", c.ClaimNo), nil))
		})
		return err == nil, err
	}
	_, err = s.approval.Submit(ctx, approval.SubmitInput{
		TargetType: TargetExpense, TargetID: id, Amount: c.Total, RequesterUserID: actor.UserID,
		Title:   fmt.Sprintf("経費 %s「%s」%s 円", c.ClaimNo, c.Title, Yen(c.Total)),
		Comment: c.Note, IP: actor.IP, UserAgent: actor.UserAgent, RequestID: actor.RequestID,
	})
	return false, err
}

// Withdraw は承認待ち・差戻しの申請を取り下げる（取り下げると、また直せる・削除できる）。
func (s *Service) Withdraw(ctx context.Context, id int64, actor biz.Actor) error {
	req, err := s.approval.Current(ctx, TargetExpense, id)
	if err != nil {
		return err
	}
	if req == nil || (req.Status != approval.StatusPending && req.Status != approval.StatusReturned) {
		return biz.State(CodeInvalidState, "承認待ち・差戻しの申請ではないため、取り下げられません。", "画面を再読み込みしてください。")
	}
	_, err = s.approval.Act(ctx, approval.ActInput{
		RequestID: req.ID, Action: approval.ActionWithdraw, ActorUserID: actor.UserID,
		IP: actor.IP, UserAgent: actor.UserAgent, ReqID: actor.RequestID,
	})
	return err
}

// Delete は下書き・取下げの経費を削除する。
func (s *Service) Delete(ctx context.Context, id int64, actor biz.Actor) error {
	return s.db.Tx(ctx, func(tx *sql.Tx) error {
		c, err := get(ctx, tx, id, false)
		if err != nil {
			return err
		}
		switch c.Status {
		case "draft", "withdrawn":
		case "returned":
			return biz.State(CodeInvalidState, "差戻しの経費は、先に「取り下げる」を押してから削除してください。", "")
		default:
			return biz.State(CodeInvalidState, "申請中・承認済み・精算済み・却下の経費は削除できません。", "")
		}
		if _, err := tx.ExecContext(ctx, `UPDATE expense_claim SET deleted_at = ?, updated_by = ?, version = version + 1 WHERE id = ?`,
			timeutil.NowString(), actor.UserID, id); err != nil {
			return err
		}
		if err := trash.Record(ctx, tx, trash.Entry{Kind: trash.KindExpense, RecordID: id, Label: c.ClaimNo + " " + c.Title, Actor: actor}); err != nil {
			return err
		}
		return audit.Write(ctx, tx, actor.Entry(audit.ActionDelete, "expense_claim", id, fmt.Sprintf("経費 %s「%s」を削除しました（ごみ箱へ）", c.ClaimNo, c.Title), nil))
	})
}

// Settle は承認済みの経費を精算済みにする（まとめて。1 件でも精算できないものがあれば何もしない）。
func (s *Service) Settle(ctx context.Context, ids []int64, paidOn string, actor biz.Actor) (int, error) {
	seen := map[int64]bool{}
	var list []int64
	for _, id := range ids {
		if id > 0 && !seen[id] {
			seen[id] = true
			list = append(list, id)
		}
	}
	if len(list) == 0 || len(list) > 200 {
		return 0, biz.InvalidField("ids", "精算する経費を選んでください（一度に 200 件まで）。")
	}
	today := s.today()
	if paidOn == "" {
		paidOn = today
	}
	if !isDate(paidOn) || paidOn > today {
		return 0, biz.InvalidField("paid_on", "精算した日（支払った日）を選んでください（まだ来ていない日は選べません）。")
	}
	err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		now := timeutil.NowString()
		for _, id := range list {
			c, err := get(ctx, tx, id, false)
			if err != nil {
				return err
			}
			if c.Status != "approved" {
				return biz.State(CodeInvalidState,
					fmt.Sprintf("%s は「%s」のため精算できません（精算できるのは承認済みの経費だけです）。", c.ClaimNo, c.StatusLabel), "選び直してください。")
			}
			if _, err := tx.ExecContext(ctx, `
                UPDATE expense_claim SET status = 'paid', paid_on = ?, paid_by = ?, updated_at = ?, updated_by = ?, version = version + 1
                WHERE id = ? AND status = 'approved'`, paidOn, actor.UserID, now, actor.UserID, id); err != nil {
				return err
			}
			if err := audit.Write(ctx, tx, actor.Entry(audit.ActionUpdate, "expense_claim", id,
				fmt.Sprintf("経費 %s（%s 円）を精算しました（%s）", c.ClaimNo, Yen(c.Total), paidOn), nil)); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return len(list), nil
}

// Unsettle は精算を取り消す（承認済み・精算待ちに戻す）。
func (s *Service) Unsettle(ctx context.Context, id int64, reason string, actor biz.Actor) error {
	r := strings.TrimSpace(reason)
	if r == "" || len([]rune(r)) > 500 {
		return biz.InvalidField("reason", "精算を取り消す理由を 500 文字以内で入力してください。")
	}
	return s.db.Tx(ctx, func(tx *sql.Tx) error {
		c, err := get(ctx, tx, id, false)
		if err != nil {
			return err
		}
		if c.Status != "paid" {
			return biz.State(CodeInvalidState, "精算済みの経費ではありません。", "画面を再読み込みしてください。")
		}
		if _, err := tx.ExecContext(ctx, `
            UPDATE expense_claim SET status = 'approved', paid_on = NULL, paid_by = NULL, updated_at = ?, updated_by = ?, version = version + 1
            WHERE id = ? AND status = 'paid'`, timeutil.NowString(), actor.UserID, id); err != nil {
			return err
		}
		return audit.Write(ctx, tx, actor.Entry(audit.ActionUpdate, "expense_claim", id,
			fmt.Sprintf("経費 %s の精算を取り消しました", c.ClaimNo), map[string]any{"reason": r}))
	})
}

func registerHooks() {
	decide := func(status string) func(ctx context.Context, tx *sql.Tx, req *approval.Request) error {
		return func(ctx context.Context, tx *sql.Tx, req *approval.Request) error {
			now := timeutil.NowString()
			_, err := tx.ExecContext(ctx, `
                UPDATE expense_claim SET status = ?, decided_at = ?, updated_at = ?, version = version + 1
                WHERE id = ? AND status = 'pending'`, status, now, now, req.TargetID)
			return err
		}
	}
	approval.RegisterHook(TargetExpense, approval.Hook{
		OnSubmitted: func(ctx context.Context, tx *sql.Tx, req *approval.Request) error {
			now := timeutil.NowString()
			res, err := tx.ExecContext(ctx, `
                UPDATE expense_claim SET status = 'pending', submitted_at = ?, decided_at = NULL, updated_at = ?, version = version + 1
                WHERE id = ? AND deleted_at IS NULL AND status IN ('draft', 'returned', 'withdrawn')`, now, now, req.TargetID)
			if err != nil {
				return err
			}
			if n, _ := res.RowsAffected(); n == 0 {
				return biz.State(CodeInvalidState, "この経費は、もう申請できません。", "経費の画面から申請し直してください。")
			}
			return nil
		},
		OnApproved: decide("approved"),
		OnReturned: decide("returned"),
		OnRejected: decide("rejected"),
		OnWithdrawn: func(ctx context.Context, tx *sql.Tx, req *approval.Request) error {
			now := timeutil.NowString()
			_, err := tx.ExecContext(ctx, `
                UPDATE expense_claim SET status = 'withdrawn', decided_at = ?, updated_at = ?, version = version + 1
                WHERE id = ? AND status IN ('pending', 'returned')`, now, now, req.TargetID)
			return err
		},
	})
}
