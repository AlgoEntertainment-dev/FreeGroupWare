package etrans

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"gyomu/app/internal/audit"
	"gyomu/app/internal/biz"
	"gyomu/app/internal/filescan"
	"gyomu/app/internal/rbac"
	"gyomu/app/internal/store"
	"gyomu/app/internal/timeutil"
	"gyomu/app/internal/trash"
)

// 権限（rbac の定数をこのパッケージからも使えるようにする）。
const (
	PermRead    = rbac.PermEtransRead
	PermCreate  = rbac.PermEtransCreate
	PermCorrect = rbac.PermEtransCorrect
	PermDelete  = rbac.PermEtransDelete
	PermExport  = rbac.PermEtransExport
	PermSetting = rbac.PermEtransSetting
)

// TrashKind は、ごみ箱の種類の鍵（trash.KindElectronicTransaction と同じ値）。
const TrashKind = "electronic_transaction"

// ScanTarget は、マルウェア検査の記録に書く登録先の種類。
const ScanTarget = "electronic_transaction_file"

// Service は電子取引データの業務ロジック。
type Service struct {
	db    *store.DB
	files *Files
}

// NewService は Service を作る。
func NewService(db *store.DB, files *Files) *Service {
	return &Service{db: db, files: files}
}

// Files は、元ファイルの置き場を返す。
func (s *Service) Files() *Files { return s.files }

func today() string { return timeutil.Today(timeutil.JST) }

// notFound は、見られない・無い記録の応答（あることも知らせない。HTTP では 404）。
// 見られる範囲の外の記録と、そもそも無い記録は、まったく同じ応答にする（有るかどうかを漏らさない）。
func notFound() error {
	return fmt.Errorf("電子取引データ: %w", store.ErrNotFound)
}

// ---------------------------------------------------------------------------
// 会社の設定（保存期間）
// ---------------------------------------------------------------------------

// Settings は、会社の設定。
type Settings struct {
	RetentionYears int    `json:"retention_years"`
	UpdatedAt      string `json:"updated_at"`
}

// Settings は、会社の設定を読む。
func (s *Service) Settings(ctx context.Context) (Settings, error) {
	var out Settings
	err := s.db.Read().QueryRowContext(ctx,
		`SELECT retention_years, updated_at FROM electronic_transaction_setting WHERE id = 1`).
		Scan(&out.RetentionYears, &out.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return Settings{RetentionYears: RetentionDefaultYears}, nil
	}
	if err != nil {
		return out, fmt.Errorf("電子取引データの設定を読めません: %w", err)
	}
	return out, nil
}

// SaveSettings は、保存期間の年数を変える（7 年か 10 年）。
func (s *Service) SaveSettings(ctx context.Context, actor biz.Actor, years int) error {
	if !ValidRetentionYears(years) {
		return biz.InvalidField("retention_years",
			fmt.Sprintf("保存期間は %d 年か %d 年から選んでください。", RetentionDefaultYears, RetentionLongYears))
	}
	before, err := s.Settings(ctx)
	if err != nil {
		return err
	}
	return s.db.Tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `UPDATE electronic_transaction_setting
            SET retention_years = ?, updated_at = ?, updated_by = ? WHERE id = 1`,
			years, timeutil.NowString(), nullableUser(actor)); err != nil {
			return err
		}
		return audit.Write(ctx, tx, actor.Entry(audit.ActionSettingUpdate, "electronic_transaction_setting", 1,
			fmt.Sprintf("電子取引データの保存期間を %d 年から %d 年に変えました", before.RetentionYears, years),
			map[string]any{"before": before.RetentionYears, "after": years}))
	})
}

func nullableUser(a biz.Actor) any {
	if a.UserID > 0 {
		return a.UserID
	}
	return nil
}

// ---------------------------------------------------------------------------
// 構造化検索（電帳規 2 条 6 項五）
// ---------------------------------------------------------------------------

// SearchFilter は、検索の条件。日付と金額は範囲で、ほかと組み合わせて指定できる。
type SearchFilter struct {
	// DateFrom・DateTo は取引年月日の範囲（YYYY-MM-DD。片方だけでもよい）
	DateFrom string `json:"date_from"`
	DateTo   string `json:"date_to"`
	// AmountFrom・AmountTo は取引金額の範囲（円。nil なら指定なし）
	AmountFrom *int64 `json:"amount_from"`
	AmountTo   *int64 `json:"amount_to"`
	// Counterparty は取引先（部分一致）
	Counterparty string `json:"counterparty"`
	CustomerID   int64  `json:"customer_id"`
	// DocType は書類種別、Direction は受領・発行の区分（空なら指定なし）
	DocType   DocType   `json:"doc_type"`
	Direction Direction `json:"direction"`
	// DocNo は、取引先の書類番号か、関連づけた帳票の番号（部分一致）
	DocNo string `json:"doc_no"`
	// LinkType・LinkID は、関連づけた帳票そのもの（その伝票に結び付いた記録だけ）
	LinkType LinkType `json:"link_type"`
	LinkID   int64    `json:"link_id"`
	// Title は件名（部分一致。法令の検索要件ではなく、画面の絞り込みのため）
	Title string `json:"title"`
	// IncludeDeleted は、ごみ箱に入れたものも出す（削除の履歴を確かめるとき）
	IncludeDeleted bool `json:"include_deleted"`

	Page    int `json:"page"`
	PerPage int `json:"per_page"`
	// Sort は並び（date・amount・party・registered。既定は date）、Desc は降順
	Sort string `json:"sort"`
	Desc bool   `json:"desc"`
}

// Normalize は、条件を整える（前後の空白・ページの既定）。
func (f *SearchFilter) Normalize() {
	f.DateFrom = strings.TrimSpace(f.DateFrom)
	f.DateTo = strings.TrimSpace(f.DateTo)
	f.Counterparty = strings.TrimSpace(f.Counterparty)
	f.DocNo = strings.TrimSpace(f.DocNo)
	f.Title = strings.TrimSpace(f.Title)
	if f.Page <= 0 {
		f.Page = 1
	}
	if f.PerPage <= 0 {
		f.PerPage = 50
	}
	if f.PerPage > 500 {
		f.PerPage = 500
	}
}

// Validate は、検索の条件を確かめる（日付の書き方・範囲の向き）。
func (f SearchFilter) Validate() error {
	fields := map[string]string{}
	if f.DateFrom != "" && !timeutil.IsValidDate(f.DateFrom) {
		fields["date_from"] = "日付は 2026-09-16 のように入れてください。"
	}
	if f.DateTo != "" && !timeutil.IsValidDate(f.DateTo) {
		fields["date_to"] = "日付は 2026-09-16 のように入れてください。"
	}
	if len(fields) == 0 && f.DateFrom != "" && f.DateTo != "" && f.DateFrom > f.DateTo {
		fields["date_to"] = "終わりの日付は、始まりの日付より後にしてください。"
	}
	if f.AmountFrom != nil && f.AmountTo != nil && *f.AmountFrom > *f.AmountTo {
		fields["amount_to"] = "上の金額は、下の金額より大きくしてください。"
	}
	if f.DocType != "" && !ValidDocType(f.DocType) {
		fields["doc_type"] = "書類の種類を選び直してください。"
	}
	if f.Direction != "" && !ValidDirection(f.Direction) {
		fields["direction"] = "受領・発行を選び直してください。"
	}
	if f.LinkType != "" && !ValidLinkType(f.LinkType) {
		fields["link_type"] = "関連する帳票の種類を選び直してください。"
	}
	if len(fields) > 0 {
		return biz.Invalid(fields)
	}
	return nil
}

// likeArg は、部分一致の引数（LIKE の特殊文字を効かなくする）。
func likeArg(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return "%" + r.Replace(s) + "%"
}

// where は、条件と範囲から WHERE 句とその引数を組み立てる。
func (s *Service) where(a Access, f SearchFilter) (string, []any) {
	clause, args := a.Clause("e")
	conds := []string{clause}
	if !f.IncludeDeleted {
		conds = append(conds, "e.deleted_at IS NULL")
	}
	if f.DateFrom != "" {
		conds = append(conds, "e.transacted_on >= ?")
		args = append(args, f.DateFrom)
	}
	if f.DateTo != "" {
		conds = append(conds, "e.transacted_on <= ?")
		args = append(args, f.DateTo)
	}
	if f.AmountFrom != nil {
		conds = append(conds, "e.amount >= ?")
		args = append(args, *f.AmountFrom)
	}
	if f.AmountTo != nil {
		conds = append(conds, "e.amount <= ?")
		args = append(args, *f.AmountTo)
	}
	if f.Counterparty != "" {
		conds = append(conds, `e.counterparty LIKE ? ESCAPE '\'`)
		args = append(args, likeArg(f.Counterparty))
	}
	if f.CustomerID > 0 {
		conds = append(conds, "e.customer_id = ?")
		args = append(args, f.CustomerID)
	}
	if f.DocType != "" {
		conds = append(conds, "e.doc_type = ?")
		args = append(args, string(f.DocType))
	}
	if f.Direction != "" {
		conds = append(conds, "e.direction = ?")
		args = append(args, string(f.Direction))
	}
	if f.Title != "" {
		conds = append(conds, `e.title LIKE ? ESCAPE '\'`)
		args = append(args, likeArg(f.Title))
	}
	// 関連帳票番号: 取引先が付けた番号か、関連づけた帳票の番号のどちらかに当たるもの
	if f.DocNo != "" {
		conds = append(conds, `(e.doc_no LIKE ? ESCAPE '\' OR EXISTS (
            SELECT 1 FROM electronic_transaction_link l WHERE l.etrans_id = e.id AND l.doc_no LIKE ? ESCAPE '\'))`)
		args = append(args, likeArg(f.DocNo), likeArg(f.DocNo))
	}
	if f.LinkType != "" && f.LinkID > 0 {
		conds = append(conds, `EXISTS (SELECT 1 FROM electronic_transaction_link l
            WHERE l.etrans_id = e.id AND l.doc_type = ? AND l.doc_id = ?)`)
		args = append(args, string(f.LinkType), f.LinkID)
	}
	return strings.Join(conds, " AND "), args
}

// orderBy は、並びの SQL（外から来た値はそのまま入れない）。
func orderBy(f SearchFilter) string {
	dir := "ASC"
	if f.Desc {
		dir = "DESC"
	}
	switch f.Sort {
	case "amount":
		return "e.amount " + dir + ", e.id " + dir
	case "party":
		return "e.counterparty " + dir + ", e.transacted_on " + dir + ", e.id " + dir
	case "registered":
		return "e.registered_at " + dir + ", e.id " + dir
	default:
		return "e.transacted_on " + dir + ", e.id " + dir
	}
}

const recordColumns = `e.id, e.doc_type, e.direction, e.transacted_on, e.amount, e.counterparty, e.customer_id,
    e.title, e.note, e.doc_no, e.department_id, e.current_version, e.retention_until, e.registered_at,
    e.version, e.deleted_at,
    COALESCE(c.name, ''), COALESCE(d.name, ''), COALESCE(u.display_name, ''),
    COALESCE(fv.original_name, ''), COALESCE(fv.size_bytes, 0), COALESCE(fv.sha256, '')`

const recordFrom = `FROM electronic_transaction e
    LEFT JOIN customer c   ON c.id = e.customer_id
    LEFT JOIN department d ON d.id = e.department_id
    LEFT JOIN app_user u   ON u.id = e.registered_by
    LEFT JOIN electronic_transaction_file fv ON fv.etrans_id = e.id AND fv.version_no = e.current_version`

func scanRecord(rows *sql.Rows, now string) (Record, error) {
	var r Record
	var customerID, deptID sql.NullInt64
	var deletedAt sql.NullString
	if err := rows.Scan(&r.ID, &r.DocType, &r.Direction, &r.TransactedOn, &r.Amount, &r.Counterparty, &customerID,
		&r.Title, &r.Note, &r.DocNo, &deptID, &r.CurrentVer, &r.RetentionTill, &r.RegisteredAt,
		&r.Version, &deletedAt, &r.CustomerName, &r.DeptName, &r.RegisteredBy,
		&r.FileName, &r.FileSize, &r.FileSHA256); err != nil {
		return r, err
	}
	if customerID.Valid {
		v := customerID.Int64
		r.CustomerID = &v
	}
	if deptID.Valid {
		v := deptID.Int64
		r.DepartmentID = &v
	}
	if deletedAt.Valid && deletedAt.String != "" {
		r.Deleted, r.DeletedAt = true, deletedAt.String
	}
	r.DocTypeLabel = DocTypeLabel(r.DocType)
	r.DirLabel = DirectionLabel(r.Direction)
	r.Expired = Expired(r.RetentionTill, now)
	return r, nil
}

// List は、条件に当たる記録と件数を返す（見られる範囲だけ）。
func (s *Service) List(ctx context.Context, a Access, f SearchFilter) ([]Record, int, error) {
	f.Normalize()
	if err := f.Validate(); err != nil {
		return nil, 0, err
	}
	if !a.Granted {
		return []Record{}, 0, nil
	}
	where, args := s.where(a, f)

	var total int
	if err := s.db.Read().QueryRowContext(ctx,
		`SELECT COUNT(*) FROM electronic_transaction e WHERE `+where, args...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("電子取引データの件数を数えられません: %w", err)
	}
	q := `SELECT ` + recordColumns + ` ` + recordFrom + ` WHERE ` + where +
		` ORDER BY ` + orderBy(f) + ` LIMIT ? OFFSET ?`
	rows, err := s.db.Read().QueryContext(ctx, q, append(append([]any{}, args...), f.PerPage, (f.Page-1)*f.PerPage)...)
	if err != nil {
		return nil, 0, fmt.Errorf("電子取引データを読めません: %w", err)
	}
	defer func() { _ = rows.Close() }()
	now := today()
	list := []Record{}
	for rows.Next() {
		r, err := scanRecord(rows, now)
		if err != nil {
			return nil, 0, err
		}
		list = append(list, r)
	}
	return list, total, rows.Err()
}

// Get は 1 件を返す（範囲の外・無いものは「見つかりません」）。関連・版・履歴も付ける。
func (s *Service) Get(ctx context.Context, a Access, id int64) (*Record, error) {
	if !a.Granted {
		return nil, notFound()
	}
	clause, args := a.Clause("e")
	q := `SELECT ` + recordColumns + ` ` + recordFrom + ` WHERE e.id = ? AND ` + clause
	rows, err := s.db.Read().QueryContext(ctx, q, append([]any{id}, args...)...)
	if err != nil {
		return nil, fmt.Errorf("電子取引データを読めません: %w", err)
	}
	defer func() { _ = rows.Close() }()
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return nil, err
		}
		return nil, notFound()
	}
	r, err := scanRecord(rows, today())
	if err != nil {
		return nil, err
	}
	_ = rows.Close()

	if r.Files, err = s.fileVersions(ctx, id, r.CurrentVer); err != nil {
		return nil, err
	}
	if r.Links, err = s.links(ctx, id); err != nil {
		return nil, err
	}
	if r.History, err = s.history(ctx, id); err != nil {
		return nil, err
	}
	return &r, nil
}

// fileVersions は、元ファイルの版（新しい順）。
func (s *Service) fileVersions(ctx context.Context, id int64, current int) ([]FileVersion, error) {
	rows, err := s.db.Read().QueryContext(ctx, `
        SELECT f.id, f.version_no, f.stored_name, f.original_name, f.content_type, f.size_bytes, f.sha256,
               f.reason, f.created_at, COALESCE(u.display_name, ''),
               COALESCE(sc.verdict, ''), COALESCE(sc.scanner, '')
        FROM electronic_transaction_file f
        LEFT JOIN app_user u  ON u.id = f.created_by
        LEFT JOIN file_scan sc ON sc.id = f.scan_id
        WHERE f.etrans_id = ? ORDER BY f.version_no DESC`, id)
	if err != nil {
		return nil, fmt.Errorf("元ファイルの版を読めません: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := []FileVersion{}
	for rows.Next() {
		var v FileVersion
		if err := rows.Scan(&v.ID, &v.VersionNo, &v.storedName, &v.OriginalName, &v.ContentType, &v.SizeBytes,
			&v.SHA256, &v.Reason, &v.CreatedAt, &v.CreatedBy, &v.ScanResult, &v.ScanEngine); err != nil {
			return nil, err
		}
		v.Current = v.VersionNo == current
		out = append(out, v)
	}
	return out, rows.Err()
}

// links は、関連づけた顧客・伝票（番号は関連づけたときのもの）。見られるかどうかは、呼ぶ側が販売の範囲で確かめる。
func (s *Service) links(ctx context.Context, id int64) ([]Link, error) {
	rows, err := s.db.Read().QueryContext(ctx,
		`SELECT id, doc_type, doc_id, doc_no, created_at FROM electronic_transaction_link
         WHERE etrans_id = ? ORDER BY id`, id)
	if err != nil {
		return nil, fmt.Errorf("関連する帳票を読めません: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := []Link{}
	for rows.Next() {
		var l Link
		if err := rows.Scan(&l.ID, &l.DocType, &l.DocID, &l.DocNo, &l.CreatedAt); err != nil {
			return nil, err
		}
		l.TypeLabel = LinkLabel(l.DocType)
		out = append(out, l)
	}
	return out, rows.Err()
}

// history は、訂正・削除の履歴（新しい順）。
func (s *Service) history(ctx context.Context, id int64) ([]HistoryRow, error) {
	rows, err := s.db.Read().QueryContext(ctx, `
        SELECT h.id, h.action, h.reason, h.changes, h.created_at,
               COALESCE(NULLIF(u.display_name, ''), h.created_by_login)
        FROM electronic_transaction_history h
        LEFT JOIN app_user u ON u.id = h.created_by
        WHERE h.etrans_id = ? ORDER BY h.id DESC`, id)
	if err != nil {
		return nil, fmt.Errorf("訂正・削除の履歴を読めません: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := []HistoryRow{}
	for rows.Next() {
		var h HistoryRow
		if err := rows.Scan(&h.ID, &h.Action, &h.Reason, &h.Changes, &h.CreatedAt, &h.CreatedBy); err != nil {
			return nil, err
		}
		h.ActionLabel = HistoryLabel(h.Action)
		if h.Changes == "{}" {
			h.Changes = ""
		}
		out = append(out, h)
	}
	return out, rows.Err()
}

// ---------------------------------------------------------------------------
// 登録・訂正・差し替え
// ---------------------------------------------------------------------------

// writeHistory は、訂正・削除の履歴を 1 行足す（業務の更新と同じトランザクションで呼ぶ）。
func writeHistory(ctx context.Context, tx *sql.Tx, id int64, action, reason string, changes any, actor biz.Actor) error {
	body := "{}"
	if changes != nil {
		b, err := json.Marshal(audit.Redact(toGeneric(changes)))
		if err != nil {
			return err
		}
		body = string(b)
	}
	_, err := tx.ExecContext(ctx, `
        INSERT INTO electronic_transaction_history (etrans_id, action, reason, changes, created_at, created_by, created_by_login)
        VALUES (?, ?, ?, ?, ?, ?, ?)`,
		id, action, reason, body, timeutil.NowString(), nullableUser(actor), actor.LoginID)
	if err != nil {
		return fmt.Errorf("訂正・削除の履歴を残せません: %w", err)
	}
	return nil
}

// toGeneric は、構造体を map/スライスへ落として伏せ字を効かせる。
func toGeneric(v any) any {
	raw, err := json.Marshal(v)
	if err != nil {
		return map[string]any{}
	}
	var out any
	if err := json.Unmarshal(raw, &out); err != nil {
		return map[string]any{}
	}
	return out
}

// CreateInput は、登録のときの入力。
type CreateInput struct {
	Meta
	// Links は、登録と同じときに結び付ける帳票（呼ぶ側が、見られることを確かめてから渡す）
	Links []LinkInput
}

// LinkInput は、関連づける帳票 1 件。
type LinkInput struct {
	DocType LinkType `json:"doc_type"`
	DocID   int64    `json:"doc_id"`
	DocNo   string   `json:"doc_no"`
}

// Create は、1 件を登録する（元ファイルは 1 つ。検査を通ったものだけ）。
func (s *Service) Create(ctx context.Context, a Access, actor biz.Actor, in CreateInput, st Stored) (int64, error) {
	if !a.Granted || !a.CanCreate {
		return 0, rbac.ErrForbidden
	}
	in.Meta.Normalize()
	if err := in.Meta.Validate(); err != nil {
		return 0, err
	}
	if !a.AllowsDepartment(in.DepartmentID) {
		return 0, biz.InvalidField("department_id", "この部署は、あなたの権限の範囲の外です。")
	}
	if st.ScanID <= 0 || st.StoredName == "" {
		return 0, biz.InvalidField("file", "元ファイルを選んでください（マルウェア検査を通ったファイルだけ登録できます）。")
	}
	set, err := s.Settings(ctx)
	if err != nil {
		return 0, err
	}
	now := timeutil.NowString()
	var id int64
	err = s.db.Tx(ctx, func(tx *sql.Tx) error {
		if in.CustomerID != nil {
			if err := mustExist(ctx, tx, "customer", *in.CustomerID, "お客様"); err != nil {
				return err
			}
		}
		if in.DepartmentID != nil {
			if err := mustExist(ctx, tx, "department", *in.DepartmentID, "部署"); err != nil {
				return err
			}
		}
		res, err := tx.ExecContext(ctx, `
            INSERT INTO electronic_transaction (doc_type, direction, transacted_on, amount, counterparty, customer_id,
                title, note, doc_no, department_id, current_version, retention_until,
                registered_at, registered_by, created_at, created_by, updated_at, updated_by)
            VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 1, ?, ?, ?, ?, ?, ?, ?)`,
			string(in.DocType), string(in.Direction), in.TransactedOn, in.Amount, in.Counterparty, in.CustomerID,
			in.Title, in.Note, in.DocNo, in.DepartmentID, RetentionUntil(in.TransactedOn, set.RetentionYears),
			now, nullableUser(actor), now, nullableUser(actor), now, nullableUser(actor))
		if err != nil {
			return fmt.Errorf("電子取引データを登録できません: %w", err)
		}
		if id, err = res.LastInsertId(); err != nil {
			return err
		}
		if err := s.insertFile(ctx, tx, id, 1, "", st, actor); err != nil {
			return err
		}
		for _, l := range in.Links {
			if err := insertLink(ctx, tx, id, l, actor, now); err != nil {
				return err
			}
		}
		if err := writeHistory(ctx, tx, id, HistoryRegister, "", map[string]any{
			"doc_type": string(in.DocType), "direction": string(in.Direction), "transacted_on": in.TransactedOn,
			"amount": in.Amount, "counterparty": in.Counterparty, "file": st.Name, "sha256": st.SHA256,
		}, actor); err != nil {
			return err
		}
		return audit.Write(ctx, tx, actor.Entry(audit.ActionEtransRegister, TrashKind, id,
			fmt.Sprintf("電子取引データ「%s（%s %s・%s）」を登録しました",
				firstNonEmpty(in.Title, st.Name), DocTypeLabel(in.DocType), DirectionLabel(in.Direction), in.Counterparty),
			map[string]any{"transacted_on": in.TransactedOn, "amount": in.Amount, "sha256": st.SHA256}))
	})
	if err != nil {
		return 0, err
	}
	return id, nil
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

// insertFile は、元ファイルの版を 1 つ足し、置き場の記録と検査の記録を結び付ける。
func (s *Service) insertFile(ctx context.Context, tx *sql.Tx, id int64, version int, reason string, st Stored, actor biz.Actor) error {
	res, err := tx.ExecContext(ctx, `
        INSERT INTO electronic_transaction_file (etrans_id, version_no, stored_name, original_name, content_type,
            size_bytes, sha256, scan_id, reason, created_at, created_by)
        VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		id, version, st.StoredName, st.Name, st.ContentType, st.Size, st.SHA256, st.ScanID, reason,
		timeutil.NowString(), nullableUser(actor))
	if err != nil {
		return fmt.Errorf("元ファイルを登録できません: %w", err)
	}
	fileID, err := res.LastInsertId()
	if err != nil {
		return err
	}
	if err := filescan.Link(ctx, tx, st.ScanID, ScanTarget, fileID); err != nil {
		return err
	}
	return s.files.commit(ctx, tx, st, fileID, actor.UserID)
}

func mustExist(ctx context.Context, q store.Queryer, table string, id int64, label string) error {
	var n int
	if err := q.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM `+table+` WHERE id = ? AND deleted_at IS NULL`, id).Scan(&n); err != nil {
		return err
	}
	if n == 0 {
		return biz.InvalidField(table+"_id", "選んだ"+label+"が見つかりません。")
	}
	return nil
}

// Correct は、項目を訂正する（理由が要る。前後を履歴に残す）。
func (s *Service) Correct(ctx context.Context, a Access, actor biz.Actor, id int64, m Meta, reason string) error {
	if !a.Granted || !a.CanCorrect {
		return rbac.ErrForbidden
	}
	reason, err := CheckReason(reason)
	if err != nil {
		return err
	}
	m.Normalize()
	if err := m.Validate(); err != nil {
		return err
	}
	if !a.AllowsDepartment(m.DepartmentID) {
		return biz.InvalidField("department_id", "この部署は、あなたの権限の範囲の外です。")
	}
	before, err := s.Get(ctx, a, id)
	if err != nil {
		return err
	}
	set, err := s.Settings(ctx)
	if err != nil {
		return err
	}
	clause, cargs := a.Clause("electronic_transaction")
	return s.db.Tx(ctx, func(tx *sql.Tx) error {
		if m.CustomerID != nil {
			if err := mustExist(ctx, tx, "customer", *m.CustomerID, "お客様"); err != nil {
				return err
			}
		}
		if m.DepartmentID != nil {
			if err := mustExist(ctx, tx, "department", *m.DepartmentID, "部署"); err != nil {
				return err
			}
		}
		args := []any{string(m.DocType), string(m.Direction), m.TransactedOn, m.Amount, m.Counterparty, m.CustomerID,
			m.Title, m.Note, m.DocNo, m.DepartmentID, RetentionUntil(m.TransactedOn, set.RetentionYears),
			timeutil.NowString(), nullableUser(actor), id, before.Version}
		args = append(args, cargs...)
		res, err := tx.ExecContext(ctx, `
            UPDATE electronic_transaction SET doc_type = ?, direction = ?, transacted_on = ?, amount = ?,
                counterparty = ?, customer_id = ?, title = ?, note = ?, doc_no = ?, department_id = ?,
                retention_until = ?, updated_at = ?, updated_by = ?, version = version + 1
            WHERE id = ? AND version = ? AND deleted_at IS NULL AND `+clause, args...)
		if err != nil {
			return fmt.Errorf("電子取引データを訂正できません: %w", err)
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return biz.State("etrans_changed", "ほかの人が先に直したか、削除されています。",
				"画面を読み込み直してから、もう一度お試しください。")
		}
		changes := diffMeta(*before, m)
		if err := writeHistory(ctx, tx, id, HistoryCorrect, reason, changes, actor); err != nil {
			return err
		}
		return audit.Write(ctx, tx, actor.Entry(audit.ActionEtransCorrect, TrashKind, id,
			fmt.Sprintf("電子取引データ（%s・%s）を訂正しました: %s", before.Counterparty, before.TransactedOn, reason),
			map[string]any{"changes": changes}))
	})
}

// diffMeta は、訂正の前後で変わった項目だけを返す。
func diffMeta(before Record, after Meta) map[string]any {
	out := map[string]any{}
	put := func(key string, b, a any) {
		if fmt.Sprint(b) != fmt.Sprint(a) {
			out[key] = map[string]any{"before": b, "after": a}
		}
	}
	put("doc_type", string(before.DocType), string(after.DocType))
	put("direction", string(before.Direction), string(after.Direction))
	put("transacted_on", before.TransactedOn, after.TransactedOn)
	put("amount", before.Amount, after.Amount)
	put("counterparty", before.Counterparty, after.Counterparty)
	put("customer_id", idOrZero(before.CustomerID), idOrZero(after.CustomerID))
	put("title", before.Title, after.Title)
	put("note", before.Note, after.Note)
	put("doc_no", before.DocNo, after.DocNo)
	put("department_id", idOrZero(before.DepartmentID), idOrZero(after.DepartmentID))
	return out
}

func idOrZero(v *int64) int64 {
	if v == nil {
		return 0
	}
	return *v
}

// ReplaceFile は、元ファイルを新しい版に差し替える（理由が要る。前の版は残る）。新しい版の番号を返す。
func (s *Service) ReplaceFile(ctx context.Context, a Access, actor biz.Actor, id int64, reason string, st Stored) (int, error) {
	if !a.Granted || !a.CanCorrect {
		return 0, rbac.ErrForbidden
	}
	reason, err := CheckReason(reason)
	if err != nil {
		return 0, err
	}
	if st.ScanID <= 0 || st.StoredName == "" {
		return 0, biz.InvalidField("file", "差し替えるファイルを選んでください（マルウェア検査を通ったファイルだけ登録できます）。")
	}
	before, err := s.Get(ctx, a, id)
	if err != nil {
		return 0, err
	}
	next := before.CurrentVer + 1
	clause, cargs := a.Clause("electronic_transaction")
	err = s.db.Tx(ctx, func(tx *sql.Tx) error {
		args := append([]any{next, timeutil.NowString(), nullableUser(actor), id, before.Version}, cargs...)
		res, err := tx.ExecContext(ctx, `
            UPDATE electronic_transaction SET current_version = ?, updated_at = ?, updated_by = ?, version = version + 1
            WHERE id = ? AND version = ? AND deleted_at IS NULL AND `+clause, args...)
		if err != nil {
			return fmt.Errorf("元ファイルを差し替えられません: %w", err)
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return biz.State("etrans_changed", "ほかの人が先に差し替えたか、削除されています。",
				"画面を読み込み直してから、もう一度お試しください。")
		}
		if err := s.insertFile(ctx, tx, id, next, reason, st, actor); err != nil {
			return err
		}
		if err := writeHistory(ctx, tx, id, HistoryReplace, reason, map[string]any{
			"version": map[string]any{"before": before.CurrentVer, "after": next},
			"file":    map[string]any{"before": before.FileName, "after": st.Name},
			"sha256":  map[string]any{"before": before.FileSHA256, "after": st.SHA256},
		}, actor); err != nil {
			return err
		}
		return audit.Write(ctx, tx, actor.Entry(audit.ActionEtransReplace, TrashKind, id,
			fmt.Sprintf("電子取引データ（%s・%s）の元ファイルを第 %d 版に差し替えました: %s",
				before.Counterparty, before.TransactedOn, next, reason),
			map[string]any{"version": next, "sha256": st.SHA256}))
	})
	if err != nil {
		return 0, err
	}
	return next, nil
}

// ---------------------------------------------------------------------------
// 関連づけ
// ---------------------------------------------------------------------------

func insertLink(ctx context.Context, tx *sql.Tx, id int64, l LinkInput, actor biz.Actor, now string) error {
	if !ValidLinkType(l.DocType) || l.DocID <= 0 {
		return biz.InvalidField("link", "関連づける帳票を選び直してください。")
	}
	_, err := tx.ExecContext(ctx, `
        INSERT OR IGNORE INTO electronic_transaction_link (etrans_id, doc_type, doc_id, doc_no, created_at, created_by)
        VALUES (?, ?, ?, ?, ?, ?)`, id, string(l.DocType), l.DocID, strings.TrimSpace(l.DocNo), now, nullableUser(actor))
	if err != nil {
		return fmt.Errorf("関連する帳票を結び付けられません: %w", err)
	}
	return nil
}

// AddLink は、帳票を 1 つ結び付ける（呼ぶ側が、その帳票を見られることを販売の範囲で確かめてから呼ぶ）。
func (s *Service) AddLink(ctx context.Context, a Access, actor biz.Actor, id int64, l LinkInput) error {
	if !a.Granted || !a.CanCorrect {
		return rbac.ErrForbidden
	}
	if _, err := s.Get(ctx, a, id); err != nil {
		return err
	}
	now := timeutil.NowString()
	return s.db.Tx(ctx, func(tx *sql.Tx) error {
		if err := insertLink(ctx, tx, id, l, actor, now); err != nil {
			return err
		}
		if err := writeHistory(ctx, tx, id, HistoryLink, "", map[string]any{
			"doc_type": string(l.DocType), "doc_id": l.DocID, "doc_no": l.DocNo}, actor); err != nil {
			return err
		}
		return audit.Write(ctx, tx, actor.Entry(audit.ActionEtransCorrect, TrashKind, id,
			fmt.Sprintf("電子取引データに%s「%s」を結び付けました", LinkLabel(l.DocType), firstNonEmpty(l.DocNo, fmt.Sprint(l.DocID))),
			map[string]any{"doc_type": string(l.DocType), "doc_id": l.DocID}))
	})
}

// RemoveLink は、結び付けた帳票を 1 つ外す（記録そのものは残る）。
func (s *Service) RemoveLink(ctx context.Context, a Access, actor biz.Actor, id, linkID int64) error {
	if !a.Granted || !a.CanCorrect {
		return rbac.ErrForbidden
	}
	if _, err := s.Get(ctx, a, id); err != nil {
		return err
	}
	return s.db.Tx(ctx, func(tx *sql.Tx) error {
		var docType string
		var docID int64
		var docNo string
		err := tx.QueryRowContext(ctx, `SELECT doc_type, doc_id, doc_no FROM electronic_transaction_link
            WHERE id = ? AND etrans_id = ?`, linkID, id).Scan(&docType, &docID, &docNo)
		if errors.Is(err, sql.ErrNoRows) {
			return notFound()
		}
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM electronic_transaction_link WHERE id = ? AND etrans_id = ?`,
			linkID, id); err != nil {
			return err
		}
		if err := writeHistory(ctx, tx, id, HistoryUnlink, "", map[string]any{
			"doc_type": docType, "doc_id": docID, "doc_no": docNo}, actor); err != nil {
			return err
		}
		return audit.Write(ctx, tx, actor.Entry(audit.ActionEtransCorrect, TrashKind, id,
			fmt.Sprintf("電子取引データから%s「%s」の関連を外しました", LinkLabel(LinkType(docType)), firstNonEmpty(docNo, fmt.Sprint(docID))),
			map[string]any{"doc_type": docType, "doc_id": docID}))
	})
}

// ---------------------------------------------------------------------------
// 削除（ごみ箱）
// ---------------------------------------------------------------------------

// Delete は、記録をごみ箱へ入れる（論理削除。理由が要る。履歴に残る）。
// 完全削除は、保存期間が過ぎるまで断る（trash の種類の決まりで確かめる）。
func (s *Service) Delete(ctx context.Context, a Access, actor biz.Actor, id int64, reason string) error {
	if !a.Granted || !a.CanDelete {
		return rbac.ErrForbidden
	}
	reason, err := CheckReason(reason)
	if err != nil {
		return err
	}
	rec, err := s.Get(ctx, a, id)
	if err != nil {
		return err
	}
	clause, cargs := a.Clause("electronic_transaction")
	return s.db.Tx(ctx, func(tx *sql.Tx) error {
		args := append([]any{timeutil.NowString(), nullableUser(actor), timeutil.NowString(), nullableUser(actor), id, rec.Version}, cargs...)
		res, err := tx.ExecContext(ctx, `
            UPDATE electronic_transaction SET deleted_at = ?, deleted_by = ?, updated_at = ?, updated_by = ?,
                version = version + 1
            WHERE id = ? AND version = ? AND deleted_at IS NULL AND `+clause, args...)
		if err != nil {
			return fmt.Errorf("電子取引データを削除できません: %w", err)
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return biz.State("etrans_changed", "ほかの人が先に直したか、削除されています。",
				"画面を読み込み直してから、もう一度お試しください。")
		}
		if err := trash.Record(ctx, tx, trash.Entry{
			Kind: TrashKind, RecordID: id, Label: label(*rec), Reason: reason, Actor: actor,
			Prior: map[string]any{"retention_until": rec.RetentionTill},
		}); err != nil {
			return err
		}
		if err := writeHistory(ctx, tx, id, HistoryDelete, reason, map[string]any{
			"retention_until": rec.RetentionTill}, actor); err != nil {
			return err
		}
		return audit.Write(ctx, tx, actor.Entry(audit.ActionEtransDelete, TrashKind, id,
			fmt.Sprintf("電子取引データ「%s」をごみ箱へ入れました: %s", label(*rec), reason),
			map[string]any{"retention_until": rec.RetentionTill}))
	})
}

// label は、ごみ箱・履歴に出す名前。
func label(r Record) string {
	name := firstNonEmpty(r.Title, r.FileName, DocTypeLabel(r.DocType))
	return fmt.Sprintf("%s %s %s", r.TransactedOn, r.Counterparty, name)
}

// LabelOf は、記録の ID から、ごみ箱に出す名前を組み立てる（trash の種類の決まりから使う）。
func LabelOf(ctx context.Context, q store.Queryer, id int64) (string, error) {
	var r Record
	err := q.QueryRowContext(ctx, `SELECT transacted_on, counterparty, title, doc_type FROM electronic_transaction WHERE id = ?`, id).
		Scan(&r.TransactedOn, &r.Counterparty, &r.Title, &r.DocType)
	if err != nil {
		return "", err
	}
	return label(r), nil
}
