// Package mockapi は、給与・会計ソフトの API を**まねた**サーバー（試験用）。
//
// 本物のサービスにはつながない・つなげないため、連携の作り（認可・トークンの更新・送信・
// 冪等の鍵・レート制限・部分失敗・失効）は、このサーバーで確かめる。
//
// ここが返す中身は、相手の公開されたドキュメントから組み立てたもので、
// **本物の答えと同じであることは確かめていない**。本物の接続が確かめられたら、
// このサーバーの答えを本物に合わせて直す。
package mockapi

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
)

// Received は、受け取った要求 1 つ。
type Received struct {
	Method  string
	Path    string
	Body    map[string]any
	Auth    string
	IdemKey string
}

// Server は、まねたサーバー。
type Server struct {
	mu sync.Mutex
	ts *httptest.Server

	// AccessToken・RefreshToken は、いま有効なトークン
	accessToken  string
	refreshToken string
	// revoked は、失効させたトークン
	revoked map[string]bool
	// tokenSerial は、更新のたびに増やす番号（リフレッシュトークンが 1 回で使えなくなることをまねる）
	tokenSerial int
	// codes は、渡した認可コードと PKCE の challenge
	codes map[string]string

	// FailTimes は、次の n 回の送信を決めた HTTP の状態で断る（再試行の試験）
	failTimes  int
	failStatus int
	// seen は、冪等の鍵ごとに返した ID（同じ鍵の 2 回目は同じ ID を返す）
	seen map[string]string
	// received は受け取った要求
	received []Received
	// nextID は、作ったものに付ける番号
	nextID int
}

// New は、まねたサーバーを立ち上げる（呼び出し側が Close する）。
func New() *Server {
	s := &Server{revoked: map[string]bool{}, codes: map[string]string{}, seen: map[string]string{}, nextID: 1000}
	s.ts = httptest.NewServer(http.HandlerFunc(s.handle))
	return s
}

// Close は止める。
func (s *Server) Close() { s.ts.Close() }

// URL は入口（連携の設定の auth_base・api_base に入れる）。
func (s *Server) URL() string { return s.ts.URL }

// AuthBase は認可の入口。
func (s *Server) AuthBase() string { return s.ts.URL + "/public_api/authorize" }

// Client は、このサーバーへ向けた HTTP の口（Service.SetHTTP に渡す）。
func (s *Server) Client() *http.Client { return s.ts.Client() }

// IssueCode は、認可の画面で許可したときに相手が返す認可コードを作る（試験の中で使う）。
func (s *Server) IssueCode(code, challenge string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.codes[code] = challenge
}

// FailNext は、次の n 回の送信を、決めた HTTP の状態で断る。
func (s *Server) FailNext(n, status int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failTimes, s.failStatus = n, status
}

// Received は、受け取った要求の一覧。
func (s *Server) Received() []Received {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Received(nil), s.received...)
}

// Revoked は、そのトークンを失効させたか。
func (s *Server) Revoked(token string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.revoked[token]
}

// AccessToken は、いま有効なアクセストークン。
func (s *Server) AccessToken() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.accessToken
}

func (s *Server) handle(w http.ResponseWriter, r *http.Request) {
	body := map[string]any{}
	raw, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &body)
	}
	s.mu.Lock()
	s.received = append(s.received, Received{Method: r.Method, Path: r.URL.Path, Body: body,
		Auth: r.Header.Get("Authorization"), IdemKey: r.Header.Get("Idempotency-Key")})
	s.mu.Unlock()

	switch {
	case r.URL.Path == "/public_api/token":
		s.token(w, r, raw)
	case r.URL.Path == "/public_api/revoke":
		s.revoke(w, r, raw)
	case strings.Contains(r.URL.Path, "/work_record_summaries/"):
		s.send(w, r, "work_record_summary")
	case r.URL.Path == "/api/1/account_items":
		s.list(w, r, "account_items", []string{"売掛金", "売上高", "普通預金", "旅費交通費", "未払金", "売上返品高"})
	case r.URL.Path == "/api/1/taxes/codes":
		s.list(w, r, "taxes", []string{"課税売上10%", "課税売上8%（軽）", "対象外", "課税売上返還10%"})
	case r.URL.Path == "/api/1/manual_journals":
		s.send(w, r, "manual_journal")
	case r.URL.Path == "/journals":
		s.send(w, r, "journal")
	default:
		writeJSON(w, http.StatusNotFound, map[string]any{"message": "not found"})
	}
}

// token は、認可コード・リフレッシュトークンをトークンに換える。
func (s *Server) token(w http.ResponseWriter, r *http.Request, raw []byte) {
	if err := r.ParseForm(); err != nil {
		_ = r.Body.Close()
	}
	form := parseForm(string(raw))
	s.mu.Lock()
	defer s.mu.Unlock()
	switch form["grant_type"] {
	case "authorization_code":
		code := form["code"]
		challenge, ok := s.codes[code]
		if !ok {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_grant",
				"error_description": "認可コードが違います"})
			return
		}
		if challenge != "" && challenge != pkceChallenge(form["code_verifier"]) {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_grant",
				"error_description": "PKCE の検証子が合いません"})
			return
		}
		delete(s.codes, code)
	case "refresh_token":
		if form["refresh_token"] != s.refreshToken || s.revoked[s.refreshToken] {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_grant",
				"error_description": "リフレッシュトークンが使えません"})
			return
		}
		// freee と同じく、1 回使ったリフレッシュトークンは失効させる
		s.revoked[s.refreshToken] = true
	default:
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "unsupported_grant_type"})
		return
	}
	s.tokenSerial++
	s.accessToken = fmt.Sprintf("access-%d", s.tokenSerial)
	s.refreshToken = fmt.Sprintf("refresh-%d", s.tokenSerial)
	writeJSON(w, http.StatusOK, map[string]any{
		"access_token": s.accessToken, "refresh_token": s.refreshToken, "token_type": "bearer",
		"expires_in": 21600, "refresh_token_expires_in": 7776000, "scope": "read write",
		"company_id": 12345,
	})
}

func (s *Server) revoke(w http.ResponseWriter, _ *http.Request, raw []byte) {
	form := parseForm(string(raw))
	s.mu.Lock()
	defer s.mu.Unlock()
	s.revoked[form["token"]] = true
	writeJSON(w, http.StatusOK, map[string]any{})
}

// send は、勤怠・仕訳の受け取りをまねる。
func (s *Server) send(w http.ResponseWriter, r *http.Request, key string) {
	if !s.authorized(r) {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"message": "トークンが使えません"})
		return
	}
	s.mu.Lock()
	if s.failTimes > 0 {
		s.failTimes--
		status := s.failStatus
		s.mu.Unlock()
		writeJSON(w, status, map[string]any{"message": "まねた失敗です"})
		return
	}
	idem := r.Header.Get("Idempotency-Key")
	if idem != "" {
		if id, ok := s.seen[idem]; ok {
			s.mu.Unlock()
			writeJSON(w, http.StatusOK, map[string]any{key: map[string]any{"id": id}, "duplicated": true})
			return
		}
	}
	s.nextID++
	id := fmt.Sprintf("%d", s.nextID)
	if idem != "" {
		s.seen[idem] = id
	}
	s.mu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{key: map[string]any{"id": id}})
}

// list は、勘定科目・税区分の一覧をまねる。
func (s *Server) list(w http.ResponseWriter, r *http.Request, key string, names []string) {
	if !s.authorized(r) {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"message": "トークンが使えません"})
		return
	}
	rows := make([]map[string]any, 0, len(names))
	for i, n := range names {
		rows = append(rows, map[string]any{"id": 100 + i, "name": n})
	}
	writeJSON(w, http.StatusOK, map[string]any{key: rows})
}

func (s *Server) authorized(r *http.Request) bool {
	token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	s.mu.Lock()
	defer s.mu.Unlock()
	return token != "" && token == s.accessToken && !s.revoked[token]
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func parseForm(raw string) map[string]string {
	out := map[string]string{}
	for _, part := range strings.Split(raw, "&") {
		k, v, ok := strings.Cut(part, "=")
		if !ok {
			continue
		}
		out[unescape(k)] = unescape(v)
	}
	return out
}

func unescape(s string) string {
	s = strings.ReplaceAll(s, "+", " ")
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '%' && i+2 < len(s) {
			var n int
			if _, err := fmt.Sscanf(s[i+1:i+3], "%02x", &n); err == nil {
				b.WriteByte(byte(n))
				i += 2
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}
