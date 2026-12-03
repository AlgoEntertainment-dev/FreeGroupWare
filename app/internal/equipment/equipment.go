// Package equipment は備品（台帳・貸出と返却・点検の記録・点検の期限）を扱う。
//
// 原則
//   - 同じ備品を同時に 2 人へ貸さない（アプリで確かめ、DB の一意の索引でも拒否する）
//   - 点検の記録を付けると、次の点検の期限を更新する（期限通知の対象になる）
package equipment

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"gyomu/app/internal/audit"
	"gyomu/app/internal/biz"
	"gyomu/app/internal/deadline"
	"gyomu/app/internal/modules"
	"gyomu/app/internal/numbering"
	"gyomu/app/internal/opsscope"
	"gyomu/app/internal/rbac"
	"gyomu/app/internal/store"
	"gyomu/app/internal/timeutil"
	"gyomu/app/internal/trash"
)

// StateError の種類。
const (
	CodeNotAvailable = "not_available"
	CodeInvalidState = "invalid_state"
)

var statusLabels = map[string]string{"available": "使える", "lent": "貸出中", "repair": "修理・点検中", "retired": "廃棄済み"}

var resultLabels = map[string]string{"ok": "問題なし", "ng": "不具合あり", "repair": "修理が必要"}

func init() {
	numbering.RegisterNumberedColumn(numbering.CodeEquipment, "equipment", "code")
	deadline.Register(deadline.Source{
		Code: "equipment_inspection", Label: "備品の点検", Module: modules.Equipment, ReadPermission: rbac.PermEquipmentRead,
		DefaultLeadDays: 30, DefaultRepeatDays: 7, SortOrder: 30,
		Collect: func(ctx context.Context, q store.Queryer, until string) ([]deadline.Due, error) {
			return deadline.CollectSQL(ctx, q, `
                SELECT id, inspection_due_on, code || ' ' || name, '/equipment/' || id, manager_employee_id
                FROM equipment
                WHERE deleted_at IS NULL AND status <> 'retired' AND inspection_due_on IS NOT NULL AND inspection_due_on <= ?`, until)
		},
		// 備品を見る権限の範囲（管理する人の部署・自分のもの）に入る備品だけ
		Scope: func(ctx context.Context, q store.Queryer, p *rbac.Principal) (deadline.Cond, bool, error) {
			a, err := opsscope.For(ctx, q, p, rbac.PermEquipmentRead)
			if err != nil || a.IsAll() {
				return deadline.Cond{}, false, err
			}
			c, args := a.Clause(opsscope.Equipment, "ox_dq")
			return deadline.Cond{Clause: "i.source_id IN (SELECT ox_dq.id FROM equipment ox_dq WHERE " + c + ")", Args: args}, true, nil
		},
	})
}

// Service は備品の窓口。権限の確認は呼び出し側（HTTP 層）で行う。
type Service struct {
	db  *store.DB
	now func() time.Time
}

// NewService を作る。
func NewService(db *store.DB) *Service { return &Service{db: db, now: timeutil.Now} }

func (s *Service) today() string { return timeutil.DateIn(s.now(), timeutil.JST) }

func isDate(v string) bool {
	_, err := time.Parse(timeutil.DateLayout, v)
	return err == nil && len(v) == 10
}

func nz(p *int64) any {
	if p == nil || *p == 0 {
		return nil
	}
	return *p
}

func nullIfEmpty(v string) any {
	if v == "" {
		return nil
	}
	return v
}

// dueLevel は期限の近さを返す（overdue: 過ぎた / soon: leadDays 日以内 / 空: まだ先か期限なし）。
func dueLevel(due, today string, leadDays int) string {
	if due == "" {
		return ""
	}
	if due < today {
		return "overdue"
	}
	t, err := time.Parse(timeutil.DateLayout, today)
	if err != nil {
		return ""
	}
	if due <= t.AddDate(0, 0, leadDays).Format(timeutil.DateLayout) {
		return "soon"
	}
	return ""
}

// Loan は貸出 1 件。
type Loan struct {
	ID            int64  `json:"id"`
	EquipmentID   int64  `json:"equipment_id"`
	EquipmentCode string `json:"equipment_code"`
	EquipmentName string `json:"equipment_name"`
	EmployeeID    int64  `json:"employee_id"`
	EmployeeName  string `json:"employee_name"`
	LentOn        string `json:"lent_on"`
	DueOn         string `json:"due_on"`
	ReturnedOn    string `json:"returned_on"`
	Purpose       string `json:"purpose"`
	Note          string `json:"note"`
	Late          bool   `json:"late"`
}

// Inspection は点検の記録 1 件。
type Inspection struct {
	ID          int64  `json:"id"`
	EquipmentID int64  `json:"equipment_id"`
	InspectedOn string `json:"inspected_on"`
	Result      string `json:"result"`
	ResultLabel string `json:"result_label"`
	NextDueOn   string `json:"next_due_on"`
	Note        string `json:"note"`
	CreatedBy   string `json:"created_by"`
	CreatedAt   string `json:"created_at"`
}

// Equipment は備品 1 件（いまの貸出つき）。
type Equipment struct {
	ID                int64  `json:"id"`
	Code              string `json:"code"`
	Name              string `json:"name"`
	Category          string `json:"category"`
	Location          string `json:"location"`
	Status            string `json:"status"`
	StatusLabel       string `json:"status_label"`
	ManagerEmployeeID *int64 `json:"manager_employee_id"`
	ManagerName       string `json:"manager_name"`
	PurchasedOn       string `json:"purchased_on"`
	InspectionDueOn   string `json:"inspection_due_on"`
	InspectionLevel   string `json:"inspection_level"`
	Note              string `json:"note"`
	Version           int    `json:"version"`
	Loan              *Loan  `json:"loan"`
}

const equipmentColumns = `q.id, q.code, q.name, q.category, q.location, q.status, q.manager_employee_id,
    COALESCE(m.last_name || ' ' || m.first_name, ''), COALESCE(q.purchased_on, ''), COALESCE(q.inspection_due_on, ''), q.note, q.version,
    l.id, l.employee_id, COALESCE(le.last_name || ' ' || le.first_name, ''), COALESCE(l.lent_on, ''), COALESCE(l.due_on, ''), COALESCE(l.purpose, '')`

const equipmentFrom = ` FROM equipment q
    LEFT JOIN employee m ON m.id = q.manager_employee_id
    LEFT JOIN equipment_loan l ON l.equipment_id = q.id AND l.returned_on IS NULL
    LEFT JOIN employee le ON le.id = l.employee_id `

func scanEquipment(sc interface{ Scan(...any) error }, today string) (Equipment, error) {
	var e Equipment
	var mgr, loanID, loanEmp sql.NullInt64
	var loanName, lentOn, loanDue, purpose string
	err := sc.Scan(&e.ID, &e.Code, &e.Name, &e.Category, &e.Location, &e.Status, &mgr, &e.ManagerName, &e.PurchasedOn,
		&e.InspectionDueOn, &e.Note, &e.Version, &loanID, &loanEmp, &loanName, &lentOn, &loanDue, &purpose)
	if err != nil {
		return e, err
	}
	if mgr.Valid {
		v := mgr.Int64
		e.ManagerEmployeeID = &v
	}
	e.StatusLabel = statusLabels[e.Status]
	if e.Status != "retired" {
		e.InspectionLevel = dueLevel(e.InspectionDueOn, today, 30)
	}
	if loanID.Valid {
		e.Loan = &Loan{ID: loanID.Int64, EquipmentID: e.ID, EquipmentCode: e.Code, EquipmentName: e.Name,
			EmployeeID: loanEmp.Int64, EmployeeName: loanName, LentOn: lentOn, DueOn: loanDue, Purpose: purpose,
			Late: loanDue != "" && loanDue < today}
	}
	return e, nil
}

// Filter は一覧の条件。
type Filter struct {
	Q                  string
	Status             string
	IncludeRetired     bool
	BorrowerEmployeeID int64
	// Sort は並べ替えの指定（ListSort の項目。ゼロ値はいつもの並び順）
	Sort SortSpec
	// Access は、出す備品の範囲（備品を見る権限の範囲。opsscope）。nil なら限らない（業務の内部処理・テスト用）
	Access *opsscope.Access
}

// List は備品の一覧を返す。
func (s *Service) List(ctx context.Context, f Filter) ([]Equipment, error) {
	where := []string{"q.deleted_at IS NULL"}
	var args []any
	if f.Access != nil {
		c, ca := f.Access.Clause(opsscope.Equipment, "q")
		where = append(where, c)
		args = append(args, ca...)
	}
	if !f.IncludeRetired && f.Status != "retired" {
		where = append(where, "q.status <> 'retired'")
	}
	if f.Status != "" {
		where = append(where, "q.status = ?")
		args = append(args, f.Status)
	}
	if t := strings.TrimSpace(f.Q); t != "" {
		where = append(where, "(q.code LIKE ? OR q.name LIKE ? OR q.category LIKE ? OR q.location LIKE ?)")
		like := "%" + t + "%"
		args = append(args, like, like, like, like)
	}
	if f.BorrowerEmployeeID > 0 {
		where = append(where, "l.employee_id = ?")
		args = append(args, f.BorrowerEmployeeID)
	}
	rows, err := s.db.Read().QueryContext(ctx, `SELECT `+equipmentColumns+equipmentFrom+` WHERE `+strings.Join(where, " AND ")+`
        ORDER BY `+ListSort.OrderBy(f.Sort)+` LIMIT 2000`, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	today := s.today()
	out := []Equipment{}
	for rows.Next() {
		e, err := scanEquipment(rows, today)
		if err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// Get は備品 1 件を返す。
func (s *Service) Get(ctx context.Context, id int64) (*Equipment, error) {
	e, err := scanEquipment(s.db.Read().QueryRowContext(ctx, `SELECT `+equipmentColumns+equipmentFrom+` WHERE q.id = ? AND q.deleted_at IS NULL`, id), s.today())
	if errors.Is(err, sql.ErrNoRows) {
		return nil, store.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &e, nil
}

// Input は備品の入力。
type Input struct {
	ID                int64
	Code              string
	Name              string
	Category          string
	Location          string
	Status            string
	ManagerEmployeeID *int64
	PurchasedOn       string
	InspectionDueOn   string
	Note              string
	Version           int
	// RequestKey は登録の送信の識別子（押し直しで二重に登録しない。biz.LookupRequestKey）。
	RequestKey string
}

func translateDBError(err error) error {
	if err == nil {
		return nil
	}
	msg := err.Error()
	switch {
	case strings.Contains(msg, "ux_equipment_code"), strings.Contains(msg, "equipment.code"):
		return biz.InvalidField("code", "この備品コードはすでに使われています。")
	case strings.Contains(msg, "ux_equipment_loan_open"), strings.Contains(msg, "equipment_loan.equipment_id"):
		return biz.State(CodeNotAvailable, "この備品は、ちょうどほかの人に貸し出されました。", "画面を再読み込みしてください。")
	}
	return err
}

// Save は備品を登録・変更する。コードが空なら採番する。貸出中かどうかは貸出・返却の登録で決まる。
func (s *Service) Save(ctx context.Context, in Input, actor biz.Actor) (int64, error) {
	errs := map[string]string{}
	in.Name, in.Code = strings.TrimSpace(in.Name), strings.TrimSpace(in.Code)
	if in.Name == "" || len([]rune(in.Name)) > 100 {
		errs["name"] = "備品の名前を 100 文字以内で入力してください（例: プロジェクター）。"
	}
	if len([]rune(in.Code)) > 30 {
		errs["code"] = "備品コードは 30 文字以内にしてください。"
	}
	if len([]rune(in.Category)) > 40 {
		errs["category"] = "分類は 40 文字以内にしてください。"
	}
	if len([]rune(in.Location)) > 100 {
		errs["location"] = "置き場所は 100 文字以内にしてください。"
	}
	if in.Status == "" {
		in.Status = "available"
	}
	if _, ok := statusLabels[in.Status]; !ok {
		errs["status"] = "状態を選んでください。"
	}
	if in.PurchasedOn != "" && !isDate(in.PurchasedOn) {
		errs["purchased_on"] = "日付の形が正しくありません。"
	}
	if in.InspectionDueOn != "" && !isDate(in.InspectionDueOn) {
		errs["inspection_due_on"] = "日付の形が正しくありません。"
	}
	if len([]rune(in.Note)) > 1000 {
		errs["note"] = "メモは 1000 文字以内にしてください。"
	}
	if len(errs) > 0 {
		return 0, biz.Invalid(errs)
	}
	id := in.ID
	err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		if in.ManagerEmployeeID != nil && *in.ManagerEmployeeID != 0 {
			var n int
			if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM employee WHERE id = ? AND deleted_at IS NULL`, *in.ManagerEmployeeID).Scan(&n); err != nil {
				return err
			}
			if n == 0 {
				return biz.InvalidField("manager_employee_id", "管理する人が見つかりません。選び直してください。")
			}
		}
		now := timeutil.NowString()
		if id == 0 {
			// 同じ送信の識別子で登録済みなら、前に作った備品を返す（コードを採番し直さない）
			if rid, found, err := biz.LookupRequestKey(ctx, tx, in.RequestKey, "equipment", actor.UserID); err != nil || found {
				id = rid
				return err
			}
			if in.Status == "lent" {
				in.Status = "available"
			}
			if in.Code == "" {
				code, err := numbering.NextWithRetry(ctx, tx, numbering.CodeEquipment, s.now(), 4)
				if err != nil {
					return err
				}
				in.Code = code
			}
			res, err := tx.ExecContext(ctx, `
                INSERT INTO equipment (code, name, category, location, status, manager_employee_id, purchased_on, inspection_due_on, note,
                    created_at, created_by, updated_at, updated_by)
                VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
				in.Code, in.Name, strings.TrimSpace(in.Category), strings.TrimSpace(in.Location), in.Status, nz(in.ManagerEmployeeID),
				nullIfEmpty(in.PurchasedOn), nullIfEmpty(in.InspectionDueOn), strings.TrimSpace(in.Note), now, actor.UserID, now, actor.UserID)
			if err != nil {
				return translateDBError(err)
			}
			if id, err = res.LastInsertId(); err != nil {
				return err
			}
			if err := biz.SaveRequestKey(ctx, tx, in.RequestKey, "equipment", id, actor.UserID); err != nil {
				return err
			}
			return audit.Write(ctx, tx, actor.Entry(audit.ActionCreate, "equipment", id, fmt.Sprintf("備品 %s「%s」を登録しました", in.Code, in.Name), nil))
		}
		var cur string
		err := tx.QueryRowContext(ctx, `SELECT status FROM equipment WHERE id = ? AND deleted_at IS NULL`, id).Scan(&cur)
		if errors.Is(err, sql.ErrNoRows) {
			return store.ErrNotFound
		}
		if err != nil {
			return err
		}
		// 貸出中は返却の登録でだけ変わる。貸出中でない備品を、ここで「貸出中」にはできない
		if cur == "lent" {
			in.Status = "lent"
		} else if in.Status == "lent" {
			return biz.InvalidField("status", "貸出中にするときは「貸し出す」から登録してください。")
		}
		if in.Code == "" {
			return biz.InvalidField("code", "備品コードを入力してください。")
		}
		res, err := tx.ExecContext(ctx, `
            UPDATE equipment SET code = ?, name = ?, category = ?, location = ?, status = ?, manager_employee_id = ?, purchased_on = ?,
                inspection_due_on = ?, note = ?, updated_at = ?, updated_by = ?, version = version + 1
            WHERE id = ? AND deleted_at IS NULL AND version = ?`,
			in.Code, in.Name, strings.TrimSpace(in.Category), strings.TrimSpace(in.Location), in.Status, nz(in.ManagerEmployeeID),
			nullIfEmpty(in.PurchasedOn), nullIfEmpty(in.InspectionDueOn), strings.TrimSpace(in.Note), now, actor.UserID, id, in.Version)
		if err != nil {
			return translateDBError(err)
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return store.ErrConflict
		}
		return audit.Write(ctx, tx, actor.Entry(audit.ActionUpdate, "equipment", id, fmt.Sprintf("備品 %s「%s」を変更しました", in.Code, in.Name), nil))
	})
	return id, err
}

// Delete は備品を削除する（貸出中は削除できない。貸出・点検の記録は残る）。
func (s *Service) Delete(ctx context.Context, id int64, actor biz.Actor) error {
	return s.db.Tx(ctx, func(tx *sql.Tx) error {
		var code, name, status string
		err := tx.QueryRowContext(ctx, `SELECT code, name, status FROM equipment WHERE id = ? AND deleted_at IS NULL`, id).Scan(&code, &name, &status)
		if errors.Is(err, sql.ErrNoRows) {
			return store.ErrNotFound
		}
		if err != nil {
			return err
		}
		if status == "lent" {
			return biz.State(CodeInvalidState, "貸出中の備品は削除できません。", "返却を登録してから削除してください。")
		}
		if _, err := tx.ExecContext(ctx, `UPDATE equipment SET deleted_at = ?, updated_by = ? WHERE id = ?`, timeutil.NowString(), actor.UserID, id); err != nil {
			return err
		}
		if err := trash.Record(ctx, tx, trash.Entry{Kind: trash.KindEquipment, RecordID: id, Label: code + " " + name, Actor: actor}); err != nil {
			return err
		}
		return audit.Write(ctx, tx, actor.Entry(audit.ActionDelete, "equipment", id, fmt.Sprintf("備品 %s「%s」を削除しました（ごみ箱へ）", code, name), nil))
	})
}

// ---------------------------------------------------------------------------
// 貸出と返却
// ---------------------------------------------------------------------------

// LoanInput は貸出の入力。
type LoanInput struct {
	EquipmentID int64
	EmployeeID  int64
	LentOn      string
	DueOn       string
	Purpose     string
	Note        string
	RequestKey  string
}

// Lend は備品を貸し出す。同じ request_key の再送は記録しない。
func (s *Service) Lend(ctx context.Context, in LoanInput, actor biz.Actor) (int64, error) {
	errs := map[string]string{}
	today := s.today()
	if in.LentOn == "" {
		in.LentOn = today
	}
	if !isDate(in.LentOn) {
		errs["lent_on"] = "貸し出す日を選んでください。"
	} else if in.LentOn > today {
		errs["lent_on"] = "まだ来ていない日は選べません。"
	}
	if in.DueOn != "" && (!isDate(in.DueOn) || in.DueOn < in.LentOn) {
		errs["due_on"] = "返す予定の日は、貸し出す日と同じか後にしてください。"
	}
	if len([]rune(in.Purpose)) > 200 {
		errs["purpose"] = "使う目的は 200 文字以内にしてください。"
	}
	if in.EmployeeID <= 0 {
		errs["employee_id"] = "借りる人を選んでください。"
	}
	if len(errs) > 0 {
		return 0, biz.Invalid(errs)
	}
	var id int64
	err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		rid, found, err := biz.LookupRequestKey(ctx, tx, in.RequestKey, "equipment_loan", actor.UserID)
		if err != nil {
			return err
		}
		if found {
			id = rid
			return nil
		}
		var code, name, status string
		err = tx.QueryRowContext(ctx, `SELECT code, name, status FROM equipment WHERE id = ? AND deleted_at IS NULL`, in.EquipmentID).Scan(&code, &name, &status)
		if errors.Is(err, sql.ErrNoRows) {
			return biz.InvalidField("equipment_id", "備品が見つかりません。選び直してください。")
		}
		if err != nil {
			return err
		}
		switch status {
		case "lent":
			var who, since string
			_ = tx.QueryRowContext(ctx, `
                SELECT e.last_name || ' ' || e.first_name, l.lent_on FROM equipment_loan l JOIN employee e ON e.id = l.employee_id
                WHERE l.equipment_id = ? AND l.returned_on IS NULL`, in.EquipmentID).Scan(&who, &since)
			return biz.State(CodeNotAvailable, fmt.Sprintf("「%s」はいま %s さんに貸出中です（%s から）。", name, who, since), "返却されてから貸し出してください。")
		case "repair":
			return biz.State(CodeNotAvailable, fmt.Sprintf("「%s」は修理・点検中のため貸し出せません。", name), "点検で「問題なし」を記録すると貸し出せます。")
		case "retired":
			return biz.State(CodeNotAvailable, fmt.Sprintf("「%s」は廃棄済みです。", name), "")
		}
		var who, empStatus string
		err = tx.QueryRowContext(ctx, `SELECT last_name || ' ' || first_name, status FROM employee WHERE id = ? AND deleted_at IS NULL`, in.EmployeeID).Scan(&who, &empStatus)
		if errors.Is(err, sql.ErrNoRows) || empStatus == "retired" {
			return biz.InvalidField("employee_id", "借りる人が見つかりません（退職した人には貸し出せません）。")
		}
		if err != nil {
			return err
		}
		now := timeutil.NowString()
		res, err := tx.ExecContext(ctx, `
            INSERT INTO equipment_loan (equipment_id, employee_id, lent_on, due_on, purpose, note, created_at, created_by)
            VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			in.EquipmentID, in.EmployeeID, in.LentOn, nullIfEmpty(in.DueOn), strings.TrimSpace(in.Purpose), strings.TrimSpace(in.Note), now, actor.UserID)
		if err != nil {
			return translateDBError(err)
		}
		if id, err = res.LastInsertId(); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE equipment SET status = 'lent', updated_at = ?, version = version + 1 WHERE id = ?`, now, in.EquipmentID); err != nil {
			return err
		}
		if err := biz.SaveRequestKey(ctx, tx, in.RequestKey, "equipment_loan", id, actor.UserID); err != nil {
			return err
		}
		return audit.Write(ctx, tx, actor.Entry(audit.ActionCreate, "equipment_loan", id,
			fmt.Sprintf("備品 %s「%s」を %s さんに貸し出しました", code, name, who), nil))
	})
	return id, err
}

const loanColumns = `l.id, l.equipment_id, q.code, q.name, l.employee_id, e.last_name || ' ' || e.first_name, l.lent_on,
    COALESCE(l.due_on, ''), COALESCE(l.returned_on, ''), l.purpose, l.note`

const loanFrom = ` FROM equipment_loan l JOIN equipment q ON q.id = l.equipment_id JOIN employee e ON e.id = l.employee_id `

func scanLoan(sc interface{ Scan(...any) error }, today string) (Loan, error) {
	var l Loan
	err := sc.Scan(&l.ID, &l.EquipmentID, &l.EquipmentCode, &l.EquipmentName, &l.EmployeeID, &l.EmployeeName, &l.LentOn,
		&l.DueOn, &l.ReturnedOn, &l.Purpose, &l.Note)
	l.Late = l.ReturnedOn == "" && l.DueOn != "" && l.DueOn < today
	return l, err
}

// Loan は貸出 1 件を返す。
func (s *Service) Loan(ctx context.Context, id int64) (*Loan, error) {
	l, err := scanLoan(s.db.Read().QueryRowContext(ctx, `SELECT `+loanColumns+loanFrom+` WHERE l.id = ?`, id), s.today())
	if errors.Is(err, sql.ErrNoRows) {
		return nil, store.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &l, nil
}

// LoanFilter は貸出の一覧の条件。
type LoanFilter struct {
	EquipmentID int64
	EmployeeID  int64
	OpenOnly    bool
	// From・To は、その期間に貸し出していたもの（期間の前から借りている・まだ返していないものを含む）に絞る。
	// YYYY-MM-DD。空なら指定なし
	From, To string
	Limit    int
	Offset   int
	// Sort は並べ替えの指定（LoanSort の項目。ゼロ値はいつもの並び順）。一覧と出力で同じ並び順にする
	Sort SortSpec
	// Access は、備品の範囲（備品を見る権限の範囲）。見られる備品の貸出だけを返す。nil なら限らない（業務の内部処理・テスト用）
	Access *opsscope.Access
}

// Loans は貸出の記録を新しい順に返す。
func (s *Service) Loans(ctx context.Context, f LoanFilter) ([]Loan, error) {
	where := []string{"1=1"}
	var args []any
	if f.Access != nil {
		c, ca := f.Access.Clause(opsscope.Equipment, "q")
		where = append(where, "q.deleted_at IS NULL", c)
		args = append(args, ca...)
	}
	if f.EquipmentID > 0 {
		where = append(where, "l.equipment_id = ?")
		args = append(args, f.EquipmentID)
	}
	if f.EmployeeID > 0 {
		where = append(where, "l.employee_id = ?")
		args = append(args, f.EmployeeID)
	}
	if f.OpenOnly {
		where = append(where, "l.returned_on IS NULL")
	}
	if f.From != "" {
		where = append(where, "(l.returned_on IS NULL OR l.returned_on >= ?)")
		args = append(args, f.From)
	}
	if f.To != "" {
		where = append(where, "l.lent_on <= ?")
		args = append(args, f.To)
	}
	limit := f.Limit
	if limit <= 0 || limit > 1000 {
		limit = 200
	}
	rows, err := s.db.Read().QueryContext(ctx, `SELECT `+loanColumns+loanFrom+` WHERE `+strings.Join(where, " AND ")+`
        ORDER BY `+LoanSort.OrderBy(f.Sort)+` LIMIT ? OFFSET ?`, append(args, limit, f.Offset)...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	today := s.today()
	out := []Loan{}
	for rows.Next() {
		l, err := scanLoan(rows, today)
		if err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

// Return は返却を登録する。
func (s *Service) Return(ctx context.Context, loanID int64, returnedOn string, actor biz.Actor) error {
	today := s.today()
	if returnedOn == "" {
		returnedOn = today
	}
	if !isDate(returnedOn) || returnedOn > today {
		return biz.InvalidField("returned_on", "返した日を選んでください（まだ来ていない日は選べません）。")
	}
	return s.db.Tx(ctx, func(tx *sql.Tx) error {
		var equipmentID int64
		var lentOn, returned, name string
		err := tx.QueryRowContext(ctx, `
            SELECT l.equipment_id, l.lent_on, COALESCE(l.returned_on, ''), q.name
            FROM equipment_loan l JOIN equipment q ON q.id = l.equipment_id WHERE l.id = ?`, loanID).Scan(&equipmentID, &lentOn, &returned, &name)
		if errors.Is(err, sql.ErrNoRows) {
			return store.ErrNotFound
		}
		if err != nil {
			return err
		}
		if returned != "" {
			return biz.State(CodeInvalidState, "この貸出は、すでに返却されています。", "画面を再読み込みしてください。")
		}
		if returnedOn < lentOn {
			return biz.InvalidField("returned_on", "返した日は、貸し出した日（"+lentOn+"）と同じか後にしてください。")
		}
		now := timeutil.NowString()
		if _, err := tx.ExecContext(ctx, `UPDATE equipment_loan SET returned_on = ?, returned_by = ? WHERE id = ? AND returned_on IS NULL`,
			returnedOn, actor.UserID, loanID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE equipment SET status = 'available', updated_at = ?, version = version + 1 WHERE id = ? AND status = 'lent'`,
			now, equipmentID); err != nil {
			return err
		}
		return audit.Write(ctx, tx, actor.Entry(audit.ActionUpdate, "equipment_loan", loanID, "備品「"+name+"」の返却を登録しました", nil))
	})
}

// ---------------------------------------------------------------------------
// 点検
// ---------------------------------------------------------------------------

// InspectionInput は点検の入力。
type InspectionInput struct {
	EquipmentID int64
	InspectedOn string
	Result      string
	NextDueOn   string
	Note        string
	// RequestKey は登録の送信の識別子（押し直しで二重に記録しない。biz.LookupRequestKey）。
	RequestKey string
}

// Inspect は点検を記録し、次の点検の期限と状態を更新する。
// 不具合があれば「修理・点検中」にし（貸し出せなくする）、問題なしなら「使える」に戻す。
func (s *Service) Inspect(ctx context.Context, in InspectionInput, actor biz.Actor) (int64, error) {
	errs := map[string]string{}
	today := s.today()
	if in.InspectedOn == "" {
		in.InspectedOn = today
	}
	if !isDate(in.InspectedOn) || in.InspectedOn > today {
		errs["inspected_on"] = "点検した日を選んでください（まだ来ていない日は選べません）。"
	}
	if _, ok := resultLabels[in.Result]; !ok {
		errs["result"] = "点検の結果を選んでください。"
	}
	if in.NextDueOn != "" && (!isDate(in.NextDueOn) || in.NextDueOn <= in.InspectedOn) {
		errs["next_due_on"] = "次の点検の期限は、点検した日より後にしてください。"
	}
	if len([]rune(in.Note)) > 500 {
		errs["note"] = "メモは 500 文字以内にしてください。"
	}
	if len(errs) > 0 {
		return 0, biz.Invalid(errs)
	}
	var id int64
	err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		if rid, found, err := biz.LookupRequestKey(ctx, tx, in.RequestKey, "equipment_inspection", actor.UserID); err != nil || found {
			id = rid
			return err
		}
		var name, status string
		err := tx.QueryRowContext(ctx, `SELECT name, status FROM equipment WHERE id = ? AND deleted_at IS NULL`, in.EquipmentID).Scan(&name, &status)
		if errors.Is(err, sql.ErrNoRows) {
			return store.ErrNotFound
		}
		if err != nil {
			return err
		}
		if status == "retired" {
			return biz.State(CodeInvalidState, "廃棄済みの備品には点検を記録できません。", "")
		}
		now := timeutil.NowString()
		res, err := tx.ExecContext(ctx, `
            INSERT INTO equipment_inspection (equipment_id, inspected_on, result, next_due_on, note, created_at, created_by)
            VALUES (?, ?, ?, ?, ?, ?, ?)`, in.EquipmentID, in.InspectedOn, in.Result, nullIfEmpty(in.NextDueOn), strings.TrimSpace(in.Note), now, actor.UserID)
		if err != nil {
			return err
		}
		if id, err = res.LastInsertId(); err != nil {
			return err
		}
		if err := biz.SaveRequestKey(ctx, tx, in.RequestKey, "equipment_inspection", id, actor.UserID); err != nil {
			return err
		}
		next := status
		switch {
		case in.Result != "ok" && status == "available":
			next = "repair"
		case in.Result == "ok" && status == "repair":
			next = "available"
		}
		if _, err := tx.ExecContext(ctx, `
            UPDATE equipment SET status = ?, inspection_due_on = COALESCE(?, inspection_due_on), updated_at = ?, updated_by = ?, version = version + 1
            WHERE id = ?`, next, nullIfEmpty(in.NextDueOn), now, actor.UserID, in.EquipmentID); err != nil {
			return err
		}
		return audit.Write(ctx, tx, actor.Entry(audit.ActionCreate, "equipment_inspection", id,
			fmt.Sprintf("備品「%s」の点検（%s）を記録しました", name, resultLabels[in.Result]), nil))
	})
	return id, err
}

// Inspections は点検の記録を新しい順に返す。
func (s *Service) Inspections(ctx context.Context, equipmentID int64) ([]Inspection, error) {
	rows, err := s.db.Read().QueryContext(ctx, `
        SELECT i.id, i.equipment_id, i.inspected_on, i.result, COALESCE(i.next_due_on, ''), i.note, COALESCE(u.display_name, ''), i.created_at
        FROM equipment_inspection i LEFT JOIN app_user u ON u.id = i.created_by
        WHERE i.equipment_id = ? ORDER BY i.inspected_on DESC, i.id DESC LIMIT 200`, equipmentID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []Inspection{}
	for rows.Next() {
		var x Inspection
		if err := rows.Scan(&x.ID, &x.EquipmentID, &x.InspectedOn, &x.Result, &x.NextDueOn, &x.Note, &x.CreatedBy, &x.CreatedAt); err != nil {
			return nil, err
		}
		x.ResultLabel = resultLabels[x.Result]
		out = append(out, x)
	}
	return out, rows.Err()
}
