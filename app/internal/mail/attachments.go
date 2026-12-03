package mail

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"

	"gyomu/app/internal/audit"
	"gyomu/app/internal/biz"
	"gyomu/app/internal/filescan"
	"gyomu/app/internal/storagequota"
	"gyomu/app/internal/store"
)

// Attachment は、添付 1 つ。
type Attachment struct {
	ID          int64  `json:"id"`
	MessageID   int64  `json:"message_id"`
	Name        string `json:"name"`
	Ext         string `json:"ext"`
	Format      string `json:"format"`
	ContentType string `json:"content_type"`
	SizeBytes   int64  `json:"size_bytes"`
	SHA256      string `json:"sha256"`
	CreatedAt   string `json:"created_at"`

	// stored は保存の名前（外へは出さない）
	stored string
}

const attachmentCols = `a.id, a.message_id, a.file_name, a.ext, a.format, a.content_type, a.size_bytes, a.sha256, a.created_at, a.stored_name`

func scanAttachment(sc interface{ Scan(...any) error }, a *Attachment) error {
	return sc.Scan(&a.ID, &a.MessageID, &a.Name, &a.Ext, &a.Format, &a.ContentType, &a.SizeBytes, &a.SHA256, &a.CreatedAt, &a.stored)
}

// messageAttachments は、メールの添付を並びの順に返す。
func messageAttachments(ctx context.Context, q store.Queryer, messageID int64) ([]Attachment, error) {
	rows, err := q.QueryContext(ctx, `SELECT `+attachmentCols+` FROM mail_attachment a WHERE a.message_id = ? ORDER BY a.id`, messageID)
	if err != nil {
		return nil, err
	}
	out := []Attachment{}
	for rows.Next() {
		var a Attachment
		if err := scanAttachment(rows, &a); err != nil {
			_ = rows.Close()
			return nil, err
		}
		out = append(out, a)
	}
	_ = rows.Close()
	return out, rows.Err()
}

// attachmentFiles は、メールの添付の行の ID と保存の名前（実体を完全に消すときに使う）。
func attachmentFiles(ctx context.Context, q store.Queryer, messageID int64) ([]storedAttachment, error) {
	rows, err := q.QueryContext(ctx, `SELECT id, stored_name FROM mail_attachment WHERE message_id = ? ORDER BY id`, messageID)
	if err != nil {
		return nil, err
	}
	var out []storedAttachment
	for rows.Next() {
		var a storedAttachment
		if err := rows.Scan(&a.id, &a.stored); err != nil {
			_ = rows.Close()
			return nil, err
		}
		out = append(out, a)
	}
	_ = rows.Close()
	return out, rows.Err()
}

// draftUsage は、本人の下書きの添付の数と合計を返す（本人の下書きでなければ ErrNotFound、送ったあとなら「すでに送った」）。
func draftUsage(ctx context.Context, q store.Queryer, draftID, userID int64) (int, int64, error) {
	d, err := loadDraftState(ctx, q, draftID, userID)
	if err != nil {
		return 0, 0, err
	}
	if d.status != StatusDraft {
		return 0, 0, errAlreadySent()
	}
	var n int
	var total int64
	err = q.QueryRowContext(ctx, `SELECT COUNT(*), COALESCE(SUM(size_bytes), 0) FROM mail_attachment WHERE message_id = ?`, draftID).Scan(&n, &total)
	return n, total, err
}

// UploadInput は、添付の受け取り（1 回に 1 ファイル）。
type UploadInput struct {
	DraftID int64
	Name    string
	Body    io.Reader
	// SizeHint は、分かっていれば送られてくる大きさ（分からなければ 0）
	SizeHint int64
	Actor    Actor
	// Scan は、検査の記録に残す、送った人
	Scan filescan.Actor
}

// fileLimitError は、上限で受け付けなかったこと（どのファイルかを名前で示す）。
func fileLimitError(name, msg string) error {
	return biz.InvalidField("file", fmt.Sprintf("「%s」: %s", filescan.DisplayName(name), msg))
}

// AddAttachment は、下書きに添付を 1 つ足す。
// 受け取りは共通の口（隔離 → 形式 → ウイルスの検査）を通し、検査器が無い・止まっているときは受け付けない（素通ししない）。
// 検査を通ったものは、添付・共有資料と同じ置き場（業務データの場所の mail-attachments）に置き、
// 添付の行と同じ取引で、置いたファイルの記録と使用量を書く。置き場を使えない・容量の上限に達しているときは、
// 中身を受け取る前に断る（*storagequota.UnavailableError・*storagequota.QuotaError）。登録できなければ、置いたものを消す。
// 数と合計は会社の設定の上限まで。送ったあとのメールには足さない（同じ取引の中で、下書きであることを確かめる）。
func (s *Service) AddAttachment(ctx context.Context, in UploadInput) (*Attachment, error) {
	if s.files == nil || s.files.intake == nil {
		return nil, &filescan.ScanError{Verdict: filescan.VerdictUnavailable, Detail: "受け取りの口が組み立てられていません"}
	}
	set, err := LoadSettings(ctx, s.db.Read())
	if err != nil {
		return nil, err
	}
	count, total, err := draftUsage(ctx, s.db.Read(), in.DraftID, in.Actor.UserID)
	if err != nil {
		return nil, err
	}
	if count >= set.MaxFiles {
		return nil, fileLimitError(in.Name, fmt.Sprintf("1 通に添付できるファイルは %d 個までです。", set.MaxFiles))
	}
	if total >= set.MaxTotalBytes() {
		return nil, fileLimitError(in.Name, fmt.Sprintf("1 通の添付の合計が %d MB に達しています。", set.MaxTotalMB))
	}
	// 置き場を使えるか・容量が 100% に達していないかを、中身を受け取る前に確かめる
	if err := s.files.admit(ctx, in.SizeHint); err != nil {
		return nil, err
	}
	file, err := s.files.intake.Receive(ctx, filescan.Request{
		Name: in.Name, Body: in.Body, SizeHint: in.SizeHint, MaxBytes: s.files.maxBytes, Policy: s.files.policy,
		Channel: filescan.ChannelMail, Actor: in.Scan,
	})
	if err != nil {
		return nil, err
	}
	if total+file.Size > set.MaxTotalBytes() {
		file.Discard()
		return nil, fileLimitError(file.Name, fmt.Sprintf("足すと 1 通の添付の合計が %d MB を超えます。", set.MaxTotalMB))
	}
	// 置く（mail-attachments/<年月>/<ファイル ID><拡張子>）。
	// 容量の上限を超えるなら置かない（隔離の場所にも残さない）
	kept, err := s.files.keep(ctx, file, s.now())
	if err != nil {
		return nil, err
	}
	att := &Attachment{
		MessageID: in.DraftID, Name: file.Name, Ext: file.Ext, Format: file.Format.Key, ContentType: ContentTypeFor(file.Ext),
		SizeBytes: file.Size, SHA256: file.SHA256, CreatedAt: s.nowString(), stored: kept.StoredName,
	}
	err = s.db.Tx(ctx, func(tx *sql.Tx) error {
		// 送ったあとのメールには足さない（受け取りのあいだに送られていないかを、この取引の中で確かめる）
		count, total, err := draftUsage(ctx, tx, in.DraftID, in.Actor.UserID)
		if err != nil {
			return err
		}
		if count >= set.MaxFiles {
			return fileLimitError(att.Name, fmt.Sprintf("1 通に添付できるファイルは %d 個までです。", set.MaxFiles))
		}
		if total+att.SizeBytes > set.MaxTotalBytes() {
			return fileLimitError(att.Name, fmt.Sprintf("足すと 1 通の添付の合計が %d MB を超えます。", set.MaxTotalMB))
		}
		res, err := tx.ExecContext(ctx, `
            INSERT INTO mail_attachment (message_id, file_name, ext, format, content_type, size_bytes, sha256, stored_name, scan_id, added_by, created_at)
            VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			att.MessageID, att.Name, att.Ext, att.Format, att.ContentType, att.SizeBytes, att.SHA256, att.stored,
			nullID(file.ScanID), in.Actor.UserID, att.CreatedAt)
		if err != nil {
			return fmt.Errorf("添付を登録できません: %w", err)
		}
		if att.ID, err = res.LastInsertId(); err != nil {
			return err
		}
		// 検査の記録（file_scan）に、登録した添付を書き足す
		if err := filescan.Link(ctx, tx, file.ScanID, "mail_attachment", att.ID); err != nil {
			return err
		}
		// 置いたファイルの記録と使用量（ほかの登録と合わせて容量の上限を超えるなら、断って巻き戻す）
		if err := kept.Commit(ctx, tx, storagequota.Owner{Kind: storagequota.OwnerMailAttachment, ID: att.ID}, att.Name,
			userRef(in.Actor.UserID)); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
            UPDATE mail_message SET attachment_count = attachment_count + 1, attachment_bytes = attachment_bytes + ?, updated_at = ?
            WHERE id = ? AND status = 'draft'`, att.SizeBytes, att.CreatedAt, att.MessageID); err != nil {
			return err
		}
		mid := att.MessageID
		return audit.Write(ctx, tx, in.Actor.entry(audit.ActionMailAttachmentAdd, &mid,
			fmt.Sprintf("社内メールの下書きに添付を足しました（メール %d・添付 %d・%d バイト）", mid, att.ID, att.SizeBytes),
			map[string]any{"message_id": mid, "attachment_id": att.ID, "size_bytes": att.SizeBytes, "format": att.Format}))
	})
	if err != nil {
		// 登録しなかったファイルは、置き場から消す（確定したものは消さない）
		kept.Abandon(ctx)
		return nil, err
	}
	return att, nil
}

// DeleteAttachment は、本人の下書きの添付を外す（実体も完全に消す: 置いたファイルの記録と使用量は同じ取引で、実体は確定したあとに
// 置き場から消す）。送ったメールの添付は外せない。
func (s *Service) DeleteAttachment(ctx context.Context, actor Actor, draftID, attachmentID int64) error {
	return s.db.Tx(ctx, func(tx *sql.Tx) error {
		if _, _, err := draftUsage(ctx, tx, draftID, actor.UserID); err != nil {
			return err
		}
		var stored string
		var size int64
		err := tx.QueryRowContext(ctx, `SELECT stored_name, size_bytes FROM mail_attachment WHERE id = ? AND message_id = ?`,
			attachmentID, draftID).Scan(&stored, &size)
		if errors.Is(err, sql.ErrNoRows) {
			return store.ErrNotFound
		}
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM mail_attachment WHERE id = ?`, attachmentID); err != nil {
			return fmt.Errorf("添付を外せません: %w", err)
		}
		legacy, err := s.files.purge(ctx, tx, []storedAttachment{{id: attachmentID, stored: stored}})
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
            UPDATE mail_message SET attachment_count = MAX(attachment_count - 1, 0), attachment_bytes = MAX(attachment_bytes - ?, 0), updated_at = ?
            WHERE id = ? AND status = 'draft'`, size, s.nowString(), draftID); err != nil {
			return err
		}
		mid := draftID
		if err := audit.Write(ctx, tx, actor.entry(audit.ActionMailAttachmentDelete, &mid,
			fmt.Sprintf("社内メールの下書きの添付を外しました（メール %d・添付 %d・%d バイト）", draftID, attachmentID, size),
			map[string]any{"message_id": draftID, "attachment_id": attachmentID, "size_bytes": size})); err != nil {
			return err
		}
		// 記録の無い前の版のファイル（ローカル）は、外したことが確定してからフォルダから消す
		store.OnCommit(tx, func() { s.files.removeLegacy(legacy) })
		return nil
	})
}

// OpenAttachment は、添付を受け取ってよいかを確かめて返す（実体は Files.Serve で渡す）。受け取れるのは、そのメールの箱の行（消していない）を
// 持つ人か、下書きの本人だけ。ほかは ErrNotFound（ID を推し量っても取れない。有るかどうかも見せない。置き場へも問い合わせない）。
func (s *Service) OpenAttachment(ctx context.Context, viewerID, attachmentID int64) (*Attachment, error) {
	var a Attachment
	err := scanAttachment(s.db.Read().QueryRowContext(ctx, `
        SELECT `+attachmentCols+`
        FROM mail_attachment a JOIN mail_message m ON m.id = a.message_id
        WHERE a.id = ? AND (
              (m.status = 'draft' AND m.sender_id = ?)
           OR EXISTS (SELECT 1 FROM mail_box b WHERE b.message_id = a.message_id AND b.user_id = ? AND b.purged_at IS NULL))`,
		attachmentID, viewerID, viewerID), &a)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, store.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &a, nil
}

// AttachmentItem は、添付の一覧の 1 行（どのメールの添付か）。
type AttachmentItem struct {
	Attachment
	Subject    string `json:"subject"`
	SenderName string `json:"sender_name"`
	SentAt     string `json:"sent_at"`
	Role       string `json:"role"`
}

// Attachments は、見る人の受信・送信済みのメール（ごみ箱・消したものを除く）の添付を、新しい順に返す。
func (s *Service) Attachments(ctx context.Context, viewerID int64, page, perPage int) ([]AttachmentItem, int, error) {
	q := s.db.Read()
	const from = `
        FROM mail_box b
        JOIN mail_message m ON m.id = b.message_id
        JOIN mail_attachment a ON a.message_id = m.id
        LEFT JOIN app_user su ON su.id = m.sender_id
        WHERE b.user_id = ? AND b.purged_at IS NULL AND b.trashed_at IS NULL`
	var total int
	if err := q.QueryRowContext(ctx, `SELECT COUNT(*)`+from, viewerID).Scan(&total); err != nil {
		return nil, 0, err
	}
	limit, offset := pageArgs(page, perPage)
	rows, err := q.QueryContext(ctx, `
        SELECT `+attachmentCols+`, m.subject, COALESCE(su.display_name, ''), b.sent_at, b.role`+from+`
        ORDER BY b.sent_at DESC, a.id DESC
        LIMIT ? OFFSET ?`, viewerID, limit, offset)
	if err != nil {
		return nil, 0, err
	}
	out := []AttachmentItem{}
	for rows.Next() {
		var it AttachmentItem
		if err := rows.Scan(&it.ID, &it.MessageID, &it.Name, &it.Ext, &it.Format, &it.ContentType, &it.SizeBytes, &it.SHA256,
			&it.CreatedAt, &it.stored, &it.Subject, &it.SenderName, &it.SentAt, &it.Role); err != nil {
			_ = rows.Close()
			return nil, 0, err
		}
		if it.SenderName == "" {
			it.SenderName = deletedName
		}
		out = append(out, it)
	}
	_ = rows.Close()
	return out, total, rows.Err()
}

func nullID(id int64) any {
	if id <= 0 {
		return nil
	}
	return id
}

// userRef は、置いたファイルの記録の「作った人」（0 以下なら入れない）。
func userRef(id int64) *int64 {
	if id <= 0 {
		return nil
	}
	return &id
}
