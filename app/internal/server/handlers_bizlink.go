package server

// 業務のつながり（連携）の口（2026-09-25 の持ち主の指示）。
//
// **連携は選べる。**使わない会社では、画面に選択肢自体を出さない。
// 口の側でも、使わない設定なら断る（画面にボタンが無くても、口を直に叩かれたときに同じ決まりが働く）。
//
// **勝手に機能を有効化しない。**連携の相手の機能を会社が使っていなければ、
// 「先に〇〇を使うようにしてください」と案内するだけで、こちらでは有効にしない。

import (
	"context"
	"net/http"

	"gyomu/app/internal/biz"
	"gyomu/app/internal/bizlink"
	"gyomu/app/internal/deadline"
	"gyomu/app/internal/httpx"
	"gyomu/app/internal/rbac"
)

// canSeeDeadline は、いま見ている人がその期限を見てよいかを返す。
// 期限の一覧と同じ決まり（連携元の権限と、連携元ごとの範囲）で決める。
func (s *Server) canSeeDeadline(ctx context.Context, itemID int64) (bool, error) {
	p := principalFrom(ctx)
	if p == nil {
		return false, nil
	}
	if _, ok := p.Can(rbac.PermDeadlineRead); !ok {
		return false, nil
	}
	return deadline.CanSeeItem(ctx, s.db.Read(), p, itemID)
}

// handleListIntegrations は連携の設定の一覧（管理者向け）。
func (s *Server) handleListIntegrations(w http.ResponseWriter, r *http.Request) error {
	list, err := s.bizlink.List(r.Context())
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": list})
	return nil
}

// handleActiveIntegrations は、いま使える連携の名前だけを返す（だれでも読める）。
//
// **設定の一覧（/api/integrations）は管理者だけが読める。**それだけだと、
// ふつうの利用者の画面では「使えるかどうか」が分からず、使う設定なのに
// 「この連携を使わない設定です」と誤って出てしまう（2026-09-26 の確認で見つけた）。
// ここでは名前と状態だけを返し、説明・使えない理由・版は返さない。
func (s *Server) handleActiveIntegrations(w http.ResponseWriter, r *http.Request) error {
	list, err := s.bizlink.Active(r.Context())
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": list})
	return nil
}

// handleUpdateIntegration は連携の設定を変える。
func (s *Server) handleUpdateIntegration(w http.ResponseWriter, r *http.Request) error {
	code := r.PathValue("code")
	var body struct {
		Enabled   bool `json:"enabled"`
		DefaultOn bool `json:"default_on"`
	}
	if err := httpx.DecodeJSON(w, r, &body); err != nil {
		return err
	}
	if err := s.bizlink.Update(r.Context(), code, body.Enabled, body.DefaultOn, bizActor(r)); err != nil {
		return err
	}
	list, err := s.bizlink.List(r.Context())
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": list})
	return nil
}

// visibleDeadlineIDs は、一覧と同じ条件で、いま見えている期限の番号を返す。
func (s *Server) visibleDeadlineIDs(r *http.Request) ([]int64, error) {
	f, _, err := s.deadlineFilter(r)
	if err != nil {
		return nil, err
	}
	if r.URL.Query().Has("page") || r.URL.Query().Has("per_page") {
		pg := readPage(r)
		f.Limit, f.Offset = pg.limit(), pg.offset()
	}
	items, err := s.deadline.Items(r.Context(), f)
	if err != nil {
		return nil, err
	}
	ids := make([]int64, 0, len(items))
	for _, it := range items {
		ids = append(ids, it.ID)
	}
	return ids, nil
}

// handleDeadlineLinks は、いま見えている期限のうち「予定にも表示」しているものを返す。
//
// 一覧の行ごとに問い合わせると重いので、一覧と同じ条件でまとめて返す。
// **見てよい期限だけ**（期限の一覧と同じ絞り込みを通す）。
func (s *Server) handleDeadlineLinks(w http.ResponseWriter, r *http.Request) error {
	ids, err := s.visibleDeadlineIDs(r)
	if err != nil {
		return err
	}
	states, err := s.bizlink.LinkStates(r.Context(), ids)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"links": states})
	return nil
}

// handleDeadlineToSchedule は、期限 1 件を予定にも表示する（②の向き）。
//
// **もう一度押しても増えない。**すでに結んであれば、その予定を返すだけ。
func (s *Server) handleDeadlineToSchedule(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	// **見てよい期限だけ。**ほかの人・ほかの部署の期限を、予定へ写せないようにする
	p := principalFrom(r.Context())
	if p == nil {
		return httpx.Unauthorized()
	}
	ok, err := s.canSeeDeadline(r.Context(), id)
	if err != nil {
		return err
	}
	if !ok {
		return httpx.NotFound("期限")
	}
	v, err := s.scheduleViewer(r)
	if err != nil {
		return err
	}
	eventID, created, err := s.bizlink.AddToSchedule(r.Context(), id, v, bizActor(r))
	if err != nil {
		return err
	}
	msg := "すでに予定に入っています。"
	if created {
		msg = "予定にも表示しました。"
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"event_id": eventID, "created": created, "message": msg,
	})
	return nil
}

// handleDeadlineFromSchedule は、期限と予定のつながりを解く（写しの予定だけを消す）。
func (s *Server) handleDeadlineFromSchedule(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	ok, err := s.canSeeDeadline(r.Context(), id)
	if err != nil {
		return err
	}
	if !ok {
		return httpx.NotFound("期限")
	}
	if err := s.bizlink.RemoveFromSchedule(r.Context(), id, bizActor(r)); err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"ok": true, "message": "予定から外しました。元の業務はそのままです。",
	})
	return nil
}

// integrationUse は、その連携をいま使えるかを返す（画面へ渡す）。
func (s *Server) integrationUse(r *http.Request, code string) bool {
	use, err := s.bizlink.Use(r.Context(), code)
	return err == nil && use
}

// requireIntegration は、使わない設定の連携の操作を断る。
func (s *Server) requireIntegration(r *http.Request, code, name string) error {
	if s.integrationUse(r, code) {
		return nil
	}
	return biz.State("integration_off", "「"+name+"」の連携を使わない設定です。",
		"管理者が設定の「業務のつながり」で使うようにすると、この操作ができます。")
}

var _ = bizlink.ScheduleDeadline
