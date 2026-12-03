package server

// バックアップから戻す準備をしているあいだの、登録・変更の止め。
//
// 戻す準備（いまの状態の退避）を始める前から、アプリを起動し直して戻し終えるまで、画面・API からの登録・変更を断る
// （退避を取ったあとに入れたデータが、戻したときに失われないように）。見る・書き出す・ログイン・ログアウト・再認証・
// 準備の取り消し・案内の状態・検索・お知らせを読んだ印は止めない。準備を取り消したら、すぐに戻す。
// 背景の係（期限の見回りなど）が作る記録は止めない（戻したあと、次の見回りで作り直される）。

import (
	"net/http"
	"strings"

	"gyomu/app/internal/httpx"
	"gyomu/app/internal/timeutil"
)

// restoreStopState は、止めている理由（画面の案内に出す）。
type restoreStopState struct {
	Archive string `json:"archive"`
	Since   string `json:"since"`
	By      string `json:"by,omitempty"`
}

// initRestoreStop は、起動のときに、準備した復元が残っていれば止めた状態にする（戻すのは次の起動の前）。
func (s *Server) initRestoreStop() {
	if s.backup == nil {
		return
	}
	if info := s.backup.PendingRestore(); info != nil {
		s.restoreStop.Store(&restoreStopState{Archive: info.Archive, Since: info.PreparedAt})
	}
}

func (s *Server) beginRestoreStop(archive, by string) {
	s.restoreStop.Store(&restoreStopState{Archive: archive, Since: timeutil.NowString(), By: by})
}

func (s *Server) endRestoreStop() { s.restoreStop.Store(nil) }

// restoreStopAllowed は、止めているあいだも受け付ける要求か。
func restoreStopAllowed(r *http.Request, rt route) bool {
	if rt.public {
		return true
	}
	switch r.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return true
	}
	p := r.URL.Path
	switch {
	case strings.HasPrefix(p, "/api/auth/"), strings.HasPrefix(p, "/api/restore-wizard"), p == "/api/backups/restore-pending",
		p == "/api/search", strings.HasPrefix(p, "/api/notifications/"):
		return true
	}
	return false
}

// restoreStopBlocks は、止めているあいだに受け付けない要求なら、その理由を返す（受け付けるなら nil）。
func (s *Server) restoreStopBlocks(r *http.Request, rt route) error {
	st := s.restoreStop.Load()
	if st == nil || restoreStopAllowed(r, rt) {
		return nil
	}
	return &httpx.APIError{Status: http.StatusServiceUnavailable, Code: "restore_pending",
		Message: "バックアップ「" + st.Archive + "」から戻す準備をしているため、登録・変更を止めています（見ること・書き出すことはできます）。",
		Remedy:  "親機のアプリを起動し直すと戻します（戻し終えると、いつもどおり使えます）。戻すのをやめるときは、管理者が「保存・バックアップ設定」の「復元の案内」で準備を取り消してください。"}
}
