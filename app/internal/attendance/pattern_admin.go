package attendance

import (
	"context"
	"database/sql"
	"encoding/json"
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

// ---------------------------------------------------------------------------
// 勤務の型の管理（型・版・割り当て・シフト・どの型が使われたかの確認）。
// ---------------------------------------------------------------------------
//
// 権限は勤怠の設定（attendance.setting:update）。型の中身・会社と雇用区分の割り当ては会社全体のことのため、
// 全社の範囲の人だけが変えられる。部署・社員の割り当てとシフトは、その部署・社員が範囲に入る人が変えられる。
// どの変更も、記録のある過去の日の計算は黙って変えない（設定の変更を反映 pending.go で、確かめてから反映する）。

// StateError の種類（勤務の型）。
const (
	CodePatternInUse  = "pattern_in_use"
	CodeAssignOverlap = "assignment_overlap"
	CodeAssignLocked  = "assignment_locked"
)

// firstDate は「はじめから」を表す日（型の最初の版・会社の標準の最初の割り当て）。
const firstDate = "0001-01-01"

// DepartmentOption は割り当ての相手に選べる部署。
type DepartmentOption struct {
	ID       int64  `json:"id"`
	Name     string `json:"name"`
	ParentID *int64 `json:"parent_id"`
	InScope  bool   `json:"in_scope"`
}

// PatternsView は勤務の型の画面の内容。
type PatternsView struct {
	Patterns        []WorkPattern          `json:"patterns"`
	Assignments     []Assignment           `json:"assignments"`
	Departments     []DepartmentOption     `json:"departments"`
	EmploymentTypes []EmploymentTypeOption `json:"employment_types"`
	Employees       []EmployeeRef          `json:"employees"`
	WorkSystems     []WorkSystem           `json:"work_systems"`
	Today           string                 `json:"today"`
	RoundingCaution string                 `json:"rounding_caution"`
	// 丸めについて画面に必ず出す説明（打刻は書き換えない・一方的に不利な丸め・入れなかった決まり）
	RoundingKeepPunch  string `json:"rounding_keep_punch"`
	RoundingOneSided   string `json:"rounding_one_sided"`
	RoundingNotAdded   string `json:"rounding_not_added"`
	RoundingDisplayHow string `json:"rounding_display_note"`
	// CompanyWide は全社の範囲か（型の中身・会社と雇用区分の割り当てを変えられる）
	CompanyWide     bool         `json:"company_wide"`
	CompanyStandard *PlanSegment `json:"company_standard"`
	// CanChangeWorkSystem は、確定した変形労働時間制の対象期間を変えられる人か（HTTP 層が権限から入れる）
	CanChangeWorkSystem bool `json:"can_change_work_system"`
	// FlexUnsupported は、フレックスタイム制で対応していない扱い（画面に必ず出す）
	FlexUnsupported []string `json:"flex_unsupported"`
	// VariableNote は、変形労働時間制の時間外の判定の出どころ（行政解釈）
	VariableNote string `json:"variable_note"`
}

// PatternsView は勤務の型の画面の内容を返す（割り当ては見てよい範囲の部署・社員の分）。
func (s *Service) PatternsView(ctx context.Context, vis rbac.Visibility) (*PatternsView, error) {
	q := s.db.Read()
	st, err := loadSettings(ctx, q)
	if err != nil {
		return nil, err
	}
	b, err := loadPatternBook(ctx, q, st)
	if err != nil {
		return nil, err
	}
	today := s.today()
	v := &PatternsView{Patterns: []WorkPattern{}, Assignments: []Assignment{}, Departments: []DepartmentOption{},
		Employees: []EmployeeRef{}, EmploymentTypes: employmentTypes, WorkSystems: PatternWorkSystems(),
		Today: today, RoundingCaution: RoundingCaution, RoundingKeepPunch: RoundingKeepPunch,
		RoundingOneSided: RoundingOneSidedCaution, RoundingNotAdded: RoundingNotAdded, RoundingDisplayHow: RoundingDisplayNote,
		CompanyWide: vis.All, CompanyStandard: b.companyStandard(today),
		FlexUnsupported: FlexUnsupported(), VariableNote: VariableInterpretationNote}

	used := map[int64]bool{}
	for _, a := range b.assigns {
		used[a.Pattern] = true
	}
	rows, err := q.QueryContext(ctx, `
        SELECT id, code, name, note, is_active, version, updated_at FROM work_pattern
        ORDER BY CASE code WHEN 'company' THEN 0 ELSE 1 END, is_active DESC, name, id`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var p WorkPattern
		var active int
		if err := rows.Scan(&p.ID, &p.Code, &p.Name, &p.Note, &active, &p.Version, &p.UpdatedAt); err != nil {
			_ = rows.Close()
			return nil, err
		}
		p.IsActive, p.InUse = active == 1, used[p.ID]
		p.Versions = sortedVersions(b.versions[p.ID])
		v.Patterns = append(v.Patterns, p)
	}
	_ = rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	if v.Assignments, err = listAssignments(ctx, q, vis); err != nil {
		return nil, err
	}
	rows, err = q.QueryContext(ctx, `SELECT id, name, parent_id FROM department WHERE deleted_at IS NULL ORDER BY sort_order, name, id`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var d DepartmentOption
		var parent sql.NullInt64
		if err := rows.Scan(&d.ID, &d.Name, &parent); err != nil {
			_ = rows.Close()
			return nil, err
		}
		if parent.Valid {
			pv := parent.Int64
			d.ParentID = &pv
		}
		id := d.ID
		d.InScope = vis.AllowsDepartment(&id)
		v.Departments = append(v.Departments, d)
	}
	_ = rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	emps, err := employeesInScope(ctx, q, vis, nil)
	if err != nil {
		return nil, err
	}
	if emps != nil {
		v.Employees = emps
	}
	return v, nil
}

// listAssignments は見てよい範囲の割り当て（会社・雇用区分の分は全員に見せる。部署・社員の分は範囲の中だけ）。
func listAssignments(ctx context.Context, q store.Queryer, vis rbac.Visibility) ([]Assignment, error) {
	rows, err := q.QueryContext(ctx, `
        SELECT a.id, a.level, a.department_id, a.employment_type, a.employee_id, a.pattern_id, p.name,
               a.effective_from, COALESCE(a.effective_to, ''), a.note, a.version,
               COALESCE(dp.name, ''), COALESCE(e.last_name || ' ' || e.first_name, ''), e.department_id
        FROM work_pattern_assignment a
        JOIN work_pattern p ON p.id = a.pattern_id
        LEFT JOIN department dp ON dp.id = a.department_id
        LEFT JOIN employee e ON e.id = a.employee_id
        ORDER BY CASE a.level WHEN 'company' THEN 0 WHEN 'department' THEN 1 WHEN 'employment_type' THEN 2 ELSE 3 END,
                 COALESCE(dp.name, ''), a.employment_type, COALESCE(e.employee_no, ''), a.effective_from, a.id`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []Assignment{}
	for rows.Next() {
		var a Assignment
		var dept, emp, empDept sql.NullInt64
		var deptName, empName string
		if err := rows.Scan(&a.ID, &a.Level, &dept, &a.EmploymentType, &emp, &a.PatternID, &a.PatternName,
			&a.EffectiveFrom, &a.EffectiveTo, &a.Note, &a.Version, &deptName, &empName, &empDept); err != nil {
			return nil, err
		}
		a.LevelLabel = AssignLevelLabel(a.Level)
		switch a.Level {
		case AssignCompany:
			a.TargetLabel = "会社全体"
		case AssignDepartment:
			if !dept.Valid {
				continue
			}
			d := dept.Int64
			a.DepartmentID, a.TargetLabel = &d, deptName
			if !vis.AllowsDepartment(&d) {
				continue
			}
		case AssignEmploymentType:
			a.TargetLabel = EmploymentTypeLabel(a.EmploymentType)
		case AssignEmployee:
			if !emp.Valid {
				continue
			}
			id := emp.Int64
			a.EmployeeID, a.TargetLabel = &id, empName
			var dp *int64
			if empDept.Valid {
				dv := empDept.Int64
				dp = &dv
			}
			if !vis.AllowsEmployee(id, dp) {
				continue
			}
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// ---------------------------------------------------------------------------
// 型の中身の入力
// ---------------------------------------------------------------------------

// PatternInput は勤務の型の版の入力（新しい型を作るとき・版を足すとき）。
type PatternInput struct {
	Name          string `json:"name"`
	Note          string `json:"note"`
	EffectiveFrom string `json:"effective_from"`
	WorkSystem    string `json:"work_system"`
	// Flex・Variable は労働時間制ごとの設定（work_system が flex / variable_* のときだけ使う）
	Flex         FlexParams     `json:"flex"`
	Variable     VariableParams `json:"variable"`
	WorkStart    string         `json:"work_start"`
	WorkEnd      string         `json:"work_end"`
	Breaks       []BreakSlot    `json:"breaks"`
	BreakMinutes int            `json:"break_minutes"`
	AutoBreak    bool           `json:"auto_break"`
	// ScheduledMinutes は所定労働時間（分）。0 なら始業から終業までから休憩を引いた時間
	ScheduledMinutes    int      `json:"scheduled_minutes"`
	WorkWeekdays        []int    `json:"work_weekdays"`
	LegalHolidayWeekday int      `json:"legal_holiday_weekday"`
	UseCompanyCalendar  bool     `json:"use_company_calendar"`
	LateEarlyRule       string   `json:"late_early_rule"`
	Rounding            Rounding `json:"rounding"`
	// NoPunch は「打刻の要らない型」（直行直帰が常の職種など）。この型の日は「未確認」にしない
	NoPunch bool `json:"no_punch"`
	// RoundingReason は丸めを使う理由（丸めを使うときは必須。版は追記だけのため、そのまま履歴になる）
	RoundingReason string `json:"rounding_reason"`
	// RoundingAcknowledged は、労働者に一方的に不利な丸め（短く数えるだけ）だと確かめた印
	RoundingAcknowledged bool   `json:"rounding_acknowledged"`
	Location             string `json:"location"`
	VersionNote          string `json:"version_note"`
	// ChangeReason は、確定した変形労働時間制の対象期間にかかる版を足すときの理由（記録に残す）
	ChangeReason string `json:"change_reason"`
	// Version は型の版（同時に直したときの上書きを防ぐ。版を足すとき）
	Version int `json:"version"`
}

// normalizeSlots は休憩の時間帯を確かめ、始業から終業の中に並べる。msg が空でなければ誤り。
func normalizeSlots(start, end int, slots []BreakSlot) ([]BreakSlot, string) {
	out := []BreakSlot{}
	if len(slots) > 5 {
		return out, "休憩の時間帯は 5 つまでにしてください。"
	}
	var spans [][2]int
	for _, b := range slots {
		bs, ok1 := legal.ParseClock(normalizeClock(b.Start))
		be, ok2 := legal.ParseClock(normalizeClock(b.End))
		if !ok1 || !ok2 {
			return out, "休憩の時刻を「12:00」の形で入力してください。"
		}
		if bs == be {
			return out, "休憩のはじめとおわりを別の時刻にしてください。"
		}
		abs := slotsFrom([]BreakSlot{{Start: fmt.Sprintf("%02d:%02d", bs/60, bs%60), End: fmt.Sprintf("%02d:%02d", be/60, be%60)}}, start)
		if len(abs) != 1 || abs[0][0] < start || abs[0][1] > end {
			return out, "休憩の時間帯は、始業から終業までの中にしてください。"
		}
		spans = append(spans, abs[0])
		out = append(out, BreakSlot{Start: fmt.Sprintf("%02d:%02d", bs/60, bs%60), End: fmt.Sprintf("%02d:%02d", be/60, be%60)})
	}
	idx := make([]int, len(spans))
	for i := range idx {
		idx[i] = i
	}
	sort.Slice(idx, func(i, j int) bool { return spans[idx[i]][0] < spans[idx[j]][0] })
	sorted := make([]BreakSlot, len(out))
	for i, k := range idx {
		sorted[i] = out[k]
		if i > 0 && spans[k][0] < spans[idx[i-1]][1] {
			return out, "休憩の時間帯が重なっています。"
		}
	}
	return sorted, ""
}

func validRounding(r RoundRule) bool {
	switch r.Unit {
	case 0, 1:
		return r.Dir == "" || r.Dir == RoundUp || r.Dir == RoundDown
	case 5, 10, 15, 30:
		return r.Dir == RoundUp || r.Dir == RoundDown
	}
	return false
}

// normalizeRounding は丸めの入力を確かめる。
//
//   - 既定は丸めない。給与計算の丸めと、表示だけの丸めは別に決める
//   - 丸めを使うときは理由が要る（版は追記だけのため、そのまま履歴になる）
//   - 労働者に一方的に不利な丸め（短く数えるだけ）は、確認の印が無ければ保存しない（既定にはしない）
func normalizeRounding(in *PatternInput, errs map[string]string) {
	in.RoundingReason = strings.TrimSpace(in.RoundingReason)
	rules := []*RoundRule{&in.Rounding.In, &in.Rounding.Out, &in.Rounding.Display.In, &in.Rounding.Display.Out}
	for _, r := range rules {
		if !validRounding(*r) {
			errs["rounding"] = "丸めは、単位（5・10・15・30分）と向き（切り上げ・切り捨て）を選んでください。"
			return
		}
	}
	for _, r := range rules {
		if !r.active() {
			*r = RoundRule{}
		}
	}
	if in.Rounding.none() {
		in.Rounding.Reason, in.RoundingReason, in.RoundingAcknowledged = "", "", false
		return
	}
	if len([]rune(in.RoundingReason)) > 200 {
		errs["rounding_reason"] = "丸めの理由は 200 文字以内にしてください。"
	}
	if in.RoundingReason == "" {
		errs["rounding_reason"] = "丸めを使うときは、その理由を入れてください（いつから・なぜ丸めるかを記録に残します）。"
	}
	if in.Rounding.OneSided() && !in.RoundingAcknowledged {
		errs["rounding"] = RoundingOneSidedCaution
	}
	in.Rounding.Reason = in.RoundingReason
}

// normalizePatternInput は型の中身の入力を確かめ、保存の形にそろえる。
func normalizePatternInput(in *PatternInput, requireName bool) error {
	errs := map[string]string{}
	in.Name, in.Note, in.Location, in.VersionNote = strings.TrimSpace(in.Name), strings.TrimSpace(in.Note),
		strings.TrimSpace(in.Location), strings.TrimSpace(in.VersionNote)
	if requireName && in.Name == "" {
		errs["name"] = "勤務の型の名前を入力してください（例: パート（午後））。"
	}
	if len([]rune(in.Name)) > 50 {
		errs["name"] = "名前は 50 文字以内にしてください。"
	}
	if len([]rune(in.Note)) > 200 || len([]rune(in.VersionNote)) > 200 {
		errs["note"] = "メモは 200 文字以内にしてください。"
	}
	if _, ok := parseDate(in.EffectiveFrom); !ok {
		errs["effective_from"] = "いつから使うかを選んでください。"
	}
	if in.WorkSystem == "" {
		in.WorkSystem = WorkSystemNormal
	}
	if _, ok := SystemFor(in.WorkSystem); !ok {
		errs["work_system"] = "「" + PatternSystemLabel(in.WorkSystem) + "」はまだ選べません。ほかの労働時間制を選んでください。"
	}
	switch in.WorkSystem {
	case WorkSystemFlex:
		validateFlex(&in.Flex, errs)
		in.Variable = VariableParams{}
	case WorkSystemVariableMonth, WorkSystemVariableYear:
		validateVariable(&in.Variable, in.WorkSystem, errs)
		in.Flex = FlexParams{}
	default:
		in.Flex, in.Variable = FlexParams{}, VariableParams{}
	}
	start, ok1 := legal.ParseClock(normalizeClock(in.WorkStart))
	end, ok2 := legal.ParseClock(normalizeClock(in.WorkEnd))
	if !ok1 {
		errs["work_start"] = "始業の時刻を「9:00」の形で入力してください。"
	}
	if !ok2 {
		errs["work_end"] = "終業の時刻を「18:00」の形で入力してください（日をまたぐときは翌日の時刻。例: 夜勤の「7:00」）。"
	}
	if ok1 && ok2 && start == end {
		errs["work_end"] = "終業は始業と別の時刻にしてください。"
	}
	if in.BreakMinutes < 0 || in.BreakMinutes > 240 {
		errs["break_minutes"] = "休憩（分）は 0〜240 分で入力してください。"
	}
	var slots [][2]int
	if ok1 && ok2 && start != end {
		in.WorkStart, in.WorkEnd = fmt.Sprintf("%02d:%02d", start/60, start%60), fmt.Sprintf("%02d:%02d", end/60, end%60)
		if end <= start {
			end += 1440
		}
		norm, msg := normalizeSlots(start, end, in.Breaks)
		if msg != "" {
			errs["breaks"] = msg
		} else {
			in.Breaks = norm
			if len(in.Breaks) > 0 {
				in.BreakMinutes = 0 // 時間帯を決めたときは、分の休憩は使わない
			}
			slots = slotsFrom(in.Breaks, start)
		}
		derived := derivedScheduled(start, end, slots, in.BreakMinutes)
		switch {
		case derived <= 0:
			errs["break_minutes"] = "休憩が、始業から終業までの時間より長くなっています。"
		case in.ScheduledMinutes < 0 || in.ScheduledMinutes > derived:
			errs["scheduled_minutes"] = fmt.Sprintf("所定労働時間は、始業から終業までから休憩を引いた時間（%s）以下にしてください。", legal.FormatMinutes(derived))
		case in.ScheduledMinutes == 0:
			in.ScheduledMinutes = derived
		}
	}
	if in.Breaks == nil {
		in.Breaks = []BreakSlot{}
	}
	seen := map[int]bool{}
	var days []int
	for _, d := range in.WorkWeekdays {
		if d < 0 || d > 6 {
			errs["work_weekdays"] = "出勤の曜日が正しくありません。"
			continue
		}
		if !seen[d] {
			seen[d] = true
			days = append(days, d)
		}
	}
	sort.Ints(days)
	if days == nil {
		days = []int{} // 出勤の曜日を選ばない型は「出勤日はシフトで決める」（シフトの無い日は所定の休日）
	}
	in.WorkWeekdays = days
	switch {
	case in.LegalHolidayWeekday < -1 || in.LegalHolidayWeekday > 6:
		errs["legal_holiday_weekday"] = "法定休日の曜日を選んでください。"
	case in.LegalHolidayWeekday >= 0 && seen[in.LegalHolidayWeekday]:
		errs["legal_holiday_weekday"] = "法定休日は、出勤しない曜日から選んでください。"
	}
	if in.LateEarlyRule == "" {
		in.LateEarlyRule = LateEarlyScheduled
	}
	if in.LateEarlyRule != LateEarlyScheduled && in.LateEarlyRule != LateEarlyNone {
		errs["late_early_rule"] = "遅刻・早退の判定の方法を選んでください。"
	}
	normalizeRounding(in, errs)
	if len([]rune(in.Location)) > 100 {
		errs["location"] = "勤務場所は 100 文字以内にしてください。"
	}
	if len(errs) > 0 {
		return biz.Invalid(errs)
	}
	return nil
}

func insertVersion(ctx context.Context, tx *sql.Tx, patternID int64, in PatternInput, actorID int64) (int64, error) {
	res, err := tx.ExecContext(ctx, `
        INSERT INTO work_pattern_version
            (pattern_id, effective_from, work_system, system_params, work_start, work_end, breaks, break_minutes,
             auto_break, scheduled_minutes, work_weekdays, legal_holiday_weekday, use_company_calendar,
             late_early_rule, rounding, punch_required, rounding_reason, location, note, created_at, created_by)
        VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		patternID, in.EffectiveFrom, in.WorkSystem, systemParamsJSON(in), in.WorkStart, in.WorkEnd, marshalJSON(in.Breaks), in.BreakMinutes,
		boolInt(in.AutoBreak), in.ScheduledMinutes, formatWeekdays(in.WorkWeekdays), in.LegalHolidayWeekday,
		boolInt(in.UseCompanyCalendar), in.LateEarlyRule, marshalJSON(in.Rounding), boolInt(!in.NoPunch), in.RoundingReason,
		in.Location, in.VersionNote, timeutil.NowString(), actorID)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// systemParamsJSON は、労働時間制ごとの設定を work_pattern_version.system_params の形にする。
func systemParamsJSON(in PatternInput) string {
	switch in.WorkSystem {
	case WorkSystemFlex:
		return marshalJSON(in.Flex)
	case WorkSystemVariableMonth, WorkSystemVariableYear:
		return marshalJSON(in.Variable)
	}
	return "{}"
}

func versionOfInput(in PatternInput) PatternVersion {
	v := PatternVersion{WorkSystem: in.WorkSystem, WorkStart: in.WorkStart, WorkEnd: in.WorkEnd, Breaks: in.Breaks,
		BreakMinutes: in.BreakMinutes, ScheduledMinutes: in.ScheduledMinutes, WorkWeekdays: in.WorkWeekdays,
		LegalHolidayWeekday: in.LegalHolidayWeekday, LateEarlyRule: in.LateEarlyRule, Rounding: in.Rounding,
		PunchRequired: !in.NoPunch, RoundingReason: in.RoundingReason, Location: in.Location}
	v.SystemParams = map[string]any{}
	_ = json.Unmarshal([]byte(systemParamsJSON(in)), &v.SystemParams)
	v.finish()
	return v
}

func summaryOfInput(in PatternInput) string { return versionOfInput(in).Summary }

// PatternSaveResult は型の保存の結果（注意と、反映の確かめが要る日の数）。
type PatternSaveResult struct {
	ID        int64    `json:"id"`
	VersionID int64    `json:"version_id"`
	Warnings  []string `json:"warnings"`
	Message   string   `json:"message"`
}

// CreatePattern は勤務の型を作る（最初の版つき）。全社の範囲の人だけ。
func (s *Service) CreatePattern(ctx context.Context, vis rbac.Visibility, in PatternInput, actor biz.Actor) (*PatternSaveResult, error) {
	if !vis.All {
		return nil, rbac.ErrForbidden
	}
	if strings.TrimSpace(in.EffectiveFrom) == "" {
		in.EffectiveFrom = firstDate
	}
	if err := normalizePatternInput(&in, true); err != nil {
		return nil, err
	}
	out := &PatternSaveResult{Warnings: roundingWarnings(in.Rounding)}
	err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM work_pattern WHERE name = ?`, in.Name).Scan(&n); err != nil {
			return err
		}
		if n > 0 {
			return biz.InvalidField("name", "同じ名前の勤務の型があります。別の名前にしてください。")
		}
		now := timeutil.NowString()
		res, err := tx.ExecContext(ctx, `
            INSERT INTO work_pattern (name, note, created_at, created_by, updated_at, updated_by) VALUES (?, ?, ?, ?, ?, ?)`,
			in.Name, in.Note, now, actor.UserID, now, actor.UserID)
		if err != nil {
			return err
		}
		if out.ID, err = res.LastInsertId(); err != nil {
			return err
		}
		if out.VersionID, err = insertVersion(ctx, tx, out.ID, in, actor.UserID); err != nil {
			return err
		}
		return audit.Write(ctx, tx, actor.Entry(audit.ActionSettingUpdate, "work_pattern", out.ID,
			fmt.Sprintf("勤務の型「%s」を作りました（%s）", in.Name, summaryOfInput(in)), map[string]any{"version": in}))
	})
	if err != nil {
		return nil, err
	}
	out.Message = "勤務の型「" + in.Name + "」を作りました。使うには「割り当て」で、会社・部署・雇用区分・社員に当ててください。"
	return out, nil
}

// AddPatternVersion は型の中身を、選んだ日から変える（新しい版を足す。過去の版は変えない）。全社の範囲の人だけ。
//
// 確定した変形労働時間制の対象期間にかかる日から変えるときは、「確定した対象期間を変える」権限（canChange）と
// 理由が要る。
func (s *Service) AddPatternVersion(ctx context.Context, vis rbac.Visibility, canChange bool, patternID int64, in PatternInput, actor biz.Actor) (*PatternSaveResult, error) {
	if !vis.All {
		return nil, rbac.ErrForbidden
	}
	if err := normalizePatternInput(&in, false); err != nil {
		return nil, err
	}
	reason := strings.TrimSpace(in.ChangeReason)
	out := &PatternSaveResult{ID: patternID, Warnings: roundingWarnings(in.Rounding)}
	var name string
	err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		var version int
		err := tx.QueryRowContext(ctx, `SELECT name, version FROM work_pattern WHERE id = ?`, patternID).Scan(&name, &version)
		if errors.Is(err, sql.ErrNoRows) {
			return store.ErrNotFound
		}
		if err != nil {
			return err
		}
		if in.Version != 0 && in.Version != version {
			return store.ErrConflict
		}
		e, err := newEnv(ctx, tx, tx)
		if err != nil {
			return err
		}
		b, err := e.patterns()
		if err != nil {
			return err
		}
		now := timeutil.NowString()
		for _, sp := range b.periods[patternID] {
			if !sp.fixed() || sp.EndDate < in.EffectiveFrom {
				continue
			}
			if !canChange {
				return biz.State(CodePeriodFixed, fmt.Sprintf(
					"確定した対象期間（%s）にかかる日から中身を変えようとしています。「確定した対象期間を変える」権限が必要です。",
					periodRangeText(sp.StartDate, sp.EndDate)), "管理者に依頼してください。")
			}
			if reason == "" {
				return biz.InvalidField("change_reason", fmt.Sprintf(
					"確定した対象期間（%s）にかかる日から中身を変えます。理由を入れてください（記録に残します）。",
					periodRangeText(sp.StartDate, sp.EndDate)))
			}
			if err := insertPeriodEvent(ctx, tx, sp.ID, "change", sp.Version, reason, sp.StartDate <= s.today(), "",
				marshalJSON(map[string]any{"effective_from": in.EffectiveFrom}), actor.UserID, now); err != nil {
				return err
			}
		}
		if out.VersionID, err = insertVersion(ctx, tx, patternID, in, actor.UserID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE work_pattern SET version = version + 1, updated_at = ?, updated_by = ? WHERE id = ?`,
			timeutil.NowString(), actor.UserID, patternID); err != nil {
			return err
		}
		return audit.Write(ctx, tx, actor.Entry(audit.ActionSettingUpdate, "work_pattern", patternID,
			fmt.Sprintf("勤務の型「%s」の中身を %s から変えました（%s）", name, jpShortDate(in.EffectiveFrom), summaryOfInput(in)),
			map[string]any{"version": in}))
	})
	if err != nil {
		return nil, err
	}
	out.Message = fmt.Sprintf("勤務の型「%s」を %s から変えました。締めた月の勤怠は変わりません。記録のある過去の日は「設定の変更を反映」で確かめてから反映します。",
		name, jpShortDate(in.EffectiveFrom))
	return out, nil
}

// PatternMetaInput は型の名前・メモ・使うかどうか。
type PatternMetaInput struct {
	Name     string `json:"name"`
	Note     string `json:"note"`
	IsActive bool   `json:"is_active"`
	Version  int    `json:"version"`
}

// UpdatePattern は型の名前・メモ・使うかどうかを変える（中身は版で変える）。全社の範囲の人だけ。
func (s *Service) UpdatePattern(ctx context.Context, vis rbac.Visibility, id int64, in PatternMetaInput, actor biz.Actor) error {
	if !vis.All {
		return rbac.ErrForbidden
	}
	name := strings.TrimSpace(in.Name)
	switch {
	case name == "":
		return biz.InvalidField("name", "勤務の型の名前を入力してください。")
	case len([]rune(name)) > 50:
		return biz.InvalidField("name", "名前は 50 文字以内にしてください。")
	case len([]rune(in.Note)) > 200:
		return biz.InvalidField("note", "メモは 200 文字以内にしてください。")
	}
	today := s.today()
	return s.db.Tx(ctx, func(tx *sql.Tx) error {
		var code, before string
		var version, active int
		err := tx.QueryRowContext(ctx, `SELECT code, name, version, is_active FROM work_pattern WHERE id = ?`, id).Scan(&code, &before, &version, &active)
		if errors.Is(err, sql.ErrNoRows) {
			return store.ErrNotFound
		}
		if err != nil {
			return err
		}
		if in.Version != version {
			return store.ErrConflict
		}
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM work_pattern WHERE name = ? AND id <> ?`, name, id).Scan(&n); err != nil {
			return err
		}
		if n > 0 {
			return biz.InvalidField("name", "同じ名前の勤務の型があります。別の名前にしてください。")
		}
		if !in.IsActive && active == 1 {
			if err := tx.QueryRowContext(ctx, `
                SELECT COUNT(*) FROM work_pattern_assignment
                WHERE pattern_id = ? AND (effective_to IS NULL OR effective_to >= ?)`, id, today).Scan(&n); err != nil {
				return err
			}
			if n > 0 || code == PatternCompanyCode {
				return biz.State(CodePatternInUse, "この勤務の型は、今日かこれからの割り当てで使っているため、止められません。",
					"先に割り当てを終えるか、別の型に替えてから止めてください。")
			}
		}
		if _, err := tx.ExecContext(ctx, `
            UPDATE work_pattern SET name = ?, note = ?, is_active = ?, version = version + 1, updated_at = ?, updated_by = ?
            WHERE id = ?`, name, strings.TrimSpace(in.Note), boolInt(in.IsActive), timeutil.NowString(), actor.UserID, id); err != nil {
			return err
		}
		return audit.Write(ctx, tx, actor.Entry(audit.ActionSettingUpdate, "work_pattern", id,
			fmt.Sprintf("勤務の型「%s」の名前・使うかどうかを変えました", name),
			map[string]any{"before": map[string]any{"name": before, "is_active": active == 1}, "after": in}))
	})
}

// ---------------------------------------------------------------------------
// 割り当て
// ---------------------------------------------------------------------------

// AssignmentInput は割り当ての入力。
type AssignmentInput struct {
	Level          string `json:"level"`
	DepartmentID   int64  `json:"department_id"`
	EmploymentType string `json:"employment_type"`
	EmployeeID     int64  `json:"employee_id"`
	PatternID      int64  `json:"pattern_id"`
	EffectiveFrom  string `json:"effective_from"`
	EffectiveTo    string `json:"effective_to"`
	Note           string `json:"note"`
}

// AssignmentResult は割り当ての結果（前の割り当てを終えた・分けたことを知らせる）。
type AssignmentResult struct {
	ID      int64    `json:"id"`
	Changes []string `json:"changes"`
	Message string   `json:"message"`
}

// assignScope は、割り当ての相手を変えてよい範囲かを確かめる（会社・雇用区分は全社の範囲だけ）。
func assignScope(ctx context.Context, q store.Queryer, vis rbac.Visibility, level string, dept, emp int64) error {
	switch level {
	case AssignCompany, AssignEmploymentType:
		if !vis.All {
			return rbac.ErrForbidden
		}
	case AssignDepartment:
		d := dept
		if !vis.All && !vis.AllowsDepartment(&d) {
			return rbac.ErrForbidden
		}
	case AssignEmployee:
		e, err := loadEmployee(ctx, q, emp)
		if err != nil {
			return err
		}
		if !vis.AllowsEmployee(e.ID, e.DepartmentID) {
			return rbac.ErrForbidden
		}
	}
	return nil
}

func targetText(level string, deptName, empName, typ string) string {
	switch level {
	case AssignCompany:
		return "会社全体"
	case AssignDepartment:
		return deptName
	case AssignEmploymentType:
		return EmploymentTypeLabel(typ)
	default:
		return empName
	}
}

// AddAssignment は型を割り当てる。同じ相手の、前から続く割り当てと期間が重なるときは、前の割り当てを前の日で終える
// （期間を決めた割り当てなら、その後に前の割り当てを続ける）。そのほかの重なりは断る。
func (s *Service) AddAssignment(ctx context.Context, vis rbac.Visibility, in AssignmentInput, actor biz.Actor) (*AssignmentResult, error) {
	errs := map[string]string{}
	switch in.Level {
	case AssignCompany, AssignDepartment, AssignEmploymentType, AssignEmployee:
	default:
		errs["level"] = "会社・部署・雇用区分・社員のどれに当てるかを選んでください。"
	}
	if _, ok := parseDate(in.EffectiveFrom); !ok {
		errs["effective_from"] = "いつから使うかを選んでください。"
	}
	in.EffectiveTo = strings.TrimSpace(in.EffectiveTo)
	if in.EffectiveTo != "" {
		if _, ok := parseDate(in.EffectiveTo); !ok || in.EffectiveTo < in.EffectiveFrom {
			errs["effective_to"] = "いつまで使うかは、使いはじめの日と同じか後の日にしてください（空なら終わりなし）。"
		}
	}
	if in.Level == AssignCompany && in.EffectiveTo != "" {
		errs["effective_to"] = "会社の標準は終わりの日を決めません（別の型を、いつからか選んで割り当てます）。"
	}
	if in.Level == AssignEmploymentType && EmploymentTypeLabel(in.EmploymentType) == in.EmploymentType {
		errs["employment_type"] = "雇用区分を選んでください。"
	}
	if in.Level == AssignDepartment && in.DepartmentID <= 0 {
		errs["department_id"] = "部署を選んでください。"
	}
	if in.Level == AssignEmployee && in.EmployeeID <= 0 {
		errs["employee_id"] = "社員を選んでください。"
	}
	if len([]rune(strings.TrimSpace(in.Note))) > 200 {
		errs["note"] = "メモは 200 文字以内にしてください。"
	}
	if len(errs) > 0 {
		return nil, biz.Invalid(errs)
	}
	out := &AssignmentResult{Changes: []string{}}
	err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		if err := assignScope(ctx, tx, vis, in.Level, in.DepartmentID, in.EmployeeID); err != nil {
			return err
		}
		var pname string
		var active int
		err := tx.QueryRowContext(ctx, `SELECT name, is_active FROM work_pattern WHERE id = ?`, in.PatternID).Scan(&pname, &active)
		if errors.Is(err, sql.ErrNoRows) || (err == nil && active != 1) {
			return biz.InvalidField("pattern_id", "使っている勤務の型を選んでください。")
		}
		if err != nil {
			return err
		}
		var deptName, empName string
		switch in.Level {
		case AssignDepartment:
			if err := tx.QueryRowContext(ctx, `SELECT name FROM department WHERE id = ? AND deleted_at IS NULL`, in.DepartmentID).Scan(&deptName); err != nil {
				if errors.Is(err, sql.ErrNoRows) {
					return biz.InvalidField("department_id", "部署が見つかりません。")
				}
				return err
			}
		case AssignEmployee:
			emp, err := loadEmployee(ctx, tx, in.EmployeeID)
			if err != nil {
				return err
			}
			empName = emp.Name
		}
		// 同じ相手の割り当て
		where, args := sameTarget(in.Level, in.DepartmentID, in.EmploymentType, in.EmployeeID)
		rows, err := tx.QueryContext(ctx, `
            SELECT a.id, a.pattern_id, a.effective_from, COALESCE(a.effective_to, ''), a.note, p.name
            FROM work_pattern_assignment a JOIN work_pattern p ON p.id = a.pattern_id
            WHERE `+where+` ORDER BY a.effective_from`, args...)
		if err != nil {
			return err
		}
		type existing struct {
			id, pattern    int64
			from, to, note string
			name           string
		}
		var list []existing
		for rows.Next() {
			var x existing
			if err := rows.Scan(&x.id, &x.pattern, &x.from, &x.to, &x.note, &x.name); err != nil {
				_ = rows.Close()
				return err
			}
			list = append(list, x)
		}
		_ = rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		newTo := in.EffectiveTo
		overlaps := func(from, to string) bool {
			return (newTo == "" || from <= newTo) && (to == "" || to >= in.EffectiveFrom)
		}
		now := timeutil.NowString()
		for _, x := range list {
			if !overlaps(x.from, x.to) {
				continue
			}
			if x.from >= in.EffectiveFrom {
				return biz.State(CodeAssignOverlap,
					fmt.Sprintf("期間が重なる割り当てがあります（%s〜%s「%s」）。", jpShortDate(x.from), orOpen(x.to), x.name),
					"その割り当ての期間を変えるか消してから、もう一度割り当ててください。")
			}
			// 前から続く割り当て: 前の日で終える。期間を決めた新しい割り当ての後にも続いていたなら、その後に続ける
			prevEnd := addDays(in.EffectiveFrom, -1)
			if _, err := tx.ExecContext(ctx, `
                UPDATE work_pattern_assignment SET effective_to = ?, updated_at = ?, updated_by = ?, version = version + 1
                WHERE id = ?`, prevEnd, now, actor.UserID, x.id); err != nil {
				return err
			}
			out.Changes = append(out.Changes, fmt.Sprintf("前の割り当て（「%s」%s から）を %s で終えました。", x.name, jpShortDate(x.from), jpShortDate(prevEnd)))
			if newTo != "" && (x.to == "" || x.to > newTo) {
				resume := addDays(newTo, 1)
				if _, err := tx.ExecContext(ctx, `
                    INSERT INTO work_pattern_assignment
                        (level, department_id, employment_type, employee_id, pattern_id, effective_from, effective_to, note,
                         created_at, created_by, updated_at, updated_by)
                    VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
					in.Level, idOrNil(in.DepartmentID), typeOrEmpty(in.Level, in.EmploymentType), idOrNil(in.EmployeeID),
					x.pattern, resume, nullIfEmpty(x.to), x.note, now, actor.UserID, now, actor.UserID); err != nil {
					return err
				}
				out.Changes = append(out.Changes, fmt.Sprintf("%s からは、前の割り当て（「%s」）に戻します。", jpShortDate(resume), x.name))
			}
		}
		res, err := tx.ExecContext(ctx, `
            INSERT INTO work_pattern_assignment
                (level, department_id, employment_type, employee_id, pattern_id, effective_from, effective_to, note,
                 created_at, created_by, updated_at, updated_by)
            VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			in.Level, idOrNil(in.DepartmentID), typeOrEmpty(in.Level, in.EmploymentType), idOrNil(in.EmployeeID),
			in.PatternID, in.EffectiveFrom, nullIfEmpty(newTo), strings.TrimSpace(in.Note), now, actor.UserID, now, actor.UserID)
		if err != nil {
			return err
		}
		if out.ID, err = res.LastInsertId(); err != nil {
			return err
		}
		target := targetText(in.Level, deptName, empName, in.EmploymentType)
		out.Message = fmt.Sprintf("%s（%s）に「%s」を %s から%s割り当てました。", AssignLevelLabel(in.Level), target, pname,
			jpShortDate(in.EffectiveFrom), untilText(newTo))
		return audit.Write(ctx, tx, actor.Entry(audit.ActionSettingUpdate, "work_pattern_assignment", out.ID,
			out.Message, map[string]any{"input": in, "changes": out.Changes}))
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func orOpen(to string) string {
	if to == "" {
		return "終わりなし"
	}
	return jpShortDate(to)
}

func untilText(to string) string {
	if to == "" {
		return ""
	}
	return jpShortDate(to) + " まで"
}

func typeOrEmpty(level, typ string) string {
	if level == AssignEmploymentType {
		return typ
	}
	return ""
}

func sameTarget(level string, dept int64, typ string, emp int64) (string, []any) {
	switch level {
	case AssignDepartment:
		return "a.level = 'department' AND a.department_id = ?", []any{dept}
	case AssignEmploymentType:
		return "a.level = 'employment_type' AND a.employment_type = ?", []any{typ}
	case AssignEmployee:
		return "a.level = 'employee' AND a.employee_id = ?", []any{emp}
	}
	return "a.level = 'company'", nil
}

type assignRow struct {
	id, pattern, dept, emp int64
	level, typ, from, to   string
	version                int
}

func loadAssignRow(ctx context.Context, q store.Queryer, id int64) (*assignRow, error) {
	var a assignRow
	err := q.QueryRowContext(ctx, `
        SELECT id, pattern_id, COALESCE(department_id, 0), COALESCE(employee_id, 0), level, employment_type,
               effective_from, COALESCE(effective_to, ''), version
        FROM work_pattern_assignment WHERE id = ?`, id).
		Scan(&a.id, &a.pattern, &a.dept, &a.emp, &a.level, &a.typ, &a.from, &a.to, &a.version)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, store.ErrNotFound
	}
	return &a, err
}

// EndAssignment は割り当ての終わりの日を変える（空なら終わりなし）。会社の標準は終えられない。
func (s *Service) EndAssignment(ctx context.Context, vis rbac.Visibility, id int64, to string, version int, actor biz.Actor) error {
	to = strings.TrimSpace(to)
	return s.db.Tx(ctx, func(tx *sql.Tx) error {
		a, err := loadAssignRow(ctx, tx, id)
		if err != nil {
			return err
		}
		if err := assignScope(ctx, tx, vis, a.level, a.dept, a.emp); err != nil {
			return err
		}
		if a.version != version {
			return store.ErrConflict
		}
		if a.level == AssignCompany {
			return biz.State(CodeAssignLocked, "会社の標準は終えられません。",
				"会社の標準を替えるときは、別の型を、いつからか選んで割り当ててください。")
		}
		if to != "" {
			if _, ok := parseDate(to); !ok || to < a.from {
				return biz.InvalidField("effective_to", "いつまで使うかは、使いはじめの日と同じか後の日にしてください。")
			}
		}
		where, args := sameTarget(a.level, a.dept, a.typ, a.emp)
		var n int
		q := `SELECT COUNT(*) FROM work_pattern_assignment a WHERE ` + where + ` AND a.id <> ? AND a.effective_from > ?`
		args = append(args, a.id, a.from)
		if to != "" {
			q += ` AND a.effective_from <= ?`
			args = append(args, to)
		}
		if err := tx.QueryRowContext(ctx, q, args...).Scan(&n); err != nil {
			return err
		}
		if n > 0 {
			return biz.State(CodeAssignOverlap, "その期間には、同じ相手のあとの割り当てがあります。",
				"あとの割り当てを消すか、終わりの日をその前の日にしてください。")
		}
		if _, err := tx.ExecContext(ctx, `
            UPDATE work_pattern_assignment SET effective_to = ?, updated_at = ?, updated_by = ?, version = version + 1 WHERE id = ?`,
			nullIfEmpty(to), timeutil.NowString(), actor.UserID, a.id); err != nil {
			return err
		}
		return audit.Write(ctx, tx, actor.Entry(audit.ActionSettingUpdate, "work_pattern_assignment", a.id,
			fmt.Sprintf("%sの割り当ての終わりの日を %s にしました", AssignLevelLabel(a.level), orOpen(to)),
			map[string]any{"before": a.to, "after": to}))
	})
}

// DeleteAssignment は割り当てを消す。会社の標準は、最初のものは消せず、あとのものを消すと前のものを続ける。
func (s *Service) DeleteAssignment(ctx context.Context, vis rbac.Visibility, id int64, actor biz.Actor) error {
	return s.db.Tx(ctx, func(tx *sql.Tx) error {
		a, err := loadAssignRow(ctx, tx, id)
		if err != nil {
			return err
		}
		if err := assignScope(ctx, tx, vis, a.level, a.dept, a.emp); err != nil {
			return err
		}
		note := ""
		if a.level == AssignCompany {
			var prevID int64
			err := tx.QueryRowContext(ctx, `
                SELECT id FROM work_pattern_assignment WHERE level = 'company' AND effective_from < ?
                ORDER BY effective_from DESC, id DESC LIMIT 1`, a.from).Scan(&prevID)
			if errors.Is(err, sql.ErrNoRows) {
				return biz.State(CodeAssignLocked, "最初の会社の標準は消せません。",
					"会社の標準を替えるときは、別の型を、いつからか選んで割り当ててください。")
			}
			if err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `
                UPDATE work_pattern_assignment SET effective_to = ?, updated_at = ?, updated_by = ?, version = version + 1 WHERE id = ?`,
				nullIfEmpty(a.to), timeutil.NowString(), actor.UserID, prevID); err != nil {
				return err
			}
			note = "（前の会社の標準を続けます）"
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM work_pattern_assignment WHERE id = ?`, a.id); err != nil {
			return err
		}
		return audit.Write(ctx, tx, actor.Entry(audit.ActionSettingUpdate, "work_pattern_assignment", a.id,
			fmt.Sprintf("%sの割り当て（%s〜%s）を消しました%s", AssignLevelLabel(a.level), jpShortDate(a.from), orOpen(a.to), note),
			map[string]any{"assignment": map[string]any{"level": a.level, "department_id": a.dept, "employment_type": a.typ,
				"employee_id": a.emp, "pattern_id": a.pattern, "from": a.from, "to": a.to}}))
	})
}

// ---------------------------------------------------------------------------
// どの型が使われたか（本人・管理者の確認）
// ---------------------------------------------------------------------------

// PatternResolveView は、社員のある日に使う型と、探した道のり。
type PatternResolveView struct {
	Employee EmployeeRef     `json:"employee"`
	Date     string          `json:"date"`
	DateText string          `json:"date_text"`
	Plan     DayPlan         `json:"plan"`
	Schedule string          `json:"schedule"`
	Source   string          `json:"source"`
	Chain    []ChainStep     `json:"chain"`
	Shift    *Shift          `json:"shift"`
	Version  *PatternVersion `json:"version"`
}

// PatternFor は、社員のその日に使う型（シフト・会社カレンダーを含む）と、どの段から来たかを返す。
// 見てよいかは呼び出し側（HTTP）で確かめる。
func (s *Service) PatternFor(ctx context.Context, employeeID int64, date string) (*PatternResolveView, error) {
	if date == "" {
		date = s.today()
	}
	if _, ok := parseDate(date); !ok {
		return nil, biz.InvalidField("date", "日付が正しくありません。")
	}
	q := s.db.Read()
	emp, err := loadEmployee(ctx, q, employeeID)
	if err != nil {
		return nil, err
	}
	e, err := newEnv(ctx, q, nil)
	if err != nil {
		return nil, err
	}
	plan, err := e.planFor(employeeID, date)
	if err != nil {
		return nil, err
	}
	chain, err := e.chainFor(employeeID, date)
	if err != nil {
		return nil, err
	}
	b, _ := e.patterns()
	v := &PatternResolveView{Employee: *emp, Date: date, DateText: jpDate(date), Plan: plan, Schedule: plan.ScheduleText(),
		Source: plan.SourceText(), Chain: chain, Shift: e.shifts[employeeID][date]}
	if pv := b.byID[plan.VersionID]; pv != nil {
		cp := *pv
		v.Version = &cp
	} else if plan.Level == assignSetting {
		cp := *b.fallback
		v.Version = &cp
	}
	return v, nil
}

// ---------------------------------------------------------------------------
// シフト
// ---------------------------------------------------------------------------

// ShiftDay はシフトの画面の 1 日。
type ShiftDay struct {
	Date      string `json:"date"`
	DateText  string `json:"date_text"`
	Weekday   int    `json:"weekday"`
	Base      string `json:"base"`
	BaseType  string `json:"base_type"`
	Shift     *Shift `json:"shift"`
	Plan      string `json:"plan"`
	PlanType  string `json:"plan_type"`
	HasRecord bool   `json:"has_record"`
}

// PatternOption はシフトのひな形に選べる型（その月の終わりの日の版の時刻）。
type PatternOption struct {
	ID           int64       `json:"id"`
	Name         string      `json:"name"`
	Summary      string      `json:"summary"`
	WorkStart    string      `json:"work_start"`
	WorkEnd      string      `json:"work_end"`
	Breaks       []BreakSlot `json:"breaks"`
	BreakMinutes int         `json:"break_minutes"`
}

// ShiftMonthView はシフトの画面（1 人・1 か月）。
type ShiftMonthView struct {
	Employee EmployeeRef     `json:"employee"`
	Period   Period          `json:"period"`
	Title    string          `json:"title"`
	Prev     string          `json:"prev"`
	Next     string          `json:"next"`
	Closed   bool            `json:"closed"`
	Days     []ShiftDay      `json:"days"`
	Patterns []PatternOption `json:"patterns"`
}

// ShiftsMonth は社員の 1 か月のシフトと、型のとおりならの所定を返す。
func (s *Service) ShiftsMonth(ctx context.Context, vis rbac.Visibility, employeeID int64, label string) (*ShiftMonthView, error) {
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
	if label == "" {
		label = e.period(s.today()).Label
	}
	p, err := PeriodByLabel(label, e.settings.ClosingDay)
	if err != nil {
		return nil, err
	}
	closed, err := e.isClosed(emp.ID, p.Label)
	if err != nil {
		return nil, err
	}
	if err := e.ensureCalendar(p.From, p.To); err != nil {
		return nil, err
	}
	if err := e.ensureShifts(emp.ID, p.From, p.To); err != nil {
		return nil, err
	}
	rows, err := loadDays(ctx, q, emp.ID, p.From, p.To)
	if err != nil {
		return nil, err
	}
	has := map[string]bool{}
	for _, r := range rows {
		has[r.WorkDate] = true
	}
	v := &ShiftMonthView{Employee: *emp, Period: p, Title: PeriodTitle(p), Prev: shiftLabel(p.Label, -1), Next: shiftLabel(p.Label, 1),
		Closed: closed, Days: []ShiftDay{}, Patterns: []PatternOption{}}
	for d := p.From; d <= p.To; d = addDays(d, 1) {
		base, err := e.planOpt(emp.ID, d, false)
		if err != nil {
			return nil, err
		}
		plan, err := e.planFor(emp.ID, d)
		if err != nil {
			return nil, err
		}
		v.Days = append(v.Days, ShiftDay{Date: d, DateText: jpDate(d), Weekday: weekdayOf(d), Base: base.ScheduleText(),
			BaseType: base.DayType, Shift: e.shifts[emp.ID][d], Plan: plan.ScheduleText(), PlanType: plan.DayType, HasRecord: has[d]})
	}
	b, err := e.patterns()
	if err != nil {
		return nil, err
	}
	ids := make([]int64, 0, len(b.patterns))
	for id, pr := range b.patterns {
		if pr.Active {
			ids = append(ids, id)
		}
	}
	sort.Slice(ids, func(i, j int) bool { return b.patterns[ids[i]].Name < b.patterns[ids[j]].Name })
	for _, id := range ids {
		if pv := b.versionAt(id, p.To); pv != nil {
			v.Patterns = append(v.Patterns, PatternOption{ID: id, Name: b.patterns[id].Name, Summary: pv.Summary,
				WorkStart: pv.WorkStart, WorkEnd: pv.WorkEnd, Breaks: pv.Breaks, BreakMinutes: pv.BreakMinutes})
		}
	}
	return v, nil
}

// ShiftInput はシフト 1 日の入力。
type ShiftInput struct {
	Date           string      `json:"date"`
	Kind           string      `json:"kind"`
	PatternID      *int64      `json:"pattern_id"`
	WorkStart      string      `json:"work_start"`
	WorkEnd        string      `json:"work_end"`
	Breaks         []BreakSlot `json:"breaks"`
	BreakMinutes   int         `json:"break_minutes"`
	PlannedMinutes *int        `json:"planned_minutes"`
	Location       string      `json:"location"`
	Note           string      `json:"note"`
}

// ShiftSaveInput は 1 人分のシフトの登録・削除。
type ShiftSaveInput struct {
	EmployeeID int64        `json:"employee_id"`
	Set        []ShiftInput `json:"set"`
	Remove     []string     `json:"remove"`
	// ChangeReason は、確定した変形労働時間制の対象期間の日を変えるときの理由（記録に残す）
	ChangeReason string `json:"change_reason"`
}

// SaveShifts は社員のシフトを登録・削除する。締めた月の日は変えられない（DB の trigger でも拒否）。
// 記録のある過去の日の計算は黙って変えない（設定の変更を反映 で確かめてから反映する）。
//
// 確定した変形労働時間制の対象期間の日は、「確定した対象期間を変える」権限（canChange）と理由がなければ変えられない
// （実績に合わせて、あとから基準を変えられないようにするため）。
func (s *Service) SaveShifts(ctx context.Context, vis rbac.Visibility, canChange bool, in ShiftSaveInput, actor biz.Actor) (string, error) {
	if len(in.Set)+len(in.Remove) == 0 {
		return "変更はありませんでした。", nil
	}
	if len(in.Set)+len(in.Remove) > 100 {
		return "", biz.InvalidField("set", "一度に変えられるのは 100 日までです。")
	}
	errs := map[string]string{}
	for i := range in.Set {
		sh := &in.Set[i]
		key := fmt.Sprintf("set[%d]", i)
		if _, ok := parseDate(sh.Date); !ok {
			errs[key] = "日付が正しくありません。"
			continue
		}
		switch sh.Kind {
		case ShiftWork, ShiftOff, ShiftLegalOff:
		default:
			errs[key] = "出勤・休み（所定の休日）・休み（法定休日）から選んでください。"
		}
		if sh.PlannedMinutes != nil && (*sh.PlannedMinutes < 0 || *sh.PlannedMinutes > 1440) {
			errs[key] = "所定労働時間（分）は 0〜1440 分で入力してください。"
		}
		if len([]rune(sh.Location)) > 100 || len([]rune(sh.Note)) > 200 {
			errs[key] = "勤務場所は 100 文字、メモは 200 文字以内にしてください。"
		}
	}
	for i, d := range in.Remove {
		if _, ok := parseDate(d); !ok {
			errs[fmt.Sprintf("remove[%d]", i)] = "日付が正しくありません。"
		}
	}
	if len(errs) > 0 {
		return "", biz.Invalid(errs)
	}
	var empName string
	err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		emp, err := loadEmployee(ctx, tx, in.EmployeeID)
		if err != nil {
			return err
		}
		if !vis.AllowsEmployee(emp.ID, emp.DepartmentID) {
			return rbac.ErrForbidden
		}
		empName = emp.Name
		e, err := newEnv(ctx, tx, tx)
		if err != nil {
			return err
		}
		b, err := e.patterns()
		if err != nil {
			return err
		}
		now := timeutil.NowString()
		reason := strings.TrimSpace(in.ChangeReason)
		if len([]rune(reason)) > 500 {
			return biz.InvalidField("change_reason", "理由は 500 文字以内にしてください。")
		}
		fixedPeriods := map[int64]*SystemPeriod{}
		guard := func(date string) error {
			sp, err := e.fixedPeriodFor(emp.ID, date)
			if err != nil || sp == nil {
				return err
			}
			if !canChange {
				return biz.State(CodePeriodFixed, fmt.Sprintf(
					"%s は、確定した対象期間（%s）の日です。確定した勤務日・勤務時間を変えるには「確定した対象期間を変える」権限が必要です。",
					jpDate(date), periodRangeText(sp.StartDate, sp.EndDate)),
					"管理者に依頼してください（変形労働時間制では、実績に合わせてあとから基準を変えられないようにしています）。")
			}
			if reason == "" {
				return biz.InvalidField("change_reason", fmt.Sprintf(
					"%s は、確定した対象期間（%s）の日です。変える理由を入れてください（記録に残します）。",
					jpDate(date), periodRangeText(sp.StartDate, sp.EndDate)))
			}
			fixedPeriods[sp.ID] = sp
			return nil
		}
		for i, sh := range in.Set {
			key := fmt.Sprintf("set[%d]", i)
			p := e.period(sh.Date)
			if closed, err := e.isClosed(emp.ID, p.Label); err != nil {
				return err
			} else if closed {
				return monthClosedError()
			}
			if err := guard(sh.Date); err != nil {
				return err
			}
			start, end, breaks, flat := "", "", []BreakSlot{}, 0
			if sh.Kind == ShiftWork {
				start, end, breaks, flat = normalizeClock(sh.WorkStart), normalizeClock(sh.WorkEnd), sh.Breaks, sh.BreakMinutes
				if start == "" && end == "" && sh.PatternID != nil {
					pv := b.versionAt(*sh.PatternID, sh.Date)
					if pv == nil {
						return biz.InvalidField(key, "ひな形の勤務の型が見つかりません。")
					}
					start, end, breaks, flat = pv.WorkStart, pv.WorkEnd, pv.Breaks, pv.BreakMinutes
				}
				ss, ok1 := legal.ParseClock(start)
				se, ok2 := legal.ParseClock(end)
				if !ok1 || !ok2 || ss == se {
					return biz.InvalidField(key, "出勤の日は、始業と終業の時刻を「9:00」の形で入力してください（日をまたぐときは翌日の時刻）。")
				}
				if flat < 0 || flat > 240 {
					return biz.InvalidField(key, "休憩（分）は 0〜240 分で入力してください。")
				}
				start, end = fmt.Sprintf("%02d:%02d", ss/60, ss%60), fmt.Sprintf("%02d:%02d", se/60, se%60)
				if se <= ss {
					se += 1440
				}
				norm, msg := normalizeSlots(ss, se, breaks)
				if msg != "" {
					return biz.InvalidField(key, msg)
				}
				breaks = norm
				if len(breaks) > 0 {
					flat = 0
				}
				if derivedScheduled(ss, se, slotsFrom(breaks, ss), flat) <= 0 {
					return biz.InvalidField(key, "休憩が、始業から終業までの時間より長くなっています。")
				}
			}
			if _, err := tx.ExecContext(ctx, `
                INSERT INTO work_shift
                    (employee_id, work_date, period, kind, pattern_id, work_start, work_end, breaks, break_minutes,
                     planned_minutes, location, note, created_at, created_by, updated_at, updated_by)
                VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
                ON CONFLICT(employee_id, work_date) DO UPDATE SET
                    period = excluded.period, kind = excluded.kind, pattern_id = excluded.pattern_id,
                    work_start = excluded.work_start, work_end = excluded.work_end, breaks = excluded.breaks,
                    break_minutes = excluded.break_minutes, planned_minutes = excluded.planned_minutes,
                    location = excluded.location, note = excluded.note, updated_at = excluded.updated_at,
                    updated_by = excluded.updated_by, version = work_shift.version + 1`,
				emp.ID, sh.Date, p.Label, sh.Kind, sh.PatternID, start, end, marshalJSON(breaks), flat,
				intOrNil(sh.PlannedMinutes), strings.TrimSpace(sh.Location), strings.TrimSpace(sh.Note),
				now, actor.UserID, now, actor.UserID); err != nil {
				return translateDBError(err)
			}
		}
		for _, d := range in.Remove {
			if err := guard(d); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `DELETE FROM work_shift WHERE employee_id = ? AND work_date = ?`, emp.ID, d); err != nil {
				return translateDBError(err)
			}
		}
		for id, sp := range fixedPeriods {
			if err := insertPeriodEvent(ctx, tx, id, "change", sp.Version, reason, sp.StartDate <= s.today(), "",
				marshalJSON(map[string]any{"employee_id": emp.ID, "set": len(in.Set), "remove": len(in.Remove)}),
				actor.UserID, now); err != nil {
				return err
			}
		}
		note := ""
		if len(fixedPeriods) > 0 {
			note = fmt.Sprintf("（確定した対象期間の日を変えました。理由: %s）", reason)
		}
		return audit.Write(ctx, tx, actor.Entry(audit.ActionSettingUpdate, "work_shift", emp.ID,
			fmt.Sprintf("%s さんのシフトを変えました（登録 %d 日・削除 %d 日）%s", emp.Name, len(in.Set), len(in.Remove), note),
			map[string]any{"employee_id": emp.ID, "set": in.Set, "remove": in.Remove, "change_reason": reason}))
	})
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%s さんのシフトを保存しました（登録 %d 日・削除 %d 日）。記録のある過去の日は「設定の変更を反映」で確かめてから反映します。",
		empName, len(in.Set), len(in.Remove)), nil
}
