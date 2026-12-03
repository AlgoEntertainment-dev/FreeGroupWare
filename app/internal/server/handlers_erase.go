package server

// 会社のデータの全消去（PC を手放す・使うのをやめるとき。強い操作 company.data:erase。初期ではだれにも入れない）。
//
// 画面の 9 の手順: 1 再認証 → 2 会社名の入力 → 3 対象の保存先の表示 → 4 バックアップを作る案内 → 5 消すものの一覧 → 6 確認 →
// 7 サービスの停止（予約。ほかの操作を断る）→ 8 削除（次の起動の、DB を開く前。cmd/gyomu/erase.go）→
// 9 結果の確かめ（はじめての起動の画面）。
//
// アプリには自分で起動し直す仕組みが無いため、予約したら利用者に起動し直してもらう。
// 予約のあいだは、ログイン・起動時の状態・再認証・全消去の状態と取りやめのほかは断る（server.go の wrap）。

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"

	"gyomu/app/internal/audit"
	"gyomu/app/internal/erase"
	"gyomu/app/internal/httpx"
	"gyomu/app/internal/timeutil"
)

// eraseScheduledError は、全消去を予約したあいだに、ほかの操作をしようとしたときの応答。
func eraseScheduledError() *httpx.APIError {
	return &httpx.APIError{
		Status:  http.StatusServiceUnavailable,
		Code:    "erase_scheduled",
		Message: "会社のデータの全消去を予約しているため、ほかの操作はできません。",
		Remedy:  "親機のアプリを起動し直すと、データを消します。取りやめるときは、全消去の権限のある人が「会社のデータの全消去」の画面で取りやめてください。",
	}
}

func eraseNotAvailable() *httpx.APIError {
	return &httpx.APIError{
		Status:  http.StatusConflict,
		Code:    "erase_not_available",
		Message: "この環境では、画面から会社のデータを全消去できません。",
		Remedy:  "設定ファイルか環境変数（GYOMU_DATA_DIR）で業務データの場所を決めている環境（開発・試験）では使えません。",
	}
}

// initErase は、起動のときに全消去の予約が残っていれば（起動の段階で消し始められなかったとき）、ほかの操作を断る状態にする。
func (s *Server) initErase() {
	if s.storage == nil {
		return
	}
	j, err := erase.Pending(s.storage.Store.ControlDir)
	if err != nil {
		slog.Error("会社のデータの全消去の手順の記録を読めません", "error", err)
		return
	}
	if j != nil {
		slog.Warn("会社のデータの全消去を予約しています（ほかの操作は断ります）", "root", j.Root, "last_error", j.LastError)
		s.eraseScheduled.Store(true)
	}
}

func (s *Server) eraseOptions() erase.Options {
	o := erase.Options{Store: s.storage.Store, Env: erase.DefaultEnv()}
	if s.backup != nil {
		o.BackupDirs = []string{s.backup.BackupDir()}
	}
	return o
}

// erasePlan は、いまの業務データの場所の全消去の計画を作る（何も消さない）。
func (s *Server) erasePlan() (*erase.Plan, error) {
	plan, err := erase.MakePlan(s.storage.Location.Root, s.storage.Location.Layout, s.eraseOptions())
	if err != nil {
		return nil, &httpx.APIError{Status: http.StatusConflict, Code: "erase_unsafe",
			Message: "業務データの場所を確かめられないため、全消去の対象を決められません。", Remedy: err.Error()}
	}
	return plan, nil
}

// companyName は、会社情報の会社名（前後の空白を除く）。
func (s *Server) companyName(ctx context.Context) (string, error) {
	var name string
	if err := s.db.Read().QueryRowContext(ctx, `SELECT name FROM company WHERE id = 1`).Scan(&name); err != nil {
		return "", err
	}
	return strings.TrimSpace(name), nil
}

// checkCompanyName は、確かめのために入れた会社名が、会社情報の会社名とそのまま同じかを確かめる（前後の空白だけは除く）。
func (s *Server) checkCompanyName(ctx context.Context, text string) error {
	company, err := s.companyName(ctx)
	if err != nil {
		return err
	}
	if t := strings.TrimSpace(text); t == "" || t != company {
		return httpx.UnprocessableEntity("会社名が違います。").
			WithField("confirm_text", "確かめのため、会社情報の会社名を、そのまま入れてください。")
	}
	return nil
}

func eraseJournalView(j *erase.Journal) map[string]any {
	var total int64
	for _, t := range j.Targets {
		total += t.Bytes
	}
	return map[string]any{
		"state": j.State, "root": j.Root, "requested_by": j.RequestedBy, "requested_at": j.RequestedAt,
		"targets": j.Targets, "total_bytes": total, "kept": j.Kept, "backup_dirs": j.BackupDirs, "last_error": j.LastError,
	}
}

func megabytes(n int64) string { return fmt.Sprintf("%.1f MB", float64(n)/1024/1024) }

// handleErasePlan は、全消去の計画（消すもの・残すもの・大きさ・バックアップ）を返す（何も消さない）。
func (s *Server) handleErasePlan(w http.ResponseWriter, r *http.Request) error {
	if s.storage == nil {
		return eraseNotAvailable()
	}
	ctx := r.Context()
	company, err := s.companyName(ctx)
	if err != nil {
		return err
	}
	plan, err := s.erasePlan()
	if err != nil {
		return err
	}
	notes := []string{
		"消すのは、業務データの場所の中の、この製品が作った決まった名前のものだけです。ほかのファイル・フォルダには触りません。",
		"バックアップの世代は消しません。消す前のデータは、バックアップの中に残ります（消したいときは、保存先のファイルを手作業で消してください）。",
		"設定ファイルと動作の記録（ログ）は、記録の置き場（" + s.storage.Store.ControlDir + "）に残ります。",
		"消す作業は、予約したあと、アプリを起動し直したときに行います（開いているデータベースは消せないため）。",
		"置いたファイルの記録と使用量（保存容量）は、データベースの中にあるため、データベースと一緒に消えます。",
	}
	out := map[string]any{
		"company_name":          company,
		"plan":                  plan,
		"reauth_window_seconds": int(reauthWindow.Seconds()),
		"control_dir":           s.storage.Store.ControlDir,
	}
	out["notes"] = notes
	if s.backup != nil {
		list, _ := s.backup.List()
		out["backup_dir"] = s.backup.BackupDir()
		out["backup_count"] = len(list)
		if len(list) > 0 {
			out["latest_backup"] = map[string]any{"name": list[0].Name, "created_at": list[0].CreatedAt, "size_bytes": list[0].SizeBytes}
		}
	}
	httpx.WriteJSON(w, http.StatusOK, out)
	return nil
}

type eraseStartRequest struct {
	ConfirmText string `json:"confirm_text"`
	PlanHash    string `json:"plan_hash"`
}

// handleEraseStart は、全消去を予約する（直前の再認証・会社名・確かめた計画と同じこと）。消すのは次の起動。
func (s *Server) handleEraseStart(w http.ResponseWriter, r *http.Request) error {
	if s.storage == nil {
		return eraseNotAvailable()
	}
	ctx := r.Context()
	if err := s.requireFreshAuth(r); err != nil {
		return err
	}
	var req eraseStartRequest
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	if err := s.checkCompanyName(ctx, req.ConfirmText); err != nil {
		return err
	}
	already := &httpx.APIError{Status: http.StatusConflict, Code: "erase_already_scheduled",
		Message: "会社のデータの全消去は、もう予約しています。", Remedy: "親機のアプリを起動し直すと消します。"}
	// 予約のあいだは、ほかの操作を断る（同時に 2 回予約しない）
	if !s.eraseScheduled.CompareAndSwap(false, true) {
		return already
	}
	scheduled := false
	defer func() {
		if !scheduled {
			s.eraseScheduled.Store(false)
		}
	}()
	if j, err := erase.Pending(s.storage.Store.ControlDir); err != nil {
		return err
	} else if j != nil {
		scheduled = true // 記録があるなら、予約のまま
		return already
	}
	plan, err := s.erasePlan()
	if err != nil {
		return err
	}
	if strings.TrimSpace(req.PlanHash) == "" || req.PlanHash != plan.Hash {
		return &httpx.APIError{Status: http.StatusConflict, Code: "erase_plan_changed",
			Message: "消すものの一覧を出したあとに、業務データの場所の中が変わりました。",
			Remedy:  "一覧を出し直して、消すものを確かめ直してください。"}
	}
	j, err := erase.Schedule(s.storage.Store.ControlDir, plan, s.storage.Store.Product, erase.Meta{
		RequestedBy: bizActor(r).LoginID, Now: timeutil.Now(),
	})
	if err != nil {
		return err
	}
	scheduled = true

	names := make([]string, 0, len(plan.Targets))
	for _, t := range plan.Targets {
		names = append(names, t.Rel)
	}
	e := auditEntryBase(r)
	e.Action = audit.ActionCompanyErase
	e.TargetType = "company"
	e.Summary = fmt.Sprintf("会社のデータの全消去を予約しました（次の起動で %d 個・%s を消します）", len(plan.Targets), megabytes(plan.TotalBytes))
	e.Detail = map[string]any{"root": plan.Root, "targets": names, "total_bytes": plan.TotalBytes, "backup_dirs": plan.BackupDirs, "plan_hash": plan.Hash}
	audit.Record(ctx, s.db.Write(), e)

	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"ok": true, "restart_required": true, "scheduled": eraseJournalView(j),
		"message": "会社のデータの全消去を予約しました。いまから、ほかの操作はできません。" +
			"親機のアプリの窓を閉じて、もう一度起動してください（自動起動にしているときは、パソコンを再起動しても構いません）。" +
			"起動するときに消し、はじめての起動の画面で結果を出します。",
	})
	return nil
}

// handleEraseStatus は、全消去の予約の状態を返す（予約のあいだも使える）。
func (s *Server) handleEraseStatus(w http.ResponseWriter, r *http.Request) error {
	out := map[string]any{"available": s.storage != nil, "scheduled": false}
	if s.storage == nil {
		out["reason"] = eraseNotAvailable().Remedy
		httpx.WriteJSON(w, http.StatusOK, out)
		return nil
	}
	j, err := erase.Pending(s.storage.Store.ControlDir)
	if err != nil {
		return err
	}
	if j != nil {
		out["scheduled"] = true
		out["journal"] = eraseJournalView(j)
		out["message"] = "会社のデータの全消去を予約しています。親機のアプリを起動し直すと消します。"
		if j.LastError != "" {
			out["message"] = "前の起動で、会社のデータの全消去を始められませんでした（何も消していません）。理由を直してから起動し直すか、予約を取りやめてください。"
		}
	}
	httpx.WriteJSON(w, http.StatusOK, out)
	return nil
}

// handleEraseCancel は、まだ消し始めていない全消去の予約を取りやめる。
func (s *Server) handleEraseCancel(w http.ResponseWriter, r *http.Request) error {
	if s.storage == nil {
		return eraseNotAvailable()
	}
	ctx := r.Context()
	canceled, err := erase.Cancel(s.storage.Store.ControlDir)
	if errors.Is(err, erase.ErrAlreadyStarted) {
		return &httpx.APIError{Status: http.StatusConflict, Code: "erase_already_started", Message: err.Error(),
			Remedy: "親機のアプリを起動し直すと、続きから消します。"}
	}
	if err != nil {
		return err
	}
	s.eraseScheduled.Store(false)
	if !canceled {
		return &httpx.APIError{Status: http.StatusConflict, Code: "no_pending_erase", Message: "予約している全消去はありません。"}
	}
	out := map[string]any{"ok": true, "message": "会社のデータの全消去の予約を取りやめました。いつもどおり使えます。"}
	e := auditEntryBase(r)
	e.Action = audit.ActionCompanyErase
	e.TargetType = "company"
	e.Summary = "会社のデータの全消去の予約を取りやめました"
	audit.Record(ctx, s.db.Write(), e)
	httpx.WriteJSON(w, http.StatusOK, out)
	return nil
}
