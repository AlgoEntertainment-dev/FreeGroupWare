package attendance

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"

	"gyomu/app/internal/legal"
	"gyomu/app/internal/modules"
	"gyomu/app/internal/notify"
	"gyomu/app/internal/rbac"
	"gyomu/app/internal/store"
	"gyomu/app/internal/timeutil"
)

// 36 協定の上限に近づいた・超えたときのお知らせ（open-issues P3-8）。
//
//   - 会社の設定で 36 協定を「結んでいる」とし、協定の時間を入れている会社だけ。未設定・結んでいない設定・
//     未対応の労働時間制の会社には送らない（上限と照らせない。誤った安心・誤った警告を出さない）
//   - 段階は勤務表の警告と同じ: 協定の時間の warn_percent%（既定 80%）以上で「近づいています」、超えたら「超えました」
//   - 宛先は本人と、その人の勤怠を部署・全社の範囲で見られる人（管理者・部門長など。権限の範囲は rbac で判断）
//   - 同じ社員・同じ月・同じ上限・同じ段階は 1 回だけ（attendance_overtime_alert に印）。「超えた」を送った月は
//     あとから「近づいた」を送らない。年の上限は、上回っている間は月に 1 回まで知らせる
//   - 確かめるのは、退勤の打刻・修正の反映（本人の申請・管理者の修正・承認）のときと、1 時間ごとの見回り（ScanOvertime）

// NotifyKindOvertime は、36 協定の上限に近づいた・超えたときのお知らせの種類（notification.kind）。
// お知らせの宛先の設定（種類ごとの宛先）とつなぐときも、この値を種類の鍵にする。
const NotifyKindOvertime = "attendance_overtime"

// お知らせの対象（36 協定のどの時間と照らしたか）。
const (
	alertMonth        = "month"         // 1 か月の時間外労働（協定の時間）
	alertSpecialMonth = "special_month" // 1 か月の時間外労働と休日労働の合計（特別条項の時間）
	alertYear         = "year"          // 1 年の時間外労働（協定の時間。特別条項があればその時間）
)

// overtimeAlert は、36 協定の時間に近づいた・超えたこと 1 件。時間は分。
type overtimeAlert struct {
	Target string
	Level  string // LevelCaution（近づいた）/ LevelExceeded（超えた）
	Limit  int
	Value  int
	// Special は特別条項があること（月の協定の時間は、特別条項の範囲なら超えられる）
	Special bool
}

// alertsApply は、36 協定のお知らせを出す会社の設定かを返す。
func alertsApply(st Settings) bool {
	return IsSupportedSystem(st.IrregularSystem) && st.AgreementEnabled != nil && *st.AgreementEnabled
}

// overtimeAlerts は、会社の 36 協定の時間と、月・年の時間外労働（と月の休日労働）から、お知らせの対象を返す。
func overtimeAlerts(st Settings, monthOT, monthHol, yearOT int) []overtimeAlert {
	if !alertsApply(st) {
		return nil
	}
	level := func(v, lim int) string {
		switch {
		case lim <= 0:
			return ""
		case v > lim:
			return LevelExceeded
		case v > 0 && v >= lim*st.WarnPercent/100:
			return LevelCaution
		}
		return ""
	}
	var out []overtimeAlert
	add := func(target string, v, lim int) {
		if lv := level(v, lim); lv != "" {
			out = append(out, overtimeAlert{Target: target, Level: lv, Limit: lim, Value: v, Special: st.SpecialClause})
		}
	}
	if st.AgreementMonthMinutes != nil {
		add(alertMonth, monthOT, *st.AgreementMonthMinutes)
	}
	if st.SpecialClause && st.SpecialMonthMinutes != nil {
		add(alertSpecialMonth, monthOT+monthHol, *st.SpecialMonthMinutes)
	}
	switch {
	case st.SpecialClause && st.SpecialYearMinutes != nil:
		add(alertYear, yearOT, *st.SpecialYearMinutes)
	case st.AgreementYearMinutes != nil:
		add(alertYear, yearOT, *st.AgreementYearMinutes)
	}
	return out
}

// alertSeverity はお知らせの重要度。月の協定の時間は、特別条項があれば超えても範囲内のことがあるため「注意」に留める。
func alertSeverity(a overtimeAlert) string {
	if a.Level == LevelExceeded && !(a.Target == alertMonth && a.Special) {
		return notify.SeverityCritical
	}
	return notify.SeverityWarn
}

// alertText はお知らせの件名と本文を作る。self なら本人あて（名前を付けない）。
//
// 断定しない（「違反」とは書かない）。どの上限か・いまの時間・上限までの差を示し、確認を促す。
func alertText(a overtimeAlert, warnPercent int, empName, period, yearStart string, self bool) (title, body string) {
	fm := legal.FormatMinutes
	var what, limit, value string
	switch a.Target {
	case alertSpecialMonth:
		what = "時間外労働と休日労働の合計"
		limit = fmt.Sprintf("36協定の特別条項の月の上限（%s）", fm(a.Limit))
		value = fmt.Sprintf("%s分の時間外労働と休日労働の合計は %s です", monthText(period), fm(a.Value))
	case alertYear:
		what = "時間外労働"
		limit = fmt.Sprintf("36協定の年の上限（%s）", fm(a.Limit))
		value = fmt.Sprintf("%s分から%s分までの時間外労働の合計は %s です", monthText(yearStart), monthText(period), fm(a.Value))
	default:
		what = "時間外労働"
		limit = fmt.Sprintf("36協定の月の上限（%s）", fm(a.Limit))
		value = fmt.Sprintf("%s分の時間外労働は %s です", monthText(period), fm(a.Value))
	}
	subject := what + "が"
	if !self {
		subject = empName + " さんの" + what + "が"
	}
	switch {
	case a.Level == LevelExceeded:
		title = subject + limit + "を超えました"
		body = fmt.Sprintf("%s（%s 超えています）。", value, fm(a.Value-a.Limit))
		if a.Target == alertMonth && a.Special {
			body += "特別条項の範囲内か（時間と回数）をご確認ください。"
		} else {
			body += "勤務表で内容をご確認ください。"
		}
	case warnPercent >= 100:
		title = subject + limit + "に達しました"
		body = value + "。勤務表で内容をご確認ください。"
	default:
		title = fmt.Sprintf("%s%sの%d%%に近づいています", subject, limit, warnPercent)
		body = fmt.Sprintf("%s（上限まで あと %s）。勤務表で内容をご確認ください。", value, fm(a.Limit-a.Value))
	}
	body += "数字は勤怠の記録から計算したもので、上限は「勤怠の設定」の36協定の時間です。"
	return title, body
}

// sentAlertLevels は、社員のその月に送った段階（対象ごとに最も強いもの）を返す。
func sentAlertLevels(ctx context.Context, q store.Queryer, employeeID int64, period string) (map[string]string, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT target, level FROM attendance_overtime_alert WHERE employee_id = ? AND period = ?`, employeeID, period)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := map[string]string{}
	for rows.Next() {
		var target, level string
		if err := rows.Scan(&target, &level); err != nil {
			return nil, err
		}
		if levelRank(level) > levelRank(out[target]) {
			out[target] = level
		}
	}
	return out, rows.Err()
}

func scanUserIDs(rows *sql.Rows) ([]int64, error) {
	defer func() { _ = rows.Close() }()
	var out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// employeeUserIDs は、社員にひも付いた使えるユーザー（本人）を返す。
func employeeUserIDs(ctx context.Context, q store.Queryer, employeeID int64) ([]int64, error) {
	rows, err := q.QueryContext(ctx, `
        SELECT id FROM app_user WHERE employee_id = ? AND is_active = 1 AND deleted_at IS NULL ORDER BY id`, employeeID)
	if err != nil {
		return nil, err
	}
	return scanUserIDs(rows)
}

// attendanceManagers は、社員の勤怠を部署・全社の範囲で見られる人（管理者・部門長など）の利用者 ID を返す。
//
// 勤怠の一覧と同じ仕組みで判断する: 権限 attendance.record:read を「自分」より広い範囲で持ち、
// その範囲（rbac の Resolve）に社員が入る人。exclude の人（本人）は除く。
func attendanceManagers(ctx context.Context, q store.Queryer, emp *EmployeeRef, exclude []int64) ([]int64, error) {
	// 権限の判定と同じ v_user_permission で絞る（人ごとに個別に設定した人を含む）
	rows, err := q.QueryContext(ctx, `
        SELECT DISTINCT u.id FROM app_user u
        JOIN v_user_permission vp ON vp.user_id = u.id
        WHERE u.is_active = 1 AND u.deleted_at IS NULL AND vp.permission = ? AND vp.scope <> ?
        ORDER BY u.id`, rbac.PermAttendanceRead, string(rbac.ScopeSelf))
	if err != nil {
		return nil, err
	}
	// 1 本の接続で動くトランザクションの中でも使うため、行を読み切ってから次を問い合わせる
	ids, err := scanUserIDs(rows)
	if err != nil {
		return nil, err
	}
	skip := map[int64]bool{}
	for _, id := range exclude {
		skip[id] = true
	}
	var out []int64
	for _, id := range ids {
		if skip[id] {
			continue
		}
		p, err := rbac.LoadPrincipal(ctx, q, id)
		if errors.Is(err, store.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		scope, ok := p.Can(rbac.PermAttendanceRead)
		if !ok || scope == rbac.ScopeSelf {
			continue
		}
		vis, err := p.Resolve(ctx, q, scope)
		if err != nil {
			return nil, err
		}
		if vis.AllowsEmployee(emp.ID, emp.DepartmentID) {
			out = append(out, id)
		}
	}
	return out, nil
}

// alertOvertime は、社員のその月（period）の時間外労働を 36 協定の時間と照らし、まだ知らせていない段階なら
// 本人と勤怠を見る立場の人へ知らせる。戻り値は作ったお知らせの数。
//
// 送った印（attendance_overtime_alert）とお知らせは同じトランザクションで作る（片方だけ残らない）。
// 宛先が 1 人もいなくても印は残す（同じ段階を何度も確かめ直さない）。
func alertOvertime(ctx context.Context, tx *sql.Tx, st Settings, employeeID int64, period string) (int, error) {
	if !alertsApply(st) {
		return 0, nil
	}
	ys := agreementYearStart(period, st.AgreementStartMonth)
	totals, err := periodTotals(ctx, tx, employeeID, ys, period)
	if err != nil {
		return 0, err
	}
	yearOT := 0
	for _, t := range totals {
		yearOT += t.ot
	}
	cur := totals[period]
	alerts := overtimeAlerts(st, cur.ot, cur.hol, yearOT)
	if len(alerts) == 0 {
		return 0, nil
	}
	sent, err := sentAlertLevels(ctx, tx, employeeID, period)
	if err != nil {
		return 0, err
	}
	var todo []overtimeAlert
	for _, a := range alerts {
		if levelRank(sent[a.Target]) < levelRank(a.Level) {
			todo = append(todo, a)
		}
	}
	if len(todo) == 0 {
		return 0, nil
	}

	emp, err := loadEmployee(ctx, tx, employeeID)
	if err != nil {
		return 0, err
	}
	self, err := employeeUserIDs(ctx, tx, employeeID)
	if err != nil {
		return 0, err
	}
	managers, err := attendanceManagers(ctx, tx, emp, self)
	if err != nil {
		return 0, err
	}
	link := fmt.Sprintf("/attendance?employee_id=%d&period=%s", employeeID, period)
	now := timeutil.NowString()
	created := 0
	for _, a := range todo {
		res, err := tx.ExecContext(ctx, `
            INSERT INTO attendance_overtime_alert (employee_id, period, target, level, limit_minutes, value_minutes, notified_at)
            VALUES (?, ?, ?, ?, ?, ?, ?)`, employeeID, period, a.Target, a.Level, a.Limit, a.Value, now)
		if err != nil {
			return created, err
		}
		id, err := res.LastInsertId()
		if err != nil {
			return created, err
		}
		for _, to := range []struct {
			users []int64
			self  bool
		}{{self, true}, {managers, false}} {
			if len(to.users) == 0 {
				continue
			}
			title, body := alertText(a, st.WarnPercent, emp.Name, period, ys, to.self)
			nid, err := notify.Create(ctx, tx, notify.New{
				Kind: NotifyKindOvertime, Severity: alertSeverity(a), Title: title, Body: body, LinkPath: link,
				SourceModule: modules.Attendance, SourceType: "attendance_overtime_alert", SourceID: &id,
				UserIDs: to.users,
			})
			if err != nil {
				return created, err
			}
			if nid > 0 {
				created++
			}
		}
	}
	return created, nil
}

// alertOvertimeInTx は、打刻・修正を保存するトランザクションの中で 36 協定のお知らせを確かめる。
//
// お知らせの失敗で打刻・修正そのものを止めないよう SAVEPOINT で囲み、失敗したらお知らせの分だけ取り消す
// （印も残らないため、1 時間ごとの見回りでやり直す）。保存そのものが取り消されたときは、お知らせも残らない。
func alertOvertimeInTx(ctx context.Context, tx *sql.Tx, st Settings, employeeID int64, period string) {
	if !alertsApply(st) {
		return
	}
	if _, err := tx.ExecContext(ctx, `SAVEPOINT overtime_alert`); err != nil {
		slog.Warn("36協定のお知らせを確かめられませんでした（1時間ごとの見回りでやり直します）", "employee_id", employeeID, "error", err)
		return
	}
	if _, err := alertOvertime(ctx, tx, st, employeeID, period); err != nil {
		slog.Warn("36協定のお知らせを作れませんでした（1時間ごとの見回りでやり直します）",
			"employee_id", employeeID, "period", period, "error", err)
		_, _ = tx.ExecContext(ctx, `ROLLBACK TO overtime_alert`)
	}
	_, _ = tx.ExecContext(ctx, `RELEASE overtime_alert`)
}

// OvertimeScanResult は、36 協定のお知らせの見回りの結果。
type OvertimeScanResult struct {
	Checked  int `json:"checked"`
	Notified int `json:"notified"`
}

// ScanOvertime は、今日を含む月について、記録のある在籍中の社員の時間外労働を 36 協定の時間と照らし、
// 近づいた・超えた人を知らせる（起動の少し後と 1 時間ごと。cmd/gyomu）。
//
// 協定の時間を変えたときや、月が替わったとき（年の上限）も、ここで拾う。何度呼んでも、同じ社員・同じ月・
// 同じ段階は 1 回だけ知らせる。1 人で失敗しても、ほかの人は続ける。
func (s *Service) ScanOvertime(ctx context.Context) (OvertimeScanResult, error) {
	var res OvertimeScanResult
	q := s.db.Read()
	if ok, err := modules.IsEnabled(ctx, q, modules.Attendance); err != nil || !ok {
		return res, err
	}
	st, err := loadSettings(ctx, q)
	if err != nil {
		return res, err
	}
	if !alertsApply(st) {
		return res, nil
	}
	period := PeriodOf(s.today(), st.ClosingDay).Label
	ys := agreementYearStart(period, st.AgreementStartMonth)
	rows, err := q.QueryContext(ctx, `
        SELECT DISTINCT d.employee_id FROM attendance_day d
        JOIN employee e ON e.id = d.employee_id
        WHERE d.period >= ? AND d.period <= ? AND e.deleted_at IS NULL AND e.status <> 'retired'
        ORDER BY d.employee_id`, ys, period)
	if err != nil {
		return res, err
	}
	ids, err := scanUserIDs(rows)
	if err != nil {
		return res, err
	}
	var errs []error
	for _, id := range ids {
		var n int
		err := s.db.Tx(ctx, func(tx *sql.Tx) error {
			var err error
			n, err = alertOvertime(ctx, tx, st, id, period)
			return err
		})
		if err != nil {
			errs = append(errs, fmt.Errorf("社員 %d: %w", id, err))
			continue
		}
		res.Checked++
		res.Notified += n
	}
	return res, errors.Join(errs...)
}
