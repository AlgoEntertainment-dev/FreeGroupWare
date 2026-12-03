package board_test

import (
	"context"
	"errors"
	"testing"

	"gyomu/app/internal/approval"
	"gyomu/app/internal/biz"
	"gyomu/app/internal/board"
	"gyomu/app/internal/store"
	"gyomu/app/internal/testfixture"
)

// 掲示板: 部署を指定したお知らせの見せ方・既読・承認を使う設定での公開と再承認を確かめる。
func TestBoardVisibilityReadAndApproval(t *testing.T) {
	ctx := context.Background()
	db := testfixture.NewDB(t)
	testfixture.Company(t, db, "テスト工務店株式会社")
	sales := testfixture.Department(t, db, "S01", "営業部", 0)
	tokyo := testfixture.Department(t, db, "S02", "東京営業所", sales)
	factory := testfixture.Department(t, db, "F01", "製造部", 0)
	adminID := testfixture.User(t, db, "admin", "管理者", 0, "admin")
	satoEmp := testfixture.Employee(t, db, "E001", "佐藤", "花子", tokyo)
	tanakaEmp := testfixture.Employee(t, db, "E002", "田中", "太郎", factory)
	bossEmp := testfixture.Employee(t, db, "E003", "鈴木", "部長", sales)
	satoID := testfixture.User(t, db, "sato", "佐藤 花子", satoEmp, "employee")
	tanakaID := testfixture.User(t, db, "tanaka", "田中 太郎", tanakaEmp, "employee")
	bossID := testfixture.User(t, db, "boss", "鈴木 部長", bossEmp, "approver")
	eng := approval.NewEngine(db)
	svc := board.NewService(db, eng)

	admin := board.Viewer{UserID: adminID, Manager: true}
	sato := board.Viewer{UserID: satoID, DepartmentID: &tokyo}
	tanaka := board.Viewer{UserID: tanakaID, DepartmentID: &factory}
	adminActor := biz.Actor{UserID: adminID, LoginID: "admin"}
	satoActor := biz.Actor{UserID: satoID, LoginID: "sato"}

	// 営業部あてのお知らせ: 配下の東京営業所の人には見え、製造部の人には見えない
	res, err := svc.Save(ctx, admin, board.PostInput{Title: "営業部の会議のお知らせ", Body: "来週は定例です", Category: "event", DepartmentID: &sales}, adminActor)
	if err != nil || res.Pending {
		t.Fatalf("管理する人の投稿: %+v %v", res, err)
	}
	if _, err := svc.Get(ctx, sato, res.ID); err != nil {
		t.Fatalf("配下の部署の人が見られません: %v", err)
	}
	if _, err := svc.Get(ctx, tanaka, res.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("ほかの部署の人に見えています: %v", err)
	}
	// 公開したら対象の人にお知らせが届く（投稿した人と対象外の人には届かない）
	var n int
	if err := db.Read().QueryRowContext(ctx, `
        SELECT COUNT(*) FROM notification_recipient nr JOIN notification no ON no.id = nr.notification_id
        WHERE no.source_type = 'board_post' AND no.source_id = ?`, res.ID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 2 { // 佐藤（東京営業所）と部長（営業部）
		t.Fatalf("お知らせの宛先の数 = %d（想定 2）", n)
	}

	// 既読
	all, err := svc.Save(ctx, admin, board.PostInput{Title: "全社のお知らせ", Body: "健康診断の日程", Category: "hr"}, adminActor)
	if err != nil {
		t.Fatal(err)
	}
	if c, _ := svc.UnreadCount(ctx, tanaka); c != 1 {
		t.Fatalf("未読の数 = %d", c)
	}
	if p, _ := svc.Get(ctx, tanaka, all.ID); !p.Read {
		t.Fatal("開いた投稿が既読になりません")
	}
	if c, _ := svc.UnreadCount(ctx, tanaka); c != 0 {
		t.Fatalf("開いた後の未読の数 = %d", c)
	}
	readers, err := svc.Readers(ctx, admin, all.ID)
	if err != nil {
		t.Fatal(err)
	}
	read := 0
	for _, r := range readers {
		if r.ReadAt != "" {
			read++
		}
	}
	if read != 1 || len(readers) != 4 {
		t.Fatalf("既読の状況: %d / %d", read, len(readers))
	}
	if _, err := svc.Readers(ctx, tanaka, all.ID); err == nil {
		t.Fatal("投稿していない人が既読の状況を見られました")
	}

	// 承認を使う設定: 一般の投稿は承認待ちになり、ほかの人には見えない
	testfixture.EnableApprovalTarget(t, db, board.TargetPost)
	testfixture.Route(t, db, board.TargetPost, "掲示板", 100, "",
		testfixture.RouteStep{StepNo: 1, Name: "部長承認", ApproverKind: approval.ApproverUser, ApproverUserID: bossID})
	mine, err := svc.Save(ctx, sato, board.PostInput{Title: "忘れ物のお知らせ", Body: "傘が届いています", Pinned: true}, satoActor)
	if err != nil || !mine.Pending {
		t.Fatalf("承認を使う設定での投稿: %+v %v", mine, err)
	}
	if _, err := svc.Get(ctx, tanaka, mine.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("承認待ちの投稿がほかの人に見えています: %v", err)
	}
	req, _ := eng.Current(ctx, board.TargetPost, mine.ID)
	if _, err := eng.Act(ctx, approval.ActInput{RequestID: req.ID, Action: approval.ActionApprove, ActorUserID: bossID}); err != nil {
		t.Fatalf("承認に失敗しました: %v", err)
	}
	p, err := svc.Get(ctx, tanaka, mine.ID)
	if err != nil || p.Status != "published" || p.Pinned {
		t.Fatalf("承認後の投稿（一般の人は先頭に固定できない）: %+v %v", p, err)
	}
	// 公開後に変更すると、もう一度承認が必要になる
	upd, err := svc.Save(ctx, sato, board.PostInput{ID: mine.ID, Title: "忘れ物のお知らせ（更新）", Body: "受付で預かっています", Version: p.Version}, satoActor)
	if err != nil || !upd.Pending {
		t.Fatalf("公開後の変更: %+v %v", upd, err)
	}
	if _, err := svc.Get(ctx, tanaka, mine.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatal("承認前の変更がほかの人に見えています")
	}
	// ほかの人の投稿は変更・削除できない
	if err := svc.Delete(ctx, tanaka, all.ID, biz.Actor{UserID: tanakaID}); !biz.IsCode(err, board.CodeNotEditable) {
		t.Fatalf("ほかの人の投稿を削除できました: %v", err)
	}
}
