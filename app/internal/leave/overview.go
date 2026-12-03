package leave

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"gyomu/app/internal/audit"
	"gyomu/app/internal/biz"
	"gyomu/app/internal/rbac"
	"gyomu/app/internal/timeutil"
)

// Employee は社員の情報を返す（画面の見出し用）。
func (s *Service) Employee(ctx context.Context, id int64) (*Employee, error) {
	return loadEmployee(ctx, s.db.Read(), id)
}

// OverviewRow は、年次有給休暇の残りの一覧の 1 人分。
type OverviewRow struct {
	Employee        Employee `json:"employee"`
	RemainingMilli  int      `json:"remaining_milli"`
	PendingMilli    int      `json:"pending_milli"`
	NextExpiryOn    string   `json:"next_expiry_on"`
	NextExpiryMilli int      `json:"next_expiry_milli"`
	GrantCount      int      `json:"grant_count"`
}

// Overview は見てよい範囲の社員の、年次有給休暇の残りを返す。
func (s *Service) Overview(ctx context.Context, vis rbac.Visibility) ([]OverviewRow, error) {
	q := s.db.Read()
	clause, args := vis.DepartmentFilter("e.department_id", "e.id")
	rows, err := q.QueryContext(ctx, `
        SELECT `+employeeColumns+` FROM employee e LEFT JOIN department d ON d.id = e.department_id
        WHERE e.deleted_at IS NULL AND e.status <> 'retired' AND `+clause+`
        ORDER BY COALESCE(d.sort_order, 999999), COALESCE(d.name, ''), e.employee_no, e.id`, args...)
	if err != nil {
		return nil, err
	}
	var emps []Employee
	for rows.Next() {
		e, err := scanEmployee(rows)
		if err != nil {
			_ = rows.Close()
			return nil, err
		}
		emps = append(emps, e)
	}
	_ = rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := []OverviewRow{}
	for _, e := range emps {
		bs, err := s.Balances(ctx, e.ID)
		if err != nil {
			return nil, err
		}
		row := OverviewRow{Employee: e}
		for _, b := range bs {
			if b.TypeCode == CodeAnnual {
				row.RemainingMilli, row.PendingMilli = b.RemainingMilli, b.PendingMilli
				row.NextExpiryOn, row.NextExpiryMilli = b.NextExpiryOn, b.NextExpiryMilli
				row.GrantCount = len(b.Grants)
			}
		}
		out = append(out, row)
	}
	return out, nil
}

// SaveType は休暇の種類を登録・変更する。
//
// 年次有給休暇は、残りの日数の管理をやめたり使わなくしたりできない。付与や申請がある種類は、
// 残りの日数を管理するかどうかを切り替えられない（過去の記録と食い違うため）。
func (s *Service) SaveType(ctx context.Context, t Type, actor biz.Actor) (int64, error) {
	name := strings.TrimSpace(t.Name)
	if name == "" || len([]rune(name)) > 30 {
		return 0, biz.InvalidField("name", "休暇の名前を 30 文字以内で入力してください。")
	}
	if t.SortOrder < 0 || t.SortOrder > 9999 {
		return 0, biz.InvalidField("sort_order", "並び順は 0〜9999 で入力してください。")
	}
	id := t.ID
	err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		now := timeutil.NowString()
		if id == 0 {
			if rid, found, err := lookupRequestKey(ctx, tx, t.RequestKey, "leave_type", actor.UserID); err != nil || found {
				id = rid
				return err
			}
			var next int64
			if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(id), 0) + 1 FROM leave_type`).Scan(&next); err != nil {
				return err
			}
			res, err := tx.ExecContext(ctx, `
                INSERT INTO leave_type (code, name, paid, uses_balance, allow_half, sort_order, is_active, created_at, updated_at)
                VALUES (?, ?, ?, ?, ?, ?, 1, ?, ?)`,
				fmt.Sprintf("custom_%d", next), name, boolInt(t.Paid), boolInt(t.UsesBalance), boolInt(t.AllowHalf), t.SortOrder, now, now)
			if err != nil {
				return err
			}
			if id, err = res.LastInsertId(); err != nil {
				return err
			}
			if err := saveRequestKey(ctx, tx, t.RequestKey, "leave_type", id, actor.UserID); err != nil {
				return err
			}
			return audit.Write(ctx, tx, actor.Entry(audit.ActionCreate, "leave_type", id, "休暇の種類「"+name+"」を登録しました", t))
		}
		cur, err := loadType(ctx, tx, id)
		if err != nil {
			return err
		}
		if cur.Code == CodeAnnual && (!t.UsesBalance || !t.IsActive) {
			return biz.InvalidField("uses_balance", "年次有給休暇は、残りの日数の管理をやめたり、使わなくしたりできません。")
		}
		if cur.UsesBalance != t.UsesBalance {
			var n int
			if err := tx.QueryRowContext(ctx, `
                SELECT (SELECT COUNT(*) FROM leave_grant WHERE leave_type_id = ?) + (SELECT COUNT(*) FROM leave_request WHERE leave_type_id = ?)`,
				id, id).Scan(&n); err != nil {
				return err
			}
			if n > 0 {
				return biz.State(CodeInvalidState, "付与や申請があるため、残りの日数を管理するかどうかは切り替えられません。",
					"新しい種類として登録し、今の種類は「使わない」にしてください。")
			}
		}
		if _, err := tx.ExecContext(ctx, `
            UPDATE leave_type SET name = ?, paid = ?, uses_balance = ?, allow_half = ?, sort_order = ?, is_active = ?, updated_at = ?
            WHERE id = ?`, name, boolInt(t.Paid), boolInt(t.UsesBalance), boolInt(t.AllowHalf), t.SortOrder, boolInt(t.IsActive), now, id); err != nil {
			return err
		}
		return audit.Write(ctx, tx, actor.Entry(audit.ActionUpdate, "leave_type", id, "休暇の種類「"+name+"」を変更しました",
			map[string]any{"before": cur, "after": t}))
	})
	return id, err
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
