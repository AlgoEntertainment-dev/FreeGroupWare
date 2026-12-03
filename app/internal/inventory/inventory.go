// Package inventory は在庫（品目・入出庫・案件での使用・引当・棚卸の調整）を扱う。
//
// 原則
//   - 在庫の増減はすべて stock_move に追記する。取消は逆の記録を足して表し、同じ増減は二度取り消せない
//   - 手元の数量をマイナスにしない。ほかの引当の分には手を付けない（アプリで確かめ、DB のトリガでも拒否）
//   - 棚卸の差の調整は共通承認（stock_adjustment）を通す
//   - 数量は 1000 = 1、金額は円（数量 × 単価。1 円未満は四捨五入）
package inventory

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"gyomu/app/internal/approval"
	"gyomu/app/internal/audit"
	"gyomu/app/internal/biz"
	"gyomu/app/internal/numbering"
	"gyomu/app/internal/opsscope"
	"gyomu/app/internal/salesscope"
	"gyomu/app/internal/store"
	"gyomu/app/internal/timeutil"
)

// scopeCond は、品目（別名 i）を範囲 a に絞る条件を where に足す（a が nil なら絞らない。業務の内部処理・テスト用）。
func scopeCond(a *opsscope.Access, where []string, args []any) ([]string, []any) {
	if a == nil {
		return where, args
	}
	c, ca := a.Clause(opsscope.Item, "i")
	return append(where, c), append(args, ca...)
}

func init() {
	numbering.RegisterNumberedColumn(numbering.CodeItem, "item", "code")
}

// TargetAdjust は棚卸の調整の承認対象（approval_target_type.code）。
const TargetAdjust = "stock_adjustment"

// StateError の種類。
const (
	CodeInsufficientStock     = "insufficient_stock"
	CodeInsufficientAvailable = "insufficient_available"
	CodeOverAllocation        = "over_allocation_stock"
	CodeAlreadyCancelled      = "already_cancelled"
	CodeInvalidState          = "invalid_state"
)

var kindLabels = map[string]string{
	"receive": "入庫", "issue": "出庫", "use": "案件で使用", "adjust": "棚卸の調整", "cancel": "取消",
}

var allocationStatusLabels = map[string]string{"active": "引当中", "released": "解除", "done": "使い終わり"}

var adjustmentStatusLabels = map[string]string{
	"draft": "申請の準備中", "pending": "承認待ち", "applied": "反映済み", "returned": "差戻し", "rejected": "却下", "withdrawn": "取下げ",
}

// Service は在庫の窓口。権限の確認は呼び出し側（HTTP 層）で行う。
type Service struct {
	db       *store.DB
	approval *approval.Engine
}

// NewService を作る。棚卸の調整の承認結果を反映する受け口も登録する。
func NewService(db *store.DB, engine *approval.Engine) *Service {
	registerHooks()
	return &Service{db: db, approval: engine}
}

func translateDBError(err error) error {
	if err == nil {
		return nil
	}
	msg := err.Error()
	switch {
	case strings.Contains(msg, "insufficient_stock"):
		return biz.State(CodeInsufficientStock, "在庫の数量が足りません（手元の数量がマイナスになります）。", "数量を確かめてください。")
	case strings.Contains(msg, "over_allocation_stock"):
		return biz.State(CodeOverAllocation, "引当てられる数量を超えています。", "手元の数量と、ほかの引当を確かめてください。")
	case strings.Contains(msg, "ux_stock_move_reverse"), strings.Contains(msg, "stock_move.reverses_id"):
		return biz.State(CodeAlreadyCancelled, "この記録は、すでに取り消されています。", "画面を再読み込みしてください。")
	case strings.Contains(msg, "ux_item_code"), strings.Contains(msg, "item.code"):
		return biz.InvalidField("code", "この品目コードはすでに使われています。")
	}
	return err
}

// AmountOf は数量（1000 = 1）× 単価の金額（円）を返す（四捨五入。符号は付けない）。
func AmountOf(qtyMilli, unitCost int64) int64 {
	v := qtyMilli * unitCost
	if v < 0 {
		v = -v
	}
	return (v + 500) / 1000
}

func today() string { return timeutil.Today(timeutil.JST) }

func isDate(s string) bool {
	_, err := time.Parse(timeutil.DateLayout, s)
	return err == nil && len(s) == 10
}

func nz(p *int64) any {
	if p == nil || *p == 0 {
		return nil
	}
	return *p
}

func nullID(v sql.NullInt64) *int64 {
	if !v.Valid {
		return nil
	}
	x := v.Int64
	return &x
}

// ---------------------------------------------------------------------------
// 再送（二重送信）の検出
// ---------------------------------------------------------------------------

// lookupRequestKey・saveRequestKey の決まりは biz.LookupRequestKey（ほかの人のキーは断る）。
func lookupRequestKey(ctx context.Context, tx *sql.Tx, key, resourceType string, actor int64) (int64, bool, error) {
	return biz.LookupRequestKey(ctx, tx, key, resourceType, actor)
}

func saveRequestKey(ctx context.Context, tx *sql.Tx, key, resourceType string, id, actor int64) error {
	return biz.SaveRequestKey(ctx, tx, key, resourceType, id, actor)
}

// ---------------------------------------------------------------------------
// 品目
// ---------------------------------------------------------------------------

// Item は品目 1 件（在庫の数量つき）。
type Item struct {
	ID                int64  `json:"id"`
	Code              string `json:"code"`
	Name              string `json:"name"`
	Unit              string `json:"unit"`
	UnitCost          int64  `json:"unit_cost"`
	ReorderPointMilli int64  `json:"reorder_point_milli"`
	// DefaultSupplierID / OrderLotMilli は、在庫から発注の下書きを作るとき（連携。使わない会社では空）
	DefaultSupplierID   *int64 `json:"default_supplier_id"`
	DefaultSupplierName string `json:"default_supplier_name"`
	OrderLotMilli       int64  `json:"order_lot_milli"`
	Location            string `json:"location"`
	IsActive            bool   `json:"is_active"`
	Note                string `json:"note"`
	Version             int    `json:"version"`
	OnHandMilli         int64  `json:"on_hand_milli"`
	AllocatedMilli      int64  `json:"allocated_milli"`
	AvailableMilli      int64  `json:"available_milli"`
	StockValue          int64  `json:"stock_value"`
	BelowReorder        bool   `json:"below_reorder"`
}

// 手元・引当済みの数量の式は、並べ替え（sort.go）と同じものを使う。
const itemColumns = `i.id, i.code, i.name, i.unit, i.unit_cost, i.reorder_point_milli,
    i.default_supplier_id, COALESCE((SELECT sp.name FROM supplier sp WHERE sp.id = i.default_supplier_id), ''),
    COALESCE(i.order_lot_milli, 0), i.location, i.is_active, i.note, i.version,
    ` + onHandExpr + `,
    ` + allocatedExpr

func scanItem(sc interface{ Scan(...any) error }) (Item, error) {
	var it Item
	var active int
	err := sc.Scan(&it.ID, &it.Code, &it.Name, &it.Unit, &it.UnitCost, &it.ReorderPointMilli,
		&it.DefaultSupplierID, &it.DefaultSupplierName, &it.OrderLotMilli,
		&it.Location, &active, &it.Note, &it.Version,
		&it.OnHandMilli, &it.AllocatedMilli)
	it.IsActive = active == 1
	it.AvailableMilli = it.OnHandMilli - it.AllocatedMilli
	it.StockValue = AmountOf(it.OnHandMilli, it.UnitCost)
	it.BelowReorder = it.ReorderPointMilli > 0 && it.AvailableMilli < it.ReorderPointMilli
	return it, err
}

// ItemFilter は品目の一覧の条件。
type ItemFilter struct {
	Q               string
	BelowReorder    bool
	IncludeInactive bool
	// Sort は並べ替えの指定（ItemSort の項目。ゼロ値はいつもの並び順）
	Sort SortSpec
	// Access は、出す品目の範囲（在庫を見る権限の範囲。opsscope）。nil なら限らない（業務の内部処理・テスト用）
	Access *opsscope.Access
}

// Items は品目を返す。
func (s *Service) Items(ctx context.Context, f ItemFilter) ([]Item, error) {
	where := []string{"i.deleted_at IS NULL"}
	var args []any
	where, args = scopeCond(f.Access, where, args)
	if !f.IncludeInactive {
		where = append(where, "i.is_active = 1")
	}
	if q := strings.TrimSpace(f.Q); q != "" {
		where = append(where, "(i.code LIKE ? OR i.name LIKE ?)")
		args = append(args, "%"+q+"%", "%"+q+"%")
	}
	rows, err := s.db.Read().QueryContext(ctx, `SELECT `+itemColumns+` FROM item i WHERE `+strings.Join(where, " AND ")+`
        ORDER BY `+ItemSort.OrderBy(f.Sort)+` LIMIT 2000`, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []Item{}
	for rows.Next() {
		it, err := scanItem(rows)
		if err != nil {
			return nil, err
		}
		if f.BelowReorder && !it.BelowReorder {
			continue
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

func getItem(ctx context.Context, q store.Queryer, id int64) (*Item, error) {
	return getItemIn(ctx, q, id, nil)
}

// getItemIn は、範囲 a（在庫を見る権限の範囲。nil なら限らない）に入る品目 1 件を返す。範囲の外は、無い品目と同じ誤り。
func getItemIn(ctx context.Context, q store.Queryer, id int64, a *opsscope.Access) (*Item, error) {
	query := `SELECT ` + itemColumns + ` FROM item i WHERE i.id = ? AND i.deleted_at IS NULL`
	args := []any{id}
	if a != nil {
		c, ca := a.Clause(opsscope.Item, "i")
		query += " AND " + c
		args = append(args, ca...)
	}
	it, err := scanItem(q.QueryRowContext(ctx, query, args...))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, biz.InvalidField("item_id", "品目が見つかりません。選び直してください。")
	}
	if err != nil {
		return nil, err
	}
	return &it, nil
}

// Item は品目 1 件を返す。
func (s *Service) Item(ctx context.Context, id int64) (*Item, error) {
	return getItem(ctx, s.db.Read(), id)
}

// ItemInput は品目の入力。
type ItemInput struct {
	ID                int64
	Code              string
	Name              string
	Unit              string
	UnitCost          int64
	ReorderPointMilli int64
	DefaultSupplierID *int64
	OrderLotMilli     int64
	Location          string
	IsActive          bool
	Note              string
	Version           int
	// RequestKey は登録の送信の識別子（押し直しで二重に登録しない。biz.LookupRequestKey）。
	RequestKey string
}

// SaveItem は品目を登録・変更する。コードが空なら採番する。
func (s *Service) SaveItem(ctx context.Context, in ItemInput, actor biz.Actor) (int64, error) {
	errs := map[string]string{}
	in.Name, in.Code, in.Unit = strings.TrimSpace(in.Name), strings.TrimSpace(in.Code), strings.TrimSpace(in.Unit)
	if in.Name == "" || len([]rune(in.Name)) > 100 {
		errs["name"] = "品名を 100 文字以内で入力してください。"
	}
	if len([]rune(in.Code)) > 30 {
		errs["code"] = "品目コードは 30 文字以内にしてください。"
	}
	if in.Unit == "" {
		in.Unit = "個"
	}
	if in.UnitCost < 0 {
		errs["unit_cost"] = "単価は 0 円以上で入力してください。"
	}
	if in.ReorderPointMilli < 0 {
		errs["reorder_point_milli"] = "発注点は 0 以上で入力してください。"
	}
	if in.OrderLotMilli < 0 {
		errs["order_lot_milli"] = "発注の単位は 0 以上で入力してください。"
	}
	if len(errs) > 0 {
		return 0, biz.Invalid(errs)
	}
	id := in.ID
	err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		now := timeutil.NowString()
		if id == 0 {
			// 同じ送信の識別子で登録済みなら、前に作った品目を返す（コードを採番し直さない）
			if rid, found, err := lookupRequestKey(ctx, tx, in.RequestKey, "item", actor.UserID); err != nil || found {
				id = rid
				return err
			}
			if in.Code == "" {
				code, err := numbering.NextWithRetry(ctx, tx, numbering.CodeItem, timeutil.Now(), 4)
				if err != nil {
					return err
				}
				in.Code = code
			}
			res, err := tx.ExecContext(ctx, `
                INSERT INTO item (code, name, unit, unit_cost, reorder_point_milli, default_supplier_id, order_lot_milli,
                        location, is_active, note, created_at, created_by, updated_at, updated_by)
                VALUES (?, ?, ?, ?, ?, ?, ?, ?, 1, ?, ?, ?, ?, ?)`,
				in.Code, in.Name, in.Unit, in.UnitCost, in.ReorderPointMilli, in.DefaultSupplierID, in.OrderLotMilli,
				strings.TrimSpace(in.Location), strings.TrimSpace(in.Note),
				now, actor.UserID, now, actor.UserID)
			if err != nil {
				return translateDBError(err)
			}
			if id, err = res.LastInsertId(); err != nil {
				return err
			}
			if err := saveRequestKey(ctx, tx, in.RequestKey, "item", id, actor.UserID); err != nil {
				return err
			}
			return audit.Write(ctx, tx, actor.Entry(audit.ActionCreate, "item", id, fmt.Sprintf("品目 %s「%s」を登録しました", in.Code, in.Name), nil))
		}
		if in.Code == "" {
			return biz.InvalidField("code", "品目コードを入力してください。")
		}
		res, err := tx.ExecContext(ctx, `
            UPDATE item SET code = ?, name = ?, unit = ?, unit_cost = ?, reorder_point_milli = ?,
                default_supplier_id = ?, order_lot_milli = ?, location = ?, is_active = ?, note = ?,
                updated_at = ?, updated_by = ?, version = version + 1
            WHERE id = ? AND deleted_at IS NULL AND version = ?`,
			in.Code, in.Name, in.Unit, in.UnitCost, in.ReorderPointMilli, in.DefaultSupplierID, in.OrderLotMilli,
			strings.TrimSpace(in.Location), boolInt(in.IsActive),
			strings.TrimSpace(in.Note), now, actor.UserID, id, in.Version)
		if err != nil {
			return translateDBError(err)
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return store.ErrConflict
		}
		return audit.Write(ctx, tx, actor.Entry(audit.ActionUpdate, "item", id, fmt.Sprintf("品目 %s「%s」を変更しました", in.Code, in.Name), nil))
	})
	return id, err
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// ---------------------------------------------------------------------------
// 入出庫・案件での使用
// ---------------------------------------------------------------------------

// Move は在庫の増減 1 件。
type Move struct {
	ID            int64  `json:"id"`
	ItemID        int64  `json:"item_id"`
	ItemCode      string `json:"item_code"`
	ItemName      string `json:"item_name"`
	Unit          string `json:"unit"`
	MovedOn       string `json:"moved_on"`
	Kind          string `json:"kind"`
	KindLabel     string `json:"kind_label"`
	QuantityMilli int64  `json:"quantity_milli"`
	UnitCost      int64  `json:"unit_cost"`
	Amount        int64  `json:"amount"`
	ProjectID     *int64 `json:"project_id"`
	ProjectNo     string `json:"project_no"`
	ProjectName   string `json:"project_name"`
	// ProjectHidden は、案件で使った記録だが、見る人がその案件を見てよくないため、案件の番号・名前・ID を空にしたこと
	ProjectHidden bool   `json:"project_hidden"`
	AllocationID  *int64 `json:"allocation_id"`
	ReversesID    *int64 `json:"reverses_id"`
	Cancelled     bool   `json:"cancelled"`
	Note          string `json:"note"`
	CreatedBy     string `json:"created_by"`
	CreatedAt     string `json:"created_at"`
}

// MoveInput は入出庫の入力。数量は正の値で入れ、種類で増減を決める。
type MoveInput struct {
	ItemID        int64
	MovedOn       string
	Kind          string // receive / issue / use
	QuantityMilli int64
	UnitCost      *int64
	ProjectID     *int64
	AllocationID  *int64
	Note          string
	RequestKey    string
	// Items・Projects は、指定できる品目・案件の範囲（在庫を見る権限・案件を見る権限の範囲）。
	// 範囲の外は、無い品目・案件と同じ誤り。nil なら限らない（業務の内部処理・テスト用）
	Items    *opsscope.Access
	Projects *opsscope.Access
}

const moveColumns = `m.id, m.item_id, i.code, i.name, i.unit, m.moved_on, m.kind, m.quantity_milli, m.unit_cost, m.amount,
    m.project_id, COALESCE(p.project_no, ''), COALESCE(p.name, ''), m.allocation_id, m.reverses_id,
    EXISTS (SELECT 1 FROM stock_move r WHERE r.reverses_id = m.id), m.note, COALESCE(u.display_name, ''), m.created_at`

const moveFrom = ` FROM stock_move m
    JOIN item i ON i.id = m.item_id
    LEFT JOIN project p ON p.id = m.project_id
    LEFT JOIN app_user u ON u.id = m.created_by `

func scanMove(sc interface{ Scan(...any) error }) (Move, error) {
	var m Move
	var project, alloc, rev sql.NullInt64
	var cancelled int
	err := sc.Scan(&m.ID, &m.ItemID, &m.ItemCode, &m.ItemName, &m.Unit, &m.MovedOn, &m.Kind, &m.QuantityMilli, &m.UnitCost, &m.Amount,
		&project, &m.ProjectNo, &m.ProjectName, &alloc, &rev, &cancelled, &m.Note, &m.CreatedBy, &m.CreatedAt)
	m.ProjectID, m.AllocationID, m.ReversesID = nullID(project), nullID(alloc), nullID(rev)
	m.Cancelled = cancelled == 1
	m.KindLabel = kindLabels[m.Kind]
	return m, err
}

// MoveFilter は増減の一覧の条件。
type MoveFilter struct {
	ItemID    int64
	ProjectID int64
	From, To  string
	Limit     int
	Offset    int
	// Sort は並べ替えの指定（MoveSort の項目。ゼロ値はいつもの並び順）。一覧と出力で同じ並び順にする
	Sort SortSpec
	// Access は、品目の範囲（在庫を見る権限の範囲）。見られる品目の増減だけを数えて返す。nil なら限らない（業務の内部処理・テスト用）
	Access *opsscope.Access
}

// Moves は増減の記録を新しい順に返す。
//
// 削除した品目（お試し用のデータを消したときなど）の記録は出さない（記録そのものは追記だけで残る）。
func (s *Service) Moves(ctx context.Context, f MoveFilter) ([]Move, int, error) {
	where := []string{"i.deleted_at IS NULL"}
	var args []any
	where, args = scopeCond(f.Access, where, args)
	if f.ItemID > 0 {
		where = append(where, "m.item_id = ?")
		args = append(args, f.ItemID)
	}
	// ProjectID が負なら、どの増減にも当てはまらない（見られない案件で絞ったとき）
	if f.ProjectID != 0 {
		where = append(where, "m.project_id = ?")
		args = append(args, f.ProjectID)
	}
	if f.From != "" {
		where = append(where, "m.moved_on >= ?")
		args = append(args, f.From)
	}
	if f.To != "" {
		where = append(where, "m.moved_on <= ?")
		args = append(args, f.To)
	}
	cond := strings.Join(where, " AND ")
	q := s.db.Read()
	var total int
	if err := q.QueryRowContext(ctx, `SELECT COUNT(*)`+moveFrom+` WHERE `+cond, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	limit := f.Limit
	if limit <= 0 || limit > 1000 {
		limit = 100
	}
	rows, err := q.QueryContext(ctx, `SELECT `+moveColumns+moveFrom+` WHERE `+cond+` ORDER BY `+MoveSort.OrderBy(f.Sort)+` LIMIT ? OFFSET ?`,
		append(args, limit, f.Offset)...)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = rows.Close() }()
	out := []Move{}
	for rows.Next() {
		m, err := scanMove(rows)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, m)
	}
	return out, total, rows.Err()
}

// projectOpen は、案件（範囲 a に入るもの。nil なら限らない）が、材料を使える状態かを確かめる。範囲の外は、無い案件と同じ誤り。
func projectOpen(ctx context.Context, q store.Queryer, id int64, a *opsscope.Access) error {
	var status string
	query := `SELECT p.status FROM project p WHERE p.id = ? AND p.deleted_at IS NULL`
	args := []any{id}
	if a != nil {
		c, ca := a.Clause(opsscope.Project, "p")
		query += " AND " + c
		args = append(args, ca...)
	}
	err := q.QueryRowContext(ctx, query, args...).Scan(&status)
	if errors.Is(err, sql.ErrNoRows) {
		return biz.InvalidField("project_id", "案件が見つかりません。選び直してください。")
	}
	if err != nil {
		return err
	}
	if status == "cancelled" || status == "done" {
		return biz.State(CodeInvalidState, "完了・中止の案件には、材料の使用を登録できません。", "案件の状態を確かめてください。")
	}
	return nil
}

// Move は入庫・出庫・案件での使用を記録する。同じ request_key の再送は記録しない。
func (s *Service) Move(ctx context.Context, in MoveInput, actor biz.Actor) (int64, error) {
	errs := map[string]string{}
	switch in.Kind {
	case "receive", "issue", "use":
	default:
		errs["kind"] = "入庫・出庫・案件で使用のどれかを選んでください。"
	}
	if in.QuantityMilli <= 0 {
		errs["quantity"] = "数量は 0 より大きい値で入力してください。"
	}
	if in.MovedOn == "" {
		in.MovedOn = today()
	}
	if !isDate(in.MovedOn) {
		errs["moved_on"] = "日付を選んでください。"
	} else if in.MovedOn > today() {
		errs["moved_on"] = "まだ来ていない日付は入力できません。"
	}
	if in.UnitCost != nil && *in.UnitCost < 0 {
		errs["unit_cost"] = "単価は 0 円以上で入力してください。"
	}
	if in.Kind == "use" && (in.ProjectID == nil || *in.ProjectID == 0) && (in.AllocationID == nil || *in.AllocationID == 0) {
		errs["project_id"] = "どの案件で使ったかを選んでください。"
	}
	if len(errs) > 0 {
		return 0, biz.Invalid(errs)
	}
	var id int64
	err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		if rid, found, err := lookupRequestKey(ctx, tx, in.RequestKey, "stock_move", actor.UserID); err != nil {
			return err
		} else if found {
			id = rid
			return nil
		}
		it, err := getItemIn(ctx, tx, in.ItemID, in.Items)
		if err != nil {
			return err
		}
		unitCost := it.UnitCost
		if in.UnitCost != nil {
			unitCost = *in.UnitCost
		}
		qty := in.QuantityMilli
		var allocID *int64
		// fromAllocation は、使った案件が引当の案件であること（利用者が選んだ案件ではない）
		fromAllocation := false
		switch in.Kind {
		case "receive":
			// そのまま
		case "issue", "use":
			if in.AllocationID != nil && *in.AllocationID != 0 {
				// 自分の引当から使う
				var itemID, quantity, used int64
				var status string
				var project sql.NullInt64
				err := tx.QueryRowContext(ctx, `SELECT item_id, quantity_milli, used_milli, status, project_id FROM stock_allocation WHERE id = ?`,
					*in.AllocationID).Scan(&itemID, &quantity, &used, &status, &project)
				if errors.Is(err, sql.ErrNoRows) {
					return biz.InvalidField("allocation_id", "引当が見つかりません。選び直してください。")
				}
				if err != nil {
					return err
				}
				if itemID != it.ID || status != "active" {
					return biz.State(CodeInvalidState, "この引当からは使えません（品目が違うか、解除・使い終わりの引当です）。", "引当の一覧で確かめてください。")
				}
				if quantity-used < qty {
					return biz.State(CodeInsufficientAvailable,
						fmt.Sprintf("引当の残り（%s%s）より多く使おうとしています。", formatQty(quantity-used), it.Unit), "数量を確かめてください。")
				}
				if project.Valid {
					if in.ProjectID != nil && *in.ProjectID != 0 && *in.ProjectID != project.Int64 {
						return biz.InvalidField("project_id", "引当の案件と違う案件は選べません。引当の案件を選ぶか、引当を使わずに登録してください。")
					}
					pid := project.Int64
					in.ProjectID = &pid
					fromAllocation = true
				}
				newUsed := used + qty
				status = "active"
				if newUsed == quantity {
					status = "done"
				}
				if _, err := tx.ExecContext(ctx, `UPDATE stock_allocation SET used_milli = ?, status = ?, updated_at = ?, version = version + 1 WHERE id = ?`,
					newUsed, status, timeutil.NowString(), *in.AllocationID); err != nil {
					return err
				}
				allocID = in.AllocationID
			} else if it.AvailableMilli < qty {
				// 引当の無い出庫は、ほかの引当の分に手を付けない
				return biz.State(CodeInsufficientAvailable,
					fmt.Sprintf("出せる数量が足りません（手元 %s%s のうち、引当済み %s%s を除くと %s%s）。",
						formatQty(it.OnHandMilli), it.Unit, formatQty(it.AllocatedMilli), it.Unit, formatQty(it.AvailableMilli), it.Unit),
					"数量を減らすか、引当から使ってください。")
			}
			if in.Kind == "use" {
				// 案件で使うときは案件が要る（引当から使うときは、引当の案件になる）
				if in.ProjectID == nil || *in.ProjectID == 0 {
					return biz.InvalidField("project_id", "どの案件で使ったかを選んでください。")
				}
				// 引当から使うときの案件は引当の案件（見られる品目の引当を使う人の操作）。選んだ案件は、見られる案件だけ
				projects := in.Projects
				if fromAllocation {
					projects = nil
				}
				if err := projectOpen(ctx, tx, *in.ProjectID, projects); err != nil {
					return err
				}
			}
			qty = -qty
		}
		now := timeutil.NowString()
		res, err := tx.ExecContext(ctx, `
            INSERT INTO stock_move (item_id, moved_on, kind, quantity_milli, unit_cost, amount, project_id, allocation_id, note, created_at, created_by)
            VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			it.ID, in.MovedOn, in.Kind, qty, unitCost, AmountOf(qty, unitCost), nz(in.ProjectID), nz(allocID),
			strings.TrimSpace(in.Note), now, actor.UserID)
		if err != nil {
			return translateDBError(err)
		}
		if id, err = res.LastInsertId(); err != nil {
			return err
		}
		if err := saveRequestKey(ctx, tx, in.RequestKey, "stock_move", id, actor.UserID); err != nil {
			return err
		}
		return audit.Write(ctx, tx, actor.Entry(audit.ActionCreate, "stock_move", id,
			fmt.Sprintf("%s「%s」%s%s（%s）", kindLabels[in.Kind], it.Name, formatQty(in.QuantityMilli), it.Unit, in.MovedOn), nil))
	})
	return id, err
}

// CancelMove は増減を取り消す（逆の記録を足す）。棚卸の調整と取消の記録は取り消せない。
func (s *Service) CancelMove(ctx context.Context, moveID int64, reason string, actor biz.Actor) (int64, error) {
	r := strings.TrimSpace(reason)
	if r == "" {
		return 0, biz.InvalidField("reason", "取り消す理由を入力してください。")
	}
	var id int64
	err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		m, err := scanMove(tx.QueryRowContext(ctx, `SELECT `+moveColumns+moveFrom+` WHERE m.id = ?`, moveID))
		if errors.Is(err, sql.ErrNoRows) {
			return store.ErrNotFound
		}
		if err != nil {
			return err
		}
		if m.Kind == "cancel" || m.Kind == "adjust" {
			return biz.State(CodeInvalidState, "取消・棚卸の調整の記録は取り消せません。", "棚卸の差は、もう一度調整を申請してください。")
		}
		if m.Cancelled {
			return biz.State(CodeAlreadyCancelled, "この記録は、すでに取り消されています。", "画面を再読み込みしてください。")
		}
		if m.AllocationID != nil && m.QuantityMilli < 0 {
			// 引当から使った分を引当に戻す
			if _, err := tx.ExecContext(ctx, `
                UPDATE stock_allocation SET used_milli = used_milli - ?, status = CASE WHEN status = 'done' THEN 'active' ELSE status END,
                    updated_at = ?, version = version + 1
                WHERE id = ?`, -m.QuantityMilli, timeutil.NowString(), *m.AllocationID); err != nil {
				return err
			}
		}
		now := timeutil.NowString()
		res, err := tx.ExecContext(ctx, `
            INSERT INTO stock_move (item_id, moved_on, kind, quantity_milli, unit_cost, amount, project_id, allocation_id, reverses_id, note, created_at, created_by)
            VALUES (?, ?, 'cancel', ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			m.ItemID, today(), -m.QuantityMilli, m.UnitCost, m.Amount, nz(m.ProjectID), nz(m.AllocationID), m.ID,
			"取消: "+r, now, actor.UserID)
		if err != nil {
			err = translateDBError(err)
			if biz.IsCode(err, CodeInsufficientStock) {
				return biz.State(CodeInsufficientStock, "この入庫を取り消すと、在庫の数量がマイナスになります。", "先に、出庫・使用の記録を確かめてください。")
			}
			return err
		}
		if id, err = res.LastInsertId(); err != nil {
			return err
		}
		return audit.Write(ctx, tx, actor.Entry(audit.ActionUpdate, "stock_move", m.ID,
			fmt.Sprintf("%s「%s」%s%s を取り消しました", m.KindLabel, m.ItemName, formatQty(abs(m.QuantityMilli)), m.Unit),
			map[string]any{"reason": r, "reverse_id": id}))
	})
	return id, err
}

func abs(v int64) int64 {
	if v < 0 {
		return -v
	}
	return v
}

// formatQty は 1000 = 1 の数量を「1.5」の形にする。
func formatQty(milli int64) string {
	sign := ""
	if milli < 0 {
		sign, milli = "-", -milli
	}
	whole, frac := milli/1000, milli%1000
	if frac == 0 {
		return fmt.Sprintf("%s%d", sign, whole)
	}
	s := strings.TrimRight(fmt.Sprintf("%03d", frac), "0")
	return fmt.Sprintf("%s%d.%s", sign, whole, s)
}

// ---------------------------------------------------------------------------
// 引当
// ---------------------------------------------------------------------------

// Allocation は引当 1 件。
type Allocation struct {
	ID            int64  `json:"id"`
	ItemID        int64  `json:"item_id"`
	ItemCode      string `json:"item_code"`
	ItemName      string `json:"item_name"`
	Unit          string `json:"unit"`
	OrderLineID   *int64 `json:"order_line_id"`
	OrderID       *int64 `json:"order_id"`
	OrderNo       string `json:"order_no"`
	OrderLineName string `json:"order_line_name"`
	// OrderHidden は、見る人がその受注を見てよくないため order_id・order_no を空にしたこと（明細の品名は残す）
	OrderHidden bool   `json:"order_hidden"`
	ProjectID   *int64 `json:"project_id"`
	ProjectNo   string `json:"project_no"`
	ProjectName string `json:"project_name"`
	// ProjectHidden は、見る人がその案件を見てよくないため、案件の番号・名前・ID を空にしたこと
	ProjectHidden  bool   `json:"project_hidden"`
	QuantityMilli  int64  `json:"quantity_milli"`
	UsedMilli      int64  `json:"used_milli"`
	RemainingMilli int64  `json:"remaining_milli"`
	Status         string `json:"status"`
	StatusLabel    string `json:"status_label"`
	Note           string `json:"note"`
	CreatedAt      string `json:"created_at"`
}

// AllocationInput は引当の入力。受注の明細か案件のどちらか（または両方）を指定する。
type AllocationInput struct {
	ItemID        int64
	OrderLineID   *int64
	ProjectID     *int64
	QuantityMilli int64
	Note          string
	RequestKey    string
	// Items・Projects・Orders は、指定できる品目・案件・受注（の明細）の範囲（在庫・案件・受注を見る権限の範囲）。
	// 範囲の外は、無いものと同じ誤り。nil なら限らない（業務の内部処理・テスト用）
	Items    *opsscope.Access
	Projects *opsscope.Access
	Orders   *salesscope.Access
}

// AllocationFilter は引当の一覧の条件。
type AllocationFilter struct {
	ItemID     int64
	ProjectID  int64
	OrderID    int64
	ActiveOnly bool
	// Sort は並べ替えの指定（AllocationSort の項目。ゼロ値はいつもの並び順）
	Sort SortSpec
	// Access は、品目の範囲（在庫を見る権限の範囲）。nil なら限らない（業務の内部処理・テスト用）
	Access *opsscope.Access
}

// Allocations は引当を返す（削除した品目の引当は出さない）。
func (s *Service) Allocations(ctx context.Context, f AllocationFilter) ([]Allocation, error) {
	where := []string{"i.deleted_at IS NULL"}
	var args []any
	where, args = scopeCond(f.Access, where, args)
	if f.ItemID > 0 {
		where = append(where, "a.item_id = ?")
		args = append(args, f.ItemID)
	}
	// ProjectID・OrderID が負なら、どの引当にも当てはまらない（見られない案件・受注で絞ったとき）
	if f.ProjectID != 0 {
		where = append(where, "a.project_id = ?")
		args = append(args, f.ProjectID)
	}
	if f.OrderID != 0 {
		where = append(where, "ol.order_id = ?")
		args = append(args, f.OrderID)
	}
	if f.ActiveOnly {
		where = append(where, "a.status = 'active'")
	}
	rows, err := s.db.Read().QueryContext(ctx, `
        SELECT a.id, a.item_id, i.code, i.name, i.unit, a.order_line_id, ol.order_id, COALESCE(o.order_no, ''), COALESCE(ol.item_name, ''),
               a.project_id, COALESCE(p.project_no, ''), COALESCE(p.name, ''), a.quantity_milli, a.used_milli, a.status, a.note, a.created_at
        FROM stock_allocation a
        JOIN item i ON i.id = a.item_id
        LEFT JOIN order_line ol ON ol.id = a.order_line_id
        LEFT JOIN sales_order o ON o.id = ol.order_id
        LEFT JOIN project p ON p.id = a.project_id
        WHERE `+strings.Join(where, " AND ")+`
        ORDER BY `+AllocationSort.OrderBy(f.Sort)+` LIMIT 1000`, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []Allocation{}
	for rows.Next() {
		var a Allocation
		var line, order, project sql.NullInt64
		if err := rows.Scan(&a.ID, &a.ItemID, &a.ItemCode, &a.ItemName, &a.Unit, &line, &order, &a.OrderNo, &a.OrderLineName,
			&project, &a.ProjectNo, &a.ProjectName, &a.QuantityMilli, &a.UsedMilli, &a.Status, &a.Note, &a.CreatedAt); err != nil {
			return nil, err
		}
		a.OrderLineID, a.OrderID, a.ProjectID = nullID(line), nullID(order), nullID(project)
		a.RemainingMilli = a.QuantityMilli - a.UsedMilli
		if a.Status != "active" {
			a.RemainingMilli = 0
		}
		a.StatusLabel = allocationStatusLabels[a.Status]
		out = append(out, a)
	}
	return out, rows.Err()
}

// Allocate は受注の明細・案件のために在庫を引当てる（手元の数量から、ほかの引当の残りを除いた数量まで）。
func (s *Service) Allocate(ctx context.Context, in AllocationInput, actor biz.Actor) (int64, error) {
	if in.QuantityMilli <= 0 {
		return 0, biz.InvalidField("quantity", "数量は 0 より大きい値で入力してください。")
	}
	if (in.OrderLineID == nil || *in.OrderLineID == 0) && (in.ProjectID == nil || *in.ProjectID == 0) {
		return 0, biz.InvalidField("project_id", "どの受注・案件のための引当かを選んでください。")
	}
	var id int64
	err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		if rid, found, err := lookupRequestKey(ctx, tx, in.RequestKey, "stock_allocation", actor.UserID); err != nil {
			return err
		} else if found {
			id = rid
			return nil
		}
		it, err := getItemIn(ctx, tx, in.ItemID, in.Items)
		if err != nil {
			return err
		}
		// 受注から作った案件を引当先に写したとき（選んでいない案件）は、見られるかを確かめない（受注を見られる人の操作のため）
		projects := in.Projects
		if in.OrderLineID != nil && *in.OrderLineID != 0 {
			var status string
			query := `SELECT o.status FROM order_line ol JOIN sales_order o ON o.id = ol.order_id WHERE ol.id = ? AND o.deleted_at IS NULL`
			args := []any{*in.OrderLineID}
			if in.Orders != nil {
				c, ca := in.Orders.Clause(salesscope.Order, "o")
				query += " AND " + c
				args = append(args, ca...)
			}
			err := tx.QueryRowContext(ctx, query, args...).Scan(&status)
			if errors.Is(err, sql.ErrNoRows) {
				return biz.InvalidField("order_line_id", "受注の明細が見つかりません。選び直してください。")
			}
			if err != nil {
				return err
			}
			if status == "cancelled" {
				return biz.State(CodeInvalidState, "取り消した受注には引当てられません。", "受注の状態を確かめてください。")
			}
			// 受注から作った案件があれば、案件にもひも付ける（使ったときに原価へ入るように）
			if in.ProjectID == nil || *in.ProjectID == 0 {
				var pid int64
				if err := tx.QueryRowContext(ctx, `
                    SELECT p.id FROM project p JOIN order_line ol ON ol.order_id = p.source_order_id
                    WHERE ol.id = ? AND p.deleted_at IS NULL`, *in.OrderLineID).Scan(&pid); err == nil {
					in.ProjectID = &pid
					projects = nil
				}
			}
		}
		if in.ProjectID != nil && *in.ProjectID != 0 {
			if err := projectOpen(ctx, tx, *in.ProjectID, projects); err != nil {
				return err
			}
		}
		if it.AvailableMilli < in.QuantityMilli {
			return biz.State(CodeOverAllocation,
				fmt.Sprintf("引当てられる数量が足りません（手元 %s%s のうち、引当済み %s%s を除くと %s%s）。",
					formatQty(it.OnHandMilli), it.Unit, formatQty(it.AllocatedMilli), it.Unit, formatQty(it.AvailableMilli), it.Unit),
				"数量を減らすか、先に入庫を登録してください。")
		}
		now := timeutil.NowString()
		res, err := tx.ExecContext(ctx, `
            INSERT INTO stock_allocation (item_id, order_line_id, project_id, quantity_milli, note, created_at, created_by, updated_at)
            VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			it.ID, nz(in.OrderLineID), nz(in.ProjectID), in.QuantityMilli, strings.TrimSpace(in.Note), now, actor.UserID, now)
		if err != nil {
			return translateDBError(err)
		}
		if id, err = res.LastInsertId(); err != nil {
			return err
		}
		if err := saveRequestKey(ctx, tx, in.RequestKey, "stock_allocation", id, actor.UserID); err != nil {
			return err
		}
		return audit.Write(ctx, tx, actor.Entry(audit.ActionCreate, "stock_allocation", id,
			fmt.Sprintf("「%s」を %s%s 引当てました", it.Name, formatQty(in.QuantityMilli), it.Unit), nil))
	})
	return id, err
}

// ReleaseAllocation は引当を解除する（使っていない残りを、ほかで使えるようにする）。
func (s *Service) ReleaseAllocation(ctx context.Context, id int64, actor biz.Actor) error {
	return s.db.Tx(ctx, func(tx *sql.Tx) error {
		var status string
		err := tx.QueryRowContext(ctx, `SELECT status FROM stock_allocation WHERE id = ?`, id).Scan(&status)
		if errors.Is(err, sql.ErrNoRows) {
			return store.ErrNotFound
		}
		if err != nil {
			return err
		}
		if status != "active" {
			return biz.State(CodeInvalidState, "この引当は、すでに解除されているか使い終わっています。", "画面を再読み込みしてください。")
		}
		now := timeutil.NowString()
		if _, err := tx.ExecContext(ctx, `UPDATE stock_allocation SET status = 'released', released_at = ?, released_by = ?, updated_at = ?, version = version + 1 WHERE id = ?`,
			now, actor.UserID, now, id); err != nil {
			return err
		}
		return audit.Write(ctx, tx, actor.Entry(audit.ActionUpdate, "stock_allocation", id, "引当を解除しました", nil))
	})
}

// ---------------------------------------------------------------------------
// 棚卸の調整（承認）
// ---------------------------------------------------------------------------

// Adjustment は棚卸の調整 1 件。
type Adjustment struct {
	ID           int64  `json:"id"`
	ItemID       int64  `json:"item_id"`
	ItemName     string `json:"item_name"`
	Unit         string `json:"unit"`
	CountedMilli int64  `json:"counted_milli"`
	SystemMilli  int64  `json:"system_milli"`
	CountedOn    string `json:"counted_on"`
	Reason       string `json:"reason"`
	Status       string `json:"status"`
	StatusLabel  string `json:"status_label"`
	RequestedBy  string `json:"requested_by"`
	CreatedAt    string `json:"created_at"`
	DecidedAt    string `json:"decided_at"`
}

// AdjustmentInput は棚卸の調整の入力。
type AdjustmentInput struct {
	ItemID       int64
	CountedMilli int64
	CountedOn    string
	Reason       string
	RequestKey   string
	// Items は、指定できる品目の範囲（在庫を見る権限の範囲）。範囲の外は、無い品目と同じ誤り。nil なら限らない
	Items *opsscope.Access
}

// Adjustments は棚卸の調整の一覧（新しい順。削除した品目の調整は出さない）。
func (s *Service) Adjustments(ctx context.Context, itemID int64) ([]Adjustment, error) {
	return s.ListAdjustments(ctx, AdjustmentFilter{ItemID: itemID})
}

// AdjustmentFilter は棚卸の調整の一覧の条件。
type AdjustmentFilter struct {
	// ItemID は 0 ならすべての品目
	ItemID int64
	// Sort は並べ替えの指定（AdjustmentSort の項目。ゼロ値はいつもの並び順＝新しい順）
	Sort SortSpec
	// Access は、品目の範囲（在庫を見る権限の範囲）。nil なら限らない（業務の内部処理・テスト用）
	Access *opsscope.Access
}

// ListAdjustments は棚卸の調整の一覧を、指定の並べ替えで返す（削除した品目の調整は出さない。200 件まで）。
func (s *Service) ListAdjustments(ctx context.Context, f AdjustmentFilter) ([]Adjustment, error) {
	where := "a.status <> 'draft' AND i.deleted_at IS NULL"
	var args []any
	if f.Access != nil {
		c, ca := f.Access.Clause(opsscope.Item, "i")
		where += " AND " + c
		args = append(args, ca...)
	}
	if f.ItemID > 0 {
		where += " AND a.item_id = ?"
		args = append(args, f.ItemID)
	}
	rows, err := s.db.Read().QueryContext(ctx, `
        SELECT a.id, a.item_id, i.name, i.unit, a.counted_milli, a.system_milli, a.counted_on, a.reason, a.status,
               COALESCE(u.display_name, ''), a.created_at, COALESCE(a.decided_at, '')
        FROM stock_adjustment a JOIN item i ON i.id = a.item_id LEFT JOIN app_user u ON u.id = a.requested_by
        WHERE `+where+` ORDER BY `+AdjustmentSort.OrderBy(f.Sort)+` LIMIT 200`, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []Adjustment{}
	for rows.Next() {
		var a Adjustment
		if err := rows.Scan(&a.ID, &a.ItemID, &a.ItemName, &a.Unit, &a.CountedMilli, &a.SystemMilli, &a.CountedOn, &a.Reason, &a.Status,
			&a.RequestedBy, &a.CreatedAt, &a.DecidedAt); err != nil {
			return nil, err
		}
		a.StatusLabel = adjustmentStatusLabels[a.Status]
		out = append(out, a)
	}
	return out, rows.Err()
}

// RequestAdjustment は棚卸の差の調整を申請する。承認を使わない設定ならその場で反映する。
func (s *Service) RequestAdjustment(ctx context.Context, in AdjustmentInput, actor biz.Actor) (int64, bool, error) {
	errs := map[string]string{}
	if in.CountedMilli < 0 {
		errs["counted"] = "数えた数量は 0 以上で入力してください。"
	}
	if in.CountedOn == "" {
		in.CountedOn = today()
	}
	if !isDate(in.CountedOn) {
		errs["counted_on"] = "棚卸の日付を選んでください。"
	}
	reason := strings.TrimSpace(in.Reason)
	if reason == "" {
		errs["reason"] = "差が出た理由を入力してください（例: 破損・数え間違い）。"
	}
	if len(errs) > 0 {
		return 0, false, biz.Invalid(errs)
	}
	required := false
	if s.approval != nil {
		ok, err := s.approval.IsRequired(ctx, TargetAdjust)
		required = err == nil && ok
	}
	var id int64
	var title string
	err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		if rid, found, err := lookupRequestKey(ctx, tx, in.RequestKey, "stock_adjustment", actor.UserID); err != nil {
			return err
		} else if found {
			id = rid
			return nil
		}
		it, err := getItemIn(ctx, tx, in.ItemID, in.Items)
		if err != nil {
			return err
		}
		// 同じ品目に、承認を待っている（申請中の）棚卸の調整があるあいだは、次の調整を受け付けない
		// （どちらも申請したときの帳簿との差で反映するため、2 つとも承認されると差が二重に反映される。全体の同時操作の試験で発見）
		var open int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM stock_adjustment WHERE item_id = ? AND status IN ('draft', 'pending')`, it.ID).Scan(&open); err != nil {
			return err
		}
		if open > 0 {
			return biz.State(CodeInvalidState, "この品目には、承認を待っている棚卸の調整があります。",
				"その調整の承認・差し戻しが済んでから、もう一度数えて申請してください（差を二重に反映しないため）。")
		}
		if it.OnHandMilli == in.CountedMilli {
			return biz.State(CodeInvalidState, "帳簿の数量と数えた数量が同じため、調整はいりません。", "")
		}
		res, err := tx.ExecContext(ctx, `
            INSERT INTO stock_adjustment (item_id, counted_milli, system_milli, counted_on, reason, status, requested_by, created_at)
            VALUES (?, ?, ?, ?, ?, 'draft', ?, ?)`, it.ID, in.CountedMilli, it.OnHandMilli, in.CountedOn, reason, actor.UserID, timeutil.NowString())
		if err != nil {
			return err
		}
		if id, err = res.LastInsertId(); err != nil {
			return err
		}
		title = fmt.Sprintf("在庫の調整「%s」帳簿 %s%s → 実数 %s%s", it.Name, formatQty(it.OnHandMilli), it.Unit, formatQty(in.CountedMilli), it.Unit)
		if !required {
			if err := applyAdjustment(ctx, tx, id, actor.UserID); err != nil {
				return err
			}
			if err := audit.Write(ctx, tx, actor.Entry(audit.ActionCreate, "stock_adjustment", id, title+"（承認を使わない設定）", map[string]any{"reason": reason})); err != nil {
				return err
			}
		}
		return saveRequestKey(ctx, tx, in.RequestKey, "stock_adjustment", id, actor.UserID)
	})
	if err != nil || !required || title == "" {
		return id, !required, err
	}
	if _, err := s.approval.Submit(ctx, approval.SubmitInput{
		TargetType: TargetAdjust, TargetID: id, Title: title, RequesterUserID: actor.UserID, Comment: reason,
		IP: actor.IP, UserAgent: actor.UserAgent, RequestID: actor.RequestID,
	}); err != nil {
		_ = s.db.Tx(ctx, func(tx *sql.Tx) error {
			if _, err := tx.ExecContext(ctx, `DELETE FROM stock_adjustment WHERE id = ? AND status = 'draft'`, id); err != nil {
				return err
			}
			if in.RequestKey != "" {
				_, err := tx.ExecContext(ctx, `DELETE FROM request_key WHERE key = ?`, in.RequestKey)
				return err
			}
			return nil
		})
		return 0, false, err
	}
	return id, false, nil
}

// applyAdjustment は調整を反映する。
//
// 反映するのは「数えた数量 − 申請したときの帳簿の数量」の差だけ。数えた後（承認を待つあいだ）の入出庫は
// 実際に起きたことなので、そのまま生かす（反映する時点の帳簿に合わせて上書きすると、その間の入出庫が消える）。
func applyAdjustment(ctx context.Context, tx *sql.Tx, id, actorUserID int64) error {
	var itemID, counted, system int64
	var status string
	if err := tx.QueryRowContext(ctx, `SELECT item_id, counted_milli, system_milli, status FROM stock_adjustment WHERE id = ?`, id).
		Scan(&itemID, &counted, &system, &status); err != nil {
		return err
	}
	if status != "draft" && status != "pending" {
		return biz.State(CodeInvalidState, "この調整は、すでに処理されています。", "画面を再読み込みしてください。")
	}
	it, err := getItem(ctx, tx, itemID)
	if err != nil {
		return err
	}
	now := timeutil.NowString()
	var moveID any
	if diff := counted - system; diff != 0 {
		res, err := tx.ExecContext(ctx, `
            INSERT INTO stock_move (item_id, moved_on, kind, quantity_milli, unit_cost, amount, adjustment_id, note, created_at, created_by)
            VALUES (?, ?, 'adjust', ?, ?, ?, ?, '棚卸の調整', ?, ?)`, it.ID, today(), diff, it.UnitCost, AmountOf(diff, it.UnitCost), id, now, actorUserID)
		if err != nil {
			return translateDBError(err)
		}
		mid, _ := res.LastInsertId()
		moveID = mid
	}
	_, err = tx.ExecContext(ctx, `UPDATE stock_adjustment SET status = 'applied', decided_at = ?, move_id = ?, version = version + 1 WHERE id = ?`, now, moveID, id)
	return err
}

func registerHooks() {
	decide := func(status string) func(ctx context.Context, tx *sql.Tx, req *approval.Request) error {
		return func(ctx context.Context, tx *sql.Tx, req *approval.Request) error {
			_, err := tx.ExecContext(ctx, `UPDATE stock_adjustment SET status = ?, decided_at = ?, version = version + 1 WHERE id = ? AND status IN ('draft', 'pending')`,
				status, timeutil.NowString(), req.TargetID)
			return err
		}
	}
	approval.RegisterHook(TargetAdjust, approval.Hook{
		OnSubmitted: func(ctx context.Context, tx *sql.Tx, req *approval.Request) error {
			res, err := tx.ExecContext(ctx, `UPDATE stock_adjustment SET status = 'pending', version = version + 1 WHERE id = ? AND status = 'draft'`, req.TargetID)
			if err != nil {
				return err
			}
			if n, _ := res.RowsAffected(); n == 0 {
				return biz.State(CodeInvalidState, "この調整は、もう申請できません。", "在庫の画面から申請し直してください。")
			}
			return nil
		},
		OnApproved: func(ctx context.Context, tx *sql.Tx, req *approval.Request) error {
			if err := applyAdjustment(ctx, tx, req.TargetID, req.RequesterUserID); err != nil {
				return err
			}
			uid, tid := req.RequesterUserID, req.TargetID
			return audit.Write(ctx, tx, audit.Entry{ActorUserID: &uid, Action: audit.ActionUpdate, TargetType: "stock_adjustment", TargetID: &tid,
				Summary: "承認が完了したため在庫を調整しました（" + req.Title + "）"})
		},
		OnReturned:  decide("returned"),
		OnRejected:  decide("rejected"),
		OnWithdrawn: decide("withdrawn"),
	})
}
