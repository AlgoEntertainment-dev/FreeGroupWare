package main

import (
	"context"
	"log/slog"
	"time"

	"gyomu/app/internal/attendance"
	"gyomu/app/internal/store"
)

// startOvertimeScanner は、36 協定の上限に近づいた・超えた人へのお知らせの見回りを、
// 起動の少し後と 1 時間ごとに行う（打刻・修正のたびにも確かめるが、協定の時間の変更・承認で反映した修正・
// 月の替わり目はここで拾う）。
//
// 同じ社員・同じ月・同じ段階は 1 回だけ知らせるため、何度動いてもお知らせは増えない。
// 見回りに失敗しても業務は止めない（ログに残し、次の回にやり直す）。
func startOvertimeScanner(ctx context.Context, db *store.DB) func() {
	ctx, cancel := context.WithCancel(ctx)
	// 見回り専用の窓口（修正申請の承認は使わない）
	svc := attendance.NewService(db, nil)
	go func() {
		timer := time.NewTimer(45 * time.Second)
		defer timer.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-timer.C:
			}
			if res, err := svc.ScanOvertime(ctx); err != nil {
				slog.Warn("36協定のお知らせの見回りに失敗しました（次の回にやり直します）", "error", err)
			} else if res.Notified > 0 {
				slog.Info("36協定のお知らせを送りました", "checked", res.Checked, "notified", res.Notified)
			}
			timer.Reset(time.Hour)
		}
	}()
	return cancel
}
