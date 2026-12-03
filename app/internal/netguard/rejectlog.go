package netguard

import (
	"sort"
	"sync"
	"time"
)

// 断った理由。
const (
	// ReasonOutside は、許可していない接続元からの接続。
	ReasonOutside = "outside_allowed_ranges"
	// ReasonUnknownHost は、登録していない名前（Host）での接続。
	ReasonUnknownHost = "unknown_host"
	// ReasonLANOff は、管理者が社内 LAN への公開を止めたあとの、親機以外からの接続。
	ReasonLANOff = "lan_off"
)

// Rejection は、最近断った接続（接続元・理由・名前ごとにまとめる）。
type Rejection struct {
	IP      string    `json:"ip"`
	Reason  string    `json:"reason"`
	Host    string    `json:"host,omitempty"`
	Path    string    `json:"path"`
	Count   int       `json:"count"`
	FirstAt time.Time `json:"first_at"`
	LastAt  time.Time `json:"last_at"`
}

const (
	// rejectLogEvery: 同じ接続元・理由は、この間に 1 回だけログに書く（あいだの回数は次の行に添える）
	rejectLogEvery = time.Minute
	// rejectLogPerMinute: 全体でも 1 分にこの行数まで（大量の接続でログがあふれないように）
	rejectLogPerMinute = 30
	// rejectKeep: 覚えておく接続元の数（古いものから忘れる）
	rejectKeep = 200
)

// rejectLog は、断った接続を、回数を絞ってログに書き、画面に出すために最近のものを覚えておく。
type rejectLog struct {
	mu      sync.Mutex
	now     func() time.Time
	logf    func(msg string, args ...any)
	entries map[string]*rejectEntry
	window  time.Time
	lines   int
	dropped int
}

type rejectEntry struct {
	Rejection
	loggedAt time.Time
	quiet    int // 前にログに書いたあと、書かずに数えた回数
}

func newRejectLog(now func() time.Time, logf func(msg string, args ...any)) *rejectLog {
	return &rejectLog{now: now, logf: logf, entries: map[string]*rejectEntry{}}
}

type logLine struct {
	msg  string
	args []any
}

// record は断った接続を 1 件数え、必要ならログに書く。
func (l *rejectLog) record(ip, reason, host, path string) {
	path = cleanText(path, 200)
	var lines []logLine

	l.mu.Lock()
	now := l.now()
	if l.window.IsZero() || now.Sub(l.window) >= time.Minute {
		if l.dropped > 0 {
			lines = append(lines, logLine{"断った接続が多いため、ログへの記録を一部省きました", []any{"omitted", l.dropped}})
		}
		l.window, l.lines, l.dropped = now, 0, 0
	}
	key := reason + "|" + ip + "|" + host
	e := l.entries[key]
	if e == nil {
		if len(l.entries) >= rejectKeep {
			l.forgetOldest()
		}
		e = &rejectEntry{Rejection: Rejection{IP: ip, Reason: reason, Host: host, FirstAt: now}}
		l.entries[key] = e
	}
	e.Count++
	e.LastAt = now
	e.Path = path

	switch {
	case !e.loggedAt.IsZero() && now.Sub(e.loggedAt) < rejectLogEvery:
		e.quiet++
	case l.lines >= rejectLogPerMinute:
		e.quiet++
		l.dropped++
	default:
		l.lines++
		msg := "許可していない接続元からの接続を断りました"
		switch reason {
		case ReasonUnknownHost:
			msg = "登録していない名前（Host）での接続を断りました"
		case ReasonLANOff:
			msg = "社内 LAN への公開を止めているため、親機以外からの接続を断りました"
		}
		args := []any{"ip", ip, "path", path, "reason", reason}
		if host != "" {
			args = append(args, "host", host)
		}
		if e.quiet > 0 {
			args = append(args, "omitted_since_last", e.quiet)
		}
		lines = append(lines, logLine{msg, args})
		e.loggedAt = now
		e.quiet = 0
	}
	l.mu.Unlock()

	for _, ln := range lines {
		l.logf(ln.msg, ln.args...)
	}
}

func (l *rejectLog) forgetOldest() {
	var oldestKey string
	var oldest time.Time
	for k, e := range l.entries {
		if oldestKey == "" || e.LastAt.Before(oldest) {
			oldestKey, oldest = k, e.LastAt
		}
	}
	delete(l.entries, oldestKey)
}

// recent は、最近断った接続を新しい順に最大 n 件返す。
func (l *rejectLog) recent(n int) []Rejection {
	l.mu.Lock()
	out := make([]Rejection, 0, len(l.entries))
	for _, e := range l.entries {
		out = append(out, e.Rejection)
	}
	l.mu.Unlock()
	sort.Slice(out, func(i, j int) bool { return out[i].LastAt.After(out[j].LastAt) })
	if n >= 0 && len(out) > n {
		out = out[:n]
	}
	return out
}
