package filescan_test

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gyomu/app/internal/filescan"
	"gyomu/app/internal/store"
	"gyomu/app/internal/testfixture"
)

// 負荷の下では、検査の期限（ctx の期限）の知らせが、検査器の接続の期限より遅れて届くことがある。
// そのときも「時間切れ」として断る（「答えが無い」＝検査器を使えない・検査の失敗、と取り違えない）。

func newTestIntake(t *testing.T, sc filescan.Scanner, timeout time.Duration) (*filescan.Intake, *store.DB) {
	t.Helper()
	db := testfixture.NewDB(t)
	return filescan.New(filescan.Options{Dir: filepath.Join(t.TempDir(), "quarantine"), Scanner: sc, Timeout: timeout, DB: db}), db
}

func receiveText(in *filescan.Intake, body string) (*filescan.File, error) {
	return in.Receive(context.Background(), filescan.Request{Name: "メモ.txt", Body: strings.NewReader(body), MaxBytes: 1 << 20,
		Policy: filescan.AllKnown(), Channel: filescan.ChannelAttachment})
}

type scanRecord struct{ verdict, engine, signature, threats, reason string }

func lastScanRecord(t *testing.T, db *store.DB) scanRecord {
	t.Helper()
	var r scanRecord
	if err := db.Read().QueryRowContext(context.Background(), `
        SELECT verdict, engine_version, signature_version, threats, reason FROM file_scan ORDER BY id DESC LIMIT 1`).
		Scan(&r.verdict, &r.engine, &r.signature, &r.threats, &r.reason); err != nil {
		t.Fatal(err)
	}
	return r
}

// lateScanner は、受け取りの期限の知らせより先に、時間切れ（context.DeadlineExceeded）を返す検査器。
type lateScanner struct{}

func (lateScanner) Name() string { return "遅れる検査器" }

func (lateScanner) Scan(context.Context, string) (filescan.Result, error) {
	return filescan.Result{}, context.DeadlineExceeded
}

func (lateScanner) Status(context.Context) filescan.Status {
	return filescan.Status{Name: "遅れる検査器", Kind: "test", Ready: true}
}

// 検査器が時間切れを返したら、受け取りの期限の知らせがまだでも、時間切れとして断り、そう記録する。
func TestIntakeScannerDeadlineIsTimeout(t *testing.T) {
	in, db := newTestIntake(t, lateScanner{}, 5*time.Second)
	_, err := receiveText(in, "hello")
	var se *filescan.ScanError
	if !errors.As(err, &se) || se.Verdict != filescan.VerdictTimeout || !errors.Is(err, filescan.ErrUnsafe) {
		t.Fatalf("時間切れとして断りません: %v", err)
	}
	if rec := lastScanRecord(t, db); rec.verdict != filescan.VerdictTimeout {
		t.Fatalf("記録の判定 = %s（timeout を期待）", rec.verdict)
	}
}
