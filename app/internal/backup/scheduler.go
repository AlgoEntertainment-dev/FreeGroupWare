package backup

import (
	"context"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"gyomu/app/internal/timeutil"
)

// SchedulerOptions は自動バックアップの設定。
//
// 暗号化は「保存・バックアップ設定」の決め（無ければ設定ファイルの backup.encrypt）に従う（手動と同じ形式）。
// 暗号化すると決めているのにパスフレーズが使えなければ、作らずに失敗として知らせる（平文の写しを外へ書かないため）。
type SchedulerOptions struct {
	Enabled bool
	// DailyAt は "HH:MM"（会社のタイムゾーン）。
	DailyAt string
	// Location は時刻の解釈に使うタイムゾーン。nil なら JST。
	Location *time.Location
	// OnResult は 1 回の実行結果を受け取る。通知や監査ログの記録に使う。
	// backup package が notify へ依存しないようにするための受け口。
	OnResult func(archive *Archive, err error)
}

// ParseDailyAt は "HH:MM" を時と分へ分解する。
func ParseDailyAt(s string) (hour, minute int, err error) {
	parts := strings.Split(strings.TrimSpace(s), ":")
	if len(parts) != 2 {
		return 0, 0, fmt.Errorf("時刻の書式が正しくありません: %q（例: 22:00）", s)
	}
	hour, err = strconv.Atoi(strings.TrimSpace(parts[0]))
	if err != nil || hour < 0 || hour > 23 {
		return 0, 0, fmt.Errorf("時が正しくありません: %q（0〜23 で指定してください）", s)
	}
	minute, err = strconv.Atoi(strings.TrimSpace(parts[1]))
	if err != nil || minute < 0 || minute > 59 {
		return 0, 0, fmt.Errorf("分が正しくありません: %q（0〜59 で指定してください）", s)
	}
	return hour, minute, nil
}

// NextRunAt は、自動のバックアップの次の予定の時刻を返す（状態の表示に使う。時刻の書き方が正しくなければ、予約と同じく 22:00 とみなす）。
func NextRunAt(now time.Time, dailyAt string, loc *time.Location) time.Time {
	if loc == nil {
		loc = timeutil.JST
	}
	hour, minute, err := ParseDailyAt(dailyAt)
	if err != nil {
		hour, minute = 22, 0
	}
	return nextRun(now, hour, minute, loc)
}

// nextRun は現在時刻から見た次回の実行時刻を返す。
//
// 指定時刻を過ぎていれば翌日にする。ちょうど同時刻の場合も翌日にして、
// 起動直後に意図せず実行されるのを防ぐ。
func nextRun(now time.Time, hour, minute int, loc *time.Location) time.Time {
	local := now.In(loc)
	candidate := time.Date(local.Year(), local.Month(), local.Day(), hour, minute, 0, 0, loc)
	if !candidate.After(local) {
		candidate = candidate.AddDate(0, 0, 1)
	}
	return candidate
}

// StartDailyScheduler は毎日決まった時刻にバックアップを実行する。
//
// 戻り値を呼ぶと停止する。
func (m *Manager) StartDailyScheduler(ctx context.Context, opt SchedulerOptions) func() {
	ctx, cancel := context.WithCancel(ctx)

	if !opt.Enabled {
		slog.Info("自動バックアップは無効です")
		return cancel
	}

	loc := opt.Location
	if loc == nil {
		loc = timeutil.JST
	}

	hour, minute, err := ParseDailyAt(opt.DailyAt)
	if err != nil {
		// 設定ミスで黙って止まらないよう、警告して既定値で動かす
		slog.Warn("自動バックアップの時刻設定が正しくありません。22:00 で動作します",
			"value", opt.DailyAt, "error", err)
		hour, minute = 22, 0
	}

	slog.Info("自動バックアップを予約しました",
		"time", fmt.Sprintf("%02d:%02d", hour, minute),
		"encrypted", m.ProtectionStatus().Encrypt)

	go func() {
		for {
			// 業務の時計で次の予定を決める（開発・検証の起動では、ずらした時計の時刻に動く）
			now := timeutil.Now()
			next := nextRun(now, hour, minute, loc)
			wait := next.Sub(now)

			timer := time.NewTimer(wait)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}

			m.runScheduled(ctx, opt)
		}
	}()

	return cancel
}

// runScheduled は 1 回分の自動バックアップを実行する。
func (m *Manager) runScheduled(ctx context.Context, opt SchedulerOptions) {
	m.runAuto(ctx, opt, "自動")
}

// runAuto は、自動のバックアップを 1 回作る（予約の時刻・保存先がつながり直したときのやり直し。note は一覧に出す説明）。
func (m *Manager) runAuto(ctx context.Context, opt SchedulerOptions, note string) {
	// バックアップ中に panic しても、以降の予約が止まらないようにする
	defer func() {
		if rec := recover(); rec != nil {
			slog.Error("自動バックアップで想定外のエラーが発生しました", "panic", rec)
			if opt.OnResult != nil {
				opt.OnResult(nil, fmt.Errorf("想定外のエラー: %v", rec))
			}
		}
	}()

	start := time.Now()
	archive, err := m.Create(ctx, CreateOptions{Note: note, Auto: true})

	if err != nil {
		slog.Error("自動バックアップに失敗しました", "error", err)
	} else {
		slog.Info("自動バックアップを作成しました",
			"name", archive.Name,
			"bytes", archive.SizeBytes,
			"ms", time.Since(start).Milliseconds())
		// 作った直後に試しの復元をする（試していないバックアップを「復元できます」と出さないため）
		if m.TestAfterAuto {
			tr, terr := m.TestRestore(ctx, archive.Name, "")
			m.noteRunTest(ctx, tr, terr)
			switch {
			case terr != nil:
				slog.Warn("自動バックアップの試しの復元をできませんでした", "name", archive.Name, "error", terr)
				archive.TestRestore = &TestRestoreSummary{At: timeutil.NowString(), OK: false, Message: "試しの復元をできませんでした: " + terr.Error()}
			default:
				archive.TestRestore = &TestRestoreSummary{At: tr.At, OK: tr.OK, Message: tr.Message}
				archive.Restorable = tr.OK
			}
		}
	}

	if opt.OnResult != nil {
		opt.OnResult(archive, err)
	}
}
