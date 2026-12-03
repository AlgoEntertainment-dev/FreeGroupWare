package server

import (
	"errors"
	"net/http"
	"strings"

	"gyomu/app/internal/attendance"
	"gyomu/app/internal/export"
	"gyomu/app/internal/httpx"
	"gyomu/app/internal/rbac"
	"gyomu/app/internal/timeutil"
)

// ---------------------------------------------------------------------------
// 打刻
// ---------------------------------------------------------------------------

// handleAttendanceToday は本人のいまの打刻の状態を返す。
// 社員とひも付いていないユーザーには、エラーではなく「ひも付いていない」ことを返す（ホーム画面で使うため）。
func (s *Server) handleAttendanceToday(w http.ResponseWriter, r *http.Request) error {
	p := principalFrom(r.Context())
	if p.EmployeeID == nil {
		httpx.WriteJSON(w, http.StatusOK, map[string]any{
			"linked":  false,
			"message": "このユーザーは社員とひも付いていないため、打刻できません。管理者に「ユーザー」の画面で社員とのひも付けを依頼してください。",
		})
		return nil
	}
	st, err := s.attendance.Today(r.Context(), *p.EmployeeID)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"linked": true, "status": st, "can_punch": p.Has(rbac.PermAttendancePunch),
		"can_request": p.Has(rbac.PermAttendanceCorrect),
	})
	return nil
}

type punchReq struct {
	Kind       string `json:"kind"`
	RequestKey string `json:"request_key"`
	// GPS は打刻した時点の位置（会社が GPS 打刻を有効にしたときだけ画面から送る）
	GPS *attendance.GPSInput `json:"gps"`
}

// handleAttendancePunch は本人の打刻を記録する。時刻はサーバーの時計で決める。
func (s *Server) handleAttendancePunch(w http.ResponseWriter, r *http.Request) error {
	var req punchReq
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	empID, err := selfEmployeeID(principalFrom(r.Context()))
	if err != nil {
		return err
	}
	st, err := s.attendance.PunchAt(r.Context(), empID, req.Kind, req.RequestKey, req.GPS, bizActor(r))
	if err != nil {
		return err
	}
	at := ""
	if t, err := timeutil.Parse(st.Now); err == nil {
		at = t.In(timeutil.JST).Format("15:04")
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"status":  st,
		"message": attendance.PunchLabel(req.Kind) + "を記録しました（" + at + "）。",
	})
	return nil
}

// ---------------------------------------------------------------------------
// 勤務表
// ---------------------------------------------------------------------------

// handleAttendanceMonth は勤務表（1 人・1 か月）を返す。employee_id が無ければ本人。
func (s *Server) handleAttendanceMonth(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	empID, isSelf, err := s.targetEmployeeID(r, rbac.PermAttendanceRead)
	if err != nil {
		return err
	}
	m, err := s.attendance.Month(ctx, empID, r.URL.Query().Get("period"))
	if err != nil {
		return err
	}
	p := principalFrom(ctx)
	canEdit := p.Has(rbac.PermAttendanceEdit) && s.employeeInScope(ctx, rbac.PermAttendanceEdit, empID) == nil
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"month":       m,
		"is_self":     isSelf,
		"can_request": isSelf && p.Has(rbac.PermAttendanceCorrect),
		"can_edit":    canEdit,
		"can_close":   p.Has(rbac.PermAttendanceClose),
	})
	return nil
}

func dayKindText(d attendance.DayView) string {
	t := d.DayTypeLabel
	if d.HolidayName != "" {
		t += "（" + d.HolidayName + "）"
	}
	return t
}

func minutesCell(v int, has bool) string {
	if !has {
		return ""
	}
	return hm(v)
}

// handleExportAttendanceMonth は勤務表を CSV / Excel で出力する。
func (s *Server) handleExportAttendanceMonth(w http.ResponseWriter, r *http.Request) error {
	empID, _, err := s.targetEmployeeID(r, rbac.PermAttendanceRead)
	if err != nil {
		return err
	}
	m, err := s.attendance.Month(r.Context(), empID, r.URL.Query().Get("period"))
	if err != nil {
		return err
	}
	calc := m.Calculation.Supported
	title := "勤務表 " + m.Employee.Name + " " + m.Title
	if !calc {
		title += "（" + notComputedNote + "）"
	}
	t := export.Table{
		Name:  "attendance_month",
		Title: title,
		Headers: []string{"日付", "曜日", "区分", "出勤", "退勤", "休憩", "労働時間", "時間外", "法定内残業",
			"休日労働", "深夜", "遅刻", "早退", "休暇", "注意"},
	}
	// 時間の区分の欄。未対応の労働時間制では、値の代わりに「計算していません」と書く（0 を「無し」と読ませない）
	cat := func(v int, has bool) string {
		if has && !calc {
			return attendance.NotComputedText
		}
		return minutesCell(v, has)
	}
	for _, d := range m.Days {
		leave := []string{}
		for _, l := range d.Leave {
			leave = append(leave, l.Name+"（"+l.UnitLabel+"・"+l.StatusLabel+"）")
		}
		notes := append([]string{}, d.Notes...)
		if d.Mark != nil {
			notes = append(notes, d.Mark.KindLabel+"（"+d.Mark.Reason+"）")
		}
		if d.Unconfirmed {
			notes = append(notes, "未確認（打刻も休暇も欠勤の登録もありません）")
		}
		t.Rows = append(t.Rows, []string{
			d.Date, attendance.WeekdayLabel(d.Weekday), dayKindText(d), d.ClockIn, d.ClockOut,
			minutesCell(d.BreakMinutes, d.HasRecord), minutesCell(d.WorkMinutes, d.HasRecord),
			cat(d.OvertimeMinutes, d.HasRecord), cat(d.WithinExtraMinutes, d.HasRecord),
			cat(d.HolidayMinutes, d.HasRecord), cat(d.NightMinutes, d.HasRecord),
			cat(d.LateMinutes, d.HasRecord), cat(d.EarlyMinutes, d.HasRecord),
			strings.Join(leave, "、"), strings.Join(notes, " "),
		})
	}
	sm := m.Summary
	note := "欠勤 " + itoa((sm.AbsentDays)) + "日／未確認 " + itoa((sm.UnconfirmedDays)) + "日"
	total := []string{hm(sm.OvertimeMinutes), hm(sm.WithinExtraMinutes), hm(sm.HolidayMinutes), hm(sm.NightMinutes),
		itoa((sm.LateCount)) + "回", itoa((sm.EarlyCount)) + "回"}
	if !calc {
		for i := range total {
			total[i] = attendance.NotComputedText
		}
		note += "／" + m.Calculation.Message
	}
	t.Rows = append(t.Rows, append(append([]string{
		"合計", "", itoa((sm.WorkDays)) + "日出勤", "", "", "", hm(sm.WorkMinutes)}, total...),
		daysText(sm.LeaveDaysMilli), note,
	))
	return s.writeTableDownload(w, r, "勤務表_"+m.Employee.Name+"_"+m.Period.Label, t)
}

// notComputedNote は、未対応の労働時間制のときに出力の見出しへ添える説明。
const notComputedNote = attendance.NotComputedText + "：時間外・法定内残業・休日労働・深夜・遅刻・早退"

// daysText は 1000 = 1 日の値を「1.5日」の形にする。
func daysText(milli int) string {
	whole, frac := milli/1000, (milli%1000)/100
	if frac == 0 {
		return itoa((whole)) + "日"
	}
	return itoa((whole)) + "." + itoa((frac)) + "日"
}

// handleAttendanceTeam は見てよい範囲の社員の、今日の状態と月の集計を返す。
func (s *Server) handleAttendanceTeam(w http.ResponseWriter, r *http.Request) error {
	vis, err := s.visibilityFor(r.Context(), rbac.PermAttendanceRead)
	if err != nil {
		return err
	}
	v, err := s.attendance.Team(r.Context(), vis, r.URL.Query().Get("period"))
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, v)
	return nil
}

// handleExportAttendanceTeam は月の集計の一覧を出力する（給与計算に渡す用）。
func (s *Server) handleExportAttendanceTeam(w http.ResponseWriter, r *http.Request) error {
	vis, err := s.visibilityFor(r.Context(), rbac.PermAttendanceRead)
	if err != nil {
		return err
	}
	v, err := s.attendance.Team(r.Context(), vis, r.URL.Query().Get("period"))
	if err != nil {
		return err
	}
	calc := v.Calculation.Supported
	title := "勤怠の集計 " + v.Title
	if !calc {
		title += "（" + notComputedNote + "）"
	}
	t := export.Table{
		Name:  "attendance_summary",
		Title: title,
		Headers: []string{"社員番号", "氏名", "部署", "締め", "所定の出勤日数", "出勤日数", "休日出勤日数", "労働時間",
			"時間外", "うち60時間超", "法定内残業", "休日労働", "深夜", "遅刻の回数", "早退の回数", "休暇の日数", "欠勤の日数", "未確認の日数", "退勤なしの日", "注意"},
	}
	for _, row := range v.Rows {
		sm := row.Summary
		status := "未締め"
		if row.Status == "closed" {
			status = "締め済み"
		}
		// 時間の区分。未対応の労働時間制では、値の代わりに「計算していません」と書く（給与計算に 0 として渡さない）
		cats := []string{hm(sm.OvertimeMinutes), hm(sm.Over60Minutes), hm(sm.WithinExtraMinutes),
			hm(sm.HolidayMinutes), hm(sm.NightMinutes), itoa((sm.LateCount)), itoa((sm.EarlyCount))}
		note := strings.Join(row.WarningTitles, "／")
		if !calc {
			for i := range cats {
				cats[i] = attendance.NotComputedText
			}
			note = v.Calculation.Message
		}
		cells := []string{
			row.Employee.EmployeeNo, row.Employee.Name, row.Employee.Department, status,
			itoa((sm.ScheduledDays)), itoa((sm.WorkDays)), itoa((sm.HolidayWorkDays)), hm(sm.WorkMinutes),
		}
		cells = append(cells, cats...)
		cells = append(cells, daysText(sm.LeaveDaysMilli), itoa((sm.AbsentDays)), itoa((sm.UnconfirmedDays)),
			itoa((sm.IncompleteDays)), note)
		t.Rows = append(t.Rows, cells)
	}
	return s.writeTableDownload(w, r, "勤怠の集計_"+v.Period.Label, t)
}

// ---------------------------------------------------------------------------
// 修正
// ---------------------------------------------------------------------------

type correctionReq struct {
	EmployeeID      int64  `json:"employee_id"`
	WorkDate        string `json:"work_date"`
	ClockIn         string `json:"clock_in"`
	ClockOut        string `json:"clock_out"`
	ClockOutNextDay bool   `json:"clock_out_next_day"`
	BreakMinutes    *int   `json:"break_minutes"`
	Reason          string `json:"reason"`
	RequestKey      string `json:"request_key"`
	Clear           bool   `json:"clear"`
}

func (c correctionReq) input(empID int64) attendance.CorrectionInput {
	return attendance.CorrectionInput{
		EmployeeID: empID, WorkDate: strings.TrimSpace(c.WorkDate), ClockIn: c.ClockIn, ClockOut: c.ClockOut,
		ClockOutNextDay: c.ClockOutNextDay, BreakMinutes: c.BreakMinutes, Reason: c.Reason,
		RequestKey: c.RequestKey, Clear: c.Clear,
	}
}

// handleAttendanceCorrection は本人の勤怠の修正を申請する（本人の分だけ）。
func (s *Server) handleAttendanceCorrection(w http.ResponseWriter, r *http.Request) error {
	var req correctionReq
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	empID, err := selfEmployeeID(principalFrom(r.Context()))
	if err != nil {
		return err
	}
	id, applied, err := s.attendance.RequestCorrection(r.Context(), req.input(empID), bizActor(r))
	if err != nil {
		return err
	}
	msg := "修正を申請しました。承認されると勤務表に反映されます。"
	if applied {
		msg = "勤務表を修正しました。"
	}
	httpx.WriteJSON(w, http.StatusCreated, map[string]any{"id": id, "applied": applied, "message": msg})
	return nil
}

// handleGetAttendanceCorrection は修正の申請 1 件を返す（承認の画面から内容を確かめるため）。
func (s *Server) handleGetAttendanceCorrection(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	c, empID, err := s.attendance.Correction(ctx, id)
	if err != nil {
		return err
	}
	p := principalFrom(ctx)
	if p.EmployeeID == nil || *p.EmployeeID != empID {
		if err := s.employeeInScope(ctx, rbac.PermAttendanceRead, empID); err != nil {
			// 承認を頼まれた人（名指しの承認者・代理を含む）は、見られる範囲の外の人の申請でも、承認のために中身を見られる
			if !s.approvalReviewer(ctx, p, attendance.TargetCorrection, id) {
				return httpx.NotFound("修正の申請")
			}
		}
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"correction": c, "employee_id": empID})
	return nil
}

// handleAttendanceEdit は管理者が勤怠を直接修正する（理由は必須）。
func (s *Server) handleAttendanceEdit(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	var req correctionReq
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	empID := req.EmployeeID
	if empID == 0 {
		id, err := selfEmployeeID(principalFrom(ctx))
		if err != nil {
			return err
		}
		empID = id
	}
	if err := s.employeeInScope(ctx, rbac.PermAttendanceEdit, empID); err != nil {
		return err
	}
	if err := s.attendance.AdminEdit(ctx, req.input(empID), bizActor(r)); err != nil {
		return err
	}
	msg := "勤務表を修正しました。"
	if req.Clear {
		msg = "この日の勤怠の記録を消しました。"
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"message": msg})
	return nil
}

// ---------------------------------------------------------------------------
// 月の締め
// ---------------------------------------------------------------------------

func (s *Server) handleAttendanceCloseOverview(w http.ResponseWriter, r *http.Request) error {
	vis, err := s.visibilityFor(r.Context(), rbac.PermAttendanceClose)
	if err != nil {
		return err
	}
	v, err := s.attendance.CloseOverview(r.Context(), vis, r.URL.Query().Get("period"))
	if err != nil {
		return err
	}
	// 締めの解除・締め直しの権限があるか（画面のボタンの出し分け。実際の判断はサービスで行う）
	v.CanReclose = principalFrom(r.Context()).Has(rbac.PermAttendanceReclose)
	httpx.WriteJSON(w, http.StatusOK, v)
	return nil
}

// recloseVisibility は、締め直し（前に締めた月をもう一度締める）をしてよい範囲。権限が無ければ nil。
func (s *Server) recloseVisibility(r *http.Request) *rbac.Visibility {
	ctx := r.Context()
	p := principalFrom(ctx)
	if p == nil || !p.Has(rbac.PermAttendanceReclose) {
		return nil
	}
	vis, err := s.visibilityFor(ctx, rbac.PermAttendanceReclose)
	if err != nil {
		return nil
	}
	return &vis
}

type closeReq struct {
	Period      string  `json:"period"`
	EmployeeIDs []int64 `json:"employee_ids"`
	// AcknowledgeUnsupported は、未対応の労働時間制の会社で「時間外などの集計が含まれない」ことを確かめた印
	AcknowledgeUnsupported bool `json:"acknowledge_unsupported"`
	// OverrideReason は、設定の変更が反映されていない日があるまま締める理由
	OverrideReason string `json:"override_reason"`
	// RecloseReason は、前に締めた月をもう一度締める（締め直し）理由
	RecloseReason string `json:"reclose_reason"`
}

// handleAttendanceClose は月を締める。
//
// 締め直し（前に締めた月をもう一度締める）になる人が含まれるときは、「締めの解除・締め直し」の権限に加えて
// **直前の再認証**（パスワードの確認）と理由が要る。ふつうの締めでは再認証は求めない。
func (s *Server) handleAttendanceClose(w http.ResponseWriter, r *http.Request) error {
	var req closeReq
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	vis, err := s.visibilityFor(r.Context(), rbac.PermAttendanceClose)
	if err != nil {
		return err
	}
	reclose, err := s.attendance.NeedsReclose(r.Context(), vis, req.Period, req.EmployeeIDs)
	if err != nil {
		return err
	}
	if reclose {
		if err := s.requireFreshAuth(r); err != nil {
			return err
		}
	}
	res, err := s.attendance.CloseMonths(r.Context(), vis, attendance.CloseInput{
		Period: req.Period, EmployeeIDs: req.EmployeeIDs, AcknowledgeUnsupported: req.AcknowledgeUnsupported,
		OverrideReason: req.OverrideReason, RecloseReason: req.RecloseReason, RecloseVis: s.recloseVisibility(r),
	}, bizActor(r))
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, res)
	return nil
}

type reopenReq struct {
	Period     string `json:"period"`
	EmployeeID int64  `json:"employee_id"`
	Reason     string `json:"reason"`
}

// handleAttendanceReopen は締めを解除する（権限・直前の再認証・理由が要る）。
func (s *Server) handleAttendanceReopen(w http.ResponseWriter, r *http.Request) error {
	var req reopenReq
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	if err := s.requireFreshAuth(r); err != nil {
		return err
	}
	vis, err := s.visibilityFor(r.Context(), rbac.PermAttendanceReclose)
	if err != nil {
		return err
	}
	res, err := s.attendance.ReopenMonth(r.Context(), vis, req.Period, req.EmployeeID, req.Reason, bizActor(r))
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, res)
	return nil
}

// ---------------------------------------------------------------------------
// 未確認の日（打刻も休暇も欠勤の登録も無い出勤日）
// ---------------------------------------------------------------------------

// handleAttendanceUnconfirmed は、その月の未確認の日を、何人ものぶんまとめて返す。
func (s *Server) handleAttendanceUnconfirmed(w http.ResponseWriter, r *http.Request) error {
	vis, err := s.visibilityFor(r.Context(), rbac.PermAttendanceEdit)
	if err != nil {
		return err
	}
	v, err := s.attendance.Unconfirmed(r.Context(), vis, r.URL.Query().Get("period"))
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, v)
	return nil
}

// handleAttendanceMarkDays は、未確認の日をまとめて片づける（欠勤の登録・確認済み・代替記録）。
func (s *Server) handleAttendanceMarkDays(w http.ResponseWriter, r *http.Request) error {
	var req attendance.MarkInput
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	vis, err := s.visibilityFor(r.Context(), rbac.PermAttendanceEdit)
	if err != nil {
		return err
	}
	res, err := s.attendance.MarkDays(r.Context(), vis, req, bizActor(r))
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, res)
	return nil
}

// handleAttendanceRecloseDiff は、締め直しの前に、前の締めといまの計算の差・給与計算へ渡したか・締めの記録を返す。
func (s *Server) handleAttendanceRecloseDiff(w http.ResponseWriter, r *http.Request) error {
	empID, err := attendanceEmployeeParam(r)
	if err != nil {
		return err
	}
	vis, err := s.visibilityFor(r.Context(), rbac.PermAttendanceClose)
	if err != nil {
		return err
	}
	v, err := s.attendance.RecloseDiff(r.Context(), vis, r.URL.Query().Get("period"), empID)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"view": v, "can_reclose": principalFrom(r.Context()).Has(rbac.PermAttendanceReclose),
	})
	return nil
}

type payrollMarkReq struct {
	Period      string  `json:"period"`
	EmployeeIDs []int64 `json:"employee_ids"`
	Note        string  `json:"note"`
	// Target は渡した先（payroll: 給与計算 / accounting: 会計）。空なら給与計算
	Target string `json:"target"`
}

// handleAttendancePayrollExported は、締めた月の勤怠を給与計算・会計へ渡した印を付ける（渡し直しが必要の印を消す）。
func (s *Server) handleAttendancePayrollExported(w http.ResponseWriter, r *http.Request) error {
	var req payrollMarkReq
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	vis, err := s.visibilityFor(r.Context(), rbac.PermAttendanceClose)
	if err != nil {
		return err
	}
	target := req.Target
	if target == "" {
		target = attendance.HandoffPayroll
	}
	res, err := s.attendance.MarkHandedOver(r.Context(), vis, req.Period, req.EmployeeIDs, target, req.Note, bizActor(r))
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, res)
	return nil
}

// ---------------------------------------------------------------------------
// 会社の設定・カレンダー
// ---------------------------------------------------------------------------

func (s *Server) handleGetAttendanceSettings(w http.ResponseWriter, r *http.Request) error {
	v, err := s.attendance.SettingsView(r.Context())
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"view": v, "can_edit": principalFrom(r.Context()).Has(rbac.PermAttendanceSetting),
	})
	return nil
}

// movedToWorkPatterns は、勤怠の設定から「勤務の型」へ移した項目を変えようとしたときの応答。
//
// ただの 422 で断らず、機械で分かる印（moved_to_work_patterns）と、行き先の画面を返す。
func movedToWorkPatterns(err error) error {
	var moved *attendance.MovedError
	if !errors.As(err, &moved) {
		return err
	}
	e := &httpx.APIError{
		Status: http.StatusUnprocessableEntity, Code: moved.Code,
		Message: "始業・終業・休憩・休日は、この画面では変えられません（「" + moved.WhereLabel + "」へ移りました）。",
		Remedy:  moved.Remedy + "（行き先: " + moved.Where + "）",
		Fields:  map[string]string{},
	}
	for k, v := range moved.Fields {
		e.Fields[k] = v
	}
	e.Fields["moved_to"] = moved.Where
	return e
}

func (s *Server) handleUpdateAttendanceSettings(w http.ResponseWriter, r *http.Request) error {
	var req attendance.Settings
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	if err := s.attendance.SaveSettings(r.Context(), req, bizActor(r)); err != nil {
		return movedToWorkPatterns(err)
	}
	v, err := s.attendance.SettingsView(r.Context())
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"view": v, "can_edit": true, "message": "勤怠の設定を保存しました。"})
	return nil
}

func (s *Server) handleAttendanceCalendar(w http.ResponseWriter, r *http.Request) error {
	from, to := dateParam(r, "from"), dateParam(r, "to")
	if from == "" || to == "" {
		y := timeutil.Now().In(timeutil.JST).Year()
		from, to = itoa((y))+"-01-01", itoa((y+1))+"-12-31"
	}
	list, err := s.attendance.Calendar(r.Context(), from, to)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": list, "from": from, "to": to})
	return nil
}

type calendarReq struct {
	Set    []attendance.CalendarEntry `json:"set"`
	Remove []string                   `json:"remove"`
}

func (s *Server) handleSaveAttendanceCalendar(w http.ResponseWriter, r *http.Request) error {
	var req calendarReq
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	if err := s.attendance.SaveCalendar(r.Context(), req.Set, req.Remove, bizActor(r)); err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"message": "会社カレンダーを保存しました。"})
	return nil
}
