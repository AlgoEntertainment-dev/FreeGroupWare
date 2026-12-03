package trash

// ごみ箱の**完全削除に承認を通す**（2026-09-24 に持ち主が決めた。マイグレーション 0092）。
//
// なぜ要るか
//   ごみ箱は「誰が・いつ・なぜ消したか」を残し、決めた期間は戻せる。
//   だが完全削除は**戻せない**。会社によっては、消すこと自体にもう 1 人の目を通したい。
//
// どう動くか
//   1. 承認が有効な会社で完全削除を指示すると、**その場で消さず**、申請を作る
//   2. 承認が下りたら、申請が「承認された」になる（**まだ消さない**）
//   3. 承認された申請を拾って、いままでと同じ StartPurge で消す
//   4. 差し戻し・却下・取り下げでは**消さない**
//
// なぜ承認が下りたその場で消さないか
//   完全削除は「DB を 1 件ずつ 1 つの取引で消し、**ファイルは取引のあとに**消す」作り
//  。承認の取引の中でファイルを消すと、承認が巻き戻ってもファイルは
//   戻らない。だから承認の取引では印を付けるだけにして、消すのは取引の外で行う。
//
// **毎日の自動の片付け（RunAuto）は、この承認の対象にしない。**
//   戻せる期限を過ぎたものを決まりどおり消す処理で、人がその場で決めた操作ではない。
//   ここを承認の対象にすると、承認する人がいない夜間に片付けが止まり、
//   期限を過ぎたものが溜まり続ける。

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"gyomu/app/internal/approval"
	"gyomu/app/internal/audit"
	"gyomu/app/internal/biz"
	"gyomu/app/internal/store"
	"gyomu/app/internal/timeutil"
)

// TargetPurge は、共通承認での対象の種類（approval_target_type.code）。
const TargetPurge = "trash_purge"

// 申請の状態。
const (
	PurgeReqDraft     = "draft"
	PurgeReqPending   = "pending"
	PurgeReqApproved  = "approved"
	PurgeReqPurging   = "purging"
	PurgeReqPurged    = "purged"
	PurgeReqReturned  = "returned"
	PurgeReqRejected  = "rejected"
	PurgeReqWithdrawn = "withdrawn"
	PurgeReqFailed    = "failed"
)

// MaxPurgeReasonRunes は、申請の理由の長さの上限（文字）。
const MaxPurgeReasonRunes = 400

// PurgeRequest は、完全削除の申請 1 件。
type PurgeRequest struct {
	ID          int64  `json:"id"`
	Status      string `json:"status"`
	StatusLabel string `json:"status_label"`
	JobID       string `json:"job_id,omitempty"`
	RequestedBy int64  `json:"requested_by"`
	Reason      string `json:"reason"`
	ItemCount   int    `json:"item_count"`
	CreatedAt   string `json:"created_at"`
	ApprovedAt  string `json:"approved_at,omitempty"`
	PurgedAt    string `json:"purged_at,omitempty"`
	Error       string `json:"error,omitempty"`
	// Items は、申請に入っているごみ箱の番号
	Items []int64 `json:"items,omitempty"`
}

// PurgeStatusLabel は、申請の状態を画面の言葉にする。
func PurgeStatusLabel(status string) string {
	switch status {
	case PurgeReqDraft:
		return "申請の前"
	case PurgeReqPending:
		return "承認待ち"
	case PurgeReqApproved:
		return "承認済み（もうすぐ消します）"
	case PurgeReqPurging:
		return "消しています"
	case PurgeReqPurged:
		return "消しました"
	case PurgeReqReturned:
		return "差し戻されました"
	case PurgeReqRejected:
		return "却下されました"
	case PurgeReqWithdrawn:
		return "取り下げました"
	case PurgeReqFailed:
		return "消せませんでした"
	}
	return status
}

// PurgeApprovalRequired は、この会社で完全削除に承認が要るか。
//
// 対象の種類が登録されていない（前の版の DB）ときは、**要らない**として扱う。
func (e *Engine) PurgeApprovalRequired(ctx context.Context, ap *approval.Engine) (bool, error) {
	if ap == nil {
		return false, nil
	}
	req, err := ap.IsRequired(ctx, TargetPurge)
	if errors.Is(err, approval.ErrNotApprovable) {
		return false, nil
	}
	return req, err
}

// RequestPurge は、完全削除の**申請**を作る（**まだ何も消さない**）。
//
// 申請を作るのと、承認を出すのを 1 つの取引にする
// （途中で失敗したら、申請の記録も残らない）。
func (e *Engine) RequestPurge(ctx context.Context, ap *approval.Engine, ids []int64, reason string, actor biz.Actor) (*PurgeRequest, error) {
	if ap == nil {
		return nil, biz.State("approval_unavailable", "承認の仕組みを使えません。", "管理者にお知らせください。")
	}
	ids = uniqueIDs(ids)
	if len(ids) == 0 {
		return nil, biz.InvalidField("ids", "完全に削除するものを選んでください。")
	}
	if len(ids) > 1000 {
		return nil, biz.InvalidField("ids", "1 回に申請できるのは 1,000 件までです。")
	}
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return nil, biz.InvalidField("reason", "完全に削除する理由を書いてください。承認する方が読みます。")
	}
	if len([]rune(reason)) > MaxPurgeReasonRunes {
		return nil, biz.InvalidField("reason",
			fmt.Sprintf("理由は %d 文字までにしてください。", MaxPurgeReasonRunes))
	}

	var out *PurgeRequest
	err := e.db.Tx(ctx, func(tx *sql.Tx) error {
		// 1) 消せる状態のものだけを受け付ける
		type row struct {
			id           int64
			kind, label  string
			state        string
			alreadyInReq int64
		}
		var rows []row
		var bad, busy []string
		for _, id := range ids {
			var r row
			r.id = id
			err := tx.QueryRowContext(ctx,
				`SELECT kind, label, state FROM trash_item WHERE id = ?`, id).
				Scan(&r.kind, &r.label, &r.state)
			if errors.Is(err, sql.ErrNoRows) {
				bad = append(bad, fmt.Sprintf("番号 %d", id))
				continue
			}
			if err != nil {
				return err
			}
			if r.state != StateTrashed {
				bad = append(bad, r.label)
				continue
			}
			// **同じものを 2 つの申請に入れない**
			err = tx.QueryRowContext(ctx,
				`SELECT r.id FROM trash_purge_request_item i
				   JOIN trash_purge_request r ON r.id = i.request_id
				  WHERE i.trash_item_id = ? AND r.status IN (?,?,?,?)
				  LIMIT 1`,
				id, PurgeReqDraft, PurgeReqPending, PurgeReqApproved, PurgeReqPurging).
				Scan(&r.alreadyInReq)
			switch {
			case err == nil:
				busy = append(busy, r.label)
				continue
			case !errors.Is(err, sql.ErrNoRows):
				return err
			}
			rows = append(rows, r)
		}
		if len(busy) > 0 {
			return biz.State("purge_already_requested",
				"すでに完全削除を申請しているものがあります: "+joinLabels(busy),
				"承認の画面で、その申請の結果をお待ちください。")
		}
		if len(bad) > 0 {
			return biz.State("purge_not_trashed",
				"ごみ箱にないものが含まれています: "+joinLabels(bad),
				"画面を読み込み直して、もう一度選んでください。")
		}
		if len(rows) == 0 {
			return biz.InvalidField("ids", "完全に削除するものを選んでください。")
		}

		// 2) 申請の記録を作る
		now := timeutil.NowString()
		res, err := tx.ExecContext(ctx,
			`INSERT INTO trash_purge_request (status, requested_by, reason, item_count, created_at, updated_at)
			 VALUES (?,?,?,?,?,?)`,
			PurgeReqDraft, actor.UserID, reason, len(rows), now, now)
		if err != nil {
			return err
		}
		reqID, err := res.LastInsertId()
		if err != nil {
			return err
		}
		for _, r := range rows {
			if _, err := tx.ExecContext(ctx,
				`INSERT INTO trash_purge_request_item (request_id, trash_item_id, kind, label)
				 VALUES (?,?,?,?)`, reqID, r.id, r.kind, r.label); err != nil {
				return err
			}
		}

		// 3) 承認を出す（**同じ取引の中で**。OnSubmitted が pending にする）
		title := purgeTitle(rows[0].label, len(rows))
		if _, err := ap.SubmitInTx(ctx, tx, approval.SubmitInput{
			TargetType: TargetPurge, TargetID: reqID, Title: title,
			RequesterUserID: actor.UserID, Comment: reason,
			IP: actor.IP, UserAgent: actor.UserAgent, RequestID: actor.RequestID,
		}); err != nil {
			return err
		}

		uid := actor.UserID
		if err := audit.Write(ctx, tx, audit.Entry{
			ActorUserID: &uid, Action: audit.ActionCreate,
			TargetType: "trash_purge_request", TargetID: &reqID,
			Summary: fmt.Sprintf("完全削除の承認を申請しました（%d 件）", len(rows)),
			Detail:  map[string]any{"item_count": len(rows), "reason": reason},
		}); err != nil {
			return err
		}
		out, err = purgeRequestTx(ctx, tx, reqID)
		return err
	})
	return out, err
}

func purgeTitle(first string, n int) string {
	if n == 1 {
		return "完全削除: " + clipLabel(first)
	}
	return fmt.Sprintf("完全削除: %s ほか %d 件", clipLabel(first), n-1)
}

func clipLabel(s string) string {
	r := []rune(strings.TrimSpace(s))
	if len(r) > 40 {
		return string(r[:40]) + "…"
	}
	if len(r) == 0 {
		return "（名前なし）"
	}
	return string(r)
}

func joinLabels(v []string) string {
	const max = 5
	if len(v) > max {
		return strings.Join(v[:max], "・") + fmt.Sprintf("… ほか %d 件", len(v)-max)
	}
	return strings.Join(v, "・")
}

// PurgeRequestOf は、申請 1 件を返す。
func (e *Engine) PurgeRequestOf(ctx context.Context, id int64) (*PurgeRequest, error) {
	return purgeRequestQ(ctx, e.db.Read(), id)
}

// PendingPurgeRequests は、ごみ箱の番号 → その番号を含む「まだ決まっていない申請」。
//
// ごみ箱の一覧に「承認待ち」と出すために使う。
func (e *Engine) PendingPurgeRequests(ctx context.Context, ids []int64) (map[int64]*PurgeRequest, error) {
	out := map[int64]*PurgeRequest{}
	if len(ids) == 0 {
		return out, nil
	}
	ph := strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")
	args := make([]any, 0, len(ids)+4)
	for _, id := range ids {
		args = append(args, id)
	}
	args = append(args, PurgeReqDraft, PurgeReqPending, PurgeReqApproved, PurgeReqPurging)
	rows, err := e.db.Read().QueryContext(ctx,
		`SELECT i.trash_item_id, r.id, r.status, r.job_id, r.requested_by, r.reason,
		        r.item_count, r.created_at, COALESCE(r.approved_at,''), COALESCE(r.purged_at,''), r.error
		   FROM trash_purge_request_item i
		   JOIN trash_purge_request r ON r.id = i.request_id
		  WHERE i.trash_item_id IN (`+ph+`) AND r.status IN (?,?,?,?)`, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var itemID int64
		var r PurgeRequest
		if err := rows.Scan(&itemID, &r.ID, &r.Status, &r.JobID, &r.RequestedBy, &r.Reason,
			&r.ItemCount, &r.CreatedAt, &r.ApprovedAt, &r.PurgedAt, &r.Error); err != nil {
			return nil, err
		}
		r.StatusLabel = PurgeStatusLabel(r.Status)
		c := r
		out[itemID] = &c
	}
	return out, rows.Err()
}

func purgeRequestQ(ctx context.Context, q store.Queryer, id int64) (*PurgeRequest, error) {
	var r PurgeRequest
	err := q.QueryRowContext(ctx,
		`SELECT id, status, job_id, requested_by, reason, item_count, created_at,
		        COALESCE(approved_at,''), COALESCE(purged_at,''), error
		   FROM trash_purge_request WHERE id = ?`, id).
		Scan(&r.ID, &r.Status, &r.JobID, &r.RequestedBy, &r.Reason, &r.ItemCount,
			&r.CreatedAt, &r.ApprovedAt, &r.PurgedAt, &r.Error)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, biz.State("purge_request_not_found", "完全削除の申請が見つかりません。",
			"画面を読み込み直してください。")
	}
	if err != nil {
		return nil, err
	}
	r.StatusLabel = PurgeStatusLabel(r.Status)
	r.Items, err = idList(ctx, q, `SELECT trash_item_id FROM trash_purge_request_item WHERE request_id = ? ORDER BY trash_item_id`, id)
	if err != nil {
		return nil, err
	}
	return &r, nil
}

func purgeRequestTx(ctx context.Context, tx *sql.Tx, id int64) (*PurgeRequest, error) {
	return purgeRequestQ(ctx, tx, id)
}

// --- 承認の受け口 -----------------------------------------------------------

// purgeHookOnce は、受け口を 1 回だけ登録するための印（NewEngine から）。
var purgeHookOnce sync.Once

// RegisterPurgeApprovalHook は、完全削除の承認の受け口を登録する。
//
// **承認が下りても、この中では消さない。**印を付けるだけにして、消すのは
// 取引の外（RunApprovedPurges）で行う。理由はこの file の先頭に書いた。
func RegisterPurgeApprovalHook() {
	approval.RegisterHook(TargetPurge, approval.Hook{
		OnSubmitted: func(ctx context.Context, tx *sql.Tx, req *approval.Request) error {
			return setPurgeStatus(ctx, tx, req.TargetID, []string{PurgeReqDraft, PurgeReqReturned}, PurgeReqPending, "")
		},
		OnApproved: func(ctx context.Context, tx *sql.Tx, req *approval.Request) error {
			now := timeutil.NowString()
			if _, err := tx.ExecContext(ctx,
				`UPDATE trash_purge_request SET approved_at = ? WHERE id = ? AND approved_at IS NULL`,
				now, req.TargetID); err != nil {
				return err
			}
			return setPurgeStatus(ctx, tx, req.TargetID, []string{PurgeReqPending}, PurgeReqApproved, "")
		},
		OnReturned: func(ctx context.Context, tx *sql.Tx, req *approval.Request) error {
			return setPurgeStatus(ctx, tx, req.TargetID, []string{PurgeReqPending}, PurgeReqReturned, "")
		},
		OnRejected: func(ctx context.Context, tx *sql.Tx, req *approval.Request) error {
			return setPurgeStatus(ctx, tx, req.TargetID, []string{PurgeReqPending}, PurgeReqRejected, "")
		},
		OnWithdrawn: func(ctx context.Context, tx *sql.Tx, req *approval.Request) error {
			return setPurgeStatus(ctx, tx, req.TargetID,
				[]string{PurgeReqDraft, PurgeReqPending, PurgeReqReturned}, PurgeReqWithdrawn, "")
		},
	})
}

// setPurgeStatus は、決まった状態からだけ次へ動かす（**順番を飛ばさない**）。
func setPurgeStatus(ctx context.Context, tx *sql.Tx, id int64, from []string, to, errText string) error {
	ph := strings.TrimSuffix(strings.Repeat("?,", len(from)), ",")
	args := []any{to, errText, timeutil.NowString(), id}
	for _, f := range from {
		args = append(args, f)
	}
	res, err := tx.ExecContext(ctx,
		`UPDATE trash_purge_request SET status = ?, error = ?, updated_at = ?, version = version + 1
		  WHERE id = ? AND status IN (`+ph+`)`, args...)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		var cur string
		_ = tx.QueryRowContext(ctx, `SELECT status FROM trash_purge_request WHERE id = ?`, id).Scan(&cur)
		if cur == to {
			return nil // すでにそうなっている（同じ知らせが二度来た）
		}
		return biz.State("purge_request_state",
			fmt.Sprintf("完全削除の申請の状態が変わっています（いま %s）。", PurgeStatusLabel(cur)),
			"画面を読み込み直してください。")
	}
	return nil
}

// --- 承認が下りたものを消す -------------------------------------------------

// RunApprovedPurges は、**承認が下りた申請**を拾って、実際に消す。
//
// 承認の取引の外で動かす（ファイルを消すのは取引のあと、という決まりのため）。
// 承認の直後と、毎日の片付けのときに呼ぶ。**途中で止まっても、次に続きから**。
func (e *Engine) RunApprovedPurges(ctx context.Context, actor biz.Actor) (int, error) {
	rows, err := e.db.Read().QueryContext(ctx,
		`SELECT id, job_id FROM trash_purge_request WHERE status IN (?,?) ORDER BY id`,
		PurgeReqApproved, PurgeReqPurging)
	if err != nil {
		return 0, err
	}
	type pending struct {
		id    int64
		jobID string
	}
	var list []pending
	for rows.Next() {
		var p pending
		if err := rows.Scan(&p.id, &p.jobID); err != nil {
			_ = rows.Close()
			return 0, err
		}
		list = append(list, p)
	}
	_ = rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}

	done := 0
	for _, p := range list {
		if err := e.runApprovedPurge(ctx, p.id, p.jobID, actor); err != nil {
			// **失敗を黙って飲み込まない。**理由を残して、次の申請へ進む
			_ = e.db.Tx(ctx, func(tx *sql.Tx) error {
				return setPurgeStatus(ctx, tx, p.id,
					[]string{PurgeReqApproved, PurgeReqPurging}, PurgeReqFailed, clipErr(err))
			})
			continue
		}
		done++
	}
	return done, nil
}

func (e *Engine) runApprovedPurge(ctx context.Context, reqID int64, jobID string, actor biz.Actor) error {
	req, err := e.PurgeRequestOf(ctx, reqID)
	if err != nil {
		return err
	}
	if jobID == "" {
		// 処理の番号は、**申請の番号から決める**（同じ申請で二重に走らせない）
		jobID = fmt.Sprintf("approved-purge-%08d", reqID)
		if err := e.db.Tx(ctx, func(tx *sql.Tx) error {
			if _, err := tx.ExecContext(ctx,
				`UPDATE trash_purge_request SET job_id = ?, updated_at = ? WHERE id = ? AND job_id = ''`,
				jobID, timeutil.NowString(), reqID); err != nil {
				return err
			}
			return setPurgeStatus(ctx, tx, reqID, []string{PurgeReqApproved}, PurgeReqPurging, "")
		}); err != nil {
			return err
		}
	}
	job, err := e.startApprovedPurge(ctx, jobID, req.Items, actor)
	if err != nil {
		return err
	}
	// 終わるまで待つ（呼ぶ側が「消えたか」を返せるように）
	e.Wait()
	if job, err = e.Job(ctx, jobID); err != nil {
		return err
	}
	status, errText := PurgeReqPurged, ""
	if job.State == "failed" {
		status, errText = PurgeReqFailed, clipText(job.Message)
	}
	return e.db.Tx(ctx, func(tx *sql.Tx) error {
		if status == PurgeReqPurged {
			if _, err := tx.ExecContext(ctx,
				`UPDATE trash_purge_request SET purged_at = ? WHERE id = ? AND purged_at IS NULL`,
				timeutil.NowString(), reqID); err != nil {
				return err
			}
		}
		if err := setPurgeStatus(ctx, tx, reqID, []string{PurgeReqPurging}, status, errText); err != nil {
			return err
		}
		uid := actor.UserID
		id := reqID
		return audit.Write(ctx, tx, audit.Entry{
			ActorUserID: &uid, Action: audit.ActionDelete,
			TargetType: "trash_purge_request", TargetID: &id,
			Summary: fmt.Sprintf("承認が下りたので、%d 件を完全に削除しました", req.ItemCount),
			Detail:  map[string]any{"job_id": jobID, "state": job.State},
		})
	})
}

// startApprovedPurge は、承認が下りたあとの完全削除を始める。
//
// 画面から来たときと**同じ道**（StartPurge）を通す。番号だけ、申請から決めたものを使う。
func (e *Engine) startApprovedPurge(ctx context.Context, jobID string, ids []int64, actor biz.Actor) (*Job, error) {
	return e.StartPurge(ctx, jobID, ids, actor)
}

func clipErr(err error) string { return clipText(err.Error()) }

func clipText(s string) string {
	r := []rune(strings.TrimSpace(s))
	if len(r) > 400 {
		return string(r[:400])
	}
	return string(r)
}

// --- 期限が近いものの知らせ -------------------------------------------------

// ExpiringSoon は、**戻せる期限がもうすぐ切れる**ごみ箱の件数。
//
// 毎日の片付けは承認を通さないので、「知らないうちに消えていた」を減らすために、
// 管理者が見られるようにする。
func (e *Engine) ExpiringSoon(ctx context.Context, within time.Duration) (int, error) {
	until := timeutil.Now().UTC().Add(within).Format(time.RFC3339)
	var n int
	err := e.db.Read().QueryRowContext(ctx,
		`SELECT COUNT(*) FROM trash_item WHERE state = ? AND restore_until <= ?`,
		StateTrashed, until).Scan(&n)
	return n, err
}
