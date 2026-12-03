package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"gyomu/app/internal/store"
	"gyomu/app/internal/timeutil"
)

var (
	// ErrNoSession はセッションが存在しない・失効している状態を表す。
	ErrNoSession = errors.New("ログインしていません")
	// ErrUserInactive は利用停止中のユーザーを表す。
	ErrUserInactive = errors.New("このユーザーは利用できません")
)

// SessionInfo はログイン中のセッションの情報。
type SessionInfo struct {
	ID         int64
	UserID     int64
	LoginID    string
	CreatedAt  time.Time
	ExpiresAt  time.Time
	LastSeenAt time.Time
	// MustChangePassword が true のとき、パスワード変更以外の操作を制限する。
	MustChangePassword bool
	// ReauthAt は、このセッションで直前にパスワードを確かめた時刻（再認証。確かめていなければゼロ）。
	ReauthAt time.Time
}

// MaxSessionLifetime は、ログインが続けられる上限（最初にログインしてからの長さ）。
//
// 使うたびに期限を延ばす（スライディング）ため、これが無いと、盗まれた Cookie を使い続けるかぎり
// いつまでもログインしたままになる。上限を置く。
// 上限を過ぎたら、その端末はもう一度ログインする（30 日に 1 回。ふだん使っている人にはほとんど当たらない）。
const MaxSessionLifetime = 30 * 24 * time.Hour

// SessionManager はセッションの発行と検証を行う。
type SessionManager struct {
	db          *store.DB
	idleTimeout time.Duration
	maxLifetime time.Duration
}

// NewSessionManager を作る。
func NewSessionManager(db *store.DB, idleTimeout time.Duration) *SessionManager {
	if idleTimeout <= 0 {
		idleTimeout = 12 * time.Hour
	}
	m := &SessionManager{db: db, idleTimeout: idleTimeout, maxLifetime: MaxSessionLifetime}
	// 放置の上限の方が長い設定なら、上限もそれに合わせる（設定を無視して短くしない）
	if idleTimeout > m.maxLifetime {
		m.maxLifetime = idleTimeout
	}
	return m
}

// SetMaxLifetime は、ログインが続けられる上限を変える（試験で使う）。
func (m *SessionManager) SetMaxLifetime(d time.Duration) {
	if d > 0 {
		m.maxLifetime = d
	}
}

// hashToken はトークンを保存用のハッシュへ変換する。
//
// DB にはトークン本体を保存しない。DB のファイルが流出しても、
// そこからセッションを乗っ取れないようにするため。
func hashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// newToken は推測困難なセッショントークンを生成する。
func newToken() (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("乱数を生成できません: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

// Create はセッションを作成し、Cookie に載せるトークンを返す。
func (m *SessionManager) Create(ctx context.Context, q store.Queryer, userID int64, ip, userAgent string) (string, error) {
	token, err := newToken()
	if err != nil {
		return "", err
	}
	now := timeutil.Now()

	_, err = q.ExecContext(ctx, `
        INSERT INTO user_session (token_hash, user_id, created_at, last_seen_at, expires_at, ip, user_agent)
        VALUES (?, ?, ?, ?, ?, ?, ?)`,
		hashToken(token), userID,
		timeutil.Format(now), timeutil.Format(now), timeutil.Format(now.Add(m.idleTimeout)),
		ip, truncateUA(userAgent))
	if err != nil {
		return "", fmt.Errorf("セッションを作成できません: %w", err)
	}
	return token, nil
}

// Lookup はトークンからセッションを解決する。
//
// 有効期限切れ・失効済み・利用停止ユーザーの場合はエラーを返す。
// 有効な場合は、必要に応じて有効期限を延長する（スライディング更新）。
func (m *SessionManager) Lookup(ctx context.Context, token string) (*SessionInfo, error) {
	if token == "" {
		return nil, ErrNoSession
	}

	var (
		info      SessionInfo
		createdAt string
		expiresAt string
		lastSeen  string
		revoked   sql.NullString
		reauth    sql.NullString
		isActive  int
		mustChg   int
	)

	err := m.db.Read().QueryRowContext(ctx, `
        SELECT s.id, s.user_id, u.login_id, s.created_at, s.expires_at, s.last_seen_at, s.revoked_at, s.reauth_at,
               u.is_active, u.must_change_password
        FROM user_session s
        JOIN app_user u ON u.id = s.user_id
        WHERE s.token_hash = ?`, hashToken(token)).
		Scan(&info.ID, &info.UserID, &info.LoginID, &createdAt, &expiresAt, &lastSeen, &revoked, &reauth, &isActive, &mustChg)

	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNoSession
	}
	if err != nil {
		return nil, fmt.Errorf("セッションを確認できません: %w", err)
	}

	if revoked.Valid && revoked.String != "" {
		return nil, ErrNoSession
	}
	if isActive != 1 {
		return nil, ErrUserInactive
	}

	info.ExpiresAt = timeutil.ParseOrZero(expiresAt)
	info.LastSeenAt = timeutil.ParseOrZero(lastSeen)
	info.MustChangePassword = mustChg == 1
	if reauth.Valid {
		info.ReauthAt = timeutil.ParseOrZero(reauth.String)
	}

	now := timeutil.Now()
	if !info.ExpiresAt.After(now) {
		return nil, ErrNoSession
	}
	// 最初にログインしてからの上限（MaxSessionLifetime）。使い続けても、これを過ぎたらログインし直す。
	// 盗まれた Cookie がいつまでも使えるのを防ぐ
	info.CreatedAt = timeutil.ParseOrZero(createdAt)
	deadline := info.CreatedAt.Add(m.maxLifetime)
	if !info.CreatedAt.IsZero() && !deadline.After(now) {
		// もう使えないので、記録の上でも切っておく（次からは読む前に弾ける）
		_, _ = m.db.Write().ExecContext(ctx,
			`UPDATE user_session SET revoked_at = ? WHERE id = ? AND revoked_at IS NULL`,
			timeutil.Format(now), info.ID)
		return nil, ErrNoSession
	}

	// 毎リクエストで書き込むと負荷が高いため、1 分以上経過したときだけ延長する。
	if now.Sub(info.LastSeenAt) > time.Minute {
		newExpiry := now.Add(m.idleTimeout)
		// 上限を越えては延ばさない
		if !info.CreatedAt.IsZero() && newExpiry.After(deadline) {
			newExpiry = deadline
		}
		if _, err := m.db.Write().ExecContext(ctx,
			`UPDATE user_session SET last_seen_at = ?, expires_at = ? WHERE id = ?`,
			timeutil.Format(now), timeutil.Format(newExpiry), info.ID); err != nil {
			// 延長に失敗してもログイン状態は維持する（読み取りは成功しているため）
			return &info, nil
		}
		info.LastSeenAt = now
		info.ExpiresAt = newExpiry
	}

	return &info, nil
}

// Revoke は指定のセッションを失効させる（ログアウト）。
func (m *SessionManager) Revoke(ctx context.Context, token string) error {
	_, err := m.db.Write().ExecContext(ctx,
		`UPDATE user_session SET revoked_at = ? WHERE token_hash = ? AND revoked_at IS NULL`,
		timeutil.NowString(), hashToken(token))
	return err
}

// RevokeAllForUser はそのユーザーの全セッションを失効させる。
//
// パスワード変更・パスワード再設定・ユーザー無効化のときに呼ぶ。
// 呼ばないと、乗っ取られたセッションが生き残る。
func RevokeAllForUser(ctx context.Context, q store.Queryer, userID int64) error {
	_, err := q.ExecContext(ctx,
		`UPDATE user_session SET revoked_at = ? WHERE user_id = ? AND revoked_at IS NULL`,
		timeutil.NowString(), userID)
	return err
}

// CleanupExpired は期限切れ・失効済みのセッションを削除する。
// 定期実行して肥大化を防ぐ。
func (m *SessionManager) CleanupExpired(ctx context.Context) (int64, error) {
	// 失効直後の削除は避け、しばらく残す（調査のため）
	cutoff := timeutil.Format(timeutil.Now().Add(-7 * 24 * time.Hour))
	res, err := m.db.Write().ExecContext(ctx,
		`DELETE FROM user_session WHERE expires_at < ? OR (revoked_at IS NOT NULL AND revoked_at < ?)`,
		cutoff, cutoff)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return n, nil
}

// ---------------------------------------------------------------------------
// ログイン中の端末（セッション・端末管理）
// ---------------------------------------------------------------------------

// SessionRow は、本人（や管理者）に見せるログイン中の 1 件。
//
// トークンもそのハッシュも入れない（画面へ渡すと、覗かれたときに乗っ取られる）。
type SessionRow struct {
	ID         int64
	CreatedAt  time.Time
	LastSeenAt time.Time
	ExpiresAt  time.Time
	IP         string
	UserAgent  string
	// Current が true なら、いま見ている画面のログイン（解除すると自分が出る）
	Current bool
}

// ListForUser は、そのユーザーの生きているログインを、最後に使った順で返す。
//
// currentToken は「いま見ている画面のログイン」を見分けるためだけに使う（ハッシュにして比べる）。
func (m *SessionManager) ListForUser(ctx context.Context, userID int64, currentToken string) ([]SessionRow, error) {
	rows, err := m.db.Read().QueryContext(ctx, `
        SELECT id, token_hash, created_at, last_seen_at, expires_at, ip, user_agent
        FROM user_session
        WHERE user_id = ? AND revoked_at IS NULL AND expires_at > ?
        ORDER BY last_seen_at DESC, id DESC`, userID, timeutil.NowString())
	if err != nil {
		return nil, fmt.Errorf("ログイン中の端末を取り出せません: %w", err)
	}
	defer func() { _ = rows.Close() }()

	current := ""
	if currentToken != "" {
		current = hashToken(currentToken)
	}
	out := []SessionRow{}
	for rows.Next() {
		var (
			r                            SessionRow
			hash, created, seen, expires string
		)
		if err := rows.Scan(&r.ID, &hash, &created, &seen, &expires, &r.IP, &r.UserAgent); err != nil {
			return nil, err
		}
		r.CreatedAt = timeutil.ParseOrZero(created)
		r.LastSeenAt = timeutil.ParseOrZero(seen)
		r.ExpiresAt = timeutil.ParseOrZero(expires)
		r.Current = current != "" && hash == current
		out = append(out, r)
	}
	return out, rows.Err()
}

// RevokeByID は、そのユーザーの 1 件のログインを解除する（ほかの人のものは番号を知っていても解除できない）。
// 見つからなければ false を返す。
func (m *SessionManager) RevokeByID(ctx context.Context, userID, id int64) (bool, error) {
	res, err := m.db.Write().ExecContext(ctx,
		`UPDATE user_session SET revoked_at = ? WHERE id = ? AND user_id = ? AND revoked_at IS NULL`,
		timeutil.NowString(), id, userID)
	if err != nil {
		return false, fmt.Errorf("ログインを解除できません: %w", err)
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// RevokeOthers は、いま見ている画面のログイン以外をすべて解除し、解除した件数を返す。
//
// 端末をなくしたとき・貸した端末を離れたときに、自分は出ないまま、ほかの端末だけを追い出すために使う。
func (m *SessionManager) RevokeOthers(ctx context.Context, userID int64, currentToken string) (int64, error) {
	keep := ""
	if currentToken != "" {
		keep = hashToken(currentToken)
	}
	res, err := m.db.Write().ExecContext(ctx,
		`UPDATE user_session SET revoked_at = ? WHERE user_id = ? AND revoked_at IS NULL AND token_hash <> ?`,
		timeutil.NowString(), userID, keep)
	if err != nil {
		return 0, fmt.Errorf("ほかの端末のログインを解除できません: %w", err)
	}
	n, _ := res.RowsAffected()
	return n, nil
}

// DeviceLabel は、ブラウザが名乗った文字から、利用者に分かる端末の名前を作る（例「iPhone の Safari」）。
//
// 名乗りは自由に書ける文字なので、そのまま画面へ出さず、決まった言葉に当てはめる。
// 当てはまらなければ「ほかの端末」。
func DeviceLabel(userAgent string) string {
	ua := strings.ToLower(userAgent)
	if ua == "" {
		return "不明な端末"
	}

	device := ""
	switch {
	case strings.Contains(ua, "ipad"):
		device = "iPad"
	case strings.Contains(ua, "iphone"):
		device = "iPhone"
	case strings.Contains(ua, "android"):
		device = "Android"
	case strings.Contains(ua, "windows"):
		device = "Windows"
	case strings.Contains(ua, "macintosh") || strings.Contains(ua, "mac os x"):
		device = "Mac"
	case strings.Contains(ua, "cros"):
		device = "Chromebook"
	case strings.Contains(ua, "linux"):
		device = "Linux"
	}

	browser := ""
	switch {
	case strings.Contains(ua, "edg/") || strings.Contains(ua, "edgios") || strings.Contains(ua, "edga"):
		browser = "Edge"
	case strings.Contains(ua, "crios"):
		browser = "Chrome"
	case strings.Contains(ua, "firefox") || strings.Contains(ua, "fxios"):
		browser = "Firefox"
	case strings.Contains(ua, "chrome") || strings.Contains(ua, "chromium"):
		browser = "Chrome"
	case strings.Contains(ua, "safari"):
		browser = "Safari"
	}

	switch {
	case device != "" && browser != "":
		return device + " の " + browser
	case device != "":
		return device
	case browser != "":
		return browser
	}
	return "ほかの端末"
}

// ActiveSessionCount はそのユーザーの有効なセッション数を返す。
func (m *SessionManager) ActiveSessionCount(ctx context.Context, userID int64) (int, error) {
	var n int
	err := m.db.Read().QueryRowContext(ctx, `
        SELECT COUNT(*) FROM user_session
        WHERE user_id = ? AND revoked_at IS NULL AND expires_at > ?`,
		userID, timeutil.NowString()).Scan(&n)
	return n, err
}

// truncateUA は User-Agent を保存前に切り詰める（無制限の文字列を保存しない）。
func truncateUA(s string) string {
	const max = 255
	if len(s) <= max {
		return s
	}
	return s[:max]
}
