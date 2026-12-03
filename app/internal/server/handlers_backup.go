package server

// バックアップ: 一覧・作る・確かめる・試しの復元・別の媒体へ写す・復元の準備と取り消し。
// 失敗は、原因（Message）と直し方（Remedy）を分けて返す（backup.Error の種類で分ける）。
// パスフレーズは、操作履歴・ログ・答えに出さない。

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"gyomu/app/internal/audit"
	"gyomu/app/internal/backup"
	"gyomu/app/internal/filescan"
	"gyomu/app/internal/httpx"
	"gyomu/app/internal/notify"
	"gyomu/app/internal/rbac"
	"gyomu/app/internal/timeutil"
)

// backupAPIError は、バックアップの失敗を、画面に出す誤り（原因と直し方）にする。
func backupAPIError(err error) error {
	be := backup.AsError(err)
	if be == nil {
		return err
	}
	status, code := http.StatusUnprocessableEntity, "backup_failed"
	switch be.Kind {
	case backup.KindPassphrase:
		code = "backup_passphrase"
	case backup.KindNoPassphrase:
		status, code = http.StatusConflict, "backup_no_passphrase"
	case backup.KindUnverified:
		status, code = http.StatusConflict, "backup_unverified"
	case backup.KindBroken:
		code = "backup_broken"
	case backup.KindTooNew:
		code = "backup_too_new"
	case backup.KindInvalid:
		code = "backup_invalid"
	case backup.KindNoSpace:
		status, code = http.StatusServiceUnavailable, "backup_no_space"
	case backup.KindDenied, backup.KindMissing, backup.KindMedia, backup.KindReadBack:
		status, code = http.StatusServiceUnavailable, "backup_dir_problem"
	}
	// 業務データの場所での失敗（作業領域・復元の作業領域・展開）は、保存先の問題と分ける（保存先を変えても直らない）
	if be.Place == backup.PlaceData && be.Kind != backup.KindBroken {
		status, code = http.StatusServiceUnavailable, "data_dir_problem"
	}
	return &httpx.APIError{Status: status, Code: code, Message: be.Error(), Remedy: be.Remedy}
}

// backupWarning は、ホームと「保存・バックアップ設定」に出す注意。
type backupWarning struct {
	Kind    string `json:"kind"`
	Tone    string `json:"tone"` // warn・danger
	Title   string `json:"title"`
	Message string `json:"message"`
	Remedy  string `json:"remedy,omitempty"`
}

// offlineStaleDays は、別の媒体へ最後に取ってから、交互の保管を促すまでの日数。
const offlineStaleDays = 14

// backupWarnings は、バックアップの注意（暗号化の決め・同じディスク・最後の実行・復元の結果・別の媒体へ取った日）を集める。
func (s *Server) backupWarnings(ctx context.Context) []backupWarning {
	out := []backupWarning{}
	if s.backup == nil {
		return out
	}
	if st := s.backup.ProtectionStatus(); st.Problem != "" {
		tone := "warn"
		if st.Encrypt && !st.Ready {
			tone = "danger"
		}
		out = append(out, backupWarning{Kind: "protection", Tone: tone, Title: "バックアップの暗号化の決めに問題があります", Message: st.Problem, Remedy: st.Remedy})
	}
	// 復旧の合言葉が、失う台の中にしか無い
	if es := s.backup.RecoverySecretEscrow(ctx); es.AtRisk {
		out = append(out, backupWarning{Kind: "escrow", Tone: "danger",
			Title: es.Label, Message: es.Message, Remedy: es.Remedy})
	}
	sameDisk := false
	if pl := s.backup.Placement(); pl.SameDisk {
		sameDisk = true
		out = append(out, backupWarning{Kind: "same_disk", Tone: "warn", Title: "バックアップが業務データと同じディスクにあります", Message: pl.Warning})
	}
	if lr := s.backup.LastRun(ctx); lr != nil {
		switch {
		case !lr.OK:
			out = append(out, backupWarning{Kind: "last_run", Tone: "danger", Title: "最後のバックアップに失敗しました", Message: lr.Problem, Remedy: lr.Remedy})
		case lr.TestRestoreOK != nil && !*lr.TestRestoreOK:
			out = append(out, backupWarning{Kind: "test_restore", Tone: "warn", Title: "最後のバックアップの試しの復元で問題が見つかりました", Message: lr.TestRestoreMessage,
				Remedy: "「保存されているバックアップ」の一覧で、状態を確かめてください。"})
		case len(lr.Warnings) > 0:
			out = append(out, backupWarning{Kind: "last_run_warning", Tone: "warn", Title: "バックアップは作れましたが、注意があります", Message: strings.Join(lr.Warnings, " ")})
		}
	}
	if rr := s.backup.LastRestore(ctx); rr != nil && rr.RolledBack {
		if at, err := timeutil.Parse(rr.At); err == nil && timeutil.Now().Sub(at) < 7*24*time.Hour {
			out = append(out, backupWarning{Kind: "restore_rolled_back", Tone: "danger", Title: "バックアップから復元できませんでした（元のデータに戻しました）",
				Message: rr.Message + " " + strings.Join(rr.Problems, " ")})
		}
	}
	if !sameDisk {
		if off := s.backup.LastOffline(ctx); off != nil {
			if at, err := timeutil.Parse(off.LastAt); err == nil && timeutil.Now().Sub(at) > offlineStaleDays*24*time.Hour {
				out = append(out, backupWarning{Kind: "offline_stale", Tone: "warn",
					Title:   fmt.Sprintf("別の媒体へのバックアップが %d 日より前です", offlineStaleDays),
					Message: "最後に業務データと別の媒体へ取ったのは " + off.LastAt + "（" + mediumLabel(*off) + "）です。2 台の媒体を交互につないで取り、外した媒体は親機から離れた場所に保管してください。"})
			}
		}
	}
	return out
}

func mediumLabel(u backup.MediumUse) string {
	name := u.Label
	if name == "" {
		name = "名前なし"
	}
	return name + "・" + u.Serial
}

func (s *Server) handleListBackups(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	list, err := s.backup.List()
	if err != nil {
		return err
	}
	if list == nil {
		list = []backup.Archive{}
	}
	policy, source := s.backup.Retention()
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		// 形式（store: 世代の置き場・archive: 前の形式）と、世代を残す決まり（source: screen 画面・config 設定ファイル・default 既定）
		"store_format":     s.backup.Format(),
		"retention":        map[string]any{"policy": policy, "source": source},
		"items":            list,
		"total":            len(list),
		"backup_dir":       s.backup.BackupDir(),
		"health":           s.backup.Health(),
		"restore_pending":  s.backup.HasPendingRestore(),
		"pending_restore":  s.backup.PendingRestore(),
		"keep_generations": s.cfg.Backup.KeepGenerations,
		"auto_enabled":     s.cfg.Backup.Enabled,
		"auto_time":        s.cfg.Backup.DailyAt,
		"placement":        s.backup.Placement(),
		"protection":       s.backup.ProtectionStatus(),
		// 復旧の合言葉が台の外にあるか（**秘密は入れない**）
		"escrow":                s.backup.RecoverySecretEscrow(ctx),
		"last_run":              s.backup.LastRun(ctx),
		"last_restore":          s.backup.LastRestore(ctx),
		"last_offline":          s.backup.LastOffline(ctx),
		"media":                 s.backup.MediaHistory(ctx),
		"warnings":              s.backupWarnings(ctx),
		"min_passphrase_length": backup.MinPassphraseLength,
	})
	return nil
}

type createBackupRequest struct {
	Note string `json:"note"`
	// Passphrase が指定されたら、そのパスフレーズで暗号化する（空なら「保存・バックアップ設定」の暗号化の決めに従う）。
	Passphrase string `json:"passphrase"`
}

func (s *Server) handleCreateBackup(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()

	var req createBackupRequest
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	if req.Passphrase != "" && len([]rune(req.Passphrase)) < backup.MinPassphraseLength {
		return httpx.UnprocessableEntity("パスフレーズが短すぎます。").
			WithField("passphrase", fmt.Sprintf("%d文字以上にしてください。忘れると復元できなくなります。", backup.MinPassphraseLength))
	}

	note := req.Note
	if note == "" {
		note = "手動"
	}

	archive, err := s.backup.Create(ctx, backup.CreateOptions{Note: note, Passphrase: req.Passphrase})
	if err != nil {
		e := auditEntryBase(r)
		e.Action = audit.ActionBackupCreate
		e.TargetType = "backup"
		e.Summary = "バックアップの作成に失敗しました"
		detail := map[string]any{"error": err.Error()}
		body := err.Error()
		if be := backup.AsError(err); be != nil {
			detail["kind"] = be.Kind
			if be.Remedy != "" {
				body += " " + be.Remedy
			}
		}
		e.Detail = detail
		audit.Record(ctx, s.db.Write(), e)

		// 失敗を管理者へ通知する（業務のデータには影響が無いことも示す）
		_, _ = notify.Create(ctx, s.db.Write(), notify.New{
			Kind: notify.KindBackupFailed, Severity: notify.SeverityCritical,
			Title: "バックアップに失敗しました（業務のデータには影響ありません）", Body: body,
			LinkPath: "/settings/backup", SourceModule: "backup",
			RoleCodes: []string{rbac.RoleCodeAdmin},
		})
		return backupAPIError(err)
	}

	e := auditEntryBase(r)
	e.Action = audit.ActionBackupCreate
	e.TargetType = "backup"
	e.Summary = fmt.Sprintf("バックアップを作成しました（%s）", archive.Name)
	e.Detail = map[string]any{"size_bytes": archive.SizeBytes, "encrypted": archive.Encrypted, "sha256": archive.SHA256, "warnings": archive.Warnings}
	audit.Record(ctx, s.db.Write(), e)
	if len(archive.Warnings) > 0 {
		_, _ = notify.Create(ctx, s.db.Write(), notify.New{
			Kind: notify.KindBackupSucceeded, Severity: notify.SeverityWarn,
			Title: "バックアップは作れましたが、注意があります", Body: strings.Join(archive.Warnings, " "),
			LinkPath: "/settings/backup", SourceModule: "backup",
			RoleCodes: []string{rbac.RoleCodeAdmin},
		})
	}

	httpx.WriteJSON(w, http.StatusCreated, archive)
	return nil
}

type backupPassphraseRequest struct {
	Passphrase string `json:"passphrase"`
}

func (s *Server) handleVerifyBackup(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()

	var req backupPassphraseRequest
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	name := r.PathValue("name")
	res, err := s.backup.Verify(ctx, name, req.Passphrase)
	if err != nil {
		return backupAPIError(err)
	}
	e := auditEntryBase(r)
	e.Action = audit.ActionBackupVerify
	e.TargetType = "backup"
	e.Summary = fmt.Sprintf("バックアップ「%s」の中身を確かめました（%s）", name, res.Message)
	e.Detail = map[string]any{"ok": res.OK, "sha256": res.SHA256, "authenticity": res.Authenticity, "problems": res.Problems}
	audit.Record(ctx, s.db.Write(), e)

	httpx.WriteJSON(w, http.StatusOK, res)
	return nil
}

// handleTestRestoreBackup は、試しの復元をする（作業領域に戻して、DB を開いて確かめる。いまのデータには触らない）。
func (s *Server) handleTestRestoreBackup(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()

	var req backupPassphraseRequest
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	name := r.PathValue("name")
	// 戻すファイルの検査（filescan）の記録に、操作した人を残す
	res, err := s.backup.TestRestore(filescan.ContextWithActor(ctx, fileActor(r)), name, req.Passphrase)
	if err != nil {
		return backupAPIError(err)
	}
	e := auditEntryBase(r)
	e.Action = audit.ActionBackupVerify
	e.TargetType = "backup"
	result := "戻せることを確かめました"
	if !res.OK {
		result = "問題が見つかりました"
	}
	e.Summary = fmt.Sprintf("バックアップ「%s」の試しの復元をしました（%s）", name, result)
	e.Detail = map[string]any{"ok": res.OK, "sha256": res.SHA256, "migrated_to": res.MigratedTo, "problems": res.Problems}
	audit.Record(ctx, s.db.Write(), e)

	httpx.WriteJSON(w, http.StatusOK, res)
	return nil
}

type copyBackupRequest struct {
	DestDir string `json:"dest_dir"`
}

// handleCopyBackup は、バックアップを別の媒体（外付けの SSD・HDD・USB メモリなど）へ写す。
func (s *Server) handleCopyBackup(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()

	var req copyBackupRequest
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	if strings.TrimSpace(req.DestDir) == "" {
		return httpx.UnprocessableEntity("写す先を入力してください。").
			WithField("dest_dir", "例: E:\\バックアップ（外付けの媒体のフォルダ）")
	}
	name := r.PathValue("name")
	res, err := s.backup.CopyTo(ctx, name, req.DestDir)
	if err != nil {
		return backupAPIError(err)
	}
	e := auditEntryBase(r)
	e.Action = audit.ActionBackupVerify
	e.TargetType = "backup"
	e.Summary = fmt.Sprintf("バックアップ「%s」を別の媒体へ写しました（%s）", name, res.Dir)
	e.Detail = map[string]any{"name": res.Name, "sha256": res.SHA256, "volume_label": res.Volume.Label, "volume_serial": res.Volume.Serial,
		"external": res.Volume.External, "same_disk": res.SameDisk}
	audit.Record(ctx, s.db.Write(), e)

	httpx.WriteJSON(w, http.StatusOK, res)
	return nil
}

type restoreBackupRequest struct {
	Passphrase string `json:"passphrase"`
	// AcceptUnverified は、真正性を確かめられないバックアップ（別の PC・前の版で作ったもの）を、確かめたうえで使うこと
	AcceptUnverified bool `json:"accept_unverified"`
}

// handleRestoreBackup は復元を準備する。
//
// 実際の差し替えは再起動時に行う。使用中のデータベースファイルを
// 差し替えられない Windows の制約への対応であり、途中失敗で
// 両方が壊れる事態も防げる（置いたあとで確かめ、通らなければ元に戻す）。
func (s *Server) handleRestoreBackup(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()

	var req restoreBackupRequest
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	name := r.PathValue("name")

	// 復元の案内と同じく、いまの状態の退避を取る前から、新しい登録・変更を止める（退避のあとに入れたデータが、戻したときに
	// 失われないように。restore_stop.go）。準備できなければ戻す（ほかに準備した復元があれば、止めたまま）
	by := ""
	if p := principalFrom(ctx); p != nil {
		by = p.DisplayName
	}
	s.beginRestoreStop(name, by)
	// 戻すファイルの検査（filescan）の記録に、操作した人を残す
	res, err := s.backup.PrepareRestore(filescan.ContextWithActor(ctx, fileActor(r)), name,
		backup.RestoreOptions{Passphrase: req.Passphrase, AcceptUnverified: req.AcceptUnverified})
	if err != nil {
		if !s.backup.HasPendingRestore() {
			s.endRestoreStop()
		}
		e := auditEntryBase(r)
		e.Action = audit.ActionBackupRestore
		e.TargetType = "backup"
		e.Summary = fmt.Sprintf("復元の準備に失敗しました（%s）", name)
		e.Detail = map[string]any{"error": err.Error()}
		audit.Record(ctx, s.db.Write(), e)
		return backupAPIError(err)
	}

	e := auditEntryBase(r)
	e.Action = audit.ActionBackupRestore
	e.TargetType = "backup"
	e.Summary = fmt.Sprintf("バックアップ「%s」からの復元を準備しました", name)
	e.Detail = map[string]any{"safety_backup": res.SafetyBackup, "authenticity": res.Authenticity, "tested": res.Tested,
		"accept_unverified": req.AcceptUnverified, "database_only": res.DatabaseOnly}
	audit.Record(ctx, s.db.Write(), e)

	msg := "復元の準備が完了しました。アプリを再起動すると復元が実行されます（置いたあとで整合性と件数を確かめ、通らなければ元のデータに戻します）。\n" +
		"念のため、現在のデータは「" + res.SafetyBackup + "」として保存しました。戻し終えるまで、登録・変更を止めています（見ること・書き出すことはできます）。"
	if !res.Tested {
		msg += "\nこのバックアップは、まだ試しの復元をしていません。"
	}
	if res.DatabaseOnly {
		msg += "\nデータベースだけを戻します（添付ファイル・共有資料はいまのままです）。"
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"ok":               true,
		"restart_required": true,
		"safety_backup":    res.SafetyBackup,
		"authenticity":     res.Authenticity,
		"tested":           res.Tested,
		"database_only":    res.DatabaseOnly,
		"message":          msg,
	})
	return nil
}

// handleCancelRestore は、準備した復元を取り消す（次の起動で復元しない）。
func (s *Server) handleCancelRestore(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	info := s.backup.PendingRestore()
	if info == nil {
		return &httpx.APIError{Status: http.StatusConflict, Code: "no_pending_restore", Message: "準備している復元はありません。"}
	}
	if err := s.backup.CancelPendingRestore(); err != nil {
		return err
	}
	// 戻す準備のあいだ止めていた登録・変更を戻す（restore_stop.go）
	s.endRestoreStop()
	e := auditEntryBase(r)
	e.Action = audit.ActionBackupRestore
	e.TargetType = "backup"
	e.Summary = fmt.Sprintf("バックアップ「%s」からの復元の準備を取り消しました", info.Archive)
	audit.Record(ctx, s.db.Write(), e)
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "message": "復元の準備を取り消しました。次の起動では復元しません。"})
	return nil
}
