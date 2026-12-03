package config_test

import (
	"os"
	"path/filepath"
	"testing"

	"gyomu/app/internal/config"
)

// 公開範囲（network.expose）の優先順位: 環境変数 ＞ 管理者が画面で保存した値（DB）＞ config.yaml ＞ 既定値。

func loadNetwork(t *testing.T, yamlText string, env map[string]string) config.Config {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(path, []byte(yamlText), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GYOMU_DATA_DIR", dir)
	t.Setenv("GYOMU_EXPOSE", "")
	for _, k := range envVars {
		t.Setenv(k, "")
	}
	for k, v := range env {
		t.Setenv(k, v)
	}
	c, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestExposePrecedence(t *testing.T) {
	const yamlLAN = "network:\n  expose: lan\n"
	cases := []struct {
		name        string
		yaml        string
		env         map[string]string
		saved       string // 管理者が画面で保存した値（DB の network.expose。空はまだ保存していない）
		wantApplied bool
		wantExpose  string
		wantSource  string
		wantListen  string
	}{
		{"既定値", "", nil, "", false, "localhost", config.ExposeFromDefault, "127.0.0.1:8765"},
		{"config.yaml", yamlLAN, nil, "", false, "lan", config.ExposeFromConfig, "0.0.0.0:8765"},
		{"config.yaml に既定と同じ値を書いた", "network:\n  expose: localhost\n", nil, "", false, "localhost", config.ExposeFromConfig, "127.0.0.1:8765"},
		{"画面の保存が config.yaml に勝つ（止める）", yamlLAN, nil, "localhost", true, "localhost", config.ExposeFromAdmin, "127.0.0.1:8765"},
		{"画面の保存が既定に勝つ（公開する）", "", nil, "lan", true, "lan", config.ExposeFromAdmin, "0.0.0.0:8765"},
		{"環境変数が画面の保存に勝つ", yamlLAN, map[string]string{"GYOMU_EXPOSE": "localhost"}, "lan", false, "localhost", config.ExposeFromEnv, "127.0.0.1:8765"},
		{"正しくない保存値は使わない", yamlLAN, nil, "internet", false, "lan", config.ExposeFromConfig, "0.0.0.0:8765"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := loadNetwork(t, tc.yaml, tc.env)
			if got := c.ApplyAdminExpose(tc.saved); got != tc.wantApplied {
				t.Errorf("反映したか: %v のはずが %v", tc.wantApplied, got)
			}
			if c.Network.Expose != tc.wantExpose || c.Network.ExposeSource != tc.wantSource {
				t.Errorf("公開範囲: %s（%s）のはずが %s（%s）", tc.wantExpose, tc.wantSource, c.Network.Expose, c.Network.ExposeSource)
			}
			if got := c.ListenAddress(); got != tc.wantListen {
				t.Errorf("待ち受け: %s のはずが %s", tc.wantListen, got)
			}
		})
	}
}
