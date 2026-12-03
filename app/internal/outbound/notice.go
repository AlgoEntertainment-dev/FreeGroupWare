package outbound

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"gyomu/app/internal/audit"
	"gyomu/app/internal/biz"
	"gyomu/app/internal/store"
	"gyomu/app/internal/timeutil"
)

// 社外通知（§17）。
//
//   - 既定で無効。会社管理者が有効にし、宛先（社員に登録してある業務用のメールアドレス）を確かめ、
//     試験送信をして、いつでも止められる
//   - 送るのは「短い見出し」と「ログインの画面への案内」だけ。金額・氏名・件名・本文は載せない
//   - メールから直接承認・変更できる仕掛け（合言葉つきのリンク）は作らない
//   - 送る元は、アプリの中のお知らせ（notification）。届いた人の分だけを、その人の宛先へ送る
//     （見る権限・見える範囲の確かめは、アプリの中のお知らせを配る時点で済んでいる）

// NoticeCategory は、社外へ知らせてよいお知らせの種類。
type NoticeCategory struct {
	Code  string `json:"code"`
	Label string `json:"label"`
	// Description は、いつ届くか
	Description string `json:"description"`
	// Subject は、送るメールの件名に使う短い見出し（中身は入れない）
	Subject string `json:"subject"`
	// Available は、アプリの中のお知らせがあるか（無い種類は、有効にしても届かない）
	Available bool `json:"available"`
	// Note は、届かない種類の説明
	Note string `json:"note"`
}

// NoticeCategories は、社外通知の種類の一覧（利用者の依頼 §17 の候補）。
func NoticeCategories() []NoticeCategory {
	return []NoticeCategory{
		{Code: "approval_pending", Label: "承認待ち", Subject: "承認待ちの申請があります",
			Description: "自分が承認する申請が届いたとき", Available: true},
		{Code: "approval_returned", Label: "申請の差戻し", Subject: "申請が差し戻されました",
			Description: "自分の申請が差し戻されたとき", Available: true},
		{Code: "invoice_due", Label: "請求の期限", Subject: "請求の期限が近づいています",
			Description: "請求の入金予定日が近づいたとき（期限通知から）", Available: true},
		{Code: "payment_overdue", Label: "入金の遅れ", Subject: "入金の期限を過ぎた請求があります",
			Description: "請求の入金予定日を過ぎたとき（期限通知から）", Available: true},
		{Code: "process_due", Label: "工程の期限", Subject: "工程の期限が近づいています",
			Description: "工程の終了予定日が近づいた・過ぎたとき（期限通知から）", Available: true},
		{Code: "deadline_overdue", Label: "そのほかの期限超過", Subject: "期限を過ぎた予定があります",
			Description: "受注の納期・備品の点検・車両の期限などを過ぎたとき", Available: true},
		{Code: "attendance_overtime", Label: "36 協定の上限（接近・超過）", Subject: "時間外労働の上限に近づいています",
			Description: "36 協定の上限に近づいた・超えたとき", Available: true},
		{Code: "attendance_missing_punch", Label: "打刻漏れ", Subject: "勤怠の打刻漏れがあります",
			Description: "打刻の抜けが見つかったとき", Available: false,
			Note: "打刻漏れは、いまアプリの中のお知らせにしていません。アプリの中で知らせるようになったら、ここも届くようになります。"},
		{Code: "attendance_unclosed", Label: "勤怠の未確定", Subject: "勤怠が確定していない月があります",
			Description: "月の締めが終わっていないとき", Available: false,
			Note: "勤怠の未確定は、いまアプリの中のお知らせにしていません。アプリの中で知らせるようになったら、ここも届くようになります。"},
		{Code: "leave_mandatory", Label: "年 5 日の有給の不足", Subject: "年 5 日の有給休暇が不足しています",
			Description: "年 5 日の取得が足りないとき", Available: false,
			Note: "年 5 日の不足は、いまアプリの中のお知らせにしていません。アプリの中で知らせるようになったら、ここも届くようになります。"},
	}
}

// noticeCategory は、コードから種類を返す。
func noticeCategory(code string) (NoticeCategory, bool) {
	for _, c := range NoticeCategories() {
		if c.Code == code {
			return c, true
		}
	}
	return NoticeCategory{}, false
}

// 宛先の状態（outbound_notice_recipient.status）。
const (
	NoticePending   = "pending"
	NoticeConfirmed = "confirmed"
	NoticeStopped   = "stopped"
)

// NoticeSettings は、社外通知の設定（既定は無効）。
type NoticeSettings struct {
	Enabled bool `json:"enabled"`
	// PerUserDaily は 1 人あたりの 1 日の上限
	PerUserDaily int    `json:"per_user_daily"`
	LoginURL     string `json:"login_url"`
	EnabledAt    string `json:"enabled_at"`
	EnabledBy    string `json:"enabled_by"`
	StoppedAt    string `json:"stopped_at"`
	StoppedBy    string `json:"stopped_by"`
	UpdatedAt    string `json:"updated_at"`
	// Categories は、種類ごとの入り切り
	Categories map[string]bool `json:"categories"`
}

// defaultNoticeSettings は、まだ何も設定していない状態（無効）。
func defaultNoticeSettings() NoticeSettings {
	return NoticeSettings{PerUserDaily: 20, Categories: map[string]bool{}}
}

// NoticeSettings は、社外通知の設定を読む。
func (s *Service) NoticeSettings(ctx context.Context) (NoticeSettings, error) {
	st := defaultNoticeSettings()
	q := s.db.Read()
	var enabled int
	var enabledAt, stoppedAt sql.NullString
	err := q.QueryRowContext(ctx, `
        SELECT n.enabled, n.per_user_daily, n.login_url, n.enabled_at, COALESCE(e.display_name, ''),
               n.stopped_at, COALESCE(p.display_name, ''), n.updated_at
        FROM outbound_notice_setting n
        LEFT JOIN app_user e ON e.id = n.enabled_by
        LEFT JOIN app_user p ON p.id = n.stopped_by
        WHERE n.id = 1`).
		Scan(&enabled, &st.PerUserDaily, &st.LoginURL, &enabledAt, &st.EnabledBy, &stoppedAt, &st.StoppedBy, &st.UpdatedAt)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return st, err
	}
	st.Enabled = enabled == 1
	st.EnabledAt, st.StoppedAt = enabledAt.String, stoppedAt.String

	rows, err := q.QueryContext(ctx, `SELECT code, enabled FROM outbound_notice_category`)
	if err != nil {
		return st, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var code string
		var on int
		if err := rows.Scan(&code, &on); err != nil {
			return st, err
		}
		st.Categories[code] = on == 1
	}
	return st, rows.Err()
}

// NoticeInput は、社外通知の設定の変更。
type NoticeInput struct {
	Enabled      bool            `json:"enabled"`
	PerUserDaily int             `json:"per_user_daily"`
	LoginURL     string          `json:"login_url"`
	Categories   map[string]bool `json:"categories"`
}

// SaveNoticeSettings は、社外通知の設定を保存する（有効にできるのは会社管理者だけ。権限は HTTP の側で確かめる）。
func (s *Service) SaveNoticeSettings(ctx context.Context, in NoticeInput, a biz.Actor) (NoticeSettings, error) {
	cur, err := s.NoticeSettings(ctx)
	if err != nil {
		return cur, err
	}
	if u := strings.TrimSpace(in.LoginURL); u != "" {
		parsed, perr := url.Parse(u)
		if perr != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
			return cur, biz.InvalidField("login_url", "ログインの画面の場所は、https:// か http:// で始まる形で入れてください。")
		}
		if len(u) > 300 {
			return cur, biz.InvalidField("login_url", "ログインの画面の場所が長すぎます。")
		}
	}
	perDay := clampInt(in.PerUserDaily, 1, 200, cur.PerUserDaily)
	now := s.nowString()
	err = s.db.Tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx,
			`INSERT OR IGNORE INTO outbound_notice_setting (id, created_at, updated_at) VALUES (1, ?, ?)`, now, now); err != nil {
			return err
		}
		set := `enabled = ?, per_user_daily = ?, login_url = ?, updated_at = ?, updated_by = ?, version = version + 1`
		args := []any{boolInt(in.Enabled), perDay, strings.TrimSpace(in.LoginURL), now, actorID(a)}
		switch {
		case in.Enabled && !cur.Enabled:
			set += `, enabled_at = ?, enabled_by = ?, stopped_at = NULL, stopped_by = NULL`
			args = append(args, now, actorID(a))
		case !in.Enabled && cur.Enabled:
			set += `, stopped_at = ?, stopped_by = ?`
			args = append(args, now, actorID(a))
		}
		if _, err := tx.ExecContext(ctx, `UPDATE outbound_notice_setting SET `+set+` WHERE id = 1`, args...); err != nil {
			return err
		}
		for _, c := range NoticeCategories() {
			on, ok := in.Categories[c.Code]
			if !ok {
				on = cur.Categories[c.Code]
			}
			if _, err := tx.ExecContext(ctx, `
                INSERT INTO outbound_notice_category (code, enabled, updated_at, updated_by)
                VALUES (?, ?, ?, ?)
                ON CONFLICT(code) DO UPDATE SET enabled = excluded.enabled, updated_at = excluded.updated_at,
                                                updated_by = excluded.updated_by`,
				c.Code, boolInt(on), now, actorID(a)); err != nil {
				return err
			}
		}
		what := "止めました"
		if in.Enabled {
			what = "有効にしました"
		}
		return audit.Write(ctx, tx, a.Entry(audit.ActionOutboundNotice, "outbound_notice_setting", 1,
			"社外通知を"+what, map[string]any{"enabled": in.Enabled, "per_user_daily": perDay,
				"categories": in.Categories}))
	})
	if err != nil {
		return cur, err
	}
	return s.NoticeSettings(ctx)
}

// StopNotices は、社外通知をすぐに止める（1 つの止め方）。
func (s *Service) StopNotices(ctx context.Context, a biz.Actor) (NoticeSettings, error) {
	cur, err := s.NoticeSettings(ctx)
	if err != nil {
		return cur, err
	}
	return s.SaveNoticeSettings(ctx, NoticeInput{
		Enabled: false, PerUserDaily: cur.PerUserDaily, LoginURL: cur.LoginURL, Categories: cur.Categories}, a)
}

// ---------------------------------------------------------------------------
// 宛先
// ---------------------------------------------------------------------------

// NoticeRecipient は、社外通知の宛先 1 人。
type NoticeRecipient struct {
	ID      int64  `json:"id"`
	UserID  int64  `json:"user_id"`
	Name    string `json:"name"`
	Address string `json:"address"`
	// RegisteredAddress は、いま社員に登録してある業務用のメールアドレス
	RegisteredAddress string `json:"registered_address"`
	Status            string `json:"status"`
	StatusLabel       string `json:"status_label"`
	ConfirmedAt       string `json:"confirmed_at"`
	ConfirmedBy       string `json:"confirmed_by"`
	// Changed は、登録してある宛先が、確かめたときから変わったこと（変わっていたら送らない）
	Changed bool `json:"changed"`
	// Suppressed は「送らない宛先」に入っているか
	Suppressed bool `json:"suppressed"`
	// LastSentAt は、最後に社外通知を送った日時
	LastSentAt string `json:"last_sent_at"`
}

func noticeStatusLabel(status string, changed bool) string {
	switch {
	case status == NoticeConfirmed && changed:
		return "登録の宛先が変わりました（確かめ直してください）"
	case status == NoticeConfirmed:
		return "確かめ済み（届きます）"
	case status == NoticeStopped:
		return "止めています"
	default:
		return "確かめ待ち（まだ届きません）"
	}
}

// NoticeRecipients は、社外通知の宛先の一覧を返す。
func (s *Service) NoticeRecipients(ctx context.Context) ([]NoticeRecipient, error) {
	q := s.db.Read()
	rows, err := q.QueryContext(ctx, `
        SELECT r.id, r.user_id, COALESCE(u.display_name, ''), r.address, COALESCE(LOWER(e.email), ''),
               r.status, COALESCE(r.confirmed_at, ''), COALESCE(c.display_name, ''),
               COALESCE((SELECT MAX(l.created_at) FROM outbound_notice_log l
                          WHERE l.user_id = r.user_id AND l.status = 'sent'), '')
        FROM outbound_notice_recipient r
        LEFT JOIN app_user u ON u.id = r.user_id
        LEFT JOIN employee e ON e.id = u.employee_id AND e.deleted_at IS NULL
        LEFT JOIN app_user c ON c.id = r.confirmed_by
        ORDER BY r.id`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	list := []NoticeRecipient{}
	for rows.Next() {
		var x NoticeRecipient
		if err := rows.Scan(&x.ID, &x.UserID, &x.Name, &x.Address, &x.RegisteredAddress,
			&x.Status, &x.ConfirmedAt, &x.ConfirmedBy, &x.LastSentAt); err != nil {
			return nil, err
		}
		x.Changed = x.RegisteredAddress != "" && x.RegisteredAddress != x.Address
		x.StatusLabel = noticeStatusLabel(x.Status, x.Changed)
		list = append(list, x)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i := range list {
		on, _, err := IsSuppressed(ctx, q, list[i].Address)
		if err != nil {
			return nil, err
		}
		list[i].Suppressed = on
	}
	return list, nil
}

// NoticeCandidates は、宛先にできる人（業務用のメールアドレスが登録してある、使える利用者）を返す。
func (s *Service) NoticeCandidates(ctx context.Context) ([]NoticeRecipient, error) {
	rows, err := s.db.Read().QueryContext(ctx, `
        SELECT u.id, u.display_name, LOWER(e.email)
        FROM app_user u
        JOIN employee e ON e.id = u.employee_id AND e.deleted_at IS NULL AND e.status <> 'retired'
        WHERE u.deleted_at IS NULL AND u.is_active = 1 AND e.email <> ''
          AND u.id NOT IN (SELECT user_id FROM outbound_notice_recipient)
        ORDER BY u.display_name`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	list := []NoticeRecipient{}
	for rows.Next() {
		var x NoticeRecipient
		if err := rows.Scan(&x.UserID, &x.Name, &x.RegisteredAddress); err != nil {
			return nil, err
		}
		x.Address = x.RegisteredAddress
		list = append(list, x)
	}
	return list, rows.Err()
}

// AddNoticeRecipient は、宛先を足す（宛先は社員に登録してある業務用のメールアドレスだけ。確かめるまで届かない）。
func (s *Service) AddNoticeRecipient(ctx context.Context, userID int64, a biz.Actor) (*NoticeRecipient, error) {
	var name, email string
	err := s.db.Read().QueryRowContext(ctx, `
        SELECT u.display_name, COALESCE(LOWER(e.email), '')
        FROM app_user u
        LEFT JOIN employee e ON e.id = u.employee_id AND e.deleted_at IS NULL
        WHERE u.id = ? AND u.deleted_at IS NULL AND u.is_active = 1`, userID).Scan(&name, &email)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, store.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	addr, err := NormalizeAddress(email)
	if err != nil {
		return nil, biz.State("outbound_no_business_address",
			fmt.Sprintf("%s さんには、業務用のメールアドレスが登録されていません。", name),
			"社員の登録で、業務用のメールアドレスを入れてから、もう一度足してください。")
	}
	now := s.nowString()
	err = s.db.Tx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `
            INSERT INTO outbound_notice_recipient (user_id, address, status, created_at, created_by, updated_at)
            VALUES (?, ?, ?, ?, ?, ?)
            ON CONFLICT(user_id) DO UPDATE SET address = excluded.address, status = ?,
                confirmed_at = NULL, confirmed_by = NULL, stopped_at = NULL, stopped_by = NULL, updated_at = excluded.updated_at`,
			userID, addr, NoticePending, now, actorID(a), now, NoticePending)
		if err != nil {
			return err
		}
		id, _ := res.LastInsertId()
		return audit.Write(ctx, tx, a.Entry(audit.ActionOutboundNotice, "outbound_notice_recipient", id,
			fmt.Sprintf("社外通知の宛先に %s さんを足しました（確かめ待ち）", name),
			map[string]any{"user_id": userID, "address": addr}))
	})
	if err != nil {
		return nil, err
	}
	return s.noticeRecipient(ctx, userID)
}

// ConfirmNoticeRecipient は、宛先を「確かめた」にする（ここから届くようになる）。
func (s *Service) ConfirmNoticeRecipient(ctx context.Context, userID int64, confirmAddress string, a biz.Actor) (*NoticeRecipient, error) {
	cur, err := s.noticeRecipient(ctx, userID)
	if err != nil {
		return nil, err
	}
	addr, err := NormalizeAddress(confirmAddress)
	if err != nil {
		return nil, err
	}
	registered := cur.RegisteredAddress
	if registered == "" {
		registered = cur.Address
	}
	if addr != registered {
		return nil, biz.InvalidField("confirm_address",
			"確かめの宛先が、社員に登録してある業務用のメールアドレスと一致しません。")
	}
	now := s.nowString()
	err = s.db.Tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `
            UPDATE outbound_notice_recipient
               SET address = ?, status = ?, confirmed_at = ?, confirmed_by = ?, stopped_at = NULL, stopped_by = NULL, updated_at = ?
             WHERE user_id = ?`, addr, NoticeConfirmed, now, actorID(a), now, userID); err != nil {
			return err
		}
		return audit.Write(ctx, tx, a.Entry(audit.ActionOutboundNotice, "outbound_notice_recipient", cur.ID,
			fmt.Sprintf("社外通知の宛先（%s さん）を確かめました", cur.Name),
			map[string]any{"user_id": userID, "address": addr}))
	})
	if err != nil {
		return nil, err
	}
	return s.noticeRecipient(ctx, userID)
}

// StopNoticeRecipient は、その人への社外通知を止める（記録は残る）。
func (s *Service) StopNoticeRecipient(ctx context.Context, userID int64, a biz.Actor) (*NoticeRecipient, error) {
	cur, err := s.noticeRecipient(ctx, userID)
	if err != nil {
		return nil, err
	}
	now := s.nowString()
	err = s.db.Tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `
            UPDATE outbound_notice_recipient SET status = ?, stopped_at = ?, stopped_by = ?, updated_at = ?
             WHERE user_id = ?`, NoticeStopped, now, actorID(a), now, userID); err != nil {
			return err
		}
		return audit.Write(ctx, tx, a.Entry(audit.ActionOutboundNotice, "outbound_notice_recipient", cur.ID,
			fmt.Sprintf("社外通知の宛先（%s さん）を止めました", cur.Name), map[string]any{"user_id": userID}))
	})
	if err != nil {
		return nil, err
	}
	return s.noticeRecipient(ctx, userID)
}

// noticeRecipient は、1 人分の宛先を返す。
func (s *Service) noticeRecipient(ctx context.Context, userID int64) (*NoticeRecipient, error) {
	list, err := s.NoticeRecipients(ctx)
	if err != nil {
		return nil, err
	}
	for i := range list {
		if list[i].UserID == userID {
			return &list[i], nil
		}
	}
	return nil, store.ErrNotFound
}

// ---------------------------------------------------------------------------
// 送る（試験送信と、アプリの中のお知らせの中継）
// ---------------------------------------------------------------------------

// noticeSubject は、社外通知の件名（短い見出しだけ。中身は入れない）。
func noticeSubject(brand string, c NoticeCategory) string {
	if brand == "" {
		brand = "業務管理システム"
	}
	return fmt.Sprintf("【%s】%s", brand, c.Subject)
}

// noticeBody は、社外通知の本文（中身は入れず、ログインの画面へ案内するだけ）。
func noticeBody(c NoticeCategory, loginURL string) string {
	var b strings.Builder
	b.WriteString(c.Subject + "。\n\n")
	b.WriteString("くわしい内容は、システムにログインしてご確認ください。\n")
	if loginURL != "" {
		b.WriteString("ログインの画面: " + loginURL + "\n")
	}
	b.WriteString("\nこのメールには、金額・お名前などの中身は入れていません。\n")
	b.WriteString("このメールから直接、承認や変更はできません（ログインしてから操作してください）。\n")
	b.WriteString("このお知らせへの返信は受け付けていません。通知を止めるときは、システムの管理者にお伝えください。\n")
	return b.String()
}

// TestNotice は、宛先の確かめのための試験送信を 1 通だけ送る。
func (s *Service) TestNotice(ctx context.Context, userID int64, brand string, a biz.Actor) (*HistoryItem, error) {
	rec, err := s.noticeRecipient(ctx, userID)
	if err != nil {
		return nil, err
	}
	st, err := s.Settings(ctx)
	if err != nil {
		return nil, err
	}
	switch {
	case st.Mode == ModeNone:
		return nil, ErrNotConfigured
	case st.Stopped:
		return nil, ErrStopped
	}
	if on, _, err := IsSuppressed(ctx, s.db.Read(), rec.Address); err != nil {
		return nil, err
	} else if on {
		return nil, errSuppressed(rec.Address)
	}
	ns, err := s.NoticeSettings(ctx)
	if err != nil {
		return nil, err
	}
	if brand == "" {
		brand = "業務管理システム"
	}
	subject := fmt.Sprintf("【%s】通知の宛先の確かめ", brand)
	body := "この宛先で、システムからのお知らせを受け取れます。\n\n" +
		"くわしい内容は、システムにログインしてご確認ください。\n"
	if ns.LoginURL != "" {
		body += "ログインの画面: " + ns.LoginURL + "\n"
	}
	body += "\nこのメールは、宛先の確かめのために送っています。心当たりが無いときは、システムの管理者にお知らせください。\n"

	id, err := s.recordMessage(ctx, PurposeTest, rec.Address, subject, body, st, a)
	if err != nil {
		return nil, err
	}
	tr, sendErr := s.transportFor(ctx, st)
	if sendErr == nil {
		sendErr = tr.Send(ctx, Message{To: rec.Address, Subject: subject, Body: body,
			From: st.FromAddress, FromName: st.FromName, ReplyTo: st.ReplyTo})
	}
	name := ""
	if tr != nil {
		name = tr.Name()
	}
	if err := s.finish(ctx, id, name, sendErr, a,
		fmt.Sprintf("社外通知の宛先（%s さん）へ試験送信しました", rec.Name),
		map[string]any{"user_id": userID, "to": rec.Address, "purpose": PurposeTest}); err != nil {
		return nil, err
	}
	if sendErr != nil {
		return nil, sendErr
	}
	return s.Message(ctx, id)
}

// recordMessage は、送る前に 1 通の記録を残す（通知・試験送信。帳票は Send が残す）。
func (s *Service) recordMessage(ctx context.Context, purpose, to, subject, body string, st Settings, a biz.Actor) (int64, error) {
	now := s.nowString()
	var id int64
	err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `
            INSERT INTO outbound_message (purpose, to_address, subject, body, transport, from_address, status, created_at, created_by)
            VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			purpose, to, subject, body, st.Mode, st.FromAddress, StatusQueued, now, actorID(a))
		if err != nil {
			return err
		}
		id, err = res.LastInsertId()
		return err
	})
	return id, err
}

// RelayResult は、1 回の中継の結果。
type RelayResult struct {
	// Checked は見たお知らせの数、Sent は送った数、Failed は送れなかった数、Skipped は送らなかった数
	Checked int `json:"checked"`
	Sent    int `json:"sent"`
	Failed  int `json:"failed"`
	Skipped int `json:"skipped"`
	// Reason は、1 通も見なかったときの理由
	Reason string `json:"reason"`
}

// relayRow は、中継の元になるお知らせ 1 件（人ごと）。
type relayRow struct {
	notificationID int64
	userID         int64
	kind           string
	severity       string
	sourceType     string
	sourceID       sql.NullInt64
}

// RelayNotices は、アプリの中のお知らせを、有効にした種類・確かめ済みの宛先へ中継する。
//
// 同じお知らせ・同じ人には二度送らない。1 回に見る数には上限がある（残りは次の回で送る）。
func (s *Service) RelayNotices(ctx context.Context, brand string, limit int) (RelayResult, error) {
	var res RelayResult
	st, err := s.Settings(ctx)
	if err != nil {
		return res, err
	}
	ns, err := s.NoticeSettings(ctx)
	if err != nil {
		return res, err
	}
	switch {
	case !ns.Enabled:
		res.Reason = "社外通知は無効です（既定）。"
		return res, s.advanceCursor(ctx)
	case st.Mode == ModeNone:
		res.Reason = "社外へのメール送信を設定していません。"
		return res, nil
	case st.Stopped:
		res.Reason = "社外へのメール送信を止めています。"
		return res, nil
	}
	if limit <= 0 || limit > 500 {
		limit = 200
	}
	cursor, err := s.cursor(ctx)
	if err != nil {
		return res, err
	}
	// 宛先の確かめの済んでいない人の分も読む（読んだところまで印を進めるため。
	// あとから宛先を確かめても、前のお知らせがまとめて届かない）
	rows, err := s.db.Read().QueryContext(ctx, `
        SELECT n.id, nr.user_id, n.kind, n.severity, n.source_type, n.source_id
        FROM notification n
        JOIN notification_recipient nr ON nr.notification_id = n.id
        WHERE n.id > ?
        ORDER BY n.id, nr.user_id
        LIMIT ?`, cursor, limit)
	if err != nil {
		return res, err
	}
	var list []relayRow
	for rows.Next() {
		var x relayRow
		if err := rows.Scan(&x.notificationID, &x.userID, &x.kind, &x.severity, &x.sourceType, &x.sourceID); err != nil {
			_ = rows.Close()
			return res, err
		}
		list = append(list, x)
	}
	_ = rows.Close()
	if err := rows.Err(); err != nil {
		return res, err
	}

	// 1 回に読む数の上限に達したときは、いちばん新しいお知らせを次の回へ回す
	// （同じお知らせの残りの人が、印を進めたあとに読み飛ばされないように）
	if len(list) == limit {
		lastID := list[len(list)-1].notificationID
		cut := len(list)
		for cut > 0 && list[cut-1].notificationID == lastID {
			cut--
		}
		if cut > 0 {
			list = list[:cut]
		}
	}

	recipients, err := s.NoticeRecipients(ctx)
	if err != nil {
		return res, err
	}
	byUser := map[int64]NoticeRecipient{}
	for _, r := range recipients {
		byUser[r.UserID] = r
	}

	tr, terr := s.transportFor(ctx, st)
	if terr != nil {
		return res, terr
	}
	last := cursor
	for _, row := range list {
		res.Checked++
		if row.notificationID > last {
			last = row.notificationID
		}
		code, err := s.classify(ctx, row)
		if err != nil {
			return res, err
		}
		c, ok := noticeCategory(code)
		if !ok || !ns.Categories[code] {
			continue
		}
		rec, ok := byUser[row.userID]
		switch {
		case !ok || rec.Status != NoticeConfirmed:
			continue
		case rec.Changed:
			s.logNotice(ctx, row, code, rec.Address, "skipped", "登録の宛先が変わったため送りませんでした（確かめ直してください）", 0)
			res.Skipped++
			continue
		case rec.Suppressed:
			s.logNotice(ctx, row, code, rec.Address, "skipped", "「送らない宛先」に入っているため送りませんでした", 0)
			res.Skipped++
			continue
		}
		over, err := s.overDaily(ctx, row.userID, ns.PerUserDaily)
		if err != nil {
			return res, err
		}
		if over {
			s.logNotice(ctx, row, code, rec.Address, "skipped", "1 日の上限に達したため送りませんでした", 0)
			res.Skipped++
			continue
		}
		// 送る前に「これから送る」を記録に残す（同じお知らせ・同じ人には、何度中継しても 1 通だけ）
		claimed, err := s.claimNotice(ctx, row, code, rec.Address)
		if err != nil {
			return res, err
		}
		if !claimed {
			continue
		}
		subject, body := noticeSubject(brand, c), noticeBody(c, ns.LoginURL)
		sys := biz.Actor{LoginID: "system"}
		id, err := s.recordMessage(ctx, PurposeNotice, rec.Address, subject, body, st, sys)
		if err != nil {
			return res, err
		}
		sendErr := tr.Send(ctx, Message{To: rec.Address, Subject: subject, Body: body,
			From: st.FromAddress, FromName: st.FromName, ReplyTo: st.ReplyTo})
		status, note := "sent", ""
		if sendErr != nil {
			status, note = "failed", clipRunes(sendErr.Error(), maxNoteRunes)
			res.Failed++
		} else {
			res.Sent++
		}
		if err := s.finishQuiet(ctx, id, tr.Name(), sendErr); err != nil {
			return res, err
		}
		s.finishNotice(ctx, row, status, note, id)
	}
	if last > cursor {
		if err := s.saveCursor(ctx, last); err != nil {
			return res, err
		}
	}
	return res, nil
}

// classify は、お知らせ 1 件がどの社外通知の種類に当たるかを返す（当たらなければ空）。
func (s *Service) classify(ctx context.Context, row relayRow) (string, error) {
	switch row.kind {
	case "approval_requested":
		return "approval_pending", nil
	case "approval_returned":
		return "approval_returned", nil
	case "attendance_overtime":
		return "attendance_overtime", nil
	case "deadline":
		source := ""
		if row.sourceType == "deadline_item" && row.sourceID.Valid {
			if err := s.db.Read().QueryRowContext(ctx,
				`SELECT source FROM deadline_item WHERE id = ?`, row.sourceID.Int64).Scan(&source); err != nil &&
				!errors.Is(err, sql.ErrNoRows) {
				return "", err
			}
		}
		overdue := row.severity == "critical"
		switch {
		case source == "invoice_payment" && overdue:
			return "payment_overdue", nil
		case source == "invoice_payment":
			return "invoice_due", nil
		case source == "process_end":
			return "process_due", nil
		case overdue:
			return "deadline_overdue", nil
		}
	}
	return "", nil
}

// overDaily は、この 1 日の上限に達したか。
func (s *Service) overDaily(ctx context.Context, userID int64, limit int) (bool, error) {
	since := timeutil.Format(s.now().Add(-24 * time.Hour))
	n, err := scanCount(ctx, s.db.Read(),
		`SELECT COUNT(*) FROM outbound_notice_log WHERE user_id = ? AND status = 'sent' AND created_at >= ?`,
		userID, since)
	if err != nil {
		return false, err
	}
	return n >= limit, nil
}

// claimNotice は、そのお知らせ・その人の分を「これから送る」として先に記録に残す。
//
// すでに記録があれば false を返す（同じお知らせ・同じ人には、何度中継しても 1 通だけ送る。
// 中継の途中で止まっても、送った分をもう一度送らない）。
func (s *Service) claimNotice(ctx context.Context, row relayRow, code, address string) (bool, error) {
	res, err := s.db.Write().ExecContext(ctx, `
        INSERT OR IGNORE INTO outbound_notice_log
            (notification_id, user_id, category, address, status, note, created_at)
        VALUES (?, ?, ?, ?, 'skipped', '送信中', ?)`,
		row.notificationID, row.userID, code, address, s.nowString())
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// finishNotice は、送った結果を中継の記録に書く。
func (s *Service) finishNotice(ctx context.Context, row relayRow, status, note string, messageID int64) {
	_, _ = s.db.Write().ExecContext(ctx, `
        UPDATE outbound_notice_log SET status = ?, note = ?, message_id = ?
        WHERE notification_id = ? AND user_id = ?`,
		status, clipRunes(note, maxNoteRunes), nullIfZero(messageID), row.notificationID, row.userID)
}

// logNotice は、中継の記録を残す（同じお知らせ・同じ人は 1 行だけ）。
func (s *Service) logNotice(ctx context.Context, row relayRow, code, address, status, note string, messageID int64) {
	_, _ = s.db.Write().ExecContext(ctx, `
        INSERT OR IGNORE INTO outbound_notice_log
            (notification_id, user_id, category, address, status, note, message_id, created_at)
        VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		row.notificationID, row.userID, code, address, status, clipRunes(note, maxNoteRunes),
		nullIfZero(messageID), s.nowString())
}

// finishQuiet は、送った結果を記録に残す（操作履歴には残さない。中継は人の操作ではないため）。
func (s *Service) finishQuiet(ctx context.Context, id int64, transport string, sendErr error) error {
	status, errText := StatusSent, ""
	var sentAt any
	if sendErr != nil {
		status, errText = StatusFailed, clipRunes(sendErr.Error(), maxNoteRunes)
	} else {
		sentAt = s.nowString()
	}
	_, err := s.db.Write().ExecContext(ctx, `
        UPDATE outbound_message SET status = ?, error_text = ?, sent_at = ?, transport = ? WHERE id = ?`,
		status, errText, sentAt, transport, id)
	return err
}

// cursor は、どこまで中継したかを返す。
func (s *Service) cursor(ctx context.Context) (int64, error) {
	var id int64
	err := s.db.Read().QueryRowContext(ctx,
		`SELECT last_notification_id FROM outbound_notice_cursor WHERE id = 1`).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return id, err
}

// saveCursor は、どこまで中継したかを残す。
func (s *Service) saveCursor(ctx context.Context, id int64) error {
	now := s.nowString()
	_, err := s.db.Write().ExecContext(ctx, `
        INSERT INTO outbound_notice_cursor (id, last_notification_id, updated_at) VALUES (1, ?, ?)
        ON CONFLICT(id) DO UPDATE SET last_notification_id = excluded.last_notification_id, updated_at = excluded.updated_at`,
		id, now)
	return err
}

// advanceCursor は、社外通知が無効のあいだ、いまのお知らせまで見たことにする
// （あとで有効にしたときに、前のお知らせがまとめて届かないように）。
func (s *Service) advanceCursor(ctx context.Context) error {
	var id int64
	if err := s.db.Read().QueryRowContext(ctx,
		`SELECT COALESCE(MAX(id), 0) FROM notification`).Scan(&id); err != nil {
		return err
	}
	return s.saveCursor(ctx, id)
}

// NoticeLog は、社外通知の中継の記録 1 件。
type NoticeLog struct {
	ID        int64  `json:"id"`
	Category  string `json:"category"`
	Label     string `json:"label"`
	UserName  string `json:"user_name"`
	Address   string `json:"address"`
	Status    string `json:"status"`
	Note      string `json:"note"`
	CreatedAt string `json:"created_at"`
}

// NoticeLogs は、社外通知の中継の記録を新しい順に返す。
func (s *Service) NoticeLogs(ctx context.Context, limit int) ([]NoticeLog, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := s.db.Read().QueryContext(ctx, `
        SELECT l.id, l.category, COALESCE(u.display_name, ''), l.address, l.status, l.note, l.created_at
        FROM outbound_notice_log l
        LEFT JOIN app_user u ON u.id = l.user_id
        ORDER BY l.id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	list := []NoticeLog{}
	for rows.Next() {
		var x NoticeLog
		if err := rows.Scan(&x.ID, &x.Category, &x.UserName, &x.Address, &x.Status, &x.Note, &x.CreatedAt); err != nil {
			return nil, err
		}
		if c, ok := noticeCategory(x.Category); ok {
			x.Label = c.Label
		}
		list = append(list, x)
	}
	return list, rows.Err()
}
