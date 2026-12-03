package filescan

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

// 判定（検査の結果）。記録（file_scan.verdict）と管理の画面に使う。
const (
	// VerdictClean は、形式の確かめとウイルスの検査を通った（正式な保存の場所へ移せる）
	VerdictClean = "clean"
	// VerdictInfected は、ウイルス対策ソフトが見つけた（書き込みの時点で止められた・消されたときも含む）
	VerdictInfected = "infected"
	// VerdictRejected は、名前・形式・大きさの決まりで断った（ウイルスの検査の前）
	VerdictRejected = "rejected"
	// VerdictUnavailable は、検査器が無い・止まっている・除外の設定で検査にならない
	VerdictUnavailable = "unavailable"
	// VerdictTimeout は、検査が時間内に終わらなかった
	VerdictTimeout = "timeout"
	// VerdictError は、検査器がエラーを返した・結果を読めなかった
	VerdictError = "error"
)

// VerdictLabel は判定の日本語の名前。
func VerdictLabel(v string) string {
	switch v {
	case VerdictClean:
		return "安全"
	case VerdictInfected:
		return "ウイルスを検出"
	case VerdictRejected:
		return "形式で拒否"
	case VerdictUnavailable:
		return "検査器を使えない"
	case VerdictTimeout:
		return "時間切れ"
	case VerdictError:
		return "検査の失敗"
	}
	return v
}

// 受け取りのエラー（形式・名前・大きさ）。利用者が直せる理由なので、だれにでもそのまま見せてよい（内部の場所は入れない）。
var (
	ErrTooLarge         = errors.New("ファイルが大きすぎます")
	ErrEmpty            = errors.New("中身が空のファイルは登録できません")
	ErrBadName          = errors.New("ファイル名が正しくありません")
	ErrFormatNotAllowed = errors.New("この形式のファイルは登録できません")
	ErrFormatMismatch   = errors.New("ファイルの中身が、拡張子の形式と合いません")
	ErrMacro            = errors.New("マクロ付きのファイルは登録できません")
	ErrDangerous        = errors.New("実行ファイル・スクリプト・HTML は登録できません")
	ErrEncrypted        = errors.New("パスワード付き・暗号化されたファイルは、中を確かめられないため登録できません")
	ErrArchive          = errors.New("圧縮ファイルの中身を安全に確かめられないため、登録できません")
	ErrActiveContent    = errors.New("開くと動く仕掛けが入っているため、登録できません")
	ErrUninspectable    = errors.New("中身を確かめられない形のため、登録できません")
)

// 受け取りのエラー（通信・保存の場所）。ファイルについての判定ではないため、検査の記録には残さない。
var (
	ErrNoSpace     = errors.New("保存先の空き容量が足りないため、ファイルを保存できませんでした")
	ErrInterrupted = errors.New("ファイルを最後まで受け取れませんでした（通信が途中で切れた可能性があります）")
)

// ErrUnsafe は、ウイルスの検査で受け付けなかったときに、一般の利用者へ伝える言葉（見つかったのか・検査できなかったのかを区別しない）。
var ErrUnsafe = errors.New("安全を確かめられなかったため受け付けませんでした")

// UserRemedy は、ウイルスの検査で受け付けなかったときの、一般の利用者への案内。
const UserRemedy = "ファイルの出どころを確かめてください。心当たりが無いときや、繰り返し受け付けられないときは、管理者にお知らせください。"

// policyErrors は、名前・形式・大きさの決まりで断ったことを表すエラー（利用者が直せる理由）。
var policyErrors = []error{ErrTooLarge, ErrEmpty, ErrBadName, ErrFormatNotAllowed, ErrFormatMismatch, ErrMacro,
	ErrDangerous, ErrEncrypted, ErrArchive, ErrActiveContent, ErrUninspectable}

// IsRejection は、err が名前・形式・大きさの決まりで断ったことか（ウイルスの検査の結果・通信の失敗は含まない）。
func IsRejection(err error) bool {
	for _, e := range policyErrors {
		if errors.Is(err, e) {
			return true
		}
	}
	return false
}

// ScanError は、ウイルスの検査で受け付けなかったこと（見つかった・検査器を使えない・時間切れ・検査の失敗）。
//
// Error() は、一般の利用者に見せてよい言葉（ErrUnsafe）だけを返す。見つかった脅威の名前・検査器の名前・理由は、
// 管理者向けの AdminMessage で出す（受け取ったファイルを置いた場所などの内部の場所は、どちらにも入れない）。
type ScanError struct {
	Verdict string
	// Scanner は検査器の名前（例 Microsoft Defender）
	Scanner string
	// Threats は見つかった脅威の名前
	Threats []string
	// Detail は管理者向けの補足（検査器を使えない理由・エラーの番号など）
	Detail string
	// Timeout は時間切れのときの時間の上限
	Timeout time.Duration
	// Resources は、見つけた場所（フォルダを検査したときに、どのファイルかを知るため。応答・画面・記録には出さない）
	Resources []string
}

func (e *ScanError) Error() string { return ErrUnsafe.Error() }
func (e *ScanError) Unwrap() error { return ErrUnsafe }

// Reason は、記録（file_scan.reason）に残す管理者向けの短い理由。
func (e *ScanError) Reason() string {
	switch e.Verdict {
	case VerdictInfected:
		if len(e.Threats) > 0 {
			return joinText("見つかった脅威: "+strings.Join(e.Threats, "、"), e.Detail)
		}
		return joinText("ウイルス対策ソフトが見つけました", e.Detail)
	case VerdictTimeout:
		return fmt.Sprintf("検査が %d 秒で終わりませんでした", int(e.Timeout/time.Second))
	case VerdictUnavailable:
		return joinText("検査器を使えません", e.Detail)
	}
	return joinText("検査に失敗しました", e.Detail)
}

// AdminMessage は、管理者に見せる理由（見つかった脅威の名前・検査器の名前）。
func (e *ScanError) AdminMessage() string {
	scanner := e.Scanner
	if scanner == "" {
		scanner = "ウイルスの検査器"
	}
	switch e.Verdict {
	case VerdictInfected:
		if len(e.Threats) > 0 {
			return fmt.Sprintf("「%s」が脅威「%s」を見つけたため、受け付けませんでした（ファイルは消し、どこにも残していません）。%s",
				scanner, strings.Join(e.Threats, "」「"), e.Detail)
		}
		return fmt.Sprintf("「%s」が脅威を見つけたため、受け付けませんでした（ファイルは消し、どこにも残していません）。%s", scanner, e.Detail)
	case VerdictUnavailable:
		return fmt.Sprintf("ウイルスの検査器（%s）を使えないため、受け付けませんでした（検査を省いて受け付けることはしません）。%s", scanner, e.Detail)
	case VerdictTimeout:
		return fmt.Sprintf("ウイルスの検査（%s）が %d 秒で終わらなかったため、受け付けませんでした。", scanner, int(e.Timeout/time.Second))
	}
	return fmt.Sprintf("ウイルスの検査（%s）に失敗したため、受け付けませんでした。%s", scanner, e.Detail)
}

// AdminRemedy は、管理者への対処の案内。
func (e *ScanError) AdminRemedy() string {
	switch e.Verdict {
	case VerdictInfected:
		return "送った人に、ファイルの出どころを確かめてもらってください。記録は「操作履歴」の「ウイルス検査」と、操作履歴の一覧に残っています。"
	case VerdictUnavailable:
		return "Windows の「Windows セキュリティ」で「ウイルスと脅威の防止」が有効かを確かめてください。別のウイルス対策ソフトを使っているときは、" +
			"設定ファイル（config.yaml）の file_scan で、そのソフトの検査の命令を指定してから、アプリを起動し直してください。"
	case VerdictTimeout:
		return "しばらく待ってから、もう一度登録してください。繰り返すときは、ファイルを小さくするか、設定ファイルの file_scan.timeout_seconds を見直してください。"
	}
	return "「Windows セキュリティ」の状態を確かめてから、もう一度登録してください。繰り返すときは、「操作履歴」の「ウイルス検査」で理由を確かめてください。"
}

func joinText(a, b string) string {
	if b == "" {
		return a
	}
	return a + "（" + strings.TrimSuffix(b, "。") + "）"
}
