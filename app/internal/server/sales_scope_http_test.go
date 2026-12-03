package server_test

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"gyomu/app/internal/approval"
	"gyomu/app/internal/modules"
	"gyomu/app/internal/testfixture"
	"gyomu/app/internal/timeutil"
)

// ---------------------------------------------------------------------------
// 販売のデータの部署ごとの範囲（open-issues P2-1）
//
// 営業部（佐藤）と製造部（田中）が、それぞれお客様・見積・受注・納品・請求・入金を持ち、
// 全社共通のお客様（担当部署なし）にも両方の部署の伝票がある状態を作る。
// 一般社員・閲覧専用・承認者の販売の権限を「自部署」にしたとき、ほかの部署の伝票が
// 一覧・詳細・検索・関連・添付・帳票・出力・変更・承認・集計・ホーム・期限・ほかの機能の選択肢の
// どこからも見えず、ID を直接指定しても取得・変更できないことを確かめる。
// ---------------------------------------------------------------------------

type deptScope struct {
	*harness
	admin, sato, tanaka, tanaka2, viewer *client
	salesDept, mfgDept                   int64
	custA, custB, custS                  int64
	quoteA, quoteB                       int64
	orderA, orderB, orderSA, orderSB     int64
	orderSA2, orderSB2                   int64
	delivA, delivB, delivSA, delivSB     int64
	delivSA2                             int64
	invA, invB, invSA, invSB             int64
	payA, payB                           int64
	no                                   map[string]string // 伝票の番号（検索・出力の確認用）
}

const (
	scopeFrom = "2026-09-01"
	scopeTo   = "2026-09-30"
)

func scopeExec(t *testing.T, h *harness, query string, args ...any) {
	t.Helper()
	if _, err := h.db.Write().ExecContext(context.Background(), query, args...); err != nil {
		t.Fatalf("%v\n%s", err, query)
	}
}

func scopeID(t *testing.T, res response, what string) int64 {
	t.Helper()
	if res.status != http.StatusCreated {
		t.Fatalf("%s: %d %s", what, res.status, res.errorMessage())
	}
	var out struct {
		ID      int64 `json:"id"`
		OrderID int64 `json:"order_id"`
	}
	res.decode(t, &out)
	if out.ID != 0 {
		return out.ID
	}
	return out.OrderID
}

func expectOK(t *testing.T, res response, what string) {
	t.Helper()
	if res.status != http.StatusOK {
		t.Fatalf("%s: %d %s", what, res.status, res.errorMessage())
	}
}

func customerBody(name string, shared bool) map[string]any {
	b := map[string]any{"name": name, "customer_type": "corporate", "closing_day": 31,
		"payment_month_offset": 1, "payment_day": 31, "is_active": true}
	if shared {
		b["department_id"] = nil
	}
	return b
}

func lineBody(item string, qty int, price int) []map[string]any {
	return []map[string]any{{"item_name": item, "quantity": fmt.Sprint(qty), "unit": "式", "unit_price": fmt.Sprint(price), "tax_rate": 10}}
}

// deliverAll は受注の明細を qty ずつ納品する（qty が 0 なら残りすべて）。
func deliver(t *testing.T, c *client, orderID int64, qty int) int64 {
	t.Helper()
	res := c.do("GET", fmt.Sprintf("/api/orders/%d", orderID), nil)
	expectOK(t, res, "受注を開く")
	var o struct {
		Lines []struct {
			ID            int64 `json:"id"`
			QuantityMilli int64 `json:"quantity_milli"`
		} `json:"lines"`
	}
	res.decode(t, &o)
	var lines []map[string]any
	for _, l := range o.Lines {
		q := fmt.Sprint(l.QuantityMilli / 1000)
		if qty > 0 {
			q = fmt.Sprint(qty)
		}
		lines = append(lines, map[string]any{"order_line_id": l.ID, "quantity": q})
	}
	return scopeID(t, c.do("POST", "/api/deliveries", map[string]any{
		"order_id": orderID, "delivered_on": "2026-09-02", "lines": lines}), "納品を登録")
}

// deliveryLines は、請求書の候補から指定の納品の明細 ID を返す（creator から見える候補）。
func deliveryLines(t *testing.T, c *client, customerID, deliveryID int64) []int64 {
	t.Helper()
	res := c.do("GET", fmt.Sprintf("/api/invoice-candidates?customer_id=%d", customerID), nil)
	expectOK(t, res, "請求書の候補")
	var out struct {
		Items []struct {
			DeliveryID int64 `json:"delivery_id"`
			Lines      []struct {
				DeliveryLineID int64 `json:"delivery_line_id"`
			} `json:"lines"`
		} `json:"items"`
	}
	res.decode(t, &out)
	var ids []int64
	for _, it := range out.Items {
		if it.DeliveryID == deliveryID {
			for _, l := range it.Lines {
				ids = append(ids, l.DeliveryLineID)
			}
		}
	}
	if len(ids) == 0 {
		t.Fatalf("納品 %d が請求書の候補にありません", deliveryID)
	}
	return ids
}

func (d *deptScope) invoice(t *testing.T, c *client, customerID, deliveryID int64) int64 {
	t.Helper()
	id := scopeID(t, c.do("POST", "/api/invoices", map[string]any{
		"customer_id": customerID, "invoiced_on": "2026-09-03", "delivery_line_ids": deliveryLines(t, c, customerID, deliveryID),
	}), "請求書を作成")
	expectOK(t, d.admin.do("POST", fmt.Sprintf("/api/invoices/%d/issue", id),
		map[string]any{"version": docVersion(t, d.admin, fmt.Sprintf("/api/invoices/%d", id))}), "請求書を発行")
	return id
}

func (d *deptScope) number(t *testing.T, path, field string) string {
	t.Helper()
	res := d.admin.do("GET", path, nil)
	expectOK(t, res, path)
	var m map[string]any
	res.decode(t, &m)
	s, _ := m[field].(string)
	return s
}

func newDeptScope(t *testing.T) *deptScope {
	t.Helper()
	h := newHarness(t)
	h.setup()
	ctx := context.Background()
	for _, m := range []string{modules.Customer, modules.Quote, modules.Order, modules.Delivery, modules.Invoice,
		modules.Sales, modules.Project, modules.Claim, modules.Deadline} {
		if _, err := modules.Enable(ctx, h.db, m, true, nil); err != nil {
			t.Fatalf("モジュール %s を有効にできません: %v", m, err)
		}
	}
	d := &deptScope{harness: h, no: map[string]string{}}
	d.salesDept = testfixture.Department(t, h.db, "SALES", "営業部", 0)
	d.mfgDept = testfixture.Department(t, h.db, "MFG", "製造部", 0)
	testfixture.User(t, h.db, "sato", "佐藤 一郎", testfixture.Employee(t, h.db, "E001", "佐藤", "一郎", d.salesDept), "employee")
	testfixture.User(t, h.db, "tanaka", "田中 二郎", testfixture.Employee(t, h.db, "E002", "田中", "二郎", d.mfgDept), "employee")
	testfixture.User(t, h.db, "tanaka2", "田中 三郎", testfixture.Employee(t, h.db, "E003", "田中", "三郎", d.mfgDept), "employee")
	testfixture.User(t, h.db, "mfgview", "閲覧 花子", testfixture.Employee(t, h.db, "E004", "閲覧", "花子", d.mfgDept), "viewer")

	// 販売の権限の範囲を「自部署」にする（管理者は全社のまま）。入金の登録も一般社員に持たせて確かめる
	scopeExec(t, h, `UPDATE role_permission SET scope = 'department' WHERE permission LIKE 'sales.%'
        AND role_id IN (SELECT id FROM role WHERE code IN ('employee', 'viewer', 'approver'))`)
	scopeExec(t, h, `INSERT OR REPLACE INTO role_permission (role_id, permission, scope)
        SELECT id, 'sales.payment:create', 'department' FROM role WHERE code = 'employee'`)
	// 受注から案件を作る操作も確かめるため、一般社員に案件の登録を持たせる
	scopeExec(t, h, `INSERT OR REPLACE INTO role_permission (role_id, permission, scope)
        SELECT id, 'project.project:create', 'all' FROM role WHERE code = 'employee'`)

	d.admin = h.login("admin", adminPassword)
	d.sato = h.login("sato", testfixture.TestPassword)
	d.tanaka = h.login("tanaka", testfixture.TestPassword)
	d.tanaka2 = h.login("tanaka2", testfixture.TestPassword)
	d.viewer = h.login("mfgview", testfixture.TestPassword)

	soon := time.Now().In(timeutil.JST).AddDate(0, 0, 3).Format(timeutil.DateLayout)

	// お客様（担当部署は、登録した人の部署。全社共通は管理者が「部署なし」で登録）
	d.custA = scopeID(t, d.sato.do("POST", "/api/customers", customerBody("株式会社営業ルート商事", false)), "営業部のお客様")
	d.custB = scopeID(t, d.tanaka.do("POST", "/api/customers", customerBody("製造ルート工業株式会社", false)), "製造部のお客様")
	d.custS = scopeID(t, d.admin.do("POST", "/api/customers", customerBody("共通取引株式会社", true)), "全社共通のお客様")

	// 見積 → 確定 → 受注
	quote := func(c *client, customerID int64, subject string, price int) int64 {
		id := scopeID(t, c.do("POST", "/api/quotes", map[string]any{
			"customer_id": customerID, "subject": subject, "quoted_on": "2026-09-01", "lines": lineBody(subject, 1, price)}), "見積を作成")
		expectOK(t, c.do("POST", fmt.Sprintf("/api/quotes/%d/confirm", id),
			map[string]any{"version": docVersion(t, c, fmt.Sprintf("/api/quotes/%d", id))}), "見積を確定")
		return id
	}
	convert := func(c *client, quoteID int64) int64 {
		return scopeID(t, c.do("POST", fmt.Sprintf("/api/quotes/%d/convert", quoteID), map[string]any{
			"ordered_on": "2026-09-01", "due_on": soon}), "受注にする")
	}
	order := func(c *client, customerID int64, subject string, qty, price int) int64 {
		return scopeID(t, c.do("POST", "/api/orders", map[string]any{
			"customer_id": customerID, "subject": subject, "ordered_on": "2026-09-01", "due_on": soon,
			"lines": lineBody(subject, qty, price)}), "受注を登録")
	}
	d.quoteA = quote(d.sato, d.custA, "営業部の内装工事", 100000)
	d.orderA = convert(d.sato, d.quoteA)
	d.quoteB = quote(d.tanaka, d.custB, "製造部の設備工事", 200000)
	d.orderB = convert(d.tanaka, d.quoteB)
	d.orderSA = order(d.sato, d.custS, "営業部の共通案件", 1, 30000)
	d.orderSB = order(d.tanaka, d.custS, "製造部の共通案件", 1, 50000)
	d.orderSA2 = order(d.sato, d.custS, "営業部の分納案件", 2, 10000)
	d.orderSB2 = order(d.tanaka, d.custS, "製造部の未納品案件", 1, 40000)

	// 納品（営業部の分納案件は 2 つのうち 1 つだけ、製造部の未納品案件は納品しない）
	d.delivA = deliver(t, d.sato, d.orderA, 0)
	d.delivB = deliver(t, d.tanaka, d.orderB, 0)
	d.delivSA = deliver(t, d.sato, d.orderSA, 0)
	d.delivSB = deliver(t, d.tanaka, d.orderSB, 0)
	d.delivSA2 = deliver(t, d.sato, d.orderSA2, 1)

	// 請求（作成は各部署、発行は管理者）。営業部の分納案件の納品は請求しないで残す
	d.invA = d.invoice(t, d.sato, d.custA, d.delivA)
	d.invB = d.invoice(t, d.tanaka, d.custB, d.delivB)
	d.invSA = d.invoice(t, d.sato, d.custS, d.delivSA)
	d.invSB = d.invoice(t, d.tanaka, d.custS, d.delivSB)

	// 入金（管理者）: 営業部の請求は全額、製造部の請求は一部
	d.payA = scopeID(t, d.admin.do("POST", "/api/payments", map[string]any{
		"customer_id": d.custA, "paid_on": "2026-09-04", "amount": "110000", "method": "transfer",
		"allocations": []map[string]any{{"invoice_id": d.invA, "amount": "110000"}}}), "営業部の入金")
	d.payB = scopeID(t, d.admin.do("POST", "/api/payments", map[string]any{
		"customer_id": d.custB, "paid_on": "2026-09-04", "amount": "100000", "method": "transfer",
		"allocations": []map[string]any{{"invoice_id": d.invB, "amount": "100000"}}}), "製造部の入金")

	d.no["quoteA"] = d.number(t, fmt.Sprintf("/api/quotes/%d", d.quoteA), "quote_no")
	d.no["quoteB"] = d.number(t, fmt.Sprintf("/api/quotes/%d", d.quoteB), "quote_no")
	d.no["orderA"] = d.number(t, fmt.Sprintf("/api/orders/%d", d.orderA), "order_no")
	d.no["orderB"] = d.number(t, fmt.Sprintf("/api/orders/%d", d.orderB), "order_no")
	d.no["orderSA2"] = d.number(t, fmt.Sprintf("/api/orders/%d", d.orderSA2), "order_no")
	d.no["orderSB2"] = d.number(t, fmt.Sprintf("/api/orders/%d", d.orderSB2), "order_no")
	d.no["delivA"] = d.number(t, fmt.Sprintf("/api/deliveries/%d", d.delivA), "delivery_no")
	d.no["delivB"] = d.number(t, fmt.Sprintf("/api/deliveries/%d", d.delivB), "delivery_no")
	d.no["invA"] = d.number(t, fmt.Sprintf("/api/invoices/%d", d.invA), "invoice_no")
	d.no["invB"] = d.number(t, fmt.Sprintf("/api/invoices/%d", d.invB), "invoice_no")
	return d
}

func idsOf(t *testing.T, res response, what string) map[int64]bool {
	t.Helper()
	expectOK(t, res, what)
	var out struct {
		Items []struct {
			ID int64 `json:"id"`
		} `json:"items"`
	}
	res.decode(t, &out)
	m := map[int64]bool{}
	for _, it := range out.Items {
		m[it.ID] = true
	}
	return m
}

// 一覧・詳細・検索・関連・帳票・出力・ほかの機能の選択肢から、ほかの部署の伝票が見えないこと。
func TestSalesDepartmentScopeHidesOtherDepartments(t *testing.T) {
	d := newDeptScope(t)
	tn := d.tanaka

	// 担当部署は、登録した人の部署（全社共通のお客様は部署なし）
	var cust struct {
		Customer struct {
			DepartmentID   *int64 `json:"department_id"`
			DepartmentName string `json:"department_name"`
		} `json:"customer"`
	}
	res := d.admin.do("GET", fmt.Sprintf("/api/customers/%d", d.custA), nil)
	expectOK(t, res, "お客様を開く")
	res.decode(t, &cust)
	if cust.Customer.DepartmentID == nil || *cust.Customer.DepartmentID != d.salesDept || cust.Customer.DepartmentName != "営業部" {
		t.Fatalf("営業部の人が登録したお客様の担当部署: %+v", cust.Customer)
	}

	// --- 一覧 --------------------------------------------------------------
	lists := []struct {
		path        string
		mine, other []int64
	}{
		{"/api/customers", []int64{d.custB, d.custS}, []int64{d.custA}},
		{"/api/quotes", []int64{d.quoteB}, []int64{d.quoteA}},
		{"/api/orders", []int64{d.orderB, d.orderSB, d.orderSB2}, []int64{d.orderA, d.orderSA, d.orderSA2}},
		{"/api/deliveries", []int64{d.delivB, d.delivSB}, []int64{d.delivA, d.delivSA, d.delivSA2}},
		{"/api/invoices", []int64{d.invB, d.invSB}, []int64{d.invA, d.invSA}},
		{"/api/payments", []int64{d.payB}, []int64{d.payA}},
	}
	for _, l := range lists {
		got := idsOf(t, tn.do("GET", l.path, nil), l.path)
		for _, id := range l.mine {
			if !got[id] {
				t.Errorf("%s: 自部署・全社共通の %d が一覧に出ません", l.path, id)
			}
		}
		for _, id := range l.other {
			if got[id] {
				t.Errorf("%s: ほかの部署の %d が一覧に出ます", l.path, id)
			}
		}
		// 管理者（全社）にはすべて出る
		all := idsOf(t, d.admin.do("GET", l.path, nil), l.path)
		for _, id := range append(l.mine, l.other...) {
			if !all[id] {
				t.Errorf("%s: 管理者の一覧に %d が出ません", l.path, id)
			}
		}
	}

	// --- 検索（番号・名前を知っていても出ない） -----------------------------
	for _, path := range []string{
		"/api/customers?q=" + "営業ルート",
		"/api/quotes?q=" + d.no["quoteA"],
		"/api/orders?q=" + d.no["orderA"],
		"/api/deliveries?q=" + d.no["delivA"],
		"/api/invoices?q=" + d.no["invA"],
	} {
		if got := idsOf(t, tn.do("GET", path, nil), path); len(got) != 0 {
			t.Errorf("%s: ほかの部署の伝票が検索で見つかります: %v", path, got)
		}
	}

	// --- 詳細・帳票・関連の選択肢（ID を直接指定しても 404） ------------------
	for _, path := range []string{
		fmt.Sprintf("/api/customers/%d", d.custA),
		fmt.Sprintf("/api/quotes/%d", d.quoteA),
		fmt.Sprintf("/api/quotes/%d/pdf", d.quoteA),
		fmt.Sprintf("/api/quotes/%d/xlsx", d.quoteA),
		fmt.Sprintf("/api/orders/%d", d.orderA),
		fmt.Sprintf("/api/orders/%d", d.orderSA),
		fmt.Sprintf("/api/deliveries/%d", d.delivA),
		fmt.Sprintf("/api/deliveries/%d/pdf", d.delivA),
		fmt.Sprintf("/api/deliveries/%d/xlsx", d.delivA),
		fmt.Sprintf("/api/invoices/%d", d.invA),
		fmt.Sprintf("/api/invoices/%d/pdf", d.invA),
		fmt.Sprintf("/api/invoices/%d/xlsx", d.invA),
		fmt.Sprintf("/api/invoice-candidates?customer_id=%d", d.custA),
		fmt.Sprintf("/api/payments/outstanding?customer_id=%d", d.custA),
		fmt.Sprintf("/api/attachments?owner_type=quote&owner_id=%d", d.quoteA),
	} {
		if res := tn.do("GET", path, nil); res.status != http.StatusNotFound {
			t.Errorf("GET %s: ほかの部署の伝票が %d で返ります（404 のはず）", path, res.status)
		}
	}
	// 自部署の伝票の詳細・帳票は開ける
	for _, path := range []string{
		fmt.Sprintf("/api/quotes/%d/pdf", d.quoteB), fmt.Sprintf("/api/invoices/%d/xlsx", d.invB),
		fmt.Sprintf("/api/customers/%d", d.custS),
	} {
		expectOK(t, tn.do("GET", path, nil), path)
	}

	// --- 全社共通のお客様の画面・候補には、自部署の伝票だけ ------------------
	var detail struct {
		Recent struct {
			Orders []struct {
				ID int64 `json:"id"`
			} `json:"orders"`
			Invoices []struct {
				ID int64 `json:"id"`
			} `json:"invoices"`
			Deliveries []struct {
				ID int64 `json:"id"`
			} `json:"deliveries"`
		} `json:"recent"`
	}
	res = tn.do("GET", fmt.Sprintf("/api/customers/%d", d.custS), nil)
	res.decode(t, &detail)
	for _, o := range detail.Recent.Orders {
		if o.ID == d.orderSA || o.ID == d.orderSA2 {
			t.Errorf("全社共通のお客様の画面に、ほかの部署の受注 %d が出ます", o.ID)
		}
	}
	for _, o := range detail.Recent.Invoices {
		if o.ID == d.invSA {
			t.Error("全社共通のお客様の画面に、ほかの部署の請求書が出ます")
		}
	}
	for _, o := range detail.Recent.Deliveries {
		if o.ID == d.delivSA || o.ID == d.delivSA2 {
			t.Error("全社共通のお客様の画面に、ほかの部署の納品が出ます")
		}
	}
	res = tn.do("GET", fmt.Sprintf("/api/invoice-candidates?customer_id=%d", d.custS), nil)
	expectOK(t, res, "請求書の候補")
	if strings.Contains(string(res.body), fmt.Sprintf(`"delivery_id":%d`, d.delivSA2)) {
		t.Error("請求書の候補に、ほかの部署の未請求の納品が出ます")
	}
	res = tn.do("GET", fmt.Sprintf("/api/payments/outstanding?customer_id=%d", d.custS), nil)
	if got := idsOf(t, res, "入金待ちの請求書"); got[d.invSA] || !got[d.invSB] {
		t.Errorf("入金待ちの請求書（全社共通のお客様）: %v", got)
	}

	// --- 出力（CSV）に、ほかの部署の行が入らない -----------------------------
	exports := []struct {
		path, mine, other string
	}{
		{"/api/customers/export?format=csv", "製造ルート工業", "営業ルート商事"},
		{"/api/quotes/export?format=csv", d.no["quoteB"], d.no["quoteA"]},
		{"/api/orders/export?format=csv", d.no["orderB"], d.no["orderA"]},
		{"/api/deliveries/export?format=csv", d.no["delivB"], d.no["delivA"]},
		{"/api/invoices/export?format=csv", d.no["invB"], d.no["invA"]},
		{"/api/payments/export?format=csv", d.no["invB"], d.no["invA"]},
	}
	for _, e := range exports {
		res := tn.do("GET", e.path, nil)
		expectOK(t, res, e.path)
		body := string(res.body)
		if !strings.Contains(body, e.mine) || strings.Contains(body, e.other) {
			t.Errorf("%s: 自部署の %q を含み、ほかの部署の %q を含まないはず:\n%s", e.path, e.mine, e.other, body)
		}
	}

	// --- 二重登録の候補: ほかの部署のお客様は名前を出さず件数だけ -----------------
	res = tn.do("GET", "/api/customers/duplicates?name="+"株式会社営業ルート商事", nil)
	expectOK(t, res, "重複の候補")
	var dup struct {
		Items  []any `json:"items"`
		Hidden int   `json:"hidden_count"`
	}
	res.decode(t, &dup)
	if len(dup.Items) != 0 || dup.Hidden != 1 || strings.Contains(string(res.body), "営業ルート") {
		t.Errorf("重複の候補にほかの部署のお客様の中身が出ます: %s", res.body)
	}

	// --- ほかの機能の選択肢（クレーム・案件）にも出ない ------------------------
	res = tn.do("GET", "/api/pick/customers", nil)
	expectOK(t, res, "お客様の選択肢")
	if body := string(res.body); strings.Contains(body, "営業ルート") || !strings.Contains(body, "製造ルート") || !strings.Contains(body, "共通取引") {
		t.Errorf("お客様の選択肢: %s", body)
	}
	res = tn.do("GET", "/api/projects/order-options", nil)
	expectOK(t, res, "案件にする受注の選択肢")
	if body := string(res.body); strings.Contains(body, d.no["orderA"]) || strings.Contains(body, d.no["orderSA2"]) || !strings.Contains(body, d.no["orderB"]) {
		t.Errorf("案件にする受注の選択肢にほかの部署の受注が出ます: %s", body)
	}

	// --- 期限の一覧（受注の納期）: ほかの部署の受注は出ない ---------------------
	expectOK(t, d.admin.do("POST", "/api/deadlines/scan", nil), "期限の見回り")
	res = tn.do("GET", "/api/deadlines", nil)
	expectOK(t, res, "期限の一覧")
	if body := string(res.body); strings.Contains(body, d.no["orderSA2"]) || !strings.Contains(body, d.no["orderSB2"]) {
		t.Errorf("期限の一覧にほかの部署の受注が出る（または自部署の受注が出ない）: %s", body)
	}
	var dl struct {
		Items []struct {
			ID    int64  `json:"id"`
			Title string `json:"title"`
		} `json:"items"`
	}
	res = d.admin.do("GET", "/api/deadlines", nil)
	res.decode(t, &dl)
	for _, it := range dl.Items {
		if strings.Contains(it.Title, d.no["orderSA2"]) {
			if r := tn.do("POST", fmt.Sprintf("/api/deadlines/%d/done", it.ID), nil); r.status == http.StatusOK {
				t.Error("ほかの部署の受注の期限を完了にできてしまいます")
			}
		}
	}
}

// ほかの部署の伝票は、ID を直接指定しても変更・操作・参照先への指定ができないこと。
func TestSalesDepartmentScopeBlocksChanges(t *testing.T) {
	d := newDeptScope(t)
	tn := d.tanaka

	// 添付: 営業部の見積に付けた資料は、製造部の人には見えず、付け足しもできない
	up := d.sato.upload("quote", d.quoteA, "見積の資料.pdf", []byte("%PDF-1.4 test"))
	if up.status != http.StatusCreated {
		t.Fatalf("添付できません: %d %s", up.status, up.errorMessage())
	}
	var att struct {
		ID int64 `json:"id"`
	}
	up.decode(t, &att)
	if res := tn.do("GET", fmt.Sprintf("/api/attachments/%d/download", att.ID), nil); res.status != http.StatusNotFound {
		t.Errorf("ほかの部署の見積の添付をダウンロードできます: %d", res.status)
	}
	if res := tn.upload("quote", d.quoteA, "x.pdf", []byte("%PDF-1.4")); res.status != http.StatusNotFound {
		t.Errorf("ほかの部署の見積に添付できます: %d", res.status)
	}
	if res := tn.do("DELETE", fmt.Sprintf("/api/attachments/%d", att.ID), nil); res.status == http.StatusOK {
		t.Error("ほかの部署の見積の添付を削除できます")
	}

	quoteBody := map[string]any{"customer_id": d.custA, "subject": "書き換え", "quoted_on": "2026-09-01",
		"lines": lineBody("書き換え", 1, 1)}
	cases := []struct {
		method, path string
		body         any
	}{
		{"PATCH", fmt.Sprintf("/api/customers/%d", d.custA), customerBody("書き換え", false)},
		{"POST", fmt.Sprintf("/api/customers/%d/contacts", d.custA), map[string]any{"name": "侵入"}},
		{"POST", fmt.Sprintf("/api/customers/%d/activities", d.custA), map[string]any{"occurred_on": "2026-09-05", "kind": "call", "summary": "侵入"}},
		{"PUT", fmt.Sprintf("/api/quotes/%d", d.quoteA), quoteBody},
		{"POST", fmt.Sprintf("/api/quotes/%d/lost", d.quoteA), map[string]any{"reason": "侵入"}},
		{"POST", fmt.Sprintf("/api/quotes/%d/revise", d.quoteA), map[string]any{}},
		{"POST", fmt.Sprintf("/api/quotes/%d/duplicate", d.quoteA), map[string]any{}},
		{"POST", fmt.Sprintf("/api/quotes/%d/convert", d.quoteA), map[string]any{}},
		{"PUT", fmt.Sprintf("/api/orders/%d", d.orderSA2), map[string]any{"customer_id": d.custS, "subject": "書き換え",
			"ordered_on": "2026-09-01", "lines": lineBody("書き換え", 2, 1)}},
		{"POST", "/api/deliveries", map[string]any{"order_id": d.orderSA2, "delivered_on": "2026-09-05",
			"lines": []map[string]any{{"order_line_id": 1, "quantity": "1"}}}},
		{"POST", fmt.Sprintf("/api/invoices/%d/discard", d.invA), map[string]any{"reason": "侵入"}},
		{"POST", "/api/projects", map[string]any{"order_id": d.orderA}},
	}
	for _, c := range cases {
		if res := tn.do(c.method, c.path, c.body); res.status != http.StatusNotFound {
			t.Errorf("%s %s: ほかの部署の伝票を操作できる（%d %s）", c.method, c.path, res.status, res.errorMessage())
		}
	}

	// 参照先の指定: ほかの部署のお客様・納品・請求書は、入力で指定しても使えない（入力の誤りとして拒否）
	refs := []struct {
		what, path, field string
		body              map[string]any
	}{
		{"ほかの部署のお客様の見積", "/api/quotes", "customer_id", map[string]any{"customer_id": d.custA, "subject": "侵入",
			"quoted_on": "2026-09-05", "lines": lineBody("侵入", 1, 1)}},
		{"ほかの部署のお客様の受注", "/api/orders", "customer_id", map[string]any{"customer_id": d.custA, "subject": "侵入",
			"ordered_on": "2026-09-05", "lines": lineBody("侵入", 1, 1)}},
		{"ほかの部署の納品を請求", "/api/invoices", "delivery_line_ids", map[string]any{"customer_id": d.custS,
			"invoiced_on": "2026-09-05", "delivery_line_ids": deliveryLines(t, d.sato, d.custS, d.delivSA2)}},
		{"ほかの部署の請求書へ入金を充当", "/api/payments", "allocations", map[string]any{"customer_id": d.custS,
			"paid_on": "2026-09-05", "amount": "1000", "allocations": []map[string]any{{"invoice_id": d.invSA, "amount": "1000"}}}},
		{"ほかの部署のお客様の入金", "/api/payments", "customer_id", map[string]any{"customer_id": d.custA,
			"paid_on": "2026-09-05", "amount": "1000"}},
		{"ほかの部署のお客様のクレーム", "/api/claims", "customer_id", map[string]any{"customer_id": d.custA,
			"received_on": "2026-09-05", "channel": "phone", "severity": "normal", "title": "侵入"}},
		{"ほかの部署を担当部署にしたお客様", "/api/customers", "department_id", map[string]any{"name": "侵入商事",
			"customer_type": "corporate", "closing_day": 31, "payment_month_offset": 1, "payment_day": 31,
			"is_active": true, "department_id": d.salesDept}},
	}
	for _, r := range refs {
		res := tn.do("POST", r.path, r.body)
		if res.status != http.StatusUnprocessableEntity || !strings.Contains(string(res.body), `"`+r.field+`"`) {
			t.Errorf("%s: 拒否されない（%d %s）", r.what, res.status, res.body)
		}
	}

	// 自動の充当は、見られる請求書にだけ行う（入金予定日の早いほかの部署の請求書に充当しない）
	scopeID(t, tn.do("POST", "/api/payments", map[string]any{
		"customer_id": d.custS, "paid_on": "2026-09-05", "amount": "55000", "auto_allocate": true}), "自動の充当")
	var inv struct {
		PaidAmount int64 `json:"paid_amount"`
	}
	res := d.admin.do("GET", fmt.Sprintf("/api/invoices/%d", d.invSA), nil)
	res.decode(t, &inv)
	if inv.PaidAmount != 0 {
		t.Errorf("ほかの部署の請求書に自動で充当されました: %d 円", inv.PaidAmount)
	}
	res = d.admin.do("GET", fmt.Sprintf("/api/invoices/%d", d.invSB), nil)
	res.decode(t, &inv)
	if inv.PaidAmount != 55000 {
		t.Errorf("自部署の請求書への充当: %d 円（55,000 円のはず）", inv.PaidAmount)
	}

	// 担当部署をほかの部署へ移すこともできない
	qb2 := scopeID(t, tn.do("POST", "/api/quotes", map[string]any{"customer_id": d.custB, "subject": "作成中",
		"quoted_on": "2026-09-05", "lines": lineBody("作成中", 1, 1000)}), "作成中の見積")
	res = tn.do("PUT", fmt.Sprintf("/api/quotes/%d", qb2), map[string]any{"customer_id": d.custB, "subject": "作成中",
		"quoted_on": "2026-09-05", "lines": lineBody("作成中", 1, 1000), "department_id": d.salesDept,
		"version": docVersion(t, tn, fmt.Sprintf("/api/quotes/%d", qb2))})
	if res.status != http.StatusUnprocessableEntity || !strings.Contains(string(res.body), "department_id") {
		t.Errorf("担当部署をほかの部署へ移せてしまいます: %d %s", res.status, res.body)
	}

	// 見る範囲と変える範囲が違う役割: 見られても、変える範囲の外なら 403
	scopeExec(t, d.harness, `UPDATE role_permission SET scope = 'self' WHERE permission = 'sales.quote:update'
        AND role_id = (SELECT id FROM role WHERE code = 'employee')`)
	expectOK(t, d.tanaka2.do("GET", fmt.Sprintf("/api/quotes/%d", qb2), nil), "同じ部署の見積を開く")
	res = d.tanaka2.do("PUT", fmt.Sprintf("/api/quotes/%d", qb2), map[string]any{"customer_id": d.custB, "subject": "他人が変更",
		"quoted_on": "2026-09-05", "lines": lineBody("他人が変更", 1, 1000)})
	if res.status != http.StatusForbidden {
		t.Errorf("変える範囲（自分のみ）の外の見積を変更できます: %d %s", res.status, res.errorMessage())
	}
	expectOK(t, tn.do("PUT", fmt.Sprintf("/api/quotes/%d", qb2), map[string]any{"customer_id": d.custB, "subject": "本人が変更",
		"quoted_on": "2026-09-05", "lines": lineBody("本人が変更", 1, 1000),
		"version": docVersion(t, tn, fmt.Sprintf("/api/quotes/%d", qb2))}), "作成した本人の変更")
}

// 集計・ホーム・お客様の一覧の金額に、ほかの部署の金額が入らないこと。
func TestSalesDepartmentScopeTotals(t *testing.T) {
	d := newDeptScope(t)

	type report struct {
		Total int64 `json:"total"`
		Rows  []struct {
			Label  string `json:"label"`
			Amount int64  `json:"amount"`
		} `json:"rows"`
		Notes []string `json:"notes"`
	}
	get := func(c *client, basis, group string) report {
		t.Helper()
		res := c.do("GET", fmt.Sprintf("/api/sales/report?basis=%s&group_by=%s&from=%s&to=%s", basis, group, scopeFrom, scopeTo), nil)
		expectOK(t, res, "売上の集計")
		var r report
		res.decode(t, &r)
		return r
	}
	// 製造部の閲覧専用（自部署）: 受注 220,000＋55,000＋44,000、納品 220,000＋55,000、入金 100,000
	want := map[string]int64{"order": 319000, "delivery": 275000, "payment": 100000}
	for basis, total := range want {
		r := get(d.viewer, basis, "month")
		if r.Total != total {
			t.Errorf("%s: 製造部の集計 %d 円（%d 円のはず。ほかの部署の金額が入っていないか）", basis, r.Total, total)
		}
		if !strings.Contains(strings.Join(r.Notes, ""), "見る権限の範囲") {
			t.Errorf("%s: 範囲を絞った集計である注記がありません: %v", basis, r.Notes)
		}
		byDept := get(d.viewer, basis, "department")
		for _, row := range byDept.Rows {
			if row.Label == "営業部" {
				t.Errorf("%s: 部署別の集計に営業部の行が出ます（%d 円）", basis, row.Amount)
			}
		}
	}
	// 管理者（全社）: 受注 165,000＋319,000、納品 154,000＋275,000、入金 110,000＋100,000
	for basis, total := range map[string]int64{"order": 484000, "delivery": 429000, "payment": 210000} {
		if r := get(d.admin, basis, "month"); r.Total != total {
			t.Errorf("%s: 全社の集計 %d 円（%d 円のはず）", basis, r.Total, total)
		}
	}
	// 3 基準の並び・出力も同じ範囲
	res := d.viewer.do("GET", fmt.Sprintf("/api/sales/comparison?from=%s&to=%s", scopeFrom, scopeTo), nil)
	expectOK(t, res, "3 基準の比較")
	var cmp struct {
		Totals map[string]int64 `json:"totals"`
	}
	res.decode(t, &cmp)
	if cmp.Totals["order"] != 319000 || cmp.Totals["delivery"] != 275000 || cmp.Totals["payment"] != 100000 {
		t.Errorf("3 基準の比較にほかの部署の金額が入ります: %v", cmp.Totals)
	}
	res = d.viewer.do("GET", fmt.Sprintf("/api/sales/report/export?basis=order&group_by=customer&from=%s&to=%s&format=csv", scopeFrom, scopeTo), nil)
	expectOK(t, res, "集計の出力")
	if body := string(res.body); strings.Contains(body, "営業ルート") || !strings.Contains(body, "319000") {
		t.Errorf("集計の出力にほかの部署の金額が入ります:\n%s", body)
	}

	// ホーム: 製造部の一般社員の未入金は 120,000（B の残り）＋55,000（共通のお客様の製造部の分）
	res = d.tanaka.do("GET", "/api/dashboard", nil)
	expectOK(t, res, "ホーム")
	var dash struct {
		Sales map[string]int64 `json:"sales"`
	}
	res.decode(t, &dash)
	if dash.Sales["unpaid_amount"] != 175000 || dash.Sales["invoices_unpaid"] != 2 || dash.Sales["orders_open"] != 1 {
		t.Errorf("ホームの販売の件数・金額にほかの部署の分が入ります: %v", dash.Sales)
	}

	// お客様の一覧: 全社共通のお客様の「未入金」「進行中の受注」は自部署の伝票の分だけ
	res = d.tanaka.do("GET", "/api/customers", nil)
	expectOK(t, res, "お客様の一覧")
	var list struct {
		Items []struct {
			ID             int64 `json:"id"`
			UnpaidAmount   int64 `json:"unpaid_amount"`
			OpenOrderCount int   `json:"open_order_count"`
		} `json:"items"`
	}
	res.decode(t, &list)
	for _, c := range list.Items {
		if c.ID == d.custS && (c.UnpaidAmount != 55000 || c.OpenOrderCount != 1) {
			t.Errorf("全社共通のお客様の未入金 %d 円・進行中の受注 %d 件（55,000 円・1 件のはず）", c.UnpaidAmount, c.OpenOrderCount)
		}
	}
}

// 範囲の外の見積でも、その見積の承認を頼まれている人は承認の判断のために見られる（承認が済めば見られない）。
func TestSalesDepartmentScopeApproverCanViewPendingDocument(t *testing.T) {
	d := newDeptScope(t)
	kojoID := testfixture.User(t, d.db, "kojo", "工場長", testfixture.Employee(t, d.db, "E009", "工場", "長", d.mfgDept), "approver")
	kojo := d.login("kojo", testfixture.TestPassword)
	testfixture.EnableApprovalTarget(t, d.db, "quote_confirm")
	testfixture.Route(t, d.db, "quote_confirm", "見積の承認", 100, "",
		testfixture.RouteStep{StepNo: 1, Name: "工場長", ApproverKind: approval.ApproverUser, ApproverUserID: kojoID})

	qa2 := scopeID(t, d.sato.do("POST", "/api/quotes", map[string]any{"customer_id": d.custA, "subject": "承認の依頼",
		"quoted_on": "2026-09-05", "lines": lineBody("承認の依頼", 1, 5000)}), "見積")
	expectOK(t, d.sato.do("POST", fmt.Sprintf("/api/quotes/%d/submit", qa2), map[string]any{"comment": "お願いします"}), "承認の申請")

	expectOK(t, kojo.do("GET", fmt.Sprintf("/api/quotes/%d", qa2), nil), "承認を頼まれた見積を開く")
	expectOK(t, kojo.do("GET", fmt.Sprintf("/api/quotes/%d/pdf", qa2), nil), "承認を頼まれた見積の PDF")
	if res := d.tanaka.do("GET", fmt.Sprintf("/api/quotes/%d", qa2), nil); res.status != http.StatusNotFound {
		t.Errorf("承認を頼まれていないほかの部署の人が見積を開けます: %d", res.status)
	}
	// 承認を頼まれていても、範囲の外の伝票は変えられない
	if res := kojo.do("PUT", fmt.Sprintf("/api/quotes/%d", qa2), map[string]any{"customer_id": d.custA, "subject": "x",
		"quoted_on": "2026-09-05", "lines": lineBody("x", 1, 1)}); res.status != http.StatusNotFound && res.status != http.StatusForbidden {
		t.Errorf("承認者が範囲の外の見積を変更できます: %d", res.status)
	}

	res := kojo.do("GET", "/api/approvals?view=pending", nil)
	expectOK(t, res, "承認待ち")
	var pend struct {
		Items []struct {
			ID int64 `json:"id"`
		} `json:"items"`
	}
	res.decode(t, &pend)
	if len(pend.Items) != 1 {
		t.Fatalf("承認待ちが %d 件", len(pend.Items))
	}
	expectOK(t, kojo.do("POST", fmt.Sprintf("/api/approvals/%d/act", pend.Items[0].ID), map[string]any{"action": "approve",
		"version": docVersion(t, kojo, fmt.Sprintf("/api/approvals/%d", pend.Items[0].ID))}), "承認")
	if res := kojo.do("GET", fmt.Sprintf("/api/quotes/%d", qa2), nil); res.status != http.StatusNotFound {
		t.Errorf("承認が済んだあとも、範囲の外の見積を開けます: %d", res.status)
	}
}
