package deadline_test

import (
	"testing"

	"gyomu/app/internal/claim"
	"gyomu/app/internal/deadline"
)

// **同じ期限を、同じ人へ二度知らせない。**
//
// 期限の知らせは「担当の人へ」と「管理者へ」の 2 つの宛先を持つ。
// 担当の人が管理者を兼ねているとき（小さな会社では珍しくない）、
// 1 つの期限で 2 通届いてしまわないことを確かめる。
func TestSamePersonGetsOneNoticePerDeadline(t *testing.T) {
	e := newDEnv(t)

	// 佐藤さんに管理者の役割も持たせる（担当者かつ管理者）
	if _, err := e.db.Write().ExecContext(e.ctx, `
        INSERT INTO user_role (user_id, role_id) SELECT ?, id FROM role WHERE code = 'admin'`,
		e.satoID); err != nil {
		t.Fatal(err)
	}

	// 佐藤さんが担当のクレーム（対応期限は 2 日後）
	if _, err := e.clm.Save(e.ctx, claim.Input{
		Title: "重複して知らせないことの確認", ReceivedOn: "2026-09-10",
		AssigneeEmployeeID: &e.satoEmp, ResponseDueOn: "2026-09-12",
	}, e.admin); err != nil {
		t.Fatal(err)
	}

	if r := e.scan(); r.Created != 1 || r.Notified != 1 {
		t.Fatalf("初回の見回り: %+v", r)
	}
	// 知らせそのものが 1 件（担当者あてと管理者あてで 2 件作らない）
	var made int
	if err := e.db.Read().QueryRowContext(e.ctx,
		`SELECT COUNT(*) FROM notification WHERE kind = ?`, deadline.KindDeadline).Scan(&made); err != nil {
		t.Fatal(err)
	}
	if made != 1 {
		t.Fatalf("作られた知らせ = %d 件（1 件のはず）", made)
	}
	// **佐藤さんに届くのは 1 通。**担当者としても管理者としても宛先になるが、重ねない
	if n := e.notices(e.satoID); n != 1 {
		t.Fatalf("担当者かつ管理者の人への通知 = %d 通（**1 通のはず**）", n)
	}
	if n := e.notices(e.adminID); n != 1 {
		t.Fatalf("ほかの管理者への通知 = %d 通（1 通のはず）", n)
	}

	// 同じ日に見回り直しても増えない
	if r := e.scan(); r.Notified != 0 {
		t.Fatalf("同じ日の 2 回目: %+v", r)
	}
	if n := e.notices(e.satoID); n != 1 {
		t.Fatalf("2 回目の見回りのあと = %d 通（1 通のままのはず）", n)
	}

	// 知らせ直す日が来たら、もう一度だけ（クレームは毎日知らせ直す決まり）
	e.at("2026-09-11 08:00")
	if r := e.scan(); r.Notified != 1 {
		t.Fatalf("翌日の見回り: %+v", r)
	}
	if n := e.notices(e.satoID); n != 2 {
		t.Fatalf("翌日までの通知 = %d 通（2 通のはず。1 日 1 通）", n)
	}
}
