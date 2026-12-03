package schedule

// 予定の登録・変更・取消（くり返しの予定の「この予定だけ／これ以降／くり返しのすべて」を含む）と、
// 部屋・車の予約の重なりの確かめ・参加者の予定の重なりのお知らせ。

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

// SaveResult は保存の結果（参加者の予定の重なりのお知らせつき）。
type SaveResult struct {
	ID       int64    `json:"id"`
	Warnings []string `json:"warnings"`
	// Occurrences は、くり返しの予定で入った回数（くり返しでなければ 0）。
	Occurrences int `json:"occurrences"`
	// Message は結果の説明（画面にそのまま出す）。
	Message string `json:"message"`
}

// ConflictError は、くり返しの予定の部屋・車の予約が、ほかの予約と重なるときのエラー。重なる回を並べて返す。
// 種類（Code）は room_conflict・vehicle_conflict のまま（biz.IsCode で判定できる）。
type ConflictError struct {
	*biz.StateError
	// Details は重なる回の説明（最初の 5 回まで。例: 9/21(月) 10:00〜11:00 は『営業会議』の予約があります）。
	Details []string
}

// Unwrap は中の StateError を返す。
func (e *ConflictError) Unwrap() error { return e.StateError }

// maxConflictDetails は、重なる回を並べて見せる数。
const maxConflictDetails = 5

// times は入力の日付・時刻を、保存用の開始・終了（UTC）に直す。
func times(in EventInput) (string, string, error) {
	errs := map[string]string{}
	sd, ok := dayStart(in.StartDate)
	if !ok {
		errs["start_date"] = "日付を選んでください。"
	}
	endDate := in.EndDate
	if endDate == "" {
		endDate = in.StartDate
	}
	ed, ok2 := dayStart(endDate)
	if !ok2 {
		errs["end_date"] = "終わりの日付を選んでください。"
	}
	if len(errs) > 0 {
		return "", "", biz.Invalid(errs)
	}
	var start, end time.Time
	if in.AllDay {
		start, end = sd, ed.AddDate(0, 0, 1)
	} else {
		st, ok := parseClock(in.StartTime)
		et, ok2 := parseClock(in.EndTime)
		if !ok {
			errs["start_time"] = "始まりの時刻を選んでください。"
		}
		if !ok2 {
			errs["end_time"] = "終わりの時刻を選んでください。"
		}
		if len(errs) > 0 {
			return "", "", biz.Invalid(errs)
		}
		start, end = sd.Add(time.Duration(st)*time.Minute), ed.Add(time.Duration(et)*time.Minute)
	}
	switch {
	case !end.After(start):
		errs["end_time"] = "終わりは始まりより後にしてください。"
	case end.Sub(start) > 31*24*time.Hour:
		errs["end_date"] = "1 つの予定は 31 日までにしてください。"
	}
	if len(errs) > 0 {
		return "", "", biz.Invalid(errs)
	}
	return timeutil.Format(start), timeutil.Format(end), nil
}

func parseClock(s string) (int, bool) {
	parts := strings.Split(strings.TrimSpace(s), ":")
	if len(parts) != 2 || len(parts[1]) != 2 {
		return 0, false
	}
	var h, m int
	if _, err := fmt.Sscanf(parts[0]+" "+parts[1], "%d %d", &h, &m); err != nil || h < 0 || h > 23 || m < 0 || m > 59 {
		return 0, false
	}
	return h*60 + m, true
}

// uniqueIDs は、正の番号だけを、はじめに出た順で 1 回ずつ返す（参加者の同じ人は 1 回）。
func uniqueIDs(ids []int64) []int64 {
	seen := map[int64]bool{}
	out := []int64{}
	for _, id := range ids {
		if id > 0 && !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	return out
}

// checkAttendees は、新しく加える参加者を確かめる（在籍中〈退職でない・削除でない〉で、
// ログインのアカウントがあるならそれが有効な人だけ）。前から入っている参加者（existing）は、無効になっていても残せる。
func checkAttendees(ctx context.Context, q store.Queryer, ids []int64, existing map[int64]bool) error {
	var add []int64
	for _, id := range ids {
		if !existing[id] {
			add = append(add, id)
		}
	}
	if len(add) == 0 {
		return nil
	}
	ph, args := inList(add)
	rows, err := q.QueryContext(ctx, `SELECT e.id, e.last_name || ' ' || e.first_name, `+personStateCols+`
        FROM employee e WHERE e.id IN (`+ph+`) ORDER BY e.employee_no, e.id`, args...)
	if err != nil {
		return err
	}
	found := map[int64]bool{}
	var bad []string
	for rows.Next() {
		var id int64
		var name, status string
		var deleted, hasAccount, usable int
		if err := rows.Scan(&id, &name, &status, &deleted, &hasAccount, &usable); err != nil {
			_ = rows.Close()
			return err
		}
		found[id] = true
		if inactive, reason := personState(status, deleted, hasAccount, usable); inactive {
			bad = append(bad, fmt.Sprintf("%sさん（%s）", name, reason))
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, id := range add {
		if !found[id] {
			return biz.InvalidField("attendees", "選んだ参加者が社員名簿に見つかりません。画面を読み込み直して、選び直してください。")
		}
	}
	if len(bad) > 0 {
		return biz.InvalidField("attendees", "次の人は参加者に加えられません: "+strings.Join(bad, "、")+
			"。新しく加えられるのは、在籍中で、ログインのアカウントが有効な人だけです。")
	}
	return nil
}

// Save は予定を登録・変更する。部屋・車の予約が重なるときは拒否する（くり返しの予定はすべての回で確かめる）。
//
// くり返しの予定を変えるときは in.Apply で範囲を選ぶ。
//   - this: in.OccurrenceDate の回だけを変える（その日をくり返しから外し、別の予定として保存する）
//   - following: in.OccurrenceDate の回から後を変える（もとのくり返しは前日までにし、新しいくり返しを作る）
//   - all: くり返しのすべてを変える（1 回分だけ変えた日・取り消した日は、そのまま残す）
//
// ほかの人の個人の予定は、予定を管理する人か、「作る・変える」以上で任された代理だけが入れられる（access.go）。
// 参加者は同じ人を 1 回にし、新しく加える人は在籍中でログインのアカウントが有効な人だけにする（前から入っている人は残せる）。
// 保存したら、参加者（と、持ち主のほかの人が保存したときは持ち主）へお知らせを送る（notice.go）。
func (s *Service) Save(ctx context.Context, v Viewer, in EventInput, actor biz.Actor) (*SaveResult, error) {
	errs := map[string]string{}
	title := strings.TrimSpace(in.Title)
	if title == "" || len([]rune(title)) > 100 {
		errs["title"] = "件名を 100 文字以内で入力してください。"
	}
	switch in.Scope {
	case ScopePersonal, ScopeDepartment, ScopeCompany:
	case "":
		in.Scope = ScopePersonal
	default:
		errs["scope"] = "予定の区分を選んでください。"
	}
	if len([]rune(in.Location)) > 100 {
		errs["location"] = "場所は 100 文字以内にしてください。"
	}
	if len([]rune(in.Note)) > 2000 {
		errs["note"] = "メモは 2000 文字以内にしてください。"
	}
	in.Attendees = uniqueIDs(in.Attendees)
	if len(in.Attendees) > 100 {
		errs["attendees"] = "参加者は 100 人までにしてください。"
	}
	var r rule
	if in.Repeat != nil {
		var rerrs map[string]string
		r, rerrs = parseRepeat(*in.Repeat)
		for k, m := range rerrs {
			errs[k] = m
		}
	}
	switch in.Apply {
	case "", ApplyThis, ApplyFollowing, ApplyAll:
	default:
		errs["apply"] = "変える範囲の指定が正しくありません。"
	}
	if len(errs) > 0 {
		return nil, biz.Invalid(errs)
	}
	startAt, endAt, err := times(in)
	if err != nil {
		return nil, err
	}
	if in.Scope == ScopeDepartment && (in.DepartmentID == nil || *in.DepartmentID == 0) {
		return nil, biz.InvalidField("department_id", "部署の予定は、部署を選んでください。")
	}
	if in.Scope != ScopeDepartment {
		in.DepartmentID = nil
	}
	// 個人の予定の持ち主は、指定が無ければ、変えるときは今の持ち主のまま・入れるときは自分にする（取引の中で決める）
	if in.Scope != ScopePersonal || (in.OwnerEmployeeID != nil && *in.OwnerEmployeeID == 0) {
		in.OwnerEmployeeID = nil
	}
	if in.RoomID != nil && *in.RoomID == 0 {
		in.RoomID = nil
	}
	if in.VehicleID != nil && *in.VehicleID == 0 {
		in.VehicleID = nil
	}
	in.Title = title

	res := &SaveResult{Warnings: []string{}}
	err = s.db.Tx(ctx, func(tx *sql.Tx) error {
		var cur *Event
		existing := map[int64]bool{} // 前から入っている参加者（無効になっていても残せる）
		if in.ID != 0 {
			c, err := loadEvent(ctx, tx, in.ID)
			if err != nil {
				return err
			}
			for _, a := range c.Attendees {
				existing[a.ID] = true
			}
			v.finish(&c)
			if !c.CanEdit {
				return v.deniedEdit(&c)
			}
			cur = &c
		}
		if in.Scope == ScopePersonal && in.OwnerEmployeeID == nil {
			if cur != nil && cur.Scope == ScopePersonal {
				in.OwnerEmployeeID = cur.OwnerEmployeeID
			} else {
				in.OwnerEmployeeID = v.EmployeeID
			}
		}
		if err := v.checkOwner(cur, in); err != nil {
			return err
		}
		if err := checkAttendees(ctx, tx, in.Attendees, existing); err != nil {
			return err
		}
		resources, err := loadResources(ctx, tx, in)
		if err != nil {
			return err
		}
		w := &saver{ctx: ctx, tx: tx, v: v, actor: actor, in: in, startAt: startAt, endAt: endAt, rule: r, resources: resources, res: res,
			attendees: in.Attendees}
		if err := w.onBehalf(cur); err != nil {
			return err
		}
		if cur != nil {
			w.before = beforeSnap(ctx, tx, cur, in)
		}
		if err := w.apply(cur); err != nil {
			return err
		}
		if w.replayed {
			return nil // 押し直しでは、お知らせを送り直さない
		}
		action := noticeUpdate
		if cur == nil {
			action = noticeCreate
		}
		return sendEventNotices(ctx, tx, eventNotice{before: w.before, after: w.afterSnap(), action: action, actor: actor,
			actorEmployee: v.EmployeeID, viaDelegation: w.viaDelegation})
	})
	if err != nil {
		return nil, err
	}
	return res, nil
}

// saver は 1 回の保存の作業。
type saver struct {
	ctx            context.Context
	tx             *sql.Tx
	v              Viewer
	actor          biz.Actor
	in             EventInput
	startAt, endAt string
	rule           rule
	resources      []resource
	res            *SaveResult
	// attendees は参加者（同じ人は 1 回。確かめ済み）
	attendees []int64
	// before は変える前の中身（お知らせ用。登録のときは nil）
	before *eventSnap
	// replayed は、押し直し（同じ送信の識別子）で前の結果を返したとき true
	replayed bool
	// behalf は、持ち主のほかの人が持ち主の予定を保存するときの持ち主の名前（本人の予定なら空）。
	// viaDelegation は、代理として保存するとき true
	behalf        string
	viaDelegation bool
}

// apply は登録・変更の本体（くり返しの予定は、変える範囲ごと）。
func (w *saver) apply(cur *Event) error {
	in := w.in
	switch {
	case cur == nil:
		// 同じ送信の識別子で登録済みなら、前に作った予定を返す（押し直しで二重に登録しない）
		if rid, found, err := biz.LookupRequestKey(w.ctx, w.tx, in.RequestKey, "schedule_event", w.actor.UserID); err != nil || found {
			w.res.ID, w.res.Message, w.replayed = rid, "予定を登録しました。", found
			return err
		}
		create := w.createOne
		if in.Repeat != nil {
			create = w.createSeries
		}
		if err := create(); err != nil {
			return err
		}
		return biz.SaveRequestKey(w.ctx, w.tx, in.RequestKey, "schedule_event", w.res.ID, w.actor.UserID)
	case cur.repeatFreq != "":
		if (in.Apply == ApplyThis || in.Apply == ApplyFollowing) && in.OccurrenceDate == "" {
			return biz.InvalidField("occurrence_date", "変える回の日付を指定してください。")
		}
		switch in.Apply {
		case ApplyAll:
			return w.updateSeries(cur)
		case ApplyFollowing:
			return w.splitSeries(cur)
		case ApplyThis:
			return w.detachOccurrence(cur)
		}
		return biz.InvalidField("apply", "くり返しの予定です。「この予定だけ」「これ以降」「くり返しのすべて」から、変える範囲を選んでください。")
	case cur.SeriesID != nil:
		if in.Apply == ApplyAll || in.Apply == ApplyFollowing {
			return biz.InvalidField("apply", fmt.Sprintf("この予定は、くり返しのうち 1 回分だけ変えた予定です。くり返しの全体を変えるときは、くり返しの予定（番号 %d）に対して行ってください。", *cur.SeriesID))
		}
		if in.Repeat != nil {
			return biz.InvalidField("repeat", "1 回分だけ変えた予定は、くり返しにできません。")
		}
		return w.updateOne(cur)
	case in.Repeat != nil:
		return w.toSeries(cur)
	default:
		return w.updateOne(cur)
	}
}

// onBehalf は、持ち主のほかの人（代理・予定を管理する人）が持ち主の予定を保存するかを決める（操作履歴とお知らせに使う）。
func (w *saver) onBehalf(cur *Event) error {
	o := w.in.OwnerEmployeeID
	if w.in.Scope != ScopePersonal || o == nil || (w.v.EmployeeID != nil && *o == *w.v.EmployeeID) {
		return nil
	}
	if cur != nil {
		w.viaDelegation = cur.ViaDelegation
	} else if g, ok := w.v.Delegated[*o]; ok && g.Create {
		w.viaDelegation = true
	}
	err := w.tx.QueryRowContext(w.ctx, `SELECT last_name || ' ' || first_name FROM employee WHERE id = ?`, *o).Scan(&w.behalf)
	if errors.Is(err, sql.ErrNoRows) {
		return biz.InvalidField("owner_employee_id", "予定の持ち主が社員名簿に見つかりません。選び直してください。")
	}
	return err
}

// behalfSuffix は、操作履歴の要約に添える文（「（佐藤 花子さんの予定・代理）」。本人の予定なら空）。
func (w *saver) behalfSuffix() string {
	switch {
	case w.behalf == "":
		return ""
	case w.viaDelegation:
		return "（" + w.behalf + "さんの予定・代理）"
	}
	return "（" + w.behalf + "さんの予定）"
}

// name は、操作履歴に書く予定の呼び名（非公開の予定は件名を書かない）。
func (w *saver) name(kind string) string { return auditName(kind, w.in.Title, w.in.IsPrivate) }

// beforeSnap は、変える前の中身を写す（お知らせで、変わったことを見つけるのに使う）。
// くり返しの予定の「この予定だけ」「これ以降」は、その日の回の日時と比べる。
func beforeSnap(ctx context.Context, q store.Queryer, cur *Event, in EventInput) *eventSnap {
	r, series := cur.seriesRule()
	if series && (in.Apply == ApplyThis || in.Apply == ApplyFollowing) && in.OccurrenceDate != "" {
		if o, err := findOccurrence(ctx, q, cur, in.OccurrenceDate, true); err == nil {
			if in.Apply == ApplyThis {
				return snapOf(cur, &o, nil, false)
			}
			return snapOf(cur, &o, &r, false)
		}
	}
	if series {
		return snapOf(cur, nil, &r, true)
	}
	return snapOf(cur, nil, nil, false)
}

// afterSnap は、保存した後の中身を写す（お知らせ用）。
func (w *saver) afterSnap() *eventSnap {
	room, vehicle := "", ""
	for _, rs := range w.resources {
		if rs.column == "room_id" {
			room = rs.name
		} else {
			vehicle = rs.name
		}
	}
	s := &eventSnap{title: w.in.Title, private: w.in.IsPrivate, startAt: w.startAt, endAt: w.endAt, allDay: w.in.AllDay,
		location: placeText(w.in.Location, room, vehicle), owner: w.in.OwnerEmployeeID, attendees: w.attendees}
	var r *rule
	if w.in.Repeat != nil && w.in.Apply != ApplyThis {
		rr := w.rule
		r, s.recurring = &rr, true
	}
	s.timeKey = timeKeyOf(s.startAt, s.endAt, s.allDay, r, w.in.Apply != ApplyFollowing)
	return s
}

func single(startAt, endAt string) []interval {
	st, _ := timeutil.Parse(startAt)
	en, _ := timeutil.Parse(endAt)
	return []interval{{start: st, end: en}}
}

// intervals は、くり返しの回のうち skip の日を除いた時間帯（始まりの順）。
func (p *seriesPlan) intervals(skip map[string]bool) []interval {
	out := []interval{}
	for i, o := range p.occs {
		if skip[o.date.Format(timeutil.DateLayout)] {
			continue
		}
		out = append(out, interval{start: p.starts[i], end: p.ends[i]})
	}
	return out
}

func (w *saver) plan() (*seriesPlan, error) {
	p, errs := planSeries(w.rule, w.startAt, w.endAt, w.in.AllDay)
	if len(errs) > 0 {
		return nil, biz.Invalid(errs)
	}
	return p, nil
}

// check は、部屋・車のほかの予約と重ならないかを確かめる。
func (w *saver) check(cands []interval, exclude int64) error {
	for _, rs := range w.resources {
		if err := checkResource(w.ctx, w.tx, w.v, rs, cands, exclude); err != nil {
			return err
		}
	}
	return nil
}

type repeatValues struct {
	freq, until, count, endAt any
	interval, weekdays        int
}

func repeatCols(p *seriesPlan) repeatValues {
	if p == nil {
		return repeatValues{interval: 1}
	}
	out := repeatValues{freq: p.rule.freq, interval: p.rule.interval, weekdays: int(p.rule.weekdays), endAt: p.endAt}
	if !p.rule.until.IsZero() {
		out.until = p.rule.until.Format(timeutil.DateLayout)
	}
	if p.rule.count > 0 {
		out.count = p.rule.count
	}
	return out
}

func nilIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// insertRow は予定の行を作る（くり返しの予定は plan、1 回分だけ変えた予定は seriesID と occDate つき）。
func (w *saver) insertRow(startAt, endAt string, p *seriesPlan, seriesID *int64, occDate string) (int64, error) {
	in := w.in
	now := timeutil.NowString()
	rv := repeatCols(p)
	r, err := w.tx.ExecContext(w.ctx, `
        INSERT INTO schedule_event
            (title, start_at, end_at, all_day, scope, owner_employee_id, department_id, room_id, vehicle_id, location, note,
             is_private, deadline_enabled, created_by, created_at, updated_at, updated_by,
             repeat_freq, repeat_interval, repeat_weekdays, repeat_until, repeat_count, repeat_end_at, series_id, occurrence_date)
        VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		in.Title, startAt, endAt, boolInt(in.AllDay), in.Scope, intOrNil(in.OwnerEmployeeID), intOrNil(in.DepartmentID),
		intOrNil(in.RoomID), intOrNil(in.VehicleID), strings.TrimSpace(in.Location), strings.TrimSpace(in.Note), boolInt(in.IsPrivate),
		boolInt(in.DeadlineEnabled), w.actor.UserID, now, now, w.actor.UserID,
		rv.freq, rv.interval, rv.weekdays, rv.until, rv.count, rv.endAt, intOrNil(seriesID), nilIfEmpty(occDate))
	if err != nil {
		return 0, translateDBError(err)
	}
	return r.LastInsertId()
}

// updateRow は予定の行を変える（版が合わなければ競合）。くり返しの決まりは plan で置き換える。
func (w *saver) updateRow(id int64, startAt, endAt string, p *seriesPlan) error {
	in := w.in
	rv := repeatCols(p)
	r, err := w.tx.ExecContext(w.ctx, `
        UPDATE schedule_event SET title = ?, start_at = ?, end_at = ?, all_day = ?, scope = ?, owner_employee_id = ?,
            department_id = ?, room_id = ?, vehicle_id = ?, location = ?, note = ?, is_private = ?, deadline_enabled = ?, updated_at = ?, updated_by = ?,
            repeat_freq = ?, repeat_interval = ?, repeat_weekdays = ?, repeat_until = ?, repeat_count = ?, repeat_end_at = ?,
            version = version + 1
        WHERE id = ? AND deleted_at IS NULL AND version = ?`,
		in.Title, startAt, endAt, boolInt(in.AllDay), in.Scope, intOrNil(in.OwnerEmployeeID), intOrNil(in.DepartmentID),
		intOrNil(in.RoomID), intOrNil(in.VehicleID), strings.TrimSpace(in.Location), strings.TrimSpace(in.Note), boolInt(in.IsPrivate),
		boolInt(in.DeadlineEnabled), timeutil.NowString(), w.actor.UserID,
		rv.freq, rv.interval, rv.weekdays, rv.until, rv.count, rv.endAt,
		id, in.Version)
	if err != nil {
		return translateDBError(err)
	}
	if n, _ := r.RowsAffected(); n == 0 {
		return store.ErrConflict
	}
	return nil
}

// bumpVersion は、くり返しの予定の版を上げる（1 回分を変えた・取り消したとき）。version が 0 未満なら版を確かめない。
func bumpVersion(ctx context.Context, tx *sql.Tx, id int64, version int, actor biz.Actor) error {
	q := `UPDATE schedule_event SET version = version + 1, updated_at = ?, updated_by = ? WHERE id = ? AND deleted_at IS NULL`
	args := []any{timeutil.NowString(), actor.UserID, id}
	if version >= 0 {
		q += ` AND version = ?`
		args = append(args, version)
	}
	r, err := tx.ExecContext(ctx, q, args...)
	if err != nil {
		return err
	}
	if n, _ := r.RowsAffected(); n == 0 {
		return store.ErrConflict
	}
	return nil
}

// setAttendees は参加者を入れ直す（確かめ済みの w.attendees。前から入っている、無効になった人も残す）。
func (w *saver) setAttendees(id int64, replace bool) error {
	if replace {
		if _, err := w.tx.ExecContext(w.ctx, `DELETE FROM schedule_attendee WHERE event_id = ?`, id); err != nil {
			return err
		}
	}
	for _, a := range w.attendees {
		if _, err := w.tx.ExecContext(w.ctx, `INSERT OR IGNORE INTO schedule_attendee (event_id, employee_id) VALUES (?, ?)`, id, a); err != nil {
			return err
		}
	}
	return nil
}

// done は参加者の予定の重なりを調べ、操作の記録を書き、結果を入れる。
// 操作履歴には、持ち主と実際に操作した人（持ち主のほかの人が操作したときは「○○さんの予定・代理」）を残す。非公開の予定の件名は書かない。
func (w *saver) done(id int64, cands []interval, action, summary string, extra map[string]any) error {
	warn, err := overlapWarnings(w.ctx, w.tx, id, cands)
	if err != nil {
		return err
	}
	w.res.ID, w.res.Warnings = id, warn
	detail := map[string]any{"start_at": w.startAt, "end_at": w.endAt, "room_id": w.in.RoomID, "vehicle_id": w.in.VehicleID, "scope": w.in.Scope,
		"owner_employee_id": w.in.OwnerEmployeeID, "attendees": len(w.attendees), "private": w.in.IsPrivate}
	if w.behalf != "" {
		detail["owner_name"], detail["via_delegation"] = w.behalf, w.viaDelegation
	}
	for k, v := range extra {
		detail[k] = v
	}
	return audit.Write(w.ctx, w.tx, w.actor.Entry(action, "schedule_event", id, summary+w.behalfSuffix(), detail))
}

func (w *saver) createOne() error {
	cands := single(w.startAt, w.endAt)
	if err := w.check(cands, 0); err != nil {
		return err
	}
	id, err := w.insertRow(w.startAt, w.endAt, nil, nil, "")
	if err != nil {
		return err
	}
	if err := w.setAttendees(id, false); err != nil {
		return err
	}
	w.res.Message = "予定を登録しました。"
	return w.done(id, cands, audit.ActionCreate, w.name("予定")+"を登録しました", nil)
}

func (w *saver) createSeries() error {
	p, err := w.plan()
	if err != nil {
		return err
	}
	cands := p.intervals(nil)
	if err := w.check(cands, 0); err != nil {
		return err
	}
	id, err := w.insertRow(timeutil.Format(p.starts[0]), timeutil.Format(p.ends[0]), p, nil, "")
	if err != nil {
		return err
	}
	if err := w.setAttendees(id, false); err != nil {
		return err
	}
	text := p.rule.text(p.first)
	w.res.Occurrences = len(p.occs)
	w.res.Message = fmt.Sprintf("くり返しの予定を登録しました（%d 回）。", len(p.occs))
	return w.done(id, cands, audit.ActionCreate, w.name("くり返しの予定")+"を登録しました（"+text+"）",
		map[string]any{"repeat": text, "occurrences": len(p.occs)})
}

func (w *saver) updateOne(cur *Event) error {
	cands := single(w.startAt, w.endAt)
	if err := w.check(cands, cur.ID); err != nil {
		return err
	}
	if err := w.updateRow(cur.ID, w.startAt, w.endAt, nil); err != nil {
		return err
	}
	if err := w.setAttendees(cur.ID, true); err != nil {
		return err
	}
	w.res.Message = "予定を変更しました。"
	return w.done(cur.ID, cands, audit.ActionUpdate, w.name("予定")+"を変更しました", nil)
}

// toSeries は、くり返しでない予定をくり返しの予定にする。
func (w *saver) toSeries(cur *Event) error {
	p, err := w.plan()
	if err != nil {
		return err
	}
	cands := p.intervals(nil)
	if err := w.check(cands, cur.ID); err != nil {
		return err
	}
	if err := w.updateRow(cur.ID, timeutil.Format(p.starts[0]), timeutil.Format(p.ends[0]), p); err != nil {
		return err
	}
	if err := w.setAttendees(cur.ID, true); err != nil {
		return err
	}
	text := p.rule.text(p.first)
	w.res.Occurrences = len(p.occs)
	w.res.Message = fmt.Sprintf("くり返しの予定にしました（%d 回）。", len(p.occs))
	return w.done(cur.ID, cands, audit.ActionUpdate, w.name("予定")+"をくり返しの予定にしました（"+text+"）",
		map[string]any{"repeat": text, "occurrences": len(p.occs)})
}

var errStopRepeat = "くり返しをやめるときは、やめたい日の予定を開いて「これ以降」を取り消してください。"

// updateSeries は、くり返しのすべてを変える。
func (w *saver) updateSeries(cur *Event) error {
	if w.in.Repeat == nil {
		return biz.InvalidField("repeat", errStopRepeat)
	}
	p, err := w.plan()
	if err != nil {
		return err
	}
	skips, err := loadSkips(w.ctx, w.tx, []int64{cur.ID})
	if err != nil {
		return err
	}
	cands := p.intervals(skips[cur.ID])
	if err := w.check(cands, cur.ID); err != nil {
		return err
	}
	if err := w.updateRow(cur.ID, timeutil.Format(p.starts[0]), timeutil.Format(p.ends[0]), p); err != nil {
		return err
	}
	if err := w.setAttendees(cur.ID, true); err != nil {
		return err
	}
	text := p.rule.text(p.first)
	w.res.Occurrences = len(p.occs)
	w.res.Message = fmt.Sprintf("くり返しの予定をすべて変更しました（%d 回）。", len(p.occs))
	return w.done(cur.ID, cands, audit.ActionUpdate, w.name("くり返しの予定")+"のすべてを変更しました（"+text+"）",
		map[string]any{"repeat": text, "apply": ApplyAll})
}

// truncate は、くり返しの予定を d の前の回で終わりにする（d より前の回が 1 つ以上あること）。version が 0 未満なら版を確かめない。
func truncate(ctx context.Context, tx *sql.Tx, cur *Event, d time.Time, version int, actor biz.Actor) error {
	r, _ := cur.seriesRule()
	prev, _ := r.dates(cur.firstDate(), d.AddDate(0, 0, -1))
	if len(prev) == 0 {
		return errors.New("schedule: 前の回が無いくり返しは分けられません")
	}
	_, lastEnd := spanOf(cur.StartAt, cur.EndAt, cur.AllDay).at(prev[len(prev)-1].date)
	q := `UPDATE schedule_event SET repeat_until = ?, repeat_count = NULL, repeat_end_at = ?, updated_at = ?, updated_by = ?,
            version = version + 1 WHERE id = ? AND deleted_at IS NULL`
	args := []any{d.AddDate(0, 0, -1).Format(timeutil.DateLayout), timeutil.Format(lastEnd), timeutil.NowString(), actor.UserID, cur.ID}
	if version >= 0 {
		q += ` AND version = ?`
		args = append(args, version)
	}
	res, err := tx.ExecContext(ctx, q, args...)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return store.ErrConflict
	}
	return nil
}

// splitSeries は、くり返しの予定の in.OccurrenceDate の回から後を変える。
// もとのくり返しは前日までにし、その日からの新しいくり返しを作る。その日から後の「取り消した日」「1 回分だけ変えた日」は新しいくり返しへ移す。
func (w *saver) splitSeries(cur *Event) error {
	if w.in.Repeat == nil {
		return biz.InvalidField("repeat", errStopRepeat)
	}
	o, err := findOccurrence(w.ctx, w.tx, cur, w.in.OccurrenceDate, true)
	if errors.Is(err, store.ErrNotFound) {
		return biz.InvalidField("occurrence_date", "くり返しの予定に、この日の回はありません。画面を読み込み直してください。")
	}
	if err != nil {
		return err
	}
	if o.no == 1 {
		return w.updateSeries(cur) // 最初の回からなら、すべてを変えるのと同じ
	}
	if sd, _ := dayStart(w.in.StartDate); sd.Before(o.date) {
		return biz.InvalidField("start_date", fmt.Sprintf("「これ以降」を変えるときは、%s より前の日にはできません。", jpDate(w.in.OccurrenceDate)))
	}
	p, err := w.plan()
	if err != nil {
		return err
	}
	if err := truncate(w.ctx, w.tx, cur, o.date, w.in.Version, w.actor); err != nil {
		return err
	}
	date := o.date.Format(timeutil.DateLayout)
	skips, err := loadSkips(w.ctx, w.tx, []int64{cur.ID})
	if err != nil {
		return err
	}
	carried := map[string]bool{}
	for d := range skips[cur.ID] {
		if d >= date {
			carried[d] = true
		}
	}
	cands := p.intervals(carried)
	if err := w.check(cands, 0); err != nil {
		return err
	}
	id, err := w.insertRow(timeutil.Format(p.starts[0]), timeutil.Format(p.ends[0]), p, nil, "")
	if err != nil {
		return err
	}
	if _, err := w.tx.ExecContext(w.ctx, `UPDATE schedule_event_skip SET event_id = ? WHERE event_id = ? AND occurrence_date >= ?`, id, cur.ID, date); err != nil {
		return err
	}
	if _, err := w.tx.ExecContext(w.ctx, `UPDATE schedule_event SET series_id = ? WHERE series_id = ? AND occurrence_date >= ?`, id, cur.ID, date); err != nil {
		return err
	}
	if err := w.setAttendees(id, false); err != nil {
		return err
	}
	if err := audit.Write(w.ctx, w.tx, w.actor.Entry(audit.ActionUpdate, "schedule_event", cur.ID,
		fmt.Sprintf("%sを %s の前の回で終わりにしました（%s からは新しいくり返し）%s",
			auditName("くり返しの予定", cur.Title, cur.IsPrivate || w.in.IsPrivate), jpDate(date), jpDate(date), w.behalfSuffix()),
		map[string]any{"apply": ApplyFollowing, "occurrence_date": date, "new_event_id": id, "owner_employee_id": cur.OwnerEmployeeID})); err != nil {
		return err
	}
	text := p.rule.text(p.first)
	w.res.Occurrences = len(p.occs)
	w.res.Message = fmt.Sprintf("%s 以降の予定を変更しました（%d 回）。", jpDate(date), len(p.occs))
	return w.done(id, cands, audit.ActionCreate, fmt.Sprintf("%sの %s 以降を変更しました（%s）", w.name("くり返しの予定"), jpDate(date), text),
		map[string]any{"repeat": text, "apply": ApplyFollowing, "series_from": cur.ID})
}

// detachOccurrence は、くり返しの予定の in.OccurrenceDate の回だけを変える。
// その日をくり返しから外し、変えた内容を別の予定（series_id・occurrence_date つき）として保存する。
func (w *saver) detachOccurrence(cur *Event) error {
	if w.in.Repeat != nil {
		return biz.InvalidField("repeat", "「この予定だけ」を変えるときは、くり返しの決まりは変えられません。「これ以降」か「くり返しのすべて」を選んでください。")
	}
	o, err := findOccurrence(w.ctx, w.tx, cur, w.in.OccurrenceDate, false)
	if err != nil {
		return err
	}
	date := o.date.Format(timeutil.DateLayout)
	if err := bumpVersion(w.ctx, w.tx, cur.ID, w.in.Version, w.actor); err != nil {
		return err
	}
	if _, err := w.tx.ExecContext(w.ctx, `INSERT INTO schedule_event_skip (event_id, occurrence_date, created_at, created_by) VALUES (?, ?, ?, ?)`,
		cur.ID, date, timeutil.NowString(), w.actor.UserID); err != nil {
		return err
	}
	cands := single(w.startAt, w.endAt)
	if err := w.check(cands, 0); err != nil {
		return err
	}
	seriesID := cur.ID
	id, err := w.insertRow(w.startAt, w.endAt, nil, &seriesID, date)
	if err != nil {
		return err
	}
	if err := w.setAttendees(id, false); err != nil {
		return err
	}
	if err := audit.Write(w.ctx, w.tx, w.actor.Entry(audit.ActionUpdate, "schedule_event", cur.ID,
		fmt.Sprintf("%sの %s の回を、くり返しから外しました（1 回分だけ変更）%s",
			auditName("くり返しの予定", cur.Title, cur.IsPrivate || w.in.IsPrivate), jpDate(date), w.behalfSuffix()),
		map[string]any{"apply": ApplyThis, "occurrence_date": date, "new_event_id": id, "owner_employee_id": cur.OwnerEmployeeID})); err != nil {
		return err
	}
	w.res.Message = fmt.Sprintf("%s の予定だけを変更しました。", jpDate(date))
	return w.done(id, cands, audit.ActionCreate, fmt.Sprintf("%sの %s の分だけを変更しました", w.name("くり返しの予定"), jpDate(date)),
		map[string]any{"apply": ApplyThis, "series_id": cur.ID, "occurrence_date": date})
}

// Delete は予定を取り消す（記録は残す）。くり返しの予定は DeleteScoped で範囲を選ぶ。
func (s *Service) Delete(ctx context.Context, v Viewer, id int64, actor biz.Actor) error {
	_, err := s.DeleteScoped(ctx, v, id, "", "", actor)
	return err
}

// DeleteScoped は予定を取り消す（記録は残す）。戻り値は画面に出す結果の説明。
// 取り消したら、参加者（と、持ち主のほかの人が取り消したときは持ち主）へお知らせを送る。
//
// くり返しの予定は apply で範囲を選ぶ。
//   - this: date の回だけを取り消す
//   - following: date の回から後を取り消す（1 回分だけ変えた予定も、その日から後は取り消す）
//   - all: くり返しのすべて（過去の回と、1 回分だけ変えた予定を含む）を取り消す
func (s *Service) DeleteScoped(ctx context.Context, v Viewer, id int64, apply, date string, actor biz.Actor) (string, error) {
	msg := "予定を取り消しました。"
	err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		cur, err := loadEvent(ctx, tx, id)
		if err != nil {
			return err
		}
		raw := cur // 見る人に合わせる前の中身（お知らせに使う）
		v.finish(&cur)
		if !cur.CanDelete {
			return v.deniedDelete(&cur)
		}
		behalf := behalfText(v, &cur)
		name := auditName("予定", raw.Title, raw.IsPrivate)
		seriesName := auditName("くり返しの予定", raw.Title, raw.IsPrivate)
		detail := func(extra map[string]any) map[string]any {
			d := map[string]any{"owner_employee_id": raw.OwnerEmployeeID, "via_delegation": cur.ViaDelegation}
			for k, x := range extra {
				d[k] = x
			}
			return d
		}
		notice := eventNotice{action: noticeDelete, actor: actor, actorEmployee: v.EmployeeID, viaDelegation: cur.ViaDelegation}
		now := timeutil.NowString()
		if raw.repeatFreq == "" {
			if raw.SeriesID != nil && (apply == ApplyAll || apply == ApplyFollowing) {
				return biz.InvalidField("apply", fmt.Sprintf("この予定は、くり返しのうち 1 回分だけ変えた予定です。くり返しの全体を取り消すときは、くり返しの予定（番号 %d）に対して行ってください。", *raw.SeriesID))
			}
			if _, err := tx.ExecContext(ctx, `UPDATE schedule_event SET deleted_at = ?, updated_by = ? WHERE id = ?`, now, actor.UserID, id); err != nil {
				return err
			}
			// ごみ箱に入れる（戻すときは、部屋・車の予約の重なりを確かめる）。
			// 非公開の予定の件名は、ごみ箱の一覧（管理者が見る）にも出さない
			label := raw.Title
			if raw.IsPrivate {
				label = "非公開の予定"
			}
			if err := trash.Record(ctx, tx, trash.Entry{Kind: trash.KindScheduleEvent, RecordID: id, Label: trashLabel(label, &raw), Actor: actor}); err != nil {
				return err
			}
			if err := audit.Write(ctx, tx, actor.Entry(audit.ActionDelete, "schedule_event", id, name+"を取り消しました（ごみ箱へ）"+behalf, detail(nil))); err != nil {
				return err
			}
			notice.before = snapOf(&raw, nil, nil, false)
			return sendEventNotices(ctx, tx, notice)
		}
		if (apply == ApplyThis || apply == ApplyFollowing) && date == "" {
			return biz.InvalidField("date", "取り消す回の日付を指定してください。")
		}
		r, _ := raw.seriesRule()
		deleteAll := func() error {
			// 一緒に取り消す「1 回分だけ変えた予定」（戻すと一緒に戻る）
			children, err := trash.IDs(ctx, tx, `SELECT id FROM schedule_event WHERE series_id = ? AND deleted_at IS NULL`, id)
			if err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE schedule_event SET deleted_at = ?, updated_by = ?
                WHERE deleted_at IS NULL AND (id = ? OR series_id = ?)`, now, actor.UserID, id, id); err != nil {
				return err
			}
			// 非公開の予定は、ごみ箱の一覧でも件名を出さない（trashLabel が伏せる）
			if err := trash.Record(ctx, tx, trash.Entry{Kind: trash.KindScheduleEvent, RecordID: id, Label: trashLabel(raw.Title, &raw),
				Origin: "予定（くり返しのすべて）", Prior: map[string]any{"series_children": children}, Actor: actor}); err != nil {
				return err
			}
			msg = "くり返しの予定をすべて取り消しました。"
			if err := audit.Write(ctx, tx, actor.Entry(audit.ActionDelete, "schedule_event", id, seriesName+"をすべて取り消しました"+behalf,
				detail(map[string]any{"apply": ApplyAll}))); err != nil {
				return err
			}
			notice.before, notice.scope = snapOf(&raw, nil, &r, true), "くり返しのすべて"
			return sendEventNotices(ctx, tx, notice)
		}
		switch apply {
		case ApplyAll:
			return deleteAll()
		case ApplyFollowing:
			o, err := findOccurrence(ctx, tx, &raw, date, true)
			if errors.Is(err, store.ErrNotFound) {
				return biz.InvalidField("date", "くり返しの予定に、この日の回はありません。画面を読み込み直してください。")
			}
			if err != nil {
				return err
			}
			if o.no == 1 {
				return deleteAll()
			}
			if err := truncate(ctx, tx, &raw, o.date, -1, actor); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE schedule_event SET deleted_at = ?, updated_by = ?
                WHERE series_id = ? AND occurrence_date >= ? AND deleted_at IS NULL`, now, actor.UserID, id, date); err != nil {
				return err
			}
			msg = fmt.Sprintf("%s 以降の予定を取り消しました。", jpDate(date))
			if err := audit.Write(ctx, tx, actor.Entry(audit.ActionUpdate, "schedule_event", id,
				fmt.Sprintf("%sの %s 以降を取り消しました%s", seriesName, jpDate(date), behalf),
				detail(map[string]any{"apply": ApplyFollowing, "occurrence_date": date}))); err != nil {
				return err
			}
			notice.before, notice.scope = snapOf(&raw, &o, &r, false), jpDate(date)+" から後"
			return sendEventNotices(ctx, tx, notice)
		case ApplyThis:
			o, err := findOccurrence(ctx, tx, &raw, date, false)
			if err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO schedule_event_skip (event_id, occurrence_date, created_at, created_by) VALUES (?, ?, ?, ?)`,
				id, date, now, actor.UserID); err != nil {
				return err
			}
			if err := bumpVersion(ctx, tx, id, -1, actor); err != nil {
				return err
			}
			msg = fmt.Sprintf("%s の予定だけを取り消しました。", jpDate(date))
			if err := audit.Write(ctx, tx, actor.Entry(audit.ActionUpdate, "schedule_event", id,
				fmt.Sprintf("%sの %s の分を取り消しました%s", seriesName, jpDate(date), behalf),
				detail(map[string]any{"apply": ApplyThis, "occurrence_date": date}))); err != nil {
				return err
			}
			notice.before, notice.scope = snapOf(&raw, &o, nil, false), "この回だけ"
			return sendEventNotices(ctx, tx, notice)
		}
		return biz.InvalidField("apply", "くり返しの予定です。「この予定だけ」「これ以降」「くり返しのすべて」から、取り消す範囲を選んでください。")
	})
	return msg, err
}

// ---------------------------------------------------------------------------
// 部屋・車の予約の重なり
// ---------------------------------------------------------------------------

// resource は重なりを確かめる部屋・車。
type resource struct {
	column string // room_id / vehicle_id（利用者の入力は入れない）
	id     int64
	name   string
	code   string
	remedy string
	thing  string // 部屋 / 車
}

// loadResources は、予定で使う部屋・車があるか・使える設定かを確かめる。
func loadResources(ctx context.Context, tx *sql.Tx, in EventInput) ([]resource, error) {
	out := []resource{}
	if in.RoomID != nil {
		var name string
		var active int
		err := tx.QueryRowContext(ctx, `SELECT name, is_active FROM room WHERE id = ? AND deleted_at IS NULL`, *in.RoomID).Scan(&name, &active)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, biz.InvalidField("room_id", "部屋が見つかりません。選び直してください。")
		}
		if err != nil {
			return nil, err
		}
		if active != 1 {
			return nil, biz.State(CodeRoomInactive, "「"+name+"」は使わない設定になっています。", "ほかの部屋を選んでください。")
		}
		out = append(out, resource{column: "room_id", id: *in.RoomID, name: name, code: CodeRoomConflict, remedy: "時間か部屋を変えてください。", thing: "部屋"})
	}
	if in.VehicleID != nil {
		var name string
		var active int
		err := tx.QueryRowContext(ctx, `SELECT name, is_active FROM vehicle WHERE id = ? AND deleted_at IS NULL`, *in.VehicleID).Scan(&name, &active)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, biz.InvalidField("vehicle_id", "車が見つかりません。選び直してください。")
		}
		if err != nil {
			return nil, err
		}
		if active != 1 {
			return nil, biz.State(CodeVehicleInactive, "「"+name+"」は使わない設定になっています。", "ほかの車を選んでください。")
		}
		out = append(out, resource{column: "vehicle_id", id: *in.VehicleID, name: name, code: CodeVehicleConflict, remedy: "時間か車を変えてください。", thing: "車"})
	}
	return out, nil
}

// busyItem はほかの予定の 1 回分。
type busyItem struct {
	interval
	ev  *Event
	occ *occ // くり返しの回（くり返しでなければ nil）
}

// event は、その回を 1 件の予定にしたもの。
func (b busyItem) event() Event {
	if b.occ != nil {
		return b.ev.occurrence(*b.occ)
	}
	return *b.ev
}

func maxEnd(list []interval) time.Time {
	var m time.Time
	for _, x := range list {
		if x.end.After(m) {
			m = x.end
		}
	}
	return m
}

// expandBusy は予定の一覧を、from〜to にかかる回ごとの時間帯にする（くり返しの予定は取り消した日を除いて展開する）。
func expandBusy(ctx context.Context, q store.Queryer, list []*Event, from, to time.Time) ([]busyItem, error) {
	var series []int64
	for _, e := range list {
		if e.repeatFreq != "" {
			series = append(series, e.ID)
		}
	}
	skips, err := loadSkips(ctx, q, series)
	if err != nil {
		return nil, err
	}
	out := []busyItem{}
	for _, e := range list {
		r, ok := e.seriesRule()
		if !ok {
			st, _ := timeutil.Parse(e.StartAt)
			en, _ := timeutil.Parse(e.EndAt)
			out = append(out, busyItem{interval: interval{start: st, end: en}, ev: e})
			continue
		}
		sp := spanOf(e.StartAt, e.EndAt, e.AllDay)
		occs, _ := r.dates(e.firstDate(), dayOf(to))
		for i := range occs {
			o := occs[i]
			if skips[e.ID][o.date.Format(timeutil.DateLayout)] {
				continue
			}
			st, en := sp.at(o.date)
			if en.After(from) && st.Before(to) {
				out = append(out, busyItem{interval: interval{start: st, end: en}, ev: e, occ: &o})
			}
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].start.Before(out[j].start) })
	return out, nil
}

// checkResource は、予定の回 cands（始まりの順）が、部屋・車 rs のほかの予約（くり返しの回を含む）と重ならないかを確かめる。
// 重なる予約の件名は、保存する人に見せてよいときだけ出す（非公開の予定は「予定あり」。見る人に合わせる finish と同じ決まり）。
func checkResource(ctx context.Context, tx *sql.Tx, v Viewer, rs resource, cands []interval, exclude int64) error {
	if len(cands) == 0 {
		return nil
	}
	from, to := cands[0].start, maxEnd(cands)
	rows, err := tx.QueryContext(ctx, `SELECT `+eventColumns+eventFrom+`
        WHERE e.`+rs.column+` = ? AND e.deleted_at IS NULL AND e.id <> ?
          AND e.start_at < ? AND COALESCE(e.repeat_end_at, e.end_at) > ?
        ORDER BY e.start_at, e.id`, rs.id, exclude, timeutil.Format(to), timeutil.Format(from))
	if err != nil {
		return err
	}
	var list []*Event
	for rows.Next() {
		e, err := scanEvent(rows)
		if err != nil {
			_ = rows.Close()
			return err
		}
		list = append(list, &e)
	}
	_ = rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	ids := make([]int64, 0, len(list))
	for _, e := range list {
		ids = append(ids, e.ID)
	}
	att, err := loadAttendees(ctx, tx, ids)
	if err != nil {
		return err
	}
	for _, e := range list {
		e.Attendees = att[e.ID]
	}
	busy, err := expandBusy(ctx, tx, list, from, to)
	if err != nil || len(busy) == 0 {
		return err
	}
	b := make([]interval, len(busy))
	for i, x := range busy {
		b[i] = x.interval
	}
	var hits []busyItem
	seen := map[int]bool{}
	for _, p := range overlaps(cands, b) {
		if !seen[p[0]] {
			seen[p[0]] = true
			hits = append(hits, busy[p[1]])
		}
	}
	if len(hits) == 0 {
		return nil
	}
	describe := func(h busyItem) Event {
		c := h.event()
		v.finish(&c)
		return c
	}
	if len(cands) == 1 {
		c := describe(hits[0])
		return biz.State(rs.code, fmt.Sprintf("「%s」は %s %s に「%s」の予約があります。", rs.name, jpDate(c.StartDate), c.TimeText, c.Title), rs.remedy)
	}
	details := []string{}
	for i, h := range hits {
		if i >= maxConflictDetails {
			break
		}
		c := describe(h)
		details = append(details, fmt.Sprintf("%s %s は『%s』の予約があります", jpDate(c.StartDate), c.TimeText, c.Title))
	}
	msg := fmt.Sprintf("「%s」は、くり返しのうち %d 回がほかの予約と重なっています。", rs.name, len(hits))
	if len(hits) > maxConflictDetails {
		msg += fmt.Sprintf("はじめの %d 回を示します。", maxConflictDetails)
	}
	return &ConflictError{
		StateError: biz.State(rs.code, msg, fmt.Sprintf("時間か%sを変えるか、くり返しの終わりを早めてください。", rs.thing)),
		Details:    details,
	}
}

// ---------------------------------------------------------------------------
// 参加者の予定の重なり（止めずに知らせる）
// ---------------------------------------------------------------------------

// overlapWarnings は、参加者・持ち主に同じ時間帯の別の予定があれば知らせる文を返す（くり返しの回も含む。20 件まで）。
// 非公開の予定は、だれが保存するときも件名を出さない（「予定あり」）。
func overlapWarnings(ctx context.Context, tx *sql.Tx, id int64, cands []interval) ([]string, error) {
	out := []string{}
	if len(cands) == 0 {
		return out, nil
	}
	rows, err := tx.QueryContext(ctx, `
        SELECT p.id, p.last_name || ' ' || p.first_name FROM employee p
        WHERE p.id IN (SELECT a.employee_id FROM schedule_attendee a WHERE a.event_id = ?
                       UNION SELECT owner_employee_id FROM schedule_event WHERE id = ? AND owner_employee_id IS NOT NULL)`, id, id)
	if err != nil {
		return nil, err
	}
	names := map[int64]string{}
	var people []int64
	for rows.Next() {
		var pid int64
		var name string
		if err := rows.Scan(&pid, &name); err != nil {
			_ = rows.Close()
			return nil, err
		}
		names[pid] = name
		people = append(people, pid)
	}
	_ = rows.Close()
	if err := rows.Err(); err != nil || len(people) == 0 {
		return out, err
	}
	from, to := cands[0].start, maxEnd(cands)
	ph, pargs := inList(people)
	args := append([]any{id, timeutil.Format(to), timeutil.Format(from)}, pargs...)
	args = append(args, pargs...)
	orows, err := tx.QueryContext(ctx, `SELECT `+eventColumns+eventFrom+`
        WHERE e.id <> ? AND e.deleted_at IS NULL AND e.all_day = 0
          AND e.start_at < ? AND COALESCE(e.repeat_end_at, e.end_at) > ?
          AND (e.owner_employee_id IN (`+ph+`)
               OR EXISTS (SELECT 1 FROM schedule_attendee oa WHERE oa.event_id = e.id AND oa.employee_id IN (`+ph+`)))
        ORDER BY e.start_at, e.id LIMIT 500`, args...)
	if err != nil {
		return nil, err
	}
	var list []*Event
	var ids []int64
	for orows.Next() {
		e, err := scanEvent(orows)
		if err != nil {
			_ = orows.Close()
			return nil, err
		}
		list = append(list, &e)
		ids = append(ids, e.ID)
	}
	_ = orows.Close()
	if err := orows.Err(); err != nil || len(list) == 0 {
		return out, err
	}
	att, err := loadAttendees(ctx, tx, ids)
	if err != nil {
		return nil, err
	}
	busy, err := expandBusy(ctx, tx, list, from, to)
	if err != nil {
		return nil, err
	}
	b := make([]interval, len(busy))
	for i, x := range busy {
		b[i] = x.interval
	}
	seen := map[string]bool{}
	for _, p := range overlaps(cands, b) {
		h := busy[p[1]]
		title := h.ev.Title
		if h.ev.IsPrivate {
			title = "予定あり"
		}
		involved := map[int64]bool{}
		if h.ev.OwnerEmployeeID != nil {
			involved[*h.ev.OwnerEmployeeID] = true
		}
		for _, a := range att[h.ev.ID] {
			involved[a.ID] = true
		}
		for _, pid := range people {
			if !involved[pid] {
				continue
			}
			msg := fmt.Sprintf("%s さんは %s〜%s に「%s」の予定があります。", names[pid],
				h.start.In(loc).Format("1/2 15:04"), h.end.In(loc).Format("15:04"), title)
			if !seen[msg] {
				seen[msg] = true
				out = append(out, msg)
			}
		}
	}
	sort.Strings(out)
	if len(out) > 20 {
		out = out[:20]
	}
	return out, nil
}
