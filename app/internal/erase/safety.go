package erase

// 消してよい場所の決まり。
//
// 消すのは、保存場所の記録と目印で確かめた業務データの場所の中の、決まった名前のものだけ。次の場所は、業務データの場所として断る:
// ドライブの直下・Windows（%WINDIR%）とその中・Program Files と Program Files (x86) とその中・ProgramData そのもの・
// 利用者のフォルダの直下（C:\Users\<名前>）と C:\Users・インストール先（とその中・その上）・相対の場所・「..」を含む場所。
// 業務データの場所そのもの・消すもの（とその中）がリンク（ジャンクション・シンボリックリンク）なら、たどらずに止める。

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Env は、消してはいけない場所（ふだんは DefaultEnv。試験では差し替える）。
type Env struct {
	// ProgramDir はインストール先（gyomu.exe の場所）
	ProgramDir string
	// WinDir は %WINDIR%
	WinDir string
	// ProgramFiles は Program Files・Program Files (x86)
	ProgramFiles []string
	// ProgramData は %ProgramData% そのもの
	ProgramData string
	// UserProfile は %USERPROFILE%、UsersRoot は利用者のフォルダの親（C:\Users）
	UserProfile string
	UsersRoot   string
}

// DefaultEnv は、この PC の消してはいけない場所を返す。
func DefaultEnv() Env {
	e := Env{
		WinDir:      os.Getenv("WINDIR"),
		ProgramData: os.Getenv("ProgramData"),
		UserProfile: os.Getenv("USERPROFILE"),
	}
	if e.WinDir == "" {
		e.WinDir = os.Getenv("SystemRoot")
	}
	for _, k := range []string{"ProgramFiles", "ProgramFiles(x86)", "ProgramW6432"} {
		if v := os.Getenv(k); v != "" {
			e.ProgramFiles = append(e.ProgramFiles, v)
		}
	}
	if e.UserProfile != "" {
		e.UsersRoot = filepath.Dir(filepath.Clean(e.UserProfile))
	}
	if exe, err := os.Executable(); err == nil {
		e.ProgramDir = filepath.Dir(exe)
	}
	return e
}

func norm(p string) string {
	return strings.ToLower(filepath.Clean(p))
}

// samePath は、2 つの場所が同じか（Windows では大文字・小文字を区別しない）。
func samePath(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	return norm(a) == norm(b)
}

// within は、child が parent の中（parent そのものを含まない）か。
func within(child, parent string) bool {
	if child == "" || parent == "" {
		return false
	}
	rel, err := filepath.Rel(norm(parent), norm(child))
	if err != nil || rel == "." {
		return false
	}
	return !strings.HasPrefix(rel, "..") && !filepath.IsAbs(rel)
}

// isDriveRoot は、ドライブの直下（C:\・\\server\share・/）か。
func isDriveRoot(p string) bool {
	c := filepath.Clean(p)
	vol := filepath.VolumeName(c)
	rest := strings.TrimPrefix(c, vol)
	return rest == "" || rest == string(filepath.Separator) || rest == "/"
}

// CheckRoot は、業務データの場所として消してよい場所かを確かめる（ファイルには触らない。場所そのものがリンクでないことだけ見る）。
func CheckRoot(root string, env Env) error {
	if strings.TrimSpace(root) == "" {
		return errors.New("業務データの場所が決まっていません")
	}
	if !filepath.IsAbs(root) {
		return fmt.Errorf("業務データの場所（%s）が、ドライブから始まる場所ではありません（曖昧な場所は消しません）", root)
	}
	for _, part := range strings.FieldsFunc(root, func(r rune) bool { return r == '\\' || r == '/' }) {
		if part == ".." || part == "." {
			return fmt.Errorf("業務データの場所（%s）に「..」「.」が含まれています（曖昧な場所は消しません）", root)
		}
	}
	c := filepath.Clean(root)
	if isDriveRoot(c) {
		return fmt.Errorf("ドライブの直下（%s）は消しません", c)
	}
	refuse := func(what, place string) error {
		return fmt.Errorf("業務データの場所（%s）が %s（%s）にあたるため、消しません", c, what, place)
	}
	if env.WinDir != "" && (samePath(c, env.WinDir) || within(c, env.WinDir)) {
		return refuse("Windows のフォルダ", env.WinDir)
	}
	for _, pf := range env.ProgramFiles {
		if pf != "" && (samePath(c, pf) || within(c, pf)) {
			return refuse("Program Files", pf)
		}
	}
	if samePath(c, env.ProgramData) {
		return refuse("ProgramData そのもの", env.ProgramData)
	}
	if samePath(c, env.UserProfile) {
		return refuse("利用者のフォルダの直下", env.UserProfile)
	}
	if samePath(c, env.UsersRoot) {
		return refuse("利用者のフォルダの親", env.UsersRoot)
	}
	if env.UsersRoot != "" && samePath(filepath.Dir(c), env.UsersRoot) {
		return refuse("利用者のフォルダの直下", c)
	}
	if env.ProgramDir != "" && (samePath(c, env.ProgramDir) || within(c, env.ProgramDir) || within(env.ProgramDir, c)) {
		return refuse("インストール先（とその中・その上）", env.ProgramDir)
	}
	fi, err := os.Lstat(c)
	if err != nil {
		return fmt.Errorf("業務データの場所（%s）を確かめられません: %w", c, err)
	}
	if isReparse(fi) {
		return fmt.Errorf("業務データの場所（%s）がリンク（ジャンクション・シンボリックリンク）のため、消しません", c)
	}
	if !fi.IsDir() {
		return fmt.Errorf("業務データの場所（%s）がフォルダではありません", c)
	}
	return nil
}

// checkTarget は、消すもの 1 つが、業務データの場所の中の決まった名前で、リンクでないかを確かめる（消す直前に）。
func checkTarget(root, layout, dbFile, rel string) (string, os.FileInfo, error) {
	if rel == "" || strings.Contains(rel, "..") || strings.Contains(rel, `\`) || strings.HasPrefix(rel, "/") || strings.Contains(rel, ":") {
		return "", nil, fmt.Errorf("消すものの名前（%s）が正しくありません", rel)
	}
	abs := filepath.Join(root, filepath.FromSlash(rel))
	if !within(abs, root) {
		return "", nil, fmt.Errorf("「%s」は業務データの場所の外のため、消しません", rel)
	}
	parent := filepath.Dir(abs)
	if !samePath(parent, root) && !(layout == "legacy" && samePath(parent, filepath.Join(root, "data"))) {
		return "", nil, fmt.Errorf("「%s」は決まった場所ではないため、消しません", rel)
	}
	fi, err := os.Lstat(abs)
	if err != nil {
		return abs, nil, err
	}
	if isReparse(fi) {
		return "", nil, fmt.Errorf("「%s」がリンク（ジャンクション・シンボリックリンク）になっているため、消しません", rel)
	}
	if _, ok := matchEntry(allowlist(layout, dbFile), rel, fi.IsDir()); !ok {
		return "", nil, fmt.Errorf("「%s」は消してよい名前ではないため、消しません", rel)
	}
	return abs, fi, nil
}
