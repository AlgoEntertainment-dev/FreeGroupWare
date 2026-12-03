package server_test

import (
	"context"
	"fmt"
	"net/http"
	"reflect"
	"sort"
	"strings"
	"testing"

	"gyomu/app/internal/modules"
	"gyomu/app/internal/testfixture"
)

// 一覧の並べ替え（open-issues P1-9）の続き。申請・承認、操作履歴、お知らせ、期限、在庫（入出庫・引当・棚卸の調整）、
// ユーザー・休暇の申請・備品の貸出・作業時間の記録で、次を確かめる。
//   - 許可リストの項目で小さい順・大きい順に並ぶ。知らない項目・向きは 422（出力も同じ）
//   - 同じ日時の行が並んでも ID で並べるので、1 ページ 2 件でめくっても、どの行もちょうど 1 回ずつ出る
//   - 並べ替えても、見られる範囲（本人・部署・宛先・連携元の範囲・絞り込み）は変わらない
//   - 並べ替えの指定が無いときは、これまでどおりの並び順

// sortExec はテスト用の行を SQL で入れ、入れた行の ID を返す（同じ日時の行を作るため）。
func sortExec(t *testing.T, h *harness, query string, args ...any) int64 {
	t.Helper()
	res, err := h.db.Write().ExecContext(context.Background(), query, args...)
	if err != nil {
		t.Fatalf("%v\n%s", err, query)
	}
	id, err := res.LastInsertId()
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// sortUserID はログイン ID から利用者の ID を引く。
func sortUserID(t *testing.T, h *harness, loginID string) int64 {
	t.Helper()
	var id int64
	if err := h.db.Read().QueryRowContext(context.Background(), `SELECT id FROM app_user WHERE login_id = ?`, loginID).Scan(&id); err != nil {
		t.Fatalf("利用者 %s が見つかりません: %v", loginID, err)
	}
	return id
}

// sortList は一覧を読む（200 以外は失敗）。行は JSON のまま返す。
func sortList(t *testing.T, c *client, path string) ([]map[string]any, int) {
	t.Helper()
	res := c.do("GET", path, nil)
	if res.status != http.StatusOK {
		t.Fatalf("%s: %d %s", path, res.status, res.errorMessage())
	}
	var body struct {
		Items []map[string]any `json:"items"`
		Total int              `json:"total"`
	}
	res.decode(t, &body)
	return body.Items, body.Total
}

// sortIDs は行の ID を並びのまま返す。
func sortIDs(items []map[string]any) []int64 {
	out := []int64{}
	for _, it := range items {
		v, _ := it["id"].(float64)
		out = append(out, int64(v))
	}
	return out
}

// sortField は行の項目 key を、並びのまま「,」でつないで返す（数値は整数の形。値が無ければ空）。
func sortField(items []map[string]any, key string) string {
	out := make([]string, 0, len(items))
	for _, it := range items {
		switch v := it[key].(type) {
		case float64:
			out = append(out, fmt.Sprintf("%d", int64(v)))
		case nil:
			out = append(out, "")
		default:
			out = append(out, fmt.Sprint(v))
		}
	}
	return strings.Join(out, ",")
}

// sortPages は、1 ページ per 件ずつ最後のページまでめくり、出てきた順の ID を返す。
func sortPages(t *testing.T, c *client, path string, per int) []int64 {
	t.Helper()
	sep := "?"
	if strings.Contains(path, "?") {
		sep = "&"
	}
	out := []int64{}
	for page := 1; page <= 50; page++ {
		items, total := sortList(t, c, fmt.Sprintf("%s%sper_page=%d&page=%d", path, sep, per, page))
		if len(items) > per {
			t.Fatalf("%s: 1 ページに %d 件あります（%d 件まで）", path, len(items), per)
		}
		out = append(out, sortIDs(items)...)
		if len(items) < per || len(out) >= total {
			break
		}
	}
	return out
}

// sortedIDs は ID を小さい順（desc なら大きい順）に並べた写しを返す。
func sortedIDs(ids []int64, desc bool) []int64 {
	out := append([]int64{}, ids...)
	sort.Slice(out, func(i, j int) bool {
		if desc {
			return out[i] > out[j]
		}
		return out[i] < out[j]
	})
	return out
}

func sortExpectIDs(t *testing.T, what string, got, want []int64) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%s: %v（%v のはず）", what, got, want)
	}
}

// sortExpect422 は、許可リストに無い項目・向きの並べ替えが 422 で断られることを確かめる。
func sortExpect422(t *testing.T, c *client, paths ...string) {
	t.Helper()
	for _, p := range paths {
		if res := c.do("GET", p, nil); res.status != http.StatusUnprocessableEntity {
			t.Errorf("%s: %d（422 のはず）%s", p, res.status, res.errorMessage())
		}
	}
}

// sortCSVColumn は出力（CSV）の列 name を、上から順に「,」でつないで返す。
func sortCSVColumn(t *testing.T, c *client, path, name string) string {
	t.Helper()
	rows := c.export(path).csvTable(t, path)
	i := headerIndex(rows[0], name)
	if i < 0 {
		t.Fatalf("%s: 列「%s」がありません: %v", path, name, rows[0])
	}
	out := make([]string, 0, len(rows))
	for _, r := range rows[1:] {
		if i < len(r) {
			out = append(out, r[i])
		}
	}
	return strings.Join(out, ",")
}

// ---------------------------------------------------------------------------
// 申請・承認
// ---------------------------------------------------------------------------

func TestApprovalListSortOverHTTP(t *testing.T) {
	h := newHarness(t)
	h.setup()
	salesDept := testfixture.Department(t, h.db, "SALES", "営業部", 0)
	devDept := testfixture.Department(t, h.db, "DEV", "開発部", 0)
	req1 := h.userWithRole("req1", "employee", salesDept)
	h.userWithRole("req2", "employee", salesDept)
	h.userWithRole("req3", "employee", devDept)
	boss := h.userWithRole("boss1", "approver", salesDept)
	admin := h.login("admin", adminPassword)

	sortExec(t, h, `INSERT INTO approval_target_type (code, module_id, name, description, enabled, sort_order, created_at, updated_at)
        VALUES ('test_sort', 'core', 'テスト用の申請', '', 1, 999, '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`)

	// 同じ日時に申請した 7 件と、まだ申請していない下書き 1 件（金額はばらばら）
	const at = "2026-09-01T09:00:00Z"
	amount := map[int64]int{}
	byUser := map[string][]int64{}
	var all, submitted []int64
	var draft int64
	add := func(login string, dept int64, title string, amt int, isDraft bool) {
		status, requested := "pending", any(at)
		if isDraft {
			status, requested = "draft", nil
		}
		id := sortExec(t, h, `INSERT INTO approval_request (target_type, target_id, title, amount, status, current_step_no,
            requester_user_id, requester_dept_id, requested_at, created_at, updated_at)
            VALUES ('test_sort', ?, ?, ?, ?, 1, ?, ?, ?, ?, ?)`, len(all)+1, title, amt, status, sortUserID(t, h, login), dept, requested, at, at)
		amount[id] = amt
		byUser[login] = append(byUser[login], id)
		all = append(all, id)
		if isDraft {
			draft = id
		} else {
			submitted = append(submitted, id)
		}
	}
	add("req1", salesDept, "備品の購入", 3000, false)
	add("req1", salesDept, "交通費", 1000, false)
	add("req1", salesDept, "出張費", 5000, false)
	add("req2", salesDept, "書籍代", 2000, false)
	add("req2", salesDept, "会議費", 7000, false)
	add("req2", salesDept, "下書きの申請", 500, true)
	add("req3", devDept, "機材の購入", 4000, false)
	add("req3", devDept, "研修費", 6000, false)
	byAmount := func(ids []int64, desc bool) []int64 {
		out := append([]int64{}, ids...)
		sort.Slice(out, func(i, j int) bool {
			if desc {
				return amount[out[i]] > amount[out[j]]
			}
			return amount[out[i]] < amount[out[j]]
		})
		return out
	}
	const base = "/api/approvals?target_type=test_sort"

	// 金額の小さい順・大きい順（1 ページ 2 件でめくっても同じ順）
	sortExpectIDs(t, "金額の小さい順", sortPages(t, admin, base+"&sort=amount&order=asc", 2), byAmount(all, false))
	sortExpectIDs(t, "金額の大きい順", sortPages(t, admin, base+"&sort=amount&order=desc", 2), byAmount(all, true))

	// 同じ申請日時の 7 件は ID の順（どれもちょうど 1 回ずつ）。まだ申請していない下書きは、どちらの向きでも最後
	sortExpectIDs(t, "申請日時の早い順", sortPages(t, admin, base+"&sort=requested_at&order=asc", 2), append(sortedIDs(submitted, false), draft))
	sortExpectIDs(t, "申請日時の遅い順", sortPages(t, admin, base+"&sort=requested_at&order=desc", 2), append(sortedIDs(submitted, true), draft))
	// 指定なしは、これまでどおり申請日時の新しい順（同じなら ID の大きい順。下書きは最後）
	sortExpectIDs(t, "いつもの並び順", sortPages(t, admin, base, 2), append(sortedIDs(submitted, true), draft))
	// 状態は仕事の流れの順（下書き → 申請中）
	if items, _ := sortList(t, admin, base+"&sort=status&order=asc"); len(items) != len(all) || sortIDs(items)[0] != draft {
		t.Errorf("状態の順: 下書きが先頭に来ません: %v", sortIDs(items))
	}

	// 知らない項目・向きは 422（一覧・出力とも）
	sortExpect422(t, admin, base+"&sort=password_hash", base+"&sort=ar.id", base+"&sort=amount%20DESC", base+"&sort=amount&order=up",
		"/api/approvals/export?format=csv&sort=requester_user_id", "/api/approvals/export?format=csv&sort=amount&order=sideways")

	// 見られる範囲は並べ替えても変わらない: 一般社員は自分の申請だけ、部門長は自部署の申請だけ
	sortExpectIDs(t, "一般社員（自分の申請だけ）", sortPages(t, req1, base+"&sort=amount&order=desc", 2), byAmount(byUser["req1"], true))
	salesIDs := append(append([]int64{}, byUser["req1"]...), byUser["req2"]...)
	sortExpectIDs(t, "部門長（自部署の申請だけ）", sortPages(t, boss, base+"&sort=amount&order=asc", 2), byAmount(salesIDs, false))

	// 出力（CSV）も画面と同じ並び順・同じ見られる範囲
	if got := sortCSVColumn(t, admin, "/api/approvals/export?format=csv&target_type=test_sort&sort=amount&order=desc", "件名"); got != "会議費,研修費,出張費,機材の購入,備品の購入,書籍代,交通費,下書きの申請" {
		t.Errorf("申請一覧の出力の並び順: %s", got)
	}
	if got := sortCSVColumn(t, req1, "/api/approvals/export?format=csv&target_type=test_sort&sort=amount&order=asc", "件名"); got != "交通費,備品の購入,出張費" {
		t.Errorf("一般社員の申請一覧の出力（自分の申請だけ・金額の小さい順）: %s", got)
	}
}

// ---------------------------------------------------------------------------
// 操作履歴
// ---------------------------------------------------------------------------

func TestAuditLogSortOverHTTP(t *testing.T) {
	h := newHarness(t)
	h.setup()
	admin := h.login("admin", adminPassword)
	emp := h.userWithRole("emp1", "employee", testfixture.Department(t, h.db, "SALES", "営業部", 0))

	// 同じ日時の 5 件（利用者・接続元はばらばら。利用者の無い記録・接続元の無い記録も入れる）
	const at = "2026-09-01T00:00:00Z"
	var ids []int64
	for _, a := range [][2]string{{"suzuki", "192.168.0.3"}, {"abe", "192.168.0.1"}, {"tanaka", ""}, {"", "192.168.0.2"}, {"kato", "192.168.0.5"}} {
		ids = append(ids, sortExec(t, h, `INSERT INTO audit_log (occurred_at, actor_login_id, action, summary, ip)
            VALUES (?, ?, 'test_sort', '並べ替えの確認', ?)`, at, a[0], a[1]))
	}
	const base = "/api/audit-logs?action=test_sort"

	// 利用者の順・接続元の順（値の無い記録は、どちらの向きでも最後）
	for _, c := range []struct{ query, key, want string }{
		{"&sort=actor&order=asc", "actor_login_id", "abe,kato,suzuki,tanaka,"},
		{"&sort=actor&order=desc", "actor_login_id", "tanaka,suzuki,kato,abe,"},
		{"&sort=ip&order=asc", "ip", "192.168.0.1,192.168.0.2,192.168.0.3,192.168.0.5,"},
		{"&sort=ip&order=desc", "ip", "192.168.0.5,192.168.0.3,192.168.0.2,192.168.0.1,"},
	} {
		items, _ := sortList(t, admin, base+c.query)
		if got := sortField(items, c.key); got != c.want {
			t.Errorf("%s: %s（%s のはず）", c.query, got, c.want)
		}
	}

	// 同じ日時の 5 件を 1 ページ 2 件でめくる: どれもちょうど 1 回ずつ、ID の順
	sortExpectIDs(t, "日時の古い順", sortPages(t, admin, base+"&sort=occurred_at&order=asc", 2), sortedIDs(ids, false))
	sortExpectIDs(t, "日時の新しい順", sortPages(t, admin, base+"&sort=occurred_at&order=desc", 2), sortedIDs(ids, true))
	sortExpectIDs(t, "いつもの並び順（新しい順）", sortPages(t, admin, base, 2), sortedIDs(ids, true))

	// 知らない項目・向きは 422（一覧・出力とも）
	sortExpect422(t, admin, base+"&sort=summary", base+"&sort=detail_json", base+"&sort=id", base+"&sort=actor&order=upward",
		"/api/audit-logs/export?format=csv&sort=user_agent")

	// 出力（CSV）も画面と同じ並び順
	if got := sortCSVColumn(t, admin, "/api/audit-logs/export?format=csv&action=test_sort&sort=actor&order=desc", "利用者"); got != "tanaka,suzuki,kato,abe," {
		t.Errorf("操作履歴の出力の並び順: %s", got)
	}

	// 操作履歴を見る権限の無い人は、並べ替えを付けても見られない
	for _, p := range []string{base + "&sort=actor&order=asc", "/api/audit-logs/export?format=csv&sort=actor"} {
		if res := emp.do("GET", p, nil); res.status != http.StatusForbidden {
			t.Errorf("権限の無い人の %s: %d（403 のはず）", p, res.status)
		}
	}
}

// ---------------------------------------------------------------------------
// お知らせ
// ---------------------------------------------------------------------------

func TestNotificationSortOverHTTP(t *testing.T) {
	h := newHarness(t)
	h.setup()
	dept := testfixture.Department(t, h.db, "SALES", "営業部", 0)
	emp1 := h.userWithRole("emp1", "employee", dept)
	emp2 := h.userWithRole("emp2", "employee", dept)
	u1, u2 := sortUserID(t, h, "emp1"), sortUserID(t, h, "emp2")

	// 同じ日時のお知らせ。n3 は 2 人あて、n4 はほかの人（emp2）だけあて、n5 は emp1 が読んだもの
	const at = "2026-09-01T00:00:00Z"
	add := func(title, severity string, users ...int64) int64 {
		id := sortExec(t, h, `INSERT INTO notification (kind, severity, title, created_at) VALUES ('system', ?, ?, ?)`, severity, title, at)
		for _, u := range users {
			sortExec(t, h, `INSERT INTO notification_recipient (notification_id, user_id) VALUES (?, ?)`, id, u)
		}
		return id
	}
	n1 := add("C 注意のお知らせ", "warn", u1)
	n2 := add("A 重要なお知らせ", "critical", u1)
	n3 := add("E みんなへのお知らせ", "info", u1, u2)
	n4 := add("B ほかの人へのお知らせ", "critical", u2)
	n5 := add("D 読んだお知らせ", "info", u1)
	sortExec(t, h, `UPDATE notification_recipient SET read_at = ? WHERE notification_id = ? AND user_id = ?`, at, n5, u1)

	for _, c := range []struct {
		query string
		want  []int64
	}{
		{"sort=title&order=asc", []int64{n2, n1, n5, n3}},
		{"sort=title&order=desc", []int64{n3, n5, n1, n2}},
		// 重要度（重要 → 注意 → お知らせ。同じ重要度は ID の順）
		{"sort=severity&order=asc", []int64{n2, n1, n3, n5}},
		{"sort=severity&order=desc", []int64{n5, n3, n1, n2}},
		// 未読を先に・既読を先に
		{"sort=read&order=asc", []int64{n1, n2, n3, n5}},
		{"sort=read&order=desc", []int64{n5, n3, n2, n1}},
	} {
		items, _ := sortList(t, emp1, "/api/notifications?"+c.query)
		sortExpectIDs(t, c.query, sortIDs(items), c.want)
	}

	// 同じ日時の 4 件を 1 ページ 2 件でめくる: どれもちょうど 1 回ずつ（ほかの人だけあての n4 は出ない）
	sortExpectIDs(t, "日時の古い順", sortPages(t, emp1, "/api/notifications?sort=created_at&order=asc", 2), []int64{n1, n2, n3, n5})
	sortExpectIDs(t, "日時の新しい順", sortPages(t, emp1, "/api/notifications?sort=created_at&order=desc", 2), []int64{n5, n3, n2, n1})
	sortExpectIDs(t, "いつもの並び順（新しい順）", sortPages(t, emp1, "/api/notifications", 2), []int64{n5, n3, n2, n1})
	// 宛先は並べ替えても変わらない: emp2 には自分あての 2 件だけ
	sortExpectIDs(t, "ほかの人（自分あてだけ）", sortPages(t, emp2, "/api/notifications?sort=severity&order=asc", 2), []int64{n4, n3})
	// 未読だけ + 並べ替え
	items, total := sortList(t, emp1, "/api/notifications?unread=true&sort=title&order=desc")
	if sortExpectIDs(t, "未読だけ", sortIDs(items), []int64{n3, n1, n2}); total != 3 {
		t.Errorf("未読だけの件数: %d", total)
	}

	sortExpect422(t, emp1, "/api/notifications?sort=user_id", "/api/notifications?sort=nr.read_at", "/api/notifications?sort=title&order=random")
}

// ---------------------------------------------------------------------------
// 期限
// ---------------------------------------------------------------------------

func TestDeadlineSortOverHTTP(t *testing.T) {
	oh := newOpsHarness(t)
	due := todayPlus(10)
	for _, name := range []string{"D号車", "B号車", "E号車", "A号車", "C号車"} {
		createdID(t, oh.admin.do("POST", "/api/vehicles", map[string]any{"name": name, "inspection_due_on": due}), "車")
	}
	if res := oh.admin.do("POST", "/api/deadlines/scan", map[string]any{}); res.status != http.StatusOK {
		t.Fatalf("期限を確かめられません: %d %s", res.status, res.errorMessage())
	}
	items, total := sortList(t, oh.admin, "/api/deadlines")
	if len(items) != 5 || total != 5 {
		t.Fatalf("同じ期限の車検が 5 件あるはず: %d 件（total %d）", len(items), total)
	}
	all := sortIDs(items)

	// 内容（件名）の順
	items, _ = sortList(t, oh.admin, "/api/deadlines?sort=title&order=asc")
	if got := sortField(items, "title"); got != "A号車,B号車,C号車,D号車,E号車" {
		t.Errorf("内容の順: %s", got)
	}
	byTitle := sortIDs(items)
	items, _ = sortList(t, oh.admin, "/api/deadlines?sort=title&order=desc")
	if got := sortField(items, "title"); got != "E号車,D号車,C号車,B号車,A号車" {
		t.Errorf("内容の逆の順: %s", got)
	}

	// 同じ期限の 5 件を 1 ページ 2 件でめくる（page・per_page を付けたときだけページに分ける）
	sortExpectIDs(t, "期限の早い順", sortPages(t, oh.admin, "/api/deadlines?sort=due_on&order=asc", 2), sortedIDs(all, false))
	sortExpectIDs(t, "期限の遅い順", sortPages(t, oh.admin, "/api/deadlines?sort=due_on&order=desc", 2), sortedIDs(all, true))
	sortExpectIDs(t, "いつもの並び順（期限の近い順）", sortPages(t, oh.admin, "/api/deadlines", 2), sortedIDs(all, false))
	// 閲覧専用の人も同じもの（車の期限）が同じ順に見える
	sortExpectIDs(t, "閲覧専用", sortPages(t, oh.viewer, "/api/deadlines?sort=title&order=asc", 2), byTitle)
	// 自分が担当のものだけ（車検には担当がいない）は、並べ替えても 0 件のまま
	if items, total := sortList(t, oh.emp, "/api/deadlines?mine=1&sort=title&order=asc"); len(items) != 0 || total != 0 {
		t.Errorf("自分が担当のものだけ: %d 件（total %d）", len(items), total)
	}

	// 知らない項目・向きは 422（一覧・出力とも）
	sortExpect422(t, oh.admin, "/api/deadlines?sort=i.id", "/api/deadlines?sort=recipient_roles", "/api/deadlines?sort=title&order=upward",
		"/api/deadlines/export?format=csv&sort=nope")
	// 出力（CSV）も画面と同じ並び順
	if got := sortCSVColumn(t, oh.admin, "/api/deadlines/export?format=csv&sort=title&order=desc", "内容"); got != "E号車,D号車,C号車,B号車,A号車" {
		t.Errorf("期限の一覧の出力の並び順: %s", got)
	}

	// 完了したもの（A・B）は「完了したもの」の一覧で並べ替えられ、まだ済んでいない一覧には出ない
	for _, id := range byTitle[:2] {
		if res := oh.admin.do("POST", fmt.Sprintf("/api/deadlines/%d/done", id), map[string]any{}); res.status != http.StatusOK {
			t.Fatalf("完了にできません: %d %s", res.status, res.errorMessage())
		}
	}
	items, _ = sortList(t, oh.admin, "/api/deadlines?status=done&sort=title&order=desc")
	if got := sortField(items, "title"); got != "B号車,A号車" {
		t.Errorf("完了したものの内容の逆の順: %s", got)
	}
	items, _ = sortList(t, oh.admin, "/api/deadlines?status=done&sort=completed_at&order=asc")
	if got := sortedIDs(sortIDs(items), false); !reflect.DeepEqual(got, sortedIDs(byTitle[:2], false)) {
		t.Errorf("完了した日時の順: %v", sortIDs(items))
	}
	items, _ = sortList(t, oh.admin, "/api/deadlines?sort=title&order=asc")
	if got := sortField(items, "title"); got != "C号車,D号車,E号車" {
		t.Errorf("まだ済んでいない期限: %s", got)
	}
}

// 期限の一覧を並べ替え・ページ送りしても、連携元ごとの範囲（ほかの部署の受注の納期は見えない）は変わらない。
func TestDeadlineSortKeepsSourceScopes(t *testing.T) {
	d := newDeptScope(t)
	expectOK(t, d.admin.do("POST", "/api/deadlines/scan", nil), "期限の見回り")

	plain, _ := sortList(t, d.tanaka, "/api/deadlines")
	want := sortedIDs(sortIDs(plain), false)
	if len(want) == 0 {
		t.Fatal("製造部の人に見える期限がありません")
	}
	for _, q := range []string{"sort=title&order=desc", "sort=source&order=asc", "sort=assignee&order=desc", "sort=due_on&order=asc", "sort=status&order=desc"} {
		if got := sortPages(t, d.tanaka, "/api/deadlines?"+q, 1); !reflect.DeepEqual(sortedIDs(got, false), want) {
			t.Errorf("%s: 並べ替えると見える期限が変わります: %v（%v のはず）", q, got, want)
		}
	}
	items, _ := sortList(t, d.tanaka, "/api/deadlines?sort=title&order=asc")
	if titles := sortField(items, "title"); strings.Contains(titles, d.no["orderSA2"]) || !strings.Contains(titles, d.no["orderSB2"]) {
		t.Errorf("並べ替えた期限の一覧にほかの部署の受注が出る（または自部署の受注が出ない）: %s", titles)
	}
	// 管理者（全社）には両方の部署の受注の期限が出る
	items, _ = sortList(t, d.admin, "/api/deadlines?sort=title&order=asc")
	if titles := sortField(items, "title"); !strings.Contains(titles, d.no["orderSA2"]) || !strings.Contains(titles, d.no["orderSB2"]) {
		t.Errorf("管理者の期限の一覧: %s", titles)
	}
	// 出力も同じ範囲
	body := string(d.tanaka.export("/api/deadlines/export?format=csv&sort=title&order=desc").body)
	if strings.Contains(body, d.no["orderSA2"]) || !strings.Contains(body, d.no["orderSB2"]) {
		t.Errorf("並べ替えた期限の一覧の出力にほかの部署の受注が出ます:\n%s", body)
	}
}

// ---------------------------------------------------------------------------
// 在庫（入出庫・引当・棚卸の調整）
// ---------------------------------------------------------------------------

func TestStockListSortOverHTTP(t *testing.T) {
	oh := newOpsHarness(t)
	plate := createdID(t, oh.admin.do("POST", "/api/items", map[string]any{"name": "鋼板", "unit": "枚", "unit_cost": 1500}), "品目")
	bolt := createdID(t, oh.admin.do("POST", "/api/items", map[string]any{"name": "ボルト", "unit": "本", "unit_cost": 20}), "品目")

	// 同じ日・同じ記録日時の入庫 5 件（数量はばらばら）と、ほかの品目の入庫 1 件
	const on, at = "2026-09-03", "2026-09-03T00:00:00Z"
	var plateMoves []int64
	for _, q := range []int{3000, 1000, 5000, 2000, 4000} {
		plateMoves = append(plateMoves, sortExec(t, oh.harness,
			`INSERT INTO stock_move (item_id, moved_on, kind, quantity_milli, created_at) VALUES (?, ?, 'receive', ?, ?)`, plate, on, q, at))
	}
	boltMove := sortExec(t, oh.harness,
		`INSERT INTO stock_move (item_id, moved_on, kind, quantity_milli, created_at) VALUES (?, ?, 'receive', 9000, ?)`, bolt, on, at)
	base := fmt.Sprintf("/api/stock/moves?item_id=%d", plate)

	items, _ := sortList(t, oh.viewer, base+"&sort=quantity&order=asc")
	if got := sortField(items, "quantity_milli"); got != "1000,2000,3000,4000,5000" {
		t.Errorf("数量の小さい順: %s", got)
	}
	items, _ = sortList(t, oh.viewer, base+"&sort=quantity&order=desc")
	if got := sortField(items, "quantity_milli"); got != "5000,4000,3000,2000,1000" {
		t.Errorf("数量の大きい順: %s", got)
	}

	// 同じ日の 5 件を 1 ページ 2 件でめくる: どれもちょうど 1 回ずつ、ID の順（ほかの品目の記録は出ない）
	sortExpectIDs(t, "日付の早い順", sortPages(t, oh.viewer, base+"&sort=moved_on&order=asc", 2), sortedIDs(plateMoves, false))
	sortExpectIDs(t, "日付の遅い順", sortPages(t, oh.viewer, base+"&sort=moved_on&order=desc", 2), sortedIDs(plateMoves, true))
	sortExpectIDs(t, "いつもの並び順（新しい順）", sortPages(t, oh.viewer, base, 2), sortedIDs(plateMoves, true))
	// 品目を指定しなければ両方の品目（品名の順: ボルト → 鋼板。同じ品目は ID の順）
	sortExpectIDs(t, "品名の順", sortPages(t, oh.viewer, "/api/stock/moves?sort=item&order=asc", 2),
		append([]int64{boltMove}, sortedIDs(plateMoves, false)...))

	// 知らない項目・向きは 422（一覧・出力とも）
	sortExpect422(t, oh.viewer, base+"&sort=m.id", base+"&sort=quantity_milli", base+"&sort=quantity&order=big",
		fmt.Sprintf("/api/stock/moves/export?format=csv&item_id=%d&sort=nope", plate))
	// 出力（CSV）も画面と同じ並び順
	if got := sortCSVColumn(t, oh.viewer, fmt.Sprintf("/api/stock/moves/export?format=csv&item_id=%d&sort=quantity&order=desc", plate), "数量"); got != "5,4,3,2,1" {
		t.Errorf("入出庫の記録の出力の並び順: %s", got)
	}

	// 棚卸の調整: 差の順・状態の順（承認待ち → 差戻し → 反映済み）・いつもの並び順（新しい順）
	adminID := sortUserID(t, oh.harness, "admin")
	adjust := func(counted, system int, status string) int64 {
		return sortExec(t, oh.harness, `INSERT INTO stock_adjustment (item_id, counted_milli, system_milli, counted_on, reason, status, requested_by, created_at)
            VALUES (?, ?, ?, ?, '数え直し', ?, ?, ?)`, plate, counted, system, on, status, adminID, at)
	}
	a1 := adjust(5000, 3000, "pending")
	a2 := adjust(1000, 3000, "applied")
	a3 := adjust(3500, 3000, "returned")
	for _, c := range []struct {
		query string
		want  []int64
	}{
		{"?sort=diff&order=asc", []int64{a2, a3, a1}},
		{"?sort=status&order=asc", []int64{a1, a3, a2}},
		{"", []int64{a3, a2, a1}},
	} {
		items, _ := sortList(t, oh.viewer, "/api/stock/adjustments"+c.query)
		sortExpectIDs(t, "棚卸の調整"+c.query, sortIDs(items), c.want)
	}

	// 引当: 数量の順・いつもの並び順（引当中を先に・新しい順）
	alloc := func(q int, status string) int64 {
		return sortExec(t, oh.harness, `INSERT INTO stock_allocation (item_id, quantity_milli, status, created_at, updated_at) VALUES (?, ?, ?, ?, ?)`,
			plate, q, status, at, at)
	}
	l1 := alloc(2000, "active")
	l2 := alloc(1000, "released")
	l3 := alloc(3000, "active")
	for _, c := range []struct {
		query string
		want  []int64
	}{
		{"&sort=quantity&order=asc", []int64{l2, l1, l3}},
		{"&sort=status&order=desc", []int64{l2, l3, l1}},
		{"", []int64{l3, l1, l2}},
	} {
		items, _ := sortList(t, oh.viewer, fmt.Sprintf("/api/stock/allocations?item_id=%d%s", plate, c.query))
		sortExpectIDs(t, "引当"+c.query, sortIDs(items), c.want)
	}

	sortExpect422(t, oh.viewer, "/api/stock/allocations?sort=a.id", "/api/stock/adjustments?sort=reason", "/api/stock/adjustments?sort=diff&order=large")
}

// ---------------------------------------------------------------------------
// ユーザー・休暇の申請・備品の貸出・作業時間の記録
// ---------------------------------------------------------------------------

func TestMoreListSortsOverHTTP(t *testing.T) {
	oh := newOpsHarness(t)
	if _, err := modules.Enable(context.Background(), oh.db, modules.Leave, true, nil); err != nil {
		t.Fatal(err)
	}

	// ユーザー: ログイン ID の順・逆の順。社員とひも付いていない人（管理者）は、社員の列ではどちらの向きでも最後
	for _, c := range []struct{ query, want string }{
		{"", "admin,boss,emp,other,view"},
		{"?sort=login_id&order=desc", "view,other,emp,boss,admin"},
	} {
		items, _ := sortList(t, oh.admin, "/api/users"+c.query)
		if got := sortField(items, "login_id"); got != c.want {
			t.Errorf("ユーザー%s: %s（%s のはず）", c.query, got, c.want)
		}
	}
	for _, order := range []string{"asc", "desc"} {
		items, _ := sortList(t, oh.admin, "/api/users?sort=employee&order="+order)
		if got := sortField(items, "login_id"); !strings.HasSuffix(got, ",admin") {
			t.Errorf("社員の列の%s: 社員とひも付いていない人が最後ではありません: %s", order, got)
		}
	}

	// 許可リストの項目なら並べ替えられる（200）
	for _, p := range []string{"/api/users?sort=last_login_at&order=desc", "/api/leave/requests?sort=start_date&order=desc",
		"/api/leave/requests?sort=type", "/api/equipment-loans?sort=lent_on&order=asc", "/api/equipment-loans?sort=borrower&order=desc",
		"/api/projects/1/work-logs?sort=minutes&order=desc"} {
		sortList(t, oh.admin, p)
	}
	for _, p := range []string{"/api/work-logs?sort=work_date&order=asc", "/api/work-logs?sort=project&order=desc"} {
		sortList(t, oh.emp, p)
	}
	// 知らない項目・向きは 422（一覧・出力とも）
	sortExpect422(t, oh.admin, "/api/users?sort=password_hash", "/api/users?sort=login_id&order=reverse",
		"/api/leave/requests?sort=r.id", "/api/equipment-loans?sort=q.code", "/api/equipment-loans/export?format=csv&sort=nope",
		"/api/projects/1/work-logs?sort=w.id")
	sortExpect422(t, oh.emp, "/api/work-logs?sort=rate", "/api/work-logs/export?format=csv&sort=nope")
}
