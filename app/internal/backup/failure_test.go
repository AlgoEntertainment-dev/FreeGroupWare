package backup_test

// 失敗の扱い: 容量不足・書き込み権限なし・途中で媒体を抜いた・読み戻しの不一致・同じ名前・壊れた過去のバックアップ・
// 保存先が見つからない・古い世代の削除だけの失敗・作業の残りの片付け。

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"gyomu/app/internal/backup"
)

// freeFor は、保存先（dest の中）と、それ以外（業務データの場所）の空き容量を返す関数。
func freeFor(dest string, destFree, dataFree uint64) func(string) (uint64, error) {
	d := strings.ToLower(filepath.Clean(dest))
	return func(p string) (uint64, error) {
		if strings.HasPrefix(strings.ToLower(filepath.Clean(p)), d) {
			return destFree, nil
		}
		return dataFree, nil
	}
}

// 保存先の空きが足りなければ、保存先には何も書かずに、原因と直し方を示すこと。
func TestCreateStopsWhenDestinationIsFull(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	mgr := e.manager(func(o *backup.Options) { o.FreeBytes = freeFor(e.backupDir, 1<<10, 1<<40) })

	_, err := mgr.Create(ctx, backup.CreateOptions{Note: "手動"})
	be := backup.AsError(err)
	if be == nil || be.Kind != backup.KindNoSpace || be.Remedy == "" {
		t.Fatalf("容量不足の扱い: %v", err)
	}
	if n := names(t, e.backupDir); len(n) != 0 {
		t.Errorf("容量不足なのに保存先へ書きました: %v", n)
	}
	if h := mgr.Health(); h.OK || h.Kind != backup.KindNoSpace {
		t.Errorf("保存先の状態: %+v", h)
	}
	noWorkLeft(t, e.dataDir)
}

// 業務データの場所（作業領域）の空きが足りなければ、作り始めないこと（業務のデータベースを守る）。
func TestCreateStopsWhenWorkAreaIsFull(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	mgr := e.manager(func(o *backup.Options) { o.FreeBytes = freeFor(e.backupDir, 1<<40, 1<<20) })

	if _, err := mgr.Create(ctx, backup.CreateOptions{Note: "手動"}); kindOf(err) != backup.KindNoSpace {
		t.Fatalf("作業領域の容量不足の扱い: %v", err)
	}
	if n := names(t, e.backupDir); len(n) != 0 {
		t.Errorf("保存先へ書きました: %v", n)
	}
	if h := mgr.Health(); !h.OK {
		t.Errorf("保存先そのものは問題ないのに、保存先の問題にしました: %+v", h)
	}
	noWorkLeft(t, e.dataDir)
}

// 書いたファイルを読み戻して内容が違えば、置かずに片付けること。
func TestReadBackMismatchLeavesNothing(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	mgr := e.manager()
	restore := backup.SetWriteHooksForTest(func(partial string) error {
		f, err := os.OpenFile(partial, os.O_WRONLY, 0)
		if err != nil {
			return err
		}
		defer func() { _ = f.Close() }()
		_, err = f.WriteAt([]byte("XX"), 10) // 媒体の故障で中身が変わった
		return err
	}, nil)
	defer restore()

	if _, err := mgr.Create(ctx, backup.CreateOptions{Note: "手動"}); kindOf(err) != backup.KindReadBack {
		t.Fatalf("読み戻しの不一致の扱い: %v", err)
	}
	if n := names(t, e.backupDir); len(n) != 0 {
		t.Errorf("読み戻せないファイルを残しました: %v", n)
	}
	if h := mgr.Health(); h.OK || h.Kind != backup.KindReadBack {
		t.Errorf("保存先の状態: %+v", h)
	}
}

// 書き込みの途中で媒体を抜いたら、途中のファイルを片付けて案内し、つなぎ直せば作れること。
func TestMediaRemovedMidWriteCleansUp(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	mgr := e.manager()
	restore := backup.SetWriteHooksForTest(func(string) error { return backup.DeviceRemovedErrorForTest() }, nil)

	_, err := mgr.Create(ctx, backup.CreateOptions{Note: "手動"})
	be := backup.AsError(err)
	if be == nil || be.Kind != backup.KindMedia || !strings.Contains(be.Message, "片付けました") || be.Remedy == "" {
		t.Fatalf("途中で媒体を抜いたときの扱い: %v", err)
	}
	if n := names(t, e.backupDir); len(n) != 0 {
		t.Errorf("途中まで書いたファイルが残っています: %v", n)
	}
	if h := mgr.Health(); h.OK || h.Kind != backup.KindMedia {
		t.Errorf("保存先の状態: %+v", h)
	}

	restore() // つなぎ直した
	if _, err := mgr.Create(ctx, backup.CreateOptions{Note: "手動"}); err != nil {
		t.Fatalf("つなぎ直したあとも作れません: %v", err)
	}
	if h := mgr.Health(); !h.OK {
		t.Errorf("作れたのに状態が戻りません: %+v", h)
	}
}

// 書き込みの権限が無いときは、その原因として示すこと。
func TestDeniedIsClassified(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	mgr := e.manager()
	defer backup.SetWriteHooksForTest(func(string) error { return os.ErrPermission }, nil)()

	_, err := mgr.Create(ctx, backup.CreateOptions{Note: "手動"})
	if be := backup.AsError(err); be == nil || be.Kind != backup.KindDenied || be.Remedy == "" {
		t.Fatalf("書き込み権限なしの扱い: %v", err)
	}
	if n := names(t, e.backupDir); len(n) != 0 {
		t.Errorf("途中まで書いたファイルが残っています: %v", n)
	}
}

// 同じ名前のファイルが先にできていても、上書きしないこと。
func TestSameNameIsNotOverwritten(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	mgr := e.manager()
	var taken string
	restore := backup.SetWriteHooksForTest(nil, func(final string) {
		if taken == "" {
			taken = final
			_ = os.WriteFile(final, []byte("ほかのファイル"), 0o600)
		}
	})
	defer restore()

	a, err := mgr.Create(ctx, backup.CreateOptions{Note: "手動"})
	if err != nil {
		t.Fatal(err)
	}
	if taken == "" || a.Path == taken {
		t.Fatalf("同じ名前のファイルを上書きしました: %s", a.Path)
	}
	if b, _ := os.ReadFile(taken); string(b) != "ほかのファイル" {
		t.Errorf("先にあったファイルが変わりました: %q", b)
	}

	// 上書きしない名前の付け替え（単体）
	dir := t.TempDir()
	src, dst := filepath.Join(dir, "a"), filepath.Join(dir, "b")
	_ = os.WriteFile(src, []byte("新"), 0o600)
	_ = os.WriteFile(dst, []byte("元"), 0o600)
	if err := backup.RenameNoReplaceForTest(src, dst); err == nil {
		t.Error("同じ名前のファイルを上書きしました")
	}
	if b, _ := os.ReadFile(dst); string(b) != "元" {
		t.Errorf("先にあったファイルが変わりました: %q", b)
	}
}

// 古い世代を消せないだけなら、作成は成功のまま注意にとどめること。
func TestRotationFailureIsOnlyAWarning(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	mgr := e.manager(func(o *backup.Options) { o.KeepGens = 1 })
	defer backup.SetRemoveFileForTest(func(string) error { return errors.New("ほかのプログラムが開いています") })()

	if _, err := mgr.Create(ctx, backup.CreateOptions{Note: "自動", Auto: true}); err != nil {
		t.Fatal(err)
	}
	a, err := mgr.Create(ctx, backup.CreateOptions{Note: "自動", Auto: true})
	if err != nil || a == nil {
		t.Fatalf("古い世代を消せないだけで失敗にしました: %v", err)
	}
	if len(a.Warnings) == 0 {
		t.Error("古い世代を消せなかったことを知らせていません")
	}
	if lr := mgr.LastRun(ctx); lr == nil || !lr.OK || len(lr.Warnings) == 0 {
		t.Errorf("最後の実行の記録: %+v", lr)
	}
	if h := mgr.Health(); !h.OK {
		t.Errorf("作れたのに保存先の問題にしました: %+v", h)
	}
	list, _ := mgr.List()
	found := false
	for _, x := range list {
		found = found || (x.Name == a.Name && len(x.Warnings) > 0)
	}
	if !found {
		t.Errorf("一覧に注意が出ません: %+v", list)
	}
}

// 保存先が見つからない（媒体が外れた・ドライブが無い）ときは、その原因と直し方を示すこと。
func TestMissingDestinationIsExplained(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("ドライブの文字は Windows だけ")
	}
	letter := ""
	for c := 'Z'; c >= 'G'; c-- {
		if _, err := os.Stat(string(c) + `:\`); err != nil {
			letter = string(c)
			break
		}
	}
	if letter == "" {
		t.Skip("使っていないドライブの文字がありません")
	}
	ctx := context.Background()
	e := newEnv(t)
	mgr := e.manager()
	if h := mgr.UseBackupDir(letter + `:\バックアップ`); h.OK || h.Kind != backup.KindMissing {
		t.Fatalf("見つからない保存先の状態: %+v", h)
	}
	_, err := mgr.Create(ctx, backup.CreateOptions{Note: "自動", Auto: true})
	if be := backup.AsError(err); be == nil || be.Kind != backup.KindMissing || !strings.Contains(be.Remedy, "つなぎ直") {
		t.Fatalf("見つからない保存先の扱い: %v", err)
	}
	if lr := mgr.LastRun(ctx); lr == nil || lr.OK || lr.ErrorKind != backup.KindMissing {
		t.Errorf("最後の実行の記録: %+v", lr)
	}
}

// 壊れた過去のバックアップは、一覧で壊れていると示すこと（ほかのものは健全のまま）。
func TestBrokenPastBackupIsShownInList(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	mgr := e.manager()
	a1, err := mgr.Create(ctx, backup.CreateOptions{Note: "1"})
	if err != nil {
		t.Fatal(err)
	}
	a2, err := mgr.Create(ctx, backup.CreateOptions{Note: "2"})
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(a1.Path)
	if err := os.WriteFile(a1.Path, raw[:len(raw)/2], 0o600); err != nil { // 途中で切れた書庫
		t.Fatal(err)
	}
	list, _ := mgr.List()
	for _, x := range list {
		switch x.Name {
		case a1.Name:
			if x.State != backup.StateBroken || x.StateMessage == "" || x.Restorable {
				t.Errorf("壊れたものの状態: %+v", x)
			}
		case a2.Name:
			if x.State != backup.StateOK {
				t.Errorf("健全なものの状態: %+v", x)
			}
		}
	}
}

// 前に止まった作業の残り（業務データの場所の .work-*・保存先の途中のファイルと前の版の作業領域・印の無い復元の作業領域）を片付けること。
func TestCleanupWorkRemovesLeftovers(t *testing.T) {
	e := newEnv(t)
	mgr := e.manager()
	e.write(filepath.Join(e.dataDir, ".work-old"), "snapshot.db", "平文の写し")
	e.write(filepath.Join(e.backupDir, ".work-legacy"), "snapshot.db", "前の版の平文の写し")
	e.write(e.backupDir, "backup-20260101-000000.zip.partial-abcd", "途中")
	e.write(filepath.Join(e.backupDir, "pre-ai"), "pre-ai-x.zip.enc.partial-1234", "途中")
	e.write(filepath.Join(e.dataDir, "restore-pending"), "database/gyomu.db", "印の無い展開")

	if n := mgr.CleanupWork(); n < 5 {
		t.Errorf("片付けた数 = %d（5 のはず）", n)
	}
	noWorkLeft(t, e.dataDir, e.backupDir, filepath.Join(e.backupDir, "pre-ai"))
	if _, err := os.Stat(filepath.Join(e.dataDir, "restore-pending")); err == nil {
		t.Error("印の無い復元の作業領域が残っています")
	}
	// 印のある復元の準備は残す
	e.write(filepath.Join(e.dataDir, "restore-pending"), "RESTORE_PENDING", "{}")
	mgr.CleanupWork()
	if !backup.HasPendingRestoreAt(e.dataDir) {
		t.Error("準備した復元を消しました")
	}
}
