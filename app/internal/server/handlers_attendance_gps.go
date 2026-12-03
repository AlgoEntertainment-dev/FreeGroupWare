package server

import (
	"net/http"

	"gyomu/app/internal/httpx"
	"gyomu/app/internal/rbac"
)

// GPS 打刻の口。
//
// 位置情報は勤怠の記録の一部だが、見るには別の権限（attendance.location:read）が要る。
// 勤務表・一覧・CSV・Excel には入れない（この口だけで返す）。

// handleAttendanceLocations は打刻の位置情報を返す。
func (s *Server) handleAttendanceLocations(w http.ResponseWriter, r *http.Request) error {
	empID, err := attendanceEmployeeParam(r)
	if err != nil {
		return err
	}
	vis, err := s.visibilityFor(r.Context(), rbac.PermAttendanceLocation)
	if err != nil {
		return err
	}
	v, err := s.attendance.PunchLocations(r.Context(), vis, empID, r.URL.Query().Get("period"))
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"view": v})
	return nil
}
