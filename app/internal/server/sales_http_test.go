package server_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"gyomu/app/internal/approval"
	"gyomu/app/internal/modules"
	"gyomu/app/internal/testfixture"
)

// getRaw は応答ヘッダも見たいときに使う。
func (c *client) getRaw(path string) (*http.Response, []byte) {
	c.t.Helper()
	req, err := http.NewRequest("GET", c.ts.URL+path, nil)
	if err != nil {
		c.t.Fatal(err)
	}
	req.Header.Set("Origin", c.ts.URL)
	resp, err := c.http.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(resp.Body)
	return resp, body
}

func errorCode(t *testing.T, r response) string {
	t.Helper()
	var env struct {
		Error struct {
			Code   string            `json:"code"`
			Fields map[string]string `json:"fields"`
		} `json:"error"`
	}
	_ = json.Unmarshal(r.body, &env)
	return env.Error.Code
}

type salesHarness struct {
	*harness
	admin, emp, viewer *client
	customerID         int64
	bossID             int64
}

func newSalesHarness(t *testing.T) *salesHarness {
	t.Helper()
	h := newHarness(t)
	h.setup()
	ctx := context.Background()
	for _, m := range []string{modules.Quote, modules.Sales} {
		if _, err := modules.Enable(ctx, h.db, m, true, nil); err != nil {
			t.Fatalf("モジュール %s を有効にできません: %v", m, err)
		}
	}
	testfixture.User(t, h.db, "emp", "一般 花子", 0, "employee")
	testfixture.User(t, h.db, "view", "閲覧 次郎", 0, "viewer")
	boss := testfixture.User(t, h.db, "boss", "部長 三郎", 0, "approver")

	sh := &salesHarness{harness: h, bossID: boss}
	sh.admin = h.login("admin", adminPassword)
	sh.emp = h.login("emp", testfixture.TestPassword)
	sh.viewer = h.login("view", testfixture.TestPassword)

	res := sh.admin.do("POST", "/api/customers", map[string]any{
		"name": "株式会社サンプル商事", "customer_type": "corporate", "closing_day": 31,
		"payment_month_offset": 1, "payment_day": 31, "is_active": true,
		"postal_code": "100-0001", "address1": "東京都千代田区千代田1-1",
	})
	if res.status != http.StatusCreated {
		t.Fatalf("顧客を登録できません: %d %s", res.status, res.errorMessage())
	}
	var created struct {
		ID int64 `json:"id"`
	}
	res.decode(t, &created)
	sh.customerID = created.ID
	return sh
}

func (sh *salesHarness) createQuote(c *client) int64 {
	sh.t.Helper()
	res := c.do("POST", "/api/quotes", map[string]any{
		"request_key": "", "customer_id": sh.customerID, "subject": "事務所改装工事",
		"quoted_on": "2026-09-10", "valid_until": "2026-10-10", "discount": "10,000",
		"lines": []map[string]any{
			{"item_name": "内装工事一式", "quantity": "1", "unit": "式", "unit_price": "500,000", "tax_rate": 10},
			{"item_name": "打合せ用 お茶菓子", "quantity": "2", "unit": "箱", "unit_price": "1080", "tax_rate": 8},
		},
	})
	if res.status != http.StatusCreated {
		sh.t.Fatalf("見積を作成できません: %d %s", res.status, res.errorMessage())
	}
	var created struct {
		ID int64 `json:"id"`
	}
	res.decode(sh.t, &created)
	return created.ID
}

type quoteView struct {
	Status  string `json:"status"`
	Total   int64  `json:"total"`
	Actions []struct {
		Key string `json:"key"`
	} `json:"actions"`
}

func (sh *salesHarness) getQuote(c *client, id int64) quoteView {
	sh.t.Helper()
	res := c.do("GET", fmt.Sprintf("/api/quotes/%d", id), nil)
	if res.status != http.StatusOK {
		sh.t.Fatalf("見積を取得できません: %d %s", res.status, res.errorMessage())
	}
	var q quoteView
	res.decode(sh.t, &q)
	return q
}

func actionKeys(q quoteView) map[string]bool {
	out := map[string]bool{}
	for _, a := range q.Actions {
		out[a.Key] = true
	}
	return out
}

// 見積の作成・金額・帳票出力と、権限・承認前の確定禁止を API で確かめる。
func TestQuoteAPIAndDocuments(t *testing.T) {
	sh := newSalesHarness(t)
	id := sh.createQuote(sh.emp) // 一般社員が作成できる

	q := sh.getQuote(sh.admin, id)
	if q.Status != "draft" || q.Total != 541333 {
		t.Fatalf("見積の状態・金額: %s %d", q.Status, q.Total)
	}

	// 閲覧専用は作成できず、画面にも閲覧と出力の操作しか出ない
	if res := sh.viewer.do("POST", "/api/quotes", map[string]any{"customer_id": sh.customerID}); res.status != http.StatusForbidden {
		t.Errorf("閲覧専用で見積を作成できてしまいます: %d", res.status)
	}
	for key := range actionKeys(sh.getQuote(sh.viewer, id)) {
		if key != "pdf" && key != "excel" {
			t.Errorf("閲覧専用に操作「%s」が表示されます", key)
		}
	}

	// PDF（ブラウザで開く）
	resp, body := sh.admin.getRaw(fmt.Sprintf("/api/quotes/%d/pdf", id))
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "application/pdf" || !bytes.HasPrefix(body, []byte("%PDF-")) {
		t.Fatalf("PDF を取得できません: %d %s", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	if cd := resp.Header.Get("Content-Disposition"); !strings.HasPrefix(cd, "inline") || !strings.Contains(cd, "UTF-8''") {
		t.Errorf("PDF の表示方法・ファイル名が想定と異なります: %s", cd)
	}
	// Excel
	resp, body = sh.admin.getRaw(fmt.Sprintf("/api/quotes/%d/xlsx", id))
	if resp.StatusCode != http.StatusOK || !bytes.HasPrefix(body, []byte("PK")) {
		t.Fatalf("Excel を取得できません: %d", resp.StatusCode)
	}
	// 出力は操作履歴に残る
	var n int
	if err := sh.db.Read().QueryRowContext(context.Background(), `
        SELECT COUNT(*) FROM audit_log WHERE action = 'export' AND target_type = 'quote' AND target_id = ?`, id).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Errorf("帳票の出力が操作履歴に %d 件（2 件のはず）", n)
	}

	// 入力の誤りは項目ごとに日本語で返る
	res := sh.emp.do("POST", "/api/quotes", map[string]any{
		"customer_id": sh.customerID, "subject": "x", "quoted_on": "2026-09-10",
		"lines": []map[string]any{{"item_name": "部品", "quantity": "たくさん", "unit_price": "100", "tax_rate": 10}},
	})
	if res.status != http.StatusUnprocessableEntity || !strings.Contains(res.errorMessage(), "入力内容") {
		t.Fatalf("数量の誤りが検出されません: %d %s", res.status, res.errorMessage())
	}
	if !strings.Contains(string(res.body), "lines[0]") {
		t.Errorf("誤りのある行が示されません: %s", res.body)
	}

	// 承認を使う設定にすると、一般社員の「確定」は拒否され、申請だけできる
	testfixture.EnableApprovalTarget(t, sh.db, "quote_confirm")
	testfixture.Route(t, sh.db, "quote_confirm", "見積承認", 100, "",
		testfixture.RouteStep{StepNo: 1, Name: "部長承認", ApproverKind: approval.ApproverUser, ApproverUserID: sh.bossID})
	keys := actionKeys(sh.getQuote(sh.emp, id))
	if keys["confirm"] || !keys["submit"] {
		t.Errorf("承認を使う設定なのに操作の表示が想定と異なります: %v", keys)
	}
	res = sh.emp.do("POST", fmt.Sprintf("/api/quotes/%d/confirm", id), map[string]any{"version": docVersion(t, sh.emp, fmt.Sprintf("/api/quotes/%d", id))})
	if res.status != http.StatusConflict || errorCode(t, res) != "approval_required" {
		t.Fatalf("承認前の確定が拒否されません: %d %s", res.status, res.errorMessage())
	}
	res = sh.emp.do("POST", fmt.Sprintf("/api/quotes/%d/submit", id), map[string]any{"comment": "お願いします"})
	if res.status != http.StatusOK {
		t.Fatalf("承認を申請できません: %d %s", res.status, res.errorMessage())
	}
	if q := sh.getQuote(sh.admin, id); q.Status != "pending" {
		t.Fatalf("申請後の状態 = %s", q.Status)
	}
	// 承認待ちの PDF には「承認待ち」の印が入る（ファイル名で確認）
	resp, _ = sh.admin.getRaw(fmt.Sprintf("/api/quotes/%d/pdf", id))
	if cd := resp.Header.Get("Content-Disposition"); !strings.Contains(cd, "%E6%89%BF%E8%AA%8D%E5%BE%85%E3%81%A1") {
		t.Errorf("承認待ちの帳票に印が付いていません: %s", cd)
	}
}

// 権限の無い操作は API で拒否されること（画面にボタンが無くても直接呼べないこと）。
func TestSalesPermissionsEnforcedByAPI(t *testing.T) {
	sh := newSalesHarness(t)
	cases := []struct {
		c      *client
		method string
		path   string
		who    string
	}{
		{sh.emp, "POST", "/api/invoices/1/issue", "一般社員の請求書発行"},
		{sh.emp, "POST", "/api/invoices/1/cancel", "一般社員の請求書取消"},
		{sh.emp, "POST", "/api/payments", "一般社員の入金登録"},
		{sh.emp, "POST", "/api/payments/1/cancel", "一般社員の入金取消"},
		{sh.emp, "POST", "/api/orders/1/cancel", "一般社員の受注取消"},
		{sh.emp, "POST", "/api/deliveries/1/cancel", "一般社員の納品取消"},
		{sh.emp, "DELETE", "/api/customers/1", "一般社員の顧客削除"},
		{sh.viewer, "POST", "/api/customers", "閲覧専用の顧客登録"},
		{sh.viewer, "POST", "/api/deliveries", "閲覧専用の納品登録"},
		{sh.viewer, "GET", "/api/invoice-candidates?customer_id=1", "閲覧専用の請求書作成"},
	}
	for _, tc := range cases {
		if res := tc.c.do(tc.method, tc.path, map[string]any{}); res.status != http.StatusForbidden {
			t.Errorf("%s が拒否されません: %d", tc.who, res.status)
		}
	}

	// 無効にしたモジュールの API は使えない（データは消えない）
	if _, err := modules.Disable(context.Background(), sh.db, modules.Sales, nil); err != nil {
		t.Fatal(err)
	}
	res := sh.admin.do("GET", "/api/sales/report", nil)
	if res.status != http.StatusNotFound || errorCode(t, res) != "module_disabled" {
		t.Errorf("無効な売上管理の API が使えます: %d %s", res.status, res.errorMessage())
	}
}

// 画面の合計表示に使う計算 API が、保存時と同じ計算をすること。
func TestSalesCalcMatchesSavedTotals(t *testing.T) {
	sh := newSalesHarness(t)
	res := sh.emp.do("POST", "/api/sales/calc", map[string]any{
		"discount": "10000",
		"lines": []map[string]any{
			{"item_name": "内装工事一式", "quantity": "1", "unit_price": "500000", "tax_rate": 10},
			{"item_name": "お茶菓子", "quantity": "2", "unit_price": "1080", "tax_rate": 8},
			{"item_name": "入力途中", "quantity": "abc", "unit_price": "", "tax_rate": 10},
		},
	})
	if res.status != http.StatusOK {
		t.Fatalf("計算できません: %d %s", res.status, res.errorMessage())
	}
	var out struct {
		Lines []struct {
			Amount int64 `json:"amount"`
			Valid  bool  `json:"valid"`
		} `json:"lines"`
		Totals struct {
			Total    int64 `json:"total"`
			TaxTotal int64 `json:"tax_total"`
		} `json:"totals"`
	}
	res.decode(t, &out)
	if out.Totals.Total != 541333 || out.Totals.TaxTotal != 49173 || out.Lines[1].Amount != 2160 || out.Lines[2].Valid {
		t.Fatalf("計算結果が保存時と異なります: %+v", out)
	}
}
