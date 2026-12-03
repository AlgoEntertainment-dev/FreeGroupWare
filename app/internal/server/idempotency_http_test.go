package server_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"gyomu/app/internal/approval"
	"gyomu/app/internal/modules"
	"gyomu/app/internal/store"
	"gyomu/app/internal/testfixture"
	"gyomu/app/internal/timeutil"
)

// 二重処理の防止を HTTP で確かめる。
//
//   - 登録: 同じ識別子を 2 回 → 1 件（2 回目は X-Gyomu-Replay）。同じ識別子を同時に → 1 件。
//     別の人が同じ識別子 → 断る（409 request_key_other_user）
//   - 請求書の再発行: 同じ識別子では回数を増やさない。読み込んだときの版を確かめる
//   - 状態を変える操作（承認・発行・申請）: 同じ識別子の押し直しは成功で、2 回目の効果は無い
//   - 画面からの変更・状態の変更は版（version）を必ず送る（0 は断る）
//   - 問い合わせ番号（X-Client-Request-Id）は応答に返し、操作履歴で探せる。別のタブで利用者が変わったら断る

// ---------------------------------------------------------------------------
// 補助
// ---------------------------------------------------------------------------

// sent は要求の結果（応答のヘッダつき）。ゴルーチンから使えるよう、失敗は t.Fatal にせず err で返す。
type sent struct {
	status int
	body   []byte
	header http.Header
	err    error
}

func (s sent) response() response { return response{status: s.status, body: s.body} }

// replay は「前の送信の結果を返した」応答か。
func (s sent) replay() bool { return s.header.Get("X-Gyomu-Replay") == "1" }

// send は JSON の要求を送る（headers で画面が付けるヘッダを足せる）。
func (c *client) send(method, path string, body any, headers map[string]string) sent {
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return sent{err: err}
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, c.ts.URL+path, reader)
	if err != nil {
		return sent{err: err}
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	return c.roundTrip(req, headers)
}

func (c *client) roundTrip(req *http.Request, headers map[string]string) sent {
	req.Header.Set("Origin", c.ts.URL)
	for _, ck := range c.http.Jar.Cookies(req.URL) {
		if ck.Name == "gyomu_csrf" {
			req.Header.Set("X-CSRF-Token", ck.Value)
		}
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return sent{err: err}
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(resp.Body)
	return sent{status: resp.StatusCode, body: raw, header: resp.Header, err: err}
}

// sendUpload は添付ファイルを、送信の識別子つきで送る（画面と同じ multipart）。
func (c *client) sendUpload(ownerType string, ownerID int64, fileName string, content []byte, key string) sent {
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	_ = mw.WriteField("owner_type", ownerType)
	_ = mw.WriteField("owner_id", fmt.Sprint(ownerID))
	_ = mw.WriteField("request_key", key)
	part, err := mw.CreateFormFile("file", fileName)
	if err != nil {
		return sent{err: err}
	}
	if _, err := part.Write(content); err != nil {
		return sent{err: err}
	}
	if err := mw.Close(); err != nil {
		return sent{err: err}
	}
	req, err := http.NewRequest("POST", c.ts.URL+"/api/attachments", &body)
	if err != nil {
		return sent{err: err}
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	return c.roundTrip(req, nil)
}

// docVersion は、画面と同じく詳しい画面（GET path）を読み、読み込んだときの版（version）を返す。
func docVersion(t *testing.T, c *client, path string) int {
	t.Helper()
	res := c.do("GET", path, nil)
	if res.status != http.StatusOK {
		t.Fatalf("%s を開けません: %d %s", path, res.status, res.errorMessage())
	}
	var v struct {
		Version int `json:"version"`
	}
	res.decode(t, &v)
	if v.Version <= 0 {
		t.Fatalf("%s に版がありません: %s", path, res.body)
	}
	return v.Version
}

// approvalVersion は申請のいまの版を返す（承認する人が画面で読み込んだときの版の代わり）。
func approvalVersion(t *testing.T, db *store.DB, id int64) int {
	t.Helper()
	var v int
	if err := db.Read().QueryRowContext(context.Background(), `SELECT version FROM approval_request WHERE id = ?`, id).Scan(&v); err != nil {
		t.Fatalf("申請 %d の版を読めません: %v", id, err)
	}
	return v
}

// sentID は登録の応答の ID（{"id": …} か、代理承認の {"item": {"id": …}}）を返す。
func sentID(t *testing.T, s sent, what string) int64 {
	t.Helper()
	if s.err != nil {
		t.Fatalf("%s: 送れません: %v", what, s.err)
	}
	if s.status != http.StatusCreated {
		t.Fatalf("%s: %d %s", what, s.status, s.response().errorMessage())
	}
	var out struct {
		ID   int64 `json:"id"`
		Item struct {
			ID int64 `json:"id"`
		} `json:"item"`
	}
	if err := json.Unmarshal(s.body, &out); err != nil {
		t.Fatalf("%s: 応答を読めません: %v %s", what, err, s.body)
	}
	if out.ID != 0 {
		return out.ID
	}
	return out.Item.ID
}

func countRows(t *testing.T, db *store.DB, query string, args ...any) int {
	t.Helper()
	var n int
	if err := db.Read().QueryRowContext(context.Background(), query, args...).Scan(&n); err != nil {
		t.Fatalf("数えられません: %v\n%s", err, query)
	}
	return n
}

// burst は同じ要求を n 本同時に送る（二度押し・時間切れのあとの押し直しが重なったとき）。
func burst(n int, send func() sent) []sent {
	out := make([]sent, n)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			out[i] = send()
		}(i)
	}
	close(start)
	wg.Wait()
	return out
}

func userID(t *testing.T, c *client) int64 {
	t.Helper()
	var boot struct {
		User struct {
			ID int64 `json:"id"`
		} `json:"user"`
	}
	c.do("GET", "/api/bootstrap", nil).decode(t, &boot)
	if boot.User.ID == 0 {
		t.Fatal("ログインしている人が分かりません")
	}
	return boot.User.ID
}

func leaveTypeID(t *testing.T, c *client, code string) int64 {
	t.Helper()
	var types struct {
		Items []struct {
			ID   int64  `json:"id"`
			Code string `json:"code"`
		} `json:"items"`
	}
	c.do("GET", "/api/leave/types", nil).decode(t, &types)
	for _, ty := range types.Items {
		if ty.Code == code {
			return ty.ID
		}
	}
	t.Fatalf("休暇の種類 %s がありません", code)
	return 0
}

// idemEnv は、管理者 2 人（別の人の識別子を確かめる）と、登録に使う機能をそろえた環境。
type idemEnv struct {
	*harness
	admin, admin2     *client
	adminID, admin2ID int64
	empID, customerID int64
}

func newIdemEnv(t *testing.T) *idemEnv {
	t.Helper()
	h := newHarness(t)
	h.setup()
	ctx := context.Background()
	for _, m := range []string{modules.Customer, modules.Quote, modules.Order, modules.Delivery, modules.Invoice, modules.Sales,
		modules.Schedule, modules.Room, modules.Board, modules.Project, modules.Process, modules.Inventory,
		modules.Equipment, modules.Vehicle, modules.Leave, modules.Expense} {
		if _, err := modules.Enable(ctx, h.db, m, true, nil); err != nil {
			t.Fatalf("モジュール %s を有効にできません: %v", m, err)
		}
	}
	dept := testfixture.Department(t, h.db, "D1", "総務部", 0)
	e := &idemEnv{harness: h}
	e.empID = testfixture.Employee(t, h.db, "E001", "佐藤", "花子", dept)
	e.admin2ID = testfixture.User(t, h.db, "admin2", "鈴木 次郎", testfixture.Employee(t, h.db, "E002", "鈴木", "次郎", dept), "admin")
	e.admin = h.login("admin", adminPassword)
	e.admin2 = h.login("admin2", testfixture.TestPassword)
	e.adminID = userID(t, e.admin)
	e.customerID = scopeID(t, e.admin.do("POST", "/api/customers", customerBody("二重確認商事株式会社", true)), "お客様を登録")
	return e
}

// issuedInvoice は、見積 → 確定 → 受注 → 納品 → 請求書（作成中）を作り、請求書の番号を返す。
func (e *idemEnv) draftInvoice(t *testing.T) int64 {
	t.Helper()
	a := e.admin
	q := scopeID(t, a.do("POST", "/api/quotes", map[string]any{"customer_id": e.customerID, "subject": "再発行の確認",
		"quoted_on": "2026-09-01", "lines": lineBody("据え付け工事", 1, 50000)}), "見積を作成")
	expectOK(t, a.do("POST", fmt.Sprintf("/api/quotes/%d/confirm", q),
		map[string]any{"version": docVersion(t, a, fmt.Sprintf("/api/quotes/%d", q))}), "見積を確定")
	order := scopeID(t, a.do("POST", fmt.Sprintf("/api/quotes/%d/convert", q), map[string]any{
		"ordered_on": "2026-09-01", "due_on": "2026-09-30"}), "受注にする")
	del := deliver(t, a, order, 0)
	return scopeID(t, a.do("POST", "/api/invoices", map[string]any{"customer_id": e.customerID, "invoiced_on": "2026-09-03",
		"delivery_line_ids": deliveryLines(t, a, e.customerID, del)}), "請求書を作成")
}

// ---------------------------------------------------------------------------
// 登録（これまで守られていなかった登録を含む）
// ---------------------------------------------------------------------------

func TestCreatesWithSameRequestKeyAreRegisteredOnce(t *testing.T) {
	e := newIdemEnv(t)
	a := e.admin
	projectID := createdID(t, a.do("POST", "/api/projects", map[string]any{"name": "工程を足す案件"}), "案件")
	equipmentID := createdID(t, a.do("POST", "/api/equipment", map[string]any{"name": "点検する備品"}), "備品")
	annual := leaveTypeID(t, a, "annual")

	cases := []struct {
		name   string
		path   string
		body   func(key string, n int) map[string]any
		upload bool
		count  string
		args   []any
	}{
		{name: "承認ルート", path: "/api/approval-routes", body: func(key string, n int) map[string]any {
			return map[string]any{"target_type": "quote_confirm", "name": fmt.Sprintf("二重確認ルート%d", n), "priority": 100 + n,
				"condition_json": "", "is_active": true, "steps": []map[string]any{{"approver_kind": approval.ApproverManager, "required_approvals": 1}},
				"request_key": key}
		}, count: `SELECT COUNT(*) FROM approval_route WHERE name LIKE '二重確認ルート%'`},
		{name: "添付ファイル", upload: true,
			count: `SELECT COUNT(*) FROM attachment WHERE owner_type = 'customer' AND deleted_at IS NULL`},
		{name: "先方の担当者", path: fmt.Sprintf("/api/customers/%d/contacts", e.customerID), body: func(key string, n int) map[string]any {
			return map[string]any{"name": fmt.Sprintf("担当 %d", n), "request_key": key}
		}, count: `SELECT COUNT(*) FROM customer_contact WHERE customer_id = ? AND deleted_at IS NULL`, args: []any{e.customerID}},
		{name: "対応履歴", path: fmt.Sprintf("/api/customers/%d/activities", e.customerID), body: func(key string, n int) map[string]any {
			return map[string]any{"occurred_on": todayPlus(0), "kind": "call", "summary": fmt.Sprintf("電話で確認 %d", n), "request_key": key}
		}, count: `SELECT COUNT(*) FROM customer_activity WHERE customer_id = ?`, args: []any{e.customerID}},
		{name: "休暇の種類", path: "/api/leave/types", body: func(key string, n int) map[string]any {
			return map[string]any{"name": fmt.Sprintf("特別休暇%d", n), "paid": true, "uses_balance": false, "allow_half": false,
				"sort_order": 50, "is_active": true, "request_key": key}
		}, count: `SELECT COUNT(*) FROM leave_type WHERE name LIKE '特別休暇%'`},
		{name: "休暇の付与", path: "/api/leave/grants", body: func(key string, n int) map[string]any {
			return map[string]any{"employee_id": e.empID, "type_id": annual, "granted_on": fmt.Sprintf("2026-04-%02d", n),
				"days_milli": 1000, "source": "manual", "request_key": key}
		}, count: `SELECT COUNT(*) FROM leave_grant WHERE employee_id = ?`, args: []any{e.empID}},
		{name: "予定", path: "/api/schedule/events", body: func(key string, n int) map[string]any {
			return map[string]any{"title": fmt.Sprintf("二重確認の打合せ%d", n), "start_date": todayPlus(n), "start_time": "10:00",
				"end_date": todayPlus(n), "end_time": "11:00", "scope": "company", "request_key": key}
		}, count: `SELECT COUNT(*) FROM schedule_event WHERE title LIKE '二重確認の打合せ%' AND deleted_at IS NULL`},
		{name: "部屋", path: "/api/rooms", body: func(key string, n int) map[string]any {
			return map[string]any{"name": fmt.Sprintf("会議室%d", n), "capacity": 6, "request_key": key}
		}, count: `SELECT COUNT(*) FROM room WHERE name LIKE '会議室%' AND deleted_at IS NULL`},
		{name: "掲示板の投稿", path: "/api/board/posts", body: func(key string, n int) map[string]any {
			return map[string]any{"title": fmt.Sprintf("お知らせ%d", n), "body": "本文です。", "category": "info", "request_key": key}
		}, count: `SELECT COUNT(*) FROM board_post WHERE title LIKE 'お知らせ%' AND deleted_at IS NULL`},
		{name: "案件", path: "/api/projects", body: func(key string, n int) map[string]any {
			return map[string]any{"name": fmt.Sprintf("二重確認案件%d", n), "request_key": key}
		}, count: `SELECT COUNT(*) FROM project WHERE name LIKE '二重確認案件%' AND deleted_at IS NULL`},
		{name: "工程", path: fmt.Sprintf("/api/projects/%d/tasks", projectID), body: func(key string, n int) map[string]any {
			return map[string]any{"name": fmt.Sprintf("工程%d", n), "planned_start_on": todayPlus(0), "planned_end_on": todayPlus(5), "request_key": key}
		}, count: `SELECT COUNT(*) FROM process_task WHERE project_id = ? AND deleted_at IS NULL`, args: []any{projectID}},
		{name: "品目（コードは採番）", path: "/api/items", body: func(key string, n int) map[string]any {
			return map[string]any{"name": fmt.Sprintf("ねじ%d", n), "request_key": key}
		}, count: `SELECT COUNT(*) FROM item WHERE name LIKE 'ねじ%' AND deleted_at IS NULL`},
		{name: "備品（コードは採番）", path: "/api/equipment", body: func(key string, n int) map[string]any {
			return map[string]any{"name": fmt.Sprintf("プロジェクター%d", n), "request_key": key}
		}, count: `SELECT COUNT(*) FROM equipment WHERE name LIKE 'プロジェクター%' AND deleted_at IS NULL`},
		{name: "備品の点検", path: fmt.Sprintf("/api/equipment/%d/inspections", equipmentID), body: func(key string, n int) map[string]any {
			return map[string]any{"inspected_on": todayPlus(0), "result": "ok", "note": fmt.Sprintf("点検 %d", n), "request_key": key}
		}, count: `SELECT COUNT(*) FROM equipment_inspection WHERE equipment_id = ?`, args: []any{equipmentID}},
		{name: "車", path: "/api/vehicles", body: func(key string, n int) map[string]any {
			return map[string]any{"name": fmt.Sprintf("営業車%d", n), "request_key": key}
		}, count: `SELECT COUNT(*) FROM vehicle WHERE name LIKE '営業車%' AND deleted_at IS NULL`},
		{name: "代理承認", path: "/api/approval-delegations", body: func(key string, n int) map[string]any {
			return map[string]any{"to_user_id": e.admin2ID, "starts_on": todayPlus(10 * n), "ends_on": todayPlus(10*n + 3),
				"reason": "出張のため", "request_key": key}
		}, count: `SELECT COUNT(*) FROM approval_delegation WHERE from_user_id = ?`, args: []any{e.adminID}},
	}

	for i, tc := range cases {
		post := func(c *client, key string, n int) sent {
			if tc.upload {
				return c.sendUpload("customer", e.customerID, fmt.Sprintf("注文書%d.pdf", n), []byte(fmt.Sprintf("%%PDF-1.7\n%% 注文書 %d の中身\n", n)), key)
			}
			return c.send("POST", tc.path, tc.body(key, n), nil)
		}
		before := countRows(t, e.db, tc.count, tc.args...)

		// 同じ識別子を 2 回（時間切れのあとの押し直し）→ 1 件だけ。2 回目は前の結果を「押し直し」の印つきで返す
		key1 := fmt.Sprintf("idem-%02d-first-000001", i)
		first := post(a, key1, 1)
		id1 := sentID(t, first, tc.name+"（1 回目）")
		if first.replay() {
			t.Errorf("%s: 1 回目なのに押し直しの印が付いています", tc.name)
		}
		second := post(a, key1, 1)
		if id2 := sentID(t, second, tc.name+"（同じ識別子の 2 回目）"); id2 != id1 || !second.replay() {
			t.Errorf("%s: 2 回目の応答 id=%d（1 回目 %d）replay=%v", tc.name, id2, id1, second.replay())
		}
		if n := countRows(t, e.db, tc.count, tc.args...); n != before+1 {
			t.Errorf("%s: 同じ識別子で 2 回送ったあとの件数 %d（%d のはず）", tc.name, n, before+1)
		}

		// 同じ識別子を同時に 6 本 → 1 件だけ。どれも成功で、同じものを返す
		key2 := fmt.Sprintf("idem-%02d-burst-000002", i)
		results := burst(6, func() sent { return post(a, key2, 2) })
		ids, replays := map[int64]bool{}, 0
		for _, r := range results {
			ids[sentID(t, r, tc.name+"（同時）")] = true
			if r.replay() {
				replays++
			}
		}
		if len(ids) != 1 || replays != len(results)-1 {
			t.Errorf("%s: 同時に送った結果 id=%v・押し直し %d 本（%d 本のはず）", tc.name, ids, replays, len(results)-1)
		}
		if n := countRows(t, e.db, tc.count, tc.args...); n != before+2 {
			t.Errorf("%s: 同時に送ったあとの件数 %d（%d のはず）", tc.name, n, before+2)
		}

		// 別の人が同じ識別子を送ってきたら断る（ほかの人の登録の結果を返さない。新しくも作らない）
		other := post(e.admin2, key1, 3)
		if other.status != http.StatusConflict || errorCode(t, other.response()) != "request_key_other_user" {
			t.Errorf("%s: 別の人の同じ識別子: %d %s", tc.name, other.status, other.body)
		}
		if n := countRows(t, e.db, tc.count, tc.args...); n != before+2 {
			t.Errorf("%s: 別の人の送信のあとの件数 %d（%d のはず）", tc.name, n, before+2)
		}
	}
}

// ---------------------------------------------------------------------------
// 請求書の発行・再発行
// ---------------------------------------------------------------------------

func TestInvoiceIssueAndReissueCountOncePerRequestKey(t *testing.T) {
	e := newIdemEnv(t)
	a := e.admin
	inv := e.draftInvoice(t)
	path := fmt.Sprintf("/api/invoices/%d", inv)
	issueCount := func() int { return countRows(t, e.db, `SELECT issue_count FROM invoice WHERE id = ?`, inv) }

	// 発行: 同じ識別子の押し直しは「発行済み」と断らずに成功で返す。識別子の無い押し直しは、これまでどおり断る
	issue := map[string]any{"version": docVersion(t, a, path), "request_key": "issue-key-00000001"}
	if r := a.send("POST", path+"/issue", issue, nil); r.status != http.StatusOK || r.replay() {
		t.Fatalf("発行: %d replay=%v %s", r.status, r.replay(), r.body)
	}
	if r := a.send("POST", path+"/issue", issue, nil); r.status != http.StatusOK || !r.replay() {
		t.Fatalf("同じ識別子の発行の押し直し: %d replay=%v %s", r.status, r.replay(), r.body)
	}
	if r := a.send("POST", path+"/issue", map[string]any{"version": issue["version"]}, nil); r.status != http.StatusConflict {
		t.Errorf("識別子の無い発行の押し直しが断られません: %d", r.status)
	}
	if n := countRows(t, e.db, `SELECT COUNT(*) FROM invoice_issue_log WHERE invoice_id = ? AND action = 'issue'`, inv); n != 1 || issueCount() != 1 {
		t.Fatalf("発行の記録 %d 件・回数 %d（1 のはず）", n, issueCount())
	}

	// 再発行: 版が無い・古いものは断る
	if r := a.send("POST", path+"/reissue", map[string]any{"reason": "紛失"}, nil); r.status != http.StatusBadRequest || errorCode(t, r.response()) != "version_required" {
		t.Errorf("版の無い再発行: %d %s", r.status, r.body)
	}
	v := docVersion(t, a, path)
	if r := a.send("POST", path+"/reissue", map[string]any{"reason": "紛失", "version": v - 1}, nil); r.status != http.StatusConflict {
		t.Errorf("古い版の再発行: %d %s", r.status, r.body)
	}
	if issueCount() != 1 {
		t.Fatalf("断った再発行で回数が %d になりました", issueCount())
	}

	// 同じ識別子を 2 回 → 回数は 1 つだけ増える
	body := map[string]any{"reason": "紛失", "version": v, "request_key": "reissue-key-000001"}
	if r := a.send("POST", path+"/reissue", body, nil); r.status != http.StatusOK || r.replay() {
		t.Fatalf("再発行: %d %s", r.status, r.body)
	}
	if r := a.send("POST", path+"/reissue", body, nil); r.status != http.StatusOK || !r.replay() {
		t.Fatalf("同じ識別子の再発行の押し直し: %d replay=%v %s", r.status, r.replay(), r.body)
	}
	if issueCount() != 2 {
		t.Fatalf("同じ識別子で 2 回送った再発行の回数 %d（2 のはず）", issueCount())
	}

	// 同じ識別子を同時に 5 本 → 1 回だけ
	v = docVersion(t, a, path)
	results := burst(5, func() sent {
		return a.send("POST", path+"/reissue", map[string]any{"reason": "もう一度", "version": v, "request_key": "reissue-key-000002"}, nil)
	})
	replays := 0
	for _, r := range results {
		if r.err != nil || r.status != http.StatusOK {
			t.Fatalf("同時の再発行: %v %d %s", r.err, r.status, r.body)
		}
		if r.replay() {
			replays++
		}
	}
	if issueCount() != 3 || replays != 4 {
		t.Errorf("同時の再発行の回数 %d（3 のはず）・押し直し %d 本（4 本のはず）", issueCount(), replays)
	}

	// 別の人が同じ識別子 → 断る。識別子の無い押し直し（古い画面）は版で断られる
	if r := e.admin2.send("POST", path+"/reissue", body, nil); r.status != http.StatusConflict || errorCode(t, r.response()) != "request_key_other_user" {
		t.Errorf("別の人の同じ識別子の再発行: %d %s", r.status, r.body)
	}
	if r := a.send("POST", path+"/reissue", map[string]any{"reason": "紛失", "version": v}, nil); r.status != http.StatusConflict {
		t.Errorf("識別子の無い再発行の押し直しが断られません: %d", r.status)
	}
	if issueCount() != 3 {
		t.Errorf("断った再発行のあとの回数 %d（3 のはず）", issueCount())
	}
}

// ---------------------------------------------------------------------------
// 状態を変える操作の押し直し
// ---------------------------------------------------------------------------

func TestApprovalActReplayIsSuccessWithoutSecondEffect(t *testing.T) {
	e := newIdemEnv(t)
	if _, err := e.db.Write().ExecContext(context.Background(), `
        INSERT INTO approval_target_type (code, module_id, name, description, enabled, sort_order, created_at, updated_at)
        VALUES ('test_generic', 'core', 'テスト用の申請', '', 1, 999, '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	testfixture.Route(t, e.db, "test_generic", "通常", 100, "",
		testfixture.RouteStep{StepNo: 1, ApproverKind: approval.ApproverUser, ApproverUserID: e.admin2ID})
	id := createdID(t, e.admin.do("POST", "/api/approvals", map[string]any{"target_type": "test_generic", "target_id": 1,
		"title": "二重承認の確認", "amount": 1000}), "申請")
	act := fmt.Sprintf("/api/approvals/%d/act", id)
	approves := func() int {
		return countRows(t, e.db, `SELECT COUNT(*) FROM approval_action WHERE request_id = ? AND action = 'approve'`, id)
	}

	// 版の無い承認は断る（ほかの人の操作を確かめずに上書きしない）
	if r := e.admin2.send("POST", act, map[string]any{"action": "approve"}, nil); r.status != http.StatusBadRequest || errorCode(t, r.response()) != "version_required" {
		t.Fatalf("版の無い承認: %d %s", r.status, r.body)
	}
	body := map[string]any{"action": "approve", "comment": "確認しました", "version": approvalVersion(t, e.db, id), "request_key": "approve-key-000001"}
	if r := e.admin2.send("POST", act, body, nil); r.status != http.StatusOK || r.replay() {
		t.Fatalf("承認: %d %s", r.status, r.body)
	}
	// 応答が届かずに同じボタンを押し直した → 成功（押し直しの印つき）で、承認は 1 回だけ
	r := e.admin2.send("POST", act, body, nil)
	if r.status != http.StatusOK || !r.replay() {
		t.Fatalf("承認の押し直し: %d replay=%v %s", r.status, r.replay(), r.body)
	}
	var after struct {
		Status string `json:"status"`
	}
	r.response().decode(t, &after)
	if after.Status != approval.StatusApproved || approves() != 1 {
		t.Errorf("押し直しのあと: 状態 %s・承認の記録 %d 件（1 件のはず）", after.Status, approves())
	}
	// 別の人が同じ識別子 → 断る
	if r := e.admin.send("POST", act, body, nil); r.status != http.StatusConflict || errorCode(t, r.response()) != "request_key_other_user" {
		t.Errorf("別の人の同じ識別子の承認: %d %s", r.status, r.body)
	}
	// 識別子を変えた押し直し（別の画面から）は、これまでどおり版で断られる。二重には承認しない
	fresh := map[string]any{"action": "approve", "version": body["version"], "request_key": "approve-key-000002"}
	if r := e.admin2.send("POST", act, fresh, nil); r.status != http.StatusConflict {
		t.Errorf("別の識別子の承認の押し直しが断られません: %d %s", r.status, r.body)
	}
	if approves() != 1 {
		t.Errorf("承認の記録 %d 件（1 件のはず）", approves())
	}
}

func TestExpenseSubmitReplayIsSuccess(t *testing.T) {
	e := newIdemEnv(t)
	testfixture.User(t, e.db, "hanako", "佐藤 花子", e.empID, "employee")
	testfixture.Route(t, e.db, "expense_request", "経費", 100, "",
		testfixture.RouteStep{StepNo: 1, ApproverKind: approval.ApproverUser, ApproverUserID: e.admin2ID})
	emp := e.login("hanako", testfixture.TestPassword)
	id := createdID(t, emp.do("POST", "/api/expenses", map[string]any{"title": "交通費", "request_key": "expense-create-0001",
		"lines": []map[string]any{{"spent_on": todayPlus(-1), "category": "transport", "description": "電車", "amount": 1200, "tax_rate": 10}}}), "経費")
	submit := fmt.Sprintf("/api/expenses/%d/submit", id)
	key := map[string]any{"request_key": "expense-submit-0001"}

	var first, again struct {
		Approved bool `json:"approved"`
	}
	r := emp.send("POST", submit, key, nil)
	if r.status != http.StatusOK || r.replay() {
		t.Fatalf("経費の申請: %d %s", r.status, r.body)
	}
	r.response().decode(t, &first)
	r = emp.send("POST", submit, key, nil)
	if r.status != http.StatusOK || !r.replay() {
		t.Fatalf("経費の申請の押し直し: %d replay=%v %s", r.status, r.replay(), r.body)
	}
	r.response().decode(t, &again)
	if first.Approved != again.Approved {
		t.Errorf("押し直しの応答の「精算待ちか」が 1 回目と違います: %v / %v", first.Approved, again.Approved)
	}
	// 識別子の無い押し直し（古い画面・スクリプト）は、これまでどおり状態で断られる
	if r := emp.send("POST", submit, map[string]any{}, nil); r.status != http.StatusConflict {
		t.Errorf("識別子の無い経費の申請の押し直しが断られません: %d", r.status)
	}
}

// ---------------------------------------------------------------------------
// 版（version）を必ず送る
// ---------------------------------------------------------------------------

func TestScreenUpdatesMustSendVersion(t *testing.T) {
	e := newIdemEnv(t)
	a := e.admin

	// 見積の確定・受注の取消
	q := scopeID(t, a.do("POST", "/api/quotes", map[string]any{"customer_id": e.customerID, "subject": "版の確認",
		"quoted_on": "2026-09-01", "lines": lineBody("部品", 1, 1000)}), "見積を作成")
	if r := a.send("POST", fmt.Sprintf("/api/quotes/%d/confirm", q), map[string]any{}, nil); r.status != http.StatusBadRequest || errorCode(t, r.response()) != "version_required" {
		t.Errorf("版の無い見積の確定: %d %s", r.status, r.body)
	}
	if r := a.send("PUT", fmt.Sprintf("/api/quotes/%d", q), map[string]any{"customer_id": e.customerID, "subject": "版の無い変更",
		"quoted_on": "2026-09-01", "lines": lineBody("部品", 1, 1000)}, nil); r.status != http.StatusBadRequest {
		t.Errorf("版の無い見積の変更: %d %s", r.status, r.body)
	}

	// 先方の担当者の変更: 版が無ければ断る。版があれば通り、古い版は 409
	contact := createdID(t, a.do("POST", fmt.Sprintf("/api/customers/%d/contacts", e.customerID), map[string]any{"name": "担当 太郎"}), "担当者")
	cpath := fmt.Sprintf("/api/customers/%d/contacts/%d", e.customerID, contact)
	if r := a.send("PATCH", cpath, map[string]any{"name": "担当 太郎（版なし）"}, nil); r.status != http.StatusBadRequest || errorCode(t, r.response()) != "version_required" {
		t.Errorf("版の無い担当者の変更: %d %s", r.status, r.body)
	}
	var detail struct {
		Contacts []struct {
			ID      int64 `json:"id"`
			Version int   `json:"version"`
		} `json:"contacts"`
	}
	a.do("GET", fmt.Sprintf("/api/customers/%d", e.customerID), nil).decode(t, &detail)
	v := 0
	for _, c := range detail.Contacts {
		if c.ID == contact {
			v = c.Version
		}
	}
	if r := a.send("PATCH", cpath, map[string]any{"name": "担当 太郎（変更）", "version": v}, nil); r.status != http.StatusOK {
		t.Fatalf("版つきの担当者の変更: %d %s", r.status, r.body)
	}
	if r := a.send("PATCH", cpath, map[string]any{"name": "担当 太郎（古い版）", "version": v}, nil); r.status != http.StatusConflict {
		t.Errorf("古い版の担当者の変更が断られません: %d", r.status)
	}
}

// ---------------------------------------------------------------------------
// 問い合わせ番号・別のタブでの利用者の入れ替わり・親機の時計
// ---------------------------------------------------------------------------

func TestClientRequestIDIsEchoedAndSearchable(t *testing.T) {
	e := newIdemEnv(t)
	cid := "cli-0123456789abcdef"
	r := e.admin.send("POST", "/api/vehicles", map[string]any{"name": "問い合わせ番号の車"}, map[string]string{"X-Client-Request-Id": cid})
	if r.status != http.StatusCreated || r.header.Get("X-Client-Request-Id") != cid {
		t.Fatalf("問い合わせ番号つきの登録: %d %q %s", r.status, r.header.Get("X-Client-Request-Id"), r.body)
	}
	// 管理者は操作履歴を問い合わせ番号で探せる（届いた要求か、届いていないかを確かめる）
	var logs struct {
		Total int `json:"total"`
		Items []struct {
			Summary string `json:"summary"`
		} `json:"items"`
	}
	e.admin.do("GET", "/api/audit-logs?q="+cid, nil).decode(t, &logs)
	if logs.Total != 1 || !strings.Contains(logs.Items[0].Summary, "問い合わせ番号の車") {
		t.Errorf("問い合わせ番号で操作履歴を探せません: %+v", logs)
	}
	// 形の違う番号・長すぎる番号は使わない（応答にもログにも出さない）
	for _, bad := range []string{"bad id with spaces", strings.Repeat("a", 65), "short"} {
		if r := e.admin.send("GET", "/api/bootstrap", nil, map[string]string{"X-Client-Request-Id": bad}); r.header.Get("X-Client-Request-Id") != "" {
			t.Errorf("形の違う問い合わせ番号 %q を使っています", bad)
		}
	}
}

func TestSwitchedUserInAnotherTabIsRejected(t *testing.T) {
	e := newIdemEnv(t)
	count := func() int {
		return countRows(t, e.db, `SELECT COUNT(*) FROM vehicle WHERE name = '別のタブの車'`)
	}
	// 画面は「admin2 でログインしている」と思っているのに、Cookie は admin（別のタブでログインし直した）
	r := e.admin.send("POST", "/api/vehicles", map[string]any{"name": "別のタブの車"}, map[string]string{"X-Gyomu-User": fmt.Sprint(e.admin2ID)})
	if r.status != http.StatusConflict || errorCode(t, r.response()) != "user_changed" || count() != 0 {
		t.Fatalf("利用者が入れ替わった画面からの登録: %d %s（件数 %d）", r.status, r.body, count())
	}
	if r := e.admin.send("POST", "/api/vehicles", map[string]any{"name": "別のタブの車"}, map[string]string{"X-Gyomu-User": fmt.Sprint(e.adminID)}); r.status != http.StatusCreated || count() != 1 {
		t.Errorf("同じ利用者の画面からの登録: %d %s", r.status, r.body)
	}
	// 読むだけの要求は確かめない（一覧はそのまま見られる）
	if r := e.admin.send("GET", "/api/vehicles", nil, map[string]string{"X-Gyomu-User": fmt.Sprint(e.admin2ID)}); r.status != http.StatusOK {
		t.Errorf("読むだけの要求まで断っています: %d", r.status)
	}
}

func TestBootstrapTellsServerClock(t *testing.T) {
	h := newHarness(t)
	h.setup()
	var boot struct {
		ServerTime  string `json:"server_time"`
		ServerToday string `json:"server_today"`
		TimeZone    string `json:"time_zone"`
	}
	before := time.Now()
	h.newClient().do("GET", "/api/bootstrap", nil).decode(t, &boot)
	st, err := time.Parse(time.RFC3339Nano, boot.ServerTime)
	if err != nil || st.Before(before.Add(-time.Minute)) || st.After(time.Now().Add(time.Minute)) {
		t.Fatalf("親機の時刻 %q: %v", boot.ServerTime, err)
	}
	if want := st.In(timeutil.JST).Format(timeutil.DateLayout); boot.ServerToday != want || boot.TimeZone != "Asia/Tokyo" {
		t.Errorf("親機の今日 %q（%q のはず）・時間帯 %q", boot.ServerToday, want, boot.TimeZone)
	}
}
