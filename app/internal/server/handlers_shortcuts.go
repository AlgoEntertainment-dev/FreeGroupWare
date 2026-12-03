package server

import (
	"net/http"

	"gyomu/app/internal/httpx"
	"gyomu/app/internal/modules"
	"gyomu/app/internal/shortcut"
)

// ---------------------------------------------------------------------------
// ホームのショートカット（open-issues P1-8）
//
// 本人の分だけを読み書きする（利用者の番号は受け取らない。ほかの人の分は扱えない）。
// 置ける画面はサーバーの一覧（internal/shortcut）で決め、権限・使っている機能で出し分ける。
// ---------------------------------------------------------------------------

type shortcutsReq struct {
	// Keys は置く画面の鍵（並び順どおり。12 個まで）
	Keys []string `json:"keys"`
}

// handleGetShortcuts は、置いてある画面（いま開けるか）と、いま置ける画面を返す。
func (s *Server) handleGetShortcuts(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	p := principalFrom(ctx)
	enabled, err := modules.EnabledSet(ctx, s.db.Read())
	if err != nil {
		return err
	}
	keys, err := shortcut.Pinned(ctx, s.db.Read(), p.UserID)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, shortcut.BuildView(keys, p, enabled))
	return nil
}

// handleSaveShortcuts は、置く画面を並び順どおりに置き換える（変わったときは操作履歴に残す）。
func (s *Server) handleSaveShortcuts(w http.ResponseWriter, r *http.Request) error {
	var req shortcutsReq
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	keys := req.Keys
	if keys == nil {
		keys = []string{}
	}
	ctx := r.Context()
	p := principalFrom(ctx)
	enabled, err := modules.EnabledSet(ctx, s.db.Read())
	if err != nil {
		return err
	}
	current, err := shortcut.Pinned(ctx, s.db.Read(), p.UserID)
	if err != nil {
		return err
	}
	if err := shortcut.Validate(keys, current, p, enabled); err != nil {
		return err
	}
	// いまは開けないため画面に出していない画面（名前も送っていない）は、置いたまま残す（開けるようになると、また出る）
	keys = shortcut.KeepHidden(keys, current, p, enabled)
	if _, err := shortcut.Replace(ctx, s.db, p.UserID, keys, auditEntryBase(r)); err != nil {
		return err
	}
	saved, err := shortcut.Pinned(ctx, s.db.Read(), p.UserID)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, shortcut.BuildView(saved, p, enabled))
	return nil
}
