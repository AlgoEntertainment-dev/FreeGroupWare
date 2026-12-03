package server_test

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gyomu/app/internal/storagequota"
)

// ごみ箱の完全削除と、ファイルの置き場を HTTP で確かめる:
// 完全に消すと、置いたファイルの記録（stored_file）に完全に消した印が付き、使用量（storage_usage）が同じ取引で減り、
// 実体が置き場（ローカルのフォルダ）から消える。同じファイルを使う行が残るあいだは残す。

// storedRow は、置いたファイルの記録 1 つ（試験で確かめるもの）。
type storedRow struct {
	fileID, key, stored, ownerKind string
	ownerID, size                  int64
	purged, deleted                bool
}

func (e *trashEnv) storedQuery(t *testing.T, where string, args ...any) storedRow {
	t.Helper()
	var r storedRow
	err := e.h.db.Read().QueryRowContext(e.ctx, `SELECT file_id, storage_key, stored_name, owner_kind, owner_id, size_bytes,
            purged_at IS NOT NULL, deleted_at IS NOT NULL FROM stored_file WHERE `+where, args...).
		Scan(&r.fileID, &r.key, &r.stored, &r.ownerKind, &r.ownerID, &r.size, &r.purged, &r.deleted)
	if err != nil {
		t.Fatalf("置いたファイルの記録（%s %v）: %v", where, args, err)
	}
	return r
}

// storedOf は、持ち主（添付・共有資料の版）の、置いたファイルの記録を返す。
func (e *trashEnv) storedOf(t *testing.T, ownerKind string, ownerID int64) storedRow {
	t.Helper()
	return e.storedQuery(t, `owner_kind = ? AND owner_id = ?`, ownerKind, ownerID)
}

// storedByName は、種類と保存名の、置いたファイルの記録を返す。
func (e *trashEnv) storedByName(t *testing.T, category, stored string) storedRow {
	t.Helper()
	return e.storedQuery(t, `category = ? AND stored_name = ?`, category, stored)
}

// usage は、会社の使用量（バイト）。
func (e *trashEnv) usage(t *testing.T, tenant string) int64 {
	t.Helper()
	return e.one(t, `SELECT COALESCE((SELECT used_bytes FROM storage_usage WHERE tenant_id = ?), 0)`, tenant)
}

func (e *trashEnv) uploadAttachment(t *testing.T, name string, body []byte) int64 {
	t.Helper()
	res := e.admin.upload("employee", e.adminEmp, name, body)
	if res.status != http.StatusCreated {
		t.Fatalf("添付できません: %d %s", res.status, res.errorMessage())
	}
	return fsCreatedID(t, res)
}

func (e *trashEnv) uploadDocument(t *testing.T, name string, body []byte) int64 {
	t.Helper()
	res := e.admin.uploadDocs("/api/documents", map[string]any{"target_all": true}, upFile{"files", name, string(body)})
	if res.status != http.StatusCreated {
		t.Fatalf("共有資料を登録できません: %d %s", res.status, res.errorMessage())
	}
	return fsCreatedID(t, res)
}

func (e *trashEnv) addDocumentVersion(t *testing.T, doc int64, base int, body []byte) {
	t.Helper()
	res := e.admin.uploadDocs(fmt.Sprintf("/api/documents/%d/versions", doc), map[string]any{"base_version": base},
		upFile{"files", "新しい版.pdf", string(body)})
	if res.status != http.StatusCreated {
		t.Fatalf("新しい版を登録できません: %d %s", res.status, res.errorMessage())
	}
}

func (e *trashEnv) versionIDs(t *testing.T, doc int64) []int64 {
	t.Helper()
	rows, err := e.h.db.Read().QueryContext(e.ctx, `SELECT id FROM document_version WHERE document_id = ? ORDER BY version_no`, doc)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var out []int64
	for rows.Next() {
		var id int64
		_ = rows.Scan(&id)
		out = append(out, id)
	}
	return out
}

func mustExist(t *testing.T, path, what string) {
	t.Helper()
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("%sの実体がありません: %v", what, err)
	}
}

func mustBeGone(t *testing.T, path, what string) {
	t.Helper()
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("完全に消した%sの実体が残っています: %v", what, err)
	}
}

// 添付・共有資料を完全に消すと、置いたファイルの記録に完全に消した印が付き、使用量が減り、実体が消える（ローカルの置き場）。
// ごみ箱に入れただけでは、使用量も実体も変わらない（戻すと、記録の消した日時も消える）。過去の版から戻した版（同じファイル）が
// あっても、使用量は 1 回だけ減る。毎日の片付け（戻せる期限を過ぎたもの）も同じ決まりで消す。
func TestTrashPurgeReleasesStoredFiles(t *testing.T) {
	e := newTrashEnv(t)
	att := e.uploadAttachment(t, "契約書.pdf", pdfOf(300))
	doc := e.uploadDocument(t, "規程.pdf", pdfOf(500))
	e.addDocumentVersion(t, doc, 1, pdfOf(700))
	// 第 1 版の内容を、第 3 版として戻す（同じファイルを使う。置いたファイルの記録は増えない）
	if res := e.admin.do("POST", fmt.Sprintf("/api/documents/%d/versions/1/restore", doc), map[string]any{"base_version": 2}); res.status != http.StatusCreated {
		t.Fatalf("第 1 版に戻せません: %d %s", res.status, res.errorMessage())
	}
	later := e.uploadAttachment(t, "見積書.pdf", pdfOf(200))
	if got := e.usage(t, storagequota.LocalTenant); got != 300+500+700+200 {
		t.Fatalf("使用量 %d", got)
	}
	attRow := e.storedOf(t, storagequota.OwnerAttachment, att)
	attPath := filepath.Join(e.cfg().AttachmentDir(), filepath.FromSlash(attRow.stored))
	mustExist(t, attPath, "添付")

	// ごみ箱に入れる → 戻す → もう一度入れる（記録の消した日時は、戻すと消える。使用量と実体はそのまま）
	route := fmt.Sprintf("/api/attachments/%d", att)
	tid := e.deleteOK(t, e.admin, route, nil)
	if r := e.storedOf(t, storagequota.OwnerAttachment, att); !r.deleted || r.purged {
		t.Fatalf("ごみ箱に入れた添付の記録: %+v", r)
	}
	if res := e.admin.do("POST", fmt.Sprintf("/api/trash/%d/restore", tid), nil); res.status != http.StatusOK {
		t.Fatalf("戻せません: %d %s", res.status, res.errorMessage())
	}
	if r := e.storedOf(t, storagequota.OwnerAttachment, att); r.deleted || r.purged {
		t.Fatalf("戻した添付の記録に、消した日時が残っています: %+v", r)
	}
	tid = e.deleteOK(t, e.admin, route, nil)
	if got := e.usage(t, storagequota.LocalTenant); got != 1700 {
		t.Fatalf("ごみ箱に入れただけで使用量が変わりました: %d", got)
	}
	mustExist(t, attPath, "ごみ箱の中の添付")

	// 添付を完全に消す
	if job := e.purge(t, []int64{tid}, "job-store-0001"); job.State != "done" || job.Purged != 1 || job.FilesPending != 0 {
		t.Fatalf("添付の完全削除: %+v", job)
	}
	if r := e.storedOf(t, storagequota.OwnerAttachment, att); !r.purged {
		t.Errorf("完全に消した添付の記録に、完全に消した印がありません: %+v", r)
	}
	if got := e.usage(t, storagequota.LocalTenant); got != 1400 {
		t.Errorf("添付を完全に消したあとの使用量 %d（1400 のはず）", got)
	}
	mustBeGone(t, attPath, "添付")

	// 共有資料（3 つの版・2 つのファイル）を完全に消す
	versions := e.versionIDs(t, doc)
	if len(versions) != 3 {
		t.Fatalf("版の数 %d", len(versions))
	}
	var docPaths []string
	for _, v := range versions[:2] {
		r := e.storedOf(t, storagequota.OwnerDocumentVersion, v)
		docPaths = append(docPaths, filepath.Join(e.cfg().SharedDocumentDir(), filepath.FromSlash(r.stored)))
	}
	e.purgeOne(t, versionedRoute("/api/documents/%d", "document")(e, t, doc), "job-store-0002")
	for i, v := range versions[:2] {
		if r := e.storedOf(t, storagequota.OwnerDocumentVersion, v); !r.purged {
			t.Errorf("第 %d 版の記録に、完全に消した印がありません: %+v", i+1, r)
		}
		mustBeGone(t, docPaths[i], "共有資料")
	}
	if got := e.usage(t, storagequota.LocalTenant); got != 200 {
		t.Errorf("共有資料を完全に消したあとの使用量 %d（200 のはず。同じファイルの版で 2 回減らしていないか）", got)
	}

	// 毎日の片付け（戻せる期限を過ぎたもの）も、同じ決まりで消す
	laterRow := e.storedOf(t, storagequota.OwnerAttachment, later)
	laterPath := filepath.Join(e.cfg().AttachmentDir(), filepath.FromSlash(laterRow.stored))
	tid = e.deleteOK(t, e.admin, fmt.Sprintf("/api/attachments/%d", later), nil)
	e.exec(t, `UPDATE trash_item SET restore_until = '2000-01-01T00:00:00Z' WHERE id = ?`, tid)
	job, err := e.h.srv.RunTrashAutoPurge(e.ctx)
	if err != nil || job == nil || job.Purged != 1 || job.FilesPending != 0 {
		t.Fatalf("毎日の片付け: %+v %v", job, err)
	}
	if r := e.storedOf(t, storagequota.OwnerAttachment, later); !r.purged {
		t.Errorf("毎日の片付けで消した添付の記録: %+v", r)
	}
	if got := e.usage(t, storagequota.LocalTenant); got != 0 {
		t.Errorf("すべて消したあとの使用量 %d", got)
	}
	mustBeGone(t, laterPath, "毎日の片付けの添付")
}

// 同じファイルを使う行が残っているあいだは、実体も記録も残す（記録の持ち主は、使っている行へ移る。使用量は変えない）。
// 最後の行を完全に消したときに、記録に完全に消した印を付け、使用量を減らし、実体を消す（共有資料の版・添付ファイル）。
func TestTrashPurgeKeepsSharedStoredFileUntilLastOwner(t *testing.T) {
	e := newTrashEnv(t)
	docRoute := versionedRoute("/api/documents/%d", "document")

	// 共有資料: 別の資料の版が、同じファイルを使っている（過去の版から戻した版と同じ形。置いたファイルの記録は 1 つ）
	d1 := e.uploadDocument(t, "手順書.pdf", pdfOf(400))
	v1 := e.versionIDs(t, d1)[0]
	stored := e.text(t, `SELECT stored_name FROM document_version WHERE id = ?`, v1)
	d2 := e.insert(t, `INSERT INTO document (title, created_at, updated_at) VALUES ('手順書（写し）', ?, ?)`, trashNow(), trashNow())
	v2 := e.insert(t, `INSERT INTO document_version (document_id, version_no, original_name, stored_name, ext, format, content_type, size_bytes, sha256, created_at)
        VALUES (?, 1, '手順書.pdf', ?, 'pdf', 'pdf', 'application/pdf', 400, 'x', ?)`, d2, stored, trashNow())
	docPath := filepath.Join(e.cfg().SharedDocumentDir(), filepath.FromSlash(stored))
	before := e.usage(t, storagequota.LocalTenant)
	e.purgeOne(t, docRoute(e, t, d1), "job-share-0001")
	mustExist(t, docPath, "ほかの資料の版が使っている共有資料")
	if r := e.storedByName(t, storagequota.CategorySharedDocuments, stored); r.purged || r.ownerKind != storagequota.OwnerDocumentVersion || r.ownerID != v2 {
		t.Fatalf("記録が、使っている版（#%d）へ移っていません: %+v", v2, r)
	}
	if got := e.usage(t, storagequota.LocalTenant); got != before {
		t.Fatalf("ファイルが残るのに使用量が変わりました: %d → %d", before, got)
	}
	e.purgeOne(t, docRoute(e, t, d2), "job-share-0002")
	mustBeGone(t, docPath, "共有資料")
	if r := e.storedByName(t, storagequota.CategorySharedDocuments, stored); !r.purged {
		t.Errorf("最後の版を消したのに、記録に完全に消した印がありません: %+v", r)
	}
	if got := e.usage(t, storagequota.LocalTenant); got != before-400 {
		t.Errorf("最後の版を消したあとの使用量 %d（%d のはず）", got, before-400)
	}

	// 添付ファイル: 2 つの添付の行が、同じファイルを使っている（保存名の書き方だけが違う〈./ を含む〉。置いたファイルの記録は 1 つ）
	a1 := e.uploadAttachment(t, "図面.pdf", pdfOf(250))
	storedA := e.text(t, `SELECT stored_name FROM attachment WHERE id = ?`, a1)
	cust, _ := e.customer(t)
	a2 := e.insert(t, `INSERT INTO attachment (owner_type, owner_id, original_name, stored_name, uploaded_at, uploaded_by) VALUES ('customer', ?, '図面.pdf', ?, ?, ?)`,
		cust, strings.Replace(storedA, "/", "/./", 1), trashNow(), e.adminID)
	attPath := filepath.Join(e.cfg().AttachmentDir(), filepath.FromSlash(storedA))
	before = e.usage(t, storagequota.LocalTenant)
	e.purgeOne(t, fmt.Sprintf("/api/attachments/%d", a1), "job-share-0003")
	mustExist(t, attPath, "ほかの添付が使っている添付")
	// 移った先の添付は使っている（ごみ箱に入っていない）ので、記録の消した日時も消える
	if r := e.storedByName(t, storagequota.CategoryAttachments, storedA); r.purged || r.deleted || r.ownerKind != storagequota.OwnerAttachment || r.ownerID != a2 {
		t.Fatalf("記録が、使っている添付（#%d）へ移っていません: %+v", a2, r)
	}
	if got := e.usage(t, storagequota.LocalTenant); got != before {
		t.Fatalf("ファイルが残るのに使用量が変わりました: %d → %d", before, got)
	}
	e.purgeOne(t, fmt.Sprintf("/api/attachments/%d", a2), "job-share-0004")
	mustBeGone(t, attPath, "添付")
	if r := e.storedByName(t, storagequota.CategoryAttachments, storedA); !r.purged {
		t.Errorf("最後の添付を消したのに、記録に完全に消した印がありません: %+v", r)
	}
	if got := e.usage(t, storagequota.LocalTenant); got != before-250 {
		t.Errorf("最後の添付を消したあとの使用量 %d（%d のはず）", got, before-250)
	}
}

// 前の版の完全削除（置いたファイルの記録を直さずに行だけを消した）で残った、だれも使っていない記録は、取引のあとにファイルを消すとき
// （毎日の片付けのやり直し）に、完全に消した印を付けて使用量を減らしてから消す。ほかの行が使っているファイルは消さない（やり直さない）。
func TestTrashRetryReleasesRecordsLeftByOlderPurge(t *testing.T) {
	e := newTrashEnv(t)
	oldRow := e.storedOf(t, storagequota.OwnerAttachment, e.uploadAttachment(t, "契約書.pdf", pdfOf(300)))
	oldPath := filepath.Join(e.cfg().AttachmentDir(), filepath.FromSlash(oldRow.stored))
	keep := e.uploadAttachment(t, "見積書.pdf", pdfOf(200))
	keepRow := e.storedOf(t, storagequota.OwnerAttachment, keep)
	keepPath := filepath.Join(e.cfg().AttachmentDir(), filepath.FromSlash(keepRow.stored))
	// 前の版の完全削除と同じ状態: 行だけを消し、消すファイルを purge_file に残した（消せなかった）
	e.exec(t, `DELETE FROM attachment WHERE id = ?`, oldRow.ownerID)
	for _, stored := range []string{oldRow.stored, keepRow.stored} {
		e.exec(t, `INSERT INTO purge_file (job_id, trash_item_id, area, rel_path, state, attempts, error, created_at, updated_at)
            VALUES ('job-older-0001', 0, 'attachments', ?, 'failed', 1, '試験: 前の版で消せなかった', ?, ?)`, stored, trashNow(), trashNow())
	}
	if _, err := e.h.srv.RunTrashAutoPurge(e.ctx); err != nil {
		t.Fatal(err)
	}
	if r := e.storedOf(t, storagequota.OwnerAttachment, oldRow.ownerID); !r.purged {
		t.Errorf("だれも使っていない記録に、完全に消した印を付けていません: %+v", r)
	}
	mustBeGone(t, oldPath, "前の版の完全削除の添付")
	mustExist(t, keepPath, "まだ使っている添付")
	if r := e.storedOf(t, storagequota.OwnerAttachment, keep); r.purged {
		t.Errorf("まだ使っている添付の記録に、完全に消した印を付けました: %+v", r)
	}
	if got := e.usage(t, storagequota.LocalTenant); got != 200 {
		t.Errorf("使用量 %d（200 のはず）", got)
	}
	if n := e.one(t, `SELECT COUNT(*) FROM purge_file WHERE state <> 'done'`); n != 0 {
		t.Errorf("やり直しの残りが %d 件あります", n)
	}
	if msg := e.text(t, `SELECT error FROM purge_file WHERE rel_path = ?`, keepRow.stored); msg == "" {
		t.Error("消さなかった理由が記録にありません")
	}
}
