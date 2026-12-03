package integrations

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"gyomu/app/internal/biz"
)

// ---------------------------------------------------------------------------
// OAuth 2.0 認可コード + PKCE（利用者の依頼 §13「OAuth等の公式認証」）
// ---------------------------------------------------------------------------
//
//   - ID・パスワードは預からない。認可の画面は相手のサイトで開き、戻ってきた認可コードだけを受け取る
//   - PKCE（RFC 7636・S256）を必ず使う。検証子は封をして保存し、1 回使ったら消す
//   - state はこちらで作った乱数と一致しないと受け付けない
//   - トークンは封をして保存する（DPAPI）
//   - このアプリは**外向きの HTTPS だけ**。相手から親機へ入ってくる接続は作らない
//     （認可の戻りは、親機の画面が受け取った認可コードを親機の API へ渡す形にする）

// HTTPDoer は外向きの HTTP の口（試験では模擬サーバーへ向ける）。
type HTTPDoer interface {
	Do(req *http.Request) (*http.Response, error)
}

// defaultHTTP は、外向きの HTTPS の既定の口（時間の上限つき）。
var defaultHTTP HTTPDoer = &http.Client{Timeout: 30 * time.Second}

func (s *Service) client() HTTPDoer {
	if s.http != nil {
		return s.http
	}
	return defaultHTTP
}

// PKCE は認可のたびに作る組。
type PKCE struct {
	Verifier  string
	Challenge string
	Method    string
}

// NewPKCE は PKCE の検証子と challenge（S256）を作る。
func NewPKCE() (PKCE, error) {
	raw := make([]byte, 48)
	if _, err := rand.Read(raw); err != nil {
		return PKCE{}, err
	}
	verifier := base64.RawURLEncoding.EncodeToString(raw)
	sum := sha256.Sum256([]byte(verifier))
	return PKCE{Verifier: verifier, Challenge: base64.RawURLEncoding.EncodeToString(sum[:]), Method: "S256"}, nil
}

// randomState は state（偽の戻りを断るための乱数）を作る。
func randomState() (string, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(raw), nil
}

// Token は相手から受け取ったトークン。
type Token struct {
	AccessToken  string
	RefreshToken string
	TokenType    string
	Scope        string
	// ExpiresIn はアクセストークンの残りの秒数
	ExpiresIn int
	// RefreshExpiresIn はリフレッシュトークンの残りの秒数（相手が返さなければ 0）
	RefreshExpiresIn int
	// CompanyID は freee が返す事業所の番号（相手による）
	CompanyID string
}

type tokenResponse struct {
	AccessToken      string `json:"access_token"`
	RefreshToken     string `json:"refresh_token"`
	TokenType        string `json:"token_type"`
	Scope            string `json:"scope"`
	ExpiresIn        int    `json:"expires_in"`
	RefreshExpiresIn int    `json:"refresh_token_expires_in"`
	CompanyID        any    `json:"company_id"`
	Error            string `json:"error"`
	ErrorDescription string `json:"error_description"`
}

// AuthorizeURL は、相手の認可の画面の URL を組み立てる。
func AuthorizeURL(authBase, clientID, redirectURI, scope, state string, p PKCE) string {
	u := strings.TrimRight(authBase, "/")
	q := url.Values{}
	q.Set("response_type", "code")
	q.Set("client_id", clientID)
	q.Set("redirect_uri", redirectURI)
	if scope != "" {
		q.Set("scope", scope)
	}
	q.Set("state", state)
	q.Set("code_challenge", p.Challenge)
	q.Set("code_challenge_method", p.Method)
	return u + "?" + q.Encode()
}

// exchangeCode は認可コードをトークンに換える。
func (s *Service) exchangeCode(ctx context.Context, tokenURL, clientID, clientSecret, code, redirectURI, verifier string) (*Token, error) {
	form := url.Values{}
	form.Set("grant_type", "authorization_code")
	form.Set("client_id", clientID)
	form.Set("code", code)
	form.Set("redirect_uri", redirectURI)
	form.Set("code_verifier", verifier)
	if clientSecret != "" {
		form.Set("client_secret", clientSecret)
	}
	return s.postToken(ctx, tokenURL, form)
}

// refresh は、リフレッシュトークンで新しいトークンをもらう。
//
// freee は「リフレッシュトークンは 1 回使うと失効し、そのたびに新しいものが発行される」ため、
// 受け取った新しいリフレッシュトークンを必ず保存し直す（呼び出し側の責任）。
func (s *Service) refresh(ctx context.Context, tokenURL, clientID, clientSecret, refreshToken string) (*Token, error) {
	form := url.Values{}
	form.Set("grant_type", "refresh_token")
	form.Set("client_id", clientID)
	form.Set("refresh_token", refreshToken)
	if clientSecret != "" {
		form.Set("client_secret", clientSecret)
	}
	return s.postToken(ctx, tokenURL, form)
}

func (s *Service) postToken(ctx context.Context, tokenURL string, form url.Values) (*Token, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, tokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	res, err := s.client().Do(req)
	if err != nil {
		return nil, fmt.Errorf("相手のサービスにつながりませんでした: %w", err)
	}
	defer func() { _ = res.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	var tr tokenResponse
	if err := json.Unmarshal(body, &tr); err != nil {
		return nil, fmt.Errorf("相手のサービスの答えを読めませんでした（HTTP %d）", res.StatusCode)
	}
	if res.StatusCode >= 400 || tr.Error != "" || tr.AccessToken == "" {
		msg := tr.ErrorDescription
		if msg == "" {
			msg = tr.Error
		}
		if msg == "" {
			msg = fmt.Sprintf("HTTP %d", res.StatusCode)
		}
		return nil, biz.State("integration_auth_failed",
			"相手のサービスの認証が通りませんでした（"+msg+"）。",
			"クライアント ID・シークレット・リダイレクト URI が、相手のアプリの設定と同じかを確かめてください。")
	}
	t := &Token{AccessToken: tr.AccessToken, RefreshToken: tr.RefreshToken, TokenType: tr.TokenType,
		Scope: tr.Scope, ExpiresIn: tr.ExpiresIn, RefreshExpiresIn: tr.RefreshExpiresIn}
	switch v := tr.CompanyID.(type) {
	case string:
		t.CompanyID = v
	case float64:
		t.CompanyID = fmt.Sprintf("%.0f", v)
	}
	return t, nil
}

// revoke は、相手にトークンを失効させる（連携解除）。失効の口が無い相手では nil を返す。
func (s *Service) revoke(ctx context.Context, revokeURL, clientID, clientSecret, token string) error {
	if revokeURL == "" || token == "" {
		return nil
	}
	form := url.Values{}
	form.Set("token", token)
	if clientID != "" {
		form.Set("client_id", clientID)
	}
	if clientSecret != "" {
		form.Set("client_secret", clientSecret)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, revokeURL, strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	res, err := s.client().Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = res.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 1<<16))
	if res.StatusCode >= 400 && res.StatusCode != http.StatusNotFound {
		return fmt.Errorf("相手のサービスがトークンの失効を受け付けませんでした（HTTP %d）", res.StatusCode)
	}
	return nil
}

// ---------------------------------------------------------------------------
// 送信の共通（冪等の鍵・再試行・レート制限）
// ---------------------------------------------------------------------------

// ErrRateLimited は、相手のサービスの呼び出しの上限に当たったこと（HTTP 429）。
var ErrRateLimited = errors.New("相手のサービスの呼び出しの上限に当たりました")

// apiError は、1 件の送信が失敗したときの中身。
type apiError struct {
	Status int
	Code   string
	Text   string
	// Retryable は、時間を置いて送り直せる失敗か（429・5xx・つながらない）
	Retryable bool
}

func (e *apiError) Error() string {
	if e.Text != "" {
		return e.Text
	}
	return fmt.Sprintf("HTTP %d", e.Status)
}

// classify は、HTTP の答えを「送り直せる失敗か」で分ける。
func classify(status int, body []byte) *apiError {
	e := &apiError{Status: status, Text: strings.TrimSpace(string(body))}
	if len(e.Text) > 500 {
		e.Text = e.Text[:500] + "…"
	}
	switch {
	case status == http.StatusTooManyRequests:
		e.Code, e.Retryable = "rate_limited", true
		if e.Text == "" {
			e.Text = ErrRateLimited.Error()
		}
	case status == http.StatusUnauthorized:
		e.Code = "unauthorized"
	case status == http.StatusForbidden:
		e.Code = "forbidden"
	case status == http.StatusConflict:
		e.Code = "conflict"
	case status >= 500:
		e.Code, e.Retryable = "server_error", true
	default:
		e.Code = "invalid"
	}
	return e
}

// RetryWaitSeconds は、n 回目の再試行までに置いてほしい時間（秒。少しずつ延ばす）。
// 画面の案内に使う（親機の中で待ち続けず、利用者が押し直す形にしている）。
func RetryWaitSeconds(attempt int) int {
	if attempt < 1 {
		attempt = 1
	}
	if attempt > 6 {
		attempt = 6
	}
	return 1 << uint(attempt-1) * 5
}
