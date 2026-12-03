package server_test

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gyomu/app/internal/config"
	"gyomu/app/internal/modules"
	"gyomu/app/internal/rbac"
	"gyomu/app/internal/testfixture"
	"gyomu/app/internal/timeutil"
	"gyomu/app/internal/trash"
)

// ごみ箱・取消・完全削除・再認証を HTTP で確かめる。

const trashCompany = "テスト株式会社"

func trashNow() string { return timeutil.NowString() }

func trashWriteFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// trashEnv は、ごみ箱の試験の準備（すべての機能を使い、管理者に完全削除と種類ごとの権限を付け、管理者を社員に結びつける）。
type trashEnv struct {
	h        *harness
	ctx      context.Context
	admin    *client
	adminID  int64
	adminEmp int64
	dept     int64
	seq      int
}

func newTrashEnv(t *testing.T) *trashEnv {
	t.Helper()
	h := newHarness(t)
	h.setup()
	return trashEnvOn(t, h)
}

// trashEnvOn は、組み立てて初期設定を終えた親機（ファイルの置き場を差し替えたものなど）で、ごみ箱の試験の準備をする。
func trashEnvOn(t *testing.T, h *harness) *trashEnv {
	t.Helper()
	e := &trashEnv{h: h, ctx: context.Background()}
	for _, k := range trash.Default().All() {
		if k.Module == "" {
			continue
		}
		if _, err := modules.Enable(e.ctx, h.db, k.Module, true, nil); err != nil {
			t.Fatalf("機能（%s）を使えるようにできません: %v", k.Module, err)
		}
	}
	e.dept = testfixture.Department(t, h.db, "TR", "総務部", 0)
	e.adminEmp = testfixture.Employee(t, h.db, "E900", "管理", "太郎", e.dept)
	e.exec(t, `UPDATE app_user SET employee_id = ? WHERE login_id = 'admin'`, e.adminEmp)
	e.adminID = e.one(t, `SELECT id FROM app_user WHERE login_id = 'admin'`)
	perms := []string{rbac.PermTrashPurge}
	for _, k := range trash.Default().OfClass(trash.ClassTrash) {
		perms = append(perms, k.ReadPerm, k.DeletePerm)
	}
	e.grant(t, "admin", perms...)
	e.admin = h.login("admin", adminPassword)
	return e
}

func (e *trashEnv) exec(t *testing.T, q string, args ...any) {
	t.Helper()
	if _, err := e.h.db.Write().ExecContext(e.ctx, q, args...); err != nil {
		t.Fatalf("%v\n%s", err, q)
	}
}

func (e *trashEnv) insert(t *testing.T, q string, args ...any) int64 {
	t.Helper()
	res, err := e.h.db.Write().ExecContext(e.ctx, q, args...)
	if err != nil {
		t.Fatalf("%v\n%s", err, q)
	}
	id, _ := res.LastInsertId()
	return id
}

func (e *trashEnv) one(t *testing.T, q string, args ...any) int64 {
	t.Helper()
	var v int64
	if err := e.h.db.Read().QueryRowContext(e.ctx, q, args...).Scan(&v); err != nil {
		t.Fatalf("%v\n%s", err, q)
	}
	return v
}

func (e *trashEnv) text(t *testing.T, q string, args ...any) string {
	t.Helper()
	var v string
	if err := e.h.db.Read().QueryRowContext(e.ctx, q, args...).Scan(&v); err != nil {
		t.Fatalf("%v\n%s", err, q)
	}
	return v
}

func (e *trashEnv) next() int { e.seq++; return e.seq }

// grant は、役割に権限（範囲は全社）を付ける。
func (e *trashEnv) grant(t *testing.T, role string, perms ...string) {
	t.Helper()
	for _, p := range perms {
		if p != "" {
			e.exec(t, `INSERT OR REPLACE INTO role_permission (role_id, permission, scope) SELECT id, ?, 'all' FROM role WHERE code = ?`, p, role)
		}
	}
}

// cfg は、試験のサーバーと同じ設定（ファイルの置き場を求めるため）。
func (e *trashEnv) cfg() config.Config {
	c := config.Default()
	c.Storage.DataDir = e.h.dataDir
	return c
}

func (e *trashEnv) deleted(t *testing.T, table string, id int64) bool {
	t.Helper()
	var gone bool
	if err := e.h.db.Read().QueryRowContext(e.ctx, `SELECT deleted_at IS NOT NULL FROM `+table+` WHERE id = ?`, id).Scan(&gone); err != nil {
		t.Fatalf("%s %d: %v", table, id, err)
	}
	return gone
}

// tryDelete は、削除の経路で削除し、ごみ箱の記録の ID を返す。
func (e *trashEnv) tryDelete(c *client, route string, body any) (int64, error) {
	res := c.do("DELETE", route, body)
	if res.status != http.StatusOK {
		return 0, fmt.Errorf("削除できません（%s）: %d %s", route, res.status, res.errorMessage())
	}
	var out struct {
		Trash struct {
			ID int64 `json:"id"`
		} `json:"trash"`
	}
	if err := jsonUnmarshal(res.body, &out); err != nil || out.Trash.ID == 0 {
		return 0, fmt.Errorf("削除の応答に、ごみ箱の記録がありません（%s）: %s", route, res.body)
	}
	return out.Trash.ID, nil
}

func (e *trashEnv) deleteOK(t *testing.T, c *client, route string, body any) int64 {
	t.Helper()
	id, err := e.tryDelete(c, route, body)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func (e *trashEnv) reauth(t *testing.T, c *client, password string) {
	t.Helper()
	if res := c.do("POST", "/api/auth/reauth", map[string]any{"password": password}); res.status != http.StatusOK {
		t.Fatalf("再認証できません: %d %s", res.status, res.errorMessage())
	}
}

// purge は、再認証してから完全に削除し、処理が終わるのを待って結果を返す。
func (e *trashEnv) purge(t *testing.T, ids []int64, jobID string) trash.Job {
	t.Helper()
	e.reauth(t, e.admin, adminPassword)
	res := e.admin.do("POST", "/api/trash/purge", map[string]any{"ids": ids, "confirm_text": trashCompany, "job_id": jobID})
	if res.status != http.StatusAccepted && res.status != http.StatusOK {
		t.Fatalf("完全削除を始められません: %d %s", res.status, res.errorMessage())
	}
	e.h.srv.WaitTrashJobs()
	var job trash.Job
	e.admin.do("GET", "/api/trash/purge/"+jobID, nil).decode(t, &job)
	return job
}

type trashCheckResp struct {
	Class        string              `json:"class"`
	CanDelete    bool                `json:"can_delete"`
	Reason       string              `json:"reason"`
	Alternatives []trash.Alternative `json:"alternatives"`
	Related      []trash.Related     `json:"related"`
}

func (e *trashEnv) check(t *testing.T, kind string, id int64) trashCheckResp {
	t.Helper()
	res := e.admin.do("GET", fmt.Sprintf("/api/trash/check?kind=%s&id=%d", kind, id), nil)
	if res.status != http.StatusOK {
		t.Fatalf("確かめられません（%s %d）: %d %s", kind, id, res.status, res.errorMessage())
	}
	var out trashCheckResp
	res.decode(t, &out)
	return out
}

func hasTrashItem(items []trash.Item, id int64, reason string) bool {
	for _, it := range items {
		if it.ID == id && it.Reason == reason && it.CanRestore && it.State == trash.StateTrashed {
			return true
		}
	}
	return false
}

func hasAlternative(alts []trash.Alternative, want string) bool {
	if want == "" {
		return true
	}
	for _, a := range alts {
		if strings.Contains(a.Label, want) {
			return true
		}
	}
	return false
}

func hasRelated(rel []trash.Related, label string, count int) bool {
	for _, r := range rel {
		if strings.Contains(r.Label, label) && r.Count >= count {
			return true
		}
	}
	return false
}

// ---------------------------------------------------------------------------
// 種類ごとの試験の記録
// ---------------------------------------------------------------------------

type trashCase struct {
	make  func(e *trashEnv, t *testing.T) (int64, string)
	route func(e *trashEnv, t *testing.T, id int64) string
	// list は一覧の API（削除すると名前が本文から消え、戻すと出る）
	list string
	// owned は、完全削除で一緒に消える持ち物の件数（? に ID）
	owned string
	// files は、完全削除で消えるファイル（完全削除の前に読む）
	files func(e *trashEnv, t *testing.T, id int64) []string
}

func routeOf(format string) func(*trashEnv, *testing.T, int64) string {
	return func(_ *trashEnv, _ *testing.T, id int64) string { return fmt.Sprintf(format, id) }
}

// versionedRoute は、版つきの削除の経路（?version= に、いまの版）。
func versionedRoute(format, table string) func(*trashEnv, *testing.T, int64) string {
	return func(e *trashEnv, t *testing.T, id int64) string {
		return fmt.Sprintf(format+"?version=%d", id, e.one(t, `SELECT version FROM `+table+` WHERE id = ?`, id))
	}
}

// childRoute は、親の ID を含む削除の経路。
func childRoute(format, parentQuery string) func(*trashEnv, *testing.T, int64) string {
	return func(e *trashEnv, t *testing.T, id int64) string {
		return fmt.Sprintf(format, e.one(t, parentQuery, id), id)
	}
}

var trashCases = map[string]trashCase{
	trash.KindCustomer: {make: (*trashEnv).customer, route: routeOf("/api/customers/%d"), list: "/api/customers",
		owned: `SELECT COUNT(*) FROM customer_contact WHERE customer_id = ?`},
	trash.KindCustomerContact: {make: (*trashEnv).contact,
		route: childRoute("/api/customers/%d/contacts/%d", `SELECT customer_id FROM customer_contact WHERE id = ?`)},
	trash.KindEmployee:      {make: (*trashEnv).employee, route: routeOf("/api/employees/%d"), list: "/api/employees"},
	trash.KindDepartment:    {make: (*trashEnv).department, route: routeOf("/api/departments/%d"), list: "/api/departments"},
	trash.KindUser:          {make: (*trashEnv).user, route: routeOf("/api/users/%d"), list: "/api/users"},
	trash.KindScheduleEvent: {make: (*trashEnv).event, route: routeOf("/api/schedule/events/%d")},
	trash.KindRoom:          {make: (*trashEnv).room, route: routeOf("/api/rooms/%d"), list: "/api/rooms"},
	trash.KindBoardPost:     {make: (*trashEnv).post, route: routeOf("/api/board/posts/%d"), list: "/api/board/posts"},
	trash.KindProject: {make: (*trashEnv).projectWithTask, route: routeOf("/api/projects/%d"), list: "/api/projects",
		owned: `SELECT COUNT(*) FROM process_task WHERE project_id = ?`},
	trash.KindTask: {make: (*trashEnv).taskCase,
		route: childRoute("/api/projects/%d/tasks/%d", `SELECT project_id FROM process_task WHERE id = ?`)},
	trash.KindWorkLog: {make: (*trashEnv).workLog, route: routeOf("/api/work-logs/%d")},
	trash.KindCostEntry: {make: (*trashEnv).costEntry,
		route: childRoute("/api/projects/%d/cost-entries/%d", `SELECT project_id FROM cost_entry WHERE id = ?`)},
	trash.KindLaborRate: {make: (*trashEnv).laborRate, route: routeOf("/api/cost/rates/%d")},
	trash.KindExpense:   {make: (*trashEnv).expense, route: routeOf("/api/expenses/%d"), list: "/api/expenses"},
	trash.KindEquipment: {make: (*trashEnv).equipment, route: routeOf("/api/equipment/%d"), list: "/api/equipment"},
	trash.KindVehicle:   {make: (*trashEnv).vehicle, route: routeOf("/api/vehicles/%d"), list: "/api/vehicles"},
	trash.KindVehicleLog: {make: (*trashEnv).vehicleLog,
		route: childRoute("/api/vehicles/%d/logs/%d", `SELECT vehicle_id FROM vehicle_log WHERE id = ?`)},
	trash.KindClaim: {make: (*trashEnv).claim, route: routeOf("/api/claims/%d"), list: "/api/claims"},
	trash.KindDocument: {make: (*trashEnv).document, route: versionedRoute("/api/documents/%d", "document"),
		owned: `SELECT COUNT(*) FROM document_version WHERE document_id = ?`, files: (*trashEnv).documentFiles},
	trash.KindDocumentFolder:   {make: (*trashEnv).folder, route: versionedRoute("/api/document-folders/%d", "document_folder")},
	trash.KindDocumentCategory: {make: (*trashEnv).docCategory, route: versionedRoute("/api/document-categories/%d", "document_category")},
	trash.KindLink:             {make: (*trashEnv).link, route: versionedRoute("/api/links/%d", "link")},
	trash.KindLinkCategory:     {make: (*trashEnv).linkCategory, route: versionedRoute("/api/link-categories/%d", "link_category")},
	trash.KindAttachment:       {make: (*trashEnv).attachment, route: routeOf("/api/attachments/%d"), files: (*trashEnv).attachmentFiles},
	trash.KindApprovalRoute:    {make: (*trashEnv).approvalRoute, route: routeOf("/api/approval-routes/%d"), list: "/api/approval-routes"},
	trash.KindElectronicTransaction: {make: (*trashEnv).etrans, route: routeOf("/api/etrans/%d"),
		owned: `SELECT COUNT(*) FROM electronic_transaction_file WHERE etrans_id = ?`, files: (*trashEnv).etransFiles},
}

func (e *trashEnv) customer(t *testing.T) (int64, string) {
	t.Helper()
	n := e.next()
	name := fmt.Sprintf("ごみ箱商事%03d", n)
	id := e.insert(t, `INSERT INTO customer (code, name, created_at, updated_at) VALUES (?, ?, ?, ?)`, fmt.Sprintf("TC%03d", n), name, trashNow(), trashNow())
	e.insert(t, `INSERT INTO customer_contact (customer_id, name, created_at, updated_at) VALUES (?, ?, ?, ?)`, id, fmt.Sprintf("担当%03d", n), trashNow(), trashNow())
	return id, name
}

func (e *trashEnv) contact(t *testing.T) (int64, string) {
	t.Helper()
	cust, _ := e.customer(t)
	return e.one(t, `SELECT id FROM customer_contact WHERE customer_id = ?`, cust), e.text(t, `SELECT name FROM customer_contact WHERE customer_id = ?`, cust)
}

func (e *trashEnv) employee(t *testing.T) (int64, string) {
	t.Helper()
	n := e.next()
	first := fmt.Sprintf("太郎%03d", n)
	return testfixture.Employee(t, e.h.db, fmt.Sprintf("T%03d", n), "削除", first, e.dept), first
}

func (e *trashEnv) department(t *testing.T) (int64, string) {
	t.Helper()
	n := e.next()
	name := fmt.Sprintf("削除部%03d", n)
	return testfixture.Department(t, e.h.db, fmt.Sprintf("TD%03d", n), name, 0), name
}

func (e *trashEnv) user(t *testing.T) (int64, string) {
	t.Helper()
	n := e.next()
	emp := testfixture.Employee(t, e.h.db, fmt.Sprintf("U%03d", n), "利用", fmt.Sprintf("者%03d", n), e.dept)
	name := fmt.Sprintf("消す人%03d", n)
	return testfixture.User(t, e.h.db, fmt.Sprintf("trash%03d", n), name, emp, "viewer"), name
}

func (e *trashEnv) event(t *testing.T) (int64, string) {
	t.Helper()
	n := e.next()
	title := fmt.Sprintf("ごみ箱の打合せ%03d", n)
	start := time.Date(2026, 10, 1, 1, 0, 0, 0, time.UTC).Add(time.Duration(n) * 24 * time.Hour)
	id := e.insert(t, `INSERT INTO schedule_event (title, start_at, end_at, scope, owner_employee_id, created_by, created_at, updated_at)
        VALUES (?, ?, ?, 'personal', ?, ?, ?, ?)`, title, timeutil.Format(start), timeutil.Format(start.Add(time.Hour)), e.adminEmp, e.adminID, trashNow(), trashNow())
	return id, title
}

func (e *trashEnv) room(t *testing.T) (int64, string) {
	t.Helper()
	name := fmt.Sprintf("会議室%03d", e.next())
	return e.insert(t, `INSERT INTO room (name, created_at, updated_at) VALUES (?, ?, ?)`, name, trashNow(), trashNow()), name
}

func (e *trashEnv) post(t *testing.T) (int64, string) {
	t.Helper()
	title := fmt.Sprintf("お知らせ%03d", e.next())
	return e.insert(t, `INSERT INTO board_post (title, author_user_id, status, category, created_at, updated_at) VALUES (?, ?, 'published', 'info', ?, ?)`,
		title, e.adminID, trashNow(), trashNow()), title
}

func (e *trashEnv) project(t *testing.T) int64 {
	t.Helper()
	n := e.next()
	return e.insert(t, `INSERT INTO project (project_no, name, created_at, updated_at) VALUES (?, ?, ?, ?)`,
		fmt.Sprintf("P-T%03d", n), fmt.Sprintf("ごみ箱工事%03d", n), trashNow(), trashNow())
}

func (e *trashEnv) task(t *testing.T, project int64) (int64, string) {
	t.Helper()
	name := fmt.Sprintf("段取り%03d", e.next())
	return e.insert(t, `INSERT INTO process_task (project_id, name, planned_start_on, planned_end_on, created_at, updated_at)
        VALUES (?, ?, '2026-10-01', '2026-10-05', ?, ?)`, project, name, trashNow(), trashNow()), name
}

func (e *trashEnv) projectWithTask(t *testing.T) (int64, string) {
	t.Helper()
	pid := e.project(t)
	e.task(t, pid)
	return pid, e.text(t, `SELECT name FROM project WHERE id = ?`, pid)
}

func (e *trashEnv) taskCase(t *testing.T) (int64, string) {
	t.Helper()
	return e.task(t, e.project(t))
}

func (e *trashEnv) workLog(t *testing.T) (int64, string) {
	t.Helper()
	pid := e.project(t)
	return e.insert(t, `INSERT INTO work_log (employee_id, work_date, project_id, minutes, created_at) VALUES (?, '2026-09-10', ?, 90, ?)`,
		e.adminEmp, pid, trashNow()), ""
}

func (e *trashEnv) costEntry(t *testing.T) (int64, string) {
	t.Helper()
	pid := e.project(t)
	desc := fmt.Sprintf("材料費%03d", e.next())
	return e.insert(t, `INSERT INTO cost_entry (project_id, spent_on, category, description, amount, created_at) VALUES (?, '2026-09-10', 'material', ?, 1200, ?)`,
		pid, desc, trashNow()), desc
}

func (e *trashEnv) laborRate(t *testing.T) (int64, string) {
	t.Helper()
	emp, _ := e.employee(t)
	return e.insert(t, `INSERT INTO labor_rate (employee_id, effective_from, rate_per_hour, created_at) VALUES (?, '2026-04-01', 2500, ?)`, emp, trashNow()), ""
}

func (e *trashEnv) expense(t *testing.T) (int64, string) {
	t.Helper()
	n := e.next()
	title := fmt.Sprintf("交通費%03d", n)
	return e.insert(t, `INSERT INTO expense_claim (claim_no, employee_id, title, status, created_at, updated_at) VALUES (?, ?, ?, 'draft', ?, ?)`,
		fmt.Sprintf("EX-T%03d", n), e.adminEmp, title, trashNow(), trashNow()), title
}

func (e *trashEnv) equipment(t *testing.T) (int64, string) {
	t.Helper()
	n := e.next()
	name := fmt.Sprintf("脚立%03d", n)
	return e.insert(t, `INSERT INTO equipment (code, name, created_at, updated_at) VALUES (?, ?, ?, ?)`, fmt.Sprintf("EQ-T%03d", n), name, trashNow(), trashNow()), name
}

func (e *trashEnv) vehicle(t *testing.T) (int64, string) {
	t.Helper()
	name := fmt.Sprintf("軽トラ%03d", e.next())
	return e.insert(t, `INSERT INTO vehicle (name, created_at, updated_at) VALUES (?, ?, ?)`, name, trashNow(), trashNow()), name
}

func (e *trashEnv) vehicleLog(t *testing.T) (int64, string) {
	t.Helper()
	vid, _ := e.vehicle(t)
	return e.insert(t, `INSERT INTO vehicle_log (vehicle_id, driven_on, start_km, end_km, created_at) VALUES (?, '2026-09-10', 100, 180, ?)`, vid, trashNow()), ""
}

func (e *trashEnv) claim(t *testing.T) (int64, string) {
	t.Helper()
	n := e.next()
	title := fmt.Sprintf("苦情%03d", n)
	return e.insert(t, `INSERT INTO claim (claim_no, received_on, title, created_at, updated_at) VALUES (?, '2026-09-10', ?, ?, ?)`,
		fmt.Sprintf("CL-T%03d", n), title, trashNow(), trashNow()), title
}

func (e *trashEnv) document(t *testing.T) (int64, string) {
	t.Helper()
	n := e.next()
	title := fmt.Sprintf("手順書%03d", n)
	did := e.insert(t, `INSERT INTO document (title, created_at, updated_at) VALUES (?, ?, ?)`, title, trashNow(), trashNow())
	stored := fmt.Sprintf("trash-test/doc-%03d.pdf", n)
	trashWriteFile(t, filepath.Join(e.cfg().SharedDocumentDir(), filepath.FromSlash(stored)), "%PDF")
	e.insert(t, `INSERT INTO document_version (document_id, version_no, original_name, stored_name, ext, format, content_type, size_bytes, sha256, created_at)
        VALUES (?, 1, 'a.pdf', ?, 'pdf', 'pdf', 'application/pdf', 4, 'x', ?)`, did, stored, trashNow())
	return did, title
}

func (e *trashEnv) documentFiles(t *testing.T, id int64) []string {
	t.Helper()
	rows, err := e.h.db.Read().QueryContext(e.ctx, `SELECT stored_name FROM document_version WHERE document_id = ?`, id)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var s string
		_ = rows.Scan(&s)
		out = append(out, filepath.Join(e.cfg().SharedDocumentDir(), filepath.FromSlash(s)))
	}
	return out
}

func (e *trashEnv) folder(t *testing.T) (int64, string) {
	t.Helper()
	name := fmt.Sprintf("フォルダ%03d", e.next())
	return e.insert(t, `INSERT INTO document_folder (name, created_at, updated_at) VALUES (?, ?, ?)`, name, trashNow(), trashNow()), name
}

func (e *trashEnv) docCategory(t *testing.T) (int64, string) {
	t.Helper()
	name := fmt.Sprintf("資料の種類%03d", e.next())
	return e.insert(t, `INSERT INTO document_category (name, created_at, updated_at) VALUES (?, ?, ?)`, name, trashNow(), trashNow()), name
}

func (e *trashEnv) link(t *testing.T) (int64, string) {
	t.Helper()
	title := fmt.Sprintf("社内のリンク%03d", e.next())
	return e.insert(t, `INSERT INTO link (title, url, created_at, updated_at) VALUES (?, 'https://example.com/trash', ?, ?)`, title, trashNow(), trashNow()), title
}

func (e *trashEnv) linkCategory(t *testing.T) (int64, string) {
	t.Helper()
	name := fmt.Sprintf("リンクの分類%03d", e.next())
	return e.insert(t, `INSERT INTO link_category (name, created_at, updated_at) VALUES (?, ?, ?)`, name, trashNow(), trashNow()), name
}

func (e *trashEnv) attachment(t *testing.T) (int64, string) {
	t.Helper()
	cust, _ := e.customer(t)
	stored := fmt.Sprintf("trash-test/att-%03d.bin", e.next())
	trashWriteFile(t, filepath.Join(e.cfg().AttachmentDir(), filepath.FromSlash(stored)), "file")
	return e.insert(t, `INSERT INTO attachment (owner_type, owner_id, original_name, stored_name, uploaded_at, uploaded_by) VALUES ('customer', ?, 'a.bin', ?, ?, ?)`,
		cust, stored, trashNow(), e.adminID), ""
}

func (e *trashEnv) attachmentFiles(t *testing.T, id int64) []string {
	t.Helper()
	return []string{filepath.Join(e.cfg().AttachmentDir(), filepath.FromSlash(e.text(t, `SELECT stored_name FROM attachment WHERE id = ?`, id)))}
}

// etrans は、電子取引データを 1 件（元ファイルの第 1 版つき）作る。
// 保存期間（電子帳簿保存法 7 条）が過ぎるまでは完全には削除できないため、
// 一連のふるまいを確かめられるように、保存期間の過ぎたものを作る。
func (e *trashEnv) etrans(t *testing.T) (int64, string) {
	t.Helper()
	n := e.next()
	title := fmt.Sprintf("電子取引%03d", n)
	id := e.insert(t, `INSERT INTO electronic_transaction
        (doc_type, direction, transacted_on, amount, counterparty, title, retention_until,
         registered_at, registered_by, created_at, updated_at)
        VALUES ('invoice', 'received', '2015-04-01', 11000, '取引先商事', ?, '2022-03-31', ?, ?, ?, ?)`,
		title, trashNow(), e.adminID, trashNow(), trashNow())
	stored := fmt.Sprintf("trash-test/etrans-%03d.pdf", n)
	trashWriteFile(t, filepath.Join(e.cfg().SharedDocumentDir(), filepath.FromSlash(stored)), "%PDF")
	// 検査を通っていないファイルは登録できない（trigger）。検査の記録も作る
	scan := e.insert(t, `INSERT INTO file_scan (file_id, channel, verdict, scanned_at) VALUES (?, 'etrans', 'clean', ?)`,
		fmt.Sprintf("trash-etrans-%03d", n), trashNow())
	e.insert(t, `INSERT INTO electronic_transaction_file
        (etrans_id, version_no, stored_name, original_name, content_type, size_bytes, sha256, scan_id, created_at)
        VALUES (?, 1, ?, 'seikyu.pdf', 'application/pdf', 4, 'x', ?, ?)`, id, stored, scan, trashNow())
	e.exec(t, `UPDATE electronic_transaction SET current_version = 1 WHERE id = ?`, id)
	return id, title
}

func (e *trashEnv) etransFiles(t *testing.T, id int64) []string {
	t.Helper()
	return []string{filepath.Join(e.cfg().SharedDocumentDir(),
		filepath.FromSlash(e.text(t, `SELECT stored_name FROM electronic_transaction_file WHERE etrans_id = ?`, id)))}
}

func (e *trashEnv) approvalRoute(t *testing.T) (int64, string) {
	t.Helper()
	// 承認が要る申請の、最後のルートは消せない（既存の決まり）。もう 1 つのルートを残しておく
	if e.one(t, `SELECT COUNT(*) FROM approval_route WHERE target_type = 'expense_request' AND name = '経費の既定のルート'`) == 0 {
		e.insert(t, `INSERT INTO approval_route (target_type, name, created_at, updated_at) VALUES ('expense_request', '経費の既定のルート', ?, ?)`, trashNow(), trashNow())
	}
	name := fmt.Sprintf("経費のルート%03d", e.next())
	return e.insert(t, `INSERT INTO approval_route (target_type, name, created_at, updated_at) VALUES ('expense_request', ?, ?, ?)`, name, trashNow(), trashNow()), name
}

// ---------------------------------------------------------------------------
// 試験
// ---------------------------------------------------------------------------

// 種類の決まり（registry）のごみ箱の種類をすべて、削除 → 一覧から消える → ごみ箱から戻す → 一覧に戻る →
// もう一度削除 → 完全削除（行と持ち物・ファイルが消える）で確かめる。同じ記録の二度目の削除・二度目の戻しは 409。
func TestTrashLifecycleForEveryKind(t *testing.T) {
	e := newTrashEnv(t)
	for _, k := range trash.Default().OfClass(trash.ClassTrash) {
		c, ok := trashCases[k.Key]
		if !ok {
			t.Errorf("%s（%s）: 試験の記録の作り方がありません。種類を足したら、ここにも足してください", k.Key, k.Label)
			continue
		}
		e.lifecycle(t, k, c)
	}
}

func (e *trashEnv) lifecycle(t *testing.T, k *trash.Kind, c trashCase) {
	t.Helper()
	fail := func(format string, args ...any) { t.Errorf(k.Key+": "+format, args...) }
	id, label := c.make(e, t)

	res := e.admin.do("DELETE", c.route(e, t, id), map[string]any{"reason": "試験の削除"})
	if res.status != http.StatusOK {
		fail("削除できません: %d %s", res.status, res.errorMessage())
		return
	}
	var del struct {
		Trash struct {
			ID           int64  `json:"id"`
			RestoreUntil string `json:"restore_until"`
		} `json:"trash"`
	}
	res.decode(t, &del)
	if del.Trash.ID == 0 || del.Trash.RestoreUntil == "" {
		fail("削除の応答に、ごみ箱の記録がありません: %s", res.body)
		return
	}
	if !e.deleted(t, k.Table, id) {
		fail("削除したのに、一覧から外れていません（deleted_at）")
	}
	if c.list != "" && label != "" && strings.Contains(string(e.admin.do("GET", c.list, nil).body), label) {
		fail("削除したのに、一覧に出ます（%s）", label)
	}
	var list struct {
		Items []trash.Item `json:"items"`
	}
	e.admin.do("GET", "/api/trash?kind="+k.Key, nil).decode(t, &list)
	if !hasTrashItem(list.Items, del.Trash.ID, "試験の削除") {
		fail("ごみ箱の一覧に、理由つき・戻せる状態で出ません: %+v", list.Items)
	}
	// 同じ記録の二度目の削除は、409（すでにごみ箱にある）
	if r := e.admin.do("DELETE", c.route(e, t, id), nil); r.status != http.StatusConflict || errorCode(t, r) != trash.CodeAlreadyTrashed {
		fail("二度目の削除: %d %s", r.status, r.body)
	}

	if r := e.admin.do("POST", fmt.Sprintf("/api/trash/%d/restore", del.Trash.ID), nil); r.status != http.StatusOK {
		fail("戻せません: %d %s", r.status, r.errorMessage())
		return
	}
	if e.deleted(t, k.Table, id) {
		fail("戻したのに、消えたままです")
	}
	if c.list != "" && label != "" && !strings.Contains(string(e.admin.do("GET", c.list, nil).body), label) {
		fail("戻したのに、一覧に出ません（%s）", label)
	}
	if r := e.admin.do("POST", fmt.Sprintf("/api/trash/%d/restore", del.Trash.ID), nil); r.status != http.StatusConflict || errorCode(t, r) != trash.CodeAlreadyRestored {
		fail("二度目の戻し: %d %s", r.status, r.body)
	}

	// 二度目の削除（完全削除に進む前）。種類によっては理由が要る（電子取引データなど）ので、理由を付ける
	tid, err := e.tryDelete(e.admin, c.route(e, t, id), map[string]any{"reason": "試験の削除"})
	if err != nil {
		fail("%v", err)
		return
	}
	var files []string
	if c.files != nil {
		files = c.files(e, t, id)
		for _, f := range files {
			if _, err := os.Stat(f); err != nil {
				fail("完全削除の前にファイルがありません: %v", err)
			}
		}
	}
	job := e.purge(t, []int64{tid}, "job-"+strings.ReplaceAll(k.Key, "_", "-")+"-01")
	if job.State != "done" || job.Purged != 1 {
		fail("完全に削除できません: %+v", job)
		return
	}
	if n := e.one(t, `SELECT COUNT(*) FROM `+k.Table+` WHERE id = ?`, id); n != 0 {
		fail("完全に削除したのに、行が残っています")
	}
	if c.owned != "" {
		if n := e.one(t, c.owned, id); n != 0 {
			fail("完全に削除したのに、持ち物（子）が %d 件残っています", n)
		}
	}
	for _, f := range files {
		if _, err := os.Stat(f); err == nil {
			fail("完全に削除したのに、ファイルが残っています: %s", f)
		}
	}
	if st := e.text(t, `SELECT state FROM trash_item WHERE id = ?`, tid); st != trash.StatePurged {
		fail("ごみ箱の記録の状態: %s", st)
	}
}

// 関連データがあるもの・確定した業務データは、削除せず、理由と代わりの手続きを返す。
func TestTrashRefusesRelatedAndFinalizedRecords(t *testing.T) {
	e := newTrashEnv(t)
	// 社員がいる部署は削除できない。確かめの API も同じく断る
	dept := testfixture.Department(t, e.h.db, "RD", "関連部", 0)
	testfixture.Employee(t, e.h.db, "R001", "所属", "花子", dept)
	if r := e.admin.do("DELETE", fmt.Sprintf("/api/departments/%d", dept), nil); r.status == http.StatusOK {
		t.Fatal("社員がいる部署を削除できました")
	}
	if chk := e.check(t, trash.KindDepartment, dept); chk.CanDelete || chk.Reason == "" {
		t.Errorf("部署の確かめ: %+v", chk)
	}
	if n := e.one(t, `SELECT COUNT(*) FROM trash_item WHERE kind = ? AND record_id = ?`, trash.KindDepartment, dept); n != 0 {
		t.Error("断ったのに、ごみ箱の記録ができました")
	}
	// 消せるお客様は、影響するもの（先方の担当者）を件数つきで出す
	cust, _ := e.customer(t)
	if chk := e.check(t, trash.KindCustomer, cust); !chk.CanDelete || !hasRelated(chk.Related, "担当者", 1) {
		t.Errorf("お客様の確かめ: %+v", chk)
	}

	now := trashNow()
	inv := e.insert(t, `INSERT INTO invoice (invoice_no, customer_id, invoiced_on, status, created_at, updated_at) VALUES ('INV-T001', ?, '2026-09-01', 'issued', ?, ?)`, cust, now, now)
	quote := e.insert(t, `INSERT INTO quote (quote_no, customer_id, subject, quoted_on, status, created_at, updated_at) VALUES ('Q-T001', ?, '見積', '2026-09-01', 'confirmed', ?, ?)`, cust, now, now)
	order := e.insert(t, `INSERT INTO sales_order (order_no, customer_id, subject, ordered_on, status, created_at, updated_at) VALUES ('O-T001', ?, '受注', '2026-09-01', 'delivered', ?, ?)`, cust, now, now)
	exp := e.insert(t, `INSERT INTO expense_claim (claim_no, employee_id, title, status, created_at, updated_at) VALUES ('EX-P001', ?, '出張', 'paid', ?, ?)`, e.adminEmp, now, now)
	item := e.insert(t, `INSERT INTO item (code, name, created_at, updated_at) VALUES ('IT-T001', '部品', ?, ?)`, now, now)
	adj := e.insert(t, `INSERT INTO stock_adjustment (item_id, counted_milli, system_milli, counted_on, reason, requested_by, status, created_at) VALUES (?, 5000, 6000, '2026-09-01', '棚卸', ?, 'applied', ?)`, item, e.adminID, now)
	month := e.insert(t, `INSERT INTO attendance_month (employee_id, period, period_from, period_to, status) VALUES (?, '2026-08', '2026-08-01', '2026-08-31', 'closed')`, e.adminEmp)
	req := e.insert(t, `INSERT INTO approval_request (target_type, target_id, requester_user_id, title, status, created_at, updated_at) VALUES ('expense_request', ?, ?, '出張の経費', 'approved', ?, ?)`, exp, e.adminID, now, now)
	for _, c := range []struct {
		kind        string
		id          int64
		reason, alt string
	}{
		{"invoice", inv, "発行済みの請求書", "請求書を取り消す"},
		{"quote", quote, "確定した見積", "改訂版を作る"},
		{"sales_order", order, "納品した受注", "納品を取り消してから"},
		{trash.KindExpense, exp, "精算済みの経費", "精算を取り消す"},
		{"stock_adjustment", adj, "反映した棚卸の調整", "棚卸の調整を申請する"},
		{"attendance_month", month, "締めた月", "締めを解除して"},
		{"approval_request", req, "承認済みの申請", "元の手続きで取り消す"},
	} {
		chk := e.check(t, c.kind, c.id)
		if chk.CanDelete || !strings.Contains(chk.Reason, c.reason) || !hasAlternative(chk.Alternatives, c.alt) {
			t.Errorf("%s: 確かめの結果: %+v", c.kind, chk)
		}
	}
	// 精算済みの経費は、削除の経路でも断る（ごみ箱に入れない）
	if r := e.admin.do("DELETE", fmt.Sprintf("/api/expenses/%d", exp), nil); r.status == http.StatusOK {
		t.Error("精算済みの経費を削除できました")
	}
	if n := e.one(t, `SELECT COUNT(*) FROM trash_item WHERE kind = ? AND record_id = ?`, trash.KindExpense, exp); n != 0 {
		t.Error("精算済みの経費のごみ箱の記録ができました")
	}
	// 取消・削除不可の種類は、まとめての削除でも残る
	var pv struct {
		ToDelete   []json0 `json:"to_delete"`
		WillRemain []json0 `json:"will_remain"`
	}
	e.admin.do("POST", "/api/trash/bulk-check", map[string]any{"items": []map[string]any{{"kind": "invoice", "id": inv}}}).decode(t, &pv)
	if len(pv.ToDelete) != 0 || len(pv.WillRemain) != 1 {
		t.Errorf("請求書のまとめての削除の確かめ: %+v", pv)
	}
}

type json0 struct {
	Kind   string `json:"kind"`
	ID     int64  `json:"id"`
	Reason string `json:"reason"`
}

// ごみ箱に入れたあとで、ほかのデータから参照されたものは、完全には消さずに残し、理由を出す。
func TestTrashPurgeKeepsItemsThatOthersStillUse(t *testing.T) {
	e := newTrashEnv(t)
	cust, _ := e.customer(t)
	tid := e.deleteOK(t, e.admin, fmt.Sprintf("/api/customers/%d", cust), nil)
	e.insert(t, `INSERT INTO project (project_no, name, customer_id, created_at, updated_at) VALUES ('P-REF1', '参照する案件', ?, ?, ?)`, cust, trashNow(), trashNow())
	job := e.purge(t, []int64{tid}, "job-blocked-0001")
	if job.State != "done" || job.Purged != 0 || job.Blocked != 1 {
		t.Fatalf("処理の結果: %+v", job)
	}
	if n := e.one(t, `SELECT COUNT(*) FROM customer WHERE id = ?`, cust); n != 1 {
		t.Fatal("参照されているお客様を消しました")
	}
	if st, why := e.text(t, `SELECT state FROM trash_item WHERE id = ?`, tid), e.text(t, `SELECT blocked_reason FROM trash_item WHERE id = ?`, tid); st != trash.StateTrashed || !strings.Contains(why, "案件") {
		t.Errorf("残した理由: %s %q", st, why)
	}
	var list struct {
		Items []trash.Item `json:"items"`
	}
	e.admin.do("GET", "/api/trash?blocked=1", nil).decode(t, &list)
	if len(list.Items) != 1 || list.Items[0].ID != tid || list.Items[0].BlockedReason == "" {
		t.Errorf("残っている理由のあるものの一覧: %+v", list.Items)
	}
}

// 完全削除の途中で止まっても、1 件ずつの取引のため、中途半端に消えたものは無い。同じ処理 ID で送り直すと、続きから消す。
func TestTrashPurgeResumesWithTheSameJobID(t *testing.T) {
	e := newTrashEnv(t)
	var custs, ids []int64
	for i := 0; i < 3; i++ {
		cust, _ := e.customer(t)
		custs = append(custs, cust)
		ids = append(ids, e.deleteOK(t, e.admin, fmt.Sprintf("/api/customers/%d", cust), nil))
	}
	trash.SetFailAfterForTest(t, 1)
	job := e.purge(t, ids, "job-resume-0001")
	if job.State != "failed" || job.Purged != 1 || job.Pending != 2 {
		t.Fatalf("途中で止めた処理: %+v", job)
	}
	gone := 0
	for _, cust := range custs {
		rows, contacts := e.one(t, `SELECT COUNT(*) FROM customer WHERE id = ?`, cust), e.one(t, `SELECT COUNT(*) FROM customer_contact WHERE customer_id = ?`, cust)
		switch {
		case rows == 0 && contacts == 0:
			gone++
		case rows == 1 && contacts == 1:
		default:
			t.Errorf("お客様 %d が中途半端に消えています（行 %d・担当者 %d）", cust, rows, contacts)
		}
	}
	if gone != 1 {
		t.Errorf("消えたお客様: %d 件（1 件のはず）", gone)
	}
	// 同じ処理 ID を、別のものに使うと断る
	if r := e.admin.do("POST", "/api/trash/purge", map[string]any{"ids": ids[:1], "confirm_text": trashCompany, "job_id": "job-resume-0001"}); r.status != http.StatusConflict {
		t.Errorf("同じ処理 ID で別のものを消そうとしました: %d", r.status)
	}
	trash.ClearFailAfterForTest(t)
	job = e.purge(t, ids, "job-resume-0001")
	if job.State != "done" || job.Purged != 3 || job.Pending != 0 {
		t.Fatalf("続きから消した処理: %+v", job)
	}
	for _, cust := range custs {
		if n := e.one(t, `SELECT COUNT(*) FROM customer WHERE id = ?`, cust); n != 0 {
			t.Errorf("お客様 %d が残っています", cust)
		}
	}
	// 終わった処理を送り直しても、二度は走らない（結果を返す）
	res := e.admin.do("POST", "/api/trash/purge", map[string]any{"ids": ids, "confirm_text": trashCompany, "job_id": "job-resume-0001"})
	var again trash.Job
	res.decode(t, &again)
	if res.status != http.StatusOK || again.State != "done" || again.Purged != 3 {
		t.Errorf("終わった処理の送り直し: %d %+v", res.status, again)
	}
}

// purgeOne は、削除の経路で削除してから、完全に削除する。
func (e *trashEnv) purgeOne(t *testing.T, route, jobID string) {
	t.Helper()
	tid := e.deleteOK(t, e.admin, route, nil)
	if job := e.purge(t, []int64{tid}, jobID); job.State != "done" || job.Purged != 1 || job.FilesPending != 0 {
		t.Fatalf("完全削除（%s）: %+v", route, job)
	}
}

// 添付ファイル・共有資料の実体は、ほかの記録がまだ使っているあいだは消さない（最後の記録を完全に削除したときに消す）。
func TestTrashPurgeKeepsFilesStillReferenced(t *testing.T) {
	e := newTrashEnv(t)
	// 添付ファイル: 同じ実体を、書き方の違う保存名（./ を含む）で使っている
	a, _ := e.customer(t)
	b, _ := e.customer(t)
	file := filepath.Join(e.cfg().AttachmentDir(), "trash-test", "shared.bin")
	trashWriteFile(t, file, "shared")
	att := func(owner int64, stored string) int64 {
		return e.insert(t, `INSERT INTO attachment (owner_type, owner_id, original_name, stored_name, uploaded_at, uploaded_by) VALUES ('customer', ?, 'a.bin', ?, ?, ?)`,
			owner, stored, trashNow(), e.adminID)
	}
	a1, b1 := att(a, "trash-test/shared.bin"), att(b, "trash-test/./shared.bin")
	e.purgeOne(t, fmt.Sprintf("/api/attachments/%d", a1), "job-file-0001")
	if _, err := os.Stat(file); err != nil {
		t.Fatalf("ほかの添付ファイルが使っている実体を消しました: %v", err)
	}
	e.purgeOne(t, fmt.Sprintf("/api/attachments/%d", b1), "job-file-0002")
	if _, err := os.Stat(file); err == nil {
		t.Error("だれも使わなくなった添付ファイルの実体が残っています")
	}

	// 共有資料: 2 つの資料の版が、同じ実体を使っている
	doc := filepath.Join(e.cfg().SharedDocumentDir(), "trash-test", "shared.pdf")
	trashWriteFile(t, doc, "%PDF")
	newDoc := func(title string) int64 {
		id := e.insert(t, `INSERT INTO document (title, created_at, updated_at) VALUES (?, ?, ?)`, title, trashNow(), trashNow())
		e.insert(t, `INSERT INTO document_version (document_id, version_no, original_name, stored_name, ext, format, content_type, size_bytes, sha256, created_at)
            VALUES (?, 1, 'a.pdf', 'trash-test/shared.pdf', 'pdf', 'pdf', 'application/pdf', 4, 'x', ?)`, id, trashNow())
		return id
	}
	d1, d2 := newDoc("共有の手順書 1"), newDoc("共有の手順書 2")
	route := versionedRoute("/api/documents/%d", "document")
	e.purgeOne(t, route(e, t, d1), "job-file-0003")
	if _, err := os.Stat(doc); err != nil {
		t.Fatalf("ほかの資料の版が使っている実体を消しました: %v", err)
	}
	if n := e.one(t, `SELECT COUNT(*) FROM document_version WHERE document_id = ?`, d1); n != 0 {
		t.Errorf("完全に削除した資料の版が %d 件残っています", n)
	}
	e.purgeOne(t, route(e, t, d2), "job-file-0004")
	if _, err := os.Stat(doc); err == nil {
		t.Error("だれも使わなくなった共有資料の実体が残っています")
	}
}

// 権限の無い削除・戻し・完全削除は 403。完全削除は 5 分以内の再認証と会社名が要る。自分で削除したものは、すぐに戻せる。
func TestTrashPermissionsAndReauth(t *testing.T) {
	e := newTrashEnv(t)
	clk := useTestClock(t, time.Now())
	viewer := e.h.userWithRole("viewer1", "viewer", e.dept)
	staff := e.h.userWithRole("staff1", "employee", e.dept)
	cust, _ := e.customer(t)
	if r := viewer.do("DELETE", fmt.Sprintf("/api/customers/%d", cust), nil); r.status != http.StatusForbidden {
		t.Errorf("見るだけの人が削除できました: %d", r.status)
	}
	if r := staff.do("GET", "/api/trash", nil); r.status != http.StatusForbidden {
		t.Errorf("ごみ箱を見る権限の無い人が、ごみ箱を見られました: %d", r.status)
	}
	tid := e.deleteOK(t, e.admin, fmt.Sprintf("/api/customers/%d", cust), nil)
	e.grant(t, "viewer", rbac.PermCustomerRead)
	if r := viewer.do("POST", fmt.Sprintf("/api/trash/%d/restore", tid), nil); r.status != http.StatusForbidden {
		t.Errorf("戻す権限の無い人が戻せました: %d %s", r.status, r.body)
	}
	body := map[string]any{"ids": []int64{tid}, "confirm_text": trashCompany, "job_id": "job-perm-0001"}
	if r := viewer.do("POST", "/api/trash/purge", body); r.status != http.StatusForbidden {
		t.Errorf("完全削除の権限の無い人が完全に削除できました: %d", r.status)
	}
	// 自分で削除したものは、その種類の削除の権限があれば、ごみ箱を見る権限が無くても戻せる（削除の直後の「元に戻す」）
	staffEmp := e.one(t, `SELECT employee_id FROM app_user WHERE login_id = 'staff1'`)
	exp := e.insert(t, `INSERT INTO expense_claim (claim_no, employee_id, title, status, created_at, updated_at) VALUES ('EX-S001', ?, '文具', 'draft', ?, ?)`, staffEmp, trashNow(), trashNow())
	own := e.deleteOK(t, staff, fmt.Sprintf("/api/expenses/%d", exp), nil)
	if r := staff.do("POST", fmt.Sprintf("/api/trash/%d/restore", own), nil); r.status != http.StatusOK {
		t.Errorf("自分で削除した経費を戻せません: %d %s", r.status, r.errorMessage())
	}

	// 再認証が無ければ 403 reauth_required
	if r := e.admin.do("POST", "/api/trash/purge", body); r.status != http.StatusForbidden || errorCode(t, r) != "reauth_required" {
		t.Fatalf("再認証なしの完全削除: %d %s", r.status, r.body)
	}
	var st struct {
		Fresh bool `json:"fresh"`
	}
	if e.admin.do("GET", "/api/auth/reauth", nil).decode(t, &st); st.Fresh {
		t.Error("再認証の前なのに、確かめ済みになっています")
	}
	if r := e.admin.do("POST", "/api/auth/reauth", map[string]any{"password": "wrong-password"}); r.status != http.StatusUnauthorized {
		t.Errorf("違うパスワードの再認証: %d", r.status)
	}
	e.reauth(t, e.admin, adminPassword)
	if e.admin.do("GET", "/api/auth/reauth", nil).decode(t, &st); !st.Fresh {
		t.Error("再認証したのに、確かめ済みになっていません")
	}
	// 会社名が違えば断る
	if r := e.admin.do("POST", "/api/trash/purge", map[string]any{"ids": []int64{tid}, "confirm_text": "テスト", "job_id": "job-perm-0001"}); r.status != http.StatusUnprocessableEntity {
		t.Errorf("会社名が違うのに完全に削除しようとしました: %d", r.status)
	}
	if r := e.admin.do("POST", "/api/trash/purge", body); r.status != http.StatusAccepted && r.status != http.StatusOK {
		t.Fatalf("再認証のあとの完全削除: %d %s", r.status, r.errorMessage())
	}
	e.h.srv.WaitTrashJobs()
	// 5 分を過ぎると、もう一度求める
	clk.Advance(5*time.Minute + time.Second)
	cust2, _ := e.customer(t)
	tid2 := e.deleteOK(t, e.admin, fmt.Sprintf("/api/customers/%d", cust2), nil)
	r := e.admin.do("POST", "/api/trash/purge", map[string]any{"ids": []int64{tid2}, "confirm_text": trashCompany, "job_id": "job-perm-0002"})
	if r.status != http.StatusForbidden || errorCode(t, r) != "reauth_required" {
		t.Errorf("5 分を過ぎた再認証で完全に削除できました: %d %s", r.status, r.body)
	}
	if e.admin.do("GET", "/api/auth/reauth", nil).decode(t, &st); st.Fresh {
		t.Error("5 分を過ぎたのに、確かめ済みのままです")
	}
}

// 再認証の失敗は、ログインの失敗と同じく数えてロックし、操作履歴に残す（パスワードは残さない）。
func TestReauthFailuresAreCountedAndAudited(t *testing.T) {
	h := newHarness(t)
	h.setup()
	clk := useTestClock(t, time.Now())
	admin := h.login("admin", adminPassword)
	// 失敗は「最後に成功したあと」から数える（時刻は秒まで）。ログインの 2 秒あとから間違える
	clk.Advance(2 * time.Second)
	for i := 0; i < 5; i++ {
		if r := admin.do("POST", "/api/auth/reauth", map[string]any{"password": "wrong-password-123"}); r.status != http.StatusUnauthorized {
			t.Fatalf("%d 回目の違うパスワード: %d", i+1, r.status)
		}
	}
	var audits, attempts, leaked int
	_ = h.db.Read().QueryRow(`SELECT COUNT(*) FROM audit_log WHERE action = 'reauth_failure'`).Scan(&audits)
	// 失敗の回数は、認証の記録にまとめて数える（1 分の区切りごと）
	_ = h.db.Read().QueryRow(`SELECT COALESCE(SUM(count), 0) FROM auth_failure WHERE login_id = 'admin'`).Scan(&attempts)
	if audits != 5 || attempts != 5 {
		t.Errorf("失敗の記録: 操作履歴 %d・認証の記録 %d（5 のはず）", audits, attempts)
	}
	if r := admin.do("POST", "/api/auth/reauth", map[string]any{"password": adminPassword}); r.status != http.StatusTooManyRequests {
		t.Errorf("回数を超えたのに、ロックされません: %d", r.status)
	}
	if r := h.newClient().do("POST", "/api/auth/login", map[string]any{"login_id": "admin", "password": adminPassword}); r.status == http.StatusOK {
		t.Error("再認証の失敗でロックされたのに、ログインできました")
	}
	_ = h.db.Read().QueryRow(`SELECT COUNT(*) FROM audit_log WHERE summary LIKE '%wrong-password%' OR detail_json LIKE '%wrong-password%'`).Scan(&leaked)
	if leaked != 0 {
		t.Error("パスワードが操作履歴に残っています")
	}
	// ほかの人の成功は、成功として残る
	other := h.userWithRole("reauth1", "employee", testfixture.Department(t, h.db, "RA", "再認証部", 0))
	if r := other.do("POST", "/api/auth/reauth", map[string]any{"password": testfixture.TestPassword}); r.status != http.StatusOK {
		t.Fatalf("再認証できません: %d %s", r.status, r.errorMessage())
	}
	var ok int
	_ = h.db.Read().QueryRow(`SELECT COUNT(*) FROM audit_log WHERE action = 'reauth_success' AND actor_login_id = 'reauth1'`).Scan(&ok)
	if ok != 1 {
		t.Errorf("再認証の成功の操作履歴: %d", ok)
	}
}

// 管理者の役割には、ごみ箱を見る・戻す・期間の設定だけが入り、完全削除と全消去は、初期ではだれにも入っていない。
func TestTrashDefaultPermissions(t *testing.T) {
	h := newHarness(t)
	h.setup()
	admin := h.login("admin", adminPassword)
	for _, p := range []string{"/api/trash", "/api/trash/settings"} {
		if r := admin.do("GET", p, nil); r.status != http.StatusOK {
			t.Errorf("%s: %d", p, r.status)
		}
	}
	if r := admin.do("POST", "/api/trash/purge", map[string]any{"ids": []int64{1}, "confirm_text": trashCompany, "job_id": "job-default-01"}); r.status != http.StatusForbidden {
		t.Errorf("初期の管理者が完全に削除できました: %d", r.status)
	}
	if r := admin.do("GET", "/api/erase", nil); r.status != http.StatusForbidden {
		t.Errorf("初期の管理者が全消去の画面を使えました: %d", r.status)
	}
	var n int
	_ = h.db.Read().QueryRow(`SELECT COUNT(*) FROM role_permission WHERE permission IN (?, ?)`, rbac.PermTrashPurge, rbac.PermCompanyErase).Scan(&n)
	if n != 0 {
		t.Errorf("完全削除・全消去の権限を持つ役割が %d あります", n)
	}
}

// 戻せる期間は 1〜365 日（0 や範囲の外は断る）。変えると、ごみ箱の中のものの期限も変わり、操作履歴に残る。
func TestTrashRetentionSetting(t *testing.T) {
	e := newTrashEnv(t)
	for _, bad := range []int{0, 366, -1} {
		if r := e.admin.do("PUT", "/api/trash/settings", map[string]any{"retention_days": bad}); r.status != http.StatusUnprocessableEntity {
			t.Errorf("戻せる期間 %d 日を受け付けました: %d", bad, r.status)
		}
	}
	cust, _ := e.customer(t)
	tid := e.deleteOK(t, e.admin, fmt.Sprintf("/api/customers/%d", cust), nil)
	res := e.admin.do("PUT", "/api/trash/settings", map[string]any{"retention_days": 7})
	if res.status != http.StatusOK {
		t.Fatalf("戻せる期間を変えられません: %d %s", res.status, res.errorMessage())
	}
	var out struct {
		UpdatedItems int `json:"updated_items"`
	}
	res.decode(t, &out)
	var st struct {
		RetentionDays int `json:"retention_days"`
	}
	e.admin.do("GET", "/api/trash/settings", nil).decode(t, &st)
	if out.UpdatedItems != 1 || st.RetentionDays != 7 {
		t.Errorf("変えた結果: %+v %+v", out, st)
	}
	deletedAt, err1 := time.Parse(time.RFC3339, e.text(t, `SELECT deleted_at FROM trash_item WHERE id = ?`, tid))
	until, err2 := time.Parse(time.RFC3339, e.text(t, `SELECT restore_until FROM trash_item WHERE id = ?`, tid))
	if err1 != nil || err2 != nil || until.Sub(deletedAt) != 7*24*time.Hour {
		t.Errorf("戻せる期限: %v %v（%v %v）", deletedAt, until, err1, err2)
	}
	if n := e.one(t, `SELECT COUNT(*) FROM audit_log WHERE summary LIKE '%戻せる期間%'`); n == 0 {
		t.Error("戻せる期間を変えたことが、操作履歴に残っていません")
	}
	viewer := e.h.userWithRole("viewer9", "viewer", e.dept)
	if r := viewer.do("PUT", "/api/trash/settings", map[string]any{"retention_days": 10}); r.status != http.StatusForbidden {
		t.Errorf("期間の設定の権限の無い人が変えられました: %d", r.status)
	}
}

// 毎日の片付けは、戻せる期限を過ぎたごみ箱のものだけを完全に消す（関連データが残るものは理由を出して残す。
// この機能の前に論理削除したもの〔ごみ箱の記録が無い〕には触らない）。
func TestTrashAutoPurgeAfterExpiry(t *testing.T) {
	e := newTrashEnv(t)
	expired, _ := e.customer(t)
	kept, _ := e.customer(t)
	legacy, _ := e.customer(t)
	used, _ := e.customer(t)
	tExpired := e.deleteOK(t, e.admin, fmt.Sprintf("/api/customers/%d", expired), nil)
	tKept := e.deleteOK(t, e.admin, fmt.Sprintf("/api/customers/%d", kept), nil)
	tUsed := e.deleteOK(t, e.admin, fmt.Sprintf("/api/customers/%d", used), nil)
	e.exec(t, `UPDATE customer SET deleted_at = ? WHERE id = ?`, trashNow(), legacy)
	e.insert(t, `INSERT INTO project (project_no, name, customer_id, created_at, updated_at) VALUES ('P-AUTO1', '参照する案件', ?, ?, ?)`, used, trashNow(), trashNow())
	e.exec(t, `UPDATE trash_item SET restore_until = ? WHERE id IN (?, ?)`, timeutil.Format(timeutil.Now().Add(-time.Hour)), tExpired, tUsed)

	job, err := e.h.srv.RunTrashAutoPurge(e.ctx)
	if err != nil || job == nil {
		t.Fatalf("毎日の片付け: %+v %v", job, err)
	}
	if job.Purged != 1 || job.Blocked != 1 {
		t.Errorf("毎日の片付けの結果: %+v", job)
	}
	if n := e.one(t, `SELECT COUNT(*) FROM customer WHERE id = ?`, expired); n != 0 {
		t.Error("期限を過ぎたものが残っています")
	}
	if n, st := e.one(t, `SELECT COUNT(*) FROM customer WHERE id = ?`, kept), e.text(t, `SELECT state FROM trash_item WHERE id = ?`, tKept); n != 1 || st != trash.StateTrashed {
		t.Error("期限の前のものを消しました")
	}
	if n := e.one(t, `SELECT COUNT(*) FROM customer WHERE id = ?`, legacy); n != 1 {
		t.Error("ごみ箱の記録の無い（前に論理削除した）ものを消しました")
	}
	if n, why := e.one(t, `SELECT COUNT(*) FROM customer WHERE id = ?`, used), e.text(t, `SELECT blocked_reason FROM trash_item WHERE id = ?`, tUsed); n != 1 || why == "" {
		t.Errorf("参照されているものの扱い: 行 %d・理由 %q", n, why)
	}
}

// まとめての削除は、確かめた内容（消すもの・残るもの・影響するもの）のまま行い、確かめたあとに変わっていれば止める。
func TestTrashBulkDeletesExactlyWhatWasPreviewed(t *testing.T) {
	e := newTrashEnv(t)
	cust, _ := e.customer(t)
	dept := testfixture.Department(t, e.h.db, "BK", "まとめ部", 0)
	testfixture.Employee(t, e.h.db, "B001", "所属", "次郎", dept)
	items := []map[string]any{{"kind": trash.KindCustomer, "id": cust}, {"kind": trash.KindDepartment, "id": dept}}
	type preview struct {
		Token      string          `json:"token"`
		ToDelete   []json0         `json:"to_delete"`
		WillRemain []json0         `json:"will_remain"`
		Affected   []trash.Related `json:"affected"`
	}
	var pv preview
	e.admin.do("POST", "/api/trash/bulk-check", map[string]any{"items": items}).decode(t, &pv)
	if pv.Token == "" || len(pv.ToDelete) != 1 || pv.ToDelete[0].ID != cust || len(pv.WillRemain) != 1 || pv.WillRemain[0].Reason == "" {
		t.Fatalf("確かめ: %+v", pv)
	}
	if !hasRelated(pv.Affected, "担当者", 1) {
		t.Errorf("影響するもの: %+v", pv.Affected)
	}
	e.exec(t, `UPDATE customer SET name = name || '（改）' WHERE id = ?`, cust)
	if r := e.admin.do("POST", "/api/trash/bulk", map[string]any{"items": items, "token": pv.Token}); r.status != http.StatusConflict || errorCode(t, r) != "bulk_changed" {
		t.Fatalf("確かめたあとに変わったのに止まりません: %d %s", r.status, r.body)
	}
	if e.deleted(t, "customer", cust) {
		t.Fatal("止めたのに削除しました")
	}
	e.admin.do("POST", "/api/trash/bulk-check", map[string]any{"items": items}).decode(t, &pv)
	res := e.admin.do("POST", "/api/trash/bulk", map[string]any{"items": items, "token": pv.Token, "reason": "まとめて片付け"})
	if res.status != http.StatusOK {
		t.Fatalf("まとめて削除できません: %d %s", res.status, res.errorMessage())
	}
	var done struct {
		Deleted []struct {
			TrashItemID int64 `json:"trash_item_id"`
		} `json:"deleted"`
		Remained []json0 `json:"remained"`
	}
	res.decode(t, &done)
	if len(done.Deleted) != 1 || len(done.Remained) != 1 || e.text(t, `SELECT reason FROM trash_item WHERE id = ?`, done.Deleted[0].TrashItemID) != "まとめて片付け" {
		t.Errorf("まとめての削除の結果: %+v", done)
	}
	if !e.deleted(t, "customer", cust) || e.deleted(t, "department", dept) {
		t.Error("まとめての削除で、確かめた内容と違うものを消しました")
	}
}
