package schedule

// 予定の変更のお知らせ
//
//   - 予定を入れた・変えた（件名・日時・場所・参加者）・取り消したとき、参加者へアプリ内のお知らせを送る。
//     持ち主のほかの人（代理・予定を管理する人）が入れた・変えた・取り消したときは、持ち主へも送る
//   - 操作した本人には送らない。1 回の保存で 1 人に 1 件だけ（持ち主・加えられた人・外された人・そのほかの参加者で文を分ける）
//   - 非公開の予定は、お知らせに件名・場所を書かない（「非公開の予定」と日時だけ。外された人など、予定を見られない人にも届くため）
//   - ログインできない人（アカウントが無い・無効・削除）には送らない

import (
	"context"
	"fmt"
	"strings"

	"gyomu/app/internal/biz"
	"gyomu/app/internal/notify"
	"gyomu/app/internal/store"
	"gyomu/app/internal/timeutil"
)

// KindEvent は予定の変更のお知らせの種類（notification.kind）。
const KindEvent = "schedule_event"

// お知らせのもとになった操作。
const (
	noticeCreate = "create"
	noticeUpdate = "update"
	noticeDelete = "delete"
)

// eventSnap は、お知らせを作るための予定の中身（変える前・変えた後）。
type eventSnap struct {
	title          string
	private        bool
	startAt, endAt string
	allDay         bool
	recurring      bool
	// timeKey は日時の変化を見つけるための値（始まり・終わり・終日・くり返しの決まり）
	timeKey   string
	location  string
	owner     *int64
	attendees []int64
}

// placeText は場所の説明（部屋・車・場所）。
func placeText(location, room, vehicle string) string {
	parts := []string{}
	if room != "" {
		parts = append(parts, "部屋 "+room)
	}
	if vehicle != "" {
		parts = append(parts, "車 "+vehicle)
	}
	if l := strings.TrimSpace(location); l != "" {
		parts = append(parts, l)
	}
	return strings.Join(parts, "・")
}

// timeKeyOf は日時の変化を見つけるための値を作る。r が nil でなければ、くり返しの決まり（withCount なら回数も）を含める。
func timeKeyOf(startAt, endAt string, allDay bool, r *rule, withCount bool) string {
	k := fmt.Sprintf("%s/%s/%v", startAt, endAt, allDay)
	if r != nil {
		until := ""
		if !r.until.IsZero() {
			until = r.until.Format(timeutil.DateLayout)
		}
		k += fmt.Sprintf("/%s/%d/%d/%s", r.freq, r.interval, r.weekdays, until)
		if withCount {
			k += fmt.Sprintf("/%d", r.count)
		}
	}
	return k
}

// snapOf は予定 e の中身を写す（見る人に合わせる前のもの）。o があれば、くり返しのその回の日時にする。
// r があれば、くり返しの決まりも日時の変化に含める（withCount なら回数も）。
func snapOf(e *Event, o *occ, r *rule, withCount bool) *eventSnap {
	s := &eventSnap{title: e.Title, private: e.IsPrivate, startAt: e.StartAt, endAt: e.EndAt, allDay: e.AllDay,
		recurring: r != nil, location: placeText(e.Location, e.RoomName, e.VehicleName), owner: e.OwnerEmployeeID}
	if o != nil {
		start, end := spanOf(e.StartAt, e.EndAt, e.AllDay).at(o.date)
		s.startAt, s.endAt = timeutil.Format(start), timeutil.Format(end)
	}
	for _, a := range e.Attendees {
		s.attendees = append(s.attendees, a.ID)
	}
	s.timeKey = timeKeyOf(s.startAt, s.endAt, s.allDay, r, withCount)
	return s
}

// when は「9/14(月) 10:00〜11:00」の形の日時。
func (s *eventSnap) when() (text, date string) {
	e := Event{StartAt: s.startAt, EndAt: s.endAt, AllDay: s.allDay}
	e.fillTimes()
	text = jpDate(e.StartDate) + " " + e.TimeText
	if s.recurring {
		text += "・くり返し"
	}
	return text, e.StartDate
}

// changedItems は、変える前と後で変わったこと（件名・日時・場所・参加者）。
func changedItems(b, a *eventSnap) []string {
	out := []string{}
	if b.title != a.title {
		out = append(out, "件名")
	}
	if b.timeKey != a.timeKey {
		out = append(out, "日時")
	}
	if b.location != a.location {
		out = append(out, "場所")
	}
	if !sameIDs(b.attendees, a.attendees) {
		out = append(out, "参加者")
	}
	return out
}

func sameIDs(a, b []int64) bool {
	if len(a) != len(b) {
		return false
	}
	in := map[int64]bool{}
	for _, x := range a {
		in[x] = true
	}
	for _, x := range b {
		if !in[x] {
			return false
		}
	}
	return true
}

// mondayOfDate は、その日を含む週の月曜日（予定の画面の週）。
func mondayOfDate(date string) string {
	t, ok := dayStart(date)
	if !ok {
		return ""
	}
	return t.AddDate(0, 0, -((int(t.Weekday()) + 6) % 7)).Format(timeutil.DateLayout)
}

// 1 人に届けるお知らせの文の種類（小さいほど優先する。1 人に 1 件だけ）。
const (
	toOwner = iota + 1
	toAdded
	toRemoved
	toOthers
)

// eventNotice は、1 回の保存・取り消しのお知らせのもと。
type eventNotice struct {
	before, after *eventSnap // 登録のときは before が nil、取り消しのときは after が nil
	action        string     // create / update / delete
	actor         biz.Actor
	actorEmployee *int64
	viaDelegation bool
	// scope は、くり返しの予定を取り消した範囲の説明（「この回だけ」など。空ならその予定）
	scope string
}

// sendEventNotices は、予定の保存・取り消しのお知らせを、参加者と持ち主へ送る（同じ取引で呼ぶ）。
func sendEventNotices(ctx context.Context, q store.Queryer, n eventNotice) error {
	ref := n.after
	if ref == nil {
		ref = n.before
	}
	if ref == nil {
		return nil
	}
	private := (n.before != nil && n.before.private) || (n.after != nil && n.after.private)
	subject := "「" + ref.title + "」"
	if private {
		subject = "非公開の予定"
	}
	when, date := ref.when()
	if n.scope != "" {
		when += "・" + n.scope
	}

	who := map[int64]int{} // 社員 ID → 届ける文の種類
	put := func(emp int64, kind int) {
		if cur, ok := who[emp]; !ok || kind < cur {
			who[emp] = kind
		}
	}
	var changes []string
	switch n.action {
	case noticeCreate:
		for _, a := range ref.attendees {
			put(a, toAdded)
		}
	case noticeUpdate:
		before := map[int64]bool{}
		for _, b := range n.before.attendees {
			before[b] = true
		}
		after := map[int64]bool{}
		changes = changedItems(n.before, n.after)
		for _, a := range n.after.attendees {
			after[a] = true
			if !before[a] {
				put(a, toAdded)
			} else if len(changes) > 0 {
				put(a, toOthers)
			}
		}
		for _, b := range n.before.attendees {
			if !after[b] {
				put(b, toRemoved)
			}
		}
	case noticeDelete:
		for _, b := range ref.attendees {
			put(b, toOthers)
		}
	}
	if ref.owner != nil && (n.actorEmployee == nil || *ref.owner != *n.actorEmployee) {
		put(*ref.owner, toOwner)
	}
	if n.actorEmployee != nil {
		delete(who, *n.actorEmployee)
	}
	if len(who) == 0 {
		return nil
	}
	emps := make([]int64, 0, len(who))
	for id := range who {
		emps = append(emps, id)
	}
	users, err := activeUsersOf(ctx, q, emps)
	if err != nil {
		return err
	}
	groups := map[int][]int64{}
	for emp, kind := range who {
		groups[kind] = append(groups[kind], users[emp]...)
	}
	var actorName string
	if err := q.QueryRowContext(ctx, `SELECT display_name FROM app_user WHERE id = ?`, n.actor.UserID).Scan(&actorName); err != nil {
		actorName = n.actor.LoginID
	}

	body := []string{}
	if len(changes) > 0 {
		body = append(body, "変わったこと："+strings.Join(changes, "・")+"。")
	}
	if !private && ref.location != "" {
		body = append(body, "場所："+ref.location+"。")
	}
	by := "操作した人：" + actorName + "さん"
	if n.viaDelegation {
		by += "（代理）"
	}
	body = append(body, by+"。")
	verbs := map[string]string{noticeCreate: "入れました", noticeUpdate: "変えました", noticeDelete: "取り消しました"}
	link := "/schedule"
	if m := mondayOfDate(date); m != "" {
		link += "?week=" + m
	}
	by64 := n.actor.UserID
	for kind := toOwner; kind <= toOthers; kind++ {
		to := groups[kind]
		if len(to) == 0 {
			continue
		}
		var title string
		switch kind {
		case toOwner:
			title = fmt.Sprintf("%sさんが、あなたの予定を%s：%s（%s）", actorName, verbs[n.action], subject, when)
		case toAdded:
			title = fmt.Sprintf("予定の参加者に加えられました：%s（%s）", subject, when)
		case toRemoved:
			title = fmt.Sprintf("予定の参加者から外されました：%s（%s）", subject, when)
		default:
			title = fmt.Sprintf("予定が変わりました：%s（%s）", subject, when)
			if n.action == noticeDelete {
				title = fmt.Sprintf("予定が取り消されました：%s（%s）", subject, when)
			}
		}
		if _, err := notify.Create(ctx, q, notify.New{
			Kind: KindEvent, Severity: notify.SeverityInfo, Title: title, Body: strings.Join(body, ""),
			LinkPath: link, SourceModule: "schedule", SourceType: "schedule_event",
			CreatedBy: &by64, UserIDs: to, ExcludeUserIDs: []int64{n.actor.UserID},
		}); err != nil {
			return err
		}
	}
	return nil
}

// activeUsersOf は、社員ごとの、ログインできるユーザー（有効で削除されていない）を返す。
func activeUsersOf(ctx context.Context, q store.Queryer, emps []int64) (map[int64][]int64, error) {
	out := map[int64][]int64{}
	if len(emps) == 0 {
		return out, nil
	}
	ph, args := inList(emps)
	rows, err := q.QueryContext(ctx, `SELECT id, employee_id FROM app_user
        WHERE employee_id IN (`+ph+`) AND is_active = 1 AND deleted_at IS NULL`, args...)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var uid, emp int64
		if err := rows.Scan(&uid, &emp); err != nil {
			_ = rows.Close()
			return nil, err
		}
		out[emp] = append(out[emp], uid)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, err
	}
	// 書き込みの接続は 1 本のため、行を閉じてからお知らせを作る
	return out, rows.Close()
}
