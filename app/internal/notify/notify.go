// Package notify はアプリ内通知（通知センター）を担う。
//
// 初期版は外部メール・SMS を送らず、アプリ内通知を完成させる方針
// （要件 6-20）。
package notify

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"

	"gyomu/app/internal/store"
	"gyomu/app/internal/timeutil"
)

// 重要度。
const (
	SeverityInfo     = "info"
	SeverityWarn     = "warn"
	SeverityCritical = "critical"
)

// 通知の種類。
const (
	KindApprovalRequested = "approval_requested"
	KindApprovalApproved  = "approval_approved"
	KindApprovalReturned  = "approval_returned"
	KindApprovalRejected  = "approval_rejected"
	KindApprovalWithdrawn = "approval_withdrawn"
	KindBackupSucceeded   = "backup_succeeded"
	KindBackupFailed      = "backup_failed"
	KindBackupDirProblem  = "backup_dir_problem"
	KindSystem            = "system"
)

// New は作成する通知。宛先は複数の指定方法を併用できる（重複は自動的に除かれる）。
type New struct {
	Kind         string
	Severity     string
	Title        string
	Body         string
	LinkPath     string
	SourceModule string
	SourceType   string
	SourceID     *int64
	CreatedBy    *int64
	ExpiresAt    string

	// Category は、お知らせの宛先の設定（internal/notifyrule）での種類（例: deadline.order_due）。
	// 空なら Kind（と SourceType）から決まる。
	Category string

	// 宛先の指定
	UserIDs       []int64
	RoleCodes     []string
	DepartmentIDs []int64

	// ExcludeUserIDs に含まれる利用者へは配らない（申請者本人への通知を抑えるなど）
	ExcludeUserIDs []int64
}

// ExtraRecipients は、お知らせの宛先の設定（internal/notifyrule）で追加された人を返す関数。
//
// 見る権限の無い人・無効なユーザー・使っていない機能は、この関数の側で除く。
type ExtraRecipients func(ctx context.Context, q store.Queryer, n New) ([]int64, error)

var (
	extraMu sync.RWMutex
	extra   ExtraRecipients
)

// SetExtraRecipients は、追加の宛先を調べる関数を登録する（notifyrule の init から呼ぶ）。
// 登録が無ければ、呼び出し側が指定した宛先（いつも届く人）だけに届く。
func SetExtraRecipients(fn ExtraRecipients) {
	extraMu.Lock()
	defer extraMu.Unlock()
	extra = fn
}

// Create は通知を作成し、宛先へ配る。
//
// 宛先が 1 人もいない場合は通知を作らず、0 を返す（空の通知を残さない）。
func Create(ctx context.Context, q store.Queryer, n New) (int64, error) {
	if n.Title == "" {
		return 0, fmt.Errorf("通知の件名が空です")
	}
	if n.Severity == "" {
		n.Severity = SeverityInfo
	}
	if n.Kind == "" {
		n.Kind = KindSystem
	}

	recipients, err := resolveRecipients(ctx, q, n)
	if err != nil {
		return 0, err
	}
	if len(recipients) == 0 {
		return 0, nil
	}

	res, err := q.ExecContext(ctx, `
        INSERT INTO notification
            (kind, severity, title, body, link_path, source_module, source_type, source_id, created_at, created_by, expires_at)
        VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		n.Kind, n.Severity, n.Title, n.Body, n.LinkPath,
		n.SourceModule, n.SourceType, n.SourceID,
		timeutil.NowString(), n.CreatedBy, nullIfEmpty(n.ExpiresAt))
	if err != nil {
		return 0, fmt.Errorf("通知を作成できません: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}

	for _, uid := range recipients {
		if _, err := q.ExecContext(ctx,
			`INSERT OR IGNORE INTO notification_recipient (notification_id, user_id) VALUES (?, ?)`,
			id, uid); err != nil {
			return 0, fmt.Errorf("通知の宛先を登録できません: %w", err)
		}
	}
	return id, nil
}

// resolveRecipients は宛先指定を実ユーザー ID の一覧へ展開する。
func resolveRecipients(ctx context.Context, q store.Queryer, n New) ([]int64, error) {
	set := map[int64]bool{}

	for _, id := range n.UserIDs {
		set[id] = true
	}

	if len(n.RoleCodes) > 0 {
		placeholders := make([]string, len(n.RoleCodes))
		args := make([]any, len(n.RoleCodes))
		for i, c := range n.RoleCodes {
			placeholders[i] = "?"
			args[i] = c
		}
		rows, err := q.QueryContext(ctx, `
            SELECT DISTINCT u.id
            FROM app_user u
            JOIN user_role ur ON ur.user_id = u.id
            JOIN role r ON r.id = ur.role_id AND r.deleted_at IS NULL
            WHERE u.is_active = 1 AND u.deleted_at IS NULL
              AND r.code IN (`+strings.Join(placeholders, ",")+`)`, args...)
		if err != nil {
			return nil, fmt.Errorf("役割から宛先を解決できません: %w", err)
		}
		if err := scanIDs(rows, set); err != nil {
			return nil, err
		}
	}

	if len(n.DepartmentIDs) > 0 {
		placeholders := make([]string, len(n.DepartmentIDs))
		args := make([]any, len(n.DepartmentIDs))
		for i, d := range n.DepartmentIDs {
			placeholders[i] = "?"
			args[i] = d
		}
		rows, err := q.QueryContext(ctx, `
            SELECT DISTINCT u.id
            FROM app_user u
            JOIN employee e ON e.id = u.employee_id AND e.deleted_at IS NULL
            WHERE u.is_active = 1 AND u.deleted_at IS NULL
              AND e.department_id IN (`+strings.Join(placeholders, ",")+`)`, args...)
		if err != nil {
			return nil, fmt.Errorf("部署から宛先を解決できません: %w", err)
		}
		if err := scanIDs(rows, set); err != nil {
			return nil, err
		}
	}

	// お知らせの宛先の設定で追加された人。調べられなくても、いつも届く人へのお知らせは止めない
	// （バックアップの失敗などを確実に届けるため）。
	extraMu.RLock()
	fn := extra
	extraMu.RUnlock()
	if fn != nil {
		ids, err := fn(ctx, q, n)
		if err != nil {
			slog.Warn("お知らせの追加の宛先を調べられませんでした（いつも届く人には届けます）", "kind", n.Kind, "error", err)
		}
		for _, id := range ids {
			set[id] = true
		}
	}

	for _, id := range n.ExcludeUserIDs {
		delete(set, id)
	}

	out := make([]int64, 0, len(set))
	for id := range set {
		out = append(out, id)
	}
	return out, nil
}

func scanIDs(rows interface {
	Next() bool
	Scan(...any) error
	Close() error
	Err() error
}, set map[int64]bool) error {
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return err
		}
		set[id] = true
	}
	return rows.Err()
}

// Item は利用者に見せる通知 1 件。
type Item struct {
	ID           int64  `json:"id"`
	Kind         string `json:"kind"`
	Severity     string `json:"severity"`
	Title        string `json:"title"`
	Body         string `json:"body"`
	LinkPath     string `json:"link_path"`
	SourceModule string `json:"source_module"`
	SourceType   string `json:"source_type"`
	SourceID     *int64 `json:"source_id"`
	CreatedAt    string `json:"created_at"`
	ReadAt       string `json:"read_at"`
	IsRead       bool   `json:"is_read"`
}

// Filter は、見る人に見せてよいお知らせの条件（SQL の式と引数。n は notification の別名）。
//
// 届けたあとで権限や会社で使う機能が変わることがあるため、お知らせを読むたびに、そのときの権限で作る
// （届けた時点の権限では決めない）。使えなくなった機能のお知らせは、一覧・未読の件数・ホームに出さない。
// 記録は消さないので、権限が戻れば、また見られる。ゼロ値は限らない（業務の内部・テスト用）。
type Filter struct {
	Clause string
	Args   []any
}

// and は、条件 where に f を足した条件と引数を返す。
func (f Filter) and(where string, args []any) (string, []any) {
	if f.Clause == "" {
		return where, args
	}
	return where + " AND (" + f.Clause + ")", append(args, f.Args...)
}

// ListVisible は利用者宛の通知のうち、見せてよいもの（f）を、指定の並べ替え（ゼロ値は新しい順）で返す。総件数も返す。
// 宛先（本人あて）・見せてよいもの・未読だけの条件は WHERE で先に絞り、並べ替えは LIMIT・OFFSET の前に SQL で行う。
func ListVisible(ctx context.Context, q store.Queryer, userID int64, f Filter, onlyUnread bool, spec SortSpec, limit, offset int) ([]Item, int, error) {
	where := `nr.user_id = ? AND nr.dismissed_at IS NULL
              AND (n.expires_at IS NULL OR n.expires_at > ?)`
	args := []any{userID, timeutil.NowString()}
	if onlyUnread {
		where += ` AND nr.read_at IS NULL`
	}
	where, args = f.and(where, args)

	var total int
	if err := q.QueryRowContext(ctx, `
        SELECT COUNT(*)
        FROM notification_recipient nr
        JOIN notification n ON n.id = nr.notification_id
        WHERE `+where, args...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("通知の件数を取得できません: %w", err)
	}

	if limit <= 0 || limit > 200 {
		limit = 50
	}
	if offset < 0 {
		offset = 0
	}

	rows, err := q.QueryContext(ctx, `
        SELECT n.id, n.kind, n.severity, n.title, n.body, n.link_path,
               n.source_module, n.source_type, n.source_id, n.created_at,
               COALESCE(nr.read_at, '')
        FROM notification_recipient nr
        JOIN notification n ON n.id = nr.notification_id
        WHERE `+where+`
        ORDER BY `+ListSort.OrderBy(spec)+`
        LIMIT ? OFFSET ?`, append(args, limit, offset)...)
	if err != nil {
		return nil, 0, fmt.Errorf("通知を取得できません: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var list []Item
	for rows.Next() {
		var it Item
		if err := rows.Scan(&it.ID, &it.Kind, &it.Severity, &it.Title, &it.Body, &it.LinkPath,
			&it.SourceModule, &it.SourceType, &it.SourceID, &it.CreatedAt, &it.ReadAt); err != nil {
			return nil, 0, err
		}
		it.IsRead = it.ReadAt != ""
		list = append(list, it)
	}
	return list, total, rows.Err()
}

// UnreadCount は未読件数を返す。
func UnreadCount(ctx context.Context, q store.Queryer, userID int64) (int, error) {
	return UnreadCountVisible(ctx, q, userID, Filter{})
}

// UnreadCountVisible は、見せてよいお知らせ（f）の未読件数を返す。
func UnreadCountVisible(ctx context.Context, q store.Queryer, userID int64, f Filter) (int, error) {
	where, args := f.and(`nr.user_id = ? AND nr.read_at IS NULL AND nr.dismissed_at IS NULL
          AND (n.expires_at IS NULL OR n.expires_at > ?)`, []any{userID, timeutil.NowString()})
	var n int
	err := q.QueryRowContext(ctx, `
        SELECT COUNT(*)
        FROM notification_recipient nr
        JOIN notification n ON n.id = nr.notification_id
        WHERE `+where, args...).Scan(&n)
	return n, err
}

// MarkRead は 1 件を既読にする。他人の通知は既読にできない。
func MarkRead(ctx context.Context, q store.Queryer, userID, notificationID int64) error {
	_, err := q.ExecContext(ctx,
		`UPDATE notification_recipient SET read_at = ?
         WHERE notification_id = ? AND user_id = ? AND read_at IS NULL`,
		timeutil.NowString(), notificationID, userID)
	return err
}

// MarkAllReadVisible は、利用者宛の未読のうち、見せてよいもの（f）をすべて既読にする
// （画面に出していないお知らせは、見ていないので既読にしない）。
func MarkAllReadVisible(ctx context.Context, q store.Queryer, userID int64, f Filter) (int64, error) {
	query := `UPDATE notification_recipient SET read_at = ? WHERE user_id = ? AND read_at IS NULL`
	args := []any{timeutil.NowString(), userID}
	if f.Clause != "" {
		query += ` AND notification_id IN (SELECT n.id FROM notification n WHERE ` + f.Clause + `)`
		args = append(args, f.Args...)
	}
	res, err := q.ExecContext(ctx, query, args...)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return n, nil
}

func nullIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}
