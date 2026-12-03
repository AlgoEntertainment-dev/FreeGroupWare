package mail_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gyomu/app/internal/biz"
	"gyomu/app/internal/filescan"
	"gyomu/app/internal/filescan/scantest"
	"gyomu/app/internal/mail"
	"gyomu/app/internal/storagequota"
	"gyomu/app/internal/store"
	"gyomu/app/internal/testfixture"
)

// env は、社内メールの業務の試験の組み立て（本物の SQLite とマイグレーション・差し替えの検査器）。
type env struct {
	db      *store.DB
	svc     *mail.Service
	mailDir string
	// quarantine は受け取りの隔離の場所（何も残っていないことを確かめる）
	quarantine string
	a, b, c    mail.Actor
}

func newEnv(t *testing.T) *env { return newEnvWith(t, nil) }

// newEnvWith は、置き場を差し替えた newEnv（vault が nil なら、ローカルの置き場〈mail-attachments のフォルダ。上限なし〉）。
func newEnvWith(t *testing.T, vault func(db *store.DB) *storagequota.Service) *env {
	t.Helper()
	db := testfixture.NewDB(t)
	dept := testfixture.Department(t, db, "SALES", "営業部", 0)
	mk := func(login string) mail.Actor {
		emp := testfixture.Employee(t, db, "E"+login, login, "花子", dept)
		id := testfixture.User(t, db, login, login+"さん", emp, "employee")
		return mail.Actor{UserID: id, LoginID: login, Name: login + "さん"}
	}
	dir := t.TempDir()
	intake := filescan.New(filescan.Options{Dir: filepath.Join(dir, "quarantine"), Scanner: scantest.New(), Timeout: 2 * time.Second, DB: db})
	mailDir := filepath.Join(dir, "mail-attachments")
	e := &env{db: db, mailDir: mailDir, quarantine: filepath.Join(dir, "quarantine")}
	var files *storagequota.Service
	if vault != nil {
		files = vault(db)
	} else {
		var err error
		if files, err = storagequota.NewLocal(db, map[string]string{storagequota.CategoryMailAttachments: mailDir}); err != nil {
			t.Fatal(err)
		}
	}
	e.svc = mail.NewService(db, mail.NewFiles(mailDir, files, intake, 5<<20, []string{".pdf", ".txt"}))
	e.a, e.b, e.c = mk("mail_a"), mk("mail_b"), mk("mail_c")
	return e
}

var pdfBody = "%PDF-1.7\n% 社内メールの試験の添付\n"

// send は、from から to へ、件名 subject のメールを送る（withFile なら PDF を 1 つ添付する）。
func (e *env) send(t *testing.T, from mail.Actor, to []int64, subject string, withFile bool) int64 {
	t.Helper()
	ctx := context.Background()
	d, err := e.svc.CreateDraft(ctx, from, mail.DraftInput{Subject: subject, Body: "本文です", RecipientIDs: to}, false)
	if err != nil {
		t.Fatalf("下書きを作れません: %v", err)
	}
	if withFile {
		if _, err := e.svc.AddAttachment(ctx, mail.UploadInput{DraftID: d.ID, Name: "資料.pdf", Body: strings.NewReader(pdfBody), Actor: from}); err != nil {
			t.Fatalf("添付を足せません: %v", err)
		}
	}
	res, err := e.svc.Send(ctx, from, d.ID, mail.SendInput{Version: d.Version}, false)
	if err != nil {
		t.Fatalf("送れません: %v", err)
	}
	return res.ID
}

func (e *env) count(t *testing.T, query string, args ...any) int {
	t.Helper()
	var n int
	if err := e.db.Read().QueryRowContext(context.Background(), query, args...).Scan(&n); err != nil {
		t.Fatalf("数えられません（%s）: %v", query, err)
	}
	return n
}

func countFiles(t *testing.T, dir string) int {
	t.Helper()
	n := 0
	_ = filepath.WalkDir(dir, func(_ string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			n++
		}
		return nil
	})
	return n
}

// 送ったあとは、件名・本文・宛先・添付を DB でも変えられない（API に変える道が無いうえに、trigger でも拒む）。
func TestSentMessageIsImmutableInDB(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	id := e.send(t, e.a, []int64{e.b.UserID}, "変えられない件名", true)
	w := e.db.Write()
	for name, q := range map[string]string{
		"件名を変える":        `UPDATE mail_message SET subject = '書き換えた' WHERE id = ?`,
		"本文を変える":        `UPDATE mail_message SET body = '書き換えた' WHERE id = ?`,
		"下書きに戻す":        `UPDATE mail_message SET status = 'draft' WHERE id = ?`,
		"宛先の数を変える":      `UPDATE mail_message SET recipient_count = 99 WHERE id = ?`,
		"宛先を足す":         `INSERT INTO mail_recipient (message_id, user_id, sort_order) VALUES (?, 999, 9)`,
		"宛先を消す":         `DELETE FROM mail_recipient WHERE message_id = ?`,
		"宛先を入れ替える":      `UPDATE mail_recipient SET user_id = 999 WHERE message_id = ?`,
		"添付を足す":         `INSERT INTO mail_attachment (message_id, file_name, ext, content_type, size_bytes, sha256, stored_name, added_by, created_at) VALUES (?, 'x.pdf', '.pdf', 'application/pdf', 1, 'x', 'x/y.pdf', 1, 'now')`,
		"添付を消す":         `DELETE FROM mail_attachment WHERE message_id = ?`,
		"添付を変える":        `UPDATE mail_attachment SET file_name = 'y.pdf' WHERE message_id = ?`,
		"メールを消す（印なし）":   `DELETE FROM mail_message WHERE id = ?`,
		"箱の行の持ち主を変える":   `UPDATE mail_box SET user_id = 999 WHERE message_id = ?`,
		"完全に消した行を戻す（前）": `UPDATE mail_box SET role = 'sender' WHERE message_id = ? AND role = 'recipient'`,
	} {
		if _, err := w.ExecContext(ctx, q, id); err == nil {
			t.Errorf("%s: DB で変えられてしまいました", name)
		}
	}
	var subject, body string
	if err := e.db.Read().QueryRowContext(ctx, `SELECT subject, body FROM mail_message WHERE id = ?`, id).Scan(&subject, &body); err != nil {
		t.Fatal(err)
	}
	if subject != "変えられない件名" || body != "本文です" {
		t.Errorf("送ったメールが変わりました: %q %q", subject, body)
	}
	if n := e.count(t, `SELECT COUNT(*) FROM mail_recipient WHERE message_id = ?`, id); n != 1 {
		t.Errorf("宛先の数: %d", n)
	}

	// 初回既読日時は一度入れたら変わらない（開き直しても上書きしない）
	if _, err := e.svc.Open(ctx, e.b.UserID, id); err != nil {
		t.Fatal(err)
	}
	if _, err := w.ExecContext(ctx, `UPDATE mail_box SET first_read_at = '2000-01-01T00:00:00Z' WHERE message_id = ? AND user_id = ?`, id, e.b.UserID); err == nil {
		t.Error("初回既読日時を書き換えられてしまいました")
	}
	// 業務の API でも、送ったメールは下書きとして変えられない
	if _, err := e.svc.UpdateDraft(ctx, e.a, id, mail.DraftInput{Subject: "x", Version: 2}, false); !biz.IsCode(err, "mail_already_sent") {
		t.Errorf("送ったメールを下書きとして変えられました: %v", err)
	}
}

// ごみ箱の中は、会社の設定の日数を過ぎたら、その人の箱で「完全に消した」になる（ほかの人の箱は変えない）。
func TestTrashAutoPurgeAfterTrashDays(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	base := time.Date(2026, 9, 1, 3, 0, 0, 0, time.UTC)
	e.svc.Now = func() time.Time { return base }
	id := e.send(t, e.a, []int64{e.b.UserID, e.c.UserID}, "ごみ箱の試験", false)
	if res, err := e.svc.Bulk(ctx, e.b, mail.BulkInput{Action: mail.BulkTrash, IDs: []int64{id}}); err != nil || res.Changed != 1 {
		t.Fatalf("ごみ箱へ: %+v %v", res, err)
	}
	purged := func(uid int64) bool {
		return e.count(t, `SELECT COUNT(*) FROM mail_box WHERE message_id = ? AND user_id = ? AND purged_at IS NOT NULL`, id, uid) == 1
	}
	if _, err := e.svc.Cleanup(ctx, base.AddDate(0, 0, 29)); err != nil {
		t.Fatal(err)
	}
	if purged(e.b.UserID) {
		t.Error("既定の 30 日より前に、ごみ箱のものを消しました")
	}
	res, err := e.svc.Cleanup(ctx, base.AddDate(0, 0, 31))
	if err != nil {
		t.Fatal(err)
	}
	if !purged(e.b.UserID) || res.TrashPurged != 1 {
		t.Errorf("30 日を過ぎたごみ箱のものが消えていません: %+v", res)
	}
	if purged(e.c.UserID) || purged(e.a.UserID) {
		t.Error("ほかの人の箱まで消しました")
	}
	if res.Messages != 0 || e.count(t, `SELECT COUNT(*) FROM mail_message WHERE id = ?`, id) != 1 {
		t.Error("まだ見られる人がいるのに、本文を消しました")
	}
	// ごみ箱の日数は、範囲の中でだけ変えられる
	if _, err := e.svc.SaveRetention(ctx, e.a, mail.RetentionInput{TrashDays: 0, MinRetentionDays: 0}); err == nil {
		t.Error("ごみ箱の日数に 0 を入れられました")
	}
	if _, err := e.svc.SaveRetention(ctx, e.a, mail.RetentionInput{TrashDays: 7, MinRetentionDays: 3651}); err == nil {
		t.Error("最低の保持の日数に範囲の外を入れられました")
	}
}

// 本文と添付の実体を消すのは、全員が消して、最低の保持の日数を過ぎたときだけ。返信の返信先は NULL になる。
func TestPhysicalPurgeNeedsEveryoneAndRetention(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	base := time.Date(2026, 9, 1, 3, 0, 0, 0, time.UTC)
	e.svc.Now = func() time.Time { return base }
	if _, err := e.svc.SaveRetention(ctx, e.a, mail.RetentionInput{TrashDays: 30, MinRetentionDays: 10}); err != nil {
		t.Fatal(err)
	}
	id := e.send(t, e.a, []int64{e.b.UserID}, "保持の試験", true)
	// B が返信する（返信先はいまのメール）
	reply, err := e.svc.Reply(ctx, e.b, id, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.Send(ctx, e.b, reply.ID, mail.SendInput{Version: reply.Version}, false); err != nil {
		t.Fatal(err)
	}
	purgeOwn := func(who mail.Actor) {
		t.Helper()
		for _, action := range []string{mail.BulkTrash, mail.BulkPurge} {
			if _, err := e.svc.Bulk(ctx, who, mail.BulkInput{Action: action, IDs: []int64{id}}); err != nil {
				t.Fatal(err)
			}
		}
	}
	purgeOwn(e.a)
	if res, _ := e.svc.Cleanup(ctx, base.AddDate(0, 0, 20)); res.Messages != 0 {
		t.Error("まだ B が見られるのに、本文を消しました")
	}
	purgeOwn(e.b)
	if res, _ := e.svc.Cleanup(ctx, base.AddDate(0, 0, 5)); res.Messages != 0 {
		t.Error("最低の保持の日数の前に、本文を消しました")
	}
	if countFiles(t, e.mailDir) != 1 {
		t.Fatal("添付の実体が早く消えました")
	}
	res, err := e.svc.Cleanup(ctx, base.AddDate(0, 0, 11))
	if err != nil {
		t.Fatal(err)
	}
	if res.Messages != 1 || res.Attachments != 1 {
		t.Errorf("片付けの結果: %+v", res)
	}
	for _, q := range []string{
		`SELECT COUNT(*) FROM mail_message WHERE id = ?`, `SELECT COUNT(*) FROM mail_recipient WHERE message_id = ?`,
		`SELECT COUNT(*) FROM mail_box WHERE message_id = ?`, `SELECT COUNT(*) FROM mail_attachment WHERE message_id = ?`,
		`SELECT COUNT(*) FROM notification WHERE source_type = 'mail_message' AND source_id = ?`,
	} {
		if n := e.count(t, q, id); n != 0 {
			t.Errorf("消えていません（%s）: %d", q, n)
		}
	}
	if countFiles(t, e.mailDir) != 0 {
		t.Error("添付の実体が残っています")
	}
	var parent *int64
	if err := e.db.Read().QueryRowContext(ctx, `SELECT parent_id FROM mail_message WHERE id = ?`, reply.ID).Scan(&parent); err != nil {
		t.Fatal(err)
	}
	if parent != nil {
		t.Errorf("返信の返信先が残っています: %d", *parent)
	}
	// 何度動いても同じ
	if res, _ := e.svc.Cleanup(ctx, base.AddDate(0, 0, 12)); res.Messages != 0 {
		t.Errorf("2 回目の片付けで、また消しました: %+v", res)
	}
}

// 会社全体からの完全削除は、全員の箱から消し、本文と添付の実体をすぐ消す（保持の日数より優先）。理由を操作履歴に残す。
func TestPurgeCompanyWideRemovesContentNow(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	if _, err := e.svc.SaveRetention(ctx, e.a, mail.RetentionInput{TrashDays: 30, MinRetentionDays: 3650}); err != nil {
		t.Fatal(err)
	}
	id := e.send(t, e.a, []int64{e.b.UserID, e.c.UserID}, "誤って送ったメール", true)
	admin := mail.Actor{UserID: 999, LoginID: "auditor"}
	if _, err := e.svc.PurgeCompanyWide(ctx, admin, id, " "); err == nil {
		t.Error("理由の無い完全削除を受け付けました")
	}
	res, err := e.svc.PurgeCompanyWide(ctx, admin, id, "個人情報を誤って送ったため")
	if err != nil {
		t.Fatal(err)
	}
	if res.Boxes != 3 || res.Attachments != 1 || res.FilesRemoved != 1 {
		t.Errorf("完全削除の結果: %+v", res)
	}
	if e.count(t, `SELECT COUNT(*) FROM mail_message WHERE id = ?`, id) != 0 || countFiles(t, e.mailDir) != 0 {
		t.Error("本文か添付の実体が残っています")
	}
	if n := e.count(t, `SELECT COUNT(*) FROM audit_log WHERE action = 'mail_purge_company' AND target_id = ? AND detail_json LIKE '%個人情報を誤って送ったため%'`, id); n != 1 {
		t.Errorf("完全削除の操作履歴（理由つき）: %d", n)
	}
	if n := e.count(t, `SELECT COUNT(*) FROM audit_log WHERE summary LIKE '%誤って送ったメール%' OR detail_json LIKE '%誤って送ったメール%'`); n != 0 {
		t.Error("操作履歴に件名を写しました")
	}
	if _, err := e.svc.Open(ctx, e.b.UserID, id); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("消したメールが見えます: %v", err)
	}
	if _, err := e.svc.PurgeCompanyWide(ctx, admin, id, "もう一度"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("消したメールをもう一度消せました: %v", err)
	}
}

// どのメールにも使われていない古い実体（消せなかったもの・途中で止まったもの）は、毎日の片付けで消す。新しいもの・使っているものは消さない。
func TestCleanupRemovesOldOrphanFiles(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.send(t, e.a, []int64{e.b.UserID}, "使っている添付", true)
	write := func(rel string, age time.Duration) string {
		t.Helper()
		p := filepath.Join(e.mailDir, filepath.FromSlash(rel))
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
	old := write("202601/0123456789abcdef0123456789abcdef.pdf", 10*24*time.Hour)
	fresh := write("202609/fedcba9876543210fedcba9876543210.pdf", time.Hour)
	other := write("202601/readme.txt", 10*24*time.Hour)
	res, err := e.svc.Cleanup(ctx, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if res.Orphans != 1 {
		t.Errorf("消した使われていない実体の数: %d", res.Orphans)
	}
	if _, err := os.Stat(old); err == nil {
		t.Error("古い使われていない実体が残っています")
	}
	for _, p := range []string{fresh, other} {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("消してはいけないファイルを消しました: %s", p)
		}
	}
	if countFiles(t, e.mailDir) != 3 {
		t.Errorf("使っている添付まで消しました: %d", countFiles(t, e.mailDir))
	}
}

// 上限の設定は、コードで決めた範囲の中だけ。保存した値が壊れていれば既定値を使う。
func TestSettingsRangesAndDefaults(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	if _, err := e.svc.SaveLimits(ctx, e.a, mail.LimitsInput{MaxRecipients: 501, MaxFiles: 0, MaxTotalMB: 101}); err == nil {
		t.Fatal("範囲の外の上限を受け付けました")
	} else {
		var ve *biz.ValidationError
		if !errors.As(err, &ve) || len(ve.Fields) != 3 {
			t.Errorf("項目ごとの誤りになっていません: %v", err)
		}
	}
	got, err := e.svc.SaveLimits(ctx, e.a, mail.LimitsInput{MaxRecipients: 5, MaxFiles: 2, MaxTotalMB: 3})
	if err != nil || got.MaxRecipients != 5 || got.MaxFiles != 2 || got.MaxTotalMB != 3 {
		t.Fatalf("上限を保存できません: %+v %v", got, err)
	}
	if _, err := e.db.Write().ExecContext(ctx, `UPDATE app_setting SET value = 'たくさん' WHERE key = 'mail.max_recipients'`); err != nil {
		t.Fatal(err)
	}
	set, err := mail.LoadSettings(ctx, e.db.Read())
	if err != nil || set.MaxRecipients != mail.RangeMaxRecipients.Default || set.MaxFiles != 2 {
		t.Errorf("壊れた値のときの既定値: %+v %v", set, err)
	}
	if n := e.count(t, `SELECT COUNT(*) FROM audit_log WHERE action = 'mail_settings_update'`); n != 1 {
		t.Errorf("上限の変更の操作履歴: %d", n)
	}
}
