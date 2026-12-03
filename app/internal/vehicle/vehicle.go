// Package vehicle は社用車（台帳・運転の記録・車検と保険の期限）を扱う。
//
// 予約は予定（schedule_event.vehicle_id）と同じ仕組みを使い、同じ車の時間の重なりを拒否する
// （schedule パッケージで確かめ、DB のトリガでも拒否する）。
package vehicle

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
	"gyomu/app/internal/opsscope"
	"gyomu/app/internal/rbac"
	"gyomu/app/internal/store"
	"gyomu/app/internal/timeutil"
	"gyomu/app/internal/trash"
)

// CodeHasReservations は、これからの予約がある車を削除しようとしたとき。
const CodeHasReservations = "has_reservations"

func init() {
	register := func(code, label, column string, order int) {
		deadline.Register(deadline.Source{
			Code: code, Label: label, Module: modules.Vehicle, ReadPermission: rbac.PermVehicleRead,
			DefaultLeadDays: 60, DefaultRepeatDays: 7, SortOrder: order,
			Collect: func(ctx context.Context, q store.Queryer, until string) ([]deadline.Due, error) {
				return deadline.CollectSQL(ctx, q, `
                    SELECT id, `+column+`, name || CASE WHEN plate_no <> '' THEN '（' || plate_no || '）' ELSE '' END, '/vehicles/' || id, NULL
                    FROM vehicle
                    WHERE deleted_at IS NULL AND is_active = 1 AND `+column+` IS NOT NULL AND `+column+` <= ?`, until)
			},
			// 車両を見る権限の範囲に入る車だけ（車両は全社共通。自分のみの範囲では、運転・予約した車だけ）
			Scope: func(ctx context.Context, q store.Queryer, p *rbac.Principal) (deadline.Cond, bool, error) {
				a, err := opsscope.For(ctx, q, p, rbac.PermVehicleRead)
				if err != nil || a.IsAll() {
					return deadline.Cond{}, false, err
				}
				c, args := a.Clause(opsscope.Vehicle, "ox_dv")
				return deadline.Cond{Clause: "i.source_id IN (SELECT ox_dv.id FROM vehicle ox_dv WHERE " + c + ")", Args: args}, true, nil
			},
		})
	}
	register("vehicle_inspection", "車両の車検", "inspection_due_on", 10)
	register("vehicle_insurance", "車両の保険", "insurance_due_on", 20)
}

// Service は車両の窓口。権限の確認は呼び出し側（HTTP 層）で行う。
type Service struct {
	db  *store.DB
	now func() time.Time
}

// NewService を作る。
func NewService(db *store.DB) *Service { return &Service{db: db, now: timeutil.Now} }

// SetClock はテスト用に時計を差し替える。
func (s *Service) SetClock(fn func() time.Time) { s.now = fn }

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

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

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

// Vehicle は車 1 台。
type Vehicle struct {
	ID              int64  `json:"id"`
	Name            string `json:"name"`
	PlateNo         string `json:"plate_no"`
	Capacity        int    `json:"capacity"`
	InspectionDueOn string `json:"inspection_due_on"`
	InsuranceDueOn  string `json:"insurance_due_on"`
	OdometerKm      int64  `json:"odometer_km"`
	IsActive        bool   `json:"is_active"`
	Note            string `json:"note"`
	Version         int    `json:"version"`
	// InspectionLevel・InsuranceLevel は期限の近さ（overdue / soon / 空）
	InspectionLevel string `json:"inspection_level"`
	InsuranceLevel  string `json:"insurance_level"`
	// UpcomingCount は、これからの予約の数
	UpcomingCount int `json:"upcoming_count"`
}

const vehicleColumns = `v.id, v.name, v.plate_no, v.capacity, COALESCE(v.inspection_due_on, ''), COALESCE(v.insurance_due_on, ''),
    v.odometer_km, v.is_active, v.note, v.version,
    (SELECT COUNT(*) FROM schedule_event e WHERE e.vehicle_id = v.id AND e.deleted_at IS NULL AND COALESCE(e.repeat_end_at, e.end_at) > ?) AS upcoming_count`

func scanVehicle(sc interface{ Scan(...any) error }, today string) (Vehicle, error) {
	var v Vehicle
	var active int
	err := sc.Scan(&v.ID, &v.Name, &v.PlateNo, &v.Capacity, &v.InspectionDueOn, &v.InsuranceDueOn, &v.OdometerKm, &active, &v.Note, &v.Version,
		&v.UpcomingCount)
	v.IsActive = active == 1
	v.InspectionLevel = dueLevel(v.InspectionDueOn, today, 60)
	v.InsuranceLevel = dueLevel(v.InsuranceDueOn, today, 60)
	return v, err
}

// ListFor は、a（車両を見る権限の範囲）に入る車の一覧を返す。
func (s *Service) ListFor(ctx context.Context, a opsscope.Access, includeInactive bool, spec SortSpec) ([]Vehicle, error) {
	return s.list(ctx, &a, includeInactive, spec)
}

func (s *Service) list(ctx context.Context, a *opsscope.Access, includeInactive bool, spec SortSpec) ([]Vehicle, error) {
	where := "v.deleted_at IS NULL"
	args := []any{timeutil.NowString()}
	if !includeInactive {
		where += " AND v.is_active = 1"
	}
	if a != nil {
		c, ca := a.Clause(opsscope.Vehicle, "v")
		where += " AND " + c
		args = append(args, ca...)
	}
	rows, err := s.db.Read().QueryContext(ctx, `SELECT `+vehicleColumns+` FROM vehicle v WHERE `+where+` ORDER BY `+ListSort.OrderBy(spec), args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	today := s.today()
	out := []Vehicle{}
	for rows.Next() {
		v, err := scanVehicle(rows, today)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// Get は車 1 台を返す。
func (s *Service) Get(ctx context.Context, id int64) (*Vehicle, error) {
	v, err := scanVehicle(s.db.Read().QueryRowContext(ctx, `SELECT `+vehicleColumns+` FROM vehicle v WHERE v.id = ? AND v.deleted_at IS NULL`,
		timeutil.NowString(), id), s.today())
	if errors.Is(err, sql.ErrNoRows) {
		return nil, store.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &v, nil
}

// Input は車の入力。
type Input struct {
	ID              int64
	Name            string
	PlateNo         string
	Capacity        int
	InspectionDueOn string
	InsuranceDueOn  string
	OdometerKm      int64
	IsActive        bool
	Note            string
	Version         int
	// RequestKey は登録の送信の識別子（押し直しで二重に登録しない。biz.LookupRequestKey）。
	RequestKey string
}

// Save は車を登録・変更する。
func (s *Service) Save(ctx context.Context, in Input, actor biz.Actor) (int64, error) {
	errs := map[string]string{}
	in.Name, in.PlateNo = strings.TrimSpace(in.Name), strings.TrimSpace(in.PlateNo)
	if in.Name == "" || len([]rune(in.Name)) > 40 {
		errs["name"] = "車の名前を 40 文字以内で入力してください（例: 営業車 1 号）。"
	}
	if len([]rune(in.PlateNo)) > 20 {
		errs["plate_no"] = "ナンバーは 20 文字以内にしてください。"
	}
	if in.Capacity < 0 || in.Capacity > 100 {
		errs["capacity"] = "乗車定員は 0〜100 人で入力してください（0 は指定なし）。"
	}
	if in.InspectionDueOn != "" && !isDate(in.InspectionDueOn) {
		errs["inspection_due_on"] = "日付の形が正しくありません。"
	}
	if in.InsuranceDueOn != "" && !isDate(in.InsuranceDueOn) {
		errs["insurance_due_on"] = "日付の形が正しくありません。"
	}
	if in.OdometerKm < 0 || in.OdometerKm > 9_999_999 {
		errs["odometer_km"] = "走行距離は 0〜9,999,999 km で入力してください。"
	}
	if len([]rune(in.Note)) > 200 {
		errs["note"] = "メモは 200 文字以内にしてください。"
	}
	if len(errs) > 0 {
		return 0, biz.Invalid(errs)
	}
	id := in.ID
	err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		now := timeutil.NowString()
		if id == 0 {
			if rid, found, err := biz.LookupRequestKey(ctx, tx, in.RequestKey, "vehicle", actor.UserID); err != nil || found {
				id = rid
				return err
			}
			res, err := tx.ExecContext(ctx, `
                INSERT INTO vehicle (name, plate_no, capacity, inspection_due_on, insurance_due_on, odometer_km, is_active, note, created_at, updated_at)
                VALUES (?, ?, ?, ?, ?, ?, 1, ?, ?, ?)`,
				in.Name, in.PlateNo, in.Capacity, nullIfEmpty(in.InspectionDueOn), nullIfEmpty(in.InsuranceDueOn), in.OdometerKm,
				strings.TrimSpace(in.Note), now, now)
			if err != nil {
				return err
			}
			if id, err = res.LastInsertId(); err != nil {
				return err
			}
			if err := biz.SaveRequestKey(ctx, tx, in.RequestKey, "vehicle", id, actor.UserID); err != nil {
				return err
			}
			return audit.Write(ctx, tx, actor.Entry(audit.ActionCreate, "vehicle", id, "車「"+in.Name+"」を登録しました", nil))
		}
		res, err := tx.ExecContext(ctx, `
            UPDATE vehicle SET name = ?, plate_no = ?, capacity = ?, inspection_due_on = ?, insurance_due_on = ?, odometer_km = ?,
                is_active = ?, note = ?, updated_at = ?, version = version + 1
            WHERE id = ? AND deleted_at IS NULL AND version = ?`,
			in.Name, in.PlateNo, in.Capacity, nullIfEmpty(in.InspectionDueOn), nullIfEmpty(in.InsuranceDueOn), in.OdometerKm,
			boolInt(in.IsActive), strings.TrimSpace(in.Note), now, id, in.Version)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return store.ErrConflict
		}
		return audit.Write(ctx, tx, actor.Entry(audit.ActionUpdate, "vehicle", id, "車「"+in.Name+"」を変更しました", nil))
	})
	return id, err
}

// Delete は車を削除する（これからの予約があると削除できない。過去の予約と運転の記録は残す）。
func (s *Service) Delete(ctx context.Context, id int64, actor biz.Actor) error {
	return s.db.Tx(ctx, func(tx *sql.Tx) error {
		var name string
		var active int
		err := tx.QueryRowContext(ctx, `SELECT name, is_active FROM vehicle WHERE id = ? AND deleted_at IS NULL`, id).Scan(&name, &active)
		if errors.Is(err, sql.ErrNoRows) {
			return store.ErrNotFound
		}
		if err != nil {
			return err
		}
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM schedule_event WHERE vehicle_id = ? AND deleted_at IS NULL AND COALESCE(repeat_end_at, end_at) > ?`,
			id, timeutil.NowString()).Scan(&n); err != nil {
			return err
		}
		if n > 0 {
			return biz.State(CodeHasReservations, fmt.Sprintf("「%s」には、これからの予約が %d 件あります。", name, n),
				"予約をほかの車に移すか取り消してから削除してください。使わなくするだけなら「使わない」にしてください。")
		}
		if _, err := tx.ExecContext(ctx, `UPDATE vehicle SET deleted_at = ?, is_active = 0 WHERE id = ?`, timeutil.NowString(), id); err != nil {
			return err
		}
		// ごみ箱に入れる（戻すと、削除する前の「使う・使わない」に戻す）
		if err := trash.Record(ctx, tx, trash.Entry{Kind: trash.KindVehicle, RecordID: id, Label: name,
			Prior: map[string]any{"is_active": active}, Actor: actor}); err != nil {
			return err
		}
		return audit.Write(ctx, tx, actor.Entry(audit.ActionDelete, "vehicle", id, "車「"+name+"」を削除しました（ごみ箱へ）", nil))
	})
}

// ---------------------------------------------------------------------------
// 運転の記録
// ---------------------------------------------------------------------------

// Log は運転の記録 1 件。
type Log struct {
	ID           int64  `json:"id"`
	VehicleID    int64  `json:"vehicle_id"`
	VehicleName  string `json:"vehicle_name"`
	EmployeeID   *int64 `json:"employee_id"`
	EmployeeName string `json:"employee_name"`
	DrivenOn     string `json:"driven_on"`
	StartKm      int64  `json:"start_km"`
	EndKm        int64  `json:"end_km"`
	DistanceKm   int64  `json:"distance_km"`
	Purpose      string `json:"purpose"`
	Note         string `json:"note"`
	CreatedAt    string `json:"created_at"`
}

// LogInput は運転の記録の入力。
type LogInput struct {
	VehicleID  int64
	EmployeeID *int64
	DrivenOn   string
	StartKm    int64
	EndKm      int64
	Purpose    string
	Note       string
	RequestKey string
}

// LogFilter は運転の記録の一覧の条件。
type LogFilter struct {
	// VehicleID は 0 ならすべての車
	VehicleID int64
	// From・To は運転した日の範囲（YYYY-MM-DD。空なら指定なし）
	From, To string
	// IncludeInactive は、使わない車の記録も含めるか。削除した車の記録は含めない
	IncludeInactive bool
	// Limit は 1〜1000（範囲外は 100）
	Limit  int
	Offset int
	// Access は、車両を見る権限の範囲。見られる車の、見られる運転の記録（運転した人の部署・自分の記録）だけを返す。
	// nil なら限らない（業務の内部処理・テスト用）
	Access *opsscope.Access
}

// ListLogs は運転の記録を、運転した日の新しい順に返す。
func (s *Service) ListLogs(ctx context.Context, f LogFilter) ([]Log, error) {
	limit := f.Limit
	if limit <= 0 || limit > 1000 {
		limit = 100
	}
	// ごみ箱に入れた運転の記録は出さない
	where := []string{"v.deleted_at IS NULL", "l.deleted_at IS NULL"}
	var args []any
	if f.Access != nil {
		vc, va := f.Access.Clause(opsscope.Vehicle, "v")
		lc, la := f.Access.Clause(opsscope.VehicleLog, "l")
		where = append(where, vc, lc)
		args = append(append(args, va...), la...)
	}
	if f.VehicleID > 0 {
		where = append(where, "l.vehicle_id = ?")
		args = append(args, f.VehicleID)
	}
	if !f.IncludeInactive {
		where = append(where, "v.is_active = 1")
	}
	if f.From != "" {
		where = append(where, "l.driven_on >= ?")
		args = append(args, f.From)
	}
	if f.To != "" {
		where = append(where, "l.driven_on <= ?")
		args = append(args, f.To)
	}
	rows, err := s.db.Read().QueryContext(ctx, `
        SELECT l.id, l.vehicle_id, v.name, l.employee_id, COALESCE(e.last_name || ' ' || e.first_name, ''), l.driven_on,
               l.start_km, l.end_km, l.purpose, l.note, l.created_at
        FROM vehicle_log l JOIN vehicle v ON v.id = l.vehicle_id LEFT JOIN employee e ON e.id = l.employee_id
        WHERE `+strings.Join(where, " AND ")+` ORDER BY l.driven_on DESC, l.id DESC LIMIT ? OFFSET ?`, append(args, limit, f.Offset)...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []Log{}
	for rows.Next() {
		var l Log
		var emp sql.NullInt64
		if err := rows.Scan(&l.ID, &l.VehicleID, &l.VehicleName, &emp, &l.EmployeeName, &l.DrivenOn, &l.StartKm, &l.EndKm,
			&l.Purpose, &l.Note, &l.CreatedAt); err != nil {
			return nil, err
		}
		if emp.Valid {
			v := emp.Int64
			l.EmployeeID = &v
		}
		l.DistanceKm = l.EndKm - l.StartKm
		out = append(out, l)
	}
	return out, rows.Err()
}

// AddLog は運転の記録を追加し、車の走行距離を進める。同じ request_key の再送は記録しない。
func (s *Service) AddLog(ctx context.Context, in LogInput, actor biz.Actor) (int64, error) {
	errs := map[string]string{}
	if in.DrivenOn == "" {
		in.DrivenOn = s.today()
	}
	if !isDate(in.DrivenOn) || in.DrivenOn > s.today() {
		errs["driven_on"] = "運転した日を選んでください（まだ来ていない日は選べません）。"
	}
	if in.StartKm < 0 || in.StartKm > 9_999_999 {
		errs["start_km"] = "出発時のメーターを入力してください。"
	}
	if in.EndKm < in.StartKm {
		errs["end_km"] = "到着時のメーターは、出発時と同じか大きい値にしてください。"
	} else if in.EndKm-in.StartKm > 5000 {
		errs["end_km"] = "1 回の運転で 5,000 km を超えています。メーターの値を確かめてください。"
	}
	if len([]rune(in.Purpose)) > 200 {
		errs["purpose"] = "行き先・目的は 200 文字以内にしてください。"
	}
	if len(errs) > 0 {
		return 0, biz.Invalid(errs)
	}
	var id int64
	err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		rid, found, err := biz.LookupRequestKey(ctx, tx, in.RequestKey, "vehicle_log", actor.UserID)
		if err != nil {
			return err
		}
		if found {
			id = rid
			return nil
		}
		var name string
		err = tx.QueryRowContext(ctx, `SELECT name FROM vehicle WHERE id = ? AND deleted_at IS NULL`, in.VehicleID).Scan(&name)
		if errors.Is(err, sql.ErrNoRows) {
			return store.ErrNotFound
		}
		if err != nil {
			return err
		}
		now := timeutil.NowString()
		res, err := tx.ExecContext(ctx, `
            INSERT INTO vehicle_log (vehicle_id, employee_id, driven_on, start_km, end_km, purpose, note, created_at, created_by)
            VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			in.VehicleID, nz(in.EmployeeID), in.DrivenOn, in.StartKm, in.EndKm, strings.TrimSpace(in.Purpose), strings.TrimSpace(in.Note), now, actor.UserID)
		if err != nil {
			return err
		}
		if id, err = res.LastInsertId(); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE vehicle SET odometer_km = MAX(odometer_km, ?), updated_at = ?, version = version + 1 WHERE id = ?`,
			in.EndKm, now, in.VehicleID); err != nil {
			return err
		}
		if err := biz.SaveRequestKey(ctx, tx, in.RequestKey, "vehicle_log", id, actor.UserID); err != nil {
			return err
		}
		return audit.Write(ctx, tx, actor.Entry(audit.ActionCreate, "vehicle_log", id,
			fmt.Sprintf("車「%s」の運転（%s・%d km）を記録しました", name, in.DrivenOn, in.EndKm-in.StartKm), nil))
	})
	return id, err
}

// DeleteLog は運転の記録を削除する（管理する人の操作。ごみ箱へ入れ、操作履歴に残る）。
func (s *Service) DeleteLog(ctx context.Context, vehicleID, id int64, actor biz.Actor) error {
	return s.db.Tx(ctx, func(tx *sql.Tx) error {
		var date, name string
		var km int64
		err := tx.QueryRowContext(ctx, `SELECT l.driven_on, l.end_km - l.start_km, v.name FROM vehicle_log l JOIN vehicle v ON v.id = l.vehicle_id
            WHERE l.id = ? AND l.vehicle_id = ? AND l.deleted_at IS NULL`, id, vehicleID).Scan(&date, &km, &name)
		if errors.Is(err, sql.ErrNoRows) {
			return store.ErrNotFound
		}
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE vehicle_log SET deleted_at = ? WHERE id = ? AND deleted_at IS NULL`, timeutil.NowString(), id); err != nil {
			return err
		}
		if err := trash.Record(ctx, tx, trash.Entry{Kind: trash.KindVehicleLog, RecordID: id,
			Label: fmt.Sprintf("%s・%d km", date, km), Origin: "車「" + name + "」の運転の記録", Actor: actor}); err != nil {
			return err
		}
		return audit.Write(ctx, tx, actor.Entry(audit.ActionDelete, "vehicle_log", id, fmt.Sprintf("運転の記録（%s・%d km）を削除しました（ごみ箱へ）", date, km), nil))
	})
}
