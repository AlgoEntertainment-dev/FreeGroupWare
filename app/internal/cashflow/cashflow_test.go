package cashflow_test

// 資金繰りの試験（2026-09-25 の持ち主の指示 §4-⑤）。
//
// 見るところ
//   - 入る予定・出る予定と、実際に動いた記録を**分けて**出す
//   - **部分入金・部分支払**は、残りだけを予定として数える
//   - **取り消した**請求書・仕入・支払は、予定にも実績にも入れない
//   - 期日を過ぎたものが分かる
//   - 日別・月別のどちらでも出せる
//   - 残高は**見込み**であって、銀行の残高ではないと書いてある

import (
	"context"
	"database/sql"
	"strings"
	"testing"
	"time"

	"gyomu/app/internal/cashflow"
	"gyomu/app/internal/store"
	"gyomu/app/internal/testfixture"
	"gyomu/app/internal/timeutil"
)

type env struct {
	t   *testing.T
	ctx context.Context
	db  *store.DB
	svc *cashflow.Service
}

func newEnv(t *testing.T) *env {
	t.Helper()
	db := testfixture.NewDB(t)
	testfixture.Company(t, db, "試験株式会社")
	e := &env{t: t, ctx: context.Background(), db: db, svc: cashflow.NewService(db)}
	// 「きょう」を 2026-09-26 に固定する（期日超過の判定を動かさないため）
	now, err := time.ParseInLocation("2006-01-02 15:04", "2026-09-26 10:00", timeutil.JST)
	if err != nil {
		t.Fatal(err)
	}
	e.svc.SetClock(func() time.Time { return now })
	return e
}

// invoice は、発行済みの請求書を 1 件作る。
func (e *env) invoice(t *testing.T, no, dueOn string, total, paid, credited int64, status string) int64 {
	t.Helper()
	var id int64
	if err := e.db.Tx(e.ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(e.ctx, `
            INSERT INTO customer (code, name, created_at, updated_at)
            VALUES (?, ?, '2026-09-01T00:00:00Z', '2026-09-01T00:00:00Z')`, no, "得意先"+no)
		if err != nil {
			return err
		}
		cust, _ := res.LastInsertId()
		res, err = tx.ExecContext(e.ctx, `
            INSERT INTO invoice (invoice_no, customer_id, invoiced_on, payment_due_on, status,
                                 total, paid_amount, credited_amount, created_at, updated_at)
            VALUES (?, ?, '2026-09-01', ?, ?, ?, ?, ?, '2026-09-01T00:00:00Z', '2026-09-01T00:00:00Z')`,
			no, cust, dueOn, status, total, paid, credited)
		if err != nil {
			return err
		}
		id, _ = res.LastInsertId()
		return nil
	}); err != nil {
		t.Fatalf("請求書を作れません: %v", err)
	}
	return id
}

func (e *env) build(t *testing.T, unit, from, to string) cashflow.Report {
	t.Helper()
	rep, err := e.svc.Build(e.ctx, cashflow.Input{
		From: from, To: to, Unit: unit, CanSeeIn: true, CanSeeOut: true,
	})
	if err != nil {
		t.Fatalf("資金繰りを作れません: %v", err)
	}
	return rep
}

// 部分入金は残りだけを予定として数え、取り消した請求書は数えない。
func TestCashflowCountsRemainingAndSkipsCancelled(t *testing.T) {
	e := newEnv(t)
	e.invoice(t, "I-1", "2026-10-31", 100000, 0, 0, "issued")      // まるごと残り
	e.invoice(t, "I-2", "2026-10-31", 100000, 60000, 0, "issued")  // 一部入金
	e.invoice(t, "I-3", "2026-10-31", 100000, 0, 0, "cancelled")   // 取消
	e.invoice(t, "I-4", "2026-10-31", 100000, 0, 100000, "issued") // 全部返還（残り 0）

	rep := e.build(t, cashflow.UnitMonth, "2026-10-01", "2026-10-31")
	if len(rep.Rows) != 1 {
		t.Fatalf("期間の数 = %d（1 か月ぶんのはず）: %+v", len(rep.Rows), rep.Rows)
	}
	// 100,000 ＋ 残り 40,000 ＝ 140,000（取消と返還済みは入らない）
	if rep.Rows[0].InPlanned != 140000 {
		t.Fatalf("入る予定 = %d（140000 のはず。取消と返還済みは入れない）", rep.Rows[0].InPlanned)
	}
}

// 期日を過ぎたものが分かる。
func TestCashflowFindsOverdue(t *testing.T) {
	e := newEnv(t)
	e.invoice(t, "I-1", "2026-09-10", 50000, 0, 0, "issued") // きょう（9/26）より前
	e.invoice(t, "I-2", "2026-10-31", 80000, 0, 0, "issued")

	rep := e.build(t, cashflow.UnitMonth, "2026-09-01", "2026-10-31")
	if rep.Overdue.InCount != 1 || rep.Overdue.InAmount != 50000 {
		t.Fatalf("期日を過ぎた入金 = %d 件 / %d 円（1 件 / 50000 のはず）",
			rep.Overdue.InCount, rep.Overdue.InAmount)
	}
}

// 日別でも月別でも出せる。
func TestCashflowDayAndMonth(t *testing.T) {
	e := newEnv(t)
	e.invoice(t, "I-1", "2026-10-05", 10000, 0, 0, "issued")
	e.invoice(t, "I-2", "2026-10-20", 20000, 0, 0, "issued")

	month := e.build(t, cashflow.UnitMonth, "2026-10-01", "2026-10-31")
	if len(month.Rows) != 1 || month.Rows[0].InPlanned != 30000 {
		t.Fatalf("月別 = %+v（1 行 30000 のはず）", month.Rows)
	}
	day := e.build(t, cashflow.UnitDay, "2026-10-01", "2026-10-31")
	if len(day.Rows) != 2 {
		t.Fatalf("日別 = %d 行（2 行のはず）", len(day.Rows))
	}
	if day.Rows[0].Period != "2026-10-05" || day.Rows[1].Period != "2026-10-20" {
		t.Fatalf("日別の並び = %q / %q", day.Rows[0].Period, day.Rows[1].Period)
	}
}

// **残高は見込み。**銀行の残高だとは書かない。
func TestCashflowNeverClaimsBankBalance(t *testing.T) {
	e := newEnv(t)
	rep := e.build(t, cashflow.UnitMonth, "2026-10-01", "2026-10-31")
	if !strings.Contains(rep.BalanceNote, "銀行の残高ではありません") {
		t.Fatalf("残高の説明に「銀行の残高ではありません」がありません: %q", rep.BalanceNote)
	}
	if strings.Contains(rep.BalanceNote, "実際の銀行残高") {
		t.Fatalf("**銀行から取っていないのに「実際の銀行残高」と書いています**: %q", rep.BalanceNote)
	}
}

// 内訳は、どの請求でそうなったかを 1 件ずつ出す（部分入金も分かる）。
func TestCashflowDetailShowsEachInvoice(t *testing.T) {
	e := newEnv(t)
	e.invoice(t, "I-1", "2026-10-31", 100000, 60000, 0, "issued")
	e.invoice(t, "I-2", "2026-09-10", 50000, 0, 0, "issued") // 期日超過
	e.invoice(t, "I-3", "2026-10-31", 70000, 0, 0, "cancelled")

	d, err := e.svc.Details(e.ctx, cashflow.DetailInput{
		From: "2026-09-01", To: "2026-10-31", CanSeeIn: true, CanSeeOut: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Items) != 2 {
		t.Fatalf("内訳の件数 = %d（取消を除いて 2 件のはず）: %+v", len(d.Items), d.Items)
	}
	byNo := map[string]cashflow.Item{}
	for _, x := range d.Items {
		byNo[x.No] = x
	}
	if got := byNo["I-1"]; got.Amount != 100000 || got.Settled != 60000 || got.Remaining != 40000 {
		t.Fatalf("部分入金の行が合いません: 請求 %d / 入金 %d / 残り %d",
			got.Amount, got.Settled, got.Remaining)
	}
	if !byNo["I-2"].Overdue {
		t.Fatal("期日を過ぎた行に印が付いていません")
	}
	if byNo["I-1"].Overdue {
		t.Fatal("期日前の行に「期日超過」が付いています")
	}
}
