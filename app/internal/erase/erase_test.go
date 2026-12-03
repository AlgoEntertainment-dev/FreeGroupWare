package erase

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"

	"gyomu/app/internal/datalocation"
)

// 会社のデータの全消去の試験。消すのは、試験ごとの一時フォルダ（t.TempDir）の中だけ。

// fakeEnv は、この PC に関わらない「消してはいけない場所」（試験用）。
func fakeEnv() Env {
	return Env{
		ProgramDir:   `C:\Tools\Gyomu`,
		WinDir:       `C:\Windows`,
		ProgramFiles: []string{`C:\Program Files`, `C:\Program Files (x86)`},
		ProgramData:  `C:\ProgramData`,
		UserProfile:  `C:\Users\tester`,
		UsersRoot:    `C:\Users`,
	}
}

func windowsOnly(t *testing.T) {
	t.Helper()
	if runtime.GOOS != "windows" {
		t.Skip("Windows だけの試験です")
	}
}

func write(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func exists(p string) bool {
	_, err := os.Lstat(p)
	return err == nil
}

// junction は、一時フォルダの中にジャンクションを作る（先も一時フォルダ）。
func junction(t *testing.T, link, target string) {
	t.Helper()
	out, err := exec.Command("cmd", "/c", "mklink", "/J", link, target).CombinedOutput()
	if err != nil {
		t.Fatalf("ジャンクションを作れません: %v %s", err, out)
	}
}

// fixture は、試験の業務データの場所（新しい並び）と、その外の見張りのファイル。
type fixture struct {
	ls      datalocation.Store
	base    string // 業務データの場所の親
	root    string // 業務データの場所
	outside string // 業務データの場所の外（ジャンクションの先）
}

// v2Targets は、newV2 で作る、消すものの名前。
var v2Targets = []string{".work-1234", "attachments", "backup-protection.json", "database", "lan-https", "mail-attachments",
	"numbering-issued.json", "quarantine", "restore-pending", "search", "shared-documents", "updates"}

// v2Sentinels は、消してはいけないファイル（業務データの場所の中の知らないもの・バックアップと、その外）。
func (f *fixture) sentinels() []string {
	return []string{
		filepath.Join(f.root, "backups", "gyomu-backup-1.zip"),
		filepath.Join(f.root, "notes.txt"),
		filepath.Join(f.root, "other-app", "data.bin"),
		filepath.Join(f.base, "sibling", "keep.txt"),
		filepath.Join(f.base, "parent-keep.txt"),
		filepath.Join(f.outside, "keep.txt"),
	}
}

func newV2(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{
		ls:   datalocation.Store{ControlDir: filepath.Join(t.TempDir(), "control"), DBFile: "gyomu.db", Product: "gyomu"},
		base: t.TempDir(), outside: t.TempDir(),
	}
	f.root = filepath.Join(f.base, "data")
	if _, err := f.ls.Initialize(f.root); err != nil {
		t.Fatal(err)
	}
	for rel, body := range map[string]string{
		"database/gyomu.db": "db", "database/gyomu.db-wal": "wal", "database/pre-migrate/pre-migrate-0001.db": "pre",
		"attachments/202609/a.pdf": "a", "shared-documents/1/v1.pdf": "v1", "quarantine/q.bin": "q",
		"mail-attachments/m.bin": "m", "search/index.db": "s", "lan-https/ca.pem": "ca", "updates/u.bin": "u",
		".work-1234/tmp.bin": "w", "restore-pending/x.bin": "r", "numbering-issued.json": "{}", "backup-protection.json": "{}",
		// 消さないもの（バックアップ・知らないファイル・ほかの製品のフォルダ）
		"backups/gyomu-backup-1.zip": "zip", "notes.txt": "keep", "other-app/data.bin": "keep",
	} {
		write(t, filepath.Join(f.root, filepath.FromSlash(rel)), body)
	}
	// 業務データの場所の外（兄弟のフォルダ・親のフォルダ・ジャンクションの先）の見張りのファイル
	write(t, filepath.Join(f.base, "sibling", "keep.txt"), "sibling")
	write(t, filepath.Join(f.base, "parent-keep.txt"), "parent")
	write(t, filepath.Join(f.outside, "keep.txt"), "outside")
	return f
}

func (f *fixture) plan(t *testing.T) *Plan {
	t.Helper()
	p, err := MakePlan(f.root, datalocation.LayoutV2, Options{Store: f.ls, Env: fakeEnv(), BackupDirs: []string{`E:\gyomu-backups`}})
	if err != nil {
		t.Fatalf("計画を作れません: %v", err)
	}
	return p
}

func (f *fixture) schedule(t *testing.T) *Plan {
	t.Helper()
	p := f.plan(t)
	if _, err := Schedule(f.ls.ControlDir, p, "gyomu", Meta{RequestedBy: "admin"}); err != nil {
		t.Fatal(err)
	}
	return p
}

func names(ts []Target) []string {
	out := make([]string, 0, len(ts))
	for _, t := range ts {
		out = append(out, t.Rel)
	}
	sort.Strings(out)
	return out
}

func (f *fixture) remainingTargets() []string {
	var out []string
	for _, rel := range v2Targets {
		if exists(filepath.Join(f.root, filepath.FromSlash(rel))) {
			out = append(out, rel)
		}
	}
	return out
}

func (f *fixture) sentinelsSurvive(t *testing.T) {
	t.Helper()
	for _, p := range f.sentinels() {
		if b, err := os.ReadFile(p); err != nil || len(b) == 0 {
			t.Errorf("消してはいけないファイルが消えました: %s (%v)", p, err)
		}
	}
}

// 業務データの場所として、危ない場所・曖昧な場所は、すべて断る。
func TestCheckRootRefusesDangerousPlaces(t *testing.T) {
	windowsOnly(t)
	env := fakeEnv()
	for _, p := range []string{
		"", " ", "data", `.\data`, `\data`,
		`C:\`, `D:\`, `C:`, `\\server\share`, `\\server\share\`,
		`C:\Windows`, `C:\Windows\System32\gyomu`, `c:\windows\temp`,
		`C:\Program Files`, `C:\Program Files\Gyomu\data`, `C:\Program Files (x86)`, `C:\Program Files (x86)\Gyomu`,
		`C:\ProgramData`, `c:\programdata\`,
		`C:\Users`, `C:\Users\tester`, `C:\Users\someone`,
		`C:\Tools\Gyomu`, `C:\Tools\Gyomu\data`, `C:\Tools`,
		`C:\Work\..\Windows`, `C:\Work\.\data`, `C:\Work\data\..`,
	} {
		if err := CheckRoot(p, env); err == nil {
			t.Errorf("%q を、消してよい業務データの場所としました", p)
		}
	}
	ok := t.TempDir()
	if err := CheckRoot(ok, env); err != nil {
		t.Errorf("ふつうのフォルダを断りました: %v", err)
	}
	// 業務データの場所そのものがジャンクションなら断る（先がふつうのフォルダでも）
	link := filepath.Join(t.TempDir(), "link")
	junction(t, link, ok)
	if err := CheckRoot(link, env); err == nil || !strings.Contains(err.Error(), "リンク") {
		t.Errorf("ジャンクションの場所を断りませんでした: %v", err)
	}
	// ファイル・無い場所も断る
	file := filepath.Join(ok, "file.txt")
	write(t, file, "x")
	for _, p := range []string{file, filepath.Join(ok, "missing")} {
		if err := CheckRoot(p, env); err == nil {
			t.Errorf("%s を業務データの場所としました", p)
		}
	}
}

// 消すものは、業務データの場所の直下の決まった名前だけ（ほかの名前・深い場所・「..」は断る）。
func TestCheckTargetRefusesOtherNames(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "backups", "b.zip"), "b")
	write(t, filepath.Join(root, "unknown", "x"), "x")
	write(t, filepath.Join(root, "attachments", "sub", "x"), "x")
	for _, rel := range []string{"", "..", "../x", "a/../b", `attachments\sub`, "/abs", "C:x", "attachments/sub", "unknown", "backups", "data-location.json"} {
		if _, _, err := checkTarget(root, datalocation.LayoutV2, "gyomu.db", rel); err == nil {
			t.Errorf("%q を消してよいとしました", rel)
		}
	}
	if _, _, err := checkTarget(root, datalocation.LayoutV2, "gyomu.db", "attachments"); err != nil {
		t.Errorf("決まった名前を断りました: %v", err)
	}
}

// 計画は、決まった名前のものだけを消すものに入れ、バックアップ・知らないものは残すものに入れる。記録の置き場を業務データの場所の中にはしない。
func TestMakePlanListsOnlyKnownNames(t *testing.T) {
	windowsOnly(t)
	f := newV2(t)
	p := f.plan(t)
	if got := names(p.Targets); strings.Join(got, ",") != strings.Join(v2Targets, ",") {
		t.Errorf("消すもの: %v\n  （%v のはず）", got, v2Targets)
	}
	if got := names(p.Kept); strings.Join(got, ",") != "backups,notes.txt,other-app" {
		t.Errorf("残すもの: %v", got)
	}
	if len(p.BackupDirs) != 2 || p.Hash == "" || p.TotalFiles != 14 {
		t.Errorf("計画: バックアップ %v・印 %q・ファイル %d", p.BackupDirs, p.Hash, p.TotalFiles)
	}
	// 手順の記録は、業務データの場所の中には置かない
	if _, err := Schedule(filepath.Join(f.root, "control"), p, "gyomu", Meta{}); err == nil {
		t.Error("業務データの場所の中に手順の記録を書きました")
	}
	// 別の製品の目印・記録と合わない場所は、計画も作らない
	other := f.ls
	other.Product = "another-product"
	if _, err := MakePlan(f.root, datalocation.LayoutV2, Options{Store: other, Env: fakeEnv()}); err == nil {
		t.Error("ほかの製品の目印の場所で計画を作りました")
	}
	if _, err := MakePlan(f.base, datalocation.LayoutV2, Options{Store: f.ls, Env: fakeEnv()}); err == nil {
		t.Error("業務データの場所の親で計画を作りました")
	}
}

// 消すものの中にリンクがあれば、計画の段階で止める（何も消さない）。
func TestMakePlanRefusesLinks(t *testing.T) {
	windowsOnly(t)
	f := newV2(t)
	junction(t, filepath.Join(f.root, "shared-documents", "link"), f.outside)
	if _, err := MakePlan(f.root, datalocation.LayoutV2, Options{Store: f.ls, Env: fakeEnv()}); err == nil || !strings.Contains(err.Error(), "リンク") {
		t.Errorf("中にジャンクションがあるのに計画を作りました: %v", err)
	}
	g := newV2(t)
	if err := os.RemoveAll(filepath.Join(g.root, "quarantine")); err != nil {
		t.Fatal(err)
	}
	junction(t, filepath.Join(g.root, "quarantine"), g.outside)
	if _, err := MakePlan(g.root, datalocation.LayoutV2, Options{Store: g.ls, Env: fakeEnv()}); err == nil || !strings.Contains(err.Error(), "リンク") {
		t.Errorf("決まった名前がジャンクションなのに計画を作りました: %v", err)
	}
	if len(f.remainingTargets()) != len(v2Targets) || len(g.remainingTargets()) != len(v2Targets) {
		t.Error("計画を作るだけで消えました")
	}
	f.sentinelsSurvive(t)
	g.sentinelsSurvive(t)
}

// 予約して起動の段階で消すと、消すものだけが消え、場所の外・バックアップ・知らないもの・ジャンクションの先は残る。
// 目印と保存場所の記録も消え、次の起動は、はじめての起動になる。
func TestExecuteErasesOnlyTheTargets(t *testing.T) {
	windowsOnly(t)
	f := newV2(t)
	f.schedule(t)
	// 予約のあとで、消すものの中に、外を指すジャンクションができた（たどらずに、リンクだけを外す）
	junction(t, filepath.Join(f.root, "attachments", "202609", "link"), f.outside)
	res, err := Execute(ExecOptions{Store: f.ls, Env: fakeEnv()})
	if err != nil {
		t.Fatalf("消せません: %v", err)
	}
	if left := f.remainingTargets(); len(left) > 0 {
		t.Errorf("消えていないもの: %v", left)
	}
	f.sentinelsSurvive(t)
	if exists(filepath.Join(f.root, "data-location.json")) {
		t.Error("目印が残っています")
	}
	if p, err := f.ls.ReadPointer(); err != nil || p != nil {
		t.Errorf("保存場所の記録が残っています: %+v %v", p, err)
	}
	if _, err := f.ls.Resolve(t.TempDir()); !errors.Is(err, datalocation.ErrNotChosen) {
		t.Errorf("次の起動が、はじめての起動になりません: %v", err)
	}
	if len(res.Erased) != len(v2Targets) || len(res.NotErased) != 0 || len(res.BackupDirs) != 2 {
		t.Errorf("結果: 消した %d・消せなかった %d・バックアップ %v", len(res.Erased), len(res.NotErased), res.BackupDirs)
	}
	if res.Incomplete || !strings.Contains(res.Message, "消しました") {
		t.Errorf("結果の説明: %+v", res)
	}
	if j, _ := Pending(f.ls.ControlDir); j != nil {
		t.Error("手順の記録が残っています")
	}
	if r, err := ReadResult(f.ls.ControlDir); err != nil || r == nil || r.Root != f.root {
		t.Errorf("結果の記録: %+v %v", r, err)
	}
	if err := DismissResult(f.ls.ControlDir); err != nil {
		t.Fatal(err)
	}
	if r, _ := ReadResult(f.ls.ControlDir); r != nil {
		t.Error("確かめ終えた結果が残っています")
	}
}

// 途中で止まっても（停電・強制終了）、次の起動で続きから消す。消し始めたら取りやめられない。
func TestExecuteResumesAfterInterruption(t *testing.T) {
	windowsOnly(t)
	f := newV2(t)
	f.schedule(t)
	if _, err := Execute(ExecOptions{Store: f.ls, Env: fakeEnv(), FailAfter: 3}); !errors.Is(err, errStopped) {
		t.Fatalf("途中で止まりません: %v", err)
	}
	j, err := Pending(f.ls.ControlDir)
	if err != nil || j == nil || j.State != StateErasing || len(j.Done) != 3 {
		t.Fatalf("途中の記録: %+v %v", j, err)
	}
	if left := f.remainingTargets(); len(left) != len(v2Targets)-3 {
		t.Errorf("途中で残っているもの: %v", left)
	}
	if !exists(filepath.Join(f.root, "data-location.json")) {
		t.Error("途中で目印が消えました（続きの前に場所を確かめられません）")
	}
	if _, err := Cancel(f.ls.ControlDir); !errors.Is(err, ErrAlreadyStarted) {
		t.Errorf("消し始めたのに取りやめられました: %v", err)
	}
	res, err := Execute(ExecOptions{Store: f.ls, Env: fakeEnv()})
	if err != nil {
		t.Fatalf("続きから消せません: %v", err)
	}
	if left := f.remainingTargets(); len(left) > 0 || len(res.Erased) != len(v2Targets) {
		t.Errorf("続きから消したあと: 残り %v・消した %d", left, len(res.Erased))
	}
	f.sentinelsSurvive(t)
}

// 予約のあとで場所が変わった（目印が違う）・DB をほかのプログラムが開いているときは、何も消さずに止め、理由を残す（取りやめられる）。
func TestExecuteDoesNotStartWhenUnsure(t *testing.T) {
	windowsOnly(t)
	f := newV2(t)
	f.schedule(t)
	markerPath := filepath.Join(f.root, "data-location.json")
	orig, err := os.ReadFile(markerPath)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	_ = json.Unmarshal(orig, &m)
	m["id"] = "another-place"
	raw, _ := json.Marshal(m)
	write(t, markerPath, string(raw))
	if _, err := Execute(ExecOptions{Store: f.ls, Env: fakeEnv()}); !errors.Is(err, ErrNotStarted) {
		t.Fatalf("目印が違うのに止まりません: %v", err)
	}
	if left := f.remainingTargets(); len(left) != len(v2Targets) {
		t.Errorf("止めたのに消えたもの: %v", left)
	}
	if j, _ := Pending(f.ls.ControlDir); j == nil || j.State != StateScheduled || j.LastError == "" {
		t.Errorf("止めた理由が記録にありません: %+v", j)
	}
	write(t, markerPath, string(orig))

	// DB をほかのプログラムが開いている
	fh, err := os.Open(filepath.Join(f.root, "database", "gyomu.db"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = Execute(ExecOptions{Store: f.ls, Env: fakeEnv()})
	_ = fh.Close()
	if !errors.Is(err, ErrNotStarted) || !strings.Contains(err.Error(), "ほかのプログラム") {
		t.Fatalf("開いている DB を消そうとしました: %v", err)
	}
	if left := f.remainingTargets(); len(left) != len(v2Targets) {
		t.Errorf("止めたのに消えたもの: %v", left)
	}
	// 何も消していないので、取りやめられる
	if ok, err := Cancel(f.ls.ControlDir); !ok || err != nil {
		t.Fatalf("取りやめられません: %v %v", ok, err)
	}
	if res, err := Execute(ExecOptions{Store: f.ls, Env: fakeEnv()}); res != nil || err != nil {
		t.Errorf("取りやめたのに消しました: %+v %v", res, err)
	}
	f.sentinelsSurvive(t)
}

// 予約のあとで、消すものがジャンクションに置き換わったら、たどらず・消さずに残し、結果に出す。
func TestExecuteSkipsATargetReplacedByALink(t *testing.T) {
	windowsOnly(t)
	f := newV2(t)
	f.schedule(t)
	if err := os.RemoveAll(filepath.Join(f.root, "quarantine")); err != nil {
		t.Fatal(err)
	}
	junction(t, filepath.Join(f.root, "quarantine"), f.outside)
	res, err := Execute(ExecOptions{Store: f.ls, Env: fakeEnv()})
	if err != nil {
		t.Fatalf("消せません: %v", err)
	}
	if len(res.NotErased) != 1 || res.NotErased[0].Rel != "quarantine" || !strings.Contains(res.NotErased[0].Reason, "リンク") {
		t.Errorf("消せなかったもの: %+v", res.NotErased)
	}
	f.sentinelsSurvive(t)
}

// 前の版の並び（記録の置き場と業務データの場所が同じ）でも、決まった名前だけを消し、設定・バックアップは残す。
func TestExecuteLegacyLayout(t *testing.T) {
	windowsOnly(t)
	base := t.TempDir()
	root := filepath.Join(base, "Gyomu")
	ls := datalocation.Store{ControlDir: root, DBFile: "gyomu.db", Product: "gyomu"}
	for rel, body := range map[string]string{
		"data/gyomu.db": "db", "data/attachments/a.bin": "a", "data/shared-documents/1.pdf": "d", "numbering-issued.json": "{}",
		"backups/b.zip": "zip", "config/config.yaml": "cfg",
	} {
		write(t, filepath.Join(root, filepath.FromSlash(rel)), body)
	}
	write(t, filepath.Join(base, "neighbor.txt"), "keep")
	loc, err := ls.Resolve(root)
	if err != nil || !loc.Adopted {
		t.Fatalf("前の版の場所: %+v %v", loc, err)
	}
	p, err := MakePlan(root, datalocation.LayoutLegacy, Options{Store: ls, Env: fakeEnv()})
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(names(p.Targets), ","); got != "data/attachments,data/gyomu.db,data/shared-documents,numbering-issued.json" {
		t.Errorf("消すもの: %s", got)
	}
	if _, err := Schedule(root, p, "gyomu", Meta{}); err != nil {
		t.Fatal(err)
	}
	res, err := Execute(ExecOptions{Store: ls, Env: fakeEnv()})
	if err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{"data", "numbering-issued.json", "storage.json", "data-location.txt", "data-location.json"} {
		if exists(filepath.Join(root, rel)) {
			t.Errorf("%s が残っています", rel)
		}
	}
	for _, p := range []string{filepath.Join(root, "backups", "b.zip"), filepath.Join(root, "config", "config.yaml"), filepath.Join(base, "neighbor.txt")} {
		if !exists(p) {
			t.Errorf("消してはいけないものが消えました: %s", p)
		}
	}
	if r, _ := ReadResult(root); r == nil || len(r.Erased) != 4 || len(res.NotErased) != 0 {
		t.Errorf("結果: %+v", r)
	}
}
