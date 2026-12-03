package trash

// ごみ箱に入れる種類（通常の削除）の決まり。
//
//   - 戻す（Restore）: 関係するもの（部署・お客様・案件など）が残っているか・同じ番号やコード・名前の重なり・部屋と車の予約の重なり・
//     ログインできるアカウントの上限を確かめてから、deleted_at を消す。一緒にごみ箱へ入れたもの（案件の工程など）も戻す
//   - 完全削除（Purge）: 行と、持ち物の子の行（案件の工程・資料の版・お客様の担当者など）を物理的に消す（DELETE。検索の索引は、
//     ほかの版が置いたトリガが消したことを拾う）。持ち物でない関連データ（伝票・承認の記録・打刻など）が残るときは消さずに *Blocked を返す。
//     操作履歴・受け取りの検査の記録・承認の記録・請求書の発行の記録は消さない
//   - 外部キーの制約は外さない（知らない表から指されていれば、DB が止め、ごみ箱に残す）

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"gyomu/app/internal/biz"
	"gyomu/app/internal/modules"
	"gyomu/app/internal/rbac"
	"gyomu/app/internal/storagequota"
	"gyomu/app/internal/store"
	"gyomu/app/internal/timeutil"
)

// ごみ箱の種類の鍵（元の表の名前と同じ。操作履歴の target_type とも同じ）。
const (
	KindCustomer         = "customer"
	KindCustomerContact  = "customer_contact"
	KindEmployee         = "employee"
	KindDepartment       = "department"
	KindUser             = "app_user"
	KindScheduleEvent    = "schedule_event"
	KindRoom             = "room"
	KindBoardPost        = "board_post"
	KindProject          = "project"
	KindTask             = "process_task"
	KindWorkLog          = "work_log"
	KindCostEntry        = "cost_entry"
	KindLaborRate        = "labor_rate"
	KindExpense          = "expense_claim"
	KindEquipment        = "equipment"
	KindVehicle          = "vehicle"
	KindVehicleLog       = "vehicle_log"
	KindClaim            = "claim"
	KindDocument         = "document"
	KindDocumentFolder   = "document_folder"
	KindDocumentCategory = "document_category"
	KindLink             = "link"
	KindLinkCategory     = "link_category"
	KindAttachment       = "attachment"
	KindApprovalRoute    = "approval_route"
	// KindElectronicTransaction は電子取引データ（電子帳簿保存法 7 条）。
	// 保存期間のあいだは完全削除を断る
	KindElectronicTransaction = "electronic_transaction"
)

func allKinds() []*Kind {
	return append(trashKinds(), otherKinds()...)
}

// ---------------------------------------------------------------------------
// 小さな道具
// ---------------------------------------------------------------------------

func count(ctx context.Context, q store.Queryer, query string, args ...any) (int, error) {
	var n int
	err := q.QueryRowContext(ctx, query, args...).Scan(&n)
	return n, err
}

func texts(ctx context.Context, q store.Queryer, query string, args ...any) ([]string, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var s sql.NullString
		if err := rows.Scan(&s); err != nil {
			return nil, err
		}
		if s.Valid && strings.TrimSpace(s.String) != "" {
			out = append(out, s.String)
		}
	}
	return out, rows.Err()
}

func idList(ctx context.Context, q store.Queryer, query string, args ...any) ([]int64, error) {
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

func exec(ctx context.Context, tx *sql.Tx, query string, args ...any) error {
	_, err := tx.ExecContext(ctx, query, args...)
	return err
}

// isLive は、表 table に、消していない行 id があるか。
func isLive(ctx context.Context, q store.Queryer, table string, id int64) (bool, error) {
	n, err := count(ctx, q, `SELECT COUNT(*) FROM `+table+` WHERE id = ? AND deleted_at IS NULL`, id)
	return n > 0, err
}

// restoreRefused は、戻せない理由（409）。
func restoreRefused(reason, remedy string) error {
	return biz.State(CodeRestoreBlocked, reason, remedy)
}

// needLive は、関係するもの（what）が残っていなければ、戻せないとする（parent が無ければ確かめない）。
func needLive(ctx context.Context, tx *sql.Tx, table string, parent sql.NullInt64, what string) error {
	if !parent.Valid {
		return nil
	}
	ok, err := isLive(ctx, tx, table, parent.Int64)
	if err != nil {
		return err
	}
	if !ok {
		return restoreRefused(what+"がごみ箱にある（または削除されている）ため、戻せません。", "先に"+what+"を戻してから、もう一度戻してください。")
	}
	return nil
}

// undelete は、元の行の deleted_at を消す（行が無い・すでに戻っていれば、戻せない）。
func undelete(ctx context.Context, tx *sql.Tx, query string, args ...any) error {
	res, err := tx.ExecContext(ctx, query, args...)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return restoreRefused("元の記録が見つからないため、戻せません（すでに戻っているか、消えています）。", "ごみ箱を読み込み直してください。")
	}
	return nil
}

// ref は、完全削除を止める関連データ（query は ?1 に元の ID を 1 つ受け取る COUNT）。
type ref struct {
	label string
	query string
}

// blockers は、関連データが残っていれば *Blocked を返す。
func blockers(ctx context.Context, tx *sql.Tx, what string, id int64, refs []ref) error {
	var parts []string
	for _, r := range refs {
		n, err := count(ctx, tx, r.query, id)
		if err != nil {
			return err
		}
		if n > 0 {
			parts = append(parts, fmt.Sprintf("%s %d 件", r.label, n))
		}
	}
	if len(parts) == 0 {
		return nil
	}
	return &Blocked{Reason: fmt.Sprintf("%sを指している記録（%s）が残っているため、完全には消せません。関連データはそのまま残します。",
		what, strings.Join(parts, "・"))}
}

// rel は、削除の前に出す関連データ（count は ?1 に元の ID を 1 つ受け取る COUNT、examples は例の名前・3 件まで）。
type rel struct {
	label    string
	effect   string
	note     string
	count    string
	examples string
}

func related(ctx context.Context, q store.Queryer, id int64, specs []rel) ([]Related, error) {
	out := []Related{}
	for _, s := range specs {
		n, err := count(ctx, q, s.count, id)
		if err != nil {
			return nil, err
		}
		if n == 0 {
			continue
		}
		r := Related{Label: s.label, Count: n, Effect: s.effect, Note: s.note}
		if s.examples != "" {
			if r.Examples, err = texts(ctx, q, s.examples, id); err != nil {
				return nil, err
			}
		}
		out = append(out, r)
	}
	return out, nil
}

func relatedFn(specs ...rel) func(ctx context.Context, q store.Queryer, id int64) ([]Related, error) {
	return func(ctx context.Context, q store.Queryer, id int64) ([]Related, error) {
		return related(ctx, q, id, specs)
	}
}

func attachmentsRel(owner string) rel {
	return rel{label: "添付ファイル", effect: EffectTogether, note: "完全に削除すると、添付ファイル（実体）も消えます。",
		count:    `SELECT COUNT(*) FROM attachment WHERE owner_type = '` + owner + `' AND owner_id = ?1 AND deleted_at IS NULL`,
		examples: `SELECT original_name FROM attachment WHERE owner_type = '` + owner + `' AND owner_id = ?1 AND deleted_at IS NULL ORDER BY id LIMIT 3`}
}

func uid(env *Env) any {
	if env.Actor.UserID > 0 {
		return env.Actor.UserID
	}
	return nil
}

// ---------------------------------------------------------------------------
// ごみ箱の種類
// ---------------------------------------------------------------------------

func trashKinds() []*Kind {
	return []*Kind{
		customerKind(), contactKind(), employeeKind(), departmentKind(), userKind(),
		scheduleEventKind(), roomKind(), boardPostKind(),
		projectKind(), taskKind(), workLogKind(), costEntryKind(), laborRateKind(), expenseKind(),
		equipmentKind(), vehicleKind(), vehicleLogKind(), claimKind(),
		documentKind(), documentFolderKind(), documentCategoryKind(), linkKind(), linkCategoryKind(), attachmentKind(),
		approvalRouteKind(), electronicTransactionKind(),
	}
}

func customerKind() *Kind {
	return &Kind{
		Key: KindCustomer, Label: "お客様", Class: ClassTrash, Table: "customer", Module: modules.Customer,
		ReadPerm: rbac.PermCustomerRead, DeletePerm: rbac.PermCustomerDelete,
		ListPath: "/customers", RecordPath: "/customers/%d", Origin: "お客様の一覧",
		AttachmentOwner: "customer", PurgeOrder: 60,
		Doc:          Doc{Search: "○", Restore: "○", Purge: "条件つき"},
		Alternatives: []Alternative{{Label: "取引をやめる（「取引中」のチェックを外す）", Description: "記録は残したまま、選択肢に出なくなります。", Path: "/customers/%d/edit"}},
		Related: relatedFn(
			rel{label: "先方の担当者", effect: EffectTogether, note: "お客様と一緒に見えなくなります（戻すと一緒に戻ります）。",
				count:    `SELECT COUNT(*) FROM customer_contact WHERE customer_id = ?1 AND deleted_at IS NULL`,
				examples: `SELECT name FROM customer_contact WHERE customer_id = ?1 AND deleted_at IS NULL ORDER BY id LIMIT 3`},
			rel{label: "対応履歴", effect: EffectTogether,
				count: `SELECT COUNT(*) FROM customer_activity WHERE customer_id = ?1 AND deleted_at IS NULL`},
			attachmentsRel("customer"),
			rel{label: "案件", effect: EffectRemain, note: "案件は残ります（お客様の名前は出なくなります）。",
				count:    `SELECT COUNT(*) FROM project WHERE customer_id = ?1 AND deleted_at IS NULL`,
				examples: `SELECT project_no || ' ' || name FROM project WHERE customer_id = ?1 AND deleted_at IS NULL ORDER BY id LIMIT 3`},
			rel{label: "クレーム", effect: EffectRemain,
				count: `SELECT COUNT(*) FROM claim WHERE customer_id = ?1 AND deleted_at IS NULL`},
			rel{label: "見積・受注・納品・請求・入金", effect: EffectBlocks, note: "取引の記録があるお客様は削除できません。",
				count: `SELECT (SELECT COUNT(*) FROM quote WHERE customer_id = ?1 AND deleted_at IS NULL)
                     + (SELECT COUNT(*) FROM sales_order WHERE customer_id = ?1 AND deleted_at IS NULL)
                     + (SELECT COUNT(*) FROM delivery WHERE customer_id = ?1 AND deleted_at IS NULL)
                     + (SELECT COUNT(*) FROM invoice WHERE customer_id = ?1 AND deleted_at IS NULL)
                     + (SELECT COUNT(*) FROM payment WHERE customer_id = ?1 AND deleted_at IS NULL)`},
		),
		Restore: func(ctx context.Context, tx *sql.Tx, it *Item, env *Env) error {
			var code string
			var dept sql.NullInt64
			if err := tx.QueryRowContext(ctx, `SELECT code, department_id FROM customer WHERE id = ?`, it.RecordID).Scan(&code, &dept); err != nil {
				return notFoundOnRestore(err)
			}
			if n, err := count(ctx, tx, `SELECT COUNT(*) FROM customer WHERE code = ? AND deleted_at IS NULL AND id <> ?`, code, it.RecordID); err != nil {
				return err
			} else if n > 0 {
				return restoreRefused(fmt.Sprintf("同じ顧客コード「%s」のお客様が、ほかに登録されています。", code),
					"先に、そのお客様の顧客コードを変えてから戻してください。")
			}
			if err := needLive(ctx, tx, "department", dept, "担当部署"); err != nil {
				return err
			}
			return undelete(ctx, tx, `UPDATE customer SET deleted_at = NULL, updated_at = ?, updated_by = ?, version = version + 1
                WHERE id = ? AND deleted_at IS NOT NULL`, env.Now, uid(env), it.RecordID)
		},
		Purge: func(ctx context.Context, tx *sql.Tx, it *Item, env *Env) error {
			if err := blockers(ctx, tx, "このお客様", it.RecordID, []ref{
				{"見積", `SELECT COUNT(*) FROM quote WHERE customer_id = ?1`},
				{"受注", `SELECT COUNT(*) FROM sales_order WHERE customer_id = ?1`},
				{"納品", `SELECT COUNT(*) FROM delivery WHERE customer_id = ?1`},
				{"請求書", `SELECT COUNT(*) FROM invoice WHERE customer_id = ?1`},
				{"入金", `SELECT COUNT(*) FROM payment WHERE customer_id = ?1`},
				{"案件", `SELECT COUNT(*) FROM project WHERE customer_id = ?1`},
				{"クレーム", `SELECT COUNT(*) FROM claim WHERE customer_id = ?1`},
			}); err != nil {
				return err
			}
			contacts, err := idList(ctx, tx, `SELECT id FROM customer_contact WHERE customer_id = ?`, it.RecordID)
			if err != nil {
				return err
			}
			if err := exec(ctx, tx, `DELETE FROM customer_activity WHERE customer_id = ?`, it.RecordID); err != nil {
				return err
			}
			if err := exec(ctx, tx, `DELETE FROM customer_contact WHERE customer_id = ?`, it.RecordID); err != nil {
				return err
			}
			env.PurgedTogether(KindCustomerContact, contacts...)
			return exec(ctx, tx, `DELETE FROM customer WHERE id = ?`, it.RecordID)
		},
	}
}

func contactKind() *Kind {
	return &Kind{
		Key: KindCustomerContact, Label: "お客様の担当者", Class: ClassTrash, Table: "customer_contact", Module: modules.Customer,
		ReadPerm: rbac.PermCustomerRead, DeletePerm: rbac.PermCustomerUpdate,
		ListPath: "/customers", Origin: "お客様の担当者", PurgeOrder: 50,
		Doc: Doc{Search: "△（お客様の項目として）", Restore: "○", Purge: "条件つき"},
		Related: relatedFn(
			rel{label: "見積・受注の先方の担当者", effect: EffectRemain, note: "見積・受注の記録には、名前が残ります。",
				count: `SELECT (SELECT COUNT(*) FROM quote WHERE contact_id = ?1) + (SELECT COUNT(*) FROM sales_order WHERE contact_id = ?1)`},
		),
		Restore: func(ctx context.Context, tx *sql.Tx, it *Item, env *Env) error {
			var cust sql.NullInt64
			if err := tx.QueryRowContext(ctx, `SELECT customer_id FROM customer_contact WHERE id = ?`, it.RecordID).Scan(&cust); err != nil {
				return notFoundOnRestore(err)
			}
			if err := needLive(ctx, tx, "customer", cust, "お客様"); err != nil {
				return err
			}
			return undelete(ctx, tx, `UPDATE customer_contact SET deleted_at = NULL, updated_at = ?, updated_by = ?, version = version + 1
                WHERE id = ? AND deleted_at IS NOT NULL`, env.Now, uid(env), it.RecordID)
		},
		Purge: func(ctx context.Context, tx *sql.Tx, it *Item, env *Env) error {
			if err := blockers(ctx, tx, "この担当者", it.RecordID, []ref{
				{"見積", `SELECT COUNT(*) FROM quote WHERE contact_id = ?1`},
				{"受注", `SELECT COUNT(*) FROM sales_order WHERE contact_id = ?1`},
				{"対応履歴", `SELECT COUNT(*) FROM customer_activity WHERE contact_id = ?1`},
			}); err != nil {
				return err
			}
			return exec(ctx, tx, `DELETE FROM customer_contact WHERE id = ?`, it.RecordID)
		},
	}
}

// employeeRefs は、社員を指す記録（完全削除を止める。勤怠の打刻は法令で保存が要る記録で、消せない）。
var employeeRefs = []ref{
	{"ログインユーザー", `SELECT COUNT(*) FROM app_user WHERE employee_id = ?1`},
	{"勤怠の打刻", `SELECT COUNT(*) FROM attendance_punch WHERE employee_id = ?1`},
	{"勤怠の記録", `SELECT COUNT(*) FROM attendance_day WHERE employee_id = ?1`},
	{"勤怠の締め", `SELECT COUNT(*) FROM attendance_month WHERE employee_id = ?1`},
	{"勤怠の修正の申請", `SELECT COUNT(*) FROM attendance_correction WHERE employee_id = ?1`},
	{"残業の上限のお知らせ", `SELECT COUNT(*) FROM attendance_overtime_alert WHERE employee_id = ?1`},
	{"休暇の付与", `SELECT COUNT(*) FROM leave_grant WHERE employee_id = ?1`},
	{"休暇の申請", `SELECT COUNT(*) FROM leave_request WHERE employee_id = ?1`},
	{"作業時間の記録", `SELECT COUNT(*) FROM work_log WHERE employee_id = ?1`},
	{"経費", `SELECT COUNT(*) FROM expense_claim WHERE employee_id = ?1`},
	{"備品の貸出", `SELECT COUNT(*) FROM equipment_loan WHERE employee_id = ?1`},
	{"管理する備品", `SELECT COUNT(*) FROM equipment WHERE manager_employee_id = ?1`},
	{"運転の記録", `SELECT COUNT(*) FROM vehicle_log WHERE employee_id = ?1`},
	{"担当のお客様・見積・受注", `SELECT (SELECT COUNT(*) FROM customer WHERE staff_employee_id = ?1)
        + (SELECT COUNT(*) FROM quote WHERE staff_employee_id = ?1) + (SELECT COUNT(*) FROM sales_order WHERE staff_employee_id = ?1)`},
	{"お客様の対応履歴", `SELECT COUNT(*) FROM customer_activity WHERE employee_id = ?1`},
	{"担当の案件", `SELECT COUNT(*) FROM project WHERE manager_employee_id = ?1`},
	{"担当の工程", `SELECT COUNT(*) FROM process_task WHERE assignee_employee_id = ?1`},
	{"クレーム", `SELECT COUNT(*) FROM claim WHERE received_by_employee_id = ?1 OR assignee_employee_id = ?1`},
	{"クレームの対応", `SELECT COUNT(*) FROM claim_action WHERE employee_id = ?1`},
	{"予定", `SELECT COUNT(*) FROM schedule_event WHERE owner_employee_id = ?1`},
	{"予定の参加", `SELECT COUNT(*) FROM schedule_attendee WHERE employee_id = ?1`},
	{"期限通知", `SELECT COUNT(*) FROM deadline_item WHERE assignee_employee_id = ?1`},
}

func employeeKind() *Kind {
	return &Kind{
		Key: KindEmployee, Label: "社員", Class: ClassTrash, Table: "employee", Module: modules.Employee,
		ReadPerm: rbac.PermEmployeeRead, DeletePerm: rbac.PermEmployeeDelete,
		ListPath: "/employees", Origin: "社員名簿", AttachmentOwner: "employee", PurgeOrder: 80,
		Doc:          Doc{Search: "○", Restore: "○", Purge: "条件つき"},
		Alternatives: []Alternative{{Label: "在籍状態を「退職」にする", Description: "記録は残したまま、在籍の一覧から外れます。", Path: "/employees"}},
		Related: relatedFn(
			rel{label: "ログインユーザー", effect: EffectBlocks, note: "紐づいたログインユーザーがいる社員は削除できません。",
				count:    `SELECT COUNT(*) FROM app_user WHERE employee_id = ?1 AND deleted_at IS NULL`,
				examples: `SELECT login_id FROM app_user WHERE employee_id = ?1 AND deleted_at IS NULL LIMIT 3`},
			rel{label: "勤怠の記録", effect: EffectRemain, note: "勤怠の記録は法令で保存が要るため、消えずに残ります。",
				count: `SELECT COUNT(*) FROM attendance_day WHERE employee_id = ?1`},
			rel{label: "休暇の申請", effect: EffectRemain, count: `SELECT COUNT(*) FROM leave_request WHERE employee_id = ?1`},
			rel{label: "作業時間の記録", effect: EffectRemain, count: `SELECT COUNT(*) FROM work_log WHERE employee_id = ?1 AND deleted_at IS NULL`},
			rel{label: "経費", effect: EffectRemain, count: `SELECT COUNT(*) FROM expense_claim WHERE employee_id = ?1 AND deleted_at IS NULL`},
			rel{label: "担当の工程", effect: EffectRemain, count: `SELECT COUNT(*) FROM process_task WHERE assignee_employee_id = ?1 AND deleted_at IS NULL`},
			rel{label: "予定", effect: EffectRemain, count: `SELECT COUNT(*) FROM schedule_event WHERE owner_employee_id = ?1 AND deleted_at IS NULL`},
			rel{label: "労務費の単価", effect: EffectTogether, note: "完全に削除すると、単価も消えます。",
				count: `SELECT COUNT(*) FROM labor_rate WHERE employee_id = ?1 AND deleted_at IS NULL`},
			attachmentsRel("employee"),
		),
		Restore: func(ctx context.Context, tx *sql.Tx, it *Item, env *Env) error {
			var no string
			var dept sql.NullInt64
			if err := tx.QueryRowContext(ctx, `SELECT employee_no, department_id FROM employee WHERE id = ?`, it.RecordID).Scan(&no, &dept); err != nil {
				return notFoundOnRestore(err)
			}
			if n, err := count(ctx, tx, `SELECT COUNT(*) FROM employee WHERE employee_no = ? AND deleted_at IS NULL AND id <> ?`, no, it.RecordID); err != nil {
				return err
			} else if n > 0 {
				return restoreRefused(fmt.Sprintf("同じ社員番号「%s」の社員が、ほかに登録されています。", no), "先に、その社員の社員番号を変えてから戻してください。")
			}
			if err := needLive(ctx, tx, "department", dept, "所属の部署"); err != nil {
				return err
			}
			return undelete(ctx, tx, `UPDATE employee SET deleted_at = NULL, updated_at = ?, updated_by = ?, version = version + 1
                WHERE id = ? AND deleted_at IS NOT NULL`, env.Now, uid(env), it.RecordID)
		},
		Purge: func(ctx context.Context, tx *sql.Tx, it *Item, env *Env) error {
			if err := blockers(ctx, tx, "この社員", it.RecordID, employeeRefs); err != nil {
				return err
			}
			rates, err := idList(ctx, tx, `SELECT id FROM labor_rate WHERE employee_id = ?`, it.RecordID)
			if err != nil {
				return err
			}
			if err := exec(ctx, tx, `DELETE FROM labor_rate WHERE employee_id = ?`, it.RecordID); err != nil {
				return err
			}
			env.PurgedTogether(KindLaborRate, rates...)
			return exec(ctx, tx, `DELETE FROM employee WHERE id = ?`, it.RecordID)
		},
	}
}

func departmentKind() *Kind {
	return &Kind{
		Key: KindDepartment, Label: "部署", Class: ClassTrash, Table: "department",
		ReadPerm: rbac.PermDepartmentRead, DeletePerm: rbac.PermDepartmentDelete,
		ListPath: "/departments", Origin: "部署の一覧", PurgeOrder: 90,
		Doc: Doc{Search: "○", Restore: "○", Purge: "条件つき"},
		Related: relatedFn(
			rel{label: "所属する社員", effect: EffectBlocks, note: "社員が所属している部署は削除できません。",
				count:    `SELECT COUNT(*) FROM employee WHERE department_id = ?1 AND deleted_at IS NULL`,
				examples: `SELECT last_name || ' ' || first_name FROM employee WHERE department_id = ?1 AND deleted_at IS NULL ORDER BY id LIMIT 3`},
			rel{label: "配下の部署", effect: EffectBlocks,
				count:    `SELECT COUNT(*) FROM department WHERE parent_id = ?1 AND deleted_at IS NULL`,
				examples: `SELECT name FROM department WHERE parent_id = ?1 AND deleted_at IS NULL ORDER BY id LIMIT 3`},
			rel{label: "部署あての共有資料・リンク", effect: EffectRemain,
				count: `SELECT (SELECT COUNT(*) FROM document_target WHERE department_id = ?1) + (SELECT COUNT(*) FROM link_target WHERE department_id = ?1)`},
			rel{label: "部署の予定・掲示板", effect: EffectRemain,
				count: `SELECT (SELECT COUNT(*) FROM schedule_event WHERE department_id = ?1 AND deleted_at IS NULL)
                     + (SELECT COUNT(*) FROM board_post WHERE department_id = ?1 AND deleted_at IS NULL)`},
		),
		Restore: func(ctx context.Context, tx *sql.Tx, it *Item, env *Env) error {
			var code string
			var parent sql.NullInt64
			if err := tx.QueryRowContext(ctx, `SELECT code, parent_id FROM department WHERE id = ?`, it.RecordID).Scan(&code, &parent); err != nil {
				return notFoundOnRestore(err)
			}
			if n, err := count(ctx, tx, `SELECT COUNT(*) FROM department WHERE code = ? AND deleted_at IS NULL AND id <> ?`, code, it.RecordID); err != nil {
				return err
			} else if n > 0 {
				return restoreRefused(fmt.Sprintf("同じ部署コード「%s」の部署が、ほかに登録されています。", code), "先に、その部署の部署コードを変えてから戻してください。")
			}
			if err := needLive(ctx, tx, "department", parent, "上位の部署"); err != nil {
				return err
			}
			return undelete(ctx, tx, `UPDATE department SET deleted_at = NULL, updated_at = ?, updated_by = ?, version = version + 1
                WHERE id = ? AND deleted_at IS NOT NULL`, env.Now, uid(env), it.RecordID)
		},
		Purge: func(ctx context.Context, tx *sql.Tx, it *Item, env *Env) error {
			if err := blockers(ctx, tx, "この部署", it.RecordID, []ref{
				{"社員", `SELECT COUNT(*) FROM employee WHERE department_id = ?1`},
				{"配下の部署", `SELECT COUNT(*) FROM department WHERE parent_id = ?1`},
				{"予定", `SELECT COUNT(*) FROM schedule_event WHERE department_id = ?1`},
				{"掲示板の投稿", `SELECT COUNT(*) FROM board_post WHERE department_id = ?1`},
				{"案件", `SELECT COUNT(*) FROM project WHERE department_id = ?1`},
				{"承認ルート", `SELECT COUNT(*) FROM approval_route_step WHERE approver_department_id = ?1`},
				{"申請", `SELECT COUNT(*) FROM approval_request WHERE requester_dept_id = ?1`},
				{"共有資料のフォルダ", `SELECT COUNT(*) FROM document_folder WHERE department_id = ?1`},
				{"部署あての共有資料", `SELECT COUNT(*) FROM document_target WHERE department_id = ?1`},
				{"部署あてのリンク", `SELECT COUNT(*) FROM link_target WHERE department_id = ?1`},
				{"お知らせの宛先", `SELECT COUNT(*) FROM notification_rule_target WHERE department_id = ?1`},
				{"販売の記録（お客様・見積・受注・納品・請求・入金）", `SELECT (SELECT COUNT(*) FROM customer WHERE department_id = ?1)
                    + (SELECT COUNT(*) FROM quote WHERE department_id = ?1) + (SELECT COUNT(*) FROM sales_order WHERE department_id = ?1)
                    + (SELECT COUNT(*) FROM delivery WHERE department_id = ?1) + (SELECT COUNT(*) FROM invoice WHERE department_id = ?1)
                    + (SELECT COUNT(*) FROM payment WHERE department_id = ?1)`},
			}); err != nil {
				return err
			}
			return exec(ctx, tx, `DELETE FROM department WHERE id = ?`, it.RecordID)
		},
	}
}

func userKind() *Kind {
	return &Kind{
		Key: KindUser, Label: "ログインユーザー", Class: ClassTrash, Table: "app_user",
		ReadPerm: rbac.PermUserRead, DeletePerm: rbac.PermUserDelete,
		ListPath: "/settings/users", Origin: "ユーザーの一覧", PurgeOrder: 70,
		Doc:          Doc{Search: "△（申請・掲示板・社内メールの項目として）", Restore: "○", Purge: "条件つき"},
		Alternatives: []Alternative{{Label: "利用を無効にする", Description: "ログインできなくなります。記録は残ります。", Path: "/settings/users"}},
		Related: relatedFn(
			rel{label: "申請", effect: EffectRemain, note: "申請・承認の記録は残ります。",
				count: `SELECT COUNT(*) FROM approval_request WHERE requester_user_id = ?1`},
			rel{label: "承認の担当", effect: EffectRemain,
				count: `SELECT COUNT(*) FROM approval_assignee WHERE user_id = ?1 AND acted_at IS NULL`},
		),
		Restore: func(ctx context.Context, tx *sql.Tx, it *Item, env *Env) error {
			var login string
			var emp sql.NullInt64
			if err := tx.QueryRowContext(ctx, `SELECT login_id, employee_id FROM app_user WHERE id = ?`, it.RecordID).Scan(&login, &emp); err != nil {
				return notFoundOnRestore(err)
			}
			if n, err := count(ctx, tx, `SELECT COUNT(*) FROM app_user WHERE login_id = ? AND deleted_at IS NULL AND id <> ?`, login, it.RecordID); err != nil {
				return err
			} else if n > 0 {
				return restoreRefused(fmt.Sprintf("同じログイン ID「%s」のユーザーが、ほかに登録されています。", login),
					"先に、そのユーザーのログイン ID を変えるか削除してから戻してください。")
			}
			if emp.Valid {
				if err := needLive(ctx, tx, "employee", emp, "紐づいた社員"); err != nil {
					return err
				}
				if n, err := count(ctx, tx, `SELECT COUNT(*) FROM app_user WHERE employee_id = ? AND deleted_at IS NULL AND id <> ?`, emp.Int64, it.RecordID); err != nil {
					return err
				} else if n > 0 {
					return restoreRefused("紐づいた社員は、いまはほかのユーザーと紐づいています。", "先に、そのユーザーの紐づけを外してから戻してください。")
				}
			}
			// 戻しても、人数で断らない（人数の上限は無い）
			active := it.PriorInt("is_active", 1)
			return undelete(ctx, tx, `UPDATE app_user SET deleted_at = NULL, is_active = ?, updated_at = ?, updated_by = ?, version = version + 1
                WHERE id = ? AND deleted_at IS NOT NULL`, active, env.Now, uid(env), it.RecordID)
		},
		Purge: func(ctx context.Context, tx *sql.Tx, it *Item, env *Env) error {
			if err := blockers(ctx, tx, "このユーザー", it.RecordID, []ref{
				{"申請", `SELECT COUNT(*) FROM approval_request WHERE requester_user_id = ?1`},
				{"承認の記録", `SELECT COUNT(*) FROM approval_action WHERE actor_user_id = ?1 OR on_behalf_of_user_id = ?1`},
				{"承認の担当", `SELECT COUNT(*) FROM approval_assignee WHERE user_id = ?1`},
				{"代理承認の設定", `SELECT COUNT(*) FROM approval_delegation WHERE from_user_id = ?1 OR to_user_id = ?1`},
				{"承認ルート", `SELECT COUNT(*) FROM approval_route_step WHERE approver_user_id = ?1`},
				{"付けた添付ファイル", `SELECT COUNT(*) FROM attachment WHERE uploaded_by = ?1`},
				{"請求書の発行の記録", `SELECT COUNT(*) FROM invoice_issue_log WHERE acted_by = ?1`},
				{"発行した帳票の記録", `SELECT (SELECT COUNT(*) FROM sales_document_snapshot WHERE created_by = ?1)
                 + (SELECT COUNT(*) FROM sales_document_link WHERE created_by = ?1)
                 + (SELECT COUNT(*) FROM credit_note WHERE created_by = ?1)
                 + (SELECT COUNT(*) FROM order_ack WHERE created_by = ?1)
                 + (SELECT COUNT(*) FROM receipt WHERE created_by = ?1)`},
				{"お知らせの宛先", `SELECT COUNT(*) FROM notification_rule_target WHERE user_id = ?1`},
				{"AI の上限の変更", `SELECT COUNT(*) FROM ai_user_limit WHERE updated_by = ?1 AND user_id <> ?1`},
			}); err != nil {
				return err
			}
			for _, q := range []string{
				`DELETE FROM user_session WHERE user_id = ?`,
				`DELETE FROM board_read WHERE user_id = ?`,
				`DELETE FROM ai_user_limit WHERE user_id = ?`,
			} {
				if err := exec(ctx, tx, q, it.RecordID); err != nil {
					return err
				}
			}
			return exec(ctx, tx, `DELETE FROM app_user WHERE id = ?`, it.RecordID)
		},
	}
}

func scheduleEventKind() *Kind {
	return &Kind{
		Key: KindScheduleEvent, Label: "予定", Class: ClassTrash, Table: "schedule_event", Module: modules.Schedule,
		ReadPerm: rbac.PermScheduleRead, DeletePerm: rbac.PermScheduleCreate,
		ListPath: "/schedule", Origin: "予定", PurgeOrder: 30,
		Doc: Doc{Search: "○", Restore: "○", Purge: "○"},
		Related: relatedFn(
			rel{label: "参加者", effect: EffectTogether, count: `SELECT COUNT(*) FROM schedule_attendee WHERE event_id = ?1`},
			rel{label: "くり返しのうち 1 回分だけ変えた予定", effect: EffectTogether,
				count: `SELECT COUNT(*) FROM schedule_event WHERE series_id = ?1 AND deleted_at IS NULL`},
		),
		Restore: func(ctx context.Context, tx *sql.Tx, it *Item, env *Env) error {
			var dept, room, vehicle sql.NullInt64
			if err := tx.QueryRowContext(ctx, `SELECT department_id, room_id, vehicle_id FROM schedule_event WHERE id = ?`, it.RecordID).
				Scan(&dept, &room, &vehicle); err != nil {
				return notFoundOnRestore(err)
			}
			if err := needLive(ctx, tx, "department", dept, "予定の部署"); err != nil {
				return err
			}
			if err := needLive(ctx, tx, "room", room, "予約した部屋"); err != nil {
				return err
			}
			if err := needLive(ctx, tx, "vehicle", vehicle, "予約した車"); err != nil {
				return err
			}
			children := it.PriorIDs("series_children")
			if env.Hooks.ScheduleConflicts != nil {
				for _, id := range append([]int64{it.RecordID}, children...) {
					if err := env.Hooks.ScheduleConflicts(ctx, tx, id); err != nil {
						return err
					}
				}
			}
			if err := undelete(ctx, tx, `UPDATE schedule_event SET deleted_at = NULL, updated_at = ?, updated_by = ?, version = version + 1
                WHERE id = ? AND deleted_at IS NOT NULL`, env.Now, uid(env), it.RecordID); err != nil {
				return err
			}
			for _, id := range children {
				if err := exec(ctx, tx, `UPDATE schedule_event SET deleted_at = NULL, updated_at = ?, updated_by = ?, version = version + 1
                    WHERE id = ? AND series_id = ? AND deleted_at IS NOT NULL`, env.Now, uid(env), id, it.RecordID); err != nil {
					return err
				}
			}
			return nil
		},
		Purge: func(ctx context.Context, tx *sql.Tx, it *Item, env *Env) error {
			children, err := idList(ctx, tx, `SELECT id FROM schedule_event WHERE series_id = ?`, it.RecordID)
			if err != nil {
				return err
			}
			for _, id := range append(append([]int64{}, children...), it.RecordID) {
				if err := exec(ctx, tx, `DELETE FROM schedule_attendee WHERE event_id = ?`, id); err != nil {
					return err
				}
				if err := exec(ctx, tx, `DELETE FROM schedule_event_skip WHERE event_id = ?`, id); err != nil {
					return err
				}
			}
			if err := exec(ctx, tx, `DELETE FROM schedule_event WHERE series_id = ?`, it.RecordID); err != nil {
				return err
			}
			env.PurgedTogether(KindScheduleEvent, children...)
			return exec(ctx, tx, `DELETE FROM schedule_event WHERE id = ?`, it.RecordID)
		},
	}
}

func roomKind() *Kind {
	return &Kind{
		Key: KindRoom, Label: "会議室", Class: ClassTrash, Table: "room", Module: modules.Room,
		ReadPerm: rbac.PermScheduleRead, DeletePerm: rbac.PermRoomManage,
		ListPath: "/rooms", Origin: "会議室の一覧", PurgeOrder: 85,
		Doc:          Doc{Search: "○", Restore: "○", Purge: "条件つき"},
		Alternatives: []Alternative{{Label: "「使わない」にする", Description: "予約の画面に出なくなります。予約の記録は残ります。", Path: "/rooms"}},
		Related: relatedFn(
			rel{label: "予約の記録", effect: EffectRemain, note: "過去の予約は、予定の記録として残ります。",
				count: `SELECT COUNT(*) FROM schedule_event WHERE room_id = ?1 AND deleted_at IS NULL`},
		),
		Restore: func(ctx context.Context, tx *sql.Tx, it *Item, env *Env) error {
			return undelete(ctx, tx, `UPDATE room SET deleted_at = NULL, is_active = ?, updated_at = ?, version = version + 1
                WHERE id = ? AND deleted_at IS NOT NULL`, it.PriorInt("is_active", 1), env.Now, it.RecordID)
		},
		Purge: func(ctx context.Context, tx *sql.Tx, it *Item, env *Env) error {
			if err := blockers(ctx, tx, "この部屋", it.RecordID, []ref{
				{"予約の記録（過去の予約を含む）", `SELECT COUNT(*) FROM schedule_event WHERE room_id = ?1`},
			}); err != nil {
				return err
			}
			return exec(ctx, tx, `DELETE FROM room WHERE id = ?`, it.RecordID)
		},
	}
}

func boardPostKind() *Kind {
	return &Kind{
		Key: KindBoardPost, Label: "掲示板の投稿", Class: ClassTrash, Table: "board_post", Module: modules.Board,
		ReadPerm: rbac.PermBoardRead, DeletePerm: rbac.PermBoardCreate,
		ListPath: "/board", RecordPath: "/board/%d", Origin: "掲示板", NotificationSource: "board_post", PurgeOrder: 30,
		Doc: Doc{Search: "○", Restore: "○", Purge: "○"},
		Related: relatedFn(
			rel{label: "読んだ人の記録", effect: EffectPurged, count: `SELECT COUNT(*) FROM board_read WHERE post_id = ?1`},
		),
		Restore: func(ctx context.Context, tx *sql.Tx, it *Item, env *Env) error {
			var dept sql.NullInt64
			if err := tx.QueryRowContext(ctx, `SELECT department_id FROM board_post WHERE id = ?`, it.RecordID).Scan(&dept); err != nil {
				return notFoundOnRestore(err)
			}
			if err := needLive(ctx, tx, "department", dept, "あての部署"); err != nil {
				return err
			}
			return undelete(ctx, tx, `UPDATE board_post SET deleted_at = NULL, updated_at = ?, updated_by = ?, version = version + 1
                WHERE id = ? AND deleted_at IS NOT NULL`, env.Now, uid(env), it.RecordID)
		},
		Purge: func(ctx context.Context, tx *sql.Tx, it *Item, env *Env) error {
			if err := exec(ctx, tx, `DELETE FROM board_read WHERE post_id = ?`, it.RecordID); err != nil {
				return err
			}
			return exec(ctx, tx, `DELETE FROM board_post WHERE id = ?`, it.RecordID)
		},
	}
}

func projectKind() *Kind {
	return &Kind{
		Key: KindProject, Label: "案件", Class: ClassTrash, Table: "project", Module: modules.Project,
		ReadPerm: rbac.PermProjectRead, DeletePerm: rbac.PermProjectDelete,
		ListPath: "/projects", RecordPath: "/projects/%d", Origin: "案件の一覧", PurgeOrder: 55,
		Doc:          Doc{Search: "○", Restore: "○", Purge: "条件つき"},
		Alternatives: []Alternative{{Label: "状態を「中止」にする", Description: "記録は残したまま、終わった案件として扱います。", Path: "/projects/%d"}},
		Related: relatedFn(
			rel{label: "工程", effect: EffectTogether, note: "案件と一緒にごみ箱へ入ります（戻すと一緒に戻ります）。",
				count:    `SELECT COUNT(*) FROM process_task WHERE project_id = ?1 AND deleted_at IS NULL`,
				examples: `SELECT name FROM process_task WHERE project_id = ?1 AND deleted_at IS NULL ORDER BY sort_order, id LIMIT 3`},
			rel{label: "クレーム", effect: EffectRemain, count: `SELECT COUNT(*) FROM claim WHERE project_id = ?1 AND deleted_at IS NULL`},
			rel{label: "在庫・作業時間・経費・原価の記録", effect: EffectBlocks, note: "原価に関わる記録がある案件は削除できません（中止にします）。",
				count: `SELECT (SELECT COUNT(*) FROM stock_move WHERE project_id = ?1) + (SELECT COUNT(*) FROM stock_allocation WHERE project_id = ?1)
                     + (SELECT COUNT(*) FROM work_log WHERE project_id = ?1 AND deleted_at IS NULL)
                     + (SELECT COUNT(*) FROM cost_entry WHERE project_id = ?1 AND deleted_at IS NULL)
                     + (SELECT COUNT(*) FROM expense_line WHERE project_id = ?1)`},
		),
		Restore: func(ctx context.Context, tx *sql.Tx, it *Item, env *Env) error {
			var order, cust, dept sql.NullInt64
			if err := tx.QueryRowContext(ctx, `SELECT source_order_id, customer_id, department_id FROM project WHERE id = ?`, it.RecordID).
				Scan(&order, &cust, &dept); err != nil {
				return notFoundOnRestore(err)
			}
			if order.Valid {
				if n, err := count(ctx, tx, `SELECT COUNT(*) FROM project WHERE source_order_id = ? AND deleted_at IS NULL AND id <> ?`, order.Int64, it.RecordID); err != nil {
					return err
				} else if n > 0 {
					return restoreRefused("同じ受注から作った案件が、ほかにあります（1 つの受注から作れる案件は 1 つです）。", "先に、そちらの案件を確かめてください。")
				}
			}
			if err := needLive(ctx, tx, "customer", cust, "お客様"); err != nil {
				return err
			}
			if err := needLive(ctx, tx, "department", dept, "担当部署"); err != nil {
				return err
			}
			if err := undelete(ctx, tx, `UPDATE project SET deleted_at = NULL, updated_at = ?, updated_by = ?, version = version + 1
                WHERE id = ? AND deleted_at IS NOT NULL`, env.Now, uid(env), it.RecordID); err != nil {
				return err
			}
			for _, id := range it.PriorIDs("tasks") {
				if err := exec(ctx, tx, `UPDATE process_task SET deleted_at = NULL, updated_at = ?, updated_by = ?, version = version + 1
                    WHERE id = ? AND project_id = ? AND deleted_at IS NOT NULL`, env.Now, uid(env), id, it.RecordID); err != nil {
					return err
				}
			}
			return nil
		},
		Purge: func(ctx context.Context, tx *sql.Tx, it *Item, env *Env) error {
			if err := blockers(ctx, tx, "この案件", it.RecordID, []ref{
				{"在庫の出し入れ", `SELECT COUNT(*) FROM stock_move WHERE project_id = ?1`},
				{"在庫の引当", `SELECT COUNT(*) FROM stock_allocation WHERE project_id = ?1`},
				{"作業時間の記録（ごみ箱の中のものを含む）", `SELECT COUNT(*) FROM work_log WHERE project_id = ?1`},
				{"原価（ごみ箱の中のものを含む）", `SELECT COUNT(*) FROM cost_entry WHERE project_id = ?1`},
				{"経費の明細", `SELECT COUNT(*) FROM expense_line WHERE project_id = ?1`},
				{"クレーム", `SELECT COUNT(*) FROM claim WHERE project_id = ?1`},
			}); err != nil {
				return err
			}
			tasks, err := idList(ctx, tx, `SELECT id FROM process_task WHERE project_id = ?`, it.RecordID)
			if err != nil {
				return err
			}
			for _, id := range tasks {
				if err := exec(ctx, tx, `DELETE FROM deadline_item WHERE source = 'process_end' AND source_id = ?`, id); err != nil {
					return err
				}
			}
			if err := exec(ctx, tx, `DELETE FROM process_task WHERE project_id = ?`, it.RecordID); err != nil {
				return err
			}
			env.PurgedTogether(KindTask, tasks...)
			return exec(ctx, tx, `DELETE FROM project WHERE id = ?`, it.RecordID)
		},
	}
}

func taskKind() *Kind {
	return &Kind{
		Key: KindTask, Label: "作業工程", Class: ClassTrash, Table: "process_task", Module: modules.Process,
		ReadPerm: rbac.PermTaskRead, DeletePerm: rbac.PermTaskUpdate,
		ListPath: "/process", Origin: "作業工程表", DeadlineSources: []string{"process_end"}, PurgeOrder: 40,
		Doc:          Doc{Search: "○", Restore: "○", Purge: "条件つき"},
		Alternatives: []Alternative{{Label: "進み具合を 100% にして完了にする", Path: "/process"}},
		Related: relatedFn(
			rel{label: "作業時間の記録", effect: EffectBlocks, note: "作業の記録がある工程は削除できません。",
				count: `SELECT COUNT(*) FROM work_log WHERE task_id = ?1 AND deleted_at IS NULL`},
		),
		Restore: func(ctx context.Context, tx *sql.Tx, it *Item, env *Env) error {
			var project sql.NullInt64
			if err := tx.QueryRowContext(ctx, `SELECT project_id FROM process_task WHERE id = ?`, it.RecordID).Scan(&project); err != nil {
				return notFoundOnRestore(err)
			}
			if err := needLive(ctx, tx, "project", project, "案件"); err != nil {
				return err
			}
			return undelete(ctx, tx, `UPDATE process_task SET deleted_at = NULL, updated_at = ?, updated_by = ?, version = version + 1
                WHERE id = ? AND deleted_at IS NOT NULL`, env.Now, uid(env), it.RecordID)
		},
		Purge: func(ctx context.Context, tx *sql.Tx, it *Item, env *Env) error {
			if err := blockers(ctx, tx, "この工程", it.RecordID, []ref{
				{"作業時間の記録（ごみ箱の中のものを含む）", `SELECT COUNT(*) FROM work_log WHERE task_id = ?1`},
			}); err != nil {
				return err
			}
			return exec(ctx, tx, `DELETE FROM process_task WHERE id = ?`, it.RecordID)
		},
	}
}

func workLogKind() *Kind {
	return &Kind{
		Key: KindWorkLog, Label: "作業時間の記録", Class: ClassTrash, Table: "work_log", Module: modules.Cost,
		ReadPerm: rbac.PermWorkLog, DeletePerm: rbac.PermWorkLog,
		ListPath: "/work-logs", Origin: "作業時間の記録", PurgeOrder: 10,
		Doc: Doc{Search: "○", Restore: "○", Purge: "○"},
		Related: func(ctx context.Context, q store.Queryer, id int64) ([]Related, error) {
			return []Related{{Label: "案件の原価・粗利の集計（労務費）", Count: 1, Effect: EffectRemain,
				Note: "削除すると集計から外れ、戻すと集計に戻ります。"}}, nil
		},
		Restore: func(ctx context.Context, tx *sql.Tx, it *Item, env *Env) error {
			var emp, project int64
			var task sql.NullInt64
			var date string
			var minutes int
			if err := tx.QueryRowContext(ctx, `SELECT employee_id, project_id, task_id, work_date, minutes FROM work_log WHERE id = ?`, it.RecordID).
				Scan(&emp, &project, &task, &date, &minutes); err != nil {
				return notFoundOnRestore(err)
			}
			if err := needLive(ctx, tx, "project", sql.NullInt64{Int64: project, Valid: true}, "案件"); err != nil {
				return err
			}
			if err := needLive(ctx, tx, "process_task", task, "工程"); err != nil {
				return err
			}
			if env.Hooks.WorkLogDay != nil {
				if err := env.Hooks.WorkLogDay(ctx, tx, emp, date, minutes); err != nil {
					return err
				}
			}
			return undelete(ctx, tx, `UPDATE work_log SET deleted_at = NULL, version = version + 1 WHERE id = ? AND deleted_at IS NOT NULL`, it.RecordID)
		},
		Purge: func(ctx context.Context, tx *sql.Tx, it *Item, env *Env) error {
			return exec(ctx, tx, `DELETE FROM work_log WHERE id = ?`, it.RecordID)
		},
	}
}

func costEntryKind() *Kind {
	return &Kind{
		Key: KindCostEntry, Label: "原価（直接費）", Class: ClassTrash, Table: "cost_entry", Module: modules.Cost,
		ReadPerm: rbac.PermCostRead, DeletePerm: rbac.PermCostEntry,
		ListPath: "/cost", Origin: "案件の原価", PurgeOrder: 10,
		Doc: Doc{Search: "○", Restore: "○", Purge: "○"},
		Related: func(ctx context.Context, q store.Queryer, id int64) ([]Related, error) {
			return []Related{{Label: "案件の原価・粗利の集計", Count: 1, Effect: EffectRemain, Note: "削除すると集計から外れ、戻すと集計に戻ります。"}}, nil
		},
		Restore: func(ctx context.Context, tx *sql.Tx, it *Item, env *Env) error {
			var project sql.NullInt64
			if err := tx.QueryRowContext(ctx, `SELECT project_id FROM cost_entry WHERE id = ?`, it.RecordID).Scan(&project); err != nil {
				return notFoundOnRestore(err)
			}
			if err := needLive(ctx, tx, "project", project, "案件"); err != nil {
				return err
			}
			return undelete(ctx, tx, `UPDATE cost_entry SET deleted_at = NULL, version = version + 1 WHERE id = ? AND deleted_at IS NOT NULL`, it.RecordID)
		},
		Purge: func(ctx context.Context, tx *sql.Tx, it *Item, env *Env) error {
			return exec(ctx, tx, `DELETE FROM cost_entry WHERE id = ?`, it.RecordID)
		},
	}
}

func laborRateKind() *Kind {
	return &Kind{
		Key: KindLaborRate, Label: "労務費の単価", Class: ClassTrash, Table: "labor_rate", Module: modules.Cost,
		ReadPerm: rbac.PermLaborRate, DeletePerm: rbac.PermLaborRate,
		ListPath: "/cost", Origin: "労務費の単価", PurgeOrder: 10,
		Doc: Doc{Search: "×", Restore: "○", Purge: "○"},
		Related: func(ctx context.Context, q store.Queryer, id int64) ([]Related, error) {
			return []Related{{Label: "案件の原価・粗利の集計（労務費）", Count: 1, Effect: EffectRemain,
				Note: "削除すると、その日からの労務費は前の単価（無ければ標準の単価）で計算します。"}}, nil
		},
		Restore: func(ctx context.Context, tx *sql.Tx, it *Item, env *Env) error {
			var emp sql.NullInt64
			if err := tx.QueryRowContext(ctx, `SELECT employee_id FROM labor_rate WHERE id = ?`, it.RecordID).Scan(&emp); err != nil {
				return notFoundOnRestore(err)
			}
			if err := needLive(ctx, tx, "employee", emp, "社員"); err != nil {
				return err
			}
			return undelete(ctx, tx, `UPDATE labor_rate SET deleted_at = NULL WHERE id = ? AND deleted_at IS NOT NULL`, it.RecordID)
		},
		Purge: func(ctx context.Context, tx *sql.Tx, it *Item, env *Env) error {
			return exec(ctx, tx, `DELETE FROM labor_rate WHERE id = ?`, it.RecordID)
		},
	}
}

func expenseKind() *Kind {
	return &Kind{
		Key: KindExpense, Label: "経費", Class: ClassTrash, Table: "expense_claim", Module: modules.Expense,
		ReadPerm: rbac.PermExpenseRead, DeletePerm: rbac.PermExpenseCreate,
		ListPath: "/expenses", RecordPath: "/expenses/%d", Origin: "経費の一覧", AttachmentOwner: "expense_claim", PurgeOrder: 20,
		Doc:       Doc{Search: "○", Restore: "○", Purge: "○"},
		Finalized: expenseFinalized,
		Related: relatedFn(
			rel{label: "明細", effect: EffectTogether, count: `SELECT COUNT(*) FROM expense_line WHERE claim_id = ?1`},
			attachmentsRel("expense_claim"),
			rel{label: "申請・承認の記録", effect: EffectRemain, note: "申請・承認の記録は残ります。",
				count: `SELECT COUNT(*) FROM approval_request WHERE target_type = 'expense_request' AND target_id = ?1`},
		),
		Restore: func(ctx context.Context, tx *sql.Tx, it *Item, env *Env) error {
			var emp sql.NullInt64
			if err := tx.QueryRowContext(ctx, `SELECT employee_id FROM expense_claim WHERE id = ?`, it.RecordID).Scan(&emp); err != nil {
				return notFoundOnRestore(err)
			}
			if err := needLive(ctx, tx, "employee", emp, "申請した社員"); err != nil {
				return err
			}
			return undelete(ctx, tx, `UPDATE expense_claim SET deleted_at = NULL, updated_at = ?, updated_by = ?, version = version + 1
                WHERE id = ? AND deleted_at IS NOT NULL`, env.Now, uid(env), it.RecordID)
		},
		Purge: func(ctx context.Context, tx *sql.Tx, it *Item, env *Env) error {
			if err := exec(ctx, tx, `DELETE FROM expense_line WHERE claim_id = ?`, it.RecordID); err != nil {
				return err
			}
			return exec(ctx, tx, `DELETE FROM expense_claim WHERE id = ?`, it.RecordID)
		},
	}
}

// expenseFinalized は、削除できない経費（申請中・承認済み・精算済み・却下・差戻し）の理由と代わりの手続き。
func expenseFinalized(ctx context.Context, q store.Queryer, id int64) (*Refusal, error) {
	var status, no string
	err := q.QueryRowContext(ctx, `SELECT status, claim_no FROM expense_claim WHERE id = ?`, id).Scan(&status, &no)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	path := fmt.Sprintf("/expenses/%d", id)
	switch status {
	case "paid":
		return &Refusal{Reason: fmt.Sprintf("精算済みの経費（%s）は削除できません（支払った記録を残すため）。", no),
			Alternatives: []Alternative{{Label: "精算を取り消す", Description: "精算の権限の人が行います。精算待ち（承認済み）に戻ります。", Path: path}}}, nil
	case "approved":
		return &Refusal{Reason: fmt.Sprintf("承認済みの経費（%s）は削除できません。", no),
			Alternatives: []Alternative{{Label: "承認した人・管理者に相談する", Description: "承認を取り消す手続きは、承認の画面で行います。", Path: path}}}, nil
	case "pending":
		return &Refusal{Reason: fmt.Sprintf("申請中の経費（%s）は削除できません。", no),
			Alternatives: []Alternative{{Label: "申請を取り下げる", Description: "取り下げると、削除できます。", Path: path}}}, nil
	case "returned":
		return &Refusal{Reason: fmt.Sprintf("差戻しの経費（%s）は、先に取り下げてから削除します。", no),
			Alternatives: []Alternative{{Label: "申請を取り下げる", Path: path}}}, nil
	case "rejected":
		return &Refusal{Reason: fmt.Sprintf("却下された経費（%s）は、記録として残します（削除できません）。", no)}, nil
	}
	return nil, nil
}

func equipmentKind() *Kind {
	return &Kind{
		Key: KindEquipment, Label: "備品", Class: ClassTrash, Table: "equipment", Module: modules.Equipment,
		ReadPerm: rbac.PermEquipmentRead, DeletePerm: rbac.PermEquipmentManage,
		ListPath: "/equipment", RecordPath: "/equipment/%d", Origin: "備品の一覧",
		DeadlineSources: []string{"equipment_inspection"}, PurgeOrder: 60,
		Doc:          Doc{Search: "○", Restore: "○", Purge: "条件つき"},
		Alternatives: []Alternative{{Label: "状態を「廃棄」にする", Path: "/equipment/%d"}},
		Related: relatedFn(
			rel{label: "貸出の記録", effect: EffectPurged, note: "完全に削除すると、貸出の記録も消えます。",
				count: `SELECT COUNT(*) FROM equipment_loan WHERE equipment_id = ?1`},
			rel{label: "点検の記録", effect: EffectBlocks, note: "点検の記録は消せない記録のため、点検した備品は完全には消せません（ごみ箱に入れて見えなくできます）。",
				count: `SELECT COUNT(*) FROM equipment_inspection WHERE equipment_id = ?1`},
		),
		Restore: func(ctx context.Context, tx *sql.Tx, it *Item, env *Env) error {
			var code string
			if err := tx.QueryRowContext(ctx, `SELECT code FROM equipment WHERE id = ?`, it.RecordID).Scan(&code); err != nil {
				return notFoundOnRestore(err)
			}
			if n, err := count(ctx, tx, `SELECT COUNT(*) FROM equipment WHERE code = ? AND deleted_at IS NULL AND id <> ?`, code, it.RecordID); err != nil {
				return err
			} else if n > 0 {
				return restoreRefused(fmt.Sprintf("同じ備品コード「%s」の備品が、ほかに登録されています。", code), "先に、その備品のコードを変えてから戻してください。")
			}
			return undelete(ctx, tx, `UPDATE equipment SET deleted_at = NULL, updated_at = ?, updated_by = ?, version = version + 1
                WHERE id = ? AND deleted_at IS NOT NULL`, env.Now, uid(env), it.RecordID)
		},
		Purge: func(ctx context.Context, tx *sql.Tx, it *Item, env *Env) error {
			if err := blockers(ctx, tx, "この備品", it.RecordID, []ref{
				{"点検の記録（消せない記録）", `SELECT COUNT(*) FROM equipment_inspection WHERE equipment_id = ?1`},
			}); err != nil {
				return err
			}
			if err := exec(ctx, tx, `DELETE FROM equipment_loan WHERE equipment_id = ?`, it.RecordID); err != nil {
				return err
			}
			return exec(ctx, tx, `DELETE FROM equipment WHERE id = ?`, it.RecordID)
		},
	}
}

func vehicleKind() *Kind {
	return &Kind{
		Key: KindVehicle, Label: "車両", Class: ClassTrash, Table: "vehicle", Module: modules.Vehicle,
		ReadPerm: rbac.PermVehicleRead, DeletePerm: rbac.PermVehicleManage,
		ListPath: "/vehicles", RecordPath: "/vehicles/%d", Origin: "車両の一覧",
		DeadlineSources: []string{"vehicle_inspection", "vehicle_insurance"}, PurgeOrder: 60,
		Doc:          Doc{Search: "○", Restore: "○", Purge: "条件つき"},
		Alternatives: []Alternative{{Label: "「使わない」にする", Description: "予約の画面に出なくなります。記録は残ります。", Path: "/vehicles/%d"}},
		Related: relatedFn(
			rel{label: "運転の記録", effect: EffectTogether, note: "車と一緒に見えなくなります。完全に削除すると、運転の記録も消えます。",
				count: `SELECT COUNT(*) FROM vehicle_log WHERE vehicle_id = ?1 AND deleted_at IS NULL`},
			rel{label: "予約の記録", effect: EffectRemain, note: "過去の予約は、予定の記録として残ります。",
				count: `SELECT COUNT(*) FROM schedule_event WHERE vehicle_id = ?1 AND deleted_at IS NULL`},
		),
		Restore: func(ctx context.Context, tx *sql.Tx, it *Item, env *Env) error {
			return undelete(ctx, tx, `UPDATE vehicle SET deleted_at = NULL, is_active = ?, updated_at = ?, version = version + 1
                WHERE id = ? AND deleted_at IS NOT NULL`, it.PriorInt("is_active", 1), env.Now, it.RecordID)
		},
		Purge: func(ctx context.Context, tx *sql.Tx, it *Item, env *Env) error {
			if err := blockers(ctx, tx, "この車", it.RecordID, []ref{
				{"予約の記録（過去の予約を含む）", `SELECT COUNT(*) FROM schedule_event WHERE vehicle_id = ?1`},
			}); err != nil {
				return err
			}
			logs, err := idList(ctx, tx, `SELECT id FROM vehicle_log WHERE vehicle_id = ?`, it.RecordID)
			if err != nil {
				return err
			}
			if err := exec(ctx, tx, `DELETE FROM vehicle_log WHERE vehicle_id = ?`, it.RecordID); err != nil {
				return err
			}
			env.PurgedTogether(KindVehicleLog, logs...)
			return exec(ctx, tx, `DELETE FROM vehicle WHERE id = ?`, it.RecordID)
		},
	}
}

func vehicleLogKind() *Kind {
	return &Kind{
		Key: KindVehicleLog, Label: "運転の記録", Class: ClassTrash, Table: "vehicle_log", Module: modules.Vehicle,
		ReadPerm: rbac.PermVehicleRead, DeletePerm: rbac.PermVehicleManage,
		ListPath: "/vehicles", Origin: "車両の運転の記録", PurgeOrder: 10,
		Doc: Doc{Search: "○", Restore: "○", Purge: "○"},
		Related: func(ctx context.Context, q store.Queryer, id int64) ([]Related, error) {
			return []Related{{Label: "車の走行距離", Count: 1, Effect: EffectRemain, Note: "車の走行距離（メーター）は、削除しても戻しても変えません。"}}, nil
		},
		Restore: func(ctx context.Context, tx *sql.Tx, it *Item, env *Env) error {
			var vehicle sql.NullInt64
			if err := tx.QueryRowContext(ctx, `SELECT vehicle_id FROM vehicle_log WHERE id = ?`, it.RecordID).Scan(&vehicle); err != nil {
				return notFoundOnRestore(err)
			}
			if err := needLive(ctx, tx, "vehicle", vehicle, "車"); err != nil {
				return err
			}
			return undelete(ctx, tx, `UPDATE vehicle_log SET deleted_at = NULL WHERE id = ? AND deleted_at IS NOT NULL`, it.RecordID)
		},
		Purge: func(ctx context.Context, tx *sql.Tx, it *Item, env *Env) error {
			return exec(ctx, tx, `DELETE FROM vehicle_log WHERE id = ?`, it.RecordID)
		},
	}
}

func claimKind() *Kind {
	return &Kind{
		Key: KindClaim, Label: "クレーム", Class: ClassTrash, Table: "claim", Module: modules.Claim,
		ReadPerm: rbac.PermClaimRead, DeletePerm: rbac.PermClaimDelete,
		ListPath: "/claims", RecordPath: "/claims/%d", Origin: "クレームの一覧",
		DeadlineSources: []string{"claim_response"}, PurgeOrder: 30,
		Doc: Doc{Search: "○", Restore: "○", Purge: "○"},
		Finalized: func(ctx context.Context, q store.Queryer, id int64) (*Refusal, error) {
			var status, no string
			var actions int
			err := q.QueryRowContext(ctx, `SELECT status, claim_no, (SELECT COUNT(*) FROM claim_action WHERE claim_id = claim.id) FROM claim WHERE id = ?`, id).
				Scan(&status, &no, &actions)
			if errors.Is(err, sql.ErrNoRows) {
				return nil, nil
			}
			if err != nil {
				return nil, err
			}
			if status == "open" && actions == 0 {
				return nil, nil
			}
			return &Refusal{Reason: fmt.Sprintf("対応を始めたクレーム（%s）は削除できません（対応の記録を残すため）。", no),
				Alternatives: []Alternative{{Label: "状態を「完了」にする", Description: "記録は残ります。", Path: fmt.Sprintf("/claims/%d/edit", id)}}}, nil
		},
		Restore: func(ctx context.Context, tx *sql.Tx, it *Item, env *Env) error {
			var cust, project sql.NullInt64
			if err := tx.QueryRowContext(ctx, `SELECT customer_id, project_id FROM claim WHERE id = ?`, it.RecordID).Scan(&cust, &project); err != nil {
				return notFoundOnRestore(err)
			}
			if err := needLive(ctx, tx, "customer", cust, "お客様"); err != nil {
				return err
			}
			if err := needLive(ctx, tx, "project", project, "関係する案件"); err != nil {
				return err
			}
			return undelete(ctx, tx, `UPDATE claim SET deleted_at = NULL, updated_at = ?, updated_by = ?, version = version + 1
                WHERE id = ? AND deleted_at IS NOT NULL`, env.Now, uid(env), it.RecordID)
		},
		Purge: func(ctx context.Context, tx *sql.Tx, it *Item, env *Env) error {
			if err := exec(ctx, tx, `DELETE FROM claim_action WHERE claim_id = ?`, it.RecordID); err != nil {
				return err
			}
			return exec(ctx, tx, `DELETE FROM claim WHERE id = ?`, it.RecordID)
		},
	}
}

func documentKind() *Kind {
	return &Kind{
		Key: KindDocument, Label: "共有資料", Class: ClassTrash, Table: "document", Module: modules.Documents,
		ReadPerm: rbac.PermDocumentRead, DeletePerm: rbac.PermDocumentDelete,
		ListPath: "/documents", Origin: "共有資料", PurgeOrder: 30,
		Doc: Doc{Search: "○", Restore: "○", Purge: "○"},
		Related: relatedFn(
			rel{label: "版（ファイル）", effect: EffectTogether, note: "すべての版のファイルは、完全に削除するまで残ります（完全に削除すると一緒に消えます）。",
				count: `SELECT COUNT(*) FROM document_version WHERE document_id = ?1`},
		),
		Restore: func(ctx context.Context, tx *sql.Tx, it *Item, env *Env) error {
			var title string
			var folder, category sql.NullInt64
			if err := tx.QueryRowContext(ctx, `SELECT title, folder_id, category_id FROM document WHERE id = ?`, it.RecordID).Scan(&title, &folder, &category); err != nil {
				return notFoundOnRestore(err)
			}
			if n, err := count(ctx, tx, `SELECT COUNT(*) FROM document WHERE IFNULL(folder_id, 0) = IFNULL(?, 0) AND title = ?
                AND deleted_at IS NULL AND id <> ?`, folder, title, it.RecordID); err != nil {
				return err
			} else if n > 0 {
				return restoreRefused(fmt.Sprintf("同じフォルダに、同じ名前の資料「%s」があります。", title), "先に、その資料の名前を変えてから戻してください。")
			}
			if err := needLive(ctx, tx, "document_folder", folder, "フォルダ"); err != nil {
				return err
			}
			if err := needLive(ctx, tx, "document_category", category, "資料の種類"); err != nil {
				return err
			}
			return undelete(ctx, tx, `UPDATE document SET deleted_at = NULL, deleted_by = NULL, updated_at = ?, updated_by = ?, version = version + 1
                WHERE id = ? AND deleted_at IS NOT NULL`, env.Now, uid(env), it.RecordID)
		},
		Purge: func(ctx context.Context, tx *sql.Tx, it *Item, env *Env) error {
			names, err := texts(ctx, tx, `SELECT DISTINCT stored_name FROM document_version WHERE document_id = ?`, it.RecordID)
			if err != nil {
				return err
			}
			for _, n := range names {
				env.AddFile(AreaSharedDocuments, n)
			}
			// 版は追記だけ。消せるのは、この取引の中（ごみ箱の記録が purging の資料）だけ（DB のトリガが守る）
			for _, q := range []string{
				`DELETE FROM document_version WHERE document_id = ?`,
				`DELETE FROM document_target WHERE document_id = ?`,
				`DELETE FROM document_tag WHERE document_id = ?`,
				`DELETE FROM document WHERE id = ?`,
			} {
				if err := exec(ctx, tx, q, it.RecordID); err != nil {
					return err
				}
			}
			return nil
		},
	}
}

func documentFolderKind() *Kind {
	return &Kind{
		Key: KindDocumentFolder, Label: "共有資料のフォルダ", Class: ClassTrash, Table: "document_folder", Module: modules.Documents,
		ReadPerm: rbac.PermDocumentRead, DeletePerm: rbac.PermDocumentFolderManage,
		ListPath: "/documents", Origin: "共有資料のフォルダ", PurgeOrder: 45,
		Doc: Doc{Search: "△（共有資料の項目として）", Restore: "○", Purge: "条件つき"},
		Restore: func(ctx context.Context, tx *sql.Tx, it *Item, env *Env) error {
			var name string
			var parent, dept sql.NullInt64
			if err := tx.QueryRowContext(ctx, `SELECT name, parent_id, department_id FROM document_folder WHERE id = ?`, it.RecordID).Scan(&name, &parent, &dept); err != nil {
				return notFoundOnRestore(err)
			}
			if n, err := count(ctx, tx, `SELECT COUNT(*) FROM document_folder WHERE IFNULL(parent_id, 0) = IFNULL(?, 0) AND name = ?
                AND deleted_at IS NULL AND id <> ?`, parent, name, it.RecordID); err != nil {
				return err
			} else if n > 0 {
				return restoreRefused(fmt.Sprintf("同じ場所に、同じ名前のフォルダ「%s」があります。", name), "先に、そのフォルダの名前を変えてから戻してください。")
			}
			if err := needLive(ctx, tx, "document_folder", parent, "上のフォルダ"); err != nil {
				return err
			}
			if err := needLive(ctx, tx, "department", dept, "フォルダの部署"); err != nil {
				return err
			}
			return undelete(ctx, tx, `UPDATE document_folder SET deleted_at = NULL, updated_at = ?, updated_by = ?, version = version + 1
                WHERE id = ? AND deleted_at IS NOT NULL`, env.Now, uid(env), it.RecordID)
		},
		Purge: func(ctx context.Context, tx *sql.Tx, it *Item, env *Env) error {
			if err := blockers(ctx, tx, "このフォルダ", it.RecordID, []ref{
				{"資料（ごみ箱の中のものを含む）", `SELECT COUNT(*) FROM document WHERE folder_id = ?1`},
				{"子のフォルダ", `SELECT COUNT(*) FROM document_folder WHERE parent_id = ?1`},
			}); err != nil {
				return err
			}
			return exec(ctx, tx, `DELETE FROM document_folder WHERE id = ?`, it.RecordID)
		},
	}
}

func documentCategoryKind() *Kind {
	return &Kind{
		Key: KindDocumentCategory, Label: "資料の種類", Class: ClassTrash, Table: "document_category", Module: modules.Documents,
		ReadPerm: rbac.PermDocumentRead, DeletePerm: rbac.PermDocumentFolderManage,
		ListPath: "/documents", Origin: "資料の種類", PurgeOrder: 45,
		Doc: Doc{Search: "△（共有資料の項目として）", Restore: "○", Purge: "条件つき"},
		Restore: func(ctx context.Context, tx *sql.Tx, it *Item, env *Env) error {
			return restoreNamed(ctx, tx, "document_category", "資料の種類", it, env)
		},
		Purge: func(ctx context.Context, tx *sql.Tx, it *Item, env *Env) error {
			if err := blockers(ctx, tx, "この資料の種類", it.RecordID, []ref{
				{"資料（ごみ箱の中のものを含む）", `SELECT COUNT(*) FROM document WHERE category_id = ?1`},
			}); err != nil {
				return err
			}
			return exec(ctx, tx, `DELETE FROM document_category WHERE id = ?`, it.RecordID)
		},
	}
}

// restoreNamed は、名前が重ならないことを確かめて戻す（資料の種類・リンクの分類）。
func restoreNamed(ctx context.Context, tx *sql.Tx, table, what string, it *Item, env *Env) error {
	var name string
	if err := tx.QueryRowContext(ctx, `SELECT name FROM `+table+` WHERE id = ?`, it.RecordID).Scan(&name); err != nil {
		return notFoundOnRestore(err)
	}
	if n, err := count(ctx, tx, `SELECT COUNT(*) FROM `+table+` WHERE name = ? AND deleted_at IS NULL AND id <> ?`, name, it.RecordID); err != nil {
		return err
	} else if n > 0 {
		return restoreRefused(fmt.Sprintf("同じ名前の%s「%s」が、ほかにあります。", what, name), "先に、その名前を変えてから戻してください。")
	}
	return undelete(ctx, tx, `UPDATE `+table+` SET deleted_at = NULL, updated_at = ?, updated_by = ?, version = version + 1
        WHERE id = ? AND deleted_at IS NOT NULL`, env.Now, uid(env), it.RecordID)
}

func linkKind() *Kind {
	return &Kind{
		Key: KindLink, Label: "リンク", Class: ClassTrash, Table: "link", Module: modules.Links,
		ReadPerm: rbac.PermLinkRead, DeletePerm: rbac.PermLinkManage,
		ListPath: "/links", Origin: "リンク集", PurgeOrder: 30,
		Doc:          Doc{Search: "○", Restore: "○", Purge: "○"},
		Alternatives: []Alternative{{Label: "無効にする", Description: "一覧に残したまま、開けなくします。", Path: "/links"}},
		Restore: func(ctx context.Context, tx *sql.Tx, it *Item, env *Env) error {
			var category sql.NullInt64
			if err := tx.QueryRowContext(ctx, `SELECT category_id FROM link WHERE id = ?`, it.RecordID).Scan(&category); err != nil {
				return notFoundOnRestore(err)
			}
			if err := needLive(ctx, tx, "link_category", category, "リンクの分類"); err != nil {
				return err
			}
			return undelete(ctx, tx, `UPDATE link SET deleted_at = NULL, updated_at = ?, updated_by = ?, version = version + 1
                WHERE id = ? AND deleted_at IS NOT NULL`, env.Now, uid(env), it.RecordID)
		},
		Purge: func(ctx context.Context, tx *sql.Tx, it *Item, env *Env) error {
			if err := exec(ctx, tx, `DELETE FROM link_target WHERE link_id = ?`, it.RecordID); err != nil {
				return err
			}
			return exec(ctx, tx, `DELETE FROM link WHERE id = ?`, it.RecordID)
		},
	}
}

func linkCategoryKind() *Kind {
	return &Kind{
		Key: KindLinkCategory, Label: "リンクの分類", Class: ClassTrash, Table: "link_category", Module: modules.Links,
		ReadPerm: rbac.PermLinkRead, DeletePerm: rbac.PermLinkManage,
		ListPath: "/links", Origin: "リンクの分類", PurgeOrder: 45,
		Doc: Doc{Search: "△（リンクの項目として）", Restore: "○", Purge: "条件つき"},
		Restore: func(ctx context.Context, tx *sql.Tx, it *Item, env *Env) error {
			return restoreNamed(ctx, tx, "link_category", "リンクの分類", it, env)
		},
		Purge: func(ctx context.Context, tx *sql.Tx, it *Item, env *Env) error {
			if err := blockers(ctx, tx, "この分類", it.RecordID, []ref{
				{"リンク（ごみ箱の中のものを含む）", `SELECT COUNT(*) FROM link WHERE category_id = ?1`},
			}); err != nil {
				return err
			}
			return exec(ctx, tx, `DELETE FROM link_category WHERE id = ?`, it.RecordID)
		},
	}
}

// attachmentOwnerTables は、添付の持ち主の種類と表（戻すときに、持ち主が残っているかを確かめる。deleted_at の無い表は、行があれば残っている）。
var attachmentOwnerTables = map[string]struct {
	table string
	soft  bool
	what  string
}{
	"employee": {"employee", true, "社員"}, "customer": {"customer", true, "お客様"}, "quote": {"quote", true, "見積"},
	"sales_order": {"sales_order", true, "受注"}, "delivery": {"delivery", true, "納品"}, "invoice": {"invoice", true, "請求書"},
	"expense_claim": {"expense_claim", true, "経費"},
	"company":       {"company", false, "会社情報"}, "approval_request": {"approval_request", false, "申請"},
}

func attachmentKind() *Kind {
	return &Kind{
		Key: KindAttachment, Label: "添付ファイル", Class: ClassTrash, Table: "attachment",
		ReadPerm: rbac.PermAttachmentRead, DeletePerm: rbac.PermAttachmentCreate,
		Origin: "添付ファイル", PurgeOrder: 5,
		Doc: Doc{Search: "○", Restore: "○", Purge: "○"},
		Restore: func(ctx context.Context, tx *sql.Tx, it *Item, env *Env) error {
			var owner string
			var ownerID int64
			if err := tx.QueryRowContext(ctx, `SELECT owner_type, owner_id FROM attachment WHERE id = ?`, it.RecordID).Scan(&owner, &ownerID); err != nil {
				return notFoundOnRestore(err)
			}
			if t, ok := attachmentOwnerTables[owner]; ok {
				cond := ""
				if t.soft {
					cond = " AND deleted_at IS NULL"
				}
				n, err := count(ctx, tx, `SELECT COUNT(*) FROM `+t.table+` WHERE id = ?`+cond, ownerID)
				if err != nil {
					return err
				}
				if n == 0 {
					return restoreRefused("添付した先の"+t.what+"がごみ箱にある（または削除されている）ため、戻せません。", "先に"+t.what+"を戻してから、もう一度戻してください。")
				}
			}
			if err := undelete(ctx, tx, `UPDATE attachment SET deleted_at = NULL WHERE id = ? AND deleted_at IS NOT NULL`, it.RecordID); err != nil {
				return err
			}
			// 置いたファイルの記録の、消した日時（論理）も消す（実体と使用量は、消したときから変えていない）
			return storagequota.MarkRestored(ctx, tx, storagequota.Owner{Kind: storagequota.OwnerAttachment, ID: it.RecordID})
		},
		Purge: func(ctx context.Context, tx *sql.Tx, it *Item, env *Env) error {
			var stored string
			if err := tx.QueryRowContext(ctx, `SELECT stored_name FROM attachment WHERE id = ?`, it.RecordID).Scan(&stored); err != nil {
				if errors.Is(err, sql.ErrNoRows) {
					return nil
				}
				return err
			}
			env.AddFile(AreaAttachments, stored)
			return exec(ctx, tx, `DELETE FROM attachment WHERE id = ?`, it.RecordID)
		},
	}
}

func approvalRouteKind() *Kind {
	return &Kind{
		Key: KindApprovalRoute, Label: "承認ルート", Class: ClassTrash, Table: "approval_route",
		ReadPerm: rbac.PermApprovalRouteRead, DeletePerm: rbac.PermApprovalRouteWrite,
		ListPath: "/settings/approval", Origin: "承認設定", PurgeOrder: 50,
		Doc: Doc{Search: "○", Restore: "○", Purge: "条件つき"},
		Related: relatedFn(
			rel{label: "このルートで出された申請", effect: EffectRemain, note: "申請・承認の記録は残ります（完全削除はできなくなります）。",
				count: `SELECT COUNT(*) FROM approval_request WHERE route_id = ?1`},
		),
		Restore: func(ctx context.Context, tx *sql.Tx, it *Item, env *Env) error {
			return undelete(ctx, tx, `UPDATE approval_route SET deleted_at = NULL, is_active = ?, updated_at = ?, updated_by = ?, version = version + 1
                WHERE id = ? AND deleted_at IS NOT NULL`, it.PriorInt("is_active", 1), env.Now, uid(env), it.RecordID)
		},
		Purge: func(ctx context.Context, tx *sql.Tx, it *Item, env *Env) error {
			if err := blockers(ctx, tx, "この承認ルート", it.RecordID, []ref{
				{"このルートで出された申請", `SELECT COUNT(*) FROM approval_request WHERE route_id = ?1`},
				{"このルートを使う承認の決まり", `SELECT COUNT(*) FROM approval_fixed_route WHERE route_id = ?1`},
			}); err != nil {
				return err
			}
			if err := exec(ctx, tx, `DELETE FROM approval_route_step WHERE route_id = ?`, it.RecordID); err != nil {
				return err
			}
			return exec(ctx, tx, `DELETE FROM approval_route WHERE id = ?`, it.RecordID)
		},
	}
}

func notFoundOnRestore(err error) error {
	if errors.Is(err, sql.ErrNoRows) {
		return restoreRefused("元の記録が見つからないため、戻せません（すでに消えています）。", "ごみ箱を読み込み直してください。")
	}
	return err
}

// electronicTransactionKind は、電子取引データ（電子帳簿保存法 7 条）。
//
//   - 削除は論理削除（理由が要る。理由と履歴は electronic_transaction_history に残る）
//   - 完全削除は、保存期間（retention_until）が過ぎるまで断る。過ぎたものだけ、版・関連・履歴と一緒に消す
//   - 元ファイルは共有資料と同じ置き場にあるため、完全削除では shared-documents のファイルとして片付ける
func electronicTransactionKind() *Kind {
	return &Kind{
		Key: KindElectronicTransaction, Label: "電子取引データ", Class: ClassTrash,
		Table: "electronic_transaction", Module: modules.Etrans,
		ReadPerm: rbac.PermEtransRead, DeletePerm: rbac.PermEtransDelete,
		ListPath: "/etrans", RecordPath: "/etrans/%d", Origin: "電子取引データ", PurgeOrder: 30,
		Doc: Doc{Search: "×", Restore: "○", Purge: "条件つき"},
		Related: relatedFn(
			rel{label: "元ファイルの版", effect: EffectTogether,
				note:  "すべての版のファイルは、完全に削除するまで残ります（完全に削除すると一緒に消えます）。",
				count: `SELECT COUNT(*) FROM electronic_transaction_file WHERE etrans_id = ?1`},
			rel{label: "訂正・削除の履歴", effect: EffectTogether,
				note:  "いつ・だれが・なぜ直したかの記録です。完全に削除すると一緒に消えます。",
				count: `SELECT COUNT(*) FROM electronic_transaction_history WHERE etrans_id = ?1`},
			rel{label: "関連する帳票（見積・受注・納品・請求・入金など）", effect: EffectRemain,
				note:  "帳票そのものは残ります（電子取引データとの結び付きだけが消えます）。",
				count: `SELECT COUNT(*) FROM electronic_transaction_link WHERE etrans_id = ?1`},
		),
		Restore: func(ctx context.Context, tx *sql.Tx, it *Item, env *Env) error {
			if err := undelete(ctx, tx, `UPDATE electronic_transaction
                SET deleted_at = NULL, deleted_by = NULL, updated_at = ?, updated_by = ?, version = version + 1
                WHERE id = ? AND deleted_at IS NOT NULL`, env.Now, uid(env), it.RecordID); err != nil {
				return err
			}
			// 戻したことも、記録ごとの履歴に残す（追記だけ）
			return exec(ctx, tx, `INSERT INTO electronic_transaction_history
                (etrans_id, action, reason, changes, created_at, created_by, created_by_login)
                VALUES (?, 'restore', '', '{}', ?, ?, ?)`, it.RecordID, env.Now, uid(env), env.Actor.LoginID)
		},
		Purge: func(ctx context.Context, tx *sql.Tx, it *Item, env *Env) error {
			until, err := etransRetentionUntil(ctx, tx, it.RecordID)
			if err != nil {
				return err
			}
			if until != "" && timeutil.Today(timeutil.JST) <= until {
				return &Blocked{Reason: "電子取引データは、保存期間（" + until + " まで）が過ぎるまで完全には削除できません" +
					"（電子帳簿保存法で保存が求められるためです）。ごみ箱には残したままにします。"}
			}
			names, err := texts(ctx, tx, `SELECT DISTINCT stored_name FROM electronic_transaction_file WHERE etrans_id = ?`, it.RecordID)
			if err != nil {
				return err
			}
			for _, n := range names {
				env.AddFile(AreaSharedDocuments, n)
			}
			for _, q := range []string{
				`DELETE FROM electronic_transaction_file WHERE etrans_id = ?`,
				`DELETE FROM electronic_transaction_link WHERE etrans_id = ?`,
				`DELETE FROM electronic_transaction_history WHERE etrans_id = ?`,
				`DELETE FROM electronic_transaction WHERE id = ?`,
			} {
				if err := exec(ctx, tx, q, it.RecordID); err != nil {
					return err
				}
			}
			return nil
		},
	}
}

// etransRetentionUntil は、電子取引データの保存期間の満了日（YYYY-MM-DD。記録が無ければ空）。
func etransRetentionUntil(ctx context.Context, q store.Queryer, id int64) (string, error) {
	var until string
	err := q.QueryRowContext(ctx, `SELECT retention_until FROM electronic_transaction WHERE id = ?`, id).Scan(&until)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return until, err
}
