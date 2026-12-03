package attendance

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"gyomu/app/internal/audit"
	"gyomu/app/internal/biz"
	"gyomu/app/internal/rbac"
	"gyomu/app/internal/store"
	"gyomu/app/internal/timeutil"
)

// ---------------------------------------------------------------------------
// 月の締め・締めの解除・締め直し・給与計算へ渡した印
// ---------------------------------------------------------------------------
//
//   - 締められない理由（解消してから締める。理由を入れても締めない）: 期間が終わっていない・前の月を締めていない・
//     退勤の打刻が無い日・承認待ちの勤怠の修正・承認待ちの休暇。締めたあとは承認で反映できず、申請が宙に浮くため
//   - 理由を入れれば締められる警告: 設定の変更（勤務の型・シフト・カレンダーなど）が反映されていない日。
//     理由は締めの記録と操作履歴に残す
//   - 知らせるだけの警告: 記録の無い出勤日（欠勤として数える。打刻の忘れかもしれない）・36 協定・休憩が短い日
//   - 締めた月は変えられない（アプリで確かめ、DB の trigger でも拒否）。締めるたびに集計と日ごとの写しを残す
//   - 締めの解除と、前に締めた月をもう一度締める（締め直し）は、締めとは別の権限（attendance.month:reclose）。
//     解除には理由が要る。締め直しでは前の締めとの差を示して残し、給与計算へ渡したあとなら「渡し直しが必要」を記録する

// CloseWarning は締めの画面に出す未処理の警告 1 件。
type CloseWarning struct {
	// Kind は absent（記録の無い出勤日）/ pending（設定の変更が反映されていない日）/ agreement（36 協定）/ break（休憩）
	Kind string `json:"kind"`
	Text string `json:"text"`
	// Overridable は、理由を入れれば締められる（入れなければ締めない）警告
	Overridable bool `json:"overridable"`
}

// CloseRow は締めの画面の 1 人分。
type CloseRow struct {
	Employee      EmployeeRef  `json:"employee"`
	Status        string       `json:"status"` // open / closed / reopened
	StatusLabel   string       `json:"status_label"`
	ClosedAt      string       `json:"closed_at"`
	ClosedBy      string       `json:"closed_by"`
	ReopenReason  string       `json:"reopen_reason"`
	Problems      []string     `json:"problems"`
	Closable      bool         `json:"closable"`
	Reopenable    bool         `json:"reopenable"`
	Summary       MonthSummary `json:"summary"`
	WarningLevel  string       `json:"warning_level"`
	WarningTitles []string     `json:"warning_titles"`
	// Warnings は締めを止めない（または理由を入れれば締められる）未処理の警告
	Warnings []CloseWarning `json:"warnings"`
	// PendingDays は設定の変更が反映されていない日の数（あれば、締めるときに理由が要る）
	PendingDays   int  `json:"pending_days"`
	NeedsOverride bool `json:"needs_override"`
	// Reclose は、前に締めたことがあり、締めると締め直しになること（締め直しの権限・理由・再認証が要る）
	Reclose             bool   `json:"reclose"`
	CloseCount          int    `json:"close_count"`
	OverrideReason      string `json:"override_reason"`
	PayrollExportedAt   string `json:"payroll_exported_at"`
	PayrollExportedBy   string `json:"payroll_exported_by"`
	PayrollResendNeeded bool   `json:"payroll_resend_needed"`
	// 会計へ渡した印と渡し直しの要否（給与と同じ形）
	AccountingExportedAt   string `json:"accounting_exported_at"`
	AccountingExportedBy   string `json:"accounting_exported_by"`
	AccountingResendNeeded bool   `json:"accounting_resend_needed"`
	// UnconfirmedDays は未確認の日の数（締めを止める）
	UnconfirmedDays int `json:"unconfirmed_days"`
}

// CloseOverview は締めの画面。
type CloseOverview struct {
	Period      Period     `json:"period"`
	Title       string     `json:"title"`
	Prev        string     `json:"prev"`
	Next        string     `json:"next"`
	PeriodEnded bool       `json:"period_ended"`
	Rows        []CloseRow `json:"rows"`
	Disclaimer  string     `json:"disclaimer"`
	// Calculation は時間外などを計算しているか。false なら締めるときに確認の印が要る（CloseInput.AcknowledgeUnsupported）
	Calculation CalcStatus `json:"calculation"`
	// CanReclose は、締めの解除・締め直しができる人か（HTTP 層が権限から入れる）
	CanReclose bool `json:"can_reclose"`
	// RecloseNote は、締め直しのときに画面へ必ず出す説明（権限・再認証・理由・記録）
	RecloseNote string `json:"reclose_note"`
	// UnconfirmedNote は「未確認の日」の説明
	UnconfirmedNote string `json:"unconfirmed_note"`
}

// RecloseNote は締め直しについて画面に必ず出す説明。
const RecloseNote = "締めの解除と締め直しは、締めとは別の権限（「締めの解除・締め直し」）が要ります。" +
	"管理者でも、この権限が無ければできません。締め直すときは、パスワードの確認（再認証）と理由が要り、" +
	"だれが・いつ・どの月を締め直したか、前の締めから何が変わったかを記録に残します。"

// CloseResult は締めの結果。
type CloseResult struct {
	Closed   []string `json:"closed"`
	Reclosed []string `json:"reclosed"`
	// ResendNeeded は、給与計算へ渡し直しが必要になった人
	ResendNeeded []string `json:"resend_needed"`
	// AccountingResendNeeded は、会計へ渡し直しが必要になった人
	AccountingResendNeeded []string          `json:"accounting_resend_needed"`
	Skipped                []SkippedEmployee `json:"skipped"`
	Message                string            `json:"message"`
}

// SkippedEmployee は締められなかった人と理由。
type SkippedEmployee struct {
	Name    string   `json:"name"`
	Reasons []string `json:"reasons"`
}

var monthStatusLabels = map[string]string{"open": "未締め", "closed": "締め済み", "reopened": "締めを解除"}

// problemsFor は締められない理由を返す（空なら締められる）。
func problemsFor(ctx context.Context, q store.Queryer, employeeID int64, p Period, today string) ([]string, error) {
	out := []string{}
	if p.To >= today {
		out = append(out, fmt.Sprintf("期間がまだ終わっていません（%s まで）。", jpDate(p.To)))
	}

	rows, err := q.QueryContext(ctx, `
        SELECT work_date FROM attendance_day
        WHERE employee_id = ? AND work_date BETWEEN ? AND ? AND clock_in IS NOT NULL AND clock_out IS NULL
        ORDER BY work_date`, employeeID, p.From, p.To)
	if err != nil {
		return nil, err
	}
	var dates []string
	for rows.Next() {
		var d string
		if err := rows.Scan(&d); err != nil {
			_ = rows.Close()
			return nil, err
		}
		dates = append(dates, jpDate(d))
	}
	_ = rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(dates) > 0 {
		out = append(out, "退勤の打刻が無い日があります（"+strings.Join(dates, "、")+"）。修正してから締めてください。")
	}

	var n int
	if err := q.QueryRowContext(ctx, `
        SELECT COUNT(*) FROM attendance_correction
        WHERE employee_id = ? AND work_date BETWEEN ? AND ? AND status IN ('draft', 'pending')`,
		employeeID, p.From, p.To).Scan(&n); err != nil {
		return nil, err
	}
	if n > 0 {
		out = append(out, fmt.Sprintf("承認待ちの勤怠の修正申請があります（%d 件）。", n))
	}
	if err := q.QueryRowContext(ctx, `
        SELECT COUNT(DISTINCT r.id) FROM leave_request r
        JOIN leave_request_day d ON d.request_id = r.id
        WHERE r.employee_id = ? AND r.status = 'pending' AND d.day BETWEEN ? AND ?`,
		employeeID, p.From, p.To).Scan(&n); err != nil {
		return nil, err
	}
	if n > 0 {
		out = append(out, fmt.Sprintf("承認待ちの休暇の申請があります（%d 件）。", n))
	}

	var earlier sql.NullString
	if err := q.QueryRowContext(ctx, `
        SELECT MIN(d.period) FROM attendance_day d
        WHERE d.employee_id = ? AND d.period < ?
          AND NOT EXISTS (SELECT 1 FROM attendance_month m
                          WHERE m.employee_id = d.employee_id AND m.period = d.period AND m.status = 'closed')`,
		employeeID, p.Label).Scan(&earlier); err != nil {
		return nil, err
	}
	if earlier.Valid && earlier.String != "" {
		out = append(out, fmt.Sprintf("前の月（%s分）が締められていません。古い月から順に締めてください。", monthText(earlier.String)))
	}
	return out, nil
}

func laterClosed(ctx context.Context, q store.Queryer, employeeID int64, period string) (string, error) {
	var later sql.NullString
	err := q.QueryRowContext(ctx, `
        SELECT MIN(period) FROM attendance_month
        WHERE employee_id = ? AND period > ? AND status = 'closed'`, employeeID, period).Scan(&later)
	return later.String, err
}

// limitList は並びの先頭 n 件と「ほか m 件」を返す。
func limitList(items []string, n int) []string {
	if len(items) <= n {
		return items
	}
	return append(append([]string{}, items[:n]...), fmt.Sprintf("ほか %d 日", len(items)-n))
}

// unconfirmedDates は「未確認」の日（締めを止める）を日付の文字で返す。
func unconfirmedDates(md *monthData) []string {
	var out []string
	for _, d := range md.days {
		if d.Unconfirmed {
			out = append(out, d.DateText)
		}
	}
	return out
}

// unconfirmedProblem は、未確認の日があるときの「締められない理由」。
func unconfirmedProblem(dates []string) string {
	return fmt.Sprintf("未確認の日が %d 日あります（%s）。打刻も休暇も欠勤の登録も無い出勤日です。"+
		"「未確認の日」の画面で、欠勤・確認済み・代替記録のどれかを選んで片づけてから締めてください"+
		"（働いた時間が分かっている日は、先に勤務表の「修正」で時刻を入れてください）。",
		len(dates), strings.Join(limitList(dates, 8), "、"))
}

// closeWarnings は締めを止めない（または理由を入れれば締められる）未処理の警告を返す。
func closeWarnings(md *monthData, ws []Warning, pending int) []CloseWarning {
	out := []CloseWarning{}
	var absent []string
	shortBreak := 0
	for _, d := range md.days {
		if d.Absent {
			absent = append(absent, d.DateText)
		}
		for _, n := range d.Notes {
			if strings.HasPrefix(n, "休憩が") {
				shortBreak++
				break
			}
		}
	}
	if pending > 0 {
		out = append(out, CloseWarning{Kind: "pending", Overridable: true, Text: fmt.Sprintf(
			"設定の変更（勤務の型・シフト・会社カレンダーなど）が反映されていない日が %d 日あります。「勤務の型」の画面の「設定の変更を反映」で反映するか、反映しないまま締める理由を入れてください。", pending)})
	}
	if len(absent) > 0 {
		out = append(out, CloseWarning{Kind: "absent", Text: fmt.Sprintf(
			"欠勤として登録した日が %d 日あります（%s）。給与の控除の候補に入ります。内容をご確認ください。",
			len(absent), strings.Join(limitList(absent, 8), "、"))})
	}
	for _, w := range ws {
		if w.Level == LevelExceeded || w.Level == LevelCaution {
			out = append(out, CloseWarning{Kind: "agreement", Text: w.Title})
		}
	}
	if shortBreak > 0 {
		out = append(out, CloseWarning{Kind: "break", Text: fmt.Sprintf("休憩が法定の時間より短い日が %d 日あります。", shortBreak)})
	}
	return out
}

// CloseOverview は締めの画面の内容を返す。
func (s *Service) CloseOverview(ctx context.Context, vis rbac.Visibility, label string) (*CloseOverview, error) {
	q := s.db.Read()
	e, err := newEnv(ctx, q, nil)
	if err != nil {
		return nil, err
	}
	today := s.today()
	if label == "" {
		// 既定は「締められる最新の月」＝ 今日を含む月の前の月
		label = shiftLabel(e.period(today).Label, -1)
	}
	p, err := PeriodByLabel(label, e.settings.ClosingDay)
	if err != nil {
		return nil, err
	}
	emps, err := listEmployees(ctx, q, vis, p)
	if err != nil {
		return nil, err
	}
	v := &CloseOverview{Period: p, Title: PeriodTitle(p), Prev: shiftLabel(label, -1), Next: shiftLabel(label, 1),
		PeriodEnded: p.To < today, Rows: []CloseRow{}, Disclaimer: Disclaimer, Calculation: calcStatus(e.settings),
		RecloseNote: RecloseNote, UnconfirmedNote: UnconfirmedNote}
	for i := range emps {
		emp := &emps[i]
		md, err := s.buildMonth(ctx, q, e, emp, p)
		if err != nil {
			return nil, err
		}
		ws, err := s.warnings(ctx, q, e, emp.ID, p, md)
		if err != nil {
			return nil, err
		}
		ms := md.status
		row := CloseRow{Employee: *emp, Status: ms.Status, StatusLabel: monthStatusLabels[ms.Status],
			ClosedAt: ms.ClosedAt, ClosedBy: ms.ClosedBy, ReopenReason: ms.ReopenReason,
			Problems: []string{}, Summary: md.summary, WarningLevel: MaxLevel(ws), WarningTitles: []string{},
			Warnings: []CloseWarning{}, Reclose: ms.closedBefore(), CloseCount: ms.CloseCount, OverrideReason: ms.OverrideReason,
			PayrollExportedAt: ms.PayrollExportedAt, PayrollExportedBy: ms.PayrollExportedBy, PayrollResendNeeded: ms.PayrollResendNeeded,
			AccountingExportedAt: ms.AccountingExportedAt, AccountingExportedBy: ms.AccountingExportedBy,
			AccountingResendNeeded: ms.AccountingResendNeeded, UnconfirmedDays: md.summary.UnconfirmedDays}
		for _, w := range ws {
			if w.Level == LevelExceeded || w.Level == LevelCaution {
				row.WarningTitles = append(row.WarningTitles, w.Title)
			}
		}
		if ms.Status == "closed" {
			later, err := laterClosed(ctx, q, emp.ID, p.Label)
			if err != nil {
				return nil, err
			}
			row.Reopenable = later == ""
		} else {
			if row.Problems, err = problemsFor(ctx, q, emp.ID, p, today); err != nil {
				return nil, err
			}
			if un := unconfirmedDates(md); len(un) > 0 {
				row.Problems = append(row.Problems, unconfirmedProblem(un))
			}
			if row.PendingDays, err = e.pendingCount(ctx, *emp, p, today); err != nil {
				return nil, err
			}
			row.Warnings = closeWarnings(md, ws, row.PendingDays)
			if row.Reclose && (ms.PayrollExportedAt != "" || ms.AccountingExportedAt != "") {
				row.Warnings = append(row.Warnings, CloseWarning{Kind: "payroll", Text: handoffCaution(ms)})
			}
			row.NeedsOverride = row.PendingDays > 0
			row.Closable = len(row.Problems) == 0
		}
		v.Rows = append(v.Rows, row)
	}
	return v, nil
}

// CloseInput は月の締めの指定。
type CloseInput struct {
	Period      string
	EmployeeIDs []int64
	// AcknowledgeUnsupported は、未対応の労働時間制の会社で「時間外などの集計が含まれない」ことを
	// 確かめたうえで締める印（通常の労働時間制の会社では使わない）。
	AcknowledgeUnsupported bool
	// OverrideReason は、設定の変更を反映しないまま締める理由（反映していない日がある人を締めるときに要る）
	OverrideReason string
	// RecloseReason は、締め直し（前に締めた月をもう一度締める）の理由。締め直す人がいるときは必須
	RecloseReason string
	// RecloseVis は、締め直し（前に締めた月をもう一度締める）をしてよい範囲。nil なら締め直しの権限が無い
	RecloseVis *rbac.Visibility
}

// handoffCaution は、給与計算・会計へ渡したあとの締め直しの強い注意。
func handoffCaution(ms monthStatus) string {
	var to []string
	if ms.PayrollExportedAt != "" {
		to = append(to, "給与計算")
	}
	if ms.AccountingExportedAt != "" {
		to = append(to, "会計")
	}
	if len(to) == 0 {
		return ""
	}
	return "この月は" + strings.Join(to, "・") + "へ渡したあとです。締め直して内容が変わると、" +
		strings.Join(to, "・") + "へ渡し直しが必要になります（給与明細・仕訳の作り直し）。" +
		"渡し直さないと、この製品の記録と渡した先の内容が食い違ったままになります。よく確かめてから締め直してください。"

}

// NeedsReclose は、その月のその人たちを締めると「締め直し」になるか（HTTP 層が再認証を求めるために使う）。
func (s *Service) NeedsReclose(ctx context.Context, vis rbac.Visibility, label string, employeeIDs []int64) (bool, error) {
	if len(employeeIDs) == 0 {
		return false, nil
	}
	q := s.db.Read()
	st, err := loadSettings(ctx, q)
	if err != nil {
		return false, err
	}
	p, err := PeriodByLabel(label, st.ClosingDay)
	if err != nil {
		return false, err
	}
	for _, id := range employeeIDs {
		emp, err := loadEmployee(ctx, q, id)
		if err != nil {
			return false, err
		}
		if !vis.AllowsEmployee(emp.ID, emp.DepartmentID) {
			return false, rbac.ErrForbidden
		}
		ms, err := loadMonthStatus(ctx, q, emp.ID, p.Label)
		if err != nil {
			return false, err
		}
		if ms.Status != "closed" && ms.closedBefore() {
			return true, nil
		}
	}
	return false, nil
}

// Close は指定した社員の月を締める（確認の印を付けない CloseMonths。業務の中から呼ぶため、締め直しも同じ範囲で認める）。
func (s *Service) Close(ctx context.Context, vis rbac.Visibility, label string, employeeIDs []int64, actor biz.Actor) (*CloseResult, error) {
	return s.CloseMonths(ctx, vis, CloseInput{Period: label, EmployeeIDs: employeeIDs, RecloseVis: &vis,
		RecloseReason: "勤怠を直したため締め直しました"}, actor)
}

// CloseMonths は指定した社員の月を締める。締められない人は理由をつけて飛ばす。
//
// 締めた時点の集計と日ごとの値を写しとして残す（attendance_month と attendance_close_event）。
// 締めた月の勤怠は、DB のトリガでも変更を拒否する。前に締めた月（締めを解除した月）を締めるのは締め直しで、
// RecloseVis の範囲の人だけ。前の締めとの差と、給与計算へ渡したあとかどうかを記録する。
//
// 未対応の労働時間制の会社は時間外などを計算していないため、確認の印（AcknowledgeUnsupported）が無ければ
// 締めない（409 unsupported_work_system）。印を付けて締めた月は、打刻・労働時間の記録を確定し、
// 時間の区分は 0 として写して、そのときの労働時間制を attendance_month.unsupported_system に残す。
func (s *Service) CloseMonths(ctx context.Context, vis rbac.Visibility, in CloseInput, actor biz.Actor) (*CloseResult, error) {
	label, employeeIDs := in.Period, in.EmployeeIDs
	if len(employeeIDs) == 0 {
		return nil, biz.InvalidField("employee_ids", "締める人を選んでください。")
	}
	override := strings.TrimSpace(in.OverrideReason)
	if len([]rune(override)) > 500 {
		return nil, biz.InvalidField("override_reason", "理由は 500 文字以内にしてください。")
	}
	recloseReason := strings.TrimSpace(in.RecloseReason)
	if len([]rune(recloseReason)) > 500 {
		return nil, biz.InvalidField("reclose_reason", "締め直しの理由は 500 文字以内にしてください。")
	}
	result := &CloseResult{Closed: []string{}, Reclosed: []string{}, ResendNeeded: []string{},
		AccountingResendNeeded: []string{}, Skipped: []SkippedEmployee{}}
	today := s.today()
	err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		e, err := newEnv(ctx, tx, tx)
		if err != nil {
			return err
		}
		unsupported := ""
		if !e.calcSupported() {
			if !in.AcknowledgeUnsupported {
				return biz.State(CodeUnsupportedSystem,
					"労働時間制が「"+WorkSystemLabel(e.settings.IrregularSystem)+"」のため、時間外・休日労働・深夜などを計算していません。確認の印が無いため、締めていません。",
					"締めると出勤・退勤・労働時間の記録が確定します（時間外などの集計は含みません）。そのことを確かめて、確認の欄に印を付けてから締めてください。"+
						"通常の労働時間制で運用している場合は、先に「勤怠の設定」で選び直してください。")
			}
			unsupported = e.settings.IrregularSystem
		}
		p, err := PeriodByLabel(label, e.settings.ClosingDay)
		if err != nil {
			return err
		}
		for _, id := range employeeIDs {
			emp, err := loadEmployee(ctx, tx, id)
			if err != nil {
				return err
			}
			if !vis.AllowsEmployee(emp.ID, emp.DepartmentID) {
				return rbac.ErrForbidden
			}
			ms, err := loadMonthStatus(ctx, tx, emp.ID, p.Label)
			if err != nil {
				return err
			}
			if ms.Status == "closed" {
				result.Skipped = append(result.Skipped, SkippedEmployee{Name: emp.Name, Reasons: []string{"すでに締めています。"}})
				continue
			}
			reclose := ms.closedBefore()
			if reclose && (in.RecloseVis == nil || !in.RecloseVis.AllowsEmployee(emp.ID, emp.DepartmentID)) {
				result.Skipped = append(result.Skipped, SkippedEmployee{Name: emp.Name, Reasons: []string{
					"前に締めた月をもう一度締める（締め直し）には、「締めの解除・締め直し」の権限が要ります。"}})
				continue
			}
			if reclose && recloseReason == "" {
				result.Skipped = append(result.Skipped, SkippedEmployee{Name: emp.Name, Reasons: []string{
					"締め直すには理由が必要です（だれが・いつ・どの月を・なぜ締め直したかを記録に残します）。"}})
				continue
			}
			problems, err := problemsFor(ctx, tx, emp.ID, p, today)
			if err != nil {
				return err
			}
			if len(problems) > 0 {
				result.Skipped = append(result.Skipped, SkippedEmployee{Name: emp.Name, Reasons: problems})
				continue
			}
			pending, err := e.pendingCount(ctx, *emp, p, today)
			if err != nil {
				return err
			}
			if pending > 0 && override == "" {
				result.Skipped = append(result.Skipped, SkippedEmployee{Name: emp.Name, Reasons: []string{fmt.Sprintf(
					"設定の変更が反映されていない日があります（%d 日）。「勤務の型」の画面で反映するか、反映しないまま締める理由を入れてください。", pending)}})
				continue
			}
			// 締める前に、清算期間・対象期間の精算を計算し直す（休暇の承認など、勤怠を書かない変更を取り込む）
			if err := e.settleMonth(emp.ID, p); err != nil {
				return err
			}
			md, err := s.buildMonth(ctx, tx, e, emp, p)
			if err != nil {
				return err
			}
			// 未確認の日（打刻も休暇も欠勤の登録も無い出勤日）があると締められない
			if un := unconfirmedDates(md); len(un) > 0 {
				result.Skipped = append(result.Skipped, SkippedEmployee{Name: emp.Name, Reasons: []string{unconfirmedProblem(un)}})
				continue
			}
			ws, err := s.warnings(ctx, tx, e, emp.ID, p, md)
			if err != nil {
				return err
			}
			sm := md.summary
			var diff *MonthDiff
			if reclose {
				if diff, _, err = diffAgainstLastClose(ctx, tx, emp.ID, p.Label, md); err != nil {
					return err
				}
			}
			exportedBefore := ms.PayrollExportedAt != ""
			changed := diff != nil && !diff.Empty()
			resend := ms.PayrollResendNeeded || (exportedBefore && changed)
			accResend := ms.AccountingResendNeeded || (ms.AccountingExportedAt != "" && changed)
			usedOverride := ""
			if pending > 0 {
				usedOverride = override
			}
			seq := ms.CloseCount + 1
			if ms.Status == "reopened" && ms.CloseCount == 0 {
				seq = 2 // この機能の前に締め、解除した月
			}
			var detail any = sm
			note := ""
			if unsupported != "" {
				note = "（未対応の労働時間制のため、時間外などの集計は含みません）"
				detail = map[string]any{"summary": sm, "unsupported_system": unsupported,
					"note": "未対応の労働時間制のため、時間外・休日労働・深夜・法定内残業・遅刻・早退は計算せず 0 として写しました"}
			}
			now := timeutil.NowString()
			if _, err := tx.ExecContext(ctx, `
                INSERT INTO attendance_month
                    (employee_id, period, period_from, period_to, status, work_days, work_minutes, overtime_minutes,
                     over60_minutes, holiday_minutes, night_minutes, within_extra_minutes, late_count, early_count,
                     leave_days_milli, absent_days, closed_at, closed_by, unsupported_system, close_count, override_reason,
                     payroll_resend_needed, accounting_resend_needed)
                VALUES (?, ?, ?, ?, 'closed', ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
                ON CONFLICT(employee_id, period) DO UPDATE SET
                    status = 'closed', period_from = excluded.period_from, period_to = excluded.period_to,
                    work_days = excluded.work_days, work_minutes = excluded.work_minutes,
                    overtime_minutes = excluded.overtime_minutes, over60_minutes = excluded.over60_minutes,
                    holiday_minutes = excluded.holiday_minutes, night_minutes = excluded.night_minutes,
                    within_extra_minutes = excluded.within_extra_minutes, late_count = excluded.late_count,
                    early_count = excluded.early_count, leave_days_milli = excluded.leave_days_milli,
                    absent_days = excluded.absent_days, closed_at = excluded.closed_at, closed_by = excluded.closed_by,
                    unsupported_system = excluded.unsupported_system, close_count = excluded.close_count,
                    override_reason = excluded.override_reason, payroll_resend_needed = excluded.payroll_resend_needed,
                    accounting_resend_needed = excluded.accounting_resend_needed,
                    version = attendance_month.version + 1`,
				emp.ID, p.Label, p.From, p.To, sm.WorkDays, sm.WorkMinutes, sm.OvertimeMinutes,
				sm.Over60Minutes, sm.HolidayMinutes, sm.NightMinutes, sm.WithinExtraMinutes, sm.LateCount, sm.EarlyCount,
				sm.LeaveDaysMilli, sm.AbsentDays, now, actor.UserID, unsupported, seq, usedOverride,
				boolInt(resend), boolInt(accResend)); err != nil {
				return err
			}
			var mid int64
			if err := tx.QueryRowContext(ctx, `SELECT id FROM attendance_month WHERE employee_id = ? AND period = ?`, emp.ID, p.Label).Scan(&mid); err != nil {
				return err
			}
			kind, reason, diffJSON := "close", "", ""
			if reclose {
				// 締め直しの理由は必須（解除の理由は、解除の記録に別に残っている）
				kind, reason = "reclose", recloseReason
				if diff != nil {
					diffJSON = marshalJSON(diff)
				}
			}
			if _, err := tx.ExecContext(ctx, `
                INSERT INTO attendance_close_event
                    (month_id, employee_id, period, kind, seq, reason, override_reason, summary_json, days_json, diff_json,
                     warnings_json, payroll_exported_before, resend_needed, actor_user_id, created_at)
                VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
				mid, emp.ID, p.Label, kind, seq, reason, usedOverride, marshalJSON(sm), marshalJSON(snapshotDays(md)), diffJSON,
				marshalJSON(closeWarnings(md, ws, pending)), boolInt(exportedBefore), boolInt(resend), actor.UserID, now); err != nil {
				return err
			}
			summary := fmt.Sprintf("%s さんの勤怠（%s）を締めました%s", emp.Name, PeriodTitle(p), note)
			if reclose {
				summary = fmt.Sprintf("%s さんの勤怠（%s）を締め直しました（%d 回目。理由: %s）%s",
					emp.Name, PeriodTitle(p), seq, recloseReason, note)
				detail = map[string]any{"summary": sm, "diff": diff, "reclose_reason": recloseReason, "reopen_reason": ms.ReopenReason,
					"payroll_exported_before": exportedBefore, "resend_needed": resend,
					"accounting_exported_before": ms.AccountingExportedAt != "", "accounting_resend_needed": accResend,
					"unsupported_system": unsupported}
			}
			if usedOverride != "" {
				summary += fmt.Sprintf("（設定の変更が反映されていない日 %d 日を、理由を入れて締めました）", pending)
				detail = map[string]any{"summary": sm, "override_reason": usedOverride, "pending_days": pending, "diff": diff}
			}
			if err := audit.Write(ctx, tx, actor.Entry(audit.ActionUpdate, "attendance_month", mid, summary, detail)); err != nil {
				return err
			}
			result.Closed = append(result.Closed, emp.Name)
			if reclose {
				result.Reclosed = append(result.Reclosed, emp.Name)
			}
			if resend {
				result.ResendNeeded = append(result.ResendNeeded, emp.Name)
			}
			if accResend {
				result.AccountingResendNeeded = append(result.AccountingResendNeeded, emp.Name)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	switch {
	case len(result.Closed) > 0 && len(result.Skipped) == 0:
		result.Message = fmt.Sprintf("%d 人の勤怠を締めました。", len(result.Closed))
	case len(result.Closed) > 0:
		result.Message = fmt.Sprintf("%d 人の勤怠を締めました。%d 人は締められませんでした（理由を確認してください）。", len(result.Closed), len(result.Skipped))
	default:
		result.Message = "締められた人はいません。理由を確認してください。"
	}
	if len(result.ResendNeeded) > 0 {
		result.Message += fmt.Sprintf("給与計算へ渡したあとに内容が変わった人がいます（%s）。給与計算へ渡し直してください。",
			strings.Join(result.ResendNeeded, "・"))
	}
	if len(result.AccountingResendNeeded) > 0 {
		result.Message += fmt.Sprintf("会計へ渡したあとに内容が変わった人がいます（%s）。会計へも渡し直してください。",
			strings.Join(result.AccountingResendNeeded, "・"))
	}
	return result, nil
}

// ReopenResult は締めの解除の結果。
type ReopenResult struct {
	Message string `json:"message"`
	// PayrollExported は、給与計算へ渡したあとに解除したこと（締め直して内容が変われば渡し直しが要る）
	PayrollExported bool `json:"payroll_exported"`
	// AccountingExported は、会計へ渡したあとに解除したこと
	AccountingExported bool `json:"accounting_exported"`
}

// Reopen は締めを解除する（ReopenMonth の結果の知らせを使わない呼び出し用）。
func (s *Service) Reopen(ctx context.Context, vis rbac.Visibility, label string, employeeID int64, reason string, actor biz.Actor) error {
	_, err := s.ReopenMonth(ctx, vis, label, employeeID, reason, actor)
	return err
}

// ReopenMonth は締めを解除する（理由は必須）。後の月が締められている場合は、新しい月から順に解除してもらう。
// 解除したことは締めの記録に残る。給与計算へ渡したあとの解除なら、その旨を知らせる。
func (s *Service) ReopenMonth(ctx context.Context, vis rbac.Visibility, label string, employeeID int64, reason string, actor biz.Actor) (*ReopenResult, error) {
	r := strings.TrimSpace(reason)
	if r == "" {
		return nil, biz.InvalidField("reason", "締めを解除する理由を入れてください。")
	}
	if len([]rune(r)) > 500 {
		return nil, biz.InvalidField("reason", "理由は 500 文字以内にしてください。")
	}
	out := &ReopenResult{Message: "締めを解除しました。勤怠を直したら、もう一度締めてください（前の締めとの差を示します）。"}
	err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		emp, err := loadEmployee(ctx, tx, employeeID)
		if err != nil {
			return err
		}
		if !vis.AllowsEmployee(emp.ID, emp.DepartmentID) {
			return rbac.ErrForbidden
		}
		st, err := loadSettings(ctx, tx)
		if err != nil {
			return err
		}
		p, err := PeriodByLabel(label, st.ClosingDay)
		if err != nil {
			return err
		}
		ms, err := loadMonthStatus(ctx, tx, emp.ID, p.Label)
		if err != nil {
			return err
		}
		if ms.Status != "closed" {
			return biz.State(CodeNotReopenable, "この月は締めていません。", "画面を再読み込みしてください。")
		}
		later, err := laterClosed(ctx, tx, emp.ID, p.Label)
		if err != nil {
			return err
		}
		if later != "" {
			return biz.State(CodeNotReopenable,
				fmt.Sprintf("後の月（%s分）が締められているため、この月の締めは解除できません。", monthText(later)),
				"新しい月から順に締めを解除してください。")
		}
		now := timeutil.NowString()
		if _, err := tx.ExecContext(ctx, `
            UPDATE attendance_month SET status = 'reopened', reopened_at = ?, reopened_by = ?, reopen_reason = ?,
                version = version + 1
            WHERE id = ?`, now, actor.UserID, r, ms.ID); err != nil {
			return err
		}
		out.PayrollExported, out.AccountingExported = ms.PayrollExportedAt != "", ms.AccountingExportedAt != ""
		if _, err := tx.ExecContext(ctx, `
            INSERT INTO attendance_close_event
                (month_id, employee_id, period, kind, seq, reason, payroll_exported_before, resend_needed, actor_user_id, created_at)
            VALUES (?, ?, ?, 'reopen', ?, ?, ?, ?, ?, ?)`,
			ms.ID, emp.ID, p.Label, ms.CloseCount, r, boolInt(out.PayrollExported), boolInt(ms.PayrollResendNeeded), actor.UserID, now); err != nil {
			return err
		}
		if c := handoffCaution(ms); c != "" {
			out.Message = "締めを解除しました。" + c
		}
		return audit.Write(ctx, tx, actor.Entry(audit.ActionUpdate, "attendance_month", ms.ID,
			fmt.Sprintf("%s さんの勤怠（%s）の締めを解除しました（理由: %s）", emp.Name, PeriodTitle(p), r),
			map[string]any{"reason": r, "payroll_exported": out.PayrollExported, "accounting_exported": out.AccountingExported}))
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// RecloseDiffView は締め直しの前の確かめ（前の締めといまの計算の差・給与計算へ渡したか・締めの記録）。
type RecloseDiffView struct {
	Employee     EmployeeRef   `json:"employee"`
	Period       Period        `json:"period"`
	Title        string        `json:"title"`
	Status       string        `json:"status"`
	StatusLabel  string        `json:"status_label"`
	CloseCount   int           `json:"close_count"`
	ReopenReason string        `json:"reopen_reason"`
	Before       *MonthSummary `json:"before"`
	After        MonthSummary  `json:"after"`
	Diff         *MonthDiff    `json:"diff"`
	// PayrollExportedAt は給与計算へ渡した日時（空なら渡していない）
	PayrollExportedAt   string `json:"payroll_exported_at"`
	PayrollExportedBy   string `json:"payroll_exported_by"`
	PayrollResendNeeded bool   `json:"payroll_resend_needed"`
	// 会計へ渡した日時と、渡し直しの要否
	AccountingExportedAt   string `json:"accounting_exported_at"`
	AccountingExportedBy   string `json:"accounting_exported_by"`
	AccountingResendNeeded bool   `json:"accounting_resend_needed"`
	// ResendNeededIfClosed は、いま締め直すと「給与計算へ渡し直しが必要」になるか
	ResendNeededIfClosed bool `json:"resend_needed_if_closed"`
	// AccountingResendIfClosed は、いま締め直すと「会計へ渡し直しが必要」になるか
	AccountingResendIfClosed bool `json:"accounting_resend_if_closed"`
	// HandoffCaution は、給与計算・会計へ渡したあとの締め直しの強い注意（渡していなければ空）
	HandoffCaution string `json:"handoff_caution"`
	// RecloseNote は締め直しについての説明（権限・再認証・理由・記録）
	RecloseNote string       `json:"reclose_note"`
	Events      []CloseEvent `json:"events"`
}

// RecloseDiff は、社員のその月の、前の締めといまの計算の差と、締めの記録を返す（保存しない）。
func (s *Service) RecloseDiff(ctx context.Context, vis rbac.Visibility, label string, employeeID int64) (*RecloseDiffView, error) {
	q := s.db.Read()
	emp, err := loadEmployee(ctx, q, employeeID)
	if err != nil {
		return nil, err
	}
	if !vis.AllowsEmployee(emp.ID, emp.DepartmentID) {
		return nil, rbac.ErrForbidden
	}
	e, err := newEnv(ctx, q, nil)
	if err != nil {
		return nil, err
	}
	p, err := PeriodByLabel(label, e.settings.ClosingDay)
	if err != nil {
		return nil, err
	}
	md, err := s.buildMonth(ctx, q, e, emp, p)
	if err != nil {
		return nil, err
	}
	ms := md.status
	v := &RecloseDiffView{Employee: *emp, Period: p, Title: PeriodTitle(p), Status: ms.Status, StatusLabel: monthStatusLabels[ms.Status],
		CloseCount: ms.CloseCount, ReopenReason: ms.ReopenReason, After: md.summary,
		PayrollExportedAt: ms.PayrollExportedAt, PayrollExportedBy: ms.PayrollExportedBy, PayrollResendNeeded: ms.PayrollResendNeeded,
		AccountingExportedAt: ms.AccountingExportedAt, AccountingExportedBy: ms.AccountingExportedBy,
		AccountingResendNeeded: ms.AccountingResendNeeded, HandoffCaution: handoffCaution(ms), RecloseNote: RecloseNote}
	if ms.closedBefore() {
		if v.Diff, v.Before, err = diffAgainstLastClose(ctx, q, emp.ID, p.Label, md); err != nil {
			return nil, err
		}
	}
	changed := v.Diff != nil && !v.Diff.Empty()
	v.ResendNeededIfClosed = ms.Status != "closed" && (ms.PayrollResendNeeded || (ms.PayrollExportedAt != "" && changed))
	v.AccountingResendIfClosed = ms.Status != "closed" && (ms.AccountingResendNeeded || (ms.AccountingExportedAt != "" && changed))
	if v.Events, err = closeEvents(ctx, q, emp.ID, p.Label); err != nil {
		return nil, err
	}
	return v, nil
}

// PayrollResult は、給与計算へ渡した印を付けた結果。
type PayrollResult struct {
	Marked  []string          `json:"marked"`
	Skipped []SkippedEmployee `json:"skipped"`
	Message string            `json:"message"`
}

// 渡し先（締めた月の勤怠を、どこへ渡した印を付けるか）。
const (
	HandoffPayroll    = "payroll"
	HandoffAccounting = "accounting"
)

var handoffLabels = map[string]string{HandoffPayroll: "給与計算", HandoffAccounting: "会計"}

// MarkPayrollExported は、締めた月の勤怠を給与計算へ渡した印を付ける（渡し直しが必要の印は消える）。
// 画面の操作のほか、あとで給与ソフトとつなぐときも、渡し終えたらこれを呼ぶ。
func (s *Service) MarkPayrollExported(ctx context.Context, vis rbac.Visibility, label string, employeeIDs []int64, note string, actor biz.Actor) (*PayrollResult, error) {
	return s.MarkHandedOver(ctx, vis, label, employeeIDs, HandoffPayroll, note, actor)
}

// MarkHandedOver は、締めた月の勤怠を給与計算・会計へ渡した印を付ける（渡し直しが必要の印は消える）。
//
// 締め直して内容が変わると、渡した先ごとに「渡し直しが必要」が立つ。
func (s *Service) MarkHandedOver(ctx context.Context, vis rbac.Visibility, label string, employeeIDs []int64, target, note string, actor biz.Actor) (*PayrollResult, error) {
	what, ok := handoffLabels[target]
	if !ok {
		return nil, biz.InvalidField("target", "渡した先（給与計算・会計）を選んでください。")
	}
	if len(employeeIDs) == 0 {
		return nil, biz.InvalidField("employee_ids", what+"へ渡した人を選んでください。")
	}
	note = strings.TrimSpace(note)
	if len([]rune(note)) > 200 {
		return nil, biz.InvalidField("note", "メモは 200 文字以内にしてください。")
	}
	update := `UPDATE attendance_month SET payroll_exported_at = ?, payroll_exported_by = ?, payroll_resend_needed = 0,
	    version = version + 1 WHERE id = ?`
	eventKind := "payroll_export"
	if target == HandoffAccounting {
		update = `UPDATE attendance_month SET accounting_exported_at = ?, accounting_exported_by = ?, accounting_resend_needed = 0,
		    version = version + 1 WHERE id = ?`
		eventKind = "accounting_export"
	}
	out := &PayrollResult{Marked: []string{}, Skipped: []SkippedEmployee{}}
	err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		st, err := loadSettings(ctx, tx)
		if err != nil {
			return err
		}
		p, err := PeriodByLabel(label, st.ClosingDay)
		if err != nil {
			return err
		}
		for _, id := range employeeIDs {
			emp, err := loadEmployee(ctx, tx, id)
			if err != nil {
				return err
			}
			if !vis.AllowsEmployee(emp.ID, emp.DepartmentID) {
				return rbac.ErrForbidden
			}
			ms, err := loadMonthStatus(ctx, tx, emp.ID, p.Label)
			if err != nil {
				return err
			}
			if ms.Status != "closed" {
				out.Skipped = append(out.Skipped, SkippedEmployee{Name: emp.Name,
					Reasons: []string{"締めていない月は、" + what + "へ渡した印を付けられません。先に締めてください。"}})
				continue
			}
			now := timeutil.NowString()
			if _, err := tx.ExecContext(ctx, update, now, actor.UserID, ms.ID); err != nil {
				return err
			}
			snap, err := latestCloseSnapshot(ctx, tx, emp.ID, p.Label)
			if err != nil {
				return err
			}
			summaryJSON := ""
			if snap != nil {
				summaryJSON = marshalJSON(snap.Summary)
			}
			before, resendWas := ms.PayrollExportedAt != "", ms.PayrollResendNeeded
			if target == HandoffAccounting {
				before, resendWas = ms.AccountingExportedAt != "", ms.AccountingResendNeeded
			}
			if _, err := tx.ExecContext(ctx, `
                INSERT INTO attendance_close_event
                    (month_id, employee_id, period, kind, seq, reason, summary_json, payroll_exported_before, resend_needed, actor_user_id, created_at)
                VALUES (?, ?, ?, ?, ?, ?, ?, ?, 0, ?, ?)`,
				ms.ID, emp.ID, p.Label, eventKind, ms.CloseCount, note, summaryJSON, boolInt(before), actor.UserID, now); err != nil {
				return err
			}
			if err := audit.Write(ctx, tx, actor.Entry(audit.ActionUpdate, "attendance_month", ms.ID,
				fmt.Sprintf("%s さんの勤怠（%s）を%sへ渡した印を付けました", emp.Name, PeriodTitle(p), what),
				map[string]any{"target": target, "note": note, "resend_was_needed": resendWas})); err != nil {
				return err
			}
			out.Marked = append(out.Marked, emp.Name)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	switch {
	case len(out.Marked) > 0 && len(out.Skipped) == 0:
		out.Message = fmt.Sprintf("%d 人の勤怠を%sへ渡した印を付けました。", len(out.Marked), what)
	case len(out.Marked) > 0:
		out.Message = fmt.Sprintf("%d 人に印を付けました。%d 人は付けられませんでした（理由を確認してください）。", len(out.Marked), len(out.Skipped))
	default:
		out.Message = "印を付けた人はいません。理由を確認してください。"
	}
	return out, nil
}
