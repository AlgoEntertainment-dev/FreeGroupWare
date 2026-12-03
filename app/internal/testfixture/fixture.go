// Package testfixture はテスト用のデータ作成を助ける。
//
// テストは実際の SQLite と実際のマイグレーションに対して実行する。
// DB をモックに置き換えないのは、マイグレーションの破損やスキーマの
// 食い違いを毎回のテストで検出したいため。
package testfixture

import (
	"context"
	"path/filepath"
	"testing"

	"gyomu/app/internal/auth"
	"gyomu/app/internal/modules"
	"gyomu/app/internal/store"
	"gyomu/app/internal/timeutil"
)

// NewDB はマイグレーション適用済みの一時データベースを返す。
func NewDB(t testing.TB) *store.DB {
	t.Helper()

	db, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("データベースを開けませんでした: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	if _, err := db.Migrate(context.Background()); err != nil {
		t.Fatalf("マイグレーションに失敗しました: %v", err)
	}
	if err := modules.Sync(context.Background(), db); err != nil {
		t.Fatalf("モジュール同期に失敗しました: %v", err)
	}
	return db
}

// Company は会社情報を 1 件作る。
func Company(t testing.TB, db *store.DB, name string) {
	t.Helper()
	now := timeutil.NowString()
	_, err := db.Write().ExecContext(context.Background(), `
        INSERT INTO company (id, name, created_at, updated_at) VALUES (1, ?, ?, ?)
        ON CONFLICT(id) DO UPDATE SET name = excluded.name`, name, now, now)
	if err != nil {
		t.Fatalf("会社情報を作成できませんでした: %v", err)
	}
}

// Department は部署を作り、その ID を返す。parentID が 0 なら最上位。
func Department(t testing.TB, db *store.DB, code, name string, parentID int64) int64 {
	t.Helper()
	now := timeutil.NowString()

	var parent any
	if parentID != 0 {
		parent = parentID
	}
	res, err := db.Write().ExecContext(context.Background(), `
        INSERT INTO department (code, name, parent_id, created_at, updated_at)
        VALUES (?, ?, ?, ?, ?)`, code, name, parent, now, now)
	if err != nil {
		t.Fatalf("部署 %s を作成できませんでした: %v", name, err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// Employee は社員を作り、その ID を返す。departmentID が 0 なら部署なし。
func Employee(t testing.TB, db *store.DB, empNo, lastName, firstName string, departmentID int64) int64 {
	t.Helper()
	now := timeutil.NowString()

	var dept any
	if departmentID != 0 {
		dept = departmentID
	}
	res, err := db.Write().ExecContext(context.Background(), `
        INSERT INTO employee (employee_no, last_name, first_name, department_id, created_at, updated_at)
        VALUES (?, ?, ?, ?, ?, ?)`, empNo, lastName, firstName, dept, now, now)
	if err != nil {
		t.Fatalf("社員 %s を作成できませんでした: %v", lastName, err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// TestPassword はテストで使う共通のパスワード。
const TestPassword = "test-password-1234"

// User はユーザーを作り、指定した役割を割り当てて ID を返す。
// employeeID が 0 なら社員に紐づけない。
func User(t testing.TB, db *store.DB, loginID, displayName string, employeeID int64, roleCodes ...string) int64 {
	t.Helper()
	ctx := context.Background()
	now := timeutil.NowString()

	hash, err := auth.HashPassword(TestPassword)
	if err != nil {
		t.Fatalf("パスワードをハッシュ化できませんでした: %v", err)
	}

	var emp any
	if employeeID != 0 {
		emp = employeeID
	}
	res, err := db.Write().ExecContext(ctx, `
        INSERT INTO app_user (login_id, display_name, employee_id, password_hash, password_changed_at, created_at, updated_at)
        VALUES (?, ?, ?, ?, ?, ?, ?)`, loginID, displayName, emp, hash, now, now, now)
	if err != nil {
		t.Fatalf("ユーザー %s を作成できませんでした: %v", loginID, err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		t.Fatal(err)
	}

	for _, code := range roleCodes {
		if _, err := db.Write().ExecContext(ctx, `
            INSERT INTO user_role (user_id, role_id)
            SELECT ?, id FROM role WHERE code = ?`, id, code); err != nil {
			t.Fatalf("ユーザー %s に役割 %s を割り当てられませんでした: %v", loginID, code, err)
		}
		var n int
		if err := db.Read().QueryRowContext(ctx,
			`SELECT COUNT(*) FROM user_role ur JOIN role r ON r.id = ur.role_id
             WHERE ur.user_id = ? AND r.code = ?`, id, code).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != 1 {
			t.Fatalf("役割 %s が存在しません（初期ロールの投入を確認してください）", code)
		}
	}
	return id
}

// RouteStep は承認ルートの 1 段階の指定。
type RouteStep struct {
	StepNo             int
	Name               string
	ApproverKind       string
	ApproverUserID     int64
	ApproverRoleCode   string
	ApproverDepartment int64
	RequiredApprovals  int
	AllowSelfApprove   bool
}

// Route は承認ルートを作り、その ID を返す。
func Route(t testing.TB, db *store.DB, targetType, name string, priority int, conditionJSON string, steps ...RouteStep) int64 {
	t.Helper()
	ctx := context.Background()
	now := timeutil.NowString()

	res, err := db.Write().ExecContext(ctx, `
        INSERT INTO approval_route (target_type, name, priority, condition_json, is_active, created_at, updated_at)
        VALUES (?, ?, ?, ?, 1, ?, ?)`, targetType, name, priority, conditionJSON, now, now)
	if err != nil {
		t.Fatalf("承認ルート %s を作成できませんでした: %v", name, err)
	}
	routeID, err := res.LastInsertId()
	if err != nil {
		t.Fatal(err)
	}

	for _, s := range steps {
		if s.RequiredApprovals == 0 {
			s.RequiredApprovals = 1
		}
		var userID, roleID, deptID any
		if s.ApproverUserID != 0 {
			userID = s.ApproverUserID
		}
		if s.ApproverRoleCode != "" {
			var rid int64
			if err := db.Read().QueryRowContext(ctx,
				`SELECT id FROM role WHERE code = ?`, s.ApproverRoleCode).Scan(&rid); err != nil {
				t.Fatalf("役割 %s が見つかりません: %v", s.ApproverRoleCode, err)
			}
			roleID = rid
		}
		if s.ApproverDepartment != 0 {
			deptID = s.ApproverDepartment
		}

		allowSelf := 0
		if s.AllowSelfApprove {
			allowSelf = 1
		}
		if _, err := db.Write().ExecContext(ctx, `
            INSERT INTO approval_route_step
                (route_id, step_no, name, approver_kind, approver_user_id, approver_role_id,
                 approver_department_id, required_approvals, allow_self_approve)
            VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			routeID, s.StepNo, s.Name, s.ApproverKind, userID, roleID, deptID,
			s.RequiredApprovals, allowSelf); err != nil {
			t.Fatalf("承認段階 %d を作成できませんでした: %v", s.StepNo, err)
		}
	}
	return routeID
}

// EnableApprovalTarget は承認対象種別を有効にする。
func EnableApprovalTarget(t testing.TB, db *store.DB, code string) {
	t.Helper()
	res, err := db.Write().ExecContext(context.Background(),
		`UPDATE approval_target_type SET enabled = 1 WHERE code = ?`, code)
	if err != nil {
		t.Fatalf("承認対象 %s を有効にできませんでした: %v", code, err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		t.Fatalf("承認対象 %s が存在しません", code)
	}
}

// Delegation は代理承認を設定する。
func Delegation(t testing.TB, db *store.DB, fromUserID, toUserID int64, startsOn, endsOn string) {
	t.Helper()
	now := timeutil.NowString()
	_, err := db.Write().ExecContext(context.Background(), `
        INSERT INTO approval_delegation (from_user_id, to_user_id, starts_on, ends_on, is_active, created_at, updated_at)
        VALUES (?, ?, ?, ?, 1, ?, ?)`, fromUserID, toUserID, startsOn, endsOn, now, now)
	if err != nil {
		t.Fatalf("代理承認を設定できませんでした: %v", err)
	}
}
