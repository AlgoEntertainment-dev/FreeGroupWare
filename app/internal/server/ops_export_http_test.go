package server_test

import (
	"bytes"
	"context"
	"encoding/csv"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/xuri/excelize/v2"

	"gyomu/app/internal/cost"
	"gyomu/app/internal/expense"
	"gyomu/app/internal/testfixture"
	"gyomu/app/internal/timeutil"
)

// 案件・工程・在庫・経費・備品・車両・クレーム・作業時間・期限の一覧の出力と、経費の月ごとの集計を確かめる。
//   - 権限の無い人は出力できない（403）
//   - 一覧と同じ条件・同じ見られる範囲（ほかの部署の経費は入らない）
//   - 画面で見せない項目（予定の原価・原価）は、見られない人の出力に列ごと出さない
//   - 見出しは日本語、CSV は UTF-8 BOM 付き、Excel の金額・数量は数値のセル

// exportFile は出力の API の応答。
type exportFile struct {
	status int
	body   []byte
	header http.Header
}

func (c *client) export(path string) exportFile {
	c.t.Helper()
	resp := c.rawGet(path)
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		c.t.Fatal(err)
	}
	return exportFile{status: resp.StatusCode, body: body, header: resp.Header}
}

// csvTable は CSV を読む（UTF-8 BOM が付いていること・ダウンロードとして返ることも確かめる）。1 行目は見出し。
func (e exportFile) csvTable(t *testing.T, what string) [][]string {
	t.Helper()
	if e.status != http.StatusOK {
		t.Fatalf("%sを出力できません: %d %s", what, e.status, string(e.body))
	}
	if !bytes.HasPrefix(e.body, []byte{0xEF, 0xBB, 0xBF}) {
		t.Fatalf("%sの CSV に UTF-8 BOM が付いていません（Excel で文字化けします）", what)
	}
	if cd := e.header.Get("Content-Disposition"); !strings.HasPrefix(cd, "attachment;") || !strings.Contains(cd, ".csv") {
		t.Errorf("%sが CSV のダウンロードとして返っていません: %q", what, cd)
	}
	rows, err := csv.NewReader(bytes.NewReader(e.body[3:])).ReadAll()
	if err != nil {
		t.Fatalf("%sの CSV を読めません: %v", what, err)
	}
	if len(rows) == 0 {
		t.Fatalf("%sの CSV に見出しがありません", what)
	}
	return rows
}

func headerIndex(header []string, name string) int {
	for i, h := range header {
		if h == name {
			return i
		}
	}
	return -1
}

// rowWith は、列 name の値が value の行を返す（無ければ nil）。rows の 1 行目は見出し。
func rowWith(rows [][]string, name, value string) []string {
	i := headerIndex(rows[0], name)
	if i < 0 {
		return nil
	}
	for _, r := range rows[1:] {
		if i < len(r) && r[i] == value {
			return r
		}
	}
	return nil
}

func cellOf(rows [][]string, row []string, name string) string {
	i := headerIndex(rows[0], name)
	if i < 0 || i >= len(row) {
		return ""
	}
	return row[i]
}

// xlsxTable は Excel の最初のシートの、見出しの行から下。
type xlsxTable struct {
	f      *excelize.File
	sheet  string
	header []string
	top    int // 見出しの行番号（1 始まり）
	rows   [][]string
}

func (e exportFile) xlsxTable(t *testing.T, what, firstHeader string) *xlsxTable {
	t.Helper()
	if e.status != http.StatusOK {
		t.Fatalf("%sを出力できません: %d %s", what, e.status, string(e.body))
	}
	if ct := e.header.Get("Content-Type"); !strings.Contains(ct, "spreadsheetml") {
		t.Errorf("%sが Excel の形式で返っていません: %q", what, ct)
	}
	if cd := e.header.Get("Content-Disposition"); !strings.Contains(cd, ".xlsx") {
		t.Errorf("%sのファイル名が .xlsx ではありません: %q", what, cd)
	}
	f, err := excelize.OpenReader(bytes.NewReader(e.body))
	if err != nil {
		t.Fatalf("%sの Excel を読めません: %v", what, err)
	}
	t.Cleanup(func() { _ = f.Close() })
	sheet := f.GetSheetName(0)
	all, err := f.GetRows(sheet)
	if err != nil {
		t.Fatal(err)
	}
	for i, r := range all {
		if len(r) > 0 && r[0] == firstHeader {
			return &xlsxTable{f: f, sheet: sheet, header: r, top: i + 1, rows: all[i+1:]}
		}
	}
	t.Fatalf("%sの Excel に見出し「%s」がありません: %v", what, firstHeader, all)
	return nil
}

// number は、列 keyCol が key の行の、列 name のセルが数値のセルであることを確かめて値を返す。
func (x *xlsxTable) number(t *testing.T, keyCol, key, name string) float64 {
	t.Helper()
	ki, ci := headerIndex(x.header, keyCol), headerIndex(x.header, name)
	if ki < 0 || ci < 0 {
		t.Fatalf("見出し「%s」「%s」がありません: %v", keyCol, name, x.header)
	}
	for n, r := range x.rows {
		if ki >= len(r) || r[ki] != key {
			continue
		}
		cell, _ := excelize.CoordinatesToCellName(ci+1, x.top+1+n)
		typ, err := x.f.GetCellType(x.sheet, cell)
		if err != nil {
			t.Fatal(err)
		}
		if typ == excelize.CellTypeSharedString || typ == excelize.CellTypeInlineString {
			t.Fatalf("%s（%s の「%s」）が文字列のセルです。数値のセルにしてください", cell, key, name)
		}
		raw, _ := x.f.GetCellValue(x.sheet, cell, excelize.Options{RawCellValue: true})
		v, err := strconv.ParseFloat(raw, 64)
		if err != nil {
			t.Fatalf("%s（%s の「%s」）の値が数値ではありません: %q", cell, key, name, raw)
		}
		return v
	}
	t.Fatalf("「%s」が「%s」の行がありません", keyCol, key)
	return 0
}

// exportAudits は、操作履歴に残った出力の数（出力した表の名前ごと）。
func (h *harness) exportAudits(t *testing.T, target string) int {
	t.Helper()
	var n int
	if err := h.db.Read().QueryRowContext(context.Background(),
		`SELECT COUNT(*) FROM audit_log WHERE action = 'export' AND target_type = ?`, target).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// noExpenseApproval は経費の承認を使わない設定にする（申請すると、そのまま承認済み（精算待ち）になる）。
func (oh *opsHarness) noExpenseApproval(t *testing.T) {
	t.Helper()
	if _, err := oh.db.Write().ExecContext(context.Background(),
		`UPDATE approval_target_type SET enabled = 0 WHERE code = 'expense_request'`); err != nil {
		t.Fatal(err)
	}
}

func expenseLine(spentOn, category, description string, amount int64, taxRate int) map[string]any {
	return map[string]any{"spent_on": spentOn, "category": category, "description": description, "amount": amount, "tax_rate": taxRate}
}

// newExpense は経費を作る。submit なら申請する（承認を使わない設定なら、そのまま承認済みになる）。
func (oh *opsHarness) newExpense(t *testing.T, c *client, title string, submit bool, lines ...map[string]any) int64 {
	t.Helper()
	id := createdID(t, c.do("POST", "/api/expenses", map[string]any{"title": title, "lines": lines}), "経費")
	if submit {
		if res := c.do("POST", fmt.Sprintf("/api/expenses/%d/submit", id), map[string]any{}); res.status != http.StatusOK {
			t.Fatalf("経費を申請できません: %d %s", res.status, res.errorMessage())
		}
	}
	return id
}

var opsExportPaths = []string{
	"/api/projects/export", "/api/process/gantt/export", "/api/work-logs/export", "/api/items/export", "/api/stock/moves/export",
	"/api/expenses/export", "/api/expenses/summary", "/api/expenses/summary/export", "/api/equipment/export",
	"/api/equipment-loans/export", "/api/vehicles/export", "/api/vehicles/logs/export", "/api/claims/export", "/api/deadlines/export",
}

func TestOpsExportsNeedPermission(t *testing.T) {
	oh := newOpsHarness(t)
	testfixture.User(t, oh.db, "nobody", "権限なし", 0)
	nobody := oh.login("nobody", testfixture.TestPassword)
	for _, p := range opsExportPaths {
		for _, format := range []string{"csv", "xlsx"} {
			path := p + "?format=" + format
			if res := nobody.do("GET", path, nil); res.status != http.StatusForbidden {
				t.Errorf("権限の無い人が %s を出力できました: %d", path, res.status)
			}
		}
	}
	// 閲覧専用は作業時間を記録する権限が無いので、作業時間の出力もできない
	if res := oh.viewer.do("GET", "/api/work-logs/export?format=csv", nil); res.status != http.StatusForbidden {
		t.Errorf("閲覧専用が作業時間の記録を出力できました: %d", res.status)
	}
	// 断った出力は、操作履歴に「出力した」と残さない
	var n int
	if err := oh.db.Read().QueryRowContext(context.Background(),
		`SELECT COUNT(*) FROM audit_log WHERE action = 'export' AND actor_login_id IN ('nobody', 'view')`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Errorf("断った出力が操作履歴に %d 件残っています", n)
	}
}

func TestProjectAndTaskExports(t *testing.T) {
	oh := newOpsHarness(t)
	openID := createdID(t, oh.admin.do("POST", "/api/projects", map[string]any{
		"name": "倉庫の棚の入れ替え", "status": "active", "revenue_amount": 100000, "budget_material": 30000,
		"start_on": todayPlus(-3), "due_on": todayPlus(20),
	}), "案件")
	createdID(t, oh.admin.do("POST", "/api/projects", map[string]any{"name": "取りやめた改修", "status": "cancelled"}), "中止の案件")
	createdID(t, oh.admin.do("POST", fmt.Sprintf("/api/projects/%d/tasks", openID), map[string]any{
		"name": "棚の組立", "assignee_employee_id": oh.empID, "planned_start_on": todayPlus(-1), "planned_end_on": todayPlus(3), "progress": 50,
	}), "工程")

	// 一般社員: 一覧と同じ条件（終わっていない案件）。予定の原価・原価は画面で見られないので列ごと出さない
	res := oh.emp.export("/api/projects/export?format=csv&open=1")
	rows := res.csvTable(t, "案件一覧")
	if !strings.Contains(res.header.Get("Content-Disposition"), url.PathEscape("案件一覧_")) {
		t.Errorf("ファイル名が「案件一覧_日時」になっていません: %q", res.header.Get("Content-Disposition"))
	}
	p := rowWith(rows, "案件名", "倉庫の棚の入れ替え")
	if p == nil {
		t.Fatalf("終わっていない案件が出力にありません: %v", rows)
	}
	if rowWith(rows, "案件名", "取りやめた改修") != nil {
		t.Error("一覧の絞り込み（終わっていない案件）が出力に効いていません")
	}
	if got := cellOf(rows, p, "売上（税抜）"); got != "100000" {
		t.Errorf("売上（税抜）: %q", got)
	}
	for _, h := range []string{"予定の原価（材料費）", "原価の合計", "粗利"} {
		if headerIndex(rows[0], h) >= 0 {
			t.Errorf("一般社員の出力に「%s」の列があります", h)
		}
	}

	// 管理者: 予定の原価・原価・粗利の列が付き、金額・率は数値のセル
	x := oh.admin.export("/api/projects/export?format=xlsx&open=1").xlsxTable(t, "案件一覧", "案件番号")
	for name, want := range map[string]float64{"売上（税抜）": 100000, "予定の原価（材料費）": 30000, "予定の原価（合計）": 30000,
		"原価の合計": 0, "粗利": 100000, "粗利率（%）": 100, "工程の進み具合（%）": 50, "工程の数": 1} {
		if v := x.number(t, "案件名", "倉庫の棚の入れ替え", name); v != want {
			t.Errorf("管理者の出力の「%s」: %v（%v のはず）", name, v, want)
		}
	}

	// 作業工程表: 工程表と同じ条件（自分が担当の工程だけ）
	rows = oh.emp.export("/api/process/gantt/export?format=csv&mine=1").csvTable(t, "作業工程表")
	if r := rowWith(rows, "工程", "棚の組立"); r == nil || cellOf(rows, r, "担当") != "佐藤 花子" || cellOf(rows, r, "案件名") != "倉庫の棚の入れ替え" {
		t.Errorf("担当の工程が出力にありません: %v", rows)
	}
	if rows := oh.other.export("/api/process/gantt/export?format=csv&mine=1").csvTable(t, "作業工程表（ほかの人）"); len(rows) != 1 {
		t.Errorf("自分が担当の工程だけの出力に、ほかの人の工程が入っています: %v", rows)
	}
	x = oh.viewer.export("/api/process/gantt/export?format=xlsx").xlsxTable(t, "作業工程表", "案件番号")
	if v := x.number(t, "工程", "棚の組立", "進み具合（%）"); v != 50 {
		t.Errorf("進み具合: %v", v)
	}
	if res := oh.emp.do("GET", "/api/process/gantt/export?format=csv&from=2026-06-01&to=2026-01-01", nil); res.status != http.StatusBadRequest {
		t.Errorf("逆の期間の出力: %d（400 のはず）", res.status)
	}
	if n := oh.exportAudits(t, "案件一覧"); n != 2 {
		t.Errorf("案件一覧の出力の操作履歴: %d 件（2 件のはず）", n)
	}
	if n := oh.exportAudits(t, "作業工程表"); n != 3 {
		t.Errorf("作業工程表の出力の操作履歴: %d 件（3 件のはず）", n)
	}
}

func TestInventoryExports(t *testing.T) {
	oh := newOpsHarness(t)
	plate := createdID(t, oh.admin.do("POST", "/api/items", map[string]any{"name": "鋼板", "unit": "枚", "unit_cost": 1500, "reorder_point_milli": 5000}), "品目")
	bolt := createdID(t, oh.admin.do("POST", "/api/items", map[string]any{"name": "ボルト", "unit": "本", "unit_cost": 20}), "品目")
	createdID(t, oh.emp.do("POST", "/api/stock/moves", map[string]any{"item_id": plate, "kind": "receive", "quantity_milli": 2500, "moved_on": todayPlus(0)}), "入庫")
	createdID(t, oh.emp.do("POST", "/api/stock/moves", map[string]any{"item_id": bolt, "kind": "receive", "quantity_milli": 10000, "moved_on": todayPlus(-1)}), "入庫")

	// 品目: 数量は小数（2.5 枚）も数値のセル
	x := oh.viewer.export("/api/items/export?format=xlsx").xlsxTable(t, "品目一覧", "品目コード")
	for name, want := range map[string]float64{"手元の数量": 2.5, "使える数量": 2.5, "発注点": 5, "標準の単価（円・税抜）": 1500, "在庫金額（円）": 3750} {
		if v := x.number(t, "品名", "鋼板", name); v != want {
			t.Errorf("鋼板の「%s」: %v（%v のはず）", name, v, want)
		}
	}
	rows := oh.viewer.export("/api/items/export?format=csv&below=1").csvTable(t, "品目一覧（発注点を下回るもの）")
	if rowWith(rows, "品名", "鋼板") == nil || rowWith(rows, "品名", "ボルト") != nil {
		t.Errorf("一覧の絞り込み（発注点を下回るもの）が出力に効いていません: %v", rows)
	}

	// 入出庫の記録: 一覧と同じ条件（期間・品目）
	rows = oh.viewer.export("/api/stock/moves/export?format=csv&from="+todayPlus(0)+"&to="+todayPlus(0)).csvTable(t, "入出庫の記録")
	if len(rows) != 2 || cellOf(rows, rows[1], "品名") != "鋼板" || cellOf(rows, rows[1], "数量") != "2.5" || cellOf(rows, rows[1], "種類") != "入庫" {
		t.Errorf("期間で絞った入出庫の記録: %v", rows)
	}
	rows = oh.viewer.export(fmt.Sprintf("/api/stock/moves/export?format=csv&item_id=%d", bolt)).csvTable(t, "入出庫の記録（品目）")
	if len(rows) != 2 || cellOf(rows, rows[1], "品名") != "ボルト" {
		t.Errorf("品目で絞った入出庫の記録: %v", rows)
	}
	x = oh.viewer.export("/api/stock/moves/export?format=xlsx").xlsxTable(t, "入出庫の記録", "日付")
	if v := x.number(t, "品名", "ボルト", "数量"); v != 10 {
		t.Errorf("ボルトの数量: %v", v)
	}
	if v := x.number(t, "品名", "鋼板", "金額（円）"); v != 3750 {
		t.Errorf("鋼板の金額: %v", v)
	}
}

func TestExpenseExportFollowsScope(t *testing.T) {
	oh := newOpsHarness(t)
	oh.noExpenseApproval(t)
	oh.newExpense(t, oh.emp, "9月の交通費", true,
		expenseLine(todayPlus(-1), "transport", "電車", 1200, 10), expenseLine(todayPlus(-1), "supplies", "軍手", 1080, 8))
	oh.newExpense(t, oh.emp, "下書きの経費", false, expenseLine(todayPlus(-1), "meal", "打合せ", 3000, 10))
	oh.newExpense(t, oh.other, "製造部の通信費", true, expenseLine(todayPlus(-1), "communication", "携帯", 3300, 10))

	// 件名ごとの行数（明細ごとに 1 行）。一覧と同じく、ほかの部署の経費・ほかの人の下書きは入らない
	cases := []struct {
		name string
		c    *client
		want map[string]int
	}{
		{"本人（営業部・自分だけ）", oh.emp, map[string]int{"9月の交通費": 2, "下書きの経費": 1}},
		{"ほかの部署の人（製造部・自分だけ）", oh.other, map[string]int{"製造部の通信費": 1}},
		{"部門長（営業部と配下）", oh.boss, map[string]int{"9月の交通費": 2}},
		{"管理者（全社）", oh.admin, map[string]int{"9月の交通費": 2, "製造部の通信費": 1}},
		{"閲覧専用（自分だけ）", oh.viewer, map[string]int{}},
	}
	for _, tc := range cases {
		rows := tc.c.export("/api/expenses/export?format=csv").csvTable(t, "経費一覧（"+tc.name+"）")
		got := map[string]int{}
		for _, r := range rows[1:] {
			got[r[headerIndex(rows[0], "件名")]]++
		}
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%sの出力: %v（%v のはず）", tc.name, got, tc.want)
		}
	}
	// 一覧と同じ絞り込み（状態）
	if rows := oh.admin.export("/api/expenses/export?format=csv&status=paid").csvTable(t, "経費一覧（精算済み）"); len(rows) != 1 {
		t.Errorf("精算済みで絞った出力に行があります: %v", rows)
	}
	if rows := oh.emp.export("/api/expenses/export?format=csv&mine=1&status=draft").csvTable(t, "経費一覧（自分の下書き）"); len(rows) != 2 {
		t.Errorf("自分の下書きだけの出力: %v", rows)
	}
	// Excel: 金額は数値のセル。税抜・消費税は明細ごとに計算（案件の原価と同じ計算）
	x := oh.boss.export("/api/expenses/export?format=xlsx").xlsxTable(t, "経費一覧", "経費番号")
	if v := x.number(t, "内容", "電車", "金額（税込）"); v != 1200 {
		t.Errorf("電車の金額: %v", v)
	}
	if v := x.number(t, "内容", "電車", "税抜の金額"); v != float64(cost.ExTax(1200, 10)) {
		t.Errorf("電車の税抜の金額: %v", v)
	}
	if v := x.number(t, "内容", "軍手", "消費税"); v != float64(1080-cost.ExTax(1080, 8)) {
		t.Errorf("軍手の消費税: %v", v)
	}
	if v := x.number(t, "内容", "軍手", "税率（%）"); v != 8 {
		t.Errorf("軍手の税率: %v", v)
	}
}

// 月ごとの集計の応答（テスト用）。
type summaryAmount struct {
	Gross int64 `json:"gross"`
	Net   int64 `json:"net"`
	Tax   int64 `json:"tax"`
	Count int   `json:"count"`
}

type summaryRow struct {
	Key    string          `json:"key"`
	Label  string          `json:"label"`
	Sub    string          `json:"sub"`
	Months []summaryAmount `json:"months"`
	Total  summaryAmount   `json:"total"`
}

type summaryResponse struct {
	Summary struct {
		Months       []string     `json:"months"`
		Basis        string       `json:"basis"`
		ByCategory   []summaryRow `json:"by_category"`
		ByDepartment []summaryRow `json:"by_department"`
		ByEmployee   []summaryRow `json:"by_employee"`
		Totals       summaryRow   `json:"totals"`
	} `json:"summary"`
	ScopeLabel string `json:"scope_label"`
}

func rowByLabel(rows []summaryRow, label string) *summaryRow {
	for i := range rows {
		if rows[i].Label == label {
			return &rows[i]
		}
	}
	return nil
}

func TestExpenseMonthlySummary(t *testing.T) {
	oh := newOpsHarness(t)
	oh.noExpenseApproval(t)
	now := time.Now().In(timeutil.JST)
	thisMonth := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, timeutil.JST)
	lastMonth := thisMonth.AddDate(0, -1, 0)
	first := thisMonth.Format(timeutil.DateLayout)                 // 今月 1 日（きょうより前か、きょう）
	mid := lastMonth.AddDate(0, 0, 14).Format(timeutil.DateLayout) // 先月 15 日
	thisYM, lastYM := thisMonth.Format("2006-01"), lastMonth.Format("2006-01")

	oh.newExpense(t, oh.emp, "交通費と軍手", true, expenseLine(mid, "transport", "電車", 1200, 10), expenseLine(first, "supplies", "軍手", 1080, 8))
	paid := oh.newExpense(t, oh.emp, "駐車場", true, expenseLine(first, "transport", "駐車場", 550, 10))
	oh.newExpense(t, oh.emp, "下書き（数えない）", false, expenseLine(first, "meal", "打合せ", 5000, 10))
	rejected := oh.newExpense(t, oh.emp, "却下（数えない）", true, expenseLine(first, "supplies", "高い工具", 9999, 10))
	oh.newExpense(t, oh.other, "製造部の通信費", true, expenseLine(first, "communication", "携帯", 3300, 10))
	// 却下された経費は数えない（承認の流れは別のテストで確かめているので、ここでは状態だけを変える）
	if _, err := oh.db.Write().ExecContext(context.Background(), `UPDATE expense_claim SET status = 'rejected' WHERE id = ?`, rejected); err != nil {
		t.Fatal(err)
	}
	if res := oh.admin.do("POST", "/api/expenses/settle", map[string]any{"ids": []int64{paid}, "paid_on": todayPlus(0)}); res.status != http.StatusOK {
		t.Fatalf("精算できません: %d %s", res.status, res.errorMessage())
	}

	period := "from=" + lastYM + "&to=" + thisYM
	get := func(c *client, query string) summaryResponse {
		t.Helper()
		res := c.do("GET", "/api/expenses/summary?"+query, nil)
		if res.status != http.StatusOK {
			t.Fatalf("月ごとの集計を読めません: %d %s", res.status, res.errorMessage())
		}
		var s summaryResponse
		res.decode(t, &s)
		return s
	}

	// 管理者（全社）: 先月 1,200（電車）、今月 1,080（軍手）+ 550（駐車場）+ 3,300（通信費）。下書き・却下は数えない
	s := get(oh.admin, period)
	if !reflect.DeepEqual(s.Summary.Months, []string{lastYM, thisYM}) || s.Summary.Basis != "spent" {
		t.Fatalf("月・数え方: %v %s", s.Summary.Months, s.Summary.Basis)
	}
	wantNet := cost.ExTax(1200, 10) + cost.ExTax(1080, 8) + cost.ExTax(550, 10) + cost.ExTax(3300, 10)
	tot := s.Summary.Totals
	if tot.Months[0].Gross != 1200 || tot.Months[1].Gross != 4930 || tot.Total.Gross != 6130 || tot.Total.Net != wantNet ||
		tot.Total.Tax != 6130-wantNet || tot.Total.Count != 4 {
		t.Errorf("合計: %+v（税抜 %d のはず）", tot, wantNet)
	}
	if r := rowByLabel(s.Summary.ByCategory, "交通費"); r == nil || r.Months[0].Gross != 1200 || r.Months[1].Gross != 550 || r.Total.Gross != 1750 || r.Total.Count != 2 {
		t.Errorf("交通費: %+v", r)
	}
	if r := rowByLabel(s.Summary.ByCategory, "消耗品費"); r == nil || r.Total.Gross != 1080 || r.Total.Net != cost.ExTax(1080, 8) {
		t.Errorf("消耗品費（却下は数えない）: %+v", r)
	}
	if r := rowByLabel(s.Summary.ByCategory, "会議・食事代"); r != nil {
		t.Errorf("下書きの経費が数えられています: %+v", r)
	}
	if r := rowByLabel(s.Summary.ByDepartment, "営業部"); r == nil || r.Total.Gross != 2830 {
		t.Errorf("営業部: %+v", r)
	}
	if r := rowByLabel(s.Summary.ByDepartment, "製造部"); r == nil || r.Total.Gross != 3300 {
		t.Errorf("製造部: %+v", r)
	}
	if r := rowByLabel(s.Summary.ByEmployee, "佐藤 花子"); r == nil || r.Total.Gross != 2830 || r.Sub != "営業部" {
		t.Errorf("佐藤 花子: %+v", r)
	}
	if s.ScopeLabel != "全社" {
		t.Errorf("見られる範囲の表示: %q", s.ScopeLabel)
	}

	// 見られる範囲: 部門長は営業部の分だけ。本人は自分の分だけ
	b := get(oh.boss, period)
	if b.Summary.Totals.Total.Gross != 2830 || len(b.Summary.ByDepartment) != 1 || b.Summary.ByDepartment[0].Label != "営業部" ||
		rowByLabel(b.Summary.ByEmployee, "田中 太郎") != nil || b.ScopeLabel != "自部署と配下" {
		t.Errorf("部門長の集計にほかの部署の経費が入っています: %+v %q", b.Summary.ByDepartment, b.ScopeLabel)
	}
	if e := get(oh.emp, period); e.Summary.Totals.Total.Gross != 2830 || e.ScopeLabel != "自分の経費だけ" {
		t.Errorf("本人の集計: %+v %q", e.Summary.Totals.Total, e.ScopeLabel)
	}
	if o := get(oh.other, period); o.Summary.Totals.Total.Gross != 3300 || rowByLabel(o.Summary.ByEmployee, "佐藤 花子") != nil {
		t.Errorf("製造部の人の集計: %+v", o.Summary.Totals.Total)
	}

	// 精算した日で数える: 精算済み（駐車場 550）だけ。月は精算した月（今月）
	p := get(oh.admin, period+"&basis=paid")
	if p.Summary.Basis != "paid" || p.Summary.Totals.Months[0].Gross != 0 || p.Summary.Totals.Months[1].Gross != 550 || p.Summary.Totals.Total.Count != 1 {
		t.Errorf("精算した日での集計: %+v", p.Summary.Totals)
	}

	// 出力（Excel・区分ごと）: 月ごとに税込と税抜、最後に合計の行。金額は数値のセル
	monthJP := func(tm time.Time) string { return fmt.Sprintf("%d年%d月", tm.Year(), int(tm.Month())) }
	x := oh.admin.export("/api/expenses/summary/export?format=xlsx&group_by=category&"+period).xlsxTable(t, "経費の月次集計", "区分")
	checks := []struct {
		key, col string
		want     float64
	}{
		{"交通費", "合計（税込）", 1750},
		{"交通費", monthJP(lastMonth) + "（税込）", 1200},
		{"交通費", monthJP(thisMonth) + "（税抜）", float64(cost.ExTax(550, 10))},
		{"合計", "合計（税込）", 6130},
		{"合計", "合計（税抜）", float64(wantNet)},
		{"合計", "消費税", float64(6130 - wantNet)},
		{"合計", "明細の件数", 4},
	}
	for _, c := range checks {
		if v := x.number(t, "区分", c.key, c.col); v != c.want {
			t.Errorf("集計の出力の「%s」の「%s」: %v（%v のはず）", c.key, c.col, v, c.want)
		}
	}
	// 出力（CSV・社員ごと）: 部門長には自部署の人だけ
	rows := oh.boss.export("/api/expenses/summary/export?format=csv&group_by=employee&"+period).csvTable(t, "経費の月次集計（社員ごと）")
	if r := rowWith(rows, "社員", "佐藤 花子"); r == nil || cellOf(rows, r, "部署") != "営業部" || cellOf(rows, r, "合計（税込）") != "2830" {
		t.Errorf("部門長の社員ごとの出力: %v", rows)
	}
	if rowWith(rows, "社員", "田中 太郎") != nil {
		t.Error("部門長の出力に、ほかの部署の人が入っています")
	}
	// 期間の指定の誤りは 400（逆の順・24 か月を超える・形が違う）
	for _, bad := range []string{"from=2026-09&to=2026-01", "from=2024-01&to=2026-12", "from=2026/01&to=2026-02"} {
		if res := oh.admin.do("GET", "/api/expenses/summary?"+bad, nil); res.status != http.StatusBadRequest {
			t.Errorf("期間 %s の集計: %d（400 のはず）", bad, res.status)
		}
	}
	if n := oh.exportAudits(t, "経費の月次集計"); n != 2 {
		t.Errorf("集計の出力の操作履歴: %d 件（2 件のはず）", n)
	}
}

// 経費の税抜の計算は、案件の原価で経費の消費税を除く計算と同じであること（画面ごとに金額がずれないように）。
func TestExpenseNetOfTaxMatchesCost(t *testing.T) {
	for _, rate := range []int{0, 8, 10} {
		for amount := int64(1); amount <= 5000; amount++ {
			if got, want := expense.NetOfTax(amount, rate), cost.ExTax(amount, rate); got != want {
				t.Fatalf("%d 円・税率 %d%%: 経費 %d / 原価 %d", amount, rate, got, want)
			}
		}
	}
}

func TestEquipmentVehicleClaimExports(t *testing.T) {
	oh := newOpsHarness(t)
	projector := createdID(t, oh.admin.do("POST", "/api/equipment", map[string]any{"name": "プロジェクター", "category": "電子機器"}), "備品")
	createdID(t, oh.admin.do("POST", "/api/equipment", map[string]any{"name": "メジャー"}), "備品")
	createdID(t, oh.emp.do("POST", fmt.Sprintf("/api/equipment/%d/lend", projector), map[string]any{"due_on": todayPlus(3), "purpose": "説明会"}), "貸出")

	// 備品: いまの貸出の状況つき
	rows := oh.viewer.export("/api/equipment/export?format=csv").csvTable(t, "備品一覧")
	if r := rowWith(rows, "名前", "プロジェクター"); r == nil || cellOf(rows, r, "借りている人") != "佐藤 花子" || cellOf(rows, r, "状態") != "貸出中" ||
		cellOf(rows, r, "使う目的") != "説明会" || cellOf(rows, r, "返す予定の日") != strings.ReplaceAll(todayPlus(3), "-", "/") {
		t.Errorf("貸出中の備品の行: %v", rows)
	}
	if r := rowWith(rows, "名前", "メジャー"); r == nil || cellOf(rows, r, "借りている人") != "" {
		t.Errorf("貸していない備品の行: %v", rows)
	}
	if rows := oh.emp.export("/api/equipment/export?format=csv&mine=1").csvTable(t, "備品一覧（自分が借りているもの）"); len(rows) != 2 {
		t.Errorf("一覧の絞り込み（自分が借りているもの）が出力に効いていません: %v", rows)
	}
	// 貸出の記録（期間: その期間に貸し出していたもの）
	rows = oh.viewer.export("/api/equipment-loans/export?format=csv&from="+todayPlus(0)+"&to="+todayPlus(0)).csvTable(t, "貸出の記録")
	if r := rowWith(rows, "備品", "プロジェクター"); r == nil || cellOf(rows, r, "状況") != "貸出中" || cellOf(rows, r, "借りた人") != "佐藤 花子" {
		t.Errorf("貸出の記録: %v", rows)
	}
	if rows := oh.viewer.export("/api/equipment-loans/export?format=csv&to="+todayPlus(-1)).csvTable(t, "貸出の記録（前の期間）"); len(rows) != 1 {
		t.Errorf("貸し出す前の期間の記録に行があります: %v", rows)
	}

	// 車両と運転の記録
	car := createdID(t, oh.admin.do("POST", "/api/vehicles", map[string]any{"name": "営業車 1 号", "plate_no": "品川 500 あ 12-34", "odometer_km": 1000, "capacity": 5}), "車")
	createdID(t, oh.emp.do("POST", fmt.Sprintf("/api/vehicles/%d/logs", car), map[string]any{"driven_on": todayPlus(0), "start_km": 1000, "end_km": 1042, "purpose": "納品"}), "運転の記録")
	x := oh.viewer.export("/api/vehicles/export?format=xlsx").xlsxTable(t, "車両一覧", "車")
	if v := x.number(t, "車", "営業車 1 号", "走行距離（km）"); v != 1042 {
		t.Errorf("走行距離: %v", v)
	}
	if v := x.number(t, "車", "営業車 1 号", "乗車定員（人）"); v != 5 {
		t.Errorf("乗車定員: %v", v)
	}
	x = oh.viewer.export(fmt.Sprintf("/api/vehicles/logs/export?format=xlsx&vehicle_id=%d&from=%s&to=%s", car, todayPlus(0), todayPlus(0))).xlsxTable(t, "運転の記録", "運転した日")
	if v := x.number(t, "運転した人", "佐藤 花子", "走った距離（km）"); v != 42 {
		t.Errorf("走った距離: %v", v)
	}
	if rows := oh.viewer.export("/api/vehicles/logs/export?format=csv&to="+todayPlus(-1)).csvTable(t, "運転の記録（前の期間）"); len(rows) != 1 {
		t.Errorf("運転する前の期間の記録に行があります: %v", rows)
	}
	if res := oh.viewer.do("GET", "/api/vehicles/logs/export?format=csv&vehicle_id=999999", nil); res.status != http.StatusNotFound {
		t.Errorf("無い車の運転の記録の出力: %d（404 のはず）", res.status)
	}

	// クレーム: 一覧と同じ条件（対応が終わっていない・自分が担当）
	createdID(t, oh.admin.do("POST", "/api/claims", map[string]any{"title": "部品の傷", "received_on": todayPlus(0), "severity": "high",
		"assignee_employee_id": oh.empID, "response_due_on": todayPlus(2)}), "クレーム")
	createdID(t, oh.admin.do("POST", "/api/claims", map[string]any{"title": "箱のへこみ", "received_on": todayPlus(0), "assignee_employee_id": oh.otherID}), "クレーム")
	rows = oh.emp.export("/api/claims/export?format=csv&open=1&mine=1").csvTable(t, "クレーム一覧（自分が担当）")
	if len(rows) != 2 || cellOf(rows, rows[1], "件名") != "部品の傷" || cellOf(rows, rows[1], "重さ") != "重大" || cellOf(rows, rows[1], "担当") != "佐藤 花子" {
		t.Errorf("自分が担当のクレームの出力: %v", rows)
	}
	x = oh.viewer.export("/api/claims/export?format=xlsx").xlsxTable(t, "クレーム一覧", "番号")
	if v := x.number(t, "件名", "箱のへこみ", "対応の経過（件）"); v != 0 {
		t.Errorf("対応の経過の件数: %v", v)
	}
	for _, target := range []string{"備品一覧", "備品の貸出の記録", "車両一覧", "運転の記録", "クレーム一覧"} {
		if oh.exportAudits(t, target) == 0 {
			t.Errorf("「%s」の出力が操作履歴に残っていません", target)
		}
	}
}

func TestWorkLogAndDeadlineExports(t *testing.T) {
	oh := newOpsHarness(t)
	pid := createdID(t, oh.admin.do("POST", "/api/projects", map[string]any{"name": "社内の改修", "status": "active"}), "案件")
	createdID(t, oh.emp.do("POST", "/api/work-logs", map[string]any{"work_date": todayPlus(-1), "project_id": pid, "minutes": 90, "note": "組立"}), "作業の記録")

	x := oh.emp.export("/api/work-logs/export?format=xlsx&from="+todayPlus(-7)+"&to="+todayPlus(0)).xlsxTable(t, "作業時間の記録", "作業した日")
	if v := x.number(t, "メモ", "組立", "時間（分）"); v != 90 {
		t.Errorf("作業時間: %v", v)
	}
	rows := oh.emp.export("/api/work-logs/export?format=csv").csvTable(t, "作業時間の記録（CSV）")
	if r := rowWith(rows, "メモ", "組立"); r == nil || cellOf(rows, r, "時間（時:分）") != "1:30" || cellOf(rows, r, "案件名") != "社内の改修" {
		t.Errorf("作業時間の記録の CSV: %v", rows)
	}
	for _, h := range rows[0] {
		if strings.Contains(h, "単価") || strings.Contains(h, "労務費") {
			t.Errorf("作業時間の出力に単価・労務費の列「%s」があります", h)
		}
	}
	// ほかの人の作業時間は、権限の範囲の外なら出力できない（一覧と同じく「見つからない」）
	if res := oh.boss.do("GET", fmt.Sprintf("/api/work-logs/export?format=csv&employee_id=%d", oh.empID), nil); res.status != http.StatusNotFound {
		t.Errorf("範囲の外の人の作業時間の出力: %d（404 のはず）", res.status)
	}
	if rows := oh.other.export("/api/work-logs/export?format=csv").csvTable(t, "作業時間の記録（ほかの人）"); len(rows) != 1 {
		t.Errorf("ほかの人の出力に、佐藤さんの作業時間が入っています: %v", rows)
	}

	// 期限の一覧: 一覧と同じ条件（自分が担当のものだけ）
	createdID(t, oh.admin.do("POST", "/api/claims", map[string]any{"title": "納品の遅れ", "received_on": todayPlus(0),
		"assignee_employee_id": oh.empID, "response_due_on": todayPlus(2)}), "クレーム")
	if res := oh.admin.do("POST", "/api/deadlines/scan", map[string]any{}); res.status != http.StatusOK {
		t.Fatalf("期限の見回り: %d %s", res.status, res.errorMessage())
	}
	rows = oh.emp.export("/api/deadlines/export?format=csv&mine=1").csvTable(t, "期限の一覧")
	if len(rows) != 2 || !strings.Contains(cellOf(rows, rows[1], "内容"), "納品の遅れ") || cellOf(rows, rows[1], "残りの日数") != "2" ||
		cellOf(rows, rows[1], "種類") != "クレームの対応期限" {
		t.Errorf("期限の一覧の出力: %v", rows)
	}
	if rows := oh.other.export("/api/deadlines/export?format=csv&mine=1").csvTable(t, "期限の一覧（ほかの人）"); len(rows) != 1 {
		t.Errorf("担当でない人の「自分が担当のもの」の出力に行があります: %v", rows)
	}
}
