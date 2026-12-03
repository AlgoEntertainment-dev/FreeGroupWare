package modules_test

import (
	"context"
	"testing"

	"gyomu/app/internal/modules"
	"gyomu/app/internal/testfixture"
)

// 給与・会計ソフト連携は、いまは出さない機能のまま。
//
// 2026-09-17 の持ち主の決め。**型・表・口・権限・画面は残してあるが、
// 「使う機能の選択」に出さず、有効にもできない。**
// 連携の作業（2026-09-25〜26）で、うっかり戻していないことを確かめる。
func TestPayrollAccountingIntegrationStaysHidden(t *testing.T) {
	ctx := context.Background()
	db := testfixture.NewDB(t)

	if !modules.Retired(modules.Integration) {
		t.Fatal("**給与・会計ソフト連携が「出さない機能」から外れています**（2026-09-17 の決め）")
	}

	// 一覧では「出さない機能」の印が付く（画面はこの印で行ごと隠す。AdminPages.tsx）
	list, err := modules.List(ctx, db.Read())
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, m := range list {
		if m.ID != modules.Integration {
			continue
		}
		found = true
		if !m.IsObsolete {
			t.Fatalf("**出さない機能の印が付いていません**（画面に出てしまいます）: %+v", m)
		}
		if m.Enabled {
			t.Fatalf("**出さない機能が有効になっています**: %+v", m)
		}
	}
	if !found {
		t.Fatal("行が消えています（戻せなくなります）")
	}

	// 有効にできない（口から叩かれても断る）
	if _, err := modules.Enable(ctx, db, modules.Integration, true, nil); err == nil {
		t.Fatal("**出さない機能を有効にできてしまいました**")
	}

	// DB の行は残っている（戻すときのため）。ただし止まっている
	var obsolete, enabled int
	if err := db.Read().QueryRowContext(ctx,
		`SELECT is_obsolete, enabled FROM module WHERE id = ?`, modules.Integration).
		Scan(&obsolete, &enabled); err != nil {
		t.Fatalf("行が消えています（戻せなくなります）: %v", err)
	}
	if obsolete != 1 || enabled != 0 {
		t.Fatalf("is_obsolete = %d / enabled = %d（1 と 0 のはず）", obsolete, enabled)
	}
}
