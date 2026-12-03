package attendance

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"

	"gyomu/app/internal/store"
)

// ---------------------------------------------------------------------------
// 清算期間（フレックスタイム制）・対象期間（変形労働時間制）。
// ---------------------------------------------------------------------------
//
// 期間は勤怠の月（締日で決まる期間）に合わせる。締めと精算の区切りをそろえ、
// 「締めた月の中身があとから変わる」ことが起きないようにするため。
//
//   - フレックス: 清算期間は 1〜3 か月（労基法32条の3第1項）。開始は勤務の型の設定（start_period）
//   - 1 か月単位の変形: 対象期間は 1 か月（労基法32条の2第1項）
//   - 1 年単位の変形: 対象期間は 1 か月を超え 1 年以内（労基法32条の4第1項）
//
// 起算日は、開始の月の勤怠の期間の初日（締日の翌日）。施行規則12条の2第1項の「起算日を明らかにする」に当たるものとして、
// 画面と勤務表に必ず示す。

// 期間の状態。
const (
	PeriodDraft = "draft" // 下書き（まだ計算に使わない）
	PeriodFixed = "fixed" // 確定（勤務日・勤務時間を決めた）
)

var periodStatusLabels = map[string]string{PeriodDraft: "下書き", PeriodFixed: "確定"}

// PeriodStatusLabel は期間の状態の表示名。
func PeriodStatusLabel(s string) string {
	if l, ok := periodStatusLabels[s]; ok {
		return l
	}
	return s
}

// SystemPeriod は清算期間・対象期間の 1 つ。
type SystemPeriod struct {
	ID          int64  `json:"id"`
	PatternID   int64  `json:"pattern_id"`
	PatternName string `json:"pattern_name"`
	// Kind は労働時間制の印（flex / variable_month / variable_year）
	Kind      string `json:"kind"`
	KindLabel string `json:"kind_label"`
	StartDate string `json:"start_date"`
	EndDate   string `json:"end_date"`
	// Label は勤怠の月での呼び名（「2026-10」「2026-10〜2026-12」）
	Label string `json:"label"`
	// PlannedMinutes は清算期間における総労働時間（フレックス。未設定なら nil）
	PlannedMinutes *int           `json:"planned_minutes"`
	Params         map[string]any `json:"params"`
	Status         string         `json:"status"`
	StatusLabel    string         `json:"status_label"`
	FixedAt        string         `json:"fixed_at"`
	FixedBy        string         `json:"fixed_by"`
	FixedLate      bool           `json:"fixed_late"`
	Note           string         `json:"note"`
	Version        int            `json:"version"`
	// Started・Ended は、今日から見てその期間が始まっているか・終わっているか
	Started bool `json:"started"`
	Ended   bool `json:"ended"`
}

// fixed は確定済みか。
func (p *SystemPeriod) fixed() bool { return p != nil && p.Status == PeriodFixed }

const systemPeriodColumns = `p.id, p.pattern_id, p.kind, p.start_date, p.end_date, p.label, p.planned_minutes,
    p.params, p.status, COALESCE(p.fixed_at, ''), COALESCE(u.display_name, ''), p.fixed_late, p.note, p.version`

func scanSystemPeriod(sc scanner) (*SystemPeriod, error) {
	var p SystemPeriod
	var planned sql.NullInt64
	var params string
	var late int
	if err := sc.Scan(&p.ID, &p.PatternID, &p.Kind, &p.StartDate, &p.EndDate, &p.Label, &planned,
		&params, &p.Status, &p.FixedAt, &p.FixedBy, &late, &p.Note, &p.Version); err != nil {
		return nil, err
	}
	p.PlannedMinutes = nullIntPtr(planned)
	p.FixedLate = late == 1
	p.Params = map[string]any{}
	_ = json.Unmarshal([]byte(params), &p.Params)
	p.KindLabel = WorkSystemLabel(p.Kind)
	p.StatusLabel = PeriodStatusLabel(p.Status)
	return &p, nil
}

// loadSystemPeriods は勤務の型ごとの期間を読み込む（開始日の順）。
func loadSystemPeriods(ctx context.Context, q store.Queryer) (map[int64][]*SystemPeriod, error) {
	rows, err := q.QueryContext(ctx, `SELECT `+systemPeriodColumns+`
        FROM work_system_period p LEFT JOIN app_user u ON u.id = p.fixed_by
        ORDER BY p.pattern_id, p.start_date, p.id`)
	if err != nil {
		return nil, err
	}
	out := map[int64][]*SystemPeriod{}
	for rows.Next() {
		p, err := scanSystemPeriod(rows)
		if err != nil {
			_ = rows.Close()
			return nil, err
		}
		out[p.PatternID] = append(out[p.PatternID], p)
	}
	_ = rows.Close()
	return out, rows.Err()
}

// periodAt は、勤務の型のその日を含む期間を返す（無ければ nil）。
func (b *patternBook) periodAt(patternID int64, date string) *SystemPeriod {
	for _, p := range b.periods[patternID] {
		if p.StartDate <= date && date <= p.EndDate {
			return p
		}
	}
	return nil
}

// ---------------------------------------------------------------------------
// 期間の割り出し（勤務の型の設定から、その日を含む期間の範囲を求める）
// ---------------------------------------------------------------------------

// validPeriodLabel は「2026-10」の形か。
func validPeriodLabel(s string) bool {
	if len(s) != 7 {
		return false
	}
	_, err := time.Parse("2006-01", s)
	return err == nil
}

// monthDiff は勤怠の月 a から b までの月数（b が前なら負）。
func monthDiff(a, b string) (int, bool) {
	ta, err1 := time.Parse("2006-01", a)
	tb, err2 := time.Parse("2006-01", b)
	if err1 != nil || err2 != nil {
		return 0, false
	}
	return (tb.Year()-ta.Year())*12 + int(tb.Month()) - int(ta.Month()), true
}

// PeriodRange は、割り出した清算期間・対象期間の範囲。
type PeriodRange struct {
	// FromLabel・ToLabel は勤怠の月（YYYY-MM）
	FromLabel string `json:"from_label"`
	ToLabel   string `json:"to_label"`
	From      string `json:"from"`
	To        string `json:"to"`
	Label     string `json:"label"`
	// Index は開始から数えて何番目の期間か（0 から）
	Index int `json:"index"`
}

// systemPeriodRange は、開始の月（startPeriod）から months か月ごとに区切った期間のうち、date を含むものを返す。
// date が開始より前なら ok が false。
func systemPeriodRange(startPeriod string, months int, date string, closing int) (PeriodRange, bool) {
	if !validPeriodLabel(startPeriod) || months < 1 {
		return PeriodRange{}, false
	}
	cur := PeriodOf(date, closing)
	if cur.Label == "" {
		return PeriodRange{}, false
	}
	diff, ok := monthDiff(startPeriod, cur.Label)
	if !ok || diff < 0 {
		return PeriodRange{}, false
	}
	idx := diff / months
	from := shiftLabel(startPeriod, idx*months)
	to := shiftLabel(from, months-1)
	pf, err1 := PeriodByLabel(from, closing)
	pt, err2 := PeriodByLabel(to, closing)
	if err1 != nil || err2 != nil {
		return PeriodRange{}, false
	}
	r := PeriodRange{FromLabel: from, ToLabel: to, From: pf.From, To: pt.To, Label: from, Index: idx}
	if months > 1 {
		r.Label = from + "〜" + to
	}
	return r, true
}

// rangeByIndex は、開始の月から数えて index 番目の期間を返す。
func rangeByIndex(startPeriod string, months, index, closing int) (PeriodRange, bool) {
	if !validPeriodLabel(startPeriod) || months < 1 || index < 0 {
		return PeriodRange{}, false
	}
	from := shiftLabel(startPeriod, index*months)
	p, err := PeriodByLabel(from, closing)
	if err != nil {
		return PeriodRange{}, false
	}
	return systemPeriodRange(startPeriod, months, p.From, closing)
}

// subMonths は、清算期間を開始日から 1 か月ごとに区分した期間（労基法32条の3第2項）を、勤怠の月で返す。
func subMonths(r PeriodRange, closing int) []Period {
	var out []Period
	n, ok := monthDiff(r.FromLabel, r.ToLabel)
	if !ok {
		return out
	}
	for i := 0; i <= n; i++ {
		if p, err := PeriodByLabel(shiftLabel(r.FromLabel, i), closing); err == nil {
			out = append(out, p)
		}
	}
	return out
}

// daysBetween は from〜to の暦日数（両端を含む）。
func daysBetween(from, to string) int {
	f, ok1 := parseDate(from)
	t, ok2 := parseDate(to)
	if !ok1 || !ok2 || t.Before(f) {
		return 0
	}
	return int(t.Sub(f).Hours()/24) + 1
}

// overlapDays は、期間 from〜to のうち在籍していた日の数と、その範囲を返す。
func overlapDays(from, to, hiredOn, retiredOn string) (string, string, int) {
	s, e := from, to
	if hiredOn != "" && hiredOn > s {
		s = hiredOn
	}
	if retiredOn != "" && retiredOn < e {
		e = retiredOn
	}
	if s > e {
		return s, e, 0
	}
	return s, e, daysBetween(s, e)
}

// periodRangeText は期間の説明（「2026/10/1〜2026/12/31（92日）」）。
func periodRangeText(from, to string) string {
	return fmt.Sprintf("%s〜%s（%d日）", jpShortDate(from), jpShortDate(to), daysBetween(from, to))
}
