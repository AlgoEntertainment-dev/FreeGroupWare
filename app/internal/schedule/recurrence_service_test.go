package schedule_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"gyomu/app/internal/biz"
	"gyomu/app/internal/schedule"
	"gyomu/app/internal/store"
	"gyomu/app/internal/testfixture"
	"gyomu/app/internal/timeutil"
)

// くり返しの予定: 1 行で持って見るときに展開すること、部屋の重なり、「この予定だけ／これ以降／すべて」、非公開の扱いを確かめる。

type repeatFixture struct {
	ctx                    context.Context
	db                     *store.DB
	svc                    *schedule.Service
	sato, tanaka           schedule.Viewer
	satoActor, tanakaActor biz.Actor
	satoEmp, tanakaEmp     int64
	room, room2            *int64
}

func newRepeatFixture(t *testing.T) *repeatFixture {
	t.Helper()
	f := &repeatFixture{ctx: context.Background(), db: testfixture.NewDB(t)}
	testfixture.Company(t, f.db, "テスト工務店株式会社")
	dept := testfixture.Department(t, f.db, "S01", "営業部", 0)
	f.satoEmp = testfixture.Employee(t, f.db, "E001", "佐藤", "花子", dept)
	f.tanakaEmp = testfixture.Employee(t, f.db, "E002", "田中", "太郎", dept)
	satoID := testfixture.User(t, f.db, "sato", "佐藤 花子", f.satoEmp, "employee")
	tanakaID := testfixture.User(t, f.db, "tanaka", "田中 太郎", f.tanakaEmp, "employee")
	f.svc = schedule.NewService(f.db)
	f.sato = schedule.Viewer{UserID: satoID, EmployeeID: &f.satoEmp}
	f.tanaka = schedule.Viewer{UserID: tanakaID, EmployeeID: &f.tanakaEmp}
	f.satoActor = biz.Actor{UserID: satoID, LoginID: "sato"}
	f.tanakaActor = biz.Actor{UserID: tanakaID, LoginID: "tanaka"}
	for i, name := range []string{"会議室A", "会議室B"} {
		id, err := f.svc.SaveRoom(f.ctx, schedule.Room{Name: name, Capacity: 6}, f.satoActor)
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			f.room = &id
		} else {
			f.room2 = &id
		}
	}
	return f
}

func weekly(count int, days ...int) *schedule.Repeat {
	return &schedule.Repeat{Freq: schedule.FreqWeekly, Weekdays: days, Count: count}
}

func (f *repeatFixture) save(t *testing.T, v schedule.Viewer, a biz.Actor, in schedule.EventInput) *schedule.SaveResult {
	t.Helper()
	res, err := f.svc.Save(f.ctx, v, in, a)
	if err != nil {
		t.Fatalf("保存できません（%s）: %v", in.Title, err)
	}
	return res
}

func (f *repeatFixture) list(t *testing.T, v schedule.Viewer, from, to string, filter schedule.Filter) []schedule.Event {
	t.Helper()
	filter.From, filter.To = from, to
	list, err := f.svc.Events(f.ctx, v, filter)
	if err != nil {
		t.Fatal(err)
	}
	return list
}

func dates(list []schedule.Event) string {
	out := []string{}
	for _, e := range list {
		out = append(out, e.StartDate+" "+e.StartTime)
	}
	return strings.Join(out, ",")
}

func TestRecurringSeriesIsStoredOnceAndExpandedOnRead(t *testing.T) {
	f := newRepeatFixture(t)
	res := f.save(t, f.sato, f.satoActor, schedule.EventInput{Title: "営業会議", StartDate: "2026-09-14", StartTime: "10:00", EndTime: "11:00",
		RoomID: f.room, Attendees: []int64{f.tanakaEmp}, Repeat: weekly(6, 1)})
	if res.Occurrences != 6 || res.Message != "くり返しの予定を登録しました（6 回）。" {
		t.Fatalf("結果: %+v", res)
	}
	var rows int
	if err := f.db.Read().QueryRowContext(f.ctx, `SELECT COUNT(*) FROM schedule_event`).Scan(&rows); err != nil || rows != 1 {
		t.Fatalf("くり返しの予定が 1 行で保存されていません: %d %v", rows, err)
	}
	list := f.list(t, f.sato, "2026-09-14", "2026-10-25", schedule.Filter{RoomsOnly: true})
	if got := dates(list); got != "2026-09-14 10:00,2026-09-21 10:00,2026-09-28 10:00,2026-10-05 10:00,2026-10-12 10:00,2026-10-19 10:00" {
		t.Fatalf("展開した回: %s", got)
	}
	for i, e := range list {
		if e.ID != res.ID || !e.Recurring || e.SeriesID == nil || *e.SeriesID != res.ID || e.OccurrenceNo != i+1 ||
			e.OccurrenceDate != e.StartDate || e.Repeat == nil || e.Repeat.Text != "毎週 月曜日（6 回）" || len(e.Attendees) != 1 {
			t.Fatalf("回の中身: %+v", e)
		}
	}
	// 期間の途中だけを見ると、その間の回だけ（番号は最初の回から）
	part := f.list(t, f.tanaka, "2026-09-20", "2026-09-30", schedule.Filter{EmployeeID: f.tanakaEmp})
	if len(part) != 2 || part[0].OccurrenceNo != 2 || part[1].StartDate != "2026-09-28" {
		t.Fatalf("期間の途中: %s", dates(part))
	}
	// 1 件で見ると最初の回と決まり、日付を付けるとその日の回
	head, err := f.svc.Event(f.ctx, f.sato, res.ID)
	if err != nil || head.StartDate != "2026-09-14" || head.OccurrenceDate != "" || head.Repeat.LastDate != "2026-10-19" || head.Repeat.Total != 6 {
		t.Fatalf("くり返しの予定そのもの: %+v %v", head, err)
	}
	one, err := f.svc.Occurrence(f.ctx, f.sato, res.ID, "2026-09-28")
	if err != nil || one.StartDate != "2026-09-28" || one.OccurrenceNo != 3 || one.TimeText != "10:00〜11:00" {
		t.Fatalf("その日の回: %+v %v", one, err)
	}
	if _, err := f.svc.Occurrence(f.ctx, f.sato, res.ID, "2026-09-29"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("回の無い日: %v", err)
	}
}

func TestRecurringRoomReservationsAreCheckedOnEveryOccurrence(t *testing.T) {
	f := newRepeatFixture(t)
	f.save(t, f.tanaka, f.tanakaActor, schedule.EventInput{Title: "来客", StartDate: "2026-09-28", StartTime: "10:30", EndTime: "11:30", RoomID: f.room})

	// くり返しの予約は、すべての回で重なりを確かめ、重なる日を並べて拒否する
	_, err := f.svc.Save(f.ctx, f.sato, schedule.EventInput{Title: "営業会議", StartDate: "2026-09-14", StartTime: "10:00", EndTime: "11:00",
		RoomID: f.room, Repeat: weekly(6, 1)}, f.satoActor)
	var ce *schedule.ConflictError
	if !biz.IsCode(err, schedule.CodeRoomConflict) || !errors.As(err, &ce) {
		t.Fatalf("重なるくり返しの予約を受け付けました: %v", err)
	}
	if len(ce.Details) != 1 || ce.Details[0] != "9/28(月) 10:30〜11:30 は『来客』の予約があります" || !strings.Contains(ce.Message, "1 回") {
		t.Fatalf("重なりの説明: %s %v", ce.Message, ce.Details)
	}
	series := f.save(t, f.sato, f.satoActor, schedule.EventInput{Title: "営業会議", StartDate: "2026-09-14", StartTime: "13:00", EndTime: "14:00",
		RoomID: f.room, Repeat: weekly(6, 1)})

	// くり返しでない予約も、くり返しの回と重なれば拒否する（DB のトリガは比べられないため、アプリで確かめる）
	_, err = f.svc.Save(f.ctx, f.tanaka, schedule.EventInput{Title: "打合せ", StartDate: "2026-10-05", StartTime: "13:30", EndTime: "14:00", RoomID: f.room}, f.tanakaActor)
	var se *biz.StateError
	if !errors.As(err, &se) || se.Code != schedule.CodeRoomConflict || !strings.Contains(se.Message, "10/5(月) 13:00〜14:00") || !strings.Contains(se.Message, "営業会議") {
		t.Fatalf("くり返しの回と重なる予約: %v", err)
	}
	// 変えるときも同じ（別の日から、くり返しの回の時間へ動かす）
	other := f.save(t, f.tanaka, f.tanakaActor, schedule.EventInput{Title: "打合せ", StartDate: "2026-10-06", StartTime: "13:30", EndTime: "14:00", RoomID: f.room})
	cur, _ := f.svc.Event(f.ctx, f.tanaka, other.ID)
	if _, err := f.svc.Save(f.ctx, f.tanaka, schedule.EventInput{ID: other.ID, Title: "打合せ", StartDate: "2026-10-12", StartTime: "13:30", EndTime: "14:00",
		RoomID: f.room, Version: cur.Version}, f.tanakaActor); !biz.IsCode(err, schedule.CodeRoomConflict) {
		t.Fatalf("くり返しの回へ動かす変更: %v", err)
	}
	// 別のくり返しとも比べる（毎日 13:30〜 を 10/1 から 10 回 → 10/5 の月曜の会議と、10/6 の打合せに重なる）
	_, err = f.svc.Save(f.ctx, f.tanaka, schedule.EventInput{Title: "朝礼", StartDate: "2026-10-01", StartTime: "13:30", EndTime: "14:30",
		RoomID: f.room, Repeat: &schedule.Repeat{Freq: schedule.FreqDaily, Count: 10}}, f.tanakaActor)
	if !errors.As(err, &ce) || !strings.Contains(ce.Message, "2 回") || len(ce.Details) != 2 ||
		ce.Details[0] != "10/5(月) 13:00〜14:00 は『営業会議』の予約があります" || ce.Details[1] != "10/6(火) 13:30〜14:00 は『打合せ』の予約があります" {
		t.Fatalf("くり返しどうしの重なり: %v %v", err, ce)
	}
	// 1 回分だけ取り消すと、その回の時間は空く
	if _, err := f.svc.DeleteScoped(f.ctx, f.sato, series.ID, schedule.ApplyThis, "2026-10-05", f.satoActor); err != nil {
		t.Fatal(err)
	}
	f.save(t, f.tanaka, f.tanakaActor, schedule.EventInput{Title: "打合せ", StartDate: "2026-10-05", StartTime: "13:30", EndTime: "14:00", RoomID: f.room})

	// 非公開のくり返しの予約と重なるときは、件名を見せない
	f.save(t, f.sato, f.satoActor, schedule.EventInput{Title: "健康診断", StartDate: "2026-09-15", StartTime: "09:00", EndTime: "10:00",
		RoomID: f.room2, IsPrivate: true, Repeat: weekly(3, 2)})
	_, err = f.svc.Save(f.ctx, f.tanaka, schedule.EventInput{Title: "面談", StartDate: "2026-09-22", StartTime: "09:30", EndTime: "10:30", RoomID: f.room2}, f.tanakaActor)
	if !errors.As(err, &se) || !strings.Contains(se.Message, "予定あり") || strings.Contains(se.Message, "健康診断") {
		t.Fatalf("非公開の予約の件名が見えます: %v", err)
	}

	// 最初の回が過ぎていても、これからの回がある部屋は削除できない
	start := time.Now().In(timeutil.JST).AddDate(0, 0, -3).Format(timeutil.DateLayout)
	room3, err := f.svc.SaveRoom(f.ctx, schedule.Room{Name: "応接室"}, f.satoActor)
	if err != nil {
		t.Fatal(err)
	}
	f.save(t, f.sato, f.satoActor, schedule.EventInput{Title: "清掃", StartDate: start, StartTime: "08:00", EndTime: "08:30",
		RoomID: &room3, Repeat: &schedule.Repeat{Freq: schedule.FreqDaily, Count: 10}})
	if err := f.svc.DeleteRoom(f.ctx, room3, f.satoActor); !biz.IsCode(err, schedule.CodeHasReservations) {
		t.Fatalf("これからの回がある部屋を削除できました: %v", err)
	}
}

func TestRecurringEditAndDeleteScopes(t *testing.T) {
	f := newRepeatFixture(t)
	s := f.save(t, f.sato, f.satoActor, schedule.EventInput{Title: "営業会議", StartDate: "2026-09-14", StartTime: "10:00", EndTime: "11:00",
		RoomID: f.room, Attendees: []int64{f.tanakaEmp}, Repeat: weekly(6, 1)})
	head, _ := f.svc.Event(f.ctx, f.sato, s.ID)
	all := func() []schedule.Event {
		return f.list(t, f.sato, "2026-09-14", "2026-10-25", schedule.Filter{RoomsOnly: true})
	}

	// 変える範囲を選ばない変更は受け付けない（くり返しを知らない古い画面から壊さないため）
	_, err := f.svc.Save(f.ctx, f.sato, schedule.EventInput{ID: s.ID, Title: "営業会議", StartDate: "2026-09-21", StartTime: "10:00", EndTime: "11:00",
		RoomID: f.room, Version: head.Version}, f.satoActor)
	var ve *biz.ValidationError
	if !errors.As(err, &ve) || ve.Fields["apply"] == "" {
		t.Fatalf("範囲の無い変更: %v", err)
	}
	// 作った人・持ち主でない人は、くり返しの予定を変えられない・取り消せない
	if _, err := f.svc.Save(f.ctx, f.tanaka, schedule.EventInput{ID: s.ID, Title: "乗っ取り", StartDate: "2026-09-21", StartTime: "10:00", EndTime: "11:00",
		Apply: schedule.ApplyThis, OccurrenceDate: "2026-09-21", Version: head.Version}, f.tanakaActor); !biz.IsCode(err, "not_editable") {
		t.Fatalf("ほかの人がくり返しの回を変えられました: %v", err)
	}
	if _, err := f.svc.DeleteScoped(f.ctx, f.tanaka, s.ID, schedule.ApplyAll, "", f.tanakaActor); !biz.IsCode(err, "not_editable") {
		t.Fatalf("ほかの人がくり返しを取り消せました: %v", err)
	}

	// この予定だけ変える（9/21 を午後に）
	r := f.save(t, f.sato, f.satoActor, schedule.EventInput{ID: s.ID, Title: "営業会議（午後）", StartDate: "2026-09-21", StartTime: "13:00", EndTime: "14:00",
		RoomID: f.room, Attendees: []int64{f.tanakaEmp}, Apply: schedule.ApplyThis, OccurrenceDate: "2026-09-21", Version: head.Version})
	if r.ID == s.ID || r.Message != "9/21(月) の予定だけを変更しました。" {
		t.Fatalf("この予定だけ: %+v", r)
	}
	list := all()
	if got := dates(list); got != "2026-09-14 10:00,2026-09-21 13:00,2026-09-28 10:00,2026-10-05 10:00,2026-10-12 10:00,2026-10-19 10:00" {
		t.Fatalf("この予定だけ変えた後: %s", got)
	}
	moved := list[1]
	if moved.ID != r.ID || !moved.Recurring || moved.SeriesID == nil || *moved.SeriesID != s.ID || moved.OccurrenceDate != "2026-09-21" ||
		moved.OccurrenceNo != 2 || moved.Repeat == nil || moved.Title != "営業会議（午後）" {
		t.Fatalf("1 回分だけ変えた予定: %+v", moved)
	}
	// もとの 9/21 10:00 は空いた
	f.save(t, f.tanaka, f.tanakaActor, schedule.EventInput{Title: "来客", StartDate: "2026-09-21", StartTime: "10:00", EndTime: "11:00", RoomID: f.room})
	// 古い版のままの変更は競合
	if _, err := f.svc.Save(f.ctx, f.sato, schedule.EventInput{ID: s.ID, Title: "営業会議", StartDate: "2026-09-28", StartTime: "10:00", EndTime: "11:00",
		RoomID: f.room, Apply: schedule.ApplyThis, OccurrenceDate: "2026-09-28", Version: head.Version}, f.satoActor); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("古い版での変更: %v", err)
	}
	// 1 回分だけ変えた予定に「すべて」を頼むと、くり返しの予定で行うよう案内する
	if _, err := f.svc.Save(f.ctx, f.sato, schedule.EventInput{ID: r.ID, Title: "営業会議", StartDate: "2026-09-21", StartTime: "13:00", EndTime: "14:00",
		Apply: schedule.ApplyAll, Repeat: weekly(6, 1), Version: moved.Version}, f.satoActor); !errors.As(err, &ve) || ve.Fields["apply"] == "" {
		t.Fatalf("1 回分だけ変えた予定の「すべて」: %v", err)
	}

	// この予定だけ取り消す（9/28）。同じ日は二度取り消せない
	msg, err := f.svc.DeleteScoped(f.ctx, f.sato, s.ID, schedule.ApplyThis, "2026-09-28", f.satoActor)
	if err != nil || msg != "9/28(月) の予定だけを取り消しました。" {
		t.Fatalf("この予定だけ取り消す: %s %v", msg, err)
	}
	if _, err := f.svc.DeleteScoped(f.ctx, f.sato, s.ID, schedule.ApplyThis, "2026-09-28", f.satoActor); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("二度目の取消: %v", err)
	}

	// これ以降を変える（10/12 から 15:00〜16:00）。もとのくり返しは 10/11 まで
	head, _ = f.svc.Event(f.ctx, f.sato, s.ID)
	s2 := f.save(t, f.sato, f.satoActor, schedule.EventInput{ID: s.ID, Title: "営業会議", StartDate: "2026-10-12", StartTime: "15:00", EndTime: "16:00",
		RoomID: f.room, Apply: schedule.ApplyFollowing, OccurrenceDate: "2026-10-12", Repeat: weekly(2, 1), Version: head.Version})
	if s2.ID == s.ID || s2.Occurrences != 2 {
		t.Fatalf("これ以降: %+v", s2)
	}
	list = all()
	if got := dates(list); got != "2026-09-14 10:00,2026-09-21 10:00,2026-09-21 13:00,2026-10-05 10:00,2026-10-12 15:00,2026-10-19 15:00" {
		t.Fatalf("これ以降を変えた後: %s", got)
	}
	if head, _ = f.svc.Event(f.ctx, f.sato, s.ID); head.Repeat.Text != "毎週 月曜日（2026/10/11 まで）" {
		t.Fatalf("もとのくり返しの終わり: %s", head.Repeat.Text)
	}

	// くり返しのすべてを変える（件名）。1 回分だけ変えた予定と、分けた後のくり返しはそのまま
	f.save(t, f.sato, f.satoActor, schedule.EventInput{ID: s.ID, Title: "定例会", StartDate: "2026-09-14", StartTime: "10:00", EndTime: "11:00",
		RoomID: f.room, Apply: schedule.ApplyAll, Repeat: &schedule.Repeat{Freq: schedule.FreqWeekly, Weekdays: []int{1}, Until: "2026-10-11"}, Version: head.Version})
	titles := []string{}
	for _, e := range all() {
		titles = append(titles, e.Title)
	}
	if got := strings.Join(titles, ","); got != "定例会,来客,営業会議（午後）,定例会,営業会議,営業会議" {
		t.Fatalf("すべてを変えた後: %s", got)
	}

	// これ以降を取り消す（分けた後のくり返しの 10/19 から）
	if _, err := f.svc.DeleteScoped(f.ctx, f.sato, s2.ID, schedule.ApplyFollowing, "2026-10-19", f.satoActor); err != nil {
		t.Fatal(err)
	}
	// くり返しのすべてを取り消す（1 回分だけ変えた 9/21 の予定も消える）
	if msg, err := f.svc.DeleteScoped(f.ctx, f.sato, s.ID, schedule.ApplyAll, "", f.satoActor); err != nil || msg != "くり返しの予定をすべて取り消しました。" {
		t.Fatalf("すべて取り消す: %s %v", msg, err)
	}
	if got := dates(all()); got != "2026-09-21 10:00,2026-10-12 15:00" {
		t.Fatalf("取り消した後: %s", got)
	}
}

func TestRecurringPrivacyAndAttendeeWarnings(t *testing.T) {
	f := newRepeatFixture(t)
	f.save(t, f.sato, f.satoActor, schedule.EventInput{Title: "健康診断", StartDate: "2026-09-15", StartTime: "09:00", EndTime: "10:00",
		Location: "〇〇クリニック", IsPrivate: true, Repeat: weekly(3, 2)})
	others := f.list(t, f.tanaka, "2026-09-14", "2026-10-04", schedule.Filter{})
	if len(others) != 3 {
		t.Fatalf("回の数: %s", dates(others))
	}
	for _, e := range others {
		if !e.Masked || e.Title != "予定あり" || e.Location != "" || !e.Recurring || e.CanEdit {
			t.Fatalf("非公開のくり返しの予定の中身が見えます: %+v", e)
		}
	}
	if own := f.list(t, f.sato, "2026-09-14", "2026-10-04", schedule.Filter{}); own[0].Masked || own[0].Title != "健康診断" || !own[0].CanEdit {
		t.Fatalf("本人に見えません: %+v", own[0])
	}
	// 参加者のくり返しの回と重なる予定は、止めずに知らせる（非公開の件名は出さない）
	res := f.save(t, f.tanaka, f.tanakaActor, schedule.EventInput{Title: "打合せ", StartDate: "2026-09-22", StartTime: "09:30", EndTime: "10:30",
		Attendees: []int64{f.satoEmp}})
	if len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0], "佐藤 花子 さんは 9/22 09:00〜10:00") || strings.Contains(res.Warnings[0], "健康診断") {
		t.Fatalf("くり返しの回との重なりのお知らせ: %v", res.Warnings)
	}
	// くり返しの予定を入れるときも、回ごとに知らせる
	res = f.save(t, f.tanaka, f.tanakaActor, schedule.EventInput{Title: "朝会", StartDate: "2026-09-15", StartTime: "09:45", EndTime: "10:15",
		Attendees: []int64{f.satoEmp}, Repeat: weekly(3, 2)})
	joined := strings.Join(res.Warnings, "\n")
	for _, want := range []string{"佐藤 花子 さんは 9/15 09:00〜10:00", "佐藤 花子 さんは 9/29 09:00〜10:00", "田中 太郎 さんは 9/22 09:30〜10:30 に「打合せ」"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("くり返しの予定の重なりのお知らせに %q がありません: %v", want, res.Warnings)
		}
	}
	if strings.Contains(joined, "健康診断") {
		t.Fatalf("非公開の件名が出ています: %v", res.Warnings)
	}
}
