package outbound

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/mail"
	"strings"

	"gyomu/app/internal/audit"
	"gyomu/app/internal/biz"
	"gyomu/app/internal/secretbox"
	"gyomu/app/internal/store"
)

// 送り方（outbound_setting.mode）。
const (
	// ModeNone は、何も設定していない（既定。外へは送らない）
	ModeNone = "none"
	// ModeSMTP は、会社のメールサーバー
	ModeSMTP = "smtp"
)

// 暗号化のしかた（outbound_setting.security）。暗号化しない送信は無い。
const (
	// SecuritySTARTTLS は、平文で始めて必ず STARTTLS で暗号化する（587 など）
	SecuritySTARTTLS = "starttls"
	// SecurityTLS は、最初から暗号化する（465 など）
	SecurityTLS = "tls"
)

// sealPurpose は、SMTP の合言葉を封をするときの用途（ほかの秘密と取り違えないため）。
const sealPurpose = "outbound-smtp/v1"

// レート制限の範囲（画面からはこの範囲の外にできない）。
const (
	minHourly       = 1
	maxUserHourly   = 200
	maxCompanyHour  = 500
	maxCustomerDay  = 50
	minCustomerDay  = 1
	defaultUserHour = 20
	defaultCompHour = 60
	defaultCustDay  = 10
)

// Settings は社外送信の設定。合言葉そのものは持たない（封をしたものだけ）。
type Settings struct {
	Mode     string `json:"mode"`
	Host     string `json:"host"`
	Port     int    `json:"port"`
	Security string `json:"security"`
	Username string `json:"username"`
	// HasPassword は合言葉を保存しているか（合言葉そのものは画面へ返さない）
	HasPassword    bool   `json:"has_password"`
	FromAddress    string `json:"from_address"`
	FromName       string `json:"from_name"`
	ReplyTo        string `json:"reply_to"`
	Stopped        bool   `json:"stopped"`
	StoppedReason  string `json:"stopped_reason"`
	PerUserHourly  int    `json:"per_user_hourly"`
	PerCompanyHour int    `json:"per_company_hourly"`
	PerCustomerDay int    `json:"per_customer_daily"`
	// Verified は、本物の送信サーバーにつないで確かめたか（設定しただけなら false）
	Verified      bool   `json:"verified"`
	LastCheckedAt string `json:"last_checked_at"`
	LastError     string `json:"last_error"`
	UpdatedAt     string `json:"updated_at"`
	Version       int    `json:"version"`

	// passwordSealed は封をした合言葉（画面へは返さない）
	passwordSealed string
}

// SenderDomain は差出人のドメイン（SPF・DKIM・DMARC を整える対象）。
func (s Settings) SenderDomain() string {
	at := strings.LastIndex(s.FromAddress, "@")
	if at < 0 {
		return ""
	}
	return strings.ToLower(s.FromAddress[at+1:])
}

// CanSend は、いま外へ送れる状態か（設定があり、止めていない）。
func (s Settings) CanSend() bool { return s.Mode != ModeNone && !s.Stopped }

// defaultSettings は、まだ何も設定していない状態。
func defaultSettings() Settings {
	return Settings{
		Mode: ModeNone, Port: 587, Security: SecuritySTARTTLS,
		PerUserHourly: defaultUserHour, PerCompanyHour: defaultCompHour, PerCustomerDay: defaultCustDay,
		Version: 1,
	}
}

// Settings は、いまの設定を読む（無ければ既定＝送れない状態）。
func (s *Service) Settings(ctx context.Context) (Settings, error) {
	return LoadSettings(ctx, s.db.Read())
}

// LoadSettings は、いまの設定を読む（行が無ければ既定を返す）。
func LoadSettings(ctx context.Context, q store.Queryer) (Settings, error) {
	st := defaultSettings()
	var (
		stopped, verified int
		checked           sql.NullString
	)
	err := q.QueryRowContext(ctx, `
        SELECT mode, host, port, security, username, password_sealed, from_address, from_name, reply_to,
               stopped, stopped_reason, per_user_hourly, per_company_hourly, per_customer_daily,
               verified, last_checked_at, last_error, updated_at, version
        FROM outbound_setting WHERE id = 1`).
		Scan(&st.Mode, &st.Host, &st.Port, &st.Security, &st.Username, &st.passwordSealed,
			&st.FromAddress, &st.FromName, &st.ReplyTo, &stopped, &st.StoppedReason,
			&st.PerUserHourly, &st.PerCompanyHour, &st.PerCustomerDay,
			&verified, &checked, &st.LastError, &st.UpdatedAt, &st.Version)
	if errors.Is(err, sql.ErrNoRows) {
		return defaultSettings(), nil
	}
	if err != nil {
		return st, err
	}
	st.Stopped, st.Verified = stopped == 1, verified == 1
	st.HasPassword, st.LastCheckedAt = st.passwordSealed != "", checked.String
	return st, nil
}

// SettingsInput は、設定の変更（画面から送られてくるもの）。
type SettingsInput struct {
	Mode     string `json:"mode"`
	Host     string `json:"host"`
	Port     int    `json:"port"`
	Security string `json:"security"`
	Username string `json:"username"`
	// Password は、入れたときだけ変える（空なら前のまま）。ClearPassword が true なら消す
	Password      string `json:"password"`
	ClearPassword bool   `json:"clear_password"`
	FromAddress   string `json:"from_address"`
	FromName      string `json:"from_name"`
	ReplyTo       string `json:"reply_to"`
	// Stopped は送信そのものの停止
	Stopped        bool   `json:"stopped"`
	StoppedReason  string `json:"stopped_reason"`
	PerUserHourly  int    `json:"per_user_hourly"`
	PerCompanyHour int    `json:"per_company_hourly"`
	PerCustomerDay int    `json:"per_customer_daily"`
}

// SaveSettings は設定を保存する（合言葉は封をして保存し、画面へは返さない）。
func (s *Service) SaveSettings(ctx context.Context, in SettingsInput, a biz.Actor) (Settings, error) {
	cur, err := s.Settings(ctx)
	if err != nil {
		return cur, err
	}
	next, err := applySettings(cur, in)
	if err != nil {
		return cur, err
	}
	now := s.nowString()
	err = s.db.Tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `
            INSERT OR IGNORE INTO outbound_setting (id, created_at, updated_at) VALUES (1, ?, ?)`, now, now); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
            UPDATE outbound_setting
               SET mode = ?, host = ?, port = ?, security = ?, username = ?, password_sealed = ?,
                   from_address = ?, from_name = ?, reply_to = ?, stopped = ?, stopped_reason = ?,
                   per_user_hourly = ?, per_company_hourly = ?, per_customer_daily = ?,
                   verified = ?, updated_at = ?, updated_by = ?, version = version + 1
             WHERE id = 1`,
			next.Mode, next.Host, next.Port, next.Security, next.Username, next.passwordSealed,
			next.FromAddress, next.FromName, next.ReplyTo, boolInt(next.Stopped), next.StoppedReason,
			next.PerUserHourly, next.PerCompanyHour, next.PerCustomerDay,
			boolInt(next.Verified), now, actorID(a)); err != nil {
			return err
		}
		// 記録に残すのは、送り方・サーバー・差出人・上限だけ（合言葉は残さない）
		return audit.Write(ctx, tx, a.Entry(audit.ActionOutboundSettings, "outbound_setting", 1,
			fmt.Sprintf("社外送信の設定を変えました（送り方 %s・停止 %t）", modeLabel(next.Mode), next.Stopped),
			map[string]any{
				"mode": next.Mode, "host": next.Host, "port": next.Port, "security": next.Security,
				"from_address": next.FromAddress, "stopped": next.Stopped,
				"per_user_hourly": next.PerUserHourly, "per_company_hourly": next.PerCompanyHour,
				"per_customer_daily": next.PerCustomerDay,
			}))
	})
	if err != nil {
		return cur, err
	}
	return s.Settings(ctx)
}

// applySettings は、入力を確かめていまの設定に重ねる。
func applySettings(cur Settings, in SettingsInput) (Settings, error) {
	next := cur
	fields := map[string]string{}

	switch in.Mode {
	case ModeNone, ModeSMTP:
		next.Mode = in.Mode
	default:
		fields["mode"] = "送り方を選んでください。"
	}
	next.Stopped, next.StoppedReason = in.Stopped, clipRunes(strings.TrimSpace(in.StoppedReason), maxNoteRunes)

	if in.Mode == ModeSMTP {
		next.Host = strings.TrimSpace(in.Host)
		if next.Host == "" || strings.ContainsAny(next.Host, " \r\n/@") {
			fields["host"] = "メールサーバーの名前（例: smtp.example.jp）を入れてください。"
		}
		next.Port = in.Port
		if next.Port <= 0 || next.Port > 65535 {
			fields["port"] = "つなぐ番号（ポート）は 1〜65535 で入れてください。"
		}
		switch in.Security {
		case SecuritySTARTTLS, SecurityTLS:
			next.Security = in.Security
		default:
			fields["security"] = "暗号化のしかたを選んでください（STARTTLS か TLS）。暗号化しない送信はできません。"
		}
		next.Username = strings.TrimSpace(in.Username)
		if strings.ContainsAny(next.Username, "\r\n") {
			fields["username"] = "利用者名に改行は入れられません。"
		}
		switch {
		case in.ClearPassword:
			next.passwordSealed = ""
		case in.Password != "":
			sealed, err := secretbox.SealFor(sealPurpose, []byte(in.Password))
			if err != nil {
				return cur, fmt.Errorf("メールサーバーの合言葉を安全に保存できません: %w", err)
			}
			next.passwordSealed = sealed
		}
	}

	if in.Mode != ModeNone {
		from := strings.TrimSpace(in.FromAddress)
		addr, err := mail.ParseAddress(from)
		if err != nil || addr.Address != from || strings.ContainsAny(from, "\r\n<>") {
			fields["from_address"] = "差出人のメールアドレス（例: info@example.jp）を入れてください。"
		} else {
			next.FromAddress = from
		}
		next.FromName = clipRunes(strings.TrimSpace(in.FromName), 100)
		if strings.ContainsAny(next.FromName, "\r\n") {
			fields["from_name"] = "差出人の名前に改行は入れられません。"
		}
		if rt := strings.TrimSpace(in.ReplyTo); rt != "" {
			a, err := mail.ParseAddress(rt)
			if err != nil || a.Address != rt {
				fields["reply_to"] = "返信先のメールアドレスの形が正しくありません。"
			} else {
				next.ReplyTo = rt
			}
		} else {
			next.ReplyTo = ""
		}
	}

	next.PerUserHourly = clampInt(in.PerUserHourly, minHourly, maxUserHourly, cur.PerUserHourly)
	next.PerCompanyHour = clampInt(in.PerCompanyHour, minHourly, maxCompanyHour, cur.PerCompanyHour)
	next.PerCustomerDay = clampInt(in.PerCustomerDay, minCustomerDay, maxCustomerDay, cur.PerCustomerDay)

	// 設定を変えたら「本物の送信サーバーで確かめた」印は消える（確かめ直してもらう）
	if next.Mode != cur.Mode || next.Host != cur.Host || next.Port != cur.Port ||
		next.Security != cur.Security || next.Username != cur.Username ||
		next.FromAddress != cur.FromAddress || next.passwordSealed != cur.passwordSealed {
		next.Verified = false
	}
	if len(fields) > 0 {
		return cur, biz.Invalid(fields)
	}
	return next, nil
}

// clampInt は、範囲の外なら前の値（前の値も範囲の外なら下限）にそろえる。
func clampInt(v, min, max, prev int) int {
	if v == 0 {
		v = prev
	}
	switch {
	case v < min:
		return min
	case v > max:
		return max
	}
	return v
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// modeLabel は送り方の表示名。
func modeLabel(mode string) string {
	switch mode {
	case ModeSMTP:
		return "会社のメールサーバー（SMTP）"
	default:
		return "設定なし（送らない）"
	}
}

// MarkChecked は、送信の確かめの結果を残す（本物のサーバーへ送れたときだけ verified にする）。
func (s *Service) MarkChecked(ctx context.Context, ok bool, errText string) error {
	now := s.nowString()
	_, err := s.db.Write().ExecContext(ctx, `
        UPDATE outbound_setting SET verified = ?, last_checked_at = ?, last_error = ? WHERE id = 1`,
		boolInt(ok), now, clipRunes(errText, maxNoteRunes))
	return err
}

// CheckSettings は、設定した送り方で、自社の差出人あてに 1 通だけ送ってみる（取引先へは送らない）。
//
// 送れたときだけ「本物の送信サーバーで確かめた」印を付ける。送れなかったときは、その理由を設定に残す。
func (s *Service) CheckSettings(ctx context.Context, brand string, a biz.Actor) (*HistoryItem, error) {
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
	to, err := NormalizeAddress(st.FromAddress)
	if err != nil {
		return nil, biz.InvalidField("from_address", "差出人のメールアドレスを設定してから、確かめてください。")
	}
	if brand == "" {
		brand = "業務管理システム"
	}
	subject := fmt.Sprintf("【%s】社外送信の確かめ", brand)
	body := "社外へのメール送信の設定を確かめるために、自社の差出人あてに送っています。\n" +
		"このメールが届いていれば、設定したメールサーバーから送れています。\n\n" +
		"届かない・迷惑メールに入るときは、送信元のドメインの設定（SPF・DKIM・DMARC）を確かめてください。\n"
	id, err := s.recordMessage(ctx, PurposeTest, to, subject, body, st, a)
	if err != nil {
		return nil, err
	}
	tr, sendErr := s.transportFor(ctx, st)
	if sendErr == nil {
		sendErr = tr.Send(ctx, Message{To: to, Subject: subject, Body: body,
			From: st.FromAddress, FromName: st.FromName, ReplyTo: st.ReplyTo})
	}
	name := ""
	if tr != nil {
		name = tr.Name()
	}
	errText := ""
	if sendErr != nil {
		errText = sendErr.Error()
	}
	if err := s.MarkChecked(ctx, sendErr == nil, errText); err != nil {
		return nil, err
	}
	if err := s.finish(ctx, id, name, sendErr, a, "社外送信の設定を確かめました（自社の差出人あて）",
		map[string]any{"to": to, "purpose": PurposeTest, "mode": st.Mode}); err != nil {
		return nil, err
	}
	if sendErr != nil {
		return nil, sendErr
	}
	return s.Message(ctx, id)
}

// transportFor は、設定から送り方を作る。
func (s *Service) transportFor(ctx context.Context, st Settings) (Transport, error) {
	if s.Transport != nil {
		return s.Transport(ctx, st)
	}
	switch st.Mode {
	case ModeSMTP:
		var password string
		if st.passwordSealed != "" {
			raw, err := secretbox.OpenFor(sealPurpose, st.passwordSealed)
			if err != nil {
				return nil, biz.State("outbound_secret_unreadable",
					"保存してあるメールサーバーの合言葉を読めません（別の PC で作られたか、壊れています）。",
					"「社外送信の設定」で、合言葉を入れ直してください。")
			}
			password = string(raw)
		}
		return &SMTP{
			Host: st.Host, Port: st.Port, Security: st.Security, User: st.Username, Password: password,
			From: st.FromAddress, FromName: st.FromName, ReplyTo: st.ReplyTo,
		}, nil
	default:
		return Disabled{}, nil
	}
}
