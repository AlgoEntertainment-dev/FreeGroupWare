package backup_test

// 試しの復元: 試していないものを「復元できます」としない・結果をバックアップごとに記録する・自動のバックアップの直後に試す。

import (
	"context"
	"path/filepath"
	"testing"

	"gyomu/app/internal/backup"
)

func findArchive(t *testing.T, mgr *backup.Manager, name string) backup.Archive {
	t.Helper()
	list, err := mgr.List()
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range list {
		if a.Name == name {
			return a
		}
	}
	t.Fatalf("一覧に %s がありません", name)
	return backup.Archive{}
}

func TestTestRestoreMarksRestorable(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	mgr := e.manager()
	a, err := mgr.Create(ctx, backup.CreateOptions{Note: "手動"})
	if err != nil {
		t.Fatal(err)
	}
	if x := findArchive(t, mgr, a.Name); x.Restorable || x.TestRestore != nil || x.State != backup.StateOK {
		t.Fatalf("試す前の一覧: %+v", x)
	}

	tr, err := mgr.TestRestore(ctx, a.Name, "")
	if err != nil || !tr.OK {
		t.Fatalf("試しの復元: %+v %v", tr, err)
	}
	if tr.MigratedTo == 0 || tr.MigratedTo < tr.SchemaVersion || tr.Counts["company"] != 1 || tr.Attachments != 1 || tr.SharedDocuments != 1 {
		t.Errorf("試しの復元の中身: %+v", tr)
	}
	x := findArchive(t, mgr, a.Name)
	if !x.Restorable || x.TestRestore == nil || !x.TestRestore.OK || x.TestRestore.At == "" {
		t.Errorf("試したあとの一覧: %+v", x)
	}
	if vr, err := mgr.Verify(ctx, a.Name, ""); err != nil || !vr.Restorable {
		t.Errorf("試したあとの確かめ: %+v %v", vr, err)
	}
	// いまのデータには触らない・作業の残りを残さない
	if n := names(t, e.attachDir); len(n) != 1 {
		t.Errorf("添付ファイルのフォルダが変わりました: %v", n)
	}
	noWorkLeft(t, e.dataDir, e.backupDir)
}

// 中身が記録と違うものは、試しの復元で問題として記録し、「復元できます」にしないこと。
func TestTestRestoreRecordsProblems(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	mgr := e.manager()
	a, err := mgr.Create(ctx, backup.CreateOptions{Note: "手動"})
	if err != nil {
		t.Fatal(err)
	}
	copyName := "backup-19990101-000003.zip"
	p := filepath.Join(e.backupDir, copyName)
	copyFileT(t, a.Path, p)
	rewriteZip(t, p, func(name string, data []byte) []byte {
		if name == "attachments/2026/09/sample.txt" {
			return []byte("書き換えた添付")
		}
		return data
	}, nil)

	tr, err := mgr.TestRestore(ctx, copyName, "")
	if err != nil || tr.OK || len(tr.Problems) == 0 {
		t.Fatalf("問題の記録: %+v %v", tr, err)
	}
	if x := findArchive(t, mgr, copyName); x.Restorable || x.TestRestore == nil || x.TestRestore.OK {
		t.Errorf("問題のあったものの一覧: %+v", x)
	}
}

// 自動のバックアップは、作った直後に試しの復元をすること（結果を最後の実行の記録にも残す）。
func TestAutoBackupIsTestRestoredRightAfter(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	mgr := e.manager()
	mgr.TestAfterAuto = true
	var got *backup.Archive
	var gotErr error
	mgr.RunScheduledForTest(ctx, func(a *backup.Archive, err error) { got, gotErr = a, err })
	if gotErr != nil || got == nil || got.TestRestore == nil || !got.TestRestore.OK || !got.Restorable {
		t.Fatalf("自動のバックアップ: %+v %v", got, gotErr)
	}
	lr := mgr.LastRun(ctx)
	if lr == nil || lr.Kind != "auto" || lr.TestRestoreOK == nil || !*lr.TestRestoreOK {
		t.Errorf("最後の実行の記録: %+v", lr)
	}
	if x := findArchive(t, mgr, got.Name); !x.Restorable {
		t.Errorf("一覧: %+v", x)
	}
}
