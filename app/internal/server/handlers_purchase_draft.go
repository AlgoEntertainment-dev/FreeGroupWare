package server

// 在庫・受注から発注の下書きを作る口（2026-09-25 の持ち主の指示 §4-②③）。
//
// **連携を使わない会社では、新しく作る口を断る。**画面に出ていないだけでなく、
// 口を直に叩かれても作らない。
//
// ただし、**すでに作った発注は見えたままにする**（「これから作るのを止める」ことと
// 「すでにある結びを解除する」ことは別のこと）。作った発注はふつうの発注なので、
// 発注の画面からいつもどおり直せる・取り消せる。
//
// 作るのは**発注の下書き**だけ。承認・発注書は、これまでどおり人が進める。

import (
	"net/http"

	"gyomu/app/internal/bizlink"
	"gyomu/app/internal/httpx"
	"gyomu/app/internal/modules"
	"gyomu/app/internal/purchase"
	"gyomu/app/internal/rbac"
)

// handleStockShortages は、発注点を下回っていて、まだ手配が足りない品目を返す。
func (s *Server) handleStockShortages(w http.ResponseWriter, r *http.Request) error {
	if err := s.requireIntegration(r, bizlink.StockPurchase, "在庫から発注の下書きを作る"); err != nil {
		return err
	}
	// all=1 で、手配が足りているものも出す（下書きで押さえているぶんを確かめるため）
	list, err := s.purchase.StockShortages(r.Context(), r.URL.Query().Get("all") == "1")
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": list})
	return nil
}

// handleCreateOrdersFromStock は、選んだ品目から仕入先ごとに発注の下書きを作る。
func (s *Server) handleCreateOrdersFromStock(w http.ResponseWriter, r *http.Request) error {
	if err := s.requireIntegration(r, bizlink.StockPurchase, "在庫から発注の下書きを作る"); err != nil {
		return err
	}
	var in purchase.StockDraftInput
	if err := httpx.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	list, err := s.purchase.CreateFromStock(r.Context(), in, bizActor(r))
	if err != nil {
		// **成功したふりをしない。**途中で止まったときは、どこまで作れたかも返す
		if len(list) > 0 {
			httpx.WriteJSON(w, http.StatusConflict, map[string]any{
				"error": map[string]any{
					"code":    "partial",
					"message": "途中で止まりました。作れたぶんだけ残っています。",
					"hint":    "下の発注を確かめてから、残りをやり直してください。",
				},
				"orders": list,
			})
			return nil
		}
		return err
	}
	httpx.WriteJSON(w, http.StatusCreated, map[string]any{"orders": list})
	return nil
}

// handleSalesOrderForPurchase は、受注の明細と、そこからすでに発注した量を返す。
func (s *Server) handleSalesOrderForPurchase(w http.ResponseWriter, r *http.Request) error {
	if err := s.requireIntegration(r, bizlink.OrderPurchase, "受注から発注の下書きを作る"); err != nil {
		return err
	}
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	res, err := s.purchase.SalesOrderForPurchase(r.Context(), id)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, res)
	return nil
}

// handleCreateOrderFromSalesOrder は、受注の明細から発注の下書きを 1 件作る。
func (s *Server) handleCreateOrderFromSalesOrder(w http.ResponseWriter, r *http.Request) error {
	if err := s.requireIntegration(r, bizlink.OrderPurchase, "受注から発注の下書きを作る"); err != nil {
		return err
	}
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	var in purchase.SalesOrderDraftInput
	if err := httpx.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	res, err := s.purchase.CreateFromSalesOrder(r.Context(), id, in, bizActor(r))
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusCreated, res)
	return nil
}

// handleSalesOrderPurchaseOrders は、その受注から起こした発注の一覧（受注の画面に出す）。
//
// **購買を使っていない会社・見る権限の無い人には、空で返す。**
// 受注の画面が、購買の中身で壊れないようにするため。
func (s *Server) handleSalesOrderPurchaseOrders(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	empty := map[string]any{"items": []any{}, "available": false, "can_create": false}
	on, err := modules.IsEnabled(r.Context(), s.db.Read(), modules.Purchase)
	switch p := principalFrom(r.Context()); {
	case err != nil, !on, p == nil, p != nil && !p.Has(rbac.PermPurchaseOrderRead):
		httpx.WriteJSON(w, http.StatusOK, empty)
		return nil
	}
	list, err := s.purchase.LinkedOrders(r.Context(), id)
	if err != nil {
		return err
	}
	// 連携を「使わない」に戻しても、**すでに作った発注は見せる**。
	// 新しく作る入口（ボタン）だけを止める。
	use := s.integrationUse(r, bizlink.OrderPurchase)
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"items": list, "available": use || len(list) > 0, "can_create": use,
	})
	return nil
}
