package seed

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"

	"gyomu/app/internal/approval"
	"gyomu/app/internal/audit"
	"gyomu/app/internal/inventory"
	"gyomu/app/internal/sales"
	"gyomu/app/internal/store"
	"gyomu/app/internal/timeutil"
)

// お試し用データの取り除き。
//
// 方針
//   - **発行した帳票（確定した見積・納品・発行した請求書・返還請求書）には手を触れない**。
//     お客様に渡した内容の記録は、法律で決まった期間残す。アプリも DB の trigger も削除・ごみ箱への移動を断り、
//     「お試しのデータだけは消してよい」という行の目印（is_demo など）の逃げ道は作らない
//     （目印を付け替えられる人が、本物の帳票も消せてしまうため）。残る帳票は結果（Retained）で知らせる
//   - 発行していないもの（作成中の見積・納品していない受注・お試しの品目・案件・利用者など）だけを論理削除する。
//     一覧・ホームの件数・売上の集計・期限の一覧は、削除の印の付いた行を数えない
//   - 在庫の増減（stock_move）は追記だけの記録のため消さない。品目に削除の印を付け、
//     在庫の一覧・入出庫の記録・引当・棚卸の一覧から外す（本物の品目の数量は変わらない）
//   - 伝票番号は巻き戻さない（同じ番号を二度使わない）。番号の列の一意の索引も、削除した行を含めて効いている
//   - 消す対象は「デモ」の目印（コード・名前・ログインID）と、入れたときに控えた ID で探す
//   - きれいな状態に戻したいときは、データベースを作り直す。
//     試験は毎回まっさらなデータベースで始める

// withdrawComment は、自動で取り下げた申請に残す理由。
const withdrawComment = "お試し用のデータを消したため、自動で取り下げました。"

// RetainedResult は、消せずに残った発行済みの帳票（と、それに結びつく記録）の件数。
type RetainedResult struct {
	Quotes      int `json:"quotes"`
	Deliveries  int `json:"deliveries"`
	Invoices    int `json:"invoices"`
	CreditNotes int `json:"credit_notes"`
	// Orders・Payments・Customers は、残る帳票に結びつくため一緒に残すもの（帳票そのものではない）
	Orders    int `json:"orders"`
	Payments  int `json:"payments"`
	Customers int `json:"customers"`
}

// Documents は、残った発行済みの帳票の件数（確定した見積・納品・請求書・返還請求書）。
func (r RetainedResult) Documents() int {
	return r.Quotes + r.Deliveries + r.Invoices + r.CreditNotes
}

// Any は、残ったものがあるか（帳票と、それに結びつく記録のどれか）。
func (r RetainedResult) Any() bool {
	return r.Documents()+r.Orders+r.Payments+r.Customers > 0
}

// Note は、残る帳票の内訳の文（画面・メッセージに出す）。
func (r RetainedResult) Note() string {
	var parts []string
	for _, x := range []struct {
		n     int
		label string
	}{{r.Quotes, "確定した見積"}, {r.Deliveries, "納品"}, {r.Invoices, "発行した請求書"}, {r.CreditNotes, "返還請求書"}} {
		if x.n > 0 {
			parts = append(parts, fmt.Sprintf("%s %d件", x.label, x.n))
		}
	}
	return strings.Join(parts, "・")
}

// RemoveResult は取り除いた件数。
type RemoveResult struct {
	Customers  int `json:"customers"`
	Quotes     int `json:"quotes"`
	Orders     int `json:"orders"`
	Deliveries int `json:"deliveries"`
	Invoices   int `json:"invoices"`
	Payments   int `json:"payments"`
	Projects   int `json:"projects"`
	Tasks      int `json:"tasks"`
	Items      int `json:"items"`
	// Allocations は解除した引当（お試しの品目・案件・受注のためのもの）
	Allocations int `json:"allocations"`
	Departments int `json:"departments"`
	Employees   int `json:"employees"`
	Users       int `json:"users"`
	Routes      int `json:"routes"`
	// Withdrawn は取り下げた申請（お試しの伝票にかかるもの・デモの利用者が出したもの）
	Withdrawn int `json:"withdrawn"`
	// RealItemUses は、本物の品目をお試しの案件で使った記録の件数（在庫の数は戻していない）
	RealItemUses int `json:"real_item_uses"`
	// Retained は、消せずに残った発行済みの帳票（と、それに結びつくお客様・受注・入金）
	Retained RetainedResult `json:"retained"`
	Message  string         `json:"message"`
}

func (r *RemoveResult) total() int {
	return r.Customers + r.Quotes + r.Orders + r.Deliveries + r.Invoices + r.Payments + r.Projects + r.Tasks +
		r.Items + r.Allocations + r.Departments + r.Employees + r.Users + r.Routes + r.Withdrawn
}

// RemoveAs は、操作した人（接続元など）を指定してデモデータを取り除く。何も入っていなければ何もしない。
func RemoveAs(ctx context.Context, db *store.DB, a Actor) (*RemoveResult, error) {
	mu.Lock()
	defer mu.Unlock()
	return removeLocked(ctx, db, withLoginID(ctx, db.Read(), a))
}

// demoSet は取り除く対象の ID（発行済みの帳票は kept に分ける）。
type demoSet struct {
	departments, employees, users, routes         []int64
	customers, quotes, orders, invoices, payments []int64
	projects, items, adjustments                  []int64
	// kept は、消さない発行済みの帳票と、それに結びつく受注・入金・お客様
	kept keptDocs
}

// keptDocs は、消さない（消せない）お試しの記録の ID。
type keptDocs struct {
	quotes, deliveries, invoices, creditNotes, orders, payments, customers []int64
}

func (k keptDocs) result() RetainedResult {
	return RetainedResult{
		Quotes: len(k.quotes), Deliveries: len(k.deliveries), Invoices: len(k.invoices), CreditNotes: len(k.creditNotes),
		Orders: len(k.orders), Payments: len(k.payments), Customers: len(k.customers),
	}
}

// all は、消すもの・残すものを合わせた ID（申請の取り下げなど、残すものも対象にする処理で使う）。
func appendIDs(a, b []int64) []int64 {
	out := make([]int64, 0, len(a)+len(b))
	return append(append(out, a...), b...)
}

func demoDeptCodes() []string {
	out := make([]string, 0, len(demoDepartments))
	for _, d := range demoDepartments {
		out = append(out, d.code)
	}
	return out
}

func demoEmployeeNos() []string {
	out := make([]string, 0, len(demoEmployees))
	for _, e := range demoEmployees {
		out = append(out, e.no)
	}
	return out
}

func demoLoginIDs() []string {
	out := make([]string, 0, len(demoEmployees))
	for _, e := range demoEmployees {
		out = append(out, e.loginID)
	}
	return out
}

// loadRecords は、入れたときに控えた ID を読む（控えが無ければ空）。
func loadRecords(ctx context.Context, q store.Queryer) records {
	var raw string
	var r records
	if err := q.QueryRowContext(ctx, `SELECT value FROM app_setting WHERE key = 'demo.records'`).Scan(&raw); err != nil || raw == "" {
		return r
	}
	_ = json.Unmarshal([]byte(raw), &r)
	return r
}

// findDemo は、取り除く対象（削除の印がまだ付いていないもの）を探す。
func findDemo(ctx context.Context, q store.Queryer) (demoSet, error) {
	var s demoSet
	rec := loadRecords(ctx, q)
	var ferr error
	find := func(dst *[]int64, query string, args ...any) {
		if ferr != nil {
			return
		}
		*dst, ferr = queryIDs(ctx, q, query, args...)
	}
	join := func(parts ...[]any) []any {
		var out []any
		for _, p := range parts {
			out = append(out, p...)
		}
		return out
	}

	codes, codeArgs := strList(demoDeptCodes())
	in, args := idList(rec.Departments)
	find(&s.departments, `SELECT id FROM department WHERE deleted_at IS NULL
        AND (code IN (`+codes+`) OR id IN (`+in+`))`, join(codeArgs, args)...)

	nos, noArgs := strList(demoEmployeeNos())
	in, args = idList(rec.Employees)
	find(&s.employees, `SELECT id FROM employee WHERE deleted_at IS NULL
        AND ((employee_no IN (`+nos+`) AND email LIKE 'demo-%@example.invalid') OR id IN (`+in+`))`, join(noArgs, args)...)

	logins, loginArgs := strList(demoLoginIDs())
	in, args = idList(rec.Users)
	find(&s.users, `SELECT id FROM app_user WHERE deleted_at IS NULL
        AND (login_id IN (`+logins+`) OR id IN (`+in+`))`, join(loginArgs, args)...)

	in, args = idList(rec.Routes)
	find(&s.routes, `SELECT id FROM approval_route WHERE deleted_at IS NULL
        AND ((target_type = 'expense_request' AND name LIKE 'デモ:%') OR id IN (`+in+`))`, args...)

	in, args = idList(rec.Customers)
	find(&s.customers, `SELECT id FROM customer WHERE deleted_at IS NULL
        AND ((code LIKE 'DEMO-%' AND name LIKE '%デモ%') OR id IN (`+in+`))`, args...)

	// お試しのお客様の伝票（練習で足したものも含める）。
	// 発行した帳票（確定した見積・納品・発行した請求書・返還請求書）は消さない（kept へ）。
	// 受注・入金・お客様は、残る帳票に結びつくものだけ残す（帳票から元の伝票・宛先をたどれるようにするため）
	demoCustomers := s.customers
	cin, cargs := idList(demoCustomers)
	find(&s.quotes, `SELECT id FROM quote WHERE deleted_at IS NULL AND confirmed_at IS NULL AND customer_id IN (`+cin+`)`, cargs...)
	find(&s.kept.quotes, `SELECT id FROM quote WHERE deleted_at IS NULL AND confirmed_at IS NOT NULL AND customer_id IN (`+cin+`)`, cargs...)
	// 納品は登録した時点で発行した帳票（取消の印は付くが、行は残る）
	find(&s.kept.deliveries, `SELECT id FROM delivery WHERE deleted_at IS NULL AND customer_id IN (`+cin+`)`, cargs...)
	find(&s.invoices, `SELECT id FROM invoice WHERE deleted_at IS NULL AND issued_at IS NULL AND customer_id IN (`+cin+`)`, cargs...)
	find(&s.kept.invoices, `SELECT id FROM invoice WHERE deleted_at IS NULL AND issued_at IS NOT NULL AND customer_id IN (`+cin+`)`, cargs...)
	find(&s.kept.creditNotes, `SELECT id FROM credit_note WHERE deleted_at IS NULL AND customer_id IN (`+cin+`)`, cargs...)

	// 残る納品・請求書の元になった受注は、一緒に残す
	kdin, kdargs := idList(s.kept.deliveries)
	kiin, kiargs := idList(s.kept.invoices)
	var allOrders, allPayments []int64
	find(&allOrders, `SELECT id FROM sales_order WHERE deleted_at IS NULL AND customer_id IN (`+cin+`)`, cargs...)
	find(&s.kept.orders, `SELECT DISTINCT id FROM sales_order WHERE deleted_at IS NULL AND customer_id IN (`+cin+`)
        AND (id IN (SELECT order_id FROM delivery WHERE id IN (`+kdin+`))
          OR id IN (SELECT order_id FROM invoice_line WHERE invoice_id IN (`+kiin+`) AND order_id IS NOT NULL))`,
		join(cargs, kdargs, kiargs)...)

	// 残る請求書に充当した入金は、一緒に残す（請求書の入金済み・残高が合わなくなるため）
	find(&allPayments, `SELECT id FROM payment WHERE deleted_at IS NULL AND customer_id IN (`+cin+`)`, cargs...)
	find(&s.kept.payments, `SELECT DISTINCT p.id FROM payment p JOIN payment_allocation pa ON pa.payment_id = p.id
        WHERE p.deleted_at IS NULL AND p.customer_id IN (`+cin+`) AND pa.invoice_id IN (`+kiin+`)`, join(cargs, kiargs)...)
	s.orders = without(allOrders, s.kept.orders)
	s.payments = without(allPayments, s.kept.payments)

	// 残る帳票の宛先のお客様は、一緒に残す
	kqin, kqargs := idList(s.kept.quotes)
	kcin, kcargs := idList(s.kept.creditNotes)
	find(&s.kept.customers, `SELECT DISTINCT customer_id FROM (
            SELECT customer_id FROM quote       WHERE id IN (`+kqin+`)
      UNION SELECT customer_id FROM delivery    WHERE id IN (`+kdin+`)
      UNION SELECT customer_id FROM invoice     WHERE id IN (`+kiin+`)
      UNION SELECT customer_id FROM credit_note WHERE id IN (`+kcin+`))`,
		join(kqargs, kdargs, kiargs, kcargs)...)
	if ferr == nil {
		s.customers = without(demoCustomers, s.kept.customers)
	}

	in, args = idList(rec.Items)
	find(&s.items, `SELECT id FROM item WHERE deleted_at IS NULL
        AND ((code LIKE 'DEMO-%' AND name LIKE '%デモ%') OR id IN (`+in+`))`, args...)

	// 案件: 控えたもの、お試しのお客様のもの、お試しの受注から作ったもの
	pin, pargs := idList(rec.Projects)
	oin, oargs := idList(s.orders)
	find(&s.projects, `SELECT id FROM project WHERE deleted_at IS NULL
        AND (id IN (`+pin+`) OR customer_id IN (`+cin+`) OR source_order_id IN (`+oin+`))`, join(pargs, cargs, oargs)...)

	iin, iargs := idList(s.items)
	find(&s.adjustments, `SELECT id FROM stock_adjustment WHERE item_id IN (`+iin+`)`, iargs...)
	return s, ferr
}

// Retained は、お試し用のデータのうち、消せない（消さない）発行済みの帳票と、それに結びつく記録を返す。
//
// 画面は、入れる前の注意と、消したあとに残るものを、これで知らせる。
func Retained(ctx context.Context, q store.Queryer) (RetainedResult, error) {
	s, err := findDemo(ctx, q)
	if err != nil {
		return RetainedResult{}, err
	}
	return s.kept.result(), nil
}

// hasLeftovers は、お試し用のデータ（の一部）が残っているかを返す。
func hasLeftovers(ctx context.Context, q store.Queryer) (bool, error) {
	s, err := findDemo(ctx, q)
	if err != nil {
		return false, err
	}
	return len(s.departments)+len(s.employees)+len(s.users)+len(s.routes)+
		len(s.customers)+len(s.items)+len(s.projects) > 0, nil
}

// removeLocked は取り除く（mu を持った状態で呼ぶ）。
func removeLocked(ctx context.Context, db *store.DB, a Actor) (*RemoveResult, error) {
	res := &RemoveResult{}
	set, err := findDemo(ctx, db.Read())
	if err != nil {
		return nil, err
	}

	// 1. お試しの記録にかかる申請を取り下げる（削除の印を付ける前に行う）
	rest, err := withdrawApprovals(ctx, db, a, set, res)
	if err != nil {
		return nil, err
	}

	// 2. 削除の印を付ける（1 つのトランザクション。途中で失敗したら何も変えない）
	err = db.Tx(ctx, func(tx *sql.Tx) error {
		now := timeutil.NowString()
		n, err := closeRequestsTx(ctx, tx, rest, a, now)
		if err != nil {
			return err
		}
		res.Withdrawn += n

		// 操作履歴に出す記録の名前（表名・式は固定の値）
		nameOf := func(table, expr string) func(int64) (string, error) {
			return func(id int64) (string, error) {
				var s string
				err := tx.QueryRowContext(ctx, `SELECT `+expr+` FROM `+table+` WHERE id = ?`, id).Scan(&s)
				return s, err
			}
		}
		paymentName := func(id int64) (string, error) {
			var on string
			var amount int64
			err := tx.QueryRowContext(ctx, `SELECT paid_on, amount FROM payment WHERE id = ?`, id).Scan(&on, &amount)
			return strings.ReplaceAll(on, "-", "/") + "・" + sales.FormatYen(amount), err
		}
		// bulk は、ids に当てはまる行へまとめて削除の印を付ける（query の (?ids) を置き換える）
		bulk := func(query string, ids []int64) (int, error) {
			in, args := idList(ids)
			r, err := tx.ExecContext(ctx, strings.Replace(query, "(?ids)", "("+in+")", 1),
				append([]any{now, now, a.by()}, args...)...)
			if err != nil {
				return 0, err
			}
			c, _ := r.RowsAffected()
			return int(c), nil
		}

		// --- 販売: 入金 → 請求書 → 受注 → 見積 → お客様 ---
		// 発行した帳票（確定した見積・納品・発行した請求書・返還請求書）と、それに結びつく受注・入金・お客様は
		// ここに入れない（set.kept。DB の trigger も断る）
		docs := []struct {
			table, kind string
			ids         []int64
			name        func(int64) (string, error)
			count       *int
		}{
			{"payment", "入金", set.payments, paymentName, &res.Payments},
			{"invoice", "請求書", set.invoices, nameOf("invoice", "invoice_no"), &res.Invoices},
			{"sales_order", "受注", set.orders, nameOf("sales_order", "order_no"), &res.Orders},
			{"quote", "見積", set.quotes, nameOf("quote", "quote_no"), &res.Quotes},
		}
		for _, d := range docs {
			c, err := softDelete(ctx, tx, d.table, d.kind, d.ids, d.name, "", a, now)
			if err != nil {
				return err
			}
			*d.count = c
		}
		// 先方の担当者・対応履歴は、お客様と一緒に外す
		for _, q := range []string{
			`UPDATE customer_contact SET deleted_at = ?, updated_at = ?, updated_by = ?, version = version + 1
             WHERE customer_id IN (?ids) AND deleted_at IS NULL`,
			`UPDATE customer_activity SET deleted_at = ?, updated_at = ?, updated_by = ?, version = version + 1
             WHERE customer_id IN (?ids) AND deleted_at IS NULL`,
		} {
			if _, err := bulk(q, set.customers); err != nil {
				return err
			}
		}
		if res.Customers, err = softDelete(ctx, tx, "customer", "お客様", set.customers, nameOf("customer", "name"), "", a, now); err != nil {
			return err
		}

		// --- 案件と工程 ---
		if res.Tasks, err = bulk(`UPDATE process_task SET deleted_at = ?, updated_at = ?, updated_by = ?, version = version + 1
            WHERE project_id IN (?ids) AND deleted_at IS NULL`, set.projects); err != nil {
			return err
		}
		if res.Projects, err = softDelete(ctx, tx, "project", "案件", set.projects,
			nameOf("project", "project_no || ' ' || name"), "", a, now); err != nil {
			return err
		}
		if res.Tasks > 0 {
			if err := audit.Write(ctx, tx, a.entry(audit.ActionDelete, "process_task", 0,
				fmt.Sprintf("お試し用のデータを消したため、お試しの案件の工程 %d件を削除しました", res.Tasks), nil)); err != nil {
				return err
			}
		}

		// --- 在庫: 引当を解除 → 品目に削除の印（増減の記録は追記だけのため残す） ---
		itemIn, itemArgs := idList(set.items)
		projIn, projArgs := idList(set.projects)
		orderIn, orderArgs := idList(set.orders)
		args := []any{now, a.by(), now}
		args = append(args, itemArgs...)
		args = append(args, projArgs...)
		args = append(args, orderArgs...)
		r, err := tx.ExecContext(ctx, `
            UPDATE stock_allocation SET status = 'released', released_at = ?, released_by = ?, updated_at = ?, version = version + 1
            WHERE status = 'active' AND (item_id IN (`+itemIn+`) OR project_id IN (`+projIn+`)
               OR order_line_id IN (SELECT id FROM order_line WHERE order_id IN (`+orderIn+`)))`, args...)
		if err != nil {
			return err
		}
		if c, _ := r.RowsAffected(); c > 0 {
			res.Allocations = int(c)
			if err := audit.Write(ctx, tx, a.entry(audit.ActionUpdate, "stock_allocation", 0,
				fmt.Sprintf("お試し用のデータを消したため、お試しの品目・案件・受注のための引当 %d件を解除しました", c), nil)); err != nil {
				return err
			}
		}
		// 本物の品目をお試しの案件で使った記録（在庫の数は戻さない。件数だけ知らせる）
		if len(set.projects) > 0 {
			query := `SELECT COUNT(*) FROM stock_move m WHERE m.project_id IN (` + projIn + `) AND m.kind IN ('use', 'issue')
                AND NOT EXISTS (SELECT 1 FROM stock_move rv WHERE rv.reverses_id = m.id)`
			qargs := append([]any{}, projArgs...)
			if len(set.items) > 0 {
				query += ` AND m.item_id NOT IN (` + itemIn + `)`
				qargs = append(qargs, itemArgs...)
			}
			if err := tx.QueryRowContext(ctx, query, qargs...).Scan(&res.RealItemUses); err != nil {
				return err
			}
		}
		if res.Items, err = softDelete(ctx, tx, "item", "品目", set.items, nameOf("item", "code || ' ' || name"),
			", is_active = 0", a, now); err != nil {
			return err
		}

		// --- 利用者 → 社員 → 部署 → 承認ルート ---
		if res.Users, err = bulk(`UPDATE app_user SET deleted_at = ?, updated_at = ?, updated_by = ?, is_active = 0
            WHERE id IN (?ids) AND deleted_at IS NULL`, set.users); err != nil {
			return err
		}
		if res.Employees, err = bulk(`UPDATE employee SET deleted_at = ?, updated_at = ?, updated_by = ?
            WHERE id IN (?ids) AND deleted_at IS NULL`, set.employees); err != nil {
			return err
		}
		if res.Departments, err = bulk(`UPDATE department SET deleted_at = ?, updated_at = ?, updated_by = ?
            WHERE id IN (?ids) AND deleted_at IS NULL`, set.departments); err != nil {
			return err
		}
		if res.Routes, err = bulk(`UPDATE approval_route SET deleted_at = ?, updated_at = ?, updated_by = ?, is_active = 0
            WHERE id IN (?ids) AND deleted_at IS NULL`, set.routes); err != nil {
			return err
		}
		if res.Departments+res.Employees+res.Users+res.Routes > 0 {
			if err := audit.Write(ctx, tx, a.entry(audit.ActionDelete, "demo_data", 0,
				fmt.Sprintf("お試し用のデータを消したため、デモの部署 %d件・社員 %d件・ユーザー %d件・承認ルート %d件を削除しました",
					res.Departments, res.Employees, res.Users, res.Routes),
				map[string]any{"departments": set.departments, "employees": set.employees, "users": set.users, "routes": set.routes})); err != nil {
				return err
			}
		}

		// --- 残った発行済みの帳票を記録する（消せないもの。操作履歴にも残す） ---
		res.Retained = set.kept.result()
		if res.Retained.Documents() > 0 {
			if err := audit.Write(ctx, tx, a.entry(audit.ActionUpdate, "demo_data", 0,
				"お試し用のデータを消しましたが、発行した帳票（"+res.Retained.Note()+"）は残しました（法律で決まった期間残す帳票のため）",
				map[string]any{"quotes": set.kept.quotes, "deliveries": set.kept.deliveries, "invoices": set.kept.invoices,
					"credit_notes": set.kept.creditNotes, "orders": set.kept.orders, "payments": set.kept.payments,
					"customers": set.kept.customers})); err != nil {
				return err
			}
		}

		// --- 印を外す ---
		// 発行した帳票が残っているあいだは「入っている」ままにする（同じコード・番号で入れ直せないため）
		seeded := "false"
		if res.Retained.Any() {
			seeded = "true"
		}
		if _, err := tx.ExecContext(ctx, `UPDATE app_setting SET value = ?, updated_at = ?, updated_by = ?
            WHERE key = 'demo.seeded'`, seeded, now, a.by()); err != nil {
			return err
		}
		if res.Retained.Any() {
			return nil // 控えた ID は残す（残った帳票を、次にたどれるようにする）
		}
		_, err = tx.ExecContext(ctx, `UPDATE app_setting SET value = '', updated_at = ?, updated_by = ?
            WHERE key = 'demo.records'`, now, a.by())
		return err
	})
	if err != nil {
		return nil, err
	}
	res.Message = removeMessage(res)
	return res, nil
}

// softDelete は、ids の記録に削除の印を付け、1 件ずつ操作履歴に残す。付けた件数を返す。
// table・extraSet は呼び出し側の固定の値（利用者の入力を SQL に入れない）。
func softDelete(ctx context.Context, tx *sql.Tx, table, kind string, ids []int64, name func(int64) (string, error),
	extraSet string, a Actor, now string) (int, error) {
	n := 0
	for _, id := range ids {
		label, err := name(id)
		if err != nil {
			return n, err
		}
		r, err := tx.ExecContext(ctx, `UPDATE `+table+` SET deleted_at = ?, updated_at = ?, updated_by = ?, version = version + 1`+
			extraSet+` WHERE id = ? AND deleted_at IS NULL`, now, now, a.by(), id)
		if err != nil {
			return n, err
		}
		if c, _ := r.RowsAffected(); c == 0 {
			continue
		}
		if err := audit.Write(ctx, tx, a.entry(audit.ActionDelete, table, id,
			fmt.Sprintf("お試し用のデータを消したため、%s「%s」を削除しました", kind, label), nil)); err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}

// openRequest は、まだ決まっていない申請。
type openRequest struct {
	id, requester int64
	status        string
}

// withdrawApprovals は、お試しの記録にかかる申請と、デモの利用者が出した申請のうち、まだ決まっていないものを取り下げる。
//
// 伝票に削除の印を付けると、承認・差戻しの反映（伝票の状態を変える）ができなくなり、承認待ちの一覧に残り続けるため、
// 削除より前に行う。承認待ちのものは、ふだんの取下げ（申請した人の操作）と同じ処理で取り下げ、伝票の状態も戻す。
// 差戻し中・下書きのもの（と、取り下げられなかったもの）は、削除と同じトランザクションで取下げにする（戻り値）。
func withdrawApprovals(ctx context.Context, db *store.DB, a Actor, s demoSet, res *RemoveResult) ([]openRequest, error) {
	// 残す帳票（確定した見積・発行した請求書）にかかる申請も、決まっていなければ取り下げる
	// （申請した人〈デモの利用者〉がいなくなり、承認待ちの一覧に残り続けるため）
	qIn, qArgs := idList(appendIDs(s.quotes, s.kept.quotes))
	iIn, iArgs := idList(appendIDs(s.invoices, s.kept.invoices))
	aIn, aArgs := idList(s.adjustments)
	uIn, uArgs := idList(s.users)
	args := []any{approval.StatusDraft, approval.StatusPending, approval.StatusReturned, sales.TargetQuoteConfirm}
	args = append(args, qArgs...)
	args = append(args, sales.TargetInvoiceIssue, sales.TargetInvoiceCancel)
	args = append(args, iArgs...)
	args = append(args, inventory.TargetAdjust)
	args = append(args, aArgs...)
	args = append(args, uArgs...)
	rows, err := db.Read().QueryContext(ctx, `
        SELECT id, requester_user_id, status FROM approval_request
        WHERE status IN (?, ?, ?) AND (
               (target_type = ? AND target_id IN (`+qIn+`))
            OR (target_type IN (?, ?) AND target_id IN (`+iIn+`))
            OR (target_type = ? AND target_id IN (`+aIn+`))
            OR requester_user_id IN (`+uIn+`))
        ORDER BY id`, args...)
	if err != nil {
		return nil, err
	}
	var list []openRequest
	for rows.Next() {
		var o openRequest
		if err := rows.Scan(&o.id, &o.requester, &o.status); err != nil {
			_ = rows.Close()
			return nil, err
		}
		list = append(list, o)
	}
	_ = rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	eng := approval.NewEngine(db)
	var rest []openRequest
	for _, o := range list {
		if o.status == approval.StatusPending {
			if _, err := eng.Act(ctx, approval.ActInput{RequestID: o.id, Action: approval.ActionWithdraw, ActorUserID: o.requester,
				Comment: withdrawComment, IP: a.IP, UserAgent: a.UserAgent, ReqID: a.RequestID}); err == nil {
				res.Withdrawn++
				continue
			}
		}
		rest = append(rest, o)
	}
	return rest, nil
}

// closeRequestsTx は、残った申請（差戻し中・下書きなど）を取下げにする。取下げにした件数を返す。
//
// 伝票はこのあと削除の印を付けるため、伝票の状態は変えない（差戻し中・下書きの伝票は、すでに作成中に戻っている）。
func closeRequestsTx(ctx context.Context, tx *sql.Tx, list []openRequest, a Actor, now string) (int, error) {
	n := 0
	for _, o := range list {
		r, err := tx.ExecContext(ctx, `
            UPDATE approval_request SET status = ?, decided_at = ?, updated_at = ?, version = version + 1
            WHERE id = ? AND status IN (?, ?, ?)`,
			approval.StatusWithdrawn, now, now, o.id, approval.StatusDraft, approval.StatusPending, approval.StatusReturned)
		if err != nil {
			return n, err
		}
		if c, _ := r.RowsAffected(); c == 0 {
			continue
		}
		if _, err := tx.ExecContext(ctx, `
            UPDATE approval_step_state SET status = ?, completed_at = ?, version = version + 1
            WHERE request_id = ? AND status IN (?, ?)`,
			approval.StepSkipped, now, o.id, approval.StepActive, approval.StepWaiting); err != nil {
			return n, err
		}
		actor := a.UserID
		if actor == 0 {
			actor = o.requester
		}
		if _, err := tx.ExecContext(ctx, `
            INSERT INTO approval_action (request_id, step_no, action, actor_user_id, comment, acted_at)
            VALUES (?, 0, ?, ?, ?, ?)`, o.id, approval.ActionWithdraw, actor, withdrawComment, now); err != nil {
			return n, err
		}
		if err := audit.Write(ctx, tx, a.entry(audit.ActionApprovalWithdraw, "approval_request", o.id,
			"お試し用のデータを消したため、申請を取り下げにしました", nil)); err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}

// RetainedNotice は、消せずに残る発行済みの帳票の説明（入れる前の注意・消したあとの結果に出す）。
const RetainedNotice = "発行した帳票（確定した見積・納品書・発行した請求書・返還請求書）は、あとから消せません。" +
	"お客様に渡した内容の記録を、法律で決まった期間残すためです（アプリもデータベースも断ります）。" +
	"すっかり元に戻したいときは、お試し用のデータを入れる前のバックアップから戻すか、" +
	"データベースを作り直してください。"

func removeMessage(r *RemoveResult) string {
	var b strings.Builder
	if r.total() == 0 {
		b.WriteString("消せるお試し用のデータは見つかりませんでした（すでに消してあります）。\n")
	} else {
		b.WriteString("お試し用のデータを消しました。\n")
		fmt.Fprintf(&b, "・お客様 %d件、見積 %d件、受注 %d件、請求書 %d件、入金 %d件\n",
			r.Customers, r.Quotes, r.Orders, r.Invoices, r.Payments)
		fmt.Fprintf(&b, "・案件 %d件（工程 %d件）、品目 %d件\n", r.Projects, r.Tasks, r.Items)
		fmt.Fprintf(&b, "・部署 %d件、社員 %d件、ユーザー %d件、承認ルート %d件\n", r.Departments, r.Employees, r.Users, r.Routes)
		if r.Withdrawn > 0 {
			fmt.Fprintf(&b, "お試しの伝票などにかかる申請 %d件を取り下げました。\n", r.Withdrawn)
		}
		if r.RealItemUses > 0 {
			fmt.Fprintf(&b, "本物の品目を、お試しの案件で使った記録が %d件あります。在庫の数は戻していません。"+
				"必要なら、在庫の画面でその記録を取り消してください。\n", r.RealItemUses)
		}
	}
	if r.Retained.Documents() > 0 {
		fmt.Fprintf(&b, "お試しで発行した帳票（%s）は残しました。%s\n", r.Retained.Note(), RetainedNotice)
		if n := r.Retained.Orders + r.Retained.Payments + r.Retained.Customers; n > 0 {
			fmt.Fprintf(&b, "残る帳票からたどれるように、お客様 %d件・受注 %d件・入金 %d件も残しています（売上の集計にも入ります）。\n",
				r.Retained.Customers, r.Retained.Orders, r.Retained.Payments)
		}
	}
	b.WriteString("実際に入力されたデータは残っています。使うようにした機能はそのままです。\n")
	b.WriteString("伝票番号は、同じ番号を二度使わないよう、お試しで使った番号を飛ばして続きから付けます。")
	return b.String()
}

// without は、ids から drop に入っているものを除いた並びを返す。
func without(ids, drop []int64) []int64 {
	if len(drop) == 0 {
		return ids
	}
	skip := make(map[int64]bool, len(drop))
	for _, id := range drop {
		skip[id] = true
	}
	out := make([]int64, 0, len(ids))
	for _, id := range ids {
		if !skip[id] {
			out = append(out, id)
		}
	}
	return out
}

// idList は ID の並びを、SQL の IN ( … ) の中身と引数にする。空なら NULL（何にも一致しない）。
func idList(ids []int64) (string, []any) {
	if len(ids) == 0 {
		return "NULL", nil
	}
	args := make([]any, len(ids))
	for i, id := range ids {
		args[i] = id
	}
	return strings.TrimSuffix(strings.Repeat("?,", len(ids)), ","), args
}

// strList は文字列の並びを、SQL の IN ( … ) の中身と引数にする。
func strList(vs []string) (string, []any) {
	if len(vs) == 0 {
		return "NULL", nil
	}
	args := make([]any, len(vs))
	for i, v := range vs {
		args[i] = v
	}
	return strings.TrimSuffix(strings.Repeat("?,", len(vs)), ","), args
}

func queryIDs(ctx context.Context, q store.Queryer, query string, args ...any) ([]int64, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}
