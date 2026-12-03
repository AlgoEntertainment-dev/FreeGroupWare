package server_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"gyomu/app/internal/rbac"
)

// ---------------------------------------------------------------------------
// ものづくり・管理の記録の書き込みの道と、会社全体のデータの画面（R-25）
//
// 総当たりの世界（ops_scope_matrix_http_test.go）を使い、一般社員の役割の範囲を「自部署」にして、営業部の佐藤さんが
//   - 見られない記録（製造部の案件・工程・原価・作業時間・クレーム・備品・貸出・期限）への変更・削除・操作は、無い記録と同じ応答（404）
//   - 見られない案件・品目を、作業時間・在庫の増減と引当・クレーム・経費の入力で指定しても、無い記録と同じ誤り
//   - 見られるが操作の権限の範囲の外は 403
//   - 案件の担当部署・受注から作る案件の担当部署は、操作の権限の範囲の部署か全社共通だけ
//   - 見られない案件のひも付けは、見られない人が保存しても外れない
// ことと、会社全体のデータの画面（バックアップ・操作履歴）は範囲が「全社」の人だけが使えることを確かめる。
// ---------------------------------------------------------------------------

// opsWritePerms は、書き込みの試験で一般社員の役割に付ける操作の権限。
var opsWritePerms = []string{
	rbac.PermProjectCreate, rbac.PermProjectUpdate, rbac.PermProjectDelete, rbac.PermTaskUpdate, rbac.PermCostEntry,
	rbac.PermStockMove, rbac.PermItemManage, rbac.PermClaimCreate, rbac.PermClaimUpdate, rbac.PermClaimDelete,
	rbac.PermEquipmentManage, rbac.PermEquipmentLoan, rbac.PermVehicleUse, rbac.PermVehicleManage,
}

// grant は、役割 role の権限 perms の範囲を scope にする（無い権限は足す）。
func (m *opsMatrix) grant(role, scope string, perms ...string) {
	for _, perm := range perms {
		m.exec(`DELETE FROM role_permission WHERE permission = ? AND role_id = (SELECT id FROM role WHERE code = ?)`, perm, role)
		m.exec(`INSERT INTO role_permission (role_id, permission, scope) SELECT id, ?, ? FROM role WHERE code = ?`, perm, scope, role)
	}
}

// sameAsMissing は、見られない記録への操作が、無い記録への同じ操作と同じ応答（状態・誤りの本文）で、404 であることを確かめる。
func sameAsMissing(t *testing.T, c *client, method, invisible, missing string, body any) {
	t.Helper()
	a, b := c.do(method, invisible, body), c.do(method, missing, body)
	if a.status != http.StatusNotFound || a.status != b.status || string(a.body) != string(b.body) {
		t.Errorf("%s %s が %d %s（無い記録の %s は %d %s）", method, invisible, a.status, a.body, missing, b.status, b.body)
	}
}

// sameRefError は、入力で見られない記録を指定したときの誤りが、無い記録を指定したときと同じ応答であることを確かめる。
// ok は、見られる記録を指定した同じ入力で、成功すること（入力の形が正しく、誤りが範囲から来ていること）を確かめる。
func sameRefError(t *testing.T, c *client, method, path string, invisible, missing, ok map[string]any) {
	t.Helper()
	a, b := c.do(method, path, invisible), c.do(method, path, missing)
	if a.status < 400 || a.status == http.StatusForbidden || a.status != b.status || string(a.body) != string(b.body) {
		t.Errorf("%s %s: 見られない記録の指定が %d %s（無い記録は %d %s）", method, path, a.status, a.body, b.status, b.body)
	}
	if res := c.do(method, path, ok); res.status != http.StatusCreated && res.status != http.StatusOK {
		t.Errorf("%s %s: 見られる記録の指定が %d %s", method, path, res.status, res.body)
	}
}

func opsErrorFields(t *testing.T, res response) map[string]string {
	t.Helper()
	var env struct {
		Error struct {
			Code   string            `json:"code"`
			Fields map[string]string `json:"fields"`
		} `json:"error"`
	}
	_ = json.Unmarshal(res.body, &env)
	out := map[string]string{"_code": env.Error.Code}
	for k, v := range env.Error.Fields {
		out[k] = v
	}
	return out
}

func TestOpsScopeWritePaths(t *testing.T) {
	m := newOpsMatrix(t)
	sato := m.byLogin["r-sato"]
	tanaka := m.byLogin["r-tanaka"]
	c := sato.c
	id := func(key string) int64 { return m.byKey[key].id }
	var eM, iM, pM int64 = id("E_M"), id("I_M"), id("P_M")
	// 製造部の人の貸出（開いている）・製造部の品目の引当・お客様と受注（製造部の受注と営業部の受注）
	loanM := m.exec(`INSERT INTO equipment_loan (equipment_id, employee_id, lent_on, purpose, created_at) VALUES (?, ?, '2026-08-10', '試験', ?)`,
		eM, tanaka.emp, m.now)
	allocM := m.exec(`INSERT INTO stock_allocation (item_id, project_id, quantity_milli, status, note, created_at, updated_at)
        VALUES (?, ?, 1000, 'active', '試験', ?, ?)`, iM, pM, m.now, m.now)
	cust := m.exec(`INSERT INTO customer (code, name, name_kana, note, created_at, created_by, updated_at)
        VALUES ('RC01', '範囲商事', 'ハンイショウジ', '', ?, ?, ?)`, m.now, m.admin, m.now)
	order := func(no string, staff, dept int64) int64 {
		return m.exec(`INSERT INTO sales_order (order_no, customer_id, subject, ordered_on, status, staff_employee_id, department_id, total,
            created_at, created_by, updated_at) VALUES (?, ?, '受注から作る案件', '2026-09-01', 'open', ?, ?, 50000, ?, ?, ?)`,
			no, cust, staff, dept, m.now, m.admin, m.now)
	}
	orderM, orderS := order("O-8001", tanaka.emp, m.dM), order("O-8002", sato.emp, m.dS)

	// 一般社員: 見る権限と操作の権限をどれも「自部署」に（経費の申請は本人・受注は全社）
	m.setScope("employee", "department")
	m.grant("employee", "department", opsWritePerms...)
	m.grant("employee", "self", rbac.PermExpenseCreate)
	m.grant("employee", "all", rbac.PermOrderRead)

	// --- A. 見られない記録への変更・削除・操作は、無い記録と同じ 404 ---
	p := func(format string, args ...any) string { return fmt.Sprintf(format, args...) }
	project := map[string]any{"name": "変更", "status": "active", "version": 1}
	task := map[string]any{"name": "工程", "planned_start_on": "2026-09-10", "planned_end_on": "2026-09-11"}
	sameAsMissing(t, c, "PUT", p("/api/projects/%d", pM), "/api/projects/999999", project)
	sameAsMissing(t, c, "DELETE", p("/api/projects/%d", pM), "/api/projects/999999", nil)
	sameAsMissing(t, c, "POST", p("/api/projects/%d/tasks", pM), "/api/projects/999999/tasks", task)
	sameAsMissing(t, c, "PUT", p("/api/projects/%d/tasks/%d", pM, id("T_M")), "/api/projects/999999/tasks/999999", task)
	sameAsMissing(t, c, "DELETE", p("/api/projects/%d/tasks/%d", pM, id("T_M")), p("/api/projects/%d/tasks/999999", pM), nil)
	sameAsMissing(t, c, "POST", p("/api/projects/%d/cost-entries", pM), "/api/projects/999999/cost-entries",
		map[string]any{"spent_on": "2026-09-05", "category": "outsource", "description": "外注", "amount": 1000})
	sameAsMissing(t, c, "DELETE", p("/api/projects/%d/cost-entries/%d", pM, id("C_M")), p("/api/projects/%d/cost-entries/999999", pM), nil)
	sameAsMissing(t, c, "DELETE", p("/api/work-logs/%d", id("W_M")), "/api/work-logs/999999", nil)
	claimBody := map[string]any{"received_on": "2026-09-02", "title": "変更", "channel": "phone", "severity": "medium", "status": "open", "version": 1}
	sameAsMissing(t, c, "PUT", p("/api/claims/%d", id("CL_M")), "/api/claims/999999", claimBody)
	sameAsMissing(t, c, "POST", p("/api/claims/%d/actions", id("CL_M")), "/api/claims/999999/actions",
		map[string]any{"acted_on": "2026-09-05", "kind": "call", "note": "試験"})
	sameAsMissing(t, c, "DELETE", p("/api/claims/%d", id("CL_M")), "/api/claims/999999", nil)
	sameAsMissing(t, c, "PUT", p("/api/equipment/%d", eM), "/api/equipment/999999",
		map[string]any{"code": "RB02", "name": "変更", "status": "available", "version": 1})
	sameAsMissing(t, c, "DELETE", p("/api/equipment/%d", eM), "/api/equipment/999999", nil)
	sameAsMissing(t, c, "POST", p("/api/equipment/%d/lend", eM), "/api/equipment/999999/lend",
		map[string]any{"lent_on": "2026-09-06", "purpose": "試験"})
	sameAsMissing(t, c, "POST", p("/api/equipment/%d/inspections", eM), "/api/equipment/999999/inspections",
		map[string]any{"inspected_on": "2026-09-06", "result": "ok"})
	sameAsMissing(t, c, "POST", p("/api/equipment-loans/%d/return", loanM), "/api/equipment-loans/999999/return",
		map[string]any{"returned_on": "2026-09-06"})
	sameAsMissing(t, c, "DELETE", p("/api/vehicles/%d/logs/%d", id("V_2"), id("VL_M")), p("/api/vehicles/%d/logs/999999", id("V_2")), nil)
	sameAsMissing(t, c, "POST", p("/api/deadlines/%d/done", id("D_M")), "/api/deadlines/999999/done", map[string]any{})

	// --- B. 入力で見られない案件を指定しても、無い案件と同じ誤り（見られる案件なら記録できる） ---
	pS := id("P_S")
	work := func(project int64) map[string]any {
		return map[string]any{"work_date": "2026-09-06", "project_id": project, "minutes": 30}
	}
	sameRefError(t, c, "POST", "/api/work-logs", work(pM), work(999999), work(pS))
	use := func(project int64) map[string]any {
		return map[string]any{"item_id": id("I_S"), "moved_on": "2026-09-06", "kind": "use", "quantity_milli": 1000, "project_id": project}
	}
	sameRefError(t, c, "POST", "/api/stock/moves", use(pM), use(999999), use(pS))
	alloc := func(project int64) map[string]any {
		return map[string]any{"item_id": id("I_S"), "project_id": project, "quantity_milli": 1000}
	}
	sameRefError(t, c, "POST", "/api/stock/allocations", alloc(pM), alloc(999999), alloc(pS))
	newClaim := func(project int64) map[string]any {
		return map[string]any{"received_on": "2026-09-06", "title": "新しいクレーム", "channel": "phone", "severity": "medium",
			"status": "open", "project_id": project}
	}
	sameRefError(t, c, "POST", "/api/claims", newClaim(pM), newClaim(999999), newClaim(pS))
	newExpense := func(project int64) map[string]any {
		return map[string]any{"title": "交通費", "lines": []map[string]any{{"spent_on": "2026-09-06", "category": "transport",
			"description": "電車", "amount": 500, "tax_rate": 10, "project_id": project}}}
	}
	sameRefError(t, c, "POST", "/api/expenses", newExpense(pM), newExpense(999999), newExpense(pS))

	// --- C. 案件の担当部署は、操作の権限の範囲の部署か全社共通だけ（受注から作るときは、受注の担当部署で決まる） ---
	newProject := func(dept any) map[string]any {
		return map[string]any{"name": "新しい案件", "status": "planning", "department_id": dept}
	}
	res := c.do("POST", "/api/projects", newProject(m.dM))
	if f := opsErrorFields(t, res); res.status != http.StatusUnprocessableEntity || f["department_id"] == "" {
		t.Errorf("範囲の外の部署を担当部署にした案件の登録が %d %s", res.status, res.body)
	}
	mustStatus(t, c.do("POST", "/api/projects", newProject(m.dS)), http.StatusCreated, "自部署の案件の登録")
	mustStatus(t, c.do("POST", "/api/projects", newProject(nil)), http.StatusCreated, "全社共通の案件の登録")
	res = c.do("PUT", p("/api/projects/%d", pS), map[string]any{"name": "範囲試験〔P_S〕", "status": "active", "department_id": m.dM, "version": 1})
	if f := opsErrorFields(t, res); res.status != http.StatusUnprocessableEntity || f["department_id"] == "" {
		t.Errorf("担当部署を範囲の外の部署へ変える変更が %d %s", res.status, res.body)
	}
	res = c.do("POST", "/api/projects", map[string]any{"order_id": orderM})
	if f := opsErrorFields(t, res); res.status != http.StatusConflict || f["_code"] != "out_of_scope" {
		t.Errorf("製造部の受注から案件を作ると %d %s（out_of_scope のはず）", res.status, res.body)
	}
	mustStatus(t, c.do("POST", "/api/projects", map[string]any{"order_id": orderS}), http.StatusCreated, "営業部の受注から案件を作る")

	// --- D. 見られない案件のひも付けは、見られない人が保存しても外れない ---
	clS := id("CL_S")
	m.exec(`UPDATE claim SET project_id = ? WHERE id = ?`, pM, clS)
	var detail struct {
		Claim struct {
			ProjectID     *int64 `json:"project_id"`
			ProjectHidden bool   `json:"project_hidden"`
		} `json:"claim"`
	}
	if st, _ := m.get(c, p("/api/claims/%d", clS), &detail); st != http.StatusOK || detail.Claim.ProjectID != nil || !detail.Claim.ProjectHidden {
		t.Errorf("見られない案件にひも付いたクレームの詳しい画面: %d %+v", st, detail.Claim)
	}
	var ver int
	if err := m.db.Read().QueryRow(`SELECT version FROM claim WHERE id = ?`, clS).Scan(&ver); err != nil {
		t.Fatal(err)
	}
	mustStatus(t, c.do("PUT", p("/api/claims/%d", clS), map[string]any{"received_on": "2026-09-02", "title": "範囲試験〔CL_S〕", "channel": "phone",
		"severity": "medium", "status": "open", "assignee_employee_id": sato.emp, "version": ver}), http.StatusOK, "見られない案件にひも付いたクレームの保存")
	var kept int64
	if err := m.db.Read().QueryRow(`SELECT COALESCE(project_id, 0) FROM claim WHERE id = ?`, clS).Scan(&kept); err != nil || kept != pM {
		t.Errorf("クレームの保存で、見られない案件のひも付けが外れました（%d・%v）", kept, err)
	}
	// 経費: 本人の経費の明細の案件は、あとで見られなくなってもそのまま保存できる（ほかの見られない案件へは変えられない）
	m.grant("employee", "all", rbac.PermProjectRead)
	res = c.do("POST", "/api/expenses", newExpense(pM))
	mustStatus(t, res, http.StatusCreated, "製造部の案件を明細に入れた経費")
	var created struct {
		ID int64 `json:"id"`
	}
	res.decode(t, &created)
	m.grant("employee", "department", rbac.PermProjectRead)
	if err := m.db.Read().QueryRow(`SELECT version FROM expense_claim WHERE id = ?`, created.ID).Scan(&ver); err != nil {
		t.Fatal(err)
	}
	edit := func(project int64) map[string]any {
		body := newExpense(project)
		body["version"] = ver
		return body
	}
	mustStatus(t, c.do("PUT", p("/api/expenses/%d", created.ID), edit(pM)), http.StatusOK, "明細の案件をそのままにした経費の保存")
	if err := m.db.Read().QueryRow(`SELECT version FROM expense_claim WHERE id = ?`, created.ID).Scan(&ver); err != nil {
		t.Fatal(err)
	}
	a, b := c.do("PUT", p("/api/expenses/%d", created.ID), edit(id("P_CR"))), c.do("PUT", p("/api/expenses/%d", created.ID), edit(999999))
	if a.status < 400 || a.status != b.status || string(a.body) != string(b.body) {
		t.Errorf("経費の明細をほかの見られない案件へ変えると %d %s（無い案件は %d %s）", a.status, a.body, b.status, b.body)
	}

	// --- E. 見られるが、操作の権限の範囲の外は 403 ---
	m.grant("employee", "all", rbac.PermProjectRead, rbac.PermTaskRead)
	for _, r := range []response{c.do("PUT", p("/api/projects/%d", pM), project), c.do("POST", p("/api/projects/%d/tasks", pM), task)} {
		if r.status != http.StatusForbidden || !strings.Contains(r.errorMessage(), "この操作の権限の範囲の外") {
			t.Errorf("見られるが変更の範囲の外の案件の変更が %d %s", r.status, r.body)
		}
	}
	m.grant("employee", "department", rbac.PermProjectRead, rbac.PermTaskRead)

	// --- F. 品目・車両の範囲が「自分のみ」なら、ほかの人が登録した品目・運転していない車は、無いものと同じ ---
	m.grant("employee", "self", rbac.PermItemRead, rbac.PermVehicleRead)
	sameAsMissing(t, c, "PUT", p("/api/items/%d", iM), "/api/items/999999", map[string]any{"code": "RM02", "name": "変更", "unit": "個", "version": 1})
	sameAsMissing(t, c, "POST", p("/api/stock/moves/%d/cancel", id("M_M")), "/api/stock/moves/999999/cancel", map[string]any{"reason": "試験"})
	sameAsMissing(t, c, "POST", p("/api/stock/allocations/%d/release", allocM), "/api/stock/allocations/999999/release", map[string]any{})
	receive := func(item int64) map[string]any {
		return map[string]any{"item_id": item, "moved_on": "2026-09-06", "kind": "receive", "quantity_milli": 1000}
	}
	sameRefError(t, c, "POST", "/api/stock/moves", receive(iM), receive(999999), receive(id("I_S")))
	vehicle := map[string]any{"name": "変更", "version": 1}
	sameAsMissing(t, c, "PUT", p("/api/vehicles/%d", id("V_2")), "/api/vehicles/999999", vehicle)
	sameAsMissing(t, c, "DELETE", p("/api/vehicles/%d", id("V_2")), "/api/vehicles/999999", nil)
	sameAsMissing(t, c, "POST", p("/api/vehicles/%d/logs", id("V_2")), "/api/vehicles/999999/logs",
		map[string]any{"driven_on": "2026-09-06", "start_km": 400, "end_km": 410, "purpose": "試験"})
}

// 会社全体のデータを扱う画面（バックアップ・操作履歴など）は、その権限の範囲が「全社」の人だけが使える（範囲を狭めた人には 403）。
func TestWholeCompanyScreensNeedAllScope(t *testing.T) {
	h := newHarness(t)
	h.setup()
	admin := h.login("admin", adminPassword)
	set := func(perm, scope string) {
		if _, err := h.db.Write().Exec(`UPDATE role_permission SET scope = ? WHERE permission = ? AND role_id = (SELECT id FROM role WHERE code = 'admin')`,
			scope, perm); err != nil {
			t.Fatal(err)
		}
	}
	hasBackup := func() bool {
		var d map[string]json.RawMessage
		res := admin.do("GET", "/api/dashboard", nil)
		res.decode(t, &d)
		_, ok := d["backup_count"]
		return ok
	}
	for _, c := range []struct {
		perm  string
		paths []string
	}{
		{rbac.PermBackupRead, []string{"/api/backups", "/api/storage"}},
		{rbac.PermAuditRead, []string{"/api/audit-logs", "/api/audit-logs/export?format=csv", "/api/file-scan"}},
	} {
		for _, path := range c.paths {
			mustStatus(t, admin.do("GET", path, nil), http.StatusOK, "全社の範囲の "+path)
		}
		set(c.perm, "department")
		for _, path := range c.paths {
			res := admin.do("GET", path, nil)
			if res.status != http.StatusForbidden || !strings.Contains(res.errorMessage(), "全社") {
				t.Errorf("範囲を自部署にした %s が %d %s（403 のはず）", path, res.status, res.body)
			}
		}
		if c.perm == rbac.PermBackupRead && hasBackup() {
			t.Error("バックアップを見る範囲が自部署の人のホームに、バックアップの状況が出ました")
		}
		set(c.perm, "all")
		if c.perm == rbac.PermBackupRead && !hasBackup() {
			t.Error("バックアップを見る範囲が全社の人のホームに、バックアップの状況が出ません")
		}
	}
}
