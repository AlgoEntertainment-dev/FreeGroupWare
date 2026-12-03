package auth

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"gyomu/app/internal/store"
	"gyomu/app/internal/timeutil"
)

var (
	// ErrInvalidCredentials はログインIDまたはパスワードが違うことを表す。
	//
	// 「ログインIDが存在しない」と「パスワードが違う」を区別しない。
	// 区別すると、有効なログインIDを総当たりで特定できてしまうため。
	ErrInvalidCredentials = errors.New("ログインIDまたはパスワードが違います")
)

// ErrLocked はログイン試行回数の超過でロックされている状態を表す。
type ErrLocked struct {
	RetryAfter time.Duration
}

func (e *ErrLocked) Error() string {
	min := int(e.RetryAfter.Minutes()) + 1
	return fmt.Sprintf("ログインに繰り返し失敗したため、一時的にロックされています。約 %d 分後にもう一度お試しください。", min)
}

// LoginPolicy はログイン試行制限の設定。
type LoginPolicy struct {
	MaxFailures int
	Lockout     time.Duration
}

// DefaultLoginPolicy は既定値。
func DefaultLoginPolicy() LoginPolicy {
	return LoginPolicy{MaxFailures: 5, Lockout: 15 * time.Minute}
}

// Authenticator はログイン処理を担う。
type Authenticator struct {
	db       *store.DB
	sessions *SessionManager
	policy   LoginPolicy
	// salt は、認証の記録で接続元をまとめるための塩（入れ替える。seclog.go）
	salt sourceSalt
	// failures は、失敗の記録の上限を確かめる間隔を数える
	failures failureCounter
	// limiter は、ログインの試みの多すぎる山を短く断る（ratelimit.go）
	limiter *LoginLimiter
}

// NewAuthenticator を作る。
func NewAuthenticator(db *store.DB, sessions *SessionManager, policy LoginPolicy) *Authenticator {
	if policy.MaxFailures <= 0 {
		policy.MaxFailures = 5
	}
	if policy.Lockout <= 0 {
		policy.Lockout = 15 * time.Minute
	}
	return &Authenticator{db: db, sessions: sessions, policy: policy, limiter: NewLoginLimiter()}
}

// Limiter は、ログインの試みの速さの決まりを返す。
func (a *Authenticator) Limiter() *LoginLimiter { return a.limiter }

// LoginResult はログイン成功時の情報。
type LoginResult struct {
	UserID             int64
	LoginID            string
	DisplayName        string
	Token              string
	MustChangePassword bool
}

// Login はログインIDとパスワードを検証し、成功すればセッションを発行する。
func (a *Authenticator) Login(ctx context.Context, loginID, password, ip, userAgent string) (*LoginResult, error) {
	// 1) ロック中かを先に確認する
	if locked, retryAfter, err := a.IsLocked(ctx, loginID); err != nil {
		return nil, err
	} else if locked {
		a.RecordFailure(ctx, loginID, ip, FailLocked)
		return nil, &ErrLocked{RetryAfter: retryAfter}
	}

	// 2) ユーザーを引く
	var (
		userID      int64
		displayName string
		hash        string
		isActive    int
		mustChange  int
	)
	err := a.db.Read().QueryRowContext(ctx, `
        SELECT id, display_name, password_hash, is_active, must_change_password
        FROM app_user
        WHERE login_id = ? AND deleted_at IS NULL`, loginID).
		Scan(&userID, &displayName, &hash, &isActive, &mustChange)

	switch {
	case errors.Is(err, sql.ErrNoRows):
		// ユーザーが存在しなくても同等の計算を行い、応答時間の差から
		// ログインIDの存在を推測されないようにする。
		EqualizeTiming(password)
		a.RecordFailure(ctx, loginID, ip, FailUnknownLogin)
		return nil, ErrInvalidCredentials
	case err != nil:
		return nil, fmt.Errorf("ユーザーを確認できません: %w", err)
	}

	// 3) パスワードを照合する
	ok, verifyErr := VerifyPassword(hash, password)
	if verifyErr != nil || !ok {
		a.RecordFailure(ctx, loginID, ip, FailBadPassword)
		return nil, ErrInvalidCredentials
	}

	// 4) 利用停止の確認は「パスワードが正しかったあと」に行う。
	//    先に判定すると、応答の違いから有効なログインIDを特定できてしまう。
	if isActive != 1 {
		a.RecordFailure(ctx, loginID, ip, FailInactive)
		return nil, ErrUserInactive
	}

	// 5) セッション発行と後処理を 1 トランザクションで行う
	var token string
	err = a.db.Tx(ctx, func(tx *sql.Tx) error {
		t, err := a.sessions.Create(ctx, tx, userID, ip, userAgent)
		if err != nil {
			return err
		}
		token = t

		if _, err := tx.ExecContext(ctx,
			`UPDATE app_user SET last_login_at = ? WHERE id = ?`,
			timeutil.NowString(), userID); err != nil {
			return err
		}

		// パラメータを強化した場合、ログイン成功時に作り直す
		if NeedsRehash(hash) {
			if newHash, err := HashPassword(password); err == nil {
				_, _ = tx.ExecContext(ctx,
					`UPDATE app_user SET password_hash = ? WHERE id = ?`, newHash, userID)
			}
		}

		// 成功したら、連続失敗回数とロックを同じ取引で消す（lockstate.go）。
		// 「成功でリセットする」を、数え直しの条件ではなく**状態の削除**で行う
		if err := resetLockState(ctx, tx, loginID); err != nil {
			return err
		}

		_, err = tx.ExecContext(ctx,
			`INSERT INTO login_attempt (login_id, ip, succeeded, attempted_at) VALUES (?, ?, 1, ?)`,
			loginID, ip, timeutil.NowString())
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("ログイン処理に失敗しました: %w", err)
	}

	return &LoginResult{
		UserID:             userID,
		LoginID:            loginID,
		DisplayName:        displayName,
		Token:              token,
		MustChangePassword: mustChange == 1,
	}, nil
}

// IsLocked はログインID（アカウント）がロック中かを返す。
//
// 判定は、出来事の並び（auth_failure）を数え直すのではなく、**状態**（auth_lock_state）を 1 行読むだけ。
// 数え直しをやめた理由は lockstate.go に書いた（記録の片付けで答えが変わる・区切りの数え違い・
// ロック中の試みで本人がいつまでも解放されない）。
//
// 失敗の回数はログインID ごとに数え、接続元の IP ごとには数えない。
// VPN の中継（サブネットルーター・Cloudflare のコネクター）や事務所のルーターの NAT の後ろでは、大勢が同じ IP から来る。
// 中継が親機の上で動くと、全員が 127.0.0.1 になる。IP で数えると、1 人の打ち間違い（や、わざと失敗させる人）で、
// 同じ IP の全員（親機の前にいる管理者も）がロックされてしまうため。接続元は、丸めた形で認証の記録に残す（seclog.go）。
func (a *Authenticator) IsLocked(ctx context.Context, loginID string) (bool, time.Duration, error) {
	st, err := a.LoadLockState(ctx, loginID)
	if err != nil {
		return false, 0, err
	}
	now := timeutil.Now()
	if !st.Locked(now) {
		return false, 0, nil
	}
	remaining := st.LockedUntil.Sub(now)
	if remaining < 0 {
		remaining = 0
	}
	return true, remaining, nil
}

// recordSuccess はログインの成功を記録する（失敗は RecordFailure。認証の記録に残る）。
func (a *Authenticator) recordSuccess(ctx context.Context, loginID, ip string) {
	// 記録に失敗してもログイン処理自体は続行する
	_, _ = a.db.Write().ExecContext(ctx,
		`INSERT INTO login_attempt (login_id, ip, succeeded, attempted_at) VALUES (?, ?, 1, ?)`,
		loginID, ip, timeutil.NowString())
}

// Unlock はロックを解除する（だれが解いたかを残さない道。試験と、古い呼び出しのため）。
// 画面からの解除は UnlockBy を使い、だれが・なぜ解いたかを認証の記録に残す（seclog.go）。
func (a *Authenticator) Unlock(ctx context.Context, loginID string) error {
	_, err := a.clearFailures(ctx, loginID)
	return err
}

// CleanupAttempts は古い記録を片付ける（ログインの成功の記録と、認証の記録）。
func (a *Authenticator) CleanupAttempts(ctx context.Context) (int64, error) {
	cutoff := timeutil.Format(timeutil.Now().Add(-30 * 24 * time.Hour))
	res, err := a.db.Write().ExecContext(ctx,
		`DELETE FROM login_attempt WHERE attempted_at < ?`, cutoff)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	m, err := a.CleanupSecurityRecords(ctx)
	if err != nil {
		return n, err
	}
	// ロックが切れて、しばらく失敗のない状態の行も片付ける（lockstate.go）
	k, err := a.CleanupLockStates(ctx)
	if err != nil {
		return n + m, err
	}
	return n + m + k, nil
}

// Policy は現在のログイン試行制限設定を返す。
func (a *Authenticator) Policy() LoginPolicy { return a.policy }

// Sessions はセッション管理を返す。
func (a *Authenticator) Sessions() *SessionManager { return a.sessions }
