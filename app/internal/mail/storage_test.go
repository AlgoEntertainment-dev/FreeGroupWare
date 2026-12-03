package mail_test

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"gyomu/app/internal/mail"
	"gyomu/app/internal/storagequota"
)

// 社内メールの添付を、添付・共有資料と同じ置き場（storagequota・filestore）に載せたことを、業務の関数で確かめる。

// writeAged は、置き場のフォルダに、更新の日時が age だけ前のファイルを置く（使われていない実体の片付けの試験）。
func writeAged(t *testing.T, dir, rel string, age time.Duration) string {
	t.Helper()
	p := filepath.Join(dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	when := time.Now().Add(-age)
	if err := os.Chtimes(p, when, when); err != nil {
		t.Fatal(err)
	}
	return p
}

// storedRow は、社内メールの添付の、置いたファイルの記録（会社・種類・保存名・鍵・大きさ・完全に消したか）。
type storedRow struct {
	tenant, category, stored, key string
	size                          int64
	purged                        bool
}

// storedOf は、社内メールの添付 attID の、置いたファイルの記録を返す（無ければ false）。
func (e *env) storedOf(t *testing.T, attID int64) (storedRow, bool) {
	t.Helper()
	var r storedRow
	err := e.db.Read().QueryRowContext(context.Background(), `
        SELECT tenant_id, category, stored_name, storage_key, size_bytes, purged_at IS NOT NULL
        FROM stored_file WHERE owner_kind = ? AND owner_id = ?`, storagequota.OwnerMailAttachment, attID).
		Scan(&r.tenant, &r.category, &r.stored, &r.key, &r.size, &r.purged)
	if errors.Is(err, sql.ErrNoRows) {
		return r, false
	}
	if err != nil {
		t.Fatal(err)
	}
	return r, true
}

// usedBytes は、会社の使用量（storage_usage。行が無ければ 0）。
func (e *env) usedBytes(t *testing.T, tenant string) int64 {
	t.Helper()
	var n int64
	err := e.db.Read().QueryRowContext(context.Background(), `SELECT used_bytes FROM storage_usage WHERE tenant_id = ?`, tenant).Scan(&n)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		t.Fatal(err)
	}
	return n
}

// 添付は、添付・共有資料と同じ置き場の記録（stored_file。持ち主 mail_attachment）と使用量に載る（ローカル版の置き方はこれまでと同じ
// mail-attachments/<年月>/<ID><拡張子>。年月は日本時間）。下書きの添付を外す・下書きを消すと、記録に完全に消した日時が入り、
// 使用量が戻り、実体も消える。
func TestAttachmentStorageRecordsAndUsage(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.svc.Now = func() time.Time { return time.Date(2026, 8, 31, 16, 0, 0, 0, time.UTC) } // 日本時間 2026-09-01 01:00
	d, err := e.svc.CreateDraft(ctx, e.a, mail.DraftInput{Subject: "置き場の試験", Body: "本文", RecipientIDs: []int64{e.b.UserID}}, false)
	if err != nil {
		t.Fatal(err)
	}
	add := func(name string) *mail.Attachment {
		t.Helper()
		att, err := e.svc.AddAttachment(ctx, mail.UploadInput{DraftID: d.ID, Name: name, Body: strings.NewReader(pdfBody), Actor: e.a})
		if err != nil {
			t.Fatalf("添付を足せません: %v", err)
		}
		return att
	}
	a1, a2 := add("一つ目.pdf"), add("二つ目.pdf")
	r1, ok := e.storedOf(t, a1.ID)
	if !ok || r1.tenant != storagequota.LocalTenant || r1.category != storagequota.CategoryMailAttachments ||
		!regexp.MustCompile(`^202609/[0-9a-f]{32}\.pdf$`).MatchString(r1.stored) || r1.key != "mail-attachments/"+r1.stored ||
		r1.size != int64(len(pdfBody)) || r1.purged {
		t.Fatalf("置いたファイルの記録: %+v", r1)
	}
	p1 := filepath.Join(e.mailDir, filepath.FromSlash(r1.stored))
	if _, err := os.Stat(p1); err != nil {
		t.Fatalf("mail-attachments のフォルダに置かれていません: %v", err)
	}
	if got := e.usedBytes(t, storagequota.LocalTenant); got != 2*int64(len(pdfBody)) {
		t.Fatalf("使用量 %d", got)
	}

	// 下書きの添付を外す
	if err := e.svc.DeleteAttachment(ctx, e.a, d.ID, a1.ID); err != nil {
		t.Fatal(err)
	}
	if r, _ := e.storedOf(t, a1.ID); !r.purged {
		t.Error("外した添付の記録に、完全に消した日時が入っていません")
	}
	if got := e.usedBytes(t, storagequota.LocalTenant); got != int64(len(pdfBody)) {
		t.Errorf("外したあとの使用量 %d", got)
	}
	if _, err := os.Stat(p1); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("外した添付の実体が残っています: %v", err)
	}
	// 下書きを消す（残りの添付ごと）
	if err := e.svc.DeleteDraft(ctx, e.a, d.ID); err != nil {
		t.Fatal(err)
	}
	if r, _ := e.storedOf(t, a2.ID); !r.purged {
		t.Error("消した下書きの添付の記録に、完全に消した日時が入っていません")
	}
	if got := e.usedBytes(t, storagequota.LocalTenant); got != 0 {
		t.Errorf("下書きを消したあとの使用量 %d", got)
	}
	if n := countFiles(t, e.mailDir); n != 0 {
		t.Errorf("消した下書きの添付の実体が残っています: %d", n)
	}
	if entries, _ := os.ReadDir(e.quarantine); len(entries) != 0 {
		t.Errorf("隔離の場所に残っています: %d", len(entries))
	}
}

// 毎日の片付けで、どのメールにも使われていない古い実体を消すときも、置いたファイルの記録が生きているもの（完全に消していないもの）は
// 消さない。記録を完全に消した（置き場から消せなかった）ものは、消し直す。
func TestCleanupKeepsFilesWithLiveStorageRecord(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	const liveName = "202601/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa.pdf"
	const purgedName = "202601/bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb.pdf"
	live := writeAged(t, e.mailDir, liveName, 10*24*time.Hour)
	purged := writeAged(t, e.mailDir, purgedName, 10*24*time.Hour)
	for i, x := range []struct {
		name     string
		purgedAt any
	}{{liveName, nil}, {purgedName, "2026-09-01T00:00:00Z"}} {
		fileID := storagequota.FileIDFromStoredName(x.name)
		if _, err := e.db.Write().ExecContext(ctx, `
            INSERT INTO stored_file (tenant_id, file_id, category, stored_name, storage_key, size_bytes, created_at, purged_at, owner_kind, owner_id)
            VALUES ('local', ?, 'mail-attachments', ?, ?, 1, '2026-01-01T00:00:00Z', ?, 'mail_attachment', ?)`,
			fileID, x.name, "mail-attachments/"+x.name, x.purgedAt, 9000+i); err != nil {
			t.Fatal(err)
		}
	}
	res, err := e.svc.Cleanup(ctx, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(live); err != nil {
		t.Errorf("置いたファイルの記録が生きている実体を消しました: %v", err)
	}
	if _, err := os.Stat(purged); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("記録を完全に消した実体が残っています（消し直すはず）: %v", err)
	}
	if res.Orphans != 1 {
		t.Errorf("消した使われていない実体の数: %d", res.Orphans)
	}
}
