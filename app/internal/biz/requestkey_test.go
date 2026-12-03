package biz_test

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"gyomu/app/internal/biz"
	"gyomu/app/internal/testfixture"
	"gyomu/app/internal/timeutil"
)

// 送信の識別子は、送った人のもの。ほかの人・別の種類の操作には使えない。
func TestRequestKeyBelongsToTheSender(t *testing.T) {
	db := testfixture.NewDB(t)
	ctx, mark := biz.WithReplayMark(context.Background())
	if err := db.Tx(ctx, func(tx *sql.Tx) error {
		return biz.SaveRequestKey(ctx, tx, "owner-key-000001", "vehicle", 42, 7)
	}); err != nil {
		t.Fatal(err)
	}
	if mark.Replayed() {
		t.Fatal("控えただけで押し直しの印が付きました")
	}
	lookup := func(key, typ string, actor int64) (int64, bool, error) {
		var (
			id    int64
			found bool
		)
		err := db.Tx(ctx, func(tx *sql.Tx) error {
			var err error
			id, found, err = biz.LookupRequestKey(ctx, tx, key, typ, actor)
			return err
		})
		return id, found, err
	}

	if id, found, err := lookup("owner-key-000001", "vehicle", 7); err != nil || !found || id != 42 || !mark.Replayed() {
		t.Errorf("同じ人の同じ識別子: id=%d found=%v err=%v replay=%v", id, found, err, mark.Replayed())
	}
	if _, found, err := lookup("owner-key-000001", "vehicle", 8); !biz.IsCode(err, biz.CodeKeyOtherUser) || found {
		t.Errorf("ほかの人の識別子を断りません: found=%v err=%v", found, err)
	}
	if _, _, err := lookup("owner-key-000001", "room", 7); !biz.IsCode(err, biz.CodeKeyReused) {
		t.Errorf("別の種類の操作に使われた識別子を断りません: %v", err)
	}
	if _, found, err := lookup("", "vehicle", 7); err != nil || found {
		t.Errorf("識別子なし（古い画面）は確かめずに通すはず: found=%v err=%v", found, err)
	}
	if _, _, err := lookup("bad key!", "vehicle", 7); err == nil {
		t.Error("形の違う識別子を受け付けました")
	}

	// 状態を変える操作の識別子は、対象まで同じときだけ「済んでいる」
	if err := db.Tx(ctx, func(tx *sql.Tx) error {
		return biz.SaveRequestKey(ctx, tx, "action-key-000001", "invoice_issue", 5, 7)
	}); err != nil {
		t.Fatal(err)
	}
	if found, err := biz.LookupActionKey(ctx, db.Read(), "action-key-000001", "invoice_issue", 5, 7); err != nil || !found {
		t.Errorf("同じ操作・同じ対象: found=%v err=%v", found, err)
	}
	if _, err := biz.LookupActionKey(ctx, db.Read(), "action-key-000001", "invoice_issue", 6, 7); !biz.IsCode(err, biz.CodeKeyReused) {
		t.Errorf("別の対象に使われた識別子を断りません: %v", err)
	}
}

// 控えは 30 日で片付ける（それより新しい控えは残す）。
func TestPurgeRequestKeysKeepsRecentOnes(t *testing.T) {
	db := testfixture.NewDB(t)
	ctx := context.Background()
	now := time.Date(2026, 9, 13, 3, 0, 0, 0, time.UTC)
	for key, age := range map[string]time.Duration{
		"old-key-00000001":   biz.RequestKeyRetention + time.Hour,
		"recent-key-0000001": biz.RequestKeyRetention - time.Hour,
		"today-key-00000001": time.Minute,
	} {
		if _, err := db.Write().ExecContext(ctx, `INSERT INTO request_key (key, resource_type, resource_id, created_by, created_at)
            VALUES (?, 'vehicle', 1, 1, ?)`, key, timeutil.Format(now.Add(-age))); err != nil {
			t.Fatal(err)
		}
	}
	n, err := biz.PurgeRequestKeys(ctx, db.Write(), now)
	if err != nil || n != 1 {
		t.Fatalf("片付けた数 %d（1 のはず）: %v", n, err)
	}
	var left int
	if err := db.Read().QueryRowContext(ctx, `SELECT COUNT(*) FROM request_key WHERE key IN ('recent-key-0000001', 'today-key-00000001')`).Scan(&left); err != nil || left != 2 {
		t.Errorf("30 日より新しい控えが残っていません: %d %v", left, err)
	}
}
