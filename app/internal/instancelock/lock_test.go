package instancelock_test

// 同じ置き場では、アプリが二重に起動できないこと。

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"gyomu/app/internal/instancelock"
)

func TestSecondAcquireIsRefused(t *testing.T) {
	dir := t.TempDir()
	first, err := instancelock.Acquire(dir)
	if err != nil {
		t.Fatalf("1 つめが鍵を取れません: %v", err)
	}
	if _, err := instancelock.Acquire(dir); err == nil {
		t.Fatal("2 つめも鍵を取れてしまいました（二重起動を止められていません）")
	} else if !errors.Is(err, instancelock.ErrBusy) {
		t.Fatalf("断り方が違います: %v", err)
	}
	// 1 つめが終われば、次が起動できる
	first.Release()
	second, err := instancelock.Acquire(dir)
	if err != nil {
		t.Fatalf("1 つめのあとに起動できません: %v", err)
	}
	second.Release()
}

func TestDifferentPlacesDoNotBlockEachOther(t *testing.T) {
	a, b := t.TempDir(), t.TempDir()
	la, err := instancelock.Acquire(a)
	if err != nil {
		t.Fatal(err)
	}
	defer la.Release()
	lb, err := instancelock.Acquire(b)
	if err != nil {
		t.Fatalf("別の会社の置き場なのに断られました: %v", err)
	}
	defer lb.Release()
}

func TestLockFileStaysAfterRelease(t *testing.T) {
	dir := t.TempDir()
	l, err := instancelock.Acquire(dir)
	if err != nil {
		t.Fatal(err)
	}
	l.Release()
	if _, err := os.Stat(filepath.Join(dir, instancelock.Name)); err != nil {
		t.Fatalf("鍵のファイルが消えています: %v", err)
	}
}
