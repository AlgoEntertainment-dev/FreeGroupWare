// Package recovery は、バックアップから戻したあとの「この PC に結び付くもの」を整える。
//
// 業務のデータ（会社・社員・権限・販売・勤怠・案件・在庫・社内メールと既読・予定と代理と参加者・共有資料・リンク・添付と過去の版・
// ごみ箱・操作履歴）は、バックアップのとおりに戻す。この PC に結び付くもの・一時的なものは、戻したデータから引き継がない:
//
//   - 同じ PC（戻す前の DB が、この業務データの場所にあった）: 保存先の決め・接続の設定は、戻す前の、この PC のもののまま
//     （業務のデータと一緒に前の時点へ戻さない）
//   - 新しい PC: ログインの失敗の記録・バックアップの実行の記録（元の PC のもの）・前の保存先を消す
//   - どちらでも: ログインのセッション（再認証の印を含む）・押し直しの控えを消す（みなさん、もう一度ログインする）
//
// バックアップの署名の鍵・暗号化のパスフレーズ（backup-protection.json）・社内 LAN の HTTPS の認証局（lan-https）は、
// そもそもバックアップに入らない（業務データの場所の、DB の外のファイル）。新しい PC では、使うときに作る。
package recovery

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"

	"gyomu/app/internal/audit"
	"gyomu/app/internal/backup"
	"gyomu/app/internal/notify"
	"gyomu/app/internal/rbac"
	"gyomu/app/internal/store"
	"gyomu/app/internal/timeutil"
)

// settingReport は、最後に戻したあとに行ったこと（app_setting）。
const settingReport = "recovery.last"

// pcBoundSettings は、この PC に結び付く設定（app_setting）。同じ PC で戻したときは、戻す前の値のままにする。
var pcBoundSettings = []string{
	"backup.dir", "backup.previous_dirs", "backup.last_run", "backup.last_success", "backup.encrypt_decided",
	"network.expose", "network.lan_acknowledged", "network.vpn_sources", "network.allowed_hosts", "network.https_enabled",
}

// newPCClearedSettings は、新しい PC では消す設定（保存先の実行の記録・前の保存先）。
var newPCClearedSettings = []string{"backup.last_run", "backup.last_success", "backup.previous_dirs"}

// PCState は、戻す前の DB から読んだ、この PC に結び付くもの。
type PCState struct {
	// Settings は、この PC に結び付く設定（あったものだけ）
	Settings map[string]string
}

// Capture は、いまの DB（戻す前）から、この PC に結び付くものを読む（DB が無ければ nil, nil。新しい PC の「バックアップから始める」）。
func Capture(ctx context.Context, dbPath string) (*PCState, error) {
	if _, err := os.Stat(dbPath); errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	db, err := store.Open(dbPath)
	if err != nil {
		return nil, err
	}
	defer func() { _ = db.Close() }()
	st := &PCState{Settings: map[string]string{}}
	for _, k := range pcBoundSettings {
		var v string
		switch err := db.Read().QueryRowContext(ctx, `SELECT value FROM app_setting WHERE key = ?`, k).Scan(&v); {
		case err == nil:
			st.Settings[k] = v
		case errors.Is(err, sql.ErrNoRows):
		default:
			return nil, err
		}
	}
	return st, nil
}

// Item は、戻したあとに行ったこと 1 つ（秘密の値は入れない）。
type Item struct {
	Key    string `json:"key"`
	Label  string `json:"label"`
	Detail string `json:"detail"`
}

// Report は、戻したあとに行ったこと（画面・操作履歴・お知らせに出す）。
type Report struct {
	At      string `json:"at"`
	Archive string `json:"archive"`
	// NewPC は、新しい PC（戻す前の DB が無かった）へ戻したこと
	NewPC bool `json:"new_pc"`
	// How は、同じ PC かを決めた根拠（prior: 戻す前の DB があった・none: 新しい PC）
	How string `json:"how"`
	// Reissued は消したもの、Kept はこの PC のままにしたもの、Cleared は片付けた一時的なもの、
	// NotInBackup はバックアップに入らないもの（この PC で作る）
	Reissued    []Item `json:"reissued"`
	Kept        []Item `json:"kept"`
	Cleared     []Item `json:"cleared"`
	NotInBackup []Item `json:"not_in_backup"`
}

// Apply は、戻したデータで DB を開けたあとに、この PC に結び付くものを整える（戻せなかったときは何もしない）。
// prior は、戻す前の DB から読んだもの（Capture。新しい PC・読めなかったときは nil）。
func Apply(ctx context.Context, db *store.DB, res *backup.RestoreResult, prior *PCState) (*Report, error) {
	if db == nil || res == nil || !res.OK {
		return nil, nil
	}
	now := timeutil.NowString()
	rep := &Report{At: now, Archive: res.Archive, Reissued: []Item{}, Kept: []Item{}, Cleared: []Item{}, NotInBackup: notInBackupItems()}
	if prior != nil {
		// 戻す前の DB が、この業務データの場所にあった（この PC で使っていた）: この PC のものを使う
		rep.How = "prior"
	} else {
		rep.NewPC, rep.How = true, "none"
	}

	err := db.Tx(ctx, func(tx *sql.Tx) error {
		n, err := execCount(ctx, tx, `DELETE FROM user_session`)
		if err != nil {
			return err
		}
		rep.Cleared = append(rep.Cleared, Item{Key: "sessions", Label: "ログインのセッション",
			Detail: fmt.Sprintf("%d 件を消しました（再認証の印も含みます）。みなさん、もう一度ログインしてください。", n)})
		if n, err = execCount(ctx, tx, `DELETE FROM request_key`); err != nil {
			return err
		}
		rep.Cleared = append(rep.Cleared, Item{Key: "request_keys", Label: "押し直しの控え（一時的な印）", Detail: fmt.Sprintf("%d 件を消しました。", n)})

		if !rep.NewPC {
			for _, k := range pcBoundSettings {
				v, ok := prior.Settings[k]
				if err := putSetting(ctx, tx, k, v, ok, now); err != nil {
					return err
				}
			}
			rep.Kept = append(rep.Kept, keptItems()...)
			return nil
		}
		for _, k := range newPCClearedSettings {
			if _, err := tx.ExecContext(ctx, `DELETE FROM app_setting WHERE key = ?`, k); err != nil {
				return err
			}
		}
		attempts, err := execCount(ctx, tx, `DELETE FROM login_attempt`)
		if err != nil {
			return err
		}
		// 認証の記録（ログインの失敗・ロックの解除・接続元をまとめる塩）と、
		// アカウントごとのロックの状態も、元の PC のものは持ち込まない
		for _, table := range []string{"auth_failure", "auth_unlock", "auth_source_salt", "auth_lock_state"} {
			n, err := execCount(ctx, tx, `DELETE FROM `+table)
			if err != nil {
				return err
			}
			attempts += n
		}
		rep.Reissued = append(rep.Reissued,
			Item{Key: "login_attempts", Label: "ログインの失敗の記録", Detail: fmt.Sprintf("元の PC のもの %d 件を消しました。", attempts)},
			Item{Key: "backup_runs", Label: "バックアップの実行の記録", Detail: "元の PC のものを消しました（この PC で作ったバックアップから、また記録します）。"},
		)
		return nil
	})
	if err != nil {
		return nil, err
	}
	saveJSON(ctx, db, settingReport, rep)
	record(ctx, db, rep)
	return rep, nil
}

// LastReport は、最後に戻したあとに行ったことを返す（無ければ nil）。
func LastReport(ctx context.Context, q store.Queryer) *Report {
	var r Report
	if !loadJSON(ctx, q, settingReport, &r) {
		return nil
	}
	return &r
}

// keptItems は、同じ PC に戻したときに、この PC のままにしたもの。
func keptItems() []Item {
	return []Item{
		{Key: "pc_settings", Label: "保存先の決め・接続の設定", Detail: "この PC のもののままです（前の時点へ戻しません）。"},
	}
}

// notInBackupItems は、そもそもバックアップに入らないもの（この PC で作る）。
func notInBackupItems() []Item {
	return []Item{
		{Key: "backup_keys", Label: "バックアップの署名の鍵・暗号化のパスフレーズ",
			Detail: "この PC の Windows の封で守り、バックアップには入れていません。新しい PC では、はじめのバックアップのときに鍵を作ります。暗号化を使うときは、パスフレーズを決め直してください。"},
		{Key: "lan_ca", Label: "社内 LAN の HTTPS の認証局の秘密鍵",
			Detail: "バックアップには入れていません。使うときは、この PC で作り直します（子機に、新しい認証局の証明書を入れ直してください）。"},
	}
}

// record は、操作履歴と管理者へのお知らせに残す（秘密の値は入れない）。
func record(ctx context.Context, db *store.DB, rep *Report) {
	keys := func(items []Item) []string {
		out := make([]string, 0, len(items))
		for _, it := range items {
			out = append(out, it.Key)
		}
		return out
	}
	summary := "バックアップから戻したあと、同じ PC のものを引き継ぎ、ログインのセッションを片付けました"
	if rep.NewPC {
		summary = "新しい PC へ復旧しました（元の PC のログインの失敗の記録・バックアップの実行の記録・セッションを引き継がずに片付けました）"
	}
	audit.Record(ctx, db.Write(), audit.Entry{Action: audit.ActionBackupRestore, TargetType: "recovery", Summary: summary,
		Detail: map[string]any{"archive": rep.Archive, "new_pc": rep.NewPC, "how": rep.How, "reissued": keys(rep.Reissued), "kept": keys(rep.Kept),
			"cleared": keys(rep.Cleared)}})
	if !rep.NewPC {
		return
	}
	_, _ = notify.Create(ctx, db.Write(), notify.New{
		Kind: notify.KindSystem, Severity: notify.SeverityInfo,
		Title:        "新しい PC へ復旧しました",
		Body:         "元の PC のログインの失敗の記録・バックアップの実行の記録を片付けました。バックアップの保存先を、この PC で決め直してください。くわしくは「保存・バックアップ設定」で確かめてください。",
		LinkPath:     "/settings/backup",
		SourceModule: "backup",
		RoleCodes:    []string{rbac.RoleCodeAdmin},
	})
}

// ---------------------------------------------------------------------------
// 補助
// ---------------------------------------------------------------------------

// putSetting は、設定を ok なら v にし、そうでなければ消す。
func putSetting(ctx context.Context, tx *sql.Tx, key, v string, ok bool, now string) error {
	if !ok {
		_, err := tx.ExecContext(ctx, `DELETE FROM app_setting WHERE key = ?`, key)
		return err
	}
	_, err := tx.ExecContext(ctx, `
        INSERT INTO app_setting (key, value, updated_at) VALUES (?, ?, ?)
        ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`, key, v, now)
	return err
}

func execCount(ctx context.Context, tx *sql.Tx, query string) (int64, error) {
	res, err := tx.ExecContext(ctx, query)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return n, nil
}

func saveJSON(ctx context.Context, db *store.DB, key string, v any) {
	b, err := json.Marshal(v)
	if err != nil {
		return
	}
	if _, err := db.Write().ExecContext(ctx, `
        INSERT INTO app_setting (key, value, updated_at) VALUES (?, ?, ?)
        ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`, key, string(b), timeutil.NowString()); err != nil {
		slog.Warn("復旧の記録を残せませんでした", "key", key, "error", err)
	}
}

func loadJSON(ctx context.Context, q store.Queryer, key string, dst any) bool {
	var raw string
	if err := q.QueryRowContext(ctx, `SELECT value FROM app_setting WHERE key = ?`, key).Scan(&raw); err != nil || raw == "" {
		return false
	}
	return json.Unmarshal([]byte(raw), dst) == nil
}
