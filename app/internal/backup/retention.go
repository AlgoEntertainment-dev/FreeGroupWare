package backup

// 世代を残す決まり。
//
// 既定は「毎日 7・毎週 4・毎月 3」。数え方は restic の keep-daily・keep-weekly・keep-monthly と同じ:
//   - 毎日 n: バックアップのある日を、新しいほうから n 日分。それぞれの日の、いちばん新しい世代を残す（PC を止めていた日は数えない）
//   - 毎週 n: バックアップのある週（月曜から日曜。ISO 8601 の週。年をまたぐ週は 1 つの週）を、新しいほうから n 週分。それぞれの週の、いちばん新しい世代
//   - 毎月 n: バックアップのある月を、新しいほうから n か月分。それぞれの月の、いちばん新しい世代
//   日・週・月の境目は、会社のタイムゾーン（既定は日本時間）で決める。1 つの世代が、日・週・月のいくつかを兼ねることがある
// ほかに、次のものは決まりの外でも消さない:
//   - 復元の前の退避（数えるときにも入れない。いつも残す）
//   - 試しの復元で戻せることを確かめた、いちばん新しい世代（新しいものの試しの復元が続けて失敗しても、戻せる世代を 1 つは残す）
//   - 手動・アプリの更新の前に作った世代のうち、毎日で残す日のもの（同じ日の夜の自動のバックアップがあっても、その日のうちは消さない）

import (
	"fmt"
	"sort"
	"time"

	"gyomu/app/internal/timeutil"
)

// RetentionPolicy は、世代を残す決まり（毎日・毎週・毎月にいくつ残すか）。
type RetentionPolicy struct {
	Daily   int `json:"daily"`
	Weekly  int `json:"weekly"`
	Monthly int `json:"monthly"`
}

// DefaultRetention は、既定の決まり（毎日 7・毎週 4・毎月 3）。
var DefaultRetention = RetentionPolicy{Daily: 7, Weekly: 4, Monthly: 3}

// 決めてよい範囲。
const (
	maxRetentionDaily   = 90
	maxRetentionWeekly  = 104
	maxRetentionMonthly = 120
)

// Validate は、決めてよい範囲かを確かめる（毎日は 1 以上。0 だと、いちばん新しい世代まで消えてしまうため）。
func (p RetentionPolicy) Validate() error {
	switch {
	case p.Daily < 1 || p.Daily > maxRetentionDaily:
		return &Error{Kind: KindInvalid, Message: fmt.Sprintf("毎日残す数は 1〜%d にしてください。", maxRetentionDaily)}
	case p.Weekly < 0 || p.Weekly > maxRetentionWeekly:
		return &Error{Kind: KindInvalid, Message: fmt.Sprintf("毎週残す数は 0〜%d にしてください。", maxRetentionWeekly)}
	case p.Monthly < 0 || p.Monthly > maxRetentionMonthly:
		return &Error{Kind: KindInvalid, Message: fmt.Sprintf("毎月残す数は 0〜%d にしてください。", maxRetentionMonthly)}
	}
	return nil
}

// String は、画面に出す書き方（例: 毎日 7・毎週 4・毎月 3）。
func (p RetentionPolicy) String() string {
	return fmt.Sprintf("毎日 %d・毎週 %d・毎月 %d", p.Daily, p.Weekly, p.Monthly)
}

// 残す理由（RetentionDecision.Keep の値。画面の「残す理由」に出す）。
const (
	KeepDaily      = "daily"
	KeepWeekly     = "weekly"
	KeepMonthly    = "monthly"
	KeepPreRestore = "pre_restore"
	KeepRestorable = "restorable"
	KeepManual     = "manual"
)

// RetentionItem は、決まりに照らす世代 1 つ。
type RetentionItem struct {
	Name string
	At   time.Time
	// Protected は、消さないもの（復元の前の退避）。数えるときにも入れない
	Protected bool
	// Restorable は、試しの復元で戻せることを確かめてあること
	Restorable bool
	// Manual は、手動・アプリの更新の前に作った世代（毎日で残す日のうちなら、同じ日のあとの世代があっても残す）
	Manual bool
}

// RetentionDecision は、決まりに照らした結果。
type RetentionDecision struct {
	// Keep は、残すものの名前 → 理由
	Keep map[string][]string
	// Delete は、消すものの名前（古いものから）
	Delete []string
}

// SelectRetention は、決まりに照らして、残すものと消すものを決める（何度呼んでも同じ結果。いまの時刻には依らない）。
func SelectRetention(items []RetentionItem, p RetentionPolicy, loc *time.Location) RetentionDecision {
	if loc == nil {
		loc = timeutil.JST
	}
	list := append([]RetentionItem(nil), items...)
	sort.SliceStable(list, func(i, j int) bool {
		if !list[i].At.Equal(list[j].At) {
			return list[i].At.After(list[j].At)
		}
		return list[i].Name > list[j].Name
	})
	keep := map[string][]string{}
	add := func(name, why string) { keep[name] = append(keep[name], why) }
	bucket := func(n int, why string, key func(time.Time) string) map[string]bool {
		picked := map[string]bool{}
		if n <= 0 {
			return picked
		}
		last, count := "", 0
		for _, it := range list {
			if it.Protected {
				continue
			}
			k := key(it.At.In(loc))
			if k == last {
				continue
			}
			last = k
			count++
			picked[k] = true
			add(it.Name, why)
			if count >= n {
				break
			}
		}
		return picked
	}
	dayKey := func(t time.Time) string { return t.Format("2006-01-02") }
	days := bucket(p.Daily, KeepDaily, dayKey)
	// 手動・アプリの更新の前の世代は、毎日で残す日のうちなら、同じ日のあとの世代（夜の自動など）があっても残す
	// （危ない操作の前に取った手動の世代が、その日の夜の自動のバックアップで消えないように）
	for _, it := range list {
		if it.Manual && !it.Protected && days[dayKey(it.At.In(loc))] {
			if _, ok := keep[it.Name]; !ok {
				add(it.Name, KeepManual)
			}
		}
	}
	bucket(p.Weekly, KeepWeekly, func(t time.Time) string {
		y, w := t.ISOWeek()
		return fmt.Sprintf("%04d-W%02d", y, w)
	})
	bucket(p.Monthly, KeepMonthly, func(t time.Time) string { return t.Format("2006-01") })
	for _, it := range list {
		if it.Protected {
			add(it.Name, KeepPreRestore)
		}
	}
	for _, it := range list {
		if it.Restorable && !it.Protected {
			if _, ok := keep[it.Name]; !ok {
				add(it.Name, KeepRestorable)
			}
			break
		}
	}
	d := RetentionDecision{Keep: keep}
	for i := len(list) - 1; i >= 0; i-- {
		if _, ok := keep[list[i].Name]; !ok {
			d.Delete = append(d.Delete, list[i].Name)
		}
	}
	return d
}

// keptAgesAfter は、毎日 1 回（会社の時刻で hour 時）作り、そのたびに決まりに照らして消したとき、day 日目（はじめが 0 日目）の
// バックアップのあとに残っている世代の古さ（日。新しいものから）を返す。容量の見積もり（capacity.go）に使う。
func keptAgesAfter(p RetentionPolicy, start time.Time, day int, loc *time.Location) []int {
	if loc == nil {
		loc = timeutil.JST
	}
	items := make([]RetentionItem, 0, day+1)
	for d := 0; d <= day; d++ {
		items = append(items, RetentionItem{Name: fmt.Sprintf("d%05d", d), At: start.AddDate(0, 0, d)})
	}
	// 消したものは戻らない。消したあとの一覧に照らしても、すべての一覧に照らしても、残るものは同じ（新しい世代は新しい日・週・月に入るため）
	dec := SelectRetention(items, p, loc)
	var ages []int
	for d := day; d >= 0; d-- {
		if _, ok := dec.Keep[fmt.Sprintf("d%05d", d)]; ok {
			ages = append(ages, day-d)
		}
	}
	return ages
}
