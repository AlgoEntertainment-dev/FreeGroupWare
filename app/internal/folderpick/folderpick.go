// Package folderpick は、親機の画面に Windows の「フォルダーの選択」の窓を出す。
//
// ブラウザは、親機のフォルダを選ぶ窓を出せない（ブラウザが見せるのは、ブラウザを動かしている PC のフォルダで、場所も教えない）。
// そのため、親機のアプリ（gyomu.exe。ログインしている人として、その人のデスクトップで動く）が、Windows の
// IFileOpenDialog（FOS_PICKFOLDERS）を自分で出し、選ばれたフォルダの場所だけを返す。
//
//   - 窓は 1 つずつ（出している間に、もう 1 つは出さない。ErrBusy）
//   - 窓は、COM の STA（1 つの OS のスレッドに固定した goroutine）で出す。題・はじめに開くフォルダ・決めるボタンの名前を決められる
//   - 要求の期限が来た・画面が閉じられた（ctx が終わった）ら、窓を閉じる（WM_CLOSE）
//   - サービス（セッション 0）・画面の無い場所で動いているときは出さない（ErrUnavailable）。そのときは、画面の「詳しい設定」で場所を入れてもらう
//
// 呼べる人・呼べる場所（親機の画面から・管理者・直前の再認証）は、呼ぶ側（internal/server）が確かめる。この package は確かめない。
// 試験では Picker を差し替える（本物の窓は、人がデスクトップで確かめる。picker_manual_test.go）。
package folderpick

import (
	"context"
	"errors"
)

// Options は、窓の出し方。
type Options struct {
	// Title は窓の題（例: 「バックアップの保存先のフォルダを選んでください」）
	Title string
	// StartDir は、はじめに開くフォルダ（無い・空なら Windows の既定）
	StartDir string
	// OKLabel は、決めるボタンの名前（空なら Windows の既定の「フォルダーの選択」）
	OKLabel string
}

// Result は、選ばれた結果。
type Result struct {
	// Path は選ばれたフォルダ（ドライブ名から始まる場所か、\\サーバー\共有 の形）。Canceled のときは空
	Path string `json:"path"`
	// Canceled は、選ばずに閉じた（「キャンセル」・窓を閉じた・期限が来た）こと
	Canceled bool `json:"canceled"`
}

// Picker は、フォルダを選ぶ窓を出して、選ばれたフォルダを返す口（試験では差し替える）。
type Picker func(ctx context.Context, o Options) (Result, error)

var (
	// ErrUnavailable は、この起動のしかた（サービス・画面の無い場所）では窓を出せないこと。
	ErrUnavailable = errors.New("この起動のしかたでは、フォルダを選ぶ窓を出せません")
	// ErrBusy は、すでに窓を出していること（窓を閉じてから、もう一度押してもらう）。
	ErrBusy = errors.New("フォルダを選ぶ窓を、すでに出しています")
)

// Native は、この PC の Windows の窓を出す Picker を返す。
func Native() Picker { return nativePick }

// Available は、この起動で窓を出せるか（ログインしている人のデスクトップで動いているか）と、出せないときの理由を返す。
func Available() (bool, string) { return available() }
