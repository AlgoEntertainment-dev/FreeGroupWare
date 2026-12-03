package server_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
)

// GPS 打刻の口。
//
//   - 位置を見るには別の権限（attendance.location:read。既定では管理者だけ）
//   - 勤務表の応答・CSV・Excel には位置を入れない
//   - 会社が使っていないときは、位置を送っても記録しない

func TestAttendanceLocationNeedsPermission(t *testing.T) {
	ph := newPeopleHarness(t)
	path := fmt.Sprintf("/api/attendance/locations?employee_id=%d", ph.empID)
	for who, cl := range map[string]*client{"一般社員": ph.emp, "部門長": ph.boss, "閲覧専用": ph.viewer} {
		if res := cl.do("GET", path, nil); res.status != http.StatusForbidden {
			t.Errorf("%sが打刻の位置を見られます: %d", who, res.status)
		}
	}
	if res := ph.admin.do("GET", path, nil); res.status != http.StatusOK {
		t.Fatalf("管理者が打刻の位置を見られません: %d %s", res.status, res.errorMessage())
	}
}

func TestAttendanceLocationNotInMonthOrExport(t *testing.T) {
	ph := newPeopleHarness(t)
	// 会社で GPS 打刻を使う設定にする
	var view struct {
		View struct {
			Settings map[string]any `json:"settings"`
		} `json:"view"`
	}
	ph.admin.do("GET", "/api/attendance/settings", nil).decode(t, &view)
	s := view.View.Settings
	s["gps"] = map[string]any{"enabled": true, "required": false, "retention_days": 30, "purpose": "現場の勤務の確認のため"}
	if res := ph.admin.do("PUT", "/api/attendance/settings", s); res.status != http.StatusOK {
		t.Fatalf("GPS 打刻を有効にできません: %d %s", res.status, res.errorMessage())
	}
	// 位置つきで打刻する
	if res := ph.emp.do("POST", "/api/attendance/punch", map[string]any{
		"kind": "in", "request_key": "gps-punch-0001",
		"gps": map[string]any{"status": "ok", "lat": 35.681236, "lng": 139.767125, "accuracy": 12.5},
	}); res.status != http.StatusOK {
		t.Fatalf("位置つきの打刻ができません: %d %s", res.status, res.errorMessage())
	}

	// 勤務表の応答に位置が入らない
	month := ph.emp.do("GET", "/api/attendance/month", nil)
	for _, key := range []string{"gps", "\"lat\"", "\"lng\"", "139.767125"} {
		if strings.Contains(string(month.body), key) {
			t.Fatalf("勤務表の応答に %s が入っています", key)
		}
	}
	// CSV にも入らない
	csv := ph.emp.do("GET", "/api/attendance/month/export?format=csv", nil)
	if csv.status != http.StatusOK {
		t.Fatalf("勤務表を出力できません: %d", csv.status)
	}
	for _, key := range []string{"139.767125", "35.681236", "位置", "緯度"} {
		if strings.Contains(string(csv.body), key) {
			t.Fatalf("勤務表の CSV に %s が入っています", key)
		}
	}
	// 専用の口では見られる
	var locs struct {
		View struct {
			Enabled bool `json:"enabled"`
			Rows    []struct {
				Status string   `json:"status"`
				Lat    *float64 `json:"lat"`
			} `json:"rows"`
			SpoofNote string `json:"spoof_note"`
		} `json:"view"`
	}
	ph.admin.do("GET", fmt.Sprintf("/api/attendance/locations?employee_id=%d", ph.empID), nil).decode(t, &locs)
	if !locs.View.Enabled || len(locs.View.Rows) != 1 || locs.View.Rows[0].Lat == nil || *locs.View.Rows[0].Lat != 35.681236 {
		t.Fatalf("打刻の位置が返りません: %+v", locs.View)
	}
	if !strings.Contains(locs.View.SpoofNote, "完全に防いだり") {
		t.Fatalf("位置の偽りを完全に防げないことの説明がありません: %s", locs.View.SpoofNote)
	}
}

// 清算期間・対象期間の口は、勤怠の設定の権限（全社の範囲）が要る。
func TestWorkSystemPeriodAPIPermissions(t *testing.T) {
	ph := newPeopleHarness(t)
	for _, c := range []struct {
		method, path string
		body         any
	}{
		{"GET", "/api/attendance/work-system/periods?pattern_id=1", nil},
		{"POST", "/api/attendance/work-system/periods", map[string]any{"pattern_id": 1, "index": 0}},
		{"GET", "/api/attendance/work-system/periods/1/check", nil},
		{"POST", "/api/attendance/work-system/periods/1/fix", map[string]any{}},
		{"POST", "/api/attendance/work-system/periods/1/cancel", map[string]any{"reason": "試験"}},
	} {
		for who, cl := range map[string]*client{"一般社員": ph.emp, "部門長": ph.boss} {
			if res := cl.do(c.method, c.path, c.body); res.status != http.StatusForbidden {
				t.Errorf("%sの %s %s が拒否されません: %d", who, c.method, c.path, res.status)
			}
		}
	}
}
