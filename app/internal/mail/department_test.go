package mail_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"gyomu/app/internal/biz"
	"gyomu/app/internal/mail"
	"gyomu/app/internal/store"
	"gyomu/app/internal/testfixture"
	"gyomu/app/internal/timeutil"
)

// ---------------------------------------------------------------------------
// 部署を宛先にする試験の道具
//
// 利用者は、パスワードを作らずに直接入れる（作ると 1 人ずつに時間がかかり、100 人の試験ができないため）。
// ---------------------------------------------------------------------------

// deptOf は、部署の ID を code で引く。
func deptOf(t *testing.T, e *env, code string) int64 {
	t.Helper()
	var id int64
	if err := e.db.Read().QueryRowContext(context.Background(),
		`SELECT id FROM department WHERE code = ? AND deleted_at IS NULL`, code).Scan(&id); err != nil {
		t.Fatalf("部署 %s が見つかりません: %v", code, err)
	}
	return id
}

// addUser は、部署に属する利用者を 1 人足して ID を返す（active が false なら、無効にした利用者）。
func addUser(t *testing.T, db *store.DB, login string, dept int64, active bool) int64 {
	t.Helper()
	ctx := context.Background()
	emp := testfixture.Employee(t, db, "E"+login, login, "太郎", dept)
	now := timeutil.NowString()
	on := 0
	if active {
		on = 1
	}
	res, err := db.Write().ExecContext(ctx, `
        INSERT INTO app_user (login_id, display_name, employee_id, password_hash, password_changed_at, is_active, created_at, updated_at)
        VALUES (?, ?, ?, 'dummy', ?, ?, ?, ?)`, login, login+"さん", emp, now, on, now, now)
	if err != nil {
		t.Fatalf("利用者 %s を作れません: %v", login, err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Write().ExecContext(ctx,
		`INSERT INTO user_role (user_id, role_id) SELECT ?, id FROM role WHERE code = 'employee'`, id); err != nil {
		t.Fatalf("利用者 %s に役割を付けられません: %v", login, err)
	}
	return id
}

// addUsers は、部署に属する利用者を n 人足す。
func addUsers(t *testing.T, db *store.DB, prefix string, dept int64, n int) []int64 {
	t.Helper()
	out := make([]int64, 0, n)
	for i := 0; i < n; i++ {
		out = append(out, addUser(t, db, fmt.Sprintf("%s%03d", prefix, i), dept, true))
	}
	return out
}

// sendToDepartments は、部署（と、1 人ずつ選んだ人）を宛先にして送る。
func sendToDepartments(t *testing.T, e *env, from mail.Actor, ids []int64, depts []mail.DraftDepartment) (*mail.SendResult, error) {
	t.Helper()
	ctx := context.Background()
	d, err := e.svc.CreateDraft(ctx, from, mail.DraftInput{
		Subject: "部署宛ての件名", Body: "本文です", RecipientIDs: ids, Departments: depts}, false)
	if err != nil {
		t.Fatalf("下書きを作れません: %v", err)
	}
	return e.svc.Send(ctx, from, d.ID, mail.SendInput{Version: d.Version}, false)
}

// 部署を宛先にすると、送る時点の所属でその部署の人へ展開する。送れない人は除いて名前を返し、自分は入れない。
func TestMailDepartmentExpandsMembersOnSend(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	sales := deptOf(t, e, "SALES") // e.a・e.b・e.c が属する
	general := testfixture.Department(t, e.db, "GENERAL", "総務部", 0)
	addUser(t, e.db, "dept_x", general, true)             // 別の部署の人（宛先に入らない）
	retired := addUser(t, e.db, "dept_off", sales, false) // 無効にした人（除いて名前を返す）

	res, err := sendToDepartments(t, e, e.a, nil, []mail.DraftDepartment{{ID: sales}})
	if err != nil {
		t.Fatalf("部署宛てに送れません: %v", err)
	}
	if res.RecipientCount != 2 {
		t.Fatalf("宛先の人数: %d（営業部の e.b・e.c だけのはず）", res.RecipientCount)
	}
	if len(res.Departments) != 1 || res.Departments[0].Name != "営業部" || res.Departments[0].Count != 2 {
		t.Fatalf("送った結果の部署: %+v", res.Departments)
	}
	if len(res.Excluded) != 1 || res.Excluded[0].ID != retired {
		t.Fatalf("送れない人を名前で返していません: %+v", res.Excluded)
	}
	// 宛先の箱の行（自分＝差出人は宛先にしない）
	if n := e.count(t, `SELECT COUNT(*) FROM mail_box WHERE message_id = ? AND role = 'recipient'`, res.ID); n != 2 {
		t.Errorf("宛先の箱の行: %d", n)
	}
	if n := e.count(t, `SELECT COUNT(*) FROM mail_box WHERE message_id = ? AND user_id = ? AND role = 'recipient'`,
		res.ID, e.a.UserID); n != 0 {
		t.Errorf("自分を宛先に入れています")
	}
	// どの部署から入ったかを残す
	if n := e.count(t, `SELECT COUNT(*) FROM mail_recipient WHERE message_id = ? AND department_id = ?`, res.ID, sales); n != 2 {
		t.Errorf("部署から入った宛先の印: %d", n)
	}
	// 受け取った人の画面でも「営業部（2 人）」と分かる
	m, err := e.svc.Open(ctx, e.b.UserID, res.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Departments) != 1 || m.Departments[0].Name != "営業部" || m.Departments[0].Count != 2 {
		t.Errorf("受け取った人から見た部署: %+v", m.Departments)
	}
}

// 送れる人が 1 人もいない部署・消された部署は、黙って落とさずに断る。
func TestMailDepartmentWithoutSendableIsRefused(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	empty := testfixture.Department(t, e.db, "EMPTY", "経理部", 0)
	addUser(t, e.db, "dept_none", empty, false) // 無効な人しかいない

	_, err := sendToDepartments(t, e, e.a, nil, []mail.DraftDepartment{{ID: empty}})
	if !strings.Contains(fieldMessage(t, err, "departments"), "経理部") {
		t.Fatalf("送れる人のいない部署を断っていません: %v", err)
	}
	// 下書きにしてから部署を消したときも、送る前に断る
	d, err := e.svc.CreateDraft(ctx, e.a, mail.DraftInput{Subject: "件名", Body: "本文",
		Departments: []mail.DraftDepartment{{ID: empty}}}, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.db.Write().ExecContext(ctx, `UPDATE department SET deleted_at = ? WHERE id = ?`, timeutil.NowString(), empty); err != nil {
		t.Fatal(err)
	}
	_, err = e.svc.Send(ctx, e.a, d.ID, mail.SendInput{Version: d.Version}, false)
	if !strings.Contains(fieldMessage(t, err, "departments"), "見つかりません") {
		t.Fatalf("消された部署を断っていません: %v", err)
	}
}

// fieldMessage は、項目ごとの誤り（入力の断り）から、その項目の案内を取り出す。
func fieldMessage(t *testing.T, err error, field string) string {
	t.Helper()
	var ve *biz.ValidationError
	if err == nil || !errors.As(err, &ve) {
		return ""
	}
	return ve.Fields[field]
}

// 配下の部署を含めるかは選べる（既定は、その部署だけ）。
func TestMailDepartmentIncludeChildren(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	sales := deptOf(t, e, "SALES")
	first := testfixture.Department(t, e.db, "SALES1", "営業一課", sales)
	child := addUser(t, e.db, "dept_child", first, true)
	// 送れる人全員（＝全員宛ての決まり）に当たらないように、部署の外にも人を置く
	addUser(t, e.db, "dept_out", testfixture.Department(t, e.db, "GENERAL", "総務部", 0), true)

	// 既定（その部署だけ）: 営業一課の人は入らない
	p, err := e.svc.PreviewRecipients(ctx, e.a.UserID, mail.PreviewInput{
		Departments: []mail.DraftDepartment{{ID: sales}}}, false)
	if err != nil {
		t.Fatal(err)
	}
	if p.Count != 2 {
		t.Errorf("その部署だけのときの人数: %d", p.Count)
	}
	// 配下も含める
	p, err = e.svc.PreviewRecipients(ctx, e.a.UserID, mail.PreviewInput{
		Departments: []mail.DraftDepartment{{ID: sales, IncludeChildren: true}}}, false)
	if err != nil {
		t.Fatal(err)
	}
	if p.Count != 3 {
		t.Errorf("配下を含めたときの人数: %d", p.Count)
	}
	res, err := sendToDepartments(t, e, e.a, nil, []mail.DraftDepartment{{ID: sales, IncludeChildren: true}})
	if err != nil {
		t.Fatalf("配下を含めて送れません: %v", err)
	}
	if n := e.count(t, `SELECT COUNT(*) FROM mail_box WHERE message_id = ? AND user_id = ? AND role = 'recipient'`,
		res.ID, child); n != 1 {
		t.Errorf("配下の部署の人に届いていません")
	}
	// 部署の一覧の人数（その部署だけ・配下を含む）
	list, err := e.svc.ListDepartments(ctx, e.a.UserID)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range list {
		if d.ID == sales && (d.Count != 2 || d.CountWithChildren != 3) {
			t.Errorf("部署の一覧の人数: %+v", d)
		}
		if d.ID == first && (d.Count != 1 || *d.ParentID != sales) {
			t.Errorf("配下の部署の行: %+v", d)
		}
	}
}

// 送ったあとに部署の名前が変わっても・部署が無くなっても、送ったメールの宛先と表示は変わらない。
func TestMailDepartmentSnapshotSurvivesRename(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	sales := deptOf(t, e, "SALES")
	res, err := sendToDepartments(t, e, e.a, nil, []mail.DraftDepartment{{ID: sales}})
	if err != nil {
		t.Fatal(err)
	}
	// 送ったあとに、名前を変えて、部署を消し、人も移す
	if _, err := e.db.Write().ExecContext(ctx, `UPDATE department SET name = '第一営業部' WHERE id = ?`, sales); err != nil {
		t.Fatal(err)
	}
	other := testfixture.Department(t, e.db, "OTHER", "別の部", 0)
	if _, err := e.db.Write().ExecContext(ctx, `UPDATE employee SET department_id = ?`, other); err != nil {
		t.Fatal(err)
	}
	if _, err := e.db.Write().ExecContext(ctx, `UPDATE department SET deleted_at = ? WHERE id = ?`, timeutil.NowString(), sales); err != nil {
		t.Fatal(err)
	}
	m, err := e.svc.Open(ctx, e.b.UserID, res.ID)
	if err != nil {
		t.Fatal(err)
	}
	if m.RecipientCount != 2 {
		t.Errorf("送ったメールの宛先の人数が変わりました: %d", m.RecipientCount)
	}
	if len(m.Departments) != 1 || m.Departments[0].Name != "営業部" || m.Departments[0].Count != 2 || m.Departments[0].Found {
		t.Errorf("送った時点の部署の名前と人数が残っていません: %+v", m.Departments)
	}
}

// 宛先の上限は、1 人ずつ選んだ人と部署を展開した人を合わせ、重複を除いた実人数で判定する。
// 100 人ちょうどは送れ、101 人は送る前に断る（切り詰めて一部だけ送ることはしない）。
func TestMailRecipientLimitCountsRealPeople(t *testing.T) {
	e := newEnv(t)
	big := testfixture.Department(t, e.db, "BIG", "大部署", 0)
	ids := addUsers(t, e.db, "dept_big", big, 105)

	// 100 人ちょうど（送れる人全員ではないので、全員宛ての決まりにも当たらない）
	if _, err := sendToDepartments(t, e, e.a, ids[:100], nil); err != nil {
		t.Fatalf("100 人ちょうどを送れません: %v", err)
	}
	// 101 人は断る
	_, err := sendToDepartments(t, e, e.a, ids[:101], nil)
	var le *mail.LimitError
	if !asLimit(err, &le) || le.Count != 101 || le.Limit != 100 {
		t.Fatalf("101 人を断っていません: %v", err)
	}
	if !strings.Contains(le.Message, "101") {
		t.Errorf("断りに、いまの人数が出ていません: %s", le.Message)
	}
	// 部署を展開した結果の超過も断る（どの部署で何人になったのかを出す）
	_, err = sendToDepartments(t, e, e.a, []int64{e.b.UserID, e.c.UserID}, []mail.DraftDepartment{{ID: big}})
	if !asLimit(err, &le) || le.Count != 107 {
		t.Fatalf("部署を入れた超過を断っていません: %v", err)
	}
	for _, want := range []string{"部署を展開すると合計 107 人となり", "上限 100 人を超えます", "大部署の 105 人"} {
		if !strings.Contains(le.Message, want) {
			t.Errorf("断りに「%s」が出ていません: %s", want, le.Message)
		}
	}
	if !strings.Contains(le.Remedy, "全員宛て送信の権限") {
		t.Errorf("直し方の案内: %s", le.Remedy)
	}
}

// 同じ人を 1 人ずつの選びと部署の両方で選んでも、宛先は 1 人（実人数で数える）。
func TestMailRecipientCountRemovesDuplicates(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	sales := deptOf(t, e, "SALES")
	p, err := e.svc.PreviewRecipients(ctx, e.a.UserID, mail.PreviewInput{
		RecipientIDs: []int64{e.b.UserID}, Departments: []mail.DraftDepartment{{ID: sales}}}, false)
	if err != nil {
		t.Fatal(err)
	}
	if p.Count != 2 || p.IndividualCount != 1 {
		t.Fatalf("重複を除いた人数: %+v", p)
	}
	if len(p.Departments) != 1 || p.Departments[0].Count != 1 || p.Departments[0].Sendable != 2 {
		t.Fatalf("部署から新しく入る人数: %+v", p.Departments)
	}
	if p.Limit != 100 || !p.LimitApplies || p.OverLimit {
		t.Errorf("上限の返し方: %+v", p)
	}
	res, err := sendToDepartments(t, e, e.a, []int64{e.b.UserID}, []mail.DraftDepartment{{ID: sales}})
	if err != nil {
		t.Fatalf("送れません: %v", err)
	}
	if res.RecipientCount != 2 {
		t.Errorf("送った宛先の人数: %d", res.RecipientCount)
	}
	// 1 人ずつ選んだ人は、部署から入った印を付けない
	if n := e.count(t, `SELECT COUNT(*) FROM mail_recipient WHERE message_id = ? AND user_id = ? AND department_id IS NULL`,
		res.ID, e.b.UserID); n != 1 {
		t.Errorf("1 人ずつ選んだ人の印: %d", n)
	}
}

// 「送れる人全員」を手で選ぶ・部署で選ぶときは、これまでどおり全員宛て送信の権限が要る（上限とは別の決まり）。
func TestMailAllPeopleStillNeedsSendAll(t *testing.T) {
	e := newEnv(t)
	sales := deptOf(t, e, "SALES")
	extra := addUser(t, e.db, "dept_all", sales, true)
	_, err := sendToDepartments(t, e, e.a, []int64{e.b.UserID, e.c.UserID, extra}, nil)
	var le *mail.LimitError
	if !asLimit(err, &le) || !strings.Contains(le.Message, "全員宛て送信の権限") {
		t.Fatalf("送れる人全員を手で選べてしまいます: %v", err)
	}
	// 部署で選んでも同じ（営業部＝送れる人全員のとき）
	if _, err := sendToDepartments(t, e, e.a, nil, []mail.DraftDepartment{{ID: sales}}); !asLimit(err, &le) {
		t.Fatalf("部署で「送れる人全員」を選べてしまいます: %v", err)
	}
}

// asLimit は、上限・全員宛ての決まりの断りかどうかを見る。
func asLimit(err error, target **mail.LimitError) bool {
	return err != nil && errors.As(err, target)
}
