package leave_test

// 休暇の管理の画面の重さを測る（2026-09-27 の軽量化）。
//
// 実行:  go test ./internal/leave/ -run XXX -bench BenchmarkLeaveAdmin -benchmem
//
// 「年次有給休暇の付与」「年5日の取得」「残りの日数の一覧」を 1 画面で出すため、
// 社員の人数に対してどう伸びるかを見る。

import (
	"database/sql"
	"fmt"
	"testing"

	"gyomu/app/internal/testfixture"
)

// seedEmployees は、入社日のそろった社員を n 人足す。
func seedEmployees(b *testing.B, e *lenv, n int) {
	b.Helper()
	for i := 0; i < n; i++ {
		id := testfixture.Employee(b, e.db, fmt.Sprintf("B-%04d", i), "測定", fmt.Sprintf("%d号", i), e.dept)
		if _, err := e.db.Write().ExecContext(e.ctx,
			`UPDATE employee SET hired_on = '2020-04-01', weekly_work_days = 5, weekly_work_minutes = 2400 WHERE id = ?`,
			id); err != nil {
			b.Fatal(err)
		}
		// 半分の人には、去年ぶんの付与を入れておく（「年5日の取得」の道を通すため）
		if i%2 == 0 {
			if _, err := e.db.Write().ExecContext(e.ctx, `
                INSERT INTO leave_grant (employee_id, leave_type_id, granted_on, expires_on, days_milli, created_at, created_by)
                VALUES (?, ?, '2025-10-01', '2027-10-01', 18000, '2025-10-01T00:00:00Z', 1)`,
				id, e.annual); err != nil {
				b.Fatal(err)
			}
		}
	}
	var _ = sql.ErrNoRows
}

func benchLeaveAdmin(b *testing.B, n int) {
	e := newLEnv(b)
	seedEmployees(b, e, n)
	vis := allVisible
	b.ResetTimer()
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		if _, err := e.svc.Proposals(e.ctx, vis); err != nil {
			b.Fatal(err)
		}
		if _, err := e.svc.Mandatory(e.ctx, vis); err != nil {
			b.Fatal(err)
		}
		if _, err := e.svc.Ledger(e.ctx, vis); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkLeaveAdmin50(b *testing.B)  { benchLeaveAdmin(b, 50) }
func BenchmarkLeaveAdmin200(b *testing.B) { benchLeaveAdmin(b, 200) }

// どの部分が重いかを切り分けるため、1 つずつ測る。
func benchOne(b *testing.B, n int, fn func(e *lenv) error) {
	e := newLEnv(b)
	seedEmployees(b, e, n)
	b.ResetTimer()
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		if err := fn(e); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkLeaveProposals200(b *testing.B) {
	benchOne(b, 200, func(e *lenv) error { _, err := e.svc.Proposals(e.ctx, allVisible); return err })
}
func BenchmarkLeaveMandatory200(b *testing.B) {
	benchOne(b, 200, func(e *lenv) error { _, err := e.svc.Mandatory(e.ctx, allVisible); return err })
}
func BenchmarkLeaveLedger200(b *testing.B) {
	benchOne(b, 200, func(e *lenv) error { _, err := e.svc.Ledger(e.ctx, allVisible); return err })
}
