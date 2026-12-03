package server

// 勤怠と案件の作業時間の突き合わせの口（2026-09-25 の持ち主の指示 §4-⑧）。
//
// **読むだけ。**原価も勤怠も動かさない。
// 連携を使わない会社では断る（画面に無いだけでなく、口の側でも出さない）。

import (
	"net/http"

	"gyomu/app/internal/bizlink"
	"gyomu/app/internal/httpx"
	"gyomu/app/internal/modules"
	"gyomu/app/internal/rbac"
)

func (s *Server) handleAttendanceCompare(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	if err := s.requireIntegration(r, bizlink.AttendanceCost, "勤怠と案件の作業時間を突き合わせる"); err != nil {
		return err
	}
	// 勤怠を使っていない会社では、突き合わせるものが無い
	on, err := modules.IsEnabled(ctx, s.db.Read(), modules.Attendance)
	if err != nil {
		return err
	}
	if !on {
		return httpx.BadRequest("勤怠管理を使っていません。",
			"「使う機能の選択」で勤怠管理を使うようにすると、突き合わせられます。")
	}
	// 見られる社員の範囲は、作業の記録の一覧と同じ（部署の範囲・本人だけ）
	vis, err := s.visibilityFor(ctx, rbac.PermWorkLog)
	if err != nil {
		return err
	}
	from, to := dateParam(r, "from"), dateParam(r, "to")
	if from == "" || to == "" || to < from {
		return httpx.BadRequest("期間の指定が正しくありません。", "開始日と終了日を選び直してください。")
	}
	if opsShiftDate(from, 92) < to {
		return httpx.BadRequest("期間が長すぎます。", "92 日以内で選んでください。")
	}
	scope, args := vis.DepartmentFilter("e.department_id", "e.id")
	// 労務費は単価が分かってしまうので、単価を管理する権限のある人にだけ出す
	// （案件の原価の画面と同じ決まり）
	showAmounts := canSeeLaborAmounts(ctx)
	res, err := s.cost.CompareAttendance(ctx, scope, args, from, to, showAmounts)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, res)
	return nil
}
