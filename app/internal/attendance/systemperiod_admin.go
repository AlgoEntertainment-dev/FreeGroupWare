package attendance

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"gyomu/app/internal/audit"
	"gyomu/app/internal/biz"
	"gyomu/app/internal/legal"
	"gyomu/app/internal/rbac"
	"gyomu/app/internal/store"
	"gyomu/app/internal/timeutil"
)

// ---------------------------------------------------------------------------
// 清算期間・対象期間の管理（作る・確定する・確定後に変える）。
// ---------------------------------------------------------------------------
//
// 変形労働時間制は、対象期間が始まる前に勤務日・勤務時間を確定する（労基法32条の2第1項・32条の4第1項）。
// 確定すると、そのときの各日の所定を写しに残し（work_system_period_plan。追記だけ）、
// あとから変えるには権限（attendance.worksystem:change）・理由・履歴が要る（work_system_period_event。追記だけ）。

// StateError の種類（清算期間・対象期間）。
const (
	CodePlanInvalid  = "work_system_plan_invalid"  // 法令上の限度を超えているため確定できない
	CodePeriodFixed  = "work_system_period_fixed"  // 確定済みのため、理由と権限なしには変えられない
	CodePeriodLocked = "work_system_period_locked" // 締め済みの月を含むため変えられない
)

// PeriodPlanRow は、確定の確かめの 1 人分。
type PeriodPlanRow struct {
	Employee EmployeeRef `json:"employee"`
	Check    PlanCheck   `json:"check"`
}

// SystemPeriodView は、勤務の型の清算期間・対象期間の画面の内容。
type SystemPeriodView struct {
	PatternID   int64  `json:"pattern_id"`
	PatternName string `json:"pattern_name"`
	WorkSystem  string `json:"work_system"`
	SystemLabel string `json:"system_label"`
	// SystemSummary は勤務の型の労働時間制の設定の要約
	SystemSummary string `json:"system_summary"`
	// NeedsFix は、対象期間の確定が要る労働時間制か（変形労働時間制）
	NeedsFix bool `json:"needs_fix"`
	// Periods は登録済みの期間（開始日の順）
	Periods []SystemPeriod `json:"periods"`
	// Upcoming は、勤務の型の設定から割り出した、これから使う期間（まだ登録していないもの）
	Upcoming []PeriodRange `json:"upcoming"`
	Notices  []string      `json:"notices"`
	Today    string        `json:"today"`
	// CanChange は、確定した期間を変えられる人か（HTTP 層が権限から入れる）
	CanChange bool `json:"can_change"`
}

// SystemPeriods は、勤務の型の清算期間・対象期間の一覧を返す。
func (s *Service) SystemPeriods(ctx context.Context, vis rbac.Visibility, patternID int64) (*SystemPeriodView, error) {
	if !vis.All {
		return nil, rbac.ErrForbidden
	}
	q := s.db.Read()
	e, err := newEnv(ctx, q, nil)
	if err != nil {
		return nil, err
	}
	b, err := e.patterns()
	if err != nil {
		return nil, err
	}
	pr, ok := b.patterns[patternID]
	if !ok {
		return nil, store.ErrNotFound
	}
	today := s.today()
	v := &SystemPeriodView{PatternID: patternID, PatternName: pr.Name, Today: today,
		Periods: []SystemPeriod{}, Upcoming: []PeriodRange{}, Notices: []string{}}
	ver := b.versionAt(patternID, today)
	if ver == nil {
		if vs := b.versions[patternID]; len(vs) > 0 {
			ver = vs[len(vs)-1]
		}
	}
	if ver == nil {
		return v, nil
	}
	v.WorkSystem, v.SystemLabel = ver.WorkSystem, PatternSystemLabel(ver.WorkSystem)
	v.SystemSummary, v.NeedsFix = ver.SystemSummary, SystemNeedsFix(ver.WorkSystem)
	switch ver.WorkSystem {
	case WorkSystemFlex:
		v.Notices = append(flexNotices(ver.flex, e.settings.Special44h), flexUnsupported...)
	case WorkSystemVariableMonth, WorkSystemVariableYear:
		v.Notices = variableNotices(ver.vari, ver.WorkSystem, e.settings.Special44h)
	default:
		return v, nil
	}
	v.Notices = append(v.Notices, "労使協定・就業規則・労働基準監督署への届出は、会社で行う手続です。このシステムが代わりに行うものではありません。")
	have := map[string]bool{}
	for _, p := range b.periods[patternID] {
		cp := *p
		cp.Started, cp.Ended = cp.StartDate <= today, cp.EndDate < today
		v.Periods = append(v.Periods, cp)
		have[cp.StartDate] = true
	}
	start, months := ver.systemMonths()
	cur, ok2 := systemPeriodRange(start, months, today, e.settings.ClosingDay)
	if !ok2 {
		if r, ok3 := rangeByIndex(start, months, 0, e.settings.ClosingDay); ok3 {
			cur = r
			ok2 = true
		}
	}
	if ok2 {
		for i := 0; i < 4; i++ {
			r, ok3 := rangeByIndex(start, months, cur.Index+i, e.settings.ClosingDay)
			if !ok3 {
				break
			}
			if !have[r.From] {
				v.Upcoming = append(v.Upcoming, r)
			}
		}
	}
	return v, nil
}

// SystemPeriodInput は期間の登録・変更の入力。
type SystemPeriodInput struct {
	PatternID int64 `json:"pattern_id"`
	// Index は、勤務の型の設定から数えて何番目の期間か（新しく作るとき）
	Index int `json:"index"`
	// PlannedMinutes は清算期間における総労働時間（フレックス。0 なら未設定）
	PlannedMinutes int    `json:"planned_minutes"`
	Note           string `json:"note"`
	Version        int    `json:"version"`
	// Reason は、確定したあとに変えるときの理由
	Reason string `json:"reason"`
}

// SystemPeriodResult は期間の登録・変更の結果。
type SystemPeriodResult struct {
	ID      int64           `json:"id"`
	Message string          `json:"message"`
	Rows    []PeriodPlanRow `json:"rows"`
}

// SaveSystemPeriod は清算期間・対象期間を作る（または総労働時間・メモを変える）。全社の範囲の人だけ。
func (s *Service) SaveSystemPeriod(ctx context.Context, vis rbac.Visibility, canChange bool, id int64, in SystemPeriodInput, actor biz.Actor) (*SystemPeriodResult, error) {
	if !vis.All {
		return nil, rbac.ErrForbidden
	}
	in.Note, in.Reason = strings.TrimSpace(in.Note), strings.TrimSpace(in.Reason)
	if len([]rune(in.Note)) > 200 {
		return nil, biz.InvalidField("note", "メモは 200 文字以内にしてください。")
	}
	if in.PlannedMinutes < 0 || in.PlannedMinutes > 400*60 {
		return nil, biz.InvalidField("planned_minutes", "清算期間における総労働時間は 0〜400 時間で入力してください。")
	}
	out := &SystemPeriodResult{ID: id, Rows: []PeriodPlanRow{}}
	err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		e, err := newEnv(ctx, tx, tx)
		if err != nil {
			return err
		}
		b, err := e.patterns()
		if err != nil {
			return err
		}
		now := timeutil.NowString()
		if id == 0 {
			ver := b.versionAt(in.PatternID, s.today())
			if ver == nil || !SystemNeedsPeriod(ver.WorkSystem) {
				return biz.InvalidField("pattern_id", "この勤務の型は、清算期間・対象期間を使う労働時間制ではありません。")
			}
			start, months := ver.systemMonths()
			r, ok := rangeByIndex(start, months, in.Index, e.settings.ClosingDay)
			if !ok {
				return biz.InvalidField("index", "期間を割り出せません。勤務の型の労働時間制の設定（開始の月・期間の長さ）を確かめてください。")
			}
			res, err := tx.ExecContext(ctx, `
                INSERT INTO work_system_period
                    (pattern_id, kind, start_date, end_date, label, planned_minutes, params, status, note,
                     created_at, created_by, updated_at, updated_by)
                VALUES (?, ?, ?, ?, ?, ?, '{}', 'draft', ?, ?, ?, ?, ?)`,
				in.PatternID, ver.WorkSystem, r.From, r.To, r.Label, intOrNilZero(in.PlannedMinutes), in.Note,
				now, actor.UserID, now, actor.UserID)
			if err != nil {
				return translateDBError(err)
			}
			if out.ID, err = res.LastInsertId(); err != nil {
				return err
			}
			if err := insertPeriodEvent(ctx, tx, out.ID, "create", 1, "", false, "", marshalJSON(r), actor.UserID, now); err != nil {
				return err
			}
			out.Message = fmt.Sprintf("%sの期間（%s）を作りました。", PatternSystemLabel(ver.WorkSystem), periodRangeText(r.From, r.To))
			return audit.Write(ctx, tx, actor.Entry(audit.ActionSettingUpdate, "work_system_period", out.ID, out.Message,
				map[string]any{"input": in, "range": r}))
		}
		sp, err := loadSystemPeriod(ctx, tx, id)
		if err != nil {
			return err
		}
		if sp.Version != in.Version {
			return store.ErrConflict
		}
		if sp.fixed() {
			if !canChange {
				return biz.State(CodePeriodFixed, "確定した期間の内容を変えるには「確定した対象期間を変える」権限が必要です。",
					"管理者に依頼してください。")
			}
			if in.Reason == "" {
				return biz.InvalidField("reason", "確定した期間の内容を変えるときは、理由を入れてください（記録に残します）。")
			}
		}
		before := map[string]any{"planned_minutes": sp.PlannedMinutes, "note": sp.Note}
		if _, err := tx.ExecContext(ctx, `
            UPDATE work_system_period SET planned_minutes = ?, note = ?, updated_at = ?, updated_by = ?, version = version + 1
            WHERE id = ?`, intOrNilZero(in.PlannedMinutes), in.Note, now, actor.UserID, id); err != nil {
			return translateDBError(err)
		}
		if sp.fixed() {
			if err := insertPeriodEvent(ctx, tx, id, "change", sp.Version+1, in.Reason, sp.StartDate <= s.today(),
				marshalJSON(before), marshalJSON(map[string]any{"planned_minutes": in.PlannedMinutes, "note": in.Note}),
				actor.UserID, now); err != nil {
				return err
			}
		}
		out.Message = "期間の内容を保存しました。"
		return audit.Write(ctx, tx, actor.Entry(audit.ActionSettingUpdate, "work_system_period", id,
			fmt.Sprintf("%sの期間（%s）の内容を変えました", sp.KindLabel, periodRangeText(sp.StartDate, sp.EndDate)),
			map[string]any{"before": before, "after": in}))
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func intOrNilZero(n int) any {
	if n <= 0 {
		return nil
	}
	return n
}

func loadSystemPeriod(ctx context.Context, q store.Queryer, id int64) (*SystemPeriod, error) {
	p, err := scanSystemPeriod(q.QueryRowContext(ctx, `SELECT `+systemPeriodColumns+`
        FROM work_system_period p LEFT JOIN app_user u ON u.id = p.fixed_by WHERE p.id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, store.ErrNotFound
	}
	return p, err
}

func insertPeriodEvent(ctx context.Context, tx *sql.Tx, periodID int64, kind string, seq int, reason string, late bool,
	before, after string, actorID int64, now string) error {
	_, err := tx.ExecContext(ctx, `
        INSERT INTO work_system_period_event (period_id, kind, seq, reason, late, before_json, after_json, actor_user_id, created_at)
        VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`, periodID, kind, seq, reason, boolInt(late), before, after, actorID, now)
	return err
}

// ---------------------------------------------------------------------------
// 確定
// ---------------------------------------------------------------------------

// collectPlan は、期間のあいだにその勤務の型を使う社員の、各日の所定を集める。
func (e *env) collectPlan(empID int64, from, to string, patternID int64) ([]PlanDay, bool, error) {
	var out []PlanDay
	used := false
	for d := from; d <= to; d = addDays(d, 1) {
		p, err := e.planFor(empID, d)
		if err != nil {
			return nil, false, err
		}
		if p.PatternID == patternID {
			used = true
		}
		pd := PlanDay{Date: d, DayType: p.DayType}
		if p.DayType == DayWorkday {
			pd.Minutes = p.Scheduled
		}
		out = append(out, pd)
	}
	return out, used, nil
}

// periodTargets は、期間のあいだにその勤務の型を使う社員と、その各日の所定を返す。
func (e *env) periodTargets(ctx context.Context, q store.Queryer, sp *SystemPeriod, ver *PatternVersion, l *legal.Labor) ([]PeriodPlanRow, map[int64][]PlanDay, error) {
	emps, err := listEmployees(ctx, q, rbac.Visibility{All: true}, Period{From: sp.StartDate, To: sp.EndDate})
	if err != nil {
		return nil, nil, err
	}
	rows := []PeriodPlanRow{}
	plans := map[int64][]PlanDay{}
	for i := range emps {
		emp := &emps[i]
		from, to, days := overlapDays(sp.StartDate, sp.EndDate, emp.HiredOn, emp.RetiredOn)
		if days <= 0 {
			continue
		}
		days2, used, err := e.collectPlan(emp.ID, from, to, sp.PatternID)
		if err != nil {
			return nil, nil, err
		}
		if !used {
			continue
		}
		check := checkPlan(days2, from, to, ver.vari, ver.WorkSystem, l)
		if from != sp.StartDate || to != sp.EndDate {
			check.Notices = append(check.Notices, "この期間の一部だけ在籍しています（途中入社・退職）。在籍した日だけで数えています。")
		}
		rows = append(rows, PeriodPlanRow{Employee: *emp, Check: check})
		plans[emp.ID] = days2
	}
	return rows, plans, nil
}

// SystemPeriodPlanCheck は、確定の前の確かめ（保存しない）。
func (s *Service) SystemPeriodPlanCheck(ctx context.Context, vis rbac.Visibility, id int64) ([]PeriodPlanRow, error) {
	if !vis.All {
		return nil, rbac.ErrForbidden
	}
	q := s.db.Read()
	e, err := newEnv(ctx, q, nil)
	if err != nil {
		return nil, err
	}
	sp, ver, l, err := e.periodAndVersion(ctx, q, id)
	if err != nil {
		return nil, err
	}
	rows, _, err := e.periodTargets(ctx, q, sp, ver, l)
	return rows, err
}

// periodAndVersion は、期間とその勤務の型の版・法令の値を返す。
func (e *env) periodAndVersion(ctx context.Context, q store.Queryer, id int64) (*SystemPeriod, *PatternVersion, *legal.Labor, error) {
	sp, err := loadSystemPeriod(ctx, q, id)
	if err != nil {
		return nil, nil, nil, err
	}
	b, err := e.patterns()
	if err != nil {
		return nil, nil, nil, err
	}
	ver := b.versionAt(sp.PatternID, sp.StartDate)
	if ver == nil {
		return nil, nil, nil, biz.InvalidField("id", "この期間の勤務の型の中身が見つかりません。")
	}
	l, _ := e.book.For(sp.EndDate)
	return sp, ver, l, nil
}

// FixSystemPeriod は対象期間の勤務日・勤務時間を確定する（変形労働時間制）。
//
// 法令上の限度（1日10時間・1週52時間・労働日数・連続労働日数・総枠）を確かめ、超えていれば断る。
// 確定したときの各日の所定を、社員ごとに写しに残す。期間が始まったあとの確定は、理由を入れて記録に残す。
func (s *Service) FixSystemPeriod(ctx context.Context, vis rbac.Visibility, canChange bool, id int64, reason string, actor biz.Actor) (*SystemPeriodResult, error) {
	if !vis.All {
		return nil, rbac.ErrForbidden
	}
	reason = strings.TrimSpace(reason)
	if len([]rune(reason)) > 500 {
		return nil, biz.InvalidField("reason", "理由は 500 文字以内にしてください。")
	}
	out := &SystemPeriodResult{ID: id, Rows: []PeriodPlanRow{}}
	today := s.today()
	err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		e, err := newEnv(ctx, tx, tx)
		if err != nil {
			return err
		}
		sp, ver, l, err := e.periodAndVersion(ctx, tx, id)
		if err != nil {
			return err
		}
		if !SystemNeedsFix(ver.WorkSystem) {
			return biz.InvalidField("id", "確定が要るのは変形労働時間制の対象期間だけです。")
		}
		late := sp.StartDate <= today
		if late && reason == "" {
			return biz.InvalidField("reason",
				"対象期間がすでに始まっています。労働基準法では、期間が始まる前に各日・各週の労働時間を特定します。"+
					"いま確定する理由を入れてください（記録に残します）。")
		}
		refix := sp.fixed()
		if refix {
			if !canChange {
				return biz.State(CodePeriodFixed, "確定した対象期間を変えるには「確定した対象期間を変える」権限が必要です。", "管理者に依頼してください。")
			}
			if reason == "" {
				return biz.InvalidField("reason", "確定した対象期間を変えるときは、理由を入れてください（記録に残します）。")
			}
			if locked, err := periodHasClosedMonth(ctx, tx, e, sp); err != nil {
				return err
			} else if locked != "" {
				return biz.State(CodePeriodLocked,
					fmt.Sprintf("この対象期間には締め済みの月（%s分）が含まれるため、確定した内容を変えられません。", monthText(locked)),
					"先にその月の締めを解除してください。")
			}
		}
		rows, plans, err := e.periodTargets(ctx, tx, sp, ver, l)
		if err != nil {
			return err
		}
		out.Rows = rows
		var bad []string
		for _, r := range rows {
			for _, vmsg := range r.Check.Violations {
				bad = append(bad, r.Employee.Name+"さん: "+vmsg)
			}
		}
		if len(bad) > 0 {
			return biz.State(CodePlanInvalid,
				"法令上の限度を超えているため、対象期間を確定できません。\n"+strings.Join(limitList(bad, 10), "\n"),
				"シフト（勤務日・勤務時間）を直してから、もう一度確定してください。")
		}
		if len(rows) == 0 {
			return biz.InvalidField("id", "この対象期間に、この勤務の型を使う社員がいません。先に勤務の型を割り当ててください。")
		}
		now := timeutil.NowString()
		seq := 1
		if refix {
			if err := tx.QueryRowContext(ctx,
				`SELECT COALESCE(MAX(seq), 0) + 1 FROM work_system_period_plan WHERE period_id = ?`, id).Scan(&seq); err != nil {
				return err
			}
		}
		for _, r := range rows {
			if _, err := tx.ExecContext(ctx, `
                INSERT INTO work_system_period_plan
                    (period_id, employee_id, seq, work_days, planned_minutes, frame_minutes, days_json, reason, actor_user_id, created_at)
                VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
				id, r.Employee.ID, seq, r.Check.WorkDays, r.Check.PlannedMinutes, r.Check.FrameMinutes,
				marshalJSON(plans[r.Employee.ID]), reason, actor.UserID, now); err != nil {
				return err
			}
		}
		kind := "fix"
		if refix {
			kind = "change"
		}
		if _, err := tx.ExecContext(ctx, `
            UPDATE work_system_period SET status = 'fixed', fixed_at = ?, fixed_by = ?, fixed_late = ?,
                updated_at = ?, updated_by = ?, version = version + 1 WHERE id = ?`,
			now, actor.UserID, boolInt(late || sp.FixedLate), now, actor.UserID, id); err != nil {
			return translateDBError(err)
		}
		if err := insertPeriodEvent(ctx, tx, id, kind, seq, reason, late, "",
			marshalJSON(map[string]any{"employees": len(rows)}), actor.UserID, now); err != nil {
			return err
		}
		out.Message = fmt.Sprintf("対象期間（%s）を確定しました（%d 人）。", periodRangeText(sp.StartDate, sp.EndDate), len(rows))
		if refix {
			out.Message = fmt.Sprintf("確定した対象期間（%s）を変えました（%d 人）。理由を記録に残しました。", periodRangeText(sp.StartDate, sp.EndDate), len(rows))
		}
		if late {
			out.Message += "対象期間がすでに始まっているため、「期間の開始後に確定」として記録に残しました。"
		}
		return audit.Write(ctx, tx, actor.Entry(audit.ActionSettingUpdate, "work_system_period", id, out.Message,
			map[string]any{"reason": reason, "late": late, "employees": len(rows), "seq": seq}))
	})
	if err != nil {
		return out, err
	}
	return out, nil
}

// CancelSystemPeriodFix は対象期間の確定を取り消す（理由と権限が要る。締め済みの月があるとできない）。
func (s *Service) CancelSystemPeriodFix(ctx context.Context, vis rbac.Visibility, canChange bool, id int64, reason string, actor biz.Actor) (*SystemPeriodResult, error) {
	if !vis.All {
		return nil, rbac.ErrForbidden
	}
	if !canChange {
		return nil, biz.State(CodePeriodFixed, "確定した対象期間を変えるには「確定した対象期間を変える」権限が必要です。", "管理者に依頼してください。")
	}
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return nil, biz.InvalidField("reason", "確定を取り消す理由を入れてください（記録に残します）。")
	}
	out := &SystemPeriodResult{ID: id, Rows: []PeriodPlanRow{}}
	err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		e, err := newEnv(ctx, tx, tx)
		if err != nil {
			return err
		}
		sp, err := loadSystemPeriod(ctx, tx, id)
		if err != nil {
			return err
		}
		if !sp.fixed() {
			return biz.InvalidField("id", "この期間は確定していません。")
		}
		if locked, err := periodHasClosedMonth(ctx, tx, e, sp); err != nil {
			return err
		} else if locked != "" {
			return biz.State(CodePeriodLocked,
				fmt.Sprintf("この対象期間には締め済みの月（%s分）が含まれるため、確定を取り消せません。", monthText(locked)),
				"先にその月の締めを解除してください。")
		}
		now := timeutil.NowString()
		if _, err := tx.ExecContext(ctx, `
            UPDATE work_system_period SET status = 'draft', updated_at = ?, updated_by = ?, version = version + 1
            WHERE id = ?`, now, actor.UserID, id); err != nil {
			return translateDBError(err)
		}
		if err := insertPeriodEvent(ctx, tx, id, "cancel", sp.Version, reason, sp.StartDate <= s.today(), "", "", actor.UserID, now); err != nil {
			return err
		}
		out.Message = "対象期間の確定を取り消しました。確定するまで、対象期間の時間外は計算しません。"
		return audit.Write(ctx, tx, actor.Entry(audit.ActionSettingUpdate, "work_system_period", id,
			fmt.Sprintf("対象期間（%s）の確定を取り消しました", periodRangeText(sp.StartDate, sp.EndDate)),
			map[string]any{"reason": reason}))
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// periodHasClosedMonth は、期間の中に締め済みの月があればその月を返す。
func periodHasClosedMonth(ctx context.Context, q store.Queryer, e *env, sp *SystemPeriod) (string, error) {
	var label sql.NullString
	err := q.QueryRowContext(ctx, `
        SELECT MIN(m.period) FROM attendance_month m
        WHERE m.status = 'closed' AND m.period_from <= ? AND m.period_to >= ?`, sp.EndDate, sp.StartDate).Scan(&label)
	if err != nil {
		return "", err
	}
	_ = e
	return label.String, nil
}

// ---------------------------------------------------------------------------
// 履歴
// ---------------------------------------------------------------------------

// PeriodEvent は期間の作成・確定・変更の記録 1 件。
type PeriodEvent struct {
	ID        int64  `json:"id"`
	Kind      string `json:"kind"`
	KindLabel string `json:"kind_label"`
	Seq       int    `json:"seq"`
	Reason    string `json:"reason"`
	Late      bool   `json:"late"`
	Actor     string `json:"actor"`
	CreatedAt string `json:"created_at"`
}

var periodEventLabels = map[string]string{
	"create": "作成", "fix": "確定", "change": "確定後の変更", "cancel": "確定の取り消し",
}

// SystemPeriodEvents は期間の記録を新しい順に返す。
func (s *Service) SystemPeriodEvents(ctx context.Context, vis rbac.Visibility, id int64) ([]PeriodEvent, error) {
	if !vis.All {
		return nil, rbac.ErrForbidden
	}
	rows, err := s.db.Read().QueryContext(ctx, `
        SELECT e.id, e.kind, e.seq, e.reason, e.late, COALESCE(u.display_name, ''), e.created_at
        FROM work_system_period_event e LEFT JOIN app_user u ON u.id = e.actor_user_id
        WHERE e.period_id = ? ORDER BY e.id DESC`, id)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []PeriodEvent{}
	for rows.Next() {
		var ev PeriodEvent
		var late int
		if err := rows.Scan(&ev.ID, &ev.Kind, &ev.Seq, &ev.Reason, &late, &ev.Actor, &ev.CreatedAt); err != nil {
			return nil, err
		}
		ev.Late, ev.KindLabel = late == 1, periodEventLabels[ev.Kind]
		out = append(out, ev)
	}
	return out, rows.Err()
}

// fixedPeriodFor は、社員のその日が、確定した変形労働時間制の対象期間に入っていればその期間を返す。
func (e *env) fixedPeriodFor(empID int64, date string) (*SystemPeriod, error) {
	p, err := e.planFor(empID, date)
	if err != nil {
		return nil, err
	}
	if !SystemNeedsFix(p.WorkSystem) || !p.SystemFixed || p.SystemPeriodID == 0 {
		return nil, nil
	}
	b, err := e.patterns()
	if err != nil {
		return nil, err
	}
	return b.periodAt(p.PatternID, date), nil
}
