package leave

import (
	"context"
	"fmt"
	"strings"
	"time"

	"gyomu/app/internal/biz"
)

// ---------------------------------------------------------------------------
// 予定の画面に重ねて出す休暇（open-issues P3-9「休暇と予定の連動」）
// ---------------------------------------------------------------------------
//
// 方針
//   - 承認済みの休暇だけを、申請が対象とする日（leave_request_day）ごとに出す。
//     承認待ち・差戻し・却下・取下げ・取消は出さない
//   - 予定の表（schedule_event）へ写しの行を作らず、見るたびに休暇の表から組み立てる。
//     承認・取消はすぐに反映され、差戻し後の申請し直し・承認の受け口の呼び直し・同時に見る人がいても二重にならない
//   - 本人以外には「休暇」と午前・午後の別だけを返す。休暇の種類・理由・承認のコメント・申請の番号・残りの日数は、
//     本人以外の分は DB から読みもしない（JSON に項目ごと含めない）
//   - だれの休暇を出すか（その人・部署・全員）は、予定の一覧の範囲に合わせる（呼び出し側が同じ条件を渡す）。
//     モジュールの有効・無効も呼び出し側で確かめる

// ScheduleFilter は、予定の画面に重ねて出す休暇の条件。
type ScheduleFilter struct {
	// From・To は日付（日本時間。To を含む）
	From, To string
	// EmployeeID が 0 でなければ、その人の休暇だけ（DepartmentID より優先する。予定の一覧と同じ）
	EmployeeID int64
	// DepartmentID が 0 でなければ、その部署の人の休暇だけ。どちらも 0 なら全員
	DepartmentID int64
	// ViewerEmployeeID は見る人の社員 ID（社員とひも付いていなければ nil）。本人の休暇にだけ種類と申請の番号を入れる
	ViewerEmployeeID *int64
}

// ScheduleDay は、予定の画面に出す承認済みの休暇の 1 日分（予定の画面からは変えられない）。
type ScheduleDay struct {
	// Key は画面の並びの識別子（社員・日・取り方から作る。申請の番号は含めない）
	Key          string `json:"key"`
	EmployeeID   int64  `json:"employee_id"`
	EmployeeName string `json:"employee_name"`
	Date         string `json:"date"`
	// Unit は full（1 日）/ am（午前）/ pm（午後）
	Unit string `json:"unit"`
	// Label は「休暇」「休暇（午前）」「休暇（午後）」
	Label string `json:"label"`
	// Own は、見る人本人の休暇なら true
	Own bool `json:"own"`
	// TypeName・RequestID は本人の休暇にだけ入れる（本人以外への JSON には項目ごと含めない）
	TypeName  string `json:"type_name,omitempty"`
	RequestID int64  `json:"request_id,omitempty"`
}

// scheduleLabel は予定の画面に出す休暇の表示。
func scheduleLabel(unit string) string {
	switch unit {
	case "am":
		return "休暇（午前）"
	case "pm":
		return "休暇（午後）"
	}
	return "休暇"
}

// ScheduleDays は、期間にかかる承認済みの休暇を、社員・日ごとに返す（日付・社員番号・1 日→午前→午後の順）。
// 同じ人の同じ日は、1 日の休暇があればそれだけ、半休は午前・午後それぞれ 1 件までにする（二重に出さない）。
func (s *Service) ScheduleDays(ctx context.Context, f ScheduleFilter) ([]ScheduleDay, error) {
	from, ok1 := parseDate(f.From)
	to, ok2 := parseDate(f.To)
	if !ok1 || !ok2 || to.Before(from) {
		return nil, biz.InvalidField("from", "期間の指定が正しくありません。")
	}
	if to.Sub(from) > 62*24*time.Hour {
		return nil, biz.InvalidField("to", "一度に表示できるのは 2 か月までです。")
	}
	var viewer int64 // 社員 ID は 1 から。0 はだれにも当たらない
	if f.ViewerEmployeeID != nil {
		viewer = *f.ViewerEmployeeID
	}
	where := []string{"r.status = 'approved'", "d.day BETWEEN ? AND ?", "e.deleted_at IS NULL"}
	args := []any{viewer, viewer, f.From, f.To}
	switch {
	case f.EmployeeID > 0:
		where = append(where, "r.employee_id = ?")
		args = append(args, f.EmployeeID)
	case f.DepartmentID > 0:
		where = append(where, "e.department_id = ?")
		args = append(args, f.DepartmentID)
	}
	// 本人以外の分は、申請の番号と休暇の種類を読まない（CASE で 0・空にする）。理由・承認のコメント・残りは読まない
	rows, err := s.db.Read().QueryContext(ctx, `
        SELECT d.day, r.employee_id, e.last_name || ' ' || e.first_name, r.unit,
               CASE WHEN r.employee_id = ? THEN r.id ELSE 0 END,
               CASE WHEN r.employee_id = ? THEN t.name ELSE '' END
        FROM leave_request_day d
        JOIN leave_request r ON r.id = d.request_id
        JOIN employee e ON e.id = r.employee_id
        JOIN leave_type t ON t.id = r.leave_type_id
        WHERE `+strings.Join(where, " AND ")+`
        ORDER BY d.day, e.employee_no, e.id, CASE r.unit WHEN 'full' THEN 0 WHEN 'am' THEN 1 ELSE 2 END, r.id`, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	type personDay struct {
		employee int64
		day      string
	}
	shown := map[personDay]map[string]bool{} // その人のその日に出した取り方
	out := []ScheduleDay{}
	for rows.Next() {
		var d ScheduleDay
		if err := rows.Scan(&d.Date, &d.EmployeeID, &d.EmployeeName, &d.Unit, &d.RequestID, &d.TypeName); err != nil {
			return nil, err
		}
		k := personDay{d.EmployeeID, d.Date}
		if shown[k]["full"] || shown[k][d.Unit] {
			continue
		}
		if shown[k] == nil {
			shown[k] = map[string]bool{}
		}
		shown[k][d.Unit] = true
		d.Own = viewer != 0 && d.EmployeeID == viewer
		if !d.Own {
			d.RequestID, d.TypeName = 0, ""
		}
		d.Key = fmt.Sprintf("leave-%d-%s-%s", d.EmployeeID, d.Date, d.Unit)
		d.Label = scheduleLabel(d.Unit)
		out = append(out, d)
	}
	return out, rows.Err()
}
