// Package branding は「利用者に見える製品名」を供給する唯一の場所である。
//
// 製品名は変わる前提で設計している。
// そのため、この package 以外に製品名の文字列リテラルを書いてはならない。
// 違反は tools/check-branding.ps1 が検出する。
//
// 技術識別子（TechnicalID 以下の定数）はブランドから独立しており、変更しない。
// 製品名が変わってもデータフォルダや Cookie 名が変わらないため、
// 既存インストールのデータ移行が発生しない。
package branding

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"strings"
)

// ---------------------------------------------------------------------------
// 技術識別子（不変）
//
// これらを製品名に合わせて変更してはならない。変更するとデータの物理位置が
// 変わり、既存利用者のデータ移行が必要になる。
// ---------------------------------------------------------------------------

const (
	// TechnicalID は内部で使う固定の識別子。「業務」に由来する一般名詞であり、
	// どんな製品名になっても意味的に破綻しない。
	TechnicalID = "gyomu"

	// DataDirName は %ProgramData% 配下のフォルダ名。
	DataDirName = "Gyomu"

	// EnvPrefix は環境変数の接頭辞。
	EnvPrefix = "GYOMU_"

	// SessionCookieName はログインセッションの Cookie 名。
	SessionCookieName = TechnicalID + "_session"

	// CSRFCookieName は CSRF トークンの Cookie 名。
	CSRFCookieName = TechnicalID + "_csrf"

	// DatabaseFileName は SQLite のファイル名。
	DatabaseFileName = TechnicalID + ".db"

	// ExecutableName は配布する実行ファイル名。
	ExecutableName = TechnicalID + ".exe"
)

// ---------------------------------------------------------------------------
// 表示名（実行時に差し替え可能）
// ---------------------------------------------------------------------------

//go:embed branding.json
var defaultsJSON []byte

// Branding は画面・帳票・通知に表示される名前の集合。
type Branding struct {
	// DisplayName は正式な表示名。画面ヘッダ・ブラウザのタブ・帳票ヘッダで使う。
	DisplayName string `json:"display_name"`
	// ShortName は幅が狭い場所で使う短い名前。
	ShortName string `json:"short_name"`
	// Tagline は補足の一文（ログイン画面などで使う。空でもよい）。
	Tagline string `json:"tagline"`
	// Copyright は著作権表記（空なら表示しない）。
	Copyright string `json:"copyright"`
	// SupportURL は問い合わせ先（空なら表示しない）。
	SupportURL string `json:"support_url"`
	// ThemeColor は画面の基調色。
	ThemeColor string `json:"theme_color"`

	// --- 以下はビルド時に決まる配布用の名前。画面には出さない ---

	// SetupName はインストーラのファイル名に使う。
	SetupName string `json:"setup_name"`
	// InstallDirName は %ProgramFiles% 配下のフォルダ名に使う（「会社\製品」の 2 段でもよい）。
	InstallDirName string `json:"install_dir_name"`
	// VendorDirName・ProductDirName は、はじめての起動で勧める業務データの保存場所（%ProgramData%\<会社>\<製品>\data）に使う。
	// 一度決めた保存場所は記録（datalocation）で持つため、あとで名前を変えてもデータは動かない
	VendorDirName  string `json:"vendor_dir_name"`
	ProductDirName string `json:"product_dir_name"`
	// Publisher は発行元（インストーラの表示に使う。空でもよい）。
	Publisher string `json:"publisher"`
}

// Defaults は branding.json に書かれた既定値を返す。
func Defaults() Branding {
	var b Branding
	// 埋め込みファイルなので、壊れていればビルド時点の不備。起動時に気づけるよう panic する。
	if err := json.Unmarshal(defaultsJSON, &b); err != nil {
		panic(fmt.Sprintf("branding.json を読めません: %v", err))
	}
	b.normalize()
	return b
}

// Apply は設定ファイルで指定された値を既定値の上に重ねる。
// 空文字の項目は「指定なし」として既定値を残す。
func (b Branding) Apply(displayName, shortName, themeColor string) Branding {
	if s := strings.TrimSpace(displayName); s != "" {
		b.DisplayName = s
	}
	if s := strings.TrimSpace(shortName); s != "" {
		b.ShortName = s
	}
	if s := strings.TrimSpace(themeColor); s != "" {
		b.ThemeColor = s
	}
	b.normalize()
	return b
}

func (b *Branding) normalize() {
	b.DisplayName = strings.TrimSpace(b.DisplayName)
	b.ShortName = strings.TrimSpace(b.ShortName)
	b.ThemeColor = strings.TrimSpace(b.ThemeColor)

	// 表示名が空だと画面が壊れるため、最低限の代替を用意する。
	// ここで技術識別子を使うのは意図的（ブランド文字列を持ち込まないため）。
	if b.DisplayName == "" {
		b.DisplayName = TechnicalID
	}
	if b.ShortName == "" {
		b.ShortName = b.DisplayName
	}
	if b.ThemeColor == "" {
		b.ThemeColor = "#1f6f3f"
	}
}

// OSObjectName は OS へ登録する名前（ファイアウォール規則・自動起動タスク）を組み立てる。
//
// 表示名をそのまま使うと、製品名が変わったときに旧名の登録が孤児として残る。
// 呼び出し側は app_setting に登録名を控え、変更時に旧名を削除すること。
func (b Branding) OSObjectName(suffix string) string {
	name := b.DisplayName
	// netsh / schtasks の引数として扱えない文字を除く
	name = strings.Map(func(r rune) rune {
		switch r {
		case '"', '\'', '\\', '/', '|', '<', '>', '&', '%', '\n', '\r', '\t':
			return -1
		}
		return r
	}, name)
	name = strings.TrimSpace(name)
	if name == "" {
		name = TechnicalID
	}
	if suffix != "" {
		return name + " " + suffix
	}
	return name
}
