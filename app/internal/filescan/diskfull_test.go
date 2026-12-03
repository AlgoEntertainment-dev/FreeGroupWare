package filescan

import (
	"errors"
	"os"
	"testing"
)

// 書き込みの途中の容量不足は ErrNoSpace で断り、何も残さない（ファイルの判定ではないため記録しない）。
// 実際のディスクを埋めずに、書き込みの失敗を差し替えて確かめる（破棄できる一時フォルダだけを使う）。
func TestDiskFullWhileWriting(t *testing.T) {
	dir := t.TempDir()
	in := New(Options{Dir: dir, Scanner: &fakeScanner{}})
	in.create = func(p string) (tempFile, error) {
		f, err := os.OpenFile(p, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		return failingWrites{File: f, err: diskFullErrForTest()}, err
	}
	if _, err := receivePDF(in); !errors.Is(err, ErrNoSpace) {
		t.Errorf("書き込みの途中の容量不足: %v", err)
	}
	emptyDir(t, dir)
}
