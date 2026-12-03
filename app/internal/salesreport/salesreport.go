// Package salesreport は営業日報（日々の訪問・連絡と、その結果・次の対応）を扱う。
//
// 原則
//
//   - **二重入力にしない。**顧客に紐づく明細は、顧客の活動記録（customer_activity）
//     そのものを作る。日報から入れた活動は顧客の画面にも出るし、顧客の画面から
//     入れた活動を日報へ取り込める
//   - 1 人 1 日に 1 つ。同じ日の日報を 2 つ作らない（DB の一意でも止める）
//   - **他人の日報は書き換えない。**本人以外が直せるのは、確認のコメントと状態だけ
//   - 提出したあとに書き換えたときは、**書き換える前の姿を丸ごと残す**
//
// 今回やらないこと（2026-09-25 の持ち主の指示）
//
//	営業パイプライン・売上予測・見込客の育成。日々の報告と次の対応まで。
package salesreport

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"gyomu/app/internal/biz"
	"gyomu/app/internal/store"
	"gyomu/app/internal/timeutil"
)

// 状態。
const (
	StatusDraft     = "draft"     // 下書き
	StatusSubmitted = "submitted" // 提出した
	StatusReviewed  = "reviewed"  // 上長が確認した
	StatusReturned  = "returned"  // 差し戻された
)

// StateError の種類。
const (
	CodeInvalidState = "invalid_state"
	CodeNotOwner     = "not_owner"
	CodeNoEntries    = "no_entries"
	CodeDuplicate    = "duplicate_report"
	// CodeNoEmployee は、社員として登録されていない利用者（日報は社員に紐づく）
	CodeNoEmployee = "no_employee"
)

var statusLabels = map[string]string{
	StatusDraft: "下書き", StatusSubmitted: "提出済み", StatusReviewed: "確認済み", StatusReturned: "差戻し",
}

var kindLabels = map[string]string{
	"visit": "訪問", "call": "電話", "email": "メール", "meeting": "打合せ", "other": "その他",
}

// StatusLabel は状態の表示名。
func StatusLabel(s string) string { return statusLabels[s] }

// KindLabel は活動の種類の表示名。
func KindLabel(k string) string {
	if v, ok := kindLabels[k]; ok {
		return v
	}
	return k
}

// Report は日報 1 件。
type Report struct {
	ID            int64   `json:"id"`
	ReportDate    string  `json:"report_date"`
	EmployeeID    int64   `json:"employee_id"`
	EmployeeName  string  `json:"employee_name"`
	DepartmentID  *int64  `json:"department_id"`
	DepartmentNm  string  `json:"department_name"`
	Status        string  `json:"status"`
	StatusLabel   string  `json:"status_label"`
	Summary       string  `json:"summary"`
	SubmittedAt   *string `json:"submitted_at"`
	ReviewedBy    *int64  `json:"reviewed_by"`
	ReviewerName  string  `json:"reviewer_name"`
	ReviewedAt    *string `json:"reviewed_at"`
	ReviewComment string  `json:"review_comment"`
	Entries       []Entry `json:"entries"`
	Version       int     `json:"version"`
	// CanEdit は、いま見ている人がこの日報を書き換えられるか（画面のボタンの出し分け）
	CanEdit   bool `json:"can_edit"`
	CanReview bool `json:"can_review"`
}

// Entry は日報の明細 1 件（1 回の訪問・連絡）。
type Entry struct {
	ID           int64   `json:"id"`
	CustomerID   *int64  `json:"customer_id"`
	CustomerName string  `json:"customer_name"`
	ContactID    *int64  `json:"contact_id"`
	ContactName  string  `json:"contact_name"`
	Kind         string  `json:"kind"`
	KindLabel    string  `json:"kind_label"`
	Content      string  `json:"content"`
	Result       string  `json:"result"`
	NextAction   string  `json:"next_action"`
	NextActionOn *string `json:"next_action_on"`
	// ActivityID は、この明細が作った顧客の活動記録（顧客を選んだときだけ）
	ActivityID *int64 `json:"customer_activity_id"`
	SortOrder  int    `json:"sort_order"`
}

// Input は日報の保存の入力。
type Input struct {
	ReportDate string       `json:"report_date"`
	EmployeeID int64        `json:"employee_id"`
	Summary    string       `json:"summary"`
	Entries    []EntryInput `json:"entries"`
	// Reason は、提出したあとに書き換えるときの理由（そのときだけ必須）
	Reason string `json:"reason"`
}

// EntryInput は明細の入力。
type EntryInput struct {
	CustomerID   *int64  `json:"customer_id"`
	ContactID    *int64  `json:"contact_id"`
	ContactName  string  `json:"contact_name"`
	Kind         string  `json:"kind"`
	Content      string  `json:"content"`
	Result       string  `json:"result"`
	NextAction   string  `json:"next_action"`
	NextActionOn *string `json:"next_action_on"`
	// ActivityID を入れると、**すでにある活動記録を日報へ取り込む**（新しく作らない）
	ActivityID *int64 `json:"customer_activity_id"`
}

// Viewer は、いま見ている人。
type Viewer struct {
	UserID     int64
	EmployeeID int64
	// ReadAll は、ほかの人の日報も見られるか
	ReadAll bool
	// Review は、確認・差し戻しができるか
	Review bool
	// DeptIDs は、見てよい部署（ReadAll でないときの範囲。空なら自分だけ）
	DeptIDs []int64
}

// Service は日報の業務。
type Service struct {
	db  *store.DB
	now func() time.Time
}

// NewService を作る。
func NewService(db *store.DB) *Service {
	return &Service{db: db, now: timeutil.Now}
}

func (s *Service) nowStr() string { return timeutil.Format(s.now()) }

// --- 読み ------------------------------------------------------------------

// ListFilter は一覧の絞り込み。
type ListFilter struct {
	From       string
	To         string
	EmployeeID int64
	CustomerID int64
	Status     string
	Keyword    string
	Limit      int
	Offset     int
}

// List は日報の一覧（新しい順）。**見てよいものだけ**を返す。
func (s *Service) List(ctx context.Context, v Viewer, f ListFilter) ([]Report, int, error) {
	where := []string{"r.deleted_at IS NULL"}
	args := []any{}
	if f.From != "" {
		where = append(where, "r.report_date >= ?")
		args = append(args, f.From)
	}
	if f.To != "" {
		where = append(where, "r.report_date <= ?")
		args = append(args, f.To)
	}
	if f.EmployeeID > 0 {
		where = append(where, "r.employee_id = ?")
		args = append(args, f.EmployeeID)
	}
	if f.Status != "" {
		where = append(where, "r.status = ?")
		args = append(args, f.Status)
	}
	if f.CustomerID > 0 {
		where = append(where, "EXISTS (SELECT 1 FROM sales_report_entry e WHERE e.report_id = r.id AND e.customer_id = ?)")
		args = append(args, f.CustomerID)
	}
	if kw := strings.TrimSpace(f.Keyword); kw != "" {
		where = append(where,
			`(r.summary LIKE ? ESCAPE '\' OR EXISTS (SELECT 1 FROM sales_report_entry e
			  WHERE e.report_id = r.id AND (e.content LIKE ? ESCAPE '\' OR e.result LIKE ? ESCAPE '\'
			                                OR e.next_action LIKE ? ESCAPE '\' OR e.contact_name LIKE ? ESCAPE '\')))`)
		like := "%" + escapeLike(kw) + "%"
		args = append(args, like, like, like, like, like)
	}
	// **見てよい範囲**（ほかの人の日報を見る権限が無ければ、自分のものだけ）
	if !v.ReadAll {
		if len(v.DeptIDs) > 0 {
			ph := strings.TrimRight(strings.Repeat("?,", len(v.DeptIDs)), ",")
			where = append(where, "(r.employee_id = ? OR r.department_id IN ("+ph+"))")
			args = append(args, v.EmployeeID)
			for _, d := range v.DeptIDs {
				args = append(args, d)
			}
		} else {
			where = append(where, "r.employee_id = ?")
			args = append(args, v.EmployeeID)
		}
	}
	cond := strings.Join(where, " AND ")

	var total int
	if err := s.db.Read().QueryRowContext(ctx,
		`SELECT COUNT(*) FROM sales_report r WHERE `+cond, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	limit := f.Limit
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	q := `
        SELECT r.id, r.report_date, r.employee_id, COALESCE(e.last_name || ' ' || e.first_name,''), r.department_id, COALESCE(d.name,''),
               r.status, r.summary, r.submitted_at, r.reviewed_by, COALESCE(u.display_name,''),
               r.reviewed_at, r.review_comment, r.version
          FROM sales_report r
          LEFT JOIN employee   e ON e.id = r.employee_id
          LEFT JOIN department d ON d.id = r.department_id
          LEFT JOIN app_user   u ON u.id = r.reviewed_by
         WHERE ` + cond + `
         ORDER BY r.report_date DESC, r.id DESC
         LIMIT ? OFFSET ?`
	rows, err := s.db.Read().QueryContext(ctx, q, append(append([]any{}, args...), limit, f.Offset)...)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = rows.Close() }()
	var list []Report
	for rows.Next() {
		var r Report
		if err := rows.Scan(&r.ID, &r.ReportDate, &r.EmployeeID, &r.EmployeeName, &r.DepartmentID, &r.DepartmentNm,
			&r.Status, &r.Summary, &r.SubmittedAt, &r.ReviewedBy, &r.ReviewerName,
			&r.ReviewedAt, &r.ReviewComment, &r.Version); err != nil {
			return nil, 0, err
		}
		r.StatusLabel = StatusLabel(r.Status)
		r.CanEdit = canEdit(v, r)
		r.CanReview = canReview(v, r)
		list = append(list, r)
	}
	return list, total, rows.Err()
}

// Get は日報 1 件（明細つき）。見てよくなければ sql.ErrNoRows と同じ扱いにする。
func (s *Service) Get(ctx context.Context, v Viewer, id int64) (*Report, error) {
	var r Report
	err := s.db.Read().QueryRowContext(ctx, `
        SELECT r.id, r.report_date, r.employee_id, COALESCE(e.last_name || ' ' || e.first_name,''), r.department_id, COALESCE(d.name,''),
               r.status, r.summary, r.submitted_at, r.reviewed_by, COALESCE(u.display_name,''),
               r.reviewed_at, r.review_comment, r.version
          FROM sales_report r
          LEFT JOIN employee   e ON e.id = r.employee_id
          LEFT JOIN department d ON d.id = r.department_id
          LEFT JOIN app_user   u ON u.id = r.reviewed_by
         WHERE r.id = ? AND r.deleted_at IS NULL`, id).
		Scan(&r.ID, &r.ReportDate, &r.EmployeeID, &r.EmployeeName, &r.DepartmentID, &r.DepartmentNm,
			&r.Status, &r.Summary, &r.SubmittedAt, &r.ReviewedBy, &r.ReviewerName,
			&r.ReviewedAt, &r.ReviewComment, &r.Version)
	if err != nil {
		return nil, err
	}
	if !canSee(v, r) {
		// **あるかどうかも知らせない**（ほかの人の日報の有無が漏れないように）
		return nil, sql.ErrNoRows
	}
	r.StatusLabel = StatusLabel(r.Status)
	r.CanEdit = canEdit(v, r)
	r.CanReview = canReview(v, r)
	entries, err := s.entries(ctx, s.db.Read(), id)
	if err != nil {
		return nil, err
	}
	r.Entries = entries
	return &r, nil
}

func (s *Service) entries(ctx context.Context, q store.Queryer, reportID int64) ([]Entry, error) {
	rows, err := q.QueryContext(ctx, `
        SELECT e.id, e.customer_id, COALESCE(c.name,''), e.contact_id, e.contact_name,
               e.kind, e.content, e.result, e.next_action, e.next_action_on,
               e.customer_activity_id, e.sort_order
          FROM sales_report_entry e
          LEFT JOIN customer c ON c.id = e.customer_id
         WHERE e.report_id = ?
         ORDER BY e.sort_order, e.id`, reportID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	list := []Entry{}
	for rows.Next() {
		var e Entry
		if err := rows.Scan(&e.ID, &e.CustomerID, &e.CustomerName, &e.ContactID, &e.ContactName,
			&e.Kind, &e.Content, &e.Result, &e.NextAction, &e.NextActionOn,
			&e.ActivityID, &e.SortOrder); err != nil {
			return nil, err
		}
		e.KindLabel = KindLabel(e.Kind)
		list = append(list, e)
	}
	return list, rows.Err()
}

// History は、提出したあとの書き換えなどの記録。
type History struct {
	ID       int64  `json:"id"`
	Action   string `json:"action"`
	Reason   string `json:"reason"`
	ActedAt  string `json:"acted_at"`
	ActedBy  *int64 `json:"acted_by"`
	ActorNm  string `json:"actor_name"`
	HasBefor bool   `json:"has_before"`
}

// History は日報の記録を新しい順に返す。
func (s *Service) History(ctx context.Context, v Viewer, reportID int64) ([]History, error) {
	if _, err := s.Get(ctx, v, reportID); err != nil {
		return nil, err
	}
	rows, err := s.db.Read().QueryContext(ctx, `
        SELECT h.id, h.action, h.reason, h.acted_at, h.acted_by, COALESCE(u.display_name,''),
               CASE WHEN h.before_json <> '' THEN 1 ELSE 0 END
          FROM sales_report_history h
          LEFT JOIN app_user u ON u.id = h.acted_by
         WHERE h.report_id = ?
         ORDER BY h.id DESC`, reportID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	list := []History{}
	for rows.Next() {
		var h History
		var hasBefore int
		if err := rows.Scan(&h.ID, &h.Action, &h.Reason, &h.ActedAt, &h.ActedBy, &h.ActorNm, &hasBefore); err != nil {
			return nil, err
		}
		h.HasBefor = hasBefore == 1
		list = append(list, h)
	}
	return list, rows.Err()
}

// --- 見てよいか・直してよいか ------------------------------------------------

func canSee(v Viewer, r Report) bool {
	if v.ReadAll || r.EmployeeID == v.EmployeeID {
		return true
	}
	if r.DepartmentID != nil {
		for _, d := range v.DeptIDs {
			if d == *r.DepartmentID {
				return true
			}
		}
	}
	return false
}

// canEdit は、**本人だけ**が書き換えられる（確認済みのものは書き換えない）。
func canEdit(v Viewer, r Report) bool {
	return r.EmployeeID == v.EmployeeID && r.Status != StatusReviewed
}

// canReview は、上長（確認の権限を持ち、**自分の日報ではない**）かどうか。
func canReview(v Viewer, r Report) bool {
	return v.Review && r.EmployeeID != v.EmployeeID &&
		(r.Status == StatusSubmitted || r.Status == StatusReviewed)
}

// --- 書き ------------------------------------------------------------------

// Save は日報を作る・書き換える（id が 0 なら新しく作る）。
//
// **他人の日報は書き換えない。**提出したあとの書き換えは、理由を必須にし、
// 書き換える前の姿を丸ごと残す。
func (s *Service) Save(ctx context.Context, v Viewer, id int64, in Input, actor biz.Actor) (int64, error) {
	// **社員の登録がない利用者は日報を書けない。**日報は社員に紐づくため。
	// （管理者だけの利用者など、社員と結び付けていない利用者がある。2026-09-25 に実機で見つけた）
	if v.EmployeeID == 0 {
		return 0, biz.State(CodeNoEmployee,
			"この利用者は社員として登録されていないため、日報を書けません。",
			"管理者に、この利用者と社員を結び付けてもらってください（設定 →「ユーザー」→ その人の「社員」）。")
	}
	if err := validate(in); err != nil {
		return 0, err
	}
	empID := in.EmployeeID
	if empID == 0 {
		empID = v.EmployeeID
	}
	if empID != v.EmployeeID {
		return 0, biz.State(CodeNotOwner, "ほかの人の日報は書けません。",
			"自分の日報を書いてください。ほかの人の日報は、確認とコメントだけできます。")
	}
	var newID int64
	err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		now := s.nowStr()
		var status string
		if id > 0 {
			var owner int64
			if err := tx.QueryRowContext(ctx,
				`SELECT employee_id, status FROM sales_report WHERE id = ? AND deleted_at IS NULL`, id).
				Scan(&owner, &status); err != nil {
				return err
			}
			if owner != v.EmployeeID {
				return biz.State(CodeNotOwner, "ほかの人の日報は書き換えられません。", "自分の日報を開いてください。")
			}
			if status == StatusReviewed {
				return biz.State(CodeInvalidState, "確認済みの日報は書き換えられません。",
					"上長に差し戻してもらってから直してください。")
			}
			// 提出したあとの書き換えは、理由と、書き換える前の姿を残す
			if status == StatusSubmitted {
				if strings.TrimSpace(in.Reason) == "" {
					return biz.InvalidField("reason", "提出したあとに直すときは、理由を書いてください。")
				}
				before, err := s.snapshot(ctx, tx, id)
				if err != nil {
					return err
				}
				if err := addHistory(ctx, tx, id, "revise", in.Reason, before, now, actor.UserID); err != nil {
					return err
				}
			}
			if _, err := tx.ExecContext(ctx, `
                UPDATE sales_report SET report_date = ?, summary = ?, updated_at = ?, updated_by = ?,
                       version = version + 1
                 WHERE id = ?`, in.ReportDate, in.Summary, now, actor.UserID, id); err != nil {
				return err
			}
			newID = id
		} else {
			var deptID *int64
			if err := tx.QueryRowContext(ctx,
				`SELECT department_id FROM employee WHERE id = ?`, empID).Scan(&deptID); err != nil && !errors.Is(err, sql.ErrNoRows) {
				return err
			}
			res, err := tx.ExecContext(ctx, `
                INSERT INTO sales_report (report_date, employee_id, department_id, status, summary,
                                          created_at, created_by, updated_at, updated_by)
                VALUES (?, ?, ?, 'draft', ?, ?, ?, ?, ?)`,
				in.ReportDate, empID, deptID, in.Summary, now, actor.UserID, now, actor.UserID)
			if err != nil {
				if isUnique(err) {
					return biz.State(CodeDuplicate, "この日の日報は、すでにあります。",
						"同じ日の日報は 1 つだけです。その日報を開いて直してください。")
				}
				return err
			}
			newID, _ = res.LastInsertId()
		}
		return s.saveEntries(ctx, tx, newID, empID, in, now, actor.UserID)
	})
	return newID, err
}

// saveEntries は明細を入れ直し、顧客に紐づくものは活動記録も合わせる。
func (s *Service) saveEntries(ctx context.Context, tx *sql.Tx, reportID, empID int64, in Input, now string, userID int64) error {
	// いまある明細と、それが持っている活動記録
	rows, err := tx.QueryContext(ctx,
		`SELECT id, customer_activity_id FROM sales_report_entry WHERE report_id = ?`, reportID)
	if err != nil {
		return err
	}
	oldAct := map[int64]int64{} // entryID -> activityID
	var oldEntries []int64
	for rows.Next() {
		var eid int64
		var aid *int64
		if err := rows.Scan(&eid, &aid); err != nil {
			_ = rows.Close()
			return err
		}
		oldEntries = append(oldEntries, eid)
		if aid != nil {
			oldAct[eid] = *aid
		}
	}
	if err := rows.Close(); err != nil {
		return err
	}
	// 作り直す前に、活動記録との結び付きを外す（活動記録そのものは消さない）
	for _, eid := range oldEntries {
		if _, err := tx.ExecContext(ctx,
			`UPDATE customer_activity SET report_entry_id = NULL WHERE report_entry_id = ?`, eid); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM sales_report_entry WHERE report_id = ?`, reportID); err != nil {
		return err
	}
	// この日報が作った活動記録のうち、今回の入力から消えたものを消す
	keep := map[int64]bool{}
	for _, e := range in.Entries {
		if e.ActivityID != nil {
			keep[*e.ActivityID] = true
		}
	}
	for _, aid := range oldAct {
		if !keep[aid] {
			if _, err := tx.ExecContext(ctx,
				`UPDATE customer_activity SET deleted_at = ?, updated_at = ?, updated_by = ?
                  WHERE id = ? AND deleted_at IS NULL`, now, now, userID, aid); err != nil {
				return err
			}
		}
	}

	var reportDate string
	if err := tx.QueryRowContext(ctx, `SELECT report_date FROM sales_report WHERE id = ?`, reportID).
		Scan(&reportDate); err != nil {
		return err
	}
	for i, e := range in.Entries {
		res, err := tx.ExecContext(ctx, `
            INSERT INTO sales_report_entry (report_id, customer_id, contact_id, contact_name, kind,
                                            content, result, next_action, next_action_on, sort_order,
                                            created_at, updated_at)
            VALUES (?,?,?,?,?,?,?,?,?,?,?,?)`,
			reportID, e.CustomerID, e.ContactID, strings.TrimSpace(e.ContactName), kindOr(e.Kind),
			strings.TrimSpace(e.Content), strings.TrimSpace(e.Result),
			strings.TrimSpace(e.NextAction), nullIfEmpty(e.NextActionOn), i, now, now)
		if err != nil {
			return err
		}
		entryID, _ := res.LastInsertId()
		if e.CustomerID == nil {
			continue
		}
		// 顧客に紐づく明細は、活動記録を**実体**として作る（または取り込む）
		var actID int64
		if e.ActivityID != nil {
			actID = *e.ActivityID
			if _, err := tx.ExecContext(ctx, `
                UPDATE customer_activity
                   SET customer_id = ?, contact_id = ?, occurred_on = ?, kind = ?, summary = ?, detail = ?,
                       employee_id = ?, report_entry_id = ?, updated_at = ?, updated_by = ?, version = version + 1
                 WHERE id = ? AND deleted_at IS NULL`,
				*e.CustomerID, e.ContactID, reportDate, kindOr(e.Kind), activitySummary(e), activityDetail(e),
				empID, entryID, now, userID, actID); err != nil {
				return err
			}
		} else {
			r, err := tx.ExecContext(ctx, `
                INSERT INTO customer_activity (customer_id, contact_id, occurred_on, kind, summary, detail,
                                               employee_id, report_entry_id, created_at, created_by, updated_at, updated_by)
                VALUES (?,?,?,?,?,?,?,?,?,?,?,?)`,
				*e.CustomerID, e.ContactID, reportDate, kindOr(e.Kind), activitySummary(e), activityDetail(e),
				empID, entryID, now, userID, now, userID)
			if err != nil {
				return err
			}
			actID, _ = r.LastInsertId()
		}
		if _, err := tx.ExecContext(ctx,
			`UPDATE sales_report_entry SET customer_activity_id = ? WHERE id = ?`, actID, entryID); err != nil {
			return err
		}
	}
	return nil
}

// Submit は日報を提出する。
func (s *Service) Submit(ctx context.Context, v Viewer, id int64, actor biz.Actor) error {
	return s.db.Tx(ctx, func(tx *sql.Tx) error {
		var owner int64
		var status string
		if err := tx.QueryRowContext(ctx,
			`SELECT employee_id, status FROM sales_report WHERE id = ? AND deleted_at IS NULL`, id).
			Scan(&owner, &status); err != nil {
			return err
		}
		if owner != v.EmployeeID {
			return biz.State(CodeNotOwner, "ほかの人の日報は提出できません。", "自分の日報を開いてください。")
		}
		if status != StatusDraft && status != StatusReturned {
			return biz.State(CodeInvalidState, "この日報は、いま提出できません。",
				"下書きか、差し戻された日報だけ提出できます。")
		}
		var n int
		if err := tx.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM sales_report_entry WHERE report_id = ?`, id).Scan(&n); err != nil {
			return err
		}
		if n == 0 {
			return biz.State(CodeNoEntries, "活動が 1 件も書かれていません。",
				"訪問・連絡を 1 件以上書いてから提出してください。")
		}
		now := s.nowStr()
		if _, err := tx.ExecContext(ctx, `
            UPDATE sales_report SET status = 'submitted', submitted_at = ?, review_comment = '',
                   reviewed_by = NULL, reviewed_at = NULL, updated_at = ?, updated_by = ?, version = version + 1
             WHERE id = ?`, now, now, actor.UserID, id); err != nil {
			return err
		}
		return addHistory(ctx, tx, id, "submit", "", "", now, actor.UserID)
	})
}

// Review は上長が確認する（comment は任意）。
func (s *Service) Review(ctx context.Context, v Viewer, id int64, comment string, actor biz.Actor) error {
	return s.act(ctx, v, id, StatusReviewed, "review", comment, actor)
}

// Return は上長が差し戻す（理由は必須）。
func (s *Service) Return(ctx context.Context, v Viewer, id int64, comment string, actor biz.Actor) error {
	if strings.TrimSpace(comment) == "" {
		return biz.InvalidField("comment", "差し戻す理由を書いてください。")
	}
	return s.act(ctx, v, id, StatusReturned, "return", comment, actor)
}

func (s *Service) act(ctx context.Context, v Viewer, id int64, to, action, comment string, actor biz.Actor) error {
	if !v.Review {
		return biz.State(CodeNotOwner, "日報を確認する権限がありません。", "管理者に権限を確かめてもらってください。")
	}
	return s.db.Tx(ctx, func(tx *sql.Tx) error {
		var owner int64
		var status string
		if err := tx.QueryRowContext(ctx,
			`SELECT employee_id, status FROM sales_report WHERE id = ? AND deleted_at IS NULL`, id).
			Scan(&owner, &status); err != nil {
			return err
		}
		if owner == v.EmployeeID {
			return biz.State(CodeNotOwner, "自分の日報は、自分で確認できません。", "上長に確認してもらってください。")
		}
		if status != StatusSubmitted && status != StatusReviewed {
			return biz.State(CodeInvalidState, "提出されていない日報は確認できません。", "提出されるのを待ってください。")
		}
		now := s.nowStr()
		if _, err := tx.ExecContext(ctx, `
            UPDATE sales_report SET status = ?, reviewed_by = ?, reviewed_at = ?, review_comment = ?,
                   updated_at = ?, updated_by = ?, version = version + 1
             WHERE id = ?`, to, actor.UserID, now, comment, now, actor.UserID, id); err != nil {
			return err
		}
		return addHistory(ctx, tx, id, action, comment, "", now, actor.UserID)
	})
}

// Delete は下書きの日報を消す（提出したものは消さない）。
func (s *Service) Delete(ctx context.Context, v Viewer, id int64, actor biz.Actor) error {
	return s.db.Tx(ctx, func(tx *sql.Tx) error {
		var owner int64
		var status string
		if err := tx.QueryRowContext(ctx,
			`SELECT employee_id, status FROM sales_report WHERE id = ? AND deleted_at IS NULL`, id).
			Scan(&owner, &status); err != nil {
			return err
		}
		if owner != v.EmployeeID {
			return biz.State(CodeNotOwner, "ほかの人の日報は消せません。", "自分の日報を開いてください。")
		}
		if status != StatusDraft {
			return biz.State(CodeInvalidState, "提出した日報は消せません。",
				"内容が違うときは、直して出し直すか、上長に差し戻してもらってください。")
		}
		now := s.nowStr()
		// 明細が作った活動記録も、合わせて消す
		if _, err := tx.ExecContext(ctx, `
            UPDATE customer_activity SET deleted_at = ?, updated_at = ?, updated_by = ?
             WHERE report_entry_id IN (SELECT id FROM sales_report_entry WHERE report_id = ?)
               AND deleted_at IS NULL`, now, now, actor.UserID, id); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx,
			`UPDATE sales_report SET deleted_at = ?, updated_at = ?, updated_by = ? WHERE id = ?`,
			now, now, actor.UserID, id)
		return err
	})
}

// --- 補助 ------------------------------------------------------------------

func (s *Service) snapshot(ctx context.Context, tx *sql.Tx, id int64) (string, error) {
	var r Report
	if err := tx.QueryRowContext(ctx,
		`SELECT id, report_date, employee_id, status, summary FROM sales_report WHERE id = ?`, id).
		Scan(&r.ID, &r.ReportDate, &r.EmployeeID, &r.Status, &r.Summary); err != nil {
		return "", err
	}
	entries, err := s.entries(ctx, tx, id)
	if err != nil {
		return "", err
	}
	r.Entries = entries
	b, err := json.Marshal(r)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

func addHistory(ctx context.Context, tx *sql.Tx, reportID int64, action, reason, before, now string, userID int64) error {
	_, err := tx.ExecContext(ctx, `
        INSERT INTO sales_report_history (report_id, action, reason, before_json, acted_at, acted_by)
        VALUES (?,?,?,?,?,?)`, reportID, action, reason, before, now, userID)
	return err
}

func validate(in Input) error {
	fields := map[string]string{}
	if strings.TrimSpace(in.ReportDate) == "" {
		fields["report_date"] = "日付を入れてください。"
	} else if _, err := time.Parse("2006-01-02", in.ReportDate); err != nil {
		fields["report_date"] = "日付の形が正しくありません（例: 2026-09-25）。"
	}
	if len(in.Entries) == 0 {
		fields["entries"] = "活動を 1 件以上入れてください。"
	}
	for i, e := range in.Entries {
		if strings.TrimSpace(e.Content) == "" {
			fields[fmt.Sprintf("entries[%d].content", i)] = "活動の内容を入れてください。"
		}
		if e.CustomerID == nil && strings.TrimSpace(e.ContactName) == "" {
			fields[fmt.Sprintf("entries[%d].customer_id", i)] = "顧客を選ぶか、相手の名前を入れてください。"
		}
		if e.NextActionOn != nil && *e.NextActionOn != "" {
			if _, err := time.Parse("2006-01-02", *e.NextActionOn); err != nil {
				fields[fmt.Sprintf("entries[%d].next_action_on", i)] = "予定日の形が正しくありません。"
			}
		}
		if e.Kind != "" && kindLabels[e.Kind] == "" {
			fields[fmt.Sprintf("entries[%d].kind", i)] = "活動の種類が正しくありません。"
		}
	}
	if len(fields) > 0 {
		return biz.Invalid(fields)
	}
	return nil
}

func kindOr(k string) string {
	if k == "" {
		return "visit"
	}
	return k
}

func activitySummary(e EntryInput) string {
	s := strings.TrimSpace(e.Content)
	if len([]rune(s)) > 120 {
		s = string([]rune(s)[:120])
	}
	return s
}

func activityDetail(e EntryInput) string {
	var b strings.Builder
	if r := strings.TrimSpace(e.Result); r != "" {
		b.WriteString("結果: " + r)
	}
	if n := strings.TrimSpace(e.NextAction); n != "" {
		if b.Len() > 0 {
			b.WriteString("\n")
		}
		b.WriteString("次の対応: " + n)
		if e.NextActionOn != nil && *e.NextActionOn != "" {
			b.WriteString("（" + *e.NextActionOn + "）")
		}
	}
	return b.String()
}

func nullIfEmpty(s *string) any {
	if s == nil || strings.TrimSpace(*s) == "" {
		return nil
	}
	return *s
}

func escapeLike(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return r.Replace(s)
}

func isUnique(err error) bool {
	return err != nil && strings.Contains(strings.ToLower(err.Error()), "unique")
}
