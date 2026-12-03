package outbound_test

// 帳票の社外送信と社外通知の試験。
//
// 本物のメールは送らない。偽の SMTP サーバー（この試験の中だけで動く）へ送り、
// 宛先・添付・見出し・記録を確かめる。

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/hex"
	"math/big"
	"net"
	"net/textproto"
	"strings"
	"sync"
	"testing"
	"time"

	"gyomu/app/internal/biz"
	"gyomu/app/internal/branding"
	"gyomu/app/internal/outbound"
	"gyomu/app/internal/store"
	"gyomu/app/internal/testfixture"
	"gyomu/app/internal/timeutil"
)

// ---------------------------------------------------------------------------
// 偽の SMTP サーバー
// ---------------------------------------------------------------------------

type fakeSMTP struct {
	ln        net.Listener
	tlsConfig *tls.Config // nil なら STARTTLS を名乗らない
	mu        sync.Mutex
	sessions  int
	commands  []string
	data      []string
}

func startFakeSMTP(t *testing.T, tlsConfig *tls.Config) *fakeSMTP {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeSMTP{ln: ln, tlsConfig: tlsConfig}
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go f.serve(conn)
		}
	}()
	t.Cleanup(func() { _ = ln.Close() })
	return f
}

func (f *fakeSMTP) port() int { return f.ln.Addr().(*net.TCPAddr).Port }

func (f *fakeSMTP) serve(conn net.Conn) {
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	f.mu.Lock()
	f.sessions++
	f.mu.Unlock()
	tp := textproto.NewConn(conn)
	_ = tp.PrintfLine("220 fake.example.jp ESMTP")
	tlsOn := false
	for {
		line, err := tp.ReadLine()
		if err != nil {
			return
		}
		f.mu.Lock()
		f.commands = append(f.commands, line)
		f.mu.Unlock()
		cmd := strings.ToUpper(line)
		switch {
		case strings.HasPrefix(cmd, "EHLO"):
			lines := []string{"fake.example.jp"}
			if f.tlsConfig != nil && !tlsOn {
				lines = append(lines, "STARTTLS")
			}
			lines = append(lines, "AUTH PLAIN")
			for i, l := range lines {
				sep := "-"
				if i == len(lines)-1 {
					sep = " "
				}
				_ = tp.PrintfLine("250%s%s", sep, l)
			}
		case cmd == "STARTTLS" && f.tlsConfig != nil:
			_ = tp.PrintfLine("220 go ahead")
			tc := tls.Server(conn, f.tlsConfig)
			if err := tc.Handshake(); err != nil {
				return
			}
			tlsOn = true
			tp = textproto.NewConn(tc)
		case strings.HasPrefix(cmd, "AUTH PLAIN"):
			_ = tp.PrintfLine("235 ok")
		case strings.HasPrefix(cmd, "MAIL FROM:"), strings.HasPrefix(cmd, "RCPT TO:"):
			_ = tp.PrintfLine("250 ok")
		case cmd == "DATA":
			_ = tp.PrintfLine("354 go")
			lines, err := tp.ReadDotLines()
			if err != nil {
				return
			}
			f.mu.Lock()
			f.data = append(f.data, strings.Join(lines, "\n"))
			f.mu.Unlock()
			_ = tp.PrintfLine("250 queued")
		case cmd == "QUIT":
			_ = tp.PrintfLine("221 bye")
			return
		default:
			_ = tp.PrintfLine("502 unknown")
		}
	}
}

// sent は、送られた 1 通ずつの中身を返す。
func (f *fakeSMTP) sent() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string{}, f.data...)
}

// rcpts は、送られた宛先（RCPT TO）を返す。
func (f *fakeSMTP) rcpts() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, c := range f.commands {
		if strings.HasPrefix(strings.ToUpper(c), "RCPT TO:") {
			out = append(out, c)
		}
	}
	return out
}

func testTLS(t *testing.T) (*tls.Config, *x509.CertPool) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "127.0.0.1"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}, KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, BasicConstraintsValid: true, IsCA: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(cert)
	return &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}, MinVersion: tls.VersionTLS12}, pool
}

// ---------------------------------------------------------------------------
// 試験の下ごしらえ
// ---------------------------------------------------------------------------

// fakeDocs は、発行の時点で固定した帳票を返す口（sales の代わり）。
type fakeDocs struct {
	att *outbound.Attachment
	err error
}

func (f *fakeDocs) FrozenDocument(context.Context, string, int64) (*outbound.Attachment, error) {
	if f.err != nil {
		return nil, f.err
	}
	cp := *f.att
	return &cp, nil
}

const pdfBody = "%PDF-1.4 これは試験用の請求書です"

func newAttachment() *outbound.Attachment {
	sum := sha256.Sum256([]byte(pdfBody))
	return &outbound.Attachment{
		FileName: "請求書_INV-2026-0001.pdf", Bytes: []byte(pdfBody), SHA256: hex.EncodeToString(sum[:]),
		SnapshotSHA256: "aaaa1111", DocType: "invoice", DocID: 10, DocNo: "INV-2026-0001", Title: "請求書",
		CustomerID: 1, CustomerName: "取引先株式会社", IssuerName: "自社株式会社",
		IssuedOn: "2026-09-30", Total: 110000, DueOn: "2026-10-31",
	}
}

var actor = biz.Actor{UserID: 1, LoginID: "u1"}

type env struct {
	db    *store.DB
	svc   *outbound.Service
	smtp  *fakeSMTP
	docs  *fakeDocs
	ctx   context.Context
	pool  *x509.CertPool
	users []int64
}

// newEnv は、DB・お客様・偽の SMTP サーバー・社外送信の係を用意する（送り方は設定済み）。
func newEnv(t *testing.T, withTLS bool) *env {
	t.Helper()
	db := testfixture.NewDB(t)
	testfixture.Company(t, db, "自社株式会社")
	ctx := context.Background()
	now := timeutil.NowString()
	if _, err := db.Write().ExecContext(ctx, `
        INSERT INTO customer (id, code, name, email, created_at, updated_at)
        VALUES (1, 'C001', '取引先株式会社', 'kokyaku@example.jp', ?, ?)`, now, now); err != nil {
		t.Fatal(err)
	}
	// 操作する人（actor.UserID = 1）
	if _, err := db.Write().ExecContext(ctx, `
        INSERT INTO app_user (id, login_id, display_name, password_hash, password_changed_at, created_at, updated_at)
        VALUES (1, 'u1', '送信担当', 'x', ?, ?, ?)`, now, now, now); err != nil {
		t.Fatal(err)
	}
	var serverTLS *tls.Config
	var pool *x509.CertPool
	if withTLS {
		serverTLS, pool = testTLS(t)
	}
	f := startFakeSMTP(t, serverTLS)
	docs := &fakeDocs{att: newAttachment()}
	svc := outbound.NewService(db, docs)
	svc.Transport = func(context.Context, outbound.Settings) (outbound.Transport, error) {
		return &outbound.SMTP{
			Host: "127.0.0.1", Port: f.port(), Security: outbound.SecuritySTARTTLS,
			User: "user", Password: "pass", From: "info@jisha.example.jp", FromName: "自社株式会社",
			TLSConfig: &tls.Config{RootCAs: pool}, Timeout: 5 * time.Second,
		}, nil
	}
	e := &env{db: db, svc: svc, smtp: f, docs: docs, ctx: ctx, pool: pool}
	e.configure(t)
	return e
}

// configure は、送り方を設定する（会社の SMTP）。
func (e *env) configure(t *testing.T) {
	t.Helper()
	if _, err := e.svc.SaveSettings(e.ctx, outbound.SettingsInput{
		Mode: outbound.ModeSMTP, Host: "smtp.example.jp", Port: 587, Security: outbound.SecuritySTARTTLS,
		Username: "user", Password: "pass", FromAddress: "info@jisha.example.jp", FromName: "自社株式会社",
		PerUserHourly: 20, PerCompanyHour: 60, PerCustomerDay: 10,
	}, actor); err != nil {
		t.Fatalf("設定を保存できません: %v", err)
	}
}

// send は、プレビューを取ってから 1 通送る。
func (e *env) send(t *testing.T, to string) (*outbound.HistoryItem, error) {
	t.Helper()
	p, err := e.svc.Preview(e.ctx, outbound.PreviewInput{DocType: "invoice", DocID: 10, To: to}, actor)
	if err != nil {
		return nil, err
	}
	return e.svc.Send(e.ctx, outbound.SendInput{
		DocType: "invoice", DocID: 10, To: p.To, ConfirmAddress: p.To, ConfirmToken: p.ConfirmToken,
		Subject: p.Subject, Body: p.Body,
	}, actor)
}

// ---------------------------------------------------------------------------
// 送る（§16）
// ---------------------------------------------------------------------------

// 発行の時点で固定した版を添付し、その版（写しの SHA-256）を記録に残す。宛先は 1 件だけ。
func TestSendAttachesTheFrozenVersionAndRecordsItsHash(t *testing.T) {
	e := newEnv(t, true)
	item, err := e.send(t, "kokyaku@example.jp")
	if err != nil {
		t.Fatalf("送れません: %v", err)
	}
	if item.Status != outbound.StatusSent || item.SnapshotSHA256 != "aaaa1111" {
		t.Fatalf("記録: %+v", item)
	}
	if item.AttachmentSHA256 != newAttachment().SHA256 || item.AttachmentName != "請求書_INV-2026-0001.pdf" {
		t.Errorf("添付の記録: %+v", item)
	}
	sent := e.smtp.sent()
	if len(sent) != 1 {
		t.Fatalf("送った数: %d", len(sent))
	}
	raw := sent[0]
	if !strings.Contains(raw, "To: <kokyaku@example.jp>") {
		t.Errorf("宛先の見出しがありません: %s", raw)
	}
	// 添付の中身が、固定した版の PDF と同じであること
	if !strings.Contains(raw, base64.StdEncoding.EncodeToString([]byte(pdfBody))) {
		t.Errorf("添付が固定した版と違います: %s", raw)
	}
	if !strings.Contains(raw, "multipart/mixed") || !strings.Contains(strings.ToLower(raw), "application/pdf") {
		t.Errorf("添付の形: %s", raw)
	}
}

// 1 通に別のお客様が混ざらない（CC・BCC は持たず、宛先は 1 件だけ）。
func TestNoMixedRecipients(t *testing.T) {
	e := newEnv(t, true)
	for _, bad := range []string{
		"a@example.jp, b@example.jp",
		"a@example.jp\r\nBcc: b@example.jp",
		"a@example.jp;b@example.jp",
	} {
		if _, err := e.send(t, bad); err == nil {
			t.Errorf("複数の宛先を受け付けました: %q", bad)
		}
	}
	if _, err := e.send(t, "kokyaku@example.jp"); err != nil {
		t.Fatalf("送れません: %v", err)
	}
	if got := e.smtp.rcpts(); len(got) != 1 {
		t.Fatalf("宛先の数: %v", got)
	}
	raw := e.smtp.sent()[0]
	if strings.Contains(strings.ToLower(raw), "\nbcc:") || strings.Contains(strings.ToLower(raw), "\ncc:") {
		t.Errorf("CC・BCC の見出しがあります: %s", raw)
	}
}

// プレビューと違う帳票・宛先では送れない（誤送信の防止）。確かめの宛先が違うときも送らない。
func TestSendNeedsThePreviewOfTheSameDocumentAndAddress(t *testing.T) {
	e := newEnv(t, true)
	p, err := e.svc.Preview(e.ctx, outbound.PreviewInput{DocType: "invoice", DocID: 10, To: "kokyaku@example.jp"}, actor)
	if err != nil {
		t.Fatal(err)
	}
	// 宛先だけ書き換えた（プレビューの合言葉が合わない）
	if _, err := e.svc.Send(e.ctx, outbound.SendInput{
		DocType: "invoice", DocID: 10, To: "hoka@example.jp", ConfirmAddress: "hoka@example.jp",
		ConfirmToken: p.ConfirmToken, Subject: p.Subject, Body: p.Body}, actor); err == nil {
		t.Error("プレビューと違う宛先へ送れてしまいました")
	}
	// 確かめの宛先が違う
	if _, err := e.svc.Send(e.ctx, outbound.SendInput{
		DocType: "invoice", DocID: 10, To: p.To, ConfirmAddress: "chigau@example.jp",
		ConfirmToken: p.ConfirmToken, Subject: p.Subject, Body: p.Body}, actor); err == nil {
		t.Error("確かめの宛先が違うのに送れてしまいました")
	}
	// 帳票の版が変わった（写しの SHA-256 が違う）
	e.docs.att.SnapshotSHA256 = "bbbb2222"
	if _, err := e.svc.Send(e.ctx, outbound.SendInput{
		DocType: "invoice", DocID: 10, To: p.To, ConfirmAddress: p.To,
		ConfirmToken: p.ConfirmToken, Subject: p.Subject, Body: p.Body}, actor); err == nil {
		t.Error("プレビューと違う版を送れてしまいました")
	}
	if n := len(e.smtp.sent()); n != 0 {
		t.Errorf("送ってしまいました: %d 通", n)
	}
}

// 送らない宛先には送らない。解除すれば送れる。
func TestSuppressionStopsSending(t *testing.T) {
	e := newEnv(t, true)
	if err := e.svc.Suppress(e.ctx, "kokyaku@example.jp", outbound.SuppressBounce, "宛先不明で戻ってきた", actor); err != nil {
		t.Fatal(err)
	}
	if _, err := e.send(t, "kokyaku@example.jp"); err == nil {
		t.Fatal("送らない宛先へ送れてしまいました")
	}
	list, err := e.svc.ListSuppressions(e.ctx, false)
	if err != nil || len(list) != 1 {
		t.Fatalf("送らない宛先の一覧: %v %+v", err, list)
	}
	if err := e.svc.ReleaseSuppression(e.ctx, list[0].ID, actor); err != nil {
		t.Fatal(err)
	}
	if _, err := e.send(t, "kokyaku@example.jp"); err != nil {
		t.Fatalf("解除したのに送れません: %v", err)
	}
}

// レート制限（人ごとの 1 時間）に達したら送らない。
func TestRateLimitPerUser(t *testing.T) {
	e := newEnv(t, true)
	if _, err := e.svc.SaveSettings(e.ctx, outbound.SettingsInput{
		Mode: outbound.ModeSMTP, Host: "smtp.example.jp", Port: 587, Security: outbound.SecuritySTARTTLS,
		FromAddress: "info@jisha.example.jp", PerUserHourly: 1, PerCompanyHour: 60, PerCustomerDay: 10,
	}, actor); err != nil {
		t.Fatal(err)
	}
	if _, err := e.send(t, "kokyaku@example.jp"); err != nil {
		t.Fatalf("1 通目: %v", err)
	}
	_, err := e.send(t, "kokyaku@example.jp")
	if err == nil || !biz.IsCode(err, "outbound_rate_limited") {
		t.Fatalf("上限に達しても送れました: %v", err)
	}
}

// お客様ごとの 1 日の上限。
func TestRateLimitPerCustomer(t *testing.T) {
	e := newEnv(t, true)
	if _, err := e.svc.SaveSettings(e.ctx, outbound.SettingsInput{
		Mode: outbound.ModeSMTP, Host: "smtp.example.jp", Port: 587, Security: outbound.SecuritySTARTTLS,
		FromAddress: "info@jisha.example.jp", PerUserHourly: 20, PerCompanyHour: 60, PerCustomerDay: 1,
	}, actor); err != nil {
		t.Fatal(err)
	}
	if _, err := e.send(t, "kokyaku@example.jp"); err != nil {
		t.Fatalf("1 通目: %v", err)
	}
	if _, err := e.send(t, "kokyaku@example.jp"); err == nil {
		t.Fatal("同じお客様への 1 日の上限を超えて送れました")
	}
}

// 登録と違う宛先へ送ると、宛先変更履歴に残る。再送も記録に残る。
func TestAddressChangeAndResendAreRecorded(t *testing.T) {
	e := newEnv(t, true)
	item, err := e.send(t, "betsu@example.jp")
	if err != nil {
		t.Fatalf("送れません: %v", err)
	}
	changes, err := e.svc.AddressChanges(e.ctx, 1, 10)
	if err != nil || len(changes) != 1 {
		t.Fatalf("宛先変更履歴: %v %+v", err, changes)
	}
	if changes[0].FromAddress != "kokyaku@example.jp" || changes[0].ToAddress != "betsu@example.jp" {
		t.Errorf("宛先変更履歴の中身: %+v", changes[0])
	}
	again, err := e.svc.Resend(e.ctx, item.ID, "kokyaku@example.jp", "元の宛先へ送り直し", "kokyaku@example.jp", actor)
	if err != nil {
		t.Fatalf("再送できません: %v", err)
	}
	if again.ResendOf != item.ID {
		t.Errorf("再送の記録: %+v", again)
	}
	list, err := e.svc.History(e.ctx, outbound.HistoryFilter{DocType: "invoice", DocID: 10})
	if err != nil || len(list) != 2 {
		t.Fatalf("送信履歴: %v %d 件", err, len(list))
	}
	for _, h := range list {
		if h.CreatedBy == "" && h.To == "" {
			t.Errorf("送信履歴に送った人・宛先がありません: %+v", h)
		}
	}
}

// 設定していなければ送らない。止めているときも送らない。送れなかったことは記録に残る。
func TestNotConfiguredAndStoppedDoNotSend(t *testing.T) {
	e := newEnv(t, true)
	// 設定なし
	if _, err := e.svc.SaveSettings(e.ctx, outbound.SettingsInput{Mode: outbound.ModeNone}, actor); err != nil {
		t.Fatal(err)
	}
	if _, err := e.send(t, "kokyaku@example.jp"); err == nil || !biz.IsCode(err, "outbound_not_configured") {
		t.Fatalf("設定していないのに送れました: %v", err)
	}
	// 設定はあるが止めている
	e.configure(t)
	if _, err := e.svc.SaveSettings(e.ctx, outbound.SettingsInput{
		Mode: outbound.ModeSMTP, Host: "smtp.example.jp", Port: 587, Security: outbound.SecuritySTARTTLS,
		FromAddress: "info@jisha.example.jp", Stopped: true, StoppedReason: "確かめのため",
		PerUserHourly: 20, PerCompanyHour: 60, PerCustomerDay: 10,
	}, actor); err != nil {
		t.Fatal(err)
	}
	if _, err := e.send(t, "kokyaku@example.jp"); err == nil || !biz.IsCode(err, "outbound_stopped") {
		t.Fatalf("止めているのに送れました: %v", err)
	}
	if n := len(e.smtp.sent()); n != 0 {
		t.Errorf("送ってしまいました: %d 通", n)
	}
}

// 送れなかったときも、送ろうとしたことが記録に残る（結果は失敗）。
func TestFailedSendIsRecorded(t *testing.T) {
	e := newEnv(t, true)
	// STARTTLS に対応していないサーバーへ向ける（暗号化できないので送らない）
	plain := startFakeSMTP(t, nil)
	e.svc.Transport = func(context.Context, outbound.Settings) (outbound.Transport, error) {
		return &outbound.SMTP{Host: "127.0.0.1", Port: plain.port(), Security: outbound.SecuritySTARTTLS,
			From: "info@jisha.example.jp", Timeout: 5 * time.Second}, nil
	}
	if _, err := e.send(t, "kokyaku@example.jp"); err == nil {
		t.Fatal("暗号化できないサーバーへ送れてしまいました")
	}
	list, err := e.svc.History(e.ctx, outbound.HistoryFilter{DocType: "invoice", DocID: 10})
	if err != nil || len(list) != 1 {
		t.Fatalf("送信履歴: %v %d 件", err, len(list))
	}
	if list[0].Status != outbound.StatusFailed || list[0].ErrorText == "" {
		t.Errorf("失敗の記録: %+v", list[0])
	}
	if n := len(plain.sent()); n != 0 {
		t.Errorf("暗号化しないまま本文を送りました: %d 通", n)
	}
}

// プレビューは、宛先の候補・添付する版・これまでの送信を示し、送れないときは理由を返す。
func TestPreviewShowsCandidatesAndWarnings(t *testing.T) {
	e := newEnv(t, true)
	now := timeutil.NowString()
	if _, err := e.db.Write().ExecContext(e.ctx, `
        INSERT INTO customer_contact (customer_id, name, email, is_primary, created_at, updated_at)
        VALUES (1, 'ご担当者', 'tantou@example.jp', 1, ?, ?)`, now, now); err != nil {
		t.Fatal(err)
	}
	p, err := e.svc.Preview(e.ctx, outbound.PreviewInput{DocType: "invoice", DocID: 10}, actor)
	if err != nil {
		t.Fatal(err)
	}
	if p.To != "kokyaku@example.jp" || len(p.Candidates) != 2 || !p.CanSend {
		t.Fatalf("プレビュー: %+v", p)
	}
	if !strings.Contains(p.Subject, "INV-2026-0001") || !strings.Contains(p.Body, "取引先株式会社") {
		t.Errorf("件名・本文のひな型: %q %q", p.Subject, p.Body)
	}
	if p.AttachmentName != "請求書_INV-2026-0001.pdf" || p.Document.SnapshotSHA256 != "aaaa1111" {
		t.Errorf("添付する版: %+v", p)
	}
	if _, err := e.send(t, "kokyaku@example.jp"); err != nil {
		t.Fatal(err)
	}
	p2, err := e.svc.Preview(e.ctx, outbound.PreviewInput{DocType: "invoice", DocID: 10}, actor)
	if err != nil {
		t.Fatal(err)
	}
	if len(p2.Sent) != 1 || len(p2.Warnings) == 0 {
		t.Errorf("2 回目のプレビュー: %+v", p2)
	}
}

// ---------------------------------------------------------------------------
// 社外通知（§17）
// ---------------------------------------------------------------------------

// notification は、アプリの中のお知らせを 1 件作り、その人へ届ける。
func (e *env) notification(t *testing.T, userID int64, kind, severity, title string) int64 {
	t.Helper()
	now := timeutil.NowString()
	res, err := e.db.Write().ExecContext(e.ctx, `
        INSERT INTO notification (kind, severity, title, body, link_path, source_module, source_type, created_at)
        VALUES (?, ?, ?, ?, '/approvals', 'approval', 'approval_request', ?)`,
		kind, severity, title, "この本文は社外へ出さない（金額 1,234,567 円）", now)
	if err != nil {
		t.Fatal(err)
	}
	id, _ := res.LastInsertId()
	if _, err := e.db.Write().ExecContext(e.ctx,
		`INSERT INTO notification_recipient (notification_id, user_id) VALUES (?, ?)`, id, userID); err != nil {
		t.Fatal(err)
	}
	return id
}

// user は、業務用のメールアドレスを登録した利用者を作る。
func (e *env) user(t *testing.T, loginID, name, email string) int64 {
	t.Helper()
	empID := testfixture.Employee(t, e.db, loginID, name, "太郎", 0)
	if _, err := e.db.Write().ExecContext(e.ctx, `UPDATE employee SET email = ? WHERE id = ?`, email, empID); err != nil {
		t.Fatal(err)
	}
	return testfixture.User(t, e.db, loginID, name, empID)
}

// 社外通知は既定で無効。有効にし、宛先を確かめてはじめて届く。止めれば届かない。
func TestNoticesAreOffByDefaultAndNeedConfirmedRecipients(t *testing.T) {
	e := newEnv(t, true)
	uid := e.user(t, "tanaka", "田中", "tanaka@jisha.example.jp")
	e.notification(t, uid, "approval_requested", "info", "承認をお願いします: 見積 Q-1")

	ns, err := e.svc.NoticeSettings(e.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if ns.Enabled || len(ns.Categories) != 0 {
		t.Fatalf("既定で有効になっています: %+v", ns)
	}
	// 無効のあいだは 1 通も送らない
	if res, err := e.svc.RelayNotices(e.ctx, branding.Defaults().DisplayName, 100); err != nil || res.Sent != 0 {
		t.Fatalf("無効なのに送りました: %v %+v", err, res)
	}
	if n := len(e.smtp.sent()); n != 0 {
		t.Fatalf("無効なのに送りました: %d 通", n)
	}

	// 有効にして、種類も選ぶ（宛先はまだ確かめていない）
	if _, err := e.svc.SaveNoticeSettings(e.ctx, outbound.NoticeInput{
		Enabled: true, PerUserDaily: 20, LoginURL: "https://192.168.1.10:8443/",
		Categories: map[string]bool{"approval_pending": true}}, actor); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.AddNoticeRecipient(e.ctx, uid, actor); err != nil {
		t.Fatal(err)
	}
	id2 := e.notification(t, uid, "approval_requested", "info", "承認をお願いします: 見積 Q-2")
	if res, err := e.svc.RelayNotices(e.ctx, branding.Defaults().DisplayName, 100); err != nil || res.Sent != 0 {
		t.Fatalf("確かめていない宛先へ送りました: %v %+v", err, res)
	}

	// 確かめると届く
	if _, err := e.svc.ConfirmNoticeRecipient(e.ctx, uid, "tanaka@jisha.example.jp", actor); err != nil {
		t.Fatal(err)
	}
	_ = id2
	id3 := e.notification(t, uid, "approval_requested", "info", "承認をお願いします: 見積 Q-3")
	res, err := e.svc.RelayNotices(e.ctx, branding.Defaults().DisplayName, 100)
	if err != nil || res.Sent != 1 {
		t.Fatalf("確かめたのに届きません: %v %+v", err, res)
	}
	// 同じお知らせを二度送らない
	if res, err := e.svc.RelayNotices(e.ctx, branding.Defaults().DisplayName, 100); err != nil || res.Sent != 0 {
		t.Fatalf("同じお知らせを二度送りました: %v %+v", err, res)
	}
	_ = id3

	// 止めると届かない
	if _, err := e.svc.StopNotices(e.ctx, actor); err != nil {
		t.Fatal(err)
	}
	e.notification(t, uid, "approval_requested", "info", "承認をお願いします: 見積 Q-4")
	if res, err := e.svc.RelayNotices(e.ctx, branding.Defaults().DisplayName, 100); err != nil || res.Sent != 0 {
		t.Fatalf("止めたのに送りました: %v %+v", err, res)
	}
}

// 社外通知の中身は最小限（金額・氏名・件名を入れない）。メールから直接操作できるリンクも入れない。
func TestNoticeContentIsMinimalAndHasNoActionLink(t *testing.T) {
	e := newEnv(t, true)
	uid := e.user(t, "tanaka", "田中", "tanaka@jisha.example.jp")
	if _, err := e.svc.SaveNoticeSettings(e.ctx, outbound.NoticeInput{
		Enabled: true, PerUserDaily: 20, LoginURL: "https://192.168.1.10:8443/",
		Categories: map[string]bool{"approval_pending": true}}, actor); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.AddNoticeRecipient(e.ctx, uid, actor); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.ConfirmNoticeRecipient(e.ctx, uid, "tanaka@jisha.example.jp", actor); err != nil {
		t.Fatal(err)
	}
	e.notification(t, uid, "approval_requested", "info", "承認をお願いします: 見積 Q-1（1,234,567 円・取引先株式会社）")
	if res, err := e.svc.RelayNotices(e.ctx, branding.Defaults().DisplayName, 100); err != nil || res.Sent != 1 {
		t.Fatalf("送れません: %v %+v", err, res)
	}
	sent := e.smtp.sent()
	if len(sent) != 1 {
		t.Fatalf("送った数: %d", len(sent))
	}
	body := decodeBody(t, sent[0])
	for _, ng := range []string{"1,234,567", "取引先株式会社", "Q-1", "田中"} {
		if strings.Contains(body, ng) {
			t.Errorf("社外通知に中身が入っています（%s）: %s", ng, body)
		}
	}
	if !strings.Contains(body, "https://192.168.1.10:8443/") {
		t.Errorf("ログインの画面への案内がありません: %s", body)
	}
	// 合言葉つきのリンク（メールから直接承認・変更できる仕掛け）を入れない
	for _, ng := range []string{"token=", "approve", "?key=", "/api/"} {
		if strings.Contains(strings.ToLower(body), ng) {
			t.Errorf("メールから直接操作できるリンクが入っています（%s）: %s", ng, body)
		}
	}
	if !strings.Contains(sent[0], "To: <tanaka@jisha.example.jp>") {
		t.Errorf("宛先: %s", sent[0])
	}
}

// 有効にしていない種類のお知らせは届かない。試験送信は 1 通だけ送る。
func TestNoticeCategoriesAndTestSend(t *testing.T) {
	e := newEnv(t, true)
	uid := e.user(t, "tanaka", "田中", "tanaka@jisha.example.jp")
	if _, err := e.svc.SaveNoticeSettings(e.ctx, outbound.NoticeInput{
		Enabled: true, PerUserDaily: 20, Categories: map[string]bool{"approval_pending": true}}, actor); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.AddNoticeRecipient(e.ctx, uid, actor); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.ConfirmNoticeRecipient(e.ctx, uid, "tanaka@jisha.example.jp", actor); err != nil {
		t.Fatal(err)
	}
	// 36 協定のお知らせは、まだ選んでいないので届かない
	e.notification(t, uid, "attendance_overtime", "warn", "時間外労働が上限に近づいています")
	if res, err := e.svc.RelayNotices(e.ctx, branding.Defaults().DisplayName, 100); err != nil || res.Sent != 0 {
		t.Fatalf("選んでいない種類が届きました: %v %+v", err, res)
	}
	// 選ぶと届く
	if _, err := e.svc.SaveNoticeSettings(e.ctx, outbound.NoticeInput{
		Enabled: true, PerUserDaily: 20,
		Categories: map[string]bool{"approval_pending": true, "attendance_overtime": true}}, actor); err != nil {
		t.Fatal(err)
	}
	e.notification(t, uid, "attendance_overtime", "warn", "時間外労働が上限に近づいています")
	if res, err := e.svc.RelayNotices(e.ctx, branding.Defaults().DisplayName, 100); err != nil || res.Sent != 1 {
		t.Fatalf("選んだ種類が届きません: %v %+v", err, res)
	}
	// 試験送信
	item, err := e.svc.TestNotice(e.ctx, uid, branding.Defaults().DisplayName, actor)
	if err != nil {
		t.Fatalf("試験送信: %v", err)
	}
	if item.Purpose != outbound.PurposeTest || item.To != "tanaka@jisha.example.jp" {
		t.Errorf("試験送信の記録: %+v", item)
	}
}

// 期限のお知らせは、期限の連携元と、期限を過ぎたかで種類を分ける。
func TestDeadlineNoticesAreClassified(t *testing.T) {
	e := newEnv(t, true)
	uid := e.user(t, "tanaka", "田中", "tanaka@jisha.example.jp")
	if _, err := e.svc.SaveNoticeSettings(e.ctx, outbound.NoticeInput{
		Enabled: true, PerUserDaily: 20, Categories: map[string]bool{"payment_overdue": true}}, actor); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.AddNoticeRecipient(e.ctx, uid, actor); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.ConfirmNoticeRecipient(e.ctx, uid, "tanaka@jisha.example.jp", actor); err != nil {
		t.Fatal(err)
	}
	now := timeutil.NowString()
	res, err := e.db.Write().ExecContext(e.ctx, `
        INSERT INTO deadline_item (source, source_id, title, due_on, status, link_path, created_at, updated_at)
        VALUES ('invoice_payment', 1, '請求 INV-1 の入金', '2026-09-01', 'open', '/invoices/1', ?, ?)`, now, now)
	if err != nil {
		t.Skipf("期限の表がありません: %v", err)
	}
	itemID, _ := res.LastInsertId()
	ins := func(severity string) {
		r, err := e.db.Write().ExecContext(e.ctx, `
            INSERT INTO notification (kind, severity, title, body, link_path, source_module, source_type, source_id, created_at)
            VALUES ('deadline', ?, '【期限切れ】請求の入金予定日', '', '/deadlines', 'deadline', 'deadline_item', ?, ?)`,
			severity, itemID, now)
		if err != nil {
			t.Fatal(err)
		}
		nid, _ := r.LastInsertId()
		if _, err := e.db.Write().ExecContext(e.ctx,
			`INSERT INTO notification_recipient (notification_id, user_id) VALUES (?, ?)`, nid, uid); err != nil {
			t.Fatal(err)
		}
	}
	// 期限より前（warn）は、選んでいない種類なので届かない
	ins("warn")
	if r, err := e.svc.RelayNotices(e.ctx, branding.Defaults().DisplayName, 100); err != nil || r.Sent != 0 {
		t.Fatalf("期限前のお知らせが届きました: %v %+v", err, r)
	}
	// 期限を過ぎた（critical）は「入金の遅れ」として届く
	ins("critical")
	if r, err := e.svc.RelayNotices(e.ctx, branding.Defaults().DisplayName, 100); err != nil || r.Sent != 1 {
		t.Fatalf("入金の遅れが届きません: %v %+v", err, r)
	}
}

// decodeBody は、送られた 1 通の本文（base64）を戻す。
func decodeBody(t *testing.T, raw string) string {
	t.Helper()
	parts := strings.SplitN(raw, "\n\n", 2)
	if len(parts) != 2 {
		t.Fatalf("本文が見つかりません: %s", raw)
	}
	b, err := base64.StdEncoding.DecodeString(strings.ReplaceAll(strings.TrimSpace(parts[1]), "\n", ""))
	if err != nil {
		t.Fatalf("本文を戻せません: %v", err)
	}
	return string(b)
}
