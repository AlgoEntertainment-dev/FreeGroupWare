package branding_test

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gyomu/app/internal/branding"
)

func TestDefaultsAreUsable(t *testing.T) {
	b := branding.Defaults()

	if b.DisplayName == "" {
		t.Error("表示名が空です")
	}
	if b.ShortName == "" {
		t.Error("短縮名が空です")
	}
	if !strings.HasPrefix(b.ThemeColor, "#") {
		t.Errorf("基調色の形式が想定と異なります: %q", b.ThemeColor)
	}
}

// 設定ファイルの値で表示名を上書きできること（再ビルドなしの改名）。
func TestApplyOverrides(t *testing.T) {
	b := branding.Defaults().Apply("新しい製品名", "新製品", "#123456")

	if b.DisplayName != "新しい製品名" {
		t.Errorf("表示名を上書きできません: %q", b.DisplayName)
	}
	if b.ShortName != "新製品" {
		t.Errorf("短縮名を上書きできません: %q", b.ShortName)
	}
	if b.ThemeColor != "#123456" {
		t.Errorf("基調色を上書きできません: %q", b.ThemeColor)
	}

	// 空文字は「指定なし」として既定値を残す
	kept := branding.Defaults().Apply("", "", "")
	if kept.DisplayName != branding.Defaults().DisplayName {
		t.Error("空文字の指定で既定値が失われました")
	}
}

// 表示名が空でも画面が壊れないこと。
func TestEmptyDisplayNameFallsBack(t *testing.T) {
	b := branding.Branding{}.Apply("", "", "")

	if b.DisplayName == "" {
		t.Error("表示名の代替が用意されていません")
	}
	if b.ShortName == "" {
		t.Error("短縮名の代替が用意されていません")
	}
}

// OS へ登録する名前から、コマンドの解釈を壊す文字が除かれること。
func TestOSObjectNameSanitizes(t *testing.T) {
	b := branding.Branding{DisplayName: `危険"な\名/前 & <script>`}.Apply("", "", "")
	got := b.OSObjectName("")

	for _, bad := range []string{`"`, `\`, `/`, `&`, `<`, `>`, `|`, `%`} {
		if strings.Contains(got, bad) {
			t.Errorf("除かれるべき文字が残っています (%s): %q", bad, got)
		}
	}
	if got == "" {
		t.Error("名前が空になりました")
	}

	// 記号だけの名前でも空にならないこと
	symbolsOnly := branding.Branding{DisplayName: `"\/&`}.Apply("", "", "")
	if symbolsOnly.OSObjectName("") == "" {
		t.Error("記号だけの表示名で名前が空になりました")
	}
}

// 技術識別子はブランドから独立していること。
//
// ここが製品名に引きずられると、改名のたびにデータの物理位置が変わり、
// 既存インストールのデータ移行が必要になる。
func TestTechnicalIdentifiersAreBrandIndependent(t *testing.T) {
	display := branding.Defaults().DisplayName

	identifiers := map[string]string{
		"TechnicalID":       branding.TechnicalID,
		"DataDirName":       branding.DataDirName,
		"EnvPrefix":         branding.EnvPrefix,
		"SessionCookieName": branding.SessionCookieName,
		"CSRFCookieName":    branding.CSRFCookieName,
		"DatabaseFileName":  branding.DatabaseFileName,
		"ExecutableName":    branding.ExecutableName,
	}

	for name, value := range identifiers {
		if value == "" {
			t.Errorf("%s が空です", name)
		}
		if strings.Contains(value, display) {
			t.Errorf("%s に表示名が含まれています（改名時にデータ移行が必要になります）: %q", name, value)
		}
		// 半角英数字と記号のみであること（OS のパスや Cookie 名に使うため）
		for _, r := range value {
			if r > 127 {
				t.Errorf("%s に非 ASCII 文字が含まれています: %q", name, value)
				break
			}
		}
	}
}

// ソースコードに製品名の文字列リテラルが埋め込まれていないこと。
//
// 埋め込むと、改名のときに直し忘れが発生する。表示名は必ず
// branding パッケージ（サーバー）と useBranding フック（画面）から取得する。
func TestDisplayNameIsNotHardcodedInSource(t *testing.T) {
	display := branding.Defaults().DisplayName
	if display == "" {
		t.Skip("表示名が未設定のため検査をとばします")
	}

	root, err := repoRoot()
	if err != nil {
		t.Skipf("リポジトリの場所を特定できないため検査をとばします: %v", err)
	}

	// 製品名を書いてよい場所
	allowedFiles := map[string]bool{
		filepath.Join("app", "internal", "branding", "branding.json"): true,
		"config.example.yaml": true,
	}
	// これらのフォルダは検査しない
	skipDirs := map[string]bool{
		".git": true, "node_modules": true, "dist": true, "docs": true,
		"testdata": true, "vendor": true,
		// 開発の道具の作業用フォルダ（リポジトリの写しが入ることがある。ソースではない）
		".claude": true,
		// マイグレーションは、一度適用したら 1 バイトも変えられない（store/migrate.go が
		// 適用時の sha256 と比べ、食い違うと起動を止める）。コメントの中の製品名を
		// あとから直すこともできないため、ここでは検査しない。
		// 新しいマイグレーションを書くときは、画面に出る値（既定の名前・お知らせの文など）に
		// 製品名を入れないこと。入れてしまうと、製品名を変えた会社で直せなくなる。
		"migrations": true,
	}

	var violations []string

	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil // 読めない場所は無視する
		}
		if d.IsDir() {
			if skipDirs[d.Name()] {
				return filepath.SkipDir
			}
			return nil
		}

		rel, relErr := filepath.Rel(root, path)
		if relErr != nil || allowedFiles[rel] {
			return nil
		}

		switch filepath.Ext(path) {
		case ".go", ".ts", ".tsx", ".sql", ".css", ".html", ".iss", ".ps1", ".sh", ".yaml", ".yml":
		default:
			return nil
		}
		// このテスト自身は期待値として表示名を扱う可能性がある
		if strings.HasSuffix(path, "branding_test.go") {
			return nil
		}

		content, readErr := os.ReadFile(path)
		if readErr != nil {
			return nil
		}
		if strings.Contains(string(content), display) {
			violations = append(violations, rel)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("ソースを走査できません: %v", err)
	}

	if len(violations) > 0 {
		t.Errorf(
			"製品名「%s」がソースコードに直接書かれています。\n"+
				"表示名は branding パッケージ（サーバー）または useBranding()（画面）から取得してください。\n"+
				"該当ファイル:\n  - %s",
			display, strings.Join(violations, "\n  - "))
	}
}

// repoRoot はリポジトリの最上位を探す。
func repoRoot() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for i := 0; i < 8; i++ {
		// 最上位には docs と app がある
		if _, err := os.Stat(filepath.Join(dir, "docs")); err == nil {
			if _, err := os.Stat(filepath.Join(dir, "app")); err == nil {
				return dir, nil
			}
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return "", os.ErrNotExist
}
