// Package shortcut は、ホーム画面に置く「よく使う画面」のショートカット（利用者ごと）を扱う（open-issues P1-8）。
//
//   - 置ける画面は、この一覧（Catalog）に決めてある（行き先・必要な権限・使っている必要のある機能）。一覧に無い画面は置けない
//   - 1 人 12 個まで。並び順は利用者が決めた順のまま
//   - 機能を止めた・権限が外れたなどで開けなくなった画面は、ホームに出さない（記録は消さない。戻れば、また出る）
//   - 新しく置けるのは、いま開ける画面だけ（すでに置いてある画面は、開けなくなっていても置いたままにできる）
//
// ここでの出し分けは画面の補助で、それぞれの画面の API が権限・機能をサーバーで確かめる。
package shortcut

import (
	"context"
	"database/sql"
	"fmt"

	"gyomu/app/internal/audit"
	"gyomu/app/internal/biz"
	"gyomu/app/internal/modules"
	"gyomu/app/internal/rbac"
	"gyomu/app/internal/store"
	"gyomu/app/internal/timeutil"
)

// MaxPinned は 1 人がホームに置ける画面の数。
const MaxPinned = 12

// TargetType は操作履歴の対象の種類。
const TargetType = "home_shortcut"

// Screen はホームに置ける画面。
type Screen struct {
	Key   string `json:"key"`
	Label string `json:"label"`
	Path  string `json:"path"`
	Icon  string `json:"icon"`
	Group string `json:"group"`
	// Permission は開くのに必要な権限、Module は使っている必要のある機能（空なら不要）
	Permission string `json:"-"`
	// OrPermissions は、Permission の代わりに持っていればよい権限（どれか 1 つ。画面のメニューの「どれか 1 つ」と同じ）
	OrPermissions []string `json:"-"`
	Module        string   `json:"-"`
	// WideScope は、権限の範囲が「自分のみ」より広い人だけが開ける画面（部署・全社の一覧）。
	// 持っている権限（Permission・OrPermissions）のどれかの範囲が「自分のみ」より広ければ開ける
	WideScope bool `json:"-"`
}

const (
	groupHome   = "申請・お知らせ"
	groupSales  = "販売"
	groupPeople = "勤怠・休暇"
	groupPlan   = "予定・掲示板"
	groupOps    = "ものづくり・管理"
	groupLib    = "資料・リンク"
	groupOrg    = "組織"
	// groupSettings は、上部メニューの「設定」の「会社の設定」へ移した画面
	groupSettings = "設定"
	groupAdmin    = "管理"
)

// Catalog はホームに置ける画面の一覧（メニューと同じ行き先・同じ権限と機能）。並びは選ぶ画面の並び。
var Catalog = []Screen{
	{Key: "approvals", Label: "申請・承認", Path: "/approvals", Icon: "📝", Group: groupHome, Permission: rbac.PermApprovalRead},
	{Key: "notifications", Label: "お知らせ", Path: "/notifications", Icon: "🔔", Group: groupHome, Permission: rbac.PermNotificationRead},

	{Key: "customers", Label: "お客様", Path: "/customers", Icon: "🤝", Group: groupSales, Permission: rbac.PermCustomerRead, Module: modules.Customer},
	{Key: "quotes", Label: "見積", Path: "/quotes", Icon: "📄", Group: groupSales, Permission: rbac.PermQuoteRead, Module: modules.Quote},
	{Key: "quote_new", Label: "見積を作る", Path: "/quotes/new", Icon: "✏️", Group: groupSales, Permission: rbac.PermQuoteCreate, Module: modules.Quote},
	{Key: "orders", Label: "受注", Path: "/orders", Icon: "📦", Group: groupSales, Permission: rbac.PermOrderRead, Module: modules.Order},
	{Key: "deliveries", Label: "納品", Path: "/deliveries", Icon: "🚚", Group: groupSales, Permission: rbac.PermDeliveryRead, Module: modules.Delivery},
	{Key: "invoices", Label: "請求書", Path: "/invoices", Icon: "🧾", Group: groupSales, Permission: rbac.PermInvoiceRead, Module: modules.Invoice},
	{Key: "invoice_new", Label: "請求書を作る", Path: "/invoices/new", Icon: "🖊️", Group: groupSales, Permission: rbac.PermInvoiceCreate, Module: modules.Invoice},
	{Key: "payments", Label: "入金", Path: "/payments", Icon: "💴", Group: groupSales, Permission: rbac.PermPaymentRead, Module: modules.Invoice},
	{Key: "payment_new", Label: "入金を登録する", Path: "/payments/new", Icon: "💰", Group: groupSales, Permission: rbac.PermPaymentCreate, Module: modules.Invoice},
	{Key: "sales_report", Label: "売上集計", Path: "/sales/report", Icon: "📊", Group: groupSales, Permission: rbac.PermSalesReport, Module: modules.Sales},
	// 確定した帳票を取引先へ送る（社内メールとは別）
	{Key: "outbound", Label: "帳票の社外送信", Path: "/outbound", Icon: "📤", Group: groupSales, Permission: rbac.PermOutboundSend},

	{Key: "attendance", Label: "勤怠（打刻）", Path: "/attendance", Icon: "🕘", Group: groupPeople, Permission: rbac.PermAttendanceRead, Module: modules.Attendance},
	{Key: "attendance_team", Label: "勤怠の一覧", Path: "/attendance/team", Icon: "📋", Group: groupPeople, Permission: rbac.PermAttendanceRead, Module: modules.Attendance, WideScope: true},
	{Key: "attendance_close", Label: "月の締め", Path: "/attendance/close", Icon: "🗓️", Group: groupPeople, Permission: rbac.PermAttendanceClose, Module: modules.Attendance},
	{Key: "leave", Label: "休暇", Path: "/leave", Icon: "🌴", Group: groupPeople, Permission: rbac.PermLeaveRead, Module: modules.Leave},
	// 休暇の管理は、付与する人と、休暇を見られる範囲が自分より広い承認者（見るだけの表示）が開ける（画面のメニューと同じ）
	{Key: "leave_admin", Label: "休暇の管理", Path: "/leave/admin", Icon: "🗂️", Group: groupPeople, Permission: rbac.PermLeaveManage,
		OrPermissions: []string{rbac.PermLeaveRead}, Module: modules.Leave, WideScope: true},
	{Key: "attendance_settings", Label: "勤怠の設定", Path: "/attendance/settings", Icon: "⚙️", Group: groupPeople, Permission: rbac.PermAttendanceSetting, Module: modules.Attendance},

	{Key: "schedule", Label: "予定", Path: "/schedule", Icon: "📅", Group: groupPlan, Permission: rbac.PermScheduleRead, Module: modules.Schedule},
	{Key: "rooms", Label: "会議室", Path: "/rooms", Icon: "🚪", Group: groupPlan, Permission: rbac.PermScheduleRead, Module: modules.Room},
	{Key: "board", Label: "掲示板", Path: "/board", Icon: "📌", Group: groupPlan, Permission: rbac.PermBoardRead, Module: modules.Board},

	{Key: "projects", Label: "案件", Path: "/projects", Icon: "🏗️", Group: groupOps, Permission: rbac.PermProjectRead, Module: modules.Project},
	{Key: "process", Label: "作業工程表", Path: "/process", Icon: "📐", Group: groupOps, Permission: rbac.PermTaskRead, Module: modules.Process},
	{Key: "work_logs", Label: "作業時間の記録", Path: "/work-logs", Icon: "⏱️", Group: groupOps, Permission: rbac.PermWorkLog, Module: modules.Cost},
	{Key: "inventory", Label: "在庫", Path: "/inventory", Icon: "📦", Group: groupOps, Permission: rbac.PermItemRead, Module: modules.Inventory},
	{Key: "inventory_adjustments", Label: "棚卸の調整", Path: "/inventory/adjustments", Icon: "🔢", Group: groupOps, Permission: rbac.PermItemRead, Module: modules.Inventory},
	{Key: "cost", Label: "原価・粗利", Path: "/cost", Icon: "💹", Group: groupOps, Permission: rbac.PermCostRead, Module: modules.Cost},
	{Key: "expenses", Label: "経費", Path: "/expenses", Icon: "🧾", Group: groupOps, Permission: rbac.PermExpenseRead, Module: modules.Expense},
	{Key: "expense_new", Label: "経費を申請する", Path: "/expenses/new", Icon: "✍️", Group: groupOps, Permission: rbac.PermExpenseCreate, Module: modules.Expense},
	{Key: "expense_summary", Label: "経費の月ごとの集計", Path: "/expenses/summary", Icon: "📈", Group: groupOps, Permission: rbac.PermExpenseRead, Module: modules.Expense},
	{Key: "equipment", Label: "備品", Path: "/equipment", Icon: "🧰", Group: groupOps, Permission: rbac.PermEquipmentRead, Module: modules.Equipment},
	{Key: "vehicles", Label: "車両", Path: "/vehicles", Icon: "🚗", Group: groupOps, Permission: rbac.PermVehicleRead, Module: modules.Vehicle},
	{Key: "claims", Label: "クレーム", Path: "/claims", Icon: "📣", Group: groupOps, Permission: rbac.PermClaimRead, Module: modules.Claim},
	{Key: "claim_new", Label: "クレームを受け付ける", Path: "/claims/new", Icon: "☎️", Group: groupOps, Permission: rbac.PermClaimCreate, Module: modules.Claim},
	{Key: "deadlines", Label: "期限通知", Path: "/deadlines", Icon: "⏰", Group: groupOps, Permission: rbac.PermDeadlineRead, Module: modules.Deadline},

	{Key: "documents", Label: "共有資料", Path: "/documents", Icon: "📚", Group: groupLib, Permission: rbac.PermDocumentRead, Module: modules.Documents},
	{Key: "links", Label: "リンク", Path: "/links", Icon: "🔗", Group: groupLib, Permission: rbac.PermLinkRead, Module: modules.Links},

	{Key: "employees", Label: "社員名簿", Path: "/employees", Icon: "👥", Group: groupOrg, Permission: rbac.PermEmployeeRead, Module: modules.Employee},
	{Key: "departments", Label: "部署", Path: "/departments", Icon: "🏢", Group: groupOrg, Permission: rbac.PermDepartmentRead},

	{Key: "settings_users", Label: "ユーザー", Path: "/settings/users", Icon: "🔑", Group: groupAdmin, Permission: rbac.PermUserRead},
	{Key: "settings_audit", Label: "操作履歴", Path: "/settings/audit", Icon: "📜", Group: groupAdmin, Permission: rbac.PermAuditRead},
	{Key: "settings_company", Label: "会社情報", Path: "/settings/company", Icon: "🏛️", Group: groupSettings, Permission: rbac.PermCompanyRead},
	{Key: "settings_roles", Label: "役割と権限", Path: "/settings/roles", Icon: "🛡️", Group: groupSettings, Permission: rbac.PermRoleRead},
	{Key: "settings_approval", Label: "承認設定", Path: "/settings/approval", Icon: "✅", Group: groupSettings, Permission: rbac.PermApprovalRouteRead},
	{Key: "settings_notifications", Label: "お知らせの宛先", Path: "/settings/notifications", Icon: "📮", Group: groupSettings, Permission: rbac.PermNotificationRuleManage},
	{Key: "settings_modules", Label: "使う機能の選択", Path: "/settings/modules", Icon: "🧩", Group: groupSettings, Permission: rbac.PermModuleRead},
	{Key: "settings_network", Label: "接続設定", Path: "/settings/network", Icon: "🌐", Group: groupSettings, Permission: rbac.PermNetworkRead},
	{Key: "settings_backup", Label: "バックアップ", Path: "/settings/backup", Icon: "💾", Group: groupSettings, Permission: rbac.PermBackupRead},
}

var byKey = func() map[string]Screen {
	m := make(map[string]Screen, len(Catalog))
	for _, sc := range Catalog {
		m[sc.Key] = sc
	}
	return m
}()

// Lookup は鍵から画面を引く。
func Lookup(key string) (Screen, bool) {
	sc, ok := byKey[key]
	return sc, ok
}

// Reason は、その人がいまその画面を開けない理由を返す（開けるなら空）。
func Reason(p *rbac.Principal, enabled map[string]bool, sc Screen) string {
	if sc.Module != "" && !enabled[sc.Module] {
		return fmt.Sprintf("「%s」を使う設定になっていないため、いまは開けません。", modules.Name(sc.Module))
	}
	if sc.Permission != "" {
		if p == nil {
			return "開く権限がないため、いまは開けません。"
		}
		held, wide := false, false
		for _, perm := range append([]string{sc.Permission}, sc.OrPermissions...) {
			if scope, ok := p.Can(perm); ok {
				held = true
				if scope != rbac.ScopeSelf {
					wide = true
				}
			}
		}
		if !held || (sc.WideScope && !wide) {
			return "開く権限がないため、いまは開けません。"
		}
	}
	return ""
}

// Item はホームに置いてある画面（いま開けるか・開けない理由つき）。
type Item struct {
	Screen
	Available bool   `json:"available"`
	Reason    string `json:"reason,omitempty"`
}

// Choice は、いま開けるので置ける画面（置いてあるか）。
type Choice struct {
	Screen
	Pinned bool `json:"pinned"`
}

// View は画面に返す内容。
type View struct {
	// Items は置いてある画面のうち、いま開けるもの（置いた順）。
	// 開けない画面（権限を外された・会社で使わなくなった）は、名前も送らない（Hidden に数だけ入れる）
	Items []Item `json:"items"`
	// Hidden は、置いてあるが、いまは開けないため出していない画面の数（開けるようになると、また出る）
	Hidden int `json:"hidden"`
	// Catalog は、いま開けるので置ける画面（一覧の順）
	Catalog []Choice `json:"catalog"`
	Max     int      `json:"max"`
}

// BuildView は、置いてある画面の鍵（置いた順）から画面に返す内容を作る。一覧から無くなった鍵は出さない。
func BuildView(keys []string, p *rbac.Principal, enabled map[string]bool) View {
	v := View{Items: []Item{}, Catalog: []Choice{}, Max: MaxPinned}
	pinned := map[string]bool{}
	for _, k := range keys {
		sc, ok := Lookup(k)
		if !ok || pinned[k] {
			continue
		}
		pinned[k] = true
		if Reason(p, enabled, sc) != "" {
			v.Hidden++
			continue
		}
		v.Items = append(v.Items, Item{Screen: sc, Available: true})
	}
	for _, sc := range Catalog {
		if Reason(p, enabled, sc) == "" {
			v.Catalog = append(v.Catalog, Choice{Screen: sc, Pinned: pinned[sc.Key]})
		}
	}
	return v
}

// KeepHidden は、送られた鍵（画面に出していた、開ける画面の並び）の後ろに、置いてあるが今は開けない画面の鍵を残す。
// 開けない画面は画面へ名前を送らないため、画面からの保存で消えないようにする。置ける数（MaxPinned）を超える分は残さない。
func KeepHidden(keys, current []string, p *rbac.Principal, enabled map[string]bool) []string {
	out := append([]string{}, keys...)
	seen := map[string]bool{}
	for _, k := range out {
		seen[k] = true
	}
	for _, k := range current {
		if len(out) >= MaxPinned {
			break
		}
		sc, ok := Lookup(k)
		if !ok || seen[k] || Reason(p, enabled, sc) == "" {
			continue
		}
		seen[k] = true
		out = append(out, k)
	}
	return out
}

// Validate は、置く画面の指定（並び順どおりの鍵）を確かめる。誤りは項目 keys の説明つきの入力の誤り（422）。
//
// current はいま置いてある画面。開けなくなった画面でも、すでに置いてあるものは置いたままにできる
// （開けない間はホームに出さないだけで、消さない）。新しく置けるのは、いま開ける画面だけ。
func Validate(keys, current []string, p *rbac.Principal, enabled map[string]bool) error {
	if len(keys) > MaxPinned {
		return biz.InvalidField("keys", fmt.Sprintf("ホームに置ける画面は %d 個までです（いま %d 個を選んでいます）。", MaxPinned, len(keys)))
	}
	had := map[string]bool{}
	for _, k := range current {
		had[k] = true
	}
	seen := map[string]bool{}
	for _, k := range keys {
		sc, ok := Lookup(k)
		if !ok {
			return biz.InvalidField("keys", "ホームに置けない画面が含まれています。画面を再読み込みして、選び直してください。")
		}
		if seen[k] {
			return biz.InvalidField("keys", fmt.Sprintf("「%s」が 2 回選ばれています。", sc.Label))
		}
		seen[k] = true
		if !had[k] && Reason(p, enabled, sc) != "" {
			return biz.InvalidField("keys", fmt.Sprintf("「%s」は、いまは開けないためホームに置けません。", sc.Label))
		}
	}
	return nil
}

// Pinned は、利用者が置いた画面の鍵を置いた順に返す（一覧から無くなった鍵も含む。無ければ空の配列）。
func Pinned(ctx context.Context, q store.Queryer, userID int64) ([]string, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT screen_key FROM user_home_shortcut WHERE user_id = ? ORDER BY position, screen_key`, userID)
	if err != nil {
		return nil, fmt.Errorf("ホームのショートカットを読み込めません: %w", err)
	}
	defer func() { _ = rows.Close() }()
	keys := []string{}
	for rows.Next() {
		var k string
		if err := rows.Scan(&k); err != nil {
			return nil, err
		}
		keys = append(keys, k)
	}
	return keys, rows.Err()
}

// Replace は、置く画面を keys（並び順どおり）に置き換える。確かめは Validate で先に行うこと。
//
// いまと同じなら何もしない（changed は false）。変わったときは、同じトランザクションで操作履歴に残す。
// e には操作した人・接続元などを入れて渡す（種類・対象・要約はここで埋める）。
func Replace(ctx context.Context, db *store.DB, userID int64, keys []string, e audit.Entry) (changed bool, err error) {
	err = db.Tx(ctx, func(tx *sql.Tx) error {
		before, err := Pinned(ctx, tx, userID)
		if err != nil {
			return err
		}
		if sameKeys(before, keys) {
			return nil
		}
		changed = true
		if _, err := tx.ExecContext(ctx, `DELETE FROM user_home_shortcut WHERE user_id = ?`, userID); err != nil {
			return err
		}
		now := timeutil.NowString()
		for i, k := range keys {
			if _, err := tx.ExecContext(ctx, `
                INSERT INTO user_home_shortcut (user_id, screen_key, position, created_at) VALUES (?, ?, ?, ?)`,
				userID, k, i, now); err != nil {
				return err
			}
		}
		uid := userID
		e.Action = audit.ActionSettingUpdate
		e.TargetType = TargetType
		e.TargetID = &uid
		e.Summary = fmt.Sprintf("ホームのショートカットを変更しました（%d 個）", len(keys))
		e.Detail = map[string]any{"before": before, "after": keys}
		return audit.Write(ctx, tx, e)
	})
	return changed, err
}

func sameKeys(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
