package mail

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"
	"unicode/utf8"

	"gyomu/app/internal/audit"
	"gyomu/app/internal/biz"
	"gyomu/app/internal/filescan"
	"gyomu/app/internal/store"
	"gyomu/app/internal/timeutil"
)

// DraftInput は、下書きの作成・変更の入力。
type DraftInput struct {
	Subject      string  `json:"subject"`
	Body         string  `json:"body"`
	RecipientIDs []int64 `json:"recipient_ids"`
	// Departments は、宛先に入れた部署（送る時点の所属で、その部署の人へ展開する。部署そのものは宛先にしない）
	Departments []DraftDepartment `json:"departments"`
	// ToAll は全員宛て（送る時点の「送れる人全員〈自分を除く〉」を宛先にする。全員宛て送信の権限が要る）
	ToAll bool `json:"to_all"`
	// Version は、変更のときの版（作成では使わない）
	Version int64 `json:"version"`
}

// Draft は、下書き 1 通（本人だけが見る）。
type Draft struct {
	ID         int64    `json:"id"`
	Kind       string   `json:"kind"`
	Subject    string   `json:"subject"`
	Body       string   `json:"body"`
	ToAll      bool     `json:"to_all"`
	Recipients []Person `json:"recipients"`
	// Departments は、宛先に入れた部署（送る時点の所属で展開する。Count は、いまその部署から入る人数）
	Departments []MessageDepartment `json:"departments"`
	// ResolvedCount は、いまの実人数（1 人ずつ選んだ人＋部署を展開した人。重複と自分と送れない人は数えない）
	ResolvedCount int `json:"resolved_count"`
	// Invalid は、いまは送れない宛先（下書きのあとで無効・削除・権限の無い人になった。送る前に外してもらう）
	Invalid     []Person     `json:"invalid_recipients"`
	Attachments []Attachment `json:"attachments"`
	ParentID    *int64       `json:"parent_id"`
	ThreadID    *int64       `json:"thread_id"`
	CreatedAt   string       `json:"created_at"`
	UpdatedAt   string       `json:"updated_at"`
	Version     int64        `json:"version"`
	// Excluded は、返信・全員に返信の宛先を作るときに除いた人（無効・削除・権限の無い人。名前を画面に出す）
	Excluded []Person `json:"excluded,omitempty"`
}

// DraftItem は、下書きの一覧の 1 行。
type DraftItem struct {
	ID             int64    `json:"id"`
	Kind           string   `json:"kind"`
	Subject        string   `json:"subject"`
	ToAll          bool     `json:"to_all"`
	RecipientCount int      `json:"recipient_count"`
	RecipientNames []string `json:"recipient_names"`
	// DepartmentCount は、宛先に入れた部署の数（人数は送る時点で決まるので、ここでは数えない）
	DepartmentCount int    `json:"department_count"`
	AttachmentCount int    `json:"attachment_count"`
	UpdatedAt       string `json:"updated_at"`
}

// normalizeInput は、件名（改行・タブを空白に）と本文（改行を LF に）を整えて、長さを確かめる。
func normalizeInput(in *DraftInput) error {
	in.Subject = strings.TrimSpace(strings.NewReplacer("\r\n", " ", "\n", " ", "\r", " ", "\t", " ").Replace(in.Subject))
	in.Body = strings.ReplaceAll(in.Body, "\r\n", "\n")
	fields := map[string]string{}
	if utf8.RuneCountInString(in.Subject) > MaxSubjectRunes {
		fields["subject"] = fmt.Sprintf("件名は %d 文字までです。", MaxSubjectRunes)
	}
	if utf8.RuneCountInString(in.Body) > MaxBodyRunes {
		fields["body"] = fmt.Sprintf("本文は %d 文字までです。", MaxBodyRunes)
	}
	if len(in.RecipientIDs) > maxRecipientIDs {
		fields["recipient_ids"] = "宛先が多すぎます。多くの人へ送るときは、全員宛て送信の権限を持つ人に依頼してください。"
	}
	if len(in.Departments) > maxDepartments {
		fields["departments"] = fmt.Sprintf("宛先に入れられる部署は %d 個までです。", maxDepartments)
	}
	if len(fields) > 0 {
		return biz.Invalid(fields)
	}
	return nil
}

func noSendAllError() error {
	return &LimitError{
		Message: "全員宛てに送る権限がありません。",
		Remedy:  "宛先を選んでください。全員宛てが必要なときは、全員宛て送信の権限を持つ人（管理者など）に依頼してください。",
	}
}

// draftRow は、下書きの持ち主・状態・版。
type draftRow struct {
	senderID int64
	status   string
	version  int64
}

// loadDraftState は、メールの持ち主・状態・版を読む。本人のものでなければ「無い」と同じに扱う（ErrNotFound）。
func loadDraftState(ctx context.Context, q store.Queryer, id, userID int64) (draftRow, error) {
	var d draftRow
	err := q.QueryRowContext(ctx, `SELECT sender_id, status, version FROM mail_message WHERE id = ?`, id).
		Scan(&d.senderID, &d.status, &d.version)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && d.senderID != userID) {
		return d, store.ErrNotFound
	}
	return d, err
}

// CreateDraft は下書きを作る（画面は、書き始めに作ってそこへ書き足す）。新しく選べる宛先は、いま送れる人だけ。
func (s *Service) CreateDraft(ctx context.Context, actor Actor, in DraftInput, canSendAll bool) (*Draft, error) {
	if err := normalizeInput(&in); err != nil {
		return nil, err
	}
	if in.ToAll && !canSendAll {
		return nil, noSendAllError()
	}
	ids := uniqueIDs(in.RecipientIDs, actor.UserID)
	depts := uniqueDepartments(in.Departments)
	if in.ToAll {
		ids, depts = nil, nil
	}
	var id int64
	err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		invalid, err := invalidRecipients(ctx, tx, ids)
		if err != nil {
			return err
		}
		if len(invalid) > 0 {
			return &RecipientsError{Invalid: invalid}
		}
		now := s.nowString()
		res, err := tx.ExecContext(ctx, `
            INSERT INTO mail_message (sender_id, status, kind, subject, body, to_all, created_at, updated_at)
            VALUES (?, 'draft', 'new', ?, ?, ?, ?, ?)`, actor.UserID, in.Subject, in.Body, boolInt(in.ToAll), now, now)
		if err != nil {
			return fmt.Errorf("下書きを作れません: %w", err)
		}
		if id, err = res.LastInsertId(); err != nil {
			return err
		}
		if err := replaceRecipients(ctx, tx, id, ids, nil); err != nil {
			return err
		}
		nd, err := saveDraftDepartments(ctx, tx, id, depts)
		if err != nil {
			return err
		}
		mid := id
		return audit.Write(ctx, tx, actor.entry(audit.ActionMailDraftCreate, &mid,
			fmt.Sprintf("社内メールの下書きを作りました（メール %d・宛先 %d 人）", id, len(ids)),
			map[string]any{"message_id": id, "kind": KindNew, "recipient_count": len(ids), "department_count": nd, "to_all": in.ToAll}))
	})
	if err != nil {
		return nil, err
	}
	return s.GetDraft(ctx, actor.UserID, id)
}

// UpdateDraft は下書きを変える（版が違えば ErrConflict）。新しく足した宛先は、いま送れる人だけ
// （前から入っていて、あとで送れなくなった宛先は残し、画面に「送れない宛先」として出す）。
func (s *Service) UpdateDraft(ctx context.Context, actor Actor, id int64, in DraftInput, canSendAll bool) (*Draft, error) {
	if err := normalizeInput(&in); err != nil {
		return nil, err
	}
	if in.ToAll && !canSendAll {
		return nil, noSendAllError()
	}
	ids := uniqueIDs(in.RecipientIDs, actor.UserID)
	depts := uniqueDepartments(in.Departments)
	if in.ToAll {
		ids, depts = nil, nil
	}
	err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		d, err := loadDraftState(ctx, tx, id, actor.UserID)
		if err != nil {
			return err
		}
		if d.status != StatusDraft {
			return errAlreadySent()
		}
		if d.version != in.Version {
			return store.ErrConflict
		}
		current, err := recipientIDs(ctx, tx, id)
		if err != nil {
			return err
		}
		had := map[int64]bool{}
		for _, c := range current {
			had[c] = true
		}
		var added []int64
		for _, x := range ids {
			if !had[x] {
				added = append(added, x)
			}
		}
		invalid, err := invalidRecipients(ctx, tx, added)
		if err != nil {
			return err
		}
		if len(invalid) > 0 {
			return &RecipientsError{Invalid: invalid}
		}
		res, err := tx.ExecContext(ctx, `
            UPDATE mail_message SET subject = ?, body = ?, to_all = ?, updated_at = ?, version = version + 1
            WHERE id = ? AND sender_id = ? AND status = 'draft' AND version = ?`,
			in.Subject, in.Body, boolInt(in.ToAll), s.nowString(), id, actor.UserID, in.Version)
		if err != nil {
			return fmt.Errorf("下書きを保存できません: %w", err)
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return store.ErrConflict
		}
		if err := replaceRecipients(ctx, tx, id, ids, nil); err != nil {
			return err
		}
		nd, err := saveDraftDepartments(ctx, tx, id, depts)
		if err != nil {
			return err
		}
		mid := id
		return audit.Write(ctx, tx, actor.entry(audit.ActionMailDraftSave, &mid,
			fmt.Sprintf("社内メールの下書きを保存しました（メール %d・宛先 %d 人）", id, len(ids)),
			map[string]any{"message_id": id, "recipient_count": len(ids), "department_count": nd, "to_all": in.ToAll}))
	})
	if err != nil {
		return nil, err
	}
	return s.GetDraft(ctx, actor.UserID, id)
}

// GetDraft は、本人の下書きを返す（ほかの人の下書き・送ったメールは ErrNotFound）。送れない宛先も調べて返す。
func (s *Service) GetDraft(ctx context.Context, viewerID, id int64) (*Draft, error) {
	q := s.db.Read()
	d := &Draft{Recipients: []Person{}, Departments: []MessageDepartment{}, Invalid: []Person{}, Attachments: []Attachment{}}
	var toAll int
	err := q.QueryRowContext(ctx, `
        SELECT id, kind, subject, body, to_all, parent_id, thread_id, created_at, updated_at, version
        FROM mail_message WHERE id = ? AND sender_id = ? AND status = 'draft'`, id, viewerID).
		Scan(&d.ID, &d.Kind, &d.Subject, &d.Body, &toAll, &d.ParentID, &d.ThreadID, &d.CreatedAt, &d.UpdatedAt, &d.Version)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, store.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	d.ToAll = toAll == 1
	ids, err := recipientIDs(ctx, q, id)
	if err != nil {
		return nil, err
	}
	if d.Recipients, err = orderedPeople(ctx, q, ids); err != nil {
		return nil, err
	}
	depts, stored, err := draftDepartments(ctx, q, id)
	if err != nil {
		return nil, err
	}
	// 1 人ずつ選んだ人と部署を、いまの所属で展開して、送れない人と、いまの実人数を出す（送るときと同じ数え方）
	r, err := resolveTargets(ctx, q, viewerID, ids, depts)
	if err != nil {
		return nil, err
	}
	fillStoredNames(r.Depts, stored)
	d.Invalid, d.Departments, d.ResolvedCount = r.Invalid, r.Depts, len(r.IDs)
	if d.Attachments, err = messageAttachments(ctx, q, id); err != nil {
		return nil, err
	}
	return d, nil
}

// Drafts は、本人の下書きを新しく変えた順に返す。
func (s *Service) Drafts(ctx context.Context, viewerID int64, page, perPage int) ([]DraftItem, int, error) {
	q := s.db.Read()
	var total int
	if err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM mail_message WHERE sender_id = ? AND status = 'draft'`, viewerID).Scan(&total); err != nil {
		return nil, 0, err
	}
	limit, offset := pageArgs(page, perPage)
	rows, err := q.QueryContext(ctx, `
        SELECT m.id, m.kind, m.subject, m.to_all, m.attachment_count, m.updated_at,
               (SELECT COUNT(*) FROM mail_recipient r WHERE r.message_id = m.id),
               (SELECT COUNT(*) FROM mail_message_department md WHERE md.message_id = m.id)
        FROM mail_message m
        WHERE m.sender_id = ? AND m.status = 'draft'
        ORDER BY m.updated_at DESC, m.id DESC
        LIMIT ? OFFSET ?`, viewerID, limit, offset)
	if err != nil {
		return nil, 0, err
	}
	list := []DraftItem{}
	var ids []int64
	for rows.Next() {
		var it DraftItem
		var toAll int
		if err := rows.Scan(&it.ID, &it.Kind, &it.Subject, &toAll, &it.AttachmentCount, &it.UpdatedAt,
			&it.RecipientCount, &it.DepartmentCount); err != nil {
			_ = rows.Close()
			return nil, 0, err
		}
		it.ToAll = toAll == 1
		it.RecipientNames = []string{}
		list = append(list, it)
		ids = append(ids, it.ID)
	}
	_ = rows.Close()
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	names, err := firstRecipientNames(ctx, q, ids, 2)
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

// DeleteDraft は本人の下書きを、その場で消す（添付の実体も完全に消す: 置いたファイルの記録と使用量は同じ取引で、実体は確定したあとに
// 置き場から消す）。送ったメールは消せない（ごみ箱へ移す）。
func (s *Service) DeleteDraft(ctx context.Context, actor Actor, id int64) error {
	return s.db.Tx(ctx, func(tx *sql.Tx) error {
		d, err := loadDraftState(ctx, tx, id, actor.UserID)
		if err != nil {
			return err
		}
		if d.status != StatusDraft {
			return errAlreadySent()
		}
		atts, err := attachmentFiles(ctx, tx, id)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM mail_message WHERE id = ? AND status = 'draft'`, id); err != nil {
			return fmt.Errorf("下書きを消せません: %w", err)
		}
		// 添付の実体（置いたファイルの記録と使用量は、この取引で。実体は、消したことが確定してから置き場から消す）
		legacy, err := s.files.purge(ctx, tx, atts)
		if err != nil {
			return err
		}
		mid := id
		if err := audit.Write(ctx, tx, actor.entry(audit.ActionMailDraftDelete, &mid,
			fmt.Sprintf("社内メールの下書きを消しました（メール %d・添付 %d 件）", id, len(atts)),
			map[string]any{"message_id": id, "attachment_count": len(atts)})); err != nil {
			return err
		}
		// 記録の無い前の版の添付のファイル（ローカル）は、消したことが確定してからフォルダから消す
		store.OnCommit(tx, func() { s.files.removeLegacy(legacy) })
		return nil
	})
}

// ---------------------------------------------------------------------------
// 返信・全員に返信・転送（元のメールから作る下書き）
// ---------------------------------------------------------------------------

// original は、返信・転送のもとになる、送ったメール。
type original struct {
	id       int64
	senderID int64
	subject  string
	body     string
	sentAt   string
	toAll    bool
	// threadID は、つながりの元（元のメールの thread_id。無ければ元のメールそのもの）
	threadID int64
	// recipients は元の宛先（並びの順）
	recipients []int64
}

// loadOriginal は、元のメールを読む。見る人の箱の行（消していない）が無ければ「無い」と同じに扱う（ErrNotFound）。
// 送ったメールでなければ（下書き・実体を消したもの）同じく ErrNotFound。
func loadOriginal(ctx context.Context, tx *sql.Tx, originalID, viewerID int64) (*original, error) {
	var role string
	err := tx.QueryRowContext(ctx, `SELECT role FROM mail_box WHERE message_id = ? AND user_id = ? AND purged_at IS NULL`,
		originalID, viewerID).Scan(&role)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, store.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	o := &original{id: originalID, threadID: originalID}
	var toAll int
	var threadID sql.NullInt64
	err = tx.QueryRowContext(ctx, `
        SELECT sender_id, subject, body, COALESCE(sent_at, ''), to_all, thread_id
        FROM mail_message WHERE id = ? AND status = 'sent'`, originalID).
		Scan(&o.senderID, &o.subject, &o.body, &o.sentAt, &toAll, &threadID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, store.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	o.toAll = toAll == 1
	if threadID.Valid {
		o.threadID = threadID.Int64
	}
	o.recipients, err = recipientIDs(ctx, tx, originalID)
	return o, err
}

// splitSendable は、宛先の候補を、いま送れる人と、送れない人（無効・削除・権限の無い人）に分ける。
func splitSendable(ctx context.Context, q store.Queryer, cand []int64) ([]int64, []Person, error) {
	invalid, err := invalidRecipients(ctx, q, cand)
	if err != nil {
		return nil, nil, err
	}
	bad := map[int64]bool{}
	for _, p := range invalid {
		bad[p.ID] = true
	}
	var valid []int64
	for _, c := range cand {
		if !bad[c] {
			valid = append(valid, c)
		}
	}
	return valid, invalid, nil
}

// insertChildDraft は、元のメールから作る下書き（返信・全員に返信・転送）を 1 つ入れ、宛先と操作履歴を書く。
func (s *Service) insertChildDraft(ctx context.Context, tx *sql.Tx, actor Actor, o *original, kind, label, subject, body string,
	recipients []int64, excludedCount int) (int64, error) {
	now := s.nowString()
	res, err := tx.ExecContext(ctx, `
        INSERT INTO mail_message (sender_id, status, kind, subject, body, thread_id, parent_id, to_all, created_at, updated_at)
        VALUES (?, 'draft', ?, ?, ?, ?, ?, 0, ?, ?)`,
		actor.UserID, kind, subject, body, o.threadID, o.id, now, now)
	if err != nil {
		return 0, fmt.Errorf("%sの下書きを作れません: %w", label, err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	// 返信・全員に返信・転送の宛先は、元のメールの人（部署からは入れない）
	if err := replaceRecipients(ctx, tx, id, recipients, nil); err != nil {
		return 0, err
	}
	mid := id
	return id, audit.Write(ctx, tx, actor.entry(audit.ActionMailDraftCreate, &mid,
		fmt.Sprintf("社内メールの%sの下書きを作りました（メール %d・元のメール %d・宛先 %d 人）", label, id, o.id, len(recipients)),
		map[string]any{"message_id": id, "parent_id": o.id, "kind": kind, "recipient_count": len(recipients), "excluded_count": excludedCount}))
}

// Reply は、返信・全員に返信の下書きを作る（元のメールは変えず、新しいメールとして保存する）。
// 元のメールを見られる人（差出人か宛先で、自分の箱の行を消していない）だけ。宛先はサーバーで作る:
//   - 返信: 元の差出人（自分が差出人なら、元の宛先）
//   - 全員に返信: 元の差出人と元の宛先
//
// どちらも、自分・重複・いまは送れない人（無効・削除・権限の無い人）を除き、除いた人は名前を返す（送る前に画面に出す）。
func (s *Service) Reply(ctx context.Context, actor Actor, originalID int64, all bool) (*Draft, error) {
	var id int64
	var excluded []Person
	err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		o, err := loadOriginal(ctx, tx, originalID, actor.UserID)
		if err != nil {
			return err
		}
		var cand []int64
		switch {
		case all:
			cand = append([]int64{o.senderID}, o.recipients...)
		case o.senderID == actor.UserID:
			cand = o.recipients
		default:
			cand = []int64{o.senderID}
		}
		valid, invalid, err := splitSendable(ctx, tx, uniqueIDs(cand, actor.UserID))
		if err != nil {
			return err
		}
		excluded = invalid
		sender, err := personOf(ctx, tx, o.senderID)
		if err != nil {
			return err
		}
		kind, label := KindReply, "返信"
		if all {
			kind, label = KindReplyAll, "全員に返信"
		}
		id, err = s.insertChildDraft(ctx, tx, actor, o, kind, label, replySubject(o.subject),
			quoteBody(sender.Name, o.sentAt, "", o.subject, o.body), valid, len(invalid))
		return err
	})
	if err != nil {
		return nil, err
	}
	d, err := s.GetDraft(ctx, actor.UserID, id)
	if err != nil {
		return nil, err
	}
	d.Excluded = excluded
	if d.Excluded == nil {
		d.Excluded = []Person{}
	}
	return d, nil
}

// Forward は、転送の下書きを作る（元のメールは変えず、新しいメールとして保存する）。
// 元のメールを見られる人（差出人か宛先で、自分の箱の行を消していない）だけ。ほかは「無い」と同じに扱う（ErrNotFound）。
//   - 件名は「Fw: 元の件名」（すでに「Fw:」が付いていれば重ねない）
//   - 本文には、元のメールの差出人・日時・宛先・件名と本文を、返信と同じ書き方で引用する
//   - 宛先は空（転送先は、書く人が選ぶ）
//   - 元の添付は写す。写しは、受け取りの共通の口（隔離 → 形式 → ウイルスの検査）を通し、元とは別のファイルとして置く
//     （元のメールの添付は、転送の下書きを消しても消えない）。写せなければ、作った下書きを取り消して誤りを返す
//     （添付の欠けた転送を残さない）
func (s *Service) Forward(ctx context.Context, actor Actor, originalID int64, scan filescan.Actor) (*Draft, error) {
	var id int64
	var atts []Attachment
	err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		o, err := loadOriginal(ctx, tx, originalID, actor.UserID)
		if err != nil {
			return err
		}
		sender, err := personOf(ctx, tx, o.senderID)
		if err != nil {
			return err
		}
		to, err := quotedRecipients(ctx, tx, o)
		if err != nil {
			return err
		}
		if atts, err = messageAttachments(ctx, tx, originalID); err != nil {
			return err
		}
		id, err = s.insertChildDraft(ctx, tx, actor, o, KindForward, "転送", forwardSubject(o.subject),
			quoteBody(sender.Name, o.sentAt, to, o.subject, o.body), nil, 0)
		return err
	})
	if err != nil {
		return nil, err
	}
	if err := s.copyAttachments(ctx, actor, scan, id, atts); err != nil {
		// 添付を写せなければ、転送の下書きは残さない（写した分の実体も、下書きと一緒に消す）
		clean, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		if derr := s.DeleteDraft(clean, actor, id); derr != nil {
			slog.Warn("転送の下書きを取り消せませんでした", "message_id", id, "error", derr)
		}
		return nil, err
	}
	return s.GetDraft(ctx, actor.UserID, id)
}

// copyAttachments は、元のメールの添付を、転送の下書きに 1 つずつ写す（受け取りの共通の口を通す。数と合計の上限も、
// 足すときと同じように確かめる）。実体を読めないとき（ほかの会社の記録・実体が無い）は、転送を止める。
func (s *Service) copyAttachments(ctx context.Context, actor Actor, scan filescan.Actor, draftID int64, list []Attachment) error {
	for _, a := range list {
		body, size, err := s.files.open(ctx, a.stored)
		if err != nil {
			slog.Warn("転送の元の添付を読めません", "attachment_id", a.ID, "error", err)
			return biz.State("mail_attachment_unavailable",
				fmt.Sprintf("元のメールの添付「%s」を読めないため、転送できません。", a.Name),
				"しばらく待ってからもう一度お試しください。直らないときは、管理者にお知らせください。")
		}
		_, err = s.AddAttachment(ctx, UploadInput{DraftID: draftID, Name: a.Name, Body: body, SizeHint: size, Actor: actor, Scan: scan})
		_ = body.Close()
		if err != nil {
			return err
		}
	}
	return nil
}

// replySubject は、返信の件名（「Re: 」を 1 回だけ付ける）。
func replySubject(subject string) string {
	t := strings.TrimSpace(subject)
	low := strings.ToLower(t)
	if strings.HasPrefix(low, "re:") || strings.HasPrefix(low, "re：") {
		return truncateRunes(t, MaxSubjectRunes)
	}
	return truncateRunes("Re: "+t, MaxSubjectRunes)
}

// forwardSubject は、転送の件名（「Fw: 」を 1 回だけ付ける。Fwd: が付いているものにも重ねない）。
func forwardSubject(subject string) string {
	t := strings.TrimSpace(subject)
	low := strings.ToLower(t)
	for _, p := range []string{"fw:", "fw：", "fwd:", "fwd："} {
		if strings.HasPrefix(low, p) {
			return truncateRunes(t, MaxSubjectRunes)
		}
	}
	return truncateRunes("Fw: "+t, MaxSubjectRunes)
}

// quotedRecipients は、転送の引用に入れる元の宛先（全員宛ては人数だけ。詳細の画面と同じ見せ方にそろえる）。
func quotedRecipients(ctx context.Context, q store.Queryer, o *original) (string, error) {
	if o.toAll {
		return fmt.Sprintf("全員（%d 人）", len(o.recipients)), nil
	}
	people, err := orderedPeople(ctx, q, o.recipients)
	if err != nil {
		return "", err
	}
	names := make([]string, 0, len(people))
	for _, p := range people {
		names = append(names, p.Name)
	}
	return strings.Join(names, "、"), nil
}

// quoteBody は、返信・転送の本文の下に付ける元のメール（to が空なら「宛先」の行を入れない）。
func quoteBody(sender, sentAt, to, subject, body string) string {
	when := sentAt
	if t, err := timeutil.Parse(sentAt); err == nil {
		when = t.In(timeutil.JST).Format("2006/01/02 15:04")
	}
	var b strings.Builder
	b.WriteString("\n\n----- 元のメール -----\n")
	fmt.Fprintf(&b, "差出人: %s\n日時: %s\n", sender, when)
	if to != "" {
		fmt.Fprintf(&b, "宛先: %s\n", to)
	}
	fmt.Fprintf(&b, "件名: %s\n\n", subject)
	for _, line := range strings.Split(body, "\n") {
		b.WriteString("> " + line + "\n")
	}
	return truncateRunes(b.String(), MaxBodyRunes)
}

// pageArgs は、ページの番号と 1 ページの件数から LIMIT と OFFSET を決める。
func pageArgs(page, perPage int) (int, int) {
	if perPage <= 0 || perPage > 200 {
		perPage = 30
	}
	if page <= 0 {
		page = 1
	}
	return perPage, (page - 1) * perPage
}
