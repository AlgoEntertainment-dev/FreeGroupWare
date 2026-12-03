package backup

// 保存先がつながり直したら、失敗した自動のバックアップを自動で作り直す見張り。
//
//   - 外付けの媒体が外れていても、業務は止めない（バックアップの失敗は、いつもの仕組みで管理者へ知らせる）
//   - 最後の自動のバックアップが「保存先が見つからない・途中で抜いた・書き込めない」で失敗しているときだけ、保存先を確かめる
//   - 保存先のフォルダがまた見つかり、書けるようになったら（つながり直したら）、自動のバックアップを 1 回作る
//   - 作り直しにも失敗したら、次につながり直すまで試し直さない（同じ失敗の知らせ・書き込みを繰り返さない）
//   - 保存先のフォルダは新しく作らない（抜いた媒体の代わりに、同じドライブの文字の別の媒体へ、勝手に書かないため。
//     2 台を交互に使うときも、前に書いたことのある媒体なら、フォルダがあるので作り直す）

import (
	"context"
	"log/slog"
	"strconv"
	"sync/atomic"
	"time"
)

// runSeq は、この起動のあいだの実行の記録の通し番号（RunRecord.Seq。同じ秒の 2 つの失敗を見分ける）。
var runSeq atomic.Int64

// failureKey は、失敗した実行の記録を見分ける印（通し番号。前の起動の記録で番号が無ければ日時）。
func failureKey(r *RunRecord) string {
	if r.Seq > 0 {
		return "#" + strconv.FormatInt(r.Seq, 10)
	}
	return r.At
}

// ReconnectOptions は、見張りの設定。
type ReconnectOptions struct {
	// Interval は確かめる間隔（0 なら 30 秒）
	Interval time.Duration
	// OnResult は、作り直した結果を受け取る（知らせ・操作履歴。backup package が notify へ依存しないための受け口）
	OnResult func(archive *Archive, err error)
}

// reconnectState は、見張りが覚えていること。
type reconnectState struct {
	// reachable は、前に確かめたとき、保存先に書けたか
	reachable bool
	// handled は、作り直しを試した失敗（failureKey）。同じ失敗では、つながり直すまで試し直さない
	handled string
}

// StartReconnectWatch は見張りを始める。戻り値を呼ぶと止める。
func (m *Manager) StartReconnectWatch(ctx context.Context, o ReconnectOptions) func() {
	ctx, cancel := context.WithCancel(ctx)
	interval := o.Interval
	if interval <= 0 {
		interval = 30 * time.Second
	}
	go func() {
		st := &reconnectState{}
		t := time.NewTicker(interval)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
			m.reconnectTick(ctx, st, o)
		}
	}()
	return cancel
}

// reconnectTick は、見張りの 1 回分（作り直したら true）。
func (m *Manager) reconnectTick(ctx context.Context, st *reconnectState, o ReconnectOptions) bool {
	lr := m.LastRun(ctx)
	if !retryPending(lr) {
		return false
	}
	dir := m.BackupDir()
	reach := destinationReachable(dir)
	prev := st.reachable
	st.reachable = reach
	if !reach {
		return false
	}
	if prev && st.handled == failureKey(lr) {
		return false // この失敗は、つながったまま一度試した（つながり直すまで試し直さない）
	}
	st.handled = failureKey(lr)
	slog.Info("バックアップの保存先がつながったので、失敗した自動のバックアップを作り直します", "dir", dir, "failed_at", lr.At)
	m.markOK(dir)
	m.runAuto(ctx, SchedulerOptions{OnResult: o.OnResult}, "自動（保存先がつながったので作り直し）")
	if after := m.LastRun(ctx); after != nil && !after.OK {
		st.handled = failureKey(after)
	}
	return true
}

// destinationReachable は、保存先のフォルダがあり、書けるか（媒体がつながっているか）。フォルダは新しく作らない。
func destinationReachable(dir string) bool {
	if dir == "" || !dirExists(dir) {
		return false
	}
	return probeDest(dir).OK
}

// RetryableWhenReconnected は、バックアップの失敗 err が、保存先がつながり直したら自動で作り直す種類か
// （媒体が外れた・途中で抜いた・書き込み禁止のスイッチ）。お知らせを重ねないかを決めるのに使う（cmd/gyomu）。
func RetryableWhenReconnected(err error) bool {
	be := AsError(err)
	return be != nil && retryableKind(be.Kind)
}
