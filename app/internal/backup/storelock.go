package backup

// 世代の置き場の鍵（ロック）。
//
// 作る・写す・読む（確かめ・試しの復元・復元の準備）は「共有」、使っていない塊の片付け（掃除）は「専用」。
// 自分の印（locks/<種類>-<s か x>-<乱数>.json）を先に置いてから、ほかの印を見る。両方がほぼ同時に来ても、
// あとから見たほうが相手の印に気づいて退く（少なくとも片方は気づく）。掃除は待たずに次の回へ回し、作る・読むは少し待つ。
// 印は 1 分ごとに更新日時を新しくする。10 分より古い印と、同じ PC で動いていないプロセスの印は、止まった作業の残りとして片付ける。
// 同じプロセスの中の作業は、ふだんは Manager の opMu で 1 つずつにしている（この印は、別のプロセス・別の Manager との間の守り）。

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"gyomu/app/internal/timeutil"
)

const (
	storeLockDir     = "locks"
	lockRefreshEvery = time.Minute
)

// lockStaleAfter は、更新の止まった印を残りとみなすまでの時間（試験で縮める）。
var lockStaleAfter = 10 * time.Minute

// lockRecord は、印の中身。
type lockRecord struct {
	Kind      string `json:"kind"`
	Exclusive bool   `json:"exclusive"`
	Host      string `json:"host"`
	PID       int    `json:"pid"`
	Started   string `json:"started"`
}

// storeLock は、置いた印。
type storeLock struct {
	path string
	stop chan struct{}
	done chan struct{}
	once sync.Once
}

// busyError は、ほかの作業が同じ置き場で動いているため、始められなかったこと。
func busyError() *Error {
	return &Error{Kind: KindBusy,
		Message: "ほかのバックアップの作業（作る・写す・片付ける）が、同じ保存先で動いています。",
		Remedy:  "しばらく待ってから、もう一度お試しください。"}
}

// acquire は、置き場に印を置く（exclusive は専用）。ぶつかる印があれば wait のあいだ待ち、それでもだめなら KindBusy の誤りを返す。
func (s *genStore) acquire(ctx context.Context, kind string, exclusive bool, wait time.Duration) (*storeLock, error) {
	dir := filepath.Join(s.root, storeLockDir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	host, _ := os.Hostname()
	raw, err := json.Marshal(lockRecord{Kind: kind, Exclusive: exclusive, Host: host, PID: os.Getpid(), Started: timeutil.NowString()})
	if err != nil {
		return nil, err
	}
	mode := "s"
	if exclusive {
		mode = "x"
	}
	deadline := time.Now().Add(wait)
	for {
		path := filepath.Join(dir, kind+"-"+mode+"-"+randomHex(6)+".json")
		if err := writeNewFile(path, raw); err != nil {
			return nil, err
		}
		if !lockConflict(dir, filepath.Base(path), exclusive, host) {
			l := &storeLock{path: path, stop: make(chan struct{}), done: make(chan struct{})}
			go l.refresh()
			return l, nil
		}
		_ = os.Remove(path)
		if !time.Now().Before(deadline) {
			return nil, busyError()
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
}

// lockConflict は、自分の印（own）とぶつかる、生きている印があるかを返す（読めなければ、ぶつかるとみなす。安全の側）。
func lockConflict(dir, own string, exclusive bool, host string) bool {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return true
	}
	for _, e := range entries {
		n := e.Name()
		if n == own || e.IsDir() || !strings.HasSuffix(n, ".json") {
			continue
		}
		p := filepath.Join(dir, n)
		if lockIsStale(p, host) {
			_ = os.Remove(p)
			continue
		}
		if exclusive || strings.Contains(n, "-x-") {
			return true
		}
	}
	return false
}

// lockIsStale は、印が止まった作業の残りか（更新が 10 分より前・同じ PC で動いていないプロセスの印）。
func lockIsStale(p, host string) bool {
	st, err := os.Stat(p)
	if err != nil {
		return true // もう無い
	}
	if time.Since(st.ModTime()) > lockStaleAfter {
		return true
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		return false
	}
	var r lockRecord
	if json.Unmarshal(raw, &r) != nil {
		return false // 書いている途中かもしれない（生きているものとみなす）
	}
	return r.Host == host && r.PID > 0 && r.PID != os.Getpid() && !processAlive(r.PID)
}

// refresh は、印の更新日時を 1 分ごとに新しくする（長い作業の印を、残りと間違えないため）。
func (l *storeLock) refresh() {
	defer close(l.done)
	t := time.NewTicker(lockRefreshEvery)
	defer t.Stop()
	for {
		select {
		case <-l.stop:
			return
		case <-t.C:
			now := time.Now()
			_ = os.Chtimes(l.path, now, now)
		}
	}
}

// release は、印を片付ける（何度呼んでもよい）。
func (l *storeLock) release() {
	if l == nil {
		return
	}
	l.once.Do(func() {
		close(l.stop)
		<-l.done
		_ = os.Remove(l.path)
	})
}

// writeNewFile は、新しいファイルを作って書く（同じ名前があれば誤り）。
func writeNewFile(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, werr := f.Write(data)
	cerr := f.Close()
	if werr != nil {
		_ = os.Remove(path)
		return werr
	}
	return cerr
}
