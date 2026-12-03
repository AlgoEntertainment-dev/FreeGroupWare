package backup_test

// 復旧の合言葉（バックアップの暗号のパスフレーズ）を親機の外へ取り出すこと（escrow.go）。
// 親機が壊れたとき、外付けの媒体の暗号化したバックアップを新しい PC へ戻すには、この合言葉が要る。

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"gyomu/app/internal/backup"
	"gyomu/app/internal/timeutil"
)

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// 暗号化しているのに合言葉を親機の外へ取り出していないことに気づき、取り出しは記録に残せるときだけ行い、
// 合言葉そのものは記録にもログにも出さないこと。決め直したら、また知らせること。
func TestRecoverySecretEscrowWarnsUntilThePassphraseIsKeptOutsideThePC(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	clock := timeutil.NewManualClock(time.Date(2026, 9, 1, 22, 0, 0, 0, timeutil.JST))
	t.Cleanup(timeutil.Use(clock))
	mgr := e.manager()

	// 暗号化していない: 親機の外に置く合言葉が無い（危なくない）
	if es := mgr.RecoverySecretEscrow(ctx); es.Required || es.AtRisk || es.State != backup.EscrowNotRequired {
		t.Fatalf("暗号化していないときのようす = %+v", es)
	}
	if _, err := mgr.ExportRecoveryPassphrase(ctx, backup.SecretExportRequest{
		Actor: "kanri", Reason: "金庫へ保管", Confirmed: true}); err == nil {
		t.Fatal("合言葉が無いのに、取り出せました")
	}

	// 暗号化した: **取り出していないあいだは、危ないとして出る**
	const pass = "とても長い合言葉 2026"
	if _, err := mgr.SetProtection(true, pass); err != nil {
		t.Fatal(err)
	}
	es := mgr.RecoverySecretEscrow(ctx)
	if !es.Required || !es.AtRisk || es.State != backup.EscrowMissing {
		t.Fatalf("取り出す前のようす = %+v", es)
	}

	// 誰が・なぜ・承知しているか が無ければ、取り出さない（記録に残せないため）
	for _, req := range []backup.SecretExportRequest{
		{Actor: "kanri", Reason: "金庫へ保管"},            // 承知していない
		{Reason: "金庫へ保管", Confirmed: true},           // 誰が、が無い
		{Actor: "kanri", Confirmed: true},            // なぜ、が無い
		{Actor: "  ", Reason: "  ", Confirmed: true}, // 空白だけ
	} {
		if _, err := mgr.ExportRecoveryPassphrase(ctx, req); err == nil {
			t.Fatalf("記録に残せないのに取り出しました: %+v", req)
		}
	}

	out, err := mgr.ExportRecoveryPassphrase(ctx, backup.SecretExportRequest{
		Actor: "kanri", ActorID: 3, Reason: "金庫へ保管", Where: "本社の金庫", Confirmed: true})
	if err != nil {
		t.Fatalf("取り出せません: %v", err)
	}
	if out.Passphrase.Reveal() != pass {
		t.Fatal("取り出した合言葉が違います")
	}

	// **合言葉そのものは、記録にもログにも出ない**（%v・%s・JSON のどれでも伏せる）
	for _, s := range []string{
		fmt.Sprintf("%v", out), fmt.Sprintf("%s", out.Passphrase), fmt.Sprintf("%#v", out.Passphrase),
		mustJSON(t, out), mustJSON(t, out.Record), mustJSON(t, mgr.LastSecretExport(ctx)),
	} {
		if strings.Contains(s, pass) {
			t.Fatalf("合言葉が外に出ました: %s", s)
		}
	}
	// 記録に残るのは「誰が・いつ・何を」だけ
	rec := mgr.LastSecretExport(ctx)
	if rec == nil || rec.By != "kanri" || rec.Kind != backup.SecretKindPassphrase || rec.Reason != "金庫へ保管" || rec.At == "" {
		t.Fatalf("取り出した記録 = %+v", rec)
	}
	if strings.Contains(mustJSON(t, rec), "tenant") {
		t.Errorf("取り出した記録に、会社の割り当ての名前（クラウド版の項目）を書いています: %s", mustJSON(t, rec))
	}

	// 取り出したあとは、危なくなくなる
	es = mgr.RecoverySecretEscrow(ctx)
	if es.AtRisk || es.State != backup.EscrowOK || es.By != "kanri" {
		t.Fatalf("取り出したあとのようす = %+v", es)
	}

	// **合言葉を決め直したら、また危ない**（親機の外にあるのは古い合言葉）
	clock.Advance(24 * time.Hour)
	if _, err := mgr.SetProtection(true, "決め直した合言葉 2026"); err != nil {
		t.Fatal(err)
	}
	es = mgr.RecoverySecretEscrow(ctx)
	if !es.AtRisk || es.State != backup.EscrowStale {
		t.Fatalf("決め直したあとのようす = %+v", es)
	}
	for _, s := range []string{es.Label, es.Message, es.Remedy} {
		if strings.Contains(s, "台") || strings.Contains(s, "控え") || strings.Contains(s, "会社") {
			t.Errorf("ローカル版の画面に、クラウド版の言い方が出ています: %s", s)
		}
	}
}

// 前の版のクラウド版が残した取り出しの記録（tenant の項目つき）も読めること。
func TestOldSecretExportRecordWithTenantIsStillRead(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	mgr := e.manager()
	e.exec(`INSERT INTO app_setting (key, value, updated_at) VALUES ('backup.recovery_secret_export', ?, '2026-09-01T00:00:00Z')`,
		`{"tenant":"kaisha-a","kind":"backup-passphrase","at":"2026-09-01T00:00:00+09:00","by":"kanri","reason":"金庫へ保管"}`)
	rec := mgr.LastSecretExport(ctx)
	if rec == nil || rec.By != "kanri" || rec.Kind != backup.SecretKindPassphrase {
		t.Fatalf("前の版の記録を読めません: %+v", rec)
	}
}
