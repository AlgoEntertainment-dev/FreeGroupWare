package server_test

import (
	"context"
	"fmt"
	"net/http"
	"testing"

	"gyomu/app/internal/approval"
)

// ---------------------------------------------------------------------------
// 年次有給休暇の日付の境目（付与の日・うるう日・年 5 日の期間・2 年の時効）をテスト用の時計と API で確かめる。
//
// 付与は自動では作られない（付与の日が近い・過ぎた人を「付与の提案」に出し、管理者が確かめて付与する）。
// 業務の DB の日時は書き換えない。入社日も社員名簿の API で登録する。データは架空のもの。
// ---------------------------------------------------------------------------

type leaveProposal struct {
	Employee struct {
		ID int64 `json:"id"`
	} `json:"employee"`
	DueOn      string `json:"due_on"`
	GrantIndex int    `json:"grant_index"`
	Days       int    `json:"days"`
	Overdue    bool   `json:"overdue"`
}

type leaveGrant struct {
	ID             int64  `json:"id"`
	GrantedOn      string `json:"granted_on"`
	ExpiresOn      string `json:"expires_on"`
	DaysMilli      int    `json:"days_milli"`
	UsedMilli      int    `json:"used_milli"`
	RemainingMilli int    `json:"remaining_milli"`
	Expired        bool   `json:"expired"`
	NotYet         bool   `json:"not_yet"`
}

type leaveObligation struct {
	Employee struct {
		ID int64 `json:"id"`
	} `json:"employee"`
	GrantedOn     string `json:"granted_on"`
	Deadline      string `json:"deadline"`
	TakenMilli    int    `json:"taken_milli"`
	RequiredMilli int    `json:"required_milli"`
	ShortMilli    int    `json:"short_milli"`
	DaysLeft      int    `json:"days_left"`
	Level         string `json:"level"`
}

type leaveBalance struct {
	TypeCode       string `json:"type_code"`
	RemainingMilli int    `json:"remaining_milli"`
	NextExpiryOn   string `json:"next_expiry_on"`
}

func annualTypeID(t *testing.T, c *client) int64 {
	t.Helper()
	var out struct {
		Items []struct {
			ID   int64  `json:"id"`
			Code string `json:"code"`
		} `json:"items"`
	}
	c.do("GET", "/api/leave/types", nil).decode(t, &out)
	for _, it := range out.Items {
		if it.Code == "annual" {
			return it.ID
		}
	}
	t.Fatalf("年次有給休暇の種類がありません: %+v", out.Items)
	return 0
}

func proposalsFor(t *testing.T, c *client, empID int64) []leaveProposal {
	t.Helper()
	res := c.do("GET", "/api/leave/proposals", nil)
	if res.status != http.StatusOK {
		t.Fatalf("付与の提案: %d %s", res.status, res.errorMessage())
	}
	var out struct {
		Items []leaveProposal `json:"items"`
	}
	res.decode(t, &out)
	list := []leaveProposal{}
	for _, it := range out.Items {
		if it.Employee.ID == empID {
			list = append(list, it)
		}
	}
	return list
}

func grantsOf(t *testing.T, c *client, empID int64) []leaveGrant {
	t.Helper()
	res := c.do("GET", fmt.Sprintf("/api/leave/grants?employee_id=%d", empID), nil)
	if res.status != http.StatusOK {
		t.Fatalf("付与の一覧: %d %s", res.status, res.errorMessage())
	}
	var out struct {
		Items []leaveGrant `json:"items"`
	}
	res.decode(t, &out)
	return out.Items
}

func obligationsOf(t *testing.T, c *client, empID int64) []leaveObligation {
	t.Helper()
	res := c.do("GET", "/api/leave/mandatory", nil)
	if res.status != http.StatusOK {
		t.Fatalf("年 5 日の取得の状況: %d %s", res.status, res.errorMessage())
	}
	var out struct {
		Items []leaveObligation `json:"items"`
	}
	res.decode(t, &out)
	list := []leaveObligation{}
	for _, it := range out.Items {
		if it.Employee.ID == empID {
			list = append(list, it)
		}
	}
	return list
}

// annualBalance は年次有給休暇の残り（今日の時点で使える付与だけを数える）。付与が無ければゼロ値。
func annualBalance(t *testing.T, c *client, empID int64) leaveBalance {
	t.Helper()
	res := c.do("GET", fmt.Sprintf("/api/leave/summary?employee_id=%d", empID), nil)
	if res.status != http.StatusOK {
		t.Fatalf("休暇の残り: %d %s", res.status, res.errorMessage())
	}
	var out struct {
		Balances []leaveBalance `json:"balances"`
	}
	res.decode(t, &out)
	for _, b := range out.Balances {
		if b.TypeCode == "annual" {
			return b
		}
	}
	return leaveBalance{TypeCode: "annual"}
}

// setHiredOn は社員名簿の入社日を API で変える（画面と同じく、読んだものを変えて保存する）。
func setHiredOn(t *testing.T, c *client, empID int64, hiredOn string) {
	t.Helper()
	res := c.do("GET", fmt.Sprintf("/api/employees/%d", empID), nil)
	if res.status != http.StatusOK {
		t.Fatalf("社員を開けません: %d %s", res.status, res.errorMessage())
	}
	var body map[string]any
	res.decode(t, &body)
	body["hired_on"] = hiredOn
	mustStatus(t, c.do("PATCH", fmt.Sprintf("/api/employees/%d", empID), body), http.StatusOK, "入社日の登録")
}

// createEmployee は社員名簿に社員を登録する（入社日つき）。
func createEmployee(t *testing.T, c *client, no, last, first, hiredOn string, dept int64) int64 {
	t.Helper()
	return createdID(t, c.do("POST", "/api/employees", map[string]any{
		"employee_no": no, "last_name": last, "first_name": first, "department_id": dept,
		"hired_on": hiredOn, "employment_type": "fulltime", "status": "active",
	}), "社員の登録 "+no)
}

// grantAnnual は付与の提案から年次有給休暇を付与する（出勤率 8 割以上を確かめた印つき・時効は既定の 2 年）。
func (p *clockPeople) grantAnnual(typeID, empID int64, grantedOn string, daysMilli int) int64 {
	p.t.Helper()
	return createdID(p.t, p.admin.do("POST", "/api/leave/grants", map[string]any{
		"employee_id": empID, "type_id": typeID, "granted_on": grantedOn, "days_milli": daysMilli,
		"source": "auto", "attendance_confirmed": true, "basis": "付与の提案から（出勤率 8 割以上を確認）",
	}), "年次有給休暇の付与 "+grantedOn)
}

func (p *clockPeople) requestLeave(typeID int64, from, to, key string) response {
	p.t.Helper()
	return p.emp.do("POST", "/api/leave/requests", map[string]any{
		"type_id": typeID, "start_date": from, "end_date": to, "unit": "full", "reason": "私用のため", "request_key": key})
}

// approve は部長が手続き（target・id）を承認する（時刻はサーバーの時計）。
func (p *clockPeople) approve(target string, id int64) {
	p.t.Helper()
	req, err := approval.NewEngine(p.db).Current(context.Background(), target, id)
	if err != nil || req == nil {
		p.t.Fatalf("承認の申請が見つかりません（%s %d）: %v", target, id, err)
	}
	// 画面と同じく、読み込んだときの版を送る（版の無い承認は断る。二重処理の防止）
	mustStatus(p.t, p.boss.do("POST", fmt.Sprintf("/api/approvals/%d/act", req.ID), map[string]any{"action": "approve", "comment": "承認します", "version": req.Version}),
		http.StatusOK, "承認")
}

// 雇入れ 2027-08-29 の人: 6 か月後の最初の付与の日はうるう日（2028-02-29）。
//   - 付与の提案は 30 日前から出て、付与の日の 0:00 から「付与の日を過ぎている」になる
//   - 時効（2 年）は 2030-02-28 まで（2030-02-29 が無いため）。3/1 からは残りに数えない
//   - 年 5 日の期間は付与の日から 1 年（2029-02-28 まで）。期限の 90 日前から「注意」、期限の翌日から「期限切れ」
//   - 次の付与（1 年 6 か月）は 2029-02-29 が無いため 2029-03-01
//   - うるう日をまたぐ休暇: 付与の前の日（2/28）は付与の日数を使えない。2/29〜3/1 の 2 日は使える
func TestClockAnnualLeaveGrantOnLeapDayObligationAndExpiry(t *testing.T) {
	// 2028-02-28 は月曜
	p := newClockPeople(t, jst(2028, 2, 28, 9, 0, 0))
	p.route("leave_request")
	setHiredOn(t, p.admin, p.empID, "2027-08-29")
	annual := annualTypeID(t, p.admin)

	if ps := proposalsFor(t, p.admin, p.empID); len(ps) != 1 || ps[0].DueOn != "2028-02-29" || ps[0].GrantIndex != 0 || ps[0].Days != 10 || ps[0].Overdue {
		t.Fatalf("2/28 の付与の提案（翌日のうるう日が付与の日）: %+v", ps)
	}
	p.clk.Set(jst(2028, 2, 29, 0, 0, 1))
	if ps := proposalsFor(t, p.admin, p.empID); len(ps) != 1 || !ps[0].Overdue {
		t.Fatalf("2/29 0:00 の付与の提案（付与の日を過ぎている）: %+v", ps)
	}
	gid := p.grantAnnual(annual, p.empID, "2028-02-29", 10000)
	if gs := grantsOf(t, p.admin, p.empID); len(gs) != 1 || gs[0].ID != gid || gs[0].GrantedOn != "2028-02-29" || gs[0].ExpiresOn != "2030-02-28" ||
		gs[0].RemainingMilli != 10000 || gs[0].Expired || gs[0].NotYet {
		t.Fatalf("うるう日の付与（時効は 2030-02-28 まで）: %+v", gs)
	}
	if ps := proposalsFor(t, p.admin, p.empID); len(ps) != 0 {
		t.Fatalf("付与したあとも提案に残っています: %+v", ps)
	}

	// うるう日をまたぐ休暇。2/28（付与の前の日）を含むと、その日に使える付与が無い
	p.clk.Set(jst(2028, 2, 29, 10, 0, 0))
	if res := p.requestLeave(annual, "2028-02-28", "2028-03-01", "clock-leave-0001"); res.status != http.StatusConflict || errorCode(t, res) != "over_balance" {
		t.Fatalf("付与の前の日を含む休暇: %d %s", res.status, res.body)
	}
	// 2/29〜3/1（火・水）の 2 日: 申請は 2/29 23:59、承認は翌日 3/1 0:01（時刻はサーバーの時計）
	p.clk.Set(jst(2028, 2, 29, 23, 59, 0))
	id := createdID(t, p.requestLeave(annual, "2028-02-29", "2028-03-01", "clock-leave-0002"), "うるう日をまたぐ休暇の申請")
	p.clk.Set(jst(2028, 3, 1, 0, 1, 0))
	p.approve("leave_request", id)
	var detail struct {
		Request struct {
			Status    string `json:"status"`
			DaysMilli int    `json:"days_milli"`
			CreatedAt string `json:"created_at"`
			DecidedAt string `json:"decided_at"`
		} `json:"request"`
	}
	p.emp.do("GET", fmt.Sprintf("/api/leave/requests/%d", id), nil).decode(t, &detail)
	if r := detail.Request; r.Status != "approved" || r.DaysMilli != 2000 || r.CreatedAt != "2028-02-29T14:59:00Z" || r.DecidedAt != "2028-02-29T15:01:00Z" {
		t.Fatalf("うるう日をまたぐ休暇: %+v", r)
	}
	if gs := grantsOf(t, p.admin, p.empID); len(gs) != 1 || gs[0].UsedMilli != 2000 || gs[0].RemainingMilli != 8000 {
		t.Fatalf("休暇のあとの付与の残り: %+v", gs)
	}

	// 年 5 日: 期間は 2028-02-29〜2029-02-28。取った 2 日を数えて、あと 3 日
	check := func(when string, wantLeft int, wantLevel string) {
		t.Helper()
		ob := obligationsOf(t, p.admin, p.empID)
		if len(ob) != 1 || ob[0].GrantedOn != "2028-02-29" || ob[0].Deadline != "2029-02-28" || ob[0].TakenMilli != 2000 ||
			ob[0].RequiredMilli != 5000 || ob[0].ShortMilli != 3000 || ob[0].DaysLeft != wantLeft || ob[0].Level != wantLevel {
			t.Fatalf("%s の年 5 日の状況（残り %d 日・%s のはず）: %+v", when, wantLeft, wantLevel, ob)
		}
	}
	check("2028-03-01", 364, "info")
	p.clk.Set(jst(2028, 11, 29, 12, 0, 0))
	check("期限の 91 日前", 91, "info")
	p.clk.Set(jst(2028, 11, 30, 0, 0, 0))
	check("期限の 90 日前", 90, "caution")

	// 期限の日（2029-02-28）: まだ「注意」。次の付与の日（2029-02-29 が無いため 3/1）は 30 日以内なので提案に出る
	p.clk.Set(jst(2029, 2, 28, 23, 59, 59))
	check("期限の日", 0, "caution")
	if ps := proposalsFor(t, p.admin, p.empID); len(ps) != 1 || ps[0].DueOn != "2029-03-01" || ps[0].GrantIndex != 1 || ps[0].Days != 11 || ps[0].Overdue {
		t.Fatalf("1 年 6 か月の付与の提案: %+v", ps)
	}
	p.clk.Set(jst(2029, 3, 1, 0, 0, 0))
	check("期限の翌日", -1, "exceeded")
	if ps := proposalsFor(t, p.admin, p.empID); len(ps) != 1 || !ps[0].Overdue {
		t.Fatalf("3/1 0:00 の付与の提案（付与の日を過ぎている）: %+v", ps)
	}

	// 時効: 2030-02-28 までは残りに数え、3/1 の 0:00 から数えない
	p.clk.Set(jst(2030, 2, 28, 23, 59, 59))
	if gs := grantsOf(t, p.admin, p.empID); len(gs) != 1 || gs[0].Expired || gs[0].RemainingMilli != 8000 {
		t.Fatalf("時効の日の付与: %+v", gs)
	}
	if b := annualBalance(t, p.admin, p.empID); b.RemainingMilli != 8000 || b.NextExpiryOn != "2030-02-28" {
		t.Fatalf("時効の日の残り: %+v", b)
	}
	p.clk.Set(jst(2030, 3, 1, 0, 0, 0))
	if gs := grantsOf(t, p.admin, p.empID); len(gs) != 1 || !gs[0].Expired || gs[0].RemainingMilli != 0 {
		t.Fatalf("時効の翌日の付与: %+v", gs)
	}
	if b := annualBalance(t, p.admin, p.empID); b.RemainingMilli != 0 || b.NextExpiryOn != "" {
		t.Fatalf("時効の翌日の残り: %+v", b)
	}
}

// 2028-02-29 に雇い入れた人: 最初の付与は 6 か月後の 2028-08-29、次は 2029-08-29（付与の日から 1 年ごと）。
// 2027-08-30・08-31 に雇い入れた人は、6 か月後の応当日（2/30・2/31）が無いため 2028-03-01 が付与の日。
func TestClockAnnualLeaveAnniversaryForLeapDayHire(t *testing.T) {
	p := newClockPeople(t, jst(2028, 2, 29, 10, 0, 0))
	annual := annualTypeID(t, p.admin)
	leapHire := createEmployee(t, p.admin, "E003", "田中", "うるう", "2028-02-29", p.dept)
	aug30 := createEmployee(t, p.admin, "E004", "高橋", "八月", "2027-08-30", p.dept)
	aug31 := createEmployee(t, p.admin, "E005", "伊藤", "月末", "2027-08-31", p.dept)

	if ps := proposalsFor(t, p.admin, leapHire); len(ps) != 0 {
		t.Fatalf("雇い入れた日に付与の提案が出ました: %+v", ps)
	}
	for name, id := range map[string]int64{"8/30 雇入れ": aug30, "8/31 雇入れ": aug31} {
		if ps := proposalsFor(t, p.admin, id); len(ps) != 1 || ps[0].DueOn != "2028-03-01" || ps[0].Overdue || ps[0].Days != 10 {
			t.Fatalf("%s の付与の提案（2028-03-01 のはず）: %+v", name, ps)
		}
	}

	// 付与の日（8/29）の 30 日前（7/30）から提案に出る。7/29 はまだ出ない
	p.clk.Set(jst(2028, 7, 29, 23, 59, 59))
	if ps := proposalsFor(t, p.admin, leapHire); len(ps) != 0 {
		t.Fatalf("7/29 に付与の提案が出ました: %+v", ps)
	}
	p.clk.Set(jst(2028, 7, 30, 0, 0, 0))
	if ps := proposalsFor(t, p.admin, leapHire); len(ps) != 1 || ps[0].DueOn != "2028-08-29" || ps[0].GrantIndex != 0 || ps[0].Days != 10 || ps[0].Overdue {
		t.Fatalf("7/30 の付与の提案: %+v", ps)
	}
	p.clk.Set(jst(2028, 8, 29, 0, 0, 0))
	if ps := proposalsFor(t, p.admin, leapHire); len(ps) != 1 || !ps[0].Overdue {
		t.Fatalf("8/29 の付与の提案（付与の日を過ぎている）: %+v", ps)
	}
	p.grantAnnual(annual, leapHire, "2028-08-29", 10000)
	if gs := grantsOf(t, p.admin, leapHire); len(gs) != 1 || gs[0].ExpiresOn != "2030-08-28" {
		t.Fatalf("8/29 の付与（時効は 2030-08-28 まで）: %+v", gs)
	}

	// 次の付与は 2029-08-29（11 日）。30 日前の 7/30 から提案に出る
	p.clk.Set(jst(2029, 7, 30, 0, 0, 0))
	if ps := proposalsFor(t, p.admin, leapHire); len(ps) != 1 || ps[0].DueOn != "2029-08-29" || ps[0].GrantIndex != 1 || ps[0].Days != 11 || ps[0].Overdue {
		t.Fatalf("1 年 6 か月の付与の提案: %+v", ps)
	}
}
