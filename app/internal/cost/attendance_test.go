package cost_test

// 勤怠と案件の作業時間の突き合わせの試験（2026-09-25 の持ち主の指示 §4-⑧）。
//
// 見るところ
//   - **原価の労務費は変わらない**（勤怠を足さない＝二重計上しない）
//   - 実働時間 − 案件に付けた時間 = どの案件にも付いていない時間
//   - 案件に付けた時間が実働を超えたら「実働より多い」と分かる
//   - 締めていない勤怠の日数が出る

import (
	"testing"

	"gyomu/app/internal/cost"
	"gyomu/app/internal/project"
)

// project は案件を 1 件作る。
func (c *chain) project(t *testing.T, name string) int64 {
	t.Helper()
	id, err := c.proj.Create(c.ctx, project.Input{Name: name, RevenueAmount: 1000000}, c.admin)
	if err != nil {
		t.Fatalf("案件を作れません: %v", err)
	}
	return id
}

// workLog は、その日の作業時間を案件へ付ける。
func (c *chain) workLog(t *testing.T, projectID int64, day string, minutes int) {
	t.Helper()
	if _, err := c.cost.AddWorkLog(c.ctx, cost.WorkLogInput{
		EmployeeID: c.satoEmp, ProjectID: projectID, WorkDate: day, Minutes: minutes,
	}, c.sato); err != nil {
		t.Fatalf("作業時間を付けられません: %v", err)
	}
}

// attendance は、その社員のその日の勤怠を入れる。
func (c *chain) attendance(t *testing.T, empID int64, day string, workMinutes, overtime int) {
	t.Helper()
	if _, err := c.db.Write().ExecContext(c.ctx, `
        INSERT INTO attendance_day (employee_id, work_date, period, work_minutes, overtime_minutes,
                                    created_at, updated_at)
        VALUES (?, ?, ?, ?, ?, '2026-09-01T00:00:00Z', '2026-09-01T00:00:00Z')`,
		empID, day, day[:7], workMinutes, overtime); err != nil {
		t.Fatalf("勤怠を入れられません: %v", err)
	}
}

// 実働時間と案件に付けた時間の差が出る。原価の労務費は変わらない。
func TestCompareAttendanceShowsUnassignedTime(t *testing.T) {
	c := newChain(t)
	projectID := c.project(t, "検証案件")

	// 2 日ぶん働き、そのうち案件へ付けたのは半分
	c.attendance(t, c.satoEmp, "2026-09-01", 480, 0)
	c.attendance(t, c.satoEmp, "2026-09-02", 480, 60)
	c.workLog(t, projectID, "2026-09-01", 240)
	c.workLog(t, projectID, "2026-09-02", 240)

	res, err := c.cost.CompareAttendance(c.ctx, "1=1", nil, "2026-09-01", "2026-09-30", true)
	if err != nil {
		t.Fatalf("突き合わせられません: %v", err)
	}
	var row *struct {
		worked, logged, unassigned, overtime, days, unconfirmed int
		over                                                    bool
	}
	for _, r := range res.Rows {
		if r.EmployeeID == c.satoEmp {
			row = &struct {
				worked, logged, unassigned, overtime, days, unconfirmed int
				over                                                    bool
			}{r.WorkedMinutes, r.LoggedMinutes, r.UnassignedMinutes, r.OvertimeMinutes,
				r.Days, r.UnconfirmedDays, r.OverLogged}
		}
	}
	if row == nil {
		t.Fatalf("社員の行が出ていません: %+v", res.Rows)
	}
	if row.worked != 960 {
		t.Fatalf("実働 = %d 分（960 のはず）", row.worked)
	}
	if row.logged != 480 {
		t.Fatalf("案件に付けた時間 = %d 分（480 のはず）", row.logged)
	}
	if row.unassigned != 480 {
		t.Fatalf("どの案件にも付いていない時間 = %d 分（480 のはず）", row.unassigned)
	}
	if row.overtime != 60 {
		t.Fatalf("残業 = %d 分（60 のはず）", row.overtime)
	}
	if row.days != 2 {
		t.Fatalf("出勤した日 = %d 日（2 のはず）", row.days)
	}
	if row.unconfirmed != 2 {
		t.Fatalf("締めていない日 = %d 日（まだ締めていないので 2 のはず）", row.unconfirmed)
	}
	if row.over {
		t.Fatal("「実働より多い」が立っています")
	}

	// **原価の労務費は、作業の記録だけから出る**（勤怠を足していない）
	rep, err := c.cost.Report(c.ctx, projectID)
	if err != nil {
		t.Fatal(err)
	}
	if rep.LaborMinutes != 480 {
		t.Fatalf("**原価の労務時間 = %d 分（作業の記録の 480 のはず。勤怠を足してはいけない）", rep.LaborMinutes)
	}
}

// 案件に付けた時間が実働を超えたら「実働より多い」と分かる。
func TestCompareAttendanceFlagsOverLogged(t *testing.T) {
	c := newChain(t)
	projectID := c.project(t, "検証案件")
	c.attendance(t, c.satoEmp, "2026-09-01", 240, 0)
	c.workLog(t, projectID, "2026-09-01", 480)

	res, err := c.cost.CompareAttendance(c.ctx, "1=1", nil, "2026-09-01", "2026-09-30", true)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range res.Rows {
		if r.EmployeeID != c.satoEmp {
			continue
		}
		if !r.OverLogged {
			t.Fatalf("**実働より多いのに、印が付いていません**: 実働 %d / 付けた %d",
				r.WorkedMinutes, r.LoggedMinutes)
		}
		if r.UnassignedMinutes != 0 {
			t.Fatalf("付いていない時間 = %d（マイナスにせず 0 のはず）", r.UnassignedMinutes)
		}
		return
	}
	t.Fatal("社員の行が出ていません")
}

// 労務費は、作業の記録と単価から計算して出る（案件の原価と同じ数え方）。
// 単価を見てよくない人には、金額を出さない。
func TestCompareAttendanceShowsLaborCostOnlyToRateHolders(t *testing.T) {
	c := newChain(t)
	projectID := c.project(t, "検証案件")
	c.attendance(t, c.satoEmp, "2026-09-01", 480, 0)
	c.workLog(t, projectID, "2026-09-01", 480)

	// 社員の時間単価を決める（適用を始める日つき）
	if _, err := c.db.Write().ExecContext(c.ctx, `
        INSERT INTO labor_rate (employee_id, effective_from, rate_per_hour, created_at)
        VALUES (?, '2026-09-01', 3000, '2026-09-01T00:00:00Z')`, c.satoEmp); err != nil {
		t.Fatal(err)
	}

	withRate, err := c.cost.CompareAttendance(c.ctx, "1=1", nil, "2026-09-01", "2026-09-30", true)
	if err != nil {
		t.Fatal(err)
	}
	if !withRate.ShowAmounts || withRate.LaborAmount != 24000 {
		t.Fatalf("労務費 = %d（8 時間 × 3000 円 = 24000 のはず）", withRate.LaborAmount)
	}

	// 案件の原価と同じ金額になる（数え方がずれていない）
	rep, err := c.cost.Report(c.ctx, projectID)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Labor != withRate.LaborAmount {
		t.Fatalf("**突き合わせの労務費と案件の原価がずれています**: %d / %d", withRate.LaborAmount, rep.Labor)
	}

	// 単価を見てよくない人には出さない
	hidden, err := c.cost.CompareAttendance(c.ctx, "1=1", nil, "2026-09-01", "2026-09-30", false)
	if err != nil {
		t.Fatal(err)
	}
	if hidden.ShowAmounts || hidden.LaborAmount != 0 {
		t.Fatalf("**単価を見る権限が無いのに労務費が出ています**: %d", hidden.LaborAmount)
	}
	if hidden.LoggedMinutes != 480 {
		t.Fatalf("時間は出すはず: %d", hidden.LoggedMinutes)
	}
}

// 休憩と所定の労働時間も出す（実働・案件に付けた時間と分けて見られる）。
func TestCompareAttendanceShowsBreakAndScheduled(t *testing.T) {
	c := newChain(t)
	if _, err := c.db.Write().ExecContext(c.ctx, `
        INSERT INTO attendance_day (employee_id, work_date, period, work_minutes, overtime_minutes,
                                    break_minutes, created_at, updated_at)
        VALUES (?, '2026-09-01', '2026-09', 480, 0, 60, '2026-09-01T00:00:00Z', '2026-09-01T00:00:00Z')`,
		c.satoEmp); err != nil {
		t.Fatal(err)
	}
	res, err := c.cost.CompareAttendance(c.ctx, "1=1", nil, "2026-09-01", "2026-09-30", true)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range res.Rows {
		if r.EmployeeID != c.satoEmp {
			continue
		}
		if r.BreakMinutes != 60 {
			t.Fatalf("休憩 = %d 分（60 のはず）", r.BreakMinutes)
		}
		if r.ScheduledMinutes != 480 {
			t.Fatalf("所定 = %d 分（480 のはず）", r.ScheduledMinutes)
		}
		if r.UnassignedMinutes != 480 {
			t.Fatalf("どの案件にも付いていない時間 = %d 分（480 のはず。休憩は実働に入っていない）",
				r.UnassignedMinutes)
		}
		return
	}
	t.Fatal("社員の行が出ていません")
}
