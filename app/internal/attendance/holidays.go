package attendance

import "sort"

// NationalHoliday は国民の祝日と休日（内閣府の公表による）。
type NationalHoliday struct {
	Day  string `json:"day"`
	Name string `json:"name"`
}

// HolidaySource は祝日の一覧の出典と確認日。
//
// 祝日は法律（国民の祝日に関する法律）で決まり、春分の日・秋分の日は前年の 2 月に官報で公表される。
// ここに無い年は、出典で確かめてから追加する（推測で登録しない）。
// 「休日」は同法 第3条第2項（振替休日）・第3項（国民の休日）による休日。
const HolidaySource = "内閣府「国民の祝日について」https://www8.cao.go.jp/chosei/shukujitsu/gaiyou.html（2026-09-10 確認）"

var nationalHolidays = []NationalHoliday{
	{"2026-01-01", "元日"},
	{"2026-01-12", "成人の日"},
	{"2026-02-11", "建国記念の日"},
	{"2026-02-23", "天皇誕生日"},
	{"2026-03-20", "春分の日"},
	{"2026-04-29", "昭和の日"},
	{"2026-05-03", "憲法記念日"},
	{"2026-05-04", "みどりの日"},
	{"2026-05-05", "こどもの日"},
	{"2026-05-06", "休日（振替休日）"},
	{"2026-07-20", "海の日"},
	{"2026-08-11", "山の日"},
	{"2026-09-21", "敬老の日"},
	{"2026-09-22", "休日（国民の休日）"},
	{"2026-09-23", "秋分の日"},
	{"2026-10-12", "スポーツの日"},
	{"2026-11-03", "文化の日"},
	{"2026-11-23", "勤労感謝の日"},

	{"2027-01-01", "元日"},
	{"2027-01-11", "成人の日"},
	{"2027-02-11", "建国記念の日"},
	{"2027-02-23", "天皇誕生日"},
	{"2027-03-21", "春分の日"},
	{"2027-03-22", "休日（振替休日）"},
	{"2027-04-29", "昭和の日"},
	{"2027-05-03", "憲法記念日"},
	{"2027-05-04", "みどりの日"},
	{"2027-05-05", "こどもの日"},
	{"2027-07-19", "海の日"},
	{"2027-08-11", "山の日"},
	{"2027-09-20", "敬老の日"},
	{"2027-09-23", "秋分の日"},
	{"2027-10-11", "スポーツの日"},
	{"2027-11-03", "文化の日"},
	{"2027-11-23", "勤労感謝の日"},
}

// NationalHolidays は year の祝日を返す（収録していない年は空）。
func NationalHolidays(year int) []NationalHoliday {
	prefix := itoa4(year) + "-"
	out := []NationalHoliday{}
	for _, h := range nationalHolidays {
		if len(h.Day) >= 5 && h.Day[:5] == prefix {
			out = append(out, h)
		}
	}
	return out
}

// HolidayYears は祝日を収録している年を返す。
func HolidayYears() []int {
	seen := map[int]bool{}
	var out []int
	for _, h := range nationalHolidays {
		y := 0
		for _, c := range h.Day[:4] {
			y = y*10 + int(c-'0')
		}
		if !seen[y] {
			seen[y] = true
			out = append(out, y)
		}
	}
	sort.Ints(out)
	return out
}

func itoa4(n int) string {
	b := []byte{'0', '0', '0', '0'}
	for i := 3; i >= 0 && n > 0; i-- {
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b)
}
