package main

// 会社のデータの全消去の実行。
//
// 画面で予約すると、手順の記録（erase-journal.json）を記録の置き場（%ProgramData%\Gyomu。業務データの場所の外）に書く。
// アプリには自分で起動し直す仕組みが無いため、利用者に起動し直してもらい、次の起動で、保存場所を確かめる前・DB を開く前に、
// 記録のとおり決まった名前のものだけを消す（erase.Execute）。消し終えたら保存場所の記録と目印を片付けるため、そのまま
// はじめての起動の画面（保存場所を決める）になり、そこで結果（消したもの・残したもの・バックアップの場所）を出す。
// 消し始める前に止めたとき（場所を確かめられない・DB をほかのプログラムが開いている など）は、何も消さずにいつもどおり起動し、
// 画面で理由を出す（取りやめられる）。

import (
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"gyomu/app/internal/config"
	"gyomu/app/internal/datalocation"
	"gyomu/app/internal/erase"
)

// runPendingErase は、全消去の予約があれば消す（保存場所を確かめる前・DB を開く前に呼ぶ）。
func runPendingErase(cfg config.Config, checkOnly bool) error {
	if !managedDataLocation(cfg) {
		return nil
	}
	return runPendingEraseWith(newLocationStore(), erase.DefaultEnv(), checkOnly)
}

func runPendingEraseWith(ls datalocation.Store, env erase.Env, checkOnly bool) error {
	j, err := erase.Pending(ls.ControlDir)
	if err != nil {
		return fmt.Errorf("会社のデータの全消去の手順の記録を読めません（何も消していません）: %w\n  取りやめるときは、%s を消してから起動してください",
			err, erase.JournalPath(ls.ControlDir))
	}
	if j == nil {
		return nil
	}
	if checkOnly {
		fmt.Printf("  会社のデータの全消去を予約しています（%s）。-check を付けずに起動すると消します。\n", j.Root)
		return nil
	}
	line := strings.Repeat("=", 60)
	fmt.Printf("\n%s\n  会社のデータを消しています（%s）。\n  終わるまで、この窓を閉じないでください…\n%s\n\n", line, j.Root, line)
	res, err := erase.Execute(erase.ExecOptions{Store: ls, Env: env})
	switch {
	case errors.Is(err, erase.ErrNotStarted):
		slog.Error("会社のデータの全消去を始められませんでした（何も消していません。いつもどおり起動します）", "error", err)
		fmt.Printf("  会社のデータの全消去を始められませんでした（何も消していません）。\n  %v\n"+
			"  画面の「会社のデータの全消去」で理由を確かめ、直してから起動し直すか、予約を取りやめてください。\n\n", err)
		return nil
	case err != nil:
		return fmt.Errorf("%w\n  （手順の記録: %s）", err, erase.JournalPath(ls.ControlDir))
	}
	if res.Incomplete {
		slog.Warn("会社のデータの全消去は、完了していません（消せなかったものがあります）", "root", res.Root, "erased", len(res.Erased),
			"not_erased", len(res.NotErased))
	} else {
		slog.Info("会社のデータを消しました", "root", res.Root, "erased", len(res.Erased), "not_erased", len(res.NotErased))
	}
	fmt.Printf("  %s\n", res.Message)
	for _, t := range res.NotErased {
		fmt.Printf("    消せなかったもの: %s（%s）\n", t.Rel, t.Reason)
	}
	for _, d := range res.BackupDirs {
		fmt.Printf("    バックアップの世代（消していません）: %s\n", d)
	}
	fmt.Println()
	return nil
}
