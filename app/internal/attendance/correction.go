package attendance

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"gyomu/app/internal/approval"
	"gyomu/app/internal/audit"
	"gyomu/app/internal/biz"
	"gyomu/app/internal/legal"
	"gyomu/app/internal/store"
	"gyomu/app/internal/timeutil"
)

// CorrectionInput は勤怠の修正の入力。時刻は「9:00」の形。退勤が翌日なら ClockOutNextDay。
type CorrectionInput struct {
	EmployeeID      int64
	WorkDate        string
	ClockIn         string
	ClockOut        string
	ClockOutNextDay bool
	BreakMinutes    *int // 空なら、休憩の打刻（無ければ会社の設定）で計算する
	Reason          string
	RequestKey      string
	Clear           bool // 管理者の修正で、その日の記録を消す
}

// CorrectionView は修正の履歴 1 件。
type CorrectionView struct {
	ID           int64  `json:"id"`
	Kind         string `json:"kind"`
	KindLabel    string `json:"kind_label"`
	WorkDate     string `json:"work_date"`
	WorkDateText string `json:"work_date_text"`
	ClockIn      string `json:"clock_in"`
	ClockOut     string `json:"clock_out"`
	BreakMinutes *int   `json:"break_minutes"`
	Reason       string `json:"reason"`
	Status       string `json:"status"`
	StatusLabel  string `json:"status_label"`
	RequestedBy  string `json:"requested_by"`
	CreatedAt    string `json:"created_at"`
	DecidedAt    string `json:"decided_at"`
	Before       string `json:"before"`
}

var correctionStatusLabels = map[string]string{
	"draft": "申請の準備中", "pending": "承認待ち", "applied": "反映済み",
	"returned": "差戻し", "rejected": "却下", "withdrawn": "取下げ",
}

var correctionKindLabels = map[string]string{"request": "本人の申請", "admin": "管理者の修正"}

const correctionColumns = `c.id, c.kind, c.work_date, COALESCE(c.clock_in, ''), COALESCE(c.clock_out, ''),
    c.break_minutes, c.reason, c.status, COALESCE(u.display_name, ''), c.created_at,
    COALESCE(c.decided_at, ''), c.before_text`

func scanCorrection(sc scanner) (CorrectionView, error) {
	var c CorrectionView
	var in, out string
	var brk sql.NullInt64
	err := sc.Scan(&c.ID, &c.Kind, &c.WorkDate, &in, &out, &brk, &c.Reason, &c.Status,
		&c.RequestedBy, &c.CreatedAt, &c.DecidedAt, &c.Before)
	c.ClockIn, c.ClockOut = clockText(in, c.WorkDate), clockText(out, c.WorkDate)
	c.BreakMinutes = nullIntPtr(brk)
	c.KindLabel = correctionKindLabels[c.Kind]
	c.StatusLabel = correctionStatusLabels[c.Status]
	c.WorkDateText = jpDate(c.WorkDate)
	return c, err
}

func loadCorrections(ctx context.Context, q store.Queryer, employeeID int64, from, to string) ([]CorrectionView, error) {
	rows, err := q.QueryContext(ctx, `
        SELECT `+correctionColumns+`
        FROM attendance_correction c LEFT JOIN app_user u ON u.id = c.requested_by
        WHERE c.employee_id = ? AND c.work_date BETWEEN ? AND ? AND c.status <> 'draft'
        ORDER BY c.id DESC LIMIT 100`, employeeID, from, to)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []CorrectionView{}
	for rows.Next() {
		c, err := scanCorrection(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func pendingCorrections(ctx context.Context, q store.Queryer, employeeID int64, from, to string) (map[string]CorrectionView, error) {
	rows, err := q.QueryContext(ctx, `
        SELECT `+correctionColumns+`
        FROM attendance_correction c LEFT JOIN app_user u ON u.id = c.requested_by
        WHERE c.employee_id = ? AND c.work_date BETWEEN ? AND ? AND c.status = 'pending'
        ORDER BY c.id`, employeeID, from, to)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := map[string]CorrectionView{}
	for rows.Next() {
		c, err := scanCorrection(rows)
		if err != nil {
			return nil, err
		}
		out[c.WorkDate] = c
	}
	return out, rows.Err()
}

// Correction は修正の申請 1 件を返す（承認の画面から内容を確かめるため）。
func (s *Service) Correction(ctx context.Context, id int64) (*CorrectionView, int64, error) {
	var empID int64
	c, err := scanCorrection(s.db.Read().QueryRowContext(ctx, `
        SELECT `+correctionColumns+`
        FROM attendance_correction c LEFT JOIN app_user u ON u.id = c.requested_by
        WHERE c.id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, 0, store.ErrNotFound
	}
	if err != nil {
		return nil, 0, err
	}
	if err := s.db.Read().QueryRowContext(ctx, `SELECT employee_id FROM attendance_correction WHERE id = ?`, id).Scan(&empID); err != nil {
		return nil, 0, err
	}
	return &c, empID, nil
}

// normalizeClock は全角の数字やコロン、「930」のような入力を「9:30」に直す。
func normalizeClock(s string) string {
	s = strings.TrimSpace(s)
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= '０' && r <= '９':
			b.WriteRune('0' + (r - '０'))
		case r == '：':
			b.WriteRune(':')
		default:
			b.WriteRune(r)
		}
	}
	s = b.String()
	if !strings.Contains(s, ":") && (len(s) == 3 || len(s) == 4) {
		s = s[:len(s)-2] + ":" + s[len(s)-2:]
	}
	return s
}

// correctionTimes は入力の時刻を確かめ、保存用の時刻（UTC）に直す。
func (s *Service) correctionTimes(in CorrectionInput) (string, string, error) {
	errs := map[string]string{}
	base, err := time.ParseInLocation(timeutil.DateLayout, in.WorkDate, loc)
	if err != nil || len(in.WorkDate) != 10 {
		return "", "", biz.InvalidField("work_date", "日付を選んでください。")
	}
	now := s.now()
	if in.WorkDate > s.today() {
		errs["work_date"] = "まだ来ていない日の勤怠は入力できません。"
	}
	ci, ok := legal.ParseClock(normalizeClock(in.ClockIn))
	if !ok {
		errs["clock_in"] = "出勤の時刻を「9:00」の形で入力してください。"
	}
	hasOut := strings.TrimSpace(in.ClockOut) != ""
	co := 0
	if hasOut {
		if co, ok = legal.ParseClock(normalizeClock(in.ClockOut)); !ok {
			errs["clock_out"] = "退勤の時刻を「18:00」の形で入力してください。"
		}
	} else if in.WorkDate != s.today() {
		errs["clock_out"] = "退勤の時刻を入力してください。"
	}
	if len(errs) > 0 {
		return "", "", biz.Invalid(errs)
	}
	inT := base.Add(time.Duration(ci) * time.Minute)
	if inT.After(now) {
		errs["clock_in"] = "まだ来ていない時刻は入力できません。"
	}
	outText := ""
	if hasOut {
		outT := base.Add(time.Duration(co) * time.Minute)
		if in.ClockOutNextDay {
			outT = outT.AddDate(0, 0, 1)
		}
		switch {
		case !outT.After(inT):
			errs["clock_out"] = "退勤は出勤より後の時刻にしてください（日をまたぐときは「翌日」を選んでください）。"
		case outT.Sub(inT) > openLimit:
			errs["clock_out"] = "出勤から退勤までが24時間を超えています。"
		case outT.After(now):
			errs["clock_out"] = "まだ来ていない時刻は入力できません。"
		}
		if in.BreakMinutes != nil && (*in.BreakMinutes < 0 || time.Duration(*in.BreakMinutes)*time.Minute >= outT.Sub(inT)) {
			errs["break_minutes"] = "休憩時間は、勤務の時間より短くしてください。"
		}
		outText = timeutil.Format(outT)
	} else if in.BreakMinutes != nil {
		errs["break_minutes"] = "退勤の時刻を入れてから、休憩時間を入力してください。"
	}
	if len(errs) > 0 {
		return "", "", biz.Invalid(errs)
	}
	return timeutil.Format(inT), outText, nil
}

func checkReason(reason string) (string, error) {
	r := strings.TrimSpace(reason)
	switch {
	case r == "":
		return "", biz.InvalidField("reason", "修正の理由を入力してください（例: 退勤を押し忘れたため）。")
	case len([]rune(r)) > 500:
		return "", biz.InvalidField("reason", "理由は 500 文字以内にしてください。")
	}
	return r, nil
}

// describeDay は修正前の内容を文章にする。
func describeDay(d *dayRow) string {
	if d == nil {
		return "記録なし"
	}
	parts := []string{"出勤 " + orDash(clockText(d.ClockIn, d.WorkDate)), "退勤 " + orDash(clockText(d.ClockOut, d.WorkDate))}
	if d.ClockOut != "" {
		parts = append(parts, "休憩 "+legal.FormatMinutes(d.Break))
	}
	return strings.Join(parts, "・")
}

func orDash(s string) string {
	if s == "" {
		return "なし"
	}
	return s
}

// RequestCorrection は本人の修正を申請する。承認が必要な設定なら承認を申請し、
// 承認が終わると勤怠に反映する。承認を使わない設定なら、その場で反映する。
//
// 戻り値の applied は、その場で反映したかどうか。
func (s *Service) RequestCorrection(ctx context.Context, in CorrectionInput, actor biz.Actor) (int64, bool, error) {
	reason, err := checkReason(in.Reason)
	if err != nil {
		return 0, false, err
	}
	clockIn, clockOut, err := s.correctionTimes(in)
	if err != nil {
		return 0, false, err
	}
	required := s.ApprovalRequired(ctx)

	var (
		id      int64
		replay  bool
		empName string
	)
	err = s.db.Tx(ctx, func(tx *sql.Tx) error {
		rid, found, err := lookupRequestKey(ctx, tx, in.RequestKey, "attendance_correction", actor.UserID)
		if err != nil {
			return err
		}
		if found {
			id, replay = rid, true
			return nil
		}
		emp, err := ensureWorking(ctx, tx, in.EmployeeID)
		if err != nil {
			return err
		}
		empName = emp.Name
		e, err := newEnv(ctx, tx, tx)
		if err != nil {
			return err
		}
		if closed, err := e.isClosed(in.EmployeeID, e.period(in.WorkDate).Label); err != nil {
			return err
		} else if closed {
			return monthClosedError()
		}
		var n int
		if err := tx.QueryRowContext(ctx, `
            SELECT COUNT(*) FROM attendance_correction
            WHERE employee_id = ? AND work_date = ? AND status IN ('draft', 'pending')`,
			in.EmployeeID, in.WorkDate).Scan(&n); err != nil {
			return err
		}
		if n > 0 {
			return biz.State(CodePending, "この日の修正申請は、すでに承認待ちです。",
				"承認の結果を待つか、申請を取り下げてから申請し直してください。")
		}
		res, err := tx.ExecContext(ctx, `
            INSERT INTO attendance_correction
                (employee_id, work_date, clock_in, clock_out, break_minutes, reason, kind, status, requested_by, created_at)
            VALUES (?, ?, ?, ?, ?, ?, 'request', 'draft', ?, ?)`,
			in.EmployeeID, in.WorkDate, clockIn, nullIfEmpty(clockOut), intOrNil(in.BreakMinutes), reason,
			actor.UserID, timeutil.NowString())
		if err != nil {
			return err
		}
		if id, err = res.LastInsertId(); err != nil {
			return err
		}
		if !required {
			if err := applyCorrection(ctx, tx, id, actor.UserID); err != nil {
				return err
			}
			if err := audit.Write(ctx, tx, actor.Entry(audit.ActionUpdate, "attendance_correction", id,
				fmt.Sprintf("%s さんの %s の勤怠を修正しました（承認を使わない設定）", emp.Name, jpDate(in.WorkDate)),
				map[string]any{"reason": reason})); err != nil {
				return err
			}
		}
		return saveRequestKey(ctx, tx, in.RequestKey, "attendance_correction", id, actor.UserID)
	})
	if err != nil {
		return 0, false, err
	}
	if replay {
		var status string
		_ = s.db.Read().QueryRowContext(ctx, `SELECT status FROM attendance_correction WHERE id = ?`, id).Scan(&status)
		return id, status == "applied", nil
	}
	if !required {
		return id, true, nil
	}

	// 承認の申請（承認の仕組みのトランザクションで「準備中 → 承認待ち」に進む）
	title := fmt.Sprintf("勤怠の修正 %s　%s　出勤 %s・退勤 %s", empName, jpDate(in.WorkDate),
		clockText(clockIn, in.WorkDate), orDash(clockText(clockOut, in.WorkDate)))
	if _, err := s.approval.Submit(ctx, approval.SubmitInput{
		TargetType: TargetCorrection, TargetID: id, Title: title,
		RequesterUserID: actor.UserID, Comment: reason,
		IP: actor.IP, UserAgent: actor.UserAgent, RequestID: actor.RequestID,
	}); err != nil {
		// 申請できなかった準備中の行は消す（残ると、同じ日の申請ができなくなる）
		_ = s.db.Tx(ctx, func(tx *sql.Tx) error {
			if _, err := tx.ExecContext(ctx, `DELETE FROM attendance_correction WHERE id = ? AND status = 'draft'`, id); err != nil {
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

// applyCorrection は修正を勤怠に反映する（承認されたとき・承認を使わないとき・管理者の修正）。
func applyCorrection(ctx context.Context, tx *sql.Tx, id, actorUserID int64) error {
	var (
		emp          int64
		date, status string
		ci, co       sql.NullString
		brk          sql.NullInt64
	)
	if err := tx.QueryRowContext(ctx, `
        SELECT employee_id, work_date, clock_in, clock_out, break_minutes, status
        FROM attendance_correction WHERE id = ?`, id).Scan(&emp, &date, &ci, &co, &brk, &status); err != nil {
		return err
	}
	if status != "draft" && status != "pending" {
		return biz.State(CodeInvalidState, "この修正は、すでに処理されています。", "画面を再読み込みしてください。")
	}
	e, err := newEnv(ctx, tx, tx)
	if err != nil {
		return err
	}
	p := e.period(date)
	if closed, err := e.isClosed(emp, p.Label); err != nil {
		return err
	} else if closed {
		return monthClosedError()
	}
	existing, err := loadDay(ctx, tx, emp, date)
	if err != nil {
		return err
	}
	before := describeDay(existing)
	manual := nullIntPtr(brk)
	now := timeutil.NowString()
	if existing == nil {
		if err := insertDay(ctx, tx, emp, date, p.Label, ci.String, co.String, manual, "correction", actorUserID); err != nil {
			return err
		}
	} else if _, err := tx.ExecContext(ctx, `
        UPDATE attendance_day SET clock_in = ?, clock_out = ?, manual_break_minutes = ?, source = 'correction',
            updated_at = ?, updated_by = ?, version = version + 1
        WHERE id = ?`, nullIfEmpty(ci.String), nullIfEmpty(co.String), intOrNil(manual), now, actorUserID, existing.ID); err != nil {
		return translateDBError(err)
	}
	// 直した日は、いまの設定（勤務の型・シフト）で所定を決め直す（同じ週のほかの日は保存済みの元のまま）
	if err := e.recomputeFrom(emp, date, freshOn(date)); err != nil {
		return err
	}
	// 本人の申請・管理者の修正・承認のどれで反映しても、36 協定の時間に近づいた・超えたら知らせる（失敗しても反映は止めない）
	alertOvertimeInTx(ctx, tx, e.settings, emp, p.Label)
	_, err = tx.ExecContext(ctx, `
        UPDATE attendance_correction SET status = 'applied', decided_at = ?, before_text = ?, version = version + 1
        WHERE id = ?`, now, before, id)
	return err
}

// AdminEdit は管理者が勤怠を直接修正する（理由は必須。修正の履歴と操作履歴に残る）。
func (s *Service) AdminEdit(ctx context.Context, in CorrectionInput, actor biz.Actor) error {
	reason, err := checkReason(in.Reason)
	if err != nil {
		return err
	}
	var clockIn, clockOut string
	if !in.Clear {
		if clockIn, clockOut, err = s.correctionTimes(in); err != nil {
			return err
		}
	} else if _, ok := parseDate(in.WorkDate); !ok {
		return biz.InvalidField("work_date", "日付を選んでください。")
	}
	return s.db.Tx(ctx, func(tx *sql.Tx) error {
		emp, err := loadEmployee(ctx, tx, in.EmployeeID)
		if err != nil {
			return err
		}
		e, err := newEnv(ctx, tx, tx)
		if err != nil {
			return err
		}
		if closed, err := e.isClosed(emp.ID, e.period(in.WorkDate).Label); err != nil {
			return err
		} else if closed {
			return monthClosedError()
		}
		now := timeutil.NowString()
		var id int64
		summary := ""
		if in.Clear {
			existing, err := loadDay(ctx, tx, emp.ID, in.WorkDate)
			if err != nil {
				return err
			}
			if existing == nil {
				return biz.InvalidField("work_date", "この日には消す記録がありません。")
			}
			if _, err := tx.ExecContext(ctx, `DELETE FROM attendance_day WHERE id = ?`, existing.ID); err != nil {
				return translateDBError(err)
			}
			if err := e.recomputeFrom(emp.ID, in.WorkDate, nil); err != nil {
				return err
			}
			res, err := tx.ExecContext(ctx, `
                INSERT INTO attendance_correction
                    (employee_id, work_date, reason, kind, status, before_text, requested_by, created_at, decided_at)
                VALUES (?, ?, ?, 'admin', 'applied', ?, ?, ?, ?)`,
				emp.ID, in.WorkDate, "記録を消す: "+reason, describeDay(existing), actor.UserID, now, now)
			if err != nil {
				return err
			}
			id, _ = res.LastInsertId()
			summary = fmt.Sprintf("%s さんの %s の勤怠の記録を消しました", emp.Name, jpDate(in.WorkDate))
		} else {
			res, err := tx.ExecContext(ctx, `
                INSERT INTO attendance_correction
                    (employee_id, work_date, clock_in, clock_out, break_minutes, reason, kind, status, requested_by, created_at)
                VALUES (?, ?, ?, ?, ?, ?, 'admin', 'draft', ?, ?)`,
				emp.ID, in.WorkDate, clockIn, nullIfEmpty(clockOut), intOrNil(in.BreakMinutes), reason, actor.UserID, now)
			if err != nil {
				return err
			}
			if id, err = res.LastInsertId(); err != nil {
				return err
			}
			if err := applyCorrection(ctx, tx, id, actor.UserID); err != nil {
				return err
			}
			summary = fmt.Sprintf("%s さんの %s の勤怠を修正しました（出勤 %s・退勤 %s）", emp.Name, jpDate(in.WorkDate),
				clockText(clockIn, in.WorkDate), orDash(clockText(clockOut, in.WorkDate)))
		}
		var before string
		_ = tx.QueryRowContext(ctx, `SELECT before_text FROM attendance_correction WHERE id = ?`, id).Scan(&before)
		return audit.Write(ctx, tx, actor.Entry(audit.ActionUpdate, "attendance_correction", id, summary,
			map[string]any{"employee_id": emp.ID, "work_date": in.WorkDate, "before": before, "reason": reason}))
	})
}

// registerHooks は修正申請の承認結果を勤怠へ反映する受け口を登録する。
//
// 承認操作と同じトランザクションで呼ばれる。反映できない（締め済みなど）ときは
// エラーを返し、承認操作ごと取り消す（「承認されたのに反映されていない」状態を作らない）。
func registerHooks() {
	decide := func(status string) func(ctx context.Context, tx *sql.Tx, req *approval.Request) error {
		return func(ctx context.Context, tx *sql.Tx, req *approval.Request) error {
			_, err := tx.ExecContext(ctx, `
                UPDATE attendance_correction SET status = ?, decided_at = ?, version = version + 1
                WHERE id = ? AND status IN ('draft', 'pending')`, status, timeutil.NowString(), req.TargetID)
			return err
		}
	}
	approval.RegisterHook(TargetCorrection, approval.Hook{
		OnSubmitted: func(ctx context.Context, tx *sql.Tx, req *approval.Request) error {
			res, err := tx.ExecContext(ctx, `
                UPDATE attendance_correction SET status = 'pending', version = version + 1
                WHERE id = ? AND status = 'draft'`, req.TargetID)
			if err != nil {
				return err
			}
			if n, _ := res.RowsAffected(); n == 0 {
				return biz.State(CodeInvalidState, "この修正申請は、もう申請できません。", "内容を確かめて、新しく申請してください。")
			}
			return nil
		},
		OnApproved: func(ctx context.Context, tx *sql.Tx, req *approval.Request) error {
			if err := applyCorrection(ctx, tx, req.TargetID, req.RequesterUserID); err != nil {
				return err
			}
			uid, tid := req.RequesterUserID, req.TargetID
			return audit.Write(ctx, tx, audit.Entry{
				ActorUserID: &uid, Action: audit.ActionUpdate, TargetType: "attendance_correction", TargetID: &tid,
				Summary: "承認が完了したため勤怠を修正しました（" + req.Title + "）",
			})
		},
		OnReturned:  decide("returned"),
		OnRejected:  decide("rejected"),
		OnWithdrawn: decide("withdrawn"),
	})
}
