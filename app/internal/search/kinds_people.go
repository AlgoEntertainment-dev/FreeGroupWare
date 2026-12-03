package search

import (
	"context"
	"database/sql"
	"strings"

	"gyomu/app/internal/board"
	"gyomu/app/internal/leave"
	"gyomu/app/internal/modules"
	"gyomu/app/internal/rbac"
	"gyomu/app/internal/store"
)

// 予定・会議室・掲示板・休暇・勤怠の修正。
func init() {
	Register(Kind{
		Name: "schedule_event", Label: "予定", Table: "schedule_event", Alias: "ev", Order: 300,
		Modules: []string{modules.Schedule}, Perms: []string{rbac.PermScheduleRead}, SoftDelete: true,
		Visible: visibleEvents, Build: buildEvents,
		Refs: []Ref{
			{"employee", `SELECT id FROM schedule_event WHERE owner_employee_id IN (SELECT value FROM json_each(?))
                UNION SELECT event_id FROM schedule_attendee WHERE employee_id IN (SELECT value FROM json_each(?))`},
			{"room", refIn("schedule_event", "room_id")}, {"vehicle", refIn("schedule_event", "vehicle_id")},
		},
		Statuses: options(mapLabel(scopeLabels), "personal", "department", "company"),
		Facets:   []string{facetDept, facetStaff, facetDate, facetStatus, facetCreator},
	})
	Register(Kind{
		Name: "room", Label: "会議室・応接室", Table: "room", Alias: "rm", Order: 310,
		Modules: []string{modules.Room}, Perms: []string{rbac.PermScheduleRead}, SoftDelete: true,
		// 使わない部屋は、部屋を管理する人だけ（一覧の all=1 と同じ）
		Visible: func(env *Env) (Pred, error) {
			if env.can(rbac.PermRoomManage) {
				return allRows(), nil
			}
			return Pred{Where: "rm.is_active = 1"}, nil
		},
		Build: buildRooms, Statuses: activeOptions, Facets: []string{facetStatus},
	})
	Register(Kind{
		Name: "board_post", Label: "掲示板", Table: "board_post", Alias: "bp", Order: 320,
		Modules: []string{modules.Board}, Perms: []string{rbac.PermBoardRead}, SoftDelete: true,
		Visible: visibleBoard, Unread: unreadBoard, Build: buildBoardPosts,
		Refs:     []Ref{{"app_user", refIn("board_post", "author_user_id")}},
		Statuses: options(mapLabel(boardStatusLabels), "pending", "published", "returned", "rejected", "withdrawn"),
		Facets:   []string{facetDept, facetDate, facetStatus, facetCreator, facetUnread},
	})
	Register(Kind{
		Name: "leave_request", Label: "休暇の申請", Table: "leave_request", Alias: "lr", Order: 330,
		Modules: []string{modules.Leave}, Perms: []string{rbac.PermLeaveRead},
		AuthFrom: "JOIN employee le ON le.id = lr.employee_id",
		// 休暇の一覧と同じ（休暇を見る権限の範囲の社員の申請。準備中は出さない）
		Visible: func(env *Env) (Pred, error) {
			v, err := env.vis(rbac.PermLeaveRead)
			if err != nil {
				return Pred{}, err
			}
			w, args := v.DepartmentFilter("le.department_id", "le.id")
			return Pred{Where: "lr.status <> 'draft' AND " + w, Args: args}, nil
		},
		Build:    buildLeaveRequests,
		Refs:     []Ref{{"employee", refIn("leave_request", "employee_id")}, {"leave_type", refIn("leave_request", "leave_type_id")}},
		Statuses: options(leave.StatusLabel, "pending", "approved", "returned", "rejected", "withdrawn", "cancelled"),
		Facets:   []string{facetDept, facetStaff, facetDate, facetStatus, facetCreator},
	})
	Register(Kind{
		Name: "attendance_correction", Label: "勤怠の修正", Table: "attendance_correction", Alias: "ac", Order: 340,
		Modules: []string{modules.Attendance}, Perms: []string{rbac.PermAttendanceRead},
		AuthFrom: "JOIN employee ae ON ae.id = ac.employee_id",
		// 修正の画面と同じ（本人の分か、勤怠を見る権限の範囲の社員の分）
		Visible: func(env *Env) (Pred, error) {
			v, err := env.vis(rbac.PermAttendanceRead)
			if err != nil {
				return Pred{}, err
			}
			w, args := v.DepartmentFilter("ae.department_id", "ae.id")
			return Pred{Where: "(ac.employee_id = ? OR (ae.deleted_at IS NULL AND " + w + "))",
				Args: append([]any{env.selfEmployee()}, args...)}, nil
		},
		Build:    buildCorrections,
		Refs:     []Ref{{"employee", refIn("attendance_correction", "employee_id")}},
		Statuses: options(mapLabel(correctionLabels), "draft", "pending", "applied", "returned", "rejected", "withdrawn"),
		Facets:   []string{facetDept, facetStaff, facetDate, facetStatus, facetCreator},
	})
}

var scopeLabels = map[string]string{"personal": "個人", "department": "部署", "company": "全社"}
var boardStatusLabels = map[string]string{
	"pending": "承認待ち", "published": "公開中", "returned": "差戻し", "rejected": "却下", "withdrawn": "取下げ",
}
var correctionLabels = map[string]string{
	"draft": "申請の準備中", "pending": "承認待ち", "applied": "反映済み", "returned": "差戻し", "rejected": "却下", "withdrawn": "取下げ",
}

// visibleEvents は、予定の条件。予定を見る権限の人は、だれの予定も一覧で見られるが、他人の非公開の予定は
// 「予定あり」としか見えない（中身が見えない）。検索では、中身の見えない予定は出さない:
// 非公開の予定は、持ち主・作った人・参加者（と、統合のあとは代理 privateEventDelegation）だけが探せる。
// 予定を管理する権限（schedule.event:manage）でも、他人の非公開の予定は探せない。
func visibleEvents(env *Env) (Pred, error) {
	self := env.selfEmployee()
	w := `(ev.is_private = 0 OR ev.created_by = ? OR ev.owner_employee_id = ?
        OR EXISTS (SELECT 1 FROM schedule_attendee sa WHERE sa.event_id = ev.id AND sa.employee_id = ?)`
	args := []any{env.p.UserID, self, self}
	del, err := privateEventDelegation(env)
	if err != nil {
		return Pred{}, err
	}
	if del.Where != "" && del.Where != "1=0" {
		w += " OR (" + del.Where + ")"
		args = append(args, del.Args...)
	}
	return Pred{Where: w + ")", Args: args}, nil
}

// privateEventDelegation は、予定の代理（代理の段階と include_private）で、見る人が中身を見られる他人の非公開の予定の条件
// （ev は schedule_event の別名）。統合のときに Providers.ScheduleDelegation で入れる。入るまでは何も足さない。
func privateEventDelegation(env *Env) (Pred, error) {
	if f := env.svc.providers().ScheduleDelegation; f != nil {
		return f(env.ctx, env.p)
	}
	return noRows(), nil
}

func buildEvents(ctx context.Context, q store.Queryer, sel Selector) ([]*Doc, error) {
	docs, err := selectDocs(ctx, q, `SELECT ev.id, ev.title, ev.start_at, ev.scope, ev.owner_employee_id,
        COALESCE(oe.last_name || ' ' || oe.first_name, ''), ev.department_id, COALESCE(d.name, ''), COALESCE(r.name, ''),
        COALESCE(v.name, ''), ev.location, ev.note, ev.created_by, ev.updated_at, ev.deleted_at IS NOT NULL
      FROM schedule_event ev
      LEFT JOIN employee oe ON oe.id = ev.owner_employee_id
      LEFT JOIN department d ON d.id = ev.department_id
      LEFT JOIN room r ON r.id = ev.room_id
      LEFT JOIN vehicle v ON v.id = ev.vehicle_id
      WHERE {SEL}`, "ev", sel, func(sc scanner) (*Doc, error) {
		d := &Doc{Kind: "schedule_event"}
		var title, start, scope, room, vehicle, location, note string
		var owner, dept sql.NullInt64
		var creator int64
		if err := sc.Scan(&d.ID, &title, &start, &scope, &owner, &d.Staff, &dept, &d.Department, &room, &vehicle, &location, &note,
			&creator, &d.UpdatedAt, &d.Deleted); err != nil {
			return nil, err
		}
		d.Title, d.Date, d.Counterparty = title, jstDate(start), strings.TrimSpace(room+" "+vehicle)
		d.Status, d.StatusLabel = scope, mapLabel(scopeLabels)(scope)
		d.StaffID, d.DeptID, d.CreatorID = nid(owner), nid(dept), i64p(creator)
		d.Link = "/schedule"
		d.add("件名", title)
		d.add("場所", location, room, vehicle)
		d.add("メモ", note)
		d.add("持ち主", d.Staff)
		return d, nil
	})
	if err != nil || len(docs) == 0 {
		return docs, err
	}
	att, err := children(ctx, q, `SELECT a.event_id, e.last_name || ' ' || e.first_name FROM schedule_attendee a
        JOIN employee e ON e.id = a.employee_id WHERE a.event_id IN (SELECT value FROM json_each(?)) ORDER BY a.event_id, e.id`,
		docIDs(docs), 1)
	if err != nil {
		return nil, err
	}
	for _, d := range docs {
		d.add("参加者", joinRows(att[d.ID], nil))
	}
	return docs, nil
}

func buildRooms(ctx context.Context, q store.Queryer, sel Selector) ([]*Doc, error) {
	return selectDocs(ctx, q, `SELECT rm.id, rm.name, rm.note, rm.is_active, rm.updated_at, rm.deleted_at IS NOT NULL
        FROM room rm WHERE {SEL}`, "rm", sel, func(sc scanner) (*Doc, error) {
		d := &Doc{Kind: "room"}
		var name, note string
		var active bool
		if err := sc.Scan(&d.ID, &name, &note, &active, &d.UpdatedAt, &d.Deleted); err != nil {
			return nil, err
		}
		d.Title, d.Link = name, "/rooms"
		d.Status, d.StatusLabel = activeCode(active)
		d.add("名前", name)
		d.add("メモ", note)
		return d, nil
	})
}

// visibleBoard は、掲示板の一覧と同じ条件（管理する人はすべて。ほかは、公開中で、自分の部署か上の部署あて・全員あてのもの、
// と自分の投稿）。部署の上下は、掲示板と同じ数え方（board.ancestors）で求める。
func visibleBoard(env *Env) (Pred, error) {
	if env.can(rbac.PermBoardManage) {
		return allRows(), nil
	}
	ids, err := boardAncestors(env)
	if err != nil {
		return Pred{}, err
	}
	cond := "bp.department_id IS NULL"
	var args []any
	if len(ids) > 0 {
		cond = "(bp.department_id IS NULL OR bp.department_id IN (" + strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",") + "))"
		for _, id := range ids {
			args = append(args, id)
		}
	}
	return Pred{Where: "((bp.status = 'published' AND " + cond + ") OR bp.author_user_id = ?)", Args: append(args, env.p.UserID)}, nil
}

// boardAncestors は、見る人の部署と上の部署（掲示板の board.ancestors と同じ問い合わせ）。
func boardAncestors(env *Env) ([]int64, error) {
	if env.p.DepartmentID == nil {
		return nil, nil
	}
	rows, err := env.q.QueryContext(env.ctx, `
        WITH RECURSIVE up(id, parent_id, depth) AS (
            SELECT id, parent_id, 0 FROM department WHERE id = ?
            UNION ALL
            SELECT d.id, d.parent_id, up.depth + 1 FROM department d JOIN up ON d.id = up.parent_id WHERE up.depth < 32
        )
        SELECT id FROM up`, *env.p.DepartmentID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

func unreadBoard(env *Env) (Pred, error) {
	return Pred{Where: "bp.status = 'published' AND NOT EXISTS (SELECT 1 FROM board_read br WHERE br.post_id = bp.id AND br.user_id = ?)",
		Args: []any{env.p.UserID}}, nil
}

func buildBoardPosts(ctx context.Context, q store.Queryer, sel Selector) ([]*Doc, error) {
	return selectDocs(ctx, q, `SELECT bp.id, bp.title, bp.body, bp.category, bp.department_id, COALESCE(d.name, ''), bp.status,
        COALESCE(bp.published_at, bp.created_at), bp.author_user_id, COALESCE(u.display_name, ''), bp.updated_at, bp.deleted_at IS NOT NULL
      FROM board_post bp LEFT JOIN department d ON d.id = bp.department_id LEFT JOIN app_user u ON u.id = bp.author_user_id
      WHERE {SEL}`, "bp", sel, func(sc scanner) (*Doc, error) {
		d := &Doc{Kind: "board_post"}
		var title, body, category, status, published, author string
		var dept sql.NullInt64
		var authorID int64
		if err := sc.Scan(&d.ID, &title, &body, &category, &dept, &d.Department, &status, &published, &authorID, &author,
			&d.UpdatedAt, &d.Deleted); err != nil {
			return nil, err
		}
		d.Title, d.Date, d.Staff, d.Counterparty = title, jstDate(published), author, board.CategoryLabel(category)
		d.Status, d.StatusLabel = status, mapLabel(boardStatusLabels)(status)
		d.DeptID, d.CreatorID = nid(dept), i64p(authorID)
		d.Link = linkf("/board/%d", d.ID)
		d.add("件名", title)
		d.add("本文", body)
		d.add("区分", board.CategoryLabel(category))
		d.add("投稿した人", author)
		return d, nil
	})
}

func buildLeaveRequests(ctx context.Context, q store.Queryer, sel Selector) ([]*Doc, error) {
	return selectDocs(ctx, q, `SELECT lr.id, lr.employee_id, e.last_name || ' ' || e.first_name, e.department_id, COALESCE(d.name, ''),
        t.name, lr.start_date, lr.end_date, lr.reason, lr.status, lr.cancel_reason, lr.requested_by,
        COALESCE(lr.cancelled_at, lr.decided_at, lr.created_at)
      FROM leave_request lr
      JOIN employee e ON e.id = lr.employee_id
      LEFT JOIN department d ON d.id = e.department_id
      JOIN leave_type t ON t.id = lr.leave_type_id
      WHERE {SEL}`, "lr", sel, func(sc scanner) (*Doc, error) {
		d := &Doc{Kind: "leave_request"}
		var emp, requestedBy int64
		var dept sql.NullInt64
		var typeName, start, end, reason, status, cancel string
		if err := sc.Scan(&d.ID, &emp, &d.Staff, &dept, &d.Department, &typeName, &start, &end, &reason, &status, &cancel,
			&requestedBy, &d.UpdatedAt); err != nil {
			return nil, err
		}
		d.Title = typeName + "（" + period(start, end) + "）"
		d.Date, d.Counterparty = start, typeName
		d.Status, d.StatusLabel = status, leave.StatusLabel(status)
		d.StaffID, d.DeptID, d.CreatorID = i64p(emp), nid(dept), i64p(requestedBy)
		d.Link = linkf("/leave/requests/%d", d.ID)
		d.add("休暇の種類", typeName)
		d.add("社員", d.Staff)
		d.add("理由", reason)
		d.add("取消の理由", cancel)
		return d, nil
	})
}

func buildCorrections(ctx context.Context, q store.Queryer, sel Selector) ([]*Doc, error) {
	return selectDocs(ctx, q, `SELECT ac.id, ac.employee_id, e.last_name || ' ' || e.first_name, e.department_id, COALESCE(d.name, ''),
        ac.work_date, ac.reason, ac.before_text, ac.status, ac.requested_by, COALESCE(ac.decided_at, ac.created_at)
      FROM attendance_correction ac
      JOIN employee e ON e.id = ac.employee_id
      LEFT JOIN department d ON d.id = e.department_id
      WHERE {SEL}`, "ac", sel, func(sc scanner) (*Doc, error) {
		d := &Doc{Kind: "attendance_correction"}
		var emp, requestedBy int64
		var dept sql.NullInt64
		var date, reason, before, status string
		if err := sc.Scan(&d.ID, &emp, &d.Staff, &dept, &d.Department, &date, &reason, &before, &status, &requestedBy, &d.UpdatedAt); err != nil {
			return nil, err
		}
		d.Title, d.Date = "勤怠の修正（"+date+"）", date
		d.Status, d.StatusLabel = status, mapLabel(correctionLabels)(status)
		d.StaffID, d.DeptID, d.CreatorID = i64p(emp), nid(dept), i64p(requestedBy)
		d.Link = linkf("/attendance/corrections/%d", d.ID)
		d.add("社員", d.Staff)
		d.add("理由", reason)
		d.add("修正の前の記録", before)
		return d, nil
	})
}
