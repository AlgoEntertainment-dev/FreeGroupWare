package attendance_test

import (
	"strings"
	"testing"
	"time"

	"gyomu/app/internal/attendance"
	"gyomu/app/internal/biz"
	"gyomu/app/internal/rbac"
)

// GPS 打刻。
//
// 確かめること: 既定は無効・許可と拒否（会社の設定による）・取れなかった理由の区別・
// 見る権限・保存期間で自動的に消える・CSV や勤務表に入らない。

func (e *tenv) saveGPS(mut func(*attendance.GPSSettings)) error {
	e.t.Helper()
	st, err := e.svc.Settings(e.ctx)
	if err != nil {
		e.t.Fatal(err)
	}
	mut(&st.GPS)
	return e.svc.SaveSettings(e.ctx, st, e.admin)
}

func (e *tenv) enableGPS(required bool, retention int) {
	e.t.Helper()
	if err := e.saveGPS(func(g *attendance.GPSSettings) {
		g.Enabled, g.Required, g.RetentionDays, g.Purpose = true, required, retention, "現場の勤務の確認のため"
	}); err != nil {
		e.t.Fatalf("GPS 打刻を有効にできません: %v", err)
	}
}

func (e *tenv) punchGPS(kind string, gps *attendance.GPSInput) (*attendance.TodayStatus, error) {
	e.t.Helper()
	return e.svc.PunchAt(e.ctx, e.satoEmp, kind, "", gps, e.sato)
}

func (e *tenv) locations(period string) *attendance.PunchLocationView {
	e.t.Helper()
	v, err := e.svc.PunchLocations(e.ctx, allVisible, e.satoEmp, period)
	if err != nil {
		e.t.Fatalf("打刻の位置を取得できません: %v", err)
	}
	return v
}

func f(v float64) *float64 { return &v }

// 既定は無効。打刻の画面に「使っていない」と出て、位置は記録しない。
func TestGPSDisabledByDefault(t *testing.T) {
	e := newTEnv(t)
	e.at("2026-09-07 09:00")
	st, err := e.svc.Today(e.ctx, e.satoEmp)
	if err != nil {
		t.Fatal(err)
	}
	if st.GPS.Enabled {
		t.Fatal("GPS 打刻は既定で無効のはずです")
	}
	if len(st.Inputs) != 1 || st.Inputs[0].Code != attendance.PunchSourceWeb {
		t.Fatalf("打刻の入り口が %+v です（画面からの打刻だけのはず）", st.Inputs)
	}
	if !strings.Contains(st.InputNote, "ICカード") {
		t.Fatalf("ICカードなどの機器に対応していないことの説明がありません: %s", st.InputNote)
	}
	// 画面から位置を送っても、会社が使っていなければ「会社の設定で無効」として残す
	if _, err := e.punchGPS(attendance.PunchIn, &attendance.GPSInput{Status: attendance.GPSOK, Lat: f(35.6), Lng: f(139.7)}); err != nil {
		t.Fatal(err)
	}
	rows := e.locations("2026-09").Rows
	if len(rows) != 1 {
		t.Fatalf("打刻が %d 件です", len(rows))
	}
	if rows[0].Status != attendance.GPSOff || rows[0].Lat != nil {
		t.Fatalf("無効のときに位置を残しています: %+v", rows[0])
	}
}

// 会社が有効にしたときは、位置を残す。許可されなかった理由は分けて残す。
func TestGPSRecordsPositionAndReasons(t *testing.T) {
	e := newTEnv(t)
	e.at("2026-09-07 09:00")
	e.enableGPS(false, 90)

	st, err := e.svc.Today(e.ctx, e.satoEmp)
	if err != nil {
		t.Fatal(err)
	}
	if !st.GPS.Enabled || st.GPS.Purpose != "現場の勤務の確認のため" {
		t.Fatalf("打刻の画面に目的が出ていません: %+v", st.GPS)
	}
	for _, want := range []string{st.GPS.Collect, st.GPS.Retention, st.GPS.WhoCanSee, st.GPS.IfDenied, st.GPS.SpoofNote} {
		if want == "" {
			t.Fatalf("打刻の画面の説明が足りません: %+v", st.GPS)
		}
	}
	if !strings.Contains(st.GPS.SpoofNote, "完全に防いだり") {
		t.Fatalf("位置の偽りを完全に防げるかのような説明になっています: %s", st.GPS.SpoofNote)
	}

	at := time.Date(2026, 9, 7, 9, 0, 0, 0, time.UTC).Format("2006-01-02T15:04:05Z")
	if _, err := e.punchGPS(attendance.PunchIn, &attendance.GPSInput{
		Status: attendance.GPSOK, Lat: f(35.681236), Lng: f(139.767125), Accuracy: f(12.5), At: at}); err != nil {
		t.Fatal(err)
	}
	e.at("2026-09-07 18:00")
	if _, err := e.punchGPS(attendance.PunchOut, &attendance.GPSInput{Status: attendance.GPSDenied}); err != nil {
		t.Fatalf("位置を許可しなくても打刻できるはずが %v", err)
	}
	rows := e.locations("2026-09").Rows
	if len(rows) != 2 {
		t.Fatalf("打刻が %d 件です（2 件のはず）", len(rows))
	}
	in, out := rows[0], rows[1]
	if in.Status != attendance.GPSOK || in.Lat == nil || *in.Lat != 35.681236 || in.Accuracy == nil || *in.Accuracy != 12.5 {
		t.Fatalf("位置が残っていません: %+v", in)
	}
	if in.At == "" {
		t.Fatal("端末が位置を取った時刻が残っていません")
	}
	if out.Status != attendance.GPSDenied || out.Lat != nil {
		t.Fatalf("許可されなかった打刻の記録が正しくありません: %+v", out)
	}
	if attendance.GPSStatusLabel(attendance.GPSTimeout) == attendance.GPSStatusLabel(attendance.GPSUnavailable) {
		t.Fatal("取れなかった理由が区別されていません")
	}
}

// 「許可しないと打刻できない」設定のときだけ、拒否された打刻を断る。
func TestGPSRequiredSetting(t *testing.T) {
	e := newTEnv(t)
	e.at("2026-09-07 09:00")
	e.enableGPS(true, 90)

	for _, status := range []string{attendance.GPSDenied, attendance.GPSUnavailable, attendance.GPSTimeout, attendance.GPSUnsupported} {
		_, err := e.punchGPS(attendance.PunchIn, &attendance.GPSInput{Status: status})
		if !biz.IsCode(err, attendance.CodeGPSRequired) {
			t.Fatalf("%s のとき、位置が要る設定では断られるはずが %v", status, err)
		}
	}
	if _, err := e.punchGPS(attendance.PunchIn, nil); !biz.IsCode(err, attendance.CodeGPSRequired) {
		t.Fatalf("位置を送らない打刻も断られるはずが %v", err)
	}
	if _, err := e.punchGPS(attendance.PunchIn, &attendance.GPSInput{
		Status: attendance.GPSOK, Lat: f(35.6), Lng: f(139.7)}); err != nil {
		t.Fatalf("位置を許可した打刻はできるはずが %v", err)
	}
	// 設定を戻せば、拒否しても打刻できる
	e.enableGPS(false, 90)
	e.at("2026-09-07 18:00")
	if _, err := e.punchGPS(attendance.PunchOut, &attendance.GPSInput{Status: attendance.GPSDenied}); err != nil {
		t.Fatalf("許可しなくても打刻できる設定のはずが %v", err)
	}
}

// GPS 打刻を使うときは、従業員に示す目的が要る（個人情報の保護に関する法律 第17条第1項）。
func TestGPSPurposeRequired(t *testing.T) {
	e := newTEnv(t)
	err := e.saveGPS(func(g *attendance.GPSSettings) { g.Enabled, g.RetentionDays, g.Purpose = true, 90, "" })
	if fieldError(t, err, "gps_purpose") == "" {
		t.Fatalf("目的が無いと断られるはずが %v", err)
	}
	err = e.saveGPS(func(g *attendance.GPSSettings) { g.Enabled, g.RetentionDays, g.Purpose = true, 0, "目的" })
	if err != nil {
		t.Fatalf("保存する日数を空にしたら既定（90 日）になるはずが %v", err)
	}
	st, err := e.svc.Settings(e.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if st.GPS.RetentionDays != 90 {
		t.Fatalf("保存する日数が %d 日です（既定の 90 日のはず）", st.GPS.RetentionDays)
	}
}

// 位置を見るには、見てよい範囲に入っていることが要る（権限そのものは経路の一覧で確かめる）。
func TestGPSViewNeedsScope(t *testing.T) {
	e := newTEnv(t)
	e.at("2026-09-07 09:00")
	e.enableGPS(false, 90)
	if _, err := e.punchGPS(attendance.PunchIn, &attendance.GPSInput{
		Status: attendance.GPSOK, Lat: f(35.6), Lng: f(139.7)}); err != nil {
		t.Fatal(err)
	}
	none := rbac.Visibility{}
	if _, err := e.svc.PunchLocations(e.ctx, none, e.satoEmp, "2026-09"); err == nil {
		t.Fatal("見てよい範囲の外の社員の位置が見られました")
	}
	v := e.locations("2026-09")
	if v.SpoofNote == "" || v.Notice == "" {
		t.Fatal("位置の画面に注意書きがありません")
	}
}

// 保存する日数を過ぎた位置は自動で消える（打刻の記録は残る）。
func TestGPSRetentionPurge(t *testing.T) {
	e := newTEnv(t)
	e.at("2026-09-07 09:00")
	e.enableGPS(false, 30)
	if _, err := e.punchGPS(attendance.PunchIn, &attendance.GPSInput{
		Status: attendance.GPSOK, Lat: f(35.6), Lng: f(139.7)}); err != nil {
		t.Fatal(err)
	}
	// 30 日たつ前は消えない
	e.at("2026-10-01 09:00")
	if n, err := e.svc.PurgeLocations(e.ctx); err != nil || n != 0 {
		t.Fatalf("まだ消えないはずが %d 件消えました（%v）", n, err)
	}
	// 31 日目に消える
	e.at("2026-10-09 09:00")
	n, err := e.svc.PurgeLocations(e.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("%d 件消えました（1 件のはず）", n)
	}
	rows := e.locations("2026-09").Rows
	if len(rows) != 1 {
		t.Fatalf("打刻の記録まで消えています: %d 件", len(rows))
	}
	if rows[0].Lat != nil || !rows[0].Purged {
		t.Fatalf("位置が消えていません: %+v", rows[0])
	}
	// 何度動かしても結果は同じ
	if n, err := e.svc.PurgeLocations(e.ctx); err != nil || n != 0 {
		t.Fatalf("2 回目で %d 件消えました（0 件のはず）", n)
	}
}

// 正しくない位置は断る。
func TestGPSInvalidPositionRefused(t *testing.T) {
	e := newTEnv(t)
	e.at("2026-09-07 09:00")
	e.enableGPS(false, 90)
	_, err := e.punchGPS(attendance.PunchIn, &attendance.GPSInput{
		Status: attendance.GPSOK, Lat: f(120), Lng: f(139.7)})
	if fieldError(t, err, "gps") == "" {
		t.Fatalf("緯度が範囲の外の打刻は断られるはずが %v", err)
	}
}
