package backup

// いま動いているバックアップの作業（画面の「保存中」）。
//
// 同じプロセスの中の作業は、これまでどおり 1 つずつ（opMu）。ここでは、いま何をしているかを覚えて、状態の表示に出すだけ。

import (
	"sync/atomic"

	"gyomu/app/internal/timeutil"
)

// 作業の種類。
const (
	ActivityCreate      = "create"       // バックアップを作っている（画面の「保存中」）
	ActivityTestRestore = "test_restore" // 試しの復元をしている
	ActivityPrepare     = "prepare"      // 復元の準備をしている
	ActivityCopy        = "copy"         // 別の媒体へ写している
)

// Activity は、いま動いている作業。
type Activity struct {
	Kind  string `json:"kind"`
	Label string `json:"label"`
	Since string `json:"since"`
}

// activityHolder は、いまの作業（Manager の中に置く）。
type activityHolder struct{ p atomic.Pointer[Activity] }

// Activity は、いま動いている作業を返す（無ければ nil）。
func (m *Manager) Activity() *Activity {
	a := m.act.p.Load()
	if a == nil {
		return nil
	}
	c := *a
	return &c
}

// track は、作業を始めたことを覚える。戻り値を呼ぶと、終わったことにする。
func (m *Manager) track(kind, label string) func() {
	a := &Activity{Kind: kind, Label: label, Since: timeutil.NowString()}
	prev := m.act.p.Swap(a)
	return func() {
		// 入れ子の作業（復元の準備の中の退避など）は、外の作業に戻す
		m.act.p.CompareAndSwap(a, prev)
	}
}
