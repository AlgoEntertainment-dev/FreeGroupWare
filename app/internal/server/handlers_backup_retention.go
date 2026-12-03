package server

// 世代を残す決まり（毎日・毎週・毎月）と、決まりを変える前の容量の見積もり・世代の置き場の大きさ。
//
//   - POST /api/backups/retention/preview: 決まりを変えたときに要る容量を見積もる（決まりは変えない）
//   - PUT  /api/backups/retention: 見積もりを見たうえで（confirm: true）決める。見積もりを返し、操作履歴に残す
//   - GET  /api/backups/store-stats: 世代の置き場の大きさ（論理の大きさ・実際の大きさ・世代ごとの、その世代だけが使う大きさ）
//
// 決まりは業務データの場所の backup-protection.json に置く（DB には置かない。前の時点へ戻しても決まりが戻らないように）。

import (
	"fmt"
	"net/http"

	"gyomu/app/internal/audit"
	"gyomu/app/internal/backup"
	"gyomu/app/internal/httpx"
)

type retentionRequest struct {
	Daily   int `json:"daily"`
	Weekly  int `json:"weekly"`
	Monthly int `json:"monthly"`
	// Confirm は、見積もりを見たうえで決めること（無ければ決めない）
	Confirm bool `json:"confirm"`
}

func (req retentionRequest) policy() backup.RetentionPolicy {
	return backup.RetentionPolicy{Daily: req.Daily, Weekly: req.Weekly, Monthly: req.Monthly}
}

// retentionFieldError は、決まりの範囲の誤りを、欄の誤りにする。
func retentionFieldError(err error) error {
	if be := backup.AsError(err); be != nil && be.Kind == backup.KindInvalid {
		return httpx.UnprocessableEntity(be.Message).WithField("retention", be.Message)
	}
	return backupAPIError(err)
}

// handlePreviewBackupRetention は、決まりを変えたときに要る容量を見積もる（決まりは変えない）。
func (s *Server) handlePreviewBackupRetention(w http.ResponseWriter, r *http.Request) error {
	var req retentionRequest
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	pred, err := s.backup.PredictCapacity(r.Context(), req.policy())
	if err != nil {
		return retentionFieldError(err)
	}
	httpx.WriteJSON(w, http.StatusOK, pred)
	return nil
}

// handleUpdateBackupRetention は、見積もりを見たうえで、世代を残す決まりを決める。
func (s *Server) handleUpdateBackupRetention(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	var req retentionRequest
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	p := req.policy()
	if err := p.Validate(); err != nil {
		return retentionFieldError(err)
	}
	if !req.Confirm {
		return httpx.UnprocessableEntity("要る容量の見積もりを確かめてから、決めてください。").
			WithField("confirm", "「容量を見積もる」で見積もりを出し、確かめてから決めてください。")
	}
	pred, err := s.backup.PredictCapacity(ctx, p)
	if err != nil {
		return retentionFieldError(err)
	}
	before, _ := s.backup.Retention()
	if err := s.backup.SetRetention(p); err != nil {
		return backupAPIError(err)
	}
	e := auditEntryBase(r)
	e.Action = audit.ActionSettingUpdate
	e.TargetType = "backup"
	e.Summary = fmt.Sprintf("世代を残す決まりを「%s」から「%s」に変えました", before, p)
	e.Detail = map[string]any{"before": before, "after": p, "steady_bytes": pred.SteadyBytes, "would_delete": pred.WouldDelete,
		"reclaim_bytes": pred.ReclaimBytes, "fits": pred.Fits}
	audit.Record(ctx, s.db.Write(), e)
	msg := fmt.Sprintf("世代を残す決まりを「%s」にしました。次のバックアップのときから、この決まりで古い世代を片付けます。", p)
	if len(pred.WouldDelete) > 0 {
		msg += fmt.Sprintf("次の片付けで %d 個の世代が消えます。", len(pred.WouldDelete))
	}
	if !pred.Fits {
		msg += "保存先の空きが、見積もりに足りない見込みです。空きの多い媒体を保存先にすることをおすすめします。"
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"ok": true, "retention": map[string]any{"policy": p, "source": "screen"}, "prediction": pred, "message": msg,
	})
	return nil
}

// handleBackupStoreStats は、世代の置き場の大きさを返す（すべての世代の塊の一覧を読むため、一覧とは分けて、見るときだけ数える）。
func (s *Server) handleBackupStoreStats(w http.ResponseWriter, r *http.Request) error {
	st, err := s.backup.StoreStats()
	if err != nil {
		return backupAPIError(err)
	}
	httpx.WriteJSON(w, http.StatusOK, st)
	return nil
}
