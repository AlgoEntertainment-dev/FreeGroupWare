package leave

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"gyomu/app/internal/approval"
	"gyomu/app/internal/attendance"
	"gyomu/app/internal/audit"
	"gyomu/app/internal/biz"
	"gyomu/app/internal/rbac"
	"gyomu/app/internal/store"
	"gyomu/app/internal/timeutil"
)

// RequestInput は休暇の申請の入力。
type RequestInput struct {
	EmployeeID int64
	TypeID     int64
	StartDate  string
	EndDate    string
	Unit       string // full / am / pm
	Reason     string
	RequestKey string
}

// Request は休暇の申請 1 件。
type Request struct {
	ID           int64    `json:"id"`
	EmployeeID   int64    `json:"employee_id"`
	EmployeeName string   `json:"employee_name"`
	DepartmentID *int64   `json:"department_id"`
	Department   string   `json:"department"`
	TypeID       int64    `json:"type_id"`
	TypeName     string   `json:"type_name"`
	StartDate    string   `json:"start_date"`
	EndDate      string   `json:"end_date"`
	PeriodText   string   `json:"period_text"`
	Unit         string   `json:"unit"`
	UnitLabel    string   `json:"unit_label"`
	DaysMilli    int      `json:"days_milli"`
	Reason       string   `json:"reason"`
	Status       string   `json:"status"`
	StatusLabel  string   `json:"status_label"`
	RequestedBy  string   `json:"requested_by"`
	CreatedAt    string   `json:"created_at"`
	DecidedAt    string   `json:"decided_at"`
	CancelledAt  string   `json:"cancelled_at"`
	CancelReason string   `json:"cancel_reason"`
	Days         []string `json:"days"`
}

var requestStatusLabels = map[string]string{
	"draft": "申請の準備中", "pending": "承認待ち", "approved": "承認済み", "returned": "差戻し",
	"rejected": "却下", "withdrawn": "取下げ", "cancelled": "取消",
}

// StatusLabel は申請の状態の表示名を返す。
func StatusLabel(s string) string { return requestStatusLabels[s] }

const requestColumns = `r.id, r.employee_id, e.last_name || ' ' || e.first_name, e.department_id, COALESCE(d.name, ''),
    r.leave_type_id, t.name, r.start_date, r.end_date, r.unit, r.days_milli, r.reason, r.status,
    COALESCE(u.display_name, ''), r.created_at, COALESCE(r.decided_at, ''), COALESCE(r.cancelled_at, ''), r.cancel_reason`

const requestFrom = ` FROM leave_request r
    JOIN employee e ON e.id = r.employee_id
    LEFT JOIN department d ON d.id = e.department_id
    JOIN leave_type t ON t.id = r.leave_type_id
    LEFT JOIN app_user u ON u.id = r.requested_by `

func scanRequest(sc interface{ Scan(...any) error }) (Request, error) {
	var r Request
	var dept sql.NullInt64
	err := sc.Scan(&r.ID, &r.EmployeeID, &r.EmployeeName, &dept, &r.Department,
		&r.TypeID, &r.TypeName, &r.StartDate, &r.EndDate, &r.Unit, &r.DaysMilli, &r.Reason, &r.Status,
		&r.RequestedBy, &r.CreatedAt, &r.DecidedAt, &r.CancelledAt, &r.CancelReason)
	if dept.Valid {
		v := dept.Int64
		r.DepartmentID = &v
	}
	r.UnitLabel = UnitLabel(r.Unit)
	r.StatusLabel = StatusLabel(r.Status)
	r.PeriodText = periodText(r.StartDate, r.EndDate, r.Unit)
	return r, err
}

// ---------------------------------------------------------------------------
// 申請の中身（対象の日・重なり・締め・残り）
// ---------------------------------------------------------------------------

type dayAlloc struct {
	day   string
	milli int
}

type plan struct {
	typ       *Type
	unit      string
	days      []dayAlloc
	daysMilli int
	skipped   []string
}

func (p *plan) dayStrings() []string {
	out := make([]string, len(p.days))
	for i, d := range p.days {
		out[i] = d.day
	}
	return out
}

// makePlan は入力を確かめ、休暇の対象になる日（所定の出勤日）を決める。
func makePlan(ctx context.Context, q store.Queryer, in RequestInput) (*plan, error) {
	errs := map[string]string{}
	typ, err := loadType(ctx, q, in.TypeID)
	if err != nil {
		return nil, err
	}
	if !typ.IsActive {
		errs["type_id"] = "この休暇の種類は、いまは使われていません。"
	}
	start, ok1 := parseDate(in.StartDate)
	end, ok2 := parseDate(in.EndDate)
	if !ok1 {
		errs["start_date"] = "休む日（はじめ）を選んでください。"
	}
	if !ok2 {
		errs["end_date"] = "休む日（おわり）を選んでください。"
	}
	unit := in.Unit
	if unit == "" {
		unit = "full"
	}
	switch unit {
	case "full", "am", "pm":
	default:
		errs["unit"] = "1日・午前半休・午後半休から選んでください。"
	}
	if ok1 && ok2 {
		switch {
		case end.Before(start):
			errs["end_date"] = "おわりの日は、はじめの日と同じか後にしてください。"
		case end.Sub(start).Hours() > 92*24:
			errs["end_date"] = "一度に申請できるのは 3 か月までです。"
		}
		if unit != "full" && in.StartDate != in.EndDate {
			errs["unit"] = "半日の休暇は 1 日ずつ申請してください。"
		}
	}
	if unit != "full" && !typ.AllowHalf {
		errs["unit"] = "この休暇は半日では取れません。"
	}
	if len([]rune(strings.TrimSpace(in.Reason))) > 500 {
		errs["reason"] = "理由は 500 文字以内にしてください。"
	}
	if len(errs) > 0 {
		return nil, biz.Invalid(errs)
	}

	// 社員ごとの出勤日（勤務の型・シフト・会社カレンダー。パートの出勤しない曜日は休暇の日にしない）
	workdays, err := attendance.EmployeeWorkdays(ctx, q, in.EmployeeID, in.StartDate, in.EndDate)
	if err != nil {
		return nil, err
	}
	isWork := map[string]bool{}
	for _, d := range workdays {
		isWork[d] = true
	}
	p := &plan{typ: typ, unit: unit}
	milli := 1000
	if unit != "full" {
		milli = 500
	}
	for d := in.StartDate; d <= in.EndDate; d = addDays(d, 1) {
		if isWork[d] {
			p.days = append(p.days, dayAlloc{day: d, milli: milli})
			p.daysMilli += milli
		} else {
			p.skipped = append(p.skipped, d)
		}
	}
	if len(p.days) == 0 {
		return p, biz.State(CodeNoWorkday, "選んだ日は出勤日ではない（会社の休日、または勤務の型・シフトで出勤しない日）ため、休暇の申請はいりません。",
			"出勤日を選んでください。出勤日は勤務表の「所定」、会社の休日は「勤怠の設定」の会社カレンダーで確かめられます。")
	}
	return p, nil
}

type grantState struct {
	id        int64
	grantedOn string
	expiresOn string
	remaining int
}

type allocation struct {
	grantID int64
	day     string
	milli   int
}

// allocate は日ごとに、その日に使える付与のうち古いものから順に割り当てる。足りなければ ok = false。
func allocate(grants []*grantState, days []dayAlloc) (out []allocation, ok bool) {
	for _, d := range days {
		need := d.milli
		for _, g := range grants {
			if need == 0 {
				break
			}
			if g.remaining <= 0 || d.day < g.grantedOn || d.day > g.expiresOn {
				continue
			}
			take := need
			if take > g.remaining {
				take = g.remaining
			}
			g.remaining -= take
			need -= take
			out = append(out, allocation{grantID: g.id, day: d.day, milli: take})
		}
		if need > 0 {
			return out, false
		}
	}
	return out, true
}

func loadGrantStates(ctx context.Context, q store.Queryer, employeeID, typeID int64) ([]*grantState, error) {
	rows, err := q.QueryContext(ctx, `
        SELECT g.id, g.granted_on, g.expires_on,
               g.days_milli - COALESCE((SELECT SUM(u.days_milli) FROM leave_usage u
                                        WHERE u.grant_id = g.id AND u.cancelled_at IS NULL), 0)
        FROM leave_grant g
        WHERE g.employee_id = ? AND g.leave_type_id = ? AND g.cancelled_at IS NULL
        ORDER BY g.granted_on, g.id`, employeeID, typeID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []*grantState
	for rows.Next() {
		g := &grantState{}
		if err := rows.Scan(&g.id, &g.grantedOn, &g.expiresOn, &g.remaining); err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

func loadRequestDays(ctx context.Context, q store.Queryer, requestID int64) ([]dayAlloc, error) {
	rows, err := q.QueryContext(ctx, `SELECT day, days_milli FROM leave_request_day WHERE request_id = ? ORDER BY day`, requestID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []dayAlloc
	for rows.Next() {
		var d dayAlloc
		if err := rows.Scan(&d.day, &d.milli); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// checkPlan は、重なり・締め・残りの日数を確かめる。excludeID の申請は除いて考える。
func checkPlan(ctx context.Context, q store.Queryer, employeeID int64, p *plan, excludeID int64) error {
	rows, err := q.QueryContext(ctx, `
        SELECT d.day, r.unit FROM leave_request_day d JOIN leave_request r ON r.id = d.request_id
        WHERE r.employee_id = ? AND r.id <> ? AND r.status IN ('draft', 'pending', 'approved')
          AND d.day BETWEEN ? AND ?`, employeeID, excludeID, p.days[0].day, p.days[len(p.days)-1].day)
	if err != nil {
		return err
	}
	existing := map[string][]string{}
	for rows.Next() {
		var day, unit string
		if err := rows.Scan(&day, &unit); err != nil {
			_ = rows.Close()
			return err
		}
		existing[day] = append(existing[day], unit)
	}
	_ = rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	var conflicts []string
	for _, d := range p.days {
		for _, u := range existing[d.day] {
			if p.unit == "full" || u == "full" || u == p.unit {
				conflicts = append(conflicts, jpDate(d.day))
				break
			}
		}
	}
	if len(conflicts) > 0 {
		return biz.State(CodeOverlap, "すでに休暇を申請している日が含まれています（"+strings.Join(conflicts, "、")+"）。",
			"申請の一覧で確かめてください。")
	}

	closed, err := attendance.ClosedPeriod(ctx, q, employeeID, p.dayStrings())
	if err != nil {
		return err
	}
	if closed != "" {
		return biz.State(CodeMonthClosed, closed+"の勤怠は締め済みのため、この日の休暇は申請・変更できません。",
			"管理者に締めの解除を依頼してください。")
	}

	if p.typ.UsesBalance {
		grants, err := loadGrantStates(ctx, q, employeeID, p.typ.ID)
		if err != nil {
			return err
		}
		usable := 0
		for _, g := range grants {
			if g.remaining > 0 && g.grantedOn <= p.days[0].day && p.days[0].day <= g.expiresOn {
				usable += g.remaining
			}
		}
		prow, err := q.QueryContext(ctx, `
            SELECT d.day, d.days_milli FROM leave_request r JOIN leave_request_day d ON d.request_id = r.id
            WHERE r.employee_id = ? AND r.leave_type_id = ? AND r.status IN ('draft', 'pending') AND r.id <> ?
            ORDER BY r.id, d.day`, employeeID, p.typ.ID, excludeID)
		if err != nil {
			return err
		}
		var pending []dayAlloc
		pendingTotal := 0
		for prow.Next() {
			var d dayAlloc
			if err := prow.Scan(&d.day, &d.milli); err != nil {
				_ = prow.Close()
				return err
			}
			pending = append(pending, d)
			pendingTotal += d.milli
		}
		_ = prow.Close()
		if err := prow.Err(); err != nil {
			return err
		}
		_, _ = allocate(grants, pending) // 承認待ちの分を先に確保する
		if _, ok := allocate(grants, p.days); !ok {
			return biz.State(CodeOverBalance,
				fmt.Sprintf("%sの残りの日数が足りません（今回 %s・使える残り %s・承認待ち %s）。",
					p.typ.Name, DaysText(p.daysMilli), DaysText(usable), DaysText(pendingTotal)),
				"日数を減らすか、管理者に付与の状況を確かめてもらってください。")
		}
	}
	return nil
}

// Preview は申請の前に、対象の日数・残り・申請できない理由を返す（保存しない）。
type Preview struct {
	Days           []string `json:"days"`
	Skipped        []string `json:"skipped"`
	DaysMilli      int      `json:"days_milli"`
	UsesBalance    bool     `json:"uses_balance"`
	AvailableMilli int      `json:"available_milli"`
	AfterMilli     int      `json:"after_milli"`
	Problem        string   `json:"problem"`
}

// Preview は申請の中身を確かめる（保存しない）。
func (s *Service) Preview(ctx context.Context, in RequestInput) (*Preview, error) {
	q := s.db.Read()
	pv := &Preview{Days: []string{}, Skipped: []string{}}
	p, err := makePlan(ctx, q, in)
	if p != nil {
		pv.Days, pv.Skipped, pv.DaysMilli, pv.UsesBalance = p.dayStrings(), p.skipped, p.daysMilli, p.typ.UsesBalance
		if pv.Skipped == nil {
			pv.Skipped = []string{}
		}
	}
	var se *biz.StateError
	if err != nil {
		if errors.As(err, &se) {
			pv.Problem = se.Message
			return pv, nil
		}
		return nil, err
	}
	if p.typ.UsesBalance {
		bs, err := s.Balances(ctx, in.EmployeeID)
		if err != nil {
			return nil, err
		}
		for _, b := range bs {
			if b.TypeID == p.typ.ID {
				pv.AvailableMilli = b.AvailableMilli
				pv.AfterMilli = b.AvailableMilli - p.daysMilli
			}
		}
	}
	if err := checkPlan(ctx, q, in.EmployeeID, p, 0); err != nil {
		if errors.As(err, &se) {
			pv.Problem = se.Message
			return pv, nil
		}
		return nil, err
	}
	return pv, nil
}

// ---------------------------------------------------------------------------
// 申請・承認・取消
// ---------------------------------------------------------------------------

// Submit は休暇を申請する。承認が必要な設定なら承認を申請し、承認されたら取得として記録する。
// 承認を使わない設定なら、その場で承認済みにする。戻り値の approved はその場で承認済みにしたかどうか。
func (s *Service) Submit(ctx context.Context, in RequestInput, actor biz.Actor) (int64, bool, error) {
	required := s.ApprovalRequired(ctx)
	var (
		id     int64
		replay bool
		title  string
	)
	err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		rid, found, err := lookupRequestKey(ctx, tx, in.RequestKey, "leave_request", actor.UserID)
		if err != nil {
			return err
		}
		if found {
			id, replay = rid, true
			return nil
		}
		emp, err := loadEmployee(ctx, tx, in.EmployeeID)
		if err != nil {
			return err
		}
		if emp.Status == "retired" {
			return biz.State(CodeInvalidState, "退職した社員の休暇は申請できません。", "社員名簿の状態を確認してください。")
		}
		p, err := makePlan(ctx, tx, in)
		if err != nil {
			return err
		}
		if err := checkPlan(ctx, tx, emp.ID, p, 0); err != nil {
			return err
		}
		now := timeutil.NowString()
		res, err := tx.ExecContext(ctx, `
            INSERT INTO leave_request
                (employee_id, leave_type_id, start_date, end_date, unit, days_milli, reason, status, requested_by, created_at)
            VALUES (?, ?, ?, ?, ?, ?, ?, 'draft', ?, ?)`,
			emp.ID, p.typ.ID, in.StartDate, in.EndDate, p.unit, p.daysMilli, strings.TrimSpace(in.Reason), actor.UserID, now)
		if err != nil {
			return err
		}
		if id, err = res.LastInsertId(); err != nil {
			return err
		}
		for _, d := range p.days {
			if _, err := tx.ExecContext(ctx, `INSERT INTO leave_request_day (request_id, day, days_milli) VALUES (?, ?, ?)`,
				id, d.day, d.milli); err != nil {
				return err
			}
		}
		title = fmt.Sprintf("休暇 %s　%s　%s（%s）", emp.Name, p.typ.Name, periodText(in.StartDate, in.EndDate, p.unit), DaysText(p.daysMilli))
		if !required {
			if err := approveTx(ctx, tx, id, actor.UserID); err != nil {
				return err
			}
			if err := audit.Write(ctx, tx, actor.Entry(audit.ActionCreate, "leave_request", id,
				title+" を登録しました（承認を使わない設定）", map[string]any{"reason": in.Reason})); err != nil {
				return err
			}
		}
		return saveRequestKey(ctx, tx, in.RequestKey, "leave_request", id, actor.UserID)
	})
	if err != nil {
		return 0, false, err
	}
	if replay {
		var status string
		_ = s.db.Read().QueryRowContext(ctx, `SELECT status FROM leave_request WHERE id = ?`, id).Scan(&status)
		return id, status == "approved", nil
	}
	if !required {
		return id, true, nil
	}
	if _, err := s.approval.Submit(ctx, approval.SubmitInput{
		TargetType: TargetLeave, TargetID: id, Title: title, RequesterUserID: actor.UserID,
		Comment: strings.TrimSpace(in.Reason), IP: actor.IP, UserAgent: actor.UserAgent, RequestID: actor.RequestID,
	}); err != nil {
		// 申請できなかった準備中の行は消す（残ると同じ日に申請できず、残りの日数も減って見える）
		_ = s.db.Tx(ctx, func(tx *sql.Tx) error {
			var status string
			if err := tx.QueryRowContext(ctx, `SELECT status FROM leave_request WHERE id = ?`, id).Scan(&status); err != nil || status != "draft" {
				return err
			}
			if _, err := tx.ExecContext(ctx, `DELETE FROM leave_request_day WHERE request_id = ?`, id); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `DELETE FROM leave_request WHERE id = ?`, id); err != nil {
				return err
			}
			if in.RequestKey != "" {
				_, err := tx.ExecContext(ctx, `DELETE FROM request_key WHERE key = ?`, in.RequestKey)
				return err
			}
			return nil
		})
		return 0, false, err
	}
	return id, false, nil
}

// approveTx は申請を承認済みにし、残りの日数を管理する休暇なら付与から取得として割り当てる。
func approveTx(ctx context.Context, tx *sql.Tx, id, actorUserID int64) error {
	var emp, typeID int64
	var status string
	if err := tx.QueryRowContext(ctx, `SELECT employee_id, leave_type_id, status FROM leave_request WHERE id = ?`, id).
		Scan(&emp, &typeID, &status); err != nil {
		return err
	}
	if status != "draft" && status != "pending" {
		return biz.State(CodeInvalidState, "この申請は、すでに処理されています。", "画面を再読み込みしてください。")
	}
	days, err := loadRequestDays(ctx, tx, id)
	if err != nil {
		return err
	}
	dates := make([]string, len(days))
	for i, d := range days {
		dates[i] = d.day
	}
	closed, err := attendance.ClosedPeriod(ctx, tx, emp, dates)
	if err != nil {
		return err
	}
	if closed != "" {
		return biz.State(CodeMonthClosed, closed+"の勤怠は締め済みのため、この休暇は承認できません。",
			"管理者に締めの解除を依頼するか、申請を差し戻してください。")
	}
	typ, err := loadType(ctx, tx, typeID)
	if err != nil {
		return err
	}
	now := timeutil.NowString()
	if typ.UsesBalance {
		grants, err := loadGrantStates(ctx, tx, emp, typeID)
		if err != nil {
			return err
		}
		allocs, ok := allocate(grants, days)
		if !ok {
			return biz.State(CodeOverBalance, "残りの日数が足りないため、この休暇は承認できません。",
				"申請した人に日数を確かめてもらい、差戻しまたは却下してください。")
		}
		for _, a := range allocs {
			if _, err := tx.ExecContext(ctx, `
                INSERT INTO leave_usage (request_id, grant_id, used_on, days_milli, created_at) VALUES (?, ?, ?, ?, ?)`,
				id, a.grantID, a.day, a.milli, now); err != nil {
				return translateDBError(err)
			}
		}
	}
	_, err = tx.ExecContext(ctx, `
        UPDATE leave_request SET status = 'approved', decided_at = ?, version = version + 1 WHERE id = ?`, now, id)
	return err
}

// registerHooks は休暇の申請の承認結果を反映する受け口を登録する（承認操作と同じトランザクション）。
func registerHooks() {
	decide := func(status string) func(ctx context.Context, tx *sql.Tx, req *approval.Request) error {
		return func(ctx context.Context, tx *sql.Tx, req *approval.Request) error {
			_, err := tx.ExecContext(ctx, `
                UPDATE leave_request SET status = ?, decided_at = ?, version = version + 1
                WHERE id = ? AND status IN ('draft', 'pending')`, status, timeutil.NowString(), req.TargetID)
			return err
		}
	}
	approval.RegisterHook(TargetLeave, approval.Hook{
		OnSubmitted: func(ctx context.Context, tx *sql.Tx, req *approval.Request) error {
			res, err := tx.ExecContext(ctx, `
                UPDATE leave_request SET status = 'pending', version = version + 1 WHERE id = ? AND status = 'draft'`, req.TargetID)
			if err != nil {
				return err
			}
			if n, _ := res.RowsAffected(); n == 0 {
				return biz.State(CodeInvalidState, "この休暇の申請は、もう申請できません。", "内容を確かめて、新しく申請してください。")
			}
			return nil
		},
		OnApproved: func(ctx context.Context, tx *sql.Tx, req *approval.Request) error {
			if err := approveTx(ctx, tx, req.TargetID, req.RequesterUserID); err != nil {
				return err
			}
			uid, tid := req.RequesterUserID, req.TargetID
			return audit.Write(ctx, tx, audit.Entry{
				ActorUserID: &uid, Action: audit.ActionUpdate, TargetType: "leave_request", TargetID: &tid,
				Summary: "承認が完了したため休暇を承認済みにしました（" + req.Title + "）",
			})
		},
		OnReturned:  decide("returned"),
		OnRejected:  decide("rejected"),
		OnWithdrawn: decide("withdrawn"),
	})
}

// Withdraw は承認待ちの申請を、申請した本人が取り下げる。
func (s *Service) Withdraw(ctx context.Context, id int64, actor biz.Actor) error {
	req, err := s.approval.Current(ctx, TargetLeave, id)
	if err != nil {
		return err
	}
	if req == nil || req.Status != approval.StatusPending {
		return biz.State(CodeInvalidState, "承認待ちの申請ではないため、取り下げられません。", "画面を再読み込みしてください。")
	}
	_, err = s.approval.Act(ctx, approval.ActInput{
		RequestID: req.ID, Action: approval.ActionWithdraw, ActorUserID: actor.UserID,
		IP: actor.IP, UserAgent: actor.UserAgent, ReqID: actor.RequestID,
	})
	return err
}

// Cancel は承認済みの休暇を取り消す（取得を取り消し、残りの日数に戻す）。締め済みの月に入る日があると取り消せない。
func (s *Service) Cancel(ctx context.Context, id int64, reason string, actor biz.Actor) error {
	r := strings.TrimSpace(reason)
	if r == "" {
		return biz.InvalidField("reason", "取り消す理由を入力してください。")
	}
	if len([]rune(r)) > 500 {
		return biz.InvalidField("reason", "理由は 500 文字以内にしてください。")
	}
	return s.db.Tx(ctx, func(tx *sql.Tx) error {
		req, err := scanRequest(tx.QueryRowContext(ctx, `SELECT `+requestColumns+requestFrom+` WHERE r.id = ?`, id))
		if errors.Is(err, sql.ErrNoRows) {
			return store.ErrNotFound
		}
		if err != nil {
			return err
		}
		if req.Status != "approved" {
			return biz.State(CodeInvalidState, "承認済みの休暇ではないため、取り消せません。",
				"承認待ちの申請は「取り下げる」を使ってください。")
		}
		days, err := loadRequestDays(ctx, tx, id)
		if err != nil {
			return err
		}
		dates := make([]string, len(days))
		for i, d := range days {
			dates[i] = d.day
		}
		closed, err := attendance.ClosedPeriod(ctx, tx, req.EmployeeID, dates)
		if err != nil {
			return err
		}
		if closed != "" {
			return biz.State(CodeMonthClosed, closed+"の勤怠は締め済みのため、この休暇は取り消せません。",
				"管理者に締めの解除を依頼してください。")
		}
		now := timeutil.NowString()
		if _, err := tx.ExecContext(ctx, `UPDATE leave_usage SET cancelled_at = ? WHERE request_id = ? AND cancelled_at IS NULL`, now, id); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
            UPDATE leave_request SET status = 'cancelled', cancelled_at = ?, cancel_reason = ?, version = version + 1
            WHERE id = ?`, now, r, id); err != nil {
			return err
		}
		return audit.Write(ctx, tx, actor.Entry(audit.ActionUpdate, "leave_request", id,
			fmt.Sprintf("%s さんの休暇（%s %s）を取り消しました", req.EmployeeName, req.TypeName, req.PeriodText),
			map[string]any{"reason": r}))
	})
}

// ---------------------------------------------------------------------------
// 参照
// ---------------------------------------------------------------------------

// Get は申請 1 件を返す。
func (s *Service) Get(ctx context.Context, id int64) (*Request, error) {
	q := s.db.Read()
	r, err := scanRequest(q.QueryRowContext(ctx, `SELECT `+requestColumns+requestFrom+` WHERE r.id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, store.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	days, err := loadRequestDays(ctx, q, id)
	if err != nil {
		return nil, err
	}
	r.Days = []string{}
	for _, d := range days {
		r.Days = append(r.Days, d.day)
	}
	return &r, nil
}

// ListFilter は申請の一覧の絞り込み。
type ListFilter struct {
	Vis        rbac.Visibility
	EmployeeID int64
	Status     string
	From, To   string
	Limit      int
	Offset     int
	// Sort は並べ替えの指定（RequestSort の項目。ゼロ値はいつもの並び順）。見てよい範囲の条件は変えない
	Sort SortSpec
}

// List は申請の一覧を返す（準備中は含めない）。
func (s *Service) List(ctx context.Context, f ListFilter) ([]Request, int, error) {
	clause, args := f.Vis.DepartmentFilter("e.department_id", "e.id")
	where := []string{"r.status <> 'draft'", clause}
	if f.EmployeeID > 0 {
		where = append(where, "r.employee_id = ?")
		args = append(args, f.EmployeeID)
	}
	if f.Status != "" {
		where = append(where, "r.status = ?")
		args = append(args, f.Status)
	}
	if f.From != "" {
		where = append(where, "r.end_date >= ?")
		args = append(args, f.From)
	}
	if f.To != "" {
		where = append(where, "r.start_date <= ?")
		args = append(args, f.To)
	}
	cond := strings.Join(where, " AND ")
	q := s.db.Read()
	var total int
	if err := q.QueryRowContext(ctx, `SELECT COUNT(*)`+requestFrom+` WHERE `+cond, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	limit := f.Limit
	if limit <= 0 || limit > 500 {
		limit = 50
	}
	rows, err := q.QueryContext(ctx, `SELECT `+requestColumns+requestFrom+` WHERE `+cond+`
        ORDER BY `+RequestSort.OrderBy(f.Sort)+` LIMIT ? OFFSET ?`, append(args, limit, f.Offset)...)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = rows.Close() }()
	out := []Request{}
	for rows.Next() {
		r, err := scanRequest(rows)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, r)
	}
	return out, total, rows.Err()
}
