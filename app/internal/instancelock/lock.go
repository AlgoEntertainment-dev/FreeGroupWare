// Package instancelock は、同じ会社のデータの置き場で、アプリが二重に起動しないようにする鍵。
//
// 置き場の中に 1 つだけ鍵のファイル（gyomu.lock）を作り、OS の仕組みで**専用の鍵**をかける。
// 鍵はプロセスが終われば（強制終了・停電でも）OS が必ず外すので、消し忘れで起動できなくなることはない。
//
// 起きたこと（2026-09-17）: 同じ台で、同じ実行ファイルをもう 1 つ起動してしまい、
// 別の置き場を作ったうえ、待受の口まで掴んだ。二重起動そのものを断てるようにする。
package instancelock

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// Name は、置き場の中の鍵のファイルの名前。
const Name = "gyomu.lock"

// ErrBusy は、同じ置き場で、ほかのアプリがすでに動いていること。
var ErrBusy = errors.New("同じ業務データの置き場で、アプリがすでに動いています")

// Lock は、かけた鍵。
type Lock struct {
	f    *os.File
	path string
}

// Acquire は、置き場 dir の鍵をかける。ほかが動いていれば ErrBusy を返す（待たない）。
func Acquire(dir string) (*Lock, error) {
	path := filepath.Join(dir, Name)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("鍵のファイルを作れません（%s）: %w", path, err)
	}
	if err := lockFile(f); err != nil {
		f.Close()
		if errors.Is(err, ErrBusy) {
			return nil, fmt.Errorf("%w（%s）。先に動いているほうを止めてから、もう一度起動してください", ErrBusy, dir)
		}
		return nil, err
	}
	// だれが持っているかを控える（人が見るためだけ。鍵そのものは OS の仕組み）
	f.Truncate(0)
	f.Seek(0, 0)
	fmt.Fprintf(f, "pid=%d\n", os.Getpid())
	return &Lock{f: f, path: path}, nil
}

// Release は、鍵を外す（ファイルは残す。次の起動が同じファイルを使う）。
func (l *Lock) Release() {
	if l == nil || l.f == nil {
		return
	}
	unlockFile(l.f)
	l.f.Close()
	l.f = nil
}
