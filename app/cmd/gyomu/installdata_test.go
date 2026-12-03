package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gyomu/app/internal/config"
)

// インストーラの「会社のデータの保存場所」の画面が使う指示（-check-data-dir・-set-data-dir）を、
// はじめての起動の画面と同じ決まりで確かめる: 空・無いフォルダは使える・ほかのものが入ったフォルダは断る・
// 前の業務データは引き継げる（引き継ぐと言わなければ断る）・もう決まっていれば変えない。

func TestCheckDataDirFollowsFirstRunRules(t *testing.T) {
	ls := testLocStore(t)
	base := t.TempDir()

	if v := checkDataDir(ls, filepath.Join(base, "new"), fakeDrive{}); v.code != exitDataDirOK {
		t.Fatalf("無いフォルダは使えるはず: %+v", v)
	}
	if _, err := os.Stat(filepath.Join(base, "new")); !os.IsNotExist(err) {
		t.Fatalf("確かめだけでフォルダを残してはいけない: %v", err)
	}

	busy := filepath.Join(base, "busy")
	if err := os.MkdirAll(busy, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(busy, "memo.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if v := checkDataDir(ls, busy, fakeDrive{}); v.code != exitDataDirBad || !strings.Contains(v.message, "空ではない") {
		t.Fatalf("ほかのものが入ったフォルダは断るはず: %+v", v)
	}
	if v := checkDataDir(ls, "", fakeDrive{}); v.code != exitDataDirBad {
		t.Fatalf("空の入力は断るはず: %+v", v)
	}
	if v := checkDataDir(ls, `\\server\share\data`, fakeDrive{}); v.code != exitDataDirBad {
		t.Fatalf("ネットワークの場所は断るはず: %+v", v)
	}

	// 前に使っていた業務データ（目印とデータベースがそろったもの）
	prev := filepath.Join(base, "prev")
	makePreviousData(t, prev)
	if v := checkDataDir(ls, prev, fakeDrive{}); v.code != exitDataDirExisting {
		t.Fatalf("前の業務データは引き継げると答えるはず: %+v", v)
	}
}

func TestSetDataDirCreatesLocationOnce(t *testing.T) {
	ls := testLocStore(t)
	legacy := filepath.Join(t.TempDir(), "legacy")
	root := filepath.Join(t.TempDir(), "company-data")

	if v := setDataDir(ls, legacy, root, true, fakeDrive{}); v.code != exitDataDirBad {
		t.Fatalf("引き継ぐデータが無いのに引き継ぐと言われたら断るはず: %+v", v)
	}
	if v := setDataDir(ls, legacy, root, false, fakeDrive{}); v.code != exitDataDirOK {
		t.Fatalf("決められるはず: %+v", v)
	}
	loc, err := ls.Resolve(legacy)
	if err != nil || !strings.EqualFold(loc.Root, root) || !loc.Fresh {
		t.Fatalf("記録が残っていない: %+v %v", loc, err)
	}
	// 同じ場所をもう一度（インストーラの入れ直し）は、そのまま
	if v := setDataDir(ls, legacy, root, false, fakeDrive{}); v.code != exitDataDirOK {
		t.Fatalf("同じ場所なら、そのまま受けるはず: %+v", v)
	}
	// 決まっていれば、別の場所には変えない（移すのはアプリの画面から）
	other := filepath.Join(t.TempDir(), "other")
	if v := setDataDir(ls, legacy, other, false, fakeDrive{}); v.code != exitDataDirDecided {
		t.Fatalf("決まっている保存場所を変えてはいけない: %+v", v)
	}
	if _, err := os.Stat(other); !os.IsNotExist(err) {
		t.Fatalf("断ったのにフォルダを作った: %v", err)
	}

	// 起動すると、はじめての起動の画面を出さずに、その場所を使う（決めたことは操作履歴に残す）
	cfg := config.Config{}
	p, err := resolveDataPlaceWith(context.Background(), &cfg, ls, legacy, fakeDrive{}, false, noChoose(t))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.EqualFold(cfg.Storage.DataDir, root) || !p.chosen {
		t.Fatalf("インストーラで決めた場所を使っていない: dir=%s chosen=%v", cfg.Storage.DataDir, p.chosen)
	}
}

func TestSetDataDirReconnectsPreviousData(t *testing.T) {
	prev := filepath.Join(t.TempDir(), "prev")
	makePreviousData(t, prev)

	ls := testLocStore(t)
	legacy := filepath.Join(t.TempDir(), "legacy")
	if v := setDataDir(ls, legacy, prev, false, fakeDrive{}); v.code != exitDataDirBad {
		t.Fatalf("前のデータがあるのに、引き継ぐと言わずに決めてはいけない: %+v", v)
	}
	if v := setDataDir(ls, legacy, prev, true, fakeDrive{}); v.code != exitDataDirOK {
		t.Fatalf("引き継げるはず: %+v", v)
	}
	ptr, err := ls.ReadPointer()
	if err != nil || ptr == nil || !ptr.DatabaseReady || !strings.EqualFold(ptr.Root, prev) {
		t.Fatalf("引き継いだ記録になっていない: %+v %v", ptr, err)
	}
}

func TestWriteDataDirResultIsReadableByInstaller(t *testing.T) {
	f := filepath.Join(t.TempDir(), "result.txt")
	if err := writeDataDirResult(f, dataDirVerdict{path: `C:\会社\data`, message: "一つ目\n二つ目"}); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(f)
	if err != nil {
		t.Fatal(err)
	}
	want := "\xef\xbb\xbfC:\\会社\\data\r\n一つ目\r\n二つ目\r\n"
	if string(b) != want {
		t.Fatalf("結果の形が違う: %q", b)
	}
}

func TestConsoleMode(t *testing.T) {
	for _, c := range []struct {
		args []string
		want string
	}{
		{nil, "none"},
		{[]string{"-background"}, "none"},
		{[]string{"-check-data-dir", `C:\x`, "-result", `C:\r.txt`}, "none"},
		{[]string{"--set-data-dir=C:\\x", "-use-existing"}, "none"},
		{[]string{"-rollback-db"}, "own"},
		{[]string{"-rollback-db", "-yes"}, "own"},
		{[]string{"-version"}, "parent"},
		{[]string{"-check"}, "parent"},
		{[]string{"storage-reconcile"}, "parent"},
		{[]string{"read-only", "-on"}, "parent"},
	} {
		if got := consoleMode(c.args); got != c.want {
			t.Errorf("consoleMode(%q) = %s、ほしいのは %s", c.args, got, c.want)
		}
	}
}

// makePreviousData は、前に使っていた業務データ（目印とデータベース）を作る。
func makePreviousData(t *testing.T, root string) {
	t.Helper()
	old := testLocStore(t)
	loc, err := old.Initialize(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(loc.Database), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(loc.Database, []byte("db"), 0o600); err != nil {
		t.Fatal(err)
	}
}
