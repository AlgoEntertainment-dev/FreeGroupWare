// Package scantest は、試験で使う差し替えのウイルスの検査器（本物のウイルス対策ソフトを呼ばない。本物のマルウェアも使わない）。
//
// ファイルの中身に Marker の文字列があれば「見つけた」と答える。Set で、どのファイルにも同じ判定（検査器を使えない・
// 失敗など）を返すようにでき、SetDelay で検査に時間をかけられる（時間切れの試験）。
package scantest

import (
	"bytes"
	"context"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"time"

	"gyomu/app/internal/filescan"
)

// Marker は、試験で「ウイルスが見つかった」ことにする印（害の無いただの文字列）。
const Marker = "SCANTEST-INFECTED-MARKER"

// ThreatName は、Marker を見つけたときに答える脅威の名前。
const ThreatName = "Test:Marker/ScanTest"

// Name は、この検査器の名前。
const Name = "試験の検査器"

// Scanner は差し替えの検査器。
type Scanner struct {
	mu      sync.Mutex
	verdict string
	detail  string
	delay   time.Duration
	calls   int
}

// New は、中身の Marker で判定する検査器を作る。
func New() *Scanner { return &Scanner{} }

// Set は、次からの検査で、どのファイルにも返す判定と補足を決める（"" に戻すと、中身の Marker で決める）。
func (s *Scanner) Set(verdict, detail string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.verdict, s.detail = verdict, detail
}

// SetDelay は、検査にかける時間を決める（時間切れの試験）。
func (s *Scanner) SetDelay(d time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.delay = d
}

// Calls は、検査を頼まれた回数を返す。
func (s *Scanner) Calls() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls
}

// Name は検査器の名前。
func (s *Scanner) Name() string { return Name }

// Scan は、決めた判定を返すか、中身の Marker で判定する（フォルダなら中のすべて）。
func (s *Scanner) Scan(ctx context.Context, path string) (filescan.Result, error) {
	s.mu.Lock()
	s.calls++
	verdict, detail, delay := s.verdict, s.detail, s.delay
	s.mu.Unlock()
	res := filescan.Result{Engine: "scantest-engine-1.0", Signature: "scantest-signature-1"}
	if delay > 0 {
		t := time.NewTimer(delay)
		defer t.Stop()
		select {
		case <-t.C:
		case <-ctx.Done():
			return res, ctx.Err()
		}
	}
	switch verdict {
	case filescan.VerdictInfected:
		return res, &filescan.ScanError{Verdict: verdict, Threats: []string{ThreatName}, Resources: []string{path}}
	case filescan.VerdictUnavailable, filescan.VerdictError:
		return res, &filescan.ScanError{Verdict: verdict, Detail: detail}
	}
	var found []string
	err := filepath.WalkDir(path, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.Type().IsRegular() {
			return nil
		}
		f, err := os.Open(p)
		if err != nil {
			return err
		}
		body, err := io.ReadAll(io.LimitReader(f, 64<<20))
		_ = f.Close()
		if err != nil {
			return err
		}
		if bytes.Contains(body, []byte(Marker)) {
			found = append(found, p)
		}
		return nil
	})
	if err != nil {
		return res, &filescan.ScanError{Verdict: filescan.VerdictError, Detail: "試験の検査器が読めませんでした"}
	}
	if len(found) > 0 {
		return res, &filescan.ScanError{Verdict: filescan.VerdictInfected, Threats: []string{ThreatName}, Resources: found}
	}
	return res, nil
}

// Status は、決めた判定が「検査器を使えない」でなければ Ready を返す。
func (s *Scanner) Status(context.Context) filescan.Status {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := filescan.Status{Name: Name, Kind: "test", Ready: s.verdict != filescan.VerdictUnavailable,
		EngineVersion: "scantest-engine-1.0", SignatureVersion: "scantest-signature-1"}
	if !st.Ready {
		st.Detail = s.detail
	}
	return st
}
