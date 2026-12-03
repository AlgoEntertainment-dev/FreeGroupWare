package auth

// アカウントごとのロックの「状態」（2026-09-19 の持ち主の判断）。
//
// 持ち主の判断
//   - ロックの判定に要る最小の状態は、業務データベースへ持つ
//   - ただし、失敗の出来事を無期限に積み上げる作りにはしない
//   - 個々の失敗は、これまでどおり認証の記録（auth_failure）へ分けて残し、決まった期間で片付ける
//
// これまでは auth_failure（出来事の並び）を毎回数え直してロックを決めていた。その作りの困りごと:
//
//	1. 片付け（90 日）や上限（20000 行）で行が消えると、ロックの答えが変わる
//	2. 1 分の区切りと秒の丸めで、数え違いの言い訳が要った
//	3. ロック中の試みも数に入るため、いやがらせを続けられると本人がいつまでも解放されない
//
// いまは auth_lock_state に、ログイン ID ごとに 1 行だけ持つ。
//
//	fail_count      連続失敗回数（成功したら消す）
//	last_failure_at 最終失敗時刻
//	locked_until    ロックの終わり（空＝ロックしていない）
//	lock_reason     ロックの理由の分類
//
// 持たないもの: 入力されたパスワード・認証トークン・Cookie・要求の本文・出来事の並び。

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"gyomu/app/internal/store"
	"gyomu/app/internal/timeutil"
)

// LockStateRetention は、ロックが切れて失敗も止まった行を片付けるまでの猶予。
//
// ロックの判定に要るのは Lockout のあいだだけだが、画面で「さっき困っていた人」を見られるよう
// 少し長めに置く。認証の記録（auth_failure・90 日）とは別の、短い期間。
const LockStateRetention = 24 * time.Hour

// countsTowardLock は、その理由が連続失敗回数に数えるものかを返す。
//
// 数えないもの
//   - locked       … ロック中の試み。パスワードを確かめていないので、失敗ではない。
//     数えると、いやがらせを続けられたときに本人がいつまでも解放されない
//   - rate_limited … 多すぎる山を短く断っただけ。だれの資格も確かめていない
func countsTowardLock(reason string) bool {
	switch reason {
	case FailBadPassword, FailUnknownLogin, FailInactive, FailReauth:
		return true
	default:
		return false
	}
}

// LockState は、そのログイン ID のロックの状態。
type LockState struct {
	LoginID       string
	UserID        *int64
	FailCount     int
	LastFailureAt time.Time
	LockedUntil   time.Time
	LockReason    string
}

// Locked は、いまロック中かを返す。
func (s LockState) Locked(now time.Time) bool {
	return !s.LockedUntil.IsZero() && s.LockedUntil.After(now)
}

// noteFailure は、連続失敗回数を 1 つ増やし、上限に届いたらロックする。
//
// **1 つの文で済ませる**。複数のプロセス（や goroutine）から同時に失敗しても、
// 「読んでから書く」の隙間で数え落とさないため。SQLite は 1 つの文を不可分に行う。
//
// 数え直す（1 に戻す）のは次のとき。
//   - 前のロックが切れていた
//   - 最後の失敗から Lockout より長く経っていた（連続ではないため）
func (a *Authenticator) noteFailure(ctx context.Context, loginID string, userID *int64, reason string) error {
	if !countsTowardLock(reason) {
		return nil
	}
	now := timeutil.Now()
	at := timeutil.Format(now)
	windowStart := timeutil.Format(now.Add(-a.policy.Lockout))
	lockUntil := timeutil.Format(now.Add(a.policy.Lockout))
	max := a.policy.MaxFailures

	// 新しい回数の決め方（SET の中で 3 回使うので、同じ式を組み立てる）。
	// SQLite は SET の右辺を**更新前の行**で評価するので、同じ式を繰り返しても答えは変わらない。
	const fresh = `(auth_lock_state.locked_until <> '' AND auth_lock_state.locked_until <= ?)
	                OR auth_lock_state.last_failure_at < ?`
	stmt := fmt.Sprintf(`
        INSERT INTO auth_lock_state
            (login_id, user_id, fail_count, last_failure_at, locked_until, lock_reason, updated_at)
        VALUES (?, ?, 1, ?, ?, ?, ?)
        ON CONFLICT(login_id) DO UPDATE SET
            user_id = COALESCE(excluded.user_id, auth_lock_state.user_id),
            fail_count = CASE WHEN %[1]s THEN 1 ELSE auth_lock_state.fail_count + 1 END,
            last_failure_at = excluded.last_failure_at,
            locked_until = CASE
                WHEN (CASE WHEN %[1]s THEN 1 ELSE auth_lock_state.fail_count + 1 END) >= ? THEN ?
                WHEN %[1]s THEN ''
                ELSE auth_lock_state.locked_until END,
            lock_reason = CASE
                WHEN (CASE WHEN %[1]s THEN 1 ELSE auth_lock_state.fail_count + 1 END) >= ? THEN ?
                WHEN %[1]s THEN ''
                ELSE auth_lock_state.lock_reason END,
            updated_at = excluded.updated_at`, fresh)

	// 1 回目の失敗で上限に届く設定（MaxFailures = 1）にも合わせる
	newUntil, newReason := "", ""
	if max <= 1 {
		newUntil, newReason = lockUntil, reason
	}
	args := freshArgs(loginID, userID, at, newUntil, newReason, windowStart, max, lockUntil, reason)
	if _, err := a.db.Write().ExecContext(ctx, stmt, args...); err != nil {
		return fmt.Errorf("ログインの失敗を数えられません: %w", err)
	}
	return nil
}

// freshArgs は、noteFailure の文に渡す引数を、文の中の「?」の順に並べる。
//
// 文の中で fresh（数え直すか）の式を 5 回使うので、そのたびに「いまの時刻・窓の始まり」の 2 つが要る。
// 並べ違えると数え方が狂うため、ここ 1 か所にまとめる。
func freshArgs(loginID string, userID *int64, at, lockedUntil, lockReason, windowStart string,
	max int, lockUntil, reason string) []any {
	fresh := func() []any { return []any{at, windowStart} }
	args := []any{loginID, userID, at, lockedUntil, lockReason, at}
	args = append(args, fresh()...)     // fail_count の CASE
	args = append(args, fresh()...)     // locked_until の 1 つめ（内側の CASE）
	args = append(args, max, lockUntil) // 上限に届いたら、ここまでロック
	args = append(args, fresh()...)     // locked_until の 2 つめ（切れていたら空へ）
	args = append(args, fresh()...)     // lock_reason の 1 つめ（内側の CASE）
	args = append(args, max, reason)    // 上限に届いたら、その理由
	args = append(args, fresh()...)     // lock_reason の 2 つめ
	return args
}

// LoadLockState は、そのログイン ID のロックの状態を読む（無ければ空）。
func (a *Authenticator) LoadLockState(ctx context.Context, loginID string) (LockState, error) {
	return loadLockState(ctx, a.db.Read(), loginID)
}

func loadLockState(ctx context.Context, q store.Queryer, loginID string) (LockState, error) {
	s := LockState{LoginID: loginID}
	var (
		last, until, reason string
		userID              sql.NullInt64
	)
	err := q.QueryRowContext(ctx, `
        SELECT user_id, fail_count, last_failure_at, locked_until, lock_reason
        FROM auth_lock_state WHERE login_id = ?`, loginID).
		Scan(&userID, &s.FailCount, &last, &until, &reason)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return s, nil
	case err != nil:
		return s, fmt.Errorf("ログインの状態を確認できません: %w", err)
	}
	if userID.Valid {
		v := userID.Int64
		s.UserID = &v
	}
	s.LastFailureAt = timeutil.ParseOrZero(last)
	s.LockedUntil = timeutil.ParseOrZero(until)
	s.LockReason = reason
	return s, nil
}

// NoteSuccess は、ログインに成功したときに連続失敗回数とロックを消す（**記録は消さない**）。
//
// Login は自分の取引の中で resetLockState を呼ぶ。こちらは、取引の外から同じことをしたいとき
// （ほかの入口・試験）に使う。
func (a *Authenticator) NoteSuccess(ctx context.Context, loginID string) error {
	return resetLockState(ctx, a.db.Write(), loginID)
}

// resetLockState は、連続失敗回数とロックを消す（ログインに成功したとき・ロックを解いたとき）。
func resetLockState(ctx context.Context, q store.Queryer, loginID string) error {
	_, err := q.ExecContext(ctx, `DELETE FROM auth_lock_state WHERE login_id = ?`, loginID)
	return err
}

// CleanupLockStates は、ロックが切れて、しばらく失敗のない行を片付ける。
//
// ロック中の行と、まだ数えているあいだの行には手を触れない。
func (a *Authenticator) CleanupLockStates(ctx context.Context) (int64, error) {
	now := timeutil.Now()
	res, err := a.db.Write().ExecContext(ctx, `
        DELETE FROM auth_lock_state
        WHERE (locked_until = '' OR locked_until <= ?)
          AND last_failure_at < ?`,
		timeutil.Format(now), timeutil.Format(now.Add(-LockStateRetention)))
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return n, nil
}
