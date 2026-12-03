// Package schedule は予定（個人・部署・全社）と、会議室・応接室・社用車の予約を扱う。
//
// 原則
//   - 時刻は UTC の RFC3339 で保存し、画面とのやりとりは日本時間の日付・時刻で行う
//   - 同じ部屋・同じ車の予約の重なりは拒否する（アプリで確かめ、くり返しでない予約どうしは DB のトリガでも拒否する）
//   - 参加者の予定の重なりは止めずに知らせる（会議の調整は人が判断するため）
//   - 他人の「非公開」の予定は、時間帯だけを見せ、件名・場所・メモは見せない
//   - くり返しの予定は 1 行で持ち、見るときに期間の分だけ展開する（recurrence.go・save.go）
package schedule

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"gyomu/app/internal/audit"
	"gyomu/app/internal/biz"
	"gyomu/app/internal/store"
	"gyomu/app/internal/timeutil"
	"gyomu/app/internal/trash"
)

// StateError の種類。
const (
	CodeRoomConflict    = "room_conflict"
	CodeHasReservations = "has_reservations"
	CodeRoomInactive    = "room_inactive"
	CodeVehicleConflict = "vehicle_conflict"
	CodeVehicleInactive = "vehicle_inactive"
)

// スコープ（予定の見せ方の区分）。
const (
	ScopePersonal   = "personal"
	ScopeDepartment = "department"
	ScopeCompany    = "company"
)

var scopeLabels = map[string]string{ScopePersonal: "個人", ScopeDepartment: "部署", ScopeCompany: "全社"}

var loc = timeutil.JST

// Service は予定と部屋の予約の窓口。権限の確認は呼び出し側（HTTP 層）で行う。
type Service struct {
	db *store.DB
}

// NewService を作る。
func NewService(db *store.DB) *Service { return &Service{db: db} }

// Viewer は予定を見る人（非公開の予定の扱いと、変更できるかの判断に使う。access.go）。
type Viewer struct {
	UserID     int64
	EmployeeID *int64
	// Manager は、ほかの人の予定（非公開の個人の予定を除く）・全社の予定を管理できる（schedule.event:manage）。
	Manager bool
	// Delegated は、代理を任されている持ち主の社員 ID ごとの、いま効いている代理（毎回の要求で DB から作る。Service.Grants）。
	Delegated map[int64]Grant
}

func translateDBError(err error) error {
	if err == nil {
		return nil
	}
	if strings.Contains(err.Error(), "room_conflict") {
		return biz.State(CodeRoomConflict, "この時間は、ほかの予約と重なっています。", "時間か部屋を変えてください。")
	}
	if strings.Contains(err.Error(), "vehicle_conflict") {
		return biz.State(CodeVehicleConflict, "この時間は、この車のほかの予約と重なっています。", "時間か車を変えてください。")
	}
	return err
}

// ---------------------------------------------------------------------------
// 部屋
// ---------------------------------------------------------------------------

// Room は会議室・応接室。
type Room struct {
	ID        int64  `json:"id"`
	Name      string `json:"name"`
	Capacity  int    `json:"capacity"`
	Note      string `json:"note"`
	IsActive  bool   `json:"is_active"`
	SortOrder int    `json:"sort_order"`
	Version   int    `json:"version"`
	// RequestKey は登録の送信の識別子（押し直しで二重に登録しない。一覧では空）。
	RequestKey string `json:"request_key,omitempty"`
}

// Rooms は部屋の一覧を返す。
func (s *Service) Rooms(ctx context.Context, includeInactive bool) ([]Room, error) {
	where := "deleted_at IS NULL"
	if !includeInactive {
		where += " AND is_active = 1"
	}
	rows, err := s.db.Read().QueryContext(ctx, `
        SELECT id, name, capacity, note, is_active, sort_order, version FROM room
        WHERE `+where+` ORDER BY sort_order, id`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []Room{}
	for rows.Next() {
		var r Room
		var active int
		if err := rows.Scan(&r.ID, &r.Name, &r.Capacity, &r.Note, &active, &r.SortOrder, &r.Version); err != nil {
			return nil, err
		}
		r.IsActive = active == 1
		out = append(out, r)
	}
	return out, rows.Err()
}

// SaveRoom は部屋を登録・変更する。
func (s *Service) SaveRoom(ctx context.Context, r Room, actor biz.Actor) (int64, error) {
	name := strings.TrimSpace(r.Name)
	errs := map[string]string{}
	if name == "" || len([]rune(name)) > 40 {
		errs["name"] = "部屋の名前を 40 文字以内で入力してください（例: 会議室A）。"
	}
	if r.Capacity < 0 || r.Capacity > 1000 {
		errs["capacity"] = "定員は 0〜1000 人で入力してください（0 は指定なし）。"
	}
	if len([]rune(r.Note)) > 200 {
		errs["note"] = "メモは 200 文字以内にしてください。"
	}
	if len(errs) > 0 {
		return 0, biz.Invalid(errs)
	}
	id := r.ID
	err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		now := timeutil.NowString()
		if id == 0 {
			if rid, found, err := biz.LookupRequestKey(ctx, tx, r.RequestKey, "room", actor.UserID); err != nil || found {
				id = rid
				return err
			}
			res, err := tx.ExecContext(ctx, `
                INSERT INTO room (name, capacity, note, is_active, sort_order, created_at, updated_at)
                VALUES (?, ?, ?, 1, ?, ?, ?)`, name, r.Capacity, strings.TrimSpace(r.Note), r.SortOrder, now, now)
			if err != nil {
				return err
			}
			if id, err = res.LastInsertId(); err != nil {
				return err
			}
			if err := biz.SaveRequestKey(ctx, tx, r.RequestKey, "room", id, actor.UserID); err != nil {
				return err
			}
			return audit.Write(ctx, tx, actor.Entry(audit.ActionCreate, "room", id, "部屋「"+name+"」を登録しました", nil))
		}
		res, err := tx.ExecContext(ctx, `
            UPDATE room SET name = ?, capacity = ?, note = ?, is_active = ?, sort_order = ?, updated_at = ?, version = version + 1
            WHERE id = ? AND deleted_at IS NULL AND version = ?`,
			name, r.Capacity, strings.TrimSpace(r.Note), boolInt(r.IsActive), r.SortOrder, now, id, r.Version)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return store.ErrConflict
		}
		return audit.Write(ctx, tx, actor.Entry(audit.ActionUpdate, "room", id, "部屋「"+name+"」を変更しました", r))
	})
	return id, err
}

// DeleteRoom は部屋を削除する（これからの予約があると削除できない。過去の予約は記録として残す）。
// くり返しの予約は、最後の回が終わるまで「これからの予約」として数える。
func (s *Service) DeleteRoom(ctx context.Context, id int64, actor biz.Actor) error {
	return s.db.Tx(ctx, func(tx *sql.Tx) error {
		var name string
		var active int
		err := tx.QueryRowContext(ctx, `SELECT name, is_active FROM room WHERE id = ? AND deleted_at IS NULL`, id).Scan(&name, &active)
		if errors.Is(err, sql.ErrNoRows) {
			return store.ErrNotFound
		}
		if err != nil {
			return err
		}
		var n int
		if err := tx.QueryRowContext(ctx, `
            SELECT COUNT(*) FROM schedule_event WHERE room_id = ? AND deleted_at IS NULL AND COALESCE(repeat_end_at, end_at) > ?`,
			id, timeutil.NowString()).Scan(&n); err != nil {
			return err
		}
		if n > 0 {
			return biz.State(CodeHasReservations, fmt.Sprintf("「%s」には、これからの予約が %d 件あります。", name, n),
				"予約を別の部屋に移すか取り消してから削除してください。使わなくするだけなら「使わない」にしてください。")
		}
		if _, err := tx.ExecContext(ctx, `UPDATE room SET deleted_at = ?, is_active = 0 WHERE id = ?`, timeutil.NowString(), id); err != nil {
			return err
		}
		// ごみ箱に入れる（戻すと、削除する前の「使う・使わない」に戻す）
		if err := trash.Record(ctx, tx, trash.Entry{Kind: trash.KindRoom, RecordID: id, Label: name,
			Prior: map[string]any{"is_active": active}, Actor: actor}); err != nil {
			return err
		}
		return audit.Write(ctx, tx, actor.Entry(audit.ActionDelete, "room", id, "部屋「"+name+"」を削除しました（ごみ箱へ）", nil))
	})
}

// ---------------------------------------------------------------------------
// 予定
// ---------------------------------------------------------------------------

// Person は参加者などの表示。
type Person struct {
	ID           int64  `json:"id"`
	Name         string `json:"name"`
	Department   string `json:"department"`
	DepartmentID *int64 `json:"department_id,omitempty"`
	// LoginID はログイン ID（参加者に選べる人の一覧だけ。名前・部署・ログイン ID で探すため。アカウントが無ければ空）
	LoginID string `json:"login_id,omitempty"`
	// Inactive は、参加者に新しく加えられない人（退職・社員名簿から削除・ログインのアカウントが無効か削除）。
	// 前から入っている参加者は、無効になっても残す（画面で「無効」と出す）
	Inactive       bool   `json:"inactive"`
	InactiveReason string `json:"inactive_reason,omitempty"`
}

// personStateCols は、社員 e を参加者に新しく加えられるかを決める列（在籍の状態・削除・ログインのアカウント）。
const personStateCols = `e.status, CASE WHEN e.deleted_at IS NULL THEN 0 ELSE 1 END,
    EXISTS (SELECT 1 FROM app_user pu WHERE pu.employee_id = e.id),
    EXISTS (SELECT 1 FROM app_user pu WHERE pu.employee_id = e.id AND pu.deleted_at IS NULL AND pu.is_active = 1)`

// personState は、参加者に新しく加えられない人か（とその理由）を返す。
// 在籍中（退職でない・削除でない）で、ログインのアカウントがあるならそれが有効な人だけを加えられる。
func personState(status string, deleted, hasAccount, usable int) (bool, string) {
	switch {
	case deleted == 1:
		return true, "社員名簿から削除"
	case status == "retired":
		return true, "退職"
	case hasAccount == 1 && usable != 1:
		return true, "ログインが無効"
	}
	return false, ""
}

// Event は予定 1 件。くり返しの予定は、一覧では回ごとに 1 件ずつ返す（ID はくり返しの予定の番号のまま）。
type Event struct {
	ID              int64  `json:"id"`
	Title           string `json:"title"`
	StartAt         string `json:"start_at"`
	EndAt           string `json:"end_at"`
	StartDate       string `json:"start_date"`
	StartTime       string `json:"start_time"`
	EndDate         string `json:"end_date"`
	EndTime         string `json:"end_time"`
	TimeText        string `json:"time_text"`
	AllDay          bool   `json:"all_day"`
	Scope           string `json:"scope"`
	ScopeLabel      string `json:"scope_label"`
	OwnerEmployeeID *int64 `json:"owner_employee_id"`
	OwnerName       string `json:"owner_name"`
	DepartmentID    *int64 `json:"department_id"`
	DepartmentName  string `json:"department_name"`
	RoomID          *int64 `json:"room_id"`
	RoomName        string `json:"room_name"`
	VehicleID       *int64 `json:"vehicle_id"`
	VehicleName     string `json:"vehicle_name"`
	Location        string `json:"location"`
	Note            string `json:"note"`
	IsPrivate       bool   `json:"is_private"`
	// DeadlineEnabled は、この予定を期限通知にも載せているか
	DeadlineEnabled bool     `json:"deadline_enabled"`
	Masked          bool     `json:"masked"`
	Attendees       []Person `json:"attendees"`
	CreatedBy       string   `json:"created_by"`
	CreatedByID     int64    `json:"created_by_id"`
	// UpdatedBy・UpdatedByID は最後に変えた人（登録したままなら作った人）
	UpdatedBy   string `json:"updated_by"`
	UpdatedByID int64  `json:"updated_by_id"`
	// CreatedByProxy・UpdatedByProxy は、作った人・最後に変えた人が持ち主と違う（持ち主のほかの人が入れた・変えた。画面では「代理」）
	CreatedByProxy bool `json:"created_by_proxy"`
	UpdatedByProxy bool `json:"updated_by_proxy"`
	CanEdit        bool `json:"can_edit"`
	// CanDelete は取り消せるか（「作る・変える」で任された代理は、変えられても取り消せない）
	CanDelete bool `json:"can_delete"`
	// ViaDelegation は、見る人が持ち主から任されて（代理として）変えられる予定
	ViaDelegation bool `json:"via_delegation"`
	Version       int  `json:"version"`

	// Recurring は、くり返しの予定（その回・1 回分だけ変えた回を含む）のとき true。
	Recurring bool `json:"recurring"`
	// SeriesID はくり返しの予定の番号（くり返しでなければ null）。
	SeriesID *int64 `json:"series_id"`
	// OccurrenceDate はくり返しの何日の回か（日本時間の日付）。くり返しの予定そのものを返すときは空。
	OccurrenceDate string `json:"occurrence_date"`
	// OccurrenceNo は何回目か（1 から。取り消した回も数える）。分からなければ 0。
	OccurrenceNo int `json:"occurrence_no"`
	// Repeat はくり返しの決まり（くり返しでなければ null）。
	Repeat *Repeat `json:"repeat"`

	// くり返しの決まりの列（計算用）
	repeatFreq     string
	repeatInterval int
	repeatWeekdays int
	repeatUntil    string
	repeatCount    int
	// 作った人・最後に変えた人の社員 ID（代理の印を決める。社員とひも付いていなければ 0）
	createdByEmp, updatedByEmp int64
}

// EventInput は予定の入力。日付と時刻は日本時間。終日の予定は時刻を空にする。
type EventInput struct {
	ID              int64
	Title           string
	StartDate       string
	StartTime       string
	EndDate         string
	EndTime         string
	AllDay          bool
	Scope           string
	OwnerEmployeeID *int64
	DepartmentID    *int64
	RoomID          *int64
	VehicleID       *int64
	Location        string
	Note            string
	IsPrivate       bool
	// DeadlineEnabled は、この予定を期限通知にも載せるか（連携。使わない会社では常に false）
	DeadlineEnabled bool
	Attendees       []int64
	Version         int

	// Repeat はくり返しの決まり（くり返さないなら nil）。
	Repeat *Repeat
	// Apply はくり返しの予定を変えるときの範囲（this: この予定だけ／following: これ以降／all: くり返しのすべて）。
	Apply string
	// OccurrenceDate は、this・following のときの対象の回の日付（日本時間）。
	OccurrenceDate string
	// RequestKey は登録の送信の識別子（押し直しで二重に登録しない。biz.LookupRequestKey）。
	RequestKey string
}

// 変える・取り消す範囲。
const (
	ApplyThis      = "this"
	ApplyFollowing = "following"
	ApplyAll       = "all"
)

// Filter は予定の一覧の条件。From・To は日付（日本時間。To を含む）。
type Filter struct {
	From         string
	To           string
	EmployeeID   int64 // その人に関係する予定（持ち主・参加者・その人の部署・全社）
	DepartmentID int64 // その部署の人に関係する予定
	RoomID       int64 // その部屋の予約だけ
	RoomsOnly    bool  // 部屋の予約だけ
	VehicleID    int64 // その車の予約だけ
	VehiclesOnly bool  // 車の予約だけ
	// AlsoEmployees は、EmployeeID の人の予定に加えて出す人（代理を任せてくれた人。その人が持ち主か参加者の予定）
	AlsoEmployees []int64
}

const eventColumns = `e.id, e.title, e.start_at, e.end_at, e.all_day, e.scope, e.owner_employee_id,
    COALESCE(oe.last_name || ' ' || oe.first_name, ''), e.department_id, COALESCE(d.name, ''),
    e.room_id, COALESCE(r.name, ''), e.location, e.note, e.is_private, e.created_by, COALESCE(u.display_name, ''), e.version,
    e.vehicle_id, COALESCE(v.name, ''),
    COALESCE(e.repeat_freq, ''), e.repeat_interval, e.repeat_weekdays, COALESCE(e.repeat_until, ''), COALESCE(e.repeat_count, 0),
    e.series_id, COALESCE(e.occurrence_date, ''),
    COALESCE(e.updated_by, 0), COALESCE(u2.display_name, ''), COALESCE(u.employee_id, 0), COALESCE(u2.employee_id, 0),
    e.deadline_enabled`

const eventFrom = ` FROM schedule_event e
    LEFT JOIN employee oe ON oe.id = e.owner_employee_id
    LEFT JOIN department d ON d.id = e.department_id
    LEFT JOIN room r ON r.id = e.room_id
    LEFT JOIN vehicle v ON v.id = e.vehicle_id
    LEFT JOIN app_user u ON u.id = e.created_by
    LEFT JOIN app_user u2 ON u2.id = e.updated_by `

func dayStart(date string) (time.Time, bool) {
	t, err := time.ParseInLocation(timeutil.DateLayout, date, loc)
	return t, err == nil && len(date) == 10
}

func scanEvent(sc interface{ Scan(...any) error }) (Event, error) {
	var e Event
	var allDay, private, deadlineOn int
	var owner, dept, room, vehicle, series sql.NullInt64
	err := sc.Scan(&e.ID, &e.Title, &e.StartAt, &e.EndAt, &allDay, &e.Scope, &owner, &e.OwnerName,
		&dept, &e.DepartmentName, &room, &e.RoomName, &e.Location, &e.Note, &private, &e.CreatedByID, &e.CreatedBy, &e.Version,
		&vehicle, &e.VehicleName,
		&e.repeatFreq, &e.repeatInterval, &e.repeatWeekdays, &e.repeatUntil, &e.repeatCount, &series, &e.OccurrenceDate,
		&e.UpdatedByID, &e.UpdatedBy, &e.createdByEmp, &e.updatedByEmp, &deadlineOn)
	if err != nil {
		return e, err
	}
	e.AllDay, e.IsPrivate = allDay == 1, private == 1
	e.DeadlineEnabled = deadlineOn == 1
	e.OwnerEmployeeID = nullID(owner)
	if e.Scope == ScopePersonal && e.OwnerEmployeeID != nil {
		// 作った人・最後に変えた人が持ち主と違えば「代理」（持ち主のほかの人が、持ち主の予定を入れた・変えた）
		e.CreatedByProxy = e.createdByEmp != *e.OwnerEmployeeID
		e.UpdatedByProxy = e.UpdatedByID != 0 && e.updatedByEmp != *e.OwnerEmployeeID
	}
	e.DepartmentID = nullID(dept)
	e.RoomID = nullID(room)
	e.VehicleID = nullID(vehicle)
	e.ScopeLabel = scopeLabels[e.Scope]
	e.fillTimes()
	if r, ok := e.seriesRule(); ok {
		id := e.ID
		e.Recurring, e.SeriesID = true, &id
		e.Repeat = r.repeatView(e.firstDate())
	} else if series.Valid {
		// 1 回分だけ変えた予定（くり返しの決まりは decorate で入れる）
		e.Recurring, e.SeriesID = true, nullID(series)
	}
	return e, nil
}

func nullID(n sql.NullInt64) *int64 {
	if !n.Valid {
		return nil
	}
	v := n.Int64
	return &v
}

// fillTimes は start_at・end_at から、画面に出す日付・時刻・時間帯の説明を作る。
func (e *Event) fillTimes() {
	st, _ := timeutil.Parse(e.StartAt)
	en, _ := timeutil.Parse(e.EndAt)
	ls, le := st.In(loc), en.In(loc)
	e.StartDate, e.StartTime = ls.Format(timeutil.DateLayout), ls.Format("15:04")
	if e.AllDay {
		// 終日の予定は「終わりの日の翌日 0 時」で保存しているため、表示は前日にする
		e.EndDate, e.EndTime = le.AddDate(0, 0, -1).Format(timeutil.DateLayout), ""
		e.StartTime = ""
		e.TimeText = "終日"
		if e.EndDate != e.StartDate {
			e.TimeText = fmt.Sprintf("終日（%s まで）", jpDate(e.EndDate))
		}
	} else {
		e.EndDate, e.EndTime = le.Format(timeutil.DateLayout), le.Format("15:04")
		e.TimeText = e.StartTime + "〜" + e.EndTime
		if e.EndDate != e.StartDate {
			e.TimeText = fmt.Sprintf("%s〜%s %s", e.StartTime, jpDate(e.EndDate), e.EndTime)
		}
	}
}

// seriesRule は、くり返しの予定ならその決まりを返す。
func (e *Event) seriesRule() (rule, bool) {
	return ruleFromRow(e.repeatFreq, e.repeatInterval, e.repeatWeekdays, e.repeatUntil, e.repeatCount)
}

// firstDate は予定の始まりの日（日本時間の 0 時）。くり返しの予定では最初の回の日。
func (e *Event) firstDate() time.Time {
	st, _ := timeutil.Parse(e.StartAt)
	return dayOf(st)
}

// occurrence は、くり返しの予定の o の回を 1 件の予定として作る。
func (e Event) occurrence(o occ) Event {
	c := e
	start, end := spanOf(e.StartAt, e.EndAt, e.AllDay).at(o.date)
	c.StartAt, c.EndAt = timeutil.Format(start), timeutil.Format(end)
	c.fillTimes()
	c.OccurrenceDate = o.date.Format(timeutil.DateLayout)
	c.OccurrenceNo = o.no
	return c
}

var weekdayJP = []string{"日", "月", "火", "水", "木", "金", "土"}

func jpDate(date string) string {
	t, err := time.Parse(timeutil.DateLayout, date)
	if err != nil {
		return date
	}
	return t.Format("1/2") + "(" + weekdayJP[int(t.Weekday())] + ")"
}

// loadAttendees は予定ごとの参加者を読む（無効になった人には印を付ける）。
func loadAttendees(ctx context.Context, q store.Queryer, ids []int64) (map[int64][]Person, error) {
	out := map[int64][]Person{}
	if len(ids) == 0 {
		return out, nil
	}
	ph, args := inList(ids)
	rows, err := q.QueryContext(ctx, `
        SELECT a.event_id, e.id, e.last_name || ' ' || e.first_name, COALESCE(d.name, ''), `+personStateCols+`
        FROM schedule_attendee a
        JOIN employee e ON e.id = a.employee_id
        LEFT JOIN department d ON d.id = e.department_id
        WHERE a.event_id IN (`+ph+`)
        ORDER BY e.employee_no, e.id`, args...)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var ev int64
		var p Person
		var status string
		var deleted, hasAccount, usable int
		if err := rows.Scan(&ev, &p.ID, &p.Name, &p.Department, &status, &deleted, &hasAccount, &usable); err != nil {
			_ = rows.Close()
			return nil, err
		}
		p.Inactive, p.InactiveReason = personState(status, deleted, hasAccount, usable)
		out[ev] = append(out[ev], p)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, err
	}
	// 取引の中（書き込みの接続は 1 本）でも続けて書けるように、行を閉じてから返す
	return out, rows.Close()
}

// inList は IN 句のプレースホルダと引数を作る。
func inList(ids []int64) (string, []any) {
	ph := make([]string, len(ids))
	args := make([]any, len(ids))
	for i, id := range ids {
		ph[i], args[i] = "?", id
	}
	return strings.Join(ph, ","), args
}

// loadSkips は、くり返しの予定ごとの「表示しない日」（取り消した日・1 回分だけ変えた日）を読む。
func loadSkips(ctx context.Context, q store.Queryer, ids []int64) (map[int64]map[string]bool, error) {
	out := map[int64]map[string]bool{}
	if len(ids) == 0 {
		return out, nil
	}
	ph, args := inList(ids)
	rows, err := q.QueryContext(ctx, `SELECT event_id, occurrence_date FROM schedule_event_skip WHERE event_id IN (`+ph+`)`, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id int64
		var date string
		if err := rows.Scan(&id, &date); err != nil {
			return nil, err
		}
		if out[id] == nil {
			out[id] = map[string]bool{}
		}
		out[id][date] = true
	}
	return out, rows.Err()
}

// seriesHead は、1 回分だけ変えた予定のもとのくり返しの決まり。
type seriesHead struct {
	rule  rule
	first time.Time
}

// loadSeriesHeads は、くり返しの予定の決まりを番号ごとに読む（取り消し済みも含む）。
func loadSeriesHeads(ctx context.Context, q store.Queryer, ids []int64) (map[int64]seriesHead, error) {
	out := map[int64]seriesHead{}
	if len(ids) == 0 {
		return out, nil
	}
	ph, args := inList(ids)
	rows, err := q.QueryContext(ctx, `
        SELECT id, start_at, COALESCE(repeat_freq, ''), repeat_interval, repeat_weekdays, COALESCE(repeat_until, ''), COALESCE(repeat_count, 0)
        FROM schedule_event WHERE id IN (`+ph+`)`, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id int64
		var startAt, freq, until string
		var interval, weekdays, count int
		if err := rows.Scan(&id, &startAt, &freq, &interval, &weekdays, &until, &count); err != nil {
			return nil, err
		}
		if r, ok := ruleFromRow(freq, interval, weekdays, until, count); ok {
			st, _ := timeutil.Parse(startAt)
			out[id] = seriesHead{rule: r, first: dayOf(st)}
		}
	}
	return out, rows.Err()
}

// Events は条件に合う予定を返す（開始の早い順）。くり返しの予定は、期間にかかる回を 1 件ずつ返す。
func (s *Service) Events(ctx context.Context, v Viewer, f Filter) ([]Event, error) {
	from, ok1 := dayStart(f.From)
	to, ok2 := dayStart(f.To)
	if !ok1 || !ok2 || to.Before(from) {
		return nil, biz.InvalidField("from", "期間の指定が正しくありません。")
	}
	if to.Sub(from) > 62*24*time.Hour {
		return nil, biz.InvalidField("to", "一度に表示できるのは 2 か月までです。")
	}
	end := to.AddDate(0, 0, 1)
	where := []string{"e.deleted_at IS NULL", "e.start_at < ?", "COALESCE(e.repeat_end_at, e.end_at) > ?"}
	args := []any{timeutil.Format(end), timeutil.Format(from)}
	q := s.db.Read()
	switch {
	case f.RoomID > 0:
		where = append(where, "e.room_id = ?")
		args = append(args, f.RoomID)
	case f.RoomsOnly:
		where = append(where, "e.room_id IS NOT NULL")
	case f.VehicleID > 0:
		where = append(where, "e.vehicle_id = ?")
		args = append(args, f.VehicleID)
	case f.VehiclesOnly:
		where = append(where, "e.vehicle_id IS NOT NULL")
	case f.EmployeeID > 0:
		var dept sql.NullInt64
		_ = q.QueryRowContext(ctx, `SELECT department_id FROM employee WHERE id = ?`, f.EmployeeID).Scan(&dept)
		cond := `(e.scope = 'company' OR e.owner_employee_id = ?
                 OR EXISTS (SELECT 1 FROM schedule_attendee a WHERE a.event_id = e.id AND a.employee_id = ?)`
		args = append(args, f.EmployeeID, f.EmployeeID)
		if dept.Valid {
			cond += ` OR (e.scope = 'department' AND e.department_id = ?)`
			args = append(args, dept.Int64)
		}
		// 代理を任せてくれた人の予定（その人が持ち主か参加者の予定）も出す
		if len(f.AlsoEmployees) > 0 {
			ph, ids := inList(f.AlsoEmployees)
			cond += ` OR e.owner_employee_id IN (` + ph + `)
                 OR EXISTS (SELECT 1 FROM schedule_attendee a2 WHERE a2.event_id = e.id AND a2.employee_id IN (` + ph + `))`
			args = append(append(args, ids...), ids...)
		}
		where = append(where, cond+")")
	case f.DepartmentID > 0:
		where = append(where, `(e.scope = 'company' OR (e.scope = 'department' AND e.department_id = ?)
                 OR e.owner_employee_id IN (SELECT id FROM employee WHERE department_id = ? AND deleted_at IS NULL)
                 OR EXISTS (SELECT 1 FROM schedule_attendee a JOIN employee ae ON ae.id = a.employee_id
                            WHERE a.event_id = e.id AND ae.department_id = ?))`)
		args = append(args, f.DepartmentID, f.DepartmentID, f.DepartmentID)
	}
	rows, err := q.QueryContext(ctx, `SELECT `+eventColumns+eventFrom+` WHERE `+strings.Join(where, " AND ")+`
        ORDER BY e.start_at, e.end_at, e.id LIMIT 2000`, args...)
	if err != nil {
		return nil, err
	}
	var base []Event
	for rows.Next() {
		e, err := scanEvent(rows)
		if err != nil {
			_ = rows.Close()
			return nil, err
		}
		base = append(base, e)
	}
	_ = rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := decorate(ctx, q, base); err != nil {
		return nil, err
	}
	var skipIDs []int64
	for _, e := range base {
		if e.repeatFreq != "" {
			skipIDs = append(skipIDs, e.ID)
		}
	}
	skips, err := loadSkips(ctx, q, skipIDs)
	if err != nil {
		return nil, err
	}
	out := []Event{}
	for _, e := range base {
		r, ok := e.seriesRule()
		if !ok {
			v.finish(&e)
			out = append(out, e)
			continue
		}
		occs, _ := r.dates(e.firstDate(), to)
		for _, o := range occs {
			if skips[e.ID][o.date.Format(timeutil.DateLayout)] {
				continue
			}
			c := e.occurrence(o)
			if c.EndAt <= timeutil.Format(from) || c.StartAt >= timeutil.Format(end) {
				continue
			}
			v.finish(&c)
			out = append(out, c)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.StartAt != b.StartAt {
			return a.StartAt < b.StartAt
		}
		if a.EndAt != b.EndAt {
			return a.EndAt < b.EndAt
		}
		return a.ID < b.ID
	})
	return out, nil
}

// decorate は、予定に参加者と、1 回分だけ変えた予定のくり返しの決まり（何回目か）を入れる。
func decorate(ctx context.Context, q store.Queryer, list []Event) error {
	ids := make([]int64, 0, len(list))
	var heads []int64
	for _, e := range list {
		ids = append(ids, e.ID)
		if e.repeatFreq == "" && e.SeriesID != nil {
			heads = append(heads, *e.SeriesID)
		}
	}
	att, err := loadAttendees(ctx, q, ids)
	if err != nil {
		return err
	}
	hs, err := loadSeriesHeads(ctx, q, heads)
	if err != nil {
		return err
	}
	for i := range list {
		e := &list[i]
		e.Attendees = att[e.ID]
		if e.Attendees == nil {
			e.Attendees = []Person{}
		}
		if e.repeatFreq != "" || e.SeriesID == nil {
			continue
		}
		if h, ok := hs[*e.SeriesID]; ok {
			e.Repeat = h.rule.repeatView(h.first)
			if d, ok := dayStart(e.OccurrenceDate); ok {
				if occs, _ := h.rule.dates(h.first, d); len(occs) > 0 && occs[len(occs)-1].date.Equal(d) {
					e.OccurrenceNo = occs[len(occs)-1].no
				}
			}
		}
	}
	return nil
}

// Event は予定 1 件を返す。くり返しの予定は、最初の回の日時と決まりを返す。
func (s *Service) Event(ctx context.Context, v Viewer, id int64) (*Event, error) {
	e, err := loadEvent(ctx, s.db.Read(), id)
	if err != nil {
		return nil, err
	}
	v.finish(&e)
	return &e, nil
}

// loadEvent は予定 1 件を、参加者つきで読む（見る人に合わせる前のもの）。
func loadEvent(ctx context.Context, q store.Queryer, id int64) (Event, error) {
	e, err := scanEvent(q.QueryRowContext(ctx, `SELECT `+eventColumns+eventFrom+` WHERE e.id = ? AND e.deleted_at IS NULL`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return e, store.ErrNotFound
	}
	if err != nil {
		return e, err
	}
	list := []Event{e}
	if err := decorate(ctx, q, list); err != nil {
		return e, err
	}
	return list[0], nil
}

// Occurrence は、くり返しの予定の date の日の回を返す（取り消した日・1 回分だけ変えた日は見つからない）。
func (s *Service) Occurrence(ctx context.Context, v Viewer, id int64, date string) (*Event, error) {
	e, err := s.Event(ctx, v, id)
	if err != nil {
		return nil, err
	}
	o, err := findOccurrence(ctx, s.db.Read(), e, date, false)
	if err != nil {
		return nil, err
	}
	c := e.occurrence(o)
	return &c, nil
}

// findOccurrence は、くり返しの予定 e の date の日の回を探す。allowSkipped なら取り消した日も返す。
func findOccurrence(ctx context.Context, q store.Queryer, e *Event, date string, allowSkipped bool) (occ, error) {
	r, ok := e.seriesRule()
	d, okDate := dayStart(date)
	if !ok || !okDate {
		return occ{}, store.ErrNotFound
	}
	occs, _ := r.dates(e.firstDate(), d)
	if len(occs) == 0 || !occs[len(occs)-1].date.Equal(d) {
		return occ{}, store.ErrNotFound
	}
	if !allowSkipped {
		skips, err := loadSkips(ctx, q, []int64{e.ID})
		if err != nil {
			return occ{}, err
		}
		if skips[e.ID][date] {
			return occ{}, store.ErrNotFound
		}
	}
	return occs[len(occs)-1], nil
}

// People は参加者に選べる社員（在籍中）を、ログイン ID と、選べるか（Inactive）つきで返す。
// ログインのアカウントが無効か削除されている人は、選べない人として返す（画面で「無効」と出して選ばせない）。
func (s *Service) People(ctx context.Context) ([]Person, error) {
	rows, err := s.db.Read().QueryContext(ctx, `
        SELECT e.id, e.last_name || ' ' || e.first_name, COALESCE(d.name, ''), e.department_id,
               COALESCE((SELECT pu.login_id FROM app_user pu WHERE pu.employee_id = e.id AND pu.deleted_at IS NULL
                         ORDER BY pu.id DESC LIMIT 1), ''),
               `+personStateCols+`
        FROM employee e LEFT JOIN department d ON d.id = e.department_id
        WHERE e.deleted_at IS NULL AND e.status <> 'retired'
        ORDER BY COALESCE(d.sort_order, 999999), e.employee_no, e.id`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []Person{}
	for rows.Next() {
		var p Person
		var dept sql.NullInt64
		var status string
		var deleted, hasAccount, usable int
		if err := rows.Scan(&p.ID, &p.Name, &p.Department, &dept, &p.LoginID, &status, &deleted, &hasAccount, &usable); err != nil {
			return nil, err
		}
		p.DepartmentID = nullID(dept)
		p.Inactive, p.InactiveReason = personState(status, deleted, hasAccount, usable)
		out = append(out, p)
	}
	return out, rows.Err()
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func intOrNil(p *int64) any {
	if p == nil {
		return nil
	}
	return *p
}
