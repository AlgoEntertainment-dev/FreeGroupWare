package expense

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"strconv"
	"time"

	"gyomu/app/internal/rbac"
)

// ---------------------------------------------------------------------------
// 一覧の出力（明細ごと）
// ---------------------------------------------------------------------------

// ExportRow は出力の 1 行。明細ごとに 1 行で、明細の無い経費（下書き）は Line を nil にして 1 行にする。
type ExportRow struct {
	Claim Claim
	Line  *Line
}

// ExportRows は、一覧と同じ条件・同じ見られる範囲の経費を、明細ごとに返す
// （経費は一覧と同じ並び順（指定が無ければ新しい順）、明細は行の順）。limit は経費の件数の上限。
func (s *Service) ExportRows(ctx context.Context, vis rbac.Visibility, f Filter, limit int) ([]ExportRow, error) {
	cond, args := listCond(vis, f)
	order := ListSort.OrderBy(f.Sort)
	claims, err := s.exportClaims(ctx, cond, args, order, limit)
	if err != nil {
		return nil, err
	}
	lines, err := s.exportLines(ctx, cond, args, order, limit)
	if err != nil {
		return nil, err
	}
	out := []ExportRow{}
	for _, c := range claims {
		ls := lines[c.ID]
		if len(ls) == 0 {
			out = append(out, ExportRow{Claim: c})
			continue
		}
		for i := range ls {
			out = append(out, ExportRow{Claim: c, Line: &ls[i]})
		}
	}
	return out, nil
}

func (s *Service) exportClaims(ctx context.Context, cond string, args []any, order string, limit int) ([]Claim, error) {
	rows, err := s.db.Read().QueryContext(ctx, `SELECT `+claimColumns+claimFrom+` WHERE `+cond+` ORDER BY `+order+` LIMIT ?`,
		append(append([]any{}, args...), limit)...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []Claim{}
	for rows.Next() {
		c, err := scanClaim(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// exportLines は、出力する経費（exportClaims と同じ条件・同じ並び順・同じ件数）の明細を、経費ごとに返す。
func (s *Service) exportLines(ctx context.Context, cond string, args []any, order string, limit int) (map[int64][]Line, error) {
	rows, err := s.db.Read().QueryContext(ctx, `
        SELECT l.claim_id, l.id, l.line_no, l.spent_on, l.category, l.description, l.amount, l.tax_rate, l.project_id,
               COALESCE(p.project_no, ''), COALESCE(p.name, ''), l.note
        FROM expense_line l LEFT JOIN project p ON p.id = l.project_id
        WHERE l.claim_id IN (SELECT c.id`+claimFrom+` WHERE `+cond+` ORDER BY `+order+` LIMIT ?)
        ORDER BY l.claim_id, l.line_no`, append(append([]any{}, args...), limit)...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := map[int64][]Line{}
	for rows.Next() {
		var claimID int64
		var l Line
		var project sql.NullInt64
		if err := rows.Scan(&claimID, &l.ID, &l.LineNo, &l.SpentOn, &l.Category, &l.Description, &l.Amount, &l.TaxRate, &project,
			&l.ProjectNo, &l.ProjectName, &l.Note); err != nil {
			return nil, err
		}
		l.ProjectID = nullID(project)
		l.CategoryLabel = CategoryLabel(l.Category)
		out[claimID] = append(out[claimID], l)
	}
	return out, rows.Err()
}

// ---------------------------------------------------------------------------
// 月ごとの集計
// ---------------------------------------------------------------------------

// 月の数え方。
const (
	// BasisSpent は、明細の「使った日」の月で数える（承認済み（精算待ち）と精算済みの経費）。
	BasisSpent = "spent"
	// BasisPaid は、経費の「精算した日」の月で数える（精算済みの経費だけ）。
	BasisPaid = "paid"
)

// SummaryMaxMonths は、一度に集計できる月の数。
const SummaryMaxMonths = 24

// categoryOrder は区分を並べる順（申請の画面の選択肢と同じ順）。
var categoryOrder = []string{"transport", "travel", "supplies", "meal", "communication", "entertainment", "other"}

// SummaryFilter は月ごとの集計の条件。
type SummaryFilter struct {
	// From・To は集計する月（YYYY-MM）。両端の月を含む
	From, To string
	// Basis は月の数え方（BasisSpent / BasisPaid）
	Basis string
}

// Amount は金額のまとまり。
type Amount struct {
	// Gross は税込の金額、Net は税抜の金額（明細ごとに税率から計算）、Tax は消費税（Gross − Net）
	Gross int64 `json:"gross"`
	Net   int64 `json:"net"`
	Tax   int64 `json:"tax"`
	// Count は明細の件数
	Count int `json:"count"`
}

func (a *Amount) add(gross, net int64) {
	a.Gross += gross
	a.Net += net
	a.Tax += gross - net
	a.Count++
}

// SummaryRow は集計の 1 行（区分・部署・社員のどれか 1 つ）。Months は Summary.Months と同じ順。
type SummaryRow struct {
	Key   string `json:"key"`
	Label string `json:"label"`
	// Sub は補足（社員の部署）
	Sub    string   `json:"sub"`
	Months []Amount `json:"months"`
	Total  Amount   `json:"total"`
}

// Summary は経費の月ごとの集計。
type Summary struct {
	From         string       `json:"from"`
	To           string       `json:"to"`
	Basis        string       `json:"basis"`
	Months       []string     `json:"months"`
	ByCategory   []SummaryRow `json:"by_category"`
	ByDepartment []SummaryRow `json:"by_department"`
	ByEmployee   []SummaryRow `json:"by_employee"`
	Totals       SummaryRow   `json:"totals"`
}

// NetOfTax は税込の金額から消費税を除いた金額（1 円未満は四捨五入）。
// 案件の原価で経費の消費税を除くときの計算（cost.ExTax）と同じにして、画面ごとに税抜の金額がずれないようにする。
func NetOfTax(amount int64, taxRate int) int64 {
	d := int64(100 + taxRate)
	return (amount*100 + d/2) / d
}

// SummaryMonths は From〜To の月（YYYY-MM）を順に返す。形が正しくない・逆の順・長すぎるときはエラー（利用者向けの文）。
func SummaryMonths(from, to string) ([]string, error) {
	f, err1 := time.Parse("2006-01", from)
	t, err2 := time.Parse("2006-01", to)
	if err1 != nil || err2 != nil || len(from) != 7 || len(to) != 7 {
		return nil, fmt.Errorf("集計する月の指定が正しくありません（例: 2026-04）。")
	}
	if t.Before(f) {
		return nil, fmt.Errorf("「いつまで」の月は「いつから」と同じか後の月にしてください。")
	}
	var out []string
	for m := f; !m.After(t); m = m.AddDate(0, 1, 0) {
		out = append(out, m.Format("2006-01"))
		if len(out) > SummaryMaxMonths {
			return nil, fmt.Errorf("一度に集計できるのは %d か月までです。", SummaryMaxMonths)
		}
	}
	return out, nil
}

func nextMonth(ym string) string {
	t, err := time.Parse("2006-01", ym)
	if err != nil {
		return ym
	}
	return t.AddDate(0, 1, 0).Format("2006-01")
}

// summaryBuilder は行ごとに金額を積み上げる。
type summaryBuilder struct {
	months []string
	index  map[string]int
	rows   map[string]*SummaryRow
	sortBy map[string][]string
}

func newSummaryBuilder(months []string, index map[string]int) *summaryBuilder {
	return &summaryBuilder{months: months, index: index, rows: map[string]*SummaryRow{}, sortBy: map[string][]string{}}
}

func (b *summaryBuilder) add(key, label, sub string, sortKey []string, month string, gross, net int64) {
	r, ok := b.rows[key]
	if !ok {
		r = &SummaryRow{Key: key, Label: label, Sub: sub, Months: make([]Amount, len(b.months))}
		b.rows[key] = r
		b.sortBy[key] = sortKey
	}
	r.Months[b.index[month]].add(gross, net)
	r.Total.add(gross, net)
}

// list は行を並べて返す（並べる順の値を先頭から比べる）。
func (b *summaryBuilder) list() []SummaryRow {
	keys := make([]string, 0, len(b.rows))
	for k := range b.rows {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		a, c := b.sortBy[keys[i]], b.sortBy[keys[j]]
		for n := 0; n < len(a) && n < len(c); n++ {
			if a[n] != c[n] {
				return a[n] < c[n]
			}
		}
		return keys[i] < keys[j]
	})
	out := make([]SummaryRow, 0, len(keys))
	for _, k := range keys {
		out = append(out, *b.rows[k])
	}
	return out
}

// pad は並べる順に使う数を、桁をそろえた文字列にする（文字列の比較で数の順になるように）。
func pad(n int64) string { return fmt.Sprintf("%012d", n) }

// MonthlySummary は、見られる範囲の経費を月ごとに集計する（区分ごと・部署ごと・社員ごと）。
//
//   - 数えるのは承認済み（精算待ち）と精算済みの経費。精算した日で数えるときは精算済みだけ
//   - 下書き・承認待ち・差戻し・却下・取下げの経費は数えない
//   - 部署は、申請した人のいまの部署で数える（一覧の見られる範囲と同じ）
//   - 税抜の金額は明細ごとに税率から計算して足す
func (s *Service) MonthlySummary(ctx context.Context, vis rbac.Visibility, f SummaryFilter) (*Summary, error) {
	months, err := SummaryMonths(f.From, f.To)
	if err != nil {
		return nil, err
	}
	basis := f.Basis
	if basis != BasisPaid {
		basis = BasisSpent
	}
	dateCol, statusCond := "l.spent_on", "c.status IN ('approved', 'paid')"
	if basis == BasisPaid {
		dateCol, statusCond = "c.paid_on", "c.status = 'paid' AND c.paid_on IS NOT NULL"
	}
	index := map[string]int{}
	for i, m := range months {
		index[m] = i
	}
	clause, scopeArgs := vis.DepartmentFilter("e.department_id", "e.id")
	args := append([]any{months[0] + "-01", nextMonth(months[len(months)-1]) + "-01"}, scopeArgs...)
	rows, err := s.db.Read().QueryContext(ctx, `
        SELECT substr(`+dateCol+`, 1, 7), l.category, l.amount, l.tax_rate,
               c.employee_id, e.last_name || ' ' || e.first_name, e.employee_no,
               e.department_id, COALESCE(d.name, ''), COALESCE(d.sort_order, 999999), COALESCE(d.code, '')
        FROM expense_line l
        JOIN expense_claim c ON c.id = l.claim_id
        JOIN employee e ON e.id = c.employee_id
        LEFT JOIN department d ON d.id = e.department_id
        WHERE c.deleted_at IS NULL AND `+statusCond+`
          AND `+dateCol+` >= ? AND `+dateCol+` < ? AND `+clause, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	catOrder := map[string]int{}
	for i, c := range categoryOrder {
		catOrder[c] = i
	}
	byCat := newSummaryBuilder(months, index)
	byDept := newSummaryBuilder(months, index)
	byEmp := newSummaryBuilder(months, index)
	total := &SummaryRow{Key: "total", Label: "合計", Months: make([]Amount, len(months))}
	for rows.Next() {
		var (
			month, category, empName, empNo, deptName, deptCode string
			amount, empID, deptSort                             int64
			rate                                                int
			dept                                                sql.NullInt64
		)
		if err := rows.Scan(&month, &category, &amount, &rate, &empID, &empName, &empNo, &dept, &deptName, &deptSort, &deptCode); err != nil {
			return nil, err
		}
		if _, ok := index[month]; !ok {
			continue
		}
		net := NetOfTax(amount, rate)
		order, ok := catOrder[category]
		if !ok {
			order = len(categoryOrder)
		}
		byCat.add(category, CategoryLabel(category), "", []string{pad(int64(order)), category}, month, amount, net)

		deptKey, deptLabel := "none", "（部署なし）"
		if dept.Valid {
			deptKey, deptLabel = strconv.FormatInt(dept.Int64, 10), deptName
		}
		deptSortKey := []string{pad(deptSort), deptCode, deptKey}
		if !dept.Valid {
			deptSortKey = []string{pad(1 << 40), "", ""}
		}
		byDept.add(deptKey, deptLabel, "", deptSortKey, month, amount, net)
		byEmp.add(strconv.FormatInt(empID, 10), empName, deptLabel, append(append([]string{}, deptSortKey...), empNo, pad(empID)), month, amount, net)

		total.Months[index[month]].add(amount, net)
		total.Total.add(amount, net)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return &Summary{
		From: months[0], To: months[len(months)-1], Basis: basis, Months: months,
		ByCategory: byCat.list(), ByDepartment: byDept.list(), ByEmployee: byEmp.list(), Totals: *total,
	}, nil
}
