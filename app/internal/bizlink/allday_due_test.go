package bizlink_test

import (
	"testing"
	"time"

	"gyomu/app/internal/bizlink"
	"gyomu/app/internal/timeutil"
)

// eventUTC は、**実際の画面と同じ形**で予定を 1 件作る。
//
// 予定の始まり・終わりは UTC で保存している（timeutil.Format）。試験でも同じにしないと、
// 日付のずれを見つけられない。
func (e *env) eventUTC(title string, jstDate string, allDay, deadlineOn bool) int64 {
	e.t.Helper()
	start, err := time.ParseInLocation("2006-01-02 15:04", jstDate, timeutil.JST)
	if err != nil {
		e.t.Fatal(err)
	}
	var id int64
	if _, err := e.db.Write().ExecContext(e.ctx, `
        INSERT INTO schedule_event (title, start_at, end_at, all_day, scope, owner_employee_id,
                is_private, deadline_enabled, created_by, created_at, updated_at)
        VALUES (?, ?, ?, ?, 'personal', ?, 0, ?, ?, ?, ?)`,
		title, timeutil.Format(start), timeutil.Format(start.Add(time.Hour)),
		b(allDay), e.empID, b(deadlineOn), e.userID, timeutil.NowString(), timeutil.NowString()); err != nil {
		e.t.Fatal(err)
	}
	if err := e.db.Read().QueryRowContext(e.ctx,
		`SELECT id FROM schedule_event WHERE title = ?`, title).Scan(&id); err != nil {
		e.t.Fatal(err)
	}
	return id
}

// **終日の予定の期限が、1 日早くならない。**
//
// 予定は UTC で保存する。終日の「9/12」は日本時間の 0 時＝ 9/11T15:00Z なので、
// そのまま日付を取ると 9/11 になってしまう（2026-09-26 の確認で実際に 1 日早く出た）。
// 終日でも時刻指定でも、日本時間の日付で期限を作ること。
func TestAllDayEventKeepsItsOwnDayAsTheDeadline(t *testing.T) {
	e := newEnv(t)
	e.useLink(false)
	e.enableRule(bizlink.SourceScheduleEvent)

	e.eventUTC("終日の予定", "2026-09-12 00:00", true, true)    // 終日（日本時間の 0 時）
	e.eventUTC("時刻指定の予定", "2026-09-12 14:00", false, true) // 時刻指定

	if _, err := e.dl.Scan(e.ctx); err != nil {
		t.Fatal(err)
	}
	rows, err := e.db.Read().QueryContext(e.ctx,
		`SELECT title, due_on FROM deadline_item WHERE source = ? ORDER BY title`, bizlink.SourceScheduleEvent)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	got := map[string]string{}
	for rows.Next() {
		var title, due string
		if err := rows.Scan(&title, &due); err != nil {
			t.Fatal(err)
		}
		got[title] = due
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if got["終日の予定"] != "2026-09-12" {
		t.Errorf("**終日の予定の期限 = %q（2026-09-12 のはず。1 日早くなっています）**", got["終日の予定"])
	}
	if got["時刻指定の予定"] != "2026-09-12" {
		t.Errorf("時刻指定の予定の期限 = %q（2026-09-12 のはず）", got["時刻指定の予定"])
	}
}
