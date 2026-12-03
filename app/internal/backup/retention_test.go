package backup_test

// 世代を残す決まり（毎日 7・毎週 4・毎月 3）の選び方と、暦の境目（日本時間の日付・ISO の週・年と月・うるう日・
// 同じ日の複数・作らなかった日）。

import (
	"fmt"
	"sort"
	"strings"
	"testing"
	"time"

	"gyomu/app/internal/backup"
	"gyomu/app/internal/timeutil"
)

func jst(y int, mo time.Month, d, h, mi int) time.Time {
	return time.Date(y, mo, d, h, mi, 0, 0, timeutil.JST)
}

func kept(dec backup.RetentionDecision) []string {
	var out []string
	for n := range dec.Keep {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

func reasons(dec backup.RetentionDecision, name string) string {
	r := append([]string(nil), dec.Keep[name]...)
	sort.Strings(r)
	return strings.Join(r, ",")
}

// 毎日 1 つずつ 120 日分: 毎日は最後の 7 日、毎週は最後の 4 週のそれぞれの最後、毎月は最後の 3 か月のそれぞれの最後を残す。
func TestRetentionDefaultKeepsDailyWeeklyMonthly(t *testing.T) {
	start := jst(2026, 5, 1, 22, 0)
	var items []backup.RetentionItem
	for d := 0; d < 120; d++ { // d119 = 2026-08-28（金）
		items = append(items, backup.RetentionItem{Name: fmt.Sprintf("d%03d", d), At: start.AddDate(0, 0, d)})
	}
	dec := backup.SelectRetention(items, backup.DefaultRetention, timeutil.JST)
	want := []string{"d060", "d091", "d100", "d107", "d113", "d114", "d115", "d116", "d117", "d118", "d119"}
	if got := kept(dec); strings.Join(got, " ") != strings.Join(want, " ") {
		t.Fatalf("残す世代: %v（期待 %v）", got, want)
	}
	for name, r := range map[string]string{
		"d119": "daily,monthly,weekly",     // 8/28: その日・その週（8/24〜8/30）・その月の最後
		"d114": "daily,weekly",             // 8/23（日）: 前の週の最後
		"d107": "weekly", "d100": "weekly", // 8/16・8/9
		"d091": "monthly", "d060": "monthly", // 7/31・6/30
	} {
		if got := reasons(dec, name); got != r {
			t.Errorf("%s の理由: %s（期待 %s）", name, got, r)
		}
	}
	if len(dec.Delete) != 120-len(want) {
		t.Errorf("消す数: %d", len(dec.Delete))
	}
	if dec.Delete[0] != "d000" {
		t.Errorf("消すものは古いものから並べる: %v", dec.Delete[:3])
	}
}

// 同じ日に複数あれば、その日のいちばん新しいものを残す。手動の世代は、毎日で残す日のうちなら残す（夜の自動で消えない）。
func TestRetentionSameDayKeepsNewestAndManual(t *testing.T) {
	items := []backup.RetentionItem{
		{Name: "15-0900", At: jst(2026, 9, 15, 9, 0)},
		{Name: "15-1200-manual", At: jst(2026, 9, 15, 12, 0), Manual: true},
		{Name: "15-2200", At: jst(2026, 9, 15, 22, 0)},
		{Name: "14-2200", At: jst(2026, 9, 14, 22, 0)},
		{Name: "13-1000-manual", At: jst(2026, 9, 13, 10, 0), Manual: true},
		{Name: "13-2200", At: jst(2026, 9, 13, 22, 0)},
	}
	dec := backup.SelectRetention(items, backup.RetentionPolicy{Daily: 2}, timeutil.JST)
	if got := strings.Join(kept(dec), " "); got != "14-2200 15-1200-manual 15-2200" {
		t.Fatalf("残す世代: %s", got)
	}
	if reasons(dec, "15-1200-manual") != "manual" {
		t.Errorf("手動の世代の理由: %s", reasons(dec, "15-1200-manual"))
	}
	// 13 日は毎日で残す日の外（2 日分）なので、手動の世代も消える
	if strings.Join(dec.Delete, " ") != "13-1000-manual 13-2200 15-0900" {
		t.Errorf("消す世代: %v", dec.Delete)
	}
}

// 日・月の境目は、日本時間で決める（UTC で数えると、9 月 30 日 23:30 と 10 月 1 日 00:30 が同じ月になってしまう）。
func TestRetentionUsesCompanyTimezoneForDayAndMonth(t *testing.T) {
	a := time.Date(2026, 9, 30, 14, 30, 0, 0, time.UTC) // 日本時間 9/30 23:30
	b := time.Date(2026, 9, 30, 15, 30, 0, 0, time.UTC) // 日本時間 10/1 00:30
	items := []backup.RetentionItem{{Name: "a", At: a}, {Name: "b", At: b}}
	dec := backup.SelectRetention(items, backup.RetentionPolicy{Daily: 1, Monthly: 2}, timeutil.JST)
	if reasons(dec, "b") != "daily,monthly" || reasons(dec, "a") != "monthly" {
		t.Fatalf("日本時間の月: a=%q b=%q", reasons(dec, "a"), reasons(dec, "b"))
	}
	// 日本時間の日付では別の日
	dec = backup.SelectRetention(items, backup.RetentionPolicy{Daily: 2}, timeutil.JST)
	if len(dec.Delete) != 0 {
		t.Errorf("日本時間では別の日なのに消しました: %v", dec.Delete)
	}
	// UTC を暦にする会社では、同じ日・同じ月
	dec = backup.SelectRetention(items, backup.RetentionPolicy{Daily: 2, Monthly: 2}, time.UTC)
	if strings.Join(dec.Delete, " ") != "a" {
		t.Errorf("UTC の暦: %v", dec.Delete)
	}
}

// 年をまたぐ ISO の週（2026-12-28〜2027-01-03 は 2026 年の第 53 週）は 1 つの週として数える。
func TestRetentionISOWeekAcrossYearBoundary(t *testing.T) {
	if y, w := jst(2027, 1, 3, 22, 0).ISOWeek(); y != 2026 || w != 53 {
		t.Fatalf("前提: 2027-01-03 は %d 年の第 %d 週", y, w)
	}
	items := []backup.RetentionItem{
		{Name: "2026-12-28", At: jst(2026, 12, 28, 22, 0)},
		{Name: "2026-12-31", At: jst(2026, 12, 31, 22, 0)},
		{Name: "2027-01-03", At: jst(2027, 1, 3, 22, 0)},
		{Name: "2027-01-04", At: jst(2027, 1, 4, 22, 0)},
	}
	dec := backup.SelectRetention(items, backup.RetentionPolicy{Daily: 1, Weekly: 2}, timeutil.JST)
	if got := strings.Join(kept(dec), " "); got != "2027-01-03 2027-01-04" {
		t.Fatalf("残す世代: %s", got)
	}
	if reasons(dec, "2027-01-03") != "weekly" {
		t.Errorf("年をまたぐ週の最後: %s", reasons(dec, "2027-01-03"))
	}
	// 毎月では、12 月の最後（12/31）と 1 月の最後が別
	dec = backup.SelectRetention(items, backup.RetentionPolicy{Daily: 1, Monthly: 2}, timeutil.JST)
	if got := strings.Join(kept(dec), " "); got != "2026-12-31 2027-01-04" {
		t.Errorf("年をまたぐ月: %s", got)
	}
}

// うるう日（2028-02-29）はその月の最後の日。月の最後の世代として残す。
func TestRetentionLeapDay(t *testing.T) {
	items := []backup.RetentionItem{
		{Name: "02-28", At: jst(2028, 2, 28, 22, 0)},
		{Name: "02-29", At: jst(2028, 2, 29, 22, 0)},
		{Name: "03-01", At: jst(2028, 3, 1, 22, 0)},
	}
	dec := backup.SelectRetention(items, backup.RetentionPolicy{Daily: 1, Monthly: 2}, timeutil.JST)
	if got := strings.Join(kept(dec), " "); got != "02-29 03-01" {
		t.Fatalf("残す世代: %s", got)
	}
}

// 作らなかった日（PC を止めていた日）は数えない。3 日おきなら、毎日 7 は 7 回分（18 日の幅）。
func TestRetentionSkipsDaysWithoutBackups(t *testing.T) {
	var items []backup.RetentionItem
	for d := 0; d < 60; d += 3 {
		items = append(items, backup.RetentionItem{Name: fmt.Sprintf("d%02d", d), At: jst(2026, 6, 1, 22, 0).AddDate(0, 0, d)})
	}
	dec := backup.SelectRetention(items, backup.RetentionPolicy{Daily: 7}, timeutil.JST)
	if got := strings.Join(kept(dec), " "); got != "d39 d42 d45 d48 d51 d54 d57" {
		t.Fatalf("残す世代: %s", got)
	}
}

// 復元の前の退避は、数えずにいつも残す。戻せることを確かめた、いちばん新しいものは、決まりの外でも残す。
func TestRetentionProtectedAndNewestRestorable(t *testing.T) {
	var items []backup.RetentionItem
	for d := 0; d < 10; d++ {
		items = append(items, backup.RetentionItem{Name: fmt.Sprintf("d%d", d), At: jst(2026, 7, 1, 22, 0).AddDate(0, 0, d), Restorable: d == 2 || d == 1})
	}
	items = append(items, backup.RetentionItem{Name: "pre-restore", At: jst(2026, 7, 9, 23, 0), Protected: true})
	dec := backup.SelectRetention(items, backup.RetentionPolicy{Daily: 3}, timeutil.JST)
	if got := strings.Join(kept(dec), " "); got != "d2 d7 d8 d9 pre-restore" {
		t.Fatalf("残す世代: %s", got)
	}
	if reasons(dec, "pre-restore") != "pre_restore" || reasons(dec, "d2") != "restorable" || reasons(dec, "d9") != "daily" {
		t.Errorf("理由: %q %q %q", reasons(dec, "pre-restore"), reasons(dec, "d2"), reasons(dec, "d9"))
	}
	// 退避が同じ日のいちばん新しいものでも、毎日の枠は退避ではない世代（d8）が使う
	if reasons(dec, "d8") != "daily" {
		t.Errorf("退避が毎日の枠を取りました: %q", reasons(dec, "d8"))
	}
}

func TestRetentionPolicyValidation(t *testing.T) {
	for _, p := range []backup.RetentionPolicy{{0, 4, 3}, {7, -1, 3}, {7, 4, -1}, {91, 0, 0}, {7, 105, 0}, {7, 0, 121}} {
		if p.Validate() == nil {
			t.Errorf("範囲の外を通しました: %+v", p)
		}
	}
	for _, p := range []backup.RetentionPolicy{backup.DefaultRetention, {1, 0, 0}, {90, 104, 120}} {
		if err := p.Validate(); err != nil {
			t.Errorf("範囲の中を断りました: %+v %v", p, err)
		}
	}
	if backup.DefaultRetention.String() != "毎日 7・毎週 4・毎月 3" {
		t.Errorf("既定の書き方: %s", backup.DefaultRetention)
	}
}

// 毎日作り続けて落ち着いたあと、残る世代は 9〜14 個（日・週・月が重なる分だけ少ない）。最新の 7 日はいつも残る。
// 毎週 4・毎月 3 は、今週・今月を含めて数える（restic・Proxmox と同じ）ため、いちばん古い世代は、先々月の最後（29〜62 日前）。
func TestRetentionSteadyStateCount(t *testing.T) {
	for day := 400; day < 800; day++ {
		ages := backup.KeptAgesForTest(backup.DefaultRetention, jst(2026, 1, 5, 22, 0), day, timeutil.JST)
		if len(ages) < 9 || len(ages) > 14 {
			t.Fatalf("%d 日目に残る世代: %d 個 %v", day, len(ages), ages)
		}
		for i := 0; i < 7; i++ {
			if ages[i] != i {
				t.Fatalf("%d 日目: 最新の 7 日がそろっていません %v", day, ages)
			}
		}
		if last := ages[len(ages)-1]; last < 29 || last > 62 {
			t.Fatalf("%d 日目: いちばん古い世代が %d 日前（先々月の最後のはず） %v", day, last, ages)
		}
	}
}
