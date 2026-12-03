package numbering_test

import (
	"context"
	"database/sql"
	"sync"
	"testing"
	"time"

	"gyomu/app/internal/numbering"
	"gyomu/app/internal/testfixture"
	"gyomu/app/internal/timeutil"
)

func date(t *testing.T, s string) time.Time {
	t.Helper()
	d, err := timeutil.ParseDate(s, timeutil.JST)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestPeriodKey(t *testing.T) {
	tests := []struct {
		name        string
		on          string
		reset       string
		fiscalStart int
		want        string
	}{
		{"リセットなし", "2026-09-10", numbering.ResetNone, 4, ""},
		{"暦年", "2026-09-10", numbering.ResetYear, 4, "2026"},
		{"年度（4月開始・年度内）", "2026-09-10", numbering.ResetFiscalYear, 4, "2026"},
		{"年度（4月開始・年度末）", "2026-03-31", numbering.ResetFiscalYear, 4, "2025"},
		{"年度（4月開始・年度始）", "2026-04-01", numbering.ResetFiscalYear, 4, "2026"},
		{"年度（1月開始）", "2026-03-31", numbering.ResetFiscalYear, 1, "2026"},
		{"月", "2026-09-10", numbering.ResetMonth, 4, "2026-09"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := numbering.PeriodKey(date(t, tc.on), tc.reset, tc.fiscalStart)
			if got != tc.want {
				t.Errorf("期の識別子が想定と異なります: got=%q want=%q", got, tc.want)
			}
		})
	}
}

func TestNextIncrements(t *testing.T) {
	ctx := context.Background()
	db := testfixture.NewDB(t)
	testfixture.Company(t, db, "テスト株式会社")

	on := date(t, "2026-09-10")
	var numbers []string

	for i := 0; i < 3; i++ {
		err := db.Tx(ctx, func(tx *sql.Tx) error {
			no, err := numbering.Next(ctx, tx, numbering.CodeQuote, on, 4)
			if err != nil {
				return err
			}
			numbers = append(numbers, no)
			return nil
		})
		if err != nil {
			t.Fatalf("採番に失敗しました: %v", err)
		}
	}

	want := []string{"Q-2026-0001", "Q-2026-0002", "Q-2026-0003"}
	for i, w := range want {
		if numbers[i] != w {
			t.Errorf("%d 件目の番号が想定と異なります: got=%q want=%q", i+1, numbers[i], w)
		}
	}
}

// 年度が変わったら連番が 1 に戻り、かつ番号は重複しないこと。
//
// 番号に年度を含めない設計だと、ここで重複が発生する。
func TestNextResetsPerFiscalYearWithoutCollision(t *testing.T) {
	ctx := context.Background()
	db := testfixture.NewDB(t)
	testfixture.Company(t, db, "テスト株式会社")

	take := func(on string) string {
		t.Helper()
		var no string
		err := db.Tx(ctx, func(tx *sql.Tx) error {
			var err error
			no, err = numbering.Next(ctx, tx, numbering.CodeQuote, date(t, on), 4)
			return err
		})
		if err != nil {
			t.Fatalf("採番に失敗しました: %v", err)
		}
		return no
	}

	first := take("2026-03-31")  // 2025 年度
	second := take("2026-04-01") // 2026 年度（連番はリセット）

	if first == second {
		t.Fatalf("年度をまたいで同じ番号が発行されました: %q", first)
	}
	if first != "Q-2025-0001" {
		t.Errorf("年度末の番号が想定と異なります: %q", first)
	}
	if second != "Q-2026-0001" {
		t.Errorf("年度始の番号が想定と異なります: %q", second)
	}
}

// 同時に採番しても番号が重複しないこと。
func TestNextIsUniqueUnderConcurrency(t *testing.T) {
	ctx := context.Background()
	db := testfixture.NewDB(t)
	testfixture.Company(t, db, "テスト株式会社")

	const workers = 30
	on := date(t, "2026-09-10")

	var (
		mu      sync.Mutex
		results []string
		errs    []error
		wg      sync.WaitGroup
	)

	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var no string
			err := db.Tx(ctx, func(tx *sql.Tx) error {
				var err error
				no, err = numbering.NextWithRetry(ctx, tx, numbering.CodeInvoice, on, 4)
				return err
			})
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				errs = append(errs, err)
				return
			}
			results = append(results, no)
		}()
	}
	wg.Wait()

	for _, err := range errs {
		t.Errorf("同時採番でエラーが発生しました: %v", err)
	}
	if len(results) != workers {
		t.Fatalf("採番できた件数が想定と異なります: got=%d want=%d", len(results), workers)
	}

	seen := map[string]bool{}
	for _, no := range results {
		if seen[no] {
			t.Errorf("番号が重複しました: %q", no)
		}
		seen[no] = true
	}
	if len(seen) != workers {
		t.Errorf("一意な番号の数が想定と異なります: got=%d want=%d", len(seen), workers)
	}
}

// 採番に失敗して巻き戻したら、番号を消費しないこと。
func TestNextRollsBackWithTransaction(t *testing.T) {
	ctx := context.Background()
	db := testfixture.NewDB(t)
	testfixture.Company(t, db, "テスト株式会社")

	on := date(t, "2026-09-10")

	// わざと失敗させる
	err := db.Tx(ctx, func(tx *sql.Tx) error {
		if _, err := numbering.Next(ctx, tx, numbering.CodeOrder, on, 4); err != nil {
			return err
		}
		return sql.ErrConnDone // 業務データの登録に失敗したことにする
	})
	if err == nil {
		t.Fatal("トランザクションが失敗しませんでした")
	}

	// 次の採番が 1 番から始まること（番号が飛んでいない）
	var no string
	if err := db.Tx(ctx, func(tx *sql.Tx) error {
		var e error
		no, e = numbering.Next(ctx, tx, numbering.CodeOrder, on, 4)
		return e
	}); err != nil {
		t.Fatal(err)
	}
	if no != "O-2026-0001" {
		t.Errorf("巻き戻し後の番号が想定と異なります: got=%q want=O-2026-0001", no)
	}
}

// 事前表示は番号を消費しないこと。
func TestPreviewDoesNotConsume(t *testing.T) {
	ctx := context.Background()
	db := testfixture.NewDB(t)
	testfixture.Company(t, db, "テスト株式会社")

	on := date(t, "2026-09-10")

	first, err := numbering.Preview(ctx, db.Read(), numbering.CodeQuote, on, 4)
	if err != nil {
		t.Fatal(err)
	}
	second, err := numbering.Preview(ctx, db.Read(), numbering.CodeQuote, on, 4)
	if err != nil {
		t.Fatal(err)
	}
	if first != second {
		t.Errorf("事前表示で番号が消費されました: %q → %q", first, second)
	}

	var actual string
	if err := db.Tx(ctx, func(tx *sql.Tx) error {
		var e error
		actual, e = numbering.Next(ctx, tx, numbering.CodeQuote, on, 4)
		return e
	}); err != nil {
		t.Fatal(err)
	}
	if actual != first {
		t.Errorf("事前表示と実際の番号が違います: 予告=%q 実際=%q", first, actual)
	}
}

func TestUnknownCode(t *testing.T) {
	ctx := context.Background()
	db := testfixture.NewDB(t)

	err := db.Tx(ctx, func(tx *sql.Tx) error {
		_, e := numbering.Next(ctx, tx, "no-such-rule", timeutil.Now(), 4)
		return e
	})
	if err == nil {
		t.Fatal("未登録の採番規則でエラーになりませんでした")
	}
}

func TestFiscalYearStartMonthDefault(t *testing.T) {
	ctx := context.Background()
	db := testfixture.NewDB(t)

	// 会社情報が未登録でも既定値で動くこと
	m, err := numbering.FiscalYearStartMonth(ctx, db.Read())
	if err != nil {
		t.Fatal(err)
	}
	if m != 4 {
		t.Errorf("既定の年度開始月が想定と異なります: %d", m)
	}
}
