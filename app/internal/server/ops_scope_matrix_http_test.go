package server_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"testing"

	"gyomu/app/internal/rbac"
	"gyomu/app/internal/testfixture"
	"gyomu/app/internal/timeutil"
	"gyomu/app/internal/trash"
)

// ---------------------------------------------------------------------------
// ものづくり・管理の記録の、役割の見る範囲（R-25）の総当たり
//
// 役割（既定の管理者・承認者・一般社員・閲覧専用と、会社で作った役割）× 見る範囲（全社・自部署・自部署と配下・自分のみ）×
// 人（営業部・営業一課〔営業部の配下〕・製造部・部署の無い社員・社員にひも付かない人）と、人ごとに個別に設定した人について、
// 営業部・営業一課・製造部の記録と、部署の決まらない（全社共通の）記録を、どこから見ても同じ集まりになることを確かめる。
//
//	一覧 = 詳しい画面で開ける（範囲の外は、無い ID と同じ 404）= 横断検索の結果と件数 = 出力（CSV）に入る = ホームの件数・集計
//
// その集まりは、見てよい範囲の決まりを試験の側で別に書き直したもの（expected）と比べる。
// 関連（工程・作業時間・原価・在庫の増減と引当と棚卸・点検・貸出・運転の記録・期限）・案件を選ぶ欄・ごみ箱の削除の確かめ・
// 見られない案件の番号の出し分け（project_hidden）と、見られない案件の名前・番号がどの応答にも出ないことも確かめる。
// ---------------------------------------------------------------------------

const opsTerm = "範囲試験"

// opsMark は記録ごとの目印（名前・メモなどに入れ、出力と検索の応答から、見えた記録を見分ける）。
func opsMark(key string) string { return opsTerm + "〔" + key + "〕" }

// opsMatrixPerms は、総当たりで範囲を変える権限（ものづくり・管理の見る権限と、作業時間の記録の権限）。
var opsMatrixPerms = []string{
	rbac.PermProjectRead, rbac.PermTaskRead, rbac.PermCostRead, rbac.PermWorkLog, rbac.PermItemRead,
	rbac.PermEquipmentRead, rbac.PermVehicleRead, rbac.PermClaimRead, rbac.PermDeadlineRead,
}

// opsBasicPerms は、会社で作った役割と、個別に設定した人に付ける基本の権限。
var opsBasicPerms = map[string]string{
	rbac.PermDashboardRead: "all", rbac.PermCompanyRead: "all", rbac.PermDepartmentRead: "all",
	rbac.PermNotificationRead: "self", rbac.PermAttachmentRead: "self",
}

var (
	opsScopes      = []string{"all", "department", "department_tree", "self"}
	opsRoles       = []string{"admin", "approver", "employee", "viewer", "ops_custom"}
	opsSearchKinds = []string{"project", "process_task", "work_log", "cost_entry", "item", "stock_move", "stock_allocation",
		"stock_adjustment", "equipment", "equipment_inspection", "vehicle", "vehicle_log", "claim", "deadline_item"}
)

type opsPerson struct {
	login string
	user  int64
	emp   int64 // 0 は社員にひも付かない
	dept  int64 // 0 は部署なし
	c     *client
}

type opsRecord struct {
	kind   string
	key    string
	id     int64
	no     string     // 案件の番号（見られない案件の番号が出ないことの確かめに使う）
	dept   int64      // 記録の部署（0 は部署が決まらない＝全社共通）
	owners []int64    // 自分のものとみなす社員（責任者・工程の担当・借りた人・運転した人・担当者・受け付けた人）
	users  []int64    // 自分のものとみなす利用者（作成者・登録した人）
	parent *opsRecord // 親の記録（工程・原価・作業時間 → 案件、増減・引当・棚卸 → 品目、点検・貸出 → 備品、運転の記録 → 車両、期限 → 工程）
	emp    int64      // 作業時間の社員・期限の担当
	open   bool       // ホームの件数・案件を選ぶ欄に出るもの
	ref    *opsRecord // 番号を出し分ける、ひも付いた案件（在庫の増減・引当・クレーム）
}

type opsMatrix struct {
	*harness
	t           *testing.T
	dS, dS1, dM int64
	people      []*opsPerson
	byLogin     map[string]*opsPerson
	recs        []*opsRecord
	byKey       map[string]*opsRecord
	emps        []int64
	empDept     map[int64]int64
	now         string
	admin       int64
}

func (m *opsMatrix) exec(q string, args ...any) int64 {
	m.t.Helper()
	res, err := m.db.Write().ExecContext(context.Background(), q, args...)
	if err != nil {
		m.t.Fatalf("試験のデータを入れられません: %v\n%s", err, q)
	}
	id, _ := res.LastInsertId()
	return id
}

func (m *opsMatrix) add(r *opsRecord) *opsRecord {
	m.recs = append(m.recs, r)
	m.byKey[r.key] = r
	return r
}

func newOpsMatrix(t *testing.T) *opsMatrix {
	t.Helper()
	h := newHarness(t)
	h.setup()
	enableAllModules(t, h)
	m := &opsMatrix{harness: h, t: t, byLogin: map[string]*opsPerson{}, byKey: map[string]*opsRecord{}, empDept: map[int64]int64{},
		now: timeutil.NowString()}
	if err := h.db.Read().QueryRow(`SELECT id FROM app_user WHERE login_id = 'admin'`).Scan(&m.admin); err != nil {
		t.Fatal(err)
	}
	m.dS = testfixture.Department(t, h.db, "RS", "営業部", 0)
	m.dS1 = testfixture.Department(t, h.db, "RS1", "営業一課", m.dS)
	m.dM = testfixture.Department(t, h.db, "RM", "製造部", 0)
	person := func(login, name string, dept int64, withEmp bool) *opsPerson {
		p := &opsPerson{login: login, dept: dept}
		if withEmp {
			p.emp = testfixture.Employee(t, h.db, "R-"+login, name, "試験", dept)
			m.emps = append(m.emps, p.emp)
			m.empDept[p.emp] = dept
		}
		p.user = testfixture.User(t, h.db, login, name, p.emp, "employee")
		m.people = append(m.people, p)
		m.byLogin[login] = p
		return p
	}
	sato := person("r-sato", "佐藤", m.dS, true)
	suzuki := person("r-suzuki", "鈴木", m.dS1, true)
	tanaka := person("r-tanaka", "田中", m.dM, true)
	nodept := person("r-nodept", "無所", 0, true)
	person("r-noemp", "外部", 0, false)
	indiv := person("r-indiv", "伊藤", m.dM, true)
	// 人ごとに個別に設定した人（役割の設定を引き継がない。権限と範囲は user_permission の値）
	m.exec(`UPDATE app_user SET access_mode = 'individual' WHERE id = ?`, indiv.user)
	// 会社で作った役割（基本の権限と、総当たりで範囲を変える見る権限）
	m.exec(`INSERT INTO role (code, name, description, is_system, sort_order, created_at, updated_at)
        VALUES ('ops_custom', '現場のまとめ役', '', 0, 90, ?, ?)`, m.now, m.now)
	for perm, sc := range opsBasicPerms {
		m.exec(`INSERT INTO role_permission (role_id, permission, scope) SELECT id, ?, ? FROM role WHERE code = 'ops_custom'`, perm, sc)
	}
	m.setScope("employee", "all")

	m.seed(sato, suzuki, tanaka, nodept)

	for _, p := range m.people {
		p.c = h.login(p.login, testfixture.TestPassword)
	}
	return m
}

// seed は、営業部・営業一課・製造部の記録と、部署の決まらない記録を入れる（名前・メモに目印を入れる）。
func (m *opsMatrix) seed(sato, suzuki, tanaka, nodept *opsPerson) {
	now, admin := m.now, m.admin
	nz := func(v int64) any {
		if v == 0 {
			return nil
		}
		return v
	}
	// 案件（担当部署。自分のもの＝責任者・作成者・工程の担当者）
	project := func(key, no string, dept, manager, createdBy int64, status string) *opsRecord {
		id := m.exec(`INSERT INTO project (project_no, name, manager_employee_id, department_id, status, start_on, note, created_at, created_by, updated_at)
            VALUES (?, ?, ?, ?, ?, '2026-09-01', '', ?, ?, ?)`, no, opsMark(key), nz(manager), nz(dept), status, now, createdBy, now)
		r := &opsRecord{kind: "project", key: key, id: id, no: no, dept: dept, users: []int64{createdBy}, open: status != "done"}
		if manager != 0 {
			r.owners = append(r.owners, manager)
		}
		return m.add(r)
	}
	pS := project("P_S", "P-8001", m.dS, sato.emp, admin, "active")
	pS1 := project("P_S1", "P-8002", m.dS1, suzuki.emp, admin, "active")
	pM := project("P_M", "P-8003", m.dM, tanaka.emp, admin, "active")
	pSH := project("P_SH", "P-8004", 0, 0, admin, "planning")  // 部署が決まらない（全社共通）
	pAS := project("P_AS", "P-8005", m.dS, 0, admin, "active") // 製造部の人が工程を担当する、営業部の案件
	project("P_CR", "P-8006", m.dM, 0, nodept.user, "on_hold") // 部署の無い人が作った、製造部の案件
	project("P_DONE", "P-8007", m.dS, sato.emp, admin, "done") // 完了（ホームの件数・選ぶ欄には出ない）

	// 工程
	task := func(key string, p *opsRecord, assignee int64) *opsRecord {
		id := m.exec(`INSERT INTO process_task (project_id, name, assignee_employee_id, planned_start_on, planned_end_on, status, note, created_at, updated_at)
            VALUES (?, ?, ?, '2026-09-10', '2026-09-20', 'doing', '', ?, ?)`, p.id, opsMark(key), nz(assignee), now, now)
		if assignee != 0 {
			p.owners = append(p.owners, assignee)
		}
		return m.add(&opsRecord{kind: "process_task", key: key, id: id, parent: p, emp: assignee})
	}
	tS := task("T_S", pS, sato.emp)
	tM := task("T_M", pM, tanaka.emp)
	tSH := task("T_SH", pSH, 0)
	task("T_AS", pAS, tanaka.emp)

	// 作業時間
	workLog := func(key string, emp int64, p *opsRecord) {
		id := m.exec(`INSERT INTO work_log (employee_id, work_date, project_id, minutes, note, created_at, created_by)
            VALUES (?, '2026-09-05', ?, 60, ?, ?, ?)`, emp, p.id, opsMark(key), now, admin)
		m.add(&opsRecord{kind: "work_log", key: key, id: id, parent: p, emp: emp})
	}
	workLog("W_S", sato.emp, pS)
	workLog("W_M", tanaka.emp, pM)
	workLog("W_MS", tanaka.emp, pS) // 製造部の人が、営業部の案件に記録した（本人には見える）
	workLog("W_S1", suzuki.emp, pS1)
	workLog("W_SM", sato.emp, pM)
	workLog("W_NSH", nodept.emp, pSH) // 部署の無い人の記録

	// 直接費
	costEntry := func(key string, p *opsRecord) {
		id := m.exec(`INSERT INTO cost_entry (project_id, spent_on, category, description, amount, note, created_at, created_by)
            VALUES (?, '2026-09-05', 'outsource', ?, 10000, '', ?, ?)`, p.id, opsMark(key), now, admin)
		m.add(&opsRecord{kind: "cost_entry", key: key, id: id, parent: p})
	}
	costEntry("C_S", pS)
	costEntry("C_M", pM)
	costEntry("C_SH", pSH)

	// 品目（部署を持たない。自分のみの範囲では登録した人だけ）と、増減・引当・棚卸の調整
	item := func(key, code string, createdBy int64) *opsRecord {
		id := m.exec(`INSERT INTO item (code, name, unit, unit_cost, location, note, created_at, created_by, updated_at)
            VALUES (?, ?, '個', 100, '倉庫', '', ?, ?, ?)`, code, opsMark(key), now, createdBy, now)
		return m.add(&opsRecord{kind: "item", key: key, id: id, users: []int64{createdBy}})
	}
	iS := item("I_S", "RM01", sato.user)
	iM := item("I_M", "RM02", tanaka.user)
	item("I_AD", "RM03", admin)
	move := func(key string, it *opsRecord, kind string, qty int64, p *opsRecord) {
		var projectID any
		if p != nil {
			projectID = p.id
		}
		id := m.exec(`INSERT INTO stock_move (item_id, moved_on, kind, quantity_milli, unit_cost, amount, project_id, note, created_at, created_by)
            VALUES (?, '2026-09-03', ?, ?, 100, 100, ?, ?, ?, ?)`, it.id, kind, qty, projectID, opsMark(key), now, admin)
		m.add(&opsRecord{kind: "stock_move", key: key, id: id, parent: it, ref: p})
	}
	move("M_S", iS, "receive", 10000, nil)
	move("M_M", iM, "receive", 10000, nil)
	move("M_USE", iS, "use", -1000, pM) // 営業部の人の品目を、製造部の案件で使った
	alloc := m.exec(`INSERT INTO stock_allocation (item_id, project_id, quantity_milli, status, note, created_at, updated_at)
        VALUES (?, ?, 1000, 'active', ?, ?, ?)`, iS.id, pM.id, opsMark("A_USE"), now, now)
	m.add(&opsRecord{kind: "stock_allocation", key: "A_USE", id: alloc, parent: iS, ref: pM})
	adj := m.exec(`INSERT INTO stock_adjustment (item_id, counted_milli, system_milli, counted_on, reason, status, requested_by, created_at)
        VALUES (?, 8000, 8000, '2026-09-04', ?, 'pending', ?, ?)`, iS.id, opsMark("AD_S"), admin, now)
	m.add(&opsRecord{kind: "stock_adjustment", key: "AD_S", id: adj, parent: iS})

	// 備品（管理する人の部署。自分のもの＝管理する人・作成者・借りた人）と、点検・貸出
	equip := func(key, code string, manager int64) *opsRecord {
		id := m.exec(`INSERT INTO equipment (code, name, category, location, status, manager_employee_id, note, created_at, created_by, updated_at)
            VALUES (?, ?, '工具', '倉庫', 'available', ?, '', ?, ?, ?)`, code, opsMark(key), nz(manager), now, admin, now)
		r := &opsRecord{kind: "equipment", key: key, id: id, dept: m.empDept[manager], users: []int64{admin}}
		if manager != 0 {
			r.owners = append(r.owners, manager)
		}
		return m.add(r)
	}
	equip("E_S", "RB01", sato.emp)
	eM := equip("E_M", "RB02", tanaka.emp)
	equip("E_SH", "RB03", 0)
	eLoan := equip("E_LOAN", "RB04", tanaka.emp)
	insp := m.exec(`INSERT INTO equipment_inspection (equipment_id, inspected_on, result, note, created_at) VALUES (?, '2026-09-01', 'ok', ?, ?)`,
		eM.id, opsMark("EI_M"), now)
	m.add(&opsRecord{kind: "equipment_inspection", key: "EI_M", id: insp, parent: eM})
	loan := m.exec(`INSERT INTO equipment_loan (equipment_id, employee_id, lent_on, returned_on, purpose, created_at)
        VALUES (?, ?, '2026-08-01', '2026-08-02', ?, ?)`, eLoan.id, sato.emp, opsMark("L_LOAN"), now)
	eLoan.owners = append(eLoan.owners, sato.emp) // 製造部の人が管理する備品を、営業部の人が借りた
	m.add(&opsRecord{kind: "equipment_loan", key: "L_LOAN", id: loan, parent: eLoan})

	// 車両（部署を持たない。自分のもの＝運転した・予約した車）と運転の記録（運転した人の部署）
	vehicle := func(key string) *opsRecord {
		id := m.exec(`INSERT INTO vehicle (name, plate_no, is_active, note, created_at, updated_at) VALUES (?, '', 1, '', ?, ?)`, opsMark(key), now, now)
		return m.add(&opsRecord{kind: "vehicle", key: key, id: id})
	}
	v1, v2 := vehicle("V_1"), vehicle("V_2")
	vlog := func(key string, v *opsRecord, driver int64, start int64) {
		id := m.exec(`INSERT INTO vehicle_log (vehicle_id, employee_id, driven_on, start_km, end_km, purpose, created_at, created_by)
            VALUES (?, ?, '2026-09-04', ?, ?, ?, ?, ?)`, v.id, nz(driver), start, start+10, opsMark(key), now, admin)
		r := &opsRecord{kind: "vehicle_log", key: key, id: id, dept: m.empDept[driver], parent: v, users: []int64{admin}}
		if driver != 0 {
			r.owners = append(r.owners, driver)
			v.owners = append(v.owners, driver)
		}
		m.add(r)
	}
	vlog("VL_S", v1, sato.emp, 100)
	vlog("VL_M", v2, tanaka.emp, 200)
	vlog("VL_SH", v2, 0, 300) // 運転した人を記録していない（部署が決まらない）

	// クレーム（担当者の部署。担当者がいなければ受け付けた人の部署）
	claim := func(key, no string, assignee, receiver int64, p *opsRecord) {
		var projectID any
		if p != nil {
			projectID = p.id
		}
		id := m.exec(`INSERT INTO claim (claim_no, received_on, title, detail, status, assignee_employee_id, received_by_employee_id, project_id,
            created_at, created_by, updated_at) VALUES (?, '2026-09-02', ?, '', 'open', ?, ?, ?, ?, ?, ?)`,
			no, opsMark(key), nz(assignee), nz(receiver), projectID, now, admin, now)
		dept := m.empDept[assignee]
		if assignee == 0 {
			dept = m.empDept[receiver]
		}
		r := &opsRecord{kind: "claim", key: key, id: id, dept: dept, users: []int64{admin}, open: true, ref: p}
		for _, e := range []int64{assignee, receiver} {
			if e != 0 {
				r.owners = append(r.owners, e)
			}
		}
		m.add(r)
	}
	claim("CL_S", "C-8001", sato.emp, 0, nil)
	claim("CL_M", "C-8002", tanaka.emp, 0, nil)
	claim("CL_SH", "C-8003", 0, 0, nil)
	claim("CL_R", "C-8004", 0, suzuki.emp, pM) // 営業一課の人が受け付けた、製造部の案件のクレーム

	// 期限（工程の終了予定。工程の案件の範囲。期限の一覧を見る範囲が「自分のみ」なら、担当の人だけ）
	deadline := func(key string, t *opsRecord) {
		id := m.exec(`INSERT INTO deadline_item (source, source_id, due_on, title, link_path, assignee_employee_id, status, created_at)
            VALUES ('process_end', ?, '2026-09-20', ?, ?, ?, 'open', ?)`, t.id, opsMark(key), fmt.Sprintf("/projects/%d", t.parent.id), nz(t.emp), now)
		m.add(&opsRecord{kind: "deadline_item", key: key, id: id, parent: t, emp: t.emp})
	}
	deadline("D_S", tS)
	deadline("D_M", tM)
	deadline("D_SH", tSH)
	_ = v2
}

// setRole は、試験の人（個別に設定した人を除く）の役割を role だけにする。
func (m *opsMatrix) setRole(role string) {
	for _, p := range m.people {
		if p.login == "r-indiv" {
			continue
		}
		m.exec(`DELETE FROM user_role WHERE user_id = ?`, p.user)
		m.exec(`INSERT INTO user_role (user_id, role_id) SELECT ?, id FROM role WHERE code = ?`, p.user, role)
	}
}

// setScope は、役割 role の opsMatrixPerms の範囲を scope にし（無い権限は足す）、個別に設定した人にも同じ範囲の権限を付ける。
func (m *opsMatrix) setScope(role, scope string) {
	for _, perm := range opsMatrixPerms {
		m.exec(`DELETE FROM role_permission WHERE permission = ? AND role_id = (SELECT id FROM role WHERE code = ?)`, perm, role)
		m.exec(`INSERT INTO role_permission (role_id, permission, scope) SELECT id, ?, ? FROM role WHERE code = ?`, perm, scope, role)
	}
	indiv := m.byLogin["r-indiv"]
	m.exec(`DELETE FROM user_permission WHERE user_id = ?`, indiv.user)
	perms := map[string]string{}
	for perm, sc := range opsBasicPerms {
		perms[perm] = sc
	}
	for _, perm := range opsMatrixPerms {
		perms[perm] = scope
	}
	for perm, sc := range perms {
		m.exec(`INSERT INTO user_permission (user_id, permission, scope, source) VALUES (?, ?, ?, 'chosen')`, indiv.user, perm, sc)
	}
}

// ---------------------------------------------------------------------------
// 決まりを、試験の側で別に書き直したもの
// ---------------------------------------------------------------------------

func hasID(list []int64, v int64) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

// deptVisible は、範囲 scope の人 who が、部署 dept の記録を部署として見られるか（部署の無い記録・部署の無い人は、全社の範囲だけ）。
func (m *opsMatrix) deptVisible(scope string, who *opsPerson, dept int64) bool {
	if scope == "all" {
		return true
	}
	if dept == 0 || who.dept == 0 {
		return false
	}
	switch scope {
	case "department":
		return dept == who.dept
	case "department_tree":
		return dept == who.dept || (who.dept == m.dS && dept == m.dS1)
	}
	return false
}

// base は、部署・全社共通・自分のもので決まる範囲（案件・品目・備品・車両・運転の記録・クレーム）。
func (m *opsMatrix) base(scope string, who *opsPerson, r *opsRecord) bool {
	switch {
	case scope == "all":
		return true
	case r.dept == 0 && scope != "self":
		return true // 部署が決まらない記録（全社共通）は、自部署・配下の範囲の人にも見える
	case r.dept != 0 && m.deptVisible(scope, who, r.dept):
		return true
	}
	return (who.emp != 0 && hasID(r.owners, who.emp)) || hasID(r.users, who.user)
}

// workLogScope は、作業の記録の権限の範囲に、社員 emp が入るか（社員の部署で判定。部署の無い人・自分のみは本人だけ）。
func (m *opsMatrix) workLogScope(scope string, who *opsPerson, emp int64) bool {
	switch scope {
	case "all":
		return true
	case "department", "department_tree":
		if who.dept == 0 {
			return who.emp != 0 && emp == who.emp
		}
		return m.deptVisible(scope, who, m.empDept[emp]) || (who.emp != 0 && emp == who.emp)
	}
	return who.emp != 0 && emp == who.emp
}

// sees は、範囲 scope の人 who が記録 r を見られるか。
func (m *opsMatrix) sees(scope string, who *opsPerson, r *opsRecord) bool {
	switch r.kind {
	case "process_task", "cost_entry", "stock_move", "stock_allocation", "stock_adjustment", "equipment_inspection", "equipment_loan":
		return m.sees(scope, who, r.parent)
	case "work_log":
		// 本人の記録はいつも。ほかの人の記録は、作業の記録の権限の範囲の社員の、見られる案件の記録だけ
		if who.emp != 0 && r.emp == who.emp {
			return true
		}
		return m.workLogScope(scope, who, r.emp) && m.sees(scope, who, r.parent)
	case "vehicle_log":
		return m.base(scope, who, r.parent) && m.base(scope, who, r)
	case "deadline_item":
		return m.sees(scope, who, r.parent) && (scope != "self" || (who.emp != 0 && r.emp == who.emp))
	}
	return m.base(scope, who, r)
}

func (m *opsMatrix) expected(scope string, who *opsPerson, kind string) map[int64]bool {
	out := map[int64]bool{}
	for _, r := range m.recs {
		if r.kind == kind && m.sees(scope, who, r) {
			out[r.id] = true
		}
	}
	return out
}

func (m *opsMatrix) records(kind string) []*opsRecord {
	var out []*opsRecord
	for _, r := range m.recs {
		if r.kind == kind {
			out = append(out, r)
		}
	}
	return out
}

// ---------------------------------------------------------------------------
// 確かめの道具
// ---------------------------------------------------------------------------

type opsRow struct {
	ID            int64 `json:"id"`
	EmployeeID    int64 `json:"employee_id"`
	ProjectHidden bool  `json:"project_hidden"`
	TotalMinutes  int   `json:"total_minutes"`
}

type opsList struct {
	Items []opsRow `json:"items"`
}

func rowIDs(rows []opsRow) map[int64]bool {
	out := map[int64]bool{}
	for _, r := range rows {
		out[r.ID] = true
	}
	return out
}

func (m *opsMatrix) keysOf(kind string, ids map[int64]bool) string {
	var keys []string
	for _, r := range m.records(kind) {
		if ids[r.id] {
			keys = append(keys, r.key)
		}
	}
	sort.Strings(keys)
	return strings.Join(keys, ",")
}

// same は、got のうちこの試験で入れた kind の記録が、want と同じかを確かめる。
func (m *opsMatrix) same(label, kind string, got, want map[int64]bool) {
	m.t.Helper()
	if g, w := m.keysOf(kind, got), m.keysOf(kind, want); g != w {
		m.t.Errorf("%s: %s が [%s]（期待は [%s]）", label, kind, g, w)
	}
}

// markersIn は、本文 body に目印のある kind の記録を返す（出力・検索の応答から、見えた記録を集める）。
func (m *opsMatrix) markersIn(kind, body string) map[int64]bool {
	out := map[int64]bool{}
	for _, r := range m.records(kind) {
		if strings.Contains(body, opsMark(r.key)) {
			out[r.id] = true
		}
	}
	return out
}

func (m *opsMatrix) get(c *client, path string, dst any) (int, string) {
	m.t.Helper()
	res := c.do("GET", path, nil)
	if res.status == http.StatusOK && dst != nil {
		res.decode(m.t, dst)
	}
	return res.status, string(res.body)
}

// noProjectLeak は、見る人 who が見られない案件の名前・番号が、応答 body に出ていないことを確かめる。
func (m *opsMatrix) noProjectLeak(label, scope string, who *opsPerson, body string) {
	m.t.Helper()
	for _, p := range m.records("project") {
		if m.sees(scope, who, p) {
			continue
		}
		if strings.Contains(body, opsMark(p.key)) || strings.Contains(body, p.no) {
			m.t.Errorf("%s: 見られない案件 %s（%s）が出ました", label, p.key, p.no)
		}
	}
}

// checkHidden は、案件にひも付いた記録（在庫の増減・引当・クレーム）の project_hidden が、見る人がその案件を見られないときだけ true かを確かめる。
func (m *opsMatrix) checkHidden(label, scope string, who *opsPerson, kind string, rows []opsRow) {
	m.t.Helper()
	for _, row := range rows {
		for _, r := range m.records(kind) {
			if r.id != row.ID || r.ref == nil {
				continue
			}
			if want := !m.sees(scope, who, r.ref); row.ProjectHidden != want {
				m.t.Errorf("%s: %s の案件の番号の出し分けが違います（隠した=%v・隠すはず=%v）", label, r.key, row.ProjectHidden, want)
			}
		}
	}
}

// detailOK は、kind の記録の詳しい画面（path の %d に ID）を開き、200 のものを返す（200・404 のほかは誤り）。開けた応答は leak で確かめる。
func (m *opsMatrix) detailOK(label string, c *client, kind, path string, leak func(where, body string)) map[int64]bool {
	m.t.Helper()
	out := map[int64]bool{}
	for _, r := range m.records(kind) {
		p := fmt.Sprintf(path, r.id)
		res := c.do("GET", p, nil)
		switch res.status {
		case http.StatusOK:
			out[r.id] = true
			leak(p, string(res.body))
		case http.StatusNotFound:
		default:
			m.t.Errorf("%s: %s の %s が %d（200 か 404 のはず）", label, r.key, p, res.status)
		}
	}
	return out
}

// ---------------------------------------------------------------------------
// 1 人ぶんの確かめ
// ---------------------------------------------------------------------------

// check は、見る人 who の、画面と API のすべての入り口での見え方を確かめる（役割 role・範囲 scope のとき）。
func (m *opsMatrix) check(role, scope string, who *opsPerson) {
	t, c := m.t, who.c
	label := fmt.Sprintf("%s/%s/%s", role, scope, who.login)
	exp := func(kind string) map[int64]bool { return m.expected(scope, who, kind) }
	leak := func(where, body string) { m.noProjectLeak(label+" "+where, scope, who, body) }

	// --- 案件: 一覧・案件を選ぶ欄（進行中の案件）・詳しい画面・受注の明細・出力 ---
	var projects opsList
	if st, _ := m.get(c, "/api/projects?per_page=500", &projects); st != http.StatusOK {
		t.Fatalf("%s: 案件の一覧が %d", label, st)
	}
	m.same(label+" 案件の一覧", "project", rowIDs(projects.Items), exp("project"))
	var picks opsList
	m.get(c, "/api/projects?open=1&per_page=500", &picks)
	openWant := map[int64]bool{}
	for _, r := range m.records("project") {
		if r.open && exp("project")[r.id] {
			openWant[r.id] = true
		}
	}
	m.same(label+" 案件を選ぶ欄", "project", rowIDs(picks.Items), openWant)
	m.same(label+" 案件の詳しい画面", "project", m.detailOK(label, c, "project", "/api/projects/%d", leak), exp("project"))
	m.same(label+" 案件の受注の明細", "project", m.detailOK(label, c, "project", "/api/projects/%d/order-lines", leak), exp("project"))
	_, body := m.get(c, "/api/projects/export?format=csv", nil)
	m.same(label+" 案件の出力", "project", m.markersIn("project", body), exp("project"))
	leak("案件の出力", body)

	// --- 工程: 案件ごとの工程（見られない案件は 404）・作業工程表・その出力 ---
	tasks := map[int64]bool{}
	for _, p := range m.records("project") {
		var list opsList
		st, _ := m.get(c, fmt.Sprintf("/api/projects/%d/tasks", p.id), &list)
		if want := m.sees(scope, who, p); (st == http.StatusOK) != want || (st != http.StatusOK && st != http.StatusNotFound) {
			t.Errorf("%s: 案件 %s の工程の一覧が %d（見られる=%v）", label, p.key, st, want)
		}
		for id := range rowIDs(list.Items) {
			tasks[id] = true
		}
	}
	m.same(label+" 案件ごとの工程", "process_task", tasks, exp("process_task"))
	var gantt opsList
	_, body = m.get(c, "/api/process/gantt?from=2026-09-01&to=2026-10-31", &gantt)
	m.same(label+" 作業工程表", "process_task", rowIDs(gantt.Items), exp("process_task"))
	leak("作業工程表", body)
	_, body = m.get(c, "/api/process/gantt/export?from=2026-09-01&to=2026-10-31&format=csv", nil)
	m.same(label+" 作業工程表の出力", "process_task", m.markersIn("process_task", body), exp("process_task"))
	leak("作業工程表の出力", body)

	// --- 作業時間: 社員ごとの一覧（範囲の外の社員は 404）・出力・みんなの作業時間の合計 ---
	logs, exported := map[int64]bool{}, map[int64]bool{}
	for _, e := range m.emps {
		inScope := (who.emp != 0 && e == who.emp) || m.workLogScope(scope, who, e)
		q := fmt.Sprintf("employee_id=%d&from=2026-09-01&to=2026-09-30", e)
		var list opsList
		st, _ := m.get(c, "/api/work-logs?"+q, &list)
		if (st == http.StatusOK) != inScope || (st != http.StatusOK && st != http.StatusNotFound) {
			t.Errorf("%s: 社員 %d の作業時間の一覧が %d（範囲に入る=%v）", label, e, st, inScope)
		}
		for id := range rowIDs(list.Items) {
			logs[id] = true
		}
		_, body := m.get(c, "/api/work-logs/export?"+q+"&format=csv", nil)
		for id := range m.markersIn("work_log", body) {
			exported[id] = true
		}
	}
	m.same(label+" 作業時間の一覧", "work_log", logs, exp("work_log"))
	m.same(label+" 作業時間の出力", "work_log", exported, exp("work_log"))
	var team opsList
	if st, _ := m.get(c, "/api/work-logs/team?from=2026-09-01&to=2026-09-30", &team); st == http.StatusOK {
		want := map[int64]int{}
		for _, r := range m.records("work_log") {
			if exp("work_log")[r.id] {
				want[r.emp] += 60
			}
		}
		for _, it := range team.Items {
			if !(who.emp != 0 && it.EmployeeID == who.emp) && !m.workLogScope(scope, who, it.EmployeeID) {
				t.Errorf("%s: みんなの作業時間に、範囲の外の社員 %d が出ました", label, it.EmployeeID)
			}
			if it.TotalMinutes != want[it.EmployeeID] {
				t.Errorf("%s: みんなの作業時間の社員 %d が %d 分（見られる記録の合計は %d 分）", label, it.EmployeeID, it.TotalMinutes, want[it.EmployeeID])
			}
		}
	} else if who.emp != 0 {
		t.Errorf("%s: みんなの作業時間が %d", label, st)
	}

	// --- 原価: 案件の原価（見られない案件は 404）・案件の作業時間（見られない案件は空）・案件別の粗利 ---
	entries := map[int64]bool{}
	for _, p := range m.records("project") {
		var rep struct {
			Report struct {
				Entries []opsRow `json:"entries"`
			} `json:"report"`
		}
		want := m.sees(scope, who, p)
		st, body := m.get(c, fmt.Sprintf("/api/projects/%d/cost", p.id), &rep)
		if (st == http.StatusOK) != want || (st != http.StatusOK && st != http.StatusNotFound) {
			t.Errorf("%s: 案件 %s の原価が %d（見られる=%v）", label, p.key, st, want)
		}
		if st == http.StatusOK {
			leak("案件 "+p.key+" の原価", body)
		}
		for id := range rowIDs(rep.Report.Entries) {
			entries[id] = true
		}
		var plogs opsList
		m.get(c, fmt.Sprintf("/api/projects/%d/work-logs", p.id), &plogs)
		wantLogs := map[int64]bool{}
		if want {
			for _, w := range m.records("work_log") {
				if w.parent == p {
					wantLogs[w.id] = true
				}
			}
		}
		m.same(label+" 案件 "+p.key+" の作業時間", "work_log", rowIDs(plogs.Items), wantLogs)
	}
	m.same(label+" 直接費", "cost_entry", entries, exp("cost_entry"))
	var summary struct {
		Items []struct {
			ProjectID int64 `json:"project_id"`
		} `json:"items"`
	}
	_, body = m.get(c, "/api/cost/summary", &summary)
	sum := map[int64]bool{}
	for _, it := range summary.Items {
		sum[it.ProjectID] = true
	}
	m.same(label+" 案件別の粗利", "project", sum, exp("project"))
	leak("案件別の粗利", body)

	// --- 在庫: 品目の一覧・詳しい画面（増減・引当・棚卸の調整）・出力・増減と引当と棚卸の調整の一覧（案件の番号の出し分け） ---
	var items opsList
	m.get(c, "/api/items?all=1", &items)
	m.same(label+" 品目の一覧", "item", rowIDs(items.Items), exp("item"))
	_, body = m.get(c, "/api/items/export?format=csv&all=1", nil)
	m.same(label+" 品目の出力", "item", m.markersIn("item", body), exp("item"))
	itemDetail, subMoves, subAllocs, subAdjs := map[int64]bool{}, map[int64]bool{}, map[int64]bool{}, map[int64]bool{}
	for _, it := range m.records("item") {
		var d struct {
			Moves       []opsRow `json:"moves"`
			Allocations []opsRow `json:"allocations"`
			Adjustments []opsRow `json:"adjustments"`
		}
		st, body := m.get(c, fmt.Sprintf("/api/items/%d", it.id), &d)
		switch st {
		case http.StatusOK:
			itemDetail[it.id] = true
		case http.StatusNotFound:
			continue
		default:
			t.Errorf("%s: 品目 %s の詳しい画面が %d", label, it.key, st)
			continue
		}
		leak("品目 "+it.key+" の詳しい画面", body)
		m.checkHidden(label+" 品目の詳しい画面の増減", scope, who, "stock_move", d.Moves)
		m.checkHidden(label+" 品目の詳しい画面の引当", scope, who, "stock_allocation", d.Allocations)
		for id := range rowIDs(d.Moves) {
			subMoves[id] = true
		}
		for id := range rowIDs(d.Allocations) {
			subAllocs[id] = true
		}
		for id := range rowIDs(d.Adjustments) {
			subAdjs[id] = true
		}
	}
	m.same(label+" 品目の詳しい画面", "item", itemDetail, exp("item"))
	m.same(label+" 品目の詳しい画面の増減", "stock_move", subMoves, exp("stock_move"))
	m.same(label+" 品目の詳しい画面の引当", "stock_allocation", subAllocs, exp("stock_allocation"))
	m.same(label+" 品目の詳しい画面の棚卸の調整", "stock_adjustment", subAdjs, exp("stock_adjustment"))
	var moves opsList
	_, body = m.get(c, "/api/stock/moves?per_page=500", &moves)
	m.same(label+" 在庫の増減", "stock_move", rowIDs(moves.Items), exp("stock_move"))
	m.checkHidden(label+" 在庫の増減", scope, who, "stock_move", moves.Items)
	leak("在庫の増減", body)
	_, body = m.get(c, "/api/stock/moves/export?format=csv", nil)
	m.same(label+" 在庫の増減の出力", "stock_move", m.markersIn("stock_move", body), exp("stock_move"))
	leak("在庫の増減の出力", body)
	var allocs opsList
	_, body = m.get(c, "/api/stock/allocations", &allocs)
	m.same(label+" 在庫の引当", "stock_allocation", rowIDs(allocs.Items), exp("stock_allocation"))
	m.checkHidden(label+" 在庫の引当", scope, who, "stock_allocation", allocs.Items)
	leak("在庫の引当", body)
	var adjs opsList
	m.get(c, "/api/stock/adjustments", &adjs)
	m.same(label+" 棚卸の調整", "stock_adjustment", rowIDs(adjs.Items), exp("stock_adjustment"))

	// --- 備品: 一覧・詳しい画面（点検）・出力・貸出の一覧と出力 ---
	var equipment opsList
	m.get(c, "/api/equipment?all=1", &equipment)
	m.same(label+" 備品の一覧", "equipment", rowIDs(equipment.Items), exp("equipment"))
	_, body = m.get(c, "/api/equipment/export?format=csv&all=1", nil)
	m.same(label+" 備品の出力", "equipment", m.markersIn("equipment", body), exp("equipment"))
	eqDetail, inspections := map[int64]bool{}, map[int64]bool{}
	for _, e := range m.records("equipment") {
		var d struct {
			Inspections []opsRow `json:"inspections"`
		}
		switch st, _ := m.get(c, fmt.Sprintf("/api/equipment/%d", e.id), &d); st {
		case http.StatusOK:
			eqDetail[e.id] = true
			for id := range rowIDs(d.Inspections) {
				inspections[id] = true
			}
		case http.StatusNotFound:
		default:
			t.Errorf("%s: 備品 %s の詳しい画面が %d", label, e.key, st)
		}
	}
	m.same(label+" 備品の詳しい画面", "equipment", eqDetail, exp("equipment"))
	m.same(label+" 備品の点検", "equipment_inspection", inspections, exp("equipment_inspection"))
	var loans opsList
	m.get(c, "/api/equipment-loans", &loans)
	m.same(label+" 備品の貸出", "equipment_loan", rowIDs(loans.Items), exp("equipment_loan"))
	_, body = m.get(c, "/api/equipment-loans/export?format=csv", nil)
	m.same(label+" 備品の貸出の出力", "equipment_loan", m.markersIn("equipment_loan", body), exp("equipment_loan"))

	// --- 車両: 一覧・詳しい画面（運転の記録）・出力・運転の記録の出力 ---
	var vehicles opsList
	m.get(c, "/api/vehicles?all=1", &vehicles)
	m.same(label+" 車両の一覧", "vehicle", rowIDs(vehicles.Items), exp("vehicle"))
	_, body = m.get(c, "/api/vehicles/export?format=csv&all=1", nil)
	m.same(label+" 車両の出力", "vehicle", m.markersIn("vehicle", body), exp("vehicle"))
	vDetail, vLogs := map[int64]bool{}, map[int64]bool{}
	for _, v := range m.records("vehicle") {
		var d struct {
			Logs []opsRow `json:"logs"`
		}
		switch st, _ := m.get(c, fmt.Sprintf("/api/vehicles/%d", v.id), &d); st {
		case http.StatusOK:
			vDetail[v.id] = true
			for id := range rowIDs(d.Logs) {
				vLogs[id] = true
			}
		case http.StatusNotFound:
		default:
			t.Errorf("%s: 車両 %s の詳しい画面が %d", label, v.key, st)
		}
	}
	m.same(label+" 車両の詳しい画面", "vehicle", vDetail, exp("vehicle"))
	m.same(label+" 運転の記録", "vehicle_log", vLogs, exp("vehicle_log"))
	_, body = m.get(c, "/api/vehicles/logs/export?format=csv", nil)
	m.same(label+" 運転の記録の出力", "vehicle_log", m.markersIn("vehicle_log", body), exp("vehicle_log"))

	// --- クレーム: 一覧（案件の番号の出し分け）・詳しい画面・出力 ---
	var claims opsList
	_, body = m.get(c, "/api/claims?per_page=500", &claims)
	m.same(label+" クレームの一覧", "claim", rowIDs(claims.Items), exp("claim"))
	m.checkHidden(label+" クレームの一覧", scope, who, "claim", claims.Items)
	leak("クレームの一覧", body)
	m.same(label+" クレームの詳しい画面", "claim", m.detailOK(label, c, "claim", "/api/claims/%d", leak), exp("claim"))
	_, body = m.get(c, "/api/claims/export?format=csv", nil)
	m.same(label+" クレームの出力", "claim", m.markersIn("claim", body), exp("claim"))
	leak("クレームの出力", body)

	// --- 期限の一覧と出力 ---
	var deadlines opsList
	_, body = m.get(c, "/api/deadlines?status=all", &deadlines)
	m.same(label+" 期限の一覧", "deadline_item", rowIDs(deadlines.Items), exp("deadline_item"))
	leak("期限の一覧", body)
	_, body = m.get(c, "/api/deadlines/export?status=all&format=csv", nil)
	m.same(label+" 期限の出力", "deadline_item", m.markersIn("deadline_item", body), exp("deadline_item"))

	// --- ホームの件数（進行中の案件・対応中のクレーム） ---
	var dash struct {
		Operations map[string]json.RawMessage `json:"operations"`
	}
	_, body = m.get(c, "/api/dashboard", &dash)
	leak("ホーム", body)
	for key, kind := range map[string]string{"projects_open": "project", "claims_open": "claim"} {
		var n int
		_ = json.Unmarshal(dash.Operations[key], &n)
		want := 0
		for _, r := range m.records(kind) {
			if r.open && exp(kind)[r.id] {
				want++
			}
		}
		if n != want {
			t.Errorf("%s: ホームの %s が %d（見られるものは %d）", label, key, n, want)
		}
	}

	// --- ごみ箱の削除の確かめ（範囲の外は、無い記録と同じ 404。見られる記録は、削除の権限が無くても 404 にしない） ---
	for kind, tk := range map[string]string{"project": trash.KindProject, "process_task": trash.KindTask, "work_log": trash.KindWorkLog,
		"cost_entry": trash.KindCostEntry, "equipment": trash.KindEquipment, "vehicle": trash.KindVehicle, "vehicle_log": trash.KindVehicleLog,
		"claim": trash.KindClaim} {
		for _, r := range m.records(kind) {
			st := c.do("GET", fmt.Sprintf("/api/trash/check?kind=%s&id=%d", tk, r.id), nil).status
			visible := m.sees(scope, who, r)
			if (st == http.StatusNotFound) == visible || (st != http.StatusOK && st != http.StatusForbidden && st != http.StatusNotFound) {
				t.Errorf("%s: %s の削除の確かめが %d（見られる=%v）", label, r.key, st, visible)
			}
		}
	}

	// --- 横断検索（結果と件数。allHits は、件数とページを送って集めた結果の数が合うことも確かめる） ---
	for _, kind := range opsSearchKinds {
		hits, body := allHits(t, c, opsTerm, kind, nil)
		m.same(label+" 横断検索", kind, hits, exp(kind))
		for _, r := range m.records(kind) {
			if !exp(kind)[r.id] && strings.Contains(body, opsMark(r.key)) {
				t.Errorf("%s: 横断検索（%s）の応答に、見えないはずの %s が出ました", label, kind, r.key)
			}
		}
		// 本人の作業時間は、見られない案件のものでも案件の名前を出す（自分で記録したもの）ため、作業時間の種類は除く
		if kind != "work_log" {
			leak("横断検索 "+kind, body)
		}
	}
}

// 役割 × 見る範囲 × 人の総当たりで、一覧・詳細・関連・検索・出力・ホーム・期限・ごみ箱が、同じ集まりになること。
func TestOpsScopeMatrix(t *testing.T) {
	m := newOpsMatrix(t)
	sato := m.byLogin["r-sato"].c
	// 範囲の外の記録の 404 と比べる、無い ID の応答（有るかどうかを知らせないため、どちらも 404）
	for _, path := range []string{"/api/projects/999999", "/api/projects/999999/tasks", "/api/projects/999999/cost",
		"/api/projects/999999/order-lines", "/api/items/999999", "/api/equipment/999999", "/api/vehicles/999999", "/api/claims/999999",
		"/api/trash/check?kind=project&id=999999", "/api/trash/check?kind=work_log&id=999999"} {
		if st := sato.do("GET", path, nil).status; st != http.StatusNotFound {
			t.Errorf("無い ID の %s が %d（404 のはず）", path, st)
		}
	}
	// 案件・工程は添付できる場所ではない（添付の一覧から、案件が有るかどうかは分からない）
	if st := sato.do("GET", fmt.Sprintf("/api/attachments?owner_type=project&owner_id=%d", m.byKey["P_M"].id), nil).status; st != http.StatusBadRequest {
		t.Errorf("案件の添付の一覧が %d（添付できる場所ではないため 400 のはず）", st)
	}
	for _, role := range opsRoles {
		m.setRole(role)
		for _, scope := range opsScopes {
			m.setScope(role, scope)
			for _, p := range m.people {
				// 個別に設定した人の権限は役割に依らないため、一般社員の回だけで確かめる
				if p.login == "r-indiv" && role != "employee" {
					continue
				}
				m.check(role, scope, p)
			}
		}
	}
}

// 横断検索の試験の世界で、ものづくり・管理の見る範囲を狭めても（一般社員は自部署・承認者は自部署と配下・閲覧専用は自分のみ）、
// 検索で見えるもの = 一覧（詳細）で見えるもので、ほかの部署の案件・工程・作業時間・運転の記録が、検索のどこにも出ないこと。
func TestSearchOpsScopesMatchListsAndNeverLeak(t *testing.T) {
	w := newSearchWorld(t)
	for role, scope := range map[string]string{"employee": "department", "approver": "department_tree", "viewer": "self"} {
		for _, perm := range []string{rbac.PermProjectRead, rbac.PermTaskRead, rbac.PermItemRead, rbac.PermCostRead, rbac.PermEquipmentRead,
			rbac.PermVehicleRead, rbac.PermClaimRead, rbac.PermDeadlineRead} {
			w.exec(`UPDATE role_permission SET scope = ? WHERE permission = ? AND role_id = (SELECT id FROM role WHERE code = ?)`, scope, perm, role)
		}
	}
	checkSearchMatchesLists(t, w, opsSearchKinds, 30)
	codes := strings.Fields
	checkSearchNeverLeaks(t, w, map[string][]string{
		"empA":      codes("pjB wlB ceA"),
		"empB":      codes("pjA ptA wlA vlA ceA"),
		"viewerA":   codes("pjA pjB ptA wlA wlB ceA itA smA alA adA eqA eiA vhA vlA clA"),
		"approverA": codes("pjB wlA wlB"),
	}, map[string][]string{
		"empA":      codes("pjA ptA wlA itA smA alA adA eqA eiA vhA vlA clA"),
		"empB":      codes("pjB wlB itA smA alA adA eqA eiA vhA clA"),
		"approverA": codes("pjA ptA ceA itA smA alA adA eqA eiA vhA vlA clA"),
	})
}
