package mail_test

import (
	"context"
	"testing"
	"time"

	"gyomu/app/internal/filescan"
	"gyomu/app/internal/mail"
)

// ---------------------------------------------------------------------------
// 添付の保持（持ち主の決め「添付は、メールを消さない限り残る」）。
//
// mail.min_retention_days は「最低これだけは残す」という下限であって、上限ではない。
// 時間が経っただけで添付が消えることはない。消えるのは、
//
//	(a) 全員の箱の行が「完全に消した」になり、かつ
//	(b) 送った日から最低の保持の日数が過ぎた
//
// の両方を満たしたとき（毎日の片付け）か、会社全体からの完全削除のときだけ。
//
// ここでは「時間が経っても消えない」側を固める（消える側は TestPhysicalPurgeNeedsEveryoneAndRetention）。
// ---------------------------------------------------------------------------

// attachmentAlive は、添付の記録・実体・受け取りが、すべて生きていることを確かめる。
func (e *env) attachmentAlive(t *testing.T, label string, messageID int64, viewer mail.Actor) {
	t.Helper()
	ctx := context.Background()
	if n := e.count(t, `SELECT COUNT(*) FROM mail_attachment WHERE message_id = ?`, messageID); n != 1 {
		t.Fatalf("%s: 添付の記録が %d 件（1 件のはず）", label, n)
	}
	if n := countFiles(t, e.mailDir); n != 1 {
		t.Fatalf("%s: 添付の実体が %d 個（1 個のはず）", label, n)
	}
	var attID int64
	if err := e.db.Read().QueryRowContext(ctx,
		`SELECT id FROM mail_attachment WHERE message_id = ?`, messageID).Scan(&attID); err != nil {
		t.Fatalf("%s: 添付の ID を読めません: %v", label, err)
	}
	a, err := e.svc.OpenAttachment(ctx, viewer.UserID, attID)
	if err != nil {
		t.Fatalf("%s: 添付を受け取れません: %v", label, err)
	}
	if a.SizeBytes != int64(len(pdfBody)) {
		t.Errorf("%s: 添付の大きさが %d（%d のはず）", label, a.SizeBytes, len(pdfBody))
	}
	// 置いたファイルの記録も、完全に消したことになっていない
	if n := e.count(t, `SELECT COUNT(*) FROM stored_file WHERE purged_at IS NOT NULL`); n != 0 {
		t.Errorf("%s: 置いたファイルの記録が「完全に消した」になっています: %d 件", label, n)
	}
}

// 誰かの箱に残っているかぎり、何年たっても添付は消えない（保持の日数は下限であって、上限ではない）。
func TestAttachmentSurvivesTimeWhileAnyBoxIsAlive(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	base := time.Date(2026, 9, 1, 3, 0, 0, 0, time.UTC)
	e.svc.Now = func() time.Time { return base }
	// ごみ箱は 1 日・最低の保持は 0 日（いちばん消えやすい設定）
	if _, err := e.svc.SaveRetention(ctx, e.a, mail.RetentionInput{TrashDays: 1, MinRetentionDays: 0}); err != nil {
		t.Fatal(err)
	}
	id := e.send(t, e.a, []int64{e.b.UserID}, "添付は消えない", true)

	for _, days := range []int{2, 31, 400, 3650, 36500} {
		res, err := e.svc.Cleanup(ctx, base.AddDate(0, 0, days))
		if err != nil {
			t.Fatalf("%d 日後の片付けで誤り: %v", days, err)
		}
		if res.Messages != 0 || res.Attachments != 0 {
			t.Fatalf("%d 日後に、誰も消していないのに実体を消しました: %+v", days, res)
		}
		e.attachmentAlive(t, "送ってから "+time.Duration(days).String()+" 日後", id, e.b)
	}
}

// 受け取った人がごみ箱へ入れ、ごみ箱の日数を過ぎてその人の箱が「完全に消した」になっても、
// 差出人の箱が残っているかぎり添付は消えない（片方だけでは消さない）。
func TestAttachmentSurvivesTrashAutoPurgeOfOneBox(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	base := time.Date(2026, 9, 1, 3, 0, 0, 0, time.UTC)
	e.svc.Now = func() time.Time { return base }
	if _, err := e.svc.SaveRetention(ctx, e.a, mail.RetentionInput{TrashDays: 30, MinRetentionDays: 0}); err != nil {
		t.Fatal(err)
	}
	id := e.send(t, e.a, []int64{e.b.UserID}, "片方だけ消しても残る", true)

	// B がごみ箱へ入れる（自分の箱だけ）
	if _, err := e.svc.Bulk(ctx, e.b, mail.BulkInput{Action: mail.BulkTrash, IDs: []int64{id}}); err != nil {
		t.Fatal(err)
	}
	// ごみ箱の日数を過ぎて、B の箱が自動で「完全に消した」になる
	res, err := e.svc.Cleanup(ctx, base.AddDate(0, 0, 31))
	if err != nil {
		t.Fatal(err)
	}
	if res.TrashPurged != 1 {
		t.Fatalf("ごみ箱の自動の片付けが %d 件（1 件のはず）", res.TrashPurged)
	}
	if res.Messages != 0 {
		t.Fatalf("差出人の箱が残っているのに、実体を消しました: %+v", res)
	}
	// さらに時間が経っても、差出人からは受け取れる
	if _, err := e.svc.Cleanup(ctx, base.AddDate(0, 0, 3650)); err != nil {
		t.Fatal(err)
	}
	e.attachmentAlive(t, "受け取った人の箱だけが消えたあと", id, e.a)

	// 受け取った人は、自分の箱を消したので受け取れない（残っていることと、見せることは別）
	var attID int64
	if err := e.db.Read().QueryRowContext(ctx, `SELECT id FROM mail_attachment WHERE message_id = ?`, id).Scan(&attID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.OpenAttachment(ctx, e.b.UserID, attID); err == nil {
		t.Error("自分の箱から消した人が、添付を受け取れました")
	}
}

// 最低の保持の日数を変えても、上限としては効かない（短くしても、箱が生きているかぎり消えない）。
func TestMinRetentionIsALowerBoundNotAnUpperBound(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	base := time.Date(2026, 9, 1, 3, 0, 0, 0, time.UTC)
	e.svc.Now = func() time.Time { return base }
	if _, err := e.svc.SaveRetention(ctx, e.a, mail.RetentionInput{TrashDays: 30, MinRetentionDays: 3650}); err != nil {
		t.Fatal(err)
	}
	id := e.send(t, e.a, []int64{e.b.UserID}, "下限であって上限ではない", true)
	// 全員が自分の箱から完全に消す
	for _, who := range []mail.Actor{e.a, e.b} {
		for _, action := range []string{mail.BulkTrash, mail.BulkPurge} {
			if _, err := e.svc.Bulk(ctx, who, mail.BulkInput{Action: action, IDs: []int64{id}}); err != nil {
				t.Fatal(err)
			}
		}
	}
	// 最低の保持の日数（10 年）の前は消えない
	if res, _ := e.svc.Cleanup(ctx, base.AddDate(0, 0, 3649)); res.Messages != 0 {
		t.Fatalf("最低の保持の日数の前に消しました: %+v", res)
	}
	if n := countFiles(t, e.mailDir); n != 1 {
		t.Fatalf("添付の実体が %d 個（1 個のはず）", n)
	}
	// 日数を短くしてから片付けると、そこで初めて消える（設定が「下限」として効いていたことの裏返し）
	if _, err := e.svc.SaveRetention(ctx, e.a, mail.RetentionInput{TrashDays: 30, MinRetentionDays: 10}); err != nil {
		t.Fatal(err)
	}
	res, err := e.svc.Cleanup(ctx, base.AddDate(0, 0, 11))
	if err != nil {
		t.Fatal(err)
	}
	if res.Messages != 1 || res.Attachments != 1 {
		t.Fatalf("全員が消して日数も過ぎたのに、消えません: %+v", res)
	}
}

// 転送で写した添付は、元のメールの添付とは別の実体で、元のメールを消しても消えない（逆も同じ）。
func TestForwardedAttachmentIsIndependent(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	base := time.Date(2026, 9, 1, 3, 0, 0, 0, time.UTC)
	e.svc.Now = func() time.Time { return base }
	if _, err := e.svc.SaveRetention(ctx, e.a, mail.RetentionInput{TrashDays: 30, MinRetentionDays: 0}); err != nil {
		t.Fatal(err)
	}
	id := e.send(t, e.a, []int64{e.b.UserID}, "転送のもと", true)

	// B が C へ転送する（添付は、受け取りの共通の口を通して別の実体として写す）
	fw, err := e.svc.Forward(ctx, e.b, id, filescan.Actor{UserID: &e.b.UserID, LoginID: e.b.LoginID})
	if err != nil {
		t.Fatalf("転送の下書きを作れません: %v", err)
	}
	d, err := e.svc.UpdateDraft(ctx, e.b, fw.ID, mail.DraftInput{
		Subject: fw.Subject, Body: fw.Body, RecipientIDs: []int64{e.c.UserID}, Version: fw.Version}, false)
	if err != nil {
		t.Fatalf("転送の宛先を入れられません: %v", err)
	}
	if _, err := e.svc.Send(ctx, e.b, d.ID, mail.SendInput{Version: d.Version}, false); err != nil {
		t.Fatalf("転送を送れません: %v", err)
	}
	if n := countFiles(t, e.mailDir); n != 2 {
		t.Fatalf("転送のあとの添付の実体が %d 個（元と写しで 2 個のはず）", n)
	}

	// 元のメールを、関わった全員（A と B）が完全に消す → 元の実体だけが消える
	for _, who := range []mail.Actor{e.a, e.b} {
		for _, action := range []string{mail.BulkTrash, mail.BulkPurge} {
			if _, err := e.svc.Bulk(ctx, who, mail.BulkInput{Action: action, IDs: []int64{id}}); err != nil {
				t.Fatal(err)
			}
		}
	}
	res, err := e.svc.Cleanup(ctx, base.AddDate(0, 0, 1))
	if err != nil {
		t.Fatal(err)
	}
	if res.Messages != 1 || res.Attachments != 1 {
		t.Fatalf("元のメールの片付け: %+v", res)
	}
	if n := countFiles(t, e.mailDir); n != 1 {
		t.Fatalf("元を消したあとの添付の実体が %d 個（転送の写しの 1 個が残るはず）", n)
	}
	// 転送された C は、そのまま添付を受け取れる
	var fwID int64
	if err := e.db.Read().QueryRowContext(ctx,
		`SELECT a.id FROM mail_attachment a JOIN mail_message m ON m.id = a.message_id WHERE m.id = ?`, d.ID).Scan(&fwID); err != nil {
		t.Fatalf("転送の添付の ID を読めません: %v", err)
	}
	if _, err := e.svc.OpenAttachment(ctx, e.c.UserID, fwID); err != nil {
		t.Errorf("転送された人が、添付を受け取れません: %v", err)
	}
}
