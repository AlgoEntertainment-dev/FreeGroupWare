package sales_test

import (
	"errors"
	"strings"
	"testing"

	"gyomu/app/internal/sales"
)

// 受注書・注文請書を、実際の DB で確かめる。

// fieldMessage は、入力の誤り（項目ごとのメッセージ）から key の文を返す（無ければ空）。
func fieldMessage(err error, key string) string {
	var v *sales.ValidationError
	if errors.As(err, &v) {
		return v.Fields[key]
	}
	return ""
}

// count は、数を数える問い合わせの結果を返す。
func (e *env) count(query string, args ...any) int {
	e.t.Helper()
	var n int
	if err := e.db.Read().QueryRowContext(e.ctx, query, args...).Scan(&n); err != nil {
		e.t.Fatalf("%s: %v", query, err)
	}
	return n
}

// 発行すると、発行の時点の内容で固定され、受注をあとで変えても帳票は変わらないこと。
// 出し直すと第 2 版になり、前の版は「差し替え済み」になって記録と帳票が残ること。
func TestOrderAckFreezesAtIssueAndKeepsOldRevision(t *testing.T) {
	e := newEnv(t)
	contactID, staffID := e.setupMasters()
	c := e.issueChain(contactID, staffID)

	id, _, err := e.svc.IssueOrderAck(e.ctx, sales.OrderAckInput{
		OrderID: c.orderID, Kind: sales.AckAcceptance, IssuedOn: "2026-09-12",
		CustomerPONo: "PO-2026-77", CustomerPOOn: "2026-09-11",
		PaymentTerms: "月末締め翌月末払い", Note: "工期は約 2 週間です。",
	}, e.admin)
	e.must(err, "注文請書を発行")

	a, err := e.svc.GetOrderAck(e.ctx, id)
	e.must(err, "注文請書を読む")
	if a.Kind != sales.AckAcceptance || a.KindLabel != "注文請書" || a.Revision != 1 || a.Status != sales.AckIssued {
		t.Fatalf("注文請書の状態: %+v", a)
	}
	// 見積の値引きは、受注にするとき税率ごとの「値引き」の行になるため、伝票全体の値引きは 0
	if a.Total != 541333 || a.Subtotal != 492160 || a.Discount != 0 {
		t.Fatalf("発行した時点の金額: 小計=%d 値引=%d 税込=%d", a.Subtotal, a.Discount, a.Total)
	}
	if a.StampDutyNotice == "" || !strings.Contains(a.StampDutyNotice, "収入印紙") {
		t.Errorf("注文請書に印紙税の注意がありません: %q", a.StampDutyNotice)
	}
	if a.Frozen == nil || a.Frozen.State != sales.SnapshotBasisIssue || a.Frozen.Print == nil {
		t.Fatalf("発行の時点で固定されていません: %+v", a.Frozen)
	}
	p := a.Frozen.Print
	fields := map[string]string{}
	for _, f := range p.Fields {
		fields[f.Label] = f.Value
	}
	if p.Title != "注文請書" || fields["注文請書番号"] != a.AckNo || fields["受注番号"] == "" || fields["御注文書番号"] != "PO-2026-77" {
		t.Fatalf("帳票の記載: %s %+v", p.Title, fields)
	}
	extra := map[string]string{}
	for _, f := range p.Extra {
		extra[f.Label] = f.Value
	}
	if extra["お支払い条件"] != "月末締め翌月末払い" || extra["御見積番号"] == "" {
		t.Fatalf("帳票の補足: %+v", extra)
	}
	// 明細は受注の明細そのまま（見積の値引きは、税率ごとの「値引き」の行になっている）
	if len(p.Lines) != 4 || p.Total != 541333 {
		t.Fatalf("帳票の明細・合計: %d 行 合計=%d", len(p.Lines), p.Total)
	}

	// 受注の内容を変えても、発行した帳票は変わらない
	o, err := e.svc.GetOrder(e.ctx, c.orderID)
	e.must(err, "受注を読む")
	if len(o.Acks) != 1 || o.Acks[0].AckNo != a.AckNo {
		t.Fatalf("受注に受注書が並びません: %+v", o.Acks)
	}
	e.exec(`UPDATE order_line SET unit_price = 1 WHERE order_id = ?`, c.orderID)
	e.exec(`UPDATE sales_order SET total = 1, subtotal = 1 WHERE id = ?`, c.orderID)
	again, err := e.svc.GetOrderAck(e.ctx, id)
	e.must(err, "注文請書を読み直す")
	if again.Total != 541333 || again.Frozen.Print.Total != 541333 {
		t.Fatalf("受注を変えたあとに帳票が変わりました: %d / %d", again.Total, again.Frozen.Print.Total)
	}

	// 出し直すと第 2 版。前の版は「差し替え済み」で残る
	second, _, err := e.svc.IssueOrderAck(e.ctx, sales.OrderAckInput{
		OrderID: c.orderID, Kind: sales.AckConfirmation, IssuedOn: "2026-09-14",
	}, e.admin)
	e.must(err, "受注書を出し直す")
	s2, err := e.svc.GetOrderAck(e.ctx, second)
	e.must(err, "第 2 版を読む")
	if s2.Revision != 2 || s2.SupersedesNo != a.AckNo || s2.AckNo == a.AckNo {
		t.Fatalf("第 2 版: %+v", s2)
	}
	old, err := e.svc.GetOrderAck(e.ctx, id)
	e.must(err, "第 1 版を読む")
	if old.Status != sales.AckSuperseded || old.SupersededByNo != s2.AckNo {
		t.Fatalf("第 1 版の状態: %s / %s", old.Status, old.SupersededByNo)
	}
	if old.Frozen.Print.Stamp != "旧版" {
		t.Errorf("旧版の帳票に印がありません: %q", old.Frozen.Print.Stamp)
	}
	// 差し替えの関連は、帳票どうしの関連（追記だけ）に残る
	if n := e.count(`SELECT COUNT(*) FROM sales_document_link WHERE from_type = 'order_ack' AND relation = 'supersedes'
        AND from_id = ? AND to_id = ?`, second, id); n != 1 {
		t.Errorf("差し替えの関連が残っていません（%d 件）", n)
	}

	// 取り消すと記録は残り、帳票には「取消」の印が付く
	e.must(e.svc.CancelOrderAck(e.ctx, second, "内容の誤りのため", s2.Version, e.admin), "第 2 版を取り消す")
	s2, err = e.svc.GetOrderAck(e.ctx, second)
	e.must(err, "取り消した版を読む")
	if s2.Status != sales.AckCancelled || s2.Frozen.Print.Stamp != "取消" {
		t.Fatalf("取り消した版: %s %q", s2.Status, s2.Frozen.Print.Stamp)
	}
	// 発行した帳票は、DB でも消せない
	if _, err := e.db.Write().ExecContext(e.ctx, `DELETE FROM order_ack WHERE id = ?`, id); err == nil ||
		!strings.Contains(err.Error(), "issued_document_retained") {
		t.Errorf("受注書を消せました: %v", err)
	}
}

// 取り消した受注・明細のない受注では発行できず、発行日は受注日より前にできないこと。
func TestOrderAckRefusesWhenOrderIsNotIssuable(t *testing.T) {
	e := newEnv(t)
	id, _, err := e.svc.CreateOrder(e.ctx, sales.OrderInput{
		CustomerID: e.customer, Subject: "棚の取り付け", OrderedOn: "2026-09-10",
		Lines: []sales.DocLine{line("棚", 1, 30000, 10)},
	}, e.admin)
	e.must(err, "受注を作成")

	_, _, err = e.svc.IssueOrderAck(e.ctx, sales.OrderAckInput{OrderID: id, Kind: sales.AckConfirmation,
		IssuedOn: "2026-09-09"}, e.admin)
	if msg := fieldMessage(err, "issued_on"); !strings.Contains(msg, "受注日") {
		t.Errorf("受注日より前の発行日を受け付けました: %v", err)
	}
	if _, _, err := e.svc.IssueOrderAck(e.ctx, sales.OrderAckInput{OrderID: id, Kind: "", IssuedOn: "2026-09-10"},
		e.admin); err == nil {
		t.Error("種類を選ばずに発行できました")
	}
	o, err := e.svc.GetOrder(e.ctx, id)
	e.must(err, "受注を読む")
	e.must(e.svc.CancelOrder(e.ctx, id, "お客様の都合", o.Version, e.admin), "受注を取り消す")
	_, _, err = e.svc.IssueOrderAck(e.ctx, sales.OrderAckInput{OrderID: id, Kind: sales.AckConfirmation,
		IssuedOn: "2026-09-12"}, e.admin)
	e.expectCode(err, sales.CodeInvalidState, "取り消した受注の受注書")
}
