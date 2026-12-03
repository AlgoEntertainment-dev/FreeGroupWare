package server

import (
	"context"
	"net/http"
	"strings"
	"time"

	"gyomu/app/internal/cost"
	"gyomu/app/internal/httpx"
	"gyomu/app/internal/modules"
	"gyomu/app/internal/opsscope"
	"gyomu/app/internal/project"
	"gyomu/app/internal/rbac"
	"gyomu/app/internal/salesscope"
	"gyomu/app/internal/timeutil"
	"gyomu/app/internal/trash"
)

// opsShiftDate は日付を days 日ずらす。
func opsShiftDate(date string, days int) string {
	t, err := time.Parse(timeutil.DateLayout, date)
	if err != nil {
		return date
	}
	return t.AddDate(0, 0, days).Format(timeutil.DateLayout)
}

func optionalPathID(r *http.Request, name string) (int64, error) {
	if r.PathValue(name) == "" {
		return 0, nil
	}
	return pathID(r, name)
}

// ---------------------------------------------------------------------------
// 案件
//
// 見られる案件は、案件を見る権限の範囲（担当部署・全社共通・自分の案件。opsscope）。
// 一覧・詳細・出力・検索・ホームの件数・選択肢・工程・原価・期限で同じ条件を使い、範囲の外の案件は「見つかりません」（404）。
// ---------------------------------------------------------------------------

// projectFilter は案件の一覧の条件（並べ替えを含む）と、見られる範囲を読む（一覧・出力・選択肢で同じ条件・同じ範囲・同じ並び順を使う）。
// 元の受注の番号と売上は、見る人がその受注を見てよい案件の分だけ返す（Viewer。一覧と出力で同じ）。
func (s *Server) projectFilter(r *http.Request) (project.Filter, error) {
	q := r.URL.Query()
	f := project.Filter{Q: q.Get("q"), Status: q.Get("status"), OpenOnly: q.Get("open") == "1", CustomerID: queryInt64(r, "customer_id"),
		Viewer: principalFrom(r.Context())}
	var err error
	if f.Access, err = s.opsFilter(r.Context(), rbac.PermProjectRead); err != nil {
		return f, err
	}
	f.Sort, err = listSort(r, project.ListSort)
	return f, err
}

func (s *Server) handleListProjects(w http.ResponseWriter, r *http.Request) error {
	pg := readPage(r)
	f, err := s.projectFilter(r)
	if err != nil {
		return err
	}
	f.Limit, f.Offset = pg.limit(), pg.offset()
	list, total, err := s.project.List(r.Context(), f)
	if err != nil {
		return err
	}
	writePage(w, list, total, pg)
	return nil
}

// handleProjectOrderOptions は、まだ案件を作っていない受注を返す（受注を見る権限が要る）。
func (s *Server) handleProjectOrderOptions(w http.ResponseWriter, r *http.Request) error {
	if !principalFrom(r.Context()).Has(rbac.PermOrderRead) {
		return httpx.Forbidden("受注を見る権限がありません。")
	}
	// 選べるのは、受注を見る権限の範囲（担当部署）の受注だけ
	access, err := salesscope.PickOrders(r.Context(), s.db.Read(), principalFrom(r.Context()))
	if err != nil {
		return err
	}
	list, err := s.project.OrderOptions(r.Context(), access)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": list})
	return nil
}

func (s *Server) handleGetProject(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	// 案件を見る権限の範囲の外の案件は、無い案件と同じ「見つかりません」
	if err := s.requireOpsRecord(ctx, opsscope.Project, id, rbac.PermProjectRead); err != nil {
		return err
	}
	p := principalFrom(ctx)
	// 元の受注の番号・売上は、その受注を見てよいときだけ返す（見てよくなければ order_hidden）
	proj, err := s.project.View(ctx, id, p)
	if err != nil {
		return err
	}
	enabled, err := modules.EnabledSet(ctx, s.db.Read())
	if err != nil {
		return err
	}
	// 工程・原価は、それぞれを見る権限の範囲にもこの案件が入るときだけ（工程の一覧・原価の画面と同じ決まり）
	taskRead := enabled[modules.Process] && s.canOps(ctx, opsscope.Project, id, rbac.PermTaskRead)
	costRead := enabled[modules.Cost] && s.canOps(ctx, opsscope.Project, id, rbac.PermCostRead)
	out := map[string]any{"project": proj, "tasks": []project.Task{}}
	if taskRead {
		tasks, err := s.project.Tasks(ctx, id)
		if err != nil {
			return err
		}
		out["tasks"] = tasks
	}
	out["can"] = map[string]bool{
		"update":     s.canOps(ctx, opsscope.Project, id, rbac.PermProjectUpdate),
		"delete":     s.canOps(ctx, opsscope.Project, id, rbac.PermProjectDelete),
		"task_read":  taskRead,
		"task":       taskRead && s.canOps(ctx, opsscope.Project, id, rbac.PermTaskUpdate),
		"cost":       costRead,
		"cost_entry": costRead && s.canOps(ctx, opsscope.Project, id, rbac.PermCostEntry),
		"work_log":   enabled[modules.Cost] && p.Has(rbac.PermWorkLog),
		"stock_read": enabled[modules.Inventory] && p.Has(rbac.PermItemRead),
		"stock":      enabled[modules.Inventory] && p.Has(rbac.PermStockMove),
		"expense":    enabled[modules.Expense] && p.Has(rbac.PermExpenseCreate),
	}
	httpx.WriteJSON(w, http.StatusOK, out)
	return nil
}

type projectReq struct {
	OrderID           int64  `json:"order_id"`
	Name              string `json:"name"`
	CustomerID        *int64 `json:"customer_id"`
	ManagerEmployeeID *int64 `json:"manager_employee_id"`
	// DepartmentID は担当部署。送られなければ、登録では責任者・操作した人の部署から決め、変更ではいまのまま（null は全社共通）
	DepartmentID    optionalID `json:"department_id"`
	Status          string     `json:"status"`
	StartOn         string     `json:"start_on"`
	DueOn           string     `json:"due_on"`
	CompletedOn     string     `json:"completed_on"`
	RevenueAmount   int64      `json:"revenue_amount"`
	BudgetMaterial  int64      `json:"budget_material"`
	BudgetLabor     int64      `json:"budget_labor"`
	BudgetExpense   int64      `json:"budget_expense"`
	BudgetOutsource int64      `json:"budget_outsource"`
	Note            string     `json:"note"`
	Version         int        `json:"version"`
	// RequestKey は登録の送信の識別子（押し直しで二重に登録しない。変更では使わない）
	RequestKey string `json:"request_key"`
}

// input は、担当部署を除いた入力（担当部署は、権限の範囲を確かめてから決める）。
func (req projectReq) input(id int64) project.Input {
	return project.Input{
		ID: id, Name: req.Name, CustomerID: req.CustomerID, ManagerEmployeeID: req.ManagerEmployeeID,
		Status: req.Status, StartOn: req.StartOn, DueOn: req.DueOn, CompletedOn: req.CompletedOn, RevenueAmount: req.RevenueAmount,
		BudgetMaterial: req.BudgetMaterial, BudgetLabor: req.BudgetLabor, BudgetExpense: req.BudgetExpense,
		BudgetOutsource: req.BudgetOutsource, Note: req.Note, Version: req.Version, RequestKey: req.RequestKey,
	}
}

func (s *Server) handleCreateProject(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	var req projectReq
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	// 案件の担当部署に選べるのは、案件を登録する権限の範囲の部署と全社共通だけ
	assign, err := s.opsAccess(ctx, rbac.PermProjectCreate)
	if err != nil {
		return err
	}
	var id int64
	if req.OrderID > 0 {
		if !principalFrom(ctx).Has(rbac.PermOrderRead) {
			return httpx.Forbidden("受注を見る権限がないため、受注から案件を作れません。")
		}
		// 見られない受注（ほかの部署の受注）からは、ID を直接指定されても案件を作らない
		if err := s.requireSalesRecord(ctx, salesscope.Order, req.OrderID, rbac.PermOrderRead); err != nil {
			return err
		}
		id, err = s.project.CreateFromOrderIn(ctx, req.OrderID, bizActor(r), assign)
	} else {
		if err := s.checkSalesRefs(ctx, req.CustomerID, nil, nil, nil); err != nil {
			return err
		}
		in := req.input(0)
		if in.DepartmentID, err = s.projectDepartment(ctx, assign, req.DepartmentID.Set, req.DepartmentID.Value, req.ManagerEmployeeID); err != nil {
			return err
		}
		id, err = s.project.Create(ctx, in, bizActor(r))
	}
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusCreated, createdBody(ctx, map[string]any{"id": id, "message": "案件を登録しました。"}))
	return nil
}

func sameID(a, b *int64) bool {
	return (a == nil && b == nil) || (a != nil && b != nil && *a == *b)
}

func (s *Server) handleUpdateProject(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	var req projectReq
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	// 見られない案件は「見つかりません」、見られるが変更の権限の範囲の外なら 403
	if err := s.requireOpsRecord(ctx, opsscope.Project, id, rbac.PermProjectRead, rbac.PermProjectUpdate); err != nil {
		return err
	}
	in := req.input(id)
	// 売上を見せていない人（元の受注を見てよくない人）の変更では、売上を変えない
	cur, err := s.project.View(ctx, id, principalFrom(ctx))
	if err != nil {
		return err
	}
	in.KeepRevenue = cur.RevenueHidden
	// 担当部署: 送られなければ、いまのまま。変えるときは、変更の権限の範囲で選べる部署か全社共通だけ
	in.DepartmentID = cur.DepartmentID
	if req.DepartmentID.Set && !sameID(req.DepartmentID.Value, cur.DepartmentID) {
		upd, err := s.opsAccess(ctx, rbac.PermProjectUpdate)
		if err != nil {
			return err
		}
		if in.DepartmentID, err = s.projectDepartment(ctx, upd, true, req.DepartmentID.Value, nil); err != nil {
			return err
		}
	}
	// お客様を変えるときは、選べる範囲のお客様だけ（いまのひも付けのままなら確かめない）
	if err := s.checkSalesRefs(ctx, req.CustomerID, nil, cur.CustomerID, nil); err != nil {
		return err
	}
	if err := s.project.Update(ctx, in, bizActor(r)); err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"id": id, "message": "案件を保存しました。"})
	return nil
}

func (s *Server) handleDeleteProject(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	return s.trashDelete(w, r, trash.KindProject, id)
}

type orderLineOption struct {
	ID            int64  `json:"id"`
	LineNo        int    `json:"line_no"`
	ItemName      string `json:"item_name"`
	Spec          string `json:"spec"`
	QuantityMilli int64  `json:"quantity_milli"`
	Unit          string `json:"unit"`
}

// handleProjectOrderLines は、案件の元になった受注の明細（品名・数量）を返す（在庫の引当先に選ぶため）。
func (s *Server) handleProjectOrderLines(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	if err := s.requireOpsRecord(ctx, opsscope.Project, id, rbac.PermProjectRead); err != nil {
		return err
	}
	proj, err := s.project.Get(ctx, id)
	if err != nil {
		return err
	}
	items := []orderLineOption{}
	if proj.SourceOrderID != nil {
		rows, err := s.db.Read().QueryContext(ctx, `
            SELECT id, line_no, item_name, spec, quantity_milli, unit FROM order_line WHERE order_id = ? ORDER BY line_no`, *proj.SourceOrderID)
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var o orderLineOption
			if err := rows.Scan(&o.ID, &o.LineNo, &o.ItemName, &o.Spec, &o.QuantityMilli, &o.Unit); err != nil {
				return err
			}
			items = append(items, o)
		}
		if err := rows.Err(); err != nil {
			return err
		}
	}
	// 受注の番号は、その受注を見てよいときだけ返す。単価・金額は返さない（製造に要る品名・仕様・数量・単位だけ）
	visible, err := s.project.OrderVisible(ctx, proj, principalFrom(ctx))
	if err != nil {
		return err
	}
	orderNo := ""
	if visible {
		orderNo = proj.OrderNo
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": items, "order_no": orderNo,
		"order_hidden": proj.SourceOrderID != nil && !visible})
	return nil
}

// ---------------------------------------------------------------------------
// 工程（見られる工程は、工程を見る権限の範囲に入る案件の工程）
// ---------------------------------------------------------------------------

type taskReq struct {
	Name               string `json:"name"`
	AssigneeEmployeeID *int64 `json:"assignee_employee_id"`
	PlannedStartOn     string `json:"planned_start_on"`
	PlannedEndOn       string `json:"planned_end_on"`
	ActualStartOn      string `json:"actual_start_on"`
	ActualEndOn        string `json:"actual_end_on"`
	Progress           int    `json:"progress"`
	SortOrder          int    `json:"sort_order"`
	Note               string `json:"note"`
	Version            int    `json:"version"`
	RequestKey         string `json:"request_key"`
}

func (s *Server) handleListTasks(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	// 工程を見る権限の範囲の外の案件の工程は「見つかりません」（作業時間の記録で工程を選ぶ欄にも使う）
	if err := s.requireOpsRecord(r.Context(), opsscope.Project, id, rbac.PermTaskRead); err != nil {
		return err
	}
	tasks, err := s.project.Tasks(r.Context(), id)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": tasks})
	return nil
}

func (s *Server) handleSaveTask(w http.ResponseWriter, r *http.Request) error {
	projectID, err := pathID(r, "id")
	if err != nil {
		return err
	}
	taskID, err := optionalPathID(r, "taskId")
	if err != nil {
		return err
	}
	var req taskReq
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	if err := s.requireOpsRecord(r.Context(), opsscope.Project, projectID, rbac.PermTaskRead, rbac.PermTaskUpdate); err != nil {
		return err
	}
	id, err := s.project.SaveTask(r.Context(), project.TaskInput{
		ID: taskID, ProjectID: projectID, Name: req.Name, AssigneeEmployeeID: req.AssigneeEmployeeID,
		PlannedStartOn: req.PlannedStartOn, PlannedEndOn: req.PlannedEndOn, ActualStartOn: req.ActualStartOn, ActualEndOn: req.ActualEndOn,
		Progress: req.Progress, SortOrder: req.SortOrder, Note: req.Note, Version: req.Version, RequestKey: req.RequestKey,
	}, bizActor(r))
	if err != nil {
		return err
	}
	status := http.StatusOK
	if taskID == 0 {
		status = http.StatusCreated
	}
	httpx.WriteJSON(w, status, createdBody(r.Context(), map[string]any{"id": id, "message": "工程を保存しました。"}))
	return nil
}

func (s *Server) handleDeleteTask(w http.ResponseWriter, r *http.Request) error {
	if _, err := pathID(r, "id"); err != nil {
		return err
	}
	taskID, err := pathID(r, "taskId")
	if err != nil {
		return err
	}
	return s.trashDelete(w, r, trash.KindTask, taskID)
}

// ganttParams は作業工程表の条件（期間・自分が担当の工程だけ）を読む。期間の指定が無ければ、先週から 2 か月。
// 工程表と出力で同じ条件を使うため、ここだけで読む。
func ganttParams(r *http.Request) (from, to string, assignee int64, err error) {
	from, to = dateParam(r, "from"), dateParam(r, "to")
	if from == "" {
		from = opsShiftDate(todayDate(), -7)
	}
	if to == "" {
		to = opsShiftDate(from, 62)
	}
	if to < from || to > opsShiftDate(from, 190) {
		return "", "", 0, httpx.BadRequest("期間の指定が正しくありません（半年までにしてください）。", "期間を選び直してください。")
	}
	if r.URL.Query().Get("mine") == "1" {
		id, err := selfEmployeeID(principalFrom(r.Context()))
		if err != nil {
			return "", "", 0, err
		}
		assignee = id
	}
	return from, to, assignee, nil
}

// visibleGantt は、作業工程表の工程のうち、工程を見る権限の範囲の案件の工程を返す（工程表と出力で同じ）。
func (s *Server) visibleGantt(ctx context.Context, from, to string, assignee int64) ([]project.GanttTask, error) {
	a, err := s.opsAccess(ctx, rbac.PermTaskRead)
	if err != nil {
		return nil, err
	}
	return s.project.GanttFor(ctx, a, from, to, assignee)
}

// handleGantt は作業工程表（ガント）の工程を返す。期間の指定が無ければ、先週から 2 か月。
func (s *Server) handleGantt(w http.ResponseWriter, r *http.Request) error {
	from, to, assignee, err := ganttParams(r)
	if err != nil {
		return err
	}
	list, err := s.visibleGantt(r.Context(), from, to, assignee)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": list, "from": from, "to": to, "today": todayDate()})
	return nil
}

// ---------------------------------------------------------------------------
// 原価（見られる原価は、原価を見る権限の範囲に入る案件の原価）
// ---------------------------------------------------------------------------

// employeesInScope は、ids の社員のうち、perm の権限の範囲（社員の部署。自分のみなら本人）に入る社員を返す。
func (s *Server) employeesInScope(ctx context.Context, perm string, ids []int64) (map[int64]bool, error) {
	out := map[int64]bool{}
	if len(ids) == 0 || !principalFrom(ctx).Has(perm) {
		return out, nil
	}
	vis, err := s.visibilityFor(ctx, perm)
	if err != nil {
		return nil, err
	}
	clause, args := vis.DepartmentFilter("e.department_id", "e.id")
	idArgs := make([]any, 0, len(ids))
	for _, id := range ids {
		idArgs = append(idArgs, id)
	}
	rows, err := s.db.Read().QueryContext(ctx, `SELECT e.id FROM employee e WHERE e.id IN (`+
		strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")+`) AND `+clause, append(idArgs, args...)...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out[id] = true
	}
	return out, rows.Err()
}

// handleProjectCost は案件の原価と粗利を返す。
// 社員ごとの労務費は単価が分かってしまうため、単価を管理する権限の範囲の社員の分だけ見せる（作業時間は見せる）。
func (s *Server) handleProjectCost(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	if err := s.requireOpsRecord(ctx, opsscope.Project, id, rbac.PermCostRead); err != nil {
		return err
	}
	rep, err := s.cost.Report(ctx, id)
	if err != nil {
		return err
	}
	show := canSeeLaborAmounts(ctx)
	var emps []int64
	for _, l := range rep.LaborLines {
		emps = append(emps, l.EmployeeID)
	}
	inRate, err := s.employeesInScope(ctx, rbac.PermLaborRate, emps)
	if err != nil {
		return err
	}
	for i := range rep.LaborLines {
		if !show || !inRate[rep.LaborLines[i].EmployeeID] {
			rep.LaborLines[i].Amount = 0
		}
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"report": rep, "show_labor_amounts": show})
	return nil
}

func (s *Server) handleProjectWorkLogs(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	// 並べ替えの指定（許可リストに無い項目は 422）
	spec, err := listSort(r, cost.WorkLogSort)
	if err != nil {
		return err
	}
	// 原価を見る権限の範囲の案件の作業時間だけ（範囲の外の案件・無い案件・削除した案件は、どれも空の一覧。有るかどうかを知らせない）
	a, err := s.opsAccess(ctx, rbac.PermCostRead)
	if err != nil {
		return err
	}
	c, args := a.Clause(opsscope.Project, "p")
	list, err := s.cost.WorkLogs(ctx, cost.WorkLogFilter{ProjectID: id, Limit: 2000, Sort: spec, Where: "p.deleted_at IS NULL AND " + c, Args: args})
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": list})
	return nil
}

type costEntryReq struct {
	SpentOn     string `json:"spent_on"`
	Category    string `json:"category"`
	Description string `json:"description"`
	Amount      int64  `json:"amount"`
	Note        string `json:"note"`
	RequestKey  string `json:"request_key"`
}

func (s *Server) handleCreateCostEntry(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	var req costEntryReq
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	if err := s.requireOpsRecord(r.Context(), opsscope.Project, id, rbac.PermCostRead, rbac.PermCostEntry); err != nil {
		return err
	}
	newID, err := s.cost.AddEntry(r.Context(), cost.EntryInput{ProjectID: id, SpentOn: req.SpentOn, Category: req.Category,
		Description: req.Description, Amount: req.Amount, Note: req.Note, RequestKey: req.RequestKey}, bizActor(r))
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusCreated, map[string]any{"id": newID, "message": "原価を追加しました。"})
	return nil
}

func (s *Server) handleDeleteCostEntry(w http.ResponseWriter, r *http.Request) error {
	if _, err := pathID(r, "id"); err != nil {
		return err
	}
	entryID, err := pathID(r, "entryId")
	if err != nil {
		return err
	}
	return s.trashDelete(w, r, trash.KindCostEntry, entryID)
}

func (s *Server) handleCostSummary(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	q := r.URL.Query()
	// 数えるのは、原価を見る権限の範囲の案件だけ（合計にも、ほかの案件の金額を入れない）
	access, err := s.opsFilter(ctx, rbac.PermCostRead)
	if err != nil {
		return err
	}
	list, err := s.cost.Summary(ctx, cost.SummaryFilter{Status: q.Get("status"), OpenOnly: q.Get("open") == "1", Access: access})
	if err != nil {
		return err
	}
	var revenue, total, profit int64
	for _, x := range list {
		revenue += x.Revenue
		total += x.TotalCost
		profit += x.GrossProfit
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": list,
		"totals": map[string]int64{"revenue": revenue, "total_cost": total, "gross_profit": profit}})
	return nil
}

func (s *Server) handleGetCostSettings(w http.ResponseWriter, r *http.Request) error {
	st, err := s.cost.Settings(r.Context())
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"settings": st, "can_manage": principalFrom(r.Context()).Has(rbac.PermLaborRate)})
	return nil
}

func (s *Server) handleUpdateCostSettings(w http.ResponseWriter, r *http.Request) error {
	var req cost.Settings
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	if err := s.cost.UpdateSettings(r.Context(), req, bizActor(r)); err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"message": "原価の設定を保存しました。"})
	return nil
}

// handleListLaborRates は、単価を管理する権限の範囲の社員の単価を返す（社員の部署で絞る）。
func (s *Server) handleListLaborRates(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	vis, err := s.visibilityFor(ctx, rbac.PermLaborRate)
	if err != nil {
		return err
	}
	scope, args := vis.DepartmentFilter("e.department_id", "e.id")
	list, err := s.cost.Rates(ctx, queryInt64(r, "employee_id"), scope, args)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": list})
	return nil
}

type laborRateReq struct {
	EmployeeID    int64  `json:"employee_id"`
	EffectiveFrom string `json:"effective_from"`
	RatePerHour   int64  `json:"rate_per_hour"`
}

func (s *Server) handleSaveLaborRate(w http.ResponseWriter, r *http.Request) error {
	var req laborRateReq
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	// 単価を登録できるのは、単価を管理する権限の範囲の社員だけ（範囲の外の社員は、いない社員と同じ「社員が見つかりません」）
	vis, err := s.visibilityFor(r.Context(), rbac.PermLaborRate)
	if err != nil {
		return err
	}
	scope, args := vis.DepartmentFilter("e.department_id", "e.id")
	id, err := s.cost.SaveRate(r.Context(), cost.RateInput{EmployeeID: req.EmployeeID, EffectiveFrom: req.EffectiveFrom, RatePerHour: req.RatePerHour,
		Scope: scope, ScopeArgs: args}, bizActor(r))
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusCreated, map[string]any{"id": id, "message": "単価を保存しました。"})
	return nil
}

func (s *Server) handleDeleteLaborRate(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	return s.trashDelete(w, r, trash.KindLaborRate, id)
}

// ---------------------------------------------------------------------------
// 作業の記録（勤怠の時間を案件へ割り当てる）
//
// 見られる記録は、本人の分と、作業の記録の権限の範囲の社員の分のうち、案件を見る権限の範囲の案件のもの（workLogWhere）。
// 一覧・日ごと・みんなの合計・出力・検索・ごみ箱で同じ条件を使う。
// ---------------------------------------------------------------------------

func (s *Server) handleWorkLogDay(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	emp, _, err := s.targetEmployeeID(r, rbac.PermWorkLog)
	if err != nil {
		return err
	}
	date := dateParam(r, "date")
	if date == "" {
		date = todayDate()
	}
	where, args, err := s.workLogWhere(ctx)
	if err != nil {
		return err
	}
	day, err := s.cost.DayWith(ctx, emp, date, where, args)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, day)
	return nil
}

// handleWorkLogTeam は、作業時間の記録を見てよい範囲の社員と、期間の日ごとの記録の合計を返す
// （管理する人が「だれの記録」を選ぶ・週の合計を見るため。範囲が本人だけの人には本人だけを返す）。
func (s *Server) handleWorkLogTeam(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	vis, err := s.visibilityFor(ctx, rbac.PermWorkLog)
	if err != nil {
		return err
	}
	from, to := dateParam(r, "from"), dateParam(r, "to")
	if from == "" || to == "" || to < from {
		return httpx.BadRequest("期間の指定が正しくありません。", "開始日と終了日を選び直してください。")
	}
	if opsShiftDate(from, 62) < to {
		return httpx.BadRequest("期間が長すぎます。", "62 日以内で選んでください。")
	}
	scope, args := vis.DepartmentFilter("e.department_id", "e.id")
	where, wargs, err := s.workLogWhere(ctx)
	if err != nil {
		return err
	}
	rows, err := s.cost.Team(ctx, scope, args, where, wargs, from, to)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"items": rows, "from": from, "to": to, "self_employee_id": principalFrom(ctx).EmployeeID,
	})
	return nil
}

// workLogFilter は作業時間の一覧の条件（本人か、権限の範囲の社員・期間）を読む（一覧と出力で同じ条件・同じ範囲を使う）。
func (s *Server) workLogFilter(r *http.Request) (cost.WorkLogFilter, error) {
	emp, _, err := s.targetEmployeeID(r, rbac.PermWorkLog)
	if err != nil {
		return cost.WorkLogFilter{}, err
	}
	// 並べ替えの指定（許可リストに無い項目は 422）。一覧と出力で同じ並び順にする
	spec, err := listSort(r, cost.WorkLogSort)
	if err != nil {
		return cost.WorkLogFilter{}, err
	}
	where, args, err := s.workLogWhere(r.Context())
	if err != nil {
		return cost.WorkLogFilter{}, err
	}
	return cost.WorkLogFilter{EmployeeID: emp, From: dateParam(r, "from"), To: dateParam(r, "to"), Sort: spec, Where: where, Args: args}, nil
}

func (s *Server) handleListWorkLogs(w http.ResponseWriter, r *http.Request) error {
	f, err := s.workLogFilter(r)
	if err != nil {
		return err
	}
	list, err := s.cost.WorkLogs(r.Context(), f)
	if err != nil {
		return err
	}
	total := 0
	for _, l := range list {
		total += l.Minutes
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": list, "total_minutes": total})
	return nil
}

type workLogReq struct {
	EmployeeID int64  `json:"employee_id"`
	WorkDate   string `json:"work_date"`
	ProjectID  int64  `json:"project_id"`
	TaskID     *int64 `json:"task_id"`
	Minutes    int    `json:"minutes"`
	Note       string `json:"note"`
	RequestKey string `json:"request_key"`
}

func (s *Server) handleCreateWorkLog(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	var req workLogReq
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	p := principalFrom(ctx)
	emp := req.EmployeeID
	if emp == 0 || (p.EmployeeID != nil && emp == *p.EmployeeID) {
		self, err := selfEmployeeID(p)
		if err != nil {
			return err
		}
		emp = self
	} else if err := s.employeeInScope(ctx, rbac.PermWorkLog, emp); err != nil {
		return err
	}
	// 記録できるのは、見られる案件（案件を見る権限の範囲。選ぶ欄と同じ）だけ。ID を直接指定されても、ほかの部署の案件には記録しない
	projects, err := s.projectRefFilter(ctx)
	if err != nil {
		return err
	}
	id, err := s.cost.AddWorkLog(ctx, cost.WorkLogInput{EmployeeID: emp, WorkDate: req.WorkDate, ProjectID: req.ProjectID,
		TaskID: req.TaskID, Minutes: req.Minutes, Note: req.Note, RequestKey: req.RequestKey, Projects: projects}, bizActor(r))
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusCreated, map[string]any{"id": id, "message": "作業を記録しました。"})
	return nil
}

// handleDeleteWorkLog は作業の記録を取り消す（ごみ箱へ。本人の分と、権限の範囲の人の分。handlers_trash.go の deleterFor で確かめる）。
func (s *Server) handleDeleteWorkLog(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	return s.trashDelete(w, r, trash.KindWorkLog, id)
}
