package filescan

import (
	"context"
	"database/sql"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"gyomu/app/internal/audit"
	"gyomu/app/internal/store"
	"gyomu/app/internal/timeutil"
)

// Actor は、ファイルを送った人（記録に残す）。
type Actor struct {
	UserID    *int64
	LoginID   string
	IP        string
	UserAgent string
	RequestID string
}

type actorKey struct{}

// ContextWithActor は、復元の確かめ（CheckRestored）の記録に残す、操作した人を ctx に入れる。
func ContextWithActor(ctx context.Context, a Actor) context.Context {
	return context.WithValue(ctx, actorKey{}, a)
}

func actorFrom(ctx context.Context) Actor {
	a, _ := ctx.Value(actorKey{}).(Actor)
	return a
}

// Record は、検査の記録 1 件（file_scan の 1 行）。ファイルの中身は入れない。
type Record struct {
	FileID    string
	Channel   string
	FileName  string
	Ext       string
	Format    string
	Size      int64
	SHA256    string
	Verdict   string
	Scanner   string
	Engine    string
	Signature string
	Threats   []string
	Reason    string
	Duration  time.Duration
	Actor     Actor
}

// 受け付けなかった記録の数の上限（同じ人から短い時間に多く届いても、記録で DB を埋めない）。
const (
	rejectWindow    = 10 * time.Minute
	rejectPerWindow = 30
)

// recorder は、検査の記録（file_scan）と操作履歴（audit_log）を書く。
type recorder struct {
	db  *store.DB
	now func() time.Time

	mu      sync.Mutex
	windows map[string]*rejectCount
}

type rejectCount struct {
	start time.Time
	n     int
	noted bool
}

func newRecorder(db *store.DB) *recorder {
	return &recorder{db: db, now: time.Now, windows: map[string]*rejectCount{}}
}

// write は 1 件の記録を書き、記録の番号を返す（記録しないときは 0）。
// 安全だったものは file_scan だけに書く（登録の操作履歴は、登録した側が残す）。受け付けなかったものは、file_scan と
// 操作履歴の両方に残す。ただし同じ人から rejectWindow のあいだに rejectPerWindow 件を超えた分は記録せず、
// 超えたことだけを操作履歴に 1 回残す。受け取りを頼んだ通信が切れていても、記録は書き終える。
func (r *recorder) write(ctx context.Context, rec Record) (int64, error) {
	if r == nil || r.db == nil {
		return 0, nil
	}
	ctx = context.WithoutCancel(ctx)
	clean := rec.Verdict == VerdictClean
	if !clean {
		ok, note := r.allow(rec.Actor)
		if note {
			r.noteSuppressed(ctx, rec.Actor)
		}
		if !ok {
			return 0, nil
		}
	}
	var id int64
	err := r.db.Tx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `
            INSERT INTO file_scan (file_id, channel, file_name, ext, format, size_bytes, sha256, verdict, scanner,
                engine_version, signature_version, threats, reason, scanned_at, duration_ms,
                actor_user_id, actor_login_id, ip, request_id)
            VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			rec.FileID, rec.Channel, cleanText(rec.FileName, 255), rec.Ext, rec.Format, rec.Size, rec.SHA256, rec.Verdict,
			cleanText(rec.Scanner, 100), cleanText(rec.Engine, 100), cleanText(rec.Signature, 100),
			strings.Join(rec.Threats, "、"), cleanText(rec.Reason, 500), timeutil.NowString(), rec.Duration.Milliseconds(),
			rec.Actor.UserID, rec.Actor.LoginID, rec.Actor.IP, rec.Actor.RequestID)
		if err != nil {
			return fmt.Errorf("ファイルの検査の記録を書けません: %w", err)
		}
		if id, err = res.LastInsertId(); err != nil {
			return err
		}
		if clean {
			return nil
		}
		return audit.Write(ctx, tx, audit.Entry{
			ActorUserID: rec.Actor.UserID, ActorLoginID: rec.Actor.LoginID,
			Action: audit.ActionFileReject, TargetType: "file_scan", TargetID: &id,
			Summary: rejectSummary(rec),
			Detail: map[string]any{"channel": rec.Channel, "file_id": rec.FileID, "file_name": rec.FileName, "format": rec.Format,
				"size_bytes": rec.Size, "sha256": rec.SHA256, "verdict": rec.Verdict, "scanner": rec.Scanner,
				"engine_version": rec.Engine, "signature_version": rec.Signature, "threats": rec.Threats, "reason": rec.Reason,
				"duration_ms": rec.Duration.Milliseconds()},
			IP: rec.Actor.IP, UserAgent: rec.Actor.UserAgent, RequestID: rec.Actor.RequestID,
		})
	})
	if err != nil {
		return 0, err
	}
	return id, nil
}

// rejectSummary は、受け付けなかったことの操作履歴の要約（操作履歴を見られる管理者向け。内部の場所は入れない）。
func rejectSummary(rec Record) string {
	what := VerdictLabel(rec.Verdict)
	if rec.Verdict == VerdictInfected && len(rec.Threats) > 0 {
		what += ": " + strings.Join(rec.Threats, "、")
	}
	return fmt.Sprintf("%s「%s」を受け付けませんでした（%s）", ChannelLabel(rec.Channel), rec.FileName, what)
}

// allow は、受け付けなかったものを記録してよいか（ok）と、上限を超えたことを今回書き残すか（note）を返す。
func (r *recorder) allow(a Actor) (ok, note bool) {
	key := "system"
	switch {
	case a.UserID != nil:
		key = "u:" + strconv.FormatInt(*a.UserID, 10)
	case a.IP != "":
		key = "ip:" + a.IP
	}
	now := r.now()
	r.mu.Lock()
	defer r.mu.Unlock()
	w := r.windows[key]
	if w == nil || now.Sub(w.start) >= rejectWindow {
		if len(r.windows) > 1000 {
			for k, old := range r.windows {
				if now.Sub(old.start) >= rejectWindow {
					delete(r.windows, k)
				}
			}
		}
		w = &rejectCount{start: now}
		r.windows[key] = w
	}
	w.n++
	switch {
	case w.n <= rejectPerWindow:
		return true, false
	case !w.noted:
		w.noted = true
		return false, true
	}
	return false, false
}

func (r *recorder) noteSuppressed(ctx context.Context, a Actor) {
	audit.Record(ctx, r.db.Write(), audit.Entry{
		ActorUserID: a.UserID, ActorLoginID: a.LoginID, Action: audit.ActionFileReject, TargetType: "file_scan",
		Summary: fmt.Sprintf("受け付けないファイルが短い時間に続いたため、%d 分のあいだ、同じ人からのものは %d 件目より後の記録を省きます",
			int(rejectWindow/time.Minute), rejectPerWindow+1),
		IP: a.IP, UserAgent: a.UserAgent, RequestID: a.RequestID,
	})
}

// Link は、安全だった検査の記録に、登録した先（添付・共有資料の版）を書き足す。登録と同じトランザクション（q）で呼ぶ。
// 記録しない設定（scanID が 0）なら何もしない。1 つの検査の結果を、2 つの登録に使うことはできない。
func Link(ctx context.Context, q store.Queryer, scanID int64, targetType string, targetID int64) error {
	if scanID <= 0 {
		return nil
	}
	res, err := q.ExecContext(ctx, `
        UPDATE file_scan SET target_type = ?, target_id = ?
        WHERE id = ? AND target_id IS NULL AND verdict = 'clean'`, targetType, targetID, scanID)
	if err != nil {
		return fmt.Errorf("ファイルの検査の記録を、登録と結び付けられません: %w", err)
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return fmt.Errorf("ファイルの検査の記録（%d）が見つからないか、すでにほかの登録に使われています", scanID)
	}
	return nil
}

// ScanRow は、検査の記録 1 件（管理の画面に出す）。
type ScanRow struct {
	ID               int64   `json:"id"`
	FileID           string  `json:"file_id"`
	Channel          string  `json:"channel"`
	ChannelLabel     string  `json:"channel_label"`
	FileName         string  `json:"file_name"`
	Ext              string  `json:"ext"`
	Format           string  `json:"format"`
	SizeBytes        int64   `json:"size_bytes"`
	SHA256           string  `json:"sha256"`
	Verdict          string  `json:"verdict"`
	VerdictLabel     string  `json:"verdict_label"`
	Scanner          string  `json:"scanner"`
	EngineVersion    string  `json:"engine_version"`
	SignatureVersion string  `json:"signature_version"`
	Threats          string  `json:"threats"`
	Reason           string  `json:"reason"`
	ScannedAt        string  `json:"scanned_at"`
	DurationMS       int64   `json:"duration_ms"`
	ActorLoginID     string  `json:"actor_login_id"`
	ActorName        string  `json:"actor_name"`
	TargetType       *string `json:"target_type"`
	TargetID         *int64  `json:"target_id"`
}

// Recent は、新しい順に検査の記録を limit 件返す。onlyRejected なら、受け付けなかったものだけ。
func Recent(ctx context.Context, q store.Queryer, onlyRejected bool, limit int) ([]ScanRow, error) {
	if limit <= 0 || limit > 500 {
		limit = 50
	}
	rows, err := q.QueryContext(ctx, `
        SELECT s.id, s.file_id, s.channel, s.file_name, s.ext, s.format, s.size_bytes, s.sha256, s.verdict, s.scanner,
               s.engine_version, s.signature_version, s.threats, s.reason, s.scanned_at, s.duration_ms,
               s.actor_login_id, COALESCE(u.display_name, ''), s.target_type, s.target_id
        FROM file_scan s
        LEFT JOIN app_user u ON u.id = s.actor_user_id
        WHERE (? = 0 OR s.verdict <> 'clean')
        ORDER BY s.id DESC
        LIMIT ?`, boolArg(onlyRejected), limit)
	if err != nil {
		return nil, fmt.Errorf("ファイルの検査の記録を読めません: %w", err)
	}
	defer func() { _ = rows.Close() }()
	list := []ScanRow{}
	for rows.Next() {
		var s ScanRow
		if err := rows.Scan(&s.ID, &s.FileID, &s.Channel, &s.FileName, &s.Ext, &s.Format, &s.SizeBytes, &s.SHA256, &s.Verdict,
			&s.Scanner, &s.EngineVersion, &s.SignatureVersion, &s.Threats, &s.Reason, &s.ScannedAt, &s.DurationMS,
			&s.ActorLoginID, &s.ActorName, &s.TargetType, &s.TargetID); err != nil {
			return nil, err
		}
		s.ChannelLabel, s.VerdictLabel = ChannelLabel(s.Channel), VerdictLabel(s.Verdict)
		list = append(list, s)
	}
	return list, rows.Err()
}

// Summary は、ある日時より後の判定ごとの件数と、最後にウイルスの検査をした日時。
type Summary struct {
	Since         string         `json:"since"`
	Counts        map[string]int `json:"counts"`
	LastScannedAt string         `json:"last_scanned_at"`
}

// Summarize は、since（timeutil の日時の文字列）より後の判定ごとの件数と、最後にウイルスの検査をした日時を返す
// （形式で断ったもの＝検査器を呼ばなかったものは、最後の検査に数えない）。
func Summarize(ctx context.Context, q store.Queryer, since string) (Summary, error) {
	s := Summary{Since: since, Counts: map[string]int{}}
	rows, err := q.QueryContext(ctx, `SELECT verdict, COUNT(*) FROM file_scan WHERE scanned_at >= ? GROUP BY verdict`, since)
	if err != nil {
		return s, fmt.Errorf("ファイルの検査の記録を読めません: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var v string
		var n int
		if err := rows.Scan(&v, &n); err != nil {
			return s, err
		}
		s.Counts[v] = n
	}
	if err := rows.Err(); err != nil {
		return s, err
	}
	err = q.QueryRowContext(ctx, `SELECT COALESCE(MAX(scanned_at), '') FROM file_scan WHERE scanner <> ''`).Scan(&s.LastScannedAt)
	return s, err
}

func boolArg(b bool) int {
	if b {
		return 1
	}
	return 0
}
