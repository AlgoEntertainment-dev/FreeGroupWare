package config

import (
	"os"
	"path/filepath"
	"testing"

	"gyomu/app/internal/branding"
)

// 業務データの保存場所の並び: 前の版の並びと新しい並びで、DB・添付・共有資料・バックアップ・ログの場所が決まる。
func TestStorageLayoutPaths(t *testing.T) {
	c := Default()
	c.Storage.DataDir = filepath.Join(`C:\`, "old")
	// 前の版の並び（記録で持たないとき・前の版の場所をそのまま使うとき）
	legacy := map[string]string{
		"db":     filepath.Join(`C:\`, "old", "data", branding.DatabaseFileName),
		"attach": filepath.Join(`C:\`, "old", "data", "attachments"),
		"shared": filepath.Join(`C:\`, "old", "data", "shared-documents"),
		"logs":   filepath.Join(`C:\`, "old", "logs"),
	}
	got := map[string]string{"db": c.DatabasePath(), "attach": c.AttachmentDir(), "shared": c.SharedDocumentDir(), "logs": c.LogDir()}
	for k, want := range legacy {
		if got[k] != want {
			t.Errorf("前の版の並び %s: %s（期待 %s）", k, got[k], want)
		}
	}

	// 新しい並び（はじめての起動で決めた場所・移した先）
	root := filepath.Join(`D:\`, "Vendor", "Product", "data")
	c.UseLocation(root, LayoutV2)
	v2 := map[string]string{
		"db":      filepath.Join(root, "database", branding.DatabaseFileName),
		"attach":  filepath.Join(root, "attachments"),
		"shared":  filepath.Join(root, "shared-documents"),
		"backups": filepath.Join(root, "backups"),
		"logs":    filepath.Join(ControlDir(), "logs"),
	}
	got = map[string]string{"db": c.DatabasePath(), "attach": c.AttachmentDir(), "shared": c.SharedDocumentDir(),
		"backups": c.Storage.BackupDir, "logs": c.LogDir()}
	for k, want := range v2 {
		if got[k] != want {
			t.Errorf("新しい並び %s: %s（期待 %s）", k, got[k], want)
		}
	}

	// 前の版の場所を記録して使う（並びはそのまま）
	c.UseLocation(filepath.Join(`C:\`, "old"), "legacy")
	if c.DatabasePath() != legacy["db"] || c.Storage.BackupDir != filepath.Join(`C:\`, "old", "backups") {
		t.Errorf("前の版の場所を記録して使うと並びが変わりました: %s / %s", c.DatabasePath(), c.Storage.BackupDir)
	}

	// バックアップの保存先を設定ファイルで決めていれば、保存場所を変えても動かさない
	c2 := Default()
	c2.Storage.BackupDirExplicit = true
	c2.Storage.BackupDir = filepath.Join(`E:\`, "bk")
	c2.UseLocation(root, LayoutV2)
	if c2.Storage.BackupDir != filepath.Join(`E:\`, "bk") {
		t.Errorf("設定ファイルで決めたバックアップの保存先が変わりました: %s", c2.Storage.BackupDir)
	}
}

// 置き場を設定ファイル・環境変数で決めているか（決めていれば、保存場所の記録を使わず、画面からも移さない）。
func TestLoadMarksExplicitDataDir(t *testing.T) {
	t.Setenv(branding.EnvPrefix+"DATA_DIR", "")
	dir := t.TempDir()

	plain := filepath.Join(dir, "plain.yaml")
	if err := os.WriteFile(plain, []byte("network:\n  port: 8765\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(plain)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Storage.DataDirExplicit || cfg.Storage.BackupDirExplicit {
		t.Fatalf("置き場を決めていない設定ファイルなのに、決めたことになりました: %+v", cfg.Storage)
	}

	withDir := filepath.Join(dir, "withdir.yaml")
	body := "storage:\n  data_dir: " + filepath.ToSlash(filepath.Join(dir, "d")) + "\n  backup_dir: " + filepath.ToSlash(filepath.Join(dir, "b")) + "\n"
	if err := os.WriteFile(withDir, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if cfg, err = Load(withDir); err != nil {
		t.Fatal(err)
	}
	if !cfg.Storage.DataDirExplicit || !cfg.Storage.BackupDirExplicit {
		t.Fatalf("設定ファイルで決めた置き場が、決めたことになりません: %+v", cfg.Storage)
	}

	t.Setenv(branding.EnvPrefix+"DATA_DIR", filepath.Join(dir, "env"))
	if cfg, err = Load(plain); err != nil {
		t.Fatal(err)
	}
	if !cfg.Storage.DataDirExplicit || cfg.Storage.DataDir != filepath.Join(dir, "env") {
		t.Fatalf("環境変数で決めた置き場が、決めたことになりません: %+v", cfg.Storage)
	}
}

// はじめての起動で勧める場所は %ProgramData%\<会社>\<製品>\data（名前は branding.json。空なら技術の識別子の名前）。
func TestDefaultNewDataRoot(t *testing.T) {
	t.Setenv("ProgramData", filepath.Join(`C:\`, "ProgramData"))
	b := branding.Defaults()
	if b.VendorDirName == "" || b.ProductDirName == "" {
		t.Fatalf("branding.json に vendor_dir_name・product_dir_name がありません: %+v", b)
	}
	want := filepath.Join(`C:\`, "ProgramData", b.VendorDirName, b.ProductDirName, "data")
	if got := DefaultNewDataRoot(b); got != want {
		t.Fatalf("勧める場所: %s（期待 %s）", got, want)
	}
	b.VendorDirName, b.ProductDirName = "", ""
	if got := NewDataRootSuffix(b); got != filepath.Join(branding.DataDirName, branding.DataDirName, "data") {
		t.Fatalf("名前が空のときの場所: %s", got)
	}
}
