package integrations

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"

	"gyomu/app/internal/audit"
	"gyomu/app/internal/biz"
	"gyomu/app/internal/sales"
	"gyomu/app/internal/store"
)

// ---------------------------------------------------------------------------
// 仕訳の候補を作る（利用者の依頼 §14・§15）
// ---------------------------------------------------------------------------
//
//   - 元にするのは、**発行した時点で固定した帳票の写し**・入金・返還請求書・精算した経費
//   - 1 つの元（請求書 1 通・入金 1 件・…）につき連携 ID（link_key）を 1 つだけ作る。
//     同じ売上・入金を二重に計上しない
//   - 対応表に無い区分は、勘定科目を空のままにして「未設定」の印を付ける。
//     未設定の候補は承認も書き出しもできない（システムが勝手に科目を決めない）
//   - 取り消した元（請求書の取消・返還請求書の取消・入金の取消）には、
//     **逆仕訳の候補**を作る（前の候補は消さない）
//   - すでに承認・書き出し・送信した候補は作り直さない。元が変わっていたら、その旨を知らせる

// JournalLine は仕訳の 1 行。
type JournalLine struct {
	ID          int64  `json:"id"`
	LineNo      int    `json:"line_no"`
	Side        string `json:"side"`
	Account     string `json:"account"`
	SubAccount  string `json:"sub_account"`
	TaxCategory string `json:"tax_category"`
	TaxRate     int    `json:"tax_rate"`
	Reduced     bool   `json:"reduced"`
	Amount      int64  `json:"amount"`
	TaxAmount   int64  `json:"tax_amount"`
	Department  string `json:"department"`
	Partner     string `json:"partner"`
	Memo        string `json:"memo"`
	Unmapped    bool   `json:"unmapped"`
	// MappingSource は、どの対応表の行から決めたか（画面の説明に使う）
	MappingSource string `json:"mapping_source"`
}

// JournalEntry は仕訳の候補 1 件。
type JournalEntry struct {
	ID             int64         `json:"id"`
	SourceType     string        `json:"source_type"`
	SourceID       int64         `json:"source_id"`
	SourceNo       string        `json:"source_no"`
	SourceLabel    string        `json:"source_label"`
	LinkKey        string        `json:"link_key"`
	Kind           string        `json:"kind"`
	EntryDate      string        `json:"entry_date"`
	DepartmentID   *int64        `json:"department_id"`
	CustomerID     *int64        `json:"customer_id"`
	CustomerName   string        `json:"customer_name"`
	Status         string        `json:"status"`
	StatusLabel    string        `json:"status_label"`
	Total          int64         `json:"total"`
	Memo           string        `json:"memo"`
	Unmapped       bool          `json:"unmapped"`
	RemoteSystem   string        `json:"remote_system"`
	RemoteID       string        `json:"remote_id"`
	RemoteSyncedAt string        `json:"remote_synced_at"`
	RemoteChanged  bool          `json:"remote_changed"`
	RemoteNote     string        `json:"remote_note"`
	SourceChanged  bool          `json:"source_changed"`
	ApprovedAt     string        `json:"approved_at"`
	ApprovedBy     string        `json:"approved_by"`
	ExportedAt     string        `json:"exported_at"`
	CancelledAt    string        `json:"cancelled_at"`
	CancelReason   string        `json:"cancel_reason"`
	Version        int           `json:"version"`
	Lines          []JournalLine `json:"lines"`
	// Balanced は、借方と貸方の合計が合っているか
	Balanced bool `json:"balanced"`
}

var journalStatusLabels = map[string]string{
	"draft": "候補", "approved": "承認済み", "exported": "書き出し済み", "sent": "送信済み",
	"failed": "送信に失敗", "cancelled": "取り消し",
}

// JournalBuildResult は、候補を作った結果。
type JournalBuildResult struct {
	Created  int      `json:"created"`
	Updated  int      `json:"updated"`
	Skipped  int      `json:"skipped"`
	Unmapped int      `json:"unmapped"`
	Reversal int      `json:"reversal"`
	Messages []string `json:"messages"`
}

// BuildJournals は、期間の売上・入金・返還・経費から仕訳の候補を作る（すでにある候補は状態を見て飛ばす）。
func (s *Service) BuildJournals(ctx context.Context, from, to string, actor biz.Actor) (*JournalBuildResult, error) {
	if from == "" || to == "" {
		return nil, biz.InvalidField("from", "期間を指定してください。")
	}
	if from > to {
		return nil, biz.InvalidField("to", "終わりの日は、始まりの日より後にしてください。")
	}
	q := s.db.Read()
	maps, err := loadMappings(ctx, q)
	if err != nil {
		return nil, err
	}
	names, err := loadNameMaps(ctx, q)
	if err != nil {
		return nil, err
	}
	b := &journalBuilder{s: s, maps: maps, names: names, res: &JournalBuildResult{Messages: []string{}}}
	if err := b.invoices(ctx, from, to, actor); err != nil {
		return nil, err
	}
	if err := b.payments(ctx, from, to, actor); err != nil {
		return nil, err
	}
	if err := b.creditNotes(ctx, from, to, actor); err != nil {
		return nil, err
	}
	if err := b.expenses(ctx, from, to, actor); err != nil {
		return nil, err
	}
	if b.res.Unmapped > 0 {
		b.res.Messages = append(b.res.Messages,
			fmt.Sprintf("%d 件は、対応表に無い区分があるため「未設定」のままです。対応表で勘定科目と税区分を決めてください。", b.res.Unmapped))
	}
	if b.res.Created+b.res.Updated == 0 {
		b.res.Messages = append(b.res.Messages, "新しく作れる候補はありませんでした。")
	}
	err = s.db.Tx(ctx, func(tx *sql.Tx) error {
		return audit.Write(ctx, tx, actor.Entry(audit.ActionCreate, "journal_entry", 0,
			fmt.Sprintf("会計の仕訳候補を作りました（%s〜%s。新規 %d 件・作り直し %d 件・未設定 %d 件）",
				from, to, b.res.Created, b.res.Updated, b.res.Unmapped),
			map[string]any{"from": from, "to": to}))
	})
	if err != nil {
		return nil, err
	}
	return b.res, nil
}

type journalBuilder struct {
	s     *Service
	maps  map[string]MappingRow
	names map[string]string
	res   *JournalBuildResult
}

// draft は、これから保存する候補。
type draft struct {
	SourceType   string
	SourceID     int64
	SourceNo     string
	Kind         string
	EntryDate    string
	DepartmentID *int64
	CustomerID   *int64
	Memo         string
	Lines        []JournalLine
	Fingerprint  string
}

func (d *draft) linkKey() string {
	return fmt.Sprintf("%s:%d:%s", d.SourceType, d.SourceID, d.Kind)
}

func (d *draft) totals() (debit, credit int64, unmapped bool) {
	for _, l := range d.Lines {
		if l.Unmapped {
			unmapped = true
		}
		if l.Side == "debit" {
			debit += l.Amount
		} else {
			credit += l.Amount
		}
	}
	return debit, credit, unmapped
}

// pair は、対応表の 1 行から、借方と貸方の 2 行を作る。
func (b *journalBuilder) pair(source, detail string, amount, tax int64, rate int, reduced bool,
	dept, partner, memo string) []JournalLine {
	m, ok := lookupMapping(b.maps, source, detail)
	debit := JournalLine{LineNo: 1, Side: "debit", Amount: amount, TaxRate: rate, Reduced: reduced,
		Department: dept, Partner: partner, Memo: memo}
	credit := JournalLine{LineNo: 2, Side: "credit", Amount: amount, TaxRate: rate, Reduced: reduced,
		Department: dept, Partner: partner, Memo: memo}
	if !ok {
		debit.Unmapped, credit.Unmapped = true, true
		return []JournalLine{debit, credit}
	}
	src := fmt.Sprintf("%s / %s", SourceLabel(source), DetailLabel(source, detail))
	debit.Account, debit.SubAccount, debit.TaxCategory = m.DebitAccount, m.DebitSub, m.DebitTax
	credit.Account, credit.SubAccount, credit.TaxCategory = m.CreditAccount, m.CreditSub, m.CreditTax
	debit.MappingSource, credit.MappingSource = src, src
	// 消費税の額は、税区分を付けた側（ふつうは売上・経費の側）に載せる
	if credit.TaxCategory != "" {
		credit.TaxAmount = tax
	} else if debit.TaxCategory != "" {
		debit.TaxAmount = tax
	}
	if m.Department != "" {
		debit.Department, credit.Department = m.Department, m.Department
	}
	if m.Partner != "" {
		debit.Partner, credit.Partner = m.Partner, m.Partner
	}
	return []JournalLine{debit, credit}
}

// memoFrom は摘要の規則を埋める。
func (b *journalBuilder) memoFrom(source, detail string, f map[string]string) string {
	m, ok := lookupMapping(b.maps, source, detail)
	rule := ""
	if ok {
		rule = m.MemoRule
	}
	if strings.TrimSpace(rule) == "" {
		rule = "{取引先} {伝票番号}"
	}
	for k, v := range f {
		rule = strings.ReplaceAll(rule, "{"+k+"}", v)
	}
	// 埋まらなかった差し込みは消す
	for _, k := range []string{"取引先", "伝票番号", "日付", "件名", "品目", "区分"} {
		rule = strings.ReplaceAll(rule, "{"+k+"}", "")
	}
	return strings.TrimSpace(strings.Join(strings.Fields(rule), " "))
}

func (b *journalBuilder) deptName(id *int64) string {
	if id == nil {
		return ""
	}
	return b.names["department\x1f"+fmt.Sprintf("%d", *id)]
}

func (b *journalBuilder) partnerName(id *int64, fallback string) string {
	if id != nil {
		if v := b.names["partner\x1f"+fmt.Sprintf("%d", *id)]; v != "" {
			return v
		}
	}
	return fallback
}

func (b *journalBuilder) taxName(key, fallback string) string {
	if v := b.names["tax\x1f"+key]; v != "" {
		return v
	}
	return fallback
}

// ---------------------------------------------------------------------------
// 元ごとの組み立て
// ---------------------------------------------------------------------------

func (b *journalBuilder) invoices(ctx context.Context, from, to string, actor biz.Actor) error {
	rows, err := b.s.db.Read().QueryContext(ctx, `
        SELECT i.id, i.invoice_no, i.invoiced_on, i.status, i.department_id, i.customer_id,
               COALESCE(c.name, ''), COALESCE(i.cancelled_at, '')
        FROM invoice i LEFT JOIN customer c ON c.id = i.customer_id
        WHERE i.deleted_at IS NULL AND i.invoiced_on BETWEEN ? AND ?
          AND i.status IN ('issued','cancelled')
        ORDER BY i.invoiced_on, i.id`, from, to)
	if err != nil {
		return err
	}
	type inv struct {
		id                    int64
		no, date, status      string
		dept, customer        sql.NullInt64
		customerName, cancelA string
	}
	var list []inv
	for rows.Next() {
		var v inv
		if err := rows.Scan(&v.id, &v.no, &v.date, &v.status, &v.dept, &v.customer, &v.customerName, &v.cancelA); err != nil {
			_ = rows.Close()
			return err
		}
		list = append(list, v)
	}
	_ = rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}

	for _, v := range list {
		snap, err := sales.LoadSnapshot(ctx, b.s.db.Read(), "invoice", v.id)
		if err != nil {
			return err
		}
		if snap == nil || snap.Snapshot == nil {
			b.res.Skipped++
			b.res.Messages = append(b.res.Messages,
				fmt.Sprintf("請求書 %s は、発行した時点の写しがないため仕訳にできません（「発行した時点の内容で固定」を先に行ってください）。", v.no))
			continue
		}
		dept, cust := nullInt(v.dept), nullInt(v.customer)
		d := &draft{SourceType: "invoice", SourceID: v.id, SourceNo: v.no, Kind: "main",
			EntryDate: snap.Snapshot.Date, DepartmentID: dept, CustomerID: cust}
		partner := b.partnerName(cust, snap.Snapshot.Recipient.Name)
		deptName := b.deptName(dept)
		line := 0
		for _, tr := range snap.Snapshot.TaxRows {
			amount := tr.Taxable + tr.Tax
			if amount == 0 {
				continue
			}
			key := taxKey(tr.TaxRate, tr.TaxRate == 8)
			memo := b.memoFrom(SourceSales, key, map[string]string{
				"取引先": partner, "伝票番号": v.no, "日付": snap.Snapshot.Date,
				"件名": snap.Snapshot.Subject, "区分": "売上"})
			for _, l := range b.pair(SourceSales, key, amount, tr.Tax, tr.TaxRate, tr.TaxRate == 8,
				deptName, partner, memo) {
				line++
				l.LineNo = line
				if l.TaxCategory != "" {
					l.TaxCategory = b.taxName(key, l.TaxCategory)
				}
				d.Lines = append(d.Lines, l)
			}
			d.Memo = memo
		}
		if len(d.Lines) == 0 {
			b.res.Skipped++
			continue
		}
		d.Fingerprint = fingerprint(snap.FixedAt, v.status, snap.Snapshot.Total)
		if err := b.save(ctx, d, actor); err != nil {
			return err
		}
		// 取り消した請求書には、逆仕訳の候補を作る
		if v.status == "cancelled" {
			rev := reverse(d, v.cancelA)
			if err := b.save(ctx, rev, actor); err != nil {
				return err
			}
		}
	}
	return nil
}

func (b *journalBuilder) payments(ctx context.Context, from, to string, actor biz.Actor) error {
	rows, err := b.s.db.Read().QueryContext(ctx, `
        SELECT p.id, p.paid_on, p.amount, p.method, p.department_id, p.customer_id, COALESCE(c.name, ''),
               COALESCE(p.cancelled_at, '')
        FROM payment p LEFT JOIN customer c ON c.id = p.customer_id
        WHERE p.deleted_at IS NULL AND p.paid_on BETWEEN ? AND ?
        ORDER BY p.paid_on, p.id`, from, to)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var (
			id             int64
			date, method   string
			amount         int64
			dept, customer sql.NullInt64
			name, cancelA  string
		)
		if err := rows.Scan(&id, &date, &amount, &method, &dept, &customer, &name, &cancelA); err != nil {
			return err
		}
		d, c := nullInt(dept), nullInt(customer)
		partner := b.partnerName(c, name)
		memo := b.memoFrom(SourcePayment, method, map[string]string{
			"取引先": partner, "日付": date, "区分": DetailLabel(SourcePayment, method)})
		dr := &draft{SourceType: "payment", SourceID: id, SourceNo: fmt.Sprintf("入金 %d", id), Kind: "main",
			EntryDate: date, DepartmentID: d, CustomerID: c, Memo: memo}
		for i, l := range b.pair(SourcePayment, method, amount, 0, 0, false, b.deptName(d), partner, memo) {
			l.LineNo = i + 1
			dr.Lines = append(dr.Lines, l)
		}
		dr.Fingerprint = fingerprint(date, method, amount)
		if err := b.save(ctx, dr, actor); err != nil {
			return err
		}
		if cancelA != "" {
			if err := b.save(ctx, reverse(dr, cancelA), actor); err != nil {
				return err
			}
		}
	}
	return rows.Err()
}

func (b *journalBuilder) creditNotes(ctx context.Context, from, to string, actor biz.Actor) error {
	rows, err := b.s.db.Read().QueryContext(ctx, `
        SELECT n.id, n.credit_no, n.credited_on, n.kind, n.status, n.department_id, n.customer_id,
               COALESCE(c.name, ''), n.reason, COALESCE(n.cancelled_at, '')
        FROM credit_note n LEFT JOIN customer c ON c.id = n.customer_id
        WHERE n.deleted_at IS NULL AND n.credited_on BETWEEN ? AND ?
        ORDER BY n.credited_on, n.id`, from, to)
	if err != nil {
		return err
	}
	type note struct {
		id                      int64
		no, date, kind, status  string
		dept, customer          sql.NullInt64
		name, reason, cancelled string
	}
	var list []note
	for rows.Next() {
		var v note
		if err := rows.Scan(&v.id, &v.no, &v.date, &v.kind, &v.status, &v.dept, &v.customer,
			&v.name, &v.reason, &v.cancelled); err != nil {
			_ = rows.Close()
			return err
		}
		list = append(list, v)
	}
	_ = rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}

	for _, v := range list {
		taxRows, err := b.creditTax(ctx, v.id)
		if err != nil {
			return err
		}
		source := creditSource(v.kind)
		dept, cust := nullInt(v.dept), nullInt(v.customer)
		partner := b.partnerName(cust, v.name)
		d := &draft{SourceType: "credit_note", SourceID: v.id, SourceNo: v.no, Kind: "main",
			EntryDate: v.date, DepartmentID: dept, CustomerID: cust}
		line := 0
		var total int64
		for _, tr := range taxRows {
			amount := tr.taxable + tr.tax
			if amount == 0 {
				continue
			}
			total += amount
			key := taxKey(tr.rate, tr.rate == 8)
			memo := b.memoFrom(source, key, map[string]string{
				"取引先": partner, "伝票番号": v.no, "日付": v.date,
				"件名": v.reason, "区分": sales.CreditKindLabel(v.kind)})
			for _, l := range b.pair(source, key, amount, tr.tax, tr.rate, tr.rate == 8,
				b.deptName(dept), partner, memo) {
				line++
				l.LineNo = line
				if l.TaxCategory != "" {
					l.TaxCategory = b.taxName(key, l.TaxCategory)
				}
				d.Lines = append(d.Lines, l)
			}
			d.Memo = memo
		}
		if len(d.Lines) == 0 {
			b.res.Skipped++
			continue
		}
		d.Fingerprint = fingerprint(v.date, v.status, total)
		if err := b.save(ctx, d, actor); err != nil {
			return err
		}
		if v.status == "cancelled" {
			if err := b.save(ctx, reverse(d, v.cancelled), actor); err != nil {
				return err
			}
		}
	}
	return nil
}

type creditTaxRow struct {
	rate         int
	taxable, tax int64
}

func (b *journalBuilder) creditTax(ctx context.Context, id int64) ([]creditTaxRow, error) {
	rows, err := b.s.db.Read().QueryContext(ctx,
		`SELECT tax_rate, taxable_amount, tax_amount FROM credit_note_tax WHERE credit_note_id = ? ORDER BY tax_rate DESC`, id)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []creditTaxRow
	for rows.Next() {
		var r creditTaxRow
		if err := rows.Scan(&r.rate, &r.taxable, &r.tax); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (b *journalBuilder) expenses(ctx context.Context, from, to string, actor biz.Actor) error {
	rows, err := b.s.db.Read().QueryContext(ctx, `
        SELECT c.id, c.claim_no, c.title, c.status, COALESCE(c.paid_on, ''), e.department_id,
               l.line_no, l.spent_on, l.category, l.description, l.amount, l.tax_rate
        FROM expense_claim c
        JOIN expense_line l ON l.claim_id = c.id
        JOIN employee e ON e.id = c.employee_id
        WHERE c.deleted_at IS NULL AND c.status IN ('approved','paid')
          AND l.spent_on BETWEEN ? AND ?
        ORDER BY c.id, l.line_no`, from, to)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	current := map[int64]*draft{}
	order := []int64{}
	for rows.Next() {
		var (
			claimID                   int64
			no, title, status, paidOn string
			dept                      sql.NullInt64
			lineNo                    int
			spentOn, category, desc   string
			amount                    int64
			rate                      int
		)
		if err := rows.Scan(&claimID, &no, &title, &status, &paidOn, &dept, &lineNo,
			&spentOn, &category, &desc, &amount, &rate); err != nil {
			return err
		}
		d, ok := current[claimID]
		if !ok {
			date := paidOn
			if date == "" {
				date = spentOn
			}
			d = &draft{SourceType: "expense", SourceID: claimID, SourceNo: no, Kind: "main",
				EntryDate: date, DepartmentID: nullInt(dept), Memo: title}
			current[claimID] = d
			order = append(order, claimID)
		}
		memo := b.memoFrom(SourceExpense, category, map[string]string{
			"件名": title, "日付": spentOn, "品目": desc, "区分": DetailLabel(SourceExpense, category)})
		// 経費の金額は税込。税率から消費税の額を割り戻す（端数は切り捨て）
		tax := int64(0)
		if rate > 0 {
			tax = amount * int64(rate) / int64(100+rate)
		}
		for _, l := range b.pair(SourceExpense, category, amount, tax, rate, rate == 8,
			b.deptName(nullInt(dept)), "", memo) {
			l.LineNo = len(d.Lines) + 1
			if l.TaxCategory != "" {
				l.TaxCategory = b.taxName(taxKey(rate, rate == 8), l.TaxCategory)
			}
			d.Lines = append(d.Lines, l)
		}
		d.Fingerprint = fingerprint(d.Fingerprint, status, amount)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, id := range order {
		if err := b.save(ctx, current[id], actor); err != nil {
			return err
		}
	}
	return nil
}

// reverse は、取り消した元への逆仕訳の候補を作る（借方と貸方を入れ替える）。
func reverse(d *draft, cancelledAt string) *draft {
	date := d.EntryDate
	if len(cancelledAt) >= 10 {
		date = cancelledAt[:10]
	}
	out := &draft{SourceType: d.SourceType, SourceID: d.SourceID, SourceNo: d.SourceNo, Kind: "reversal",
		EntryDate: date, DepartmentID: d.DepartmentID, CustomerID: d.CustomerID,
		Memo: strings.TrimSpace(d.Memo + " 取消"), Fingerprint: fingerprint(d.Fingerprint, "reversal", 0)}
	for i, l := range d.Lines {
		n := l
		n.LineNo = i + 1
		if l.Side == "debit" {
			n.Side = "credit"
		} else {
			n.Side = "debit"
		}
		n.Memo = strings.TrimSpace(l.Memo + " 取消")
		out.Lines = append(out.Lines, n)
	}
	return out
}

func fingerprint(parts ...any) string {
	h := sha256.Sum256([]byte(fmt.Sprint(parts...)))
	return hex.EncodeToString(h[:])
}

func nullInt(v sql.NullInt64) *int64 {
	if !v.Valid {
		return nil
	}
	n := v.Int64
	return &n
}

// save は候補を保存する（すでに承認・書き出し・送信したものは触らない）。
func (b *journalBuilder) save(ctx context.Context, d *draft, actor biz.Actor) error {
	debit, credit, unmapped := d.totals()
	if debit != credit {
		b.res.Messages = append(b.res.Messages,
			fmt.Sprintf("%s の仕訳は、借方 %d 円と貸方 %d 円が合いません。候補は作りますが、必ず確かめてください。",
				d.SourceNo, debit, credit))
	}
	if unmapped {
		b.res.Unmapped++
	}
	if d.Kind == "reversal" {
		b.res.Reversal++
	}
	now := b.s.now()
	return b.s.db.Tx(ctx, func(tx *sql.Tx) error {
		var id int64
		var status, sourceSHA string
		err := tx.QueryRowContext(ctx,
			`SELECT id, status, source_sha256 FROM journal_entry WHERE link_key = ?`, d.linkKey()).
			Scan(&id, &status, &sourceSHA)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			// 新しく作る
		case err != nil:
			return err
		case status != "draft":
			// 承認・書き出し・送信の済んだ候補は作り直さない。元が変わっていたら知らせるだけ
			if sourceSHA != d.Fingerprint {
				if _, err := tx.ExecContext(ctx,
					`UPDATE journal_entry SET remote_note = ?, updated_at = ?, version = version + 1 WHERE id = ?`,
					"元の記録が、この仕訳を作ったあとで変わっています。取消または訂正の仕訳を作ってください。", now, id); err != nil {
					return err
				}
				b.res.Messages = append(b.res.Messages,
					fmt.Sprintf("%s は、すでに%sのため作り直しません（元の記録が変わっています）。",
						d.SourceNo, journalStatusLabels[status]))
			}
			b.res.Skipped++
			return nil
		}
		if id == 0 {
			res, err := tx.ExecContext(ctx, `
                INSERT INTO journal_entry
                    (source_type, source_id, source_no, link_key, kind, entry_date, department_id, customer_id,
                     status, total, memo, unmapped, source_sha256, created_at, created_by, updated_at, updated_by)
                VALUES (?,?,?,?,?,?,?,?,'draft',?,?,?,?,?,?,?,?)`,
				d.SourceType, d.SourceID, d.SourceNo, d.linkKey(), d.Kind, d.EntryDate, d.DepartmentID, d.CustomerID,
				debit, d.Memo, boolInt(unmapped), d.Fingerprint, now, actor.UserID, now, actor.UserID)
			if err != nil {
				return err
			}
			if id, err = res.LastInsertId(); err != nil {
				return err
			}
			b.res.Created++
		} else {
			if _, err := tx.ExecContext(ctx, `
                UPDATE journal_entry SET source_no = ?, entry_date = ?, department_id = ?, customer_id = ?,
                    total = ?, memo = ?, unmapped = ?, source_sha256 = ?, remote_note = '',
                    updated_at = ?, updated_by = ?, version = version + 1 WHERE id = ?`,
				d.SourceNo, d.EntryDate, d.DepartmentID, d.CustomerID, debit, d.Memo, boolInt(unmapped),
				d.Fingerprint, now, actor.UserID, id); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `DELETE FROM journal_line WHERE entry_id = ?`, id); err != nil {
				return err
			}
			b.res.Updated++
		}
		for _, l := range d.Lines {
			if _, err := tx.ExecContext(ctx, `
                INSERT INTO journal_line
                    (entry_id, line_no, side, account, sub_account, tax_category, tax_rate, reduced, amount,
                     tax_amount, department, partner, memo, unmapped, mapping_source)
                VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
				id, l.LineNo, l.Side, l.Account, l.SubAccount, l.TaxCategory, l.TaxRate, boolInt(l.Reduced),
				l.Amount, l.TaxAmount, l.Department, l.Partner, l.Memo, boolInt(l.Unmapped), l.MappingSource); err != nil {
				return err
			}
		}
		return nil
	})
}

// ---------------------------------------------------------------------------
// 読み出し・承認・取消
// ---------------------------------------------------------------------------

// JournalFilter は仕訳候補の絞り込み。
type JournalFilter struct {
	From   string
	To     string
	Status string
	Limit  int
}

// Journals は仕訳の候補を返す（行つき）。
func (s *Service) Journals(ctx context.Context, f JournalFilter) ([]JournalEntry, error) {
	where := []string{"1 = 1"}
	args := []any{}
	if f.From != "" {
		where = append(where, "e.entry_date >= ?")
		args = append(args, f.From)
	}
	if f.To != "" {
		where = append(where, "e.entry_date <= ?")
		args = append(args, f.To)
	}
	if f.Status != "" {
		where = append(where, "e.status = ?")
		args = append(args, f.Status)
	}
	limit := f.Limit
	if limit <= 0 || limit > 1000 {
		limit = 300
	}
	args = append(args, limit)
	rows, err := s.db.Read().QueryContext(ctx, `
        SELECT e.id, e.source_type, e.source_id, e.source_no, e.link_key, e.kind, e.entry_date,
               e.department_id, e.customer_id, COALESCE(c.name, ''), e.status, e.total, e.memo, e.unmapped,
               e.remote_system, e.remote_id, COALESCE(e.remote_synced_at, ''), e.remote_changed, e.remote_note,
               COALESCE(e.approved_at, ''), COALESCE(au.display_name, ''), COALESCE(e.exported_at, ''),
               COALESCE(e.cancelled_at, ''), e.cancel_reason, e.version
        FROM journal_entry e
        LEFT JOIN customer c ON c.id = e.customer_id
        LEFT JOIN app_user au ON au.id = e.approved_by
        WHERE `+strings.Join(where, " AND ")+`
        ORDER BY e.entry_date, e.id LIMIT ?`, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []JournalEntry{}
	for rows.Next() {
		var e JournalEntry
		var dept, cust sql.NullInt64
		var unmapped, changed int
		if err := rows.Scan(&e.ID, &e.SourceType, &e.SourceID, &e.SourceNo, &e.LinkKey, &e.Kind, &e.EntryDate,
			&dept, &cust, &e.CustomerName, &e.Status, &e.Total, &e.Memo, &unmapped,
			&e.RemoteSystem, &e.RemoteID, &e.RemoteSyncedAt, &changed, &e.RemoteNote,
			&e.ApprovedAt, &e.ApprovedBy, &e.ExportedAt, &e.CancelledAt, &e.CancelReason, &e.Version); err != nil {
			return nil, err
		}
		e.DepartmentID, e.CustomerID = nullInt(dept), nullInt(cust)
		e.Unmapped, e.RemoteChanged = unmapped != 0, changed != 0
		e.StatusLabel = journalStatusLabels[e.Status]
		e.SourceLabel = journalSourceLabel(e.SourceType, e.Kind)
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i := range out {
		lines, err := loadJournalLines(ctx, s.db.Read(), out[i].ID)
		if err != nil {
			return nil, err
		}
		out[i].Lines = lines
		var d, c int64
		for _, l := range lines {
			if l.Side == "debit" {
				d += l.Amount
			} else {
				c += l.Amount
			}
		}
		out[i].Balanced = d == c
	}
	return out, nil
}

func journalSourceLabel(sourceType, kind string) string {
	base := map[string]string{"invoice": "請求書", "payment": "入金", "credit_note": "返還請求書", "expense": "経費"}[sourceType]
	if base == "" {
		base = sourceType
	}
	if kind == "reversal" {
		return base + "（取消の逆仕訳）"
	}
	return base
}

func loadJournalLines(ctx context.Context, q store.Queryer, entryID int64) ([]JournalLine, error) {
	rows, err := q.QueryContext(ctx, `
        SELECT id, line_no, side, account, sub_account, tax_category, tax_rate, reduced, amount, tax_amount,
               department, partner, memo, unmapped, mapping_source
        FROM journal_line WHERE entry_id = ? ORDER BY line_no`, entryID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []JournalLine{}
	for rows.Next() {
		var l JournalLine
		var reduced, unmapped int
		if err := rows.Scan(&l.ID, &l.LineNo, &l.Side, &l.Account, &l.SubAccount, &l.TaxCategory, &l.TaxRate,
			&reduced, &l.Amount, &l.TaxAmount, &l.Department, &l.Partner, &l.Memo, &unmapped, &l.MappingSource); err != nil {
			return nil, err
		}
		l.Reduced, l.Unmapped = reduced != 0, unmapped != 0
		out = append(out, l)
	}
	return out, rows.Err()
}

// ApproveJournals は候補を承認する（未設定・貸借の合わない候補は承認しない）。
func (s *Service) ApproveJournals(ctx context.Context, ids []int64, actor biz.Actor) (approved int, skipped []string, err error) {
	if len(ids) == 0 {
		return 0, nil, biz.InvalidField("ids", "承認する仕訳を選んでください。")
	}
	skipped = []string{}
	now := s.now()
	err = s.db.Tx(ctx, func(tx *sql.Tx) error {
		for _, id := range ids {
			var status, no string
			var unmapped int
			e := tx.QueryRowContext(ctx,
				`SELECT status, source_no, unmapped FROM journal_entry WHERE id = ?`, id).Scan(&status, &no, &unmapped)
			if errors.Is(e, sql.ErrNoRows) {
				return store.ErrNotFound
			}
			if e != nil {
				return e
			}
			if status != "draft" {
				skipped = append(skipped, fmt.Sprintf("%s は、すでに%sです。", no, journalStatusLabels[status]))
				continue
			}
			if unmapped != 0 {
				skipped = append(skipped, fmt.Sprintf("%s は、対応表で勘定科目・税区分を決めてから承認してください。", no))
				continue
			}
			var debit, credit int64
			if e := tx.QueryRowContext(ctx, `
                SELECT COALESCE(SUM(CASE WHEN side = 'debit' THEN amount ELSE 0 END), 0),
                       COALESCE(SUM(CASE WHEN side = 'credit' THEN amount ELSE 0 END), 0)
                FROM journal_line WHERE entry_id = ?`, id).Scan(&debit, &credit); e != nil {
				return e
			}
			if debit != credit {
				skipped = append(skipped, fmt.Sprintf("%s は、借方と貸方の合計が合いません（%d / %d）。", no, debit, credit))
				continue
			}
			if _, e := tx.ExecContext(ctx, `
                UPDATE journal_entry SET status = 'approved', approved_at = ?, approved_by = ?,
                    updated_at = ?, updated_by = ?, version = version + 1 WHERE id = ? AND status = 'draft'`,
				now, actor.UserID, now, actor.UserID, id); e != nil {
				return e
			}
			approved++
		}
		return audit.Write(ctx, tx, actor.Entry(audit.ActionApprovalApprove, "journal_entry", 0,
			fmt.Sprintf("会計の仕訳候補を承認しました（%d 件）", approved), map[string]any{"ids": ids}))
	})
	return approved, skipped, err
}

// CancelJournal は候補を取り消す（書き出し・送信の済んだものは、逆仕訳を作るよう促す）。
func (s *Service) CancelJournal(ctx context.Context, id int64, reason string, actor biz.Actor) error {
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return biz.InvalidField("reason", "取り消す理由を入れてください。")
	}
	return s.db.Tx(ctx, func(tx *sql.Tx) error {
		var status, no string
		err := tx.QueryRowContext(ctx, `SELECT status, source_no FROM journal_entry WHERE id = ?`, id).Scan(&status, &no)
		if errors.Is(err, sql.ErrNoRows) {
			return store.ErrNotFound
		}
		if err != nil {
			return err
		}
		if status == "sent" {
			return biz.State("journal_already_sent",
				"この仕訳はすでに会計ソフトへ送っています。こちらで消すと、相手と食い違います。",
				"会計ソフト側で取り消すか、訂正の仕訳（逆仕訳）を作って送ってください。")
		}
		if _, err := tx.ExecContext(ctx, `
            UPDATE journal_entry SET status = 'cancelled', cancelled_at = ?, cancel_reason = ?,
                updated_at = ?, updated_by = ?, version = version + 1 WHERE id = ?`,
			s.now(), reason, s.now(), actor.UserID, id); err != nil {
			return err
		}
		return audit.Write(ctx, tx, actor.Entry(audit.ActionUpdate, "journal_entry", id,
			fmt.Sprintf("会計の仕訳候補（%s）を取り消しました", no), map[string]any{"reason": reason}))
	})
}
