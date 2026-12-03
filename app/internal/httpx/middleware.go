package httpx

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"runtime/debug"
	"strings"
	"time"

	"gyomu/app/internal/branding"
)

type ctxKey int

const (
	ctxKeyRequestID ctxKey = iota
	ctxKeyPolicy
	ctxKeyClientRequestID
)

// ---------------------------------------------------------------------------
// 要求ごとの決まり（LAN の HTTPS）
// ---------------------------------------------------------------------------

// Policy は、LAN の HTTPS で開かれた要求ごとに使う決まり。
//
// LAN の HTTPS で受けた入口（internal/server/lan_https.go）だけが入れる。
// 入らないとき（HTTP 運用）は、Secure なし・Origin は Host と比べる既定のまま動く。
type Policy struct {
	// SecureCookies は、発行する Cookie に Secure を付けるか（HTTPS で開かれているとき）。
	SecureCookies bool
}

// WithPolicy は要求の文脈に決まりを入れる。
func WithPolicy(ctx context.Context, p Policy) context.Context {
	return context.WithValue(ctx, ctxKeyPolicy, p)
}

// PolicyFrom は要求の決まりを返す（無ければ空 = ローカル版の既定）。
func PolicyFrom(r *http.Request) Policy {
	p, _ := r.Context().Value(ctxKeyPolicy).(Policy)
	return p
}

// SecureCookies は、この要求で発行する Cookie に Secure を付けるかを返す。
func SecureCookies(r *http.Request) bool { return PolicyFrom(r).SecureCookies }

// ---------------------------------------------------------------------------
// リクエスト ID
// ---------------------------------------------------------------------------

// ClientRequestIDHeader は、画面が要求ごとに付ける番号（画面の「問い合わせ番号」）。
//
// 通信が途中で切れて保存できたか分からないとき、画面はこの番号を見せる。親機はアクセスログと
// 操作履歴（request_id）に残すため、管理者は番号で「その要求が親機に届いて、記録されたか」を確かめられる。
const ClientRequestIDHeader = "X-Client-Request-Id"

// clientRequestIDMax は問い合わせ番号の長さの上限（ログを大きくされないように）。
const clientRequestIDMax = 64

var clientRequestIDRE = regexp.MustCompile(`^[A-Za-z0-9-]{8,64}$`)

// ClientRequestID は、画面が付けた問い合わせ番号を確かめて返す。形が違う・長すぎるものは使わない（空を返す）。
func ClientRequestID(v string) string {
	if len(v) > clientRequestIDMax || !clientRequestIDRE.MatchString(v) {
		return ""
	}
	return v
}

// RequestIDFrom は文脈からリクエスト ID を取り出す。
// 画面の問い合わせ番号があれば「<親機が付けた番号>/<問い合わせ番号>」（操作履歴の request_id に入り、番号で検索できる）。
func RequestIDFrom(ctx context.Context) string {
	id, _ := ctx.Value(ctxKeyRequestID).(string)
	if cid := ClientRequestIDFrom(ctx); cid != "" {
		return id + "/" + cid
	}
	return id
}

// ClientRequestIDFrom は、画面が付けた問い合わせ番号を返す（無ければ空）。
func ClientRequestIDFrom(ctx context.Context) string {
	v, _ := ctx.Value(ctxKeyClientRequestID).(string)
	return v
}

// RequestID は各リクエストへ相関 ID を付ける。
// ログと監査ログを突き合わせるために使う。画面の問い合わせ番号（X-Client-Request-Id）も文脈に入れる。
func RequestID(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := randomToken(12)
		ctx := context.WithValue(r.Context(), ctxKeyRequestID, id)
		w.Header().Set("X-Request-Id", id)
		if cid := ClientRequestID(r.Header.Get(ClientRequestIDHeader)); cid != "" {
			ctx = context.WithValue(ctx, ctxKeyClientRequestID, cid)
			w.Header().Set(ClientRequestIDHeader, cid)
		}
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// ---------------------------------------------------------------------------
// パニックの回復
// ---------------------------------------------------------------------------

// Recover は想定外の panic を 500 に変換する。
// 1 件の不具合でサーバー全体が落ちないようにする。
func Recover(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if rec := recover(); rec != nil {
				slog.Error("想定外のエラーが発生しました",
					"path", r.URL.Path,
					"method", r.Method,
					"request_id", RequestIDFrom(r.Context()),
					"panic", fmt.Sprint(rec),
					"stack", string(debug.Stack()),
				)
				WriteError(w, r, Internal(fmt.Errorf("panic: %v", rec)))
			}
		}()
		next.ServeHTTP(w, r)
	})
}

// ---------------------------------------------------------------------------
// セキュリティヘッダ
// ---------------------------------------------------------------------------

// SecurityHeaders は基本的な防御ヘッダを付ける。
func SecurityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		// 画面と API はすべて同一オリジンから配信する。
		// 外部スクリプトを読み込まないため default-src 'self' で足りる。
		// ※ 外部の中身を埋め込む枠（iframe）は使わない（広告は廃止した）。ここを緩めない。
		h.Set("Content-Security-Policy",
			"default-src 'self'; "+
				"img-src 'self' data: blob:; "+
				"style-src 'self' 'unsafe-inline'; "+
				"font-src 'self' data:; "+
				"object-src 'none'; "+
				"base-uri 'none'; "+
				"form-action 'self'; "+
				"frame-ancestors 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "same-origin")
		// この画面だけが、GPS 打刻のときに場所を尋ねられる（会社の設定で GPS 打刻を使うときだけ）。
		// マイク・カメラの直の利用は、どこにも許さない（写真の添付は「ファイルを選ぶ」と同じ道で、この決めに関わらない）
		h.Set("Permissions-Policy", "geolocation=(self), microphone=(), camera=()")
		next.ServeHTTP(w, r)
	})
}

// ---------------------------------------------------------------------------
// アクセスログ
// ---------------------------------------------------------------------------

type statusRecorder struct {
	http.ResponseWriter
	status int
	bytes  int
}

func (w *statusRecorder) WriteHeader(code int) {
	w.status = code
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusRecorder) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	n, err := w.ResponseWriter.Write(b)
	w.bytes += n
	return n, err
}

// Unwrap は、http.ResponseController が元の ResponseWriter に届くようにする（書き込みの期限の延長など）。
func (w *statusRecorder) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// AccessLog はアクセスを記録する。
//
// クエリ文字列や本文は記録しない。検索語や業務データが
// ログへ流れ込むのを防ぐため。
func AccessLog(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w}

		next.ServeHTTP(rec, r)

		if rec.status == 0 {
			rec.status = http.StatusOK
		}
		level := slog.LevelInfo
		if rec.status >= 500 {
			level = slog.LevelError
		} else if rec.status >= 400 {
			level = slog.LevelWarn
		}

		// 問い合わせ番号（画面が付けた番号）は RequestID で確かめ済みの値だけ（形の違う・長すぎる値はログに出さない）。
		// 画面が時間切れで通信を切っても、親機は処理を終えてからここで記録する（届いたかどうかを番号で確かめられる）
		ctx := r.Context()
		serverID, _ := ctx.Value(ctxKeyRequestID).(string)
		attrs := []any{
			"method", r.Method,
			"path", r.URL.Path, // クエリ文字列は含めない
			"status", rec.status,
			"bytes", rec.bytes,
			"ms", time.Since(start).Milliseconds(),
			"request_id", serverID,
		}
		if cid := ClientRequestIDFrom(ctx); cid != "" {
			attrs = append(attrs, "client_request_id", cid)
		}
		slog.Log(ctx, level, "access", attrs...)
	})
}

// ---------------------------------------------------------------------------
// CSRF 対策
// ---------------------------------------------------------------------------

// CSRFHeaderName はトークンを載せるヘッダ名。
const CSRFHeaderName = "X-CSRF-Token"

// CSRFCookieName はトークンを載せる Cookie 名。
// JavaScript から読む必要があるため HttpOnly にしない。
const CSRFCookieName = branding.CSRFCookieName

// EnsureCSRFCookie はトークンが未発行なら発行する。
func EnsureCSRFCookie(w http.ResponseWriter, r *http.Request) string {
	if c, err := r.Cookie(CSRFCookieName); err == nil && len(c.Value) >= 20 {
		return c.Value
	}
	token := randomToken(32)
	http.SetCookie(w, &http.Cookie{
		Name:     CSRFCookieName,
		Value:    token,
		Path:     "/",
		HttpOnly: false, // 画面側から読み取ってヘッダへ載せるため
		SameSite: http.SameSiteLaxMode,
		// HTTP 運用のときは Secure は付けない（LAN の HTTPS で開かれたときは付ける）。
		Secure: SecureCookies(r),
	})
	return token
}

// CSRF は状態を変える要求にトークン検証を課す。
//
// 二重送信トークン（Cookie とヘッダの一致）に加え、
// Origin / Referer がこのサーバー自身かどうかも確認する。
func CSRF(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet, http.MethodHead, http.MethodOptions:
			EnsureCSRFCookie(w, r)
			next.ServeHTTP(w, r)
			return
		}

		// Origin / Referer の確認
		if !sameOrigin(r) {
			WriteError(w, r, &APIError{
				Status:  http.StatusForbidden,
				Code:    "csrf_origin",
				Message: "不正な要求元からの操作を検出しました。",
				Remedy:  "画面を再読み込みして、もう一度操作してください。",
			})
			return
		}

		cookie, err := r.Cookie(CSRFCookieName)
		if err != nil || cookie.Value == "" {
			WriteError(w, r, &APIError{
				Status:  http.StatusForbidden,
				Code:    "csrf_missing",
				Message: "画面の情報が古くなっています。",
				Remedy:  "画面を再読み込みして、もう一度操作してください。",
			})
			return
		}

		header := r.Header.Get(CSRFHeaderName)
		if subtle.ConstantTimeCompare([]byte(cookie.Value), []byte(header)) != 1 {
			WriteError(w, r, &APIError{
				Status:  http.StatusForbidden,
				Code:    "csrf_mismatch",
				Message: "画面の情報が古くなっています。",
				Remedy:  "画面を再読み込みして、もう一度操作してください。",
			})
			return
		}

		next.ServeHTTP(w, r)
	})
}

// sameOrigin は Origin / Referer がこのサーバー自身かを確認する。
func sameOrigin(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin == "" {
		// Origin が無い場合は Referer で代用する
		origin = r.Header.Get("Referer")
	}
	if origin == "" {
		// どちらも無い要求はブラウザからのものではない。
		// 社内 LAN 限定とはいえ、安全側に倒して拒否する。
		return false
	}
	u, err := url.Parse(origin)
	if err != nil {
		return false
	}
	return strings.EqualFold(u.Host, r.Host)
}

// ---------------------------------------------------------------------------
// 補助
// ---------------------------------------------------------------------------

// randomToken は推測困難な文字列を返す。
func randomToken(n int) string {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		// 乱数が取れない状況は継続不能。ここで落として気づけるようにする。
		panic("乱数を生成できません: " + err.Error())
	}
	return base64.RawURLEncoding.EncodeToString(buf)
}

// Chain はミドルウェアを順に適用する。先頭が最も外側になる。
func Chain(h http.Handler, middlewares ...func(http.Handler) http.Handler) http.Handler {
	for i := len(middlewares) - 1; i >= 0; i-- {
		h = middlewares[i](h)
	}
	return h
}
