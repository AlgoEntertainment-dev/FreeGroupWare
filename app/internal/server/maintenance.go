package server

// アプリを止めるとき（Ctrl+C・終了の合図）の待ち合わせ。
//
//   - 止めるところでは、新しい登録・変更と長い作業（書き出し・ファイルの取り出し）を 503 で断り、
//     受け付け済みのものの終わりを待つ（数えておく）
//   - 見ること・検索・ログイン・ログアウト・再認証は、止めるところでも受け付ける

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"gyomu/app/internal/httpx"
)

// maintenanceState は、止めるところかと、受け付け済みの作業の数。
type maintenanceState struct {
	// draining は、アプリを止めているところ（新しい登録・変更と長い作業を断る）
	draining atomic.Bool
	// writes は受け付け済みの登録・変更、longs は受け付け済みの長い作業（書き出し・ファイルの取り出し）
	writes atomic.Int64
	longs  atomic.Int64
}

// begin は、受け付けた要求を数え始める（登録・変更と長い作業だけ）。返す関数で数え終える。
func (m *maintenanceState) begin(method string, long bool) func() {
	switch {
	case method != http.MethodGet && method != http.MethodHead:
		m.writes.Add(1)
		return func() { m.writes.Add(-1) }
	case long:
		m.longs.Add(1)
		return func() { m.longs.Add(-1) }
	}
	return func() {}
}

// Drain は、アプリを止める前に、新しい登録・変更と長い作業を断り、受け付け済みのものの終わりを待つ（ctx の期限まで）。
func (s *Server) Drain(ctx context.Context) error {
	s.maint.draining.Store(true)
	t := time.NewTicker(100 * time.Millisecond)
	defer t.Stop()
	for {
		if s.maint.writes.Load() == 0 && s.maint.longs.Load() == 0 {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("受け付け済みの作業が終わる前に止めます（登録・変更 %d 件・長い作業 %d 件）: %w",
				s.maint.writes.Load(), s.maint.longs.Load(), ctx.Err())
		case <-t.C:
		}
	}
}

// longRoute は、時間のかかる取り出し（書き出し・ファイルの取り出し）の経路か。止めるところでは新しく受け付けず、
// 受け付け済みのものは終わるまで待つ。
func longRoute(rt route) bool {
	if rt.method != http.MethodGet {
		return false
	}
	p := rt.pattern
	return strings.HasSuffix(p, "/export") || strings.HasPrefix(p, "/api/export/") || strings.HasSuffix(p, "/download") ||
		strings.HasSuffix(p, "/preview") || p == "/api/mail/attachments/{id}"
}

// allowedWhileDraining は、止めるところでも受け付ける要求（見る・検索・ログイン・ログアウト・再認証）。
func allowedWhileDraining(r *http.Request) bool {
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		return true
	}
	switch r.URL.Path {
	case "/api/search", "/api/auth/login", "/api/auth/logout", "/api/auth/reauth":
		return true
	}
	return false
}

// maintenanceGate は、アプリを止めるところで、登録・変更と新しい長い作業を断る。
func (s *Server) maintenanceGate(w http.ResponseWriter, r *http.Request, long bool) *httpx.APIError {
	if !s.maint.draining.Load() {
		return nil
	}
	readOnly := r.Method == http.MethodGet || r.Method == http.MethodHead
	if !(long && readOnly) && allowedWhileDraining(r) {
		return nil
	}
	w.Header().Set("Retry-After", "120")
	e := &httpx.APIError{Status: http.StatusServiceUnavailable, Code: "maintenance",
		Message: "アプリを止めているところです。", Remedy: "しばらくしてから、もう一度お試しください。"}
	if long && readOnly {
		e.Message = "アプリを止めているところのため、書き出し・ファイルの取り出しを受け付けていません。"
	}
	return e
}
