package sales_test

import (
	"strings"
	"testing"

	"gyomu/app/internal/sales"
)

// 返還請求書（適格返還請求書）と、請求書の訂正版（修正インボイス）を、実際の DB で確かめる。

// creditLineIDs は、請求書の明細のうち、返品・値引きできる行（プラスの金額の行）を返す。
func (e *env) creditableLines(invoiceID int64) []sales.CreditableLine {
	e.t.Helper()
	c, err := e.svc.CreditableLines(e.ctx, invoiceID)
	e.must(err, "返還できる残り")
	return c.Lines
}

// 返品・値引きの返還請求書を発行すると、請求書の残高が減り、税率ごとに 1 回の端数処理で消費税を計算すること。
// 請求書の対価の額（値引きを割り振ったあと）を超える返還はできないこと。取り消すと残高が戻ること。
func TestCreditNoteReducesInvoiceAndKeepsTaxPerRate(t *testing.T) {
	e := newEnv(t)
	contactID, staffID := e.setupMasters()
	c := e.issueChain(contactID, staffID)

	lines := e.creditableLines(c.invoiceID)
	if len(lines) != 2 {
		t.Fatalf("返還できる明細（値引きの行は除く）: %+v", lines)
	}
	var work, food sales.CreditableLine
	for _, l := range lines {
		if l.TaxRate == 10 {
			work = l
		} else {
			food = l
		}
	}
	if work.Amount != 500000 || work.RemainingAmount != 500000 || food.Amount != 2160 {
		t.Fatalf("返還できる残り: %+v %+v", work, food)
	}

	// 税率ごとの対価の額（値引き 10,000 円を割り振ったあと 10% は 490,043 円）を超える返品は断る
	_, _, err := e.svc.CreateCreditNote(e.ctx, sales.CreditNoteInput{
		InvoiceID: c.invoiceID, Kind: sales.CreditReturn, CreditedOn: "2026-10-05", Reason: "全部返品",
		Lines: []sales.CreditNoteLineInput{{InvoiceLineID: work.InvoiceLineID, QuantityMilli: 1000}},
	}, e.admin)
	e.expectCode(err, sales.CodeOverCredit, "対価の額を超える返品")

	// 値引き 100,000 円（税抜）の返還請求書
	id, _, err := e.svc.CreateCreditNote(e.ctx, sales.CreditNoteInput{
		InvoiceID: c.invoiceID, Kind: sales.CreditDiscount, CreditedOn: "2026-10-05",
		Reason: "仕上げの不備のため値引き", Note: "次回のお取引で調整します。",
		Lines: []sales.CreditNoteLineInput{{InvoiceLineID: work.InvoiceLineID, Amount: 100000}},
	}, e.admin)
	e.must(err, "返還請求書を発行")

	cn, err := e.svc.GetCreditNote(e.ctx, id)
	e.must(err, "返還請求書を読む")
	if cn.Subtotal != 100000 || cn.TaxTotal != 10000 || cn.Total != 110000 {
		t.Fatalf("返還の金額: 税抜=%d 消費税=%d 税込=%d", cn.Subtotal, cn.TaxTotal, cn.Total)
	}
	if len(cn.TaxRows) != 1 || cn.TaxRows[0].TaxRate != 10 || cn.TaxRows[0].Taxable != 100000 || cn.TaxRows[0].Tax != 10000 {
		t.Fatalf("税率ごとの内訳: %+v", cn.TaxRows)
	}
	if cn.Status != sales.CreditIssued || cn.Frozen == nil || cn.Frozen.State != sales.SnapshotBasisIssue {
		t.Fatalf("返還請求書の状態・固定: %s %+v", cn.Status, cn.Frozen)
	}
	if cn.ExemptBelow10000 {
		t.Fatal("税込 11 万円は、交付の義務が免除される 1 万円未満ではありません")
	}
	// 適格返還請求書の記載事項（問 60）: 発行者と登録番号・返還等の日・元の取引の日・内容・税率ごとの合計と消費税額
	p := cn.Frozen.Print
	if p.Issuer.RegNo != "T1234567890123" || !strings.Contains(p.Title, "適格返還請求書") {
		t.Fatalf("発行者・題名: %+v %s", p.Issuer, p.Title)
	}
	fields := map[string]string{}
	for _, f := range p.Fields {
		fields[f.Label] = f.Value
	}
	if fields["元の請求番号"] == "" || fields["返還等の日"] == "" || fields["元の取引の日"] == "" {
		t.Fatalf("返還請求書の記載事項が足りません: %+v", fields)
	}
	var sawTax bool
	for _, tl := range p.Totals {
		if strings.Contains(tl.Label, "消費税（10%）") && tl.Value == 10000 {
			sawTax = true
		}
	}
	if !sawTax {
		t.Fatalf("税率ごとの消費税額が合計欄にありません: %+v", p.Totals)
	}

	// 請求書の残高が減り、入金の充当も残高まで
	inv, err := e.svc.GetInvoice(e.ctx, c.invoiceID)
	e.must(err, "請求書")
	if inv.CreditedAmount != 110000 || inv.Outstanding != inv.Total-110000 {
		t.Fatalf("請求書の返還済み=%d 残高=%d（合計 %d）", inv.CreditedAmount, inv.Outstanding, inv.Total)
	}
	if len(inv.CreditNotes) != 1 || inv.CreditNotes[0].ID != id || inv.CreditNotes[0].Status != sales.CreditIssued {
		t.Fatalf("請求書から返還請求書をたどれません: %+v", inv.CreditNotes)
	}
	// 返還請求書のある請求書は取り消せない
	e.allowDirectCancel()
	e.expectCode(e.svc.CancelInvoice(e.ctx, c.invoiceID, "取消", 0, e.admin), sales.CodeHasCreditNotes, "返還請求書のある請求書の取消")

	// 残高を超える入金は断る（残高 431,333 円）
	_, _, err = e.svc.CreatePayment(e.ctx, sales.PaymentInput{CustomerID: e.customer, PaidOn: "2026-10-31",
		Amount: inv.Outstanding + 1, Allocations: []sales.AllocationInput{{InvoiceID: c.invoiceID, Amount: inv.Outstanding + 1}}}, e.admin)
	e.expectCode(err, sales.CodeOverAllocation, "残高を超える充当")
	_, _, err = e.svc.CreatePayment(e.ctx, sales.PaymentInput{CustomerID: e.customer, PaidOn: "2026-10-31",
		Amount: inv.Outstanding, Allocations: []sales.AllocationInput{{InvoiceID: c.invoiceID, Amount: inv.Outstanding}}}, e.admin)
	e.must(err, "残高ちょうどの入金")
	inv, _ = e.svc.GetInvoice(e.ctx, c.invoiceID)
	if inv.Outstanding != 0 || inv.PaymentState != "入金済み" {
		t.Fatalf("残高=%d 状況=%s", inv.Outstanding, inv.PaymentState)
	}

	// 取り消すと返還済みが戻る（過入金になることも分かる）
	e.must(e.svc.CancelCreditNote(e.ctx, id, "値引きの取りやめ", cn.Version, e.admin), "返還請求書の取消")
	inv, _ = e.svc.GetInvoice(e.ctx, c.invoiceID)
	if inv.CreditedAmount != 0 || inv.Outstanding != 110000 {
		t.Fatalf("取消のあとの返還済み=%d 残高=%d", inv.CreditedAmount, inv.Outstanding)
	}
	cn, _ = e.svc.GetCreditNote(e.ctx, id)
	if cn.Status != sales.CreditCancelled || cn.Frozen.Print.Stamp != "取消" || cn.Frozen.State != sales.SnapshotBasisIssue {
		t.Fatalf("取り消した返還請求書: %s %+v", cn.Status, cn.Frozen.Print.Stamp)
	}
	// 発行した帳票として、DB でも消せない（deleted_at だけは、お試し用データの取り除きのために残してある）
	for _, q := range []string{
		`DELETE FROM credit_note WHERE id = ?`,
		`DELETE FROM credit_note_line WHERE credit_note_id = ?`,
		`UPDATE credit_note_line SET amount = 1 WHERE credit_note_id = ?`,
	} {
		if err := e.execErr(q, id); err == nil || !strings.Contains(err.Error(), "issued_document_retained") {
			t.Errorf("%s: 返還請求書を消せてしまいます（%v）", q, err)
		}
	}
}

// 返還請求書の消費税も、帳票ごと・税率ごとに 1 回の端数処理で計算すること（明細ごとに丸めない）。
func TestCreditNoteTaxRoundedOncePerRate(t *testing.T) {
	e := newEnv(t)
	e.setupMasters()
	// 8%: 106 円 × 3 行（明細ごとに丸めると 8 円 × 3 ＝ 24 円、まとめると 25 円）
	id, _, err := e.svc.CreateQuote(e.ctx, sales.QuoteInput{CustomerID: e.customer, Subject: "端数の確かめ", QuotedOn: "2026-09-10",
		Lines: []sales.DocLine{line("食品A", 1, 106, 8), line("食品B", 1, 106, 8), line("食品C", 1, 106, 8)}}, e.admin)
	e.must(err, "見積")
	e.must(e.svc.ConfirmQuote(e.ctx, id, 0, e.admin), "確定")
	orderID, _, err := e.svc.ConvertQuoteToOrder(e.ctx, id, sales.ConvertInput{OrderedOn: "2026-09-11"}, e.admin)
	e.must(err, "受注")
	o, _ := e.svc.GetOrder(e.ctx, orderID)
	var dl []sales.DeliveryLineInput
	for _, l := range o.Lines {
		dl = append(dl, sales.DeliveryLineInput{OrderLineID: l.ID, QuantityMilli: l.QuantityMilli})
	}
	deliveryID, _, err := e.svc.CreateDelivery(e.ctx, sales.DeliveryInput{OrderID: orderID, DeliveredOn: "2026-09-20", Lines: dl}, e.admin)
	e.must(err, "納品")
	d, _ := e.svc.GetDelivery(e.ctx, deliveryID)
	var ids []int64
	for _, l := range d.Lines {
		ids = append(ids, l.ID)
	}
	invoiceID, _, err := e.svc.CreateInvoice(e.ctx, sales.InvoiceInput{CustomerID: e.customer, InvoicedOn: "2026-09-30", DeliveryLineIDs: ids}, e.admin)
	e.must(err, "請求書")
	e.must(e.svc.IssueInvoice(e.ctx, invoiceID, 0, e.admin), "発行")

	var in []sales.CreditNoteLineInput
	for _, l := range e.creditableLines(invoiceID) {
		in = append(in, sales.CreditNoteLineInput{InvoiceLineID: l.InvoiceLineID, QuantityMilli: 1000})
	}
	// 作る前の確かめ（保存しない）
	pv, err := e.svc.PreviewCreditNote(e.ctx, sales.CreditNoteInput{InvoiceID: invoiceID, Kind: sales.CreditReturn,
		CreditedOn: "2026-10-01", Reason: "傷みのため返品", Lines: in})
	e.must(err, "返還の確かめ")
	if pv.Subtotal != 318 || pv.TaxTotal != 25 || pv.Total != 343 || !pv.ExemptBelow10000 {
		t.Fatalf("返還の確かめ: 税抜=%d 消費税=%d 税込=%d 1万円未満=%v", pv.Subtotal, pv.TaxTotal, pv.Total, pv.ExemptBelow10000)
	}
	cnID, _, err := e.svc.CreateCreditNote(e.ctx, sales.CreditNoteInput{InvoiceID: invoiceID, Kind: sales.CreditReturn,
		CreditedOn: "2026-10-01", Reason: "傷みのため返品", Lines: in}, e.admin)
	e.must(err, "返還請求書")
	cn, _ := e.svc.GetCreditNote(e.ctx, cnID)
	if cn.TaxTotal != 25 || len(cn.TaxRows) != 1 || cn.TaxRows[0].Tax != 25 {
		t.Fatalf("返還の消費税（税率ごとに 1 回）: %d %+v", cn.TaxTotal, cn.TaxRows)
	}
	// 全部返品したので、請求の残高は 0（精算済み）
	inv, _ := e.svc.GetInvoice(e.ctx, invoiceID)
	if inv.Outstanding != 0 || inv.CreditedAmount != inv.Total || inv.PaymentState != "精算済み" {
		t.Fatalf("全部返品のあと: 残高=%d 返還済み=%d 状況=%s", inv.Outstanding, inv.CreditedAmount, inv.PaymentState)
	}
	// これ以上は返せない
	_, _, err = e.svc.CreateCreditNote(e.ctx, sales.CreditNoteInput{InvoiceID: invoiceID, Kind: sales.CreditReturn,
		CreditedOn: "2026-10-02", Reason: "重ねて返品", Lines: in[:1]}, e.admin)
	e.expectCode(err, sales.CodeOverCredit, "返品済みの明細の再返品")
}

// 発行した請求書は上書きせず、取り消して訂正版（修正インボイス）を作ること。関連と理由が両方の請求書に残ること。
func TestInvoiceCorrectionKeepsBothAndLinksThem(t *testing.T) {
	e := newEnv(t)
	contactID, staffID := e.setupMasters()
	c := e.issueChain(contactID, staffID)

	// 取消に承認が要る設定では、すぐに訂正版を作らせない（承認で取り消してから作る）
	inv, _ := e.svc.GetInvoice(e.ctx, c.invoiceID)
	_, _, err := e.svc.CorrectInvoice(e.ctx, c.invoiceID, sales.CorrectionInput{Reason: "宛名の誤り", Version: inv.Version}, e.admin)
	e.expectCode(err, sales.CodeApprovalRequired, "承認が要る設定での訂正版")

	e.allowDirectCancel()
	// お客様の登録の誤りを直してから、訂正版を作る（訂正版は、直したあとの宛名で発行される）
	e.exec(`UPDATE customer SET name = '株式会社サンプル商事（正）' WHERE id = ?`, e.customer)
	inv, _ = e.svc.GetInvoice(e.ctx, c.invoiceID)
	newID, _, err := e.svc.CorrectInvoice(e.ctx, c.invoiceID, sales.CorrectionInput{
		RequestKey: "correct-key-1", Reason: "宛名の会社名の誤り", Version: inv.Version}, e.admin)
	e.must(err, "訂正版を作る")

	orig, _ := e.svc.GetInvoice(e.ctx, c.invoiceID)
	if orig.Status != sales.InvoiceCancelled || !strings.Contains(orig.CancelReason, "訂正版を作るため取消") ||
		!strings.Contains(orig.CancelReason, "宛名の会社名の誤り") {
		t.Fatalf("訂正前の請求書: %s %q", orig.Status, orig.CancelReason)
	}
	if len(orig.CorrectedBy) != 1 || orig.CorrectedBy[0].ID != newID {
		t.Fatalf("訂正前から訂正版をたどれません: %+v", orig.CorrectedBy)
	}
	// 訂正前の請求書は、取り消しても発行した時点の内容のまま（古い宛名）
	if orig.Frozen.Print.Recipient.Name != "株式会社サンプル商事" || orig.Frozen.Print.Stamp != "取消" {
		t.Fatalf("訂正前の帳票: %s %s", orig.Frozen.Print.Recipient.Name, orig.Frozen.Print.Stamp)
	}

	fixed, err := e.svc.GetInvoice(e.ctx, newID)
	e.must(err, "訂正版")
	if fixed.Status != sales.InvoiceDraft || fixed.Corrects == nil || fixed.Corrects.ID != c.invoiceID {
		t.Fatalf("訂正版: %s %+v", fixed.Status, fixed.Corrects)
	}
	if fixed.Total != orig.Total || len(fixed.Lines) != len(orig.Lines) {
		t.Fatalf("訂正版の金額・明細が引き継がれていません: %d/%d %d/%d", fixed.Total, orig.Total, len(fixed.Lines), len(orig.Lines))
	}
	// 同じ送信の識別子で押し直しても、訂正版は 1 通だけ
	again, replay, err := e.svc.CorrectInvoice(e.ctx, c.invoiceID, sales.CorrectionInput{
		RequestKey: "correct-key-1", Reason: "宛名の会社名の誤り", Version: inv.Version}, e.admin)
	if err != nil || !replay || again != newID {
		t.Fatalf("押し直しで訂正版が増えました: id=%d replay=%v err=%v", again, replay, err)
	}
	// 訂正版があるあいだは、もう一度は作れない
	_, _, err = e.svc.CorrectInvoice(e.ctx, c.invoiceID, sales.CorrectionInput{RequestKey: "correct-key-2", Reason: "二重"}, e.admin)
	e.expectCode(err, sales.CodeAlreadyCorrected, "2 通目の訂正版")

	// 訂正版を発行すると、訂正前の請求書との関係が帳票に載る
	e.must(e.svc.IssueInvoice(e.ctx, newID, fixed.Version, e.admin), "訂正版を発行")
	fixed, _ = e.svc.GetInvoice(e.ctx, newID)
	if fixed.Frozen == nil || fixed.Frozen.Print.Recipient.Name != "株式会社サンプル商事（正）" {
		t.Fatalf("訂正版の宛名: %+v", fixed.Frozen)
	}
	var sawField, sawExtra bool
	for _, f := range fixed.Frozen.Print.Fields {
		if f.Label == "訂正前の請求番号" && f.Value == orig.InvoiceNo {
			sawField = true
		}
	}
	for _, x := range fixed.Frozen.Print.Extra {
		if x.Label == "訂正" && strings.Contains(x.Value, orig.InvoiceNo) {
			sawExtra = true
		}
	}
	if !sawField || !sawExtra {
		t.Fatalf("訂正版の帳票に、訂正前の請求書の記載がありません: %+v %+v", fixed.Frozen.Print.Fields, fixed.Frozen.Print.Extra)
	}
	// だれが・いつ・何を・なぜ（操作履歴）
	var n int
	if err := e.db.Read().QueryRowContext(e.ctx, `SELECT COUNT(*) FROM audit_log
        WHERE target_type = 'invoice' AND target_id IN (?, ?) AND summary LIKE '%訂正版%'`, c.invoiceID, newID).Scan(&n); err != nil || n < 2 {
		t.Fatalf("訂正の操作履歴: %d 件 %v", n, err)
	}
	// 関連の記録は、変えることも消すこともできない
	if err := e.execErr(`DELETE FROM sales_document_link WHERE from_id = ?`, newID); err == nil ||
		!strings.Contains(err.Error(), "issued_document_link_is_immutable") {
		t.Fatalf("帳票の関連の記録を消せてしまいます: %v", err)
	}
}
