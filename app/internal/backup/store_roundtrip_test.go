package backup_test

// 世代からの復元で、すべてが元に戻ること: 表ごとの件数・ファイルの SHA-256・添付の過去の版・共有資料のすべての版・
// 社内メールの宛先と既読・予定の参加者と代理・ごみ箱・権限（役割・人ごとの権限）。復元のあとは、検索の索引を作り直す
// （索引は業務データの場所の search にあり、バックアップに入れない。戻した DB に合わせて作り直す）。

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"gyomu/app/internal/backup"
	"gyomu/app/internal/modules"
	"gyomu/app/internal/search"
	"gyomu/app/internal/store"
	"gyomu/app/internal/testfixture"
	"gyomu/app/internal/timeutil"
)

// dumpRows は、問い合わせの結果を 1 つの文字列にする（行どうしを比べる）。
func dumpRows(t *testing.T, db *store.DB, q string) string {
	t.Helper()
	rows, err := db.Read().QueryContext(context.Background(), q)
	if err != nil {
		t.Fatalf("%s: %v", q, err)
	}
	defer func() { _ = rows.Close() }()
	cols, err := rows.Columns()
	if err != nil {
		t.Fatal(err)
	}
	vals, ptrs := make([]any, len(cols)), make([]any, len(cols))
	for i := range vals {
		ptrs[i] = &vals[i]
	}
	var b strings.Builder
	for rows.Next() {
		if err := rows.Scan(ptrs...); err != nil {
			t.Fatal(err)
		}
		for i, v := range vals {
			if i > 0 {
				b.WriteString("|")
			}
			if raw, ok := v.([]byte); ok {
				v = string(raw)
			}
			fmt.Fprintf(&b, "%v", v)
		}
		b.WriteString("\n")
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

var roundTripQueries = map[string]string{
	"社内メールの箱（既読・未読）": `SELECT message_id, user_id, role, is_unread, COALESCE(first_read_at, ''), COALESCE(trashed_at, '') FROM mail_box ORDER BY message_id, user_id`,
	"社内メールの宛先":       `SELECT message_id, user_id, sort_order FROM mail_recipient ORDER BY message_id, user_id`,
	"社内メールの添付":       `SELECT message_id, stored_name, sha256 FROM mail_attachment ORDER BY id`,
	"社内メール":          `SELECT id, sender_id, status, subject, recipient_count, attachment_count FROM mail_message ORDER BY id`,
	"予定の参加者":         `SELECT event_id, employee_id FROM schedule_attendee ORDER BY event_id, employee_id`,
	"予定の代理":          `SELECT owner_user_id, delegate_user_id, level, include_private FROM schedule_delegation ORDER BY id`,
	"ごみ箱":            `SELECT kind, record_id, state, label FROM trash_item ORDER BY id`,
	"人ごとの権限":         `SELECT user_id, permission, scope, source FROM user_permission ORDER BY user_id, permission`,
	"役割":             `SELECT user_id, role_id FROM user_role ORDER BY user_id, role_id`,
	"利用者":            `SELECT id, login_id, access_mode, password_hash FROM app_user ORDER BY id`,
	"添付（過去の版を含む）":    `SELECT owner_type, owner_id, stored_name, sha256, COALESCE(deleted_at, '') FROM attachment ORDER BY id`,
	"共有資料の版":         `SELECT document_id, version_no, stored_name, sha256 FROM document_version ORDER BY document_id, version_no`,
	"お客様":            `SELECT code, name FROM customer ORDER BY id`,
}

func TestStoreRoundTripRestoresEverything(t *testing.T) {
	ctx := context.Background()
	s := newStoreEnv(t)
	if err := modules.Sync(ctx, s.db); err != nil {
		t.Fatal(err)
	}
	now := timeutil.NowString()
	exec := func(q string, args ...any) int64 {
		t.Helper()
		res, err := s.db.Write().ExecContext(ctx, q, args...)
		if err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		id, _ := res.LastInsertId()
		return id
	}
	put := func(dir, rel string, body []byte) string {
		s.write(dir, rel, string(body))
		return shaOf(body)
	}

	// ---- 業務のデータ
	dept := testfixture.Department(t, s.db, "D01", "営業部", 0)
	e1 := testfixture.Employee(t, s.db, "E001", "山田", "太郎", dept)
	e2 := testfixture.Employee(t, s.db, "E002", "佐藤", "花子", dept)
	e3 := testfixture.Employee(t, s.db, "E003", "鈴木", "一郎", dept)
	u1 := testfixture.User(t, s.db, "admin", "管理者", e1, "admin")
	u2 := testfixture.User(t, s.db, "sato", "佐藤", e2, "employee")
	u3 := testfixture.User(t, s.db, "suzuki", "鈴木", e3, "employee")
	// 人ごとに決めた権限
	exec(`UPDATE app_user SET access_mode = 'individual' WHERE id = ?`, u3)
	exec(`INSERT INTO user_permission (user_id, permission, scope, source) VALUES (?, 'core.dashboard:read', 'self', 'basic'), (?, 'customer.customer:read', 'all', 'chosen')`, u3, u3)
	for i, name := range []string{"丸山商店", "北斗工業"} {
		exec(`INSERT INTO customer (code, name, created_at, updated_at) VALUES (?, ?, ?, ?)`, fmt.Sprintf("C%03d", i+1), name, now, now)
	}
	// 添付（差し替える前の版は、消した印を付けてファイルは残す）
	v1, v2 := randomBytes(t, 20<<10), randomBytes(t, 20<<10)
	sum1, sum2 := put(s.attachDir, "202609/att-v1.pdf", v1), put(s.attachDir, "202609/att-v2.pdf", v2)
	exec(`INSERT INTO attachment (owner_type, owner_id, original_name, stored_name, ext, size_bytes, content_type, sha256, uploaded_by, uploaded_at, deleted_at)
        VALUES ('customer', 1, '契約書.pdf', '202609/att-v1.pdf', 'pdf', ?, 'application/pdf', ?, ?, ?, ?),
               ('customer', 1, '契約書.pdf', '202609/att-v2.pdf', 'pdf', ?, 'application/pdf', ?, ?, ?, NULL)`, len(v1), sum1, u1, now, now, len(v2), sum2, u1, now)
	// 共有資料（3 つの版）
	docID := exec(`INSERT INTO document (title, target_all, current_version, created_at, updated_at) VALUES ('作業の手順書', 1, 3, ?, ?)`, now, now)
	for v := 1; v <= 3; v++ {
		body := []byte(fmt.Sprintf("%%PDF 手順書 第 %d 版 ", v) + strings.Repeat("手順", 500))
		stored := fmt.Sprintf("202609/doc-%d.pdf", v)
		exec(`INSERT INTO document_version (document_id, version_no, original_name, stored_name, ext, format, content_type, size_bytes, sha256, created_at)
            VALUES (?, ?, '手順書.pdf', ?, 'pdf', 'pdf', 'application/pdf', ?, ?, ?)`, docID, v, stored, len(body), put(s.sharedDir, stored, body), now)
	}
	// 社内メール（宛先 2 人・添付 1 つ。1 人は未読、1 人は既読）
	msgID := exec(`INSERT INTO mail_message (sender_id, subject, body, created_at, updated_at) VALUES (?, '見積の件', '添付をご確認ください', ?, ?)`, u1, now, now)
	exec(`UPDATE mail_message SET thread_id = ? WHERE id = ?`, msgID, msgID)
	exec(`INSERT INTO mail_recipient (message_id, user_id, sort_order) VALUES (?, ?, 0), (?, ?, 1)`, msgID, u2, msgID, u3)
	mbody := randomBytes(t, 16<<10)
	mstored := "202609/0123456789abcdef0123456789abcdef.pdf"
	exec(`INSERT INTO mail_attachment (message_id, file_name, ext, format, content_type, size_bytes, sha256, stored_name, added_by, created_at)
        VALUES (?, '見積.pdf', 'pdf', 'pdf', 'application/pdf', ?, ?, ?, ?, ?)`, msgID, len(mbody), put(s.mailDir, mstored, mbody), mstored, u1, now)
	exec(`UPDATE mail_message SET status = 'sent', sent_at = ?, recipient_count = 2, attachment_count = 1, attachment_bytes = ? WHERE id = ?`, now, len(mbody), msgID)
	exec(`INSERT INTO mail_box (message_id, user_id, role, sent_at, is_unread, first_read_at)
        VALUES (?, ?, 'sender', ?, 0, NULL), (?, ?, 'recipient', ?, 1, NULL), (?, ?, 'recipient', ?, 0, ?)`,
		msgID, u1, now, msgID, u2, now, msgID, u3, now, now)
	// 予定（参加者 2 人）と代理
	evID := exec(`INSERT INTO schedule_event (title, start_at, end_at, scope, owner_employee_id, created_by, created_at, updated_at)
        VALUES ('打ち合わせ', '2026-09-20T01:00:00Z', '2026-09-20T02:00:00Z', 'personal', ?, ?, ?, ?)`, e1, u1, now, now)
	exec(`INSERT INTO schedule_attendee (event_id, employee_id) VALUES (?, ?), (?, ?)`, evID, e2, evID, e3)
	exec(`INSERT INTO schedule_delegation (owner_user_id, delegate_user_id, level, include_private, created_at, updated_at) VALUES (?, ?, 'edit', 1, ?, ?)`, u1, u2, now, now)
	// ごみ箱
	exec(`INSERT INTO trash_item (kind, record_id, label, origin, deleted_by, deleted_by_name, deleted_at, restore_until)
        VALUES ('customer', 2, '北斗工業', 'お客様の一覧', ?, '管理者', ?, '2026-10-01T00:00:00Z')`, u1, now)

	// 検索の索引（業務データの場所の search。バックアップには入らない）
	indexDir := filepath.Join(s.dataDir, "search")
	status := func(db *store.DB, force string) *search.Status {
		t.Helper()
		sv := search.New(search.Options{DB: db, Dir: indexDir, SyncInitialBuild: true, ForceRebuild: force != "", ForceReason: force})
		defer func() { _ = sv.Close() }()
		st, err := sv.Status(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return st
	}
	customers := func(st *search.Status) int64 {
		for _, k := range st.Kinds {
			if k.Kind == "customer" {
				return k.Documents
			}
		}
		return -1
	}
	if n := customers(status(s.db, "")); n != 2 {
		t.Fatalf("索引のお客様（前提）: %d", n)
	}

	// ---- バックアップのときの状態を控えて、世代を作る
	wantCounts := countAll(t, s.db)
	wantRows := map[string]string{}
	for label, q := range roundTripQueries {
		wantRows[label] = dumpRows(t, s.db, q)
	}
	wantFiles := map[string]map[string]string{"添付": hashTree(t, s.attachDir), "共有資料": hashTree(t, s.sharedDir), "社内メールの添付": hashTree(t, s.mailDir)}
	mgr := s.mgr()
	g := mustCreate(t, mgr, "復元の試験")

	// ---- バックアップのあとに、すべてを変える
	s.nextDay()
	later := timeutil.NowString()
	exec(`UPDATE mail_box SET is_unread = 0, first_read_at = ? WHERE message_id = ? AND user_id = ?`, later, msgID, u2)
	draft := exec(`INSERT INTO mail_message (sender_id, subject, body, created_at, updated_at) VALUES (?, '下書き', '', ?, ?)`, u2, later, later)
	exec(`INSERT INTO mail_recipient (message_id, user_id, sort_order) VALUES (?, ?, 0)`, draft, u1)
	dstored := "202609/fedcba9876543210fedcba9876543210.pdf"
	dbody := randomBytes(t, 8<<10)
	exec(`INSERT INTO mail_attachment (message_id, file_name, ext, format, content_type, size_bytes, sha256, stored_name, added_by, created_at)
        VALUES (?, '下書きの添付.pdf', 'pdf', 'pdf', 'application/pdf', ?, ?, ?, ?, ?)`, draft, len(dbody), put(s.mailDir, dstored, dbody), dstored, u2, later)
	exec(`INSERT INTO user_role (user_id, role_id) SELECT ?, id FROM role WHERE code = 'approver'`, u3)
	exec(`DELETE FROM schedule_attendee WHERE event_id = ? AND employee_id = ?`, evID, e3)
	exec(`DELETE FROM schedule_delegation`)
	exec(`UPDATE trash_item SET state = 'restored', restored_at = ?, restored_by = ?`, later, u1)
	exec(`DELETE FROM user_permission WHERE user_id = ?`, u3)
	exec(`UPDATE app_user SET access_mode = 'role' WHERE id = ?`, u3)
	exec(`UPDATE attachment SET deleted_at = ? WHERE stored_name = '202609/att-v2.pdf'`, later)
	body4 := []byte("%PDF 手順書 第 4 版")
	exec(`INSERT INTO document_version (document_id, version_no, original_name, stored_name, ext, format, content_type, size_bytes, sha256, created_at)
        VALUES (?, 4, '手順書.pdf', '202609/doc-4.pdf', 'pdf', 'pdf', 'application/pdf', ?, ?, ?)`, docID, len(body4), put(s.sharedDir, "202609/doc-4.pdf", body4), later)
	if err := removeFileT(filepath.Join(s.attachDir, "202609", "att-v1.pdf")); err != nil {
		t.Fatal(err)
	}
	put(s.attachDir, "202609/att-v3.pdf", randomBytes(t, 8<<10))
	for i := 3; i <= 5; i++ {
		exec(`INSERT INTO customer (code, name, created_at, updated_at) VALUES (?, ?, ?, ?)`, fmt.Sprintf("C%03d", i), fmt.Sprintf("あとから足したお客様 %d", i), later, later)
	}
	if n := customers(status(s.db, "試験のため")); n != 5 {
		t.Fatalf("変えたあとの索引のお客様（前提）: %d", n)
	}
	for label, q := range roundTripQueries {
		if dumpRows(t, s.db, q) == wantRows[label] {
			t.Fatalf("前提: 「%s」を変えられていません", label)
		}
	}
	for label, dir := range map[string]string{"添付": s.attachDir, "共有資料": s.sharedDir, "社内メールの添付": s.mailDir} {
		if sameMap(hashTree(t, dir), wantFiles[label]) {
			t.Fatalf("前提: %sのファイルを変えられていません", label)
		}
	}

	// ---- 世代から戻す（準備 → 次の起動で DB を開く前に置く）
	prep, err := mgr.PrepareRestore(ctx, g.Name, backup.RestoreOptions{})
	if err != nil || !prep.Tested && prep.Authenticity != backup.AuthVerified {
		t.Fatalf("復元の準備: %+v %v", prep, err)
	}
	s.closeDB()
	dirs := backup.RestoreDirs{Attachments: s.attachDir, SharedDocuments: s.sharedDir, MailAttachments: s.mailDir}
	res, err := backup.ApplyPendingRestoreDirs(s.dataDir, s.dbPath, dirs)
	if err != nil || res == nil || !res.OK {
		t.Fatalf("復元の適用: %+v %v", res, err)
	}
	db := openMigrated(t, s.dbPath)
	t.Cleanup(func() { _ = db.Close() })
	if err := backup.FinishAppliedRestore(s.dataDir); err != nil {
		t.Fatal(err)
	}

	// ---- 表ごとの件数・行・ファイルの SHA-256 が、バックアップのときと同じ
	got := countAll(t, db)
	for table, n := range wantCounts {
		if got[table] != n {
			t.Errorf("表「%s」の件数: 元 %d・戻したもの %d", table, n, got[table])
		}
	}
	for label, q := range roundTripQueries {
		if g := dumpRows(t, db, q); g != wantRows[label] {
			t.Errorf("「%s」が戻っていません:\n戻したもの:\n%s元:\n%s", label, g, wantRows[label])
		}
	}
	for label, dir := range map[string]string{"添付": s.attachDir, "共有資料": s.sharedDir, "社内メールの添付": s.mailDir} {
		if g := hashTree(t, dir); !sameMap(g, wantFiles[label]) {
			t.Errorf("%sのファイル（SHA-256）: 元 %v・戻したもの %v", label, wantFiles[label], g)
		}
	}
	var loginOK int
	if err := db.Read().QueryRowContext(ctx, `SELECT COUNT(*) FROM app_user WHERE login_id = 'suzuki' AND access_mode = 'individual'`).Scan(&loginOK); err != nil || loginOK != 1 {
		t.Errorf("人ごとの権限の決め: %d %v", loginOK, err)
	}

	// ---- 検索の索引を、戻した DB に合わせて作り直す（あとから足したお客様は、索引からも消える）
	st := status(db, "バックアップから復元したため")
	if st.LastJob == nil || st.LastJob.Reason != "バックアップから復元したため" || !st.LastJob.Full {
		t.Fatalf("復元のあとの索引の作り直し: %+v", st.LastJob)
	}
	if n := customers(st); n != 2 {
		t.Errorf("復元のあとの索引のお客様: %d（2 のはず）", n)
	}
	var queued sql.NullInt64
	_ = db.Read().QueryRowContext(ctx, `SELECT COUNT(*) FROM customer`).Scan(&queued)
	if queued.Int64 != 2 {
		t.Errorf("戻した DB のお客様: %d", queued.Int64)
	}
}
