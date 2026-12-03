// Package purchase は買う側の業務（仕入先・発注・入荷検収・仕入・買掛・支払）を扱う。
//
// **販売の裏返しでは済まない。**買う側にしか無い決まりがある。
//
//  1. 数える単位が 3 つある
//     発注（頼んだ量）・入荷（届いた量）・検収（受け取ってよい量）は別々。
//     部分入荷が当たり前で、「頼んだけど来ない残り」を持ち続ける。
//  2. 検収で数が減る
//     不良・員数違いを引いた量だけが仕入に載る。
//  3. 金額は相手が決める
//     発注額と、相手の請求額が食い違う。**両方を持って差を見せる。**
//  4. 支払は 1 対 1 でない
//     まとめ払い・分割払いの両方がある。充当を別の表にして、
//     **買掛ごとの充当合計が、その買掛の金額を超えない**ようにする。
//  5. 経費精算と二重計上しやすい
//     会社が仕入先へ払うもの（買掛が立つ）と、社員の立て替え（買掛は立たない）を分ける。
//
// **在庫は二重に増減させない。**検収 1 行につき在庫の増減は 1 回だけ
// （stock_move の source_type + source_id が一意）。やり直しても 2 回入らない。
package purchase

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"gyomu/app/internal/approval"
	"gyomu/app/internal/audit"
	"gyomu/app/internal/biz"
	"gyomu/app/internal/numbering"
	"gyomu/app/internal/store"
	"gyomu/app/internal/timeutil"
)

// StateError の種類。
const (
	CodeInvalidState  = "invalid_state"
	CodeOverReceive   = "over_receive"
	CodeOverAllocate  = "over_allocate"
	CodeDoubleCount   = "double_count"
	CodeHasReceipts   = "has_receipts"
	CodeApprovalOpen  = "approval_open"
	CodeAlreadyClosed = "already_closed"
)

// Service は購買の業務。
type Service struct {
	db       *store.DB
	now      func() time.Time
	approval *approval.Engine
}

// NewService を作る。
func NewService(db *store.DB) *Service {
	return &Service{db: db, now: timeutil.Now}
}

func (s *Service) nowStr() string { return timeutil.Format(s.now()) }
func (s *Service) today() string  { return timeutil.DateIn(s.now(), timeutil.JST) }

// nowText は受け口（承認の Hook）から使う現在時刻。
// Hook は package で 1 つなので、Service の時計は使えない。
func nowText() string { return timeutil.Format(timeutil.Now()) }

// isDate は YYYY-MM-DD かどうか。
func isDate(s string) bool {
	if len(s) != 10 {
		return false
	}
	_, err := time.Parse("2006-01-02", s)
	return err == nil
}

// nullIfEmpty は空文字を NULL にする。
func nullIfEmpty(s string) any {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	return s
}

// --- 仕入先 ------------------------------------------------------------------

// Supplier は仕入先。
type Supplier struct {
	ID                 int64  `json:"id"`
	Code               string `json:"code"`
	Name               string `json:"name"`
	NameKana           string `json:"name_kana"`
	SupplierType       string `json:"supplier_type"`
	PostalCode         string `json:"postal_code"`
	Address1           string `json:"address1"`
	Address2           string `json:"address2"`
	Phone              string `json:"phone"`
	Fax                string `json:"fax"`
	Email              string `json:"email"`
	ContactDepartment  string `json:"contact_department"`
	StaffEmployeeID    *int64 `json:"staff_employee_id"`
	StaffName          string `json:"staff_name"`
	ClosingDay         int    `json:"closing_day"`
	PaymentMonthOffset int    `json:"payment_month_offset"`
	PaymentDay         int    `json:"payment_day"`
	PaymentMethod      string `json:"payment_method"`
	RegNo              string `json:"reg_no"`
	// CustomerID は、同じ会社が販売先も兼ねるときの顧客（**情報は同期しない**）
	CustomerID   *int64            `json:"customer_id"`
	CustomerName string            `json:"customer_name"`
	Note         string            `json:"note"`
	IsActive     bool              `json:"is_active"`
	Version      int               `json:"version"`
	Contacts     []SupplierContact `json:"contacts,omitempty"`
}

// SupplierContact は先方の担当者。
type SupplierContact struct {
	ID         int64  `json:"id"`
	Name       string `json:"name"`
	NameKana   string `json:"name_kana"`
	Title      string `json:"title"`
	Department string `json:"department"`
	Phone      string `json:"phone"`
	Email      string `json:"email"`
	IsPrimary  bool   `json:"is_primary"`
	Note       string `json:"note"`
}

// SupplierInput は仕入先の入力。
type SupplierInput struct {
	Name               string                 `json:"name"`
	NameKana           string                 `json:"name_kana"`
	SupplierType       string                 `json:"supplier_type"`
	PostalCode         string                 `json:"postal_code"`
	Address1           string                 `json:"address1"`
	Address2           string                 `json:"address2"`
	Phone              string                 `json:"phone"`
	Fax                string                 `json:"fax"`
	Email              string                 `json:"email"`
	ContactDepartment  string                 `json:"contact_department"`
	StaffEmployeeID    *int64                 `json:"staff_employee_id"`
	ClosingDay         int                    `json:"closing_day"`
	PaymentMonthOffset int                    `json:"payment_month_offset"`
	PaymentDay         int                    `json:"payment_day"`
	PaymentMethod      string                 `json:"payment_method"`
	RegNo              string                 `json:"reg_no"`
	CustomerID         *int64                 `json:"customer_id"`
	Note               string                 `json:"note"`
	IsActive           bool                   `json:"is_active"`
	Contacts           []SupplierContactInput `json:"contacts"`
}

// SupplierContactInput は先方の担当者の入力。
type SupplierContactInput struct {
	ID         int64  `json:"id"`
	Name       string `json:"name"`
	NameKana   string `json:"name_kana"`
	Title      string `json:"title"`
	Department string `json:"department"`
	Phone      string `json:"phone"`
	Email      string `json:"email"`
	IsPrimary  bool   `json:"is_primary"`
	Note       string `json:"note"`
}

// ListSuppliers は仕入先の一覧。
func (s *Service) ListSuppliers(ctx context.Context, keyword string, activeOnly bool) ([]Supplier, error) {
	where := []string{"s.deleted_at IS NULL"}
	args := []any{}
	if activeOnly {
		where = append(where, "s.is_active = 1")
	}
	if kw := strings.TrimSpace(keyword); kw != "" {
		where = append(where, `(s.name LIKE ? ESCAPE '\' OR s.name_kana LIKE ? ESCAPE '\' OR s.code LIKE ? ESCAPE '\')`)
		like := "%" + escapeLike(kw) + "%"
		args = append(args, like, like, like)
	}
	rows, err := s.db.Read().QueryContext(ctx, `
        SELECT s.id, s.code, s.name, s.name_kana, s.supplier_type, s.postal_code, s.address1, s.address2,
               s.phone, s.fax, s.email, s.contact_department, s.staff_employee_id,
               COALESCE(e.last_name || ' ' || e.first_name, ''),
               s.closing_day, s.payment_month_offset, s.payment_day, s.payment_method, s.reg_no,
               s.customer_id, COALESCE(c.name,''), s.note, s.is_active, s.version
          FROM supplier s
          LEFT JOIN employee e ON e.id = s.staff_employee_id
          LEFT JOIN customer c ON c.id = s.customer_id
         WHERE `+strings.Join(where, " AND ")+`
         ORDER BY s.name_kana, s.name`, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	list := []Supplier{}
	for rows.Next() {
		sp, err := scanSupplier(rows)
		if err != nil {
			return nil, err
		}
		list = append(list, sp)
	}
	return list, rows.Err()
}

type scanner interface{ Scan(dest ...any) error }

func scanSupplier(row scanner) (Supplier, error) {
	var sp Supplier
	var active int
	err := row.Scan(&sp.ID, &sp.Code, &sp.Name, &sp.NameKana, &sp.SupplierType, &sp.PostalCode,
		&sp.Address1, &sp.Address2, &sp.Phone, &sp.Fax, &sp.Email, &sp.ContactDepartment,
		&sp.StaffEmployeeID, &sp.StaffName, &sp.ClosingDay, &sp.PaymentMonthOffset, &sp.PaymentDay,
		&sp.PaymentMethod, &sp.RegNo, &sp.CustomerID, &sp.CustomerName, &sp.Note, &active, &sp.Version)
	sp.IsActive = active == 1
	return sp, err
}

// GetSupplier は仕入先 1 件（担当者つき）。
func (s *Service) GetSupplier(ctx context.Context, id int64) (*Supplier, error) {
	row := s.db.Read().QueryRowContext(ctx, `
        SELECT s.id, s.code, s.name, s.name_kana, s.supplier_type, s.postal_code, s.address1, s.address2,
               s.phone, s.fax, s.email, s.contact_department, s.staff_employee_id,
               COALESCE(e.last_name || ' ' || e.first_name, ''),
               s.closing_day, s.payment_month_offset, s.payment_day, s.payment_method, s.reg_no,
               s.customer_id, COALESCE(c.name,''), s.note, s.is_active, s.version
          FROM supplier s
          LEFT JOIN employee e ON e.id = s.staff_employee_id
          LEFT JOIN customer c ON c.id = s.customer_id
         WHERE s.id = ? AND s.deleted_at IS NULL`, id)
	sp, err := scanSupplier(row)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.Read().QueryContext(ctx, `
        SELECT id, name, name_kana, title, department, phone, email, is_primary, note
          FROM supplier_contact WHERE supplier_id = ? AND deleted_at IS NULL
         ORDER BY is_primary DESC, id`, id)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	sp.Contacts = []SupplierContact{}
	for rows.Next() {
		var c SupplierContact
		var primary int
		if err := rows.Scan(&c.ID, &c.Name, &c.NameKana, &c.Title, &c.Department,
			&c.Phone, &c.Email, &primary, &c.Note); err != nil {
			return nil, err
		}
		c.IsPrimary = primary == 1
		sp.Contacts = append(sp.Contacts, c)
	}
	return &sp, rows.Err()
}

// SaveSupplier は仕入先を作る・直す。
func (s *Service) SaveSupplier(ctx context.Context, id int64, in SupplierInput, actor biz.Actor) (int64, error) {
	if err := validateSupplier(in); err != nil {
		return 0, err
	}
	var outID int64
	err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		now := s.nowStr()
		if id > 0 {
			if _, err := tx.ExecContext(ctx, `
                UPDATE supplier SET name = ?, name_kana = ?, supplier_type = ?, postal_code = ?,
                       address1 = ?, address2 = ?, phone = ?, fax = ?, email = ?, contact_department = ?,
                       staff_employee_id = ?, closing_day = ?, payment_month_offset = ?, payment_day = ?,
                       payment_method = ?, reg_no = ?, customer_id = ?, note = ?, is_active = ?,
                       updated_at = ?, updated_by = ?, version = version + 1
                 WHERE id = ? AND deleted_at IS NULL`,
				in.Name, in.NameKana, orDefault(in.SupplierType, "corporate"), in.PostalCode,
				in.Address1, in.Address2, in.Phone, in.Fax, in.Email, in.ContactDepartment,
				in.StaffEmployeeID, in.ClosingDay, in.PaymentMonthOffset, in.PaymentDay,
				orDefault(in.PaymentMethod, "bank"), in.RegNo, in.CustomerID, in.Note, boolInt(in.IsActive),
				now, actor.UserID, id); err != nil {
				return err
			}
			outID = id
		} else {
			code, err := numbering.NextWithRetry(ctx, tx, "supplier", s.now(), 4)
			if err != nil {
				return err
			}
			res, err := tx.ExecContext(ctx, `
                INSERT INTO supplier (code, name, name_kana, supplier_type, postal_code, address1, address2,
                        phone, fax, email, contact_department, staff_employee_id, closing_day,
                        payment_month_offset, payment_day, payment_method, reg_no, customer_id, note, is_active,
                        created_at, created_by, updated_at, updated_by)
                VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
				code, in.Name, in.NameKana, orDefault(in.SupplierType, "corporate"), in.PostalCode,
				in.Address1, in.Address2, in.Phone, in.Fax, in.Email, in.ContactDepartment,
				in.StaffEmployeeID, in.ClosingDay, in.PaymentMonthOffset, in.PaymentDay,
				orDefault(in.PaymentMethod, "bank"), in.RegNo, in.CustomerID, in.Note, boolInt(in.IsActive),
				now, actor.UserID, now, actor.UserID)
			if err != nil {
				return err
			}
			outID, _ = res.LastInsertId()
		}
		if err := saveSupplierContacts(ctx, tx, outID, in.Contacts, now); err != nil {
			return err
		}
		what := "登録"
		if id > 0 {
			what = "変更"
		}
		return audit.Write(ctx, tx, actor.Entry(audit.ActionUpdate, "supplier", outID,
			"仕入先「"+in.Name+"」を"+what+"しました", nil))
	})
	return outID, err
}

func saveSupplierContacts(ctx context.Context, tx *sql.Tx, supplierID int64, in []SupplierContactInput, now string) error {
	keep := map[int64]bool{}
	for _, c := range in {
		if strings.TrimSpace(c.Name) == "" {
			continue
		}
		if c.ID > 0 {
			keep[c.ID] = true
			if _, err := tx.ExecContext(ctx, `
                UPDATE supplier_contact SET name = ?, name_kana = ?, title = ?, department = ?,
                       phone = ?, email = ?, is_primary = ?, note = ?, updated_at = ?
                 WHERE id = ? AND supplier_id = ?`,
				c.Name, c.NameKana, c.Title, c.Department, c.Phone, c.Email, boolInt(c.IsPrimary), c.Note,
				now, c.ID, supplierID); err != nil {
				return err
			}
			continue
		}
		res, err := tx.ExecContext(ctx, `
            INSERT INTO supplier_contact (supplier_id, name, name_kana, title, department, phone, email,
                    is_primary, note, created_at, updated_at)
            VALUES (?,?,?,?,?,?,?,?,?,?,?)`,
			supplierID, c.Name, c.NameKana, c.Title, c.Department, c.Phone, c.Email,
			boolInt(c.IsPrimary), c.Note, now, now)
		if err != nil {
			return err
		}
		newID, _ := res.LastInsertId()
		keep[newID] = true
	}
	rows, err := tx.QueryContext(ctx,
		`SELECT id FROM supplier_contact WHERE supplier_id = ? AND deleted_at IS NULL`, supplierID)
	if err != nil {
		return err
	}
	var gone []int64
	for rows.Next() {
		var cid int64
		if err := rows.Scan(&cid); err != nil {
			_ = rows.Close()
			return err
		}
		if !keep[cid] {
			gone = append(gone, cid)
		}
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, cid := range gone {
		if _, err := tx.ExecContext(ctx,
			`UPDATE supplier_contact SET deleted_at = ? WHERE id = ?`, now, cid); err != nil {
			return err
		}
	}
	return nil
}

// DeleteSupplier は仕入先を消す（発注・仕入があるものは消さない）。
func (s *Service) DeleteSupplier(ctx context.Context, id int64, actor biz.Actor) error {
	return s.db.Tx(ctx, func(tx *sql.Tx) error {
		var n int
		if err := tx.QueryRowContext(ctx, `
            SELECT (SELECT COUNT(*) FROM purchase_order WHERE supplier_id = ? AND deleted_at IS NULL)
                 + (SELECT COUNT(*) FROM purchase WHERE supplier_id = ?)`, id, id).Scan(&n); err != nil {
			return err
		}
		if n > 0 {
			return biz.State(CodeInvalidState, "この仕入先には発注や仕入があるため、消せません。",
				"これから使わないときは「取引しない」にしてください。記録は残ります。")
		}
		now := s.nowStr()
		if _, err := tx.ExecContext(ctx,
			`UPDATE supplier SET deleted_at = ?, updated_at = ?, updated_by = ? WHERE id = ?`,
			now, now, actor.UserID, id); err != nil {
			return err
		}
		return audit.Write(ctx, tx, actor.Entry(audit.ActionDelete, "supplier", id, "仕入先を削除しました", nil))
	})
}

func validateSupplier(in SupplierInput) error {
	f := map[string]string{}
	if strings.TrimSpace(in.Name) == "" {
		f["name"] = "仕入先の名前を入れてください。"
	}
	if in.ClosingDay < 1 || in.ClosingDay > 31 {
		f["closing_day"] = "締日は 1〜31 で入れてください（31 は月末）。"
	}
	if in.PaymentMonthOffset < 0 || in.PaymentMonthOffset > 6 {
		f["payment_month_offset"] = "支払月は 0〜6 で入れてください。"
	}
	if in.PaymentDay < 1 || in.PaymentDay > 31 {
		f["payment_day"] = "支払日は 1〜31 で入れてください（31 は月末）。"
	}
	if in.RegNo != "" && !validRegNo(in.RegNo) {
		f["reg_no"] = "登録番号は T と数字 13 桁で入れてください（例: T1234567890123）。"
	}
	if len(f) > 0 {
		return biz.Invalid(f)
	}
	return nil
}

// validRegNo は適格請求書発行事業者の登録番号の形（T + 数字 13 桁）。
func validRegNo(s string) bool {
	s = strings.TrimSpace(strings.ToUpper(s))
	if len(s) != 14 || s[0] != 'T' {
		return false
	}
	for _, r := range s[1:] {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func orDefault(v, def string) string {
	if strings.TrimSpace(v) == "" {
		return def
	}
	return v
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func escapeLike(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}

func isUniqueErr(err error) bool {
	return err != nil && strings.Contains(strings.ToLower(err.Error()), "unique")
}

func isNoRows(err error) bool { return errors.Is(err, sql.ErrNoRows) }
