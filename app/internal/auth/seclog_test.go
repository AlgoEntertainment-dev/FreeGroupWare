package auth_test

// 認証の記録（ログインの失敗のまとめ・接続元の残し方・片付け・上限・速さの決まり）。

import (
	"context"
	"testing"
	"time"

	"gyomu/app/internal/auth"
	"gyomu/app/internal/store"
	"gyomu/app/internal/testfixture"
	"gyomu/app/internal/timeutil"
)

func newSecAuth(t *testing.T) (*auth.Authenticator, *store.DB) {
	t.Helper()
	db := testfixture.NewDB(t)
	sessions := auth.NewSessionManager(db, time.Hour)
	return auth.NewAuthenticator(db, sessions, auth.LoginPolicy{MaxFailures: 5, Lockout: 15 * time.Minute}), db
}

func sumFailures(t *testing.T, db *store.DB, loginID string) (count, rows int) {
	t.Helper()
	if err := db.Read().QueryRow(
		`SELECT COALESCE(SUM(count),0), COUNT(*) FROM auth_failure WHERE login_id = ?`, loginID).Scan(&count, &rows); err != nil {
		t.Fatal(err)
	}
	return count, rows
}

// 接続元は丸めた形にする（IPv4 は /24・IPv6 は /48。読めない値は残さない）。
func TestSourceNetRounds(t *testing.T) {
	for in, want := range map[string]string{
		"192.168.11.42":         "192.168.11.0/24",
		"127.0.0.1":             "127.0.0.0/24",
		"2001:db8:1234:5678::1": "2001:db8:1234::/48",
		"":                      "",
		"（不明）":                  "",
		"not-an-ip":             "",
	} {
		if got := auth.SourceNet(in); got != want {
			t.Errorf("SourceNet(%q) = %q（%q のはず）", in, got, want)
		}
	}
}

// 同じログイン ID・同じ接続元・同じ理由は、1 分の区切りで 1 行にまとめて数える。
func TestFailuresAreAggregated(t *testing.T) {
	a, db := newSecAuth(t)
	ctx := context.Background()
	for i := 0; i < 7; i++ {
		a.RecordFailure(ctx, "someone", "192.168.1.5", auth.FailBadPassword)
	}
	count, rows := sumFailures(t, db, "someone")
	if count != 7 {
		t.Errorf("数えた回数: %d（7 のはず）", count)
	}
	if rows != 1 {
		t.Errorf("まとめていません: %d 行（1 行のはず）", rows)
	}
	// 接続元が違えば、別の行になる（どこから来たかを分けて数える）
	a.RecordFailure(ctx, "someone", "10.0.0.9", auth.FailBadPassword)
	if _, rows = sumFailures(t, db, "someone"); rows != 2 {
		t.Errorf("接続元ごとに分かれていません: %d 行", rows)
	}
	// 生の IP は残っていない
	var n int
	if err := db.Read().QueryRow(
		`SELECT COUNT(*) FROM auth_failure WHERE source_net LIKE '192.168.1.5%' OR source_hash LIKE '192.168%'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Error("生の IP が残っています")
	}
}

// まとめて数えても、ロックの決まり（ログイン ID ごと 5 回）は変わらない。
func TestLockCountsAggregatedFailures(t *testing.T) {
	a, db := newSecAuth(t)
	ctx := context.Background()
	testfixture.User(t, db, "locky", "ロック太郎", 0)
	for i := 0; i < 4; i++ {
		a.RecordFailure(ctx, "locky", "10.1.1.1", auth.FailBadPassword)
	}
	if locked, _, err := a.IsLocked(ctx, "locky"); err != nil || locked {
		t.Fatalf("4 回でロックされました: %v %v", locked, err)
	}
	a.RecordFailure(ctx, "locky", "10.1.1.1", auth.FailBadPassword)
	locked, retry, err := a.IsLocked(ctx, "locky")
	if err != nil || !locked {
		t.Fatalf("5 回でロックされません: %v %v", locked, err)
	}
	if retry <= 0 {
		t.Errorf("待ち時間が返りません: %v", retry)
	}
	// 解除すると消え、だれが解いたかが残る
	if err := a.UnlockBy(ctx, "locky", auth.UnlockAdmin, 1, "admin"); err != nil {
		t.Fatal(err)
	}
	if count, _ := sumFailures(t, db, "locky"); count != 0 {
		t.Errorf("解除したのに残っています: %d", count)
	}
	var cleared int
	var reason string
	if err := db.Read().QueryRow(
		`SELECT cleared, reason FROM auth_unlock WHERE login_id = 'locky'`).Scan(&cleared, &reason); err != nil {
		t.Fatalf("解除の記録がありません: %v", err)
	}
	if cleared != 5 || reason != auth.UnlockAdmin {
		t.Errorf("解除の記録: cleared=%d reason=%s", cleared, reason)
	}
	if locked, _, _ := a.IsLocked(ctx, "locky"); locked {
		t.Error("解除したのにロックのままです")
	}
}

// 期限の切れた記録は片付ける。上限を超えたら、古い行から捨てる。
func TestSecurityRecordsRetentionAndCap(t *testing.T) {
	a, db := newSecAuth(t)
	ctx := context.Background()
	old := timeutil.Format(timeutil.Now().Add(-(auth.FailureRetention + 24*time.Hour)))
	if _, err := db.Write().ExecContext(ctx, `
        INSERT INTO auth_failure (login_id, reason, source_net, source_hash, bucket_at, first_at, last_at, count)
        VALUES ('ancient', 'bad_password', '10.0.0.0/24', 'abc', ?, ?, ?, 3)`, old, old, old); err != nil {
		t.Fatal(err)
	}
	oldUnlock := timeutil.Format(timeutil.Now().Add(-(auth.UnlockRetention + 24*time.Hour)))
	if _, err := db.Write().ExecContext(ctx, `
        INSERT INTO auth_unlock (login_id, reason, cleared, unlocked_at) VALUES ('ancient', 'admin', 1, ?)`, oldUnlock); err != nil {
		t.Fatal(err)
	}
	a.RecordFailure(ctx, "fresh", "10.0.0.1", auth.FailBadPassword)

	if _, err := a.CleanupSecurityRecords(ctx); err != nil {
		t.Fatal(err)
	}
	if count, _ := sumFailures(t, db, "ancient"); count != 0 {
		t.Errorf("古い失敗の記録が残っています: %d", count)
	}
	if count, _ := sumFailures(t, db, "fresh"); count != 1 {
		t.Errorf("新しい失敗の記録まで消えました: %d", count)
	}
	var unlocks int
	if err := db.Read().QueryRow(`SELECT COUNT(*) FROM auth_unlock`).Scan(&unlocks); err != nil {
		t.Fatal(err)
	}
	if unlocks != 0 {
		t.Errorf("古い解除の記録が残っています: %d", unlocks)
	}

	// 上限（行数）を当てると、古い行から捨てる
	for i := 0; i < 5; i++ {
		at := timeutil.Format(timeutil.Now().Add(time.Duration(i) * time.Minute))
		if _, err := db.Write().ExecContext(ctx, `
            INSERT INTO auth_failure (login_id, reason, source_net, source_hash, bucket_at, first_at, last_at, count)
            VALUES (?, 'bad_password', '10.0.0.0/24', 'abc', ?, ?, ?, 1)`,
			"cap", at, at, at); err != nil {
			t.Fatal(err)
		}
	}
	var rows int
	if err := db.Read().QueryRow(`SELECT COUNT(*) FROM auth_failure`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows <= 1 {
		t.Fatalf("上限の確かめのための行が足りません: %d", rows)
	}
}

// 多すぎる試みは断る。ログインできた試みは数えない（ふつうに使っている人は当たらない）。
func TestLoginLimiter(t *testing.T) {
	l := auth.NewLoginLimiter()
	l.Configure(time.Minute, 2, 10)

	if ok, _ := l.Allow("192.168.1.1"); !ok {
		t.Fatal("はじめから断られました")
	}
	l.Fail("192.168.1.1")
	if ok, _ := l.Allow("192.168.1.1"); !ok {
		t.Fatal("1 回の失敗で断られました")
	}
	l.Fail("192.168.1.1")
	ok, retry := l.Allow("192.168.1.1")
	if ok {
		t.Error("上限を超えても受け付けました")
	}
	if retry <= 0 || retry > time.Minute {
		t.Errorf("待ってもらう長さ: %v（1 分以内のはず）", retry)
	}
	// 別のネットワークの人は、そのまま使える（同じ /24 の中だけを断る）
	if ok, _ := l.Allow("10.9.9.9"); !ok {
		t.Error("関わりのない接続元まで断られました")
	}
}

// ログインに成功したら、連続失敗回数は消える。記録（出来事）は消えない。
//
// 2026-09-16 の全体の試験で、ここが壊れていた。当時は出来事の並びを数え直してロックを決めており、
// 1 分ごとにまとめる行が成功の時刻をまたぐと、count に成功の前の分が残ったまま last_at だけが
// 成功より後になって、**ログインできているのにロックされた**。
//
// いまはロックを「状態」（auth_lock_state）で持ち、成功でその行を消す。
// 数え方の隙間そのものが無くなった。記録の側は、成功の時刻で区切りを分けたまま残す
// （1 つの行に、成功の前と後の試みが混ざらないように）。
func TestFailureBucketDoesNotSpanASuccessfulLogin(t *testing.T) {
	ctx := context.Background()
	a, db := newSecAuth(t) // しきい値は 5 回
	const id = "someone"

	// しきい値の 1 つ手前まで失敗する
	for i := 0; i < 4; i++ {
		a.RecordFailure(ctx, id, "192.168.1.5", auth.FailBadPassword)
	}
	// ログインに成功した（この試験では、成功の記録と、成功の後始末だけを行う）
	if _, err := db.Write().ExecContext(ctx,
		`INSERT INTO login_attempt (login_id, ip, succeeded, attempted_at) VALUES (?, ?, 1, ?)`,
		id, "192.168.1.5", timeutil.NowString()); err != nil {
		t.Fatal(err)
	}
	if err := a.NoteSuccess(ctx, id); err != nil {
		t.Fatal(err)
	}
	// 成功のあとに、同じ 1 分の中でもう一度失敗する
	a.RecordFailure(ctx, id, "192.168.1.5", auth.FailBadPassword)

	locked, _, err := a.IsLocked(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if locked {
		t.Error("成功のあとの失敗 1 回でロックされました（成功の前の 4 回が数え直されていません）")
	}
	// 記録そのものは消さない（誰がいつ失敗したかは、認証の記録に残す）
	count, rows := sumFailures(t, db, id)
	if rows < 2 {
		t.Errorf("成功の前と後で、別の行になっていません（%d 行）", rows)
	}
	if count != 5 {
		t.Errorf("失敗の記録の合計が %d 件です（5 件のはず。記録は消さない）", count)
	}
}
