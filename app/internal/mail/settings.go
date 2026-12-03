package mail

import (
	"context"
	"database/sql"
	"fmt"
	"strconv"
	"strings"

	"gyomu/app/internal/audit"
	"gyomu/app/internal/biz"
	"gyomu/app/internal/store"
)

// Range は、会社の設定の 1 項目の決まり（保存の鍵・既定・選べる範囲）。
// 範囲（上限の上限）はここで決める。画面・API からは、この範囲の外にできない。
type Range struct {
	Key     string `json:"key"`
	Default int    `json:"default"`
	Min     int    `json:"min"`
	Max     int    `json:"max"`
}

var (
	// RangeMaxRecipients は、全員宛て送信の権限の無い人の、1 通の宛先の上限（既定 100・2〜100）。
	// 数えるのは、1 人ずつ選んだ人と部署を展開した人を合わせ、重複を除いた実人数。
	// 100 より大きくはできない（前の版で 100 より大きい値を保存していた会社は、読むときに既定の 100 に戻る）
	RangeMaxRecipients = Range{Key: "mail.max_recipients", Default: 100, Min: 2, Max: 100}
	// RangeMaxFiles は、1 通に添付できるファイルの数（既定 10・1〜20）
	RangeMaxFiles = Range{Key: "mail.max_files", Default: 10, Min: 1, Max: 20}
	// RangeMaxTotalMB は、1 通の添付の合計の大きさ（MB。既定 25・1〜100）
	RangeMaxTotalMB = Range{Key: "mail.max_total_mb", Default: 25, Min: 1, Max: 100}
	// RangeTrashDays は、ごみ箱の中を自動で「完全に消した」にするまでの日数（既定 30・1〜365）
	RangeTrashDays = Range{Key: "mail.trash_days", Default: 30, Min: 1, Max: 365}
	// RangeMinRetentionDays は、送った日から本文と添付の実体を残す最低の日数（既定 0・0〜3650）
	RangeMinRetentionDays = Range{Key: "mail.min_retention_days", Default: 0, Min: 0, Max: 3650}
)

// Settings は、会社の社内メールの設定（上限と保持）。上限の設定はこの 1 か所だけで決める。
type Settings struct {
	MaxRecipients    int `json:"max_recipients"`
	MaxFiles         int `json:"max_files"`
	MaxTotalMB       int `json:"max_total_mb"`
	TrashDays        int `json:"trash_days"`
	MinRetentionDays int `json:"min_retention_days"`
}

// MaxTotalBytes は、1 通の添付の合計の上限（バイト）。
func (s Settings) MaxTotalBytes() int64 { return int64(s.MaxTotalMB) << 20 }

// DefaultSettings は既定の設定。
func DefaultSettings() Settings {
	return Settings{
		MaxRecipients: RangeMaxRecipients.Default, MaxFiles: RangeMaxFiles.Default, MaxTotalMB: RangeMaxTotalMB.Default,
		TrashDays: RangeTrashDays.Default, MinRetentionDays: RangeMinRetentionDays.Default,
	}
}

// Ranges は、画面に出す、項目ごとの範囲。
func Ranges() map[string]Range {
	return map[string]Range{
		"max_recipients": RangeMaxRecipients, "max_files": RangeMaxFiles, "max_total_mb": RangeMaxTotalMB,
		"trash_days": RangeTrashDays, "min_retention_days": RangeMinRetentionDays,
	}
}

// LoadSettings は、会社の設定を読む（無い・読めない・範囲の外の値は既定値）。
func LoadSettings(ctx context.Context, q store.Queryer) (Settings, error) {
	all := []Range{RangeMaxRecipients, RangeMaxFiles, RangeMaxTotalMB, RangeTrashDays, RangeMinRetentionDays}
	args := make([]any, len(all))
	for i, r := range all {
		args[i] = r.Key
	}
	rows, err := q.QueryContext(ctx, `SELECT key, value FROM app_setting WHERE key IN (`+placeholders(len(all))+`)`, args...)
	if err != nil {
		return DefaultSettings(), fmt.Errorf("社内メールの設定を読めません: %w", err)
	}
	vals := map[string]string{}
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			_ = rows.Close()
			return DefaultSettings(), err
		}
		vals[k] = v
	}
	_ = rows.Close()
	if err := rows.Err(); err != nil {
		return DefaultSettings(), err
	}
	read := func(r Range) int {
		v, ok := vals[r.Key]
		if !ok {
			return r.Default
		}
		n, err := strconv.Atoi(strings.TrimSpace(v))
		if err != nil || n < r.Min || n > r.Max {
			return r.Default
		}
		return n
	}
	return Settings{
		MaxRecipients: read(RangeMaxRecipients), MaxFiles: read(RangeMaxFiles), MaxTotalMB: read(RangeMaxTotalMB),
		TrashDays: read(RangeTrashDays), MinRetentionDays: read(RangeMinRetentionDays),
	}, nil
}

// LimitsInput は、上限の設定（mail.admin:manage）。
type LimitsInput struct {
	MaxRecipients int `json:"max_recipients"`
	MaxFiles      int `json:"max_files"`
	MaxTotalMB    int `json:"max_total_mb"`
}

// RetentionInput は、保持の設定（mail.admin:retention）。
type RetentionInput struct {
	TrashDays        int `json:"trash_days"`
	MinRetentionDays int `json:"min_retention_days"`
}

func checkRange(fields map[string]string, field, label string, v int, r Range) {
	if v < r.Min || v > r.Max {
		fields[field] = fmt.Sprintf("%sは %d〜%d で入れてください。", label, r.Min, r.Max)
	}
}

// SaveLimits は、上限（宛先の数・添付の数・添付の合計）を変え、操作履歴に残す。
func (s *Service) SaveLimits(ctx context.Context, actor Actor, in LimitsInput) (Settings, error) {
	fields := map[string]string{}
	checkRange(fields, "max_recipients", "1 通の宛先の上限", in.MaxRecipients, RangeMaxRecipients)
	checkRange(fields, "max_files", "1 通に添付できるファイルの数", in.MaxFiles, RangeMaxFiles)
	checkRange(fields, "max_total_mb", "1 通の添付の合計（MB）", in.MaxTotalMB, RangeMaxTotalMB)
	if len(fields) > 0 {
		return Settings{}, biz.Invalid(fields)
	}
	var after Settings
	err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		before, err := LoadSettings(ctx, tx)
		if err != nil {
			return err
		}
		now := s.nowString()
		for _, kv := range []struct {
			r Range
			v int
		}{{RangeMaxRecipients, in.MaxRecipients}, {RangeMaxFiles, in.MaxFiles}, {RangeMaxTotalMB, in.MaxTotalMB}} {
			if err := writeSetting(ctx, tx, kv.r.Key, kv.v, now, actor.UserID); err != nil {
				return err
			}
		}
		after = before
		after.MaxRecipients, after.MaxFiles, after.MaxTotalMB = in.MaxRecipients, in.MaxFiles, in.MaxTotalMB
		return audit.Write(ctx, tx, actor.settingEntry(audit.ActionMailSettings,
			fmt.Sprintf("社内メールの上限を変えました（宛先 %d 人・添付 %d 個・合計 %d MB）", after.MaxRecipients, after.MaxFiles, after.MaxTotalMB),
			map[string]any{
				"before": map[string]int{"max_recipients": before.MaxRecipients, "max_files": before.MaxFiles, "max_total_mb": before.MaxTotalMB},
				"after":  map[string]int{"max_recipients": after.MaxRecipients, "max_files": after.MaxFiles, "max_total_mb": after.MaxTotalMB},
			}))
	})
	return after, err
}

// SaveRetention は、保持の期間（ごみ箱の日数・最低の保持の日数）を変え、操作履歴に残す。
func (s *Service) SaveRetention(ctx context.Context, actor Actor, in RetentionInput) (Settings, error) {
	fields := map[string]string{}
	checkRange(fields, "trash_days", "ごみ箱に置いておく日数", in.TrashDays, RangeTrashDays)
	checkRange(fields, "min_retention_days", "送った日から残す最低の日数", in.MinRetentionDays, RangeMinRetentionDays)
	if len(fields) > 0 {
		return Settings{}, biz.Invalid(fields)
	}
	var after Settings
	err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		before, err := LoadSettings(ctx, tx)
		if err != nil {
			return err
		}
		now := s.nowString()
		if err := writeSetting(ctx, tx, RangeTrashDays.Key, in.TrashDays, now, actor.UserID); err != nil {
			return err
		}
		if err := writeSetting(ctx, tx, RangeMinRetentionDays.Key, in.MinRetentionDays, now, actor.UserID); err != nil {
			return err
		}
		after = before
		after.TrashDays, after.MinRetentionDays = in.TrashDays, in.MinRetentionDays
		return audit.Write(ctx, tx, actor.settingEntry(audit.ActionMailRetention,
			fmt.Sprintf("社内メールの保持の期間を変えました（ごみ箱 %d 日・最低の保持 %d 日）", after.TrashDays, after.MinRetentionDays),
			map[string]any{
				"before": map[string]int{"trash_days": before.TrashDays, "min_retention_days": before.MinRetentionDays},
				"after":  map[string]int{"trash_days": after.TrashDays, "min_retention_days": after.MinRetentionDays},
			}))
	})
	return after, err
}

// settingEntry は、設定の変更の操作履歴。
func (a Actor) settingEntry(action, summary string, detail map[string]any) audit.Entry {
	e := a.entry(action, nil, summary, detail)
	e.TargetType = "mail_setting"
	return e
}

func writeSetting(ctx context.Context, q store.Queryer, key string, v int, now string, by int64) error {
	var updatedBy any
	if by > 0 {
		updatedBy = by
	}
	if _, err := q.ExecContext(ctx, `
        INSERT INTO app_setting (key, value, updated_at, updated_by) VALUES (?, ?, ?, ?)
        ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at, updated_by = excluded.updated_by`,
		key, strconv.Itoa(v), now, updatedBy); err != nil {
		return fmt.Errorf("社内メールの設定を保存できません: %w", err)
	}
	return nil
}
