package server

import (
	"context"
	"errors"
	"gyomu/app/internal/bizlink"
	"net/http"

	"gyomu/app/internal/biz"
	"gyomu/app/internal/httpx"
	"gyomu/app/internal/inventory"
	"gyomu/app/internal/opsscope"
	"gyomu/app/internal/rbac"
	"gyomu/app/internal/salesscope"
)

// ---------------------------------------------------------------------------
// 在庫
//
// 見られる品目は、在庫を見る権限の範囲（品目は部署を持たない全社共通のもの。自分のみの範囲では自分が登録した品目だけ。
// opsscope）。増減・引当・棚卸の調整は、見られる品目の分だけ。案件の番号・名前は、その案件を見てよい行だけに出す
// （見てよくなければ project_hidden。品目の手元の数量は、すべての増減の合計のため、行そのものは出す）。
// ---------------------------------------------------------------------------

// itemFilter は品目の一覧の条件（並べ替えを含む）と見られる範囲を読む（一覧と出力で同じ条件・同じ範囲・同じ並び順を使う）。
func (s *Server) itemFilter(r *http.Request) (inventory.ItemFilter, error) {
	q := r.URL.Query()
	f := inventory.ItemFilter{Q: q.Get("q"), BelowReorder: q.Get("below") == "1", IncludeInactive: q.Get("all") == "1"}
	var err error
	if f.Access, err = s.opsFilter(r.Context(), rbac.PermItemRead); err != nil {
		return f, err
	}
	f.Sort, err = listSort(r, inventory.ItemSort)
	return f, err
}

func (s *Server) handleListItems(w http.ResponseWriter, r *http.Request) error {
	f, err := s.itemFilter(r)
	if err != nil {
		return err
	}
	list, err := s.inventory.Items(r.Context(), f)
	if err != nil {
		return err
	}
	p := principalFrom(r.Context())
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": list, "can": map[string]bool{
		"manage": p.Has(rbac.PermItemManage), "move": p.Has(rbac.PermStockMove), "adjust": p.Has(rbac.PermStockAdjust),
	}})
	return nil
}

func (s *Server) handleGetItem(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	// 在庫を見る権限の範囲の外の品目は、無い品目と同じ「見つかりません」
	if err := s.requireOpsRecord(ctx, opsscope.Item, id, rbac.PermItemRead); err != nil {
		return err
	}
	it, err := s.inventory.Item(ctx, id)
	var verr *biz.ValidationError
	if errors.As(err, &verr) {
		return httpx.NotFound("品目")
	}
	if err != nil {
		return err
	}
	access, err := s.opsFilter(ctx, rbac.PermItemRead)
	if err != nil {
		return err
	}
	moves, total, err := s.inventory.Moves(ctx, inventory.MoveFilter{ItemID: id, Limit: 100, Access: access})
	if err != nil {
		return err
	}
	if err := s.hideMoveProjects(ctx, moves); err != nil {
		return err
	}
	allocs, err := s.inventory.Allocations(ctx, inventory.AllocationFilter{ItemID: id, Access: access})
	if err != nil {
		return err
	}
	// 引当先の受注の番号・案件の番号は、それぞれを見てよい行だけ
	if err := s.hideAllocationOrders(ctx, allocs); err != nil {
		return err
	}
	if err := s.hideAllocationProjects(ctx, allocs); err != nil {
		return err
	}
	adjs, err := s.inventory.ListAdjustments(ctx, inventory.AdjustmentFilter{ItemID: id, Access: access})
	if err != nil {
		return err
	}
	p := principalFrom(ctx)
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"item": it, "moves": moves, "moves_total": total, "allocations": allocs, "adjustments": adjs,
		"can": map[string]bool{"manage": s.canOps(ctx, opsscope.Item, id, rbac.PermItemManage), "move": p.Has(rbac.PermStockMove),
			"adjust": p.Has(rbac.PermStockAdjust)},
	})
	return nil
}

type itemReq struct {
	Code              string `json:"code"`
	Name              string `json:"name"`
	Unit              string `json:"unit"`
	UnitCost          int64  `json:"unit_cost"`
	ReorderPointMilli int64  `json:"reorder_point_milli"`
	// DefaultSupplierID / OrderLotMilli は、在庫から発注の下書きを作る連携のとき
	DefaultSupplierID *int64 `json:"default_supplier_id"`
	OrderLotMilli     int64  `json:"order_lot_milli"`
	Location          string `json:"location"`
	IsActive          *bool  `json:"is_active"`
	Note              string `json:"note"`
	Version           int    `json:"version"`
	RequestKey        string `json:"request_key"`
}

func (s *Server) handleSaveItem(w http.ResponseWriter, r *http.Request) error {
	id, err := optionalPathID(r, "id")
	if err != nil {
		return err
	}
	var req itemReq
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	if id > 0 {
		if err := s.requireOpsRecord(r.Context(), opsscope.Item, id, rbac.PermItemRead, rbac.PermItemManage); err != nil {
			return err
		}
	}
	active := true
	if req.IsActive != nil {
		active = *req.IsActive
	}
	// 連携を使わない会社では、いつもの仕入先と発注の単位を落とす（画面に無くても、口から入れさせない）
	if !s.integrationUse(r, bizlink.StockPurchase) {
		req.DefaultSupplierID, req.OrderLotMilli = nil, 0
	}
	newID, err := s.inventory.SaveItem(r.Context(), inventory.ItemInput{
		ID: id, Code: req.Code, Name: req.Name, Unit: req.Unit, UnitCost: req.UnitCost, ReorderPointMilli: req.ReorderPointMilli,
		DefaultSupplierID: req.DefaultSupplierID, OrderLotMilli: req.OrderLotMilli,
		Location: req.Location, IsActive: active, Note: req.Note, Version: req.Version, RequestKey: req.RequestKey,
	}, bizActor(r))
	if err != nil {
		return err
	}
	status := http.StatusOK
	if id == 0 {
		status = http.StatusCreated
	}
	httpx.WriteJSON(w, status, createdBody(r.Context(), map[string]any{"id": newID, "message": "品目を保存しました。"}))
	return nil
}

// moveFilter は増減の記録の一覧の条件（並べ替えを含む）と見られる範囲を読む（一覧と出力で同じ条件・同じ範囲・同じ並び順を使う）。
func (s *Server) moveFilter(r *http.Request) (inventory.MoveFilter, error) {
	f := inventory.MoveFilter{ItemID: queryInt64(r, "item_id"), ProjectID: queryInt64(r, "project_id"),
		From: dateParam(r, "from"), To: dateParam(r, "to")}
	var err error
	if f.Access, err = s.opsFilter(r.Context(), rbac.PermItemRead); err != nil {
		return f, err
	}
	// 案件で絞るのは、その案件を見られるときだけ（見られない案件の番号で絞って、使った材料が分からないように）
	if f.ProjectID > 0 {
		visible, err := s.visibleProjects(r.Context(), []int64{f.ProjectID})
		if err != nil {
			return f, err
		}
		if !visible[f.ProjectID] {
			f.ProjectID = -1
		}
	}
	f.Sort, err = listSort(r, inventory.MoveSort)
	return f, err
}

func (s *Server) handleListMoves(w http.ResponseWriter, r *http.Request) error {
	pg := readPage(r)
	f, err := s.moveFilter(r)
	if err != nil {
		return err
	}
	f.Limit, f.Offset = pg.limit(), pg.offset()
	list, total, err := s.inventory.Moves(r.Context(), f)
	if err != nil {
		return err
	}
	if err := s.hideMoveProjects(r.Context(), list); err != nil {
		return err
	}
	writePage(w, list, total, pg)
	return nil
}

type moveReq struct {
	ItemID        int64  `json:"item_id"`
	MovedOn       string `json:"moved_on"`
	Kind          string `json:"kind"`
	QuantityMilli int64  `json:"quantity_milli"`
	UnitCost      *int64 `json:"unit_cost"`
	ProjectID     *int64 `json:"project_id"`
	AllocationID  *int64 `json:"allocation_id"`
	Note          string `json:"note"`
	RequestKey    string `json:"request_key"`
}

// refScopes は、入力で指定できる品目の範囲（在庫を見る権限の範囲）と案件の範囲（案件を見る権限の範囲）を返す。
// 範囲の外は、業務の側で無いものと同じ誤りにする（ID を直接指定されても、範囲の外のものは使わない。有るかどうかも漏らさない）。
func (s *Server) refScopes(ctx context.Context) (items, projects *opsscope.Access, err error) {
	if items, err = s.opsFilter(ctx, rbac.PermItemRead); err != nil {
		return nil, nil, err
	}
	if projects, err = s.projectRefFilter(ctx); err != nil {
		return nil, nil, err
	}
	return items, projects, nil
}

func (s *Server) handleCreateMove(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	var req moveReq
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	items, projects, err := s.refScopes(ctx)
	if err != nil {
		return err
	}
	id, err := s.inventory.Move(ctx, inventory.MoveInput{
		ItemID: req.ItemID, MovedOn: req.MovedOn, Kind: req.Kind, QuantityMilli: req.QuantityMilli, UnitCost: req.UnitCost,
		ProjectID: req.ProjectID, AllocationID: req.AllocationID, Note: req.Note, RequestKey: req.RequestKey,
		Items: items, Projects: projects,
	}, bizActor(r))
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusCreated, map[string]any{"id": id, "message": "在庫の増減を記録しました。"})
	return nil
}

type stockReasonReq struct {
	Reason string `json:"reason"`
	requestKeyReq
}

// requireItemRow は、品目を持つ行（増減・引当）の品目が、在庫を見る権限の範囲に入ることを確かめる（入らなければ「見つかりません」）。
// query は ? に行の ID を受け取り、品目の ID を返す。
func (s *Server) requireItemRow(ctx context.Context, query string, id int64, what string, ops ...string) error {
	itemID, err := s.lookupID(ctx, query, id)
	if err != nil {
		return httpx.NotFound(what)
	}
	if err := s.requireOpsRecord(ctx, opsscope.Item, itemID, rbac.PermItemRead, ops...); err != nil {
		if isNotFound(err) {
			return httpx.NotFound(what)
		}
		return err
	}
	return nil
}

func (s *Server) handleCancelMove(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	var req stockReasonReq
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	if err := s.requireItemRow(r.Context(), `SELECT item_id FROM stock_move WHERE id = ?`, id, "在庫の記録", rbac.PermStockMove); err != nil {
		return err
	}
	// 押し直しでは逆の記録を足さない（rev は 0 のまま。在庫は前の送信で戻っている）
	var rev int64
	if _, err := s.actionOnce(r, req.RequestKey, "stock_move_cancel", id, func() error {
		var err error
		rev, err = s.inventory.CancelMove(r.Context(), id, req.Reason, bizActor(r))
		return err
	}); err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"id": rev, "message": "取り消しました（逆の記録を足しました）。"})
	return nil
}

func (s *Server) handleListAllocations(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	// 並べ替えの指定（許可リストに無い項目は 422）
	spec, err := listSort(r, inventory.AllocationSort)
	if err != nil {
		return err
	}
	access, err := s.opsFilter(ctx, rbac.PermItemRead)
	if err != nil {
		return err
	}
	f := inventory.AllocationFilter{ItemID: queryInt64(r, "item_id"), ProjectID: queryInt64(r, "project_id"), OrderID: queryInt64(r, "order_id"),
		ActiveOnly: r.URL.Query().Get("active") == "1", Sort: spec, Access: access}
	// 案件・受注で絞るのは、それを見られるときだけ（見られない番号で絞って、引当の有無が分からないように）
	if f.ProjectID > 0 {
		visible, err := s.visibleProjects(ctx, []int64{f.ProjectID})
		if err != nil {
			return err
		}
		if !visible[f.ProjectID] {
			f.ProjectID = -1
		}
	}
	if f.OrderID > 0 {
		visible, err := s.visibleOrders(ctx, []int64{f.OrderID})
		if err != nil {
			return err
		}
		if !visible[f.OrderID] {
			f.OrderID = -1
		}
	}
	list, err := s.inventory.Allocations(ctx, f)
	if err != nil {
		return err
	}
	if err := s.hideAllocationOrders(ctx, list); err != nil {
		return err
	}
	if err := s.hideAllocationProjects(ctx, list); err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": list})
	return nil
}

type stockAllocationReq struct {
	ItemID        int64  `json:"item_id"`
	OrderLineID   *int64 `json:"order_line_id"`
	ProjectID     *int64 `json:"project_id"`
	QuantityMilli int64  `json:"quantity_milli"`
	Note          string `json:"note"`
	RequestKey    string `json:"request_key"`
}

func (s *Server) handleCreateAllocation(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	var req stockAllocationReq
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	items, projects, err := s.refScopes(ctx)
	if err != nil {
		return err
	}
	// 受注の明細は、受注を見る権限の範囲（担当部署）の受注のものだけ（販売の伝票の範囲）
	orders, err := salesscope.PickOrders(ctx, s.db.Read(), principalFrom(ctx))
	if err != nil {
		return err
	}
	id, err := s.inventory.Allocate(ctx, inventory.AllocationInput{
		ItemID: req.ItemID, OrderLineID: req.OrderLineID, ProjectID: req.ProjectID, QuantityMilli: req.QuantityMilli,
		Note: req.Note, RequestKey: req.RequestKey, Items: items, Projects: projects, Orders: &orders,
	}, bizActor(r))
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusCreated, map[string]any{"id": id, "message": "在庫を引当てました。"})
	return nil
}

func (s *Server) handleReleaseAllocation(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	key, err := decodeRequestKey(w, r)
	if err != nil {
		return err
	}
	if err := s.requireItemRow(r.Context(), `SELECT item_id FROM stock_allocation WHERE id = ?`, id, "引当", rbac.PermStockMove); err != nil {
		return err
	}
	if _, err := s.actionOnce(r, key, "stock_allocation_release", id, func() error {
		return s.inventory.ReleaseAllocation(r.Context(), id, bizActor(r))
	}); err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"message": "引当を解除しました。"})
	return nil
}

func (s *Server) handleListAdjustments(w http.ResponseWriter, r *http.Request) error {
	// 並べ替えの指定（許可リストに無い項目は 422）
	spec, err := listSort(r, inventory.AdjustmentSort)
	if err != nil {
		return err
	}
	access, err := s.opsFilter(r.Context(), rbac.PermItemRead)
	if err != nil {
		return err
	}
	list, err := s.inventory.ListAdjustments(r.Context(), inventory.AdjustmentFilter{ItemID: queryInt64(r, "item_id"), Sort: spec, Access: access})
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": list})
	return nil
}

type adjustmentReq struct {
	ItemID       int64  `json:"item_id"`
	CountedMilli int64  `json:"counted_milli"`
	CountedOn    string `json:"counted_on"`
	Reason       string `json:"reason"`
	RequestKey   string `json:"request_key"`
}

func (s *Server) handleCreateAdjustment(w http.ResponseWriter, r *http.Request) error {
	var req adjustmentReq
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	items, err := s.opsFilter(r.Context(), rbac.PermItemRead)
	if err != nil {
		return err
	}
	id, applied, err := s.inventory.RequestAdjustment(r.Context(), inventory.AdjustmentInput{
		ItemID: req.ItemID, CountedMilli: req.CountedMilli, CountedOn: req.CountedOn, Reason: req.Reason, RequestKey: req.RequestKey,
		Items: items,
	}, bizActor(r))
	if err != nil {
		return err
	}
	msg := "棚卸の調整を申請しました。承認されると在庫に反映されます。"
	if applied {
		msg = "在庫を調整しました（承認を使わない設定）。"
	}
	httpx.WriteJSON(w, http.StatusCreated, map[string]any{"id": id, "applied": applied, "message": msg})
	return nil
}
