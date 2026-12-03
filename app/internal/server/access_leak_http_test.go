package server_test

// 使えない機能の情報を、ほかの機能の画面・申請・お知らせから送らないことの試験。
//   - 見積・受注・案件の画面に載せる、ほかの伝票（受注・見積・納品・請求）の番号・金額は、見てよい人にだけ返す
//   - 受注を見られない製造の人に、案件の元の受注の番号・売上を返さない。保存しても売上は変わらない
//   - 関わっていない申請は、対象の業務を見られる種別だけ。承認を頼まれた人はいつも見られる
//   - お知らせは、読むときのいまの権限で絞る（一覧・未読の件数・ホーム・画面の状態）。消さないので、権限が戻れば見える

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"gyomu/app/internal/notify"
	"gyomu/app/internal/timeutil"
)

// linkedDocs は、見積 → 受注 → 納品と、受注から作った案件のひとそろい（管理者が作る。担当部署は全社共通）。
type linkedDocs struct {
	quote, order, delivery, project int64
	quoteNo, orderNo                string
}

func newLinkedDocs(t *testing.T, e *accessEnv) linkedDocs {
	t.Helper()
	a := e.admin
	var d linkedDocs
	cust := scopeID(t, a.do("POST", "/api/customers", customerBody("連携確認工業株式会社", true)), "お客様を登録")
	d.quote = scopeID(t, a.do("POST", "/api/quotes", map[string]any{
		"customer_id": cust, "subject": "設備の据え付け", "quoted_on": "2026-09-01", "lines": lineBody("据え付け工事", 1, 100000)}), "見積を作成")
	expectOK(t, a.do("POST", fmt.Sprintf("/api/quotes/%d/confirm", d.quote),
		map[string]any{"version": docVersion(t, a, fmt.Sprintf("/api/quotes/%d", d.quote))}), "見積を確定")
	d.order = scopeID(t, a.do("POST", fmt.Sprintf("/api/quotes/%d/convert", d.quote), map[string]any{
		"ordered_on": "2026-09-01", "due_on": "2026-09-30"}), "受注にする")
	d.delivery = deliver(t, a, d.order, 0)
	d.project = scopeID(t, a.do("POST", "/api/projects", map[string]any{"order_id": d.order}), "受注から案件を作る")

	var q struct {
		QuoteNo string `json:"quote_no"`
		OrderNo string `json:"order_no"`
	}
	a.do("GET", fmt.Sprintf("/api/quotes/%d", d.quote), nil).decode(t, &q)
	d.quoteNo, d.orderNo = q.QuoteNo, q.OrderNo
	if d.quoteNo == "" || d.orderNo == "" {
		t.Fatalf("管理者に見積・受注の番号が返りません: %+v", q)
	}
	return d
}

type flowStage struct {
	Key    string `json:"key"`
	State  string `json:"state"`
	Detail string `json:"detail"`
	Link   string `json:"link"`
}

// 見積・受注の画面に載せる、ほかの伝票の番号・金額・進み具合は、その伝票を見てよい人にだけ返す
func TestLinkedDocumentsFollowViewerAccess(t *testing.T) {
	e := newAccessEnv(t)
	d := newLinkedDocs(t, e)
	h := e.h
	quoteOnly := h.userWithRole("mitsumori", "employee", e.sales)
	orderOnly := h.userWithRole("juchu", "employee", e.sales)
	mustStatus(t, putAccess(t, e.admin, e.userID(t, "mitsumori"), "individual", map[string]string{"quote": "read"}),
		http.StatusOK, "見積だけを見られる人")
	mustStatus(t, putAccess(t, e.admin, e.userID(t, "juchu"), "individual", map[string]string{"order": "read"}),
		http.StatusOK, "受注だけを見られる人")

	// 見積だけを見られる人: 受注の番号・ID と、取引の流れの受注から先を返さない（受注を開く操作も出さない）
	var q struct {
		OrderID     *int64      `json:"order_id"`
		OrderNo     string      `json:"order_no"`
		OrderHidden bool        `json:"order_hidden"`
		Flow        []flowStage `json:"flow"`
		Actions     []struct {
			Key string `json:"key"`
		} `json:"actions"`
	}
	res := quoteOnly.do("GET", fmt.Sprintf("/api/quotes/%d", d.quote), nil)
	expectOK(t, res, "見積を開く")
	res.decode(t, &q)
	if q.OrderID != nil || q.OrderNo != "" || !q.OrderHidden {
		t.Errorf("受注を見られない人に受注の番号が返りました: id=%v no=%q hidden=%v", q.OrderID, q.OrderNo, q.OrderHidden)
	}
	for _, s := range q.Flow {
		if s.Key != "quote" && (s.State != "hidden" || s.Detail != "" || s.Link != "") {
			t.Errorf("取引の流れの %s の中身が返りました: %+v", s.Key, s)
		}
	}
	for _, a := range q.Actions {
		if a.Key == "open_order" {
			t.Error("受注を見られない人に「受注を見る」操作が返りました")
		}
	}
	var ql struct {
		Items []struct {
			ID      int64  `json:"id"`
			OrderID *int64 `json:"order_id"`
			OrderNo string `json:"order_no"`
		} `json:"items"`
	}
	quoteOnly.do("GET", "/api/quotes", nil).decode(t, &ql)
	for _, it := range ql.Items {
		if it.ID == d.quote && (it.OrderID != nil || it.OrderNo != "") {
			t.Errorf("見積の一覧に受注の番号が返りました: %+v", it)
		}
	}
	if body := string(quoteOnly.do("GET", fmt.Sprintf("/api/quotes/%d", d.quote), nil).body); strings.Contains(body, d.orderNo) {
		t.Errorf("見積の応答のどこかに受注の番号 %s が入っています", d.orderNo)
	}

	// 受注だけを見られる人: 元の見積の番号・納品の一覧と進み具合・請求済みの金額を返さない
	type orderView struct {
		SourceQuoteID     *int64      `json:"source_quote_id"`
		SourceQuoteNo     string      `json:"source_quote_no"`
		SourceQuoteHidden bool        `json:"source_quote_hidden"`
		Deliveries        []any       `json:"deliveries"`
		DeliveredAmount   int64       `json:"delivered_amount"`
		DeliveryHidden    bool        `json:"delivery_hidden"`
		InvoiceHidden     bool        `json:"invoice_hidden"`
		Flow              []flowStage `json:"flow"`
	}
	var o orderView
	res = orderOnly.do("GET", fmt.Sprintf("/api/orders/%d", d.order), nil)
	expectOK(t, res, "受注を開く")
	res.decode(t, &o)
	if o.SourceQuoteID != nil || o.SourceQuoteNo != "" || !o.SourceQuoteHidden {
		t.Errorf("見積を見られない人に元の見積の番号が返りました: %+v", o)
	}
	if len(o.Deliveries) != 0 || o.DeliveredAmount != 0 || !o.DeliveryHidden || !o.InvoiceHidden {
		t.Errorf("納品・請求を見られない人に納品・請求の情報が返りました: %+v", o)
	}
	for _, s := range o.Flow {
		if s.Key != "order" && s.State != "hidden" {
			t.Errorf("受注の取引の流れの %s の中身が返りました: %+v", s.Key, s)
		}
	}
	var ol struct {
		Items []struct {
			ID              int64  `json:"id"`
			SourceQuoteNo   string `json:"source_quote_no"`
			DeliveredAmount int64  `json:"delivered_amount"`
			DeliveryHidden  bool   `json:"delivery_hidden"`
		} `json:"items"`
	}
	orderOnly.do("GET", "/api/orders", nil).decode(t, &ol)
	for _, it := range ol.Items {
		if it.ID == d.order && (it.SourceQuoteNo != "" || it.DeliveredAmount != 0 || !it.DeliveryHidden) {
			t.Errorf("受注の一覧に見積・納品の情報が返りました: %+v", it)
		}
	}
	if body := string(orderOnly.do("GET", fmt.Sprintf("/api/orders/%d", d.order), nil).body); strings.Contains(body, d.quoteNo) {
		t.Errorf("受注の応答のどこかに見積の番号 %s が入っています", d.quoteNo)
	}

	// 管理者には、すべて返す
	var full orderView
	e.admin.do("GET", fmt.Sprintf("/api/orders/%d", d.order), nil).decode(t, &full)
	if full.SourceQuoteNo != d.quoteNo || len(full.Deliveries) != 1 || full.DeliveryHidden || full.InvoiceHidden {
		t.Errorf("管理者に受注の関連が返りません: %+v", full)
	}
}

// 受注を見られない製造の人: 案件の元の受注の番号・売上を返さない。保存しても売上は変わらない。受注・見積の API は断る
func TestProjectHidesOrderFromManufacturing(t *testing.T) {
	e := newAccessEnv(t)
	d := newLinkedDocs(t, e)
	mfg := e.h.userWithRole("seizo", "employee", e.mfg)
	mustStatus(t, putAccess(t, e.admin, e.userID(t, "seizo"), "individual", map[string]string{
		"project": "write", "process": "write", "inventory": "write", "worklog": "write",
	}), http.StatusOK, "製造の人の設定")

	type project struct {
		Name              string `json:"name"`
		CustomerID        *int64 `json:"customer_id"`
		ManagerEmployeeID *int64 `json:"manager_employee_id"`
		DepartmentID      *int64 `json:"department_id"`
		Status            string `json:"status"`
		StartOn           string `json:"start_on"`
		DueOn             string `json:"due_on"`
		CompletedOn       string `json:"completed_on"`
		RevenueAmount     int64  `json:"revenue_amount"`
		Note              string `json:"note"`
		Version           int    `json:"version"`
		SourceOrderID     *int64 `json:"source_order_id"`
		OrderNo           string `json:"order_no"`
		OrderHidden       bool   `json:"order_hidden"`
		RevenueHidden     bool   `json:"revenue_hidden"`
	}
	get := func(c *client) project {
		t.Helper()
		var out struct {
			Project project `json:"project"`
		}
		res := c.do("GET", fmt.Sprintf("/api/projects/%d", d.project), nil)
		expectOK(t, res, "案件を開く")
		res.decode(t, &out)
		return out.Project
	}
	p := get(mfg)
	if p.SourceOrderID != nil || p.OrderNo != "" || !p.OrderHidden || p.RevenueAmount != 0 || !p.RevenueHidden {
		t.Errorf("受注を見られない人に、元の受注の番号・売上が返りました: %+v", p)
	}
	var list struct {
		Items []struct {
			ID            int64  `json:"id"`
			OrderNo       string `json:"order_no"`
			RevenueAmount int64  `json:"revenue_amount"`
			RevenueHidden bool   `json:"revenue_hidden"`
		} `json:"items"`
	}
	mfg.do("GET", "/api/projects", nil).decode(t, &list)
	for _, it := range list.Items {
		if it.ID == d.project && (it.OrderNo != "" || it.RevenueAmount != 0 || !it.RevenueHidden) {
			t.Errorf("案件の一覧に受注の番号・売上が返りました: %+v", it)
		}
	}

	// 製造に要る受注の明細（品名・数量）は返すが、受注の番号は返さない
	var lines struct {
		Items []struct {
			ItemName string `json:"item_name"`
		} `json:"items"`
		OrderNo     string `json:"order_no"`
		OrderHidden bool   `json:"order_hidden"`
	}
	res := mfg.do("GET", fmt.Sprintf("/api/projects/%d/order-lines", d.project), nil)
	expectOK(t, res, "案件の受注の明細")
	res.decode(t, &lines)
	if len(lines.Items) != 1 || lines.OrderNo != "" || !lines.OrderHidden {
		t.Errorf("案件の受注の明細の返し方が違います: %+v", lines)
	}

	// 売上を見せていない人が保存しても、売上は変わらない（画面に出していない 0 で上書きしない）
	mustStatus(t, mfg.do("PUT", fmt.Sprintf("/api/projects/%d", d.project), map[string]any{
		"name": p.Name + "（段取り済み）", "customer_id": p.CustomerID, "manager_employee_id": p.ManagerEmployeeID,
		"department_id": p.DepartmentID, "status": p.Status, "start_on": p.StartOn, "due_on": p.DueOn, "completed_on": p.CompletedOn,
		"revenue_amount": 0, "note": p.Note, "version": p.Version,
	}), http.StatusOK, "製造の人が案件を保存する")
	full := get(e.admin)
	if full.RevenueAmount != 100000 || full.OrderNo != d.orderNo || full.OrderHidden {
		t.Errorf("製造の人の保存で売上が変わった、または管理者に受注の番号が返りません: %+v", full)
	}

	// URL・API を直接呼んでも、受注・見積は断る
	mustStatus(t, mfg.do("GET", fmt.Sprintf("/api/orders/%d", d.order), nil), http.StatusForbidden, "製造の人が受注を直接開く")
	mustStatus(t, mfg.do("GET", fmt.Sprintf("/api/quotes/%d", d.quote), nil), http.StatusForbidden, "製造の人が見積を直接開く")
	mustStatus(t, mfg.do("POST", "/api/quotes", map[string]any{}), http.StatusForbidden, "製造の人が見積を作る")
}

// 関わっていない申請は、対象の業務を見られる種別だけ。お知らせは、読むときのいまの権限で絞る
func TestApprovalsAndNotificationsFollowCurrentAccess(t *testing.T) {
	e := newAccessEnv(t)
	h := e.h
	ctx := context.Background()
	bucho := h.userWithRole("bucho", "approver", e.sales) // 承認者の役割は、部署の申請と経費を見られる
	h.userWithRole("shinsei", "employee", e.sales)
	buchoID, requester := e.userID(t, "bucho"), e.userID(t, "shinsei")

	now := timeutil.NowString()
	r, err := h.db.Write().ExecContext(ctx, `
        INSERT INTO approval_request (target_type, target_id, title, amount, status, current_step_no,
            requester_user_id, requester_dept_id, requested_at, revision, created_at, created_by, updated_at, updated_by)
        VALUES ('expense_request', 1, '出張の交通費', 12000, 'pending', 1, ?, ?, ?, 0, ?, ?, ?, ?)`,
		requester, e.sales, now, now, requester, now, requester)
	if err != nil {
		t.Fatal(err)
	}
	reqID, _ := r.LastInsertId()
	const approvalTitle, backupTitle = "経費の申請：出張の交通費", "バックアップを作れませんでした"
	if _, err := notify.Create(ctx, h.db.Write(), notify.New{Kind: notify.KindApprovalRequested, Title: approvalTitle,
		SourceModule: "approval", SourceType: "approval_request", SourceID: &reqID, UserIDs: []int64{buchoID}}); err != nil {
		t.Fatal(err)
	}
	// 管理者あての種類のお知らせが届いていても、バックアップを見る権限が無ければ出さない
	if _, err := notify.Create(ctx, h.db.Write(), notify.New{Kind: notify.KindBackupFailed, Title: backupTitle,
		SourceModule: "backup", UserIDs: []int64{buchoID}}); err != nil {
		t.Fatal(err)
	}

	inList := func() bool {
		t.Helper()
		for id := range idsOf(t, bucho.do("GET", "/api/approvals", nil), "申請の一覧") {
			if id == reqID {
				return true
			}
		}
		return false
	}
	detail := func() int { return bucho.do("GET", fmt.Sprintf("/api/approvals/%d", reqID), nil).status }
	notes := func() (titles map[string]bool, unread, home, boot int) {
		t.Helper()
		var list struct {
			Items []struct {
				Title string `json:"title"`
			} `json:"items"`
			Unread int `json:"unread"`
		}
		bucho.do("GET", "/api/notifications", nil).decode(t, &list)
		titles = map[string]bool{}
		for _, it := range list.Items {
			titles[it.Title] = true
		}
		var dash struct {
			Unread int `json:"unread_notifications"`
			Recent []struct {
				Title string `json:"title"`
			} `json:"recent_notifications"`
		}
		bucho.do("GET", "/api/dashboard", nil).decode(t, &dash)
		for _, it := range dash.Recent {
			if !titles[it.Title] {
				t.Errorf("ホームに、お知らせの一覧に無いお知らせ「%s」が出ています", it.Title)
			}
		}
		var b struct {
			Unread int `json:"unread_notifications"`
		}
		bucho.do("GET", "/api/bootstrap", nil).decode(t, &b)
		return titles, list.Unread, dash.Unread, b.Unread
	}

	// 役割のまま（承認者は部署の経費を見られる）: 申請もお知らせも見える。バックアップのお知らせは出ない
	if !inList() || detail() != http.StatusOK {
		t.Fatalf("役割のままの承認者が、部署の経費の申請を見られません（詳しい画面 %d）", detail())
	}
	titles, unread, home, boot := notes()
	if !titles[approvalTitle] || titles[backupTitle] || unread != 1 || home != 1 || boot != 1 {
		t.Errorf("役割のままのお知らせ: %v 未読 %d ホーム %d 画面 %d", titles, unread, home, boot)
	}

	// 経費を外す（ログインしたまま）: 関わっていない経費の申請は、一覧・詳しい画面・お知らせ・件数のどこにも出ない
	mustStatus(t, putAccess(t, e.admin, buchoID, "individual", map[string]string{"schedule": "read"}), http.StatusOK, "経費を外す")
	if inList() {
		t.Error("経費を見られない人の申請の一覧に、経費の申請が出ています")
	}
	mustStatus(t, bucho.do("GET", fmt.Sprintf("/api/approvals/%d", reqID), nil), http.StatusNotFound, "経費を見られない人が申請を直接開く")
	titles, unread, home, boot = notes()
	if len(titles) != 0 || unread != 0 || home != 0 || boot != 0 {
		t.Errorf("経費を外したあとのお知らせ: %v 未読 %d ホーム %d 画面 %d", titles, unread, home, boot)
	}
	// 「すべて既読」でも、見えていないお知らせは既読にしない
	mustStatus(t, bucho.do("POST", "/api/notifications/read-all", map[string]any{}), http.StatusOK, "すべて既読にする")

	// 承認を頼まれると（関わっている申請）、対象の業務を見られなくても申請とお知らせを見られる
	if _, err := h.db.Write().ExecContext(ctx, `INSERT INTO approval_assignee (request_id, step_no, user_id) VALUES (?, 1, ?)`,
		reqID, buchoID); err != nil {
		t.Fatal(err)
	}
	if !inList() || detail() != http.StatusOK {
		t.Errorf("承認を頼まれた人が申請を見られません（詳しい画面 %d）", detail())
	}
	titles, unread, _, _ = notes()
	if !titles[approvalTitle] || unread != 1 {
		t.Errorf("承認を頼まれた人に、申請のお知らせが出ません（未読のまま残るはず）: %v 未読 %d", titles, unread)
	}

	// 役割に戻しても、お知らせは消していないので見える。お知らせの記録そのものは残っている
	mustStatus(t, putAccess(t, e.admin, buchoID, "role", nil), http.StatusOK, "役割に戻す")
	var n int
	if err := h.db.Read().QueryRowContext(ctx, `SELECT COUNT(*) FROM notification_recipient WHERE user_id = ?`, buchoID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Errorf("お知らせの記録が %d 件（2 件のはず）", n)
	}
}
