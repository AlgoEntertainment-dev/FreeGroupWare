// Package documents は「資料・リンク」の共有資料（フォルダ・資料の種類・対象部署・タグ・版）を担う。
//
// 安全上の要点
//   - 登録できるのは PDF・Excel（.xlsx）・Word（.docx）・PowerPoint（.pptx）・CSV・一般的な画像だけ。ファイルは、受け取りの
//     共通の口（filescan）を通す: 隔離の場所に置いて、名前・拡張子・中身（先頭の印・Office の中の構成・
//     マクロ・暗号化・PDF の中の仕掛け）を確かめ、ウイルスの検査器で検査して、安全と分かったものだけを正式な場所へ移す。
//     実行ファイル・スクリプト・HTML・SVG・マクロ付きのファイル・マクロを入れられる古い Office の形式は、初期状態では登録できない
//   - 保存名はランダムに作り、利用者が付けたファイル名はパスに使わない。一度置いたファイルは変えない・消さない
//     （「上書き」は新しい版として追記する。版の行は DB の仕掛けで変更・削除できない）
//   - 見られる資料は、フォルダ（部署のフォルダ）と資料の対象部署と、閲覧の範囲で決める（SQL の条件に入れる）
package documents

import (
	"io"

	"gyomu/app/internal/filescan"
)

// Format は、中身を確かめた実際のファイルの形式（受け取りの共通の口 filescan の形式）。
type Format = filescan.Format

// Formats は、共有資料に登録できる形式（初期の状態）。
var Formats = filescan.FormatsByKey("pdf", "xlsx", "docx", "pptx", "csv", "png", "jpeg", "gif", "webp")

// AllowedText は、登録できる形式の説明（画面とエラーの文に使う）。
const AllowedText = "PDF・Excel（.xlsx）・Word（.docx）・PowerPoint（.pptx）・CSV・画像（PNG・JPEG・GIF・WebP）"

// policy は、共有資料の形式の決まり。
var policy = filescan.PolicyOf(Formats).WithText(AllowedText)

// Policy は、共有資料の形式の決まりを返す。
func Policy() filescan.Policy { return policy }

// FormatByKey は形式の定義を返す。
func FormatByKey(key string) (Format, bool) {
	for _, f := range Formats {
		if f.Key == key {
			return f, true
		}
	}
	return Format{}, false
}

// 形式のエラー（受け取りの共通の口と同じ値。errors.Is でどちらでも見分けられる）。
var (
	ErrFormatNotAllowed = filescan.ErrFormatNotAllowed
	ErrFormatMismatch   = filescan.ErrFormatMismatch
	ErrMacro            = filescan.ErrMacro
	ErrDangerous        = filescan.ErrDangerous
)

// Detect は、拡張子と中身（先頭の印・Office の中の構成・文字のファイルか・マクロ・暗号化・PDF の中の仕掛け）から形式を確かめる。
// 拡張子と中身が合わない・禁止の形式なら、理由つきのエラーを返す（ウイルスの検査はしない。受け取りは Files.Put を使う）。
func Detect(name string, ra io.ReaderAt, size int64) (Format, error) {
	return filescan.Inspect(name, ra, size, policy)
}
