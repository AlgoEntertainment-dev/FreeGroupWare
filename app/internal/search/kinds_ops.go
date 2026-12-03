package search

import (
	"context"
	"database/sql"
	"strconv"
	"strings"

	"gyomu/app/internal/cost"
	"gyomu/app/internal/deadline"
	"gyomu/app/internal/expense"
	"gyomu/app/internal/modules"
	"gyomu/app/internal/opsscope"
	"gyomu/app/internal/project"
	"gyomu/app/internal/rbac"
	"gyomu/app/internal/store"
)

// 案件・工程・作業の記録・直接費・在庫・経費・備品・車両・クレーム・期限。
//
// 見る権限は、それぞれの一覧・詳しい画面と同じ範囲（opsscope）: 案件は担当部署・自分の案件、工程・直接費は案件
// （それぞれ工程・原価を見る権限の範囲）、作業時間は本人の分と範囲の社員の見られる案件の分、在庫の記録は品目、備品の点検は備品、
// 運転の記録は車両と運転した人、クレームは担当者・受け付けた人の部署で決める。
// ほかの記録にひも付く案件の番号・名前（在庫の増減と引当・経費の明細・クレーム）は、見る人によって出し分けるため、索引に入れない。
func init() {
	Register(Kind{
		Name: "project", Label: "案件", Table: "project", Alias: "pj", Order: 400,
		Modules: []string{modules.Project}, Perms: []string{rbac.PermProjectRead}, SoftDelete: true,
		Visible:  func(env *Env) (Pred, error) { return env.opsPred(rbac.PermProjectRead, opsscope.Project, "pj") },
		Build:    buildProjects,
		Refs:     []Ref{{"customer", refIn("project", "customer_id")}, {"employee", refIn("project", "manager_employee_id")}},
		Statuses: options(project.StatusLabel, "planning", "active", "on_hold", "done", "cancelled"),
		Facets:   []string{facetDept, facetStaff, facetDate, facetStatus, facetCreator, facetNumber},
	})
	Register(Kind{
		Name: "process_task", Label: "作業工程", Table: "process_task", Alias: "pt", Order: 410,
		Modules: []string{modules.Process}, Perms: []string{rbac.PermTaskRead}, SoftDelete: true,
		AuthFrom: "JOIN project tp ON tp.id = pt.project_id",
		// 工程の一覧（案件の画面・作業工程表）と同じ: 削除されていない案件で、工程を見る権限の範囲に入る案件の工程
		Visible: func(env *Env) (Pred, error) {
			p, err := env.opsPred(rbac.PermTaskRead, opsscope.Project, "tp")
			if err != nil {
				return Pred{}, err
			}
			return Pred{Where: "tp.deleted_at IS NULL"}.and(p), nil
		},
		Build: buildTasks,
		// 案件を見られる人（案件を見る権限の範囲にその案件が入る人）は案件の画面へ、ほかは作業工程表へ
		Adjust: func(env *Env, d *Doc) {
			if !env.enabled[modules.Project] || !env.can(rbac.PermProjectRead) {
				return
			}
			a, err := env.ops(rbac.PermProjectRead)
			if err != nil {
				return
			}
			if ok, err := opsscope.CanSee(env.ctx, env.q, opsscope.Project, d.Ref, a); err == nil && ok {
				d.Link = linkf("/projects/%d", d.Ref)
			}
		},
		Refs:     []Ref{{"project", refIn("process_task", "project_id")}, {"employee", refIn("process_task", "assignee_employee_id")}},
		Statuses: options(mapLabel(taskLabels), "todo", "doing", "done"),
		Facets:   []string{facetStaff, facetDate, facetStatus, facetCreator},
	})
	Register(Kind{
		Name: "work_log", Label: "作業時間の記録", Table: "work_log", Alias: "wl", Order: 420,
		Modules: []string{modules.Cost}, Perms: []string{rbac.PermWorkLog}, SoftDelete: true,
		AuthFrom: "JOIN employee we ON we.id = wl.employee_id JOIN project wp ON wp.id = wl.project_id",
		// 作業時間の一覧と同じ（本人の分と、作業の記録の権限の範囲の社員の分のうち、案件を見る権限の範囲の案件のもの）
		Visible: func(env *Env) (Pred, error) {
			v, err := env.vis(rbac.PermWorkLog)
			if err != nil {
				return Pred{}, err
			}
			pa, err := env.projectRefs()
			if err != nil {
				return Pred{}, err
			}
			c, args := opsscope.WorkLogClause(v, pa, "wl", "we", "wp")
			return Pred{Where: c + " AND (wl.employee_id = ? OR we.deleted_at IS NULL)", Args: append(args, env.selfEmployee())}, nil
		},
		Build:  buildWorkLogs,
		Refs:   []Ref{{"project", refIn("work_log", "project_id")}, {"employee", refIn("work_log", "employee_id")}},
		Facets: []string{facetDept, facetStaff, facetDate, facetCreator},
	})
	Register(Kind{
		Name: "cost_entry", Label: "直接費", Table: "cost_entry", Alias: "ce", Order: 430,
		Modules: []string{modules.Cost}, Perms: []string{rbac.PermCostRead}, SoftDelete: true,
		AuthFrom: "JOIN project cp ON cp.id = ce.project_id",
		// 案件の原価の画面と同じ: 削除されていない案件で、原価を見る権限の範囲に入る案件の分
		Visible: func(env *Env) (Pred, error) {
			p, err := env.opsPred(rbac.PermCostRead, opsscope.Project, "cp")
			if err != nil {
				return Pred{}, err
			}
			return Pred{Where: "cp.deleted_at IS NULL"}.and(p), nil
		},
		Build:    buildCostEntries,
		Refs:     []Ref{{"project", refIn("cost_entry", "project_id")}},
		Statuses: options(cost.EntryCategoryLabel, "outsource", "material", "expense", "other"),
		Facets:   []string{facetDate, facetStatus, facetAmount, facetCreator},
	})
	Register(Kind{
		Name: "item", Label: "品目", Table: "item", Alias: "it", Order: 440,
		Modules: []string{modules.Inventory}, Perms: []string{rbac.PermItemRead}, SoftDelete: true,
		Visible: func(env *Env) (Pred, error) { return env.opsPred(rbac.PermItemRead, opsscope.Item, "it") },
		Build:   buildItems, Statuses: activeOptions, Facets: []string{facetStatus, facetCreator, facetNumber},
	})
	Register(Kind{
		Name: "stock_move", Label: "在庫の増減", Table: "stock_move", Alias: "sm", Order: 450, Version: 2,
		Modules: []string{modules.Inventory}, Perms: []string{rbac.PermItemRead},
		AuthFrom: "JOIN item smi ON smi.id = sm.item_id",
		Visible: func(env *Env) (Pred, error) {
			p, err := env.opsPred(rbac.PermItemRead, opsscope.Item, "smi")
			if err != nil {
				return Pred{}, err
			}
			return Pred{Where: "smi.deleted_at IS NULL"}.and(p), nil
		},
		Build:    buildMoves,
		Refs:     []Ref{{"item", refIn("stock_move", "item_id")}},
		Statuses: options(mapLabel(moveKindLabels), "receive", "issue", "use", "adjust", "cancel"),
		Facets:   []string{facetDate, facetStatus, facetAmount, facetCreator},
	})
	Register(Kind{
		Name: "stock_allocation", Label: "在庫の引当", Table: "stock_allocation", Alias: "al", Order: 460, Version: 2,
		Modules: []string{modules.Inventory}, Perms: []string{rbac.PermItemRead},
		AuthFrom: "JOIN item ali ON ali.id = al.item_id",
		Visible: func(env *Env) (Pred, error) {
			p, err := env.opsPred(rbac.PermItemRead, opsscope.Item, "ali")
			if err != nil {
				return Pred{}, err
			}
			return Pred{Where: "ali.deleted_at IS NULL"}.and(p), nil
		},
		Build:    buildAllocations,
		Refs:     []Ref{{"item", refIn("stock_allocation", "item_id")}},
		Statuses: options(mapLabel(allocationLabels), "active", "released", "done"),
		Facets:   []string{facetDate, facetStatus, facetCreator},
	})
	Register(Kind{
		Name: "stock_adjustment", Label: "棚卸の調整", Table: "stock_adjustment", Alias: "adj", Order: 470,
		Modules: []string{modules.Inventory}, Perms: []string{rbac.PermItemRead},
		AuthFrom: "JOIN item adi ON adi.id = adj.item_id",
		// 棚卸の調整の一覧と同じ（見られる品目の分。準備中は出さない）
		Visible: func(env *Env) (Pred, error) {
			p, err := env.opsPred(rbac.PermItemRead, opsscope.Item, "adi")
			if err != nil {
				return Pred{}, err
			}
			return Pred{Where: "adi.deleted_at IS NULL AND adj.status <> 'draft'"}.and(p), nil
		},
		Build:    buildAdjustments,
		Refs:     []Ref{{"item", refIn("stock_adjustment", "item_id")}},
		Statuses: options(mapLabel(adjustmentLabels), "pending", "applied", "returned", "rejected", "withdrawn"),
		Facets:   []string{facetDate, facetStatus, facetCreator},
	})
	Register(Kind{
		Name: "expense_claim", Label: "経費", Table: "expense_claim", Alias: "ex", Order: 480, Version: 2,
		Modules: []string{modules.Expense}, Perms: []string{rbac.PermExpenseRead}, SoftDelete: true,
		AuthFrom: "JOIN employee xe ON xe.id = ex.employee_id",
		// 経費の一覧と同じ（経費を見る権限の範囲の社員の分。ほかの人の下書きは出さない）
		Visible: func(env *Env) (Pred, error) {
			v, err := env.vis(rbac.PermExpenseRead)
			if err != nil {
				return Pred{}, err
			}
			w, args := v.DepartmentFilter("xe.department_id", "xe.id")
			return Pred{Where: w + " AND (ex.status <> 'draft' OR ex.employee_id = ?)", Args: append(args, env.selfEmployee())}, nil
		},
		Build:    buildExpenses,
		Refs:     []Ref{{"employee", refIn("expense_claim", "employee_id")}},
		Statuses: options(expense.StatusLabel, "draft", "pending", "approved", "returned", "rejected", "withdrawn", "paid"),
		Facets:   []string{facetDept, facetStaff, facetDate, facetStatus, facetAmount, facetCreator, facetAttach, facetNumber},
	})
	Register(Kind{
		Name: "equipment", Label: "備品", Table: "equipment", Alias: "eq", Order: 490,
		Modules: []string{modules.Equipment}, Perms: []string{rbac.PermEquipmentRead}, SoftDelete: true,
		Visible:  func(env *Env) (Pred, error) { return env.opsPred(rbac.PermEquipmentRead, opsscope.Equipment, "eq") },
		Build:    buildEquipment,
		Refs:     []Ref{{"employee", refIn("equipment", "manager_employee_id")}},
		Statuses: options(mapLabel(equipmentLabels), "available", "lent", "repair", "retired"),
		Facets:   []string{facetStaff, facetDate, facetStatus, facetCreator, facetNumber},
	})
	Register(Kind{
		Name: "equipment_inspection", Label: "備品の点検", Table: "equipment_inspection", Alias: "ei", Order: 500,
		Modules: []string{modules.Equipment}, Perms: []string{rbac.PermEquipmentRead},
		AuthFrom: "JOIN equipment eie ON eie.id = ei.equipment_id",
		// 備品の画面と同じ（削除されていない、見られる備品の点検）
		Visible: func(env *Env) (Pred, error) {
			p, err := env.opsPred(rbac.PermEquipmentRead, opsscope.Equipment, "eie")
			if err != nil {
				return Pred{}, err
			}
			return Pred{Where: "eie.deleted_at IS NULL"}.and(p), nil
		},
		Build:    buildInspections,
		Refs:     []Ref{{"equipment", refIn("equipment_inspection", "equipment_id")}},
		Statuses: options(mapLabel(inspectionLabels), "ok", "ng", "repair"),
		Facets:   []string{facetDate, facetStatus, facetCreator},
	})
	Register(Kind{
		Name: "vehicle", Label: "車両", Table: "vehicle", Alias: "vh", Order: 510,
		Modules: []string{modules.Vehicle}, Perms: []string{rbac.PermVehicleRead}, SoftDelete: true,
		// 車両を見る権限の範囲の車（全社共通。自分のみの範囲では運転・予約した車）。使わない車は、車両を管理する人だけ（一覧の all=1 と同じ）
		Visible: func(env *Env) (Pred, error) {
			p, err := env.opsPred(rbac.PermVehicleRead, opsscope.Vehicle, "vh")
			if err != nil {
				return Pred{}, err
			}
			if env.can(rbac.PermVehicleManage) {
				return p, nil
			}
			return Pred{Where: "vh.is_active = 1"}.and(p), nil
		},
		Build: buildVehicles, Statuses: activeOptions, Facets: []string{facetStatus},
	})
	Register(Kind{
		Name: "vehicle_log", Label: "運転の記録", Table: "vehicle_log", Alias: "vl", Order: 520, Version: 2,
		Modules: []string{modules.Vehicle}, Perms: []string{rbac.PermVehicleRead}, SoftDelete: true,
		AuthFrom: "JOIN vehicle vlv ON vlv.id = vl.vehicle_id",
		// 車の画面の運転の記録と同じ（削除されていない見られる車の、見られる記録。運転した人の部署・自分の記録）
		Visible: func(env *Env) (Pred, error) {
			vp, err := env.opsPred(rbac.PermVehicleRead, opsscope.Vehicle, "vlv")
			if err != nil {
				return Pred{}, err
			}
			lp, err := env.opsPred(rbac.PermVehicleRead, opsscope.VehicleLog, "vl")
			if err != nil {
				return Pred{}, err
			}
			return Pred{Where: "vlv.deleted_at IS NULL"}.and(vp).and(lp), nil
		},
		Build:  buildVehicleLogs,
		Refs:   []Ref{{"vehicle", refIn("vehicle_log", "vehicle_id")}, {"employee", refIn("vehicle_log", "employee_id")}},
		Facets: []string{facetStaff, facetDate, facetCreator},
	})
	Register(Kind{
		Name: "claim", Label: "クレーム", Table: "claim", Alias: "cl", Order: 530, Version: 2,
		Modules: []string{modules.Claim}, Perms: []string{rbac.PermClaimRead}, SoftDelete: true,
		Visible: func(env *Env) (Pred, error) { return env.opsPred(rbac.PermClaimRead, opsscope.Claim, "cl") },
		Build:   buildClaims,
		Refs: []Ref{{"customer", refIn("claim", "customer_id")},
			{"employee", `SELECT id FROM claim WHERE assignee_employee_id IN (SELECT value FROM json_each(?))
                UNION SELECT id FROM claim WHERE received_by_employee_id IN (SELECT value FROM json_each(?))`}},
		Statuses: options(mapLabel(claimLabels), "open", "in_progress", "resolved", "closed"),
		Facets:   []string{facetStaff, facetDate, facetStatus, facetCreator, facetNumber},
	})
	Register(Kind{
		Name: "deadline_item", Label: "期限", Table: "deadline_item", Alias: "dl", Order: 540,
		Modules: []string{modules.Deadline}, Perms: []string{rbac.PermDeadlineRead},
		// 期限の一覧と同じ（見られる連携元と、連携元ごとの範囲。server.deadlineVisibleFor）
		Visible: func(env *Env) (Pred, error) {
			f := env.svc.providers().DeadlineVisible
			if f == nil {
				return noRows(), nil
			}
			v, err := f(env.ctx, env.p)
			if err != nil {
				return Pred{}, err
			}
			sub, args := v.ItemsSQL()
			return Pred{Where: "dl.id IN (" + sub + ")", Args: args}, nil
		},
		Build:    buildDeadlines,
		Refs:     []Ref{{"employee", refIn("deadline_item", "assignee_employee_id")}},
		Statuses: options(mapLabel(deadlineLabels), "open", "snoozed", "done"),
		Facets:   []string{facetStaff, facetDate, facetStatus},
	})
}

var (
	taskLabels       = map[string]string{"todo": "未着手", "doing": "作業中", "done": "完了"}
	moveKindLabels   = map[string]string{"receive": "入庫", "issue": "出庫", "use": "案件で使用", "adjust": "棚卸の調整", "cancel": "取消"}
	allocationLabels = map[string]string{"active": "引当中", "released": "解除", "done": "使い終わり"}
	adjustmentLabels = map[string]string{
		"draft": "申請の準備中", "pending": "承認待ち", "applied": "反映済み", "returned": "差戻し", "rejected": "却下", "withdrawn": "取下げ",
	}
	equipmentLabels  = map[string]string{"available": "使える", "lent": "貸出中", "repair": "修理・点検中", "retired": "廃棄済み"}
	inspectionLabels = map[string]string{"ok": "問題なし", "ng": "不具合あり", "repair": "修理が必要"}
	claimLabels      = map[string]string{"open": "受付", "in_progress": "対応中", "resolved": "解決", "closed": "完了"}
	claimChannels    = map[string]string{"phone": "電話", "mail": "メール", "visit": "来訪・訪問", "web": "Web・問い合わせフォーム", "other": "その他"}
	claimSeverities  = map[string]string{"low": "軽微", "medium": "通常", "high": "重大"}
	deadlineLabels   = map[string]string{"open": "未対応", "snoozed": "延期中", "done": "完了"}
)

func buildProjects(ctx context.Context, q store.Queryer, sel Selector) ([]*Doc, error) {
	// 元の受注の番号・売上（受注の金額）は、受注を見られない人には見せないため、索引に入れない
	return selectDocs(ctx, q, `SELECT pj.id, pj.project_no, pj.name, COALESCE(c.name, ''), pj.manager_employee_id,
        COALESCE(m.last_name || ' ' || m.first_name, ''), pj.department_id, COALESCE(d.name, ''), pj.status, COALESCE(pj.start_on, ''),
        pj.note, pj.created_by, pj.created_at, pj.updated_at, pj.deleted_at IS NOT NULL
      FROM project pj
      LEFT JOIN customer c ON c.id = pj.customer_id
      LEFT JOIN employee m ON m.id = pj.manager_employee_id
      LEFT JOIN department d ON d.id = pj.department_id
      WHERE {SEL}`, "pj", sel, func(sc scanner) (*Doc, error) {
		d := &Doc{Kind: "project"}
		var no, name, cust, status, start, note, created string
		var mgr, dept, creator sql.NullInt64
		if err := sc.Scan(&d.ID, &no, &name, &cust, &mgr, &d.Staff, &dept, &d.Department, &status, &start, &note, &creator,
			&created, &d.UpdatedAt, &d.Deleted); err != nil {
			return nil, err
		}
		d.Number, d.Title, d.Counterparty = no, name, cust
		d.Date = start
		if d.Date == "" {
			d.Date = jstDate(created)
		}
		d.Status, d.StatusLabel = status, project.StatusLabel(status)
		d.StaffID, d.DeptID, d.CreatorID = nid(mgr), nid(dept), nid(creator)
		d.Link = linkf("/projects/%d", d.ID)
		d.add("案件番号", withDigits(no))
		d.add("案件名", name)
		d.add("お客様", cust)
		d.add("責任者", d.Staff)
		d.add("メモ", note)
		return d, nil
	})
}

func buildTasks(ctx context.Context, q store.Queryer, sel Selector) ([]*Doc, error) {
	return selectDocs(ctx, q, `SELECT pt.id, pt.name, pt.note, pt.project_id, p.project_no, p.name, pt.assignee_employee_id,
        COALESCE(e.last_name || ' ' || e.first_name, ''), pt.planned_start_on, pt.planned_end_on, pt.status, pt.created_by,
        pt.updated_at, pt.deleted_at IS NOT NULL
      FROM process_task pt
      JOIN project p ON p.id = pt.project_id
      LEFT JOIN employee e ON e.id = pt.assignee_employee_id
      WHERE {SEL}`, "pt", sel, func(sc scanner) (*Doc, error) {
		d := &Doc{Kind: "process_task"}
		var name, note, pno, pname, start, end, status string
		var assignee, creator sql.NullInt64
		if err := sc.Scan(&d.ID, &name, &note, &d.Ref, &pno, &pname, &assignee, &d.Staff, &start, &end, &status, &creator,
			&d.UpdatedAt, &d.Deleted); err != nil {
			return nil, err
		}
		d.Title, d.Counterparty, d.Date = name, strings.TrimSpace(pno+" "+pname), start
		d.Status, d.StatusLabel = status, mapLabel(taskLabels)(status)
		d.StaffID, d.CreatorID = nid(assignee), nid(creator)
		d.Link = "/process"
		d.add("工程", name)
		d.add("案件", withDigits(pno), pname)
		d.add("担当", d.Staff)
		d.add("予定", period(start, end))
		d.add("メモ", note)
		return d, nil
	})
}

func buildWorkLogs(ctx context.Context, q store.Queryer, sel Selector) ([]*Doc, error) {
	return selectDocs(ctx, q, `SELECT wl.id, wl.employee_id, e.last_name || ' ' || e.first_name, e.department_id, COALESCE(d.name, ''),
        wl.work_date, p.project_no, p.name, COALESCE(t.name, ''), wl.minutes, wl.note, wl.created_by, wl.created_at, wl.deleted_at IS NOT NULL
      FROM work_log wl
      JOIN employee e ON e.id = wl.employee_id
      LEFT JOIN department d ON d.id = e.department_id
      JOIN project p ON p.id = wl.project_id
      LEFT JOIN process_task t ON t.id = wl.task_id
      WHERE {SEL}`, "wl", sel, func(sc scanner) (*Doc, error) {
		d := &Doc{Kind: "work_log"}
		var emp int64
		var dept, creator sql.NullInt64
		var date, pno, pname, task, note string
		var minutes int
		if err := sc.Scan(&d.ID, &emp, &d.Staff, &dept, &d.Department, &date, &pno, &pname, &task, &minutes, &note, &creator,
			&d.UpdatedAt, &d.Deleted); err != nil {
			return nil, err
		}
		d.Title = strings.TrimSpace(pno+" "+pname) + " の作業（" + strconv.Itoa(minutes) + " 分）"
		d.Counterparty, d.Date = strings.TrimSpace(pno+" "+pname), date
		d.StaffID, d.DeptID, d.CreatorID = i64p(emp), nid(dept), nid(creator)
		d.Link = "/work-logs"
		d.add("案件", withDigits(pno), pname)
		d.add("工程", task)
		d.add("社員", d.Staff)
		d.add("メモ", note)
		return d, nil
	})
}

func buildCostEntries(ctx context.Context, q store.Queryer, sel Selector) ([]*Doc, error) {
	return selectDocs(ctx, q, `SELECT ce.id, p.project_no, p.name, ce.spent_on, ce.category, ce.description, ce.amount, ce.note,
        ce.created_by, ce.created_at, ce.deleted_at IS NOT NULL
      FROM cost_entry ce JOIN project p ON p.id = ce.project_id WHERE {SEL}`, "ce", sel, func(sc scanner) (*Doc, error) {
		d := &Doc{Kind: "cost_entry"}
		var pno, pname, date, category, desc, note string
		var amount int64
		var creator sql.NullInt64
		if err := sc.Scan(&d.ID, &pno, &pname, &date, &category, &desc, &amount, &note, &creator, &d.UpdatedAt, &d.Deleted); err != nil {
			return nil, err
		}
		d.Title, d.Counterparty, d.Date, d.Amount = desc, strings.TrimSpace(pno+" "+pname), date, i64p(amount)
		d.Status, d.StatusLabel, d.CreatorID = category, cost.EntryCategoryLabel(category), nid(creator)
		d.Link = "/cost"
		d.add("内容", desc)
		d.add("区分", cost.EntryCategoryLabel(category))
		d.add("案件", withDigits(pno), pname)
		d.add("メモ", note)
		d.add("金額", amountText(amount))
		return d, nil
	})
}

func buildItems(ctx context.Context, q store.Queryer, sel Selector) ([]*Doc, error) {
	return selectDocs(ctx, q, `SELECT it.id, it.code, it.name, it.location, it.note, it.is_active, it.created_by, it.updated_at,
        it.deleted_at IS NOT NULL FROM item it WHERE {SEL}`, "it", sel, func(sc scanner) (*Doc, error) {
		d := &Doc{Kind: "item"}
		var code, name, location, note string
		var active bool
		var creator sql.NullInt64
		if err := sc.Scan(&d.ID, &code, &name, &location, &note, &active, &creator, &d.UpdatedAt, &d.Deleted); err != nil {
			return nil, err
		}
		d.Number, d.Title, d.Counterparty, d.CreatorID = code, name, location, nid(creator)
		d.Status, d.StatusLabel = activeCode(active)
		d.Link = linkf("/inventory/items/%d", d.ID)
		d.add("品目コード", withDigits(code))
		d.add("品目名", name)
		d.add("置き場所", location)
		d.add("メモ", note)
		return d, nil
	})
}

func buildMoves(ctx context.Context, q store.Queryer, sel Selector) ([]*Doc, error) {
	// 使った案件の番号・名前は、案件を見られない人に見せないため入れない（一覧は、見てよい行だけに出す）
	return selectDocs(ctx, q, `SELECT sm.id, sm.item_id, i.code, i.name, sm.moved_on, sm.kind, sm.amount,
        sm.note, sm.created_by, sm.created_at
      FROM stock_move sm JOIN item i ON i.id = sm.item_id WHERE {SEL}`, "sm", sel,
		func(sc scanner) (*Doc, error) {
			d := &Doc{Kind: "stock_move"}
			var itemID, amount int64
			var code, name, date, kind, note string
			var creator sql.NullInt64
			if err := sc.Scan(&d.ID, &itemID, &code, &name, &date, &kind, &amount, &note, &creator, &d.UpdatedAt); err != nil {
				return nil, err
			}
			label := mapLabel(moveKindLabels)(kind)
			d.Title, d.Counterparty, d.Date = name+" の"+label, strings.TrimSpace(code+" "+name), date
			d.Status, d.StatusLabel, d.CreatorID = kind, label, nid(creator)
			if amount != 0 {
				d.Amount = i64p(amount)
			}
			d.Link = linkf("/inventory/items/%d", itemID)
			d.add("品目", withDigits(code), name)
			d.add("区分", label)
			d.add("メモ", note)
			if amount != 0 {
				d.add("金額", amountText(amount))
			}
			return d, nil
		})
}

func buildAllocations(ctx context.Context, q store.Queryer, sel Selector) ([]*Doc, error) {
	// 引当先の受注の番号・案件の番号と名前は、それを見られない人に見せないため入れない（明細の品名は、製造に要る情報として一覧と同じく入れる）
	return selectDocs(ctx, q, `SELECT al.id, al.item_id, i.code, i.name, COALESCE(ol.item_name, ''),
        al.status, al.note, al.created_by, al.created_at, al.updated_at
      FROM stock_allocation al JOIN item i ON i.id = al.item_id
      LEFT JOIN order_line ol ON ol.id = al.order_line_id WHERE {SEL}`, "al", sel,
		func(sc scanner) (*Doc, error) {
			d := &Doc{Kind: "stock_allocation"}
			var itemID int64
			var code, name, lineName, status, note, created string
			var creator sql.NullInt64
			if err := sc.Scan(&d.ID, &itemID, &code, &name, &lineName, &status, &note, &creator, &created, &d.UpdatedAt); err != nil {
				return nil, err
			}
			d.Title, d.Counterparty, d.Date = name+" の引当", strings.TrimSpace(lineName), jstDate(created)
			d.Status, d.StatusLabel, d.CreatorID = status, mapLabel(allocationLabels)(status), nid(creator)
			d.Link = linkf("/inventory/items/%d", itemID)
			d.add("品目", withDigits(code), name)
			d.add("引当先の品名", lineName)
			d.add("メモ", note)
			return d, nil
		})
}

func buildAdjustments(ctx context.Context, q store.Queryer, sel Selector) ([]*Doc, error) {
	return selectDocs(ctx, q, `SELECT adj.id, i.code, i.name, adj.counted_on, adj.reason, adj.status, adj.requested_by,
        COALESCE(adj.decided_at, adj.created_at)
      FROM stock_adjustment adj JOIN item i ON i.id = adj.item_id WHERE {SEL}`, "adj", sel, func(sc scanner) (*Doc, error) {
		d := &Doc{Kind: "stock_adjustment"}
		var code, name, date, reason, status string
		var by int64
		if err := sc.Scan(&d.ID, &code, &name, &date, &reason, &status, &by, &d.UpdatedAt); err != nil {
			return nil, err
		}
		d.Title, d.Date = name+" の棚卸の調整", date
		d.Status, d.StatusLabel, d.CreatorID = status, mapLabel(adjustmentLabels)(status), i64p(by)
		d.Link = "/inventory/adjustments"
		d.add("品目", withDigits(code), name)
		d.add("理由", reason)
		return d, nil
	})
}

func buildExpenses(ctx context.Context, q store.Queryer, sel Selector) ([]*Doc, error) {
	docs, err := selectDocs(ctx, q, `SELECT ex.id, ex.claim_no, ex.title, ex.status, ex.total, ex.note, ex.employee_id,
        e.last_name || ' ' || e.first_name, e.department_id, COALESCE(d.name, ''), COALESCE(ex.submitted_at, ex.created_at),
        ex.created_by, ex.updated_at, ex.deleted_at IS NOT NULL
      FROM expense_claim ex JOIN employee e ON e.id = ex.employee_id LEFT JOIN department d ON d.id = e.department_id
      WHERE {SEL}`, "ex", sel, func(sc scanner) (*Doc, error) {
		d := &Doc{Kind: "expense_claim"}
		var no, title, status, note, submitted string
		var total, emp int64
		var dept, creator sql.NullInt64
		if err := sc.Scan(&d.ID, &no, &title, &status, &total, &note, &emp, &d.Staff, &dept, &d.Department, &submitted, &creator,
			&d.UpdatedAt, &d.Deleted); err != nil {
			return nil, err
		}
		d.Number, d.Title, d.Date, d.Amount = no, title, jstDate(submitted), i64p(total)
		d.Status, d.StatusLabel = status, expense.StatusLabel(status)
		d.StaffID, d.DeptID, d.CreatorID = i64p(emp), nid(dept), nid(creator)
		d.Link = linkf("/expenses/%d", d.ID)
		d.add("経費番号", withDigits(no))
		d.add("件名", title)
		d.add("申請した人", d.Staff)
		d.add("メモ", note)
		d.add("金額", amountText(total))
		return d, nil
	})
	if err != nil || len(docs) == 0 {
		return docs, err
	}
	// 明細の案件の番号・名前は、案件を見られない人に見せないため入れない（詳しい画面は、見てよい行だけに出す）
	lines, err := children(ctx, q, `SELECT l.claim_id, l.description, l.note, l.category
        FROM expense_line l
        WHERE l.claim_id IN (SELECT value FROM json_each(?)) ORDER BY l.claim_id, l.line_no`, docIDs(docs), 3)
	if err != nil {
		return nil, err
	}
	for _, d := range docs {
		d.add("明細", joinRows(lines[d.ID], func(r []string) []string {
			r[2] = expense.CategoryLabel(r[2])
			return r
		}))
	}
	return docs, markAttachments(ctx, q, "expense_claim", docs)
}

func buildEquipment(ctx context.Context, q store.Queryer, sel Selector) ([]*Doc, error) {
	return selectDocs(ctx, q, `SELECT eq.id, eq.code, eq.name, eq.category, eq.location, eq.status, eq.manager_employee_id,
        COALESCE(m.last_name || ' ' || m.first_name, ''), COALESCE(eq.purchased_on, ''), eq.note, eq.created_by, eq.updated_at,
        eq.deleted_at IS NOT NULL
      FROM equipment eq LEFT JOIN employee m ON m.id = eq.manager_employee_id WHERE {SEL}`, "eq", sel, func(sc scanner) (*Doc, error) {
		d := &Doc{Kind: "equipment"}
		var code, name, category, location, status, purchased, note string
		var mgr, creator sql.NullInt64
		if err := sc.Scan(&d.ID, &code, &name, &category, &location, &status, &mgr, &d.Staff, &purchased, &note, &creator,
			&d.UpdatedAt, &d.Deleted); err != nil {
			return nil, err
		}
		d.Number, d.Title, d.Counterparty, d.Date = code, name, location, purchased
		d.Status, d.StatusLabel = status, mapLabel(equipmentLabels)(status)
		d.StaffID, d.CreatorID = nid(mgr), nid(creator)
		d.Link = linkf("/equipment/%d", d.ID)
		d.add("備品コード", withDigits(code))
		d.add("名前", name)
		d.add("分類", category)
		d.add("置き場所", location)
		d.add("管理する人", d.Staff)
		d.add("メモ", note)
		return d, nil
	})
}

func buildInspections(ctx context.Context, q store.Queryer, sel Selector) ([]*Doc, error) {
	return selectDocs(ctx, q, `SELECT ei.id, ei.equipment_id, eq.code, eq.name, ei.inspected_on, ei.result, ei.note, ei.created_by, ei.created_at
      FROM equipment_inspection ei JOIN equipment eq ON eq.id = ei.equipment_id WHERE {SEL}`, "ei", sel, func(sc scanner) (*Doc, error) {
		d := &Doc{Kind: "equipment_inspection"}
		var eqID int64
		var code, name, date, result, note string
		var creator sql.NullInt64
		if err := sc.Scan(&d.ID, &eqID, &code, &name, &date, &result, &note, &creator, &d.UpdatedAt); err != nil {
			return nil, err
		}
		d.Title, d.Counterparty, d.Date = name+" の点検", strings.TrimSpace(code+" "+name), date
		d.Status, d.StatusLabel, d.CreatorID = result, mapLabel(inspectionLabels)(result), nid(creator)
		d.Link = linkf("/equipment/%d", eqID)
		d.add("備品", withDigits(code), name)
		d.add("結果", mapLabel(inspectionLabels)(result))
		d.add("メモ", note)
		return d, nil
	})
}

func buildVehicles(ctx context.Context, q store.Queryer, sel Selector) ([]*Doc, error) {
	return selectDocs(ctx, q, `SELECT vh.id, vh.name, vh.plate_no, vh.note, vh.is_active, vh.updated_at, vh.deleted_at IS NOT NULL
        FROM vehicle vh WHERE {SEL}`, "vh", sel, func(sc scanner) (*Doc, error) {
		d := &Doc{Kind: "vehicle"}
		var name, plate, note string
		var active bool
		if err := sc.Scan(&d.ID, &name, &plate, &note, &active, &d.UpdatedAt, &d.Deleted); err != nil {
			return nil, err
		}
		d.Number, d.Title = plate, name
		d.Status, d.StatusLabel = activeCode(active)
		d.Link = linkf("/vehicles/%d", d.ID)
		d.add("名前", name)
		d.add("ナンバー", withDigits(plate))
		d.add("メモ", note)
		return d, nil
	})
}

func buildVehicleLogs(ctx context.Context, q store.Queryer, sel Selector) ([]*Doc, error) {
	// ごみ箱に入れた運転の記録は、ほかの削除できる種類と同じく「削除済み」として入れる（車の画面の一覧には出さない）
	return selectDocs(ctx, q, `SELECT vl.id, vl.vehicle_id, v.name, vl.employee_id, COALESCE(e.last_name || ' ' || e.first_name, ''),
        vl.driven_on, vl.purpose, vl.note, vl.created_by, vl.created_at, vl.deleted_at IS NOT NULL
      FROM vehicle_log vl JOIN vehicle v ON v.id = vl.vehicle_id LEFT JOIN employee e ON e.id = vl.employee_id WHERE {SEL}`, "vl", sel,
		func(sc scanner) (*Doc, error) {
			d := &Doc{Kind: "vehicle_log"}
			var vid int64
			var vname, date, purpose, note string
			var emp, creator sql.NullInt64
			if err := sc.Scan(&d.ID, &vid, &vname, &emp, &d.Staff, &date, &purpose, &note, &creator, &d.UpdatedAt, &d.Deleted); err != nil {
				return nil, err
			}
			d.Title, d.Counterparty, d.Date = vname+" の運転の記録", vname, date
			d.StaffID, d.CreatorID = nid(emp), nid(creator)
			d.Link = linkf("/vehicles/%d", vid)
			d.add("車両", vname)
			d.add("運転した人", d.Staff)
			d.add("目的", purpose)
			d.add("メモ", note)
			return d, nil
		})
}

func buildClaims(ctx context.Context, q store.Queryer, sel Selector) ([]*Doc, error) {
	// ひも付けた受注・案件の番号は、それを見られない人に見せないため入れない（一覧は、見てよい行だけに出す）
	docs, err := selectDocs(ctx, q, `SELECT cl.id, cl.claim_no, cl.title, cl.detail, cl.cause, cl.countermeasure, cl.customer_name,
        COALESCE(cu.name, ''), cl.received_on, cl.channel, cl.severity, cl.status, cl.assignee_employee_id,
        COALESCE(a.last_name || ' ' || a.first_name, ''), COALESCE(rb.last_name || ' ' || rb.first_name, ''),
        cl.created_by, cl.updated_at, cl.deleted_at IS NOT NULL
      FROM claim cl
      LEFT JOIN customer cu ON cu.id = cl.customer_id
      LEFT JOIN employee a ON a.id = cl.assignee_employee_id
      LEFT JOIN employee rb ON rb.id = cl.received_by_employee_id
      WHERE {SEL}`, "cl", sel, func(sc scanner) (*Doc, error) {
		d := &Doc{Kind: "claim"}
		var no, title, detail, cause, measure, custName, cust, date, channel, severity, status, receivedBy string
		var assignee, creator sql.NullInt64
		if err := sc.Scan(&d.ID, &no, &title, &detail, &cause, &measure, &custName, &cust, &date, &channel, &severity, &status,
			&assignee, &d.Staff, &receivedBy, &creator, &d.UpdatedAt, &d.Deleted); err != nil {
			return nil, err
		}
		counter := cust
		if counter == "" {
			counter = custName
		}
		d.Number, d.Title, d.Counterparty, d.Date = no, title, counter, date
		d.Status, d.StatusLabel = status, mapLabel(claimLabels)(status)
		d.StaffID, d.CreatorID = nid(assignee), nid(creator)
		d.Link = linkf("/claims/%d", d.ID)
		d.add("クレーム番号", withDigits(no))
		d.add("件名", title)
		d.add("内容", detail)
		d.add("お客様", custName, cust)
		d.add("原因", cause)
		d.add("対策", measure)
		d.add("担当", d.Staff, receivedBy)
		d.add("受付の方法・重さ", mapLabel(claimChannels)(channel), mapLabel(claimSeverities)(severity))
		return d, nil
	})
	if err != nil || len(docs) == 0 {
		return docs, err
	}
	acts, err := children(ctx, q, `SELECT claim_id, note FROM claim_action WHERE claim_id IN (SELECT value FROM json_each(?))
        ORDER BY claim_id, acted_on, id`, docIDs(docs), 1)
	if err != nil {
		return nil, err
	}
	for _, d := range docs {
		d.add("対応の経過", joinRows(acts[d.ID], nil))
	}
	return docs, nil
}

func buildDeadlines(ctx context.Context, q store.Queryer, sel Selector) ([]*Doc, error) {
	return selectDocs(ctx, q, `SELECT dl.id, dl.source, dl.title, dl.link_path, dl.due_on, dl.status, dl.assignee_employee_id,
        COALESCE(e.last_name || ' ' || e.first_name, ''), COALESCE(dl.completed_at, dl.created_at)
      FROM deadline_item dl LEFT JOIN employee e ON e.id = dl.assignee_employee_id WHERE {SEL}`, "dl", sel, func(sc scanner) (*Doc, error) {
		d := &Doc{Kind: "deadline_item"}
		var source, title, link, due, status string
		var assignee sql.NullInt64
		if err := sc.Scan(&d.ID, &source, &title, &link, &due, &status, &assignee, &d.Staff, &d.UpdatedAt); err != nil {
			return nil, err
		}
		label := source
		if src, ok := deadline.Lookup(source); ok {
			label = src.Label
		}
		d.Title, d.Counterparty, d.Date = title, label, due
		d.Status, d.StatusLabel, d.StaffID = status, mapLabel(deadlineLabels)(status), nid(assignee)
		d.Link = safeLink(link, "/deadlines")
		d.add("件名", title)
		d.add("種類", label)
		d.add("担当", d.Staff)
		return d, nil
	})
}
