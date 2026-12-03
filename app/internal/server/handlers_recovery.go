package server

// 新しい PC への復旧の結果。
//
//	GET  /api/recovery   最後に戻したあとに行ったこと（消した・この PC のままにした・片付けた・バックアップに入らないもの）

import (
	"net/http"

	"gyomu/app/internal/httpx"
	"gyomu/app/internal/recovery"
)

func (s *Server) handleRecoveryStatus(w http.ResponseWriter, r *http.Request) error {
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"report": recovery.LastReport(r.Context(), s.db.Read())})
	return nil
}
