package config_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gyomu/app/internal/config"
)

// ローカル版の設定の読み込み（既定値・前の版の設定ファイル・ウイルスの検査器の指定）を確かめる。

// envVars は、試験のあいだ空にする環境変数（ほかの試験の値が残らないように）。
var envVars = []string{"GYOMU_DRAIN_SECONDS", "GYOMU_FILESCAN_SCANNER"}

func loadYAML(t *testing.T, yamlText string, env map[string]string) (config.Config, error) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(path, []byte(yamlText), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GYOMU_DATA_DIR", dir)
	for _, k := range envVars {
		t.Setenv(k, "")
	}
	for k, v := range env {
		t.Setenv(k, v)
	}
	return config.Load(path)
}

func loadWith(t *testing.T, env map[string]string) (config.Config, error) {
	t.Helper()
	return loadYAML(t, "", env)
}

func TestLocalDefaultsAreUnchanged(t *testing.T) {
	c, err := loadWith(t, nil)
	if err != nil {
		t.Fatal(err)
	}
	if c.ListenAddress() != "127.0.0.1:8765" || !c.Network.RestrictToLocalSubnet {
		t.Fatalf("既定が変わりました: listen=%s", c.ListenAddress())
	}
	if c.FileScan.Scanner != config.ScannerDefender || c.FileScan.TimeoutSeconds != 60 {
		t.Fatalf("検査器の既定: %+v", c.FileScan)
	}
}

// 前の版（クラウド版つき）の config.yaml に残っている cloud:・ai:・ads:・clamd_address などは、読み飛ばして起動できる。
func TestLegacyConfigKeysAreIgnored(t *testing.T) {
	const legacy = `
branding:
  display_name: 試験の会社
network:
  port: 9100
  expose: lan
cloud:
  enabled: true
  offline_grace_hours: 48
ai:
  enabled: true
  monthly_limit_yen: 3000
ads:
  enabled: false
file_scan:
  scanner: defender
  clamd_address: unix:/run/clamav/clamd.ctl
  clamd_max_stream_mb: 200
`
	c, err := loadYAML(t, legacy, nil)
	if err != nil {
		t.Fatalf("前の版の設定ファイルを読めません: %v", err)
	}
	if c.Network.Port != 9100 || c.Network.Expose != config.ExposeLAN || c.Brand.DisplayName != "試験の会社" || c.FileScan.Scanner != config.ScannerDefender {
		t.Fatalf("残す項目が読めていません: %+v", c)
	}
}

// clamd は、この版では使えない。ほかの検査器の名前・検査を省く指定も受け付けない。
func TestFileScanScannerChoices(t *testing.T) {
	if c, err := loadYAML(t, "file_scan:\n  scanner: defender\n", nil); err != nil || c.FileScan.Scanner != config.ScannerDefender {
		t.Errorf("defender を受け付けません: %v", err)
	}
	_, err := loadYAML(t, "file_scan:\n  scanner: clamd\n  clamd_address: unix:/run/clamav/clamd.ctl\n", nil)
	if err == nil || !strings.Contains(err.Error(), "clamd") || !strings.Contains(err.Error(), "defender") {
		t.Errorf("clamd の指定の誤りの文: %v", err)
	}
	if _, err := loadWith(t, map[string]string{"GYOMU_FILESCAN_SCANNER": "clamd"}); err == nil {
		t.Error("環境変数の clamd を受け付けました")
	}
	if _, err := loadWith(t, map[string]string{"GYOMU_FILESCAN_SCANNER": "none"}); err == nil {
		t.Error("検査を省く指定を受け付けました")
	}
	if _, err := loadYAML(t, "file_scan:\n  scanner: command\n  command: scan.exe\n  args: [\"{file}\"]\n", nil); err == nil {
		t.Error("command の相対パスを受け付けました")
	}
}
