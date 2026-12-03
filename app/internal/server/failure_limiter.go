package server

// 失敗の回数の数え方（招待の参加の口など。送信元ごとと全体）。
//
// 送信元ごと（IPv6 は /64 ごと）に数え、1 つの送信元が失敗を重ねても、ほかの送信元は止めない。
// 全体の上限は、それよりずっと大きくし、多くの送信元からの総当たりだけを止める。

import (
	"net/netip"
	"sync"
	"time"
)

// maxLimiterKeys は、送信元ごとの数を持つ数の目安（超えたら、窓を過ぎた送信元を片付ける。送信元を変え続ける要求でメモリーを使い切らせない）。
const maxLimiterKeys = 4096

// failureLimiter は、失敗の回数を、送信元ごとと全体で、決まった長さの窓（窓の中の失敗の時刻）で数える。
// 覚える時刻は、上限の数まで（送信元ごとは perKey 個・全体は total 個。上限に達したかが分かればよいため）。
type failureLimiter struct {
	mu     sync.Mutex
	perKey int
	total  int
	window time.Duration
	now    func() time.Time
	keys   map[string][]time.Time
	all    []time.Time
}

func newFailureLimiter(perKey, total int, window time.Duration) *failureLimiter {
	return &failureLimiter{perKey: perKey, total: total, window: window, now: time.Now, keys: map[string][]time.Time{}}
}

func pruneTimes(list []time.Time, cut time.Time) []time.Time {
	i := 0
	for i < len(list) && !list[i].After(cut) {
		i++
	}
	return list[i:]
}

// keepLast は、list の後ろの n 個だけを残す。
func keepLast(list []time.Time, n int) []time.Time {
	if len(list) > n {
		return append([]time.Time(nil), list[len(list)-n:]...)
	}
	return list
}

// allowClient は、送信元 key の要求を受け付けるか（窓の中の、その送信元の失敗が perKey 未満）。上限を超えた送信元は、正しい番号でも断る
// （1 つの送信元からの総当たりを止めるため）。
func (l *failureLimiter) allowClient(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	cut := l.now().Add(-l.window)
	ks := pruneTimes(l.keys[key], cut)
	if len(ks) == 0 {
		delete(l.keys, key)
	} else {
		l.keys[key] = ks
	}
	return len(ks) < l.perKey
}

// allowTotal は、窓の中の全体の失敗が total 未満か。
func (l *failureLimiter) allowTotal() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.all = pruneTimes(l.all, l.now().Add(-l.window))
	return len(l.all) < l.total
}

// fail は、送信元 key の失敗を 1 回数える。
func (l *failureLimiter) fail(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	if len(l.keys) >= maxLimiterKeys {
		cut := now.Add(-l.window)
		for k, list := range l.keys {
			if list = pruneTimes(list, cut); len(list) == 0 {
				delete(l.keys, k)
			} else {
				l.keys[k] = list
			}
		}
	}
	l.keys[key] = keepLast(append(l.keys[key], now), l.perKey)
	l.all = keepLast(append(l.all, now), l.total)
}

// limitKey は、送信元の IP を数える単位にする（IPv4 はそのまま・IPv6 は /64 ごと。読めない値はそのまま）。
func limitKey(ip string) string {
	a, err := netip.ParseAddr(ip)
	if err != nil {
		return ip
	}
	a = a.Unmap()
	if a.Is4() {
		return a.String()
	}
	p, err := a.WithZone("").Prefix(64)
	if err != nil {
		return a.String()
	}
	return p.String()
}
