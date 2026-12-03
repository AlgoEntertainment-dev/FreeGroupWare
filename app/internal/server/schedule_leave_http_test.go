package server_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"testing"

	"gyomu/app/internal/approval"
	"gyomu/app/internal/modules"
	"gyomu/app/internal/testfixture"
)

// 休暇と予定の連動（open-issues P3-9）を HTTP から確かめる。
//   - 承認された休暇だけが予定の一覧（GET /api/schedule/events の leave の欄）に出る。
//     承認待ち・取下げ・却下・差戻しは出ず、取り消すとすぐに消える
//   - 本人以外への JSON には「休暇」と午前・午後だけが入る（休暇の種類・理由・申請の番号・承認のコメントは項目ごと入らない）。
//     本人には種類と申請の番号が入る
//   - 見せる範囲は予定の一覧と同じ（わたしの予定・部署のみんな・全員・その人の予定。部屋の予約の一覧には出ない）
//   - 差し戻して申請し直しても、同じ承認・同じ送信をくり返しても二重にならない
//   - 休暇管理を無効にすると出ない（予定の一覧は使える）。スケジューラを無効にすると一覧そのものが使えない

const (
	slReason  = "家族の介護のため（通院の付き添い）"
	slComment = "承認します。お大事にしてください"
	// slMinimal は本人以外への休暇の 1 件の JSON の項目（並べ替え済み）
	slMinimal = "date,employee_id,employee_name,key,label,own,unit"
)

type leaveScheduleHarness struct {
	*harness
	admin, emp, coworker, other, boss *client
	empID, salesDept, factoryDept     int64
	annualType                        int64
}

func newLeaveScheduleHarness(t *testing.T) *leaveScheduleHarness {
	t.Helper()
	h := newHarness(t)
	h.setup()
	ctx := context.Background()
	for _, m := range []string{modules.Schedule, modules.Leave} {
		if _, err := modules.Enable(ctx, h.db, m, true, nil); err != nil {
			t.Fatalf("モジュール %s を有効にできません: %v", m, err)
		}
	}
	sales := testfixture.Department(t, h.db, "D1", "営業部", 0)
	factory := testfixture.Department(t, h.db, "D2", "製造部", 0)
	empID := testfixture.Employee(t, h.db, "E001", "佐藤", "花子", sales)
	testfixture.User(t, h.db, "emp", "佐藤 花子", empID, "employee")
	testfixture.User(t, h.db, "coworker", "鈴木 一郎", testfixture.Employee(t, h.db, "E002", "鈴木", "一郎", sales), "employee")
	testfixture.User(t, h.db, "other", "田中 太郎", testfixture.Employee(t, h.db, "E003", "田中", "太郎", factory), "employee")
	bossUser := testfixture.User(t, h.db, "boss", "山本 部長", testfixture.Employee(t, h.db, "E004", "山本", "部長", sales), "approver")
	testfixture.Route(t, h.db, "leave_request", "休暇", 100, "",
		testfixture.RouteStep{StepNo: 1, Name: "部長承認", ApproverKind: approval.ApproverUser, ApproverUserID: bossUser})

	lh := &leaveScheduleHarness{harness: h, empID: empID, salesDept: sales, factoryDept: factory}
	lh.admin = h.login("admin", adminPassword)
	lh.emp = h.login("emp", testfixture.TestPassword)
	lh.coworker = h.login("coworker", testfixture.TestPassword)
	lh.other = h.login("other", testfixture.TestPassword)
	lh.boss = h.login("boss", testfixture.TestPassword)

	var types struct {
		Items []struct {
			ID   int64  `json:"id"`
			Code string `json:"code"`
		} `json:"items"`
	}
	lh.emp.do("GET", "/api/leave/types", nil).decode(t, &types)
	for _, ty := range types.Items {
		if ty.Code == "annual" {
			lh.annualType = ty.ID
		}
	}
	if lh.annualType == 0 {
		t.Fatal("年次有給休暇の種類がありません")
	}
	if res := lh.admin.do("POST", "/api/leave/grants", map[string]any{"employee_id": empID, "type_id": lh.annualType,
		"granted_on": "2026-04-01", "days_milli": 10000, "source": "manual"}); res.status != http.StatusCreated {
		t.Fatalf("付与できません: %d %s", res.status, res.errorMessage())
	}
	return lh
}

// requestLeave は本人（佐藤）として、画面と同じ API で年次有給休暇を申請し、申請の番号を返す。
func (lh *leaveScheduleHarness) requestLeave(start, end, unit, key string) int64 {
	lh.t.Helper()
	return createdID(lh.t, lh.emp.do("POST", "/api/leave/requests", map[string]any{
		"type_id": lh.annualType, "start_date": start, "end_date": end, "unit": unit, "reason": slReason, "request_key": key,
	}), "休暇の申請")
}

// decide は部長として、休暇の申請の承認の操作（approve / return / reject）を画面と同じ API でする。
func (lh *leaveScheduleHarness) decide(leaveID int64, action, comment string) response {
	lh.t.Helper()
	req, err := lh.engine.Current(context.Background(), "leave_request", leaveID)
	if err != nil || req == nil {
		lh.t.Fatalf("休暇の申請 %d の承認の申請が見つかりません: %v", leaveID, err)
	}
	return lh.boss.do("POST", fmt.Sprintf("/api/approvals/%d/act", req.ID), map[string]any{"action": action, "comment": comment, "version": req.Version})
}

// slLeave は予定の一覧の leave の欄の 1 件（本人だけの項目も受けられる形）。
type slLeave struct {
	Key          string `json:"key"`
	EmployeeID   int64  `json:"employee_id"`
	EmployeeName string `json:"employee_name"`
	Date         string `json:"date"`
	Unit         string `json:"unit"`
	Label        string `json:"label"`
	Own          bool   `json:"own"`
	TypeName     string `json:"type_name"`
	RequestID    int64  `json:"request_id"`
}

// scheduleLeaveOf は GET /api/schedule/events?query の leave の欄を返す。
// fields は 1 件ごとの JSON の項目名（並べ替えてカンマでつないだもの）、raw は応答の JSON そのもの。
func scheduleLeaveOf(t *testing.T, c *client, query string) (list []slLeave, fields []string, raw string) {
	t.Helper()
	res := c.do("GET", "/api/schedule/events?"+query, nil)
	if res.status != http.StatusOK {
		t.Fatalf("予定の一覧（%s）: %d %s", query, res.status, res.errorMessage())
	}
	var body struct {
		Items []json.RawMessage `json:"items"`
		Leave []json.RawMessage `json:"leave"`
	}
	res.decode(t, &body)
	if body.Items == nil || body.Leave == nil {
		t.Fatalf("予定の一覧に items・leave の欄がありません（空でも [] を返す）: %s", res.body)
	}
	for _, r := range body.Leave {
		var e slLeave
		var m map[string]json.RawMessage
		if err := json.Unmarshal(r, &e); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(r, &m); err != nil {
			t.Fatal(err)
		}
		keys := make([]string, 0, len(m))
		for k := range m {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		list = append(list, e)
		fields = append(fields, strings.Join(keys, ","))
	}
	return list, fields, string(res.body)
}

// slDays は「日 取り方 表示」を並べる（比べやすくする）。
func slDays(list []slLeave) string {
	out := []string{}
	for _, e := range list {
		out = append(out, e.Date+" "+e.Unit+" "+e.Label)
	}
	return strings.Join(out, ",")
}

func TestScheduleShowsApprovedLeaveOverHTTP(t *testing.T) {
	lh := newLeaveScheduleHarness(t)
	const week = "from=2026-09-14&to=2026-09-20"

	// 本人の非公開の予定（休暇の欄から中身が漏れないことも確かめる）
	createdID(t, lh.emp.do("POST", "/api/schedule/events", map[string]any{
		"title": "病院の付き添い", "start_date": "2026-09-14", "start_time": "15:00", "end_date": "2026-09-14", "end_time": "16:00",
		"location": "〇〇病院", "is_private": true,
	}), "非公開の予定")

	full := lh.requestLeave("2026-09-14", "2026-09-14", "full", "sl-leave-0001")
	am := lh.requestLeave("2026-09-15", "2026-09-15", "am", "sl-leave-0002")
	lh.requestLeave("2026-09-16", "2026-09-16", "full", "sl-leave-0003") // 承認待ちのまま
	withdrawn := lh.requestLeave("2026-09-17", "2026-09-17", "full", "sl-leave-0004")
	rejected := lh.requestLeave("2026-09-18", "2026-09-18", "full", "sl-leave-0005")

	if list, _, _ := scheduleLeaveOf(t, lh.emp, week); len(list) != 0 {
		t.Fatalf("承認待ちの休暇が本人の予定に出ています: %s", slDays(list))
	}
	for _, id := range []int64{full, am} {
		if r := lh.decide(id, "approve", slComment); r.status != http.StatusOK {
			t.Fatalf("承認できません: %d %s", r.status, r.errorMessage())
		}
	}
	if r := lh.emp.do("POST", fmt.Sprintf("/api/leave/requests/%d/withdraw", withdrawn), map[string]any{}); r.status != http.StatusOK {
		t.Fatalf("取り下げられません: %d %s", r.status, r.errorMessage())
	}
	if r := lh.decide(rejected, "reject", "この週は人が足りません"); r.status != http.StatusOK {
		t.Fatalf("却下できません: %d %s", r.status, r.errorMessage())
	}
	const shown = "2026-09-14 full 休暇,2026-09-15 am 休暇（午前）"

	// 本人（わたしの予定）: 休暇の種類と申請の番号も届く（申請の画面を開ける）
	own, _, _ := scheduleLeaveOf(t, lh.emp, week)
	if got := slDays(own); got != shown {
		t.Fatalf("本人の予定の休暇: %s（想定 %s）", got, shown)
	}
	for i, id := range []int64{full, am} {
		if e := own[i]; !e.Own || e.RequestID != id || e.TypeName != "年次有給休暇" || e.EmployeeID != lh.empID {
			t.Fatalf("本人に見せる休暇: %+v", e)
		}
	}

	// 本人以外: 見られる一覧（部署のみんな・全員・その人の予定）では、「休暇」と午前・午後だけの同じ項目
	for _, v := range []struct {
		name  string
		c     *client
		query string
	}{
		{"同じ部署の人（部署のみんな）", lh.coworker, fmt.Sprintf("%s&department_id=%d", week, lh.salesDept)},
		{"ほかの部署の人（全員）", lh.other, week + "&all=1"},
		{"ほかの部署の人（佐藤さんの予定）", lh.other, fmt.Sprintf("%s&employee_id=%d", week, lh.empID)},
		// 予定を管理する人にも、ほかの人の非公開の予定の中身は見せない
		{"社員とひも付いていない管理者（全員）", lh.admin, week + "&all=1"},
	} {
		list, fields, raw := scheduleLeaveOf(t, v.c, v.query)
		if got := slDays(list); got != shown {
			t.Errorf("%s に見える休暇: %s（想定 %s）", v.name, got, shown)
			continue
		}
		for i, e := range list {
			if fields[i] != slMinimal {
				t.Errorf("%s への休暇の JSON の項目: %s（想定 %s）", v.name, fields[i], slMinimal)
			}
			if e.Own || e.EmployeeID != lh.empID || e.EmployeeName != "佐藤 花子" || e.Key != fmt.Sprintf("leave-%d-%s-%s", lh.empID, e.Date, e.Unit) {
				t.Errorf("%s に見せる休暇: %+v", v.name, e)
			}
		}
		secrets := []string{slReason, slComment, "年次有給休暇", `"type_name"`, `"request_id"`, `"reason"`, "病院の付き添い", "〇〇病院"}
		for _, secret := range secrets {
			if strings.Contains(raw, secret) {
				t.Errorf("%s への予定の一覧に %s が入っています", v.name, secret)
			}
		}
	}

	// 見られる範囲の外には出さない: ほかの部署の一覧・ほかの人の「わたしの予定」・部屋の予約の一覧
	for _, v := range []struct {
		name  string
		c     *client
		query string
	}{
		{"ほかの部署の人の、自分の部署の一覧", lh.other, fmt.Sprintf("%s&department_id=%d", week, lh.factoryDept)},
		{"ほかの部署の人の、わたしの予定", lh.other, week},
		{"同じ部署の人の、わたしの予定", lh.coworker, week},
		{"部屋の予約の一覧", lh.coworker, week + "&rooms=1"},
	} {
		if list, _, _ := scheduleLeaveOf(t, v.c, v.query); len(list) != 0 {
			t.Errorf("%s に休暇が出ています: %s", v.name, slDays(list))
		}
	}

	// 承認済みの休暇を取り消すと、すぐに予定から消える
	if r := lh.emp.do("POST", fmt.Sprintf("/api/leave/requests/%d/cancel", full), map[string]any{"reason": "予定が変わったため"}); r.status != http.StatusOK {
		t.Fatalf("取り消せません: %d %s", r.status, r.errorMessage())
	}
	for name, c := range map[string]*client{"本人": lh.emp, "同じ部署の人": lh.coworker} {
		if list, _, _ := scheduleLeaveOf(t, c, week+"&all=1"); slDays(list) != "2026-09-15 am 休暇（午前）" {
			t.Errorf("取り消した後に %s に見える休暇: %s", name, slDays(list))
		}
	}
}

func TestScheduleLeaveNoDuplicateAfterReturnOverHTTP(t *testing.T) {
	lh := newLeaveScheduleHarness(t)
	const week = "from=2026-09-14&to=2026-09-20&all=1"

	first := lh.requestLeave("2026-09-14", "2026-09-15", "full", "sl-dup-0001")
	if r := lh.decide(first, "return", "日付を確かめてください"); r.status != http.StatusOK {
		t.Fatalf("差し戻せません: %d %s", r.status, r.errorMessage())
	}
	if list, _, _ := scheduleLeaveOf(t, lh.coworker, week); len(list) != 0 {
		t.Fatalf("差し戻した休暇が出ています: %s", slDays(list))
	}
	// 差し戻された人が同じ日を申請し直し、承認される
	second := lh.requestLeave("2026-09-14", "2026-09-15", "full", "sl-dup-0002")
	if r := lh.decide(second, "approve", slComment); r.status != http.StatusOK {
		t.Fatalf("承認できません: %d %s", r.status, r.errorMessage())
	}
	// 同じ承認をもう一度送る（二度押し）・同じ申請の再送（同じ送信の識別子）は、二重にならない
	if r := lh.decide(second, "approve", slComment); r.status == http.StatusOK {
		t.Fatal("承認済みの申請をもう一度承認できました")
	}
	if again := lh.requestLeave("2026-09-14", "2026-09-15", "full", "sl-dup-0002"); again != second {
		t.Fatalf("同じ送信の再送が別の申請になりました: %d と %d", again, second)
	}

	const want = "2026-09-14 full 休暇,2026-09-15 full 休暇"
	for name, c := range map[string]*client{"本人": lh.emp, "同じ部署の人": lh.coworker, "ほかの部署の人": lh.other, "管理者": lh.admin} {
		if list, _, _ := scheduleLeaveOf(t, c, week); slDays(list) != want {
			t.Errorf("%s に見える休暇: %s（想定 %s）", name, slDays(list), want)
		}
	}
	own, _, _ := scheduleLeaveOf(t, lh.emp, week)
	for _, e := range own {
		if e.RequestID != second {
			t.Errorf("申請し直した申請ではない休暇が出ています: %+v", e)
		}
	}
}

func TestScheduleLeaveFollowsModulesOverHTTP(t *testing.T) {
	lh := newLeaveScheduleHarness(t)
	ctx := context.Background()
	const week = "from=2026-09-14&to=2026-09-20&all=1"
	id := lh.requestLeave("2026-09-14", "2026-09-14", "pm", "sl-mod-0001")
	if r := lh.decide(id, "approve", slComment); r.status != http.StatusOK {
		t.Fatalf("承認できません: %d %s", r.status, r.errorMessage())
	}
	const want = "2026-09-14 pm 休暇（午後）"
	if list, _, _ := scheduleLeaveOf(t, lh.coworker, week); slDays(list) != want {
		t.Fatalf("休暇の表示: %s（想定 %s）", slDays(list), want)
	}

	// 休暇管理を無効にすると、予定の一覧は使えたまま、休暇だけが出なくなる（空の [] で返す）
	if _, err := modules.Disable(ctx, lh.db, modules.Leave, nil); err != nil {
		t.Fatal(err)
	}
	if list, _, _ := scheduleLeaveOf(t, lh.coworker, week); len(list) != 0 {
		t.Fatalf("休暇管理を無効にしても休暇が出ています: %s", slDays(list))
	}
	// 有効に戻せば元どおり出る（休暇のデータは消していない）
	if _, err := modules.Enable(ctx, lh.db, modules.Leave, true, nil); err != nil {
		t.Fatal(err)
	}
	if list, _, _ := scheduleLeaveOf(t, lh.coworker, week); slDays(list) != want {
		t.Fatalf("有効に戻した後の休暇: %s", slDays(list))
	}

	// スケジューラを無効にすると、予定の一覧そのものが使えない（休暇も出ない）
	if _, err := modules.Disable(ctx, lh.db, modules.Schedule, nil); err != nil {
		t.Fatal(err)
	}
	if r := lh.coworker.do("GET", "/api/schedule/events?"+week, nil); errorCode(t, r) != "module_disabled" {
		t.Fatalf("スケジューラを無効にしても予定の一覧が使えます: %d %s", r.status, r.errorMessage())
	}
}
