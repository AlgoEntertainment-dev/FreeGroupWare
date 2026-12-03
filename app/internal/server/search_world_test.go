package server_test

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"gyomu/app/internal/modules"
	"gyomu/app/internal/testfixture"
	"gyomu/app/internal/timeutil"
)

// ---------------------------------------------------------------------------
// 横断検索の試験の世界: 部署 A・部署 A の配下・部署 B、役割の違う利用者、すべての種類の記録（A と B）
//
// どの記録にも共通の語「横断テスト」と、記録ごとの目印（印<種類の略号><A|B>）を入れる。
// 一般社員の役割は、販売の権限の範囲を「自部署」にする（部署 A の人と部署 B の人で見える伝票が違うように）。
// ---------------------------------------------------------------------------

const commonTerm = "横断テスト"

// worldKinds は、目印の略号と検索の種類。
var worldKinds = map[string]string{
	"cu": "customer", "qt": "quote", "so": "sales_order", "dv": "delivery", "iv": "invoice", "pm": "payment",
	"ap": "approval_request", "nt": "notification", "ev": "schedule_event", "rm": "room", "bp": "board_post",
	"lr": "leave_request", "ac": "attendance_correction", "pj": "project", "pt": "process_task", "wl": "work_log",
	"ce": "cost_entry", "it": "item", "sm": "stock_move", "al": "stock_allocation", "ad": "stock_adjustment",
	"ex": "expense_claim", "eq": "equipment", "ei": "equipment_inspection", "vh": "vehicle", "vl": "vehicle_log",
	"cl": "claim", "dl": "deadline_item", "em": "employee", "dp": "department", "co": "company", "rt": "approval_route",
	"dc": "document", "lk": "link", "at": "attachment", "lg": "audit_log",
	"ba": "backup_archive",
}

func mark(code, label string) string { return "印" + code + label }

type sworld struct {
	t                    *testing.T
	h                    *harness
	deptA, deptA2, deptB int64
	emp                  map[string]int64
	user                 map[string]int64
	c                    map[string]*client
	id                   map[string]map[string]int64
	now                  string
}

func (w *sworld) exec(q string, args ...any) int64 {
	w.t.Helper()
	res, err := w.h.db.Write().ExecContext(context.Background(), q, args...)
	if err != nil {
		w.t.Fatalf("試験のデータを入れられません: %v\n%s", err, q)
	}
	id, _ := res.LastInsertId()
	return id
}

func (w *sworld) set(code, label string, id int64) {
	if w.id[code] == nil {
		w.id[code] = map[string]int64{}
	}
	w.id[code][label] = id
}

func (w *sworld) rec(code, label string) int64 {
	w.t.Helper()
	id, ok := w.id[code][label]
	if !ok {
		w.t.Fatalf("試験のデータ %s%s がありません", code, label)
	}
	return id
}

// enableAllModules は、止められる機能をすべて使うようにする。
//
// いまは出さない機能（modules.Retired。給与・会計ソフト連携など）は、Enable がはっきり断るので飛ばす。
// その機能の口を試す試験は、そこで DB を直に書いて有効にしている（integrations_http_test.go）。
func enableAllModules(t *testing.T, h *harness) {
	t.Helper()
	for _, m := range modules.Registry {
		if m.IsCore || modules.Retired(m.ID) {
			continue
		}
		if _, err := modules.Enable(context.Background(), h.db, m.ID, true, nil); err != nil {
			t.Fatalf("機能 %s を使えるようにできません: %v", m.ID, err)
		}
	}
}

func newSearchWorld(t *testing.T) *sworld {
	t.Helper()
	return newSearchWorldOn(t, newHarness(t))
}

// newSearchWorldOn は、組み立てた親機 h に試験の世界を入れる（復元の試験は、添付・共有資料・社内メールの添付もバックアップに入れる親機を渡す）。
func newSearchWorldOn(t *testing.T, h *harness) *sworld {
	t.Helper()
	h.setup()
	enableAllModules(t, h)
	w := &sworld{t: t, h: h, emp: map[string]int64{}, user: map[string]int64{}, c: map[string]*client{},
		id: map[string]map[string]int64{}, now: timeutil.NowString()}
	// 一般社員の役割は、販売の範囲を「自部署」に
	w.exec(`UPDATE role_permission SET scope = 'department'
        WHERE permission LIKE 'sales.%' AND role_id = (SELECT id FROM role WHERE code = 'employee')`)

	w.deptA = testfixture.Department(t, h.db, "SA", "営業部", 0)
	w.deptA2 = testfixture.Department(t, h.db, "SA2", "営業一課", w.deptA)
	w.deptB = testfixture.Department(t, h.db, "SB", "開発部", 0)
	w.emp["A1"] = testfixture.Employee(t, h.db, "EA1", "青木", "一郎", w.deptA)
	w.emp["A2"] = testfixture.Employee(t, h.db, "EA2", "伊藤", "二郎", w.deptA)
	w.emp["B1"] = testfixture.Employee(t, h.db, "EB1", "上田", "三郎", w.deptB)
	w.emp["V"] = testfixture.Employee(t, h.db, "EV1", "江藤", "四郎", w.deptA)
	w.emp["P"] = testfixture.Employee(t, h.db, "EP1", "小野", "五郎", w.deptA)

	var adminID int64
	if err := h.db.Read().QueryRow(`SELECT id FROM app_user WHERE login_id = 'admin'`).Scan(&adminID); err != nil {
		t.Fatal(err)
	}
	w.user["admin"] = adminID
	w.user["empA"] = testfixture.User(t, h.db, "empA", "青木一郎", w.emp["A1"], "employee")
	w.user["empB"] = testfixture.User(t, h.db, "empB", "上田三郎", w.emp["B1"], "employee")
	w.user["viewerA"] = testfixture.User(t, h.db, "viewerA", "江藤四郎", w.emp["V"], "viewer")
	w.user["approverA"] = testfixture.User(t, h.db, "approverA", "小野五郎", w.emp["P"], "approver")
	w.user["indiv"] = testfixture.User(t, h.db, "indiv", "伊藤二郎", w.emp["A2"], "employee")
	// 人ごとに個別に設定した人（見積は自分の分だけ・社員は自分だけ・共有資料は自部署）
	w.exec(`UPDATE app_user SET access_mode = 'individual' WHERE id = ?`, w.user["indiv"])
	for perm, scope := range map[string]string{
		"core.dashboard:read": "all", "notification.item:read": "self", "approval.request:read": "self", "core.company:read": "all",
		"core.department:read": "all", "attachment.file:read": "self", "sales.quote:read": "self", "sales.customer:read": "self",
		"documents.file:read": "department", "schedule.event:read": "all", "board.post:read": "all", "project.project:read": "all",
		"core.employee:read": "self",
	} {
		w.exec(`INSERT INTO user_permission (user_id, permission, scope, source) VALUES (?, ?, ?, 'chosen')`, w.user["indiv"], perm, scope)
	}

	w.seed()

	w.c["admin"] = h.login("admin", adminPassword)
	for _, login := range []string{"empA", "empB", "viewerA", "approverA", "indiv"} {
		w.c[login] = h.login(login, testfixture.TestPassword)
	}
	return w
}

// seed は、すべての種類の記録（部署 A と部署 B の分）を入れる。
func (w *sworld) seed() {
	now, admin := w.now, w.user["admin"]
	note := func(code, label string) string { return commonTerm + " " + mark(code, label) }
	dept := map[string]int64{"A": w.deptA, "B": w.deptB}
	staff := map[string]int64{"A": w.emp["A1"], "B": w.emp["B1"]}
	userOf := map[string]int64{"A": w.user["empA"], "B": w.user["empB"]}

	// 販売
	w.set("cu", "A", w.exec(`INSERT INTO customer (code, name, name_kana, department_id, staff_employee_id, phone, note, created_at, created_by, updated_at)
        VALUES ('CA01', '青葉商事', 'アオバショウジ', ?, ?, '03-1234-5678', ?, ?, ?, ?)`, w.deptA, staff["A"], note("cu", "A"), now, admin, now))
	w.set("cu", "B", w.exec(`INSERT INTO customer (code, name, name_kana, department_id, staff_employee_id, phone, note, created_at, created_by, updated_at)
        VALUES ('CB01', '白樺工業', 'シラカバコウギョウ', ?, ?, '06-9876-5432', ?, ?, ?, ?)`, w.deptB, staff["B"], note("cu", "B"), now, admin, now))
	total := map[string]int64{"A": 12000, "B": 34000}
	date := map[string]string{"A": "2026-09-01", "B": "2026-08-01"}
	for i, l := range []string{"A", "B"} {
		w.set("qt", l, w.exec(`INSERT INTO quote (quote_no, customer_id, subject, quoted_on, status, staff_employee_id, department_id,
            subtotal, tax_total, total, note, created_at, created_by, updated_at)
            VALUES (?, ?, ?, ?, 'draft', ?, ?, ?, 0, ?, '', ?, ?, ?)`, fmt.Sprintf("Q-900%d", i+1), w.rec("cu", l), note("qt", l)+" 見積",
			date[l], staff[l], dept[l], total[l], total[l], now, admin, now))
		w.exec(`INSERT INTO quote_line (quote_id, line_no, item_name, amount) VALUES (?, 1, 'アルミ部品', ?)`, w.rec("qt", l), total[l])
		w.set("so", l, w.exec(`INSERT INTO sales_order (order_no, customer_id, subject, ordered_on, status, staff_employee_id, department_id,
            total, created_at, created_by, updated_at) VALUES (?, ?, ?, ?, 'open', ?, ?, 50000, ?, ?, ?)`,
			fmt.Sprintf("O-900%d", i+1), w.rec("cu", l), note("so", l), date[l], staff[l], dept[l], now, admin, now))
		w.set("dv", l, w.exec(`INSERT INTO delivery (delivery_no, customer_id, order_id, delivered_on, status, department_id, total, note,
            created_at, created_by, updated_at) VALUES (?, ?, ?, ?, 'issued', ?, 50000, ?, ?, ?, ?)`,
			fmt.Sprintf("D-900%d", i+1), w.rec("cu", l), w.rec("so", l), date[l], dept[l], note("dv", l), now, admin, now))
		w.set("iv", l, w.exec(`INSERT INTO invoice (invoice_no, customer_id, invoiced_on, status, department_id, total, note, created_at,
            created_by, updated_at) VALUES (?, ?, ?, 'issued', ?, 55000, ?, ?, ?, ?)`,
			fmt.Sprintf("I-900%d", i+1), w.rec("cu", l), date[l], dept[l], note("iv", l), now, admin, now))
		w.set("pm", l, w.exec(`INSERT INTO payment (customer_id, paid_on, amount, method, department_id, note, created_at, created_by, updated_at)
            VALUES (?, ?, 55000, 'transfer', ?, ?, ?, ?, ?)`, w.rec("cu", l), date[l], dept[l], note("pm", l), now, admin, now))
	}
	// 個別に設定した人（伊藤。部署 A）が担当の、部署 B の見積（本人の分として見える）
	w.set("qt", "C", w.exec(`INSERT INTO quote (quote_no, customer_id, subject, quoted_on, status, staff_employee_id, department_id,
        total, created_at, created_by, updated_at) VALUES ('Q-9003', ?, ?, '2026-09-02', 'draft', ?, ?, 8000, ?, ?, ?)`,
		w.rec("cu", "B"), note("qt", "C"), w.emp["A2"], w.deptB, now, admin, now))

	// 申請・お知らせ
	w.exec(`INSERT INTO approval_target_type (code, module_id, name, description, enabled, sort_order, created_at, updated_at)
        VALUES ('test_generic', 'core', 'テスト用の申請', '', 1, 999, ?, ?)`, now, now)
	for i, l := range []string{"A", "B"} {
		w.set("ap", l, w.exec(`INSERT INTO approval_request (target_type, target_id, title, amount, status, current_step_no,
            requester_user_id, requester_dept_id, requested_at, created_at, created_by, updated_at)
            VALUES ('test_generic', ?, ?, 3000, 'pending', 1, ?, ?, ?, ?, ?, ?)`, i+1, note("ap", l), userOf[l], dept[l], now, now, userOf[l], now))
		n := w.exec(`INSERT INTO notification (kind, severity, title, body, created_at) VALUES ('system', 'info', ?, '', ?)`, note("nt", l), now)
		w.exec(`INSERT INTO notification_recipient (notification_id, user_id) VALUES (?, ?)`, n, userOf[l])
		w.set("nt", l, n)
	}

	// 予定（A は公開・B は非公開）・会議室（B は使っていない）・掲示板・休暇・勤怠の修正
	w.set("ev", "A", w.exec(`INSERT INTO schedule_event (title, start_at, end_at, scope, owner_employee_id, department_id, location, note,
        is_private, created_by, created_at, updated_at) VALUES (?, '2026-09-10T01:00:00Z', '2026-09-10T02:00:00Z', 'personal', ?, ?, '本社', '', 0, ?, ?, ?)`,
		note("ev", "A"), staff["A"], w.deptA, userOf["A"], now, now))
	w.set("ev", "B", w.exec(`INSERT INTO schedule_event (title, start_at, end_at, scope, owner_employee_id, department_id, location, note,
        is_private, created_by, created_at, updated_at) VALUES (?, '2026-09-11T01:00:00Z', '2026-09-11T02:00:00Z', 'personal', ?, ?, '通院', '', 1, ?, ?, ?)`,
		note("ev", "B")+" 非公開", staff["B"], w.deptB, userOf["B"], now, now))
	w.set("rm", "A", w.exec(`INSERT INTO room (name, capacity, note, is_active, created_at, updated_at) VALUES (?, 8, '', 1, ?, ?)`, note("rm", "A"), now, now))
	w.set("rm", "B", w.exec(`INSERT INTO room (name, capacity, note, is_active, created_at, updated_at) VALUES (?, 4, '', 0, ?, ?)`, note("rm", "B"), now, now))
	var annual int64
	if err := w.h.db.Read().QueryRow(`SELECT id FROM leave_type WHERE code = 'annual'`).Scan(&annual); err != nil {
		w.t.Fatal(err)
	}
	for _, l := range []string{"A", "B"} {
		w.set("bp", l, w.exec(`INSERT INTO board_post (title, body, category, department_id, status, published_at, author_user_id, created_at, updated_at)
            VALUES (?, '本文', 'info', ?, 'published', ?, ?, ?, ?)`, note("bp", l), dept[l], now, userOf[l], now, now))
		w.set("lr", l, w.exec(`INSERT INTO leave_request (employee_id, leave_type_id, start_date, end_date, unit, days_milli, reason, status,
            requested_by, created_at) VALUES (?, ?, '2026-09-20', '2026-09-20', 'full', 1000, ?, 'pending', ?, ?)`,
			staff[l], annual, note("lr", l), userOf[l], now))
		w.set("ac", l, w.exec(`INSERT INTO attendance_correction (employee_id, work_date, reason, kind, status, requested_by, created_at)
            VALUES (?, '2026-09-01', ?, 'request', 'pending', ?, ?)`, staff[l], note("ac", l), userOf[l], now))
	}

	// 案件・工程・作業の記録・直接費・在庫
	for i, l := range []string{"A", "B"} {
		w.set("pj", l, w.exec(`INSERT INTO project (project_no, name, customer_id, manager_employee_id, department_id, status, start_on, note,
            created_at, created_by, updated_at) VALUES (?, ?, ?, ?, ?, 'active', '2026-09-01', '', ?, ?, ?)`,
			fmt.Sprintf("P-900%d", i+1), note("pj", l), w.rec("cu", l), staff[l], dept[l], now, admin, now))
		w.set("wl", l, w.exec(`INSERT INTO work_log (employee_id, work_date, project_id, minutes, note, created_at, created_by)
            VALUES (?, '2026-09-01', ?, 60, ?, ?, ?)`, staff[l], w.rec("pj", l), note("wl", l), now, userOf[l]))
	}
	w.set("pt", "A", w.exec(`INSERT INTO process_task (project_id, name, assignee_employee_id, planned_start_on, planned_end_on, status, note,
        created_at, updated_at) VALUES (?, ?, ?, '2026-09-01', '2026-09-10', 'doing', '', ?, ?)`, w.rec("pj", "A"), note("pt", "A"), staff["A"], now, now))
	w.set("ce", "A", w.exec(`INSERT INTO cost_entry (project_id, spent_on, category, description, amount, note, created_at, created_by)
        VALUES (?, '2026-09-01', 'outsource', ?, 20000, '', ?, ?)`, w.rec("pj", "A"), note("ce", "A"), now, admin))
	w.set("it", "A", w.exec(`INSERT INTO item (code, name, unit, unit_cost, location, note, created_at, updated_at)
        VALUES ('M9001', ?, '個', 100, '倉庫', '', ?, ?)`, note("it", "A"), now, now))
	w.set("sm", "A", w.exec(`INSERT INTO stock_move (item_id, moved_on, kind, quantity_milli, unit_cost, amount, note, created_at, created_by)
        VALUES (?, '2026-09-01', 'receive', 10000, 100, 1000, ?, ?, ?)`, w.rec("it", "A"), note("sm", "A"), now, admin))
	w.set("al", "A", w.exec(`INSERT INTO stock_allocation (item_id, project_id, quantity_milli, status, note, created_at, updated_at)
        VALUES (?, ?, 1000, 'active', ?, ?, ?)`, w.rec("it", "A"), w.rec("pj", "A"), note("al", "A"), now, now))
	w.set("ad", "A", w.exec(`INSERT INTO stock_adjustment (item_id, counted_milli, system_milli, counted_on, reason, status, requested_by, created_at)
        VALUES (?, 9000, 10000, '2026-09-01', ?, 'pending', ?, ?)`, w.rec("it", "A"), note("ad", "A"), admin, now))

	// 経費（明細は下書きのうちに入れてから申請中にする）
	for i, l := range []string{"A", "B"} {
		id := w.exec(`INSERT INTO expense_claim (claim_no, employee_id, title, status, total, note, created_at, created_by, updated_at)
            VALUES (?, ?, ?, 'draft', 3000, '', ?, ?, ?)`, fmt.Sprintf("E-900%d", i+1), staff[l], note("ex", l), now, userOf[l], now)
		w.exec(`INSERT INTO expense_line (claim_id, line_no, spent_on, category, description, amount, tax_rate) VALUES (?, 1, '2026-09-01', 'transport', '電車代', 3000, 10)`, id)
		w.exec(`UPDATE expense_claim SET status = 'pending', submitted_at = ? WHERE id = ?`, now, id)
		w.set("ex", l, id)
	}

	// 備品・車両・クレーム・期限
	w.set("eq", "A", w.exec(`INSERT INTO equipment (code, name, category, location, status, note, created_at, updated_at)
        VALUES ('B9001', ?, '工具', '倉庫', 'available', '', ?, ?)`, note("eq", "A"), now, now))
	w.set("ei", "A", w.exec(`INSERT INTO equipment_inspection (equipment_id, inspected_on, result, note, created_at) VALUES (?, '2026-09-01', 'ok', ?, ?)`,
		w.rec("eq", "A"), note("ei", "A"), now))
	w.set("vh", "A", w.exec(`INSERT INTO vehicle (name, plate_no, is_active, note, created_at, updated_at) VALUES (?, '品川 500 あ 12-34', 1, '', ?, ?)`,
		note("vh", "A"), now, now))
	w.set("vl", "A", w.exec(`INSERT INTO vehicle_log (vehicle_id, employee_id, driven_on, start_km, end_km, purpose, created_at)
        VALUES (?, ?, '2026-09-01', 100, 150, ?, ?)`, w.rec("vh", "A"), staff["A"], note("vl", "A"), now))
	w.set("cl", "A", w.exec(`INSERT INTO claim (claim_no, customer_id, received_on, title, detail, status, created_at, updated_at)
        VALUES ('C-9001', ?, '2026-09-01', ?, '', 'open', ?, ?)`, w.rec("cu", "A"), note("cl", "A"), now, now))
	for _, l := range []string{"A", "B"} {
		w.set("dl", l, w.exec(`INSERT INTO deadline_item (source, source_id, due_on, title, link_path, status, created_at)
            VALUES ('order_due', ?, '2026-09-20', ?, ?, 'open', ?)`, w.rec("so", l), note("dl", l), fmt.Sprintf("/orders/%d", w.rec("so", l)), now))
	}

	// 組織・承認ルート
	w.exec(`UPDATE employee SET position = ? WHERE id = ?`, note("em", "A"), w.emp["A1"])
	w.exec(`UPDATE employee SET position = ? WHERE id = ?`, note("em", "B"), w.emp["B1"])
	w.set("em", "A", w.emp["A1"])
	w.set("em", "B", w.emp["B1"])
	w.set("dp", "A", testfixture.Department(w.t, w.h.db, "SX", note("dp", "A")+"部", 0))
	w.exec(`UPDATE company SET representative = ? WHERE id = 1`, note("co", "A"))
	w.set("co", "A", 1)
	w.set("rt", "A", w.exec(`INSERT INTO approval_route (target_type, name, priority, condition_json, is_active, created_at, updated_at)
        VALUES ('test_generic', ?, 100, '', 1, ?, ?)`, note("rt", "A"), now, now))

	// 共有資料・リンク（部署 A あて・部署 B あて）・添付ファイル（見積 A・B）
	for i, l := range []string{"A", "B"} {
		d := w.exec(`INSERT INTO document (title, description, target_all, current_version, status, created_at, created_by, updated_at)
            VALUES (?, '', 0, 1, 'published', ?, ?, ?)`, note("dc", l), now, admin, now)
		w.exec(`INSERT INTO document_target (document_id, department_id) VALUES (?, ?)`, d, dept[l])
		w.exec(`INSERT INTO document_version (document_id, version_no, original_name, stored_name, ext, format, content_type, size_bytes, sha256, created_at)
            VALUES (?, 1, ?, ?, '.pdf', 'pdf', 'application/pdf', 10, 'x', ?)`, d, fmt.Sprintf("規程%d.pdf", i+1), fmt.Sprintf("s/doc%d.pdf", i+1), now)
		w.set("dc", l, d)
		lk := w.exec(`INSERT INTO link (title, url, description, target_all, enabled, created_at, updated_at) VALUES (?, ?, '', 0, 1, ?, ?)`,
			note("lk", l), fmt.Sprintf("https://example.jp/%d", i+1), now, now)
		w.exec(`INSERT INTO link_target (link_id, department_id) VALUES (?, ?)`, lk, dept[l])
		w.set("lk", l, lk)
		w.set("at", l, w.exec(`INSERT INTO attachment (owner_type, owner_id, original_name, stored_name, ext, size_bytes, content_type, uploaded_by, uploaded_at)
            VALUES ('quote', ?, ?, ?, '.pdf', 10, 'application/pdf', ?, ?)`, w.rec("qt", l), commonTerm+mark("at", l)+".pdf", fmt.Sprintf("at-%s.pdf", l), admin, now))
	}

	// 操作履歴・バックアップの記録
	w.set("lg", "A", w.exec(`INSERT INTO audit_log (occurred_at, action, target_type, summary) VALUES (?, 'update', 'test', ?)`, now, note("lg", "A")))
	w.set("ba", "A", w.exec(`INSERT INTO backup_archive (name, sha256, size_bytes, note, recorded_at) VALUES (?, 'x', 1, '', ?)`,
		"backup-"+note("ba", "A")+".zip", now))

	// 統合で足した種類・決まり（社内メール・予定の代理。search_mail_world_test.go）
	for _, seed := range worldExtraSeeds {
		seed(w)
	}
}

// ---------------------------------------------------------------------------
// 検索の呼び出し
// ---------------------------------------------------------------------------

type searchSeg struct {
	Text string `json:"text"`
	Hit  bool   `json:"hit"`
}

type searchItem struct {
	Kind          string      `json:"kind"`
	ID            int64       `json:"id"`
	Number        string      `json:"number"`
	Title         string      `json:"title"`
	TitleSegments []searchSeg `json:"title_segments"`
	Counterparty  string      `json:"counterparty"`
	Date          string      `json:"date"`
	Status        string      `json:"status"`
	Amount        *int64      `json:"amount"`
	Deleted       bool        `json:"deleted"`
	Link          string      `json:"link"`
	MatchedFields []string    `json:"matched_fields"`
	SnippetField  string      `json:"snippet_field"`
	Snippet       []searchSeg `json:"snippet"`
}

type searchGroup struct {
	Kind   string       `json:"kind"`
	Total  int          `json:"total"`
	Capped bool         `json:"capped"`
	Items  []searchItem `json:"items"`
}

type searchResp struct {
	Terms   []string      `json:"terms"`
	Ignored []string      `json:"ignored_terms"`
	Groups  []searchGroup `json:"groups"`
	Total   int           `json:"total"`
	Index   struct {
		State string `json:"state"`
	} `json:"index"`
}

func (r searchResp) group(kind string) *searchGroup {
	for i := range r.Groups {
		if r.Groups[i].Kind == kind {
			return &r.Groups[i]
		}
	}
	return nil
}

func (r searchResp) has(kind string, id int64) bool {
	if g := r.group(kind); g != nil {
		for _, it := range g.Items {
			if it.ID == id {
				return true
			}
		}
	}
	return false
}

// doSearch は検索する（失敗なら止める）。
func doSearch(t *testing.T, c *client, body map[string]any) searchResp {
	t.Helper()
	res := c.do("POST", "/api/search", body)
	if res.status != http.StatusOK {
		t.Fatalf("検索に失敗しました: %d %s", res.status, res.errorMessage())
	}
	var out searchResp
	res.decode(t, &out)
	return out
}

// allHits は、1 つの種類のすべてのページの結果を集める（件数と実際の件数が合うことも確かめる）。
func allHits(t *testing.T, c *client, q, kind string, filters map[string]any) (map[int64]bool, string) {
	t.Helper()
	hits := map[int64]bool{}
	var body strings.Builder
	total := -1
	for page := 1; page <= 50; page++ {
		req := map[string]any{"q": q, "kinds": []string{kind}, "page": page, "per_page": 50}
		if filters != nil {
			req["filters"] = filters
		}
		res := c.do("POST", "/api/search", req)
		if res.status != http.StatusOK {
			t.Fatalf("%s の検索に失敗しました: %d %s", kind, res.status, res.errorMessage())
		}
		body.Write(res.body)
		var out searchResp
		res.decode(t, &out)
		g := out.group(kind)
		if g == nil {
			break
		}
		total = g.Total
		for _, it := range g.Items {
			hits[it.ID] = true
		}
		if len(g.Items) < 50 {
			break
		}
	}
	if total >= 0 && total != len(hits) {
		t.Errorf("%s: 件数 %d と、ページを送って集めた件数 %d が合いません", kind, total, len(hits))
	}
	return hits, body.String()
}
