package sales

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"gyomu/app/internal/salesscope"
	"gyomu/app/internal/store"
	"gyomu/app/internal/timeutil"
)

// Customer は顧客。
type Customer struct {
	ID                 int64  `json:"id"`
	Code               string `json:"code"`
	Name               string `json:"name"`
	NameKana           string `json:"name_kana"`
	CustomerType       string `json:"customer_type"`
	PostalCode         string `json:"postal_code"`
	Address1           string `json:"address1"`
	Address2           string `json:"address2"`
	Phone              string `json:"phone"`
	Fax                string `json:"fax"`
	Email              string `json:"email"`
	ContactDepartment  string `json:"contact_department"`
	StaffEmployeeID    *int64 `json:"staff_employee_id"`
	StaffName          string `json:"staff_name,omitempty"`
	DepartmentID       *int64 `json:"department_id"`
	DepartmentName     string `json:"department_name"`
	ClosingDay         int    `json:"closing_day"`
	PaymentMonthOffset int    `json:"payment_month_offset"`
	PaymentDay         int    `json:"payment_day"`
	Note               string `json:"note"`
	IsActive           bool   `json:"is_active"`
	Version            int    `json:"version"`

	// 一覧で「取引の状況」を示すための集計
	OpenOrderCount int   `json:"open_order_count,omitempty"`
	UnpaidAmount   int64 `json:"unpaid_amount,omitempty"`
}

// CustomerContact は先方の担当者。
type CustomerContact struct {
	ID         int64  `json:"id"`
	CustomerID int64  `json:"customer_id"`
	Name       string `json:"name"`
	NameKana   string `json:"name_kana"`
	Title      string `json:"title"`
	Department string `json:"department"`
	Phone      string `json:"phone"`
	Mobile     string `json:"mobile"`
	Email      string `json:"email"`
	IsPrimary  bool   `json:"is_primary"`
	Note       string `json:"note"`
	Version    int    `json:"version"`
}

// CustomerActivity は対応履歴。
type CustomerActivity struct {
	ID          int64  `json:"id"`
	CustomerID  int64  `json:"customer_id"`
	ContactID   *int64 `json:"contact_id"`
	ContactName string `json:"contact_name,omitempty"`
	OccurredOn  string `json:"occurred_on"`
	Kind        string `json:"kind"`
	Summary     string `json:"summary"`
	Detail      string `json:"detail"`
	EmployeeID  *int64 `json:"employee_id"`
	StaffName   string `json:"staff_name,omitempty"`
	Version     int    `json:"version"`
}

// DuplicateCandidate は重複しているかもしれない顧客。
type DuplicateCandidate struct {
	ID     int64  `json:"id"`
	Code   string `json:"code"`
	Name   string `json:"name"`
	Phone  string `json:"phone"`
	Reason string `json:"reason"`
}

// CustomerFilter は顧客一覧の条件。
type CustomerFilter struct {
	Keyword    string
	OnlyActive bool
	// DepartmentID は担当部署での絞り込み（0 は指定なし、-1 は全社共通だけ）
	DepartmentID int64
	Limit        int
	Offset       int
	// Sort は並べ替えの指定（CustomerSort の項目。ゼロ値はいつもの並び順）
	Sort SortSpec
	// Access は見られるお客様の範囲。OrderAccess・InvoiceAccess は一覧に出す
	// 「進行中の受注の件数」「未入金の額」を数える伝票の範囲（見られない伝票の金額を出さないため）
	Access        salesscope.Access
	OrderAccess   salesscope.Access
	InvoiceAccess salesscope.Access
}

// ListCustomers は顧客の一覧を返す。
func ListCustomers(ctx context.Context, q store.Queryer, f CustomerFilter) ([]Customer, int, error) {
	scope, scopeArgs := f.Access.Clause(salesscope.Customer, "c")
	where := []string{"c.deleted_at IS NULL", scope}
	args := append([]any{}, scopeArgs...)

	if keyword := strings.TrimSpace(f.Keyword); keyword != "" {
		where = append(where, `(c.name LIKE ? OR c.name_kana LIKE ? OR c.code LIKE ?
            OR c.phone LIKE ? OR c.address1 LIKE ?)`)
		like := "%" + keyword + "%"
		args = append(args, like, like, like, like, like)
	}
	if f.OnlyActive {
		where = append(where, "c.is_active = 1")
	}
	switch {
	case f.DepartmentID > 0:
		where = append(where, "c.department_id = ?")
		args = append(args, f.DepartmentID)
	case f.DepartmentID < 0:
		where = append(where, "c.department_id IS NULL")
	}
	clause := strings.Join(where, " AND ")

	var total int
	if err := q.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM customer c WHERE `+clause, args...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("顧客の件数を取得できません: %w", err)
	}

	limit, offset := f.Limit, f.Offset
	if limit <= 0 || limit > 500 {
		limit = 50
	}
	if offset < 0 {
		offset = 0
	}

	orderScope, orderArgs := f.OrderAccess.Clause(salesscope.Order, "so")
	invScope, invArgs := f.InvoiceAccess.Clause(salesscope.Invoice, "i")
	qargs := append(append(append([]any{}, orderArgs...), invArgs...), args...)
	rows, err := q.QueryContext(ctx, `
        SELECT c.id, c.code, c.name, c.name_kana, c.customer_type,
               c.postal_code, c.address1, c.address2, c.phone, c.fax, c.email,
               c.contact_department, c.staff_employee_id,
               COALESCE(e.last_name || ' ' || e.first_name, ''),
               c.department_id, COALESCE(dp.name, ''),
               c.closing_day, c.payment_month_offset, c.payment_day,
               c.note, c.is_active, c.version,
               (SELECT COUNT(*) FROM sales_order so
                WHERE so.customer_id = c.id AND so.deleted_at IS NULL
                  AND so.status IN ('open','delivering') AND `+orderScope+`) AS open_orders,
               (SELECT COALESCE(SUM(i.total - i.credited_amount - i.paid_amount), 0) FROM invoice i
                WHERE i.customer_id = c.id AND i.deleted_at IS NULL
                  AND i.status = 'issued' AND i.total - i.credited_amount > i.paid_amount AND `+invScope+`) AS unpaid
        FROM customer c
        LEFT JOIN employee e ON e.id = c.staff_employee_id AND e.deleted_at IS NULL
        LEFT JOIN department dp ON dp.id = c.department_id
        WHERE `+clause+`
        ORDER BY `+CustomerSort.OrderBy(f.Sort)+`
        LIMIT ? OFFSET ?`, append(qargs, limit, offset)...)
	if err != nil {
		return nil, 0, fmt.Errorf("顧客一覧を取得できません: %w", err)
	}
	defer func() { _ = rows.Close() }()

	list := []Customer{}
	for rows.Next() {
		var c Customer
		var active int
		if err := rows.Scan(&c.ID, &c.Code, &c.Name, &c.NameKana, &c.CustomerType,
			&c.PostalCode, &c.Address1, &c.Address2, &c.Phone, &c.Fax, &c.Email,
			&c.ContactDepartment, &c.StaffEmployeeID, &c.StaffName,
			&c.DepartmentID, &c.DepartmentName,
			&c.ClosingDay, &c.PaymentMonthOffset, &c.PaymentDay,
			&c.Note, &active, &c.Version, &c.OpenOrderCount, &c.UnpaidAmount); err != nil {
			return nil, 0, err
		}
		c.IsActive = active == 1
		list = append(list, c)
	}
	return list, total, rows.Err()
}

// GetCustomer は 1 件取得する（見てよいかは呼び出し側で確かめる）。
func GetCustomer(ctx context.Context, q store.Queryer, id int64) (*Customer, error) {
	var c Customer
	var active int
	err := q.QueryRowContext(ctx, `
        SELECT c.id, c.code, c.name, c.name_kana, c.customer_type,
               c.postal_code, c.address1, c.address2, c.phone, c.fax, c.email,
               c.contact_department, c.staff_employee_id,
               COALESCE(e.last_name || ' ' || e.first_name, ''),
               c.department_id, COALESCE(dp.name, ''),
               c.closing_day, c.payment_month_offset, c.payment_day,
               c.note, c.is_active, c.version
        FROM customer c
        LEFT JOIN employee e ON e.id = c.staff_employee_id AND e.deleted_at IS NULL
        LEFT JOIN department dp ON dp.id = c.department_id
        WHERE c.id = ? AND c.deleted_at IS NULL`, id).
		Scan(&c.ID, &c.Code, &c.Name, &c.NameKana, &c.CustomerType,
			&c.PostalCode, &c.Address1, &c.Address2, &c.Phone, &c.Fax, &c.Email,
			&c.ContactDepartment, &c.StaffEmployeeID, &c.StaffName,
			&c.DepartmentID, &c.DepartmentName,
			&c.ClosingDay, &c.PaymentMonthOffset, &c.PaymentDay,
			&c.Note, &active, &c.Version)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, store.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	c.IsActive = active == 1
	return &c, nil
}

// FindDuplicateCandidates は「同じ会社を二重に登録していないか」を調べる。
//
// 完全一致だけでなく、記号や法人格の表記ゆれを吸収して比較する。
// 見つかっても登録は止めず、画面で確認を促すために使う。
//
// 見られる範囲（access）の外のお客様は、名前・コードを返さず件数（hidden）だけを返す。
// ほかの部署がすでに登録していることに気づけるようにしつつ、中身は見せないため。
func FindDuplicateCandidates(ctx context.Context, q store.Queryer, name, phone string, excludeID int64, access salesscope.Access) (out []DuplicateCandidate, hidden int, err error) {
	out = []DuplicateCandidate{}
	seen := map[int64]bool{}
	scope, scopeArgs := access.Clause(salesscope.Customer, "c")

	add := func(id int64, code, cname, cphone, reason string, visible bool) {
		if id == excludeID || seen[id] {
			return
		}
		seen[id] = true
		if !visible {
			hidden++
			return
		}
		out = append(out, DuplicateCandidate{ID: id, Code: code, Name: cname, Phone: cphone, Reason: reason})
	}
	scan := func(query string, match func(cname, cphone string) (string, bool)) error {
		rows, err := q.QueryContext(ctx, query, scopeArgs...)
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var id int64
			var code, cname, cphone string
			var visible bool
			if err := rows.Scan(&id, &code, &cname, &cphone, &visible); err != nil {
				return err
			}
			if reason, ok := match(cname, cphone); ok {
				add(id, code, cname, cphone, reason, visible)
			}
		}
		return rows.Err()
	}

	// 1) 電話番号の一致（記号を除いて比較）
	if p := normalizePhone(phone); p != "" {
		if err := scan(`SELECT c.id, c.code, c.name, c.phone, CASE WHEN `+scope+` THEN 1 ELSE 0 END FROM customer c
            WHERE c.deleted_at IS NULL AND c.phone <> ''`, func(_, cphone string) (string, bool) {
			return "電話番号が同じです", normalizePhone(cphone) == p
		}); err != nil {
			return nil, 0, err
		}
	}

	// 2) 会社名の一致（株式会社・空白・記号を除いて比較）
	if n := normalizeCompanyName(name); n != "" {
		if err := scan(`SELECT c.id, c.code, c.name, c.phone, CASE WHEN `+scope+` THEN 1 ELSE 0 END FROM customer c
            WHERE c.deleted_at IS NULL`, func(cname, _ string) (string, bool) {
			return "会社名がほぼ同じです", normalizeCompanyName(cname) == n
		}); err != nil {
			return nil, 0, err
		}
	}

	return out, hidden, nil
}

// normalizePhone は電話番号から記号を落とす。
func normalizePhone(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r >= '0' && r <= '9' {
			b.WriteRune(r)
		}
		// 全角数字も拾う
		if r >= '０' && r <= '９' {
			b.WriteRune('0' + (r - '０'))
		}
	}
	return b.String()
}

// normalizeCompanyName は会社名の表記ゆれを吸収する。
//
// 「株式会社サンプル」「サンプル株式会社」「（株）サンプル」を同じとみなす。
func normalizeCompanyName(s string) string {
	replacer := strings.NewReplacer(
		"株式会社", "", "有限会社", "", "合同会社", "", "合資会社", "", "合名会社", "",
		"（株）", "", "(株)", "", "（有）", "", "(有)", "",
		"　", "", " ", "", "・", "", "-", "", "ー", "", "－", "",
	)
	return strings.ToLower(replacer.Replace(strings.TrimSpace(s)))
}

// SaveCustomerInput は顧客の登録・更新の入力。
type SaveCustomerInput struct {
	ID                int64
	Code              string
	Name              string
	NameKana          string
	CustomerType      string
	PostalCode        string
	Address1          string
	Address2          string
	Phone             string
	Fax               string
	Email             string
	ContactDepartment string
	StaffEmployeeID   *int64
	// DepartmentID は担当部署（nil は全社共通）。DepartmentSet が false なら、
	// 登録では担当者・操作した人の部署を使い、変更では今の担当部署のままにする
	DepartmentID       *int64
	DepartmentSet      bool
	ClosingDay         int
	PaymentMonthOffset int
	PaymentDay         int
	Note               string
	IsActive           bool
	Version            int
	ActorUserID        int64
}

// ValidateCustomer は入力を検証し、項目ごとのエラーを返す。
func ValidateCustomer(in SaveCustomerInput) map[string]string {
	errs := map[string]string{}

	if strings.TrimSpace(in.Name) == "" {
		errs["name"] = "会社名（屋号）を入力してください。"
	}
	switch in.CustomerType {
	case "corporate", "individual", "other":
	default:
		errs["customer_type"] = "区分を選んでください。"
	}
	if in.ClosingDay < 1 || in.ClosingDay > 31 {
		errs["closing_day"] = "締日は 1〜31 で指定してください（31 は月末）。"
	}
	if in.PaymentDay < 1 || in.PaymentDay > 31 {
		errs["payment_day"] = "入金予定日は 1〜31 で指定してください（31 は月末）。"
	}
	if in.PaymentMonthOffset < 0 || in.PaymentMonthOffset > 6 {
		errs["payment_month_offset"] = "何か月後かは 0〜6 で指定してください。"
	}
	return errs
}

// InsertCustomer は顧客を登録する。code が空なら採番する。
func InsertCustomer(ctx context.Context, tx *sql.Tx, in SaveCustomerInput) (int64, error) {
	now := timeutil.NowString()

	res, err := tx.ExecContext(ctx, `
        INSERT INTO customer
            (code, name, name_kana, customer_type, postal_code, address1, address2,
             phone, fax, email, contact_department, staff_employee_id, department_id,
             closing_day, payment_month_offset, payment_day, note, is_active,
             created_at, created_by, updated_at, updated_by)
        VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		in.Code, in.Name, in.NameKana, in.CustomerType, in.PostalCode, in.Address1, in.Address2,
		in.Phone, in.Fax, in.Email, in.ContactDepartment, in.StaffEmployeeID, nullDept(in.DepartmentID),
		in.ClosingDay, in.PaymentMonthOffset, in.PaymentDay, in.Note, boolToInt(in.IsActive),
		now, in.ActorUserID, now, in.ActorUserID)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// UpdateCustomer は顧客を更新する。版が合わなければ store.ErrConflict。
func UpdateCustomer(ctx context.Context, tx *sql.Tx, in SaveCustomerInput) error {
	res, err := tx.ExecContext(ctx, `
        UPDATE customer SET
            code = ?, name = ?, name_kana = ?, customer_type = ?,
            postal_code = ?, address1 = ?, address2 = ?,
            phone = ?, fax = ?, email = ?, contact_department = ?, staff_employee_id = ?,
            department_id = CASE WHEN ? THEN ? ELSE department_id END,
            closing_day = ?, payment_month_offset = ?, payment_day = ?,
            note = ?, is_active = ?,
            updated_at = ?, updated_by = ?, version = version + 1
        WHERE id = ? AND deleted_at IS NULL AND version = ?`,
		in.Code, in.Name, in.NameKana, in.CustomerType,
		in.PostalCode, in.Address1, in.Address2,
		in.Phone, in.Fax, in.Email, in.ContactDepartment, in.StaffEmployeeID,
		in.DepartmentSet, nullDept(in.DepartmentID),
		in.ClosingDay, in.PaymentMonthOffset, in.PaymentDay,
		in.Note, boolToInt(in.IsActive),
		timeutil.NowString(), in.ActorUserID, in.ID, in.Version)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		var exists int
		if err := tx.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM customer WHERE id = ? AND deleted_at IS NULL`, in.ID).Scan(&exists); err != nil {
			return err
		}
		if exists == 0 {
			return store.ErrNotFound
		}
		return store.ErrConflict
	}
	return nil
}

// ListContacts は先方の担当者を返す。
func ListContacts(ctx context.Context, q store.Queryer, customerID int64) ([]CustomerContact, error) {
	rows, err := q.QueryContext(ctx, `
        SELECT id, customer_id, name, name_kana, title, department,
               phone, mobile, email, is_primary, note, version
        FROM customer_contact
        WHERE customer_id = ? AND deleted_at IS NULL
        ORDER BY is_primary DESC, name_kana, id`, customerID)
	if err != nil {
		return nil, fmt.Errorf("担当者を取得できません: %w", err)
	}
	defer func() { _ = rows.Close() }()

	list := []CustomerContact{}
	for rows.Next() {
		var c CustomerContact
		var primary int
		if err := rows.Scan(&c.ID, &c.CustomerID, &c.Name, &c.NameKana, &c.Title, &c.Department,
			&c.Phone, &c.Mobile, &c.Email, &primary, &c.Note, &c.Version); err != nil {
			return nil, err
		}
		c.IsPrimary = primary == 1
		list = append(list, c)
	}
	return list, rows.Err()
}

// ListActivities は対応履歴を新しい順に返す。
func ListActivities(ctx context.Context, q store.Queryer, customerID int64, limit int) ([]CustomerActivity, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := q.QueryContext(ctx, `
        SELECT a.id, a.customer_id, a.contact_id, COALESCE(cc.name, ''),
               a.occurred_on, a.kind, a.summary, a.detail, a.employee_id,
               COALESCE(e.last_name || ' ' || e.first_name, ''), a.version
        FROM customer_activity a
        LEFT JOIN customer_contact cc ON cc.id = a.contact_id
        LEFT JOIN employee e ON e.id = a.employee_id
        WHERE a.customer_id = ? AND a.deleted_at IS NULL
        ORDER BY a.occurred_on DESC, a.id DESC
        LIMIT ?`, customerID, limit)
	if err != nil {
		return nil, fmt.Errorf("対応履歴を取得できません: %w", err)
	}
	defer func() { _ = rows.Close() }()

	list := []CustomerActivity{}
	for rows.Next() {
		var a CustomerActivity
		if err := rows.Scan(&a.ID, &a.CustomerID, &a.ContactID, &a.ContactName,
			&a.OccurredOn, &a.Kind, &a.Summary, &a.Detail, &a.EmployeeID,
			&a.StaffName, &a.Version); err != nil {
			return nil, err
		}
		list = append(list, a)
	}
	return list, rows.Err()
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
