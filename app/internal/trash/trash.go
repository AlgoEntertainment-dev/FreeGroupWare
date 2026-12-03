// Package trash は、ごみ箱（通常の削除の記録・戻す・保持の期間のあとの完全削除）を担う。
//
//   - 通常の削除は、各機能の削除の取引の中で Record を呼ぶ。論理削除（deleted_at）と同じ取引で trash_item を 1 行残す
//     （削除した人・日時・理由・元の場所・元の状態・戻せる期限）。
//     この機能の前に論理削除したもの（trash_item の無いもの）は、ごみ箱に出さず、自動の完全削除の対象にもしない
//   - 種類ごとの決まり（戻すときの確かめ・一緒に消すもの・完全削除を止める関連データ）は Kind に書く（kinds*.go）。
//     取消・削除不可の種類も同じ一覧に並べ、削除できない理由と代わりの手続きを返す
//   - 戻す・完全削除は Engine（engine.go）。完全削除は 1 件ずつ 1 つの取引で消し、ファイルは取引のあとに消す
package trash

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"gyomu/app/internal/audit"
	"gyomu/app/internal/biz"
	"gyomu/app/internal/store"
	"gyomu/app/internal/timeutil"
)

// ごみ箱の記録の状態。
const (
	StateTrashed  = "trashed"
	StateRestored = "restored"
	// StatePurging は、完全削除の取引の中だけの状態（外からは見えない。共有資料の版を消すトリガが見る）
	StatePurging = "purging"
	StatePurged  = "purged"
)

// 戻せる期間の設定。
const (
	SettingRetentionDays = "trash.retention_days"
	DefaultRetentionDays = 30
	MinRetentionDays     = 1
	MaxRetentionDays     = 365
	// MaxReasonRunes は、削除の理由の長さの上限（文字）。
	MaxReasonRunes = 200
	maxLabelRunes  = 200
)

// StateError の種類。
const (
	CodeAlreadyTrashed  = "already_trashed"
	CodeAlreadyRestored = "already_restored"
	CodeAlreadyPurged   = "already_purged"
	CodeRestoreBlocked  = "restore_blocked"
)

// ---------------------------------------------------------------------------
// 理由（削除の要求から、各機能の削除の取引まで、文脈で渡す）
// ---------------------------------------------------------------------------

type reasonKey struct{}

// WithReason は、この文脈で行う削除の理由を持たせる（各機能の削除の関数の引数を増やさずに、Record まで渡すため）。
func WithReason(ctx context.Context, reason string) context.Context {
	return context.WithValue(ctx, reasonKey{}, reason)
}

// ReasonFrom は、文脈の削除の理由を返す（無ければ空）。
func ReasonFrom(ctx context.Context) string {
	v, _ := ctx.Value(reasonKey{}).(string)
	return v
}

// CheckReason は、理由を整えて長さを確かめる（長すぎれば入力の誤り）。
func CheckReason(reason string) (string, error) {
	reason = strings.TrimSpace(reason)
	if utf8.RuneCountInString(reason) > MaxReasonRunes {
		return "", biz.InvalidField("reason", fmt.Sprintf("理由は %d 文字以内にしてください。", MaxReasonRunes))
	}
	return reason, nil
}

func clip(s string, n int) string {
	r := []rune(strings.TrimSpace(s))
	if len(r) <= n {
		return string(r)
	}
	return string(r[:n])
}

// ---------------------------------------------------------------------------
// 記録（各機能の削除の取引の中で呼ぶ）
// ---------------------------------------------------------------------------

// Entry は、ごみ箱に入れる 1 件。
type Entry struct {
	// Kind は種類の鍵（KindCustomer など）。ごみ箱の種類（ClassTrash）だけ
	Kind     string
	RecordID int64
	// Label は一覧に出す名前（例: お客様の名前・案件の番号と名前）
	Label string
	// Origin は元の場所（空なら種類の既定。例: 「案件 P-0001 の工程」）
	Origin string
	// Prior は元の状態（戻すときに使う。例: 一緒にごみ箱へ入れた工程の ID・利用の有効）
	Prior map[string]any
	// Reason は理由（空なら WithReason で渡した理由）
	Reason string
	Actor  biz.Actor
}

// Record は、ごみ箱に入れたことを記録する。論理削除と同じ取引（tx）の中で呼ぶ（記録が無いまま消えることが無いように）。
// 同じ記録がすでにごみ箱にあれば、409（already_trashed）を返す。
func Record(ctx context.Context, tx *sql.Tx, e Entry) error {
	k, ok := Default().Get(e.Kind)
	if !ok || k.Class != ClassTrash {
		return fmt.Errorf("ごみ箱に入れられない種類です: %s", e.Kind)
	}
	reason := e.Reason
	if reason == "" {
		reason = ReasonFrom(ctx)
	}
	days, err := RetentionDays(ctx, tx)
	if err != nil {
		return err
	}
	now := timeutil.Now()
	origin := e.Origin
	if origin == "" {
		origin = k.Origin
	}
	prior := "{}"
	if len(e.Prior) > 0 {
		b, err := json.Marshal(e.Prior)
		if err != nil {
			return err
		}
		prior = string(b)
	}
	var by any
	name := ""
	if e.Actor.UserID > 0 {
		by = e.Actor.UserID
		_ = tx.QueryRowContext(ctx, `SELECT display_name FROM app_user WHERE id = ?`, e.Actor.UserID).Scan(&name)
	}
	_, err = tx.ExecContext(ctx, `
        INSERT INTO trash_item (kind, record_id, label, origin, prior_state, reason, deleted_by, deleted_by_name,
                                deleted_at, restore_until, state)
        VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 'trashed')`,
		e.Kind, e.RecordID, clip(e.Label, maxLabelRunes), clip(origin, maxLabelRunes), prior, clip(reason, MaxReasonRunes),
		by, name, timeutil.Format(now), timeutil.Format(RestoreUntil(now, days)))
	if err != nil {
		if isUniqueViolation(err) {
			return errAlreadyTrashed()
		}
		return fmt.Errorf("ごみ箱の記録を残せません: %w", err)
	}
	return nil
}

func errAlreadyTrashed() error {
	return biz.State(CodeAlreadyTrashed, "すでにごみ箱に入っています。",
		"ごみ箱から戻せます（ごみ箱を見られない方は、管理者に依頼してください）。")
}

// Revived は、ごみ箱にある記録を、登録し直しで使い直したとき（例: 同じ社員・同じ日の労務費の単価を登録し直した）に、
// ごみ箱の記録を「戻した」にする（ごみ箱に残ったままにしない）。
func Revived(ctx context.Context, tx *sql.Tx, kind string, recordID int64, actor biz.Actor) error {
	var by any
	if actor.UserID > 0 {
		by = actor.UserID
	}
	_, err := tx.ExecContext(ctx, `UPDATE trash_item SET state = 'restored', restored_by = ?, restored_at = ?
        WHERE kind = ? AND record_id = ? AND state = 'trashed'`, by, timeutil.NowString(), kind, recordID)
	return err
}

// IDs は、ID の一覧を読む（各機能の削除で、一緒にごみ箱へ入れる子の記録を控えるときに使う）。
func IDs(ctx context.Context, q store.Queryer, query string, args ...any) ([]int64, error) {
	return idList(ctx, q, query, args...)
}

// RestoreUntil は、削除した時刻と日数から、戻せる期限を求める。
func RestoreUntil(deletedAt time.Time, days int) time.Time {
	return deletedAt.UTC().Add(time.Duration(days) * 24 * time.Hour)
}

func isUniqueViolation(err error) bool {
	return err != nil && strings.Contains(err.Error(), "UNIQUE constraint failed")
}

func isForeignKeyViolation(err error) bool {
	return err != nil && strings.Contains(err.Error(), "FOREIGN KEY constraint failed")
}

// ---------------------------------------------------------------------------
// 戻せる期間
// ---------------------------------------------------------------------------

// RetentionDays は、戻せる日数を返す（設定が無い・壊れているときは既定の 30 日）。
func RetentionDays(ctx context.Context, q store.Queryer) (int, error) {
	var v string
	err := q.QueryRowContext(ctx, `SELECT value FROM app_setting WHERE key = ?`, SettingRetentionDays).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return DefaultRetentionDays, nil
	}
	if err != nil {
		return 0, err
	}
	n, err := strconv.Atoi(strings.TrimSpace(v))
	if err != nil || n < MinRetentionDays || n > MaxRetentionDays {
		return DefaultRetentionDays, nil
	}
	return n, nil
}

// ValidateRetentionDays は、戻せる日数が範囲（1〜365）かを確かめる。
func ValidateRetentionDays(days int) error {
	if days < MinRetentionDays || days > MaxRetentionDays {
		return biz.InvalidField("retention_days",
			fmt.Sprintf("戻せる期間は %d〜%d 日で入れてください。", MinRetentionDays, MaxRetentionDays))
	}
	return nil
}

// SetRetentionDays は、戻せる日数を変え、ごみ箱にあるものの期限も、その日数で数え直す（操作履歴に残す）。
// 返すのは、変える前の日数と、期限を数え直した件数。
func SetRetentionDays(ctx context.Context, tx *sql.Tx, days int, actor biz.Actor) (before, updated int, err error) {
	if err := ValidateRetentionDays(days); err != nil {
		return 0, 0, err
	}
	if before, err = RetentionDays(ctx, tx); err != nil {
		return 0, 0, err
	}
	now := timeutil.NowString()
	var by any
	if actor.UserID > 0 {
		by = actor.UserID
	}
	if _, err := tx.ExecContext(ctx, `
        INSERT INTO app_setting (key, value, updated_at, updated_by) VALUES (?, ?, ?, ?)
        ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at, updated_by = excluded.updated_by`,
		SettingRetentionDays, strconv.Itoa(days), now, by); err != nil {
		return 0, 0, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT id, deleted_at FROM trash_item WHERE state = 'trashed'`)
	if err != nil {
		return 0, 0, err
	}
	type row struct {
		id int64
		at string
	}
	var list []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.id, &r.at); err != nil {
			_ = rows.Close()
			return 0, 0, err
		}
		list = append(list, r)
	}
	_ = rows.Close()
	if err := rows.Err(); err != nil {
		return 0, 0, err
	}
	for _, r := range list {
		t := timeutil.ParseOrZero(r.at)
		if t.IsZero() {
			continue
		}
		if _, err := tx.ExecContext(ctx, `UPDATE trash_item SET restore_until = ? WHERE id = ?`,
			timeutil.Format(RestoreUntil(t, days)), r.id); err != nil {
			return 0, 0, err
		}
		updated++
	}
	uid := actor.UserID
	e := audit.Entry{
		ActorLoginID: actor.LoginID, Action: audit.ActionSettingUpdate, TargetType: "trash",
		Summary: fmt.Sprintf("ごみ箱から戻せる期間を %d 日から %d 日に変えました（ごみ箱の %d 件の期限も数え直しました）", before, days, updated),
		Detail:  map[string]any{"before": before, "after": days, "updated_items": updated},
		IP:      actor.IP, UserAgent: actor.UserAgent, RequestID: actor.RequestID,
	}
	if uid > 0 {
		e.ActorUserID = &uid
	}
	return before, updated, audit.Write(ctx, tx, e)
}

// ---------------------------------------------------------------------------
// 一覧・1 件
// ---------------------------------------------------------------------------

// Item は、ごみ箱の記録 1 件。
type Item struct {
	ID            int64  `json:"id"`
	Kind          string `json:"kind"`
	KindLabel     string `json:"kind_label"`
	RecordID      int64  `json:"record_id"`
	Label         string `json:"label"`
	Origin        string `json:"origin"`
	OriginPath    string `json:"origin_path,omitempty"`
	Reason        string `json:"reason"`
	DeletedBy     *int64 `json:"deleted_by"`
	DeletedByName string `json:"deleted_by_name"`
	DeletedAt     string `json:"deleted_at"`
	RestoreUntil  string `json:"restore_until"`
	// Expired は、戻せる期限を過ぎたこと（次の毎日の片付けで完全に消える。消すまでのあいだは戻せる）
	Expired       bool   `json:"expired"`
	State         string `json:"state"`
	RestoredAt    string `json:"restored_at,omitempty"`
	PurgedAt      string `json:"purged_at,omitempty"`
	BlockedReason string `json:"blocked_reason,omitempty"`
	PurgeJobID    string `json:"purge_job_id,omitempty"`
	// CanRestore は、見ている人が戻せるか（一覧の API が決める）
	CanRestore bool `json:"can_restore"`
	// PurgeRequest は、完全削除の申請に入っているときの、その申請（purgeapproval.go）。
	// **「承認待ち」を一覧に出す**ため。申請に入っていなければ nil
	PurgeRequest *PurgeRequest `json:"purge_request,omitempty"`

	prior map[string]any
}

// PriorIDs は、元の状態の ID の一覧（例: 一緒にごみ箱へ入れた工程）を返す。
func (it *Item) PriorIDs(key string) []int64 {
	raw, _ := it.prior[key].([]any)
	out := make([]int64, 0, len(raw))
	for _, v := range raw {
		if f, ok := v.(float64); ok && f > 0 {
			out = append(out, int64(f))
		}
	}
	return out
}

// PriorInt は、元の状態の数（例: 利用の有効 1・0）を返す（無ければ def）。
func (it *Item) PriorInt(key string, def int64) int64 {
	if f, ok := it.prior[key].(float64); ok {
		return int64(f)
	}
	return def
}

const itemColumns = `id, kind, record_id, label, origin, prior_state, reason, deleted_by, deleted_by_name, deleted_at,
    restore_until, state, COALESCE(restored_at, ''), COALESCE(purged_at, ''), blocked_reason, COALESCE(purge_job_id, '')`

type scanner interface{ Scan(dest ...any) error }

func scanItem(s scanner, now string) (*Item, error) {
	var it Item
	var prior string
	var by sql.NullInt64
	if err := s.Scan(&it.ID, &it.Kind, &it.RecordID, &it.Label, &it.Origin, &prior, &it.Reason, &by, &it.DeletedByName,
		&it.DeletedAt, &it.RestoreUntil, &it.State, &it.RestoredAt, &it.PurgedAt, &it.BlockedReason, &it.PurgeJobID); err != nil {
		return nil, err
	}
	if by.Valid {
		v := by.Int64
		it.DeletedBy = &v
	}
	it.prior = map[string]any{}
	_ = json.Unmarshal([]byte(prior), &it.prior)
	if k, ok := Default().Get(it.Kind); ok {
		it.KindLabel = k.Label
		if it.State == StateRestored && k.RecordPath != "" {
			it.OriginPath = fmt.Sprintf(k.RecordPath, it.RecordID)
		} else {
			it.OriginPath = k.ListPath
		}
	} else {
		it.KindLabel = it.Kind
	}
	it.Expired = it.State == StateTrashed && it.RestoreUntil <= now
	return &it, nil
}

// Get は、ごみ箱の記録を 1 件返す（無ければ store.ErrNotFound）。
func Get(ctx context.Context, q store.Queryer, id int64) (*Item, error) {
	it, err := scanItem(q.QueryRowContext(ctx, `SELECT `+itemColumns+` FROM trash_item WHERE id = ?`, id), timeutil.NowString())
	if errors.Is(err, sql.ErrNoRows) {
		return nil, store.ErrNotFound
	}
	return it, err
}

// OpenFor は、記録（種類・ID）がいまごみ箱にあれば、その記録を返す（無ければ nil）。
func OpenFor(ctx context.Context, q store.Queryer, kind string, recordID int64) (*Item, error) {
	it, err := scanItem(q.QueryRowContext(ctx, `SELECT `+itemColumns+` FROM trash_item
        WHERE kind = ? AND record_id = ? AND state IN ('trashed', 'purging') ORDER BY id DESC LIMIT 1`, kind, recordID), timeutil.NowString())
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return it, err
}

// Filter は、ごみ箱の一覧の条件。見られる種類（All・Own）は、呼ぶ側が権限から決めて渡す。
type Filter struct {
	// All は、すべての記録を見られる種類。Own は、自分（UserID）が削除した記録だけを見られる種類
	All    []string
	Own    []string
	UserID int64
	// Kind は種類で絞る（空はすべて）。State は状態（空は trashed）
	Kind  string
	State string
	// DeletedBy は削除した人で絞る（0 はすべて）。From・To は削除した日（日本時間の YYYY-MM-DD）
	DeletedBy int64
	From, To  string
	// Q は名前・理由の一部
	Q string
	// Blocked は、完全には消せなかったもの（関連データが残るもの）だけ
	Blocked bool
	// Expired は、戻せる期限を過ぎたものだけ
	Expired bool
	Limit   int
	Offset  int
}

// List は、ごみ箱の一覧（新しく削除した順）と総数を返す。
func List(ctx context.Context, q store.Queryer, f Filter) ([]Item, int, error) {
	out := []Item{}
	if len(f.All) == 0 && len(f.Own) == 0 {
		return out, 0, nil
	}
	var vis []string
	var args []any
	if len(f.All) > 0 {
		vis = append(vis, "kind IN ("+placeholders(len(f.All))+")")
		for _, k := range f.All {
			args = append(args, k)
		}
	}
	if len(f.Own) > 0 {
		vis = append(vis, "(kind IN ("+placeholders(len(f.Own))+") AND deleted_by = ?)")
		for _, k := range f.Own {
			args = append(args, k)
		}
		args = append(args, f.UserID)
	}
	where := []string{"(" + strings.Join(vis, " OR ") + ")"}
	state := f.State
	if state == "" {
		state = StateTrashed
	}
	if state != "all" {
		where = append(where, "state = ?")
		args = append(args, state)
	}
	if f.Kind != "" {
		where = append(where, "kind = ?")
		args = append(args, f.Kind)
	}
	if f.DeletedBy > 0 {
		where = append(where, "deleted_by = ?")
		args = append(args, f.DeletedBy)
	}
	if f.From != "" {
		if t, err := timeutil.ParseDate(f.From, timeutil.JST); err == nil {
			where = append(where, "deleted_at >= ?")
			args = append(args, timeutil.Format(t))
		}
	}
	if f.To != "" {
		if t, err := timeutil.ParseDate(f.To, timeutil.JST); err == nil {
			where = append(where, "deleted_at < ?")
			args = append(args, timeutil.Format(t.AddDate(0, 0, 1)))
		}
	}
	if s := strings.TrimSpace(f.Q); s != "" {
		where = append(where, "(label LIKE ? ESCAPE '\\' OR reason LIKE ? ESCAPE '\\' OR deleted_by_name LIKE ? ESCAPE '\\')")
		like := "%" + likeEscape(s) + "%"
		args = append(args, like, like, like)
	}
	if f.Blocked {
		where = append(where, "blocked_reason <> ''")
	}
	now := timeutil.NowString()
	if f.Expired {
		where = append(where, "restore_until <= ?")
		args = append(args, now)
	}
	clause := strings.Join(where, " AND ")
	var total int
	if err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM trash_item WHERE `+clause, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	limit := f.Limit
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	offset := f.Offset
	if offset < 0 {
		offset = 0
	}
	rows, err := q.QueryContext(ctx, `SELECT `+itemColumns+` FROM trash_item WHERE `+clause+`
        ORDER BY deleted_at DESC, id DESC LIMIT ? OFFSET ?`, append(args, limit, offset)...)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		it, err := scanItem(rows, now)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, *it)
	}
	return out, total, rows.Err()
}

func placeholders(n int) string {
	if n <= 0 {
		return ""
	}
	return strings.TrimSuffix(strings.Repeat("?,", n), ",")
}

func likeEscape(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return r.Replace(s)
}
