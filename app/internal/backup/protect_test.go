package backup_test

import (
	"bytes"
	"context"
	"os"
	"strings"
	"testing"

	"gyomu/app/internal/backup"
)

// 画面で決めたパスフレーズで、自動のバックアップを暗号化すること（手動と同じ形式。平文の写しを保存先に残さない）。
func TestAutoBackupIsEncryptedWithSavedPassphrase(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	mgr := e.manager()
	pass := testPassphrase(t)

	st, err := mgr.SetProtection(true, pass)
	if err != nil || !st.Ready || !st.Encrypt || !st.HasPassphrase || !st.PassphraseReadable || st.Source != "screen" {
		t.Fatalf("暗号化の決め: %+v %v", st, err)
	}
	// 決めのファイルに、パスフレーズを平文で書いていないこと
	raw, err := os.ReadFile(backup.ProtectionPath(e.dataDir))
	if err != nil || bytes.Contains(raw, []byte(pass)) {
		t.Fatalf("決めのファイル: %v（パスフレーズが平文で入っていないこと）", err)
	}

	a, err := mgr.Create(ctx, backup.CreateOptions{Note: "自動", Auto: true})
	if err != nil {
		t.Fatal(err)
	}
	if !a.Encrypted || !strings.HasSuffix(a.Name, ".zip.enc") {
		t.Errorf("自動のバックアップが暗号化されていません: %+v", a)
	}
	b, err := os.ReadFile(a.Path)
	if err != nil || bytes.HasPrefix(b, []byte("PK")) {
		t.Errorf("中身が平文の zip です: %v", err)
	}
	for _, n := range names(t, e.backupDir) {
		if n != a.Name {
			t.Errorf("保存先に %s があります（平文の写し・作業領域を残さない）", n)
		}
	}
	noWorkLeft(t, e.dataDir, e.backupDir)
	// 保存したパスフレーズで確かめられる
	if res, err := mgr.Verify(ctx, a.Name, ""); err != nil || !res.OK {
		t.Fatalf("保存したパスフレーズで確かめられません: %+v %v", res, err)
	}
	if lr := mgr.LastRun(ctx); lr == nil || !lr.OK || lr.Kind != "auto" || lr.Name != a.Name {
		t.Errorf("最後の実行の記録: %+v", lr)
	}
}

// 暗号化すると決めているのにパスフレーズが無ければ、何も書かずに失敗として知らせること。
func TestEncryptWithoutPassphraseWritesNothing(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	mgr := e.manager(func(o *backup.Options) { o.EncryptDefault = true }) // 設定ファイルの backup.encrypt

	st := mgr.ProtectionStatus()
	if !st.Encrypt || st.Ready || st.Problem == "" || st.Remedy == "" || st.Source != "config" {
		t.Fatalf("鍵が無いことを知らせていません: %+v", st)
	}
	if _, err := mgr.Create(ctx, backup.CreateOptions{Note: "自動", Auto: true}); kindOf(err) != backup.KindNoPassphrase {
		t.Fatalf("鍵が無いときの扱い: %v", err)
	}
	if n := names(t, e.backupDir); len(n) != 0 {
		t.Errorf("鍵が無いのに保存先へ書きました: %v", n)
	}
	if lr := mgr.LastRun(ctx); lr == nil || lr.OK || lr.ErrorKind != backup.KindNoPassphrase || lr.Remedy == "" {
		t.Errorf("最後の実行の記録（失敗の理由と直し方）: %+v", lr)
	}
}

// パスフレーズの決めを確かめること（短いもの・無いまま暗号化は断る。暗号化をやめてもパスフレーズは残す）。
func TestSetProtectionValidates(t *testing.T) {
	e := newEnv(t)
	mgr := e.manager()
	if _, err := mgr.SetProtection(true, "short"); kindOf(err) != backup.KindInvalid {
		t.Errorf("短いパスフレーズ: %v", err)
	}
	if _, err := mgr.SetProtection(true, ""); kindOf(err) != backup.KindNoPassphrase {
		t.Errorf("パスフレーズ無しの暗号化: %v", err)
	}
	if st, err := mgr.SetProtection(true, testPassphrase(t)); err != nil || !st.Ready {
		t.Fatalf("決められません: %+v %v", st, err)
	}
	st, err := mgr.SetProtection(false, "")
	if err != nil || st.Encrypt || !st.HasPassphrase || st.Source != "screen" {
		t.Errorf("暗号化をやめたあと: %+v %v", st, err)
	}
}

// 復元の前の退避も、同じ鍵で暗号化すること。
func TestSafetyBackupIsEncrypted(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	mgr := e.manager()
	if _, err := mgr.SetProtection(true, testPassphrase(t)); err != nil {
		t.Fatal(err)
	}
	a, err := mgr.Create(ctx, backup.CreateOptions{Note: "手動"})
	if err != nil {
		t.Fatal(err)
	}
	prep, err := mgr.PrepareRestore(ctx, a.Name, backup.RestoreOptions{}) // 保存したパスフレーズで開く
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(prep.SafetyBackup, ".zip.enc") {
		t.Errorf("復元の前の退避が暗号化されていません: %s", prep.SafetyBackup)
	}
	_ = mgr.CancelPendingRestore()
	noWorkLeft(t, e.dataDir, e.backupDir)
}
