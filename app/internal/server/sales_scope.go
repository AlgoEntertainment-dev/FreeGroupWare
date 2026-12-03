package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"gyomu/app/internal/httpx"
	"gyomu/app/internal/rbac"
	"gyomu/app/internal/sales"
	"gyomu/app/internal/salesscope"
	"gyomu/app/internal/timeutil"
)

// ---------------------------------------------------------------------------
// 販売のデータの部署ごとの範囲（internal/salesscope）
//
// 一覧・詳細・検索・関連・添付・帳票・出力・変更・承認のどれも、ここで作った範囲を使う。
// 範囲の外の伝票は「見つかりません」（404）として扱い、あることも知らせない。
// ---------------------------------------------------------------------------

// optionalID は「項目が送られたか」を区別できる ID（担当部署など）。
// 送られなければ Set が false、null か 0 なら Value が nil（全社共通）。
type optionalID struct {
	Set   bool
	Value *int64
}

// UnmarshalJSON は項目が送られたことを記録する。
func (o *optionalID) UnmarshalJSON(b []byte) error {
	o.Set = true
	o.Value = nil
	if string(b) == "null" {
		return nil
	}
	var v int64
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	if v > 0 {
		o.Value = &v
	}
	return nil
}

// salesAccess は、ログイン中の人がその権限で扱える販売のデータの範囲を返す（権限が無ければ何も扱えない範囲）。
func (s *Server) salesAccess(ctx context.Context, perm string) (salesscope.Access, error) {
	return salesscope.For(ctx, s.db.Read(), principalFrom(ctx), perm)
}

// requireSalesRecord は、伝票 id が read の権限の範囲に入ることを確かめる（入らなければ「見つかりません」）。
// ops に操作の権限を並べると、その権限の範囲に入ることも確かめる（入らなければ 403）。
func (s *Server) requireSalesRecord(ctx context.Context, k salesscope.Kind, id int64, read string, ops ...string) error {
	a, err := s.salesAccess(ctx, read)
	if err != nil {
		return err
	}
	ok, err := salesscope.CanSee(ctx, s.db.Read(), k, id, a)
	if err != nil {
		return err
	}
	if !ok {
		return httpx.NotFound(k.Label())
	}
	for _, op := range ops {
		oa, err := s.salesAccess(ctx, op)
		if err != nil {
			return err
		}
		ok, err := salesscope.CanSee(ctx, s.db.Read(), k, id, oa)
		if err != nil {
			return err
		}
		if !ok {
			return httpx.Forbidden(k.Label() + "の担当部署が、この操作の権限の範囲の外です。")
		}
	}
	return nil
}

// requireSalesReadable は、伝票を見てよいかを確かめる。
//
// 範囲の外でも、その伝票の承認を頼まれている人（代理を含む）は、承認の判断のために見られる。
// 承認の画面から「見積を開いて内容を確かめる」ができないと、中身を見ずに承認することになるため。
func (s *Server) requireSalesReadable(ctx context.Context, k salesscope.Kind, id int64, read string, approvalTargets ...string) error {
	err := s.requireSalesRecord(ctx, k, id, read)
	if err == nil || len(approvalTargets) == 0 {
		return err
	}
	var apiErr *httpx.APIError
	if !errors.As(err, &apiErr) || apiErr.Status != http.StatusNotFound {
		return err
	}
	ok, cerr := s.isPendingApprover(ctx, id, approvalTargets)
	if cerr != nil {
		return cerr
	}
	if ok {
		return nil
	}
	return err
}

// isPendingApprover は、ログイン中の人が、その伝票の承認（いまの段階）を頼まれているか（代理を含む）を返す。
func (s *Server) isPendingApprover(ctx context.Context, targetID int64, targetTypes []string) (bool, error) {
	p := principalFrom(ctx)
	if p == nil || len(targetTypes) == 0 {
		return false, nil
	}
	today := timeutil.Today(timeutil.JST)
	args := []any{targetID}
	for _, t := range targetTypes {
		args = append(args, t)
	}
	args = append(args, p.UserID, p.UserID, today, today)
	var n int
	err := s.db.Read().QueryRowContext(ctx, `
        SELECT COUNT(*) FROM approval_request ar
        JOIN approval_assignee aa ON aa.request_id = ar.id AND aa.step_no = ar.current_step_no AND aa.acted_at IS NULL
        WHERE ar.status = 'pending' AND ar.target_id = ?
          AND ar.target_type IN (`+strings.TrimSuffix(strings.Repeat("?,", len(targetTypes)), ",")+`)
          AND (aa.user_id = ? OR aa.user_id IN (
                SELECT from_user_id FROM approval_delegation
                WHERE to_user_id = ? AND is_active = 1 AND starts_on <= ? AND ends_on >= ?))`, args...).Scan(&n)
	return n > 0, err
}

// salesActorWith は、操作した人に「登録・変更で確かめる範囲」を付けて返す。
//
// assign は担当部署に選べる範囲を決める権限（その操作の権限）、ref は元にする伝票を見る権限（無ければ空）。
func (s *Server) salesActorWith(r *http.Request, assign, ref string) (sales.Actor, error) {
	ctx := r.Context()
	a := salesActor(r)
	var err error
	if a.Guard.Assign, err = s.salesAccess(ctx, assign); err != nil {
		return a, err
	}
	if a.Guard.Customer, err = s.salesAccess(ctx, rbac.PermCustomerRead); err != nil {
		return a, err
	}
	if ref != "" {
		if a.Guard.Refs, err = s.salesAccess(ctx, ref); err != nil {
			return a, err
		}
	}
	return a, nil
}

// salesReportScope は、売上の集計に数える伝票の範囲を作る。
//
// 「売上の集計を見る」の範囲に加え、その伝票を見る権限を持っていればその範囲にも入るものだけを数える
// （一覧で見えない伝票の金額が、集計から分からないようにするため）。
func (s *Server) salesReportScope(ctx context.Context) (sales.ReportScope, error) {
	p := principalFrom(ctx)
	rep, err := s.salesAccess(ctx, rbac.PermSalesReport)
	if err != nil {
		return sales.ReportScope{}, err
	}
	limited := !rep.IsAll()
	build := func(docPerm string) ([]salesscope.Access, error) {
		list := []salesscope.Access{rep}
		if p.Has(docPerm) {
			a, err := s.salesAccess(ctx, docPerm)
			if err != nil {
				return nil, err
			}
			if !a.IsAll() {
				limited = true
			}
			list = append(list, a)
		}
		return list, nil
	}
	var out sales.ReportScope
	if out.Order, err = build(rbac.PermOrderRead); err != nil {
		return out, err
	}
	if out.Delivery, err = build(rbac.PermDeliveryRead); err != nil {
		return out, err
	}
	if out.Payment, err = build(rbac.PermInvoiceRead); err != nil {
		return out, err
	}
	out.Limited = limited
	return out, nil
}

// salesDashboardAccess は、ホーム画面の件数に数える伝票の範囲を作る。
func (s *Server) salesDashboardAccess(ctx context.Context) (sales.DashboardAccess, error) {
	var a sales.DashboardAccess
	var err error
	if a.Quote, err = s.salesAccess(ctx, rbac.PermQuoteRead); err != nil {
		return a, err
	}
	if a.Order, err = s.salesAccess(ctx, rbac.PermOrderRead); err != nil {
		return a, err
	}
	if a.Delivery, err = s.salesAccess(ctx, rbac.PermDeliveryRead); err != nil {
		return a, err
	}
	a.Invoice, err = s.salesAccess(ctx, rbac.PermInvoiceRead)
	return a, err
}

// deptFilter は一覧の「担当部署」の絞り込み（shared は全社共通だけ → -1）を読む。
func deptFilter(r *http.Request) int64 {
	v := strings.TrimSpace(r.URL.Query().Get("department_id"))
	if v == "shared" {
		return -1
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil || n < 0 {
		return 0
	}
	return n
}

// salesDeptPerms は、担当部署の選択肢を返してよい権限（画面から指定できる操作と、一覧の絞り込み）。
var salesDeptPerms = map[string]bool{
	rbac.PermCustomerCreate: true, rbac.PermCustomerUpdate: true,
	rbac.PermQuoteCreate: true, rbac.PermQuoteUpdate: true,
	rbac.PermOrderCreate: true, rbac.PermOrderUpdate: true,
	rbac.PermInvoiceCreate: true, rbac.PermPaymentCreate: true,
	rbac.PermCustomerRead: true, rbac.PermQuoteRead: true, rbac.PermOrderRead: true,
	rbac.PermDeliveryRead: true, rbac.PermInvoiceRead: true, rbac.PermPaymentRead: true,
}

type deptOption struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

// handleSalesDepartmentOptions は、担当部署に選べる部署（操作の権限を指定したとき）、
// または一覧の絞り込みに使える部署（読み取りの権限を指定したとき）を返す。
func (s *Server) handleSalesDepartmentOptions(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	p := principalFrom(ctx)
	perm := r.URL.Query().Get("perm")
	if !salesDeptPerms[perm] {
		return httpx.BadRequest("担当部署の選択肢を出せない操作です。", "画面を再読み込みしてください。")
	}
	scope, ok := p.Can(perm)
	if !ok {
		return httpx.Forbidden("")
	}
	a, err := s.salesAccess(ctx, perm)
	if err != nil {
		return err
	}
	all, ids := a.AssignableDepartments()
	items := []deptOption{}
	if all || len(ids) > 0 {
		query := `SELECT id, name FROM department WHERE deleted_at IS NULL`
		var args []any
		if !all {
			query += ` AND id IN (` + strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",") + `)`
			for _, id := range ids {
				args = append(args, id)
			}
		}
		rows, err := s.db.Read().QueryContext(ctx, query+` ORDER BY sort_order, code, id`, args...)
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var o deptOption
			if err := rows.Scan(&o.ID, &o.Name); err != nil {
				return err
			}
			items = append(items, o)
		}
		if err := rows.Err(); err != nil {
			return err
		}
	}
	var def *int64
	if own := a.OwnDepartment(); own != nil && a.AllowsAssign(own) {
		def = own
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"items": items, "allow_shared": a.AllowsAssign(nil), "default_id": def,
		"scope": string(scope), "scope_label": scope.Label(),
	})
	return nil
}
