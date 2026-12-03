package mail

import (
	"context"
	"database/sql"
	"fmt"
	"io/fs"
	"path/filepath"
	"regexp"
	"time"

	"gyomu/app/internal/audit"
	"gyomu/app/internal/storagequota"
	"gyomu/app/internal/store"
	"gyomu/app/internal/timeutil"
)

// CleanupResult は、毎日の片付けの結果。
type CleanupResult struct {
	// TrashPurged は、ごみ箱に置いた日数を過ぎて「完全に消した」にした箱の行の数
	TrashPurged int `json:"trash_purged"`
	// Messages・Attachments は、本文と添付の実体を消したメールと添付の数
	Messages    int `json:"messages"`
	Attachments int `json:"attachments"`
	// FileErrors は、消せなかった記録の無い前の版の実体の数（次の片付けで、使われていない実体として消し直す）。
	// 置いたファイルの記録のある実体は、置き場から消せなければ記録に残り、照らし合わせで見つかる（ローカルは次の片付けでも消し直す）
	FileErrors int `json:"file_errors"`
	// Orphans は、どのメールにも使われていない古い実体を消した数（ローカルの置き場だけ）
	Orphans int `json:"orphans"`
}

// orphanAge は、どのメールにも使われていない実体を消すまでの日数（受け取りの途中のものを消さないよう、長めにとる）。
const orphanAge = 7 * 24 * time.Hour

// storedNameRE は、この置き場の保存の名前の形（<YYYYMM>/<32 桁><拡張子>）。この形のものだけを片付ける。
var storedNameRE = regexp.MustCompile(`^[0-9]{6}/[0-9a-f]{32}\.[A-Za-z0-9]{1,10}$`)

// Cleanup は、毎日の片付けを行う。
//  1. ごみ箱の中で、会社の設定の日数（mail.trash_days）を過ぎた箱の行を、その人の箱で「完全に消した」にする
//  2. 全員の箱の行が「完全に消した」で、送った日から最低の保持の日数（mail.min_retention_days）を過ぎたメールの、
//     本文と添付の実体を消す（行と、ファイル。1 通ずつ 1 つの取引。添付は、置いたファイルの記録に完全に消した日時を入れて
//     使用量を減らし〈同じ取引〉、実体は取引のあとに置き場から消す。返信先は NULL になる）
//  3. どのメールにも使われていない古い実体（消せなかったもの・途中で止まったもの）を消す（ローカルの置き場だけ。
//     置いたファイルの記録が生きているものは消さない）
//
// 何度動いても結果は同じ。途中で失敗しても、それまでに消したものはそのまま（次の回に続ける）。
func (s *Service) Cleanup(ctx context.Context, now time.Time) (CleanupResult, error) {
	var res CleanupResult
	set, err := LoadSettings(ctx, s.db.Read())
	if err != nil {
		return res, err
	}
	nowText := timeutil.Format(now)
	trashCut := timeutil.Format(now.AddDate(0, 0, -set.TrashDays))
	r, err := s.db.Write().ExecContext(ctx, `
        UPDATE mail_box SET purged_at = ?
        WHERE trashed_at IS NOT NULL AND purged_at IS NULL AND trashed_at <= ?`, nowText, trashCut)
	if err != nil {
		return res, fmt.Errorf("ごみ箱を片付けられません: %w", err)
	}
	n, _ := r.RowsAffected()
	res.TrashPurged = int(n)

	cut := retentionCutoff(now, set.MinRetentionDays)
	for {
		ids, err := purgeCandidates(ctx, s.db.Read(), cut, 200)
		if err != nil {
			return res, err
		}
		if len(ids) == 0 {
			break
		}
		for _, id := range ids {
			if err := ctx.Err(); err != nil {
				return res, err
			}
			deleted, count := false, 0
			var legacy []string
			err := s.db.Tx(ctx, func(tx *sql.Tx) error {
				// 取引の中で、条件をもう一度確かめる（そのあいだに箱の行が戻ることはないが、念のため）
				var alive int
				if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM mail_box WHERE message_id = ? AND purged_at IS NULL`, id).Scan(&alive); err != nil {
					return err
				}
				if alive > 0 {
					return nil
				}
				var err error
				if count, legacy, err = s.physicalDelete(ctx, tx, id); err != nil {
					return err
				}
				deleted = true
				return nil
			})
			if err != nil {
				return res, err
			}
			if !deleted {
				continue
			}
			res.Messages++
			res.Attachments += count
			_, failed := s.files.removeLegacy(legacy)
			res.FileErrors += failed
		}
	}

	if o, err := s.sweepOrphans(ctx, now); err == nil {
		res.Orphans = o
	}
	if res.TrashPurged+res.Messages+res.Orphans > 0 {
		audit.Record(ctx, s.db.Write(), audit.Entry{
			Action: audit.ActionMailCleanup, TargetType: "mail_message",
			Summary: fmt.Sprintf("社内メールを片付けました（ごみ箱の日数を過ぎた %d 件・本文と添付の実体 %d 通・添付 %d 件）",
				res.TrashPurged, res.Messages, res.Attachments),
			Detail: map[string]any{"trash_purged": res.TrashPurged, "messages": res.Messages, "attachments": res.Attachments,
				"file_errors": res.FileErrors, "orphans": res.Orphans, "trash_days": set.TrashDays, "min_retention_days": set.MinRetentionDays},
		})
	}
	return res, nil
}

// purgeCandidates は、本文と添付の実体を消してよいメール（全員の箱の行が「完全に消した」で、cut より前に送ったもの）。
func purgeCandidates(ctx context.Context, q store.Queryer, cut string, limit int) ([]int64, error) {
	rows, err := q.QueryContext(ctx, `
        SELECT m.id FROM mail_message m
        WHERE m.status = 'sent' AND m.sent_at <= ?
          AND NOT EXISTS (SELECT 1 FROM mail_box b WHERE b.message_id = m.id AND b.purged_at IS NULL)
        ORDER BY m.id LIMIT ?`, cut, limit)
	if err != nil {
		return nil, fmt.Errorf("片付けるメールを探せません: %w", err)
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return nil, err
		}
		ids = append(ids, id)
	}
	_ = rows.Close()
	return ids, rows.Err()
}

// physicalDelete は、送ったメールの本文と添付の行・宛先・箱の行・お知らせを消し、添付の実体を完全に消す（置いたファイルの記録と
// 使用量は同じ取引。実体は確定したあとに置き場から消す）。消した添付の数と、記録の無い前の版の添付のファイル（ローカル。
// 呼ぶ側が取引のあとに removeLegacy で消す）を返す。
// 実体を消す印（purging）を立ててから消す（印が無いと、送ったメールの宛先・添付・本体は DB の trigger が消させない）。
func (s *Service) physicalDelete(ctx context.Context, tx *sql.Tx, id int64) (int, []string, error) {
	res, err := tx.ExecContext(ctx, `UPDATE mail_message SET purging = 1 WHERE id = ? AND status = 'sent'`, id)
	if err != nil {
		return 0, nil, fmt.Errorf("メールの実体を消す準備ができません: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return 0, nil, store.ErrNotFound
	}
	atts, err := attachmentFiles(ctx, tx, id)
	if err != nil {
		return 0, nil, err
	}
	// 届けたお知らせも消す（差出人の名前が残らないように）
	if _, err := tx.ExecContext(ctx, `
        DELETE FROM notification_recipient WHERE notification_id IN (
            SELECT id FROM notification WHERE source_type = ? AND source_id = ?)`, SourceType, id); err != nil {
		return 0, nil, fmt.Errorf("メールのお知らせを消せません: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM notification WHERE source_type = ? AND source_id = ?`, SourceType, id); err != nil {
		return 0, nil, fmt.Errorf("メールのお知らせを消せません: %w", err)
	}
	// 本体を消すと、宛先・箱の行・添付の行も消え（ON DELETE CASCADE）、返信の返信先は NULL になる
	if _, err := tx.ExecContext(ctx, `DELETE FROM mail_message WHERE id = ?`, id); err != nil {
		return 0, nil, fmt.Errorf("メールの実体を消せません: %w", err)
	}
	// 添付の実体（置いたファイルの記録と使用量は、この取引で）
	legacy, err := s.files.purge(ctx, tx, atts)
	if err != nil {
		return 0, nil, err
	}
	return len(atts), legacy, nil
}

// sweepOrphans は、どのメールにも使われていない古い実体を消し、消した数を返す。
// 添付の行が使っているもの・置いたファイルの記録が生きている（完全に消していない）ものは消さない。
func (s *Service) sweepOrphans(ctx context.Context, now time.Time) (int, error) {
	if s.files == nil || !s.files.local() {
		return 0, nil
	}
	root := s.files.localRoot()
	if root == "" {
		return 0, nil
	}
	refs := map[string]bool{}
	if err := collectNames(ctx, s.db.Read(), refs, `SELECT stored_name FROM mail_attachment`); err != nil {
		return 0, err
	}
	if err := collectNames(ctx, s.db.Read(), refs, `SELECT stored_name FROM stored_file WHERE category = ? AND purged_at IS NULL`,
		storagequota.CategoryMailAttachments); err != nil {
		return 0, err
	}
	cut := now.Add(-orphanAge)
	removed := 0
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		rel, rerr := filepath.Rel(root, p)
		if rerr != nil {
			return nil
		}
		rel = filepath.ToSlash(rel)
		if refs[rel] || !storedNameRE.MatchString(rel) {
			return nil
		}
		info, ierr := d.Info()
		if ierr != nil || info.ModTime().After(cut) {
			return nil
		}
		// 置いたファイルの記録が生きているものは、置き場の側でも消さない（storagequota.ErrRecorded）
		if s.files.removeOrphan(ctx, rel) == nil {
			removed++
		}
		return nil
	})
	return removed, nil
}

// collectNames は、問い合わせの 1 列目（保存の名前）を names に入れる。
func collectNames(ctx context.Context, q store.Queryer, names map[string]bool, query string, args ...any) error {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	for rows.Next() {
		var st string
		if err := rows.Scan(&st); err != nil {
			_ = rows.Close()
			return err
		}
		names[st] = true
	}
	_ = rows.Close()
	return rows.Err()
}
