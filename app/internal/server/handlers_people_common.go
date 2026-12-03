package server

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"strconv"

	"gyomu/app/internal/attendance"
	"gyomu/app/internal/biz"
	"gyomu/app/internal/httpx"
	"gyomu/app/internal/leave"
	"gyomu/app/internal/modules"
	"gyomu/app/internal/netguard"
	"gyomu/app/internal/rbac"
	"gyomu/app/internal/timeutil"
)

// peopleDashboard は、ホーム画面に出す勤怠・休暇の要点を返す（見られる権限・使っている機能の分だけ）。
func (s *Server) peopleDashboard(ctx context.Context, p *rbac.Principal) map[string]any {
	out := map[string]any{}
	enabled, err := modules.EnabledSet(ctx, s.db.Read())
	if err != nil {
		return out
	}
	if enabled[modules.Attendance] && p.Has(rbac.PermAttendanceRead) {
		out["attendance"] = true
		if p.EmployeeID == nil {
			out["attendance_unlinked"] = true
		}
		// 部署・全社を見られる人には、いま勤務中の人数と、確認が必要な人数を出す
		if scope, ok := p.Can(rbac.PermAttendanceRead); ok && scope != rbac.ScopeSelf {
			if vis, err := p.Resolve(ctx, s.db.Read(), scope); err == nil {
				if team, err := s.attendance.Team(ctx, vis, ""); err == nil {
					working, warn, incomplete := 0, 0, 0
					for _, r := range team.Rows {
						if r.TodayState == "working" || r.TodayState == "on_break" {
							working++
						}
						if r.WarningLevel == attendance.LevelExceeded || r.WarningLevel == attendance.LevelCaution {
							warn++
						}
						incomplete += r.Summary.IncompleteDays
					}
					out["team_total"] = len(team.Rows)
					out["team_working"] = working
					out["team_warnings"] = warn
					out["team_incomplete_days"] = incomplete
					// 未対応の労働時間制では時間外などを計算しないため、「確認が必要な人」の数も出せない（ホームで数の代わりに説明を出す）
					out["team_calc_supported"] = team.Calculation.Supported
				}
			}
		}
	}
	if enabled[modules.Leave] && p.Has(rbac.PermLeaveRead) {
		out["leave"] = true
		if p.EmployeeID != nil {
			if bs, err := s.leave.Balances(ctx, *p.EmployeeID); err == nil {
				for _, b := range bs {
					if b.TypeCode == leave.CodeAnnual {
						out["leave_remaining_milli"] = b.RemainingMilli
						out["leave_pending_milli"] = b.PendingMilli
						out["leave_next_expiry_on"] = b.NextExpiryOn
						out["leave_next_expiry_milli"] = b.NextExpiryMilli
					}
				}
			}
		}
		if p.Has(rbac.PermLeaveManage) {
			if vis, err := s.visibilityFor(ctx, rbac.PermLeaveManage); err == nil {
				if pv, err := s.leave.Proposals(ctx, vis); err == nil {
					out["leave_proposals"] = len(pv.Items)
				}
				if items, err := s.leave.Mandatory(ctx, vis); err == nil {
					n := 0
					for _, it := range items {
						if it.Level == "caution" || it.Level == "exceeded" {
							n++
						}
					}
					out["leave_mandatory_alerts"] = n
				}
			}
		}
	}
	return out
}

// ---------------------------------------------------------------------------
// 勤怠・休暇・予定・掲示板の画面で共通に使う処理
// ---------------------------------------------------------------------------

// bizActor は操作した人の情報（作成者・監査ログ用）を組み立てる。
func bizActor(r *http.Request) biz.Actor {
	a := biz.Actor{
		IP:        netguard.RemoteIP(r),
		UserAgent: r.UserAgent(),
		RequestID: httpx.RequestIDFrom(r.Context()),
	}
	if p := principalFrom(r.Context()); p != nil {
		a.UserID, a.LoginID = p.UserID, p.LoginID
	}
	return a
}

// errNoEmployee は、社員とひも付いていないユーザーが本人の記録（勤怠・休暇・経費など）を扱おうとしたときのエラー。
func errNoEmployee() error {
	return &httpx.APIError{
		Status: http.StatusConflict, Code: "no_employee",
		Message: "このユーザーは社員とひも付いていないため、本人の勤怠・休暇・経費などを記録したり表示したりできません。",
		Remedy:  "管理者に「ユーザー」の画面で、社員とのひも付けを依頼してください。",
	}
}

// selfEmployeeID は本人の社員 ID を返す。
func selfEmployeeID(p *rbac.Principal) (int64, error) {
	if p == nil || p.EmployeeID == nil {
		return 0, errNoEmployee()
	}
	return *p.EmployeeID, nil
}

// visibilityFor は権限のスコープ（自分・部署・全社）を絞り込み条件に直す。
func (s *Server) visibilityFor(ctx context.Context, perm string) (rbac.Visibility, error) {
	p := principalFrom(ctx)
	if p == nil {
		return rbac.Visibility{}, httpx.Unauthorized()
	}
	scope, err := p.Require(perm)
	if err != nil {
		return rbac.Visibility{}, err
	}
	return p.Resolve(ctx, s.db.Read(), scope)
}

// employeeInScope は、社員がその権限の範囲に入るかを確かめる。
// 範囲外の社員は「見つからない」として扱い、存在も知らせない。
func (s *Server) employeeInScope(ctx context.Context, perm string, employeeID int64) error {
	vis, err := s.visibilityFor(ctx, perm)
	if err != nil {
		return err
	}
	var dept sql.NullInt64
	err = s.db.Read().QueryRowContext(ctx,
		`SELECT department_id FROM employee WHERE id = ? AND deleted_at IS NULL`, employeeID).Scan(&dept)
	if errors.Is(err, sql.ErrNoRows) {
		return httpx.NotFound("社員")
	}
	if err != nil {
		return err
	}
	var dp *int64
	if dept.Valid {
		v := dept.Int64
		dp = &v
	}
	if !vis.AllowsEmployee(employeeID, dp) {
		return httpx.NotFound("社員")
	}
	return nil
}

// targetEmployeeID は、クエリの employee_id（無ければ本人）を、権限の範囲を確かめて返す。
// isSelf は本人の分かどうか。
func (s *Server) targetEmployeeID(r *http.Request, perm string) (id int64, isSelf bool, err error) {
	p := principalFrom(r.Context())
	raw := r.URL.Query().Get("employee_id")
	if raw == "" || (p != nil && p.EmployeeID != nil && raw == strconv.FormatInt(*p.EmployeeID, 10)) {
		id, err = selfEmployeeID(p)
		return id, true, err
	}
	id, err = strconv.ParseInt(raw, 10, 64)
	if err != nil || id <= 0 {
		return 0, false, httpx.BadRequest("社員の指定が正しくありません。", "一覧から選び直してください。")
	}
	if err := s.employeeInScope(r.Context(), perm, id); err != nil {
		return 0, false, err
	}
	return id, false, nil
}

// todayDate は日本時間の今日の日付（YYYY-MM-DD）。
func todayDate() string { return timeutil.Today(timeutil.JST) }

// hm は分を「7:30」の形にする（勤務表の出力用）。
func hm(minutes int) string {
	sign := ""
	if minutes < 0 {
		sign, minutes = "-", -minutes
	}
	return fmt.Sprintf("%s%d:%02d", sign, minutes/60, minutes%60)
}
