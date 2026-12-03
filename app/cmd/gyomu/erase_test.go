package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"gyomu/app/internal/branding"
	"gyomu/app/internal/datalocation"
	"gyomu/app/internal/erase"
)

// 全消去の予約は、起動の段階（保存場所を確かめる前・DB を開く前）で行い、消し終えたら、はじめての起動になる。-check では消さない。
// 消し始められないとき（目印が違う など）は、何も消さずに、いつもどおり起動を続ける。消すのは一時フォルダの中だけ。
func TestPendingEraseRunsBeforeTheDatabaseOpens(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows だけの試験です")
	}
	ls := datalocation.Store{ControlDir: filepath.Join(t.TempDir(), "control"), DBFile: branding.DatabaseFileName, Product: branding.TechnicalID}
	schedule := func() datalocation.Location {
		t.Helper()
		loc, err := ls.Initialize(filepath.Join(t.TempDir(), "data"))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(loc.Database, []byte("db"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := ls.MarkDatabaseReady(); err != nil {
			t.Fatal(err)
		}
		plan, err := erase.MakePlan(loc.Root, loc.Layout, erase.Options{Store: ls, Env: erase.DefaultEnv()})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := erase.Schedule(ls.ControlDir, plan, ls.Product, erase.Meta{RequestedBy: "admin"}); err != nil {
			t.Fatal(err)
		}
		return loc
	}
	// 予約が無ければ、何もしない
	if err := runPendingEraseWith(ls, erase.DefaultEnv(), false); err != nil {
		t.Fatal(err)
	}

	loc := schedule()
	if err := runPendingEraseWith(ls, erase.DefaultEnv(), true); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(loc.Database); err != nil {
		t.Fatalf("-check で消しました: %v", err)
	}
	if err := runPendingEraseWith(ls, erase.DefaultEnv(), false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(loc.Database); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("DB が残っています: %v", err)
	}
	if _, err := ls.Resolve(t.TempDir()); !errors.Is(err, datalocation.ErrNotChosen) {
		t.Errorf("次の起動が、はじめての起動になりません: %v", err)
	}
	if res, err := erase.ReadResult(ls.ControlDir); err != nil || res == nil || res.Root != loc.Root {
		t.Errorf("結果: %+v %v", res, err)
	}

	// 目印が予約のときと違う: 何も消さず、起動は続ける（画面で理由を出し、取りやめられる）
	loc = schedule()
	marker := filepath.Join(loc.Root, "data-location.json")
	raw, err := os.ReadFile(marker)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	m["id"] = "another-place"
	raw, _ = json.Marshal(m)
	if err := os.WriteFile(marker, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := runPendingEraseWith(ls, erase.DefaultEnv(), false); err != nil {
		t.Fatalf("消し始められないときに、起動を止めました: %v", err)
	}
	if _, err := os.Stat(loc.Database); err != nil {
		t.Fatalf("目印が違うのに消しました: %v", err)
	}
	if j, _ := erase.Pending(ls.ControlDir); j == nil || j.LastError == "" {
		t.Errorf("止めた理由が記録にありません: %+v", j)
	}
}
