package trash

// ごみ箱から戻す・完全に削除する処理。
//
// 完全削除の決まり
//   - 処理 ID（画面が作る）ごとに 1 回だけ走らせる。同じ ID をもう一度送ると、終わっていれば結果を、途中で止まっていれば続きから行う
//   - 1 件ずつ 1 つの取引で消す（行と持ち物の子の行）。途中で失敗した件は巻き戻し、部分的に消えた状態を残さない
//   - ファイル（添付・共有資料の版）は、置き場の仕組み（storagequota・filestore）を通して消す:
//     置いたファイルの記録（stored_file）があれば、行を消すのと同じ取引で storagequota.Purge を呼び（完全に消した印・
//     使用量を減らす）、実体は取引を確定してから置き場（ローカルのフォルダ）から消す。
//     記録の無い前の版のファイルは、取引を確定してから業務データの場所のフォルダから消す。
//     どちらも purge_file に残し、消せなかったものは次の片付けで続ける
//   - ほかの記録が同じファイルを使っていれば消さない（過去の版から戻した共有資料の版など。記録の持ち主の行を消したときは、
//     使っている行へ記録の持ち主を移し、最後の持ち主を消したときに消す）
//   - 関連データが残るものは消さずにごみ箱に残し、理由（blocked_reason）を出す
//   - 毎日の片付け（RunAuto）は、戻せる期限を過ぎたもの（この機能で入れたものだけ）を同じ決まりで消す

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"gyomu/app/internal/audit"
	"gyomu/app/internal/biz"
	"gyomu/app/internal/storagequota"
	"gyomu/app/internal/store"
	"gyomu/app/internal/timeutil"
)

// Engine は、ごみ箱から戻す・完全に削除する処理を行う。
type Engine struct {
	db    *store.DB
	reg   *Registry
	files *storagequota.Service
	dirs  map[string]string

	mu      sync.Mutex
	hooks   Hooks
	running map[string]bool
	wg      sync.WaitGroup
}

// Options は Engine の依存。
type Options struct {
	DB *store.DB
	// Registry は種類の一覧（nil なら Default）
	Registry *Registry
	// Files は、ファイルの置き場（置いたファイルの記録・使用量）。
	// 添付・共有資料と同じものを渡す。nil なら AttachmentDir・SharedDocumentDir のフォルダの置き場を作る
	Files *storagequota.Service
	// AttachmentDir・SharedDocumentDir は、添付ファイル・共有資料のフォルダ。置いたファイルの記録の無い前の版のファイル
	// （ローカル）と、ローカルの置き場のファイルを、取引のあとに保存名で消すときに使う
	AttachmentDir     string
	SharedDocumentDir string
	Hooks             Hooks
}

// NewEngine は Engine を作る。
func NewEngine(o Options) *Engine {
	// 完全削除の承認の受け口を、1 回だけ登録する（purgeapproval.go）。
	// 受け口は package で持つので、Engine が何個作られても 1 回でよい
	purgeHookOnce.Do(RegisterPurgeApprovalHook)
	reg := o.Registry
	if reg == nil {
		reg = Default()
	}
	files := o.Files
	if files == nil {
		roots := map[string]string{}
		if o.AttachmentDir != "" {
			roots[storagequota.CategoryAttachments] = o.AttachmentDir
		}
		if o.SharedDocumentDir != "" {
			roots[storagequota.CategorySharedDocuments] = o.SharedDocumentDir
		}
		if len(roots) > 0 {
			if svc, err := storagequota.NewLocal(o.DB, roots); err == nil {
				files = svc
			}
		}
	}
	return &Engine{
		db: o.DB, reg: reg, files: files, hooks: o.Hooks, running: map[string]bool{},
		dirs: map[string]string{AreaAttachments: o.AttachmentDir, AreaSharedDocuments: o.SharedDocumentDir},
	}
}

func (e *Engine) hooksNow() Hooks {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.hooks
}

// Wait は、走っている完全削除の処理が終わるのを待つ（試験と、止めるとき）。
func (e *Engine) Wait() { e.wg.Wait() }

// Busy は、完全削除の処理が走っているかを返す（アプリの更新の前に、終わるのを待つため）。
func (e *Engine) Busy() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, running := range e.running {
		if running {
			return true
		}
	}
	return false
}

func userOrNil(a biz.Actor) any {
	if a.UserID > 0 {
		return a.UserID
	}
	return nil
}

func auditEntry(actor biz.Actor, action, targetType string, targetID int64, summary string, detail any) audit.Entry {
	e := audit.Entry{
		ActorLoginID: actor.LoginID, Action: action, TargetType: targetType, Summary: summary, Detail: detail,
		IP: actor.IP, UserAgent: actor.UserAgent, RequestID: actor.RequestID,
	}
	if actor.UserID > 0 {
		uid := actor.UserID
		e.ActorUserID = &uid
	}
	if targetID > 0 {
		tid := targetID
		e.TargetID = &tid
	}
	return e
}

// ---------------------------------------------------------------------------
// 戻す
// ---------------------------------------------------------------------------

// Restore は、ごみ箱の項目 id を元に戻す。
func (e *Engine) Restore(ctx context.Context, id int64, actor biz.Actor) (*Item, error) {
	hooks := e.hooksNow()
	err := e.db.Tx(ctx, func(tx *sql.Tx) error {
		it, err := Get(ctx, tx, id)
		if err != nil {
			return err
		}
		switch it.State {
		case StateRestored:
			return biz.State(CodeAlreadyRestored, "すでに戻しています。", "元の画面で確かめてください。")
		case StatePurged, StatePurging:
			return biz.State(CodeAlreadyPurged, "完全に削除したため、ごみ箱からは戻せません。",
				"バックアップの世代の中には、消す前のデータが残っていることがあります（管理者に相談してください）。")
		}
		k, ok := e.reg.Get(it.Kind)
		if !ok || k.Restore == nil {
			return biz.State(CodeRestoreBlocked, "この種類は、ごみ箱から戻せません。", "")
		}
		env := &Env{Actor: actor, Now: timeutil.NowString(), Hooks: hooks}
		if err := k.Restore(ctx, tx, it, env); err != nil {
			return restoreError(err)
		}
		res, err := tx.ExecContext(ctx, `UPDATE trash_item SET state = 'restored', restored_by = ?, restored_at = ?, blocked_reason = '', blocked_at = NULL
            WHERE id = ? AND state = 'trashed'`, userOrNil(actor), env.Now, id)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return store.ErrConflict
		}
		return audit.Write(ctx, tx, auditEntry(actor, audit.ActionTrashRestore, it.Kind, it.RecordID,
			fmt.Sprintf("ごみ箱から%s「%s」を戻しました", k.Label, it.Label), map[string]any{"trash_item_id": it.ID}))
	})
	if err != nil {
		return nil, err
	}
	return Get(ctx, e.db.Read(), id)
}

// restoreError は、DB のトリガ・一意の制約の誤りを、利用者に分かる理由にする。
func restoreError(err error) error {
	var se *biz.StateError
	if errors.As(err, &se) {
		return err
	}
	msg := err.Error()
	switch {
	case strings.Contains(msg, "room_conflict"):
		return biz.State("room_conflict", "同じ時間に、同じ部屋のほかの予約があるため、戻せません。", "予約の時間か部屋を変えてから、もう一度戻してください。")
	case strings.Contains(msg, "vehicle_conflict"):
		return biz.State("vehicle_conflict", "同じ時間に、同じ車のほかの予約があるため、戻せません。", "予約の時間か車を変えてから、もう一度戻してください。")
	case isUniqueViolation(err):
		return biz.State(CodeRestoreBlocked, "同じ番号・コード・名前のものが、ほかにあるため戻せません。", "先に、そちらの番号・コード・名前を変えてから戻してください。")
	}
	return err
}

// ---------------------------------------------------------------------------
// 完全削除
// ---------------------------------------------------------------------------

// Preview は、完全削除の前の確かめ（消せるか・消せない理由・一緒に消えるファイルの数・関連データ）。
type Preview struct {
	ItemID    int64     `json:"id"`
	Kind      string    `json:"kind"`
	KindLabel string    `json:"kind_label"`
	Label     string    `json:"label"`
	CanPurge  bool      `json:"can_purge"`
	Reason    string    `json:"reason,omitempty"`
	Files     int       `json:"files"`
	Related   []Related `json:"related"`
}

// PreviewPurge は、選んだものを本当に消すのと同じ道で確かめる（取引は確定せずに巻き戻す）。
func (e *Engine) PreviewPurge(ctx context.Context, ids []int64, actor biz.Actor) ([]Preview, error) {
	out := []Preview{}
	for _, id := range uniqueIDs(ids) {
		it, err := Get(ctx, e.db.Read(), id)
		if errors.Is(err, store.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		p := Preview{ItemID: it.ID, Kind: it.Kind, KindLabel: it.KindLabel, Label: it.Label, Related: []Related{}}
		if it.State != StateTrashed {
			p.Reason = "ごみ箱にありません（すでに戻した・完全に削除した）。"
			out = append(out, p)
			continue
		}
		if k, ok := e.reg.Get(it.Kind); ok && k.Related != nil {
			if rel, err := k.Related(ctx, e.db.Read(), it.RecordID); err == nil {
				p.Related = rel
			}
		}
		o, err := e.purgeTx(store.WithDryRun(ctx), it.ID, "", actor, false)
		switch {
		case errors.Is(err, store.ErrDryRun):
			p.CanPurge = true
			p.Files = len(o.files)
		case err == nil:
			p.Reason = "すでに完全に削除しています。"
		default:
			reason, stop := classify(err)
			if stop {
				return nil, err
			}
			p.Reason = reason
		}
		out = append(out, p)
	}
	return out, nil
}

type purgeOutcome struct {
	already bool
	files   []FileRef
}

// purgeTx は、ごみ箱の 1 件を、1 つの取引で完全に削除する（行・持ち物の子・添付・お知らせ・期限の項目。ファイルは記録だけ）。
func (e *Engine) purgeTx(ctx context.Context, itemID int64, jobID string, actor biz.Actor, failNow bool) (*purgeOutcome, error) {
	out := &purgeOutcome{}
	err := e.db.Tx(ctx, func(tx *sql.Tx) error {
		out.files = nil
		it, err := Get(ctx, tx, itemID)
		if err != nil {
			return err
		}
		if it.State == StatePurged {
			out.already = true
			return nil
		}
		if it.State != StateTrashed {
			return &Blocked{Reason: "ごみ箱にないため、消しませんでした（すでに戻したなど）。"}
		}
		k, ok := e.reg.Get(it.Kind)
		if !ok || k.Purge == nil {
			return &Blocked{Reason: "この種類は、完全削除できません。"}
		}
		now := timeutil.NowString()
		// この取引の中だけ「完全削除の途中」にする（共有資料の版は、この状態の資料だけ消せる。DB のトリガが見る）
		if _, err := tx.ExecContext(ctx, `UPDATE trash_item SET state = 'purging' WHERE id = ? AND state = 'trashed'`, itemID); err != nil {
			return err
		}
		env := &Env{Actor: actor, Now: now, Hooks: e.hooksNow(), JobID: jobID}
		if err := k.Purge(ctx, tx, it, env); err != nil {
			return err
		}
		if err := purgeCommon(ctx, tx, k, it, env); err != nil {
			return err
		}
		if failNow {
			// 試験: 行を消したあと、確定の前に止まる（取引は巻き戻り、部分的に消えた状態は残らない）
			return errInjectedFailure
		}
		var job any
		if jobID != "" {
			job = jobID
		}
		by := userOrNil(actor)
		if _, err := tx.ExecContext(ctx, `UPDATE trash_item SET state = 'purged', purged_by = ?, purged_at = ?, purge_job_id = COALESCE(?, purge_job_id),
            prior_state = '{}', blocked_reason = '', blocked_at = NULL WHERE id = ?`, by, now, job, itemID); err != nil {
			return err
		}
		for _, c := range env.together {
			for _, id := range c.ids {
				if _, err := tx.ExecContext(ctx, `UPDATE trash_item SET state = 'purged', purged_by = ?, purged_at = ?, purge_job_id = COALESCE(?, purge_job_id),
                    prior_state = '{}', blocked_reason = '' WHERE kind = ? AND record_id = ? AND state = 'trashed'`, by, now, job, c.kind, id); err != nil {
					return err
				}
			}
		}
		if jobID != "" {
			if _, err := tx.ExecContext(ctx, `UPDATE purge_job_item SET result = 'purged', message = '', updated_at = ?
                WHERE job_id = ? AND trash_item_id = ?`, now, jobID, itemID); err != nil {
				return err
			}
		}
		// ファイル: 行をすべて消したあとで、1 つずつ片付ける（ほかの行がまだ使っていれば残す。置いたファイルの記録があれば、
		// この取引で storagequota.Purge を呼ぶ）。消すものは purge_file に残し、実体は取引のあとに消す（processFiles）
		for _, f := range groupFiles(env.files) {
			kept, err := e.releaseFile(ctx, tx, f)
			if err != nil {
				return err
			}
			if kept {
				continue
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO purge_file (job_id, trash_item_id, area, rel_path, state, created_at, updated_at)
                VALUES (?, ?, ?, ?, 'pending', ?, ?)`, jobID, itemID, f.ref.Area, f.ref.Rel, now, now); err != nil {
				return err
			}
			out.files = append(out.files, f.ref)
		}
		return audit.Write(ctx, tx, auditEntry(actor, audit.ActionTrashPurge, it.Kind, it.RecordID,
			fmt.Sprintf("ごみ箱の%s「%s」を完全に削除しました", k.Label, it.Label),
			map[string]any{"trash_item_id": it.ID, "job_id": jobID, "files": len(out.files)}))
	})
	return out, err
}

// purgeCommon は、どの種類でも一緒に消すもの（記録の添付・記録へのお知らせ・記録の期限の項目）を消す。
func purgeCommon(ctx context.Context, tx *sql.Tx, k *Kind, it *Item, env *Env) error {
	if k.AttachmentOwner != "" {
		rows, err := tx.QueryContext(ctx, `SELECT id, stored_name FROM attachment WHERE owner_type = ? AND owner_id = ?`, k.AttachmentOwner, it.RecordID)
		if err != nil {
			return err
		}
		var ids []int64
		for rows.Next() {
			var id int64
			var stored string
			if err := rows.Scan(&id, &stored); err != nil {
				_ = rows.Close()
				return err
			}
			ids = append(ids, id)
			env.AddFile(AreaAttachments, stored)
		}
		_ = rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM attachment WHERE owner_type = ? AND owner_id = ?`, k.AttachmentOwner, it.RecordID); err != nil {
			return err
		}
		env.PurgedTogether(KindAttachment, ids...)
	}
	if k.NotificationSource != "" {
		if _, err := tx.ExecContext(ctx, `DELETE FROM notification WHERE source_type = ? AND source_id = ?`, k.NotificationSource, it.RecordID); err != nil {
			return err
		}
	}
	for _, src := range k.DeadlineSources {
		if _, err := tx.ExecContext(ctx, `DELETE FROM deadline_item WHERE source = ? AND source_id = ?`, src, it.RecordID); err != nil {
			return err
		}
	}
	return nil
}

// normRel は、保存名を / 区切りのきれいな形にする（比べるため）。
func normRel(s string) string {
	s = strings.TrimSpace(strings.ReplaceAll(s, `\`, "/"))
	if s == "" {
		return ""
	}
	return strings.TrimPrefix(path.Clean(s), "./")
}

// fileGroup は、完全に消した行が使っていたファイル 1 つ（ならした保存名と、行に書いてあったままの保存名）。
type fileGroup struct {
	ref  FileRef
	raws []string
}

// groupFiles は、加えたファイルを、ならした保存名ごとに 1 つにまとめる（加えた順）。
func groupFiles(list []FileRef) []fileGroup {
	var out []fileGroup
	at := map[FileRef]int{}
	for _, f := range list {
		ref := FileRef{Area: f.Area, Rel: normRel(f.Rel)}
		if ref.Rel == "" {
			continue
		}
		i, ok := at[ref]
		if !ok {
			i = len(out)
			at[ref] = i
			out = append(out, fileGroup{ref: ref})
		}
		out[i].raws = append(out[i].raws, f.Rel)
	}
	return out
}

// fileUser は、ファイルを使っている行（添付・共有資料の版）と、その行を消した（論理）日時（使っていれば空）。
type fileUser struct {
	owner     storagequota.Owner
	deletedAt string
}

// usersOf は、同じファイルを、まだ使っている行（ID の順）を返す（保存名は書き方の違いをならして比べる）。
// 知らない置き場なら known は false（消さない）。
func usersOf(ctx context.Context, q store.Queryer, f FileRef) (users []fileUser, known bool, err error) {
	var query, kind string
	switch f.Area {
	case AreaAttachments:
		query, kind = `SELECT id, stored_name, COALESCE(deleted_at, '') FROM attachment WHERE stored_name LIKE ? ESCAPE '\' ORDER BY id`,
			storagequota.OwnerAttachment
	case AreaSharedDocuments:
		query, kind = `SELECT id, stored_name, '' FROM document_version WHERE stored_name LIKE ? ESCAPE '\' ORDER BY id`,
			storagequota.OwnerDocumentVersion
	default:
		return nil, false, nil
	}
	rows, err := q.QueryContext(ctx, query, "%"+likeEscape(path.Base(f.Rel)))
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id int64
		var name, deletedAt string
		if err := rows.Scan(&id, &name, &deletedAt); err != nil {
			return nil, false, err
		}
		if normRel(name) == f.Rel {
			users = append(users, fileUser{owner: storagequota.Owner{Kind: kind, ID: id}, deletedAt: deletedAt})
		}
	}
	return users, true, rows.Err()
}

// recordsOf は、ファイルの、置いたファイルの記録を返す（ファイル ID で探し、保存名は書き方の違いをならして比べる）。
// 置き場の名前（attachments・shared-documents）は、記録の種類（storagequota の Category）と同じ。
func recordsOf(ctx context.Context, q store.Queryer, f fileGroup, withPurged bool) ([]storagequota.FileRecord, error) {
	ids := []string{storagequota.FileIDFromStoredName(f.ref.Rel)}
	for _, raw := range f.raws {
		ids = append(ids, storagequota.FileIDFromStoredName(raw))
	}
	recs, err := storagequota.FileRecords(ctx, q, f.ref.Area, withPurged, ids...)
	if err != nil {
		return nil, err
	}
	out := recs[:0]
	for _, r := range recs {
		if normRel(r.StoredName) == f.ref.Rel {
			out = append(out, r)
		}
	}
	return out, nil
}

// releaseFile は、完全に消した行が使っていたファイル 1 つを、同じ取引 tx の中で片付ける（消すなら kept は false。
// 実体は取引のあとに消す）。
//   - ほかの行がまだ同じファイルを使っていれば、消さない（kept）。記録の持ち主の行を消したなら、使っている行へ持ち主を移す
//     （過去の版から戻した共有資料の版などは、同じファイルを使う。使用量は、ファイルが残るあいだ変えない）
//   - 使っていなければ、記録があれば storagequota.Purge で完全に消した印を付け、使用量を減らす（実体は確定のあとに置き場から
//     消える）。記録が無ければ、前の版のファイル（取引のあとにフォルダから消す）
func (e *Engine) releaseFile(ctx context.Context, tx *sql.Tx, f fileGroup) (kept bool, err error) {
	users, known, err := usersOf(ctx, tx, f.ref)
	if err != nil || !known {
		return true, err
	}
	recs, err := recordsOf(ctx, tx, f, false)
	if err != nil {
		return false, err
	}
	if len(users) > 0 {
		return true, handOver(ctx, tx, recs, users[0])
	}
	for _, rec := range recs {
		ok, err := e.ours(ctx, rec)
		if err != nil {
			return false, err
		}
		if !ok || e.files == nil {
			// ほかの会社の記録（DB が汚された・ほかの会社の DB を戻した）は使わない（実体も消さない）
			slog.Warn("完全削除で、いまの会社のものでないファイルの記録は使いませんでした", "category", rec.Category, "file_id", rec.FileID)
			continue
		}
		if _, err := e.files.Purge(ctx, tx, rec.Owner); err != nil {
			return false, err
		}
	}
	return false, nil
}

// handOver は、持ち主の行を消した記録を、同じファイルをまだ使っている行 to へ移す（持ち主の行が残っている記録は、そのまま）。
func handOver(ctx context.Context, tx *sql.Tx, recs []storagequota.FileRecord, to fileUser) error {
	for _, rec := range recs {
		alive, err := ownerAlive(ctx, tx, rec.Owner)
		if err != nil {
			return err
		}
		if alive {
			continue
		}
		if err := storagequota.Handover(ctx, tx, rec, to.owner, to.deletedAt); err != nil {
			return err
		}
	}
	return nil
}

// ownerAlive は、記録の持ち主の行が残っているか（知らない種類の持ち主は、残っているものとする）。
func ownerAlive(ctx context.Context, q store.Queryer, o storagequota.Owner) (bool, error) {
	var table string
	switch o.Kind {
	case storagequota.OwnerAttachment:
		table = "attachment"
	case storagequota.OwnerDocumentVersion:
		table = "document_version"
	default:
		return true, nil
	}
	n, err := count(ctx, q, `SELECT COUNT(*) FROM `+table+` WHERE id = ?`, o.ID)
	return n > 0, err
}

// ours は、記録が、この親機の置き場で完全に消してよいものか（ローカルの置き場の記録〈local〉だけ。
// 前の版で、ほかの置き場に置いた記録は消さない）。
func (e *Engine) ours(_ context.Context, rec storagequota.FileRecord) (bool, error) {
	return rec.Tenant == storagequota.LocalTenant, nil
}

// classify は、完全削除の誤りを、ごみ箱に残す理由（stop が false）か、処理を止める誤り（stop が true）に分ける。
func classify(err error) (reason string, stop bool) {
	var b *Blocked
	switch {
	case errors.As(err, &b):
		return b.Reason, false
	case isForeignKeyViolation(err):
		return "ほかのデータから参照されているため、完全には消せませんでした（関連データはそのまま残します）。", false
	case errors.Is(err, errInjectedFailure), errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded),
		strings.Contains(err.Error(), "database is closed"):
		return "", true
	case strings.Contains(err.Error(), "_is_append_only"), strings.Contains(err.Error(), "is append-only"):
		return "消せない記録（追記だけの記録）が関わっているため、完全には消せませんでした。", false
	}
	slog.Warn("ごみ箱の完全削除で問題が起きました", "error", err)
	return "完全に消せませんでした（管理者の画面の記録を確かめてください）。", false
}

// Job は、完全削除の処理 1 回分。
type Job struct {
	ID              string    `json:"id"`
	Kind            string    `json:"kind"`
	State           string    `json:"state"`
	Running         bool      `json:"running"`
	Interrupted     bool      `json:"interrupted"`
	RequestedByName string    `json:"requested_by_name"`
	Total           int       `json:"total"`
	Purged          int       `json:"purged"`
	Blocked         int       `json:"blocked"`
	Pending         int       `json:"pending"`
	FilesPending    int       `json:"files_pending"`
	Message         string    `json:"message"`
	CreatedAt       string    `json:"created_at"`
	UpdatedAt       string    `json:"updated_at"`
	FinishedAt      string    `json:"finished_at,omitempty"`
	Items           []JobItem `json:"items"`
}

// JobItem は、処理の中の 1 件の結果。
type JobItem struct {
	TrashItemID int64  `json:"trash_item_id"`
	Kind        string `json:"kind"`
	KindLabel   string `json:"kind_label"`
	Label       string `json:"label"`
	Result      string `json:"result"`
	Message     string `json:"message,omitempty"`
}

var validJobID = regexp.MustCompile(`^[A-Za-z0-9-]{8,64}$`)

// StartPurge は、完全削除の処理（jobID）を始める。同じ jobID で、同じものを送り直したときは、終わっていれば結果を返し、
// 途中で止まっていれば続きから行う（二重には走らせない）。別のものに同じ jobID を使うと断る。処理は裏で進み、Job で進み具合を見る。
func (e *Engine) StartPurge(ctx context.Context, jobID string, ids []int64, actor biz.Actor) (*Job, error) {
	if !validJobID.MatchString(jobID) || strings.HasPrefix(jobID, "auto-") {
		return nil, biz.InvalidField("job_id", "処理 ID が正しくありません。画面を読み込み直してから、もう一度操作してください。")
	}
	ids = uniqueIDs(ids)
	if len(ids) == 0 {
		return nil, biz.InvalidField("ids", "完全に削除するものを選んでください。")
	}
	if len(ids) > 1000 {
		return nil, biz.InvalidField("ids", "1 回に完全に削除できるのは 1,000 件までです。")
	}
	e.mu.Lock()
	if e.running[jobID] {
		e.mu.Unlock()
		return e.Job(ctx, jobID)
	}
	e.running[jobID] = true
	e.mu.Unlock()
	started := false
	defer func() {
		if !started {
			e.release(jobID)
		}
	}()

	done := false
	err := e.db.Tx(ctx, func(tx *sql.Tx) error {
		var state string
		err := tx.QueryRowContext(ctx, `SELECT state FROM purge_job WHERE id = ?`, jobID).Scan(&state)
		switch {
		case err == nil:
			have, err := idList(ctx, tx, `SELECT trash_item_id FROM purge_job_item WHERE job_id = ? ORDER BY trash_item_id`, jobID)
			if err != nil {
				return err
			}
			if !sameIDs(have, ids) {
				return biz.State("purge_job_mismatch", "この処理 ID は、別の完全削除に使われています。", "画面を読み込み直して、もう一度選んでください。")
			}
			if state == "done" {
				done = true
				return nil
			}
			_, err = tx.ExecContext(ctx, `UPDATE purge_job SET state = 'running', message = '', updated_at = ? WHERE id = ?`, timeutil.NowString(), jobID)
			return err
		case !errors.Is(err, sql.ErrNoRows):
			return err
		}
		var bad []string
		for _, id := range ids {
			var st, label string
			if err := tx.QueryRowContext(ctx, `SELECT state, label FROM trash_item WHERE id = ?`, id).Scan(&st, &label); err != nil {
				if errors.Is(err, sql.ErrNoRows) {
					bad = append(bad, fmt.Sprintf("番号 %d", id))
					continue
				}
				return err
			}
			if st != StateTrashed {
				bad = append(bad, "「"+label+"」")
			}
		}
		if len(bad) > 0 {
			return biz.State("purge_not_in_trash", "ごみ箱にないものが含まれています: "+strings.Join(bad, "、"), "ごみ箱を読み込み直して、選び直してください。")
		}
		now := timeutil.NowString()
		if _, err := tx.ExecContext(ctx, `INSERT INTO purge_job (id, kind, state, requested_by, requested_by_name, total, created_at, updated_at)
            VALUES (?, 'manual', 'running', ?, ?, ?, ?, ?)`, jobID, userOrNil(actor), actorName(ctx, tx, actor), len(ids), now, now); err != nil {
			return err
		}
		for _, id := range ids {
			if _, err := tx.ExecContext(ctx, `INSERT INTO purge_job_item (job_id, trash_item_id, result, updated_at) VALUES (?, ?, 'pending', ?)`, jobID, id, now); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE trash_item SET purge_job_id = ? WHERE id = ?`, jobID, id); err != nil {
				return err
			}
		}
		return audit.Write(ctx, tx, auditEntry(actor, audit.ActionTrashPurge, "purge_job", 0,
			fmt.Sprintf("ごみ箱の %d 件の完全削除を始めました（処理 ID %s）", len(ids), jobID), map[string]any{"job_id": jobID, "items": ids}))
	})
	if err != nil {
		return nil, err
	}
	if done {
		return e.Job(ctx, jobID)
	}
	started = true
	e.wg.Add(1)
	go func() {
		defer e.wg.Done()
		defer e.release(jobID)
		e.runJob(context.Background(), jobID, actor)
	}()
	return e.Job(ctx, jobID)
}

func (e *Engine) release(jobID string) {
	e.mu.Lock()
	delete(e.running, jobID)
	e.mu.Unlock()
}

func actorName(ctx context.Context, q store.Queryer, actor biz.Actor) string {
	if actor.UserID <= 0 {
		return actor.LoginID
	}
	var name string
	_ = q.QueryRowContext(ctx, `SELECT display_name FROM app_user WHERE id = ?`, actor.UserID).Scan(&name)
	return name
}

// runJob は、処理のまだ終わっていないものを、子 → 親の順に 1 件ずつ消す。
func (e *Engine) runJob(ctx context.Context, jobID string, actor biz.Actor) {
	items, err := e.pendingItems(ctx, jobID)
	if err != nil {
		e.finish(ctx, jobID, "failed", "処理を始められませんでした。同じ処理 ID で、もう一度試してください。", actor)
		return
	}
	processed := 0
	for _, it := range items {
		fail := false
		if n := failAfter.Load(); n >= 0 && int64(processed) >= n {
			fail = true
		}
		out, err := e.purgeTx(ctx, it.ID, jobID, actor, fail)
		switch {
		case err != nil:
			reason, stop := classify(err)
			if stop {
				e.finish(ctx, jobID, "failed", "途中で止まりました。同じ処理 ID で、続きから消せます（消し終えたものは、消えたままです）。", actor)
				return
			}
			e.recordBlocked(ctx, jobID, it, reason, actor)
		case out.already:
			_, _ = e.db.Write().ExecContext(ctx, `UPDATE purge_job_item SET result = 'purged', updated_at = ? WHERE job_id = ? AND trash_item_id = ?`,
				timeutil.NowString(), jobID, it.ID)
		default:
			processed++
		}
		e.processFiles(ctx, jobID, it.ID)
		e.refreshCounts(ctx, jobID)
	}
	// 前に消せなかったファイルも、もう一度消す
	e.processFiles(ctx, jobID, 0)
	e.finish(ctx, jobID, "done", "", actor)
}

func (e *Engine) pendingItems(ctx context.Context, jobID string) ([]*Item, error) {
	rows, err := e.db.Read().QueryContext(ctx, `SELECT t.id, t.kind, t.record_id, t.label, t.origin, t.prior_state, t.reason, t.deleted_by,
            t.deleted_by_name, t.deleted_at, t.restore_until, t.state, COALESCE(t.restored_at, ''), COALESCE(t.purged_at, ''),
            t.blocked_reason, COALESCE(t.purge_job_id, '')
        FROM purge_job_item ji JOIN trash_item t ON t.id = ji.trash_item_id
        WHERE ji.job_id = ? AND ji.result <> 'purged'`, jobID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	now := timeutil.NowString()
	var out []*Item
	for rows.Next() {
		it, err := scanItem(rows, now)
		if err != nil {
			return nil, err
		}
		out = append(out, it)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	e.reg.SortForPurge(out)
	return out, nil
}

// recordBlocked は、完全には消せなかった理由を、ごみ箱の記録と処理の結果に残す（理由が変わったときだけ操作履歴に残す）。
func (e *Engine) recordBlocked(ctx context.Context, jobID string, it *Item, reason string, actor biz.Actor) {
	err := e.db.Tx(ctx, func(tx *sql.Tx) error {
		var prev string
		_ = tx.QueryRowContext(ctx, `SELECT blocked_reason FROM trash_item WHERE id = ?`, it.ID).Scan(&prev)
		now := timeutil.NowString()
		if _, err := tx.ExecContext(ctx, `UPDATE trash_item SET blocked_reason = ?, blocked_at = ? WHERE id = ? AND state = 'trashed'`, reason, now, it.ID); err != nil {
			return err
		}
		if jobID != "" {
			if _, err := tx.ExecContext(ctx, `UPDATE purge_job_item SET result = 'blocked', message = ?, updated_at = ? WHERE job_id = ? AND trash_item_id = ?`,
				reason, now, jobID, it.ID); err != nil {
				return err
			}
		}
		if prev == reason {
			return nil
		}
		return audit.Write(ctx, tx, auditEntry(actor, audit.ActionTrashPurge, it.Kind, it.RecordID,
			fmt.Sprintf("ごみ箱の%s「%s」は、完全には消せませんでした（%s）", it.KindLabel, it.Label, reason),
			map[string]any{"trash_item_id": it.ID, "job_id": jobID, "blocked": true}))
	})
	if err != nil {
		slog.Warn("完全には消せなかった理由を記録できませんでした", "trash_item_id", it.ID, "error", err)
	}
}

// processFiles は、取引のあとに消すファイルを消す（jobID・itemID で絞る。空・0 はすべて）。消せなかったものは残して次に続ける。
func (e *Engine) processFiles(ctx context.Context, jobID string, itemID int64) (done, failed int) {
	query := `SELECT id, area, rel_path FROM purge_file WHERE state <> 'done'`
	var args []any
	if jobID != "" {
		query += ` AND job_id = ?`
		args = append(args, jobID)
	}
	if itemID > 0 {
		query += ` AND trash_item_id = ?`
		args = append(args, itemID)
	}
	rows, err := e.db.Read().QueryContext(ctx, query+` ORDER BY id`, args...)
	if err != nil {
		return 0, 0
	}
	type pf struct {
		id        int64
		area, rel string
	}
	var list []pf
	for rows.Next() {
		var p pf
		if err := rows.Scan(&p.id, &p.area, &p.rel); err == nil {
			list = append(list, p)
		}
	}
	_ = rows.Close()
	for _, p := range list {
		now := timeutil.NowString()
		err := e.deleteFile(ctx, p.area, p.rel)
		switch {
		case errors.Is(err, errFileInUse), errors.Is(err, errFileNotOurs):
			// 消さないと決めたもの（理由を残し、やり直さない）
			_, _ = e.db.Write().ExecContext(ctx, `UPDATE purge_file SET state = 'done', attempts = attempts + 1, error = ?, updated_at = ? WHERE id = ?`,
				clip(err.Error(), 300), now, p.id)
			continue
		case err != nil:
			failed++
			_, _ = e.db.Write().ExecContext(ctx, `UPDATE purge_file SET state = 'failed', attempts = attempts + 1, error = ?, updated_at = ? WHERE id = ?`,
				clip(err.Error(), 300), now, p.id)
			continue
		}
		done++
		_, _ = e.db.Write().ExecContext(ctx, `UPDATE purge_file SET state = 'done', attempts = attempts + 1, error = '', updated_at = ? WHERE id = ?`, now, p.id)
	}
	return done, failed
}

// RetryFiles は、前に消せなかったファイルを、もう一度消す（毎日の片付けで呼ぶ）。
func (e *Engine) RetryFiles(ctx context.Context) (done, failed int) {
	return e.processFiles(ctx, "", 0)
}

// 取引のあとにファイルを消さないと決めた理由。
var (
	errFileInUse   = errors.New("ほかの記録が同じファイルを使っているため、消しませんでした")
	errFileNotOurs = errors.New("いまの会社のものでないファイルの記録のため、置き場からは消しませんでした")
)

// deleteFile は、完全に消したファイルの実体を消す（取引のあと。もう一度呼んでも同じ結果になる）。
//   - ほかの行・記録（完全に消していないもの）がまだ使っていれば消さない（errFileInUse）
//   - 業務データの場所のフォルダから保存名で消す（ローカルの置き場の記録・記録の無い前の版のファイル）
func (e *Engine) deleteFile(ctx context.Context, area, rel string) error {
	f := fileGroup{ref: FileRef{Area: area, Rel: normRel(rel)}}
	users, known, err := usersOf(ctx, e.db.Read(), f.ref)
	if err != nil {
		return err
	}
	if !known || len(users) > 0 {
		return errFileInUse
	}
	recs, err := recordsOf(ctx, e.db.Read(), f, true)
	if err != nil {
		return err
	}
	for _, rec := range recs {
		if !rec.Purged {
			// 完全に消した印の無い記録: 持ち主の行が残っていれば、使っているもの（消さない）。持ち主の行も、同じファイルを使う行も
			// 無ければ、だれも使っていない記録（前の版の完全削除で、記録を直さずに行を消したもの）なので、ここで片付けてから消す
			if err := e.releaseOrphan(ctx, rec); err != nil {
				return err
			}
		}
		if rec.Tenant != storagequota.LocalTenant {
			return errFileNotOurs
		}
	}
	return e.removeFile(area, f.ref.Rel)
}

// releaseOrphan は、持ち主の行も、同じファイルを使う行も無い記録（前の版の完全削除で、記録を直さずに行を消したもの）に、
// 完全に消した印を付けて使用量を減らす（取引のあとにファイルを消す前。持ち主の行が残っていれば errFileInUse で、何もしない）。
func (e *Engine) releaseOrphan(ctx context.Context, rec storagequota.FileRecord) error {
	alive, err := ownerAlive(ctx, e.db.Read(), rec.Owner)
	if err != nil {
		return err
	}
	if alive || e.files == nil {
		return errFileInUse
	}
	ok, err := e.ours(ctx, rec)
	if err != nil {
		return err
	}
	if !ok {
		return errFileNotOurs
	}
	return e.db.Tx(ctx, func(tx *sql.Tx) error {
		_, err := e.files.Purge(ctx, tx, rec.Owner)
		return err
	})
}

// removeFile は、置き場の中の保存名のファイルを消す（置き場の外・リンク・普通のファイルでないものは消さない。無ければ消えたものとする）。
func (e *Engine) removeFile(area, rel string) error {
	root := e.dirs[area]
	if root == "" {
		return errors.New("ファイルの置き場が決まっていません")
	}
	rel = normRel(rel)
	if rel == "" || rel == "." || strings.HasPrefix(rel, "/") || strings.HasPrefix(rel, "../") || rel == ".." ||
		strings.Contains(rel, ":") || strings.Contains(rel, "/../") {
		return errors.New("保存名が正しくないため、消しません")
	}
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return err
	}
	target := filepath.Join(absRoot, filepath.FromSlash(rel))
	r, err := filepath.Rel(absRoot, target)
	if err != nil || r == "." || strings.HasPrefix(r, "..") || filepath.IsAbs(r) {
		return errors.New("置き場の外のため、消しません")
	}
	fi, err := os.Lstat(target)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !fi.Mode().IsRegular() {
		return errors.New("普通のファイルではない（リンクなど）ため、消しません")
	}
	return os.Remove(target)
}

func (e *Engine) refreshCounts(ctx context.Context, jobID string) {
	_, _ = e.db.Write().ExecContext(ctx, `UPDATE purge_job SET
            purged = (SELECT COUNT(*) FROM purge_job_item WHERE job_id = ?1 AND result = 'purged'),
            blocked = (SELECT COUNT(*) FROM purge_job_item WHERE job_id = ?1 AND result = 'blocked'),
            files_pending = (SELECT COUNT(*) FROM purge_file WHERE job_id = ?1 AND state <> 'done'),
            updated_at = ?2
        WHERE id = ?1`, jobID, timeutil.NowString())
}

// finish は、処理を終える（done・failed）。数と結果を操作履歴に残す。
func (e *Engine) finish(ctx context.Context, jobID, state, message string, actor biz.Actor) {
	e.refreshCounts(ctx, jobID)
	err := e.db.Tx(ctx, func(tx *sql.Tx) error {
		var purged, blocked, files int
		var kind string
		if err := tx.QueryRowContext(ctx, `SELECT purged, blocked, files_pending, kind FROM purge_job WHERE id = ?`, jobID).
			Scan(&purged, &blocked, &files, &kind); err != nil {
			return err
		}
		summary := fmt.Sprintf("消した %d 件・完全には消せなかった %d 件・あとで消すファイル %d 件", purged, blocked, files)
		if message == "" {
			message = summary
		}
		now := timeutil.NowString()
		if _, err := tx.ExecContext(ctx, `UPDATE purge_job SET state = ?, message = ?, finished_at = ?, updated_at = ? WHERE id = ?`,
			state, message, now, now, jobID); err != nil {
			return err
		}
		what := "完全削除"
		if kind == "auto" {
			what = "ごみ箱の毎日の片付け（戻せる期限を過ぎたものの完全削除）"
		}
		return audit.Write(ctx, tx, auditEntry(actor, audit.ActionTrashPurge, "purge_job", 0,
			fmt.Sprintf("%sが%s（処理 ID %s）: %s", what, map[bool]string{true: "終わりました", false: "途中で止まりました"}[state == "done"], jobID, summary),
			map[string]any{"job_id": jobID, "state": state, "purged": purged, "blocked": blocked, "files_pending": files}))
	})
	if err != nil {
		slog.Warn("完全削除の処理の結果を記録できませんでした", "job_id", jobID, "error", err)
	}
}

// Job は、処理の進み具合と結果を返す。
func (e *Engine) Job(ctx context.Context, jobID string) (*Job, error) {
	j, err := e.jobHeader(ctx, jobID)
	if err != nil {
		return nil, err
	}
	rows, err := e.db.Read().QueryContext(ctx, `SELECT ji.trash_item_id, t.kind, t.label, ji.result, ji.message
        FROM purge_job_item ji JOIN trash_item t ON t.id = ji.trash_item_id WHERE ji.job_id = ? ORDER BY ji.trash_item_id`, jobID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var it JobItem
		if err := rows.Scan(&it.TrashItemID, &it.Kind, &it.Label, &it.Result, &it.Message); err != nil {
			return nil, err
		}
		it.KindLabel = it.Kind
		if k, ok := e.reg.Get(it.Kind); ok {
			it.KindLabel = k.Label
		}
		if it.Result == "pending" {
			j.Pending++
		}
		j.Items = append(j.Items, it)
	}
	return j, rows.Err()
}

func (e *Engine) jobHeader(ctx context.Context, jobID string) (*Job, error) {
	j := &Job{Items: []JobItem{}}
	var finished sql.NullString
	err := e.db.Read().QueryRowContext(ctx, `SELECT id, kind, state, requested_by_name, total, purged, blocked, files_pending, message,
            created_at, updated_at, finished_at FROM purge_job WHERE id = ?`, jobID).
		Scan(&j.ID, &j.Kind, &j.State, &j.RequestedByName, &j.Total, &j.Purged, &j.Blocked, &j.FilesPending, &j.Message,
			&j.CreatedAt, &j.UpdatedAt, &finished)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, store.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	j.FinishedAt = finished.String
	e.mu.Lock()
	j.Running = e.running[jobID]
	e.mu.Unlock()
	j.Interrupted = j.State == "running" && !j.Running
	return j, nil
}

// RecentJobs は、最近の完全削除の処理（新しい順・件の中身は含めない）。
func (e *Engine) RecentJobs(ctx context.Context, limit int) ([]Job, error) {
	if limit <= 0 || limit > 50 {
		limit = 10
	}
	ids, err := texts(ctx, e.db.Read(), `SELECT id FROM purge_job ORDER BY created_at DESC, id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	out := []Job{}
	for _, id := range ids {
		j, err := e.jobHeader(ctx, id)
		if err != nil {
			return nil, err
		}
		out = append(out, *j)
	}
	return out, nil
}

// RunAuto は、戻せる期限を過ぎたもの（この機能でごみ箱に入れたものだけ）を完全に削除する（毎日の片付け。終わるまで待つ）。
// 関連データが残るものは消さずに残し、理由を記録する（次の片付けで、もう一度試す）。前に消せなかったファイルも、もう一度消す。
func (e *Engine) RunAuto(ctx context.Context) (*Job, error) {
	e.RetryFiles(ctx)
	now := timeutil.NowString()
	ids, err := idList(ctx, e.db.Read(), `SELECT id FROM trash_item WHERE state = 'trashed' AND restore_until <= ? ORDER BY id`, now)
	if err != nil || len(ids) == 0 {
		return nil, err
	}
	jobID := "auto-" + timeutil.Now().Format("20060102-150405") + "-" + randomHex(4)
	actor := biz.Actor{LoginID: "system"}
	if err := e.db.Tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO purge_job (id, kind, state, requested_by, requested_by_name, total, created_at, updated_at)
            VALUES (?, 'auto', 'running', NULL, '毎日の片付け', ?, ?, ?)`, jobID, len(ids), now, now); err != nil {
			return err
		}
		for _, id := range ids {
			if _, err := tx.ExecContext(ctx, `INSERT INTO purge_job_item (job_id, trash_item_id, result, updated_at) VALUES (?, ?, 'pending', ?)`, jobID, id, now); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return nil, err
	}
	e.mu.Lock()
	e.running[jobID] = true
	e.mu.Unlock()
	e.runJob(ctx, jobID, actor)
	e.release(jobID)
	return e.Job(ctx, jobID)
}

// StartDaily は、毎日の片付けを裏で動かす（起動の first 後と、every ごと）。止める関数を返す。
func (e *Engine) StartDaily(ctx context.Context, first, every time.Duration) func() {
	ctx, cancel := context.WithCancel(ctx)
	go func() {
		t := time.NewTimer(first)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
			var j *Job
			err := func() error {
				// **承認が下りたのに、まだ消していない完全削除**を先に片付ける
				//   （承認の直後に止まっても、ここで続きから進む。purgeapproval.go）
				if n, perr := e.RunApprovedPurges(ctx, biz.Actor{}); perr != nil {
					slog.Warn("承認が下りた完全削除を行えませんでした", "error", perr)
				} else if n > 0 {
					slog.Info("承認が下りた完全削除を行いました", "件数", n)
				}
				var rerr error
				j, rerr = e.RunAuto(ctx)
				return rerr
			}()
			if err != nil {
				slog.Warn("ごみ箱の毎日の片付けに失敗しました", "error", err)
			} else if j != nil {
				slog.Info("ごみ箱の毎日の片付けをしました", "job", j.ID, "purged", j.Purged, "blocked", j.Blocked, "files_pending", j.FilesPending)
			}
			t.Reset(every)
		}
	}()
	return func() {
		cancel()
		e.Wait()
	}
}

func uniqueIDs(ids []int64) []int64 {
	seen := map[int64]bool{}
	out := []int64{}
	for _, id := range ids {
		if id > 0 && !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

func sameIDs(a, b []int64) bool {
	a, b = uniqueIDs(a), uniqueIDs(b)
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func randomHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "0000"
	}
	return hex.EncodeToString(b)
}
