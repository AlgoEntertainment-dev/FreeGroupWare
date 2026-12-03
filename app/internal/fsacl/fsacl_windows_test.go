//go:build windows

package fsacl

import (
	"os"
	"path/filepath"
	"testing"
)

// 本物のフォルダ（試験の一時フォルダ）で、権限を絞って読み直す。中のファイルも、新しい権限だけを引き継ぐ。
func TestSecureRealFolder(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	if err := os.MkdirAll(filepath.Join(dir, "attachments"), 0o700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "attachments", "gyomu.db")
	if err := os.WriteFile(file, []byte("試験"), 0o600); err != nil {
		t.Fatal(err)
	}
	a := Default()
	user, err := a.CurrentUserSID()
	if err != nil {
		t.Fatal(err)
	}
	r, err := Secure(dir)
	if err != nil || !r.Changed {
		t.Fatalf("絞る: %+v %v", r, err)
	}
	acl, err := a.Read(dir)
	if err != nil {
		t.Fatal(err)
	}
	if p := Problems(acl, user); len(p) != 0 {
		t.Fatalf("絞ったあとの権限: %v（%+v）", p, acl)
	}
	facl, err := a.Read(file)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range facl.Entries {
		if e.SID != SIDSystem && e.SID != SIDAdministrators && e.SID != user {
			t.Errorf("中のファイルに、ほかの利用者の権限があります: %+v", e)
		}
	}
	if r, err := Secure(dir); err != nil || r.Changed {
		t.Errorf("2 回目: %+v %v（変えないはず）", r, err)
	}
	// 絞ったあとも、この利用者は書ける・消せる
	if err := os.WriteFile(filepath.Join(dir, "new.txt"), []byte("x"), 0o600); err != nil {
		t.Errorf("書けません: %v", err)
	}
	if err := os.Remove(file); err != nil {
		t.Errorf("消せません: %v", err)
	}
}
