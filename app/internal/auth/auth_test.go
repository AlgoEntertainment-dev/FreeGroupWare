package auth_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"gyomu/app/internal/auth"
	"gyomu/app/internal/testfixture"
	"gyomu/app/internal/timeutil"
)

func TestHashAndVerifyPassword(t *testing.T) {
	const plain = "とても長い日本語のパスフレーズです"

	hash, err := auth.HashPassword(plain)
	if err != nil {
		t.Fatalf("ハッシュ化に失敗しました: %v", err)
	}

	// 平文がそのまま含まれていないこと
	if strings.Contains(hash, plain) {
		t.Fatal("ハッシュに平文が含まれています")
	}
	if !strings.HasPrefix(hash, "$argon2id$") {
		t.Errorf("想定した保存形式ではありません: %s", hash)
	}

	ok, err := auth.VerifyPassword(hash, plain)
	if err != nil || !ok {
		t.Errorf("正しいパスワードを検証できませんでした: ok=%v err=%v", ok, err)
	}

	ok, err = auth.VerifyPassword(hash, plain+"x")
	if err != nil {
		t.Fatalf("検証でエラーが発生しました: %v", err)
	}
	if ok {
		t.Error("誤ったパスワードが通ってしまいました")
	}
}

// 同じパスワードでもソルトが異なるため、毎回違うハッシュになること。
func TestHashUsesRandomSalt(t *testing.T) {
	a, err := auth.HashPassword("same-password-here")
	if err != nil {
		t.Fatal(err)
	}
	b, err := auth.HashPassword("same-password-here")
	if err != nil {
		t.Fatal(err)
	}
	if a == b {
		t.Error("同じパスワードから同じハッシュが生成されました（ソルトが効いていません）")
	}
}

// bcrypt の 72 バイト制限が無いこと。
// 日本語パスフレーズは UTF-8 で 1 文字 3 バイトのため、24 文字で 72 バイトを超える。
func TestLongJapanesePassphrase(t *testing.T) {
	long := strings.Repeat("あ", 40) // 120 バイト
	other := strings.Repeat("あ", 39) + "い"

	hash, err := auth.HashPassword(long)
	if err != nil {
		t.Fatalf("長いパスフレーズをハッシュ化できませんでした: %v", err)
	}

	ok, _ := auth.VerifyPassword(hash, long)
	if !ok {
		t.Error("長いパスフレーズを検証できませんでした")
	}

	// 72 バイトで切り捨てられていれば、末尾だけ違う文字列も通ってしまう
	ok, _ = auth.VerifyPassword(hash, other)
	if ok {
		t.Error("末尾が異なるパスフレーズが通りました（入力が切り捨てられています）")
	}
}

func TestPasswordPolicy(t *testing.T) {
	if err := auth.ValidatePasswordPolicy("short"); !errors.Is(err, auth.ErrPasswordTooShort) {
		t.Errorf("短いパスワードが拒否されませんでした: %v", err)
	}
	if err := auth.ValidatePasswordPolicy(strings.Repeat("a", 300)); !errors.Is(err, auth.ErrPasswordTooLong) {
		t.Errorf("長すぎるパスワードが拒否されませんでした: %v", err)
	}
	if err := auth.ValidatePasswordPolicy("            "); err == nil {
		t.Error("空白だけのパスワードが通りました")
	}
	if err := auth.ValidatePasswordPolicy("valid-password"); err != nil {
		t.Errorf("妥当なパスワードが拒否されました: %v", err)
	}
}

func TestVerifyRejectsMalformedHash(t *testing.T) {
	for _, bad := range []string{
		"", "plaintext", "$argon2id$", "$bcrypt$v=19$m=1,t=1,p=1$aaaa$bbbb",
		"$argon2id$v=99$m=65536,t=3,p=2$aaaa$bbbb",
	} {
		if _, err := auth.VerifyPassword(bad, "whatever"); err == nil {
			t.Errorf("不正なハッシュ形式が受け入れられました: %q", bad)
		}
	}
}

// ---------------------------------------------------------------------------
// ログイン
// ---------------------------------------------------------------------------

func newAuthenticator(t *testing.T) (*auth.Authenticator, int64) {
	t.Helper()

	db := testfixture.NewDB(t)
	testfixture.Company(t, db, "テスト株式会社")
	userID := testfixture.User(t, db, "tanaka", "田中一郎", 0, "employee")

	sessions := auth.NewSessionManager(db, time.Hour)
	return auth.NewAuthenticator(db, sessions, auth.LoginPolicy{
		MaxFailures: 3,
		Lockout:     15 * time.Minute,
	}), userID
}

func TestLoginSuccess(t *testing.T) {
	ctx := context.Background()
	a, userID := newAuthenticator(t)

	res, err := a.Login(ctx, "tanaka", testfixture.TestPassword, "192.168.1.10", "test-agent")
	if err != nil {
		t.Fatalf("ログインに失敗しました: %v", err)
	}
	if res.UserID != userID {
		t.Errorf("ユーザーIDが想定と異なります: %d", res.UserID)
	}
	if res.Token == "" {
		t.Error("セッショントークンが発行されていません")
	}

	info, err := a.Sessions().Lookup(ctx, res.Token)
	if err != nil {
		t.Fatalf("セッションを解決できませんでした: %v", err)
	}
	if info.UserID != userID {
		t.Errorf("セッションのユーザーIDが想定と異なります: %d", info.UserID)
	}
}

func TestLoginWrongPassword(t *testing.T) {
	ctx := context.Background()
	a, _ := newAuthenticator(t)

	_, err := a.Login(ctx, "tanaka", "wrong-password", "192.168.1.10", "")
	if !errors.Is(err, auth.ErrInvalidCredentials) {
		t.Errorf("誤ったパスワードが拒否されませんでした: %v", err)
	}
}

// 存在しないユーザーと誤ったパスワードで、同じエラーを返すこと。
// 区別できると、有効なログインIDを総当たりで特定されてしまう。
func TestLoginDoesNotRevealUserExistence(t *testing.T) {
	ctx := context.Background()
	a, _ := newAuthenticator(t)

	_, errUnknown := a.Login(ctx, "no-such-user", "some-password", "192.168.1.10", "")
	_, errWrongPw := a.Login(ctx, "tanaka", "wrong-password", "192.168.1.11", "")

	if errUnknown == nil || errWrongPw == nil {
		t.Fatal("いずれもエラーになるはずです")
	}
	if errUnknown.Error() != errWrongPw.Error() {
		t.Errorf("エラー内容からユーザーの存在が分かってしまいます:\n  未登録: %v\n  誤パス: %v",
			errUnknown, errWrongPw)
	}
}

func TestLoginLockout(t *testing.T) {
	ctx := context.Background()
	a, _ := newAuthenticator(t)

	// 3 回失敗させる
	for i := 0; i < 3; i++ {
		if _, err := a.Login(ctx, "tanaka", "wrong", "192.168.1.10", ""); err == nil {
			t.Fatal("誤ったパスワードで成功してしまいました")
		}
	}

	// 4 回目は、正しいパスワードでもロックされる
	_, err := a.Login(ctx, "tanaka", testfixture.TestPassword, "192.168.1.10", "")
	var locked *auth.ErrLocked
	if !errors.As(err, &locked) {
		t.Fatalf("ロックされませんでした: %v", err)
	}
	if !strings.Contains(err.Error(), "ロック") {
		t.Errorf("エラーメッセージが分かりにくいです: %v", err)
	}
}

// ロックはアカウントごと。VPN の中継や NAT の後ろで同じ IP から来るほかの人の失敗で、別の人はロックされないこと。
func TestLockoutIsPerAccountNotPerIP(t *testing.T) {
	ctx := context.Background()
	a, _ := newAuthenticator(t)

	// 同じ接続元（VPN の中継）から、別のログインID で合計 30 回失敗させる（しきい値 3 の 10 倍）
	const sharedIP = "192.168.1.250"
	for i := 0; i < 30; i++ {
		_, _ = a.Login(ctx, fmt.Sprintf("someone-%d", i%10), "wrong", sharedIP, "")
	}
	// 同じ接続元の tanaka は、正しいパスワードでログインできる
	if _, err := a.Login(ctx, "tanaka", testfixture.TestPassword, sharedIP, ""); err != nil {
		t.Fatalf("同じ接続元のほかの人の失敗で、tanaka がログインできません: %v", err)
	}
	// 失敗を重ねたアカウントそのものはロックされる
	var locked *auth.ErrLocked
	if _, err := a.Login(ctx, "someone-1", "wrong", "10.0.0.9", ""); !errors.As(err, &locked) {
		t.Fatalf("失敗を重ねたアカウントが、別の接続元からならロックされていません: %v", err)
	}
	// 親機の上の中継（全員が 127.0.0.1）でも同じ
	for i := 0; i < 30; i++ {
		_, _ = a.Login(ctx, fmt.Sprintf("loop-%d", i%10), "wrong", "127.0.0.1", "")
	}
	if _, err := a.Login(ctx, "tanaka", testfixture.TestPassword, "127.0.0.1", ""); err != nil {
		t.Fatalf("127.0.0.1 から来るほかの人の失敗で、tanaka がログインできません: %v", err)
	}
}

// 管理者がロックを解除できること。
func TestUnlock(t *testing.T) {
	ctx := context.Background()
	a, _ := newAuthenticator(t)

	for i := 0; i < 3; i++ {
		_, _ = a.Login(ctx, "tanaka", "wrong", "192.168.1.10", "")
	}
	if err := a.Unlock(ctx, "tanaka"); err != nil {
		t.Fatalf("ロック解除に失敗しました: %v", err)
	}
	if _, err := a.Login(ctx, "tanaka", testfixture.TestPassword, "192.168.1.10", ""); err != nil {
		t.Errorf("ロック解除後にログインできませんでした: %v", err)
	}
}

// ログイン成功で失敗回数がリセットされること。
func TestSuccessResetsFailureCount(t *testing.T) {
	ctx := context.Background()
	a, _ := newAuthenticator(t)

	// 2 回失敗（しきい値は 3）
	for i := 0; i < 2; i++ {
		_, _ = a.Login(ctx, "tanaka", "wrong", "192.168.1.10", "")
	}
	if _, err := a.Login(ctx, "tanaka", testfixture.TestPassword, "192.168.1.10", ""); err != nil {
		t.Fatalf("ログインできませんでした: %v", err)
	}

	// 成功後、再び 2 回失敗してもロックされない
	for i := 0; i < 2; i++ {
		_, _ = a.Login(ctx, "tanaka", "wrong", "192.168.1.10", "")
	}
	if _, err := a.Login(ctx, "tanaka", testfixture.TestPassword, "192.168.1.10", ""); err != nil {
		t.Errorf("失敗回数がリセットされていません: %v", err)
	}
}

func TestLogoutRevokesSession(t *testing.T) {
	ctx := context.Background()
	a, _ := newAuthenticator(t)

	res, err := a.Login(ctx, "tanaka", testfixture.TestPassword, "192.168.1.10", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Sessions().Revoke(ctx, res.Token); err != nil {
		t.Fatalf("ログアウトに失敗しました: %v", err)
	}
	if _, err := a.Sessions().Lookup(ctx, res.Token); !errors.Is(err, auth.ErrNoSession) {
		t.Errorf("ログアウト後もセッションが有効です: %v", err)
	}
}

func TestExpiredSessionRejected(t *testing.T) {
	ctx := context.Background()

	db := testfixture.NewDB(t)
	userID := testfixture.User(t, db, "tanaka", "田中", 0, "employee")

	sessions := auth.NewSessionManager(db, time.Hour)
	a := auth.NewAuthenticator(db, sessions, auth.DefaultLoginPolicy())

	res, err := a.Login(ctx, "tanaka", testfixture.TestPassword, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sessions.Lookup(ctx, res.Token); err != nil {
		t.Fatalf("発行直後のセッションが無効です: %v", err)
	}

	// 有効期限を過去に書き換えて、期限切れの状態を作る
	past := timeutil.Format(timeutil.Now().Add(-time.Hour))
	if _, err := db.Write().ExecContext(ctx,
		`UPDATE user_session SET expires_at = ? WHERE user_id = ?`, past, userID); err != nil {
		t.Fatal(err)
	}

	if _, err := sessions.Lookup(ctx, res.Token); !errors.Is(err, auth.ErrNoSession) {
		t.Errorf("期限切れのセッションが有効なままです: %v", err)
	}
}

// 有効期間に 0 や負の値を渡しても、既定値に落ちて無期限セッションにならないこと。
func TestNonPositiveIdleTimeoutFallsBackToDefault(t *testing.T) {
	ctx := context.Background()

	db := testfixture.NewDB(t)
	testfixture.User(t, db, "tanaka", "田中", 0, "employee")

	sessions := auth.NewSessionManager(db, -time.Minute)
	a := auth.NewAuthenticator(db, sessions, auth.DefaultLoginPolicy())

	res, err := a.Login(ctx, "tanaka", testfixture.TestPassword, "", "")
	if err != nil {
		t.Fatal(err)
	}
	info, err := sessions.Lookup(ctx, res.Token)
	if err != nil {
		t.Fatalf("セッションを解決できませんでした: %v", err)
	}
	if !info.ExpiresAt.After(timeutil.Now()) {
		t.Error("有効期限が未来になっていません")
	}
}

// 無効化されたユーザーのセッションは使えないこと。
func TestInactiveUserSessionRejected(t *testing.T) {
	ctx := context.Background()

	db := testfixture.NewDB(t)
	userID := testfixture.User(t, db, "tanaka", "田中", 0, "employee")
	sessions := auth.NewSessionManager(db, time.Hour)
	a := auth.NewAuthenticator(db, sessions, auth.DefaultLoginPolicy())

	res, err := a.Login(ctx, "tanaka", testfixture.TestPassword, "", "")
	if err != nil {
		t.Fatal(err)
	}

	if _, err := db.Write().ExecContext(ctx,
		`UPDATE app_user SET is_active = 0 WHERE id = ?`, userID); err != nil {
		t.Fatal(err)
	}

	if _, err := sessions.Lookup(ctx, res.Token); !errors.Is(err, auth.ErrUserInactive) {
		t.Errorf("無効化したユーザーのセッションが使えてしまいます: %v", err)
	}
	if _, err := a.Login(ctx, "tanaka", testfixture.TestPassword, "", ""); !errors.Is(err, auth.ErrUserInactive) {
		t.Errorf("無効化したユーザーがログインできてしまいます: %v", err)
	}
}

// パスワード変更時に全セッションを失効させられること。
func TestRevokeAllForUser(t *testing.T) {
	ctx := context.Background()

	db := testfixture.NewDB(t)
	userID := testfixture.User(t, db, "tanaka", "田中", 0, "employee")
	sessions := auth.NewSessionManager(db, time.Hour)
	a := auth.NewAuthenticator(db, sessions, auth.DefaultLoginPolicy())

	first, _ := a.Login(ctx, "tanaka", testfixture.TestPassword, "", "")
	second, _ := a.Login(ctx, "tanaka", testfixture.TestPassword, "", "")

	if err := auth.RevokeAllForUser(ctx, db.Write(), userID); err != nil {
		t.Fatalf("失効に失敗しました: %v", err)
	}
	for name, token := range map[string]string{"1つ目": first.Token, "2つ目": second.Token} {
		if _, err := sessions.Lookup(ctx, token); !errors.Is(err, auth.ErrNoSession) {
			t.Errorf("%sのセッションが失効していません: %v", name, err)
		}
	}
}

// セッショントークンは DB に平文で保存されないこと。
func TestSessionTokenNotStoredInPlaintext(t *testing.T) {
	ctx := context.Background()

	db := testfixture.NewDB(t)
	testfixture.User(t, db, "tanaka", "田中", 0, "employee")
	sessions := auth.NewSessionManager(db, time.Hour)
	a := auth.NewAuthenticator(db, sessions, auth.DefaultLoginPolicy())

	res, err := a.Login(ctx, "tanaka", testfixture.TestPassword, "", "")
	if err != nil {
		t.Fatal(err)
	}

	var n int
	if err := db.Read().QueryRowContext(ctx,
		`SELECT COUNT(*) FROM user_session WHERE token_hash = ?`, res.Token).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Error("セッショントークンが平文で保存されています")
	}
}
