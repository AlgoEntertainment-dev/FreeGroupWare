package modules_test

import (
	"context"
	"strings"
	"testing"

	"gyomu/app/internal/modules"
	"gyomu/app/internal/rbac"
	"gyomu/app/internal/testfixture"
)

// コード側のモジュール定義が壊れていないこと（循環依存・依存先の欠落など）。
func TestRegistryIsValid(t *testing.T) {
	if err := modules.ValidateRegistry(); err != nil {
		t.Fatalf("モジュール定義に問題があります: %v", err)
	}
}

func TestSyncRegistersAllModules(t *testing.T) {
	ctx := context.Background()
	db := testfixture.NewDB(t)

	list, err := modules.List(ctx, db.Read())
	if err != nil {
		t.Fatalf("モジュール一覧を取得できません: %v", err)
	}
	if len(list) != len(modules.Registry) {
		t.Errorf("登録件数が想定と異なります: got=%d want=%d", len(list), len(modules.Registry))
	}

	// core は既定で有効になっていること
	for _, m := range list {
		if m.IsCore && !m.Enabled {
			t.Errorf("共通基盤 %s が無効です", m.ID)
		}
	}
}

// 同期を繰り返しても状態が壊れないこと。
func TestSyncIsIdempotentAndKeepsUserChoice(t *testing.T) {
	ctx := context.Background()
	db := testfixture.NewDB(t)

	if _, err := modules.Enable(ctx, db, modules.Customer, false, nil); err != nil {
		t.Fatalf("有効化に失敗しました: %v", err)
	}

	// 再同期しても、利用者が有効にした設定が消えないこと
	if err := modules.Sync(ctx, db); err != nil {
		t.Fatalf("再同期に失敗しました: %v", err)
	}
	enabled, err := modules.IsEnabled(ctx, db.Read(), modules.Customer)
	if err != nil {
		t.Fatal(err)
	}
	if !enabled {
		t.Error("再同期で有効化した設定が失われました")
	}
}

// 依存先が無効なままでは有効化できないこと。
func TestEnableRequiresDependencies(t *testing.T) {
	ctx := context.Background()
	db := testfixture.NewDB(t)

	// 見積は 顧客 と 共通承認 に依存する。顧客が無効なので拒否されるはず。
	_, err := modules.Enable(ctx, db, modules.Quote, false, nil)
	if err == nil {
		t.Fatal("依存先が無効なのに有効化できてしまいました")
	}
	if !strings.Contains(err.Error(), "顧客管理") {
		t.Errorf("不足しているモジュール名が示されていません: %v", err)
	}

	if enabled, _ := modules.IsEnabled(ctx, db.Read(), modules.Quote); enabled {
		t.Error("拒否されたのに有効化されています")
	}
}

// 依存先をまとめて有効化できること。
func TestEnableWithDependencies(t *testing.T) {
	ctx := context.Background()
	db := testfixture.NewDB(t)

	res, err := modules.Enable(ctx, db, modules.Sales, true, nil)
	if err != nil {
		t.Fatalf("まとめて有効化できませんでした: %v", err)
	}

	// 売上管理は 受注・納品・請求 に依存し、それらはさらに顧客に依存する
	for _, id := range []string{
		modules.Sales, modules.Order, modules.Delivery, modules.Invoice, modules.Customer,
	} {
		enabled, err := modules.IsEnabled(ctx, db.Read(), id)
		if err != nil {
			t.Fatal(err)
		}
		if !enabled {
			t.Errorf("依存先 %s が有効になっていません", id)
		}
	}
	if len(res.Changed) < 5 {
		t.Errorf("変更されたモジュール数が想定より少ないです: %v", res.Changed)
	}
}

// 使われているモジュールは無効化できないこと。
func TestDisableBlockedByDependents(t *testing.T) {
	ctx := context.Background()
	db := testfixture.NewDB(t)

	if _, err := modules.Enable(ctx, db, modules.Quote, true, nil); err != nil {
		t.Fatalf("準備に失敗しました: %v", err)
	}

	_, err := modules.Disable(ctx, db, modules.Customer, nil)
	if err == nil {
		t.Fatal("使用中のモジュールを無効化できてしまいました")
	}
	if !strings.Contains(err.Error(), "見積管理") {
		t.Errorf("依存しているモジュール名が示されていません: %v", err)
	}

	if enabled, _ := modules.IsEnabled(ctx, db.Read(), modules.Customer); !enabled {
		t.Error("拒否されたのに無効化されています")
	}
}

// 共通基盤は無効化できないこと。
func TestCoreCannotBeDisabled(t *testing.T) {
	ctx := context.Background()
	db := testfixture.NewDB(t)

	for _, id := range []string{modules.Core, modules.Approval, modules.Audit, modules.Backup} {
		if _, err := modules.Disable(ctx, db, id, nil); err == nil {
			t.Errorf("共通基盤 %s を無効化できてしまいました", id)
		}
	}
}

// 無効化してもデータを消さないこと。
func TestDisableKeepsData(t *testing.T) {
	ctx := context.Background()
	db := testfixture.NewDB(t)

	if _, err := modules.Enable(ctx, db, modules.Customer, true, nil); err != nil {
		t.Fatal(err)
	}

	// 顧客モジュールのデータの代わりに、承認対象の設定が残ることを確認する
	// （Phase 1 時点で顧客テーブルはまだ無いため）
	if _, err := db.Write().ExecContext(ctx,
		`UPDATE approval_target_type SET enabled = 1 WHERE code = 'quote_confirm'`); err != nil {
		t.Fatal(err)
	}

	if _, err := modules.Disable(ctx, db, modules.Customer, nil); err != nil {
		t.Fatalf("無効化に失敗しました: %v", err)
	}

	var n int
	if err := db.Read().QueryRowContext(ctx,
		`SELECT COUNT(*) FROM approval_target_type WHERE code = 'quote_confirm' AND enabled = 1`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Error("モジュールを無効化したらデータが消えました")
	}

	// モジュールの行自体も残っていること
	list, err := modules.List(ctx, db.Read())
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, m := range list {
		if m.ID == modules.Customer {
			found = true
			if m.Enabled {
				t.Error("無効化されていません")
			}
		}
	}
	if !found {
		t.Error("無効化したモジュールの行が削除されています")
	}
}

// 有効化・無効化のメッセージが日本語で分かりやすいこと。
func TestChangeMessagesAreJapanese(t *testing.T) {
	ctx := context.Background()
	db := testfixture.NewDB(t)

	res, err := modules.Enable(ctx, db, modules.Customer, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Message, "顧客管理") {
		t.Errorf("有効化メッセージにモジュール名がありません: %s", res.Message)
	}

	res, err = modules.Disable(ctx, db, modules.Customer, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Message, "削除していません") {
		t.Errorf("データが残ることが伝わりません: %s", res.Message)
	}
}

// 依存関係の一覧が両方向で取得できること。
func TestListIncludesDependencyDirections(t *testing.T) {
	ctx := context.Background()
	db := testfixture.NewDB(t)

	list, err := modules.List(ctx, db.Read())
	if err != nil {
		t.Fatal(err)
	}

	byID := map[string]modules.Module{}
	for _, m := range list {
		byID[m.ID] = m
	}

	quote := byID[modules.Quote]
	if !contains(quote.DependsOn, modules.Customer) {
		t.Errorf("見積の依存先に顧客がありません: %v", quote.DependsOn)
	}

	customer := byID[modules.Customer]
	if !contains(customer.RequiredBy, modules.Quote) {
		t.Errorf("顧客の被依存に見積がありません: %v", customer.RequiredBy)
	}
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// 前の版の権限（この版で無くした機能のもの）は、Sync で役割と人ごとの権限から外れ、いまの権限は残る。
// 残ると、役割の画面で保存し直したときに「この権限は存在しません」で断られる。
func TestSyncPrunesUnknownPermissions(t *testing.T) {
	ctx := context.Background()
	db := testfixture.NewDB(t)
	var roleID int64
	if err := db.Read().QueryRowContext(ctx, `SELECT id FROM role WHERE code = ?`, rbac.RoleCodeAdmin).Scan(&roleID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Write().ExecContext(ctx,
		`INSERT INTO role_permission (role_id, permission, scope) VALUES (?, 'retired.feature:update', 'all')`, roleID); err != nil {
		t.Fatal(err)
	}
	if err := modules.Sync(ctx, db); err != nil {
		t.Fatal(err)
	}
	rows, err := db.Read().QueryContext(ctx, `SELECT permission FROM role_permission UNION SELECT permission FROM user_permission`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	n := 0
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			t.Fatal(err)
		}
		n++
		if !rbac.IsKnownPermission(p) {
			t.Errorf("定義の無い権限が残っています: %s", p)
		}
	}
	if n == 0 {
		t.Fatal("いまの権限まで消えました")
	}
	var keep int
	_ = db.Read().QueryRowContext(ctx, `SELECT COUNT(*) FROM role_permission WHERE role_id = ? AND permission = ?`, roleID, rbac.PermRoleUpdate).Scan(&keep)
	if keep != 1 {
		t.Errorf("管理者の役割の権限（%s）が消えました", rbac.PermRoleUpdate)
	}
}
