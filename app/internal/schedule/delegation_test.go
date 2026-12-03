package schedule_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"gyomu/app/internal/biz"
	"gyomu/app/internal/modules"
	"gyomu/app/internal/schedule"
	"gyomu/app/internal/store"
	"gyomu/app/internal/testfixture"
)

// 予定の代理の効き目（段階と本人の権限の小さい方・同じ内容の付け直し・持ち主の条件）と、
// 見る人ごとの見え方（管理者と非公開の予定・代理と非公開の中身）、参加者の確かめ。

type delegFixture struct {
	ctx                   context.Context
	db                    *store.DB
	svc                   *schedule.Service
	dept                  int64
	aEmp, bEmp            int64
	aUser, bUser, mgrUser int64
	a, b                  schedule.Viewer
	aActor, bActor, admin biz.Actor
}

func newDelegFixture(t *testing.T) *delegFixture {
	t.Helper()
	f := &delegFixture{ctx: context.Background(), db: testfixture.NewDB(t)}
	if _, err := modules.Enable(f.ctx, f.db, modules.Schedule, true, nil); err != nil {
		t.Fatal(err)
	}
	f.dept = testfixture.Department(t, f.db, "S01", "営業部", 0)
	f.aEmp = testfixture.Employee(t, f.db, "E001", "佐藤", "花子", f.dept)
	f.bEmp = testfixture.Employee(t, f.db, "E002", "鈴木", "一郎", f.dept)
	f.aUser = testfixture.User(t, f.db, "sato", "佐藤 花子", f.aEmp, "employee")
	f.bUser = testfixture.User(t, f.db, "suzuki", "鈴木 一郎", f.bEmp, "employee")
	// 予定を管理する人（社員名簿とひも付かない管理者）
	f.mgrUser = testfixture.User(t, f.db, "boss", "管理 太郎", 0, "admin")
	f.svc = schedule.NewService(f.db)
	f.a = schedule.Viewer{UserID: f.aUser, EmployeeID: &f.aEmp}
	f.b = schedule.Viewer{UserID: f.bUser, EmployeeID: &f.bEmp}
	f.aActor = biz.Actor{UserID: f.aUser, LoginID: "sato"}
	f.bActor = biz.Actor{UserID: f.bUser, LoginID: "suzuki"}
	f.admin = biz.Actor{UserID: f.mgrUser, LoginID: "boss"}
	return f
}

func TestGrantsFollowOwnAbility(t *testing.T) {
	f := newDelegFixture(t)
	d, created, err := f.svc.GrantDelegation(f.ctx, f.aUser, schedule.DelegationInput{DelegateUserID: f.bUser,
		Level: schedule.LevelEditDelete, IncludePrivate: true}, f.aActor)
	if err != nil || !created || d.Status != schedule.DelegationActive {
		t.Fatalf("代理を付けられません: %v %+v", err, d)
	}
	g, err := f.svc.Grants(f.ctx, f.bUser, schedule.Ability{Read: true, Create: true})
	if err != nil || g[f.aEmp].Level != schedule.LevelEditDelete || !g[f.aEmp].Create || !g[f.aEmp].Delete || !g[f.aEmp].IncludePrivate {
		t.Fatalf("効いている代理: %v %+v", err, g)
	}
	// 代理の人に予定を登録する権限が無ければ、見るだけ
	if g, _ := f.svc.Grants(f.ctx, f.bUser, schedule.Ability{Read: true}); g[f.aEmp].Level != schedule.LevelView || g[f.aEmp].Create || g[f.aEmp].Delete {
		t.Fatalf("予定を登録する権限の無い代理: %+v", g)
	}
	// 予定を見られなければ、代理は効かない
	if g, _ := f.svc.Grants(f.ctx, f.bUser, schedule.Ability{Create: true}); len(g) != 0 {
		t.Fatalf("予定を見られない代理が効いています: %+v", g)
	}
	// 同じ内容で付け直しても、版も操作履歴も増えない（押し直し）
	again, created, err := f.svc.GrantDelegation(f.ctx, f.aUser, schedule.DelegationInput{DelegateUserID: f.bUser,
		Level: schedule.LevelEditDelete, IncludePrivate: true}, f.aActor)
	if err != nil || created || again.Version != d.Version {
		t.Fatalf("同じ内容の付け直し: %v %v %+v", err, created, again)
	}
	var n int
	if err := f.db.Read().QueryRowContext(f.ctx, `SELECT COUNT(*) FROM audit_log WHERE target_type = 'schedule_delegation'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("付け直しで操作履歴が増えました: %v %d", err, n)
	}
	// 自分を代理にはできない。社員名簿とひも付かない人は任せられない
	var verr *biz.ValidationError
	if _, _, err := f.svc.GrantDelegation(f.ctx, f.aUser, schedule.DelegationInput{DelegateUserID: f.aUser, Level: schedule.LevelView}, f.aActor); !errors.As(err, &verr) {
		t.Fatalf("自分を代理にできました: %v", err)
	}
	noEmp := testfixture.User(t, f.db, "noemp", "社員なし", 0, "employee")
	if _, _, err := f.svc.GrantDelegation(f.ctx, noEmp, schedule.DelegationInput{DelegateUserID: f.bUser, Level: schedule.LevelView}, f.admin); !biz.IsCode(err, schedule.CodeNoEmployee) {
		t.Fatalf("社員名簿とひも付かない人の代理: %v", err)
	}
	// 段階の誤り
	if _, _, err := f.svc.GrantDelegation(f.ctx, f.aUser, schedule.DelegationInput{DelegateUserID: f.bUser, Level: "all"}, f.aActor); !errors.As(err, &verr) {
		t.Fatalf("知らない段階を受け付けました: %v", err)
	}
}

func TestPrivateEventsAndManagersAndDelegates(t *testing.T) {
	f := newDelegFixture(t)
	manager := schedule.Viewer{UserID: f.mgrUser, Manager: true}
	priv, err := f.svc.Save(f.ctx, f.a, schedule.EventInput{Title: "通院", StartDate: "2026-09-15", StartTime: "09:00", EndTime: "10:00",
		IsPrivate: true, Location: "〇〇病院", Note: "定期"}, f.aActor)
	if err != nil {
		t.Fatal(err)
	}
	// 予定を管理する人にも、ほかの人の非公開の個人の予定は「予定あり」とだけ見せ、変えさせない
	e, err := f.svc.Event(f.ctx, manager, priv.ID)
	if err != nil || !e.Masked || e.Title != "予定あり" || e.Location != "" || e.Note != "" || e.CanEdit || e.CanDelete {
		t.Fatalf("管理する人から見た非公開の予定: %v %+v", err, e)
	}
	if err := f.svc.Delete(f.ctx, manager, priv.ID, f.admin); !biz.IsCode(err, schedule.CodeNotEditable) {
		t.Fatalf("管理する人が非公開の予定を取り消せました: %v", err)
	}
	// 部署の非公開の予定は、これまでどおり管理する人に見せ、変えさせる
	dept, err := f.svc.Save(f.ctx, f.a, schedule.EventInput{Title: "部署の打合せ", StartDate: "2026-09-15", StartTime: "11:00", EndTime: "12:00",
		Scope: schedule.ScopeDepartment, DepartmentID: &f.dept, IsPrivate: true}, f.aActor)
	if err != nil {
		t.Fatal(err)
	}
	if e, err := f.svc.Event(f.ctx, manager, dept.ID); err != nil || e.Masked || !e.CanEdit {
		t.Fatalf("管理する人から見た部署の非公開の予定: %v %+v", err, e)
	}
	// 非公開の中身を任されていない代理には見せず、変えさせない。任されていれば見えて、段階のとおりに変えられる
	delegate := f.b
	delegate.Delegated = map[int64]schedule.Grant{f.aEmp: {OwnerEmployeeID: f.aEmp, OwnerName: "佐藤 花子", Level: schedule.LevelEdit, Create: true}}
	if e, _ := f.svc.Event(f.ctx, delegate, priv.ID); !e.Masked || e.CanEdit {
		t.Fatalf("非公開の中身を任されていない代理: %+v", e)
	}
	delegate.Delegated[f.aEmp] = schedule.Grant{OwnerEmployeeID: f.aEmp, OwnerName: "佐藤 花子", Level: schedule.LevelEdit, Create: true, IncludePrivate: true}
	if e, _ := f.svc.Event(f.ctx, delegate, priv.ID); e.Masked || e.Title != "通院" || !e.CanEdit || e.CanDelete || !e.ViaDelegation {
		t.Fatalf("非公開の中身も任された代理: %+v", e)
	}
	if err := f.svc.Delete(f.ctx, delegate, priv.ID, f.bActor); !biz.IsCode(err, schedule.CodeNotEditable) || !strings.Contains(err.Error(), "作る・変える") {
		t.Fatalf("作る・変えるの代理の取り消し: %v", err)
	}
	// 代理として変えるときは、持ち主を変えられない
	other := testfixture.Employee(t, f.db, "E003", "田中", "太郎", f.dept)
	if _, err := f.svc.Save(f.ctx, delegate, schedule.EventInput{ID: priv.ID, Title: "通院", StartDate: "2026-09-15", StartTime: "09:00", EndTime: "10:00",
		IsPrivate: true, OwnerEmployeeID: &other, Version: 1}, f.bActor); !biz.IsCode(err, schedule.CodeNotDelegated) {
		t.Fatalf("代理が持ち主を変えられました: %v", err)
	}
	var ae *schedule.AccessError
	if _, err := f.svc.Save(f.ctx, delegate, schedule.EventInput{Title: "勝手に", StartDate: "2026-09-16", StartTime: "09:00", EndTime: "10:00",
		OwnerEmployeeID: &other}, f.bActor); !errors.As(err, &ae) {
		t.Fatalf("任されていない人の予定を入れられました: %v", err)
	}
}

func TestAttendeesAreCheckedAndKept(t *testing.T) {
	f := newDelegFixture(t)
	retired := testfixture.Employee(t, f.db, "E010", "退職", "一郎", f.dept)
	if _, err := f.db.Write().ExecContext(f.ctx, `UPDATE employee SET status = 'retired' WHERE id = ?`, retired); err != nil {
		t.Fatal(err)
	}
	noLogin := testfixture.Employee(t, f.db, "E011", "現場", "四郎", f.dept)
	// 同じ人は 1 回。アカウントの無い在籍中の人は加えられる
	res, err := f.svc.Save(f.ctx, f.a, schedule.EventInput{Title: "会議", StartDate: "2026-09-15", StartTime: "13:00", EndTime: "14:00",
		Attendees: []int64{f.bEmp, noLogin, f.bEmp, 0, -1}}, f.aActor)
	if err != nil {
		t.Fatal(err)
	}
	e, _ := f.svc.Event(f.ctx, f.a, res.ID)
	if len(e.Attendees) != 2 {
		t.Fatalf("参加者: %+v", e.Attendees)
	}
	// 退職した人は新しく加えられない
	var verr *biz.ValidationError
	if _, err := f.svc.Save(f.ctx, f.a, schedule.EventInput{ID: res.ID, Title: "会議", StartDate: "2026-09-15", StartTime: "13:00", EndTime: "14:00",
		Attendees: []int64{f.bEmp, retired}, Version: 1}, f.aActor); !errors.As(err, &verr) || !strings.Contains(verr.Fields["attendees"], "退職 一郎") {
		t.Fatalf("退職した人を加えられました: %v", err)
	}
	// 前から入っている人がアカウントを無効にされても、残して「無効」と出す
	if _, err := f.db.Write().ExecContext(f.ctx, `UPDATE app_user SET is_active = 0 WHERE id = ?`, f.bUser); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Save(f.ctx, f.a, schedule.EventInput{ID: res.ID, Title: "会議（変更）", StartDate: "2026-09-15", StartTime: "13:00", EndTime: "14:00",
		Attendees: []int64{f.bEmp, noLogin}, Version: 1}, f.aActor); err != nil {
		t.Fatalf("無効になった参加者を残す変更: %v", err)
	}
	e, _ = f.svc.Event(f.ctx, f.a, res.ID)
	for _, a := range e.Attendees {
		if (a.ID == f.bEmp) != a.Inactive {
			t.Fatalf("無効の印: %+v", e.Attendees)
		}
	}
}
