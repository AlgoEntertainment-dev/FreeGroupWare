// Package opsscope は、ものづくり・管理の記録（案件・工程・原価・在庫・備品・車両・クレーム）を
// 「その人が扱ってよい範囲」に絞り込む条件を作る。
//
// 範囲は、役割の権限ごとの広さ（自分のみ・自部署・自部署と配下・全社）と、記録の「部署」・自分とのつながりで決まる。
// 決まりは販売の伝票（internal/salesscope）と同じ:
//
//   - 全社         … すべて
//   - 自部署・配下 … 部署が見られる部署のもの、部署が決まらないもの（全社共通）、自分のもの
//   - 自分のみ     … 自分のもの（全社共通のものも含めない）
//
// 記録の「部署」と「自分のもの」は、種類ごとに次のとおり（部署の列を持たない種類は、ひも付く社員の部署で判定する）。
//
//   - 案件（Project）      … 担当部署（department_id）。自分のもの＝責任者・作成者・工程の担当者
//   - 備品（Equipment）    … 管理する人の部署。自分のもの＝管理する人・作成者・借りた（借りている）人
//   - 車両（Vehicle）      … 部署を持たない（全社共通）。自分のもの＝運転の記録がある・予約した車
//   - 運転の記録（VehicleLog） … 運転した人の部署。自分のもの＝運転した人・記録した人
//   - 品目（Item）         … 部署を持たない（全社共通）。自分のもの＝登録した人
//   - クレーム（Claim）    … 担当者の部署（無ければ受け付けた人の部署）。自分のもの＝担当者・受け付けた人・作成者
//
// 工程・原価・作業時間・在庫の増減・点検などは、親の記録（案件・品目・備品）の条件を使う（呼ぶ側で親の表を結合する）。
//
// 条件は SQL の WHERE 句に必ず入れる。取得してから絞り込まない（rbac と同じ方針）。
// 権限が無い場合や、範囲を渡し忘れた場合（ゼロ値）の Access は何も見せない。
package opsscope

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	"gyomu/app/internal/rbac"
	"gyomu/app/internal/store"
)

// Kind は範囲を当てる記録の種類（表の名前）。
type Kind string

// 範囲を当てる記録の種類。
const (
	Project    Kind = "project"
	Equipment  Kind = "equipment"
	Vehicle    Kind = "vehicle"
	VehicleLog Kind = "vehicle_log"
	Item       Kind = "item"
	Claim      Kind = "claim"
)

// Label は種類の表示名を返す。
func (k Kind) Label() string {
	switch k {
	case Project:
		return "案件"
	case Equipment:
		return "備品"
	case Vehicle:
		return "車両"
	case VehicleLog:
		return "運転の記録"
	case Item:
		return "品目"
	case Claim:
		return "クレーム"
	}
	return string(k)
}

// Valid は既知の種類かを返す。
func (k Kind) Valid() bool { return k.Label() != string(k) }

// Access は、ある権限で扱えるものづくり・管理の記録の範囲。ゼロ値は「何も扱えない」。
type Access struct {
	granted    bool
	all        bool
	own        bool    // 自分のもの
	shared     bool    // 部署が決まらないもの（全社共通）
	depts      []int64 // 見られる部署
	userID     int64
	employeeID *int64
	ownDept    *int64
}

// Full は全社の範囲を返す。業務の内部処理とテストで使う。
func Full() Access { return Access{granted: true, all: true} }

// None は何も扱えない範囲を返す（ゼロ値と同じ）。
func None() Access { return Access{} }

// For は、ログイン中の人がその権限で扱える範囲を返す。権限が無ければ None。
//
// 部署の決まっていない人は、自部署・配下の範囲では「全社共通のものと自分のもの」だけを扱える（販売の伝票と同じ）。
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

// OwnDepartment は、その人の部署（無ければ nil）を返す。
func (a Access) OwnDepartment() *int64 { return a.ownDept }

// AllowsAssign は、記録の部署を dept（nil は全社共通）にしてよいかを返す（販売の伝票の担当部署と同じ決まり）。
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

// AssignableDepartments は、記録の部署に選べる部署を返す。all が true なら全部署を選べる。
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

var aliasRE = regexp.MustCompile(`^[a-z_][a-z0-9_]*$`)

// Clause は、別名 alias の表（k の種類）を範囲に絞る条件式とバインド引数を返す。
//
// alias は呼び出し側がリテラルで渡すこと（利用者の入力を渡さない）。
// 戻り値は常に空でない条件式なので、呼び出し側はそのまま AND でつなげられる。
// 内側の別名は ox_ で始め、外側の別名と重ならないようにしている。
func (a Access) Clause(k Kind, alias string) (string, []any) {
	if !aliasRE.MatchString(alias) || !k.Valid() {
		panic(fmt.Sprintf("opsscope: 不正な指定です（%s %s）", k, alias))
	}
	if !a.granted {
		return "1=0", nil
	}
	if a.all {
		return "1=1", nil
	}
	dept := deptExpr(k, alias)
	var parts []string
	var args []any
	if len(a.depts) > 0 && dept != "" {
		parts = append(parts, dept+" IN ("+placeholders(len(a.depts))+")")
		for _, id := range a.depts {
			args = append(args, id)
		}
	}
	if a.shared {
		if dept == "" {
			// 部署を持たない種類は、どれも全社共通
			parts = append(parts, "1=1")
		} else {
			parts = append(parts, dept+" IS NULL")
		}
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

// deptExpr は、記録の部署を表す式（部署を持たない種類は空）。NULL は「部署が決まらない（全社共通）」。
func deptExpr(k Kind, alias string) string {
	switch k {
	case Project:
		return alias + ".department_id"
	case Equipment:
		return "(SELECT ox_em.department_id FROM employee ox_em WHERE ox_em.id = " + alias + ".manager_employee_id)"
	case VehicleLog:
		return "(SELECT ox_ld.department_id FROM employee ox_ld WHERE ox_ld.id = " + alias + ".employee_id)"
	case Claim:
		return "COALESCE((SELECT ox_ca.department_id FROM employee ox_ca WHERE ox_ca.id = " + alias + ".assignee_employee_id)," +
			" (SELECT ox_cr.department_id FROM employee ox_cr WHERE ox_cr.id = " + alias + ".received_by_employee_id))"
	}
	return ""
}

// ownClause は「自分のもの」の条件。社員にひも付いていない人は、作成者（利用者）だけで判定する。
func ownClause(k Kind, alias string, userID int64, employeeID *int64) (string, []any) {
	emp := int64(-1)
	if employeeID != nil {
		emp = *employeeID
	}
	switch k {
	case Project:
		return "(" + alias + ".created_by = ? OR " + alias + ".manager_employee_id = ? OR EXISTS (SELECT 1 FROM process_task ox_pt" +
				" WHERE ox_pt.project_id = " + alias + ".id AND ox_pt.deleted_at IS NULL AND ox_pt.assignee_employee_id = ?))",
			[]any{userID, emp, emp}
	case Equipment:
		return "(" + alias + ".created_by = ? OR " + alias + ".manager_employee_id = ? OR EXISTS (SELECT 1 FROM equipment_loan ox_el" +
				" WHERE ox_el.equipment_id = " + alias + ".id AND ox_el.employee_id = ?))",
			[]any{userID, emp, emp}
	case Vehicle:
		return "(EXISTS (SELECT 1 FROM vehicle_log ox_vl WHERE ox_vl.vehicle_id = " + alias + ".id AND ox_vl.deleted_at IS NULL" +
				" AND (ox_vl.employee_id = ? OR ox_vl.created_by = ?))" +
				" OR EXISTS (SELECT 1 FROM schedule_event ox_ve WHERE ox_ve.vehicle_id = " + alias + ".id AND ox_ve.deleted_at IS NULL" +
				" AND (ox_ve.owner_employee_id = ? OR ox_ve.created_by = ?)))",
			[]any{emp, userID, emp, userID}
	case VehicleLog:
		return "(" + alias + ".employee_id = ? OR " + alias + ".created_by = ?)", []any{emp, userID}
	case Item:
		return alias + ".created_by = ?", []any{userID}
	case Claim:
		return "(" + alias + ".created_by = ? OR " + alias + ".assignee_employee_id = ? OR " + alias + ".received_by_employee_id = ?)",
			[]any{userID, emp, emp}
	}
	return "1=0", nil
}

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
// ほかの機能の画面（作業時間・在庫・経費・クレームなど）に載せる案件の番号を、見てよい行だけ出すのに使う。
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

// WorkLogClause は、作業時間の記録（別名 alias）を見てよい条件を返す。
//
//   - 本人の記録は、いつも見られる（案件の番号と名前も。自分で記録したもの）
//   - ほかの人の記録は、作業の記録の権限の範囲（logs。社員の部署）に入り、かつ案件を見る権限の範囲（projects）に入る案件のものだけ
//
// empAlias は記録の社員（employee）、projAlias は記録の案件（project）の別名で、呼ぶ側が結合する。どれもリテラルで渡すこと。
func WorkLogClause(logs rbac.Visibility, projects Access, alias, empAlias, projAlias string) (string, []any) {
	for _, al := range []string{alias, empAlias, projAlias} {
		if !aliasRE.MatchString(al) {
			panic(fmt.Sprintf("opsscope: 不正な別名です（%s）", al))
		}
	}
	self := int64(-1)
	if logs.EmployeeID != nil {
		self = *logs.EmployeeID
	}
	vc, va := logs.DepartmentFilter(empAlias+".department_id", empAlias+".id")
	pc, pa := projects.Clause(Project, projAlias)
	args := append([]any{self}, va...)
	args = append(args, pa...)
	return "(" + alias + ".employee_id = ? OR (" + vc + " AND " + pc + "))", args
}

func placeholders(n int) string {
	return strings.TrimSuffix(strings.Repeat("?,", n), ",")
}
