package integrations

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"

	"gyomu/app/internal/biz"
	"gyomu/app/internal/sales"
	"gyomu/app/internal/store"
	"gyomu/app/internal/timeutil"
)

// customer は顧客を 1 件作る。
func customer(t *testing.T, db *store.DB, code, name string) int64 {
	t.Helper()
	now := timeutil.NowString()
	res, err := db.Write().ExecContext(context.Background(),
		`INSERT INTO customer (code, name, created_at, updated_at) VALUES (?,?,?,?)`, code, name, now, now)
	if err != nil {
		t.Fatalf("顧客を作れません: %v", err)
	}
	id, _ := res.LastInsertId()
	return id
}

// issuedInvoice は、発行した請求書と、その発行時点の写しを作る。
func issuedInvoice(t *testing.T, db *store.DB, no string, customerID int64, date string, taxable, tax int64, rate int) int64 {
	t.Helper()
	ctx := context.Background()
	now := timeutil.NowString()
	res, err := db.Write().ExecContext(ctx, `
        INSERT INTO invoice (invoice_no, customer_id, invoiced_on, status, subtotal, tax_total, total,
            issued_at, created_at, updated_at)
        VALUES (?,?,?,'issued',?,?,?,?,?,?)`,
		no, customerID, date, taxable, tax, taxable+tax, now, now, now)
	if err != nil {
		t.Fatalf("請求書を作れません: %v", err)
	}
	id, _ := res.LastInsertId()
	if _, err := db.Write().ExecContext(ctx, `
        INSERT INTO invoice_line (invoice_id, line_no, item_name, quantity_milli, unit_price, tax_rate, amount)
        VALUES (?,1,'作業一式',1000,?,?,?)`, id, taxable, rate, taxable); err != nil {
		t.Fatalf("請求書の明細を作れません: %v", err)
	}
	snap := sales.Snapshot{
		Format: sales.SnapshotFormat, Basis: "issue", FixedAt: now, DocType: "invoice", DocID: id,
		Title: "請求書", Number: no, Date: date, Subject: "9 月分",
		Recipient: sales.SnapshotParty{CustomerID: customerID, Name: "株式会社ABC商事"},
		Subtotal:  taxable, TaxTotal: tax, Total: taxable + tax,
		TaxRows: []sales.SnapshotTaxRow{{TaxRate: rate, Gross: taxable, Taxable: taxable, Tax: tax}},
	}
	payload, err := json.Marshal(snap)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(payload)
	if _, err := db.Write().ExecContext(ctx, `
        INSERT INTO sales_document_snapshot (doc_type, doc_id, basis, format, payload, payload_sha256, created_at)
        VALUES ('invoice',?,'issue',?,?,?,?)`,
		id, sales.SnapshotFormat, string(payload), hex.EncodeToString(sum[:]), now); err != nil {
		t.Fatalf("写しを作れません: %v", err)
	}
	return id
}

func payment(t *testing.T, db *store.DB, customerID int64, date string, amount int64, method string) int64 {
	t.Helper()
	now := timeutil.NowString()
	res, err := db.Write().ExecContext(context.Background(), `
        INSERT INTO payment (customer_id, paid_on, amount, method, created_at, updated_at)
        VALUES (?,?,?,?,?,?)`, customerID, date, amount, method, now, now)
	if err != nil {
		t.Fatalf("入金を作れません: %v", err)
	}
	id, _ := res.LastInsertId()
	return id
}

func salesMapping(e *env, t *testing.T) {
	t.Helper()
	ctx := context.Background()
	for _, m := range []MappingRow{
		{Source: SourceSales, Detail: "10", DebitAccount: "売掛金", CreditAccount: "売上高",
			CreditTax: "課税売上10%", MemoRule: "{取引先} {伝票番号}", Enabled: true},
		{Source: SourcePayment, Detail: "transfer", DebitAccount: "普通預金", CreditAccount: "売掛金",
			MemoRule: "{取引先} 入金 {日付}", Enabled: true},
	} {
		if _, err := e.svc.SaveMapping(ctx, m, e.actor()); err != nil {
			t.Fatalf("対応表を保存できません: %v", err)
		}
	}
}

// 対応表が無ければ、候補は作るが「未設定」になり、承認も書き出しもできない。
func TestJournalUnmappedCannotBeApproved(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	cust := customer(t, e.db, "C001", "株式会社ABC商事")
	issuedInvoice(t, e.db, "INV-001", cust, "2026-09-10", 100000, 10000, 10)

	res, err := e.svc.BuildJournals(ctx, "2026-09-01", "2026-09-30", e.actor())
	if err != nil {
		t.Fatal(err)
	}
	if res.Created != 1 || res.Unmapped != 1 {
		t.Fatalf("候補の数が違います: %+v", res)
	}
	entries, err := e.svc.Journals(ctx, JournalFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || !entries[0].Unmapped {
		t.Fatalf("未設定の印が付いていません: %+v", entries)
	}
	if entries[0].Lines[0].Account != "" {
		t.Errorf("対応表が無いのに勘定科目を決めています: %q", entries[0].Lines[0].Account)
	}
	_, skipped, err := e.svc.ApproveJournals(ctx, []int64{entries[0].ID}, e.actor())
	if err != nil {
		t.Fatal(err)
	}
	if len(skipped) != 1 || !strings.Contains(skipped[0], "対応表") {
		t.Errorf("未設定の候補を承認できてしまいました: %+v", skipped)
	}

	ov, err := e.svc.MappingOverview(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if ov.Ready {
		t.Error("対応表が無いのに「使える」としています")
	}
	found := false
	for _, n := range ov.Needs {
		if n.Source == SourceSales && n.Detail == "10" {
			found = true
			if n.Suggestion.DebitAccount != "売掛金" || n.Suggestion.Caution == "" {
				t.Errorf("参考の案が足りません: %+v", n.Suggestion)
			}
		}
	}
	if !found {
		t.Errorf("足りない対応を見つけていません: %+v", ov.Needs)
	}
}

// 対応表を決めれば、候補が埋まり、承認 → 書き出しができる。二重計上は起きない。
func TestJournalApproveExportAndNoDoublePosting(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	cust := customer(t, e.db, "C001", "株式会社ABC商事")
	issuedInvoice(t, e.db, "INV-001", cust, "2026-09-10", 100000, 10000, 10)
	payment(t, e.db, cust, "2026-09-25", 110000, "transfer")
	salesMapping(e, t)

	if _, err := e.svc.BuildJournals(ctx, "2026-09-01", "2026-09-30", e.actor()); err != nil {
		t.Fatal(err)
	}
	entries, err := e.svc.Journals(ctx, JournalFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 {
		t.Fatalf("候補が %d 件です（売上と入金の 2 件のはず）", len(entries))
	}
	inv := entries[0]
	if inv.Unmapped || !inv.Balanced || inv.Total != 110000 {
		t.Fatalf("売上の候補が正しくありません: %+v", inv)
	}
	if inv.Lines[0].Account != "売掛金" || inv.Lines[1].Account != "売上高" {
		t.Errorf("勘定科目が対応表のとおりではありません: %+v", inv.Lines)
	}
	if inv.Lines[1].TaxCategory != "課税売上10%" || inv.Lines[1].TaxAmount != 10000 {
		t.Errorf("税区分・税額が違います: %+v", inv.Lines[1])
	}
	if !strings.Contains(inv.Lines[0].Memo, "INV-001") {
		t.Errorf("摘要の規則が効いていません: %q", inv.Lines[0].Memo)
	}

	// もう一度作っても、同じ元から候補は増えない（連携 ID が 1 つだけ）
	again, err := e.svc.BuildJournals(ctx, "2026-09-01", "2026-09-30", e.actor())
	if err != nil {
		t.Fatal(err)
	}
	if again.Created != 0 {
		t.Errorf("同じ元から候補を作り直しました: %+v", again)
	}
	entries, _ = e.svc.Journals(ctx, JournalFilter{})
	if len(entries) != 2 {
		t.Fatalf("候補が増えました: %d", len(entries))
	}

	ids := []int64{entries[0].ID, entries[1].ID}
	n, skipped, err := e.svc.ApproveJournals(ctx, ids, e.actor())
	if err != nil {
		t.Fatal(err)
	}
	if n != 2 || len(skipped) != 0 {
		t.Fatalf("承認できませんでした: %d %+v", n, skipped)
	}

	p, _ := AccountingPreset("")
	tid, err := e.svc.SaveAccountingTemplate(ctx, AccountingFromPreset(p, "試験用"), e.actor())
	if err != nil {
		t.Fatal(err)
	}
	in := AccountingExportInput{From: "2026-09-01", To: "2026-09-30", TemplateID: tid, Encoding: EncodingUTF8}
	pv, err := e.svc.PreviewAccounting(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if pv.EntryCount != 2 || !pv.Balanced {
		t.Fatalf("確認の中身が違います: %+v", pv)
	}
	file, err := e.svc.ExportAccounting(ctx, in, e.actor())
	if err != nil {
		t.Fatal(err)
	}
	body := string(file.Content)
	if !strings.Contains(body, "売掛金") || !strings.Contains(body, "課税売上10%") {
		t.Errorf("書き出しの中身が違います: %q", body)
	}

	// 書き出したあとは、同じ仕訳を二度と書き出さない（二重計上を防ぐ）
	pv2, err := e.svc.PreviewAccounting(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if pv2.EntryCount != 0 || len(pv2.Blocked) != 2 {
		t.Errorf("書き出し済みの仕訳を、また出そうとしています: %+v", pv2)
	}
	if _, err := e.svc.ExportAccounting(ctx, in, e.actor()); !biz.IsCode(err, "accounting_nothing_to_export") {
		t.Errorf("二重の書き出しを断りませんでした: %v", err)
	}
}

// 取り消した請求書には、逆仕訳の候補ができる（前の候補は消さない）。
func TestJournalReversalForCancelledInvoice(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	cust := customer(t, e.db, "C001", "株式会社ABC商事")
	id := issuedInvoice(t, e.db, "INV-001", cust, "2026-09-10", 100000, 10000, 10)
	salesMapping(e, t)
	if _, err := e.svc.BuildJournals(ctx, "2026-09-01", "2026-09-30", e.actor()); err != nil {
		t.Fatal(err)
	}
	if _, err := e.db.Write().ExecContext(ctx,
		`UPDATE invoice SET status = 'cancelled', cancelled_at = ? WHERE id = ?`,
		"2026-09-20T00:00:00Z", id); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.BuildJournals(ctx, "2026-09-01", "2026-09-30", e.actor()); err != nil {
		t.Fatal(err)
	}
	entries, err := e.svc.Journals(ctx, JournalFilter{})
	if err != nil {
		t.Fatal(err)
	}
	var main, rev *JournalEntry
	for i := range entries {
		switch entries[i].Kind {
		case "main":
			main = &entries[i]
		case "reversal":
			rev = &entries[i]
		}
	}
	if main == nil || rev == nil {
		t.Fatalf("元の候補と逆仕訳がそろっていません: %+v", entries)
	}
	if rev.EntryDate != "2026-09-20" {
		t.Errorf("逆仕訳の日付: %q", rev.EntryDate)
	}
	if rev.Lines[0].Side != "credit" || rev.Lines[0].Account != "売掛金" {
		t.Errorf("借方と貸方が入れ替わっていません: %+v", rev.Lines[0])
	}
	if !strings.Contains(rev.Lines[0].Memo, "取消") {
		t.Errorf("摘要に取消が入っていません: %q", rev.Lines[0].Memo)
	}
}

// 発行時点の写しが無い請求書は、仕訳にしない（当時の金額が分からないため）。
func TestJournalSkipsInvoiceWithoutSnapshot(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	cust := customer(t, e.db, "C001", "株式会社ABC商事")
	now := timeutil.NowString()
	if _, err := e.db.Write().ExecContext(ctx, `
        INSERT INTO invoice (invoice_no, customer_id, invoiced_on, status, subtotal, tax_total, total, created_at, updated_at)
        VALUES ('INV-OLD',?,'2026-09-10','issued',1000,100,1100,?,?)`, cust, now, now); err != nil {
		t.Fatal(err)
	}
	res, err := e.svc.BuildJournals(ctx, "2026-09-01", "2026-09-30", e.actor())
	if err != nil {
		t.Fatal(err)
	}
	if res.Created != 0 || res.Skipped != 1 {
		t.Fatalf("写しの無い請求書を仕訳にしました: %+v", res)
	}
	if len(res.Messages) == 0 || !strings.Contains(strings.Join(res.Messages, " "), "固定") {
		t.Errorf("理由を知らせていません: %+v", res.Messages)
	}
}

// freee 会計の「汎用形式」は、[表題行] / [明細行] の印と、確かめた列の並びで出る。
func TestFreeeAccountingPresetShape(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	cust := customer(t, e.db, "C001", "株式会社ABC商事")
	issuedInvoice(t, e.db, "INV-001", cust, "2026-09-10", 100000, 10000, 10)
	salesMapping(e, t)
	if _, err := e.svc.BuildJournals(ctx, "2026-09-01", "2026-09-30", e.actor()); err != nil {
		t.Fatal(err)
	}
	entries, _ := e.svc.Journals(ctx, JournalFilter{})
	if _, _, err := e.svc.ApproveJournals(ctx, []int64{entries[0].ID}, e.actor()); err != nil {
		t.Fatal(err)
	}
	p, ok := AccountingPreset(PresetFreeeAcc)
	if !ok {
		t.Fatal("freee 会計のひな型がありません")
	}
	if !strings.Contains(p.Source.URL, "support.freee.co.jp") {
		t.Errorf("出どころが書かれていません: %+v", p.Source)
	}
	tid, err := e.svc.SaveAccountingTemplate(ctx, AccountingFromPreset(p, ""), e.actor())
	if err != nil {
		t.Fatal(err)
	}
	file, err := e.svc.ExportAccounting(ctx,
		AccountingExportInput{From: "2026-09-01", To: "2026-09-30", TemplateID: tid, Encoding: EncodingUTF8}, e.actor())
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimRight(string(file.Content), "\r\n"), "\r\n")
	if !strings.HasPrefix(lines[0], "[表題行],日付,伝票番号,決算整理仕訳,借方勘定科目,") {
		t.Errorf("見出しの並びが違います: %q", lines[0])
	}
	if !strings.HasPrefix(lines[1], "[明細行],2026/09/10,") {
		t.Errorf("明細行の印・日付の書き方が違います: %q", lines[1])
	}
	if !strings.Contains(lines[1], "課税売上10%") {
		t.Errorf("税区分が入っていません: %q", lines[1])
	}
	// Shift_JIS でも書き出せる（freee は両方のテンプレートを配っている）
	if _, err := e.svc.ExportAccounting(ctx,
		AccountingExportInput{From: "2026-09-01", To: "2026-09-30", TemplateID: tid, Encoding: EncodingSJIS},
		e.actor()); !biz.IsCode(err, "accounting_nothing_to_export") {
		// すでに書き出し済みのため、二重の書き出しは断られるのが正しい
		t.Errorf("二重の書き出しを断りませんでした: %v", err)
	}
}
