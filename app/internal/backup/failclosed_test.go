package backup_test

// 暗号化の決めが分からないときは平文の写しを外へ書かない（安全の側に倒す）ことと、世代の削除で戻せるものを残すこと。

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"gyomu/app/internal/backup"
)

// 暗号化の決めのファイルが壊れていたら、暗号化するものとして扱い、平文の写しを作らないこと。決め直せば、壊れたファイルを別の名前で残して作り直す。
func TestCorruptProtectionFileFailsClosed(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	mgr := e.manager()
	if err := os.WriteFile(backup.ProtectionPath(e.dataDir), []byte("{壊れた"), 0o600); err != nil {
		t.Fatal(err)
	}
	if st := mgr.ProtectionStatus(); !st.Encrypt || st.Ready || st.Problem == "" || st.Remedy == "" {
		t.Fatalf("壊れた決めのファイルの扱い: %+v", st)
	}
	if !backup.ProtectionEncrypts(e.dataDir, false) {
		t.Error("DB を開く前の判断（更新の前の写しの置き場）が、平文でよいとしています")
	}
	if _, err := mgr.Create(ctx, backup.CreateOptions{Note: "自動", Auto: true}); kindOf(err) != backup.KindNoPassphrase {
		t.Fatalf("壊れた決めのファイルのまま作りました: %v", err)
	}
	if n := names(t, e.backupDir); len(n) != 0 {
		t.Errorf("保存先へ書きました: %v", n)
	}
	st, err := mgr.SetProtection(true, testPassphrase(t))
	if err != nil || !st.Ready || !st.Encrypt {
		t.Fatalf("決め直せません: %+v %v", st, err)
	}
	if m, _ := filepath.Glob(backup.ProtectionPath(e.dataDir) + ".broken-*"); len(m) != 1 {
		t.Errorf("壊れたファイルを別の名前で残していません: %v", m)
	}
	if a, err := mgr.Create(ctx, backup.CreateOptions{Note: "自動", Auto: true}); err != nil || !a.Encrypted {
		t.Errorf("決め直したあとの自動のバックアップ: %+v %v", a, err)
	}
}

// 画面で「暗号化する」と決めた控えが DB にあるのに、決めのファイルが無ければ（消えた・別の PC へ移した）、平文で作らないこと。
func TestMissingProtectionFileWithDecisionFailsClosed(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	mgr := e.manager()
	if _, err := mgr.SetProtection(true, testPassphrase(t)); err != nil {
		t.Fatal(err)
	}
	if !backup.EncryptDecidedIn(ctx, e.db) {
		t.Fatal("決めの控えを DB に残していません")
	}
	if err := os.Remove(backup.ProtectionPath(e.dataDir)); err != nil {
		t.Fatal(err)
	}
	if st := mgr.ProtectionStatus(); !st.Encrypt || st.Ready || !strings.Contains(st.Problem, "ありません") {
		t.Fatalf("決めのファイルが無いときの扱い: %+v", st)
	}
	if _, err := mgr.Create(ctx, backup.CreateOptions{Note: "自動", Auto: true}); kindOf(err) != backup.KindNoPassphrase {
		t.Fatalf("決めのファイルが無いまま平文で作りました: %v", err)
	}
	if n := names(t, e.backupDir); len(n) != 0 {
		t.Errorf("保存先へ書きました: %v", n)
	}
	// 暗号化をやめると決め直せば、ふだんどおり作る（控えも「しない」になる）
	if _, err := mgr.SetProtection(false, ""); err != nil {
		t.Fatal(err)
	}
	if backup.EncryptDecidedIn(ctx, e.db) {
		t.Error("決めの控えが「暗号化する」のままです")
	}
	if _, err := mgr.Create(ctx, backup.CreateOptions{Note: "自動", Auto: true}); err != nil {
		t.Fatal(err)
	}
}

// 世代の数を超えても、試しの復元で戻せることを確かめた、いちばん新しいバックアップは消さないこと
// （新しいものの試しの復元が続けて失敗しても、戻せる世代を 1 つは残す）。
func TestRotateKeepsNewestRestorable(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	mgr := e.manager() // 世代は 3
	first, err := mgr.Create(ctx, backup.CreateOptions{Note: "自動", Auto: true})
	if err != nil {
		t.Fatal(err)
	}
	if tr, err := mgr.TestRestore(ctx, first.Name, ""); err != nil || !tr.OK {
		t.Fatalf("試しの復元: %+v %v", tr, err)
	}
	for i := 0; i < 4; i++ {
		if _, err := mgr.Create(ctx, backup.CreateOptions{Note: "自動", Auto: true}); err != nil {
			t.Fatal(err)
		}
	}
	got := names(t, e.backupDir)
	if !slices.Contains(got, first.Name) {
		t.Errorf("戻せることを確かめたバックアップを消しました: %v", got)
	}
	if len(got) != 4 {
		t.Errorf("新しい 3 つと、戻せることを確かめた 1 つだけを残すはず: %v", got)
	}
}
