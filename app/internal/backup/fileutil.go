package backup

import (
	"archive/zip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// hashFile はファイルの SHA-256 とサイズを返す。
func hashFile(path string) (string, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", 0, fmt.Errorf("ファイルを読み込めません (%s): %w", filepath.Base(path), err)
	}
	defer func() { _ = f.Close() }()

	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()

	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return err
	}
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	defer func() { _ = out.Close() }()

	if _, err := io.Copy(out, in); err != nil {
		return err
	}
	return out.Sync()
}

func copyDir(src, dst string) error {
	return filepath.WalkDir(src, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o700)
		}
		return copyFile(p, target)
	})
}

// addFileHashed は、ファイルを書庫に入れながら、SHA-256 と大きさを数える（1 回だけ読む。書庫に入れた中身そのものの値になる）。
func addFileHashed(zw *zip.Writer, path, entryName string) (string, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", 0, fmt.Errorf("ファイルを読み込めません (%s): %w", filepath.Base(path), err)
	}
	defer func() { _ = f.Close() }()
	w, err := zw.CreateHeader(&zip.FileHeader{Name: entryName, Method: zip.Deflate})
	if err != nil {
		return "", 0, err
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(w, h), f)
	if err != nil {
		return "", 0, fmt.Errorf("ファイルを書庫に入れられません (%s): %w", filepath.Base(path), err)
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

func addBytes(zw *zip.Writer, name string, data []byte) error {
	w, err := zw.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Deflate})
	if err != nil {
		return err
	}
	_, err = w.Write(data)
	return err
}

func openZipEntry(zr *zip.Reader, name string) (io.ReadCloser, error) {
	for _, f := range zr.File {
		if f.Name == name {
			return f.Open()
		}
	}
	return nil, fmt.Errorf("バックアップに %s が含まれていません", name)
}

const (
	maxManifestBytes  = 64 << 20
	maxSignatureBytes = 4 << 10
)

// readEntryBytes は、書庫の中の小さなファイル（manifest.json・manifest.sig）を読む（大きすぎれば断る）。
func readEntryBytes(zr *zip.Reader, name string, limit int64) ([]byte, error) {
	rc, err := openZipEntry(zr, name)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rc.Close() }()
	data, err := io.ReadAll(io.LimitReader(rc, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("バックアップの %s が大きすぎます", name)
	}
	return data, nil
}

func readManifest(zipPath string) (*Manifest, error) {
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return nil, err
	}
	defer func() { _ = zr.Close() }()
	return readManifestFromZip(&zr.Reader)
}

func readManifestFromZip(zr *zip.Reader) (*Manifest, error) {
	raw, err := readEntryBytes(zr, manifestName, maxManifestBytes)
	if err != nil {
		return nil, err
	}
	return parseManifest(raw)
}

func parseManifest(raw []byte) (*Manifest, error) {
	var mf Manifest
	if err := json.Unmarshal(raw, &mf); err != nil {
		return nil, err
	}
	if mf.FormatVersion > ManifestVersion {
		return nil, &Error{Kind: KindTooNew,
			Message: fmt.Sprintf("このバックアップの形式（版 %d）はこのアプリでは扱えません。", mf.FormatVersion),
			Remedy:  "アプリを新しい版に更新してから、もう一度お試しください。"}
	}
	if mf.Attachments == nil {
		mf.Attachments = map[string]string{}
	}
	return &mf, nil
}

// safeEntryPath は、書庫の中の名前（attachments/2026/09/x.pdf の形）が、この PC に展開してよい形かを確かめる
// （Zip Slip・パストラバーサル対策）。
// 絶対パス・親への参照・\・:（ドライブの文字・代替データストリーム）・Windows で使えない文字と予約された名前（CON・NUL など）・
// 末尾の点と空白・長すぎる名前・深すぎる階層を断る。
func safeEntryPath(name string) error {
	bad := func(why string) error {
		return fmt.Errorf("書庫に使えない名前があります（%s）: %q", why, name)
	}
	if name == "" || len(name) > 512 {
		return bad("長さ")
	}
	if strings.HasPrefix(name, "/") || strings.ContainsAny(name, `\:`) {
		return bad("場所の形")
	}
	segs := strings.Split(name, "/")
	if len(segs) > 16 {
		return bad("深さ")
	}
	for _, seg := range segs {
		switch {
		case seg == "", seg == ".", seg == "..":
			return bad("親への参照")
		case strings.HasSuffix(seg, ".") || strings.HasSuffix(seg, " "):
			return bad("末尾の点・空白")
		case strings.ContainsAny(seg, `<>"|?*`):
			return bad("使えない文字")
		}
		for _, r := range seg {
			if r < 0x20 || r == 0x7f {
				return bad("制御文字")
			}
		}
		if reservedName(seg) {
			return bad("予約された名前")
		}
	}
	return nil
}

// reservedName は、Windows で予約された名前（CON・PRN・AUX・NUL・COM1〜9・LPT1〜9。拡張子つきも）かを返す。
func reservedName(seg string) bool {
	base := strings.ToUpper(seg)
	if i := strings.IndexByte(base, '.'); i >= 0 {
		base = base[:i]
	}
	base = strings.TrimRight(base, " ")
	switch base {
	case "CON", "PRN", "AUX", "NUL", "CONIN$", "CONOUT$":
		return true
	}
	if strings.HasPrefix(base, "COM") || strings.HasPrefix(base, "LPT") {
		rest := base[3:]
		if len(rest) == 1 && rest[0] >= '0' && rest[0] <= '9' {
			return true
		}
		if rest == "¹" || rest == "²" || rest == "³" {
			return true
		}
	}
	return false
}

func encryptFile(src, dst, passphrase string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()

	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer func() { _ = out.Close() }()

	if err := Encrypt(out, in, passphrase); err != nil {
		return fmt.Errorf("バックアップを暗号化できません: %w", err)
	}
	return out.Sync()
}

// renameRetry は、名前を付け替える（ウイルス対策などが一時的に開いているときは、少し待ってやり直す）。
func renameRetry(from, to string) error {
	var err error
	for i := 0; i < 5; i++ {
		if err = os.Rename(from, to); err == nil || !isBusyError(err) {
			return err
		}
		time.Sleep(time.Duration(i+1) * 200 * time.Millisecond)
	}
	return err
}

// humanBytes はバイト数を GB・MB・KB で表す。
func humanBytes(n uint64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GB", float64(n)/float64(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/float64(1<<20))
	}
	return fmt.Sprintf("%d KB", (n+1023)>>10)
}

// countWriter は、書いた大きさを数える。
type countWriter struct {
	w io.Writer
	n int64
}

func (c *countWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += int64(n)
	return n, err
}
