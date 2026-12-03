package main

import (
	"context"
	"log/slog"
	"time"

	"gyomu/app/internal/config"
	"gyomu/app/internal/mail"
	"gyomu/app/internal/modules"
	"gyomu/app/internal/storagequota"
	"gyomu/app/internal/store"
	"gyomu/app/internal/timeutil"
)

// startMailCleanup は、社内メールの毎日の片付けを、起動の少し後と 6 時間ごとに行う。
//   - ごみ箱の中で、会社の設定の日数を過ぎたものを、その人の箱で「完全に消した」にする
//   - 全員の箱の行が「完全に消した」で、最低の保持の日数を過ぎたメールの、本文と添付の実体を消す
//     （添付は、アプリと同じ置き場 files から消す。置いたファイルの記録と使用量も同じ取引で）
//
// 何度動いても結果は同じ。社内メールを使っていない（止めた）会社では何もしない（止めてもデータは消さない）。
// 失敗しても業務は止めない（ログに残し、次の回にやり直す）。
func startMailCleanup(ctx context.Context, db *store.DB, cfg config.Config, files *storagequota.Service) func() {
	ctx, cancel := context.WithCancel(ctx)
	svc := mail.NewService(db, mail.NewFiles(cfg.MailAttachmentDir(), files, nil, 0, nil))
	go func() {
		timer := time.NewTimer(2 * time.Minute)
		defer timer.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-timer.C:
			}
			if on, err := modules.IsEnabled(ctx, db.Read(), modules.Mail); err == nil && on {
				if res, err := svc.Cleanup(ctx, timeutil.Now()); err != nil {
					slog.Warn("社内メールの片付けに失敗しました（次の回にやり直します）", "error", err)
				} else if res.TrashPurged+res.Messages+res.Orphans > 0 {
					slog.Info("社内メールを片付けました", "trash_purged", res.TrashPurged, "messages", res.Messages,
						"attachments", res.Attachments, "file_errors", res.FileErrors, "orphans", res.Orphans)
				}
			}
			timer.Reset(6 * time.Hour)
		}
	}()
	return cancel
}
