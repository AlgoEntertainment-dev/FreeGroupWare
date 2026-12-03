package server

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"strings"

	"gyomu/app/internal/approval"
	"gyomu/app/internal/audit"
	"gyomu/app/internal/biz"
	"gyomu/app/internal/httpx"
	"gyomu/app/internal/modules"
	"gyomu/app/internal/netguard"
	"gyomu/app/internal/notify"
	"gyomu/app/internal/rbac"
	"gyomu/app/internal/store"
	"gyomu/app/internal/timeutil"
	"gyomu/app/internal/trash"
)

// ---------------------------------------------------------------------------
// 承認
// ---------------------------------------------------------------------------

func (s *Server) handleListApprovals(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	p := principalFrom(ctx)

	scope, err := p.Require(rbac.PermApprovalRead)
	if err != nil {
		return err
	}
	vis, err := p.Resolve(ctx, s.db.Read(), scope)
	if err != nil {
		return err
	}

	f := approvalListFilterFor(r, p, vis)
	// 並べ替えの指定（許可リストに無い項目は 422）。見られる範囲の条件（f）は変えない
	if f.Sort, err = listSort(r, approval.ListSort); err != nil {
		return err
	}
	// 関わっていない申請は、対象の業務を見られる種別だけ（出力・詳しい画面・お知らせと同じ決まり）
	viewer, err := s.approvalViewer(ctx, p)
	if err != nil {
		return err
	}
	f.Viewer = &viewer

	list, total, err := s.approval.List(ctx, f)
	if err != nil {
		return err
	}
	if list == nil {
		list = []approval.Request{}
	}

	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": list, "total": total})
	return nil
}

// approvalListFilterFor は一覧の絞り込み条件を組み立てる。
//
// 画面の一覧と出力で同じ条件を使うため、切り出してある。
// 出力だけ広い範囲が出てしまう、という食い違いを防ぐ。
func approvalListFilterFor(r *http.Request, p *rbac.Principal, vis rbac.Visibility) approval.ListFilter {
	perPage := clampInt(queryInt(r, "per_page", 50), 1, 200)
	page := clampInt(queryInt(r, "page", 1), 1, 100000)

	f := approval.ListFilter{
		Status:         r.URL.Query().Get("status"),
		TargetType:     r.URL.Query().Get("target_type"),
		AllDepartments: vis.All,
		DepartmentIDs:  vis.DepartmentIDs,
		Limit:          perPage,
		Offset:         (page - 1) * perPage,
	}

	switch r.URL.Query().Get("view") {
	case "mine":
		// 自分が申請したもの
		id := p.UserID
		f.RequestedByUserID = &id
	case "pending":
		// 自分の承認待ち
		id := p.UserID
		f.PendingForUserID = &id
		f.AllDepartments = true
	default:
		// 権限のスコープに従う。自分の申請は常に見えるようにする。
		if vis.SelfOnly {
			id := p.UserID
			f.RequestedByUserID = &id
		}
	}
	return f
}

func (s *Server) handleGetApproval(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	p := principalFrom(ctx)

	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	req, err := s.approval.Load(ctx, id)
	if err != nil {
		return err
	}

	if !s.canViewApproval(ctx, p, req) {
		return httpx.NotFound("申請")
	}

	return s.writeApprovalDetail(w, r, req)
}

// canViewApproval は申請を閲覧してよいかを判定する（一覧・出力・お知らせと同じ決まり。approvalViewer）。
//
// 申請した本人・承認を頼まれた人（代理として頼まれている期間の人を含む）・操作した人は、いつも見られる。
// それ以外の人は「申請を見る」権限の範囲（申請した人の部署）に入り、対象の業務を見られる種別の申請だけ。
func (s *Server) canViewApproval(ctx context.Context, p *rbac.Principal, req *approval.Request) bool {
	v, err := s.approvalViewer(ctx, p)
	if err != nil {
		return false
	}
	ok, err := s.approval.CanView(ctx, v, req.ID)
	return err == nil && ok
}

// canOpenApproval は、申請の番号から、見る人がその申請の画面を開けるかを返す（canViewApproval と同じ決まり）。
// 伝票の画面の「承認の状況を見る」を、開けない人に押せるボタンとして出さないために使う。
func (s *Server) canOpenApproval(ctx context.Context, p *rbac.Principal, requestID int64) bool {
	if p == nil || requestID == 0 {
		return false
	}
	v, err := s.approvalViewer(ctx, p)
	if err != nil {
		return false
	}
	ok, err := s.approval.CanView(ctx, v, requestID)
	return err == nil && ok
}

// approvalReviewer は、業務の記録（手続き target・記録 id）の承認の申請を、見る人が申請・承認の画面で開けるかを返す
// （申請した本人・承認を頼まれた人（名指し・代理を含む）・操作した人・見られる範囲の人。canViewApproval と同じ決まり）。
// 承認を頼まれた人が、自分の見られる範囲の外の人の申請でも、承認のために中身を確かめられるようにする（見るだけ。
// 変える操作には使わない）。販売の伝票の requireSalesReadable と同じ考え方。
func (s *Server) approvalReviewer(ctx context.Context, p *rbac.Principal, target string, id int64) bool {
	req, err := s.approval.Current(ctx, target, id)
	if err != nil || req == nil {
		return false
	}
	return s.canOpenApproval(ctx, p, req.ID)
}

type submitApprovalRequest struct {
	TargetType string `json:"target_type"`
	TargetID   int64  `json:"target_id"`
	Title      string `json:"title"`
	Amount     int64  `json:"amount"`
	Comment    string `json:"comment"`
}

func (s *Server) handleSubmitApproval(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	p := principalFrom(ctx)

	var req submitApprovalRequest
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	if strings.TrimSpace(req.TargetType) == "" || req.TargetID <= 0 {
		return httpx.BadRequest("申請の対象が指定されていません。", "対象の画面から申請してください。")
	}
	// 業務の画面に申請の入口がある種別は、ここでは受け付けない（件名・金額を自由に書けるため）
	if approval.HasHook(req.TargetType) {
		return &httpx.APIError{
			Status: http.StatusConflict, Code: "use_module_screen",
			Message: "この申請は、それぞれの画面から行ってください。",
			Remedy:  "見積・請求書・勤怠・休暇などの画面にある「承認を申請する」「修正を申請」を使ってください。",
		}
	}

	result, err := s.approval.Submit(ctx, approval.SubmitInput{
		TargetType:      req.TargetType,
		TargetID:        req.TargetID,
		Title:           req.Title,
		Amount:          req.Amount,
		RequesterUserID: p.UserID,
		Comment:         req.Comment,
		IP:              netguard.RemoteIP(r),
		UserAgent:       r.UserAgent(),
		RequestID:       httpx.RequestIDFrom(ctx),
	})
	if err != nil {
		return err
	}

	httpx.WriteJSON(w, http.StatusCreated, result)
	return nil
}

type actOnApprovalRequest struct {
	Action  string `json:"action"`
	Comment string `json:"comment"`
	Version int    `json:"version"`
	// RequestKey は押し直しの識別子（同じ操作の押し直しは、2 回目を行わずに成功で返す。actionOnce）
	RequestKey string `json:"request_key"`
}

func (s *Server) handleActOnApproval(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	p := principalFrom(ctx)

	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	var req actOnApprovalRequest
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}

	// 操作ごとに必要な権限が異なる。
	// 取下げは申請者本人の操作なので、承認権限は不要。
	switch req.Action {
	case approval.ActionApprove, approval.ActionReturn, approval.ActionReject:
		if _, err := p.Require(rbac.PermApprovalApprove); err != nil {
			return httpx.Forbidden("承認を行う権限がありません。")
		}
	case approval.ActionWithdraw:
		if _, err := p.Require(rbac.PermApprovalWithdraw); err != nil {
			return httpx.Forbidden("申請を取り下げる権限がありません。")
		}
	default:
		return httpx.BadRequest("操作の種類が正しくありません。", "承認・差戻し・却下・取下げのいずれかを選んでください。")
	}
	// 画面は読み込んだときの版を必ず送る（版の無い承認で、ほかの人の操作を上書きしない）
	if err := requireVersion(req.Version); err != nil {
		return err
	}

	var result *approval.Request
	replay, err := s.actionOnce(r, req.RequestKey, "approval_"+req.Action, id, func() error {
		var err error
		result, err = s.approval.Act(ctx, approval.ActInput{
			RequestID:       id,
			Action:          req.Action,
			ActorUserID:     p.UserID,
			Comment:         req.Comment,
			ExpectedVersion: req.Version,
			IP:              netguard.RemoteIP(r),
			UserAgent:       r.UserAgent(),
			ReqID:           httpx.RequestIDFrom(ctx),
		})
		return err
	})
	if err != nil {
		return err
	}
	if replay {
		// 押し直し: 前の送信で承認などは済んでいる。いまの申請の状態を返す
		if result, err = s.approval.Load(ctx, id); err != nil {
			return err
		}
	}
	// 完全削除の承認が下りたら、**この取引の外で**実際に消す（trash/purgeapproval.go）。
	//   承認の取引の中でファイルを消すと、承認が巻き戻ってもファイルは戻らないため
	s.runApprovedPurges(r, result)

	httpx.WriteJSON(w, http.StatusOK, result)
	return nil
}

// runApprovedPurges は、承認が下りた完全削除を実際に行う。
//
// 消すのに時間がかかることがあるので、**待たずに**裏で進める（画面は承認の結果を先に返す）。
// 途中で止まっても、次の毎日の片付けのときに続きから進む。
func (s *Server) runApprovedPurges(r *http.Request, result *approval.Request) {
	if s.trash == nil || result == nil ||
		result.TargetType != trash.TargetPurge || result.Status != approval.StatusApproved {
		return
	}
	actor := bizActor(r)
	go func() {
		ctx := context.WithoutCancel(r.Context())
		if _, err := s.trash.RunApprovedPurges(ctx, actor); err != nil {
			slog.Warn("承認が下りた完全削除を行えませんでした（次の片付けで続けます）", "error", err)
		}
	}()
}

type approvalTargetDTO struct {
	Code        string `json:"code"`
	ModuleID    string `json:"module_id"`
	ModuleName  string `json:"module_name"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Enabled     bool   `json:"enabled"`
	// RouteCount は承認ルートの数（止めているものを含む）。ActiveRouteCount は使っている（止めていない）ルートの数
	RouteCount       int `json:"route_count"`
	ActiveRouteCount int `json:"active_route_count"`
	// NeedsRoute は、承認が必要な設定なのに使えるルートが無い（このままでは申請できない）。
	// 承認を勝手に不要にはせず、承認設定の画面と、その手続きの画面・操作の近く（/api/approval-readiness）で知らせる
	NeedsRoute    bool `json:"needs_route"`
	ModuleEnabled bool `json:"module_enabled"`
	Version       int  `json:"version"`
}

func (s *Server) handleListApprovalTargets(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()

	enabledModules, err := modules.EnabledSet(ctx, s.db.Read())
	if err != nil {
		return err
	}
	rows, err := s.db.Read().QueryContext(ctx, `
        SELECT t.code, t.module_id, t.name, t.description, t.enabled, t.version,
               (SELECT COUNT(*) FROM approval_route ar
                WHERE ar.target_type = t.code AND ar.deleted_at IS NULL) AS route_count,
               (SELECT COUNT(*) FROM approval_route ar
                WHERE ar.target_type = t.code AND ar.deleted_at IS NULL AND ar.is_active = 1) AS active_route_count
        FROM approval_target_type t ORDER BY t.sort_order, t.code`)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()

	list := []approvalTargetDTO{}
	for rows.Next() {
		var d approvalTargetDTO
		var enabled int
		if err := rows.Scan(&d.Code, &d.ModuleID, &d.Name, &d.Description, &enabled, &d.Version, &d.RouteCount, &d.ActiveRouteCount); err != nil {
			return err
		}
		d.Enabled = enabled == 1
		d.ModuleName = modules.Name(d.ModuleID)
		d.ModuleEnabled = enabledModules[d.ModuleID]
		if d.Code == retiredApprovalTarget {
			continue
		}
		d.NeedsRoute = d.Enabled && d.ActiveRouteCount == 0
		list = append(list, d)
	}
	if err := rows.Err(); err != nil {
		return err
	}

	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": list, "total": len(list)})
	return nil
}

func (s *Server) handleUpdateApprovalTarget(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()

	code := r.PathValue("code")
	if code == retiredApprovalTarget {
		return retiredApprovalRouteError()
	}
	var req struct {
		Enabled bool `json:"enabled"`
	}
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}

	err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		var name string
		if err := tx.QueryRowContext(ctx,
			`SELECT name FROM approval_target_type WHERE code = ?`, code).Scan(&name); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return store.ErrNotFound
			}
			return err
		}

		// 有効にするならルートが必要（承認できない状態にしない）
		if req.Enabled {
			var routes int
			if err := tx.QueryRowContext(ctx,
				`SELECT COUNT(*) FROM approval_route WHERE target_type = ? AND is_active = 1 AND deleted_at IS NULL`,
				code).Scan(&routes); err != nil {
				return err
			}
			if routes == 0 {
				return httpx.UnprocessableEntity(
					fmt.Sprintf("「%s」には承認ルートが設定されていないため、有効にできません。", name)).
					WithField("routes", "先に承認ルートを 1 つ以上作成してください。")
			}
		}

		if _, err := tx.ExecContext(ctx,
			`UPDATE approval_target_type SET enabled = ?, updated_at = ?, version = version + 1 WHERE code = ?`,
			boolToInt(req.Enabled), timeutil.NowString(), code); err != nil {
			return err
		}

		action := "無効"
		if req.Enabled {
			action = "有効"
		}
		e := auditEntryBase(r)
		e.Action = audit.ActionSettingUpdate
		e.TargetType = "approval_target_type"
		e.Summary = fmt.Sprintf("承認対象「%s」を%sにしました", name, action)
		return audit.Write(ctx, tx, e)
	})
	if err != nil {
		return err
	}

	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
	return nil
}

func (s *Server) handleListApprovalRoutes(w http.ResponseWriter, r *http.Request) error {
	list, err := approval.ListRoutes(r.Context(), s.db.Read(), r.URL.Query().Get("target_type"))
	if err != nil {
		return err
	}
	// この版では使わない承認の対象（前の版の自社の台帳）のルートは出さない
	shown := make([]approval.Route, 0, len(list))
	for _, rt := range list {
		if rt.TargetType != retiredApprovalTarget {
			shown = append(shown, rt)
		}
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": shown, "total": len(shown)})
	return nil
}

// routeStepPayload は承認ルートの 1 段階の入力。
type routeStepPayload struct {
	StepNo               int    `json:"step_no"`
	Name                 string `json:"name"`
	ApproverKind         string `json:"approver_kind"`
	ApproverUserID       *int64 `json:"approver_user_id"`
	ApproverRoleID       *int64 `json:"approver_role_id"`
	ApproverDepartmentID *int64 `json:"approver_department_id"`
	RequiredApprovals    int    `json:"required_approvals"`
	AllowSelfApprove     bool   `json:"allow_self_approve"`
}

type createRouteRequest struct {
	TargetType    string             `json:"target_type"`
	Name          string             `json:"name"`
	Priority      int                `json:"priority"`
	ConditionJSON string             `json:"condition_json"`
	IsActive      bool               `json:"is_active"`
	Steps         []routeStepPayload `json:"steps"`
	// RequestKey は作成の送信の識別子（押し直しで同じルートを二重に作らない。変更では使わない）
	RequestKey string `json:"request_key"`
}

type updateRouteRequest struct {
	createRouteRequest
	Version int `json:"version"`
}

// validateRoutePayload は承認ルートの入力を検証する。
//
// 保存前に条件式と承認者の指定を確かめる。
// 壊れた設定を保存すると、申請の時点になって初めて失敗し、原因が分かりにくくなる。
func validateRoutePayload(req createRouteRequest) error {
	verr := httpx.UnprocessableEntity("入力内容を確認してください。")

	if strings.TrimSpace(req.Name) == "" {
		verr.WithField("name", "分かりやすい名前を入力してください（例: 経費 5万円未満）。")
	}
	if strings.TrimSpace(req.TargetType) == "" {
		verr.WithField("target_type", "どの手続きの承認かを選んでください。")
	}
	if len(req.Steps) == 0 {
		verr.WithField("steps", "承認する人を 1 段階以上追加してください。")
	}
	if len(req.Steps) > 10 {
		verr.WithField("steps", "承認の段階は 10 までにしてください。")
	}
	if _, err := approval.ParseCondition(req.ConditionJSON); err != nil {
		verr.WithField("condition_json", "条件の指定が正しくありません。金額の範囲を確認してください。")
	}

	for i, st := range req.Steps {
		field := fmt.Sprintf("steps[%d]", i)
		switch st.ApproverKind {
		case approval.ApproverUser:
			if st.ApproverUserID == nil {
				verr.WithField(field, fmt.Sprintf("%d 段目: 承認する人を選んでください。", i+1))
			}
		case approval.ApproverRole:
			if st.ApproverRoleID == nil {
				verr.WithField(field, fmt.Sprintf("%d 段目: 役割を選んでください。", i+1))
			}
		case approval.ApproverDepartment:
			if st.ApproverDepartmentID == nil {
				verr.WithField(field, fmt.Sprintf("%d 段目: 部署を選んでください。", i+1))
			}
		case approval.ApproverManager:
			// 申請者の上長を自動で探すため、指定は不要
		default:
			verr.WithField(field, fmt.Sprintf("%d 段目: 承認する人の決め方を選んでください。", i+1))
		}
		if st.RequiredApprovals < 0 || st.RequiredApprovals > 20 {
			verr.WithField(field, fmt.Sprintf("%d 段目: 必要な人数は 1〜20 で指定してください。", i+1))
		}
	}

	if len(verr.Fields) > 0 {
		return verr
	}
	return nil
}

// insertRouteSteps は段階を登録する。段階番号は画面の並び順で振り直す。
func insertRouteSteps(ctx context.Context, tx *sql.Tx, routeID int64, req createRouteRequest) error {
	for i, st := range req.Steps {
		stepNo := i + 1 // 画面の並び順をそのまま段階番号にする
		required := st.RequiredApprovals
		if required <= 0 {
			required = 1
		}
		name := strings.TrimSpace(st.Name)
		if name == "" {
			name = fmt.Sprintf("%d 段目の承認", stepNo)
		}
		if _, err := tx.ExecContext(ctx, `
            INSERT INTO approval_route_step
                (route_id, step_no, name, approver_kind, approver_user_id, approver_role_id,
                 approver_department_id, required_approvals, allow_self_approve)
            VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			routeID, stepNo, name, st.ApproverKind, st.ApproverUserID, st.ApproverRoleID,
			st.ApproverDepartmentID, required, boolToInt(st.AllowSelfApprove)); err != nil {
			return err
		}
	}
	return nil
}

func (s *Server) handleCreateApprovalRoute(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	p := principalFrom(ctx)

	var req createRouteRequest
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	if req.TargetType == retiredApprovalTarget {
		return retiredApprovalRouteError()
	}
	if err := validateRoutePayload(req); err != nil {
		return err
	}

	now := timeutil.NowString()
	var newID int64

	err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		// 同じ送信の識別子で作成済みなら、前に作ったルートを返す（押し直しで二重に作らない）
		if rid, found, err := biz.LookupRequestKey(ctx, tx, req.RequestKey, "approval_route", p.UserID); err != nil || found {
			newID = rid
			return err
		}
		var exists int
		if err := tx.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM approval_target_type WHERE code = ?`, req.TargetType).Scan(&exists); err != nil {
			return err
		}
		if exists == 0 {
			return httpx.UnprocessableEntity("指定された手続きが見つかりません。").
				WithField("target_type", "一覧から選び直してください。")
		}

		// 新規作成は既定で有効にする（作ってすぐ使えるように）
		active := 1
		res, err := tx.ExecContext(ctx, `
            INSERT INTO approval_route (target_type, name, priority, condition_json, is_active, created_at, created_by, updated_at, updated_by)
            VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			req.TargetType, req.Name, req.Priority, req.ConditionJSON, active, now, p.UserID, now, p.UserID)
		if err != nil {
			return err
		}
		newID, err = res.LastInsertId()
		if err != nil {
			return err
		}
		if err := insertRouteSteps(ctx, tx, newID, req); err != nil {
			return err
		}
		if err := biz.SaveRequestKey(ctx, tx, req.RequestKey, "approval_route", newID, p.UserID); err != nil {
			return err
		}

		e := auditEntryBase(r)
		e.Action = audit.ActionCreate
		e.TargetType = "approval_route"
		e.TargetID = &newID
		e.Summary = fmt.Sprintf("承認ルート「%s」を作成しました", req.Name)
		return audit.Write(ctx, tx, e)
	})
	if err != nil {
		return err
	}

	httpx.WriteJSON(w, http.StatusCreated, createdBody(ctx, map[string]any{"id": newID}))
	return nil
}

// handleUpdateApprovalRoute はルートと段階をまとめて置き換える。
//
// 段階の追加・削除・並べ替えを画面から自由に行えるよう、
// 差分ではなく「送られてきた内容で作り直す」方式にする。
func (s *Server) handleUpdateApprovalRoute(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	p := principalFrom(ctx)

	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	var req updateRouteRequest
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	if err := validateRoutePayload(req.createRouteRequest); err != nil {
		return err
	}

	err = s.db.Tx(ctx, func(tx *sql.Tx) error {
		now := timeutil.NowString()

		// 決まったルート（業務の定義から作ったもの）は、ここでは変えない（進んでいる申請のルートを変えないため）
		if fixed, err := approval.IsFixedRoute(ctx, tx, id); err != nil {
			return err
		} else if fixed {
			return retiredApprovalRouteError()
		}
		// 承認が必要な手続きの、使っている最後のルートは止めさせない（申請できなくなるため。承認を勝手に不要にもしない）
		if !req.IsActive {
			var targetType string
			err := tx.QueryRowContext(ctx, `SELECT target_type FROM approval_route WHERE id = ? AND deleted_at IS NULL`, id).Scan(&targetType)
			switch {
			case err == nil:
				if err := lastActiveRouteGuard(ctx, tx, id, targetType, "止めると", "止められません"); err != nil {
					return err
				}
			case !errors.Is(err, sql.ErrNoRows):
				return err
			}
		}

		res, err := tx.ExecContext(ctx, `
            UPDATE approval_route
            SET name = ?, priority = ?, condition_json = ?, is_active = ?,
                updated_at = ?, updated_by = ?, version = version + 1
            WHERE id = ? AND deleted_at IS NULL AND version = ?`,
			req.Name, req.Priority, req.ConditionJSON, boolToInt(req.IsActive),
			now, p.UserID, id, req.Version)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			var exists int
			if err := tx.QueryRowContext(ctx,
				`SELECT COUNT(*) FROM approval_route WHERE id = ? AND deleted_at IS NULL`, id).
				Scan(&exists); err != nil {
				return err
			}
			if exists == 0 {
				return store.ErrNotFound
			}
			return store.ErrConflict
		}

		// 段階を作り直す
		if _, err := tx.ExecContext(ctx,
			`DELETE FROM approval_route_step WHERE route_id = ?`, id); err != nil {
			return err
		}
		if err := insertRouteSteps(ctx, tx, id, req.createRouteRequest); err != nil {
			return err
		}

		e := auditEntryBase(r)
		e.Action = audit.ActionUpdate
		e.TargetType = "approval_route"
		e.TargetID = &id
		e.Summary = fmt.Sprintf("承認ルート「%s」を変更しました", req.Name)
		e.Detail = map[string]any{"steps": len(req.Steps), "active": req.IsActive}
		return audit.Write(ctx, tx, e)
	})
	if err != nil {
		return err
	}

	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
	return nil
}

// handleListApprovers は承認者に指定できる人の一覧を返す。
//
// 承認ルートの設定画面で、IDを手入力させずに選べるようにするためのもの。
// 承認権限を持たない人を選ぶと申請が止まるため、その旨も返す。
func (s *Server) handleListApprovers(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()

	rows, err := s.db.Read().QueryContext(ctx, `
        SELECT u.id, u.login_id, u.display_name,
               COALESCE(d.name, ''),
               EXISTS (
                   SELECT 1 FROM v_user_permission vp
                   WHERE vp.user_id = u.id AND vp.permission = ?
               ) AS can_approve
        FROM app_user u
        LEFT JOIN employee e ON e.id = u.employee_id AND e.deleted_at IS NULL
        LEFT JOIN department d ON d.id = e.department_id AND d.deleted_at IS NULL
        WHERE u.deleted_at IS NULL AND u.is_active = 1
        ORDER BY d.sort_order, u.display_name`, rbac.PermApprovalApprove)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()

	type approverOption struct {
		ID             int64  `json:"id"`
		LoginID        string `json:"login_id"`
		DisplayName    string `json:"display_name"`
		DepartmentName string `json:"department_name"`
		CanApprove     bool   `json:"can_approve"`
	}

	list := []approverOption{}
	for rows.Next() {
		var o approverOption
		var canApprove int
		if err := rows.Scan(&o.ID, &o.LoginID, &o.DisplayName, &o.DepartmentName, &canApprove); err != nil {
			return err
		}
		o.CanApprove = canApprove == 1
		list = append(list, o)
	}
	if err := rows.Err(); err != nil {
		return err
	}

	// 役割と部署も、選択肢として返す
	roles, err := s.db.Read().QueryContext(ctx,
		`SELECT id, code, name FROM role WHERE deleted_at IS NULL ORDER BY sort_order, code`)
	if err != nil {
		return err
	}
	defer func() { _ = roles.Close() }()

	type roleOption struct {
		ID   int64  `json:"id"`
		Code string `json:"code"`
		Name string `json:"name"`
	}
	roleList := []roleOption{}
	for roles.Next() {
		var o roleOption
		if err := roles.Scan(&o.ID, &o.Code, &o.Name); err != nil {
			return err
		}
		roleList = append(roleList, o)
	}
	if err := roles.Err(); err != nil {
		return err
	}

	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"users": list,
		"roles": roleList,
	})
	return nil
}

// lastActiveRouteGuard は、承認が必要な設定の手続きで、使っている最後の承認ルートを削除・停止しようとしたら断る。
// そのままでは申請できなくなるため（申請できない状態を黙って作らない）。承認を勝手に不要にもしない。
// cond・refuse は「削除すると」「削除できません」のような言い方。
func lastActiveRouteGuard(ctx context.Context, tx *sql.Tx, routeID int64, targetType, cond, refuse string) error {
	var name string
	var enabled, active, others int
	if err := tx.QueryRowContext(ctx, `SELECT name, enabled FROM approval_target_type WHERE code = ?`, targetType).
		Scan(&name, &enabled); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		return err
	}
	if err := tx.QueryRowContext(ctx, `SELECT is_active FROM approval_route WHERE id = ? AND deleted_at IS NULL`, routeID).
		Scan(&active); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		return err
	}
	if enabled == 0 || active == 0 {
		return nil
	}
	if err := tx.QueryRowContext(ctx, `
        SELECT COUNT(*) FROM approval_route
        WHERE target_type = ? AND id <> ? AND is_active = 1 AND deleted_at IS NULL`, targetType, routeID).Scan(&others); err != nil {
		return err
	}
	if others > 0 {
		return nil
	}
	return httpx.UnprocessableEntity(
		fmt.Sprintf("「%s」は承認が必要な設定で、このルートが使っている最後のルートです。%s申請できなくなるため、%s。", name, cond, refuse)).
		WithField("route", "先に別の承認ルートを作るか、「承認が使える手続き」でこの手続きの承認を不要にしてから、もう一度お試しください。")
}

// handleDeleteApprovalRoute は承認ルートを削除する（ごみ箱へ）。
func (s *Server) handleDeleteApprovalRoute(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	return s.trashDelete(w, r, trash.KindApprovalRoute, id)
}

// deleteApprovalRoute は承認ルートを論理削除し、ごみ箱に入れる（進行中の申請が使っているルート・承認が必要な手続きの最後のルートは削除しない）。
func (s *Server) deleteApprovalRoute(r *http.Request, id int64) error {
	ctx := r.Context()
	p := principalFrom(ctx)

	return s.db.Tx(ctx, func(tx *sql.Tx) error {
		var name, targetType string
		var active int
		if err := tx.QueryRowContext(ctx,
			`SELECT name, target_type, is_active FROM approval_route WHERE id = ? AND deleted_at IS NULL`, id).
			Scan(&name, &targetType, &active); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return store.ErrNotFound
			}
			return err
		}
		if targetType == retiredApprovalTarget {
			return retiredApprovalRouteError()
		}

		// 進行中の申請が使っているルートは消させない
		var inUse int
		if err := tx.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM approval_request WHERE route_id = ? AND status IN ('pending','returned')`, id).
			Scan(&inUse); err != nil {
			return err
		}
		if inUse > 0 {
			return httpx.UnprocessableEntity(
				fmt.Sprintf("このルートを使っている申請が %d 件あるため削除できません。", inUse)).
				WithField("route", "対象の申請が完了するまでお待ちください。")
		}
		// 承認が必要な手続きの、使っている最後のルートは消させない（前は承認を「不要」に戻していたが、勝手に承認を外さない）
		if err := lastActiveRouteGuard(ctx, tx, id, targetType, "削除すると", "削除できません"); err != nil {
			return err
		}

		now := timeutil.NowString()
		if _, err := tx.ExecContext(ctx,
			`UPDATE approval_route SET deleted_at = ?, is_active = 0, updated_at = ?, updated_by = ?, version = version + 1
             WHERE id = ?`, now, now, p.UserID, id); err != nil {
			return err
		}
		// ごみ箱に入れる（戻すと、削除する前の「使う・使わない」に戻す）
		if err := trash.Record(ctx, tx, trash.Entry{Kind: trash.KindApprovalRoute, RecordID: id, Label: name,
			Prior: map[string]any{"is_active": active}, Actor: bizActor(r)}); err != nil {
			return err
		}

		e := auditEntryBase(r)
		e.Action = audit.ActionDelete
		e.TargetType = "approval_route"
		e.TargetID = &id
		e.Summary = fmt.Sprintf("承認ルート「%s」を削除しました（ごみ箱へ）", name)
		return audit.Write(ctx, tx, e)
	})
}

// ---------------------------------------------------------------------------
// モジュール
// ---------------------------------------------------------------------------

func (s *Server) handleListModules(w http.ResponseWriter, r *http.Request) error {
	list, err := modules.List(r.Context(), s.db.Read())
	if err != nil {
		return err
	}
	if list == nil {
		list = []modules.Module{}
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": list, "total": len(list)})
	return nil
}

func (s *Server) handleEnableModule(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	p := principalFrom(ctx)

	id := r.PathValue("id")
	withDeps := r.URL.Query().Get("with_dependencies") == "true"

	res, err := modules.Enable(ctx, s.db, id, withDeps, &p.UserID)
	if err != nil {
		return httpx.UnprocessableEntity(err.Error()).
			WithField("dependencies", "「不足しているものもまとめて有効にする」を選ぶと、一度に設定できます。")
	}

	if len(res.Changed) > 0 {
		e := auditEntryBase(r)
		e.Action = audit.ActionModuleEnable
		e.TargetType = "module"
		e.Summary = res.Message
		e.Detail = map[string]any{"modules": res.Changed}
		audit.Record(ctx, s.db.Write(), e)
	}

	httpx.WriteJSON(w, http.StatusOK, res)
	return nil
}

func (s *Server) handleDisableModule(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	p := principalFrom(ctx)

	res, err := modules.Disable(ctx, s.db, r.PathValue("id"), &p.UserID)
	if err != nil {
		return httpx.UnprocessableEntity(err.Error())
	}

	if len(res.Changed) > 0 {
		e := auditEntryBase(r)
		e.Action = audit.ActionModuleDisable
		e.TargetType = "module"
		e.Summary = res.Message
		e.Detail = map[string]any{"modules": res.Changed}
		audit.Record(ctx, s.db.Write(), e)
	}

	httpx.WriteJSON(w, http.StatusOK, res)
	return nil
}

// ---------------------------------------------------------------------------
// 操作履歴
// ---------------------------------------------------------------------------

func (s *Server) handleListAuditLogs(w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	perPage := clampInt(queryInt(r, "per_page", 50), 1, 200)
	page := clampInt(queryInt(r, "page", 1), 1, 100000)
	// 並べ替えの指定（許可リストに無い項目は 422）。絞り込みの条件は変えない
	spec, err := listSort(r, audit.ListSort)
	if err != nil {
		return err
	}

	list, total, err := audit.List(r.Context(), s.db.Read(), audit.Query{
		Action:  q.Get("action"),
		Actor:   q.Get("actor"),
		Target:  q.Get("target_type"),
		From:    q.Get("from"),
		To:      q.Get("to"),
		Keyword: q.Get("q"),
		Limit:   perPage,
		Offset:  (page - 1) * perPage,
		Sort:    spec,
	})
	if err != nil {
		return err
	}
	if list == nil {
		list = []audit.LogRow{}
	}

	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"items": list, "total": total, "page": page, "per_page": perPage,
	})
	return nil
}

// ---------------------------------------------------------------------------
// 通知
// ---------------------------------------------------------------------------

func (s *Server) handleListNotifications(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	p := principalFrom(ctx)

	perPage := clampInt(queryInt(r, "per_page", 30), 1, 200)
	page := clampInt(queryInt(r, "page", 1), 1, 100000)
	onlyUnread := r.URL.Query().Get("unread") == "true"
	// 並べ替えの指定（許可リストに無い項目は 422）。宛先（本人あて）の条件は変えない
	spec, err := listSort(r, notify.ListSort)
	if err != nil {
		return err
	}

	// いまの権限で見られる元の記録のお知らせだけ（権限を外された機能のお知らせは出さない）
	nf, err := s.notificationFilter(ctx, p)
	if err != nil {
		return err
	}
	list, total, err := notify.ListVisible(ctx, s.db.Read(), p.UserID, nf, onlyUnread, spec, perPage, (page-1)*perPage)
	if err != nil {
		return err
	}
	if list == nil {
		list = []notify.Item{}
	}
	unread, err := notify.UnreadCountVisible(ctx, s.db.Read(), p.UserID, nf)
	if err != nil {
		return err
	}

	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"items": list, "total": total, "unread": unread, "page": page, "per_page": perPage,
	})
	return nil
}

func (s *Server) handleMarkNotificationRead(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	p := principalFrom(ctx)

	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	// 自分宛の通知だけが対象（他人の通知は既読にできない）
	if err := notify.MarkRead(ctx, s.db.Write(), p.UserID, id); err != nil {
		return err
	}

	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
	return nil
}

func (s *Server) handleMarkAllNotificationsRead(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	p := principalFrom(ctx)

	// 画面に出しているお知らせ（いまの権限で見られるもの）だけを既読にする
	nf, err := s.notificationFilter(ctx, p)
	if err != nil {
		return err
	}
	n, err := notify.MarkAllReadVisible(ctx, s.db.Write(), p.UserID, nf)
	if err != nil {
		return err
	}

	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "marked": n})
	return nil
}

// ---------------------------------------------------------------------------
// 自動起動（接続設定の画面。社内 LAN の公開・VPN の接続元・ファイアウォールは handlers_network.go）
// ---------------------------------------------------------------------------

func (s *Server) handleGetAutostart(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()

	name := s.cfg.Brand.OSObjectName("")
	info, err := s.osenv.AutostartStatus(ctx, name)
	if err != nil {
		return err
	}

	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"enabled":   info.Enabled,
		"method":    info.Method,
		"name":      info.Name,
		"supported": s.osenv.Supported(),
	})
	return nil
}

func (s *Server) handleUpdateAutostart(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()

	var req struct {
		Enabled bool `json:"enabled"`
	}
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	if !s.osenv.Supported() {
		return httpx.UnprocessableEntity("この環境では自動起動を設定できません。")
	}

	name := s.cfg.Brand.OSObjectName("")

	if req.Enabled {
		exe, err := executablePath()
		if err != nil {
			return httpx.Internal(err)
		}
		if err := s.osenv.EnableAutostart(ctx, name, exe); err != nil {
			return httpx.UnprocessableEntity(err.Error())
		}
	} else {
		if err := s.osenv.DisableAutostart(ctx, name); err != nil {
			return httpx.UnprocessableEntity(err.Error())
		}
	}

	now := timeutil.NowString()
	if _, err := s.db.Write().ExecContext(ctx,
		`UPDATE app_setting SET value = ?, updated_at = ? WHERE key = 'os.autostart_enabled'`,
		fmt.Sprintf("%t", req.Enabled), now); err != nil {
		return err
	}
	if _, err := s.db.Write().ExecContext(ctx,
		`UPDATE app_setting SET value = ?, updated_at = ? WHERE key = 'os.autostart_task_name'`,
		name, now); err != nil {
		return err
	}

	label := "無効"
	if req.Enabled {
		label = "有効"
	}
	e := auditEntryBase(r)
	e.Action = audit.ActionSettingUpdate
	e.TargetType = "autostart"
	e.Summary = fmt.Sprintf("Windows起動時の自動起動を%sにしました", label)
	audit.Record(ctx, s.db.Write(), e)

	return s.handleGetAutostart(w, r)
}

// executablePath は自動起動の登録に使う実行ファイルの絶対パスを返す。
func executablePath() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("実行ファイルの場所を特定できません: %w", err)
	}
	return exe, nil
}
