package search

import (
	"context"
	"database/sql"
	"strings"

	"gyomu/app/internal/approval"
	"gyomu/app/internal/audit"
	"gyomu/app/internal/modules"
	"gyomu/app/internal/rbac"
	"gyomu/app/internal/store"
	"gyomu/app/internal/timeutil"
)

// 申請・お知らせ・組織（社員・部署・会社情報）・承認ルート・添付ファイル・操作履歴・バックアップの記録。
func init() {
	Register(Kind{
		Name: "approval_request", Label: "申請", Table: "approval_request", Alias: "ar", Order: 200,
		Perms: []string{rbac.PermApprovalRead}, Visible: visibleApprovals, Build: buildApprovals,
		Refs:     []Ref{{"app_user", refIn("approval_request", "requester_user_id")}},
		Statuses: options(approval.StatusLabel, "draft", "pending", "approved", "returned", "rejected", "withdrawn"),
		Facets:   []string{facetDept, facetDate, facetStatus, facetAmount, facetCreator, facetAttach},
	})
	Register(Kind{
		Name: "notification", Label: "お知らせ", Table: "notification", Alias: "n", Order: 210,
		Perms: []string{rbac.PermNotificationRead}, Visible: visibleNotifications, Unread: unreadNotifications,
		Build:    buildNotifications,
		Statuses: options(mapLabel(severityLabels), "info", "warn", "critical"),
		Facets:   []string{facetDate, facetStatus, facetUnread},
	})
	Register(Kind{
		Name: "employee", Label: "社員", Table: "employee", Alias: "em", Order: 700,
		Modules: []string{modules.Employee}, Perms: []string{rbac.PermEmployeeRead}, SoftDelete: true,
		Visible: func(env *Env) (Pred, error) {
			v, err := env.vis(rbac.PermEmployeeRead)
			if err != nil {
				return Pred{}, err
			}
			w, args := v.DepartmentFilter("em.department_id", "em.id")
			return Pred{Where: w, Args: args}, nil
		},
		Build:    buildEmployees,
		Statuses: options(mapLabel(employeeStatusLabels), "active", "leave", "retired"),
		Facets:   []string{facetDept, facetStatus, facetAttach, facetNumber},
	})
	Register(Kind{
		Name: "department", Label: "部署", Table: "department", Alias: "dp", Order: 710,
		Perms: []string{rbac.PermDepartmentRead}, SoftDelete: true, Visible: func(*Env) (Pred, error) { return allRows(), nil },
		Build: buildDepartments, Facets: []string{facetNumber},
	})
	Register(Kind{
		Name: "company", Label: "会社情報", Table: "company", Alias: "co", Order: 720,
		Perms: []string{rbac.PermCompanyRead}, Visible: func(*Env) (Pred, error) { return allRows(), nil },
		Build: buildCompany, Facets: []string{facetAttach},
	})
	Register(Kind{
		Name: "approval_route", Label: "承認ルート", Table: "approval_route", Alias: "rt", Order: 730,
		Perms: []string{rbac.PermApprovalRouteRead}, SoftDelete: true, Visible: func(*Env) (Pred, error) { return allRows(), nil },
		Build: buildApprovalRoutes, Statuses: activeOptions, Facets: []string{facetStatus, facetCreator},
	})
	Register(Kind{
		Name: "attachment", Label: "添付ファイル", Table: "attachment", Alias: "att", Order: 800,
		Perms: []string{rbac.PermAttachmentRead}, SoftDelete: true, Visible: visibleAttachments, Build: buildAttachments,
		Facets: []string{facetDate, facetCreator},
	})
	Register(Kind{
		Name: "audit_log", Label: "操作履歴", Table: "audit_log", Alias: "lg", Order: 910,
		Perms: []string{rbac.PermAuditRead}, Visible: func(*Env) (Pred, error) { return allRows(), nil },
		Build: buildAuditLogs, Facets: []string{facetDate, facetCreator},
	})
	Register(Kind{
		Name: "backup_archive", Label: "バックアップの記録", Table: "backup_archive", Alias: "ba", Order: 920,
		Perms: []string{rbac.PermBackupRead}, Visible: func(*Env) (Pred, error) { return allRows(), nil },
		Build: buildBackups, Facets: []string{facetDate},
	})
}

var severityLabels = map[string]string{"info": "お知らせ", "warn": "注意", "critical": "重要"}
var employeeStatusLabels = map[string]string{"active": "在籍", "leave": "休職", "retired": "退職"}

// visibleApprovals は、申請の一覧（ふだんの一覧・自分の申請・自分の承認待ち）に出る申請の条件。
// 見る人（approvalViewer: 関わっている申請か、範囲に入り対象の業務を見られる種別の申請）に重ねて、
// 一覧の範囲（申請した人の部署・自分の申請・自分の承認待ち）で絞る（一覧と同じ決まり）。
func visibleApprovals(env *Env) (Pred, error) {
	prov := env.svc.providers()
	eng := env.svc.opts.Approval
	if prov.ApprovalViewer == nil || eng == nil {
		return noRows(), nil
	}
	v, err := prov.ApprovalViewer(env.ctx, env.p)
	if err != nil {
		return Pred{}, err
	}
	sub, subArgs := eng.VisibleSQL(v)
	vis, err := env.vis(rbac.PermApprovalRead)
	if err != nil {
		return Pred{}, err
	}
	scope, scopeArgs := "1=0", []any(nil)
	switch {
	case vis.All:
		scope = "1=1"
	case vis.SelfOnly:
		scope, scopeArgs = "ar.requester_user_id = ?", []any{env.p.UserID}
	case len(vis.DepartmentIDs) > 0:
		scope = "ar.requester_dept_id IN (" + strings.TrimSuffix(strings.Repeat("?,", len(vis.DepartmentIDs)), ",") + ")"
		for _, id := range vis.DepartmentIDs {
			scopeArgs = append(scopeArgs, id)
		}
	}
	pend, pendArgs := eng.PendingForSQL(env.p.UserID)
	args := append(append([]any{}, subArgs...), scopeArgs...)
	args = append(append(args, env.p.UserID), pendArgs...)
	return Pred{
		Where: "ar.id IN (" + sub + ") AND (" + scope + " OR ar.requester_user_id = ? OR (ar.status = 'pending' AND " + pend + "))",
		Args:  args,
	}, nil
}

const approvalSQL = `SELECT ar.id, ar.title, COALESCE(att.name, ar.target_type), ar.amount, ar.status, ar.requester_user_id,
    COALESCE(u.display_name, ''), ar.requester_dept_id, COALESCE(dp.name, ''), COALESCE(ar.requested_at, ar.created_at), ar.updated_at
  FROM approval_request ar
  LEFT JOIN approval_target_type att ON att.code = ar.target_type
  LEFT JOIN app_user u ON u.id = ar.requester_user_id
  LEFT JOIN department dp ON dp.id = ar.requester_dept_id
  WHERE {SEL}`

func buildApprovals(ctx context.Context, q store.Queryer, sel Selector) ([]*Doc, error) {
	docs, err := selectDocs(ctx, q, approvalSQL, "ar", sel, func(sc scanner) (*Doc, error) {
		d := &Doc{Kind: "approval_request"}
		var title, target, status, requested string
		var amount, requester int64
		var dept sql.NullInt64
		if err := sc.Scan(&d.ID, &title, &target, &amount, &status, &requester, &d.Staff, &dept, &d.Department, &requested, &d.UpdatedAt); err != nil {
			return nil, err
		}
		d.Title, d.Counterparty, d.Date = title, target, jstDate(requested)
		d.Status, d.StatusLabel = status, approval.StatusLabel(status)
		d.CreatorID, d.DeptID = i64p(requester), nid(dept)
		if amount != 0 {
			d.Amount = i64p(amount)
		}
		d.Link = linkf("/approvals/%d", d.ID)
		d.add("件名", title)
		d.add("手続き", target)
		d.add("申請した人", d.Staff)
		if amount != 0 {
			d.add("金額", amountText(amount))
		}
		return d, nil
	})
	if err != nil || len(docs) == 0 {
		return docs, err
	}
	comments, err := children(ctx, q, `SELECT request_id, comment FROM approval_action
        WHERE request_id IN (SELECT value FROM json_each(?)) AND comment <> '' ORDER BY request_id, id`, docIDs(docs), 1)
	if err != nil {
		return nil, err
	}
	for _, d := range docs {
		d.add("コメント", joinRows(comments[d.ID], nil))
	}
	return docs, markAttachments(ctx, q, "approval_request", docs)
}

// visibleNotifications は、本人あての（閉じていない・期限の切れていない）お知らせのうち、
// いまの権限で元の記録を見られるもの（お知らせの一覧と同じ server.notificationFilter）。
func visibleNotifications(env *Env) (Pred, error) {
	prov := env.svc.providers()
	if prov.NotificationFilter == nil {
		return noRows(), nil
	}
	f, err := prov.NotificationFilter(env.ctx, env.p)
	if err != nil {
		return Pred{}, err
	}
	w := `EXISTS (SELECT 1 FROM notification_recipient nr WHERE nr.notification_id = n.id AND nr.user_id = ? AND nr.dismissed_at IS NULL)
        AND (n.expires_at IS NULL OR n.expires_at > ?)`
	args := []any{env.p.UserID, timeutil.NowString()}
	if f.Clause != "" {
		w += " AND (" + f.Clause + ")"
		args = append(args, f.Args...)
	}
	return Pred{Where: w, Args: args}, nil
}

func unreadNotifications(env *Env) (Pred, error) {
	return Pred{Where: `EXISTS (SELECT 1 FROM notification_recipient nu WHERE nu.notification_id = n.id AND nu.user_id = ?
        AND nu.read_at IS NULL AND nu.dismissed_at IS NULL)`, Args: []any{env.p.UserID}}, nil
}

func buildNotifications(ctx context.Context, q store.Queryer, sel Selector) ([]*Doc, error) {
	return selectDocs(ctx, q, `SELECT n.id, n.severity, n.title, n.body, n.link_path, n.created_by, n.created_at
        FROM notification n WHERE {SEL}`, "n", sel, func(sc scanner) (*Doc, error) {
		d := &Doc{Kind: "notification"}
		var severity, title, body, link string
		var creator sql.NullInt64
		if err := sc.Scan(&d.ID, &severity, &title, &body, &link, &creator, &d.UpdatedAt); err != nil {
			return nil, err
		}
		d.Title, d.Date, d.CreatorID = title, jstDate(d.UpdatedAt), nid(creator)
		d.Status, d.StatusLabel = severity, mapLabel(severityLabels)(severity)
		d.Link = safeLink(link, "/notifications")
		d.add("件名", title)
		d.add("内容", body)
		return d, nil
	})
}

func buildEmployees(ctx context.Context, q store.Queryer, sel Selector) ([]*Doc, error) {
	// 管理者限定の項目（生年月日・緊急連絡先・メモ）は読まない（索引に入れない）
	docs, err := selectDocs(ctx, q, `SELECT em.id, em.employee_no, em.last_name, em.first_name, em.last_name_kana, em.first_name_kana,
        em.department_id, COALESCE(d.name, ''), em.position, em.phone, em.mobile, em.email, em.status, em.created_by, em.updated_at,
        em.deleted_at IS NOT NULL
      FROM employee em LEFT JOIN department d ON d.id = em.department_id WHERE {SEL}`, "em", sel, func(sc scanner) (*Doc, error) {
		d := &Doc{Kind: "employee"}
		var no, last, first, lastKana, firstKana, position, phone, mobile, email, status string
		var dept, creator sql.NullInt64
		if err := sc.Scan(&d.ID, &no, &last, &first, &lastKana, &firstKana, &dept, &d.Department, &position, &phone, &mobile, &email,
			&status, &creator, &d.UpdatedAt, &d.Deleted); err != nil {
			return nil, err
		}
		d.Number, d.Title = no, last+" "+first
		d.StaffID, d.DeptID, d.CreatorID = i64p(d.ID), nid(dept), nid(creator)
		d.Status, d.StatusLabel = status, mapLabel(employeeStatusLabels)(status)
		d.Counterparty = position
		d.Link = "/employees"
		d.add("社員番号", withDigits(no))
		d.add("氏名", last, first, lastKana, firstKana)
		d.add("役職", position)
		d.add("電話", withDigits(phone), withDigits(mobile))
		d.add("メール", email)
		return d, nil
	})
	if err != nil || len(docs) == 0 {
		return docs, err
	}
	return docs, markAttachments(ctx, q, "employee", docs)
}

func buildDepartments(ctx context.Context, q store.Queryer, sel Selector) ([]*Doc, error) {
	return selectDocs(ctx, q, `SELECT dp.id, dp.code, dp.name, dp.created_by, dp.updated_at, dp.deleted_at IS NOT NULL
        FROM department dp WHERE {SEL}`, "dp", sel, func(sc scanner) (*Doc, error) {
		d := &Doc{Kind: "department"}
		var code, name string
		var creator sql.NullInt64
		if err := sc.Scan(&d.ID, &code, &name, &creator, &d.UpdatedAt, &d.Deleted); err != nil {
			return nil, err
		}
		d.Number, d.Title, d.DeptID, d.CreatorID, d.Department = code, name, i64p(d.ID), nid(creator), name
		d.Link = "/departments"
		d.add("部署コード", code)
		d.add("部署名", name)
		return d, nil
	})
}

func buildCompany(ctx context.Context, q store.Queryer, sel Selector) ([]*Doc, error) {
	// 口座（bank_account）は探す必要が無く、読まない
	docs, err := selectDocs(ctx, q, `SELECT co.id, co.name, co.name_kana, co.postal_code, co.address1, co.address2, co.phone, co.fax,
        co.email, co.representative, co.invoice_registration_number, co.updated_at FROM company co WHERE {SEL}`, "co", sel,
		func(sc scanner) (*Doc, error) {
			d := &Doc{Kind: "company"}
			var name, kana, postal, a1, a2, phone, fax, email, rep, reg string
			if err := sc.Scan(&d.ID, &name, &kana, &postal, &a1, &a2, &phone, &fax, &email, &rep, &reg, &d.UpdatedAt); err != nil {
				return nil, err
			}
			d.Title, d.Link = name, "/settings/company"
			d.add("会社名", name, kana)
			d.add("住所", withDigits(postal), a1, a2)
			d.add("電話・FAX", withDigits(phone), withDigits(fax))
			d.add("メール", email)
			d.add("代表者", rep)
			d.add("登録番号", withDigits(reg))
			return d, nil
		})
	if err != nil || len(docs) == 0 {
		return docs, err
	}
	return docs, markAttachments(ctx, q, "company", docs)
}

func buildApprovalRoutes(ctx context.Context, q store.Queryer, sel Selector) ([]*Doc, error) {
	docs, err := selectDocs(ctx, q, `SELECT rt.id, rt.name, COALESCE(att.name, rt.target_type), rt.is_active, rt.created_by, rt.updated_at,
        rt.deleted_at IS NOT NULL
      FROM approval_route rt LEFT JOIN approval_target_type att ON att.code = rt.target_type WHERE {SEL}`, "rt", sel,
		func(sc scanner) (*Doc, error) {
			d := &Doc{Kind: "approval_route"}
			var name, target string
			var active bool
			var creator sql.NullInt64
			if err := sc.Scan(&d.ID, &name, &target, &active, &creator, &d.UpdatedAt, &d.Deleted); err != nil {
				return nil, err
			}
			d.Title, d.Counterparty, d.CreatorID = name, target, nid(creator)
			d.Status, d.StatusLabel = activeCode(active)
			d.Link = "/settings/approval"
			d.add("ルートの名前", name)
			d.add("手続き", target)
			return d, nil
		})
	if err != nil || len(docs) == 0 {
		return docs, err
	}
	steps, err := children(ctx, q, `SELECT route_id, name FROM approval_route_step
        WHERE route_id IN (SELECT value FROM json_each(?)) AND name <> '' ORDER BY route_id, step_no`, docIDs(docs), 1)
	if err != nil {
		return nil, err
	}
	for _, d := range docs {
		d.add("段階", joinRows(steps[d.ID], nil))
	}
	return docs, nil
}

func buildAuditLogs(ctx context.Context, q store.Queryer, sel Selector) ([]*Doc, error) {
	// 変更前後の差分（detail_json）・接続元は入れない
	return selectDocs(ctx, q, `SELECT lg.id, lg.occurred_at, lg.actor_user_id, lg.actor_login_id, lg.action, lg.target_type, lg.summary
        FROM audit_log lg WHERE {SEL}`, "lg", sel, func(sc scanner) (*Doc, error) {
		d := &Doc{Kind: "audit_log"}
		var actor sql.NullInt64
		var login, action, target, summary string
		if err := sc.Scan(&d.ID, &d.UpdatedAt, &actor, &login, &action, &target, &summary); err != nil {
			return nil, err
		}
		d.Title, d.Counterparty, d.Staff = truncate(summary, 80), audit.ActionLabel(action), login
		d.Date, d.CreatorID, d.Link = jstDate(d.UpdatedAt), nid(actor), "/settings/audit"
		d.add("内容", summary)
		d.add("操作", audit.ActionLabel(action), target)
		d.add("操作した人", login)
		return d, nil
	})
}

func buildBackups(ctx context.Context, q store.Queryer, sel Selector) ([]*Doc, error) {
	return selectDocs(ctx, q, `SELECT ba.id, ba.name, ba.note, ba.recorded_at, COALESCE(ba.verified_at, ba.recorded_at)
        FROM backup_archive ba WHERE {SEL}`, "ba", sel, func(sc scanner) (*Doc, error) {
		d := &Doc{Kind: "backup_archive"}
		var name, note, recorded string
		if err := sc.Scan(&d.ID, &name, &note, &recorded, &d.UpdatedAt); err != nil {
			return nil, err
		}
		d.Title, d.Date, d.Link = name, jstDate(recorded), "/settings/backup"
		d.add("ファイル名", name)
		d.add("メモ", note)
		return d, nil
	})
}

// ---------------------------------------------------------------------------
// 添付ファイル（添付先の記録を見られて、添付ファイルを見る権限があるときだけ）
// ---------------------------------------------------------------------------

// attachmentOwners は、添付先の種類（attach の登録と同じ。どれも、この検索の種類として登録してある）と、結果に出す添付先の名前。
var attachmentOwners = []struct {
	kind, label, sql, link string
}{
	{"customer", "お客様", `SELECT id, code || ' ' || name, '' FROM customer WHERE id IN (SELECT value FROM json_each(?))`, "/customers/%d"},
	{"quote", "見積", `SELECT id, quote_no || ' ' || subject, '' FROM quote WHERE id IN (SELECT value FROM json_each(?))`, "/quotes/%d"},
	{"sales_order", "受注", `SELECT id, order_no || ' ' || subject, '' FROM sales_order WHERE id IN (SELECT value FROM json_each(?))`, "/orders/%d"},
	{"delivery", "納品", `SELECT id, delivery_no, '' FROM delivery WHERE id IN (SELECT value FROM json_each(?))`, "/deliveries/%d"},
	{"invoice", "請求書", `SELECT id, invoice_no, '' FROM invoice WHERE id IN (SELECT value FROM json_each(?))`, "/invoices/%d"},
	{"employee", "社員", `SELECT id, last_name || ' ' || first_name, '' FROM employee WHERE id IN (SELECT value FROM json_each(?))`, "/employees"},
	{"company", "会社情報", `SELECT id, name, '' FROM company WHERE id IN (SELECT value FROM json_each(?))`, "/settings/company"},
	{"approval_request", "申請", `SELECT id, title, '' FROM approval_request WHERE id IN (SELECT value FROM json_each(?))`, "/approvals/%d"},
	{"expense_claim", "経費", `SELECT id, claim_no || ' ' || title, '' FROM expense_claim WHERE id IN (SELECT value FROM json_each(?))`, "/expenses/%d"},
}

// visibleAttachments は、添付先の種類ごとに、その種類の見る権限の条件で添付先を絞る（添付先を探せない人には出さない）。
func visibleAttachments(env *Env) (Pred, error) {
	var parts []string
	var args []any
	for _, o := range attachmentOwners {
		k := kindByName(o.kind)
		if k == nil || !env.canSearch(k) {
			continue
		}
		p, err := env.pred(k)
		if err != nil {
			return Pred{}, err
		}
		if p.Where == "1=0" {
			continue
		}
		del := ""
		if k.SoftDelete {
			del = k.Alias + ".deleted_at IS NULL AND "
		}
		parts = append(parts, "(att.owner_type = ? AND att.owner_id IN (SELECT "+k.Alias+".id FROM "+k.Table+" "+k.Alias+" "+
			k.AuthFrom+" WHERE "+del+"("+p.Where+")))")
		args = append(args, o.kind)
		args = append(args, p.Args...)
	}
	if len(parts) == 0 {
		return noRows(), nil
	}
	return Pred{Where: "(" + strings.Join(parts, " OR ") + ")", Args: args}, nil
}

func buildAttachments(ctx context.Context, q store.Queryer, sel Selector) ([]*Doc, error) {
	type owner struct {
		kind string
		id   int64
	}
	owners := map[int64]owner{}
	docs, err := selectDocs(ctx, q, `SELECT att.id, att.owner_type, att.owner_id, att.original_name, att.ext, att.uploaded_by, att.uploaded_at,
        att.deleted_at IS NOT NULL FROM attachment att WHERE {SEL}`, "att", sel, func(sc scanner) (*Doc, error) {
		d := &Doc{Kind: "attachment"}
		var ownerType, name, ext string
		var ownerID int64
		var by sql.NullInt64
		if err := sc.Scan(&d.ID, &ownerType, &ownerID, &name, &ext, &by, &d.UpdatedAt, &d.Deleted); err != nil {
			return nil, err
		}
		owners[d.ID] = owner{ownerType, ownerID}
		d.Title, d.Date, d.CreatorID = name, jstDate(d.UpdatedAt), nid(by)
		d.add("ファイル名", name)
		d.add("形式", strings.TrimPrefix(ext, "."))
		return d, nil
	})
	if err != nil || len(docs) == 0 {
		return docs, err
	}
	// 添付先の名前と行き先（見る権限は Visible で確かめる。ここでは表示だけ）
	for _, o := range attachmentOwners {
		var ids []int64
		for _, d := range docs {
			if ow := owners[d.ID]; ow.kind == o.kind {
				ids = append(ids, ow.id)
			}
		}
		if len(ids) == 0 {
			continue
		}
		rows, err := q.QueryContext(ctx, o.sql, idsJSON(ids))
		if err != nil {
			return nil, err
		}
		type info struct{ label, key string }
		infos := map[int64]info{}
		for rows.Next() {
			var id int64
			var label, key string
			if err := rows.Scan(&id, &label, &key); err != nil {
				_ = rows.Close()
				return nil, err
			}
			infos[id] = info{label, key}
		}
		if err := rows.Close(); err != nil {
			return nil, err
		}
		for _, d := range docs {
			ow := owners[d.ID]
			if ow.kind != o.kind {
				continue
			}
			in := infos[ow.id]
			d.Counterparty = strings.TrimSpace(o.label + " " + in.label)
			switch {
			case strings.Contains(o.link, "%d"):
				d.Link = linkf(o.link, ow.id)
			default:
				d.Link = o.link
			}
		}
	}
	for _, d := range docs {
		if d.Link == "" {
			d.Link = "/"
		}
	}
	return docs, nil
}
