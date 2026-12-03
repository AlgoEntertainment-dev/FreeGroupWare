package filescan_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gyomu/app/internal/filescan"
	"gyomu/app/internal/filescan/scantest"
	"gyomu/app/internal/store"
	"gyomu/app/internal/testfixture"
)

var ctx = context.Background()

type intakeEnv struct {
	in   *filescan.Intake
	sc   *scantest.Scanner
	db   *store.DB
	dir  string
	dest string
}

func newIntake(t *testing.T, timeout time.Duration) *intakeEnv {
	t.Helper()
	root := t.TempDir()
	e := &intakeEnv{sc: scantest.New(), db: testfixture.NewDB(t), dir: filepath.Join(root, "quarantine"), dest: filepath.Join(root, "store")}
	e.in = filescan.New(filescan.Options{Dir: e.dir, Scanner: e.sc, Timeout: timeout, DB: e.db})
	return e
}

func (e *intakeEnv) receive(name, body string, p filescan.Policy) (*filescan.File, error) {
	uid := int64(1)
	return e.in.Receive(ctx, filescan.Request{Name: name, Body: strings.NewReader(body), MaxBytes: 1 << 20, Policy: p,
		Channel: filescan.ChannelAttachment, Actor: filescan.Actor{UserID: &uid, LoginID: "admin", IP: "127.0.0.1"}})
}

// quarantined は、隔離の場所に残ったファイルの名前。
func (e *intakeEnv) quarantined(t *testing.T) []string {
	t.Helper()
	entries, err := os.ReadDir(e.dir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	var out []string
	for _, x := range entries {
		out = append(out, x.Name())
	}
	return out
}

type scanRec struct {
	verdict, scanner, sha, reason, threats, engine, login, channel, fileName string
	size                                                                     int64
}

func (e *intakeEnv) records(t *testing.T) []scanRec {
	t.Helper()
	rows, err := e.db.Read().QueryContext(ctx, `SELECT verdict, scanner, sha256, reason, threats, engine_version, actor_login_id,
        channel, file_name, size_bytes FROM file_scan ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var out []scanRec
	for rows.Next() {
		var r scanRec
		if err := rows.Scan(&r.verdict, &r.scanner, &r.sha, &r.reason, &r.threats, &r.engine, &r.login, &r.channel, &r.fileName, &r.size); err != nil {
			t.Fatal(err)
		}
		out = append(out, r)
	}
	return out
}

func (e *intakeEnv) count(t *testing.T, query string, args ...any) int {
	t.Helper()
	var n int
	if err := e.db.Read().QueryRowContext(ctx, query, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// 安全なファイルは、隔離の場所から正式な場所へ移り、記録（SHA-256・大きさ・判定・検査器・版・操作した人）が残る。
func TestReceiveCleanFileIsMovedAndRecorded(t *testing.T) {
	e := newIntake(t, time.Second)
	f, err := e.receive(`..\..\請求書.pdf`, goodPDF, filescan.AllKnown())
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(goodPDF))
	if f.Name != "請求書.pdf" || f.Format.Key != "pdf" || f.Size != int64(len(goodPDF)) || f.SHA256 != hex.EncodeToString(sum[:]) ||
		len(f.ID) != 32 || f.ScanID == 0 {
		t.Errorf("受け取ったファイル: %+v", f)
	}
	dst := filepath.Join(e.dest, "2026", f.ID+f.Ext)
	if err := f.MoveTo(ctx, dst); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(dst); string(got) != goodPDF {
		t.Error("移したファイルの中身が違います")
	}
	if q := e.quarantined(t); len(q) != 0 {
		t.Errorf("隔離の場所に残っています: %v", q)
	}
	recs := e.records(t)
	if len(recs) != 1 || recs[0].verdict != "clean" || recs[0].scanner != scantest.Name || recs[0].sha != f.SHA256 ||
		recs[0].engine == "" || recs[0].login != "admin" || recs[0].channel != "attachment" || recs[0].size != f.Size {
		t.Errorf("記録: %+v", recs)
	}
	// 登録した先を 1 回だけ書き足せる。記録は変えられない・消せない
	if err := filescan.Link(ctx, e.db.Write(), f.ScanID, "attachment", 7); err != nil {
		t.Fatal(err)
	}
	if err := filescan.Link(ctx, e.db.Write(), f.ScanID, "attachment", 8); err == nil {
		t.Error("同じ検査の結果を 2 つの登録に使えました")
	}
	if _, err := e.db.Write().ExecContext(ctx, `UPDATE file_scan SET verdict = 'infected' WHERE id = ?`, f.ScanID); err == nil {
		t.Error("検査の記録を書き換えられました")
	}
	if _, err := e.db.Write().ExecContext(ctx, `DELETE FROM file_scan`); err == nil {
		t.Error("検査の記録を消せました")
	}
}

// 形式で断ったものは、中身を置かず、判定「形式で拒否」と理由・SHA-256 を記録し、操作履歴にも残す。
func TestReceiveRejectsByFormatAndLeavesNothing(t *testing.T) {
	e := newIntake(t, time.Second)
	for _, c := range []struct{ name, body string }{
		{"請求書‮fdp.exe", "MZ"},
		{"請求書.exe.pdf", goodPDF},
		{"請求書.pdf", "<html><script>alert(1)</script></html>"},
		{"規程.pdf", "%PDF-1.7\n<< /S /JavaScript /JS (x) >>\n"},
		{"setup.exe", "MZ"},
	} {
		if _, err := e.receive(c.name, c.body, filescan.AllKnown()); !filescan.IsRejection(err) {
			t.Errorf("%q: 形式で断りませんでした: %v", c.name, err)
		}
	}
	if e.sc.Calls() != 0 {
		t.Errorf("形式で断ったのに、ウイルスの検査器を呼びました（%d 回）", e.sc.Calls())
	}
	if q := e.quarantined(t); len(q) != 0 {
		t.Errorf("隔離の場所に残っています: %v", q)
	}
	recs := e.records(t)
	if len(recs) != 5 {
		t.Fatalf("記録の数: %d", len(recs))
	}
	for _, r := range recs {
		if r.verdict != "rejected" || r.reason == "" || r.scanner != "" || r.sha == "" {
			t.Errorf("記録: %+v", r)
		}
	}
	if n := e.count(t, `SELECT COUNT(*) FROM audit_log WHERE action = 'file_reject' AND target_type = 'file_scan'`); n != 5 {
		t.Errorf("操作履歴の数: %d", n)
	}
}

// 検査器が「見つけた」「エラー」「使えない」「時間切れ」のときは受け付けず、何も残さない。
// 利用者に見せる言葉は「安全を確かめられなかった」だけで、内部の場所・検査器の名前は入らない。管理者向けには理由を出す。
func TestReceiveRejectsWhenScannerDoesNotSayClean(t *testing.T) {
	for _, c := range []struct {
		label   string
		set     func(*scantest.Scanner)
		body    string
		verdict string
	}{
		{"見つけた", func(*scantest.Scanner) {}, "メモ " + scantest.Marker, filescan.VerdictInfected},
		{"エラー", func(s *scantest.Scanner) { s.Set(filescan.VerdictError, "エラーの番号 0x80508023") }, "メモ", filescan.VerdictError},
		{"使えない", func(s *scantest.Scanner) { s.Set(filescan.VerdictUnavailable, "止まっています") }, "メモ", filescan.VerdictUnavailable},
		{"時間切れ", func(s *scantest.Scanner) { s.SetDelay(2 * time.Second) }, "メモ", filescan.VerdictTimeout},
	} {
		t.Run(c.label, func(t *testing.T) {
			e := newIntake(t, 100*time.Millisecond)
			c.set(e.sc)
			f, err := e.receive("メモ.txt", c.body, filescan.AllKnown())
			var se *filescan.ScanError
			if f != nil || !errors.As(err, &se) || se.Verdict != c.verdict {
				t.Fatalf("受け付けないはずが %v（%+v）", err, f)
			}
			if !errors.Is(err, filescan.ErrUnsafe) || err.Error() != filescan.ErrUnsafe.Error() {
				t.Errorf("利用者への言葉: %q", err.Error())
			}
			admin := se.AdminMessage()
			if strings.Contains(admin, e.dir) || strings.Contains(admin, ".part") || !strings.Contains(admin, scantest.Name) {
				t.Errorf("管理者への言葉: %q", admin)
			}
			if c.verdict == filescan.VerdictInfected && !strings.Contains(admin, scantest.ThreatName) {
				t.Errorf("見つかった脅威の名前がありません: %q", admin)
			}
			if q := e.quarantined(t); len(q) != 0 {
				t.Errorf("隔離の場所に残っています: %v", q)
			}
			recs := e.records(t)
			if len(recs) != 1 || recs[0].verdict != c.verdict || recs[0].reason == "" || recs[0].sha == "" || recs[0].scanner != scantest.Name {
				t.Errorf("記録: %+v", recs)
			}
			if strings.Contains(recs[0].reason, e.dir) {
				t.Errorf("記録の理由に内部の場所が入っています: %q", recs[0].reason)
			}
		})
	}
}

// 検査器を組み立てていなければ（nil）、検査を省かずに、どのファイルも受け付けない。
func TestReceiveWithoutScannerRejects(t *testing.T) {
	in := filescan.New(filescan.Options{Dir: t.TempDir()})
	_, err := in.Receive(ctx, filescan.Request{Name: "a.pdf", Body: strings.NewReader(goodPDF), MaxBytes: 1 << 20, Policy: filescan.AllKnown()})
	var se *filescan.ScanError
	if !errors.As(err, &se) || se.Verdict != filescan.VerdictUnavailable {
		t.Errorf("検査器が無いのに受け付けました: %v", err)
	}
}

// 大きすぎる・空・通信が途中で切れたものは、何も残さない（通信の切れは、ファイルの判定ではないため記録しない）。
func TestReceiveSizeAndInterruption(t *testing.T) {
	e := newIntake(t, time.Second)
	p := filescan.AllKnown()
	if _, err := e.in.Receive(ctx, filescan.Request{Name: "a.txt", Body: strings.NewReader(strings.Repeat("x", 100)), MaxBytes: 10, Policy: p}); !errors.Is(err, filescan.ErrTooLarge) {
		t.Errorf("大きすぎるものを受け付けました: %v", err)
	}
	if _, err := e.in.Receive(ctx, filescan.Request{Name: "a.txt", Body: strings.NewReader("x"), SizeHint: 100, MaxBytes: 10, Policy: p}); !errors.Is(err, filescan.ErrTooLarge) {
		t.Errorf("送る前の大きさで断りませんでした: %v", err)
	}
	if _, err := e.in.Receive(ctx, filescan.Request{Name: "a.txt", Body: strings.NewReader(""), MaxBytes: 10, Policy: p}); !errors.Is(err, filescan.ErrEmpty) {
		t.Errorf("空のものを受け付けました: %v", err)
	}
	cut := io.MultiReader(strings.NewReader("途中まで"), errReader{})
	if _, err := e.in.Receive(ctx, filescan.Request{Name: "a.txt", Body: cut, MaxBytes: 1 << 20, Policy: p}); !errors.Is(err, filescan.ErrInterrupted) {
		t.Errorf("途中で切れたものを受け付けました: %v", err)
	}
	if q := e.quarantined(t); len(q) != 0 {
		t.Errorf("隔離の場所に残っています: %v", q)
	}
	if recs := e.records(t); len(recs) != 3 {
		t.Errorf("記録（大きすぎる 2 件と空 1 件）: %+v", recs)
	}
}

type errReader struct{}

func (errReader) Read([]byte) (int, error) { return 0, errors.New("通信が切れました") }

// 同じ人から短い時間に多く断っても、記録は 30 件までにして、超えたことを操作履歴に 1 回だけ残す。
func TestRejectRecordsAreLimited(t *testing.T) {
	e := newIntake(t, time.Second)
	for i := 0; i < 40; i++ {
		if _, err := e.receive("setup.exe", "MZ", filescan.AllKnown()); !filescan.IsRejection(err) {
			t.Fatal(err)
		}
	}
	if n := e.count(t, `SELECT COUNT(*) FROM file_scan`); n != 30 {
		t.Errorf("記録の数: %d", n)
	}
	if n := e.count(t, `SELECT COUNT(*) FROM audit_log WHERE action = 'file_reject' AND target_id IS NULL`); n != 1 {
		t.Errorf("記録を省いたことの操作履歴: %d", n)
	}
}

// 試しの検査: 検査器が使えるときは OK、使えないときは理由を返す（記録には残さない）。
func TestProbe(t *testing.T) {
	e := newIntake(t, time.Second)
	if r := e.in.Probe(ctx); !r.OK || r.CheckedAt == "" {
		t.Errorf("試しの検査: %+v", r)
	}
	e.sc.Set(filescan.VerdictUnavailable, "止まっています")
	if r := e.in.Probe(ctx); r.OK || r.Verdict != filescan.VerdictUnavailable || !strings.Contains(r.Message, "止まっています") {
		t.Errorf("試しの検査（使えない）: %+v", r)
	}
	if p := e.in.LastProbe(); p == nil || p.OK {
		t.Errorf("最後の試しの検査: %+v", p)
	}
	if q := e.quarantined(t); len(q) != 0 {
		t.Errorf("隔離の場所に残っています: %v", q)
	}
	if n := e.count(t, `SELECT COUNT(*) FROM file_scan`); n != 0 {
		t.Errorf("試しの検査を記録しました: %d", n)
	}
}

// 起動のときに、隔離の場所に残ったものを片付ける。
func TestCleanupQuarantine(t *testing.T) {
	e := newIntake(t, time.Second)
	if err := os.MkdirAll(e.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"a.part", "b.part"} {
		if err := os.WriteFile(filepath.Join(e.dir, n), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if n := e.in.CleanupQuarantine(); n != 2 || len(e.quarantined(t)) != 0 {
		t.Errorf("片付けた数: %d・残り: %v", n, e.quarantined(t))
	}
}

// 記録の一覧と件数（管理の画面に出すもの）。
func TestRecentAndSummarize(t *testing.T) {
	e := newIntake(t, time.Second)
	f, err := e.receive("a.pdf", goodPDF, filescan.AllKnown())
	if err != nil {
		t.Fatal(err)
	}
	f.Discard()
	if _, err := e.receive("b.txt", scantest.Marker, filescan.AllKnown()); err == nil {
		t.Fatal("見つけたものを受け付けました")
	}
	all, err := filescan.Recent(ctx, e.db.Read(), false, 10)
	if err != nil || len(all) != 2 {
		t.Fatalf("一覧: %v %+v", err, all)
	}
	bad, err := filescan.Recent(ctx, e.db.Read(), true, 10)
	if err != nil || len(bad) != 1 || bad[0].Verdict != "infected" || bad[0].Threats != scantest.ThreatName || bad[0].VerdictLabel != "ウイルスを検出" {
		t.Errorf("受け付けなかった一覧: %v %+v", err, bad)
	}
	s, err := filescan.Summarize(ctx, e.db.Read(), "2000-01-01T00:00:00Z")
	if err != nil || s.Counts["clean"] != 1 || s.Counts["infected"] != 1 || s.LastScannedAt == "" {
		t.Errorf("件数: %v %+v", err, s)
	}
}
