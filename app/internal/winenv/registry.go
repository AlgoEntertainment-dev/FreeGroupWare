package winenv

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// RegistrationsFileName は、アプリとインストーラが Windows に登録したもの（ファイアウォールの規則・自動起動のタスク・利用者の Run）の
// 名前の記録（%ProgramData%\Gyomu の下）。アンインストールで、ここにある名前のものを消す（installer/setup.iss）。
// 表示名を変えたあとに作ったものも、記録から消せる。1 行に「種類<TAB>名前」（Run は「run<TAB>利用者の SID<TAB>名前」）。UTF-8（BOM つき）・CRLF。
const RegistrationsFileName = "os-registrations.txt"

// 記録の種類（installer/setup.iss の RemoveRegisteredOSObjects と同じ）。
const (
	RegFirewall = "firewall"
	RegTask     = "task"
	RegRun      = "run"
)

var registrations struct {
	sync.Mutex
	path string
}

// RecordRegistrationsIn は、登録したものの記録の場所を決める（起動のときに main が呼ぶ。空なら記録しない）。
func RecordRegistrationsIn(path string) {
	registrations.Lock()
	defer registrations.Unlock()
	registrations.path = path
}

// recordRegistration は、記録に 1 行を足す（同じ行は足さない）。書けなくても止めない（登録そのものは済んでいる）。
// 名前は sanitizeName を通したもの（引用符は無い）。タブ・改行・引用符を含むものは記録しない。
func recordRegistration(fields ...string) {
	registrations.Lock()
	defer registrations.Unlock()
	path := registrations.path
	if path == "" {
		return
	}
	for _, f := range fields {
		if f == "" || strings.ContainsAny(f, "\t\r\n\"") {
			return
		}
	}
	line := strings.Join(fields, "\t")
	lines := ReadRegistrations(path)
	for _, l := range lines {
		if l == line {
			return
		}
	}
	lines = append(lines, line)
	var b bytes.Buffer
	b.WriteString("\xEF\xBB\xBF")
	for _, l := range lines {
		b.WriteString(l + "\r\n")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b.Bytes(), 0o600); err != nil {
		return
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
	}
}

// ReadRegistrations は、記録の行を読む（BOM と空の行は除く）。無ければ空。
func ReadRegistrations(path string) []string {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	raw = bytes.TrimPrefix(raw, []byte("\xEF\xBB\xBF"))
	var out []string
	for _, l := range strings.Split(string(raw), "\n") {
		if l = strings.TrimRight(l, "\r"); strings.TrimSpace(l) != "" {
			out = append(out, strings.TrimPrefix(l, "\uFEFF"))
		}
	}
	return out
}
