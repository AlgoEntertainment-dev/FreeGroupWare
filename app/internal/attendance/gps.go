package attendance

import (
	"context"
	"database/sql"
	"fmt"
	"math"
	"strings"
	"time"

	"gyomu/app/internal/biz"
	"gyomu/app/internal/rbac"
	"gyomu/app/internal/store"
	"gyomu/app/internal/timeutil"
)

// ---------------------------------------------------------------------------
// GPS 打刻（打刻したときの位置）。
// ---------------------------------------------------------------------------
//
// 決め（利用者（提供者）の依頼 §11）
//   - 既定は無効。会社が有効にしたときだけ使える
//   - 従業員には、何のために・何を取るのかを打刻の画面で示す
//   - 取るのは「打刻した時点の位置」だけ。常に追う仕組みは作らない
//   - 緯度・経度・精度・端末が位置を取った時刻を残す
//   - 許可しなくても打刻できるかは会社の設定で決める
//   - 取れなかった理由を分けて残す（拒否・取得できない・時間切れ・端末が対応していない）
//   - 位置を見るには別の権限（attendance.location:read）
//   - 保存する日数を決め、過ぎたら自動で消す
//   - CSV・API には勝手に入れない
//   - 位置の偽りを完全に防げるとは書かない
//
// 個人情報保護法の一般原則（個人情報保護委員会ガイドライン。legal-digest-2026-09.md H-1・H-2）
//   - 位置情報は、continuously ためると特定の個人を識別できるようになり得る（個人関連情報の事例）
//   - 取得の利用目的はできる限り特定する（法17条1項）。従業員の個人情報も同じ
//   - 従業者に対する必要かつ適切な監督（法24条）
//
// GPS 打刻そのものに当てた公式の Q&A・ガイダンスは、今回の調査では見つからなかった（H-3＝不明）。
// そのため、この製品では「会社が目的を決めて従業員に示す」ことを画面で促すだけにし、
// 法的な当てはめ（同意が必須かなど）は断定しない。

// 位置の取得の結果（attendance_punch.gps_status）。
const (
	GPSNone        = ""            // 会社が使っていない
	GPSOK          = "ok"          // 取れた
	GPSDenied      = "denied"      // 許可されなかった（端末・ブラウザの設定）
	GPSUnavailable = "unavailable" // 取得できなかった（電波・機器の状態）
	GPSTimeout     = "timeout"     // 時間切れ
	GPSUnsupported = "unsupported" // 端末・ブラウザが位置情報に対応していない
	GPSOff         = "off"         // 会社の設定で無効
	GPSSkipped     = "skipped"     // 従業員が使わなかった
)

var gpsStatusLabels = map[string]string{
	GPSOK: "取得しました", GPSDenied: "許可されませんでした", GPSUnavailable: "取得できませんでした（電波・機器の状態）",
	GPSTimeout: "時間内に取得できませんでした", GPSUnsupported: "この端末・ブラウザは位置情報に対応していません",
	GPSOff: "会社の設定で使っていません", GPSSkipped: "使わずに打刻しました", GPSNone: "記録なし",
}

// GPSStatusLabel は位置の取得の結果の表示名。
func GPSStatusLabel(s string) string {
	if l, ok := gpsStatusLabels[s]; ok {
		return l
	}
	return s
}

// GPSSpoofNote は、位置の偽りについての説明（「完全に防げる」とは書かない）。
const GPSSpoofNote = "記録するのは、打刻したときに端末が返した位置です。端末の設定やアプリによって、実際とは違う位置が返ることがあります。" +
	"このシステムでは、位置の偽りを見分けたり、完全に防いだりすることはできません。位置情報だけで勤務の有無を判断しないでください。"

// GPSDefaultPurpose は、会社が目的を書いていないときに従業員へ示す文。
const GPSDefaultPurpose = "打刻した場所を勤怠の記録として残すためです。"

// GPSSettings は GPS 打刻の会社の設定。
type GPSSettings struct {
	Enabled bool `json:"enabled"`
	// Required は、位置情報を許可しない人の打刻を断るか（既定は false ＝ 許可しなくても打刻できる）
	Required bool `json:"required"`
	// RetentionDays は位置を残す日数（過ぎたら自動で消す。打刻そのものは残す）
	RetentionDays int    `json:"retention_days"`
	Purpose       string `json:"purpose"`
}

// GPSNotice は、打刻の画面で従業員に示す説明。
type GPSNotice struct {
	Enabled  bool   `json:"enabled"`
	Required bool   `json:"required"`
	Purpose  string `json:"purpose"`
	// Collect は取得する内容
	Collect string `json:"collect"`
	// Retention は保存する期間の説明
	Retention string `json:"retention"`
	// WhoCanSee は見られる人の説明
	WhoCanSee string `json:"who_can_see"`
	// IfDenied は許可しなかったときの説明
	IfDenied  string `json:"if_denied"`
	SpoofNote string `json:"spoof_note"`
}

// gpsNotice は打刻の画面に出す説明を作る。
func gpsNotice(g GPSSettings) GPSNotice {
	n := GPSNotice{Enabled: g.Enabled, Required: g.Required, Purpose: g.Purpose, SpoofNote: GPSSpoofNote,
		Collect:   "打刻を押した時点の緯度・経度・精度（おおよその誤差）と、端末が位置を取った時刻だけです。打刻の前後や勤務時間外に位置を取ることはありません。",
		WhoCanSee: "位置情報は、「打刻の位置情報を見る」権限を持つ人だけが見られます。CSV やほかの出力には入りません。",
		IfDenied:  "位置情報を許可しなくても、これまでどおり打刻できます。許可しなかったことだけを記録します。"}
	if n.Purpose == "" {
		n.Purpose = GPSDefaultPurpose
	}
	if g.Required {
		n.IfDenied = "この会社の設定では、位置情報を許可しないと打刻できません。許可できない事情があるときは、管理者に相談してください。"
	}
	n.Retention = fmt.Sprintf("位置情報は %d 日で自動的に消します（打刻の記録そのものは残ります）。", g.RetentionDays)
	return n
}

// GPSInput は打刻に添える位置（画面から送る）。
type GPSInput struct {
	Status string `json:"status"`
	// Lat・Lng・Accuracy は status が ok のときだけ使う
	Lat      *float64 `json:"lat"`
	Lng      *float64 `json:"lng"`
	Accuracy *float64 `json:"accuracy"`
	// At は端末が位置を取った時刻（端末の時計。打刻の時刻はサーバーの時計）
	At string `json:"at"`
}

// gpsRecord は保存する形。
type gpsRecord struct {
	status   string
	lat      any
	lng      any
	accuracy any
	at       any
	source   string
}

// resolveGPS は、会社の設定と画面から送られた位置から、保存する形を決める。
// 位置情報が要る設定で許可されなかったときは、打刻を断る。
func resolveGPS(g GPSSettings, in *GPSInput) (gpsRecord, error) {
	rec := gpsRecord{status: GPSNone}
	if !g.Enabled {
		if in != nil && in.Status != "" {
			rec.status = GPSOff
		}
		return rec, nil
	}
	if in == nil || in.Status == "" {
		rec.status = GPSSkipped
		if g.Required {
			return rec, gpsRequiredError(GPSSkipped)
		}
		return rec, nil
	}
	switch in.Status {
	case GPSOK:
		if in.Lat == nil || in.Lng == nil || math.Abs(*in.Lat) > 90 || math.Abs(*in.Lng) > 180 {
			return rec, biz.InvalidField("gps", "位置情報が正しくありません。もう一度打刻してください。")
		}
		rec.status, rec.lat, rec.lng, rec.source = GPSOK, *in.Lat, *in.Lng, "browser"
		if in.Accuracy != nil && *in.Accuracy >= 0 && *in.Accuracy < 1e7 {
			rec.accuracy = *in.Accuracy
		}
		if t, ok := parseInstant(strings.TrimSpace(in.At)); ok {
			rec.at = timeutil.Format(t)
		}
		return rec, nil
	case GPSDenied, GPSUnavailable, GPSTimeout, GPSUnsupported, GPSSkipped:
		rec.status, rec.source = in.Status, "browser"
		if g.Required {
			return rec, gpsRequiredError(in.Status)
		}
		return rec, nil
	}
	return rec, biz.InvalidField("gps", "位置情報の状態が正しくありません。")
}

// CodeGPSRequired は、位置情報が要る設定で位置を取れなかったこと。
const CodeGPSRequired = "gps_required"

func gpsRequiredError(status string) error {
	return biz.State(CodeGPSRequired,
		"この会社の設定では、位置情報を許可しないと打刻できません（"+GPSStatusLabel(status)+"）。",
		"端末・ブラウザの位置情報を許可してから、もう一度打刻してください。許可できない事情があるときは、管理者に相談してください。")
}

// ---------------------------------------------------------------------------
// 見る（権限が要る）
// ---------------------------------------------------------------------------

// PunchLocation は打刻 1 件の位置（権限のある人だけ）。
type PunchLocation struct {
	PunchID     int64    `json:"punch_id"`
	WorkDate    string   `json:"work_date"`
	Kind        string   `json:"kind"`
	KindLabel   string   `json:"kind_label"`
	PunchedAt   string   `json:"punched_at"`
	Status      string   `json:"status"`
	StatusLabel string   `json:"status_label"`
	Lat         *float64 `json:"lat"`
	Lng         *float64 `json:"lng"`
	Accuracy    *float64 `json:"accuracy"`
	At          string   `json:"at"`
	Purged      bool     `json:"purged"`
	MapURL      string   `json:"map_url"`
}

// PunchLocationView は、社員の 1 か月の打刻の位置。
type PunchLocationView struct {
	Employee  EmployeeRef     `json:"employee"`
	Period    Period          `json:"period"`
	Title     string          `json:"title"`
	Prev      string          `json:"prev"`
	Next      string          `json:"next"`
	Enabled   bool            `json:"enabled"`
	Retention int             `json:"retention_days"`
	Rows      []PunchLocation `json:"rows"`
	SpoofNote string          `json:"spoof_note"`
	Notice    string          `json:"notice"`
}

// PunchLocations は社員の 1 か月の打刻の位置を返す（「打刻の位置情報を見る」権限と、勤怠を見てよい範囲が要る）。
func (s *Service) PunchLocations(ctx context.Context, vis rbac.Visibility, employeeID int64, label string) (*PunchLocationView, error) {
	q := s.db.Read()
	emp, err := loadEmployee(ctx, q, employeeID)
	if err != nil {
		return nil, err
	}
	if !vis.AllowsEmployee(emp.ID, emp.DepartmentID) {
		return nil, rbac.ErrForbidden
	}
	st, err := loadSettings(ctx, q)
	if err != nil {
		return nil, err
	}
	if label == "" {
		label = PeriodOf(s.today(), st.ClosingDay).Label
	}
	p, err := PeriodByLabel(label, st.ClosingDay)
	if err != nil {
		return nil, err
	}
	v := &PunchLocationView{Employee: *emp, Period: p, Title: PeriodTitle(p), Prev: shiftLabel(p.Label, -1), Next: shiftLabel(p.Label, 1),
		Enabled: st.GPS.Enabled, Retention: st.GPS.RetentionDays, Rows: []PunchLocation{}, SpoofNote: GPSSpoofNote,
		Notice: "位置情報は勤怠の記録の一部です。目的の外で使わないでください（個人情報の保護に関する法律 第17条・第24条）。"}
	rows, err := q.QueryContext(ctx, `
        SELECT id, work_date, kind, punched_at, gps_status, gps_lat, gps_lng, gps_accuracy, COALESCE(gps_at, ''),
               gps_purged_at IS NOT NULL
        FROM attendance_punch WHERE employee_id = ? AND work_date BETWEEN ? AND ?
        ORDER BY punched_at, id`, emp.ID, p.From, p.To)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var l PunchLocation
		var lat, lng, acc sql.NullFloat64
		var purged int
		if err := rows.Scan(&l.PunchID, &l.WorkDate, &l.Kind, &l.PunchedAt, &l.Status, &lat, &lng, &acc, &l.At, &purged); err != nil {
			return nil, err
		}
		l.KindLabel, l.StatusLabel, l.Purged = PunchLabel(l.Kind), GPSStatusLabel(l.Status), purged == 1
		if lat.Valid && lng.Valid {
			a, b := lat.Float64, lng.Float64
			l.Lat, l.Lng = &a, &b
			l.MapURL = fmt.Sprintf("https://www.google.com/maps?q=%.6f,%.6f", a, b)
		}
		if acc.Valid {
			c := acc.Float64
			l.Accuracy = &c
		}
		v.Rows = append(v.Rows, l)
	}
	return v, rows.Err()
}

// ---------------------------------------------------------------------------
// 保存する日数を過ぎた位置を消す
// ---------------------------------------------------------------------------

// PurgeLocations は、会社が決めた日数を過ぎた打刻の位置を消す（打刻の記録そのものは残す）。
// 何度動いても結果は同じ。消した件数を返す。
func PurgeLocations(ctx context.Context, db *store.DB, now time.Time) (int, error) {
	st, err := loadSettings(ctx, db.Read())
	if err != nil {
		return 0, err
	}
	days := st.GPS.RetentionDays
	if days <= 0 {
		days = 1
	}
	cut := timeutil.Format(now.AddDate(0, 0, -days))
	res, err := db.Write().ExecContext(ctx, `
        UPDATE attendance_punch SET gps_lat = NULL, gps_lng = NULL, gps_accuracy = NULL, gps_at = NULL,
            gps_purged_at = ?
        WHERE gps_purged_at IS NULL AND punched_at < ? AND (gps_lat IS NOT NULL OR gps_lng IS NOT NULL)`,
		timeutil.Format(now), cut)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}

// PurgeLocations は Service からも呼べるようにする（試験・画面から）。
func (s *Service) PurgeLocations(ctx context.Context) (int, error) {
	return PurgeLocations(ctx, s.db, s.now())
}

// ---------------------------------------------------------------------------
// 打刻の入り口（将来の機器のため）
// ---------------------------------------------------------------------------

// PunchInput は打刻の入り口（打刻を受け取る道）。
//
// いまあるのは「画面から打刻」だけ。IC カードなどの機器は、対応する機器とドライバが要るため、
// この製品では用意していない（架空の対応機器は出さない）。将来足すときは、ここに登録し、
// attendance_punch.source に印を残す。
type PunchInput struct {
	Code string `json:"code"`
	Name string `json:"name"`
	// Available は、いま使えるか
	Available bool   `json:"available"`
	Note      string `json:"note"`
}

// PunchSourceWeb は画面からの打刻（attendance_punch.source）。
const PunchSourceWeb = "web"

var punchInputs = []PunchInput{
	{Code: PunchSourceWeb, Name: "画面から打刻", Available: true,
		Note: "パソコン・スマートフォンの画面の「出勤」「退勤」から打刻します。時刻は親機の時計で決まります。"},
}

// PunchInputs は使える打刻の入り口を返す（画面の説明に使う）。
func PunchInputs() []PunchInput { return append([]PunchInput(nil), punchInputs...) }

// PunchInputNote は、対応していない打刻の入り口についての説明（架空の対応機器を出さないため）。
const PunchInputNote = "いま使える打刻の方法は「画面から打刻」だけです。ICカード・指紋・顔認証などの機器による打刻は、" +
	"対応する機器とドライバが必要なため、この製品では用意していません（将来足せるように、打刻を受け取る道だけを作ってあります）。" +
	"対応機器を用意しているかのような表示はしません。"
