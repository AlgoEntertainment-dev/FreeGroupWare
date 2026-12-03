package server

// バックアップの保存先を選ぶ・確かめる・変える・状態。
//
//	GET  /api/backups/destination        いまの保存先の状態（保存中・接続されていない・容量不足・書き込み不可・最後に作れた日時・次の予定・
//	                                     使っている大きさ・空き・最後の試しの復元・戻せることを確かめた世代）
//	POST /api/backups/destination/pick   親機の画面に Windows のフォルダを選ぶ窓を出し、選ばれた場所を確かめる（まだ変えない）
//	POST /api/backups/destination/check  入れた場所を確かめる（「詳しい設定」。まだ変えない）
//	PUT  /api/backups/destination        保存先を変える（確かめをもう一度すべてしてから。前の保存先のバックアップは消さない）
//
// 選ぶ・確かめる・変える（と、前からある PUT /api/backups/settings）は、親機の画面から（接続元と開いた名前が loopback）・管理者・
// 直前の再認証（5 分以内）の要求だけを受け付ける（子機・社内 LAN・VPN・ふつうの API の呼び出しから、親機の任意の場所を保存先にさせない。
// 確かめるだけでも、親機のフォルダを作って書くため、同じ守り）。経路は「全社」の人だけ（wholeCompany）。

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"gyomu/app/internal/audit"
	"gyomu/app/internal/backup"
	"gyomu/app/internal/folderpick"
	"gyomu/app/internal/httpx"
	"gyomu/app/internal/timeutil"
)

// pickerTimeout は、フォルダを選ぶ窓を出しておく長さ（過ぎたら閉じる。サーバーの書き込みの期限 5 分より短く）。
const pickerTimeout = 4 * time.Minute

// settingPreviousBackupDirs は、前の保存先の控え（app_setting。消していないバックアップの場所を画面に出す）。
const settingPreviousBackupDirs = "backup.previous_dirs"

// requireParentPCAdmin は、親機の画面から（接続元と名前が loopback）・管理者・直前の再認証（5 分以内）の要求だけを通す。
func (s *Server) requireParentPCAdmin(r *http.Request) error {
	if !requestFromThisPC(r) {
		return &httpx.APIError{Status: http.StatusForbidden, Code: "local_only",
			Message: "バックアップの保存先は、アプリを入れたパソコン（親機）の画面からだけ選べます（子機・社内 LAN・VPN からは選べません）。",
			Remedy:  "親機のブラウザで http://localhost を開き、管理者でログインしてから、もう一度お試しください。"}
	}
	if p := principalFrom(r.Context()); p == nil || !p.IsAdmin() {
		return &httpx.APIError{Status: http.StatusForbidden, Code: "admin_only",
			Message: "バックアップの保存先は、管理者だけが選べます。", Remedy: "管理者の方に操作してもらってください。"}
	}
	return s.requireFreshAuth(r)
}

// changeBlockedReason は、この要求の人が保存先を変えられないときの理由（画面の案内。変えられるなら空。再認証は、押したときに求める）。
func (s *Server) changeBlockedReason(r *http.Request) string {
	switch {
	case !requestFromThisPC(r):
		return "保存先は、親機の画面（親機のブラウザで開いた http://localhost）からだけ選べます。"
	}
	if p := principalFrom(r.Context()); p == nil || !p.IsAdmin() {
		return "保存先は、管理者だけが選べます。"
	}
	return ""
}

func (s *Server) destinationOptions() backup.DestinationOptions {
	return backup.DestinationOptions{AllowedNetwork: s.cfg.Backup.AllowedNetworkPaths, FolderName: destinationFolderName(s.cfg.Brand.DisplayName),
		System: s.destSystem}
}

// destinationFolderName は、ドライブの直下を選んだときに作るフォルダの名前（製品の表示名から。使えない字があれば「バックアップ」）。
func destinationFolderName(display string) string {
	name := strings.TrimSpace(display)
	if name == "" || strings.ContainsAny(name, `\/:*?"<>|.`) {
		return backup.DefaultDestinationFolder
	}
	return name + "のバックアップ"
}

func (s *Server) scheduleInfo() backup.ScheduleInfo {
	return backup.ScheduleInfo{Enabled: s.cfg.Backup.Enabled, DailyAt: s.cfg.Backup.DailyAt, Location: timeutil.Location(s.cfg.CompanyDefaults.Timezone)}
}

// pickerUnavailable は、フォルダを選ぶ窓を出せないときの答え（「詳しい設定」を案内する）。
func pickerUnavailable(reason string) *httpx.APIError {
	return &httpx.APIError{Status: http.StatusServiceUnavailable, Code: "picker_unavailable",
		Message: "親機の画面に、フォルダを選ぶ窓を出せません（" + strings.TrimSuffix(reason, "。") + "）。",
		Remedy:  "「詳しい設定」を開いて、フォルダの場所を入力してください（同じ確かめをします）。"}
}

// pickFolder は、フォルダを選ぶ窓を出す（期限が来たら閉じて timedOut を返す。誤りは、原因と直し方にする）。
func pickFolder(ctx context.Context, picker folderpick.Picker, check func() (bool, string), o folderpick.Options) (res folderpick.Result, timedOut bool, err error) {
	if picker == nil {
		return res, false, pickerUnavailable("この起動では、フォルダを選ぶ窓を使いません")
	}
	if check != nil {
		if ok, why := check(); !ok {
			return res, false, pickerUnavailable(why)
		}
	}
	pctx, cancel := context.WithTimeout(ctx, pickerTimeout)
	defer cancel()
	res, err = picker(pctx, o)
	switch {
	case err == nil:
		return res, false, nil
	case errors.Is(err, folderpick.ErrUnavailable):
		return res, false, pickerUnavailable(err.Error())
	case errors.Is(err, folderpick.ErrBusy):
		return res, false, &httpx.APIError{Status: http.StatusConflict, Code: "picker_busy",
			Message: "フォルダを選ぶ窓を、もう出しています。", Remedy: "親機の画面に出ている窓で選ぶか、窓を閉じてから、もう一度押してください。"}
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		return folderpick.Result{Canceled: true}, true, nil
	}
	return res, false, &httpx.APIError{Status: http.StatusUnprocessableEntity, Code: "picker_failed",
		Message: err.Error(), Remedy: "「詳しい設定」を開いて、フォルダの場所を入力してください。"}
}

// handleBackupDestination は、いまの保存先の状態を返す（何も書かない）。
func (s *Server) handleBackupDestination(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	st := s.backup.DestinationStatus(ctx, s.scheduleInfo())
	blocked := s.changeBlockedReason(r)
	pickerOK, pickerWhy := s.folderPicker != nil, ""
	switch {
	case !pickerOK:
		pickerWhy = "この起動では、フォルダを選ぶ窓を使いません。"
	case s.pickerCheck != nil:
		pickerOK, pickerWhy = s.pickerCheck()
	}
	allowed := s.cfg.Backup.AllowedNetworkPaths
	if allowed == nil {
		allowed = []string{}
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"status":                st,
		"this_pc":               requestFromThisPC(r),
		"can_change":            blocked == "",
		"change_blocked":        blocked,
		"picker_available":      pickerOK && blocked == "",
		"picker_reason":         pickerWhy,
		"allowed_network_paths": allowed,
		"previous_dirs":         s.previousBackupDirs(ctx),
		"retention":             retentionView(s.backup),
	})
	return nil
}

func retentionView(m *backup.Manager) map[string]any {
	p, source := m.Retention()
	return map[string]any{"policy": p, "source": source}
}

// handlePickBackupDestination は、親機の画面に Windows のフォルダを選ぶ窓を出し、選ばれた場所を確かめる（まだ変えない）。
func (s *Server) handlePickBackupDestination(w http.ResponseWriter, r *http.Request) error {
	if err := s.requireParentPCAdmin(r); err != nil {
		return err
	}
	allowLongResponse(w, pickerTimeout+5*time.Minute)
	res, timedOut, err := pickFolder(r.Context(), s.folderPicker, s.pickerCheck, folderpick.Options{
		Title:    "バックアップの保存先のフォルダを選んでください（外付けの媒体・別のドライブがおすすめです）",
		StartDir: s.backup.BackupDir(), OKLabel: "このフォルダにする",
	})
	if err != nil {
		return err
	}
	if res.Canceled {
		msg := "フォルダを選ばずに閉じました。"
		if timedOut {
			msg = "時間が過ぎたため、フォルダを選ぶ窓を閉じました。もう一度押してください。"
		}
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"canceled": true, "timed_out": timedOut, "message": msg})
		return nil
	}
	chk := s.backup.CheckDestination(r.Context(), res.Path, s.destinationOptions())
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"canceled": false, "picked": res.Path, "check": chk})
	return nil
}

type destinationRequest struct {
	Path    string `json:"path"`
	Confirm bool   `json:"confirm"`
}

// handleCheckBackupDestination は、入れた場所を確かめる（「詳しい設定」。まだ変えない。確かめのために作ったものは片付ける）。
func (s *Server) handleCheckBackupDestination(w http.ResponseWriter, r *http.Request) error {
	if err := s.requireParentPCAdmin(r); err != nil {
		return err
	}
	var req destinationRequest
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	allowLongResponse(w, 10*time.Minute)
	chk := s.backup.CheckDestination(r.Context(), req.Path, s.destinationOptions())
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"check": chk})
	return nil
}

// handleChangeBackupDestination は、保存先を変える（確かめをもう一度すべてしてから。前の保存先のバックアップは消さない）。
func (s *Server) handleChangeBackupDestination(w http.ResponseWriter, r *http.Request) error {
	if err := s.requireParentPCAdmin(r); err != nil {
		return err
	}
	var req destinationRequest
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	if !req.Confirm {
		return httpx.BadRequest("変える前の確認がありません。", "確かめの結果を見てから、確認のうえで「この場所に決める」を押してください。")
	}
	return s.changeBackupDestination(w, r, req.Path, "destination")
}

// changeBackupDestination は、保存先を変えて、記録・操作履歴に残す（新しい口と、前からある PUT /api/backups/settings が使う）。
func (s *Server) changeBackupDestination(w http.ResponseWriter, r *http.Request, path, via string) error {
	ctx := r.Context()
	allowLongResponse(w, 10*time.Minute)
	before := s.backup.BackupDir()
	chk, err := s.backup.SetDestination(ctx, path, s.destinationOptions())
	if err != nil {
		remedy := strings.Join(chk.Problems(), "\n")
		if remedy == "" {
			if be := backup.AsError(err); be != nil {
				remedy = be.Message + " " + be.Remedy
			}
		}
		e := &httpx.APIError{Status: http.StatusUnprocessableEntity, Code: "destination_not_usable",
			Message: "この場所は、バックアップの保存先にできません（保存先は変えていません）。", Remedy: remedy}
		first := remedy
		if i := strings.IndexByte(first, '\n'); i >= 0 {
			first = first[:i]
		}
		e.WithField("backup_dir", first).WithField("path", first)
		return e
	}
	if _, err := s.db.Write().ExecContext(ctx, `
        INSERT INTO app_setting (key, value, updated_at) VALUES ('backup.dir', ?, ?)
        ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`,
		chk.Path, timeutil.NowString()); err != nil {
		return err
	}
	changed := !strings.EqualFold(strings.TrimRight(before, `\`), strings.TrimRight(chk.Path, `\`))
	if changed && before != "" {
		s.rememberPreviousBackupDir(ctx, before)
	}
	e := auditEntryBase(r)
	e.Action = audit.ActionSettingUpdate
	e.TargetType = "backup"
	e.Summary = fmt.Sprintf("バックアップの保存先を変えました（%s → %s）", before, chk.Path)
	if !changed {
		e.Summary = fmt.Sprintf("バックアップの保存先を確かめ直しました（%s）", chk.Path)
	}
	e.Detail = map[string]any{"from": before, "to": chk.Path, "via": via, "media": chk.Media, "same_disk": chk.SameDisk,
		"volume_label": chk.Volume.Label, "volume_serial": chk.Volume.Serial, "existing_generations": chk.ExistingGenerations,
		"existing_archives": chk.ExistingArchives, "adjusted": chk.Adjusted, "old_backups_kept": true}
	audit.Record(ctx, s.db.Write(), e)

	st := s.backup.DestinationStatus(ctx, s.scheduleInfo())
	msg := "バックアップの保存先を「" + chk.Path + "」にしました。書き込み・読み戻し・一時ファイル・名前の付け替えを確かめてあります。"
	if changed && before != "" {
		msg += "前の保存先（" + before + "）のバックアップは、消していません。"
	}
	if chk.SameDisk {
		msg += "\n" + chk.SameDiskWarning
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"ok": true, "check": chk, "status": st, "message": msg, "previous_dir": before,
		// はじめのバックアップを今すぐ作ることをすすめる（まだこの保存先にバックアップが無いとき）
		"offer_first_backup": st.Generations == 0 && st.Archives == 0,
		"health":             s.backup.Health(), "placement": s.backup.Placement(),
	})
	return nil
}

// previousBackupDir は、前の保存先の控え 1 つ。
type previousBackupDir struct {
	Dir   string `json:"dir"`
	Until string `json:"until"`
}

func (s *Server) previousBackupDirs(ctx context.Context) []previousBackupDir {
	out := []previousBackupDir{}
	var raw string
	if err := s.db.Read().QueryRowContext(ctx, `SELECT value FROM app_setting WHERE key = ?`, settingPreviousBackupDirs).Scan(&raw); err != nil || raw == "" {
		return out
	}
	_ = json.Unmarshal([]byte(raw), &out)
	return out
}

// rememberPreviousBackupDir は、前の保存先を控える（新しいものから 5 つ。バックアップは消さないため、場所を画面に出す）。
func (s *Server) rememberPreviousBackupDir(ctx context.Context, dir string) {
	list := []previousBackupDir{{Dir: dir, Until: timeutil.NowString()}}
	for _, p := range s.previousBackupDirs(ctx) {
		if !strings.EqualFold(p.Dir, dir) && len(list) < 5 {
			list = append(list, p)
		}
	}
	b, _ := json.Marshal(list)
	_, _ = s.db.Write().ExecContext(ctx, `
        INSERT INTO app_setting (key, value, updated_at) VALUES (?, ?, ?)
        ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`,
		settingPreviousBackupDirs, string(b), timeutil.NowString())
}
