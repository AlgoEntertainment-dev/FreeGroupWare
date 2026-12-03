package project

import (
	"context"
	"database/sql"
	"strings"

	"gyomu/app/internal/opsscope"
)

// GanttTask は作業工程表（ガント）の 1 行。
type GanttTask struct {
	Task
	ProjectNo     string `json:"project_no"`
	ProjectName   string `json:"project_name"`
	ProjectStatus string `json:"project_status"`
	ProjectDueOn  string `json:"project_due_on"`
}

// Gantt は、期間（from〜to）に重なる工程を案件ごとに返す（完了・中止の案件は除く）。
// assigneeEmployeeID が 0 でなければ、その人が担当する工程だけ。範囲では絞らない（業務の内部処理・テスト用。画面と出力は GanttFor）。
func (s *Service) Gantt(ctx context.Context, from, to string, assigneeEmployeeID int64) ([]GanttTask, error) {
	return s.gantt(ctx, nil, from, to, assigneeEmployeeID)
}

// GanttFor は、Gantt のうち、a（工程を見る権限の範囲。工程の案件の部署・自分のもの）に入る工程だけを返す。
func (s *Service) GanttFor(ctx context.Context, a opsscope.Access, from, to string, assigneeEmployeeID int64) ([]GanttTask, error) {
	return s.gantt(ctx, &a, from, to, assigneeEmployeeID)
}

func (s *Service) gantt(ctx context.Context, a *opsscope.Access, from, to string, assigneeEmployeeID int64) ([]GanttTask, error) {
	where := []string{
		"t.deleted_at IS NULL", "p.deleted_at IS NULL", "p.status IN ('planning', 'active', 'on_hold')",
		"t.planned_start_on <= ?", "MAX(t.planned_end_on, COALESCE(t.actual_end_on, t.planned_end_on)) >= ?",
	}
	args := []any{to, from}
	if a != nil {
		c, ca := a.Clause(opsscope.Project, "p")
		where = append(where, c)
		args = append(args, ca...)
	}
	if assigneeEmployeeID > 0 {
		where = append(where, "t.assignee_employee_id = ?")
		args = append(args, assigneeEmployeeID)
	}
	rows, err := s.db.Read().QueryContext(ctx, `
        SELECT t.id, t.project_id, t.name, t.assignee_employee_id, COALESCE(e.last_name || ' ' || e.first_name, ''),
               t.planned_start_on, t.planned_end_on, COALESCE(t.actual_start_on, ''), COALESCE(t.actual_end_on, ''),
               t.progress, t.status, t.sort_order, t.note, t.version, p.project_no, p.name, p.status, COALESCE(p.due_on, '')
        FROM process_task t
        JOIN project p ON p.id = t.project_id
        LEFT JOIN employee e ON e.id = t.assignee_employee_id
        WHERE `+strings.Join(where, " AND ")+`
        ORDER BY COALESCE(p.due_on, '9999'), p.id, t.sort_order, t.planned_start_on, t.id LIMIT 1000`, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	now := today()
	out := []GanttTask{}
	for rows.Next() {
		var g GanttTask
		var assignee sql.NullInt64
		if err := rows.Scan(&g.ID, &g.ProjectID, &g.Name, &assignee, &g.AssigneeName, &g.PlannedStartOn, &g.PlannedEndOn,
			&g.ActualStartOn, &g.ActualEndOn, &g.Progress, &g.Status, &g.SortOrder, &g.Note, &g.Version,
			&g.ProjectNo, &g.ProjectName, &g.ProjectStatus, &g.ProjectDueOn); err != nil {
			return nil, err
		}
		g.AssigneeEmployeeID = nullID(assignee)
		g.StatusLabel = taskStatusLabels[g.Status]
		g.Late = g.Status != "done" && g.PlannedEndOn < now
		out = append(out, g)
	}
	return out, rows.Err()
}
