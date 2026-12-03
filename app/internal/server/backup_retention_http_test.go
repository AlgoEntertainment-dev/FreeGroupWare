package server_test

// 世代を残す決まり: 一覧に形式と決まり・世代ごとの増えた大きさと残す理由・決まりを変える前の容量の見積もり・
// 見積もりを確かめないと決めない・決めたら操作履歴に残る・置き場の大きさ。

import (
	"net/http"
	"testing"
)

type retentionPolicyJSON struct {
	Daily   int `json:"daily"`
	Weekly  int `json:"weekly"`
	Monthly int `json:"monthly"`
}

func TestBackupRetentionPreviewThenConfirm(t *testing.T) {
	h := newHarness(t)
	h.setup()
	admin := h.login("admin", adminPassword)
	if res := admin.do("POST", "/api/backups", map[string]any{"note": "手動"}); res.status != http.StatusCreated {
		t.Fatalf("バックアップを作れません: %d %s", res.status, res.errorMessage())
	}
	var list struct {
		StoreFormat string `json:"store_format"`
		Retention   struct {
			Policy retentionPolicyJSON `json:"policy"`
			Source string              `json:"source"`
		} `json:"retention"`
		Items []struct {
			Name        string   `json:"name"`
			Format      string   `json:"format"`
			SizeBytes   int64    `json:"size_bytes"`
			StoredBytes int64    `json:"stored_bytes"`
			KeptFor     []string `json:"kept_for"`
		} `json:"items"`
	}
	admin.do("GET", "/api/backups", nil).decode(t, &list)
	if list.StoreFormat != "store" || list.Retention.Policy != (retentionPolicyJSON{7, 4, 3}) || list.Retention.Source != "default" {
		t.Fatalf("一覧の形式・決まり: %+v", list)
	}
	if len(list.Items) != 1 || list.Items[0].Format != "store" || list.Items[0].StoredBytes <= 0 || list.Items[0].SizeBytes <= 0 || len(list.Items[0].KeptFor) == 0 {
		t.Fatalf("一覧の世代: %+v", list.Items)
	}

	// 決まりを変える前の見積もり（決まりは変えない）
	var pred struct {
		Policy             retentionPolicyJSON `json:"policy"`
		Current            retentionPolicyJSON `json:"current"`
		SteadyBytes        int64               `json:"steady_bytes"`
		SteadyGenerations  int                 `json:"steady_generations"`
		OldestDays         int                 `json:"oldest_days"`
		CurrentPolicyBytes int64               `json:"current_policy_bytes"`
		At                 []struct {
			Day   int   `json:"day"`
			Bytes int64 `json:"bytes"`
		} `json:"at"`
		LegacyBytes int64    `json:"legacy_bytes"`
		Notes       []string `json:"notes"`
	}
	res := admin.do("POST", "/api/backups/retention/preview", map[string]any{"daily": 14, "weekly": 8, "monthly": 6})
	if res.status != http.StatusOK {
		t.Fatalf("見積もり: %d %s", res.status, res.errorMessage())
	}
	res.decode(t, &pred)
	if pred.Policy != (retentionPolicyJSON{14, 8, 6}) || pred.Current != (retentionPolicyJSON{7, 4, 3}) || pred.SteadyBytes <= pred.CurrentPolicyBytes ||
		pred.SteadyGenerations <= 14 || pred.OldestDays < 120 || len(pred.At) != 4 || pred.At[3].Day != 90 || len(pred.Notes) == 0 || pred.LegacyBytes <= 0 {
		t.Fatalf("見積もりの中身: %+v", pred)
	}
	if res := admin.do("POST", "/api/backups/retention/preview", map[string]any{"daily": 0, "weekly": 4, "monthly": 3}); res.status != http.StatusUnprocessableEntity {
		t.Errorf("範囲の外の見積もり: %d", res.status)
	}
	// 見積もりを確かめないと決めない
	if res := admin.do("PUT", "/api/backups/retention", map[string]any{"daily": 14, "weekly": 8, "monthly": 6}); res.status != http.StatusUnprocessableEntity {
		t.Fatalf("確かめないまま決めました: %d", res.status)
	}
	admin.do("GET", "/api/backups", nil).decode(t, &list)
	if list.Retention.Policy != (retentionPolicyJSON{7, 4, 3}) {
		t.Fatalf("確かめないのに決まりが変わりました: %+v", list.Retention)
	}
	res = admin.do("PUT", "/api/backups/retention", map[string]any{"daily": 14, "weekly": 8, "monthly": 6, "confirm": true})
	if res.status != http.StatusOK {
		t.Fatalf("決まりを決める: %d %s", res.status, res.errorMessage())
	}
	admin.do("GET", "/api/backups", nil).decode(t, &list)
	if list.Retention.Policy != (retentionPolicyJSON{14, 8, 6}) || list.Retention.Source != "screen" {
		t.Errorf("決めたあとの決まり: %+v", list.Retention)
	}
	var n int
	_ = h.db.Read().QueryRow(`SELECT COUNT(*) FROM audit_log WHERE target_type = 'backup' AND summary LIKE '%世代を残す決まり%'`).Scan(&n)
	if n != 1 {
		t.Errorf("操作履歴に残っていません: %d", n)
	}

	var stats struct {
		Exists          bool  `json:"exists"`
		GenerationCount int   `json:"generation_count"`
		StoredBytes     int64 `json:"stored_bytes"`
		LogicalBytes    int64 `json:"logical_bytes"`
		Generations     []struct {
			Name              string `json:"name"`
			UniqueStoredBytes int64  `json:"unique_stored_bytes"`
		} `json:"generations"`
	}
	res = admin.do("GET", "/api/backups/store-stats", nil)
	if res.status != http.StatusOK {
		t.Fatalf("置き場の大きさ: %d %s", res.status, res.errorMessage())
	}
	res.decode(t, &stats)
	if !stats.Exists || stats.GenerationCount != 1 || stats.StoredBytes <= 0 || stats.LogicalBytes <= 0 || len(stats.Generations) != 1 ||
		stats.Generations[0].UniqueStoredBytes <= 0 {
		t.Errorf("置き場の大きさの中身: %+v", stats)
	}
}
