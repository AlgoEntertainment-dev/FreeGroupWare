package server_test

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"gyomu/app/internal/approval"
	"gyomu/app/internal/auth"
	"gyomu/app/internal/modules"
	"gyomu/app/internal/server"
	"gyomu/app/internal/testfixture"
	"gyomu/app/internal/timeutil"
)

// ---------------------------------------------------------------------------
// テスト用の時計で動くサーバー（日付の境目を API で確かめる）
//
// 業務の DB の日時は書き換えない。業務の時計（timeutil の時計）だけを動かし、登録も確認も API で行う。
// データはすべて架空のもの。
// ---------------------------------------------------------------------------

// jst は日本時間の日時を作る。
func jst(y int, m time.Month, d, hh, mm, ss int) time.Time {
	return time.Date(y, m, d, hh, mm, ss, 0, timeutil.JST)
}

// useTestClock は、業務の時計を start で止めた「手で動かす時計」に差し替える（テストの終わりに OS の時計へ戻す）。
//
// 時計はプロセスで 1 つのため、このテストは並行に動かせない。t.Setenv は並行のテスト（t.Parallel）で
// 呼ぶと止まる決まりなので、それを使って誤って並行にしたときに気づけるようにしている。
func useTestClock(t *testing.T, start time.Time) *timeutil.ManualClock {
	t.Helper()
	t.Setenv("TEST_CLOCK_NOT_PARALLEL", "1")
	clk := timeutil.NewManualClock(start)
	t.Cleanup(timeutil.Use(clk))
	return clk
}

// longSessions は、何か月も時計を進めるテストのために、セッションの期限を長くする（ログインし直さずに済むように）。
func longSessions(o *server.Options) {
	o.Auth = auth.NewAuthenticator(o.DB, auth.NewSessionManager(o.DB, 5*365*24*time.Hour),
		auth.LoginPolicy{MaxFailures: 5, Lockout: time.Minute})
}

// newClockHarness は、テスト用の時計（start）で動くサーバーを組み立て、初期設定まで済ませる。
func newClockHarness(t *testing.T, start time.Time, adjust func(*server.Options)) (*harness, *timeutil.ManualClock) {
	t.Helper()
	clk := useTestClock(t, start)
	h := newHarnessWith(t, adjust)
	h.setup()
	return h, clk
}

// clockPeople は、テスト用の時計で動く勤怠・休暇の確かめの場（同じ部署の本人と部長）。
type clockPeople struct {
	*harness
	clk               *timeutil.ManualClock
	admin, emp, boss  *client
	dept              int64
	empID, bossEmpID  int64
	empUser, bossUser int64
}

func newClockPeople(t *testing.T, start time.Time) *clockPeople {
	t.Helper()
	h, clk := newClockHarness(t, start, longSessions)
	ctx := context.Background()
	for _, m := range []string{modules.Employee, modules.Attendance, modules.Leave} {
		if _, err := modules.Enable(ctx, h.db, m, true, nil); err != nil {
			t.Fatalf("モジュール %s を有効にできません: %v", m, err)
		}
	}
	p := &clockPeople{harness: h, clk: clk}
	p.dept = testfixture.Department(t, h.db, "D1", "営業部", 0)
	p.empID = testfixture.Employee(t, h.db, "E001", "佐藤", "花子", p.dept)
	p.bossEmpID = testfixture.Employee(t, h.db, "E002", "鈴木", "部長", p.dept)
	p.empUser = testfixture.User(t, h.db, "emp", "佐藤 花子", p.empID, "employee")
	p.bossUser = testfixture.User(t, h.db, "boss", "鈴木 部長", p.bossEmpID, "approver")
	p.admin = h.login("admin", adminPassword)
	p.emp = h.login("emp", testfixture.TestPassword)
	p.boss = h.login("boss", testfixture.TestPassword)
	return p
}

// route は、手続き（target）の承認ルートを「部長が承認する」1 段で作る。
func (p *clockPeople) route(target string) {
	p.t.Helper()
	testfixture.Route(p.t, p.db, target, "部長の承認", 100, "",
		testfixture.RouteStep{StepNo: 1, ApproverKind: approval.ApproverUser, ApproverUserID: p.bossUser})
}

// dbString は読み取りの SQL の 1 つ目の値を返す（確かめるだけ。書き換えはしない）。
func dbString(t *testing.T, h *harness, query string, args ...any) string {
	t.Helper()
	var s string
	if err := h.db.Read().QueryRowContext(context.Background(), query, args...).Scan(&s); err != nil {
		t.Fatalf("%v\n%s", err, query)
	}
	return s
}

type auditRow struct {
	OccurredAt string `json:"occurred_at"`
	Action     string `json:"action"`
	TargetType string `json:"target_type"`
	TargetID   *int64 `json:"target_id"`
	Summary    string `json:"summary"`
}

func auditLogs(t *testing.T, c *client, query string) []auditRow {
	t.Helper()
	res := c.do("GET", "/api/audit-logs?per_page=200&"+query, nil)
	if res.status != http.StatusOK {
		t.Fatalf("操作履歴を読めません: %d %s", res.status, res.errorMessage())
	}
	var out struct {
		Items []auditRow `json:"items"`
	}
	res.decode(t, &out)
	return out.Items
}

func hasAudit(rows []auditRow, action, targetType string, targetID int64) bool {
	for _, r := range rows {
		if r.Action == action && r.TargetType == targetType && r.TargetID != nil && *r.TargetID == targetID {
			return true
		}
	}
	return false
}

// ---------------------------------------------------------------------------
// 画面の案内（bootstrap）
// ---------------------------------------------------------------------------

// テスト用の時計で動いているときだけ、bootstrap に印（test_clock）と業務の時刻を返す（画面の上の案内に使う）。
func TestClockBootstrapFlagOnlyWhenActive(t *testing.T) {
	type boot struct {
		TestClock    *bool  `json:"test_clock"`
		TestClockNow string `json:"test_clock_now"`
	}
	plain := newHarness(t)
	var b boot
	plain.newClient().do("GET", "/api/bootstrap", nil).decode(t, &b)
	if b.TestClock != nil || b.TestClockNow != "" {
		t.Fatalf("OS の時計なのに、テスト用の時計の印が返りました: %+v", b)
	}

	h, clk := newClockHarness(t, jst(2027, 3, 31, 23, 55, 0), nil)
	var before boot
	h.newClient().do("GET", "/api/bootstrap", nil).decode(t, &before)
	if before.TestClock == nil || !*before.TestClock || before.TestClockNow != "2027-03-31T14:55:00Z" {
		t.Fatalf("ログインの前の案内: %+v", before)
	}
	clk.Advance(10 * time.Minute)
	var after boot
	h.login("admin", adminPassword).do("GET", "/api/bootstrap", nil).decode(t, &after)
	if after.TestClock == nil || !*after.TestClock || after.TestClockNow != "2027-03-31T15:05:00Z" {
		t.Fatalf("ログインのあとの案内（0 時をまたいだ時刻）: %+v", after)
	}
}

// ---------------------------------------------------------------------------
// セッションとログインの制限はサーバーの時計で決まる
// ---------------------------------------------------------------------------

// 最後の操作から 12 時間（設定の既定）でセッションが切れる。月をまたいでも同じ。
func TestClockSessionIdleTimeout(t *testing.T) {
	h, clk := newClockHarness(t, jst(2026, 9, 30, 21, 0, 0), func(o *server.Options) {
		o.Auth = auth.NewAuthenticator(o.DB, auth.NewSessionManager(o.DB, 12*time.Hour),
			auth.LoginPolicy{MaxFailures: 5, Lockout: 15 * time.Minute})
	})
	used := h.login("admin", adminPassword)
	idle := h.login("admin", adminPassword)

	// 11 時間 59 分 59 秒後（10/1 8:59:59）: 使える。used はここで使ったので、期限が延びる
	clk.Advance(11*time.Hour + 59*time.Minute + 59*time.Second)
	mustStatus(t, used.do("GET", "/api/me", nil), http.StatusOK, "12 時間の 1 秒前")
	// 最後の操作からちょうど 12 時間（10/1 9:00:00）: 使っていなかったセッションは切れる
	clk.Advance(time.Second)
	mustStatus(t, idle.do("GET", "/api/me", nil), http.StatusUnauthorized, "12 時間使わなかったセッション")
	// used は 8:59:59 に使ったので、10/1 20:59:59 まで使える
	clk.Set(jst(2026, 10, 1, 20, 59, 58))
	mustStatus(t, used.do("GET", "/api/me", nil), http.StatusOK, "最後の操作から 12 時間の 1 秒前")
	if got := dbString(t, h, `SELECT MAX(expires_at) FROM user_session WHERE revoked_at IS NULL`); got != "2026-10-01T23:59:58Z" {
		t.Fatalf("延ばした期限（サーバーの時計の 12 時間後・UTC）= %s", got)
	}
	clk.Advance(12 * time.Hour)
	mustStatus(t, used.do("GET", "/api/me", nil), http.StatusUnauthorized, "最後の操作から 12 時間")
}

// 5 回まちがえたあとのロック（15 分）も、サーバーの時計で解ける（年をまたいでも同じ）。
func TestClockLoginLockout(t *testing.T) {
	h, clk := newClockHarness(t, jst(2026, 12, 31, 23, 50, 0), func(o *server.Options) {
		o.Auth = auth.NewAuthenticator(o.DB, auth.NewSessionManager(o.DB, 12*time.Hour),
			auth.LoginPolicy{MaxFailures: 5, Lockout: 15 * time.Minute})
	})
	c := h.newClient()
	login := func() response {
		return c.do("POST", "/api/auth/login", map[string]any{"login_id": "admin", "password": adminPassword})
	}
	for i := 0; i < 5; i++ {
		c.do("POST", "/api/auth/login", map[string]any{"login_id": "admin", "password": "wrong-password-0000"})
	}
	if res := login(); res.status == http.StatusOK {
		t.Fatal("5 回まちがえた直後に、正しいパスワードで入れました")
	}
	clk.Advance(14*time.Minute + 59*time.Second) // 2027/1/1 0:04:59
	if res := login(); res.status == http.StatusOK {
		t.Fatal("15 分たつ前に入れました")
	}
	clk.Advance(2 * time.Second) // 2027/1/1 0:05:01
	mustStatus(t, login(), http.StatusOK, "15 分たったあとのログイン")
}

// ---------------------------------------------------------------------------
// 別の時計・時間帯の端末から使っても、記録はサーバーの時計
// ---------------------------------------------------------------------------

// 打刻の時刻はサーバーの時計で決まり、端末からは時刻を送れない。修正の時刻は「勤務日の日本時間」として読み、
// サーバーの時計でまだ来ていない日・時刻は断る（端末の時計が進んでいても）。
func TestClockPunchTimeIsTheServerClockNotTheTerminal(t *testing.T) {
	p := newClockPeople(t, jst(2026, 9, 30, 23, 58, 0))
	p.route("attendance_correction")

	// 端末の時刻を付けて送っても受け付けない（知らない項目は 400）
	res := p.emp.do("POST", "/api/attendance/punch", map[string]any{"kind": "in", "punched_at": "2026-10-01T09:00:00-05:00"})
	mustStatus(t, res, http.StatusBadRequest, "端末の時刻つきの打刻")

	res = p.emp.do("POST", "/api/attendance/punch", map[string]any{"kind": "in", "request_key": "clock-punch-in-0001"})
	mustStatus(t, res, http.StatusOK, "出勤")
	var punched struct {
		Status struct {
			WorkDate string `json:"work_date"`
			ClockIn  string `json:"clock_in"`
			Now      string `json:"now"`
		} `json:"status"`
		Message string `json:"message"`
	}
	res.decode(t, &punched)
	if punched.Status.WorkDate != "2026-09-30" || punched.Status.ClockIn != "23:58" ||
		punched.Status.Now != "2026-09-30T14:58:00Z" || !strings.Contains(punched.Message, "23:58") {
		t.Fatalf("打刻の結果: %+v", punched)
	}
	if got := dbString(t, p.harness, `SELECT punched_at FROM attendance_punch WHERE employee_id = ?`, p.empID); got != "2026-09-30T14:58:00Z" {
		t.Fatalf("記録した打刻の時刻（UTC）= %s", got)
	}

	// 修正の「9:00」は、端末の時間帯に関係なく勤務日の日本時間の 9:00
	res = p.emp.do("POST", "/api/attendance/corrections", map[string]any{
		"work_date": "2026-09-29", "clock_in": "9:00", "clock_out": "18:00", "reason": "打刻を忘れたため", "request_key": "clock-corr-0001"})
	id := createdID(t, res, "前の日の修正の申請")
	if in, out := dbString(t, p.harness, `SELECT clock_in FROM attendance_correction WHERE id = ?`, id),
		dbString(t, p.harness, `SELECT clock_out FROM attendance_correction WHERE id = ?`, id); in != "2026-09-29T00:00:00Z" || out != "2026-09-29T09:00:00Z" {
		t.Fatalf("修正の時刻（UTC）: %s〜%s", in, out)
	}

	// サーバーの時計（9/30 23:58）でまだ来ていない時刻・日は断る
	res = p.emp.do("POST", "/api/attendance/corrections", map[string]any{
		"work_date": "2026-09-30", "clock_in": "9:00", "clock_out": "23:59", "reason": "端末の時計が進んでいる", "request_key": "clock-corr-0002"})
	if res.status != http.StatusUnprocessableEntity || !strings.Contains(string(res.body), "まだ来ていない時刻") {
		t.Fatalf("サーバーの時計でまだ来ていない退勤: %d %s", res.status, res.body)
	}
	res = p.emp.do("POST", "/api/attendance/corrections", map[string]any{
		"work_date": "2026-10-01", "clock_in": "0:00", "clock_out": "0:01", "reason": "端末の日付が進んでいる", "request_key": "clock-corr-0003"})
	if res.status != http.StatusUnprocessableEntity || !strings.Contains(string(res.body), "まだ来ていない日") {
		t.Fatalf("サーバーの時計でまだ来ていない日: %d %s", res.status, res.body)
	}
}

// 23:59 の申請を 0:01 に承認しても、時刻はサーバーの時計の値（UTC）で残り、勤務表は勤務日の月に入る。
// 操作履歴の日付の絞り込みは日本時間の 1 日で区切る（申請は 9/30・承認は 10/1）。
func TestClockApprovalAcrossMidnightAndAuditDays(t *testing.T) {
	p := newClockPeople(t, jst(2026, 9, 30, 23, 59, 0))
	p.route("attendance_correction")
	ctx := context.Background()

	res := p.emp.do("POST", "/api/attendance/corrections", map[string]any{
		"work_date": "2026-09-30", "clock_in": "9:00", "clock_out": "18:00", "reason": "退勤を押し忘れたため", "request_key": "clock-corr-mid-0001"})
	id := createdID(t, res, "23:59 の修正の申請")
	req, err := approval.NewEngine(p.db).Current(ctx, "attendance_correction", id)
	if err != nil || req == nil {
		t.Fatalf("承認の申請が見つかりません: %v", err)
	}

	p.clk.Set(jst(2026, 10, 1, 0, 1, 0))
	// 画面と同じく、読み込んだときの版を送る（版の無い承認は断る。二重処理の防止）
	mustStatus(t, p.boss.do("POST", fmt.Sprintf("/api/approvals/%d/act", req.ID), map[string]any{"action": "approve", "comment": "確認しました", "version": req.Version}),
		http.StatusOK, "0:01 の承認")

	var detail struct {
		Status      string `json:"status"`
		RequestedAt string `json:"requested_at"`
		DecidedAt   string `json:"decided_at"`
		Actions     []struct {
			Action  string `json:"action"`
			ActedAt string `json:"acted_at"`
		} `json:"actions"`
	}
	p.emp.do("GET", fmt.Sprintf("/api/approvals/%d", req.ID), nil).decode(t, &detail)
	if detail.Status != approval.StatusApproved || detail.RequestedAt != "2026-09-30T14:59:00Z" || detail.DecidedAt != "2026-09-30T15:01:00Z" {
		t.Fatalf("申請の時刻: %+v", detail)
	}
	acted := map[string]string{}
	for _, a := range detail.Actions {
		acted[a.Action] = a.ActedAt
	}
	if acted["submit"] != "2026-09-30T14:59:00Z" || acted["approve"] != "2026-09-30T15:01:00Z" {
		t.Fatalf("操作の経過の時刻: %+v", detail.Actions)
	}

	// 修正は勤務日（9/30）の月の勤務表に入り、反映の時刻は承認の時刻
	var month struct {
		Month struct {
			Days []struct {
				Date        string `json:"date"`
				ClockIn     string `json:"clock_in"`
				ClockOut    string `json:"clock_out"`
				WorkMinutes int    `json:"work_minutes"`
			} `json:"days"`
			Corrections []struct {
				Status    string `json:"status"`
				CreatedAt string `json:"created_at"`
				DecidedAt string `json:"decided_at"`
			} `json:"corrections"`
		} `json:"month"`
	}
	p.emp.do("GET", "/api/attendance/month?period=2026-09", nil).decode(t, &month)
	last := month.Month.Days[len(month.Month.Days)-1]
	if last.Date != "2026-09-30" || last.ClockIn != "09:00" || last.ClockOut != "18:00" || last.WorkMinutes != 480 {
		t.Fatalf("9/30 の勤務: %+v", last)
	}
	if len(month.Month.Corrections) != 1 || month.Month.Corrections[0].Status != "applied" ||
		month.Month.Corrections[0].CreatedAt != "2026-09-30T14:59:00Z" || month.Month.Corrections[0].DecidedAt != "2026-09-30T15:01:00Z" {
		t.Fatalf("修正の履歴: %+v", month.Month.Corrections)
	}

	day30 := auditLogs(t, p.admin, "from=2026-09-30&to=2026-09-30")
	day01 := auditLogs(t, p.admin, "from=2026-10-01&to=2026-10-01")
	if !hasAudit(day30, "approval_submit", "approval_request", req.ID) || hasAudit(day30, "approval_approve", "approval_request", req.ID) {
		t.Errorf("9/30 の操作履歴（23:59 の申請だけのはず）: %+v", day30)
	}
	if !hasAudit(day01, "approval_approve", "approval_request", req.ID) || hasAudit(day01, "approval_submit", "approval_request", req.ID) {
		t.Errorf("10/1 の操作履歴（0:01 の承認だけのはず）: %+v", day01)
	}
	// 書き出しの日時も日本時間
	idx, rows := parseCSV(t, p.admin.do("GET", "/api/audit-logs/export?format=csv&from=2026-10-01&to=2026-10-01", nil))
	found := false
	for _, r := range rows {
		if r[idx["操作"]] == "承認" {
			found = true
			if r[idx["日時"]] != "2026/10/01 00:01" {
				t.Errorf("書き出しの承認の日時 = %s", r[idx["日時"]])
			}
		}
		if r[idx["操作"]] == "申請" {
			t.Errorf("10/1 の書き出しに 9/30 23:59 の申請が入っています: %v", r)
		}
	}
	if !found {
		t.Errorf("10/1 の書き出しに承認がありません: %v", rows)
	}
}
