package main

import (
	"context"
	"log/slog"
	"time"

	"gyomu/app/internal/config"
	"gyomu/app/internal/outbound"
	"gyomu/app/internal/store"
)

// startOutboundNotices は、社外通知の中継を、起動の少し後と 5 分ごとに行う。
//
//   - 会社管理者が社外通知を有効にしていて、送り方を設定していて、止めていないときだけ送る
//     （どれか 1 つでも欠けていれば、1 通も送らない）
//   - 送るのは、アプリの中のお知らせが届いた人のうち、宛先を確かめ済みの人だけ。
//     同じお知らせ・同じ人には二度送らない
//
// 失敗しても業務は止めない（ログに残し、次の回にやり直す）。宛先・お知らせの中身はログに出さない。
func startOutboundNotices(ctx context.Context, db *store.DB, cfg config.Config) func() {
	ctx, cancel := context.WithCancel(ctx)
	svc := outbound.NewService(db, nil)
	go func() {
		timer := time.NewTimer(3 * time.Minute)
		defer timer.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-timer.C:
			}
			res, err := svc.RelayNotices(ctx, cfg.Brand.DisplayName, 200)
			switch {
			case err != nil:
				slog.Warn("社外通知を送れませんでした（次の回にやり直します）", "error", err)
			case res.Sent+res.Failed+res.Skipped > 0:
				slog.Info("社外通知を送りました", "sent", res.Sent, "failed", res.Failed, "skipped", res.Skipped)
			}
			timer.Reset(5 * time.Minute)
		}
	}()
	return cancel
}
