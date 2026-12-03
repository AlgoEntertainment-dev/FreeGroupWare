package server

import (
	"errors"
	"net/http"
	"strings"

	"gyomu/app/internal/audit"
	"gyomu/app/internal/backup"
	"gyomu/app/internal/httpx"
)

type backupSettingsRequest struct {
	BackupDir string `json:"backup_dir"`
}

// handleUpdateBackupSettings はバックアップの保存先を変更する（前からある口。画面は PUT /api/backups/destination を使う）。
//
// 保存先が壊れていても業務サーバーは起動するため、管理者はここから直せる。新しい口（handlers_backup_destination.go）と同じ守り
// （親機の画面から・管理者・直前の再認証）と、同じ確かめ（場所の形・置けない場所・媒体の種類・空き・書き込み・読み戻し・名前の付け替え）で
// 変える。子機・社内 LAN・VPN からの要求は断る。取り外せる媒体（USB・外付け）も選べる
// （業務データの保存場所の決まりとは別）。業務データと同じ物理ディスクなら、切り替えたうえで注意を返す。
func (s *Server) handleUpdateBackupSettings(w http.ResponseWriter, r *http.Request) error {
	if err := s.requireParentPCAdmin(r); err != nil {
		return err
	}
	var req backupSettingsRequest
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	dir := strings.TrimSpace(req.BackupDir)
	if dir == "" {
		return httpx.UnprocessableEntity("保存先を入力してください。").
			WithField("backup_dir", "例: D:\\バックアップ（外付けドライブなど）")
	}
	return s.changeBackupDestination(w, r, dir, "settings")
}

type backupProtectionRequest struct {
	Encrypt bool `json:"encrypt"`
	// Passphrase は新しいパスフレーズ（空なら、いまのパスフレーズのまま）。PassphraseConfirm は確かめのためのもう 1 回
	Passphrase        string `json:"passphrase"`
	PassphraseConfirm string `json:"passphrase_confirm"`
}

// handleUpdateBackupProtection は、自動のバックアップ（と復元の前の退避・AI の変更の直前の写し）を暗号化するかと、
// パスフレーズを決める。パスフレーズは DPAPI で封をして業務データの場所に置く（平文ではどこにも書かない。答え・操作履歴・ログにも出さない）。
func (s *Server) handleUpdateBackupProtection(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()

	var req backupProtectionRequest
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	if req.Passphrase != req.PassphraseConfirm {
		return httpx.UnprocessableEntity("パスフレーズが一致しません。").
			WithField("passphrase_confirm", "同じパスフレーズを 2 回入れてください。")
	}
	before := s.backup.ProtectionStatus()
	st, err := s.backup.SetProtection(req.Encrypt, req.Passphrase)
	if err != nil {
		if be := backup.AsError(err); be != nil {
			return httpx.UnprocessableEntity(be.Message).WithField("passphrase", be.Message)
		}
		return err
	}
	label := "しない"
	if st.Encrypt {
		label = "する"
	}
	e := auditEntryBase(r)
	e.Action = audit.ActionSettingUpdate
	e.TargetType = "backup"
	e.Summary = "バックアップの暗号化を「" + label + "」にしました"
	if req.Passphrase != "" {
		e.Summary += "（パスフレーズを決め直しました）"
	}
	e.Detail = map[string]any{"encrypt": st.Encrypt, "encrypt_before": before.Encrypt, "passphrase_changed": req.Passphrase != ""}
	audit.Record(ctx, s.db.Write(), e)

	msg := "バックアップの暗号化を「" + label + "」にしました。"
	if st.Encrypt {
		msg += "パスフレーズを忘れると、暗号化したバックアップから戻せません。紙に書いて金庫に入れるなど、パソコンとは別の場所に控えてください。"
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "protection": st, "message": msg})
	return nil
}

// handleCheckBackupHealth は保存先をもう一度確認する。
func (s *Server) handleCheckBackupHealth(w http.ResponseWriter, r *http.Request) error {
	h := s.backup.CheckHealth()
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"health": h, "placement": s.backup.Placement()})
	return nil
}

// ---------------------------------------------------------------------------
// 復旧の合言葉を、台の外へ取り出す
// ---------------------------------------------------------------------------

type secretExportRequest struct {
	// Reason は、なぜ取り出すか（記録に残す）。Where は、どこへ保管するか（金庫 など）
	Reason string `json:"reason"`
	Where  string `json:"where"`
	// Confirm は、「平文の合言葉が台の外へ出ること」を承知していること
	Confirm bool `json:"confirm"`
}

// handleExportRecoverySecret は、バックアップの暗号の合言葉を、台の外へ取り出す。
//
// **いちばん危ない操作**（平文の秘密が台の外へ出る）なので、守りを 4 つ重ねる:
//
//  1. 権限     … バックアップから復元できる人だけ（routes.go の rbac.PermBackupRestore）
//  2. 再認証   … 直前にパスワードを入れ直した人だけ（5 分。requireFreshAuth）
//  3. 記録     … 誰が・いつ・どの会社の・何を取り出したかを、操作履歴とこの台の記録に残す
//  4. 秘密を残さない … 合言葉は、**応答の 1 か所にだけ**入れる。操作履歴・ログ・記録には 1 文字も入れない
//     （backup.Secret は、%v でも JSON でも伏せる。ここでは Reveal() を 1 度だけ呼ぶ）
func (s *Server) handleExportRecoverySecret(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	if err := s.requireFreshAuth(r); err != nil {
		return err
	}
	var req secretExportRequest
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	p := principalFrom(ctx)
	out, err := s.backup.ExportRecoveryPassphrase(ctx, backup.SecretExportRequest{
		Actor: p.LoginID, ActorID: p.UserID, Reason: req.Reason, Where: req.Where, Confirmed: req.Confirm})
	switch {
	case errors.Is(err, backup.ErrNothingToExport):
		return &httpx.APIError{Status: http.StatusConflict, Code: "backup_not_encrypted",
			Message: "この会社は、バックアップを暗号化していないため、取り出す合言葉がありません。",
			Remedy:  "「バックアップの暗号化」を入にすると、合言葉が決まります。"}
	case err != nil:
		return backupAPIError(err)
	}
	// 記録に残すのは「誰が・いつ・何を」だけ（合言葉そのものは入れない）
	e := auditEntryBase(r)
	e.Action = audit.ActionBackupSecretExport
	e.TargetType = "backup"
	e.Summary = "復旧の合言葉（バックアップの暗号のパスフレーズ）を台の外へ取り出しました（理由: " + out.Record.Reason + "）"
	e.Detail = map[string]any{"kind": out.Record.Kind, "reason": out.Record.Reason,
		"where": out.Record.Where, "key_id": out.Record.KeyID, "passphrase_set_at": out.Record.PassphraseSetAt}
	audit.Record(ctx, s.db.Write(), e)

	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"ok": true, "record": out.Record, "note": out.Note,
		// **ここだけが、合言葉そのものを出す場所**（画面は控えを残さず、閉じたら消える）
		"passphrase": out.Passphrase.Reveal(),
		"escrow":     s.backup.RecoverySecretEscrow(ctx),
	})
	return nil
}

// handleRecoverySecretEscrow は、復旧の合言葉が台の外に保管されているかを返す（**合言葉は返さない**）。
func (s *Server) handleRecoverySecretEscrow(w http.ResponseWriter, r *http.Request) error {
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"escrow": s.backup.RecoverySecretEscrow(r.Context())})
	return nil
}
