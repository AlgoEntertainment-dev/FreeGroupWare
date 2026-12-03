package notifyrule_test

import (
	"context"
	"errors"
	"sort"
	"strings"
	"testing"

	"gyomu/app/internal/biz"
	"gyomu/app/internal/modules"
	"gyomu/app/internal/notify"
	"gyomu/app/internal/notifyrule"
	"gyomu/app/internal/rbac"
	"gyomu/app/internal/store"
	"gyomu/app/internal/testfixture"
	"gyomu/app/internal/timeutil"
)

// お知らせの宛先の設定（役割・部署と配下・特定の人・重複・無効なユーザー・権限・使っていない機能・1 件ごとの確認）を、
// 実際の DB と notify.Create で確かめる。

// テスト用の種類。
const (
	catBasic   = "test.basic"   // 権限の確認なし
	catApprove = "test.approve" // 受け取るには「承認・差戻し・却下する」の権限が要る
	catVehicle = "test.vehicle" // 車両の機能を使っているときだけ
	catCanSee  = "test.cansee"  // 1 件ごとの確認で、製造部の人には見せない
)

func init() {
	notifyrule.Register(notifyrule.Category{Code: catBasic, Label: "テスト（基本）", Group: notifyrule.GroupSystem, Match: []string{"test_basic"}})
	notifyrule.Register(notifyrule.Category{Code: catApprove, Label: "テスト（承認）", Group: notifyrule.GroupSystem,
		ReadPermission: rbac.PermApprovalApprove, Match: []string{"test_approve"}})
	notifyrule.Register(notifyrule.Category{Code: catVehicle, Label: "テスト（車両）", Group: notifyrule.GroupSystem,
		Modules: []string{modules.Vehicle}, Match: []string{"test_vehicle"}})
	notifyrule.Register(notifyrule.Category{Code: catCanSee, Label: "テスト（1 件ごと）", Group: notifyrule.GroupSystem,
		Match: []string{"test_cansee"},
		CanSee: func(ctx context.Context, q store.Queryer, p *rbac.Principal, n notify.New) (bool, error) {
			var dept string
			err := q.QueryRowContext(ctx, `SELECT COALESCE(d.name, '') FROM app_user u
                LEFT JOIN employee e ON e.id = u.employee_id LEFT JOIN department d ON d.id = e.department_id WHERE u.id = ?`, p.UserID).Scan(&dept)
			return dept != "製造部", err
		}})
}

// 組織
//
//	営業部（sales）─ 営業1課（sales1）
//	製造部（factory）
type env struct {
	t     *testing.T
	ctx   context.Context
	db    *store.DB
	svc   *notifyrule.Service
	actor biz.Actor

	sales, sales1, factory int64
	admin                  int64 // 管理者（社員なし）
	boss                   int64 // 営業部・承認者
	s1                     int64 // 営業1課・一般社員
	fac                    int64 // 製造部・一般社員
	inactive               int64 // 営業部・承認者・無効
	retired                int64 // 営業部・一般社員・退職した社員
}

func newEnv(t *testing.T) *env {
	t.Helper()
	db := testfixture.NewDB(t)
	testfixture.Company(t, db, "テスト株式会社")
	e := &env{t: t, ctx: context.Background(), db: db, svc: notifyrule.NewService(db)}
	e.sales = testfixture.Department(t, db, "SALES", "営業部", 0)
	e.sales1 = testfixture.Department(t, db, "SALES1", "営業1課", e.sales)
	e.factory = testfixture.Department(t, db, "FAC", "製造部", 0)
	e.admin = testfixture.User(t, db, "admin", "管理者", 0, "admin")
	e.boss = testfixture.User(t, db, "boss", "鈴木 部長", testfixture.Employee(t, db, "E1", "鈴木", "部長", e.sales), "approver")
	e.s1 = testfixture.User(t, db, "s1", "佐藤 花子", testfixture.Employee(t, db, "E2", "佐藤", "花子", e.sales1), "employee")
	e.fac = testfixture.User(t, db, "fac", "田中 太郎", testfixture.Employee(t, db, "E3", "田中", "太郎", e.factory), "employee")
	e.inactive = testfixture.User(t, db, "gone", "無効 次郎", testfixture.Employee(t, db, "E4", "無効", "次郎", e.sales), "approver")
	retiredEmp := testfixture.Employee(t, db, "E5", "退職", "三郎", e.sales)
	e.retired = testfixture.User(t, db, "retired", "退職 三郎", retiredEmp, "employee")
	e.exec(`UPDATE app_user SET is_active = 0 WHERE id = ?`, e.inactive)
	e.exec(`UPDATE employee SET status = 'retired', retired_on = '2026-08-31' WHERE id = ?`, retiredEmp)
	e.actor = biz.Actor{UserID: e.admin, LoginID: "admin"}
	return e
}

func (e *env) exec(query string, args ...any) {
	e.t.Helper()
	if _, err := e.db.Write().ExecContext(e.ctx, query, args...); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) roleID(code string) int64 {
	e.t.Helper()
	var id int64
	if err := e.db.Read().QueryRowContext(e.ctx, `SELECT id FROM role WHERE code = ?`, code).Scan(&id); err != nil {
		e.t.Fatal(err)
	}
	return id
}

func ptr(v int64) *int64 { return &v }

func role(id int64) notifyrule.Target {
	return notifyrule.Target{Kind: notifyrule.KindRole, RoleID: ptr(id)}
}
func dept(id int64, children bool) notifyrule.Target {
	return notifyrule.Target{Kind: notifyrule.KindDepartment, DepartmentID: ptr(id), IncludeChildren: children}
}
func user(id int64) notifyrule.Target {
	return notifyrule.Target{Kind: notifyrule.KindUser, UserID: ptr(id)}
}

// save は種類の宛先を保存する（いまの版を読んでから）。
func (e *env) save(code string, targets ...notifyrule.Target) {
	e.t.Helper()
	v, err := e.svc.View(e.ctx, code)
	if err != nil {
		e.t.Fatal(err)
	}
	if _, err := e.svc.Save(e.ctx, code, targets, v.Version, e.actor); err != nil {
		e.t.Fatalf("宛先を保存できません: %v", err)
	}
}

// send はお知らせを送り、届いた人を ID の順に返す。
func (e *env) send(n notify.New) []int64 {
	e.t.Helper()
	if n.Title == "" {
		n.Title = "テストのお知らせ"
	}
	id, err := notify.Create(e.ctx, e.db.Write(), n)
	if err != nil {
		e.t.Fatal(err)
	}
	if id == 0 {
		return nil
	}
	rows, err := e.db.Read().QueryContext(e.ctx, `SELECT user_id FROM notification_recipient WHERE notification_id = ? ORDER BY user_id`, id)
	if err != nil {
		e.t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var out []int64
	for rows.Next() {
		var u int64
		if err := rows.Scan(&u); err != nil {
			e.t.Fatal(err)
		}
		out = append(out, u)
	}
	return out
}

func ids(v ...int64) []int64 {
	sort.Slice(v, func(i, j int) bool { return v[i] < v[j] })
	return v
}

func same(a, b []int64) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestRoleDepartmentAndUserTargets(t *testing.T) {
	e := newEnv(t)
	basic := notify.New{Kind: "test_basic"}

	// 設定が無ければ、いつも届く人（呼び出し側の指定）だけ
	if got := e.send(notify.New{Kind: "test_basic", UserIDs: []int64{e.admin}}); !same(got, ids(e.admin)) {
		t.Fatalf("設定なし: %v", got)
	}

	// 役割: 承認者の役割を持つ、ログインできる人（無効な人は除く）
	e.save(catBasic, role(e.roleID("approver")))
	if got := e.send(basic); !same(got, ids(e.boss)) {
		t.Fatalf("役割「承認者」: %v（鈴木部長だけのはず）", got)
	}

	// 部署（配下を含めない）: 営業部の人だけ。無効な人・退職した社員・営業1課の人は届かない
	e.save(catBasic, dept(e.sales, false))
	if got := e.send(basic); !same(got, ids(e.boss)) {
		t.Fatalf("部署「営業部」: %v", got)
	}

	// 部署（配下も含める）: 営業1課の人にも届く
	e.save(catBasic, dept(e.sales, true))
	if got := e.send(basic); !same(got, ids(e.boss, e.s1)) {
		t.Fatalf("部署「営業部（配下も含む）」: %v", got)
	}

	// 特定の人
	e.save(catBasic, user(e.fac))
	if got := e.send(basic); !same(got, ids(e.fac)) {
		t.Fatalf("特定の人: %v", got)
	}

	// 無効なユーザーは宛先に選べない
	v, _ := e.svc.View(e.ctx, catBasic)
	_, err := e.svc.Save(e.ctx, catBasic, []notifyrule.Target{user(e.inactive)}, v.Version, e.actor)
	var verr *biz.ValidationError
	if !errors.As(err, &verr) {
		t.Fatalf("無効なユーザーを宛先にできました: %v", err)
	}

	// 部署を削除すると、その部署の宛先にはだれも届かない（画面では「削除された部署」と出す）
	e.save(catBasic, dept(e.factory, false))
	e.exec(`UPDATE department SET deleted_at = '2026-09-01T00:00:00Z' WHERE id = ?`, e.factory)
	if got := e.send(basic); len(got) != 0 {
		t.Fatalf("削除した部署の人に届きました: %v", got)
	}
	v, _ = e.svc.View(e.ctx, catBasic)
	if len(v.Targets) != 1 || !v.Targets[0].Missing || v.Targets[0].Label != "（削除された部署）" {
		t.Fatalf("削除した部署の表示: %+v", v.Targets)
	}
}

func TestDedupeWithDefaultsAndExcludes(t *testing.T) {
	e := newEnv(t)
	// 同じ人を役割・部署・人の 3 通りで指定しても、1 回だけ届く。いつも届く人と重なっても 1 回
	e.save(catBasic, role(e.roleID("approver")), dept(e.sales, true), user(e.boss), user(e.boss))
	v, _ := e.svc.View(e.ctx, catBasic)
	if len(v.Targets) != 3 {
		t.Fatalf("同じ宛先を 1 つにまとめていません: %+v", v.Targets)
	}
	got := e.send(notify.New{Kind: "test_basic", UserIDs: []int64{e.admin, e.boss}})
	if !same(got, ids(e.admin, e.boss, e.s1)) {
		t.Fatalf("重なりのある宛先: %v", got)
	}
	// 除く人（申請者本人など）には、追加の宛先でも届かない
	got = e.send(notify.New{Kind: "test_basic", UserIDs: []int64{e.admin}, ExcludeUserIDs: []int64{e.s1}})
	if !same(got, ids(e.admin, e.boss)) {
		t.Fatalf("除く人に届きました: %v", got)
	}
}

func TestInactiveUsersSkipped(t *testing.T) {
	e := newEnv(t)
	e.save(catBasic, dept(e.sales, true))
	// 送るときに無効なら届かない（保存したときに有効でも）
	e.exec(`UPDATE app_user SET is_active = 0 WHERE id = ?`, e.s1)
	if got := e.send(notify.New{Kind: "test_basic"}); !same(got, ids(e.boss)) {
		t.Fatalf("無効にした人に届きました: %v", got)
	}
	p, err := e.svc.Preview(e.ctx, catBasic, []notifyrule.Target{dept(e.sales, true)})
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Recipients) != 1 || p.Recipients[0].UserID != e.boss {
		t.Fatalf("届く人: %+v", p.Recipients)
	}
	var reasons []string
	for _, s := range p.Skipped {
		reasons = append(reasons, s.Name+":"+s.Reason)
	}
	// 無効な人は理由つきで「届かない人」に出す。退職した社員は宛先に含めない
	if len(p.Skipped) != 2 || !strings.Contains(strings.Join(reasons, ","), "ログインできない") {
		t.Fatalf("届かない人: %v", reasons)
	}
	for _, s := range p.Skipped {
		if s.UserID == e.retired {
			t.Fatalf("退職した社員が宛先に入っています: %+v", s)
		}
	}
}

func TestPermissionFilter(t *testing.T) {
	e := newEnv(t)
	// 受け取るのに「承認・差戻し・却下する」の権限が要る種類: 一般社員には届かない
	e.save(catApprove, dept(e.sales, true), user(e.fac))
	if got := e.send(notify.New{Kind: "test_approve"}); !same(got, ids(e.boss)) {
		t.Fatalf("権限の無い人に届きました: %v", got)
	}
	p, err := e.svc.Preview(e.ctx, catApprove, []notifyrule.Target{dept(e.sales, true), user(e.fac)})
	if err != nil {
		t.Fatal(err)
	}
	var skippedNames []string
	for _, s := range p.Skipped {
		skippedNames = append(skippedNames, s.Name)
		if s.UserID != e.inactive && !strings.Contains(s.Reason, "承認・差戻し・却下する") {
			t.Errorf("届かない理由: %+v", s)
		}
	}
	if len(p.Recipients) != 1 || len(p.Skipped) != 3 {
		t.Fatalf("届く人 %+v / 届かない人 %v", p.Recipients, skippedNames)
	}
}

func TestModuleDisabledSendsNothing(t *testing.T) {
	e := newEnv(t)
	e.save(catVehicle, user(e.fac))
	// 車両の機能を使っていないうちは、追加の宛先にも届かない
	if got := e.send(notify.New{Kind: "test_vehicle"}); len(got) != 0 {
		t.Fatalf("使っていない機能のお知らせが届きました: %v", got)
	}
	if p, _ := e.svc.Preview(e.ctx, catVehicle, []notifyrule.Target{user(e.fac)}); !p.ModuleOff {
		t.Fatal("使っていない機能であることを示していません")
	}
	if v, _ := e.svc.View(e.ctx, catVehicle); v.ModuleEnabled || len(v.ModuleNames) != 1 {
		t.Fatalf("機能の表示: %+v", v)
	}
	if _, err := modules.Enable(e.ctx, e.db, modules.Vehicle, true, nil); err != nil {
		t.Fatal(err)
	}
	if got := e.send(notify.New{Kind: "test_vehicle"}); !same(got, ids(e.fac)) {
		t.Fatalf("機能を使い始めた後: %v", got)
	}
}

func TestPerItemVisibility(t *testing.T) {
	e := newEnv(t)
	// 1 件ごとの確認で見られない人（製造部）には、宛先に入れていても届かない
	e.save(catCanSee, dept(e.factory, false), user(e.boss))
	if got := e.send(notify.New{Kind: "test_cansee", UserIDs: []int64{e.admin}}); !same(got, ids(e.admin, e.boss)) {
		t.Fatalf("見られない人に届きました: %v", got)
	}
}

func TestSaveConflictValidationAndAudit(t *testing.T) {
	e := newEnv(t)
	if _, err := e.svc.Save(e.ctx, "no.such.category", nil, 0, e.actor); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("無い種類: %v", err)
	}
	// 項目の誤り
	var verr *biz.ValidationError
	if _, err := e.svc.Save(e.ctx, catBasic, []notifyrule.Target{{Kind: "group"}}, 0, e.actor); !errors.As(err, &verr) {
		t.Fatalf("種類の誤り: %v", err)
	}
	if _, err := e.svc.Save(e.ctx, catBasic, []notifyrule.Target{{Kind: notifyrule.KindRole}}, 0, e.actor); !errors.As(err, &verr) {
		t.Fatalf("役割を選んでいない: %v", err)
	}
	if _, err := e.svc.Save(e.ctx, catBasic, []notifyrule.Target{role(99999)}, 0, e.actor); !errors.As(err, &verr) {
		t.Fatalf("無い役割: %v", err)
	}
	many := make([]notifyrule.Target, notifyrule.MaxTargets+1)
	for i := range many {
		many[i] = user(e.fac)
	}
	if _, err := e.svc.Save(e.ctx, catBasic, many, 0, e.actor); !errors.As(err, &verr) {
		t.Fatalf("多すぎる宛先: %v", err)
	}

	// 1 回目（版 0 → 1）。古い版での保存は競合
	saved, err := e.svc.Save(e.ctx, catBasic, []notifyrule.Target{role(e.roleID("approver"))}, 0, e.actor)
	if err != nil {
		t.Fatal(err)
	}
	if saved.Version != 1 || len(saved.Targets) != 1 || saved.Targets[0].Label != "役割「承認者」" || saved.UpdatedByName != "管理者" {
		t.Fatalf("保存の結果: %+v", saved)
	}
	if _, err := e.svc.Save(e.ctx, catBasic, []notifyrule.Target{user(e.fac)}, 0, e.actor); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("古い版で保存できました: %v", err)
	}
	if _, err := e.svc.Save(e.ctx, catBasic, []notifyrule.Target{dept(e.sales, true)}, 1, e.actor); err != nil {
		t.Fatal(err)
	}
	// 外した宛先は論理削除（行は残る）
	var removed, current int
	_ = e.db.Read().QueryRowContext(e.ctx, `SELECT COUNT(*) FROM notification_rule_target WHERE category = ? AND deleted_at IS NOT NULL`, catBasic).Scan(&removed)
	_ = e.db.Read().QueryRowContext(e.ctx, `SELECT COUNT(*) FROM notification_rule_target WHERE category = ? AND deleted_at IS NULL`, catBasic).Scan(&current)
	if removed != 1 || current != 1 {
		t.Fatalf("外した宛先 %d 件 / いまの宛先 %d 件", removed, current)
	}
	// 操作履歴
	var n int
	var summary string
	if err := e.db.Read().QueryRowContext(e.ctx, `SELECT COUNT(*), MAX(summary) FROM audit_log WHERE target_type = 'notification_rule' AND action = 'setting_update'`).Scan(&n, &summary); err != nil {
		t.Fatal(err)
	}
	if n != 2 || !strings.Contains(summary, "テスト（基本）") {
		t.Fatalf("操作履歴: %d 件 %q", n, summary)
	}
}

func TestSystemCategoriesAndMatching(t *testing.T) {
	e := newEnv(t)
	for _, code := range []string{notifyrule.BackupFailed, notifyrule.BackupDirProblem, notifyrule.BackupSucceeded} {
		if _, ok := notifyrule.Lookup(code); !ok {
			t.Errorf("種類 %s が登録されていません", code)
		}
	}
	if c, ok := notifyrule.For(notify.New{Kind: notify.KindBackupFailed}); !ok || c.Code != notifyrule.BackupFailed {
		t.Errorf("バックアップの失敗の種類: %+v", c)
	}
	// 種類の決まっていないシステムのお知らせ（ほかの機能が送るもの）には、宛先の設定を当てない
	if _, ok := notifyrule.For(notify.New{Kind: notify.KindSystem}); ok {
		t.Error("種類の決まっていないお知らせに宛先の設定が当たりました")
	}

	// バックアップの失敗: バックアップの一覧を見る権限がある人にだけ届く（承認者には届かない）
	now := timeutil.NowString()
	res, err := e.db.Write().ExecContext(e.ctx, `INSERT INTO role (code, name, created_at, updated_at) VALUES ('backup_watch', 'バックアップ当番', ?, ?)`, now, now)
	if err != nil {
		t.Fatal(err)
	}
	rid, _ := res.LastInsertId()
	e.exec(`INSERT INTO role_permission (role_id, permission, scope) VALUES (?, ?, 'all')`, rid, rbac.PermBackupRead)
	e.exec(`INSERT INTO user_role (user_id, role_id) VALUES (?, ?)`, e.fac, rid)
	e.save(notifyrule.BackupFailed, role(e.roleID("approver")), user(e.fac))
	got := e.send(notify.New{Kind: notify.KindBackupFailed, Title: "自動バックアップに失敗しました", RoleCodes: []string{rbac.RoleCodeAdmin}})
	if !same(got, ids(e.admin, e.fac)) {
		t.Fatalf("バックアップの失敗の宛先: %v（管理者と田中さんだけのはず）", got)
	}
	// 画面の表示: いつも届く人は管理者、受け取るのに必要な権限
	v, err := e.svc.View(e.ctx, notifyrule.BackupFailed)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(v.Defaults.Labels, ",") != "管理者" || v.PermissionLabel != "バックアップの一覧を見る" || !v.ModuleEnabled {
		t.Fatalf("バックアップの失敗の表示: %+v", v)
	}
}

func TestOptions(t *testing.T) {
	e := newEnv(t)
	o, err := e.svc.Options(e.ctx)
	if err != nil {
		t.Fatal(err)
	}
	// 部署は並び順（並び順が同じならコード順）で、親の次に子（字下げつき）。人はログインできる人だけ
	var depts []string
	for _, d := range o.Departments {
		depts = append(depts, strings.Repeat("-", d.Depth)+d.Name)
	}
	if strings.Join(depts, ",") != "製造部,営業部,-営業1課" {
		t.Errorf("部署の並び: %v", depts)
	}
	for _, u := range o.Users {
		if u.ID == e.inactive {
			t.Error("無効な人が選択肢にあります")
		}
	}
	if len(o.Roles) < 4 {
		t.Errorf("役割の選択肢: %+v", o.Roles)
	}
}
