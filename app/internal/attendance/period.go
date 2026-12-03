package attendance

import (
	"fmt"
	"time"

	"gyomu/app/internal/biz"
	"gyomu/app/internal/timeutil"
)

// Period は勤怠の締めの単位（1 か月）。ラベルは締日を含む月（YYYY-MM）。
//
// 例: 締日が 20 日なら、「2026-09」は 2026-08-21〜2026-09-20。締日が 31（月末）なら暦月。
type Period struct {
	Label string `json:"label"`
	From  string `json:"from"`
	To    string `json:"to"`
}

func periodEnd(y int, m time.Month, closing int) time.Time {
	last := time.Date(y, m+1, 0, 0, 0, 0, 0, time.UTC).Day()
	d := closing
	if d > last {
		d = last
	}
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}

// PeriodByLabel はラベル（YYYY-MM）から期間を求める。
func PeriodByLabel(label string, closing int) (Period, error) {
	t, err := time.Parse("2006-01", label)
	if err != nil || len(label) != 7 {
		return Period{}, biz.InvalidField("period", "月の指定が正しくありません（例: 2026-09）。")
	}
	to := periodEnd(t.Year(), t.Month(), closing)
	from := periodEnd(t.Year(), t.Month()-1, closing).AddDate(0, 0, 1)
	return Period{Label: label, From: from.Format(timeutil.DateLayout), To: to.Format(timeutil.DateLayout)}, nil
}

// PeriodOf は date（YYYY-MM-DD）を含む期間を返す。
func PeriodOf(date string, closing int) Period {
	t, ok := parseDate(date)
	if !ok {
		return Period{}
	}
	p, _ := PeriodByLabel(t.Format("2006-01"), closing)
	if date > p.To {
		n := time.Date(t.Year(), t.Month()+1, 1, 0, 0, 0, 0, time.UTC)
		p, _ = PeriodByLabel(n.Format("2006-01"), closing)
	}
	return p
}

// shiftLabel は YYYY-MM を n か月ずらす。
func shiftLabel(label string, n int) string {
	t, err := time.Parse("2006-01", label)
	if err != nil {
		return label
	}
	return t.AddDate(0, n, 0).Format("2006-01")
}

// PeriodTitle は「2026年9月分（9/1〜9/30）」の形にする。
func PeriodTitle(p Period) string {
	t, err := time.Parse("2006-01", p.Label)
	if err != nil {
		return p.Label
	}
	f, _ := parseDate(p.From)
	to, _ := parseDate(p.To)
	return fmt.Sprintf("%d年%d月分（%s〜%s）", t.Year(), int(t.Month()), f.Format("1/2"), to.Format("1/2"))
}

// agreementYearStart は label を含む 36 協定の対象期間（1 年）の最初の月を返す。
func agreementYearStart(label string, startMonth int) string {
	t, err := time.Parse("2006-01", label)
	if err != nil {
		return label
	}
	y := t.Year()
	if int(t.Month()) < startMonth {
		y--
	}
	return fmt.Sprintf("%04d-%02d", y, startMonth)
}
