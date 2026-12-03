// Package cashflow は、売掛の入金予定と買掛の支払予定をまとめて見せる（2026-09-25 の持ち主の指示 §4-⑤）。
//
// **新しい記録は作らない。**すでにある請求書・入金・買掛・支払を読んで並べるだけ。
// だから、元の伝票を取り消せば、この画面からもすぐ消える。
//
// **銀行とはつながっていない。**
//
//	ここに出る残高は「記録した入出金から計算した**見込みの残高**」であって、
//	実際の銀行の残高ではない。開始残高は人が入れる。
//	**「実際の銀行残高」とは絶対に書かない。**
//
// 何を正とするか
//
//	入金予定 … 発行済みの請求書の「入金予定日」と残り（請求が正）
//	出金予定 … 買掛の「支払期日」と残り（仕入が正）
//	入金実績 … 入金の記録（payment）
//	出金実績 … 支払の記録（supplier_payment。**振込はしない。記録だけ**）
//
// 見込み（まだ確定していないもの）
//
//	受注・発注は「まだ債権・債務になっていない」ので、**既定では入れない**。
//	入れるときは、確定したものと**別の行**で出す（混ぜない）。
package cashflow

import (
	"context"
	"fmt"
	"strings"
	"time"

	"gyomu/app/internal/store"
	"gyomu/app/internal/timeutil"
)

// Unit は集計の単位。
const (
	UnitDay   = "day"
	UnitMonth = "month"
)

// Row は 1 つの期間（日・月）の入出金。
type Row struct {
	Period      string `json:"period"`
	PeriodLabel string `json:"period_label"`
	// 確定した債権・債務の予定
	InPlanned  int64 `json:"in_planned"`
	OutPlanned int64 `json:"out_planned"`
	// 実際に動いた記録
	InActual  int64 `json:"in_actual"`
	OutActual int64 `json:"out_actual"`
	// まだ確定していないもの（受注・発注）。**確定分とは混ぜない**
	InForecast  int64 `json:"in_forecast"`
	OutForecast int64 `json:"out_forecast"`
	// Balance は、開始残高にこの期間までの差引を足した**見込みの残高**（銀行の残高ではない）
	Balance int64 `json:"balance"`
}

// Overdue は期日を過ぎたもの。
type Overdue struct {
	InCount   int   `json:"in_count"`
	InAmount  int64 `json:"in_amount"`
	OutCount  int   `json:"out_count"`
	OutAmount int64 `json:"out_amount"`
}

// Report は資金繰りの表。
type Report struct {
	Unit string `json:"unit"`
	From string `json:"from"`
	To   string `json:"to"`
	// Opening は人が入れた開始残高（0 なら差引だけを見る）
	Opening int64   `json:"opening"`
	Rows    []Row   `json:"rows"`
	Overdue Overdue `json:"overdue"`
	// CanSeeIn / CanSeeOut は、見る人が売る側・買う側を見られるか
	// （見られない側は 0 のままで、画面にも出さない）
	CanSeeIn  bool `json:"can_see_in"`
	CanSeeOut bool `json:"can_see_out"`
	// Forecast は、まだ確定していない受注・発注を入れているか
	Forecast bool `json:"forecast"`
	// BalanceNote は、残高の意味の説明（画面にそのまま出す）
	BalanceNote string `json:"balance_note"`
}

// Input は表を作る条件。
type Input struct {
	From string
	To   string
	Unit string
	// Opening は開始残高（人が入れる。**銀行から取ってこない**）
	Opening int64
	// Forecast が true なら、まだ確定していない受注・発注も（別の行で）入れる
	Forecast bool
	// CanSeeIn / CanSeeOut は、見る人の権限（見られない側は数えない）
	CanSeeIn  bool
	CanSeeOut bool
}

// Service は資金繰りの表を作る。
type Service struct {
	db  *store.DB
	now func() time.Time
}

// NewService を作る。
func NewService(db *store.DB) *Service { return &Service{db: db, now: timeutil.Now} }

// SetClock は試験で時計を差し替える。
func (s *Service) SetClock(fn func() time.Time) { s.now = fn }

// balanceNote は、残高の意味の説明。**銀行の残高ではないことを必ず書く。**
const balanceNote = "この残高は、記録した入出金から計算した見込みです。銀行の残高ではありません。" +
	"未記録の入出金・手数料・税金などは入っていません。"

// Build は資金繰りの表を作る。
func (s *Service) Build(ctx context.Context, in Input) (Report, error) {
	rep := Report{
		Unit: in.Unit, From: in.From, To: in.To, Opening: in.Opening,
		CanSeeIn: in.CanSeeIn, CanSeeOut: in.CanSeeOut, Forecast: in.Forecast,
		BalanceNote: balanceNote, Rows: []Row{},
	}
	if rep.Unit != UnitDay {
		rep.Unit = UnitMonth
	}
	today := timeutil.DateIn(s.now(), timeutil.JST)

	// 期間ごとの入れもの（同じ期間の値を足しこむ）
	acc := map[string]*Row{}
	get := func(period string) *Row {
		if r, ok := acc[period]; ok {
			return r
		}
		r := &Row{Period: period, PeriodLabel: label(period, rep.Unit)}
		acc[period] = r
		return r
	}

	// 期間の切り方（日なら YYYY-MM-DD、月なら YYYY-MM）
	cut := "substr(%s, 1, 7)"
	if rep.Unit == UnitDay {
		cut = "%s"
	}

	if in.CanSeeIn {
		// 入金予定: 発行済みで、まだ残りのある請求書
		if err := s.collect(ctx, fmt.Sprintf(`
            SELECT `+cut+` AS period, SUM(i.total - i.paid_amount - i.credited_amount)
              FROM invoice i
             WHERE i.deleted_at IS NULL AND i.status = 'issued'
               AND i.total - i.paid_amount - i.credited_amount > 0
               AND i.payment_due_on IS NOT NULL AND i.payment_due_on BETWEEN ? AND ?
             GROUP BY period`, "i.payment_due_on"),
			in.From, in.To, func(p string, v int64) { get(p).InPlanned += v }); err != nil {
			return rep, err
		}
		// 入金実績。**取り消した入金は入れない**（cancelled_at。買掛の支払と同じ扱い）
		if err := s.collect(ctx, fmt.Sprintf(`
            SELECT `+cut+` AS period, SUM(p.amount)
              FROM payment p
             WHERE p.deleted_at IS NULL AND p.cancelled_at IS NULL AND p.paid_on BETWEEN ? AND ?
             GROUP BY period`, "p.paid_on"),
			in.From, in.To, func(p string, v int64) { get(p).InActual += v }); err != nil {
			return rep, err
		}
	}

	if in.CanSeeOut {
		// 支払予定: まだ残りのある買掛
		if err := s.collect(ctx, fmt.Sprintf(`
            SELECT `+cut+` AS period,
                   SUM(pa.amount - COALESCE((SELECT SUM(a.amount)
                         FROM supplier_payment_allocation a
                         JOIN supplier_payment sp ON sp.id = a.supplier_payment_id
                        WHERE a.payable_id = pa.id AND sp.status = 'confirmed'), 0))
              FROM payable pa
              JOIN purchase pu ON pu.id = pa.purchase_id
             WHERE pa.status IN ('open','partial') AND pu.status = 'confirmed'
               AND pa.due_on BETWEEN ? AND ?
             GROUP BY period`, "pa.due_on"),
			in.From, in.To, func(p string, v int64) { get(p).OutPlanned += v }); err != nil {
			return rep, err
		}
		// 支払実績（**記録だけ。振込はしていない**）
		if err := s.collect(ctx, fmt.Sprintf(`
            SELECT `+cut+` AS period, SUM(sp.amount)
              FROM supplier_payment sp
             WHERE sp.status = 'confirmed' AND sp.paid_on BETWEEN ? AND ?
             GROUP BY period`, "sp.paid_on"),
			in.From, in.To, func(p string, v int64) { get(p).OutActual += v }); err != nil {
			return rep, err
		}
	}

	// 見込み（まだ確定していない受注・発注）。**確定分とは別の欄に入れる**
	if in.Forecast {
		if in.CanSeeIn {
			if err := s.collect(ctx, fmt.Sprintf(`
                SELECT `+cut+` AS period, SUM(o.total)
                  FROM sales_order o
                 WHERE o.deleted_at IS NULL AND o.status IN ('open','delivering','delivered')
                   AND o.due_on IS NOT NULL AND o.due_on BETWEEN ? AND ?
                 GROUP BY period`, "o.due_on"),
				in.From, in.To, func(p string, v int64) { get(p).InForecast += v }); err != nil {
				return rep, err
			}
		}
		if in.CanSeeOut {
			if err := s.collect(ctx, fmt.Sprintf(`
                SELECT `+cut+` AS period, SUM(o.total)
                  FROM purchase_order o
                 WHERE o.deleted_at IS NULL AND o.status IN ('approved','issued')
                   AND o.due_on IS NOT NULL AND o.due_on BETWEEN ? AND ?
                 GROUP BY period`, "o.due_on"),
				in.From, in.To, func(p string, v int64) { get(p).OutForecast += v }); err != nil {
				return rep, err
			}
		}
	}

	// 期間を並べ、見込みの残高を積む
	rep.Rows = sortedRows(acc)
	bal := in.Opening
	for i := range rep.Rows {
		r := &rep.Rows[i]
		bal += r.InPlanned + r.InForecast - r.OutPlanned - r.OutForecast
		r.Balance = bal
	}

	// 期日を過ぎたもの（期間の外も含めて、いまの時点で過ぎているもの）
	if in.CanSeeIn {
		if err := s.db.Read().QueryRowContext(ctx, `
            SELECT COUNT(*), COALESCE(SUM(i.total - i.paid_amount - i.credited_amount), 0)
              FROM invoice i
             WHERE i.deleted_at IS NULL AND i.status = 'issued'
               AND i.total - i.paid_amount - i.credited_amount > 0
               AND i.payment_due_on IS NOT NULL AND i.payment_due_on < ?`, today).
			Scan(&rep.Overdue.InCount, &rep.Overdue.InAmount); err != nil {
			return rep, err
		}
	}
	if in.CanSeeOut {
		if err := s.db.Read().QueryRowContext(ctx, `
            SELECT COUNT(*), COALESCE(SUM(pa.amount - COALESCE((SELECT SUM(a.amount)
                         FROM supplier_payment_allocation a
                         JOIN supplier_payment sp ON sp.id = a.supplier_payment_id
                        WHERE a.payable_id = pa.id AND sp.status = 'confirmed'), 0)), 0)
              FROM payable pa JOIN purchase pu ON pu.id = pa.purchase_id
             WHERE pa.status IN ('open','partial') AND pu.status = 'confirmed'
               AND pa.due_on < ?`, today).
			Scan(&rep.Overdue.OutCount, &rep.Overdue.OutAmount); err != nil {
			return rep, err
		}
	}
	return rep, nil
}

// collect は 1 本の問い合わせの結果を、期間ごとに足しこむ。
func (s *Service) collect(ctx context.Context, q, from, to string, add func(string, int64)) error {
	rows, err := s.db.Read().QueryContext(ctx, q, from, to)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var period string
		var v int64
		if err := rows.Scan(&period, &v); err != nil {
			return err
		}
		add(period, v)
	}
	return rows.Err()
}

// sortedRows は期間の順に並べる。
func sortedRows(acc map[string]*Row) []Row {
	keys := make([]string, 0, len(acc))
	for k := range acc {
		keys = append(keys, k)
	}
	// 期間は YYYY-MM か YYYY-MM-DD なので、文字の順で日付の順になる
	for i := 1; i < len(keys); i++ {
		for j := i; j > 0 && keys[j] < keys[j-1]; j-- {
			keys[j], keys[j-1] = keys[j-1], keys[j]
		}
	}
	out := make([]Row, 0, len(keys))
	for _, k := range keys {
		out = append(out, *acc[k])
	}
	return out
}

// label は期間の見出し（2026-10 → 2026年10月、2026-10-31 → 10/31）。
func label(period, unit string) string {
	if unit == UnitDay && len(period) == 10 {
		return strings.TrimPrefix(period[5:7], "0") + "/" + strings.TrimPrefix(period[8:10], "0")
	}
	if len(period) >= 7 {
		return period[0:4] + "年" + strings.TrimPrefix(period[5:7], "0") + "月"
	}
	return period
}
