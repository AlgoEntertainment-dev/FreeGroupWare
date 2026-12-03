package documents

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"gyomu/app/internal/audit"
	"gyomu/app/internal/biz"
	"gyomu/app/internal/filescan"
	"gyomu/app/internal/rbac"
	"gyomu/app/internal/store"
	"gyomu/app/internal/timeutil"
	"gyomu/app/internal/trash"
)

// Service は共有資料の登録・変更・版・フォルダ・資料の種類を扱う。
type Service struct {
	db    *store.DB
	files *Files
}

// NewService は Service を作る。
func NewService(db *store.DB, files *Files) *Service { return &Service{db: db, files: files} }

// Files はファイルの実体の置き場を返す。
func (s *Service) Files() *Files { return s.files }

// requestKeyType は、資料の登録の送信の識別子の種類（押し直しで二重に登録しない）。
const requestKeyType = "document"

// ---------------------------------------------------------------------------
// 見られる範囲とできる操作
// ---------------------------------------------------------------------------

// Access は、ある利用者に見える資料の範囲と、できる操作。
type Access struct {
	UserID int64
	// All は、対象部署にかかわらず、すべての部署の資料が見える（閲覧の範囲が全社か、すべての部署の資料の管理）
	All bool
	// Reach は、対象部署として届く部署（自分の部署と上の部署。閲覧の範囲が「自部署と配下」なら配下も）
	Reach []int64
	// Own は、資料・フォルダの対象部署に選べる部署（All ならどの部署も）
	Own []int64

	CanCreate, CanUpdate, CanReplace, CanFolder, CanDelete, CanRestore, ManageAll bool
}

// ResolveAccess は、利用者の権限と部署から、見える範囲とできる操作を求める。閲覧の権限が無ければ rbac.ErrForbidden。
func ResolveAccess(ctx context.Context, q store.Queryer, p *rbac.Principal) (Access, error) {
	a := Access{
		UserID:    p.UserID,
		CanCreate: p.Has(rbac.PermDocumentCreate), CanUpdate: p.Has(rbac.PermDocumentUpdate),
		CanReplace: p.Has(rbac.PermDocumentVersionCreate), CanFolder: p.Has(rbac.PermDocumentFolderManage),
		CanDelete: p.Has(rbac.PermDocumentDelete), CanRestore: p.Has(rbac.PermDocumentRestore),
		ManageAll: p.Has(rbac.PermDocumentManageAll),
	}
	if !p.Has(rbac.PermDocumentRead) {
		return a, rbac.ErrForbidden
	}
	all, reach, own, err := p.TargetReach(ctx, q, rbac.PermDocumentRead)
	if err != nil {
		return a, err
	}
	a.All, a.Reach, a.Own = all || a.ManageAll, reach, own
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

func placeholders(n int) string {
	return strings.TrimSuffix(strings.Repeat("?,", n), ",")
}

func idArgs(ids []int64) []any {
	out := make([]any, len(ids))
	for i, v := range ids {
		out[i] = v
	}
	return out
}

// ---------------------------------------------------------------------------
// フォルダ
// ---------------------------------------------------------------------------

// Folder はフォルダ 1 つ。
type Folder struct {
	ID             int64  `json:"id"`
	ParentID       *int64 `json:"parent_id"`
	Name           string `json:"name"`
	DepartmentID   *int64 `json:"department_id"`
	DepartmentName string `json:"department_name"`
	SortOrder      int    `json:"sort_order"`
	Version        int    `json:"version"`
	// DocumentCount は、このフォルダに直接入っている、見られる資料の数
	DocumentCount int `json:"document_count"`
}

func (s *Service) allFolders(ctx context.Context, q store.Queryer) ([]Folder, error) {
	rows, err := q.QueryContext(ctx, `
        SELECT f.id, f.parent_id, f.name, f.department_id, IFNULL(dp.name, ''), f.sort_order, f.version
        FROM document_folder f
        LEFT JOIN department dp ON dp.id = f.department_id
        WHERE f.deleted_at IS NULL
        ORDER BY f.sort_order, f.name, f.id`)
	if err != nil {
		return nil, fmt.Errorf("フォルダを読めません: %w", err)
	}
	defer func() { _ = rows.Close() }()
	list := []Folder{}
	for rows.Next() {
		var f Folder
		var parent, dept sql.NullInt64
		if err := rows.Scan(&f.ID, &parent, &f.Name, &dept, &f.DepartmentName, &f.SortOrder, &f.Version); err != nil {
			return nil, err
		}
		if parent.Valid {
			v := parent.Int64
			f.ParentID = &v
		}
		if dept.Valid {
			v := dept.Int64
			f.DepartmentID = &v
		}
		list = append(list, f)
	}
	return list, rows.Err()
}

// visibleFolderIDs は、見られるフォルダ（全社のフォルダと、届く部署のフォルダ。上のフォルダも見られるもの）の ID の集合。
func visibleFolderIDs(folders []Folder, a Access) map[int64]bool {
	byID := make(map[int64]Folder, len(folders))
	for _, f := range folders {
		byID[f.ID] = f
	}
	memo := map[int64]bool{}
	var visible func(id int64, depth int) bool
	visible = func(id int64, depth int) bool {
		if v, ok := memo[id]; ok {
			return v
		}
		f, ok := byID[id]
		if !ok || depth > 64 {
			return false
		}
		v := a.All || f.DepartmentID == nil || containsID(a.Reach, *f.DepartmentID)
		if v && f.ParentID != nil {
			v = visible(*f.ParentID, depth+1)
		}
		memo[id] = v
		return v
	}
	out := map[int64]bool{}
	for _, f := range folders {
		if visible(f.ID, 0) {
			out[f.ID] = true
		}
	}
	return out
}

// ---------------------------------------------------------------------------
// 資料
// ---------------------------------------------------------------------------

// Document は資料 1 つ（いまの版のファイルの情報つき）。
type Document struct {
	ID              int64         `json:"id"`
	FolderID        *int64        `json:"folder_id"`
	FolderName      string        `json:"folder_name"`
	CategoryID      *int64        `json:"category_id"`
	CategoryName    string        `json:"category_name"`
	Title           string        `json:"title"`
	Description     string        `json:"description"`
	TargetAll       bool          `json:"target_all"`
	DepartmentIDs   []int64       `json:"department_ids"`
	DepartmentNames []string      `json:"department_names"`
	Tags            []string      `json:"tags"`
	CurrentVersion  int           `json:"current_version"`
	Status          string        `json:"status"`
	Origin          string        `json:"origin"`
	FileName        string        `json:"file_name"`
	Ext             string        `json:"ext"`
	Format          string        `json:"format"`
	FormatLabel     string        `json:"format_label"`
	Preview         bool          `json:"preview"`
	SizeBytes       int64         `json:"size_bytes"`
	SHA256          string        `json:"sha256"`
	CreatedAt       string        `json:"created_at"`
	CreatedByName   string        `json:"created_by_name"`
	UpdatedAt       string        `json:"updated_at"`
	UpdatedByName   string        `json:"updated_by_name"`
	Version         int           `json:"version"`
	Versions        []VersionInfo `json:"versions,omitempty"`
}

// VersionInfo は版 1 つ。
type VersionInfo struct {
	No            int    `json:"no"`
	OriginalName  string `json:"original_name"`
	Ext           string `json:"ext"`
	Format        string `json:"format"`
	FormatLabel   string `json:"format_label"`
	Preview       bool   `json:"preview"`
	SizeBytes     int64  `json:"size_bytes"`
	SHA256        string `json:"sha256"`
	Note          string `json:"note"`
	RestoredFrom  *int   `json:"restored_from"`
	CreatedAt     string `json:"created_at"`
	CreatedByName string `json:"created_by_name"`
	Current       bool   `json:"current"`

	storedName  string
	contentType string
}

// StoredName は保存名（ファイルを開くとき、サービスの中でだけ使う）。
func (v VersionInfo) StoredName() string { return v.storedName }

// ContentType は、確かめた形式の Content-Type。
func (v VersionInfo) ContentType() string { return v.contentType }

// visibility は、利用者に見える資料の条件（d は document の別名）と引数。
func (s *Service) visibility(ctx context.Context, q store.Queryer, a Access) (string, []any, error) {
	var conds []string
	var args []any
	if !a.All {
		folders, err := s.allFolders(ctx, q)
		if err != nil {
			return "", nil, err
		}
		vis := visibleFolderIDs(folders, a)
		ids := make([]int64, 0, len(vis))
		for id := range vis {
			ids = append(ids, id)
		}
		sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
		if len(ids) == 0 {
			conds = append(conds, "d.folder_id IS NULL")
		} else {
			conds = append(conds, "(d.folder_id IS NULL OR d.folder_id IN ("+placeholders(len(ids))+"))")
			args = append(args, idArgs(ids)...)
		}
		if len(a.Reach) == 0 {
			conds = append(conds, "d.target_all = 1")
		} else {
			conds = append(conds, "(d.target_all = 1 OR EXISTS (SELECT 1 FROM document_target t WHERE t.document_id = d.id AND t.department_id IN ("+
				placeholders(len(a.Reach))+")))")
			args = append(args, idArgs(a.Reach)...)
		}
	}
	// AI が作った下書きは、人が確かめて正式な資料にできる人（情報を変えられる人）にだけ見せる
	if !a.CanUpdate && !a.ManageAll {
		conds = append(conds, "d.status = 'published'")
	}
	if len(conds) == 0 {
		return "1=1", nil, nil
	}
	return strings.Join(conds, " AND "), args, nil
}

// VisibilityClause は、利用者に見える資料の条件（d は document の別名。削除済みの条件は含めない）と引数を返す。
// 一覧・詳細と同じ決まり（対象部署・部署のフォルダ・AI の下書き）。横断検索（internal/search）で使う。
func VisibilityClause(ctx context.Context, q store.Queryer, a Access) (string, []any, error) {
	return (&Service{}).visibility(ctx, q, a)
}

const docColumns = `
    d.id, d.folder_id, IFNULL(fo.name, ''), d.category_id, IFNULL(c.name, ''), d.title, d.description, d.target_all,
    d.current_version, d.status, d.origin, v.original_name, v.ext, v.format, v.size_bytes, v.sha256,
    d.created_at, IFNULL(cu.display_name, ''), d.updated_at, IFNULL(uu.display_name, ''), d.version`

const docFrom = `
    FROM document d
    JOIN document_version v ON v.document_id = d.id AND v.version_no = d.current_version
    LEFT JOIN document_folder fo ON fo.id = d.folder_id
    LEFT JOIN document_category c ON c.id = d.category_id
    LEFT JOIN app_user cu ON cu.id = d.created_by
    LEFT JOIN app_user uu ON uu.id = d.updated_by`

func (s *Service) query(ctx context.Context, q store.Queryer, a Access, cond string, args []any, limit, offset int) ([]Document, error) {
	vis, vargs, err := s.visibility(ctx, q, a)
	if err != nil {
		return nil, err
	}
	sqlText := `SELECT` + docColumns + docFrom + ` WHERE d.deleted_at IS NULL AND ` + vis
	all := append([]any{}, vargs...)
	if cond != "" {
		sqlText += " AND " + cond
		all = append(all, args...)
	}
	sqlText += ` ORDER BY d.updated_at DESC, d.id DESC`
	if limit > 0 {
		sqlText += ` LIMIT ? OFFSET ?`
		all = append(all, limit, offset)
	}
	rows, err := q.QueryContext(ctx, sqlText, all...)
	if err != nil {
		return nil, fmt.Errorf("資料を読めません: %w", err)
	}
	defer func() { _ = rows.Close() }()
	list := []Document{}
	for rows.Next() {
		var d Document
		var folder, category sql.NullInt64
		var targetAll int
		if err := rows.Scan(&d.ID, &folder, &d.FolderName, &category, &d.CategoryName, &d.Title, &d.Description, &targetAll,
			&d.CurrentVersion, &d.Status, &d.Origin, &d.FileName, &d.Ext, &d.Format, &d.SizeBytes, &d.SHA256,
			&d.CreatedAt, &d.CreatedByName, &d.UpdatedAt, &d.UpdatedByName, &d.Version); err != nil {
			return nil, err
		}
		if folder.Valid {
			v := folder.Int64
			d.FolderID = &v
		}
		if category.Valid {
			v := category.Int64
			d.CategoryID = &v
		}
		d.TargetAll = targetAll == 1
		if f, ok := FormatByKey(d.Format); ok {
			d.FormatLabel, d.Preview = f.Label, f.Preview
		}
		d.DepartmentIDs, d.DepartmentNames, d.Tags = []int64{}, []string{}, []string{}
		list = append(list, d)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return list, s.fillTargetsAndTags(ctx, q, list)
}

func (s *Service) fillTargetsAndTags(ctx context.Context, q store.Queryer, list []Document) error {
	if len(list) == 0 {
		return nil
	}
	index := map[int64]int{}
	ids := make([]int64, len(list))
	for i, d := range list {
		index[d.ID], ids[i] = i, d.ID
	}
	rows, err := q.QueryContext(ctx, `SELECT t.document_id, t.department_id, IFNULL(dp.name, '')
        FROM document_target t LEFT JOIN department dp ON dp.id = t.department_id
        WHERE t.document_id IN (`+placeholders(len(ids))+`) ORDER BY dp.sort_order, dp.name, t.department_id`, idArgs(ids)...)
	if err != nil {
		return err
	}
	for rows.Next() {
		var docID, deptID int64
		var name string
		if err := rows.Scan(&docID, &deptID, &name); err != nil {
			_ = rows.Close()
			return err
		}
		i := index[docID]
		list[i].DepartmentIDs = append(list[i].DepartmentIDs, deptID)
		list[i].DepartmentNames = append(list[i].DepartmentNames, name)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	rows, err = q.QueryContext(ctx, `SELECT document_id, tag FROM document_tag WHERE document_id IN (`+placeholders(len(ids))+`) ORDER BY tag`, idArgs(ids)...)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var docID int64
		var tag string
		if err := rows.Scan(&docID, &tag); err != nil {
			return err
		}
		i := index[docID]
		list[i].Tags = append(list[i].Tags, tag)
	}
	return rows.Err()
}

// ListFilter は資料の一覧の絞り込み（部署・種類・フォルダ・タグ・名前での検索）。
type ListFilter struct {
	// Q は資料名・説明・タグに含まれる言葉
	Q string
	// FolderID はフォルダ（0 は指定なし）。Root はフォルダに入れていない資料だけ
	FolderID int64
	Root     bool
	// CategoryID は資料の種類（0 は指定なし）
	CategoryID int64
	// DepartmentID は対象部署（0 は指定なし）
	DepartmentID int64
	Tag          string
	Page         int
	PerPage      int
}

func escapeLike(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return r.Replace(s)
}

// List は、見られる資料の一覧（新しく変えた順）と件数を返す。見られないフォルダを指定したら store.ErrNotFound。
func (s *Service) List(ctx context.Context, a Access, f ListFilter) ([]Document, int, error) {
	q := s.db.Read()
	var conds []string
	var args []any
	if f.FolderID != 0 {
		ok, err := s.folderVisible(ctx, q, a, f.FolderID)
		if err != nil {
			return nil, 0, err
		}
		if !ok {
			return nil, 0, store.ErrNotFound
		}
		conds = append(conds, "d.folder_id = ?")
		args = append(args, f.FolderID)
	} else if f.Root {
		conds = append(conds, "d.folder_id IS NULL")
	}
	if f.CategoryID != 0 {
		conds = append(conds, "d.category_id = ?")
		args = append(args, f.CategoryID)
	}
	if f.DepartmentID != 0 {
		conds = append(conds, "EXISTS (SELECT 1 FROM document_target t2 WHERE t2.document_id = d.id AND t2.department_id = ?)")
		args = append(args, f.DepartmentID)
	}
	if tag := strings.TrimSpace(f.Tag); tag != "" {
		conds = append(conds, "EXISTS (SELECT 1 FROM document_tag g WHERE g.document_id = d.id AND g.tag = ?)")
		args = append(args, tag)
	}
	if kw := strings.TrimSpace(f.Q); kw != "" {
		like := "%" + escapeLike(kw) + "%"
		conds = append(conds, `(d.title LIKE ? ESCAPE '\' OR d.description LIKE ? ESCAPE '\' OR v.original_name LIKE ? ESCAPE '\'
            OR EXISTS (SELECT 1 FROM document_tag g2 WHERE g2.document_id = d.id AND g2.tag LIKE ? ESCAPE '\'))`)
		args = append(args, like, like, like, like)
	}
	cond := strings.Join(conds, " AND ")
	perPage := f.PerPage
	if perPage <= 0 || perPage > 200 {
		perPage = 50
	}
	page := f.Page
	if page <= 0 {
		page = 1
	}
	list, err := s.query(ctx, q, a, cond, args, perPage, (page-1)*perPage)
	if err != nil {
		return nil, 0, err
	}
	vis, vargs, err := s.visibility(ctx, q, a)
	if err != nil {
		return nil, 0, err
	}
	countSQL := `SELECT COUNT(*)` + docFrom + ` WHERE d.deleted_at IS NULL AND ` + vis
	countArgs := append([]any{}, vargs...)
	if cond != "" {
		countSQL += " AND " + cond
		countArgs = append(countArgs, args...)
	}
	var total int
	if err := q.QueryRowContext(ctx, countSQL, countArgs...).Scan(&total); err != nil {
		return nil, 0, err
	}
	return list, total, nil
}

// Get は、見られる資料 1 つを、版の一覧つきで返す。見られなければ store.ErrNotFound（有るかどうかも見せない）。
func (s *Service) Get(ctx context.Context, a Access, id int64) (*Document, error) {
	return s.get(ctx, s.db.Read(), a, id)
}

func (s *Service) get(ctx context.Context, q store.Queryer, a Access, id int64) (*Document, error) {
	list, err := s.query(ctx, q, a, "d.id = ?", []any{id}, 1, 0)
	if err != nil {
		return nil, err
	}
	if len(list) == 0 {
		return nil, store.ErrNotFound
	}
	d := &list[0]
	if d.Versions, err = s.versions(ctx, q, d.ID, d.CurrentVersion); err != nil {
		return nil, err
	}
	return d, nil
}

func (s *Service) versions(ctx context.Context, q store.Queryer, docID int64, current int) ([]VersionInfo, error) {
	rows, err := q.QueryContext(ctx, `
        SELECT v.version_no, v.original_name, v.stored_name, v.ext, v.format, v.content_type, v.size_bytes, v.sha256,
               v.note, v.restored_from, v.created_at, IFNULL(u.display_name, '')
        FROM document_version v LEFT JOIN app_user u ON u.id = v.created_by
        WHERE v.document_id = ? ORDER BY v.version_no DESC`, docID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	list := []VersionInfo{}
	for rows.Next() {
		var v VersionInfo
		var restored sql.NullInt64
		if err := rows.Scan(&v.No, &v.OriginalName, &v.storedName, &v.Ext, &v.Format, &v.contentType, &v.SizeBytes, &v.SHA256,
			&v.Note, &restored, &v.CreatedAt, &v.CreatedByName); err != nil {
			return nil, err
		}
		if restored.Valid {
			r := int(restored.Int64)
			v.RestoredFrom = &r
		}
		if f, ok := FormatByKey(v.Format); ok {
			v.FormatLabel, v.Preview = f.Label, f.Preview
		}
		v.Current = v.No == current
		list = append(list, v)
	}
	return list, rows.Err()
}

// VersionFile は、見られる資料の、ある版の情報を返す（ダウンロード・プレビュー用）。見られなければ store.ErrNotFound。
func (s *Service) VersionFile(ctx context.Context, a Access, id int64, no int) (*Document, VersionInfo, error) {
	d, err := s.Get(ctx, a, id)
	if err != nil {
		return nil, VersionInfo{}, err
	}
	for _, v := range d.Versions {
		if v.No == no {
			return d, v, nil
		}
	}
	return nil, VersionInfo{}, store.ErrNotFound
}

// ---------------------------------------------------------------------------
// 入力の確かめ
// ---------------------------------------------------------------------------

// Meta は、資料の情報（登録と変更の入力）。
type Meta struct {
	Title         string   `json:"title"`
	Description   string   `json:"description"`
	FolderID      *int64   `json:"folder_id"`
	CategoryID    *int64   `json:"category_id"`
	TargetAll     bool     `json:"target_all"`
	DepartmentIDs []int64  `json:"department_ids"`
	Tags          []string `json:"tags"`
}

func hasControl(s string) bool {
	for _, r := range s {
		if unicode.IsControl(r) && r != '\n' && r != '\r' && r != '\t' {
			return true
		}
	}
	return false
}

func checkTitle(title string) string {
	switch {
	case title == "":
		return "資料名を入力してください。"
	case utf8.RuneCountInString(title) > 200:
		return "資料名は 200 文字までにしてください。"
	case hasControl(title) || strings.ContainsAny(title, "\r\n\t"):
		return "資料名に使えない文字があります。"
	}
	return ""
}

// checkMeta は資料の情報を確かめて整える（部署・タグの重なりを除く）。
func (s *Service) checkMeta(ctx context.Context, q store.Queryer, a Access, m *Meta, needTitle bool) error {
	fields := map[string]string{}
	m.Title = strings.TrimSpace(m.Title)
	m.Description = strings.TrimSpace(m.Description)
	if needTitle {
		if msg := checkTitle(m.Title); msg != "" {
			fields["title"] = msg
		}
	}
	if utf8.RuneCountInString(m.Description) > 2000 || hasControl(m.Description) {
		fields["description"] = "説明は 2,000 文字までにしてください（使えない文字は除いてください）。"
	}
	if m.FolderID != nil {
		ok, err := s.folderVisible(ctx, q, a, *m.FolderID)
		if err != nil {
			return err
		}
		if !ok {
			fields["folder_id"] = "フォルダが見つかりません。選び直してください。"
		}
	}
	if m.CategoryID != nil {
		var n int
		if err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM document_category WHERE id = ? AND deleted_at IS NULL`, *m.CategoryID).Scan(&n); err != nil {
			return err
		}
		if n == 0 {
			fields["category_id"] = "資料の種類が見つかりません。選び直してください。"
		}
	}
	if msg, err := s.checkTargets(ctx, q, a, &m.TargetAll, &m.DepartmentIDs); err != nil {
		return err
	} else if msg != "" {
		fields["department_ids"] = msg
	}
	tags, msg := normalizeTags(m.Tags)
	if msg != "" {
		fields["tags"] = msg
	}
	m.Tags = tags
	if len(fields) > 0 {
		return biz.Invalid(fields)
	}
	return nil
}

// checkTargets は対象部署を確かめる（全社向けは、全社の範囲の人だけ。部署は、選べる部署だけ）。
func (s *Service) checkTargets(ctx context.Context, q store.Queryer, a Access, targetAll *bool, ids *[]int64) (string, error) {
	if *targetAll {
		if !a.All {
			return "全社向けにできるのは、閲覧の範囲が全社の人と、すべての部署の資料を管理する人だけです。対象の部署を選んでください。", nil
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
	if len(out) > 50 {
		return "対象の部署は 50 までにしてください。", nil
	}
	var n int
	if err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM department WHERE deleted_at IS NULL AND id IN (`+placeholders(len(out))+`)`,
		idArgs(out)...).Scan(&n); err != nil {
		return "", err
	}
	if n != len(out) {
		return "部署が見つかりません。選び直してください。", nil
	}
	if !a.All {
		for _, id := range out {
			if !containsID(a.Own, id) {
				return "選べるのは、あなたの部署（見る範囲が「自部署と配下」なら配下の部署も）だけです。", nil
			}
		}
	}
	return "", nil
}

// normalizeTags はタグを整える（前後の空白を除き、重なりと空を除く）。
func normalizeTags(in []string) ([]string, string) {
	seen := map[string]bool{}
	out := []string{}
	for _, t := range in {
		t = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(t), "#"))
		if t == "" || seen[t] {
			continue
		}
		if utf8.RuneCountInString(t) > 30 || hasControl(t) || strings.ContainsAny(t, ",\r\n\t") {
			return nil, "タグは 1 つ 30 文字までにし、「,」は使わないでください。"
		}
		seen[t] = true
		out = append(out, t)
	}
	if len(out) > 20 {
		return nil, "タグは 20 までにしてください。"
	}
	sort.Strings(out)
	return out, ""
}

func (s *Service) folderVisible(ctx context.Context, q store.Queryer, a Access, id int64) (bool, error) {
	folders, err := s.allFolders(ctx, q)
	if err != nil {
		return false, err
	}
	return visibleFolderIDs(folders, a)[id], nil
}

func isUnique(err error) bool {
	return err != nil && strings.Contains(err.Error(), "UNIQUE constraint failed")
}

func titleExists(title string) error {
	return biz.State("document_title_exists", fmt.Sprintf("同じフォルダに「%s」という資料がすでにあります。", title),
		"新しい版として差し替えるか、名前を変えてから登録してください（黙って上書きはしません）。")
}

func (s *Service) checkTitleFree(ctx context.Context, q store.Queryer, folderID *int64, title string, exceptID int64) error {
	var n int
	if err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM document WHERE IFNULL(folder_id, 0) = IFNULL(?, 0) AND title = ? AND id <> ? AND deleted_at IS NULL`,
		folderID, title, exceptID).Scan(&n); err != nil {
		return err
	}
	if n > 0 {
		return titleExists(title)
	}
	return nil
}

// HumanSize は大きさを「1.2 MB」の形にする。
func HumanSize(n int64) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/float64(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f KB", float64(n)/float64(1<<10))
	}
	return fmt.Sprintf("%d バイト", n)
}

// ---------------------------------------------------------------------------
// 登録・変更・版・削除
// ---------------------------------------------------------------------------

// CreateInput は資料の登録の入力。
type CreateInput struct {
	Meta
	// RequestKey は送信の識別子（押し直しで二重に登録しない）
	RequestKey string
}

func insertVersion(ctx context.Context, tx *sql.Tx, docID int64, no int, name, stored, ext, format, contentType string,
	size int64, sum, note string, restoredFrom *int, actorID int64, now string) (int64, error) {
	res, err := tx.ExecContext(ctx, `
        INSERT INTO document_version (document_id, version_no, original_name, stored_name, ext, format, content_type,
            size_bytes, sha256, note, restored_from, created_at, created_by)
        VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		docID, no, name, stored, ext, format, contentType, size, sum, note, restoredFrom, now, actorID)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func writeTargetsAndTags(ctx context.Context, tx *sql.Tx, docID int64, deptIDs []int64, tags []string) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM document_target WHERE document_id = ?`, docID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM document_tag WHERE document_id = ?`, docID); err != nil {
		return err
	}
	for _, id := range deptIDs {
		if _, err := tx.ExecContext(ctx, `INSERT INTO document_target (document_id, department_id) VALUES (?, ?)`, docID, id); err != nil {
			return err
		}
	}
	for _, t := range tags {
		if _, err := tx.ExecContext(ctx, `INSERT INTO document_tag (document_id, tag) VALUES (?, ?)`, docID, t); err != nil {
			return err
		}
	}
	return nil
}

// Create は、受け取ったファイル（1 つ以上）を、それぞれ新しい資料（第 1 版）として登録する。すべて登録するか、1 つも登録しない
// （登録しなかったファイルは片付ける）。同じ送信の識別子なら、新しく作らずに前に作った資料を返す（replayed）。
func (s *Service) Create(ctx context.Context, a Access, actor biz.Actor, in CreateInput, files []Stored) (ids []int64, replayed bool, err error) {
	defer func() {
		if err != nil || replayed {
			for _, f := range files {
				s.files.DiscardStored(f)
			}
		}
	}()
	if !a.CanCreate {
		return nil, false, rbac.ErrForbidden
	}
	if len(files) == 0 {
		return nil, false, biz.InvalidField("files", "ファイルを選んでください。")
	}
	if len(files) > 20 {
		return nil, false, biz.InvalidField("files", "一度に登録できるのは 20 ファイルまでです。")
	}
	titles := make([]string, len(files))
	for i, f := range files {
		titles[i] = TitleFromFileName(f.Name)
		if len(files) == 1 && strings.TrimSpace(in.Title) != "" {
			titles[i] = strings.TrimSpace(in.Title)
		}
		if msg := checkTitle(titles[i]); msg != "" {
			return nil, false, biz.InvalidField("title", fmt.Sprintf("「%s」: %s", f.Name, msg))
		}
	}
	err = s.db.Tx(ctx, func(tx *sql.Tx) error {
		if rid, found, err := biz.LookupRequestKey(ctx, tx, in.RequestKey, requestKeyType, a.UserID); err != nil || found {
			if found {
				ids, replayed = []int64{rid}, true
			}
			return err
		}
		if err := s.checkMeta(ctx, tx, a, &in.Meta, false); err != nil {
			return err
		}
		seen := map[string]bool{}
		now := timeutil.NowString()
		for i, f := range files {
			title := titles[i]
			if seen[title] {
				return titleExists(title)
			}
			seen[title] = true
			if err := s.checkTitleFree(ctx, tx, in.FolderID, title, 0); err != nil {
				return err
			}
			res, err := tx.ExecContext(ctx, `
                INSERT INTO document (folder_id, category_id, title, description, target_all, current_version, status, origin,
                    created_at, created_by, updated_at, updated_by)
                VALUES (?, ?, ?, ?, ?, 1, 'published', 'human', ?, ?, ?, ?)`,
				in.FolderID, in.CategoryID, title, in.Description, boolInt(in.TargetAll), now, a.UserID, now, a.UserID)
			if isUnique(err) {
				return titleExists(title)
			}
			if err != nil {
				return fmt.Errorf("資料を登録できません: %w", err)
			}
			id, err := res.LastInsertId()
			if err != nil {
				return err
			}
			vid, err := insertVersion(ctx, tx, id, 1, f.Name, f.StoredName, f.Ext, f.Format.Key, f.Format.ContentType,
				f.Size, f.SHA256, "", nil, a.UserID, now)
			if err != nil {
				return err
			}
			// 検査の記録（file_scan）に、登録した版を書き足す（1 つの検査の結果は、1 つの版にだけ使える）
			if err := filescan.Link(ctx, tx, f.ScanID, "document_version", vid); err != nil {
				return err
			}
			// 置いたファイルの記録と使用量（容量の上限を超えるなら断って巻き戻す）
			if err := s.files.commit(ctx, tx, f, vid, a.UserID); err != nil {
				return err
			}
			if err := writeTargetsAndTags(ctx, tx, id, in.DepartmentIDs, in.Tags); err != nil {
				return err
			}
			if err := audit.Write(ctx, tx, actor.Entry(audit.ActionCreate, "document", id,
				fmt.Sprintf("共有資料「%s」を追加しました（第 1 版・%s・%s）", title, f.Format.Label, HumanSize(f.Size)),
				map[string]any{"folder_id": in.FolderID, "category_id": in.CategoryID, "target_all": in.TargetAll,
					"department_ids": in.DepartmentIDs, "tags": in.Tags, "file_name": f.Name, "format": f.Format.Key,
					"size_bytes": f.Size, "sha256": f.SHA256, "scan_id": f.ScanID})); err != nil {
				return err
			}
			ids = append(ids, id)
		}
		return biz.SaveRequestKey(ctx, tx, in.RequestKey, requestKeyType, ids[0], a.UserID)
	})
	return ids, replayed, err
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// UpdateInput は資料の情報の変更の入力（Version は画面が読んだときの版。食い違えば変えない）。
type UpdateInput struct {
	Meta
	Version int `json:"version"`
}

// Update は資料の情報（名前・説明・種類・部署・タグ・フォルダ）を変える。ほかの人が先に変えていたら store.ErrConflict。
func (s *Service) Update(ctx context.Context, a Access, actor biz.Actor, id int64, in UpdateInput) error {
	if !a.CanUpdate {
		return rbac.ErrForbidden
	}
	return s.db.Tx(ctx, func(tx *sql.Tx) error {
		cur, err := s.get(ctx, tx, a, id)
		if err != nil {
			return err
		}
		if err := s.checkMeta(ctx, tx, a, &in.Meta, true); err != nil {
			return err
		}
		if err := s.checkTitleFree(ctx, tx, in.FolderID, in.Title, id); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `
            UPDATE document SET folder_id = ?, category_id = ?, title = ?, description = ?, target_all = ?,
                updated_at = ?, updated_by = ?, version = version + 1
            WHERE id = ? AND deleted_at IS NULL AND version = ?`,
			in.FolderID, in.CategoryID, in.Title, in.Description, boolInt(in.TargetAll), timeutil.NowString(), a.UserID, id, in.Version)
		if isUnique(err) {
			return titleExists(in.Title)
		}
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return store.ErrConflict
		}
		if err := writeTargetsAndTags(ctx, tx, id, in.DepartmentIDs, in.Tags); err != nil {
			return err
		}
		return audit.Write(ctx, tx, actor.Entry(audit.ActionUpdate, "document", id,
			fmt.Sprintf("共有資料「%s」の情報を変更しました", in.Title),
			map[string]any{
				"before": map[string]any{"title": cur.Title, "folder_id": cur.FolderID, "category_id": cur.CategoryID,
					"target_all": cur.TargetAll, "department_ids": cur.DepartmentIDs, "tags": cur.Tags},
				"after": map[string]any{"title": in.Title, "folder_id": in.FolderID, "category_id": in.CategoryID,
					"target_all": in.TargetAll, "department_ids": in.DepartmentIDs, "tags": in.Tags},
			}))
	})
}

func versionConflict(ctx context.Context, q store.Queryer, id int64) error {
	var cur int
	_ = q.QueryRowContext(ctx, `SELECT current_version FROM document WHERE id = ?`, id).Scan(&cur)
	return biz.State("document_version_conflict", fmt.Sprintf("ほかの人が先に新しい版を登録しました（いまは第 %d 版です）。", cur),
		"最新の版を確かめてから、もう一度操作してください（黙って上書きはしません）。")
}

func checkNote(note string) (string, error) {
	note = strings.TrimSpace(note)
	if utf8.RuneCountInString(note) > 500 || hasControl(note) {
		return "", biz.InvalidField("note", "版のメモは 500 文字までにしてください。")
	}
	return note, nil
}

// AddVersion は、資料を新しい版（base＋1）に差し替える。base は画面が読んだときのいまの版で、
// ほかの人が先に差し替えていたら、上書きせずに断る。登録しなかったファイルは片付ける。
func (s *Service) AddVersion(ctx context.Context, a Access, actor biz.Actor, id int64, base int, note string, f Stored) (no int, err error) {
	defer func() {
		if err != nil {
			s.files.DiscardStored(f)
		}
	}()
	if !a.CanReplace {
		return 0, rbac.ErrForbidden
	}
	if note, err = checkNote(note); err != nil {
		return 0, err
	}
	err = s.db.Tx(ctx, func(tx *sql.Tx) error {
		cur, err := s.get(ctx, tx, a, id)
		if err != nil {
			return err
		}
		now := timeutil.NowString()
		res, err := tx.ExecContext(ctx, `
            UPDATE document SET current_version = current_version + 1, updated_at = ?, updated_by = ?, version = version + 1
            WHERE id = ? AND deleted_at IS NULL AND current_version = ?`, now, a.UserID, id, base)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return versionConflict(ctx, tx, id)
		}
		no = base + 1
		vid, err := insertVersion(ctx, tx, id, no, f.Name, f.StoredName, f.Ext, f.Format.Key, f.Format.ContentType,
			f.Size, f.SHA256, note, nil, a.UserID, now)
		if err != nil {
			return err
		}
		if err := filescan.Link(ctx, tx, f.ScanID, "document_version", vid); err != nil {
			return err
		}
		if err := s.files.commit(ctx, tx, f, vid, a.UserID); err != nil {
			return err
		}
		return audit.Write(ctx, tx, actor.Entry(audit.ActionUpdate, "document", id,
			fmt.Sprintf("共有資料「%s」を第 %d 版に差し替えました（%s・%s）", cur.Title, no, f.Format.Label, HumanSize(f.Size)),
			map[string]any{"version_no": no, "file_name": f.Name, "format": f.Format.Key, "size_bytes": f.Size, "sha256": f.SHA256,
				"note": note, "scan_id": f.ScanID}))
	})
	return no, err
}

// RestoreVersion は、過去の版（from）の内容を、新しい版（base＋1）として戻す（過去の版もいまの版も消さない）。
func (s *Service) RestoreVersion(ctx context.Context, a Access, actor biz.Actor, id int64, from, base int, note string) (no int, err error) {
	if !a.CanRestore {
		return 0, rbac.ErrForbidden
	}
	if note, err = checkNote(note); err != nil {
		return 0, err
	}
	err = s.db.Tx(ctx, func(tx *sql.Tx) error {
		cur, err := s.get(ctx, tx, a, id)
		if err != nil {
			return err
		}
		var src *VersionInfo
		for i := range cur.Versions {
			if cur.Versions[i].No == from {
				src = &cur.Versions[i]
			}
		}
		switch {
		case src == nil:
			return biz.InvalidField("from", "戻す版が見つかりません。")
		case from == cur.CurrentVersion:
			return biz.InvalidField("from", "いまの版です。戻す必要はありません。")
		}
		if note == "" {
			note = fmt.Sprintf("第 %d 版の内容に戻しました", from)
		}
		now := timeutil.NowString()
		res, err := tx.ExecContext(ctx, `
            UPDATE document SET current_version = current_version + 1, updated_at = ?, updated_by = ?, version = version + 1
            WHERE id = ? AND deleted_at IS NULL AND current_version = ?`, now, a.UserID, id, base)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return versionConflict(ctx, tx, id)
		}
		no = base + 1
		restored := from
		if _, err := insertVersion(ctx, tx, id, no, src.OriginalName, src.storedName, src.Ext, src.Format, src.contentType,
			src.SizeBytes, src.SHA256, note, &restored, a.UserID, now); err != nil {
			return err
		}
		return audit.Write(ctx, tx, actor.Entry(audit.ActionUpdate, "document", id,
			fmt.Sprintf("共有資料「%s」を第 %d 版の内容に戻しました（第 %d 版として保存）", cur.Title, from, no),
			map[string]any{"restored_from": from, "version_no": no, "sha256": src.SHA256}))
	})
	return no, err
}

// Delete は資料を削除する（一覧から消す。ファイルと過去の版は、バックアップから戻せるように残す）。
func (s *Service) Delete(ctx context.Context, a Access, actor biz.Actor, id int64, version int) error {
	if !a.CanDelete {
		return rbac.ErrForbidden
	}
	return s.db.Tx(ctx, func(tx *sql.Tx) error {
		cur, err := s.get(ctx, tx, a, id)
		if err != nil {
			return err
		}
		now := timeutil.NowString()
		res, err := tx.ExecContext(ctx, `UPDATE document SET deleted_at = ?, deleted_by = ?, version = version + 1
            WHERE id = ? AND deleted_at IS NULL AND version = ?`, now, a.UserID, id, version)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return store.ErrConflict
		}
		// ごみ箱に入れる（ファイルと過去の版は、完全に削除するまで残す）
		if err := trash.Record(ctx, tx, trash.Entry{Kind: trash.KindDocument, RecordID: id, Label: cur.Title, Actor: actor}); err != nil {
			return err
		}
		return audit.Write(ctx, tx, actor.Entry(audit.ActionDelete, "document", id,
			fmt.Sprintf("共有資料「%s」を削除しました（ごみ箱へ。ファイルと過去の版は残しています）", cur.Title),
			map[string]any{"current_version": cur.CurrentVersion}))
	})
}

// ---------------------------------------------------------------------------
// フォルダ・資料の種類の管理
// ---------------------------------------------------------------------------

// Tree は、見られるフォルダと、フォルダに入れていない見られる資料の数。
type Tree struct {
	Folders   []Folder `json:"folders"`
	RootCount int      `json:"root_count"`
}

// Folders は、見られるフォルダ（資料の数つき）を返す。
func (s *Service) Folders(ctx context.Context, a Access) (Tree, error) {
	q := s.db.Read()
	all, err := s.allFolders(ctx, q)
	if err != nil {
		return Tree{}, err
	}
	vis := visibleFolderIDs(all, a)
	vcond, vargs, err := s.visibility(ctx, q, a)
	if err != nil {
		return Tree{}, err
	}
	counts := map[int64]int{}
	root := 0
	rows, err := q.QueryContext(ctx, `SELECT d.folder_id, COUNT(*) FROM document d WHERE d.deleted_at IS NULL AND `+vcond+` GROUP BY d.folder_id`, vargs...)
	if err != nil {
		return Tree{}, err
	}
	for rows.Next() {
		var folder sql.NullInt64
		var n int
		if err := rows.Scan(&folder, &n); err != nil {
			_ = rows.Close()
			return Tree{}, err
		}
		if folder.Valid {
			counts[folder.Int64] = n
		} else {
			root = n
		}
	}
	if err := rows.Close(); err != nil {
		return Tree{}, err
	}
	t := Tree{Folders: []Folder{}, RootCount: root}
	for _, f := range all {
		if vis[f.ID] {
			f.DocumentCount = counts[f.ID]
			t.Folders = append(t.Folders, f)
		}
	}
	return t, nil
}

// FolderInput はフォルダの作成・変更の入力。
type FolderInput struct {
	Name         string `json:"name"`
	ParentID     *int64 `json:"parent_id"`
	DepartmentID *int64 `json:"department_id"`
	SortOrder    int    `json:"sort_order"`
	Version      int    `json:"version"`
}

func checkFolderName(name string) string {
	switch {
	case name == "":
		return "フォルダの名前を入力してください。"
	case utf8.RuneCountInString(name) > 100:
		return "フォルダの名前は 100 文字までにしてください。"
	case hasControl(name) || strings.ContainsAny(name, "/\\\r\n\t"):
		return "フォルダの名前に使えない文字（/ \\ など）があります。"
	}
	return ""
}

func folderExists(name string) error {
	return biz.State("document_folder_exists", fmt.Sprintf("同じ場所に「%s」というフォルダがすでにあります。", name), "別の名前にしてください。")
}

// checkFolderInput は、フォルダの名前・上のフォルダ・部署を確かめる（部署のフォルダは、選べる部署だけ。全社のフォルダは全社の範囲の人だけ）。
func (s *Service) checkFolderInput(ctx context.Context, q store.Queryer, a Access, in *FolderInput, selfID int64) error {
	in.Name = strings.TrimSpace(in.Name)
	fields := map[string]string{}
	if msg := checkFolderName(in.Name); msg != "" {
		fields["name"] = msg
	}
	folders, err := s.allFolders(ctx, q)
	if err != nil {
		return err
	}
	vis := visibleFolderIDs(folders, a)
	if in.ParentID != nil {
		if !vis[*in.ParentID] {
			fields["parent_id"] = "上のフォルダが見つかりません。選び直してください。"
		} else if selfID != 0 && isSelfOrDescendant(folders, selfID, *in.ParentID) {
			fields["parent_id"] = "フォルダを、そのフォルダ自身や中のフォルダへは移せません。"
		}
	}
	if in.DepartmentID == nil {
		if !a.All {
			fields["department_id"] = "全社のフォルダを作れるのは、閲覧の範囲が全社の人と、すべての部署の資料を管理する人だけです。部署を選んでください。"
		}
	} else {
		ids := []int64{*in.DepartmentID}
		targetAll := false
		if msg, err := s.checkTargets(ctx, q, a, &targetAll, &ids); err != nil {
			return err
		} else if msg != "" {
			fields["department_id"] = msg
		}
	}
	if len(fields) > 0 {
		return biz.Invalid(fields)
	}
	return nil
}

func isSelfOrDescendant(folders []Folder, selfID, candidate int64) bool {
	parent := map[int64]*int64{}
	for _, f := range folders {
		parent[f.ID] = f.ParentID
	}
	id := candidate
	for depth := 0; depth < 64; depth++ {
		if id == selfID {
			return true
		}
		p, ok := parent[id]
		if !ok || p == nil {
			return false
		}
		id = *p
	}
	return true
}

// ownFolder は、そのフォルダを管理できるか（全社の範囲の人か、選べる部署のフォルダ）。
func ownFolder(a Access, f Folder) bool {
	return a.All || (f.DepartmentID != nil && containsID(a.Own, *f.DepartmentID))
}

func (s *Service) folderByID(ctx context.Context, q store.Queryer, a Access, id int64) (Folder, error) {
	folders, err := s.allFolders(ctx, q)
	if err != nil {
		return Folder{}, err
	}
	if !visibleFolderIDs(folders, a)[id] {
		return Folder{}, store.ErrNotFound
	}
	for _, f := range folders {
		if f.ID == id {
			return f, nil
		}
	}
	return Folder{}, store.ErrNotFound
}

// CreateFolder はフォルダを作る。
func (s *Service) CreateFolder(ctx context.Context, a Access, actor biz.Actor, in FolderInput) (int64, error) {
	if !a.CanFolder {
		return 0, rbac.ErrForbidden
	}
	var id int64
	err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		if err := s.checkFolderInput(ctx, tx, a, &in, 0); err != nil {
			return err
		}
		now := timeutil.NowString()
		res, err := tx.ExecContext(ctx, `INSERT INTO document_folder (parent_id, name, department_id, sort_order, created_at, created_by, updated_at, updated_by)
            VALUES (?, ?, ?, ?, ?, ?, ?, ?)`, in.ParentID, in.Name, in.DepartmentID, in.SortOrder, now, a.UserID, now, a.UserID)
		if isUnique(err) {
			return folderExists(in.Name)
		}
		if err != nil {
			return err
		}
		if id, err = res.LastInsertId(); err != nil {
			return err
		}
		return audit.Write(ctx, tx, actor.Entry(audit.ActionCreate, "document_folder", id,
			fmt.Sprintf("共有資料のフォルダ「%s」を作りました", in.Name),
			map[string]any{"parent_id": in.ParentID, "department_id": in.DepartmentID}))
	})
	return id, err
}

// UpdateFolder はフォルダの名前・場所（上のフォルダ）・部署・並び順を変える。
func (s *Service) UpdateFolder(ctx context.Context, a Access, actor biz.Actor, id int64, in FolderInput) error {
	if !a.CanFolder {
		return rbac.ErrForbidden
	}
	return s.db.Tx(ctx, func(tx *sql.Tx) error {
		cur, err := s.folderByID(ctx, tx, a, id)
		if err != nil {
			return err
		}
		if !ownFolder(a, cur) {
			return rbac.ErrForbidden
		}
		if err := s.checkFolderInput(ctx, tx, a, &in, id); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `UPDATE document_folder SET parent_id = ?, name = ?, department_id = ?, sort_order = ?,
            updated_at = ?, updated_by = ?, version = version + 1 WHERE id = ? AND deleted_at IS NULL AND version = ?`,
			in.ParentID, in.Name, in.DepartmentID, in.SortOrder, timeutil.NowString(), a.UserID, id, in.Version)
		if isUnique(err) {
			return folderExists(in.Name)
		}
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return store.ErrConflict
		}
		return audit.Write(ctx, tx, actor.Entry(audit.ActionUpdate, "document_folder", id,
			fmt.Sprintf("共有資料のフォルダ「%s」を変更しました", in.Name),
			map[string]any{"before": map[string]any{"name": cur.Name, "parent_id": cur.ParentID, "department_id": cur.DepartmentID},
				"after": map[string]any{"name": in.Name, "parent_id": in.ParentID, "department_id": in.DepartmentID}}))
	})
}

// DeleteFolder は空のフォルダを削除する（資料か中のフォルダが残っていれば断る）。
func (s *Service) DeleteFolder(ctx context.Context, a Access, actor biz.Actor, id int64, version int) error {
	if !a.CanFolder {
		return rbac.ErrForbidden
	}
	return s.db.Tx(ctx, func(tx *sql.Tx) error {
		cur, err := s.folderByID(ctx, tx, a, id)
		if err != nil {
			return err
		}
		if !ownFolder(a, cur) {
			return rbac.ErrForbidden
		}
		var docs, children int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM document WHERE folder_id = ? AND deleted_at IS NULL`, id).Scan(&docs); err != nil {
			return err
		}
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM document_folder WHERE parent_id = ? AND deleted_at IS NULL`, id).Scan(&children); err != nil {
			return err
		}
		if docs > 0 || children > 0 {
			return biz.State("document_folder_not_empty", fmt.Sprintf("フォルダ「%s」に、資料 %d 件・フォルダ %d 個が残っています。", cur.Name, docs, children),
				"先に中の資料とフォルダを移すか削除してください（見られない資料が残っていることもあります）。")
		}
		res, err := tx.ExecContext(ctx, `UPDATE document_folder SET deleted_at = ?, updated_by = ?, version = version + 1
            WHERE id = ? AND deleted_at IS NULL AND version = ?`, timeutil.NowString(), a.UserID, id, version)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return store.ErrConflict
		}
		if err := trash.Record(ctx, tx, trash.Entry{Kind: trash.KindDocumentFolder, RecordID: id, Label: cur.Name, Actor: actor}); err != nil {
			return err
		}
		return audit.Write(ctx, tx, actor.Entry(audit.ActionDelete, "document_folder", id,
			fmt.Sprintf("共有資料のフォルダ「%s」を削除しました（ごみ箱へ）", cur.Name), nil))
	})
}

// Category は資料の種類・ジャンル。
type Category struct {
	ID        int64  `json:"id"`
	Name      string `json:"name"`
	SortOrder int    `json:"sort_order"`
	Version   int    `json:"version"`
}

// Categories は資料の種類の一覧（名前は全員に見せる）。
func (s *Service) Categories(ctx context.Context) ([]Category, error) {
	rows, err := s.db.Read().QueryContext(ctx, `SELECT id, name, sort_order, version FROM document_category
        WHERE deleted_at IS NULL ORDER BY sort_order, name, id`)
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
	switch {
	case name == "":
		return biz.InvalidField("name", "資料の種類の名前を入力してください。")
	case utf8.RuneCountInString(name) > 50 || hasControl(name) || strings.ContainsAny(name, "\r\n\t"):
		return biz.InvalidField("name", "資料の種類の名前は 50 文字までにしてください。")
	}
	return nil
}

func categoryExists(name string) error {
	return biz.State("document_category_exists", fmt.Sprintf("「%s」という資料の種類がすでにあります。", name), "別の名前にしてください。")
}

// canManageCategories は、資料の種類（全社で使う分類）を変えられるか。フォルダ・分類の管理と、全社の範囲が要る。
func canManageCategories(a Access) bool { return a.CanFolder && a.All }

// CreateCategory は資料の種類を作る。
func (s *Service) CreateCategory(ctx context.Context, a Access, actor biz.Actor, name string, sortOrder int) (int64, error) {
	if !canManageCategories(a) {
		return 0, rbac.ErrForbidden
	}
	name = strings.TrimSpace(name)
	if err := checkCategoryName(name); err != nil {
		return 0, err
	}
	var id int64
	err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		now := timeutil.NowString()
		res, err := tx.ExecContext(ctx, `INSERT INTO document_category (name, sort_order, created_at, created_by, updated_at, updated_by)
            VALUES (?, ?, ?, ?, ?, ?)`, name, sortOrder, now, a.UserID, now, a.UserID)
		if isUnique(err) {
			return categoryExists(name)
		}
		if err != nil {
			return err
		}
		if id, err = res.LastInsertId(); err != nil {
			return err
		}
		return audit.Write(ctx, tx, actor.Entry(audit.ActionCreate, "document_category", id,
			fmt.Sprintf("資料の種類「%s」を作りました", name), nil))
	})
	return id, err
}

// UpdateCategory は資料の種類の名前・並び順を変える。
func (s *Service) UpdateCategory(ctx context.Context, a Access, actor biz.Actor, id int64, name string, sortOrder, version int) error {
	if !canManageCategories(a) {
		return rbac.ErrForbidden
	}
	name = strings.TrimSpace(name)
	if err := checkCategoryName(name); err != nil {
		return err
	}
	return s.db.Tx(ctx, func(tx *sql.Tx) error {
		var before string
		if err := tx.QueryRowContext(ctx, `SELECT name FROM document_category WHERE id = ? AND deleted_at IS NULL`, id).Scan(&before); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return store.ErrNotFound
			}
			return err
		}
		res, err := tx.ExecContext(ctx, `UPDATE document_category SET name = ?, sort_order = ?, updated_at = ?, updated_by = ?, version = version + 1
            WHERE id = ? AND deleted_at IS NULL AND version = ?`, name, sortOrder, timeutil.NowString(), a.UserID, id, version)
		if isUnique(err) {
			return categoryExists(name)
		}
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return store.ErrConflict
		}
		return audit.Write(ctx, tx, actor.Entry(audit.ActionUpdate, "document_category", id,
			fmt.Sprintf("資料の種類「%s」を「%s」に変更しました", before, name), nil))
	})
}

// DeleteCategory は、使っていない資料の種類を削除する。
func (s *Service) DeleteCategory(ctx context.Context, a Access, actor biz.Actor, id int64, version int) error {
	if !canManageCategories(a) {
		return rbac.ErrForbidden
	}
	return s.db.Tx(ctx, func(tx *sql.Tx) error {
		var name string
		if err := tx.QueryRowContext(ctx, `SELECT name FROM document_category WHERE id = ? AND deleted_at IS NULL`, id).Scan(&name); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return store.ErrNotFound
			}
			return err
		}
		var used int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM document WHERE category_id = ? AND deleted_at IS NULL`, id).Scan(&used); err != nil {
			return err
		}
		if used > 0 {
			return biz.State("document_category_in_use", fmt.Sprintf("資料の種類「%s」は、資料 %d 件で使っています。", name, used),
				"先に、その資料の種類を変えてから削除してください。")
		}
		res, err := tx.ExecContext(ctx, `UPDATE document_category SET deleted_at = ?, updated_by = ?, version = version + 1
            WHERE id = ? AND deleted_at IS NULL AND version = ?`, timeutil.NowString(), a.UserID, id, version)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return store.ErrConflict
		}
		if err := trash.Record(ctx, tx, trash.Entry{Kind: trash.KindDocumentCategory, RecordID: id, Label: name, Actor: actor}); err != nil {
			return err
		}
		return audit.Write(ctx, tx, actor.Entry(audit.ActionDelete, "document_category", id,
			fmt.Sprintf("資料の種類「%s」を削除しました（ごみ箱へ）", name), nil))
	})
}
