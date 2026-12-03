package mail

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"gyomu/app/internal/audit"
	"gyomu/app/internal/filestore"
	"gyomu/app/internal/store"
	"gyomu/app/internal/timeutil"
)

// ---------------------------------------------------------------------------
// 統計（mail.admin:stats）。件数と容量だけで、件名・本文・名前は出さない
// ---------------------------------------------------------------------------

// Stats は、会社全体の社内メールの統計。
type Stats struct {
	SentTotal       int64 `json:"sent_total"`
	SentLast30Days  int64 `json:"sent_last_30_days"`
	SendersLast30   int64 `json:"senders_last_30_days"`
	Drafts          int64 `json:"drafts"`
	AttachmentCount int64 `json:"attachment_count"`
	AttachmentBytes int64 `json:"attachment_bytes"`
	TrashRows       int64 `json:"trash_rows"`
	// WaitingPurge は、全員が自分の箱から消したが、最低の保持の日数のために実体を残しているメールの数
	WaitingPurge int64 `json:"waiting_purge"`
}

// Stats は、会社全体の統計を返す。
func (s *Service) Stats(ctx context.Context) (*Stats, error) {
	q := s.db.Read()
	since := timeutil.Format(s.now().AddDate(0, 0, -30))
	st := &Stats{}
	for _, x := range []struct {
		dst  *int64
		sql  string
		args []any
	}{
		{&st.SentTotal, `SELECT COUNT(*) FROM mail_message WHERE status = 'sent'`, nil},
		{&st.SentLast30Days, `SELECT COUNT(*) FROM mail_message WHERE status = 'sent' AND sent_at >= ?`, []any{since}},
		{&st.SendersLast30, `SELECT COUNT(DISTINCT sender_id) FROM mail_message WHERE status = 'sent' AND sent_at >= ?`, []any{since}},
		{&st.Drafts, `SELECT COUNT(*) FROM mail_message WHERE status = 'draft'`, nil},
		{&st.AttachmentCount, `SELECT COUNT(*) FROM mail_attachment`, nil},
		{&st.AttachmentBytes, `SELECT COALESCE(SUM(size_bytes), 0) FROM mail_attachment`, nil},
		{&st.TrashRows, `SELECT COUNT(*) FROM mail_box WHERE trashed_at IS NOT NULL AND purged_at IS NULL`, nil},
		{&st.WaitingPurge, `SELECT COUNT(*) FROM mail_message m WHERE m.status = 'sent'
            AND NOT EXISTS (SELECT 1 FROM mail_box b WHERE b.message_id = m.id AND b.purged_at IS NULL)`, nil},
	} {
		if err := q.QueryRowContext(ctx, x.sql, x.args...).Scan(x.dst); err != nil {
			return nil, fmt.Errorf("社内メールの統計を数えられません: %w", err)
		}
	}
	return st, nil
}

// ---------------------------------------------------------------------------
// 監査（mail.admin:audit）。見る前に理由を入れ、一覧・詳細・添付を開くたびに操作履歴に残す。監査で開いても既読にしない
// ---------------------------------------------------------------------------

// AuditQuery は、監査の一覧の条件。
type AuditQuery struct {
	Reason  string `json:"reason"`
	Q       string `json:"q"`
	From    string `json:"from"`
	To      string `json:"to"`
	Page    int    `json:"page"`
	PerPage int    `json:"per_page"`
}

// AuditItem は、監査の一覧の 1 行（差出人・宛先の数・日時）。件名は、詳細を開いたときだけ出す。
type AuditItem struct {
	ID              int64  `json:"id"`
	Kind            string `json:"kind"`
	SenderName      string `json:"sender_name"`
	SenderLoginID   string `json:"sender_login_id"`
	RecipientCount  int    `json:"recipient_count"`
	AttachmentCount int    `json:"attachment_count"`
	ToAll           bool   `json:"to_all"`
	SentAt          string `json:"sent_at"`
}

// AuditList は、送ったメールの一覧を返し、見たことを理由つきで操作履歴に残す（残せなければ見せない）。
func (s *Service) AuditList(ctx context.Context, actor Actor, cond AuditQuery) ([]AuditItem, int, error) {
	reason, err := checkReason(cond.Reason)
	if err != nil {
		return nil, 0, err
	}
	where := []string{"m.status = 'sent'"}
	var args []any
	if k := strings.TrimSpace(cond.Q); k != "" {
		like := "%" + likeEscape(k) + "%"
		where = append(where, `(COALESCE(u.display_name, '') LIKE ? ESCAPE '\' OR COALESCE(u.login_id, '') LIKE ? ESCAPE '\')`)
		args = append(args, like, like)
	}
	if t, err := timeutil.ParseDate(cond.From, timeutil.JST); err == nil {
		where = append(where, "m.sent_at >= ?")
		args = append(args, timeutil.Format(t))
	}
	if t, err := timeutil.ParseDate(cond.To, timeutil.JST); err == nil {
		where = append(where, "m.sent_at < ?")
		args = append(args, timeutil.Format(t.AddDate(0, 0, 1)))
	}
	clause := strings.Join(where, " AND ")
	q := s.db.Read()
	var total int
	if err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM mail_message m LEFT JOIN app_user u ON u.id = m.sender_id WHERE `+clause, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	limit, offset := pageArgs(cond.Page, cond.PerPage)
	rows, err := q.QueryContext(ctx, `
        SELECT m.id, m.kind, COALESCE(u.display_name, ''), COALESCE(u.login_id, ''), m.recipient_count, m.attachment_count, m.to_all, COALESCE(m.sent_at, '')
        FROM mail_message m LEFT JOIN app_user u ON u.id = m.sender_id
        WHERE `+clause+`
        ORDER BY m.sent_at DESC, m.id DESC
        LIMIT ? OFFSET ?`, append(args, limit, offset)...)
	if err != nil {
		return nil, 0, err
	}
	out := []AuditItem{}
	for rows.Next() {
		var it AuditItem
		var toAll int
		if err := rows.Scan(&it.ID, &it.Kind, &it.SenderName, &it.SenderLoginID, &it.RecipientCount, &it.AttachmentCount, &toAll, &it.SentAt); err != nil {
			_ = rows.Close()
			return nil, 0, err
		}
		it.ToAll = toAll == 1
		if it.SenderName == "" {
			it.SenderName = deletedName
		}
		out = append(out, it)
	}
	_ = rows.Close()
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	if err := audit.Write(ctx, s.db.Write(), actor.entry(audit.ActionMailAuditView, nil,
		fmt.Sprintf("社内メールの監査で一覧を見ました（%d 件）。理由: %s", len(out), shortReason(reason)),
		map[string]any{"view": "list", "reason": reason, "count": len(out), "total": total, "page": cond.Page})); err != nil {
		return nil, 0, err
	}
	return out, total, nil
}

// AuditMessage は、監査の詳細（件名・本文・宛先・添付・既読の状況）。
type AuditMessage struct {
	Message
	Receipts *Receipts `json:"receipts"`
}

// AuditMessage は、ほかの人のメールの詳細を返し、見たことを理由つきで操作履歴に残す（既読にはしない）。
func (s *Service) AuditMessage(ctx context.Context, actor Actor, reason string, id int64) (*AuditMessage, error) {
	r, err := checkReason(reason)
	if err != nil {
		return nil, err
	}
	m, err := loadMessage(ctx, s.db.Read(), id, true)
	if err != nil {
		return nil, err
	}
	rc, err := readReceipts(ctx, s.db.Read(), id)
	if err != nil {
		return nil, err
	}
	mid := id
	if err := audit.Write(ctx, s.db.Write(), actor.entry(audit.ActionMailAuditView, &mid,
		fmt.Sprintf("社内メールの監査でメール %d を開きました。理由: %s", id, shortReason(r)),
		map[string]any{"view": "message", "reason": r, "message_id": id, "recipient_count": m.RecipientCount,
			"attachment_count": len(m.Attachments)})); err != nil {
		return nil, err
	}
	return &AuditMessage{Message: *m, Receipts: rc}, nil
}

// AuditAttachment は、監査で添付を開いてよいかを確かめ、理由つきで操作履歴に残して返す（実体は Files.Serve で渡す）。
// 渡せる実体が無い（置き場の記録がいまの会社のものでない・実体が無い）ときは、操作履歴に残さずに ErrNotFound。
func (s *Service) AuditAttachment(ctx context.Context, actor Actor, reason string, attachmentID int64) (*Attachment, error) {
	r, err := checkReason(reason)
	if err != nil {
		return nil, err
	}
	var a Attachment
	err = scanAttachment(s.db.Read().QueryRowContext(ctx, `
        SELECT `+attachmentCols+` FROM mail_attachment a JOIN mail_message m ON m.id = a.message_id
        WHERE a.id = ? AND m.status = 'sent'`, attachmentID), &a)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, store.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	// 見たことを残す前に、渡せる実体があるか（置き場の記録が、いまの会社・社内メールの添付のものか）を確かめる
	if err := s.files.available(ctx, a.stored); err != nil {
		if errors.Is(err, filestore.ErrNotFound) {
			return nil, store.ErrNotFound
		}
		return nil, err
	}
	mid := a.MessageID
	if err := audit.Write(ctx, s.db.Write(), actor.entry(audit.ActionMailAuditView, &mid,
		fmt.Sprintf("社内メールの監査でメール %d の添付 %d を開きました。理由: %s", a.MessageID, a.ID, shortReason(r)),
		map[string]any{"view": "attachment", "reason": r, "message_id": a.MessageID, "attachment_id": a.ID, "size_bytes": a.SizeBytes})); err != nil {
		return nil, err
	}
	return &a, nil
}

// ---------------------------------------------------------------------------
// 会社全体からの完全削除（mail.admin:purge・5 分以内の再認証・理由。権限と再認証は HTTP の側で確かめる）
// ---------------------------------------------------------------------------

// PurgeResult は、会社全体からの完全削除の結果。
type PurgeResult struct {
	MessageID   int64 `json:"message_id"`
	Boxes       int   `json:"boxes"`
	Attachments int   `json:"attachments"`
	Bytes       int64 `json:"bytes"`
	// FilesRemoved は、置き場から消した添付の実体の数（置いたファイルの記録のあるものは、確定したときに置き場から消す。
	// 消せなければ記録に残り、照らし合わせで見つかる）。FileErrors は、消せなかった記録の無い前の版の実体の数
	FilesRemoved int `json:"files_removed"`
	FileErrors   int `json:"file_errors"`
}

// PurgeCompanyWide は、送ったメールを全員の箱から消し、本文と添付の実体をすぐ消す（最低の保持の日数より優先）。理由を操作履歴に残す。
// 添付は、置いたファイルの記録に完全に消した日時を入れて使用量を減らし（同じ取引）、実体は確定したあとに置き場から消す。
func (s *Service) PurgeCompanyWide(ctx context.Context, actor Actor, id int64, reason string) (*PurgeResult, error) {
	r, err := checkReason(reason)
	if err != nil {
		return nil, err
	}
	out := &PurgeResult{MessageID: id}
	count := 0
	var legacy []string
	err = s.db.Tx(ctx, func(tx *sql.Tx) error {
		var recipients int
		err := tx.QueryRowContext(ctx, `SELECT recipient_count, attachment_count, attachment_bytes FROM mail_message WHERE id = ? AND status = 'sent'`, id).
			Scan(&recipients, &out.Attachments, &out.Bytes)
		if errors.Is(err, sql.ErrNoRows) {
			return store.ErrNotFound
		}
		if err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `UPDATE mail_box SET purged_at = ? WHERE message_id = ? AND purged_at IS NULL`, s.nowString(), id)
		if err != nil {
			return err
		}
		n, _ := res.RowsAffected()
		out.Boxes = int(n)
		if count, legacy, err = s.physicalDelete(ctx, tx, id); err != nil {
			return err
		}
		mid := id
		return audit.Write(ctx, tx, actor.entry(audit.ActionMailPurgeCompany, &mid,
			fmt.Sprintf("社内メール %d を会社全体から完全に消しました（宛先 %d 人・添付 %d 件）。理由: %s", id, recipients, out.Attachments, shortReason(r)),
			map[string]any{"message_id": id, "reason": r, "recipient_count": recipients, "boxes": out.Boxes,
				"attachment_count": out.Attachments, "attachment_bytes": out.Bytes}))
	})
	if err != nil {
		return nil, err
	}
	// 置いたファイルの記録のある添付は、確定したときに置き場から消した。記録の無い前の版の添付のファイル（ローカル）は、ここで消す
	removed, failed := s.files.removeLegacy(legacy)
	out.FilesRemoved, out.FileErrors = count-len(legacy)+removed, failed
	return out, nil
}

// retentionCutoff は、最低の保持の日数から、実体を消してよい送信の日時の境（これより前に送ったもの）を返す。
func retentionCutoff(now time.Time, days int) string {
	return timeutil.Format(now.AddDate(0, 0, -days))
}
