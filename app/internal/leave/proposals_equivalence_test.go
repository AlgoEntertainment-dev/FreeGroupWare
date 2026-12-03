package leave_test

// 付与の提案を「まとめて引く」形に変えたとき、結果が変わらないことを確かめる
// （2026-09-27 の軽量化）。
//
// 変えたのは引き方だけ:
//   - 法令の組を候補ごとに読み直す → 1 回読んで日付で選ぶ
//   - 「その日以降の付与があるか」を候補ごとに COUNT → 1 回でまとめて読んで判定
//
// ここでは**元のやり方をこの試験の中でやり直し**、同じ答えになることを見る。

import (
	"fmt"
	"testing"

	"gyomu/app/internal/legal"
	"gyomu/app/internal/testfixture"
)

func TestProposalsMatchTheOneByOneWay(t *testing.T) {
	e := newLEnv(t)

	// いろいろな形の社員を作る（入社日・週の所定・すでに付与ありを混ぜる）
	type shape struct {
		hired   string
		days    int
		minutes int
		granted string // 空でなければ、その日に付与済み
	}
	shapes := []shape{
		{"2020-04-01", 5, 2400, ""},           // ふつう（何度も付与の日が来ている）
		{"2024-03-01", 5, 2400, ""},           // 2 年半
		{"2026-04-01", 5, 2400, ""},           // 入社まもない（初回の付与がこれから）
		{"2020-04-01", 5, 2400, "2026-04-01"}, // すでに付与あり
		{"2021-06-15", 3, 1200, ""},           // 比例付与（週 3 日）
		{"2022-01-10", 2, 800, ""},            // 比例付与（週 2 日）
		{"2019-10-01", 4, 1600, ""},           // 比例付与（週 4 日）
		{"1990-01-01", 5, 2400, ""},           // 法令の組より前の入社
	}
	for i, sh := range shapes {
		id := testfixture.Employee(t, e.db, fmt.Sprintf("EQ-%02d", i), "均等", fmt.Sprintf("%d号", i), e.dept)
		e.exec(`UPDATE employee SET hired_on = ?, weekly_work_days = ?, weekly_work_minutes = ? WHERE id = ?`,
			sh.hired, sh.days, sh.minutes, id)
		if sh.granted != "" {
			e.exec(`INSERT INTO leave_grant (employee_id, leave_type_id, granted_on, expires_on, days_milli, created_at, created_by)
                    VALUES (?, ?, ?, '2028-01-01', 10000, '2026-01-01T00:00:00Z', 1)`, id, e.annual, sh.granted)
		}
	}

	got, err := e.svc.Proposals(e.ctx, allVisible)
	if err != nil {
		t.Fatal(err)
	}

	// --- 元のやり方で、同じ答えを作り直す ---
	q := e.db.Read()
	type key struct {
		emp int64
		due string
	}
	want := map[key]struct {
		days int
		prop bool
	}{}
	for _, p := range got.Items {
		// その社員・その候補を、元のやり方（1 件ずつの COUNT ＋ 1 件ずつの法令読み込み）で確かめる
		var n int
		if err := q.QueryRowContext(e.ctx, `
            SELECT COUNT(*) FROM leave_grant
            WHERE employee_id = ? AND leave_type_id = ? AND cancelled_at IS NULL AND granted_on >= ?`,
			p.Employee.ID, e.annual, p.DueOn).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n > 0 {
			t.Fatalf("**すでに付与がある候補が提案に残っています**: 社員 %d・%s", p.Employee.ID, p.DueOn)
		}
		l, _, err := legal.LoadLabor(e.ctx, q, p.DueOn)
		if err != nil {
			t.Fatal(err)
		}
		days, prop := l.AnnualLeaveDays(p.GrantIndex, p.Employee.WeeklyDays, p.Employee.WeeklyMinutes)
		if days != p.Days || prop != p.Proportional {
			t.Fatalf("**日数が元のやり方と違います**: 社員 %d・%s → まとめて引いた %d日(比例 %v) / 1 件ずつ %d日(比例 %v)",
				p.Employee.ID, p.DueOn, p.Days, p.Proportional, days, prop)
		}
		if p.Basis != l.Reference(basisKey(prop)) {
			t.Fatalf("**根拠の文が違います**: %q / %q", p.Basis, l.Reference(basisKey(prop)))
		}
		want[key{p.Employee.ID, p.DueOn}] = struct {
			days int
			prop bool
		}{days, prop}
	}
	if len(got.Items) == 0 {
		t.Fatal("提案が 1 件も出ていません（この試験の下ごしらえが効いていません）")
	}
	// 並び順（付与の日の早い順）も変わっていないこと
	for i := 1; i < len(got.Items); i++ {
		if got.Items[i-1].DueOn > got.Items[i].DueOn {
			t.Fatalf("並び順が崩れています: %s → %s", got.Items[i-1].DueOn, got.Items[i].DueOn)
		}
	}
	t.Logf("確かめた提案: %d 件", len(got.Items))
}

func basisKey(prop bool) string {
	if prop {
		return "annual_leave_proportional_days"
	}
	return "annual_leave_normal_days"
}
