package datalocation

import (
	"path/filepath"
	"testing"
)

// はじめての起動で作った保存場所と、記録の置き場の権限を絞る（絞り方は Secure に任せる）。
func TestInitializeSecuresNewFolders(t *testing.T) {
	control := filepath.Join(t.TempDir(), "Gyomu")
	root := filepath.Join(t.TempDir(), "AlgoEntertainment", "製品", "data")
	var secured []string
	s := Store{ControlDir: control, DBFile: "gyomu.db", Product: "gyomu", Secure: func(dir string) { secured = append(secured, dir) }}
	if _, err := s.Initialize(root); err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{filepath.Clean(root): false, control: false}
	for _, d := range secured {
		if _, ok := want[d]; ok {
			want[d] = true
		}
	}
	for d, ok := range want {
		if !ok {
			t.Errorf("%s の権限を絞っていません（絞ったもの: %v）", d, secured)
		}
	}
	// Secure が無ければ何もしない（前の版と同じ動き）
	s.Secure = nil
	if _, err := s.Initialize(filepath.Join(t.TempDir(), "other")); err != nil {
		t.Fatal(err)
	}
}
