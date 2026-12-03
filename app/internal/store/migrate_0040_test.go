package store

import (
	"context"
	"testing"
)

// マイグレーション 0040 は、これまでの添付と共有資料の版を、置いたファイルの記録（stored_file）に写し、使用量を数える。
// 過去の版から戻した版（同じファイル）は 1 つにまとめる。既存の表は変えない。
func TestMigration0040BackfillsStoredFilesAndUsage(t *testing.T) {
	ctx := context.Background()
	db := OpenTemp(t)
	if _, err := db.migrate(ctx, 35); err != nil {
		t.Fatal(err)
	}
	const now = "2026-09-01T00:00:00Z"
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.Write().ExecContext(ctx, q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	exec(`INSERT INTO attachment (owner_type, owner_id, original_name, stored_name, ext, size_bytes, content_type, sha256, uploaded_at, deleted_at)
          VALUES ('employee', 1, '契約書.pdf', '202609/0123456789abcdef0123456789abcdef.pdf', '.pdf', 1000, 'application/pdf', 'aa', ?, NULL),
                 ('company', 1, '古い.txt', '202601/legacyname.txt', '', 50, '', '', ?, NULL),
                 ('employee', 2, '消した.png', '202609/ffff.png', '.png', 300, 'image/png', 'bb', ?, ?)`, now, now, now, now)
	exec(`INSERT INTO document (title, created_at, updated_at) VALUES ('規程', ?, ?)`, now, now)
	exec(`INSERT INTO document_version (document_id, version_no, original_name, stored_name, ext, format, content_type, size_bytes, sha256, created_at)
          VALUES (1, 1, '規程.pdf', '202609/d1.pdf', '.pdf', 'pdf', 'application/pdf', 2000, 'cc', ?),
                 (1, 2, '規程.xlsx', '202609/d2.xlsx', '.xlsx', 'xlsx', 'application/vnd.openxmlformats-officedocument.spreadsheetml.sheet', 500, 'dd', ?),
                 (1, 3, '規程.pdf', '202609/d1.pdf', '.pdf', 'pdf', 'application/pdf', 2000, 'cc', ?)`, now, now, now)

	res, err := db.Migrate(ctx)
	if err != nil || len(res.Applied) == 0 || res.Applied[len(res.Applied)-1].Version < 40 {
		t.Fatalf("0040 の適用: %+v %v", res, err)
	}
	type row struct {
		category, stored, key, mime string
		size                        int64
		deleted                     bool
		ownerKind                   string
		ownerID                     int64
	}
	got := map[string]row{}
	rows, err := db.Read().QueryContext(ctx, `SELECT file_id, category, stored_name, storage_key, mime_type, size_bytes, deleted_at IS NOT NULL,
        owner_kind, owner_id FROM stored_file WHERE tenant_id = 'local'`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var id string
		var r row
		if err := rows.Scan(&id, &r.category, &r.stored, &r.key, &r.mime, &r.size, &r.deleted, &r.ownerKind, &r.ownerID); err != nil {
			t.Fatal(err)
		}
		got[id] = r
	}
	_ = rows.Close()
	want := map[string]row{
		"0123456789abcdef0123456789abcdef": {"attachments", "202609/0123456789abcdef0123456789abcdef.pdf", "attachments/202609/0123456789abcdef0123456789abcdef.pdf", "application/pdf", 1000, false, "attachment", 1},
		"legacyname":                       {"attachments", "202601/legacyname.txt", "attachments/202601/legacyname.txt", "application/octet-stream", 50, false, "attachment", 2},
		"ffff":                             {"attachments", "202609/ffff.png", "attachments/202609/ffff.png", "image/png", 300, true, "attachment", 3},
		"d1":                               {"shared-documents", "202609/d1.pdf", "shared-documents/202609/d1.pdf", "application/pdf", 2000, false, "document_version", 1},
		"d2":                               {"shared-documents", "202609/d2.xlsx", "shared-documents/202609/d2.xlsx", "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet", 500, false, "document_version", 2},
	}
	if len(got) != len(want) {
		t.Fatalf("写した記録 %d 件（%d 件のはず）: %+v", len(got), len(want), got)
	}
	for id, w := range want {
		if got[id] != w {
			t.Errorf("%s: %+v（%+v のはず）", id, got[id], w)
		}
	}
	var used int64
	var notified int
	if err := db.Read().QueryRowContext(ctx, `SELECT used_bytes, notified_percent FROM storage_usage WHERE tenant_id = 'local'`).Scan(&used, &notified); err != nil {
		t.Fatal(err)
	}
	// 1000 + 50 + 300（消した〈論理〉ものもファイルは残る）+ 2000 + 500（戻した版は数えない）
	if used != 3850 || notified != 0 {
		t.Errorf("使用量 %d・段階 %d（3850・0 のはず）", used, notified)
	}
	// 既存の表はそのまま（行の数も変わらない）
	var attachments, versions int
	_ = db.Read().QueryRowContext(ctx, `SELECT (SELECT COUNT(*) FROM attachment), (SELECT COUNT(*) FROM document_version)`).Scan(&attachments, &versions)
	if attachments != 3 || versions != 3 {
		t.Errorf("既存の表の行: 添付 %d・版 %d", attachments, versions)
	}
}
