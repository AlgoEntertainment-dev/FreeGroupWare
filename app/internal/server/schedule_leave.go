package server

import (
	"net/http"

	"gyomu/app/internal/leave"
	"gyomu/app/internal/modules"
	"gyomu/app/internal/schedule"
)

// scheduleLeave は、予定の一覧（GET /api/schedule/events）に重ねて出す承認済みの休暇を返す
// （open-issues P3-9 休暇と予定の連動）。予定とは別の欄（leave）で返し、予定を扱う画面
// （部屋・車の予約、予定のダイアログ）には混ぜない。予定の画面からは変えられない。
//
//   - 休暇管理を使っていなければ出さない（スケジューラを使っていなければ、予定の一覧そのものが遮断される）
//   - 部屋・車の予約の一覧には出さない
//   - だれの休暇を出すかは、予定の一覧と同じ条件（その人・部署のみんな・全員）で決める
//   - 本人以外には「休暇」と午前・午後だけを返す（種類・理由・申請の番号は JSON に入れない。leave.ScheduleDays）
//   - 休暇の表から毎回組み立てる（写しの行を持たないため、承認・取消がすぐに反映され、二重にもならない）
func (s *Server) scheduleLeave(r *http.Request, f schedule.Filter) ([]leave.ScheduleDay, error) {
	none := []leave.ScheduleDay{}
	if f.RoomID > 0 || f.RoomsOnly || f.VehicleID > 0 || f.VehiclesOnly {
		return none, nil
	}
	ctx := r.Context()
	on, err := modules.IsEnabled(ctx, s.db.Read(), modules.Leave)
	if err != nil || !on {
		return none, err
	}
	var viewer *int64
	if p := principalFrom(ctx); p != nil {
		viewer = p.EmployeeID
	}
	days, err := s.leave.ScheduleDays(ctx, leave.ScheduleFilter{
		From: f.From, To: f.To, EmployeeID: f.EmployeeID, DepartmentID: f.DepartmentID, ViewerEmployeeID: viewer,
	})
	if err != nil || len(f.AlsoEmployees) == 0 {
		return days, err
	}
	// 予定を任せてくれた人（わたしの予定に行を出す人）の休暇も、その人の行に出す（本人以外と同じく「休暇」と午前・午後だけ）
	for _, id := range f.AlsoEmployees {
		more, err := s.leave.ScheduleDays(ctx, leave.ScheduleFilter{From: f.From, To: f.To, EmployeeID: id, ViewerEmployeeID: viewer})
		if err != nil {
			return nil, err
		}
		days = append(days, more...)
	}
	return days, nil
}
