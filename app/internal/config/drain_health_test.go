package config_test

import (
	"testing"

	"gyomu/app/internal/config"
)

// 止めるときに待つ長さ（GYOMU_DRAIN_SECONDS）。
func TestDrainSeconds(t *testing.T) {
	c, err := loadWith(t, map[string]string{"GYOMU_DRAIN_SECONDS": "90"})
	if err != nil || c.DrainSeconds != 90 {
		t.Fatalf("読んだ設定: drain=%d %v", c.DrainSeconds, err)
	}
	for name, v := range map[string]string{
		"待つ長さが負":    "-1",
		"待つ長さが長すぎる": "601",
		"待つ長さが数でない": "すこし",
	} {
		if _, err := loadWith(t, map[string]string{"GYOMU_DRAIN_SECONDS": v}); err == nil {
			t.Errorf("%s: 誤った設定を受け付けました", name)
		}
	}
	def, err := loadWith(t, nil)
	if err != nil || def.DrainSeconds != config.DefaultDrainSeconds {
		t.Errorf("既定の待つ長さ: %d %v", def.DrainSeconds, err)
	}
}
