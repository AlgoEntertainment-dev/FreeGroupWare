package auth_test

// アカウントごとのロックの「状態」（2026-09-19 の持ち主の判断）。
//
// 持ち主が確かめよと言ったこと
//   - 業務データベースに持つのは、連続失敗回数・最終失敗時刻・locked_until・成功で戻す状態・ロック理由の分類だけ
//   - 入力されたパスワード・認証トークン・Cookie・要求の本文・無期限の失敗の並びは持たない
//   - 複数のプロセスから同時に失敗しても、回数の更新が失われない
//   - 居ない利用者への試みでも、答えから居るかどうかが分からない
//   - ロック中でも、パスワードが正しいかどうかを外へ示さない
//   - 管理者による解除が監査の記録に残る（server 側の試験）
//   - 時刻を入れ替えて、ロックの始まり・続き・解け・成功での戻りを再現できる

import (
	"context"
	"database/sql"
	"strings"
	"sync"
	"testing"
	"time"

	"gyomu/app/internal/auth"
	"gyomu/app/internal/store"
	"gyomu/app/internal/testfixture"
	"gyomu/app/internal/timeutil"
)

// 状態の表が持っている列（持ってよいものだけか）。
func TestLockStateKeepsOnlyTheMinimumColumns(t *testing.T) {
	db := testfixture.NewDB(t)
	rows, err := db.Read().Query(`PRAGMA table_info(auth_lock_state)`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	got := map[string]bool{}
	for rows.Next() {
		var (
			cid        int
			name, typ  string
			notNull    int
			dflt       sql.NullString
			primaryKey int
		)
		if err := rows.Scan(&cid, &name, &typ, &notNull, &dflt, &primaryKey); err != nil {
			t.Fatal(err)
		}
		got[name] = true
	}
	want := []string{"login_id", "user_id", "fail_count", "last_failure_at", "locked_until", "lock_reason", "updated_at"}
	for _, w := range want {
		if !got[w] {
			t.Errorf("列 %s がありません", w)
		}
		delete(got, w)
	}
	for extra := range got {
		t.Errorf("余計な列があります: %s", extra)
	}
	// 秘密らしい名前の列を作っていないこと（念のため、名前でも確かめる）
	for _, bad := range []string{"password", "token", "cookie", "secret", "body", "hash"} {
		for _, w := range want {
			if strings.Contains(w, bad) {
				t.Errorf("状態の表に %q を含む列があります: %s", bad, w)
			}
		}
	}
}

// ロックの始まり・続き・解け・成功での戻りを、時計を入れ替えて確かめる。
func TestLockStartsContinuesAndExpiresWithInjectedClock(t *testing.T) {
	base := time.Date(2026, 9, 19, 9, 0, 0, 0, time.UTC)
	clock := timeutil.NewManualClock(base)
	restore := timeutil.Use(clock)
	defer restore()

	ctx := context.Background()
	a, db := newSecAuth(t) // しきい値 5 回・ロック 15 分
	const id = "hanako"

	// 4 回までは、ロックしない
	for i := 0; i < 4; i++ {
		a.RecordFailure(ctx, id, "192.168.1.5", auth.FailBadPassword)
		clock.Advance(time.Second)
	}
	if locked, _, err := a.IsLocked(ctx, id); err != nil {
		t.Fatal(err)
	} else if locked {
		t.Fatal("4 回でロックされました")
	}
	st := mustLockState(t, a, id)
	if st.FailCount != 4 {
		t.Errorf("連続失敗回数が %d です（4 のはず）", st.FailCount)
	}

	// 5 回目でロックが始まる
	a.RecordFailure(ctx, id, "192.168.1.5", auth.FailBadPassword)
	locked, retry, err := a.IsLocked(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if !locked {
		t.Fatal("5 回目でロックされていません")
	}
	if retry <= 0 || retry > 15*time.Minute {
		t.Errorf("あと %v と言っています（0 〜 15 分のはず）", retry)
	}
	st = mustLockState(t, a, id)
	if st.LockReason != auth.FailBadPassword {
		t.Errorf("ロックの理由が %q です（%q のはず）", st.LockReason, auth.FailBadPassword)
	}
	if st.LastFailureAt.IsZero() {
		t.Error("最終失敗時刻が空です")
	}

	// 14 分後: まだロックの中
	clock.Advance(14 * time.Minute)
	if locked, _, err := a.IsLocked(ctx, id); err != nil {
		t.Fatal(err)
	} else if !locked {
		t.Error("14 分後にロックが解けています（15 分のはず）")
	}

	// ロック中に試しても、ロックは延びない（いやがらせで本人を締め出せない）
	before := mustLockState(t, a, id).LockedUntil
	a.RecordFailure(ctx, id, "192.168.1.5", auth.FailLocked)
	if after := mustLockState(t, a, id).LockedUntil; !after.Equal(before) {
		t.Errorf("ロック中の試みでロックが延びました（%v → %v）", before, after)
	}

	// 15 分を過ぎたら解ける
	clock.Advance(2 * time.Minute)
	if locked, _, err := a.IsLocked(ctx, id); err != nil {
		t.Fatal(err)
	} else if locked {
		t.Error("16 分後もロックされたままです")
	}

	// 解けたあとの失敗は、1 から数え直す
	a.RecordFailure(ctx, id, "192.168.1.5", auth.FailBadPassword)
	if got := mustLockState(t, a, id).FailCount; got != 1 {
		t.Errorf("解けたあとの連続失敗回数が %d です（1 のはず）", got)
	}

	// 成功したら、状態の行そのものが消える（記録は残る）
	if err := a.NoteSuccess(ctx, id); err != nil {
		t.Fatal(err)
	}
	if got := mustLockState(t, a, id).FailCount; got != 0 {
		t.Errorf("成功のあとに連続失敗回数が %d 残っています", got)
	}
	if count, _ := sumFailures(t, db, id); count == 0 {
		t.Error("成功で、失敗の記録まで消えました（記録は残すはず）")
	}
}

// 最後の失敗から窓（ロックの長さ）より長く経ったら、連続ではないので数え直す。
func TestFailCountRestartsAfterTheWindow(t *testing.T) {
	base := time.Date(2026, 9, 19, 9, 0, 0, 0, time.UTC)
	clock := timeutil.NewManualClock(base)
	defer timeutil.Use(clock)()

	ctx := context.Background()
	a, _ := newSecAuth(t)
	const id = "taro"

	for i := 0; i < 4; i++ {
		a.RecordFailure(ctx, id, "192.168.1.5", auth.FailBadPassword)
	}
	clock.Advance(16 * time.Minute) // 窓の外へ
	a.RecordFailure(ctx, id, "192.168.1.5", auth.FailBadPassword)

	st := mustLockState(t, a, id)
	if st.FailCount != 1 {
		t.Errorf("窓の外の失敗を引き継いでいます: %d（1 のはず）", st.FailCount)
	}
	if locked, _, _ := a.IsLocked(ctx, id); locked {
		t.Error("窓をまたいだ 5 回でロックされました")
	}
}

// 同時にたくさん失敗しても、回数の更新が失われない。
//
// 「読んでから書く」ではなく 1 つの文で数えるので、途中の値を取りこぼさない。
func TestConcurrentFailuresDoNotLoseCount(t *testing.T) {
	ctx := context.Background()
	db := testfixture.NewDB(t)
	sessions := auth.NewSessionManager(db, time.Hour)
	// しきい値を高くして、ロックで数え直されないようにする
	a := auth.NewAuthenticator(db, sessions, auth.LoginPolicy{MaxFailures: 1000, Lockout: 15 * time.Minute})
	const id = "someone"
	const n = 40

	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			a.RecordFailure(ctx, id, "192.168.1.5", auth.FailBadPassword)
		}()
	}
	wg.Wait()

	if got := mustLockState(t, a, id).FailCount; got != n {
		t.Errorf("連続失敗回数が %d です（%d のはず。同時の更新を取りこぼしています）", got, n)
	}
}

// ロック中に試しても、パスワードが正しいかどうかは外へ出ない。
//
// 正しいパスワードでも間違ったパスワードでも、**同じ答え**（ロック中）を返す。
func TestLockedAccountDoesNotRevealWhetherThePasswordIsRight(t *testing.T) {
	ctx := context.Background()
	a, db := newSecAuth(t)
	const (
		id   = "locked-user"
		good = "Correct-Horse-Battery-9"
	)
	makeUser(t, db, id, good)

	for i := 0; i < 5; i++ {
		if _, err := a.Login(ctx, id, "wrong-password-1", "192.168.1.5", "t"); err == nil {
			t.Fatal("間違ったパスワードでログインできました")
		}
	}
	// 正しいパスワード
	_, errGood := a.Login(ctx, id, good, "192.168.1.5", "t")
	// 間違ったパスワード
	_, errBad := a.Login(ctx, id, "another-wrong-1", "192.168.1.5", "t")

	if errGood == nil {
		t.Fatal("ロック中なのにログインできました")
	}
	if errGood.Error() != errBad.Error() {
		t.Errorf("答えが違います。正しいパスワード: %q / 間違い: %q", errGood, errBad)
	}
	if !strings.Contains(errGood.Error(), "ロック") {
		t.Errorf("ロック中の答えになっていません: %q", errGood)
	}
}

// 居ないログイン ID への試みでも、答えから居るかどうかが分からない。
func TestUnknownLoginLooksTheSameAsAWrongPassword(t *testing.T) {
	ctx := context.Background()
	a, db := newSecAuth(t)
	makeUser(t, db, "real-user", "Correct-Horse-Battery-9")

	_, errReal := a.Login(ctx, "real-user", "wrong-password-1", "192.168.1.5", "t")
	_, errGhost := a.Login(ctx, "no-such-user", "wrong-password-1", "192.168.1.5", "t")

	if errReal == nil || errGhost == nil {
		t.Fatal("どちらも失敗するはずです")
	}
	if errReal.Error() != errGhost.Error() {
		t.Errorf("答えが違います。居る人: %q / 居ない人: %q", errReal, errGhost)
	}
	// 居ないログイン ID も、同じように数える（数えないと、ロックの有無から居るかどうかが分かる）
	if got := mustLockState(t, a, "no-such-user").FailCount; got != 1 {
		t.Errorf("居ないログイン ID を数えていません: %d", got)
	}
}

// ロックが切れて、しばらく失敗のない行は片付ける（状態をため込まない）。
func TestCleanupRemovesSettledLockStates(t *testing.T) {
	base := time.Date(2026, 9, 19, 9, 0, 0, 0, time.UTC)
	clock := timeutil.NewManualClock(base)
	defer timeutil.Use(clock)()

	ctx := context.Background()
	a, db := newSecAuth(t)
	a.RecordFailure(ctx, "old-one", "192.168.1.5", auth.FailBadPassword)
	clock.Advance(auth.LockStateRetention + time.Hour)
	a.RecordFailure(ctx, "new-one", "192.168.1.5", auth.FailBadPassword)

	if _, err := a.CleanupLockStates(ctx); err != nil {
		t.Fatal(err)
	}
	if got := mustLockState(t, a, "old-one").FailCount; got != 0 {
		t.Errorf("古い状態が残っています: %d", got)
	}
	if got := mustLockState(t, a, "new-one").FailCount; got != 1 {
		t.Errorf("新しい状態まで消えました: %d", got)
	}
	// 記録（出来事）は、こちらの片付けでは消えない（90 日の決まりで消える）
	if count, _ := sumFailures(t, db, "old-one"); count == 0 {
		t.Error("状態の片付けで、失敗の記録まで消えました")
	}
}

func mustLockState(t *testing.T, a *auth.Authenticator, loginID string) auth.LockState {
	t.Helper()
	st, err := a.LoadLockState(context.Background(), loginID)
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func makeUser(t *testing.T, db *store.DB, loginID, password string) int64 {
	t.Helper()
	hash, err := auth.HashPassword(password)
	if err != nil {
		t.Fatal(err)
	}
	now := timeutil.NowString()
	res, err := db.Write().Exec(`
        INSERT INTO app_user (login_id, display_name, password_hash, is_active, must_change_password,
                              password_changed_at, created_at, updated_at)
        VALUES (?, ?, ?, 1, 0, ?, ?, ?)`,
		loginID, loginID, hash, now, now, now)
	if err != nil {
		t.Fatal(err)
	}
	id, _ := res.LastInsertId()
	return id
}
