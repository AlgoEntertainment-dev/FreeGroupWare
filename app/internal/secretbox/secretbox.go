// Package secretbox は、親機に保存する秘密（連携の資格情報・
// 社外送信の合言葉・バックアップの合言葉など）の暗号化を受け持つ。
//
// Windows では DPAPI（CryptProtectData）の「この PC の範囲」で暗号化する。
// DB やバックアップが別の PC へ持ち出されても、そこでは戻せない（戻せないときは、有効化をやり直す）。
// 同じ PC の別の Windows の利用者でも戻せる範囲にしているのは、アプリを動かす利用者が
// 変わっても（サービスとして動かすなど）使い続けられるようにするため。
//
// 封じた値は**その PC でしか開けない**。
// このアプリは Windows 専用（Windows 以外では組み立てない）。
package secretbox

import "errors"

// ErrCannotOpen は、別の PC・別の台で作られた・鍵が無い・壊れているなどで、秘密を戻せないことを表す。
var ErrCannotOpen = errors.New("保存されている秘密を戻せません（別の PC で作られたか、壊れています）")

// entropy は暗号化に混ぜる固定の値。同じ仕組みを使うほかのアプリの秘密と取り違えないため。
var entropy = []byte("gyomu/cloud-credential/v1")

// purposeEntropy は、用途ごとに混ぜる値（SealFor・OpenFor。用途の違う秘密を取り違えないため。例: "backup-passphrase/v1"）。
func purposeEntropy(purpose string) []byte { return []byte("gyomu/" + purpose) }
