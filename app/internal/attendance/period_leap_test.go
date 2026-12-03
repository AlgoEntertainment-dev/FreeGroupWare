package attendance

import "testing"

// うるう年の 2 月と、29・30 日締め（2 月に無い日を締日にした会社）の期間。
// 2 月に締日が無いときは月末で締め、次の月は 3/1 から始まる（日が抜けたり重なったりしない）。
func TestPeriodsAroundLeapFebruary(t *testing.T) {
	byLabel := []struct {
		label    string
		closing  int
		from, to string
	}{
		{"2028-02", 29, "2028-01-30", "2028-02-29"},
		{"2028-03", 29, "2028-03-01", "2028-03-29"},
		{"2027-02", 29, "2027-01-30", "2027-02-28"},
		{"2027-03", 29, "2027-03-01", "2027-03-29"},
		{"2028-02", 30, "2028-01-31", "2028-02-29"},
		{"2028-03", 30, "2028-03-01", "2028-03-30"},
		{"2028-03", 20, "2028-02-21", "2028-03-20"},
		{"2029-02", 31, "2029-02-01", "2029-02-28"},
		{"2027-01", 31, "2027-01-01", "2027-01-31"},
	}
	for _, c := range byLabel {
		p, err := PeriodByLabel(c.label, c.closing)
		if err != nil || p.From != c.from || p.To != c.to {
			t.Errorf("%s（締日 %d）: %s〜%s（想定 %s〜%s） %v", c.label, c.closing, p.From, p.To, c.from, c.to, err)
		}
	}
	of := []struct {
		date    string
		closing int
		label   string
	}{
		{"2028-02-29", 31, "2028-02"}, {"2028-02-29", 29, "2028-02"}, {"2028-02-29", 20, "2028-03"},
		{"2028-03-01", 29, "2028-03"}, {"2027-02-28", 29, "2027-02"}, {"2027-03-01", 29, "2027-03"},
		{"2027-01-30", 29, "2027-02"}, {"2028-01-31", 30, "2028-02"},
		{"2026-12-31", 31, "2026-12"}, {"2027-01-01", 31, "2027-01"}, {"2026-12-21", 20, "2027-01"},
	}
	for _, c := range of {
		if got := PeriodOf(c.date, c.closing).Label; got != c.label {
			t.Errorf("%s（締日 %d）の月 = %s（想定 %s）", c.date, c.closing, got, c.label)
		}
	}
	// 締日ごとに、続く 2 つの期間のあいだに日の抜けも重なりも無い（2027〜2029 の 2 月前後）
	for _, closing := range []int{20, 28, 29, 30, 31} {
		for _, pair := range [][2]string{{"2027-02", "2027-03"}, {"2028-01", "2028-02"}, {"2028-02", "2028-03"}, {"2029-02", "2029-03"}} {
			a, _ := PeriodByLabel(pair[0], closing)
			b, _ := PeriodByLabel(pair[1], closing)
			if addDays(a.To, 1) != b.From {
				t.Errorf("締日 %d: %s（〜%s）の次の %s が %s から始まります", closing, pair[0], a.To, pair[1], b.From)
			}
		}
	}
}
