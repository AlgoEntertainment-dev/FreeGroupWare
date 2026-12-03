package recovery_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"gyomu/app/internal/backup"
	"gyomu/app/internal/recovery"
	"gyomu/app/internal/store"
	"gyomu/app/internal/testfixture"
	"gyomu/app/internal/timeutil"
)

// バックアップから戻したあとの「この PC に結び付くもの」: 新しい PC では元の PC の記録を引き継がない。
// 同じ PC では、戻す前のこの PC のものを使う。

func exec(t *testing.T, db *store.DB, q string, args ...any) {
	t.Helper()
	if _, err := db.Write().ExecContext(context.Background(), q, args...); err != nil {
		t.Fatalf("%v\n%s", err, q)
	}
}

func count(t *testing.T, db *store.DB, q string, args ...any) int {
	t.Helper()
	var n int
	if err := db.Read().QueryRowContext(context.Background(), q, args...).Scan(&n); err != nil {
		t.Fatalf("%v\n%s", err, q)
	}
	return n
}

func setting(t *testing.T, db *store.DB, key string) (string, bool) {
	t.Helper()
	var v string
	err := db.Read().QueryRowContext(context.Background(), `SELECT value FROM app_setting WHERE key = ?`, key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false
	}
	if err != nil {
		t.Fatal(err)
	}
	return v, true
}

func putSetting(t *testing.T, db *store.DB, key, value string) {
	t.Helper()
	exec(t, db, `INSERT INTO app_setting (key, value, updated_at) VALUES (?, ?, ?)
        ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`, key, value, timeutil.NowString())
}

// seedSeq は、seedPC で作る利用者・セッション・押し直しの控えの名前を重ねないための通し番号。
var seedSeq atomic.Int64

// seedPC は、ある PC のセッション・一時的な印・ログインの失敗の記録を入れる
// （同じ DB に何度入れてもよい: 戻す前のデータ・戻したデータを模す）。
func seedPC(t *testing.T, db *store.DB, pc string) {
	t.Helper()
	now := timeutil.NowString()
	n := seedSeq.Add(1)
	uid := testfixture.User(t, db, fmt.Sprintf("user-%s-%d", pc, n), "利用者", 0, "admin")
	for i := 0; i < 2; i++ {
		exec(t, db, `INSERT INTO user_session (token_hash, user_id, created_at, last_seen_at, expires_at) VALUES (?, ?, ?, ?, ?)`,
			fmt.Sprintf("hash-%s-%d-%d", pc, n, i), uid, now, now, now)
	}
	exec(t, db, `INSERT INTO request_key (key, resource_type, resource_id, created_at) VALUES (?, 'quote', 1, ?)`, fmt.Sprintf("key-%s-%d", pc, n), now)
	exec(t, db, `INSERT INTO login_attempt (login_id, ip, succeeded, attempted_at) VALUES ('admin', '192.168.1.5', 0, ?)`, now)
}

func keysOf(items []recovery.Item) string {
	out := make([]string, 0, len(items))
	for _, it := range items {
		out = append(out, it.Key)
	}
	return strings.Join(out, ",")
}

// 新しい PC（戻す前の DB が無い）へ戻したら、セッション（再認証の印を含む）・押し直しの控え・ログインの失敗の記録・
// バックアップの実行の記録・前の保存先を、引き継がずに片付ける。業務の設定はバックアップのとおり。
func TestApplyOnNewPCClearsOldPCRecords(t *testing.T) {
	ctx := context.Background()
	db := testfixture.NewDB(t)
	seedPC(t, db, "old-pc")
	putSetting(t, db, "backup.last_run", `{"at":"2026-09-14T13:00:00Z","kind":"auto","ok":true}`)
	putSetting(t, db, "backup.last_success", `{"at":"2026-09-14T13:00:00Z","kind":"auto","ok":true}`)
	putSetting(t, db, "backup.previous_dirs", `[{"dir":"F:\\old"}]`)
	putSetting(t, db, "network.expose", "lan")

	res := &backup.RestoreResult{OK: true, Archive: "backup-20260915-220000.gen", StartFromBackup: true, OtherPlace: true}
	rep, err := recovery.Apply(ctx, db, res, nil)
	if err != nil || rep == nil || !rep.NewPC || rep.How != "none" {
		t.Fatalf("新しい PC への復旧: %+v %v", rep, err)
	}
	for _, table := range []string{"user_session", "request_key", "login_attempt"} {
		if n := count(t, db, "SELECT COUNT(*) FROM "+table); n != 0 {
			t.Errorf("%s が %d 件残っています", table, n)
		}
	}
	for _, key := range []string{"backup.last_run", "backup.last_success", "backup.previous_dirs"} {
		if _, ok := setting(t, db, key); ok {
			t.Errorf("元の PC の %s が残っています", key)
		}
	}
	if v, _ := setting(t, db, "network.expose"); v != "lan" {
		t.Errorf("業務の設定（接続の設定）はバックアップのとおりのはず: %q", v)
	}
	for _, k := range []string{"login_attempts", "backup_runs"} {
		if !strings.Contains(keysOf(rep.Reissued), k) {
			t.Errorf("消したものに %s がありません: %s", k, keysOf(rep.Reissued))
		}
	}
	for _, k := range []string{"sessions", "request_keys"} {
		if !strings.Contains(keysOf(rep.Cleared), k) {
			t.Errorf("片付けたものに %s がありません: %s", k, keysOf(rep.Cleared))
		}
	}
	for _, k := range []string{"backup_keys", "lan_ca"} {
		if !strings.Contains(keysOf(rep.NotInBackup), k) {
			t.Errorf("バックアップに入らないものに %s がありません: %s", k, keysOf(rep.NotInBackup))
		}
	}
	if n := count(t, db, `SELECT COUNT(*) FROM audit_log WHERE target_type = 'recovery'`); n != 1 {
		t.Errorf("操作履歴: %d 件", n)
	}
	if n := count(t, db, `SELECT COUNT(*) FROM notification WHERE title LIKE '新しい PC へ復旧しました%'`); n != 1 {
		t.Errorf("お知らせ: %d 件", n)
	}
	if r := recovery.LastReport(ctx, db.Read()); r == nil || !r.NewPC {
		t.Errorf("最後の復旧の記録: %+v", r)
	}
}

// 同じ PC で前の時点へ戻したときは、保存先の決め・接続の設定を、戻す前のこの PC のものにする（前の時点へ戻さない）。
// セッションと押し直しの控えは片付ける。戻せなかった復元では何もしない。
func TestApplyOnSamePCKeepsThisPCsState(t *testing.T) {
	ctx := context.Background()
	db := testfixture.NewDB(t)
	seedPC(t, db, "this-pc")
	putSetting(t, db, "backup.dir", `E:\いまの保存先`)
	prior, err := recovery.Capture(ctx, db.Path())
	if err != nil || prior == nil || prior.Settings["backup.dir"] != `E:\いまの保存先` {
		t.Fatalf("戻す前のこの PC のもの: %+v %v", prior, err)
	}

	// 戻したデータ（前の時点）: 前の保存先
	putSetting(t, db, "backup.dir", `D:\前の保存先`)
	seedPC(t, db, "this-pc")

	rep, err := recovery.Apply(ctx, db, &backup.RestoreResult{OK: true, Archive: "backup-20260901-220000.gen"}, prior)
	if err != nil || rep == nil || rep.NewPC || rep.How != "prior" {
		t.Fatalf("同じ PC への復元: %+v %v", rep, err)
	}
	if v, _ := setting(t, db, "backup.dir"); v != `E:\いまの保存先` {
		t.Errorf("保存先の決め: %s", v)
	}
	for _, table := range []string{"user_session", "request_key"} {
		if n := count(t, db, "SELECT COUNT(*) FROM "+table); n != 0 {
			t.Errorf("%s が %d 件残っています", table, n)
		}
	}
	if !strings.Contains(keysOf(rep.Kept), "pc_settings") {
		t.Errorf("この PC のままにしたもの: %s", keysOf(rep.Kept))
	}
	if n := count(t, db, `SELECT COUNT(*) FROM notification WHERE title LIKE '新しい PC へ復旧しました%'`); n != 0 {
		t.Errorf("同じ PC なのに、新しい PC のお知らせを出しました")
	}
	// 戻す前の DB が無い（新しい PC の「バックアップから始める」）
	if p, err := recovery.Capture(ctx, filepath.Join(t.TempDir(), "無い.db")); p != nil || err != nil {
		t.Errorf("DB の無いとき: %+v %v", p, err)
	}
	if rep, err := recovery.Apply(ctx, db, &backup.RestoreResult{OK: false, RolledBack: true}, nil); rep != nil || err != nil {
		t.Errorf("戻せなかった復元: %+v %v", rep, err)
	}
}
