package server

import (
	"database/sql"
	"errors"
	"fmt"
	"net/http"

	"gyomu/app/internal/audit"
	"gyomu/app/internal/auth"
	"gyomu/app/internal/httpx"
	"gyomu/app/internal/timeutil"
)

// ログイン中の端末（セッション・端末管理）。
//
//	決め
//	  - 本人は、自分のログイン中の端末を見て、1 台ずつ・またはいま見ている端末以外をまとめて解除できる
//	  - 管理者は、その人のログインをすべて解除できる（端末をなくした・辞めた人の締め出し）。一覧も見られる
//	  - 画面にトークン（乗っ取りに使える値）は渡さない。端末の名乗りは、決まった言葉に当てはめてから出す
//	  - 解除は「使える範囲を狭める」側の操作なので、再認証は求めない（端末をなくしたときにすぐ押せるように）。
//	    完全削除・全消去の再認証の決めはそのまま
//	  - 解除は操作履歴に残す（だれが・だれの・何台）

// sessionView は画面へ渡す 1 件。
type sessionView struct {
	ID         int64  `json:"id"`
	Device     string `json:"device"`
	IP         string `json:"ip"`
	CreatedAt  string `json:"created_at"`
	LastSeenAt string `json:"last_seen_at"`
	ExpiresAt  string `json:"expires_at"`
	Current    bool   `json:"current"`
}

func sessionViews(rows []auth.SessionRow) []sessionView {
	out := make([]sessionView, 0, len(rows))
	for _, r := range rows {
		out = append(out, sessionView{
			ID:     r.ID,
			Device: auth.DeviceLabel(r.UserAgent),
			IP:     r.IP,
			// 画面は「いつ」を日本時間で出す。親機と同じ書き方でそろえる
			CreatedAt:  timeutil.Format(r.CreatedAt),
			LastSeenAt: timeutil.Format(r.LastSeenAt),
			ExpiresAt:  timeutil.Format(r.ExpiresAt),
			Current:    r.Current,
		})
	}
	return out
}

// handleListMySessions は、自分のログイン中の端末を返す。
func (s *Server) handleListMySessions(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	p := principalFrom(ctx)

	rows, err := s.authn.Sessions().ListForUser(ctx, p.UserID, sessionTokenFrom(ctx))
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": sessionViews(rows)})
	return nil
}

// handleRevokeMySession は、自分のログインを 1 件解除する。
func (s *Server) handleRevokeMySession(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	p := principalFrom(ctx)

	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	// 自分のものだけ（ほかの人の番号を入れても、ここで 404）
	ok, err := s.authn.Sessions().RevokeByID(ctx, p.UserID, id)
	if err != nil {
		return err
	}
	if !ok {
		return httpx.NotFound("そのログイン")
	}

	e := auditEntryBase(r)
	e.Action = audit.ActionSessionRevoke
	e.TargetType = "app_user"
	e.TargetID = &p.UserID
	e.Summary = "自分のログイン中の端末を 1 台解除しました"
	audit.Record(ctx, s.db.Write(), e)

	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"ok": true, "message": "その端末のログインを解除しました。",
	})
	return nil
}

// handleRevokeMyOtherSessions は、いま見ている端末以外の自分のログインをすべて解除する。
func (s *Server) handleRevokeMyOtherSessions(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	p := principalFrom(ctx)

	n, err := s.authn.Sessions().RevokeOthers(ctx, p.UserID, sessionTokenFrom(ctx))
	if err != nil {
		return err
	}

	e := auditEntryBase(r)
	e.Action = audit.ActionSessionRevoke
	e.TargetType = "app_user"
	e.TargetID = &p.UserID
	e.Summary = fmt.Sprintf("いま使っている端末以外のログインを %d 台解除しました", n)
	audit.Record(ctx, s.db.Write(), e)

	msg := "ほかの端末のログインはありませんでした。"
	if n > 0 {
		msg = fmt.Sprintf("ほかの端末のログインを %d 台解除しました。", n)
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "revoked": n, "message": msg})
	return nil
}

// targetUserLogin は、対象のユーザーのログイン ID を返す（居なければ 404）。
// 「ユーザーの管理」を任されている範囲の外の人も、無い人と同じ 404。
func (s *Server) targetUserLogin(r *http.Request, id int64) (string, error) {
	if err := s.requireUserInScope(r.Context(), s.db.Read(), id, userNotFound()); err != nil {
		return "", err
	}
	var loginID string
	err := s.db.Read().QueryRowContext(r.Context(),
		`SELECT login_id FROM app_user WHERE id = ? AND deleted_at IS NULL`, id).Scan(&loginID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", httpx.NotFound("ユーザー")
	}
	if err != nil {
		return "", err
	}
	return loginID, nil
}

// handleListUserSessions は、管理者がその人のログイン中の端末を見る。
func (s *Server) handleListUserSessions(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()

	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	if _, err := s.targetUserLogin(r, id); err != nil {
		return err
	}

	// 自分の一覧を管理の口から見たときも、「いま見ている端末」が分かるようにする
	current := ""
	if p := principalFrom(ctx); p != nil && p.UserID == id {
		current = sessionTokenFrom(ctx)
	}
	rows, err := s.authn.Sessions().ListForUser(ctx, id, current)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": sessionViews(rows)})
	return nil
}

// handleRevokeUserSessions は、管理者がその人のログインをすべて解除する。
//
// 端末をなくした・辞めた人を締め出すための操作。自分に対して使うと、自分も出る（画面で先に知らせる）。
func (s *Server) handleRevokeUserSessions(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()

	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	loginID, err := s.targetUserLogin(r, id)
	if err != nil {
		return err
	}

	before, err := s.authn.Sessions().ActiveSessionCount(ctx, id)
	if err != nil {
		return err
	}
	if err := auth.RevokeAllForUser(ctx, s.db.Write(), id); err != nil {
		return err
	}

	e := auditEntryBase(r)
	e.Action = audit.ActionSessionRevoke
	e.TargetType = "app_user"
	e.TargetID = &id
	e.Summary = fmt.Sprintf("ユーザー「%s」のログイン中の端末を %d 台解除しました", loginID, before)
	audit.Record(ctx, s.db.Write(), e)

	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"ok": true, "revoked": before,
		"message": fmt.Sprintf("この人のログインを %d 台解除しました。次からは、もう一度ログインが必要です。", before),
	})
	return nil
}
