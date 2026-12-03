package server

// 業務データの保存場所（「設定」の「保存・バックアップ設定」）
//   - 見る: いまの保存場所・中の場所・使っている大きさ・空き容量・移す予約・最後に移した結果
//   - 確かめる: 移す先に使えるか（OneDrive・ネットワーク・共有フォルダ・USB などの取り外せるドライブ・一時フォルダ・
//     Windows のシステムのフォルダは断る。書き込み・空き容量・ファイルシステムも確かめる）
//   - 移す予約・取り消し: 実際に移すのは次の起動（データベースを開く前。アプリが止まった状態で写し、
//     件数と SHA-256 で確かめてから切り替え、新しい場所で起動できなければ元の場所に戻す。cmd/gyomu/dataplace.go）

import (
	"fmt"
	"net/http"
	"strings"

	"gyomu/app/internal/audit"
	"gyomu/app/internal/backup"
	"gyomu/app/internal/datalocation"
	"gyomu/app/internal/fsinfo"
	"gyomu/app/internal/httpx"
)

// StorageOptions は、業務データの保存場所（datalocation）。
type StorageOptions struct {
	Store    datalocation.Store
	Location datalocation.Location
	// System はドライブ・フォルダを調べる機能（nil ならこの PC。試験で差し替える）
	System datalocation.System
}

func (s *Server) storageNotManaged() *httpx.APIError {
	return &httpx.APIError{
		Status:  http.StatusConflict,
		Code:    "storage_not_managed",
		Message: "この環境では、画面から業務データの保存場所を移せません。",
		Remedy:  "設定ファイルか環境変数（GYOMU_DATA_DIR）で置き場を決めています。変えるときは、その設定を直してください。",
	}
}

func (s *Server) handleStorage(w http.ResponseWriter, r *http.Request) error {
	out := map[string]any{"managed": s.storage != nil}
	var paths datalocation.Paths
	if s.storage == nil {
		paths = datalocation.Paths{
			Root: s.cfg.Storage.DataDir, Database: s.cfg.DatabasePath(), Attachments: s.cfg.AttachmentDir(),
			SharedDocuments: s.cfg.SharedDocumentDir(), MailAttachments: s.cfg.MailAttachmentDir(), Backups: s.cfg.Storage.BackupDir,
		}
		out["reason"] = "設定ファイルか環境変数（GYOMU_DATA_DIR）で置き場を決めているため、この画面からは移せません。"
	} else {
		loc := s.storage.Location
		paths = loc.Paths
		out["layout"] = loc.Layout
		if p, err := s.storage.Store.PendingMove(); err == nil && p != nil {
			out["pending_move"] = p
		}
		if last, err := s.storage.Store.LastMoveResult(); err == nil && last != nil {
			out["last_move"] = last
		}
	}
	out["root"] = paths.Root
	out["paths"] = paths
	out["used_bytes"] = datalocation.UsedBytes(paths)
	if free, err := fsinfo.FreeBytes(paths.Root); err == nil {
		out["free_bytes"] = free
	}
	if s.backup != nil {
		out["backup_dir"] = s.backup.BackupDir()
	}
	out["restore_pending"] = backup.HasPendingRestoreAt(paths.Root)
	httpx.WriteJSON(w, http.StatusOK, out)
	return nil
}

// storageCheck は、移す先を確かめる（空き容量は、いまの業務データの 2 倍を求める）。
func (s *Server) storageCheck(path string) datalocation.Result {
	loc := s.storage.Location
	return datalocation.Check(path, datalocation.Options{
		System:    s.storage.System,
		NeedBytes: uint64(datalocation.UsedBytes(loc.Paths)) * 2,
		Current:   loc.Root,
	})
}

func (s *Server) handleStorageCheck(w http.ResponseWriter, r *http.Request) error {
	if s.storage == nil {
		return s.storageNotManaged()
	}
	var req struct {
		Path string `json:"path"`
	}
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, s.storageCheck(req.Path))
	return nil
}

func (s *Server) handleStorageMove(w http.ResponseWriter, r *http.Request) error {
	if s.storage == nil {
		return s.storageNotManaged()
	}
	var req struct {
		Path    string `json:"path"`
		Confirm bool   `json:"confirm"`
	}
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	if !req.Confirm {
		return httpx.BadRequest("移す前の確認がありません。", "移す先を確かめてから、確認のうえで予約してください。")
	}
	chk := s.storageCheck(req.Path)
	if !chk.OK {
		return &httpx.APIError{Status: http.StatusUnprocessableEntity, Code: "storage_not_usable",
			Message: "この場所には移せません。", Remedy: strings.Join(chk.Problems(), "\n")}
	}
	by := ""
	if p := principalFrom(r.Context()); p != nil {
		by = p.DisplayName + "（" + p.LoginID + "）"
	}
	from := s.storage.Location.Root
	if err := s.storage.Store.RequestMove(datalocation.MoveRequest{To: chk.Path, From: from, RequestedBy: by}); err != nil {
		return httpx.Internal(err)
	}
	e := auditEntryBase(r)
	e.Action = audit.ActionSettingUpdate
	e.TargetType = "data_location"
	e.Summary = fmt.Sprintf("業務データの保存場所を「%s」へ移す予約をしました（次の起動で移します）", chk.Path)
	e.Detail = map[string]any{"from": from, "to": chk.Path, "free_bytes": chk.FreeBytes, "need_bytes": chk.NeedBytes, "file_system": chk.FileSystem}
	audit.Record(r.Context(), s.db.Write(), e)
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"ok": true, "restart_required": true, "to": chk.Path,
		"message": "次にアプリを起動したときに、業務データを「" + chk.Path + "」へ移します。\n" +
			"アプリを終了して起動し直してください（移している間は使えません）。移したあとも、元の場所のデータは残します。",
	})
	return nil
}

func (s *Server) handleStorageCancelMove(w http.ResponseWriter, r *http.Request) error {
	if s.storage == nil {
		return s.storageNotManaged()
	}
	p, err := s.storage.Store.PendingMove()
	if err != nil {
		return httpx.Internal(err)
	}
	if p == nil {
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "message": "移す予約はありません。"})
		return nil
	}
	if err := s.storage.Store.CancelMove(); err != nil {
		return httpx.Internal(err)
	}
	e := auditEntryBase(r)
	e.Action = audit.ActionSettingUpdate
	e.TargetType = "data_location"
	e.Summary = fmt.Sprintf("業務データの保存場所を「%s」へ移す予約を取り消しました", p.To)
	e.Detail = map[string]any{"to": p.To, "requested_by": p.RequestedBy}
	audit.Record(r.Context(), s.db.Write(), e)
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "message": "移す予約を取り消しました。"})
	return nil
}
