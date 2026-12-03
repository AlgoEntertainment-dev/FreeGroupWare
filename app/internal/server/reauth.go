package server

// 再認証。
//
// 完全削除・会社のデータの全消去・社内メールの会社全体からの完全削除など、取り消せない操作の直前に、ログイン中の人に
// もう一度パスワードを入れてもらい、このセッションに「確かめた時刻」（user_session.reauth_at）を記録する。
//   - 確かめ方・失敗の数え方・ロックはログインと同じ（auth.Authenticator.Reauthenticate）。成功も失敗も操作履歴に残す
//   - パスワードは、応答・操作履歴・ログのどこにも入れない
//   - requireFreshAuth は、5 分以内に確かめていなければ 403 reauth_required を返す（時計は業務の時計 timeutil.Now。試験で差し替えられる）

import (
	"errors"
	"fmt"
	"net/http"
	"time"

	"gyomu/app/internal/audit"
	"gyomu/app/internal/auth"
	"gyomu/app/internal/httpx"
	"gyomu/app/internal/netguard"
	"gyomu/app/internal/timeutil"
)

// reauthWindow は、再認証が効いている長さ。
const reauthWindow = 5 * time.Minute

// reauthRequired は、直前の再認証が無いときの応答。
func reauthRequired() *httpx.APIError {
	return &httpx.APIError{
		Status:  http.StatusForbidden,
		Code:    "reauth_required",
		Message: "取り消せない操作のため、パスワードをもう一度入れてください（再認証）。",
		Remedy:  "パスワードを入れて本人であることを確かめると、5 分のあいだ続けて操作できます。",
	}
}

// requireFreshAuth は、このセッションで 5 分以内にパスワードを確かめていなければ、403 reauth_required を返す。
func (s *Server) requireFreshAuth(r *http.Request) error {
	at, err := s.authn.Sessions().ReauthAt(r.Context(), sessionTokenFrom(r.Context()))
	if err != nil || at.IsZero() {
		return reauthRequired()
	}
	now := timeutil.Now()
	// 先の時刻（時計を戻した）も、効いていないものとして扱う
	if now.Sub(at) > reauthWindow || at.After(now.Add(time.Minute)) {
		return reauthRequired()
	}
	return nil
}

type reauthRequest struct {
	Password string `json:"password"`
}

// handleReauth は、ログイン中の人のパスワードを確かめ、このセッションに確かめた時刻を記録する。
func (s *Server) handleReauth(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	p := principalFrom(ctx)
	var req reauthRequest
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	if req.Password == "" {
		return httpx.BadRequest("パスワードを入力してください。", "いまログインしている方のパスワードを入れてください。")
	}
	ip := netguard.RemoteIP(r)
	if err := s.authn.Reauthenticate(ctx, p.UserID, p.LoginID, req.Password, ip); err != nil {
		e := auditEntryBase(r)
		e.Action = audit.ActionReauthFailure
		e.TargetType = "app_user"
		e.TargetID = &p.UserID
		e.Summary = fmt.Sprintf("再認証に失敗しました（ログインID: %s）", p.LoginID)
		var locked *auth.ErrLocked
		if errors.As(err, &locked) {
			e.Action = audit.ActionLoginLocked
			e.Summary = fmt.Sprintf("再認証: ログイン試行回数の超過によりロックされています（ログインID: %s）", p.LoginID)
		}
		audit.Record(ctx, s.db.Write(), e)
		switch {
		case errors.As(err, &locked):
			return &httpx.APIError{
				Status: http.StatusTooManyRequests, Code: "locked", Message: err.Error(),
				Remedy: "時間をおいてからお試しください。お急ぎの場合は、ほかの管理者にロックの解除を依頼してください。",
			}
		case errors.Is(err, auth.ErrUserInactive):
			return &httpx.APIError{Status: http.StatusForbidden, Code: "user_inactive", Message: "このユーザーは現在利用できません。", Remedy: "管理者にお問い合わせください。"}
		case errors.Is(err, auth.ErrInvalidCredentials):
			return &httpx.APIError{
				Status: http.StatusUnauthorized, Code: "invalid_credentials", Message: "パスワードが違います。",
				Remedy: "いまログインしている方のパスワードを入れてください。何度も間違えると、ログインもしばらくできなくなります。",
			}
		}
		return err
	}
	now := timeutil.Now()
	if err := s.authn.Sessions().MarkReauthenticated(ctx, sessionTokenFrom(ctx), now); err != nil {
		return err
	}
	e := auditEntryBase(r)
	e.Action = audit.ActionReauthSuccess
	e.TargetType = "app_user"
	e.TargetID = &p.UserID
	e.Summary = "再認証しました（パスワードを確かめました）"
	audit.Record(ctx, s.db.Write(), e)
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"ok": true, "fresh": true, "fresh_until": timeutil.Format(now.Add(reauthWindow)), "window_seconds": int(reauthWindow / time.Second),
	})
	return nil
}

// handleReauthStatus は、このセッションの再認証が効いているか（効いていれば、いつまでか）を返す。
func (s *Server) handleReauthStatus(w http.ResponseWriter, r *http.Request) error {
	out := map[string]any{"fresh": false, "window_seconds": int(reauthWindow / time.Second)}
	if err := s.requireFreshAuth(r); err == nil {
		at, _ := s.authn.Sessions().ReauthAt(r.Context(), sessionTokenFrom(r.Context()))
		out["fresh"] = true
		out["fresh_until"] = timeutil.Format(at.Add(reauthWindow))
	}
	httpx.WriteJSON(w, http.StatusOK, out)
	return nil
}
