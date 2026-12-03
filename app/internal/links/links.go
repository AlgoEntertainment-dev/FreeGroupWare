// Package links は「資料・リンク」のリンク集（会社でよく使う Web ページ）を担う。
//
// 安全上の要点
//   - URL は https と、必要な http だけ。javascript:・data:・file: などは断る。ID・パスワードを URL に入れさせない
//   - URL に秘密の情報（パスワード・アクセストークンなど）が入っていそうなときは、確かめてからでないと保存しない
//   - リンク先のログイン情報は保存しない（その項目を作らない）
//   - 見られるのは、全社向けか、対象部署に入っている人だけ（画面にも API にも返さない）。閲覧と管理は別の権限
package links

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"gyomu/app/internal/audit"
	"gyomu/app/internal/biz"
	"gyomu/app/internal/rbac"
	"gyomu/app/internal/store"
	"gyomu/app/internal/timeutil"
	"gyomu/app/internal/trash"
)

// Link はリンク 1 つ。
type Link struct {
	ID              int64    `json:"id"`
	CategoryID      *int64   `json:"category_id"`
	CategoryName    string   `json:"category_name"`
	Title           string   `json:"title"`
	URL             string   `json:"url"`
	Description     string   `json:"description"`
	TargetAll       bool     `json:"target_all"`
	DepartmentIDs   []int64  `json:"department_ids"`
	DepartmentNames []string `json:"department_names"`
	SortOrder       int      `json:"sort_order"`
	OpenNewTab      bool     `json:"open_new_tab"`
	Enabled         bool     `json:"enabled"`
	// Insecure は、暗号化されない接続（http）のリンク
	Insecure  bool   `json:"insecure"`
	Version   int    `json:"version"`
	UpdatedAt string `json:"updated_at"`
}

// Category はリンクの分類。
type Category struct {
	ID        int64  `json:"id"`
	Name      string `json:"name"`
	SortOrder int    `json:"sort_order"`
	Version   int    `json:"version"`
}

// Access は、ある利用者に見えるリンクの範囲と、管理できるか。
type Access struct {
	UserID int64
	// All は、対象部署にかかわらず、すべてのリンクが見える（閲覧・管理の範囲が全社）
	All bool
	// Reach は、対象部署として届く部署。Own は、リンクの対象部署に選べる部署
	Reach, Own []int64
	// CanManage は、リンクを登録・変更・削除できる（無効にしたリンクも見える）
	CanManage bool
	// ManageAll は、管理の範囲が全社（全社向けのリンクと分類を作れる）
	ManageAll bool
}

// ResolveAccess は、利用者の権限と部署から、見える範囲と管理できるかを求める。閲覧の権限が無ければ rbac.ErrForbidden。
func ResolveAccess(ctx context.Context, q store.Queryer, p *rbac.Principal) (Access, error) {
	a := Access{UserID: p.UserID, CanManage: p.Has(rbac.PermLinkManage)}
	if !p.Has(rbac.PermLinkRead) && !a.CanManage {
		return a, rbac.ErrForbidden
	}
	all, reach, own, err := p.TargetReach(ctx, q, rbac.PermLinkRead, rbac.PermLinkManage)
	if err != nil {
		return a, err
	}
	a.All, a.Reach = all, reach
	if a.CanManage {
		mAll, _, mOwn, err := p.TargetReach(ctx, q, rbac.PermLinkManage)
		if err != nil {
			return a, err
		}
		a.ManageAll, a.Own = mAll, mOwn
	} else {
		a.Own = own
	}
	return a, nil
}

func containsID(list []int64, id int64) bool {
	for _, v := range list {
		if v == id {
			return true
		}
	}
	return false
}

func placeholders(n int) string { return strings.TrimSuffix(strings.Repeat("?,", n), ",") }

func idArgs(ids []int64) []any {
	out := make([]any, len(ids))
	for i, v := range ids {
		out[i] = v
	}
	return out
}

// ---------------------------------------------------------------------------
// URL の確かめ
// ---------------------------------------------------------------------------

// ErrURL は、登録できない URL。
var ErrURL = errors.New("登録できない URL です")

// secretKeys は、URL の問い合わせの項目の名前のうち、秘密の情報らしいもの（小文字）。
var secretKeys = map[string]bool{
	"password": true, "passwd": true, "pwd": true, "pass": true, "pw": true, "passcode": true, "pin": true,
	"token": true, "access_token": true, "accesstoken": true, "refresh_token": true, "id_token": true, "auth": true,
	"authorization": true, "apikey": true, "api_key": true, "key": true, "secret": true, "client_secret": true,
	"session": true, "sessionid": true, "session_id": true, "sid": true, "jwt": true, "signature": true, "sig": true,
	"otp": true, "credential": true, "credentials": true,
}

// longRandom は、長いランダムな英数字（アクセストークンなどに見える値）。
var longRandom = regexp.MustCompile(`[A-Za-z0-9_\-]{32,}`)

// NormalizeURL は、リンクの URL を確かめて整える。登録できないものはエラー、確かめてほしいことは warnings で返す。
func NormalizeURL(raw string) (string, []string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", nil, fmt.Errorf("%w（URL を入力してください）", ErrURL)
	}
	if len(raw) > 2048 {
		return "", nil, fmt.Errorf("%w（URL は 2,048 文字までにしてください）", ErrURL)
	}
	for _, r := range raw {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return "", nil, fmt.Errorf("%w（URL に空白や改行を入れないでください）", ErrURL)
		}
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", nil, fmt.Errorf("%w（URL の形が正しくありません。例: https://www.example.jp/）", ErrURL)
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "https" && scheme != "http" {
		return "", nil, fmt.Errorf("%w（https:// か http:// で始まる Web ページだけを登録できます。javascript:・data:・file: などは登録できません）", ErrURL)
	}
	if u.Opaque != "" || u.Host == "" || strings.HasPrefix(u.Host, ".") || strings.ContainsAny(u.Host, "\\") {
		return "", nil, fmt.Errorf("%w（ホスト名がありません。例: https://www.example.jp/）", ErrURL)
	}
	if u.User != nil {
		return "", nil, fmt.Errorf("%w（URL に ID やパスワードを入れないでください。リンク先のログイン情報は、このアプリには保存しません）", ErrURL)
	}
	u.Scheme = scheme
	u.Host = strings.ToLower(u.Host)
	var warnings []string
	if scheme == "http" {
		warnings = append(warnings, "暗号化されない接続（http）です。できるだけ https のページを登録してください。")
	}
	secret := false
	for k, vals := range u.Query() {
		if secretKeys[strings.ToLower(k)] {
			secret = true
		}
		for _, v := range vals {
			if longRandom.MatchString(v) {
				secret = true
			}
		}
	}
	frag := strings.ToLower(u.Fragment)
	for _, k := range []string{"access_token=", "id_token=", "token=", "password=", "code="} {
		if strings.Contains(frag, k) {
			secret = true
		}
	}
	if longRandom.MatchString(u.EscapedPath()) {
		secret = true
	}
	if secret {
		warnings = append(warnings, "URL に ID・パスワード・アクセストークンなどの秘密の情報が含まれているかもしれません。含まれていれば、その部分を消してから登録してください（リンクは対象部署の全員に見えます）。")
	}
	return u.String(), warnings, nil
}

// WarningError は、URL について確かめてほしいことがあるため、まだ保存していないこと。
type WarningError struct{ Warnings []string }

func (e *WarningError) Error() string { return strings.Join(e.Warnings, " ") }

// ---------------------------------------------------------------------------
// 一覧・登録・変更・削除
// ---------------------------------------------------------------------------

// Service はリンク集を扱う。
type Service struct{ db *store.DB }

// NewService は Service を作る。
func NewService(db *store.DB) *Service { return &Service{db: db} }

// visibility は、利用者に見えるリンクの条件（l は link の別名）と引数。管理できない人には、無効のリンクを見せない。
func visibility(a Access) (string, []any) {
	var conds []string
	var args []any
	if !a.All {
		if len(a.Reach) == 0 {
			conds = append(conds, "l.target_all = 1")
		} else {
			conds = append(conds, "(l.target_all = 1 OR EXISTS (SELECT 1 FROM link_target t WHERE t.link_id = l.id AND t.department_id IN ("+
				placeholders(len(a.Reach))+")))")
			args = append(args, idArgs(a.Reach)...)
		}
	}
	if !a.CanManage {
		conds = append(conds, "l.enabled = 1")
	}
	if len(conds) == 0 {
		return "1=1", nil
	}
	return strings.Join(conds, " AND "), args
}

// VisibilityClause は、利用者に見えるリンクの条件（l は link の別名。削除済みの条件は含めない）と引数を返す。
// 一覧と同じ決まり（対象部署・無効のリンクは管理できる人だけ）。横断検索（internal/search）で使う。
func VisibilityClause(a Access) (string, []any) { return visibility(a) }

// List は、見られるリンク（分類・表示順の順）を返す。
func (s *Service) List(ctx context.Context, a Access) ([]Link, error) {
	return s.list(ctx, s.db.Read(), a, "", nil)
}

func (s *Service) list(ctx context.Context, q store.Queryer, a Access, cond string, args []any) ([]Link, error) {
	vis, vargs := visibility(a)
	sqlText := `SELECT l.id, l.category_id, IFNULL(c.name, ''), l.title, l.url, l.description, l.target_all, l.sort_order,
            l.open_new_tab, l.enabled, l.version, l.updated_at
        FROM link l LEFT JOIN link_category c ON c.id = l.category_id AND c.deleted_at IS NULL
        WHERE l.deleted_at IS NULL AND ` + vis
	all := append([]any{}, vargs...)
	if cond != "" {
		sqlText += " AND " + cond
		all = append(all, args...)
	}
	sqlText += ` ORDER BY IFNULL(c.sort_order, 999999), IFNULL(c.name, ''), l.sort_order, l.title, l.id`
	rows, err := q.QueryContext(ctx, sqlText, all...)
	if err != nil {
		return nil, fmt.Errorf("リンクを読めません: %w", err)
	}
	list := []Link{}
	for rows.Next() {
		var l Link
		var cat sql.NullInt64
		var targetAll, newTab, enabled int
		if err := rows.Scan(&l.ID, &cat, &l.CategoryName, &l.Title, &l.URL, &l.Description, &targetAll, &l.SortOrder,
			&newTab, &enabled, &l.Version, &l.UpdatedAt); err != nil {
			_ = rows.Close()
			return nil, err
		}
		if cat.Valid {
			v := cat.Int64
			l.CategoryID = &v
		}
		l.TargetAll, l.OpenNewTab, l.Enabled = targetAll == 1, newTab == 1, enabled == 1
		l.Insecure = strings.HasPrefix(l.URL, "http://")
		l.DepartmentIDs, l.DepartmentNames = []int64{}, []string{}
		list = append(list, l)
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	if len(list) == 0 {
		return list, nil
	}
	index := map[int64]int{}
	ids := make([]int64, len(list))
	for i, l := range list {
		index[l.ID], ids[i] = i, l.ID
	}
	trows, err := q.QueryContext(ctx, `SELECT t.link_id, t.department_id, IFNULL(dp.name, '') FROM link_target t
        LEFT JOIN department dp ON dp.id = t.department_id
        WHERE t.link_id IN (`+placeholders(len(ids))+`) ORDER BY dp.sort_order, dp.name, t.department_id`, idArgs(ids)...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = trows.Close() }()
	for trows.Next() {
		var linkID, deptID int64
		var name string
		if err := trows.Scan(&linkID, &deptID, &name); err != nil {
			return nil, err
		}
		i := index[linkID]
		list[i].DepartmentIDs = append(list[i].DepartmentIDs, deptID)
		list[i].DepartmentNames = append(list[i].DepartmentNames, name)
	}
	return list, trows.Err()
}

// Input はリンクの登録・変更の入力。
type Input struct {
	Title         string  `json:"title"`
	URL           string  `json:"url"`
	Description   string  `json:"description"`
	CategoryID    *int64  `json:"category_id"`
	TargetAll     bool    `json:"target_all"`
	DepartmentIDs []int64 `json:"department_ids"`
	SortOrder     int     `json:"sort_order"`
	OpenNewTab    bool    `json:"open_new_tab"`
	Enabled       bool    `json:"enabled"`
	// AcknowledgeWarnings は、URL について確かめてほしいこと（http・秘密の情報）を確かめたうえで保存すること
	AcknowledgeWarnings bool `json:"acknowledge_warnings"`
	Version             int  `json:"version"`
}

func hasControl(s string) bool {
	for _, r := range s {
		if unicode.IsControl(r) {
			return true
		}
	}
	return false
}

// check は入力を確かめて整える。
func (s *Service) check(ctx context.Context, q store.Queryer, a Access, in *Input) error {
	fields := map[string]string{}
	in.Title = strings.TrimSpace(in.Title)
	in.Description = strings.TrimSpace(in.Description)
	switch {
	case in.Title == "":
		fields["title"] = "表示名を入力してください。"
	case utf8.RuneCountInString(in.Title) > 100 || hasControl(in.Title):
		fields["title"] = "表示名は 100 文字までにしてください。"
	}
	if utf8.RuneCountInString(in.Description) > 500 || strings.ContainsFunc(in.Description, func(r rune) bool {
		return unicode.IsControl(r) && r != '\n' && r != '\r'
	}) {
		fields["description"] = "説明は 500 文字までにしてください。"
	}
	normalized, warnings, err := NormalizeURL(in.URL)
	if err != nil {
		fields["url"] = strings.TrimPrefix(err.Error(), ErrURL.Error())
		fields["url"] = strings.Trim(fields["url"], "（）")
	} else {
		in.URL = normalized
	}
	if in.CategoryID != nil {
		var n int
		if err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM link_category WHERE id = ? AND deleted_at IS NULL`, *in.CategoryID).Scan(&n); err != nil {
			return err
		}
		if n == 0 {
			fields["category_id"] = "分類が見つかりません。選び直してください。"
		}
	}
	if msg, err := checkTargets(ctx, q, a, &in.TargetAll, &in.DepartmentIDs); err != nil {
		return err
	} else if msg != "" {
		fields["department_ids"] = msg
	}
	if len(fields) > 0 {
		return biz.Invalid(fields)
	}
	if len(warnings) > 0 && !in.AcknowledgeWarnings {
		return &WarningError{Warnings: warnings}
	}
	return nil
}

func checkTargets(ctx context.Context, q store.Queryer, a Access, targetAll *bool, ids *[]int64) (string, error) {
	if *targetAll {
		if !a.ManageAll {
			return "全社向けのリンクを作れるのは、リンクの管理の範囲が全社の人だけです。対象の部署を選んでください。", nil
		}
		*ids = nil
		return "", nil
	}
	seen := map[int64]bool{}
	var out []int64
	for _, id := range *ids {
		if id > 0 && !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	*ids = out
	if len(out) == 0 {
		return "対象の部署を選ぶか、「全社」を選んでください。", nil
	}
	var n int
	if err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM department WHERE deleted_at IS NULL AND id IN (`+placeholders(len(out))+`)`,
		idArgs(out)...).Scan(&n); err != nil {
		return "", err
	}
	if n != len(out) {
		return "部署が見つかりません。選び直してください。", nil
	}
	if !a.ManageAll {
		for _, id := range out {
			if !containsID(a.Own, id) {
				return "選べるのは、あなたの部署（管理の範囲が「自部署と配下」なら配下の部署も）だけです。", nil
			}
		}
	}
	return "", nil
}

func writeTargets(ctx context.Context, tx *sql.Tx, id int64, deptIDs []int64) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM link_target WHERE link_id = ?`, id); err != nil {
		return err
	}
	for _, d := range deptIDs {
		if _, err := tx.ExecContext(ctx, `INSERT INTO link_target (link_id, department_id) VALUES (?, ?)`, id, d); err != nil {
			return err
		}
	}
	return nil
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func (s *Service) visibleLink(ctx context.Context, q store.Queryer, a Access, id int64) (*Link, error) {
	list, err := s.list(ctx, q, a, "l.id = ?", []any{id})
	if err != nil {
		return nil, err
	}
	if len(list) == 0 {
		return nil, store.ErrNotFound
	}
	return &list[0], nil
}

// ownLink は、そのリンクを管理できるか（管理の範囲が全社か、対象部署がすべて選べる部署）。
func ownLink(a Access, l *Link) bool {
	if a.ManageAll {
		return true
	}
	if l.TargetAll || len(l.DepartmentIDs) == 0 {
		return false
	}
	for _, id := range l.DepartmentIDs {
		if !containsID(a.Own, id) {
			return false
		}
	}
	return true
}

// Create はリンクを登録する。
func (s *Service) Create(ctx context.Context, a Access, actor biz.Actor, in Input) (int64, error) {
	if !a.CanManage {
		return 0, rbac.ErrForbidden
	}
	var id int64
	err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		if err := s.check(ctx, tx, a, &in); err != nil {
			return err
		}
		now := timeutil.NowString()
		res, err := tx.ExecContext(ctx, `INSERT INTO link (category_id, title, url, description, target_all, sort_order, open_new_tab, enabled,
            created_at, created_by, updated_at, updated_by) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			in.CategoryID, in.Title, in.URL, in.Description, boolInt(in.TargetAll), in.SortOrder, boolInt(in.OpenNewTab), boolInt(in.Enabled),
			now, a.UserID, now, a.UserID)
		if err != nil {
			return err
		}
		if id, err = res.LastInsertId(); err != nil {
			return err
		}
		if err := writeTargets(ctx, tx, id, in.DepartmentIDs); err != nil {
			return err
		}
		return audit.Write(ctx, tx, actor.Entry(audit.ActionCreate, "link", id, fmt.Sprintf("リンク「%s」を登録しました", in.Title),
			map[string]any{"url": in.URL, "target_all": in.TargetAll, "department_ids": in.DepartmentIDs, "enabled": in.Enabled}))
	})
	return id, err
}

// Update はリンクを変更する（ほかの人が先に変えていたら store.ErrConflict）。
func (s *Service) Update(ctx context.Context, a Access, actor biz.Actor, id int64, in Input) error {
	if !a.CanManage {
		return rbac.ErrForbidden
	}
	return s.db.Tx(ctx, func(tx *sql.Tx) error {
		cur, err := s.visibleLink(ctx, tx, a, id)
		if err != nil {
			return err
		}
		if !ownLink(a, cur) {
			return rbac.ErrForbidden
		}
		if err := s.check(ctx, tx, a, &in); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `UPDATE link SET category_id = ?, title = ?, url = ?, description = ?, target_all = ?, sort_order = ?,
            open_new_tab = ?, enabled = ?, updated_at = ?, updated_by = ?, version = version + 1
            WHERE id = ? AND deleted_at IS NULL AND version = ?`,
			in.CategoryID, in.Title, in.URL, in.Description, boolInt(in.TargetAll), in.SortOrder, boolInt(in.OpenNewTab), boolInt(in.Enabled),
			timeutil.NowString(), a.UserID, id, in.Version)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return store.ErrConflict
		}
		if err := writeTargets(ctx, tx, id, in.DepartmentIDs); err != nil {
			return err
		}
		return audit.Write(ctx, tx, actor.Entry(audit.ActionUpdate, "link", id, fmt.Sprintf("リンク「%s」を変更しました", in.Title),
			map[string]any{"before": map[string]any{"title": cur.Title, "url": cur.URL, "enabled": cur.Enabled},
				"after": map[string]any{"title": in.Title, "url": in.URL, "enabled": in.Enabled}}))
	})
}

// Delete はリンクを削除する。
func (s *Service) Delete(ctx context.Context, a Access, actor biz.Actor, id int64, version int) error {
	if !a.CanManage {
		return rbac.ErrForbidden
	}
	return s.db.Tx(ctx, func(tx *sql.Tx) error {
		cur, err := s.visibleLink(ctx, tx, a, id)
		if err != nil {
			return err
		}
		if !ownLink(a, cur) {
			return rbac.ErrForbidden
		}
		res, err := tx.ExecContext(ctx, `UPDATE link SET deleted_at = ?, updated_by = ?, version = version + 1
            WHERE id = ? AND deleted_at IS NULL AND version = ?`, timeutil.NowString(), a.UserID, id, version)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return store.ErrConflict
		}
		if err := trash.Record(ctx, tx, trash.Entry{Kind: trash.KindLink, RecordID: id, Label: cur.Title, Actor: actor}); err != nil {
			return err
		}
		return audit.Write(ctx, tx, actor.Entry(audit.ActionDelete, "link", id, fmt.Sprintf("リンク「%s」を削除しました（ごみ箱へ）", cur.Title),
			map[string]any{"url": cur.URL}))
	})
}

// Categories はリンクの分類の一覧（名前は全員に見せる）。
func (s *Service) Categories(ctx context.Context) ([]Category, error) {
	rows, err := s.db.Read().QueryContext(ctx, `SELECT id, name, sort_order, version FROM link_category WHERE deleted_at IS NULL ORDER BY sort_order, name, id`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	list := []Category{}
	for rows.Next() {
		var c Category
		if err := rows.Scan(&c.ID, &c.Name, &c.SortOrder, &c.Version); err != nil {
			return nil, err
		}
		list = append(list, c)
	}
	return list, rows.Err()
}

func checkCategoryName(name string) error {
	if name == "" {
		return biz.InvalidField("name", "分類の名前を入力してください。")
	}
	if utf8.RuneCountInString(name) > 50 || hasControl(name) {
		return biz.InvalidField("name", "分類の名前は 50 文字までにしてください。")
	}
	return nil
}

func categoryExists(name string) error {
	return biz.State("link_category_exists", fmt.Sprintf("「%s」という分類がすでにあります。", name), "別の名前にしてください。")
}

func isUnique(err error) bool {
	return err != nil && strings.Contains(err.Error(), "UNIQUE constraint failed")
}

// SaveCategory は分類を作る（id が 0）か、名前・並び順を変える。分類は全社で使うため、管理の範囲が全社の人だけ。
func (s *Service) SaveCategory(ctx context.Context, a Access, actor biz.Actor, id int64, name string, sortOrder, version int) (int64, error) {
	if !a.CanManage || !a.ManageAll {
		return 0, rbac.ErrForbidden
	}
	name = strings.TrimSpace(name)
	if err := checkCategoryName(name); err != nil {
		return 0, err
	}
	err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		now := timeutil.NowString()
		if id == 0 {
			res, err := tx.ExecContext(ctx, `INSERT INTO link_category (name, sort_order, created_at, created_by, updated_at, updated_by) VALUES (?, ?, ?, ?, ?, ?)`,
				name, sortOrder, now, a.UserID, now, a.UserID)
			if isUnique(err) {
				return categoryExists(name)
			}
			if err != nil {
				return err
			}
			if id, err = res.LastInsertId(); err != nil {
				return err
			}
			return audit.Write(ctx, tx, actor.Entry(audit.ActionCreate, "link_category", id, fmt.Sprintf("リンクの分類「%s」を作りました", name), nil))
		}
		res, err := tx.ExecContext(ctx, `UPDATE link_category SET name = ?, sort_order = ?, updated_at = ?, updated_by = ?, version = version + 1
            WHERE id = ? AND deleted_at IS NULL AND version = ?`, name, sortOrder, now, a.UserID, id, version)
		if isUnique(err) {
			return categoryExists(name)
		}
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return store.ErrConflict
		}
		return audit.Write(ctx, tx, actor.Entry(audit.ActionUpdate, "link_category", id, fmt.Sprintf("リンクの分類「%s」を変更しました", name), nil))
	})
	return id, err
}

// DeleteCategory は、使っていない分類を削除する。
func (s *Service) DeleteCategory(ctx context.Context, a Access, actor biz.Actor, id int64, version int) error {
	if !a.CanManage || !a.ManageAll {
		return rbac.ErrForbidden
	}
	return s.db.Tx(ctx, func(tx *sql.Tx) error {
		var name string
		if err := tx.QueryRowContext(ctx, `SELECT name FROM link_category WHERE id = ? AND deleted_at IS NULL`, id).Scan(&name); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return store.ErrNotFound
			}
			return err
		}
		var used int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM link WHERE category_id = ? AND deleted_at IS NULL`, id).Scan(&used); err != nil {
			return err
		}
		if used > 0 {
			return biz.State("link_category_in_use", fmt.Sprintf("分類「%s」は、リンク %d 件で使っています。", name, used), "先に、そのリンクの分類を変えてから削除してください。")
		}
		res, err := tx.ExecContext(ctx, `UPDATE link_category SET deleted_at = ?, updated_by = ?, version = version + 1 WHERE id = ? AND deleted_at IS NULL AND version = ?`,
			timeutil.NowString(), a.UserID, id, version)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return store.ErrConflict
		}
		if err := trash.Record(ctx, tx, trash.Entry{Kind: trash.KindLinkCategory, RecordID: id, Label: name, Actor: actor}); err != nil {
			return err
		}
		return audit.Write(ctx, tx, actor.Entry(audit.ActionDelete, "link_category", id, fmt.Sprintf("リンクの分類「%s」を削除しました（ごみ箱へ）", name), nil))
	})
}
