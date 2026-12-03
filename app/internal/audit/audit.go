// Package audit は操作履歴（監査ログ）の記録を担う。
//
// 監査ログは追記専用である。DB のトリガで UPDATE / DELETE を拒否しているため、
// アプリの経路に関係なく改竄できない。
//
// 記録内容に秘密情報を含めないこと。Detail に渡した値は Redact で
// 既知の秘密情報キーを伏せてから保存する。
package audit

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"

	"gyomu/app/internal/store"
	"gyomu/app/internal/timeutil"
)

// 操作の種類。文字列を散らさないため定数で持つ。
const (
	ActionCreate = "create"
	ActionUpdate = "update"
	ActionDelete = "delete"

	ActionLoginSuccess = "login_success"
	ActionLoginFailure = "login_failure"
	ActionLoginLocked  = "login_locked"
	ActionLogout       = "logout"
	// ActionSessionRevoke は、ログイン中の端末の解除（本人が 1 台・ほかの端末すべて／管理者がその人のすべて）。
	ActionSessionRevoke = "session_revoke"

	ActionPasswordChange = "password_change"
	ActionPasswordReset  = "password_reset"
	ActionUserActivate   = "user_activate"
	ActionUserDeactivate = "user_deactivate"
	// ActionAccessUpdate は、人ごとの使える機能の変更（役割の設定を引き継ぐ／この人だけ個別に設定する）。
	ActionAccessUpdate = "access_update"

	ActionApprovalSubmit   = "approval_submit"
	ActionApprovalApprove  = "approval_approve"
	ActionApprovalReturn   = "approval_return"
	ActionApprovalReject   = "approval_reject"
	ActionApprovalWithdraw = "approval_withdraw"
	ActionApprovalReopen   = "approval_reopen"

	ActionSettingUpdate = "setting_update"
	ActionModuleEnable  = "module_enable"
	ActionModuleDisable = "module_disable"
	ActionNetworkUpdate = "network_update"

	ActionBackupCreate  = "backup_create"
	ActionBackupRestore = "backup_restore"
	// ActionBackupVerify はバックアップの確かめ（中身の確かめ・試しの復元・別の媒体へ写す）
	ActionBackupVerify = "backup_verify"
	// ActionBackupSecretExport は、復旧の合言葉（バックアップの暗号のパスフレーズ）を台の外へ取り出したこと
	//。**残すのは「誰が・いつ・どの会社の・何を」だけ。合言葉そのものは 1 文字も残さない**
	ActionBackupSecretExport = "backup_secret_export"
	ActionExport             = "export"
	ActionSetupComplete      = "setup_complete"

	// ActionFileReject は、受け取ったファイルを、形式・ウイルスの検査で受け付けなかったこと。
	ActionFileReject = "file_reject"

	// アプリの更新: 確かめた結果・入れ替えを始めた（または本番の更新が無効で止めた）・起動のときに確かめた結果
	ActionAppUpdateCheck   = "app_update_check"
	ActionAppUpdateInstall = "app_update_install"
	ActionAppUpdateResult  = "app_update_result"
	// アプリの更新の予定・取りやめ・あとで・進み具合（知らせ・止めた・待った・バックアップ・延ばした）・決め・前の版に戻した・
	// 版が変わった
	ActionAppUpdateSchedule = "app_update_schedule"
	ActionAppUpdateCancel   = "app_update_cancel"
	ActionAppUpdateSnooze   = "app_update_snooze"
	ActionAppUpdateStep     = "app_update_step"
	ActionAppUpdateSettings = "app_update_settings"
	ActionAppUpdateRollback = "app_update_rollback"
	ActionAppVersionChange  = "app_version_change"

	// 社内メール。記録するのはメールの ID・宛先の数・添付の数と大きさだけ（件名・本文・添付の中身と名前は写さない）
	ActionMailDraftCreate      = "mail_draft_create"
	ActionMailDraftSave        = "mail_draft_save"
	ActionMailDraftDelete      = "mail_draft_delete"
	ActionMailSend             = "mail_send"
	ActionMailReply            = "mail_reply"
	ActionMailReplyAll         = "mail_reply_all"
	ActionMailSendAll          = "mail_send_all"
	ActionMailAttachmentAdd    = "mail_attachment_add"
	ActionMailAttachmentDelete = "mail_attachment_delete"
	ActionMailTrash            = "mail_trash"
	ActionMailRestore          = "mail_restore"
	ActionMailPurgeOwn         = "mail_purge_own"
	ActionMailPurgeCompany     = "mail_purge_company"
	ActionMailAuditView        = "mail_audit_view"
	ActionMailRetention        = "mail_retention_update"
	ActionMailSettings         = "mail_settings_update"
	ActionMailCleanup          = "mail_cleanup"
	// ActionSearchReindex は、横断検索の索引の作り直しを始めたこと（検索そのものは記録しない）。
	ActionSearchReindex = "search_reindex"
	// 削除の決まり: ごみ箱から戻した・完全に削除した・再認証（成功・失敗）・会社のデータの全消去
	ActionTrashRestore  = "trash_restore"
	ActionTrashPurge    = "trash_purge"
	ActionReauthSuccess = "reauth_success"
	ActionReauthFailure = "reauth_failure"
	ActionCompanyErase  = "company_erase"
	// ActionMigrationRefused は、前の版のクラウド連携の移行の番号の引き換えを断ったこと（古い操作履歴の読み取り用）
	ActionMigrationRefused = "migration_refused"

	// 電子取引データの保存。登録・訂正・ファイルの差し替え・削除・税務調査用の一括出力。
	// 記録するのは、記録の ID・取引先・取引年月日・理由・ファイルのハッシュだけ（中身は写さない）
	ActionEtransRegister = "etrans_register"
	ActionEtransCorrect  = "etrans_correct"
	ActionEtransReplace  = "etrans_replace"
	ActionEtransDelete   = "etrans_delete"
	ActionEtransExport   = "etrans_export"
	ActionEtransView     = "etrans_view"

	// 帳票の社外送信と社外通知。記録するのは、宛先・帳票の種類と番号・送った版（写しの SHA-256）・
	// 結果だけ（本文・添付の中身は写さない）
	ActionOutboundSettings = "outbound_settings_update"
	ActionOutboundSend     = "outbound_send"
	ActionOutboundSuppress = "outbound_suppress"
	ActionOutboundRelease  = "outbound_suppress_release"
	ActionOutboundNotice   = "outbound_notice_update"
)

// Entry は 1 件の監査ログ。
type Entry struct {
	ActorUserID  *int64
	ActorLoginID string
	Action       string
	TargetType   string
	TargetID     *int64
	// Summary は日本語の要約。一覧にそのまま表示する。
	Summary string
	// Detail は変更前後などの補足。JSON へ変換して保存する。
	// 秘密情報は Redact により自動的に伏せられるが、
	// そもそも渡さないことが望ましい。
	Detail    any
	IP        string
	UserAgent string
	RequestID string
	// Outcome は成否（OutcomeSuccess / OutcomeFailure）。空なら成功として扱う。
	// 断られた操作を残すのは、ユーザーの管理の「変える操作」だけ（server/routes.go）。
	Outcome string
}

// 成否（2026-09-19 の持ち主の判断）。
const (
	// OutcomeSuccess は、やり終えた操作。
	OutcomeSuccess = "success"
	// OutcomeFailure は、断られた操作（権限・範囲・決まりで止めた）。
	OutcomeFailure = "failure"
)

// secretKeyHints は、値を伏せるべきキーの手がかり。
var secretKeyHints = []string{
	"password", "passwd", "pwd", "secret", "token", "apikey", "api_key",
	"authorization", "cookie", "session", "hash", "salt", "private_key",
	"credential", "passphrase",
}

func isSecretKey(key string) bool {
	k := strings.ToLower(key)
	for _, hint := range secretKeyHints {
		if strings.Contains(k, hint) {
			return true
		}
	}
	return false
}

// Redact は map / スライスを再帰的にたどり、秘密情報らしきキーの値を伏せる。
//
// 監査ログとアプリログの両方から使う。ここを通していない値を
// ログへ書かないこと。
func Redact(v any) any {
	switch val := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(val))
		for k, item := range val {
			if isSecretKey(k) {
				out[k] = "***"
				continue
			}
			out[k] = Redact(item)
		}
		return out
	case []any:
		out := make([]any, len(val))
		for i, item := range val {
			out[i] = Redact(item)
		}
		return out
	default:
		return v
	}
}

// marshalDetail は Detail を JSON 文字列へ変換する。
func marshalDetail(detail any) string {
	if detail == nil {
		return ""
	}
	// 一度 JSON を経由して map[string]any へ落とし、構造体でも伏せ字が効くようにする
	raw, err := json.Marshal(detail)
	if err != nil {
		return fmt.Sprintf(`{"error":"詳細を記録できませんでした: %s"}`, err)
	}
	var generic any
	if err := json.Unmarshal(raw, &generic); err != nil {
		return string(raw)
	}
	cleaned, err := json.Marshal(Redact(generic))
	if err != nil {
		return string(raw)
	}
	const maxDetail = 8000 // 極端に大きい値でログを圧迫しない
	s := string(cleaned)
	if len(s) > maxDetail {
		s = s[:maxDetail] + `…(省略)`
	}
	return s
}

// 記録する文の長さの上限（バイト）。接続元が決められる文（User-Agent・要求の番号・失敗したログインの ID など）で、
// 操作履歴を大きくされないようにする（操作履歴は消せないため）。Detail は marshalDetail で 8000 文字まで。
const (
	maxUserAgentBytes = 256
	maxShortTextBytes = 128 // 接続元の IP・要求の番号・ログイン ID・対象の種類
	maxSummaryBytes   = 2000
)

// clipText は、s を n バイト以内に縮める（文字の途中では切らない。縮めたら末尾に「…」を付け、それも含めて n バイト以内）。
func clipText(s string, n int) string {
	if len(s) <= n {
		return s
	}
	const mark = "…"
	cut := n - len(mark)
	if cut < 0 {
		cut = 0
	}
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + mark
}

// Write は監査ログを 1 件記録する。
//
// 業務更新と同じトランザクションで記録したい場合は q に *sql.Tx を渡す。
// そうすることで「業務データは更新されたが監査ログが無い」状態を防げる。
func Write(ctx context.Context, q store.Queryer, e Entry) error {
	if e.Action == "" {
		return fmt.Errorf("監査ログの action が空です")
	}
	e.UserAgent = clipText(e.UserAgent, maxUserAgentBytes)
	e.IP = clipText(e.IP, maxShortTextBytes)
	e.RequestID = clipText(e.RequestID, maxShortTextBytes)
	e.ActorLoginID = clipText(e.ActorLoginID, maxShortTextBytes)
	e.TargetType = clipText(e.TargetType, maxShortTextBytes)
	e.Summary = clipText(e.Summary, maxSummaryBytes)
	if e.Outcome == "" {
		e.Outcome = OutcomeSuccess
	}
	if e.Outcome != OutcomeSuccess && e.Outcome != OutcomeFailure {
		return fmt.Errorf("監査ログの outcome が不正です: %q", e.Outcome)
	}
	_, err := q.ExecContext(ctx, `
        INSERT INTO audit_log
            (occurred_at, actor_user_id, actor_login_id, action, target_type, target_id,
             summary, detail_json, ip, user_agent, request_id, outcome)
        VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		timeutil.NowString(), e.ActorUserID, e.ActorLoginID, e.Action, e.TargetType, e.TargetID,
		e.Summary, marshalDetail(e.Detail), e.IP, e.UserAgent, e.RequestID, e.Outcome)
	if err != nil {
		return fmt.Errorf("操作履歴を記録できません: %w", err)
	}
	return nil
}

// Record は監査ログを記録し、失敗しても呼び出し元の処理を止めない。
//
// ログイン失敗の記録など、「記録できなくても業務を継続すべき」場面で使う。
// 業務データの変更については Write を使い、失敗をトランザクションに反映すること。
func Record(ctx context.Context, q store.Queryer, e Entry) {
	_ = Write(ctx, q, e)
}

// ---------------------------------------------------------------------------
// 参照
// ---------------------------------------------------------------------------

// LogRow は監査ログの 1 行（画面表示用）。
type LogRow struct {
	ID           int64  `json:"id"`
	OccurredAt   string `json:"occurred_at"`
	ActorUserID  *int64 `json:"actor_user_id"`
	ActorLoginID string `json:"actor_login_id"`
	Action       string `json:"action"`
	ActionLabel  string `json:"action_label"`
	TargetType   string `json:"target_type"`
	TargetID     *int64 `json:"target_id"`
	Summary      string `json:"summary"`
	DetailJSON   string `json:"detail_json"`
	IP           string `json:"ip"`
	RequestID    string `json:"request_id"`
	// Outcome は成否（success / failure）。断られた操作は failure
	Outcome string `json:"outcome"`
}

// Query は監査ログの検索条件。
type Query struct {
	Action  string
	Actor   string
	Target  string
	From    string // YYYY-MM-DD
	To      string // YYYY-MM-DD
	Keyword string
	Limit   int
	Offset  int
	// Sort は並べ替えの指定（ListSort の項目。ゼロ値はいつもの並び順）。絞り込みの条件は変えない。
	Sort SortSpec
}

// List は監査ログを新しい順に返す。総件数も返す。
func List(ctx context.Context, q store.Queryer, cond Query) ([]LogRow, int, error) {
	where := []string{"1=1"}
	args := []any{}

	if cond.Action != "" {
		where = append(where, "action = ?")
		args = append(args, cond.Action)
	}
	if cond.Actor != "" {
		where = append(where, "actor_login_id = ?")
		args = append(args, cond.Actor)
	}
	if cond.Target != "" {
		where = append(where, "target_type = ?")
		args = append(args, cond.Target)
	}
	// 日付は日本時間の 1 日として比べる（記録の時刻は UTC。日本時間の 0 時〜翌日の 0 時を UTC に直す）。
	// 以前は UTC の 0 時で区切っていたため、日本時間の 0 時〜9 時の記録が前の日として扱われていた
	if cond.From != "" {
		if t, err := timeutil.ParseDate(cond.From, timeutil.JST); err == nil {
			where = append(where, "occurred_at >= ?")
			args = append(args, timeutil.Format(t))
		} else {
			where = append(where, "occurred_at >= ?")
			args = append(args, cond.From+"T00:00:00Z")
		}
	}
	if cond.To != "" {
		if t, err := timeutil.ParseDate(cond.To, timeutil.JST); err == nil {
			where = append(where, "occurred_at < ?")
			args = append(args, timeutil.Format(t.AddDate(0, 0, 1)))
		} else {
			where = append(where, "occurred_at <= ?")
			args = append(args, cond.To+"T23:59:59Z")
		}
	}
	if cond.Keyword != "" {
		// 要求の番号（request_id）には、画面の「問い合わせ番号」（X-Client-Request-Id）も入る。
		// 通信が切れて保存できたか分からないとき、管理者が問い合わせ番号で検索して、届いたかを確かめられる
		where = append(where, "(summary LIKE ? OR actor_login_id LIKE ? OR target_type LIKE ? OR request_id LIKE ?)")
		like := "%" + cond.Keyword + "%"
		args = append(args, like, like, like, like)
	}

	clause := strings.Join(where, " AND ")

	var total int
	if err := q.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM audit_log WHERE `+clause, args...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("操作履歴の件数を取得できません: %w", err)
	}

	limit := cond.Limit
	if limit <= 0 || limit > 500 {
		limit = 50
	}
	offset := cond.Offset
	if offset < 0 {
		offset = 0
	}

	rows, err := q.QueryContext(ctx, `
        SELECT id, occurred_at, actor_user_id, actor_login_id, action,
               target_type, target_id, summary, detail_json, ip, request_id, outcome
        FROM audit_log
        WHERE `+clause+`
        ORDER BY `+ListSort.OrderBy(cond.Sort)+`
        LIMIT ? OFFSET ?`, append(args, limit, offset)...)
	if err != nil {
		return nil, 0, fmt.Errorf("操作履歴を取得できません: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var list []LogRow
	for rows.Next() {
		var r LogRow
		if err := rows.Scan(&r.ID, &r.OccurredAt, &r.ActorUserID, &r.ActorLoginID, &r.Action,
			&r.TargetType, &r.TargetID, &r.Summary, &r.DetailJSON, &r.IP, &r.RequestID, &r.Outcome); err != nil {
			return nil, 0, err
		}
		r.ActionLabel = ActionLabel(r.Action)
		list = append(list, r)
	}
	return list, total, rows.Err()
}

// ActionLabel は操作の日本語表示名を返す。
func ActionLabel(action string) string {
	switch action {
	case ActionCreate:
		return "登録"
	case ActionUpdate:
		return "変更"
	case ActionDelete:
		return "削除"
	case ActionLoginSuccess:
		return "ログイン"
	case ActionLoginFailure:
		return "ログイン失敗"
	case ActionLoginLocked:
		return "ログインロック"
	case ActionLogout:
		return "ログアウト"
	case ActionPasswordChange:
		return "パスワード変更"
	case ActionPasswordReset:
		return "パスワード再設定"
	case ActionUserActivate:
		return "ユーザー有効化"
	case ActionUserDeactivate:
		return "ユーザー無効化"
	case ActionAccessUpdate:
		return "使える機能の変更"
	case ActionApprovalSubmit:
		return "申請"
	case ActionApprovalApprove:
		return "承認"
	case ActionApprovalReturn:
		return "差戻し"
	case ActionApprovalReject:
		return "却下"
	case ActionApprovalWithdraw:
		return "取下げ"
	case ActionApprovalReopen:
		return "再承認開始"
	case ActionSettingUpdate:
		return "設定変更"
	case ActionModuleEnable:
		return "モジュール有効化"
	case ActionModuleDisable:
		return "モジュール無効化"
	case ActionFileReject:
		return "ファイルの受け付けの拒否"
	case ActionNetworkUpdate:
		return "接続設定変更"
	case ActionBackupCreate:
		return "バックアップ作成"
	case ActionBackupRestore:
		return "バックアップ復元"
	case ActionBackupVerify:
		return "バックアップの確かめ"
	case ActionBackupSecretExport:
		return "復旧の合言葉の取り出し"
	case ActionAppUpdateCheck:
		return "アプリの更新の確認"
	case ActionAppUpdateInstall:
		return "アプリの更新の開始"
	case ActionAppUpdateResult:
		return "アプリの更新の結果"
	case ActionAppUpdateSchedule:
		return "アプリの更新の予定"
	case ActionAppUpdateCancel:
		return "アプリの更新の取りやめ"
	case ActionAppUpdateSnooze:
		return "アプリの更新をあとで"
	case ActionAppUpdateStep:
		return "アプリの更新の進み具合"
	case ActionAppUpdateSettings:
		return "アプリの更新の決め"
	case ActionAppUpdateRollback:
		return "アプリの更新を前の版に戻した"
	case ActionAppVersionChange:
		return "アプリの版が変わった"
	case ActionSearchReindex:
		return "検索の索引の作り直し"
	case ActionTrashRestore:
		return "ごみ箱から戻す"
	case ActionTrashPurge:
		return "完全削除"
	case ActionReauthSuccess:
		return "再認証"
	case ActionReauthFailure:
		return "再認証の失敗"
	case ActionCompanyErase:
		return "会社のデータの全消去"
	case ActionMigrationRefused:
		return "移行の番号の引き換えの拒否"
	case ActionEtransRegister:
		return "電子取引データの登録"
	case ActionEtransCorrect:
		return "電子取引データの訂正"
	case ActionEtransReplace:
		return "電子取引データの元ファイルの差し替え"
	case ActionEtransDelete:
		return "電子取引データの削除"
	case ActionEtransExport:
		return "電子取引データの税務調査用の出力"
	case ActionEtransView:
		return "電子取引データの元ファイルの表示・取り出し"
	case ActionExport:
		return "エクスポート"
	case ActionSetupComplete:
		return "初期設定完了"
	case ActionMailDraftCreate:
		return "社内メールの作成"
	case ActionMailDraftSave:
		return "社内メールの下書きの保存"
	case ActionMailDraftDelete:
		return "社内メールの下書きの削除"
	case ActionMailSend:
		return "社内メールの送信"
	case ActionMailReply:
		return "社内メールの返信"
	case ActionMailReplyAll:
		return "社内メールの全員に返信"
	case ActionMailSendAll:
		return "社内メールの全員宛て送信"
	case ActionMailAttachmentAdd:
		return "社内メールの添付の追加"
	case ActionMailAttachmentDelete:
		return "社内メールの添付の削除"
	case ActionMailTrash:
		return "社内メールをごみ箱へ"
	case ActionMailRestore:
		return "社内メールをごみ箱から戻す"
	case ActionMailPurgeOwn:
		return "社内メールを自分の箱から完全に消す"
	case ActionMailPurgeCompany:
		return "社内メールの会社全体からの完全削除"
	case ActionMailAuditView:
		return "社内メールの監査での閲覧"
	case ActionMailRetention:
		return "社内メールの保持の設定の変更"
	case ActionMailSettings:
		return "社内メールの上限の設定の変更"
	case ActionMailCleanup:
		return "社内メールの片付け"
	default:
		return action
	}
}
