package datalocation

import (
	"os"
	"path/filepath"
	"testing"

	"gyomu/app/internal/branding"
)

func forgetStore(t *testing.T) Store {
	t.Helper()
	return Store{ControlDir: filepath.Join(t.TempDir(), "control"), DBFile: branding.DatabaseFileName, Product: branding.TechnicalID}
}

// DB を作り終える前の保存場所の記録は消し、アプリが作った空のフォルダと目印・挙げたファイルだけを片付ける（次は、はじめての起動の画面）。
func TestForgetUnusedClearsFreshLocation(t *testing.T) {
	s := forgetStore(t)
	root := filepath.Join(t.TempDir(), "data")
	if _, err := s.Initialize(root); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "numbering-issued.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.ForgetUnused(root, "numbering-issued.json"); err != nil {
		t.Fatal(err)
	}
	if p, err := s.ReadPointer(); err != nil || p != nil {
		t.Errorf("記録が残っています: %+v %v", p, err)
	}
	if _, err := s.Resolve(filepath.Join(t.TempDir(), "legacy")); err != ErrNotChosen {
		t.Errorf("次の起動が、はじめての起動になりません: %v", err)
	}
	if _, err := os.Stat(root); err == nil {
		t.Error("アプリが作った空の置き場を片付けていません")
	}
}

// 置き場にほかのファイルがあれば、記録は消しても、置き場には触らない。DB を作り終えた保存場所・別の保存場所の記録は消さない。
func TestForgetUnusedKeepsOthers(t *testing.T) {
	s := forgetStore(t)
	root := filepath.Join(t.TempDir(), "data")
	if _, err := s.Initialize(root); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(root, "attachments", "利用者のファイル.txt")
	if err := os.WriteFile(other, []byte("消さない"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.ForgetUnused(filepath.Join(t.TempDir(), "elsewhere")); err == nil {
		t.Error("別の保存場所の記録を消しました")
	}
	if err := s.ForgetUnused(root); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(other); err != nil {
		t.Error("置き場のほかのファイルを消しました")
	}
	if _, err := os.Stat(filepath.Join(root, markerFile)); err != nil {
		t.Error("ほかのファイルがあるのに、目印を消しました")
	}

	s2 := forgetStore(t)
	root2 := filepath.Join(t.TempDir(), "data2")
	if _, err := s2.Initialize(root2); err != nil {
		t.Fatal(err)
	}
	if err := s2.MarkDatabaseReady(); err != nil {
		t.Fatal(err)
	}
	if err := s2.ForgetUnused(root2); err == nil {
		t.Error("DB を作り終えた保存場所の記録を消しました")
	}
	if p, _ := s2.ReadPointer(); p == nil {
		t.Error("DB を作り終えた保存場所の記録が消えました")
	}
}
