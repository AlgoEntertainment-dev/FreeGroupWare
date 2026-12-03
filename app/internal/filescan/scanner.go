package filescan

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"strings"
	"time"
	"unicode"
)

// Scanner はウイルスの検査器。Microsoft Defender（MpCmdRun.exe）と、差し替え用のコマンドの検査器がある（試験では差し替える）。
type Scanner interface {
	// Name は検査器の名前（記録と管理者への案内に使う）
	Name() string
	// Scan は path のファイル（フォルダなら中のすべて）を検査する。安全なら nil を返す。
	// 見つけた・使えない・失敗のときは *ScanError を返す（Verdict でどれかを表す）。ctx の期限（時間の上限）を守ること
	Scan(ctx context.Context, path string) (Result, error)
	// Status は検査器の状態（管理の画面に出す）。検査はしない
	Status(ctx context.Context) Status
}

// Result は、検査に使ったエンジンと定義の版（記録に残す。分からなければ空）。
type Result struct {
	Engine    string
	Signature string
}

// Status は検査器の状態。
type Status struct {
	Name string `json:"name"`
	// Kind は検査器の種類（defender・command・unavailable・test）
	Kind string `json:"kind"`
	// Ready は、検査器が見つかって、検査を頼める状態か（実際に検査できるかは、試しの検査 Probe で確かめる）
	Ready bool `json:"ready"`
	// Detail は、使えない理由・補足（管理者向け。受け取ったファイルの場所は入れない）
	Detail           string `json:"detail,omitempty"`
	EngineVersion    string `json:"engine_version,omitempty"`
	SignatureVersion string `json:"signature_version,omitempty"`
	// SignatureUpdated は、定義を更新した日時（RFC 3339。分からなければ空）
	SignatureUpdated string `json:"signature_updated,omitempty"`
}

// Unavailable は、使える検査器が無いときの検査器。どのファイルも受け付けない（検査を省いて受け付けることはしない）。
type Unavailable struct {
	// Reason は使えない理由（管理者向け）
	Reason string
}

// Name は検査器の名前。
func (u Unavailable) Name() string { return "（使える検査器がありません）" }

// Scan は、いつも「検査器を使えない」を返す。
func (u Unavailable) Scan(context.Context, string) (Result, error) {
	return Result{}, &ScanError{Verdict: VerdictUnavailable, Detail: u.Reason}
}

// Status は、使えないことと、その理由を返す。
func (u Unavailable) Status(context.Context) Status {
	return Status{Name: u.Name(), Kind: "unavailable", Detail: u.Reason}
}

// runCommand は、検査の命令をシェルを通さずに起動し、出力（先頭の 64KB まで）と終了コードを返す。
// 起動できなかったときは、終了コード -1 とエラーを返す。
func runCommand(ctx context.Context, exe string, args ...string) ([]byte, int, error) {
	cmd := exec.CommandContext(ctx, exe, args...)
	hideWindow(cmd)
	out := &capped{max: 64 << 10}
	cmd.Stdout, cmd.Stderr = out, out
	// 検査器が子のプロセスを残しても、止めたあとに待ち続けない
	cmd.WaitDelay = 5 * time.Second
	err := cmd.Run()
	var ee *exec.ExitError
	switch {
	case errors.As(err, &ee):
		return out.Bytes(), ee.ExitCode(), nil
	case err != nil:
		return out.Bytes(), -1, err
	}
	return out.Bytes(), 0, nil
}

// capped は、先頭の max バイトまでだけを残す書き込み先（検査器の出力でメモリを使いすぎない）。
type capped struct {
	bytes.Buffer
	max int
}

func (c *capped) Write(p []byte) (int, error) {
	if room := c.max - c.Len(); room > 0 {
		if len(p) > room {
			c.Buffer.Write(p[:room])
		} else {
			c.Buffer.Write(p)
		}
	}
	return len(p), nil
}

func fileExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.Mode().IsRegular()
}

// cleanText は、検査器の出力から取った文字（脅威の名前など）を、記録と画面に出せる形にする
// （制御文字・見えない書式の文字を除き、max 文字までにする）。
func cleanText(s string, max int) string {
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || unicode.Is(unicode.Cf, r) {
			return -1
		}
		return r
	}, strings.ToValidUTF8(s, ""))
	s = strings.TrimSpace(s)
	if r := []rune(s); len(r) > max {
		s = string(r[:max]) + "…"
	}
	return s
}

// addThreat は、脅威の名前を重ねずに足す（10 件まで）。
func addThreat(list []string, name string) []string {
	name = cleanText(name, 200)
	if name == "" || len(list) >= 10 {
		return list
	}
	for _, t := range list {
		if t == name {
			return list
		}
	}
	return append(list, name)
}
