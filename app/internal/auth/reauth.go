package auth

// 再認証。
//
// 完全削除・会社のデータの全消去など、取り消せない操作の直前に、ログイン中の人にもう一度パスワードを入れてもらう。
//   - 確かめ方はログインと同じ（Argon2id・定数時間の比較・ユーザーが無くても同じ計算）
//   - 失敗はログインの失敗と同じ認証の記録（auth_failure）に数える（同じログイン ID のロックの対象。ロック中は確かめない）
//   - 通ったら、そのセッションだけに「確かめた時刻」（user_session.reauth_at）を記録する。ほかのセッション・ほかの人には効かない
//   - パスワードはどこにも残さない（記録・操作履歴・ログに入れない）

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"gyomu/app/internal/timeutil"
)

// Reauthenticate は、ログイン中の人（userID・loginID）のパスワードを、ログインと同じ決まりで確かめる。
//
// 返す誤りは、ログインと同じ ErrLocked（ロック中）・ErrInvalidCredentials（違う）・ErrUserInactive（利用停止）。
// 失敗はログインの失敗と同じく数え、続けて間違えると同じログイン ID がロックされる。通ったら成功として記録する（失敗の数え直し）。
func (a *Authenticator) Reauthenticate(ctx context.Context, userID int64, loginID, password, ip string) error {
	if locked, retryAfter, err := a.IsLocked(ctx, loginID); err != nil {
		return err
	} else if locked {
		a.RecordFailure(ctx, loginID, ip, FailLocked)
		return &ErrLocked{RetryAfter: retryAfter}
	}

	var (
		hash     string
		isActive int
	)
	err := a.db.Read().QueryRowContext(ctx, `
        SELECT password_hash, is_active FROM app_user
        WHERE id = ? AND login_id = ? AND deleted_at IS NULL`, userID, loginID).Scan(&hash, &isActive)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		// 同じ計算をして、応答の時間から何も分からないようにする
		EqualizeTiming(password)
		a.RecordFailure(ctx, loginID, ip, FailReauth)
		return ErrInvalidCredentials
	case err != nil:
		return fmt.Errorf("ユーザーを確認できません: %w", err)
	}

	ok, verifyErr := VerifyPassword(hash, password)
	if verifyErr != nil || !ok {
		a.RecordFailure(ctx, loginID, ip, FailReauth)
		return ErrInvalidCredentials
	}
	if isActive != 1 {
		a.RecordFailure(ctx, loginID, ip, FailInactive)
		return ErrUserInactive
	}
	a.recordSuccess(ctx, loginID, ip)
	return nil
}

// MarkReauthenticated は、このセッション（token）で、at にパスワードを確かめたことを記録する。
func (m *SessionManager) MarkReauthenticated(ctx context.Context, token string, at time.Time) error {
	res, err := m.db.Write().ExecContext(ctx,
		`UPDATE user_session SET reauth_at = ? WHERE token_hash = ? AND revoked_at IS NULL`,
		timeutil.Format(at), hashToken(token))
	if err != nil {
		return fmt.Errorf("再認証の時刻を記録できません: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNoSession
	}
	return nil
}

// ReauthAt は、このセッション（token）で最後にパスワードを確かめた時刻を返す（確かめていなければゼロ）。
func (m *SessionManager) ReauthAt(ctx context.Context, token string) (time.Time, error) {
	if token == "" {
		return time.Time{}, ErrNoSession
	}
	var at sql.NullString
	err := m.db.Read().QueryRowContext(ctx,
		`SELECT reauth_at FROM user_session WHERE token_hash = ? AND revoked_at IS NULL`, hashToken(token)).Scan(&at)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, ErrNoSession
	}
	if err != nil {
		return time.Time{}, err
	}
	if !at.Valid {
		return time.Time{}, nil
	}
	return timeutil.ParseOrZero(at.String), nil
}
