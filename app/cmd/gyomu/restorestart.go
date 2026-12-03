package main

// 保留中の復元の適用と、復元したデータで起動できないときの戻し。
//
//  0. 前の起動が、適用・戻しの途中で止まっていたら、置く前のデータに戻す（やり直さない。保存場所を確かめる前に戻したときは dataplace.go）
//  1. 採番の控えを合わせる（置く前の DB と、バックアップの中の控えから。復元で番号を使い回さない）
//     あわせて、置く前の DB から、この PC に結び付くもの（親機の識別子・接続の秘密・保存先の決め・更新の記録）を読んでおく（internal/recovery）
//  2. 置く（いまのデータの名前を変えて残してから置き、整合性と件数を確かめる。通らなければ残したデータに戻して起動を続ける）
//  3. 業務データを開く（保存場所を移す予約・整合性・DB の移行）。復元したデータで開けなければ、復元の前のデータに戻して開き直す
//  4. 開けたら、手順の記録を片付ける（置く前のデータ〔.replaced-<日時>〕は、手作業で戻せるように残す）
//
// 戻すこともできないときだけ、起動を止める（誤りの文に、手作業の戻し方を書く）。

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"gyomu/app/internal/backup"
	"gyomu/app/internal/config"
	"gyomu/app/internal/numbering"
	"gyomu/app/internal/recovery"
	"gyomu/app/internal/store"
)

// applyRestoreAndOpen は、保留中の復元を適用してから業務データを開く。復元が無ければ、RestoreResult は nil。
// 復元を置く前の DB から読んだ、この PC に結び付くもの（新しい PC・読めなかったときは nil）も返す（開いたあとで recovery.Apply に渡す）。
// cfg は、最後に使う保存場所に向け直す（openBusinessData）。
func applyRestoreAndOpen(ctx context.Context, cfg *config.Config, place *dataPlace, checkOnly bool,
	watermark *numbering.Watermark) (*store.DB, *backup.RestoreResult, *recovery.PCState, error) {
	restoreDataDir := cfg.Storage.DataDir
	var prior *recovery.PCState
	if backup.HasPendingRestoreAt(restoreDataDir) {
		mergeWatermarkBeforeRestore(ctx, *cfg, watermark)
		// 同じ PC なら、戻したあとも、この PC のものを使う（業務のデータと一緒に前の時点へ戻さない）
		p, err := recovery.Capture(ctx, cfg.DatabasePath())
		if err != nil {
			slog.Warn("戻す前のデータベースから、この PC のものを読めませんでした（戻した接続の秘密をこの PC で開けるかで、同じ PC かを決めます）", "error", err)
		}
		prior = p
	}
	restored, err := backup.ApplyPendingRestoreDirs(restoreDataDir, cfg.DatabasePath(),
		backup.RestoreDirs{Attachments: cfg.AttachmentDir(), SharedDocuments: cfg.SharedDocumentDir(), MailAttachments: cfg.MailAttachmentDir()})
	if err != nil {
		return nil, nil, nil, fmt.Errorf("バックアップからの復元に失敗しました: %w", err)
	}
	if restored == nil && place != nil && place.recovered != nil {
		// 保存場所を確かめる前に、途中で止まっていた復元を戻した（dataplace.go）。その結果を知らせる
		restored = place.recovered
	}
	switch {
	case restored == nil:
	case restored.OK:
		slog.Info("バックアップから復元しました（整合性と件数を確かめました）", "archive", restored.Archive)
	default:
		slog.Error("バックアップからの復元を確かめると問題があったため、復元の前のデータに戻しました（業務は続けます）",
			"archive", restored.Archive, "problems", strings.Join(restored.Problems, " "))
	}
	if restored != nil && restored.StartFromBackup && !restored.OK && place != nil {
		// はじめての起動の「バックアップから始める」を置けなかった: 空の DB を作らずに止め、はじめての起動の画面に戻す
		return nil, restored, nil, startFromBackupFailed(place, restored)
	}

	db, err := openBusinessData(ctx, cfg, place, checkOnly)
	if err != nil && restored != nil && restored.OK && backup.HasAppliedRestore(restoreDataDir) {
		// 復元したデータで起動できない（DB の移行の失敗など）。復元の前のデータに戻して、もう一度開く
		slog.Error("復元したデータで起動できませんでした。復元の前のデータに戻します", "error", err)
		rb, rerr := backup.RollbackAppliedRestore(restoreDataDir, "復元したデータで起動できませんでした: "+err.Error())
		if rerr != nil {
			return nil, restored, nil, fmt.Errorf("%w\n\n%v", err, rerr)
		}
		restored = rb
		if rb.StartFromBackup && place != nil {
			// 新しい PC には、戻す前のデータが無い（開き直すと空の DB を作ってしまう）
			return nil, restored, nil, startFromBackupFailed(place, rb)
		}
		db, err = openBusinessData(ctx, cfg, place, checkOnly)
	}
	if err != nil {
		return nil, restored, nil, err
	}
	switch {
	case restored != nil && restored.OK:
		if err := backup.FinishAppliedRestore(restoreDataDir); err != nil {
			slog.Warn("復元の手順の記録を片付けられませんでした", "error", err)
		}
	case restored == nil:
		// 前の起動で、置いて確かめたあと、起動を確かめる前に止まっていた復元の記録があれば、片付けて結果を知らせる（戻しはしない）
		restored = backup.TakeAppliedRestore(restoreDataDir)
	}
	if restored != nil && restored.OK {
		// 戻したデータで、ふつうに起動できた（DB を開き、整合性・移行・機能の定義を確かめた）。復元の案内の手順の 8
		restored.StartConfirmed = true
		restored.Steps = append(restored.Steps, "戻したデータで、ふつうに起動できることを確かめました（データベースを開き、整合性と移行を確かめました）")
	}
	return db, restored, prior, nil
}

// startFromBackupFailed は、はじめての起動の「バックアップから始める」を置けなかった・起動できなかったとき、空の DB を作らずに起動を止め、
// 決めた保存場所の記録を消す（次の起動で、はじめての起動の画面に戻す。DB を作り終える前の置き場だけ。元の PC のデータには関わらない）。
func startFromBackupFailed(place *dataPlace, res *backup.RestoreResult) error {
	why := strings.Join(res.Problems, " ")
	if why == "" {
		why = res.Message
	}
	slog.Error("バックアップから始めることができませんでした。空のデータベースは作らずに起動を止めます", "archive", res.Archive, "problems", why)
	msg := "バックアップから始めることができませんでした（" + why + "）。空のデータベースは作らずに起動を止めました（元の PC のデータには影響しません）。"
	ours := []string{filepath.Base(numbering.DefaultWatermarkPath(place.loc.Root))}
	if err := place.store.ForgetUnused(place.loc.Root, ours...); err != nil {
		return fmt.Errorf("%s\n  保存場所の記録を消せませんでした（%v）。%s を消してから起動し直すと、はじめての起動の画面に戻ります", msg, err, place.store.PointerPath())
	}
	return fmt.Errorf("%s\n  アプリを起動し直すと、はじめての起動の画面に戻ります。別のバックアップ（外付けの媒体に保管したもの）を選び直すか、「新しく始める」を選んでください"+
		"（同じフォルダが使えないと出たときは、別の新しいフォルダを選んでください）", msg)
}

// mergeWatermarkBeforeRestore は、置く前に、採番の控えへ「発行済みの番号」を合わせる。
//   - 差し替える前の DB から拾う（控えファイルの記録と二重に守る。古い版のアプリで発行した番号も拾うため）
//   - バックアップの中の控えも合わせる（別の PC から戻すときは、この PC にまだ控えが無い）
func mergeWatermarkBeforeRestore(ctx context.Context, cfg config.Config, watermark *numbering.Watermark) {
	if _, err := os.Stat(cfg.DatabasePath()); err == nil {
		if issued, err := numbering.CaptureFromDatabase(ctx, cfg.DatabasePath()); err != nil {
			slog.Warn("復元前の採番状況を読み取れませんでした（控えファイルの記録で保護します）", "error", err)
		} else if _, err := watermark.Merge(issued); err != nil {
			slog.Warn("採番の控えを更新できませんでした", "error", err)
		}
	}
	name := filepath.Base(numbering.DefaultWatermarkPath(cfg.Storage.DataDir))
	if p := backup.PendingExtraPath(cfg.Storage.DataDir, name); p != "" {
		if bw, err := numbering.OpenWatermark(p); err != nil {
			slog.Warn("バックアップの中の採番の控えを読めませんでした", "error", err)
		} else if _, err := watermark.Merge(bw.Snapshot()); err != nil {
			slog.Warn("採番の控えを更新できませんでした", "error", err)
		}
	}
}
