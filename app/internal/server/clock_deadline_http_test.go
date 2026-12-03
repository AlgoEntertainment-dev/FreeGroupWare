package server_test

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"gyomu/app/internal/modules"
	"gyomu/app/internal/timeutil"
)

// ---------------------------------------------------------------------------
// 期限通知（車検・保険など）の日付の境目をテスト用の時計と API で確かめる。
//
// 見回りは本番では 1 時間ごとの背景の処理（cmd/gyomu/deadline_job.go）。テストでは同じ処理を
// 「今すぐ見回る」（POST /api/deadlines/scan）で動かす。業務の DB の日時は書き換えない。データは架空のもの。
// ---------------------------------------------------------------------------

type clockOps struct {
	*harness
	clk   *timeutil.ManualClock
	admin *client
}

func newClockOps(t *testing.T, start time.Time) *clockOps {
	t.Helper()
	h, clk := newClockHarness(t, start, longSessions)
	for _, m := range []string{modules.Vehicle, modules.Deadline} {
		if _, err := modules.Enable(context.Background(), h.db, m, true, nil); err != nil {
			t.Fatalf("モジュール %s を有効にできません: %v", m, err)
		}
	}
	return &clockOps{harness: h, clk: clk, admin: h.login("admin", adminPassword)}
}

// scanAt は時計を at に合わせてから期限を見回り、新しくできた期限と知らせた数を返す。
func (o *clockOps) scanAt(at time.Time) (created, notified int) {
	o.t.Helper()
	o.clk.Set(at)
	res := o.admin.do("POST", "/api/deadlines/scan", map[string]any{})
	expectOK(o.t, res, "期限の見回り "+at.Format("2006-01-02 15:04"))
	var out struct {
		Result struct {
			Created  int `json:"created"`
			Notified int `json:"notified"`
		} `json:"result"`
	}
	res.decode(o.t, &out)
	return out.Result.Created, out.Result.Notified
}

type deadlineNotice struct {
	Kind      string `json:"kind"`
	Severity  string `json:"severity"`
	Title     string `json:"title"`
	CreatedAt string `json:"created_at"`
}

// noticesAt は、管理者に届いた期限のお知らせのうち、at（サーバーの時計）に作られたものを返す。
func (o *clockOps) noticesAt(at time.Time) []deadlineNotice {
	o.t.Helper()
	res := o.admin.do("GET", "/api/notifications?per_page=200", nil)
	expectOK(o.t, res, "お知らせ")
	var out struct {
		Items []deadlineNotice `json:"items"`
	}
	res.decode(o.t, &out)
	stamp := timeutil.Format(at)
	list := []deadlineNotice{}
	for _, n := range out.Items {
		if n.Kind == "deadline" && n.CreatedAt == stamp {
			list = append(list, n)
		}
	}
	return list
}

// expectNotice は at に作られた期限のお知らせに、parts をすべて含む題名があることを確かめる。
func (o *clockOps) expectNotice(at time.Time, severity string, parts ...string) {
	o.t.Helper()
	for _, n := range o.noticesAt(at) {
		ok := n.Severity == severity
		for _, p := range parts {
			ok = ok && strings.Contains(n.Title, p)
		}
		if ok {
			return
		}
	}
	o.t.Errorf("%s のお知らせに %q（%s）がありません: %+v", at.Format("2006-01-02 15:04"), parts, severity, o.noticesAt(at))
}

// 車検・保険の期限の通知（既定: 60 日前から・7 日ごとに知らせ直す）は、日付の引き算で決まる（月末・年末・うるう年をまたいでも）。
//   - 保険の期限 2028-02-29（うるう日）: 60 日前の 2027-12-31 の 0:00 から。12/30 はまだ
//   - 車検の期限 2028-03-01: うるう年のため 60 日前は 2028-01-01（平年なら 12/31）。年が明けた 0:00 から
//   - 同じ日に見回っても 2 回は知らせない。7 日ごとに知らせ直す。期限の日は「きょうまで」、過ぎたら「期限切れ」（重要）
func TestClockDeadlineNoticesAcrossYearEndAndLeapFebruary(t *testing.T) {
	o := newClockOps(t, jst(2027, 12, 30, 9, 0, 0))
	createdID(t, o.admin.do("POST", "/api/vehicles", map[string]any{
		"name": "営業車 1 号", "plate_no": "品川 500 あ 12-34", "inspection_due_on": "2028-03-01", "insurance_due_on": "2028-02-29"}), "車両の登録")

	if c, n := o.scanAt(jst(2027, 12, 30, 9, 0, 0)); c != 0 || n != 0 {
		t.Fatalf("61 日前（12/30）の見回り: できた %d・知らせた %d", c, n)
	}
	at := jst(2027, 12, 31, 0, 0, 0)
	if c, n := o.scanAt(at); c != 1 || n != 1 {
		t.Fatalf("保険の 60 日前（12/31 0:00）の見回り: できた %d・知らせた %d", c, n)
	}
	o.expectNotice(at, "warn", "【あと 60 日】車両の保険", "営業車 1 号", "（2/29(火) まで）")
	if c, n := o.scanAt(jst(2027, 12, 31, 23, 59, 59)); c != 0 || n != 0 {
		t.Fatalf("同じ日の 2 回目の見回り: できた %d・知らせた %d", c, n)
	}
	at = jst(2028, 1, 1, 0, 0, 0)
	if c, n := o.scanAt(at); c != 1 || n != 1 {
		t.Fatalf("車検の 60 日前（うるう年の 1/1 0:00）の見回り: できた %d・知らせた %d", c, n)
	}
	o.expectNotice(at, "warn", "【あと 60 日】車両の車検", "（3/1(水) まで）")

	// 7 日ごと: 保険は 12/31 に知らせたので、1/6 はまだ・1/7 に知らせ直す（あと 53 日）
	if _, n := o.scanAt(jst(2028, 1, 6, 9, 0, 0)); n != 0 {
		t.Fatalf("6 日後の見回りで知らせました: %d", n)
	}
	at = jst(2028, 1, 7, 9, 0, 0)
	if _, n := o.scanAt(at); n != 1 {
		t.Fatalf("7 日後の見回り: 知らせた %d", n)
	}
	o.expectNotice(at, "warn", "【あと 53 日】車両の保険")

	// 一覧の残りの日数も、サーバーの時計の今日から数える
	res := o.admin.do("GET", "/api/deadlines", nil)
	expectOK(t, res, "期限の一覧")
	var list struct {
		Items []struct {
			Source   string `json:"source"`
			DueOn    string `json:"due_on"`
			DaysLeft int    `json:"days_left"`
		} `json:"items"`
	}
	res.decode(t, &list)
	left := map[string]string{}
	for _, it := range list.Items {
		left[it.Source] = it.DueOn + "/" + itoaTest(it.DaysLeft)
	}
	if left["vehicle_insurance"] != "2028-02-29/53" || left["vehicle_inspection"] != "2028-03-01/54" {
		t.Fatalf("1/7 の期限の一覧: %v", left)
	}

	// うるう日: 保険は「きょうまで」、車検は「あと 1 日」
	at = jst(2028, 2, 29, 0, 0, 0)
	if _, n := o.scanAt(at); n != 2 {
		t.Fatalf("うるう日の見回り: 知らせた %d", n)
	}
	o.expectNotice(at, "warn", "【きょうまで】車両の保険")
	o.expectNotice(at, "warn", "【あと 1 日】車両の車検", "（3/1(水) まで）")
	// 3/1: 車検は「きょうまで」。保険は期限の日に知らせたので、まだ知らせ直さない
	at = jst(2028, 3, 1, 0, 0, 0)
	if _, n := o.scanAt(at); n != 1 {
		t.Fatalf("3/1 の見回り: 知らせた %d", n)
	}
	o.expectNotice(at, "warn", "【きょうまで】車両の車検")
	// 3/7: 保険は期限の日から 7 日で「期限切れ」（重要）
	at = jst(2028, 3, 7, 0, 0, 0)
	if _, n := o.scanAt(at); n != 1 {
		t.Fatalf("3/7 の見回り: 知らせた %d", n)
	}
	o.expectNotice(at, "critical", "【期限切れ】車両の保険", "7 日過ぎています")
}

// 何日前から知らせるか（期限通知の設定）を 3 日・知らせ直しなしに変えると、月末（9/30→10/1）をまたいでも
// 日付の引き算で 3 日前から 1 回だけ知らせ、期限の日にもう 1 回知らせる。
func TestClockDeadlineLeadDaysAcrossMonthEnd(t *testing.T) {
	o := newClockOps(t, jst(2026, 9, 28, 9, 0, 0))
	mustStatus(t, o.admin.do("PUT", "/api/deadlines/rules/vehicle_inspection", map[string]any{
		"lead_days": 3, "repeat_days": 0, "notify_admins": true, "notify_assignee": true, "enabled": true, "version": 1}),
		http.StatusOK, "期限通知の設定")
	createdID(t, o.admin.do("POST", "/api/vehicles", map[string]any{"name": "軽トラック", "inspection_due_on": "2026-10-02"}), "車両の登録")

	if c, _ := o.scanAt(jst(2026, 9, 28, 9, 0, 0)); c != 0 {
		t.Fatalf("4 日前（9/28）に期限ができました: %d", c)
	}
	at := jst(2026, 9, 29, 9, 0, 0)
	if c, n := o.scanAt(at); c != 1 || n != 1 {
		t.Fatalf("3 日前（9/29）の見回り: できた %d・知らせた %d", c, n)
	}
	o.expectNotice(at, "warn", "【あと 3 日】車両の車検: 軽トラック（10/2(金) まで）")
	for _, day := range []time.Time{jst(2026, 9, 30, 9, 0, 0), jst(2026, 10, 1, 9, 0, 0)} {
		if _, n := o.scanAt(day); n != 0 {
			t.Fatalf("%s の見回りで知らせ直しました（知らせ直しなしの設定）: %d", day.Format("1/2"), n)
		}
	}
	at = jst(2026, 10, 2, 9, 0, 0)
	if _, n := o.scanAt(at); n != 1 {
		t.Fatalf("期限の日（10/2）の見回り: 知らせた %d", n)
	}
	o.expectNotice(at, "warn", "【きょうまで】車両の車検")
	if _, n := o.scanAt(jst(2026, 10, 3, 9, 0, 0)); n != 0 {
		t.Fatalf("期限の翌日（知らせ直しなし）に知らせました: %d", n)
	}
}

func itoaTest(n int) string {
	neg := n < 0
	if neg {
		n = -n
	}
	s := ""
	for {
		s = string(rune('0'+n%10)) + s
		n /= 10
		if n == 0 {
			break
		}
	}
	if neg {
		s = "-" + s
	}
	return s
}
