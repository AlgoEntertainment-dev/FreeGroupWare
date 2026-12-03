package leave_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"gyomu/app/internal/approval"
	"gyomu/app/internal/attendance"
	"gyomu/app/internal/biz"
	"gyomu/app/internal/leave"
	"gyomu/app/internal/rbac"
	"gyomu/app/internal/store"
	"gyomu/app/internal/testfixture"
	"gyomu/app/internal/timeutil"
)

// 休暇の一連の流れ（付与の提案・付与・申請と承認・古い付与からの取得・取消・締め・年5日）を
// 実際の DB とマイグレーションで確かめる。

type lenv struct {
	t       testing.TB
	ctx     context.Context
	db      *store.DB
	eng     *approval.Engine
	svc     *leave.Service
	att     *attendance.Service
	now     time.Time
	admin   biz.Actor
	sato    biz.Actor
	boss    biz.Actor
	dept    int64
	satoEmp int64
	bossEmp int64
	annual  int64
	special int64
}

var allVisible = rbac.Visibility{All: true}

func newLEnv(t testing.TB) *lenv {
	t.Helper()
	db := testfixture.NewDB(t)
	testfixture.Company(t, db, "テスト工務店株式会社")
	dept := testfixture.Department(t, db, "S01", "工事部", 0)
	satoEmp := testfixture.Employee(t, db, "E001", "佐藤", "花子", dept)
	bossEmp := testfixture.Employee(t, db, "E002", "鈴木", "一郎", dept)
	adminID := testfixture.User(t, db, "admin", "管理者", 0, "admin")
	satoID := testfixture.User(t, db, "sato", "佐藤 花子", satoEmp, "employee")
	bossID := testfixture.User(t, db, "boss", "鈴木 一郎", bossEmp, "approver")
	eng := approval.NewEngine(db)
	e := &lenv{
		t: t, ctx: context.Background(), db: db, eng: eng,
		svc: leave.NewService(db, eng), att: attendance.NewService(db, eng),
		admin: biz.Actor{UserID: adminID, LoginID: "admin"},
		sato:  biz.Actor{UserID: satoID, LoginID: "sato"},
		boss:  biz.Actor{UserID: bossID, LoginID: "boss"},
		dept:  dept, satoEmp: satoEmp, bossEmp: bossEmp,
	}
	clock := func() time.Time { return e.now }
	e.svc.SetClock(clock)
	e.att.SetClock(clock)
	e.at("2026-09-10 09:00")
	types, err := e.svc.Types(e.ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	for _, ty := range types {
		switch ty.Code {
		case "annual":
			e.annual = ty.ID
		case "special":
			e.special = ty.ID
		}
	}
	return e
}

func (e *lenv) at(s string) {
	e.t.Helper()
	t, err := time.ParseInLocation("2006-01-02 15:04", s, timeutil.JST)
	if err != nil {
		e.t.Fatal(err)
	}
	e.now = t.UTC()
}

func (e *lenv) exec(query string, args ...any) {
	e.t.Helper()
	if _, err := e.db.Write().ExecContext(e.ctx, query, args...); err != nil {
		e.t.Fatal(err)
	}
}

func (e *lenv) count(query string, args ...any) int {
	e.t.Helper()
	var n int
	if err := e.db.Read().QueryRowContext(e.ctx, query, args...).Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return n
}

func (e *lenv) route() {
	testfixture.Route(e.t, e.db, leave.TargetLeave, "休暇", 100, "",
		testfixture.RouteStep{StepNo: 1, Name: "部長承認", ApproverKind: approval.ApproverUser, ApproverUserID: e.boss.UserID})
}

func (e *lenv) noApproval() {
	e.exec(`UPDATE approval_target_type SET enabled = 0 WHERE code = ?`, leave.TargetLeave)
}

func (e *lenv) grant(emp int64, on string, milli int) int64 {
	e.t.Helper()
	id, err := e.svc.Grant(e.ctx, leave.GrantInput{EmployeeID: emp, TypeID: e.annual, GrantedOn: on, DaysMilli: milli, Source: "manual"}, e.admin)
	if err != nil {
		e.t.Fatalf("付与に失敗しました: %v", err)
	}
	return id
}

func (e *lenv) submit(emp int64, typeID int64, from, to, unit string) (int64, bool, error) {
	actor := e.sato
	if emp == e.bossEmp {
		actor = e.boss
	}
	return e.svc.Submit(e.ctx, leave.RequestInput{EmployeeID: emp, TypeID: typeID, StartDate: from, EndDate: to, Unit: unit, Reason: "私用"}, actor)
}

func (e *lenv) mustSubmit(emp int64, typeID int64, from, to, unit string) int64 {
	e.t.Helper()
	id, _, err := e.submit(emp, typeID, from, to, unit)
	if err != nil {
		e.t.Fatalf("%s〜%s の申請に失敗しました: %v", from, to, err)
	}
	return id
}

func (e *lenv) approve(id int64) {
	e.t.Helper()
	req, err := e.eng.Current(e.ctx, leave.TargetLeave, id)
	if err != nil || req == nil {
		e.t.Fatalf("承認の申請が見つかりません: %v", err)
	}
	if _, err := e.eng.Act(e.ctx, approval.ActInput{RequestID: req.ID, Action: approval.ActionApprove, ActorUserID: e.boss.UserID}); err != nil {
		e.t.Fatalf("承認に失敗しました: %v", err)
	}
}

func (e *lenv) annualBalance(emp int64) leave.Balance {
	e.t.Helper()
	bs, err := e.svc.Balances(e.ctx, emp)
	if err != nil {
		e.t.Fatal(err)
	}
	for _, b := range bs {
		if b.TypeID == e.annual {
			return b
		}
	}
	e.t.Fatal("年次有給休暇の残りがありません")
	return leave.Balance{}
}

func (e *lenv) expectCode(err error, code, what string) {
	e.t.Helper()
	if !biz.IsCode(err, code) {
		e.t.Fatalf("%s: %s で拒否されるはずが %v", what, code, err)
	}
}

// 付与の提案 → 付与 → 申請 → 承認で古い付与から取得 → 重なり・休日・残り不足の拒否 → 取消で残りに戻る。
func TestGrantRequestApproveOldestFirst(t *testing.T) {
	e := newLEnv(t)
	e.exec(`UPDATE employee SET hired_on = '2024-03-01' WHERE id = ?`, e.satoEmp)

	pv, err := e.svc.Proposals(e.ctx, allVisible)
	if err != nil {
		t.Fatal(err)
	}
	var found *leave.Proposal
	for i := range pv.Items {
		if pv.Items[i].Employee.ID == e.satoEmp {
			found = &pv.Items[i]
		}
	}
	// 付与の日は 2024-09-01・2025-09-01・2026-09-01。今日（9/10）までの最後は 2026-09-01（2年6か月 → 12日）
	if found == nil || found.DueOn != "2026-09-01" || found.Days != 12 || found.ServiceText != "2年6か月" || !found.Overdue {
		t.Fatalf("付与の提案が想定と異なります: %+v", pv.Items)
	}

	_, err = e.svc.Grant(e.ctx, leave.GrantInput{EmployeeID: e.satoEmp, TypeID: e.annual, GrantedOn: "2026-09-01", DaysMilli: 12000, Source: "auto"}, e.admin)
	var verr *biz.ValidationError
	if !errors.As(err, &verr) || verr.Fields["attendance_confirmed"] == "" {
		t.Fatalf("出勤率の確認なしで付与できました: %v", err)
	}
	g1 := e.grant(e.satoEmp, "2025-09-01", 11000)
	if _, err := e.svc.Grant(e.ctx, leave.GrantInput{EmployeeID: e.satoEmp, TypeID: e.annual, GrantedOn: "2026-09-01",
		DaysMilli: 12000, Source: "auto", AttendanceConfirmed: true}, e.admin); err != nil {
		t.Fatal(err)
	}
	if pv, _ := e.svc.Proposals(e.ctx, allVisible); len(pv.Items) != 0 {
		t.Fatalf("付与した後も提案が残っています: %+v", pv.Items)
	}
	_, err = e.svc.Grant(e.ctx, leave.GrantInput{EmployeeID: e.satoEmp, TypeID: e.annual, GrantedOn: "2026-09-01", DaysMilli: 12000}, e.admin)
	e.expectCode(err, leave.CodeDuplicate, "同じ日付の二重の付与")
	if b := e.annualBalance(e.satoEmp); b.RemainingMilli != 23000 || b.NextExpiryOn != "2027-08-31" {
		t.Fatalf("付与後の残り: %+v", b)
	}

	e.route()
	id := e.mustSubmit(e.satoEmp, e.annual, "2026-09-14", "2026-09-18", "full")
	if b := e.annualBalance(e.satoEmp); b.PendingMilli != 5000 || b.AvailableMilli != 18000 {
		t.Fatalf("承認待ちの残り: %+v", b)
	}
	m, err := e.att.Month(e.ctx, e.satoEmp, "2026-09")
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range m.Days {
		if d.Date == "2026-09-14" && (len(d.Leave) != 1 || d.Leave[0].Status != "pending") {
			t.Fatalf("勤務表に承認待ちの休暇が出ていません: %+v", d.Leave)
		}
	}
	e.approve(id)
	if n := e.count(`SELECT COUNT(*) FROM leave_usage WHERE request_id = ? AND grant_id = ?`, id, g1); n != 5 {
		t.Fatalf("古い付与から取得していません（古い付与からの取得 %d 日）", n)
	}
	if b := e.annualBalance(e.satoEmp); b.RemainingMilli != 18000 || b.PendingMilli != 0 {
		t.Fatalf("承認後の残り: %+v", b)
	}
	if m, _ := e.att.Month(e.ctx, e.satoEmp, "2026-09"); m.Summary.LeaveDaysMilli != 5000 {
		t.Fatalf("勤務表の休暇の日数 = %d", m.Summary.LeaveDaysMilli)
	}

	e.mustSubmit(e.satoEmp, e.annual, "2026-09-24", "2026-09-24", "am")
	_, _, err = e.submit(e.satoEmp, e.annual, "2026-09-24", "2026-09-24", "am")
	e.expectCode(err, leave.CodeOverlap, "同じ日の午前半休の二重申請")
	e.mustSubmit(e.satoEmp, e.annual, "2026-09-24", "2026-09-24", "pm")
	_, _, err = e.submit(e.satoEmp, e.annual, "2026-09-24", "2026-09-24", "full")
	e.expectCode(err, leave.CodeOverlap, "半休のある日の1日の申請")
	_, _, err = e.submit(e.satoEmp, e.annual, "2026-09-19", "2026-09-20", "full")
	e.expectCode(err, leave.CodeNoWorkday, "土日だけの申請")
	_, _, err = e.submit(e.satoEmp, e.annual, "2026-10-01", "2026-10-31", "full")
	e.expectCode(err, leave.CodeOverBalance, "残りを超える申請（22日）")

	if err := e.svc.Cancel(e.ctx, id, "", e.sato); err == nil {
		t.Fatal("理由なしで取り消せました")
	}
	if err := e.svc.Cancel(e.ctx, id, "予定が変わったため", e.sato); err != nil {
		t.Fatal(err)
	}
	if b := e.annualBalance(e.satoEmp); b.RemainingMilli != 23000 {
		t.Fatalf("取消後に残りに戻っていません: %+v", b)
	}
	if n := e.count(`SELECT COUNT(*) FROM leave_usage WHERE request_id = ? AND cancelled_at IS NULL`, id); n != 0 {
		t.Fatalf("取消後も取得の記録が有効です: %d", n)
	}
	e.mustSubmit(e.satoEmp, e.annual, "2026-09-14", "2026-09-14", "full")
}

// 承認を使わない設定・残りを管理しない休暇・締めた月の申請と取消の拒否。
func TestNoApprovalSpecialLeaveAndClosedMonth(t *testing.T) {
	e := newLEnv(t)
	e.noApproval()
	e.grant(e.satoEmp, "2026-04-01", 10000)
	id, approved, err := e.submit(e.satoEmp, e.annual, "2026-09-15", "2026-09-15", "full")
	if err != nil || !approved {
		t.Fatalf("承認を使わない設定での申請: approved=%v err=%v", approved, err)
	}
	if n := e.count(`SELECT COUNT(*) FROM leave_usage WHERE request_id = ?`, id); n != 1 {
		t.Fatalf("取得の記録 = %d", n)
	}
	sid, approved, err := e.submit(e.satoEmp, e.special, "2026-09-16", "2026-09-16", "full")
	if err != nil || !approved {
		t.Fatalf("特別休暇の申請: %v", err)
	}
	if n := e.count(`SELECT COUNT(*) FROM leave_usage WHERE request_id = ?`, sid); n != 0 {
		t.Fatal("残りを管理しない休暇で付与を使いました")
	}

	e.at("2026-10-02 09:00")
	res, err := e.att.Close(e.ctx, allVisible, "2026-09", []int64{e.satoEmp}, e.admin)
	if err != nil || len(res.Closed) != 1 {
		t.Fatalf("9月を締められません: %+v %v", res, err)
	}
	e.expectCode(e.svc.Cancel(e.ctx, id, "取消", e.sato), leave.CodeMonthClosed, "締めた月の休暇の取消")
	_, _, err = e.submit(e.satoEmp, e.annual, "2026-09-25", "2026-09-25", "full")
	e.expectCode(err, leave.CodeMonthClosed, "締めた月の休暇の申請")
	e.mustSubmit(e.satoEmp, e.annual, "2026-10-05", "2026-10-05", "full")
}

// 承認ルートが無いと申請できず、準備中の行も残らない。承認待ちは本人が取り下げられる。
func TestNoRouteAndWithdraw(t *testing.T) {
	e := newLEnv(t)
	e.grant(e.satoEmp, "2026-04-01", 10000)
	if _, _, err := e.submit(e.satoEmp, e.annual, "2026-09-15", "2026-09-15", "full"); !errors.Is(err, approval.ErrNoRoute) {
		t.Fatalf("承認ルートが無いのに申請できました: %v", err)
	}
	if n := e.count(`SELECT COUNT(*) FROM leave_request`) + e.count(`SELECT COUNT(*) FROM leave_request_day`); n != 0 {
		t.Fatalf("申請できなかった行が残っています: %d", n)
	}
	e.route()
	id := e.mustSubmit(e.satoEmp, e.annual, "2026-09-15", "2026-09-15", "full")
	if err := e.svc.Withdraw(e.ctx, id, e.boss); err == nil {
		t.Fatal("本人以外が取り下げられました")
	}
	if err := e.svc.Withdraw(e.ctx, id, e.sato); err != nil {
		t.Fatal(err)
	}
	if n := e.count(`SELECT COUNT(*) FROM leave_request WHERE id = ? AND status = 'withdrawn'`, id); n != 1 {
		t.Fatal("取り下げた申請の状態が「取下げ」になっていません")
	}
	if b := e.annualBalance(e.satoEmp); b.PendingMilli != 0 {
		t.Fatalf("取り下げた後も承認待ちが残っています: %+v", b)
	}
	e.mustSubmit(e.satoEmp, e.annual, "2026-09-15", "2026-09-15", "full")
}

// 年5日: 付与日数が10日以上の付与ごとに、期限までの取得を数える。期限が近い・過ぎた場合は強く知らせる。
func TestMandatoryFiveDays(t *testing.T) {
	e := newLEnv(t)
	e.noApproval()
	part := testfixture.Employee(t, e.db, "E003", "田中", "三郎", e.dept)
	e.grant(e.satoEmp, "2026-04-01", 10000)
	e.grant(e.bossEmp, "2026-03-01", 10000)
	e.grant(part, "2026-04-01", 7000) // 比例付与（10日未満）は対象外

	level := func(emp int64) (string, int) {
		t.Helper()
		items, err := e.svc.Mandatory(e.ctx, allVisible)
		if err != nil {
			t.Fatal(err)
		}
		for _, it := range items {
			if it.Employee.ID == part {
				t.Fatal("付与が10日未満の人が年5日の対象になっています")
			}
			if it.Employee.ID == emp {
				return it.Level, it.ShortMilli
			}
		}
		return "", 0
	}
	if l, short := level(e.satoEmp); l != "info" || short != 5000 {
		t.Fatalf("付与直後: %s %d", l, short)
	}
	e.mustSubmit(e.satoEmp, e.annual, "2026-09-14", "2026-09-16", "full")
	if l, short := level(e.satoEmp); l != "info" || short != 2000 {
		t.Fatalf("3日取得後: %s %d", l, short)
	}
	e.at("2027-01-15 09:00")
	if l, _ := level(e.satoEmp); l != "caution" {
		t.Fatalf("期限まで75日: %s", l)
	}
	if l, _ := level(e.bossEmp); l != "caution" {
		t.Fatalf("期限まで44日（部長）: %s", l)
	}
	e.mustSubmit(e.satoEmp, e.annual, "2027-01-18", "2027-01-19", "full")
	if l, short := level(e.satoEmp); l != "ok" || short != 0 {
		t.Fatalf("5日取得後: %s %d", l, short)
	}
	e.at("2027-04-10 09:00")
	if l, _ := level(e.bossEmp); l != "exceeded" {
		t.Fatalf("期限を過ぎて取得が足りない（部長）: %s", l)
	}
	if l, _ := level(e.satoEmp); l != "ok" {
		t.Fatalf("期限を過ぎたが取得済み: %s", l)
	}
}
