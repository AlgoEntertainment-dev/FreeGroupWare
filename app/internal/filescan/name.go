package filescan

import (
	"fmt"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"
)

// windowsReserved は、Windows でファイル名に使えない名前（拡張子の前）。
var windowsReserved = setOf("con", "prn", "aux", "nul", "com1", "com2", "com3", "com4", "com5", "com6", "com7", "com8", "com9",
	"lpt1", "lpt2", "lpt3", "lpt4", "lpt5", "lpt6", "lpt7", "lpt8", "lpt9")

// hasFormatChar は、見えない書式の文字（文字の向きを変える RLO・幅の無い空白など）を含むか。
// 「請求書‮fdp.exe」のように、画面では「請求書exe.pdf」と見せかける手口に使われる。
func hasFormatChar(s string) bool {
	for _, r := range s {
		if unicode.Is(unicode.Cf, r) {
			return true
		}
	}
	return false
}

// DisplayName は、表示とダウンロードの名前に使う形に整える（断らない。パスには使わない）。
// フォルダの部分・制御文字・見えない書式の文字・Windows で使えない文字を除き、先頭の「.」と末尾の空白・「.」を取り、200 文字までにする。
func DisplayName(name string) string {
	name = strings.ReplaceAll(name, "\\", "/")
	if i := strings.LastIndex(name, "/"); i >= 0 {
		name = name[i+1:]
	}
	if !utf8.ValidString(name) {
		name = strings.ToValidUTF8(name, "_")
	}
	name = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || unicode.Is(unicode.Cf, r) {
			return -1
		}
		switch r {
		case '/', '\\', ':', '*', '?', '"', '<', '>', '|':
			return '_'
		}
		return r
	}, name)
	name = strings.TrimSpace(name)
	name = strings.TrimLeft(name, ".")
	name = strings.TrimRight(name, " .")
	ext := filepath.Ext(name)
	base := strings.TrimSuffix(name, ext)
	if windowsReserved[strings.ToLower(strings.TrimSpace(base))] {
		base += "_"
	}
	const max = 200
	if r := []rune(base); len(r) > max {
		base = string(r[:max])
	}
	return base + ext
}

// CleanName は、利用者が付けたファイル名を確かめて、表示とダウンロードに使う形に整える（パスには使わない）。
// 次の名前は断る: 名前の部分が無いもの（「.pdf」など）・見えない書式の文字（RLO など）を含むもの・
// 途中に実行ファイルなどの拡張子が隠れているもの（請求書.exe.pdf など）。
func CleanName(name string) (string, error) {
	last := name
	if i := strings.LastIndexAny(last, `/\`); i >= 0 {
		last = last[i+1:]
	}
	if hasFormatChar(last) {
		return "", fmt.Errorf("%w（「%s」）。見えない書式の文字（文字の向きを変える文字など）が入っています。名前を付け直してから登録してください",
			ErrBadName, DisplayName(name))
	}
	clean := DisplayName(name)
	// 名前の部分が無いもの（「.pdf」「   .pdf」など）は、整える前の名前で断る（整えると「pdf」という拡張子の無い名前になるため）
	last = strings.TrimSpace(last)
	if clean == "" || strings.TrimSpace(strings.TrimSuffix(last, filepath.Ext(last))) == "" ||
		strings.TrimSpace(strings.TrimSuffix(clean, filepath.Ext(clean))) == "" {
		return "", fmt.Errorf("%w（%q）。ファイルの名前を付け直してから登録してください", ErrBadName, clean)
	}
	if e := hiddenExt(clean); e != "" {
		return "", fmt.Errorf("%w（名前の途中に %s が隠れた、拡張子が 2 つ重なった名前です）。本当の形式を隠す手口に使われるため、受け付けません。名前を付け直してください",
			ErrDangerous, e)
	}
	return clean, nil
}

// hiddenExt は、最後の拡張子の前に、実行ファイル・スクリプト・マクロ付きなどの拡張子が隠れていればそれを返す
// （請求書.exe.pdf の .exe・写真.js .jpg の .js など）。
func hiddenExt(name string) string {
	ext := filepath.Ext(name)
	parts := strings.Split(strings.TrimSuffix(name, ext), ".")
	for _, p := range parts[1:] {
		e := "." + strings.ToLower(strings.TrimSpace(p))
		if hiddenDangerous(e) {
			return e
		}
	}
	return ""
}
