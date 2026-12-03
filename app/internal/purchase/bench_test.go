package purchase_test

// 在庫の不足一覧の重さを測る（2026-09-27 の軽量化）。
//
// 実行:  go test ./internal/purchase/ -run XXX -bench BenchmarkStockShortages -benchmem
//
// 画面の「在庫の不足から発注を作る」がこれを呼ぶ。品目の数に対して
// どう伸びるかを見るため、品目数を変えて測る。

import (
	"database/sql"
	"fmt"
	"testing"

	"gyomu/app/internal/purchase"
)

// seedItems は、発注点を割っている品目を n 件と、それを押さえる発注を作る。
func seedItems(b *testing.B, e *env, n int) {
	b.Helper()
	ids := make([]int64, 0, n)
	if err := e.db.Tx(e.ctx, func(tx *sql.Tx) error {
		for i := 0; i < n; i++ {
			res, err := tx.ExecContext(e.ctx, `
                INSERT INTO item (code, name, unit, unit_cost, reorder_point_milli, default_supplier_id,
                                  created_at, updated_at)
                VALUES (?, ?, '個', 100, 50000, ?, '2026-09-01T00:00:00Z','2026-09-01T00:00:00Z')`,
				fmt.Sprintf("B-%04d", i), fmt.Sprintf("測定用の品目 %d", i), e.supplier)
			if err != nil {
				return err
			}
			id, _ := res.LastInsertId()
			ids = append(ids, id)
		}
		return nil
	}); err != nil {
		b.Fatal(err)
	}
	// 半分の品目に、発注（下書き）を 1 件ずつ付ける（「関連先」を引く道を通すため）
	for i, id := range ids {
		if i%2 == 1 {
			continue
		}
		line := stockLine(id, 10000, 100)
		if _, err := e.svc.SaveOrder(e.ctx, 0, purchase.OrderInput{
			SupplierID: e.supplier, OrderedOn: "2026-09-10", Lines: []purchase.OrderLineInput{line},
		}, e.actor()); err != nil {
			b.Fatal(err)
		}
	}
}

func benchShortages(b *testing.B, n int) {
	e := newEnv(b)
	seedItems(b, e, n)
	b.ResetTimer()
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		list, err := e.svc.StockShortages(e.ctx, false)
		if err != nil {
			b.Fatal(err)
		}
		if len(list) == 0 {
			b.Fatal("行がありません（測定の下ごしらえが効いていません）")
		}
	}
}

func BenchmarkStockShortages50(b *testing.B)  { benchShortages(b, 50) }
func BenchmarkStockShortages200(b *testing.B) { benchShortages(b, 200) }
func BenchmarkStockShortages500(b *testing.B) { benchShortages(b, 500) }
