//go:build windows

package folderpick

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// 本物の窓（Windows の「フォルダーの選択」）を出す確かめ。人のデスクトップに窓が出るため、ふだんは飛ばす。
//
//	GYOMU_FOLDER_PICKER_SELFTEST=1 go test ./internal/folderpick -run TestNativePickerSelfTest -v
//	  窓を出し、1.5 秒たったら、試験が「決める」（IDOK）を押す。はじめに開いたフォルダが返ることを確かめる
//	  （COM の作り方・設定・題・ボタンの名前・はじめのフォルダ・結果の読み方）。続けて、期限が来たら窓を閉じることも確かめる
//	GYOMU_FOLDER_PICKER_MANUAL=1 go test ./internal/folderpick -run TestNativePickerByHand -v -timeout 10m
//	  窓を出して、人が選ぶ（2 分で閉じる）。選んだフォルダを表示する
func TestNativePickerSelfTest(t *testing.T) {
	if os.Getenv("GYOMU_FOLDER_PICKER_SELFTEST") != "1" {
		t.Skip("人のデスクトップに窓を出すため、GYOMU_FOLDER_PICKER_SELFTEST=1 のときだけ動かす")
	}
	if ok, why := Available(); !ok {
		t.Skip(why)
	}
	start := t.TempDir()
	onDialogThread = func(threadID uint32) {
		go func() {
			time.Sleep(1500 * time.Millisecond)
			closeThreadDialogs(threadID, wmCommand, idOK)
		}()
	}
	t.Cleanup(func() { onDialogThread = nil })
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	res, err := Native()(ctx, Options{Title: "試験: 自動で閉じます（何も押さないでください）", StartDir: start, OKLabel: "このフォルダにする"})
	if err != nil {
		t.Fatalf("窓: %v", err)
	}
	if res.Canceled || !strings.EqualFold(filepath.Clean(res.Path), filepath.Clean(start)) {
		t.Fatalf("選ばれたフォルダ: %+v（%s のはず）", res, start)
	}
	t.Logf("選ばれたフォルダ: %s", res.Path)

	// 期限が来たら、窓を閉じて「キャンセル」として返す（窓を残さない）
	onDialogThread = nil
	short, cancel2 := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	defer cancel2()
	res, err = Native()(short, Options{Title: "試験: 期限で閉じます（何も押さないでください）", StartDir: start})
	if !res.Canceled || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("期限が来たとき: %+v %v", res, err)
	}
	// 閉じ終わったら、次の窓を出せる（1 つずつの印が外れている）
	deadline := time.Now().Add(10 * time.Second)
	for !busy.TryLock() {
		if time.Now().After(deadline) {
			t.Fatal("窓を閉じたあとも、次の窓を出せません")
		}
		time.Sleep(100 * time.Millisecond)
	}
	busy.Unlock()
}

func TestNativePickerByHand(t *testing.T) {
	if os.Getenv("GYOMU_FOLDER_PICKER_MANUAL") != "1" {
		t.Skip("人が窓を操作するため、GYOMU_FOLDER_PICKER_MANUAL=1 のときだけ動かす")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	res, err := Native()(ctx, Options{Title: "試験: バックアップの保存先のフォルダを選んでください", OKLabel: "このフォルダにする"})
	t.Logf("結果: %+v 誤り: %v", res, err)
}
