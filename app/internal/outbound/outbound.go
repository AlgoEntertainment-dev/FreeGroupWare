// Package outbound は、確定した帳票を取引先へ送ること（利用者の依頼 §16）と、
// 会社管理者が明示して有効にしたときだけ送る社外通知（§17）を担う。
//
// 社内メール（app/internal/mail）とは別の仕組みで、混ざらない。
//
//   - 送り方は、何も設定していなければ「送れない」（既定）。会社の SMTP（暗号化が必須）を使う
//   - 帳票は、発行の時点で固定した写し（sales_document_snapshot）から作った PDF を添付し、
//     その写しの SHA-256 を記録に残す（あとで登録内容が変わっても、送ったものと同じ PDF を作り直せる）
//   - 1 通の宛先は 1 件だけ。CC・BCC は持たない（別のお客様の宛先が混ざらない）
//   - 送信の前にプレビューを出し、そのプレビューと同じ「帳票の版・宛先」でしか送れない（誤送信の防止）
//   - 送った記録（だれが・いつ・どの宛先へ・どの版を・結果）は消さない。再送・宛先の変更も記録に残る
//   - レート制限（人ごと・会社ごとの 1 時間、お客様ごとの 1 日）と、送らない宛先の一覧（抑止）を持つ
//
// 本物の SMTP・外部メールサービスの認証情報は、この版には含まれていない。設定が無いあいだは
// 「送れません」と答え、送ったことにはしない。
package outbound

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/mail"
	"strings"
	"time"
	"unicode/utf8"

	"gyomu/app/internal/biz"
	"gyomu/app/internal/store"
	"gyomu/app/internal/timeutil"
)

// 送るものの種類（outbound_message.purpose）。
const (
	// PurposeDocument は、確定した帳票を取引先へ送ること
	PurposeDocument = "document"
	// PurposeNotice は、社外通知（承認待ち・36 協定など。中身は最小限）
	PurposeNotice = "notice"
	// PurposeTest は、宛先・設定の確かめの試験送信
	PurposeTest = "test"
)

// 送った結果（outbound_message.status）。
const (
	StatusQueued = "queued"
	StatusSent   = "sent"
	StatusFailed = "failed"
)

// 送らない宛先の理由（outbound_suppression.reason）。
const (
	// SuppressBounce は、宛先不明などで戻ってきたこと
	SuppressBounce = "bounce"
	// SuppressComplaint は、迷惑メールとして申告されたこと
	SuppressComplaint = "complaint"
	// SuppressUnsubscribe は、先方から「送らないでほしい」と言われたこと
	SuppressUnsubscribe = "unsubscribe"
	// SuppressManual は、こちらの判断で止めたこと
	SuppressManual = "manual"
)

// 文字数・大きさの上限。
const (
	// MaxSubjectRunes は件名の上限
	MaxSubjectRunes = 150
	// MaxBodyRunes は本文の上限
	MaxBodyRunes = 5000
	// MaxAttachmentBytes は添付（帳票の PDF）の上限
	MaxAttachmentBytes = 10 << 20
	// maxNoteRunes は、理由・覚え書きの上限
	maxNoteRunes = 500
)

// Service は社外送信の決まりをまとめる。
type Service struct {
	db *store.DB
	// Docs は、発行した帳票の写しと PDF を読む口（sales。読むだけ）。nil なら帳票は送れない
	Docs DocumentSource
	// Transport は送り方（nil なら設定から作る。試験では偽のサーバーへ送る送り方を入れる）
	Transport func(ctx context.Context, st Settings) (Transport, error)
	// Now はいまの時刻（試験で差し替える）
	Now func() time.Time
}

// NewService を作る。
func NewService(db *store.DB, docs DocumentSource) *Service {
	return &Service{db: db, Docs: docs}
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now().UTC()
	}
	return timeutil.Now()
}

func (s *Service) nowString() string { return timeutil.Format(s.now()) }

// DocumentSource は、発行した帳票の「固定した写し」と、その写しから作った PDF を返す口（sales が実装する）。
//
// この仕組みは写しを読むだけで、帳票そのものは変えない。
type DocumentSource interface {
	// FrozenDocument は、発行した帳票の PDF と、その写しの SHA-256・番号・件名・お客様を返す。
	// 発行していない・写しの無い帳票は、送れないものとして誤りを返す。
	FrozenDocument(ctx context.Context, docType string, docID int64) (*Attachment, error)
}

// Attachment は、送る帳票 1 つ分（発行の時点で固定した写しから作ったもの）。
type Attachment struct {
	// FileName は添付の名前（例: 請求書_INV-2026-0001.pdf）
	FileName string `json:"file_name"`
	// Bytes は PDF の中身（画面へは返さない）
	Bytes []byte `json:"-"`
	// SHA256 は添付そのものの SHA-256
	SHA256 string `json:"sha256"`
	// SnapshotSHA256 は、発行の時点で固定した写しの中身の SHA-256（送った帳票の版）
	SnapshotSHA256 string `json:"snapshot_sha256"`
	// DocType・DocID・DocNo・Title は帳票の種類・番号・表題
	DocType string `json:"doc_type"`
	DocID   int64  `json:"doc_id"`
	DocNo   string `json:"doc_no"`
	Title   string `json:"title"`
	// CustomerID・CustomerName は、その帳票のお客様
	CustomerID   int64  `json:"customer_id"`
	CustomerName string `json:"customer_name"`
	// IssuerName は、発行した時点の自社の名前（写しに入っているもの）
	IssuerName string `json:"issuer_name"`
	// IssuedOn は帳票の日付、Total は合計金額（本文のひな型に使う）
	IssuedOn string `json:"issued_on"`
	Total    int64  `json:"total"`
	// DueOn は支払期限（請求書。無ければ空）
	DueOn string `json:"due_on"`
}

// Size は添付の大きさ。
func (a *Attachment) Size() int64 { return int64(len(a.Bytes)) }

// ---------------------------------------------------------------------------
// 誤り
// ---------------------------------------------------------------------------

// ErrNotConfigured は、送り方を設定していないこと（既定。本物の送信はできない）。
var ErrNotConfigured = biz.State("outbound_not_configured",
	"社外へのメール送信は、まだ設定していません。",
	"管理者が「社外送信の設定」で、会社のメールサーバー（SMTP）を設定してください。設定するまで、外へは送りません。")

// ErrStopped は、送信そのものを止めていること。
var ErrStopped = biz.State("outbound_stopped",
	"社外へのメール送信を止めています。",
	"管理者が「社外送信の設定」で、送信の停止を解除してください。")

// errSuppressed は、送らない宛先の一覧に入っている宛先。
func errSuppressed(addr string) error {
	return biz.State("outbound_suppressed",
		fmt.Sprintf("%s は「送らない宛先」に入っているため、送りません。", addr),
		"宛先が正しいか、先方に確かめてください。送ってよいことが分かったら、「社外送信の設定」の「送らない宛先」から外してください。")
}

// errRateLimited は、レート制限に当たったこと。
func errRateLimited(what string, limit int) error {
	return biz.State("outbound_rate_limited",
		fmt.Sprintf("%sの上限（%d 通）に達したため、いまは送れません。", what, limit),
		"しばらく待ってから送ってください。上限は「社外送信の設定」で変えられます。")
}

// ErrNoDocuments は、帳票を読む口が無いこと（組み立ての誤り）。
var ErrNoDocuments = errors.New("発行した帳票を読む口が設定されていません")

// ---------------------------------------------------------------------------
// 宛先・文字の確かめ
// ---------------------------------------------------------------------------

// NormalizeAddress は、メールアドレスを小文字・前後の空白なしにそろえて返す。
// 形が正しくない・見出しに改行を差し込めるものは受け付けない。
func NormalizeAddress(v string) (string, error) {
	addr := strings.TrimSpace(v)
	if addr == "" {
		return "", biz.InvalidField("to", "宛先のメールアドレスを入れてください。")
	}
	if strings.ContainsAny(addr, "\r\n<>,;") || utf8.RuneCountInString(addr) > 254 {
		return "", biz.InvalidField("to", "宛先のメールアドレスの形が正しくありません（1 件だけ、記号なしで入れてください）。")
	}
	parsed, err := mail.ParseAddress(addr)
	if err != nil || parsed.Address != addr || !strings.Contains(addr, "@") {
		return "", biz.InvalidField("to", "宛先のメールアドレスの形が正しくありません。")
	}
	return strings.ToLower(addr), nil
}

// checkSubject は件名を確かめる（改行を含められない）。
func checkSubject(v string) (string, error) {
	s := strings.TrimSpace(v)
	switch {
	case s == "":
		return "", biz.InvalidField("subject", "件名を入れてください。")
	case strings.ContainsAny(s, "\r\n"):
		return "", biz.InvalidField("subject", "件名に改行は入れられません。")
	case utf8.RuneCountInString(s) > MaxSubjectRunes:
		return "", biz.InvalidField("subject", fmt.Sprintf("件名は %d 文字までです。", MaxSubjectRunes))
	}
	return s, nil
}

// checkBody は本文を確かめる。
func checkBody(v string) (string, error) {
	b := strings.ReplaceAll(v, "\r\n", "\n")
	switch {
	case strings.TrimSpace(b) == "":
		return "", biz.InvalidField("body", "本文を入れてください。")
	case !utf8.ValidString(b):
		return "", biz.InvalidField("body", "本文に読めない文字が含まれています。")
	case utf8.RuneCountInString(b) > MaxBodyRunes:
		return "", biz.InvalidField("body", fmt.Sprintf("本文は %d 文字までです。", MaxBodyRunes))
	}
	return b, nil
}

// clipRunes は文字数の上限で切る。
func clipRunes(s string, max int) string {
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	return string([]rune(s)[:max])
}

// nullIfZero は、0 のときに NULL を入れる。
func nullIfZero(v int64) any {
	if v == 0 {
		return nil
	}
	return v
}

// actorID は、操作した人の ID（0 なら NULL）。
func actorID(a biz.Actor) any { return nullIfZero(a.UserID) }

// scanCount は 1 つの数を読む。
func scanCount(ctx context.Context, q store.Queryer, query string, args ...any) (int, error) {
	var n int
	err := q.QueryRowContext(ctx, query, args...).Scan(&n)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, err
	}
	return n, nil
}
