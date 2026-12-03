package server

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"

	"gyomu/app/internal/approval"
	"gyomu/app/internal/httpx"
	"gyomu/app/internal/notifyrule"
	"gyomu/app/internal/rbac"
)

// ---------------------------------------------------------------------------
// お知らせの宛先（open-issues P1-6 / P4-3 / P5-10）
//
// お知らせの種類ごとに、いつも届く人（担当の人・管理者）に加えて届ける宛先（役割・部署・特定の人）を決める。
// 見る権限の無い人・無効なユーザー・使っていない機能のお知らせは、送るときに除く（internal/notifyrule）。
// ---------------------------------------------------------------------------

func (s *Server) handleNotificationRules(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	svc := notifyrule.NewService(s.db)
	items, err := svc.Views(ctx)
	if err != nil {
		return err
	}
	opts, err := svc.Options(ctx)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": items, "options": opts, "max_targets": notifyrule.MaxTargets})
	return nil
}

type notificationRuleReq struct {
	Targets []notifyrule.Target `json:"targets"`
	Version int                 `json:"version"`
}

func (s *Server) handleSaveNotificationRule(w http.ResponseWriter, r *http.Request) error {
	var req notificationRuleReq
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	v, err := notifyrule.NewService(s.db).Save(r.Context(), r.PathValue("category"), req.Targets, req.Version, bizActor(r))
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"item": v, "message": fmt.Sprintf("「%s」の宛先を保存しました。", v.Label)})
	return nil
}

// handlePreviewNotificationRule は、保存する前の宛先で「いま届く人」と「届かない人（理由つき）」を返す（保存しない）。
func (s *Server) handlePreviewNotificationRule(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		Targets []notifyrule.Target `json:"targets"`
	}
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	p, err := notifyrule.NewService(s.db).Preview(r.Context(), r.PathValue("category"), req.Targets)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, p)
	return nil
}

// ---------------------------------------------------------------------------
// 代理承認の設定（open-issues P1-7）
//
// 承認者は「わたしの代理」を設定する（代理承認を設定する権限・自分のみ）。範囲が全社の人（管理者）はだれの代理でも、
// 範囲が自部署・配下の人はその部署の人の代理を、設定・変更・終了できる。関わりの無い範囲の外の代理は「見つからない」。
// ---------------------------------------------------------------------------

// canManageDelegationFor は、本来の承認者 fromUserID の代理を、ログイン中の人が設定・変更・終了できるかを返す。
func (s *Server) canManageDelegationFor(ctx context.Context, p *rbac.Principal, fromUserID int64) (bool, error) {
	scope, ok := p.Can(rbac.PermDelegationWrite)
	if !ok {
		return false, nil
	}
	if fromUserID == p.UserID {
		return true, nil
	}
	if scope == rbac.ScopeSelf {
		return false, nil
	}
	vis, err := p.Resolve(ctx, s.db.Read(), scope)
	if err != nil {
		return false, err
	}
	if vis.All {
		return true, nil
	}
	var dept sql.NullInt64
	err = s.db.Read().QueryRowContext(ctx, `
        SELECT e.department_id FROM app_user u LEFT JOIN employee e ON e.id = u.employee_id AND e.deleted_at IS NULL
        WHERE u.id = ? AND u.deleted_at IS NULL`, fromUserID).Scan(&dept)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !dept.Valid {
		return false, nil
	}
	d := dept.Int64
	return vis.AllowsDepartment(&d), nil
}

func (s *Server) handleListDelegations(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	p := principalFrom(ctx)
	q := r.URL.Query()
	readScope, _ := p.Can(rbac.PermDelegationRead)
	f := approval.DelegationFilter{Mine: p.UserID, IncludeClosed: q.Get("include_closed") == "1"}
	if q.Get("view") == "all" {
		if readScope == rbac.ScopeSelf {
			return httpx.Forbidden("ほかの人の代理承認は、代理承認の設定を見る権限（自部署以上の範囲）がある人だけが見られます。")
		}
		vis, err := p.Resolve(ctx, s.db.Read(), readScope)
		if err != nil {
			return err
		}
		if vis.All {
			f.Mine = 0
		} else {
			f.LimitDepartments, f.DepartmentIDs = true, vis.DepartmentIDs
		}
	}
	list, err := s.approval.Delegations(ctx, f)
	if err != nil {
		return err
	}
	for i := range list {
		ok, err := s.canManageDelegationFor(ctx, p, list[i].FromUserID)
		if err != nil {
			return err
		}
		list[i].CanManage = ok && !list[i].Closed()
	}
	writeScope, canWrite := p.Can(rbac.PermDelegationWrite)
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"items": list,
		// 自分の代理を頼める（承認の権限がある人）
		"can_create_own": canWrite && p.Has(rbac.PermApprovalApprove) && p.Has(rbac.PermApprovalRead),
		// ほかの人の代理も設定できる（範囲が自部署以上）
		"can_manage_others": canWrite && writeScope != rbac.ScopeSelf,
		"can_view_all":      readScope != rbac.ScopeSelf,
		"today":             s.approval.Today(),
	})
	return nil
}

func (s *Server) handleDelegationCandidates(w http.ResponseWriter, r *http.Request) error {
	list, err := s.approval.DelegationCandidates(r.Context())
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": list})
	return nil
}

type delegationReq struct {
	FromUserID int64  `json:"from_user_id"`
	ToUserID   int64  `json:"to_user_id"`
	StartsOn   string `json:"starts_on"`
	EndsOn     string `json:"ends_on"`
	Reason     string `json:"reason"`
	Version    int    `json:"version"`
	// RequestKey は設定の送信の識別子（押し直しで二重に設定しない。変更では使わない）
	RequestKey string `json:"request_key"`
}

func (s *Server) handleCreateDelegation(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	p := principalFrom(ctx)
	var req delegationReq
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	from := req.FromUserID
	if from == 0 {
		from = p.UserID
	}
	ok, err := s.canManageDelegationFor(ctx, p, from)
	if err != nil {
		return err
	}
	if !ok {
		return httpx.Forbidden("ほかの人の代理承認は設定できません。ご自身の代理だけを設定できます（管理者は、だれの代理でも設定できます）。")
	}
	d, err := s.approval.CreateDelegation(ctx, approval.DelegationInput{FromUserID: from, ToUserID: req.ToUserID,
		StartsOn: req.StartsOn, EndsOn: req.EndsOn, Reason: req.Reason, RequestKey: req.RequestKey}, bizActor(r))
	if err != nil {
		return err
	}
	d.CanManage = true
	msg := fmt.Sprintf("%sさんに代理をお願いしました（%s）。", d.ToName, d.PeriodLabel)
	if from != p.UserID {
		msg = fmt.Sprintf("%sさんの代理を%sさんに設定しました（%s）。", d.FromName, d.ToName, d.PeriodLabel)
	}
	httpx.WriteJSON(w, http.StatusCreated, map[string]any{"item": d, "message": msg})
	return nil
}

// delegationForChange は、変更・終了する代理を読み、ログイン中の人が操作してよいかを確かめる。
// 関わりの無い範囲の外の代理は「見つからない」、代理の人（頼まれた人）には「できない」とする。
func (s *Server) delegationForChange(r *http.Request) (*approval.Delegation, error) {
	ctx := r.Context()
	p := principalFrom(ctx)
	id, err := pathID(r, "id")
	if err != nil {
		return nil, err
	}
	d, err := s.approval.Delegation(ctx, id)
	if err != nil {
		return nil, err
	}
	ok, err := s.canManageDelegationFor(ctx, p, d.FromUserID)
	if err != nil {
		return nil, err
	}
	if !ok {
		if d.ToUserID == p.UserID {
			return nil, httpx.Forbidden("代理の変更・終了は、代理を頼んだ人か管理者が行います。")
		}
		return nil, httpx.NotFound("代理承認の設定")
	}
	return d, nil
}

func (s *Server) handleUpdateDelegation(w http.ResponseWriter, r *http.Request) error {
	var req delegationReq
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	cur, err := s.delegationForChange(r)
	if err != nil {
		return err
	}
	d, err := s.approval.UpdateDelegation(r.Context(), cur.ID, approval.DelegationInput{ToUserID: req.ToUserID,
		StartsOn: req.StartsOn, EndsOn: req.EndsOn, Reason: req.Reason, Version: req.Version}, bizActor(r))
	if err != nil {
		return err
	}
	d.CanManage = true
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"item": d, "message": "代理承認の内容を変更しました。"})
	return nil
}

func (s *Server) handleEndDelegation(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		Version int `json:"version"`
		requestKeyReq
	}
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	cur, err := s.delegationForChange(r)
	if err != nil {
		return err
	}
	// 押し直しでは、終わった代理（いまの状態）をそのまま返す
	d := cur
	if _, err := s.actionOnce(r, req.RequestKey, "approval_delegation_end", cur.ID, func() error {
		var err error
		d, err = s.approval.EndDelegation(r.Context(), cur.ID, req.Version, bizActor(r))
		return err
	}); err != nil {
		return err
	}
	msg := "代理承認を終了しました。"
	if cur.Status == approval.DelegationScheduled {
		msg = "始まる前の代理承認を取り消しました。"
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"item": d, "message": msg})
	return nil
}

// approvalDetail は申請の詳細に「見ている人ができること」を添えたもの。
type approvalDetail struct {
	*approval.Request
	Viewer approvalViewer `json:"viewer"`
}

// approvalViewer は、見ている人がこの申請に対してできること（画面の出し分け用。操作はサーバーが改めて確かめる）。
type approvalViewer struct {
	// CanAct は、いまの段階で承認・差戻し・却下ができる（自分の枠か、代理として）。
	CanAct bool `json:"can_act"`
	// OnBehalfOf は、代理として操作するときの本来の承認者の名前。
	OnBehalfOf []string `json:"on_behalf_of"`
}

// writeApprovalDetail は申請の詳細を、見ている人ができることを添えて返す。
func (s *Server) writeApprovalDetail(w http.ResponseWriter, r *http.Request, req *approval.Request) error {
	p := principalFrom(r.Context())
	inv, err := s.approval.Involvement(r.Context(), req.ID, p.UserID)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, approvalDetail{Request: req, Viewer: approvalViewer{
		CanAct: inv.CanAct && p.Has(rbac.PermApprovalApprove), OnBehalfOf: inv.OnBehalfOf}})
	return nil
}
