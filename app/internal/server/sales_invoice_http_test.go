package server_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
)

// 返還請求書（適格返還請求書）・訂正版・発行時点の固定の口が、部署ごとの範囲（R-25）を守ること、
// 税込の単価を受け付けないことを、API で確かめる。

// sameAnswer は、範囲の外の記録と、無い記録の答えが（本文まで）同じことを確かめる。
func sameAnswer(t *testing.T, what string, outside, missing response) {
	t.Helper()
	if outside.status != missing.status || string(outside.body) != string(missing.body) {
		t.Errorf("%s: 範囲の外と、無いものの答えが違います\n範囲の外: %d %s\n無いもの: %d %s",
			what, outside.status, outside.body, missing.status, missing.body)
	}
}

// 1 つの帳票に税込と税抜を混ぜられないよう、税込の単価は受け付けないこと（国税庁 Q&A 問 59）。
func TestSalesRejectsTaxIncludedUnitPrice(t *testing.T) {
	sh := newSalesHarness(t)
	res := sh.admin.do("POST", "/api/quotes", map[string]any{
		"customer_id": sh.customerID, "subject": "税込の単価", "quoted_on": "2026-09-10",
		"lines": []map[string]any{
			{"item_name": "税抜の品", "quantity": "1", "unit": "式", "unit_price": "1000", "tax_rate": 10},
			{"item_name": "税込の品", "quantity": "1", "unit": "式", "unit_price": "1100", "tax_rate": 10, "price_basis": "tax_included"},
		},
	})
	if res.status != http.StatusUnprocessableEntity {
		t.Fatalf("税込の単価を受け付けてしまいます: %d %s", res.status, res.body)
	}
	if !strings.Contains(string(res.body), "税抜で入力してください") {
		t.Fatalf("断る理由が分かりません: %s", res.body)
	}
	// 税抜（既定・明示）はこれまでどおり作れる
	ok := sh.admin.do("POST", "/api/quotes", map[string]any{
		"customer_id": sh.customerID, "subject": "税抜の単価", "quoted_on": "2026-09-10",
		"lines": []map[string]any{
			{"item_name": "税抜の品", "quantity": "1", "unit": "式", "unit_price": "1000", "tax_rate": 10, "price_basis": "tax_excluded"},
		},
	})
	if ok.status != http.StatusCreated {
		t.Fatalf("税抜の単価が作れません: %d %s", ok.status, ok.errorMessage())
	}
}

// 返還請求書・訂正版・移行時点の固定の口も、ほかの部署の伝票には「無いものと同じ」答えを返すこと。
func TestCreditNoteAndCorrectionKeepDepartmentScope(t *testing.T) {
	d := newDeptScope(t)
	// 一般社員にも、請求書の発行・取消と会社情報の変更（移行時点の固定に要る）を、自部署の範囲で持たせて確かめる
	scopeExec(t, d.harness, `INSERT OR REPLACE INTO role_permission (role_id, permission, scope)
        SELECT id, 'sales.invoice:issue', 'department' FROM role WHERE code = 'employee'`)
	scopeExec(t, d.harness, `INSERT OR REPLACE INTO role_permission (role_id, permission, scope)
        SELECT id, 'sales.invoice:cancel', 'department' FROM role WHERE code = 'employee'`)
	scopeExec(t, d.harness, `INSERT OR REPLACE INTO role_permission (role_id, permission, scope)
        SELECT id, 'core.company:update', 'all' FROM role WHERE code = 'employee'`)

	// 営業部の佐藤が、自部署の請求書に返還請求書（値引き）を作る
	var lines struct {
		Lines []struct {
			InvoiceLineID int64 `json:"invoice_line_id"`
		} `json:"lines"`
	}
	res := d.sato.do("GET", fmt.Sprintf("/api/invoices/%d/creditable", d.invA), nil)
	expectOK(t, res, "返還できる残り")
	res.decode(t, &lines)
	if len(lines.Lines) == 0 {
		t.Fatal("返還できる明細がありません")
	}
	creditID := scopeID(t, d.sato.do("POST", fmt.Sprintf("/api/invoices/%d/credit-notes", d.invA), map[string]any{
		"kind": "discount", "credited_on": "2026-09-10", "reason": "仕上げの不備のため値引き",
		"lines": []map[string]any{{"invoice_line_id": lines.Lines[0].InvoiceLineID, "amount": "1000"}},
	}), "返還請求書を作る")

	// 製造部の田中からは、営業部の請求書・返還請求書は「無いもの」と同じ
	const missingID = 987654
	for _, c := range []struct {
		what, method, outside, missing string
		body                           map[string]any
	}{
		{"返還請求書の詳細", "GET", fmt.Sprintf("/api/credit-notes/%d", creditID), fmt.Sprintf("/api/credit-notes/%d", missingID), nil},
		{"返還請求書の PDF", "GET", fmt.Sprintf("/api/credit-notes/%d/pdf", creditID), fmt.Sprintf("/api/credit-notes/%d/pdf", missingID), nil},
		{"返還請求書の Excel", "GET", fmt.Sprintf("/api/credit-notes/%d/xlsx", creditID), fmt.Sprintf("/api/credit-notes/%d/xlsx", missingID), nil},
		{"返還請求書の取消", "POST", fmt.Sprintf("/api/credit-notes/%d/cancel", creditID), fmt.Sprintf("/api/credit-notes/%d/cancel", missingID),
			map[string]any{"reason": "取消", "version": 1}},
		{"返還できる残り", "GET", fmt.Sprintf("/api/invoices/%d/creditable", d.invA), fmt.Sprintf("/api/invoices/%d/creditable", missingID), nil},
		{"返還請求書を作る", "POST", fmt.Sprintf("/api/invoices/%d/credit-notes", d.invA), fmt.Sprintf("/api/invoices/%d/credit-notes", missingID),
			map[string]any{"kind": "discount", "credited_on": "2026-09-10", "reason": "値引き", "lines": []map[string]any{}}},
		{"訂正版を作る", "POST", fmt.Sprintf("/api/invoices/%d/correct", d.invA), fmt.Sprintf("/api/invoices/%d/correct", missingID),
			map[string]any{"reason": "訂正", "version": 1}},
		{"請求書の移行時点の固定", "POST", fmt.Sprintf("/api/invoices/%d/freeze", d.invA), fmt.Sprintf("/api/invoices/%d/freeze", missingID),
			map[string]any{"confirm_not_issue_time": true}},
		{"見積の移行時点の固定", "POST", fmt.Sprintf("/api/quotes/%d/freeze", d.quoteA), fmt.Sprintf("/api/quotes/%d/freeze", missingID),
			map[string]any{"confirm_not_issue_time": true}},
		{"納品の移行時点の固定", "POST", fmt.Sprintf("/api/deliveries/%d/freeze", d.delivA), fmt.Sprintf("/api/deliveries/%d/freeze", missingID),
			map[string]any{"confirm_not_issue_time": true}},
	} {
		outside := d.tanaka.do(c.method, c.outside, c.body)
		missing := d.tanaka.do(c.method, c.missing, c.body)
		if outside.status != http.StatusNotFound {
			t.Errorf("%s: 範囲の外の記録に %d を返しました（404 のはず）: %s", c.what, outside.status, outside.body)
		}
		sameAnswer(t, c.what, outside, missing)
	}

	// 自部署の人と管理者は、これまでどおり開ける
	expectOK(t, d.sato.do("GET", fmt.Sprintf("/api/credit-notes/%d", creditID), nil), "営業部から返還請求書")
	expectOK(t, d.admin.do("GET", fmt.Sprintf("/api/credit-notes/%d", creditID), nil), "管理者から返還請求書")
	resp, body := d.sato.getRaw(fmt.Sprintf("/api/credit-notes/%d/pdf", creditID))
	if resp.StatusCode != http.StatusOK || !strings.HasPrefix(string(body), "%PDF-") {
		t.Fatalf("返還請求書の PDF: %d（%d バイト）", resp.StatusCode, len(body))
	}
	// 請求書の画面からも、返還請求書と残高をたどれる
	var inv struct {
		CreditedAmount int64 `json:"credited_amount"`
		Outstanding    int64 `json:"outstanding"`
		CreditNotes    []struct {
			ID     int64  `json:"id"`
			Status string `json:"status"`
		} `json:"credit_notes"`
	}
	res = d.sato.do("GET", fmt.Sprintf("/api/invoices/%d", d.invA), nil)
	expectOK(t, res, "請求書")
	res.decode(t, &inv)
	if inv.CreditedAmount != 1100 || len(inv.CreditNotes) != 1 || inv.CreditNotes[0].ID != creditID {
		t.Fatalf("請求書の返還済み=%d 返還請求書=%+v", inv.CreditedAmount, inv.CreditNotes)
	}
}

// 適格請求書発行事業者の登録番号は、T と数字 13 桁の形だけを受け付けること（帳票にそのまま印字するため）。
func TestCompanyRegistrationNumberFormat(t *testing.T) {
	sh := newSalesHarness(t)
	company := func() map[string]any {
		res := sh.admin.do("GET", "/api/company", nil)
		expectOK(t, res, "会社情報")
		var body map[string]any
		res.decode(t, &body)
		return body
	}
	// 形が違うものは断る（T が無い・桁が足りない）
	for _, bad := range []string{"1234567890123", "T12345", "X1234567890123"} {
		body := company()
		body["invoice_registration_number"] = bad
		res := sh.admin.do("PATCH", "/api/company", body)
		if res.status != http.StatusUnprocessableEntity || !strings.Contains(string(res.body), "数字 13 桁") {
			t.Fatalf("登録番号 %q を受け付けてしまいます: %d %s", bad, res.status, res.body)
		}
	}
	// 全角・小文字・区切りは直して受け付ける
	body := company()
	body["invoice_registration_number"] = "ｔ－１２３４５６７８９０１２３"
	expectOK(t, sh.admin.do("PATCH", "/api/company", body), "全角の登録番号")
	if got, _ := company()["invoice_registration_number"].(string); got != "T1234567890123" {
		t.Fatalf("登録番号の直し方: %q", got)
	}
	// まだ登録していない会社は、空のままにできる
	body = company()
	body["invoice_registration_number"] = ""
	expectOK(t, sh.admin.do("PATCH", "/api/company", body), "登録番号なし")
	if got, _ := company()["invoice_registration_number"].(string); got != "" {
		t.Fatalf("空にできません: %q", got)
	}
}
