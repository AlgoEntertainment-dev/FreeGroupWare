package main

import (
	"context"
	"log/slog"
	"time"

	"gyomu/app/internal/bizlink"
	"gyomu/app/internal/deadline"
	"gyomu/app/internal/store"
)

// startDeadlineScanner は期限通知の見回りを、起動の少し後と 1 時間ごとに行う。
//
// 同じものを同じ日に二度知らせないため、何度動いても通知は増えない。
// 見回りに失敗しても業務は止めない（ログに残し、次の回にやり直す）。
func startDeadlineScanner(ctx context.Context, db *store.DB) func() {
	ctx, cancel := context.WithCancel(ctx)
	svc := deadline.NewService(db)
	// 期限を予定にも出している会社では、見回りのあとに写しの予定を合わせ直す
	// （期日が動いたら予定も動かし、片付いたら予定を消す。処理済みの督促を残さないため）
	links := bizlink.NewService(db)
	go func() {
		timer := time.NewTimer(30 * time.Second)
		defer timer.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-timer.C:
			}
			if res, err := svc.Scan(ctx); err != nil {
				slog.Warn("期限通知の見回りに失敗しました（次の回にやり直します）", "error", err)
			} else if res.Created+res.Notified+res.Closed > 0 {
				slog.Info("期限通知を見回りました", "created", res.Created, "notified", res.Notified, "closed", res.Closed)
			}
			// 写しの予定を合わせ直す。**失敗しても期限通知は止めない**（次の回にやり直す）
			if moved, removed, err := links.Reconcile(ctx); err != nil {
				slog.Warn("期限から作った予定を合わせ直せません（次の回にやり直します）", "error", err)
			} else if moved+removed > 0 {
				slog.Info("期限から作った予定を合わせ直しました", "動かした", moved, "消した", removed)
			}
			timer.Reset(time.Hour)
		}
	}()
	return cancel
}
