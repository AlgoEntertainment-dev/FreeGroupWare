package store

import (
	"context"
	"testing"
)

// マイグレーション 0030（広告の廃止）は、広告の鍵・パーソナライズの設定の列と、広告の知らせの印、
// 前の広告なしプランの証書（ent1）だけを消す。業務データ・接続の状態・月額の契約の証書（ent2）には触らない。
func TestMigration0030RetiresAdsOnly(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		name, token, wantToken string
	}{
		{"前の広告なしプランの証書", "ent1.payload.sig", ""},
		{"月額の契約の証書", "ent2.payload.sig", "ent2.payload.sig"},
	} {
		t.Run(c.name, func(t *testing.T) {
			db := OpenTemp(t)
			if _, err := db.migrate(ctx, 29); err != nil {
				t.Fatal(err)
			}
			const now = "2026-09-01T00:00:00Z"
			exec := func(q string, args ...any) {
				t.Helper()
				if _, err := db.Write().ExecContext(ctx, q, args...); err != nil {
					t.Fatalf("%s: %v", q, err)
				}
			}
			exec(`INSERT INTO cloud_link (id, install_id, install_secret, company_id, credential_sealed, license_status, ads_personalized,
                entitlement_token, entitlement_claims_json, entitlement_problem, clock_high_water_at, updated_at)
                VALUES (1, 'inst-1', 'deadbeefdeadbeef', 'comp-1', 'dpapi:sealed', 'active', 0, ?, '{"x":1}', '前の問題', ?, ?)`, c.token, now, now)
			exec(`INSERT INTO app_setting (key, value, updated_at) VALUES ('ads.module_reenabled', '1', ?), ('test.keep', 'true', ?)`, now, now)
			exec(`INSERT INTO employee (employee_no, last_name, first_name, created_at, updated_at) VALUES ('E001', '山田', '太郎', ?, ?)`, now, now)

			res, err := db.Migrate(ctx)
			if err != nil || res.FromVersion != 29 || len(res.Applied) == 0 || res.Applied[0].Version != 30 {
				t.Fatalf("0030 の適用: %+v %v", res, err)
			}
			var cols int
			_ = db.Read().QueryRowContext(ctx, `SELECT COUNT(*) FROM pragma_table_info('cloud_link') WHERE name IN ('install_secret', 'ads_personalized')`).Scan(&cols)
			if cols != 0 {
				t.Errorf("広告の列が残っています: %d 列", cols)
			}
			var installID, companyID, sealed, status, token, claims, problem, hw string
			if err := db.Read().QueryRowContext(ctx, `SELECT install_id, company_id, credential_sealed, license_status,
                entitlement_token, entitlement_claims_json, entitlement_problem, clock_high_water_at FROM cloud_link WHERE id = 1`).
				Scan(&installID, &companyID, &sealed, &status, &token, &claims, &problem, &hw); err != nil {
				t.Fatal(err)
			}
			if installID != "inst-1" || companyID != "comp-1" || sealed != "dpapi:sealed" || status != "active" || hw != now {
				t.Errorf("接続の状態が変わりました: %s %s %s %s %s", installID, companyID, sealed, status, hw)
			}
			if token != c.wantToken {
				t.Errorf("証書: %q（%q のはず）", token, c.wantToken)
			}
			if c.wantToken == "" && (claims != "" || problem != "") {
				t.Errorf("前の証書の控えが残っています: %q %q", claims, problem)
			}
			if c.wantToken != "" && (claims != `{"x":1}` || problem != "前の問題") {
				t.Errorf("月額の契約の証書の控えを変えました: %q %q", claims, problem)
			}
			var adsFlag, setup, employees int
			_ = db.Read().QueryRowContext(ctx, `SELECT COUNT(*) FROM app_setting WHERE key = 'ads.module_reenabled'`).Scan(&adsFlag)
			_ = db.Read().QueryRowContext(ctx, `SELECT COUNT(*) FROM app_setting WHERE key = 'test.keep' AND value = 'true'`).Scan(&setup)
			_ = db.Read().QueryRowContext(ctx, `SELECT COUNT(*) FROM employee WHERE employee_no = 'E001' AND last_name = '山田'`).Scan(&employees)
			if adsFlag != 0 || setup != 1 || employees != 1 {
				t.Errorf("設定・業務データ: 広告の印 %d・初期設定 %d・社員 %d", adsFlag, setup, employees)
			}
			if err := db.IntegrityCheck(ctx); err != nil {
				t.Error(err)
			}
			rows, err := db.Read().QueryContext(ctx, `PRAGMA foreign_key_check`)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = rows.Close() }()
			if rows.Next() {
				t.Error("外部キーの食い違いがあります")
			}
		})
	}
}
