package server

import (
	"errors"
	"fmt"
	"net/http"

	"gyomu/app/internal/audit"
	"gyomu/app/internal/httpx"
	"gyomu/app/internal/rbac"
	"gyomu/app/internal/storagequota"
)

// ---------------------------------------------------------------------------
// ファイルの使用量と、置き場の照らし合わせ
// ---------------------------------------------------------------------------

// fileStorageView は、管理者に見せるファイルの使用量。置き場の場所は入れない。
type fileStorageView struct {
	storagequota.Usage
	// CanReconcile は、照らし合わせを行える人か
	CanReconcile bool `json:"can_reconcile"`
}

// handleFileStorage は、ファイルの使用量を返す。
func (s *Server) handleFileStorage(w http.ResponseWriter, r *http.Request) error {
	u, err := s.files.Usage(r.Context())
	if err != nil {
		return err
	}
	p := principalFrom(r.Context())
	httpx.WriteJSON(w, http.StatusOK, fileStorageView{Usage: u, CanReconcile: p.Has(rbac.PermBackupRestore)})
	return nil
}

// handleFileStorageReconcile は、置き場の一覧と記録を照らし合わせた結果を返す（報告だけ。何も消さない・直さない）。
func (s *Server) handleFileStorageReconcile(w http.ResponseWriter, r *http.Request) error {
	rep, err := s.files.Reconcile(r.Context(), 100)
	if err != nil {
		var ue *storagequota.UnavailableError
		if errors.As(err, &ue) {
			return &httpx.APIError{Status: http.StatusServiceUnavailable, Code: "file_storage_unavailable", Message: ue.Reason}
		}
		return fileStorageReadError(err)
	}
	e := auditEntryBase(r)
	e.Action = audit.ActionBackupVerify
	e.TargetType = "file_storage"
	e.Summary = fmt.Sprintf("置いたファイルの照らし合わせをしました（記録 %d 件・置き場 %d 件・置き場に無い %d 件・記録の無い %d 件・大きさの違う %d 件）",
		rep.Records, rep.Objects, rep.MissingCount, rep.OrphanCount, rep.SizeMismatchCount)
	e.Detail = map[string]any{"store": rep.StoreKind, "records": rep.Records, "objects": rep.Objects, "missing": rep.MissingCount,
		"orphans": rep.OrphanCount, "size_mismatch": rep.SizeMismatchCount}
	audit.Record(r.Context(), s.db.Write(), e)
	httpx.WriteJSON(w, http.StatusOK, rep)
	return nil
}

// fileStorageError は、置き場を使えないことを応答にする（当てはまらなければ nil）。
// 503 file_storage_unavailable（理由は管理者にだけ見せる）。
func fileStorageError(r *http.Request, err error) *httpx.APIError {
	var ue *storagequota.UnavailableError
	if !errors.As(err, &ue) {
		return nil
	}
	e := &httpx.APIError{Status: http.StatusServiceUnavailable, Code: "file_storage_unavailable", Message: ue.Error() + "。",
		Remedy: "管理者にお知らせください。"}
	if canSeeScanDetail(r) && ue.Reason != "" {
		e.Remedy = ue.Reason
	}
	return e
}

// fileStorageReadError は、受け取り（ダウンロード・照らし合わせ）のときに置き場から読めなかったことを応答にする。
func fileStorageReadError(err error) error {
	var ue *storagequota.UnavailableError
	if errors.As(err, &ue) {
		return &httpx.APIError{Status: http.StatusServiceUnavailable, Code: "file_storage_unavailable",
			Message: "ファイルの置き場から読めませんでした。", Remedy: "しばらくしてから、もう一度お試しください。続くときは管理者にお知らせください。"}
	}
	return err
}
