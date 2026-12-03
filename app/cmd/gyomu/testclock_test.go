package main

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"gyomu/app/internal/auth"
	"gyomu/app/internal/config"
	"gyomu/app/internal/testfixture"
	"gyomu/app/internal/timeutil"
)

func envOf(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

// テスト用の時計は -test-clock を付けた開発・検証の起動でだけ使え、試用環境・本番のデータの置き場所では使えない。
func TestResolveTestClockGuards(t *testing.T) {
	real := time.Date(2026, 9, 13, 10, 0, 0, 0, timeutil.JST)
	cfg := config.Default()
	cfg.Storage.DataDir = t.TempDir()

	// ふだんの起動: 何も指定しなければ使わない
	if tc, err := resolveTestClock(false, cfg, envOf(nil), real); tc != nil || err != nil {
		t.Fatalf("ふだんの起動でテスト用の時計になりました: %+v %v", tc, err)
	}
	// 環境変数だけでは有効にならず、起動もしない（消し忘れの環境変数で黙って時計がずれないように）
	for _, key := range []string{"GYOMU_TEST_NOW", "GYOMU_TEST_CLOCK_OFFSET"} {
		_, err := resolveTestClock(false, cfg, envOf(map[string]string{key: "+1d"}), real)
		if err == nil || !strings.Contains(err.Error(), "-test-clock") {
			t.Errorf("%s だけで起動できてしまいます: %v", key, err)
		}
	}

	fail := func(name string, c config.Config, env map[string]string, want string) {
		t.Helper()
		tc, err := resolveTestClock(true, c, envOf(env), real)
		if err == nil || tc != nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: 断られません（%+v %v。想定の文言 %q）", name, tc, err, want)
		}
	}
	fail("時計の指定が無い", cfg, nil, "どちらか")
	fail("両方の指定", cfg, map[string]string{"GYOMU_TEST_NOW": "2027-03-31T23:55:00+09:00", "GYOMU_TEST_CLOCK_OFFSET": "+1d"}, "一方だけ")
	fail("時差の無い時刻", cfg, map[string]string{"GYOMU_TEST_NOW": "2027-03-31T23:55:00"}, "時差まで")
	fail("読めないずれ", cfg, map[string]string{"GYOMU_TEST_CLOCK_OFFSET": "1year"}, "例 +400d")
	fail("範囲の外", cfg, map[string]string{"GYOMU_TEST_CLOCK_OFFSET": "+36500d"}, "2000〜2099")

	prod := cfg
	prod.Storage.DataDir = config.DefaultDataDir()
	fail("既定のデータの置き場所", prod, map[string]string{"GYOMU_TEST_CLOCK_OFFSET": "+1d"}, "GYOMU_DATA_DIR")

	// 時刻で合わせる: ずれは「指定の時刻 − いまの OS の時刻」
	tc, err := resolveTestClock(true, cfg, envOf(map[string]string{"GYOMU_TEST_NOW": "2027-03-31T23:55:00+09:00"}), real)
	if err != nil {
		t.Fatal(err)
	}
	if want := time.Date(2027, 3, 31, 23, 55, 0, 0, timeutil.JST).Sub(real); tc.Offset != want || tc.Source != "GYOMU_TEST_NOW=2027-03-31T23:55:00+09:00" {
		t.Fatalf("時刻で合わせた時計: %+v（想定のずれ %v）", tc, want)
	}
	// ずれで合わせる
	tc, err = resolveTestClock(true, cfg, envOf(map[string]string{"GYOMU_TEST_CLOCK_OFFSET": "-3d12h"}), real)
	if err != nil || tc.Offset != -(3*24+12)*time.Hour {
		t.Fatalf("ずれで合わせた時計: %+v %v", tc, err)
	}
}

func TestParseClockOffset(t *testing.T) {
	for in, want := range map[string]time.Duration{
		"+400d": 400 * 24 * time.Hour, "400d": 400 * 24 * time.Hour, "-36h": -36 * time.Hour,
		"90m": 90 * time.Minute, "-3d12h": -(3*24 + 12) * time.Hour, "1d30m": 24*time.Hour + 30*time.Minute, "0": 0,
	} {
		got, err := parseClockOffset(in)
		if err != nil || got != want {
			t.Errorf("parseClockOffset(%q) = %v, %v（想定 %v）", in, got, err, want)
		}
	}
	for _, bad := range []string{"", "+", "d", "1y", "-1d-2h", "1d+2h", "x3d", "3dd"} {
		if got, err := parseClockOffset(bad); err == nil {
			t.Errorf("parseClockOffset(%q) = %v が通りました", bad, got)
		}
	}
}

// 時計の使い方が変わったときは、ログイン中のセッションを失効させ、ログインの失敗の記録を消し、操作履歴に残す。
// ふだんの起動（前回も今回も OS の時計）では何もしない。
func TestRecordClockModeRevokesSessionsWhenTheClockChanges(t *testing.T) {
	ctx := context.Background()
	db := testfixture.NewDB(t)
	uid := testfixture.User(t, db, "tester", "検証 太郎", 0, "employee")
	sessions := auth.NewSessionManager(db, time.Hour)
	newSession := func() string {
		t.Helper()
		tok, err := sessions.Create(ctx, db.Write(), uid, "127.0.0.1", "test")
		if err != nil {
			t.Fatal(err)
		}
		return tok
	}
	alive := func(tok string) bool {
		t.Helper()
		_, err := sessions.Lookup(ctx, tok)
		if err != nil && !errors.Is(err, auth.ErrNoSession) {
			t.Fatal(err)
		}
		return err == nil
	}
	count := func(query string) int {
		t.Helper()
		var n int
		if err := db.Read().QueryRowContext(ctx, query).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	fail := func() {
		t.Helper()
		// ログインの失敗は認証の記録に残る
		now := timeutil.NowString()
		if _, err := db.Write().ExecContext(ctx, `
            INSERT INTO auth_failure (login_id, reason, source_net, source_hash, bucket_at, first_at, last_at, count)
            VALUES ('tester', 'bad_password', '127.0.0.0/24', 'abc123', ?, ?, ?, 1)`, now, now, now); err != nil {
			t.Fatal(err)
		}
	}
	const auditCount = `SELECT COUNT(*) FROM audit_log WHERE target_type = 'test_clock'`
	const failures = `SELECT COUNT(*) FROM auth_failure`

	// 1) ふだんの起動: セッションもログインの失敗の記録もそのまま・操作履歴も増えない
	tok := newSession()
	fail()
	if err := recordClockMode(ctx, db, nil, time.Now()); err != nil {
		t.Fatal(err)
	}
	if !alive(tok) || count(failures) != 1 || count(auditCount) != 0 {
		t.Fatalf("ふだんの起動で片付けが起きました（セッション %v・失敗 %d・操作履歴 %d）", alive(tok), count(failures), count(auditCount))
	}

	// 2) テスト用の時計（+400 日）で起動: セッションを失効させ、失敗の記録を消し、操作履歴に残す
	tc := &testClock{Offset: 400 * 24 * time.Hour, Source: "GYOMU_TEST_CLOCK_OFFSET=+400d"}
	restore := tc.install()
	defer restore()
	if err := recordClockMode(ctx, db, tc, time.Now()); err != nil {
		t.Fatal(err)
	}
	if alive(tok) || count(failures) != 0 || count(auditCount) != 1 {
		t.Fatalf("テスト用の時計で起動したあと（セッション %v・失敗 %d・操作履歴 %d）", alive(tok), count(failures), count(auditCount))
	}
	var summary, detail string
	if err := db.Read().QueryRowContext(ctx, `SELECT summary, detail_json FROM audit_log WHERE target_type = 'test_clock' ORDER BY id DESC LIMIT 1`).
		Scan(&summary, &detail); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(summary, "テスト用の時計で起動しました") || !strings.Contains(summary, "GYOMU_TEST_CLOCK_OFFSET=+400d") ||
		!strings.Contains(detail, `"real_now"`) || !strings.Contains(detail, `"offset_seconds":34560000`) {
		t.Fatalf("起動の記録: %s / %s", summary, detail)
	}
	if got := readSetting(ctx, db, clockModeKey); got != "offset:34560000" {
		t.Fatalf("時計の使い方の記録 = %q", got)
	}

	// 3) 同じずれで起動し直す: いまのセッションは残り、起動の記録だけ増える
	tok2 := newSession()
	if err := recordClockMode(ctx, db, tc, time.Now()); err != nil {
		t.Fatal(err)
	}
	if !alive(tok2) || count(auditCount) != 2 {
		t.Fatalf("同じ時計で起動し直したあと（セッション %v・操作履歴 %d）", alive(tok2), count(auditCount))
	}

	// 4) OS の時計に戻す: +400 日の時計で作ったセッション（期限は 400 日先）を失効させる。
	//    失効させないと、OS の時計では 400 日のあいだ期限切れにならない
	restore()
	if err := recordClockMode(ctx, db, nil, time.Now()); err != nil {
		t.Fatal(err)
	}
	if alive(tok2) || count(auditCount) != 3 || readSetting(ctx, db, clockModeKey) != "" {
		t.Fatalf("OS の時計に戻したあと（セッション %v・操作履歴 %d・記録 %q）", alive(tok2), count(auditCount), readSetting(ctx, db, clockModeKey))
	}

	// 5) もう一度ふだんの起動: 何も増えない
	if err := recordClockMode(ctx, db, nil, time.Now()); err != nil {
		t.Fatal(err)
	}
	if count(auditCount) != 3 {
		t.Fatalf("ふだんの起動で操作履歴が増えました: %d", count(auditCount))
	}
}
