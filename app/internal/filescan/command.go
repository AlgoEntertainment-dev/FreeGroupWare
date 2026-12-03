package filescan

import (
	"context"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

// Command は、差し替え用のコマンドの検査器（ほかのウイルス対策ソフトの検査の命令。ClamAV の clamdscan など）。
//
// 引数の {file} を、検査するファイル（受け取りの隔離の場所の、ランダムな名前）の場所に置き換えて、シェルを通さずに起動する
// （利用者のファイル名は命令に入れない）。終了コードで判定する: CleanCodes なら安全、InfectedCodes なら見つけた。
// ほかの終了コード・起動できない・時間切れは、すべて受け付けない。
type Command struct {
	label         string
	path          string
	args          []string
	cleanCodes    []int
	infectedCodes []int
	versionArgs   []string

	run func(ctx context.Context, exe string, args ...string) ([]byte, int, error)

	mu        sync.Mutex
	version   string
	versionAt time.Time
}

// NewCommand は Command の検査器を作る。clean・infected が空なら [0]・[1]。versionArgs は版を表示する引数（任意）。
func NewCommand(label, path string, args []string, clean, infected []int, versionArgs []string) *Command {
	if len(clean) == 0 {
		clean = []int{0}
	}
	if len(infected) == 0 {
		infected = []int{1}
	}
	return &Command{label: label, path: path, args: args, cleanCodes: clean, infectedCodes: infected,
		versionArgs: versionArgs, run: runCommand}
}

// Name は検査器の名前（設定の名前。無ければ命令のファイル名）。
func (c *Command) Name() string {
	if c.label != "" {
		return c.label
	}
	return filepath.Base(c.path)
}

func (c *Command) check() error {
	switch {
	case c.path == "" || !filepath.IsAbs(c.path):
		return fmt.Errorf("検査の命令は、実行ファイルの絶対パスで指定してください（設定ファイルの file_scan.command）")
	case !fileExists(c.path):
		return fmt.Errorf("検査の命令（%s）が見つかりません", filepath.Base(c.path))
	}
	return nil
}

// Scan は path を検査する。
func (c *Command) Scan(ctx context.Context, path string) (Result, error) {
	c.mu.Lock()
	res := Result{Engine: c.version}
	c.mu.Unlock()
	if err := c.check(); err != nil {
		return res, &ScanError{Verdict: VerdictUnavailable, Detail: err.Error()}
	}
	args := make([]string, len(c.args))
	for i, a := range c.args {
		args[i] = strings.ReplaceAll(a, "{file}", path)
	}
	out, code, err := c.run(ctx, c.path, args...)
	if ctx.Err() != nil {
		return res, ctx.Err()
	}
	if err != nil {
		return res, &ScanError{Verdict: VerdictUnavailable, Detail: fmt.Sprintf("検査の命令（%s）を起動できません", filepath.Base(c.path))}
	}
	switch {
	case containsInt(c.cleanCodes, code):
		return res, nil
	case containsInt(c.infectedCodes, code):
		threats, resources := parseFound(string(out))
		return res, &ScanError{Verdict: VerdictInfected, Threats: threats, Resources: resources}
	}
	return res, &ScanError{Verdict: VerdictError, Detail: fmt.Sprintf("検査の命令が失敗しました（終了コード %d）", code)}
}

// Status は、命令の有無と版（VersionArgs があれば、1 時間ごとに読み直す）を返す。
func (c *Command) Status(ctx context.Context) Status {
	st := Status{Name: c.Name(), Kind: "command"}
	if err := c.check(); err != nil {
		st.Detail = err.Error()
		return st
	}
	st.Ready = true
	st.EngineVersion = c.refreshVersion(ctx)
	return st
}

func (c *Command) refreshVersion(ctx context.Context) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.versionArgs) == 0 || time.Since(c.versionAt) < time.Hour {
		return c.version
	}
	vctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	c.versionAt = time.Now()
	if out, code, err := c.run(vctx, c.path, c.versionArgs...); err == nil && code == 0 {
		for _, line := range strings.Split(string(out), "\n") {
			if v := cleanText(line, 100); v != "" {
				c.version = v
				break
			}
		}
	}
	return c.version
}

// foundRe は「場所: 脅威の名前 FOUND」の行（ClamAV などの書き方）。場所に「C:」の「:」があるため、最後の「:」で切る。
var foundRe = regexp.MustCompile(`(?m)^(.*):\s*([^:\r\n]*?\S)\s+FOUND\s*$`)

// parseFound は、見つけた脅威の名前と場所を出力から取り出す（取り出せなくても、終了コードで見つけたと判定する）。
func parseFound(out string) (threats, resources []string) {
	for _, m := range foundRe.FindAllStringSubmatch(out, -1) {
		threats = addThreat(threats, m[2])
		if len(resources) < 1000 {
			resources = append(resources, strings.TrimSpace(m[1]))
		}
	}
	return threats, resources
}

func containsInt(list []int, v int) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}
