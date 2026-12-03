// Package modules は業務パッケージ（モジュール）の有効・無効を管理する。
//
// 方針
//   - 別々の実行ファイルにせず、1 つの製品内で表示・非表示を切り替える
//   - 無効化してもデータは削除しない。再度有効にすれば元どおり使える
//   - 依存関係を検証し、破綻した組み合わせを拒否する
package modules

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"

	"gyomu/app/internal/rbac"
	"gyomu/app/internal/store"
	"gyomu/app/internal/timeutil"
)

// Definition はコード側のモジュール定義。これが正であり、DB へ同期する。
type Definition struct {
	ID          string
	Name        string
	Description string
	Phase       int
	IsCore      bool
	DependsOn   []string
	SortOrder   int
}

// モジュール ID。文字列を散らさないため定数で持つ。
const (
	Core         = "core"
	Approval     = "approval"
	Audit        = "audit"
	Notification = "notification"
	Attachment   = "attachment"
	Backup       = "backup"
	Employee     = "employee"
	Customer     = "customer"
	Quote        = "quote"
	Order        = "order"
	Delivery     = "delivery"
	Invoice      = "invoice"
	Sales        = "sales"
	Attendance   = "attendance"
	Leave        = "leave"
	Schedule     = "schedule"
	Board        = "board"
	Room         = "room"
	Project      = "project"
	Process      = "process"
	Inventory    = "inventory"
	Cost         = "cost"
	Expense      = "expense"
	Equipment    = "equipment"
	Vehicle      = "vehicle"
	Claim        = "claim"
	Deadline     = "deadline"
	Documents    = "documents"
	Links        = "links"
	Etrans       = "etrans"
	Integration  = "integration"
	Mail         = "mail"
	// 営業日報（日々の訪問・連絡と、次の対応）
	SalesReport = "sales_report"
	// 定期請求（保守契約・顧問料など、繰り返し発行する請求）
	Recurring = "recurring_invoice"
	// 仕入先（買う側の取引先）
	Supplier = "supplier"
	// 購買（発注 → 入荷・検収 → 仕入 → 買掛 → 支払）
	Purchase = "purchase"
)

// Registry は全モジュールの定義。
var Registry = []Definition{
	// --- 共通基盤（無効化できない） ---
	{Core, "共通基盤", "会社・部署・社員・ユーザー・権限・設定・採番", 1, true, nil, 10},
	{Approval, "共通承認", "各モジュールから使う承認の仕組み", 1, true, []string{Core}, 20},
	{Audit, "操作履歴", "監査ログの記録と閲覧", 1, true, []string{Core}, 30},
	{Notification, "通知", "アプリ内の通知センター", 1, true, []string{Core}, 40},
	{Attachment, "添付ファイル", "各画面へのファイル添付", 1, true, []string{Core}, 50},
	{Backup, "バックアップ", "バックアップと復元", 1, true, []string{Core}, 60},

	// --- 選択できる業務パッケージ ---
	{Employee, "社員名簿・組織管理", "社員情報と部署階層の管理", 1, false, []string{Core}, 100},

	{Customer, "顧客管理", "顧客・取引先の管理と対応履歴", 2, false, []string{Core}, 200},
	{Quote, "見積管理", "見積の作成・改訂・確定", 2, false, []string{Customer, Approval}, 210},
	{Order, "受注管理", "受注の管理と見積からの変換", 2, false, []string{Customer}, 220},
	{Delivery, "納品書", "納品書の作成と分納", 2, false, []string{Order}, 230},
	{Invoice, "請求書・入金", "請求書の発行と入金管理", 2, false, []string{Customer, Approval}, 240},
	{Sales, "売上管理", "受注日・納品日・入金日の3基準で集計", 2, false, []string{Order, Delivery, Invoice}, 250},
	// 営業日報は顧客の活動記録を実体にするので、顧客管理が要る
	{SalesReport, "営業日報", "日々の訪問・連絡と、その結果・次の対応を記録し、上長が確認する", 2, false, []string{Customer}, 260},
	// 定期請求は、既存の請求書の仕組みを使って発行する（別の請求書を作らない）
	{Recurring, "定期請求", "保守契約・顧問料など、毎月同じ請求を自動で作る", 2, false, []string{Invoice}, 270},

	{Supplier, "仕入先", "買う側の取引先と、締日・支払条件の管理", 2, false, []string{Core}, 280},
	{Purchase, "購買管理", "発注 → 承認 → 入荷・検収 → 仕入 → 買掛・支払予定 → 支払記録", 2, false, []string{Supplier, Approval}, 290},

	{Attendance, "勤怠管理", "出退勤の打刻と勤務表", 3, false, []string{Employee, Approval}, 300},
	{Leave, "休暇管理", "有給・特別休暇の申請と残数管理", 3, false, []string{Employee, Attendance, Approval}, 310},
	{Schedule, "スケジューラ", "個人・部署・全社の予定", 3, false, []string{Employee}, 320},
	{Board, "社内掲示板", "社内へのお知らせ", 3, false, []string{Employee}, 330},
	{Room, "会議室・応接室管理", "部屋の予約と重複防止", 3, false, []string{Schedule}, 340},

	{Project, "案件・進捗管理", "案件のステータスと進捗", 4, false, []string{Core}, 400},
	{Process, "作業工程表", "工程のガント表示と実績", 4, false, []string{Project}, 410},
	{Inventory, "在庫管理", "入出庫・棚卸し・引当", 4, false, []string{Core, Approval}, 420},
	{Cost, "原価管理", "案件別の予定原価と実績原価", 4, false, []string{Project}, 430},
	{Expense, "諸経費管理", "経費の申請と月次集計", 4, false, []string{Approval}, 440},
	{Equipment, "備品管理", "備品の持出・返却・点検", 4, false, []string{Employee}, 450},
	// 車両の予約は予定と同じ仕組み（重なりの拒否）を使うため、スケジューラに依存する
	{Vehicle, "車両管理", "車両の予約・走行距離・車検期限", 4, false, []string{Employee, Schedule}, 460},
	{Claim, "クレーム記録", "クレームの受付と対応履歴", 4, false, []string{Customer}, 470},
	{Deadline, "期限通知", "各種期限の事前通知", 4, false, []string{Notification}, 480},

	// --- 資料・リンク。それぞれ個別に止められる ---
	{Documents, "共有資料", "社内の資料（PDF・Excel・Word・PowerPoint・CSV・画像）を版つきで共有", 6, false, []string{Core}, 500},
	{Links, "リンク", "会社でよく使う Web ページのリンク集", 6, false, []string{Core}, 510},
	// 電子取引データの保存（電子帳簿保存法 7 条）。メール・EDI・Web でやり取りした取引の記録と元ファイルを、
	// 検索の要件を満たす形で残す。スキャナ保存・帳簿の電子化・優良電子帳簿は対象にしない
	{Etrans, "電子取引データ保存", "メール・EDI・Web でやり取りした見積・注文・請求・領収などの電子取引データを、検索できる形で保存する", 6, false, []string{Core}, 515},
	// 給与・会計ソフトとの連携は、**いまは出さない**（下の retired。2026-09-17・持ち主の決め。
	// ほかの会社のサービスと勝手につなぐのは危ないため）。型・表・口・権限・画面はそのまま残してある
	{Integration, "給与・会計ソフト連携", "締めた勤怠と、売上・入金・経費から作った仕訳を、給与ソフト・会計ソフトへ渡す（CSV と公式の API）", 6, false, []string{Core}, 517},

	// --- 社内メール。登録した利用者どうしの連絡（外部のメールではない）。止めた会社では、メニュー・お知らせ・件数も出さない ---
	{Mail, "社内メール", "登録した利用者どうしの連絡（外部のメール・SMTP は使わない）", 7, false, []string{Core}, 520},

	// 広告（ads）・AIカスタマイズ（aicustomize）・AI従量課金（aibilling）のモジュールは、無償のローカル版には無い。
	// 前の版の DB の行は、同期で「使わなくなったモジュール」になる
}

// byID は ID から定義を引くための索引。
var byID = func() map[string]Definition {
	m := make(map[string]Definition, len(Registry))
	for _, d := range Registry {
		m[d.ID] = d
	}
	return m
}()

// alwaysOn は、共通基盤ではないが、使う機能の選択では止められないもの。
// いまは無い（止められなかった広告は廃止した）。仕組みは、今後そうした機能が要るときのために残す。
var alwaysOn = map[string]bool{}

// retired は「いまは出さない」機能（2026-09-17 に足した）。
//
// **型・表・口・権限・画面はそのまま残す。** 残すのは、今後また入れることがあるため。
// 一覧（Registry）から行ごと消すと、routes.go の module: の検査が
// 「未定義のモジュールです」で落ちるので、消さずにここへ入れる。
//
// ここに入れた機能は:
//   - 起動のときの同期（Sync）で is_obsolete = 1・enabled = 0 になる
//   - 「使う機能の選択」に出ない（is_obsolete のものは出さない）
//   - Enable が断る（is_obsolete = 0 の行しか有効にしない）
//   - その機能に紐づいた口（routes.go の module:）は、機能が止まっているので断られる
//
// 戻すときは、ここから外すだけでよい。
var retired = map[string]bool{
	// 給与・会計ソフトとの連携。持ち主の決め（2026-09-17）。
	// ほかの会社のサービスと勝手につなぐのは危ないため、いまは出さない
	Integration: true,
}

// Retired は、いまは出さない機能かを返す。
func Retired(id string) bool { return retired[id] }

// addAlwaysOn は、止められない機能を有効な機能の集合に入れる（DB の値にかかわらず）。
func addAlwaysOn(set map[string]bool) {
	for id := range alwaysOn {
		set[id] = true
	}
}

// Get は定義を返す。
func Get(id string) (Definition, bool) {
	d, ok := byID[id]
	return d, ok
}

// Name は表示名を返す。未知の ID はそのまま返す。
func Name(id string) string {
	if d, ok := byID[id]; ok {
		return d.Name
	}
	return id
}

// ValidateRegistry は定義の整合性を検証する。起動時に呼び、問題があれば起動を止める。
//
// 設定ミスを黙って動かさないことが目的。
func ValidateRegistry() error {
	seen := map[string]bool{}
	for _, d := range Registry {
		if d.ID == "" {
			return errors.New("モジュール定義に ID の無いものがあります")
		}
		if seen[d.ID] {
			return fmt.Errorf("モジュール ID が重複しています: %s", d.ID)
		}
		seen[d.ID] = true
	}

	// 依存先が存在するか
	for _, d := range Registry {
		for _, dep := range d.DependsOn {
			if _, ok := byID[dep]; !ok {
				return fmt.Errorf("モジュール %s の依存先 %s が存在しません", d.ID, dep)
			}
			if dep == d.ID {
				return fmt.Errorf("モジュール %s が自分自身に依存しています", d.ID)
			}
		}
	}

	// 循環依存の検出（深さ優先探索）
	const (
		white = 0 // 未訪問
		gray  = 1 // 探索中
		black = 2 // 完了
	)
	color := map[string]int{}
	var path []string

	var visit func(id string) error
	visit = func(id string) error {
		switch color[id] {
		case gray:
			return fmt.Errorf("モジュールの依存関係が循環しています: %s → %s",
				strings.Join(path, " → "), id)
		case black:
			return nil
		}
		color[id] = gray
		path = append(path, id)
		for _, dep := range byID[id].DependsOn {
			if err := visit(dep); err != nil {
				return err
			}
		}
		path = path[:len(path)-1]
		color[id] = black
		return nil
	}

	for _, d := range Registry {
		if err := visit(d.ID); err != nil {
			return err
		}
	}

	// core は他モジュールへ依存してはならない（基盤が業務に依存すると壊れる）
	for _, d := range Registry {
		if !d.IsCore {
			continue
		}
		for _, dep := range d.DependsOn {
			if !byID[dep].IsCore {
				return fmt.Errorf("共通基盤 %s が、共通基盤ではない %s に依存しています", d.ID, dep)
			}
		}
	}
	return nil
}

// ---------------------------------------------------------------------------
// DB との同期
// ---------------------------------------------------------------------------

// Module は DB 上のモジュールの状態。
type Module struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Description string   `json:"description"`
	Phase       int      `json:"phase"`
	IsCore      bool     `json:"is_core"`
	Enabled     bool     `json:"enabled"`
	IsObsolete  bool     `json:"is_obsolete"`
	DependsOn   []string `json:"depends_on"`
	// RequiredBy は「このモジュールを使っている有効なモジュール」。無効化の可否判定に使う。
	RequiredBy []string `json:"required_by"`
	// AlwaysOn は、使う機能の選択では止められない機能（いまは無い。alwaysOn を参照）
	AlwaysOn bool `json:"always_on"`
}

// Sync はコード側の定義を DB へ反映する。
//
//   - 新しいモジュールを登録する（core は既定で有効、それ以外は無効）
//   - 名前・説明・依存関係を最新の定義へ更新する
//   - コードから消えたモジュールは is_obsolete=1 にするだけで、行もデータも消さない
//   - コードに定義の無くなった権限は、役割と人ごとの権限から外す（rbac.PruneUnknownPermissions）
func Sync(ctx context.Context, db *store.DB) error {
	if err := ValidateRegistry(); err != nil {
		return err
	}

	return db.Tx(ctx, func(tx *sql.Tx) error {
		now := timeutil.NowString()

		for _, d := range Registry {
			enabledDefault := 0
			if d.IsCore || alwaysOn[d.ID] {
				enabledDefault = 1
			}
			_, err := tx.ExecContext(ctx, `
                INSERT INTO module (id, name, description, phase, is_core, enabled, sort_order, is_obsolete, created_at, updated_at)
                VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
                ON CONFLICT(id) DO UPDATE SET
                    name        = excluded.name,
                    description = excluded.description,
                    phase       = excluded.phase,
                    is_core     = excluded.is_core,
                    sort_order  = excluded.sort_order,
                    is_obsolete = excluded.is_obsolete,
                    updated_at  = excluded.updated_at,
                    -- いまは出さない機能（Retired）は必ず止める。
                    -- core と止められない機能は常に有効。それ以外は現在の設定を維持する
                    enabled     = CASE WHEN excluded.is_obsolete = 1 THEN 0
                                       WHEN excluded.is_core = 1 OR ? = 1 THEN 1
                                       ELSE module.enabled END`,
				d.ID, d.Name, d.Description, d.Phase, boolToInt(d.IsCore), enabledDefault, d.SortOrder,
				boolToInt(retired[d.ID]), now, now, boolToInt(alwaysOn[d.ID]))
			if err != nil {
				return fmt.Errorf("モジュール %s を登録できません: %w", d.ID, err)
			}

			// 依存関係は定義を正として作り直す
			if _, err := tx.ExecContext(ctx, `DELETE FROM module_dependency WHERE module_id = ?`, d.ID); err != nil {
				return err
			}
			for _, dep := range d.DependsOn {
				if _, err := tx.ExecContext(ctx,
					`INSERT INTO module_dependency (module_id, depends_on) VALUES (?, ?)`, d.ID, dep); err != nil {
					return fmt.Errorf("モジュール %s の依存関係を登録できません: %w", d.ID, err)
				}
			}
		}

		// コードから消えたものに印を付ける（データは残す）
		ids := make([]string, 0, len(Registry))
		placeholders := make([]string, 0, len(Registry))
		for _, d := range Registry {
			ids = append(ids, d.ID)
			placeholders = append(placeholders, "?")
		}
		args := make([]any, 0, len(ids)+1)
		args = append(args, now)
		for _, id := range ids {
			args = append(args, id)
		}
		if _, err := tx.ExecContext(ctx,
			`UPDATE module SET is_obsolete = 1, enabled = 0, updated_at = ?
             WHERE id NOT IN (`+strings.Join(placeholders, ",")+`)`, args...); err != nil {
			return err
		}

		// コードに定義の無くなった権限（前の版の AI・自社の台帳・クラウド連携など）を、役割と人ごとの権限から外す
		// （残すと、役割の画面で保存し直したときに「この権限は存在しません」で断られる）
		_, err := rbac.PruneUnknownPermissions(ctx, tx)
		return err
	})
}

// List は DB 上のモジュール一覧を返す。
func List(ctx context.Context, q store.Queryer) ([]Module, error) {
	rows, err := q.QueryContext(ctx, `
        SELECT id, name, description, phase, is_core, enabled, is_obsolete
        FROM module ORDER BY sort_order, id`)
	if err != nil {
		return nil, fmt.Errorf("モジュール一覧を取得できません: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var list []Module
	index := map[string]int{}
	for rows.Next() {
		var m Module
		var isCore, enabled, obsolete int
		if err := rows.Scan(&m.ID, &m.Name, &m.Description, &m.Phase, &isCore, &enabled, &obsolete); err != nil {
			return nil, err
		}
		m.IsCore = isCore == 1
		m.Enabled = enabled == 1
		m.IsObsolete = obsolete == 1
		if m.AlwaysOn = alwaysOn[m.ID] && !m.IsObsolete; m.AlwaysOn {
			m.Enabled = true
		}
		m.DependsOn = []string{}
		m.RequiredBy = []string{}
		index[m.ID] = len(list)
		list = append(list, m)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	// 依存関係を付与する
	drows, err := q.QueryContext(ctx, `SELECT module_id, depends_on FROM module_dependency`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = drows.Close() }()

	for drows.Next() {
		var id, dep string
		if err := drows.Scan(&id, &dep); err != nil {
			return nil, err
		}
		if i, ok := index[id]; ok {
			list[i].DependsOn = append(list[i].DependsOn, dep)
		}
		if i, ok := index[dep]; ok {
			list[i].RequiredBy = append(list[i].RequiredBy, id)
		}
	}
	if err := drows.Err(); err != nil {
		return nil, err
	}

	for i := range list {
		sort.Strings(list[i].DependsOn)
		sort.Strings(list[i].RequiredBy)
	}
	return list, nil
}

// EnabledSet は有効なモジュール ID の集合を返す。
func EnabledSet(ctx context.Context, q store.Queryer) (map[string]bool, error) {
	rows, err := q.QueryContext(ctx, `SELECT id FROM module WHERE enabled = 1`)
	if err != nil {
		return nil, fmt.Errorf("有効なモジュールを取得できません: %w", err)
	}
	defer func() { _ = rows.Close() }()

	set := map[string]bool{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		set[id] = true
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	addAlwaysOn(set)
	return set, nil
}

// IsEnabled は 1 つのモジュールが有効かを返す。止められない機能は、DB の値にかかわらず有効。
func IsEnabled(ctx context.Context, q store.Queryer, id string) (bool, error) {
	if alwaysOn[id] {
		return true, nil
	}
	var enabled int
	err := q.QueryRowContext(ctx, `SELECT enabled FROM module WHERE id = ?`, id).Scan(&enabled)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return enabled == 1, nil
}

// ChangeResult は有効化・無効化の結果。
type ChangeResult struct {
	// Changed は実際に状態が変わったモジュール。
	Changed []string `json:"changed"`
	// Message は利用者へ表示する日本語の説明。
	Message string `json:"message"`
}

// Enable はモジュールを有効にする。
//
// withDependencies が false の場合、依存先が無効なら何も変更せずエラーを返す。
// true の場合は必要な依存先もまとめて有効にする（管理者が確認したうえで呼ぶ）。
func Enable(ctx context.Context, db *store.DB, id string, withDependencies bool, actorUserID *int64) (ChangeResult, error) {
	var res ChangeResult

	def, ok := byID[id]
	if !ok {
		return res, fmt.Errorf("モジュール %q は存在しません", id)
	}
	// いまは出さない機能は、はっきり断る（2026-09-17）。
	// 下の UPDATE は is_obsolete = 0 の行だけを変えるので、印が付いていると**0 件のまま成功を返していた**
	// （画面には「有効にしました」と出るのに、実際には有効になっていなかった）
	if retired[id] {
		return res, fmt.Errorf("「%s」は、いまは使えません（提供を止めています）", def.Name)
	}

	err := db.Tx(ctx, func(tx *sql.Tx) error {
		enabled, err := enabledSetTx(ctx, tx)
		if err != nil {
			return err
		}
		if enabled[id] {
			res.Message = fmt.Sprintf("「%s」はすでに有効です。", def.Name)
			return nil
		}

		// 依存先をたどって、有効化が必要なものを集める
		need := neededDependencies(id, enabled)

		if len(need) > 0 && !withDependencies {
			names := make([]string, len(need))
			for i, n := range need {
				names[i] = "「" + Name(n) + "」"
			}
			return fmt.Errorf(
				"「%s」を有効にするには、先に %s も有効にする必要があります",
				def.Name, strings.Join(names, "、"))
		}

		toEnable := append(append([]string{}, need...), id)
		now := timeutil.NowString()
		for _, m := range toEnable {
			r, err := tx.ExecContext(ctx,
				`UPDATE module SET enabled = 1, updated_at = ?, updated_by = ? WHERE id = ? AND is_obsolete = 0`,
				now, actorUserID, m)
			if err != nil {
				return fmt.Errorf("モジュール %s を有効にできません: %w", m, err)
			}
			// 1 行も変わらなかったら、使わなくなった機能（is_obsolete）。
			// **黙って「有効にしました」と返さない**
			if n, err := r.RowsAffected(); err == nil && n == 0 {
				return fmt.Errorf("「%s」は、いまは使えません（提供を止めています）", Name(m))
			}
		}
		res.Changed = toEnable

		if len(need) > 0 {
			names := make([]string, len(need))
			for i, n := range need {
				names[i] = "「" + Name(n) + "」"
			}
			res.Message = fmt.Sprintf("「%s」を有効にしました。あわせて %s も有効にしました。",
				def.Name, strings.Join(names, "、"))
		} else {
			res.Message = fmt.Sprintf("「%s」を有効にしました。", def.Name)
		}
		return nil
	})
	return res, err
}

// Disable はモジュールを無効にする。データは削除しない。
func Disable(ctx context.Context, db *store.DB, id string, actorUserID *int64) (ChangeResult, error) {
	var res ChangeResult

	def, ok := byID[id]
	if !ok {
		return res, fmt.Errorf("モジュール %q は存在しません", id)
	}
	if def.IsCore {
		return res, fmt.Errorf("「%s」は共通基盤のため無効にできません", def.Name)
	}
	if alwaysOn[id] {
		return res, fmt.Errorf("「%s」は、使う機能の選択では止められません", def.Name)
	}

	err := db.Tx(ctx, func(tx *sql.Tx) error {
		enabled, err := enabledSetTx(ctx, tx)
		if err != nil {
			return err
		}
		if !enabled[id] {
			res.Message = fmt.Sprintf("「%s」はすでに無効です。", def.Name)
			return nil
		}

		// このモジュールに依存している「有効な」モジュールがあれば拒否する
		var blockers []string
		for _, d := range Registry {
			if !enabled[d.ID] || d.ID == id {
				continue
			}
			for _, dep := range d.DependsOn {
				if dep == id {
					blockers = append(blockers, d.Name)
					break
				}
			}
		}
		if len(blockers) > 0 {
			sort.Strings(blockers)
			names := make([]string, len(blockers))
			for i, b := range blockers {
				names[i] = "「" + b + "」"
			}
			return fmt.Errorf(
				"%s が「%s」を使用しているため無効にできません。先にそちらを無効にしてください",
				strings.Join(names, "、"), def.Name)
		}

		if _, err := tx.ExecContext(ctx,
			`UPDATE module SET enabled = 0, updated_at = ?, updated_by = ? WHERE id = ?`,
			timeutil.NowString(), actorUserID, id); err != nil {
			return fmt.Errorf("モジュール %s を無効にできません: %w", id, err)
		}
		res.Changed = []string{id}
		res.Message = fmt.Sprintf("「%s」を無効にしました。データは削除していません。再度有効にすれば元どおり使えます。", def.Name)
		return nil
	})
	return res, err
}

// neededDependencies は id を有効にするために追加で有効化すべき依存先を返す（依存順）。
func neededDependencies(id string, enabled map[string]bool) []string {
	var out []string
	visited := map[string]bool{}

	var walk func(string)
	walk = func(cur string) {
		if visited[cur] {
			return
		}
		visited[cur] = true
		for _, dep := range byID[cur].DependsOn {
			walk(dep)
			if !enabled[dep] && !contains(out, dep) {
				out = append(out, dep)
			}
		}
	}
	walk(id)
	return out
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

func enabledSetTx(ctx context.Context, tx *sql.Tx) (map[string]bool, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id FROM module WHERE enabled = 1`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	set := map[string]bool{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		set[id] = true
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	addAlwaysOn(set)
	return set, nil
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
