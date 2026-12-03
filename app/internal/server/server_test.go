package server_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gyomu/app/internal/approval"
	"gyomu/app/internal/attach"
	"gyomu/app/internal/auth"
	"gyomu/app/internal/backup"
	"gyomu/app/internal/branding"
	"gyomu/app/internal/config"
	"gyomu/app/internal/filescan"
	"gyomu/app/internal/filescan/scantest"
	"gyomu/app/internal/modules"
	"gyomu/app/internal/netguard"
	"gyomu/app/internal/server"
	"gyomu/app/internal/store"
	"gyomu/app/internal/testfixture"
	"gyomu/app/internal/winenv"
)

// ---------------------------------------------------------------------------
// テスト用のサーバーとクライアント
// ---------------------------------------------------------------------------

type harness struct {
	t      *testing.T
	ts     *httptest.Server
	db     *store.DB
	srv    *server.Server
	engine *approval.Engine
	// dataDir は業務データの場所（共有資料のファイルの置き場を確かめる試験で使う）
	dataDir string
	// scanner は受け取るファイルの差し替えの検査器（本物のウイルス対策ソフトを呼ばない。試験ごとに判定を変えられる）
	scanner *scantest.Scanner
	// quarantine は受け取りの隔離の場所（何も残っていないことを確かめる）
	quarantine string
	// backupDir はバックアップの保存先（書庫の中身を確かめる試験で使う）
	backupDir string
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	return newHarnessWith(t, nil)
}

// newHarnessWith は、組み立ての前に Options を変えられる newHarness（試験で必要な部品を足す）。
func newHarnessWith(t *testing.T, adjust func(*server.Options)) *harness {
	t.Helper()

	db := testfixture.NewDB(t)

	cfg := config.Default()
	cfg.Storage.DataDir = t.TempDir()
	cfg.Storage.BackupDir = t.TempDir()
	cfg.Brand = branding.Defaults()

	attachDir := filepath.Join(cfg.Storage.DataDir, "data", "attachments")
	if err := os.MkdirAll(attachDir, 0o700); err != nil {
		t.Fatal(err)
	}

	// 受け取るファイルは、差し替えの検査器で確かめる（中身に scantest.Marker があれば「見つけた」と答える）
	scanner := scantest.New()
	intake := filescan.New(filescan.Options{Dir: cfg.QuarantineDir(), Scanner: scanner, Timeout: 2 * time.Second, DB: db})

	sessions := auth.NewSessionManager(db, time.Hour)
	authn := auth.NewAuthenticator(db, sessions, auth.LoginPolicy{MaxFailures: 5, Lockout: time.Minute})

	// ループバックからの接続はサブネット制限に関わらず常に許可される
	guard, err := netguard.NewGuard(true)
	if err != nil {
		t.Fatalf("接続元の判定を初期化できません: %v", err)
	}

	opts := server.Options{
		DB:       db,
		Config:   cfg,
		Auth:     authn,
		Approval: approval.NewEngine(db),
		Backup: backup.NewManager(backup.Options{
			DB:            db,
			DataDir:       cfg.Storage.DataDir,
			DatabasePath:  db.Path(),
			AttachmentDir: attachDir,
			BackupDir:     cfg.Storage.BackupDir,
			AppVersion:    "test",
		}),
		Attach: attach.NewManager(attach.Options{
			DB:         db,
			Dir:        attachDir,
			MaxBytes:   cfg.AttachmentMaxBytes(),
			AllowedExt: cfg.Storage.AttachmentAllowedExt,
			Intake:     intake,
		}),
		FileScan: intake,
		Guard:    guard,
		OSEnv:    winenv.New(),
		Version:  "test",
	}
	if adjust != nil {
		adjust(&opts)
	}
	srv, err := server.New(opts)
	if err != nil {
		t.Fatalf("サーバーを組み立てられません: %v", err)
	}
	// 横断検索の索引（業務データの場所の search/index.db）を閉じる（一時フォルダを消せるように。要求を受け終えてから閉じる）
	t.Cleanup(func() { _ = srv.Close() })

	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	return &harness{t: t, ts: ts, db: db, srv: srv, engine: approval.NewEngine(db), dataDir: opts.Config.Storage.DataDir,
		scanner: scanner, quarantine: opts.Config.QuarantineDir(), backupDir: opts.Config.Storage.BackupDir}
}

// client は Cookie と CSRF トークンを扱う HTTP クライアント。
type client struct {
	t    *testing.T
	ts   *httptest.Server
	http *http.Client
}

func (h *harness) newClient() *client {
	h.t.Helper()
	jar, err := cookiejar.New(nil)
	if err != nil {
		h.t.Fatal(err)
	}
	c := &client{t: h.t, ts: h.ts, http: &http.Client{Jar: jar}}
	// CSRF Cookie を受け取るために 1 度 GET する
	c.do("GET", "/api/bootstrap", nil)
	return c
}

type response struct {
	status int
	body   []byte
}

func (r response) decode(t *testing.T, dst any) {
	t.Helper()
	if err := json.Unmarshal(r.body, dst); err != nil {
		t.Fatalf("応答を解釈できません: %v\n%s", err, string(r.body))
	}
}

func (r response) errorMessage() string {
	var env struct {
		Error struct {
			Code    string            `json:"code"`
			Message string            `json:"message"`
			Remedy  string            `json:"remedy"`
			Fields  map[string]string `json:"fields"`
		} `json:"error"`
	}
	if err := json.Unmarshal(r.body, &env); err != nil {
		return string(r.body)
	}
	return env.Error.Message + " / " + env.Error.Remedy
}

func (c *client) do(method, path string, body any) response {
	c.t.Helper()

	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			c.t.Fatal(err)
		}
		reader = bytes.NewReader(raw)
	}

	req, err := http.NewRequest(method, c.ts.URL+path, reader)
	if err != nil {
		c.t.Fatal(err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	// 同一オリジンからの要求であることを示す
	req.Header.Set("Origin", c.ts.URL)

	// CSRF トークンを Cookie から読み、ヘッダへ載せる（画面と同じ挙動）
	if u := req.URL; u != nil {
		for _, ck := range c.http.Jar.Cookies(u) {
			if ck.Name == "gyomu_csrf" {
				req.Header.Set("X-CSRF-Token", ck.Value)
			}
		}
	}

	resp, err := c.http.Do(req)
	if err != nil {
		c.t.Fatalf("要求に失敗しました (%s %s): %v", method, path, err)
	}
	defer func() { _ = resp.Body.Close() }()

	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		c.t.Fatal(err)
	}
	return response{status: resp.StatusCode, body: raw}
}

// doWithoutCSRF は CSRF トークンを載せずに要求する（拒否されることの確認用）。
func (c *client) doWithoutCSRF(method, path string, body any) response {
	c.t.Helper()

	raw, _ := json.Marshal(body)
	req, err := http.NewRequest(method, c.ts.URL+path, bytes.NewReader(raw))
	if err != nil {
		c.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", c.ts.URL)

	resp, err := c.http.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	out, _ := io.ReadAll(resp.Body)
	return response{status: resp.StatusCode, body: out}
}

const adminPassword = "admin-password-1234"

// setup は初期設定を済ませる。
func (h *harness) setup() {
	h.t.Helper()
	c := h.newClient()
	res := c.do("POST", "/api/setup", map[string]any{
		"company_name":   "テスト株式会社",
		"representative": "山田太郎",
		"phone":          "03-0000-0000",
		"admin_login_id": "admin",
		"admin_name":     "管理者",
		"admin_password": adminPassword,
	})
	if res.status != http.StatusCreated {
		h.t.Fatalf("初期設定に失敗しました: %d %s", res.status, res.errorMessage())
	}
}

// login はログイン済みのクライアントを返す。
func (h *harness) login(loginID, password string) *client {
	h.t.Helper()
	c := h.newClient()
	res := c.do("POST", "/api/auth/login", map[string]any{
		"login_id": loginID,
		"password": password,
	})
	if res.status != http.StatusOK {
		h.t.Fatalf("ログインに失敗しました (%s): %d %s", loginID, res.status, res.errorMessage())
	}
	return c
}

// ---------------------------------------------------------------------------
// 初期設定
// ---------------------------------------------------------------------------

func TestSetupFlow(t *testing.T) {
	h := newHarness(t)
	c := h.newClient()

	// 初期設定前は未完了として返る
	res := c.do("GET", "/api/bootstrap", nil)
	var boot struct {
		SetupCompleted bool `json:"setup_completed"`
		Authenticated  bool `json:"authenticated"`
	}
	res.decode(t, &boot)
	if boot.SetupCompleted {
		t.Fatal("初期設定前なのに完了と返りました")
	}

	// 初期設定前はログインできない
	if r := c.do("POST", "/api/auth/login", map[string]any{"login_id": "x", "password": "y"}); r.status != http.StatusServiceUnavailable {
		t.Errorf("初期設定前にログイン経路が使えてしまいます: %d", r.status)
	}

	h.setup()

	res = c.do("GET", "/api/bootstrap", nil)
	res.decode(t, &boot)
	if !boot.SetupCompleted {
		t.Error("初期設定後も未完了と返ります")
	}
}

// 初期設定は 2 回実行できないこと。
func TestSetupCannotRunTwice(t *testing.T) {
	h := newHarness(t)
	h.setup()

	c := h.newClient()
	res := c.do("POST", "/api/setup", map[string]any{
		"company_name":   "乗っ取り株式会社",
		"admin_login_id": "attacker",
		"admin_name":     "攻撃者",
		"admin_password": "attacker-password-1",
	})
	if res.status != http.StatusForbidden {
		t.Fatalf("初期設定を 2 回実行できてしまいました: %d %s", res.status, res.errorMessage())
	}

	var n int
	if err := h.db.Read().QueryRowContext(context.Background(),
		`SELECT COUNT(*) FROM app_user WHERE login_id = 'attacker'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Error("2 回目の初期設定でユーザーが作成されました")
	}
}

// 弱いパスワードでは初期設定できないこと。
func TestSetupRejectsWeakPassword(t *testing.T) {
	h := newHarness(t)
	c := h.newClient()

	res := c.do("POST", "/api/setup", map[string]any{
		"company_name":   "テスト",
		"admin_login_id": "admin",
		"admin_name":     "管理者",
		"admin_password": "short",
	})
	if res.status != http.StatusUnprocessableEntity {
		t.Fatalf("短いパスワードで初期設定できてしまいました: %d", res.status)
	}
	if !strings.Contains(res.errorMessage(), "確認") {
		t.Errorf("エラーメッセージが分かりにくいです: %s", res.errorMessage())
	}
}

// ---------------------------------------------------------------------------
// ログインとセッション
// ---------------------------------------------------------------------------

func TestLoginLogout(t *testing.T) {
	h := newHarness(t)
	h.setup()

	c := h.login("admin", adminPassword)

	res := c.do("GET", "/api/me", nil)
	if res.status != http.StatusOK {
		t.Fatalf("ログイン後に /api/me を取得できません: %d", res.status)
	}

	if r := c.do("POST", "/api/auth/logout", nil); r.status != http.StatusOK {
		t.Fatalf("ログアウトに失敗しました: %d", r.status)
	}

	if r := c.do("GET", "/api/me", nil); r.status != http.StatusUnauthorized {
		t.Errorf("ログアウト後も認証が通ります: %d", r.status)
	}
}

func TestUnauthenticatedAccessRejected(t *testing.T) {
	h := newHarness(t)
	h.setup()

	c := h.newClient()
	for _, path := range []string{
		"/api/me", "/api/dashboard", "/api/employees", "/api/users",
		"/api/audit-logs", "/api/modules", "/api/backups",
	} {
		if res := c.do("GET", path, nil); res.status != http.StatusUnauthorized {
			t.Errorf("%s が未ログインで参照できます: %d", path, res.status)
		}
	}
}

// ---------------------------------------------------------------------------
// CSRF
// ---------------------------------------------------------------------------

func TestCSRFTokenRequired(t *testing.T) {
	h := newHarness(t)
	h.setup()
	c := h.login("admin", adminPassword)

	res := c.doWithoutCSRF("POST", "/api/departments", map[string]any{
		"code": "X", "name": "テスト部",
	})
	if res.status != http.StatusForbidden {
		t.Fatalf("CSRF トークン無しで登録できてしまいました: %d", res.status)
	}

	var n int
	if err := h.db.Read().QueryRowContext(context.Background(),
		`SELECT COUNT(*) FROM department`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Error("CSRF が拒否されたのにデータが作られました")
	}
}

// 別オリジンからの要求は拒否されること。
func TestCSRFOriginChecked(t *testing.T) {
	h := newHarness(t)
	h.setup()
	c := h.login("admin", adminPassword)

	raw, _ := json.Marshal(map[string]any{"code": "X", "name": "テスト部"})
	req, err := http.NewRequest("POST", h.ts.URL+"/api/departments", bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "http://evil.example.com")
	for _, ck := range c.http.Jar.Cookies(req.URL) {
		if ck.Name == "gyomu_csrf" {
			req.Header.Set("X-CSRF-Token", ck.Value)
		}
	}

	resp, err := c.http.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("別オリジンからの要求が通ってしまいました: %d", resp.StatusCode)
	}
}

// GET は CSRF トークン無しでも通ること（利便性）。
func TestCSRFNotRequiredForGET(t *testing.T) {
	h := newHarness(t)
	h.setup()
	c := h.login("admin", adminPassword)

	if res := c.doWithoutCSRF("GET", "/api/me", nil); res.status != http.StatusOK {
		t.Errorf("GET が CSRF で拒否されました: %d", res.status)
	}
}

// ---------------------------------------------------------------------------
// 権限
// ---------------------------------------------------------------------------

// createUserWithRole は指定した役割のユーザーを作ってログインする。
func (h *harness) userWithRole(loginID, role string, departmentID int64) *client {
	h.t.Helper()

	empID := testfixture.Employee(h.t, h.db, "E"+loginID, loginID, "太郎", departmentID)
	testfixture.User(h.t, h.db, loginID, loginID+"さん", empID, role)
	return h.login(loginID, testfixture.TestPassword)
}

// 役割ごとに、経路の許可・拒否が期待どおりであること。
func TestPermissionMatrix(t *testing.T) {
	h := newHarness(t)
	h.setup()

	dept := testfixture.Department(t, h.db, "SALES", "営業部", 0)

	// 社員モジュールを有効にしておく（無効だとモジュール遮断で 404 になる）
	if _, err := modules.Enable(context.Background(), h.db, modules.Employee, true, nil); err != nil {
		t.Fatal(err)
	}

	clients := map[string]*client{
		"admin":    h.login("admin", adminPassword),
		"approver": h.userWithRole("approver1", "approver", dept),
		"employee": h.userWithRole("employee1", "employee", dept),
		"viewer":   h.userWithRole("viewer1", "viewer", dept),
	}

	type check struct {
		method string
		path   string
		// allowed は許可される役割。ここに無い役割は 403 を期待する。
		allowed []string
	}

	checks := []check{
		{"GET", "/api/dashboard", []string{"admin", "approver", "employee", "viewer"}},
		{"GET", "/api/employees", []string{"admin", "approver", "employee", "viewer"}},
		{"GET", "/api/departments", []string{"admin", "approver", "employee", "viewer"}},
		{"GET", "/api/notifications", []string{"admin", "approver", "employee", "viewer"}},
		{"GET", "/api/approvals", []string{"admin", "approver", "employee", "viewer"}},

		// 管理者だけが使える経路
		{"GET", "/api/users", []string{"admin", "approver"}},
		{"GET", "/api/audit-logs", []string{"admin"}},
		{"GET", "/api/modules", []string{"admin"}},
		{"GET", "/api/roles", []string{"admin"}},
		{"GET", "/api/backups", []string{"admin"}},
		{"GET", "/api/network", []string{"admin"}},
		{"GET", "/api/approval-routes", []string{"admin"}},
	}

	for _, ch := range checks {
		for role, c := range clients {
			allowed := false
			for _, a := range ch.allowed {
				if a == role {
					allowed = true
				}
			}

			res := c.do(ch.method, ch.path, nil)
			if allowed {
				if res.status != http.StatusOK {
					t.Errorf("%s %s は %s に許可されるべきですが %d でした: %s",
						ch.method, ch.path, role, res.status, res.errorMessage())
				}
			} else {
				if res.status != http.StatusForbidden {
					t.Errorf("%s %s は %s に拒否されるべきですが %d でした",
						ch.method, ch.path, role, res.status)
				}
			}
		}
	}
}

// 閲覧専用は登録・変更ができないこと。
func TestViewerCannotWrite(t *testing.T) {
	h := newHarness(t)
	h.setup()

	dept := testfixture.Department(t, h.db, "SALES", "営業部", 0)
	viewer := h.userWithRole("viewer1", "viewer", dept)

	writes := []struct {
		method string
		path   string
		body   any
	}{
		{"POST", "/api/departments", map[string]any{"code": "X", "name": "新部署"}},
		{"POST", "/api/users", map[string]any{
			"login_id": "newuser", "display_name": "新規", "password": "password-1234", "roles": []string{"employee"},
		}},
		{"PATCH", "/api/company", map[string]any{
			"name": "変更後", "fiscal_year_start_month": 4, "closing_day": 31, "tax_rounding": "floor", "version": 1,
		}},
	}

	for _, wr := range writes {
		res := viewer.do(wr.method, wr.path, wr.body)
		if res.status != http.StatusForbidden {
			t.Errorf("閲覧専用が %s %s を実行できてしまいました: %d", wr.method, wr.path, res.status)
		}
	}
}

// 部署スコープ: 一般社員には自部署の社員しか見えないこと。
func TestDepartmentScopeOnEmployees(t *testing.T) {
	h := newHarness(t)
	h.setup()

	if _, err := modules.Enable(context.Background(), h.db, modules.Employee, true, nil); err != nil {
		t.Fatal(err)
	}

	sales := testfixture.Department(t, h.db, "SALES", "営業部", 0)
	dev := testfixture.Department(t, h.db, "DEV", "開発部", 0)

	// 営業部に 2 名、開発部に 1 名
	testfixture.Employee(t, h.db, "S001", "営業", "一郎", sales)
	testfixture.Employee(t, h.db, "D001", "開発", "花子", dev)

	// 一般社員（営業部）
	employee := h.userWithRole("sales1", "employee", sales)

	res := employee.do("GET", "/api/employees", nil)
	if res.status != http.StatusOK {
		t.Fatalf("社員一覧を取得できません: %d %s", res.status, res.errorMessage())
	}

	var list struct {
		Items []struct {
			EmployeeNo   string `json:"employee_no"`
			DepartmentID *int64 `json:"department_id"`
		} `json:"items"`
		Total int `json:"total"`
	}
	res.decode(t, &list)

	for _, item := range list.Items {
		if item.DepartmentID == nil || *item.DepartmentID != sales {
			t.Errorf("自部署以外の社員が見えています: %s", item.EmployeeNo)
		}
	}
	if list.Total == 0 {
		t.Error("自部署の社員が 1 人も見えません")
	}

	// 管理者は全社が見える
	admin := h.login("admin", adminPassword)
	res = admin.do("GET", "/api/employees", nil)
	var all struct {
		Total int `json:"total"`
	}
	res.decode(t, &all)
	if all.Total <= list.Total {
		t.Errorf("管理者に全社の社員が見えていません: 管理者=%d 一般=%d", all.Total, list.Total)
	}
}

// 管理者限定項目は、権限が無いと応答に含まれないこと。
func TestConfidentialFieldsHidden(t *testing.T) {
	h := newHarness(t)
	h.setup()

	if _, err := modules.Enable(context.Background(), h.db, modules.Employee, true, nil); err != nil {
		t.Fatal(err)
	}
	dept := testfixture.Department(t, h.db, "SALES", "営業部", 0)
	empID := testfixture.Employee(t, h.db, "S001", "営業", "一郎", dept)

	// 緊急連絡先を設定しておく
	if _, err := h.db.Write().ExecContext(context.Background(),
		`UPDATE employee SET emergency_contact_phone = '090-0000-0000' WHERE id = ?`, empID); err != nil {
		t.Fatal(err)
	}

	employee := h.userWithRole("sales1", "employee", dept)
	res := employee.do("GET", "/api/employees", nil)
	if strings.Contains(string(res.body), "090-0000-0000") {
		t.Error("権限の無い利用者に緊急連絡先が返っています")
	}
	if strings.Contains(string(res.body), "emergency_contact_phone") {
		t.Error("権限の無い利用者に管理者限定項目の枠が返っています")
	}

	admin := h.login("admin", adminPassword)
	res = admin.do("GET", "/api/employees", nil)
	if !strings.Contains(string(res.body), "090-0000-0000") {
		t.Error("管理者に緊急連絡先が返っていません")
	}
}

// ---------------------------------------------------------------------------
// モジュール
// ---------------------------------------------------------------------------

// 無効なモジュールの経路は遮断されること。
func TestDisabledModuleBlocked(t *testing.T) {
	h := newHarness(t)
	h.setup()
	admin := h.login("admin", adminPassword)

	// employee モジュールは既定で無効
	res := admin.do("GET", "/api/employees", nil)
	if res.status != http.StatusNotFound {
		t.Fatalf("無効なモジュールの経路が使えてしまいます: %d", res.status)
	}
	if !strings.Contains(res.errorMessage(), "使用できません") {
		t.Errorf("案内が分かりにくいです: %s", res.errorMessage())
	}

	// 有効化すると使えるようになる
	if r := admin.do("POST", "/api/modules/employee/enable?with_dependencies=true", nil); r.status != http.StatusOK {
		t.Fatalf("モジュールを有効にできません: %d %s", r.status, r.errorMessage())
	}
	if r := admin.do("GET", "/api/employees", nil); r.status != http.StatusOK {
		t.Errorf("有効化後も経路が使えません: %d", r.status)
	}
}

// 依存関係を満たさない有効化は拒否されること。
func TestModuleDependencyEnforcedOverHTTP(t *testing.T) {
	h := newHarness(t)
	h.setup()
	admin := h.login("admin", adminPassword)

	res := admin.do("POST", "/api/modules/quote/enable", nil)
	if res.status != http.StatusUnprocessableEntity {
		t.Fatalf("依存先が無効なのに有効化できました: %d", res.status)
	}
	if !strings.Contains(res.errorMessage(), "顧客管理") {
		t.Errorf("不足しているモジュール名が示されていません: %s", res.errorMessage())
	}
}

// ---------------------------------------------------------------------------
// 更新競合と論理削除
// ---------------------------------------------------------------------------

func TestOptimisticLockReturns409(t *testing.T) {
	h := newHarness(t)
	h.setup()
	admin := h.login("admin", adminPassword)

	res := admin.do("POST", "/api/departments", map[string]any{"code": "SALES", "name": "営業部"})
	if res.status != http.StatusCreated {
		t.Fatalf("部署を作成できません: %d %s", res.status, res.errorMessage())
	}
	var created struct {
		ID int64 `json:"id"`
	}
	res.decode(t, &created)

	// 1 回目の更新は成功する
	body := map[string]any{"code": "SALES", "name": "営業本部", "version": 1}
	if r := admin.do("PATCH", fmt.Sprintf("/api/departments/%d", created.ID), body); r.status != http.StatusOK {
		t.Fatalf("更新できません: %d %s", r.status, r.errorMessage())
	}

	// 古い版で更新すると競合になる
	r := admin.do("PATCH", fmt.Sprintf("/api/departments/%d", created.ID), body)
	if r.status != http.StatusConflict {
		t.Fatalf("更新競合を検知できませんでした: %d", r.status)
	}
	if !strings.Contains(r.errorMessage(), "再読み込み") {
		t.Errorf("対処方法が案内されていません: %s", r.errorMessage())
	}
}

func TestDeleteIsSoft(t *testing.T) {
	h := newHarness(t)
	h.setup()
	admin := h.login("admin", adminPassword)

	res := admin.do("POST", "/api/departments", map[string]any{"code": "TMP", "name": "臨時部"})
	var created struct {
		ID int64 `json:"id"`
	}
	res.decode(t, &created)

	if r := admin.do("DELETE", fmt.Sprintf("/api/departments/%d", created.ID), nil); r.status != http.StatusOK {
		t.Fatalf("削除できません: %d %s", r.status, r.errorMessage())
	}

	// 行は残り、deleted_at が入っていること
	var deletedAt *string
	if err := h.db.Read().QueryRowContext(context.Background(),
		`SELECT deleted_at FROM department WHERE id = ?`, created.ID).Scan(&deletedAt); err != nil {
		t.Fatalf("行が物理削除されています: %v", err)
	}
	if deletedAt == nil {
		t.Error("deleted_at が設定されていません")
	}

	// 一覧には出てこない
	res = admin.do("GET", "/api/departments", nil)
	if strings.Contains(string(res.body), "臨時部") {
		t.Error("論理削除した部署が一覧に出ています")
	}
}

// ---------------------------------------------------------------------------
// 管理者を失わないための保護
// ---------------------------------------------------------------------------

func TestCannotRemoveLastAdmin(t *testing.T) {
	h := newHarness(t)
	h.setup()
	admin := h.login("admin", adminPassword)

	res := admin.do("GET", "/api/users", nil)
	var users struct {
		Items []struct {
			ID      int64  `json:"id"`
			LoginID string `json:"login_id"`
			Version int    `json:"version"`
		} `json:"items"`
	}
	res.decode(t, &users)

	var adminID int64
	var version int
	for _, u := range users.Items {
		if u.LoginID == "admin" {
			adminID = u.ID
			version = u.Version
		}
	}
	if adminID == 0 {
		t.Fatal("管理者ユーザーが見つかりません")
	}

	// 自分から管理者役割を外そうとする
	r := admin.do("PATCH", fmt.Sprintf("/api/users/%d", adminID), map[string]any{
		"display_name": "管理者", "is_active": true, "roles": []string{"employee"}, "version": version,
	})
	if r.status != http.StatusUnprocessableEntity {
		t.Errorf("最後の管理者から権限を外せてしまいました: %d", r.status)
	}

	// 自分自身の削除も防ぐ
	r = admin.do("DELETE", fmt.Sprintf("/api/users/%d", adminID), nil)
	if r.status != http.StatusUnprocessableEntity {
		t.Errorf("自分自身を削除できてしまいました: %d", r.status)
	}
}

// ---------------------------------------------------------------------------
// 監査ログ
// ---------------------------------------------------------------------------

// ログインの成功は操作履歴に残す。失敗は、業務の操作履歴ではなく認証の記録に残す。
func TestLoginRecordedInAuditLog(t *testing.T) {
	h := newHarness(t)
	h.setup()

	// 失敗と成功を 1 回ずつ
	c := h.newClient()
	c.do("POST", "/api/auth/login", map[string]any{"login_id": "admin", "password": "wrong"})
	admin := h.login("admin", adminPassword)

	res := admin.do("GET", "/api/audit-logs", nil)
	if res.status != http.StatusOK {
		t.Fatalf("操作履歴を取得できません: %d", res.status)
	}

	body := string(res.body)
	if !strings.Contains(body, "login_success") {
		t.Error("ログイン成功が記録されていません")
	}
	if strings.Contains(body, "login_failure") {
		t.Error("ログインの失敗が操作履歴に入っています（認証の記録に残すはず）")
	}
	var failures int
	if err := h.db.Read().QueryRow(
		`SELECT COALESCE(SUM(count), 0) FROM auth_failure WHERE login_id = 'admin'`).Scan(&failures); err != nil {
		t.Fatal(err)
	}
	if failures != 1 {
		t.Errorf("認証の記録のログインの失敗: %d 件（1 件のはず）", failures)
	}
	// パスワードが記録に混ざっていないこと
	if strings.Contains(body, adminPassword) || strings.Contains(body, "wrong") {
		t.Error("操作履歴にパスワードが記録されています")
	}
}

// 監査ログには API 経由の削除手段が無いこと。
func TestAuditLogHasNoDeleteEndpoint(t *testing.T) {
	h := newHarness(t)
	h.setup()
	admin := h.login("admin", adminPassword)

	for _, method := range []string{"DELETE", "POST", "PATCH", "PUT"} {
		res := admin.do(method, "/api/audit-logs", nil)
		if res.status != http.StatusMethodNotAllowed && res.status != http.StatusNotFound {
			t.Errorf("%s /api/audit-logs が受け付けられました: %d", method, res.status)
		}
	}
}

// ---------------------------------------------------------------------------
// バックアップ
// ---------------------------------------------------------------------------

// バックアップを作成し、検証できること。
func TestBackupCreateAndVerify(t *testing.T) {
	h := newHarness(t)
	h.setup()
	admin := h.login("admin", adminPassword)

	res := admin.do("POST", "/api/backups", map[string]any{"note": "テスト"})
	if res.status != http.StatusCreated {
		t.Fatalf("バックアップを作成できません: %d %s", res.status, res.errorMessage())
	}
	var archive struct {
		Name string `json:"name"`
	}
	res.decode(t, &archive)

	res = admin.do("POST", "/api/backups/"+archive.Name+"/verify", map[string]any{})
	if res.status != http.StatusOK {
		t.Fatalf("検証に失敗しました: %d %s", res.status, res.errorMessage())
	}
	var verify struct {
		OK       bool     `json:"ok"`
		Problems []string `json:"problems"`
	}
	res.decode(t, &verify)
	if !verify.OK {
		t.Errorf("作成直後のバックアップが検証に失敗しました: %v", verify.Problems)
	}
}

// バックアップ名にパスを含めても、保存先の外を読まないこと。
func TestBackupNameRejectsPathTraversal(t *testing.T) {
	h := newHarness(t)
	h.setup()
	admin := h.login("admin", adminPassword)

	for _, name := range []string{
		"..%2f..%2fsecret.zip",
		"..",
		"sub%2fbackup.zip",
	} {
		res := admin.do("POST", "/api/backups/"+name+"/verify", map[string]any{})
		if res.status == http.StatusOK {
			t.Errorf("不正なバックアップ名が受け入れられました: %s", name)
		}
	}
}

// ---------------------------------------------------------------------------
// 承認（HTTP 経由）
// ---------------------------------------------------------------------------

func TestApprovalOverHTTP(t *testing.T) {
	h := newHarness(t)
	h.setup()

	ctx := context.Background()
	if _, err := modules.Enable(ctx, h.db, modules.Expense, true, nil); err != nil {
		t.Fatal(err)
	}

	dept := testfixture.Department(t, h.db, "SALES", "営業部", 0)
	empA := testfixture.Employee(t, h.db, "S001", "申請", "太郎", dept)
	empB := testfixture.Employee(t, h.db, "S002", "承認", "花子", dept)
	requesterID := testfixture.User(t, h.db, "req1", "申請太郎", empA, "employee")
	approverID := testfixture.User(t, h.db, "app1", "承認花子", empB, "approver")
	_ = requesterID

	// 業務の画面を持たない申請の種別（汎用の申請 API で扱う）。経費などは、それぞれの業務の画面から申請する
	if _, err := h.db.Write().ExecContext(ctx, `
        INSERT INTO approval_target_type (code, module_id, name, description, enabled, sort_order, created_at, updated_at)
        VALUES ('test_generic', 'core', 'テスト用の申請', '', 1, 999, '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	testfixture.Route(t, h.db, "test_generic", "通常", 100, "",
		testfixture.RouteStep{StepNo: 1, ApproverKind: approval.ApproverUser, ApproverUserID: approverID})

	requester := h.login("req1", testfixture.TestPassword)
	approver := h.login("app1", testfixture.TestPassword)

	// 申請
	res := requester.do("POST", "/api/approvals", map[string]any{
		"target_type": "test_generic", "target_id": 1,
		"title": "交通費 3,000円", "amount": 3000, "comment": "お願いします",
	})
	if res.status != http.StatusCreated {
		t.Fatalf("申請できません: %d %s", res.status, res.errorMessage())
	}
	var req struct {
		ID      int64  `json:"id"`
		Status  string `json:"status"`
		Version int    `json:"version"`
	}
	res.decode(t, &req)
	if req.Status != approval.StatusPending {
		t.Fatalf("申請後の状態が想定と異なります: %s", req.Status)
	}

	// 申請者は承認できない
	r := requester.do("POST", fmt.Sprintf("/api/approvals/%d/act", req.ID), map[string]any{
		"action": "approve",
	})
	if r.status != http.StatusForbidden {
		t.Errorf("一般社員が承認できてしまいました: %d", r.status)
	}

	// 承認者が承認する
	r = approver.do("POST", fmt.Sprintf("/api/approvals/%d/act", req.ID), map[string]any{
		"action": "approve", "comment": "確認しました", "version": req.Version,
	})
	if r.status != http.StatusOK {
		t.Fatalf("承認できません: %d %s", r.status, r.errorMessage())
	}
	var after struct {
		Status string `json:"status"`
	}
	r.decode(t, &after)
	if after.Status != approval.StatusApproved {
		t.Errorf("承認後の状態が想定と異なります: %s", after.Status)
	}
}

// ---------------------------------------------------------------------------
// 同時利用
// ---------------------------------------------------------------------------

// 50 人規模の同時アクセスで破綻しないこと。
func TestConcurrentAccess(t *testing.T) {
	h := newHarness(t)
	h.setup()

	const users = 50

	// 50 ユーザーを作る
	dept := testfixture.Department(t, h.db, "SALES", "営業部", 0)
	for i := 0; i < users; i++ {
		loginID := fmt.Sprintf("user%02d", i)
		empID := testfixture.Employee(t, h.db, fmt.Sprintf("E%03d", i), "社員", fmt.Sprintf("%02d", i), dept)
		testfixture.User(t, h.db, loginID, loginID, empID, "employee")
	}

	type result struct {
		loginErr error
		status   int
	}
	results := make(chan result, users)

	for i := 0; i < users; i++ {
		go func(i int) {
			defer func() {
				if rec := recover(); rec != nil {
					results <- result{loginErr: fmt.Errorf("panic: %v", rec)}
				}
			}()

			jar, _ := cookiejar.New(nil)
			hc := &http.Client{Jar: jar}
			c := &client{t: t, ts: h.ts, http: hc}
			c.do("GET", "/api/bootstrap", nil)

			res := c.do("POST", "/api/auth/login", map[string]any{
				"login_id": fmt.Sprintf("user%02d", i),
				"password": testfixture.TestPassword,
			})
			if res.status != http.StatusOK {
				results <- result{status: res.status}
				return
			}
			// ログイン後に一覧を引く
			res = c.do("GET", "/api/dashboard", nil)
			results <- result{status: res.status}
		}(i)
	}

	failures := 0
	for i := 0; i < users; i++ {
		r := <-results
		if r.loginErr != nil {
			t.Errorf("同時アクセスで異常が発生しました: %v", r.loginErr)
			failures++
			continue
		}
		if r.status != http.StatusOK {
			t.Errorf("同時アクセスで失敗しました: status=%d", r.status)
			failures++
		}
	}
	if failures > 0 {
		t.Errorf("%d/%d のリクエストが失敗しました", failures, users)
	}
}

// ---------------------------------------------------------------------------
// 応答の形
// ---------------------------------------------------------------------------

// 一覧を返す項目は、空でも null ではなく配列で返すこと。
//
// Go の nil スライスは JSON で null になる。画面側が length や map を
// 呼ぶと実行時エラーになり、画面が真っ白になるため、必ず配列で返す。
func TestListFieldsAreArraysNotNull(t *testing.T) {
	h := newHarness(t)
	h.setup()
	admin := h.login("admin", adminPassword)

	checks := []struct {
		path   string
		fields []string
	}{
		{"/api/dashboard", []string{"recent_notifications", "approval_queue"}},
		{"/api/departments", []string{"items"}},
		{"/api/users", []string{"items"}},
		{"/api/roles", []string{"items"}},
		{"/api/modules", []string{"items"}},
		{"/api/notifications", []string{"items"}},
		{"/api/approvals", []string{"items"}},
		{"/api/audit-logs", []string{"items"}},
		{"/api/backups", []string{"items"}},
		{"/api/approval-targets", []string{"items"}},
		{"/api/approval-routes", []string{"items"}},
	}

	for _, ch := range checks {
		res := admin.do("GET", ch.path, nil)
		if res.status != http.StatusOK {
			t.Errorf("%s の取得に失敗しました: %d %s", ch.path, res.status, res.errorMessage())
			continue
		}

		var body map[string]json.RawMessage
		res.decode(t, &body)

		for _, field := range ch.fields {
			raw, ok := body[field]
			if !ok {
				t.Errorf("%s の応答に %s がありません", ch.path, field)
				continue
			}
			if string(raw) == "null" {
				t.Errorf("%s の %s が null です（空配列 [] を返してください）", ch.path, field)
			}
		}
	}
}

// 申請の詳細でも、段階・履歴・承認者名が null にならないこと。
func TestApprovalDetailFieldsAreArrays(t *testing.T) {
	h := newHarness(t)
	h.setup()

	ctx := context.Background()
	if _, err := modules.Enable(ctx, h.db, modules.Expense, true, nil); err != nil {
		t.Fatal(err)
	}

	dept := testfixture.Department(t, h.db, "SALES", "営業部", 0)
	empA := testfixture.Employee(t, h.db, "S001", "申請", "太郎", dept)
	empB := testfixture.Employee(t, h.db, "S002", "承認", "花子", dept)
	testfixture.User(t, h.db, "req1", "申請太郎", empA, "employee")
	approverID := testfixture.User(t, h.db, "app1", "承認花子", empB, "approver")

	testfixture.Route(t, h.db, "expense_request", "通常", 100, "",
		testfixture.RouteStep{StepNo: 1, ApproverKind: approval.ApproverUser, ApproverUserID: approverID})
	testfixture.EnableApprovalTarget(t, h.db, "expense_request")

	// 経費は経費の画面から申請する（汎用の申請 API は、業務の画面がある種別を受け付けない）
	requester := h.login("req1", testfixture.TestPassword)
	res := requester.do("POST", "/api/expenses", map[string]any{
		"title": "交通費", "lines": []map[string]any{
			{"spent_on": "2026-09-01", "category": "transport", "description": "電車", "amount": 1000, "tax_rate": 10},
		},
	})
	if res.status != http.StatusCreated {
		t.Fatalf("経費を作れません: %d %s", res.status, res.errorMessage())
	}
	var created struct {
		ID int64 `json:"id"`
	}
	res.decode(t, &created)
	if res = requester.do("POST", fmt.Sprintf("/api/expenses/%d/submit", created.ID), map[string]any{}); res.status != http.StatusOK {
		t.Fatalf("申請できません: %d %s", res.status, res.errorMessage())
	}
	appr, err := approval.NewEngine(h.db).Current(ctx, "expense_request", created.ID)
	if err != nil || appr == nil {
		t.Fatalf("承認の申請が見つかりません: %v", err)
	}

	res = requester.do("GET", fmt.Sprintf("/api/approvals/%d", appr.ID), nil)
	body := string(res.body)
	for _, bad := range []string{`"steps":null`, `"actions":null`, `"assignee_names":null`} {
		if strings.Contains(body, bad) {
			t.Errorf("申請詳細に %s が含まれています（空配列を返してください）", bad)
		}
	}
}

// ---------------------------------------------------------------------------
// セキュリティヘッダ
// ---------------------------------------------------------------------------

func TestSecurityHeaders(t *testing.T) {
	h := newHarness(t)

	resp, err := http.Get(h.ts.URL + "/api/branding")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()

	want := map[string]string{
		"X-Content-Type-Options": "nosniff",
		"X-Frame-Options":        "DENY",
		"Referrer-Policy":        "same-origin",
	}
	for header, value := range want {
		if got := resp.Header.Get(header); got != value {
			t.Errorf("%s が想定と異なります: got=%q want=%q", header, got, value)
		}
	}
	if csp := resp.Header.Get("Content-Security-Policy"); !strings.Contains(csp, "default-src 'self'") {
		t.Errorf("CSP が設定されていません: %q", csp)
	}
}

// セッション Cookie が HttpOnly であること。
func TestSessionCookieIsHttpOnly(t *testing.T) {
	h := newHarness(t)
	h.setup()

	jar, _ := cookiejar.New(nil)
	hc := &http.Client{Jar: jar}
	c := &client{t: t, ts: h.ts, http: hc}
	c.do("GET", "/api/bootstrap", nil)

	raw, _ := json.Marshal(map[string]any{"login_id": "admin", "password": adminPassword})
	req, _ := http.NewRequest("POST", h.ts.URL+"/api/auth/login", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", h.ts.URL)
	for _, ck := range jar.Cookies(req.URL) {
		if ck.Name == "gyomu_csrf" {
			req.Header.Set("X-CSRF-Token", ck.Value)
		}
	}
	resp, err := hc.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()

	found := false
	for _, ck := range resp.Cookies() {
		if ck.Name == "gyomu_session" {
			found = true
			if !ck.HttpOnly {
				t.Error("セッション Cookie が HttpOnly ではありません")
			}
			if ck.SameSite != http.SameSiteLaxMode {
				t.Error("セッション Cookie の SameSite が Lax ではありません")
			}
		}
	}
	if !found {
		t.Fatal("セッション Cookie が発行されていません")
	}
}
