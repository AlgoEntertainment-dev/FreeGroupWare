package trash

import (
	"errors"
	"sync/atomic"
	"testing"
)

// テストのときだけ使える入口（go test が作った実行ファイルの中だけ。testing.Testing）。配布物で呼ばれたら止まる。

// failAfter は、1 回の処理で n 件を消したあと、次の件の取引の途中（行を消したあと・確定の前）で止める（-1 は使わない）。
var failAfter atomic.Int64

func init() { failAfter.Store(-1) }

// errInjectedFailure は、試験で起こす途中の停止。
var errInjectedFailure = errors.New("試験のための途中の停止")

// SetFailAfterForTest は、完全削除の処理を、n 件を消したあとの件の取引の途中で止める（テストの終わりに元へ戻す）。
func SetFailAfterForTest(t testing.TB, n int) {
	t.Helper()
	mustBeTest()
	failAfter.Store(int64(n))
	t.Cleanup(func() { failAfter.Store(-1) })
}

// ClearFailAfterForTest は、途中の停止をやめる（同じ処理 ID で続きから消す試験で使う）。
func ClearFailAfterForTest(t testing.TB) {
	t.Helper()
	mustBeTest()
	failAfter.Store(-1)
}

func mustBeTest() {
	if !testing.Testing() {
		panic("trash: テスト用の入口は、テストの中でだけ使えます")
	}
}
