package bizlink

// 予定と期限通知をつなぐ（2026-09-25 の持ち主の指示。必須の連携）。
//
// 2 つの向きがあり、**どちらを正とするかが違う**。
//
//	① 予定 → 期限通知
//	   予定の画面で「期限通知にも登録」を選ぶ。
//	   **期日は予定が正。**予定を動かせば期限も動き、予定を消せば期限も消える。
//	   仕組みは既存の期限通知そのまま（連携元 schedule_event の Collect が
//	   印のついた予定を返し、既存の見回りが一覧を作る・外す）。
//	   結びの表は要らない（期限の source_id が予定の番号だから）。
//
//	② 期限通知 → 予定
//	   期限の一覧で「予定にも表示」を選ぶ。**期日は元の業務が正。**
//	   予定は写しなので、予定の側で日付を変えても業務の期日は変わらない。
//	   （変えたい人は、元の請求書・発注などの画面で変える）
//	   写しの予定は schedule_deadline_link で結ぶ。
//
// **往復して増えない。**②で作った写しの予定には「期限通知にも登録」の印を付けない
// （deadline_enabled = 0）ので、その予定からさらに期限が作られることはない。
//
// **重複して知らせない。**知らせるのは期限通知の側だけ。写しの予定は表示だけで、
// それ自体は通知しない。
//
// **勝手に全社へ出さない。**写しの予定は「個人」の範囲で、担当者（居なければ操作した人）
// のものとして作る。元の期限が見える人しか、そもそもこの操作ができない。

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"gyomu/app/internal/audit"
	"gyomu/app/internal/biz"
	"gyomu/app/internal/deadline"
	"gyomu/app/internal/modules"
	"gyomu/app/internal/rbac"
	"gyomu/app/internal/schedule"
	"gyomu/app/internal/store"
	"gyomu/app/internal/timeutil"
)

// SourceScheduleEvent は、予定から作る期限の連携元のコード。
const SourceScheduleEvent = "schedule_event"

// ① 予定 → 期限通知。
//
// 印（deadline_enabled）のついた予定を、期限の連携元として返す。
// 既存の見回り（deadline.Service.Scan）が一覧を作り、印を外した予定・消した予定は
// 一覧からも外す。**新しい仕組みを作らない。**
func init() {
	deadline.Register(deadline.Source{
		Code: SourceScheduleEvent, Label: "予定の期限", Module: modules.Schedule,
		ReadPermission:  rbac.PermScheduleRead,
		DefaultLeadDays: 3, SortOrder: 90,
		AssigneeLabel: "予定の持ち主",
		Collect: func(ctx context.Context, q store.Queryer, until string) ([]deadline.Due, error) {
			// **非公開の個人の予定は、期限の一覧に出さない**（件名が人に見えてしまうため）。
			// くり返しの予定も、ここでは元の 1 件だけを見る（回ごとの期限は作らない）
			//
			// **日付は日本時間で取る。**予定の始まりは UTC で保存している（timeutil.Format）。
			// 終日の予定「9/28」は 9/27T15:00Z なので、そのまま date() を取ると
			// **期限が 1 日早くなる**（2026-09-26 の確認で実際に 9/27 と出た）。
			return deadline.CollectSQL(ctx, q, `
                SELECT e.id, date(e.start_at, '+9 hours'), e.title, '/schedule?event=' || e.id, e.owner_employee_id
                  FROM schedule_event e
                 WHERE e.deleted_at IS NULL AND e.deadline_enabled = 1 AND e.is_private = 0
                   AND date(e.start_at, '+9 hours') <= ?`, until)
		},
	})
}

// ScheduleLink は、期限 1 件の「予定にも表示」の状態（画面に出すぶん）。
type ScheduleLink struct {
	// Linked は写しの予定があるか
	Linked bool `json:"linked"`
	// EventID は写しの予定（Linked のときだけ）
	EventID int64 `json:"event_id"`
	// Origin は、どちらから作ったか（schedule / deadline）
	Origin string `json:"origin"`
}

// LinkStates は、期限の番号ごとの「予定にも表示」の状態をまとめて返す（一覧用）。
func (s *Service) LinkStates(ctx context.Context, itemIDs []int64) (map[int64]ScheduleLink, error) {
	out := map[int64]ScheduleLink{}
	if len(itemIDs) == 0 {
		return out, nil
	}
	ph := strings.TrimSuffix(strings.Repeat("?,", len(itemIDs)), ",")
	args := make([]any, 0, len(itemIDs))
	for _, id := range itemIDs {
		args = append(args, id)
	}
	rows, err := s.db.Read().QueryContext(ctx, `
        SELECT l.deadline_item_id, l.event_id, l.origin
          FROM schedule_deadline_link l
          JOIN schedule_event e ON e.id = l.event_id AND e.deleted_at IS NULL
         WHERE l.deadline_item_id IN (`+ph+`)`, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var itemID int64
		var st ScheduleLink
		if err := rows.Scan(&itemID, &st.EventID, &st.Origin); err != nil {
			return nil, err
		}
		st.Linked = true
		out[itemID] = st
	}
	return out, rows.Err()
}

// AddToSchedule は ②（期限通知 → 予定）。期限 1 件の写しの予定を作る。
//
// **もう一度押しても増えない。**すでに結んであれば、その予定の番号をそのまま返す
// （画面には「登録済み」と、その予定への行き先を出す）。
//
// 写しの予定は
//   - 終日の予定にする（**期限は日付しか持たないので、勝手な時刻を付けない**）
//   - 範囲は「個人」（勝手に全社へ出さない）
//   - 持ち主は期限の担当者。担当が無ければ操作した人
//   - 期限通知の印は付けない（往復して増えないため）
func (s *Service) AddToSchedule(ctx context.Context, itemID int64, v schedule.Viewer, actor biz.Actor) (int64, bool, error) {
	use, err := s.Use(ctx, ScheduleDeadline)
	if err != nil {
		return 0, false, err
	}
	if !use {
		return 0, false, biz.State("integration_off",
			"「予定と期限通知をつなぐ」連携を使わない設定です。",
			"管理者が設定の「業務のつながり」で使うようにすると、この操作ができます。")
	}

	var eventID int64
	var created bool
	err = s.db.Tx(ctx, func(tx *sql.Tx) error {
		// すでに結んであれば、それを返す（二重に作らない）
		switch err := tx.QueryRowContext(ctx, `
            SELECT l.event_id FROM schedule_deadline_link l
              JOIN schedule_event e ON e.id = l.event_id AND e.deleted_at IS NULL
             WHERE l.deadline_item_id = ?`, itemID).Scan(&eventID); {
		case err == nil:
			return nil
		case !errors.Is(err, sql.ErrNoRows):
			return err
		}

		var title, dueOn, source, linkPath string
		var assignee sql.NullInt64
		switch err := tx.QueryRowContext(ctx, `
            SELECT title, due_on, source, link_path, assignee_employee_id
              FROM deadline_item WHERE id = ? AND status <> 'done'`, itemID).
			Scan(&title, &dueOn, &source, &linkPath, &assignee); {
		case errors.Is(err, sql.ErrNoRows):
			return biz.State("not_found", "その期限は見つからないか、すでに片付いています。",
				"期限の一覧を読み込み直してください。")
		case err != nil:
			return err
		}
		if source == SourceScheduleEvent {
			// ①で作った期限。元がもともと予定なので、写しを作る意味が無い
			return biz.State("already_schedule", "この期限は、もともと予定から作られています。",
				"元の予定を開いてください。")
		}

		ownerEmp := assignee
		if !ownerEmp.Valid && v.EmployeeID != nil {
			ownerEmp = sql.NullInt64{Int64: *v.EmployeeID, Valid: true}
		}
		now := timeutil.NowString()
		// 終日の予定。start は期限日の 0 時、end は翌日の 0 時（既存の予定の決まりに合わせる）
		res, err := tx.ExecContext(ctx, `
            INSERT INTO schedule_event
                (title, start_at, end_at, all_day, scope, owner_employee_id, location, note,
                 is_private, deadline_enabled, created_by, created_at, updated_at)
            VALUES (?, ?, ?, 1, 'personal', ?, '', ?, 0, 0, ?, ?, ?)`,
			title,
			dueOn+"T00:00:00+09:00", addDays(dueOn, 1)+"T00:00:00+09:00",
			nullInt(ownerEmp),
			"期限通知から作った予定です。期日は元の業務（"+deadlineLabel(source)+"）で決まります。",
			actor.UserID, now, now)
		if err != nil {
			return err
		}
		eventID, _ = res.LastInsertId()
		if _, err := tx.ExecContext(ctx, `
            INSERT INTO schedule_deadline_link (event_id, deadline_item_id, origin, created_at, created_by)
            VALUES (?, ?, 'deadline', ?, ?)`, eventID, itemID, now, actor.UserID); err != nil {
			if isUniqueErr(err) {
				// ほかの人が同時に押した。そちらの予定を使う
				return tx.QueryRowContext(ctx,
					`SELECT event_id FROM schedule_deadline_link WHERE deadline_item_id = ?`, itemID).
					Scan(&eventID)
			}
			return err
		}
		created = true
		return audit.Write(ctx, tx, actor.Entry(audit.ActionCreate, "schedule_event", eventID,
			fmt.Sprintf("期限「%s」を予定にも表示しました", title),
			map[string]any{"deadline_item_id": itemID, "source": source}))
	})
	return eventID, created, err
}

// RemoveFromSchedule は連携を解く（写しの予定を消す）。
//
// **元の業務は取り消さない。**予定を消すだけで、請求書や発注はそのまま。
// 期限通知の一覧にも、これまでどおり出る。
func (s *Service) RemoveFromSchedule(ctx context.Context, itemID int64, actor biz.Actor) error {
	return s.db.Tx(ctx, func(tx *sql.Tx) error {
		var eventID int64
		switch err := tx.QueryRowContext(ctx,
			`SELECT event_id FROM schedule_deadline_link WHERE deadline_item_id = ?`, itemID).Scan(&eventID); {
		case errors.Is(err, sql.ErrNoRows):
			return nil // すでに解いてある
		case err != nil:
			return err
		}
		now := timeutil.NowString()
		if _, err := tx.ExecContext(ctx,
			`UPDATE schedule_event SET deleted_at = ?, updated_at = ?, updated_by = ? WHERE id = ?`,
			now, now, actor.UserID, eventID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx,
			`DELETE FROM schedule_deadline_link WHERE deadline_item_id = ?`, itemID); err != nil {
			return err
		}
		return audit.Write(ctx, tx, actor.Entry(audit.ActionDelete, "schedule_event", eventID,
			"期限と予定のつながりを解きました（予定だけを消しました。元の業務はそのままです）",
			map[string]any{"deadline_item_id": itemID}))
	})
}

// Reconcile は、期限の見回りのあとに、写しの予定を合わせ直す。
//
// 期限の見回りは、期日が変わると**古い期限を片付けて、新しい期限を作る**。
// そのままだと写しの予定が古い期限に付いたままになるので、ここで
//
//   - 同じ元の記録に新しい期限があれば、結びをそちらへ移し、予定の日付も動かす
//   - 無ければ（払い終わった・取り消したなど）、写しの予定を消す
//     **処理済みの予定を残して、督促し続けない。**
//
// 元の業務が正なので、予定の側の日付は、ここでしか動かない。
func (s *Service) Reconcile(ctx context.Context) (moved, removed int, err error) {
	type row struct {
		linkID, eventID, itemID, sourceID int64
		source, dueOn, title, status      string
	}
	rows, err := s.db.Read().QueryContext(ctx, `
        SELECT l.id, l.event_id, l.deadline_item_id, i.source_id, i.source, i.due_on, i.title, i.status
          FROM schedule_deadline_link l
          JOIN deadline_item i ON i.id = l.deadline_item_id
          JOIN schedule_event e ON e.id = l.event_id AND e.deleted_at IS NULL
         WHERE l.origin = 'deadline' AND i.status = 'done' AND i.completed_by IS NULL`)
	if err != nil {
		return 0, 0, err
	}
	var work []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.linkID, &r.eventID, &r.itemID, &r.sourceID, &r.source,
			&r.dueOn, &r.title, &r.status); err != nil {
			_ = rows.Close()
			return 0, 0, err
		}
		work = append(work, r)
	}
	if err := rows.Close(); err != nil {
		return 0, 0, err
	}

	for _, r := range work {
		err := s.db.Tx(ctx, func(tx *sql.Tx) error {
			var newID int64
			var newDue, newTitle string
			switch err := tx.QueryRowContext(ctx, `
                SELECT id, due_on, title FROM deadline_item
                 WHERE source = ? AND source_id = ? AND status <> 'done'
                 ORDER BY due_on LIMIT 1`, r.source, r.sourceID).Scan(&newID, &newDue, &newTitle); {
			case errors.Is(err, sql.ErrNoRows):
				// もう期限が無い（片付いた）。写しの予定を消す
				now := timeutil.NowString()
				if _, err := tx.ExecContext(ctx,
					`UPDATE schedule_event SET deleted_at = ?, updated_at = ? WHERE id = ?`,
					now, now, r.eventID); err != nil {
					return err
				}
				_, err := tx.ExecContext(ctx, `DELETE FROM schedule_deadline_link WHERE id = ?`, r.linkID)
				removed++
				return err
			case err != nil:
				return err
			}
			// 新しい期限へ結びを移し、予定の日付も動かす
			if _, err := tx.ExecContext(ctx, `
                UPDATE schedule_event SET title = ?, start_at = ?, end_at = ?, updated_at = ?
                 WHERE id = ?`,
				newTitle, newDue+"T00:00:00+09:00", addDays(newDue, 1)+"T00:00:00+09:00",
				timeutil.NowString(), r.eventID); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx,
				`UPDATE schedule_deadline_link SET deadline_item_id = ? WHERE id = ?`, newID, r.linkID); err != nil {
				if isUniqueErr(err) {
					// その新しい期限には、もう別の予定が付いている。こちらは消す
					now := timeutil.NowString()
					if _, err := tx.ExecContext(ctx,
						`UPDATE schedule_event SET deleted_at = ?, updated_at = ? WHERE id = ?`,
						now, now, r.eventID); err != nil {
						return err
					}
					_, err := tx.ExecContext(ctx, `DELETE FROM schedule_deadline_link WHERE id = ?`, r.linkID)
					removed++
					return err
				}
				return err
			}
			moved++
			return nil
		})
		if err != nil {
			return moved, removed, err
		}
	}
	return moved, removed, nil
}

// addDays は日付を n 日ずらす（読めない形ならそのまま返す）。
func addDays(date string, n int) string {
	t, err := time.Parse(timeutil.DateLayout, date)
	if err != nil {
		return date
	}
	return t.AddDate(0, 0, n).Format(timeutil.DateLayout)
}

// deadlineLabel は連携元の表示名（設定に無ければコードをそのまま）。
func deadlineLabel(code string) string {
	for _, s := range deadline.Sources() {
		if s.Code == code {
			return s.Label
		}
	}
	return code
}

func nullInt(v sql.NullInt64) any {
	if !v.Valid {
		return nil
	}
	return v.Int64
}

func isUniqueErr(err error) bool {
	return err != nil && strings.Contains(strings.ToLower(err.Error()), "unique")
}
