package leave

import "testing"

// 付与の日は雇入れの日の 6 か月後の応当日。応当日が無い月は翌月 1 日（民法第143条の考え方）。
func TestDueDatesAndExpiry(t *testing.T) {
	cases := []struct {
		hired string
		k     int
		want  string
	}{
		{"2026-04-01", 0, "2026-10-01"}, {"2026-04-01", 1, "2027-10-01"},
		{"2025-08-31", 0, "2026-03-01"}, {"2023-08-29", 0, "2024-02-29"}, {"2023-08-29", 1, "2025-03-01"},
		{"2024-03-01", 2, "2026-09-01"},
	}
	for _, c := range cases {
		if got := dueDate(c.hired, c.k); got != c.want {
			t.Errorf("雇入れ %s の %d 回目の付与の日 = %s（想定 %s）", c.hired, c.k+1, got, c.want)
		}
	}
	if got := expiryFor("2026-10-01", 2); got != "2028-09-30" {
		t.Errorf("2年の期限 = %s", got)
	}
	if got := expiryFor("2024-02-29", 2); got != "2026-02-28" {
		t.Errorf("うるう日の付与の期限 = %s", got)
	}
	for milli, want := range map[int]string{1500: "1.5日", 10000: "10日", 500: "0.5日", 0: "0日"} {
		if got := DaysText(milli); got != want {
			t.Errorf("DaysText(%d) = %s（想定 %s）", milli, got, want)
		}
	}
}

// 取得は、その日に使える付与のうち古いものから割り当てる。期限の過ぎた付与は使わない。
func TestAllocateOldestFirst(t *testing.T) {
	a := &grantState{id: 1, grantedOn: "2024-10-01", expiresOn: "2026-09-30", remaining: 1000}
	b := &grantState{id: 2, grantedOn: "2025-10-01", expiresOn: "2027-09-30", remaining: 10000}
	allocs, ok := allocate([]*grantState{a, b}, []dayAlloc{{"2026-09-29", 1000}, {"2026-09-30", 500}, {"2026-10-01", 1000}})
	if !ok || len(allocs) != 3 {
		t.Fatalf("割り当てに失敗しました: %+v", allocs)
	}
	want := []allocation{{1, "2026-09-29", 1000}, {2, "2026-09-30", 500}, {2, "2026-10-01", 1000}}
	for i, w := range want {
		if allocs[i] != w {
			t.Errorf("%d 件目: %+v（想定 %+v）", i+1, allocs[i], w)
		}
	}
	if b.remaining != 8500 {
		t.Errorf("新しい付与の残り = %d", b.remaining)
	}
	c := &grantState{id: 3, grantedOn: "2024-10-01", expiresOn: "2026-09-30", remaining: 5000}
	if _, ok := allocate([]*grantState{c}, []dayAlloc{{"2026-10-01", 1000}}); ok {
		t.Error("期限の過ぎた付与から割り当てました")
	}
}
