package filescan

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fakeScanner は、この中の試験だけで使う検査器（scantest は filescan を読み込むため、ここでは使えない）。
type fakeScanner struct {
	err    error
	onScan func(path string)
}

func (f *fakeScanner) Name() string { return "内部の試験の検査器" }
func (f *fakeScanner) Scan(_ context.Context, path string) (Result, error) {
	if f.onScan != nil {
		f.onScan(path)
	}
	return Result{}, f.err
}
func (f *fakeScanner) Status(context.Context) Status { return Status{Name: f.Name(), Ready: true} }

const pdfBody = "%PDF-1.7\n1 0 obj\n<<>>\nendobj\n"

func receivePDF(in *Intake) (*File, error) {
	return in.Receive(context.Background(), Request{Name: "a.pdf", Body: strings.NewReader(pdfBody), MaxBytes: 1 << 20, Policy: AllKnown(),
		Channel: ChannelAttachment})
}

func emptyDir(t *testing.T, dir string) {
	t.Helper()
	entries, _ := os.ReadDir(dir)
	if len(entries) != 0 {
		t.Errorf("隔離の場所に残っています: %d 件", len(entries))
	}
}

// Microsoft Defender（MpCmdRun.exe）の出力の読み取り。安全は「終了コード 0 と found no threats」だけ。
func TestParseDefender(t *testing.T) {
	const infected = "Scan starting...\r\nScan finished.\r\nScanning C:\\q\\abc.part found 1 threats.\r\n\r\n" +
		"<===========================LIST OF DETECTED THREATS==========================>\r\n" +
		"----------------------------- Threat information ------------------------------\r\n" +
		"Threat                  : Virus:DOS/EICAR_Test_File\r\nResources               : 1 total\r\n" +
		"    file                : C:\\q\\abc.part\r\n-------------------------------------------------------------------------------\r\n"
	if err := parseDefender("Scan starting...\r\nScan finished.\r\nScanning C:\\q\\abc.part found no threats.\r\n", 0); err != nil {
		t.Errorf("安全のはずが %v", err)
	}
	var se *ScanError
	if err := parseDefender(infected, 2); !errors.As(err, &se) || se.Verdict != VerdictInfected ||
		len(se.Threats) != 1 || se.Threats[0] != "Virus:DOS/EICAR_Test_File" || len(se.Resources) != 1 || se.Resources[0] != `C:\q\abc.part` {
		t.Errorf("見つけたはずが %v（%+v）", err, se)
	}
	for _, c := range []struct {
		out     string
		code    int
		verdict string
	}{
		{"Scanning C:\\q\\abc.part was skipped.\r\n", 0, VerdictUnavailable},
		{"CmdTool: Failed with hr = 0x800106BA. Check C:\\Users\\u\\MpCmdRun.log\r\n", 2, VerdictUnavailable},
		{"CmdTool: Failed with hr = 0x80508023. Check C:\\Users\\u\\MpCmdRun.log\r\n", 2, VerdictError},
		{"", 0, VerdictError},
		{"Scanning C:\\q\\abc.part found no threats.\r\n", 1, VerdictError},
	} {
		err := parseDefender(c.out, c.code)
		if !errors.As(err, &se) || se.Verdict != c.verdict {
			t.Errorf("%q（%d）: %s のはずが %v", c.out, c.code, c.verdict, err)
			continue
		}
		if strings.Contains(se.Detail, `C:\`) {
			t.Errorf("補足に場所が入っています: %q", se.Detail)
		}
	}
}

// MpCmdRun.exe の起動: 見つからない・起動できない・時間切れは受け付けない。引数は決まったもの（ファイル名は入らない）。
func TestDefenderScan(t *testing.T) {
	var gotArgs []string
	d := &Defender{
		locate:   func() (string, error) { return `C:\fake\MpCmdRun.exe`, nil },
		versions: func() (string, string, string) { return "1.1.1", "1.2.3", "" },
		run: func(_ context.Context, exe string, args ...string) ([]byte, int, error) {
			gotArgs = args
			return []byte("Scanning x found no threats."), 0, nil
		},
	}
	res, err := d.Scan(context.Background(), `C:\q\abc.part`)
	if err != nil || res.Engine != "1.1.1" || res.Signature != "1.2.3" {
		t.Errorf("安全のはずが %v（%+v）", err, res)
	}
	if strings.Join(gotArgs, " ") != `-Scan -ScanType 3 -File C:\q\abc.part -DisableRemediation` {
		t.Errorf("引数: %q", gotArgs)
	}
	var se *ScanError
	d.locate = func() (string, error) { return "", errors.New("見つかりません") }
	if _, err := d.Scan(context.Background(), "x"); !errors.As(err, &se) || se.Verdict != VerdictUnavailable {
		t.Errorf("見つからないのに %v", err)
	}
	if st := d.Status(context.Background()); st.Ready || st.Detail == "" || st.EngineVersion != "1.1.1" {
		t.Errorf("状態: %+v", st)
	}
	d.locate = func() (string, error) { return `C:\fake\MpCmdRun.exe`, nil }
	d.run = func(context.Context, string, ...string) ([]byte, int, error) {
		return nil, -1, errors.New("起動できません")
	}
	if _, err := d.Scan(context.Background(), "x"); !errors.As(err, &se) || se.Verdict != VerdictUnavailable {
		t.Errorf("起動できないのに %v", err)
	}
	d.run = func(ctx context.Context, _ string, _ ...string) ([]byte, int, error) {
		<-ctx.Done()
		return nil, 1, nil
	}
	tctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err := d.Scan(tctx, "x"); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("時間切れのはずが %v", err)
	}
}

// Platform の中から、いちばん新しい版の MpCmdRun.exe を選ぶ。
func TestNewestPlatform(t *testing.T) {
	dir := t.TempDir()
	for _, v := range []string{"4.18.2507.9-0", "4.18.26080.3-0", "4.18.26070.9-0", "4.18.99999.1-0-broken"} {
		if err := os.MkdirAll(filepath.Join(dir, v), 0o700); err != nil {
			t.Fatal(err)
		}
		if v != "4.18.99999.1-0-broken" {
			if err := os.WriteFile(filepath.Join(dir, v, "MpCmdRun.exe"), []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	if got := newestPlatform(dir); got != filepath.Join(dir, "4.18.26080.3-0", "MpCmdRun.exe") {
		t.Errorf("選んだ場所: %q", got)
	}
	if got := newestPlatform(filepath.Join(dir, "無い")); got != "" {
		t.Errorf("無い場所で %q", got)
	}
}

// コマンドの検査器: 終了コードで判定し、{file} を検査する場所に置き換える（シェルは通さない）。
func TestCommandScan(t *testing.T) {
	exe := filepath.Join(t.TempDir(), "scan.exe")
	if err := os.WriteFile(exe, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	var gotArgs []string
	out, code := "", 0
	c := NewCommand("ClamAV", exe, []string{"--no-summary", "{file}"}, nil, nil, nil)
	c.run = func(_ context.Context, _ string, args ...string) ([]byte, int, error) {
		gotArgs = args
		return []byte(out), code, nil
	}
	if _, err := c.Scan(context.Background(), `C:\q\abc.part`); err != nil || strings.Join(gotArgs, " ") != `--no-summary C:\q\abc.part` {
		t.Errorf("安全のはずが %v（%q）", err, gotArgs)
	}
	var se *ScanError
	out, code = "C:\\q\\abc.part: Win.Test.EICAR_HDB-1 FOUND\n", 1
	if _, err := c.Scan(context.Background(), "x"); !errors.As(err, &se) || se.Verdict != VerdictInfected ||
		len(se.Threats) != 1 || se.Threats[0] != "Win.Test.EICAR_HDB-1" || se.Resources[0] != `C:\q\abc.part` {
		t.Errorf("見つけたはずが %v（%+v）", err, se)
	}
	out, code = "", 2
	if _, err := c.Scan(context.Background(), "x"); !errors.As(err, &se) || se.Verdict != VerdictError {
		t.Errorf("失敗のはずが %v", err)
	}
	if c.Name() != "ClamAV" {
		t.Errorf("名前: %q", c.Name())
	}
	rel := NewCommand("", "scan.exe", []string{"{file}"}, nil, nil, nil)
	if _, err := rel.Scan(context.Background(), "x"); !errors.As(err, &se) || se.Verdict != VerdictUnavailable {
		t.Errorf("絶対パスでない命令を使いました: %v", err)
	}
}

// ウイルス対策ソフトのリアルタイム保護が、書き込み・読み直し・検査・移動の時点でファイルを止めた・消したときは、「見つかった」として扱う。
func TestRealtimeProtectionCountsAsInfected(t *testing.T) {
	infected := func(t *testing.T, err error) {
		t.Helper()
		var se *ScanError
		if !errors.As(err, &se) || se.Verdict != VerdictInfected || se.Scanner != realtimeName {
			t.Errorf("見つかったとして扱いませんでした: %v", err)
		}
	}
	t.Run("書き込んだ直後に消えた", func(t *testing.T) {
		dir := t.TempDir()
		in := New(Options{Dir: dir, Scanner: &fakeScanner{}})
		in.create = func(p string) (tempFile, error) {
			f, err := os.OpenFile(p, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
			return vanishing{File: f, path: p}, err
		}
		_, err := receivePDF(in)
		infected(t, err)
		emptyDir(t, dir)
	})
	t.Run("検査のあいだに消えた", func(t *testing.T) {
		dir := t.TempDir()
		in := New(Options{Dir: dir, Scanner: &fakeScanner{onScan: func(p string) { _ = os.Remove(p) }}})
		_, err := receivePDF(in)
		infected(t, err)
	})
	t.Run("移すときに消えた", func(t *testing.T) {
		dir := t.TempDir()
		in := New(Options{Dir: dir, Scanner: &fakeScanner{}})
		f, err := receivePDF(in)
		if err != nil {
			t.Fatal(err)
		}
		_ = os.Remove(f.path)
		dst := filepath.Join(t.TempDir(), "a.pdf")
		infected(t, f.MoveTo(context.Background(), dst))
		if _, err := os.Stat(dst); err == nil {
			t.Error("正式な場所にファイルができました")
		}
	})
	t.Run("書き込みを止めた（ERROR_VIRUS_INFECTED）", func(t *testing.T) {
		verr := virusErrForTest()
		if verr == nil {
			t.Skip("この OS には、ウイルス対策ソフトが止めたことを表すエラーの番号がありません")
		}
		dir := t.TempDir()
		in := New(Options{Dir: dir, Scanner: &fakeScanner{}})
		in.create = func(p string) (tempFile, error) {
			f, err := os.OpenFile(p, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
			return failingWrites{File: f, err: verr}, err
		}
		_, err := receivePDF(in)
		infected(t, err)
		emptyDir(t, dir)
	})
}

// vanishing は、閉じたときにファイルが消える（リアルタイム保護が消したことの再現）。
type vanishing struct {
	*os.File
	path string
}

func (v vanishing) Close() error {
	err := v.File.Close()
	_ = os.Remove(v.path)
	return err
}

// failingWrites は、書き込みが決まったエラーで止まる（リアルタイム保護が止めたことの再現）。
type failingWrites struct {
	*os.File
	err error
}

func (f failingWrites) Write([]byte) (int, error) { return 0, f.err }

// 空き容量が足りなければ、書き始める前に断る（ファイルの判定ではないため記録しない）。
func TestCheckSpace(t *testing.T) {
	in := New(Options{Dir: t.TempDir(), Scanner: &fakeScanner{}})
	in.free = func(string) (uint64, error) { return 10 << 20, nil }
	if _, err := receivePDF(in); !errors.Is(err, ErrNoSpace) {
		t.Errorf("空き容量が足りないのに %v", err)
	}
	in.free = func(string) (uint64, error) { return 0, errors.New("調べられません") }
	if f, err := receivePDF(in); err != nil {
		t.Errorf("空き容量を調べられないときは書いてみるはずが %v", err)
	} else {
		f.Discard()
	}
}

// 検査器が見つけた場所（フォルダの検査）を、確かめた場所からの相対の場所にする。
func TestWithin(t *testing.T) {
	root := filepath.Join(t.TempDir(), "restore")
	if rel, ok := within(root, filepath.Join(root, "202609", "a.txt"), true); !ok || rel != "202609/a.txt" {
		t.Errorf("中の場所: %q %v", rel, ok)
	}
	if _, ok := within(root, filepath.Join(filepath.Dir(root), "other", "a.txt"), true); ok {
		t.Error("外の場所を中としました")
	}
	if rel, ok := within(root, strings.ToUpper(root)+string(os.PathSeparator)+"A.TXT", true); !ok || rel != "A.TXT" {
		if os.PathSeparator == '\\' {
			t.Errorf("大文字と小文字だけが違う場所: %q %v", rel, ok)
		}
	}
}
