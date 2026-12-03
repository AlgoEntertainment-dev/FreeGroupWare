package server_test

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	"gyomu/app/internal/modules"
	"gyomu/app/internal/timeutil"
)

// ---------------------------------------------------------------------------
// 販売の日付の境目（年度末・年末年始・月末・うるう年）をテスト用の時計と API で確かめる。
//
// 伝票の日付は画面で選ぶ「日付だけ」の項目。サーバーの時計が効くのは、日付を空にしたときの既定（今日）・
// 集計の既定の期間・支払期限を過ぎたかどうか。業務の DB の日時は書き換えない。データは架空のもの。
// ---------------------------------------------------------------------------

type clockSales struct {
	*harness
	clk   *timeutil.ManualClock
	admin *client
}

func newClockSales(t *testing.T, start time.Time) *clockSales {
	t.Helper()
	h, clk := newClockHarness(t, start, longSessions)
	for _, m := range []string{modules.Quote, modules.Sales} {
		if _, err := modules.Enable(context.Background(), h.db, m, true, nil); err != nil {
			t.Fatalf("モジュール %s を有効にできません: %v", m, err)
		}
	}
	return &clockSales{harness: h, clk: clk, admin: h.login("admin", adminPassword)}
}

// customer は顧客を登録する（締日・支払月のずれ・支払日。31 は月末）。
func (s *clockSales) customer(name string, closing, offset, payDay int) int64 {
	s.t.Helper()
	return createdID(s.t, s.admin.do("POST", "/api/customers", map[string]any{
		"name": name, "customer_type": "corporate", "closing_day": closing,
		"payment_month_offset": offset, "payment_day": payDay, "is_active": true}), "顧客の登録 "+name)
}

// detail は伝票（kind: quotes / orders / deliveries / invoices）の詳細を返す。
func (s *clockSales) detail(kind string, id int64) map[string]any {
	s.t.Helper()
	res := s.admin.do("GET", fmt.Sprintf("/api/%s/%d", kind, id), nil)
	expectOK(s.t, res, kind+" の詳細")
	var m map[string]any
	res.decode(s.t, &m)
	return m
}

var numberField = map[string]string{"quotes": "quote_no", "orders": "order_no", "deliveries": "delivery_no", "invoices": "invoice_no"}

func (s *clockSales) numberOf(kind string, id int64) string {
	s.t.Helper()
	v, _ := s.detail(kind, id)[numberField[kind]].(string)
	return v
}

// versionOf は伝票の版（画面が読み込んだときの版。状態を変える操作は、これを送らないと断られる）。
func (s *clockSales) versionOf(kind string, id int64) int {
	s.t.Helper()
	v, _ := s.detail(kind, id)["version"].(float64)
	return int(v)
}

func (s *clockSales) quote(customerID int64, quotedOn string) int64 {
	s.t.Helper()
	return scopeID(s.t, s.admin.do("POST", "/api/quotes", map[string]any{
		"customer_id": customerID, "subject": "設備の点検 " + quotedOn, "quoted_on": quotedOn,
		"lines": lineBody("設備の点検", 1, 100000)}), "見積の作成 "+quotedOn)
}

// convert は見積を確定して受注にする。受注日は空で送る（サーバーの時計の今日になる）。
func (s *clockSales) convert(quoteID int64) int64 {
	s.t.Helper()
	expectOK(s.t, s.admin.do("POST", fmt.Sprintf("/api/quotes/%d/confirm", quoteID), map[string]any{"version": s.versionOf("quotes", quoteID)}), "見積の確定")
	return scopeID(s.t, s.admin.do("POST", fmt.Sprintf("/api/quotes/%d/convert", quoteID), map[string]any{
		"ordered_on": "", "due_on": "2027-05-31"}), "受注への変換")
}

// order は受注を登録する（明細 1 行・税 10%）。
func (s *clockSales) order(customerID int64, orderedOn string, price int) int64 {
	s.t.Helper()
	return scopeID(s.t, s.admin.do("POST", "/api/orders", map[string]any{
		"customer_id": customerID, "subject": "部品の納入 " + orderedOn, "ordered_on": orderedOn, "due_on": orderedOn,
		"lines": lineBody("部品", 1, price)}), "受注の登録 "+orderedOn)
}

// deliverOn は受注の明細をすべて、deliveredOn の日付で納品する。
func (s *clockSales) deliverOn(orderID int64, deliveredOn string) int64 {
	s.t.Helper()
	res := s.admin.do("GET", fmt.Sprintf("/api/orders/%d", orderID), nil)
	expectOK(s.t, res, "受注を開く")
	var o struct {
		Lines []struct {
			ID            int64 `json:"id"`
			QuantityMilli int64 `json:"quantity_milli"`
		} `json:"lines"`
	}
	res.decode(s.t, &o)
	var lines []map[string]any
	for _, l := range o.Lines {
		lines = append(lines, map[string]any{"order_line_id": l.ID, "quantity": fmt.Sprint(l.QuantityMilli / 1000)})
	}
	return scopeID(s.t, s.admin.do("POST", "/api/deliveries", map[string]any{
		"order_id": orderID, "delivered_on": deliveredOn, "lines": lines}), "納品の登録 "+deliveredOn)
}

// invoice は納品から請求書を作って発行する（支払期限は空で送り、顧客の締日・支払日から決めさせる）。
func (s *clockSales) invoice(customerID, deliveryID int64, invoicedOn string) int64 {
	s.t.Helper()
	id := scopeID(s.t, s.admin.do("POST", "/api/invoices", map[string]any{
		"customer_id": customerID, "invoiced_on": invoicedOn,
		"delivery_line_ids": deliveryLines(s.t, s.admin, customerID, deliveryID)}), "請求書の作成 "+invoicedOn)
	expectOK(s.t, s.admin.do("POST", fmt.Sprintf("/api/invoices/%d/issue", id), map[string]any{"version": s.versionOf("invoices", id)}), "請求書の発行")
	return id
}

// setFiscalStart は会社情報の年度の開始月を変える（画面と同じく、読んだものを変えて保存する）。
func (s *clockSales) setFiscalStart(month int) {
	s.t.Helper()
	res := s.admin.do("GET", "/api/company", nil)
	expectOK(s.t, res, "会社情報")
	var body map[string]any
	res.decode(s.t, &body)
	body["fiscal_year_start_month"] = month
	expectOK(s.t, s.admin.do("PATCH", "/api/company", body), "年度の開始月の変更")
}

// 採番の年度は伝票の日付で決まる（会社情報の年度の開始月。既定は 4 月）。作った時刻（サーバーの時計）ではない。
//   - 年度末の 3/31 と 4/1 で番号の年度が変わる。あとから 3/31 の日付で作った見積は、前の年度の続きの番号
//   - 見積を受注にするとき受注日を空にすると、サーバーの時計の今日が受注日になり、その年度の番号になる
//     （3/31 23:59:30 は 2026 年度、4/1 0:00:30 は 2027 年度）
//   - 納品・請求も、それぞれの日付の年度の番号（作ったのが 4/1 でも、日付が 3/31 なら前の年度）
//   - 年度の開始月を 1 月に変えると、3/31 の見積は「2027」の番号になる（すでに使った番号の続きで、重ならない）
func TestClockDocumentNumbersFollowTheFiscalYearOfTheDocumentDate(t *testing.T) {
	s := newClockSales(t, jst(2027, 3, 31, 23, 58, 0))
	cust := s.customer("株式会社 年度末商事", 31, 1, 31)

	qA := s.quote(cust, "2027-03-31")
	qB := s.quote(cust, "2027-04-01")
	qC := s.quote(cust, "2027-03-31")
	for id, want := range map[int64]string{qA: "Q-2026-0001", qB: "Q-2027-0001", qC: "Q-2026-0002"} {
		if got := s.numberOf("quotes", id); got != want {
			t.Errorf("見積 %d の番号 = %s（想定 %s）", id, got, want)
		}
	}

	s.clk.Set(jst(2027, 3, 31, 23, 59, 30))
	oA := s.convert(qA)
	s.clk.Set(jst(2027, 4, 1, 0, 0, 30))
	oC := s.convert(qC)
	for id, want := range map[int64][2]string{oA: {"O-2026-0001", "2027-03-31"}, oC: {"O-2027-0001", "2027-04-01"}} {
		d := s.detail("orders", id)
		if d["order_no"] != want[0] || d["ordered_on"] != want[1] {
			t.Errorf("受注 %d: %v・%v（想定 %s・%s）", id, d["order_no"], d["ordered_on"], want[0], want[1])
		}
	}

	// 時計は 4/1。3/31 の日付の納品・請求は 2026 年度の番号
	dA := s.deliverOn(oA, "2027-03-31")
	dC := s.deliverOn(oC, "2027-04-01")
	iA := s.invoice(cust, dA, "2027-03-31")
	iC := s.invoice(cust, dC, "2027-04-01")
	for _, c := range []struct {
		kind string
		id   int64
		want string
	}{{"deliveries", dA, "D-2026-0001"}, {"deliveries", dC, "D-2027-0001"}, {"invoices", iA, "I-2026-0001"}, {"invoices", iC, "I-2027-0001"}} {
		if got := s.numberOf(c.kind, c.id); got != c.want {
			t.Errorf("%s %d の番号 = %s（想定 %s）", c.kind, c.id, got, c.want)
		}
	}

	s.setFiscalStart(1)
	if got := s.numberOf("quotes", s.quote(cust, "2027-03-31")); got != "Q-2027-0002" {
		t.Errorf("年度の開始月を 1 月にしたあとの 3/31 の見積の番号 = %s（想定 Q-2027-0002）", got)
	}
}

type salesReport struct {
	From  string `json:"from"`
	To    string `json:"to"`
	Total int64  `json:"total"`
	Rows  []struct {
		Key    string `json:"key"`
		Amount int64  `json:"amount"`
	} `json:"rows"`
}

func (r salesReport) amounts() map[string]int64 {
	m := map[string]int64{}
	for _, row := range r.Rows {
		m[row.Key] = row.Amount
	}
	return m
}

func (s *clockSales) report(basis, groupBy, from, to string) salesReport {
	s.t.Helper()
	res := s.admin.do("GET", fmt.Sprintf("/api/sales/report?basis=%s&group_by=%s&from=%s&to=%s", basis, groupBy, from, to), nil)
	expectOK(s.t, res, "売上の集計 "+basis)
	var out salesReport
	res.decode(s.t, &out)
	return out
}

func sameAmounts(got, want map[string]int64) bool {
	if len(got) != len(want) {
		return false
	}
	for k, v := range want {
		if got[k] != v {
			return false
		}
	}
	return true
}

// 売上の集計は、選んだ基準の日付（受注日・納品日・入金日）の月・年に入る。年末（12/31）に受け、年明け（1/4）に納め、
// 2 月末に入金された取引は、受注では 2026 年 12 月、納品では 2027 年 1 月、入金では 2027 年 2 月の売上。
// 期間の両端の日を含む。期間を指定しないときは、サーバーの時計の今日を含む年度の初めから今日まで（年度の境目で切り替わる）。
func TestClockSalesTotalsByBasisAcrossMonthAndYearEnd(t *testing.T) {
	s := newClockSales(t, jst(2027, 3, 31, 12, 0, 0))
	cust := s.customer("株式会社 年末年始商会", 31, 1, 31)

	oX := s.order(cust, "2026-12-31", 100000) // 税込 110,000
	iX := s.invoice(cust, s.deliverOn(oX, "2027-01-04"), "2027-01-31")
	s.order(cust, "2027-01-01", 50000) // 税込 55,000（まだ納めていない）
	scopeID(t, s.admin.do("POST", "/api/payments", map[string]any{
		"customer_id": cust, "paid_on": "2027-02-28", "amount": "110000", "method": "transfer",
		"allocations": []map[string]any{{"invoice_id": iX, "amount": "110000"}}}), "入金の登録")

	const from, to = "2026-12-01", "2027-02-28"
	for _, c := range []struct {
		basis, groupBy string
		want           map[string]int64
	}{
		{"order", "month", map[string]int64{"2026-12": 110000, "2027-01": 55000}},
		{"delivery", "month", map[string]int64{"2027-01": 110000}},
		{"payment", "month", map[string]int64{"2027-02": 110000}},
		{"order", "year", map[string]int64{"2026": 110000, "2027": 55000}},
		{"delivery", "year", map[string]int64{"2027": 110000}},
		{"payment", "year", map[string]int64{"2027": 110000}},
	} {
		if r := s.report(c.basis, c.groupBy, from, to); !sameAmounts(r.amounts(), c.want) {
			t.Errorf("%s・%s ごとの集計: %v（想定 %v）", c.basis, c.groupBy, r.amounts(), c.want)
		}
	}
	// 期間の両端の日を含む（1 日だけの期間・前後の日で切る）
	for _, c := range []struct {
		basis, from, to string
		want            int64
	}{
		{"order", "2026-12-31", "2026-12-31", 110000}, {"order", "2027-01-01", "2027-01-31", 55000},
		{"delivery", "2026-12-01", "2027-01-03", 0}, {"delivery", "2027-01-04", "2027-01-04", 110000},
		{"payment", "2027-02-01", "2027-02-27", 0}, {"payment", "2027-02-28", "2027-02-28", 110000},
	} {
		if r := s.report(c.basis, "month", c.from, c.to); r.Total != c.want {
			t.Errorf("%s の %s〜%s の合計 = %d（想定 %d）", c.basis, c.from, c.to, r.Total, c.want)
		}
	}

	// 3 つの基準の月ごとの比べ
	res := s.admin.do("GET", fmt.Sprintf("/api/sales/comparison?from=%s&to=%s", from, to), nil)
	expectOK(t, res, "基準の比べ")
	var cmp struct {
		Rows []struct {
			Month    string `json:"month"`
			Order    int64  `json:"order"`
			Delivery int64  `json:"delivery"`
			Payment  int64  `json:"payment"`
		} `json:"rows"`
	}
	res.decode(t, &cmp)
	got := map[string][3]int64{}
	for _, r := range cmp.Rows {
		got[r.Month] = [3]int64{r.Order, r.Delivery, r.Payment}
	}
	for month, want := range map[string][3]int64{"2026-12": {110000, 0, 0}, "2027-01": {55000, 110000, 0}, "2027-02": {0, 0, 110000}} {
		if got[month] != want {
			t.Errorf("%s の比べ（受注・納品・入金）= %v（想定 %v）", month, got[month], want)
		}
	}

	// 期間を指定しないとき: 年度（4 月始まり）の初めからサーバーの時計の今日まで
	if r := s.report("order", "month", "", ""); r.From != "2026-04-01" || r.To != "2027-03-31" || r.Total != 165000 {
		t.Errorf("3/31 の既定の期間: %s〜%s・合計 %d", r.From, r.To, r.Total)
	}
	s.clk.Set(jst(2027, 4, 1, 0, 0, 0))
	if r := s.report("order", "month", "", ""); r.From != "2027-04-01" || r.To != "2027-04-01" || r.Total != 0 {
		t.Errorf("4/1 の既定の期間（新しい年度）: %s〜%s・合計 %d", r.From, r.To, r.Total)
	}
}

// 支払期限は顧客の締日・支払日から、請求日を基準に決まる（締日の翌日の請求は次の締め）。
// 月末（31）は各月の末日として扱い、2 月はうるう年なら 29 日。年をまたいでも同じ。
// 請求日を空にすると、サーバーの時計の今日が請求日になる。支払期限の日の終わりまでは「期限切れ」にならず、
// 翌日の 0:00（日本時間・サーバーの時計）から期限切れ。
func TestClockInvoiceDueDatesAndOverdue(t *testing.T) {
	s := newClockSales(t, jst(2026, 12, 21, 9, 0, 0))
	monthEnd := s.customer("株式会社 月末商事", 31, 1, 31)  // 月末締め・翌月末払い
	twentieth := s.customer("有限会社 二十日屋", 20, 1, 10) // 20 日締め・翌月 10 日払い

	suggested := func(cust int64, invoicedOn string) (string, string) {
		t.Helper()
		path := fmt.Sprintf("/api/invoice-candidates?customer_id=%d", cust)
		if invoicedOn != "" {
			path += "&invoiced_on=" + invoicedOn
		}
		res := s.admin.do("GET", path, nil)
		expectOK(t, res, "請求書の候補")
		var out struct {
			Suggested struct {
				InvoicedOn   string `json:"invoiced_on"`
				PaymentDueOn string `json:"payment_due_on"`
			} `json:"suggested"`
		}
		res.decode(t, &out)
		return out.Suggested.InvoicedOn, out.Suggested.PaymentDueOn
	}
	for _, c := range []struct {
		cust           int64
		name, on, want string
	}{
		{monthEnd, "月末締め（年をまたぐ）", "2026-12-15", "2027-01-31"},
		{monthEnd, "月末締め（平年の 2 月）", "2027-01-31", "2027-02-28"},
		{monthEnd, "月末締め（うるう年の 2 月）", "2028-01-15", "2028-02-29"},
		{monthEnd, "月末締め（うるう年・月末の請求）", "2028-01-31", "2028-02-29"},
		{twentieth, "20 日締め（締日の請求）", "2026-12-20", "2027-01-10"},
		{twentieth, "20 日締め（締日の翌日の請求は次の締め）", "2026-12-21", "2027-02-10"},
		{twentieth, "20 日締め（うるう年）", "2028-01-21", "2028-03-10"},
	} {
		if on, due := suggested(c.cust, c.on); on != c.on || due != c.want {
			t.Errorf("%s: 請求日 %s → 支払期限 %s（想定 %s）", c.name, on, due, c.want)
		}
	}
	if on, due := suggested(twentieth, ""); on != "2026-12-21" || due != "2027-02-10" {
		t.Errorf("請求日を空にしたとき（サーバーの時計の今日）: %s → %s", on, due)
	}

	// 実際に作って発行した請求書: 支払期限 2027-02-10 が保存され、翌日の 0:00 から期限切れ
	inv := s.invoice(twentieth, s.deliverOn(s.order(twentieth, "2026-12-01", 30000), "2026-12-18"), "2026-12-21")
	overdue := func() (string, bool, bool) {
		t.Helper()
		d := s.detail("invoices", inv)
		due, _ := d["payment_due_on"].(string)
		od, _ := d["overdue"].(bool)
		res := s.admin.do("GET", fmt.Sprintf("/api/payments/outstanding?customer_id=%d", twentieth), nil)
		if res.status != http.StatusOK {
			t.Fatalf("未入金の一覧: %d %s", res.status, res.errorMessage())
		}
		var out struct {
			Items []struct {
				ID      int64 `json:"id"`
				Overdue bool  `json:"overdue"`
			} `json:"items"`
		}
		res.decode(t, &out)
		if len(out.Items) != 1 || out.Items[0].ID != inv {
			t.Fatalf("未入金の一覧: %+v", out.Items)
		}
		return due, od, out.Items[0].Overdue
	}
	s.clk.Set(jst(2027, 2, 10, 23, 59, 59))
	if due, od, listed := overdue(); due != "2027-02-10" || od || listed {
		t.Errorf("支払期限の日の終わり: 期限 %s・期限切れ %v・一覧 %v", due, od, listed)
	}
	s.clk.Set(jst(2027, 2, 11, 0, 0, 0))
	if _, od, listed := overdue(); !od || !listed {
		t.Errorf("支払期限の翌日の 0:00: 期限切れ %v・一覧 %v", od, listed)
	}
}
