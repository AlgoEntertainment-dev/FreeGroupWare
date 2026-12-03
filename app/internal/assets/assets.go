// Package assets は実行ファイルへ埋め込む資産（日本語フォントなど）を提供する。
//
// フォントを埋め込むことで、実行時のダウンロードが不要になる。
// インターネットに繋がらない状態でも帳票を出せることは、
// 「通信障害で業務を止めない」という方針と整合する。
package assets

import (
	_ "embed"
	"errors"
)

// japaneseFont は IPAex ゴシック（IPAexGothic Ver.004.01）。
//
// 取得元 : https://moji.or.jp/ipafont/ （文字情報技術促進協議会）
// 許諾   : IPA フォントライセンス v1.0
//
// 同ライセンスは、フォントを含むソフトウェアの再配布を許諾している。
// ただし次を守ること。
//   - ライセンス全文を同梱する（IPA_Font_License_Agreement_v1.0.txt）
//   - フォントファイルを改変しない
//   - フォント名を変更しない（改変すると「派生プログラム」の条件が生じる）
//
//go:embed fonts/ipaexg.ttf
var japaneseFont []byte

// フォントの使用許諾の文。プログラムの中では読まないが、フォントと一緒に gyomu.exe に入れておく（IPA フォントの許諾の条件）。
//
//go:embed fonts/IPA_Font_License_Agreement_v1.0.txt
var fontLicense string

// ErrFontMissing はフォントが埋め込まれていないことを表す。
var ErrFontMissing = errors.New("日本語フォントが埋め込まれていません")

// JapaneseFont は日本語フォントのバイト列を返す。
func JapaneseFont() ([]byte, error) {
	if len(japaneseFont) == 0 {
		return nil, ErrFontMissing
	}
	return japaneseFont, nil
}
