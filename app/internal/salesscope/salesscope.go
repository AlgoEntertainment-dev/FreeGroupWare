// Package salesscope は、販売のデータ（お客様・見積・受注・納品・請求・入金）を
// 「その人が扱ってよい範囲」に絞り込む条件を作る。
//
// 範囲は、役割の権限ごとの広さ（自分のみ・自部署・自部署と配下・全社）と、
// 伝票の「担当部署」（department_id）・担当者・作成者で決まる。
//
//   - 全社         … すべて
//   - 自部署・配下 … 担当部署が見られる部署のもの、担当部署を決めていないもの（全社共通）、
//     自分が担当者・作成者のもの
//   - 自分のみ     … 自分が担当者・作成者のもの（全社共通のものも含めない）
//
// 条件は SQL の WHERE 句に必ず入れる。取得してから絞り込まない（rbac と同じ方針）。
// 権限が無い場合や、範囲を渡し忘れた場合（ゼロ値）の Access は何も見せない。
package salesscope

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"gyomu/app/internal/rbac"
	"gyomu/app/internal/store"
)

// Kind は販売のデータの種類（テーブル名）。
type Kind string

// 販売のデータの種類。
const (
	Customer Kind = "customer"
	Quote    Kind = "quote"
	Order    Kind = "sales_order"
	Delivery Kind = "delivery"
	Invoice  Kind = "invoice"
	Payment  Kind = "payment"
)

// Label は種類の表示名を返す。
func (k Kind) Label() string {
	switch k {
	case Customer:
		return "お客様"
	case Quote:
		return "見積"
	case Order:
		return "受注"
	case Delivery:
		return "納品"
	case Invoice:
		return "請求書"
	case Payment:
		return "入金"
	}
	return string(k)
}

// Valid は既知の種類かを返す。
func (k Kind) Valid() bool { return k.Label() != string(k) }

// Access は、ある権限で扱える販売のデータの範囲。ゼロ値は「何も扱えない」。
type Access struct {
	granted    bool
	all        bool
	own        bool    // 自分が担当者・作成者のもの
	shared     bool    // 担当部署を決めていないもの（全社共通）
	depts      []int64 // 見られる部署
	userID     int64
	employeeID *int64
	ownDept    *int64
}

// Full は全社の範囲を返す。業務の内部処理（承認の反映など）とテストで使う。
func Full() Access { return Access{granted: true, all: true} }

// None は何も扱えない範囲を返す（ゼロ値と同じ）。
func None() Access { return Access{} }

// SharedOnly は、担当部署を決めていないもの（全社共通）だけの範囲を返す。
func SharedOnly() Access { return Access{granted: true, shared: true} }

// PickCustomers は、ほかの機能（クレーム・案件など）でお客様を選ぶときに選べる範囲を返す。
//
// お客様を見る権限があればその範囲。無ければ全社共通のお客様だけ
// （ほかの部署のお客様の名前が、選択肢から分からないようにするため）。
func PickCustomers(ctx context.Context, q store.Queryer, p *rbac.Principal) (Access, error) {
	if p != nil && p.Has(rbac.PermCustomerRead) {
		return For(ctx, q, p, rbac.PermCustomerRead)
	}
	return SharedOnly(), nil
}

// PickOrders は、ほかの機能（案件・クレームなど）で受注を選ぶ・ひも付けるときに選べる範囲を返す。
// 受注を見る権限が無ければ何も選べない。
func PickOrders(ctx context.Context, q store.Queryer, p *rbac.Principal) (Access, error) {
	return For(ctx, q, p, rbac.PermOrderRead)
}

// For は、ログイン中の人がその権限で扱える範囲を返す。権限が無ければ None。
func For(ctx context.Context, q store.Queryer, p *rbac.Principal, perm string) (Access, error) {
	if p == nil {
		return None(), nil
	}
	scope, ok := p.Can(perm)
	if !ok {
		return None(), nil
	}
	a := Access{granted: true, userID: p.UserID, employeeID: p.EmployeeID, ownDept: p.DepartmentID}
	switch scope {
	case rbac.ScopeAll:
		a.all = true
	case rbac.ScopeSelf:
		a.own = true
	case rbac.ScopeDepartment, rbac.ScopeDepartmentTree:
		a.own, a.shared = true, true
		if p.DepartmentID != nil {
			v, err := p.Resolve(ctx, q, scope)
			if err != nil {
				return None(), err
			}
			a.depts = append([]int64{}, v.DepartmentIDs...)
		}
	default:
		return None(), fmt.Errorf("不正な範囲です: %q", scope)
	}
	return a, nil
}

// Granted は権限があるか（何かしら扱えるか）を返す。
func (a Access) Granted() bool { return a.granted }

// IsAll は全社の範囲かを返す。
func (a Access) IsAll() bool { return a.granted && a.all }

var aliasRE = regexp.MustCompile(`^[a-z_][a-z0-9_]*$`)

// Clause は、別名 alias の表（k の種類）を範囲に絞る条件式とバインド引数を返す。
//
// alias は呼び出し側がリテラルで渡すこと（利用者の入力を渡さない）。
// 戻り値は常に空でない条件式なので、呼び出し側はそのまま AND でつなげられる。
func (a Access) Clause(k Kind, alias string) (string, []any) {
	if !aliasRE.MatchString(alias) || !k.Valid() {
		panic(fmt.Sprintf("salesscope: 不正な指定です（%s %s）", k, alias))
	}
	if !a.granted {
		return "1=0", nil
	}
	if a.all {
		return "1=1", nil
	}
	var parts []string
	var args []any
	if len(a.depts) > 0 {
		parts = append(parts, alias+".department_id IN ("+placeholders(len(a.depts))+")")
		for _, id := range a.depts {
			args = append(args, id)
		}
	}
	if a.shared {
		parts = append(parts, alias+".department_id IS NULL")
	}
	if a.own {
		c, ca := ownClause(k, alias, a.userID, a.employeeID)
		parts = append(parts, c)
		args = append(args, ca...)
	}
	if len(parts) == 0 {
		return "1=0", nil
	}
	return "(" + strings.Join(parts, " OR ") + ")", args
}

// ownClause は「自分が担当者・作成者のもの」の条件。
//
// 担当者の欄が無い伝票（納品・請求・入金）は、元になった受注（入金は充当した請求書）の担当者・作成者でも判定する。
// 内側の別名は sx_ で始め、外側の別名と重ならないようにしている。
func ownClause(k Kind, alias string, userID int64, employeeID *int64) (string, []any) {
	staffOrCreator := func(al string) (string, []any) {
		if employeeID != nil {
			return "(" + al + ".staff_employee_id = ? OR " + al + ".created_by = ?)", []any{*employeeID, userID}
		}
		return al + ".created_by = ?", []any{userID}
	}
	switch k {
	case Customer, Quote, Order:
		return staffOrCreator(alias)
	case Delivery:
		c, ca := staffOrCreator("sx_o")
		return "(" + alias + ".created_by = ? OR " + alias + ".order_id IN (SELECT sx_o.id FROM sales_order sx_o WHERE " + c + "))",
			append([]any{userID}, ca...)
	case Invoice:
		c, ca := staffOrCreator("sx_o")
		return "(" + alias + ".created_by = ? OR " + alias + ".id IN (SELECT sx_l.invoice_id FROM invoice_line sx_l" +
				" JOIN sales_order sx_o ON sx_o.id = sx_l.order_id WHERE " + c + "))",
			append([]any{userID}, ca...)
	case Payment:
		c, ca := ownClause(Invoice, "sx_i", userID, employeeID)
		return "(" + alias + ".created_by = ? OR " + alias + ".id IN (SELECT sx_a.payment_id FROM payment_allocation sx_a" +
				" JOIN invoice sx_i ON sx_i.id = sx_a.invoice_id WHERE " + c + "))",
			append([]any{userID}, ca...)
	}
	return "1=0", nil
}

// AllowsAssign は、伝票の担当部署を dept（nil は全社共通）にしてよいかを返す。
//
//   - 全社 … どの部署でも、全社共通でもよい
//   - 自部署・配下 … 見られる部署か、全社共通
//   - 自分のみ … 自分の部署か、全社共通
func (a Access) AllowsAssign(dept *int64) bool {
	if !a.granted {
		return false
	}
	if a.all || dept == nil {
		return true
	}
	for _, id := range a.depts {
		if id == *dept {
			return true
		}
	}
	return a.own && a.ownDept != nil && *a.ownDept == *dept
}

// AssignableDepartments は、担当部署に選べる部署を返す。all が true なら全部署を選べる。
func (a Access) AssignableDepartments() (all bool, ids []int64) {
	if !a.granted {
		return false, nil
	}
	if a.all {
		return true, nil
	}
	seen := map[int64]bool{}
	for _, id := range a.depts {
		if !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	if a.own && a.ownDept != nil && !seen[*a.ownDept] {
		ids = append(ids, *a.ownDept)
	}
	return false, ids
}

// OwnDepartment は、その人の部署（無ければ nil）を返す。
func (a Access) OwnDepartment() *int64 { return a.ownDept }

// CanSee は、記録 id が範囲に入るかを返す。記録が無い・削除済みなら false。
func CanSee(ctx context.Context, q store.Queryer, k Kind, id int64, a Access) (bool, error) {
	clause, args := a.Clause(k, "x")
	var n int
	err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM `+string(k)+` x WHERE x.id = ? AND x.deleted_at IS NULL AND `+clause,
		append([]any{id}, args...)...).Scan(&n)
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

// VisibleIDs は、ids の記録のうち範囲に入るもの（削除済みを除く）の ID を返す。
// ほかの機能の画面（案件・クレーム・在庫の引当など）に載せる伝票の番号を、見てよい行だけ出すのに使う。
func VisibleIDs(ctx context.Context, q store.Queryer, k Kind, ids []int64, a Access) (map[int64]bool, error) {
	out := map[int64]bool{}
	seen := map[int64]bool{}
	var idArgs []any
	for _, id := range ids {
		if !seen[id] {
			seen[id] = true
			idArgs = append(idArgs, id)
		}
	}
	if len(idArgs) == 0 || !a.granted {
		return out, nil
	}
	clause, args := a.Clause(k, "x")
	rows, err := q.QueryContext(ctx, `SELECT x.id FROM `+string(k)+` x WHERE x.deleted_at IS NULL AND x.id IN (`+
		placeholders(len(idArgs))+`) AND `+clause, append(idArgs, args...)...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out[id] = true
	}
	return out, rows.Err()
}

// DepartmentOf は、記録の担当部署を返す（全社共通なら nil）。記録が無ければ store.ErrNotFound。
func DepartmentOf(ctx context.Context, q store.Queryer, k Kind, id int64) (*int64, error) {
	if !k.Valid() {
		return nil, fmt.Errorf("salesscope: 不正な種類です: %s", k)
	}
	var dept sql.NullInt64
	err := q.QueryRowContext(ctx, `SELECT department_id FROM `+string(k)+` WHERE id = ? AND deleted_at IS NULL`, id).Scan(&dept)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, store.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if !dept.Valid {
		return nil, nil
	}
	v := dept.Int64
	return &v, nil
}

func placeholders(n int) string {
	return strings.TrimSuffix(strings.Repeat("?,", n), ",")
}
