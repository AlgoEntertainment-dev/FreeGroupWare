package auth

// 認証の記録（ログインの失敗と、ロックを解いた記録）。
//
// これまで、ログインの失敗は 1 回ごとに業務の操作履歴（audit_log）へ 1 行入っていた。操作履歴は消せない追記専用のため、
// 外から総当たりされると業務の記録が失敗の行で埋まる（上限も、片付けも、まとめも無かった）。
// 失敗そのものは要る（アカウントごとのロック・不正の調べ）ので、業務の記録とは別の表にまとめて残す。
//
//	決め
//	  - ログイン ID ごと・接続元ごと・理由ごとに、1 分の区切りでまとめて数える（auth_failure.count）
//	  - 接続元は、丸めた形（IPv4 は /24・IPv6 は /48）だけを残す。生の IP は残さない。
//	    同じ接続元をまとめるための印は、塩つきのハッシュの頭 16 文字（塩は 30 日ごとに入れ替える）
//	  - 90 日で片付ける。上限（既定 20000 行）を超えたら、古い行から捨てる
//	  - ロックを解いた記録は 1 年残す（だれが・だれの・なぜ・何件消したか）
//	  - ロックの数え方は変えない（ログイン ID ごと。接続元では数えない）

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"gyomu/app/internal/store"
	"gyomu/app/internal/timeutil"
)

// 失敗の理由。
const (
	FailBadPassword  = "bad_password"  // パスワードが違う
	FailUnknownLogin = "unknown_login" // そのログイン ID が無い
	FailLocked       = "locked"        // ロック中に試した
	FailInactive     = "inactive"      // 利用停止のアカウント
	FailRateLimited  = "rate_limited"  // 短い時間に多すぎる
	FailReauth       = "reauth"        // 再認証の失敗
)

// ロックを解いた理由。
const (
	UnlockAdmin         = "admin"          // 管理者が解いた
	UnlockPasswordReset = "password_reset" // パスワードの再設定で解けた
	UnlockLoginReuse    = "login_reuse"    // 同じログイン ID で新しい利用者を作った
	UnlockClockChange   = "clock_change"   // 時計の使い方が変わった
)

// 記録の決め。
const (
	// FailureRetention は、失敗の記録を残す期間。
	FailureRetention = 90 * 24 * time.Hour
	// UnlockRetention は、ロックを解いた記録を残す期間。
	UnlockRetention = 365 * 24 * time.Hour
	// MaxFailureRows は、失敗の記録の行数の上限（超えたら古い行から捨てる）。
	MaxFailureRows = 20000
	// SaltRotation は、接続元をまとめる塩を入れ替える間隔。
	SaltRotation = 30 * 24 * time.Hour
	// failureBucket は、まとめて数える区切り（1 分）。
	failureBucket = time.Minute
	// capEvery は、上限の確かめを行う間隔（記録の回数）。
	capEvery = 100
	// maxLoginIDBytes は、記録に残すログイン ID の長さ（接続元が決められる文で、記録を大きくさせない）。
	maxLoginIDBytes = 128
)

// UnlockReasonLabel は、ロックを解いた理由の日本語。
func UnlockReasonLabel(reason string) string {
	switch reason {
	case UnlockAdmin:
		return "管理者が解除"
	case UnlockPasswordReset:
		return "パスワードの再設定"
	case UnlockLoginReuse:
		return "同じログインIDで作り直し"
	case UnlockClockChange:
		return "テスト用の時計の切り替え"
	}
	return reason
}

// SourceNet は、接続元の IP を丸めた形にする（IPv4 は /24・IPv6 は /48）。
// 読めない値は空にする（接続元が決めた文字列を、そのまま記録に入れない）。
func SourceNet(ip string) string {
	addr := net.ParseIP(strings.TrimSpace(ip))
	if addr == nil {
		return ""
	}
	if v4 := addr.To4(); v4 != nil {
		return net.IP(append(append([]byte{}, v4[:3]...), 0)).String() + "/24"
	}
	v6 := addr.To16()
	masked := make(net.IP, net.IPv6len)
	copy(masked, v6[:6])
	return masked.String() + "/48"
}

// sourceSalt は、接続元をまとめるための塩（入れ替える）。
type sourceSalt struct {
	mu        sync.Mutex
	value     string
	createdAt time.Time
}

// current は、いまの塩を返す（無ければ作る・古ければ入れ替える）。
func (s *sourceSalt) current(ctx context.Context, db *store.DB) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := timeutil.Now()
	if s.value != "" && now.Sub(s.createdAt) < SaltRotation {
		return s.value
	}
	var salt, created string
	err := db.Read().QueryRowContext(ctx,
		`SELECT salt, created_at FROM auth_source_salt ORDER BY id DESC LIMIT 1`).Scan(&salt, &created)
	if err == nil {
		at := timeutil.ParseOrZero(created)
		if salt != "" && now.Sub(at) < SaltRotation {
			s.value, s.createdAt = salt, at
			return salt
		}
	}
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		// 乱数が取れないときは、まとめの印を付けない（記録そのものは残す）
		return ""
	}
	salt = hex.EncodeToString(buf)
	if _, err := db.Write().ExecContext(ctx,
		`INSERT INTO auth_source_salt (salt, created_at) VALUES (?, ?)`, salt, timeutil.Format(now)); err != nil {
		return ""
	}
	s.value, s.createdAt = salt, now
	return salt
}

// sourceKey は、接続元をまとめるための印（塩つきのハッシュの頭 16 文字）。
func (a *Authenticator) sourceKey(ctx context.Context, ip string) string {
	salt := a.salt.current(ctx, a.db)
	if salt == "" || ip == "" {
		return ""
	}
	mac := hmac.New(sha256.New, []byte(salt))
	_, _ = mac.Write([]byte(ip))
	return hex.EncodeToString(mac.Sum(nil))[:16]
}

// RecordFailure は、ログイン（再認証を含む）の失敗を、認証の記録に 1 件数える。
//
// 記録できなくても、ログインの処理そのものは続ける（呼ぶ側は誤りを見ない）。
func (a *Authenticator) RecordFailure(ctx context.Context, loginID, ip, reason string) {
	if reason == "" {
		reason = FailBadPassword
	}
	loginID = clip(loginID, maxLoginIDBytes)
	now := timeutil.Now()
	bucket := timeutil.Format(now.Truncate(failureBucket))
	at := timeutil.Format(now)

	var userID *int64
	var id int64
	if err := a.db.Read().QueryRowContext(ctx,
		`SELECT id FROM app_user WHERE login_id = ? AND deleted_at IS NULL`, loginID).Scan(&id); err == nil {
		userID = &id
	}
	// 区切りが、ログインに成功した時刻をまたがないようにする。
	//
	// またぐと、成功の前の失敗と後の失敗が同じ行にまとまり、count に古い分が残ったまま last_at だけが
	// 成功より後になる。countRecentFailures は last_at で絞るため、**成功で数え直されるはずの失敗が
	// もう一度数えられ、ログインできているのにロックされる**（2026-09-16 の全体の試験で実際に起きた）。
	// 成功の時刻そのものを区切りの始まりにすれば、成功の前後で別の行になる。
	var success string
	if err := a.db.Read().QueryRowContext(ctx,
		`SELECT COALESCE(MAX(attempted_at), '') FROM login_attempt WHERE login_id = ? AND succeeded = 1`,
		loginID).Scan(&success); err == nil && success >= bucket && success <= at {
		bucket = success
	}
	_, _ = a.db.Write().ExecContext(ctx, `
        INSERT INTO auth_failure (login_id, user_id, reason, source_net, source_hash, bucket_at, first_at, last_at, count)
        VALUES (?, ?, ?, ?, ?, ?, ?, ?, 1)
        ON CONFLICT(login_id, source_hash, reason, bucket_at) DO UPDATE SET
            count = count + 1, last_at = excluded.last_at,
            user_id = COALESCE(auth_failure.user_id, excluded.user_id)`,
		loginID, userID, reason, SourceNet(ip), a.sourceKey(ctx, ip), bucket, at, at)

	// ロックの判定に使う「状態」を、同じ失敗で 1 つ進める（lockstate.go）。
	// 記録（出来事）と状態は役目が違う。記録は調べるため・期限で片付ける。状態はロックを決めるため。
	_ = a.noteFailure(ctx, loginID, userID, reason)

	if a.failures.Add(1)%capEvery == 0 {
		_, _ = a.EnforceFailureCap(ctx)
	}
}

// EnforceFailureCap は、失敗の記録が上限を超えていたら、古い行から捨てる。捨てた行数を返す。
func (a *Authenticator) EnforceFailureCap(ctx context.Context) (int64, error) {
	res, err := a.db.Write().ExecContext(ctx, `
        DELETE FROM auth_failure WHERE rowid NOT IN (
            SELECT rowid FROM auth_failure ORDER BY last_at DESC, rowid DESC LIMIT ?)`, MaxFailureRows)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return n, nil
}

// clearFailures は、そのログイン ID の失敗の記録を消す。消した回数（まとめた数の合計）を返す。
func (a *Authenticator) clearFailures(ctx context.Context, loginID string) (int, error) {
	var cleared int
	if err := a.db.Read().QueryRowContext(ctx,
		`SELECT COALESCE(SUM(count), 0) FROM auth_failure WHERE login_id = ?`, loginID).Scan(&cleared); err != nil {
		return 0, err
	}
	if _, err := a.db.Write().ExecContext(ctx, `DELETE FROM auth_failure WHERE login_id = ?`, loginID); err != nil {
		return 0, err
	}
	// ロックの状態も消す（連続失敗回数と locked_until。lockstate.go）
	if err := resetLockState(ctx, a.db.Write(), loginID); err != nil {
		return 0, err
	}
	return cleared, nil
}

// UnlockBy は、ロックを解き、だれが・なぜ解いたかを認証の記録に残す。
func (a *Authenticator) UnlockBy(ctx context.Context, loginID, reason string, actorUserID int64, actorLoginID string) error {
	cleared, err := a.clearFailures(ctx, loginID)
	if err != nil {
		return err
	}
	return a.recordUnlock(ctx, loginID, reason, &actorUserID, actorLoginID, cleared)
}

// UnlockSystem は、人の操作ではない解除（パスワードの再設定・同じログイン ID の作り直しなど）を記録する。
// q には、その業務と同じトランザクションを渡せる（失敗の記録を消すのも同じ取引で行う）。
func UnlockSystem(ctx context.Context, q store.Queryer, loginID, reason string, actorUserID *int64, actorLoginID string) error {
	var cleared int
	if err := q.QueryRowContext(ctx,
		`SELECT COALESCE(SUM(count), 0) FROM auth_failure WHERE login_id = ?`, loginID).Scan(&cleared); err != nil {
		return err
	}
	if _, err := q.ExecContext(ctx, `DELETE FROM auth_failure WHERE login_id = ?`, loginID); err != nil {
		return err
	}
	// ロックの状態も同じ取引で消す（lockstate.go）
	var locked int
	if err := q.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM auth_lock_state WHERE login_id = ?`, loginID).Scan(&locked); err != nil {
		return err
	}
	if err := resetLockState(ctx, q, loginID); err != nil {
		return err
	}
	if cleared == 0 && locked == 0 && reason == UnlockLoginReuse {
		return nil // 消すものが無ければ、記録も残さない（同じログイン ID の作り直しは、ふだん何も無い）
	}
	return writeUnlock(ctx, q, loginID, reason, actorUserID, actorLoginID, cleared)
}

func (a *Authenticator) recordUnlock(ctx context.Context, loginID, reason string, actorUserID *int64, actorLoginID string, cleared int) error {
	return writeUnlock(ctx, a.db.Write(), loginID, reason, actorUserID, actorLoginID, cleared)
}

func writeUnlock(ctx context.Context, q store.Queryer, loginID, reason string, actorUserID *int64, actorLoginID string, cleared int) error {
	var userID *int64
	var id int64
	if err := q.QueryRowContext(ctx,
		`SELECT id FROM app_user WHERE login_id = ? AND deleted_at IS NULL`, loginID).Scan(&id); err == nil {
		userID = &id
	}
	if _, err := q.ExecContext(ctx, `
        INSERT INTO auth_unlock (login_id, user_id, actor_user_id, actor_login_id, reason, cleared, unlocked_at)
        VALUES (?, ?, ?, ?, ?, ?, ?)`,
		clip(loginID, maxLoginIDBytes), userID, actorUserID, clip(actorLoginID, maxLoginIDBytes),
		reason, cleared, timeutil.NowString()); err != nil {
		return fmt.Errorf("ロックの解除を記録できません: %w", err)
	}
	return nil
}

// ---------------------------------------------------------------------------
// 片付け
// ---------------------------------------------------------------------------

// CleanupSecurityRecords は、期限の切れた認証の記録を片付け、上限を当てる。
func (a *Authenticator) CleanupSecurityRecords(ctx context.Context) (int64, error) {
	now := timeutil.Now()
	var total int64
	del := func(query string, args ...any) error {
		res, err := a.db.Write().ExecContext(ctx, query, args...)
		if err != nil {
			return err
		}
		n, _ := res.RowsAffected()
		total += n
		return nil
	}
	if err := del(`DELETE FROM auth_failure WHERE last_at < ?`, timeutil.Format(now.Add(-FailureRetention))); err != nil {
		return total, err
	}
	if err := del(`DELETE FROM auth_unlock WHERE unlocked_at < ?`, timeutil.Format(now.Add(-UnlockRetention))); err != nil {
		return total, err
	}
	// 入れ替えた古い塩は、その塩で作った記録が消えたあとに片付ける
	if err := del(`DELETE FROM auth_source_salt WHERE created_at < ? AND id <> (SELECT MAX(id) FROM auth_source_salt)`,
		timeutil.Format(now.Add(-(FailureRetention + SaltRotation)))); err != nil {
		return total, err
	}
	n, err := a.EnforceFailureCap(ctx)
	return total + n, err
}

// ---------------------------------------------------------------------------
// 集計（管理者へ知らせる・画面に出す）
// ---------------------------------------------------------------------------

// AccountFailures は、ログイン ID ごとの失敗のまとめ。
type AccountFailures struct {
	LoginID     string `json:"login_id"`
	UserID      *int64 `json:"user_id"`
	DisplayName string `json:"display_name,omitempty"`
	Count       int    `json:"count"`
	Sources     int    `json:"sources"`
	FirstAt     string `json:"first_at"`
	LastAt      string `json:"last_at"`
	Locked      bool   `json:"locked"`
	// Known は、いまも居るログイン ID か（居ないログイン ID への総当たりを見分ける）
	Known bool `json:"known"`
}

// SourceFailures は、接続元ごとの失敗のまとめ。
type SourceFailures struct {
	SourceNet string `json:"source_net"`
	Count     int    `json:"count"`
	Accounts  int    `json:"accounts"`
	FirstAt   string `json:"first_at"`
	LastAt    string `json:"last_at"`
}

// SourceBurst は、その接続元から since 以降にあった失敗の回数と、相手にしたアカウントの数。
func (a *Authenticator) SourceBurst(ctx context.Context, ip string, since time.Time) (count, accounts int, err error) {
	key := a.sourceKey(ctx, ip)
	if key == "" {
		return 0, 0, nil
	}
	err = a.db.Read().QueryRowContext(ctx, `
        SELECT COALESCE(SUM(count), 0), COUNT(DISTINCT login_id)
        FROM auth_failure WHERE source_hash = ? AND last_at >= ?`,
		key, timeutil.Format(since)).Scan(&count, &accounts)
	return count, accounts, err
}

// ListAccountFailures は、ログイン ID ごとの失敗のまとめを、多い順に返す。
// onlyUsers に利用者 ID を渡すと、その人たちの分だけを返す（範囲の外の人を出さない）。unknown は、居ないログイン ID を含めるか。
func (a *Authenticator) ListAccountFailures(ctx context.Context, since time.Time, onlyUsers []int64, unknown bool, limit int) ([]AccountFailures, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	where := []string{"f.last_at >= ?"}
	args := []any{timeutil.Format(since)}
	if onlyUsers != nil {
		if len(onlyUsers) == 0 && !unknown {
			return []AccountFailures{}, nil
		}
		var cond []string
		if len(onlyUsers) > 0 {
			ph := make([]string, len(onlyUsers))
			for i, id := range onlyUsers {
				ph[i] = "?"
				args = append(args, id)
			}
			cond = append(cond, "f.user_id IN ("+strings.Join(ph, ",")+")")
		}
		if unknown {
			cond = append(cond, "f.user_id IS NULL")
		}
		where = append(where, "("+strings.Join(cond, " OR ")+")")
	} else if !unknown {
		where = append(where, "f.user_id IS NOT NULL")
	}
	args = append(args, limit)

	rows, err := a.db.Read().QueryContext(ctx, `
        SELECT f.login_id, MAX(f.user_id), COALESCE(SUM(f.count), 0), COUNT(DISTINCT f.source_hash),
               MIN(f.first_at), MAX(f.last_at), COALESCE(MAX(u.display_name), '')
        FROM auth_failure f
        LEFT JOIN app_user u ON u.id = f.user_id AND u.deleted_at IS NULL
        WHERE `+strings.Join(where, " AND ")+`
        GROUP BY f.login_id
        ORDER BY SUM(f.count) DESC, MAX(f.last_at) DESC
        LIMIT ?`, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []AccountFailures{}
	for rows.Next() {
		var it AccountFailures
		if err := rows.Scan(&it.LoginID, &it.UserID, &it.Count, &it.Sources, &it.FirstAt, &it.LastAt, &it.DisplayName); err != nil {
			return nil, err
		}
		it.Known = it.UserID != nil
		if locked, _, err := a.IsLocked(ctx, it.LoginID); err == nil {
			it.Locked = locked
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

// ListSourceFailures は、接続元ごとの失敗のまとめを、多い順に返す（丸めた接続元。全社を任された人だけに出す）。
func (a *Authenticator) ListSourceFailures(ctx context.Context, since time.Time, limit int) ([]SourceFailures, error) {
	if limit <= 0 || limit > 200 {
		limit = 20
	}
	rows, err := a.db.Read().QueryContext(ctx, `
        SELECT COALESCE(NULLIF(source_net, ''), '（不明）'), COALESCE(SUM(count), 0), COUNT(DISTINCT login_id),
               MIN(first_at), MAX(last_at)
        FROM auth_failure WHERE last_at >= ?
        GROUP BY source_net
        ORDER BY SUM(count) DESC, MAX(last_at) DESC
        LIMIT ?`, timeutil.Format(since), limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []SourceFailures{}
	for rows.Next() {
		var it SourceFailures
		if err := rows.Scan(&it.SourceNet, &it.Count, &it.Accounts, &it.FirstAt, &it.LastAt); err != nil {
			return nil, err
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

// UnlockRow は、ロックを解いた記録の 1 行。
type UnlockRow struct {
	ID          int64  `json:"id"`
	LoginID     string `json:"login_id"`
	UserID      *int64 `json:"user_id"`
	ActorLogin  string `json:"actor_login_id"`
	Reason      string `json:"reason"`
	ReasonLabel string `json:"reason_label"`
	Cleared     int    `json:"cleared"`
	UnlockedAt  string `json:"unlocked_at"`
}

// ListUnlocks は、ロックを解いた記録を新しい順に返す（onlyUsers を渡すと、その人たちの分だけ）。
func (a *Authenticator) ListUnlocks(ctx context.Context, onlyUsers []int64, limit int) ([]UnlockRow, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	where := []string{"1=1"}
	var args []any
	if onlyUsers != nil {
		if len(onlyUsers) == 0 {
			return []UnlockRow{}, nil
		}
		ph := make([]string, len(onlyUsers))
		for i, id := range onlyUsers {
			ph[i] = "?"
			args = append(args, id)
		}
		where = append(where, "user_id IN ("+strings.Join(ph, ",")+")")
	}
	args = append(args, limit)
	rows, err := a.db.Read().QueryContext(ctx, `
        SELECT id, login_id, user_id, actor_login_id, reason, cleared, unlocked_at
        FROM auth_unlock WHERE `+strings.Join(where, " AND ")+`
        ORDER BY unlocked_at DESC, id DESC LIMIT ?`, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []UnlockRow{}
	for rows.Next() {
		var it UnlockRow
		if err := rows.Scan(&it.ID, &it.LoginID, &it.UserID, &it.ActorLogin, &it.Reason, &it.Cleared, &it.UnlockedAt); err != nil {
			return nil, err
		}
		it.ReasonLabel = UnlockReasonLabel(it.Reason)
		out = append(out, it)
	}
	return out, rows.Err()
}

// FailureRows は、いまの失敗の記録の行数（上限の残りを画面に出す）。
func (a *Authenticator) FailureRows(ctx context.Context) (int, error) {
	var n int
	err := a.db.Read().QueryRowContext(ctx, `SELECT COUNT(*) FROM auth_failure`).Scan(&n)
	return n, err
}

// failureCounter は、上限の確かめを行う間隔を数える。
type failureCounter struct{ n atomic.Uint64 }

func (c *failureCounter) Add(v uint64) uint64 { return c.n.Add(v) }

// clip は、文字の途中で切らずに n バイト以内へ縮める。
func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	cut := n
	for cut > 0 && (s[cut]&0xC0) == 0x80 {
		cut--
	}
	return s[:cut]
}
