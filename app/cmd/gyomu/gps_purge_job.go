package main

import (
	"context"
	"log/slog"
	"time"

	"gyomu/app/internal/attendance"
	"gyomu/app/internal/modules"
	"gyomu/app/internal/store"
	"gyomu/app/internal/timeutil"
)

// startGPSPurge は、GPS 打刻の位置を、会社が決めた日数を過ぎたら消す片付けを、
// 起動の少し後と 6 時間ごとに行う。
//
// 消すのは位置（緯度・経度・精度・端末が位置を取った時刻）だけで、打刻の記録そのものは残す。
// 何度動いても結果は同じ。勤怠を使っていない会社では何もしない。
// 失敗しても業務は止めない（ログに残し、次の回にやり直す）。
func startGPSPurge(ctx context.Context, db *store.DB) func() {
	ctx, cancel := context.WithCancel(ctx)
	go func() {
		timer := time.NewTimer(3 * time.Minute)
		defer timer.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-timer.C:
			}
			if on, err := modules.IsEnabled(ctx, db.Read(), modules.Attendance); err == nil && on {
				if n, err := attendance.PurgeLocations(ctx, db, timeutil.Now()); err != nil {
					slog.Warn("打刻の位置の片付けに失敗しました（次の回にやり直します）", "error", err)
				} else if n > 0 {
					slog.Info("保存する日数を過ぎた打刻の位置を消しました", "count", n)
				}
			}
			timer.Reset(6 * time.Hour)
		}
	}()
	return cancel
}
