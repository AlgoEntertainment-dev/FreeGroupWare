package deadline_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"gyomu/app/internal/biz"
	"gyomu/app/internal/claim"
	"gyomu/app/internal/deadline"
	"gyomu/app/internal/modules"
	"gyomu/app/internal/store"
	"gyomu/app/internal/testfixture"
	"gyomu/app/internal/timeutil"
	"gyomu/app/internal/vehicle"

	// 期限の連携元は各モジュールが登録する（備品・工程・受注・請求）
	_ "gyomu/app/internal/equipment"
	_ "gyomu/app/internal/project"
	_ "gyomu/app/internal/sales"
)

// 期限通知の見回り（載せる・知らせる・二度知らせない・知らせ直す・完了・延期・自動で外す・担当者へ知らせる）を
// 実際の DB で確かめる。

type denv struct {
	t       testing.TB
	ctx     context.Context
	db      *store.DB
	svc     *deadline.Service
	veh     *vehicle.Service
	clm     *claim.Service
	admin   biz.Actor
	adminID int64
	satoID  int64
	satoEmp int64
	now     time.Time
}

func newDEnv(t testing.TB) *denv {
	t.Helper()
	db := testfixture.NewDB(t)
	testfixture.Company(t, db, "テスト運輸株式会社")
	dept := testfixture.Department(t, db, "D01", "業務部", 0)
	satoEmp := testfixture.Employee(t, db, "E001", "佐藤", "花子", dept)
	adminID := testfixture.User(t, db, "admin", "管理者", 0, "admin")
	satoID := testfixture.User(t, db, "sato", "佐藤 花子", satoEmp, "employee")
	ctx := context.Background()
	for _, m := range []string{modules.Deadline, modules.Vehicle, modules.Claim, modules.Equipment, modules.Process, modules.Order, modules.Invoice} {
		if _, err := modules.Enable(ctx, db, m, true, nil); err != nil {
			t.Fatalf("%s を有効にできません: %v", m, err)
		}
	}
	e := &denv{
		t: t, ctx: ctx, db: db,
		svc: deadline.NewService(db), veh: vehicle.NewService(db), clm: claim.NewService(db),
		admin: biz.Actor{UserID: adminID, LoginID: "admin"}, adminID: adminID, satoID: satoID, satoEmp: satoEmp,
	}
	clock := func() time.Time { return e.now }
	e.svc.SetClock(clock)
	e.veh.SetClock(clock)
	e.clm.SetClock(clock)
	e.at("2026-09-10 08:00")
	return e
}

func (e *denv) at(s string) {
	e.t.Helper()
	t, err := time.ParseInLocation("2006-01-02 15:04", s, timeutil.JST)
	if err != nil {
		e.t.Fatal(err)
	}
	e.now = t.UTC()
}

func (e *denv) scan() deadline.ScanResult {
	e.t.Helper()
	r, err := e.svc.Scan(e.ctx)
	if err != nil {
		e.t.Fatalf("見回りに失敗しました: %v", err)
	}
	return r
}

// notices は、その利用者に届いた期限の通知の数。
func (e *denv) notices(userID int64) int {
	e.t.Helper()
	var n int
	if err := e.db.Read().QueryRowContext(e.ctx, `
        SELECT COUNT(*) FROM notification n JOIN notification_recipient r ON r.notification_id = n.id
        WHERE n.kind = ? AND r.user_id = ?`, deadline.KindDeadline, userID).Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return n
}

func allSources() []string {
	var out []string
	for _, s := range deadline.Sources() {
		out = append(out, s.Code)
	}
	return out
}

func (e *denv) items(status string) []deadline.Item {
	e.t.Helper()
	list, err := e.svc.Items(e.ctx, deadline.Filter{Sources: allSources(), Status: status})
	if err != nil {
		e.t.Fatal(err)
	}
	return list
}

func TestSourcesRegisteredByModules(t *testing.T) {
	want := []string{"vehicle_inspection", "vehicle_insurance", "equipment_inspection", "order_due", "invoice_payment", "claim_response", "process_end"}
	got := allSources()
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("期限の連携元: %v（%v のはず）", got, want)
	}
}

func TestNotifyOnceRepeatDoneAndAutoClose(t *testing.T) {
	e := newDEnv(t)
	// 車検が 40 日後 → 事前通知（既定 60 日前から）の期間に入っている
	vid, err := e.veh.Save(e.ctx, vehicle.Input{Name: "営業車 1 号", PlateNo: "品川 500 あ 12-34", InspectionDueOn: "2026-10-20", IsActive: true}, e.admin)
	if err != nil {
		t.Fatal(err)
	}
	if r := e.scan(); r.Created != 1 || r.Notified != 1 {
		t.Fatalf("初回の見回り: %+v", r)
	}
	if n := e.notices(e.adminID); n != 1 {
		t.Fatalf("管理者への通知: %d 件", n)
	}
	// 同じ日にもう一度見回っても、二度は知らせない
	if r := e.scan(); r.Created != 0 || r.Notified != 0 {
		t.Fatalf("同じ日の 2 回目: %+v", r)
	}
	// 知らせ直す間隔（既定 7 日）が過ぎるまでは知らせない。過ぎたら、もう一度
	e.at("2026-09-16 08:00")
	if r := e.scan(); r.Notified != 0 {
		t.Fatalf("6 日後: %+v", r)
	}
	e.at("2026-09-17 08:00")
	if r := e.scan(); r.Notified != 1 {
		t.Fatalf("7 日後: %+v", r)
	}
	items := e.items("")
	if len(items) != 1 || items[0].DaysLeft != 33 || items[0].SourceLabel != "車両の車検" || items[0].LinkPath == "" {
		t.Fatalf("期限の一覧: %+v", items)
	}
	// 見られない連携元のものは、一覧にも操作にも出さない
	if list, _ := e.svc.Items(e.ctx, deadline.Filter{Sources: []string{"claim_response"}}); len(list) != 0 {
		t.Fatalf("見られない連携元のものが出ました: %+v", list)
	}
	if err := e.svc.Done(e.ctx, items[0].ID, deadline.Visible{Sources: []string{"claim_response"}}, e.admin); err != store.ErrNotFound {
		t.Fatalf("見られない期限を完了にできました: %v", err)
	}
	// 完了にすると、それ以降は知らせない
	if err := e.svc.Done(e.ctx, items[0].ID, deadline.Visible{Sources: allSources()}, e.admin); err != nil {
		t.Fatal(err)
	}
	e.at("2026-09-24 08:00")
	if r := e.scan(); r.Notified != 0 {
		t.Fatalf("完了にした後: %+v", r)
	}

	// 保険の期限が変わった（更新した）ものは、古い期限を自動で一覧から外す
	v, err := e.veh.Get(e.ctx, vid)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.veh.Save(e.ctx, vehicle.Input{ID: vid, Name: v.Name, PlateNo: v.PlateNo, InspectionDueOn: v.InspectionDueOn,
		InsuranceDueOn: "2026-10-01", IsActive: true, Version: v.Version}, e.admin); err != nil {
		t.Fatal(err)
	}
	if r := e.scan(); r.Created != 1 {
		t.Fatalf("保険の期限が載りません: %+v", r)
	}
	v, _ = e.veh.Get(e.ctx, vid)
	if _, err := e.veh.Save(e.ctx, vehicle.Input{ID: vid, Name: v.Name, PlateNo: v.PlateNo, InspectionDueOn: v.InspectionDueOn,
		InsuranceDueOn: "2027-10-01", IsActive: true, Version: v.Version}, e.admin); err != nil {
		t.Fatal(err)
	}
	if r := e.scan(); r.Closed != 1 || r.Created != 0 {
		t.Fatalf("期限を更新した後の見回り: %+v", r)
	}
	if list := e.items(""); len(list) != 0 {
		t.Fatalf("更新した期限が一覧に残っています: %+v", list)
	}
	auto := 0
	for _, it := range e.items("done") {
		if it.AutoClosed {
			auto++
		}
	}
	if auto != 1 {
		t.Fatalf("自動で外した期限: %d 件（1 件のはず）", auto)
	}
}

func TestAssigneeOverdueSnoozeAndResolve(t *testing.T) {
	e := newDEnv(t)
	// 担当者のいるクレーム。対応期限は 2 日後（既定 3 日前から・毎日知らせ直す）
	cid, err := e.clm.Save(e.ctx, claim.Input{Title: "納品した部品に傷", ReceivedOn: "2026-09-10", AssigneeEmployeeID: &e.satoEmp,
		ResponseDueOn: "2026-09-12"}, e.admin)
	if err != nil {
		t.Fatal(err)
	}
	if r := e.scan(); r.Created != 1 || r.Notified != 1 {
		t.Fatalf("初回の見回り: %+v", r)
	}
	if e.notices(e.satoID) != 1 || e.notices(e.adminID) != 1 {
		t.Fatalf("担当者・管理者への通知: 担当 %d / 管理 %d", e.notices(e.satoID), e.notices(e.adminID))
	}
	// 延期すると、その日までは知らせない
	items := e.items("")
	if err := e.svc.Snooze(e.ctx, items[0].ID, "2026-09-10", deadline.Visible{Sources: allSources()}, e.admin); err == nil {
		t.Fatal("きょうまでの延期ができました")
	}
	if err := e.svc.Snooze(e.ctx, items[0].ID, "2026-09-12", deadline.Visible{Sources: allSources()}, e.admin); err != nil {
		t.Fatal(err)
	}
	e.at("2026-09-11 08:00")
	if r := e.scan(); r.Notified != 0 {
		t.Fatalf("延期中に知らせました: %+v", r)
	}
	// 延期の日が来たら戻して知らせる
	e.at("2026-09-12 08:00")
	if r := e.scan(); r.Notified != 1 {
		t.Fatalf("延期の日: %+v", r)
	}
	// 期限を過ぎたら「期限切れ」として重要度を上げて知らせる
	e.at("2026-09-14 08:00")
	if r := e.scan(); r.Notified != 1 {
		t.Fatalf("期限切れ: %+v", r)
	}
	var title, severity string
	if err := e.db.Read().QueryRowContext(e.ctx, `SELECT title, severity FROM notification WHERE kind = ? ORDER BY id DESC LIMIT 1`,
		deadline.KindDeadline).Scan(&title, &severity); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(title, "期限切れ") || !strings.Contains(title, "2 日過ぎています") || severity != "critical" {
		t.Fatalf("期限切れの通知: %s（%s）", title, severity)
	}
	if it := e.items("")[0]; it.Level != "overdue" || it.DaysLeft != -2 {
		t.Fatalf("期限切れの一覧: %+v", it)
	}
	// 解決すると一覧から自動で外れる
	c, err := e.clm.Get(e.ctx, cid)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.clm.Save(e.ctx, claim.Input{ID: cid, Title: c.Title, ReceivedOn: c.ReceivedOn, AssigneeEmployeeID: c.AssigneeEmployeeID,
		ResponseDueOn: c.ResponseDueOn, Status: "resolved", Countermeasure: "検品の手順に傷の確認を追加", Version: c.Version}, e.admin); err != nil {
		t.Fatal(err)
	}
	if r := e.scan(); r.Closed != 1 {
		t.Fatalf("解決した後の見回り: %+v", r)
	}
	if list := e.items(""); len(list) != 0 {
		t.Fatalf("解決したクレームが一覧に残っています: %+v", list)
	}
}

func TestRulesAndDisabledModules(t *testing.T) {
	e := newDEnv(t)
	if _, err := e.veh.Save(e.ctx, vehicle.Input{Name: "トラック", InspectionDueOn: "2026-09-30", IsActive: true}, e.admin); err != nil {
		t.Fatal(err)
	}
	rules, err := e.svc.Rules(e.ctx)
	if err != nil {
		t.Fatal(err)
	}
	var rule deadline.Rule
	for _, r := range rules {
		if r.Source == "vehicle_inspection" {
			rule = r
		}
	}
	if rule.LeadDays != 60 || !rule.ModuleEnabled {
		t.Fatalf("車検の設定: %+v", rule)
	}
	// 知らせない設定にすると載せない
	if err := e.svc.UpdateRule(e.ctx, deadline.RuleInput{Source: rule.Source, LeadDays: 60, RepeatDays: 7, NotifyAdmins: true,
		NotifyAssignee: true, Enabled: false, Version: rule.Version}, e.admin); err != nil {
		t.Fatal(err)
	}
	if r := e.scan(); r.Created != 0 {
		t.Fatalf("知らせない設定なのに載りました: %+v", r)
	}
	if err := e.svc.UpdateRule(e.ctx, deadline.RuleInput{Source: rule.Source, LeadDays: 400, Version: rule.Version + 1}, e.admin); err == nil {
		t.Fatal("400 日前からの設定ができました")
	}
	// 古い版の設定の変更は競合として止める
	if err := e.svc.UpdateRule(e.ctx, deadline.RuleInput{Source: rule.Source, LeadDays: 30, Enabled: true, Version: rule.Version}, e.admin); err != store.ErrConflict {
		t.Fatalf("古い版の設定の変更: %v", err)
	}
	if err := e.svc.UpdateRule(e.ctx, deadline.RuleInput{Source: rule.Source, LeadDays: 30, RepeatDays: 0, NotifyAdmins: true,
		Enabled: true, Version: rule.Version + 1}, e.admin); err != nil {
		t.Fatal(err)
	}
	if r := e.scan(); r.Created != 1 {
		t.Fatalf("知らせる設定に戻した後: %+v", r)
	}
	// 車両のモジュールを止めると、車両の期限は調べない（期限通知そのものを止めると何もしない）
	if _, err := modules.Disable(e.ctx, e.db, modules.Vehicle, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := e.veh.Save(e.ctx, vehicle.Input{Name: "軽バン", InsuranceDueOn: "2026-09-20", IsActive: true}, e.admin); err != nil {
		t.Fatal(err)
	}
	if r := e.scan(); r.Created != 0 {
		t.Fatalf("止めたモジュールの期限が載りました: %+v", r)
	}
	if _, err := modules.Disable(e.ctx, e.db, modules.Deadline, nil); err != nil {
		t.Fatal(err)
	}
	if r := e.scan(); r != (deadline.ScanResult{}) {
		t.Fatalf("期限通知を止めても見回りました: %+v", r)
	}
}
