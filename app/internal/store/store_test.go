package store

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
)

// OpenTemp はテスト用に一時ディレクトリへデータベースを作る。
func OpenTemp(t *testing.T) *DB {
	t.Helper()
	db, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("データベースを開けませんでした: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// OpenTempMigrated はマイグレーション適用済みの一時データベースを返す。
func OpenTempMigrated(t *testing.T) *DB {
	t.Helper()
	db := OpenTemp(t)
	if _, err := db.Migrate(context.Background()); err != nil {
		t.Fatalf("マイグレーションに失敗しました: %v", err)
	}
	return db
}

func TestMigrate(t *testing.T) {
	ctx := context.Background()
	db := OpenTemp(t)

	res, err := db.Migrate(ctx)
	if err != nil {
		t.Fatalf("マイグレーションに失敗しました: %v", err)
	}
	if len(res.Applied) == 0 {
		t.Fatal("適用されたマイグレーションがありません")
	}
	if res.FromVersion != 0 {
		t.Errorf("開始バージョンが 0 ではありません: %d", res.FromVersion)
	}

	migrations, err := LoadMigrations()
	if err != nil {
		t.Fatalf("マイグレーションを読み込めません: %v", err)
	}
	want := migrations[len(migrations)-1].Version
	if res.ToVersion != want {
		t.Errorf("到達バージョンが想定と異なります: got=%d want=%d", res.ToVersion, want)
	}

	// Phase 1 で必要なテーブルがそろっていること
	for _, table := range []string{
		"company", "department", "employee", "app_user",
		"role", "role_permission", "user_role",
		"user_session", "login_attempt", "audit_log",
		"notification", "notification_recipient",
		"approval_target_type", "approval_route", "approval_route_step",
		"approval_request", "approval_step_state", "approval_assignee",
		"approval_action", "approval_delegation",
		"module", "module_dependency",
		"attachment", "app_setting", "numbering_rule",
		"schema_migration",
	} {
		var n int
		err := db.Read().QueryRowContext(ctx,
			`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name=?`, table).Scan(&n)
		if err != nil {
			t.Fatalf("テーブル確認に失敗しました (%s): %v", table, err)
		}
		if n != 1 {
			t.Errorf("テーブルがありません: %s", table)
		}
	}
}

func TestMigrateIsIdempotent(t *testing.T) {
	ctx := context.Background()
	db := OpenTemp(t)

	if _, err := db.Migrate(ctx); err != nil {
		t.Fatalf("1回目のマイグレーションに失敗しました: %v", err)
	}
	res, err := db.Migrate(ctx)
	if err != nil {
		t.Fatalf("2回目のマイグレーションに失敗しました: %v", err)
	}
	if !res.AlreadyUpToDate {
		t.Errorf("2回目で再適用されました: %d 件", len(res.Applied))
	}
}

// 適用済みマイグレーションの改変を検出できること。
func TestMigrateDetectsChecksumChange(t *testing.T) {
	ctx := context.Background()
	db := OpenTemp(t)

	if _, err := db.Migrate(ctx); err != nil {
		t.Fatalf("マイグレーションに失敗しました: %v", err)
	}
	// 記録側のチェックサムを書き換えて「SQL が変わった」状態を作る
	if _, err := db.Write().ExecContext(ctx,
		`UPDATE schema_migration SET checksum = 'tampered' WHERE version = 1`); err != nil {
		t.Fatalf("準備に失敗しました: %v", err)
	}

	_, err := db.Migrate(ctx)
	if err == nil {
		t.Fatal("改変を検出できませんでした")
	}
	if !strings.Contains(err.Error(), "変更されています") {
		t.Errorf("想定と異なるエラーです: %v", err)
	}
}

// 監査ログは追記専用でなければならない（DB レベルで担保していることの確認）。
func TestAuditLogIsAppendOnly(t *testing.T) {
	ctx := context.Background()
	db := OpenTempMigrated(t)

	if _, err := db.Write().ExecContext(ctx,
		`INSERT INTO audit_log (occurred_at, action, summary) VALUES ('2026-01-01T00:00:00Z','test','記録')`,
	); err != nil {
		t.Fatalf("監査ログを書き込めません: %v", err)
	}

	if _, err := db.Write().ExecContext(ctx, `UPDATE audit_log SET summary = '改竄'`); err == nil {
		t.Error("監査ログを UPDATE できてしまいました")
	}
	if _, err := db.Write().ExecContext(ctx, `DELETE FROM audit_log`); err == nil {
		t.Error("監査ログを DELETE できてしまいました")
	}

	var n int
	if err := db.Read().QueryRowContext(ctx, `SELECT COUNT(*) FROM audit_log`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Errorf("監査ログの件数が変わりました: %d", n)
	}
}

// 承認操作の履歴も追記専用であること。
//
// トリガは行単位で発火するため、空のテーブルに対する UPDATE / DELETE は
// 成功してしまう（対象行が無いので当然）。実際に行を入れてから確認する。
func TestApprovalActionIsAppendOnly(t *testing.T) {
	ctx := context.Background()
	db := OpenTempMigrated(t)

	const now = "2026-01-01T00:00:00Z"
	if _, err := db.Write().ExecContext(ctx, `
        INSERT INTO app_user (id, login_id, display_name, password_hash, password_changed_at, created_at, updated_at)
        VALUES (1, 'tester', 'テスト', 'dummy', ?, ?, ?)`, now, now, now); err != nil {
		t.Fatalf("準備に失敗しました（ユーザー）: %v", err)
	}
	if _, err := db.Write().ExecContext(ctx, `
        INSERT INTO approval_request (id, target_type, target_id, requester_user_id, status, created_at, updated_at)
        VALUES (1, 'leave_request', 1, 1, 'pending', ?, ?)`, now, now); err != nil {
		t.Fatalf("準備に失敗しました（申請）: %v", err)
	}
	if _, err := db.Write().ExecContext(ctx, `
        INSERT INTO approval_action (request_id, step_no, action, actor_user_id, comment, acted_at)
        VALUES (1, 1, 'submit', 1, '申請します', ?)`, now); err != nil {
		t.Fatalf("準備に失敗しました（承認履歴）: %v", err)
	}

	if _, err := db.Write().ExecContext(ctx, `UPDATE approval_action SET comment = '改竄'`); err == nil {
		t.Error("承認履歴を UPDATE できてしまいました")
	}
	if _, err := db.Write().ExecContext(ctx, `DELETE FROM approval_action`); err == nil {
		t.Error("承認履歴を DELETE できてしまいました")
	}

	var comment string
	if err := db.Read().QueryRowContext(ctx, `SELECT comment FROM approval_action WHERE id = 1`).Scan(&comment); err != nil {
		t.Fatal(err)
	}
	if comment != "申請します" {
		t.Errorf("承認履歴が書き換わりました: %q", comment)
	}
}

// 外部キー制約が効いていること。
func TestForeignKeysEnforced(t *testing.T) {
	ctx := context.Background()
	db := OpenTempMigrated(t)

	_, err := db.Write().ExecContext(ctx,
		`INSERT INTO user_role (user_id, role_id) VALUES (9999, 9999)`)
	if err == nil {
		t.Error("存在しない外部キーを挿入できてしまいました")
	}
}

// 初期ロールと権限が投入されていること。
func TestSeedRoles(t *testing.T) {
	ctx := context.Background()
	db := OpenTempMigrated(t)

	for _, code := range []string{"admin", "approver", "employee", "viewer"} {
		var n int
		if err := db.Read().QueryRowContext(ctx,
			`SELECT COUNT(*) FROM role WHERE code = ? AND is_system = 1`, code).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != 1 {
			t.Errorf("初期ロールがありません: %s", code)
		}
	}

	// 閲覧専用に変更系の権限が付いていないこと
	var writable int
	err := db.Read().QueryRowContext(ctx, `
        SELECT COUNT(*) FROM role_permission rp
        JOIN role r ON r.id = rp.role_id
        WHERE r.code = 'viewer'
          AND (rp.permission LIKE '%:create'
            OR rp.permission LIKE '%:update'
            OR rp.permission LIKE '%:delete'
            OR rp.permission LIKE '%:approve'
            OR rp.permission LIKE '%:submit'
            OR rp.permission LIKE '%:restore'
            OR rp.permission LIKE '%:reset_password')`).Scan(&writable)
	if err != nil {
		t.Fatal(err)
	}
	if writable != 0 {
		t.Errorf("閲覧専用ロールに変更系の権限が %d 件あります", writable)
	}

	// 管理者が監査ログを読めること
	var adminAudit int
	if err := db.Read().QueryRowContext(ctx, `
        SELECT COUNT(*) FROM role_permission rp
        JOIN role r ON r.id = rp.role_id
        WHERE r.code = 'admin' AND rp.permission = 'audit.log:read'`).Scan(&adminAudit); err != nil {
		t.Fatal(err)
	}
	if adminAudit != 1 {
		t.Error("管理者に監査ログの閲覧権限がありません")
	}
}

// 一般利用者向けロールに監査ログの閲覧権限を与えていないこと。
func TestNonAdminCannotReadAuditLog(t *testing.T) {
	ctx := context.Background()
	db := OpenTempMigrated(t)

	var n int
	err := db.Read().QueryRowContext(ctx, `
        SELECT COUNT(*) FROM role_permission rp
        JOIN role r ON r.id = rp.role_id
        WHERE rp.permission = 'audit.log:read' AND r.code <> 'admin'`).Scan(&n)
	if err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Errorf("管理者以外に監査ログの閲覧権限が %d 件あります", n)
	}
}

func TestSplitStatements(t *testing.T) {
	tests := []struct {
		name string
		sql  string
		want int
	}{
		{"単純な2文", `CREATE TABLE a (id INTEGER); CREATE TABLE b (id INTEGER);`, 2},
		{"末尾セミコロンなし", `SELECT 1; SELECT 2`, 2},
		// コメント中のセミコロンでは切らない。コメントは後続の文にくっついたままでよい。
		{"行コメント内のセミコロン", "-- これは;コメント\nSELECT 1;", 1},
		{"ブロックコメント内のセミコロン", "/* a;b */ SELECT 1;", 1},
		{"文字列内のセミコロン", `INSERT INTO a VALUES ('x;y');`, 1},
		{"エスケープされた引用符", `INSERT INTO a VALUES ('it''s; ok');`, 1},
		{"識別子内のセミコロン", `SELECT "col;name" FROM a;`, 1},
		{
			"トリガ本体のセミコロンで切らない",
			`CREATE TRIGGER t BEFORE UPDATE ON a BEGIN SELECT RAISE(ABORT,'no'); END;`,
			1,
		},
		{
			"トリガのあとに別の文が続く",
			`CREATE TRIGGER t BEFORE UPDATE ON a BEGIN SELECT RAISE(ABORT,'no'); END;
             CREATE INDEX ix ON a(id);`,
			2,
		},
		{"空とセミコロンのみ", `;;  ;`, 0},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := splitStatements(tc.sql)
			if len(got) != tc.want {
				t.Errorf("文の数が想定と異なります: got=%d want=%d\n%#v", len(got), tc.want, got)
			}
		})
	}
}

// 更新競合を検出するための version カラムが業務テーブルにあること。
func TestBusinessTablesHaveVersionColumn(t *testing.T) {
	ctx := context.Background()
	db := OpenTempMigrated(t)

	for _, table := range []string{
		"company", "department", "employee", "app_user", "role",
		"approval_route", "approval_request", "approval_step_state",
		"approval_delegation", "numbering_rule",
	} {
		var n int
		err := db.Read().QueryRowContext(ctx,
			`SELECT COUNT(*) FROM pragma_table_info(?) WHERE name = 'version'`, table).Scan(&n)
		if err != nil {
			t.Fatalf("%s の列を確認できません: %v", table, err)
		}
		if n != 1 {
			t.Errorf("%s に version 列がありません（更新競合を検出できません）", table)
		}
	}
}

// 論理削除のための deleted_at カラムがあること。
func TestSoftDeleteColumns(t *testing.T) {
	ctx := context.Background()
	db := OpenTempMigrated(t)

	for _, table := range []string{"department", "employee", "app_user", "role", "approval_route", "attachment"} {
		var n int
		err := db.Read().QueryRowContext(ctx,
			`SELECT COUNT(*) FROM pragma_table_info(?) WHERE name = 'deleted_at'`, table).Scan(&n)
		if err != nil {
			t.Fatalf("%s の列を確認できません: %v", table, err)
		}
		if n != 1 {
			t.Errorf("%s に deleted_at 列がありません（論理削除できません）", table)
		}
	}
}
