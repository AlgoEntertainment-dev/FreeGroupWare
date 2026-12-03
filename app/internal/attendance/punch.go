package attendance

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"gyomu/app/internal/biz"
	"gyomu/app/internal/store"
	"gyomu/app/internal/timeutil"
)

// 打刻の種類。
const (
	PunchIn         = "in"
	PunchOut        = "out"
	PunchBreakStart = "break_start"
	PunchBreakEnd   = "break_end"
)

// PunchLabel は打刻の表示名を返す。
func PunchLabel(kind string) string {
	switch kind {
	case PunchIn:
		return "出勤"
	case PunchOut:
		return "退勤"
	case PunchBreakStart:
		return "休憩"
	case PunchBreakEnd:
		return "休憩終わり"
	}
	return kind
}

// openLimit を過ぎても退勤が無い出勤は、日をまたぐ勤務ではなく押し忘れとして扱う。
const openLimit = 24 * time.Hour

// TodayStatus は打刻の画面に出す「いまの状態」。
type TodayStatus struct {
	EmployeeID   int64       `json:"employee_id"`
	EmployeeName string      `json:"employee_name"`
	WorkDate     string      `json:"work_date"`
	WorkDateText string      `json:"work_date_text"`
	State        string      `json:"state"` // before / working / on_break / done
	StateLabel   string      `json:"state_label"`
	ClockIn      string      `json:"clock_in"`
	ClockOut     string      `json:"clock_out"`
	BreakMinutes int         `json:"break_minutes"`
	WorkMinutes  int         `json:"work_minutes"`
	Buttons      []string    `json:"buttons"`
	Stale        *StaleOpen  `json:"stale,omitempty"`
	Now          string      `json:"now"`
	Punches      []PunchView `json:"punches"`
	// GPS は GPS 打刻の説明（会社が有効にしたときだけ Enabled が true）
	GPS GPSNotice `json:"gps"`
	// Inputs は使える打刻の入り口（いまは画面からの打刻だけ）
	Inputs    []PunchInput `json:"inputs"`
	InputNote string       `json:"input_note"`
}

// StaleOpen は退勤の押し忘れ（24 時間より前の出勤で、退勤が無い日）。
type StaleOpen struct {
	WorkDate string `json:"work_date"`
	ClockIn  string `json:"clock_in"`
	Text     string `json:"text"`
}

// PunchView は打刻の記録 1 件の表示。
type PunchView struct {
	Kind  string `json:"kind"`
	Label string `json:"label"`
	Time  string `json:"time"`
}

var stateLabels = map[string]string{
	"before": "出勤前", "working": "勤務中", "on_break": "休憩中", "done": "退勤済み",
}

// currentDay は、出勤していて退勤していない日（24 時間以内の出勤）を返す。
// それより前の出勤で退勤が無い日があれば、押し忘れ（stale）として返す。
func currentDay(ctx context.Context, q store.Queryer, employeeID int64, now time.Time) (*dayRow, *StaleOpen, error) {
	since := timeutil.Format(now.Add(-openLimit))
	cur, err := openDay(ctx, q, employeeID, since, true)
	if err != nil {
		return nil, nil, err
	}
	old, err := openDay(ctx, q, employeeID, since, false)
	if err != nil {
		return nil, nil, err
	}
	var stale *StaleOpen
	if old != nil {
		stale = &StaleOpen{
			WorkDate: old.WorkDate, ClockIn: clockText(old.ClockIn, old.WorkDate),
			Text: fmt.Sprintf("%s の退勤が押されていません（出勤 %s）。", jpDate(old.WorkDate), clockText(old.ClockIn, old.WorkDate)),
		}
	}
	return cur, stale, nil
}

// Today は社員のいまの打刻の状態を返す。
func (s *Service) Today(ctx context.Context, employeeID int64) (*TodayStatus, error) {
	q := s.db.Read()
	emp, err := loadEmployee(ctx, q, employeeID)
	if err != nil {
		return nil, err
	}
	return todayStatus(ctx, q, emp, s.now())
}

func todayStatus(ctx context.Context, q store.Queryer, emp *EmployeeRef, now time.Time) (*TodayStatus, error) {
	st := &TodayStatus{EmployeeID: emp.ID, EmployeeName: emp.Name, Now: timeutil.Format(now),
		Buttons: []string{}, Punches: []PunchView{}, Inputs: PunchInputs(), InputNote: PunchInputNote}
	set, err := loadSettings(ctx, q)
	if err != nil {
		return nil, err
	}
	st.GPS = gpsNotice(set.GPS)
	cur, stale, err := currentDay(ctx, q, emp.ID, now)
	if err != nil {
		return nil, err
	}
	st.Stale = stale
	today := timeutil.DateIn(now, loc)
	if cur == nil {
		if cur, err = loadDay(ctx, q, emp.ID, today); err != nil {
			return nil, err
		}
	}
	st.WorkDate = today
	if cur != nil {
		st.WorkDate = cur.WorkDate
	}
	st.WorkDateText = jpDate(st.WorkDate)

	ps, err := loadPunches(ctx, q, emp.ID, st.WorkDate, st.WorkDate)
	if err != nil {
		return nil, err
	}
	for _, p := range ps[st.WorkDate] {
		st.Punches = append(st.Punches, PunchView{Kind: p.Kind, Label: PunchLabel(p.Kind),
			Time: clockText(timeutil.Format(p.At), st.WorkDate)})
	}
	switch {
	case cur == nil || cur.ClockIn == "":
		st.State = "before"
		st.Buttons = []string{PunchIn}
	case cur.ClockOut == "":
		if _, onBreak := breakIntervals(ps[st.WorkDate], time.Time{}); onBreak {
			st.State = "on_break"
			st.Buttons = []string{PunchBreakEnd, PunchOut}
		} else {
			st.State = "working"
			st.Buttons = []string{PunchBreakStart, PunchOut}
		}
	default:
		st.State = "done"
	}
	st.StateLabel = stateLabels[st.State]
	if cur != nil {
		st.ClockIn = clockText(cur.ClockIn, cur.WorkDate)
		st.ClockOut = clockText(cur.ClockOut, cur.WorkDate)
		st.BreakMinutes = cur.Break
		st.WorkMinutes = cur.Work
	}
	return st, nil
}

// Punch は打刻する（位置情報なし）。
func (s *Service) Punch(ctx context.Context, employeeID int64, kind, requestKey string, actor biz.Actor) (*TodayStatus, error) {
	return s.PunchAt(ctx, employeeID, kind, requestKey, nil, actor)
}

// PunchAt は打刻する。時刻はサーバーの時計で決める。
//
// 同じ request_key の再送（二重クリック・通信の再試行）は、2 回目以降を記録しない。
// gps は打刻した時点の位置（会社が GPS 打刻を有効にしたときだけ使う）。
func (s *Service) PunchAt(ctx context.Context, employeeID int64, kind, requestKey string, gps *GPSInput, actor biz.Actor) (*TodayStatus, error) {
	switch kind {
	case PunchIn, PunchOut, PunchBreakStart, PunchBreakEnd:
	default:
		return nil, biz.InvalidField("kind", "打刻の種類が正しくありません。")
	}
	now := s.now()
	err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		if _, found, err := lookupRequestKey(ctx, tx, requestKey, "attendance_punch", actor.UserID); err != nil || found {
			return err
		}
		if _, err := ensureWorking(ctx, tx, employeeID); err != nil {
			return err
		}
		e, err := newEnv(ctx, tx, tx)
		if err != nil {
			return err
		}
		gpsRec, err := resolveGPS(e.settings.GPS, gps)
		if err != nil {
			return err
		}
		cur, stale, err := currentDay(ctx, tx, employeeID, now)
		if err != nil {
			return err
		}
		today := timeutil.DateIn(now, loc)
		nowText := timeutil.Format(now)

		var target string
		switch kind {
		case PunchIn:
			if cur != nil {
				return biz.State(CodeAlreadyIn,
					fmt.Sprintf("すでに出勤しています（%s %s）。", jpDate(cur.WorkDate), clockText(cur.ClockIn, cur.WorkDate)),
					"仕事を終えるときは「退勤」を押してください。")
			}
			existing, err := loadDay(ctx, tx, employeeID, today)
			if err != nil {
				return err
			}
			if existing != nil && existing.ClockIn != "" {
				return biz.State(CodeAlreadyOut, "今日はすでに退勤しています。",
					"打刻を直す必要があるときは「修正を申請」から申請してください。")
			}
			target = today
			if existing == nil {
				if err := insertDay(ctx, tx, employeeID, today, e.period(today).Label, nowText, "", nil, "punch", actor.UserID); err != nil {
					return err
				}
			} else if _, err := tx.ExecContext(ctx, `
                UPDATE attendance_day SET clock_in = ?, updated_at = ?, updated_by = ?, version = version + 1
                WHERE id = ?`, nowText, nowText, actor.UserID, existing.ID); err != nil {
				return translateDBError(err)
			}

		default:
			if cur == nil {
				if stale != nil {
					return biz.State(CodeStaleOpen, stale.Text,
						"「修正を申請」から、その日の退勤の時刻を申請してください。今日の仕事を始めるときは「出勤」を押してください。")
				}
				return biz.State(CodeNotIn, "出勤の打刻がありません。",
					"先に「出勤」を押してください。押し忘れたときは「修正を申請」から申請してください。")
			}
			target = cur.WorkDate
			ps, err := loadPunches(ctx, tx, employeeID, target, target)
			if err != nil {
				return err
			}
			_, onBreak := breakIntervals(ps[target], time.Time{})
			switch kind {
			case PunchBreakStart:
				if onBreak {
					return biz.State(CodeOnBreak, "すでに休憩中です。", "休憩から戻ったら「休憩終わり」を押してください。")
				}
			case PunchBreakEnd:
				if !onBreak {
					return biz.State(CodeNotOnBreak, "休憩の開始が押されていません。", "休憩に入るときに「休憩」を押してください。")
				}
			case PunchOut:
				// 休憩中に退勤したときは、休憩は退勤の時刻で終わったものとして扱う
				if _, err := tx.ExecContext(ctx, `
                    UPDATE attendance_day SET clock_out = ?, updated_at = ?, updated_by = ?, version = version + 1
                    WHERE id = ?`, nowText, nowText, actor.UserID, cur.ID); err != nil {
					return translateDBError(err)
				}
			}
		}

		res, err := tx.ExecContext(ctx, `
            INSERT INTO attendance_punch (employee_id, work_date, kind, punched_at, source, ip, created_by, created_at,
                gps_status, gps_lat, gps_lng, gps_accuracy, gps_at, gps_source)
            VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			employeeID, target, kind, nowText, PunchSourceWeb, actor.IP, actor.UserID, nowText,
			gpsRec.status, gpsRec.lat, gpsRec.lng, gpsRec.accuracy, gpsRec.at, gpsRec.source)
		if err != nil {
			return err
		}
		pid, err := res.LastInsertId()
		if err != nil {
			return err
		}
		// 打刻した日は、いまの設定（勤務の型・シフト）で所定を決め直す
		if err := e.recomputeFrom(employeeID, target, freshOn(target)); err != nil {
			return err
		}
		// 退勤で時間外が決まる。36 協定の時間に近づいた・超えたら知らせる（失敗しても打刻は止めない）
		if kind == PunchOut {
			alertOvertimeInTx(ctx, tx, e.settings, employeeID, e.period(target).Label)
		}
		return saveRequestKey(ctx, tx, requestKey, "attendance_punch", pid, actor.UserID)
	})
	if err != nil {
		return nil, err
	}
	return s.Today(ctx, employeeID)
}
