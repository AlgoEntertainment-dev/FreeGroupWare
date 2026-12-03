package auth

// ログインの試みの速さの決まり。
//
// アカウントごとのロック（ログイン ID ごと 5 回 / 15 分）とは別に、短い時間に集まりすぎた試みを断る。
// Argon2id の確かめは 1 回あたり 64MiB と数十 ms を使うため、山のような試みは親機の力を食い尽くす。
//
//	決め
//	  - 断るのは「短いあいだ」だけ（Retry-After は最大でも 1 分）。IP でアカウントをロックしない
//	  - 数えるのは失敗だけ。ログインできた試みは減らさない（ふつうに使っている人は当たらない）
//	  - 接続元は丸めた形（IPv4 /24・IPv6 /48）で数える。中継や NAT の後ろで全員が同じ接続元に見えるときも、
//	    当たるのは「1 分に 30 回の失敗が起きているあいだ」だけで、そのあとすぐにやり直せる
//	  - 会社全体の上限も置く（親機の力を守るため）

import (
	"sync"
	"time"

	"gyomu/app/internal/timeutil"
)

// 既定の決め。
const (
	// LimitWindow は、数える長さ。
	LimitWindow = time.Minute
	// LimitPerSource は、1 つの接続元が、その長さのあいだに失敗してよい回数。
	LimitPerSource = 30
	// LimitGlobal は、会社全体で、その長さのあいだに失敗してよい回数。
	LimitGlobal = 200
	// limitSources は、覚えておく接続元の数の上限（記憶を食わせないため）。
	limitSources = 2048
)

// LoginLimiter は、ログインの失敗の多すぎる山を、短いあいだだけ断る。
//
// 記憶の中だけで数える（データベースへ書かない。アプリを入れ直せば消える）。
type LoginLimiter struct {
	mu      sync.Mutex
	window  time.Duration
	perSrc  int
	global  int
	sources map[string]*limitEntry
	total   limitEntry
}

type limitEntry struct {
	count   int
	resetAt time.Time
}

// NewLoginLimiter は、既定の決めで作る。
func NewLoginLimiter() *LoginLimiter {
	return &LoginLimiter{
		window: LimitWindow, perSrc: LimitPerSource, global: LimitGlobal,
		sources: map[string]*limitEntry{},
	}
}

// Configure は、決めを変える（試験のため）。
func (l *LoginLimiter) Configure(window time.Duration, perSource, global int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if window > 0 {
		l.window = window
	}
	if perSource > 0 {
		l.perSrc = perSource
	}
	if global > 0 {
		l.global = global
	}
	l.sources = map[string]*limitEntry{}
	l.total = limitEntry{}
}

// Allow は、いまその接続元からのログインを受け付けてよいかを返す。
// 受け付けないときは、待ってもらう長さも返す。
func (l *LoginLimiter) Allow(ip string) (bool, time.Duration) {
	if l == nil {
		return true, 0
	}
	now := timeutil.Now()
	l.mu.Lock()
	defer l.mu.Unlock()

	if l.total.blocked(now, l.global) {
		return false, l.total.resetAt.Sub(now)
	}
	e, ok := l.sources[SourceNet(ip)]
	if !ok {
		return true, 0
	}
	if e.blocked(now, l.perSrc) {
		return false, e.resetAt.Sub(now)
	}
	return true, 0
}

// Fail は、失敗を 1 つ数える（ログインできた試みは数えない）。
func (l *LoginLimiter) Fail(ip string) {
	if l == nil {
		return
	}
	now := timeutil.Now()
	l.mu.Lock()
	defer l.mu.Unlock()

	l.total.add(now, l.window)
	key := SourceNet(ip)
	e, ok := l.sources[key]
	if !ok {
		if len(l.sources) >= limitSources {
			l.evict(now)
		}
		e = &limitEntry{}
		l.sources[key] = e
	}
	e.add(now, l.window)
}

// evict は、数え終わった接続元を忘れる（全部終わっていなければ、いちばん古いものを 1 つ忘れる）。
func (l *LoginLimiter) evict(now time.Time) {
	var oldestKey string
	var oldest time.Time
	for k, e := range l.sources {
		if now.After(e.resetAt) {
			delete(l.sources, k)
			continue
		}
		if oldestKey == "" || e.resetAt.Before(oldest) {
			oldestKey, oldest = k, e.resetAt
		}
	}
	if len(l.sources) >= limitSources && oldestKey != "" {
		delete(l.sources, oldestKey)
	}
}

func (e *limitEntry) add(now time.Time, window time.Duration) {
	if now.After(e.resetAt) {
		e.count, e.resetAt = 0, now.Add(window)
	}
	e.count++
}

func (e *limitEntry) blocked(now time.Time, limit int) bool {
	if now.After(e.resetAt) {
		return false
	}
	return e.count >= limit
}
