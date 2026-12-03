package backup

// バックアップごとの記録（backup_archive）と、媒体に書いた記録（backup_medium_log）。migration 0034。
//
// 記録は DB に置くため、前の時点のバックアップから戻すと、そのあとに作ったバックアップの記録は無くなる
// （一覧では「まだ確かめていません」「試しの復元: まだ」になる。安全の側に倒れる）。

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"

	"gyomu/app/internal/timeutil"
)

// archiveRecord は、バックアップ 1 件（名前と中身の SHA-256）の記録。
type archiveRecord struct {
	Name             string
	SHA256           string
	Size             int64
	Encrypted        bool
	Note             string
	ArchiveCreatedAt string
	KeyID            string
	// Origin は here（この PC で作った）か found（保存先で見つけて確かめた）
	Origin             string
	Warnings           []string
	VerifiedAt         string
	VerifyOK           sql.NullBool
	VerifyMessage      string
	Authenticity       string
	TestRestoredAt     string
	TestRestoreOK      sql.NullBool
	TestRestoreMessage string
}

const recordColumns = `name, sha256, size_bytes, encrypted, note, archive_created_at, key_id, origin, warnings,
    verified_at, verify_ok, verify_message, authenticity, test_restored_at, test_restore_ok, test_restore_message`

func scanRecord(sc interface{ Scan(...any) error }) (archiveRecord, error) {
	var (
		r                  archiveRecord
		enc                int64
		warnings           string
		verifiedAt, testAt sql.NullString
	)
	err := sc.Scan(&r.Name, &r.SHA256, &r.Size, &enc, &r.Note, &r.ArchiveCreatedAt, &r.KeyID, &r.Origin, &warnings,
		&verifiedAt, &r.VerifyOK, &r.VerifyMessage, &r.Authenticity, &testAt, &r.TestRestoreOK, &r.TestRestoreMessage)
	if err != nil {
		return r, err
	}
	r.Encrypted = enc == 1
	r.VerifiedAt, r.TestRestoredAt = verifiedAt.String, testAt.String
	if warnings != "" {
		_ = json.Unmarshal([]byte(warnings), &r.Warnings)
	}
	return r, nil
}

// recordsByName は、記録を名前ごとに返す（新しい記録から）。
func (m *Manager) recordsByName(ctx context.Context) map[string][]archiveRecord {
	out := map[string][]archiveRecord{}
	if m.db == nil {
		return out
	}
	rows, err := m.db.Read().QueryContext(ctx, `SELECT `+recordColumns+` FROM backup_archive ORDER BY id DESC`)
	if err != nil {
		return out
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		if r, err := scanRecord(rows); err == nil {
			out[r.Name] = append(out[r.Name], r)
		}
	}
	return out
}

// pickRecord は、名前の記録のうち、いまのファイルの大きさと同じもの（新しいもの）を選ぶ。
// 2 つめの値は、名前の記録が 1 つでもあったか。
func pickRecord(recs []archiveRecord, size int64) (*archiveRecord, bool) {
	for i := range recs {
		if recs[i].Size == size {
			return &recs[i], true
		}
	}
	return nil, len(recs) > 0
}

// applyRecord は、一覧の 1 件に記録（状態・真正性・試しの復元・作ったときの注意）を付ける。
func applyRecord(a *Archive, recs []archiveRecord) {
	var r *archiveRecord
	hadAny := len(recs) > 0
	if a.Format == FormatStore {
		// 世代は、内容の記録の SHA-256（書き終えた印にある）で照らす
		r = recordBySHA(recs, a.SHA256)
	} else {
		r, hadAny = pickRecord(recs, a.SizeBytes)
	}
	if r == nil {
		if hadAny {
			a.State = StateBroken
			a.StateMessage = fmt.Sprintf("記録した大きさ（%s）と違います。壊れているか、書き換えられています。", humanBytes(uint64(recs[0].Size)))
			if a.Format == FormatStore {
				a.StateMessage = "記録した内容の記録（SHA-256）と違います。壊れているか、書き換えられています。"
			}
		}
		return
	}
	a.Recorded, a.SHA256, a.Authenticity, a.Warnings = true, r.SHA256, r.Authenticity, r.Warnings
	if a.Note == "" {
		a.Note = r.Note
	}
	if r.ArchiveCreatedAt != "" && !a.Readable {
		a.CreatedAt = r.ArchiveCreatedAt
	}
	if r.VerifyOK.Valid {
		a.CheckedAt = r.VerifiedAt
		if r.VerifyOK.Bool {
			a.State, a.StateMessage = StateOK, r.VerifyMessage
		} else {
			a.State, a.StateMessage = StateBroken, r.VerifyMessage
		}
	}
	if r.TestRestoreOK.Valid {
		a.TestRestore = &TestRestoreSummary{At: r.TestRestoredAt, OK: r.TestRestoreOK.Bool, Message: r.TestRestoreMessage}
	}
	a.Restorable = a.State == StateOK && a.TestRestore != nil && a.TestRestore.OK
}

func nullIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// saveRecord は、記録を書く（同じ名前と SHA-256 があれば、空でない項目だけを書き直す）。
func (m *Manager) saveRecord(ctx context.Context, r archiveRecord) {
	if m.db == nil || r.Name == "" || r.SHA256 == "" {
		return
	}
	if r.Origin == "" {
		r.Origin = "found"
	}
	warnings := ""
	if len(r.Warnings) > 0 {
		b, _ := json.Marshal(r.Warnings)
		warnings = string(b)
	}
	var verifyOK any
	if r.VerifyOK.Valid {
		verifyOK = boolInt(r.VerifyOK.Bool)
	}
	_, err := m.db.Write().ExecContext(ctx, `
        INSERT INTO backup_archive (name, sha256, size_bytes, encrypted, note, archive_created_at, key_id, origin, warnings, recorded_at,
            verified_at, verify_ok, verify_message, authenticity)
        VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
        ON CONFLICT(name, sha256) DO UPDATE SET
            size_bytes = excluded.size_bytes,
            encrypted = excluded.encrypted,
            note = CASE WHEN excluded.note <> '' THEN excluded.note ELSE backup_archive.note END,
            archive_created_at = CASE WHEN excluded.archive_created_at <> '' THEN excluded.archive_created_at ELSE backup_archive.archive_created_at END,
            key_id = CASE WHEN excluded.key_id <> '' THEN excluded.key_id ELSE backup_archive.key_id END,
            warnings = CASE WHEN excluded.warnings <> '' THEN excluded.warnings ELSE backup_archive.warnings END,
            verified_at = COALESCE(excluded.verified_at, backup_archive.verified_at),
            verify_ok = COALESCE(excluded.verify_ok, backup_archive.verify_ok),
            verify_message = CASE WHEN excluded.verified_at IS NOT NULL THEN excluded.verify_message ELSE backup_archive.verify_message END,
            authenticity = CASE WHEN excluded.authenticity <> '' THEN excluded.authenticity ELSE backup_archive.authenticity END`,
		r.Name, r.SHA256, r.Size, boolInt(r.Encrypted), r.Note, r.ArchiveCreatedAt, r.KeyID, r.Origin, warnings, timeutil.NowString(),
		nullIfEmpty(r.VerifiedAt), verifyOK, r.VerifyMessage, r.Authenticity)
	if err != nil {
		slog.Warn("バックアップの記録を残せませんでした", "name", r.Name, "error", err)
	}
}

// saveTestRestore は、試しの復元の結果を記録する。
func (m *Manager) saveTestRestore(ctx context.Context, base archiveRecord, res *TestRestoreResult) {
	if m.db == nil || res == nil {
		return
	}
	m.saveRecord(ctx, base)
	j, _ := json.Marshal(res)
	if _, err := m.db.Write().ExecContext(ctx, `
        UPDATE backup_archive SET test_restored_at = ?, test_restore_ok = ?, test_restore_message = ?, test_restore_json = ?
        WHERE name = ? AND sha256 = ?`, res.At, boolInt(res.OK), res.Message, string(j), base.Name, base.SHA256); err != nil {
		slog.Warn("試しの復元の結果を記録できませんでした", "name", base.Name, "error", err)
	}
}

// saveMedium は、バックアップを書いた媒体を記録する（交互の保管の目安）。
func (m *Manager) saveMedium(ctx context.Context, name, sum, kind, dir string, v VolumeInfo, sameDisk bool) {
	if m.db == nil {
		return
	}
	if _, err := m.db.Write().ExecContext(ctx, `
        INSERT INTO backup_medium_log (archive_name, sha256, kind, dir, volume_label, volume_serial, drive_kind, external, same_disk, written_at)
        VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		name, sum, kind, dir, v.Label, v.Serial, v.Kind, boolInt(v.External), boolInt(sameDisk), timeutil.NowString()); err != nil {
		slog.Warn("バックアップを書いた媒体を記録できませんでした", "name", name, "error", err)
	}
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// MediumUse は、1 つの媒体（ボリューム）へ最後に書いた記録。
type MediumUse struct {
	Serial   string `json:"serial"`
	Label    string `json:"label"`
	Kind     string `json:"kind"`
	External bool   `json:"external"`
	// SameDisk は、書いたときに業務データと同じ物理ディスクだったこと
	SameDisk bool   `json:"same_disk"`
	LastAt   string `json:"last_at"`
	LastName string `json:"last_name"`
	LastDir  string `json:"last_dir"`
	Writes   int    `json:"writes"`
}

// MediaHistory は、媒体ごとの最後の書き込みを新しい順に返す（2 台の媒体を交互に使うときの目安）。
func (m *Manager) MediaHistory(ctx context.Context) []MediumUse {
	out := []MediumUse{}
	if m.db == nil {
		return out
	}
	rows, err := m.db.Read().QueryContext(ctx, `
        SELECT volume_serial, COUNT(*), MAX(id) FROM backup_medium_log
        WHERE volume_serial <> '' GROUP BY volume_serial ORDER BY MAX(id) DESC LIMIT 10`)
	if err != nil {
		return out
	}
	type head struct {
		serial string
		writes int
		lastID int64
	}
	var heads []head
	for rows.Next() {
		var h head
		if err := rows.Scan(&h.serial, &h.writes, &h.lastID); err == nil {
			heads = append(heads, h)
		}
	}
	_ = rows.Close()
	for _, h := range heads {
		var u MediumUse
		var ext, same int
		err := m.db.Read().QueryRowContext(ctx, `
            SELECT volume_serial, volume_label, drive_kind, external, same_disk, written_at, archive_name, dir
            FROM backup_medium_log WHERE id = ?`, h.lastID).
			Scan(&u.Serial, &u.Label, &u.Kind, &ext, &same, &u.LastAt, &u.LastName, &u.LastDir)
		if err != nil {
			continue
		}
		u.External, u.SameDisk, u.Writes = ext == 1, same == 1, h.writes
		out = append(out, u)
	}
	return out
}

// LastOffline は、業務データと別の媒体（外付け・別の物理ディスク）へ最後に書いた記録を返す（無ければ nil）。
func (m *Manager) LastOffline(ctx context.Context) *MediumUse {
	for _, u := range m.MediaHistory(ctx) {
		if !u.SameDisk {
			u := u
			return &u
		}
	}
	return nil
}

// ---------------------------------------------------------------------------
// 最後の実行・最後の復元（app_setting）
// ---------------------------------------------------------------------------

const (
	settingLastRun     = "backup.last_run"
	settingLastRestore = "backup.last_restore"
)

// RunRecord は、最後にバックアップを作った結果（自動・手動）。
type RunRecord struct {
	At string `json:"at"`
	// Seq は、この起動のあいだの通し番号（同じ秒の 2 つの記録を見分ける。前の起動の記録は 0 のことがある）
	Seq       int64  `json:"seq,omitempty"`
	Kind      string `json:"kind"`
	OK        bool   `json:"ok"`
	Name      string `json:"name,omitempty"`
	ErrorKind string `json:"error_kind,omitempty"`
	Problem   string `json:"problem,omitempty"`
	Remedy    string `json:"remedy,omitempty"`
	// Warnings は、作れたが気をつけること（古い世代を消せなかったなど）
	Warnings []string `json:"warnings,omitempty"`
	// TestRestoreOK は、作った直後の試しの復元の結果（しなかったときは nil）
	TestRestoreOK      *bool  `json:"test_restore_ok,omitempty"`
	TestRestoreMessage string `json:"test_restore_message,omitempty"`
}

func (m *Manager) setting(ctx context.Context, key string) string {
	if m.db == nil {
		return ""
	}
	var v string
	_ = m.db.Read().QueryRowContext(ctx, `SELECT value FROM app_setting WHERE key = ?`, key).Scan(&v)
	return v
}

func (m *Manager) setSetting(ctx context.Context, key, value string) {
	if m.db == nil {
		return
	}
	if _, err := m.db.Write().ExecContext(ctx, `
        INSERT INTO app_setting (key, value, updated_at) VALUES (?, ?, ?)
        ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`,
		key, value, timeutil.NowString()); err != nil {
		slog.Warn("バックアップの状態を記録できませんでした", "key", key, "error", err)
	}
}

func (m *Manager) deleteSetting(ctx context.Context, key string) {
	if m.db == nil {
		return
	}
	if _, err := m.db.Write().ExecContext(ctx, `DELETE FROM app_setting WHERE key = ?`, key); err != nil {
		slog.Warn("バックアップの決めを消せませんでした", "key", key, "error", err)
	}
}

func (m *Manager) saveLastRun(ctx context.Context, r RunRecord) {
	b, _ := json.Marshal(r)
	m.setSetting(ctx, settingLastRun, string(b))
}

// noteRunTest は、最後に作った結果に、直後の試しの復元の結果を書き足す。
func (m *Manager) noteRunTest(ctx context.Context, res *TestRestoreResult, err error) {
	r := m.LastRun(ctx)
	if r == nil {
		return
	}
	ok := err == nil && res != nil && res.OK
	r.TestRestoreOK = &ok
	switch {
	case err != nil:
		r.TestRestoreMessage = "試しの復元をできませんでした: " + err.Error()
	case res != nil:
		r.TestRestoreMessage = res.Message
	}
	m.saveLastRun(ctx, *r)
}

// settingBackupDir は、画面で決めた保存先（app_setting）。
const settingBackupDir = "backup.dir"

// AfterRestore は、復元の結果を記録し、別の PC・別の業務データの場所で作ったバックアップから戻したときは、
// この PC に無い保存先の決め（元の PC 固有のパス）を既定に戻す（DB を開いたあと、保存先を読む前に呼ぶ）。
// 操作履歴・お知らせに書くことを返す。
func (m *Manager) AfterRestore(ctx context.Context, res *RestoreResult) []string {
	if res == nil {
		return nil
	}
	var notes []string
	if res.OK && res.OtherPlace {
		if dir := m.setting(ctx, settingBackupDir); dir != "" {
			if st, err := os.Stat(dir); err != nil || !st.IsDir() {
				m.deleteSetting(ctx, settingBackupDir)
				notes = append(notes, "バックアップの保存先の決め（"+dir+"）は、この PC に無いため、既定の保存先に戻しました。")
			}
		}
		// **封じて保存してある秘密は、封じた PC でしか開けない**（secretbox）。DB は戻っても、これらは戻らない。
		// 気づくのは「使おうとしたとき」なので、戻した直後に入れ直してもらう
		notes = append(notes, "別の PC（または別の業務データの場所）で作ったバックアップから戻しました。"+
			"次の設定は、封をした PC でしか開けないため、この PC で入れ直してください: "+
			"①「保存・バックアップ設定」でバックアップの暗号化のパスフレーズを決め直す・"+
			"②「連携」の給与・会計ソフトのシークレットを入れ直して、認可をやり直す・"+
			"③「社外送信の設定」のメールサーバーの合言葉を入れ直す。"+
			"入れ直すまで、その機能だけが止まります（ほかの画面は使えます）。")
	}
	res.Steps = append(res.Steps, notes...)
	m.SaveLastRestore(ctx, res)
	return notes
}

// LastRun は、最後にバックアップを作った結果を返す（まだなら nil）。
func (m *Manager) LastRun(ctx context.Context) *RunRecord {
	raw := m.setting(ctx, settingLastRun)
	if raw == "" {
		return nil
	}
	var r RunRecord
	if json.Unmarshal([]byte(raw), &r) != nil {
		return nil
	}
	return &r
}

// SaveLastRestore は、最後の復元の結果を記録する（起動の組み立てで、DB を開いたあとに呼ぶ）。
func (m *Manager) SaveLastRestore(ctx context.Context, r *RestoreResult) {
	if r == nil {
		return
	}
	b, _ := json.Marshal(r)
	m.setSetting(ctx, settingLastRestore, string(b))
}

// LastRestore は、最後の復元の結果を返す（まだなら nil）。
func (m *Manager) LastRestore(ctx context.Context) *RestoreResult {
	raw := m.setting(ctx, settingLastRestore)
	if raw == "" {
		return nil
	}
	var r RestoreResult
	if json.Unmarshal([]byte(raw), &r) != nil {
		return nil
	}
	return &r
}
