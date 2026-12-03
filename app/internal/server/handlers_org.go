package server

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"

	"gyomu/app/internal/audit"
	"gyomu/app/internal/auth"
	"gyomu/app/internal/httpx"
	"gyomu/app/internal/rbac"
	"gyomu/app/internal/store"
	"gyomu/app/internal/timeutil"
	"gyomu/app/internal/trash"
)

// ---------------------------------------------------------------------------
// 会社情報
// ---------------------------------------------------------------------------

type companyDTO struct {
	ID                        int64  `json:"id"`
	Name                      string `json:"name"`
	NameKana                  string `json:"name_kana"`
	PostalCode                string `json:"postal_code"`
	Address1                  string `json:"address1"`
	Address2                  string `json:"address2"`
	Phone                     string `json:"phone"`
	Fax                       string `json:"fax"`
	Email                     string `json:"email"`
	Representative            string `json:"representative"`
	InvoiceRegistrationNumber string `json:"invoice_registration_number"`
	FiscalYearStartMonth      int    `json:"fiscal_year_start_month"`
	ClosingDay                int    `json:"closing_day"`
	Timezone                  string `json:"timezone"`
	TaxRounding               string `json:"tax_rounding"`
	// BankAccount は請求書に載せる振込先（自由記入）。
	// 送られてこなかった場合は変更しない（古い画面から保存しても消えないように）。
	BankAccount *string `json:"bank_account"`
	Version     int     `json:"version"`
}

func (s *Server) handleGetCompany(w http.ResponseWriter, r *http.Request) error {
	var c companyDTO
	var bank string
	err := s.db.Read().QueryRowContext(r.Context(), `
        SELECT id, name, name_kana, postal_code, address1, address2, phone, fax, email,
               representative, invoice_registration_number, fiscal_year_start_month,
               closing_day, timezone, tax_rounding, bank_account, version
        FROM company WHERE id = 1`).
		Scan(&c.ID, &c.Name, &c.NameKana, &c.PostalCode, &c.Address1, &c.Address2,
			&c.Phone, &c.Fax, &c.Email, &c.Representative, &c.InvoiceRegistrationNumber,
			&c.FiscalYearStartMonth, &c.ClosingDay, &c.Timezone, &c.TaxRounding, &bank, &c.Version)
	if errors.Is(err, sql.ErrNoRows) {
		return httpx.NotFound("会社情報")
	}
	if err != nil {
		return err
	}
	c.BankAccount = &bank
	httpx.WriteJSON(w, http.StatusOK, c)
	return nil
}

// invoiceRegNoRE は適格請求書発行事業者の登録番号（T と数字 13 桁。消費税法 57 条の 2）。
var invoiceRegNoRE = regexp.MustCompile(`^T[0-9]{13}$`)

// normalizeRegistrationNumber は、登録番号の入力を整える（全角の数字と T を半角にし、空白と区切りを取る）。
func normalizeRegistrationNumber(v string) string {
	var b strings.Builder
	for _, r := range v {
		switch {
		case r >= '０' && r <= '９':
			b.WriteRune(r - '０' + '0')
		case r == 'Ｔ' || r == 'ｔ' || r == 't':
			b.WriteRune('T')
		case r == ' ' || r == '\t' || r == '　' || r == '-' || r == '－' || r == '‐' || r == '−' || r == 'ー' || r == '―':
			// 空白・区切りは取る（番号そのものには含まれない）
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

func (s *Server) handleUpdateCompany(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	p := principalFrom(ctx)

	var req companyDTO
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}

	verr := httpx.UnprocessableEntity("入力内容を確認してください。")
	if strings.TrimSpace(req.Name) == "" {
		verr.WithField("name", "会社名を入力してください。")
	}
	// 適格請求書発行事業者の登録番号は「T＋数字 13 桁」。帳票にそのまま印字するため、形を確かめる（空のままにもできる）
	req.InvoiceRegistrationNumber = normalizeRegistrationNumber(req.InvoiceRegistrationNumber)
	if req.InvoiceRegistrationNumber != "" && !invoiceRegNoRE.MatchString(req.InvoiceRegistrationNumber) {
		verr.WithField("invoice_registration_number",
			"登録番号は「T」と数字 13 桁で入力してください（例: T1234567890123）。まだ登録していないときは空のままにします。")
	}
	if req.FiscalYearStartMonth < 1 || req.FiscalYearStartMonth > 12 {
		verr.WithField("fiscal_year_start_month", "1〜12 の月を選んでください。")
	}
	if req.ClosingDay < 1 || req.ClosingDay > 31 {
		verr.WithField("closing_day", "1〜31 を指定してください（31 は月末を意味します）。")
	}
	switch req.TaxRounding {
	case "floor", "ceil", "round":
	default:
		verr.WithField("tax_rounding", "端数処理は 切捨・切上・四捨五入 から選んでください。")
	}
	if len(verr.Fields) > 0 {
		return verr
	}
	// 時間帯は日本時間に固定（画面では表示だけ）。古い画面・スクリプトが別の値を送ってきても、日本時間のまま記録する
	req.Timezone = companyTimeZone

	err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `
            UPDATE company SET
                name = ?, name_kana = ?, postal_code = ?, address1 = ?, address2 = ?,
                phone = ?, fax = ?, email = ?, representative = ?,
                invoice_registration_number = ?, fiscal_year_start_month = ?,
                closing_day = ?, timezone = ?, tax_rounding = ?,
                bank_account = COALESCE(?, bank_account),
                updated_at = ?, updated_by = ?, version = version + 1
            WHERE id = 1 AND version = ?`,
			req.Name, req.NameKana, req.PostalCode, req.Address1, req.Address2,
			req.Phone, req.Fax, req.Email, req.Representative,
			req.InvoiceRegistrationNumber, req.FiscalYearStartMonth,
			req.ClosingDay, req.Timezone, req.TaxRounding, req.BankAccount,
			timeutil.NowString(), p.UserID, req.Version)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return store.ErrConflict
		}

		e := auditEntryBase(r)
		e.Action = audit.ActionUpdate
		e.TargetType = "company"
		e.Summary = "会社情報を変更しました"
		e.Detail = map[string]any{"name": req.Name, "closing_day": req.ClosingDay}
		return audit.Write(ctx, tx, e)
	})
	if err != nil {
		return err
	}
	return s.handleGetCompany(w, r)
}

// ---------------------------------------------------------------------------
// 部署
// ---------------------------------------------------------------------------

type departmentDTO struct {
	ID            int64  `json:"id"`
	Code          string `json:"code"`
	Name          string `json:"name"`
	ParentID      *int64 `json:"parent_id"`
	SortOrder     int    `json:"sort_order"`
	Version       int    `json:"version"`
	EmployeeCount int    `json:"employee_count"`
}

func (s *Server) handleListDepartments(w http.ResponseWriter, r *http.Request) error {
	rows, err := s.db.Read().QueryContext(r.Context(), `
        SELECT d.id, d.code, d.name, d.parent_id, d.sort_order, d.version,
               (SELECT COUNT(*) FROM employee e
                WHERE e.department_id = d.id AND e.deleted_at IS NULL) AS employee_count
        FROM department d
        WHERE d.deleted_at IS NULL
        ORDER BY d.sort_order, d.code`)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()

	list := []departmentDTO{}
	for rows.Next() {
		var d departmentDTO
		if err := rows.Scan(&d.ID, &d.Code, &d.Name, &d.ParentID, &d.SortOrder, &d.Version, &d.EmployeeCount); err != nil {
			return err
		}
		list = append(list, d)
	}
	if err := rows.Err(); err != nil {
		return err
	}

	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": list, "total": len(list)})
	return nil
}

func (s *Server) handleCreateDepartment(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	p := principalFrom(ctx)

	var req departmentDTO
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	if err := validateDepartment(req); err != nil {
		return err
	}

	now := timeutil.NowString()
	var newID int64

	err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		// 上位部署の存在は外部キー制約で担保される
		res, err := tx.ExecContext(ctx, `
            INSERT INTO department (code, name, parent_id, sort_order, created_at, created_by, updated_at, updated_by)
            VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			req.Code, req.Name, req.ParentID, req.SortOrder, now, p.UserID, now, p.UserID)
		if err != nil {
			return duplicateOr(err, "code", "この部署コードはすでに使われています。別のコードを入力してください。")
		}
		newID, err = res.LastInsertId()
		if err != nil {
			return err
		}

		e := auditEntryBase(r)
		e.Action = audit.ActionCreate
		e.TargetType = "department"
		e.TargetID = &newID
		e.Summary = fmt.Sprintf("部署「%s」を登録しました", req.Name)
		return audit.Write(ctx, tx, e)
	})
	if err != nil {
		return err
	}

	httpx.WriteJSON(w, http.StatusCreated, map[string]any{"id": newID})
	return nil
}

func (s *Server) handleUpdateDepartment(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	p := principalFrom(ctx)

	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	var req departmentDTO
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	if err := validateDepartment(req); err != nil {
		return err
	}
	if req.ParentID != nil && *req.ParentID == id {
		return httpx.UnprocessableEntity("自分自身を上位部署にはできません。").
			WithField("parent_id", "別の部署を選んでください。")
	}

	err = s.db.Tx(ctx, func(tx *sql.Tx) error {
		if req.ParentID != nil {
			// 循環参照の防止: 指定した親が自分の配下にないか確認する
			descendants, err := rbac.DescendantDepartmentIDs(ctx, tx, id)
			if err != nil {
				return err
			}
			for _, d := range descendants {
				if d == *req.ParentID {
					return httpx.UnprocessableEntity("配下の部署を上位部署にはできません。").
						WithField("parent_id", "部署の階層が循環してしまいます。別の部署を選んでください。")
				}
			}
		}

		res, err := tx.ExecContext(ctx, `
            UPDATE department SET code = ?, name = ?, parent_id = ?, sort_order = ?,
                                  updated_at = ?, updated_by = ?, version = version + 1
            WHERE id = ? AND deleted_at IS NULL AND version = ?`,
			req.Code, req.Name, req.ParentID, req.SortOrder,
			timeutil.NowString(), p.UserID, id, req.Version)
		if err != nil {
			return duplicateOr(err, "code", "この部署コードはすでに使われています。")
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return conflictOrNotFound(ctx, tx, "department", id)
		}

		e := auditEntryBase(r)
		e.Action = audit.ActionUpdate
		e.TargetType = "department"
		e.TargetID = &id
		e.Summary = fmt.Sprintf("部署「%s」を変更しました", req.Name)
		return audit.Write(ctx, tx, e)
	})
	if err != nil {
		return err
	}

	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
	return nil
}

// handleDeleteDepartment は部署を削除する（ごみ箱へ）。
func (s *Server) handleDeleteDepartment(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	return s.trashDelete(w, r, trash.KindDepartment, id)
}

// deleteDepartment は部署を論理削除し、ごみ箱に入れる（所属する社員・配下の部署があれば削除しない）。
func (s *Server) deleteDepartment(r *http.Request, id int64) error {
	ctx := r.Context()
	p := principalFrom(ctx)

	return s.db.Tx(ctx, func(tx *sql.Tx) error {
		// 所属社員が居る部署は削除させない（社員が宙に浮くため）
		var employees int
		if err := tx.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM employee WHERE department_id = ? AND deleted_at IS NULL`, id).
			Scan(&employees); err != nil {
			return err
		}
		if employees > 0 {
			return httpx.UnprocessableEntity(
				fmt.Sprintf("この部署には %d 名の社員が所属しているため削除できません。", employees)).
				WithField("department", "先に社員を別の部署へ移動してください。")
		}

		var children int
		if err := tx.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM department WHERE parent_id = ? AND deleted_at IS NULL`, id).
			Scan(&children); err != nil {
			return err
		}
		if children > 0 {
			return httpx.UnprocessableEntity("配下に部署があるため削除できません。先に下位の部署を移動または削除してください。")
		}

		var name string
		if err := tx.QueryRowContext(ctx,
			`SELECT name FROM department WHERE id = ? AND deleted_at IS NULL`, id).Scan(&name); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return store.ErrNotFound
			}
			return err
		}

		if _, err := tx.ExecContext(ctx, `
            UPDATE department SET deleted_at = ?, updated_at = ?, updated_by = ?, version = version + 1
            WHERE id = ? AND deleted_at IS NULL`,
			timeutil.NowString(), timeutil.NowString(), p.UserID, id); err != nil {
			return err
		}
		if err := trash.Record(ctx, tx, trash.Entry{Kind: trash.KindDepartment, RecordID: id, Label: name, Actor: bizActor(r)}); err != nil {
			return err
		}

		e := auditEntryBase(r)
		e.Action = audit.ActionDelete
		e.TargetType = "department"
		e.TargetID = &id
		e.Summary = fmt.Sprintf("部署「%s」を削除しました（ごみ箱へ）", name)
		return audit.Write(ctx, tx, e)
	})
}

func validateDepartment(d departmentDTO) error {
	verr := httpx.UnprocessableEntity("入力内容を確認してください。")
	if strings.TrimSpace(d.Code) == "" {
		verr.WithField("code", "部署コードを入力してください。")
	}
	if strings.TrimSpace(d.Name) == "" {
		verr.WithField("name", "部署名を入力してください。")
	}
	if len(verr.Fields) > 0 {
		return verr
	}
	return nil
}

// ---------------------------------------------------------------------------
// 社員
// ---------------------------------------------------------------------------

type employeeDTO struct {
	ID             int64  `json:"id"`
	EmployeeNo     string `json:"employee_no"`
	LastName       string `json:"last_name"`
	FirstName      string `json:"first_name"`
	LastNameKana   string `json:"last_name_kana"`
	FirstNameKana  string `json:"first_name_kana"`
	DepartmentID   *int64 `json:"department_id"`
	DepartmentName string `json:"department_name,omitempty"`
	Position       string `json:"position"`
	Phone          string `json:"phone"`
	Mobile         string `json:"mobile"`
	Email          string `json:"email"`
	HiredOn        string `json:"hired_on"`
	RetiredOn      string `json:"retired_on"`
	EmploymentType string `json:"employment_type"`
	Status         string `json:"status"`
	Version        int    `json:"version"`

	// 管理者限定項目。権限が無い場合は応答に含めない。
	BirthDate                *string `json:"birth_date,omitempty"`
	EmergencyContactName     *string `json:"emergency_contact_name,omitempty"`
	EmergencyContactRelation *string `json:"emergency_contact_relation,omitempty"`
	EmergencyContactPhone    *string `json:"emergency_contact_phone,omitempty"`
	Note                     *string `json:"note,omitempty"`
}

func (s *Server) handleListEmployees(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	p := principalFrom(ctx)

	scope, err := p.Require(rbac.PermEmployeeRead)
	if err != nil {
		return err
	}
	vis, err := p.Resolve(ctx, s.db.Read(), scope)
	if err != nil {
		return err
	}

	// 部署スコープを SQL の条件へ落とし込む（取得後に絞らない）
	scopeClause, scopeArgs := vis.DepartmentFilter("e.department_id", "e.id")

	where := []string{"e.deleted_at IS NULL", scopeClause}
	args := append([]any{}, scopeArgs...)

	if q := strings.TrimSpace(r.URL.Query().Get("q")); q != "" {
		where = append(where, `(e.last_name LIKE ? OR e.first_name LIKE ?
            OR e.last_name_kana LIKE ? OR e.first_name_kana LIKE ?
            OR e.employee_no LIKE ? OR e.email LIKE ?)`)
		like := "%" + q + "%"
		args = append(args, like, like, like, like, like, like)
	}
	if dept := r.URL.Query().Get("department_id"); dept != "" {
		where = append(where, "e.department_id = ?")
		args = append(args, dept)
	}
	if status := r.URL.Query().Get("status"); status != "" {
		where = append(where, "e.status = ?")
		args = append(args, status)
	}

	clause := strings.Join(where, " AND ")

	var total int
	if err := s.db.Read().QueryRowContext(ctx,
		`SELECT COUNT(*) FROM employee e WHERE `+clause, args...).Scan(&total); err != nil {
		return err
	}

	// 並べ替えは許可リスト（employeeSort）の項目だけ。知らない項目・向きは 422（利用者の入力を SQL に入れない）
	spec, err := listSort(r, employeeSort)
	if err != nil {
		return err
	}
	order := employeeSort.OrderBy(spec)

	limit := clampInt(queryInt(r, "per_page", 50), 1, 200)
	offset := clampInt(queryInt(r, "page", 1), 1, 100000)
	offset = (offset - 1) * limit

	rows, err := s.db.Read().QueryContext(ctx, `
        SELECT e.id, e.employee_no, e.last_name, e.first_name, e.last_name_kana, e.first_name_kana,
               e.department_id, COALESCE(d.name, ''), e.position, e.phone, e.mobile, e.email,
               COALESCE(e.hired_on,''), COALESCE(e.retired_on,''), e.employment_type, e.status, e.version,
               COALESCE(e.birth_date,''), e.emergency_contact_name, e.emergency_contact_relation,
               e.emergency_contact_phone, e.note
        FROM employee e
        LEFT JOIN department d ON d.id = e.department_id
        WHERE `+clause+`
        ORDER BY `+order+`
        LIMIT ? OFFSET ?`, append(args, limit, offset)...)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()

	showConfidential := p.Has(rbac.PermEmployeeConfidential)
	list := []employeeDTO{}
	for rows.Next() {
		e, err := scanEmployee(rows, showConfidential)
		if err != nil {
			return err
		}
		list = append(list, e)
	}
	if err := rows.Err(); err != nil {
		return err
	}

	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"items": list, "total": total, "page": queryInt(r, "page", 1), "per_page": limit,
		"shows_confidential": showConfidential,
	})
	return nil
}

func scanEmployee(rows *sql.Rows, showConfidential bool) (employeeDTO, error) {
	var (
		e          employeeDTO
		birth      string
		ecName     string
		ecRelation string
		ecPhone    string
		note       string
	)
	err := rows.Scan(&e.ID, &e.EmployeeNo, &e.LastName, &e.FirstName, &e.LastNameKana, &e.FirstNameKana,
		&e.DepartmentID, &e.DepartmentName, &e.Position, &e.Phone, &e.Mobile, &e.Email,
		&e.HiredOn, &e.RetiredOn, &e.EmploymentType, &e.Status, &e.Version,
		&birth, &ecName, &ecRelation, &ecPhone, &note)
	if err != nil {
		return e, err
	}
	// 管理者限定項目は、権限がある場合だけ応答に含める。
	// 画面側で隠すのではなく、そもそも送らない。
	if showConfidential {
		e.BirthDate = &birth
		e.EmergencyContactName = &ecName
		e.EmergencyContactRelation = &ecRelation
		e.EmergencyContactPhone = &ecPhone
		e.Note = &note
	}
	return e, nil
}

func (s *Server) handleGetEmployee(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	p := principalFrom(ctx)

	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	scope, err := p.Require(rbac.PermEmployeeRead)
	if err != nil {
		return err
	}
	vis, err := p.Resolve(ctx, s.db.Read(), scope)
	if err != nil {
		return err
	}

	rows, err := s.db.Read().QueryContext(ctx, `
        SELECT e.id, e.employee_no, e.last_name, e.first_name, e.last_name_kana, e.first_name_kana,
               e.department_id, COALESCE(d.name,''), e.position, e.phone, e.mobile, e.email,
               COALESCE(e.hired_on,''), COALESCE(e.retired_on,''), e.employment_type, e.status, e.version,
               COALESCE(e.birth_date,''), e.emergency_contact_name, e.emergency_contact_relation,
               e.emergency_contact_phone, e.note
        FROM employee e
        LEFT JOIN department d ON d.id = e.department_id
        WHERE e.id = ? AND e.deleted_at IS NULL`, id)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()

	if !rows.Next() {
		return httpx.NotFound("社員")
	}
	emp, err := scanEmployee(rows, p.Has(rbac.PermEmployeeConfidential))
	if err != nil {
		return err
	}

	if !vis.AllowsEmployee(emp.ID, emp.DepartmentID) {
		// 存在自体を隠すため 404 を返す
		return httpx.NotFound("社員")
	}

	httpx.WriteJSON(w, http.StatusOK, emp)
	return nil
}

func (s *Server) handleCreateEmployee(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	p := principalFrom(ctx)

	var req employeeDTO
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	if err := validateEmployee(req); err != nil {
		return err
	}
	// 登録できるのは、「社員を登録する」権限の範囲の部署の社員だけ（部署を決めない社員は、範囲が「全社」の人だけ）
	if err := s.departmentWritable(ctx, rbac.PermEmployeeCreate, "社員を登録する", req.DepartmentID); err != nil {
		return err
	}

	now := timeutil.NowString()
	var newID int64

	err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `
            INSERT INTO employee
                (employee_no, last_name, first_name, last_name_kana, first_name_kana,
                 department_id, position, phone, mobile, email, hired_on, retired_on,
                 employment_type, status, birth_date,
                 emergency_contact_name, emergency_contact_relation, emergency_contact_phone, note,
                 created_at, created_by, updated_at, updated_by)
            VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			req.EmployeeNo, req.LastName, req.FirstName, req.LastNameKana, req.FirstNameKana,
			req.DepartmentID, req.Position, req.Phone, req.Mobile, req.Email,
			nullIfEmpty(req.HiredOn), nullIfEmpty(req.RetiredOn),
			req.EmploymentType, req.Status, nullIfEmpty(deref(req.BirthDate)),
			deref(req.EmergencyContactName), deref(req.EmergencyContactRelation),
			deref(req.EmergencyContactPhone), deref(req.Note),
			now, p.UserID, now, p.UserID)
		if err != nil {
			return duplicateOr(err, "employee_no", "この社員番号はすでに使われています。")
		}
		newID, err = res.LastInsertId()
		if err != nil {
			return err
		}

		e := auditEntryBase(r)
		e.Action = audit.ActionCreate
		e.TargetType = "employee"
		e.TargetID = &newID
		e.Summary = fmt.Sprintf("社員「%s %s」を登録しました", req.LastName, req.FirstName)
		return audit.Write(ctx, tx, e)
	})
	if err != nil {
		return err
	}

	httpx.WriteJSON(w, http.StatusCreated, map[string]any{"id": newID})
	return nil
}

func (s *Server) handleUpdateEmployee(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	p := principalFrom(ctx)

	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	var req employeeDTO
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	if err := validateEmployee(req); err != nil {
		return err
	}

	// 見る範囲の外の社員は、無い社員と同じ 404。見られるが「社員を変える」権限の範囲の外なら 403。
	// 部署を移すときは、移す先も、その権限の範囲だけ（範囲の外へ移して見えなくしない。R-25・org_scope.go）
	if err := s.employeeVisible(ctx, id); err != nil {
		return err
	}
	if err := s.employeeWritable(ctx, rbac.PermEmployeeUpdate, "社員を変える", id); err != nil {
		return err
	}
	cur, err := s.employeeDepartment(ctx, id)
	if err != nil {
		return err
	}
	if !sameDepartment(cur, req.DepartmentID) {
		if err := s.departmentWritable(ctx, rbac.PermEmployeeUpdate, "社員を変える", req.DepartmentID); err != nil {
			return err
		}
	}

	// 管理者限定項目を変更できるのは、その権限を持つ人だけ
	canConfidential := p.Has(rbac.PermEmployeeConfidential)

	err = s.db.Tx(ctx, func(tx *sql.Tx) error {
		var query string
		var args []any
		now := timeutil.NowString()

		if canConfidential {
			query = `
                UPDATE employee SET
                    employee_no = ?, last_name = ?, first_name = ?, last_name_kana = ?, first_name_kana = ?,
                    department_id = ?, position = ?, phone = ?, mobile = ?, email = ?,
                    hired_on = ?, retired_on = ?, employment_type = ?, status = ?,
                    birth_date = ?, emergency_contact_name = ?, emergency_contact_relation = ?,
                    emergency_contact_phone = ?, note = ?,
                    updated_at = ?, updated_by = ?, version = version + 1
                WHERE id = ? AND deleted_at IS NULL AND version = ?`
			args = []any{
				req.EmployeeNo, req.LastName, req.FirstName, req.LastNameKana, req.FirstNameKana,
				req.DepartmentID, req.Position, req.Phone, req.Mobile, req.Email,
				nullIfEmpty(req.HiredOn), nullIfEmpty(req.RetiredOn), req.EmploymentType, req.Status,
				nullIfEmpty(deref(req.BirthDate)), deref(req.EmergencyContactName),
				deref(req.EmergencyContactRelation), deref(req.EmergencyContactPhone), deref(req.Note),
				now, p.UserID, id, req.Version,
			}
		} else {
			// 管理者限定項目は SQL の更新対象に含めない（送られてきても無視する）
			query = `
                UPDATE employee SET
                    employee_no = ?, last_name = ?, first_name = ?, last_name_kana = ?, first_name_kana = ?,
                    department_id = ?, position = ?, phone = ?, mobile = ?, email = ?,
                    hired_on = ?, retired_on = ?, employment_type = ?, status = ?,
                    updated_at = ?, updated_by = ?, version = version + 1
                WHERE id = ? AND deleted_at IS NULL AND version = ?`
			args = []any{
				req.EmployeeNo, req.LastName, req.FirstName, req.LastNameKana, req.FirstNameKana,
				req.DepartmentID, req.Position, req.Phone, req.Mobile, req.Email,
				nullIfEmpty(req.HiredOn), nullIfEmpty(req.RetiredOn), req.EmploymentType, req.Status,
				now, p.UserID, id, req.Version,
			}
		}

		res, err := tx.ExecContext(ctx, query, args...)
		if err != nil {
			return duplicateOr(err, "employee_no", "この社員番号はすでに使われています。")
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return conflictOrNotFound(ctx, tx, "employee", id)
		}

		e := auditEntryBase(r)
		e.Action = audit.ActionUpdate
		e.TargetType = "employee"
		e.TargetID = &id
		e.Summary = fmt.Sprintf("社員「%s %s」を変更しました", req.LastName, req.FirstName)
		return audit.Write(ctx, tx, e)
	})
	if err != nil {
		return err
	}

	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
	return nil
}

// handleDeleteEmployee は社員を削除する（ごみ箱へ）。
func (s *Server) handleDeleteEmployee(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	return s.trashDelete(w, r, trash.KindEmployee, id)
}

// deleteEmployee は社員を論理削除し、ごみ箱に入れる（ログインユーザーが紐づいていれば削除しない）。
// 見る範囲の外の社員は、ごみ箱の確かめで無い社員と同じ 404。見られるが「社員を削除する」権限の範囲の外なら 403。
func (s *Server) deleteEmployee(r *http.Request, id int64) error {
	ctx := r.Context()
	p := principalFrom(ctx)

	if err := s.employeeVisible(ctx, id); err != nil {
		return err
	}
	if err := s.employeeWritable(ctx, rbac.PermEmployeeDelete, "社員を削除する", id); err != nil {
		return err
	}
	return s.db.Tx(ctx, func(tx *sql.Tx) error {
		var name string
		if err := tx.QueryRowContext(ctx,
			`SELECT last_name || ' ' || first_name FROM employee WHERE id = ? AND deleted_at IS NULL`, id).
			Scan(&name); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return store.ErrNotFound
			}
			return err
		}

		// ログインユーザーが紐づいている場合は先に外してもらう
		var users int
		if err := tx.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM app_user WHERE employee_id = ? AND deleted_at IS NULL`, id).
			Scan(&users); err != nil {
			return err
		}
		if users > 0 {
			return httpx.UnprocessableEntity(
				"この社員にはログインユーザーが紐づいているため削除できません。").
				WithField("employee", "先に「ユーザー管理」で紐づけを解除するか、ユーザーを削除してください。")
		}

		now := timeutil.NowString()
		if _, err := tx.ExecContext(ctx, `
            UPDATE employee SET deleted_at = ?, updated_at = ?, updated_by = ?, version = version + 1
            WHERE id = ? AND deleted_at IS NULL`, now, now, p.UserID, id); err != nil {
			return err
		}
		if err := trash.Record(ctx, tx, trash.Entry{Kind: trash.KindEmployee, RecordID: id, Label: name, Actor: bizActor(r)}); err != nil {
			return err
		}

		e := auditEntryBase(r)
		e.Action = audit.ActionDelete
		e.TargetType = "employee"
		e.TargetID = &id
		e.Summary = fmt.Sprintf("社員「%s」を削除しました（ごみ箱へ）", name)
		return audit.Write(ctx, tx, e)
	})
}

func validateEmployee(e employeeDTO) error {
	verr := httpx.UnprocessableEntity("入力内容を確認してください。")
	if strings.TrimSpace(e.EmployeeNo) == "" {
		verr.WithField("employee_no", "社員番号を入力してください。")
	}
	if strings.TrimSpace(e.LastName) == "" {
		verr.WithField("last_name", "姓を入力してください。")
	}
	if strings.TrimSpace(e.FirstName) == "" {
		verr.WithField("first_name", "名を入力してください。")
	}
	switch e.EmploymentType {
	case "fulltime", "contract", "parttime", "temporary", "officer":
	default:
		verr.WithField("employment_type", "雇用区分を選んでください。")
	}
	switch e.Status {
	case "active", "leave", "retired":
	default:
		verr.WithField("status", "在籍状態を選んでください。")
	}
	if !timeutil.IsValidDate(e.HiredOn) {
		verr.WithField("hired_on", "入社日は 年/月/日 で入力してください。")
	}
	if !timeutil.IsValidDate(e.RetiredOn) {
		verr.WithField("retired_on", "退職日は 年/月/日 で入力してください。")
	}
	if e.HiredOn != "" && e.RetiredOn != "" && e.RetiredOn < e.HiredOn {
		verr.WithField("retired_on", "退職日は入社日より後にしてください。")
	}
	if len(verr.Fields) > 0 {
		return verr
	}
	return nil
}

// ---------------------------------------------------------------------------
// 補助
// ---------------------------------------------------------------------------

func nullIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func deref(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func clampInt(v, min, max int) int {
	if v < min {
		return min
	}
	if v > max {
		return max
	}
	return v
}

// duplicateOr は一意制約違反を、利用者に分かるエラーへ変換する。
func duplicateOr(err error, field, message string) error {
	if err == nil {
		return nil
	}
	if strings.Contains(err.Error(), "UNIQUE constraint failed") {
		return httpx.UnprocessableEntity(message).WithField(field, message)
	}
	return err
}

// conflictOrNotFound は更新件数 0 の理由を切り分ける。
//
// 「他の人が先に更新した」のか「すでに削除された」のかで、
// 利用者への案内が変わるため区別する。
func conflictOrNotFound(ctx context.Context, q store.Queryer, table string, id int64) error {
	// table は呼び出し側がリテラルで渡す（外部入力を連結しない）
	var query string
	switch table {
	case "department":
		query = `SELECT COUNT(*) FROM department WHERE id = ? AND deleted_at IS NULL`
	case "employee":
		query = `SELECT COUNT(*) FROM employee WHERE id = ? AND deleted_at IS NULL`
	case "app_user":
		query = `SELECT COUNT(*) FROM app_user WHERE id = ? AND deleted_at IS NULL`
	default:
		return store.ErrConflict
	}

	var n int
	if err := q.QueryRowContext(ctx, query, id).Scan(&n); err != nil {
		return store.ErrConflict
	}
	if n == 0 {
		return store.ErrNotFound
	}
	return store.ErrConflict
}

// ---------------------------------------------------------------------------
// ユーザー・役割
// ---------------------------------------------------------------------------

type userDTO struct {
	ID           int64    `json:"id"`
	LoginID      string   `json:"login_id"`
	DisplayName  string   `json:"display_name"`
	EmployeeID   *int64   `json:"employee_id"`
	EmployeeName string   `json:"employee_name,omitempty"`
	IsActive     bool     `json:"is_active"`
	LastLoginAt  string   `json:"last_login_at"`
	Roles        []string `json:"roles"`
	Version      int      `json:"version"`
	IsLocked     bool     `json:"is_locked"`
	// AccessMode は使える機能の決め方（role = 役割の設定を引き継ぐ / individual = この人だけ個別に設定する）
	AccessMode string `json:"access_mode"`
}

func (s *Server) handleListUsers(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	// 並べ替えの指定（許可リストに無い項目は 422）。指定が無ければ、これまでどおりログイン ID の順
	spec, err := listSort(r, userSort)
	if err != nil {
		return err
	}

	// 「ユーザーの管理」を任されている範囲（全社・指定部署・自部署・指定利用者）の外の人は返さない
	// （画面で隠すのではなく、送らない）。自分はいつも返る
	set, err := s.manageSet(ctx)
	if err != nil {
		return err
	}
	cond, args := set.Clause("u.id", "e.department_id")

	rows, err := s.db.Read().QueryContext(ctx, `
        SELECT u.id, u.login_id, u.display_name, u.employee_id,
               COALESCE(e.last_name || ' ' || e.first_name, ''),
               u.is_active, COALESCE(u.last_login_at, ''), u.version, u.access_mode
        FROM app_user u
        LEFT JOIN employee e ON e.id = u.employee_id AND e.deleted_at IS NULL
        WHERE u.deleted_at IS NULL AND `+cond+`
        ORDER BY `+userSort.OrderBy(spec), args...)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()

	list := []userDTO{}
	index := map[int64]int{}
	for rows.Next() {
		var u userDTO
		var active int
		if err := rows.Scan(&u.ID, &u.LoginID, &u.DisplayName, &u.EmployeeID,
			&u.EmployeeName, &active, &u.LastLoginAt, &u.Version, &u.AccessMode); err != nil {
			return err
		}
		u.IsActive = active == 1
		u.Roles = []string{}
		index[u.ID] = len(list)
		list = append(list, u)
	}
	if err := rows.Err(); err != nil {
		return err
	}

	rrows, err := s.db.Read().QueryContext(ctx, `
        SELECT ur.user_id, r.code FROM user_role ur
        JOIN role r ON r.id = ur.role_id AND r.deleted_at IS NULL`)
	if err != nil {
		return err
	}
	defer func() { _ = rrows.Close() }()

	for rrows.Next() {
		var uid int64
		var code string
		if err := rrows.Scan(&uid, &code); err != nil {
			return err
		}
		if i, ok := index[uid]; ok {
			list[i].Roles = append(list[i].Roles, code)
		}
	}
	if err := rrows.Err(); err != nil {
		return err
	}

	// ロック状態
	for i := range list {
		locked, _, err := s.authn.IsLocked(ctx, list[i].LoginID)
		if err == nil {
			list[i].IsLocked = locked
		}
	}

	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": list, "total": len(list)})
	return nil
}

type createUserRequest struct {
	LoginID     string   `json:"login_id"`
	DisplayName string   `json:"display_name"`
	EmployeeID  *int64   `json:"employee_id"`
	Password    string   `json:"password"`
	Roles       []string `json:"roles"`
}

func (s *Server) handleCreateUser(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	p := principalFrom(ctx)

	var req createUserRequest
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	req.LoginID = strings.TrimSpace(req.LoginID)
	req.DisplayName = strings.TrimSpace(req.DisplayName)

	verr := httpx.UnprocessableEntity("入力内容を確認してください。")
	checkNewUserInput(verr, req.LoginID, req.DisplayName, req.Password)
	if len(req.Roles) == 0 {
		verr.WithField("roles", "役割を 1 つ以上選んでください。")
	}
	if len(verr.Fields) > 0 {
		return verr
	}

	hash, err := auth.HashPassword(req.Password)
	if err != nil {
		return err
	}
	// アカウントの数で断らない（人数の上限は無い）
	now := timeutil.NowString()
	var newID int64

	err = s.db.Tx(ctx, func(tx *sql.Tx) error {
		// 任されている範囲の中の社員にだけ、利用者を作れる（範囲の外の人の利用者を作って、あとで扱えなくしない）
		if err := s.manageAllowsEmployee(ctx, req.EmployeeID, "登録"); err != nil {
			return err
		}
		// 管理者でない人は、管理者の役割・自分が持っていない権限を含む役割を付けられない（privilege.go）
		if err := refuseGrantBeyond(ctx, tx, p, req.Roles); err != nil {
			return err
		}
		newID, err = insertNewUser(ctx, tx, newUserRow{
			LoginID: req.LoginID, DisplayName: req.DisplayName, EmployeeID: req.EmployeeID,
			PasswordHash: hash, MustChangePassword: true, Roles: req.Roles,
			CreatedBy: p.UserID, CreatedByLogin: p.LoginID,
		}, now)
		if err != nil {
			return err
		}

		e := auditEntryBase(r)
		e.Action = audit.ActionCreate
		e.TargetType = "app_user"
		e.TargetID = &newID
		e.Summary = fmt.Sprintf("ユーザー「%s」を追加しました", req.LoginID)
		e.Detail = map[string]any{"roles": req.Roles} // パスワードは記録しない
		return audit.Write(ctx, tx, e)
	})
	if err != nil {
		return err
	}

	httpx.WriteJSON(w, http.StatusCreated, map[string]any{
		"id":      newID,
		"message": "ユーザーを追加しました。初回ログイン時にパスワードの変更を求めます。",
	})
	return nil
}

// checkNewUserInput は、利用者を新しく作るときのログイン ID・表示名・パスワードの確かめ
// （管理者による利用者の追加と、招待のリンクからの参加で、同じ決まりを使う。handlers_invite.go）。
// 項目ごとの誤りを verr に足す（入力は前後の空白を取ったもの）。
func checkNewUserInput(verr *httpx.APIError, loginID, displayName, password string) {
	if len(loginID) < 3 {
		verr.WithField("login_id", "ログインIDは3文字以上にしてください。")
	}
	if strings.ContainsAny(loginID, " \t\n") {
		verr.WithField("login_id", "ログインIDに空白は使えません。")
	}
	if displayName == "" {
		verr.WithField("display_name", "表示名を入力してください。")
	}
	if err := auth.ValidatePasswordPolicy(password); err != nil {
		verr.WithField("password", err.Error())
	}
}

// newUserRow は、新しく作る利用者の行。
type newUserRow struct {
	LoginID      string
	DisplayName  string
	EmployeeID   *int64
	PasswordHash string
	// MustChangePassword は、最初のログインでパスワードを決め直させるか（管理者が最初のパスワードを渡したとき）
	MustChangePassword bool
	Roles              []string
	// CreatedBy・CreatedByLogin は作った人（招待のリンクからの参加では、招待した人）
	CreatedBy      int64
	CreatedByLogin string
}

// insertNewUser は、利用者の行と役割を作り、前に同じログイン ID を使っていた人の失敗の記録を消す（取引の中で）。
// 役割の範囲・任された範囲の確かめは、呼ぶ側で済ませておく。
func insertNewUser(ctx context.Context, tx *sql.Tx, u newUserRow, now string) (int64, error) {
	res, err := tx.ExecContext(ctx, `
        INSERT INTO app_user
            (login_id, display_name, employee_id, password_hash, password_changed_at,
             must_change_password, created_at, created_by, updated_at, updated_by)
        VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		u.LoginID, u.DisplayName, u.EmployeeID, u.PasswordHash, now, boolToInt(u.MustChangePassword),
		now, u.CreatedBy, now, u.CreatedBy)
	if err != nil {
		return 0, duplicateOr(err, "login_id", "このログインIDはすでに使われています。")
	}
	newID, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	if err := assignRoles(ctx, tx, newID, u.Roles); err != nil {
		return 0, err
	}
	// 前に同じログインID を使っていた（削除した）人の失敗の記録を、新しい人に引き継がない
	// （失敗はログインID ごとに数えるため、引き継ぐと一度も間違えていない新しい人が最初からロックされる。全画面の監査で発見）。
	// 消したときは、認証の記録に「解除」として残す
	createdBy := u.CreatedBy
	if err := auth.UnlockSystem(ctx, tx, u.LoginID, auth.UnlockLoginReuse, &createdBy, u.CreatedByLogin); err != nil {
		return 0, err
	}
	return newID, nil
}

type updateUserRequest struct {
	DisplayName string   `json:"display_name"`
	EmployeeID  *int64   `json:"employee_id"`
	IsActive    bool     `json:"is_active"`
	Roles       []string `json:"roles"`
	Version     int      `json:"version"`
}

func (s *Server) handleUpdateUser(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	p := principalFrom(ctx)

	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	var req updateUserRequest
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	if strings.TrimSpace(req.DisplayName) == "" {
		return httpx.UnprocessableEntity("表示名を入力してください。").
			WithField("display_name", "表示名を入力してください。")
	}
	if len(req.Roles) == 0 {
		return httpx.UnprocessableEntity("役割を 1 つ以上選んでください。").
			WithField("roles", "役割を 1 つ以上選んでください。")
	}

	err = s.db.Tx(ctx, func(tx *sql.Tx) error {
		// 任されている範囲の外の利用者は、無い利用者と同じ「見つかりません」（有るかどうかを知らせない）。
		// ほかのどの確かめよりも先に行う（管理者かどうか・役割の中身を、範囲の外の人に知らせないため）
		if err := s.requireUserInScope(ctx, tx, id, recordNotFound()); err != nil {
			return err
		}
		// 社員のひも付けを変えるときは、移す先も範囲の中だけ（範囲の外へ移して、見えなくしない）。
		// 変えないときは確かめない（指定利用者で名指しされた、社員にひも付かない人も、そのまま変更できる）
		before, err := userEmployeeID(ctx, tx, id)
		if err != nil {
			return err
		}
		if !sameEmployee(before, req.EmployeeID) {
			if err := s.manageAllowsEmployee(ctx, req.EmployeeID, "変更"); err != nil {
				return err
			}
		}
		// 自分自身から管理者権限を外すこと、自分を無効化することを防ぐ。
		// 管理者が誰も居なくなると設定を戻せなくなるため。
		if id == p.UserID {
			if !req.IsActive {
				return httpx.UnprocessableEntity("自分自身を無効にすることはできません。").
					WithField("is_active", "他の管理者に依頼してください。")
			}
			if !containsString(req.Roles, rbac.RoleCodeAdmin) {
				return httpx.UnprocessableEntity("自分自身から管理者の役割を外すことはできません。").
					WithField("roles", "管理者が誰も居なくなると設定を変更できなくなります。")
			}
		}
		// 管理者でない人は、管理者の役割の人を変えられず、自分が持っていない権限を含む役割を新しく付けられない（privilege.go）
		if err := refuseUserUpdateBeyond(ctx, tx, p, id, req.Roles); err != nil {
			return err
		}
		if err := ensureAdminRemains(ctx, tx, id, req.Roles, req.IsActive); err != nil {
			return err
		}
		// 利用を無効にしていた人を有効に戻しても、人数で断らない（人数の上限は無い）

		now := timeutil.NowString()
		res, err := tx.ExecContext(ctx, `
            UPDATE app_user SET display_name = ?, employee_id = ?, is_active = ?,
                                updated_at = ?, updated_by = ?, version = version + 1
            WHERE id = ? AND deleted_at IS NULL AND version = ?`,
			req.DisplayName, req.EmployeeID, boolToInt(req.IsActive), now, p.UserID, id, req.Version)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return conflictOrNotFound(ctx, tx, "app_user", id)
		}

		rolesBefore, err := userRoleCodes(ctx, tx, id)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM user_role WHERE user_id = ?`, id); err != nil {
			return err
		}
		if err := assignRoles(ctx, tx, id, req.Roles); err != nil {
			return err
		}
		// 新しく管理者の役割を付けた人は、すべての機能を使う（個別の設定は外す）。
		// それ以外で「この人だけ個別に設定した」人（管理者が自分で絞った分を含む）は、新しい役割から範囲を作り直す（個人の設定で範囲を広げない）
		accessReset := false
		if containsString(req.Roles, rbac.RoleCodeAdmin) && !containsString(rolesBefore, rbac.RoleCodeAdmin) {
			st, err := rbac.LoadAccess(ctx, tx, id)
			if err != nil {
				return err
			}
			if st.Mode == rbac.AccessIndividual {
				accessReset = true
				if err := rbac.SetRoleMode(ctx, tx, id); err != nil {
					return err
				}
				// 管理者の役割の人は、いつも全社（個別に任せた「ユーザーの管理」の範囲は残さない）
				if err := rbac.DeleteManageScope(ctx, tx, id); err != nil {
					return err
				}
			}
		} else if err := rbac.RefreshIndividual(ctx, tx, id); err != nil {
			return err
		}

		// 無効化したらセッションを直ちに失効させる
		if !req.IsActive {
			if err := auth.RevokeAllForUser(ctx, tx, id); err != nil {
				return err
			}
		}

		e := auditEntryBase(r)
		e.Action = audit.ActionUpdate
		e.TargetType = "app_user"
		e.TargetID = &id
		e.Summary = fmt.Sprintf("ユーザー「%s」を変更しました", req.DisplayName)
		e.Detail = map[string]any{
			"roles": req.Roles, "roles_before": rolesBefore, "is_active": req.IsActive,
			"access_reset_to_role": accessReset,
		}
		return audit.Write(ctx, tx, e)
	})
	if err != nil {
		return err
	}

	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
	return nil
}

// handleDeleteUser はユーザーを削除する（ごみ箱へ）。
func (s *Server) handleDeleteUser(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	// 任されている範囲の外の利用者は、無い利用者と同じ「見つかりません」（ごみ箱にあるかも知らせない）。
	// ごみ箱の確かめ（trash.OpenFor）より先に行う。すでにごみ箱にある利用者は、見られる人にはこれまでどおり知らせる
	if err := s.requireUserInScopeForDelete(r.Context(), s.db.Read(), id, recordNotFound()); err != nil {
		return err
	}
	return s.trashDelete(w, r, trash.KindUser, id)
}

// deleteUser はユーザーを論理削除して利用を止め（ログイン中のセッションも失効させる）、ごみ箱に入れる。
// 自分自身・最後の管理者・自分より強い役割の人は削除しない。
func (s *Server) deleteUser(r *http.Request, id int64) error {
	ctx := r.Context()
	p := principalFrom(ctx)
	if id == p.UserID {
		return httpx.UnprocessableEntity("自分自身は削除できません。").
			WithField("id", "他の管理者に依頼してください。")
	}

	return s.db.Tx(ctx, func(tx *sql.Tx) error {
		// 任されている範囲の外は、無い利用者と同じ「見つかりません」（ごみ箱の確かめの道からもここを通る）
		if err := s.requireUserInScope(ctx, tx, id, recordNotFound()); err != nil {
			return err
		}
		// 管理者でない人は、管理者の役割の人を削除できない（privilege.go）
		if err := refuseStrongerTarget(ctx, tx, p, id, false, "削除"); err != nil {
			return err
		}
		if err := ensureAdminRemains(ctx, tx, id, nil, false); err != nil {
			return err
		}

		var loginID, displayName string
		var active int
		if err := tx.QueryRowContext(ctx,
			`SELECT login_id, display_name, is_active FROM app_user WHERE id = ? AND deleted_at IS NULL`, id).Scan(&loginID, &displayName, &active); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return store.ErrNotFound
			}
			return err
		}

		now := timeutil.NowString()
		if _, err := tx.ExecContext(ctx, `
            UPDATE app_user SET deleted_at = ?, is_active = 0, updated_at = ?, updated_by = ?, version = version + 1
            WHERE id = ? AND deleted_at IS NULL`, now, now, p.UserID, id); err != nil {
			return err
		}
		if err := auth.RevokeAllForUser(ctx, tx, id); err != nil {
			return err
		}
		// 予定の代理は、削除した人が持ち主・代理の人のどちらでも消す（同じ取引・操作履歴）。
		// 無効にしたときは消さない（効かなくなるだけ。有効に戻せば、また効く）。ごみ箱から戻しても、消した代理は戻らない
		if err := deleteScheduleDelegationsOf(ctx, tx, id, r); err != nil {
			return err
		}
		// ごみ箱に入れる（戻すと、削除する前の「利用を有効にする」に戻す。人数の上限は無い）
		if err := trash.Record(ctx, tx, trash.Entry{Kind: trash.KindUser, RecordID: id, Label: fmt.Sprintf("%s（%s）", displayName, loginID),
			Prior: map[string]any{"is_active": active}, Actor: bizActor(r)}); err != nil {
			return err
		}

		e := auditEntryBase(r)
		e.Action = audit.ActionDelete
		e.TargetType = "app_user"
		e.TargetID = &id
		e.Summary = fmt.Sprintf("ユーザー「%s」を削除しました（ごみ箱へ）", loginID)
		return audit.Write(ctx, tx, e)
	})
}

type resetPasswordRequest struct {
	NewPassword string `json:"new_password"`
}

func (s *Server) handleResetPassword(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	p := principalFrom(ctx)

	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	var req resetPasswordRequest
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	if err := auth.ValidatePasswordPolicy(req.NewPassword); err != nil {
		return httpx.UnprocessableEntity("パスワードが要件を満たしていません。").
			WithField("new_password", err.Error())
	}

	hash, err := auth.HashPassword(req.NewPassword)
	if err != nil {
		return err
	}
	now := timeutil.NowString()

	err = s.db.Tx(ctx, func(tx *sql.Tx) error {
		// 任されている範囲の外は、無い利用者と同じ「見つかりません」（有るかどうかを知らせない）
		if err := s.requireUserInScope(ctx, tx, id, recordNotFound()); err != nil {
			return err
		}
		var loginID string
		if err := tx.QueryRowContext(ctx,
			`SELECT login_id FROM app_user WHERE id = ? AND deleted_at IS NULL`, id).Scan(&loginID); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return store.ErrNotFound
			}
			return err
		}

		// 管理者でない人は、管理者の役割の人と、自分が持っていない権限を持つ人のパスワードを再設定できない
		// （その人としてログインすると、その権限を使えるため。privilege.go）
		if err := refuseStrongerTarget(ctx, tx, p, id, true, "パスワードの再設定"); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
            UPDATE app_user SET password_hash = ?, password_changed_at = ?,
                                must_change_password = 1, updated_at = ?, updated_by = ?, version = version + 1
            WHERE id = ?`, hash, now, now, p.UserID, id); err != nil {
			return err
		}
		// 再設定したら、その人の既存セッションはすべて無効にする
		if err := auth.RevokeAllForUser(ctx, tx, id); err != nil {
			return err
		}
		// ロックも解除する（本人が困っている状況で呼ばれるため）。だれが・なぜ解いたかは認証の記録に残す
		if err := auth.UnlockSystem(ctx, tx, loginID, auth.UnlockPasswordReset, &p.UserID, p.LoginID); err != nil {
			return err
		}

		e := auditEntryBase(r)
		e.Action = audit.ActionPasswordReset
		e.TargetType = "app_user"
		e.TargetID = &id
		e.Summary = fmt.Sprintf("ユーザー「%s」のパスワードを再設定しました", loginID)
		return audit.Write(ctx, tx, e) // 新しいパスワードは記録しない
	})
	if err != nil {
		return err
	}

	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"message": "パスワードを再設定しました。本人に新しいパスワードを伝えてください。次回ログイン時に変更を求めます。",
	})
	return nil
}

func (s *Server) handleUnlockUser(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()

	id, err := pathID(r, "id")
	if err != nil {
		return err
	}

	// 任されている範囲の外は、無い利用者と同じ「見つかりません」（有るかどうかを知らせない）
	if err := s.requireUserInScope(ctx, s.db.Read(), id, userNotFound()); err != nil {
		return err
	}
	var loginID string
	if err := s.db.Read().QueryRowContext(ctx,
		`SELECT login_id FROM app_user WHERE id = ? AND deleted_at IS NULL`, id).Scan(&loginID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return httpx.NotFound("ユーザー")
		}
		return err
	}
	// ロックを解いた記録は、認証の記録に残す（だれが・だれの・何件消したか）
	p := principalFrom(ctx)
	if err := s.authn.UnlockBy(ctx, loginID, auth.UnlockAdmin, p.UserID, p.LoginID); err != nil {
		return err
	}

	e := auditEntryBase(r)
	e.Action = audit.ActionUpdate
	e.TargetType = "app_user"
	e.TargetID = &id
	e.Summary = fmt.Sprintf("ユーザー「%s」のログインロックを解除しました", loginID)
	audit.Record(ctx, s.db.Write(), e)

	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "message": "ロックを解除しました。"})
	return nil
}

// assignRoles は役割を割り当てる。
func assignRoles(ctx context.Context, tx *sql.Tx, userID int64, roles []string) error {
	for _, code := range roles {
		res, err := tx.ExecContext(ctx, `
            INSERT OR IGNORE INTO user_role (user_id, role_id)
            SELECT ?, id FROM role WHERE code = ? AND deleted_at IS NULL`, userID, code)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			// 既に割り当て済みか、役割が存在しない
			var exists int
			if err := tx.QueryRowContext(ctx,
				`SELECT COUNT(*) FROM role WHERE code = ? AND deleted_at IS NULL`, code).Scan(&exists); err != nil {
				return err
			}
			if exists == 0 {
				return httpx.UnprocessableEntity(fmt.Sprintf("役割「%s」は存在しません。", code)).
					WithField("roles", "一覧から選び直してください。")
			}
		}
	}
	return nil
}

// ensureAdminRemains は「管理者が誰も居なくなる」変更を防ぐ。
func ensureAdminRemains(ctx context.Context, tx *sql.Tx, targetUserID int64, newRoles []string, willBeActive bool) error {
	var currentAdmins int
	if err := tx.QueryRowContext(ctx, `
        SELECT COUNT(DISTINCT u.id)
        FROM app_user u
        JOIN user_role ur ON ur.user_id = u.id
        JOIN role r ON r.id = ur.role_id AND r.code = ?
        WHERE u.deleted_at IS NULL AND u.is_active = 1`, rbac.RoleCodeAdmin).Scan(&currentAdmins); err != nil {
		return err
	}
	if currentAdmins > 1 {
		return nil
	}

	// 残り 1 人の管理者が対象かどうか
	var isTargetAdmin int
	if err := tx.QueryRowContext(ctx, `
        SELECT COUNT(*)
        FROM app_user u
        JOIN user_role ur ON ur.user_id = u.id
        JOIN role r ON r.id = ur.role_id AND r.code = ?
        WHERE u.id = ? AND u.deleted_at IS NULL AND u.is_active = 1`,
		rbac.RoleCodeAdmin, targetUserID).Scan(&isTargetAdmin); err != nil {
		return err
	}
	if isTargetAdmin == 0 {
		return nil
	}

	// 変更後も管理者であり続けるなら問題ない
	if willBeActive && containsString(newRoles, rbac.RoleCodeAdmin) {
		return nil
	}

	return httpx.UnprocessableEntity("管理者が居なくなるため、この操作はできません。").
		WithField("roles", "先に別のユーザーへ管理者の役割を割り当ててください。")
}

func containsString(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// ---------------------------------------------------------------------------
// 役割と権限
// ---------------------------------------------------------------------------

type roleDTO struct {
	ID          int64             `json:"id"`
	Code        string            `json:"code"`
	Name        string            `json:"name"`
	Description string            `json:"description"`
	IsSystem    bool              `json:"is_system"`
	Permissions map[string]string `json:"permissions"`
	UserCount   int               `json:"user_count"`
	Version     int               `json:"version"`
}

func (s *Server) handleListRoles(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()

	rows, err := s.db.Read().QueryContext(ctx, `
        SELECT r.id, r.code, r.name, r.description, r.is_system, r.version,
               (SELECT COUNT(*) FROM user_role ur
                JOIN app_user u ON u.id = ur.user_id AND u.deleted_at IS NULL
                WHERE ur.role_id = r.id) AS user_count
        FROM role r WHERE r.deleted_at IS NULL ORDER BY r.sort_order, r.code`)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()

	list := []roleDTO{}
	index := map[int64]int{}
	for rows.Next() {
		var d roleDTO
		var isSystem int
		if err := rows.Scan(&d.ID, &d.Code, &d.Name, &d.Description, &isSystem, &d.Version, &d.UserCount); err != nil {
			return err
		}
		d.IsSystem = isSystem == 1
		d.Permissions = map[string]string{}
		index[d.ID] = len(list)
		list = append(list, d)
	}
	if err := rows.Err(); err != nil {
		return err
	}

	prows, err := s.db.Read().QueryContext(ctx, `SELECT role_id, permission, scope FROM role_permission`)
	if err != nil {
		return err
	}
	defer func() { _ = prows.Close() }()

	for prows.Next() {
		var rid int64
		var perm, scope string
		if err := prows.Scan(&rid, &perm, &scope); err != nil {
			return err
		}
		if i, ok := index[rid]; ok {
			list[i].Permissions[perm] = scope
		}
	}
	if err := prows.Err(); err != nil {
		return err
	}

	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": list, "total": len(list)})
	return nil
}

func (s *Server) handleListPermissions(w http.ResponseWriter, r *http.Request) error {
	scopes := []map[string]string{}
	for _, sc := range []rbac.Scope{rbac.ScopeSelf, rbac.ScopeDepartment, rbac.ScopeDepartmentTree, rbac.ScopeAll} {
		scopes = append(scopes, map[string]string{"value": string(sc), "label": sc.Label()})
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"permissions": rbac.AllPermissions,
		"scopes":      scopes,
	})
	return nil
}

type updateRolePermissionsRequest struct {
	Permissions map[string]string `json:"permissions"`
}

func (s *Server) handleUpdateRolePermissions(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()

	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	var req updateRolePermissionsRequest
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}

	// 未定義の権限や不正なスコープを弾く
	verr := httpx.UnprocessableEntity("権限の指定に誤りがあります。")
	for perm, scope := range req.Permissions {
		if !rbac.IsKnownPermission(perm) {
			verr.WithField(perm, "この権限は存在しません。")
		}
		if !rbac.Scope(scope).Valid() {
			verr.WithField(perm, "範囲の指定が正しくありません。")
		}
	}
	if len(verr.Fields) > 0 {
		return verr
	}

	err = s.db.Tx(ctx, func(tx *sql.Tx) error {
		var code, name string
		var isSystem int
		if err := tx.QueryRowContext(ctx,
			`SELECT code, name, is_system FROM role WHERE id = ? AND deleted_at IS NULL`, id).
			Scan(&code, &name, &isSystem); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return store.ErrNotFound
			}
			return err
		}

		// 管理者ロールから、権限管理そのものを外せないようにする。
		// 外すと誰も設定を戻せなくなる。
		if code == rbac.RoleCodeAdmin {
			required := []string{rbac.PermRoleUpdate, rbac.PermUserUpdate, rbac.PermAuditRead}
			for _, need := range required {
				if _, ok := req.Permissions[need]; !ok {
					return httpx.UnprocessableEntity(
						"管理者から、この権限を外すことはできません。").
						WithField(need, "外すと設定を元に戻せなくなります。")
				}
			}
		}

		before, err := rolePermissionMap(ctx, tx, id)
		if err != nil {
			return err
		}
		// 役割と権限の管理を任された人（管理者の役割ではない人）は、自分が持っていない権限・自分より広い範囲を、役割に新しく付けられず、
		// 自分が持っていない権限を役割から外したり狭めたりもできない。管理者の役割の権限は変えられない（privilege.go の refuseRoleEditBeyond。
		// 全体の模擬試験と、リリース前のセキュリティの監査をもとに見直した）。もともとの設定のままの権限はそのままでよい。
		// 管理者の役割の人は、すべてを任された人なので確かめない
		if err := refuseRoleEditBeyond(principalFrom(ctx), code, before, req.Permissions); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM role_permission WHERE role_id = ?`, id); err != nil {
			return err
		}
		for perm, scope := range req.Permissions {
			if _, err := tx.ExecContext(ctx,
				`INSERT INTO role_permission (role_id, permission, scope) VALUES (?, ?, ?)`,
				id, perm, scope); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx,
			`UPDATE role SET updated_at = ?, version = version + 1 WHERE id = ?`,
			timeutil.NowString(), id); err != nil {
			return err
		}

		// この役割を持つ「個別に設定した人」の範囲を、新しい役割の権限から作り直す
		if err := rbac.RefreshIndividualByRole(ctx, tx, id); err != nil {
			return err
		}

		added, removed := diffScopedPermissions(before, req.Permissions)
		e := auditEntryBase(r)
		e.Action = audit.ActionUpdate
		e.TargetType = "role"
		e.TargetID = &id
		e.Summary = fmt.Sprintf("役割「%s」の権限を変更しました", name)
		e.Detail = map[string]any{"permission_count": len(req.Permissions), "added": added, "removed": removed}
		return audit.Write(ctx, tx, e)
	})
	if err != nil {
		return err
	}

	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
	return nil
}
