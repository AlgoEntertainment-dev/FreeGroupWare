package attendance

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"gyomu/app/internal/audit"
	"gyomu/app/internal/biz"
	"gyomu/app/internal/legal"
	"gyomu/app/internal/store"
	"gyomu/app/internal/timeutil"
)

// Settings は勤怠の会社の設定。法令上の基準（legal）とは別に持つ。
//
// 36 協定の項目は「会社が協定で定めた時間」。未入力（nil）の項目は警告に使わず、
// 「未設定のため確認できません」と表示する。
type Settings struct {
	WorkStart           string `json:"work_start"`
	WorkEnd             string `json:"work_end"`
	BreakMinutes        int    `json:"break_minutes"`
	ScheduledMinutes    int    `json:"scheduled_minutes"`
	WeekStart           int    `json:"week_start"`
	WeeklyHolidays      []int  `json:"weekly_holidays"`
	LegalHolidayWeekday int    `json:"legal_holiday_weekday"`
	ClosingDay          int    `json:"closing_day"`
	Special44h          bool   `json:"special_44h"`
	IrregularSystem     string `json:"irregular_system"`
	AutoBreak           bool   `json:"auto_break"`

	AgreementEnabled      *bool `json:"agreement_enabled"`
	AgreementStartMonth   int   `json:"agreement_start_month"`
	AgreementMonthMinutes *int  `json:"agreement_month_minutes"`
	AgreementYearMinutes  *int  `json:"agreement_year_minutes"`
	SpecialClause         bool  `json:"special_clause"`
	SpecialMonthMinutes   *int  `json:"special_month_minutes"`
	SpecialYearMinutes    *int  `json:"special_year_minutes"`
	SpecialMonths         *int  `json:"special_months"`
	WarnPercent           int   `json:"warn_percent"`

	// GPS は GPS 打刻の設定（既定は無効）
	GPS GPSSettings `json:"gps"`

	Version   int    `json:"version"`
	UpdatedAt string `json:"updated_at"`
}

func nullIntPtr(v sql.NullInt64) *int {
	if !v.Valid {
		return nil
	}
	n := int(v.Int64)
	return &n
}

func parseWeekdays(s string) []int {
	out := []int{}
	for _, p := range strings.Split(s, ",") {
		if n, err := strconv.Atoi(strings.TrimSpace(p)); err == nil && n >= 0 && n <= 6 {
			out = append(out, n)
		}
	}
	sort.Ints(out)
	return out
}

func formatWeekdays(a []int) string {
	parts := make([]string, len(a))
	for i, n := range a {
		parts[i] = strconv.Itoa(n)
	}
	return strings.Join(parts, ",")
}

func loadSettings(ctx context.Context, q store.Queryer) (Settings, error) {
	var (
		s                                Settings
		holidays                         string
		special44, autoBreak, specialCl  int
		agreement                        sql.NullInt64
		agMonth, agYear, spMonth, spYear sql.NullInt64
		spMonths                         sql.NullInt64
		gpsEnabled, gpsRequired          int
	)
	err := q.QueryRowContext(ctx, `
        SELECT work_start, work_end, break_minutes, scheduled_minutes, week_start, weekly_holidays,
               legal_holiday_weekday, closing_day, special_44h, irregular_system, auto_break,
               agreement_enabled, agreement_start_month, agreement_month_minutes, agreement_year_minutes,
               special_clause, special_month_minutes, special_year_minutes, special_months, warn_percent,
               gps_enabled, gps_required, gps_retention_days, gps_purpose,
               version, updated_at
        FROM attendance_setting WHERE id = 1`).
		Scan(&s.WorkStart, &s.WorkEnd, &s.BreakMinutes, &s.ScheduledMinutes, &s.WeekStart, &holidays,
			&s.LegalHolidayWeekday, &s.ClosingDay, &special44, &s.IrregularSystem, &autoBreak,
			&agreement, &s.AgreementStartMonth, &agMonth, &agYear,
			&specialCl, &spMonth, &spYear, &spMonths, &s.WarnPercent,
			&gpsEnabled, &gpsRequired, &s.GPS.RetentionDays, &s.GPS.Purpose,
			&s.Version, &s.UpdatedAt)
	if err != nil {
		return s, fmt.Errorf("勤怠の設定を読み込めません: %w", err)
	}
	s.WeeklyHolidays = parseWeekdays(holidays)
	s.Special44h = special44 == 1
	s.AutoBreak = autoBreak == 1
	s.SpecialClause = specialCl == 1
	s.GPS.Enabled, s.GPS.Required = gpsEnabled == 1, gpsRequired == 1
	if agreement.Valid {
		v := agreement.Int64 == 1
		s.AgreementEnabled = &v
	}
	s.AgreementMonthMinutes = nullIntPtr(agMonth)
	s.AgreementYearMinutes = nullIntPtr(agYear)
	s.SpecialMonthMinutes = nullIntPtr(spMonth)
	s.SpecialYearMinutes = nullIntPtr(spYear)
	s.SpecialMonths = nullIntPtr(spMonths)
	return s, nil
}

// Settings は会社の設定を返す。
func (s *Service) Settings(ctx context.Context) (Settings, error) {
	return loadSettings(ctx, s.db.Read())
}

// SettingsView は設定画面に出す内容（会社の設定・法令上の基準・注意）。
type SettingsView struct {
	Settings        Settings       `json:"settings"`
	Legal           *legal.RuleSet `json:"legal"`
	LegalCaps       LegalCaps      `json:"legal_caps"`
	Cautions        []string       `json:"cautions"`
	HasClosedMonths bool           `json:"has_closed_months"`
	Disclaimer      string         `json:"disclaimer"`
	IrregularLabel  string         `json:"irregular_label"`
	// Calculation は、保存されている労働時間制で時間外などを計算しているか（未対応の制度なら画面で選び直しを促す）
	Calculation CalcStatus `json:"calculation"`
	// WorkSystems は労働時間制の選択肢（選べるのは対応しているものだけ）
	WorkSystems []WorkSystem `json:"work_systems"`
	// CompanyStandard は今日の「会社の標準」の勤務の型。始業・終業・休憩・休日は勤務の型の画面で変える
	CompanyStandard *PlanSegment `json:"company_standard"`
	// Migration は、前の版の勤怠の設定から自動で作った「会社の標準」の型の、移行の前と後
	Migration *SettingsMigration `json:"migration"`
	// Rounding は、会社で使っている打刻の丸めの一覧と履歴（適用期間・理由・だれが）
	Rounding *RoundingOverview `json:"rounding"`
}

// MigrationRow は移行の前（勤怠の設定）と後（勤務の型）の 1 項目。
type MigrationRow struct {
	Label  string `json:"label"`
	Before string `json:"before"`
	After  string `json:"after"`
	Same   bool   `json:"same"`
}

// SettingsMigration は、勤怠の設定（始業・終業・休憩・休日）から自動で作った「会社の標準」の勤務の型の、前と後。
//
// 前の版から更新した会社が「自動の移行で何ができたのか」を確かめるためのもの。
type SettingsMigration struct {
	// Done は移行で作った「会社の標準」の型があるか
	Done          bool   `json:"done"`
	PatternID     int64  `json:"pattern_id"`
	PatternName   string `json:"pattern_name"`
	VersionID     int64  `json:"version_id"`
	EffectiveFrom string `json:"effective_from"`
	CreatedAt     string `json:"created_at"`
	// Rows は項目ごとの 前（勤怠の設定）→ 後（勤務の型）
	Rows []MigrationRow `json:"rows"`
	// Summary は移行で作った最初の版の要約
	Summary string `json:"summary"`
	// Current は今日の「会社の標準」（移行のあとに版を足していれば、移行のときと違う）
	Current *PlanSegment `json:"current"`
	// Changed は、移行のあとに版を足したか
	Changed bool `json:"changed"`
	// Versions は「会社の標準」の版の履歴（いつから・中身・だれが。追記だけ）
	Versions []PatternVersion `json:"versions"`
	// ClosedMonths は締め済みの月の数（当時の設定のままで、この移行では変わっていない）
	ClosedMonths int `json:"closed_months"`
	// Where・WhereLabel は、いま始業・終業・休憩・休日を変える画面
	Where      string `json:"where"`
	WhereLabel string `json:"where_label"`
	Note       string `json:"note"`
	ClosedNote string `json:"closed_note"`
}

// RoundingRule は、丸めを使っている勤務の型の版 1 件（適用期間・理由・だれが）。
type RoundingRule struct {
	PatternID     int64  `json:"pattern_id"`
	PatternName   string `json:"pattern_name"`
	VersionID     int64  `json:"version_id"`
	EffectiveFrom string `json:"effective_from"`
	// EffectiveTo は次の版の前の日（次の版が無ければ空＝いまも使っている）
	EffectiveTo string `json:"effective_to"`
	Current     bool   `json:"current"`
	// PayrollText・DisplayText は「出勤 15分 切り上げ・退勤 15分 切り捨て」の形
	PayrollText string `json:"payroll_text"`
	DisplayText string `json:"display_text"`
	OneSided    bool   `json:"one_sided"`
	Reason      string `json:"reason"`
	CreatedAt   string `json:"created_at"`
	CreatedBy   string `json:"created_by"`
}

// RoundingOverview は、会社で使っている打刻の丸めの一覧と履歴。
type RoundingOverview struct {
	// Any は、いま丸めを使っている型があるか
	Any   bool           `json:"any"`
	Rules []RoundingRule `json:"rules"`
	// Caution・DisplayNote・NotAdded は画面に必ず出す説明
	Caution     string `json:"caution"`
	OneSided    string `json:"one_sided_caution"`
	DisplayNote string `json:"display_note"`
	NotAdded    string `json:"not_added"`
	Where       string `json:"where"`
	WhereLabel  string `json:"where_label"`
}

var roundDirLabels = map[string]string{RoundUp: "切り上げ", RoundDown: "切り捨て"}

// roundPairText は丸めの組を「出勤 15分 切り上げ・退勤 15分 切り捨て」の形にする。
func roundPairText(p RoundPair) string {
	var parts []string
	if p.In.active() {
		parts = append(parts, fmt.Sprintf("出勤 %d分 %s", p.In.Unit, roundDirLabels[p.In.Dir]))
	}
	if p.Out.active() {
		parts = append(parts, fmt.Sprintf("退勤 %d分 %s", p.Out.Unit, roundDirLabels[p.Out.Dir]))
	}
	if len(parts) == 0 {
		return "丸めない"
	}
	return strings.Join(parts, "・")
}

// roundingOverview は、丸めを使っている版を、型ごとに適用期間つきで並べる（版は追記だけのため、そのまま履歴になる）。
func roundingOverview(b *patternBook, today string) *RoundingOverview {
	v := &RoundingOverview{Rules: []RoundingRule{}, Caution: RoundingCaution, OneSided: RoundingOneSidedCaution,
		DisplayNote: RoundingDisplayNote, NotAdded: RoundingNotAdded, Where: WorkPatternsPath, WhereLabel: "勤務の型"}
	ids := make([]int64, 0, len(b.versions))
	for id := range b.versions {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	for _, id := range ids {
		vs := sortedVersions(b.versions[id])
		for i := range vs {
			ver := vs[i]
			if ver.Rounding.none() {
				continue
			}
			r := RoundingRule{PatternID: id, PatternName: b.patternName(id), VersionID: ver.ID,
				EffectiveFrom: ver.EffectiveFrom, PayrollText: roundPairText(ver.Rounding.Payroll()),
				DisplayText: roundPairText(ver.Rounding.Display), OneSided: ver.Rounding.OneSided(),
				Reason: ver.RoundingReason, CreatedAt: ver.CreatedAt, CreatedBy: ver.CreatedBy}
			if i+1 < len(vs) {
				r.EffectiveTo = addDays(vs[i+1].EffectiveFrom, -1)
			}
			r.Current = ver.EffectiveFrom <= today && (r.EffectiveTo == "" || r.EffectiveTo >= today)
			if r.Current {
				v.Any = true
			}
			v.Rules = append(v.Rules, r)
		}
	}
	return v
}

// weekdayListText は曜日の並びを「日・土」の形にする。
func weekdayListText(days []int) string {
	if len(days) == 0 {
		return "なし"
	}
	parts := make([]string, 0, len(days))
	for _, d := range days {
		if d >= 0 && d <= 6 {
			parts = append(parts, weekdayJP[d])
		}
	}
	return strings.Join(parts, "・")
}

func legalHolidayText(wd int) string {
	if wd < 0 || wd > 6 {
		return "曜日では決めない（会社カレンダーの「法定休日」だけ）"
	}
	return weekdayJP[wd] + "曜日"
}

func breakText(v *PatternVersion) string {
	if len(v.Breaks) > 0 {
		parts := make([]string, len(v.Breaks))
		for i, b := range v.Breaks {
			parts[i] = b.Start + "〜" + b.End
		}
		return strings.Join(parts, "・")
	}
	if v.BreakMinutes > 0 {
		return fmt.Sprintf("%d分（時間帯は決めない）", v.BreakMinutes)
	}
	return "なし"
}

// settingsMigration は、勤怠の設定から自動で作った「会社の標準」の型の、移行の前と後を組み立てる。
func settingsMigration(st Settings, b *patternBook, today string, closedMonths int) *SettingsMigration {
	m := &SettingsMigration{Rows: []MigrationRow{}, Versions: []PatternVersion{}, ClosedMonths: closedMonths,
		Where: WorkPatternsPath, WhereLabel: "勤務の型", Current: b.companyStandard(today),
		Note: "前の版まで、始業・終業・休憩・休日は「勤怠の設定」で会社に 1 つだけ持っていました。" +
			"更新のときに、その内容をそのまま「会社の標準」という勤務の型に写しています（計算は変わりません）。" +
			"いまは、社員・雇用区分・部署ごとに別の型を当てられます（パート・時短・夜勤など）。",
		ClosedNote: "締め済みの月は、締めたときの設定のまま残ります（この移行でも、あとの型の変更でも計算し直しません）。",
	}
	v := b.companyFirst
	if v == nil {
		return m
	}
	m.Done, m.PatternID, m.PatternName = true, v.PatternID, b.patternName(v.PatternID)
	m.VersionID, m.EffectiveFrom, m.CreatedAt, m.Summary = v.ID, v.EffectiveFrom, v.CreatedAt, v.Summary
	holiday := map[int]bool{}
	for _, d := range st.WeeklyHolidays {
		holiday[d] = true
	}
	var stWork []int
	for d := 0; d <= 6; d++ {
		if !holiday[d] {
			stWork = append(stWork, d)
		}
	}
	var afterHoliday []int
	work := map[int]bool{}
	for _, d := range v.WorkWeekdays {
		work[d] = true
	}
	for d := 0; d <= 6; d++ {
		if !work[d] {
			afterHoliday = append(afterHoliday, d)
		}
	}
	autoText := func(on bool) string {
		if on {
			return "差し引く"
		}
		return "差し引かない"
	}
	add := func(label, before, after string) {
		m.Rows = append(m.Rows, MigrationRow{Label: label, Before: before, After: after, Same: before == after})
	}
	add("始業", st.WorkStart, v.WorkStart)
	add("終業", st.WorkEnd, v.WorkEnd)
	add("休憩", fmt.Sprintf("%d分（時間帯は決めない）", st.BreakMinutes), breakText(v))
	add("所定労働時間", legal.FormatMinutes(st.ScheduledMinutes), legal.FormatMinutes(v.ScheduledMinutes))
	add("出勤の曜日", weekdayListText(stWork), weekdayListText(v.WorkWeekdays))
	add("休日の曜日", weekdayListText(st.WeeklyHolidays), weekdayListText(afterHoliday))
	add("法定休日", legalHolidayText(st.LegalHolidayWeekday), legalHolidayText(v.LegalHolidayWeekday))
	add("休憩の打刻が無い日", autoText(st.AutoBreak), autoText(v.AutoBreak))
	if vs := sortedVersions(b.versions[v.PatternID]); len(vs) > 0 {
		m.Versions = vs
		m.Changed = len(vs) > 1
	}
	return m
}

// LegalCaps は設定の入力欄に添える法令上の上限（分）。
type LegalCaps struct {
	AgreementMonth int `json:"agreement_month"`
	AgreementYear  int `json:"agreement_year"`
	SpecialMonth   int `json:"special_month"`
	SpecialYear    int `json:"special_year"`
	SpecialMonths  int `json:"special_months"`
	SpecialAverage int `json:"special_average"`
}

func capsFor(l *legal.Labor, irregular string) LegalCaps {
	c := LegalCaps{
		AgreementMonth: l.OvertimeMonth, AgreementYear: l.OvertimeYear,
		SpecialMonth: l.SpecialMonth, SpecialYear: l.SpecialYear,
		SpecialMonths: l.SpecialMonths, SpecialAverage: l.SpecialAverage,
	}
	if irregular == "1year" {
		c.AgreementMonth, c.AgreementYear = l.OvertimeMonthIrregular, l.OvertimeYearIrregular
	}
	return c
}

// SettingsView は設定画面の内容を返す。
func (s *Service) SettingsView(ctx context.Context) (*SettingsView, error) {
	q := s.db.Read()
	st, err := loadSettings(ctx, q)
	if err != nil {
		return nil, err
	}
	l, _, err := legal.LoadLabor(ctx, q, s.today())
	if err != nil {
		return nil, err
	}
	v := &SettingsView{Settings: st, Legal: l.Set, LegalCaps: capsFor(l, st.IrregularSystem),
		Disclaimer: Disclaimer, IrregularLabel: WorkSystemLabel(st.IrregularSystem), Cautions: settingCautions(st),
		Calculation: calcStatus(st), WorkSystems: WorkSystems()}
	var n int
	if err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM attendance_month WHERE status = 'closed'`).Scan(&n); err != nil {
		return nil, err
	}
	v.HasClosedMonths = n > 0
	b, err := loadPatternBook(ctx, q, st)
	if err != nil {
		return nil, err
	}
	today := s.today()
	v.CompanyStandard = b.companyStandard(today)
	v.Migration = settingsMigration(st, b, today, n)
	v.Rounding = roundingOverview(b, today)
	return v, nil
}

// CodeMovedToPatterns は、勤怠の設定から「勤務の型」へ移した項目を、古い画面・古い API で変えようとしたこと。
// 機械で分かる印として、HTTP の応答の code に入れる。
const CodeMovedToPatterns = "moved_to_work_patterns"

// WorkPatternsPath は、移した項目（始業・終業・休憩・休日）を変える画面。
const WorkPatternsPath = "/attendance/patterns"

// MovedError は、移した項目を変えようとしたこと。項目ごとの説明（422）に、機械で分かる印と行き先を添える。
//
// biz.ValidationError を包んでいるため、これまでどおり 422 と項目ごとの説明になる
// （errors.As で *biz.ValidationError として取り出せる）。
type MovedError struct {
	*biz.ValidationError
	// Code は機械で分かる印（moved_to_work_patterns）
	Code string
	// Remedy は対処、Where は行き先の画面、WhereLabel はその名前
	Remedy     string
	Where      string
	WhereLabel string
}

// Unwrap は、包んでいる入力の誤りを返す（errors.As で取り出せるようにする）。
func (e *MovedError) Unwrap() error { return e.ValidationError }

// movedError は、移した項目の誤りを MovedError にする。
func movedError(fields map[string]string) error {
	v, _ := biz.Invalid(fields).(*biz.ValidationError)
	return &MovedError{
		ValidationError: v,
		Code:            CodeMovedToPatterns,
		Remedy: "始業・終業・休憩・休日は「勤務の型」の画面の「会社の標準」で、いつから使うかを選んで変えます。" +
			"こうすると、過去の勤怠を黙って変えずに、いつから変わったのかが残ります。",
		Where: WorkPatternsPath, WhereLabel: "勤務の型",
	}
}

// workFieldErrors は、勤怠の設定の保存で始業・終業・休憩・休日を変えようとしたときの説明を返す。
// これらは「会社の標準」の勤務の型で、適用する日を選んで変える（設定を変えても過去の計算を黙って変えないため）。
func workFieldErrors(before, in Settings) map[string]string {
	const msg = "始業・終業・休憩・休日は「勤務の型」の画面の「会社の標準」で、いつから使うかを選んで変えます（この画面では変えられません）。"
	errs := map[string]string{}
	if before.WorkStart != in.WorkStart {
		errs["work_start"] = msg
	}
	if before.WorkEnd != in.WorkEnd {
		errs["work_end"] = msg
	}
	if before.BreakMinutes != in.BreakMinutes {
		errs["break_minutes"] = msg
	}
	if formatWeekdays(before.WeeklyHolidays) != formatWeekdays(in.WeeklyHolidays) {
		errs["weekly_holidays"] = msg
	}
	if before.LegalHolidayWeekday != in.LegalHolidayWeekday {
		errs["legal_holiday_weekday"] = msg
	}
	if before.AutoBreak != in.AutoBreak {
		errs["auto_break"] = msg
	}
	return errs
}

// settingCautions は設定について確認してほしいこと。未対応の労働時間制は Calculation で別に強く示す。
func settingCautions(st Settings) []string {
	var out []string
	if st.LegalHolidayWeekday < 0 {
		out = append(out, "法定休日を曜日で決めていません。会社カレンダーで「法定休日」とした日だけを休日労働として数えます。")
	}
	if st.AgreementEnabled == nil {
		out = append(out, "36協定の内容が未設定です。時間外労働の上限に近づいたときのお知らせは出ません（「未設定のため確認できません」と表示します）。")
	}
	if st.Special44h {
		out = append(out, "週44時間の特例は、商業・映画演劇業（映画の製作を除く）・保健衛生業・接客娯楽業で、常時10人未満の労働者を使用する事業場だけが対象です。対象かどうかをご確認ください。")
		out = append(out, "フレックスタイム制・変形労働時間制の勤務の型では、週44時間の特例には対応していません（週40時間の総枠で数えます）。")
	}
	if st.GPS.Enabled {
		out = append(out, "GPS打刻を使う設定です。取得するのは打刻した時点の位置だけで、常に追うことはありません。"+
			"目的を従業員に示し、位置情報を見る人を「打刻の位置情報を見る」権限で絞ってください。"+GPSSpoofNote)
	}
	return out
}

// SaveSettings は会社の設定を保存する。
//
// 保存しても、記録のある日の計算は黙って変えない（週の起算・週 44 時間の特例などを変えたときは、
// 勤務の型の画面の「設定の変更を反映」で、変わる日を確かめてから反映する）。
// 締日を変えたときは、勤怠の記録とシフトの月の区切りだけを付け直す（締め済みの月があれば変えられない）。
// 始業・終業・休憩・休日は「会社の標準」の勤務の型で変える（ここで変えようとすると 422）。
func (s *Service) SaveSettings(ctx context.Context, in Settings, actor biz.Actor) error {
	return s.db.Tx(ctx, func(tx *sql.Tx) error {
		before, err := loadSettings(ctx, tx)
		if err != nil {
			return err
		}
		if in.Version != before.Version {
			return store.ErrConflict
		}
		l, _, err := legal.LoadLabor(ctx, tx, s.today())
		if err != nil {
			return err
		}
		if err := normalizeSettings(&in, l, before.IrregularSystem); err != nil {
			return err
		}
		if errs := workFieldErrors(before, in); len(errs) > 0 {
			return movedError(errs)
		}
		if in.ClosingDay != before.ClosingDay {
			var n int
			if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM attendance_month WHERE status = 'closed'`).Scan(&n); err != nil {
				return err
			}
			if n > 0 {
				return biz.State(CodeClosingLocked,
					"締め済みの月があるため、締日は変更できません。",
					"締日を変える場合は、新しい月から順にすべての締めを解除してから変更してください。")
			}
		}

		var agreement any
		if in.AgreementEnabled != nil {
			agreement = boolInt(*in.AgreementEnabled)
		}
		res, err := tx.ExecContext(ctx, `
            UPDATE attendance_setting SET
                work_start = ?, work_end = ?, break_minutes = ?, scheduled_minutes = ?, week_start = ?,
                weekly_holidays = ?, legal_holiday_weekday = ?, closing_day = ?, special_44h = ?,
                irregular_system = ?, auto_break = ?, agreement_enabled = ?, agreement_start_month = ?,
                agreement_month_minutes = ?, agreement_year_minutes = ?, special_clause = ?,
                special_month_minutes = ?, special_year_minutes = ?, special_months = ?, warn_percent = ?,
                gps_enabled = ?, gps_required = ?, gps_retention_days = ?, gps_purpose = ?,
                updated_at = ?, updated_by = ?, version = version + 1
            WHERE id = 1 AND version = ?`,
			in.WorkStart, in.WorkEnd, in.BreakMinutes, in.ScheduledMinutes, in.WeekStart,
			formatWeekdays(in.WeeklyHolidays), in.LegalHolidayWeekday, in.ClosingDay, boolInt(in.Special44h),
			in.IrregularSystem, boolInt(in.AutoBreak), agreement, in.AgreementStartMonth,
			intOrNil(in.AgreementMonthMinutes), intOrNil(in.AgreementYearMinutes), boolInt(in.SpecialClause),
			intOrNil(in.SpecialMonthMinutes), intOrNil(in.SpecialYearMinutes), intOrNil(in.SpecialMonths), in.WarnPercent,
			boolInt(in.GPS.Enabled), boolInt(in.GPS.Required), in.GPS.RetentionDays, in.GPS.Purpose,
			timeutil.NowString(), actor.UserID, in.Version)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return store.ErrConflict
		}

		if in.ClosingDay != before.ClosingDay {
			e, err := newEnv(ctx, tx, tx)
			if err != nil {
				return err
			}
			if err := e.relabelPeriods(); err != nil {
				return err
			}
		}
		after, _ := loadSettings(ctx, tx)
		return audit.Write(ctx, tx, actor.Entry(audit.ActionSettingUpdate, "attendance_setting", 1,
			"勤怠の会社設定を変更しました", map[string]any{"before": before, "after": after}))
	})
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// normalizeSettings は入力を確かめ、関係の無い項目を空にする。
// 36 協定の時間は法令上の上限を超えて保存できない。
//
// 労働時間制は「通常の労働時間制」だけを選べる。storedSystem（保存済みの値）が未対応の制度のときは、
// そのまま保存し直すことだけを認める（以前の版で保存された値を黙って変えない。ほかの未対応の制度へは変えられない）。
func normalizeSettings(in *Settings, l *legal.Labor, storedSystem string) error {
	errs := map[string]string{}
	start, ok1 := legal.ParseClock(in.WorkStart)
	end, ok2 := legal.ParseClock(in.WorkEnd)
	if !ok1 {
		errs["work_start"] = "始業の時刻を「9:00」の形で入力してください。"
	}
	if !ok2 {
		errs["work_end"] = "終業の時刻を「18:00」の形で入力してください。"
	}
	if ok1 && ok2 && end <= start {
		errs["work_end"] = "終業は始業より後の時刻にしてください（日をまたぐ所定の勤務時間には対応していません）。"
	}
	if in.BreakMinutes < 0 || in.BreakMinutes > 240 {
		errs["break_minutes"] = "休憩時間は 0〜240 分で入力してください。"
	}
	if ok1 && ok2 && end > start {
		in.WorkStart = fmt.Sprintf("%02d:%02d", start/60, start%60)
		in.WorkEnd = fmt.Sprintf("%02d:%02d", end/60, end%60)
		in.ScheduledMinutes = end - start - in.BreakMinutes
		if in.ScheduledMinutes <= 0 {
			errs["break_minutes"] = "休憩時間が、始業から終業までの時間より長くなっています。"
		}
	}
	if in.WeekStart < 0 || in.WeekStart > 6 {
		errs["week_start"] = "週の始まりの曜日を選んでください。"
	}
	seen := map[int]bool{}
	var days []int
	for _, d := range in.WeeklyHolidays {
		if d < 0 || d > 6 {
			errs["weekly_holidays"] = "休日の曜日が正しくありません。"
			continue
		}
		if !seen[d] {
			seen[d] = true
			days = append(days, d)
		}
	}
	sort.Ints(days)
	if days == nil {
		days = []int{}
	}
	if len(days) > 6 {
		errs["weekly_holidays"] = "出勤日が 1 日も無い設定になっています。"
	}
	in.WeeklyHolidays = days
	if in.LegalHolidayWeekday < -1 || in.LegalHolidayWeekday > 6 {
		errs["legal_holiday_weekday"] = "法定休日の曜日を選んでください。"
	} else if in.LegalHolidayWeekday >= 0 && !seen[in.LegalHolidayWeekday] {
		errs["legal_holiday_weekday"] = "法定休日は、会社の休日（曜日）の中から選んでください。"
	}
	if in.ClosingDay < 1 || in.ClosingDay > 31 {
		errs["closing_day"] = "締日は 1〜31 日（31 は月末）で選んでください。"
	}
	if !IsSupportedSystem(in.IrregularSystem) && in.IrregularSystem != storedSystem {
		if w, ok := lookupWorkSystem(in.IrregularSystem); ok {
			errs["irregular_system"] = unsupportedSystemMessage(w.Label)
		} else {
			errs["irregular_system"] = "労働時間制を選んでください。"
		}
	}
	if in.WarnPercent < 50 || in.WarnPercent > 100 {
		errs["warn_percent"] = "お知らせを出す割合は 50〜100% で入力してください。"
	}
	if in.AgreementStartMonth < 1 || in.AgreementStartMonth > 12 {
		errs["agreement_start_month"] = "協定の起算月を選んでください。"
	}
	in.GPS.Purpose = strings.TrimSpace(in.GPS.Purpose)
	if in.GPS.RetentionDays == 0 {
		in.GPS.RetentionDays = 90
	}
	if in.GPS.RetentionDays < 1 || in.GPS.RetentionDays > 1825 {
		errs["gps_retention_days"] = "位置情報を残す日数は 1〜1825 日（5年）で入力してください。必要な期間だけにしてください。"
	}
	if len([]rune(in.GPS.Purpose)) > 300 {
		errs["gps_purpose"] = "位置情報を取る目的は 300 文字以内にしてください。"
	}
	if !in.GPS.Enabled {
		in.GPS.Required = false
	}
	if in.GPS.Enabled && in.GPS.Purpose == "" {
		errs["gps_purpose"] = "GPS打刻を使うときは、位置情報を取る目的を入力してください（従業員の画面に示します。個人情報の保護に関する法律 第17条第1項で、利用目的をできる限り特定することが求められています）。"
	}

	caps := capsFor(l, in.IrregularSystem)
	if in.AgreementEnabled != nil && *in.AgreementEnabled {
		checkRange := func(field string, v *int, min, max int, label string) {
			switch {
			case v == nil:
				errs[field] = label + "を入力してください。"
			case *v < min || *v > max:
				errs[field] = fmt.Sprintf("%sは %s 以下で入力してください（法令上の上限）。", label, legal.FormatMinutes(max))
				if *v < min {
					errs[field] = fmt.Sprintf("%sは %s 以上で入力してください。", label, legal.FormatMinutes(min))
				}
			}
		}
		checkRange("agreement_month_minutes", in.AgreementMonthMinutes, 1, caps.AgreementMonth, "協定の時間（1か月）")
		checkRange("agreement_year_minutes", in.AgreementYearMinutes, 1, caps.AgreementYear, "協定の時間（1年）")
		if in.SpecialClause {
			minMonth, minYear := 1, 1
			if in.AgreementMonthMinutes != nil {
				minMonth = *in.AgreementMonthMinutes + 1
			}
			if in.AgreementYearMinutes != nil {
				minYear = *in.AgreementYearMinutes
			}
			// 月の上限は「100 時間未満」のため、100 時間ちょうどは保存できない
			checkRange("special_month_minutes", in.SpecialMonthMinutes, minMonth, caps.SpecialMonth-1, "特別条項の時間（1か月・時間外と休日の合計）")
			checkRange("special_year_minutes", in.SpecialYearMinutes, minYear, caps.SpecialYear, "特別条項の時間（1年・時間外）")
			if in.SpecialMonths == nil || *in.SpecialMonths < 1 || *in.SpecialMonths > caps.SpecialMonths {
				errs["special_months"] = fmt.Sprintf("限度時間を超えられる回数は 1〜%d 回で入力してください（法令上の上限）。", caps.SpecialMonths)
			}
		} else {
			in.SpecialMonthMinutes, in.SpecialYearMinutes, in.SpecialMonths = nil, nil, nil
		}
	} else {
		in.AgreementMonthMinutes, in.AgreementYearMinutes = nil, nil
		in.SpecialClause = false
		in.SpecialMonthMinutes, in.SpecialYearMinutes, in.SpecialMonths = nil, nil, nil
	}
	if len(errs) > 0 {
		return biz.Invalid(errs)
	}
	return nil
}

// ---------------------------------------------------------------------------
// 会社カレンダー
// ---------------------------------------------------------------------------

// CalendarEntry は会社カレンダーの 1 日（曜日の設定より優先する）。
type CalendarEntry struct {
	Day  string `json:"day"`
	Kind string `json:"kind"` // holiday / legal_holiday / workday
	Name string `json:"name"`
}

// Calendar は期間内の会社カレンダーを返す。
func (s *Service) Calendar(ctx context.Context, from, to string) ([]CalendarEntry, error) {
	rows, err := s.db.Read().QueryContext(ctx,
		`SELECT day, kind, name FROM company_calendar WHERE day BETWEEN ? AND ? ORDER BY day`, from, to)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []CalendarEntry{}
	for rows.Next() {
		var c CalendarEntry
		if err := rows.Scan(&c.Day, &c.Kind, &c.Name); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// SaveCalendar は会社カレンダーを登録・削除する。
//
// 記録のある過去の日の計算は黙って変えない。変わる日は、勤務の型の画面の「設定の変更を反映」で確かめてから反映する
// （これからの日と、記録の無い日の区分は、すぐに新しいカレンダーで数える。締めた月は変えない）。
func (s *Service) SaveCalendar(ctx context.Context, set []CalendarEntry, remove []string, actor biz.Actor) error {
	errs := map[string]string{}
	for i, c := range set {
		if _, ok := parseDate(c.Day); !ok {
			errs[fmt.Sprintf("set[%d]", i)] = "日付が正しくありません。"
		}
		switch c.Kind {
		case "holiday", "legal_holiday", "workday":
		default:
			errs[fmt.Sprintf("set[%d]", i)] = "日の種類を選んでください。"
		}
		if len([]rune(c.Name)) > 50 {
			errs[fmt.Sprintf("set[%d]", i)] = "名前は 50 文字以内にしてください。"
		}
	}
	for i, d := range remove {
		if _, ok := parseDate(d); !ok {
			errs[fmt.Sprintf("remove[%d]", i)] = "日付が正しくありません。"
		}
	}
	if len(errs) > 0 {
		return biz.Invalid(errs)
	}
	if len(set)+len(remove) == 0 {
		return nil
	}
	if len(set)+len(remove) > 800 {
		return biz.InvalidField("set", "一度に変更できるのは 800 日までです。")
	}

	return s.db.Tx(ctx, func(tx *sql.Tx) error {
		now := timeutil.NowString()
		for _, c := range set {
			if _, err := tx.ExecContext(ctx, `
                INSERT INTO company_calendar (day, kind, name, created_at, created_by) VALUES (?, ?, ?, ?, ?)
                ON CONFLICT(day) DO UPDATE SET kind = excluded.kind, name = excluded.name`,
				c.Day, c.Kind, strings.TrimSpace(c.Name), now, actor.UserID); err != nil {
				return err
			}
		}
		for _, d := range remove {
			if _, err := tx.ExecContext(ctx, `DELETE FROM company_calendar WHERE day = ?`, d); err != nil {
				return err
			}
		}
		return audit.Write(ctx, tx, actor.Entry(audit.ActionSettingUpdate, "company_calendar", 0,
			fmt.Sprintf("会社カレンダーを変更しました（登録 %d 日・削除 %d 日）", len(set), len(remove)),
			map[string]any{"set": set, "remove": remove}))
	})
}

// errNoTx は書き込みトランザクションの外で計算し直そうとしたことを表す（実装の誤り）。
var errNoTx = errors.New("勤怠の再計算はトランザクションの中で行う必要があります")
