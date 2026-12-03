package mail

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"gyomu/app/internal/audit"
	"gyomu/app/internal/biz"
	"gyomu/app/internal/notify"
	"gyomu/app/internal/store"
)

// SendInput は、送信の入力（下書きの版と、全員宛てなら確かめた人数）。
type SendInput struct {
	Version int64 `json:"version"`
	// ConfirmCount は、全員宛てのときに画面で確かめた人数（送る時点の人数と違えば 409 で止め、新しい人数を返す）
	ConfirmCount *int `json:"confirm_count"`
}

// SendResult は、送信の結果。
type SendResult struct {
	ID             int64  `json:"id"`
	RecipientCount int    `json:"recipient_count"`
	SentAt         string `json:"sent_at"`
	// Departments は、展開した部署と、その部署から入った人数（「営業部（3 人）」の表示に使う）
	Departments []MessageDepartment `json:"departments"`
	// Excluded は、部署を展開したときに除いた人（無効・削除・社内メールの権限が無い人）
	Excluded []Person `json:"excluded"`
}

// Send は下書きを送る。
//
//   - 状態は「下書きで、この版のとき」だけ送信済みに変わる（同じ下書きを 2 回送っても 1 回だけ。2 回目は ErrConflict か「すでに送った」）
//   - 宛先は送る時点でもう一度確かめる（送れない宛先があれば RecipientsError で止める）
//   - 宛先に入れた部署は、送る時点の所属で「その部署の人」へ展開する（部署そのものは宛先にしない。
//     あとで部署の人が入れ替わっても、送ったメールの宛先は変わらない）。送れない人は除いて名前を返し、
//     送れる人が 1 人もいない部署は断る
//   - 全員宛て送信の権限の無い人は、宛先の実人数（1 人ずつ選んだ人＋部署を展開した人。重複は除く）が上限を超える・
//     「送れる人全員（自分を除く）」と同じで 3 人以上、のどちらでも送れない（LimitError。切り詰めて一部だけ送ることはしない）
//   - 全員宛ては、確かめた人数と送る時点の人数が違えば CountChangedError（新しい人数）
//   - 宛先の人に、お知らせを 1 件（件名・本文は入れない。差出人には出さない）。100 人宛てでも、お知らせ 1 件＋宛先の行
func (s *Service) Send(ctx context.Context, actor Actor, id int64, in SendInput, canSendAll bool) (*SendResult, error) {
	var out SendResult
	err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		var (
			senderID, version int64
			status, kind      string
			subject, body     string
			toAll             int
		)
		err := tx.QueryRowContext(ctx, `SELECT sender_id, status, version, kind, subject, body, to_all FROM mail_message WHERE id = ?`, id).
			Scan(&senderID, &status, &version, &kind, &subject, &body, &toAll)
		if errors.Is(err, sql.ErrNoRows) || (err == nil && senderID != actor.UserID) {
			return store.ErrNotFound
		}
		if err != nil {
			return err
		}
		if status != StatusDraft {
			return errAlreadySent()
		}
		if version != in.Version {
			return store.ErrConflict
		}
		if strings.TrimSpace(subject) == "" {
			return biz.InvalidField("subject", "件名を入れてください。")
		}
		set, err := LoadSettings(ctx, tx)
		if err != nil {
			return err
		}
		// 送れる人全員（自分を除く）。全員宛てと、「送れる人全員を手で選んでいないか」の判定に使う
		_, everyone, err := eligibleUsers(ctx, tx, actor.UserID)
		if err != nil {
			return err
		}

		var recipients []int64
		departments := []MessageDepartment{}
		excluded := []Person{}
		if toAll == 1 {
			if !canSendAll {
				return noSendAllError()
			}
			if len(everyone) == 0 {
				return biz.InvalidField("recipients", "送れる人がいません（社内メールを使える人が、ほかにいません）。")
			}
			if in.ConfirmCount == nil || *in.ConfirmCount != len(everyone) {
				return &CountChangedError{Count: len(everyone)}
			}
			recipients = everyone
			// 全員宛ては、送る時点の「送れる人全員」を宛先に入れる（下書きのうちに入れた宛先は使わない）
			if err := replaceRecipients(ctx, tx, id, recipients, nil); err != nil {
				return err
			}
		} else {
			ids, err := recipientIDs(ctx, tx, id)
			if err != nil {
				return err
			}
			depts, stored, err := draftDepartments(ctx, tx, id)
			if err != nil {
				return err
			}
			// 1 人ずつ選んだ人と、部署の人（送る時点の所属）を合わせ、重複と自分を除いた実人数を出す
			r, err := resolveTargets(ctx, tx, actor.UserID, ids, depts)
			if err != nil {
				return err
			}
			fillStoredNames(r.Depts, stored)
			if len(r.Invalid) > 0 {
				return &RecipientsError{Invalid: r.Invalid}
			}
			for _, d := range r.Depts {
				// 消された部署・送れる人が 1 人もいない部署は、黙って落とさずに断る
				if !d.Found || d.Sendable == 0 {
					return emptyDepartmentError(d)
				}
			}
			if len(r.IDs) == 0 {
				return biz.InvalidField("recipients", "宛先を選んでください。")
			}
			if !canSendAll {
				if len(r.IDs) > set.MaxRecipients {
					return limitError(set.MaxRecipients, r)
				}
				if len(r.IDs) >= allSendMinimum && len(r.IDs) == len(everyone) {
					return &LimitError{
						Message: "送れる人全員を宛先にするには、全員宛て送信の権限が要ります。",
						Remedy:  "全員へ知らせるときは、全員宛て送信の権限を持つ人（管理者など）に依頼してください。",
					}
				}
			}
			recipients, departments, excluded = r.IDs, r.Depts, r.Excluded
			// 送る時点で展開した宛先（どの部署から入ったか）と、部署ごとの名前・人数を残す。
			// これで、あとから部署の名前が変わっても・部署が無くなっても、送ったメールの宛先と表示は変わらない
			if err := replaceRecipients(ctx, tx, id, recipients, r.FromDept); err != nil {
				return err
			}
			if err := replaceMessageDepartments(ctx, tx, id, departments); err != nil {
				return err
			}
		}

		var attCount int
		var attBytes int64
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*), COALESCE(SUM(size_bytes), 0) FROM mail_attachment WHERE message_id = ?`, id).
			Scan(&attCount, &attBytes); err != nil {
			return err
		}
		if attCount > set.MaxFiles {
			return biz.InvalidField("attachments", fmt.Sprintf("添付できるファイルは 1 通に %d 個までです（いま %d 個）。外してから送ってください。", set.MaxFiles, attCount))
		}
		if attBytes > set.MaxTotalBytes() {
			return biz.InvalidField("attachments", fmt.Sprintf("添付の合計は 1 通に %d MB までです。外してから送ってください。", set.MaxTotalMB))
		}

		now := s.nowString()
		res, err := tx.ExecContext(ctx, `
            UPDATE mail_message
            SET status = 'sent', sent_at = ?, updated_at = ?, recipient_count = ?, attachment_count = ?, attachment_bytes = ?, version = version + 1
            WHERE id = ? AND sender_id = ? AND status = 'draft' AND version = ?`,
			now, now, len(recipients), attCount, attBytes, id, actor.UserID, in.Version)
		if err != nil {
			return fmt.Errorf("送信できません: %w", err)
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return store.ErrConflict
		}

		// 箱の行（差出人の行と、宛先ごとの行）
		stmt, err := tx.PrepareContext(ctx, `INSERT INTO mail_box (message_id, user_id, role, sent_at, is_unread) VALUES (?, ?, ?, ?, ?)`)
		if err != nil {
			return err
		}
		defer func() { _ = stmt.Close() }()
		if _, err := stmt.ExecContext(ctx, id, actor.UserID, RoleSender, now, 0); err != nil {
			return fmt.Errorf("送信済みの箱に入れられません: %w", err)
		}
		for _, uid := range recipients {
			if _, err := stmt.ExecContext(ctx, id, uid, RoleRecipient, now, 1); err != nil {
				return fmt.Errorf("宛先の箱に入れられません: %w", err)
			}
		}

		// お知らせ（宛先の人に 1 件。差出人の名前と「新しい社内メール」だけ。件名・本文は入れない）
		senderName := actor.Name
		if senderName == "" {
			p, err := personOf(ctx, tx, actor.UserID)
			if err != nil {
				return err
			}
			senderName = p.Name
		}
		mid := id
		if _, err := notify.Create(ctx, tx, notify.New{
			Kind: NotificationKind, Title: NotificationTitle, Body: "差出人: " + senderName,
			LinkPath: fmt.Sprintf("/mail/messages/%d", id), SourceModule: SourceModule, SourceType: SourceType, SourceID: &mid,
			CreatedBy: &actor.UserID, UserIDs: recipients, ExcludeUserIDs: []int64{actor.UserID},
		}); err != nil {
			return err
		}

		action, label := sendAction(kind, toAll == 1)
		if err := audit.Write(ctx, tx, actor.entry(action, &mid,
			fmt.Sprintf("社内メールを%sしました（メール %d・宛先 %d 人・添付 %d 件）", label, id, len(recipients), attCount),
			map[string]any{"message_id": id, "kind": kind, "to_all": toAll == 1, "recipient_count": len(recipients),
				"department_count": len(departments), "attachment_count": attCount, "attachment_bytes": attBytes})); err != nil {
			return err
		}
		out = SendResult{ID: id, RecipientCount: len(recipients), SentAt: now, Departments: departments, Excluded: excluded}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &out, nil
}

// sendAction は、送信の種類ごとの操作履歴の操作と、要約の言葉。
func sendAction(kind string, toAll bool) (string, string) {
	switch {
	case toAll:
		return audit.ActionMailSendAll, "全員宛てに送信"
	case kind == KindReply:
		return audit.ActionMailReply, "返信"
	case kind == KindReplyAll:
		return audit.ActionMailReplyAll, "全員に返信"
	case kind == KindForward:
		// 転送は、送信と同じ操作として残す（要約と detail の kind で「転送」と分かる）
		return audit.ActionMailSend, "転送"
	}
	return audit.ActionMailSend, "送信"
}
