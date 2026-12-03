package filescan_test

import (
	"errors"
	"os"
	"path/filepath"
	"sort"
	"testing"
	"time"

	"gyomu/app/internal/filescan"
	"gyomu/app/internal/filescan/scantest"
)

func writeFiles(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for name, body := range files {
		p := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// バックアップから戻すファイル: 形式で断るもの・ウイルスが見つかったものを、場所と理由つきで返す（ファイルは動かさない）。
func TestCheckRestoredReportsProblems(t *testing.T) {
	e := newIntake(t, time.Second)
	root := t.TempDir()
	writeFiles(t, root, map[string]string{
		"202609/aaa.pdf":  goodPDF,
		"202609/bbb.exe":  "MZ",
		"202609/ccc.txt":  "メモ " + scantest.Marker,
		"202610/ddd.xlsx": "PK broken",
	})
	err := e.in.CheckRestored(filescan.ContextWithActor(ctx, filescan.Actor{LoginID: "admin"}), root)
	var re *filescan.RestoreError
	if !errors.As(err, &re) || re.Checked != 4 {
		t.Fatalf("受け付けないファイルを通しました: %v", err)
	}
	var got []string
	for _, p := range re.Problems {
		got = append(got, p.Path+" "+p.Verdict)
	}
	sort.Strings(got)
	want := []string{"202609/bbb.exe rejected", "202609/ccc.txt infected", "202610/ddd.xlsx rejected"}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] || got[2] != want[2] {
		t.Errorf("受け付けないファイル: %v", got)
	}
	if _, err := os.Stat(filepath.Join(root, "202609", "ccc.txt")); err != nil {
		t.Errorf("戻すファイルを動かしました: %v", err)
	}
	if n := e.count(t, `SELECT COUNT(*) FROM file_scan WHERE channel = 'restore' AND actor_login_id = 'admin'`); n != 3 {
		t.Errorf("記録の数: %d", n)
	}
}

// 安全なファイルだけなら通す。1 つのファイルも確かめられる。
func TestCheckRestoredAcceptsCleanFiles(t *testing.T) {
	e := newIntake(t, time.Second)
	root := t.TempDir()
	writeFiles(t, root, map[string]string{"202609/aaa.pdf": goodPDF, "202609/bbb.csv": "a,b\r\n1,2\r\n"})
	if err := e.in.CheckRestored(ctx, root); err != nil {
		t.Fatal(err)
	}
	if err := e.in.CheckRestored(ctx, filepath.Join(root, "202609", "aaa.pdf")); err != nil {
		t.Fatal(err)
	}
	if e.sc.Calls() != 2 {
		t.Errorf("フォルダはまとめて 1 回・ファイルは 1 回の検査のはずが %d 回", e.sc.Calls())
	}
}

// 検査器が使えない・時間切れのときは、黙って通さない。
func TestCheckRestoredFailsClosed(t *testing.T) {
	e := newIntake(t, 50*time.Millisecond)
	root := t.TempDir()
	writeFiles(t, root, map[string]string{"aaa.pdf": goodPDF})
	e.sc.Set(filescan.VerdictUnavailable, "止まっています")
	var re *filescan.RestoreError
	if err := e.in.CheckRestored(ctx, root); !errors.As(err, &re) || re.Problems[0].Path != "." || re.Problems[0].Verdict != "unavailable" {
		t.Errorf("検査器が使えないのに通しました: %v", err)
	}
	e.sc.Set("", "")
	e.sc.SetDelay(time.Second)
	if err := e.in.CheckRestored(ctx, root); !errors.As(err, &re) || re.Problems[0].Verdict != "timeout" {
		t.Errorf("時間切れなのに通しました: %v", err)
	}
}
