package filescan

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// DefenderName は Microsoft Defender の検査器の名前。
const DefenderName = "Microsoft Defender"

// Defender は、Microsoft Defender のコマンド（MpCmdRun.exe）で検査する。
//
// 「-Scan -ScanType 3 -File <場所> -DisableRemediation」で、そのファイル（フォルダなら中のすべて）だけを検査する
// （見つけても Defender は消さない・隔離しない。消すのはこのアプリ。この指定では除外の設定も使われない）。
// 終了コード 0 と「found no threats」の出力がそろったときだけ安全とし、ほかはすべて受け付けない。
// MpCmdRun.exe は Defender の更新で新しい版の場所（Platform の下）に移るため、検査のたびに探す。
type Defender struct {
	path     string
	run      func(ctx context.Context, exe string, args ...string) ([]byte, int, error)
	locate   func() (string, error)
	versions func() (engine, signature, updated string)
}

// NewDefender は Defender の検査器を作る。path は MpCmdRun.exe の場所（空なら探す）。
func NewDefender(path string) *Defender {
	return &Defender{path: path, run: runCommand, locate: locateMpCmdRun, versions: defenderVersions}
}

// Name は検査器の名前。
func (d *Defender) Name() string { return DefenderName }

func (d *Defender) exe() (string, error) {
	if d.path != "" {
		if !fileExists(d.path) {
			return "", errors.New("設定ファイルの file_scan.defender_path に書いた MpCmdRun.exe が見つかりません")
		}
		return d.path, nil
	}
	return d.locate()
}

// Scan は path を検査する。
func (d *Defender) Scan(ctx context.Context, path string) (Result, error) {
	var res Result
	res.Engine, res.Signature, _ = d.versions()
	exe, err := d.exe()
	if err != nil {
		return res, &ScanError{Verdict: VerdictUnavailable, Detail: err.Error()}
	}
	out, code, err := d.run(ctx, exe, "-Scan", "-ScanType", "3", "-File", path, "-DisableRemediation")
	if ctx.Err() != nil {
		return res, ctx.Err()
	}
	if err != nil {
		return res, &ScanError{Verdict: VerdictUnavailable, Detail: "MpCmdRun.exe を起動できません"}
	}
	return res, parseDefender(string(out), code)
}

// Status は、MpCmdRun.exe の有無と、エンジンと定義の版を返す。
func (d *Defender) Status(context.Context) Status {
	st := Status{Name: DefenderName, Kind: "defender"}
	st.EngineVersion, st.SignatureVersion, st.SignatureUpdated = d.versions()
	if _, err := d.exe(); err != nil {
		st.Detail = err.Error()
		return st
	}
	st.Ready = true
	return st
}

var (
	defThreatRe   = regexp.MustCompile(`(?mi)^\s*Threat\s*:\s*(.+?)\s*$`)
	defResourceRe = regexp.MustCompile(`(?mi)^\s*file\s*:\s*(.+?)\s*$`)
	defFoundRe    = regexp.MustCompile(`(?i)found\s+(\d+)\s+threats?`)
	defHRRe       = regexp.MustCompile(`(?i)hr\s*=\s*(0x[0-9a-f]{8})`)
	// defenderOff は、Defender が止まっている・無効（ほかのウイルス対策ソフトに切り替わったなど）を表すエラーの番号
	defenderOff = map[string]bool{"0x800106ba": true, "0x80070422": true, "0x80070426": true}
)

// parseDefender は、MpCmdRun.exe の出力と終了コードから判定する。安全なら nil。
// 出力には検査した場所が入るため、見つけた場所（Resources）のほかは、場所を含めない。
func parseDefender(out string, code int) error {
	var threats, resources []string
	for _, m := range defThreatRe.FindAllStringSubmatch(out, -1) {
		threats = addThreat(threats, m[1])
	}
	for _, m := range defResourceRe.FindAllStringSubmatch(out, -1) {
		if len(resources) < 1000 {
			// 圧縮ファイルの中は「場所->中の名前」と書かれる
			resources = append(resources, strings.TrimSpace(strings.SplitN(m[1], "->", 2)[0]))
		}
	}
	found := 0
	if m := defFoundRe.FindStringSubmatch(out); m != nil {
		found, _ = strconv.Atoi(m[1])
	}
	lower := strings.ToLower(out)
	switch {
	case len(threats) > 0 || found > 0:
		return &ScanError{Verdict: VerdictInfected, Threats: threats, Resources: resources}
	case strings.Contains(lower, "was skipped"):
		return &ScanError{Verdict: VerdictUnavailable, Detail: "除外の設定などのため、検査されませんでした"}
	case code == 0 && strings.Contains(lower, "found no threats"):
		return nil
	}
	if m := defHRRe.FindStringSubmatch(out); m != nil {
		hr := strings.ToLower(m[1])
		if defenderOff[hr] {
			return &ScanError{Verdict: VerdictUnavailable, Detail: "Microsoft Defender が止まっているか、無効になっています（エラーの番号 " + hr + "）"}
		}
		return &ScanError{Verdict: VerdictError, Detail: "エラーの番号 " + hr}
	}
	return &ScanError{Verdict: VerdictError, Detail: "検査の結果を読めません（終了コード " + strconv.Itoa(code) + "）"}
}

// newestPlatform は、Defender の Platform の場所の中で、いちばん新しい版の MpCmdRun.exe を返す（無ければ空）。
func newestPlatform(dir string) string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return ""
	}
	best, bestVer := "", []int(nil)
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		p := filepath.Join(dir, e.Name(), "MpCmdRun.exe")
		if !fileExists(p) {
			continue
		}
		if v := versionParts(e.Name()); best == "" || lessVersion(bestVer, v) {
			best, bestVer = p, v
		}
	}
	return best
}

// versionParts は「4.18.26080.3-0」のような版を数の並びにする（数でない部分は -1）。
func versionParts(s string) []int {
	var out []int
	for _, f := range strings.FieldsFunc(s, func(r rune) bool { return r == '.' || r == '-' }) {
		n, err := strconv.Atoi(f)
		if err != nil {
			n = -1
		}
		out = append(out, n)
	}
	return out
}

func lessVersion(a, b []int) bool {
	for i := 0; i < len(a) || i < len(b); i++ {
		var x, y int
		if i < len(a) {
			x = a[i]
		}
		if i < len(b) {
			y = b[i]
		}
		if x != y {
			return x < y
		}
	}
	return false
}
