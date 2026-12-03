package attendance

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"gyomu/app/internal/audit"
	"gyomu/app/internal/biz"
	"gyomu/app/internal/rbac"
	"gyomu/app/internal/store"
	"gyomu/app/internal/timeutil"
)

// ---------------------------------------------------------------------------
// 未確認の日と、その片づけ（欠勤の登録・確認済み・代替記録）。
// ---------------------------------------------------------------------------
//
// 所定の出勤日なのに、勤怠の記録（打刻・修正）も承認済みの休暇も無い日は「未確認」とし、**原則として締めを止める**。
// 「打刻が無い＝欠勤」とは決して数えない（欠勤は賃金の控除に直結するため、必ず人が登録する）。
//
// 次のどれかがはっきりしていれば、締めを止めない。
//   - 欠勤として登録した日（attendance_day_mark.kind = absent。理由つき）
//   - 承認済みの休暇（有給・特別休暇など。leave_request）
//   - 会社休日・所定休日・法定休日（その日は所定の出勤日ではない）
//   - 打刻の要らない勤務の型の日（work_pattern_version.punch_required = 0）
//   - 管理者が理由をつけて「確認済み」にした日（confirmed）
//   - 承認済みの代替記録がある日（alternative。直行直帰・出張報告など、何で確かめたかを書く）
//
// 印は締めた月では変えられない（アプリの確認と DB の trigger の両方）。

// 未確認の日の片づけ方（attendance_day_mark.kind）。
const (
	// MarkAbsent は欠勤として登録した日（給与の控除の候補に入る）
	MarkAbsent = "absent"
	// MarkConfirmed は、管理者が理由をつけて「確認した」とした日（欠勤にはしない）
	MarkConfirmed = "confirmed"
	// MarkAlternative は、承認済みの代替記録がある日（直行直帰など）
	MarkAlternative = "alternative"
)

// MarkKindOption は画面に出す片づけ方の選択肢。
type MarkKindOption struct {
	Kind  string `json:"kind"`
	Label string `json:"label"`
	Hint  string `json:"hint"`
}

// MarkKinds は未確認の日の片づけ方の一覧。
func MarkKinds() []MarkKindOption {
	return []MarkKindOption{
		{MarkAbsent, "欠勤として登録する", "所定の出勤日に働かなかった日です。給与の控除の候補（欠勤の日の所定）に入ります。"},
		{MarkConfirmed, "確認済みにする（欠勤にしない）", "打刻を押し忘れたが、働いていたことを確かめた日など。労働時間は入らないため、時間が要るときは「勤務表の修正」で時刻を入れてください。"},
		{MarkAlternative, "承認済みの代替記録がある", "直行直帰・出張など、打刻のかわりに承認した記録（日報・出張報告など）で確かめた日です。何で確かめたかを書いてください。"},
	}
}

var dayMarkLabels = map[string]string{
	MarkAbsent: "欠勤", MarkConfirmed: "確認済み", MarkAlternative: "代替記録",
}

func validMarkKind(kind string) bool {
	_, ok := dayMarkLabels[kind]
	return ok
}

// DayMark は未確認の日を片づけた印（勤務表の 1 日に付く）。
type DayMark struct {
	Kind      string `json:"kind"`
	KindLabel string `json:"kind_label"`
	Reason    string `json:"reason"`
	By        string `json:"by"`
	At        string `json:"at"`
}

// loadDayMarks は社員の from〜to の印を返す。
func loadDayMarks(ctx context.Context, q store.Queryer, employeeID int64, from, to string) (map[string]DayMark, error) {
	rows, err := q.QueryContext(ctx, `
        SELECT m.work_date, m.kind, m.reason, COALESCE(u.display_name, ''), m.updated_at
        FROM attendance_day_mark m LEFT JOIN app_user u ON u.id = m.updated_by
        WHERE m.employee_id = ? AND m.work_date BETWEEN ? AND ?`, employeeID, from, to)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := map[string]DayMark{}
	for rows.Next() {
		var date string
		var m DayMark
		if err := rows.Scan(&date, &m.Kind, &m.Reason, &m.By, &m.At); err != nil {
			return nil, err
		}
		m.KindLabel = dayMarkLabels[m.Kind]
		out[date] = m
	}
	return out, rows.Err()
}

// UnconfirmedDay は、片づけていない未確認の日 1 件。
type UnconfirmedDay struct {
	Employee         EmployeeRef `json:"employee"`
	Date             string      `json:"date"`
	DateText         string      `json:"date_text"`
	Period           string      `json:"period"`
	Weekday          int         `json:"weekday"`
	Schedule         string      `json:"schedule"`
	ScheduleSource   string      `json:"schedule_source"`
	ScheduledMinutes int         `json:"scheduled_minutes"`
	HolidayName      string      `json:"holiday_name"`
}

// UnconfirmedView は「未確認の日」の画面（何人ものぶんをまとめて片づける）。
type UnconfirmedView struct {
	Period    Period           `json:"period"`
	Title     string           `json:"title"`
	Prev      string           `json:"prev"`
	Next      string           `json:"next"`
	Today     string           `json:"today"`
	Days      []UnconfirmedDay `json:"days"`
	Count     int              `json:"count"`
	Employees int              `json:"employees"`
	Kinds     []MarkKindOption `json:"kinds"`
	// Marked は、この月ですでに片づけた日（取り消し・見直しのため）
	Marked     []MarkedDay `json:"marked"`
	Note       string      `json:"note"`
	Disclaimer string      `json:"disclaimer"`
}

// MarkedDay は片づけ済みの日 1 件。
type MarkedDay struct {
	Employee EmployeeRef `json:"employee"`
	Date     string      `json:"date"`
	DateText string      `json:"date_text"`
	Period   string      `json:"period"`
	Mark     DayMark     `json:"mark"`
	Closed   bool        `json:"closed"`
}

// UnconfirmedNote は画面とヘルプに出す説明。
const UnconfirmedNote = "所定の出勤日で、打刻の記録も承認済みの休暇もない日を「未確認」として並べています。" +
	"打刻が無いだけで欠勤とは数えません。欠勤・確認済み・代替記録のどれかを選んで片づけると、月を締められます。" +
	"働いた時間が分かっている日は、先に勤務表の「修正」で時刻を入れてください。"

// Unconfirmed は、見てよい範囲の社員の、その月の未確認の日を返す。
func (s *Service) Unconfirmed(ctx context.Context, vis rbac.Visibility, label string) (*UnconfirmedView, error) {
	q := s.db.Read()
	e, err := newEnv(ctx, q, nil)
	if err != nil {
		return nil, err
	}
	today := s.today()
	if label == "" {
		label = shiftLabel(e.period(today).Label, -1)
	}
	p, err := PeriodByLabel(label, e.settings.ClosingDay)
	if err != nil {
		return nil, err
	}
	emps, err := listEmployees(ctx, q, vis, p)
	if err != nil {
		return nil, err
	}
	v := &UnconfirmedView{Period: p, Title: PeriodTitle(p), Prev: shiftLabel(label, -1), Next: shiftLabel(label, 1),
		Today: today, Days: []UnconfirmedDay{}, Marked: []MarkedDay{}, Kinds: MarkKinds(), Note: UnconfirmedNote,
		Disclaimer: Disclaimer}
	for i := range emps {
		emp := &emps[i]
		md, err := s.buildMonth(ctx, q, e, emp, p)
		if err != nil {
			return nil, err
		}
		closed := md.status.Status == "closed"
		found := false
		for j, d := range md.days {
			if d.Unconfirmed {
				found = true
				v.Days = append(v.Days, UnconfirmedDay{Employee: *emp, Date: d.Date, DateText: d.DateText, Period: p.Label,
					Weekday: d.Weekday, Schedule: d.Schedule, ScheduleSource: d.ScheduleSource,
					ScheduledMinutes: md.plans[j].Scheduled, HolidayName: d.HolidayName})
			}
			if d.Mark != nil {
				v.Marked = append(v.Marked, MarkedDay{Employee: *emp, Date: d.Date, DateText: d.DateText,
					Period: p.Label, Mark: *d.Mark, Closed: closed})
			}
		}
		if found {
			v.Employees++
		}
	}
	v.Count = len(v.Days)
	return v, nil
}

// MarkDayInput は片づける日 1 件（社員と日付）。
type MarkDayInput struct {
	EmployeeID int64  `json:"employee_id"`
	Date       string `json:"date"`
}

// MarkInput は未確認の日の片づけ（何人ものぶんをまとめて）。
type MarkInput struct {
	// Kind は absent / confirmed / alternative。空なら印を消す（未確認に戻す）
	Kind   string         `json:"kind"`
	Reason string         `json:"reason"`
	Days   []MarkDayInput `json:"days"`
}

// MarkResult は片づけの結果。
type MarkResult struct {
	Marked    int               `json:"marked"`
	Cleared   int               `json:"cleared"`
	Employees []string          `json:"employees"`
	Skipped   []SkippedEmployee `json:"skipped"`
	Message   string            `json:"message"`
}

// MarkDays は未確認の日を片づける（欠勤の登録・確認済み・代替記録）。Kind が空なら印を消す。
//
// 理由は必須（印を消すときも、なぜ消すかを操作履歴に残す）。締めた月は変えられない。
// 見てよい範囲の社員だけ。まとめて何人ものぶんを片づけられる（1 回で 500 日まで）。
func (s *Service) MarkDays(ctx context.Context, vis rbac.Visibility, in MarkInput, actor biz.Actor) (*MarkResult, error) {
	if len(in.Days) == 0 {
		return nil, biz.InvalidField("days", "片づける日を選んでください。")
	}
	if len(in.Days) > 500 {
		return nil, biz.InvalidField("days", "一度に片づけられるのは 500 日までです。")
	}
	if in.Kind != "" && !validMarkKind(in.Kind) {
		return nil, biz.InvalidField("kind", "欠勤・確認済み・代替記録のどれかを選んでください。")
	}
	reason := strings.TrimSpace(in.Reason)
	if reason == "" {
		return nil, biz.InvalidField("reason", "理由を入れてください（あとで確かめられるように記録に残します）。")
	}
	if len([]rune(reason)) > 500 {
		return nil, biz.InvalidField("reason", "理由は 500 文字以内にしてください。")
	}
	out := &MarkResult{Employees: []string{}, Skipped: []SkippedEmployee{}}
	err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		e, err := newEnv(ctx, tx, tx)
		if err != nil {
			return err
		}
		now := timeutil.NowString()
		seen := map[int64]bool{}
		byEmp := map[int64][]string{}
		for _, d := range in.Days {
			if _, ok := parseDate(d.Date); !ok {
				return biz.InvalidField("days", "日付が正しくありません。")
			}
			emp, err := loadEmployee(ctx, tx, d.EmployeeID)
			if err != nil {
				return err
			}
			if !vis.AllowsEmployee(emp.ID, emp.DepartmentID) {
				return rbac.ErrForbidden
			}
			period := e.period(d.Date).Label
			closed, err := e.isClosed(emp.ID, period)
			if err != nil {
				return err
			}
			if closed {
				out.Skipped = append(out.Skipped, SkippedEmployee{Name: emp.Name,
					Reasons: []string{fmt.Sprintf("%s は締めた月のため変えられません。締めを解除してからにしてください。", jpDate(d.Date))}})
				continue
			}
			if in.Kind == "" {
				res, err := tx.ExecContext(ctx,
					`DELETE FROM attendance_day_mark WHERE employee_id = ? AND work_date = ?`, emp.ID, d.Date)
				if err != nil {
					return translateDBError(err)
				}
				if n, _ := res.RowsAffected(); n > 0 {
					out.Cleared++
				}
			} else {
				if _, err := tx.ExecContext(ctx, `
                    INSERT INTO attendance_day_mark (employee_id, work_date, period, kind, reason, created_at, created_by, updated_at, updated_by)
                    VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
                    ON CONFLICT(employee_id, work_date) DO UPDATE SET
                        period = excluded.period, kind = excluded.kind, reason = excluded.reason,
                        updated_at = excluded.updated_at, updated_by = excluded.updated_by, version = version + 1`,
					emp.ID, d.Date, period, in.Kind, reason, now, actor.UserID, now, actor.UserID); err != nil {
					return translateDBError(err)
				}
				out.Marked++
			}
			if !seen[emp.ID] {
				seen[emp.ID] = true
				out.Employees = append(out.Employees, emp.Name)
			}
			byEmp[emp.ID] = append(byEmp[emp.ID], d.Date)
		}
		for _, id := range sortedIDs(byEmp) {
			emp, err := loadEmployee(ctx, tx, id)
			if err != nil {
				return err
			}
			dates := byEmp[id]
			texts := make([]string, len(dates))
			for i, d := range dates {
				texts[i] = jpDate(d)
			}
			what := "未確認の日の印を消しました"
			if in.Kind != "" {
				what = fmt.Sprintf("未確認の日を「%s」にしました", dayMarkLabels[in.Kind])
			}
			if err := audit.Write(ctx, tx, actor.Entry(audit.ActionUpdate, "attendance_day_mark", id,
				fmt.Sprintf("%s さんの %d 日の%s（%s）", emp.Name, len(dates), what, strings.Join(limitList(texts, 8), "、")),
				map[string]any{"employee_id": id, "kind": in.Kind, "reason": reason, "days": dates})); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	switch {
	case out.Marked > 0 && in.Kind != "":
		out.Message = fmt.Sprintf("%d 人・%d 日を「%s」にしました。", len(out.Employees), out.Marked, dayMarkLabels[in.Kind])
	case out.Cleared > 0:
		out.Message = fmt.Sprintf("%d 日の印を消しました（未確認に戻ります）。", out.Cleared)
	default:
		out.Message = "変えた日はありません。"
	}
	if len(out.Skipped) > 0 {
		out.Message += fmt.Sprintf(" %d 件は変えられませんでした（理由を確認してください）。", len(out.Skipped))
	}
	return out, nil
}

// sortedIDs は map の鍵を小さい順に返す（操作履歴の並びを決めるため）。
func sortedIDs(m map[int64][]string) []int64 {
	out := make([]int64, 0, len(m))
	for id := range m {
		out = append(out, id)
	}
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j] < out[j-1]; j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	return out
}
