// Package claim はクレーム（受付・対応の経過・原因と再発防止・対応期限）を扱う。
//
// 原則
//   - 対応の経過は記録として積み上げる（claim_action）。完了したクレームには足さない
//   - 解決・完了にするときは、対応内容（再発防止策）を必ず残す
//   - 対応期限は期限通知の対象にする
package claim

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"gyomu/app/internal/audit"
	"gyomu/app/internal/biz"
	"gyomu/app/internal/deadline"
	"gyomu/app/internal/modules"
	"gyomu/app/internal/numbering"
	"gyomu/app/internal/opsscope"
	"gyomu/app/internal/rbac"
	"gyomu/app/internal/store"
	"gyomu/app/internal/timeutil"
	"gyomu/app/internal/trash"
)

// StateError の種類。
const (
	CodeInvalidState = "invalid_state"
	CodeHasActions   = "has_actions"
)

var (
	statusLabels   = map[string]string{"open": "受付", "in_progress": "対応中", "resolved": "解決", "closed": "完了"}
	channelLabels  = map[string]string{"phone": "電話", "mail": "メール", "visit": "来訪・訪問", "web": "Web・問い合わせフォーム", "other": "その他"}
	severityLabels = map[string]string{"low": "軽微", "medium": "通常", "high": "重大"}
	kindLabels     = map[string]string{"contact": "連絡", "investigate": "調査", "fix": "対処", "report": "報告", "other": "その他"}
)

func init() {
	numbering.RegisterNumberedColumn(numbering.CodeClaim, "claim", "claim_no")
	deadline.Register(deadline.Source{
		Code: "claim_response", Label: "クレームの対応期限", Module: modules.Claim, ReadPermission: rbac.PermClaimRead,
		DefaultLeadDays: 3, DefaultRepeatDays: 1, SortOrder: 60,
		Collect: func(ctx context.Context, q store.Queryer, until string) ([]deadline.Due, error) {
			return deadline.CollectSQL(ctx, q, `
                SELECT id, response_due_on, claim_no || ' ' || title, '/claims/' || id, assignee_employee_id
                FROM claim
                WHERE deleted_at IS NULL AND status IN ('open', 'in_progress') AND response_due_on IS NOT NULL AND response_due_on <= ?`, until)
		},
		// クレームを見る権限の範囲（担当者・受け付けた人の部署・自分のもの）に入るクレームだけ
		Scope: func(ctx context.Context, q store.Queryer, p *rbac.Principal) (deadline.Cond, bool, error) {
			a, err := opsscope.For(ctx, q, p, rbac.PermClaimRead)
			if err != nil || a.IsAll() {
				return deadline.Cond{}, false, err
			}
			c, args := a.Clause(opsscope.Claim, "ox_dc")
			return deadline.Cond{Clause: "i.source_id IN (SELECT ox_dc.id FROM claim ox_dc WHERE " + c + ")", Args: args}, true, nil
		},
	})
}

// Service はクレームの窓口。権限の確認は呼び出し側（HTTP 層）で行う。
type Service struct {
	db  *store.DB
	now func() time.Time
}

// NewService を作る。
func NewService(db *store.DB) *Service { return &Service{db: db, now: timeutil.Now} }

// SetClock はテスト用に時計を差し替える。
func (s *Service) SetClock(fn func() time.Time) { s.now = fn }

func (s *Service) today() string { return timeutil.DateIn(s.now(), timeutil.JST) }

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

func nullIfEmpty(v string) any {
	if v == "" {
		return nil
	}
	return v
}

func nullID(v sql.NullInt64) *int64 {
	if !v.Valid {
		return nil
	}
	x := v.Int64
	return &x
}

// Action は対応の経過 1 件。
type Action struct {
	ID           int64  `json:"id"`
	ActedOn      string `json:"acted_on"`
	Kind         string `json:"kind"`
	KindLabel    string `json:"kind_label"`
	Note         string `json:"note"`
	EmployeeID   *int64 `json:"employee_id"`
	EmployeeName string `json:"employee_name"`
	CreatedBy    string `json:"created_by"`
	CreatedAt    string `json:"created_at"`
}

// Claim はクレーム 1 件。
type Claim struct {
	ID                   int64  `json:"id"`
	ClaimNo              string `json:"claim_no"`
	CustomerID           *int64 `json:"customer_id"`
	CustomerName         string `json:"customer_name"`
	ReceivedOn           string `json:"received_on"`
	ReceivedByEmployeeID *int64 `json:"received_by_employee_id"`
	ReceivedByName       string `json:"received_by_name"`
	Channel              string `json:"channel"`
	ChannelLabel         string `json:"channel_label"`
	Severity             string `json:"severity"`
	SeverityLabel        string `json:"severity_label"`
	Title                string `json:"title"`
	Detail               string `json:"detail"`
	Status               string `json:"status"`
	StatusLabel          string `json:"status_label"`
	AssigneeEmployeeID   *int64 `json:"assignee_employee_id"`
	AssigneeName         string `json:"assignee_name"`
	ResponseDueOn        string `json:"response_due_on"`
	ResolvedOn           string `json:"resolved_on"`
	Cause                string `json:"cause"`
	Countermeasure       string `json:"countermeasure"`
	ProjectID            *int64 `json:"project_id"`
	ProjectNo            string `json:"project_no"`
	// ProjectHidden は、案件にひも付いているが、見る人がその案件を見てよくないため project_id・project_no を空にしたこと
	ProjectHidden bool   `json:"project_hidden"`
	OrderID       *int64 `json:"order_id"`
	OrderNo       string `json:"order_no"`
	// OrderHidden は、受注にひも付いているが、見る人がその受注を見てよくないため order_id・order_no を空にしたこと
	OrderHidden bool     `json:"order_hidden"`
	CreatedAt   string   `json:"created_at"`
	UpdatedAt   string   `json:"updated_at"`
	Version     int      `json:"version"`
	Late        bool     `json:"late"`
	ActionCount int      `json:"action_count"`
	Actions     []Action `json:"actions,omitempty"`
}

const claimColumns = `c.id, c.claim_no, c.customer_id, CASE WHEN c.customer_id IS NOT NULL THEN COALESCE(cu.name, c.customer_name) ELSE c.customer_name END,
    c.received_on, c.received_by_employee_id, COALESCE(rb.last_name || ' ' || rb.first_name, ''), c.channel, c.severity, c.title, c.detail,
    c.status, c.assignee_employee_id, COALESCE(a.last_name || ' ' || a.first_name, ''), COALESCE(c.response_due_on, ''),
    COALESCE(c.resolved_on, ''), c.cause, c.countermeasure, c.project_id, COALESCE(p.project_no, ''), c.order_id, COALESCE(o.order_no, ''),
    c.created_at, c.updated_at, c.version, (SELECT COUNT(*) FROM claim_action x WHERE x.claim_id = c.id)`

const claimFrom = ` FROM claim c
    LEFT JOIN customer cu ON cu.id = c.customer_id
    LEFT JOIN employee rb ON rb.id = c.received_by_employee_id
    LEFT JOIN employee a ON a.id = c.assignee_employee_id
    LEFT JOIN project p ON p.id = c.project_id
    LEFT JOIN sales_order o ON o.id = c.order_id `

func scanClaim(sc interface{ Scan(...any) error }, today string) (Claim, error) {
	var c Claim
	var cust, recv, assignee, proj, order sql.NullInt64
	err := sc.Scan(&c.ID, &c.ClaimNo, &cust, &c.CustomerName, &c.ReceivedOn, &recv, &c.ReceivedByName, &c.Channel, &c.Severity,
		&c.Title, &c.Detail, &c.Status, &assignee, &c.AssigneeName, &c.ResponseDueOn, &c.ResolvedOn, &c.Cause, &c.Countermeasure,
		&proj, &c.ProjectNo, &order, &c.OrderNo, &c.CreatedAt, &c.UpdatedAt, &c.Version, &c.ActionCount)
	c.CustomerID, c.ReceivedByEmployeeID, c.AssigneeEmployeeID = nullID(cust), nullID(recv), nullID(assignee)
	c.ProjectID, c.OrderID = nullID(proj), nullID(order)
	c.StatusLabel, c.ChannelLabel, c.SeverityLabel = statusLabels[c.Status], channelLabels[c.Channel], severityLabels[c.Severity]
	c.Late = c.ResponseDueOn != "" && c.ResponseDueOn < today && (c.Status == "open" || c.Status == "in_progress")
	return c, err
}

// Filter は一覧の条件。
type Filter struct {
	Q                  string
	Status             string
	OpenOnly           bool
	CustomerID         int64
	AssigneeEmployeeID int64
	Limit              int
	Offset             int
	// Sort は並べ替えの指定（ListSort の項目。ゼロ値はいつもの並び順）
	Sort SortSpec
	// Access は、出すクレームの範囲（クレームを見る権限の範囲。opsscope）。件数もこの範囲で数える。
	// nil なら限らない（業務の内部処理・テスト用）
	Access *opsscope.Access
}

// List はクレームの一覧を返す（対応が終わっていないものが先）。
func (s *Service) List(ctx context.Context, f Filter) ([]Claim, int, error) {
	where := []string{"c.deleted_at IS NULL"}
	var args []any
	if f.Access != nil {
		c, ca := f.Access.Clause(opsscope.Claim, "c")
		where = append(where, c)
		args = append(args, ca...)
	}
	if q := strings.TrimSpace(f.Q); q != "" {
		where = append(where, "(c.claim_no LIKE ? OR c.title LIKE ? OR c.customer_name LIKE ? OR cu.name LIKE ?)")
		like := "%" + q + "%"
		args = append(args, like, like, like, like)
	}
	if f.Status != "" {
		where = append(where, "c.status = ?")
		args = append(args, f.Status)
	}
	if f.OpenOnly {
		where = append(where, "c.status IN ('open', 'in_progress')")
	}
	if f.CustomerID > 0 {
		where = append(where, "c.customer_id = ?")
		args = append(args, f.CustomerID)
	}
	if f.AssigneeEmployeeID > 0 {
		where = append(where, "c.assignee_employee_id = ?")
		args = append(args, f.AssigneeEmployeeID)
	}
	cond := strings.Join(where, " AND ")
	q := s.db.Read()
	var total int
	if err := q.QueryRowContext(ctx, `SELECT COUNT(*)`+claimFrom+` WHERE `+cond, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	limit := f.Limit
	if limit <= 0 || limit > 500 {
		limit = 50
	}
	rows, err := q.QueryContext(ctx, `SELECT `+claimColumns+claimFrom+` WHERE `+cond+`
        ORDER BY `+ListSort.OrderBy(f.Sort)+` LIMIT ? OFFSET ?`, append(args, limit, f.Offset)...)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = rows.Close() }()
	today := s.today()
	out := []Claim{}
	for rows.Next() {
		c, err := scanClaim(rows, today)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, c)
	}
	return out, total, rows.Err()
}

func loadActions(ctx context.Context, q store.Queryer, claimID int64) ([]Action, error) {
	rows, err := q.QueryContext(ctx, `
        SELECT a.id, a.acted_on, a.kind, a.note, a.employee_id, COALESCE(e.last_name || ' ' || e.first_name, ''),
               COALESCE(u.display_name, ''), a.created_at
        FROM claim_action a LEFT JOIN employee e ON e.id = a.employee_id LEFT JOIN app_user u ON u.id = a.created_by
        WHERE a.claim_id = ? ORDER BY a.acted_on, a.id`, claimID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []Action{}
	for rows.Next() {
		var a Action
		var emp sql.NullInt64
		if err := rows.Scan(&a.ID, &a.ActedOn, &a.Kind, &a.Note, &emp, &a.EmployeeName, &a.CreatedBy, &a.CreatedAt); err != nil {
			return nil, err
		}
		a.EmployeeID = nullID(emp)
		a.KindLabel = kindLabels[a.Kind]
		out = append(out, a)
	}
	return out, rows.Err()
}

// Get はクレーム 1 件を、対応の経過つきで返す。
func (s *Service) Get(ctx context.Context, id int64) (*Claim, error) {
	q := s.db.Read()
	c, err := scanClaim(q.QueryRowContext(ctx, `SELECT `+claimColumns+claimFrom+` WHERE c.id = ? AND c.deleted_at IS NULL`, id), s.today())
	if errors.Is(err, sql.ErrNoRows) {
		return nil, store.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if c.Actions, err = loadActions(ctx, q, id); err != nil {
		return nil, err
	}
	return &c, nil
}

// Input はクレームの入力。
type Input struct {
	ID                   int64
	CustomerID           *int64
	CustomerName         string
	ReceivedOn           string
	ReceivedByEmployeeID *int64
	Channel              string
	Severity             string
	Title                string
	Detail               string
	Status               string
	AssigneeEmployeeID   *int64
	ResponseDueOn        string
	ResolvedOn           string
	Cause                string
	Countermeasure       string
	ProjectID            *int64
	OrderID              *int64
	Version              int
	RequestKey           string
	// Projects は、ひも付けられる案件の範囲（案件を見る権限の範囲）。範囲の外の案件は、無い案件と同じ
	// 「案件が見つかりません」。nil なら確かめない（業務の内部処理・テスト用と、いまのひも付けのままの変更）
	Projects *opsscope.Access
}

func (s *Service) validate(in *Input) error {
	today := s.today()
	errs := map[string]string{}
	in.Title = strings.TrimSpace(in.Title)
	if in.Title == "" || len([]rune(in.Title)) > 100 {
		errs["title"] = "件名を 100 文字以内で入力してください（例: 納品した部品に傷があった）。"
	}
	if in.ReceivedOn == "" {
		in.ReceivedOn = today
	}
	if !isDate(in.ReceivedOn) {
		errs["received_on"] = "受け付けた日を選んでください。"
	} else if in.ReceivedOn > today {
		errs["received_on"] = "まだ来ていない日は選べません。"
	}
	if in.Channel == "" {
		in.Channel = "phone"
	}
	if _, ok := channelLabels[in.Channel]; !ok {
		errs["channel"] = "受け付けた方法を選んでください。"
	}
	if in.Severity == "" {
		in.Severity = "medium"
	}
	if _, ok := severityLabels[in.Severity]; !ok {
		errs["severity"] = "重さを選んでください。"
	}
	if in.Status == "" {
		in.Status = "open"
	}
	if _, ok := statusLabels[in.Status]; !ok {
		errs["status"] = "状態を選んでください。"
	}
	if in.ResponseDueOn != "" && (!isDate(in.ResponseDueOn) || in.ResponseDueOn < in.ReceivedOn) {
		errs["response_due_on"] = "対応期限は、受け付けた日と同じか後にしてください。"
	}
	if in.ResolvedOn != "" && !isDate(in.ResolvedOn) {
		errs["resolved_on"] = "日付の形が正しくありません。"
	}
	if len([]rune(in.Detail)) > 4000 {
		errs["detail"] = "内容は 4000 文字以内にしてください。"
	}
	if len([]rune(in.Cause)) > 2000 {
		errs["cause"] = "原因は 2000 文字以内にしてください。"
	}
	if len([]rune(in.Countermeasure)) > 2000 {
		errs["countermeasure"] = "対応内容・再発防止策は 2000 文字以内にしてください。"
	}
	if len([]rune(in.CustomerName)) > 100 {
		errs["customer_name"] = "お客様の名前は 100 文字以内にしてください。"
	}
	switch in.Status {
	case "resolved", "closed":
		if strings.TrimSpace(in.Countermeasure) == "" {
			errs["countermeasure"] = "解決・完了にするときは、対応内容（再発防止策）を入力してください。"
		}
		if in.ResolvedOn == "" {
			in.ResolvedOn = today
		}
	default:
		in.ResolvedOn = ""
	}
	if len(errs) > 0 {
		return biz.Invalid(errs)
	}
	return nil
}

func checkRef(ctx context.Context, tx *sql.Tx, table string, id *int64, field, message string) error {
	return checkRefIn(ctx, tx, table, id, field, message, "1=1", nil)
}

// checkRefIn は、別名 x の表 table の記録 id が、消していなくて条件 cond に入ることを確かめる（入らなければ、無い記録と同じ誤り）。
func checkRefIn(ctx context.Context, tx *sql.Tx, table string, id *int64, field, message, cond string, args []any) error {
	if id == nil || *id == 0 {
		return nil
	}
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM `+table+` x WHERE x.id = ? AND x.deleted_at IS NULL AND `+cond,
		append([]any{*id}, args...)...).Scan(&n); err != nil {
		return err
	}
	if n == 0 {
		return biz.InvalidField(field, message)
	}
	return nil
}

// Save はクレームを登録・変更する。
func (s *Service) Save(ctx context.Context, in Input, actor biz.Actor) (int64, error) {
	if err := s.validate(&in); err != nil {
		return 0, err
	}
	id := in.ID
	err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		if in.CustomerID != nil && *in.CustomerID != 0 {
			var name string
			err := tx.QueryRowContext(ctx, `SELECT name FROM customer WHERE id = ? AND deleted_at IS NULL`, *in.CustomerID).Scan(&name)
			if errors.Is(err, sql.ErrNoRows) {
				return biz.InvalidField("customer_id", "お客様が見つかりません。選び直してください。")
			}
			if err != nil {
				return err
			}
			in.CustomerName = name
		}
		if err := checkRef(ctx, tx, "employee", in.ReceivedByEmployeeID, "received_by_employee_id", "受け付けた人が見つかりません。選び直してください。"); err != nil {
			return err
		}
		if err := checkRef(ctx, tx, "employee", in.AssigneeEmployeeID, "assignee_employee_id", "担当する人が見つかりません。選び直してください。"); err != nil {
			return err
		}
		projCond, projArgs := "1=1", []any(nil)
		if in.Projects != nil {
			projCond, projArgs = in.Projects.Clause(opsscope.Project, "x")
		}
		if err := checkRefIn(ctx, tx, "project", in.ProjectID, "project_id", "案件が見つかりません。選び直してください。", projCond, projArgs); err != nil {
			return err
		}
		if err := checkRef(ctx, tx, "sales_order", in.OrderID, "order_id", "受注が見つかりません。選び直してください。"); err != nil {
			return err
		}
		now := timeutil.NowString()
		if id == 0 {
			rid, found, err := biz.LookupRequestKey(ctx, tx, in.RequestKey, "claim", actor.UserID)
			if err != nil {
				return err
			}
			if found {
				id = rid
				return nil
			}
			fiscal, err := numbering.FiscalYearStartMonth(ctx, tx)
			if err != nil {
				return err
			}
			t, err := time.ParseInLocation(timeutil.DateLayout, in.ReceivedOn, timeutil.JST)
			if err != nil {
				return err
			}
			no, err := numbering.NextWithRetry(ctx, tx, numbering.CodeClaim, t, fiscal)
			if err != nil {
				return err
			}
			res, err := tx.ExecContext(ctx, `
                INSERT INTO claim (claim_no, customer_id, customer_name, received_on, received_by_employee_id, channel, severity, title, detail,
                    status, assignee_employee_id, response_due_on, resolved_on, cause, countermeasure, project_id, order_id,
                    created_at, created_by, updated_at, updated_by)
                VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
				no, nz(in.CustomerID), strings.TrimSpace(in.CustomerName), in.ReceivedOn, nz(in.ReceivedByEmployeeID), in.Channel, in.Severity,
				in.Title, strings.TrimSpace(in.Detail), in.Status, nz(in.AssigneeEmployeeID), nullIfEmpty(in.ResponseDueOn),
				nullIfEmpty(in.ResolvedOn), strings.TrimSpace(in.Cause), strings.TrimSpace(in.Countermeasure), nz(in.ProjectID), nz(in.OrderID),
				now, actor.UserID, now, actor.UserID)
			if err != nil {
				return err
			}
			if id, err = res.LastInsertId(); err != nil {
				return err
			}
			if err := biz.SaveRequestKey(ctx, tx, in.RequestKey, "claim", id, actor.UserID); err != nil {
				return err
			}
			return audit.Write(ctx, tx, actor.Entry(audit.ActionCreate, "claim", id, fmt.Sprintf("クレーム %s「%s」を受け付けました", no, in.Title), nil))
		}
		res, err := tx.ExecContext(ctx, `
            UPDATE claim SET customer_id = ?, customer_name = ?, received_on = ?, received_by_employee_id = ?, channel = ?, severity = ?,
                title = ?, detail = ?, status = ?, assignee_employee_id = ?, response_due_on = ?, resolved_on = ?, cause = ?,
                countermeasure = ?, project_id = ?, order_id = ?, updated_at = ?, updated_by = ?, version = version + 1
            WHERE id = ? AND deleted_at IS NULL AND version = ?`,
			nz(in.CustomerID), strings.TrimSpace(in.CustomerName), in.ReceivedOn, nz(in.ReceivedByEmployeeID), in.Channel, in.Severity,
			in.Title, strings.TrimSpace(in.Detail), in.Status, nz(in.AssigneeEmployeeID), nullIfEmpty(in.ResponseDueOn),
			nullIfEmpty(in.ResolvedOn), strings.TrimSpace(in.Cause), strings.TrimSpace(in.Countermeasure), nz(in.ProjectID), nz(in.OrderID),
			now, actor.UserID, id, in.Version)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return store.ErrConflict
		}
		return audit.Write(ctx, tx, actor.Entry(audit.ActionUpdate, "claim", id,
			fmt.Sprintf("クレーム「%s」を変更しました（%s）", in.Title, statusLabels[in.Status]), nil))
	})
	return id, err
}

// ActionInput は対応の経過の入力。
type ActionInput struct {
	ClaimID    int64
	ActedOn    string
	Kind       string
	Note       string
	EmployeeID *int64
	RequestKey string
}

// AddAction は対応の経過を記録する。受付のままなら「対応中」にする。
func (s *Service) AddAction(ctx context.Context, in ActionInput, actor biz.Actor) (int64, error) {
	today := s.today()
	errs := map[string]string{}
	if in.ActedOn == "" {
		in.ActedOn = today
	}
	if !isDate(in.ActedOn) || in.ActedOn > today {
		errs["acted_on"] = "対応した日を選んでください（まだ来ていない日は選べません）。"
	}
	if in.Kind == "" {
		in.Kind = "contact"
	}
	if _, ok := kindLabels[in.Kind]; !ok {
		errs["kind"] = "対応の種類を選んでください。"
	}
	note := strings.TrimSpace(in.Note)
	if note == "" || len([]rune(note)) > 2000 {
		errs["note"] = "対応した内容を 2000 文字以内で入力してください。"
	}
	if len(errs) > 0 {
		return 0, biz.Invalid(errs)
	}
	var id int64
	err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		rid, found, err := biz.LookupRequestKey(ctx, tx, in.RequestKey, "claim_action", actor.UserID)
		if err != nil {
			return err
		}
		if found {
			id = rid
			return nil
		}
		var no, status string
		err = tx.QueryRowContext(ctx, `SELECT claim_no, status FROM claim WHERE id = ? AND deleted_at IS NULL`, in.ClaimID).Scan(&no, &status)
		if errors.Is(err, sql.ErrNoRows) {
			return store.ErrNotFound
		}
		if err != nil {
			return err
		}
		if status == "closed" {
			return biz.State(CodeInvalidState, "完了したクレームには経過を追加できません。", "追加するときは、状態を「対応中」に戻してください。")
		}
		now := timeutil.NowString()
		res, err := tx.ExecContext(ctx, `
            INSERT INTO claim_action (claim_id, acted_on, kind, note, employee_id, created_at, created_by) VALUES (?, ?, ?, ?, ?, ?, ?)`,
			in.ClaimID, in.ActedOn, in.Kind, note, nz(in.EmployeeID), now, actor.UserID)
		if err != nil {
			return err
		}
		if id, err = res.LastInsertId(); err != nil {
			return err
		}
		if status == "open" {
			if _, err := tx.ExecContext(ctx, `UPDATE claim SET status = 'in_progress', updated_at = ?, updated_by = ?, version = version + 1 WHERE id = ?`,
				now, actor.UserID, in.ClaimID); err != nil {
				return err
			}
		}
		if err := biz.SaveRequestKey(ctx, tx, in.RequestKey, "claim_action", id, actor.UserID); err != nil {
			return err
		}
		return audit.Write(ctx, tx, actor.Entry(audit.ActionCreate, "claim_action", id,
			fmt.Sprintf("クレーム %s に対応の経過（%s）を記録しました", no, kindLabels[in.Kind]), nil))
	})
	return id, err
}

// Delete はクレームを削除する（受付のままで、対応の経過が無いものだけ。二重に登録したときなど）。
func (s *Service) Delete(ctx context.Context, id int64, actor biz.Actor) error {
	return s.db.Tx(ctx, func(tx *sql.Tx) error {
		var no, title, status string
		var n int
		err := tx.QueryRowContext(ctx, `
            SELECT claim_no, title, status, (SELECT COUNT(*) FROM claim_action a WHERE a.claim_id = claim.id)
            FROM claim WHERE id = ? AND deleted_at IS NULL`, id).Scan(&no, &title, &status, &n)
		if errors.Is(err, sql.ErrNoRows) {
			return store.ErrNotFound
		}
		if err != nil {
			return err
		}
		if n > 0 || status != "open" {
			return biz.State(CodeHasActions, "対応を始めたクレームは削除できません。", "終わったら状態を「完了」にしてください（記録は残ります）。")
		}
		if _, err := tx.ExecContext(ctx, `UPDATE claim SET deleted_at = ?, updated_by = ? WHERE id = ?`, timeutil.NowString(), actor.UserID, id); err != nil {
			return err
		}
		if err := trash.Record(ctx, tx, trash.Entry{Kind: trash.KindClaim, RecordID: id, Label: no + " " + title, Actor: actor}); err != nil {
			return err
		}
		return audit.Write(ctx, tx, actor.Entry(audit.ActionDelete, "claim", id, fmt.Sprintf("クレーム %s「%s」を削除しました（ごみ箱へ）", no, title), nil))
	})
}
