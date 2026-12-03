package server_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"gyomu/app/internal/filescan/scantest"
	"gyomu/app/internal/modules"
	"gyomu/app/internal/testfixture"
)

// 電子取引データの保存（電子帳簿保存法 7 条）を HTTP で確かめる:
// 機能を止めたら API にも出ない・権限の段階・範囲の外は無い記録と同じ 404・理由なしの訂正／削除を断る・
// 一括出力の見出しと中身・危険なファイルを断る。

type etransEnv struct {
	h            *harness
	admin        *client
	sales, maker *client
	salesDept    int64
	makerDept    int64
}

func newEtransEnv(t *testing.T) *etransEnv {
	t.Helper()
	h := newHarness(t)
	h.setup()
	if _, err := modules.Enable(context.Background(), h.db, modules.Etrans, true, nil); err != nil {
		t.Fatal(err)
	}
	e := &etransEnv{h: h, admin: h.login("admin", adminPassword)}
	e.salesDept = testfixture.Department(t, h.db, "SALES", "営業部", 0)
	e.makerDept = testfixture.Department(t, h.db, "MAKE", "製造部", 0)
	return e
}

// grant は、役割に電子取引データの権限（範囲つき）を足す。
func (e *etransEnv) grant(role, scope string, perms ...string) {
	e.h.t.Helper()
	for _, p := range perms {
		if _, err := e.h.db.Write().ExecContext(context.Background(), `
            INSERT INTO role_permission (role_id, permission, scope)
            SELECT id, ?, ? FROM role WHERE code = ?
            ON CONFLICT(role_id, permission) DO UPDATE SET scope = excluded.scope`, p, scope, role); err != nil {
			e.h.t.Fatal(err)
		}
	}
}

// register は、1 件を登録して ID を返す。
func (e *etransEnv) register(c *client, meta map[string]any, body string) int64 {
	e.h.t.Helper()
	r := c.uploadDocs("/api/etrans", meta, upFile{"file", "請求書.pdf", body})
	if r.status != http.StatusCreated {
		e.h.t.Fatalf("登録できません: %d %s", r.status, r.errorMessage())
	}
	var out struct {
		ID int64 `json:"id"`
	}
	r.decode(e.h.t, &out)
	return out.ID
}

func etransMeta(party, on string, amount int64) map[string]any {
	return map[string]any{"doc_type": "invoice", "direction": "received",
		"transacted_on": on, "amount": amount, "counterparty": party}
}

// 機能を止めたら、どの口も 404（module_disabled）を返す。
func TestEtransModuleCanBeTurnedOff(t *testing.T) {
	e := newEtransEnv(t)
	mustStatus(t, e.admin.do("GET", "/api/etrans", nil), http.StatusOK, "電子取引データの一覧")
	if _, err := modules.Disable(context.Background(), e.h.db, modules.Etrans, nil); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"/api/etrans", "/api/etrans/meta", "/api/etrans/1", "/api/etrans/1/file",
		"/api/etrans/settings", "/api/etrans-documents", "/api/etrans/export"} {
		if r := e.admin.do("GET", p, nil); r.status != http.StatusNotFound || errorCode(t, r) != "module_disabled" {
			t.Errorf("止めた電子取引データ %s: %d %s", p, r.status, r.errorMessage())
		}
	}
}

// 登録・訂正・削除・出力・設定は、それぞれ別の権限。持っていない人には 403。
func TestEtransPermissionsAreSeparate(t *testing.T) {
	e := newEtransEnv(t)
	// 見るだけの人
	e.grant("employee", "all", "etrans.record:read")
	viewer := e.h.userWithRole("mieru", "employee", e.salesDept)
	id := e.register(e.admin, etransMeta("ABC商事", "2026-09-16", 1000), httpPDF)

	mustStatus(t, viewer.do("GET", "/api/etrans", nil), http.StatusOK, "見るだけの人の一覧")
	if r := viewer.uploadDocs("/api/etrans", etransMeta("XYZ", "2026-09-16", 1), upFile{"file", "a.pdf", httpPDF}); r.status != http.StatusForbidden {
		t.Errorf("登録の権限なしで登録: %d", r.status)
	}
	if r := viewer.do("PATCH", "/api/etrans/"+itoa(id), map[string]any{"reason": "理由"}); r.status != http.StatusForbidden {
		t.Errorf("訂正の権限なしで訂正: %d", r.status)
	}
	if r := viewer.do("DELETE", "/api/etrans/"+itoa(id), map[string]any{"reason": "理由"}); r.status != http.StatusForbidden {
		t.Errorf("削除の権限なしで削除: %d", r.status)
	}
	if r := viewer.do("GET", "/api/etrans/export", nil); r.status != http.StatusForbidden {
		t.Errorf("出力の権限なしで出力: %d", r.status)
	}
	if r := viewer.do("PUT", "/api/etrans/settings", map[string]any{"retention_years": 10}); r.status != http.StatusForbidden {
		t.Errorf("設定の権限なしで設定: %d", r.status)
	}
	// 設定は見られる（見る権限）
	mustStatus(t, viewer.do("GET", "/api/etrans/settings", nil), http.StatusOK, "設定を見る")
}

func itoa(v int64) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// 範囲の外の記録は、無い記録とまったく同じ答え（404・同じ本文）。有るかどうかを漏らさない。
func TestEtransNoExistenceLeak(t *testing.T) {
	e := newEtransEnv(t)
	e.grant("employee", "department", "etrans.record:read", "etrans.record:create",
		"etrans.record:correct", "etrans.record:delete")
	e.sales = e.h.userWithRole("eigyo1", "employee", e.salesDept)
	e.maker = e.h.userWithRole("seizo1", "employee", e.makerDept)

	meta := etransMeta("ABC商事", "2026-09-16", 1000)
	meta["department_id"] = e.salesDept
	id := e.register(e.sales, meta, httpPDF)

	mustStatus(t, e.sales.do("GET", "/api/etrans/"+itoa(id), nil), http.StatusOK, "自部署の記録")

	outside := e.maker.do("GET", "/api/etrans/"+itoa(id), nil)
	missing := e.maker.do("GET", "/api/etrans/999999", nil)
	if outside.status != http.StatusNotFound || missing.status != http.StatusNotFound {
		t.Fatalf("範囲の外: %d / 無い記録: %d（どちらも 404 のはず）", outside.status, missing.status)
	}
	if string(outside.body) != string(missing.body) {
		t.Errorf("範囲の外と無い記録で答えが違います:\n%s\n%s", outside.body, missing.body)
	}
	// 元ファイルも同じ
	f1 := e.maker.do("GET", "/api/etrans/"+itoa(id)+"/file", nil)
	f2 := e.maker.do("GET", "/api/etrans/999999/file", nil)
	if f1.status != http.StatusNotFound || string(f1.body) != string(f2.body) {
		t.Errorf("元ファイル: %d %s / %d %s", f1.status, f1.body, f2.status, f2.body)
	}
	// 一覧にも出ない
	if items := itemsOf(t, e.maker.do("GET", "/api/etrans", nil)); len(items) != 0 {
		t.Errorf("範囲の外の記録が一覧に出ます: %v", items)
	}
}

// 訂正・差し替え・削除は理由が要る（黙って差し替えさせない）。
func TestEtransNeedsReason(t *testing.T) {
	e := newEtransEnv(t)
	id := e.register(e.admin, etransMeta("ABC商事", "2026-09-16", 1000), httpPDF)

	body := etransMeta("ABC商事", "2026-09-16", 2000)
	body["reason"] = ""
	if r := e.admin.do("PATCH", "/api/etrans/"+itoa(id), body); r.status != http.StatusUnprocessableEntity {
		t.Errorf("理由なしの訂正: %d %s", r.status, r.errorMessage())
	}
	if r := e.admin.do("DELETE", "/api/etrans/"+itoa(id), map[string]any{"reason": "  "}); r.status != http.StatusUnprocessableEntity {
		t.Errorf("理由なしの削除: %d %s", r.status, r.errorMessage())
	}
	r := e.admin.uploadDocs("/api/etrans/"+itoa(id)+"/file", map[string]any{"reason": ""},
		upFile{"file", "v2.pdf", httpPDF + "2"})
	if r.status != http.StatusUnprocessableEntity {
		t.Errorf("理由なしの差し替え: %d %s", r.status, r.errorMessage())
	}

	// 理由を入れれば通り、前の版が残る
	body["reason"] = "金額の入力が誤っていたため"
	mustStatus(t, e.admin.do("PATCH", "/api/etrans/"+itoa(id), body), http.StatusOK, "訂正")
	r = e.admin.uploadDocs("/api/etrans/"+itoa(id)+"/file", map[string]any{"reason": "訂正版を受け取ったため"},
		upFile{"file", "v2.pdf", httpPDF + "2"})
	mustStatus(t, r, http.StatusCreated, "差し替え")

	var got struct {
		CurrentVersion int `json:"current_version"`
		Files          []struct {
			VersionNo int    `json:"version_no"`
			Reason    string `json:"reason"`
			SHA256    string `json:"sha256"`
		} `json:"files"`
		History []struct {
			Action string `json:"action"`
		} `json:"history"`
	}
	e.admin.do("GET", "/api/etrans/"+itoa(id), nil).decode(t, &got)
	if got.CurrentVersion != 2 || len(got.Files) != 2 {
		t.Fatalf("版: %+v", got)
	}
	if len(got.History) != 3 {
		t.Errorf("履歴の件数: %d（登録・訂正・差し替えの 3 件のはず）", len(got.History))
	}
	// 第 1 版も取り出せる
	res, head := e.admin.sendRaw("GET", "/api/etrans/"+itoa(id)+"/file?version=1", nil, "")
	if res.status != http.StatusOK || string(res.body) != httpPDF {
		t.Errorf("第 1 版: %d（%d バイト）", res.status, len(res.body))
	}
	if !strings.Contains(head.Get("Content-Disposition"), "attachment") || head.Get("X-Content-Type-Options") != "nosniff" {
		t.Errorf("見出し: %v", head)
	}
}

// 危険なファイル（ウイルスが見つかった・受け付けない形式）は登録できない。
func TestEtransRefusesUnsafeFile(t *testing.T) {
	e := newEtransEnv(t)
	if r := e.admin.uploadDocs("/api/etrans", etransMeta("ABC", "2026-09-16", 1),
		upFile{"file", "請求書.html", "<html></html>"}); r.status != http.StatusUnprocessableEntity {
		t.Errorf("HTML を受け付けました: %d %s", r.status, r.errorMessage())
	}
	if r := e.admin.uploadDocs("/api/etrans", etransMeta("ABC", "2026-09-16", 1),
		upFile{"file", "請求書.pdf", httpPDF + scantest.Marker}); r.status != http.StatusUnprocessableEntity {
		t.Errorf("ウイルスの見つかったファイルを受け付けました: %d %s", r.status, r.errorMessage())
	}
	// ファイルを選ばないと登録できない
	if r := e.admin.uploadDocs("/api/etrans", etransMeta("ABC", "2026-09-16", 1)); r.status != http.StatusUnprocessableEntity {
		t.Errorf("ファイルなしで登録できました: %d", r.status)
	}
}

// 税務調査用の出力は ZIP で返り、索引・履歴・読み方・元ファイルが入る。
func TestEtransExportOverHTTP(t *testing.T) {
	e := newEtransEnv(t)
	e.register(e.admin, etransMeta("株式会社ABC商事", "2026-09-16", 132000), httpPDF)
	e.register(e.admin, etransMeta("XYZ工業", "2027-01-05", 5000), httpPDF+"x")

	res, head := e.admin.sendRaw("GET", "/api/etrans/export?date_from=2026-04-01&date_to=2026-12-31", nil, "")
	if res.status != http.StatusOK {
		t.Fatalf("出力: %d %s", res.status, res.body)
	}
	if head.Get("Content-Type") != "application/zip" || !strings.Contains(head.Get("Content-Disposition"), "attachment") {
		t.Errorf("見出し: %v", head)
	}
	body := string(res.body)
	for _, want := range []string{"index.csv", "history.csv", "README.txt", "files/"} {
		if !strings.Contains(body, want) {
			t.Errorf("ZIP に %s がありません", want)
		}
	}
	if strings.Contains(body, "XYZ工業") {
		t.Error("期間の外の記録が入りました")
	}
	// 条件に当たらないときは、空の ZIP を作らずに知らせる
	empty, _ := e.admin.sendRaw("GET", "/api/etrans/export?date_from=2030-01-01", nil, "")
	if empty.status != http.StatusConflict {
		t.Errorf("当たらない条件: %d %s", empty.status, empty.body)
	}
	// 出力したことは操作履歴に残る
	var n int
	if err := e.h.db.Read().QueryRowContext(context.Background(),
		`SELECT COUNT(*) FROM audit_log WHERE action = 'etrans_export'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Errorf("操作履歴の件数: %d", n)
	}
}

// 備え付ける書類は、画面用の本文と、取り出せる文字のファイルの両方で返る。
func TestEtransDocuments(t *testing.T) {
	e := newEtransEnv(t)
	var list struct {
		Items []struct {
			Key   string `json:"key"`
			Title string `json:"title"`
		} `json:"items"`
	}
	e.admin.do("GET", "/api/etrans-documents", nil).decode(t, &list)
	if len(list.Items) != 3 {
		t.Fatalf("書類の数: %d", len(list.Items))
	}
	for _, d := range list.Items {
		var got struct {
			Body string `json:"body"`
		}
		e.admin.do("GET", "/api/etrans-documents/"+d.Key, nil).decode(t, &got)
		if len(got.Body) < 200 {
			t.Errorf("%s の本文が短すぎます: %d 文字", d.Key, len(got.Body))
		}
		res, head := e.admin.sendRaw("GET", "/api/etrans-documents/"+d.Key+"?download=1", nil, "")
		if res.status != http.StatusOK || !strings.HasPrefix(head.Get("Content-Type"), "text/plain") {
			t.Errorf("%s の取り出し: %d %s", d.Key, res.status, head.Get("Content-Type"))
		}
	}
	if r := e.admin.do("GET", "/api/etrans-documents/nope", nil); r.status != http.StatusNotFound {
		t.Errorf("知らない書類: %d", r.status)
	}
}

// 保存期間は 7 年か 10 年だけ。変えると、これから登録する記録の満了日が変わる。
func TestEtransRetentionSetting(t *testing.T) {
	e := newEtransEnv(t)
	if r := e.admin.do("PUT", "/api/etrans/settings", map[string]any{"retention_years": 5}); r.status != http.StatusUnprocessableEntity {
		t.Errorf("5 年: %d %s", r.status, r.errorMessage())
	}
	mustStatus(t, e.admin.do("PUT", "/api/etrans/settings", map[string]any{"retention_years": 10}), http.StatusOK, "10 年にする")
	id := e.register(e.admin, etransMeta("ABC商事", "2026-09-16", 1000), httpPDF)
	var got struct {
		RetentionUntil string `json:"retention_until"`
	}
	e.admin.do("GET", "/api/etrans/"+itoa(id), nil).decode(t, &got)
	if got.RetentionUntil != "2036-09-16" {
		t.Errorf("満了日: %s", got.RetentionUntil)
	}
}

// 削除は理由が要り、二度目は 409。ごみ箱の記録が返る。
func TestEtransDeleteTwice(t *testing.T) {
	e := newEtransEnv(t)
	id := e.register(e.admin, etransMeta("ABC商事", "2026-09-16", 1000), httpPDF)
	r := e.admin.do("DELETE", "/api/etrans/"+itoa(id), map[string]any{"reason": "二重に登録したため"})
	mustStatus(t, r, http.StatusOK, "削除")
	var out struct {
		Trash struct {
			ID int64 `json:"id"`
		} `json:"trash"`
	}
	r.decode(t, &out)
	if out.Trash.ID == 0 {
		t.Errorf("ごみ箱の記録が返りません: %s", r.body)
	}
	again := e.admin.do("DELETE", "/api/etrans/"+itoa(id), map[string]any{"reason": "もう一度"})
	if again.status != http.StatusConflict {
		t.Errorf("二度目の削除: %d %s", again.status, again.errorMessage())
	}
}

// 関連づける帳票は、番号から引き、販売の見える範囲でも確かめる。
// 見られない帳票と、無い番号は、まったく同じ答え（404）にする。
func TestEtransLinksUseSalesScope(t *testing.T) {
	e := newEtransEnv(t)
	if _, err := modules.Enable(context.Background(), e.h.db, modules.Invoice, true, nil); err != nil {
		t.Fatal(err)
	}
	// 製造部の請求書を 1 枚（販売の見える範囲の試験のため、担当部署を入れて直に作る）
	now := "2026-09-16T00:00:00Z"
	if _, err := e.h.db.Write().ExecContext(context.Background(), `
        INSERT INTO customer (id, code, name, created_at, updated_at) VALUES (1, 'C-001', 'ABC商事', ?, ?)`, now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := e.h.db.Write().ExecContext(context.Background(), `
        INSERT INTO invoice (id, invoice_no, customer_id, invoiced_on, status, department_id, created_at, updated_at)
        VALUES (7, 'INV-2026-0007', 1, '2026-09-16', 'issued', ?, ?, ?)`, e.makerDept, now, now); err != nil {
		t.Fatal(err)
	}

	id := e.register(e.admin, etransMeta("ABC商事", "2026-09-16", 1000), httpPDF)

	// 番号から引いて結び付けられる（全社の人）
	r := e.admin.do("POST", "/api/etrans/"+itoa(id)+"/links",
		map[string]any{"doc_type": "invoice", "doc_id": 0, "doc_no": "INV-2026-0007"})
	mustStatus(t, r, http.StatusOK, "請求書を結び付ける")

	// 関連帳票番号で探せる
	items := itemsOf(t, e.admin.do("GET", "/api/etrans?doc_no=INV-2026-0007", nil))
	if len(items) != 1 {
		t.Errorf("関連帳票番号で引けません: %v", items)
	}

	// 見られない範囲の請求書と、無い番号は同じ答え
	e.grant("employee", "all", "etrans.record:read", "etrans.record:create", "etrans.record:correct")
	e.grant("employee", "department", "sales.invoice:read")
	sales := e.h.userWithRole("eigyo1", "employee", e.salesDept)
	outside := sales.do("POST", "/api/etrans/"+itoa(id)+"/links",
		map[string]any{"doc_type": "invoice", "doc_id": 0, "doc_no": "INV-2026-0007"})
	missing := sales.do("POST", "/api/etrans/"+itoa(id)+"/links",
		map[string]any{"doc_type": "invoice", "doc_id": 0, "doc_no": "INV-2026-9999"})
	if outside.status != http.StatusNotFound || missing.status != http.StatusNotFound {
		t.Fatalf("範囲の外: %d / 無い番号: %d", outside.status, missing.status)
	}
	if string(outside.body) != string(missing.body) {
		t.Errorf("範囲の外と無い番号で答えが違います:\n%s\n%s", outside.body, missing.body)
	}

	// 結び付きは外せる（記録そのものは残る）
	var got struct {
		Links []struct {
			ID      int64  `json:"id"`
			DocNo   string `json:"doc_no"`
			Visible bool   `json:"visible"`
		} `json:"links"`
	}
	e.admin.do("GET", "/api/etrans/"+itoa(id), nil).decode(t, &got)
	if len(got.Links) != 1 || !got.Links[0].Visible {
		t.Fatalf("関連: %+v", got.Links)
	}
	mustStatus(t, e.admin.do("DELETE", "/api/etrans/"+itoa(id)+"/links/"+itoa(got.Links[0].ID), nil),
		http.StatusOK, "結び付きを外す")
	// 外したあとは、関連が 1 つも無い（空のときは links の項目そのものが出ない）
	var after struct {
		Links []struct {
			ID int64 `json:"id"`
		} `json:"links"`
	}
	e.admin.do("GET", "/api/etrans/"+itoa(id), nil).decode(t, &after)
	if len(after.Links) != 0 {
		t.Errorf("外したあとの関連: %+v", after.Links)
	}
	// 関連帳票番号でも引けなくなる
	if items := itemsOf(t, e.admin.do("GET", "/api/etrans?doc_no=INV-2026-0007", nil)); len(items) != 0 {
		t.Errorf("外したのに関連帳票番号で引けます: %v", items)
	}
}
