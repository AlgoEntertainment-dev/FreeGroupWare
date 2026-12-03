package schedule_test

import (
	"context"
	"strings"
	"testing"

	"gyomu/app/internal/biz"
	"gyomu/app/internal/schedule"
	"gyomu/app/internal/testfixture"
)

// 会議室の二重予約の防止・非公開の予定の見せ方・参加者の予定の重なりのお知らせを確かめる。
func TestRoomReservationsAndPrivacy(t *testing.T) {
	ctx := context.Background()
	db := testfixture.NewDB(t)
	testfixture.Company(t, db, "テスト工務店株式会社")
	dept := testfixture.Department(t, db, "S01", "営業部", 0)
	satoEmp := testfixture.Employee(t, db, "E001", "佐藤", "花子", dept)
	tanakaEmp := testfixture.Employee(t, db, "E002", "田中", "太郎", dept)
	satoID := testfixture.User(t, db, "sato", "佐藤 花子", satoEmp, "employee")
	tanakaID := testfixture.User(t, db, "tanaka", "田中 太郎", tanakaEmp, "employee")
	svc := schedule.NewService(db)
	sato := schedule.Viewer{UserID: satoID, EmployeeID: &satoEmp}
	tanaka := schedule.Viewer{UserID: tanakaID, EmployeeID: &tanakaEmp}
	satoActor := biz.Actor{UserID: satoID, LoginID: "sato"}
	tanakaActor := biz.Actor{UserID: tanakaID, LoginID: "tanaka"}

	roomID, err := svc.SaveRoom(ctx, schedule.Room{Name: "会議室A", Capacity: 6}, satoActor)
	if err != nil {
		t.Fatal(err)
	}
	room := &roomID
	first, err := svc.Save(ctx, sato, schedule.EventInput{Title: "営業会議", StartDate: "2026-09-14", StartTime: "10:00",
		EndTime: "11:00", Scope: schedule.ScopePersonal, RoomID: room, Attendees: []int64{tanakaEmp}}, satoActor)
	if err != nil {
		t.Fatal(err)
	}

	// 重なる予約は、何の予約と重なっているかを添えて拒否する
	_, err = svc.Save(ctx, tanaka, schedule.EventInput{Title: "来客", StartDate: "2026-09-14", StartTime: "10:30",
		EndTime: "11:30", RoomID: room}, tanakaActor)
	var se *biz.StateError
	if !biz.IsCode(err, schedule.CodeRoomConflict) {
		t.Fatalf("重なる予約を受け付けました: %v", err)
	}
	if se, _ = err.(*biz.StateError); se == nil || !strings.Contains(se.Message, "営業会議") || !strings.Contains(se.Message, "10:00〜11:00") {
		t.Fatalf("重なりの説明が足りません: %v", err)
	}
	// 続けての予約（11:00 から）は重ならない
	if _, err := svc.Save(ctx, tanaka, schedule.EventInput{Title: "来客", StartDate: "2026-09-14", StartTime: "11:00",
		EndTime: "12:00", RoomID: room}, tanakaActor); err != nil {
		t.Fatalf("続けての予約を拒否しました: %v", err)
	}
	// DB でも重なりを拒否する（アプリの確認をすり抜けた場合）
	if _, err := db.Write().ExecContext(ctx, `
        INSERT INTO schedule_event (title, start_at, end_at, room_id, created_by, created_at, updated_at)
        VALUES ('直接', '2026-09-14T01:30:00Z', '2026-09-14T02:30:00Z', ?, 1, 'x', 'x')`, roomID); err == nil || !strings.Contains(err.Error(), "room_conflict") {
		t.Fatalf("DB で重なる予約を登録できました: %v", err)
	}
	// 取り消すと、その時間は空く
	if err := svc.Delete(ctx, sato, first.ID, satoActor); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Save(ctx, tanaka, schedule.EventInput{Title: "来客（前倒し）", StartDate: "2026-09-14", StartTime: "10:00",
		EndTime: "11:00", RoomID: room}, tanakaActor); err != nil {
		t.Fatalf("取り消した予約の時間を使えません: %v", err)
	}
	// 作った人・持ち主以外は取り消せない
	list, err := svc.Events(ctx, sato, schedule.Filter{From: "2026-09-14", To: "2026-09-14", RoomsOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range list {
		if e.CanEdit {
			t.Fatalf("ほかの人の予約を変更できる扱いになっています: %+v", e)
		}
		if err := svc.Delete(ctx, sato, e.ID, satoActor); !biz.IsCode(err, "not_editable") {
			t.Fatalf("ほかの人の予約を取り消せました: %v", err)
		}
	}

	// 非公開の予定は、参加者でない人には「予定あり」とだけ見せる
	priv, err := svc.Save(ctx, sato, schedule.EventInput{Title: "健康診断", StartDate: "2026-09-15", StartTime: "09:00",
		EndTime: "10:00", IsPrivate: true, Location: "〇〇クリニック"}, satoActor)
	if err != nil {
		t.Fatal(err)
	}
	e, err := svc.Event(ctx, tanaka, priv.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !e.Masked || e.Title != "予定あり" || e.Location != "" {
		t.Fatalf("非公開の予定の中身が見えています: %+v", e)
	}
	if own, _ := svc.Event(ctx, sato, priv.ID); own.Masked || own.Title != "健康診断" {
		t.Fatalf("本人に非公開の予定が見えません: %+v", own)
	}

	// 参加者の予定の重なりは、止めずに知らせる（非公開の予定の件名は出さない）
	res, err := svc.Save(ctx, tanaka, schedule.EventInput{Title: "打合せ", StartDate: "2026-09-15", StartTime: "09:30",
		EndTime: "10:30", Attendees: []int64{satoEmp}}, tanakaActor)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0], "佐藤 花子") || strings.Contains(res.Warnings[0], "健康診断") {
		t.Fatalf("重なりのお知らせ: %v", res.Warnings)
	}

	// 終日の予定（2 日間）の表示
	ad, err := svc.Save(ctx, sato, schedule.EventInput{Title: "出張", StartDate: "2026-09-16", EndDate: "2026-09-17", AllDay: true}, satoActor)
	if err != nil {
		t.Fatal(err)
	}
	if e, _ := svc.Event(ctx, sato, ad.ID); e.StartDate != "2026-09-16" || e.EndDate != "2026-09-17" || !strings.HasPrefix(e.TimeText, "終日") {
		t.Fatalf("終日の予定の表示: %+v", e)
	}
	// 終わりが始まりより前の予定は受け付けない
	if _, err := svc.Save(ctx, sato, schedule.EventInput{Title: "逆", StartDate: "2026-09-16", StartTime: "10:00", EndTime: "09:00"}, satoActor); err == nil {
		t.Fatal("終わりが始まりより前の予定を受け付けました")
	}
	// 予約のある部屋は削除できない
	if err := svc.DeleteRoom(ctx, roomID, satoActor); err != nil && !biz.IsCode(err, schedule.CodeHasReservations) {
		t.Fatalf("部屋の削除: %v", err)
	}
}
