package search

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"gyomu/app/internal/modules"
	"gyomu/app/internal/rbac"
	"gyomu/app/internal/store"
)

// 社内メール。
//
//   - 見る範囲は、社内メールの一覧と同じ: 本人の箱の行（受け取った・送ったメールで、自分の箱から完全に消していないもの）と、本人の下書きだけ。
//     管理者の権限・社内メールの監査の権限（mail.admin:audit）でも、自分の箱の行が無いメールは出さない（監査は専用の画面で理由を入れて見る）
//   - ごみ箱は人ごと（箱の行ごと）なので SoftDelete は使わない（索引の deleted はいつも 0）。「削除済みを含む」を選んだときだけ、
//     本人のごみ箱の分を足す（OwnTrash）。本人のごみ箱は本人のデータなので、trash.item:readは要らない
//   - 下書きは本人だけ（下書きの一覧と同じく、社内メールを書く権限 mail.message:create も要る）
//   - 見る権限は、メールの行（大きな本文を持つ）を読まずに、見る人の箱の行の索引（ix_mail_box_search。マイグレーション 0041。
//     見る人ごとに行が 1 か所にまとまる）と、下書きの索引（ix_mail_message_drafts）だけで確かめる（IDOnly）。
//     多くのメールに当たる語でも、本文の行を 1 件ずつ読まない（同時に探しても、ページの読み込みで待たされない）
//   - 全員宛てのメールは、詳細の画面と同じく宛先の名前を並べない（索引にも入れない。「全員宛て（N 人）」だけ）
//   - 全員が自分の箱から完全に消した送信済みのメールは、索引から外す（本文と添付の実体を消すのは毎日の片付け）
//   - 担当者の欄は差出人（部署は差出人の部署）、相手先の欄は宛先
func init() {
	Register(Kind{
		Name: "mail_message", Label: "社内メール", Table: "mail_message", Alias: "mm", Order: 325,
		Modules: []string{modules.Mail}, Perms: []string{rbac.PermMailRead}, OwnTrash: true, IDOnly: true,
		Visible: visibleMail, Unread: unreadMail, VisibleIDs: visibleMailIDs, Build: buildMail, Adjust: adjustMail,
		// 差出人・宛先の名前（表示名）が変わったら積み直す（全員宛ては宛先の名前を入れていないので除く）
		Refs: []Ref{{"app_user", `SELECT id FROM mail_message WHERE sender_id IN (SELECT value FROM json_each(?))
            UNION SELECT r.message_id FROM mail_recipient r JOIN mail_message m ON m.id = r.message_id
            WHERE m.to_all = 0 AND r.user_id IN (SELECT value FROM json_each(?))`}},
		Statuses: options(mapLabel(mailStatusLabels), "sent", "draft"),
		Facets:   []string{facetDept, facetStaff, facetDate, facetStatus, facetCreator, facetAttach, facetUnread},
	})
}

// mailStatusLabels は、状態の絞り込みの名前（送信済みには、受け取ったメールも入る）。
var mailStatusLabels = map[string]string{"sent": "送信済み・受信", "draft": "下書き"}

// mailDeletedName は、見つからない（消えた）差出人の名前の代わり（社内メールの画面と同じ言い方。索引には入れない）。
const mailDeletedName = "（削除された利用者）"

// visibleMail は、社内メールの一覧と同じ条件（本人の箱の行〈完全に消していない〉があるメールと、本人の下書き）。
// ごみ箱の行は「削除済みを含む」を選んだときだけ。見る人の権限の強さ（管理・監査）では広げない。
// 箱の行は送ったときにだけ作られる（下書きには無い）ので、箱の行があることが「送ったメールで、見る人が差出人か宛先」を表す
// （社内メールの一覧〈mail.Service.List〉と同じ決まり）。条件は mm.id だけで書く（IDOnly）。
func visibleMail(env *Env) (Pred, error) {
	uid := env.p.UserID
	box := "mb.user_id = ? AND mb.message_id = mm.id AND mb.purged_at IS NULL"
	if !env.IncludeDeleted() {
		box += " AND mb.trashed_at IS NULL"
	}
	w := "EXISTS (SELECT 1 FROM mail_box mb INDEXED BY ix_mail_box_search WHERE " + box + ")"
	args := []any{uid}
	if env.can(rbac.PermMailCreate) {
		w += " OR mm.id IN (SELECT d.id FROM mail_message d WHERE d.sender_id = ? AND d.status = 'draft')"
		args = append(args, uid)
	}
	return Pred{Where: "(" + w + ")", Args: args}, nil
}

// unreadMail は、見る人の受信の行が未読のもの（社内メールの一覧の「未読」と同じ印）。
func unreadMail(env *Env) (Pred, error) {
	return Pred{Where: `EXISTS (SELECT 1 FROM mail_box ub INDEXED BY ix_mail_box_search WHERE ub.user_id = ? AND ub.message_id = mm.id
        AND ub.purged_at IS NULL AND ub.role = 'recipient' AND ub.is_unread = 1)`, Args: []any{env.p.UserID}}, nil
}

// visibleMailIDs は、visibleMail（unread なら unreadMail も）と同じ決まりで、見る人が見てよい社内メールの ID を返す問い合わせ
// （Kind.VisibleIDs。多くのメールに当たる語で、候補を 1 件ずつ確かめる代わりに使う）。見る人の箱の行の索引を、見る人の分だけ順に読む。
// 箱の行（ごみ箱は「削除済みを含む」のときだけ）と本人の下書き（mail.message:create があるとき）を合わせ、未読で絞るときは、
// 本人の受信の行が未読のものと重ねる（visibleMail と unreadMail は別の行を見ることがある〈自分宛て〉ので、1 つの行の条件にまとめない）。
func visibleMailIDs(env *Env, unread bool) (IDSetQuery, error) {
	uid := env.p.UserID
	q := "SELECT mb.message_id AS id FROM mail_box mb INDEXED BY ix_mail_box_search WHERE mb.user_id = ? AND mb.purged_at IS NULL"
	if !env.IncludeDeleted() {
		q += " AND mb.trashed_at IS NULL"
	}
	args := []any{uid}
	if env.can(rbac.PermMailCreate) {
		q += " UNION SELECT d.id FROM mail_message d WHERE d.sender_id = ? AND d.status = 'draft'"
		args = append(args, uid)
	}
	if unread {
		q = "SELECT id FROM (" + q + `) INTERSECT SELECT ub.message_id FROM mail_box ub INDEXED BY ix_mail_box_search
            WHERE ub.user_id = ? AND ub.purged_at IS NULL AND ub.role = 'recipient' AND ub.is_unread = 1`
		args = append(args, uid)
	}
	return IDSetQuery{SQL: q, Args: args}, nil
}

// adjustMail は、見る人の箱の行に合わせて状態の表示を直す（受け取ったメールは「受信」、本人のごみ箱の中は「（ごみ箱）」）。
// 状態の値（sent・draft）は変えない（絞り込みは、メールの状態で行う）。
func adjustMail(env *Env, d *Doc) {
	if d.Status != "sent" || env.p == nil {
		return
	}
	var role string
	var trashed bool
	if err := env.q.QueryRowContext(env.ctx, `SELECT role, trashed_at IS NOT NULL FROM mail_box
        WHERE message_id = ? AND user_id = ? AND purged_at IS NULL`, d.ID, env.p.UserID).Scan(&role, &trashed); err != nil {
		return
	}
	d.StatusLabel = "送信済み"
	if role == "recipient" {
		d.StatusLabel = "受信"
	}
	if trashed {
		d.StatusLabel += "（ごみ箱）"
	}
}

// mailExtra は、索引に入れる項目を作るときの補助（宛先の読み方）。
type mailExtra struct {
	toAll bool
	count int
}

// buildMail は、社内メールを索引に入れる形にする（件名・本文・差出人・宛先・添付のファイル名。添付の中身は入れない）。
func buildMail(ctx context.Context, q store.Queryer, sel Selector) ([]*Doc, error) {
	extra := map[int64]mailExtra{}
	docs, err := selectDocs(ctx, q, `SELECT mm.id, mm.status, mm.subject, mm.body, mm.sender_id, COALESCE(su.display_name, ''),
        se.id, se.department_id, COALESCE(sd.name, ''), mm.to_all, mm.recipient_count, COALESCE(mm.sent_at, ''), mm.updated_at,
        mm.purging = 0 AND (mm.status = 'draft'
            OR EXISTS (SELECT 1 FROM mail_box lb WHERE lb.message_id = mm.id AND lb.purged_at IS NULL))
      FROM mail_message mm
      LEFT JOIN app_user su ON su.id = mm.sender_id
      LEFT JOIN employee se ON se.id = su.employee_id AND se.deleted_at IS NULL
      LEFT JOIN department sd ON sd.id = se.department_id
      WHERE {SEL}`, "mm", sel, func(sc scanner) (*Doc, error) {
		d := &Doc{Kind: "mail_message"}
		var status, subject, body, sender, sentAt, updatedAt string
		var senderID int64
		var emp, dept sql.NullInt64
		var toAll, alive bool
		var count int
		if err := sc.Scan(&d.ID, &status, &subject, &body, &senderID, &sender, &emp, &dept, &d.Department, &toAll, &count,
			&sentAt, &updatedAt, &alive); err != nil {
			return nil, err
		}
		// 全員が自分の箱から完全に消した送信済みのメール（と、実体を消している途中のもの）は、索引から外す
		d.Skip = !alive
		d.Title = subject
		if strings.TrimSpace(subject) == "" {
			d.Title = "（件名なし）"
		}
		d.Status, d.StatusLabel = status, mapLabel(mailStatusLabels)(status)
		d.CreatorID, d.StaffID, d.DeptID = i64p(senderID), nid(emp), nid(dept)
		d.Staff = sender
		if d.Staff == "" {
			d.Staff = mailDeletedName
		}
		if status == "sent" && sentAt != "" {
			d.UpdatedAt = sentAt
			d.Link = linkf("/mail/messages/%d", d.ID)
		} else {
			d.UpdatedAt = updatedAt
			d.Link = linkf("/mail/compose?draft=%d", d.ID)
		}
		d.Date = jstDate(d.UpdatedAt)
		d.add("件名", subject)
		d.add("本文", body)
		d.add("差出人", sender)
		extra[d.ID] = mailExtra{toAll: toAll, count: count}
		return d, nil
	})
	if err != nil || len(docs) == 0 {
		return docs, err
	}
	var live, named []int64
	for _, d := range docs {
		if d.Skip {
			continue
		}
		live = append(live, d.ID)
		if !extra[d.ID].toAll {
			named = append(named, d.ID)
		}
	}
	names, err := children(ctx, q, `SELECT r.message_id, u.display_name FROM mail_recipient r LEFT JOIN app_user u ON u.id = r.user_id
        WHERE r.message_id IN (SELECT value FROM json_each(?)) ORDER BY r.message_id, r.sort_order, r.user_id`, named, 1)
	if err != nil {
		return nil, err
	}
	files, err := children(ctx, q, `SELECT message_id, file_name FROM mail_attachment
        WHERE message_id IN (SELECT value FROM json_each(?)) ORDER BY message_id, id`, live, 1)
	if err != nil {
		return nil, err
	}
	for _, d := range docs {
		if d.Skip {
			continue
		}
		if x := extra[d.ID]; x.toAll {
			d.Counterparty = "全員宛て"
			if x.count > 0 {
				d.Counterparty = fmt.Sprintf("全員宛て（%d 人）", x.count)
			}
			d.add("宛先", d.Counterparty)
		} else {
			d.Counterparty = recipientSummary(names[d.ID])
			d.add("宛先", joinRows(names[d.ID], nil))
		}
		d.HasAttach = len(files[d.ID]) > 0
		d.add("添付ファイル名", joinRows(files[d.ID], nil))
	}
	return docs, nil
}

// recipientSummary は、結果の「相手先」に出す宛先（初めの 3 人と、ほかの人数）。
func recipientSummary(rows [][]string) string {
	var shown []string
	for _, r := range rows {
		if len(shown) == 3 {
			break
		}
		if name := strings.TrimSpace(r[0]); name != "" {
			shown = append(shown, name)
		}
	}
	out := strings.Join(shown, "、")
	if rest := len(rows) - len(shown); rest > 0 && len(shown) > 0 {
		out += fmt.Sprintf(" ほか %d 人", rest)
	} else if rest > 0 {
		out = fmt.Sprintf("%d 人", rest)
	}
	return out
}
