package server_test

// はじめての起動の「バックアップから始める」: 外付けの媒体のフォルダからバックアップを選び、確かめ、
// 真正性を確かめられないものは利用者の確認で進め、決めた場所へ展開して、いつもの起動へ進める。

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"gyomu/app/internal/backup"
	"gyomu/app/internal/testfixture"
)

func TestStorageSetupStartsFromBackup(t *testing.T) {
	ctx := context.Background()
	// 元の PC で作り、外付けの媒体に保管したバックアップ（同じ PC の別のフォルダでの模擬）
	db := testfixture.NewDB(t)
	testfixture.Company(t, db, "元の会社")
	src := t.TempDir()
	medium := filepath.Join(t.TempDir(), "USB", "バックアップ")
	mgr := backup.NewManager(backup.Options{
		DB: db, DataDir: src, DatabasePath: db.Path(), AttachmentDir: filepath.Join(src, "attachments"),
		BackupDir: medium, AppVersion: "test",
	})
	a, err := mgr.Create(ctx, backup.CreateOptions{Note: "手動"})
	if err != nil {
		t.Fatal(err)
	}

	e := newSetupEnv(t)
	e.c.do("GET", "/api/bootstrap", nil)
	root := filepath.Join(t.TempDir(), "新しい業務データ")

	var list struct {
		Items []backup.Archive `json:"items"`
	}
	res := e.c.do("POST", "/api/storage/restore/list", map[string]any{"dir": medium})
	if res.status != http.StatusOK {
		t.Fatalf("バックアップを探せません: %d %s", res.status, res.errorMessage())
	}
	res.decode(t, &list)
	if len(list.Items) != 1 || list.Items[0].Name != a.Name {
		t.Fatalf("見つけたバックアップ: %+v", list.Items)
	}

	var vr backup.VerifyResult
	res = e.c.do("POST", "/api/storage/restore/inspect", map[string]any{"path": root, "backup": a.Path})
	if res.status != http.StatusOK {
		t.Fatalf("確かめ: %d %s", res.status, res.errorMessage())
	}
	res.decode(t, &vr)
	if !vr.OK || vr.Authenticity != backup.AuthUnverifiable || vr.Restorable {
		t.Fatalf("確かめの結果: %+v", vr)
	}
	if _, err := os.Stat(root); err == nil {
		t.Error("確かめただけで、業務データの場所にものを残しました")
	}

	res = e.c.do("POST", "/api/storage/restore", map[string]any{"path": root, "backup": a.Path})
	if res.status != http.StatusConflict || backupErrCode(res) != "backup_unverified" {
		t.Fatalf("確かめないまま始めました: %d %s", res.status, res.body)
	}
	res = e.c.do("POST", "/api/storage/restore", map[string]any{"path": root, "backup": a.Path, "accept_unverified": true})
	if res.status != http.StatusOK {
		t.Fatalf("バックアップから始められません: %d %s", res.status, res.errorMessage())
	}
	select {
	case ch := <-e.setup.Chosen():
		if !ch.Restored || ch.Reconnected || ch.Location.Root != root {
			t.Errorf("決まった保存場所: %+v", ch)
		}
	default:
		t.Fatal("保存場所が決まったことが届きません")
	}
	if !backup.HasPendingRestoreAt(root) {
		t.Error("決めた場所に、復元の準備がありません")
	}
	if ex := e.ls.Inspect(root); !ex.Found {
		t.Errorf("保存場所の目印がありません: %+v", ex)
	}
	// もう決めたあとは受け付けない
	res = e.c.do("POST", "/api/storage/restore", map[string]any{"path": root, "backup": a.Path, "accept_unverified": true})
	if res.status != http.StatusConflict {
		t.Errorf("決めたあとの受け付け: %d", res.status)
	}
}

// 前の業務データがある場所・空でないフォルダには、バックアップから始めないこと（保存場所の決まりと同じ守り）。
func TestStorageSetupRestoreRefusesUsedFolder(t *testing.T) {
	e := newSetupEnv(t)
	e.c.do("GET", "/api/bootstrap", nil)
	used := t.TempDir()
	if err := os.WriteFile(filepath.Join(used, "memo.txt"), []byte("ほかのファイル"), 0o600); err != nil {
		t.Fatal(err)
	}
	res := e.c.do("POST", "/api/storage/restore", map[string]any{"path": used, "backup": filepath.Join(t.TempDir(), "backup-x.zip"), "accept_unverified": true})
	if res.status != http.StatusUnprocessableEntity || backupErrCode(res) != "storage_not_usable" {
		t.Errorf("空でないフォルダの扱い: %d %s", res.status, res.body)
	}
}
