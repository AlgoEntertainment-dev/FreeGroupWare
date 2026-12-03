// Package invite は、社員の招待のリンク（管理者が作り、本人がログイン ID とパスワードを決めて参加する）を担う。
//
// 決め（2026-09-28。マイグレーション 0104）
//   - 参加で作るのは、**この会社の利用者だけ**。会社は作らない
//   - リンクに入れる合言葉は 256 ビットの乱数。DB には **SHA-256 のハッシュだけ**を持つ（合言葉そのものは、
//     作った直後の応答で 1 回だけ返し、どこにも残さない。操作履歴にも入れない）
//   - 1 回だけ使える（使った印は、利用者を作るのと同じ取引の中で、条件つきの更新で立てる）
//   - 期限つき（既定 72 時間。24 時間・72 時間・7 日から選ぶ。会社の既定も変えられる）
//   - 取り消せる
//
// 有効期間の既定を 72 時間（3 日）にした理由:
// アプリに同じ種類の「人へ渡すリンク」は無い。招待は、メールやチャットで本人へ渡し、本人が都合のよいときに開くため、
// 金曜の夕方に渡したリンクが月曜の朝に使えるように 3 日にした。長く置くほど漏れたときの害が大きいため、
// 選べる長さは 7 日までにする（24 時間〜7 日の範囲）。
//
// 利用者を作ってよいか（権限・範囲・付けてよい役割）の判定は、既存の利用者の追加と同じものを
// サーバー（internal/server）で当てる。このパッケージは、招待の記録だけを扱う。
package invite

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/mail"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"gyomu/app/internal/store"
	"gyomu/app/internal/timeutil"
)

const (
	// tokenBytes は、リンクの合言葉の乱数の長さ（256 ビット）。
	tokenBytes = 32
	// DefaultHours は、会社の既定を決めていないときの有効期間（時間）。
	DefaultHours = 72
	// settingDefaultHours は、会社の既定の有効期間を置く app_setting の鍵。
	settingDefaultHours = "user_invite.default_hours"
	// maxEmailBytes は、宛先のメールアドレスの長さの上限（RFC 5321 の 254 文字）。
	maxEmailBytes = 254
)

// HourChoices は、選べる有効期間（時間）。24 時間・3 日・7 日。
var HourChoices = []int{24, 72, 168}

// ValidHours は、選べる有効期間か。
func ValidHours(h int) bool {
	for _, c := range HourChoices {
		if c == h {
			return true
		}
	}
	return false
}

// HoursLabel は、有効期間の画面の言葉。
func HoursLabel(h int) string {
	if h%24 == 0 && h >= 48 {
		return strconv.Itoa(h/24) + " 日"
	}
	return strconv.Itoa(h) + " 時間"
}

// 招待が使えない理由。
var (
	// ErrNotFound は、その合言葉・番号の招待が無い（合言葉が違う・途中で切れた）。
	ErrNotFound = errors.New("招待が見つかりません")
	// ErrExpired は、期限を過ぎた。
	ErrExpired = errors.New("招待の期限が切れています")
	// ErrUsed は、すでに使われた。
	ErrUsed = errors.New("招待はすでに使われています")
	// ErrRevoked は、取り消された。
	ErrRevoked = errors.New("招待は取り消されています")
)

// State は招待の状態。
type State string

const (
	StateOpen    State = "open"
	StateExpired State = "expired"
	StateUsed    State = "used"
	StateRevoked State = "revoked"
)

// Invitation は 1 件の招待（合言葉のハッシュは持たない）。
type Invitation struct {
	ID           int64
	Email        string
	Roles        []string
	EmployeeID   *int64
	ExpiresAt    string
	CreatedAt    string
	CreatedBy    int64
	RevokedAt    string
	RevokedBy    *int64
	UsedAt       string
	UsedByUserID *int64
}

// State は、now の時点の状態（使った・取り消したが、期限切れより先）。
func (i Invitation) State(now time.Time) State {
	switch {
	case i.UsedAt != "":
		return StateUsed
	case i.RevokedAt != "":
		return StateRevoked
	case !now.Before(timeutil.ParseOrZero(i.ExpiresAt)):
		return StateExpired
	}
	return StateOpen
}

// Usable は、now の時点で使えるか（使えなければ、その理由の誤り）。
func (i Invitation) Usable(now time.Time) error {
	switch i.State(now) {
	case StateUsed:
		return ErrUsed
	case StateRevoked:
		return ErrRevoked
	case StateExpired:
		return ErrExpired
	}
	return nil
}

// ---------------------------------------------------------------------------
// 合言葉
// ---------------------------------------------------------------------------

var tokenRE = regexp.MustCompile(`^[A-Za-z0-9_-]{43}$`)

// NewToken は、リンクの合言葉（URL にそのまま入れられる 43 文字）と、そのハッシュを作る。
func NewToken() (token, hash string, err error) {
	b := make([]byte, tokenBytes)
	if _, err := rand.Read(b); err != nil {
		return "", "", fmt.Errorf("招待の合言葉を作れません: %w", err)
	}
	token = base64.RawURLEncoding.EncodeToString(b)
	return token, HashToken(token), nil
}

// HashToken は、合言葉のハッシュ（SHA-256 の 16 進）。
func HashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// WellFormed は、合言葉の形か（形の違うものは DB を引かずに断る）。
func WellFormed(token string) bool { return tokenRE.MatchString(token) }

// ---------------------------------------------------------------------------
// 宛先
// ---------------------------------------------------------------------------

// NormalizeEmail は、宛先のメールアドレスを整えて確かめる（前後の空白を取る。名前つきの形・複数の宛先は受け付けない）。
func NormalizeEmail(s string) (string, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "", errors.New("宛先のメールアドレスを入れてください。")
	}
	if len(s) > maxEmailBytes || !utf8.ValidString(s) {
		return "", errors.New("メールアドレスが長すぎます。")
	}
	if strings.ContainsAny(s, " \t\r\n,;<>\"") {
		return "", errors.New("メールアドレスは 1 件だけ、空白を入れずに書いてください（例: yamada@example.jp）。")
	}
	a, err := mail.ParseAddress(s)
	if err != nil || a.Address != s || !strings.Contains(s[strings.LastIndex(s, "@")+1:], ".") {
		return "", errors.New("メールアドレスの形になっていません（例: yamada@example.jp）。")
	}
	return s, nil
}

// ---------------------------------------------------------------------------
// 記録
// ---------------------------------------------------------------------------

// New は、新しく作る招待。
type New struct {
	Email      string
	Roles      []string
	EmployeeID *int64
	Hours      int
	CreatedBy  int64
}

// Created は、作った招待と、リンクに入れる合言葉（この 1 回だけ返す）。
type Created struct {
	ID        int64
	Token     string
	ExpiresAt string
}

// Create は招待を作る（宛先・役割・有効期間は、呼ぶ側で確かめ済みのもの）。
func Create(ctx context.Context, q store.Queryer, in New, now time.Time) (Created, error) {
	if !ValidHours(in.Hours) {
		return Created{}, fmt.Errorf("有効期間が選べる長さではありません: %d", in.Hours)
	}
	if len(in.Roles) == 0 {
		return Created{}, errors.New("役割がありません")
	}
	token, hash, err := NewToken()
	if err != nil {
		return Created{}, err
	}
	roles, err := json.Marshal(in.Roles)
	if err != nil {
		return Created{}, err
	}
	expires := timeutil.Format(now.Add(time.Duration(in.Hours) * time.Hour))
	res, err := q.ExecContext(ctx, `
        INSERT INTO user_invitation (token_hash, email, roles_json, employee_id, expires_at, created_at, created_by)
        VALUES (?, ?, ?, ?, ?, ?, ?)`,
		hash, in.Email, string(roles), in.EmployeeID, expires, timeutil.Format(now), in.CreatedBy)
	if err != nil {
		return Created{}, fmt.Errorf("招待を記録できません: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return Created{}, err
	}
	return Created{ID: id, Token: token, ExpiresAt: expires}, nil
}

const columns = `id, email, roles_json, employee_id, expires_at, created_at, created_by,
                 COALESCE(revoked_at, ''), revoked_by, COALESCE(used_at, ''), used_by_user_id`

type scanner interface {
	Scan(dest ...any) error
}

func scan(row scanner) (Invitation, error) {
	var (
		inv              Invitation
		roles            string
		emp, rvBy, usdBy sql.NullInt64
	)
	if err := row.Scan(&inv.ID, &inv.Email, &roles, &emp, &inv.ExpiresAt, &inv.CreatedAt, &inv.CreatedBy,
		&inv.RevokedAt, &rvBy, &inv.UsedAt, &usdBy); err != nil {
		return Invitation{}, err
	}
	if err := json.Unmarshal([]byte(roles), &inv.Roles); err != nil {
		return Invitation{}, fmt.Errorf("招待の役割を読めません: %w", err)
	}
	inv.EmployeeID = nullInt(emp)
	inv.RevokedBy = nullInt(rvBy)
	inv.UsedByUserID = nullInt(usdBy)
	return inv, nil
}

func nullInt(v sql.NullInt64) *int64 {
	if !v.Valid {
		return nil
	}
	x := v.Int64
	return &x
}

// Get は番号で招待を引く（無ければ ErrNotFound）。
func Get(ctx context.Context, q store.Queryer, id int64) (Invitation, error) {
	inv, err := scan(q.QueryRowContext(ctx, `SELECT `+columns+` FROM user_invitation WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Invitation{}, ErrNotFound
	}
	return inv, err
}

// FindByToken は、リンクの合言葉で招待を引く（形の違う合言葉・無い合言葉は ErrNotFound）。
// 使えるかどうか（期限・使用・取り消し）は見ない（Usable で確かめる）。
func FindByToken(ctx context.Context, q store.Queryer, token string) (Invitation, error) {
	if !WellFormed(token) {
		return Invitation{}, ErrNotFound
	}
	inv, err := scan(q.QueryRowContext(ctx, `SELECT `+columns+` FROM user_invitation WHERE token_hash = ?`, HashToken(token)))
	if errors.Is(err, sql.ErrNoRows) {
		return Invitation{}, ErrNotFound
	}
	return inv, err
}

// ListUnused は、使っていない・取り消していない招待（期限切れも含む。新しい順）。
func ListUnused(ctx context.Context, q store.Queryer) ([]Invitation, error) {
	rows, err := q.QueryContext(ctx, `SELECT `+columns+` FROM user_invitation
        WHERE used_at IS NULL AND revoked_at IS NULL ORDER BY created_at DESC, id DESC`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []Invitation{}
	for rows.Next() {
		inv, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, inv)
	}
	return out, rows.Err()
}

// HasOpenForEmployee は、その社員にひも付く、まだ使える招待があるか（同じ社員へ 2 つ作らない）。
func HasOpenForEmployee(ctx context.Context, q store.Queryer, employeeID int64, now time.Time) (bool, error) {
	var n int
	err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM user_invitation
        WHERE employee_id = ? AND used_at IS NULL AND revoked_at IS NULL AND expires_at > ?`,
		employeeID, timeutil.Format(now)).Scan(&n)
	return n > 0, err
}

// Revoke は招待を取り消す（使った・取り消した招待は、その理由の誤り。期限切れは取り消せる〈一覧から外すため〉）。
func Revoke(ctx context.Context, q store.Queryer, id, by int64, now time.Time) error {
	res, err := q.ExecContext(ctx, `UPDATE user_invitation SET revoked_at = ?, revoked_by = ?
        WHERE id = ? AND used_at IS NULL AND revoked_at IS NULL`, timeutil.Format(now), by, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 1 {
		return nil
	}
	inv, err := Get(ctx, q, id)
	if err != nil {
		return err
	}
	if inv.UsedAt != "" {
		return ErrUsed
	}
	return ErrRevoked
}

// MarkUsed は、招待を使った印を立てる（使えるときだけ。同じ取引の中で利用者を作る）。
// 同時に 2 人が同じリンクで参加しても、印を立てられるのは 1 人だけ（もう 1 人は、その理由の誤り）。
func MarkUsed(ctx context.Context, q store.Queryer, id, userID int64, now time.Time) error {
	at := timeutil.Format(now)
	res, err := q.ExecContext(ctx, `UPDATE user_invitation SET used_at = ?, used_by_user_id = ?
        WHERE id = ? AND used_at IS NULL AND revoked_at IS NULL AND expires_at > ?`, at, userID, id, at)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 1 {
		return nil
	}
	inv, err := Get(ctx, q, id)
	if err != nil {
		return err
	}
	if e := inv.Usable(now); e != nil {
		return e
	}
	return ErrUsed
}

// ---------------------------------------------------------------------------
// 会社の既定の有効期間
// ---------------------------------------------------------------------------

// DefaultHoursSetting は、会社の既定の有効期間（決めていない・読めない値なら DefaultHours）。
func DefaultHoursSetting(ctx context.Context, q store.Queryer) (int, error) {
	var v string
	err := q.QueryRowContext(ctx, `SELECT value FROM app_setting WHERE key = ?`, settingDefaultHours).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return DefaultHours, nil
	}
	if err != nil {
		return 0, err
	}
	h, err := strconv.Atoi(strings.TrimSpace(v))
	if err != nil || !ValidHours(h) {
		return DefaultHours, nil
	}
	return h, nil
}

// SaveDefaultHours は、会社の既定の有効期間を決める（選べる長さだけ）。
func SaveDefaultHours(ctx context.Context, q store.Queryer, hours int, by int64, now time.Time) error {
	if !ValidHours(hours) {
		return fmt.Errorf("有効期間が選べる長さではありません: %d", hours)
	}
	_, err := q.ExecContext(ctx, `
        INSERT INTO app_setting (key, value, updated_at, updated_by) VALUES (?, ?, ?, ?)
        ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at, updated_by = excluded.updated_by`,
		settingDefaultHours, strconv.Itoa(hours), timeutil.Format(now), by)
	return err
}
