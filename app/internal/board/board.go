// Package board は社内掲示板（お知らせの投稿・既読・承認）を扱う。
//
// 原則
//   - 部署を指定したお知らせは、その部署と配下の部署の人に見せる（指定なしは全員）
//   - 承認を使う設定では、管理する人（board.post:manage）以外の投稿は承認後に公開する。
//     公開後に変更したときも、もう一度承認を受ける（承認済みの内容を黙って変えさせない）
//   - 公開したら、対象の人にアプリ内のお知らせを送る（外部へのメール送信はしない）
package board

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"gyomu/app/internal/approval"
	"gyomu/app/internal/audit"
	"gyomu/app/internal/biz"
	"gyomu/app/internal/notify"
	"gyomu/app/internal/rbac"
	"gyomu/app/internal/store"
	"gyomu/app/internal/timeutil"
	"gyomu/app/internal/trash"
)

// TargetPost は掲示板の投稿の承認対象（approval_target_type.code）。
const TargetPost = "board_post"

// StateError の種類。
const (
	CodeNotEditable  = "not_editable"
	CodeInvalidState = "invalid_state"
)

var categoryLabels = map[string]string{
	"info": "お知らせ", "hr": "人事・総務", "event": "行事", "safety": "安全・衛生", "other": "その他",
}

var statusLabels = map[string]string{
	"pending": "承認待ち", "published": "公開中", "returned": "差戻し", "rejected": "却下", "withdrawn": "取下げ",
}

// CategoryLabel は区分の表示名を返す。
func CategoryLabel(c string) string { return categoryLabels[c] }

// Service は掲示板の窓口。権限の確認は呼び出し側（HTTP 層）で行う。
type Service struct {
	db       *store.DB
	approval *approval.Engine
}

// NewService を作る。投稿の承認結果を反映する受け口も登録する。
func NewService(db *store.DB, engine *approval.Engine) *Service {
	registerHooks()
	return &Service{db: db, approval: engine}
}

// Viewer は掲示板を見る人。
type Viewer struct {
	UserID       int64
	DepartmentID *int64
	// Manager は、ほかの人の投稿の変更・削除・固定と、承認なしの公開ができる（board.post:manage）。
	Manager bool
}

// Post は投稿 1 件。
type Post struct {
	ID             int64  `json:"id"`
	Title          string `json:"title"`
	Body           string `json:"body"`
	Category       string `json:"category"`
	CategoryLabel  string `json:"category_label"`
	DepartmentID   *int64 `json:"department_id"`
	DepartmentName string `json:"department_name"`
	Pinned         bool   `json:"pinned"`
	Status         string `json:"status"`
	StatusLabel    string `json:"status_label"`
	PublishedAt    string `json:"published_at"`
	ExpiresOn      string `json:"expires_on"`
	Expired        bool   `json:"expired"`
	AuthorUserID   int64  `json:"author_user_id"`
	Author         string `json:"author"`
	CreatedAt      string `json:"created_at"`
	UpdatedAt      string `json:"updated_at"`
	Read           bool   `json:"read"`
	ReadCount      int    `json:"read_count"`
	CanEdit        bool   `json:"can_edit"`
	Version        int    `json:"version"`
}

// PostInput は投稿の入力。
type PostInput struct {
	ID           int64
	Title        string
	Body         string
	Category     string
	DepartmentID *int64
	Pinned       bool
	ExpiresOn    string
	Version      int
	// RequestKey は登録の送信の識別子（押し直しで二重に投稿しない。biz.LookupRequestKey）。
	RequestKey string
}

// Filter は一覧の条件。
type Filter struct {
	Category       string
	UnreadOnly     bool
	IncludeExpired bool
	Limit          int
	Offset         int
}

func today() string { return timeutil.Today(timeutil.JST) }

// ancestors は部署とその上位の部署の ID を返す（部署を指定したお知らせを、配下の人にも見せるため）。
func ancestors(ctx context.Context, q store.Queryer, deptID *int64) ([]int64, error) {
	if deptID == nil {
		return nil, nil
	}
	rows, err := q.QueryContext(ctx, `
        WITH RECURSIVE up(id, parent_id, depth) AS (
            SELECT id, parent_id, 0 FROM department WHERE id = ?
            UNION ALL
            SELECT d.id, d.parent_id, up.depth + 1 FROM department d JOIN up ON d.id = up.parent_id WHERE up.depth < 32
        )
        SELECT id FROM up`, *deptID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// VisibleSQL は、見る人が見てよい投稿の ID を選ぶ副問い合わせ（SELECT p.id FROM board_post p WHERE …）と引数を返す。
// 掲示板のお知らせを、読むときに絞るのに使う（掲示板の一覧と同じ決まり）。
func (v Viewer) VisibleSQL(ctx context.Context, q store.Queryer) (string, []any, error) {
	clause, args, err := v.visibleClause(ctx, q)
	if err != nil {
		return "", nil, err
	}
	return "SELECT p.id FROM board_post p WHERE " + clause, args, nil
}

// visibleClause は見る人が見てよい投稿の条件を返す。
func (v Viewer) visibleClause(ctx context.Context, q store.Queryer) (string, []any, error) {
	if v.Manager {
		return "p.deleted_at IS NULL", nil, nil
	}
	ids, err := ancestors(ctx, q, v.DepartmentID)
	if err != nil {
		return "", nil, err
	}
	cond := "p.department_id IS NULL"
	args := []any{}
	if len(ids) > 0 {
		ph := make([]string, len(ids))
		for i, id := range ids {
			ph[i] = "?"
			args = append(args, id)
		}
		cond = "(p.department_id IS NULL OR p.department_id IN (" + strings.Join(ph, ",") + "))"
	}
	clause := "p.deleted_at IS NULL AND ((p.status = 'published' AND " + cond + ") OR p.author_user_id = ?)"
	return clause, append(args, v.UserID), nil
}

const postColumns = `p.id, p.title, p.body, p.category, p.department_id, COALESCE(d.name, ''), p.pinned, p.status,
    COALESCE(p.published_at, ''), COALESCE(p.expires_on, ''), p.author_user_id, COALESCE(u.display_name, ''),
    p.created_at, p.updated_at, p.version,
    EXISTS (SELECT 1 FROM board_read r WHERE r.post_id = p.id AND r.user_id = ?),
    (SELECT COUNT(*) FROM board_read r WHERE r.post_id = p.id)`

const postFrom = ` FROM board_post p
    LEFT JOIN department d ON d.id = p.department_id
    LEFT JOIN app_user u ON u.id = p.author_user_id `

func (v Viewer) scanPost(sc interface{ Scan(...any) error }) (Post, error) {
	var p Post
	var dept sql.NullInt64
	var pinned, read int
	err := sc.Scan(&p.ID, &p.Title, &p.Body, &p.Category, &dept, &p.DepartmentName, &pinned, &p.Status,
		&p.PublishedAt, &p.ExpiresOn, &p.AuthorUserID, &p.Author, &p.CreatedAt, &p.UpdatedAt, &p.Version, &read, &p.ReadCount)
	if dept.Valid {
		d := dept.Int64
		p.DepartmentID = &d
	}
	p.Pinned, p.Read = pinned == 1, read == 1
	p.CategoryLabel = categoryLabels[p.Category]
	p.StatusLabel = statusLabels[p.Status]
	p.Expired = p.ExpiresOn != "" && p.ExpiresOn < today()
	p.CanEdit = v.Manager || p.AuthorUserID == v.UserID
	return p, err
}

// List は見てよい投稿を返す（固定したものを先に、新しい順）。
func (s *Service) List(ctx context.Context, v Viewer, f Filter) ([]Post, int, error) {
	q := s.db.Read()
	clause, args, err := v.visibleClause(ctx, q)
	if err != nil {
		return nil, 0, err
	}
	where := []string{clause}
	if f.Category != "" {
		where = append(where, "p.category = ?")
		args = append(args, f.Category)
	}
	if !f.IncludeExpired {
		where = append(where, "(p.expires_on IS NULL OR p.expires_on = '' OR p.expires_on >= ?)")
		args = append(args, today())
	}
	if f.UnreadOnly {
		where = append(where, "p.status = 'published' AND NOT EXISTS (SELECT 1 FROM board_read r WHERE r.post_id = p.id AND r.user_id = ?)")
		args = append(args, v.UserID)
	}
	cond := strings.Join(where, " AND ")
	var total int
	if err := q.QueryRowContext(ctx, `SELECT COUNT(*)`+postFrom+` WHERE `+cond, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	limit := f.Limit
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := q.QueryContext(ctx, `SELECT `+postColumns+postFrom+` WHERE `+cond+`
        ORDER BY p.pinned DESC, COALESCE(p.published_at, p.created_at) DESC, p.id DESC LIMIT ? OFFSET ?`,
		append(append([]any{v.UserID}, args...), limit, f.Offset)...)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = rows.Close() }()
	out := []Post{}
	for rows.Next() {
		p, err := v.scanPost(rows)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, p)
	}
	return out, total, rows.Err()
}

// UnreadCount は見る人の未読の件数（期限の過ぎたものを除く）。
func (s *Service) UnreadCount(ctx context.Context, v Viewer) (int, error) {
	_, total, err := s.List(ctx, v, Filter{UnreadOnly: true, Limit: 1})
	return total, err
}

// Get は投稿 1 件を返し、公開中なら既読にする。見てよい範囲の外なら見つからないとする。
func (s *Service) Get(ctx context.Context, v Viewer, id int64) (*Post, error) {
	q := s.db.Read()
	clause, args, err := v.visibleClause(ctx, q)
	if err != nil {
		return nil, err
	}
	p, err := v.scanPost(q.QueryRowContext(ctx, `SELECT `+postColumns+postFrom+` WHERE p.id = ? AND `+clause,
		append([]any{v.UserID, id}, args...)...))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, store.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if p.Status == "published" && !p.Read {
		if _, err := s.db.Write().ExecContext(ctx,
			`INSERT OR IGNORE INTO board_read (post_id, user_id, read_at) VALUES (?, ?, ?)`, id, v.UserID, timeutil.NowString()); err != nil {
			return nil, err
		}
		p.Read = true
		p.ReadCount++
	}
	return &p, nil
}

func (s *Service) approvalRequired(ctx context.Context, v Viewer) bool {
	if v.Manager || s.approval == nil {
		return false
	}
	ok, err := s.approval.IsRequired(ctx, TargetPost)
	return err == nil && ok
}

func validate(ctx context.Context, q store.Queryer, in *PostInput) error {
	errs := map[string]string{}
	in.Title = strings.TrimSpace(in.Title)
	if in.Title == "" || len([]rune(in.Title)) > 100 {
		errs["title"] = "件名を 100 文字以内で入力してください。"
	}
	if len([]rune(in.Body)) > 10000 {
		errs["body"] = "本文は 10000 文字以内にしてください。"
	}
	if in.Category == "" {
		in.Category = "info"
	}
	if _, ok := categoryLabels[in.Category]; !ok {
		errs["category"] = "区分を選んでください。"
	}
	if in.ExpiresOn != "" {
		if _, err := time.Parse(timeutil.DateLayout, in.ExpiresOn); err != nil {
			errs["expires_on"] = "掲示の期限は日付で入力してください。"
		}
	}
	if in.DepartmentID != nil && *in.DepartmentID == 0 {
		in.DepartmentID = nil
	}
	if in.DepartmentID != nil {
		var n int
		if err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM department WHERE id = ? AND deleted_at IS NULL`, *in.DepartmentID).Scan(&n); err != nil {
			return err
		}
		if n == 0 {
			errs["department_id"] = "部署が見つかりません。選び直してください。"
		}
	}
	if len(errs) > 0 {
		return biz.Invalid(errs)
	}
	return nil
}

func nullIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func intOrNil(p *int64) any {
	if p == nil {
		return nil
	}
	return *p
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// SaveResult は投稿の保存の結果。
type SaveResult struct {
	ID      int64  `json:"id"`
	Pending bool   `json:"pending"`
	Message string `json:"message"`
}

// Save は投稿を作る・変更する。承認を使う設定では、管理する人以外の投稿は承認を申請する。
func (s *Service) Save(ctx context.Context, v Viewer, in PostInput, actor biz.Actor) (*SaveResult, error) {
	if err := validate(ctx, s.db.Read(), &in); err != nil {
		return nil, err
	}
	if !v.Manager {
		in.Pinned = false // 先頭に固定できるのは管理する人だけ
	}
	required := s.approvalRequired(ctx, v)
	res := &SaveResult{}
	replay := false
	err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		now := timeutil.NowString()
		status := "published"
		if required {
			status = "pending"
		}
		if in.ID == 0 {
			// 同じ送信の識別子で投稿済みなら、前の投稿を返す（押し直しで二重に投稿・申請しない）
			if rid, found, err := biz.LookupRequestKey(ctx, tx, in.RequestKey, "board_post", actor.UserID); err != nil {
				return err
			} else if found {
				replay, res.ID = true, rid
				var st string
				if err := tx.QueryRowContext(ctx, `SELECT status FROM board_post WHERE id = ?`, rid).Scan(&st); err != nil && !errors.Is(err, sql.ErrNoRows) {
					return err
				}
				res.Pending = st == "pending"
				return nil
			}
			var published any
			if status == "published" {
				published = now
			}
			r, err := tx.ExecContext(ctx, `
                INSERT INTO board_post (title, body, category, department_id, pinned, status, published_at, expires_on,
                    author_user_id, created_at, updated_at, updated_by)
                VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
				in.Title, in.Body, in.Category, intOrNil(in.DepartmentID), boolInt(in.Pinned), status, published,
				nullIfEmpty(in.ExpiresOn), actor.UserID, now, now, actor.UserID)
			if err != nil {
				return err
			}
			if res.ID, err = r.LastInsertId(); err != nil {
				return err
			}
			if err := biz.SaveRequestKey(ctx, tx, in.RequestKey, "board_post", res.ID, actor.UserID); err != nil {
				return err
			}
			if status == "published" {
				if err := announce(ctx, tx, res.ID); err != nil {
					return err
				}
			}
			return audit.Write(ctx, tx, actor.Entry(audit.ActionCreate, "board_post", res.ID, "掲示板に「"+in.Title+"」を投稿しました", nil))
		}
		cur, err := v.scanPost(tx.QueryRowContext(ctx, `SELECT `+postColumns+postFrom+` WHERE p.id = ? AND p.deleted_at IS NULL`, v.UserID, in.ID))
		if errors.Is(err, sql.ErrNoRows) {
			return store.ErrNotFound
		}
		if err != nil {
			return err
		}
		if !cur.CanEdit {
			return biz.State(CodeNotEditable, "この投稿は、投稿した人と管理する人だけが変更できます。", "投稿した人に連絡してください。")
		}
		if cur.Status == "pending" {
			return biz.State(CodeInvalidState, "承認待ちのため変更できません。", "申請を取り下げてから変更してください。")
		}
		if !required && cur.Status != "published" {
			status = "published"
		}
		published := nullIfEmpty(cur.PublishedAt)
		if status == "published" && cur.PublishedAt == "" {
			published = now
		}
		r, err := tx.ExecContext(ctx, `
            UPDATE board_post SET title = ?, body = ?, category = ?, department_id = ?, pinned = ?, status = ?,
                published_at = ?, expires_on = ?, updated_at = ?, updated_by = ?, version = version + 1
            WHERE id = ? AND deleted_at IS NULL AND version = ?`,
			in.Title, in.Body, in.Category, intOrNil(in.DepartmentID), boolInt(in.Pinned), status, published,
			nullIfEmpty(in.ExpiresOn), now, actor.UserID, in.ID, in.Version)
		if err != nil {
			return err
		}
		if n, _ := r.RowsAffected(); n == 0 {
			return store.ErrConflict
		}
		res.ID = in.ID
		if status == "published" && cur.Status != "published" {
			if err := announce(ctx, tx, in.ID); err != nil {
				return err
			}
		}
		return audit.Write(ctx, tx, actor.Entry(audit.ActionUpdate, "board_post", in.ID, "掲示板の「"+in.Title+"」を変更しました", nil))
	})
	if err != nil {
		return nil, err
	}
	if replay {
		// 押し直し: 前の送信で投稿（と申請）は済んでいる。もう一度申請しない
		res.Message = "掲示板に公開しました。"
		if res.Pending {
			res.Message = "掲示板への投稿を申請しました。承認されると公開されます。"
		}
		return res, nil
	}
	if !required {
		res.Message = "掲示板に公開しました。"
		return res, nil
	}
	if _, err := s.approval.Submit(ctx, approval.SubmitInput{
		TargetType: TargetPost, TargetID: res.ID, Title: "掲示板への投稿「" + in.Title + "」",
		RequesterUserID: actor.UserID, IP: actor.IP, UserAgent: actor.UserAgent, RequestID: actor.RequestID,
	}); err != nil {
		if in.ID == 0 {
			// 申請できなかった新しい投稿は消す（誰にも見えない承認待ちが残らないように）。
			// 送信の識別子の控えも消す（押し直したときに、消した投稿を「保存されていました」と返さないように）
			_, _ = s.db.Write().ExecContext(ctx, `DELETE FROM board_post WHERE id = ? AND status = 'pending'`, res.ID)
			_ = biz.DeleteRequestKey(ctx, s.db.Write(), in.RequestKey)
		} else {
			_, _ = s.db.Write().ExecContext(ctx, `UPDATE board_post SET status = 'returned' WHERE id = ? AND status = 'pending'`, res.ID)
		}
		return nil, err
	}
	res.Pending = true
	res.Message = "掲示板への投稿を申請しました。承認されると公開されます。"
	return res, nil
}

// Delete は投稿を削除する（記録は残す）。
func (s *Service) Delete(ctx context.Context, v Viewer, id int64, actor biz.Actor) error {
	return s.db.Tx(ctx, func(tx *sql.Tx) error {
		cur, err := v.scanPost(tx.QueryRowContext(ctx, `SELECT `+postColumns+postFrom+` WHERE p.id = ? AND p.deleted_at IS NULL`, v.UserID, id))
		if errors.Is(err, sql.ErrNoRows) {
			return store.ErrNotFound
		}
		if err != nil {
			return err
		}
		if !cur.CanEdit {
			return biz.State(CodeNotEditable, "この投稿は、投稿した人と管理する人だけが削除できます。", "投稿した人に連絡してください。")
		}
		if cur.Status == "pending" {
			return biz.State(CodeInvalidState, "承認待ちのため削除できません。", "申請を取り下げてから削除してください。")
		}
		if _, err := tx.ExecContext(ctx, `UPDATE board_post SET deleted_at = ?, updated_by = ? WHERE id = ?`, timeutil.NowString(), actor.UserID, id); err != nil {
			return err
		}
		if err := trash.Record(ctx, tx, trash.Entry{Kind: trash.KindBoardPost, RecordID: id, Label: cur.Title, Actor: actor}); err != nil {
			return err
		}
		return audit.Write(ctx, tx, actor.Entry(audit.ActionDelete, "board_post", id, "掲示板の「"+cur.Title+"」を削除しました（ごみ箱へ）", nil))
	})
}

// Reader は既読の状況 1 人分。
type Reader struct {
	Name       string `json:"name"`
	Department string `json:"department"`
	ReadAt     string `json:"read_at"`
}

// Readers は投稿の対象の人の既読の状況を返す（投稿した人と管理する人だけ）。
func (s *Service) Readers(ctx context.Context, v Viewer, id int64) ([]Reader, error) {
	p, err := s.peek(ctx, v, id)
	if err != nil {
		return nil, err
	}
	if !p.CanEdit {
		return nil, rbac.ErrForbidden
	}
	q := s.db.Read()
	targets, err := targetUsers(ctx, q, p.DepartmentID)
	if err != nil {
		return nil, err
	}
	out := []Reader{}
	for _, uid := range targets {
		var r Reader
		var readAt sql.NullString
		if err := q.QueryRowContext(ctx, `
            SELECT u.display_name, COALESCE(d.name, ''), br.read_at
            FROM app_user u
            LEFT JOIN employee e ON e.id = u.employee_id
            LEFT JOIN department d ON d.id = e.department_id
            LEFT JOIN board_read br ON br.post_id = ? AND br.user_id = u.id
            WHERE u.id = ?`, id, uid).Scan(&r.Name, &r.Department, &readAt); err != nil {
			return nil, err
		}
		r.ReadAt = readAt.String
		out = append(out, r)
	}
	return out, nil
}

// peek は既読にせずに投稿を読む。
func (s *Service) peek(ctx context.Context, v Viewer, id int64) (*Post, error) {
	q := s.db.Read()
	clause, args, err := v.visibleClause(ctx, q)
	if err != nil {
		return nil, err
	}
	p, err := v.scanPost(q.QueryRowContext(ctx, `SELECT `+postColumns+postFrom+` WHERE p.id = ? AND `+clause,
		append([]any{v.UserID, id}, args...)...))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, store.ErrNotFound
	}
	return &p, err
}

// targetUsers は投稿を届ける利用者（有効なユーザー）を返す。部署の指定があれば、その部署と配下の部署の人。
func targetUsers(ctx context.Context, q store.Queryer, deptID *int64) ([]int64, error) {
	query := `SELECT u.id FROM app_user u WHERE u.is_active = 1 AND u.deleted_at IS NULL ORDER BY u.id`
	var args []any
	if deptID != nil {
		ids, err := rbac.DescendantDepartmentIDs(ctx, q, *deptID)
		if err != nil {
			return nil, err
		}
		if len(ids) == 0 {
			return nil, nil
		}
		ph := make([]string, len(ids))
		for i, id := range ids {
			ph[i] = "?"
			args = append(args, id)
		}
		query = `SELECT u.id FROM app_user u JOIN employee e ON e.id = u.employee_id AND e.deleted_at IS NULL
            WHERE u.is_active = 1 AND u.deleted_at IS NULL AND e.department_id IN (` + strings.Join(ph, ",") + `) ORDER BY u.id`
	}
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// announce は公開した投稿を、対象の人にアプリ内のお知らせで知らせる（投稿した人は除く）。
func announce(ctx context.Context, tx *sql.Tx, id int64) error {
	var title, category string
	var dept sql.NullInt64
	var author int64
	var authorName string
	if err := tx.QueryRowContext(ctx, `
        SELECT p.title, p.category, p.department_id, p.author_user_id, COALESCE(u.display_name, '')
        FROM board_post p LEFT JOIN app_user u ON u.id = p.author_user_id WHERE p.id = ?`, id).
		Scan(&title, &category, &dept, &author, &authorName); err != nil {
		return err
	}
	var deptID *int64
	if dept.Valid {
		d := dept.Int64
		deptID = &d
	}
	users, err := targetUsers(ctx, tx, deptID)
	if err != nil {
		return err
	}
	sid := id
	_, err = notify.Create(ctx, tx, notify.New{
		Kind: "board_post", Severity: notify.SeverityInfo,
		Title:    "掲示板：" + title,
		Body:     fmt.Sprintf("%s（投稿: %s）", categoryLabels[category], authorName),
		LinkPath: fmt.Sprintf("/board/%d", id), SourceModule: "board", SourceType: "board_post", SourceID: &sid,
		CreatedBy: &author, UserIDs: users, ExcludeUserIDs: []int64{author},
	})
	return err
}

// registerHooks は投稿の承認結果を反映する受け口を登録する。
func registerHooks() {
	decide := func(status string) func(ctx context.Context, tx *sql.Tx, req *approval.Request) error {
		return func(ctx context.Context, tx *sql.Tx, req *approval.Request) error {
			_, err := tx.ExecContext(ctx, `UPDATE board_post SET status = ?, version = version + 1 WHERE id = ? AND status = 'pending'`,
				status, req.TargetID)
			return err
		}
	}
	approval.RegisterHook(TargetPost, approval.Hook{
		OnSubmitted: func(ctx context.Context, tx *sql.Tx, req *approval.Request) error {
			res, err := tx.ExecContext(ctx, `
                UPDATE board_post SET status = 'pending' WHERE id = ? AND deleted_at IS NULL AND status IN ('pending', 'returned', 'withdrawn')`,
				req.TargetID)
			if err != nil {
				return err
			}
			if n, _ := res.RowsAffected(); n == 0 {
				return biz.State(CodeInvalidState, "この投稿は、もう申請できません。", "掲示板の画面から投稿し直してください。")
			}
			return nil
		},
		OnApproved: func(ctx context.Context, tx *sql.Tx, req *approval.Request) error {
			now := timeutil.NowString()
			res, err := tx.ExecContext(ctx, `
                UPDATE board_post SET status = 'published', published_at = COALESCE(published_at, ?), version = version + 1
                WHERE id = ? AND status = 'pending'`, now, req.TargetID)
			if err != nil {
				return err
			}
			if n, _ := res.RowsAffected(); n == 0 {
				return biz.State(CodeInvalidState, "この投稿は、承認できる状態ではありません。", "画面を再読み込みしてください。")
			}
			return announce(ctx, tx, req.TargetID)
		},
		OnReturned:  decide("returned"),
		OnRejected:  decide("rejected"),
		OnWithdrawn: decide("withdrawn"),
	})
}
