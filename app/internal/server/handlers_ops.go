package server

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"gyomu/app/internal/attach"
	"gyomu/app/internal/claim"
	"gyomu/app/internal/deadline"
	"gyomu/app/internal/equipment"
	"gyomu/app/internal/expense"
	"gyomu/app/internal/httpx"
	"gyomu/app/internal/inventory"
	"gyomu/app/internal/modules"
	"gyomu/app/internal/opsscope"
	"gyomu/app/internal/rbac"
	"gyomu/app/internal/sales"
	"gyomu/app/internal/salesscope"
	"gyomu/app/internal/schedule"
	"gyomu/app/internal/store"
	"gyomu/app/internal/trash"
	"gyomu/app/internal/vehicle"
)

// ---------------------------------------------------------------------------
// 経費
// ---------------------------------------------------------------------------

// expenseAccess は経費を見られるかを確かめる（見られる範囲の外・ほかの人の下書きは「見つからない」）。own は本人の経費か。
func (s *Server) expenseAccess(r *http.Request, id int64) (*expense.Claim, bool, error) {
	ctx := r.Context()
	c, err := s.expense.Get(ctx, id)
	if err != nil {
		return nil, false, err
	}
	p := principalFrom(ctx)
	own := p.EmployeeID != nil && *p.EmployeeID == c.EmployeeID
	if !own {
		if c.Status == "draft" {
			return nil, false, httpx.NotFound("経費")
		}
		if err := s.employeeInScope(ctx, rbac.PermExpenseRead, c.EmployeeID); err != nil {
			return nil, false, err
		}
	}
	return c, own, nil
}

// expenseReadAccess は、経費を「見る」ときの確認（本人・見られる範囲の人に加えて、その経費の承認を頼まれた人）。
// reviewOnly は、承認を頼まれていることだけで見ている（見られる範囲の外）こと。変える操作（直す・申請・精算・領収書の付け外し）は
// expenseAccess を使う（承認を頼まれただけの人には許さない）。下書きは承認の申請が無いため、本人のほかは見られない。
func (s *Server) expenseReadAccess(r *http.Request, id int64) (c *expense.Claim, own, reviewOnly bool, err error) {
	c, own, err = s.expenseAccess(r, id)
	if err == nil {
		return c, own, false, nil
	}
	ctx := r.Context()
	if !s.approvalReviewer(ctx, principalFrom(ctx), expense.TargetExpense, id) {
		return nil, false, false, err
	}
	c, gerr := s.expense.Get(ctx, id)
	if gerr != nil || c.Status == "draft" {
		return nil, false, false, err
	}
	return c, false, true, nil
}

// expenseListFilter は経費の一覧の条件と見られる範囲を読む（一覧と出力で同じ条件・同じ範囲を使う）。
func (s *Server) expenseListFilter(r *http.Request) (rbac.Visibility, expense.Filter, error) {
	ctx := r.Context()
	vis, err := s.visibilityFor(ctx, rbac.PermExpenseRead)
	if err != nil {
		return vis, expense.Filter{}, err
	}
	p := principalFrom(ctx)
	var self int64
	if p.EmployeeID != nil {
		self = *p.EmployeeID
	}
	q := r.URL.Query()
	f := expense.Filter{Status: q.Get("status"), EmployeeID: queryInt64(r, "employee_id"), SelfEmployeeID: self, Q: q.Get("q")}
	if f.Sort, err = listSort(r, expense.ListSort); err != nil {
		return vis, f, err
	}
	if q.Get("mine") == "1" {
		if self == 0 {
			return vis, f, errNoEmployee()
		}
		f.EmployeeID = self
	}
	return vis, f, nil
}

func (s *Server) handleListExpenses(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	vis, f, err := s.expenseListFilter(r)
	if err != nil {
		return err
	}
	pg := readPage(r)
	f.Limit, f.Offset = pg.limit(), pg.offset()
	list, total, err := s.expense.List(ctx, vis, f)
	if err != nil {
		return err
	}
	writePage(w, list, total, pg)
	return nil
}

func (s *Server) handleGetExpense(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	c, own, reviewOnly, err := s.expenseReadAccess(r, id)
	if err != nil {
		return err
	}
	ctx := r.Context()
	// 明細の案件の番号・名前は、見る人がその案件を見てよい行だけ（本人の経費は、自分で選んだ案件なので出す）
	if err := s.hideExpenseProjects(ctx, own, c.Lines); err != nil {
		return err
	}
	p := principalFrom(ctx)
	appr, _ := s.approval.Current(ctx, expense.TargetExpense, id)
	create := own && p.Has(rbac.PermExpenseCreate)
	// 承認を頼まれていることだけで見ている人（見られる範囲の外）には、精算のボタンを出さない（押しても断られるため）
	settler := !reviewOnly && p.Has(rbac.PermExpenseSettle)
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"claim": c, "own": own, "approval": appr, "approval_required": s.expense.ApprovalRequired(ctx),
		"can": map[string]bool{
			"edit":     create && expense.Editable(c.Status),
			"submit":   create && expense.Editable(c.Status),
			"withdraw": create && (c.Status == "pending" || c.Status == "returned"),
			"delete":   create && (c.Status == "draft" || c.Status == "withdrawn"),
			"settle":   settler && c.Status == "approved",
			"unsettle": settler && c.Status == "paid",
		},
	})
	return nil
}

type expenseLineReq struct {
	SpentOn     string `json:"spent_on"`
	Category    string `json:"category"`
	Description string `json:"description"`
	Amount      int64  `json:"amount"`
	TaxRate     int    `json:"tax_rate"`
	ProjectID   *int64 `json:"project_id"`
	Note        string `json:"note"`
}

type expenseReq struct {
	Title      string           `json:"title"`
	Note       string           `json:"note"`
	Lines      []expenseLineReq `json:"lines"`
	Version    int              `json:"version"`
	RequestKey string           `json:"request_key"`
}

func (s *Server) handleSaveExpense(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	id, err := optionalPathID(r, "id")
	if err != nil {
		return err
	}
	var req expenseReq
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	emp, err := selfEmployeeID(principalFrom(ctx))
	if err != nil {
		return err
	}
	// 明細に指定できる案件は、見られる案件（案件を見る権限の範囲。選ぶ欄と同じ）と、いまの明細の案件だけ
	projects, err := s.projectRefFilter(ctx)
	if err != nil {
		return err
	}
	keep := map[int64]bool{}
	if id != 0 {
		c, own, err := s.expenseAccess(r, id)
		if err != nil {
			return err
		}
		if !own {
			return httpx.Forbidden("経費を直せるのは、申請する本人だけです。")
		}
		emp = c.EmployeeID
		for _, l := range c.Lines {
			if l.ProjectID != nil {
				keep[*l.ProjectID] = true
			}
		}
	}
	in := expense.ClaimInput{ID: id, EmployeeID: emp, Title: req.Title, Note: req.Note, Version: req.Version, RequestKey: req.RequestKey,
		Projects: projects, KeepProjects: keep}
	for _, l := range req.Lines {
		in.Lines = append(in.Lines, expense.LineInput{SpentOn: l.SpentOn, Category: l.Category, Description: l.Description,
			Amount: l.Amount, TaxRate: l.TaxRate, ProjectID: l.ProjectID, Note: l.Note})
	}
	newID, err := s.expense.Save(ctx, in, bizActor(r))
	if err != nil {
		return err
	}
	status := http.StatusOK
	if id == 0 {
		status = http.StatusCreated
	}
	httpx.WriteJSON(w, status, map[string]any{"id": newID, "message": "経費を保存しました。"})
	return nil
}

// ownExpense は、本人の経費であることを確かめて ID を返す（申請・取下げ・削除用）。
func (s *Server) ownExpense(r *http.Request) (int64, error) {
	id, err := pathID(r, "id")
	if err != nil {
		return 0, err
	}
	_, own, err := s.expenseAccess(r, id)
	if err != nil {
		return 0, err
	}
	if !own {
		return 0, httpx.Forbidden("申請した本人だけが操作できます。")
	}
	return id, nil
}

func (s *Server) handleSubmitExpense(w http.ResponseWriter, r *http.Request) error {
	id, err := s.ownExpense(r)
	if err != nil {
		return err
	}
	key, err := decodeRequestKey(w, r)
	if err != nil {
		return err
	}
	var approved bool
	replay, err := s.actionOnce(r, key, "expense_submit", id, func() error {
		var err error
		approved, err = s.expense.Submit(r.Context(), id, bizActor(r))
		return err
	})
	if err != nil {
		return err
	}
	if replay {
		// 押し直し: 前の送信で申請は済んでいる。いまの状態から「精算待ちか」を答える
		c, _, err := s.expenseAccess(r, id)
		if err != nil {
			return err
		}
		approved = c.Status == "approved" || c.Status == "paid"
	}
	msg := "経費を申請しました。承認されると精算待ちになります。"
	if approved {
		msg = "経費を申請しました（承認を使わない設定のため、そのまま精算待ちになりました）。"
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"approved": approved, "message": msg})
	return nil
}

func (s *Server) handleWithdrawExpense(w http.ResponseWriter, r *http.Request) error {
	id, err := s.ownExpense(r)
	if err != nil {
		return err
	}
	key, err := decodeRequestKey(w, r)
	if err != nil {
		return err
	}
	if _, err := s.actionOnce(r, key, "expense_withdraw", id, func() error {
		return s.expense.Withdraw(r.Context(), id, bizActor(r))
	}); err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"message": "申請を取り下げました。直して申請し直すか、削除できます。"})
	return nil
}

// handleDeleteExpense は下書き・取下げの経費を削除する（ごみ箱へ。申請した本人だけ。handlers_trash.go の deleterFor で確かめる）。
func (s *Server) handleDeleteExpense(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	return s.trashDelete(w, r, trash.KindExpense, id)
}

type settleReq struct {
	IDs    []int64 `json:"ids"`
	PaidOn string  `json:"paid_on"`
	requestKeyReq
}

func (s *Server) handleSettleExpenses(w http.ResponseWriter, r *http.Request) error {
	var req settleReq
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	// 見られる範囲の経費だけを精算できる
	for _, id := range req.IDs {
		if _, _, err := s.expenseAccess(r, id); err != nil {
			return err
		}
	}
	// まとめての精算は対象の ID を持たないため、識別子は「精算」の操作 1 回分として控える（対象は 0）
	var n int
	replay, err := s.actionOnce(r, req.RequestKey, "expense_settle", 0, func() error {
		var err error
		n, err = s.expense.Settle(r.Context(), req.IDs, req.PaidOn, bizActor(r))
		return err
	})
	if err != nil {
		return err
	}
	if replay {
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"count": len(req.IDs), "message": "前の操作で精算済みにしています（二重には精算していません）。"})
		return nil
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"count": n, "message": fmt.Sprintf("%d 件を精算済みにしました。", n)})
	return nil
}

func (s *Server) handleUnsettleExpense(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	if _, _, err := s.expenseAccess(r, id); err != nil {
		return err
	}
	var req stockReasonReq
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	if _, err := s.actionOnce(r, req.RequestKey, "expense_unsettle", id, func() error {
		return s.expense.Unsettle(r.Context(), id, req.Reason, bizActor(r))
	}); err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"message": "精算を取り消しました（精算待ちに戻しました）。"})
	return nil
}

// ---------------------------------------------------------------------------
// 経費の領収書（添付ファイル）の見られる範囲
// ---------------------------------------------------------------------------

// attachmentOwnerChecks は、見られる範囲が記録ごとに決まる添付先の確認（checkAttachmentAccess から呼ぶ）。
func (s *Server) attachmentOwnerChecks() map[string]func(r *http.Request, write bool) error {
	return map[string]func(*http.Request, bool) error{
		expense.OwnerType:           s.checkExpenseAttachment,
		string(salesscope.Customer): s.checkSalesAttachment(salesscope.Customer),
		string(salesscope.Quote):    s.checkSalesAttachment(salesscope.Quote, sales.TargetQuoteConfirm),
		string(salesscope.Order):    s.checkSalesAttachment(salesscope.Order),
		string(salesscope.Delivery): s.checkSalesAttachment(salesscope.Delivery),
		string(salesscope.Invoice):  s.checkSalesAttachment(salesscope.Invoice, invoiceApprovalTargets...),
		// 社員・申請も、詳しい画面と同じ範囲（見る権限の範囲を狭めた人が、添付から範囲の外の記録のファイルを見られないように。R-25）
		"employee":         s.checkEmployeeAttachment,
		"approval_request": s.checkApprovalAttachment,
	}
}

// checkEmployeeAttachment は、社員の添付を見られる・付けられるかを確かめる（社員の詳しい画面と同じ範囲〈employeeInScope〉。範囲の外の社員の
// 添付は、ID を直接指定しても「見つかりません」。付ける・外すのは、社員を変える権限の範囲の社員だけ〈見られるが範囲の外なら 403〉）。
func (s *Server) checkEmployeeAttachment(r *http.Request, write bool) error {
	id, err := s.attachmentOwnerID(r)
	if err != nil {
		return err
	}
	if err := s.employeeInScope(r.Context(), rbac.PermEmployeeRead, id); err != nil {
		return err
	}
	if write {
		if err := s.employeeInScope(r.Context(), rbac.PermEmployeeUpdate, id); err != nil {
			if isNotFound(err) {
				return httpx.Forbidden("この社員は、社員を変える権限の範囲の外です。")
			}
			return err
		}
	}
	return nil
}

// checkApprovalAttachment は、申請の添付を見られる・付けられるかを確かめる（申請の詳しい画面と同じ決まり〈canViewApproval: 申請した本人・
// 承認を頼まれた人・操作した人・「申請を見る」の範囲の人〉。見られない申請の添付は、ID を直接指定しても「見つかりません」。
// 付ける・外すのは、申請した本人だけ）。
func (s *Server) checkApprovalAttachment(r *http.Request, write bool) error {
	id, err := s.attachmentOwnerID(r)
	if err != nil {
		return err
	}
	ctx := r.Context()
	req, err := s.approval.Load(ctx, id)
	if err != nil {
		if isNotFound(translateError(err)) {
			return httpx.NotFound("申請")
		}
		return err
	}
	p := principalFrom(ctx)
	if !s.canViewApproval(ctx, p, req) {
		return httpx.NotFound("申請")
	}
	if write && (p == nil || req.RequesterUserID != p.UserID) {
		return httpx.Forbidden("申請の添付を付けたり外したりできるのは、申請した本人だけです。")
	}
	return nil
}

// checkSalesAttachment は、販売の伝票（お客様・見積・受注・納品・請求書）の添付を見られる・付けられるかを確かめる。
//
// 見るのは伝票を見られる人（その伝票の承認を頼まれている人を含む）。付ける・外すのは、伝票を変える権限の範囲の人。
// 範囲の外の伝票の添付は、ID を直接指定しても「見つかりません」になる。
func (s *Server) checkSalesAttachment(k salesscope.Kind, approvalTargets ...string) func(*http.Request, bool) error {
	return func(r *http.Request, write bool) error {
		kind, ok := attach.Kind(string(k))
		if !ok {
			return httpx.NotFound(k.Label())
		}
		id, err := s.attachmentOwnerID(r)
		if err != nil {
			return err
		}
		if write {
			return s.requireSalesRecord(r.Context(), k, id, kind.ReadPermission, kind.WritePermission)
		}
		return s.requireSalesReadable(r.Context(), k, id, kind.ReadPermission, approvalTargets...)
	}
}

// salesAttachmentLocked は、販売の伝票が、付けた本人でも添付を外せない状態かを返す（削除の権限のある管理者は外せる）。
// 見積は作成中で承認待ちでないとき、受注は取消・完了でないとき、納品は取消でも請求済みでもないとき、請求書は作成中のときだけ外せる。
// お客様は伝票ではないので、いつでも外せる。経費の領収書は checkExpenseAttachment が直せる状態かを確かめる。
// （付けた本人が外せるようにしたとき、確定・発行したあとの伝票からも外せていた。全体の模擬試験で発見）
func (s *Server) salesAttachmentLocked(ctx context.Context, ownerType string, ownerID int64) (bool, error) {
	q := s.db.Read()
	var status string
	var err error
	switch ownerType {
	case string(salesscope.Quote):
		if err = q.QueryRowContext(ctx, `SELECT status FROM quote WHERE id = ?`, ownerID).Scan(&status); err == nil {
			if status != sales.QuoteDraft {
				return true, nil
			}
			return s.approval.IsLocked(ctx, sales.TargetQuoteConfirm, ownerID)
		}
	case string(salesscope.Order):
		if err = q.QueryRowContext(ctx, `SELECT status FROM sales_order WHERE id = ?`, ownerID).Scan(&status); err == nil {
			return status == sales.OrderCancelled || status == sales.OrderClosed, nil
		}
	case string(salesscope.Delivery):
		var invoiced int
		if err = q.QueryRowContext(ctx, `
            SELECT status, (SELECT COUNT(*) FROM delivery_line WHERE delivery_id = delivery.id AND invoiced = 1)
            FROM delivery WHERE id = ?`, ownerID).Scan(&status, &invoiced); err == nil {
			return status == sales.DeliveryCancelled || invoiced > 0, nil
		}
	case string(salesscope.Invoice):
		if err = q.QueryRowContext(ctx, `SELECT status FROM invoice WHERE id = ?`, ownerID).Scan(&status); err == nil {
			return status != sales.InvoiceDraft, nil
		}
	default:
		return false, nil
	}
	if errors.Is(err, sql.ErrNoRows) {
		return false, httpx.NotFound("伝票")
	}
	return false, err
}

// checkSalesRefs は、ほかの機能（クレーム・案件など）の記録にひも付けるお客様・受注が、選べる範囲にあるかを確かめる。
// 範囲の外は「見つかりません」と同じ扱い（ID を直接指定されてもひも付けない）。
// 変更で今のひも付けのまま（keep*）なら確かめない（ほかの人がひも付けたものを外さずに保存できるように）。
func (s *Server) checkSalesRefs(ctx context.Context, customerID, orderID, keepCustomer, keepOrder *int64) error {
	p := principalFrom(ctx)
	same := func(a, b *int64) bool { return a != nil && b != nil && *a == *b }
	if customerID != nil && *customerID > 0 && !same(customerID, keepCustomer) {
		a, err := salesscope.PickCustomers(ctx, s.db.Read(), p)
		if err != nil {
			return err
		}
		ok, err := salesscope.CanSee(ctx, s.db.Read(), salesscope.Customer, *customerID, a)
		if err != nil {
			return err
		}
		if !ok {
			return httpx.UnprocessableEntity("お客様が見つかりません。選び直してください。").WithField("customer_id", "お客様が見つかりません。選び直してください。")
		}
	}
	if orderID != nil && *orderID > 0 && !same(orderID, keepOrder) {
		a, err := salesscope.PickOrders(ctx, s.db.Read(), p)
		if err != nil {
			return err
		}
		ok, err := salesscope.CanSee(ctx, s.db.Read(), salesscope.Order, *orderID, a)
		if err != nil {
			return err
		}
		if !ok {
			return httpx.UnprocessableEntity("受注が見つかりません。選び直してください。").WithField("order_id", "受注が見つかりません。選び直してください。")
		}
	}
	return nil
}

// recentClaimsOf は、お客様の画面に出す最近のクレーム（5 件。クレームを見る権限の範囲のものだけ）を返す。
func (s *Server) recentClaimsOf(ctx context.Context, customerID int64) ([]claim.Claim, error) {
	access, err := s.opsFilter(ctx, rbac.PermClaimRead)
	if err != nil {
		return nil, err
	}
	list, _, err := s.claim.List(ctx, claim.Filter{CustomerID: customerID, Limit: 5, Access: access})
	if err != nil {
		return nil, err
	}
	if err := s.hideClaimOrders(ctx, list); err != nil {
		return nil, err
	}
	return list, s.hideClaimProjects(ctx, list)
}

// attachmentOwnerID は、添付の操作の対象の記録の ID（一覧・登録は owner_id、ダウンロード・削除は添付ファイルから）。
func (s *Server) attachmentOwnerID(r *http.Request) (int64, error) {
	if r.PathValue("id") != "" {
		id, err := pathID(r, "id")
		if err != nil {
			return 0, err
		}
		att, err := s.attach.Get(r.Context(), id)
		if err != nil {
			return 0, err
		}
		return att.OwnerID, nil
	}
	id, err := strconv.ParseInt(r.FormValue("owner_id"), 10, 64)
	if err != nil || id <= 0 {
		return 0, httpx.BadRequest("添付先が指定されていません。", "画面から操作し直してください。")
	}
	return id, nil
}

// checkExpenseAttachment は、経費の領収書を見られる・付けられるかを確かめる。
// 見るのは経費を見られる人。付ける・外すのは、本人が直せるとき（下書き・差戻し・取下げ）だけ。
func (s *Server) checkExpenseAttachment(r *http.Request, write bool) error {
	id, err := s.attachmentOwnerID(r)
	if err != nil {
		return err
	}
	if !write {
		// 見るのは、経費を見られる人と、その経費の承認を頼まれた人（承認のために領収書を確かめる）
		_, _, _, err := s.expenseReadAccess(r, id)
		return err
	}
	c, own, err := s.expenseAccess(r, id)
	if err != nil {
		return err
	}
	if !own || !expense.Editable(c.Status) {
		return httpx.Forbidden("領収書を付けたり外したりできるのは、申請した本人が直せるとき（下書き・差戻し・取下げ）だけです。")
	}
	return nil
}

// ---------------------------------------------------------------------------
// 備品（見られる備品は、備品を見る権限の範囲。管理する人の部署・全社共通・自分のもの。opsscope）
// ---------------------------------------------------------------------------

// equipmentFilter は備品の一覧の条件と見られる範囲を読む（一覧と出力で同じ条件・同じ範囲を使う）。
func (s *Server) equipmentFilter(r *http.Request) (equipment.Filter, error) {
	q := r.URL.Query()
	f := equipment.Filter{Q: q.Get("q"), Status: q.Get("status"), IncludeRetired: q.Get("all") == "1"}
	var err error
	if f.Access, err = s.opsFilter(r.Context(), rbac.PermEquipmentRead); err != nil {
		return f, err
	}
	if f.Sort, err = listSort(r, equipment.ListSort); err != nil {
		return f, err
	}
	if q.Get("mine") == "1" {
		self, err := selfEmployeeID(principalFrom(r.Context()))
		if err != nil {
			return f, err
		}
		f.BorrowerEmployeeID = self
	}
	return f, nil
}

func (s *Server) handleListEquipment(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	p := principalFrom(ctx)
	f, err := s.equipmentFilter(r)
	if err != nil {
		return err
	}
	list, err := s.equipment.List(ctx, f)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": list, "self_employee_id": p.EmployeeID,
		"can": map[string]bool{"manage": p.Has(rbac.PermEquipmentManage), "lend": p.Has(rbac.PermEquipmentLoan)}})
	return nil
}

func (s *Server) handleGetEquipment(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	// 備品を見る権限の範囲の外の備品は、無い備品と同じ「見つかりません」
	if err := s.requireOpsRecord(ctx, opsscope.Equipment, id, rbac.PermEquipmentRead); err != nil {
		return err
	}
	e, err := s.equipment.Get(ctx, id)
	if err != nil {
		return err
	}
	access, err := s.opsFilter(ctx, rbac.PermEquipmentRead)
	if err != nil {
		return err
	}
	loans, err := s.equipment.Loans(ctx, equipment.LoanFilter{EquipmentID: id, Limit: 100, Access: access})
	if err != nil {
		return err
	}
	insp, err := s.equipment.Inspections(ctx, id)
	if err != nil {
		return err
	}
	p := principalFrom(ctx)
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"equipment": e, "loans": loans, "inspections": insp, "self_employee_id": p.EmployeeID,
		"can": map[string]bool{"manage": s.canOps(ctx, opsscope.Equipment, id, rbac.PermEquipmentManage),
			"lend": s.canOps(ctx, opsscope.Equipment, id, rbac.PermEquipmentLoan)}})
	return nil
}

type equipmentReq struct {
	Code              string `json:"code"`
	Name              string `json:"name"`
	Category          string `json:"category"`
	Location          string `json:"location"`
	Status            string `json:"status"`
	ManagerEmployeeID *int64 `json:"manager_employee_id"`
	PurchasedOn       string `json:"purchased_on"`
	InspectionDueOn   string `json:"inspection_due_on"`
	Note              string `json:"note"`
	Version           int    `json:"version"`
	RequestKey        string `json:"request_key"`
}

func (s *Server) handleSaveEquipment(w http.ResponseWriter, r *http.Request) error {
	id, err := optionalPathID(r, "id")
	if err != nil {
		return err
	}
	var req equipmentReq
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	if id > 0 {
		if err := s.requireOpsRecord(r.Context(), opsscope.Equipment, id, rbac.PermEquipmentRead, rbac.PermEquipmentManage); err != nil {
			return err
		}
	}
	newID, err := s.equipment.Save(r.Context(), equipment.Input{
		ID: id, Code: req.Code, Name: req.Name, Category: req.Category, Location: req.Location, Status: req.Status,
		ManagerEmployeeID: req.ManagerEmployeeID, PurchasedOn: req.PurchasedOn, InspectionDueOn: req.InspectionDueOn,
		Note: req.Note, Version: req.Version, RequestKey: req.RequestKey,
	}, bizActor(r))
	if err != nil {
		return err
	}
	status := http.StatusOK
	if id == 0 {
		status = http.StatusCreated
	}
	httpx.WriteJSON(w, status, createdBody(r.Context(), map[string]any{"id": newID, "message": "備品を保存しました。"}))
	return nil
}

func (s *Server) handleDeleteEquipment(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	return s.trashDelete(w, r, trash.KindEquipment, id)
}

type lendReq struct {
	EmployeeID int64  `json:"employee_id"`
	LentOn     string `json:"lent_on"`
	DueOn      string `json:"due_on"`
	Purpose    string `json:"purpose"`
	Note       string `json:"note"`
	RequestKey string `json:"request_key"`
}

// handleLendEquipment は貸出を登録する。自分が借りるのは誰でも、ほかの人への貸出は備品を管理する人だけ。
func (s *Server) handleLendEquipment(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	var req lendReq
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	if err := s.requireOpsRecord(ctx, opsscope.Equipment, id, rbac.PermEquipmentRead, rbac.PermEquipmentLoan); err != nil {
		return err
	}
	p := principalFrom(ctx)
	emp := req.EmployeeID
	if emp == 0 || (p.EmployeeID != nil && emp == *p.EmployeeID) {
		self, err := selfEmployeeID(p)
		if err != nil {
			return err
		}
		emp = self
	} else if !p.Has(rbac.PermEquipmentManage) {
		return httpx.Forbidden("ほかの人への貸し出しは、備品を管理する人だけが登録できます。")
	}
	loanID, err := s.equipment.Lend(ctx, equipment.LoanInput{EquipmentID: id, EmployeeID: emp, LentOn: req.LentOn, DueOn: req.DueOn,
		Purpose: req.Purpose, Note: req.Note, RequestKey: req.RequestKey}, bizActor(r))
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusCreated, map[string]any{"id": loanID, "message": "貸し出しを登録しました。"})
	return nil
}

// loanFilter は貸出の一覧の条件（備品・貸出中だけ・自分が借りたもの・期間）と見られる範囲を読む（一覧と出力で同じ条件・同じ範囲を使う）。
func (s *Server) loanFilter(r *http.Request) (equipment.LoanFilter, error) {
	q := r.URL.Query()
	f := equipment.LoanFilter{EquipmentID: queryInt64(r, "equipment_id"), OpenOnly: q.Get("open") == "1",
		From: dateParam(r, "from"), To: dateParam(r, "to")}
	// 並べ替えの指定（許可リストに無い項目は 422）。一覧と出力で同じ並び順にする
	var err error
	if f.Access, err = s.opsFilter(r.Context(), rbac.PermEquipmentRead); err != nil {
		return f, err
	}
	if f.Sort, err = listSort(r, equipment.LoanSort); err != nil {
		return f, err
	}
	if q.Get("mine") == "1" {
		self, err := selfEmployeeID(principalFrom(r.Context()))
		if err != nil {
			return f, err
		}
		f.EmployeeID = self
	}
	return f, nil
}

func (s *Server) handleListEquipmentLoans(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	f, err := s.loanFilter(r)
	if err != nil {
		return err
	}
	list, err := s.equipment.Loans(ctx, f)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": list})
	return nil
}

type returnReq struct {
	ReturnedOn string `json:"returned_on"`
	requestKeyReq
}

// handleReturnEquipment は返却を登録する（借りた本人か、備品を管理する人）。
func (s *Server) handleReturnEquipment(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	loanID, err := pathID(r, "id")
	if err != nil {
		return err
	}
	loan, err := s.equipment.Loan(ctx, loanID)
	if errors.Is(err, store.ErrNotFound) {
		// 無い貸出も、見られない備品の貸出と同じ文の「見つかりません」（文の違いから、有るかどうかが分からないように）
		return httpx.NotFound("貸出")
	}
	if err != nil {
		return err
	}
	// 見られない備品の貸出は「見つかりません」
	if err := s.requireOpsRecord(ctx, opsscope.Equipment, loan.EquipmentID, rbac.PermEquipmentRead); err != nil {
		if isNotFound(err) {
			return httpx.NotFound("貸出")
		}
		return err
	}
	p := principalFrom(ctx)
	if (p.EmployeeID == nil || *p.EmployeeID != loan.EmployeeID) && !s.canOps(ctx, opsscope.Equipment, loan.EquipmentID, rbac.PermEquipmentManage) {
		return httpx.Forbidden("返却は、借りた本人か備品を管理する人が登録します。")
	}
	var req returnReq
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	if _, err := s.actionOnce(r, req.RequestKey, "equipment_return", loanID, func() error {
		return s.equipment.Return(ctx, loanID, req.ReturnedOn, bizActor(r))
	}); err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"message": "返却を登録しました。"})
	return nil
}

type inspectionReq struct {
	InspectedOn string `json:"inspected_on"`
	Result      string `json:"result"`
	NextDueOn   string `json:"next_due_on"`
	Note        string `json:"note"`
	RequestKey  string `json:"request_key"`
}

func (s *Server) handleInspectEquipment(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	var req inspectionReq
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	if err := s.requireOpsRecord(r.Context(), opsscope.Equipment, id, rbac.PermEquipmentRead, rbac.PermEquipmentManage); err != nil {
		return err
	}
	newID, err := s.equipment.Inspect(r.Context(), equipment.InspectionInput{EquipmentID: id, InspectedOn: req.InspectedOn,
		Result: req.Result, NextDueOn: req.NextDueOn, Note: req.Note, RequestKey: req.RequestKey}, bizActor(r))
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusCreated, createdBody(r.Context(), map[string]any{"id": newID, "message": "点検を記録しました。"}))
	return nil
}

// ---------------------------------------------------------------------------
// 車両
// ---------------------------------------------------------------------------

// vehiclesIncludeInactive は、使わない車も一覧に出すか（all=1 で、車両を管理する人だけ）。一覧と出力で同じ条件を使う。
func vehiclesIncludeInactive(r *http.Request) bool {
	return r.URL.Query().Get("all") == "1" && principalFrom(r.Context()).Has(rbac.PermVehicleManage)
}

// visibleVehicles は、車両を見る権限の範囲の車の一覧を返す（車両は全社共通。自分のみの範囲では、運転・予約した車だけ。一覧と出力で同じ）。
func (s *Server) visibleVehicles(r *http.Request) ([]vehicle.Vehicle, error) {
	spec, err := listSort(r, vehicle.ListSort)
	if err != nil {
		return nil, err
	}
	a, err := s.opsAccess(r.Context(), rbac.PermVehicleRead)
	if err != nil {
		return nil, err
	}
	return s.vehicle.ListFor(r.Context(), a, vehiclesIncludeInactive(r), spec)
}

func (s *Server) handleListVehicles(w http.ResponseWriter, r *http.Request) error {
	p := principalFrom(r.Context())
	list, err := s.visibleVehicles(r)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": list,
		"can": map[string]bool{"manage": p.Has(rbac.PermVehicleManage), "use": p.Has(rbac.PermVehicleUse)}})
	return nil
}

// handleGetVehicle は車 1 台と、運転の記録・これから 60 日の予約を返す。
func (s *Server) handleGetVehicle(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	// 車両を見る権限の範囲の外の車は、無い車と同じ「見つかりません」
	if err := s.requireOpsRecord(ctx, opsscope.Vehicle, id, rbac.PermVehicleRead); err != nil {
		return err
	}
	v, err := s.vehicle.Get(ctx, id)
	if err != nil {
		return err
	}
	access, err := s.opsFilter(ctx, rbac.PermVehicleRead)
	if err != nil {
		return err
	}
	// 運転の記録は、見られるもの（運転した人の部署・自分の記録）だけ
	logs, err := s.vehicle.ListLogs(ctx, vehicle.LogFilter{VehicleID: id, IncludeInactive: true, Limit: 50, Access: access})
	if err != nil {
		return err
	}
	from := todayDate()
	sv, err := s.scheduleViewer(r)
	if err != nil {
		return err
	}
	events, err := s.schedule.Events(ctx, sv, schedule.Filter{From: from, To: opsShiftDate(from, 60), VehicleID: id})
	if err != nil {
		return err
	}
	p := principalFrom(ctx)
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"vehicle": v, "logs": logs, "reservations": events, "self_employee_id": p.EmployeeID,
		"can": map[string]bool{"manage": s.canOps(ctx, opsscope.Vehicle, id, rbac.PermVehicleManage),
			"use": s.canOps(ctx, opsscope.Vehicle, id, rbac.PermVehicleUse)}})
	return nil
}

type vehicleReq struct {
	Name            string `json:"name"`
	PlateNo         string `json:"plate_no"`
	Capacity        int    `json:"capacity"`
	InspectionDueOn string `json:"inspection_due_on"`
	InsuranceDueOn  string `json:"insurance_due_on"`
	OdometerKm      int64  `json:"odometer_km"`
	IsActive        *bool  `json:"is_active"`
	Note            string `json:"note"`
	Version         int    `json:"version"`
	RequestKey      string `json:"request_key"`
}

func (s *Server) handleSaveVehicle(w http.ResponseWriter, r *http.Request) error {
	id, err := optionalPathID(r, "id")
	if err != nil {
		return err
	}
	var req vehicleReq
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	if id > 0 {
		if err := s.requireOpsRecord(r.Context(), opsscope.Vehicle, id, rbac.PermVehicleRead, rbac.PermVehicleManage); err != nil {
			return err
		}
	}
	active := true
	if req.IsActive != nil {
		active = *req.IsActive
	}
	newID, err := s.vehicle.Save(r.Context(), vehicle.Input{
		ID: id, Name: req.Name, PlateNo: req.PlateNo, Capacity: req.Capacity, InspectionDueOn: req.InspectionDueOn,
		InsuranceDueOn: req.InsuranceDueOn, OdometerKm: req.OdometerKm, IsActive: active, Note: req.Note, Version: req.Version,
		RequestKey: req.RequestKey,
	}, bizActor(r))
	if err != nil {
		return err
	}
	status := http.StatusOK
	if id == 0 {
		status = http.StatusCreated
	}
	httpx.WriteJSON(w, status, createdBody(r.Context(), map[string]any{"id": newID, "message": "車を保存しました。"}))
	return nil
}

func (s *Server) handleDeleteVehicle(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	return s.trashDelete(w, r, trash.KindVehicle, id)
}

type vehicleLogReq struct {
	EmployeeID *int64 `json:"employee_id"`
	DrivenOn   string `json:"driven_on"`
	StartKm    int64  `json:"start_km"`
	EndKm      int64  `json:"end_km"`
	Purpose    string `json:"purpose"`
	Note       string `json:"note"`
	RequestKey string `json:"request_key"`
}

// handleAddVehicleLog は運転の記録を追加する。運転した人は本人（ほかの人の分は車両を管理する人だけ）。
func (s *Server) handleAddVehicleLog(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	var req vehicleLogReq
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	if err := s.requireOpsRecord(ctx, opsscope.Vehicle, id, rbac.PermVehicleRead, rbac.PermVehicleUse); err != nil {
		return err
	}
	p := principalFrom(ctx)
	emp := req.EmployeeID
	if emp == nil || *emp == 0 || (p.EmployeeID != nil && *emp == *p.EmployeeID) {
		emp = p.EmployeeID
	} else if !p.Has(rbac.PermVehicleManage) {
		return httpx.Forbidden("ほかの人の運転の記録は、車両を管理する人だけが登録できます。")
	}
	logID, err := s.vehicle.AddLog(ctx, vehicle.LogInput{VehicleID: id, EmployeeID: emp, DrivenOn: req.DrivenOn, StartKm: req.StartKm,
		EndKm: req.EndKm, Purpose: req.Purpose, Note: req.Note, RequestKey: req.RequestKey}, bizActor(r))
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusCreated, map[string]any{"id": logID, "message": "運転の記録を追加しました。"})
	return nil
}

func (s *Server) handleDeleteVehicleLog(w http.ResponseWriter, r *http.Request) error {
	if _, err := pathID(r, "id"); err != nil {
		return err
	}
	logID, err := pathID(r, "logId")
	if err != nil {
		return err
	}
	return s.trashDelete(w, r, trash.KindVehicleLog, logID)
}

// ---------------------------------------------------------------------------
// クレーム
// ---------------------------------------------------------------------------

// claimFilter はクレームの一覧の条件と見られる範囲を読む（一覧と出力で同じ条件・同じ範囲を使う）。
// 見られるクレームは、クレームを見る権限の範囲（担当者・受け付けた人の部署・全社共通・自分のもの。opsscope）。
func (s *Server) claimFilter(r *http.Request) (claim.Filter, error) {
	q := r.URL.Query()
	f := claim.Filter{Q: q.Get("q"), Status: q.Get("status"), OpenOnly: q.Get("open") == "1", CustomerID: queryInt64(r, "customer_id")}
	var err error
	if f.Access, err = s.opsFilter(r.Context(), rbac.PermClaimRead); err != nil {
		return f, err
	}
	if f.Sort, err = listSort(r, claim.ListSort); err != nil {
		return f, err
	}
	if q.Get("mine") == "1" {
		self, err := selfEmployeeID(principalFrom(r.Context()))
		if err != nil {
			return f, err
		}
		f.AssigneeEmployeeID = self
	}
	return f, nil
}

func (s *Server) handleListClaims(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	pg := readPage(r)
	f, err := s.claimFilter(r)
	if err != nil {
		return err
	}
	f.Limit, f.Offset = pg.limit(), pg.offset()
	list, total, err := s.claim.List(ctx, f)
	if err != nil {
		return err
	}
	// ひも付けた受注・案件の番号は、それぞれを見てよい行だけ
	if err := s.hideClaimOrders(ctx, list); err != nil {
		return err
	}
	if err := s.hideClaimProjects(ctx, list); err != nil {
		return err
	}
	writePage(w, list, total, pg)
	return nil
}

func (s *Server) handleGetClaim(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	// クレームを見る権限の範囲の外のクレームは、無いクレームと同じ「見つかりません」
	if err := s.requireOpsRecord(ctx, opsscope.Claim, id, rbac.PermClaimRead); err != nil {
		return err
	}
	c, err := s.claim.Get(ctx, id)
	if err != nil {
		return err
	}
	one := []claim.Claim{*c}
	if err := s.hideClaimOrders(ctx, one); err != nil {
		return err
	}
	if err := s.hideClaimProjects(ctx, one); err != nil {
		return err
	}
	c = &one[0]
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"claim": c, "can": map[string]bool{
		"update": s.canOps(ctx, opsscope.Claim, id, rbac.PermClaimUpdate),
		// 削除は、対応の記録（変更）とは別の強い操作
		"delete": s.canOps(ctx, opsscope.Claim, id, rbac.PermClaimDelete),
	}})
	return nil
}

type claimReq struct {
	CustomerID           *int64 `json:"customer_id"`
	CustomerName         string `json:"customer_name"`
	ReceivedOn           string `json:"received_on"`
	ReceivedByEmployeeID *int64 `json:"received_by_employee_id"`
	Channel              string `json:"channel"`
	Severity             string `json:"severity"`
	Title                string `json:"title"`
	Detail               string `json:"detail"`
	Status               string `json:"status"`
	AssigneeEmployeeID   *int64 `json:"assignee_employee_id"`
	ResponseDueOn        string `json:"response_due_on"`
	ResolvedOn           string `json:"resolved_on"`
	Cause                string `json:"cause"`
	Countermeasure       string `json:"countermeasure"`
	ProjectID            *int64 `json:"project_id"`
	OrderID              *int64 `json:"order_id"`
	Version              int    `json:"version"`
	RequestKey           string `json:"request_key"`
}

func (s *Server) handleSaveClaim(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	id, err := optionalPathID(r, "id")
	if err != nil {
		return err
	}
	var req claimReq
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	recv := req.ReceivedByEmployeeID
	if id == 0 && (recv == nil || *recv == 0) {
		recv = principalFrom(ctx).EmployeeID
	}
	var keepCustomer, keepOrder, keepProject *int64
	if id > 0 {
		// 見られないクレームは「見つかりません」、見られるが変更の権限の範囲の外なら 403
		if err := s.requireOpsRecord(ctx, opsscope.Claim, id, rbac.PermClaimRead, rbac.PermClaimUpdate); err != nil {
			return err
		}
		cur, err := s.claim.Get(ctx, id)
		if err != nil {
			return err
		}
		keepCustomer, keepOrder, keepProject = cur.CustomerID, cur.OrderID, cur.ProjectID
		// 見せていない受注（見る権限の範囲の外）のひも付けは、画面から送られてこないため、そのまま残す
		if cur.OrderID != nil && req.OrderID == nil {
			visible, err := s.visibleOrders(ctx, []int64{*cur.OrderID})
			if err != nil {
				return err
			}
			if !visible[*cur.OrderID] {
				req.OrderID = cur.OrderID
			}
		}
		// 見せていない案件（案件を見る権限の範囲の外）のひも付けも、同じくそのまま残す
		if cur.ProjectID != nil && req.ProjectID == nil {
			visible, err := s.visibleProjects(ctx, []int64{*cur.ProjectID})
			if err != nil {
				return err
			}
			if !visible[*cur.ProjectID] {
				req.ProjectID = cur.ProjectID
			}
		}
	}
	if err := s.checkSalesRefs(ctx, req.CustomerID, req.OrderID, keepCustomer, keepOrder); err != nil {
		return err
	}
	// 案件を新しくひも付けるときは、見られる案件だけ（範囲の外は、無い案件と同じ「案件が見つかりません」）
	var projects *opsscope.Access
	if !sameID(req.ProjectID, keepProject) {
		if projects, err = s.projectRefFilter(ctx); err != nil {
			return err
		}
	}
	newID, err := s.claim.Save(ctx, claim.Input{
		ID: id, CustomerID: req.CustomerID, CustomerName: req.CustomerName, ReceivedOn: req.ReceivedOn, ReceivedByEmployeeID: recv,
		Channel: req.Channel, Severity: req.Severity, Title: req.Title, Detail: req.Detail, Status: req.Status,
		AssigneeEmployeeID: req.AssigneeEmployeeID, ResponseDueOn: req.ResponseDueOn, ResolvedOn: req.ResolvedOn, Cause: req.Cause,
		Countermeasure: req.Countermeasure, ProjectID: req.ProjectID, OrderID: req.OrderID, Version: req.Version, RequestKey: req.RequestKey,
		Projects: projects,
	}, bizActor(r))
	if err != nil {
		return err
	}
	status := http.StatusOK
	if id == 0 {
		status = http.StatusCreated
	}
	httpx.WriteJSON(w, status, map[string]any{"id": newID, "message": "クレームを保存しました。"})
	return nil
}

func (s *Server) handleDeleteClaim(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	return s.trashDelete(w, r, trash.KindClaim, id)
}

type claimActionReq struct {
	ActedOn    string `json:"acted_on"`
	Kind       string `json:"kind"`
	Note       string `json:"note"`
	EmployeeID *int64 `json:"employee_id"`
	RequestKey string `json:"request_key"`
}

func (s *Server) handleAddClaimAction(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	var req claimActionReq
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	if err := s.requireOpsRecord(ctx, opsscope.Claim, id, rbac.PermClaimRead, rbac.PermClaimUpdate); err != nil {
		return err
	}
	emp := req.EmployeeID
	if emp == nil || *emp == 0 {
		emp = principalFrom(ctx).EmployeeID
	}
	newID, err := s.claim.AddAction(ctx, claim.ActionInput{ClaimID: id, ActedOn: req.ActedOn, Kind: req.Kind, Note: req.Note,
		EmployeeID: emp, RequestKey: req.RequestKey}, bizActor(r))
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusCreated, map[string]any{"id": newID, "message": "対応の経過を記録しました。"})
	return nil
}

// ---------------------------------------------------------------------------
// 期限通知
// ---------------------------------------------------------------------------

// deadlineSourcesFor は、p が見られる期限の連携元を返す（deadlineSources と同じ決まり）。
func (s *Server) deadlineSourcesFor(ctx context.Context, p *rbac.Principal) ([]string, error) {
	enabled, err := modules.EnabledSet(ctx, s.db.Read())
	if err != nil {
		return nil, err
	}
	out := []string{}
	for _, src := range deadline.Sources() {
		if enabled[src.Module] && (src.ReadPermission == "" || p.Has(src.ReadPermission)) {
			out = append(out, src.Code)
		}
	}
	return out, nil
}

// deadlineVisible は、見る人が見られる期限（連携元と、販売の伝票などの部署ごとの範囲）を返す。
func (s *Server) deadlineVisible(ctx context.Context) (deadline.Visible, error) {
	return s.deadlineVisibleFor(ctx, principalFrom(ctx))
}

// deadlineVisibleFor は、p が見られる期限を返す（deadlineVisible と同じ決まり。お知らせの絞り込みにも使う）。
func (s *Server) deadlineVisibleFor(ctx context.Context, p *rbac.Principal) (deadline.Visible, error) {
	sources, err := s.deadlineSourcesFor(ctx, p)
	if err != nil {
		return deadline.Visible{}, err
	}
	scopes, err := deadline.ScopesFor(ctx, s.db.Read(), p, sources)
	if err != nil {
		return deadline.Visible{}, err
	}
	v := deadline.Visible{Sources: sources, Scopes: scopes}
	// 期限の一覧を見る権限の範囲が「自分のみ」なら、そのうち自分が担当の期限だけ（部署の範囲は、連携元ごとの範囲で決まる）
	if scope, ok := p.Can(rbac.PermDeadlineRead); ok && scope == rbac.ScopeSelf {
		v.SelfOnly, v.Self = true, -1
		if p.EmployeeID != nil {
			v.Self = *p.EmployeeID
		}
	}
	return v, nil
}

// deadlineFilter は期限の一覧の条件（見られる連携元と範囲・状態・自分が担当のものだけ）を読む（一覧と出力で同じ条件を使う）。
func (s *Server) deadlineFilter(r *http.Request) (deadline.Filter, deadline.Visible, error) {
	ctx := r.Context()
	v, err := s.deadlineVisible(ctx)
	if err != nil {
		return deadline.Filter{}, v, err
	}
	q := r.URL.Query()
	f := v.Filter()
	f.Status = q.Get("status")
	// 並べ替えの指定（許可リストに無い項目は 422）。見られる連携元と範囲（Sources・Scopes）は変えない
	if f.Sort, err = listSort(r, deadline.ListSort); err != nil {
		return f, v, err
	}
	if q.Get("mine") == "1" {
		self, err := selfEmployeeID(principalFrom(ctx))
		if err != nil {
			return f, v, err
		}
		f.AssigneeEmployeeID = self
	}
	return f, v, nil
}

func (s *Server) handleListDeadlines(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	f, v, err := s.deadlineFilter(r)
	if err != nil {
		return err
	}
	// ページ送りは page・per_page を付けたときだけ（付けないときは、これまでどおり先頭から 300 件まで）
	q := r.URL.Query()
	paged := q.Has("page") || q.Has("per_page")
	pg := readPage(r)
	if paged {
		f.Limit, f.Offset = pg.limit(), pg.offset()
	}
	sources := v.Sources
	p := principalFrom(ctx)
	items, err := s.deadline.Items(ctx, f)
	if err != nil {
		return err
	}
	total, err := s.deadline.Count(ctx, f)
	if err != nil {
		return err
	}
	labels := map[string]string{}
	for _, code := range sources {
		if src, ok := deadline.Lookup(code); ok {
			labels[code] = src.Label
		}
	}
	res := map[string]any{"items": items, "total": total, "sources": labels, "self_employee_id": p.EmployeeID,
		"can_manage": p.Has(rbac.PermDeadlineManage)}
	if paged {
		res["page"], res["per_page"] = pg.page, pg.perPage
	}
	httpx.WriteJSON(w, http.StatusOK, res)
	return nil
}

type snoozeReq struct {
	Until string `json:"until"`
}

// deadlineAction は期限の完了・延期・未対応に戻す。担当の人か、期限通知を管理する人が操作する。
func (s *Server) deadlineAction(action string) handlerFunc {
	return func(w http.ResponseWriter, r *http.Request) error {
		ctx := r.Context()
		id, err := pathID(r, "id")
		if err != nil {
			return err
		}
		visible, err := s.deadlineVisible(ctx)
		if err != nil {
			return err
		}
		p := principalFrom(ctx)
		// 見られない期限（元の記録の範囲の外・「自分のみ」の人のほかの人の担当）は、無い期限と同じ「見つかりません」
		// （担当かどうかの 403 より先に確かめ、有るかどうかを知らせない）
		if ok, err := deadline.CanSeeItem(ctx, s.db.Read(), p, id); err != nil {
			return err
		} else if !ok {
			return httpx.NotFound("期限")
		}
		if !p.Has(rbac.PermDeadlineManage) {
			var assignee sql.NullInt64
			err := s.db.Read().QueryRowContext(ctx, `SELECT assignee_employee_id FROM deadline_item WHERE id = ?`, id).Scan(&assignee)
			if errors.Is(err, sql.ErrNoRows) {
				return httpx.NotFound("期限")
			}
			if err != nil {
				return err
			}
			if !assignee.Valid || p.EmployeeID == nil || assignee.Int64 != *p.EmployeeID {
				return httpx.Forbidden("完了・延期は、担当の人か期限通知を管理する人が操作します。")
			}
		}
		actor := bizActor(r)
		var msg string
		switch action {
		case "done":
			msg = "完了にしました。"
			err = s.deadline.Done(ctx, id, visible, actor)
		case "snooze":
			var req snoozeReq
			if err := httpx.DecodeJSON(w, r, &req); err != nil {
				return err
			}
			msg = "通知を延ばしました。"
			err = s.deadline.Snooze(ctx, id, req.Until, visible, actor)
		default:
			msg = "未対応に戻しました。"
			err = s.deadline.Reopen(ctx, id, visible, actor)
		}
		if err != nil {
			return err
		}
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"message": msg})
		return nil
	}
}

func (s *Server) handleDeadlineRules(w http.ResponseWriter, r *http.Request) error {
	rules, err := s.deadline.Rules(r.Context())
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": rules})
	return nil
}

type deadlineRuleReq struct {
	LeadDays       int  `json:"lead_days"`
	RepeatDays     int  `json:"repeat_days"`
	NotifyAdmins   bool `json:"notify_admins"`
	NotifyAssignee bool `json:"notify_assignee"`
	Enabled        bool `json:"enabled"`
	Version        int  `json:"version"`
}

func (s *Server) handleUpdateDeadlineRule(w http.ResponseWriter, r *http.Request) error {
	var req deadlineRuleReq
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	if err := s.deadline.UpdateRule(r.Context(), deadline.RuleInput{Source: r.PathValue("source"), LeadDays: req.LeadDays,
		RepeatDays: req.RepeatDays, NotifyAdmins: req.NotifyAdmins, NotifyAssignee: req.NotifyAssignee, Enabled: req.Enabled,
		Version: req.Version}, bizActor(r)); err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"message": "期限通知の設定を保存しました。"})
	return nil
}

// handleDeadlineScan は期限の見回りを今すぐ行う（ふだんは 1 時間ごとに自動で行う）。
func (s *Server) handleDeadlineScan(w http.ResponseWriter, r *http.Request) error {
	res, err := s.deadline.Scan(r.Context())
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"result": res,
		"message": fmt.Sprintf("期限を確かめました（新しく載せたもの %d 件・知らせたもの %d 件・片付いたもの %d 件）。", res.Created, res.Notified, res.Closed)})
	return nil
}

// ---------------------------------------------------------------------------
// 選択肢（名前だけを返す）
// ---------------------------------------------------------------------------

type pickPerson struct {
	ID         int64  `json:"id"`
	Name       string `json:"name"`
	Department string `json:"department"`
}

// handlePickEmployees は、担当者などに選べる在籍中の社員（氏名と部署だけ）を返す。
func (s *Server) handlePickEmployees(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	rows, err := s.db.Read().QueryContext(ctx, `
        SELECT e.id, e.last_name || ' ' || e.first_name, COALESCE(d.name, '')
        FROM employee e LEFT JOIN department d ON d.id = e.department_id
        WHERE e.deleted_at IS NULL AND e.status <> 'retired'
        ORDER BY COALESCE(d.sort_order, 999999), e.employee_no, e.id`)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	out := []pickPerson{}
	for rows.Next() {
		var x pickPerson
		if err := rows.Scan(&x.ID, &x.Name, &x.Department); err != nil {
			return err
		}
		out = append(out, x)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": out, "self_employee_id": principalFrom(ctx).EmployeeID})
	return nil
}

type pickCustomer struct {
	ID   int64  `json:"id"`
	Code string `json:"code"`
	Name string `json:"name"`
}

// handlePickCustomers は、クレームや案件のお客様に選べる顧客（コードと名前だけ）を返す。
func (s *Server) handlePickCustomers(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	p := principalFrom(ctx)
	if !p.Has(rbac.PermCustomerRead) && !p.Has(rbac.PermClaimCreate) && !p.Has(rbac.PermProjectCreate) {
		return httpx.Forbidden("お客様を選ぶ権限がありません。")
	}
	// 選べるのは、お客様を見る権限の範囲（担当部署）のお客様だけ。権限が無ければ全社共通のお客様だけ
	access, err := salesscope.PickCustomers(ctx, s.db.Read(), p)
	if err != nil {
		return err
	}
	scope, scopeArgs := access.Clause(salesscope.Customer, "c")
	like := "%" + strings.TrimSpace(r.URL.Query().Get("q")) + "%"
	rows, err := s.db.Read().QueryContext(ctx, `
        SELECT c.id, c.code, c.name FROM customer c
        WHERE c.deleted_at IS NULL AND c.is_active = 1 AND (c.name LIKE ? OR c.name_kana LIKE ? OR c.code LIKE ?) AND `+scope+`
        ORDER BY c.name_kana, c.name, c.id LIMIT 1000`, append([]any{like, like, like}, scopeArgs...)...)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	out := []pickCustomer{}
	for rows.Next() {
		var x pickCustomer
		if err := rows.Scan(&x.ID, &x.Code, &x.Name); err != nil {
			return err
		}
		out = append(out, x)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": out})
	return nil
}

// ---------------------------------------------------------------------------
// ホーム画面
// ---------------------------------------------------------------------------

// operationsDashboard は、ホーム画面に出す案件・在庫・経費・備品・クレーム・期限の要点を返す（見られる分だけ）。
func (s *Server) operationsDashboard(ctx context.Context, p *rbac.Principal) map[string]any {
	out := map[string]any{}
	q := s.db.Read()
	enabled, err := modules.EnabledSet(ctx, q)
	if err != nil {
		return out
	}
	count := func(query string, args ...any) (int, bool) {
		var n int
		if err := q.QueryRowContext(ctx, query, args...).Scan(&n); err != nil {
			return 0, false
		}
		return n, true
	}
	if enabled[modules.Deadline] && p.Has(rbac.PermDeadlineRead) {
		if v, err := s.deadlineVisible(ctx); err == nil {
			if open, overdue, err := s.deadline.Counts(ctx, v); err == nil {
				out["deadline_open"], out["deadline_overdue"] = open, overdue
			}
			recent := v.Filter()
			recent.Limit = 5
			if items, err := s.deadline.Items(ctx, recent); err == nil {
				out["deadline_items"] = items
			}
			// 自分が担当の期限（ホームの「自分の対応」に出す。期限の一覧と同じ見られる範囲の中で）
			if p.EmployeeID != nil {
				mine := v.Filter()
				mine.AssigneeEmployeeID, mine.Limit = *p.EmployeeID, 5
				if n, err := s.deadline.Count(ctx, mine); err == nil {
					out["deadline_mine_open"] = n
				}
				if items, err := s.deadline.Items(ctx, mine); err == nil {
					out["deadline_mine_items"] = items
				}
			}
		}
	}
	// 案件・在庫・クレームの件数は、それぞれの一覧と同じ見られる範囲の分だけ数える（ほかの部署の件数を知らせない）
	if enabled[modules.Project] && p.Has(rbac.PermProjectRead) {
		if a, err := s.opsAccess(ctx, rbac.PermProjectRead); err == nil {
			c, args := a.Clause(opsscope.Project, "p")
			if n, ok := count(`SELECT COUNT(*) FROM project p WHERE p.deleted_at IS NULL AND p.status IN ('planning', 'active', 'on_hold') AND `+c, args...); ok {
				out["projects_open"] = n
			}
		}
	}
	if enabled[modules.Expense] && p.EmployeeID != nil && p.Has(rbac.PermExpenseCreate) {
		mine := map[string]int{}
		for _, st := range []string{"returned", "pending", "approved"} {
			if n, ok := count(`SELECT COUNT(*) FROM expense_claim WHERE employee_id = ? AND deleted_at IS NULL AND status = ?`, *p.EmployeeID, st); ok {
				mine[st] = n
			}
		}
		out["expense_mine"] = mine
	}
	// 精算待ちの経費は、経費の一覧と同じ見られる範囲（経費を見る権限の範囲）の分だけ数える
	// （ほかの部署の経費の件数を知らせない。経費を見る権限が無ければ出さない）
	if enabled[modules.Expense] && p.Has(rbac.PermExpenseSettle) && p.Has(rbac.PermExpenseRead) {
		if vis, err := s.visibilityFor(ctx, rbac.PermExpenseRead); err == nil {
			var self int64
			if p.EmployeeID != nil {
				self = *p.EmployeeID
			}
			if _, n, err := s.expense.List(ctx, vis, expense.Filter{Status: "approved", SelfEmployeeID: self, Limit: 1}); err == nil {
				out["expense_to_settle"] = n
			}
		}
	}
	if enabled[modules.Inventory] && p.Has(rbac.PermItemRead) {
		if access, err := s.opsFilter(ctx, rbac.PermItemRead); err == nil {
			if items, err := s.inventory.Items(ctx, inventory.ItemFilter{BelowReorder: true, Access: access}); err == nil {
				out["stock_below_reorder"] = len(items)
			}
		}
	}
	if enabled[modules.Equipment] && p.EmployeeID != nil && p.Has(rbac.PermEquipmentRead) {
		if access, err := s.opsFilter(ctx, rbac.PermEquipmentRead); err == nil {
			if loans, err := s.equipment.Loans(ctx, equipment.LoanFilter{EmployeeID: *p.EmployeeID, OpenOnly: true, Access: access}); err == nil {
				out["my_loans"] = loans
			}
		}
	}
	if enabled[modules.Claim] && p.Has(rbac.PermClaimRead) {
		if a, err := s.opsAccess(ctx, rbac.PermClaimRead); err == nil {
			c, args := a.Clause(opsscope.Claim, "c")
			if n, ok := count(`SELECT COUNT(*) FROM claim c WHERE c.deleted_at IS NULL AND c.status IN ('open', 'in_progress') AND `+c, args...); ok {
				out["claims_open"] = n
			}
		}
	}
	return out
}
