package documents

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"gyomu/app/internal/filescan"
	"gyomu/app/internal/filescan/scantest"
)

const pdfBody = "%PDF-1.7\n1 0 obj\n<<>>\nendobj\n"

var bg = context.Background()

// newFiles は、差し替えの検査器（本物のウイルス対策ソフトを呼ばない）で確かめる Files を作る。隔離の場所は保存先の外。
func newFiles(t *testing.T, max int64) (*Files, string) {
	t.Helper()
	q := filepath.Join(t.TempDir(), "quarantine")
	return NewFiles(t.TempDir(), max, filescan.New(filescan.Options{Dir: q, Scanner: scantest.New()})), q
}

func put(f *Files, name string, r io.Reader, hint int64) (Stored, error) {
	return f.Put(bg, Upload{Name: name, Body: r, SizeHint: hint})
}

// leftovers は、場所に残ったファイル（受け取りの途中の一時ファイルも含む）。
func leftovers(t *testing.T, root string) []string {
	t.Helper()
	var out []string
	_ = filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			rel, _ := filepath.Rel(root, p)
			out = append(out, filepath.ToSlash(rel))
		}
		return nil
	})
	return out
}

// 受け取ったファイルは、ランダムな保存名で年月のフォルダに置き、SHA-256 と大きさを記録する（利用者のファイル名はパスに使わない）。
func TestPutStoresUnderRandomNameWithChecksum(t *testing.T) {
	f, q := newFiles(t, 1<<20)
	st, err := put(f, `..\..\Windows\規程 第1版.pdf`, strings.NewReader(pdfBody), int64(len(pdfBody)))
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(pdfBody))
	if st.Name != "規程 第1版.pdf" || st.Format.Key != "pdf" || st.Size != int64(len(pdfBody)) || st.SHA256 != hex.EncodeToString(sum[:]) {
		t.Errorf("置いたファイル: %+v", st)
	}
	if !regexp.MustCompile(`^\d{6}/[0-9a-f]{32}\.pdf$`).MatchString(st.StoredName) {
		t.Errorf("保存名: %q", st.StoredName)
	}
	fh, err := f.Open(st.StoredName)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(fh)
	_ = fh.Close()
	if string(got) != pdfBody {
		t.Error("中身が違います")
	}
	if l := leftovers(t, f.Root()); len(l) != 1 || l[0] != st.StoredName {
		t.Errorf("残ったファイル: %v", l)
	}
	if l := leftovers(t, q); len(l) != 0 {
		t.Errorf("隔離の場所に残っています: %v", l)
	}
}

// 上限を超えた・空・禁止の形式・中身の形式が合わない・名前が正しくない・ウイルスが見つかったときは、何も残さない。
func TestPutLeavesNothingWhenRejected(t *testing.T) {
	f, q := newFiles(t, 64)
	for _, c := range []struct {
		name, body string
		want       error
	}{
		{"大きい.pdf", pdfBody + strings.Repeat("x", 100), ErrTooLarge},
		{"空.pdf", "", ErrEmpty},
		{"setup.exe", "MZ", ErrDangerous},
		{"マクロ.xlsm", "PK", ErrMacro},
		{"偽物.pdf", "MZ\x90\x00", ErrFormatMismatch},
		{"請求書.exe.pdf", pdfBody, ErrDangerous},
		{".pdf", pdfBody, ErrBadName},
		{"   .pdf", pdfBody, ErrBadName},
		{"", pdfBody, ErrBadName},
		{"感染.pdf", pdfBody + scantest.Marker, filescan.ErrUnsafe},
	} {
		if _, err := put(f, c.name, strings.NewReader(c.body), 0); !errors.Is(err, c.want) {
			t.Errorf("%q: %v（%v のはず）", c.name, err, c.want)
		}
	}
	// 送られてくる大きさが上限を超えると分かっていれば、受け取る前に断る
	if _, err := put(f, "大きい.pdf", strings.NewReader(pdfBody), 1<<30); !errors.Is(err, ErrTooLarge) {
		t.Errorf("大きさが分かっているとき: %v", err)
	}
	if l := leftovers(t, f.Root()); len(l) != 0 {
		t.Errorf("断ったのにファイルが残っています: %v", l)
	}
	if l := leftovers(t, q); len(l) != 0 {
		t.Errorf("隔離の場所に残っています: %v", l)
	}
}

// 受け取りの口を組み立てていなければ、検査を省かずに受け付けない。
func TestPutWithoutIntakeRejects(t *testing.T) {
	f := NewFiles(t.TempDir(), 1<<20, nil)
	var se *filescan.ScanError
	if _, err := put(f, "規程.pdf", strings.NewReader(pdfBody), 0); !errors.As(err, &se) || se.Verdict != filescan.VerdictUnavailable {
		t.Errorf("受け取りの口が無いのに %v", err)
	}
	if l := leftovers(t, f.Root()); len(l) != 0 {
		t.Errorf("ファイルが残っています: %v", l)
	}
}

// 名前は、フォルダの部分・Windows で使えない文字・予約された名前を整える（パスには使わない）。
func TestCleanFileName(t *testing.T) {
	for in, want := range map[string]string{
		`C:\Users\a\見積.pdf`: "見積.pdf", "../../etc/passwd.csv": "passwd.csv", "a:b*c?d.pdf": "a_b_c_d.pdf",
		"CON.pdf": "CON_.pdf", "nul.csv": "nul_.csv", "資料\x00\x07.pdf": "資料.pdf", " 規程.pdf. ": "規程.pdf", ".hidden.pdf": "hidden.pdf",
	} {
		if got := CleanFileName(in); got != want {
			t.Errorf("%q → %q（%q のはず）", in, got, want)
		}
	}
	if got := TitleFromFileName("手順書 v2.docx"); got != "手順書 v2" {
		t.Errorf("資料名: %q", got)
	}
}

// 通信が途中で切れたアップロードは、途中まで受け取ったものを残さない。
func TestPutInterruptedUploadLeavesNothing(t *testing.T) {
	f, q := newFiles(t, 1<<20)
	r := io.MultiReader(strings.NewReader("%PDF-1.7\n"), &failingReader{err: io.ErrUnexpectedEOF})
	if _, err := put(f, "途中.pdf", r, 0); !errors.Is(err, ErrInterrupted) {
		t.Fatalf("途中で切れたとき: %v", err)
	}
	if l := append(leftovers(t, f.Root()), leftovers(t, q)...); len(l) != 0 {
		t.Errorf("途中のファイルが残っています: %v", l)
	}
}

type failingReader struct{ err error }

func (r *failingReader) Read([]byte) (int, error) { return 0, r.err }

// DB の値が汚されても、保存先の外・受け取りの途中のファイルは開かない。
func TestOpenRefusesPathTraversal(t *testing.T) {
	root := t.TempDir()
	f := NewFiles(root, 1<<20, nil)
	outside := filepath.Join(filepath.Dir(root), "outside.txt")
	_ = os.WriteFile(outside, []byte("secret"), 0o600)
	t.Cleanup(func() { _ = os.Remove(outside) })
	for _, bad := range []string{"../outside.txt", `..\outside.txt`, "/etc/passwd", `C:\Windows\win.ini`, "202609/../../outside.txt",
		".incoming/abc.part", "", "."} {
		if fh, err := f.Open(bad); err == nil {
			_ = fh.Close()
			t.Errorf("%q を開けました", bad)
		}
	}
}

// 前の版の受け取りの途中で止まった一時ファイルは、古いものだけを片付ける。
func TestCleanupIncomingRemovesOnlyOldParts(t *testing.T) {
	root := t.TempDir()
	f := NewFiles(root, 1<<20, nil)
	dir := filepath.Join(root, ".incoming")
	_ = os.MkdirAll(dir, 0o700)
	old, fresh := filepath.Join(dir, "old.part"), filepath.Join(dir, "fresh.part")
	_ = os.WriteFile(old, []byte("x"), 0o600)
	_ = os.WriteFile(fresh, []byte("x"), 0o600)
	past := time.Now().Add(-48 * time.Hour)
	_ = os.Chtimes(old, past, past)
	if n := f.CleanupIncoming(24 * time.Hour); n != 1 {
		t.Errorf("片付けた数: %d", n)
	}
	if _, err := os.Stat(old); err == nil {
		t.Error("古い一時ファイルが残っています")
	}
	if _, err := os.Stat(fresh); err != nil {
		t.Error("新しい一時ファイル（受け取りの途中かもしれない）を消しました")
	}
}
