package server_test

import (
	"context"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"
	"testing"

	"gyomu/app/internal/modules"
	"gyomu/app/internal/schedule"
	"gyomu/app/internal/testfixture"
)

// 予定の代理と、参加者・お知らせ・非公開の予定の見え方を、HTTP から確かめる。
//   - 付ける・変える・取り消すのは持ち主だけ。代理の人は付け直せない。取り消し・期限切れ・無効にしたユーザーは次の要求から効かない
//   - 段階（見るだけ／作る・変える／作る・変える・消す）と、代理の人自身の予定の権限の小さい方だけができる
//   - 他人の非公開の予定は、参加者でない人・管理者・中身を任されていない代理には、一覧・詳しい画面・重なりの説明・お知らせで件名を見せない
//   - 参加者: 同じ人は 1 回・無効の人は新しく加えられない・本人の予定にも出る・変えたら 1 回の保存で 1 人に 1 件のお知らせ
//   - 同時の変更は版で見つけて 409。代理でも部屋の二重予約はできない

type sdHarness struct {
	*harness
	admin, a, b, c, p, v              *client
	aUser, bUser, cUser, pUser, vUser int64
	aEmp, bEmp, cEmp, pEmp, vEmp      int64
	dept, roomID                      int64
}

// newSDHarness は、佐藤（A: 持ち主）・鈴木（B: 代理）・田中（C: ほかの人）・高橋（P: 参加者）・山田（V: 閲覧専用）と会議室 A を用意する。
func newSDHarness(t *testing.T) *sdHarness {
	t.Helper()
	h := newHarness(t)
	h.setup()
	ctx := context.Background()
	for _, m := range []string{modules.Schedule, modules.Room} {
		if _, err := modules.Enable(ctx, h.db, m, true, nil); err != nil {
			t.Fatalf("モジュール %s を有効にできません: %v", m, err)
		}
	}
	d := &sdHarness{harness: h}
	d.dept = testfixture.Department(t, h.db, "D1", "営業部", 0)
	person := func(no, last, first, login, role string) (int64, int64) {
		emp := testfixture.Employee(t, h.db, no, last, first, d.dept)
		return emp, testfixture.User(t, h.db, login, last+" "+first, emp, role)
	}
	d.aEmp, d.aUser = person("E001", "佐藤", "花子", "sato", "employee")
	d.bEmp, d.bUser = person("E002", "鈴木", "一郎", "suzuki", "employee")
	d.cEmp, d.cUser = person("E003", "田中", "太郎", "tanaka", "employee")
	d.pEmp, d.pUser = person("E004", "高橋", "三郎", "takahashi", "employee")
	d.vEmp, d.vUser = person("E005", "山田", "次郎", "yamada", "viewer")
	d.admin = h.login("admin", adminPassword)
	d.a = h.login("sato", testfixture.TestPassword)
	d.b = h.login("suzuki", testfixture.TestPassword)
	d.c = h.login("tanaka", testfixture.TestPassword)
	d.p = h.login("takahashi", testfixture.TestPassword)
	d.v = h.login("yamada", testfixture.TestPassword)
	d.roomID = createdID(t, d.admin.do("POST", "/api/rooms", map[string]any{"name": "会議室A", "capacity": 6}), "部屋")
	return d
}

func (d *sdHarness) exec(t *testing.T, q string, args ...any) {
	t.Helper()
	if _, err := d.db.Write().ExecContext(context.Background(), q, args...); err != nil {
		t.Fatalf("準備に失敗しました（%s）: %v", q, err)
	}
}

func (d *sdHarness) count(t *testing.T, q string, args ...any) int {
	t.Helper()
	var n int
	if err := d.db.Read().QueryRowContext(context.Background(), q, args...).Scan(&n); err != nil {
		t.Fatalf("数えられません（%s）: %v", q, err)
	}
	return n
}

// notices は、その人に届いた予定のお知らせ（kind: schedule_event / schedule_delegation）の件名と本文を、古い順に返す。
func (d *sdHarness) notices(t *testing.T, userID int64, kind string) []string {
	t.Helper()
	rows, err := d.db.Read().QueryContext(context.Background(), `
        SELECT n.title || ' / ' || n.body FROM notification_recipient nr JOIN notification n ON n.id = nr.notification_id
        WHERE nr.user_id = ? AND n.kind = ? ORDER BY n.id`, userID, kind)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	return out
}

func last(list []string) string {
	if len(list) == 0 {
		return ""
	}
	return list[len(list)-1]
}

// sdEvent は 2026-09-14（月）の個人の予定の入力（extra で上書きする）。
func sdEvent(title, start, end string, extra map[string]any) map[string]any {
	b := map[string]any{"title": title, "start_date": "2026-09-14", "start_time": start, "end_date": "2026-09-14", "end_time": end,
		"scope": "personal"}
	for k, v := range extra {
		b[k] = v
	}
	return b
}

type sdPerson struct {
	ID             int64  `json:"id"`
	Name           string `json:"name"`
	LoginID        string `json:"login_id"`
	Inactive       bool   `json:"inactive"`
	InactiveReason string `json:"inactive_reason"`
}

type sdEventView struct {
	ID             int64      `json:"id"`
	Title          string     `json:"title"`
	Location       string     `json:"location"`
	Note           string     `json:"note"`
	Masked         bool       `json:"masked"`
	CanEdit        bool       `json:"can_edit"`
	CanDelete      bool       `json:"can_delete"`
	ViaDelegation  bool       `json:"via_delegation"`
	Version        int        `json:"version"`
	OwnerName      string     `json:"owner_name"`
	CreatedBy      string     `json:"created_by"`
	UpdatedBy      string     `json:"updated_by"`
	CreatedByProxy bool       `json:"created_by_proxy"`
	UpdatedByProxy bool       `json:"updated_by_proxy"`
	Attendees      []sdPerson `json:"attendees"`
}

func sdGet(t *testing.T, c *client, id int64) (int, sdEventView, string) {
	t.Helper()
	res := c.do("GET", fmt.Sprintf("/api/schedule/events/%d", id), nil)
	var e sdEventView
	if res.status == http.StatusOK {
		res.decode(t, &e)
	}
	return res.status, e, string(res.body)
}

func sdList(t *testing.T, c *client, query string) ([]sdEventView, string) {
	t.Helper()
	res := c.do("GET", "/api/schedule/events?"+query, nil)
	if res.status != http.StatusOK {
		t.Fatalf("予定の一覧（%s）: %d %s", query, res.status, res.errorMessage())
	}
	var body struct {
		Items []sdEventView `json:"items"`
	}
	res.decode(t, &body)
	return body.Items, string(res.body)
}

func hasEvent(list []sdEventView, id int64) bool {
	for _, e := range list {
		if e.ID == id {
			return true
		}
	}
	return false
}

type sdItem struct {
	ID             int64    `json:"id"`
	OwnerUserID    int64    `json:"owner_user_id"`
	DelegateUserID int64    `json:"delegate_user_id"`
	Level          string   `json:"level"`
	IncludePrivate bool     `json:"include_private"`
	ExpiresOn      string   `json:"expires_on"`
	Status         string   `json:"status"`
	StopReasons    []string `json:"stop_reasons"`
	EffectiveLevel string   `json:"effective_level"`
	Version        int      `json:"version"`
}

// sdGrant は、c の人（持ち主）の予定を delegate の人に任せる。
func sdGrant(c *client, delegate int64, level string, private bool, expires string) response {
	return c.do("POST", "/api/schedule/delegations", map[string]any{"delegate_user_id": delegate, "level": level,
		"include_private": private, "expires_on": expires})
}

func sdGrantedID(t *testing.T, res response) int64 {
	t.Helper()
	if res.status != http.StatusCreated {
		t.Fatalf("予定を任せられません: %d %s", res.status, res.errorMessage())
	}
	var body struct {
		Item sdItem `json:"item"`
	}
	res.decode(t, &body)
	return body.Item.ID
}

func sdMine(t *testing.T, c *client) (granted, received []sdItem) {
	t.Helper()
	res := c.do("GET", "/api/schedule/delegations", nil)
	if res.status != http.StatusOK {
		t.Fatalf("予定の代理の一覧: %d %s", res.status, res.errorMessage())
	}
	var body struct {
		Granted  []sdItem `json:"granted"`
		Received []sdItem `json:"received"`
	}
	res.decode(t, &body)
	return body.Granted, body.Received
}

type sdGrantView struct {
	OwnerEmployeeID int64  `json:"owner_employee_id"`
	Level           string `json:"level"`
	Create          bool   `json:"can_create"`
	Delete          bool   `json:"can_delete"`
}

func sdPeople(t *testing.T, c *client) (people []sdPerson, grants []sdGrantView) {
	t.Helper()
	res := c.do("GET", "/api/schedule/people", nil)
	if res.status != http.StatusOK {
		t.Fatalf("参加者に選べる人: %d %s", res.status, res.errorMessage())
	}
	var body struct {
		People      []sdPerson    `json:"people"`
		Delegations []sdGrantView `json:"delegations"`
	}
	res.decode(t, &body)
	return body.People, body.Delegations
}

func TestScheduleDelegateCreatesAndUpdatesOwnersEvent(t *testing.T) {
	d := newSDHarness(t)
	sdGrantedID(t, sdGrant(d.a, d.bUser, "edit", false, ""))
	// 鈴木さんの「誰の予定」に佐藤さんが出る（作る・変えるはできて、消すはできない）
	if _, g := sdPeople(t, d.b); len(g) != 1 || g[0].OwnerEmployeeID != d.aEmp || !g[0].Create || g[0].Delete || g[0].Level != "edit" {
		t.Fatalf("任されている代理: %+v", g)
	}

	id := createdID(t, d.b.do("POST", "/api/schedule/events", sdEvent("来客の対応", "10:00", "11:00",
		map[string]any{"owner_employee_id": d.aEmp})), "代理の予定")
	path := fmt.Sprintf("/api/schedule/events/%d", id)
	row := func() (createdBy, updatedBy, owner int64) {
		t.Helper()
		if err := d.db.Read().QueryRowContext(context.Background(), `SELECT created_by, updated_by, owner_employee_id FROM schedule_event WHERE id = ?`, id).
			Scan(&createdBy, &updatedBy, &owner); err != nil {
			t.Fatal(err)
		}
		return
	}
	if cb, ub, o := row(); cb != d.bUser || ub != d.bUser || o != d.aEmp {
		t.Fatalf("作った人・変えた人・持ち主: %d %d %d", cb, ub, o)
	}
	if r := d.b.do("PUT", path, sdEvent("来客の対応（変更）", "10:30", "11:30", map[string]any{"owner_employee_id": d.aEmp, "version": 1})); r.status != http.StatusOK {
		t.Fatalf("代理の変更: %d %s", r.status, r.errorMessage())
	}
	// 持ち主を送らない変更でも、持ち主は佐藤さんのまま（黙って代理の人の予定に移さない）
	if r := d.b.do("PUT", path, sdEvent("来客の対応（再変更）", "10:30", "11:30", map[string]any{"version": 2})); r.status != http.StatusOK {
		t.Fatalf("代理の 2 回目の変更: %d %s", r.status, r.errorMessage())
	}
	if cb, ub, o := row(); cb != d.bUser || ub != d.bUser || o != d.aEmp {
		t.Fatalf("変えた後の作った人・変えた人・持ち主: %d %d %d", cb, ub, o)
	}
	// 詳しい画面: 持ち主・作った人・最後に変えた人と「代理」の印
	if _, e, _ := sdGet(t, d.a, id); e.OwnerName != "佐藤 花子" || e.CreatedBy != "鈴木 一郎" || e.UpdatedBy != "鈴木 一郎" ||
		!e.CreatedByProxy || !e.UpdatedByProxy || !e.CanEdit || !e.CanDelete {
		t.Fatalf("持ち主から見た予定: %+v", e)
	}
	if _, e, _ := sdGet(t, d.b, id); !e.ViaDelegation || !e.CanEdit || e.CanDelete {
		t.Fatalf("代理から見た予定: %+v", e)
	}
	// 操作履歴: 実際に操作した人（鈴木さん）と持ち主（佐藤さん）
	rows, err := d.db.Read().QueryContext(context.Background(), `SELECT actor_user_id, summary, detail_json FROM audit_log
        WHERE target_type = 'schedule_event' AND target_id = ? ORDER BY id`, id)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for rows.Next() {
		var actor int64
		var summary, detail string
		if err := rows.Scan(&actor, &summary, &detail); err != nil {
			t.Fatal(err)
		}
		n++
		if actor != d.bUser || !strings.Contains(summary, "佐藤 花子さんの予定・代理") ||
			!strings.Contains(detail, fmt.Sprintf(`"owner_employee_id":%d`, d.aEmp)) || !strings.Contains(detail, `"via_delegation":true`) {
			t.Errorf("代理の操作履歴: %d %s %s", actor, summary, detail)
		}
	}
	_ = rows.Close()
	if n != 3 {
		t.Fatalf("代理の操作履歴の数: %d", n)
	}
	// 持ち主にお知らせ（入れた・変えた・変えた）。操作した鈴木さんには出さない
	own := d.notices(t, d.aUser, schedule.KindEvent)
	if len(own) != 3 || !strings.Contains(own[0], "鈴木 一郎さんが、あなたの予定を入れました") || !strings.Contains(own[2], "あなたの予定を変えました") {
		t.Fatalf("持ち主へのお知らせ: %v", own)
	}
	if got := d.notices(t, d.bUser, schedule.KindEvent); len(got) != 0 {
		t.Fatalf("操作した代理にお知らせが届きました: %v", got)
	}
	// 任されていない人の予定は入れられない
	if r := d.b.do("POST", "/api/schedule/events", sdEvent("勝手に入れる", "13:00", "14:00", map[string]any{"owner_employee_id": d.cEmp})); r.status != http.StatusForbidden || errorCode(t, r) != "not_delegated" {
		t.Fatalf("任されていない人の予定: %d %s", r.status, r.errorMessage())
	}
}

func TestScheduleDelegateCannotRedelegateOwnersCalendar(t *testing.T) {
	d := newSDHarness(t)
	id := sdGrantedID(t, sdGrant(d.a, d.bUser, "edit_delete", true, ""))
	path := fmt.Sprintf("/api/schedule/delegations/%d", id)
	// 持ち主にほかの人（佐藤さん）を指定しても付けられない
	if r := d.b.do("POST", "/api/schedule/delegations", map[string]any{"owner_user_id": d.aUser, "delegate_user_id": d.cUser, "level": "edit"}); r.status != http.StatusForbidden {
		t.Fatalf("任された予定の付け直し: %d %s", r.status, r.errorMessage())
	}
	// 任された代理を変える（代理の人を替える）・取り消すこともできない
	for _, body := range []map[string]any{
		{"delegate_user_id": d.cUser, "level": "edit_delete", "include_private": true, "version": 1},
		{"level": "view", "version": 1},
		{"owner_user_id": d.aUser, "level": "edit_delete", "version": 1},
	} {
		if r := d.b.do("PUT", path, body); r.status != http.StatusForbidden {
			t.Fatalf("代理の人が代理を変えられました: %d %v", r.status, body)
		}
	}
	if r := d.b.do("DELETE", path, nil); r.status != http.StatusForbidden {
		t.Fatalf("代理の人が取り消せました: %d", r.status)
	}
	// 自分（鈴木さん）の予定を田中さんに任せるのはできる。佐藤さんの予定を任せたことにはならない
	sdGrantedID(t, sdGrant(d.b, d.cUser, "edit_delete", true, ""))
	if n := d.count(t, `SELECT COUNT(*) FROM schedule_delegation WHERE owner_user_id = ? AND delegate_user_id = ?`, d.aUser, d.cUser); n != 0 {
		t.Fatalf("佐藤さんの予定が田中さんに任されています: %d", n)
	}
	if r := d.c.do("POST", "/api/schedule/events", sdEvent("又貸し", "10:00", "11:00", map[string]any{"owner_employee_id": d.aEmp})); r.status != http.StatusForbidden {
		t.Fatalf("又貸しで予定を入れられました: %d %s", r.status, r.errorMessage())
	}
	// 関わりの無い人には「見つからない」。佐藤さんの代理は元のまま
	if r := d.c.do("PUT", path, map[string]any{"level": "view", "version": 1}); r.status != http.StatusNotFound {
		t.Fatalf("関わりの無い人の変更: %d", r.status)
	}
	granted, _ := sdMine(t, d.a)
	if len(granted) != 1 || granted[0].DelegateUserID != d.bUser || granted[0].Level != "edit_delete" || granted[0].Version != 1 {
		t.Fatalf("佐藤さんの代理が変わりました: %+v", granted)
	}
}

func TestScheduleDelegationRevokeAppliesToTheNextRequest(t *testing.T) {
	d := newSDHarness(t)
	id := sdGrantedID(t, sdGrant(d.a, d.bUser, "edit_delete", false, ""))
	eid := createdID(t, d.b.do("POST", "/api/schedule/events", sdEvent("代理で入れた予定", "10:00", "11:00",
		map[string]any{"owner_employee_id": d.aEmp})), "代理の予定")
	if r := d.a.do("DELETE", fmt.Sprintf("/api/schedule/delegations/%d", id), nil); r.status != http.StatusOK {
		t.Fatalf("取り消し: %d %s", r.status, r.errorMessage())
	}
	// ログインしたままの鈴木さんの、次の要求から効かない（自分で入れた予定でも）
	path := fmt.Sprintf("/api/schedule/events/%d", eid)
	if r := d.b.do("PUT", path, sdEvent("取り消した後の変更", "10:00", "11:00", map[string]any{"version": 1})); r.status != http.StatusForbidden {
		t.Fatalf("取り消した後の変更: %d %s", r.status, r.errorMessage())
	}
	if r := d.b.do("DELETE", path, nil); r.status != http.StatusForbidden {
		t.Fatalf("取り消した後の取り消し: %d %s", r.status, r.errorMessage())
	}
	if r := d.b.do("POST", "/api/schedule/events", sdEvent("取り消した後の登録", "13:00", "14:00", map[string]any{"owner_employee_id": d.aEmp})); r.status != http.StatusForbidden {
		t.Fatalf("取り消した後の登録: %d %s", r.status, r.errorMessage())
	}
	if _, g := sdPeople(t, d.b); len(g) != 0 {
		t.Fatalf("取り消した代理が残っています: %+v", g)
	}
	if n := d.count(t, `SELECT COUNT(*) FROM schedule_delegation`); n != 0 {
		t.Fatalf("代理の行が残っています: %d", n)
	}
	if n := d.count(t, `SELECT COUNT(*) FROM audit_log WHERE target_type = 'schedule_delegation' AND summary LIKE '予定の代理を取り消しました%'`); n != 1 {
		t.Fatalf("取り消しの操作履歴: %d", n)
	}
	if got := last(d.notices(t, d.bUser, schedule.KindDelegation)); !strings.Contains(got, "佐藤 花子さんから任されていた予定の代理が取り消されました") {
		t.Fatalf("代理の人へのお知らせ: %s", got)
	}
}

func TestScheduleDelegationExpires(t *testing.T) {
	d := newSDHarness(t)
	if r := sdGrant(d.a, d.bUser, "edit", false, todayPlus(-1)); r.status != http.StatusUnprocessableEntity {
		t.Fatalf("きのうまでの期限: %d", r.status)
	}
	id := sdGrantedID(t, sdGrant(d.a, d.bUser, "edit", false, todayPlus(0)))
	if granted, _ := sdMine(t, d.a); len(granted) != 1 || granted[0].ExpiresOn != todayPlus(0) || granted[0].Status != schedule.DelegationActive {
		t.Fatalf("きょうまでの代理: %+v", granted)
	}
	createdID(t, d.b.do("POST", "/api/schedule/events", sdEvent("期限の中", "10:00", "11:00", map[string]any{"owner_employee_id": d.aEmp})), "期限の中の代理")
	// 期限の時刻を過ぎたら効かない（時刻を前にずらして確かめる）
	d.exec(t, `UPDATE schedule_delegation SET expires_at = '2020-01-01T00:00:00Z' WHERE id = ?`, id)
	if r := d.b.do("POST", "/api/schedule/events", sdEvent("期限切れ", "13:00", "14:00", map[string]any{"owner_employee_id": d.aEmp})); r.status != http.StatusForbidden {
		t.Fatalf("期限切れの代理で入れられました: %d %s", r.status, r.errorMessage())
	}
	granted, _ := sdMine(t, d.a)
	_, received := sdMine(t, d.b)
	if granted[0].Status != schedule.DelegationExpired || received[0].Status != schedule.DelegationExpired || received[0].EffectiveLevel != "" {
		t.Fatalf("期限切れの表示: %+v / %+v", granted[0], received[0])
	}
}

func TestScheduleDelegationStopsWhileUserDisabled(t *testing.T) {
	d := newSDHarness(t)
	sdGrantedID(t, sdGrant(d.a, d.bUser, "edit", false, ""))
	// 持ち主を無効にすると効かない（行は残り「止まっている」と出る）
	d.exec(t, `UPDATE app_user SET is_active = 0 WHERE id = ?`, d.aUser)
	if r := d.b.do("POST", "/api/schedule/events", sdEvent("無効の人の予定", "10:00", "11:00", map[string]any{"owner_employee_id": d.aEmp})); r.status != http.StatusForbidden {
		t.Fatalf("無効の持ち主の予定を入れられました: %d %s", r.status, r.errorMessage())
	}
	if _, received := sdMine(t, d.b); len(received) != 1 || received[0].Status != schedule.DelegationStopped ||
		!strings.Contains(strings.Join(received[0].StopReasons, ","), "任せた人のユーザーが無効") {
		t.Fatalf("止まっている代理の表示: %+v", received)
	}
	// 有効に戻すと、また効く
	d.exec(t, `UPDATE app_user SET is_active = 1 WHERE id = ?`, d.aUser)
	createdID(t, d.b.do("POST", "/api/schedule/events", sdEvent("戻った後", "10:00", "11:00", map[string]any{"owner_employee_id": d.aEmp})), "有効に戻した後の代理")
	// 代理の人を無効にしても止まる（ログインできず、持ち主の一覧に「止まっている」）
	d.exec(t, `UPDATE app_user SET is_active = 0 WHERE id = ?`, d.bUser)
	if granted, _ := sdMine(t, d.a); len(granted) != 1 || granted[0].Status != schedule.DelegationStopped ||
		!strings.Contains(strings.Join(granted[0].StopReasons, ","), "代理の人のユーザーが無効") {
		t.Fatalf("代理の人が無効のときの表示: %+v", granted)
	}
	g, err := schedule.NewService(d.db).Grants(context.Background(), d.bUser, schedule.Ability{Read: true, Create: true})
	if err != nil || len(g) != 0 {
		t.Fatalf("無効の代理の人に代理が効いています: %v %+v", err, g)
	}
	if r := d.b.do("GET", "/api/schedule/people", nil); r.status != http.StatusUnauthorized && r.status != http.StatusForbidden {
		t.Fatalf("無効のユーザーが使えています: %d", r.status)
	}
	if n := d.count(t, `SELECT COUNT(*) FROM schedule_delegation`); n != 1 {
		t.Fatalf("無効にしただけで代理の行が消えました: %d", n)
	}
}

func TestScheduleDelegationRowsGoWhenUserIsDeleted(t *testing.T) {
	d := newSDHarness(t)
	sdGrantedID(t, sdGrant(d.a, d.bUser, "edit", false, "")) // 佐藤 → 鈴木
	sdGrantedID(t, sdGrant(d.c, d.aUser, "view", false, "")) // 田中 → 佐藤
	sdGrantedID(t, sdGrant(d.b, d.cUser, "view", false, "")) // 鈴木 → 田中（佐藤さんに関係ない）
	if r := d.admin.do("DELETE", fmt.Sprintf("/api/users/%d", d.aUser), nil); r.status != http.StatusOK {
		t.Fatalf("ユーザーの削除: %d %s", r.status, r.errorMessage())
	}
	if n := d.count(t, `SELECT COUNT(*) FROM schedule_delegation WHERE owner_user_id = ? OR delegate_user_id = ?`, d.aUser, d.aUser); n != 0 {
		t.Fatalf("削除した人の代理が残っています: %d", n)
	}
	if n := d.count(t, `SELECT COUNT(*) FROM schedule_delegation`); n != 1 {
		t.Fatalf("関係のない代理まで消えました: %d", n)
	}
	if n := d.count(t, `SELECT COUNT(*) FROM audit_log WHERE target_type = 'schedule_delegation' AND summary LIKE 'ユーザーの削除にともない%'`); n != 2 {
		t.Fatalf("削除にともなう操作履歴: %d", n)
	}
	if got := last(d.notices(t, d.bUser, schedule.KindDelegation)); !strings.Contains(got, "佐藤 花子さんのユーザーが削除された") {
		t.Fatalf("残った人へのお知らせ: %s", got)
	}
	// 代理の人を削除したときも消える
	if r := d.admin.do("DELETE", fmt.Sprintf("/api/users/%d", d.cUser), nil); r.status != http.StatusOK {
		t.Fatalf("代理の人の削除: %d %s", r.status, r.errorMessage())
	}
	if n := d.count(t, `SELECT COUNT(*) FROM schedule_delegation`); n != 0 {
		t.Fatalf("代理の人を削除しても残っています: %d", n)
	}
}

func TestScheduleDelegationLevels(t *testing.T) {
	d := newSDHarness(t)
	id := sdGrantedID(t, sdGrant(d.a, d.bUser, "view", false, ""))
	eid := createdID(t, d.a.do("POST", "/api/schedule/events", sdEvent("朝会", "09:00", "09:30", nil)), "予定")
	path := fmt.Sprintf("/api/schedule/events/%d", eid)
	change := func(level string, version int) {
		t.Helper()
		if r := d.a.do("PUT", fmt.Sprintf("/api/schedule/delegations/%d", id), map[string]any{"level": level, "version": version}); r.status != http.StatusOK {
			t.Fatalf("段階を %s に変えられません: %d %s", level, r.status, r.errorMessage())
		}
	}
	// 見るだけ: 変えられない・入れられない
	if _, e, _ := sdGet(t, d.b, eid); e.CanEdit || e.CanDelete {
		t.Fatalf("見るだけの代理が変えられる扱い: %+v", e)
	}
	if r := d.b.do("PUT", path, sdEvent("朝会（変更）", "09:00", "09:30", map[string]any{"version": 1})); r.status != http.StatusForbidden || errorCode(t, r) != "not_editable" {
		t.Fatalf("見るだけの代理の変更: %d %s", r.status, r.errorMessage())
	}
	if r := d.b.do("POST", "/api/schedule/events", sdEvent("見るだけの登録", "13:00", "14:00", map[string]any{"owner_employee_id": d.aEmp})); r.status != http.StatusForbidden {
		t.Fatalf("見るだけの代理の登録: %d %s", r.status, r.errorMessage())
	}
	// 作る・変える: 変えられるが、取り消せない
	change("edit", 1)
	if r := d.b.do("PUT", path, sdEvent("朝会（変更）", "09:00", "09:30", map[string]any{"version": 1})); r.status != http.StatusOK {
		t.Fatalf("作る・変えるの代理の変更: %d %s", r.status, r.errorMessage())
	}
	if r := d.b.do("DELETE", path, nil); r.status != http.StatusForbidden || errorCode(t, r) != "not_editable" {
		t.Fatalf("作る・変えるの代理の取り消し: %d %s", r.status, r.errorMessage())
	}
	// 作る・変える・消す: 取り消せる
	change("edit_delete", 2)
	if r := d.b.do("DELETE", path, nil); r.status != http.StatusOK {
		t.Fatalf("作る・変える・消すの代理の取り消し: %d %s", r.status, r.errorMessage())
	}
	// 予定を登録する権限の無い人（閲覧専用）は、「作る・変える・消す」で任されても見るだけ
	sdGrantedID(t, sdGrant(d.a, d.vUser, "edit_delete", false, ""))
	eid2 := createdID(t, d.a.do("POST", "/api/schedule/events", sdEvent("昼会", "12:00", "12:30", nil)), "予定")
	if r := d.v.do("PUT", fmt.Sprintf("/api/schedule/events/%d", eid2), sdEvent("昼会（変更）", "12:00", "12:30", map[string]any{"version": 1})); r.status != http.StatusForbidden {
		t.Fatalf("予定を登録する権限の無い代理の変更: %d %s", r.status, r.errorMessage())
	}
	if _, g := sdPeople(t, d.v); len(g) != 1 || g[0].Level != "view" || g[0].Create || g[0].Delete {
		t.Fatalf("予定を登録する権限の無い代理の段階: %+v", g)
	}
	if _, e, _ := sdGet(t, d.v, eid2); e.CanEdit || e.CanDelete {
		t.Fatalf("予定を登録する権限の無い代理が変えられる扱い: %+v", e)
	}
	granted, _ := sdMine(t, d.a)
	for _, g := range granted {
		if g.DelegateUserID == d.vUser && (g.Level != "edit_delete" || g.EffectiveLevel != "view") {
			t.Fatalf("閲覧専用の人の代理の表示: %+v", g)
		}
	}
}

func TestSchedulePrivateEventStaysHiddenFromOthers(t *testing.T) {
	d := newSDHarness(t)
	const secret, place, memo = "健康診断の再検査", "〇〇クリニック", "胃カメラ"
	delegID := sdGrantedID(t, sdGrant(d.a, d.bUser, "edit_delete", false, "")) // 非公開の中身は任せない
	eid := createdID(t, d.a.do("POST", "/api/schedule/events", sdEvent(secret, "10:00", "11:00", map[string]any{
		"is_private": true, "location": place, "note": memo, "room_id": d.roomID, "attendees": []int64{d.pEmp}})), "非公開の予定")
	path := fmt.Sprintf("/api/schedule/events/%d", eid)
	leaks := func(s string) bool {
		return strings.Contains(s, secret) || strings.Contains(s, place) || strings.Contains(s, memo)
	}
	for _, v := range []struct {
		name string
		c    *client
	}{{"参加者でない人", d.c}, {"管理者", d.admin}, {"非公開の中身を任されていない代理", d.b}} {
		// 一覧
		list, raw := sdList(t, v.c, "from=2026-09-14&to=2026-09-20&all=1")
		if leaks(raw) || !hasEvent(list, eid) {
			t.Fatalf("%s の一覧: %s", v.name, raw)
		}
		for _, e := range list {
			if e.ID == eid && (!e.Masked || e.Title != "予定あり" || e.CanEdit || e.CanDelete || len(e.Attendees) != 0) {
				t.Fatalf("%s の一覧の非公開の予定: %+v", v.name, e)
			}
		}
		// 詳しい画面
		if st, e, raw := sdGet(t, v.c, eid); st != http.StatusOK || !e.Masked || leaks(raw) {
			t.Fatalf("%s の詳しい画面: %d %s", v.name, st, raw)
		}
		// 変える・取り消すことはできない（管理者も）
		if r := v.c.do("PUT", path, sdEvent("書き換え", "10:00", "11:00", map[string]any{"version": 1})); r.status != http.StatusForbidden {
			t.Fatalf("%s が変えられました: %d %s", v.name, r.status, r.errorMessage())
		}
		if r := v.c.do("DELETE", path, nil); r.status != http.StatusForbidden {
			t.Fatalf("%s が取り消せました: %d %s", v.name, r.status, r.errorMessage())
		}
	}
	// 部屋の重なりの説明にも件名を出さない（参加者でない人・管理者・代理）
	for _, v := range []struct {
		name string
		c    *client
		body map[string]any
	}{
		{"参加者でない人", d.c, sdEvent("打合せ", "10:30", "11:30", map[string]any{"room_id": d.roomID})},
		{"管理者", d.admin, sdEvent("打合せ", "10:30", "11:30", map[string]any{"room_id": d.roomID})},
		{"代理", d.b, sdEvent("代理の打合せ", "10:30", "11:30", map[string]any{"room_id": d.roomID, "owner_employee_id": d.aEmp})},
	} {
		r := v.c.do("POST", "/api/schedule/events", v.body)
		if r.status != http.StatusConflict || errorCode(t, r) != "room_conflict" || leaks(r.errorMessage()) || !strings.Contains(r.errorMessage(), "予定あり") {
			t.Fatalf("%s への重なりの説明: %d %s", v.name, r.status, r.errorMessage())
		}
	}
	// 参加者の予定の重なりのお知らせにも件名を出さない
	res := d.c.do("POST", "/api/schedule/events", sdEvent("面談", "10:15", "10:45", map[string]any{"attendees": []int64{d.aEmp}}))
	var saved struct {
		Warnings []string `json:"warnings"`
	}
	res.decode(t, &saved)
	if w := strings.Join(saved.Warnings, " "); res.status != http.StatusCreated || leaks(w) || !strings.Contains(w, "佐藤 花子") || !strings.Contains(w, "予定あり") {
		t.Fatalf("重なりのお知らせ: %d %v", res.status, saved.Warnings)
	}
	// 持ち主が変えても、お知らせ・操作履歴に件名・場所を書かない（高橋さんを外し、田中さんを加える）
	if r := d.a.do("PUT", path, sdEvent(secret+"（午後）", "14:00", "15:00", map[string]any{"is_private": true, "location": place, "note": memo,
		"room_id": d.roomID, "attendees": []int64{d.cEmp}, "version": 1})); r.status != http.StatusOK {
		t.Fatalf("持ち主の変更: %d %s", r.status, r.errorMessage())
	}
	like := "%" + secret + "%"
	if n := d.count(t, `SELECT COUNT(*) FROM notification WHERE title LIKE ? OR body LIKE ? OR body LIKE ?`, like, like, "%"+place+"%"); n != 0 {
		t.Fatalf("お知らせに非公開の予定の中身が %d 件入っています", n)
	}
	if n := d.count(t, `SELECT COUNT(*) FROM audit_log WHERE summary LIKE ? OR detail_json LIKE ?`, like, like); n != 0 {
		t.Fatalf("操作履歴に非公開の予定の件名が %d 件入っています", n)
	}
	// 外された人・加えられた人には、日時だけのお知らせが届く
	if got := d.notices(t, d.pUser, schedule.KindEvent); len(got) != 2 || !strings.Contains(got[0], "加えられました：非公開の予定") ||
		!strings.Contains(got[1], "外されました：非公開の予定") {
		t.Fatalf("外された人へのお知らせ: %v", got)
	}
	if got := d.notices(t, d.cUser, schedule.KindEvent); len(got) != 1 || !strings.Contains(got[0], "加えられました：非公開の予定（9/14(月) 14:00〜15:00）") {
		t.Fatalf("加えられた人へのお知らせ: %v", got)
	}
	// 非公開の中身も任せると、代理にも見えて変えられる
	if r := d.a.do("PUT", fmt.Sprintf("/api/schedule/delegations/%d", delegID), map[string]any{"level": "edit_delete", "include_private": true, "version": 1}); r.status != http.StatusOK {
		t.Fatalf("非公開の中身も任せる: %d %s", r.status, r.errorMessage())
	}
	if _, e, _ := sdGet(t, d.b, eid); e.Masked || e.Title != secret+"（午後）" || !e.CanEdit || !e.CanDelete {
		t.Fatalf("非公開の中身を任された代理から見た予定: %+v", e)
	}
}

func TestScheduleParticipants(t *testing.T) {
	d := newSDHarness(t)
	// ログインのアカウントが無効の人・退職した人・アカウントの無い人
	xEmp := testfixture.Employee(t, d.db, "E010", "無効", "花子", d.dept)
	xUser := testfixture.User(t, d.db, "mukou", "無効 花子", xEmp, "employee")
	d.exec(t, `UPDATE app_user SET is_active = 0 WHERE id = ?`, xUser)
	yEmp := testfixture.Employee(t, d.db, "E011", "退職", "一郎", d.dept)
	d.exec(t, `UPDATE employee SET status = 'retired' WHERE id = ?`, yEmp)
	zEmp := testfixture.Employee(t, d.db, "E012", "現場", "四郎", d.dept)

	// 参加者に選べる人: ログイン ID と、選べるか（退職した人は出さない）
	people, _ := sdPeople(t, d.a)
	byID := map[int64]sdPerson{}
	for _, p := range people {
		byID[p.ID] = p
	}
	if p := byID[d.bEmp]; p.LoginID != "suzuki" || p.Inactive {
		t.Errorf("選べる人: %+v", p)
	}
	if p := byID[xEmp]; !p.Inactive || p.InactiveReason == "" {
		t.Errorf("アカウントが無効の人: %+v", p)
	}
	if _, ok := byID[yEmp]; ok {
		t.Errorf("退職した人が選べる人に出ています")
	}
	if p, ok := byID[zEmp]; !ok || p.Inactive || p.LoginID != "" {
		t.Errorf("アカウントの無い人: %+v", p)
	}

	// 複数の参加者（同じ人は 1 回）
	eid := createdID(t, d.a.do("POST", "/api/schedule/events", sdEvent("営業会議", "10:00", "11:00",
		map[string]any{"attendees": []int64{d.bEmp, d.cEmp, d.bEmp, zEmp}})), "予定")
	path := fmt.Sprintf("/api/schedule/events/%d", eid)
	if n := d.count(t, `SELECT COUNT(*) FROM schedule_attendee WHERE event_id = ?`, eid); n != 3 {
		t.Fatalf("参加者の数: %d", n)
	}
	// 無効の人・退職した人・いない人は、新しく加えられない
	for _, bad := range []int64{xEmp, yEmp, 99999} {
		r := d.a.do("PUT", path, sdEvent("営業会議", "10:00", "11:00", map[string]any{"attendees": []int64{d.bEmp, bad}, "version": 1}))
		if r.status != http.StatusUnprocessableEntity || errorFields(t, r)["attendees"] == "" {
			t.Fatalf("加えられない人（%d）: %d %s", bad, r.status, r.errorMessage())
		}
	}
	if r := d.a.do("POST", "/api/schedule/events", sdEvent("面談", "13:00", "14:00", map[string]any{"attendees": []int64{xEmp}})); r.status != http.StatusUnprocessableEntity ||
		!strings.Contains(errorFields(t, r)["attendees"], "無効 花子") {
		t.Fatalf("アカウントが無効の人を加える: %d %v", r.status, errorFields(t, r))
	}
	// 参加者は、自分の予定（わたしの予定）でも見られる
	for name, c := range map[string]*client{"鈴木さん": d.b, "田中さん": d.c} {
		if list, _ := sdList(t, c, "from=2026-09-14&to=2026-09-20"); !hasEvent(list, eid) {
			t.Errorf("%s のわたしの予定に出ません", name)
		}
	}
	// 前から入っている人が無効になっても、残して「無効」と出す
	d.exec(t, `UPDATE app_user SET is_active = 0 WHERE id = ?`, d.cUser)
	if r := d.a.do("PUT", path, sdEvent("営業会議（場所の変更）", "10:00", "11:00", map[string]any{"attendees": []int64{d.bEmp, d.cEmp, zEmp}, "version": 1})); r.status != http.StatusOK {
		t.Fatalf("無効になった参加者を残す変更: %d %s", r.status, r.errorMessage())
	}
	_, e, _ := sdGet(t, d.a, eid)
	flagged := false
	for _, a := range e.Attendees {
		if a.ID == d.cEmp {
			flagged = a.Inactive && a.InactiveReason != ""
		}
	}
	if len(e.Attendees) != 3 || !flagged {
		t.Fatalf("無効になった参加者の表示: %+v", e.Attendees)
	}
}

func TestScheduleChangeNotifications(t *testing.T) {
	d := newSDHarness(t)
	count := func(user int64) int { return len(d.notices(t, user, schedule.KindEvent)) }
	eid := createdID(t, d.a.do("POST", "/api/schedule/events", sdEvent("定例会", "10:00", "11:00",
		map[string]any{"attendees": []int64{d.bEmp, d.cEmp}})), "予定")
	path := fmt.Sprintf("/api/schedule/events/%d", eid)
	// 入れた: 参加者に 1 件ずつ（入れた本人には出さない）
	if count(d.bUser) != 1 || count(d.cUser) != 1 || count(d.aUser) != 0 {
		t.Fatalf("入れたときのお知らせ: 鈴木 %d・田中 %d・佐藤 %d", count(d.bUser), count(d.cUser), count(d.aUser))
	}
	if got := last(d.notices(t, d.bUser, schedule.KindEvent)); !strings.Contains(got, "予定の参加者に加えられました：「定例会」（9/14(月) 10:00〜11:00）") {
		t.Fatalf("加えられたお知らせ: %s", got)
	}
	// 変えた（件名・日時・参加者）: 残る人は「変わりました」、外された人・加えられた人にも、1 回の保存で 1 件ずつ
	if r := d.a.do("PUT", path, sdEvent("定例会（時間の変更）", "13:00", "14:00", map[string]any{"attendees": []int64{d.bEmp, d.pEmp}, "version": 1})); r.status != http.StatusOK {
		t.Fatalf("変更: %d %s", r.status, r.errorMessage())
	}
	if count(d.bUser) != 2 || count(d.cUser) != 2 || count(d.pUser) != 1 || count(d.aUser) != 0 {
		t.Fatalf("変えたときのお知らせ: 鈴木 %d・田中 %d・高橋 %d・佐藤 %d", count(d.bUser), count(d.cUser), count(d.pUser), count(d.aUser))
	}
	if got := last(d.notices(t, d.bUser, schedule.KindEvent)); !strings.Contains(got, "予定が変わりました") || !strings.Contains(got, "件名・日時・参加者") {
		t.Fatalf("残る人へのお知らせ: %s", got)
	}
	if got := last(d.notices(t, d.cUser, schedule.KindEvent)); !strings.Contains(got, "予定の参加者から外されました") {
		t.Fatalf("外された人へのお知らせ: %s", got)
	}
	if got := last(d.notices(t, d.pUser, schedule.KindEvent)); !strings.Contains(got, "予定の参加者に加えられました") {
		t.Fatalf("加えられた人へのお知らせ: %s", got)
	}
	// メモだけを変えたときは、参加者に知らせない
	if r := d.a.do("PUT", path, sdEvent("定例会（時間の変更）", "13:00", "14:00", map[string]any{"attendees": []int64{d.bEmp, d.pEmp}, "note": "資料を持参", "version": 2})); r.status != http.StatusOK {
		t.Fatalf("メモだけの変更: %d %s", r.status, r.errorMessage())
	}
	if count(d.bUser) != 2 || count(d.pUser) != 1 {
		t.Fatalf("メモだけの変更でお知らせが届きました: 鈴木 %d・高橋 %d", count(d.bUser), count(d.pUser))
	}
	// 代理が変えたときは、持ち主にも知らせる（操作した代理の本人には出さない）
	sdGrantedID(t, sdGrant(d.a, d.bUser, "edit_delete", false, ""))
	if r := d.b.do("PUT", path, sdEvent("定例会（場所の変更）", "13:00", "14:00", map[string]any{"attendees": []int64{d.bEmp, d.pEmp},
		"location": "第二会議室", "version": 3})); r.status != http.StatusOK {
		t.Fatalf("代理の変更: %d %s", r.status, r.errorMessage())
	}
	if count(d.aUser) != 1 || count(d.bUser) != 2 || count(d.pUser) != 2 {
		t.Fatalf("代理が変えたときのお知らせ: 佐藤 %d・鈴木 %d・高橋 %d", count(d.aUser), count(d.bUser), count(d.pUser))
	}
	if got := last(d.notices(t, d.aUser, schedule.KindEvent)); !strings.Contains(got, "鈴木 一郎さんが、あなたの予定を変えました") || !strings.Contains(got, "（代理）") {
		t.Fatalf("持ち主へのお知らせ: %s", got)
	}
	// 取り消した: 参加者と持ち主に 1 件ずつ（取り消した本人には出さない）
	if r := d.b.do("DELETE", path, nil); r.status != http.StatusOK {
		t.Fatalf("代理の取り消し: %d %s", r.status, r.errorMessage())
	}
	if count(d.pUser) != 3 || count(d.aUser) != 2 || count(d.bUser) != 2 {
		t.Fatalf("取り消したときのお知らせ: 高橋 %d・佐藤 %d・鈴木 %d", count(d.pUser), count(d.aUser), count(d.bUser))
	}
	if got := last(d.notices(t, d.pUser, schedule.KindEvent)); !strings.Contains(got, "予定が取り消されました：「定例会（場所の変更）」") {
		t.Fatalf("取り消しのお知らせ: %s", got)
	}
	// どのお知らせも、同じ人に 2 回は届いていない（1 回の保存で 1 件）
	if n := d.count(t, `SELECT COUNT(*) FROM (SELECT nr.user_id FROM notification_recipient nr JOIN notification n ON n.id = nr.notification_id
        WHERE n.kind = ? GROUP BY nr.notification_id, nr.user_id HAVING COUNT(*) > 1)`, schedule.KindEvent); n != 0 {
		t.Fatalf("同じお知らせが同じ人に 2 回届いています: %d", n)
	}
}

func TestScheduleConcurrentEditsConflict(t *testing.T) {
	d := newSDHarness(t)
	sdGrantedID(t, sdGrant(d.a, d.bUser, "edit", false, ""))
	eid := createdID(t, d.a.do("POST", "/api/schedule/events", sdEvent("打合せ", "10:00", "11:00", nil)), "予定")
	path := fmt.Sprintf("/api/schedule/events/%d", eid)
	statuses := make([]int, 2)
	var wg sync.WaitGroup
	for i, c := range []*client{d.a, d.b} {
		wg.Add(1)
		go func(i int, c *client) {
			defer wg.Done()
			statuses[i] = c.do("PUT", path, sdEvent(fmt.Sprintf("打合せ（変更 %d）", i), "10:00", "11:00", map[string]any{"version": 1})).status
		}(i, c)
	}
	wg.Wait()
	sort.Ints(statuses)
	if statuses[0] != http.StatusOK || statuses[1] != http.StatusConflict {
		t.Fatalf("同じ版での同時の変更: %v", statuses)
	}
	// 黙って上書きしない（版は 1 回だけ上がる）
	if n := d.count(t, `SELECT version FROM schedule_event WHERE id = ?`, eid); n != 2 {
		t.Fatalf("版: %d", n)
	}
	// 古い版で送り直しても 409
	if r := d.b.do("PUT", path, sdEvent("打合せ（古い版）", "10:00", "11:00", map[string]any{"version": 1})); r.status != http.StatusConflict || errorCode(t, r) != "conflict" {
		t.Fatalf("古い版の変更: %d %s", r.status, errorCode(t, r))
	}
}

func TestScheduleDelegateRoomDoubleBookingRejected(t *testing.T) {
	d := newSDHarness(t)
	sdGrantedID(t, sdGrant(d.a, d.bUser, "edit", false, ""))
	createdID(t, d.c.do("POST", "/api/schedule/events", sdEvent("来客", "10:00", "11:00", map[string]any{"room_id": d.roomID})), "部屋の予約")
	r := d.b.do("POST", "/api/schedule/events", sdEvent("代理の会議", "10:30", "11:30", map[string]any{"room_id": d.roomID, "owner_employee_id": d.aEmp}))
	if r.status != http.StatusConflict || errorCode(t, r) != "room_conflict" || !strings.Contains(r.errorMessage(), "来客") {
		t.Fatalf("代理の重なる予約: %d %s", r.status, r.errorMessage())
	}
	createdID(t, d.b.do("POST", "/api/schedule/events", sdEvent("代理の会議", "11:00", "12:00",
		map[string]any{"room_id": d.roomID, "owner_employee_id": d.aEmp})), "代理の続けての予約")
}

func TestScheduleDelegationAdminListAndRevoke(t *testing.T) {
	d := newSDHarness(t)
	id := sdGrantedID(t, sdGrant(d.a, d.bUser, "edit", true, ""))
	// 全員の一覧は、全員の代理を管理する人（管理者）だけ
	if r := d.c.do("GET", "/api/schedule/delegations/all", nil); r.status != http.StatusForbidden {
		t.Fatalf("一般の人の全員の一覧: %d", r.status)
	}
	res := d.admin.do("GET", "/api/schedule/delegations/all", nil)
	var all struct {
		Items []sdItem `json:"items"`
	}
	res.decode(t, &all)
	if res.status != http.StatusOK || len(all.Items) != 1 || all.Items[0].ID != id {
		t.Fatalf("管理者の全員の一覧: %d %+v", res.status, all.Items)
	}
	// 管理者も、ほかの人の予定を任せることはできない（付けるのは持ち主だけ）
	if r := d.admin.do("POST", "/api/schedule/delegations", map[string]any{"owner_user_id": d.aUser, "delegate_user_id": d.cUser, "level": "view"}); r.status != http.StatusForbidden {
		t.Fatalf("管理者がほかの人の予定を任せられました: %d", r.status)
	}
	if r := d.admin.do("POST", "/api/schedule/delegations", map[string]any{"delegate_user_id": d.cUser, "level": "view"}); errorCode(t, r) != schedule.CodeNoEmployee {
		t.Fatalf("社員名簿とひも付かない人の代理: %d %s", r.status, r.errorMessage())
	}
	if r := d.admin.do("PUT", fmt.Sprintf("/api/schedule/delegations/%d", id), map[string]any{"level": "view", "version": 1}); r.status != http.StatusNotFound {
		t.Fatalf("管理者が代理の内容を変えられました: %d", r.status)
	}
	// 取り消すことはできる（持ち主と代理の人にお知らせ）
	if r := d.admin.do("DELETE", fmt.Sprintf("/api/schedule/delegations/%d", id), nil); r.status != http.StatusOK {
		t.Fatalf("管理者の取り消し: %d %s", r.status, r.errorMessage())
	}
	if n := d.count(t, `SELECT COUNT(*) FROM schedule_delegation`); n != 0 {
		t.Fatalf("取り消した代理が残っています: %d", n)
	}
	if got := last(d.notices(t, d.aUser, schedule.KindDelegation)); !strings.Contains(got, "管理者が取り消しました") {
		t.Fatalf("持ち主へのお知らせ: %s", got)
	}
	if got := last(d.notices(t, d.bUser, schedule.KindDelegation)); !strings.Contains(got, "取り消されました") {
		t.Fatalf("代理の人へのお知らせ: %s", got)
	}
	if n := d.count(t, `SELECT COUNT(*) FROM audit_log WHERE target_type = 'schedule_delegation' AND summary LIKE '%管理者の取り消し%'`); n != 1 {
		t.Fatalf("管理者の取り消しの操作履歴: %d", n)
	}
}

func TestScheduleMyViewShowsDelegatedOwners(t *testing.T) {
	d := newSDHarness(t)
	eid := createdID(t, d.a.do("POST", "/api/schedule/events", sdEvent("佐藤さんの外出", "15:00", "17:00", nil)), "予定")
	const week = "from=2026-09-14&to=2026-09-20"
	if list, _ := sdList(t, d.b, week+"&delegated=1"); hasEvent(list, eid) {
		t.Fatal("任される前から、わたしの予定に出ています")
	}
	sdGrantedID(t, sdGrant(d.a, d.bUser, "view", false, ""))
	if list, _ := sdList(t, d.b, week+"&delegated=1"); !hasEvent(list, eid) {
		t.Fatal("任された人の予定が、わたしの予定に出ません")
	}
	if list, _ := sdList(t, d.b, week); hasEvent(list, eid) {
		t.Fatal("delegated を付けないわたしの予定に、任された人の予定が出ています")
	}
}
