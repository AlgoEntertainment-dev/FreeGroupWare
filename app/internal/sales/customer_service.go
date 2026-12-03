package sales

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"gyomu/app/internal/audit"
	"gyomu/app/internal/biz"
	"gyomu/app/internal/numbering"
	"gyomu/app/internal/salesscope"
	"gyomu/app/internal/store"
	"gyomu/app/internal/timeutil"
	"gyomu/app/internal/trash"
)

// ---------------------------------------------------------------------------
// 顧客
// ---------------------------------------------------------------------------

// Customers は顧客の一覧を返す（f.Access の範囲だけ）。
func (s *Service) Customers(ctx context.Context, f CustomerFilter) ([]Customer, int, error) {
	return ListCustomers(ctx, s.db.Read(), f)
}

// Customer は顧客を 1 件返す。
func (s *Service) Customer(ctx context.Context, id int64) (*Customer, error) {
	return GetCustomer(ctx, s.db.Read(), id)
}

// Contacts は先方の担当者を返す。
func (s *Service) Contacts(ctx context.Context, customerID int64) ([]CustomerContact, error) {
	return ListContacts(ctx, s.db.Read(), customerID)
}

// Activities は対応履歴を返す。
func (s *Service) Activities(ctx context.Context, customerID int64, limit int) ([]CustomerActivity, error) {
	return ListActivities(ctx, s.db.Read(), customerID, limit)
}

// DuplicateCandidates は二重登録かもしれない顧客を返す。見られる範囲の外のお客様は件数（hidden）だけ返す。
func (s *Service) DuplicateCandidates(ctx context.Context, name, phone string, excludeID int64, access salesscope.Access) ([]DuplicateCandidate, int, error) {
	return FindDuplicateCandidates(ctx, s.db.Read(), name, phone, excludeID, access)
}

func normalizeCustomerInput(in *SaveCustomerInput) {
	in.Code = strings.TrimSpace(in.Code)
	in.Name = strings.TrimSpace(in.Name)
	in.NameKana = strings.TrimSpace(in.NameKana)
	if in.CustomerType == "" {
		in.CustomerType = "corporate"
	}
	if in.ClosingDay == 0 {
		in.ClosingDay = 31
	}
	if in.PaymentDay == 0 {
		in.PaymentDay = 31
	}
	if in.StaffEmployeeID != nil && *in.StaffEmployeeID == 0 {
		in.StaffEmployeeID = nil
	}
}

func isCustomerCodeConflict(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "UNIQUE") && (strings.Contains(msg, "customer.code") || strings.Contains(msg, "ux_customer_code"))
}

// CreateCustomer は顧客を登録する。顧客コードが空なら採番する。
func (s *Service) CreateCustomer(ctx context.Context, in SaveCustomerInput, requestKey string, actor Actor) (id int64, replay bool, err error) {
	normalizeCustomerInput(&in)
	if errs := ValidateCustomer(in); len(errs) > 0 {
		return 0, false, invalid(errs)
	}
	in.ActorUserID = actor.UserID
	comp := LoadCompany(ctx, s.db.Read())

	err = s.db.Tx(ctx, func(tx *sql.Tx) error {
		if existing, ok, err := lookupRequestKey(ctx, tx, requestKey, "customer", actor.UserID); err != nil {
			return err
		} else if ok {
			id, replay = existing, true
			return nil
		}
		if in.Code == "" {
			// 手入力のコードと採番が重なった場合は、空いている番号まで進める
			for i := 0; i < 50 && in.Code == ""; i++ {
				no, err := numbering.NextWithRetry(ctx, tx, numbering.CodeCustomer, timeutil.Now().In(timeutil.JST), comp.FiscalStart)
				if err != nil {
					return err
				}
				var n int
				if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM customer WHERE code = ? AND deleted_at IS NULL`, no).Scan(&n); err != nil {
					return err
				}
				if n == 0 {
					in.Code = no
				}
			}
			if in.Code == "" {
				return errorf("顧客コードを採番できませんでした")
			}
		}
		dept, err := resolveDepartment(ctx, tx, actor.Guard, in.DepartmentSet, in.DepartmentID, in.StaffEmployeeID, actor.UserID)
		if err != nil {
			return err
		}
		in.DepartmentID = dept
		newID, err := InsertCustomer(ctx, tx, in)
		if err != nil {
			if isCustomerCodeConflict(err) {
				return invalid(map[string]string{"code": "この顧客コードはすでに使われています。空欄にすると自動で番号を付けます。"})
			}
			return err
		}
		id = newID
		if err := saveRequestKey(ctx, tx, requestKey, "customer", id, actor.UserID); err != nil {
			return err
		}
		return audit.Write(ctx, tx, actor.entry(audit.ActionCreate, "customer", id,
			fmt.Sprintf("お客様「%s」（%s）を登録しました", in.Name, in.Code), nil))
	})
	return id, replay, err
}

// SaveCustomer は顧客の内容を変更する。
func (s *Service) SaveCustomer(ctx context.Context, in SaveCustomerInput, actor Actor) error {
	normalizeCustomerInput(&in)
	errs := ValidateCustomer(in)
	if in.Code == "" {
		errs["code"] = "顧客コードを入力してください。"
	}
	if len(errs) > 0 {
		return invalid(errs)
	}
	in.ActorUserID = actor.UserID
	return s.db.Tx(ctx, func(tx *sql.Tx) error {
		if in.DepartmentSet {
			dept, err := resolveDepartment(ctx, tx, actor.Guard, true, in.DepartmentID, nil, actor.UserID)
			if err != nil {
				return err
			}
			in.DepartmentID = dept
		}
		if err := UpdateCustomer(ctx, tx, in); err != nil {
			if isCustomerCodeConflict(err) {
				return invalid(map[string]string{"code": "この顧客コードはすでに使われています。"})
			}
			return err
		}
		return audit.Write(ctx, tx, actor.entry(audit.ActionUpdate, "customer", in.ID,
			fmt.Sprintf("お客様「%s」の情報を変更しました", in.Name), nil))
	})
}

// DeleteCustomer は顧客を削除する（記録は残す）。取引の記録があるお客様は削除できない。
func (s *Service) DeleteCustomer(ctx context.Context, id int64, actor Actor) error {
	return s.db.Tx(ctx, func(tx *sql.Tx) error {
		var name string
		err := tx.QueryRowContext(ctx, `SELECT name FROM customer WHERE id = ? AND deleted_at IS NULL`, id).Scan(&name)
		if errors.Is(err, sql.ErrNoRows) {
			return store.ErrNotFound
		}
		if err != nil {
			return err
		}
		var refs int
		if err := tx.QueryRowContext(ctx, `
            SELECT (SELECT COUNT(*) FROM quote WHERE customer_id = ?1 AND deleted_at IS NULL)
                 + (SELECT COUNT(*) FROM sales_order WHERE customer_id = ?1 AND deleted_at IS NULL)
                 + (SELECT COUNT(*) FROM delivery WHERE customer_id = ?1 AND deleted_at IS NULL)
                 + (SELECT COUNT(*) FROM invoice WHERE customer_id = ?1 AND deleted_at IS NULL)
                 + (SELECT COUNT(*) FROM payment WHERE customer_id = ?1 AND deleted_at IS NULL)`, id).Scan(&refs); err != nil {
			return err
		}
		if refs > 0 {
			return stateError(CodeInvalidState,
				"見積・受注・請求などの記録があるお客様は削除できません。",
				"取引をやめた場合は、編集画面で「取引中」のチェックを外してください。記録は残したまま、選択肢に出なくなります。")
		}
		now := timeutil.NowString()
		if _, err := tx.ExecContext(ctx, `UPDATE customer SET deleted_at = ?, updated_at = ?, updated_by = ?, version = version + 1
            WHERE id = ? AND deleted_at IS NULL`, now, now, actor.UserID, id); err != nil {
			return err
		}
		// ごみ箱に入れる（戻せる期限まで戻せる）
		if err := trash.Record(ctx, tx, trash.Entry{Kind: trash.KindCustomer, RecordID: id, Label: name, Actor: trashActor(actor)}); err != nil {
			return err
		}
		return audit.Write(ctx, tx, actor.entry(audit.ActionDelete, "customer", id,
			fmt.Sprintf("お客様「%s」を削除しました（ごみ箱へ）", name), nil))
	})
}

// trashActor は、ごみ箱の記録に残す操作した人。
func trashActor(a Actor) biz.Actor {
	return biz.Actor{UserID: a.UserID, LoginID: a.LoginID, IP: a.IP, UserAgent: a.UserAgent, RequestID: a.RequestID}
}

// ---------------------------------------------------------------------------
// 先方の担当者
// ---------------------------------------------------------------------------

// ContactInput は先方の担当者の登録・変更の入力。
type ContactInput struct {
	ID         int64
	CustomerID int64
	Name       string
	NameKana   string
	Title      string
	Department string
	Phone      string
	Mobile     string
	Email      string
	IsPrimary  bool
	Note       string
	Version    int
	// RequestKey は登録の送信の識別子（押し直しで二重に登録しない。biz.LookupRequestKey）。
	RequestKey string
}

// SaveContact は担当者を登録（ID が 0）または変更する。
func (s *Service) SaveContact(ctx context.Context, in ContactInput, actor Actor) (int64, error) {
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" {
		return 0, invalid(map[string]string{"name": "担当者のお名前を入力してください。"})
	}
	id := in.ID
	err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		// 同じ送信の識別子で登録済みなら、前に登録した担当者を返す（主担当の付け替えもしない）
		if in.ID == 0 {
			if rid, found, err := lookupRequestKey(ctx, tx, in.RequestKey, "customer_contact", actor.UserID); err != nil || found {
				id = rid
				return err
			}
		}
		cname, err := customerName(ctx, tx, in.CustomerID)
		if err != nil {
			return err
		}
		now := timeutil.NowString()
		if in.IsPrimary {
			// 主担当は 1 人だけ
			if _, err := tx.ExecContext(ctx, `UPDATE customer_contact SET is_primary = 0 WHERE customer_id = ? AND id <> ?`,
				in.CustomerID, in.ID); err != nil {
				return err
			}
		}
		if in.ID == 0 {
			res, err := tx.ExecContext(ctx, `
                INSERT INTO customer_contact (customer_id, name, name_kana, title, department, phone, mobile, email,
                    is_primary, note, created_at, created_by, updated_at, updated_by)
                VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
				in.CustomerID, in.Name, in.NameKana, in.Title, in.Department, in.Phone, in.Mobile, in.Email,
				boolToInt(in.IsPrimary), in.Note, now, actor.UserID, now, actor.UserID)
			if err != nil {
				return err
			}
			if id, err = res.LastInsertId(); err != nil {
				return err
			}
			if err := saveRequestKey(ctx, tx, in.RequestKey, "customer_contact", id, actor.UserID); err != nil {
				return err
			}
			return audit.Write(ctx, tx, actor.entry(audit.ActionCreate, "customer_contact", id,
				fmt.Sprintf("お客様「%s」の担当者「%s」を登録しました", cname, in.Name), nil))
		}
		res, err := tx.ExecContext(ctx, `
            UPDATE customer_contact SET name = ?, name_kana = ?, title = ?, department = ?, phone = ?, mobile = ?,
                email = ?, is_primary = ?, note = ?, updated_at = ?, updated_by = ?, version = version + 1
            WHERE id = ? AND customer_id = ? AND deleted_at IS NULL AND (? = 0 OR version = ?)`,
			in.Name, in.NameKana, in.Title, in.Department, in.Phone, in.Mobile, in.Email,
			boolToInt(in.IsPrimary), in.Note, now, actor.UserID, in.ID, in.CustomerID, in.Version, in.Version)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return store.ErrConflict
		}
		return audit.Write(ctx, tx, actor.entry(audit.ActionUpdate, "customer_contact", in.ID,
			fmt.Sprintf("お客様「%s」の担当者「%s」を変更しました", cname, in.Name), nil))
	})
	return id, err
}

// DeleteContact は担当者を一覧から外す（見積に使われていても記録は残る）。
func (s *Service) DeleteContact(ctx context.Context, customerID, contactID int64, actor Actor) error {
	return s.db.Tx(ctx, func(tx *sql.Tx) error {
		var name string
		err := tx.QueryRowContext(ctx, `SELECT name FROM customer_contact WHERE id = ? AND customer_id = ? AND deleted_at IS NULL`,
			contactID, customerID).Scan(&name)
		if errors.Is(err, sql.ErrNoRows) {
			return store.ErrNotFound
		}
		if err != nil {
			return err
		}
		now := timeutil.NowString()
		if _, err := tx.ExecContext(ctx, `UPDATE customer_contact SET deleted_at = ?, updated_at = ?, updated_by = ?,
            version = version + 1 WHERE id = ?`, now, now, actor.UserID, contactID); err != nil {
			return err
		}
		cname, _ := customerName(ctx, tx, customerID)
		if err := trash.Record(ctx, tx, trash.Entry{Kind: trash.KindCustomerContact, RecordID: contactID, Label: name,
			Origin: "お客様「" + cname + "」の担当者", Actor: trashActor(actor)}); err != nil {
			return err
		}
		return audit.Write(ctx, tx, actor.entry(audit.ActionDelete, "customer_contact", contactID,
			fmt.Sprintf("担当者「%s」を一覧から外しました（ごみ箱へ）", name), nil))
	})
}

// ---------------------------------------------------------------------------
// 対応履歴
// ---------------------------------------------------------------------------

// ActivityInput は対応履歴の登録の入力。
type ActivityInput struct {
	CustomerID int64
	ContactID  *int64
	OccurredOn string
	Kind       string
	Summary    string
	Detail     string
	EmployeeID *int64
	// RequestKey は登録の送信の識別子（押し直しで二重に登録しない。biz.LookupRequestKey）。
	RequestKey string
}

// ActivityKindLabel は対応の種類の表示名を返す。
func ActivityKindLabel(k string) string {
	return map[string]string{
		"visit": "訪問", "call": "電話", "email": "メール", "meeting": "打合せ", "other": "その他",
	}[k]
}

// AddActivity は対応履歴を登録する。
func (s *Service) AddActivity(ctx context.Context, in ActivityInput, actor Actor) (int64, error) {
	errs := map[string]string{}
	if !isDate(in.OccurredOn) {
		errs["occurred_on"] = "日付を入力してください。"
	}
	if ActivityKindLabel(in.Kind) == "" {
		errs["kind"] = "種類を選んでください。"
	}
	if strings.TrimSpace(in.Summary) == "" {
		errs["summary"] = "内容を一言で入力してください（例: 見積の説明に訪問）。"
	}
	if len(errs) > 0 {
		return 0, invalid(errs)
	}
	var id int64
	err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		if rid, found, err := lookupRequestKey(ctx, tx, in.RequestKey, "customer_activity", actor.UserID); err != nil || found {
			id = rid
			return err
		}
		cname, err := customerName(ctx, tx, in.CustomerID)
		if err != nil {
			return err
		}
		if err := ensureContact(ctx, tx, in.CustomerID, in.ContactID); err != nil {
			return err
		}
		now := timeutil.NowString()
		res, err := tx.ExecContext(ctx, `
            INSERT INTO customer_activity (customer_id, contact_id, occurred_on, kind, summary, detail, employee_id,
                created_at, created_by, updated_at, updated_by)
            VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			in.CustomerID, normalizeContact(in.ContactID), in.OccurredOn, in.Kind, strings.TrimSpace(in.Summary),
			in.Detail, normalizeContact(in.EmployeeID), now, actor.UserID, now, actor.UserID)
		if err != nil {
			return err
		}
		if id, err = res.LastInsertId(); err != nil {
			return err
		}
		if err := saveRequestKey(ctx, tx, in.RequestKey, "customer_activity", id, actor.UserID); err != nil {
			return err
		}
		return audit.Write(ctx, tx, actor.entry(audit.ActionCreate, "customer_activity", id,
			fmt.Sprintf("お客様「%s」の対応履歴（%s）を登録しました", cname, ActivityKindLabel(in.Kind)), nil))
	})
	return id, err
}
