package main

// 定期請求の見回り（2026-09-25 の持ち主の指示）。
//
// **親機が止まっていたぶんも拾う。**起きたときに「まだ作っていない期間」を全部見て、
// 対象の期間を記録に出しながら作る。どれを作ったかは recurring_invoice_run に残る。
//
// **同じ期間ぶんを二重に作らない。**(定期, 期間) の一意で止まる（sales/recurring.go）。
//
// **送らない・引き落とさない。**作るのは下書きの請求書だけ。発行は、これまでどおり
// 人が承認の道を通す。

import (
	"context"
	"log/slog"
	"time"

	"gyomu/app/internal/sales"
	"gyomu/app/internal/timeutil"
)

// recurringInterval は見回りの間合い（起動の少しあとと、1 時間ごと）。
const recurringInterval = time.Hour

// startRecurringInvoices は、まだ作っていない定期請求を作る見回りを始める。
func startRecurringInvoices(ctx context.Context, svc *sales.Service) func() {
	ctx, cancel := context.WithCancel(ctx)
	go func() {
		// 起動の直後は避ける（移行の直後などに走らせない）
		timer := time.NewTimer(2 * time.Minute)
		defer timer.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-timer.C:
			}
			runRecurringOnce(ctx, svc)
			timer.Reset(recurringInterval)
		}
	}()
	return cancel
}

// runRecurringOnce は、いまの日までに作るべきものを 1 巡ぶん作る。
func runRecurringOnce(ctx context.Context, svc *sales.Service) {
	today := timeutil.DateIn(timeutil.Now(), timeutil.JST)
	due, err := svc.DueRecurring(ctx, today)
	if err != nil {
		slog.Warn("定期請求の予定を読めません（次の回にやり直します）", "error", err)
		return
	}
	if len(due) == 0 {
		return
	}
	// **どの期間ぶんを作るかを、先に記録へ出す**（止まっていたぶんが分かるように）
	slog.Info("定期請求の未作成ぶんを作ります", "件数", len(due),
		"いちばん古い期間", due[0].PeriodKey, "いちばん新しい期間", due[len(due)-1].PeriodKey)

	actor := sales.Actor{LoginID: "system", Guard: sales.FullGuard()}
	made, skipped := 0, 0
	for _, d := range due {
		if ctx.Err() != nil {
			return
		}
		_, created, err := svc.GenerateRecurring(ctx, d.RecurringID, d.PeriodKey, actor)
		switch {
		case err != nil:
			// **黙って飛ばさない。**次の回にやり直す
			slog.Warn("定期請求から請求書を作れません（次の回にやり直します）",
				"定期請求", d.RecurringID, "期間", d.PeriodKey, "error", err)
		case created:
			made++
		default:
			skipped++
		}
	}
	if made+skipped > 0 {
		slog.Info("定期請求の見回りが終わりました", "作った", made, "作らなかった", skipped)
	}
}
