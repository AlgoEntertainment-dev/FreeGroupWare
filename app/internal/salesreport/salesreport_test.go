package salesreport_test

// 営業日報の業務の試験。**顧客の活動記録と二重にならないこと**が主眼。

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	"gyomu/app/internal/biz"
	"gyomu/app/internal/salesreport"
	"gyomu/app/internal/store"
	"gyomu/app/internal/testfixture"
)

// setup は DB・業務・本人の社員番号・顧客番号・上長の利用者番号を返す。
func setup(t *testing.T) (*store.DB, *salesreport.Service, int64, int64, int64, int64) {
	t.Helper()
	db := testfixture.NewDB(t)
	testfixture.Company(t, db, "試験株式会社")
	deptID := testfixture.Department(t, db, "D1", "営業部", 0)
	empID := testfixture.Employee(t, db, "E001", "山田", "太郎", deptID)
	userID := testfixture.User(t, db, "yamada", "山田 太郎", empID, "admin")
	ctx := context.Background()
	var custID int64
	err := db.Tx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `
            INSERT INTO customer (code, name, created_at, updated_at)
            VALUES ('C-0001', 'お得意先A', '2026-09-01T00:00:00Z', '2026-09-01T00:00:00Z')`)
		if err != nil {
			return err
		}
		custID, _ = res.LastInsertId()
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	_ = userID
	// 上長（別の社員・別の利用者）
	bossEmp := testfixture.Employee(t, db, "E002", "佐藤", "一郎", deptID)
	bossUser := testfixture.User(t, db, "sato", "佐藤 一郎", bossEmp, "admin")
	return db, salesreport.NewService(db), empID, custID, bossEmp, bossUser
}

func viewer(empID int64, readAll, review bool) salesreport.Viewer {
	return salesreport.Viewer{UserID: 1, EmployeeID: empID, ReadAll: readAll, Review: review}
}

func actor() biz.Actor { return biz.Actor{UserID: 1} }

// 顧客を選んだ明細は、**顧客の活動記録として作られる**（二重入力にしない）。
func TestSaveCreatesCustomerActivity(t *testing.T) {
	db, svc, empID, custID, _, _ := setup(t)
	ctx := context.Background()
	v := viewer(empID, false, false)

	id, err := svc.Save(ctx, v, 0, salesreport.Input{
		ReportDate: "2026-09-25",
		Summary:    "今日は 2 件",
		Entries: []salesreport.EntryInput{
			{CustomerID: &custID, Kind: "visit", Content: "見積の説明に訪問", Result: "前向き",
				NextAction: "見積を送る", NextActionOn: strptr("2026-09-26")},
			{ContactName: "社内", Kind: "other", Content: "資料づくり"},
		},
	}, actor())
	if err != nil {
		t.Fatalf("保存できません: %v", err)
	}

	got, err := svc.Get(ctx, v, id)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Entries) != 2 {
		t.Fatalf("明細 = %d 件（2 件のはず）", len(got.Entries))
	}
	if got.Entries[0].ActivityID == nil {
		t.Fatal("**顧客の活動記録が作られていません**（二重入力になります）")
	}
	if got.Entries[1].ActivityID != nil {
		t.Error("顧客を選んでいない明細に、活動記録が作られています")
	}

	// 顧客の画面から見ても、同じ活動が 1 件だけ見える
	var n int
	if err := db.Read().QueryRowContext(ctx,
		`SELECT COUNT(*) FROM customer_activity WHERE customer_id = ? AND deleted_at IS NULL`, custID).
		Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("顧客の活動記録 = %d 件（1 件のはず）", n)
	}
	// 活動記録から日報へ辿れる
	var entryID sql.NullInt64
	if err := db.Read().QueryRowContext(ctx,
		`SELECT report_entry_id FROM customer_activity WHERE customer_id = ?`, custID).Scan(&entryID); err != nil {
		t.Fatal(err)
	}
	if !entryID.Valid || entryID.Int64 != got.Entries[0].ID {
		t.Error("活動記録から日報の明細へ辿れません")
	}
}

// 書き換えても、活動記録が増えない（**同じ活動が 2 件にならない**）。
func TestSaveTwiceDoesNotDuplicateActivity(t *testing.T) {
	db, svc, empID, custID, _, _ := setup(t)
	ctx := context.Background()
	v := viewer(empID, false, false)
	in := salesreport.Input{
		ReportDate: "2026-09-25",
		Entries: []salesreport.EntryInput{
			{CustomerID: &custID, Kind: "visit", Content: "訪問"},
		},
	}
	id, err := svc.Save(ctx, v, 0, in, actor())
	if err != nil {
		t.Fatal(err)
	}
	got, _ := svc.Get(ctx, v, id)
	in.Entries[0].ActivityID = got.Entries[0].ActivityID
	in.Entries[0].Content = "訪問（直した）"
	if _, err := svc.Save(ctx, v, id, in, actor()); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := db.Read().QueryRowContext(ctx,
		`SELECT COUNT(*) FROM customer_activity WHERE customer_id = ? AND deleted_at IS NULL`, custID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("**活動記録が %d 件に増えました**（1 件のはず）", n)
	}
	var summary string
	if err := db.Read().QueryRowContext(ctx,
		`SELECT summary FROM customer_activity WHERE customer_id = ?`, custID).Scan(&summary); err != nil {
		t.Fatal(err)
	}
	if summary != "訪問（直した）" {
		t.Errorf("活動記録が直っていません: %q", summary)
	}
}

// 1 人 1 日に 1 つ。
func TestSameDayTwiceRefused(t *testing.T) {
	_, svc, empID, custID, _, _ := setup(t)
	ctx := context.Background()
	v := viewer(empID, false, false)
	in := salesreport.Input{ReportDate: "2026-09-25",
		Entries: []salesreport.EntryInput{{CustomerID: &custID, Content: "訪問"}}}
	if _, err := svc.Save(ctx, v, 0, in, actor()); err != nil {
		t.Fatal(err)
	}
	_, err := svc.Save(ctx, v, 0, in, actor())
	if !biz.IsCode(err, salesreport.CodeDuplicate) {
		t.Fatalf("**同じ日の日報が 2 つ作れました**: %v", err)
	}
}

// 他人の日報は書き換えられない。
func TestCannotEditOthersReport(t *testing.T) {
	_, svc, empID, custID, bossEmp, bossUser := setup(t)
	ctx := context.Background()
	id, err := svc.Save(ctx, viewer(empID, false, false), 0, salesreport.Input{
		ReportDate: "2026-09-25",
		Entries:    []salesreport.EntryInput{{CustomerID: &custID, Content: "訪問"}},
	}, actor())
	if err != nil {
		t.Fatal(err)
	}
	other := viewer(bossEmp, true, true)
	_, err = svc.Save(ctx, other, id, salesreport.Input{
		ReportDate: "2026-09-25",
		Entries:    []salesreport.EntryInput{{CustomerID: &custID, Content: "書き換え"}},
	}, biz.Actor{UserID: bossUser})
	if !biz.IsCode(err, salesreport.CodeNotOwner) {
		t.Fatalf("**他人の日報を書き換えられました**: %v", err)
	}
}

// 他人の日報は、権限が無ければ**あるかどうかも分からない**。
func TestCannotSeeOthersReportWithoutPermission(t *testing.T) {
	_, svc, empID, custID, bossEmp, _ := setup(t)
	ctx := context.Background()
	id, _ := svc.Save(ctx, viewer(empID, false, false), 0, salesreport.Input{
		ReportDate: "2026-09-25",
		Entries:    []salesreport.EntryInput{{CustomerID: &custID, Content: "訪問"}},
	}, actor())
	_, err := svc.Get(ctx, viewer(bossEmp, false, false), id)
	if !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("**ほかの人の日報が見えました**: %v", err)
	}
}

// 提出したあとに直すときは、理由が要り、直す前の姿が残る。
func TestReviseAfterSubmitKeepsHistory(t *testing.T) {
	_, svc, empID, custID, _, _ := setup(t)
	ctx := context.Background()
	v := viewer(empID, false, false)
	in := salesreport.Input{ReportDate: "2026-09-25",
		Entries: []salesreport.EntryInput{{CustomerID: &custID, Content: "訪問"}}}
	id, _ := svc.Save(ctx, v, 0, in, actor())
	if err := svc.Submit(ctx, v, id, actor()); err != nil {
		t.Fatal(err)
	}
	// 理由なしは断る
	in.Entries[0].Content = "訪問（直した）"
	if _, err := svc.Save(ctx, v, id, in, actor()); err == nil {
		t.Fatal("**理由なしで、提出後の日報を書き換えられました**")
	}
	in.Reason = "書き間違えたため"
	if _, err := svc.Save(ctx, v, id, in, actor()); err != nil {
		t.Fatalf("理由をつけても直せません: %v", err)
	}
	hist, err := svc.History(ctx, v, id)
	if err != nil {
		t.Fatal(err)
	}
	if len(hist) < 2 {
		t.Fatalf("記録 = %d 件（提出と書き換えで 2 件以上のはず）", len(hist))
	}
	found := false
	for _, h := range hist {
		if h.Action == "revise" {
			found = true
			if !h.HasBefor {
				t.Error("**直す前の姿が残っていません**")
			}
			if h.Reason == "" {
				t.Error("理由が残っていません")
			}
		}
	}
	if !found {
		t.Error("書き換えの記録がありません")
	}
}

// 自分の日報は、自分で確認できない。
func TestCannotReviewOwnReport(t *testing.T) {
	_, svc, empID, custID, _, _ := setup(t)
	ctx := context.Background()
	v := viewer(empID, true, true)
	id, _ := svc.Save(ctx, v, 0, salesreport.Input{ReportDate: "2026-09-25",
		Entries: []salesreport.EntryInput{{CustomerID: &custID, Content: "訪問"}}}, actor())
	_ = svc.Submit(ctx, v, id, actor())
	if err := svc.Review(ctx, v, id, "よい", actor()); !biz.IsCode(err, salesreport.CodeNotOwner) {
		t.Fatalf("**自分の日報を自分で確認できました**: %v", err)
	}
}

// 上長の確認と差し戻し。確認済みは本人でも書き換えられない。
func TestReviewAndReturn(t *testing.T) {
	_, svc, empID, custID, bossEmp, bossUser := setup(t)
	ctx := context.Background()
	me := viewer(empID, false, false)
	boss := viewer(bossEmp, true, true)
	in := salesreport.Input{ReportDate: "2026-09-25",
		Entries: []salesreport.EntryInput{{CustomerID: &custID, Content: "訪問"}}}
	id, _ := svc.Save(ctx, me, 0, in, actor())
	if err := svc.Submit(ctx, me, id, actor()); err != nil {
		t.Fatal(err)
	}
	if err := svc.Review(ctx, boss, id, "確認しました", biz.Actor{UserID: bossUser}); err != nil {
		t.Fatalf("確認できません: %v", err)
	}
	got, _ := svc.Get(ctx, me, id)
	if got.Status != salesreport.StatusReviewed {
		t.Fatalf("状態 = %s（reviewed のはず）", got.Status)
	}
	// 確認済みは本人でも書き換えられない
	in.Reason = "直したい"
	if _, err := svc.Save(ctx, me, id, in, actor()); !biz.IsCode(err, salesreport.CodeInvalidState) {
		t.Fatalf("**確認済みの日報を書き換えられました**: %v", err)
	}
	// 差し戻すと、また直せる
	if err := svc.Return(ctx, boss, id, "もう少し詳しく", biz.Actor{UserID: bossUser}); err != nil {
		t.Fatalf("差し戻せません: %v", err)
	}
	if _, err := svc.Save(ctx, me, id, in, actor()); err != nil {
		t.Fatalf("差し戻されたあとに直せません: %v", err)
	}
	// 差し戻す理由は必須
	_ = svc.Submit(ctx, me, id, actor())
	if err := svc.Return(ctx, boss, id, "  ", biz.Actor{UserID: bossUser}); err == nil {
		t.Error("**理由なしで差し戻せました**")
	}
}

// 明細を減らすと、その活動記録も消える（顧客の画面に残さない）。
func TestRemovingEntryRemovesActivity(t *testing.T) {
	db, svc, empID, custID, _, _ := setup(t)
	ctx := context.Background()
	v := viewer(empID, false, false)
	id, _ := svc.Save(ctx, v, 0, salesreport.Input{ReportDate: "2026-09-25",
		Entries: []salesreport.EntryInput{
			{CustomerID: &custID, Content: "訪問 1"},
			{CustomerID: &custID, Content: "訪問 2"},
		}}, actor())
	got, _ := svc.Get(ctx, v, id)
	keep := got.Entries[0].ActivityID
	if _, err := svc.Save(ctx, v, id, salesreport.Input{ReportDate: "2026-09-25",
		Entries: []salesreport.EntryInput{
			{CustomerID: &custID, Content: "訪問 1", ActivityID: keep},
		}}, actor()); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := db.Read().QueryRowContext(ctx,
		`SELECT COUNT(*) FROM customer_activity WHERE customer_id = ? AND deleted_at IS NULL`, custID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("活動記録 = %d 件（1 件のはず。消した明細のぶんが残っています）", n)
	}
}

// 一覧の絞り込み（日付・担当者・顧客）。
func TestListFilters(t *testing.T) {
	_, svc, empID, custID, _, _ := setup(t)
	ctx := context.Background()
	v := viewer(empID, true, false)
	for _, d := range []string{"2026-09-24", "2026-09-25"} {
		if _, err := svc.Save(ctx, v, 0, salesreport.Input{ReportDate: d,
			Entries: []salesreport.EntryInput{{CustomerID: &custID, Content: "訪問 " + d}}}, actor()); err != nil {
			t.Fatal(err)
		}
	}
	list, total, err := svc.List(ctx, v, salesreport.ListFilter{From: "2026-09-25"})
	if err != nil {
		t.Fatal(err)
	}
	if total != 1 || len(list) != 1 || list[0].ReportDate != "2026-09-25" {
		t.Fatalf("日付の絞り込みが効いていません: %d 件", total)
	}
	_, total, err = svc.List(ctx, v, salesreport.ListFilter{CustomerID: custID})
	if err != nil {
		t.Fatal(err)
	}
	if total != 2 {
		t.Fatalf("顧客の絞り込み = %d 件（2 件のはず）", total)
	}
	_, total, err = svc.List(ctx, v, salesreport.ListFilter{Keyword: "訪問 2026-09-24"})
	if err != nil {
		t.Fatal(err)
	}
	if total != 1 {
		t.Fatalf("言葉の絞り込み = %d 件（1 件のはず）", total)
	}
}

// **社員として登録されていない利用者は、日報を書けない**（500 ではなく、分かる断り方をする）。
//
// 管理者だけの利用者など、社員と結び付けていない利用者がある。
// 2026-09-25 に実機で見つけた（外部キー違反で 500 になっていた）。
func TestSaveWithoutEmployeeIsRefused(t *testing.T) {
	_, svc, _, custID, _, _ := setup(t)
	ctx := context.Background()
	// 社員と結び付いていない利用者（EmployeeID が 0）
	v := salesreport.Viewer{UserID: 99, EmployeeID: 0}

	_, err := svc.Save(ctx, v, 0, salesreport.Input{
		ReportDate: "2026-09-25",
		Entries: []salesreport.EntryInput{
			{CustomerID: &custID, Kind: "visit", Content: "訪問"},
		},
	}, actor())
	if !biz.IsCode(err, salesreport.CodeNoEmployee) {
		t.Fatalf("社員でない利用者の保存が、分かる形で断られていません: %v", err)
	}
}

func strptr(s string) *string { return &s }
