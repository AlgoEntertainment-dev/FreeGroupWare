package integrations

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"

	"gyomu/app/internal/attendance"
	"gyomu/app/internal/audit"
	"gyomu/app/internal/biz"
	"gyomu/app/internal/rbac"
	"gyomu/app/internal/store"
)

// ---------------------------------------------------------------------------
// 相手のサービスへ送る（利用者の依頼 §13・§15）
// ---------------------------------------------------------------------------
//
//   - 送るのは、締めた月の勤怠と、承認した仕訳だけ
//   - 送る前に必ず中身を見せる（SendPreview）
//   - 1 回の送信に冪等の鍵を付け、同じ鍵の送信は 1 回だけ（二重送信を防ぐ。DB の一意の索引でも止める）
//   - 1 件ずつの結果を残す（部分失敗）。送り直せる失敗（429・5xx・つながらない）だけ再試行できる
//   - 相手側の ID を保存する。相手側で変わっていたら、**黙って上書きしない**で知らせる

// SendItem は、送る 1 件。
type SendItem struct {
	ID         int64  `json:"id"`
	TargetKind string `json:"target_kind"`
	TargetID   int64  `json:"target_id"`
	Label      string `json:"label"`
	Status     string `json:"status"`
	RemoteID   string `json:"remote_id"`
	HTTPStatus int    `json:"http_status"`
	ErrorCode  string `json:"error_code"`
	ErrorText  string `json:"error_text"`
	Attempt    int    `json:"attempt"`
	SentAt     string `json:"sent_at"`
	// Retryable は、時間を置いて送り直せる失敗か
	Retryable bool `json:"retryable"`
	// RetryAfterSeconds は、送り直すまでに置いてほしい時間（秒）
	RetryAfterSeconds int `json:"retry_after_seconds"`
}

// SendBatch は 1 回の送信。
type SendBatch struct {
	ID           int64      `json:"id"`
	ConnectionID int64      `json:"connection_id"`
	Provider     string     `json:"provider"`
	ProviderName string     `json:"provider_name"`
	Kind         string     `json:"kind"`
	Period       string     `json:"period"`
	Status       string     `json:"status"`
	StatusLabel  string     `json:"status_label"`
	TotalCount   int        `json:"total_count"`
	OKCount      int        `json:"ok_count"`
	NGCount      int        `json:"ng_count"`
	Attempt      int        `json:"attempt"`
	StartedAt    string     `json:"started_at"`
	FinishedAt   string     `json:"finished_at"`
	Message      string     `json:"message"`
	Mock         bool       `json:"mock"`
	Note         string     `json:"note"`
	CreatedAt    string     `json:"created_at"`
	CreatedBy    string     `json:"created_by"`
	Items        []SendItem `json:"items"`
}

var batchStatusLabels = map[string]string{
	"preview": "送信前の確認", "sending": "送信中", "done": "送信しました", "partial": "一部が失敗しました",
	"failed": "失敗しました", "cancelled": "取り消しました",
}

// SendPreviewRow は、送る前の確認の 1 行。
type SendPreviewRow struct {
	TargetKind string `json:"target_kind"`
	TargetID   int64  `json:"target_id"`
	Label      string `json:"label"`
	Detail     string `json:"detail"`
	Sendable   bool   `json:"sendable"`
	Reason     string `json:"reason"`
	// AlreadySent は、前に送って相手側の ID を持っているか
	AlreadySent bool   `json:"already_sent"`
	RemoteID    string `json:"remote_id"`
}

// SendPreview は送る前の確認。
type SendPreview struct {
	Connection *Connection      `json:"connection"`
	Kind       string           `json:"kind"`
	Period     string           `json:"period"`
	Rows       []SendPreviewRow `json:"rows"`
	Sendable   int              `json:"sendable"`
	Blocked    int              `json:"blocked"`
	Warnings   []string         `json:"warnings"`
	// IdempotencyKey は、この中身を送るときの鍵（そのまま SendInput に入れる）
	IdempotencyKey string `json:"idempotency_key"`
	Notice         string `json:"notice"`
}

// SendInput は送信の指定。
type SendInput struct {
	ConnectionID   int64   `json:"connection_id"`
	Kind           string  `json:"kind"`
	Period         string  `json:"period"`
	EmployeeIDs    []int64 `json:"employee_ids"`
	EntryIDs       []int64 `json:"entry_ids"`
	IdempotencyKey string  `json:"idempotency_key"`
	Note           string  `json:"note"`
}

// PreviewSend は、送る前の確認を作る（保存しない）。
func (s *Service) PreviewSend(ctx context.Context, vis rbac.Visibility, in SendInput) (*SendPreview, error) {
	c, err := s.ConnectionByID(ctx, in.ConnectionID)
	if err != nil {
		return nil, err
	}
	pv := &SendPreview{Connection: c, Kind: in.Kind, Period: in.Period, Rows: []SendPreviewRow{},
		Warnings: []string{}, Notice: c.Notice}
	if c.Status != "connected" {
		pv.Warnings = append(pv.Warnings, "まだ相手のサービスとつながっていません。「連携を始める」から認可をしてください。")
	}
	var parts []string
	switch in.Kind {
	case "payroll":
		rows, err := s.payrollSendRows(ctx, vis, c, in)
		if err != nil {
			return nil, err
		}
		pv.Rows = rows
	case "journal":
		rows, err := s.journalSendRows(ctx, in)
		if err != nil {
			return nil, err
		}
		pv.Rows = rows
	default:
		return nil, biz.InvalidField("kind", "送るものは「勤怠」か「仕訳」から選んでください。")
	}
	for _, r := range pv.Rows {
		if r.Sendable {
			pv.Sendable++
			parts = append(parts, fmt.Sprintf("%s:%d", r.TargetKind, r.TargetID))
		} else {
			pv.Blocked++
		}
	}
	h := sha256.Sum256([]byte(fmt.Sprintf("%d|%s|%s|%s", c.ID, in.Kind, in.Period, strings.Join(parts, ","))))
	pv.IdempotencyKey = hex.EncodeToString(h[:16])
	if pv.Sendable == 0 {
		pv.Warnings = append(pv.Warnings, "送れるものがありません。")
	}
	// 同じ鍵ですでに送っていないか
	var prev int64
	err = s.db.Read().QueryRowContext(ctx,
		`SELECT id FROM integration_batch WHERE connection_id = ? AND idempotency_key = ?`,
		c.ID, pv.IdempotencyKey).Scan(&prev)
	if err == nil {
		pv.Warnings = append(pv.Warnings,
			fmt.Sprintf("同じ中身の送信（No.%d）がすでにあります。もう一度送っても、二重には登録しません。", prev))
	} else if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	return pv, nil
}

func (s *Service) payrollSendRows(ctx context.Context, vis rbac.Visibility, c *Connection, in SendInput) ([]SendPreviewRow, error) {
	ex, err := s.att.PayrollMonths(ctx, vis, in.Period, in.EmployeeIDs)
	if err != nil {
		return nil, err
	}
	maps, err := s.employeeRemoteIDs(ctx, c.ID)
	if err != nil {
		return nil, err
	}
	out := []SendPreviewRow{}
	for i := range ex.Rows {
		m := &ex.Rows[i]
		row := SendPreviewRow{TargetKind: "employee", TargetID: m.Employee.ID,
			Label:  fmt.Sprintf("%s（%s）", m.Employee.Name, m.Employee.EmployeeNo),
			Detail: fmt.Sprintf("実労働 %s・時間外 %s", FormatMinutes(m.WorkMinutes, TimeHHMM, 2), FormatMinutes(m.OverMinutes, TimeHHMM, 2))}
		switch {
		case !m.Exportable:
			row.Reason = m.Reason
		case maps[m.Employee.ID] == "":
			row.Reason = "相手側の従業員 ID が決まっていません。社員コードの対応付けをしてください。"
		default:
			row.Sendable = true
		}
		out = append(out, row)
	}
	return out, nil
}

func (s *Service) journalSendRows(ctx context.Context, in SendInput) ([]SendPreviewRow, error) {
	entries, err := s.Journals(ctx, JournalFilter{Limit: 1000})
	if err != nil {
		return nil, err
	}
	want := map[int64]bool{}
	for _, id := range in.EntryIDs {
		want[id] = true
	}
	out := []SendPreviewRow{}
	for _, e := range entries {
		if len(want) > 0 && !want[e.ID] {
			continue
		}
		if len(want) == 0 && e.Status != "approved" {
			continue
		}
		row := SendPreviewRow{TargetKind: "journal", TargetID: e.ID,
			Label:    fmt.Sprintf("%s %s", e.SourceLabel, e.SourceNo),
			Detail:   fmt.Sprintf("%s・%d 円", e.EntryDate, e.Total),
			RemoteID: e.RemoteID, AlreadySent: e.RemoteID != ""}
		switch {
		case e.Unmapped:
			row.Reason = "対応表に無い区分があります。勘定科目と税区分を決めてください。"
		case e.Status == "sent":
			row.Reason = "すでに送っています（二重計上を防ぐため送りません）。"
		case e.Status == "cancelled":
			row.Reason = "取り消した仕訳です。"
		case e.Status != "approved":
			row.Reason = "まだ承認していません。"
		case !e.Balanced:
			row.Reason = "借方と貸方の合計が合いません。"
		case e.RemoteChanged:
			row.Reason = "相手側でこの仕訳が変わっています。上書きせずに、内容を確かめてください。"
		default:
			row.Sendable = true
		}
		out = append(out, row)
	}
	return out, nil
}

func (s *Service) employeeRemoteIDs(ctx context.Context, connectionID int64) (map[int64]string, error) {
	rows, err := s.db.Read().QueryContext(ctx,
		`SELECT employee_id, remote_id FROM integration_employee_map WHERE connection_id = ? AND remote_id <> ''`,
		connectionID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := map[int64]string{}
	for rows.Next() {
		var id int64
		var remote string
		if err := rows.Scan(&id, &remote); err != nil {
			return nil, err
		}
		out[id] = remote
	}
	return out, rows.Err()
}

// Send は、確認した中身を相手のサービスへ送る。
//
// 同じ冪等の鍵の送信がすでにあれば、送らずにその結果を返す（押し直し・再読み込みで二重に送らない）。
func (s *Service) Send(ctx context.Context, vis rbac.Visibility, in SendInput, actor biz.Actor) (*SendBatch, error) {
	pv, err := s.PreviewSend(ctx, vis, in)
	if err != nil {
		return nil, err
	}
	c := pv.Connection
	if c.Status != "connected" {
		return nil, biz.State("integration_not_connected",
			"まだ相手のサービスとつながっていません。", "「連携を始める」から認可をしてください。")
	}
	key := strings.TrimSpace(in.IdempotencyKey)
	if key == "" {
		key = pv.IdempotencyKey
	}
	if key != pv.IdempotencyKey {
		return nil, biz.State("integration_preview_stale",
			"確認した内容と、いま送ろうとしている内容が違います。",
			"画面を読み込み直して、もう一度確かめてから送ってください。")
	}
	if pv.Sendable == 0 {
		return nil, biz.State("integration_nothing_to_send",
			"送れるものがありません。", "送れない理由を確かめてください。")
	}
	// すでに同じ鍵で送っていれば、その結果を返す
	var existing int64
	err = s.db.Read().QueryRowContext(ctx,
		`SELECT id FROM integration_batch WHERE connection_id = ? AND idempotency_key = ?`, c.ID, key).Scan(&existing)
	if err == nil {
		return s.BatchByID(ctx, existing)
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}

	now := s.now()
	var batchID int64
	err = s.db.Tx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `
            INSERT INTO integration_batch
                (connection_id, kind, period, idempotency_key, status, total_count, mock, note, created_at, created_by)
            VALUES (?,?,?,?,'sending',?,?,?,?,?)`,
			c.ID, in.Kind, in.Period, key, pv.Sendable, boolInt(s.http != nil), strings.TrimSpace(in.Note),
			now, actor.UserID)
		if err != nil {
			if strings.Contains(err.Error(), "UNIQUE") {
				return biz.State("integration_already_sent",
					"同じ内容の送信がすでにあります。", "送信の履歴を確かめてください。")
			}
			return err
		}
		if batchID, err = res.LastInsertId(); err != nil {
			return err
		}
		for _, r := range pv.Rows {
			status := "skipped"
			if r.Sendable {
				status = "pending"
			}
			if _, err := tx.ExecContext(ctx, `
                INSERT INTO integration_batch_item (batch_id, target_kind, target_id, label, status, error_text)
                VALUES (?,?,?,?,?,?)`, batchID, r.TargetKind, r.TargetID, r.Label, status, r.Reason); err != nil {
				return err
			}
		}
		return audit.Write(ctx, tx, actor.Entry(audit.ActionCreate, "integration_batch", batchID,
			fmt.Sprintf("%s へ%sを送ります（%d 件）", c.ProviderName, sendKindLabel(in.Kind), pv.Sendable),
			map[string]any{"provider": c.Provider, "kind": in.Kind, "period": in.Period}))
	})
	if err != nil {
		return nil, err
	}
	return s.runBatch(ctx, vis, batchID, actor)
}

func sendKindLabel(kind string) string {
	if kind == "payroll" {
		return "勤怠"
	}
	return "仕訳"
}

// RetryBatch は、送り直せる失敗だけをもう一度送る。
func (s *Service) RetryBatch(ctx context.Context, vis rbac.Visibility, batchID int64, actor biz.Actor) (*SendBatch, error) {
	b, err := s.BatchByID(ctx, batchID)
	if err != nil {
		return nil, err
	}
	if b.Status == "cancelled" {
		return nil, biz.State("integration_batch_cancelled",
			"この送信は取り消されています。", "新しく送り直してください。")
	}
	retryable := 0
	for _, it := range b.Items {
		if it.Status == "failed" && it.Retryable {
			retryable++
		}
	}
	if retryable == 0 {
		return nil, biz.State("integration_nothing_to_retry",
			"送り直せる失敗がありません。",
			"失敗の理由を直してから、新しく送り直してください（相手の決まりに合わない内容は、送り直しても通りません）。")
	}
	if _, err := s.db.Write().ExecContext(ctx, `
        UPDATE integration_batch_item SET status = 'pending' WHERE batch_id = ? AND status = 'failed'
          AND error_code IN ('rate_limited','server_error','network')`, batchID); err != nil {
		return nil, err
	}
	if _, err := s.db.Write().ExecContext(ctx,
		`UPDATE integration_batch SET status = 'sending', attempt = attempt + 1, version = version + 1 WHERE id = ?`,
		batchID); err != nil {
		return nil, err
	}
	return s.runBatch(ctx, vis, batchID, actor)
}

// CancelBatch は送信を取り消す（まだ送っていない分だけ。送った分は相手に残る）。
func (s *Service) CancelBatch(ctx context.Context, batchID int64, reason string, actor biz.Actor) error {
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return biz.InvalidField("reason", "取り消す理由を入れてください。")
	}
	return s.db.Tx(ctx, func(tx *sql.Tx) error {
		var ok int
		if err := tx.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM integration_batch_item WHERE batch_id = ? AND status = 'ok'`, batchID).Scan(&ok); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx,
			`UPDATE integration_batch_item SET status = 'cancelled' WHERE batch_id = ? AND status IN ('pending','failed')`,
			batchID); err != nil {
			return err
		}
		msg := "取り消しました。"
		if ok > 0 {
			msg = fmt.Sprintf("取り消しました。すでに送った %d 件は相手のサービスに残っています（相手側で取り消すか、訂正を送ってください）。", ok)
		}
		if _, err := tx.ExecContext(ctx, `
            UPDATE integration_batch SET status = 'cancelled', message = ?, finished_at = ?, version = version + 1
            WHERE id = ?`, msg, s.now(), batchID); err != nil {
			return err
		}
		return audit.Write(ctx, tx, actor.Entry(audit.ActionUpdate, "integration_batch", batchID,
			fmt.Sprintf("連携の送信を取り消しました（送信済み %d 件は相手に残ります）", ok),
			map[string]any{"reason": reason}))
	})
}

// runBatch は、未送信の 1 件ずつを実際に送る。
func (s *Service) runBatch(ctx context.Context, vis rbac.Visibility, batchID int64, actor biz.Actor) (*SendBatch, error) {
	b, err := s.BatchByID(ctx, batchID)
	if err != nil {
		return nil, err
	}
	c, err := s.ConnectionByID(ctx, b.ConnectionID)
	if err != nil {
		return nil, err
	}
	ad, err := adapterFor(c.Provider)
	if err != nil {
		return nil, err
	}
	token, err := s.accessToken(ctx, c.ID, actor)
	if err != nil {
		_ = s.finishBatch(ctx, batchID, err.Error())
		return nil, err
	}
	call := &apiCall{http: s.client(), conn: c, token: token, officeID: c.RemoteOfficeID}

	var months map[int64]*attendance.PayrollMonth
	var remoteIDs map[int64]string
	if b.Kind == "payroll" {
		ex, err := s.att.PayrollMonths(ctx, vis, b.Period, nil)
		if err != nil {
			return nil, err
		}
		months = map[int64]*attendance.PayrollMonth{}
		for i := range ex.Rows {
			months[ex.Rows[i].Employee.ID] = &ex.Rows[i]
		}
		if remoteIDs, err = s.employeeRemoteIDs(ctx, c.ID); err != nil {
			return nil, err
		}
	}

	for _, it := range b.Items {
		if it.Status != "pending" {
			continue
		}
		call.idemKey = fmt.Sprintf("%d-%s-%d", batchID, it.TargetKind, it.TargetID)
		var remoteID string
		var sendErr error
		switch b.Kind {
		case "payroll":
			m := months[it.TargetID]
			if m == nil || !m.Exportable {
				sendErr = &apiError{Code: "not_closed", Text: "締めた月ではありません。"}
			} else {
				remoteID, sendErr = ad.SendPayroll(ctx, call, m, remoteIDs[it.TargetID])
			}
		case "journal":
			entries, err := s.Journals(ctx, JournalFilter{Limit: 1000})
			if err != nil {
				return nil, err
			}
			var target *JournalEntry
			for i := range entries {
				if entries[i].ID == it.TargetID {
					target = &entries[i]
					break
				}
			}
			if target == nil {
				sendErr = &apiError{Code: "not_found", Text: "仕訳が見つかりません。"}
			} else {
				remoteID, sendErr = ad.SendJournal(ctx, call, target)
			}
		}
		if err := s.recordItem(ctx, batchID, it, remoteID, sendErr, b.Kind, c.Provider); err != nil {
			return nil, err
		}
	}
	if err := s.finishBatch(ctx, batchID, ""); err != nil {
		return nil, err
	}
	return s.BatchByID(ctx, batchID)
}

func (s *Service) recordItem(ctx context.Context, batchID int64, it SendItem, remoteID string, sendErr error, kind, provider string) error {
	now := s.now()
	return s.db.Tx(ctx, func(tx *sql.Tx) error {
		if sendErr != nil {
			var ae *apiError
			code, text, status := "error", sendErr.Error(), 0
			if errors.As(sendErr, &ae) {
				code, text, status = ae.Code, ae.Error(), ae.Status
			}
			if len([]rune(text)) > 400 {
				text = string([]rune(text)[:400])
			}
			if _, err := tx.ExecContext(ctx, `
                UPDATE integration_batch_item SET status = 'failed', http_status = ?, error_code = ?, error_text = ?,
                    attempt = attempt + 1, sent_at = ? WHERE id = ?`, status, code, text, now, it.ID); err != nil {
				return err
			}
			if kind == "journal" {
				if _, err := tx.ExecContext(ctx, `
                    UPDATE journal_entry SET status = 'failed', remote_note = ?, updated_at = ?, version = version + 1
                    WHERE id = ? AND status = 'approved'`, text, now, it.TargetID); err != nil {
					return err
				}
			}
			return nil
		}
		if _, err := tx.ExecContext(ctx, `
            UPDATE integration_batch_item SET status = 'ok', remote_id = ?, http_status = 200, error_code = '',
                error_text = '', attempt = attempt + 1, sent_at = ? WHERE id = ?`, remoteID, now, it.ID); err != nil {
			return err
		}
		if kind == "journal" {
			if _, err := tx.ExecContext(ctx, `
                UPDATE journal_entry SET status = 'sent', remote_system = ?, remote_id = ?, remote_synced_at = ?,
                    remote_note = '', updated_at = ?, version = version + 1 WHERE id = ?`,
				provider, remoteID, now, now, it.TargetID); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *Service) finishBatch(ctx context.Context, batchID int64, failure string) error {
	var ok, ng, pending int
	if err := s.db.Read().QueryRowContext(ctx, `
        SELECT COALESCE(SUM(status = 'ok'), 0), COALESCE(SUM(status = 'failed'), 0), COALESCE(SUM(status = 'pending'), 0)
        FROM integration_batch_item WHERE batch_id = ?`, batchID).Scan(&ok, &ng, &pending); err != nil {
		return err
	}
	status, msg := "done", fmt.Sprintf("%d 件を送りました。", ok)
	switch {
	case failure != "":
		status, msg = "failed", failure
	case ok > 0 && ng > 0:
		status = "partial"
		msg = fmt.Sprintf("%d 件を送り、%d 件が失敗しました。失敗の理由を確かめて、送り直せるものは「送り直す」を押してください。", ok, ng)
	case ok == 0 && ng > 0:
		status = "failed"
		msg = fmt.Sprintf("%d 件とも失敗しました。", ng)
	case pending > 0:
		status = "sending"
		msg = "送信中です。"
	}
	_, err := s.db.Write().ExecContext(ctx, `
        UPDATE integration_batch SET status = ?, ok_count = ?, ng_count = ?, message = ?, finished_at = ?,
            version = version + 1 WHERE id = ?`, status, ok, ng, msg, s.now(), batchID)
	return err
}

// Batches は送信の履歴。
func (s *Service) Batches(ctx context.Context, connectionID int64, limit int) ([]SendBatch, error) {
	if limit <= 0 || limit > 200 {
		limit = 30
	}
	where, args := "", []any{}
	if connectionID > 0 {
		where, args = "WHERE b.connection_id = ?", []any{connectionID}
	}
	args = append(args, limit)
	rows, err := s.db.Read().QueryContext(ctx, batchSelect+" "+where+" ORDER BY b.id DESC LIMIT ?", args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []SendBatch{}
	for rows.Next() {
		b, err := scanBatch(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *b)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i := range out {
		if out[i].Items, err = s.batchItems(ctx, out[i].ID); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// BatchByID は送信 1 件（1 件ずつの結果つき）。
func (s *Service) BatchByID(ctx context.Context, id int64) (*SendBatch, error) {
	row := s.db.Read().QueryRowContext(ctx, batchSelect+" WHERE b.id = ?", id)
	b, err := scanBatch(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, store.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if b.Items, err = s.batchItems(ctx, id); err != nil {
		return nil, err
	}
	return b, nil
}

const batchSelect = `
    SELECT b.id, b.connection_id, c.provider, b.kind, b.period, b.status, b.total_count, b.ok_count, b.ng_count,
           b.attempt, COALESCE(b.started_at, ''), COALESCE(b.finished_at, ''), b.message, b.mock, b.note,
           b.created_at, COALESCE(u.display_name, '')
    FROM integration_batch b
    JOIN integration_connection c ON c.id = b.connection_id
    LEFT JOIN app_user u ON u.id = b.created_by`

func scanBatch(sc rowScanner) (*SendBatch, error) {
	var b SendBatch
	var mock int
	if err := sc.Scan(&b.ID, &b.ConnectionID, &b.Provider, &b.Kind, &b.Period, &b.Status, &b.TotalCount,
		&b.OKCount, &b.NGCount, &b.Attempt, &b.StartedAt, &b.FinishedAt, &b.Message, &mock, &b.Note,
		&b.CreatedAt, &b.CreatedBy); err != nil {
		return nil, err
	}
	b.Mock = mock != 0
	b.ProviderName = ProviderName(b.Provider)
	b.StatusLabel = batchStatusLabels[b.Status]
	b.Items = []SendItem{}
	return &b, nil
}

func (s *Service) batchItems(ctx context.Context, batchID int64) ([]SendItem, error) {
	rows, err := s.db.Read().QueryContext(ctx, `
        SELECT id, target_kind, target_id, label, status, remote_id, http_status, error_code, error_text,
               attempt, COALESCE(sent_at, '')
        FROM integration_batch_item WHERE batch_id = ? ORDER BY id`, batchID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []SendItem{}
	for rows.Next() {
		var it SendItem
		if err := rows.Scan(&it.ID, &it.TargetKind, &it.TargetID, &it.Label, &it.Status, &it.RemoteID,
			&it.HTTPStatus, &it.ErrorCode, &it.ErrorText, &it.Attempt, &it.SentAt); err != nil {
			return nil, err
		}
		it.Retryable = it.ErrorCode == "rate_limited" || it.ErrorCode == "server_error" || it.ErrorCode == "network"
		if it.Retryable {
			it.RetryAfterSeconds = RetryWaitSeconds(it.Attempt)
		}
		out = append(out, it)
	}
	return out, rows.Err()
}
