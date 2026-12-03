package sales_test

// 定期請求の試験。月末・日の無い月・二重生成・止まっていたぶんの拾い直しが主眼。

import (
	"context"
	"sync"
	"testing"

	"gyomu/app/internal/sales"
)

// --- 生成（DB を使う）-------------------------------------------------------

func recurringFixture(t *testing.T) (*env, int64) {
	t.Helper()
	e := newEnv(t)
	ctx := context.Background()
	id, err := e.svc.SaveRecurring(ctx, 0, sales.RecurringInput{
		Title: "保守契約", CustomerID: e.customer, IntervalMonths: 1,
		StartOn: "2026-01-31", IssueDay: 31, DayPolicy: "last_day",
		DueMonthOffset: 1, DueDay: 31,
		Lines: []sales.RecurringLineInput{
			{ItemName: "月額保守", QuantityMilli: 1000, Unit: "式", UnitPrice: 30000, TaxCategory: "standard"},
		},
	}, e.admin)
	if err != nil {
		t.Fatalf("定期請求を作れません: %v", err)
	}
	return e, id
}

func TestGenerateCreatesInvoiceOnce(t *testing.T) {
	e, id := recurringFixture(t)
	ctx := context.Background()

	invID, created, err := e.svc.GenerateRecurring(ctx, id, "2026-01", e.admin)
	if err != nil {
		t.Fatalf("作れません: %v", err)
	}
	if !created || invID == 0 {
		t.Fatalf("請求書ができていません（created=%v id=%d）", created, invID)
	}
	// **同じ期間ぶんを 2 回は作らない**
	_, created2, err := e.svc.GenerateRecurring(ctx, id, "2026-01", e.admin)
	if err != nil {
		t.Fatalf("2 回目で誤りになりました: %v", err)
	}
	if created2 {
		t.Fatal("**同じ期間ぶんの請求書が 2 通できました**")
	}
	var n int
	if err := e.db.Read().QueryRowContext(ctx,
		`SELECT COUNT(*) FROM invoice WHERE recurring_id = ?`, id).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("請求書 = %d 通（1 通のはず）", n)
	}
	// 既存の請求書として、税と合計が入っている
	var total, tax int64
	var status, no string
	if err := e.db.Read().QueryRowContext(ctx,
		`SELECT total, tax_total, status, invoice_no FROM invoice WHERE id = ?`, invID).
		Scan(&total, &tax, &status, &no); err != nil {
		t.Fatal(err)
	}
	if total != 33000 || tax != 3000 {
		t.Errorf("合計 %d・税 %d（33000・3000 のはず）", total, tax)
	}
	if status != "draft" {
		t.Errorf("状態 = %s（draft のはず。発行は既存の承認・発行の道を通る）", status)
	}
	if no == "" {
		t.Error("採番されていません")
	}
}

// 同時に 2 つ走っても、請求書は 1 通だけ。
func TestGenerateConcurrentMakesOne(t *testing.T) {
	e, id := recurringFixture(t)
	ctx := context.Background()
	var wg sync.WaitGroup
	results := make([]bool, 4)
	errs := make([]error, 4)
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, created, err := e.svc.GenerateRecurring(ctx, id, "2026-01", e.admin)
			results[i], errs[i] = created, err
		}(i)
	}
	wg.Wait()
	made := 0
	for i := range results {
		if errs[i] != nil {
			t.Fatalf("%d 本目が誤りになりました: %v", i, errs[i])
		}
		if results[i] {
			made++
		}
	}
	if made != 1 {
		t.Fatalf("**%d 通できました**（1 通のはず）", made)
	}
	var n int
	if err := e.db.Read().QueryRowContext(ctx,
		`SELECT COUNT(*) FROM invoice WHERE recurring_id = ?`, id).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("請求書 = %d 通（1 通のはず）", n)
	}
}

// 止まっていたぶんを、次に起動したときに拾える。
func TestDueRecurringFindsMissedPeriods(t *testing.T) {
	e, id := recurringFixture(t)
	ctx := context.Background()
	// 3 月末まで進んだが、1 度も作っていない
	due, err := e.svc.DueRecurring(ctx, "2026-03-31")
	if err != nil {
		t.Fatal(err)
	}
	if len(due) != 3 {
		t.Fatalf("未作成 = %d 件（1〜3 月の 3 件のはず）: %+v", len(due), due)
	}
	for i, want := range []string{"2026-01", "2026-02", "2026-03"} {
		if due[i].PeriodKey != want {
			t.Errorf("%d 件目 = %s（%s のはず）", i+1, due[i].PeriodKey, want)
		}
	}
	// 2 月ぶんだけ作ると、残りは 2 件
	if _, _, err := e.svc.GenerateRecurring(ctx, id, "2026-02", e.admin); err != nil {
		t.Fatal(err)
	}
	due, err = e.svc.DueRecurring(ctx, "2026-03-31")
	if err != nil {
		t.Fatal(err)
	}
	if len(due) != 2 {
		t.Fatalf("未作成 = %d 件（2 件のはず）: %+v", len(due), due)
	}
}

// 一時停止すると作らない。再開すると、また作れる。
func TestPausedDoesNotGenerate(t *testing.T) {
	e, id := recurringFixture(t)
	ctx := context.Background()
	if err := e.svc.SetRecurringStatus(ctx, id, sales.RecurringPaused, e.admin); err != nil {
		t.Fatal(err)
	}
	_, created, err := e.svc.GenerateRecurring(ctx, id, "2026-01", e.admin)
	if err != nil {
		t.Fatal(err)
	}
	if created {
		t.Fatal("**一時停止なのに請求書ができました**")
	}
	var status, reason string
	if err := e.db.Read().QueryRowContext(ctx,
		`SELECT status, reason FROM recurring_invoice_run WHERE recurring_id = ? AND period_key = '2026-01'`, id).
		Scan(&status, &reason); err != nil {
		t.Fatal(err)
	}
	if status != sales.RunSkipped || reason == "" {
		t.Errorf("控え = %s・理由 %q（skipped と理由が要る）", status, reason)
	}
	// 一時停止のあいだは、予定にも出さない
	due, err := e.svc.DueRecurring(ctx, "2026-03-31")
	if err != nil {
		t.Fatal(err)
	}
	if len(due) != 0 {
		t.Errorf("一時停止なのに予定に %d 件出ています", len(due))
	}
}

// 明細を直しても、**すでに作った請求書は変わらない**。
func TestChangingTemplateDoesNotTouchIssuedInvoice(t *testing.T) {
	e, id := recurringFixture(t)
	ctx := context.Background()
	invID, _, err := e.svc.GenerateRecurring(ctx, id, "2026-01", e.admin)
	if err != nil {
		t.Fatal(err)
	}
	var before int64
	if err := e.db.Read().QueryRowContext(ctx, `SELECT total FROM invoice WHERE id = ?`, invID).
		Scan(&before); err != nil {
		t.Fatal(err)
	}
	// 3 月から値上げ
	cur, err := e.svc.GetRecurring(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.SaveRecurring(ctx, id, sales.RecurringInput{
		Title: cur.Title, CustomerID: cur.CustomerID, IntervalMonths: 1,
		StartOn: cur.StartOn, IssueDay: 31, DayPolicy: "last_day",
		DueMonthOffset: 1, DueDay: 31, EffectiveFrom: "2026-03",
		Lines: []sales.RecurringLineInput{
			{ItemName: "月額保守", QuantityMilli: 1000, Unit: "式", UnitPrice: 40000, TaxCategory: "standard"},
		},
	}, e.admin); err != nil {
		t.Fatal(err)
	}
	var after int64
	if err := e.db.Read().QueryRowContext(ctx, `SELECT total FROM invoice WHERE id = ?`, invID).
		Scan(&after); err != nil {
		t.Fatal(err)
	}
	if after != before {
		t.Fatalf("**発行済みの請求書が書き換わりました**（%d → %d）", before, after)
	}
	// 2 月ぶんは前の金額、3 月ぶんは新しい金額
	feb, _, err := e.svc.GenerateRecurring(ctx, id, "2026-02", e.admin)
	if err != nil {
		t.Fatal(err)
	}
	mar, _, err := e.svc.GenerateRecurring(ctx, id, "2026-03", e.admin)
	if err != nil {
		t.Fatal(err)
	}
	var febTotal, marTotal int64
	_ = e.db.Read().QueryRowContext(ctx, `SELECT total FROM invoice WHERE id = ?`, feb).Scan(&febTotal)
	_ = e.db.Read().QueryRowContext(ctx, `SELECT total FROM invoice WHERE id = ?`, mar).Scan(&marTotal)
	if febTotal != 33000 {
		t.Errorf("2 月ぶん = %d（33000 のはず。将来の変更が過去に効いています）", febTotal)
	}
	if marTotal != 44000 {
		t.Errorf("3 月ぶん = %d（44000 のはず。将来の変更が効いていません）", marTotal)
	}
}

// 日の無い月は「作らない」を選べる。
func TestSkipPolicyRecordsSkip(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	custID := e.customer
	id, err := e.svc.SaveRecurring(ctx, 0, sales.RecurringInput{
		Title: "月額", CustomerID: custID, IntervalMonths: 1,
		StartOn: "2026-01-30", IssueDay: 30, DayPolicy: "skip",
		DueMonthOffset: 1, DueDay: 31,
		Lines: []sales.RecurringLineInput{{ItemName: "月額", QuantityMilli: 1000, UnitPrice: 10000, TaxCategory: "standard"}},
	}, e.admin)
	if err != nil {
		t.Fatal(err)
	}
	_, created, err := e.svc.GenerateRecurring(ctx, id, "2026-02", e.admin)
	if err != nil {
		t.Fatal(err)
	}
	if created {
		t.Fatal("**2 月 30 日は無いのに請求書ができました**")
	}
	var status, reason string
	if err := e.db.Read().QueryRowContext(ctx,
		`SELECT status, reason FROM recurring_invoice_run WHERE recurring_id = ? AND period_key = '2026-02'`, id).
		Scan(&status, &reason); err != nil {
		t.Fatal(err)
	}
	if status != sales.RunSkipped {
		t.Errorf("控え = %s（skipped のはず）", status)
	}
	if reason == "" {
		t.Error("作らなかった理由が残っていません")
	}
}

// 税区分ごとに、正しい税率で請求書に載る。
func TestTaxCategoryMapsToRate(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	custID := e.customer
	id, err := e.svc.SaveRecurring(ctx, 0, sales.RecurringInput{
		Title: "定期便", CustomerID: custID, IntervalMonths: 1,
		StartOn: "2026-01-31", IssueDay: 31, DayPolicy: "last_day",
		DueMonthOffset: 1, DueDay: 31,
		Lines: []sales.RecurringLineInput{
			{ItemName: "保守", QuantityMilli: 1000, UnitPrice: 10000, TaxCategory: "standard"},
			{ItemName: "食品", QuantityMilli: 1000, UnitPrice: 10000, TaxCategory: "reduced"},
			{ItemName: "印紙", QuantityMilli: 1000, UnitPrice: 10000, TaxCategory: "exempt"},
		},
	}, e.admin)
	if err != nil {
		t.Fatal(err)
	}
	invID, _, err := e.svc.GenerateRecurring(ctx, id, "2026-01", e.admin)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := e.db.Read().QueryContext(ctx,
		`SELECT tax_rate FROM invoice_line WHERE invoice_id = ? ORDER BY line_no`, invID)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var got []int
	for rows.Next() {
		var r int
		if err := rows.Scan(&r); err != nil {
			t.Fatal(err)
		}
		got = append(got, r)
	}
	want := []int{10, 8, 0}
	if len(got) != 3 {
		t.Fatalf("明細 = %d 行（3 行のはず）", len(got))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("%d 行目の税率 = %d%%（%d%% のはず）", i+1, got[i], want[i])
		}
	}
	var total int64
	_ = e.db.Read().QueryRowContext(ctx, `SELECT total FROM invoice WHERE id = ?`, invID).Scan(&total)
	if total != 11000+10800+10000 {
		t.Errorf("合計 = %d（31800 のはず）", total)
	}
}
