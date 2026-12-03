package server_test

import (
	"bytes"
	"context"
	"encoding/csv"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"gyomu/app/internal/attendance"
	"gyomu/app/internal/timeutil"
)

// 勤怠の労働時間制（open-issues P3-1）を HTTP で確かめる: 未対応の制度は選べず、以前に保存された
// 未対応の制度の会社では、勤務表・一覧・出力に「計算していません」の印を付け、月の締めに確認の印を求める。

// lastMonthWeekday は、先月の初めごろの平日と、その月のラベルを返す（本物の時計で動くサーバーで、締められる月を使うため）。
func lastMonthWeekday() (string, string) {
	now := time.Now().In(timeutil.JST)
	d := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, timeutil.JST).AddDate(0, 0, -25)
	for d.Weekday() == time.Saturday || d.Weekday() == time.Sunday {
		d = d.AddDate(0, 0, 1)
	}
	return d.Format("2006-01-02"), d.Format("2006-01")
}

// parseCSV は出力された CSV（BOM 付き）を読み、見出しの位置と行を返す。
func parseCSV(t *testing.T, res response) (map[string]int, [][]string) {
	t.Helper()
	if res.status != http.StatusOK {
		t.Fatalf("出力できません: %d %s", res.status, res.errorMessage())
	}
	rows, err := csv.NewReader(bytes.NewReader(bytes.TrimPrefix(res.body, []byte{0xEF, 0xBB, 0xBF}))).ReadAll()
	if err != nil || len(rows) == 0 {
		t.Fatalf("CSV を読めません: %v\n%s", err, res.body)
	}
	idx := map[string]int{}
	for i, h := range rows[0] {
		idx[h] = i
	}
	return idx, rows[1:]
}

func findRow(t *testing.T, rows [][]string, col int, value string) []string {
	t.Helper()
	for _, r := range rows {
		if col < len(r) && r[col] == value {
			return r
		}
	}
	t.Fatalf("「%s」の行がありません: %v", value, rows)
	return nil
}

type settingsResp struct {
	View struct {
		Settings    map[string]any `json:"settings"`
		Calculation struct {
			Supported bool   `json:"supported"`
			Message   string `json:"message"`
		} `json:"calculation"`
		WorkSystems []struct {
			Code      string `json:"code"`
			Supported bool   `json:"supported"`
		} `json:"work_systems"`
	} `json:"view"`
}

func TestAttendanceUnsupportedWorkSystemOverHTTP(t *testing.T) {
	ph := newPeopleHarness(t)
	ctx := context.Background()
	day, period := lastMonthWeekday()

	// 1) 未対応の制度は保存できない（422・項目ごとの説明つき）
	var st settingsResp
	ph.admin.do("GET", "/api/attendance/settings", nil).decode(t, &st)
	if !st.View.Calculation.Supported || len(st.View.WorkSystems) != 7 {
		t.Fatalf("設定の画面の内容: %+v", st.View)
	}
	body := st.View.Settings
	body["irregular_system"] = "flex"
	res := ph.admin.do("PUT", "/api/attendance/settings", body)
	var verr struct {
		Error struct {
			Fields map[string]string `json:"fields"`
		} `json:"error"`
	}
	res.decode(t, &verr)
	if res.status != http.StatusUnprocessableEntity || !strings.Contains(verr.Error.Fields["irregular_system"], "「フレックスタイム制」には対応していません") {
		t.Fatalf("未対応の制度を保存できました: %d %s %+v", res.status, res.errorMessage(), verr.Error.Fields)
	}

	// 2) 通常の労働時間制: 出力に時間外の値が入る（これまでどおり）
	edit := map[string]any{"employee_id": ph.empID, "work_date": day, "clock_in": "9:00", "clock_out": "20:00", "reason": "試験のための入力"}
	if res := ph.admin.do("POST", "/api/attendance/edit", edit); res.status != http.StatusOK {
		t.Fatalf("修正できません: %d %s", res.status, res.errorMessage())
	}
	monthExport := fmt.Sprintf("/api/attendance/month/export?employee_id=%d&period=%s&format=csv", ph.empID, period)
	idx, rows := parseCSV(t, ph.admin.do("GET", monthExport, nil))
	if row := findRow(t, rows, idx["日付"], day); row[idx["時間外"]] != "2:00" || row[idx["労働時間"]] != "10:00" {
		t.Fatalf("通常の労働時間制の勤務表の出力: %v", row)
	}

	// 3) 以前の版で保存された未対応の制度（いまの API では保存できないため DB を直接変える）
	if _, err := ph.db.Write().ExecContext(ctx, `UPDATE attendance_setting SET irregular_system = '1month' WHERE id = 1`); err != nil {
		t.Fatal(err)
	}
	var mv struct {
		Month struct {
			Calculation struct {
				Supported bool   `json:"supported"`
				Message   string `json:"message"`
			} `json:"calculation"`
			Summary struct {
				OvertimeMinutes int `json:"overtime_minutes"`
				WorkMinutes     int `json:"work_minutes"`
			} `json:"summary"`
		} `json:"month"`
	}
	for _, c := range []*client{ph.admin, ph.emp} {
		path := fmt.Sprintf("/api/attendance/month?employee_id=%d&period=%s", ph.empID, period)
		c.do("GET", path, nil).decode(t, &mv)
		if mv.Month.Calculation.Supported || !strings.Contains(mv.Month.Calculation.Message, "計算していません") ||
			mv.Month.Summary.OvertimeMinutes != 0 || mv.Month.Summary.WorkMinutes != 600 {
			t.Fatalf("勤務表の API の印: %+v", mv.Month)
		}
	}
	idx, rows = parseCSV(t, ph.admin.do("GET", monthExport, nil))
	row := findRow(t, rows, idx["日付"], day)
	for _, h := range []string{"時間外", "法定内残業", "休日労働", "深夜", "遅刻", "早退"} {
		if row[idx[h]] != attendance.NotComputedText {
			t.Errorf("勤務表の出力の「%s」: %q", h, row[idx[h]])
		}
	}
	if row[idx["労働時間"]] != "10:00" || row[idx["出勤"]] != "09:00" {
		t.Errorf("勤務表の出力の記録: %v", row)
	}
	total := findRow(t, rows, idx["日付"], "合計")
	if total[idx["時間外"]] != attendance.NotComputedText || !strings.Contains(total[idx["注意"]], "計算していません") {
		t.Errorf("勤務表の出力の合計: %v", total)
	}
	idx, rows = parseCSV(t, ph.admin.do("GET", "/api/attendance/team/export?format=csv&period="+period, nil))
	row = findRow(t, rows, idx["氏名"], "佐藤 花子")
	for _, h := range []string{"時間外", "うち60時間超", "法定内残業", "休日労働", "深夜", "遅刻の回数", "早退の回数"} {
		if row[idx[h]] != attendance.NotComputedText {
			t.Errorf("集計の出力の「%s」: %q", h, row[idx[h]])
		}
	}
	if row[idx["労働時間"]] != "10:00" || !strings.Contains(row[idx["注意"]], "1か月単位の変形労働時間制") {
		t.Errorf("集計の出力: %v", row)
	}
	var team struct {
		Calculation struct {
			Supported bool `json:"supported"`
		} `json:"calculation"`
	}
	ph.boss.do("GET", "/api/attendance/team?period="+period, nil).decode(t, &team)
	if team.Calculation.Supported {
		t.Error("一覧の API に計算していない印がありません")
	}
	var dash struct {
		People struct {
			TeamCalcSupported *bool `json:"team_calc_supported"`
		} `json:"people"`
	}
	ph.admin.do("GET", "/api/dashboard", nil).decode(t, &dash)
	if dash.People.TeamCalcSupported == nil || *dash.People.TeamCalcSupported {
		t.Errorf("ホームの要点に計算していない印がありません: %+v", dash.People)
	}

	// 打刻と記録はそのまま使える。保存済みの未対応の制度のまま、ほかの項目は保存できる
	if res := ph.emp.do("POST", "/api/attendance/punch", map[string]any{"kind": "in", "request_key": "http-punch-unsup-0001"}); res.status != http.StatusOK {
		t.Fatalf("未対応の制度で打刻できません: %d %s", res.status, res.errorMessage())
	}
	ph.admin.do("GET", "/api/attendance/settings", nil).decode(t, &st)
	if st.View.Calculation.Supported || st.View.Settings["irregular_system"] != "1month" {
		t.Fatalf("設定の画面の印: %+v", st.View)
	}
	body = st.View.Settings
	body["warn_percent"] = 90
	if res := ph.admin.do("PUT", "/api/attendance/settings", body); res.status != http.StatusOK {
		t.Fatalf("未対応の制度のまま、ほかの項目を保存できません: %d %s", res.status, res.errorMessage())
	}

	// 4) 月の締め: 確認の印が無ければ 409、印を付ければ締め、時間の区分は 0 として写す
	closeBody := map[string]any{"period": period, "employee_ids": []int64{ph.empID}}
	res = ph.admin.do("POST", "/api/attendance/close", closeBody)
	if res.status != http.StatusConflict || errorCode(t, res) != attendance.CodeUnsupportedSystem {
		t.Fatalf("確認の印なしで締められました: %d %s", res.status, res.errorMessage())
	}
	closeBody["acknowledge_unsupported"] = true
	// 未確認の日（打刻も休暇も欠勤の登録も無い出勤日）を片づけてから締める
	markAll(t, ph, period, "confirmed", "試験のため確認済みにしました")
	var closed struct {
		Closed []string `json:"closed"`
	}
	res = ph.admin.do("POST", "/api/attendance/close", closeBody)
	res.decode(t, &closed)
	if res.status != http.StatusOK || len(closed.Closed) != 1 {
		t.Fatalf("確認の印を付けて締められません: %d %s", res.status, string(res.body))
	}
	var ot, work int
	var sys string
	if err := ph.db.Read().QueryRowContext(ctx, `
        SELECT overtime_minutes, work_minutes, unsupported_system FROM attendance_month WHERE employee_id = ? AND period = ?`,
		ph.empID, period).Scan(&ot, &work, &sys); err != nil {
		t.Fatal(err)
	}
	if ot != 0 || work != 600 || sys != "1month" {
		t.Fatalf("締めた時点の写し: 時間外 %d・労働 %d・制度 %q", ot, work, sys)
	}
}
