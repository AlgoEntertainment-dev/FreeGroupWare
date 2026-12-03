// Package project は案件（受注から作る・状態・担当・予定の原価）と作業工程（予定・実績・進み具合）を扱う。
package project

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
	"gyomu/app/internal/salesscope"
	"gyomu/app/internal/store"
	"gyomu/app/internal/timeutil"
	"gyomu/app/internal/trash"
)

func init() {
	// 復元時に「発行済みの番号」を業務データから拾い直すための登録
	numbering.RegisterNumberedColumn(numbering.CodeProject, "project", "project_no")
	// 工程の終了予定を期限通知へ登録する
	deadline.Register(deadline.Source{
		Code: "process_end", Label: "工程の終了予定", Module: modules.Process, ReadPermission: rbac.PermTaskRead,
		DefaultLeadDays: 3, SortOrder: 70,
		Collect: func(ctx context.Context, q store.Queryer, until string) ([]deadline.Due, error) {
			return deadline.CollectSQL(ctx, q, `
                SELECT t.id, t.planned_end_on, p.project_no || ' ' || p.name || '「' || t.name || '」', '/projects/' || p.id, t.assignee_employee_id
                FROM process_task t JOIN project p ON p.id = t.project_id
                WHERE t.deleted_at IS NULL AND p.deleted_at IS NULL AND t.status <> 'done'
                  AND p.status IN ('planning', 'active', 'on_hold') AND t.planned_end_on <= ?`, until)
		},
		// 件名に案件の番号と名前・工程の名前を出すため、工程を見る権限の範囲（案件の部署・自分のもの）に入る工程だけ
		Scope: func(ctx context.Context, q store.Queryer, p *rbac.Principal) (deadline.Cond, bool, error) {
			a, err := opsscope.For(ctx, q, p, rbac.PermTaskRead)
			if err != nil || a.IsAll() {
				return deadline.Cond{}, false, err
			}
			c, args := a.Clause(opsscope.Project, "ox_dp")
			return deadline.Cond{Clause: "i.source_id IN (SELECT ox_dt.id FROM process_task ox_dt JOIN project ox_dp ON ox_dp.id = ox_dt.project_id WHERE " +
				c + ")", Args: args}, true, nil
		},
	})
}

// StatusLabel は案件の状態の表示名。
func StatusLabel(status string) string { return statusLabels[status] }

// StateError の種類。
const (
	CodeAlreadyConverted = "already_converted"
	CodeInvalidState     = "invalid_state"
	CodeHasRecords       = "has_records"
	// CodeOutOfScope は、元の受注の担当部署が、案件を作る権限の範囲の外であること
	CodeOutOfScope = "out_of_scope"
)

var statusLabels = map[string]string{
	"planning": "準備中", "active": "進行中", "on_hold": "保留", "done": "完了", "cancelled": "中止",
}

var taskStatusLabels = map[string]string{"todo": "未着手", "doing": "作業中", "done": "完了"}

// Service は案件と工程の窓口。権限の確認は呼び出し側（HTTP 層）で行う。
type Service struct {
	db *store.DB
}

// NewService を作る。
func NewService(db *store.DB) *Service { return &Service{db: db} }

// Project は案件 1 件。金額は円。
type Project struct {
	ID                int64  `json:"id"`
	ProjectNo         string `json:"project_no"`
	Name              string `json:"name"`
	CustomerID        *int64 `json:"customer_id"`
	CustomerName      string `json:"customer_name"`
	SourceOrderID     *int64 `json:"source_order_id"`
	OrderNo           string `json:"order_no"`
	ManagerEmployeeID *int64 `json:"manager_employee_id"`
	ManagerName       string `json:"manager_name"`
	DepartmentID      *int64 `json:"department_id"`
	DepartmentName    string `json:"department_name"`
	Status            string `json:"status"`
	StatusLabel       string `json:"status_label"`
	StartOn           string `json:"start_on"`
	DueOn             string `json:"due_on"`
	CompletedOn       string `json:"completed_on"`
	RevenueAmount     int64  `json:"revenue_amount"`
	BudgetMaterial    int64  `json:"budget_material"`
	BudgetLabor       int64  `json:"budget_labor"`
	BudgetExpense     int64  `json:"budget_expense"`
	BudgetOutsource   int64  `json:"budget_outsource"`
	Note              string `json:"note"`
	CreatedAt         string `json:"created_at"`
	UpdatedAt         string `json:"updated_at"`
	Version           int    `json:"version"`
	TaskCount         int    `json:"task_count"`
	TaskDone          int    `json:"task_done"`
	Progress          int    `json:"progress"`
	Late              bool   `json:"late"`
	// OrderHidden は、受注から作った案件だが、見る人がその受注を見てよくないため、
	// 受注の番号・ID（order_no・source_order_id）を空にしたこと
	OrderHidden bool `json:"order_hidden"`
	// RevenueHidden は、売上（受注の金額を写したもの）を 0 にして返したこと。
	// 受注を見てよくなく、原価・粗利も見られない人に、受注の金額が分からないようにする
	RevenueHidden bool `json:"revenue_hidden"`
}

// BudgetTotal は予定の原価の合計。
func (p Project) BudgetTotal() int64 {
	return p.BudgetMaterial + p.BudgetLabor + p.BudgetExpense + p.BudgetOutsource
}

// Input は案件の入力。
type Input struct {
	ID                int64
	Name              string
	CustomerID        *int64
	ManagerEmployeeID *int64
	DepartmentID      *int64
	Status            string
	StartOn           string
	DueOn             string
	CompletedOn       string
	RevenueAmount     int64
	BudgetMaterial    int64
	BudgetLabor       int64
	BudgetExpense     int64
	BudgetOutsource   int64
	Note              string
	Version           int
	// KeepRevenue は、売上を変えない（元の受注を見てよくない人の変更。画面に出していない売上で上書きしないため）
	KeepRevenue bool
	// RequestKey は登録の送信の識別子（押し直しで二重に登録しない。biz.LookupRequestKey）。
	RequestKey string
}

const projectColumns = `p.id, p.project_no, p.name, p.customer_id, COALESCE(c.name, ''), p.source_order_id, COALESCE(o.order_no, ''),
    p.manager_employee_id, COALESCE(m.last_name || ' ' || m.first_name, ''), p.department_id, COALESCE(d.name, ''),
    p.status, COALESCE(p.start_on, ''), COALESCE(p.due_on, ''), COALESCE(p.completed_on, ''), p.revenue_amount,
    p.budget_material, p.budget_labor, p.budget_expense, p.budget_outsource, p.note, p.created_at, p.updated_at, p.version,
    (SELECT COUNT(*) FROM process_task t WHERE t.project_id = p.id AND t.deleted_at IS NULL),
    (SELECT COUNT(*) FROM process_task t WHERE t.project_id = p.id AND t.deleted_at IS NULL AND t.status = 'done'),
    COALESCE((SELECT CAST(AVG(t.progress) AS INTEGER) FROM process_task t WHERE t.project_id = p.id AND t.deleted_at IS NULL), 0)`

const projectFrom = ` FROM project p
    LEFT JOIN customer c ON c.id = p.customer_id
    LEFT JOIN sales_order o ON o.id = p.source_order_id
    LEFT JOIN employee m ON m.id = p.manager_employee_id
    LEFT JOIN department d ON d.id = p.department_id `

func today() string { return timeutil.Today(timeutil.JST) }

func nullID(v sql.NullInt64) *int64 {
	if !v.Valid {
		return nil
	}
	x := v.Int64
	return &x
}

func scanProject(sc interface{ Scan(...any) error }) (Project, error) {
	var p Project
	var cust, order, mgr, dept sql.NullInt64
	err := sc.Scan(&p.ID, &p.ProjectNo, &p.Name, &cust, &p.CustomerName, &order, &p.OrderNo,
		&mgr, &p.ManagerName, &dept, &p.DepartmentName,
		&p.Status, &p.StartOn, &p.DueOn, &p.CompletedOn, &p.RevenueAmount,
		&p.BudgetMaterial, &p.BudgetLabor, &p.BudgetExpense, &p.BudgetOutsource, &p.Note, &p.CreatedAt, &p.UpdatedAt, &p.Version,
		&p.TaskCount, &p.TaskDone, &p.Progress)
	p.CustomerID, p.SourceOrderID, p.ManagerEmployeeID, p.DepartmentID = nullID(cust), nullID(order), nullID(mgr), nullID(dept)
	p.StatusLabel = statusLabels[p.Status]
	p.Late = p.DueOn != "" && p.DueOn < today() && p.Status != "done" && p.Status != "cancelled"
	return p, err
}

// Filter は一覧の条件。
type Filter struct {
	Q          string
	Status     string
	CustomerID int64
	OpenOnly   bool
	Limit      int
	Offset     int
	// Sort は並べ替えの指定（ListSort の項目。ゼロ値はいつもの並び順）
	Sort SortSpec
	// Viewer は見る人。元の受注の番号・ID と売上（受注の金額）は、この人がその受注を見てよい案件の分だけ返し、
	// 見てよくない案件は order_hidden を true にする（受注の機能を使っていて、受注を見る権限の範囲に入るか。OrderAccess）。
	// nil なら限らない（業務の内部処理・テスト用。画面へ返すときは必ず渡す）
	Viewer *rbac.Principal
	// Access は、一覧に出す案件の範囲（案件を見る権限の範囲。opsscope）。件数・並べ替え・ページも、この範囲の中で数える。
	// nil なら限らない（業務の内部処理・テスト用。画面へ返すとき・出力するときは必ず渡す）
	Access *opsscope.Access
}

// List は案件の一覧を返す。
func (s *Service) List(ctx context.Context, f Filter) ([]Project, int, error) {
	where := []string{"p.deleted_at IS NULL"}
	var args []any
	if f.Access != nil {
		c, a := f.Access.Clause(opsscope.Project, "p")
		where = append(where, c)
		args = append(args, a...)
	}
	if q := strings.TrimSpace(f.Q); q != "" {
		where = append(where, "(p.name LIKE ? OR p.project_no LIKE ? OR c.name LIKE ?)")
		like := "%" + q + "%"
		args = append(args, like, like, like)
	}
	if f.Status != "" {
		where = append(where, "p.status = ?")
		args = append(args, f.Status)
	}
	if f.OpenOnly {
		where = append(where, "p.status IN ('planning','active','on_hold')")
	}
	if f.CustomerID > 0 {
		where = append(where, "p.customer_id = ?")
		args = append(args, f.CustomerID)
	}
	cond := strings.Join(where, " AND ")
	q := s.db.Read()
	var total int
	if err := q.QueryRowContext(ctx, `SELECT COUNT(*)`+projectFrom+` WHERE `+cond, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	limit := f.Limit
	if limit <= 0 || limit > 500 {
		limit = 50
	}
	rows, err := q.QueryContext(ctx, `SELECT `+projectColumns+projectFrom+` WHERE `+cond+`
        ORDER BY `+ListSort.OrderBy(f.Sort)+` LIMIT ? OFFSET ?`, append(args, limit, f.Offset)...)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = rows.Close() }()
	out := []Project{}
	for rows.Next() {
		p, err := scanProject(rows)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	if f.Viewer != nil {
		ptrs := make([]*Project, len(out))
		for i := range out {
			ptrs[i] = &out[i]
		}
		if err := s.hideOrders(ctx, ptrs, f.Viewer); err != nil {
			return nil, 0, err
		}
	}
	return out, total, nil
}

// Get は案件 1 件を返す（元の受注の番号・売上を含む。業務の内部処理用。画面へ返すときは View を使う）。
func (s *Service) Get(ctx context.Context, id int64) (*Project, error) {
	return getProject(ctx, s.db.Read(), id)
}

// View は、見る人 p に合わせた案件を返す。元の受注の番号・ID は、その受注を見てよいときだけ返す（見てよくなければ order_hidden）。
func (s *Service) View(ctx context.Context, id int64, p *rbac.Principal) (*Project, error) {
	proj, err := s.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	if err := s.hideOrders(ctx, []*Project{proj}, p); err != nil {
		return nil, err
	}
	return proj, nil
}

// OrderVisible は、見る人 p が案件 proj の元の受注を見てよいかを返す（受注から作っていない案件は false）。
// 受注の機能を会社で使っていて、受注を見る権限があり、その受注が権限の範囲（担当部署）に入るときだけ true。
func (s *Service) OrderVisible(ctx context.Context, proj *Project, p *rbac.Principal) (bool, error) {
	if proj == nil || proj.SourceOrderID == nil {
		return false, nil
	}
	q := s.db.Read()
	a, err := orderAccess(ctx, q, p)
	if err != nil || !a.Granted() {
		return false, err
	}
	return salesscope.CanSee(ctx, q, salesscope.Order, *proj.SourceOrderID, a)
}

// orderAccess は、見る人 p が受注を見てよい範囲を返す（受注の機能を会社で使っていなければ、何も見せない）。
func orderAccess(ctx context.Context, q store.Queryer, p *rbac.Principal) (salesscope.Access, error) {
	on, err := modules.IsEnabled(ctx, q, modules.Order)
	if err != nil || !on {
		return salesscope.None(), err
	}
	return salesscope.For(ctx, q, p, rbac.PermOrderRead)
}

// hideOrders は、見る人 p がその受注を見てよくない案件の、元の受注の番号・ID を空にする。
// 売上は受注の金額を写したものなので、原価・粗利も見られない人には 0 にして返す（revenue_hidden）。
// 取得したあとに画面で隠すのではなく、応答に入れない。
func (s *Service) hideOrders(ctx context.Context, list []*Project, p *rbac.Principal) error {
	var ids []int64
	for _, x := range list {
		if x.SourceOrderID != nil {
			ids = append(ids, *x.SourceOrderID)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	q := s.db.Read()
	a, err := orderAccess(ctx, q, p)
	if err != nil {
		return err
	}
	visible, err := salesscope.VisibleIDs(ctx, q, salesscope.Order, ids, a)
	if err != nil {
		return err
	}
	showRevenue := false
	if p != nil && p.Has(rbac.PermCostRead) {
		if showRevenue, err = modules.IsEnabled(ctx, q, modules.Cost); err != nil {
			return err
		}
	}
	for _, x := range list {
		if x.SourceOrderID == nil || visible[*x.SourceOrderID] {
			continue
		}
		x.SourceOrderID, x.OrderNo, x.OrderHidden = nil, "", true
		if !showRevenue {
			x.RevenueAmount, x.RevenueHidden = 0, true
		}
	}
	return nil
}

func getProject(ctx context.Context, q store.Queryer, id int64) (*Project, error) {
	p, err := scanProject(q.QueryRowContext(ctx, `SELECT `+projectColumns+projectFrom+` WHERE p.id = ? AND p.deleted_at IS NULL`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, store.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &p, nil
}

func isDate(s string) bool {
	if s == "" {
		return true
	}
	_, err := time.Parse(timeutil.DateLayout, s)
	return err == nil && len(s) == 10
}

func validate(ctx context.Context, q store.Queryer, in *Input) error {
	errs := map[string]string{}
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" || len([]rune(in.Name)) > 100 {
		errs["name"] = "案件名を 100 文字以内で入力してください。"
	}
	if in.Status == "" {
		in.Status = "planning"
	}
	if _, ok := statusLabels[in.Status]; !ok {
		errs["status"] = "状態を選んでください。"
	}
	for field, v := range map[string]string{"start_on": in.StartOn, "due_on": in.DueOn, "completed_on": in.CompletedOn} {
		if !isDate(v) {
			errs[field] = "日付の形が正しくありません。"
		}
	}
	if in.StartOn != "" && in.DueOn != "" && in.DueOn < in.StartOn {
		errs["due_on"] = "納期は開始日と同じか後にしてください。"
	}
	for field, v := range map[string]int64{"revenue_amount": in.RevenueAmount, "budget_material": in.BudgetMaterial,
		"budget_labor": in.BudgetLabor, "budget_expense": in.BudgetExpense, "budget_outsource": in.BudgetOutsource} {
		if v < 0 || v > 100_000_000_000 {
			errs[field] = "金額が正しくありません。"
		}
	}
	if in.Status == "done" && in.CompletedOn == "" {
		in.CompletedOn = today()
	}
	check := func(field, table string, id *int64, message string) {
		if id == nil || *id == 0 {
			return
		}
		var n int
		if err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM `+table+` WHERE id = ? AND deleted_at IS NULL`, *id).Scan(&n); err != nil || n == 0 {
			errs[field] = message
		}
	}
	check("customer_id", "customer", in.CustomerID, "お客様が見つかりません。選び直してください。")
	check("manager_employee_id", "employee", in.ManagerEmployeeID, "担当者が見つかりません。選び直してください。")
	check("department_id", "department", in.DepartmentID, "部署が見つかりません。選び直してください。")
	if len(errs) > 0 {
		return biz.Invalid(errs)
	}
	return nil
}

func nz(p *int64) any {
	if p == nil || *p == 0 {
		return nil
	}
	return *p
}

func nullIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func nextNo(ctx context.Context, tx *sql.Tx, on string) (string, error) {
	fiscal, err := numbering.FiscalYearStartMonth(ctx, tx)
	if err != nil {
		return "", err
	}
	t, err := time.ParseInLocation(timeutil.DateLayout, on, timeutil.JST)
	if err != nil {
		t = timeutil.Now().In(timeutil.JST)
	}
	return numbering.NextWithRetry(ctx, tx, numbering.CodeProject, t, fiscal)
}

// Create は案件を登録する（受注から作らない場合）。
func (s *Service) Create(ctx context.Context, in Input, actor biz.Actor) (int64, error) {
	if err := validate(ctx, s.db.Read(), &in); err != nil {
		return 0, err
	}
	var id int64
	err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		// 同じ送信の識別子で登録済みなら、前に作った案件を返す（番号も取らない）
		if rid, found, err := biz.LookupRequestKey(ctx, tx, in.RequestKey, "project", actor.UserID); err != nil || found {
			id = rid
			return err
		}
		on := in.StartOn
		if on == "" {
			on = today()
		}
		no, err := nextNo(ctx, tx, on)
		if err != nil {
			return err
		}
		now := timeutil.NowString()
		res, err := tx.ExecContext(ctx, `
            INSERT INTO project (project_no, name, customer_id, manager_employee_id, department_id, status, start_on, due_on,
                completed_on, revenue_amount, budget_material, budget_labor, budget_expense, budget_outsource, note,
                created_at, created_by, updated_at, updated_by)
            VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			no, in.Name, nz(in.CustomerID), nz(in.ManagerEmployeeID), nz(in.DepartmentID), in.Status,
			nullIfEmpty(in.StartOn), nullIfEmpty(in.DueOn), nullIfEmpty(in.CompletedOn), in.RevenueAmount,
			in.BudgetMaterial, in.BudgetLabor, in.BudgetExpense, in.BudgetOutsource, strings.TrimSpace(in.Note),
			now, actor.UserID, now, actor.UserID)
		if err != nil {
			return err
		}
		if id, err = res.LastInsertId(); err != nil {
			return err
		}
		if err := biz.SaveRequestKey(ctx, tx, in.RequestKey, "project", id, actor.UserID); err != nil {
			return err
		}
		return audit.Write(ctx, tx, actor.Entry(audit.ActionCreate, "project", id, fmt.Sprintf("案件 %s「%s」を登録しました", no, in.Name), nil))
	})
	return id, err
}

// CreateFromOrder は受注から案件を作る（お客様・件名・納期・売上（税抜）を写す）。1 つの受注から作れる案件は 1 つ。
// 案件の部署を確かめない（業務の内部処理・お試し用のデータ用）。画面からは CreateFromOrderIn を使う。
func (s *Service) CreateFromOrder(ctx context.Context, orderID int64, actor biz.Actor) (int64, error) {
	return s.CreateFromOrderIn(ctx, orderID, actor, opsscope.Full())
}

// CreateFromOrderIn は、受注から案件を作る。案件の担当部署は元の受注の担当部署を引き継ぎ（決めていなければ受注の担当者の部署。
// どちらも無ければ全社共通）、その部署が assign（案件を作る権限の範囲）で選べないときは作らない。
func (s *Service) CreateFromOrderIn(ctx context.Context, orderID int64, actor biz.Actor, assign opsscope.Access) (int64, error) {
	var id int64
	err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		var (
			no, subject, status, due, orderedOn string
			customer, total, tax                int64
			staff, orderDept                    sql.NullInt64
		)
		err := tx.QueryRowContext(ctx, `
            SELECT order_no, subject, status, COALESCE(due_on, ''), ordered_on, customer_id, total, tax_total, staff_employee_id, department_id
            FROM sales_order WHERE id = ? AND deleted_at IS NULL`, orderID).
			Scan(&no, &subject, &status, &due, &orderedOn, &customer, &total, &tax, &staff, &orderDept)
		if errors.Is(err, sql.ErrNoRows) {
			return biz.InvalidField("order_id", "受注が見つかりません。一覧から選び直してください。")
		}
		if err != nil {
			return err
		}
		if status == "cancelled" {
			return biz.State(CodeInvalidState, "取り消した受注からは案件を作れません。", "受注の状態を確かめてください。")
		}
		var existing string
		err = tx.QueryRowContext(ctx, `SELECT project_no FROM project WHERE source_order_id = ? AND deleted_at IS NULL`, orderID).Scan(&existing)
		if err == nil {
			return biz.State(CodeAlreadyConverted, fmt.Sprintf("この受注からは、すでに案件 %s を作っています。", existing), "案件の一覧で確かめてください。")
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		dept := orderDept
		if !dept.Valid && staff.Valid {
			_ = tx.QueryRowContext(ctx, `SELECT department_id FROM employee WHERE id = ?`, staff.Int64).Scan(&dept)
		}
		if !assign.AllowsAssign(nullID(dept)) {
			return biz.State(CodeOutOfScope, "元の受注の担当部署では、案件を作る権限がありません。",
				"役割の権限の範囲を管理者に確かめてもらうか、範囲に入る方に操作してもらってください。")
		}
		pno, err := nextNo(ctx, tx, orderedOn)
		if err != nil {
			return err
		}
		now := timeutil.NowString()
		res, err := tx.ExecContext(ctx, `
            INSERT INTO project (project_no, name, customer_id, source_order_id, manager_employee_id, department_id, status,
                start_on, due_on, revenue_amount, created_at, created_by, updated_at, updated_by)
            VALUES (?, ?, ?, ?, ?, ?, 'active', ?, ?, ?, ?, ?, ?, ?)`,
			pno, subject, customer, orderID, nullID(staff), nullID(dept), orderedOn, nullIfEmpty(due), total-tax,
			now, actor.UserID, now, actor.UserID)
		if err != nil {
			if strings.Contains(err.Error(), "ux_project_order") || strings.Contains(err.Error(), "project.source_order_id") {
				return biz.State(CodeAlreadyConverted, "この受注からは、すでに案件を作っています。", "案件の一覧で確かめてください。")
			}
			return err
		}
		if id, err = res.LastInsertId(); err != nil {
			return err
		}
		return audit.Write(ctx, tx, actor.Entry(audit.ActionCreate, "project", id,
			fmt.Sprintf("受注 %s から案件 %s を作りました", no, pno), map[string]any{"order_id": orderID}))
	})
	return id, err
}

// Update は案件を変更する。
func (s *Service) Update(ctx context.Context, in Input, actor biz.Actor) error {
	if err := validate(ctx, s.db.Read(), &in); err != nil {
		return err
	}
	// 売上を見せていない人の変更では、売上を変えない（画面に出していない 0 で上書きしないため）
	keepRevenue := 0
	if in.KeepRevenue {
		keepRevenue = 1
	}
	return s.db.Tx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `
            UPDATE project SET name = ?, customer_id = ?, manager_employee_id = ?, department_id = ?, status = ?,
                start_on = ?, due_on = ?, completed_on = ?, revenue_amount = CASE WHEN ? = 1 THEN revenue_amount ELSE ? END,
                budget_material = ?, budget_labor = ?,
                budget_expense = ?, budget_outsource = ?, note = ?, updated_at = ?, updated_by = ?, version = version + 1
            WHERE id = ? AND deleted_at IS NULL AND version = ?`,
			in.Name, nz(in.CustomerID), nz(in.ManagerEmployeeID), nz(in.DepartmentID), in.Status,
			nullIfEmpty(in.StartOn), nullIfEmpty(in.DueOn), nullIfEmpty(in.CompletedOn), keepRevenue, in.RevenueAmount,
			in.BudgetMaterial, in.BudgetLabor, in.BudgetExpense, in.BudgetOutsource, strings.TrimSpace(in.Note),
			timeutil.NowString(), actor.UserID, in.ID, in.Version)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return store.ErrConflict
		}
		return audit.Write(ctx, tx, actor.Entry(audit.ActionUpdate, "project", in.ID, "案件「"+in.Name+"」を変更しました", nil))
	})
}

// Delete は案件を削除する（原価に関わる記録がある案件は削除できない。中止にする）。
func (s *Service) Delete(ctx context.Context, id int64, actor biz.Actor) error {
	return s.db.Tx(ctx, func(tx *sql.Tx) error {
		p, err := getProject(ctx, tx, id)
		if err != nil {
			return err
		}
		var n int
		if err := tx.QueryRowContext(ctx, `
            SELECT (SELECT COUNT(*) FROM stock_move WHERE project_id = ?)
                 + (SELECT COUNT(*) FROM stock_allocation WHERE project_id = ?)
                 + (SELECT COUNT(*) FROM work_log WHERE project_id = ? AND deleted_at IS NULL)
                 + (SELECT COUNT(*) FROM cost_entry WHERE project_id = ? AND deleted_at IS NULL)
                 + (SELECT COUNT(*) FROM expense_line WHERE project_id = ?)`, id, id, id, id, id).Scan(&n); err != nil {
			return err
		}
		if n > 0 {
			return biz.State(CodeHasRecords, "この案件には在庫・作業時間・経費などの記録があるため、削除できません。",
				"やめる場合は状態を「中止」にしてください（記録は残ります）。")
		}
		now := timeutil.NowString()
		// 案件と一緒にごみ箱へ入れる工程（戻すと一緒に戻る。前に 1 つずつ削除した工程は、それぞれのごみ箱の記録のまま）
		tasks, err := trash.IDs(ctx, tx, `SELECT id FROM process_task WHERE project_id = ? AND deleted_at IS NULL`, id)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE process_task SET deleted_at = ? WHERE project_id = ? AND deleted_at IS NULL`, now, id); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE project SET deleted_at = ?, updated_by = ? WHERE id = ?`, now, actor.UserID, id); err != nil {
			return err
		}
		if err := trash.Record(ctx, tx, trash.Entry{Kind: trash.KindProject, RecordID: id, Label: p.ProjectNo + " " + p.Name,
			Prior: map[string]any{"tasks": tasks}, Actor: actor}); err != nil {
			return err
		}
		return audit.Write(ctx, tx, actor.Entry(audit.ActionDelete, "project", id, fmt.Sprintf("案件 %s「%s」を削除しました（ごみ箱へ）", p.ProjectNo, p.Name), nil))
	})
}

// OrderOption は、案件を作れる受注。
type OrderOption struct {
	ID           int64  `json:"id"`
	OrderNo      string `json:"order_no"`
	Subject      string `json:"subject"`
	CustomerName string `json:"customer_name"`
	OrderedOn    string `json:"ordered_on"`
	DueOn        string `json:"due_on"`
	Amount       int64  `json:"amount"`
}

// OrderOptions は、まだ案件を作っていない受注を返す（取り消したものを除く。access の範囲の受注だけ）。
func (s *Service) OrderOptions(ctx context.Context, access salesscope.Access) ([]OrderOption, error) {
	scope, args := access.Clause(salesscope.Order, "o")
	rows, err := s.db.Read().QueryContext(ctx, `
        SELECT o.id, o.order_no, o.subject, c.name, o.ordered_on, COALESCE(o.due_on, ''), o.total - o.tax_total
        FROM sales_order o JOIN customer c ON c.id = o.customer_id
        WHERE o.deleted_at IS NULL AND o.status <> 'cancelled'
          AND NOT EXISTS (SELECT 1 FROM project p WHERE p.source_order_id = o.id AND p.deleted_at IS NULL)
          AND `+scope+`
        ORDER BY o.ordered_on DESC, o.id DESC LIMIT 200`, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []OrderOption{}
	for rows.Next() {
		var o OrderOption
		if err := rows.Scan(&o.ID, &o.OrderNo, &o.Subject, &o.CustomerName, &o.OrderedOn, &o.DueOn, &o.Amount); err != nil {
			return nil, err
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

// ---------------------------------------------------------------------------
// 作業工程
// ---------------------------------------------------------------------------

// Task は工程 1 件。
type Task struct {
	ID                 int64  `json:"id"`
	ProjectID          int64  `json:"project_id"`
	Name               string `json:"name"`
	AssigneeEmployeeID *int64 `json:"assignee_employee_id"`
	AssigneeName       string `json:"assignee_name"`
	PlannedStartOn     string `json:"planned_start_on"`
	PlannedEndOn       string `json:"planned_end_on"`
	ActualStartOn      string `json:"actual_start_on"`
	ActualEndOn        string `json:"actual_end_on"`
	Progress           int    `json:"progress"`
	Status             string `json:"status"`
	StatusLabel        string `json:"status_label"`
	SortOrder          int    `json:"sort_order"`
	Note               string `json:"note"`
	Late               bool   `json:"late"`
	Version            int    `json:"version"`
}

// TaskInput は工程の入力。
type TaskInput struct {
	ID                 int64
	ProjectID          int64
	Name               string
	AssigneeEmployeeID *int64
	PlannedStartOn     string
	PlannedEndOn       string
	ActualStartOn      string
	ActualEndOn        string
	Progress           int
	SortOrder          int
	Note               string
	Version            int
	// RequestKey は登録の送信の識別子（押し直しで二重に登録しない。biz.LookupRequestKey）。
	RequestKey string
}

// Tasks は案件の工程を並び順に返す。
func (s *Service) Tasks(ctx context.Context, projectID int64) ([]Task, error) {
	rows, err := s.db.Read().QueryContext(ctx, `
        SELECT t.id, t.project_id, t.name, t.assignee_employee_id, COALESCE(e.last_name || ' ' || e.first_name, ''),
               t.planned_start_on, t.planned_end_on, COALESCE(t.actual_start_on, ''), COALESCE(t.actual_end_on, ''),
               t.progress, t.status, t.sort_order, t.note, t.version
        FROM process_task t LEFT JOIN employee e ON e.id = t.assignee_employee_id
        WHERE t.project_id = ? AND t.deleted_at IS NULL
        ORDER BY t.sort_order, t.planned_start_on, t.id`, projectID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []Task{}
	now := today()
	for rows.Next() {
		var t Task
		var assignee sql.NullInt64
		if err := rows.Scan(&t.ID, &t.ProjectID, &t.Name, &assignee, &t.AssigneeName, &t.PlannedStartOn, &t.PlannedEndOn,
			&t.ActualStartOn, &t.ActualEndOn, &t.Progress, &t.Status, &t.SortOrder, &t.Note, &t.Version); err != nil {
			return nil, err
		}
		t.AssigneeEmployeeID = nullID(assignee)
		t.StatusLabel = taskStatusLabels[t.Status]
		t.Late = t.Status != "done" && t.PlannedEndOn < now
		out = append(out, t)
	}
	return out, rows.Err()
}

// SaveTask は工程を登録・変更する。状態は進み具合から決める（100% で完了）。
func (s *Service) SaveTask(ctx context.Context, in TaskInput, actor biz.Actor) (int64, error) {
	errs := map[string]string{}
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" || len([]rune(in.Name)) > 100 {
		errs["name"] = "工程の名前を 100 文字以内で入力してください。"
	}
	if in.PlannedStartOn == "" || !isDate(in.PlannedStartOn) {
		errs["planned_start_on"] = "予定の開始日を選んでください。"
	}
	if in.PlannedEndOn == "" || !isDate(in.PlannedEndOn) {
		errs["planned_end_on"] = "予定の終了日を選んでください。"
	} else if in.PlannedEndOn < in.PlannedStartOn {
		errs["planned_end_on"] = "予定の終了日は開始日と同じか後にしてください。"
	}
	if !isDate(in.ActualStartOn) || !isDate(in.ActualEndOn) {
		errs["actual_start_on"] = "実績の日付の形が正しくありません。"
	}
	if in.ActualStartOn != "" && in.ActualEndOn != "" && in.ActualEndOn < in.ActualStartOn {
		errs["actual_end_on"] = "実績の終了日は開始日と同じか後にしてください。"
	}
	if in.Progress < 0 || in.Progress > 100 {
		errs["progress"] = "進み具合は 0〜100% で入力してください。"
	}
	if len(errs) > 0 {
		return 0, biz.Invalid(errs)
	}
	status := "todo"
	switch {
	case in.Progress == 100:
		status = "done"
		if in.ActualEndOn == "" {
			in.ActualEndOn = today()
		}
		if in.ActualStartOn == "" {
			in.ActualStartOn = in.PlannedStartOn
		}
	case in.Progress > 0 || in.ActualStartOn != "":
		status = "doing"
		if in.ActualStartOn == "" {
			in.ActualStartOn = today()
		}
	}
	id := in.ID
	err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		p, err := getProject(ctx, tx, in.ProjectID)
		if err != nil {
			return err
		}
		if p.Status == "cancelled" {
			return biz.State(CodeInvalidState, "中止した案件の工程は変更できません。", "案件の状態を確かめてください。")
		}
		now := timeutil.NowString()
		if id == 0 {
			if rid, found, err := biz.LookupRequestKey(ctx, tx, in.RequestKey, "process_task", actor.UserID); err != nil || found {
				id = rid
				return err
			}
			res, err := tx.ExecContext(ctx, `
                INSERT INTO process_task (project_id, name, assignee_employee_id, planned_start_on, planned_end_on,
                    actual_start_on, actual_end_on, progress, status, sort_order, note, created_at, created_by, updated_at, updated_by)
                VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
				in.ProjectID, in.Name, nz(in.AssigneeEmployeeID), in.PlannedStartOn, in.PlannedEndOn,
				nullIfEmpty(in.ActualStartOn), nullIfEmpty(in.ActualEndOn), in.Progress, status, in.SortOrder,
				strings.TrimSpace(in.Note), now, actor.UserID, now, actor.UserID)
			if err != nil {
				return err
			}
			if id, err = res.LastInsertId(); err != nil {
				return err
			}
			if err := biz.SaveRequestKey(ctx, tx, in.RequestKey, "process_task", id, actor.UserID); err != nil {
				return err
			}
			return audit.Write(ctx, tx, actor.Entry(audit.ActionCreate, "process_task", id,
				fmt.Sprintf("案件 %s に工程「%s」を追加しました", p.ProjectNo, in.Name), nil))
		}
		res, err := tx.ExecContext(ctx, `
            UPDATE process_task SET name = ?, assignee_employee_id = ?, planned_start_on = ?, planned_end_on = ?,
                actual_start_on = ?, actual_end_on = ?, progress = ?, status = ?, sort_order = ?, note = ?,
                updated_at = ?, updated_by = ?, version = version + 1
            WHERE id = ? AND project_id = ? AND deleted_at IS NULL AND version = ?`,
			in.Name, nz(in.AssigneeEmployeeID), in.PlannedStartOn, in.PlannedEndOn,
			nullIfEmpty(in.ActualStartOn), nullIfEmpty(in.ActualEndOn), in.Progress, status, in.SortOrder,
			strings.TrimSpace(in.Note), now, actor.UserID, id, in.ProjectID, in.Version)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return store.ErrConflict
		}
		return audit.Write(ctx, tx, actor.Entry(audit.ActionUpdate, "process_task", id,
			fmt.Sprintf("案件 %s の工程「%s」を変更しました（進み具合 %d%%）", p.ProjectNo, in.Name, in.Progress), nil))
	})
	return id, err
}

// DeleteTask は工程を削除する（作業の記録に使われている工程は削除できない）。
func (s *Service) DeleteTask(ctx context.Context, projectID, taskID int64, actor biz.Actor) error {
	return s.db.Tx(ctx, func(tx *sql.Tx) error {
		var name string
		err := tx.QueryRowContext(ctx, `SELECT name FROM process_task WHERE id = ? AND project_id = ? AND deleted_at IS NULL`, taskID, projectID).Scan(&name)
		if errors.Is(err, sql.ErrNoRows) {
			return store.ErrNotFound
		}
		if err != nil {
			return err
		}
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM work_log WHERE task_id = ? AND deleted_at IS NULL`, taskID).Scan(&n); err != nil {
			return err
		}
		if n > 0 {
			return biz.State(CodeHasRecords, "この工程には作業の記録があるため、削除できません。", "進み具合を 100% にして完了にしてください。")
		}
		if _, err := tx.ExecContext(ctx, `UPDATE process_task SET deleted_at = ?, updated_by = ? WHERE id = ?`, timeutil.NowString(), actor.UserID, taskID); err != nil {
			return err
		}
		var pno string
		_ = tx.QueryRowContext(ctx, `SELECT project_no FROM project WHERE id = ?`, projectID).Scan(&pno)
		if err := trash.Record(ctx, tx, trash.Entry{Kind: trash.KindTask, RecordID: taskID, Label: name,
			Origin: "案件 " + pno + " の工程", Actor: actor}); err != nil {
			return err
		}
		return audit.Write(ctx, tx, actor.Entry(audit.ActionDelete, "process_task", taskID, "工程「"+name+"」を削除しました（ごみ箱へ）", nil))
	})
}
