package server_test

// 帳票の社外送信と社外通知の口の試験。
//
// 本物のメールは送らない。何も設定していない状態（既定）では、送ろうとしても「設定していません」と答え、
// 送ったことにはしないことを確かめる。見える範囲の外の帳票は「見つかりません」になることも確かめる。

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"gyomu/app/internal/modules"
	"gyomu/app/internal/testfixture"
	"gyomu/app/internal/timeutil"
)

// outboundFixture は、部署の違う 2 つの発行済みの請求書（写しつき）を作る。
type outboundFixture struct {
	*harness
	salesDept, mfgDept int64
	invSales, invMfg   int64
}

func newOutboundFixture(t *testing.T) *outboundFixture {
	t.Helper()
	h := newHarness(t)
	h.setup()
	ctx := context.Background()
	for _, m := range []string{modules.Customer, modules.Invoice} {
		if _, err := modules.Enable(ctx, h.db, m, true, nil); err != nil {
			t.Fatal(err)
		}
	}
	f := &outboundFixture{harness: h}
	f.salesDept = testfixture.Department(t, h.db, "SALES", "営業部", 0)
	f.mfgDept = testfixture.Department(t, h.db, "MFG", "製造部", 0)
	now := timeutil.NowString()
	exec := func(query string, args ...any) int64 {
		t.Helper()
		res, err := h.db.Write().ExecContext(ctx, query, args...)
		if err != nil {
			t.Fatalf("%v\n%s", err, query)
		}
		id, _ := res.LastInsertId()
		return id
	}
	cust := exec(`INSERT INTO customer (code, name, email, department_id, created_at, updated_at)
                  VALUES ('C001', '取引先株式会社', 'kokyaku@example.jp', ?, ?, ?)`, f.salesDept, now, now)
	f.invSales = exec(`INSERT INTO invoice (invoice_no, customer_id, invoiced_on, status, total, department_id, created_at, updated_at)
                       VALUES ('INV-1', ?, '2026-09-30', 'issued', 110000, ?, ?, ?)`, cust, f.salesDept, now, now)
	f.invMfg = exec(`INSERT INTO invoice (invoice_no, customer_id, invoiced_on, status, total, department_id, created_at, updated_at)
                     VALUES ('INV-2', ?, '2026-09-30', 'issued', 220000, ?, ?, ?)`, cust, f.mfgDept, now, now)
	for _, inv := range []struct {
		id int64
		no string
	}{{f.invSales, "INV-1"}, {f.invMfg, "INV-2"}} {
		payload := fmt.Sprintf(`{"format":1,"basis":"issue","fixed_at":%q,"doc_type":"invoice","doc_id":%d,`+
			`"title":"請求書","number":%q,"date":"2026-09-30","subject":"","lead":"","total_label":"合計",`+
			`"recipient":{"customer_id":%d,"name":"取引先株式会社","honorific":"御中"},`+
			`"issuer":{"name":"テスト株式会社"},"price_basis":"tax_excluded","rounding":"floor",`+
			`"lines":[],"subtotal":100000,"discount":0,"tax_total":10000,"total":110000,"tax_rows":[],"notes":""}`,
			now, inv.id, inv.no, cust)
		sum := sha256.Sum256([]byte(payload))
		exec(`INSERT INTO sales_document_snapshot (doc_type, doc_id, basis, format, payload, payload_sha256, created_at)
              VALUES ('invoice', ?, 'issue', 1, ?, ?, ?)`, inv.id, payload, hex.EncodeToString(sum[:]), now)
	}
	return f
}

// 社外送信は既定で「設定なし」。送ろうとしても送らず、そのことを画面へ返す。
func TestOutboundIsNotConfiguredByDefault(t *testing.T) {
	f := newOutboundFixture(t)
	c := f.login("admin", adminPassword)

	res := c.do("GET", "/api/outbound/meta", nil)
	if res.status != http.StatusOK {
		t.Fatalf("画面に要るもの: %d %s", res.status, res.errorMessage())
	}
	var meta struct {
		Settings struct {
			Mode    string `json:"mode"`
			CanSend bool   `json:"can_send"`
		} `json:"settings"`
		Notice struct {
			Enabled bool `json:"enabled"`
		} `json:"notice"`
		OperationsNote string `json:"operations_note"`
	}
	res.decode(t, &meta)
	if meta.Settings.Mode != "none" || meta.Settings.CanSend {
		t.Errorf("既定で送れる設定になっています: %+v", meta.Settings)
	}
	if meta.Notice.Enabled {
		t.Error("社外通知が既定で有効になっています")
	}
	if meta.OperationsNote == "" {
		t.Error("運用の注意（SPF・DKIM・DMARC）が画面に出ません")
	}

	// プレビューは出せる（送れない理由つき）
	res = c.do("POST", "/api/outbound/preview", map[string]any{"doc_type": "invoice", "doc_id": f.invSales})
	if res.status != http.StatusOK {
		t.Fatalf("プレビュー: %d %s", res.status, res.errorMessage())
	}
	var preview struct {
		To           string `json:"to"`
		CanSend      bool   `json:"can_send"`
		Blocked      string `json:"blocked"`
		ConfirmToken string `json:"confirm_token"`
		Document     struct {
			SnapshotSHA256 string `json:"snapshot_sha256"`
			DocNo          string `json:"doc_no"`
		} `json:"document"`
	}
	res.decode(t, &preview)
	if preview.To != "kokyaku@example.jp" || preview.CanSend || preview.Blocked == "" {
		t.Fatalf("プレビュー: %+v", preview)
	}
	if preview.Document.SnapshotSHA256 == "" || preview.Document.DocNo != "INV-1" {
		t.Errorf("添付する版: %+v", preview.Document)
	}

	// 送ろうとしても送らない
	res = c.do("POST", "/api/outbound/send", map[string]any{
		"doc_type": "invoice", "doc_id": f.invSales, "to": preview.To, "confirm_address": preview.To,
		"confirm_token": preview.ConfirmToken, "subject": "請求書のご送付", "body": "お世話になっております。",
	})
	if res.status != http.StatusConflict {
		t.Fatalf("設定していないのに送れました: %d %s", res.status, string(res.body))
	}
	var env struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	res.decode(t, &env)
	if env.Error.Code != "outbound_not_configured" {
		t.Errorf("誤りの種類: %s", env.Error.Code)
	}
}

// 見える範囲の外の帳票は、社外送信の口からも「見つかりません」（あることも知らせない）。
func TestOutboundKeepsSalesScope(t *testing.T) {
	f := newOutboundFixture(t)
	// 販売の権限を「自部署」にして、営業部の人を作る
	if _, err := f.db.Write().Exec(
		`UPDATE role_permission SET scope = 'department' WHERE permission LIKE 'sales.%' AND role_id =
             (SELECT id FROM role WHERE code = 'employee')`); err != nil {
		t.Fatal(err)
	}
	// 社外送信の権限を、一般社員の役割にも付ける（範囲は全社。帳票の範囲は販売の権限で決まる）
	for _, p := range []string{"outbound.mail:send", "outbound.mail:history"} {
		if _, err := f.db.Write().Exec(
			`INSERT OR IGNORE INTO role_permission (role_id, permission, scope)
             VALUES ((SELECT id FROM role WHERE code = 'employee'), ?, 'all')`, p); err != nil {
			t.Fatal(err)
		}
	}
	sato := f.userWithRole("sato", "employee", f.salesDept)

	// 自部署の請求書は見られる
	if res := sato.do("POST", "/api/outbound/preview",
		map[string]any{"doc_type": "invoice", "doc_id": f.invSales}); res.status != http.StatusOK {
		t.Fatalf("自部署の請求書: %d %s", res.status, res.errorMessage())
	}
	// ほかの部署の請求書は「見つかりません」
	for path, body := range map[string]map[string]any{
		"/api/outbound/preview": {"doc_type": "invoice", "doc_id": f.invMfg},
		"/api/outbound/send": {"doc_type": "invoice", "doc_id": f.invMfg, "to": "kokyaku@example.jp",
			"confirm_address": "kokyaku@example.jp", "confirm_token": "x", "subject": "件名", "body": "本文"},
	} {
		res := sato.do("POST", path, body)
		if res.status != http.StatusNotFound {
			t.Errorf("%s: 範囲の外の請求書が %d で返りました: %s", path, res.status, string(res.body))
		}
	}
	// 一覧にも、ほかの部署の請求書は出ない
	res := sato.do("GET", "/api/outbound/documents?doc_type=invoice", nil)
	if res.status != http.StatusOK {
		t.Fatalf("送れる帳票の一覧: %d %s", res.status, res.errorMessage())
	}
	var list struct {
		Items []struct {
			DocID int64  `json:"doc_id"`
			DocNo string `json:"doc_no"`
		} `json:"items"`
	}
	res.decode(t, &list)
	if len(list.Items) != 1 || list.Items[0].DocID != f.invSales {
		t.Errorf("送れる帳票の一覧: %+v", list.Items)
	}
}

// 設定・社外通知の口は、その権限を持たない人には出さない。
func TestOutboundSettingsNeedThePermission(t *testing.T) {
	f := newOutboundFixture(t)
	emp := f.userWithRole("employee9", "employee", f.salesDept)
	for _, path := range []string{"/api/outbound/settings", "/api/outbound/notices", "/api/outbound/suppressions"} {
		if res := emp.do("GET", path, nil); res.status != http.StatusForbidden {
			t.Errorf("%s: 権限の無い人に %d を返しました", path, res.status)
		}
	}
}

// 社外通知は、管理者が有効にし、宛先を確かめ、いつでも止められる。設定していなければ試験送信も送らない。
func TestOutboundNoticesOptInFlow(t *testing.T) {
	f := newOutboundFixture(t)
	c := f.login("admin", adminPassword)
	empID := testfixture.Employee(t, f.db, "E100", "田中", "太郎", f.salesDept)
	if _, err := f.db.Write().Exec(`UPDATE employee SET email = 'tanaka@jisha.example.jp' WHERE id = ?`, empID); err != nil {
		t.Fatal(err)
	}
	uid := testfixture.User(t, f.db, "tanaka", "田中さん", empID, "employee")

	res := c.do("GET", "/api/outbound/notices", nil)
	if res.status != http.StatusOK {
		t.Fatalf("社外通知: %d %s", res.status, res.errorMessage())
	}
	var view struct {
		Settings struct {
			Enabled bool `json:"enabled"`
		} `json:"settings"`
		Candidates []struct {
			UserID  int64  `json:"user_id"`
			Address string `json:"registered_address"`
		} `json:"candidates"`
		Recipients []struct {
			UserID      int64  `json:"user_id"`
			Status      string `json:"status"`
			StatusLabel string `json:"status_label"`
		} `json:"recipients"`
	}
	res.decode(t, &view)
	if view.Settings.Enabled {
		t.Error("社外通知が既定で有効になっています")
	}
	found := false
	for _, x := range view.Candidates {
		if x.UserID == uid && x.Address == "tanaka@jisha.example.jp" {
			found = true
		}
	}
	if !found {
		t.Fatalf("宛先の候補に出ません: %+v", view.Candidates)
	}

	// 有効にして、宛先を足す（確かめるまでは届かない）
	if res := c.do("PUT", "/api/outbound/notices", map[string]any{
		"enabled": true, "per_user_daily": 20, "login_url": "https://192.168.1.10:8443/",
		"categories": map[string]bool{"approval_pending": true},
	}); res.status != http.StatusOK {
		t.Fatalf("有効にできません: %d %s", res.status, res.errorMessage())
	}
	if res := c.do("POST", "/api/outbound/notices/recipients", map[string]any{"user_id": uid}); res.status != http.StatusOK {
		t.Fatalf("宛先を足せません: %d %s", res.status, res.errorMessage())
	}
	res = c.do("GET", "/api/outbound/notices", nil)
	res.decode(t, &view)
	if len(view.Recipients) != 1 || view.Recipients[0].Status != "pending" {
		t.Fatalf("宛先: %+v", view.Recipients)
	}

	// 確かめの宛先が違えば、確かめられない
	if res := c.do("POST", fmt.Sprintf("/api/outbound/notices/recipients/%d/confirm", uid),
		map[string]any{"confirm_address": "chigau@example.jp"}); res.status != http.StatusUnprocessableEntity {
		t.Errorf("違う宛先で確かめられました: %d %s", res.status, string(res.body))
	}
	if res := c.do("POST", fmt.Sprintf("/api/outbound/notices/recipients/%d/confirm", uid),
		map[string]any{"confirm_address": "tanaka@jisha.example.jp"}); res.status != http.StatusOK {
		t.Fatalf("確かめられません: %d %s", res.status, res.errorMessage())
	}

	// 送り方を設定していないので、試験送信は送らない
	res = c.do("POST", fmt.Sprintf("/api/outbound/notices/recipients/%d/test", uid), nil)
	if res.status != http.StatusConflict {
		t.Errorf("設定していないのに試験送信できました: %d %s", res.status, string(res.body))
	}

	// 止める
	if res := c.do("POST", "/api/outbound/notices/stop", nil); res.status != http.StatusOK {
		t.Fatalf("止められません: %d %s", res.status, res.errorMessage())
	}
	res = c.do("GET", "/api/outbound/notices", nil)
	var after struct {
		Settings struct {
			Enabled   bool   `json:"enabled"`
			StoppedAt string `json:"stopped_at"`
		} `json:"settings"`
	}
	res.decode(t, &after)
	if after.Settings.Enabled || after.Settings.StoppedAt == "" {
		t.Errorf("止めたあとの設定: %+v", after.Settings)
	}
}

// 設定を保存しても、合言葉は画面へ返さない。
func TestOutboundSettingsDoNotReturnThePassword(t *testing.T) {
	f := newOutboundFixture(t)
	c := f.login("admin", adminPassword)
	res := c.do("PUT", "/api/outbound/settings", map[string]any{
		"mode": "smtp", "host": "smtp.example.jp", "port": 587, "security": "starttls",
		"username": "user", "password": "秘密の合言葉", "from_address": "info@example.jp",
		"from_name": "テスト株式会社", "per_user_hourly": 20, "per_company_hourly": 60, "per_customer_daily": 10,
	})
	if res.status != http.StatusOK {
		t.Fatalf("設定を保存できません: %d %s", res.status, res.errorMessage())
	}
	if json.Valid(res.body) && containsText(res.body, "秘密の合言葉") {
		t.Errorf("応答に合言葉が入っています: %s", string(res.body))
	}
	var out struct {
		HasPassword bool   `json:"has_password"`
		Verified    bool   `json:"verified"`
		Domain      string `json:"sender_domain"`
	}
	res.decode(t, &out)
	if !out.HasPassword || out.Verified || out.Domain != "example.jp" {
		t.Errorf("設定: %+v", out)
	}
}

func containsText(body []byte, s string) bool {
	return len(body) > 0 && len(s) > 0 && bytesContains(body, []byte(s))
}

func bytesContains(b, sub []byte) bool {
	for i := 0; i+len(sub) <= len(b); i++ {
		if string(b[i:i+len(sub)]) == string(sub) {
			return true
		}
	}
	return false
}
