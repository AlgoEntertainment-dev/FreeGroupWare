package deadline_test

// 期限通知の見回りの重さを測る（2026-09-27 の軽量化）。
//
// 実行:  go test ./internal/deadline/ -run XXX -bench BenchmarkScan -benchmem
//
// 見回りは 1 時間ごとに動く。**何も変わっていないときにどれだけ書くか**が肝心。
// SQLite では、書けば書くだけ WAL が伸び、同期も増える。

import (
	"fmt"
	"testing"

	"gyomu/app/internal/claim"
)

// seedClaims は、対応期限のあるクレームを n 件作る（期限の連携元になる）。
func seedClaims(b *testing.B, e *denv, n int) {
	b.Helper()
	for i := 0; i < n; i++ {
		if _, err := e.clm.Save(e.ctx, claim.Input{
			Title: fmt.Sprintf("測定用 %d", i), ReceivedOn: "2026-09-10",
			AssigneeEmployeeID: &e.satoEmp, ResponseDueOn: "2026-09-12",
		}, e.admin); err != nil {
			b.Fatal(err)
		}
	}
}

// walSize は、いまの WAL の行数のかわりに、書き込みの多さの目安として
// deadline_item の更新回数を数える（SQLite の総変更数）。
func changes(b *testing.B, e *denv) int64 {
	b.Helper()
	var n int64
	if err := e.db.Read().QueryRowContext(e.ctx, `SELECT total_changes()`).Scan(&n); err != nil {
		b.Fatal(err)
	}
	return n
}

func benchScan(b *testing.B, n int) {
	e := newDEnv(b)
	seedClaims(b, e, n)
	// 1 回目で期限を作る（ここは作る処理なので測らない）
	if r := e.scan(); r.Created != n {
		b.Fatalf("下ごしらえの見回り: %+v（%d 件できるはず）", r, n)
	}
	before := changes(b, e)
	b.ResetTimer()
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		// **何も変わっていない状態で、もう一度見回る**
		if r := e.scan(); r.Created != 0 {
			b.Fatalf("2 回目以降で作られました: %+v", r)
		}
	}
	b.StopTimer()
	b.ReportMetric(float64(changes(b, e)-before)/float64(b.N), "書込/op")
}

func BenchmarkScanNoChanges100(b *testing.B) { benchScan(b, 100) }
func BenchmarkScanNoChanges400(b *testing.B) { benchScan(b, 400) }
