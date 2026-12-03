package store

import (
	"context"
	"testing"
)

// マイグレーション 0087 は、社内メールの種類（mail_message.kind）に「転送」を足すために mail_message を作り直す。
// mail_message は mail_recipient・mail_box・mail_attachment から ON DELETE CASCADE で参照されているため、
// 作り直しで子の行まで消えないこと（退避して戻すこと）と、送ったメールを守る決まり（trigger）が残ることを確かめる。
func TestMigration0087KeepsMailRowsAndRules(t *testing.T) {
	ctx := context.Background()
	db := OpenTemp(t)
	if _, err := db.migrate(ctx, 86); err != nil {
		t.Fatal(err)
	}
	const now = "2026-09-01T00:00:00Z"
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.Write().ExecContext(ctx, q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	// 送ったメール 1 通（宛先 2 人・添付 1 件・箱の行 3 つ）と、下書き 1 通（返信）。送信の API と同じ順で入れる
	exec(`INSERT INTO mail_message (id, sender_id, status, kind, subject, body, thread_id, created_at, updated_at)
          VALUES (10, 1, 'draft', 'new', '送った件名', '本文です', 10, ?, ?)`, now, now)
	exec(`INSERT INTO mail_recipient (message_id, user_id, sort_order) VALUES (10, 2, 0), (10, 3, 1)`)
	exec(`INSERT INTO mail_attachment (id, message_id, file_name, ext, format, content_type, size_bytes, sha256,
              stored_name, scan_id, added_by, created_at)
          VALUES (7, 10, '資料.pdf', '.pdf', 'pdf', 'application/pdf', 123, 'aa', '202609/abc.pdf', NULL, 1, ?)`, now)
	exec(`UPDATE mail_message SET status = 'sent', sent_at = ?, recipient_count = 2, attachment_count = 1, attachment_bytes = 123
          WHERE id = 10`, now)
	exec(`INSERT INTO mail_box (message_id, user_id, role, sent_at, is_unread, first_read_at)
          VALUES (10, 1, 'sender', ?, 0, NULL), (10, 2, 'recipient', ?, 0, ?), (10, 3, 'recipient', ?, 1, NULL)`, now, now, now, now)
	exec(`INSERT INTO mail_message (id, sender_id, status, kind, subject, body, thread_id, parent_id, to_all, created_at, updated_at)
          VALUES (11, 2, 'draft', 'reply', 'Re: 送った件名', '', 10, 10, 0, ?, ?)`, now, now)

	res, err := db.Migrate(ctx)
	if err != nil {
		t.Fatalf("0087 を当てられません: %v", err)
	}
	if res.ToVersion < 87 {
		t.Fatalf("0087 まで進んでいません: %+v", res)
	}

	count := func(q string, args ...any) int {
		t.Helper()
		var n int
		if err := db.Read().QueryRowContext(ctx, q, args...).Scan(&n); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		return n
	}
	// 1) メール・宛先・箱・添付の行が、そのまま残っている
	if n := count(`SELECT COUNT(*) FROM mail_message`); n != 2 {
		t.Errorf("メールの数 = %d（2 のはず）", n)
	}
	if n := count(`SELECT COUNT(*) FROM mail_recipient WHERE message_id = 10`); n != 2 {
		t.Errorf("宛先の数 = %d（2 のはず）", n)
	}
	if n := count(`SELECT COUNT(*) FROM mail_box WHERE message_id = 10`); n != 3 {
		t.Errorf("箱の行の数 = %d（3 のはず）", n)
	}
	if n := count(`SELECT COUNT(*) FROM mail_attachment WHERE message_id = 10 AND stored_name = '202609/abc.pdf'`); n != 1 {
		t.Errorf("添付の数 = %d（1 のはず）", n)
	}
	var subject, kind string
	var parent, thread int64
	if err := db.Read().QueryRowContext(ctx,
		`SELECT subject, kind, COALESCE(parent_id, 0), COALESCE(thread_id, 0) FROM mail_message WHERE id = 11`).
		Scan(&subject, &kind, &parent, &thread); err != nil {
		t.Fatal(err)
	}
	if subject != "Re: 送った件名" || kind != "reply" || parent != 10 || thread != 10 {
		t.Errorf("下書きの中身が変わりました: %q %q parent=%d thread=%d", subject, kind, parent, thread)
	}
	// 初回既読日時も残る（箱の行の trigger は、一度入れた値を変えさせない）
	if n := count(`SELECT COUNT(*) FROM mail_box WHERE message_id = 10 AND user_id = 2 AND first_read_at IS NOT NULL`); n != 1 {
		t.Error("初回既読日時が残っていません")
	}

	// 2) 「転送」を入れられる（CHECK が広がった）
	if _, err := db.Write().ExecContext(ctx,
		`INSERT INTO mail_message (id, sender_id, status, kind, subject, body, parent_id, thread_id, created_at, updated_at)
         VALUES (12, 3, 'draft', 'forward', 'Fw: 送った件名', '', 10, 10, ?, ?)`, now, now); err != nil {
		t.Fatalf("転送の下書きを入れられません: %v", err)
	}
	if _, err := db.Write().ExecContext(ctx,
		`INSERT INTO mail_message (sender_id, status, kind, subject, body, created_at, updated_at)
         VALUES (3, 'draft', 'unknown_kind', 'x', '', ?, ?)`, now, now); err == nil {
		t.Error("知らない種類を入れられました（CHECK が効いていません）")
	}

	// 3) 送ったメールを守る決まり（trigger）が残っている
	for name, q := range map[string]string{
		"件名を変える": `UPDATE mail_message SET subject = '書き換えた' WHERE id = 10`,
		"メールを消す": `DELETE FROM mail_message WHERE id = 10`,
		"宛先を足す":  `INSERT INTO mail_recipient (message_id, user_id, sort_order) VALUES (10, 9, 9)`,
		"宛先を消す":  `DELETE FROM mail_recipient WHERE message_id = 10`,
		"添付を足す": `INSERT INTO mail_attachment (message_id, file_name, ext, content_type, size_bytes, sha256, stored_name, added_by, created_at)
                     VALUES (10, 'x.pdf', '.pdf', 'application/pdf', 1, 'x', 'x/y.pdf', 1, 'now')`,
		"添付を消す":      `DELETE FROM mail_attachment WHERE message_id = 10`,
		"初回既読日時を変える": `UPDATE mail_box SET first_read_at = '2026-01-01T00:00:00Z' WHERE message_id = 10 AND user_id = 2`,
	} {
		if _, err := db.Write().ExecContext(ctx, q); err == nil {
			t.Errorf("%s: 変えられてしまいました", name)
		}
	}

	// 4) 整合性と外部キーに問題がない
	var ic string
	if err := db.Read().QueryRowContext(ctx, `PRAGMA integrity_check`).Scan(&ic); err != nil || ic != "ok" {
		t.Errorf("整合性の確かめに通りません: %q %v", ic, err)
	}
	rows, err := db.Read().QueryContext(ctx, `PRAGMA foreign_key_check`)
	if err != nil {
		t.Fatal(err)
	}
	bad := 0
	for rows.Next() {
		bad++
	}
	_ = rows.Close()
	if bad > 0 {
		t.Errorf("外部キーの食い違いが %d 件あります", bad)
	}
}
