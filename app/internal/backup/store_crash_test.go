package backup_test

// 作っている途中で強制終了したとき: 別のプロセスで作り始め、塊を書いている途中で止める（Windows では TerminateProcess）。
// 途中の世代は一覧に出さず戻さない・前の世代は壊れていない・次の作成が、止まったプロセスの印・途中のファイル・書き終えていない世代・
// どこからも使われない塊を片付けて作れること。

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gyomu/app/internal/backup"
	"gyomu/app/internal/store"
	"gyomu/app/internal/testfixture"
)

const crashHelperEnv = "GYOMU_BACKUP_CRASH_HELPER_DIR"

type crashPaths struct{ data, db, attach, shared, mail, backups string }

func crashLayout(root string) crashPaths {
	return crashPaths{data: root, db: filepath.Join(root, "database", "gyomu.db"), attach: filepath.Join(root, "attachments"),
		shared: filepath.Join(root, "shared-documents"), mail: filepath.Join(root, "mail-attachments"), backups: filepath.Join(root, "backups")}
}

func (p crashPaths) manager(db *store.DB) *backup.Manager {
	return backup.NewManager(backup.Options{DB: db, DataDir: p.data, DatabasePath: p.db, AttachmentDir: p.attach,
		SharedDocumentDir: p.shared, MailAttachmentDir: p.mail, BackupDir: p.backups, AppVersion: "test", Format: backup.FormatStore})
}

func TestStoreKilledMidBackupIsNotRestorableAndNextRunRecovers(t *testing.T) {
	if os.Getenv(crashHelperEnv) != "" {
		t.Skip("別のプロセスの中では動かさない")
	}
	ctx := context.Background()
	p := crashLayout(t.TempDir())
	for _, d := range []string{p.attach, p.shared, p.mail, p.backups} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	db := openMigrated(t, p.db)
	testfixture.Company(t, db, "止まる試験の会社")
	put := func(rel string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(p.attach, rel), randomBytes(t, 64<<10), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	put("a.pdf")
	g1, err := p.manager(db).Create(ctx, backup.CreateOptions{Note: "1"})
	if err != nil {
		t.Fatal(err)
	}
	put("new1.pdf")
	put("new2.pdf")
	put("new3.pdf")
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	// 別のプロセスで作り始め、DB の写しと、ファイルの塊 1 つを置いたあと、2 つめのファイルの塊を書いた直後に止める
	ready := filepath.Join(p.data, "child-ready")
	cmd := exec.Command(os.Args[0], "-test.run=^TestStoreCrashHelper$", "-test.count=1")
	cmd.Env = append(os.Environ(), crashHelperEnv+"="+p.data)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Minute)
	for {
		if _, err := os.Stat(ready); err == nil {
			break
		}
		if time.Now().After(deadline) {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
			t.Fatalf("別のプロセスが途中まで進みません:\n%s", out.String())
		}
		time.Sleep(100 * time.Millisecond)
	}
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()

	// 止まったあとの保存先: 書き終えた印の無い世代・途中のファイル・止まったプロセスの印が残っている（前提）
	root := filepath.Join(p.backups, backup.StoreDirName)
	killed := ""
	for _, n := range names(t, filepath.Join(root, "gens")) {
		if n != g1.Name {
			killed = n
		}
	}
	if killed == "" {
		t.Fatalf("止まった作成の世代のフォルダがありません（前提）:\n%s", out.String())
	}
	if _, err := os.Stat(filepath.Join(root, "gens", killed, "COMMIT.json")); err == nil {
		t.Fatal("止まった作成が、書き終えた印を書いています")
	}
	if len(names(t, filepath.Join(root, "locks"))) == 0 || len(names(t, filepath.Join(root, "tmp"))) == 0 {
		t.Fatalf("止まったプロセスの印・途中のファイルがありません（前提）: %v %v", names(t, filepath.Join(root, "locks")), names(t, filepath.Join(root, "tmp")))
	}

	db2 := openMigrated(t, p.db)
	t.Cleanup(func() { _ = db2.Close() })
	mgr := p.manager(db2)
	// 途中の世代は一覧に出ず、戻せない。前の世代は壊れていない
	if list := mustList(t, mgr); len(list) != 1 || list[0].Name != g1.Name {
		t.Fatalf("一覧: %+v", list)
	}
	if _, err := mgr.PrepareRestore(ctx, killed, backup.RestoreOptions{}); err == nil || mgr.HasPendingRestore() {
		t.Fatalf("止まった世代から復元を始めました: %v", err)
	}
	mustVerify(t, mgr, g1.Name)

	// 次の作成: 止まったプロセスの印を片付けて作れ、途中の世代・途中のファイルも片付く
	g3, err := mgr.Create(ctx, backup.CreateOptions{Note: "3"})
	if err != nil {
		t.Fatalf("止まったあとの作成: %v", err)
	}
	if n := names(t, filepath.Join(root, "gens")); len(n) != 2 || strings.Join(n, " ") != strings.Join(sortedPair(g1.Name, g3.Name), " ") {
		t.Errorf("世代のフォルダ: %v", n)
	}
	for _, d := range []string{"tmp", "locks"} {
		if n := names(t, filepath.Join(root, d)); len(n) != 0 {
			t.Errorf("%s に残りがあります: %v", d, n)
		}
	}
	mustVerify(t, mgr, g1.Name)
	mustVerify(t, mgr, g3.Name)
	if tr, err := mgr.TestRestore(ctx, g3.Name, ""); err != nil || !tr.OK {
		t.Errorf("試しの復元: %+v %v", tr, err)
	}
	// どこからも使われない塊（止まった作成が置いた DB の写し）も、作成のあとの掃除で片付いている
	if removed, deferred, err := backup.SweepForTest(ctx, p.backups); err != nil || deferred || removed != 0 {
		t.Errorf("残りの塊: 消した %d・次の回 %v・%v", removed, deferred, err)
	}
}

func sortedPair(a, b string) []string {
	if a > b {
		return []string{b, a}
	}
	return []string{a, b}
}

// TestStoreCrashHelper は、上の試験が別のプロセスとして動かす作成（止められるまで待つ）。
func TestStoreCrashHelper(t *testing.T) {
	root := os.Getenv(crashHelperEnv)
	if root == "" {
		t.Skip("別のプロセスとして動かすときだけ（TestStoreKilledMidBackupIsNotRestorableAndNextRunRecovers）")
	}
	p := crashLayout(root)
	db, err := store.Open(p.db)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	calls := 0
	defer backup.SetWriteHooksForTest(func(path string) error {
		if !strings.HasPrefix(filepath.Base(path), "blob-") {
			return nil
		}
		calls++
		if calls == 3 {
			_ = os.WriteFile(filepath.Join(root, "child-ready"), []byte("ready"), 0o600)
			time.Sleep(10 * time.Minute) // 止められるまで待つ
		}
		return nil
	}, nil)()
	_, err = p.manager(db).Create(context.Background(), backup.CreateOptions{Note: "止まる"})
	t.Fatalf("止められずに最後まで進みました: %v", err)
}
