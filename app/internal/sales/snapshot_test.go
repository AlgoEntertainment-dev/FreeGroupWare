package sales_test

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/xuri/excelize/v2"

	"gyomu/app/internal/printdoc"
	"gyomu/app/internal/sales"
	"gyomu/app/internal/testfixture"
	"gyomu/app/internal/timeutil"
)

// 発行した帳票を発行の時点で固定することを、実際の DB で確かめる。

func (e *env) exec(query string, args ...any) {
	e.t.Helper()
	if _, err := e.db.Write().ExecContext(e.ctx, query, args...); err != nil {
		e.t.Fatalf("%s: %v", query, err)
	}
}

// allowDirectCancel は、発行済みの請求書の取消に承認を使わない設定にする（既定は承認が要る）。
func (e *env) allowDirectCancel() {
	e.t.Helper()
	e.exec(`UPDATE approval_target_type SET enabled = 0 WHERE code = 'invoice_cancel'`)
}

// execErr は SQL を実行し、誤りを返す（DB の歯止めを確かめる）。
func (e *env) execErr(query string, args ...any) error {
	_, err := e.db.Write().ExecContext(e.ctx, query, args...)
	return err
}

// setupMasters は、会社・お客様・先方の担当者・自社の担当者に、帳票に載る情報を入れる。
func (e *env) setupMasters() (contactID, staffID int64) {
	e.t.Helper()
	e.exec(`UPDATE company SET postal_code = '530-0001', address1 = '大阪府大阪市北区梅田1-2-3', address2 = '梅田ビル5F',
        phone = '06-0000-0000', fax = '06-0000-0001', email = 'info@example.jp', invoice_registration_number = 'T1234567890123',
        bank_account = 'サンプル銀行 本店 普通 1234567 テストコウムテン', tax_rounding = 'floor' WHERE id = 1`)
	e.exec(`UPDATE customer SET postal_code = '100-0001', address1 = '東京都千代田区千代田1-1', address2 = '千代田ビル',
        contact_department = '総務部' WHERE id = ?`, e.customer)
	now := timeutil.NowString()
	res, err := e.db.Write().ExecContext(e.ctx, `INSERT INTO customer_contact (customer_id, name, department, title, created_at, updated_at)
        VALUES (?, '山田 太郎', '購買部', '課長', ?, ?)`, e.customer, now, now)
	if err != nil {
		e.t.Fatal(err)
	}
	contactID, _ = res.LastInsertId()
	staffID = testfixture.Employee(e.t, e.db, "E001", "佐藤", "一郎", 0)
	return contactID, staffID
}

// changeMasters は、発行のあとに会社・お客様・担当者の情報をすべて変える。
func (e *env) changeMasters(contactID, staffID int64) {
	e.t.Helper()
	e.exec(`UPDATE company SET name = '新しい会社名株式会社', postal_code = '999-9999', address1 = '北海道札幌市中央区1-1', address2 = '',
        phone = '011-111-1111', fax = '', email = 'new@example.jp', invoice_registration_number = 'T9999999999999',
        bank_account = '別の銀行 支店 当座 7654321', tax_rounding = 'ceil' WHERE id = 1`)
	e.exec(`UPDATE customer SET name = '株式会社新社名', postal_code = '888-8888', address1 = '沖縄県那覇市1-1', address2 = '',
        contact_department = '経理部' WHERE id = ?`, e.customer)
	e.exec(`UPDATE customer_contact SET name = '鈴木 花子', department = '経理部', title = '部長' WHERE id = ?`, contactID)
	e.exec(`UPDATE employee SET last_name = '高橋', first_name = '二郎' WHERE id = ?`, staffID)
}

type chain struct {
	quoteID, orderID, deliveryID, invoiceID int64
}

// issueChain は、見積（10% と 8%・値引きつき）→ 確定 → 受注 → 納品 → 請求書 → 発行 を行う。
func (e *env) issueChain(contactID, staffID int64) chain {
	e.t.Helper()
	var c chain
	var err error
	c.quoteID, _, err = e.svc.CreateQuote(e.ctx, sales.QuoteInput{
		CustomerID: e.customer, ContactID: &contactID, StaffEmployeeID: &staffID,
		Subject: "事務所改装工事", QuotedOn: "2026-09-10", ValidUntil: "2026-10-10", Discount: 10000,
		Note: "工期は約 2 週間です。",
		Lines: []sales.DocLine{
			line("内装工事一式", 1, 500000, 10),
			line("打合せ用 お茶菓子", 2, 1080, 8),
		},
	}, e.admin)
	e.must(err, "見積を作成")
	e.must(e.svc.ConfirmQuote(e.ctx, c.quoteID, 0, e.admin), "見積を確定")
	c.orderID, _, err = e.svc.ConvertQuoteToOrder(e.ctx, c.quoteID, sales.ConvertInput{OrderedOn: "2026-09-11"}, e.admin)
	e.must(err, "受注にする")
	o, err := e.svc.GetOrder(e.ctx, c.orderID)
	e.must(err, "受注を取得")
	var dl []sales.DeliveryLineInput
	for _, l := range o.Lines {
		dl = append(dl, sales.DeliveryLineInput{OrderLineID: l.ID, QuantityMilli: l.QuantityMilli})
	}
	c.deliveryID, _, err = e.svc.CreateDelivery(e.ctx, sales.DeliveryInput{OrderID: c.orderID, DeliveredOn: "2026-09-20",
		Note: "検収をお願いします。", Lines: dl}, e.admin)
	e.must(err, "納品を登録")
	d, err := e.svc.GetDelivery(e.ctx, c.deliveryID)
	e.must(err, "納品を取得")
	var ids []int64
	for _, l := range d.Lines {
		ids = append(ids, l.ID)
	}
	c.invoiceID, _, err = e.svc.CreateInvoice(e.ctx, sales.InvoiceInput{CustomerID: e.customer, InvoicedOn: "2026-09-30",
		DeliveryLineIDs: ids, Note: "お振込手数料はご負担ください。"}, e.admin)
	e.must(err, "請求書を作成")
	e.must(e.svc.IssueInvoice(e.ctx, c.invoiceID, 0, e.admin), "請求書を発行")
	return c
}

// rendered は 1 つの帳票の、画面（JSON）・PDF・Excel。
type rendered struct {
	screen []byte
	pdf    []byte
	text   string
	cells  []string
	print  *sales.PrintView
}

func (e *env) render(kind string, id int64) rendered {
	e.t.Helper()
	var (
		doc    *printdoc.Document
		frozen *sales.FrozenDocument
		err    error
	)
	switch kind {
	case sales.DocQuote:
		var q *sales.Quote
		if q, err = e.svc.GetQuote(e.ctx, id); err == nil {
			frozen = q.Frozen
			doc, err = e.svc.QuoteDocument(e.ctx, id)
		}
	case sales.DocDelivery:
		var d *sales.Delivery
		if d, err = e.svc.GetDelivery(e.ctx, id); err == nil {
			frozen = d.Frozen
			doc, err = e.svc.DeliveryDocument(e.ctx, id)
		}
	case sales.DocInvoice:
		var inv *sales.Invoice
		if inv, err = e.svc.GetInvoice(e.ctx, id); err == nil {
			frozen = inv.Frozen
			doc, err = e.svc.InvoiceDocument(e.ctx, id)
		}
	case sales.DocCreditNote:
		var cn *sales.CreditNote
		if cn, err = e.svc.GetCreditNote(e.ctx, id); err == nil {
			frozen = cn.Frozen
			doc, err = e.svc.CreditNoteDocument(e.ctx, id)
		}
	}
	e.must(err, kind+" を読む")
	if frozen == nil || frozen.Print == nil {
		e.t.Fatalf("%s %d: 発行した帳票の内容（frozen）がありません", kind, id)
	}
	screen, err := json.Marshal(frozen)
	e.must(err, "画面の JSON")
	doc.Creator = "試験"
	pdf, err := printdoc.RenderPDF(doc)
	e.must(err, "PDF")
	text, err := printdoc.PDFText(doc)
	e.must(err, "PDF の文字")
	var buf bytes.Buffer
	e.must(printdoc.WriteExcel(&buf, doc), "Excel")
	f, err := excelize.OpenReader(&buf)
	e.must(err, "Excel を開く")
	defer func() { _ = f.Close() }()
	rows, err := f.GetRows(f.GetSheetName(0))
	e.must(err, "Excel の行")
	var cells []string
	for _, r := range rows {
		for _, c := range r {
			if c != "" {
				cells = append(cells, c)
			}
		}
	}
	return rendered{screen: screen, pdf: pdf, text: strings.Join(text, ""), cells: cells, print: frozen.Print}
}

// checkAgreement は、画面（frozen.print）・PDF・Excel が、同じ帳票の同じ記載を持つことを確かめる。
func (e *env) checkAgreement(kind string, id int64) {
	e.t.Helper()
	r := e.render(kind, id)
	p := r.print
	var want []string
	for _, f := range p.Fields {
		want = append(want, f.Label, f.Value)
	}
	want = append(want, p.Recipient.Name, p.Issuer.Name, p.Subject)
	if p.Issuer.RegNo != "" {
		want = append(want, "登録番号　"+p.Issuer.RegNo)
	}
	for _, l := range p.Lines {
		want = append(want, l.Item)
	}
	for _, x := range p.Extra {
		want = append(want, x.Label, x.Value)
	}
	for _, w := range want {
		if w == "" {
			continue
		}
		if !strings.Contains(r.text, w) {
			e.t.Errorf("%s: 画面の「%s」が PDF にありません", kind, w)
		}
		if !r.excelHas(w) {
			e.t.Errorf("%s: 画面の「%s」が Excel にありません", kind, w)
		}
	}
	// 合計欄は、画面・PDF・Excel で同じ行・同じ値（PDF は「￥」付き、Excel は数値のセル）
	for _, tl := range p.Totals {
		if !strings.Contains(r.text, tl.Label+printdoc.Yen(tl.Value)) {
			e.t.Errorf("%s: 合計欄「%s %s」が PDF にありません", kind, tl.Label, printdoc.Yen(tl.Value))
		}
		if !r.excelHas(tl.Label) {
			e.t.Errorf("%s: 合計欄「%s」が Excel にありません", kind, tl.Label)
		}
	}
	for _, l := range p.Lines {
		if !strings.Contains(r.text, printdoc.Comma(l.Amount)) {
			e.t.Errorf("%s: 明細「%s」の金額 %d が PDF にありません", kind, l.Item, l.Amount)
		}
	}
}

func (r rendered) excelHas(s string) bool {
	for _, c := range r.cells {
		if strings.Contains(c, s) {
			return true
		}
	}
	return false
}

// 発行（確定・登録）したあとに、お客様・先方の担当者・自社の担当者・会社の情報をすべて変えても、
// 発行済みの見積書・納品書・請求書の画面・PDF・Excel・再ダウンロードが、1 バイトも変わらないこと。
func TestIssuedDocumentsStayIdenticalAfterMasterChanges(t *testing.T) {
	e := newEnv(t)
	contactID, staffID := e.setupMasters()
	c := e.issueChain(contactID, staffID)

	docs := []struct {
		kind string
		id   int64
	}{{sales.DocQuote, c.quoteID}, {sales.DocDelivery, c.deliveryID}, {sales.DocInvoice, c.invoiceID}}
	before := map[string]rendered{}
	for _, d := range docs {
		before[d.kind] = e.render(d.kind, d.id)
		// 同じ帳票を 2 回作っても同じ（再ダウンロード）
		again := e.render(d.kind, d.id)
		if !bytes.Equal(before[d.kind].pdf, again.pdf) {
			t.Fatalf("%s: 同じ帳票の PDF を 2 回作ると中身が違います", d.kind)
		}
	}

	// 発行したときの内容が載っている
	q := before[sales.DocQuote]
	for _, want := range []string{"株式会社サンプル商事", "購買部", "山田 太郎", "佐藤 一郎", "テスト工務店株式会社", "T1234567890123", "100-0001"} {
		if !strings.Contains(q.text, want) || !strings.Contains(string(q.screen), want) {
			t.Errorf("見積書の画面・PDF に「%s」がありません", want)
		}
	}
	inv := before[sales.DocInvoice]
	for _, want := range []string{"株式会社サンプル商事", "テスト工務店株式会社", "登録番号　T1234567890123", "サンプル銀行 本店 普通 1234567"} {
		if !strings.Contains(inv.text, want) || !inv.excelHas(want) {
			t.Errorf("請求書の PDF・Excel に「%s」がありません", want)
		}
	}

	e.changeMasters(contactID, staffID)

	for _, d := range docs {
		after := e.render(d.kind, d.id)
		b := before[d.kind]
		if !bytes.Equal(b.screen, after.screen) {
			t.Errorf("%s: お客様・会社の情報を変えたら、画面の内容が変わりました\n前: %s\n後: %s", d.kind, b.screen, after.screen)
		}
		if !bytes.Equal(b.pdf, after.pdf) {
			t.Errorf("%s: お客様・会社の情報を変えたら、PDF（再ダウンロード）が変わりました", d.kind)
		}
		if strings.Join(b.cells, "|") != strings.Join(after.cells, "|") {
			t.Errorf("%s: お客様・会社の情報を変えたら、Excel が変わりました\n前: %v\n後: %v", d.kind, b.cells, after.cells)
		}
		for _, stale := range []string{"株式会社新社名", "新しい会社名株式会社", "T9999999999999", "鈴木 花子", "高橋 二郎", "別の銀行"} {
			if strings.Contains(after.text, stale) || after.excelHas(stale) || strings.Contains(string(after.screen), stale) {
				t.Errorf("%s: 発行のあとに変えた情報「%s」が、発行済みの帳票に出ています", d.kind, stale)
			}
		}
	}

	// 発行していない帳票（新しい下書き）は、いまの情報で作る
	draft, _, err := e.svc.CreateQuote(e.ctx, sales.QuoteInput{CustomerID: e.customer, Subject: "追加工事", QuotedOn: "2026-10-01",
		Lines: []sales.DocLine{line("追加工事", 1, 1000, 10)}}, e.admin)
	e.must(err, "下書きの見積")
	doc, err := e.svc.QuoteDocument(e.ctx, draft)
	e.must(err, "下書きの見積書")
	if doc.Recipient.Name != "株式会社新社名" || doc.Issuer.RegNo != "T9999999999999" || doc.Stamp != "下書き" {
		t.Fatalf("下書きの見積書は、いまの情報で作るはずです: %+v %+v %s", doc.Recipient, doc.Issuer, doc.Stamp)
	}
}

// 画面（frozen.print）・PDF・Excel が、同じ帳票の同じ記載（番号・日付・宛先・発行者・登録番号・明細・税率ごとの合計・消費税・値引き・振込先）を持つこと。
func TestScreenPDFExcelAgree(t *testing.T) {
	e := newEnv(t)
	contactID, staffID := e.setupMasters()
	c := e.issueChain(contactID, staffID)
	for _, d := range []struct {
		kind string
		id   int64
	}{{sales.DocQuote, c.quoteID}, {sales.DocDelivery, c.deliveryID}, {sales.DocInvoice, c.invoiceID}} {
		e.checkAgreement(d.kind, d.id)
	}

	// 値引きは税率ごとに割り振り、見積書にその内訳を載せる（10%: 9,957 円・8%: 43 円）
	q := e.render(sales.DocQuote, c.quoteID)
	var sawTen, sawEight bool
	for _, tl := range q.print.Totals {
		if tl.Label == "　うち10%対象分の値引き" && tl.Value == -9957 {
			sawTen = true
		}
		if tl.Label == "　うち8%・軽減税率対象分の値引き" && tl.Value == -43 {
			sawEight = true
		}
	}
	if !sawTen || !sawEight {
		t.Fatalf("見積書の合計欄に、税率ごとの値引きの割り振りがありません: %+v", q.print.Totals)
	}
	quote, _ := e.svc.GetQuote(e.ctx, c.quoteID)
	if quote.Frozen.Rounding != sales.RoundFloor || quote.Frozen.PriceBasisLabel != "税抜" {
		t.Fatalf("端数処理・税抜の区分: %s %s", quote.Frozen.Rounding, quote.Frozen.PriceBasisLabel)
	}
	rows := quote.Frozen.TaxRows
	if len(rows) != 2 || rows[0].TaxRate != 10 || rows[0].Gross != 500000 || rows[0].Discount != 9957 || rows[0].Taxable != 490043 ||
		rows[0].Tax != 49004 || rows[1].TaxRate != 8 || rows[1].Discount != 43 || rows[1].Taxable != 2117 || rows[1].Tax != 169 {
		t.Fatalf("税率ごとの合計: %+v", rows)
	}
	// 請求書の明細には取引の日（納品日）と、軽減税率の印・注記が載る
	inv := e.render(sales.DocInvoice, c.invoiceID)
	if !strings.Contains(inv.text, "2026/09/20") || !strings.Contains(inv.text, "8%※") || !strings.Contains(inv.text, "※は軽減税率（8%）対象品目です。") {
		t.Fatalf("請求書の PDF に取引の日・軽減税率の印がありません: %s", inv.text)
	}

	// 訂正版（修正インボイス）と、返品の返還請求書も、画面・PDF・Excel が同じであること
	e.allowDirectCancel()
	before, _ := e.svc.GetInvoice(e.ctx, c.invoiceID)
	fixedID, _, err := e.svc.CorrectInvoice(e.ctx, c.invoiceID,
		sales.CorrectionInput{Reason: "宛名の会社名の誤り", Version: before.Version}, e.admin)
	e.must(err, "訂正版を作る")
	fixed, _ := e.svc.GetInvoice(e.ctx, fixedID)
	e.must(e.svc.IssueInvoice(e.ctx, fixedID, fixed.Version, e.admin), "訂正版を発行")
	var creditLines []sales.CreditNoteLineInput
	for _, l := range e.creditableLines(fixedID) {
		if l.TaxRate == 8 {
			creditLines = append(creditLines, sales.CreditNoteLineInput{InvoiceLineID: l.InvoiceLineID, QuantityMilli: 1000})
		}
	}
	cnID, _, err := e.svc.CreateCreditNote(e.ctx, sales.CreditNoteInput{InvoiceID: fixedID, Kind: sales.CreditReturn,
		CreditedOn: "2026-10-05", Reason: "1 箱を返品", Lines: creditLines}, e.admin)
	e.must(err, "返還請求書を発行")
	e.checkAgreement(sales.DocInvoice, fixedID)
	e.checkAgreement(sales.DocCreditNote, cnID)

	// 返還請求書には、元の請求番号・元の取引の日・軽減税率の印が載る（適格返還請求書の記載事項）
	cn := e.render(sales.DocCreditNote, cnID)
	fixedInv, _ := e.svc.GetInvoice(e.ctx, fixedID)
	for _, want := range []string{fixedInv.InvoiceNo, "2026/09/20", "8%※", "返品"} {
		if !strings.Contains(cn.text, want) {
			t.Errorf("返還請求書の PDF に「%s」がありません", want)
		}
	}
}

// 消費税は、帳票ごと・税率ごとに 1 回だけ端数処理する（明細ごとに丸めて足さない）。会社の設定の方法を使い、写しに残す。
func TestTaxRoundedOncePerRatePerDocument(t *testing.T) {
	// 10%: 104 円 × 3 行 = 312 円 → 31.2 円、8%: 106 円 × 3 行 = 318 円 → 25.44 円
	// 明細ごとに丸めると 10% は 10.4 円 × 3、8% は 8.48 円 × 3 になり、どの方法でも合計が変わる
	cases := []struct {
		mode       string
		ten, eight int64
	}{
		{sales.RoundFloor, 31, 25},
		{sales.RoundCeil, 32, 26},
		{sales.RoundHalf, 31, 25},
	}
	for _, tc := range cases {
		t.Run(tc.mode, func(t *testing.T) {
			e := newEnv(t)
			e.exec(`UPDATE company SET tax_rounding = ? WHERE id = 1`, tc.mode)
			id, _, err := e.svc.CreateQuote(e.ctx, sales.QuoteInput{CustomerID: e.customer, Subject: "端数の確かめ", QuotedOn: "2026-09-10",
				Lines: []sales.DocLine{
					line("部品A", 1, 104, 10), line("部品B", 1, 104, 10), line("部品C", 1, 104, 10),
					line("食品A", 1, 106, 8), line("食品B", 1, 106, 8), line("食品C", 1, 106, 8),
				}}, e.admin)
			e.must(err, "見積")
			e.must(e.svc.ConfirmQuote(e.ctx, id, 0, e.admin), "確定")
			q, err := e.svc.GetQuote(e.ctx, id)
			e.must(err, "見積を読む")
			if q.TaxTotal != tc.ten+tc.eight || q.Frozen.Rounding != tc.mode {
				t.Fatalf("消費税 %d（期待 %d）・端数処理 %s", q.TaxTotal, tc.ten+tc.eight, q.Frozen.Rounding)
			}
			got := map[int]int64{}
			for _, r := range q.Frozen.TaxRows {
				got[r.TaxRate] = r.Tax
			}
			if got[10] != tc.ten || got[8] != tc.eight {
				t.Fatalf("税率ごとの消費税: %v", got)
			}
			// 会社の端数処理の設定をあとで変えても、確定した見積書の消費税・端数処理は変わらない
			e.exec(`UPDATE company SET tax_rounding = 'round' WHERE id = 1`)
			q2, _ := e.svc.GetQuote(e.ctx, id)
			if q2.Frozen.Rounding != tc.mode || q2.TaxTotal != q.TaxTotal {
				t.Fatalf("端数処理の設定を変えたら、確定した見積書が変わりました: %s %d", q2.Frozen.Rounding, q2.TaxTotal)
			}
		})
	}
}

// 金額が、明細から税率ごとに 1 回の端数処理で計算し直した金額と合わない請求書は、発行しない（写しも作らない）。
func TestInvoiceWithInconsistentTotalsIsNotIssued(t *testing.T) {
	e := newEnv(t)
	contactID, staffID := e.setupMasters()
	c := e.issueChain(contactID, staffID)
	e.allowDirectCancel()
	// 同じ納品を請求するため、発行した請求書を取り消してから作り直す
	e.must(e.svc.CancelInvoice(e.ctx, c.invoiceID, "作り直し", 0, e.admin), "取消")
	d, _ := e.svc.GetDelivery(e.ctx, c.deliveryID)
	var ids []int64
	for _, l := range d.Lines {
		ids = append(ids, l.ID)
	}
	id, _, err := e.svc.CreateInvoice(e.ctx, sales.InvoiceInput{CustomerID: e.customer, InvoicedOn: "2026-10-01", DeliveryLineIDs: ids}, e.admin)
	e.must(err, "作り直し")
	// 作成中のうちに、何かの不具合で消費税が 1 円ずれたとする
	e.exec(`UPDATE invoice SET tax_total = tax_total + 1, total = total + 1 WHERE id = ?`, id)
	e.exec(`UPDATE document_tax_summary SET tax_amount = tax_amount + 1 WHERE doc_type = 'invoice' AND doc_id = ? AND tax_rate = 10`, id)
	e.expectCode(e.svc.IssueInvoice(e.ctx, id, 0, e.admin), sales.CodeTotalsMismatch, "金額の合わない請求書の発行")
	inv, _ := e.svc.GetInvoice(e.ctx, id)
	if inv.Status != sales.InvoiceDraft || inv.Frozen != nil {
		t.Fatalf("発行を止めたはずが: %s %+v", inv.Status, inv.Frozen)
	}
	if st, _ := sales.LoadSnapshot(e.ctx, e.db.Read(), sales.DocInvoice, id); st != nil {
		t.Fatal("発行を止めた請求書の写しが残っています")
	}
}

// この仕組みの前に発行した帳票（写しが無い）は、写しを自動で作らず、今の登録内容で表示していると画面・PDF に示す。
// 管理者が「移行時点の情報で固定」すると、発行時点ではないことを示したうえで、それ以後は変わらない。
func TestLegacyIssuedDocumentsShowNoticeAndFreezeHonestly(t *testing.T) {
	e := newEnv(t)
	contactID, staffID := e.setupMasters()
	c := e.issueChain(contactID, staffID)
	e.allowDirectCancel()
	e.must(e.svc.CancelInvoice(e.ctx, c.invoiceID, "前の版で発行した請求書の再現のため", 0, e.admin), "取消")
	d, _ := e.svc.GetDelivery(e.ctx, c.deliveryID)
	var ids []int64
	for _, l := range d.Lines {
		ids = append(ids, l.ID)
	}
	legacy, _, err := e.svc.CreateInvoice(e.ctx, sales.InvoiceInput{CustomerID: e.customer, InvoicedOn: "2026-08-31", DeliveryLineIDs: ids}, e.admin)
	e.must(err, "請求書")
	// 前の版の発行（写しを作らず、自社の情報の写しの列だけを書く）
	e.exec(`UPDATE invoice SET status = 'issued', issued_at = ?, issue_count = 1, issuer_name = '旧社名株式会社',
        issuer_address = '〒000-0000 旧住所', issuer_tel = '00-0000-0000', issuer_reg_no = 'T1111111111111' WHERE id = ?`,
		"2026-08-31T01:00:00Z", legacy)
	if st, _ := sales.LoadSnapshot(e.ctx, e.db.Read(), sales.DocInvoice, legacy); st != nil {
		t.Fatal("前の版で発行した請求書に、写しを自動で作ってしまいました")
	}

	inv, err := e.svc.GetInvoice(e.ctx, legacy)
	e.must(err, "前の版の請求書")
	f := inv.Frozen
	if f == nil || f.State != sales.SnapshotStateLegacy || !f.CanFreeze || !strings.Contains(f.Notice, "完全には再現できない") {
		t.Fatalf("前の版の請求書の注意: %+v", f)
	}
	if f.Print.Issuer.Name != "旧社名株式会社" || f.Print.Issuer.RegNo != "T1111111111111" || f.Print.Recipient.Name != "株式会社サンプル商事" {
		t.Fatalf("発行者は発行したときの写し、宛先は今の登録内容のはず: %+v %+v", f.Print.Issuer, f.Print.Recipient)
	}
	doc, _ := e.svc.InvoiceDocument(e.ctx, legacy)
	if !strings.Contains(doc.Footer, "発行時点の内容を保存する前に発行した") {
		t.Fatalf("前の版の請求書の PDF に注意がありません: %q", doc.Footer)
	}
	// 固定する前は、お客様の情報を変えると表示が変わる（だから注意を出している）
	e.exec(`UPDATE customer SET name = '株式会社途中の名前' WHERE id = ?`, e.customer)
	inv, _ = e.svc.GetInvoice(e.ctx, legacy)
	if inv.Frozen.Print.Recipient.Name != "株式会社途中の名前" {
		t.Fatalf("固定する前の請求書は今の登録内容で表示するはず: %s", inv.Frozen.Print.Recipient.Name)
	}

	// 管理者が、移行時点の情報で固定する
	e.must(e.svc.FreezeLegacy(e.ctx, sales.DocInvoice, legacy, e.admin), "移行時点の情報で固定")
	inv, _ = e.svc.GetInvoice(e.ctx, legacy)
	f = inv.Frozen
	if f.State != sales.SnapshotBasisMigration || f.CanFreeze || !strings.Contains(f.Label, "発行時点ではない") ||
		!strings.Contains(f.Notice, "発行した時点の情報ではありません") || f.FixedBy != "管理者" {
		t.Fatalf("移行時点で固定した請求書の表示: %+v", f)
	}
	if !strings.Contains(f.Print.Footer, "発行した時点の内容ではありません") {
		t.Fatalf("移行時点で固定した請求書の PDF の注意: %q", f.Print.Footer)
	}
	var summary string
	if err := e.db.Read().QueryRowContext(e.ctx, `SELECT summary FROM audit_log WHERE target_type = 'invoice' AND target_id = ?
        AND summary LIKE '%移行時点%' ORDER BY id DESC LIMIT 1`, legacy).Scan(&summary); err != nil ||
		!strings.Contains(summary, "発行した時点の情報ではありません") {
		t.Fatalf("移行時点の固定が操作履歴にありません: %q %v", summary, err)
	}
	// 固定したあとは変わらない
	e.exec(`UPDATE customer SET name = '株式会社さらに別の名前' WHERE id = ?`, e.customer)
	inv, _ = e.svc.GetInvoice(e.ctx, legacy)
	if inv.Frozen.Print.Recipient.Name != "株式会社途中の名前" {
		t.Fatalf("固定したあとに、宛先が変わりました: %s", inv.Frozen.Print.Recipient.Name)
	}
	e.expectCode(e.svc.FreezeLegacy(e.ctx, sales.DocInvoice, legacy, e.admin), sales.CodeAlreadyFrozen, "2 回目の固定")
	e.expectCode(e.svc.FreezeLegacy(e.ctx, sales.DocInvoice, c.invoiceID, e.admin), sales.CodeAlreadyFrozen, "発行の時点で固定した請求書の固定")

	// 確定していない見積は固定できない
	draft, _, err := e.svc.CreateQuote(e.ctx, sales.QuoteInput{CustomerID: e.customer, Subject: "下書き", QuotedOn: "2026-10-01",
		Lines: []sales.DocLine{line("品", 1, 100, 10)}}, e.admin)
	e.must(err, "下書き")
	e.expectCode(e.svc.FreezeLegacy(e.ctx, sales.DocQuote, draft, e.admin), sales.CodeNotIssued, "下書きの固定")
	if q, _ := e.svc.GetQuote(e.ctx, draft); q.Frozen != nil {
		t.Fatal("下書きの見積に、発行した帳票の内容が付いています")
	}
}

// 発行した帳票・明細・税率ごとの内訳・写し・関連の記録は、DB でも消せない（完全削除の権限・不具合でも）。
func TestIssuedDocumentsAreRetainedByTheDatabase(t *testing.T) {
	e := newEnv(t)
	contactID, staffID := e.setupMasters()
	c := e.issueChain(contactID, staffID)
	// deleted_at（ごみ箱への移動）は、お試し用データの取り除き（internal/seed）だけが使う。
	// ふだんの画面・API には伝票をごみ箱へ入れる道が無く、行・明細・写しは消せない
	for _, q := range []struct {
		sql  string
		args []any
	}{
		{`DELETE FROM invoice WHERE id = ?`, []any{c.invoiceID}},
		{`DELETE FROM invoice_line WHERE invoice_id = ?`, []any{c.invoiceID}},
		{`DELETE FROM document_tax_summary WHERE doc_type = 'invoice' AND doc_id = ?`, []any{c.invoiceID}},
		{`UPDATE document_tax_summary SET tax_amount = 0 WHERE doc_type = 'invoice' AND doc_id = ?`, []any{c.invoiceID}},
		{`DELETE FROM delivery WHERE id = ?`, []any{c.deliveryID}},
		{`DELETE FROM delivery_line WHERE delivery_id = ?`, []any{c.deliveryID}},
		{`DELETE FROM quote WHERE id = ?`, []any{c.quoteID}},
		{`DELETE FROM quote_line WHERE quote_id = ?`, []any{c.quoteID}},
		{`DELETE FROM document_tax_summary WHERE doc_type = 'quote' AND doc_id = ?`, []any{c.quoteID}},
	} {
		err := e.execErr(q.sql, q.args...)
		if err == nil || !strings.Contains(err.Error(), "issued_document_retained") {
			t.Errorf("%s: 発行した帳票を消せてしまいます（%v）", q.sql, err)
		}
	}
	for _, q := range []string{
		`UPDATE sales_document_snapshot SET payload = '{}' WHERE doc_type = 'invoice' AND doc_id = ?`,
		`DELETE FROM sales_document_snapshot WHERE doc_type = 'invoice' AND doc_id = ?`,
	} {
		err := e.execErr(q, c.invoiceID)
		if err == nil || !strings.Contains(err.Error(), "issued_document_snapshot_is_immutable") {
			t.Errorf("%s: 発行した時点の帳票の内容を変えられてしまいます（%v）", q, err)
		}
	}
	// 取り消しても（取消は記録として残る）消せない
	e.allowDirectCancel()
	e.must(e.svc.CancelInvoice(e.ctx, c.invoiceID, "取消の記録", 0, e.admin), "取消")
	if err := e.execErr(`DELETE FROM invoice WHERE id = ?`, c.invoiceID); err == nil {
		t.Fatal("取り消した請求書を消せてしまいます")
	}
	// 取り消した請求書も、発行した時点の内容のまま「取消」の印で出る
	inv, _ := e.svc.GetInvoice(e.ctx, c.invoiceID)
	if inv.Frozen == nil || inv.Frozen.State != sales.SnapshotBasisIssue || inv.Frozen.Print.Stamp != "取消" {
		t.Fatalf("取り消した請求書の表示: %+v", inv.Frozen)
	}
	// 作成中の見積は、これまでどおり直せる（明細を消して入れ直す）
	draft, _, err := e.svc.CreateQuote(e.ctx, sales.QuoteInput{CustomerID: e.customer, Subject: "下書き", QuotedOn: "2026-10-01",
		Lines: []sales.DocLine{line("品", 1, 100, 10)}}, e.admin)
	e.must(err, "下書き")
	e.must(e.svc.UpdateQuote(e.ctx, sales.QuoteInput{ID: draft, CustomerID: e.customer, Subject: "下書き（直した）", QuotedOn: "2026-10-01",
		Lines: []sales.DocLine{line("品", 2, 100, 10)}}, e.admin), "下書きを直す")
}
