// Package mail は社内メール（登録した利用者どうしの連絡。外部のメール・SMTP は使わない）を担う。
//
//   - メールは下書き（draft）から送信済み（sent）へ 1 回だけ変わる（「下書きで、この版のとき」だけ送る。二重に送らない）。
//     送信のあとは件名・本文・宛先・添付を変えない（変える道を作らず、DB の trigger でも拒む）。訂正は新しいメールとして送る
//   - 利用者ごとの箱の行（mail_box）で、受信・送信済み・ごみ箱・自分の箱から完全に消した・未読・初回既読日時を持つ。
//     ごみ箱へ・戻す・完全に消すは、自分の箱の行だけを変える（ほかの人の箱は変えない）
//   - 見られるのは、自分の箱の行（消していない）があるメールと、自分の下書きだけ。ほかは「無い」と同じに扱う（ID を推し量っても取れない）
//   - 本文と添付の実体を消すのは、全員の箱の行が「完全に消した」で最低の保持の日数を過ぎたとき（毎日の片付け）か、
//     会社全体からの完全削除（専用の権限・再認証・理由。権限と再認証は HTTP の側で確かめる）のときだけ
//   - 操作履歴には、メールの ID・宛先の数・添付の数と大きさだけを残す（件名・本文・添付の中身と名前は写さない）
package mail

import (
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"gyomu/app/internal/audit"
	"gyomu/app/internal/biz"
	"gyomu/app/internal/store"
	"gyomu/app/internal/timeutil"
)

// メールの状態・種類・箱の役割。
const (
	StatusDraft = "draft"
	StatusSent  = "sent"

	KindNew      = "new"
	KindReply    = "reply"
	KindReplyAll = "reply_all"
	KindForward  = "forward"

	RoleSender    = "sender"
	RoleRecipient = "recipient"
)

// 一覧のフォルダ。
const (
	FolderInbox = "inbox"
	FolderSent  = "sent"
	FolderTrash = "trash"
)

// お知らせ（notify）の種類と元。お知らせには差出人の名前と「新しい社内メール」だけを入れる（件名・本文は入れない）。
const (
	NotificationKind  = "mail"
	NotificationTitle = "新しい社内メール"
	SourceModule      = "mail"
	SourceType        = "mail_message"
)

// 文字数の上限。
const (
	MaxSubjectRunes = 200
	MaxBodyRunes    = 50000
	// maxReasonRunes は、監査・会社全体からの完全削除の理由の上限
	maxReasonRunes = 500
	// maxBulk は、まとめての操作で 1 回に選べる数
	maxBulk = 500
	// allSendMinimum は、全員宛て送信の権限の無い人が「送れる人全員（自分を除く）」を宛先にできない人数の下限（ADR §3 (b)）
	allSendMinimum = 3
	// maxRecipientIDs は、1 回の入力で送れる宛先の ID の数（送るときの上限〈会社の設定 mail.max_recipients〉とは別に、
	// 送られてくる入力の大きさを抑えるためのもの）
	maxRecipientIDs = 1000
)

// Person は、画面に出す利用者（名前・ログイン ID・部署）。
type Person struct {
	ID         int64  `json:"id"`
	Name       string `json:"name"`
	LoginID    string `json:"login_id"`
	Department string `json:"department"`
}

// deletedName は、見つからない（消えた）利用者の名前の代わり。
const deletedName = "（削除された利用者）"

// Actor は、操作した人（操作履歴に残す）。
type Actor struct {
	UserID    int64
	LoginID   string
	Name      string
	IP        string
	UserAgent string
	RequestID string
}

// entry は、操作履歴の 1 件を組み立てる（detail には ID・数・大きさだけを入れる）。
func (a Actor) entry(action string, targetID *int64, summary string, detail map[string]any) audit.Entry {
	e := audit.Entry{
		ActorLoginID: a.LoginID, Action: action, TargetType: "mail_message", TargetID: targetID,
		Summary: summary, IP: a.IP, UserAgent: a.UserAgent, RequestID: a.RequestID,
	}
	if detail != nil {
		e.Detail = detail
	}
	if a.UserID > 0 {
		id := a.UserID
		e.ActorUserID = &id
	}
	return e
}

// ---------------------------------------------------------------------------
// 誤り（HTTP の側で、状態の番号と案内に直す）
// ---------------------------------------------------------------------------

// ErrNotSender は、既読の状況を、そのメールを送った人ではない人が見ようとしたこと（管理者でも見せない）。
var ErrNotSender = errors.New("既読の状況を見られるのは、そのメールを送った人だけです")

// RecipientsError は、送れない宛先（無効・削除・社内メールの権限の無い人）があること。名前を返し、外してもらう。
type RecipientsError struct {
	Invalid []Person
}

func (e *RecipientsError) Error() string {
	return "送れない宛先があります: " + strings.Join(e.Names(), "、")
}

// Names は、送れない宛先の名前。
func (e *RecipientsError) Names() []string {
	out := make([]string, 0, len(e.Invalid))
	for _, p := range e.Invalid {
		out = append(out, p.Name)
	}
	return out
}

// CountChangedError は、全員宛ての人数が、確かめたときと送る時点で違うこと（新しい人数を返し、確かめ直してもらう）。
type CountChangedError struct {
	Count int
}

func (e *CountChangedError) Error() string {
	return fmt.Sprintf("全員宛ての人数が、確かめたときと変わりました（いま %d 人）", e.Count)
}

// LimitError は、宛先の上限・全員宛ての決まり・権限で送れないこと（HTTP では 403）。
type LimitError struct {
	Message string
	Remedy  string
	// Count・Limit は、宛先の上限を超えたときの「いまの実人数」と「上限」（画面が「○／100 人」を直せるように返す。
	// 上限とは関係のない断り〈全員宛ての権限が無い など〉では 0）
	Count int
	Limit int
}

func (e *LimitError) Error() string { return e.Message }

// errAlreadySent は、送ったメールを変えようとしたこと。
func errAlreadySent() error {
	return biz.State("mail_already_sent", "このメールはすでに送りました（送ったメールは変えられません）。",
		"訂正は、新しいメールとして送ってください。")
}

// ---------------------------------------------------------------------------
// サービス
// ---------------------------------------------------------------------------

// Service は社内メールの業務の決まりをまとめる。
type Service struct {
	db    *store.DB
	files *Files
	// Now はいまの時刻（試験で差し替える。nil なら timeutil.Now）
	Now func() time.Time
}

// NewService を作る。files は添付の置き場（受け取りの共通の口を持つ）。
func NewService(db *store.DB, files *Files) *Service {
	return &Service{db: db, files: files}
}

// Files は添付の置き場を返す。
func (s *Service) Files() *Files { return s.files }

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now().UTC()
	}
	return timeutil.Now()
}

func (s *Service) nowString() string { return timeutil.Format(s.now()) }

// ---------------------------------------------------------------------------
// 補助
// ---------------------------------------------------------------------------

// placeholders は、IN の中の ? を n 個並べる。
func placeholders(n int) string {
	return strings.TrimSuffix(strings.Repeat("?,", n), ",")
}

func idArgs(ids []int64) []any {
	out := make([]any, len(ids))
	for i, id := range ids {
		out[i] = id
	}
	return out
}

// uniqueIDs は、重複と exclude（自分）と 0 以下を除き、元の順を保って返す。
func uniqueIDs(ids []int64, exclude int64) []int64 {
	seen := map[int64]bool{}
	out := make([]int64, 0, len(ids))
	for _, id := range ids {
		if id <= 0 || id == exclude || seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	return out
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// truncateRunes は、文字数の上限で切る。
func truncateRunes(s string, max int) string {
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	r := []rune(s)
	return string(r[:max])
}

// checkReason は、監査・会社全体からの完全削除の理由を確かめる（空・長すぎるものは受け付けない）。
func checkReason(reason string) (string, error) {
	r := strings.TrimSpace(reason)
	switch {
	case r == "":
		return "", biz.InvalidField("reason", "理由を入れてください（操作履歴に残ります）。")
	case utf8.RuneCountInString(r) > maxReasonRunes:
		return "", biz.InvalidField("reason", fmt.Sprintf("理由は %d 文字までです。", maxReasonRunes))
	}
	return r, nil
}

// shortReason は、操作履歴の要約に入れる理由（長ければ切る）。
func shortReason(r string) string {
	const max = 60
	if utf8.RuneCountInString(r) <= max {
		return r
	}
	return string([]rune(r)[:max]) + "…"
}
