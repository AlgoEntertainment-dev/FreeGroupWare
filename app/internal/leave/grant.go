package leave

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"

	"gyomu/app/internal/audit"
	"gyomu/app/internal/biz"
	"gyomu/app/internal/legal"
	"gyomu/app/internal/rbac"
	"gyomu/app/internal/store"
	"gyomu/app/internal/timeutil"
)

// Grant は付与 1 件（使った日数と残りつき）。
type Grant struct {
	ID             int64  `json:"id"`
	EmployeeID     int64  `json:"employee_id"`
	EmployeeName   string `json:"employee_name"`
	TypeID         int64  `json:"type_id"`
	TypeName       string `json:"type_name"`
	GrantedOn      string `json:"granted_on"`
	ExpiresOn      string `json:"expires_on"`
	DaysMilli      int    `json:"days_milli"`
	UsedMilli      int    `json:"used_milli"`
	RemainingMilli int    `json:"remaining_milli"`
	Basis          string `json:"basis"`
	Source         string `json:"source"`
	Cancelled      bool   `json:"cancelled"`
	CancelReason   string `json:"cancel_reason"`
	Expired        bool   `json:"expired"`
	NotYet         bool   `json:"not_yet"`
	CreatedBy      string `json:"created_by"`
	CreatedAt      string `json:"created_at"`
}

const grantColumns = `g.id, g.employee_id, e.last_name || ' ' || e.first_name, g.leave_type_id, t.name,
    g.granted_on, g.expires_on, g.days_milli,
    COALESCE((SELECT SUM(u.days_milli) FROM leave_usage u WHERE u.grant_id = g.id AND u.cancelled_at IS NULL), 0),
    g.basis, g.source, g.cancelled_at IS NOT NULL, g.cancel_reason, COALESCE(cu.display_name, ''), g.created_at`

const grantFrom = ` FROM leave_grant g
    JOIN employee e ON e.id = g.employee_id
    JOIN leave_type t ON t.id = g.leave_type_id
    LEFT JOIN app_user cu ON cu.id = g.created_by `

func scanGrant(sc interface{ Scan(...any) error }, today string) (Grant, error) {
	var g Grant
	var cancelled int
	err := sc.Scan(&g.ID, &g.EmployeeID, &g.EmployeeName, &g.TypeID, &g.TypeName,
		&g.GrantedOn, &g.ExpiresOn, &g.DaysMilli, &g.UsedMilli,
		&g.Basis, &g.Source, &cancelled, &g.CancelReason, &g.CreatedBy, &g.CreatedAt)
	g.Cancelled = cancelled == 1
	g.Expired = g.ExpiresOn < today
	g.NotYet = g.GrantedOn > today
	g.RemainingMilli = g.DaysMilli - g.UsedMilli
	if g.Cancelled || g.Expired {
		g.RemainingMilli = 0
	}
	return g, err
}

// Grants は社員の付与の一覧を返す（新しい順）。
func (s *Service) Grants(ctx context.Context, employeeID int64) ([]Grant, error) {
	rows, err := s.db.Read().QueryContext(ctx, `SELECT `+grantColumns+grantFrom+`
        WHERE g.employee_id = ? ORDER BY g.granted_on DESC, g.id DESC`, employeeID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	today := s.today()
	out := []Grant{}
	for rows.Next() {
		g, err := scanGrant(rows, today)
		if err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

// GrantInput は付与の入力。
type GrantInput struct {
	EmployeeID int64
	TypeID     int64
	GrantedOn  string
	ExpiresOn  string // 空なら、年次有給休暇は時効（法令ルール）から、それ以外は 1 年
	DaysMilli  int
	Basis      string
	Source     string // auto（付与の提案から）/ manual
	// AttendanceConfirmed は、出勤率 8 割以上を管理者が確かめたこと（年次有給休暇の提案から付与するときに必須）。
	AttendanceConfirmed bool
	// RequestKey は付与の送信の識別子（押し直しで二重に付与しない。biz.LookupRequestKey）。
	RequestKey string
}

// expiryFor は付与の期限（この日まで使える）を返す。
func expiryFor(grantedOn string, years int) string {
	t, ok := parseDate(grantedOn)
	if !ok {
		return ""
	}
	return anniversary(t, 12*years).AddDate(0, 0, -1).Format(timeutil.DateLayout)
}

// Grant は休暇を付与する。
func (s *Service) Grant(ctx context.Context, in GrantInput, actor biz.Actor) (int64, error) {
	errs := map[string]string{}
	if _, ok := parseDate(in.GrantedOn); !ok {
		errs["granted_on"] = "付与する日（基準日）を選んでください。"
	}
	if in.DaysMilli <= 0 || in.DaysMilli > 40000 || in.DaysMilli%500 != 0 {
		errs["days_milli"] = "日数は 0.5 日単位で、40 日までの範囲で入力してください。"
	}
	if in.ExpiresOn != "" {
		if _, ok := parseDate(in.ExpiresOn); !ok || in.ExpiresOn < in.GrantedOn {
			errs["expires_on"] = "使える期限は、付与する日より後の日付にしてください。"
		}
	}
	source := in.Source
	if source != "auto" {
		source = "manual"
	}
	basis := strings.TrimSpace(in.Basis)
	if len([]rune(basis)) > 200 {
		errs["basis"] = "根拠・メモは 200 文字以内にしてください。"
	}
	if len(errs) > 0 {
		return 0, biz.Invalid(errs)
	}

	var id int64
	err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		// 同じ送信の識別子で付与済みなら、前の付与を返す（押し直しで日数を二重に付与しない）
		if rid, found, err := lookupRequestKey(ctx, tx, in.RequestKey, "leave_grant", actor.UserID); err != nil || found {
			id = rid
			return err
		}
		emp, err := loadEmployee(ctx, tx, in.EmployeeID)
		if err != nil {
			return err
		}
		typ, err := loadType(ctx, tx, in.TypeID)
		if err != nil {
			return err
		}
		if !typ.UsesBalance {
			return biz.InvalidField("type_id", "この休暇は残りの日数を管理しない種類のため、付与はいりません。")
		}
		if typ.Code == CodeAnnual && source == "auto" && !in.AttendanceConfirmed {
			return biz.InvalidField("attendance_confirmed", "出勤率が 8 割以上であることを確かめてから付与してください（労働基準法 第39条第1項）。")
		}
		expires := in.ExpiresOn
		if expires == "" {
			years := 1
			if typ.Code == CodeAnnual {
				l, _, err := legal.LoadLabor(ctx, tx, in.GrantedOn)
				if err != nil {
					return err
				}
				years = l.ExpiryYears
			}
			expires = expiryFor(in.GrantedOn, years)
		}
		res, err := tx.ExecContext(ctx, `
            INSERT INTO leave_grant (employee_id, leave_type_id, granted_on, expires_on, days_milli, basis, source, created_at, created_by)
            VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			emp.ID, typ.ID, in.GrantedOn, expires, in.DaysMilli, basis, source, timeutil.NowString(), actor.UserID)
		if err != nil {
			return translateDBError(err)
		}
		if id, err = res.LastInsertId(); err != nil {
			return err
		}
		if err := saveRequestKey(ctx, tx, in.RequestKey, "leave_grant", id, actor.UserID); err != nil {
			return err
		}
		return audit.Write(ctx, tx, actor.Entry(audit.ActionCreate, "leave_grant", id,
			fmt.Sprintf("%s さんに%sを %s 付与しました（基準日 %s・期限 %s）", emp.Name, typ.Name, DaysText(in.DaysMilli), in.GrantedOn, expires),
			map[string]any{"basis": basis, "source": source, "attendance_confirmed": in.AttendanceConfirmed}))
	})
	return id, err
}

// CancelGrant は付与を取り消す（その付与から取得した休暇があると取り消せない）。
func (s *Service) CancelGrant(ctx context.Context, id int64, reason string, actor biz.Actor) error {
	r := strings.TrimSpace(reason)
	if r == "" {
		return biz.InvalidField("reason", "取り消す理由を入力してください。")
	}
	return s.db.Tx(ctx, func(tx *sql.Tx) error {
		var emp int64
		var cancelled sql.NullString
		var days int
		err := tx.QueryRowContext(ctx, `SELECT employee_id, cancelled_at, days_milli FROM leave_grant WHERE id = ?`, id).Scan(&emp, &cancelled, &days)
		if errors.Is(err, sql.ErrNoRows) {
			return store.ErrNotFound
		}
		if err != nil {
			return err
		}
		if cancelled.Valid {
			return biz.State(CodeInvalidState, "この付与はすでに取り消されています。", "画面を再読み込みしてください。")
		}
		var used int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM leave_usage WHERE grant_id = ? AND cancelled_at IS NULL`, id).Scan(&used); err != nil {
			return err
		}
		if used > 0 {
			return biz.State(CodeHasUsage, "この付与から取得した休暇があるため、取り消せません。", "先に、その休暇の取消が必要かを確かめてください。")
		}
		if _, err := tx.ExecContext(ctx, `UPDATE leave_grant SET cancelled_at = ?, cancel_reason = ? WHERE id = ?`, timeutil.NowString(), r, id); err != nil {
			return err
		}
		return audit.Write(ctx, tx, actor.Entry(audit.ActionDelete, "leave_grant", id,
			fmt.Sprintf("休暇の付与（%s）を取り消しました", DaysText(days)), map[string]any{"employee_id": emp, "reason": r}))
	})
}

// ---------------------------------------------------------------------------
// 残りの日数
// ---------------------------------------------------------------------------

// Balance は休暇の種類ごとの残り。
type Balance struct {
	TypeID          int64   `json:"type_id"`
	TypeName        string  `json:"type_name"`
	TypeCode        string  `json:"type_code"`
	RemainingMilli  int     `json:"remaining_milli"` // 今日使える付与の残り
	PendingMilli    int     `json:"pending_milli"`   // 承認待ちの申請
	AvailableMilli  int     `json:"available_milli"` // 申請できる日数（残り − 承認待ち）
	NextExpiryOn    string  `json:"next_expiry_on"`
	NextExpiryMilli int     `json:"next_expiry_milli"`
	Grants          []Grant `json:"grants"`
}

// Balances は社員の、残りの日数を管理する休暇ごとの残りを返す。
func (s *Service) Balances(ctx context.Context, employeeID int64) ([]Balance, error) {
	q := s.db.Read()
	types, err := loadTypes(ctx, q, false)
	if err != nil {
		return nil, err
	}
	grants, err := s.Grants(ctx, employeeID)
	if err != nil {
		return nil, err
	}
	pending, err := pendingByType(ctx, q, employeeID)
	if err != nil {
		return nil, err
	}
	today := s.today()
	out := []Balance{}
	for _, t := range types {
		if !t.UsesBalance {
			continue
		}
		b := Balance{TypeID: t.ID, TypeName: t.Name, TypeCode: t.Code, Grants: []Grant{}, PendingMilli: pending[t.ID]}
		hasAny := false
		for _, g := range grants {
			if g.TypeID != t.ID {
				continue
			}
			hasAny = true
			b.Grants = append(b.Grants, g)
			if g.Cancelled || g.Expired || g.GrantedOn > today || g.RemainingMilli <= 0 {
				continue
			}
			b.RemainingMilli += g.RemainingMilli
			if b.NextExpiryOn == "" || g.ExpiresOn < b.NextExpiryOn {
				b.NextExpiryOn, b.NextExpiryMilli = g.ExpiresOn, g.RemainingMilli
			} else if g.ExpiresOn == b.NextExpiryOn {
				b.NextExpiryMilli += g.RemainingMilli
			}
		}
		if !t.IsActive && !hasAny {
			continue
		}
		b.AvailableMilli = b.RemainingMilli - b.PendingMilli
		out = append(out, b)
	}
	return out, nil
}

func pendingByType(ctx context.Context, q store.Queryer, employeeID int64) (map[int64]int, error) {
	rows, err := q.QueryContext(ctx, `
        SELECT leave_type_id, COALESCE(SUM(days_milli), 0) FROM leave_request
        WHERE employee_id = ? AND status IN ('draft', 'pending') GROUP BY leave_type_id`, employeeID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := map[int64]int{}
	for rows.Next() {
		var id int64
		var n int
		if err := rows.Scan(&id, &n); err != nil {
			return nil, err
		}
		out[id] = n
	}
	return out, rows.Err()
}

// ---------------------------------------------------------------------------
// 年次有給休暇の付与の提案
// ---------------------------------------------------------------------------

// Proposal は年次有給休暇の付与の予定 1 件。
type Proposal struct {
	Employee     Employee `json:"employee"`
	DueOn        string   `json:"due_on"`
	GrantIndex   int      `json:"grant_index"`
	ServiceText  string   `json:"service_text"`
	Days         int      `json:"days"`
	Proportional bool     `json:"proportional"`
	Overdue      bool     `json:"overdue"`
	Basis        string   `json:"basis"`
}

// ProposalView は付与の提案の画面。
type ProposalView struct {
	Items          []Proposal `json:"items"`
	MissingHiredOn []Employee `json:"missing_hired_on"`
	Note           string     `json:"note"`
	TypeID         int64      `json:"type_id"`
}

// dueDate は雇入れの日から数えた k 回目（0 = 6 か月）の付与の日を返す。
func dueDate(hired string, k int) string {
	t, ok := parseDate(hired)
	if !ok {
		return ""
	}
	d0 := anniversary(t, 6)
	if k > 0 {
		d0 = anniversary(d0, 12*k)
	}
	return d0.Format(timeutil.DateLayout)
}

func serviceText(k int) string {
	if k == 0 {
		return "6か月"
	}
	return fmt.Sprintf("%d年6か月", k)
}

// Proposals は、付与の日を過ぎても付与していない人と、30 日以内に付与の日が来る人を返す。
//
// 出勤率 8 割の要件は管理者が確かめる（提案から付与するときに確認を必須にする）。
func (s *Service) Proposals(ctx context.Context, vis rbac.Visibility) (*ProposalView, error) {
	q := s.db.Read()
	annual, err := typeByCode(ctx, q, CodeAnnual)
	if err != nil {
		return nil, err
	}
	clause, args := vis.DepartmentFilter("e.department_id", "e.id")
	rows, err := q.QueryContext(ctx, `
        SELECT `+employeeColumns+` FROM employee e LEFT JOIN department d ON d.id = e.department_id
        WHERE e.deleted_at IS NULL AND e.status <> 'retired' AND `+clause+`
        ORDER BY e.employee_no, e.id`, args...)
	if err != nil {
		return nil, err
	}
	var emps []Employee
	for rows.Next() {
		e, err := scanEmployee(rows)
		if err != nil {
			_ = rows.Close()
			return nil, err
		}
		emps = append(emps, e)
	}
	_ = rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	today := s.today()
	horizon := addDays(today, 30)

	// **法令の組は 1 回だけ読む。**以前は候補 1 件ごとに読み直していたため、
	// 社員が増えるほど読み直しと組み立てが増えていた（200 人で 141ms の大半）。
	// Book.For(date) は LoadLabor(date) と同じ組を返す
	book, err := legal.LoadLaborBook(ctx, q)
	if err != nil {
		return nil, err
	}
	// **すでに付与があるかも 1 回でまとめて引く。**以前は候補 1 件ごとに COUNT していた
	granted, err := grantedOnByEmployee(ctx, q, annual.ID, clause, args)
	if err != nil {
		return nil, err
	}

	v := &ProposalView{Items: []Proposal{}, MissingHiredOn: []Employee{}, TypeID: annual.ID,
		Note: "付与する前に、前の期間（初回は雇入れから6か月）の出勤率が8割以上であることを確かめてください（労働基準法 第39条第1項・第2項）。"}
	for _, e := range emps {
		if e.HiredOn == "" {
			v.MissingHiredOn = append(v.MissingHiredOn, e)
			continue
		}
		// 今日までに来た最後の付与の日と、次の付与の日
		latest := -1
		for k := 0; k < 80; k++ {
			d := dueDate(e.HiredOn, k)
			if d == "" || d > today {
				break
			}
			latest = k
		}
		candidates := []int{}
		if latest >= 0 {
			candidates = append(candidates, latest)
		}
		if next := latest + 1; dueDate(e.HiredOn, next) <= horizon {
			candidates = append(candidates, next)
		}
		for _, k := range candidates {
			due := dueDate(e.HiredOn, k)
			// その日以降の付与がすでにあるか（まとめて引いた一覧から見る。条件は元の COUNT と同じ）
			if hasGrantOnOrAfter(granted[e.ID], due) {
				continue
			}
			l, _ := book.For(due)
			days, prop := l.AnnualLeaveDays(k, e.WeeklyDays, e.WeeklyMinutes)
			if days == 0 {
				continue
			}
			key := "annual_leave_normal_days"
			if prop {
				key = "annual_leave_proportional_days"
			}
			v.Items = append(v.Items, Proposal{
				Employee: e, DueOn: due, GrantIndex: k, ServiceText: serviceText(k), Days: days,
				Proportional: prop, Overdue: due <= today, Basis: l.Reference(key),
			})
		}
	}
	sort.SliceStable(v.Items, func(i, j int) bool { return v.Items[i].DueOn < v.Items[j].DueOn })
	return v, nil
}

// ---------------------------------------------------------------------------
// 年5日の取得
// ---------------------------------------------------------------------------

// MandatoryItem は、年5日の取得の状況 1 件（付与日数が基準以上の付与ごと）。
type MandatoryItem struct {
	Employee       Employee `json:"employee"`
	GrantID        int64    `json:"grant_id"`
	GrantedOn      string   `json:"granted_on"`
	Deadline       string   `json:"deadline"`
	GrantDaysMilli int      `json:"grant_days_milli"`
	TakenMilli     int      `json:"taken_milli"`
	RequiredMilli  int      `json:"required_milli"`
	ShortMilli     int      `json:"short_milli"`
	DaysLeft       int      `json:"days_left"`
	Level          string   `json:"level"` // ok / info / caution / exceeded
	Message        string   `json:"message"`
	Basis          string   `json:"basis"`
}

// grantedOnByEmployee は、社員ごとの「取り消していない付与の日」を**1 回で**読む。
//
// 以前は候補 1 件ごとに COUNT していた。条件（種類・取消していない）は元のままにする。
func grantedOnByEmployee(ctx context.Context, q store.Queryer, typeID int64, clause string, args []any) (map[int64][]string, error) {
	a := make([]any, 0, len(args)+1)
	a = append(a, typeID)
	a = append(a, args...)
	rows, err := q.QueryContext(ctx, `
        SELECT g.employee_id, g.granted_on
          FROM leave_grant g
          JOIN employee e ON e.id = g.employee_id AND e.deleted_at IS NULL
         WHERE g.leave_type_id = ? AND g.cancelled_at IS NULL AND `+clause, a...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := map[int64][]string{}
	for rows.Next() {
		var id int64
		var on string
		if err := rows.Scan(&id, &on); err != nil {
			return nil, err
		}
		out[id] = append(out[id], on)
	}
	return out, rows.Err()
}

// hasGrantOnOrAfter は、その日以降の付与があるか（元の COUNT(*) > 0 と同じ判定）。
func hasGrantOnOrAfter(list []string, due string) bool {
	for _, on := range list {
		if on >= due {
			return true
		}
	}
	return false
}

// Mandatory は年5日の取得の状況を返す（付与から 1 年の期間中のものと、期限を過ぎて 90 日以内のもの）。
func (s *Service) Mandatory(ctx context.Context, vis rbac.Visibility) ([]MandatoryItem, error) {
	q := s.db.Read()
	today := s.today()
	l, _, err := legal.LoadLabor(ctx, q, today)
	if err != nil {
		return nil, err
	}
	annual, err := typeByCode(ctx, q, CodeAnnual)
	if err != nil {
		return nil, err
	}
	clause, args := vis.DepartmentFilter("e.department_id", "e.id")
	rows, err := q.QueryContext(ctx, `
        SELECT g.id, g.granted_on, g.days_milli, `+employeeColumns+`
        FROM leave_grant g
        JOIN employee e ON e.id = g.employee_id AND e.deleted_at IS NULL
        LEFT JOIN department d ON d.id = e.department_id
        WHERE g.leave_type_id = ? AND g.cancelled_at IS NULL AND g.days_milli >= ? AND g.granted_on <= ?
          AND `+clause+`
        ORDER BY g.granted_on, e.employee_no`,
		append([]any{annual.ID, l.MandatoryThreshold * 1000, today}, args...)...)
	if err != nil {
		return nil, err
	}
	type row struct {
		id        int64
		grantedOn string
		days      int
		emp       Employee
	}
	var list []row
	for rows.Next() {
		var r row
		var e Employee
		var dept sql.NullInt64
		if err := rows.Scan(&r.id, &r.grantedOn, &r.days, &e.ID, &e.EmployeeNo, &e.Name, &dept, &e.Department,
			&e.Status, &e.HiredOn, &e.WeeklyDays, &e.WeeklyMinutes); err != nil {
			_ = rows.Close()
			return nil, err
		}
		if dept.Valid {
			v := dept.Int64
			e.DepartmentID = &v
		}
		r.emp = e
		list = append(list, r)
	}
	_ = rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	out := []MandatoryItem{}
	required := l.MandatoryDays * 1000
	for _, r := range list {
		t, _ := parseDate(r.grantedOn)
		deadline := anniversary(t, 12).AddDate(0, 0, -1).Format(timeutil.DateLayout)
		if deadline < addDays(today, -90) {
			continue
		}
		var taken int
		if err := q.QueryRowContext(ctx, `
            SELECT COALESCE(SUM(d.days_milli), 0) FROM leave_request_day d
            JOIN leave_request rq ON rq.id = d.request_id
            WHERE rq.employee_id = ? AND rq.leave_type_id = ? AND rq.status = 'approved' AND d.day BETWEEN ? AND ?`,
			r.emp.ID, annual.ID, r.grantedOn, deadline).Scan(&taken); err != nil {
			return nil, err
		}
		item := MandatoryItem{Employee: r.emp, GrantID: r.id, GrantedOn: r.grantedOn, Deadline: deadline,
			GrantDaysMilli: r.days, TakenMilli: taken, RequiredMilli: required, Basis: l.Reference("annual_leave_mandatory_days")}
		if short := required - taken; short > 0 {
			item.ShortMilli = short
		}
		dl, _ := parseDate(deadline)
		td, _ := parseDate(today)
		item.DaysLeft = int(dl.Sub(td).Hours() / 24)
		switch {
		case item.ShortMilli == 0:
			item.Level = "ok"
			item.Message = fmt.Sprintf("%s 取得済み（予定を含む）", DaysText(taken))
		case deadline < today:
			item.Level = "exceeded"
			item.Message = fmt.Sprintf("期限（%s）までに %s を取得できていません（取得 %s）。ご確認ください。", jpDateYear(deadline), DaysText(required), DaysText(taken))
		case item.DaysLeft <= 90:
			item.Level = "caution"
			item.Message = fmt.Sprintf("期限（%s）まであと %d 日です。あと %s の取得が必要です。", jpDateYear(deadline), item.DaysLeft, DaysText(item.ShortMilli))
		default:
			item.Level = "info"
			item.Message = fmt.Sprintf("期限（%s）までに、あと %s の取得が必要です。", jpDateYear(deadline), DaysText(item.ShortMilli))
		}
		out = append(out, item)
	}
	return out, nil
}

// ---------------------------------------------------------------------------
// 年次有給休暇管理簿
// ---------------------------------------------------------------------------

// LedgerRow は年次有給休暇管理簿の 1 行（付与 1 件ごと）。
type LedgerRow struct {
	Employee       Employee `json:"employee"`
	GrantedOn      string   `json:"granted_on"`
	ExpiresOn      string   `json:"expires_on"`
	GrantDaysMilli int      `json:"grant_days_milli"`
	TakenDates     []string `json:"taken_dates"`
	TakenMilli     int      `json:"taken_milli"`
	RemainingMilli int      `json:"remaining_milli"`
	Basis          string   `json:"basis"`
	Cancelled      bool     `json:"cancelled"`
}

// Ledger は年次有給休暇管理簿（基準日・日数・取得した日）を返す。取り消した付与も「取消」として残す。
func (s *Service) Ledger(ctx context.Context, vis rbac.Visibility) ([]LedgerRow, error) {
	q := s.db.Read()
	annual, err := typeByCode(ctx, q, CodeAnnual)
	if err != nil {
		return nil, err
	}
	clause, args := vis.DepartmentFilter("e.department_id", "e.id")
	rows, err := q.QueryContext(ctx, `
        SELECT g.id, g.granted_on, g.expires_on, g.days_milli, g.basis, g.cancelled_at IS NOT NULL, `+employeeColumns+`
        FROM leave_grant g
        JOIN employee e ON e.id = g.employee_id AND e.deleted_at IS NULL
        LEFT JOIN department d ON d.id = e.department_id
        WHERE g.leave_type_id = ? AND `+clause+`
        ORDER BY e.employee_no, e.id, g.granted_on, g.id`, append([]any{annual.ID}, args...)...)
	if err != nil {
		return nil, err
	}
	type grantRow struct {
		id  int64
		row LedgerRow
	}
	var grants []grantRow
	for rows.Next() {
		var g grantRow
		var e Employee
		var dept sql.NullInt64
		var cancelled int
		if err := rows.Scan(&g.id, &g.row.GrantedOn, &g.row.ExpiresOn, &g.row.GrantDaysMilli, &g.row.Basis, &cancelled,
			&e.ID, &e.EmployeeNo, &e.Name, &dept, &e.Department, &e.Status, &e.HiredOn, &e.WeeklyDays, &e.WeeklyMinutes); err != nil {
			_ = rows.Close()
			return nil, err
		}
		if dept.Valid {
			v := dept.Int64
			e.DepartmentID = &v
		}
		g.row.Employee, g.row.Cancelled = e, cancelled == 1
		grants = append(grants, g)
	}
	_ = rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	today := s.today()
	out := []LedgerRow{}
	for _, g := range grants {
		urows, err := q.QueryContext(ctx, `
            SELECT u.used_on, u.days_milli FROM leave_usage u
            WHERE u.grant_id = ? AND u.cancelled_at IS NULL ORDER BY u.used_on, u.id`, g.id)
		if err != nil {
			return nil, err
		}
		row := g.row
		row.TakenDates = []string{}
		for urows.Next() {
			var day string
			var m int
			if err := urows.Scan(&day, &m); err != nil {
				_ = urows.Close()
				return nil, err
			}
			label := day
			if m < 1000 {
				label += "（半日）"
			}
			row.TakenDates = append(row.TakenDates, label)
			row.TakenMilli += m
		}
		_ = urows.Close()
		if err := urows.Err(); err != nil {
			return nil, err
		}
		if !row.Cancelled && row.ExpiresOn >= today {
			row.RemainingMilli = row.GrantDaysMilli - row.TakenMilli
		}
		out = append(out, row)
	}
	return out, nil
}

// ---------------------------------------------------------------------------
// 週の所定労働（比例付与の判断に使う）
// ---------------------------------------------------------------------------

// SetWorkPattern は社員の週の所定労働日数・時間を変更する。
func (s *Service) SetWorkPattern(ctx context.Context, employeeID int64, days, minutes int, actor biz.Actor) error {
	errs := map[string]string{}
	if days < 0 || days > 7 {
		errs["weekly_days"] = "週の所定労働日数は 0〜7 日で入力してください。"
	}
	if minutes < 0 || minutes > 7*24*60 {
		errs["weekly_minutes"] = "週の所定労働時間が正しくありません。"
	}
	if len(errs) > 0 {
		return biz.Invalid(errs)
	}
	return s.db.Tx(ctx, func(tx *sql.Tx) error {
		emp, err := loadEmployee(ctx, tx, employeeID)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
            UPDATE employee SET weekly_work_days = ?, weekly_work_minutes = ?, updated_at = ?, updated_by = ?, version = version + 1
            WHERE id = ?`, days, minutes, timeutil.NowString(), actor.UserID, emp.ID); err != nil {
			return err
		}
		return audit.Write(ctx, tx, actor.Entry(audit.ActionUpdate, "employee", emp.ID,
			fmt.Sprintf("%s さんの週の所定労働を変更しました（週 %d 日・%s）", emp.Name, days, legal.FormatMinutes(minutes)),
			map[string]any{"before": map[string]int{"days": emp.WeeklyDays, "minutes": emp.WeeklyMinutes},
				"after": map[string]int{"days": days, "minutes": minutes}}))
	})
}
