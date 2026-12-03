package main

import (
	"context"
	"strings"
	"testing"

	"gyomu/app/internal/backup"
	"gyomu/app/internal/notify"
	"gyomu/app/internal/testfixture"
	"gyomu/app/internal/timeutil"
)

// 外付けの媒体が外れたまま自動のバックアップが毎日失敗しても、管理者へのお知らせは、読むまで 1 つだけ（重ねない）。
// 読んだあとにまた失敗したら、もう一度知らせる。容量不足などほかの失敗は、これまでどおり毎回知らせる。
// つなぎ直して作り直せたら、そのことを知らせる。
func TestDisconnectedBackupNotifiesAdminsOnceUntilRead(t *testing.T) {
	ctx := context.Background()
	db := testfixture.NewDB(t)
	admin := testfixture.User(t, db, "admin1", "管理者", 0, "admin")
	count := func(kind string) int {
		t.Helper()
		var n int
		if err := db.Read().QueryRowContext(ctx, `
            SELECT COUNT(*) FROM notification n JOIN notification_recipient nr ON nr.notification_id = n.id
            WHERE nr.user_id = ? AND n.kind = ?`, admin, kind).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	latest := func(kind string) (title, body string) {
		t.Helper()
		if err := db.Read().QueryRowContext(ctx, `SELECT title, body FROM notification WHERE kind = ? ORDER BY id DESC LIMIT 1`, kind).
			Scan(&title, &body); err != nil {
			t.Fatal(err)
		}
		return title, body
	}

	missing := &backup.Error{Kind: backup.KindMissing, Message: "保存先が見つかりません（外付けの媒体が外れているか、ドライブの文字が変わった可能性があります）。",
		Remedy: "媒体をつなぎ直してから、もう一度お試しください。"}
	for i := 0; i < 3; i++ {
		notifyBackupResult(ctx, db, nil, missing)
	}
	if n := count(notify.KindBackupFailed); n != 1 {
		t.Fatalf("外れたまま 3 回失敗したときのお知らせ: %d 件（1 件のはず）", n)
	}
	if title, body := latest(notify.KindBackupFailed); !strings.Contains(title, "つながっていない") || !strings.Contains(body, "業務はそのまま") ||
		!strings.Contains(body, "自動で作り直します") {
		t.Errorf("お知らせの文: %s / %s", title, body)
	}

	// 読んだあとに、また失敗したら、もう一度知らせる
	if _, err := db.Write().ExecContext(ctx, `UPDATE notification_recipient SET read_at = ? WHERE user_id = ?`, timeutil.NowString(), admin); err != nil {
		t.Fatal(err)
	}
	notifyBackupResult(ctx, db, nil, missing)
	if n := count(notify.KindBackupFailed); n != 2 {
		t.Errorf("読んだあとの失敗: %d 件（2 件のはず）", n)
	}

	// ほかの失敗（容量不足）は、毎回知らせる
	noSpace := &backup.Error{Kind: backup.KindNoSpace, Message: "保存先に書き込むための空き容量が足りません。", Remedy: "空きを増やしてください。"}
	notifyBackupResult(ctx, db, nil, noSpace)
	notifyBackupResult(ctx, db, nil, noSpace)
	if n := count(notify.KindBackupFailed); n != 4 {
		t.Errorf("容量不足の失敗: %d 件（4 件のはず）", n)
	}

	// つなぎ直して作り直せた
	notifyBackupOutcome(ctx, db, &backup.Archive{Name: "backup-20260915-220000.gen", SizeBytes: 1 << 20}, nil, true)
	if n := count(notify.KindBackupSucceeded); n != 1 {
		t.Fatalf("作り直せたお知らせ: %d 件", n)
	}
	if title, _ := latest(notify.KindBackupSucceeded); !strings.Contains(title, "作り直しました") {
		t.Errorf("作り直せたお知らせの件名: %s", title)
	}
}
