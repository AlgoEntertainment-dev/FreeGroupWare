package auth_test

// ログインが続けられる上限。
//
// 使うたびに期限を延ばす作りなので、上限が無いと、盗まれた Cookie を使い続けるかぎり
// いつまでもログインしたままになる。最初にログインしてからの
// 上限（既定 30 日）を置き、そこを過ぎたらログインし直す。

import (
	"context"
	"errors"
	"testing"
	"time"

	"gyomu/app/internal/auth"
	"gyomu/app/internal/store"
	"gyomu/app/internal/testfixture"
	"gyomu/app/internal/timeutil"
)

// ageSession は、そのログインを「d だけ前に始まり、d だけ前に使われた」ことにする（時間を進める代わり）。
func ageSession(t *testing.T, db *store.DB, userID int64, d time.Duration) {
	t.Helper()
	at := timeutil.Format(timeutil.Now().Add(-d))
	if _, err := db.Write().Exec(
		`UPDATE user_session SET created_at = ?, last_seen_at = ? WHERE user_id = ?`, at, at, userID); err != nil {
		t.Fatal(err)
	}
}

func TestSessionStopsAtTheMaximumLifetime(t *testing.T) {
	ctx := context.Background()
	db := testfixture.NewDB(t)
	userID := testfixture.User(t, db, "staff", "担当 太郎", 0, "employee")

	// 放置の期限は 1 時間。上限は試験のために 2 時間にする（30 日ぶん時間を進めなくてよいように）
	sessions := auth.NewSessionManager(db, time.Hour)
	sessions.SetMaxLifetime(2 * time.Hour)

	token, err := sessions.Create(ctx, db.Write(), userID, "127.0.0.1", "test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sessions.Lookup(ctx, token); err != nil {
		t.Fatalf("作った直後に使えません: %v", err)
	}

	// 上限まで 10 分。使い続けても、期限は上限を越えて延びない
	ageSession(t, db, userID, 110*time.Minute)
	info, err := sessions.Lookup(ctx, token)
	if err != nil {
		t.Fatalf("上限の前なのに切れました: %v", err)
	}
	if got := info.ExpiresAt.Sub(info.CreatedAt); got > 2*time.Hour+time.Minute {
		t.Errorf("上限を越えて期限を延ばしました: 続けられる長さ %v（2 時間まで）", got)
	}

	// 上限を過ぎたら、使っていても入れない
	ageSession(t, db, userID, 2*time.Hour+time.Minute)
	if _, err := sessions.Lookup(ctx, token); !errors.Is(err, auth.ErrNoSession) {
		t.Errorf("上限を過ぎても入れます: %v", err)
	}
	// 記録の上でも切ってある（もう一度確かめても入れない・一覧にも出ない）
	if _, err := sessions.Lookup(ctx, token); !errors.Is(err, auth.ErrNoSession) {
		t.Errorf("上限を過ぎたログインが残っています: %v", err)
	}
	rows, err := sessions.ListForUser(ctx, userID, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 0 {
		t.Errorf("上限を過ぎたログインが「ログイン中の端末」に出ます: %+v", rows)
	}
}

func TestMaximumLifetimeIsThirtyDaysByDefault(t *testing.T) {
	if auth.MaxSessionLifetime != 30*24*time.Hour {
		t.Errorf("ログインを続けられる上限が変わっています: %v", auth.MaxSessionLifetime)
	}
	// 放置の期限をそれより長く設定したときは、そちらに合わせる（設定を無視して短くしない）
	db := testfixture.NewDB(t)
	userID := testfixture.User(t, db, "staff", "担当 太郎", 0, "employee")
	sessions := auth.NewSessionManager(db, 60*24*time.Hour)
	token, err := sessions.Create(context.Background(), db.Write(), userID, "127.0.0.1", "test")
	if err != nil {
		t.Fatal(err)
	}
	ageSession(t, db, userID, 40*24*time.Hour)
	if _, err := sessions.Lookup(context.Background(), token); err != nil {
		t.Errorf("放置の期限の設定（60 日）より短く切っています: %v", err)
	}
}
