package filescan

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// RestoreProblem は、戻すファイルのうち、受け付けられないもの 1 つ。
type RestoreProblem struct {
	// Path は、確かめた場所からの相対の場所（区切りは /。フォルダを丸ごと検査して、どのファイルか分からないときは「.」）
	Path    string `json:"path"`
	Verdict string `json:"verdict"`
	Reason  string `json:"reason"`
}

// RestoreError は、戻すファイルに、受け付けられないもの（形式・ウイルス・検査できない）があったこと。
type RestoreError struct {
	// Checked は確かめたファイルの数
	Checked  int
	Problems []RestoreProblem
}

func (e *RestoreError) Error() string {
	p := e.Problems[0]
	return fmt.Sprintf("バックアップから戻すファイルのうち %d 件は、安全を確かめられなかったため戻せません（例: %s … %s）",
		len(e.Problems), p.Path, p.Reason)
}

// restoreMaxFile は、戻すファイル 1 つの大きさの上限（共有資料の上限 500MB より大きいもの）。
const restoreMaxFile = 1 << 30

// CheckRestored は、バックアップから戻すファイルを、受け取りと同じ決まりで確かめる。
// backup の「戻すファイルを確かめる口」（func(ctx context.Context, path string) error）に、そのまま差し込める。
//
// path がファイルならその 1 つ、フォルダなら中のすべてのファイルについて、拡張子と中身の形式（AllKnown の決まり。
// 前の版で受け付けていた .zip・.xls・.doc も、中を確かめたうえで通す）と、ウイルスの検査（フォルダはまとめて 1 回）を行う。
// 受け付けられないファイルが 1 つでもあれば *RestoreError を返す。検査器が使えない・時間切れのときも、黙って通さずに
// *RestoreError を返す。ファイルは動かさない・消さない（どう扱うかは呼ぶ側が決める）。
// 受け付けなかったものは、記録（file_scan・操作履歴）に残す（DB を開く前に作った Intake なら、ログにだけ残す）。
// 記録に残す操作した人は、ContextWithActor で ctx に入れる。
func (in *Intake) CheckRestored(ctx context.Context, path string) error {
	start := time.Now()
	root, err := filepath.Abs(path)
	if err != nil {
		return fmt.Errorf("戻すファイルを確かめられません: %w", err)
	}
	info, err := os.Lstat(root)
	if err != nil {
		return fmt.Errorf("戻すファイルを確かめられません: %w", err)
	}
	actor := actorFrom(ctx)
	var problems []RestoreProblem
	var recs []Record
	fail := func(rel string, rec Record) {
		rec.FileName = rel
		problems = append(problems, RestoreProblem{Path: rel, Verdict: rec.Verdict, Reason: rec.Reason})
		recs = append(recs, rec)
	}
	relOf := func(p string) string {
		if !info.IsDir() {
			return filepath.Base(p)
		}
		if r, err := filepath.Rel(root, p); err == nil && !strings.HasPrefix(r, "..") {
			return filepath.ToSlash(r)
		}
		return filepath.Base(p)
	}
	irregular := func() Record {
		return Record{FileID: randomID(), Channel: ChannelRestore, Verdict: VerdictRejected, Actor: actor,
			Reason: "ふつうのファイルではありません（シンボリックリンクなど）"}
	}

	// 1. 戻すファイルの一覧（ふつうのファイルでないものは断る）
	var files []string
	switch {
	case info.IsDir():
		err = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			switch {
			case err != nil:
				return err
			case d.IsDir():
				return nil
			case !d.Type().IsRegular():
				fail(relOf(p), irregular())
				return nil
			}
			files = append(files, p)
			return nil
		})
		if err != nil {
			return fmt.Errorf("戻すファイルを確かめられません: %w", err)
		}
	case info.Mode().IsRegular():
		files = []string{root}
	default:
		fail(relOf(root), irregular())
	}

	// 2. 形式（1 つずつ）
	pol := AllKnown()
	for _, p := range files {
		if rec, err := in.inspectRestored(p, pol, actor); err != nil {
			fail(relOf(p), rec)
		}
	}

	// 3. ウイルスの検査（フォルダはまとめて 1 回。時間の上限はファイルの数に合わせて延ばす）
	if len(files) > 0 {
		timeout := min(in.timeout*time.Duration(1+len(files)/50), time.Hour)
		rec := Record{FileID: randomID(), Channel: ChannelRestore, Actor: actor}
		err := in.scan(ctx, root, timeout, &rec)
		var se *ScanError
		switch {
		case err == nil:
		case errors.As(err, &se):
			if se.Scanner == "" {
				se.Scanner = rec.Scanner
			}
			if se.Verdict == VerdictTimeout {
				se.Timeout = timeout
			}
			rec.Verdict, rec.Scanner, rec.Threats, rec.Reason = se.Verdict, se.Scanner, se.Threats, se.Reason()
			hit := false
			if se.Verdict == VerdictInfected {
				for _, r := range se.Resources {
					if rel, ok := within(root, r, info.IsDir()); ok {
						one := rec
						one.FileID = randomID()
						fail(rel, one)
						hit = true
					}
				}
			}
			if !hit {
				fail(".", rec)
			}
		default:
			return err
		}
	}
	for i := range recs {
		recs[i].Duration = time.Since(start)
		in.withScannerVersions(ctx, &recs[i])
		if _, err := in.rec.write(ctx, recs[i]); err != nil {
			slog.Warn("戻すファイルの検査の記録を書けませんでした", "error", err)
		}
		if in.rec == nil {
			slog.Warn("バックアップから戻すファイルを受け付けません", "file", recs[i].FileName, "verdict", recs[i].Verdict, "reason", recs[i].Reason)
		}
	}
	if len(problems) > 0 {
		return &RestoreError{Checked: len(files), Problems: problems}
	}
	return nil
}

// inspectRestored は、戻すファイル 1 つの大きさと形式を確かめ、記録の形で返す（受け付けられなければエラー）。
func (in *Intake) inspectRestored(p string, pol Policy, actor Actor) (Record, error) {
	rec := Record{FileID: randomID(), Channel: ChannelRestore, Ext: strings.ToLower(filepath.Ext(p)), Actor: actor}
	reject := func(err error) (Record, error) {
		var se *ScanError
		if errors.As(err, &se) {
			rec.Verdict, rec.Scanner, rec.Reason = se.Verdict, se.Scanner, se.Reason()
		} else {
			rec.Verdict, rec.Reason = VerdictRejected, err.Error()
		}
		return rec, err
	}
	fh, err := os.Open(p)
	if err != nil {
		if isVirusErr(err) {
			return reject(blockedByAV("読み込みのとき"))
		}
		return reject(&ScanError{Verdict: VerdictError, Scanner: "形式の確かめ", Detail: "ファイルを読めません"})
	}
	defer func() { _ = fh.Close() }()
	st, err := fh.Stat()
	if err != nil {
		return reject(&ScanError{Verdict: VerdictError, Scanner: "形式の確かめ", Detail: "ファイルを読めません"})
	}
	rec.Size = st.Size()
	switch {
	case rec.Size > restoreMaxFile:
		return reject(tooLarge(restoreMaxFile))
	case rec.Size == 0:
		return reject(ErrEmpty)
	}
	h := sha256.New()
	if _, err := io.Copy(h, fh); err != nil {
		if isVirusErr(err) {
			return reject(blockedByAV("読み込みのとき"))
		}
		return reject(&ScanError{Verdict: VerdictError, Scanner: "形式の確かめ", Detail: "ファイルを読めません"})
	}
	rec.SHA256 = hex.EncodeToString(h.Sum(nil))
	f, err := InspectWith(filepath.Base(p), fh, rec.Size, pol, in.limits)
	if err != nil {
		if !IsRejection(err) {
			err = &ScanError{Verdict: VerdictError, Scanner: "形式の確かめ", Detail: "中身を読めませんでした"}
		}
		return reject(err)
	}
	rec.Format = f.Key
	return rec, nil
}

// within は、検査器が見つけた場所 found が、確かめた場所 root の中なら、その相対の場所を返す（Windows では大文字と小文字を区別しない）。
func within(root, found string, dir bool) (string, bool) {
	found = strings.TrimSpace(found)
	if found == "" {
		return "", false
	}
	abs, err := filepath.Abs(found)
	if err != nil {
		return "", false
	}
	if !dir {
		if strings.EqualFold(abs, root) {
			return filepath.Base(root), true
		}
		return "", false
	}
	rel, err := filepath.Rel(root, abs)
	if err != nil || rel == "." || strings.HasPrefix(rel, "..") || filepath.IsAbs(rel) {
		// 大文字と小文字だけが違う場所（Windows）
		if len(abs) > len(root) && strings.EqualFold(abs[:len(root)], root) && os.IsPathSeparator(abs[len(root)]) {
			return filepath.ToSlash(abs[len(root)+1:]), true
		}
		return "", false
	}
	return filepath.ToSlash(rel), true
}
