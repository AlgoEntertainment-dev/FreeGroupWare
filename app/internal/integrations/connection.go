package integrations

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"gyomu/app/internal/audit"
	"gyomu/app/internal/biz"
	"gyomu/app/internal/secretbox"
	"gyomu/app/internal/store"
	"gyomu/app/internal/timeutil"
)

// sealPurpose は、連携の秘密を封じるときの用途（ほかの用途の秘密と取り違えない）。
const sealPurpose = "integration-token/v1"

// ---------------------------------------------------------------------------
// つなぎ先の設定（管理者だけ。ハンドラで権限を確かめる）
// ---------------------------------------------------------------------------

// Connection は、つなぎ先 1 つの設定（秘密は返さない）。
type Connection struct {
	ID           int64  `json:"id"`
	Provider     string `json:"provider"`
	ProviderName string `json:"provider_name"`
	Kind         string `json:"kind"`
	Name         string `json:"name"`
	Status       string `json:"status"`
	StatusLabel  string `json:"status_label"`
	// Notice は、正直に出す状態の文（本物の接続を確かめたかどうか）
	Notice             string `json:"notice"`
	RemoteOfficeID     string `json:"remote_office_id"`
	RemoteOfficeName   string `json:"remote_office_name"`
	ClientID           string `json:"client_id"`
	HasClientSecret    bool   `json:"has_client_secret"`
	RedirectURI        string `json:"redirect_uri"`
	AuthBase           string `json:"auth_base"`
	APIBase            string `json:"api_base"`
	Scopes             string `json:"scopes"`
	APIVersion         string `json:"api_version"`
	HasAccessToken     bool   `json:"has_access_token"`
	HasRefreshToken    bool   `json:"has_refresh_token"`
	AccessExpiresAt    string `json:"access_expires_at"`
	RefreshExpiresAt   string `json:"refresh_expires_at"`
	AccessTokenExpired bool   `json:"access_token_expired"`
	LastCheckedAt      string `json:"last_checked_at"`
	LastError          string `json:"last_error"`
	Verified           bool   `json:"verified"`
	ConnectedAt        string `json:"connected_at"`
	ConnectedBy        string `json:"connected_by"`
	RevokedAt          string `json:"revoked_at"`
	RevokeReason       string `json:"revoke_reason"`
	Note               string `json:"note"`
	Version            int    `json:"version"`
	UpdatedAt          string `json:"updated_at"`
}

var connectionStatusLabels = map[string]string{
	"setup": "設定中", "authorizing": "認可の途中", "connected": "つながっています",
	"expired": "期限切れ", "revoked": "解除しました", "error": "失敗しました",
}

// ConnectionInput は設定の登録・変更。
type ConnectionInput struct {
	ID           int64  `json:"id"`
	Provider     string `json:"provider"`
	Name         string `json:"name"`
	ClientID     string `json:"client_id"`
	ClientSecret string `json:"client_secret"`
	RedirectURI  string `json:"redirect_uri"`
	// AuthBase・APIBase は、相手の入口を変えるとき（試験の模擬サーバー・相手の仕様の変更）だけ入れる
	AuthBase   string `json:"auth_base"`
	APIBase    string `json:"api_base"`
	Scopes     string `json:"scopes"`
	APIVersion string `json:"api_version"`
	Note       string `json:"note"`
	Version    int    `json:"version"`
}

// SaveConnection はつなぎ先の設定を保存する（秘密は封をして保存する）。
func (s *Service) SaveConnection(ctx context.Context, in ConnectionInput, actor biz.Actor) (int64, error) {
	def, ok := Provider(in.Provider)
	if !ok {
		return 0, biz.InvalidField("provider", "このつなぎ先は選べません。")
	}
	if !def.Available {
		return 0, biz.State("integration_not_available",
			fmt.Sprintf("%s は、まだ API でつなげません（%s）。", def.Name, def.Status),
			"いまは CSV でお渡しください。公式の条件が分かりしだい、対応を検討します。")
	}
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" {
		in.Name = def.Name
	}
	in.ClientID = strings.TrimSpace(in.ClientID)
	if in.ClientID == "" {
		return 0, biz.InvalidField("client_id", "相手のサービスで作ったアプリのクライアント ID を入れてください。")
	}
	if err := checkHTTPS("redirect_uri", in.RedirectURI, true); err != nil {
		return 0, err
	}
	authBase := firstNonEmpty(strings.TrimSpace(in.AuthBase), def.AuthBase)
	apiBase := firstNonEmpty(strings.TrimSpace(in.APIBase), def.APIBase)
	if err := checkHTTPS("auth_base", authBase, false); err != nil {
		return 0, err
	}
	if err := checkHTTPS("api_base", apiBase, false); err != nil {
		return 0, err
	}
	scopes := firstNonEmpty(strings.TrimSpace(in.Scopes), def.Scopes)
	apiVersion := firstNonEmpty(strings.TrimSpace(in.APIVersion), def.APIVersion)

	sealed := ""
	if secret := strings.TrimSpace(in.ClientSecret); secret != "" {
		v, err := secretbox.SealFor(sealPurpose, []byte(secret))
		if err != nil {
			return 0, err
		}
		sealed = v
	}

	now := s.now()
	id := in.ID
	err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		if id == 0 {
			res, err := tx.ExecContext(ctx, `
                INSERT INTO integration_connection
                    (provider, name, status, client_id, client_secret_sealed, redirect_uri, auth_base, api_base,
                     scopes, api_version, note, created_at, created_by, updated_at, updated_by)
                VALUES (?,?,'setup',?,?,?,?,?,?,?,?,?,?,?,?)`,
				in.Provider, in.Name, in.ClientID, sealed, in.RedirectURI, authBase, apiBase,
				scopes, apiVersion, in.Note, now, actor.UserID, now, actor.UserID)
			if err != nil {
				if strings.Contains(err.Error(), "UNIQUE") {
					return biz.InvalidField("provider", "このつなぎ先の設定はすでにあります。いまの設定を直してください。")
				}
				return err
			}
			if id, err = res.LastInsertId(); err != nil {
				return err
			}
		} else {
			secretSQL, args := "", []any{in.Name, in.ClientID, in.RedirectURI, authBase, apiBase, scopes, apiVersion, in.Note}
			if sealed != "" {
				secretSQL = ", client_secret_sealed = ?"
				args = append(args, sealed)
			}
			args = append(args, now, actor.UserID, id, in.Version)
			res, err := tx.ExecContext(ctx, `
                UPDATE integration_connection SET name = ?, client_id = ?, redirect_uri = ?, auth_base = ?,
                    api_base = ?, scopes = ?, api_version = ?, note = ?`+secretSQL+`,
                    updated_at = ?, updated_by = ?, version = version + 1
                WHERE id = ? AND deleted_at IS NULL AND version = ?`, args...)
			if err != nil {
				return err
			}
			if n, _ := res.RowsAffected(); n == 0 {
				return store.ErrConflict
			}
		}
		return audit.Write(ctx, tx, actor.Entry(audit.ActionSettingUpdate, "integration_connection", id,
			fmt.Sprintf("%s との連携の設定を保存しました", def.Name),
			map[string]any{"provider": in.Provider, "redirect_uri": in.RedirectURI, "scopes": scopes}))
	})
	if err != nil {
		return 0, err
	}
	return id, nil
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// checkHTTPS は、外へ出す URL が https か（試験の模擬サーバーだけ http://127.0.0.1 を許す）。
func checkHTTPS(field, raw string, required bool) error {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		if required {
			return biz.InvalidField(field, "URL を入れてください。")
		}
		return nil
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return biz.InvalidField(field, "URL が正しくありません。")
	}
	switch u.Scheme {
	case "https":
		return nil
	case "http":
		host := u.Hostname()
		if host == "127.0.0.1" || host == "localhost" || host == "::1" {
			return nil
		}
	}
	return biz.InvalidField(field, "https で始まる URL を入れてください（暗号化されない通信では、秘密を送りません）。")
}

// Connections はつなぎ先の一覧（解除したものも残す）。
func (s *Service) Connections(ctx context.Context) ([]Connection, error) {
	rows, err := s.db.Read().QueryContext(ctx, connectionSelect+`
        WHERE c.deleted_at IS NULL ORDER BY c.provider`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []Connection{}
	for rows.Next() {
		c, err := scanConnection(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *c)
	}
	return out, rows.Err()
}

// ConnectionByID はつなぎ先 1 つ。
func (s *Service) ConnectionByID(ctx context.Context, id int64) (*Connection, error) {
	row := s.db.Read().QueryRowContext(ctx, connectionSelect+` WHERE c.id = ? AND c.deleted_at IS NULL`, id)
	c, err := scanConnection(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, store.ErrNotFound
	}
	return c, err
}

const connectionSelect = `
    SELECT c.id, c.provider, c.name, c.status, c.remote_office_id, c.remote_office_name, c.client_id,
           c.client_secret_sealed <> '', c.redirect_uri, c.auth_base, c.api_base, c.scopes, c.api_version,
           c.access_token_sealed <> '', c.refresh_token_sealed <> '', COALESCE(c.access_expires_at, ''),
           COALESCE(c.refresh_expires_at, ''), COALESCE(c.last_checked_at, ''), c.last_error, c.verified,
           COALESCE(c.connected_at, ''), COALESCE(u.display_name, ''), COALESCE(c.revoked_at, ''),
           c.revoke_reason, c.note, c.version, c.updated_at
    FROM integration_connection c LEFT JOIN app_user u ON u.id = c.connected_by`

func scanConnection(sc rowScanner) (*Connection, error) {
	var c Connection
	var hasSecret, hasAccess, hasRefresh, verified int
	if err := sc.Scan(&c.ID, &c.Provider, &c.Name, &c.Status, &c.RemoteOfficeID, &c.RemoteOfficeName, &c.ClientID,
		&hasSecret, &c.RedirectURI, &c.AuthBase, &c.APIBase, &c.Scopes, &c.APIVersion,
		&hasAccess, &hasRefresh, &c.AccessExpiresAt, &c.RefreshExpiresAt, &c.LastCheckedAt, &c.LastError, &verified,
		&c.ConnectedAt, &c.ConnectedBy, &c.RevokedAt, &c.RevokeReason, &c.Note, &c.Version, &c.UpdatedAt); err != nil {
		return nil, err
	}
	c.HasClientSecret, c.HasAccessToken, c.HasRefreshToken, c.Verified =
		hasSecret != 0, hasAccess != 0, hasRefresh != 0, verified != 0
	c.ProviderName = ProviderName(c.Provider)
	if def, ok := Provider(c.Provider); ok {
		c.Kind = def.Kind
	}
	c.StatusLabel = connectionStatusLabels[c.Status]
	c.Notice = PreparationNotice
	if c.Verified {
		c.Notice = "本物の相手につないで確かめました。"
	}
	if c.AccessExpiresAt != "" {
		if t, err := timeutil.Parse(c.AccessExpiresAt); err == nil {
			c.AccessTokenExpired = !t.After(timeutil.Now())
		}
	}
	return &c, nil
}

// ---------------------------------------------------------------------------
// 認可（OAuth 2.0 認可コード + PKCE）
// ---------------------------------------------------------------------------

// AuthStart は、認可の画面の URL と state。
type AuthStart struct {
	URL   string `json:"url"`
	State string `json:"state"`
	// Notice は、画面に出す案内（相手のサイトで許可したあと、戻ってきたコードをここへ貼る）
	Notice string `json:"notice"`
}

// StartAuthorization は、相手の認可の画面へ送るための URL を作る（state と PKCE を保存する）。
//
// 親機だけで使えるように、相手からの戻りを親機で受けず、
// **画面が受け取った認可コードを利用者が貼る**形にしている（外から親機へ接続させない）。
func (s *Service) StartAuthorization(ctx context.Context, id int64, actor biz.Actor) (*AuthStart, error) {
	c, err := s.ConnectionByID(ctx, id)
	if err != nil {
		return nil, err
	}
	if c.ClientID == "" || c.RedirectURI == "" {
		return nil, biz.State("integration_setup_incomplete",
			"クライアント ID とリダイレクト URI を先に入れてください。",
			"相手のサービスの開発者向けの画面で作ったアプリの値を入れてください。")
	}
	p, err := NewPKCE()
	if err != nil {
		return nil, err
	}
	state, err := randomState()
	if err != nil {
		return nil, err
	}
	sealed, err := secretbox.SealFor(sealPurpose, []byte(p.Verifier))
	if err != nil {
		return nil, err
	}
	now := timeutil.Now()
	err = s.db.Tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx,
			`DELETE FROM integration_auth_request WHERE connection_id = ? OR expires_at < ?`,
			id, timeutil.Format(now)); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
            INSERT INTO integration_auth_request (state, connection_id, verifier_sealed, redirect_uri, created_at, expires_at, created_by)
            VALUES (?,?,?,?,?,?,?)`,
			state, id, sealed, c.RedirectURI, timeutil.Format(now), timeutil.Format(now.Add(15*time.Minute)), actor.UserID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx,
			`UPDATE integration_connection SET status = 'authorizing', updated_at = ?, updated_by = ?, version = version + 1
             WHERE id = ?`, s.now(), actor.UserID, id); err != nil {
			return err
		}
		return audit.Write(ctx, tx, actor.Entry(audit.ActionSettingUpdate, "integration_connection", id,
			fmt.Sprintf("%s の連携の認可を始めました", c.ProviderName), map[string]any{"provider": c.Provider}))
	})
	if err != nil {
		return nil, err
	}
	return &AuthStart{
		URL:   AuthorizeURL(c.AuthBase, c.ClientID, c.RedirectURI, c.Scopes, state, p),
		State: state,
		Notice: "この URL を開いて、相手のサービスの画面で許可してください。" +
			"許可のあとに表示（またはリダイレクト先の URL に付く）される認可コードを、次の欄に貼ってください。" +
			"15 分を過ぎると、もう一度やり直しになります。",
	}, nil
}

// CompleteAuthorization は、認可コードをトークンに換えて保存する。
func (s *Service) CompleteAuthorization(ctx context.Context, id int64, state, code string, actor biz.Actor) (*Connection, error) {
	c, err := s.ConnectionByID(ctx, id)
	if err != nil {
		return nil, err
	}
	state, code = strings.TrimSpace(state), strings.TrimSpace(code)
	if state == "" || code == "" {
		return nil, biz.InvalidField("code", "認可コードを貼ってください。")
	}
	var (
		connID       int64
		sealed       string
		redirect     string
		expires      string
		used         sql.NullString
		verifierText []byte
	)
	err = s.db.Read().QueryRowContext(ctx, `
        SELECT connection_id, verifier_sealed, redirect_uri, expires_at, used_at
        FROM integration_auth_request WHERE state = ?`, state).Scan(&connID, &sealed, &redirect, &expires, &used)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && connID != id) {
		return nil, biz.State("integration_state_mismatch",
			"認可のやり取りが確かめられませんでした。",
			"「連携を始める」からやり直してください（戻りの state が合いません）。")
	}
	if err != nil {
		return nil, err
	}
	if used.Valid && used.String != "" {
		return nil, biz.State("integration_state_used",
			"この認可コードはすでに使われています。", "「連携を始める」からやり直してください。")
	}
	if t, perr := timeutil.Parse(expires); perr == nil && !t.After(timeutil.Now()) {
		return nil, biz.State("integration_state_expired",
			"認可の待ち時間（15 分）を過ぎました。", "「連携を始める」からやり直してください。")
	}
	if verifierText, err = secretbox.OpenFor(sealPurpose, sealed); err != nil {
		return nil, biz.State("integration_secret_unreadable",
			"この PC では、保存してある認可の秘密を戻せませんでした。",
			"「連携を始める」からやり直してください（別の PC で作った秘密は使えません）。")
	}
	secret, err := s.clientSecret(ctx, id)
	if err != nil {
		return nil, err
	}
	def, _ := Provider(c.Provider)
	tokenURL := s.tokenURL(c, def)
	tok, err := s.exchangeCode(ctx, tokenURL, c.ClientID, secret, code, redirect, string(verifierText))
	if err != nil {
		_ = s.noteConnectionError(ctx, id, err.Error())
		return nil, err
	}
	if err := s.storeToken(ctx, id, tok, actor); err != nil {
		return nil, err
	}
	if _, err := s.db.Write().ExecContext(ctx,
		`UPDATE integration_auth_request SET used_at = ? WHERE state = ?`, s.now(), state); err != nil {
		return nil, err
	}
	return s.ConnectionByID(ctx, id)
}

func (s *Service) tokenURL(c *Connection, def ProviderDef) string {
	if c.AuthBase != "" && c.AuthBase != def.AuthBase {
		// 入口を差し替えているとき（模擬サーバー・相手の仕様の変更）は、同じ入口の /token を使う
		if i := strings.LastIndex(c.AuthBase, "/"); i > 0 {
			return c.AuthBase[:i] + "/token"
		}
	}
	return def.TokenURL
}

func (s *Service) revokeURL(c *Connection, def ProviderDef) string {
	if c.AuthBase != "" && c.AuthBase != def.AuthBase {
		if i := strings.LastIndex(c.AuthBase, "/"); i > 0 {
			return c.AuthBase[:i] + "/revoke"
		}
	}
	return def.RevokeURL
}

// storeToken は、もらったトークンを封をして保存する。
func (s *Service) storeToken(ctx context.Context, id int64, tok *Token, actor biz.Actor) error {
	access, err := secretbox.SealFor(sealPurpose, []byte(tok.AccessToken))
	if err != nil {
		return err
	}
	refresh := ""
	if tok.RefreshToken != "" {
		if refresh, err = secretbox.SealFor(sealPurpose, []byte(tok.RefreshToken)); err != nil {
			return err
		}
	}
	now := timeutil.Now()
	accessExp := ""
	if tok.ExpiresIn > 0 {
		accessExp = timeutil.Format(now.Add(time.Duration(tok.ExpiresIn) * time.Second))
	}
	refreshExp := ""
	if tok.RefreshExpiresIn > 0 {
		refreshExp = timeutil.Format(now.Add(time.Duration(tok.RefreshExpiresIn) * time.Second))
	}
	return s.db.Tx(ctx, func(tx *sql.Tx) error {
		set := `access_token_sealed = ?, access_expires_at = ?, status = 'connected', last_error = '',
                last_checked_at = ?, connected_at = COALESCE(connected_at, ?), connected_by = COALESCE(connected_by, ?),
                revoked_at = NULL, revoke_reason = '', updated_at = ?, updated_by = ?, version = version + 1`
		args := []any{access, nullIfEmpty(accessExp), s.now(), s.now(), actor.UserID, s.now(), actor.UserID}
		if refresh != "" {
			set = `refresh_token_sealed = ?, refresh_expires_at = ?, ` + set
			args = append([]any{refresh, nullIfEmpty(refreshExp)}, args...)
		}
		if tok.CompanyID != "" {
			set += `, remote_office_id = ?`
			args = append(args, tok.CompanyID)
		}
		args = append(args, id)
		if _, err := tx.ExecContext(ctx, `UPDATE integration_connection SET `+set+` WHERE id = ?`, args...); err != nil {
			return err
		}
		return audit.Write(ctx, tx, actor.Entry(audit.ActionSettingUpdate, "integration_connection", id,
			"連携のトークンを受け取りました（トークンそのものは記録しません）",
			map[string]any{"expires_in": tok.ExpiresIn, "scope": tok.Scope}))
	})
}

func nullIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func (s *Service) clientSecret(ctx context.Context, id int64) (string, error) {
	var sealed string
	if err := s.db.Read().QueryRowContext(ctx,
		`SELECT client_secret_sealed FROM integration_connection WHERE id = ?`, id).Scan(&sealed); err != nil {
		return "", err
	}
	if sealed == "" {
		return "", nil
	}
	raw, err := secretbox.OpenFor(sealPurpose, sealed)
	if err != nil {
		return "", biz.State("integration_secret_unreadable",
			"この PC では、保存してあるクライアントシークレットを戻せませんでした。",
			"連携の設定で、シークレットを入れ直してください（別の PC で作った秘密は使えません）。")
	}
	return string(raw), nil
}

// accessToken は、使えるアクセストークンを返す（期限が近ければ、リフレッシュして保存し直す）。
func (s *Service) accessToken(ctx context.Context, id int64, actor biz.Actor) (string, error) {
	var accessSealed, refreshSealed, accessExp string
	err := s.db.Read().QueryRowContext(ctx, `
        SELECT access_token_sealed, refresh_token_sealed, COALESCE(access_expires_at, '')
        FROM integration_connection WHERE id = ? AND deleted_at IS NULL`, id).
		Scan(&accessSealed, &refreshSealed, &accessExp)
	if errors.Is(err, sql.ErrNoRows) {
		return "", store.ErrNotFound
	}
	if err != nil {
		return "", err
	}
	if accessSealed == "" {
		return "", biz.State("integration_not_connected",
			"まだ相手のサービスとつながっていません。", "「連携を始める」から認可をしてください。")
	}
	fresh := true
	if accessExp != "" {
		if t, perr := timeutil.Parse(accessExp); perr == nil {
			// 残りが 5 分を切っていれば、先に取り直す
			fresh = t.After(timeutil.Now().Add(5 * time.Minute))
		}
	}
	if fresh {
		raw, oerr := secretbox.OpenFor(sealPurpose, accessSealed)
		if oerr == nil {
			return string(raw), nil
		}
	}
	if refreshSealed == "" {
		return "", biz.State("integration_token_expired",
			"アクセストークンの期限が切れました。", "「連携を始める」からもう一度認可をしてください。")
	}
	raw, err := secretbox.OpenFor(sealPurpose, refreshSealed)
	if err != nil {
		return "", biz.State("integration_secret_unreadable",
			"この PC では、保存してあるトークンを戻せませんでした。",
			"「連携を始める」からもう一度認可をしてください（別の PC で作った秘密は使えません）。")
	}
	c, err := s.ConnectionByID(ctx, id)
	if err != nil {
		return "", err
	}
	secret, err := s.clientSecret(ctx, id)
	if err != nil {
		return "", err
	}
	def, _ := Provider(c.Provider)
	tok, err := s.refresh(ctx, s.tokenURL(c, def), c.ClientID, secret, string(raw))
	if err != nil {
		_ = s.noteConnectionError(ctx, id, err.Error())
		return "", err
	}
	// freee はリフレッシュのたびに新しいリフレッシュトークンを出し、前のものは失効する。必ず保存し直す
	if err := s.storeToken(ctx, id, tok, actor); err != nil {
		return "", err
	}
	return tok.AccessToken, nil
}

func (s *Service) noteConnectionError(ctx context.Context, id int64, msg string) error {
	if len([]rune(msg)) > 400 {
		msg = string([]rune(msg)[:400])
	}
	_, err := s.db.Write().ExecContext(ctx, `
        UPDATE integration_connection SET status = 'error', last_error = ?, last_checked_at = ?,
            updated_at = ?, version = version + 1 WHERE id = ?`, msg, s.now(), s.now(), id)
	return err
}

// Disconnect は連携を解除し、相手にトークンを失効させ、こちらからも消す。
func (s *Service) Disconnect(ctx context.Context, id int64, reason string, actor biz.Actor) error {
	c, err := s.ConnectionByID(ctx, id)
	if err != nil {
		return err
	}
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return biz.InvalidField("reason", "解除の理由を入れてください（操作の記録に残します）。")
	}
	def, _ := Provider(c.Provider)
	secret, _ := s.clientSecret(ctx, id)
	revokeErr := ""
	for _, field := range []string{"access_token_sealed", "refresh_token_sealed"} {
		var sealed string
		if err := s.db.Read().QueryRowContext(ctx,
			`SELECT `+field+` FROM integration_connection WHERE id = ?`, id).Scan(&sealed); err != nil || sealed == "" {
			continue
		}
		raw, oerr := secretbox.OpenFor(sealPurpose, sealed)
		if oerr != nil {
			continue
		}
		if err := s.revoke(ctx, s.revokeURL(c, def), c.ClientID, secret, string(raw)); err != nil {
			revokeErr = err.Error()
		}
	}
	// 相手に失効を頼めなくても、こちらのトークンは必ず消す（残したままにしない）
	return s.db.Tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `
            UPDATE integration_connection SET status = 'revoked', access_token_sealed = '', refresh_token_sealed = '',
                access_expires_at = NULL, refresh_expires_at = NULL, revoked_at = ?, revoked_by = ?, revoke_reason = ?,
                last_error = ?, updated_at = ?, updated_by = ?, version = version + 1 WHERE id = ?`,
			s.now(), actor.UserID, reason, revokeErr, s.now(), actor.UserID, id); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM integration_auth_request WHERE connection_id = ?`, id); err != nil {
			return err
		}
		return audit.Write(ctx, tx, actor.Entry(audit.ActionSettingUpdate, "integration_connection", id,
			fmt.Sprintf("%s との連携を解除しました", c.ProviderName),
			map[string]any{"reason": reason, "revoke_error": revokeErr}))
	})
}

// ---------------------------------------------------------------------------
// 社員コードの対応付け
// ---------------------------------------------------------------------------

// EmployeeMap は社員 1 人分の対応付け。
type EmployeeMap struct {
	EmployeeID int64  `json:"employee_id"`
	EmployeeNo string `json:"employee_no"`
	Name       string `json:"name"`
	Department string `json:"department"`
	RemoteID   string `json:"remote_id"`
	RemoteNo   string `json:"remote_no"`
	RemoteName string `json:"remote_name"`
}

// EmployeeMaps は、そのつなぎ先の社員の対応付けを返す（対応の無い社員も並べる）。
func (s *Service) EmployeeMaps(ctx context.Context, connectionID int64) ([]EmployeeMap, error) {
	rows, err := s.db.Read().QueryContext(ctx, `
        SELECT e.id, e.employee_no, e.last_name || ' ' || e.first_name, COALESCE(d.name, ''),
               COALESCE(m.remote_id, ''), COALESCE(m.remote_no, ''), COALESCE(m.remote_name, '')
        FROM employee e
        LEFT JOIN department d ON d.id = e.department_id
        LEFT JOIN integration_employee_map m ON m.employee_id = e.id AND m.connection_id = ?
        WHERE e.deleted_at IS NULL AND e.status <> 'retired'
        ORDER BY e.employee_no`, connectionID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []EmployeeMap{}
	for rows.Next() {
		var m EmployeeMap
		if err := rows.Scan(&m.EmployeeID, &m.EmployeeNo, &m.Name, &m.Department,
			&m.RemoteID, &m.RemoteNo, &m.RemoteName); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// SaveEmployeeMaps は社員コードの対応付けをまとめて保存する。
func (s *Service) SaveEmployeeMaps(ctx context.Context, connectionID int64, maps []EmployeeMap, actor biz.Actor) error {
	now := s.now()
	return s.db.Tx(ctx, func(tx *sql.Tx) error {
		for _, m := range maps {
			remoteID := strings.TrimSpace(m.RemoteID)
			remoteNo := strings.TrimSpace(m.RemoteNo)
			if remoteID == "" && remoteNo == "" {
				if _, err := tx.ExecContext(ctx,
					`DELETE FROM integration_employee_map WHERE connection_id = ? AND employee_id = ?`,
					connectionID, m.EmployeeID); err != nil {
					return err
				}
				continue
			}
			if _, err := tx.ExecContext(ctx, `
                INSERT INTO integration_employee_map
                    (connection_id, employee_id, remote_id, remote_no, remote_name, created_at, created_by, updated_at, updated_by)
                VALUES (?,?,?,?,?,?,?,?,?)
                ON CONFLICT (connection_id, employee_id) DO UPDATE SET
                    remote_id = excluded.remote_id, remote_no = excluded.remote_no,
                    remote_name = excluded.remote_name, updated_at = excluded.updated_at, updated_by = excluded.updated_by`,
				connectionID, m.EmployeeID, remoteID, remoteNo, strings.TrimSpace(m.RemoteName),
				now, actor.UserID, now, actor.UserID); err != nil {
				return err
			}
		}
		return audit.Write(ctx, tx, actor.Entry(audit.ActionSettingUpdate, "integration_connection", connectionID,
			fmt.Sprintf("連携の社員コードの対応付けを保存しました（%d 件）", len(maps)), nil))
	})
}
