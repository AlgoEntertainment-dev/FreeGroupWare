package leave_test

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"sync"
	"testing"

	"gyomu/app/internal/approval"
	"gyomu/app/internal/leave"
	"gyomu/app/internal/testfixture"
)

// 予定の画面に重ねて出す休暇（open-issues P3-9 休暇と予定の連動）: 承認済みだけを出す・半休・
// 本人以外には「休暇」と午前・午後だけ・二重にならない・予定の一覧と同じ範囲、を実際の DB で確かめる。

func (e *lenv) scheduleDays(f leave.ScheduleFilter) []leave.ScheduleDay {
	e.t.Helper()
	list, err := e.svc.ScheduleDays(e.ctx, f)
	if err != nil {
		e.t.Fatalf("予定に出す休暇を読めません: %v", err)
	}
	return list
}

// act は部長として、休暇の申請の承認の操作（差戻し・却下など）をする。
func (e *lenv) act(id int64, action, comment string) {
	e.t.Helper()
	req, err := e.eng.Current(e.ctx, leave.TargetLeave, id)
	if err != nil || req == nil {
		e.t.Fatalf("承認の申請が見つかりません: %v", err)
	}
	if _, err := e.eng.Act(e.ctx, approval.ActInput{RequestID: req.ID, Action: action, ActorUserID: e.boss.UserID, Comment: comment}); err != nil {
		e.t.Fatalf("承認の操作（%s）に失敗しました: %v", action, err)
	}
}

// dayList は「日 取り方」を並べる（比べやすくする）。
func dayList(list []leave.ScheduleDay) string {
	out := []string{}
	for _, d := range list {
		out = append(out, d.Date+" "+d.Unit)
	}
	return strings.Join(out, ",")
}

// 承認された休暇だけが出る。承認待ち・取下げ・差戻し・却下は出ず、取り消すとすぐに消える。予定の表に写しは作らない。
func TestScheduleDaysShowOnlyApprovedLeave(t *testing.T) {
	e := newLEnv(t)
	e.grant(e.satoEmp, "2026-04-01", 10000)
	e.route()
	week := leave.ScheduleFilter{From: "2026-09-14", To: "2026-09-20"}

	approved := e.mustSubmit(e.satoEmp, e.annual, "2026-09-14", "2026-09-14", "full")
	withdrawn := e.mustSubmit(e.satoEmp, e.annual, "2026-09-15", "2026-09-15", "full")
	returned := e.mustSubmit(e.satoEmp, e.annual, "2026-09-16", "2026-09-16", "full")
	rejected := e.mustSubmit(e.satoEmp, e.annual, "2026-09-17", "2026-09-17", "full")
	e.mustSubmit(e.satoEmp, e.annual, "2026-09-18", "2026-09-18", "full") // 承認待ちのまま
	if got := e.scheduleDays(week); len(got) != 0 {
		t.Fatalf("承認待ちの休暇が予定に出ています: %s", dayList(got))
	}

	e.approve(approved)
	if err := e.svc.Withdraw(e.ctx, withdrawn, e.sato); err != nil {
		t.Fatal(err)
	}
	e.act(returned, approval.ActionReturn, "日付を確かめてください")
	e.act(rejected, approval.ActionReject, "この週は人が足りません")
	for id, want := range map[int64]string{approved: "approved", withdrawn: "withdrawn", returned: "returned", rejected: "rejected"} {
		if n := e.count(`SELECT COUNT(*) FROM leave_request WHERE id = ? AND status = ?`, id, want); n != 1 {
			t.Fatalf("申請 %d の状態が %s になっていません", id, want)
		}
	}
	got := e.scheduleDays(week)
	if s := dayList(got); s != "2026-09-14 full" {
		t.Fatalf("予定に出る休暇: %s（承認済みの 9/14 だけのはず）", s)
	}
	if d := got[0]; d.EmployeeID != e.satoEmp || d.EmployeeName != "佐藤 花子" || d.Label != "休暇" {
		t.Fatalf("予定に出る休暇の中身: %+v", d)
	}

	// 承認済みの休暇を取り消すと、すぐに予定から消える
	if err := e.svc.Cancel(e.ctx, approved, "予定が変わったため", e.sato); err != nil {
		t.Fatal(err)
	}
	if got := e.scheduleDays(week); len(got) != 0 {
		t.Fatalf("取り消した休暇が予定に残っています: %s", dayList(got))
	}
	// 予定の表には写しの行を作らない（見るたびに休暇の表から組み立てる）
	if n := e.count(`SELECT COUNT(*) FROM schedule_event`); n != 0 {
		t.Fatalf("休暇から予定の行が作られています: %d 件", n)
	}
}

// 半休は午前・午後を分けて出す。1 日の休暇は、申請の対象の日（所定の出勤日）だけに出る（土日には出ない）。
func TestScheduleDaysHalfDaysAndWorkdaysOnly(t *testing.T) {
	e := newLEnv(t)
	e.noApproval()
	e.grant(e.satoEmp, "2026-04-01", 10000)
	e.mustSubmit(e.satoEmp, e.annual, "2026-09-11", "2026-09-14", "full") // 金〜月
	e.mustSubmit(e.satoEmp, e.annual, "2026-09-16", "2026-09-16", "pm")
	e.mustSubmit(e.satoEmp, e.annual, "2026-09-16", "2026-09-16", "am")
	e.mustSubmit(e.satoEmp, e.special, "2026-09-17", "2026-09-17", "am")

	got := e.scheduleDays(leave.ScheduleFilter{From: "2026-09-07", To: "2026-09-20"})
	if s := dayList(got); s != "2026-09-11 full,2026-09-14 full,2026-09-16 am,2026-09-16 pm,2026-09-17 am" {
		t.Fatalf("予定に出る休暇の日: %s", s)
	}
	labels := map[string]string{}
	for _, d := range got {
		labels[d.Date+" "+d.Unit] = d.Label
	}
	if labels["2026-09-11 full"] != "休暇" || labels["2026-09-16 am"] != "休暇（午前）" || labels["2026-09-16 pm"] != "休暇（午後）" {
		t.Fatalf("休暇の表示: %v", labels)
	}
	// 期間の外の日は出さない
	if s := dayList(e.scheduleDays(leave.ScheduleFilter{From: "2026-09-15", To: "2026-09-16"})); s != "2026-09-16 am,2026-09-16 pm" {
		t.Fatalf("期間を絞ったときの休暇: %s", s)
	}
}

// 本人には休暇の種類と申請の番号も返し、本人以外（社員とひも付いていない人も）には「休暇」と午前・午後だけを返す。
func TestScheduleDaysHideDetailsFromOthers(t *testing.T) {
	e := newLEnv(t)
	e.noApproval()
	id := e.mustSubmit(e.satoEmp, e.special, "2026-09-15", "2026-09-15", "am")
	f := leave.ScheduleFilter{From: "2026-09-14", To: "2026-09-20", ViewerEmployeeID: &e.satoEmp}

	own := e.scheduleDays(f)
	if len(own) != 1 || !own[0].Own || own[0].RequestID != id || own[0].TypeName != "特別休暇（慶弔など）" || own[0].Label != "休暇（午前）" {
		t.Fatalf("本人に見せる休暇: %+v", own)
	}
	for name, viewer := range map[string]*int64{"同じ部署の人": &e.bossEmp, "社員とひも付いていない人": nil} {
		f.ViewerEmployeeID = viewer
		list := e.scheduleDays(f)
		if len(list) != 1 {
			t.Fatalf("%s に見せる休暇の件数: %d", name, len(list))
		}
		d := list[0]
		if d.Own || d.RequestID != 0 || d.TypeName != "" || d.Label != "休暇（午前）" || d.EmployeeName != "佐藤 花子" {
			t.Fatalf("%s に見せる休暇: %+v", name, d)
		}
		if want := fmt.Sprintf("leave-%d-2026-09-15-am", e.satoEmp); d.Key != want {
			t.Fatalf("%s に見せる識別子: %s（申請の番号を含めない %s のはず）", name, d.Key, want)
		}
		raw, err := json.Marshal(d)
		if err != nil {
			t.Fatal(err)
		}
		var m map[string]any
		if err := json.Unmarshal(raw, &m); err != nil {
			t.Fatal(err)
		}
		keys := make([]string, 0, len(m))
		for k := range m {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		if got := strings.Join(keys, ","); got != "date,employee_id,employee_name,key,label,own,unit" {
			t.Fatalf("%s への JSON の項目: %s", name, got)
		}
		for _, secret := range []string{"特別休暇", "慶弔", "私用"} {
			if strings.Contains(string(raw), secret) {
				t.Fatalf("%s への JSON に %q が入っています: %s", name, secret, raw)
			}
		}
	}
}

// 差し戻した申請を出し直して承認しても、同じ承認をもう一度送っても、1 日が 2 つの付与にまたがっても、
// 同時にいくつ読んでも、同じ日は 1 件だけ出る。
func TestScheduleDaysNeverDuplicate(t *testing.T) {
	e := newLEnv(t)
	e.grant(e.satoEmp, "2025-10-01", 500) // 0.5 日だけの古い付与（9/14 の 1 日は 2 つの付与にまたがる）
	e.grant(e.satoEmp, "2026-04-01", 10000)
	e.route()
	week := leave.ScheduleFilter{From: "2026-09-14", To: "2026-09-20", ViewerEmployeeID: &e.satoEmp}

	first := e.mustSubmit(e.satoEmp, e.annual, "2026-09-14", "2026-09-15", "full")
	e.act(first, approval.ActionReturn, "日付を確かめてください")
	if got := e.scheduleDays(week); len(got) != 0 {
		t.Fatalf("差し戻した休暇が予定に出ています: %s", dayList(got))
	}
	second := e.mustSubmit(e.satoEmp, e.annual, "2026-09-14", "2026-09-15", "full")
	e.approve(second)
	// 同じ承認をもう一度送っても受け付けない（承認の受け口は二度走らない）
	req, err := e.eng.Current(e.ctx, leave.TargetLeave, second)
	if err != nil || req == nil {
		t.Fatalf("承認の申請が見つかりません: %v", err)
	}
	if _, err := e.eng.Act(e.ctx, approval.ActInput{RequestID: req.ID, Action: approval.ActionApprove, ActorUserID: e.boss.UserID}); err == nil {
		t.Fatal("承認済みの申請をもう一度承認できました")
	}
	if n := e.count(`SELECT COUNT(*) FROM leave_usage WHERE request_id = ? AND used_on = '2026-09-14'`, second); n != 2 {
		t.Fatalf("9/14 の取得の記録 = %d（2 つの付与にまたがるはず）", n)
	}

	const want = "2026-09-14 full,2026-09-15 full"
	got := e.scheduleDays(week)
	if s := dayList(got); s != want {
		t.Fatalf("予定に出る休暇: %s（想定 %s）", s, want)
	}
	for _, d := range got {
		if d.RequestID != second {
			t.Fatalf("申請し直した申請ではない休暇が出ています: %+v", d)
		}
	}

	// 同時にいくつ読んでも同じ（読むだけで、何も書かない）
	var wg sync.WaitGroup
	results := make([]string, 8)
	errs := make([]error, 8)
	for i := range results {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			list, err := e.svc.ScheduleDays(e.ctx, week)
			results[i], errs[i] = dayList(list), err
		}(i)
	}
	wg.Wait()
	for i := range results {
		if errs[i] != nil || results[i] != want {
			t.Fatalf("同時に読んだ %d 件目: %s %v", i, results[i], errs[i])
		}
	}
	if n := e.count(`SELECT COUNT(*) FROM schedule_event`); n != 0 {
		t.Fatalf("休暇から予定の行が作られています: %d 件", n)
	}
}

// だれの休暇を出すかは予定の一覧と同じ: その人（部署より優先）・部署のみんな・全員。削除した社員の休暇は出さない。
func TestScheduleDaysFollowScheduleScopes(t *testing.T) {
	e := newLEnv(t)
	e.noApproval()
	sales := testfixture.Department(t, e.db, "S02", "営業部", 0)
	tanaka := testfixture.Employee(t, e.db, "E003", "田中", "三郎", sales)
	e.mustSubmit(e.satoEmp, e.special, "2026-09-14", "2026-09-14", "full")
	e.mustSubmit(tanaka, e.special, "2026-09-14", "2026-09-14", "pm")
	e.mustSubmit(e.bossEmp, e.special, "2026-09-15", "2026-09-15", "full")

	who := func(f leave.ScheduleFilter) string {
		t.Helper()
		f.From, f.To = "2026-09-14", "2026-09-20"
		out := []string{}
		for _, d := range e.scheduleDays(f) {
			out = append(out, d.EmployeeName+" "+d.Date)
		}
		return strings.Join(out, ",")
	}
	for _, c := range []struct {
		name string
		f    leave.ScheduleFilter
		want string
	}{
		{"全員", leave.ScheduleFilter{}, "佐藤 花子 2026-09-14,田中 三郎 2026-09-14,鈴木 一郎 2026-09-15"},
		{"その人", leave.ScheduleFilter{EmployeeID: e.satoEmp}, "佐藤 花子 2026-09-14"},
		{"部署のみんな（工事部）", leave.ScheduleFilter{DepartmentID: e.dept}, "佐藤 花子 2026-09-14,鈴木 一郎 2026-09-15"},
		{"部署のみんな（営業部）", leave.ScheduleFilter{DepartmentID: sales}, "田中 三郎 2026-09-14"},
		{"その人と部署の両方（その人を優先）", leave.ScheduleFilter{EmployeeID: e.satoEmp, DepartmentID: sales}, "佐藤 花子 2026-09-14"},
	} {
		if got := who(c.f); got != c.want {
			t.Errorf("%s: %s（想定 %s）", c.name, got, c.want)
		}
	}

	e.exec(`UPDATE employee SET deleted_at = '2026-09-11T00:00:00Z' WHERE id = ?`, tanaka)
	if got := who(leave.ScheduleFilter{}); got != "佐藤 花子 2026-09-14,鈴木 一郎 2026-09-15" {
		t.Errorf("削除した社員の休暇が出ています: %s", got)
	}

	for _, f := range []leave.ScheduleFilter{
		{From: "2026-09-20", To: "2026-09-14"},
		{From: "9/14", To: "2026-09-20"},
		{From: "2026-09-01", To: "2026-11-30"},
	} {
		if _, err := e.svc.ScheduleDays(e.ctx, f); err == nil {
			t.Errorf("正しくない期間 %s〜%s を受け付けました", f.From, f.To)
		}
	}
}
