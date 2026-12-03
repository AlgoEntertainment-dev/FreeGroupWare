package main_test

// 知らない指示・打ち間違いで、**本物の実行ファイル**が業務サーバーとして起動してしまわないことの回帰試験。
//
// 起きたこと（2026-09-17）: `gyomu read-only -on` で業務サーバーが起動し、待受の口を掴み、
// root の持ち場に新しい置き場を作った。次の 4 つを、本物の実行ファイルで確かめる。
//
//  1. 使い方が**標準エラー**に出る
//  2. 終了の番号が 0 以外
//  3. 待受の口を掴まない（すぐ終わる）
//  4. 業務データの置き場・設定ファイルを新しく作らない

import (
	"bytes"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

var (
	buildOnce sync.Once
	builtPath string
	buildErr  error
)

// realBinary は、この試験で使う**本物の実行ファイル**を 1 回だけ作る。
func realBinary(t *testing.T) string {
	t.Helper()
	buildOnce.Do(func() {
		dir, err := os.MkdirTemp("", "gyomu-cli-args-")
		if err != nil {
			buildErr = err
			return
		}
		out := filepath.Join(dir, "gyomu")
		if runtime.GOOS == "windows" {
			out += ".exe"
		}
		cmd := exec.Command("go", "build", "-o", out, ".")
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		if err := cmd.Run(); err != nil {
			buildErr = err
			t.Logf("go build: %s", stderr.String())
			return
		}
		builtPath = out
	})
	if buildErr != nil {
		t.Skipf("実行ファイルを作れないため飛ばします: %v", buildErr)
	}
	return builtPath
}

// runCLI は、空の置き場・空の設定の場所で、本物の実行ファイルを動かす。
func runCLI(t *testing.T, args ...string) (code int, stdout, stderr string, dataDir string, homeDir string) {
	t.Helper()
	bin := realBinary(t)
	root := t.TempDir()
	dataDir = filepath.Join(root, "data")
	homeDir = filepath.Join(root, "home")
	for _, d := range []string{dataDir, homeDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	// 待受の口を掴んだらすぐ分かるように、空いている番号を渡す
	port := freePort(t)
	cmd := exec.Command(bin, args...)
	cmd.Env = append(os.Environ(),
		"GYOMU_DATA_DIR="+dataDir,
		"GYOMU_LISTEN_ADDR="+port,
		"HOME="+homeDir,
		"USERPROFILE="+homeDir,
		"APPDATA="+filepath.Join(homeDir, "AppData", "Roaming"),
		"LOCALAPPDATA="+filepath.Join(homeDir, "AppData", "Local"),
		"XDG_CONFIG_HOME="+filepath.Join(homeDir, ".config"),
	)
	var so, se bytes.Buffer
	cmd.Stdout, cmd.Stderr = &so, &se
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		} else if err != nil {
			t.Fatalf("動かせません: %v", err)
		}
	case <-time.After(30 * time.Second):
		_ = cmd.Process.Kill()
		t.Fatalf("終わりません（サーバーとして起動した疑い）: %v", args)
	}
	return code, so.String(), se.String(), dataDir, homeDir
}

func freePort(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	l.Close()
	return addr
}

// countFiles は、その下にできたファイル・フォルダの数（本体は数えない）。
func countFiles(t *testing.T, dir string) int {
	t.Helper()
	n := 0
	filepath.Walk(dir, func(p string, info os.FileInfo, err error) error {
		if err != nil || p == dir {
			return nil
		}
		n++
		return nil
	})
	return n
}

func TestUnknownSubcommandDoesNotStartServer(t *testing.T) {
	cases := []struct {
		name string
		args []string
	}{
		{"無いサブコマンド（今回の事故そのもの）", []string{"read-only", "-on"}},
		{"無いサブコマンド（ほかの言い方）", []string{"serve"}},
		{"サブコマンドの打ち間違い", []string{"storage-reconcil", "-db", "x.db"}},
		{"余計な言葉だけ", []string{"on"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			code, stdout, stderr, dataDir, homeDir := runCLI(t, c.args...)
			if code == 0 {
				t.Fatalf("終了の番号が 0 でした（0 以外であるべき）: %v", c.args)
			}
			if !strings.Contains(stderr, "使い方") {
				t.Fatalf("標準エラーに使い方が出ていません: %q", stderr)
			}
			if !strings.Contains(stderr, "アプリは起動していません") {
				t.Fatalf("起動していないことの断りが出ていません: %q", stderr)
			}
			if strings.Contains(stdout, "起動しています") || strings.Contains(stderr, "起動しています") {
				t.Fatalf("サーバーとして起動しています: %q %q", stdout, stderr)
			}
			if n := countFiles(t, dataDir); n != 0 {
				t.Fatalf("業務データの置き場に %d 個できました（0 であるべき）", n)
			}
			if n := countFiles(t, homeDir); n != 0 {
				t.Fatalf("設定の置き場に %d 個できました（0 であるべき）", n)
			}
		})
	}
}

func TestUnknownFlagDoesNotStartServer(t *testing.T) {
	for _, args := range [][]string{{"-nosuchflag"}, {"-versionn"}, {"-config"}} {
		code, _, stderr, dataDir, homeDir := runCLI(t, args...)
		if code == 0 {
			t.Fatalf("終了の番号が 0 でした: %v", args)
		}
		if strings.TrimSpace(stderr) == "" {
			t.Fatalf("標準エラーに何も出ていません: %v", args)
		}
		if n := countFiles(t, dataDir); n != 0 {
			t.Fatalf("置き場に %d 個できました: %v", n, args)
		}
		if n := countFiles(t, homeDir); n != 0 {
			t.Fatalf("設定の置き場に %d 個できました: %v", n, args)
		}
	}
}

// 正しい使い方は、これまでどおり動くこと（守りが行きすぎていないことの確かめ）。
func TestKnownFlagsStillWork(t *testing.T) {
	code, stdout, stderr, dataDir, _ := runCLI(t, "-version")
	if code != 0 {
		t.Fatalf("-version が %d で終わりました: %q", code, stderr)
	}
	if !strings.Contains(stdout, "version") {
		t.Fatalf("版が出ていません: %q", stdout)
	}
	if n := countFiles(t, dataDir); n != 0 {
		t.Fatalf("-version で置き場に %d 個できました", n)
	}
}
