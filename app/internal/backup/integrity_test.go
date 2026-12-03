package backup_test

// 真正性（署名・この PC の記録）と展開の安全（記録に無いもの・大きすぎるもの・展開できない名前）・戻すファイルを確かめる口。

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gyomu/app/internal/backup"
)

// rewriteZip は、書庫を作り直す（edit で中身を変える。nil を返した名前は入れない。add を足す）。
func rewriteZip(t *testing.T, path string, edit func(name string, data []byte) []byte, add map[string][]byte) {
	t.Helper()
	zr, err := zip.OpenReader(path)
	if err != nil {
		t.Fatal(err)
	}
	type ent struct {
		name string
		data []byte
	}
	var ents []ent
	for _, f := range zr.File {
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		b, err := io.ReadAll(rc)
		_ = rc.Close()
		if err != nil {
			t.Fatal(err)
		}
		ents = append(ents, ent{f.Name, b})
	}
	_ = zr.Close()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	put := func(name string, data []byte) {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	for _, x := range ents {
		d := x.data
		if edit != nil {
			d = edit(x.name, d)
		}
		if d != nil {
			put(x.name, d)
		}
	}
	for n, d := range add {
		put(n, d)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
}

// editManifest は、内容の記録（manifest.json）を書き換える edit を返す。
func editManifest(t *testing.T, change func(m map[string]any)) func(string, []byte) []byte {
	return func(name string, data []byte) []byte {
		if name != "manifest.json" {
			return data
		}
		var m map[string]any
		if err := json.Unmarshal(data, &m); err != nil {
			t.Fatal(err)
		}
		change(m)
		out, err := json.MarshalIndent(m, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
}

func hasProblem(res *backup.VerifyResult, part string) bool {
	for _, p := range res.Problems {
		if strings.Contains(p, part) {
			return true
		}
	}
	return false
}

// 内容の記録（manifest.json）を書き換えると、署名が合わずに「書き換えられています」とすること。
func TestSignatureDetectsRewrittenManifest(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	mgr := e.manager()
	a, err := mgr.Create(ctx, backup.CreateOptions{Note: "元"})
	if err != nil {
		t.Fatal(err)
	}
	// この PC の記録が無い名前で試す（署名だけで見つけられること）
	copyName := "backup-19990101-000000.zip"
	copyFileT(t, a.Path, filepath.Join(e.backupDir, copyName))
	rewriteZip(t, filepath.Join(e.backupDir, copyName), editManifest(t, func(m map[string]any) { m["note"] = "書き換え" }), nil)

	res, err := mgr.Verify(ctx, copyName, "")
	if err != nil {
		t.Fatal(err)
	}
	if res.OK || res.Authenticity != backup.AuthTampered {
		t.Fatalf("書き換えを見つけられません: %+v", res)
	}
	if _, err := mgr.PrepareRestore(ctx, copyName, backup.RestoreOptions{AcceptUnverified: true}); kindOf(err) != backup.KindBroken {
		t.Errorf("書き換えられたものから復元を始めました: %v", err)
	}

	// この PC で作ったもの（記録あり）の中身を変えても、記録（SHA-256）と合わずに使わない
	rewriteZip(t, a.Path, editManifest(t, func(m map[string]any) { m["note"] = "書き換え" }), nil)
	res, err = mgr.Verify(ctx, a.Name, "")
	if err != nil || res.OK || res.Authenticity != backup.AuthTampered || !hasProblem(res, "記録（SHA-256）と違います") {
		t.Errorf("記録と照らしていません: %+v %v", res, err)
	}
}

// 別の PC（鍵が無い）では「真正性は確かめられない（ハッシュは一致）」とし、利用者が確かめたうえでだけ復元を進めること。
func TestUnverifiableOnAnotherPCNeedsConfirmation(t *testing.T) {
	ctx := context.Background()
	pcA := newEnv(t)
	a, err := pcA.manager().Create(ctx, backup.CreateOptions{Note: "元の PC"})
	if err != nil {
		t.Fatal(err)
	}
	pcB := newEnv(t) // 別の業務データの場所・この PC の鍵はまだ無い
	mgrB := pcB.manager()
	copyFileT(t, a.Path, filepath.Join(pcB.backupDir, a.Name))

	res, err := mgrB.Verify(ctx, a.Name, "")
	if err != nil || !res.OK || res.Authenticity != backup.AuthUnverifiable || !res.OtherPlace ||
		!strings.Contains(res.AuthenticityMessage, "SHA-256") || res.Restorable {
		t.Fatalf("別の PC での確かめ: %+v %v", res, err)
	}
	if _, err := mgrB.PrepareRestore(ctx, a.Name, backup.RestoreOptions{}); kindOf(err) != backup.KindUnverified {
		t.Fatalf("確かめないまま復元を進めました: %v", err)
	}
	if mgrB.HasPendingRestore() {
		t.Fatal("確かめないまま準備しました")
	}
	prep, err := mgrB.PrepareRestore(ctx, a.Name, backup.RestoreOptions{AcceptUnverified: true})
	if err != nil || !mgrB.HasPendingRestore() || prep.Authenticity != backup.AuthUnverifiable {
		t.Fatalf("利用者が確かめたうえでの復元の準備: %+v %v", prep, err)
	}
}

// 内容の記録に無いファイルが入っていれば、使わないこと。
func TestUnexpectedEntryIsRejected(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	mgr := e.manager()
	a, err := mgr.Create(ctx, backup.CreateOptions{Note: "元"})
	if err != nil {
		t.Fatal(err)
	}
	copyName := "backup-19990101-000001.zip"
	copyFileT(t, a.Path, filepath.Join(e.backupDir, copyName))
	rewriteZip(t, filepath.Join(e.backupDir, copyName), nil, map[string][]byte{"attachments/extra.exe": []byte("MZ")})

	res, err := mgr.Verify(ctx, copyName, "")
	if err != nil || res.OK || !hasProblem(res, "内容の記録に無いファイル") {
		t.Fatalf("記録に無いファイルを見つけられません: %+v %v", res, err)
	}
	if _, err := mgr.PrepareRestore(ctx, copyName, backup.RestoreOptions{AcceptUnverified: true}); kindOf(err) != backup.KindBroken {
		t.Errorf("記録に無いファイルが入ったものから復元を始めました: %v", err)
	}
}

// 展開の合計に上限を置くこと。
func TestExtractLimit(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	mgr := e.manager(func(o *backup.Options) { o.MaxExtractBytes = 1024 })
	a, err := mgr.Create(ctx, backup.CreateOptions{Note: "元"})
	if err != nil {
		t.Fatal(err)
	}
	res, err := mgr.Verify(ctx, a.Name, "")
	if err != nil || res.OK || !hasProblem(res, "大きすぎ") {
		t.Fatalf("上限を超えるものを通しました: %+v %v", res, err)
	}
}

// この PC に展開できない名前（親への参照）が入っていれば、使わず、外へ書かないこと。
func TestUnsafeNameIsRejected(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	mgr := e.manager()
	a, err := mgr.Create(ctx, backup.CreateOptions{Note: "元"})
	if err != nil {
		t.Fatal(err)
	}
	copyName := "backup-19990101-000002.zip"
	p := filepath.Join(e.backupDir, copyName)
	copyFileT(t, a.Path, p)
	sum := sha256.Sum256([]byte("evil"))
	rewriteZip(t, p, editManifest(t, func(m map[string]any) {
		att := m["attachments"].(map[string]any)
		att["../../evil.txt"] = hex.EncodeToString(sum[:])
	}), map[string][]byte{"attachments/../../evil.txt": []byte("evil")})

	res, err := mgr.Verify(ctx, copyName, "")
	if err == nil && res.OK {
		t.Fatalf("展開できない名前を通しました: %+v", res)
	}
	if _, err := mgr.PrepareRestore(ctx, copyName, backup.RestoreOptions{AcceptUnverified: true}); err == nil {
		t.Error("展開できない名前が入ったものから復元を始めました")
	}
	if _, err := os.Stat(filepath.Join(e.dataDir, "evil.txt")); err == nil {
		t.Error("業務データの場所の外へ書きました")
	}
}

// 戻すファイルを確かめる口に、展開した添付ファイル・共有資料のフォルダを渡し、誤りなら戻さないこと。
func TestRestoreFileCheckIsCalled(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	mgr := e.manager()
	var got []string
	mgr.RestoreFileCheck = func(_ context.Context, dir string) error {
		got = append(got, filepath.Base(dir))
		return nil
	}
	a, err := mgr.Create(ctx, backup.CreateOptions{Note: "元"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.PrepareRestore(ctx, a.Name, backup.RestoreOptions{}); err != nil {
		t.Fatal(err)
	}
	if strings.Join(got, ",") != "attachments,shared-documents" {
		t.Errorf("確かめる口に渡したフォルダ: %v", got)
	}
	_ = mgr.CancelPendingRestore()

	mgr.RestoreFileCheck = func(context.Context, string) error { return errors.New("実行ファイルが混ざっています") }
	_, err = mgr.PrepareRestore(ctx, a.Name, backup.RestoreOptions{})
	if kindOf(err) != backup.KindBroken || !strings.Contains(err.Error(), "実行ファイル") {
		t.Fatalf("確かめる口の誤りの扱い: %v", err)
	}
	if mgr.HasPendingRestore() {
		t.Error("確かめる口に通らないのに準備しました")
	}
	// 試しの復元でも通す
	tr, err := mgr.TestRestore(ctx, a.Name, "")
	if err != nil || tr.OK {
		t.Errorf("試しの復元で確かめる口を通していません: %+v %v", tr, err)
	}
}
