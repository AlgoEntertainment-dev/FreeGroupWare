package schedule

// くり返しの予定の決まり（毎日・毎週・毎月）の確かめと、日ごとの展開。
//
// 決まり
//   - くり返しの予定は 1 行で持ち、見るときに期間の分だけ展開する（回ごとの行は作らない）
//   - 終わりは「この日まで」か「回数」のどちらかを必ず決める
//   - 上限は最初の回から 2 年（2 年後の前日まで）と 500 回。超える指定は保存しない
//   - 毎週は月曜はじまりの週で数える（「2 週間ごと」は最初の回の週から 1 週おき）
//   - 毎月は最初の回と同じ日。その日が無い月（31 日に対する 2 月・4 月など）はとばし、回数にも数えない
//   - 1 回分だけ取り消した日・変えた日は表示しないが、回数には数える（回数で終わる予定が延びないように）
//   - くり返しの回どうしが重なる長さの予定（例: 2 日間の予定を毎日）は保存しない

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"gyomu/app/internal/timeutil"
)

// くり返しの種類。
const (
	FreqDaily   = "daily"
	FreqWeekly  = "weekly"
	FreqMonthly = "monthly"
)

const (
	// MaxOccurrences はくり返しの回数の上限。
	MaxOccurrences = 500
	// MaxRepeatYears はくり返しの長さの上限（最初の回から）。
	MaxRepeatYears = 2
	maxInterval    = 99
)

// Repeat はくり返しの決まり。保存のときは Freq〜Count を受け取り、表示のときは説明と最初・最後の回も返す。
type Repeat struct {
	Freq     string `json:"freq"`
	Interval int    `json:"interval"`
	// Weekdays は毎週の曜日（0 = 日曜 … 6 = 土曜）。
	Weekdays []int `json:"weekdays"`
	// Until は「この日まで」（日本時間の日付。その日を含む）。回数で終わるときは空。
	Until string `json:"until"`
	// Count は回数。日付で終わるときは 0。
	Count int `json:"count"`

	// Text は画面に出す説明（例: 毎週 月・水曜日（2026/12/21 まで））。
	Text string `json:"text"`
	// FirstDate・LastDate は最初と最後の回の日付、Total は回数の合計（取り消した回を含む）。
	FirstDate string `json:"first_date"`
	LastDate  string `json:"last_date"`
	Total     int    `json:"total"`
}

// rule は計算用のくり返しの決まり。
type rule struct {
	freq     string
	interval int
	weekdays uint8     // 日曜 = 1、月曜 = 2 … 土曜 = 64
	until    time.Time // ゼロなら回数で終わる（日本時間の 0 時）
	count    int
}

// occ はくり返しの 1 回分（日本時間の日付と、1 から数えた番号）。
type occ struct {
	date time.Time
	no   int
}

var weekdayOrder = []int{1, 2, 3, 4, 5, 6, 0} // 画面と説明は月曜はじまり

// parseRepeat は入力のくり返しの決まりを確かめる。誤りは項目ごとの説明で返す。
func parseRepeat(in Repeat) (rule, map[string]string) {
	errs := map[string]string{}
	r := rule{freq: in.Freq, interval: in.Interval}
	switch in.Freq {
	case FreqDaily, FreqWeekly, FreqMonthly:
	default:
		errs["repeat"] = "くり返しの種類（毎日・毎週・毎月）を選んでください。"
		return r, errs
	}
	if r.interval == 0 {
		r.interval = 1
	}
	if r.interval < 1 || r.interval > maxInterval {
		errs["repeat_interval"] = fmt.Sprintf("間隔は 1〜%d で入力してください。", maxInterval)
	}
	if in.Freq == FreqWeekly {
		for _, w := range in.Weekdays {
			if w < 0 || w > 6 {
				errs["repeat_weekdays"] = "曜日の指定が正しくありません。"
				break
			}
			r.weekdays |= 1 << uint(w)
		}
		if r.weekdays == 0 && errs["repeat_weekdays"] == "" {
			errs["repeat_weekdays"] = "くり返す曜日を 1 つ以上選んでください。"
		}
	}
	until := strings.TrimSpace(in.Until)
	switch {
	case until != "" && in.Count != 0:
		errs["repeat_end"] = "終わりは「日付」か「回数」のどちらかにしてください。"
	case until != "":
		t, ok := dayStart(until)
		if !ok {
			errs["repeat_until"] = "終わりの日付を選んでください。"
		}
		r.until = t
	case in.Count != 0:
		if in.Count < 1 || in.Count > MaxOccurrences {
			errs["repeat_count"] = fmt.Sprintf("回数は 1〜%d 回にしてください（くり返しは %d 回までです）。", MaxOccurrences, MaxOccurrences)
		}
		r.count = in.Count
	default:
		errs["repeat_end"] = "くり返しの終わり（日付か回数）を決めてください。"
	}
	return r, errs
}

// ruleFromRow は保存した列からくり返しの決まりを作る。くり返しでなければ ok = false。
func ruleFromRow(freq string, interval, weekdays int, until string, count int) (rule, bool) {
	if freq == "" {
		return rule{}, false
	}
	r := rule{freq: freq, interval: interval, weekdays: uint8(weekdays), count: count}
	if r.interval < 1 {
		r.interval = 1
	}
	if until != "" {
		r.until, _ = dayStart(until)
	}
	return r, true
}

// limitFor は、最初の回が first のときに回を作ってよい最後の日の翌日（2 年後の同じ日）。
func limitFor(first time.Time) time.Time { return first.AddDate(MaxRepeatYears, 0, 0) }

// candidates は、決まりに合う日を anchor から順に yield へ渡す（上限の日 limit の手前まで）。
// yield が false を返したら止める。
func (r rule) candidates(anchor, limit time.Time, yield func(time.Time) bool) {
	switch r.freq {
	case FreqDaily:
		for d := anchor; d.Before(limit); d = d.AddDate(0, 0, r.interval) {
			if !yield(d) {
				return
			}
		}
	case FreqWeekly:
		if r.weekdays == 0 {
			return
		}
		monday := anchor.AddDate(0, 0, -((int(anchor.Weekday()) + 6) % 7))
		for week := monday; week.Before(limit); week = week.AddDate(0, 0, 7*r.interval) {
			for i := 0; i < 7; i++ {
				d := week.AddDate(0, 0, i)
				if d.Before(anchor) || r.weekdays&(1<<uint(d.Weekday())) == 0 {
					continue
				}
				if !d.Before(limit) || !yield(d) {
					return
				}
			}
		}
	case FreqMonthly:
		dom := anchor.Day()
		for k := 0; ; k += r.interval {
			first := time.Date(anchor.Year(), anchor.Month()+time.Month(k), 1, 0, 0, 0, 0, loc)
			if !first.Before(limit) {
				return
			}
			d := time.Date(first.Year(), first.Month(), dom, 0, 0, 0, 0, loc)
			if d.Day() != dom {
				continue // その日が無い月はとばす
			}
			if !d.Before(limit) || !yield(d) {
				return
			}
		}
	}
}

// dates はくり返しの回を最初から順に返す。to がゼロでなければ、その日より後の回は作らない。
// hitCap は、終わり（日付・回数）に届く前に上限（2 年・500 回）で打ち切ったとき true。
func (r rule) dates(anchor, to time.Time) (list []occ, hitCap bool) {
	var limit time.Time
	r.candidates(anchor, anchor.AddDate(MaxRepeatYears+1, 0, 0), func(d time.Time) bool {
		if limit.IsZero() {
			limit = limitFor(d)
		}
		if !r.until.IsZero() && d.After(r.until) {
			return false
		}
		if r.count > 0 && len(list) >= r.count {
			return false
		}
		if !d.Before(limit) || len(list) >= MaxOccurrences {
			hitCap = true
			return false
		}
		if !to.IsZero() && d.After(to) {
			return false
		}
		list = append(list, occ{date: d, no: len(list) + 1})
		return true
	})
	return list, hitCap
}

// firstDate は anchor 以降で決まりに合う最初の日（無ければゼロ）。
func (r rule) firstDate(anchor time.Time) time.Time {
	var first time.Time
	r.candidates(anchor, anchor.AddDate(MaxRepeatYears+1, 0, 0), func(d time.Time) bool {
		first = d
		return false
	})
	return first
}

// weekdayList は曜日のビットを 0（日）〜6（土）の並びにする。
func (r rule) weekdayList() []int {
	out := []int{}
	for i := 0; i < 7; i++ {
		if r.weekdays&(1<<uint(i)) != 0 {
			out = append(out, i)
		}
	}
	return out
}

// text はくり返しの説明（例: 毎週 月・水曜日（2026/12/21 まで））。
func (r rule) text(first time.Time) string {
	var b strings.Builder
	switch r.freq {
	case FreqDaily:
		if r.interval == 1 {
			b.WriteString("毎日")
		} else {
			fmt.Fprintf(&b, "%d 日ごと", r.interval)
		}
	case FreqWeekly:
		names := []string{}
		for _, w := range weekdayOrder {
			if r.weekdays&(1<<uint(w)) != 0 {
				names = append(names, weekdayJP[w])
			}
		}
		days := strings.Join(names, "・") + "曜日"
		if r.interval == 1 {
			b.WriteString("毎週 " + days)
		} else {
			fmt.Fprintf(&b, "%d 週間ごとの %s", r.interval, days)
		}
	case FreqMonthly:
		if r.interval == 1 {
			fmt.Fprintf(&b, "毎月 %d 日", first.Day())
		} else {
			fmt.Fprintf(&b, "%d か月ごとの %d 日", r.interval, first.Day())
		}
	}
	if !r.until.IsZero() {
		fmt.Fprintf(&b, "（%s まで）", slashDate(r.until))
	} else if r.count > 0 {
		fmt.Fprintf(&b, "（%d 回）", r.count)
	}
	return b.String()
}

// repeatView は表示用のくり返しの決まりを作る。
func (r rule) repeatView(first time.Time) *Repeat {
	out := &Repeat{Freq: r.freq, Interval: r.interval, Weekdays: r.weekdayList(), Count: r.count, Text: r.text(first)}
	if !r.until.IsZero() {
		out.Until = r.until.Format(timeutil.DateLayout)
	}
	if list, _ := r.dates(first, time.Time{}); len(list) > 0 {
		out.FirstDate = list[0].date.Format(timeutil.DateLayout)
		out.LastDate = list[len(list)-1].date.Format(timeutil.DateLayout)
		out.Total = len(list)
	}
	return out
}

func slashDate(t time.Time) string {
	return strconv.Itoa(t.Year()) + "/" + strconv.Itoa(int(t.Month())) + "/" + strconv.Itoa(t.Day())
}

// span は予定 1 回分の形（始まりの時刻と長さ）。最初の回の start_at・end_at から作る。
type span struct {
	allDay bool
	clock  int           // 始まりの時刻（0 時からの分）
	dur    time.Duration // 時刻のある予定の長さ
	days   int           // 終日の予定の日数
}

func spanOf(startAt, endAt string, allDay bool) span {
	st, _ := timeutil.Parse(startAt)
	en, _ := timeutil.Parse(endAt)
	ls, le := st.In(loc), en.In(loc)
	if allDay {
		days := int(le.Sub(ls).Hours()+12) / 24
		if days < 1 {
			days = 1
		}
		return span{allDay: true, days: days}
	}
	return span{clock: ls.Hour()*60 + ls.Minute(), dur: en.Sub(st)}
}

// at は date の日に始まる回の始まりと終わり。
func (s span) at(date time.Time) (time.Time, time.Time) {
	if s.allDay {
		return date, date.AddDate(0, 0, s.days)
	}
	start := time.Date(date.Year(), date.Month(), date.Day(), s.clock/60, s.clock%60, 0, 0, loc)
	return start, start.Add(s.dur)
}

// seriesPlan は保存するくり返しの予定（確かめ済み）。
type seriesPlan struct {
	rule   rule
	span   span
	occs   []occ
	first  time.Time // 最初の回の日付
	endAt  string    // 最後の回の終わり（UTC）
	starts []time.Time
	ends   []time.Time
}

// planSeries は、入力の最初の日と時刻・くり返しの決まりから保存する形を作り、上限と重なりを確かめる。
// startAt・endAt は入力の日付での 1 回分（UTC）。
func planSeries(r rule, startAt, endAt string, allDay bool) (*seriesPlan, map[string]string) {
	errs := map[string]string{}
	sp := spanOf(startAt, endAt, allDay)
	st, _ := timeutil.Parse(startAt)
	given := dayOf(st.In(loc))
	first := r.firstDate(given)
	if first.IsZero() {
		errs["repeat"] = "この決まりでは、予定が 1 回も入りません。曜日や終わりを見直してください。"
		return nil, errs
	}
	lastAllowed := limitFor(first).AddDate(0, 0, -1)
	if !r.until.IsZero() {
		switch {
		case r.until.Before(first):
			errs["repeat_until"] = fmt.Sprintf("終わりの日は、最初の回（%s）より後にしてください。", slashDate(first))
		case r.until.After(lastAllowed):
			errs["repeat_until"] = fmt.Sprintf("終わりの日は %s までにしてください（くり返しは最長 %d 年です）。", slashDate(lastAllowed), MaxRepeatYears)
		}
		if len(errs) > 0 {
			return nil, errs
		}
	}
	occs, hitCap := r.dates(first, time.Time{})
	if hitCap && r.count > 0 {
		// 回数で終わる予定が 2 年を超える
		errs["repeat_count"] = fmt.Sprintf("この回数だと %d 年を超えます。%d 回までにしてください（くり返しは最長 %d 年です）。",
			MaxRepeatYears, len(occs), MaxRepeatYears)
		return nil, errs
	}
	if hitCap {
		// 日付で終わる予定が 500 回を超える
		errs["repeat_until"] = fmt.Sprintf("この終わりの日だと %d 回を超えます。終わりの日を %s までにしてください（くり返しは %d 回までです）。",
			MaxOccurrences, slashDate(occs[len(occs)-1].date), MaxOccurrences)
		return nil, errs
	}
	if len(occs) == 0 {
		errs["repeat"] = "この決まりでは、予定が 1 回も入りません。曜日や終わりを見直してください。"
		return nil, errs
	}
	p := &seriesPlan{rule: r, span: sp, occs: occs, first: first}
	for i, o := range occs {
		s, e := sp.at(o.date)
		if i > 0 && s.Before(p.ends[i-1]) {
			errs["repeat"] = "くり返しの予定どうしが重なります。予定の長さを短くするか、くり返しの間隔を広げてください。"
			return nil, errs
		}
		p.starts = append(p.starts, s)
		p.ends = append(p.ends, e)
	}
	p.endAt = timeutil.Format(p.ends[len(p.ends)-1])
	return p, nil
}

// dayOf は日本時間の時刻を、その日の 0 時にする。
func dayOf(t time.Time) time.Time {
	t = t.In(loc)
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, loc)
}

// interval は予定の 1 回分の時間帯。
type interval struct {
	start, end time.Time
}

// overlaps は、並んだ 2 つの時間帯の一覧で重なるものの組を、a の順に返す（どちらも始まりの早い順）。
func overlaps(a, b []interval) [][2]int {
	out := [][2]int{}
	j0 := 0
	for i, x := range a {
		for j0 < len(b) && !b[j0].end.After(x.start) {
			j0++
		}
		for j := j0; j < len(b) && b[j].start.Before(x.end); j++ {
			if b[j].end.After(x.start) {
				out = append(out, [2]int{i, j})
			}
		}
	}
	return out
}
