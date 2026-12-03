package server

// 予定の代理（自分の予定をほかの人に任せる）
//
//   - 付ける・変える・取り消すのは持ち主だけ。持ち主はいつもログイン中の人（ほかの人を持ち主にした行は作れない）
//   - 代理の人（任された人）は、任された予定を別の人に付け直せない。任された代理を変える・取り消すこともできない
//   - 管理者（schedule.delegation:manage）は全員の代理を見て取り消せる。付けることはできない
//   - 効き目は毎回の要求で DB から確かめる（scheduleViewer・schedule.Service.Grants）

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"gyomu/app/internal/httpx"
	"gyomu/app/internal/rbac"
	"gyomu/app/internal/schedule"
	"gyomu/app/internal/store"
)

// handleListScheduleDelegations は、ログイン中の人が任せている代理と、任されている代理を返す。
func (s *Server) handleListScheduleDelegations(w http.ResponseWriter, r *http.Request) error {
	p := principalFrom(r.Context())
	granted, received, err := s.schedule.DelegationsFor(r.Context(), p.UserID)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"granted": granted, "received": received,
		// 自分の予定を任せられる（社員名簿とひも付いている人。任せられるのは社員の個人の予定）
		"can_grant": p.EmployeeID != nil,
		// 全員の代理の一覧を見て取り消せる（管理者）
		"can_manage_all": p.Has(rbac.PermScheduleDelegationManage),
		"today":          todayDate(),
	})
	return nil
}

// handleScheduleDelegationCandidates は、代理の人に選べる人（有効で、予定を見る権限がある人。自分を除く）を返す。
func (s *Server) handleScheduleDelegationCandidates(w http.ResponseWriter, r *http.Request) error {
	list, err := s.schedule.DelegateCandidates(r.Context(), principalFrom(r.Context()).UserID)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": list})
	return nil
}

// handleListAllScheduleDelegations は、全員の予定の代理の一覧を返す（schedule.delegation:manage）。
func (s *Server) handleListAllScheduleDelegations(w http.ResponseWriter, r *http.Request) error {
	list, err := s.schedule.AllDelegations(r.Context())
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": list})
	return nil
}

type scheduleDelegationReq struct {
	// OwnerUserID は持ち主。受け付けるのはログイン中の人だけ（ほかの人を指定すると 403。代理の人が付け直すことはできない）
	OwnerUserID    int64  `json:"owner_user_id"`
	DelegateUserID int64  `json:"delegate_user_id"`
	Level          string `json:"level"`
	IncludePrivate bool   `json:"include_private"`
	// ExpiresOn は期限（日本時間の日付。その日まで効く）。空なら期限なし
	ExpiresOn string `json:"expires_on"`
	Version   int    `json:"version"`
}

func (req scheduleDelegationReq) input() schedule.DelegationInput {
	return schedule.DelegationInput{DelegateUserID: req.DelegateUserID, Level: strings.TrimSpace(req.Level),
		IncludePrivate: req.IncludePrivate, ExpiresOn: strings.TrimSpace(req.ExpiresOn), Version: req.Version}
}

// refuseOtherOwner は、持ち主にほかの人を指定した送信を断る。
func refuseOtherOwner(p *rbac.Principal, req scheduleDelegationReq) error {
	if req.OwnerUserID != 0 && req.OwnerUserID != p.UserID {
		return httpx.Forbidden("予定を任せられるのは、ご自身の予定だけです（任されている予定を、ほかの人に任せ直すことはできません）。")
	}
	return nil
}

// handleGrantScheduleDelegation は、ログイン中の人の予定をほかの人に任せる（同じ人に任せていれば、内容を変える）。
func (s *Server) handleGrantScheduleDelegation(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	p := principalFrom(ctx)
	var req scheduleDelegationReq
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	if err := refuseOtherOwner(p, req); err != nil {
		return err
	}
	d, created, err := s.schedule.GrantDelegation(ctx, p.UserID, req.input(), bizActor(r))
	if err != nil {
		return err
	}
	status, msg := http.StatusOK, fmt.Sprintf("%sさんに任せている内容を「%s」にしました。", d.DelegateName, d.LevelLabel)
	if created {
		status, msg = http.StatusCreated, fmt.Sprintf("%sさんに予定を任せました（%s）。", d.DelegateName, d.LevelLabel)
	}
	httpx.WriteJSON(w, status, map[string]any{"item": d, "message": msg})
	return nil
}

// ownScheduleDelegation は、ログイン中の人が持ち主の代理を読む。代理の人（任された人）には 403、関わりの無い代理は 404。
func (s *Server) ownScheduleDelegation(r *http.Request) (*schedule.Delegation, error) {
	p := principalFrom(r.Context())
	id, err := pathID(r, "id")
	if err != nil {
		return nil, err
	}
	d, err := s.schedule.DelegationByID(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		return nil, httpx.NotFound("予定の代理")
	}
	if err != nil {
		return nil, err
	}
	switch {
	case d.OwnerUserID == p.UserID:
		return d, nil
	case d.DelegateUserID == p.UserID:
		return nil, httpx.Forbidden("代理の内容を変えられるのは、予定を任せた人だけです（任されている人は変えられません）。")
	}
	return nil, httpx.NotFound("予定の代理")
}

// handleUpdateScheduleDelegation は、任せている代理の内容（段階・非公開の中身・期限）を変える。
func (s *Server) handleUpdateScheduleDelegation(w http.ResponseWriter, r *http.Request) error {
	p := principalFrom(r.Context())
	var req scheduleDelegationReq
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	if err := refuseOtherOwner(p, req); err != nil {
		return err
	}
	cur, err := s.ownScheduleDelegation(r)
	if err != nil {
		return err
	}
	d, err := s.schedule.UpdateDelegation(r.Context(), p.UserID, cur.ID, req.input(), bizActor(r))
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"item": d, "message": fmt.Sprintf("%sさんに任せている内容を変えました。", d.DelegateName)})
	return nil
}

// handleRevokeScheduleDelegation は代理を取り消す（持ち主本人か、全員の代理を管理する人）。
func (s *Server) handleRevokeScheduleDelegation(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	p := principalFrom(ctx)
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	d, err := s.schedule.DelegationByID(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return httpx.NotFound("予定の代理")
	}
	if err != nil {
		return err
	}
	byAdmin := false
	switch {
	case d.OwnerUserID == p.UserID:
	case p.Has(rbac.PermScheduleDelegationManage):
		byAdmin = true
	case d.DelegateUserID == p.UserID:
		return httpx.Forbidden("代理を取り消せるのは、予定を任せた人と管理者だけです。")
	default:
		return httpx.NotFound("予定の代理")
	}
	if _, err := s.schedule.RevokeDelegation(ctx, id, byAdmin, bizActor(r)); err != nil {
		return err
	}
	msg := fmt.Sprintf("%sさんに任せていた予定の代理を取り消しました。", d.DelegateName)
	if byAdmin {
		msg = fmt.Sprintf("%sさんが%sさんに任せていた予定の代理を取り消しました。", d.OwnerName, d.DelegateName)
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"message": msg})
	return nil
}

// deleteScheduleDelegationsOf は、利用者の削除と同じ取引で、その人が持ち主・代理の人の予定の代理を消す
// （handlers_org.go の handleDeleteUser から呼ぶ。1 行ずつ操作履歴を残す）。
func deleteScheduleDelegationsOf(ctx context.Context, tx *sql.Tx, userID int64, r *http.Request) error {
	_, err := schedule.DeleteDelegationsOfUser(ctx, tx, userID, bizActor(r))
	return err
}
