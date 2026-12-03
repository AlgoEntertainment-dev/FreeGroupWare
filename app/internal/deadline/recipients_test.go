package deadline_test

import (
	"testing"

	"gyomu/app/internal/claim"
	"gyomu/app/internal/deadline"
	"gyomu/app/internal/modules"
	"gyomu/app/internal/notifyrule"
	"gyomu/app/internal/rbac"
	"gyomu/app/internal/testfixture"
	"gyomu/app/internal/timeutil"
)

// 「お知らせの宛先」で追加した人への期限の通知（部署と配下・権限・無効なユーザー・販売の担当部署の範囲・使っていない機能）を、
// 実際の見回りで確かめる。

func (e *denv) exec(query string, args ...any) {
	e.t.Helper()
	if _, err := e.db.Write().ExecContext(e.ctx, query, args...); err != nil {
		e.t.Fatal(err)
	}
}

// customRole は、指定の権限（と範囲）だけを持つ役割を作り、ID を返す。
func (e *denv) customRole(code string, perms map[string]string) int64 {
	e.t.Helper()
	now := timeutil.NowString()
	res, err := e.db.Write().ExecContext(e.ctx, `INSERT INTO role (code, name, created_at, updated_at) VALUES (?, ?, ?, ?)`, code, code, now, now)
	if err != nil {
		e.t.Fatal(err)
	}
	id, _ := res.LastInsertId()
	for perm, scope := range perms {
		e.exec(`INSERT INTO role_permission (role_id, permission, scope) VALUES (?, ?, ?)`, id, perm, scope)
	}
	return id
}

// person は社員とユーザーを作り、役割を付けてユーザー ID を返す。
func (e *denv) person(no, last, first string, dept, roleID int64) int64 {
	e.t.Helper()
	uid := testfixture.User(e.t, e.db, "u"+no, last+" "+first, testfixture.Employee(e.t, e.db, no, last, first, dept))
	e.exec(`INSERT INTO user_role (user_id, role_id) VALUES (?, ?)`, uid, roleID)
	return uid
}

// setTargets は連携元の「お知らせの宛先」（追加の宛先）を保存する。
func (e *denv) setTargets(source string, targets ...notifyrule.Target) {
	e.t.Helper()
	svc := notifyrule.NewService(e.db)
	v, err := svc.View(e.ctx, deadline.CategoryPrefix+source)
	if err != nil {
		e.t.Fatal(err)
	}
	if _, err := svc.Save(e.ctx, deadline.CategoryPrefix+source, targets, v.Version, e.admin); err != nil {
		e.t.Fatalf("宛先を保存できません: %v", err)
	}
}

func id64(v int64) *int64 { return &v }

func (e *denv) principal(uid int64) *rbac.Principal {
	e.t.Helper()
	p, err := rbac.LoadPrincipal(e.ctx, e.db.Read(), uid)
	if err != nil {
		e.t.Fatal(err)
	}
	return p
}

func TestExtraRecipientsGetDeadlineNotices(t *testing.T) {
	e := newDEnv(t)
	var gyomu int64
	if err := e.db.Read().QueryRowContext(e.ctx, `SELECT department_id FROM employee WHERE id = ?`, e.satoEmp).Scan(&gyomu); err != nil {
		t.Fatal(err)
	}
	genba := testfixture.Department(t, e.db, "D02", "現場課", gyomu)
	reader := e.customRole("claim_reader", map[string]string{rbac.PermClaimRead: "all"})
	other := e.customRole("no_claim", map[string]string{rbac.PermNotificationRead: "self"})
	kacho := e.person("E010", "山本", "課長", genba, reader)
	hira := e.person("E011", "木村", "一郎", gyomu, other)
	off := e.person("E012", "無効", "花子", gyomu, reader)
	e.exec(`UPDATE app_user SET is_active = 0 WHERE id = ?`, off)

	// 種類の一覧に、連携元ごとの種類が並ぶ。いつも届く人は「期限通知」の設定のとおり
	v, err := notifyrule.NewService(e.db).View(e.ctx, deadline.CategoryPrefix+"claim_response")
	if err != nil {
		t.Fatal(err)
	}
	if v.Label != "クレームの対応期限" || len(v.Defaults.Labels) != 2 || v.Defaults.Link != "/deadlines" || v.PermissionLabel != "クレームの記録を見る" {
		t.Fatalf("クレームの対応期限の表示: %+v", v)
	}

	// クレームの対応期限を、業務部（配下の現場課も含む）の人にも届ける
	e.setTargets("claim_response", notifyrule.Target{Kind: notifyrule.KindDepartment, DepartmentID: id64(gyomu), IncludeChildren: true})
	if _, err := e.clm.Save(e.ctx, claim.Input{Title: "配送の遅れ", ReceivedOn: "2026-09-10", ResponseDueOn: "2026-09-12"}, e.admin); err != nil {
		t.Fatal(err)
	}
	if r := e.scan(); r.Notified != 1 {
		t.Fatalf("見回り: %+v", r)
	}
	// 管理者（いつも届く人）・現場課の課長（配下の部署）・佐藤さん（業務部。一般社員もクレームを見られる）に 1 回ずつ
	for name, uid := range map[string]int64{"管理者": e.adminID, "現場課の課長": kacho, "佐藤さん": e.satoID} {
		if n := e.notices(uid); n != 1 {
			t.Errorf("%sへの通知: %d 件（1 件のはず）", name, n)
		}
	}
	// クレームを見る権限の無い人・無効な人には届かない
	for name, uid := range map[string]int64{"権限の無い人": hira, "無効な人": off} {
		if n := e.notices(uid); n != 0 {
			t.Errorf("%sに届きました: %d 件", name, n)
		}
	}

	// 管理者へ知らせない設定にしても、追加の宛先には届く（いつも届く人の設定とは別）
	rules, _ := e.svc.Rules(e.ctx)
	for _, r := range rules {
		if r.Source == "claim_response" {
			if err := e.svc.UpdateRule(e.ctx, deadline.RuleInput{Source: r.Source, LeadDays: r.LeadDays, RepeatDays: r.RepeatDays,
				NotifyAdmins: false, NotifyAssignee: true, Enabled: true, Version: r.Version}, e.admin); err != nil {
				t.Fatal(err)
			}
		}
	}
	e.at("2026-09-11 08:00")
	if r := e.scan(); r.Notified != 1 {
		t.Fatalf("翌日の見回り: %+v", r)
	}
	if e.notices(e.adminID) != 1 || e.notices(kacho) != 2 {
		t.Fatalf("管理者 %d 件 / 課長 %d 件", e.notices(e.adminID), e.notices(kacho))
	}
	if v, _ := notifyrule.NewService(e.db).View(e.ctx, deadline.CategoryPrefix+"claim_response"); len(v.Defaults.Labels) != 1 {
		t.Fatalf("いつも届く人の表示: %+v", v.Defaults)
	}
}

func TestDeadlineNoticesRespectSalesDepartmentScope(t *testing.T) {
	e := newDEnv(t)
	s1 := testfixture.Department(t, e.db, "S1", "営業一部", 0)
	s2 := testfixture.Department(t, e.db, "S2", "営業二部", 0)
	deptRole := e.customRole("order_dept", map[string]string{rbac.PermOrderRead: "department"})
	allRole := e.customRole("order_all", map[string]string{rbac.PermOrderRead: "all"})
	noOrder := e.customRole("no_order", map[string]string{rbac.PermNotificationRead: "self"})
	u1 := e.person("E020", "一部", "課長", s1, deptRole)
	u2 := e.person("E021", "二部", "課長", s2, deptRole)
	u3 := e.person("E022", "全社", "部長", s2, allRole)
	u4 := e.person("E023", "権限", "なし", s1, noOrder)

	// 受注の納期を、「部署の範囲で受注を見られる役割」の人・全社を見られる部長・受注を見られない人にも届ける設定
	e.setTargets("order_due", notifyrule.Target{Kind: notifyrule.KindRole, RoleID: id64(deptRole)},
		notifyrule.Target{Kind: notifyrule.KindUser, UserID: id64(u3)}, notifyrule.Target{Kind: notifyrule.KindUser, UserID: id64(u4)})

	// 営業一部が担当の受注（納期は 3 日後）
	now := timeutil.NowString()
	res, err := e.db.Write().ExecContext(e.ctx, `INSERT INTO customer (code, name, department_id, created_at, updated_at) VALUES ('C001', '山田工業', ?, ?, ?)`, s1, now, now)
	if err != nil {
		t.Fatal(err)
	}
	cust, _ := res.LastInsertId()
	e.exec(`INSERT INTO sales_order (order_no, customer_id, subject, ordered_on, due_on, status, department_id, created_at, updated_at)
        VALUES ('O-0001', ?, '部品の加工', '2026-09-01', '2026-09-13', 'open', ?, ?, ?)`, cust, s1, now, now)
	if r := e.scan(); r.Notified != 1 {
		t.Fatalf("見回り: %+v", r)
	}
	// 範囲に入る人（営業一部の課長・全社の部長）と管理者にだけ届く
	for name, uid := range map[string]int64{"管理者": e.adminID, "営業一部の課長": u1, "全社の部長": u3} {
		if n := e.notices(uid); n != 1 {
			t.Errorf("%sへの通知: %d 件（1 件のはず）", name, n)
		}
	}
	// 範囲の外（営業二部の課長）・受注を見る権限の無い人には、件名も届かない
	for name, uid := range map[string]int64{"営業二部の課長": u2, "権限の無い人": u4} {
		if n := e.notices(uid); n != 0 {
			t.Errorf("%sに届きました: %d 件", name, n)
		}
	}
	var items []int64
	rows, err := e.db.Read().QueryContext(e.ctx, `SELECT id FROM deadline_item WHERE source = 'order_due'`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var id int64
		_ = rows.Scan(&id)
		items = append(items, id)
	}
	_ = rows.Close()
	if len(items) != 1 {
		t.Fatalf("期限の一覧: %v", items)
	}
	// 同じ決まり（期限の一覧の範囲）で、1 件ごとに見られるかを返す
	for name, c := range map[string]struct {
		uid  int64
		want bool
	}{"営業一部の課長": {u1, true}, "営業二部の課長": {u2, false}, "全社の部長": {u3, true}, "権限の無い人": {u4, false}} {
		p := e.principal(c.uid)
		got, err := deadline.CanSeeItem(e.ctx, e.db.Read(), p, items[0])
		if err != nil {
			t.Fatal(err)
		}
		if got != c.want {
			t.Errorf("%s が見られるか: %v（%v のはず）", name, got, c.want)
		}
	}
	v, _ := notifyrule.NewService(e.db).View(e.ctx, deadline.CategoryPrefix+"order_due")
	if v.ItemNote == "" || v.PermissionLabel != "受注を見る" || !v.ModuleEnabled {
		t.Fatalf("受注の納期の表示: %+v", v)
	}

	// 受注の機能を止めると、追加の宛先にも届かない（見回りが受注を調べない）
	if _, err := modules.Disable(e.ctx, e.db, modules.Order, nil); err != nil {
		t.Fatal(err)
	}
	e.exec(`INSERT INTO sales_order (order_no, customer_id, subject, ordered_on, due_on, status, department_id, created_at, updated_at)
        VALUES ('O-0002', ?, '別の加工', '2026-09-01', '2026-09-12', 'open', ?, ?, ?)`, cust, s1, now, now)
	e.at("2026-09-11 08:00")
	e.scan()
	if n := e.notices(u1); n != 1 {
		t.Errorf("使っていない機能の期限が届きました: %d 件", n)
	}
	if v, _ := notifyrule.NewService(e.db).View(e.ctx, deadline.CategoryPrefix+"order_due"); v.ModuleEnabled {
		t.Error("使っていない機能であることを示していません")
	}
}
