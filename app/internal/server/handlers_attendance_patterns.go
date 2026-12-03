package server

import (
	"net/http"
	"strconv"
	"strings"

	"gyomu/app/internal/attendance"
	"gyomu/app/internal/httpx"
	"gyomu/app/internal/rbac"
)

// 勤務の型（社員ごとの勤務の設定）の画面の口。
//
// 型の中身・会社と雇用区分の割り当ては会社全体のことのため、勤怠の設定の権限を「全社」の範囲で持つ人だけが変えられる
// （範囲が部署までの人は、部署・社員の割り当てとシフトだけ。判断は attendance のサービスで行う）。
// どの型が使われたかは、勤怠を見る権限の範囲で見られる（本人は自分の分）。

// canChangeWorkSystem は、確定した変形労働時間制の対象期間を変えてよい人か。
func canChangeWorkSystem(r *http.Request) bool {
	return principalFrom(r.Context()).Has(rbac.PermAttendanceWorkSystem)
}

// attendanceEmployeeParam は employee_id の指定を読む（省略できない口で使う）。
func attendanceEmployeeParam(r *http.Request) (int64, error) {
	id, err := strconv.ParseInt(strings.TrimSpace(r.URL.Query().Get("employee_id")), 10, 64)
	if err != nil || id <= 0 {
		return 0, httpx.BadRequest("社員の指定が正しくありません。", "一覧から社員を選んでください。")
	}
	return id, nil
}

func (s *Server) handleAttendancePatterns(w http.ResponseWriter, r *http.Request) error {
	vis, err := s.visibilityFor(r.Context(), rbac.PermAttendanceSetting)
	if err != nil {
		return err
	}
	v, err := s.attendance.PatternsView(r.Context(), vis)
	if err != nil {
		return err
	}
	v.CanChangeWorkSystem = canChangeWorkSystem(r)
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"view": v})
	return nil
}

// ---------------------------------------------------------------------------
// 清算期間・対象期間（フレックス・変形労働時間制）
// ---------------------------------------------------------------------------

func (s *Server) handleWorkSystemPeriods(w http.ResponseWriter, r *http.Request) error {
	id, err := strconv.ParseInt(strings.TrimSpace(r.URL.Query().Get("pattern_id")), 10, 64)
	if err != nil || id <= 0 {
		return httpx.BadRequest("勤務の型の指定が正しくありません。", "一覧から勤務の型を選んでください。")
	}
	vis, err := s.visibilityFor(r.Context(), rbac.PermAttendanceSetting)
	if err != nil {
		return err
	}
	v, err := s.attendance.SystemPeriods(r.Context(), vis, id)
	if err != nil {
		return err
	}
	v.CanChange = canChangeWorkSystem(r)
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"view": v})
	return nil
}

func (s *Server) handleSaveWorkSystemPeriod(w http.ResponseWriter, r *http.Request) error {
	var req attendance.SystemPeriodInput
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	vis, err := s.visibilityFor(r.Context(), rbac.PermAttendanceSetting)
	if err != nil {
		return err
	}
	var id int64
	if raw := strings.TrimSpace(r.URL.Query().Get("id")); raw != "" {
		if id, err = strconv.ParseInt(raw, 10, 64); err != nil || id <= 0 {
			return httpx.BadRequest("期間の指定が正しくありません。", "一覧から期間を選んでください。")
		}
	}
	res, err := s.attendance.SaveSystemPeriod(r.Context(), vis, canChangeWorkSystem(r), id, req, bizActor(r))
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, res)
	return nil
}

type periodReasonReq struct {
	Reason string `json:"reason"`
}

func (s *Server) handleCheckWorkSystemPeriod(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	vis, err := s.visibilityFor(r.Context(), rbac.PermAttendanceSetting)
	if err != nil {
		return err
	}
	rows, err := s.attendance.SystemPeriodPlanCheck(r.Context(), vis, id)
	if err != nil {
		return err
	}
	events, err := s.attendance.SystemPeriodEvents(r.Context(), vis, id)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"rows": rows, "events": events,
		"interpretation": attendance.VariableInterpretationNote})
	return nil
}

func (s *Server) handleFixWorkSystemPeriod(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	var req periodReasonReq
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	vis, err := s.visibilityFor(r.Context(), rbac.PermAttendanceSetting)
	if err != nil {
		return err
	}
	res, err := s.attendance.FixSystemPeriod(r.Context(), vis, canChangeWorkSystem(r), id, req.Reason, bizActor(r))
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, res)
	return nil
}

func (s *Server) handleCancelWorkSystemPeriod(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	var req periodReasonReq
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	vis, err := s.visibilityFor(r.Context(), rbac.PermAttendanceSetting)
	if err != nil {
		return err
	}
	res, err := s.attendance.CancelSystemPeriodFix(r.Context(), vis, canChangeWorkSystem(r), id, req.Reason, bizActor(r))
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, res)
	return nil
}

func (s *Server) handleCreateAttendancePattern(w http.ResponseWriter, r *http.Request) error {
	var req attendance.PatternInput
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	vis, err := s.visibilityFor(r.Context(), rbac.PermAttendanceSetting)
	if err != nil {
		return err
	}
	res, err := s.attendance.CreatePattern(r.Context(), vis, req, bizActor(r))
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusCreated, res)
	return nil
}

func (s *Server) handleAddAttendancePatternVersion(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	var req attendance.PatternInput
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	vis, err := s.visibilityFor(r.Context(), rbac.PermAttendanceSetting)
	if err != nil {
		return err
	}
	res, err := s.attendance.AddPatternVersion(r.Context(), vis, canChangeWorkSystem(r), id, req, bizActor(r))
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, res)
	return nil
}

func (s *Server) handleUpdateAttendancePattern(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	var req attendance.PatternMetaInput
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	vis, err := s.visibilityFor(r.Context(), rbac.PermAttendanceSetting)
	if err != nil {
		return err
	}
	if err := s.attendance.UpdatePattern(r.Context(), vis, id, req, bizActor(r)); err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"message": "勤務の型を保存しました。"})
	return nil
}

func (s *Server) handleAddAttendanceAssignment(w http.ResponseWriter, r *http.Request) error {
	var req attendance.AssignmentInput
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	vis, err := s.visibilityFor(r.Context(), rbac.PermAttendanceSetting)
	if err != nil {
		return err
	}
	res, err := s.attendance.AddAssignment(r.Context(), vis, req, bizActor(r))
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusCreated, res)
	return nil
}

type assignmentEndReq struct {
	EffectiveTo string `json:"effective_to"`
	Version     int    `json:"version"`
}

func (s *Server) handleEndAttendanceAssignment(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	var req assignmentEndReq
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	vis, err := s.visibilityFor(r.Context(), rbac.PermAttendanceSetting)
	if err != nil {
		return err
	}
	if err := s.attendance.EndAssignment(r.Context(), vis, id, req.EffectiveTo, req.Version, bizActor(r)); err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"message": "割り当ての期間を変えました。"})
	return nil
}

func (s *Server) handleDeleteAttendanceAssignment(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	vis, err := s.visibilityFor(r.Context(), rbac.PermAttendanceSetting)
	if err != nil {
		return err
	}
	if err := s.attendance.DeleteAssignment(r.Context(), vis, id, bizActor(r)); err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"message": "割り当てを消しました。"})
	return nil
}

// handleAttendancePatternFor は、社員のその日に使う勤務の型と出どころを返す（本人は自分の分）。
func (s *Server) handleAttendancePatternFor(w http.ResponseWriter, r *http.Request) error {
	empID, isSelf, err := s.targetEmployeeID(r, rbac.PermAttendanceRead)
	if err != nil {
		return err
	}
	v, err := s.attendance.PatternFor(r.Context(), empID, dateParam(r, "date"))
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"view": v, "is_self": isSelf})
	return nil
}

func (s *Server) handleAttendanceShifts(w http.ResponseWriter, r *http.Request) error {
	empID, err := attendanceEmployeeParam(r)
	if err != nil {
		return err
	}
	vis, err := s.visibilityFor(r.Context(), rbac.PermAttendanceSetting)
	if err != nil {
		return err
	}
	v, err := s.attendance.ShiftsMonth(r.Context(), vis, empID, r.URL.Query().Get("period"))
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"view": v})
	return nil
}

func (s *Server) handleSaveAttendanceShifts(w http.ResponseWriter, r *http.Request) error {
	var req attendance.ShiftSaveInput
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	vis, err := s.visibilityFor(r.Context(), rbac.PermAttendanceSetting)
	if err != nil {
		return err
	}
	msg, err := s.attendance.SaveShifts(r.Context(), vis, canChangeWorkSystem(r), req, bizActor(r))
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"message": msg})
	return nil
}

// handleAttendancePending は、設定の変更が反映されていない日（前と後の値つき）を返す。
func (s *Server) handleAttendancePending(w http.ResponseWriter, r *http.Request) error {
	vis, err := s.visibilityFor(r.Context(), rbac.PermAttendanceSetting)
	if err != nil {
		return err
	}
	in := attendance.PendingInput{From: dateParam(r, "from"), To: dateParam(r, "to")}
	if raw := strings.TrimSpace(r.URL.Query().Get("employee_id")); raw != "" {
		id, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || id <= 0 {
			return httpx.BadRequest("社員の指定が正しくありません。", "一覧から社員を選んでください。")
		}
		in.EmployeeIDs = []int64{id}
	}
	v, err := s.attendance.Pending(r.Context(), vis, in)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, v)
	return nil
}

type pendingApplyReq struct {
	EmployeeIDs []int64 `json:"employee_ids"`
	From        string  `json:"from"`
	To          string  `json:"to"`
}

func (s *Server) handleApplyAttendancePending(w http.ResponseWriter, r *http.Request) error {
	var req pendingApplyReq
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	vis, err := s.visibilityFor(r.Context(), rbac.PermAttendanceSetting)
	if err != nil {
		return err
	}
	res, err := s.attendance.ApplyPending(r.Context(), vis,
		attendance.PendingInput{EmployeeIDs: req.EmployeeIDs, From: strings.TrimSpace(req.From), To: strings.TrimSpace(req.To)}, bizActor(r))
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, res)
	return nil
}
