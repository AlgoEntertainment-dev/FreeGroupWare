package server

import (
	"database/sql"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"gyomu/app/internal/attendance"
	"gyomu/app/internal/export"
	"gyomu/app/internal/httpx"
	"gyomu/app/internal/leave"
	"gyomu/app/internal/rbac"
	"gyomu/app/internal/timeutil"
)

// ---------------------------------------------------------------------------
// 国民の祝日（会社カレンダーへ入れるための一覧）
// ---------------------------------------------------------------------------

func (s *Server) handleNationalHolidays(w http.ResponseWriter, r *http.Request) error {
	year := queryInt(r, "year", timeutil.Now().In(timeutil.JST).Year())
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"year": year, "items": attendance.NationalHolidays(year),
		"years": attendance.HolidayYears(), "source": attendance.HolidaySource,
	})
	return nil
}

// ---------------------------------------------------------------------------
// 休暇の種類
// ---------------------------------------------------------------------------

func (s *Server) handleLeaveTypes(w http.ResponseWriter, r *http.Request) error {
	all := r.URL.Query().Get("all") == "1" && principalFrom(r.Context()).Has(rbac.PermLeaveManage)
	list, err := s.leave.Types(r.Context(), !all)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": list})
	return nil
}

type leaveTypeReq struct {
	Name        string `json:"name"`
	Paid        bool   `json:"paid"`
	UsesBalance bool   `json:"uses_balance"`
	AllowHalf   bool   `json:"allow_half"`
	SortOrder   int    `json:"sort_order"`
	IsActive    bool   `json:"is_active"`
	RequestKey  string `json:"request_key"`
}

func (s *Server) handleSaveLeaveType(w http.ResponseWriter, r *http.Request) error {
	var id int64
	if r.PathValue("id") != "" {
		v, err := pathID(r, "id")
		if err != nil {
			return err
		}
		id = v
	}
	var req leaveTypeReq
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	newID, err := s.leave.SaveType(r.Context(), leave.Type{ID: id, Name: req.Name, Paid: req.Paid,
		UsesBalance: req.UsesBalance, AllowHalf: req.AllowHalf, SortOrder: req.SortOrder, IsActive: req.IsActive,
		RequestKey: req.RequestKey}, bizActor(r))
	if err != nil {
		return err
	}
	status := http.StatusOK
	if id == 0 {
		status = http.StatusCreated
	}
	httpx.WriteJSON(w, status, createdBody(r.Context(), map[string]any{"id": newID, "message": "休暇の種類を保存しました。"}))
	return nil
}

// ---------------------------------------------------------------------------
// 本人（または見てよい範囲の社員）の休暇
// ---------------------------------------------------------------------------

// handleLeaveSummary は休暇の画面の内容（残り・申請・年5日）を返す。employee_id が無ければ本人。
func (s *Server) handleLeaveSummary(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	empID, isSelf, err := s.targetEmployeeID(r, rbac.PermLeaveRead)
	if err != nil {
		return err
	}
	emp, err := s.leave.Employee(ctx, empID)
	if err != nil {
		return err
	}
	balances, err := s.leave.Balances(ctx, empID)
	if err != nil {
		return err
	}
	requests, _, err := s.leave.List(ctx, leave.ListFilter{Vis: rbac.Visibility{All: true}, EmployeeID: empID, Limit: 100})
	if err != nil {
		return err
	}
	types, err := s.leave.Types(ctx, true)
	if err != nil {
		return err
	}
	id := empID
	mandatory, err := s.leave.Mandatory(ctx, rbac.Visibility{SelfOnly: true, EmployeeID: &id})
	if err != nil {
		return err
	}
	p := principalFrom(ctx)
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"employee": emp, "balances": balances, "requests": requests, "types": types, "mandatory": mandatory,
		"is_self":           isSelf,
		"can_request":       isSelf && p.Has(rbac.PermLeaveRequest),
		"can_manage":        p.Has(rbac.PermLeaveManage) && s.employeeInScope(ctx, rbac.PermLeaveManage, empID) == nil,
		"approval_required": s.leave.ApprovalRequired(ctx),
	})
	return nil
}

type leaveRequestReq struct {
	TypeID     int64  `json:"type_id"`
	StartDate  string `json:"start_date"`
	EndDate    string `json:"end_date"`
	Unit       string `json:"unit"`
	Reason     string `json:"reason"`
	RequestKey string `json:"request_key"`
}

func (q leaveRequestReq) input(emp int64) leave.RequestInput {
	return leave.RequestInput{EmployeeID: emp, TypeID: q.TypeID, StartDate: strings.TrimSpace(q.StartDate),
		EndDate: strings.TrimSpace(q.EndDate), Unit: q.Unit, Reason: q.Reason, RequestKey: q.RequestKey}
}

// handleLeavePreview は申請の前に、対象の日数と残りを返す（保存しない）。
func (s *Server) handleLeavePreview(w http.ResponseWriter, r *http.Request) error {
	var req leaveRequestReq
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	empID, err := selfEmployeeID(principalFrom(r.Context()))
	if err != nil {
		return err
	}
	pv, err := s.leave.Preview(r.Context(), req.input(empID))
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, pv)
	return nil
}

// handleCreateLeaveRequest は本人の休暇を申請する。
func (s *Server) handleCreateLeaveRequest(w http.ResponseWriter, r *http.Request) error {
	var req leaveRequestReq
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	empID, err := selfEmployeeID(principalFrom(r.Context()))
	if err != nil {
		return err
	}
	id, approved, err := s.leave.Submit(r.Context(), req.input(empID), bizActor(r))
	if err != nil {
		return err
	}
	msg := "休暇を申請しました。承認されると確定します。"
	if approved {
		msg = "休暇を登録しました。"
	}
	httpx.WriteJSON(w, http.StatusCreated, map[string]any{"id": id, "approved": approved, "message": msg})
	return nil
}

// handleListLeaveRequests は見てよい範囲の休暇の申請を返す。
func (s *Server) handleListLeaveRequests(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	vis, err := s.visibilityFor(ctx, rbac.PermLeaveRead)
	if err != nil {
		return err
	}
	pg := readPage(r)
	f := leave.ListFilter{Vis: vis, Status: r.URL.Query().Get("status"), From: dateParam(r, "from"), To: dateParam(r, "to"),
		Limit: pg.limit(), Offset: pg.offset()}
	// 並べ替えの指定（許可リストに無い項目は 422）。見てよい範囲（vis）は変えない
	if f.Sort, err = listSort(r, leave.RequestSort); err != nil {
		return err
	}
	if raw := r.URL.Query().Get("employee_id"); raw != "" {
		id, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || id <= 0 {
			return httpx.BadRequest("社員の指定が正しくありません。", "一覧から選び直してください。")
		}
		f.EmployeeID = id
	}
	list, total, err := s.leave.List(ctx, f)
	if err != nil {
		return err
	}
	writePage(w, list, total, pg)
	return nil
}

// leaveRequestAccess は申請を読み、本人の申請か、見てよい範囲の社員の申請かを確かめる。
func (s *Server) leaveRequestAccess(r *http.Request, id int64) (*leave.Request, bool, error) {
	ctx := r.Context()
	req, err := s.leave.Get(ctx, id)
	if err != nil {
		return nil, false, err
	}
	p := principalFrom(ctx)
	own := p.EmployeeID != nil && *p.EmployeeID == req.EmployeeID
	if !own {
		if err := s.employeeInScope(ctx, rbac.PermLeaveRead, req.EmployeeID); err != nil {
			return nil, false, httpx.NotFound("休暇の申請")
		}
	}
	return req, own, nil
}

// leaveRequestReadAccess は、休暇の申請を「見る」ときの確認（本人・見られる範囲の人に加えて、その申請の承認を頼まれた人）。
// 取下げ・取消など、変える操作は leaveRequestAccess を使う（承認を頼まれただけの人には許さない）。
func (s *Server) leaveRequestReadAccess(r *http.Request, id int64) (*leave.Request, bool, error) {
	req, own, err := s.leaveRequestAccess(r, id)
	if err == nil {
		return req, own, nil
	}
	ctx := r.Context()
	if !s.approvalReviewer(ctx, principalFrom(ctx), leave.TargetLeave, id) {
		return nil, false, err
	}
	req, gerr := s.leave.Get(ctx, id)
	if gerr != nil {
		return nil, false, err
	}
	return req, false, nil
}

func (s *Server) canCancelLeave(r *http.Request, req *leave.Request, own bool) bool {
	p := principalFrom(r.Context())
	if req.Status != "approved" {
		return false
	}
	if own && p.Has(rbac.PermLeaveRequest) {
		return true
	}
	return p.Has(rbac.PermLeaveManage) && s.employeeInScope(r.Context(), rbac.PermLeaveManage, req.EmployeeID) == nil
}

func (s *Server) handleGetLeaveRequest(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	req, own, err := s.leaveRequestReadAccess(r, id)
	if err != nil {
		return err
	}
	appr, _ := s.approval.Current(r.Context(), leave.TargetLeave, id)
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"request": req, "approval": appr, "is_own": own,
		"can_withdraw": own && req.Status == "pending",
		"can_cancel":   s.canCancelLeave(r, req, own),
	})
	return nil
}

func (s *Server) handleWithdrawLeaveRequest(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	_, own, err := s.leaveRequestAccess(r, id)
	if err != nil {
		return err
	}
	if !own {
		return httpx.Forbidden("申請した本人だけが取り下げられます。")
	}
	key, err := decodeRequestKey(w, r)
	if err != nil {
		return err
	}
	if _, err := s.actionOnce(r, key, "leave_withdraw", id, func() error {
		return s.leave.Withdraw(r.Context(), id, bizActor(r))
	}); err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"message": "申請を取り下げました。"})
	return nil
}

type leaveReasonReq struct {
	Reason string `json:"reason"`
	requestKeyReq
}

func (s *Server) handleCancelLeaveRequest(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	var body leaveReasonReq
	if err := httpx.DecodeJSON(w, r, &body); err != nil {
		return err
	}
	req, own, err := s.leaveRequestAccess(r, id)
	if err != nil {
		return err
	}
	if req.Status == "approved" && !s.canCancelLeave(r, req, own) {
		return httpx.Forbidden("")
	}
	if _, err := s.actionOnce(r, body.RequestKey, "leave_cancel", id, func() error {
		return s.leave.Cancel(r.Context(), id, body.Reason, bizActor(r))
	}); err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"message": "休暇を取り消しました。取得した日数は残りに戻りました。"})
	return nil
}

// ---------------------------------------------------------------------------
// 付与・提案・年5日・一覧・管理簿
// ---------------------------------------------------------------------------

func (s *Server) handleListLeaveGrants(w http.ResponseWriter, r *http.Request) error {
	empID, _, err := s.targetEmployeeID(r, rbac.PermLeaveRead)
	if err != nil {
		return err
	}
	list, err := s.leave.Grants(r.Context(), empID)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": list})
	return nil
}

type grantReq struct {
	EmployeeID          int64  `json:"employee_id"`
	TypeID              int64  `json:"type_id"`
	GrantedOn           string `json:"granted_on"`
	ExpiresOn           string `json:"expires_on"`
	DaysMilli           int    `json:"days_milli"`
	Basis               string `json:"basis"`
	Source              string `json:"source"`
	AttendanceConfirmed bool   `json:"attendance_confirmed"`
	RequestKey          string `json:"request_key"`
}

func (s *Server) handleCreateLeaveGrant(w http.ResponseWriter, r *http.Request) error {
	var req grantReq
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	if err := s.employeeInScope(r.Context(), rbac.PermLeaveManage, req.EmployeeID); err != nil {
		return err
	}
	id, err := s.leave.Grant(r.Context(), leave.GrantInput{
		EmployeeID: req.EmployeeID, TypeID: req.TypeID, GrantedOn: strings.TrimSpace(req.GrantedOn),
		ExpiresOn: strings.TrimSpace(req.ExpiresOn), DaysMilli: req.DaysMilli, Basis: req.Basis,
		Source: req.Source, AttendanceConfirmed: req.AttendanceConfirmed, RequestKey: req.RequestKey,
	}, bizActor(r))
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusCreated, createdBody(r.Context(), map[string]any{"id": id, "message": "付与しました。"}))
	return nil
}

func (s *Server) handleCancelLeaveGrant(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	var body leaveReasonReq
	if err := httpx.DecodeJSON(w, r, &body); err != nil {
		return err
	}
	var emp int64
	err = s.db.Read().QueryRowContext(ctx, `SELECT employee_id FROM leave_grant WHERE id = ?`, id).Scan(&emp)
	if errors.Is(err, sql.ErrNoRows) {
		return httpx.NotFound("付与")
	}
	if err != nil {
		return err
	}
	if err := s.employeeInScope(ctx, rbac.PermLeaveManage, emp); err != nil {
		return err
	}
	if _, err := s.actionOnce(r, body.RequestKey, "leave_grant_cancel", id, func() error {
		return s.leave.CancelGrant(ctx, id, body.Reason, bizActor(r))
	}); err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"message": "付与を取り消しました。"})
	return nil
}

func (s *Server) handleLeaveProposals(w http.ResponseWriter, r *http.Request) error {
	vis, err := s.visibilityFor(r.Context(), rbac.PermLeaveManage)
	if err != nil {
		return err
	}
	v, err := s.leave.Proposals(r.Context(), vis)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, v)
	return nil
}

func (s *Server) handleLeaveMandatory(w http.ResponseWriter, r *http.Request) error {
	vis, err := s.visibilityFor(r.Context(), rbac.PermLeaveRead)
	if err != nil {
		return err
	}
	items, err := s.leave.Mandatory(r.Context(), vis)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": items})
	return nil
}

func (s *Server) handleLeaveOverview(w http.ResponseWriter, r *http.Request) error {
	vis, err := s.visibilityFor(r.Context(), rbac.PermLeaveRead)
	if err != nil {
		return err
	}
	rows, err := s.leave.Overview(r.Context(), vis)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": rows})
	return nil
}

// handleExportLeaveLedger は年次有給休暇管理簿（基準日・日数・取得した日）を出力する。
func (s *Server) handleExportLeaveLedger(w http.ResponseWriter, r *http.Request) error {
	vis, err := s.visibilityFor(r.Context(), rbac.PermLeaveManage)
	if err != nil {
		return err
	}
	rows, err := s.leave.Ledger(r.Context(), vis)
	if err != nil {
		return err
	}
	today := timeutil.Today(timeutil.JST)
	t := export.Table{
		Name: "leave_ledger", Title: "年次有給休暇管理簿",
		Headers: []string{"社員番号", "氏名", "部署", "基準日", "付与日数", "使える期限", "取得した日（時季）", "取得日数", "残りの日数", "根拠・メモ", "状態"},
	}
	for _, row := range rows {
		status := "有効"
		switch {
		case row.Cancelled:
			status = "取消"
		case row.ExpiresOn < today:
			status = "期限切れ"
		}
		t.Rows = append(t.Rows, []string{
			row.Employee.EmployeeNo, row.Employee.Name, row.Employee.Department, row.GrantedOn,
			leave.DaysText(row.GrantDaysMilli), row.ExpiresOn, strings.Join(row.TakenDates, "、"),
			leave.DaysText(row.TakenMilli), leave.DaysText(row.RemainingMilli), row.Basis, status,
		})
	}
	return s.writeTableDownload(w, r, "年次有給休暇管理簿", t)
}

type workPatternReq struct {
	WeeklyDays    int `json:"weekly_days"`
	WeeklyMinutes int `json:"weekly_minutes"`
}

func (s *Server) handleSetWorkPattern(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	var req workPatternReq
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	if err := s.employeeInScope(r.Context(), rbac.PermLeaveManage, id); err != nil {
		return err
	}
	if err := s.leave.SetWorkPattern(r.Context(), id, req.WeeklyDays, req.WeeklyMinutes, bizActor(r)); err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"message": "週の所定労働を保存しました。"})
	return nil
}
