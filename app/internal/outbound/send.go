package outbound

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"gyomu/app/internal/audit"
	"gyomu/app/internal/biz"
	"gyomu/app/internal/timeutil"
)

// Recipient は、宛先の候補 1 件（お客様に登録してある宛先）。
type Recipient struct {
	// Kind は customer（お客様の宛先）/ contact（ご担当者の宛先）
	Kind    string `json:"kind"`
	Name    string `json:"name"`
	Address string `json:"address"`
	// Suppressed は「送らない宛先」に入っているか
	Suppressed bool `json:"suppressed"`
}

// PreviewInput は、送信前プレビューの入力。
type PreviewInput struct {
	DocType string `json:"doc_type"`
	DocID   int64  `json:"doc_id"`
	// To は宛先（空なら、お客様に登録してある宛先の先頭）
	To string `json:"to"`
	// Subject・Body は、直したものがあればそれ（空ならひな型）
	Subject string `json:"subject"`
	Body    string `json:"body"`
}

// Preview は、送る前に画面へ出す中身。
type Preview struct {
	Document *Attachment `json:"document"`
	// Candidates は、お客様に登録してある宛先
	Candidates []Recipient `json:"candidates"`
	To         string      `json:"to"`
	// CustomerAddress は、いまお客様に登録してある宛先（宛先を変えたかの判断に使う）
	CustomerAddress string `json:"customer_address"`
	Subject         string `json:"subject"`
	Body            string `json:"body"`
	AttachmentName  string `json:"attachment_name"`
	AttachmentBytes int64  `json:"attachment_bytes"`
	// ConfirmToken は、このプレビューと同じ「帳票の版・宛先」でしか送らせないための合言葉
	ConfirmToken string `json:"confirm_token"`
	// AddressChanged は、登録してある宛先と違う宛先かどうか
	AddressChanged bool `json:"address_changed"`
	Suppressed     bool `json:"suppressed"`
	// Warnings は、送る前に読んでほしいこと
	Warnings []string `json:"warnings"`
	// Sent は、この帳票をこれまでに送った記録
	Sent []HistoryItem `json:"sent"`
	// CanSend は、いま送れるか。Blocked は送れない理由
	CanSend bool   `json:"can_send"`
	Blocked string `json:"blocked"`
	// RemainingUser・RemainingCompany は、この 1 時間にあと何通送れるか
	RemainingUser    int `json:"remaining_user"`
	RemainingCompany int `json:"remaining_company"`
}

// confirmToken は、帳票の種類・ID・固定した写しの版・宛先から作る合言葉。
//
// プレビューのあとに帳票が差し替わった・画面で宛先を書き換えた場合は合言葉が変わり、送信が通らない。
func confirmToken(docType string, docID int64, snapshotSHA, to string) string {
	sum := sha256.Sum256([]byte(docType + "|" + fmt.Sprint(docID) + "|" + snapshotSHA + "|" + strings.ToLower(to)))
	return hex.EncodeToString(sum[:])
}

// Preview は、送信前のプレビューを作る（送信はしない）。
func (s *Service) Preview(ctx context.Context, in PreviewInput, a biz.Actor) (*Preview, error) {
	if s.Docs == nil {
		return nil, ErrNoDocuments
	}
	att, err := s.Docs.FrozenDocument(ctx, in.DocType, in.DocID)
	if err != nil {
		return nil, err
	}
	st, err := s.Settings(ctx)
	if err != nil {
		return nil, err
	}
	q := s.db.Read()
	cands, customerAddr, err := s.recipientsOf(ctx, att.CustomerID)
	if err != nil {
		return nil, err
	}

	to := strings.TrimSpace(in.To)
	if to == "" {
		to = customerAddr
	}
	p := &Preview{
		Document: att, Candidates: cands, CustomerAddress: customerAddr,
		AttachmentName: att.FileName, AttachmentBytes: att.Size(), Warnings: []string{},
	}
	if to != "" {
		addr, err := NormalizeAddress(to)
		if err != nil {
			return nil, err
		}
		p.To = addr
		p.ConfirmToken = confirmToken(att.DocType, att.DocID, att.SnapshotSHA256, addr)
		if on, reason, err := IsSuppressed(ctx, q, addr); err != nil {
			return nil, err
		} else if on {
			p.Suppressed = true
			p.Warnings = append(p.Warnings, fmt.Sprintf("この宛先は「送らない宛先」に入っています（%s）。", suppressLabel(reason)))
		}
		if customerAddr != "" && addr != strings.ToLower(customerAddr) {
			p.AddressChanged = true
			p.Warnings = append(p.Warnings,
				fmt.Sprintf("お客様に登録してある宛先（%s）と違う宛先です。宛先を変えたことは履歴に残ります。", customerAddr))
		}
		if customerAddr == "" {
			p.Warnings = append(p.Warnings, "このお客様には、メールアドレスが登録されていません。宛先をよく確かめてください。")
		}
	} else {
		p.Warnings = append(p.Warnings, "このお客様には、メールアドレスが登録されていません。宛先を入れてください。")
	}

	p.Subject = strings.TrimSpace(in.Subject)
	if p.Subject == "" {
		p.Subject = DefaultSubject(att)
	}
	p.Body = in.Body
	if strings.TrimSpace(p.Body) == "" {
		p.Body = DefaultBody(att, st)
	}
	if _, err := checkSubject(p.Subject); err != nil {
		return nil, err
	}
	if _, err := checkBody(p.Body); err != nil {
		return nil, err
	}

	sent, err := s.History(ctx, HistoryFilter{DocType: att.DocType, DocID: att.DocID, Limit: 20})
	if err != nil {
		return nil, err
	}
	p.Sent = sent
	for _, h := range sent {
		if h.Status == StatusSent {
			p.Warnings = append(p.Warnings,
				fmt.Sprintf("この帳票は %s に %s へ送っています（再送になります）。", h.SentAt, h.To))
			break
		}
	}

	p.RemainingUser, p.RemainingCompany, err = s.remaining(ctx, st, a.UserID)
	if err != nil {
		return nil, err
	}
	switch {
	case st.Mode == ModeNone:
		p.Blocked = "社外へのメール送信は、まだ設定していません。管理者が「社外送信の設定」で設定するまで送れません。"
	case st.Stopped:
		p.Blocked = "社外へのメール送信を止めています。"
	case p.Suppressed:
		p.Blocked = "この宛先は「送らない宛先」に入っています。"
	case p.To == "":
		p.Blocked = "宛先がありません。"
	case p.RemainingUser <= 0:
		p.Blocked = "この 1 時間に送れる数（あなたの分）の上限に達しました。"
	case p.RemainingCompany <= 0:
		p.Blocked = "この 1 時間に送れる数（会社全体）の上限に達しました。"
	default:
		p.CanSend = true
	}
	return p, nil
}

// recipientsOf は、お客様に登録してある宛先の候補と、代表の宛先を返す。
func (s *Service) recipientsOf(ctx context.Context, customerID int64) ([]Recipient, string, error) {
	out := []Recipient{}
	if customerID == 0 {
		return out, "", nil
	}
	q := s.db.Read()
	var name, email string
	err := q.QueryRowContext(ctx,
		`SELECT name, email FROM customer WHERE id = ? AND deleted_at IS NULL`, customerID).Scan(&name, &email)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, "", err
	}
	primary := ""
	if addr, err := NormalizeAddress(email); err == nil {
		primary = addr
		out = append(out, Recipient{Kind: "customer", Name: name, Address: addr})
	}
	rows, err := q.QueryContext(ctx, `
        SELECT name, email FROM customer_contact
        WHERE customer_id = ? AND deleted_at IS NULL AND email <> ''
        ORDER BY is_primary DESC, id`, customerID)
	if err != nil {
		return nil, "", err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var cname, cmail string
		if err := rows.Scan(&cname, &cmail); err != nil {
			return nil, "", err
		}
		addr, err := NormalizeAddress(cmail)
		if err != nil {
			continue
		}
		out = append(out, Recipient{Kind: "contact", Name: cname, Address: addr})
		if primary == "" {
			primary = addr
		}
	}
	if err := rows.Err(); err != nil {
		return nil, "", err
	}
	// 「送らない宛先」に入っているものに印を付ける（行を閉じてから調べる）
	for i := range out {
		on, _, err := IsSuppressed(ctx, q, out[i].Address)
		if err != nil {
			return nil, "", err
		}
		out[i].Suppressed = on
	}
	return out, primary, nil
}

// remaining は、この 1 時間にあと何通送れるか（人ごと・会社ごと）。
func (s *Service) remaining(ctx context.Context, st Settings, userID int64) (int, int, error) {
	since := timeutil.Format(s.now().Add(-time.Hour))
	q := s.db.Read()
	mine, err := scanCount(ctx, q,
		`SELECT COUNT(*) FROM outbound_message WHERE created_by = ? AND created_at >= ? AND purpose <> ?`,
		userID, since, PurposeNotice)
	if err != nil {
		return 0, 0, err
	}
	all, err := scanCount(ctx, q,
		`SELECT COUNT(*) FROM outbound_message WHERE created_at >= ? AND purpose <> ?`, since, PurposeNotice)
	if err != nil {
		return 0, 0, err
	}
	return max0(st.PerUserHourly - mine), max0(st.PerCompanyHour - all), nil
}

func max0(v int) int {
	if v < 0 {
		return 0
	}
	return v
}

// SendInput は、帳票を送る入力。
type SendInput struct {
	DocType string `json:"doc_type"`
	DocID   int64  `json:"doc_id"`
	To      string `json:"to"`
	// ConfirmToken は、プレビューが返した合言葉（帳票の版・宛先が変わっていないことの確かめ）
	ConfirmToken string `json:"confirm_token"`
	// ConfirmAddress は、画面で入力し直した宛先（To と同じでなければ送らない＝誤送信の防止）
	ConfirmAddress string `json:"confirm_address"`
	Subject        string `json:"subject"`
	Body           string `json:"body"`
	// AddressReason は、登録してある宛先と違う宛先へ送るときの理由（履歴に残す）
	AddressReason string `json:"address_reason"`
	// ResendOf は、再送のときの元の 1 通
	ResendOf int64 `json:"resend_of"`
}

// Send は、確定した帳票を 1 件の宛先へ送る。
//
// 送る PDF は、発行の時点で固定した写しから作ったもので、その写しの SHA-256 を記録に残す。
// 送った結果（成功・失敗）は、どちらも記録に残る。
func (s *Service) Send(ctx context.Context, in SendInput, a biz.Actor) (*HistoryItem, error) {
	if s.Docs == nil {
		return nil, ErrNoDocuments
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
	to, err := NormalizeAddress(in.To)
	if err != nil {
		return nil, err
	}
	confirm, err := NormalizeAddress(in.ConfirmAddress)
	if err != nil {
		return nil, biz.InvalidField("confirm_address", "確かめのため、宛先をもう一度入れてください。")
	}
	if confirm != to {
		return nil, biz.InvalidField("confirm_address", "確かめの宛先が、送り先と一致しません。")
	}
	att, err := s.Docs.FrozenDocument(ctx, in.DocType, in.DocID)
	if err != nil {
		return nil, err
	}
	if in.ConfirmToken != confirmToken(att.DocType, att.DocID, att.SnapshotSHA256, to) {
		return nil, biz.State("outbound_preview_required",
			"送信前の確かめ（プレビュー）の内容と、送ろうとしている帳票・宛先が違います。",
			"もう一度プレビューを開いて、宛先と帳票を確かめてから送ってください。")
	}
	if on, reason, err := IsSuppressed(ctx, s.db.Read(), to); err != nil {
		return nil, err
	} else if on {
		_ = reason
		return nil, errSuppressed(to)
	}
	subject, err := checkSubject(in.Subject)
	if err != nil {
		return nil, err
	}
	body, err := checkBody(in.Body)
	if err != nil {
		return nil, err
	}
	if att.Size() > MaxAttachmentBytes {
		return nil, biz.State("outbound_attachment_too_large",
			"帳票の PDF が大きすぎるため、メールでは送れません。",
			"画面から PDF を取り出して、別の方法でお渡しください。")
	}

	// レート制限（人ごと・会社ごとの 1 時間、お客様ごとの 1 日）
	mine, all, err := s.remaining(ctx, st, a.UserID)
	if err != nil {
		return nil, err
	}
	switch {
	case mine <= 0:
		return nil, errRateLimited("この 1 時間にあなたが送れる数", st.PerUserHourly)
	case all <= 0:
		return nil, errRateLimited("この 1 時間に会社全体で送れる数", st.PerCompanyHour)
	}
	if att.CustomerID > 0 {
		day := timeutil.Format(s.now().Add(-24 * time.Hour))
		n, err := scanCount(ctx, s.db.Read(),
			`SELECT COUNT(*) FROM outbound_message WHERE customer_id = ? AND created_at >= ? AND purpose = ?`,
			att.CustomerID, day, PurposeDocument)
		if err != nil {
			return nil, err
		}
		if n >= st.PerCustomerDay {
			return nil, errRateLimited("この 1 日に同じお客様へ送れる数", st.PerCustomerDay)
		}
	}

	_, customerAddr, err := s.recipientsOf(ctx, att.CustomerID)
	if err != nil {
		return nil, err
	}

	// 送る前に記録を残す（送信の途中で止まっても、送ろうとしたことが残る）
	now := s.nowString()
	var id int64
	err = s.db.Tx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `
            INSERT INTO outbound_message
                (purpose, doc_type, doc_id, doc_no, snapshot_sha256, attachment_name, attachment_bytes, attachment_sha256,
                 customer_id, to_address, customer_address, subject, body, transport, from_address, status,
                 resend_of, created_at, created_by)
            VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			PurposeDocument, att.DocType, att.DocID, att.DocNo, att.SnapshotSHA256,
			att.FileName, att.Size(), att.SHA256, nullIfZero(att.CustomerID), to, strings.ToLower(customerAddr),
			subject, body, st.Mode, st.FromAddress, StatusQueued, nullIfZero(in.ResendOf), now, actorID(a))
		if err != nil {
			return err
		}
		id, err = res.LastInsertId()
		if err != nil {
			return err
		}
		// 宛先を変えて送るときは、宛先変更履歴に残す
		if strings.ToLower(customerAddr) != to {
			if _, err := tx.ExecContext(ctx, `
                INSERT INTO outbound_address_change
                    (customer_id, message_id, doc_type, doc_id, from_address, to_address, reason, created_at, created_by)
                VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
				nullIfZero(att.CustomerID), id, att.DocType, att.DocID, strings.ToLower(customerAddr), to,
				clipRunes(strings.TrimSpace(in.AddressReason), maxNoteRunes), now, actorID(a)); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	// 送る（記録には、宛先・件名・帳票の版だけを残す。本文は送ったものをそのまま残す）
	tr, err := s.transportFor(ctx, st)
	sendErr := err
	if sendErr == nil {
		sendErr = tr.Send(ctx, Message{
			To: to, Subject: subject, Body: body, Attachment: att,
			From: st.FromAddress, FromName: st.FromName, ReplyTo: st.ReplyTo,
		})
	}
	name := ""
	if tr != nil {
		name = tr.Name()
	}
	if err := s.finish(ctx, id, name, sendErr, a, fmt.Sprintf("%s %s を %s へ送りました", att.Title, att.DocNo, to),
		map[string]any{"doc_type": att.DocType, "doc_id": att.DocID, "doc_no": att.DocNo,
			"to": to, "snapshot_sha256": att.SnapshotSHA256, "attachment_sha256": att.SHA256,
			"resend_of": in.ResendOf}); err != nil {
		return nil, err
	}
	if sendErr != nil {
		return nil, sendErr
	}
	item, err := s.Message(ctx, id)
	if err != nil {
		return nil, err
	}
	return item, nil
}

// finish は、送った結果を記録に残す（失敗も残す）。
func (s *Service) finish(ctx context.Context, id int64, transport string, sendErr error, a biz.Actor,
	summary string, detail map[string]any) error {
	status, errText, code := StatusSent, "", ""
	if sendErr != nil {
		status, errText = StatusFailed, clipRunes(sendErr.Error(), maxNoteRunes)
		var se *biz.StateError
		if errors.As(sendErr, &se) {
			code = se.Code
		}
		summary = strings.Replace(summary, "送りました", "送れませんでした", 1)
	}
	now := s.nowString()
	detail["status"] = status
	if errText != "" {
		detail["error"] = errText
	}
	return s.db.Tx(ctx, func(tx *sql.Tx) error {
		var sentAt any
		if status == StatusSent {
			sentAt = now
		}
		if _, err := tx.ExecContext(ctx, `
            UPDATE outbound_message SET status = ?, error_code = ?, error_text = ?, sent_at = ?, transport = ?
            WHERE id = ?`, status, code, errText, sentAt, transport, id); err != nil {
			return err
		}
		return audit.Write(ctx, tx, a.Entry(audit.ActionOutboundSend, "outbound_message", id, summary, detail))
	})
}

// Resend は、前に送った 1 通と同じ帳票を、もう一度送る（宛先は変えられる）。
func (s *Service) Resend(ctx context.Context, id int64, to, reason string, confirmAddress string, a biz.Actor) (*HistoryItem, error) {
	prev, err := s.Message(ctx, id)
	if err != nil {
		return nil, err
	}
	if prev.Purpose != PurposeDocument || prev.DocID == 0 {
		return nil, biz.State("outbound_not_resendable", "この記録は再送できません。", "帳票の送信の記録から再送してください。")
	}
	if to == "" {
		to = prev.To
	}
	addr, err := NormalizeAddress(to)
	if err != nil {
		return nil, err
	}
	att, err := s.Docs.FrozenDocument(ctx, prev.DocType, prev.DocID)
	if err != nil {
		return nil, err
	}
	return s.Send(ctx, SendInput{
		DocType: prev.DocType, DocID: prev.DocID, To: addr, ConfirmAddress: confirmAddress,
		ConfirmToken: confirmToken(att.DocType, att.DocID, att.SnapshotSHA256, addr),
		Subject:      prev.Subject, Body: prev.Body, AddressReason: reason, ResendOf: prev.ID,
	}, a)
}

// DefaultSubject は、件名のひな型。
func DefaultSubject(att *Attachment) string {
	no := att.DocNo
	if no != "" {
		no = "（" + no + "）"
	}
	return fmt.Sprintf("%s%sのご送付", att.Title, no)
}

// DefaultBody は、本文のひな型（差出人の会社名は帳票の写しから取る）。
func DefaultBody(att *Attachment, st Settings) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s ご担当者さま\n\n", att.CustomerName)
	fmt.Fprintf(&b, "いつもお世話になっております。\n%s の%sをお送りします。\n\n", att.IssuerName, att.Title)
	fmt.Fprintf(&b, "・番号: %s\n", att.DocNo)
	if att.IssuedOn != "" {
		fmt.Fprintf(&b, "・日付: %s\n", att.IssuedOn)
	}
	if att.Total != 0 {
		fmt.Fprintf(&b, "・金額: %s 円（税込）\n", comma(att.Total))
	}
	if att.DueOn != "" {
		fmt.Fprintf(&b, "・お支払い期限: %s\n", att.DueOn)
	}
	b.WriteString("\n詳しくは添付の PDF をご覧ください。\nご不明な点がありましたら、このメールへご返信ください。\n\n")
	if st.FromName != "" {
		fmt.Fprintf(&b, "%s\n", st.FromName)
	}
	return b.String()
}

// comma は、金額に 3 桁ごとの区切りを入れる。
func comma(v int64) string {
	neg := v < 0
	if neg {
		v = -v
	}
	s := fmt.Sprint(v)
	var out []byte
	for i, c := range []byte(s) {
		if i > 0 && (len(s)-i)%3 == 0 {
			out = append(out, ',')
		}
		out = append(out, c)
	}
	if neg {
		return "-" + string(out)
	}
	return string(out)
}
