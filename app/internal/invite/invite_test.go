package invite_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"gyomu/app/internal/invite"
	"gyomu/app/internal/testfixture"
)

var now = time.Date(2026, 9, 28, 3, 0, 0, 0, time.UTC)

func TestTokenIsRandomAndOnlyItsHashIsStored(t *testing.T) {
	ctx := context.Background()
	db := testfixture.NewDB(t)
	admin := testfixture.User(t, db, "inviter", "招待する人", 0, "admin")

	a, err := invite.Create(ctx, db.Write(), invite.New{Email: "a@example.jp", Roles: []string{"employee"}, Hours: 72, CreatedBy: admin}, now)
	if err != nil {
		t.Fatal(err)
	}
	b, err := invite.Create(ctx, db.Write(), invite.New{Email: "b@example.jp", Roles: []string{"employee"}, Hours: 72, CreatedBy: admin}, now)
	if err != nil {
		t.Fatal(err)
	}
	if a.Token == b.Token || !invite.WellFormed(a.Token) || !invite.WellFormed(b.Token) {
		t.Fatalf("合言葉が乱数の形になっていません: %q %q", a.Token, b.Token)
	}
	if want := now.Add(72 * time.Hour).Format(time.RFC3339); a.ExpiresAt != want {
		t.Errorf("期限が %s です（%s のはず）", a.ExpiresAt, want)
	}

	// DB のどの列にも、合言葉そのものは入っていない（ハッシュだけ）
	rows, err := db.Read().QueryContext(ctx, `SELECT token_hash, email, roles_json, expires_at, created_at FROM user_invitation`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var hash, email, roles, exp, created string
		if err := rows.Scan(&hash, &email, &roles, &exp, &created); err != nil {
			t.Fatal(err)
		}
		for _, v := range []string{hash, email, roles, exp, created} {
			if strings.Contains(v, a.Token) || strings.Contains(v, b.Token) {
				t.Fatalf("合言葉そのものが DB に入っています: %q", v)
			}
		}
		if hash != invite.HashToken(a.Token) && hash != invite.HashToken(b.Token) {
			t.Errorf("ハッシュが合言葉のハッシュではありません: %q", hash)
		}
	}
}

func TestStateUsedExpiredRevoked(t *testing.T) {
	ctx := context.Background()
	db := testfixture.NewDB(t)
	admin := testfixture.User(t, db, "inviter", "招待する人", 0, "admin")
	joined := testfixture.User(t, db, "joined", "参加した人", 0, "employee")

	mk := func(hours int) invite.Created {
		c, err := invite.Create(ctx, db.Write(), invite.New{Email: "x@example.jp", Roles: []string{"employee"}, Hours: hours, CreatedBy: admin}, now)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}

	// 1 回だけ使える
	c := mk(24)
	inv, err := invite.FindByToken(ctx, db.Read(), c.Token)
	if err != nil || inv.Usable(now) != nil {
		t.Fatalf("作った招待を使えません: %v %v", err, inv.Usable(now))
	}
	if err := invite.MarkUsed(ctx, db.Write(), inv.ID, joined, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := invite.MarkUsed(ctx, db.Write(), inv.ID, joined, now.Add(2*time.Hour)); !errors.Is(err, invite.ErrUsed) {
		t.Errorf("2 回目の使用が %v でした（ErrUsed のはず）", err)
	}
	inv, _ = invite.FindByToken(ctx, db.Read(), c.Token)
	if inv.State(now.Add(3*time.Hour)) != invite.StateUsed {
		t.Errorf("使った招待の状態が %s です", inv.State(now.Add(3*time.Hour)))
	}

	// 期限切れは使えない（期限ちょうども使えない）
	c = mk(24)
	inv, _ = invite.FindByToken(ctx, db.Read(), c.Token)
	if err := invite.MarkUsed(ctx, db.Write(), inv.ID, joined, now.Add(24*time.Hour)); !errors.Is(err, invite.ErrExpired) {
		t.Errorf("期限切れの使用が %v でした（ErrExpired のはず）", err)
	}
	if !errors.Is(inv.Usable(now.Add(24*time.Hour)), invite.ErrExpired) {
		t.Error("期限ちょうどの招待を使えるとしています")
	}

	// 取り消した招待は使えず、もう一度取り消すと ErrRevoked
	c = mk(168)
	inv, _ = invite.FindByToken(ctx, db.Read(), c.Token)
	if err := invite.Revoke(ctx, db.Write(), inv.ID, admin, now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := invite.MarkUsed(ctx, db.Write(), inv.ID, joined, now.Add(2*time.Minute)); !errors.Is(err, invite.ErrRevoked) {
		t.Errorf("取り消した招待の使用が %v でした（ErrRevoked のはず）", err)
	}
	if err := invite.Revoke(ctx, db.Write(), inv.ID, admin, now.Add(3*time.Minute)); !errors.Is(err, invite.ErrRevoked) {
		t.Errorf("2 回目の取り消しが %v でした", err)
	}

	// 使った招待は取り消せない
	used, _ := invite.FindByToken(ctx, db.Read(), mk(72).Token)
	if err := invite.MarkUsed(ctx, db.Write(), used.ID, joined, now); err != nil {
		t.Fatal(err)
	}
	if err := invite.Revoke(ctx, db.Write(), used.ID, admin, now); !errors.Is(err, invite.ErrUsed) {
		t.Errorf("使った招待の取り消しが %v でした（ErrUsed のはず）", err)
	}

	// 未使用の一覧には、使った・取り消した招待は出ない
	list, err := invite.ListUnused(ctx, db.Read())
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 {
		t.Fatalf("未使用の一覧が %d 件です（期限切れの 1 件のはず）", len(list))
	}
	if list[0].State(now.Add(48*time.Hour)) != invite.StateExpired {
		t.Errorf("一覧の招待の状態が %s です", list[0].State(now.Add(48*time.Hour)))
	}
}

func TestFindByTokenRefusesWrongShapes(t *testing.T) {
	ctx := context.Background()
	db := testfixture.NewDB(t)
	for _, tok := range []string{"", "short", strings.Repeat("a", 44), strings.Repeat("あ", 43), "../../etc/passwd"} {
		if _, err := invite.FindByToken(ctx, db.Read(), tok); !errors.Is(err, invite.ErrNotFound) {
			t.Errorf("%q: %v（ErrNotFound のはず）", tok, err)
		}
	}
	if _, err := invite.FindByToken(ctx, db.Read(), strings.Repeat("A", 43)); !errors.Is(err, invite.ErrNotFound) {
		t.Errorf("無い合言葉: %v", err)
	}
}

func TestHoursAndDefaultSetting(t *testing.T) {
	ctx := context.Background()
	db := testfixture.NewDB(t)
	for _, h := range []int{24, 72, 168} {
		if !invite.ValidHours(h) {
			t.Errorf("%d 時間を選べません", h)
		}
	}
	for _, h := range []int{0, 1, 23, 169, 720} {
		if invite.ValidHours(h) {
			t.Errorf("%d 時間を選べてしまいます（24 時間〜7 日の範囲の外）", h)
		}
	}
	if got, _ := invite.DefaultHoursSetting(ctx, db.Read()); got != invite.DefaultHours {
		t.Errorf("既定が %d です（%d のはず）", got, invite.DefaultHours)
	}
	if err := invite.SaveDefaultHours(ctx, db.Write(), 168, 1, now); err != nil {
		t.Fatal(err)
	}
	if got, _ := invite.DefaultHoursSetting(ctx, db.Read()); got != 168 {
		t.Errorf("既定を 7 日にしたのに %d です", got)
	}
	if err := invite.SaveDefaultHours(ctx, db.Write(), 500, 1, now); err == nil {
		t.Error("選べない長さを既定にできてしまいます")
	}
	if got := invite.HoursLabel(72); got != "3 日" {
		t.Errorf("72 時間の言葉が %q です", got)
	}
	if got := invite.HoursLabel(24); got != "24 時間" {
		t.Errorf("24 時間の言葉が %q です", got)
	}
}

func TestNormalizeEmail(t *testing.T) {
	ok := map[string]string{" yamada@example.jp ": "yamada@example.jp", "a.b+c@sub.example.co.jp": "a.b+c@sub.example.co.jp"}
	for in, want := range ok {
		if got, err := invite.NormalizeEmail(in); err != nil || got != want {
			t.Errorf("%q: %q %v", in, got, err)
		}
	}
	for _, bad := range []string{"", "yamada", "yamada@localhost", "a@b.jp, c@d.jp", "山田 <a@b.jp>", "a@b.jp\r\nBcc: x@y.jp"} {
		if _, err := invite.NormalizeEmail(bad); err == nil {
			t.Errorf("%q を受け付けてしまいます", bad)
		}
	}
}
