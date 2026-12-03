package server_test

import (
	"context"
	"encoding/base64"
	"net/http"
	"strings"
	"testing"

	"gyomu/app/internal/modules"
	"gyomu/app/internal/rbac"
	"gyomu/app/internal/testfixture"
	"gyomu/app/internal/timeutil"
)

// 給与・会計ソフト連携を HTTP で確かめる:
// 機能を止めたら API にも出ない・権限が要る・会計は「全社」の人だけ・
// 給与の書き出しは勤怠を見られる範囲だけ（部署の外の人を出さない。R-25）。

type integEnv struct {
	h         *harness
	admin     *client
	salesDept int64
	makeDept  int64
}

func newIntegEnv(t *testing.T) *integEnv {
	t.Helper()
	h := newHarness(t)
	h.setup()
	ctx := context.Background()
	// 給与・会計ソフト連携は、いまは出さない機能（modules.retired。2026-09-17・持ち主の決め）。
	// **型・表・口・権限・画面は残してあり、この試験もそのまま残す**（戻すときに動くことを確かめ続けるため）。
	// 出さない機能は Enable が断るので、この試験でだけ印を外してから有効にする
	// modules.Enable は、出さない機能をはっきり断る。ここでは DB を直に書いて有効にする
	if _, err := h.db.Write().ExecContext(ctx,
		`UPDATE module SET is_obsolete = 0, enabled = 1 WHERE id = ?`, modules.Integration); err != nil {
		t.Fatal(err)
	}
	e := &integEnv{h: h, admin: h.login("admin", adminPassword)}
	e.salesDept = testfixture.Department(t, h.db, "SALES", "営業部", 0)
	e.makeDept = testfixture.Department(t, h.db, "MAKE", "製造部", 0)
	return e
}

// grant は、役割に権限（範囲つき）を足す。
func (e *integEnv) grant(role, scope string, perms ...string) {
	e.h.t.Helper()
	for _, p := range perms {
		if _, err := e.h.db.Write().ExecContext(context.Background(), `
            INSERT INTO role_permission (role_id, permission, scope)
            SELECT id, ?, ? FROM role WHERE code = ?
            ON CONFLICT(role_id, permission) DO UPDATE SET scope = excluded.scope`, p, scope, role); err != nil {
			e.h.t.Fatal(err)
		}
	}
}

// closedMonth は、締めた月の勤怠を直に作る（勤怠の締めそのものは勤怠の試験で確かめている）。
func (e *integEnv) closedMonth(employeeID int64, period, from, to string, workMinutes int) {
	e.h.t.Helper()
	now := timeutil.NowString()
	if _, err := e.h.db.Write().ExecContext(context.Background(), `
        INSERT INTO attendance_month (employee_id, period, period_from, period_to, status, work_days, work_minutes,
            closed_at, close_count)
        VALUES (?,?,?,?,'closed',20,?,?,1)`, employeeID, period, from, to, workMinutes, now); err != nil {
		e.h.t.Fatal(err)
	}
}

// 機能を止めたら、どの口も 404（module_disabled）を返す。
func TestIntegrationModuleCanBeTurnedOff(t *testing.T) {
	e := newIntegEnv(t)
	mustStatus(t, e.admin.do("GET", "/api/integrations/payroll/meta", nil), http.StatusOK, "給与連携の情報")
	if _, err := modules.Disable(context.Background(), e.h.db, modules.Integration, nil); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{
		"/api/integrations/payroll/meta", "/api/integrations/payroll/templates",
		"/api/integrations/accounting/meta", "/api/integrations/journals",
		"/api/integrations/connections", "/api/integrations/batches",
	} {
		res := e.admin.do("GET", p, nil)
		if res.status != http.StatusNotFound {
			t.Errorf("%s: 止めたのに %d を返しました", p, res.status)
		}
	}
}

// 権限が無い人は、どの口も断られる。
func TestIntegrationNeedsPermission(t *testing.T) {
	e := newIntegEnv(t)
	emp := testfixture.Employee(t, e.h.db, "E100", "田中", "一郎", e.salesDept)
	testfixture.User(t, e.h.db, "staff", "担当", emp)
	staff := e.h.login("staff", testfixture.TestPassword)

	for _, c := range []struct{ method, path string }{
		{"GET", "/api/integrations/payroll/meta"},
		{"GET", "/api/integrations/payroll/templates"},
		{"GET", "/api/integrations/accounting/meta"},
		{"GET", "/api/integrations/journals"},
		{"GET", "/api/integrations/connections"},
		{"GET", "/api/integrations/batches"},
	} {
		res := staff.do(c.method, c.path, nil)
		if res.status != http.StatusForbidden {
			t.Errorf("%s %s: 権限が無いのに %d を返しました", c.method, c.path, res.status)
		}
	}
}

// 会計の口は、その権限の見える範囲が「全社」の人だけが使える（会社全体の数字を扱うため）。
func TestAccountingNeedsWholeCompanyScope(t *testing.T) {
	e := newIntegEnv(t)
	emp := testfixture.Employee(t, e.h.db, "E200", "佐藤", "次郎", e.salesDept)
	testfixture.User(t, e.h.db, "keiri", "経理", emp, "admin")
	e.grant("admin", string(rbac.ScopeDepartment),
		rbac.PermIntegrationJournalRead, rbac.PermIntegrationJournalBuild, rbac.PermIntegrationJournalExport)
	keiri := e.h.login("keiri", testfixture.TestPassword)

	for _, p := range []string{"/api/integrations/accounting/meta", "/api/integrations/journals",
		"/api/integrations/accounting/mappings"} {
		res := keiri.do("GET", p, nil)
		if res.status != http.StatusForbidden {
			t.Errorf("%s: 部署の範囲なのに %d を返しました", p, res.status)
		}
		if !strings.Contains(res.errorMessage(), "全社") {
			t.Errorf("%s: 理由が分かりません: %s", p, res.errorMessage())
		}
	}
	// 範囲を全社にすれば使える
	e.grant("admin", string(rbac.ScopeAll), rbac.PermIntegrationJournalRead)
	keiri2 := e.h.login("keiri", testfixture.TestPassword)
	mustStatus(t, keiri2.do("GET", "/api/integrations/journals", nil), http.StatusOK, "仕訳の候補")
}

// 給与の書き出しは、勤怠を見られる範囲だけを出す（部署の外の人を出さない。R-25）。
func TestPayrollExportRespectsAttendanceScope(t *testing.T) {
	e := newIntegEnv(t)
	sales := testfixture.Employee(t, e.h.db, "E001", "山田", "太郎", e.salesDept)
	maker := testfixture.Employee(t, e.h.db, "E002", "鈴木", "花子", e.makeDept)
	e.closedMonth(sales, "2026-08", "2026-08-01", "2026-08-31", 10200)
	e.closedMonth(maker, "2026-08", "2026-08-01", "2026-08-31", 9600)

	boss := testfixture.Employee(t, e.h.db, "E010", "営業", "部長", e.salesDept)
	testfixture.User(t, e.h.db, "boss", "営業部長", boss, "admin")
	e.grant("admin", string(rbac.ScopeDepartment), rbac.PermIntegrationPayrollExport, rbac.PermAttendanceRead)
	c := e.h.login("boss", testfixture.TestPassword)

	// ひな型は管理者（全社）が作る
	tpl := e.admin.do("POST", "/api/integrations/payroll/templates", map[string]any{
		"name": "汎用", "encoding": "utf8", "delimiter": "comma", "newline": "lf", "header_row": true,
		"time_format": "hhmm", "decimal_places": 2, "date_format": "slash", "month_format": "month_slash",
		"day_decimals": 1, "is_default": true,
		"columns": []map[string]any{
			{"header": "社員コード", "item": "employee_no"},
			{"header": "氏名", "item": "employee_name"},
			{"header": "実労働時間", "item": "work_minutes"},
		},
	})
	if tpl.status != http.StatusOK {
		t.Fatalf("ひな型を作れません: %d %s", tpl.status, tpl.errorMessage())
	}

	res := c.do("POST", "/api/integrations/payroll/preview", map[string]any{"period": "2026-08"})
	if res.status != http.StatusOK {
		t.Fatalf("確認を出せません: %d %s", res.status, res.errorMessage())
	}
	var pv struct {
		Rows []struct {
			EmployeeNo string `json:"employee_no"`
			Exportable bool   `json:"exportable"`
		} `json:"rows"`
		Totals struct {
			Rows int `json:"rows"`
		} `json:"totals"`
	}
	res.decode(t, &pv)
	if pv.Totals.Rows != 1 {
		t.Fatalf("出せる人が %d 人です（営業部の 1 人だけのはず）: %+v", pv.Totals.Rows, pv.Rows)
	}
	for _, r := range pv.Rows {
		if r.EmployeeNo == "E002" {
			t.Error("部署の外の人が出ています")
		}
	}

	dl := c.do("GET", "/api/integrations/payroll/export?period=2026-08", nil)
	if dl.status != http.StatusOK {
		t.Fatalf("書き出せません: %d %s", dl.status, dl.errorMessage())
	}
	body := string(dl.body)
	if !strings.Contains(body, "E001") {
		t.Errorf("営業部の人が入っていません: %q", body)
	}
	if strings.Contains(body, "E002") || strings.Contains(body, "鈴木") {
		t.Errorf("部署の外の人を書き出しました: %q", body)
	}
}

// 締めていない月は書き出せない（締めた月だけを渡す）。
func TestPayrollExportRefusesOpenMonth(t *testing.T) {
	e := newIntegEnv(t)
	testfixture.Employee(t, e.h.db, "E001", "山田", "太郎", e.salesDept)
	tpl := e.admin.do("POST", "/api/integrations/payroll/templates", map[string]any{
		"name": "汎用", "encoding": "utf8", "delimiter": "comma", "newline": "lf", "header_row": true,
		"time_format": "hhmm", "decimal_places": 2, "date_format": "slash", "month_format": "month_slash",
		"day_decimals": 1, "is_default": true,
		"columns": []map[string]any{{"header": "社員コード", "item": "employee_no"}},
	})
	mustStatus(t, tpl, http.StatusOK, "ひな型")

	res := e.admin.do("GET", "/api/integrations/payroll/export?period=2026-08", nil)
	if res.status != http.StatusConflict {
		t.Fatalf("締めていない月を書き出しました: %d %s", res.status, res.errorMessage())
	}
	if !strings.Contains(res.errorMessage(), "締め") {
		t.Errorf("理由が分かりません: %s", res.errorMessage())
	}
}

// サンプル CSV の見出しを読み込むと、ひな型の下書きが返る（保存はしない）。
func TestPayrollSampleHeaders(t *testing.T) {
	e := newIntegEnv(t)
	sample := "Version,従業員識別子,従業員番号,所定労働時間\n2,,E001,8:00\n"
	res := e.admin.do("POST", "/api/integrations/payroll/sample-headers", map[string]any{
		"content_base64": encodeBase64(sample), "name": "自社のひな型"})
	if res.status != http.StatusOK {
		t.Fatalf("見出しを読めません: %d %s", res.status, res.errorMessage())
	}
	var out struct {
		Detected struct {
			Headers   []string `json:"headers"`
			Delimiter string   `json:"delimiter"`
		} `json:"detected"`
		Draft struct {
			Name    string `json:"name"`
			Origin  string `json:"origin"`
			Columns []struct {
				Header string `json:"header"`
				Item   string `json:"item"`
			} `json:"columns"`
		} `json:"draft"`
	}
	res.decode(t, &out)
	if len(out.Detected.Headers) != 4 || out.Detected.Headers[0] != "Version" {
		t.Errorf("見出しが違います: %+v", out.Detected)
	}
	if out.Draft.Origin != "header_import" || out.Draft.Name != "自社のひな型" {
		t.Errorf("下書きが違います: %+v", out.Draft)
	}
	if out.Draft.Columns[2].Item != "employee_no" {
		t.Errorf("従業員番号を割り当てていません: %+v", out.Draft.Columns)
	}
	// 保存はしていない
	list := e.admin.do("GET", "/api/integrations/payroll/templates", nil)
	var tl struct {
		Templates []any `json:"templates"`
	}
	list.decode(t, &tl)
	if len(tl.Templates) != 0 {
		t.Errorf("読み込んだだけで保存しています: %d 件", len(tl.Templates))
	}
}

// 連携の設定は、https でない入口を断り、公式の条件が確かめられていない相手は作らせない。
func TestIntegrationConnectionGuards(t *testing.T) {
	e := newIntegEnv(t)
	res := e.admin.do("POST", "/api/integrations/connections", map[string]any{
		"provider": "freee_hr", "client_id": "c", "redirect_uri": "http://example.test/cb"})
	if res.status != http.StatusUnprocessableEntity {
		t.Errorf("http の戻り先を受け付けました: %d %s", res.status, res.errorMessage())
	}
	res = e.admin.do("POST", "/api/integrations/connections", map[string]any{
		"provider": "mf_payroll", "client_id": "c", "redirect_uri": "https://example.test/cb"})
	if res.status != http.StatusConflict {
		t.Errorf("公式の条件の確認待ちの相手を受け付けました: %d %s", res.status, res.errorMessage())
	}
	// 一覧には、つなげない相手も「確認待ち」として並ぶ
	list := e.admin.do("GET", "/api/integrations/connections", nil)
	mustStatus(t, list, http.StatusOK, "連携の一覧")
	var out struct {
		Providers []struct {
			Code      string `json:"code"`
			Available bool   `json:"available"`
			Status    string `json:"status"`
		} `json:"providers"`
		Notice string `json:"notice"`
	}
	list.decode(t, &out)
	if !strings.Contains(out.Notice, "本物の接続は未確認") {
		t.Errorf("正直な案内が出ていません: %q", out.Notice)
	}
	found := map[string]bool{}
	for _, p := range out.Providers {
		found[p.Code] = p.Available
		if !p.Available && !strings.Contains(p.Status, "確認待ち") {
			t.Errorf("%s の状態が分かりません: %q", p.Code, p.Status)
		}
	}
	for _, code := range []string{"mf_payroll", "yayoi", "bugyo"} {
		if found[code] {
			t.Errorf("%s を「つなげる」としています", code)
		}
	}
	for _, code := range []string{"freee_hr", "freee_accounting", "mf_accounting"} {
		if !found[code] {
			t.Errorf("%s が「つなげる」になっていません", code)
		}
	}
}

func encodeBase64(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }
