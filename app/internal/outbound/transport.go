package outbound

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"mime"
	"net"
	"net/mail"
	"net/smtp"
	"net/textproto"
	"strconv"
	"strings"
	"time"
)

// Transport は、1 通を外へ送る口。
//
// 送り方は 2 つ。
//   - none: 何も設定していない（既定）。送らずに ErrNotConfigured を返す
//   - smtp: 会社のメールサーバー。STARTTLS か TLS が必須で、暗号化できないサーバーには送らない
type Transport interface {
	// Name は送り方の名前（記録に残す）
	Name() string
	// Send は 1 通を送る。誤りには、宛先・本文を入れない（サーバーの返事には宛先が入ることがある）
	Send(ctx context.Context, m Message) error
}

// Message は送る 1 通（宛先は 1 件だけ。CC・BCC は持たない）。
type Message struct {
	To      string
	Subject string
	Body    string
	// Attachment は添付（無ければ nil）
	Attachment *Attachment
	// From・FromName・ReplyTo は差出人（設定から入れる）
	From     string
	FromName string
	ReplyTo  string
}

// Validate は、見出しへの差し込みと大きすぎる中身を断る。
func (m Message) Validate() error {
	if _, err := NormalizeAddress(m.To); err != nil {
		return err
	}
	if _, err := checkSubject(m.Subject); err != nil {
		return err
	}
	if _, err := checkBody(m.Body); err != nil {
		return err
	}
	if m.From != "" {
		if _, err := mail.ParseAddress(m.From); err != nil {
			return errors.New("差出人のメールアドレスの形が正しくありません")
		}
	}
	if strings.ContainsAny(m.FromName, "\r\n") || strings.ContainsAny(m.ReplyTo, "\r\n") {
		return errors.New("差出人・返信先に改行は入れられません")
	}
	if m.Attachment != nil && m.Attachment.Size() > MaxAttachmentBytes {
		return fmt.Errorf("添付が大きすぎます（%d バイトまで）", int64(MaxAttachmentBytes))
	}
	return nil
}

// ---------------------------------------------------------------------------
// 何も設定していない
// ---------------------------------------------------------------------------

// Disabled は、何も設定していない送り方（送らない）。
type Disabled struct{}

// Name は送り方の名前。
func (Disabled) Name() string { return "none" }

// Send は送らずに「設定していません」を返す。
func (Disabled) Send(context.Context, Message) error { return ErrNotConfigured }

// ---------------------------------------------------------------------------
// SMTP
// ---------------------------------------------------------------------------

// SMTP は、会社のメールサーバーへ送る（暗号化が必須）。
type SMTP struct {
	Host     string
	Port     int
	Security string // starttls / tls
	User     string // 空なら認証しない
	Password string
	From     string
	FromName string
	ReplyTo  string

	// LocalName は EHLO で名乗る名前（空なら localhost）
	LocalName string
	// TLSConfig は、試験で証明書の確かめ方を差し替えるときだけ使う
	TLSConfig *tls.Config
	// Timeout は 1 通を送り終えるまでの上限（0 なら 60 秒）
	Timeout time.Duration
	Now     func() time.Time
}

// Name は送り方の名前。
func (s *SMTP) Name() string { return "smtp" }

// Send は 1 通を送る。誤りの説明には、段階と番号だけを入れる（宛先・本文は入れない）。
func (s *SMTP) Send(ctx context.Context, m Message) error {
	if err := m.Validate(); err != nil {
		return err
	}
	from := m.From
	if from == "" {
		from = s.From
	}
	fromAddr, err := mail.ParseAddress(strings.TrimSpace(from))
	if err != nil {
		return errors.New("差出人のメールアドレスが正しくありません（社外送信の設定を確かめてください）")
	}
	raw, err := s.build(m, fromAddr)
	if err != nil {
		return err
	}

	timeout := s.Timeout
	if timeout <= 0 {
		timeout = 60 * time.Second
	}
	deadline := time.Now().Add(timeout)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	dctx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()

	tc := s.tlsConfig()
	var (
		dialer net.Dialer
		conn   net.Conn
	)
	addr := net.JoinHostPort(s.Host, strconv.Itoa(s.Port))
	if s.Security == SecurityTLS {
		conn, err = (&tls.Dialer{NetDialer: &dialer, Config: tc}).DialContext(dctx, "tcp", addr)
	} else {
		conn, err = dialer.DialContext(dctx, "tcp", addr)
	}
	if err != nil {
		return fmt.Errorf("メールサーバーにつながりません: %w", err)
	}
	_ = conn.SetDeadline(deadline)
	c, err := smtp.NewClient(conn, s.Host)
	if err != nil {
		_ = conn.Close()
		return stageErr("あいさつ", err)
	}
	defer func() { _ = c.Close() }()

	local := s.LocalName
	if local == "" {
		local = "localhost"
	}
	if err := c.Hello(local); err != nil {
		return stageErr("EHLO", err)
	}
	if s.Security != SecurityTLS {
		if ok, _ := c.Extension("STARTTLS"); !ok {
			return errors.New("メールサーバーが STARTTLS に対応していないため、送りません（暗号化されない通信でメールを送らない決まりです）")
		}
		if err := c.StartTLS(tc); err != nil {
			return stageErr("STARTTLS", err)
		}
	}
	if s.User != "" {
		if ok, _ := c.Extension("AUTH"); !ok {
			return errors.New("メールサーバーが認証（AUTH）に対応していません。利用者名の設定を確かめてください")
		}
		if err := c.Auth(smtp.PlainAuth("", s.User, s.Password, s.Host)); err != nil {
			return stageErr("認証", err)
		}
	}
	if err := c.Mail(fromAddr.Address); err != nil {
		return stageErr("MAIL FROM", err)
	}
	if err := c.Rcpt(strings.TrimSpace(m.To)); err != nil {
		return stageErr("RCPT TO", err)
	}
	w, err := c.Data()
	if err != nil {
		return stageErr("DATA", err)
	}
	if _, err := w.Write(raw); err != nil {
		return stageErr("本文", err)
	}
	if err := w.Close(); err != nil {
		return stageErr("本文の終わり", err)
	}
	if err := c.Quit(); err != nil {
		return stageErr("QUIT", err)
	}
	return nil
}

func (s *SMTP) tlsConfig() *tls.Config {
	tc := &tls.Config{ServerName: s.Host, MinVersion: tls.VersionTLS12}
	if s.TLSConfig != nil {
		tc = s.TLSConfig.Clone()
		if tc.ServerName == "" {
			tc.ServerName = s.Host
		}
		if tc.MinVersion < tls.VersionTLS12 {
			tc.MinVersion = tls.VersionTLS12
		}
	}
	return tc
}

// stageErr は、サーバーの返事の番号と段階だけを残した誤りにする（返事の文には宛先が入ることがある）。
func stageErr(stage string, err error) error {
	var te *textproto.Error
	if errors.As(err, &te) {
		return fmt.Errorf("メールサーバーが %s の段階で断りました（番号 %d）", stage, te.Code)
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return fmt.Errorf("メールサーバーとの通信が %s の段階で時間切れになりました", stage)
	}
	return fmt.Errorf("メールサーバーとの通信が %s の段階で失敗しました: %w", stage, err)
}

// build は、見出しと本文（UTF-8・base64）と添付（multipart/mixed）を組み立てる。
func (s *SMTP) build(m Message, from *mail.Address) ([]byte, error) {
	now := time.Now
	if s.Now != nil {
		now = s.Now
	}
	name := m.FromName
	if name == "" {
		name = s.FromName
	}
	sender := &mail.Address{Name: name, Address: from.Address}
	domain := from.Address[strings.LastIndex(from.Address, "@")+1:]
	replyTo := m.ReplyTo
	if replyTo == "" {
		replyTo = s.ReplyTo
	}

	var b bytes.Buffer
	header := func(k, v string) { b.WriteString(k + ": " + v + "\r\n") }
	header("From", sender.String())
	header("To", "<"+strings.TrimSpace(m.To)+">")
	header("Subject", EncodeSubject(m.Subject))
	if replyTo != "" {
		header("Reply-To", "<"+strings.TrimSpace(replyTo)+">")
	}
	header("Date", now().Format(time.RFC1123Z))
	header("Message-ID", "<"+randomHex(16)+"@"+domain+">")
	header("Auto-Submitted", "auto-generated")
	header("MIME-Version", "1.0")

	body := strings.ReplaceAll(strings.ReplaceAll(m.Body, "\r\n", "\n"), "\n", "\r\n")
	if m.Attachment == nil || len(m.Attachment.Bytes) == 0 {
		header("Content-Type", "text/plain; charset=UTF-8")
		header("Content-Transfer-Encoding", "base64")
		b.WriteString("\r\n")
		writeBase64(&b, []byte(body))
		return b.Bytes(), nil
	}

	boundary := randomHex(16)
	header("Content-Type", `multipart/mixed; boundary="`+boundary+`"`)
	b.WriteString("\r\n")
	b.WriteString("--" + boundary + "\r\n")
	b.WriteString("Content-Type: text/plain; charset=UTF-8\r\n")
	b.WriteString("Content-Transfer-Encoding: base64\r\n\r\n")
	writeBase64(&b, []byte(body))
	b.WriteString("\r\n--" + boundary + "\r\n")
	b.WriteString("Content-Type: application/pdf\r\n")
	b.WriteString("Content-Transfer-Encoding: base64\r\n")
	disp := mime.FormatMediaType("attachment", map[string]string{"filename": m.Attachment.FileName})
	if disp == "" {
		disp = "attachment"
	}
	b.WriteString("Content-Disposition: " + disp + "\r\n\r\n")
	writeBase64(&b, m.Attachment.Bytes)
	b.WriteString("\r\n--" + boundary + "--\r\n")
	return b.Bytes(), nil
}

// writeBase64 は、76 文字で折り返した base64 を書く。
func writeBase64(b *bytes.Buffer, data []byte) {
	enc := base64.StdEncoding.EncodeToString(data)
	for len(enc) > 76 {
		b.WriteString(enc[:76] + "\r\n")
		enc = enc[76:]
	}
	b.WriteString(enc + "\r\n")
}

// EncodeSubject は件名を RFC 2047 の形（UTF-8・B）にし、長いときは折り返す。
func EncodeSubject(s string) string {
	return strings.ReplaceAll(mime.BEncoding.Encode("UTF-8", s), "?= =?", "?=\r\n =?")
}

func randomHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		// 乱数が取れないときは時刻で代える（見分けが付けばよい値のため）
		return hex.EncodeToString([]byte(time.Now().UTC().Format(time.RFC3339Nano)))
	}
	return hex.EncodeToString(b)
}
