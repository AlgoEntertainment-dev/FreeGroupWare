package attendance

import (
	"fmt"
	"time"

	"gyomu/app/internal/legal"
	"gyomu/app/internal/timeutil"
)

// 日の種類。
const (
	DayWorkday      = "workday"       // 所定の出勤日
	DayHoliday      = "holiday"       // 所定の休日（法定休日ではない休日）
	DayLegalHoliday = "legal_holiday" // 法定休日
)

// DayTypeLabel は日の種類の表示名を返す。
func DayTypeLabel(t string) string {
	switch t {
	case DayHoliday:
		return "休日"
	case DayLegalHoliday:
		return "法定休日"
	default:
		return "出勤日"
	}
}

// Interval は休憩などの時間帯。
type Interval struct{ Start, End time.Time }

// Params は 1 日の計算に使う値（法令の値と会社の設定）。時間は分。
type Params struct {
	Loc *time.Location

	// 法令（法令ルールマスター）
	DailyLimit          int
	WeeklyLimit         int
	NightStart          int
	NightEnd            int
	BreakThresholdShort int
	BreakThresholdLong  int
	BreakShort          int
	BreakLong           int

	// 会社の設定（DayInput.Sched が無いときだけ使う。以前の計算）
	WorkStart    int
	WorkEnd      int
	Scheduled    int
	AutoBreak    bool
	BreakMinutes int
}

// DaySchedule はその日の所定（勤務の型・シフトから決めたもの。時刻は絶対時刻）。
type DaySchedule struct {
	// Start・End は所定の始業・終業（出勤日だけ。休日はゼロ）。日をまたぐ勤務の End は翌日
	Start, End time.Time
	// Breaks は所定の休憩の時間帯。休憩の打刻が無い日に、勤務の中にすっぽり入る時間帯だけ差し引く
	Breaks []Interval
	// FlatBreak は時間帯を決めない休憩（分）。時間帯が無いとき、勤務が 6 時間を超える日に差し引く
	FlatBreak int
	AutoBreak bool
	// Scheduled は所定労働時間（分）。法定内残業の計算に使う
	Scheduled int
	// LateEarly は遅刻・早退の判定（scheduled / none）
	LateEarly string
	// Round は打刻の丸め（既定は丸めない）
	Round Rounding
	// CoreStart・CoreEnd はコアタイム（フレックスタイム制。定めていなければ nil）
	CoreStart, CoreEnd *time.Time
	// SystemFixed は、変形労働時間制で対象期間の勤務日・勤務時間を確定しているか
	SystemFixed bool
}

// Rounding は打刻の丸め。既定は丸めない。
//
// **打刻そのもの（attendance_punch・attendance_day.clock_in / clock_out）は決して書き換えない。**
// 丸めは「計算のとき・表示のときに、丸めた時刻として扱う」だけで、記録に残る打刻の時刻はいつでも元のまま見られる。
// 給与に効く丸めと、見た目だけの丸めは別に決める（片方だけを使える）。
//   - In・Out …… 給与計算に使う丸め（労働時間・時間外の計算がこの時刻で変わる）
//   - Display …… 画面・帳票の見た目だけの丸め（計算には使わない。打刻はかっこで併せて出す）
type Rounding struct {
	In  RoundRule `json:"in"`
	Out RoundRule `json:"out"`
	// Display は表示だけの丸め（計算には使わない）
	Display RoundPair `json:"display"`
	// Reason は丸めを使う理由（版は追記だけのため、そのまま丸めの履歴になる）。保存は work_pattern_version.rounding_reason
	Reason string `json:"-"`
}

// RoundPair は出勤・退勤の丸めの組。
type RoundPair struct {
	In  RoundRule `json:"in"`
	Out RoundRule `json:"out"`
}

// RoundRule は丸めの単位（分）と向き（up: 切り上げ / down: 切り捨て）。単位が 0 か 1 なら丸めない。
type RoundRule struct {
	Unit int    `json:"unit,omitempty"`
	Dir  string `json:"dir,omitempty"`
}

// 丸めの向き。
const (
	RoundUp   = "up"
	RoundDown = "down"
)

func (r RoundRule) active() bool { return r.Unit > 1 && (r.Dir == RoundUp || r.Dir == RoundDown) }

// none は丸めない組か。
func (p RoundPair) none() bool { return !p.In.active() && !p.Out.active() }

// shortens は、働いた時間を短く数える向き（出勤の切り上げ・退勤の切り捨て）を含むか。
func (p RoundPair) shortens() bool {
	return (p.In.active() && p.In.Dir == RoundUp) || (p.Out.active() && p.Out.Dir == RoundDown)
}

// lengthens は、働いた時間を長く数える向き（出勤の切り捨て・退勤の切り上げ）を含むか。
func (p RoundPair) lengthens() bool {
	return (p.In.active() && p.In.Dir == RoundDown) || (p.Out.active() && p.Out.Dir == RoundUp)
}

// Payroll は給与計算に使う丸め（労働時間の計算に効く分）。
func (r Rounding) Payroll() RoundPair { return RoundPair{In: r.In, Out: r.Out} }

// none は、給与の丸めも表示の丸めも使わない設定か。
func (r Rounding) none() bool { return r.Payroll().none() && r.Display.none() }

// Shortens は、働いた時間を短く数える丸め（出勤の切り上げ・退勤の切り捨て）を、給与計算の丸めに含むか。
func (r Rounding) Shortens() bool { return r.Payroll().shortens() }

// OneSided は、労働者に一方的に不利な丸め（短く数えるだけで、長く数える向きが無い）か。
// 既定にはしない（丸めない設定が既定）。
func (r Rounding) OneSided() bool { return r.Payroll().shortens() && !r.Payroll().lengthens() }

// apply は時刻を丸める（その日の 0:00 からの単位で）。
func (r RoundRule) apply(t time.Time, loc *time.Location) time.Time {
	if !r.active() {
		return t
	}
	lt := t.In(loc)
	base := time.Date(lt.Year(), lt.Month(), lt.Day(), 0, 0, 0, 0, loc)
	unit := time.Duration(r.Unit) * time.Minute
	down := base.Add(t.Sub(base) / unit * unit)
	if r.Dir == RoundDown || down.Equal(t) {
		return down
	}
	return down.Add(unit)
}

// RoundingCaution は、働いた時間を短く数える丸めへの注意（勤務の型の画面と保存の応答に出す）。
const RoundingCaution = "出勤の時刻の切り上げ・退勤の時刻の切り捨ては、働いた時間を短く数えます。1日ごとの労働時間の端数を切り捨てると、" +
	"働いた分の賃金を払わないことになり、賃金の全額払い（労働基準法 第24条）に反するおそれがあります" +
	"（1か月の時間外などの合計の端数の処理とは別のことです）。丸めない設定をおすすめします。社会保険労務士などの専門家にご確認ください。"

// RoundingKeepPunch は、丸めても打刻そのものは変わらないことの説明。
const RoundingKeepPunch = "丸めを使っても、打刻の時刻そのもの（何時何分に押したか）は書き換えません。" +
	"勤務表・修正の履歴・操作履歴では、いつでも元の打刻を見られます。"

// RoundingOneSidedCaution は、労働者に一方的に不利な丸め（短く数えるだけ）への注意。
const RoundingOneSidedCaution = "この丸めは、働いた時間を短く数える向きだけで、長く数える向きがありません（労働者に一方的に不利な丸めです）。" +
	"使うときは、理由を入れ、「不利な丸めであることを確認しました」に印を付けてください。既定は丸めない設定です。"

// RoundingDisplayNote は、表示だけの丸めの説明（打刻は変えない）。
const RoundingDisplayNote = "表示の丸めは、画面・帳票の見た目だけを整えます。労働時間・時間外・給与の計算には使わず、" +
	"打刻の時刻も書き換えません（勤務表には、丸めた時刻のうしろに打刻の時刻をかっこで出します）。"

// RoundingNotAdded は、根拠を確かめられず入れなかった丸めの決まり（画面とヘルプに出す）。
const RoundingNotAdded = "1か月の時間外・休日・深夜の合計の端数処理（30分未満切り捨てなど）は、根拠とされる通達の本文を確認できていないため、" +
	"この製品では行っていません。必要な場合は、社会保険労務士などの専門家にご確認のうえ、給与ソフト側でご検討ください。"

// roundingWarnings は丸めの設定について確かめてほしいこと。
func roundingWarnings(r Rounding) []string {
	var out []string
	if r.Shortens() {
		out = append(out, RoundingCaution)
	}
	if r.OneSided() {
		out = append(out, RoundingOneSidedCaution)
	}
	if !r.Display.none() {
		out = append(out, RoundingDisplayNote)
	}
	return out
}

// roundedClockText は、表示だけの丸めを当てた時刻の文字を返す（丸めない設定・丸めても同じ時刻なら空）。
// 打刻そのもの（attendance_punch・attendance_day）は書き換えない。
func roundedClockText(iso, workDate string, r RoundRule) string {
	if !r.active() {
		return ""
	}
	t, ok := parseInstant(iso)
	if !ok {
		return ""
	}
	rt := r.apply(t, loc)
	if rt.Equal(t) {
		return ""
	}
	return clockTextAt(rt, workDate)
}

// DayInput は 1 日の入力。
type DayInput struct {
	Date        string
	DayType     string
	ClockIn     time.Time
	ClockOut    time.Time
	Breaks      []Interval // 打刻された休憩（閉じたもの）
	ManualBreak *int       // 修正で入力された休憩（分）
	// Sched はその日の所定（勤務の型・シフトから決めたもの）。nil なら Params の会社の設定で計算する（以前の計算）
	Sched *DaySchedule
	// WeekPlanned は、その日を含む週の、前もって決めた所定労働時間の合計（変形労働時間制の週の判定。分）。
	// 変形労働時間制以外では使わない
	WeekPlanned int
}

// DayResult は 1 日の計算結果（分）。
type DayResult struct {
	Break       int
	BreakSource string // none / manual / punch / auto
	Work        int
	DailyOver   int // 1 日の法定労働時間を超えた分
	WeeklyOver  int // 週の法定労働時間を超えた分
	WithinExtra int // 所定を超え、法定内に収まる分（法定内残業）
	Holiday     int // 法定休日の労働
	Night       int // 深夜の労働
	Late        int
	Early       int
	Notes       []string
	// Contribution は週の法定労働時間の計算に数える分（1 日の法定を超えた分と法定休日の労働は除く）。
	Contribution int
	// Incomplete は出勤・退勤がそろわず計算できないこと。
	Incomplete bool
}

// Overtime は法定時間外の労働（1 日＋週）。
func (r DayResult) Overtime() int { return r.DailyOver + r.WeeklyOver }

func overlap(a1, a2, b1, b2 time.Time) time.Duration {
	s, e := a1, a2
	if b1.After(s) {
		s = b1
	}
	if b2.Before(e) {
		e = b2
	}
	if !e.After(s) {
		return 0
	}
	return e.Sub(s)
}

// nightDuration は [start, end) のうち深夜（NightStart〜翌日の NightEnd）に当たる時間。
func nightDuration(start, end time.Time, p Params) time.Duration {
	if !end.After(start) {
		return 0
	}
	s := start.In(p.Loc)
	d := time.Date(s.Year(), s.Month(), s.Day(), 0, 0, 0, 0, p.Loc).AddDate(0, 0, -1)
	var total time.Duration
	for !d.After(end) {
		ns := d.Add(time.Duration(p.NightStart) * time.Minute)
		ne := d.AddDate(0, 0, 1).Add(time.Duration(p.NightEnd) * time.Minute)
		total += overlap(start, end, ns, ne)
		d = d.AddDate(0, 0, 1)
	}
	return total
}

// ComputeDay は 1 日の労働時間を区分する（通常の労働時間制）。
//
// weekSoFar は、同じ週のこの日より前の日に数えた法定内の労働（分）。週の法定労働時間を
// 超えた分を「週の時間外」とするために使う。
//
// 考え方
//   - 労働時間 = 退勤 − 出勤 − 休憩。分未満は切り捨てる（遅刻・早退も切り捨てで、多く数えない）
//   - 打刻の丸めは既定では行わない。勤務の型で丸めを設定したときだけ、丸めた時刻で労働時間を数える
//     （遅刻・早退は丸める前の打刻で判定する）
//   - 休憩の打刻が無い日は、勤務の型の所定の休憩を差し引く。休憩の時間帯を決めた型は、勤務の中にすっぽり入る
//     時間帯だけを引く。時間帯を決めていない型は、勤務が 6 時間を超える日に決めた分を引く
//   - 法定休日の労働は「休日労働」とし、時間外・週の労働時間には数えない
//   - 深夜は 22 時〜5 時（法令ルールマスターの値）。休憩の時刻が分からない場合は、
//     深夜以外の時間帯に休憩したものとみなす（深夜の時間を少なく数えないため）
//   - 日をまたぐ勤務は、出勤した日の勤務として扱う
//   - 遅刻・早退は、その日の所定（勤務の型・シフト）の始業・終業で判定する。判定しない型では数えない
func ComputeDay(in DayInput, p Params, weekSoFar int) DayResult {
	r := computeBase(in, p)
	if r.Incomplete {
		return r
	}
	// 時間外・休日
	if in.DayType == DayLegalHoliday {
		r.Holiday = r.Work
	} else {
		splitOvertime(&r, p.DailyLimit, p.WeeklyLimit, weekSoFar, scheduledOf(in, p))
	}
	applyLateEarly(&r, in, p)
	breakNotes(&r, p)
	return r
}

// scheduledOf はその日の所定労働時間（法定内残業の起点）。休日は 0。
func scheduledOf(in DayInput, p Params) int {
	if in.DayType != DayWorkday {
		return 0
	}
	if in.Sched != nil {
		return in.Sched.Scheduled
	}
	return p.Scheduled
}

// splitOvertime は 1 日と週の法定労働時間で、労働時間を 時間外（日）・時間外（週）・法定内残業 に分ける。
//
// 同じ時間を二重に数えない: 1 日の法定を超えた分を先に除き、残り（法定内）で週の法定を超えた分を週の時間外とし、
// さらに残りのうち所定を超えた分を法定内残業とする。通常の労働時間制と変形労働時間制で共通に使い、
// 変形では dailyLimit・weeklyLimit に「前もって決めた所定」を入れる。
func splitOvertime(r *DayResult, dailyLimit, weeklyLimit, weekSoFar, scheduled int) {
	if r.Work > dailyLimit {
		r.DailyOver = r.Work - dailyLimit
	}
	legalPart := r.Work - r.DailyOver
	if over := weekSoFar + legalPart - weeklyLimit; over > 0 {
		if over > legalPart {
			over = legalPart
		}
		r.WeeklyOver = over
	}
	r.Contribution = legalPart
	if regular := legalPart - r.WeeklyOver; regular > scheduled {
		r.WithinExtra = regular - scheduled
	}
}

// computeBase は労働時間・休憩・深夜（労働時間制によらない部分）を数える。
func computeBase(in DayInput, p Params) DayResult {
	r := DayResult{BreakSource: "none"}
	if in.ClockIn.IsZero() || in.ClockOut.IsZero() || !in.ClockOut.After(in.ClockIn) {
		r.Incomplete = true
		return r
	}
	sched := in.Sched
	start, end := in.ClockIn, in.ClockOut
	// 給与計算の丸めだけを計算に使う（表示の丸めは見た目だけ。打刻そのものは書き換えない）
	if sched != nil && !sched.Round.Payroll().none() {
		rs, re := sched.Round.In.apply(in.ClockIn, p.Loc), sched.Round.Out.apply(in.ClockOut, p.Loc)
		if re.After(rs) && (!rs.Equal(in.ClockIn) || !re.Equal(in.ClockOut)) {
			start, end = rs, re
			r.Notes = append(r.Notes, fmt.Sprintf("打刻の丸めの設定で、出勤 %s・退勤 %s として計算しています。",
				start.In(p.Loc).Format("15:04"), end.In(p.Loc).Format("15:04")))
		}
	}
	stay := end.Sub(start)

	var brk time.Duration
	var known []Interval // 時刻の分かる休憩（深夜の計算で、休憩の時間帯をそのまま使う）
	switch {
	case in.ManualBreak != nil:
		brk = time.Duration(*in.ManualBreak) * time.Minute
		r.BreakSource = "manual"
	case len(in.Breaks) > 0:
		for _, b := range in.Breaks {
			brk += overlap(start, end, b.Start, b.End)
		}
		known = in.Breaks
		r.BreakSource = "punch"
	case sched == nil:
		if p.AutoBreak && int(stay/time.Minute) > p.BreakThresholdShort {
			brk = time.Duration(p.BreakMinutes) * time.Minute
			r.BreakSource = "auto"
		}
	case sched.AutoBreak && len(sched.Breaks) > 0:
		// 所定の休憩の時間帯のうち、勤務の中にすっぽり入るものだけを引く（途中で帰った日に、とっていない休憩を引かない）
		for _, b := range sched.Breaks {
			if !b.Start.Before(start) && !b.End.After(end) {
				brk += b.End.Sub(b.Start)
				known = append(known, b)
			}
		}
		if brk > 0 {
			r.BreakSource = "auto"
		}
	case sched.AutoBreak && sched.FlatBreak > 0 && int(stay/time.Minute) > p.BreakThresholdShort:
		brk = time.Duration(sched.FlatBreak) * time.Minute
		r.BreakSource = "auto"
	}
	if brk > stay {
		brk = stay
	}
	r.Break = int(brk / time.Minute)
	r.Work = int((stay - brk) / time.Minute)

	// 深夜
	nightStay := nightDuration(start, end, p)
	var nightBreak time.Duration
	if len(known) > 0 {
		for _, b := range known {
			s, e := b.Start, b.End
			if s.Before(start) {
				s = start
			}
			if e.After(end) {
				e = end
			}
			nightBreak += nightDuration(s, e, p)
		}
	} else if brk > 0 {
		if dayPart := stay - nightStay; brk > dayPart {
			nightBreak = brk - dayPart
		}
	}
	if nw := nightStay - nightBreak; nw > 0 {
		r.Night = int(nw / time.Minute)
	}
	return r
}

// applyLateEarly は所定の始業・終業で遅刻・早退を数える（所定の出勤日だけ）。
// 所定の時間帯の途中に出勤・退勤したときだけ数え、夜勤など所定の時間帯の外で始まる勤務は数えない。
// 丸める前の打刻で判定する。
func applyLateEarly(r *DayResult, in DayInput, p Params) {
	sched := in.Sched
	if in.DayType != DayWorkday || (sched != nil && sched.LateEarly == LateEarlyNone) {
		return
	}
	var ss, se time.Time
	if sched != nil {
		ss, se = sched.Start, sched.End
	} else if base, err := time.ParseInLocation(timeutil.DateLayout, in.Date, p.Loc); err == nil {
		ss = base.Add(time.Duration(p.WorkStart) * time.Minute)
		se = base.Add(time.Duration(p.WorkEnd) * time.Minute)
	}
	markLateEarly(r, in, ss, se)
}

// markLateEarly は、決められた時間帯（所定・コアタイム）の途中に出勤・退勤した分を数える。
func markLateEarly(r *DayResult, in DayInput, ss, se time.Time) {
	if ss.IsZero() || !se.After(ss) {
		return
	}
	if in.ClockIn.After(ss) && in.ClockIn.Before(se) {
		r.Late = int(in.ClockIn.Sub(ss) / time.Minute)
	}
	if in.ClockIn.Before(se) && in.ClockOut.After(ss) && in.ClockOut.Before(se) {
		r.Early = int(se.Sub(in.ClockOut) / time.Minute)
	}
}

// breakNotes は休憩の長さを確かめる（労働基準法 第34条）。
func breakNotes(r *DayResult, p Params) {
	switch {
	case r.Work > p.BreakThresholdLong && r.Break < p.BreakLong:
		r.Notes = append(r.Notes, fmt.Sprintf("休憩が%sより短くなっています（労働時間が%sを超える日）。",
			legal.FormatMinutes(p.BreakLong), legal.FormatMinutes(p.BreakThresholdLong)))
	case r.Work > p.BreakThresholdShort && r.Break < p.BreakShort:
		r.Notes = append(r.Notes, fmt.Sprintf("休憩が%sより短くなっています（労働時間が%sを超える日）。",
			legal.FormatMinutes(p.BreakShort), legal.FormatMinutes(p.BreakThresholdShort)))
	}
}
