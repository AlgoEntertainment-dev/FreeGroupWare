package mail

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"gyomu/app/internal/audit"
	"gyomu/app/internal/biz"
	"gyomu/app/internal/store"
)

// ListItem は、受信・送信済み・ごみ箱の一覧の 1 行（一覧に件名を出しても既読にはしない）。
type ListItem struct {
	ID              int64    `json:"id"`
	Kind            string   `json:"kind"`
	Subject         string   `json:"subject"`
	SenderID        int64    `json:"sender_id"`
	SenderName      string   `json:"sender_name"`
	RecipientCount  int      `json:"recipient_count"`
	RecipientNames  []string `json:"recipient_names"`
	ToAll           bool     `json:"to_all"`
	SentAt          string   `json:"sent_at"`
	IsUnread        bool     `json:"is_unread"`
	Role            string   `json:"role"`
	AttachmentCount int      `json:"attachment_count"`
	TrashedAt       string   `json:"trashed_at,omitempty"`
}

// List は、見る人の箱の一覧を新しい順に返す（folder: inbox・sent・trash。unread なら受信の未読だけ）。総件数も返す。
func (s *Service) List(ctx context.Context, viewerID int64, folder string, unread bool, page, perPage int) ([]ListItem, int, error) {
	where := "b.user_id = ? AND b.purged_at IS NULL"
	switch folder {
	case FolderInbox:
		where += " AND b.role = 'recipient' AND b.trashed_at IS NULL"
	case FolderSent:
		where += " AND b.role = 'sender' AND b.trashed_at IS NULL"
	case FolderTrash:
		where += " AND b.trashed_at IS NOT NULL"
	default:
		return nil, 0, biz.InvalidField("folder", "フォルダの指定が正しくありません。")
	}
	if unread {
		where += " AND b.role = 'recipient' AND b.is_unread = 1"
	}
	q := s.db.Read()
	var total int
	if err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM mail_box b WHERE `+where, viewerID).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("社内メールの件数を数えられません: %w", err)
	}
	limit, offset := pageArgs(page, perPage)
	rows, err := q.QueryContext(ctx, `
        SELECT m.id, m.kind, m.subject, m.sender_id, COALESCE(su.display_name, ''), m.recipient_count, m.to_all,
               b.sent_at, b.is_unread, b.role, m.attachment_count, COALESCE(b.trashed_at, '')
        FROM mail_box b
        JOIN mail_message m ON m.id = b.message_id
        LEFT JOIN app_user su ON su.id = m.sender_id
        WHERE `+where+`
        ORDER BY b.sent_at DESC, b.message_id DESC
        LIMIT ? OFFSET ?`, viewerID, limit, offset)
	if err != nil {
		return nil, 0, fmt.Errorf("社内メールの一覧を読めません: %w", err)
	}
	list := []ListItem{}
	var need []int64
	for rows.Next() {
		var it ListItem
		var toAll, isUnread int
		if err := rows.Scan(&it.ID, &it.Kind, &it.Subject, &it.SenderID, &it.SenderName, &it.RecipientCount, &toAll,
			&it.SentAt, &isUnread, &it.Role, &it.AttachmentCount, &it.TrashedAt); err != nil {
			_ = rows.Close()
			return nil, 0, err
		}
		it.ToAll, it.IsUnread = toAll == 1, isUnread == 1
		if it.SenderName == "" {
			it.SenderName = deletedName
		}
		it.RecipientNames = []string{}
		if it.Role == RoleSender && !it.ToAll {
			need = append(need, it.ID)
		}
		list = append(list, it)
	}
	_ = rows.Close()
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	names, err := firstRecipientNames(ctx, q, need, 2)
	if err != nil {
		return nil, 0, err
	}
	for i := range list {
		if n := names[list[i].ID]; n != nil {
			list[i].RecipientNames = n
		}
	}
	return list, total, nil
}

// Counts は、フォルダの見出しに出す件数。
type Counts struct {
	InboxUnread int `json:"inbox_unread"`
	Drafts      int `json:"drafts"`
	Trash       int `json:"trash"`
}

// Counts は、見る人のフォルダの件数（受信の未読・下書き・ごみ箱）を返す。
func (s *Service) Counts(ctx context.Context, viewerID int64) (Counts, error) {
	var c Counts
	q := s.db.Read()
	var err error
	if c.InboxUnread, err = UnreadCount(ctx, q, viewerID); err != nil {
		return c, err
	}
	if err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM mail_message WHERE sender_id = ? AND status = 'draft'`, viewerID).Scan(&c.Drafts); err != nil {
		return c, err
	}
	err = q.QueryRowContext(ctx, `SELECT COUNT(*) FROM mail_box WHERE user_id = ? AND trashed_at IS NOT NULL AND purged_at IS NULL`, viewerID).Scan(&c.Trash)
	return c, err
}

// UnreadCount は、未読の社内メールの数（自分の受信の行で、未読・ごみ箱でない・消していないもの）。
// 権限・機能の確かめは呼ぶ側で行う（権限が無ければ数えない・出さない）。
func UnreadCount(ctx context.Context, q store.Queryer, userID int64) (int, error) {
	var n int
	err := q.QueryRowContext(ctx, `
        SELECT COUNT(*) FROM mail_box
        WHERE user_id = ? AND role = 'recipient' AND is_unread = 1 AND trashed_at IS NULL AND purged_at IS NULL`, userID).Scan(&n)
	return n, err
}

// Message は、メールの詳細。
type Message struct {
	ID      int64  `json:"id"`
	Kind    string `json:"kind"`
	Subject string `json:"subject"`
	Body    string `json:"body"`
	Sender  Person `json:"sender"`
	// Recipients は宛先（全員宛てのときは、人数だけを出して名前は並べない）
	Recipients []Person `json:"recipients"`
	// Departments は、宛先に入れた部署（送った時点の名前と人数。「営業部（3 人）」のように出す）
	Departments    []MessageDepartment `json:"departments"`
	ToAll          bool                `json:"to_all"`
	RecipientCount int                 `json:"recipient_count"`
	Attachments    []Attachment        `json:"attachments"`
	SentAt         string              `json:"sent_at"`
	ThreadID       *int64              `json:"thread_id"`
	ParentID       *int64              `json:"parent_id"`
	// Role は、見る人の箱の役割（sender・recipient）
	Role      string `json:"role"`
	IsUnread  bool   `json:"is_unread"`
	TrashedAt string `json:"trashed_at,omitempty"`
}

// Open は、メールの詳細を返す。自分の箱の行（消していない）があるメールだけ（ほかは ErrNotFound）。
// 宛先の人が詳細を正しく受け取ったときに、自分の行を既読にする（初回既読日時は一度だけ入れ、開き直しても上書きしない）。
func (s *Service) Open(ctx context.Context, viewerID, id int64) (*Message, error) {
	var (
		boxID   int64
		role    string
		unread  int
		trashed sql.NullString
	)
	err := s.db.Read().QueryRowContext(ctx, `
        SELECT id, role, is_unread, trashed_at FROM mail_box WHERE message_id = ? AND user_id = ? AND purged_at IS NULL`,
		id, viewerID).Scan(&boxID, &role, &unread, &trashed)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, store.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	m, err := loadMessage(ctx, s.db.Read(), id, false)
	if err != nil {
		return nil, err
	}
	m.Role, m.IsUnread, m.TrashedAt = role, unread == 1, trashed.String
	if role == RoleRecipient {
		if _, err := s.db.Write().ExecContext(ctx, `
            UPDATE mail_box SET is_unread = 0, first_read_at = COALESCE(first_read_at, ?)
            WHERE id = ? AND purged_at IS NULL`, s.nowString(), boxID); err != nil {
			return nil, fmt.Errorf("既読にできません: %w", err)
		}
		m.IsUnread = false
	}
	return m, nil
}

// loadMessage は、送ったメールの中身を読む（allRecipients なら、全員宛てでも宛先の名前を並べる。監査で使う）。
func loadMessage(ctx context.Context, q store.Queryer, id int64, allRecipients bool) (*Message, error) {
	m := &Message{Recipients: []Person{}, Departments: []MessageDepartment{}, Attachments: []Attachment{}}
	var toAll int
	err := q.QueryRowContext(ctx, `
        SELECT id, kind, subject, body, sender_id, to_all, recipient_count, COALESCE(sent_at, ''), thread_id, parent_id
        FROM mail_message WHERE id = ? AND status = 'sent'`, id).
		Scan(&m.ID, &m.Kind, &m.Subject, &m.Body, &m.Sender.ID, &toAll, &m.RecipientCount, &m.SentAt, &m.ThreadID, &m.ParentID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, store.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	m.ToAll = toAll == 1
	sender, err := personOf(ctx, q, m.Sender.ID)
	if err != nil {
		return nil, err
	}
	m.Sender = sender
	if !m.ToAll || allRecipients {
		ids, err := recipientIDs(ctx, q, id)
		if err != nil {
			return nil, err
		}
		if m.Recipients, err = orderedPeople(ctx, q, ids); err != nil {
			return nil, err
		}
	}
	// 宛先に入れた部署は、送った時点の名前と人数で出す（あとで名前が変わっても、送ったメールの表示は変えない）
	if m.Departments, err = messageDepartments(ctx, q, id, false); err != nil {
		return nil, err
	}
	if m.Attachments, err = messageAttachments(ctx, q, id); err != nil {
		return nil, err
	}
	return m, nil
}

// Receipt は、宛先 1 人の既読の状況。
type Receipt struct {
	UserID     int64  `json:"user_id"`
	Name       string `json:"name"`
	LoginID    string `json:"login_id"`
	Department string `json:"department"`
	// Read は、詳細を開いたことがあるか（受け取った人が「未読に戻す」を押しても変わらない）
	Read        bool   `json:"read"`
	FirstReadAt string `json:"first_read_at"`
}

// Receipts は、既読の状況（宛先・未読／既読・初回既読日時）。
type Receipts struct {
	MessageID int64     `json:"message_id"`
	Total     int       `json:"total"`
	Read      int       `json:"read"`
	Unread    int       `json:"unread"`
	Items     []Receipt `json:"items"`
}

// Receipts は、既読の状況を返す。見られるのは、そのメールの差出人（送信済みの自分の行を消していない）だけ
// （管理者でも、ほかの人のメールは ErrNotSender。メールが無いときも同じ答えにして、有るかどうかを見せない）。
func (s *Service) Receipts(ctx context.Context, viewerID, id int64) (*Receipts, error) {
	q := s.db.Read()
	var n int
	if err := q.QueryRowContext(ctx, `
        SELECT COUNT(*) FROM mail_box WHERE message_id = ? AND user_id = ? AND role = 'sender' AND purged_at IS NULL`,
		id, viewerID).Scan(&n); err != nil {
		return nil, err
	}
	if n == 0 {
		return nil, ErrNotSender
	}
	return readReceipts(ctx, q, id)
}

func readReceipts(ctx context.Context, q store.Queryer, id int64) (*Receipts, error) {
	rows, err := q.QueryContext(ctx, `
        SELECT b.user_id, COALESCE(u.display_name, ''), COALESCE(u.login_id, ''), COALESCE(d.name, ''), COALESCE(b.first_read_at, '')
        FROM mail_box b
        LEFT JOIN mail_recipient r ON r.message_id = b.message_id AND r.user_id = b.user_id
        LEFT JOIN app_user u ON u.id = b.user_id
        LEFT JOIN employee e ON e.id = u.employee_id AND e.deleted_at IS NULL
        LEFT JOIN department d ON d.id = e.department_id AND d.deleted_at IS NULL
        WHERE b.message_id = ? AND b.role = 'recipient'
        ORDER BY COALESCE(r.sort_order, 0), b.id`, id)
	if err != nil {
		return nil, fmt.Errorf("既読の状況を読めません: %w", err)
	}
	out := &Receipts{MessageID: id, Items: []Receipt{}}
	for rows.Next() {
		var it Receipt
		if err := rows.Scan(&it.UserID, &it.Name, &it.LoginID, &it.Department, &it.FirstReadAt); err != nil {
			_ = rows.Close()
			return nil, err
		}
		if it.Name == "" {
			it.Name = deletedName
		}
		it.Read = it.FirstReadAt != ""
		if it.Read {
			out.Read++
		} else {
			out.Unread++
		}
		out.Items = append(out.Items, it)
	}
	_ = rows.Close()
	out.Total = len(out.Items)
	return out, rows.Err()
}

// まとめての操作。
const (
	BulkRead    = "read"
	BulkUnread  = "unread"
	BulkTrash   = "trash"
	BulkRestore = "restore"
	BulkPurge   = "purge"
)

// BulkInput は、まとめての操作（自分の箱の行だけを変える）。
type BulkInput struct {
	Action string  `json:"action"`
	IDs    []int64 `json:"ids"`
}

// BulkResult は、まとめての操作の結果（変えた数と、変えなかった数）。
type BulkResult struct {
	Changed int `json:"changed"`
	Skipped int `json:"skipped"`
}

// Bulk は、自分の箱の行をまとめて変える（既読にする・未読に戻す・ごみ箱へ・戻す・自分の箱から完全に消す）。
// ほかの人の箱は変えない（送信を取り消して他人の受信箱から消すことはしない）。完全に消せるのは、ごみ箱の中のものだけ。
func (s *Service) Bulk(ctx context.Context, actor Actor, in BulkInput) (*BulkResult, error) {
	ids := uniqueIDs(in.IDs, 0)
	switch {
	case len(ids) == 0:
		return nil, biz.InvalidField("ids", "メールを選んでください。")
	case len(ids) > maxBulk:
		return nil, biz.InvalidField("ids", fmt.Sprintf("一度に選べるのは %d 通までです。", maxBulk))
	}
	now := s.nowString()
	var set, cond, action, label string
	var setArgs []any
	switch in.Action {
	case BulkRead:
		set, cond = "is_unread = 0", "role = 'recipient' AND is_unread = 1"
	case BulkUnread:
		set, cond = "is_unread = 1", "role = 'recipient' AND is_unread = 0"
	case BulkTrash:
		set, cond, setArgs, action, label = "trashed_at = ?", "trashed_at IS NULL", []any{now}, audit.ActionMailTrash, "ごみ箱へ移しました"
	case BulkRestore:
		set, cond, action, label = "trashed_at = NULL", "trashed_at IS NOT NULL", audit.ActionMailRestore, "ごみ箱から戻しました"
	case BulkPurge:
		set, cond, setArgs, action, label = "purged_at = ?", "trashed_at IS NOT NULL", []any{now}, audit.ActionMailPurgeOwn, "自分の箱から完全に消しました"
	default:
		return nil, biz.InvalidField("action", "操作の指定が正しくありません。")
	}
	out := &BulkResult{}
	err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		args := append(append(setArgs, actor.UserID), idArgs(ids)...)
		res, err := tx.ExecContext(ctx, `UPDATE mail_box SET `+set+`
            WHERE user_id = ? AND message_id IN (`+placeholders(len(ids))+`) AND purged_at IS NULL AND `+cond, args...)
		if err != nil {
			return fmt.Errorf("社内メールを変えられません: %w", err)
		}
		n, _ := res.RowsAffected()
		out.Changed, out.Skipped = int(n), len(ids)-int(n)
		if action == "" || n == 0 {
			return nil
		}
		return audit.Write(ctx, tx, actor.entry(action, nil,
			fmt.Sprintf("社内メールを %d 通、%s（自分の箱だけ）", n, label),
			map[string]any{"message_ids": ids, "count": n}))
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}
