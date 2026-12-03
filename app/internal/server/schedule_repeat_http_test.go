package server_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"gyomu/app/internal/modules"
	"gyomu/app/internal/testfixture"
)

// くり返しの予定の API: 登録・期間での一覧・1 回分の変更と取消・これ以降・すべて・権限（非公開・ほかの部署）・
// 部屋の重なり・版の競合・上限を、HTTP から確かめる。

type scheduleHarness struct {
	*harness
	admin, emp, coworker, other, viewer *client
	salesDept, roomID                   int64
}

func newScheduleHarness(t *testing.T) *scheduleHarness {
	t.Helper()
	h := newHarness(t)
	h.setup()
	ctx := context.Background()
	for _, m := range []string{modules.Schedule, modules.Room} {
		if _, err := modules.Enable(ctx, h.db, m, true, nil); err != nil {
			t.Fatalf("モジュール %s を有効にできません: %v", m, err)
		}
	}
	sales := testfixture.Department(t, h.db, "D1", "営業部", 0)
	factory := testfixture.Department(t, h.db, "D2", "製造部", 0)
	testfixture.User(t, h.db, "emp", "佐藤 花子", testfixture.Employee(t, h.db, "E001", "佐藤", "花子", sales), "employee")
	testfixture.User(t, h.db, "coworker", "鈴木 一郎", testfixture.Employee(t, h.db, "E002", "鈴木", "一郎", sales), "employee")
	testfixture.User(t, h.db, "other", "田中 太郎", testfixture.Employee(t, h.db, "E003", "田中", "太郎", factory), "employee")
	testfixture.User(t, h.db, "view", "閲覧 次郎", testfixture.Employee(t, h.db, "E004", "閲覧", "次郎", sales), "viewer")
	sh := &scheduleHarness{harness: h, salesDept: sales}
	sh.admin = h.login("admin", adminPassword)
	sh.emp = h.login("emp", testfixture.TestPassword)
	sh.coworker = h.login("coworker", testfixture.TestPassword)
	sh.other = h.login("other", testfixture.TestPassword)
	sh.viewer = h.login("view", testfixture.TestPassword)
	sh.roomID = createdID(t, sh.admin.do("POST", "/api/rooms", map[string]any{"name": "会議室A", "capacity": 6}), "部屋")
	return sh
}

type httpEvent struct {
	ID             int64  `json:"id"`
	Title          string `json:"title"`
	StartDate      string `json:"start_date"`
	StartTime      string `json:"start_time"`
	Location       string `json:"location"`
	Masked         bool   `json:"masked"`
	CanEdit        bool   `json:"can_edit"`
	Version        int    `json:"version"`
	Recurring      bool   `json:"recurring"`
	SeriesID       *int64 `json:"series_id"`
	OccurrenceDate string `json:"occurrence_date"`
	OccurrenceNo   int    `json:"occurrence_no"`
	Repeat         *struct {
		Text     string `json:"text"`
		LastDate string `json:"last_date"`
		Total    int    `json:"total"`
	} `json:"repeat"`
}

func listEvents(t *testing.T, c *client, query string) []httpEvent {
	t.Helper()
	res := c.do("GET", "/api/schedule/events?"+query, nil)
	if res.status != http.StatusOK {
		t.Fatalf("予定の一覧: %d %s", res.status, res.errorMessage())
	}
	var body struct {
		Items []httpEvent `json:"items"`
	}
	res.decode(t, &body)
	return body.Items
}

func eventDays(list []httpEvent) string {
	out := []string{}
	for _, e := range list {
		out = append(out, e.StartDate+" "+e.StartTime)
	}
	return strings.Join(out, ",")
}

func errorFields(t *testing.T, r response) map[string]string {
	t.Helper()
	var env struct {
		Error struct {
			Fields map[string]string `json:"fields"`
		} `json:"error"`
	}
	_ = json.Unmarshal(r.body, &env)
	return env.Error.Fields
}

// meeting は 2026-09-14（月）10:00〜11:00 の予定の入力（extra で上書きする）。
func meeting(roomID int64, extra map[string]any) map[string]any {
	b := map[string]any{"title": "営業会議", "start_date": "2026-09-14", "start_time": "10:00", "end_date": "2026-09-14", "end_time": "11:00",
		"scope": "personal", "room_id": roomID}
	for k, v := range extra {
		b[k] = v
	}
	return b
}

func TestRecurringEventLifecycleOverHTTP(t *testing.T) {
	sh := newScheduleHarness(t)
	res := sh.emp.do("POST", "/api/schedule/events", meeting(sh.roomID, map[string]any{
		"repeat": map[string]any{"freq": "weekly", "interval": 1, "weekdays": []int{1}, "until": "2026-10-19"}}))
	id := createdID(t, res, "くり返しの予定")
	var created struct {
		Message     string `json:"message"`
		Occurrences int    `json:"occurrences"`
	}
	res.decode(t, &created)
	if created.Occurrences != 6 || created.Message != "くり返しの予定を登録しました（6 回）。" {
		t.Fatalf("登録の結果: %+v", created)
	}

	const rng = "from=2026-09-14&to=2026-10-25&rooms=1"
	list := listEvents(t, sh.emp, rng)
	if got := eventDays(list); got != "2026-09-14 10:00,2026-09-21 10:00,2026-09-28 10:00,2026-10-05 10:00,2026-10-12 10:00,2026-10-19 10:00" {
		t.Fatalf("期間の回: %s", got)
	}
	for _, e := range list {
		if e.ID != id || !e.Recurring || e.SeriesID == nil || *e.SeriesID != id || e.Repeat == nil || e.Repeat.Text != "毎週 月曜日（2026/10/19 まで）" {
			t.Fatalf("回の中身: %+v", e)
		}
	}
	if got := eventDays(listEvents(t, sh.emp, "from=2026-09-20&to=2026-10-04&rooms=1")); got != "2026-09-21 10:00,2026-09-28 10:00" {
		t.Fatalf("期間の一部: %s", got)
	}
	path := fmt.Sprintf("/api/schedule/events/%d", id)
	var one httpEvent
	r := sh.emp.do("GET", path+"?date=2026-09-21", nil)
	r.decode(t, &one)
	if r.status != http.StatusOK || one.StartDate != "2026-09-21" || one.OccurrenceNo != 2 || one.OccurrenceDate != "2026-09-21" {
		t.Fatalf("その日の回: %d %+v", r.status, one)
	}
	if r := sh.emp.do("GET", path+"?date=2026-09-22", nil); r.status != http.StatusNotFound {
		t.Errorf("回の無い日: %d", r.status)
	}

	// 範囲を選ばない変更・取消は受け付けない（くり返しを知らない画面から、くり返しを壊さない）
	if r := sh.emp.do("PUT", path, meeting(sh.roomID, map[string]any{"start_date": "2026-09-21", "end_date": "2026-09-21", "version": one.Version})); r.status != http.StatusUnprocessableEntity || errorFields(t, r)["apply"] == "" {
		t.Fatalf("範囲の無い変更: %d %s", r.status, r.errorMessage())
	}
	if r := sh.emp.do("DELETE", path, nil); r.status != http.StatusUnprocessableEntity {
		t.Fatalf("範囲の無い取消: %d %s", r.status, r.errorMessage())
	}

	// この予定だけ変える（9/21 を午後に）
	r = sh.emp.do("PUT", path, meeting(sh.roomID, map[string]any{"title": "営業会議（午後）", "start_date": "2026-09-21", "end_date": "2026-09-21",
		"start_time": "13:00", "end_time": "14:00", "apply": "this", "occurrence_date": "2026-09-21", "version": one.Version}))
	if r.status != http.StatusOK {
		t.Fatalf("この予定だけ変える: %d %s", r.status, r.errorMessage())
	}
	var changed struct {
		ID      int64  `json:"id"`
		Message string `json:"message"`
	}
	r.decode(t, &changed)
	if changed.ID == id || changed.Message != "9/21(月) の予定だけを変更しました。" {
		t.Fatalf("この予定だけの結果: %+v", changed)
	}
	list = listEvents(t, sh.emp, rng)
	if got := eventDays(list); got != "2026-09-14 10:00,2026-09-21 13:00,2026-09-28 10:00,2026-10-05 10:00,2026-10-12 10:00,2026-10-19 10:00" {
		t.Fatalf("この予定だけ変えた後: %s", got)
	}
	if e := list[1]; e.ID != changed.ID || !e.Recurring || e.SeriesID == nil || *e.SeriesID != id || e.OccurrenceDate != "2026-09-21" || e.Title != "営業会議（午後）" {
		t.Fatalf("1 回分だけ変えた予定: %+v", e)
	}

	// 開いた後にくり返しが変わっていれば（古い版）409
	if r := sh.emp.do("PUT", path, meeting(sh.roomID, map[string]any{"start_date": "2026-09-28", "end_date": "2026-09-28",
		"apply": "this", "occurrence_date": "2026-09-28", "version": one.Version})); r.status != http.StatusConflict {
		t.Fatalf("古い版での「この予定だけ」: %d %s", r.status, r.errorMessage())
	}
	if r := sh.emp.do("PUT", path, meeting(sh.roomID, map[string]any{"title": "定例会", "apply": "all",
		"repeat": map[string]any{"freq": "weekly", "weekdays": []int{1}, "until": "2026-10-19"}, "version": one.Version})); r.status != http.StatusConflict {
		t.Fatalf("古い版での「すべて」: %d %s", r.status, r.errorMessage())
	}

	// この予定だけ取り消す → これ以降を取り消す → くり返しのすべてを取り消す。
	// 画面の共通の削除のダイアログと同じく理由を添える（「この予定だけ」「これ以降」はくり返しの変更でごみ箱に入らず、「すべて」はごみ箱に入る）
	type deleted struct {
		Trash *struct {
			ID int64 `json:"id"`
		} `json:"trash"`
	}
	var d deleted
	r = sh.emp.do("DELETE", path+"?apply=this&date=2026-09-28", map[string]any{"reason": "祝日のため"})
	if r.status != http.StatusOK {
		t.Fatalf("この予定だけ取り消す: %d %s", r.status, r.errorMessage())
	}
	if r.decode(t, &d); d.Trash != nil {
		t.Errorf("「この予定だけ」が、ごみ箱に入りました: %+v", d.Trash)
	}
	d = deleted{}
	r = sh.emp.do("DELETE", path+"?apply=following&date=2026-10-12", map[string]any{"reason": "終わったため"})
	if r.status != http.StatusOK {
		t.Fatalf("これ以降を取り消す: %d %s", r.status, r.errorMessage())
	}
	if r.decode(t, &d); d.Trash != nil {
		t.Errorf("「これ以降」が、ごみ箱に入りました: %+v", d.Trash)
	}
	if got := eventDays(listEvents(t, sh.emp, rng)); got != "2026-09-14 10:00,2026-09-21 13:00,2026-10-05 10:00" {
		t.Fatalf("取り消した後: %s", got)
	}
	d = deleted{}
	r = sh.emp.do("DELETE", path+"?apply=all", map[string]any{"reason": "会議をやめたため"})
	if r.status != http.StatusOK {
		t.Fatalf("すべて取り消す: %d %s", r.status, r.errorMessage())
	}
	if r.decode(t, &d); d.Trash == nil || d.Trash.ID == 0 {
		t.Error("「くり返しのすべて」が、ごみ箱に入っていません（戻せない）")
	}
	if got := listEvents(t, sh.emp, rng); len(got) != 0 {
		t.Fatalf("すべて取り消した後も残っています: %s", eventDays(got))
	}

	// くり返しでない予定は、これまでどおり範囲なしで変えられる・取り消せる
	oneID := createdID(t, sh.emp.do("POST", "/api/schedule/events", meeting(sh.roomID, map[string]any{"start_date": "2026-09-15", "end_date": "2026-09-15"})), "予定")
	onePath := fmt.Sprintf("/api/schedule/events/%d", oneID)
	if r := sh.emp.do("PUT", onePath, meeting(sh.roomID, map[string]any{"start_date": "2026-09-15", "end_date": "2026-09-15",
		"start_time": "10:30", "end_time": "11:30", "version": 1})); r.status != http.StatusOK {
		t.Fatalf("くり返しでない予定の変更: %d %s", r.status, r.errorMessage())
	}
	if r := sh.emp.do("DELETE", onePath, nil); r.status != http.StatusOK {
		t.Fatalf("くり返しでない予定の取消: %d %s", r.status, r.errorMessage())
	}
}

func TestRecurringEventPermissionsOverHTTP(t *testing.T) {
	sh := newScheduleHarness(t)
	id := createdID(t, sh.emp.do("POST", "/api/schedule/events", map[string]any{
		"title": "健康診断", "start_date": "2026-09-15", "start_time": "09:00", "end_date": "2026-09-15", "end_time": "10:00",
		"location": "〇〇クリニック", "is_private": true, "repeat": map[string]any{"freq": "weekly", "weekdays": []int{2}, "count": 3},
	}), "非公開のくり返しの予定")

	// ほかの部署の人には「予定あり」とだけ見せ、変えられない
	masked := 0
	for _, e := range listEvents(t, sh.other, "from=2026-09-14&to=2026-10-04&all=1") {
		if e.ID != id {
			continue
		}
		masked++
		if !e.Masked || e.Title != "予定あり" || e.Location != "" || e.CanEdit {
			t.Fatalf("非公開のくり返しの予定の中身が見えます: %+v", e)
		}
	}
	if masked != 3 {
		t.Fatalf("非公開のくり返しの回の数: %d", masked)
	}
	// 予定を管理する人（管理者）にも、ほかの人の非公開の予定は「予定あり」とだけ見せ、変えられない
	for _, e := range listEvents(t, sh.admin, "from=2026-09-14&to=2026-10-04&all=1") {
		if e.ID == id && (!e.Masked || e.Title != "予定あり" || e.Location != "" || e.CanEdit) {
			t.Fatalf("管理する人に非公開の予定の中身が見えます: %+v", e)
		}
	}
	path := fmt.Sprintf("/api/schedule/events/%d", id)
	if code := errorCode(t, sh.other.do("PUT", path, map[string]any{"title": "乗っ取り", "start_date": "2026-09-22", "start_time": "09:00",
		"end_date": "2026-09-22", "end_time": "10:00", "apply": "this", "occurrence_date": "2026-09-22", "version": 1})); code != "not_editable" {
		t.Errorf("ほかの人が回を変えられました: %s", code)
	}
	if code := errorCode(t, sh.other.do("DELETE", path+"?apply=all", nil)); code != "not_editable" {
		t.Errorf("ほかの人がくり返しを取り消せました: %s", code)
	}
	if code := errorCode(t, sh.other.do("DELETE", path+"?apply=this&date=2026-09-22", nil)); code != "not_editable" {
		t.Errorf("ほかの人が回を取り消せました: %s", code)
	}

	daily := map[string]any{"freq": "daily", "count": 5}
	// 閲覧専用は、くり返しの予定を入れられない
	if r := sh.viewer.do("POST", "/api/schedule/events", map[string]any{"title": "私用", "start_date": "2026-09-14", "start_time": "12:00",
		"end_date": "2026-09-14", "end_time": "13:00", "repeat": daily}); r.status != http.StatusForbidden {
		t.Errorf("閲覧専用がくり返しの予定を入れられました: %d", r.status)
	}
	// ほかの部署の予定は、くり返しでも入れられない
	if r := sh.other.do("POST", "/api/schedule/events", map[string]any{"title": "営業部の朝会", "start_date": "2026-09-14", "start_time": "08:30",
		"end_date": "2026-09-14", "end_time": "08:45", "scope": "department", "department_id": sh.salesDept, "repeat": daily}); r.status != http.StatusForbidden {
		t.Errorf("ほかの部署のくり返しの予定を入れられました: %d", r.status)
	}
	// 自分の部署のくり返しの予定は、部署の人の「わたしの予定」に出て、ほかの部署の人には出ない
	deptID := createdID(t, sh.emp.do("POST", "/api/schedule/events", map[string]any{"title": "営業部の朝会", "start_date": "2026-09-14", "start_time": "08:30",
		"end_date": "2026-09-14", "end_time": "08:45", "scope": "department", "department_id": sh.salesDept,
		"repeat": map[string]any{"freq": "weekly", "weekdays": []int{1, 3, 5}, "count": 6}}), "部署のくり返しの予定")
	count := func(c *client) int {
		n := 0
		for _, e := range listEvents(t, c, "from=2026-09-14&to=2026-09-20") {
			if e.ID == deptID {
				n++
			}
		}
		return n
	}
	if n := count(sh.coworker); n != 3 {
		t.Errorf("部署の人の「わたしの予定」の回: %d", n)
	}
	if n := count(sh.other); n != 0 {
		t.Errorf("ほかの部署の人の「わたしの予定」に出ています: %d", n)
	}
}

func TestRecurringRoomConflictsOverHTTP(t *testing.T) {
	sh := newScheduleHarness(t)
	createdID(t, sh.other.do("POST", "/api/schedule/events", meeting(sh.roomID, map[string]any{"title": "来客",
		"start_date": "2026-09-21", "end_date": "2026-09-21", "start_time": "10:30", "end_time": "11:30"})), "来客の予約")

	weekly := map[string]any{"freq": "weekly", "weekdays": []int{1}, "count": 4}
	r := sh.emp.do("POST", "/api/schedule/events", meeting(sh.roomID, map[string]any{"repeat": weekly}))
	if r.status != http.StatusConflict || errorCode(t, r) != "room_conflict" {
		t.Fatalf("重なるくり返しの予約: %d %s", r.status, r.errorMessage())
	}
	if f := errorFields(t, r); f["conflict_01"] != "9/21(月) 10:30〜11:30 は『来客』の予約があります" || !strings.Contains(r.errorMessage(), "1 回") {
		t.Fatalf("重なる日の説明: %v %s", f, r.errorMessage())
	}
	createdID(t, sh.emp.do("POST", "/api/schedule/events", meeting(sh.roomID, map[string]any{"start_time": "13:00", "end_time": "14:00", "repeat": weekly})), "くり返しの予約")

	// くり返しでない予約も、くり返しの回と重なれば拒否する
	r = sh.other.do("POST", "/api/schedule/events", meeting(sh.roomID, map[string]any{"title": "打合せ",
		"start_date": "2026-09-28", "end_date": "2026-09-28", "start_time": "13:30", "end_time": "14:30"}))
	if errorCode(t, r) != "room_conflict" || !strings.Contains(r.errorMessage(), "9/28(月) 13:00〜14:00") || !strings.Contains(r.errorMessage(), "営業会議") {
		t.Fatalf("くり返しの回と重なる予約: %d %s", r.status, r.errorMessage())
	}

	// 上限（500 回・2 年）を超える指定は、理由を示して受け付けない
	r = sh.emp.do("POST", "/api/schedule/events", meeting(sh.roomID, map[string]any{"start_time": "16:00", "end_time": "17:00",
		"repeat": map[string]any{"freq": "daily", "count": 501}}))
	if r.status != http.StatusUnprocessableEntity || !strings.Contains(errorFields(t, r)["repeat_count"], "500") {
		t.Errorf("501 回: %d %v", r.status, errorFields(t, r))
	}
	r = sh.emp.do("POST", "/api/schedule/events", meeting(sh.roomID, map[string]any{"start_time": "16:00", "end_time": "17:00",
		"repeat": map[string]any{"freq": "weekly", "weekdays": []int{1}, "until": "2028-09-14"}}))
	if r.status != http.StatusUnprocessableEntity || !strings.Contains(errorFields(t, r)["repeat_until"], "2028/9/13") {
		t.Errorf("2 年を超える終わり: %d %v", r.status, errorFields(t, r))
	}
}
