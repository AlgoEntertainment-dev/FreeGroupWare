// Command notices は、配布物に同梱する第三者のライセンス文書（THIRD_PARTY_NOTICES.txt）を作る。
//
//   - Go: 親機の実行ファイルに実際に入るモジュールを `go list -deps` で調べ、各モジュールの LICENSE・NOTICE を写す（Go 本体も含む）
//   - 画面（npm）: package-lock.json で開発用ではないパッケージの LICENSE を写す
//   - 日本語フォント（IPAex ゴシック）の使用許諾を写す
//
// 使い方（app フォルダで）: go run ./cmd/notices -o ../dist/THIRD_PARTY_NOTICES.txt
package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
)

func main() {
	out := flag.String("o", "THIRD_PARTY_NOTICES.txt", "書き出すファイル")
	pkg := flag.String("pkg", "./cmd/gyomu", "調べる実行ファイルのパッケージ")
	web := flag.String("web", "web", "画面のフォルダ（package-lock.json と node_modules がある場所）")
	font := flag.String("font", "internal/assets/fonts/IPA_Font_License_Agreement_v1.0.txt", "フォントの使用許諾の文書")
	flag.Parse()

	var b bytes.Buffer
	b.WriteString("第三者のソフトウェアとフォントのライセンス（THIRD PARTY NOTICES）\n")
	b.WriteString("この製品は、次のソフトウェアとフォントを含みます。それぞれのライセンスの全文を記載します。\n")
	b.WriteString("This product includes the following third-party software and font. Their license texts follow.\n\n")

	nGo, err := goNotices(&b, *pkg)
	if err != nil {
		fail("Go の依存を調べられません: %v", err)
	}
	nNpm, err := npmNotices(&b, *web)
	if err != nil {
		fail("画面の依存を調べられません: %v", err)
	}
	if err := section(&b, "IPAex ゴシック（IPAexGothic）", "IPA Font License Agreement v1.0", []string{*font}); err != nil {
		fail("フォントの使用許諾を読めません: %v", err)
	}
	if err := os.WriteFile(*out, b.Bytes(), 0o644); err != nil {
		fail("書き出せません: %v", err)
	}
	fmt.Printf("%s を書き出しました（Go %d・npm %d・フォント 1）\n", *out, nGo, nNpm)
}

func fail(format string, a ...any) {
	fmt.Fprintf(os.Stderr, format+"\n", a...)
	os.Exit(1)
}

// goNotices は、実行ファイルに入るモジュール（と Go 本体）のライセンスを書く。
func goNotices(b *bytes.Buffer, pkg string) (int, error) {
	cmd := exec.Command("go", "list", "-deps", "-f", "{{with .Module}}{{.Path}}\t{{.Version}}\t{{.Dir}}{{end}}", pkg)
	cmd.Stderr = os.Stderr
	raw, err := cmd.Output()
	if err != nil {
		return 0, err
	}
	type mod struct{ path, version, dir string }
	seen := map[string]mod{}
	sc := bufio.NewScanner(bytes.NewReader(raw))
	for sc.Scan() {
		parts := strings.Split(sc.Text(), "\t")
		if len(parts) != 3 || strings.HasPrefix(parts[0], "gyomu/") {
			continue // 自社のモジュール
		}
		seen[parts[0]] = mod{parts[0], parts[1], parts[2]}
	}
	names := make([]string, 0, len(seen))
	for k := range seen {
		names = append(names, k)
	}
	sort.Strings(names)

	root, err := exec.Command("go", "env", "GOROOT").Output()
	if err != nil {
		return 0, err
	}
	ver, _ := exec.Command("go", "env", "GOVERSION").Output()
	if err := section(b, "Go 標準ライブラリ（The Go Programming Language）", strings.TrimSpace(string(ver)),
		licenseFiles(strings.TrimSpace(string(root)))); err != nil {
		return 0, err
	}
	for _, n := range names {
		m := seen[n]
		files := licenseFiles(m.dir)
		if len(files) == 0 {
			return 0, fmt.Errorf("%s にライセンスの文書がありません", n)
		}
		if err := section(b, m.path, m.version, files); err != nil {
			return 0, err
		}
	}
	return len(names) + 1, nil
}

// npmNotices は、画面に入るパッケージ（package-lock.json で dev ではないもの）のライセンスを書く。
func npmNotices(b *bytes.Buffer, web string) (int, error) {
	raw, err := os.ReadFile(filepath.Join(web, "package-lock.json"))
	if err != nil {
		return 0, err
	}
	var lock struct {
		Packages map[string]struct {
			Version     string `json:"version"`
			License     string `json:"license"`
			Dev         bool   `json:"dev"`
			DevOptional bool   `json:"devOptional"`
		} `json:"packages"`
	}
	if err := json.Unmarshal(raw, &lock); err != nil {
		return 0, err
	}
	var keys []string
	for k, p := range lock.Packages {
		if strings.HasPrefix(k, "node_modules/") && !p.Dev && !p.DevOptional {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	for _, k := range keys {
		p := lock.Packages[k]
		name := k[strings.LastIndex(k, "node_modules/")+len("node_modules/"):]
		files := licenseFiles(filepath.Join(web, filepath.FromSlash(k)))
		if len(files) == 0 {
			return 0, fmt.Errorf("%s にライセンスの文書がありません（package-lock.json では %s）", name, p.License)
		}
		if err := section(b, name, p.Version+"（"+p.License+"）", files); err != nil {
			return 0, err
		}
	}
	return len(keys), nil
}

// licenseFiles は、フォルダの直下にあるライセンス・NOTICE の文書を返す。
func licenseFiles(dir string) []string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		n := strings.ToUpper(e.Name())
		if !e.IsDir() && (strings.HasPrefix(n, "LICENSE") || strings.HasPrefix(n, "LICENCE") ||
			strings.HasPrefix(n, "COPYING") || strings.HasPrefix(n, "NOTICE")) {
			out = append(out, filepath.Join(dir, e.Name()))
		}
	}
	sort.Strings(out)
	return out
}

func section(b *bytes.Buffer, name, version string, files []string) error {
	fmt.Fprintf(b, "================================================================\n%s  %s\n================================================================\n", name, version)
	for _, f := range files {
		text, err := os.ReadFile(f)
		if err != nil {
			return err
		}
		fmt.Fprintf(b, "--- %s ---\n", filepath.Base(f))
		b.Write(bytes.TrimRight(bytes.ReplaceAll(text, []byte("\r\n"), []byte("\n")), "\n"))
		b.WriteString("\n\n")
	}
	return nil
}
