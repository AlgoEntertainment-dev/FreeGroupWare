package server_test

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"gyomu/app/internal/modules"
	"gyomu/app/internal/testfixture"
	"gyomu/app/internal/timeutil"
)

// 案件・原価・経費・備品・期限・在庫の API で、権限と見てよい範囲がサーバー側で守られることを確かめる。

type opsHarness struct {
	*harness
	admin, emp, other, boss, viewer *client
	empID, otherID                  int64
}

func newOpsHarness(t *testing.T) *opsHarness {
	t.Helper()
	h := newHarness(t)
	h.setup()
	ctx := context.Background()
	for _, m := range []string{modules.Project, modules.Process, modules.Inventory, modules.Cost, modules.Expense,
		modules.Equipment, modules.Vehicle, modules.Claim, modules.Deadline} {
		if _, err := modules.Enable(ctx, h.db, m, true, nil); err != nil {
			t.Fatalf("モジュール %s を有効にできません: %v", m, err)
		}
	}
	salesDept := testfixture.Department(t, h.db, "D1", "営業部", 0)
	factory := testfixture.Department(t, h.db, "D2", "製造部", 0)
	empID := testfixture.Employee(t, h.db, "E001", "佐藤", "花子", salesDept)
	otherID := testfixture.Employee(t, h.db, "E002", "田中", "太郎", factory)
	bossEmp := testfixture.Employee(t, h.db, "E003", "鈴木", "部長", salesDept)
	viewEmp := testfixture.Employee(t, h.db, "E004", "閲覧", "次郎", salesDept)
	testfixture.User(t, h.db, "emp", "佐藤 花子", empID, "employee")
	testfixture.User(t, h.db, "other", "田中 太郎", otherID, "employee")
	testfixture.User(t, h.db, "boss", "鈴木 部長", bossEmp, "approver")
	testfixture.User(t, h.db, "view", "閲覧 次郎", viewEmp, "viewer")
	oh := &opsHarness{harness: h, empID: empID, otherID: otherID}
	oh.admin = h.login("admin", adminPassword)
	oh.emp = h.login("emp", testfixture.TestPassword)
	oh.other = h.login("other", testfixture.TestPassword)
	oh.boss = h.login("boss", testfixture.TestPassword)
	oh.viewer = h.login("view", testfixture.TestPassword)
	return oh
}

func todayPlus(days int) string {
	return time.Now().In(timeutil.JST).AddDate(0, 0, days).Format(timeutil.DateLayout)
}

func createdID(t *testing.T, res response, what string) int64 {
	t.Helper()
	if res.status != http.StatusCreated {
		t.Fatalf("%sを作れません: %d %s", what, res.status, res.errorMessage())
	}
	var body struct {
		ID int64 `json:"id"`
	}
	res.decode(t, &body)
	return body.ID
}

func TestOpsModulesAreGated(t *testing.T) {
	h := newHarness(t)
	h.setup()
	admin := h.login("admin", adminPassword)
	// 使っていない機能の API は「見つからない」
	for _, path := range []string{"/api/projects", "/api/items", "/api/expenses", "/api/equipment", "/api/vehicles", "/api/claims", "/api/deadlines"} {
		if res := admin.do("GET", path, nil); res.status != http.StatusNotFound {
			t.Errorf("使っていない機能の %s が %d を返しました", path, res.status)
		}
	}
	if _, err := modules.Enable(context.Background(), h.db, modules.Project, true, nil); err != nil {
		t.Fatal(err)
	}
	if res := admin.do("GET", "/api/projects", nil); res.status != http.StatusOK {
		t.Errorf("案件の機能を有効にしても使えません: %d %s", res.status, res.errorMessage())
	}
}

func TestExpenseScopeAndReceipts(t *testing.T) {
	oh := newOpsHarness(t)
	id := createdID(t, oh.emp.do("POST", "/api/expenses", map[string]any{
		"title": "交通費", "lines": []map[string]any{
			{"spent_on": todayPlus(-1), "category": "transport", "description": "電車", "amount": 1200, "tax_rate": 10},
		},
	}), "経費")
	path := fmt.Sprintf("/api/expenses/%d", id)

	// 下書きは本人だけが見られる（部門長にも見せない）。ほかの部署の人・閲覧専用は存在も知らない
	for name, c := range map[string]*client{"部門長": oh.boss, "ほかの部署の人": oh.other, "閲覧専用": oh.viewer} {
		if res := c.do("GET", path, nil); res.status != http.StatusNotFound {
			t.Errorf("%sが下書きの経費を見られます: %d", name, res.status)
		}
	}
	if res := oh.other.do("PUT", path, map[string]any{"title": "書き換え", "lines": []map[string]any{}}); res.status != http.StatusNotFound {
		t.Errorf("ほかの人の経費を直せました: %d", res.status)
	}
	// 領収書（添付ファイル）も、経費を見られない人には一覧すら見せない
	attach := fmt.Sprintf("/api/attachments?owner_type=expense_claim&owner_id=%d", id)
	if res := oh.emp.do("GET", attach, nil); res.status != http.StatusOK {
		t.Errorf("本人が領収書の一覧を見られません: %d %s", res.status, res.errorMessage())
	}
	if res := oh.other.do("GET", attach, nil); res.status != http.StatusNotFound {
		t.Errorf("ほかの部署の人が領収書の一覧を見られます: %d", res.status)
	}

	// 承認を使わない設定で申請すると、そのまま精算待ち
	if _, err := oh.db.Write().ExecContext(context.Background(), `UPDATE approval_target_type SET enabled = 0 WHERE code = 'expense_request'`); err != nil {
		t.Fatal(err)
	}
	if res := oh.emp.do("POST", path+"/submit", map[string]any{}); res.status != http.StatusOK {
		t.Fatalf("申請できません: %d %s", res.status, res.errorMessage())
	}
	// 部門長（同じ部署）は申請後の経費を見られるが、直せない・申請を操作できない
	if res := oh.boss.do("GET", path, nil); res.status != http.StatusOK {
		t.Errorf("部門長が自部署の経費を見られません: %d %s", res.status, res.errorMessage())
	}
	if res := oh.boss.do("POST", path+"/withdraw", map[string]any{}); res.status != http.StatusForbidden {
		t.Errorf("部門長がほかの人の経費を取り下げられました: %d", res.status)
	}
	if res := oh.other.do("GET", path, nil); res.status != http.StatusNotFound {
		t.Errorf("ほかの部署の人が経費を見られます: %d", res.status)
	}
	// 本人の申請中・承認済みの経費に、領収書を足すことはできない（直せる状態のときだけ）
	if res := oh.boss.do("GET", attach, nil); res.status != http.StatusOK {
		t.Errorf("部門長が自部署の経費の領収書を見られません: %d %s", res.status, res.errorMessage())
	}
	// 精算は精算の権限がある人だけ
	if res := oh.boss.do("POST", "/api/expenses/settle", map[string]any{"ids": []int64{id}, "paid_on": todayPlus(0)}); res.status != http.StatusForbidden {
		t.Errorf("部門長が精算できました: %d", res.status)
	}
	if res := oh.admin.do("POST", "/api/expenses/settle", map[string]any{"ids": []int64{id}, "paid_on": todayPlus(0)}); res.status != http.StatusOK {
		t.Errorf("管理者が精算できません: %d %s", res.status, res.errorMessage())
	}
	// 汎用の申請 API から経費・棚卸の調整を申請させない（件名・金額を自由に書けるため）
	for _, target := range []string{"expense_request", "stock_adjustment"} {
		res := oh.emp.do("POST", "/api/approvals", map[string]any{"target_type": target, "target_id": id, "title": "偽の件名"})
		if code := errorCode(t, res); code != "use_module_screen" {
			t.Errorf("汎用の申請 API から %s を申請できました: %d %s", target, res.status, code)
		}
	}
}

// 作業時間の「みんなの作業時間」: 見てよい範囲の社員だけが並ぶ。管理者（社員とひも付いていない）は、範囲の社員の分を見て・代わりに記録できる。
func TestWorkLogTeamScope(t *testing.T) {
	oh := newOpsHarness(t)
	pid := createdID(t, oh.admin.do("POST", "/api/projects", map[string]any{"name": "工場の改修", "status": "active"}), "案件")
	day := todayPlus(-1)
	createdID(t, oh.emp.do("POST", "/api/work-logs", map[string]any{"work_date": day, "project_id": pid, "minutes": 60}), "作業の記録")
	createdID(t, oh.admin.do("POST", "/api/work-logs", map[string]any{"employee_id": oh.otherID, "work_date": day, "project_id": pid, "minutes": 30}), "代わりの作業の記録")
	period := "/api/work-logs/team?from=" + todayPlus(-6) + "&to=" + todayPlus(0)
	type row struct {
		EmployeeID int64          `json:"employee_id"`
		Days       map[string]int `json:"days"`
		Total      int            `json:"total_minutes"`
	}
	team := func(c *client, who string) map[int64]row {
		t.Helper()
		res := c.do("GET", period, nil)
		if res.status != http.StatusOK {
			t.Fatalf("%sがみんなの作業時間を読めません: %d %s", who, res.status, res.errorMessage())
		}
		var body struct {
			Items []row `json:"items"`
		}
		res.decode(t, &body)
		out := map[int64]row{}
		for _, r := range body.Items {
			out[r.EmployeeID] = r
		}
		return out
	}
	if all := team(oh.admin, "管理者"); len(all) != 4 || all[oh.empID].Days[day] != 60 || all[oh.otherID].Total != 30 {
		t.Errorf("管理者に見せるみんなの作業時間: %+v", all)
	}
	// 本人だけの範囲の人（一般社員・部門長の既定）には本人だけ
	if mine := team(oh.emp, "一般社員"); len(mine) != 1 || mine[oh.empID].Total != 60 {
		t.Errorf("一般社員に見せる作業時間: %+v", mine)
	}
	if boss := team(oh.boss, "部門長"); len(boss) != 1 {
		t.Errorf("部門長（既定は本人だけ）に見せる作業時間: %+v", boss)
	}
	if res := oh.viewer.do("GET", period, nil); res.status != http.StatusForbidden {
		t.Errorf("閲覧専用がみんなの作業時間を見られます: %d", res.status)
	}
	for _, q := range []string{
		"/api/work-logs/team?from=" + todayPlus(0) + "&to=" + todayPlus(-3),
		"/api/work-logs/team?from=" + todayPlus(-100) + "&to=" + todayPlus(0),
		"/api/work-logs/team",
	} {
		if res := oh.admin.do("GET", q, nil); res.status != http.StatusBadRequest {
			t.Errorf("%s が %d を返しました", q, res.status)
		}
	}
	// 管理者は、範囲の社員のその日の記録も見られる（社員とひも付いていなくても）
	if res := oh.admin.do("GET", fmt.Sprintf("/api/work-logs/day?date=%s&employee_id=%d", day, oh.otherID), nil); res.status != http.StatusOK {
		t.Errorf("管理者がほかの社員のその日の記録を見られません: %d %s", res.status, res.errorMessage())
	}
	// 一般社員はほかの人のその日の記録を見られない（範囲の外は「見つからない」）
	if res := oh.emp.do("GET", fmt.Sprintf("/api/work-logs/day?date=%s&employee_id=%d", day, oh.otherID), nil); res.status != http.StatusNotFound {
		t.Errorf("一般社員がほかの人のその日の記録を見られます: %d", res.status)
	}
}

func TestLaborCostAndWorkLogPermissions(t *testing.T) {
	oh := newOpsHarness(t)
	pid := createdID(t, oh.admin.do("POST", "/api/projects", map[string]any{"name": "社内の改修", "revenue_amount": 100000, "status": "active"}), "案件")
	if res := oh.admin.do("POST", "/api/cost/rates", map[string]any{"employee_id": oh.empID, "effective_from": "2026-01-01", "rate_per_hour": 3000}); res.status != http.StatusCreated {
		t.Fatalf("単価を登録できません: %d %s", res.status, res.errorMessage())
	}
	// 本人の作業は記録できる。ほかの人の分は（自分の範囲の外なので）見つからない
	createdID(t, oh.emp.do("POST", "/api/work-logs", map[string]any{"work_date": todayPlus(-1), "project_id": pid, "minutes": 60}), "作業の記録")
	if res := oh.emp.do("POST", "/api/work-logs", map[string]any{"employee_id": oh.otherID, "work_date": todayPlus(-1), "project_id": pid, "minutes": 30}); res.status != http.StatusNotFound {
		t.Errorf("ほかの人の作業を記録できました: %d", res.status)
	}
	var cost struct {
		Report struct {
			Labor      int64 `json:"labor"`
			LaborLines []struct {
				Minutes int   `json:"minutes"`
				Amount  int64 `json:"amount"`
			} `json:"labor_lines"`
		} `json:"report"`
		Show bool `json:"show_labor_amounts"`
	}
	// 部門長は原価を見られるが、社員ごとの労務費（＝単価が分かる）は見せない
	oh.boss.do("GET", fmt.Sprintf("/api/projects/%d/cost", pid), nil).decode(t, &cost)
	if cost.Show || cost.Report.Labor != 3000 || len(cost.Report.LaborLines) != 1 || cost.Report.LaborLines[0].Amount != 0 || cost.Report.LaborLines[0].Minutes != 60 {
		t.Errorf("部門長に見せる原価: %+v", cost)
	}
	oh.admin.do("GET", fmt.Sprintf("/api/projects/%d/cost", pid), nil).decode(t, &cost)
	if !cost.Show || cost.Report.LaborLines[0].Amount != 3000 {
		t.Errorf("管理者に見せる原価: %+v", cost)
	}
	// 一般社員は原価を見られない。単価の一覧は単価を管理する人だけ
	if res := oh.emp.do("GET", fmt.Sprintf("/api/projects/%d/cost", pid), nil); res.status != http.StatusForbidden {
		t.Errorf("一般社員が原価を見られます: %d", res.status)
	}
	if res := oh.boss.do("GET", "/api/cost/rates", nil); res.status != http.StatusForbidden {
		t.Errorf("部門長が単価の一覧を見られます: %d", res.status)
	}

	// --- 口が金額を返していないことを、画面の列だけでなく中身でも確かめる（2026-09-26 の依頼）---

	// 作業の記録の口は、そもそも金額を持たない（分だけ）
	rawLogs := string(oh.boss.do("GET", fmt.Sprintf("/api/projects/%d/work-logs", pid), nil).body)
	for _, ng := range []string{"\"amount\"", "\"rate", "labor_amount"} {
		if strings.Contains(rawLogs, ng) {
			t.Errorf("作業の記録の口が %s を返しています: %s", ng, rawLogs)
		}
	}

	// 勤怠と作業時間の突き合わせの口も、単価を見られない人には金額を返さない
	// （この画面は連携を使う設定のときだけ開く。使う設定にしてから確かめる）
	for _, m := range []string{modules.Attendance, modules.Cost} {
		if _, err := modules.Enable(context.Background(), oh.db, m, true, nil); err != nil {
			t.Fatalf("%s を有効にできません: %v", m, err)
		}
	}
	if res := oh.admin.do("PUT", "/api/integrations/attendance_cost",
		map[string]any{"enabled": true, "default_on": false}); res.status != http.StatusOK {
		t.Fatalf("突き合わせの連携を使う設定にできません: %d %s", res.status, res.errorMessage())
	}
	rawCmp := string(oh.boss.do("GET",
		fmt.Sprintf("/api/cost/attendance?from=%s&to=%s", todayPlus(-7), todayPlus(0)), nil).body)
	if !strings.Contains(rawCmp, `"show_amounts":false`) {
		t.Errorf("突き合わせの口が show_amounts を false で返していません: %s", rawCmp)
	}
	var cmp struct {
		Rows []struct {
			LaborAmount int64 `json:"labor_amount"`
		} `json:"rows"`
		LaborAmount int64 `json:"labor_amount"`
	}
	oh.boss.do("GET", fmt.Sprintf("/api/cost/attendance?from=%s&to=%s", todayPlus(-7), todayPlus(0)), nil).decode(t, &cmp)
	if cmp.LaborAmount != 0 {
		t.Errorf("突き合わせの合計の労務費 = %d（単価を見られない人には 0 のはず）", cmp.LaborAmount)
	}
	for i, row := range cmp.Rows {
		if row.LaborAmount != 0 {
			t.Errorf("突き合わせの %d 行目の労務費 = %d（0 のはず）", i, row.LaborAmount)
		}
	}

	// **案件の合計からは、単価を計算できてしまう。**
	// 合計の労務費 3,000 円 ÷ 60 分 = 時給 3,000 円。これは仕様。
	// 合計を隠すと原価そのものが読めなくなるため、隠していない。ここではその前提を固定しておく。
	oh.boss.do("GET", fmt.Sprintf("/api/projects/%d/cost", pid), nil).decode(t, &cost)
	if cost.Report.Labor != 3000 || cost.Report.LaborLines[0].Minutes != 60 {
		t.Errorf("案件の合計と分は、原価を見る人には見える前提です: %+v", cost)
	}
}

func TestDeadlineActionsNeedAssigneeOrManager(t *testing.T) {
	oh := newOpsHarness(t)
	createdID(t, oh.admin.do("POST", "/api/claims", map[string]any{
		"title": "部品の傷", "received_on": todayPlus(0), "assignee_employee_id": oh.empID, "response_due_on": todayPlus(2),
	}), "クレーム")
	if res := oh.boss.do("POST", "/api/deadlines/scan", map[string]any{}); res.status != http.StatusForbidden {
		t.Errorf("部門長が期限の見回りを動かせました: %d", res.status)
	}
	if res := oh.admin.do("POST", "/api/deadlines/scan", map[string]any{}); res.status != http.StatusOK {
		t.Fatalf("期限の見回り: %d %s", res.status, res.errorMessage())
	}
	var list struct {
		Items []struct {
			ID     int64  `json:"id"`
			Source string `json:"source"`
		} `json:"items"`
	}
	oh.emp.do("GET", "/api/deadlines", nil).decode(t, &list)
	if len(list.Items) != 1 || list.Items[0].Source != "claim_response" {
		t.Fatalf("担当者に見える期限: %+v", list.Items)
	}
	done := fmt.Sprintf("/api/deadlines/%d/done", list.Items[0].ID)
	if res := oh.other.do("POST", done, map[string]any{}); res.status != http.StatusForbidden {
		t.Errorf("担当でない人が期限を完了にできました: %d", res.status)
	}
	if res := oh.emp.do("POST", done, map[string]any{}); res.status != http.StatusOK {
		t.Errorf("担当者が期限を完了にできません: %d %s", res.status, res.errorMessage())
	}
}

func TestEquipmentLendingRules(t *testing.T) {
	oh := newOpsHarness(t)
	eid := createdID(t, oh.admin.do("POST", "/api/equipment", map[string]any{"name": "プロジェクター"}), "備品")
	lend := fmt.Sprintf("/api/equipment/%d/lend", eid)
	if res := oh.emp.do("POST", lend, map[string]any{"employee_id": oh.otherID}); res.status != http.StatusForbidden {
		t.Errorf("一般社員がほかの人へ貸し出せました: %d", res.status)
	}
	loanID := createdID(t, oh.emp.do("POST", lend, map[string]any{"request_key": "lend-0001-abcdef"}), "貸出")
	// 同じ送信を再送しても 2 回は貸さない。貸出中は、ほかの人は借りられない
	if again := createdID(t, oh.emp.do("POST", lend, map[string]any{"request_key": "lend-0001-abcdef"}), "貸出（再送）"); again != loanID {
		t.Errorf("再送で別の貸出ができました: %d → %d", loanID, again)
	}
	if res := oh.other.do("POST", lend, map[string]any{}); errorCode(t, res) != "not_available" {
		t.Errorf("貸出中の備品を借りられました: %d", res.status)
	}
	ret := fmt.Sprintf("/api/equipment-loans/%d/return", loanID)
	if res := oh.other.do("POST", ret, map[string]any{}); res.status != http.StatusForbidden {
		t.Errorf("借りていない人が返却を登録できました: %d", res.status)
	}
	if res := oh.emp.do("POST", ret, map[string]any{}); res.status != http.StatusOK {
		t.Errorf("借りた本人が返却を登録できません: %d %s", res.status, res.errorMessage())
	}
}

func TestStockMoveRequestKeyOverHTTP(t *testing.T) {
	oh := newOpsHarness(t)
	itemID := createdID(t, oh.admin.do("POST", "/api/items", map[string]any{"name": "鋼板", "unit": "枚", "unit_cost": 1500}), "品目")
	body := map[string]any{"item_id": itemID, "kind": "receive", "quantity_milli": 5000, "moved_on": todayPlus(0), "request_key": "recv-0001-abcdef"}
	first := createdID(t, oh.emp.do("POST", "/api/stock/moves", body), "入庫")
	if second := createdID(t, oh.emp.do("POST", "/api/stock/moves", body), "入庫（再送）"); second != first {
		t.Errorf("再送で入庫が 2 回記録されました: %d → %d", first, second)
	}
	var moves struct {
		Total int `json:"total"`
	}
	oh.emp.do("GET", fmt.Sprintf("/api/stock/moves?item_id=%d", itemID), nil).decode(t, &moves)
	if moves.Total != 1 {
		t.Errorf("入庫の記録: %d 件（1 件のはず）", moves.Total)
	}
	// 閲覧専用は在庫を見られるが、動かせない
	if res := oh.viewer.do("POST", "/api/stock/moves", map[string]any{"item_id": itemID, "kind": "receive", "quantity_milli": 1000}); res.status != http.StatusForbidden {
		t.Errorf("閲覧専用が入庫できました: %d", res.status)
	}
	// 手元を超える出庫は、理由つきで止める
	res := oh.emp.do("POST", "/api/stock/moves", map[string]any{"item_id": itemID, "kind": "issue", "quantity_milli": 9000, "moved_on": todayPlus(0)})
	if code := errorCode(t, res); code != "insufficient_available" {
		t.Errorf("手元を超える出庫: %d %s", res.status, code)
	}
}
