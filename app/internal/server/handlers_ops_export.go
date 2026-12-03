package server

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"gyomu/app/internal/cost"
	"gyomu/app/internal/expense"
	"gyomu/app/internal/export"
	"gyomu/app/internal/httpx"
	"gyomu/app/internal/modules"
	"gyomu/app/internal/opsscope"
	"gyomu/app/internal/project"
	"gyomu/app/internal/rbac"
	"gyomu/app/internal/timeutil"
	"gyomu/app/internal/vehicle"
)

// ---------------------------------------------------------------------------
// 案件・工程・在庫・経費・備品・車両・クレーム・作業時間・期限の一覧の出力（CSV / Excel）と、経費の月ごとの集計
//
// 一覧の API と同じ条件（条件を読む関数を一覧と共有する）・同じ見られる範囲・同じ項目の出し分けで書き出す。
// 画面で見えないもの（ほかの部署の経費・ほかの人の下書き・原価など）が、出力からは見えてしまわないようにするため。
// 出力したことは writeTableDownload が操作履歴に残す。
// ---------------------------------------------------------------------------

// exportCol は出力の表の 1 列（見出しと、数値のセルにするか）。
type exportCol struct {
	name    string
	numeric bool
}

func txtCol(name string) exportCol { return exportCol{name: name} }
func numCol(name string) exportCol { return exportCol{name: name, numeric: true} }

// newExportTable は、見出しと「数値の列か」を一緒に宣言して表を作る（見出しと数値の列の指定がずれないように）。
func newExportTable(name, title string, cols ...exportCol) *export.Table {
	t := &export.Table{Name: name, Title: title, Rows: [][]string{}}
	for _, c := range cols {
		t.Headers = append(t.Headers, c.name)
		t.Numeric = append(t.Numeric, c.numeric)
	}
	return t
}

// qtyCell は数量（1000 = 1）を「2.5」の形（桁区切りなし）にする。Excel では数値のセルになる。
func qtyCell(milli int64) string {
	sign := ""
	if milli < 0 {
		sign, milli = "-", -milli
	}
	s := strconv.FormatInt(milli/1000, 10)
	if frac := milli % 1000; frac != 0 {
		s += "." + strings.TrimRight(fmt.Sprintf("%03d", frac), "0")
	}
	return sign + s
}

// permilleCell は 1000 分率を百分率（「25.3」）にする。
func permilleCell(v int64) string {
	sign := ""
	if v < 0 {
		sign, v = "-", -v
	}
	s := strconv.FormatInt(v/10, 10)
	if v%10 != 0 {
		s += "." + strconv.FormatInt(v%10, 10)
	}
	return sign + s
}

// markIf は、当てはまるときだけ印の文字を返す（「遅れ」などの列）。
func markIf(ok bool, mark string) string {
	if ok {
		return mark
	}
	return ""
}

func choose(ok bool, yes, no string) string {
	if ok {
		return yes
	}
	return no
}

// dueLevelLabel は期限の近さ（overdue / soon）の表示名（画面の目印と同じ）。
func dueLevelLabel(level string) string {
	switch level {
	case "overdue":
		return "期限切れ"
	case "soon":
		return "もうすぐ"
	}
	return ""
}

// periodSuffix は表の名前に添える期間（「（2026/09/01〜2026/09/30）」）。
func periodSuffix(from, to string) string {
	if from == "" && to == "" {
		return ""
	}
	return fmt.Sprintf("（%s〜%s）", formatDateForExport(from), formatDateForExport(to))
}

// monthLabelJP は YYYY-MM を「2026年4月」にする。
func monthLabelJP(ym string) string {
	t, err := time.Parse("2006-01", ym)
	if err != nil {
		return ym
	}
	return fmt.Sprintf("%d年%d月", t.Year(), int(t.Month()))
}

// ---------------------------------------------------------------------------
// 案件・工程
// ---------------------------------------------------------------------------

// handleExportProjects は案件の一覧を出力する（一覧と同じ条件）。
//
// 予定の原価は、画面で見られる人（案件を変更できる人か、原価を見られる人）だけに出す。
// 原価・粗利は、原価を見られる人だけに出す（原価の画面と同じ。社員ごとの労務費（＝単価が分かるもの）は出さない）。
func (s *Server) handleExportProjects(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	p := principalFrom(ctx)
	enabled, err := modules.EnabledSet(ctx, s.db.Read())
	if err != nil {
		return err
	}
	showCost := enabled[modules.Cost] && p.Has(rbac.PermCostRead)
	showBudget := showCost || p.Has(rbac.PermProjectUpdate)

	// 一覧と同じ条件・同じ見られる範囲（案件を見る権限の範囲）の案件だけ
	f, err := s.projectFilter(r)
	if err != nil {
		return err
	}
	var list []project.Project
	for off := 0; off < maxExportRows; off += 500 {
		f.Limit, f.Offset = 500, off
		page, _, err := s.project.List(ctx, f)
		if err != nil {
			return err
		}
		list = append(list, page...)
		if len(page) < 500 {
			break
		}
	}
	var costs map[int64]cost.Report
	if showCost {
		ids := make([]int64, len(list))
		for i, x := range list {
			ids[i] = x.ID
		}
		// 原価・粗利は、原価を見る権限の範囲にも入る案件の分だけ（原価の画面と同じ。入らない案件の列は空にする）
		costAccess, err := s.opsAccess(ctx, rbac.PermCostRead)
		if err != nil {
			return err
		}
		visible, err := opsscope.VisibleIDs(ctx, s.db.Read(), opsscope.Project, ids, costAccess)
		if err != nil {
			return err
		}
		var costIDs []int64
		for _, id := range ids {
			if visible[id] {
				costIDs = append(costIDs, id)
			}
		}
		if costs, err = s.cost.ReportsFor(ctx, costIDs); err != nil {
			return err
		}
	}

	cols := []exportCol{txtCol("案件番号"), txtCol("案件名"), txtCol("お客様"), txtCol("受注番号"), txtCol("状態"), txtCol("担当"),
		txtCol("担当部署"), txtCol("開始日"), txtCol("納期"), txtCol("完了日"), txtCol("納期遅れ"), numCol("工程の数"),
		numCol("完了した工程"), numCol("工程の進み具合（%）"), numCol("売上（税抜）")}
	if showBudget {
		cols = append(cols, numCol("予定の原価（材料費）"), numCol("予定の原価（労務費）"), numCol("予定の原価（経費）"),
			numCol("予定の原価（外注費）"), numCol("予定の原価（合計）"))
	}
	if showCost {
		cols = append(cols, numCol("原価（材料費）"), numCol("原価（労務費）"), numCol("原価（経費）"), numCol("原価（外注費）"),
			numCol("原価の合計"), numCol("粗利"), numCol("粗利率（%）"))
	}
	cols = append(cols, txtCol("メモ"))
	t := newExportTable("案件一覧", "案件一覧", cols...)
	for _, x := range list {
		progress := ""
		if x.TaskCount > 0 {
			progress = strconv.Itoa(x.Progress)
		}
		revenue := yenCell(x.RevenueAmount)
		if x.RevenueHidden {
			revenue = "" // 受注を見てよくない人には、受注の金額を写した売上を出さない
		}
		row := []string{x.ProjectNo, x.Name, x.CustomerName, x.OrderNo, x.StatusLabel, x.ManagerName, x.DepartmentName,
			formatDateForExport(x.StartOn), formatDateForExport(x.DueOn), formatDateForExport(x.CompletedOn), markIf(x.Late, "遅れ"),
			strconv.Itoa(x.TaskCount), strconv.Itoa(x.TaskDone), progress, revenue}
		if showBudget {
			row = append(row, yenCell(x.BudgetMaterial), yenCell(x.BudgetLabor), yenCell(x.BudgetExpense), yenCell(x.BudgetOutsource),
				yenCell(x.BudgetTotal()))
		}
		if showCost {
			if c, ok := costs[x.ID]; ok {
				margin := ""
				if c.MarginPermille != nil {
					margin = permilleCell(*c.MarginPermille)
				}
				row = append(row, yenCell(c.MaterialStock+c.MaterialManual), yenCell(c.Labor), yenCell(c.ExpenseClaims+c.ExpenseManual),
					yenCell(c.Outsource), yenCell(c.TotalCost), yenCell(c.GrossProfit), margin)
			} else {
				row = append(row, "", "", "", "", "", "", "")
			}
		}
		row = append(row, x.Note)
		t.Rows = append(t.Rows, row)
	}
	return s.writeTableDownload(w, r, "案件一覧", *t)
}

// handleExportTasks は作業工程表の工程を出力する（工程表と同じ期間・同じ条件。終わっていない案件の工程）。
func (s *Server) handleExportTasks(w http.ResponseWriter, r *http.Request) error {
	from, to, assignee, err := ganttParams(r)
	if err != nil {
		return err
	}
	list, err := s.visibleGantt(r.Context(), from, to, assignee)
	if err != nil {
		return err
	}
	t := newExportTable("作業工程表", "作業工程表"+periodSuffix(from, to), txtCol("案件番号"), txtCol("案件名"), txtCol("案件の納期"),
		txtCol("工程"), txtCol("担当"), txtCol("予定の開始日"), txtCol("予定の終了日"), txtCol("実際に始めた日"), txtCol("実際に終えた日"),
		numCol("進み具合（%）"), txtCol("状態"), txtCol("遅れ"), txtCol("メモ"))
	for _, g := range list {
		t.Rows = append(t.Rows, []string{g.ProjectNo, g.ProjectName, formatDateForExport(g.ProjectDueOn), g.Name, g.AssigneeName,
			formatDateForExport(g.PlannedStartOn), formatDateForExport(g.PlannedEndOn), formatDateForExport(g.ActualStartOn),
			formatDateForExport(g.ActualEndOn), strconv.Itoa(g.Progress), g.StatusLabel, markIf(g.Late, "遅れ"), g.Note})
	}
	return s.writeTableDownload(w, r, "作業工程表", *t)
}

// handleExportWorkLogs は作業時間の記録を出力する（一覧と同じ: 本人か、権限の範囲の社員 1 人・期間）。
// 労務費・単価は出さない（作業時間だけ）。
func (s *Server) handleExportWorkLogs(w http.ResponseWriter, r *http.Request) error {
	f, err := s.workLogFilter(r)
	if err != nil {
		return err
	}
	t := newExportTable("作業時間の記録", "作業時間の記録"+periodSuffix(f.From, f.To), txtCol("作業した日"), txtCol("社員"),
		txtCol("案件番号"), txtCol("案件名"), txtCol("工程"), numCol("時間（分）"), txtCol("時間（時:分）"), txtCol("メモ"), txtCol("記録した日時"))
	for off := 0; off < maxExportRows; off += 2000 {
		f.Limit, f.Offset = 2000, off
		list, err := s.cost.WorkLogs(r.Context(), f)
		if err != nil {
			return err
		}
		for _, l := range list {
			t.Rows = append(t.Rows, []string{formatDateForExport(l.WorkDate), l.EmployeeName, l.ProjectNo, l.ProjectName, l.TaskName,
				strconv.Itoa(l.Minutes), hm(l.Minutes), l.Note, formatDateTimeForExport(l.CreatedAt)})
		}
		if len(list) < 2000 {
			break
		}
	}
	return s.writeTableDownload(w, r, "作業時間の記録", *t)
}

// ---------------------------------------------------------------------------
// 在庫
// ---------------------------------------------------------------------------

// handleExportItems は在庫の品目の一覧を出力する（一覧と同じ条件）。数量は小数も数値のセルにする。
func (s *Server) handleExportItems(w http.ResponseWriter, r *http.Request) error {
	f, err := s.itemFilter(r)
	if err != nil {
		return err
	}
	list, err := s.inventory.Items(r.Context(), f)
	if err != nil {
		return err
	}
	t := newExportTable("品目一覧", "在庫の品目一覧", txtCol("品目コード"), txtCol("品名"), txtCol("単位"), txtCol("置き場所"),
		numCol("手元の数量"), numCol("引当済みの数量"), numCol("使える数量"), numCol("発注点"), numCol("標準の単価（円・税抜）"),
		numCol("在庫金額（円）"), txtCol("発注点を下回っている"), txtCol("使う品目"), txtCol("メモ"))
	for _, it := range list {
		reorder := ""
		if it.ReorderPointMilli > 0 {
			reorder = qtyCell(it.ReorderPointMilli)
		}
		t.Rows = append(t.Rows, []string{it.Code, it.Name, it.Unit, it.Location, qtyCell(it.OnHandMilli), qtyCell(it.AllocatedMilli),
			qtyCell(it.AvailableMilli), reorder, yenCell(it.UnitCost), yenCell(it.StockValue), markIf(it.BelowReorder, "下回っている"),
			choose(it.IsActive, "使う", "使わない"), it.Note})
	}
	return s.writeTableDownload(w, r, "品目一覧", *t)
}

// handleExportMoves は在庫の増減（入出庫）の記録を出力する（一覧と同じ条件: 品目・案件・期間）。
func (s *Server) handleExportMoves(w http.ResponseWriter, r *http.Request) error {
	f, err := s.moveFilter(r)
	if err != nil {
		return err
	}
	t := newExportTable("入出庫の記録", "入出庫の記録"+periodSuffix(f.From, f.To), txtCol("日付"), txtCol("品目コード"), txtCol("品名"),
		txtCol("種類"), numCol("数量"), txtCol("単位"), numCol("単価（円・税抜）"), numCol("金額（円）"), txtCol("案件番号"), txtCol("案件名"),
		txtCol("取り消し済み"), txtCol("メモ"), txtCol("記録した人"), txtCol("記録した日時"))
	for off := 0; off < maxExportRows; off += 1000 {
		f.Limit, f.Offset = 1000, off
		list, _, err := s.inventory.Moves(r.Context(), f)
		if err != nil {
			return err
		}
		// 案件の番号・名前は、その案件を見てよい行だけ（一覧と同じ）
		if err := s.hideMoveProjects(r.Context(), list); err != nil {
			return err
		}
		for _, m := range list {
			t.Rows = append(t.Rows, []string{formatDateForExport(m.MovedOn), m.ItemCode, m.ItemName, m.KindLabel, qtyCell(m.QuantityMilli),
				m.Unit, yenCell(m.UnitCost), yenCell(m.Amount), m.ProjectNo, m.ProjectName, markIf(m.Cancelled, "取り消し済み"), m.Note,
				m.CreatedBy, formatDateTimeForExport(m.CreatedAt)})
		}
		if len(list) < 1000 {
			break
		}
	}
	return s.writeTableDownload(w, r, "入出庫の記録", *t)
}

// ---------------------------------------------------------------------------
// 経費
// ---------------------------------------------------------------------------

// handleExportExpenses は経費の一覧を明細ごとに出力する（一覧と同じ条件・同じ見られる範囲。ほかの人の下書きは出さない）。
// 税抜の金額と消費税は、明細ごとに税込の金額と税率から計算する（案件の原価と同じ計算）。
func (s *Server) handleExportExpenses(w http.ResponseWriter, r *http.Request) error {
	vis, f, err := s.expenseListFilter(r)
	if err != nil {
		return err
	}
	rows, err := s.expense.ExportRows(r.Context(), vis, f, maxExportRows)
	if err != nil {
		return err
	}
	// 明細の案件の番号・名前は、見る人がその案件を見てよい行だけ（本人の経費は出す。詳しい画面と同じ）
	if err := s.hideExportExpenseProjects(r, rows); err != nil {
		return err
	}
	t := newExportTable("経費一覧", "経費一覧（明細ごと）", txtCol("経費番号"), txtCol("件名"), txtCol("申請した人"), txtCol("部署"),
		txtCol("状態"), txtCol("申請した日時"), txtCol("承認・却下の日時"), txtCol("精算した日"), numCol("明細の行"), txtCol("使った日"),
		txtCol("区分"), txtCol("内容"), txtCol("案件番号"), txtCol("案件名"), numCol("金額（税込）"), numCol("税率（%）"),
		numCol("税抜の金額"), numCol("消費税"), txtCol("明細のメモ"), txtCol("申請のメモ"))
	for _, x := range rows {
		c := x.Claim
		row := []string{c.ClaimNo, c.Title, c.EmployeeName, c.DepartmentName, c.StatusLabel,
			formatDateTimeForExport(c.SubmittedAt), formatDateTimeForExport(c.DecidedAt), formatDateForExport(c.PaidOn)}
		if l := x.Line; l != nil {
			net := expense.NetOfTax(l.Amount, l.TaxRate)
			row = append(row, strconv.Itoa(l.LineNo), formatDateForExport(l.SpentOn), l.CategoryLabel, l.Description, l.ProjectNo,
				l.ProjectName, yenCell(l.Amount), strconv.Itoa(l.TaxRate), yenCell(net), yenCell(l.Amount-net), l.Note)
		} else {
			row = append(row, "", "", "", "", "", "", "", "", "", "", "")
		}
		row = append(row, c.Note)
		t.Rows = append(t.Rows, row)
	}
	return s.writeTableDownload(w, r, "経費一覧", *t)
}

// hideExportExpenseProjects は、出力する経費の明細のうち、見る人の本人の経費でない行の案件を、見てよくなければ外す。
func (s *Server) hideExportExpenseProjects(r *http.Request, rows []expense.ExportRow) error {
	ctx := r.Context()
	p := principalFrom(ctx)
	var ids []int64
	for _, x := range rows {
		own := p.EmployeeID != nil && *p.EmployeeID == x.Claim.EmployeeID
		if x.Line != nil && x.Line.ProjectID != nil && !own {
			ids = append(ids, *x.Line.ProjectID)
		}
	}
	visible, err := s.visibleProjects(ctx, ids)
	if err != nil {
		return err
	}
	for _, x := range rows {
		own := p.EmployeeID != nil && *p.EmployeeID == x.Claim.EmployeeID
		if l := x.Line; l != nil && l.ProjectID != nil && !own && !visible[*l.ProjectID] {
			l.ProjectID, l.ProjectNo, l.ProjectName, l.ProjectHidden = nil, "", "", true
		}
	}
	return nil
}

// expenseSummaryFilter は月ごとの集計の条件を読む。月の指定が無ければ「いつまで」は今月、「いつから」はその 5 か月前。
func expenseSummaryFilter(r *http.Request) expense.SummaryFilter {
	q := r.URL.Query()
	from, to := strings.TrimSpace(q.Get("from")), strings.TrimSpace(q.Get("to"))
	if to == "" {
		now := timeutil.Now().In(timeutil.JST)
		to = time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, timeutil.JST).Format("2006-01")
	}
	if from == "" {
		if t, err := time.Parse("2006-01", to); err == nil {
			from = t.AddDate(0, -5, 0).Format("2006-01")
		}
	}
	return expense.SummaryFilter{From: from, To: to, Basis: q.Get("basis")}
}

// expenseSummary は、見る人の経費を見られる範囲で月ごとに集計する（画面と出力で同じ集計を使う）。
func (s *Server) expenseSummary(r *http.Request) (*expense.Summary, string, error) {
	ctx := r.Context()
	p := principalFrom(ctx)
	vis, err := s.visibilityFor(ctx, rbac.PermExpenseRead)
	if err != nil {
		return nil, "", err
	}
	f := expenseSummaryFilter(r)
	if _, err := expense.SummaryMonths(f.From, f.To); err != nil {
		return nil, "", httpx.BadRequest(err.Error(), "集計する月を選び直してください。")
	}
	sum, err := s.expense.MonthlySummary(ctx, vis, f)
	if err != nil {
		return nil, "", err
	}
	scope, _ := p.Can(rbac.PermExpenseRead)
	label := scope.Label()
	switch {
	case vis.All:
		label = "全社"
	case vis.SelfOnly:
		label = "自分の経費だけ"
	}
	return sum, label, nil
}

// handleExpenseSummary は経費の月ごとの集計（区分ごと・部署ごと・社員ごと）を返す。
func (s *Server) handleExpenseSummary(w http.ResponseWriter, r *http.Request) error {
	sum, scopeLabel, err := s.expenseSummary(r)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"summary": sum, "scope_label": scopeLabel, "max_months": expense.SummaryMaxMonths})
	return nil
}

// handleExportExpenseSummary は経費の月ごとの集計を出力する（画面と同じ期間・数え方・まとめ方）。
// 月ごとに税込と税抜を並べ、最後の行に合計を置く。
func (s *Server) handleExportExpenseSummary(w http.ResponseWriter, r *http.Request) error {
	sum, _, err := s.expenseSummary(r)
	if err != nil {
		return err
	}
	var (
		rows    []expense.SummaryRow
		first   []string
		groupBy = r.URL.Query().Get("group_by")
		group   string
	)
	switch groupBy {
	case "department":
		rows, first, group = sum.ByDepartment, []string{"部署"}, "部署ごと"
	case "employee":
		rows, first, group = sum.ByEmployee, []string{"社員", "部署"}, "社員ごと"
	default:
		groupBy = "category"
		rows, first, group = sum.ByCategory, []string{"区分"}, "区分ごと"
	}
	basis := "使った日で集計・承認済みと精算済みの経費"
	if sum.Basis == expense.BasisPaid {
		basis = "精算した日で集計・精算済みの経費だけ"
	}
	cols := []exportCol{}
	for _, h := range first {
		cols = append(cols, txtCol(h))
	}
	for _, m := range sum.Months {
		cols = append(cols, numCol(monthLabelJP(m)+"（税込）"), numCol(monthLabelJP(m)+"（税抜）"))
	}
	cols = append(cols, numCol("合計（税込）"), numCol("合計（税抜）"), numCol("消費税"), numCol("明細の件数"))
	title := fmt.Sprintf("経費の月ごとの集計（%s〜%s・%s・%s）", monthLabelJP(sum.From), monthLabelJP(sum.To), basis, group)
	t := newExportTable("経費の月次集計", title, cols...)
	add := func(label []string, x expense.SummaryRow) {
		row := append([]string{}, label...)
		for _, a := range x.Months {
			row = append(row, yenCell(a.Gross), yenCell(a.Net))
		}
		row = append(row, yenCell(x.Total.Gross), yenCell(x.Total.Net), yenCell(x.Total.Tax), strconv.Itoa(x.Total.Count))
		t.Rows = append(t.Rows, row)
	}
	for _, x := range rows {
		if groupBy == "employee" {
			add([]string{x.Label, x.Sub}, x)
		} else {
			add([]string{x.Label}, x)
		}
	}
	if groupBy == "employee" {
		add([]string{"合計", ""}, sum.Totals)
	} else {
		add([]string{"合計"}, sum.Totals)
	}
	return s.writeTableDownload(w, r, "経費の月次集計", *t)
}

// ---------------------------------------------------------------------------
// 備品・車両・クレーム・期限
// ---------------------------------------------------------------------------

// handleExportEquipment は備品の一覧を、いまの貸出の状況つきで出力する（一覧と同じ条件）。
func (s *Server) handleExportEquipment(w http.ResponseWriter, r *http.Request) error {
	f, err := s.equipmentFilter(r)
	if err != nil {
		return err
	}
	list, err := s.equipment.List(r.Context(), f)
	if err != nil {
		return err
	}
	t := newExportTable("備品一覧", "備品一覧（貸出の状況つき）", txtCol("備品コード"), txtCol("名前"), txtCol("分類"), txtCol("置き場所"),
		txtCol("状態"), txtCol("管理する人"), txtCol("買った日"), txtCol("次の点検の期限"), txtCol("点検の期限の状況"), txtCol("借りている人"),
		txtCol("貸し出した日"), txtCol("返す予定の日"), txtCol("返す予定を過ぎている"), txtCol("使う目的"), txtCol("メモ"))
	for _, e := range list {
		row := []string{e.Code, e.Name, e.Category, e.Location, e.StatusLabel, e.ManagerName, formatDateForExport(e.PurchasedOn),
			formatDateForExport(e.InspectionDueOn), dueLevelLabel(e.InspectionLevel)}
		if l := e.Loan; l != nil {
			row = append(row, l.EmployeeName, formatDateForExport(l.LentOn), formatDateForExport(l.DueOn), markIf(l.Late, "過ぎている"), l.Purpose)
		} else {
			row = append(row, "", "", "", "", "")
		}
		row = append(row, e.Note)
		t.Rows = append(t.Rows, row)
	}
	return s.writeTableDownload(w, r, "備品一覧", *t)
}

// handleExportEquipmentLoans は備品の貸出の記録を出力する（一覧と同じ条件: 備品・貸出中だけ・自分が借りたもの・期間）。
func (s *Server) handleExportEquipmentLoans(w http.ResponseWriter, r *http.Request) error {
	f, err := s.loanFilter(r)
	if err != nil {
		return err
	}
	t := newExportTable("備品の貸出の記録", "備品の貸出の記録"+periodSuffix(f.From, f.To), txtCol("備品コード"), txtCol("備品"), txtCol("借りた人"),
		txtCol("借りた日"), txtCol("返す予定の日"), txtCol("返した日"), txtCol("状況"), txtCol("返す予定を過ぎている"), txtCol("使う目的"), txtCol("メモ"))
	for off := 0; off < maxExportRows; off += 1000 {
		f.Limit, f.Offset = 1000, off
		list, err := s.equipment.Loans(r.Context(), f)
		if err != nil {
			return err
		}
		for _, l := range list {
			t.Rows = append(t.Rows, []string{l.EquipmentCode, l.EquipmentName, l.EmployeeName, formatDateForExport(l.LentOn),
				formatDateForExport(l.DueOn), formatDateForExport(l.ReturnedOn), choose(l.ReturnedOn == "", "貸出中", "返却済み"),
				markIf(l.Late, "過ぎている"), l.Purpose, l.Note})
		}
		if len(list) < 1000 {
			break
		}
	}
	return s.writeTableDownload(w, r, "備品の貸出の記録", *t)
}

// handleExportVehicles は車両の一覧を出力する（一覧と同じ: 使わない車は、車両を管理する人が all=1 を付けたときだけ）。
func (s *Server) handleExportVehicles(w http.ResponseWriter, r *http.Request) error {
	list, err := s.visibleVehicles(r)
	if err != nil {
		return err
	}
	t := newExportTable("車両一覧", "車両一覧", txtCol("車"), txtCol("ナンバー"), numCol("乗車定員（人）"), txtCol("車検の期限"),
		txtCol("車検の期限の状況"), txtCol("保険の期限"), txtCol("保険の期限の状況"), numCol("走行距離（km）"), numCol("これからの予約（件）"),
		txtCol("使う車"), txtCol("メモ"))
	for _, v := range list {
		capacity := ""
		if v.Capacity > 0 {
			capacity = strconv.Itoa(v.Capacity)
		}
		t.Rows = append(t.Rows, []string{v.Name, v.PlateNo, capacity, formatDateForExport(v.InspectionDueOn), dueLevelLabel(v.InspectionLevel),
			formatDateForExport(v.InsuranceDueOn), dueLevelLabel(v.InsuranceLevel), strconv.FormatInt(v.OdometerKm, 10),
			strconv.Itoa(v.UpcomingCount), choose(v.IsActive, "使う", "使わない"), v.Note})
	}
	return s.writeTableDownload(w, r, "車両一覧", *t)
}

// handleExportVehicleLogs は運転の記録を出力する（vehicle_id・from・to）。
// 車を指定したときは、その車の画面と同じくすべての記録（削除した車は「見つかりません」）。
// すべての車のときは、一覧に出る車の分だけ（使わない車の記録は、車両を管理する人だけ）。
func (s *Server) handleExportVehicleLogs(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	f := vehicle.LogFilter{VehicleID: queryInt64(r, "vehicle_id"), From: dateParam(r, "from"), To: dateParam(r, "to")}
	if f.VehicleID > 0 {
		// 車両を見る権限の範囲の外の車は「見つかりません」（車の画面と同じ）
		if err := s.requireOpsRecord(ctx, opsscope.Vehicle, f.VehicleID, rbac.PermVehicleRead); err != nil {
			return err
		}
	}
	f.IncludeInactive = f.VehicleID > 0 || principalFrom(ctx).Has(rbac.PermVehicleManage)
	// 見られる車の、見られる運転の記録（運転した人の部署・自分の記録）だけ（車の画面・一覧と同じ）
	access, err := s.opsFilter(ctx, rbac.PermVehicleRead)
	if err != nil {
		return err
	}
	f.Access = access
	t := newExportTable("運転の記録", "運転の記録"+periodSuffix(f.From, f.To), txtCol("運転した日"), txtCol("車"), txtCol("運転した人"),
		numCol("出発時のメーター（km）"), numCol("到着時のメーター（km）"), numCol("走った距離（km）"), txtCol("行き先・目的"), txtCol("メモ"),
		txtCol("記録した日時"))
	for off := 0; off < maxExportRows; off += 1000 {
		f.Limit, f.Offset = 1000, off
		list, err := s.vehicle.ListLogs(ctx, f)
		if err != nil {
			return err
		}
		for _, l := range list {
			t.Rows = append(t.Rows, []string{formatDateForExport(l.DrivenOn), l.VehicleName, l.EmployeeName, strconv.FormatInt(l.StartKm, 10),
				strconv.FormatInt(l.EndKm, 10), strconv.FormatInt(l.DistanceKm, 10), l.Purpose, l.Note, formatDateTimeForExport(l.CreatedAt)})
		}
		if len(list) < 1000 {
			break
		}
	}
	return s.writeTableDownload(w, r, "運転の記録", *t)
}

// handleExportClaims はクレームの一覧を出力する（一覧と同じ条件）。
func (s *Server) handleExportClaims(w http.ResponseWriter, r *http.Request) error {
	f, err := s.claimFilter(r)
	if err != nil {
		return err
	}
	t := newExportTable("クレーム一覧", "クレーム一覧", txtCol("番号"), txtCol("受け付けた日"), txtCol("お客様"), txtCol("件名"),
		txtCol("受け付けた方法"), txtCol("重さ"), txtCol("状態"), txtCol("担当"), txtCol("受け付けた人"), txtCol("対応期限"),
		txtCol("期限切れ"), txtCol("解決した日"), numCol("対応の経過（件）"), txtCol("内容"), txtCol("原因"), txtCol("対応内容・再発防止策"),
		txtCol("関係する案件"), txtCol("受注番号"))
	for off := 0; off < maxExportRows; off += 500 {
		f.Limit, f.Offset = 500, off
		list, _, err := s.claim.List(r.Context(), f)
		if err != nil {
			return err
		}
		// ひも付けた受注・案件の番号は、それぞれを見てよい行だけ（一覧と同じ）
		if err := s.hideClaimOrders(r.Context(), list); err != nil {
			return err
		}
		if err := s.hideClaimProjects(r.Context(), list); err != nil {
			return err
		}
		for _, c := range list {
			t.Rows = append(t.Rows, []string{c.ClaimNo, formatDateForExport(c.ReceivedOn), c.CustomerName, c.Title, c.ChannelLabel,
				c.SeverityLabel, c.StatusLabel, c.AssigneeName, c.ReceivedByName, formatDateForExport(c.ResponseDueOn), markIf(c.Late, "期限切れ"),
				formatDateForExport(c.ResolvedOn), strconv.Itoa(c.ActionCount), c.Detail, c.Cause, c.Countermeasure, c.ProjectNo, c.OrderNo})
		}
		if len(list) < 500 {
			break
		}
	}
	return s.writeTableDownload(w, r, "クレーム一覧", *t)
}

// handleExportDeadlines は期限の一覧を出力する（一覧と同じ: 見られる連携元と範囲・状態・自分が担当のものだけ）。
func (s *Server) handleExportDeadlines(w http.ResponseWriter, r *http.Request) error {
	f, _, err := s.deadlineFilter(r)
	if err != nil {
		return err
	}
	f.Limit = 1000
	items, err := s.deadline.Items(r.Context(), f)
	if err != nil {
		return err
	}
	t := newExportTable("期限の一覧", "期限の一覧", txtCol("期限"), numCol("残りの日数"), txtCol("種類"), txtCol("内容"), txtCol("担当"),
		txtCol("状態"), txtCol("延ばした先の日"), txtCol("最後に知らせた日"), txtCol("完了した日時"), txtCol("自動で片付いた"))
	for _, it := range items {
		days := ""
		if it.Status != "done" {
			days = strconv.Itoa(it.DaysLeft)
		}
		t.Rows = append(t.Rows, []string{formatDateForExport(it.DueOn), days, it.SourceLabel, it.Title, it.AssigneeName, it.StatusLabel,
			formatDateForExport(it.SnoozedUntil), formatDateForExport(it.LastNotifiedOn), formatDateTimeForExport(it.CompletedAt),
			markIf(it.AutoClosed, "自動")})
	}
	return s.writeTableDownload(w, r, "期限の一覧", *t)
}
