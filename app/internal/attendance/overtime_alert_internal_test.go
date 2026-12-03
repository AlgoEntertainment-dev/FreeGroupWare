package attendance

import (
	"strings"
	"testing"
)

// 36 協定のお知らせの段階（近づいた・超えた）と文面を確かめる（DB を使わない部分）。

func TestOvertimeAlertLevels(t *testing.T) {
	yes, no := true, false
	m45, y360, sm80, sy720, n6 := 2700, 21600, 4800, 43200, 6
	base := Settings{IrregularSystem: SystemNormal, WarnPercent: 80, AgreementEnabled: &yes,
		AgreementMonthMinutes: &m45, AgreementYearMinutes: &y360}
	special := base
	special.SpecialClause, special.SpecialMonthMinutes, special.SpecialYearMinutes, special.SpecialMonths = true, &sm80, &sy720, &n6
	warn90 := base
	warn90.WarnPercent = 90
	unset, notConcluded, flex := base, base, base
	unset.AgreementEnabled, notConcluded.AgreementEnabled, flex.IrregularSystem = nil, &no, "flex"

	cases := []struct {
		name               string
		st                 Settings
		monthOT, hol, year int
		want               string
	}{
		{"80%未満", base, 2159, 0, 2159, ""},
		{"ちょうど80%", base, 2160, 0, 2160, "month:caution"},
		{"ちょうど上限（超えていない）", base, 2700, 0, 2700, "month:caution"},
		{"上限を超えた", base, 2701, 0, 2701, "month:exceeded"},
		{"年の80%", base, 0, 0, 17280, "year:caution"},
		{"年の上限を超えた", base, 600, 0, 21601, "year:exceeded"},
		{"割合を 90% にした会社", warn90, 2160, 0, 2160, ""},
		{"割合を 90% にした会社（90%）", warn90, 2430, 0, 2430, "month:caution"},
		{"特別条項（月は協定の時間を超え、時間外と休日の合計が特別条項の80%）", special, 2800, 1100, 17300, "month:exceeded special_month:caution"},
		{"特別条項（年は特別条項の時間で数える）", special, 0, 0, 34560, "year:caution"},
		{"36協定が未設定", unset, 4000, 0, 30000, ""},
		{"36協定を結んでいない設定", notConcluded, 4000, 0, 30000, ""},
		{"未対応の労働時間制", flex, 4000, 0, 30000, ""},
	}
	for _, c := range cases {
		var got []string
		for _, a := range overtimeAlerts(c.st, c.monthOT, c.hol, c.year) {
			got = append(got, a.Target+":"+a.Level)
		}
		if s := strings.Join(got, " "); s != c.want {
			t.Errorf("%s: %q（想定 %q）", c.name, s, c.want)
		}
	}
}

func TestOvertimeAlertText(t *testing.T) {
	caution := overtimeAlert{Target: alertMonth, Level: LevelCaution, Limit: 2700, Value: 2160}
	title, body := alertText(caution, 80, "佐藤 花子", "2026-09", "2026-04", true)
	if title != "時間外労働が36協定の月の上限（45時間）の80%に近づいています" ||
		!strings.HasPrefix(body, "2026年9月分の時間外労働は 36時間 です（上限まで あと 9時間）。") {
		t.Errorf("本人への「近づいています」: %q / %q", title, body)
	}
	if title, _ := alertText(caution, 80, "佐藤 花子", "2026-09", "2026-04", false); title != "佐藤 花子 さんの時間外労働が36協定の月の上限（45時間）の80%に近づいています" {
		t.Errorf("管理する人への「近づいています」: %q", title)
	}
	if title, _ := alertText(caution, 100, "佐藤 花子", "2026-09", "2026-04", true); title != "時間外労働が36協定の月の上限（45時間）に達しました" {
		t.Errorf("割合 100%% のとき: %q", title)
	}

	over := overtimeAlert{Target: alertMonth, Level: LevelExceeded, Limit: 2700, Value: 2910}
	title, body = alertText(over, 80, "佐藤 花子", "2026-09", "2026-04", true)
	if title != "時間外労働が36協定の月の上限（45時間）を超えました" || !strings.Contains(body, "48時間30分 です（3時間30分 超えています）。勤務表で") ||
		alertSeverity(over) != "critical" {
		t.Errorf("「超えました」: %q / %q / %s", title, body, alertSeverity(over))
	}
	over.Special = true
	if _, body := alertText(over, 80, "佐藤 花子", "2026-09", "2026-04", true); !strings.Contains(body, "特別条項の範囲内か（時間と回数）をご確認ください") || alertSeverity(over) != "warn" {
		t.Errorf("特別条項がある会社の「超えました」: %q / %s", body, alertSeverity(over))
	}

	year := overtimeAlert{Target: alertYear, Level: LevelCaution, Limit: 21600, Value: 17400}
	if title, body := alertText(year, 80, "佐藤 花子", "2026-09", "2026-04", true); title != "時間外労働が36協定の年の上限（360時間）の80%に近づいています" ||
		!strings.Contains(body, "2026年4月分から2026年9月分までの時間外労働の合計は 290時間 です（上限まで あと 70時間）") {
		t.Errorf("年の上限: %q / %q", title, body)
	}
	sp := overtimeAlert{Target: alertSpecialMonth, Level: LevelCaution, Limit: 4800, Value: 3900, Special: true}
	if title, body := alertText(sp, 80, "佐藤 花子", "2026-09", "2026-04", false); title != "佐藤 花子 さんの時間外労働と休日労働の合計が36協定の特別条項の月の上限（80時間）の80%に近づいています" ||
		!strings.Contains(body, "時間外労働と休日労働の合計は 65時間 です") {
		t.Errorf("特別条項の月の時間: %q / %q", title, body)
	}

	for _, a := range []overtimeAlert{caution, over, year, sp} {
		for _, self := range []bool{true, false} {
			title, body := alertText(a, 80, "佐藤 花子", "2026-09", "2026-04", self)
			if strings.Contains(title+body, "違反") || !strings.Contains(body, "勤怠の記録から計算したもの") {
				t.Errorf("断定している、または根拠がありません: %q / %q", title, body)
			}
		}
	}
}
